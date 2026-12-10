import CryptoKit
import Foundation
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// #2771: `HubSession.loadProgressAt` (when the phone's load of the Mac's data last moved) and the mailbox heartbeat
/// stamp read by the session, rendered through `ReplicaFreshness` as the screens do. The demo environment over the
/// in-memory transport; the clock, the poll sleeper and the CloudKit reach are stepped by hand, so no wall-clock wait
/// decides anything. The in-memory transport has no page handler, so the tests call `pageBuffered` as the relay
/// transport's would; the attachment handler and the day-old notice run over the relay `Bed`.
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
            try await pollBounded({ env.isLooping && sleeper.waitingCount == 1 }, "the boot did not start the safety poll")
        }
        return Wired(env: env, sleeper: sleeper, clock: clock, remote: remote, transport: transport)
    }

    /// One safety-poll cycle: a tick, then the fetch begun (held) or done.
    private func cycle(_ wired: Wired) async throws {
        let before = wired.remote.depths.count
        wired.sleeper.tick()
        if wired.remote.holding {
            try await pollBounded({ wired.remote.heldCount == 1 }, "the poll's fetch did not begin")
        } else {
            try await pollBounded(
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

    /// One page of three attachments over the real relay transport: each one downloaded moves the load while the next
    /// still downloads, the page not stored yet, through the handler the session installs at its start.
    func testLoadProgressMovesOnEveryAttachmentWithinAPage() async throws {
        let gate = DownloadGate()
        let clock = MutableClock()
        let bed = try await Bed.make(self, on: .relay, sessionClock: clock, relayHTTP: gate.wrap) { _ in NoSocketDialer() }
        addTeardownBlock { gate.open() }
        let session = try bed.session()
        await session.waitForBoot()
        await session.waitForFetches()
        try await bed.publishRelayBriefingsWithAttachments(["first", "second", "third"])

        let began = clock.now
        let fetch = Task { await session.refresh(.pull) }
        try await pollBounded({ gate.held == 1 }, "the pull did not ask for the first attachment")
        XCTAssertEqual(session.loadProgressAt, began, "the cycle's start")

        clock.advance(4 * 60)
        gate.passOne()
        try await pollBounded({ gate.held == 2 }, "the pull did not ask for the second attachment")
        try await pollBounded({ session.loadProgressAt == clock.now }, "the first attachment did not move the load")

        clock.advance(4 * 60)
        gate.passOne()
        try await pollBounded({ gate.held == 3 }, "the pull did not ask for the third attachment")
        try await pollBounded({ session.loadProgressAt == clock.now }, "the second attachment did not move the load")
        XCTAssertEqual(try bed.briefings(session), [], "the page is not stored before its last attachment")

        gate.open()
        _ = await fetch.value
        XCTAssertNil(session.loadProgressAt, "the cycle succeeded")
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
        try await pollBounded({ wired.remote.heldCount == 1 }, "the return's fetch did not begin")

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
        try await pollBounded({ relaunched.remote.heldCount == 1 }, "the launch fetch did not begin")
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

    /// Settings and Recordings read the same merged heartbeat as the workbench screens.
    func testSettingsAndRecordingsReadTheMergedHeartbeat() async throws {
        let wired = try await makeWired()
        let dataAt = try XCTUnwrap(wired.env.heartbeat).dataUpdatedAt
        let copy = stamp(wired)
        try await saveMailboxCopy(updatedAt: copy, seq: 1_000, into: wired.transport)
        await wired.env.pageBuffered(.relay)

        let store = wired.env.store
        let (settings, recordings) = try await store.reader.read { db in
            (
                try SettingsSnapshot.read(from: db, store: store, deviceID: nil).heartbeat,
                try PhoneRecordingsSnapshot.read(from: db, store: store).heartbeat
            )
        }
        XCTAssertEqual(settings?.updatedAt, copy, "Settings")
        XCTAssertEqual(settings?.dataUpdatedAt, dataAt, "Settings")
        XCTAssertEqual(recordings?.updatedAt, copy, "Recordings")
        XCTAssertEqual(recordings?.dataUpdatedAt, dataAt, "Recordings")
    }

    // MARK: - The day-old notice

    /// The notice after a fetch that read the data's heartbeat and the mailbox copy, stamped these ages ago.
    private func noticeAfterFetch(dataAge: TimeInterval, copyAge: TimeInterval) async throws -> LinkNotice? {
        let refused: (any RelaySocketDialer) -> any RelaySocketDialer = { _ in NoSocketDialer() }
        let bed = try await Bed.make(self, on: .relay, relaySockets: refused)
        let session = try bed.session()
        await session.waitForBoot()
        let now = Date().timeIntervalSince1970.rounded(.down)
        let dataAt = Date(timeIntervalSince1970: now - dataAge)
        let copyAt = Date(timeIntervalSince1970: now - copyAge)
        try await bed.publishRelayHeartbeat(updatedAt: dataAt)
        try await bed.writeHeartbeatCopy(updatedAt: copyAt)
        _ = await session.refresh(.pull)
        XCTAssertEqual(session.heartbeat?.updatedAt, copyAt)
        XCTAssertEqual(session.heartbeat?.dataUpdatedAt, dataAt)
        await bed.root.linkChecks[bed.hubID]?.value
        return bed.root.linking.notice
    }

    func testAFreshMailboxStampOverDayOldDataGivesNoNotice() async throws {
        let notice = try await noticeAfterFetch(dataAge: 25 * 3_600, copyAge: 30)
        XCTAssertNil(notice, "the Mac is alive")
    }

    func testBothStampsADayOldGiveTheNotice() async throws {
        let notice = try await noticeAfterFetch(dataAge: 26 * 3_600, copyAge: 25 * 3_600)
        XCTAssertEqual(notice, .stale(macName: "Work Mac"))
    }

    /// The relay `Bed` (with a second Mac, `home`, off screen) whose data reads `gate` can hold, one record a page.
    private func makePaged(_ gate: DataPageGate, home: String? = nil) async throws -> (bed: Bed, session: HubSession) {
        let bed = try await Bed.make(self, on: .relay, relayHTTP: gate.wrap, relaySockets: { _ in NoSocketDialer() }, secondRelayHub: home)
        addTeardownBlock { gate.release() }
        let session = try bed.session()
        await session.waitForBoot()
        await session.waitForFetches()
        var limits = bed.fake.limits
        limits.changesPageBytes = 1
        bed.fake.limits = limits
        return (bed, session)
    }

    private func ago(_ age: TimeInterval) -> Date {
        Date(timeIntervalSince1970: (Date().timeIntervalSince1970 - age).rounded(.down))
    }

    /// The Mac was away for a day and is back: its mailbox copy takes the notice down while the data still loads. Only
    /// the notice: the link check (the removal, the grants) waits for the fetch's end.
    func testAFreshMailboxStampClearsTheNoticeWhileTheDataStillLoads() async throws {
        let gate = DataPageGate()
        let (bed, session) = try await makePaged(gate)
        try await bed.publishRelayHeartbeat(updatedAt: ago(25 * 3_600))
        _ = await session.refresh(.pull)
        let check = try XCTUnwrap(bed.root.linkChecks[bed.hubID])
        await check.value
        XCTAssertEqual(bed.root.linking.notice, .stale(macName: "Work Mac"))

        try await bed.publishBriefings(["first", "second"], on: .relay)
        let copyAt = ago(0)
        try await bed.writeHeartbeatCopy(updatedAt: copyAt)
        gate.holdSecondPage()
        let fetch = Task { await session.refresh(.pull) }
        try await pollBounded({ gate.isHolding }, "the pull did not ask for its second data page")
        try await pollBounded({ session.heartbeat?.updatedAt == copyAt }, "the mailbox copy was not read")

        XCTAssertNil(bed.root.linking.notice, "the Mac is alive")
        XCTAssertTrue(gate.isHolding, "the data still loads")
        XCTAssertEqual(bed.root.linkChecks[bed.hubID], check, "no link check before the fetch ends")

        gate.release()
        _ = await fetch.value
        XCTAssertNotEqual(bed.root.linkChecks[bed.hubID], check, "the fetch's end checks the link")
        await bed.root.linkChecks[bed.hubID]?.value
        XCTAssertNil(bed.root.linking.notice)
    }

    /// A day-old heartbeat read midway raises nothing: a newer one may be on a later page. The fetch's end judges it.
    func testADayOldHeartbeatReadMidwayRaisesTheNoticeOnlyAtTheFetchsEnd() async throws {
        let gate = DataPageGate()
        let (bed, session) = try await makePaged(gate)
        let dataAt = ago(25 * 3_600)
        try await bed.publishRelayHeartbeat(updatedAt: dataAt)
        try await bed.publishBriefings(["first", "second"], on: .relay)
        gate.holdSecondPage()
        let fetch = Task { await session.refresh(.pull) }
        try await pollBounded({ gate.isHolding }, "the pull did not ask for its second data page")
        try await pollBounded({ session.heartbeat?.updatedAt == dataAt }, "the first page was not applied")
        XCTAssertNil(bed.root.linking.notice, "the load is not over")

        gate.release()
        _ = await fetch.value
        await bed.root.linkChecks[bed.hubID]?.value
        XCTAssertEqual(bed.root.linking.notice, .stale(macName: "Work Mac"))
    }

    /// A Mac off screen that moves its heartbeat leaves the notice of the one on screen.
    func testAnInactiveHubsFreshStampLeavesTheActiveHubsNotice() async throws {
        let home = "hub-home"
        let (bed, session) = try await makePaged(DataPageGate(), home: home)
        try await bed.publishRelayHeartbeat(updatedAt: ago(25 * 3_600))
        _ = await session.refresh(.pull)
        await bed.root.linkChecks[bed.hubID]?.value
        XCTAssertEqual(bed.root.linking.notice, .stale(macName: "Work Mac"))
        XCTAssertEqual(bed.root.env.activeHubID, bed.hubID)

        // The bed holds no keys of the second Mac: its heartbeat is set as a read would leave it.
        let homeSession = try XCTUnwrap(bed.root.env.session(home))
        let now = ago(0)
        homeSession.heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: home, macName: "Home Mac", flavor: .default, lastPublishAt: now,
            lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "", sharing: .none)
        try XCTUnwrap(homeSession.onHeartbeatMoved)()
        XCTAssertEqual(bed.root.linking.notice, .stale(macName: "Work Mac"))
    }
}

/// Holds every attachment download until let through.
private final class DownloadGate: @unchecked Sendable {
    private let lock = NSLock()
    private var waiter: CheckedContinuation<Void, Never>?
    private var isOpen = false
    private var count = 0

    /// The downloads held so far, those let through included.
    var held: Int { lock.withLock { count } }

    func wrap(_ inner: any RelayHTTP) -> any RelayHTTP {
        Wrapped(inner: inner, gate: self)
    }

    func passOne() {
        let parked = lock.withLock { () -> CheckedContinuation<Void, Never>? in
            defer { waiter = nil }
            return waiter
        }
        parked?.resume()
    }

    func open() {
        lock.withLock { isOpen = true }
        passOne()
    }

    private func hold() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let parked = lock.withLock {
                guard !isOpen else { return false }
                count += 1
                waiter = continuation
                return true
            }
            if !parked { continuation.resume() }
        }
    }

    private struct Wrapped: RelayHTTP {
        let inner: any RelayHTTP
        let gate: DownloadGate

        func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
            try await inner.post(url, body: body, headers: headers)
        }

        func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
            try await inner.put(url, file: file, headers: headers)
        }

        func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
            await gate.hold()
            return try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
        }
    }
}
