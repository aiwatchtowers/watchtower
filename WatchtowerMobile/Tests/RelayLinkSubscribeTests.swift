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
    private func hostedRelay() -> (FakeHostedRelay, HostedRelayLinkOps) {
        let relayClock = ManualRelayClock(now: Date())
        let fake = FakeHostedRelay(attest: .off, clock: relayClock)
        let parts = RelayParts(
            attest: FakeAppAttest(), keychain: InMemoryKeychainBackend(), keychainGroup: nil, http: fake.http,
            sockets: fake.sockets, clock: relayClock
        )
        let shared = SharedRelaySession(config: RelayConfig.parse(fake.origin)) { parts }
        return (fake, HostedRelayLinkOps(relay: shared))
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

    /// On a hub on Relay the same failures say what they said before: update the app, or Relay unreachable.
    func testAFailedRegistrationOnAHubOnRelayCode() async throws {
        for (failure, shown) in [
            (Relay_V1_ErrorCode.unsupportedVersion, LinkFailure.updateApp), (.forbidden, .relayUnreachable)
        ] {
            let (fake, ops) = hostedRelay()
            fake.failNext("register", with: failure, times: 3)
            let model = makeModel(relay: ops)

            await model.open(code().url())

            XCTAssertEqual(model.phase, .failed(shown), "\(failure)")
        }
    }

    // MARK: - Subscribe on the refusal

    func testSubscribeShowsOnlyOnARelayRefusalWithRelayAvailableAndTheAccountCenter() throws {
        let available = RelayAvailability.available(try RelayOrigin(RelaySpies.origin))
        for failure in [LinkFailure.needsRelay(macName: "build-box"), .macOnRelay(macName: "build-box")] {
            XCTAssertTrue(failure.offersSubscribe(relay: available, hasAccountCenter: true))
            XCTAssertFalse(failure.offersSubscribe(relay: available, hasAccountCenter: false), "no product id")
            XCTAssertFalse(failure.offersSubscribe(relay: .off(.notConfigured), hasAccountCenter: false), "a dark build")
            XCTAssertFalse(failure.offersSubscribe(relay: .off(.unsupportedDevice), hasAccountCenter: true))
        }
        for failure in [LinkFailure.relayUnreachable, .macNotOnRelay(macName: "build-box"), .expired, .updateApp] {
            XCTAssertFalse(failure.offersSubscribe(relay: available, hasAccountCenter: true), "\(failure)")
        }
    }

    /// With Subscribe, a relay-only hub's hint says how to link; a Mac on Relay keeps its sentence; a dark build's
    /// screen keeps the mockup's copy (`LinkingViewModelTests.testFailureCopyMatchesTheMockup`).
    func testTheHintWithSubscribe() {
        let needsRelay = LinkFailure.needsRelay(macName: "build-box")
        XCTAssertEqual(
            needsRelay.hint(offersSubscribe: true), "Subscribe to Relay on this iPhone to link it, or turn on iCloud on the tower"
        )
        XCTAssertEqual(needsRelay.hint(offersSubscribe: false), "Relay isn't available on this iPhone")
        XCTAssertEqual(LinkFailure.macOnRelay(macName: "Work Mac").hint(offersSubscribe: true), LinkFailure.macOnRelayHint)
        XCTAssertEqual(LinkFailure.relayUnreachable.hint(offersSubscribe: true), LinkFailure.relayUnreachable.hint)
    }

    /// Only a done purchase (bought, or a restore that found the subscription) opens the code again.
    func testOnlyADonePurchaseRetries() {
        XCTAssertTrue(LinkFailure.retriesAfter(.done))
        let others: [RelayAccountCenter.PurchaseState?] = [
            nil, .idle, .buying, .confirming, .pending, .boughtNotConfirmed, .refused, .storeFailed, .restoring,
            .noSubscriptionFound, .restoreFailed, .accountFailed, .transferLimit, .updateRequired
        ]
        for purchase in others {
            XCTAssertFalse(LinkFailure.retriesAfter(purchase), "\(String(describing: purchase))")
        }
    }

    /// Paying after the refusal: the kept code opens again and links over Relay, on either refusal.
    func testPayingAfterTheRefusalLinksTheKeptCode() async throws {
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
            await model.retryFailedCode()

            XCTAssertEqual(model.phase, .linked(macName: "build-box"), "\(refused)")
            XCTAssertEqual(host.linkedCalls.last?.record.route, .hostedRelay(macDeviceID: mac.deviceID))
            await model.unlink(hub)
        }
    }

    /// A purchase not done leaves the refusal with its code; a later done one still links.
    func testNoRetryBeforeThePurchaseIsDone() async throws {
        relay.paying = false
        let payload = code()
        let model = makeModel()
        await model.open(payload.url())
        let opensBefore = relay.count("accountState")

        // What the sheet's purchase states other than `.done` do: nothing.
        XCTAssertFalse(LinkFailure.retriesAfter(.ready(RelayProduct(id: "relay", displayPrice: "$1"))))
        XCTAssertEqual(model.phase, .failed(.needsRelay(macName: "build-box")))
        XCTAssertEqual(relay.count("accountState"), opensBefore, "no second open")

        relay.paying = true
        macLinks(payload)
        await model.retryFailedCode()
        XCTAssertEqual(model.phase, .linked(macName: "build-box"), "the code was kept")
    }

    /// A code that ran out while the owner subscribed ends on the expired screen.
    func testAnExpiredKeptCodeEndsOnTheExpiredScreen() async throws {
        relay.paying = false
        let model = makeModel()
        await model.open(code().url())

        relay.paying = true
        clock.advance(by: TimeInterval(LinkPayload.lifetime) + 600)
        await model.retryFailedCode()

        XCTAssertEqual(model.phase, .failed(.expired))
        XCTAssertTrue(host.pairings.isEmpty)
    }

    /// A refusal that is not Relay's keeps no code: a later failure cannot reopen an earlier code.
    func testANewScanForgetsTheKeptCode() async throws {
        relay.paying = false
        let model = makeModel()
        await model.open(code().url())
        model.dismiss()

        await model.open(code(transport: .cloudKit, cloudKit: true, identity: false, issuedAgo: 10_000).url())
        XCTAssertEqual(model.phase, .failed(.expired))
        relay.paying = true
        await model.retryFailedCode()
        XCTAssertEqual(model.phase, .failed(.expired), "nothing kept")
    }
}
