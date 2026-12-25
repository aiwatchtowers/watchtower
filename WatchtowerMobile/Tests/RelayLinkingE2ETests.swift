import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Linking over the relay end to end (relay client Phase 3 Task 10, review round 1): the live `AppRoot` with
/// `HostedRelayLinkOps`, `TransportFactory.live(relay:)` (`makePairing`, then the hub mode on the same store) and
/// `HubSessionFactory.live`, over `FakeHostedRelay`; a test Mac on its own client answers in `pair/<slot>`.
@MainActor
final class RelayLinkingE2ETests: XCTestCase {
    private let hubID = TestE2E.hubID.uuidString

    /// The whole link over the fake relay, then the first data read: the hello lands only in `pair/<slot>`, the
    /// Mac's keybox there completes the keys, vouch and promote put the Mac in this account's slots, the session
    /// moves to `data/<mac>` on the same store, a `FORBIDDEN` before the Mac names the phone a reader changes
    /// nothing, and the next pull after the readers sync reads the data zone. One socket for the device throughout.
    func testAPhoneLinksAHubOverAPairingSlotOnTheFakeRelay() async throws {
        let bed = try await makeRelayLinkBed()
        let root = bed.root
        let flow = Task { await root.open(bed.code().url()) }
        await waitUntilParked(bed.linkClock)
        XCTAssertEqual(root.linking.phase, .waiting(macName: "build-box"))
        let slot = try XCTUnwrap(LinkStore(defaults: bed.defaults).pending?.relaySlot)
        let pairZone = "pair/\(slot)"

        let written = try await bed.names(pairZone)
        XCTAssertEqual(written.count, 1, "the hello, and only it, in the pair zone")
        XCTAssertTrue(written.first?.hasPrefix("hello-") ?? false)
        let mailboxNames = try? await bed.names(bed.mailbox)
        XCTAssertTrue(mailboxNames?.isEmpty ?? true, "no hello in a mailbox")

        try await bed.save(in: pairZone, try bed.grant())
        bed.linkClock.release()
        await flow.value

        XCTAssertEqual(root.linking.phase, .linked(macName: "build-box"))
        XCTAssertEqual(root.linking.links.first?.link.route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        let slots = try await bed.phone.accountState().macDeviceIds
        XCTAssertEqual(slots, [bed.mac.deviceID], "vouched and promoted")
        let session = try XCTUnwrap(root.env.session(hubID))
        XCTAssertEqual(session.route, .hostedRelay(macDeviceID: bed.mac.deviceID))

        // R5: not a reader yet. The Mac publishes; the phone's pull of data/<mac> is refused.
        let slice = CloudRecordFactory.record(for: SliceRecord(kind: .briefing, id: "today", modifiedAt: Date(), payload: Data("{}".utf8)))
        try await bed.save(in: bed.dataZone, slice)
        _ = await session.refresh(.pull)
        XCTAssertEqual(try briefings(session), 0, "FORBIDDEN: nothing read")
        XCTAssertEqual(root.linking.links.first?.state, .linked, "never a removal")
        XCTAssertNil(root.linking.notice)

        // The Mac's readers sync names the phone: the next pull reads the data zone. The session's launch fetch may
        // still be paging from before the sync; one pull runs at a time and a later one joins it, so the next pull
        // would share that pull's FORBIDDEN. It is awaited first, and the pull below starts after the sync.
        await session.waitForFetches()
        try await bed.nameThePhoneAReader()
        _ = await session.refresh(.pull)
        XCTAssertEqual(try briefings(session), 1, "read on the next pull")

        XCTAssertEqual(bed.sockets.mostOpenAtOnce, 1, "one socket per device, the pairing and the hub transports on it")
        // The hand-over closes the pairing session before the hub session attaches, and the shared session closes
        // its socket with its last transport (`HostedRelaySession.detach`): one more dial, never two sockets at once.
        XCTAssertEqual(bed.sockets.dials, 2, "the pairing session's socket, then the hub session's")
    }

    /// #2488: a new free iPhone scanning a Relay-only code registers, reads "not paying" and is told it needs Relay;
    /// once it pays (the Subscribe sheet's purchase done), the kept code opens again and links over the fake relay.
    func testANewFreePhoneIsToldItNeedsRelayAndLinksTheKeptCodeOncePaying() async throws {
        let bed = try await makeRelayLinkBed(paying: false)
        let root = bed.root
        await root.open(bed.code().url())
        XCTAssertEqual(root.linking.phase, .failed(.needsRelay(macName: "build-box")))

        let account = try await bed.fake.accountID(ofPhone: bed.phone.deviceID)
        try await bed.fake.setEntitlement(accountID: account, state: "active", for: .seconds(365 * 86_400))
        let (ended, endedSink) = AsyncStream.makeStream(of: Void.self)
        let flow = Task {
            await root.linking.retryFailedCode()
            endedSink.finish()
        }
        // The grant wait parks, or the retry ends without one (a refusal): whichever comes first, never a hang. Both
        // waits end on the group's cancel.
        let clock = bed.linkClock
        let parked = await withTaskGroup(of: Bool.self) { group in
            group.addTask { await clock.untilParked(); return true }
            group.addTask {
                for await _ in ended {}
                return false
            }
            let first = await group.next() ?? false
            group.cancelAll()
            return first
        }
        XCTAssertTrue(parked, "the retry ended at \(root.linking.phase)")
        guard parked else { return }
        XCTAssertEqual(root.linking.phase, .waiting(macName: "build-box"))
        let slot = try XCTUnwrap(LinkStore(defaults: bed.defaults).pending?.relaySlot)
        try await bed.save(in: "pair/\(slot)", try bed.grant())
        bed.linkClock.release()
        await flow.value

        XCTAssertEqual(root.linking.phase, .linked(macName: "build-box"))
        XCTAssertEqual(root.linking.links.first?.link.route, .hostedRelay(macDeviceID: bed.mac.deviceID))
    }

    private func briefings(_ session: HubSession) throws -> Int {
        try session.store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records WHERE kind = ?", arguments: [SliceKind.briefing.rawValue]) ?? 0
        }
    }
}
