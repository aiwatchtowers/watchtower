import XCTest
import AppKit
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The reads a center made, by the ids asked for.
private final class ReadLog: @unchecked Sendable {
    private let lock = NSLock()
    private var asked: [[Int64]] = []
    var fail = false

    var reads: [[Int64]] { lock.withLock { asked } }

    func record(_ ids: [Int64]) throws {
        try lock.withLock {
            asked.append(ids)
            if fail { throw CancellationError() }
        }
    }
}

/// The center's loop sleep, ended by hand: `tick` wakes the parked loop and
/// returns once it parked again (its read is done). A cancelled sleep
/// returns at once.
@MainActor
private final class LoopTicker {
    private var parked: CheckedContinuation<Void, Never>?
    private var arrivals: [CheckedContinuation<Void, Never>] = []
    private var cancelled = 0
    private var cancelWaiters: [CheckedContinuation<Void, Never>] = []
    private var generation = 0

    nonisolated var sleep: @Sendable (Duration) async -> Void {
        { [self] _ in await self.park() }
    }

    private func park() async {
        generation += 1
        let mine = generation
        await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                if Task.isCancelled {
                    // Cancelled before it parked: still a sleep its cancel ended.
                    sleepCancelled()
                    return continuation.resume()
                }
                parked = continuation
                arrivals.forEach { $0.resume() }
                arrivals = []
            }
        } onCancel: {
            Task { @MainActor in self.cancel(mine) }
        }
    }

    private func cancel(_ sleep: Int) {
        guard sleep == generation, let continuation = parked else { return }
        parked = nil
        continuation.resume()
        sleepCancelled()
    }

    private func sleepCancelled() {
        cancelled += 1
        cancelWaiters.forEach { $0.resume() }
        cancelWaiters = []
    }

    /// Returns once the loop sleeps (it has read once more).
    func untilParked() async {
        if parked != nil { return }
        await withCheckedContinuation { arrivals.append($0) }
    }

    func tick() async {
        await untilParked()
        parked?.resume()
        parked = nil
        await untilParked()
    }

    /// Returns once the loop's sleep was ended by its task's cancel.
    func untilCancelled() async {
        if cancelled > 0 { return }
        await withCheckedContinuation { cancelWaiters.append($0) }
    }
}

/// Passes every call to `base` and lets a test await the calls it expects.
private final class SignallingRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let base: any CLIRunnerProtocol
    private let lock = NSLock()
    private var recorded: [[String]] = []
    private var waiters: [(met: @Sendable ([[String]]) -> Bool, continuation: CheckedContinuation<Void, Never>)] = []

    init(_ base: any CLIRunnerProtocol) { self.base = base }

    var calls: [[String]] { lock.withLock { recorded } }

    func run(args: [String]) async throws -> Data {
        let ready = lock.withLock {
            recorded.append(args)
            let calls = recorded
            let ready = waiters.filter { $0.met(calls) }.map(\.continuation)
            waiters.removeAll { $0.met(calls) }
            return ready
        }
        ready.forEach { $0.resume() }
        return try await base.run(args: args)
    }

    /// Returns once the calls so far satisfy `met`.
    func until(_ met: @escaping @Sendable ([[String]]) -> Bool) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now = lock.withLock {
                if met(recorded) { return true }
                waiters.append((met, continuation))
                return false
            }
            if now { continuation.resume() }
        }
    }
}

/// Counts a callback, with a wait for a count.
@MainActor
private final class CallCount {
    private(set) var value = 0
    private var waiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    func bump() {
        value += 1
        let ready = waiters.filter { value >= $0.count }
        waiters.removeAll { value >= $0.count }
        ready.forEach { $0.continuation.resume() }
    }

    func until(_ count: Int) async {
        if value >= count { return }
        await withCheckedContinuation { waiters.append((count, $0)) }
    }
}

/// A clock a test moves by hand.
private final class ManualClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Date

    init(_ value: Date) { self.value = value }

    var now: Date {
        get { lock.withLock { value } }
        set { lock.withLock { value = newValue } }
    }
}

/// Records the session notices instead of posting them; AppState tests
/// pass one to `initWorkbenches` so no test reaches `UNUserNotificationCenter`.
@MainActor
final class RecordingSessionNotifier: SessionAgentNotifying {
    private(set) var posted: [SessionAgentNoticePolicy.Notice] = []
    private(set) var withdrawn: [String] = []
    private(set) var withdrawAllCount = 0

    func sendSessionAgentNotice(_ notice: SessionAgentNoticePolicy.Notice) { posted.append(notice) }
    func withdrawSessionAgentNotice(identifier: String) { withdrawn.append(identifier) }
    func withdrawAllSessionAgentNotices() { withdrawAllCount += 1 }
}

@MainActor
final class SessionAgentStateCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var terminals: TerminalCenter!
    private var log: ReadLog!
    private var centers: [SessionAgentStateCenter] = []
    private var notifier: RecordingSessionNotifier!
    private var defaults: UserDefaults!
    private var appActive = false
    private var activations: NotificationCenter!
    private let started = Date(timeIntervalSince1970: 1_790_000_000)

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt agent \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        log = ReadLog()
        centers = []
        notifier = RecordingSessionNotifier()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "SessionAgentStateCenterTests-\(UUID().uuidString)"))
        appActive = false
        activations = NotificationCenter()
        terminals = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        terminals.shell = { "/bin/zsh" }
        terminals.transcriptExists = { _ in true }
        terminals.now = { [started] in started }
    }

    override func tearDown() {
        // No loop outlives its test.
        centers.forEach { $0.stop() }
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    /// The loop sleeps on `ticks`: it reads again only when a test ticks it.
    private func makeCenter(
        ticks: LoopTicker? = nil,
        read: SessionAgentStateCenter.Reader? = nil,
        clock: @escaping @Sendable () -> Date = { Date() },
        probeRunner: (any CLIRunnerProtocol)? = nil,
        routes: NotificationRouting = TestNotificationRoutes().store
    ) -> SessionAgentStateCenter {
        let ticks = ticks ?? LoopTicker()
        let reader: SessionAgentStateCenter.Reader = read ?? { [pool, log] ids in
            try log?.record(ids)
            guard let pool else { return [] }
            return try await pool.read { try TerminalSessionQueries.fetchAgentStates($0, liveIDs: ids) }
        }
        let center = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: terminals, notifier: notifier, routes: routes,
            notificationCenter: activations, read: reader, clock: clock, probeRunner: probeRunner
        )
        center.sleep = ticks.sleep
        center.isAppActive = { [weak self] in self?.appActive ?? true }
        centers.append(center)
        return center
    }

    private func session(_ kind: TerminalSession.Kind = .claude, title: String = "Release work") async throws
        -> TerminalSession {
        let dir = folder.appendingPathComponent(UUID().uuidString).path
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        return try await pool.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: dir)
            return try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: kind, title: title, folderPath: dir,
                agentSessionID: kind == .claude ? UUID().uuidString.lowercased() : nil
            ))
        }
    }

    private func stamp(_ offset: TimeInterval) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        formatter.timeZone = TimeZone(identifier: "UTC")
        return formatter.string(from: started.addingTimeInterval(offset))
    }

    /// What the hook does, from another connection (in the app, another
    /// process), with the guards of Go's `db.SetTerminalAgentState`: the
    /// row's own conversation, a changed state, a later stamp. Returns
    /// whether it wrote.
    @discardableResult
    private func hookWrites(_ id: Int64, _ state: String, at offset: TimeInterval) throws -> Bool {
        let other = try DatabaseQueue(path: path)
        return try other.write { db in
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ?
                    WHERE id = ? AND kind = 'claude' AND agent_session_id IS NOT NULL
                      AND agent_state IS NOT ?
                      AND (agent_state_at IS NULL OR agent_state_at < ?)
                    """,
                arguments: [state, stamp(offset), id, state, stamp(offset)]
            )
            return db.changesCount > 0
        }
    }

    /// The SessionStart hook of a launch or a resume, with the guards of Go's
    /// `db.ClearTerminalAgentState`.
    private func sessionStartClears(_ id: Int64, at offset: TimeInterval) throws {
        let other = try DatabaseQueue(path: path)
        try other.write { db in
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = ?
                    WHERE id = ? AND kind = 'claude' AND agent_state IS NOT NULL
                      AND (agent_state_at IS NULL OR agent_state_at < ?)
                    """,
                arguments: [stamp(offset), id, stamp(offset)]
            )
        }
    }

    /// Banners a previous process left name dead runs: removed on start
    /// (once) and on quit.
    func testStartAndQuitRemoveLeftoverBanners() {
        let center = makeCenter()
        center.start()
        center.start()
        XCTAssertEqual(notifier.withdrawAllCount, 1)
        center.withdrawAllNotices()
        XCTAssertEqual(notifier.withdrawAllCount, 2)
    }

    /// The 1 s poll stays live-only: a live shell has no hooks to read.
    func testNoLiveClaudeSessionStartsNoPoll() async throws {
        let center = makeCenter()
        center.start()
        let shell = try await session(.shell)
        terminals.start(shell, fresh: true)
        // The loop follows the live agent ids, which a shell never joins.
        XCTAssertEqual(terminals.liveAgentIDs, [])
        await center.settled()
        XCTAssertEqual(log.reads, [], "nothing is read without a trigger")
        XCTAssertFalse(center.isPolling)
        XCTAssertEqual(center.statuses, [:])
    }

    /// #3459: the Workchat feed keeps no end before the first read; a failed read is no read.
    func testHasReadOnlyAfterAReadIsApplied() async throws {
        final class Fails: @unchecked Sendable { var on = true }
        let fails = Fails()
        let center = makeCenter { _ in
            if fails.on { throw CancellationError() }
            return []
        }
        XCTAssertFalse(center.hasRead)
        await center.poll()
        XCTAssertFalse(center.hasRead, "the read failed")
        fails.on = false
        await center.poll()
        XCTAssertTrue(center.hasRead)
    }

    /// A closed session changes only through its asks or a finish, so app
    /// activation, the tab appearing and an answer each read once — with no
    /// session live and no loop.
    func testActivationAndTheTabAppearingReadWithNoLiveSession() async throws {
        let center = makeCenter()
        center.start()
        let row = try await session()
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-10-03T12:00:00.000Z' WHERE id = ?",
                           arguments: [row.id])
        }
        activations.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        // The log records when a read STARTS; the statuses land when it ends.
        await center.settled()
        XCTAssertEqual(log.reads, [[]], "app activation reads")
        XCTAssertEqual(center.statuses[row.id]?.state, SessionSwitcherPresentation.State(kind: .finished, live: false),
                       "a closed finished session: a blue ring")
        XCTAssertFalse(center.isPolling, "a refresh starts no loop")

        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: terminals,
                                      agentStates: center)
        await vm.tabAppeared()
        await center.settled()
        XCTAssertEqual(log.reads.count, 2, "the Workbench tab appearing reads")
        center.stop()
        activations.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        await center.settled()
        XCTAssertEqual(log.reads.count, 2, "a stopped center no longer follows activation")
    }

    /// The owner answers a closed session's only ask: its orange ring turns
    /// grey right away, with no session live to poll.
    func testAClosedSessionsAskRingTurnsGreyWhenTheAskIsAnswered() async throws {
        let center = makeCenter()
        center.start()
        let row = try await session()
        let projectID = try XCTUnwrap(row.projectID)
        let questions = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
        let askID = try await pool.write { db in
            try TestDatabase.insertOwnerAsk(db, projectID: projectID, sessionID: row.id, payload: questions)
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: terminals,
                                      agentStates: center)
        await center.poll()
        let waiting = vm.sessionState(row)
        XCTAssertEqual(
            waiting, SessionSwitcherPresentation.State(kind: .waitingOnAsk, live: false, openAsks: 1, oldestAskID: askID)
        )
        XCTAssertEqual(SessionStatePresentation.color(for: waiting), .orange)
        XCTAssertTrue(SessionStatePresentation.isRing(waiting))
        XCTAssertEqual(SessionStatePresentation.caption(for: waiting), "Waiting for you · ask #\(askID)")

        await vm.asks.load(projectID: projectID)
        let ask = try XCTUnwrap(vm.asks.openAsks[projectID]?.first { $0.id == askID })
        vm.asks.drafts.update(askID) { $0.picks["a"] = .init(labels: ["Yes"]) }
        let reads = log.reads.count
        let delivery = await vm.asks.answer(ask)
        XCTAssertEqual(delivery, .noSession)

        XCTAssertEqual(log.reads.count, reads + 1, "the answer read the states once")
        XCTAssertEqual(vm.sessionState(row), .notStarted, "a grey ring, without waiting for a poll")
        XCTAssertFalse(center.isPolling)
    }

    /// PROJ-12 (amended 2026-10-04, board #379), wired through the
    /// stored states: an answer to a session at a permission prompt is held,
    /// and goes — pasted, then Return — on the read that shows the prompt
    /// answered.
    func testAnAnswerHeldAtAPermissionPromptGoesOnTheReadThatShowsItAnswered() async throws {
        let center = makeCenter()
        center.start()
        let row = try await session()
        let projectID = try XCTUnwrap(row.projectID)
        let questions = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
        let askID = try await pool.write { db in
            try TestDatabase.insertOwnerAsk(db, projectID: projectID, sessionID: row.id, payload: questions)
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: terminals,
                                      agentStates: center)
        terminals.start(row, fresh: true)
        let process = try XCTUnwrap(processes.last)
        try hookWrites(row.id, "approval", at: 1)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state.kind, .needsApproval)

        await vm.asks.load(projectID: projectID)
        let ask = try XCTUnwrap(vm.asks.openAsks[projectID]?.first { $0.id == askID })
        vm.asks.drafts.update(askID) { $0.picks["a"] = .init(labels: ["Yes"]) }
        let delivery = await vm.asks.answer(ask)
        XCTAssertEqual(delivery, .held)
        XCTAssertTrue(process.inputs.isEmpty)

        try hookWrites(row.id, "working", at: 2)
        await center.poll()

        // The held line goes: pasted, then Return, then the sent note.
        await untilObserved { vm.asks.answerNotices[askID]?.text == OwnerAsksViewModel.answerSentNote }
        XCTAssertEqual(process.inputs.count, 2)
        XCTAssertEqual(process.inputs.last, [0x0D])
    }

    /// `onRead` fires on every read that succeeded, changed or not, and on
    /// no failed one.
    func testOnReadFiresOnEverySuccessfulReadOnly() async throws {
        let center = makeCenter()
        var reads = 0
        center.onRead = { reads += 1 }
        _ = try await session()
        let first = await center.poll()
        let unchanged = await center.poll()
        XCTAssertTrue(first && unchanged)
        XCTAssertEqual(reads, 2, "an unchanged read too")
        log.fail = true
        let failed = await center.poll()
        XCTAssertFalse(failed)
        XCTAssertEqual(reads, 2)
    }

    /// `onResolved` fires on every resolve: a read that succeeded, one that
    /// failed (the last good rows, resolved again) and a change of the live
    /// sessions with no read.
    func testOnResolvedFiresOnEveryReadAndLivenessChange() async throws {
        let center = makeCenter()
        let resolves = CallCount()
        center.onResolved = { resolves.bump() }
        let row = try await session()
        await center.poll()
        XCTAssertEqual(resolves.value, 1, "a read")
        log.fail = true
        await center.poll()
        XCTAssertEqual(resolves.value, 2, "a failed read")
        center.start()
        XCTAssertEqual(resolves.value, 3, "following the live sessions resolves at once")
        terminals.start(row, fresh: true)
        await resolves.until(4) // a liveness change resolves
    }

    /// `onChange` fires on a change of the statuses only.
    func testOnChangeFiresOnlyWhenTheStatusesChange() async throws {
        let center = makeCenter()
        var changes = 0
        center.onChange = { changes += 1 }
        let row = try await session()
        await center.poll()
        XCTAssertEqual(changes, 1, "the first read")
        await center.poll()
        XCTAssertEqual(changes, 1, "an unchanged read")
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "working", at: 1)
        await center.poll()
        XCTAssertEqual(changes, 2)
    }

    func testPollStartsAndStopsWithLiveness() async throws {
        let ticks = LoopTicker()
        let center = makeCenter(ticks: ticks)
        center.start()
        XCTAssertFalse(center.isPolling)
        let row = try await session()
        terminals.start(row, fresh: true)
        // The loop starts with a live claude session and reads it.
        await ticks.untilParked()
        XCTAssertTrue(center.isPolling)
        XCTAssertEqual(log.reads, [[row.id]])
        await ticks.tick()
        XCTAssertEqual(log.reads, [[row.id], [row.id]], "a tick reads once more")
        processes.last?.exit(0)
        // The loop stops with the last session: its sleep ends by the cancel.
        await ticks.untilCancelled()
        XCTAssertFalse(center.isPolling)
        await center.settled()
        XCTAssertEqual(log.reads.count, 2, "no reads once nothing is live")
    }

    func testAHookWriteIsPublishedWithinATick() async throws {
        let ticks = LoopTicker()
        let center = makeCenter(ticks: ticks)
        center.start()
        let row = try await session()
        terminals.start(row, fresh: true)
        await ticks.untilParked()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.running), "the first poll ran")
        try hookWrites(row.id, "waiting", at: 1)
        await ticks.tick()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped), "the turn end shows at the next tick")
        XCTAssertEqual(center.statuses[row.id]?.title, "Release work")
        XCTAssertEqual(center.statuses[row.id]?.at, stamp(1))
        try hookWrites(row.id, "approval", at: 2)
        await ticks.tick()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.needsApproval), "approval shows")
    }

    func testAnUnchangedReadDoesNotReassignStatuses() async throws {
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "working", at: 1)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.working))
        var changed = false
        withObservationTracking { _ = center.statuses } onChange: { changed = true }
        await center.poll()
        await center.poll()
        XCTAssertFalse(changed, "an unchanged read re-renders nothing")
        try hookWrites(row.id, "waiting", at: 2)
        await center.poll()
        XCTAssertTrue(changed)
    }

    /// Decision 9 end to end: a state the previous run wrote is not shown
    /// after a Restart; the new run's first hook is.
    func testAStateFromBeforeARestartIsIgnoredAfterIt() async throws {
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "waiting", at: 1)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))

        processes.last?.exit(0)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .notStarted, "an exited session's hook state is gone")

        terminals.now = { [started] in started.addingTimeInterval(10) }
        terminals.start(row, fresh: false)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.running), "the earlier run's waiting is not trusted")
        try hookWrites(row.id, "working", at: 11)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.working))
    }

    /// A relaunch whose first state equals the previous run's last one:
    /// without the SessionStart clear the repeat is skipped and the old
    /// run's stamp is not trusted; with it the new run's state shows.
    func testTheSameStateInANewRunIsTrusted() async throws {
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        XCTAssertTrue(try hookWrites(row.id, "waiting", at: 1))
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))
        processes.last?.exit(0)

        terminals.now = { [started] in started.addingTimeInterval(10) }
        terminals.start(row, fresh: false)
        try sessionStartClears(row.id, at: 10.5)
        XCTAssertTrue(try hookWrites(row.id, "waiting", at: 11), "the new run's waiting is not a repeat")
        XCTAssertFalse(try hookWrites(row.id, "working", at: 5), "a late hook of the previous run cannot land")
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))
        XCTAssertEqual(center.statuses[row.id]?.at, stamp(11))
    }

    /// A Restart between two polls, while another session keeps the loop
    /// going: the previous run's state goes at once, not on the next tick.
    func testARestartBetweenPollsDropsThePreviousRunsState() async throws {
        let ticks = LoopTicker()
        let center = makeCenter(ticks: ticks)
        let first = try await session(title: "One")
        let second = try await session(title: "Two")
        terminals.start(first, fresh: true)
        terminals.start(second, fresh: true)
        try hookWrites(first.id, "waiting", at: 1)
        try hookWrites(second.id, "working", at: 1)
        // The loop's first poll is the only one within the test.
        center.start()
        await ticks.untilParked()
        XCTAssertEqual(center.statuses[first.id]?.state, .live(.stopped), "the first poll")
        XCTAssertEqual(log.reads.count, 1)

        processes.first?.exit(0)
        terminals.now = { [started] in started.addingTimeInterval(10) }
        terminals.start(first, fresh: false)

        // The previous run's waiting is dropped without a poll.
        await untilObserved { center.statuses[first.id]?.state == .live(.running) }
        XCTAssertEqual(center.statuses[second.id]?.state, .live(.working), "the other session keeps its state")
        XCTAssertEqual(log.reads.count, 1, "no poll ran")
    }

    /// An exit draws the finished session's blue ring at once, from the
    /// last read: a closed session changes in no other way.
    func testAnExitTurnsAFinishedDotIntoARingWithoutARead() async throws {
        let ticks = LoopTicker()
        let center = makeCenter(ticks: ticks)
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "waiting", at: 1)
        let finishedAt = stamp(0.5)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ?, finish_summary = 'Done' WHERE id = ?",
                           arguments: [finishedAt, row.id])
        }
        center.start()
        await ticks.untilParked()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.finished), "the first poll")
        processes.last?.exit(0)
        // A blue ring without a read.
        await untilObserved {
            center.statuses[row.id]?.state == SessionSwitcherPresentation.State(kind: .finished, live: false)
        }
        XCTAssertEqual(log.reads.count, 1)
        XCTAssertFalse(center.isPolling)
    }

    func testExitTurnsTheStatusNotLiveWhileOtherSessionsRun() async throws {
        let center = makeCenter()
        let first = try await session(title: "One")
        let second = try await session(title: "Two")
        terminals.start(first, fresh: true)
        terminals.start(second, fresh: true)
        try hookWrites(first.id, "waiting", at: 1)
        try hookWrites(second.id, "working", at: 1)
        await center.poll()
        XCTAssertEqual(Set(center.statuses.keys), [first.id, second.id])
        processes.first?.exit(0)
        await center.poll()
        XCTAssertEqual(center.statuses[first.id]?.state, .notStarted, "a closed workbench session keeps a status")
        XCTAssertEqual(center.statuses[second.id]?.state, .live(.working))
        XCTAssertEqual(log.reads.last, [second.id], "the live ids are what the read is given")
    }

    func testAReadFailureKeepsTheLastMapOfLiveSessions() async throws {
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "approval", at: 1)
        await center.poll()
        log.fail = true
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.needsApproval), "a failed read keeps the last map")
        processes.last?.exit(0)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .notStarted, "the last read, resolved for what is live now")
    }

    func testStartedAtIsSetOnStartAndReplacedOnRelaunch() async throws {
        let row = try await session()
        terminals.start(row, fresh: true)
        XCTAssertEqual(terminals.startedAt[row.id], started)
        XCTAssertEqual(terminals.liveAgentIDs, [row.id])
        processes.last?.exit(0)
        XCTAssertEqual(terminals.liveAgentIDs, [])
        terminals.now = { [started] in started.addingTimeInterval(60) }
        terminals.start(row, fresh: false)
        XCTAssertEqual(terminals.startedAt[row.id], started.addingTimeInterval(60))
        await terminals.close(sessionID: row.id)
        XCTAssertNil(terminals.startedAt[row.id], "forgotten with the session")
    }

    /// House rule: the poll lives on AppState, so a state change is still
    /// published while the owner is on another tab.
    func testTheCenterLivesOnAppStateAndPollsWithTheTabNotShown() async throws {
        let appState = AppState()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.terminalCenter.shell = { "/bin/zsh" }
        appState.terminalCenter.transcriptExists = { _ in true }
        appState.terminalCenter.now = { [started] in started }
        let sessionNotifier = RecordingSessionNotifier()
        appState.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: sessionNotifier
        )
        defer {
            appState.sessionAgentStateCenter?.stop()
            appState.workbenchNotificationCenter?.stop()
        }
        let center = try XCTUnwrap(appState.sessionAgentStateCenter)
        center.isAppActive = { false }
        let ticker = LoopTicker()
        center.sleep = ticker.sleep
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        XCTAssertTrue(vm.agentStates === center, "the VM reads the AppState-owned center")

        appState.selectedDestination = .workbench
        let row = try await session()
        appState.selectedDestination = .inbox
        appState.terminalCenter.start(row, fresh: true)
        // The loop's first read has run and found nothing yet; the state is
        // written after it, so a later tick of the poll is what reads it.
        await ticker.untilParked()
        XCTAssertNotEqual(center.statuses[row.id]?.state, .live(.stopped))
        try hookWrites(row.id, "waiting", at: 1)
        await ticker.tick()
        // Published with the Workbench tab not shown.
        await untilObserved { center.statuses[row.id]?.state == .live(.stopped) }
        XCTAssertEqual(sessionNotifier.posted.map(\.sessionID), [row.id], "announced with the tab not shown")
        appState.selectedDestination = .workbench
        XCTAssertEqual(vm.sessionState(row), .live(.stopped))
    }

    /// #411 §10: `initWorkbenches` hands its CLI runner to the center as the
    /// probe runner — without it no stale count is ever probed and the suite
    /// stays green. A counted `waiting` reported long ago, one poll: exactly
    /// one `workbench session-probe` call.
    func testInitWorkbenchesWiresTheProbeRunner() async throws {
        let appState = AppState()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.terminalCenter.shell = { "/bin/zsh" }
        appState.terminalCenter.transcriptExists = { _ in true }
        appState.terminalCenter.now = { [started] in started }
        let runner = ScriptedProbeRunner(json: ProbeAnswer.ran("busy"))
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        defer {
            appState.sessionAgentStateCenter?.stop()
            appState.workbenchNotificationCenter?.stop()
        }
        let center = try XCTUnwrap(appState.sessionAgentStateCenter)
        center.isAppActive = { false }
        let row = try await session()
        appState.terminalCenter.start(row, fresh: true)
        let (stateAt, reportedAt) = (stamp(1), stamp(2))
        try await pool.write { db in
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
                        agent_background = 2, agent_background_at = ? WHERE id = ?
                    """,
                arguments: [stateAt, reportedAt, row.id]
            )
        }

        await center.poll()

        await center.settled() // the stale count is probed
        XCTAssertEqual(runner.invocations, [[
            "workbench", "session-probe", "--workbench", String(try XCTUnwrap(row.projectID)), "--session", String(row.id)
        ]])
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.background, backgroundAgents: 2), "busy keeps the count")
    }

    /// Owner asks v2 Part 5.2: `initWorkbenches` wires the escalation to
    /// the agent-state reads. A live session holding a question recorded
    /// while the owner is in no session, one read: one `escalate-question`.
    func testInitWorkbenchesWiresTheChatQuestionEscalation() async throws {
        let appState = AppState()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.terminalCenter.shell = { "/bin/zsh" }
        appState.terminalCenter.transcriptExists = { _ in true }
        appState.terminalCenter.now = { [started] in started }
        appState.mainWindowIsKey = { false }
        let runner = SignallingRunner(FakeCLIRunner(stdout: Data(#"{"ok":true,"outcome":"gone"}"#.utf8)))
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        defer {
            appState.chatQuestionEscalator?.stop()
            appState.ownerPresenceCenter?.stop()
            appState.sessionAgentStateCenter?.stop()
            appState.workbenchNotificationCenter?.stop()
        }
        let center = try XCTUnwrap(appState.sessionAgentStateCenter)
        center.isAppActive = { false }
        let row = try await session()
        appState.terminalCenter.start(row, fresh: true)
        // Recorded now: after the presence center started, so the owner,
        // in no session, was already away (E10b).
        let asked = SessionAgentStatus.formatStamp(Date())
        try await pool.write { db in
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?,
                        chat_question = '{"question":"Red or orange?","options":[]}', chat_question_at = ?
                    WHERE id = ?
                    """,
                arguments: [asked, asked, row.id]
            )
        }

        await center.poll()

        let isEscalation: @Sendable ([String]) -> Bool = { $0.starts(with: ["workbench", "escalate-question"]) }
        await runner.until { $0.contains(where: isEscalation) } // the read escalates
        await center.settled()
        XCTAssertEqual(runner.calls.filter(isEscalation), [[
            "workbench", "escalate-question", "--workbench", String(try XCTUnwrap(row.projectID)),
            "--session", String(row.id), "--at", asked, "--reason", "away"
        ]])
    }

    // MARK: - Notices

    func testCodexScreenControlsPresentationWhileHookApprovalStillHoldsInput() async throws {
        let row = try await session(.codex)
        let control = FakeSessionHostTransport()
        let terminal = FakeSessionHostTransport()
        var transports = [control, terminal]
        let client = SessionHostClient(socketPath: "/tmp/test.sock", cliPath: { nil }, makeTransport: { _ in
            transports.removeFirst()
        })
        _ = await client.ensureRunning()
        terminals.sessionHost = client
        // swiftlint:disable:next discouraged_optional_boolean
        func info(_ prompt: Bool?, run: String = "current") -> SessionHostSessionInfo {
            .init(row: row.id, run: run, pid: 0, startedAtMs: Int64(started.timeIntervalSince1970 * 1000),
                  exited: false, code: nil, launch: 1, codexPermissionPrompt: prompt)
        }
        terminals.adopt(row, info: info(nil))
        await terminal.untilSent(.attach)
        terminal.push(.json(.attached, info(nil)))
        let stateAt = stamp(1)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET agent_state = 'approval', agent_state_at = ? WHERE id = ?",
                           arguments: [stateAt, row.id])
        }
        let center = makeCenter()
        control.listed = [info(false)]
        _ = await center.poll()
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .working)
        XCTAssertNil(center.displayStatuses[row.id]?.at)
        XCTAssertEqual(center.statuses[row.id]?.state.kind, .needsApproval)
        XCTAssertTrue(notifier.posted.isEmpty)
        try await assertCodexHandoffHeld(row, center: center, transport: terminal)

        control.listed = [info(true)]
        _ = await center.poll()
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .needsApproval)
        XCTAssertEqual(notifier.posted.count, 1)
        control.listed = [info(false)]
        _ = await center.poll()
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .working)
        XCTAssertFalse(notifier.withdrawn.isEmpty)

        for reports in [[info(nil)], [info(false, run: "old")], [info(false), info(false, run: "other")]] {
            control.listed = reports
            _ = await center.poll()
            XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .needsApproval)
        }
        control.listed = [info(false)]
        control.failedLists = 1
        _ = await center.poll()
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .needsApproval)
        try await assertOlderScreenCannotReturnAfterFailedRead(row)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?", arguments: [row.id])
        }
        control.listed = [info(true)]
        _ = await center.poll()
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .needsApproval)
        XCTAssertEqual(center.statuses[row.id]?.state.kind, .needsApproval)
        terminal.push(.json(.exit, SessionHostExit(code: 0)))
    }

    private func assertOlderScreenCannotReturnAfterFailedRead(_ row: TerminalSession) async throws {
        let startedRead = CallCount()
        let resumeRead = CallCount()
        let stored = try await pool.read { db in try TerminalSessionQueries.fetchAgentStates(db, liveIDs: [row.id]) }
        let reader: SessionAgentStateCenter.Reader = { _ in
            await startedRead.bump()
            if await startedRead.value == 1 {
                await resumeRead.until(1)
                return stored
            }
            throw CancellationError()
        }
        let center = makeCenter(read: reader)
        let first = Task { await center.poll() }
        await startedRead.until(1)
        let second = await center.poll()
        XCTAssertFalse(second)
        resumeRead.bump()
        let firstSucceeded = await first.value
        XCTAssertTrue(firstSucceeded)
        XCTAssertEqual(center.displayStatuses[row.id]?.state.kind, .needsApproval)
    }

    private func assertCodexHandoffHeld(
        _ row: TerminalSession, center: SessionAgentStateCenter, transport: FakeSessionHostTransport
    ) async throws {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: terminals, agentStates: center)
        let projectID = try XCTUnwrap(row.projectID)
        vm.terminalSessions = [projectID: [row]]
        let project = try await pool.read { db in try XCTUnwrap(try WorkbenchQueries.fetch(db, id: projectID)) }
        let handoff = CodeHandoffCenter()
        handoff.terminalCenter = terminals
        handoff.workbenches = vm
        handoff.handQuery("why", project: project, origin: .init(path: "", line: 0, selection: nil))
        XCTAssertEqual(vm.sessionState(row).kind, .working)
        XCTAssertEqual(handoff.choices(workbenchID: projectID).map(\.isWaitingForApproval), [true])
        XCTAssertEqual(handoff.defaultTarget(workbenchID: projectID), .newSession(vm.defaultAgent))
        let sent = await handoff.send(to: .session(row.id), workbenchID: projectID)
        XCTAssertFalse(sent)
        XCTAssertTrue(transport.sent(.input).isEmpty)
        XCTAssertTrue(transport.sent(.inputTo).isEmpty)
        XCTAssertTrue(transport.sent(.deliver).isEmpty)
    }

    // MARK: - Terminal dialogs (#3700)

    private func openDialog(_ row: TerminalSession, _ call: String, at offset: TimeInterval) async throws -> Int64 {
        let created = stamp(offset)
        return try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, status, created_at, terminal_call_id)
                VALUES (?, ?, 'mcp__computer-use__request_access', 'pending', ?, ?)
                """, arguments: [row.id, row.projectID, created, call])
            return db.lastInsertedRowID
        }
    }

    /// The app's own reader and a live session that needs approval since
    /// second 1, with the control its card reads through.
    private func dialogFixture(_ clock: ManualClock) async throws -> (SessionAgentStateCenter, TerminalSession, SessionControl) {
        let now: @Sendable () -> Date = { clock.now }
        let center = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: terminals, notifier: notifier, routes: TestNotificationRoutes().store,
            notificationCenter: activations, clock: now
        )
        center.sleep = LoopTicker().sleep
        centers.append(center)
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "approval", at: 1)
        let control = SessionControl(
            dbPool: pool, terminalCenter: terminals, lineDelivery: SessionLineDelivery(terminalCenter: terminals),
            status: { [weak center] in center?.statuses[$0] }, now: now
        )
        return (center, row, control)
    }

    /// PROJ-12: a tool change its hook could not write (Go
    /// `db.KeepToolChange`) leaves the calls unknown until it is applied. One
    /// of an agent started inside this session's terminal does not: it has the
    /// row's id and another kind.
    func testProj12_KeptToolChangeReadsAsAnOpenCall() async throws {
        let clock = ManualClock(started.addingTimeInterval(20))
        let (center, row, _) = try await dialogFixture(clock)
        await center.poll()
        XCTAssertFalse(try XCTUnwrap(center.statuses[row.id]).toolCallOpen)

        let session = URL(fileURLWithPath: pool.path).deletingLastPathComponent().appendingPathComponent("sessions/\(row.id)")
        func keep(_ kind: String) throws -> URL {
            let tools = session.appendingPathComponent("tools-\(kind)")
            try FileManager.default.createDirectory(at: tools, withIntermediateDirectories: true)
            let kept = tools.appendingPathComponent("\(Int64(started.timeIntervalSince1970 * 1000) + 10_000)-a1.json")
            try Data("{}".utf8).write(to: kept)
            return kept
        }
        _ = try keep("other")
        await center.poll()
        XCTAssertFalse(try XCTUnwrap(center.statuses[row.id]).toolCallOpen, "another agent's change")

        let kept = try keep(row.kind.rawValue)
        await center.poll()
        XCTAssertTrue(try XCTUnwrap(center.statuses[row.id]).toolCallOpen)

        try FileManager.default.removeItem(at: kept)
        await center.poll()
        XCTAssertFalse(try XCTUnwrap(center.statuses[row.id]).toolCallOpen)
    }

    /// A hook that keeps its change while the rows are read is not missed,
    /// nor is one applied and removed meanwhile: the newer of two looks counts.
    func testProj12_ToolChangesKeptDuringTheRowReadCount() async throws {
        let kept = Date(timeIntervalSince1970: 1_790_000_005)
        for (name, before, after) in [("kept meanwhile", [:], [7: kept]), ("removed meanwhile", [7: kept], [:]),
                                      ("a newer one", [7: kept.addingTimeInterval(-3)], [7: kept])] as [(String, [Int64: Date], [Int64: Date])] {
            func own(_ files: [Int64: Date]) -> [Int64: [String: Date]] { files.mapValues { ["agy": $0, "other": .distantFuture] } }
            var files = own(before)
            let rows = try await SessionAgentStateCenter.rowsWithKeptChanges(unrecorded: { files }, rows: {
                files = own(after)
                return [SessionAgentStateRow(id: 7, projectID: 1, title: "S", agentState: nil, agentStateAt: nil, workbenchName: nil,
                                             kind: "agy")]
            })
            XCTAssertEqual(rows.map(\.toolsUnrecordedAt), [kept], name)
        }
    }

    /// The state is Needs approval already when a dialog opens, and nothing
    /// in the row changes any more: the poll's clock alone brings its card.
    func testADialogOverAnApprovalIsReadOncePastTheDelay() async throws {
        let clock = ManualClock(started.addingTimeInterval(12.5))
        let (center, row, control) = try await dialogFixture(clock)
        let dialog = try await openDialog(row, "toolu_D", at: 10)
        await center.poll()
        let before = try XCTUnwrap(center.statuses[row.id])
        XCTAssertEqual(before.state.kind, .needsApproval)
        XCTAssertTrue(before.terminalDialog, "lines are held before the card shows")
        let hidden = try await control.pendingPermission(row.id)
        XCTAssertNil(hidden, "2.5 s old")

        clock.now = started.addingTimeInterval(13.1)
        await center.poll()

        let after = try XCTUnwrap(center.statuses[row.id])
        XCTAssertEqual(after.at, before.at)
        XCTAssertEqual(after.state.kind, before.state.kind)
        XCTAssertNotEqual(WorkchatModel.PermissionReadKey(before), WorkchatModel.PermissionReadKey(after))
        let shown = try await control.pendingPermission(row.id)
        XCTAssertEqual(shown?.id, dialog)
    }

    /// Two dialogs, the one on the card ends: kind, stamp and the open flag
    /// stay the same, and the card turns to the other.
    func testTheOlderDialogIsReadWhenTheNewerEnds() async throws {
        let clock = ManualClock(started.addingTimeInterval(20))
        let (center, row, control) = try await dialogFixture(clock)
        let older = try await openDialog(row, "toolu_A", at: 10)
        let newer = try await openDialog(row, "toolu_B", at: 11)
        await center.poll()
        let before = try XCTUnwrap(center.statuses[row.id])
        let first = try await control.pendingPermission(row.id)
        XCTAssertEqual(first?.id, newer)

        try await pool.write { db in
            try db.execute(sql: "UPDATE permission_requests SET status = 'answered_on_mac' WHERE id = ?", arguments: [newer])
        }
        await center.poll()

        let after = try XCTUnwrap(center.statuses[row.id])
        XCTAssertEqual(after.at, before.at)
        XCTAssertEqual(after.terminalDialog, before.terminalDialog)
        XCTAssertNotEqual(WorkchatModel.PermissionReadKey(before), WorkchatModel.PermissionReadKey(after))
        let shown = try await control.pendingPermission(row.id)
        XCTAssertEqual(shown?.id, older)
    }

    /// The hand-off refuses a session whose call may be drawing a dialog,
    /// though its state still says working.
    func testCodeHandoffRefusesASessionWithATerminalDialog() async throws {
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "working", at: 1)
        _ = try await openDialog(row, "toolu_D", at: 2)
        let center = makeCenter()
        await center.poll()
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: terminals, agentStates: center)
        let projectID = try XCTUnwrap(row.projectID)
        vm.terminalSessions = [projectID: [row]]
        let project = try await pool.read { db in try XCTUnwrap(try WorkbenchQueries.fetch(db, id: projectID)) }
        let handoff = CodeHandoffCenter()
        handoff.terminalCenter = terminals
        handoff.workbenches = vm
        handoff.handQuery("why", project: project, origin: .init(path: "", line: 0, selection: nil))
        XCTAssertEqual(vm.sessionState(row).kind, .working)
        XCTAssertEqual(handoff.choices(workbenchID: projectID).map(\.isWaitingForApproval), [true])

        let sent = await handoff.send(to: .session(row.id), workbenchID: projectID)

        XCTAssertFalse(sent)
        XCTAssertTrue(processes.flatMap(\.inputs).isEmpty)
    }

    func testATransitionWithTheAppInactivePostsOneNotice() async throws {
        let center = makeCenter()
        let row = try await session(title: "Release work")
        terminals.start(row, fresh: true)
        await center.poll()
        try hookWrites(row.id, "waiting", at: 1)
        await center.poll()
        await center.poll()
        XCTAssertEqual(notifier.posted, [.init(sessionID: row.id, workbenchID: try XCTUnwrap(row.projectID),
                                               title: "Release work is idle", body: "acme", kind: .agentSessionStopped)])
        XCTAssertEqual(notifier.posted.first?.identifier, "workbench-session-\(row.id)")
        try hookWrites(row.id, "approval", at: 2)
        await center.poll()
        XCTAssertEqual(notifier.posted.map(\.title).last, "Release work needs approval")
        XCTAssertEqual(notifier.posted.count, 2)
    }

    func testTheAppActivePostsNothingAndDoesNotReplayLater() async throws {
        appActive = true
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "waiting", at: 1)
        await center.poll()
        appActive = false
        await center.poll()
        XCTAssertEqual(notifier.posted, [], "the transition seen while active is not replayed")
        try hookWrites(row.id, "approval", at: 2)
        await center.poll()
        XCTAssertEqual(notifier.posted.count, 1, "the next transition is announced")
    }

    func testRouteOffOrPausePostsNothing() async throws {
        let off = NotificationRoute(mac: false, phone: true)
        var paused = NotificationSettingsSnapshot.defaults
        paused.pausedMac = true
        let cases = [
            ("route off", TestNotificationRoutes(routes: [.agentPermission: off, .agentSessionStopped: off,
                                                          .agentSessionFailed: off])),
            ("paused", TestNotificationRoutes(settings: paused))
        ]
        for (label, routes) in cases {
            let center = makeCenter(routes: routes.store)
            let row = try await session()
            terminals.start(row, fresh: true)
            try hookWrites(row.id, "waiting", at: 1)
            await center.poll()
            XCTAssertEqual(notifier.posted, [], label)
            center.stop()
        }
    }

    func testBackToWorkingWithdrawsTheBanner() async throws {
        let center = makeCenter()
        let row = try await session()
        terminals.start(row, fresh: true)
        try hookWrites(row.id, "waiting", at: 1)
        await center.poll()
        try hookWrites(row.id, "working", at: 2)
        await center.poll()
        XCTAssertEqual(notifier.withdrawn, ["workbench-session-\(row.id)"])
        try hookWrites(row.id, "waiting", at: 3)
        await center.poll()
        processes.last?.exit(0)
        await center.poll()
        XCTAssertEqual(notifier.posted.count, 2)
        XCTAssertEqual(notifier.withdrawn.count, 2, "a session that stops takes its banner away")
    }

    /// #411: a count lowered to zero ends on the center's clock, with no
    /// write — the same row read again past the grace publishes Stopped and
    /// announces it once.
    func testBackgroundEndsOnTheClockWithoutAWrite() async throws {
        let row = try await session(title: "Release work")
        terminals.start(row, fresh: true)
        let reported = started.addingTimeInterval(2)
        let stored = SessionAgentStateRow(
            id: row.id, projectID: row.projectID, title: "Release work", agentState: "waiting",
            agentStateAt: stamp(1), workbenchName: "acme", agentBackground: 0, agentBackgroundAt: stamp(2)
        )
        let clock = ManualClock(reported.addingTimeInterval(60))
        let center = makeCenter(read: { _ in [stored] }, clock: { clock.now })
        var changes = 0
        center.onChange = { changes += 1 }
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.background))
        XCTAssertEqual(notifier.posted, [], "background is not announced")
        changes = 0

        clock.now = reported.addingTimeInterval(121)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))
        XCTAssertEqual(center.statuses[row.id]?.at, stamp(1))
        XCTAssertEqual(changes, 1)
        XCTAssertEqual(notifier.posted, [.init(sessionID: row.id, workbenchID: try XCTUnwrap(row.projectID),
                                               title: "Release work is idle", body: "acme", kind: .agentSessionStopped)])
        await center.poll()
        XCTAssertEqual(notifier.posted.count, 1, "announced once")
    }

    /// Ask #1217 (board #1712): a turn that ends with only a background
    /// shell running is announced at once — the row still reads Background
    /// task running — and the shell's end on the clock (the shell cap, no
    /// write) is no second notice.
    func testAShellsOnlyTurnEndIsAnnouncedAtOnce() async throws {
        let row = try await session(title: "Release work")
        terminals.start(row, fresh: true)
        let stored = SessionAgentStateRow(
            id: row.id, projectID: row.projectID, title: "Release work", agentState: "waiting",
            agentStateAt: stamp(1), workbenchName: "acme", agentBackground: 0, agentBackgroundAt: stamp(1),
            agentBackgroundShells: 1
        )
        let clock = ManualClock(started.addingTimeInterval(60))
        let center = makeCenter(read: { _ in [stored] }, clock: { clock.now })
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.background, backgroundShells: 1))
        XCTAssertEqual(notifier.posted, [.init(sessionID: row.id, workbenchID: try XCTUnwrap(row.projectID),
                                               title: "Release work is idle", body: "acme", kind: .agentSessionStopped)],
                       "the turn end is announced while the shell runs")

        clock.now = started.addingTimeInterval(1 + SessionBackgroundPolicy.shellCap + 1)
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))
        XCTAssertEqual(notifier.posted.count, 1, "the shell's end at the same stamp: no second notice")
    }

    /// The row a background test reads, which a fake Go write changes.
    private final class StoredRow: @unchecked Sendable {
        private let lock = NSLock()
        private var value: SessionAgentStateRow

        init(_ value: SessionAgentStateRow) { self.value = value }

        var row: SessionAgentStateRow {
            get { lock.withLock { value } }
            set { lock.withLock { value = newValue } }
        }
    }

    private func backgroundRow(_ row: TerminalSession) -> SessionAgentStateRow {
        SessionAgentStateRow(
            id: row.id, projectID: row.projectID, title: "Release work", agentState: "waiting",
            agentStateAt: stamp(1), workbenchName: "acme", agentBackground: 2, agentBackgroundAt: stamp(2)
        )
    }

    /// #411 §10: a count silent for 30 minutes is probed; the CLI ends it
    /// (the only writer), the center reads the row again at once and
    /// announces Stopped once.
    func testAProbeThatEndsTheCountPostsOneStoppedNotice() async throws {
        let row = try await session(title: "Release work")
        terminals.start(row, fresh: true)
        let stored = StoredRow(backgroundRow(row))
        let runner = ScriptedProbeRunner {
            // What Go's compare-and-clear leaves.
            stored.row.agentBackground = nil
            return Data(ProbeAnswer.ran("idle", ended: true).utf8)
        }
        let clock = ManualClock(started.addingTimeInterval(2 + 31 * 60))
        let center = makeCenter(read: { _ in [stored.row] }, clock: { clock.now },
                                probeRunner: runner)
        await center.poll()
        await center.settled()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped), "the probe ends the count and the center reads it")
        XCTAssertEqual(runner.invocations, [[
            "workbench", "session-probe", "--workbench", String(try XCTUnwrap(row.projectID)), "--session", String(row.id)
        ]])
        XCTAssertEqual(center.statuses[row.id]?.at, stamp(1))
        XCTAssertEqual(notifier.posted, [.init(sessionID: row.id, workbenchID: try XCTUnwrap(row.projectID),
                                               title: "Release work is idle", body: "acme", kind: .agentSessionStopped)])
        clock.now = clock.now.addingTimeInterval(3600)
        await center.poll()
        XCTAssertEqual(notifier.posted.count, 1, "announced once")
        XCTAssertEqual(runner.invocations.count, 1, "no count, no probe")
    }

    /// #411 §10 (F24): two probes that cannot run show the count over —
    /// Stopped, one notice — while the row never changes; a new report
    /// brings Agents working back.
    func testTwoFailedProbesShowStoppedOnceWithoutAWrite() async throws {
        let row = try await session(title: "Release work")
        terminals.start(row, fresh: true)
        let stored = StoredRow(backgroundRow(row))
        let runner = ScriptedProbeRunner(json: ProbeAnswer.failed)
        let clock = ManualClock(started.addingTimeInterval(2 + 31 * 60))
        let center = makeCenter(read: { _ in [stored.row] }, clock: { clock.now },
                                probeRunner: runner)
        await center.poll()
        await center.settled()
        XCTAssertEqual(runner.invocations.count, 1, "the first probe runs")
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.background, backgroundAgents: 2),
                       "one failed probe changes nothing")
        XCTAssertEqual(notifier.posted, [])

        clock.now = clock.now.addingTimeInterval(SessionBackgroundProber.retryAfter)
        await center.poll()
        await center.settled()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped), "two failed probes show the count over")
        XCTAssertEqual(stored.row, backgroundRow(row), "nothing written")
        XCTAssertEqual(notifier.posted, [.init(sessionID: row.id, workbenchID: try XCTUnwrap(row.projectID),
                                               title: "Release work is idle", body: "acme", kind: .agentSessionStopped)])
        clock.now = clock.now.addingTimeInterval(SessionBackgroundProber.retryAfter)
        await center.poll()
        await center.settled()
        XCTAssertEqual(runner.invocations.count, 2, "shown over: no 60 s retry")
        clock.now = clock.now.addingTimeInterval(SessionBackgroundPolicy.staleAfter - SessionBackgroundProber.retryAfter)
        await center.poll()
        await center.settled()
        XCTAssertEqual(runner.invocations.count, 3, "the probe is tried again at the 30-minute cadence")
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.stopped))
        XCTAssertEqual(notifier.posted.count, 1, "announced once")

        stored.row.agentBackgroundAt = stamp(clock.now.timeIntervalSince(started))
        await center.poll()
        XCTAssertEqual(center.statuses[row.id]?.state, .live(.background, backgroundAgents: 2),
                       "a new report is a new count")
    }

    // MARK: - Views

    func testThePanelRowShowsTheAgentStateOrTheAge() async throws {
        let created = try await session()
        let stampAgo = ISO8601DateFormatter().string(from: Date().addingTimeInterval(-(5 * 60 + 3)))
        let session = try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?",
                           arguments: [stampAgo, created.id])
            return try XCTUnwrap(TerminalSessionQueries.fetch(db, id: created.id))
        }
        let id = session.id
        let status = SessionAgentStatus(sessionID: id, workbenchID: session.projectID, workbenchName: "acme",
                                        title: session.title, state: .live(.stopped), at: "t")
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in })

        let waiting = SessionSwitcherPresentation.rows([session], liveIDs: [id], statuses: [id: status], now: Date())[0]
        let live = TerminalSessionRow(row: waiting, actions: actions)
        let label = try live.inspect().find(SessionStateLabel.self)
        XCTAssertNoThrow(try label.find(text: "Idle"))
        XCTAssertEqual(try label.find(ViewType.Image.self).actualImage().name(), "pause.fill")
        XCTAssertEqual(try label.hStack().accessibilityLabel().string(), "Idle", "the caption is read out")
        let dot = try live.inspect().find(SessionLiveDot.self)
        XCTAssertEqual(try dot.actualView().state, .live(.stopped))
        XCTAssertEqual(try dot.find(ViewType.Image.self).foregroundStyleShapeStyle(Color.self), .secondary)
        XCTAssertTrue(try dot.accessibilityHidden(), "VoiceOver hears the state once, from the label")

        let dead = SessionSwitcherPresentation.rows([session], liveIDs: [], statuses: [id: status], now: Date())[0]
        let idle = TerminalSessionRow(row: dead, actions: actions)
        XCTAssertNoThrow(try idle.inspect().find(text: "Not running · 5m"))
        XCTAssertNoThrow(try idle.inspect().find(viewWithAccessibilityLabel: "Not running · 5m"), "the age is read")
        XCTAssertThrowsError(try idle.inspect().find(text: "Idle"))
        XCTAssertThrowsError(try idle.inspect().find(SessionStateLabel.self).find(ViewType.Image.self), "no glyph")
    }

    /// The row's hover action (#712 spec §5, artboard D): **Review Branch**
    /// on a Ready-to-check row only; the row menu's item is there for both.
    func testAReadyToCheckRowOffersReviewBranchOnHover() async throws {
        let session = try await session()
        let id = session.id
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }, reviewChanges: { _ in })
        func hoverLabels(_ state: SessionSwitcherPresentation.State) throws -> [String] {
            let status = SessionAgentStatus(sessionID: id, workbenchID: session.projectID, workbenchName: "acme",
                                            title: session.title, state: state, at: "t")
            let row = SessionSwitcherPresentation.rows([session], liveIDs: [id], statuses: [id: status], now: Date())[0]
            let view = TerminalSessionRow(row: row, actions: actions, showsDelete: true)
            return try view.inspect().findAll(ViewType.Button.self).compactMap { try? $0.accessibilityLabel().string() }
        }
        let ready = try hoverLabels(.live(.readyToCheck, openAsks: 1, openQuestionAsks: 0, openReviewAsks: 1))
        let stopped = try hoverLabels(.live(.stopped))
        XCTAssertFalse(ready.contains("Review"), "\(ready)")
        XCTAssertEqual(ready.filter { $0 == "Review Branch" }.count,
                       stopped.filter { $0 == "Review Branch" }.count + 1, "ready: \(ready), stopped: \(stopped)")
    }

    func testTheHoverReviewButtonOpensThatSessionsReview() async throws {
        let session = try await session()
        var reviewed: [Int64] = []
        let status = SessionAgentStatus(sessionID: session.id, workbenchID: session.projectID, workbenchName: "acme",
                                        title: session.title, state: .live(.readyToCheck, openAsks: 1), at: "t")
        let row = SessionSwitcherPresentation.rows([session], liveIDs: [session.id], statuses: [session.id: status],
                                                   now: Date())[0]
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in },
                                        reviewChanges: { reviewed.append($0.id) })
        let button = try TerminalSessionRow(row: row, actions: actions, showsDelete: true).inspect()
            .find(ViewType.Button.self) { (try? $0.accessibilityLabel().string()) == "Review Branch" }
        XCTAssertEqual(try button.help().string(), "Review Branch")
        try button.tap()
        XCTAssertEqual(reviewed, [session.id])
    }

    func testTheDotColourAndLabelPerState() throws {
        let expected: [(SessionSwitcherPresentation.State, Color, String, String)] = [
            (.live(.running), .green, "Running", "circle.fill"),
            (.live(.working), .green, "Working", "circle.fill"),
            (.live(.stopped), .secondary, "Idle", "circle.fill"),
            (.live(.waitingOnAsk, openAsks: 1), .orange, "Waiting for you", "circle.fill"),
            (.live(.waitingOnAsk, openAsks: 2, oldestAskID: 12), .orange, "Waiting for you · ask #12 · 2 asks", "circle.fill"),
            (SessionSwitcherPresentation.State(kind: .waitingOnAsk, live: false, openAsks: 1, oldestAskID: 3), .orange,
             "Waiting for you · ask #3", "circle"),
            (SessionSwitcherPresentation.State(kind: .finished, live: false, openAsks: 1), .orange,
             "Finished · 1 ask open", "circle"),
            (.live(.needsApproval), .orange, "Needs approval", "circle.fill"),
            (.live(.failed, error: "rate_limit"), .red, "Error: rate limit", "circle.fill"),
            (.live(.finished), .blue, "Finished", "circle.fill"),
            (SessionSwitcherPresentation.State(kind: .finished, live: false), .blue, "Finished", "circle"),
            (.notStarted, .secondary, "Not running", "circle")
        ]
        for (state, color, label, symbol) in expected {
            let image = try SessionLiveDot(state: state).inspect().find(ViewType.Image.self)
            XCTAssertEqual(try image.foregroundStyleShapeStyle(Color.self), color, "\(state)")
            XCTAssertEqual(try image.actualImage().name(), symbol, "\(state)")
            XCTAssertNoThrow(try SessionLiveDot(state: state).inspect().find(viewWithAccessibilityLabel: label))
        }
    }
}
