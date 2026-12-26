import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerRelayProto
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

private let hub = TestE2E.hubID.uuidString

/// A phone without Relay scanning a Relay-only code (#2488 A): a phone that never registered reads its account after
/// registering once, so a free phone is told it needs Relay (not that Relay is unreachable); the refusal offers
/// Subscribe, keeps the code, and opens it again once the purchase is done. The registration runs against
/// `FakeHostedRelay`; the rest against the scripted account (`FakeRelayOps`).
@MainActor
final class RelayLinkSubscribeTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_800_000_000)
    private let identity = DeviceIdentity(
        deviceID: TestE2E.deviceID.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
    )
    private let owner = "_owner-acme"
    private let mac = RelayTestMac(seed: 7)

    private var container: FakeLinkAccess!
    private var host: FakeLinkHost!
    private var clock: FakeLinkClock!
    private var defaults: UserDefaults!
    private var keyStore: InMemoryPhoneKeyStore!
    private var relay: FakeRelayOps!

    override func setUp() async throws {
        keyStore = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        let log = LinkEventLog()
        container = FakeLinkAccess(log: log)
        container.userRecordNameValue = owner
        host = FakeLinkHost(log: log)
        host.keys = keyStore
        clock = FakeLinkClock(now: start)
        defaults = try makeDefaults()
        relay = FakeRelayOps(clock: clock)
    }

    // MARK: - Helpers

    private func makeModel(relay ops: (any RelayLinkOps)? = nil) -> LinkingViewModel {
        let model = LinkingViewModel(
            access: container, store: LinkStore(defaults: defaults), identity: identity, keys: keyStore, clock: clock,
            relay: ops ?? relay
        )
        model.host = host
        return model
    }

    /// The Mac's code: Relay only by default (a hub on Relay without iCloud), else as asked.
    private func code(
        transport: TransportKind = .relay, cloudKit: Bool = false, identity: Bool = true, issuedAgo: TimeInterval = 10
    ) -> LinkPayload {
        mac.code(
            hubID: hub, macName: "build-box", owner: owner, now: clock.now(), transport: transport, cloudKit: cloudKit,
            issuedAgo: issuedAgo, identity: identity
        )
    }

    /// The Mac links any device record carrying `payload`'s nonce.
    private func macLinks(_ payload: LinkPayload) {
        let identity = identity
        let clock = clock
        host.mac = { writes in
            guard writes.contains(where: { $0.linkNonce == payload.nonce }) else { return nil }
            return DeviceGrant(
                deviceID: identity.deviceID ?? "", hubID: payload.hubID, name: identity.name, scope: .private, linked: true,
                linkRefused: nil, linkedAt: clock?.now(), typingAllowed: false, startSessionsAllowed: true,
                decidedAt: clock?.now() ?? Date()
            )
        }
    }

    /// The link ops over a `FakeHostedRelay` on which this phone never registered (no Settings press, no hub on Relay).
    private func hostedRelay(entitled: Bool = false) -> (FakeHostedRelay, HostedRelayLinkOps) {
        let (fake, ops, _) = hostedRelay(entitled: entitled, deletedHere: false)
        return (fake, ops)
    }

    /// The same, `deletedHere` as the app's `relay.accountDeleted` flag (#3349), with the session it runs on.
    private func hostedRelay(entitled: Bool, deletedHere: Bool) -> (FakeHostedRelay, HostedRelayLinkOps, SharedRelaySession) {
        let relayClock = ManualRelayClock(now: Date())
        let fake = FakeHostedRelay(attest: .off, clock: relayClock)
        let parts = RelayParts(
            attest: FakeAppAttest(), keychain: InMemoryKeychainBackend(), keychainGroup: nil, http: fake.http,
            sockets: fake.sockets, clock: relayClock
        )
        let shared = SharedRelaySession(config: RelayConfig.parse(fake.origin), deletedHere: { deletedHere }, parts: { parts })
        return (fake, HostedRelayLinkOps(relay: shared) { entitled }, shared)
    }

    private func registrations(_ fake: FakeHostedRelay) -> Int {
        fake.log.filter { op in
            if case .register = op { return true }
            return false
        }.count
    }

    // MARK: - Registration before the account read

    /// The bug: the account read of a phone that never registered was refused at its login and read as "Relay
    /// unreachable". It registers first, reads `paying: false`, and is told the code needs Relay; a second scan does
    /// not register again.
    func testANeverRegisteredFreePhoneScanningAHubOnRelayCodeNeedsRelay() async throws {
        let (fake, ops) = hostedRelay()
        let model = makeModel(relay: ops)

        await model.open(code().url())
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))

        model.dismiss()
        await model.open(code(cloudKit: true).url())
        XCTAssertEqual(model.phase, .failed(.macOnRelay(macName: "build-box")))
        XCTAssertEqual(registrations(fake), 1, "registered once, for both scans")
        XCTAssertTrue(host.pairings.isEmpty)
    }

    /// A phone whose relay account was deleted here (#3349) and that has no tower left: a Relay-only code is a known
    /// free phone, told it needs Relay with Subscribe on offer, not that Relay is unreachable. Nothing registers and no
    /// key is made until the owner's Buy (the press path), which makes one.
    func testAPhoneWhoseAccountWasDeletedHereIsOfferedSubscribeOnARelayCode() async throws {
        let (fake, ops, shared) = hostedRelay(entitled: false, deletedHere: true)
        let model = makeModel(relay: ops)

        await model.open(code().url())
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))
        XCTAssertTrue(model.offersSubscribe(hasAccountCenter: true))
        XCTAssertEqual(registrations(fake), 0)
        XCTAssertFalse(try shared.hasIdentity(), "no key made")

        model.dismiss()
        let payload = code(transport: .cloudKit, cloudKit: true)
        macLinks(payload)
        await model.open(payload.url())
        XCTAssertEqual(model.phase, .linked(macName: "build-box"), "an iCloud hub still links over iCloud")
        XCTAssertEqual(registrations(fake), 0)

        _ = try await XCTUnwrap(try shared.account(press: true)).accountID()
        XCTAssertTrue(try shared.hasIdentity(), "Buy makes the key")
        XCTAssertEqual(registrations(fake), 1)
    }

    /// A plain iCloud code (no relay identity) never asks the relay anything, so never registers.
    func testAPlainICloudCodeNeverRegisters() async throws {
        let (fake, ops) = hostedRelay()
        let payload = code(transport: .cloudKit, cloudKit: true, identity: false)
        macLinks(payload)
        let model = makeModel(relay: ops)

        await model.open(payload.url())

        XCTAssertEqual(model.phase, .linked(macName: "build-box"))
        XCTAssertTrue(fake.log.isEmpty, "no relay op at all")
    }

    /// A registration that fails, even one asking for an update, never stops a free phone's iCloud link of a hub on
    /// iCloud that offers Relay.
    func testAFailedRegistrationOnAnICloudCodeThatOffersRelayLinksOverICloud() async throws {
        for failure in [Relay_V1_ErrorCode.unsupportedVersion, .forbidden] {
            let (fake, ops) = hostedRelay()
            fake.failNext("register", with: failure, times: 3)
            let payload = code(transport: .cloudKit, cloudKit: true)
            macLinks(payload)
            let model = makeModel(relay: ops)

            await model.open(payload.url())

            XCTAssertEqual(model.phase, .linked(macName: "build-box"), "\(failure)")
            XCTAssertEqual(host.linkedCalls.last?.record.route, .cloudKit(.private), "\(failure)")
            await model.unlink(hub)
        }
    }

    /// On a hub on Relay the same failures say what they are: update the app, or a relay that answered something else.
    func testAFailedRegistrationOnAHubOnRelayCode() async throws {
        for (failure, shown) in [
            (Relay_V1_ErrorCode.unsupportedVersion, LinkFailure.updateApp), (.forbidden, .relayFailed)
        ] {
            let (fake, ops) = hostedRelay()
            fake.failNext("register", with: failure, times: 3)
            let model = makeModel(relay: ops)

            await model.open(code().url())

            XCTAssertEqual(model.phase, .failed(shown), "\(failure)")
        }
    }

    /// A phone that holds a Relay entitlement is told to update when its registration asks for it, even for a hub on
    /// iCloud (review round 1, F6).
    func testAnEntitledPhoneWhoseRegistrationAsksForAnUpdateOnAnICloudCodeIsUpdateApp() async throws {
        let (fake, ops) = hostedRelay(entitled: true)
        fake.failNext("register", with: .unsupportedVersion)
        let model = makeModel(relay: ops)

        await model.open(code(transport: .cloudKit, cloudKit: true).url())

        XCTAssertEqual(model.phase, .failed(.updateApp))
    }

    /// A registration's attestation backoff keeps its end through the route (review round 1, F7).
    func testARegistrationBackoffKeepsItsEnd() async throws {
        let until = start.addingTimeInterval(30)
        let answer = await LinkRoutePolicy.account { throw RelayRegistrationFailed(refusal: .attestationBackoff(until: until)) }
        XCTAssertEqual(answer.map(\.paying), .failure(.notRegistered(.attestationBackoff(until: until))))
        let origin = try RelayOrigin(RelaySpies.origin)
        let route = await LinkRoutePolicy.route(
            code(), relay: .available(origin), entitled: { false }, iCloudUsable: { true }, account: { answer }
        )
        XCTAssertEqual(route, .refuse(.relayNotVerified))
    }

    // MARK: - Subscribe on the refusal

    /// Subscribe leads only a refusal a subscription lifts, with its code kept, in a build with the account center.
    func testSubscribeShowsOnlyOnARelayRefusalThatKeptItsCodeAndWithTheAccountCenter() async throws {
        relay.paying = false
        for (payload, refused) in [
            (code(), LinkFailure.needsRelay(macName: "build-box")), (code(cloudKit: true), .macOnRelay(macName: "build-box"))
        ] {
            let model = makeModel()
            await model.open(payload.url())
            XCTAssertEqual(model.phase, .failed(refused))
            XCTAssertTrue(model.offersSubscribe(hasAccountCenter: true), "\(refused)")
            XCTAssertFalse(model.offersSubscribe(hasAccountCenter: false), "a dark build: no account center")
        }
        relay.paying = true
        relay.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)
        let unreachable = makeModel()
        await unreachable.open(code().url())
        XCTAssertEqual(unreachable.phase, .failed(.relayUnreachable))
        XCTAssertFalse(unreachable.offersSubscribe(hasAccountCenter: true))
    }

    /// An iCloud link that ends because its Mac runs over Relay (`complete`) keeps no code to open again: no Subscribe,
    /// Scan again stays (review round 1, M1).
    func testAMacOnRelayAfterAnICloudLinkKeepsNoCodeAndOffersNoSubscribe() async throws {
        relay.paying = false
        let payload = mac.code(hubID: hub, macName: "Work Mac", owner: owner, now: clock.now(), transport: nil)
        macLinks(payload)
        host.onRelay = [hub]
        let model = makeModel()

        await model.open(payload.url())

        XCTAssertEqual(model.phase, .failed(.macOnRelay(macName: "Work Mac")))
        XCTAssertNil(model.retryCode)
        XCTAssertFalse(model.offersSubscribe(hasAccountCenter: true))
        XCTAssertTrue(LinkFailure.macOnRelay(macName: "Work Mac").offersScan)
        let before = relay.ops.count
        await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .done, phase: .paying(grace: false, macs: [])))
        XCTAssertEqual(model.phase, .failed(.macOnRelay(macName: "Work Mac")), "nothing to open again")
        XCTAssertEqual(relay.ops.count, before)
    }

    /// With Subscribe, the hint says how to link; a dark build keeps the mockup's copy
    /// (`LinkingViewModelTests.testFailureCopyMatchesTheMockup`).
    func testTheHintWithSubscribe() {
        let needsRelay = LinkFailure.needsRelay(macName: "build-box")
        XCTAssertEqual(
            needsRelay.hint(offersSubscribe: true), "Subscribe to Relay on this iPhone to link it, or turn on iCloud on the tower"
        )
        XCTAssertEqual(needsRelay.hint(offersSubscribe: false), "Relay isn't available on this iPhone")
        let macOnRelay = LinkFailure.macOnRelay(macName: "Work Mac")
        XCTAssertEqual(
            macOnRelay.hint(offersSubscribe: true),
            "Subscribe to Relay on this iPhone to link it, or link it when the tower is back on iCloud."
        )
        XCTAssertEqual(macOnRelay.hint(offersSubscribe: false), LinkFailure.macOnRelayHint)
        XCTAssertEqual(LinkFailure.relayUnreachable.hint(offersSubscribe: true), LinkFailure.relayUnreachable.hint)
    }

    /// The center's answers that do not say "pays" leave the refusal and its code; a paying one opens it and links.
    func testOnlyAnAnswerThatPaysOpensTheKeptCode() async throws {
        relay.paying = false
        let payload = code()
        let model = makeModel()
        await model.open(payload.url())
        let reads = relay.count("accountState")
        let product = RelayProduct(id: "relay", displayPrice: "$1")
        let notYet: [RelayAccountCenter.PurchaseState] = [
            .idle, .loadingProduct, .productFailed, .ready(product), .buying, .confirming, .pending, .boughtNotConfirmed,
            .accountFailed, .restoreFailed, .restoring, .noSubscriptionFound, .refused, .transferLimit, .notImplemented,
            .updateRequired, .storeFailed
        ]
        for purchase in notYet {
            for phase: RelayAccountCenter.Phase in [.free(ended: false), .unknown, .checking] {
                await model.subscriptionMoved(to: RelayCenterAnswer(purchase: purchase, phase: phase))
            }
        }
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))
        XCTAssertEqual(relay.count("accountState"), reads, "no second open")

        relay.paying = true
        macLinks(payload)
        await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .idle, phase: .paying(grace: false, macs: [])))
        XCTAssertEqual(model.phase, .linked(macName: "build-box"), "the kept code, on the center's paying phase")
        XCTAssertEqual(host.linkedCalls.last?.record.route, .hostedRelay(macDeviceID: mac.deviceID))
    }

    /// Paying after either refusal: a `.done` purchase opens the kept code again and links over Relay.
    func testADonePurchaseLinksTheKeptCode() async throws {
        for (payload, refused) in [
            (code(), LinkFailure.needsRelay(macName: "build-box")),
            (code(cloudKit: true), .macOnRelay(macName: "build-box"))
        ] {
            relay.paying = false
            let model = makeModel()
            await model.open(payload.url())
            XCTAssertEqual(model.phase, .failed(refused))

            relay.paying = true
            macLinks(payload)
            await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .done, phase: .free(ended: false)))

            XCTAssertEqual(model.phase, .linked(macName: "build-box"), "\(refused)")
            await model.unlink(hub)
        }
    }

    /// A code that ran out while the owner subscribed ends on the expired screen, with the sheet closed by the model so
    /// it does not cover that screen (review round 2).
    func testAnExpiredKeptCodeEndsOnTheExpiredScreenWithTheSheetClosed() async throws {
        relay.paying = false
        let model = makeModel()
        await model.open(code().url())
        model.subscription.sheetShown = true

        relay.paying = true
        clock.advance(by: TimeInterval(LinkPayload.lifetime) + 600)
        await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .done, phase: .paying(grace: false, macs: [])))

        XCTAssertEqual(model.phase, .failed(.expired))
        XCTAssertFalse(model.subscription.sheetShown)
        XCTAssertTrue(host.pairings.isEmpty)
    }

    /// Only a move into paying opens the code (review round 2): an answer already paying when the refusal came, or a
    /// `.done` left over from an earlier press, changes nothing when something else moves (the sheet loading its
    /// price); the move into `.done` afterwards opens it once.
    func testOnlyAMoveIntoPayingOpensTheKeptCode() async throws {
        let free = RelayAccountCenter.Phase.free(ended: false)
        let stalePaying = RelayAccountCenter.Phase.paying(grace: false, macs: [])
        for (baseline, unrelated) in [
            (RelayCenterAnswer(purchase: .idle, phase: stalePaying), RelayCenterAnswer(purchase: .loadingProduct, phase: stalePaying)),
            (RelayCenterAnswer(purchase: .done, phase: free), RelayCenterAnswer(purchase: .loadingProduct, phase: free))
        ] {
            relay.paying = false
            let model = makeModel()
            model.subscription.lastAnswer = baseline
            let payload = code()
            await model.open(payload.url())
            model.subscription.sheetShown = true
            let reads = relay.count("accountState")

            await model.subscriptionMoved(to: unrelated)
            XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")), "\(baseline)")
            XCTAssertEqual(relay.count("accountState"), reads, "no second open: \(baseline)")
            XCTAssertTrue(model.subscription.sheetShown)

            relay.paying = true
            macLinks(payload)
            await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .buying, phase: baseline.phase))
            await model.subscriptionMoved(to: RelayCenterAnswer(purchase: .done, phase: baseline.phase))
            XCTAssertEqual(relay.count("accountState"), reads + 1, "one open: \(baseline)")
            XCTAssertEqual(model.phase, .linked(macName: "build-box"), "\(baseline)")
            XCTAssertFalse(model.subscription.sheetShown)
            await model.unlink(hub)
        }
    }

    /// A new scan forgets the kept code: a later failure cannot reopen an earlier code.
    func testANewScanForgetsTheKeptCode() async throws {
        relay.paying = false
        let model = makeModel()
        await model.open(code().url())
        model.dismiss()

        await model.open(code(transport: .cloudKit, cloudKit: true, identity: false, issuedAgo: 10_000).url())
        XCTAssertEqual(model.phase, .failed(.expired))
        XCTAssertNil(model.retryCode)
    }

    // MARK: - The real account center

    /// The whole path (review round 1, M2/M3): the model follows a real `RelayAccountCenter` over `FakeHostedRelay`. A
    /// cancelled Buy opens nothing; a Buy that ends `.done` opens the kept code again, sheet or no sheet (the model never
    /// looks at it). The Mac is not on this relay, so the second open ends on `.macNotOnRelay`: the route read paying
    /// and asked for a slot.
    func testTheAccountCenterReachingPayingOpensTheKeptCode() async throws {
        let bed = AccountBed()
        let (center, token) = try await registeredCenter(bed)
        let model = makeModel(relay: HostedRelayLinkOps(relay: bed.relay))
        model.followSubscription(center)

        await model.open(code().url())
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))
        XCTAssertTrue(model.offersSubscribe(hasAccountCenter: true))

        bed.store.purchaseResult = .cancelled
        await center.buy()
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")), "a cancelled Buy opens nothing")
        XCTAssertFalse(bed.ops.contains("openPairing"))

        bed.sell(bed.row(token: token))
        await center.buy()
        XCTAssertEqual(center.purchase, .done)

        try await pollBounded({ bed.ops.contains("openPairing") }, "the kept code opened again and asked for a slot")
        try await pollBounded({ model.phase == .failed(.macNotOnRelay(macName: "build-box")) }, "\(model.phase)")
    }
}

extension RelayLinkSubscribeTests {
    /// A center started over a registered phone: `start()` then begins at once with no pass, so a Buy's
    /// `identityAppeared()` starts none either. A pass started by the Buy would sweep the sold row and read after
    /// it, and that read, newer than the press's own, would end the press on S26 until it lands (a race on a slow
    /// runner).
    private func registeredCenter(_ bed: AccountBed) async throws -> (RelayAccountCenter, UUID) {
        let token = try await bed.register()
        let center = bed.makeCenter()
        center.start()
        return (center, token)
    }

    /// A center that pays: this phone registered on `bed` and bought.
    private func payingCenter(_ bed: AccountBed) async throws -> RelayAccountCenter {
        let (center, token) = try await registeredCenter(bed)
        bed.sell(bed.row(token: token))
        await center.buy()
        XCTAssertEqual(center.purchase, .done)
        return center
    }

    /// Review round 3: a purchase that lands while the scan reads the account (the read answers "free", stale) opens
    /// the kept code again at once when the refusal shows: the second read says paying and the phone links.
    func testAPurchaseDuringTheScansReadOpensTheKeptCodeAtOnce() async throws {
        let bed = AccountBed()
        let (center, token) = try await registeredCenter(bed)
        let model = makeModel()
        model.followSubscription(center)
        let payload = code()
        macLinks(payload)
        relay.fail("accountState", with: HostedRelayPairing.Refusal.notPaying)
        relay.park("accountState")

        let scan = Task { await model.open(payload.url()) }
        try await pollBounded({ self.relay.isParked("accountState") }, "the scan reads the account")
        bed.sell(bed.row(token: token))
        await center.buy()
        XCTAssertEqual(center.purchase, .done)
        relay.release("accountState")
        await scan.value

        XCTAssertEqual(model.phase, .linked(macName: "build-box"))
        XCTAssertEqual(relay.count("accountState"), 2, "the stale read, then the retry's")
    }

    /// Review round 3: a center already paying when the scan began, and a read that says free, show the refusal with
    /// Subscribe and open nothing again (no loop).
    func testAPayingAnswerOlderThanTheScanOpensNothing() async throws {
        let bed = AccountBed()
        let center = try await payingCenter(bed)
        relay.paying = false
        let model = makeModel()
        model.followSubscription(center)

        await model.open(code().url())

        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))
        XCTAssertEqual(relay.count("accountState"), 1)
        XCTAssertTrue(model.offersSubscribe(hasAccountCenter: true))
    }

    /// Review round 3: the sheet goes when the refusal is closed and when a new code is opened.
    func testTheSheetClosesOnDismissAndOnANewScan() async throws {
        relay.paying = false
        let model = makeModel()
        await model.open(code().url())
        model.subscription.sheetShown = true
        model.dismiss()
        XCTAssertFalse(model.subscription.sheetShown, "closed with the refusal")

        await model.open(code().url())
        model.subscription.sheetShown = true
        await model.open(code(cloudKit: true).url())
        XCTAssertFalse(model.subscription.sheetShown, "a new code")
        XCTAssertEqual(model.phase, .failed(.macOnRelay(macName: "build-box")))
    }
}
