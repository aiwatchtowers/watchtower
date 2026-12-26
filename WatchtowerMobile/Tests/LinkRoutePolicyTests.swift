import Foundation
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The link route rule (relay client Phase 3 Task 10, R4), every row: which way a code links, and what it is
/// refused with. Pure: `paying` is a closure that counts its calls.
final class LinkRoutePolicyTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let mac = RelayTestMac(seed: 7)
    private let available = RelayAvailability.available(FakeRelayOps.origin)
    private let hub = "C0DE0000-0000-4000-8000-000000000001"

    private func code(_ transport: TransportKind?, cloudKit: Bool = true, identity: Bool = true, macName: String = "Work Mac") -> LinkPayload {
        mac.code(hubID: hub, macName: macName, owner: "_owner-acme", now: now, transport: transport, cloudKit: cloudKit, identity: identity)
    }

    private func decide(
        _ code: LinkPayload, relay: RelayAvailability, paying answer: Result<Bool, HostedRelayPairing.Refusal> = .success(true)
    ) async -> (LinkRoute, asked: Int) {
        var asked = 0
        let route = await LinkRoutePolicy.decide(code, relay: relay) {
            asked += 1
            return answer
        }
        return (route, asked)
    }

    func testACloudKitCodeLinksOverICloud() async {
        // A code that offers Relay asks while the relay is available: a free phone links over iCloud.
        for (transport, relay) in [(nil, available), (TransportKind.cloudKit, available), (nil, .off(.notConfigured))] {
            let (route, asked) = await decide(code(transport), relay: relay, paying: .success(false))
            XCTAssertEqual(route, .cloudKit, "\(String(describing: transport))")
            XCTAssertEqual(asked, relay == available ? 1 : 0, "a hub on iCloud asks the relay only while it is available")
        }
        // A v3 code (no relay fields at all).
        let v3 = LinkPayload(
            hubID: hub, macName: "Work Mac", ownerUser: "_owner-acme", nonce: LinkPayload.makeNonce(), iat: 0, exp: 600,
            hubSigningKey: code(nil).hubSigningKey, hubAgreementKey: code(nil).hubAgreementKey
        )
        let (route, asked) = await decide(v3, relay: available)
        XCTAssertEqual(route, .cloudKit)
        XCTAssertEqual(asked, 0)
    }

    /// `decide` with an entitlement answer: the route, the paying asks and the entitlement reads.
    private func decide(
        _ code: LinkPayload, relay: RelayAvailability, entitled: Bool, paying answer: Result<Bool, HostedRelayPairing.Refusal>
    ) async -> (LinkRoute, asked: Int, entitlementAsked: Int) {
        var asked = 0
        var entitlementAsked = 0
        let route = await LinkRoutePolicy.decide(code, relay: relay, entitled: {
            entitlementAsked += 1
            return entitled
        }, paying: {
            asked += 1
            return answer
        })
        return (route, asked, entitlementAsked)
    }

    func testAPayingPhoneLinksACloudKitMacOverRelay() async {
        for cloudKitCode in [code(.cloudKit), code(nil)] {
            let (route, asked, entitlementAsked) = await decide(cloudKitCode, relay: available, entitled: true, paying: .success(true))
            XCTAssertEqual(route, .relay(mac: mac.deviceID, authPub: mac.authPub), "\(String(describing: cloudKitCode.transport))")
            XCTAssertEqual(asked, 1)
            XCTAssertEqual(entitlementAsked, 0, "a definite yes needs no entitlement read")
        }
    }

    /// A paying phone whose slots all hold other Macs links an iCloud Mac over iCloud, as before #2191; a Mac already
    /// in its slots, or a free slot, still goes over Relay. A hub on Relay is unchanged (the slots screen follows).
    func testAPayingPhoneWithEverySlotTakenLinksAnICloudMacOverICloud() async {
        let others = ["m1", "m2", "m3"]
        for (macs, expected) in [
            (others, LinkRoute.cloudKit),
            (["m1", "m2", mac.deviceID], .relay(mac: mac.deviceID, authPub: mac.authPub)),
            (["m1", "m2"], .relay(mac: mac.deviceID, authPub: mac.authPub))
        ] {
            let route = await LinkRoutePolicy.route(
                code(.cloudKit), relay: available, entitled: { true }, iCloudUsable: { true },
                account: { .success((paying: true, macs: macs)) }
            )
            XCTAssertEqual(route, expected, "\(macs)")
        }
        let onRelay = await LinkRoutePolicy.route(
            code(.relay), relay: available, entitled: { true }, iCloudUsable: { true },
            account: { .success((paying: true, macs: others)) }
        )
        XCTAssertEqual(onRelay, .relay(mac: mac.deviceID, authPub: mac.authPub))
    }

    /// Full slots without a usable iCloud: the relay route, so the slots screen can free a slot (review round 2).
    func testFullSlotsWithoutICloudKeepTheRelayRoute() async {
        var iCloudAsks = 0
        let full = await LinkRoutePolicy.route(
            code(.cloudKit), relay: available, entitled: { true },
            iCloudUsable: {
                iCloudAsks += 1
                return false
            },
            account: { .success((paying: true, macs: ["m1", "m2", "m3"])) }
        )
        XCTAssertEqual(full, .relay(mac: mac.deviceID, authPub: mac.authPub))
        XCTAssertEqual(iCloudAsks, 1)
        let free = await LinkRoutePolicy.route(
            code(.cloudKit), relay: available, entitled: { true },
            iCloudUsable: {
                iCloudAsks += 1
                return false
            },
            account: { .success((paying: true, macs: ["m1"])) }
        )
        XCTAssertEqual(free, .relay(mac: mac.deviceID, authPub: mac.authPub))
        XCTAssertEqual(iCloudAsks, 1, "iCloud is asked only on full slots")
    }

    /// A cancelled caller stops waiting at once and reads "not entitled"; the shared read goes on (review rounds 2, 3).
    func testACancelledEntitlementWaitIsNotEntitled() async {
        let readGate = Gate()
        let shared = SharedEntitlementRead(clock: FakeLinkClock(now: now)) {
            await readGate.wait()
            return true
        }
        let (registered, signal) = AsyncStream<Void>.makeStream()
        let timeoutGate = Gate()
        let waiting = Task {
            await shared {
                signal.yield()
                await timeoutGate.wait()
            }
        }
        var signals = registered.makeAsyncIterator()
        _ = await signals.next()

        waiting.cancel()
        let answer = await waiting.value

        XCTAssertFalse(answer)
        XCTAssertEqual(shared.waiting, 0, "the cancelled caller left")
        XCTAssertEqual(shared.readsStarted, 1)
        readGate.open()
    }

    /// The Deleted card's read (#3349): a caller whose bound runs out reads "unknown" (nil), not "no subscription";
    /// StoreKit's own answer comes through as it is, a definite none included.
    func testTheAnswerIsUnknownOnATimeoutAndStoreKitsOwnOtherwise() async {
        let readGate = Gate()
        let shared = SharedEntitlementRead(clock: FakeLinkClock(now: now)) {
            await readGate.wait()
            return false
        }
        let timedOut = await shared.answer {}
        XCTAssertEqual(timedOut, .unknown, "a read that did not answer in time is unknown")
        let late = Task { await shared.answer { await Gate().wait() } }
        readGate.open()
        let none = await late.value
        XCTAssertEqual(none, .inactive, "StoreKit's definite none")
        let held = await SharedEntitlementRead(clock: FakeLinkClock(now: now)) { true }.answer { await Gate().wait() }
        XCTAssertEqual(held, .active)
    }

    /// A caller already cancelled starts no read (review round 3).
    func testAnAlreadyCancelledCallerStartsNoRead() async {
        let shared = SharedEntitlementRead(clock: FakeLinkClock(now: now)) { true }
        let answer = await Task { () -> Bool in
            withUnsafeCurrentTask { $0?.cancel() }
            return await shared {}
        }.value
        XCTAssertFalse(answer)
        XCTAssertEqual(shared.readsStarted, 0)
    }

    /// Scans while a read hangs share it: one StoreKit read, however many callers. A caller that times out leaves
    /// (no waiter kept), and its leaving never cancels the shared read (review rounds 2, 3).
    func testScansWhileAReadHangsShareIt() async {
        let readGate = Gate()
        let shared = SharedEntitlementRead(clock: FakeLinkClock(now: now)) {
            await readGate.wait()
            return !Task.isCancelled
        }
        let (registered, signal) = AsyncStream<Void>.makeStream()
        let firstTimeout = Gate()
        let secondTimeout = Gate()
        let first = Task {
            await shared {
                signal.yield()
                await firstTimeout.wait()
            }
        }
        let second = Task {
            await shared {
                signal.yield()
                await secondTimeout.wait()
            }
        }
        var signals = registered.makeAsyncIterator()
        _ = await signals.next()
        _ = await signals.next()
        XCTAssertEqual(shared.readsStarted, 1, "the second scan waits on the read in flight")
        XCTAssertEqual(shared.waiting, 2)

        firstTimeout.open()
        let timedOut = await first.value
        XCTAssertFalse(timedOut, "each caller's own bound applies")
        XCTAssertEqual(shared.waiting, 1, "the timed-out caller left")

        readGate.open()
        let answered = await second.value
        XCTAssertTrue(answered, "no caller cancelled the read")
        XCTAssertEqual(shared.waiting, 0)
        XCTAssertEqual(shared.readsStarted, 1)
    }

    /// A read older than its age limit is abandoned when the next caller joins: a new read starts for it, and the old
    /// read's answer, arriving while that caller waits, is dropped (review rounds 3, 4).
    func testAHungReadPastItsAgeIsReplaced() async throws {
        let clock = FakeLinkClock(now: now)
        let reads = ReadCount()
        let oldEntered = Gate()
        let oldGate = Gate()
        let newEntered = Gate()
        let newGate = Gate()
        let never = Gate()
        let oldCancelled = Flag()
        let shared = SharedEntitlementRead(maxAge: 60, clock: clock) {
            if reads.add() == 1 {
                oldEntered.open()
                await oldGate.wait()
                oldCancelled.set(Task.isCancelled)
                return false
            }
            newEntered.open()
            await newGate.wait()
            return true
        }
        // The first caller leaves only once the read has entered its closure.
        let early = await shared { await oldEntered.wait() }
        XCTAssertFalse(early)
        let oldRead = try XCTUnwrap(shared.inFlight)
        clock.advance(by: 30)
        _ = await shared {}
        XCTAssertEqual(shared.readsStarted, 1, "a read younger than its limit is shared")

        clock.advance(by: 31)
        // The late caller's timeout runs only after its join returned: a waiter on the new read.
        let lateJoined = Gate()
        let late = Task {
            await shared {
                lateJoined.open()
                await never.wait()
            }
        }
        await lateJoined.wait()
        await newEntered.wait()
        XCTAssertEqual(shared.readsStarted, 2, "the late caller started a new read")
        oldGate.open()
        await oldRead.value
        XCTAssertEqual(shared.waiting, 1, "the old read's answer reached no one")

        newGate.open()
        let fresh = await late.value
        XCTAssertTrue(fresh, "the new read's answer")
        XCTAssertEqual(shared.waiting, 0)
        XCTAssertTrue(oldCancelled.value, "the replaced read's task was cancelled")
    }

    func testAnUnknownPayingAnswerWithAnEntitlementIsRefusedWithItsReason() async {
        for (refusal, failure) in [
            (HostedRelayPairing.Refusal.unreachable, LinkFailure.relayUnreachable), (.attestationBackoff(until: now), .relayNotVerified)
        ] {
            let (route, _, entitlementAsked) = await decide(
                code(.cloudKit), relay: available, entitled: true, paying: .failure(refusal)
            )
            XCTAssertEqual(route, .refuse(failure), "\(refusal)")
            XCTAssertEqual(entitlementAsked, 1)
        }
    }

    func testAnUnknownPayingAnswerWithoutAnEntitlementLinksOverICloud() async {
        for answer in [Result<Bool, HostedRelayPairing.Refusal>.failure(.unreachable), .failure(.attestationBackoff(until: now))] {
            let (route, _, entitlementAsked) = await decide(code(.cloudKit), relay: available, entitled: false, paying: answer)
            XCTAssertEqual(route, .cloudKit, "\(answer)")
            XCTAssertEqual(entitlementAsked, 1)
        }
    }

    func testAFreePhoneLinksACloudKitCodeOverICloud() async {
        for answer in [Result<Bool, HostedRelayPairing.Refusal>.success(false), .failure(.notPaying)] {
            let (route, asked, entitlementAsked) = await decide(code(.cloudKit), relay: available, entitled: true, paying: answer)
            XCTAssertEqual(route, .cloudKit, "\(answer)")
            XCTAssertEqual(asked, 1)
            XCTAssertEqual(entitlementAsked, 0, "a definite answer needs no entitlement read")
        }
    }

    func testRelayOffNeverAsksOnACloudKitCode() async {
        for relay in [RelayAvailability.off(.notConfigured), .off(.unsupportedDevice)] {
            let (route, asked, entitlementAsked) = await decide(code(.cloudKit), relay: relay, entitled: true, paying: .success(true))
            XCTAssertEqual(route, .cloudKit, "\(relay)")
            XCTAssertEqual(asked, 0)
            XCTAssertEqual(entitlementAsked, 0)
        }
    }

    func testACloudKitCodeWithoutRelayNeverAsks() async {
        let iCloudOnly = mac.code(hubID: hub, macName: "Work Mac", owner: "_owner-acme", now: now, transport: .cloudKit, transports: ["cloudkit"])
        let (route, asked, entitlementAsked) = await decide(iCloudOnly, relay: available, entitled: true, paying: .success(true))
        XCTAssertEqual(route, .cloudKit)
        XCTAssertEqual(asked, 0)
        XCTAssertEqual(entitlementAsked, 0)
    }

    /// An older Mac's code (relay in `transports`, no `relay_switch`, ask #1827) links over iCloud as before #2191 and
    /// never asks the relay: that Mac would not move itself to Relay after the pairing. A hub already on Relay is
    /// unaffected; a current Mac's code (`relay_switch: true`) goes over Relay on a paying phone.
    func testAnOlderMacsICloudCodeWithoutRelaySwitchLinksOverICloud() async {
        for transport in [TransportKind.cloudKit, nil] {
            let older = mac.code(hubID: hub, macName: "Work Mac", owner: "_owner-acme", now: now, transport: transport, relaySwitch: false)
            XCTAssertEqual(older.transports ?? ["cloudkit", "relay"], ["cloudkit", "relay"])
            let (route, asked, entitlementAsked) = await decide(older, relay: available, entitled: true, paying: .success(true))
            XCTAssertEqual(route, .cloudKit, "\(String(describing: transport))")
            XCTAssertEqual(asked, 0, "an older Mac's code never asks the paying check")
            XCTAssertEqual(entitlementAsked, 0)
        }
        let switching = mac.code(hubID: hub, macName: "Work Mac", owner: "_owner-acme", now: now, transport: .cloudKit, relaySwitch: true)
        let (current, asked, _) = await decide(switching, relay: available, entitled: false, paying: .success(true))
        XCTAssertEqual(current, .relay(mac: mac.deviceID, authPub: mac.authPub))
        XCTAssertEqual(asked, 1)
        let onRelay = mac.code(hubID: hub, macName: "Work Mac", owner: "_owner-acme", now: now, transport: .relay, relaySwitch: false)
        let (relayRoute, _, _) = await decide(onRelay, relay: available, entitled: false, paying: .success(true))
        XCTAssertEqual(relayRoute, .relay(mac: mac.deviceID, authPub: mac.authPub), "a hub on Relay needs no relay_switch")
        // A headless host's code (no iCloud fields, no `transport`) without the key: still over Relay, never refused.
        let headless = mac.code(
            hubID: hub, macName: "build-box", owner: "_owner-acme", now: now, transport: nil, cloudKit: false, relaySwitch: false)
        let (headlessRoute, headlessAsked, _) = await decide(headless, relay: available, entitled: false, paying: .success(true))
        XCTAssertEqual(headlessRoute, .relay(mac: mac.deviceID, authPub: mac.authPub), "a headless host needs no relay_switch")
        XCTAssertEqual(headlessAsked, 1)
    }

    func testUpdateRequiredOnACloudKitCodeIsUpdateApp() async {
        let (route, _, _) = await decide(code(.cloudKit), relay: available, entitled: false, paying: .failure(.updateRequired))
        XCTAssertEqual(route, .refuse(.updateApp))
    }

    func testAPayingPhoneLinksAMacOnRelayOverAPairingSlot() async {
        for cloudKit in [true, false] {
            let (route, asked) = await decide(code(.relay, cloudKit: cloudKit), relay: available)
            XCTAssertEqual(route, .relay(mac: mac.deviceID, authPub: mac.authPub))
            XCTAssertEqual(asked, 1)
        }
    }

    func testARelayMacOnAFreePhoneIsRefusedWithNoDeadOption() async {
        for (relay, answer) in [
            (RelayAvailability.off(.notConfigured), Result<Bool, HostedRelayPairing.Refusal>.success(true)),
            (available, .success(false)),
            (available, .failure(.notPaying))
        ] {
            let (route, _) = await decide(code(.relay), relay: relay, paying: answer)
            XCTAssertEqual(route, .refuse(.macOnRelay(macName: "Work Mac")), "\(relay) \(answer)")
        }
    }

    func testARelayOnlyHubOnAFreePhoneNeedsRelay() async {
        for (relay, answer) in [
            (RelayAvailability.off(.notConfigured), Result<Bool, HostedRelayPairing.Refusal>.success(true)),
            (available, .success(false))
        ] {
            let (route, _) = await decide(code(.relay, cloudKit: false, macName: "build-box"), relay: relay, paying: answer)
            XCTAssertEqual(route, .refuse(.needsRelay(macName: "build-box")))
        }
        // A v4 code without `transport` that offers only the relay is the same headless host.
        let (route, _) = await decide(code(nil, cloudKit: false, macName: "build-box"), relay: .off(.notConfigured))
        XCTAssertEqual(route, .refuse(.needsRelay(macName: "build-box")))
    }

    func testUnsupportedDeviceNeverAsksTheRelay() async {
        let (route, asked) = await decide(code(.relay, cloudKit: false, macName: "build-box"), relay: .off(.unsupportedDevice))
        XCTAssertEqual(route, .refuse(.needsRelay(macName: "build-box")))
        XCTAssertEqual(asked, 0)
    }

    func testUpdateRequiredIsUpdateApp() async {
        let (route, _) = await decide(code(.relay), relay: available, paying: .failure(.updateRequired))
        XCTAssertEqual(route, .refuse(.updateApp))
    }

    func testAnUnknownPayingAnswerIsRefusedWithItsReasonNeverICloud() async {
        for (refusal, failure) in [
            (HostedRelayPairing.Refusal.unreachable, LinkFailure.relayUnreachable),
            (.attestationBackoff(until: now), .relayNotVerified),
            (.slotsFull(macs: []), .relayFailed)
        ] {
            let (route, _) = await decide(code(.relay), relay: available, paying: .failure(refusal))
            XCTAssertEqual(route, .refuse(failure), "\(refusal)")
        }
    }

    /// #3529: an answer the pairing does not map, and a phone that failed before the call, are not "unreachable".
    func testAnUnmappedAccountErrorIsRelayFailed() async {
        for error in [HostedRelayError.server(code: .forbidden, retryAfter: nil), RelayRegistrationFailed(refusal: nil)] as [any Error] {
            let answer = await LinkRoutePolicy.account { throw error }
            let route = await LinkRoutePolicy.route(
                code(.relay), relay: available, entitled: { false }, iCloudUsable: { true }, account: { answer }
            )
            XCTAssertEqual(route, .refuse(.relayFailed), "\(error)")
        }
    }

    /// Carry-over 5: the copy each malformed or unusable code gets. A code with half a relay identity never parses
    /// (`.refused` by the link flow); a v4 code naming no usable route, or a relay hub without its identity, is
    /// `.refused`; a v5 code asks for an app update before anything else.
    func testWhichCopyEachUnusableCodeGets() async {
        let (none, _) = await decide(code(nil, cloudKit: false, identity: false), relay: available)
        XCTAssertEqual(none, .refuse(.refused), "neither iCloud nor a relay identity")
        let (noIdentity, asked) = await decide(code(.relay, identity: false), relay: available)
        XCTAssertEqual(noIdentity, .refuse(.refused), "a hub on the relay that does not say who it is")
        XCTAssertEqual(asked, 0)
        XCTAssertEqual(LinkPayload.parse(code(.relay).url()).map(\.v), .success(4))
        var components = URLComponents(url: code(.relay).url(), resolvingAgainstBaseURL: false)
        components?.queryItems = [URLQueryItem(name: "d", value: "e30")]
        XCTAssertEqual(LinkPayload.parse(components?.url ?? code(.relay).url()), .failure(.missingField("v")))
    }

    func testNoRelayFailureOffersLinkOverICloud() {
        let failures: [LinkFailure] = [
            .needsRelay(macName: "build-box"), .relayUnreachable, .relayNotVerified, .relayFailed, .macOnRelay(macName: "Work Mac"),
            .macNotOnRelay(macName: "build-box")
        ]
        for failure in failures {
            XCTAssertTrue(failure.offersScan || failure.retryTitle != nil, "\(failure)")
            XCTAssertFalse("\(failure.title) \(failure.hint ?? "")".contains("Link over iCloud"), "\(failure)")
        }
    }

    /// Carry-over 2: an account-state error the pairing does not map is transient, never "not paying".
    func testAnUnmappedAccountStateErrorIsTransient() async {
        let unmapped = await LinkRoutePolicy.paying { throw HostedRelayError.server(code: .forbidden, retryAfter: nil) }
        XCTAssertEqual(unmapped, .failure(.unreachable))
        let other = await LinkRoutePolicy.paying { throw URLError(.timedOut) }
        XCTAssertEqual(other, .failure(.unreachable))
        let update = await LinkRoutePolicy.paying { throw HostedRelayPairing.Refusal.updateRequired }
        XCTAssertEqual(update, .failure(.updateRequired))
        let free = await LinkRoutePolicy.paying { (paying: false, macs: []) }
        XCTAssertEqual(free, .success(false))
    }
}

/// How many entitlement reads started.
private final class ReadCount: @unchecked Sendable {
    private let lock = NSLock()
    private var value = 0

    /// Counts one read; its number.
    func add() -> Int {
        lock.withLock {
            value += 1
            return value
        }
    }
}

/// A flag a fake sets from its task.
private final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var stored = false

    var value: Bool { lock.withLock { stored } }

    func set(_ value: Bool) {
        lock.withLock { stored = value }
    }
}

/// A gate a fake waits on until the test opens it. Never opened, it waits until its task is cancelled. One waiter.
private final class Gate: Sendable {
    private let pair = AsyncStream<Void>.makeStream()

    func wait() async {
        for await _ in pair.stream {}
    }

    func open() {
        pair.continuation.finish()
    }
}
