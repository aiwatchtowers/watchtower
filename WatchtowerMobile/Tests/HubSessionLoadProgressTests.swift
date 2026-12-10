import CryptoKit
import Foundation
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// #2771: `HubSession.loadProgressAt` (when the phone's load of the Mac's data last moved) and the mailbox heartbeat
/// stamp read by the session, rendered through `ReplicaFreshness` as the screens do. The demo environment over the
/// in-memory transport; the clock, the poll sleeper and the CloudKit reach are stepped by hand, so no wall-clock wait
/// decides anything. The relay transport's page and attachment handlers call `pageBuffered` and `noteLoadProgress`;
/// the in-memory transport has none, so the tests call them as the handlers would.
@MainActor
final class HubSessionLoadProgressTests: XCTestCase {
    private struct Wired {
        let env: HubSession
        let sleeper: TickSleeper
        let clock: MutableClock
        let remote: RemoteFetchRecorder
        let transport: InMemoryCloudTransport
    }

    /// A booted demo environment whose launch fetch finished and whose safety poll waits on its first sleep.
    private func makeWired(clock: MutableClock = MutableClock(), holdLaunch: Bool = false) async throws -> Wired {
        let sleeper = TickSleeper()
        let remote = RemoteFetchRecorder()
        remote.holding = holdLaunch
        let transport = InMemoryCloudTransport()
        let env = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            now: { clock.now },
            remoteFetch: { try await remote.fetch($0) },
            sleep: { try await sleeper.sleep($0) }
        )
        addTeardownBlock { @MainActor in
            remote.release()
            env.stop()
        }
        if !holdLaunch {
            try await poll({ env.isLooping && sleeper.waitingCount == 1 }, "the boot did not start the safety poll")
        }
        return Wired(env: env, sleeper: sleeper, clock: clock, remote: remote, transport: transport)
    }

    /// One safety-poll cycle: a tick, then the fetch begun (held) or done.
    private func cycle(_ wired: Wired) async throws {
        let before = wired.remote.depths.count
        wired.sleeper.tick()
        if wired.remote.holding {
            try await poll({ wired.remote.heldCount == 1 }, "the poll's fetch did not begin")
        } else {
            try await poll(
                { wired.remote.depths.count > before && wired.sleeper.waitingCount == 1 }, "the poll's fetch did not end")
            await wired.env.waitForFetches()
        }
    }

    /// The line the screens show for a Mac alive a moment ago (by its mailbox stamp) whose data is three hours old.
    private func line(_ wired: Wired) -> ReplicaFreshness? {
        let now = wired.clock.now
        let beat = HeartbeatPayload(
            updatedAt: now.addingTimeInterval(-30), appVersion: "1", hubID: "h", macName: "Acme Mac", flavor: .default,
            lastPublishAt: nil, lastRelayAt: nil, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, dataUpdatedAt: now.addingTimeInterval(-3 * 3_600))
        return ReplicaFreshness(
            heartbeat: beat, linked: true, relayUnansweredSince: nil, loadProgressAt: wired.env.loadProgressAt, now: now)
    }

    // MARK: - The load's progress

    func testLoadProgressClearsOnSuccess() async throws {
        let wired = try await makeWired()
        XCTAssertNil(wired.env.loadProgressAt, "the launch fetch finished")

        wired.remote.holding = true
        try await cycle(wired)
        XCTAssertEqual(wired.env.loadProgressAt, wired.clock.now, "a cycle begins: the grace starts")
        XCTAssertEqual(line(wired)?.state, .catchingUp)

        wired.remote.release()
        await wired.env.waitForFetches()
        XCTAssertNil(wired.env.loadProgressAt, "the cycle succeeded: no load runs")
        XCTAssertEqual(line(wired)?.state, .stale, "no load and old data: the red line again")
    }

    func testLoadProgressMovesOnEveryPage() async throws {
        let wired = try await makeWired()
        wired.remote.holding = true
        try await cycle(wired)
        let began = wired.clock.now

        for step in 1...3 {
            wired.clock.advance(4 * 60)
            await wired.env.pageBuffered(.data)
            XCTAssertEqual(wired.env.loadProgressAt, began.addingTimeInterval(Double(step) * 4 * 60), "page \(step)")
            XCTAssertEqual(line(wired)?.state, .catchingUp, "12 min into the load, a page 0 s ago")
        }
        wired.clock.advance(4 * 60)
        await wired.env.pageBuffered(.relay)
        XCTAssertEqual(wired.env.loadProgressAt, wired.clock.now, "a mailbox page counts too")
    }

    /// One page carrying many attachments: each new one is progress, so the line never turns red mid-page.
    func testLoadProgressMovesOnEveryAttachmentWithinAPage() async throws {
        let wired = try await makeWired()
        wired.remote.holding = true
        try await cycle(wired)

        for _ in 1...4 {
            wired.clock.advance(2 * 60)
            XCTAssertEqual(line(wired)?.state, .catchingUp, "2 min since the last attachment")
            wired.env.noteLoadProgress()
            XCTAssertEqual(wired.env.loadProgressAt, wired.clock.now)
        }
    }

    /// Cycles that fail with no page keep the first cycle's time: the line goes red at the cap with the Mac alive.
    func testFailedCyclesWithoutPagesHitTheCap() async throws {
        let wired = try await makeWired()
        wired.remote.failing = true
        try await cycle(wired)
        let began = try XCTUnwrap(wired.env.loadProgressAt, "a failed cycle leaves its start")
        XCTAssertEqual(began, wired.clock.now)

        for _ in 1...4 {
            wired.clock.advance(60)
            try await cycle(wired)
            XCTAssertEqual(wired.env.loadProgressAt, began, "a failing cycle never moves it")
            XCTAssertEqual(line(wired)?.state, .catchingUp)
        }
        wired.clock.advance(60)
        try await cycle(wired)
        let model = try XCTUnwrap(line(wired))
        XCTAssertEqual(model.state, .stale, "5 min with no page or attachment: red again, the Mac alive or not")
        XCTAssertEqual(model.tone, .red)
        XCTAssertEqual(model.glyph, "exclamationmark.arrow.circlepath")
        XCTAssertTrue(model.text.hasSuffix("Acme Mac is not sending updates"), model.text)
    }

    /// A load cut by going to the background (its fetch cancelled) leaves its time; the next return, a night later,
    /// starts a fresh grace instead of carrying it.
    func testBackgroundedMidLoadThenForegroundAfterANightRestartsTheGrace() async throws {
        let wired = try await makeWired()
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: wired.env.role) + 1)
        wired.remote.holding = true
        wired.env.setActive(true)
        let returned = wired.clock.now
        XCTAssertEqual(wired.env.loadProgressAt, returned, "the return starts the grace")
        try await poll({ wired.remote.heldCount == 1 }, "the return's fetch did not begin")

        wired.clock.advance(30)
        wired.env.setActive(false)
        wired.remote.release()
        await wired.env.waitForFetches()
        XCTAssertEqual(wired.env.loadProgressAt, returned, "a cancelled fetch is no success: it stays")

        wired.clock.advance(10 * 3_600)
        XCTAssertEqual(line(wired)?.state, .stale, "the night aged it past the cap")
        wired.remote.holding = true
        wired.env.setActive(true)
        XCTAssertEqual(wired.env.loadProgressAt, wired.clock.now, "the morning's return starts a fresh grace")
        XCTAssertEqual(line(wired)?.state, .catchingUp)
    }

    /// In memory only: a relaunch starts with no value and takes the launch fetch's start, whatever the last run
    /// left.
    func testARelaunchStartsFromTheLaunchFetch() async throws {
        let clock = MutableClock()
        let first = try await makeWired(clock: clock)
        first.remote.failing = true
        try await cycle(first)
        XCTAssertNotNil(first.env.loadProgressAt)
        first.env.stop()

        clock.advance(3_600)
        let relaunched = try await makeWired(clock: clock, holdLaunch: true)
        try await poll({ relaunched.remote.heldCount == 1 }, "the launch fetch did not begin")
        XCTAssertEqual(relaunched.env.loadProgressAt, clock.now, "the launch fetch's start, not the last run's")
    }

    // MARK: - The mailbox stamp

    /// The demo hub's copy of its heartbeat stamp in the demo phone's mailbox, as the hub writes it.
    private func saveMailboxCopy(updatedAt: Date, seq: UInt64, into transport: InMemoryCloudTransport) async throws {
        let phoneID = DemoPairing.phoneIdentity.deviceID
        let epoch = DemoSeed.pairingEpoch
        let wireName = KeyDerivation.recordName(
            metaKey: DemoPairing.metaKey, zone: .relay, kind: RelayRecordKind.heartbeat.rawValue, id: "")
        let payload = Data("{\"updated_at\":\(Int(updatedAt.timeIntervalSince1970))}".utf8)
        let frame = InnerFrame(kind: RelayRecordKind.heartbeat.rawValue, id: "heartbeat", payload: payload)
        let keys = DemoHubKeys(seq: SeqAllocator(load: { seq }, store: { _ in }))
        let envelope = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToPhone, key: try keys.relayKey(.hubToPhone, deviceID: phoneID, epoch: epoch),
            hubID: DemoSeed.pairingHubID, senderID: DemoSeed.pairingHubID, epoch: epoch, seq: seq,
            context: EnvelopeContext(zone: .relay, wireName: wireName), signer: nil)
        try await transport.save([
            CloudRecord(recordName: wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: updatedAt, payload: envelope)
        ])
    }

    /// The copy's stamp, a minute ahead of the session's clock (never past the feed's 2 min future limit, which
    /// reads the device clock the session clock starts from).
    private func stamp(_ wired: Wired) -> Date {
        Date(timeIntervalSince1970: (wired.clock.now.timeIntervalSince1970 + 60).rounded(.down))
    }

    func testAMailboxPageReadsTheMergedHeartbeat() async throws {
        let wired = try await makeWired()
        let data = try XCTUnwrap(wired.env.heartbeat, "the demo hub's heartbeat")
        let copy = stamp(wired)
        try await saveMailboxCopy(updatedAt: copy, seq: 1_000, into: wired.transport)

        await wired.env.pageBuffered(.relay)

        let merged = try XCTUnwrap(wired.env.heartbeat)
        XCTAssertEqual(merged.updatedAt, copy, "the Mac alive by its mailbox stamp")
        XCTAssertEqual(merged.dataUpdatedAt, data.dataUpdatedAt, "the data's own stamp untouched")
        XCTAssertEqual(merged.macName, data.macName, "every other field from the data zone")
        XCTAssertEqual(merged.lastPublishAt, data.lastPublishAt)
    }

    /// Each Mac's session reads its own mailbox: one Mac's copy never makes another look alive.
    func testMailboxStampIsPerHub() async throws {
        let one = try await makeWired()
        let other = try await makeWired()
        let otherBefore = try XCTUnwrap(other.env.heartbeat)
        try await saveMailboxCopy(updatedAt: stamp(one), seq: 1_000, into: one.transport)

        await one.env.pageBuffered(.relay)
        await other.env.pageBuffered(.relay)

        XCTAssertEqual(one.env.heartbeat?.updatedAt, stamp(one))
        XCTAssertEqual(other.env.heartbeat?.updatedAt, otherBefore.updatedAt, "the other Mac's stamp is its own")
    }

    /// A data page's apply running when a mailbox page lands: the mailbox page is not folded into the apply (which
    /// reads no mailbox), the copy is still read.
    func testMailboxPageDuringADataApplyStillReadsTheCopy() async throws {
        let wired = try await makeWired()
        let copy = stamp(wired)
        try await saveMailboxCopy(updatedAt: copy, seq: 1_000, into: wired.transport)
        wired.env.pageApplyRunning = true
        defer { wired.env.pageApplyRunning = false }

        await wired.env.pageBuffered(.relay)

        XCTAssertEqual(wired.env.heartbeat?.updatedAt, copy)
        XCTAssertFalse(wired.env.pageApplyOwed, "no data apply owed for a mailbox page")
    }

    /// The app left: a mailbox page is not peeked, so the screens are not touched while away.
    func testMailboxPageWhileInactiveDoesNotTouchTheScreens() async throws {
        let wired = try await makeWired()
        let before = try XCTUnwrap(wired.env.heartbeat)
        try await saveMailboxCopy(updatedAt: stamp(wired), seq: 1_000, into: wired.transport)
        wired.env.setActive(false)

        await wired.env.pageBuffered(.relay)

        XCTAssertEqual(wired.env.heartbeat?.updatedAt, before.updatedAt)
    }
}
