import XCTest
import GRDB
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Plays Go's half of `automations session-launched` / `session-ended`
/// against the test database (`AttachAutomationSessionStep`,
/// `EndAutomationSessionStep`, simplified), and records every call. A held
/// call waits for `release()`. No process is spawned.
private final class GoStandIn: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let pool: DatabasePool
    private var calls: [[String]] = []
    private var attachAnswer = true
    private var endFailures = 0
    private var gate: AsyncGate?
    private let signal = StateSignal()

    init(pool: DatabasePool) {
        self.pool = pool
    }

    /// Returns once `condition` holds over the recorded calls — this stand-in's
    /// own signal, no clock.
    func until(_ condition: @escaping @Sendable ([[String]]) -> Bool) async {
        await signal.until { [self] in condition(invocations) }
    }

    /// The automations calls so far (other CLI calls the AppState wiring
    /// makes are answered `{}` and not recorded).
    var invocations: [[String]] { lock.withLock { calls } }

    /// `session-launched` answers `{"attached": false}` and attaches nothing.
    func refuseAttach() { lock.withLock { attachAnswer = false } }

    /// The next `n` `session-ended` calls fail like a CLI that did not run.
    func failEnds(_ n: Int) { lock.withLock { endFailures = n } }

    /// From now on each `session-launched` waits for `release()`.
    func holdAttach() -> AsyncGate {
        let gate = AsyncGate()
        lock.withLock { self.gate = gate }
        return gate
    }

    func run(args: [String]) async throws -> Data {
        guard args.first == "automations" else { return Data("{}".utf8) }
        lock.withLock { calls.append(args) }
        signal.changed()
        let flag = { (name: String) in args.firstIndex(of: name).flatMap { Int64(args[$0 + 1]) } ?? 0 }
        switch args[1] {
        case "session-launched":
            if let gate = lock.withLock({ gate }) { await gate.wait() }
            guard lock.withLock({ attachAnswer }) else { return Data(#"{"attached":false}"#.utf8) }
            let (step, session) = (flag("--step"), flag("--session"))
            try await pool.write { db in
                try db.execute(sql: "UPDATE automation_run_steps SET session_id = ? WHERE id = ?", arguments: [session, step])
                try db.execute(sql: """
                    UPDATE automation_runs SET waiting_reason = 'session'
                    WHERE id = (SELECT run_id FROM automation_run_steps WHERE id = ?)
                    """, arguments: [step])
            }
            return Data(#"{"attached":true}"#.utf8)
        case "session-ended":
            let failing = lock.withLock { () -> Bool in
                guard endFailures > 0 else { return false }
                endFailures -= 1
                return true
            }
            if failing { throw CLIRunnerError.binaryNotFound }
            let step = flag("--step")
            let status = args.contains("stopped") ? "ok" : "error"
            try await pool.write { db in
                try db.execute(sql: "UPDATE automation_run_steps SET status = ? WHERE id = ? AND status = 'waiting'",
                               arguments: [status, step])
            }
            return Data(#"{"ended":true}"#.utf8)
        default:
            return Data("{}".utf8)
        }
    }
}

private struct LaunchFailure: LocalizedError {
    let errorDescription: String?
}

/// Stands in for `WorkbenchesViewModel.startAutomationSession`: writes the
/// session row with the run marker (before any launch check, as the real
/// one does), then fails when told to, or waits on a gate. `live` plays the
/// terminal center's running sessions: a launch that goes through runs.
/// Observable, so a test waits for a call with `untilObserved`.
@MainActor
@Observable
private final class FakeStarter {
    @ObservationIgnored private let pool: DatabasePool
    var calls: [PendingSessionRequest] = []
    /// The rows written so far (a call cancelled before its write has none).
    var created: [Int64] = []
    var failure: String?
    var gate: AsyncGate?
    var live: Set<Int64> = []

    init(pool: DatabasePool) {
        self.pool = pool
    }

    func start(_ r: PendingSessionRequest) async throws -> TerminalSession {
        calls.append(r)
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: r.projectID, kind: .claude, title: r.title, folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: r.runID
            ))
        }
        created.append(row.id)
        if let gate { await gate.wait() }
        // As GRDB and the CLI runner do once the launch is cancelled.
        try Task.checkCancellation()
        if let failure { throw LaunchFailure(errorDescription: failure) }
        live.insert(row.id)
        return row
    }
}

/// Counts the loop's sleeps; each lasts until the loop is stopped (its task
/// cancelled), so a started center makes one pass (the reconcile and a first
/// tick). No clock. Observable, so a test waits for a sleep with `untilObserved`.
@MainActor
@Observable
private final class Pacer {
    var sleeps = 0
    @ObservationIgnored private var waiters: [Int: CheckedContinuation<Void, Never>] = [:]

    func sleep() async {
        sleeps += 1
        let key = sleeps
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled { continuation.resume() } else { waiters[key] = continuation }
            }
        } onCancel: {
            Task { @MainActor in self.waiters.removeValue(forKey: key)?.resume() }
        }
    }
}

@MainActor
final class AutomationSessionCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var go: GoStandIn!
    private var starter: FakeStarter!
    private var pacer: Pacer!
    private var centers: [AutomationSessionCenter] = []

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        go = GoStandIn(pool: pool)
        starter = FakeStarter(pool: pool)
        pacer = Pacer()
        centers = []
    }

    override func tearDown() {
        // No loop outlives its test.
        centers.forEach { $0.stop() }
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeCenter() -> AutomationSessionCenter {
        let (starter, pacer): (FakeStarter, Pacer) = (self.starter, self.pacer)
        let center = AutomationSessionCenter(
            dbPool: pool, cli: AutomationsCLI(runner: go),
            start: { try await starter.start($0) },
            isLive: { starter.live.contains($0) },
            sleep: { _ in await pacer.sleep() }
        )
        centers.append(center)
        return center
    }

    private struct Request {
        let workbench: Int64
        let run: Int64
        let step: Int64
    }

    /// A workbench run waiting for the app on one `session()` step.
    private func request(workbench: Int64? = nil) async throws -> Request {
        try await pool.write { db in
            let p = try workbench ?? TestDatabase.insertWorkbench(db, folder: "/tmp/acme-\(UUID().uuidString)")
            let a = try TestDatabase.insertAutomation(db, slug: "review-\(UUID().uuidString.prefix(6))", name: "Review",
                                                      workbenchID: p)
            let run = try TestDatabase.insertAutomationRun(db, automationID: a, status: "waiting", waitingReason: "app")
            let step = try TestDatabase.insertAutomationStep(
                db, runID: run, seq: 1, kind: "session",
                argsJSON: #"{"agent":"claude","prompt":"Review PR 7","title":"⚙ Review · run #\#(run)"}"#,
                status: "waiting"
            )
            return Request(workbench: p, run: run, step: step)
        }
    }

    /// A step of a run waiting on session `sessionID` (attached already).
    private func attachedStep(finished: Bool = false, failed: Bool = false) async throws -> (step: Int64, session: Int64) {
        try await pool.write { db in
            let p = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme-\(UUID().uuidString)")
            let a = try TestDatabase.insertAutomation(db, slug: "review-\(UUID().uuidString.prefix(6))", workbenchID: p)
            let run = try TestDatabase.insertAutomationRun(db, automationID: a, status: "waiting", waitingReason: "session")
            let s = try TerminalSessionQueries.create(db, .init(
                projectID: p, kind: .claude, title: "s", folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: run
            ))
            if finished {
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-10-01T10:00:00Z' WHERE id = ?",
                               arguments: [s.id])
            }
            if failed {
                try db.execute(sql: "UPDATE terminal_sessions SET agent_failed_at = '2026-10-01T10:00:00Z' WHERE id = ?",
                               arguments: [s.id])
            }
            let step = try TestDatabase.insertAutomationStep(db, runID: run, seq: 1, kind: "session",
                                                             argsJSON: #"{"agent":"claude","prompt":"p","title":"t"}"#,
                                                             status: "waiting", sessionID: s.id)
            return (step, s.id)
        }
    }

    private func launched(_ step: Int64, _ session: Int64) -> [String] {
        ["automations", "session-launched", "--step", String(step), "--session", String(session), "--json"]
    }

    private func stopped(_ step: Int64) -> [String] {
        ["automations", "session-ended", "--step", String(step), "--status", "stopped", "--json"]
    }

    private func sessions(run: Int64) async throws -> [TerminalSession] {
        try await pool.read { db in
            try TerminalSession.fetchAll(db, sql: "SELECT * FROM terminal_sessions WHERE automation_run_id = ?",
                                         arguments: [run])
        }
    }

    // MARK: - Launch

    func testLaunchOnRequestWritesSessionIDAndWakes() async throws {
        let r = try await request()
        let center = makeCenter()

        await center.tick()

        XCTAssertEqual(starter.calls.map(\.stepID), [r.step])
        XCTAssertEqual(starter.calls.first?.prompt, "Review PR 7")
        let rows = try await sessions(run: r.run)
        let row = try XCTUnwrap(rows.first)
        // The CLI attaches the row and wakes the daemon (SIGUSR2).
        XCTAssertEqual(go.invocations, [launched(r.step, row.id)])
        XCTAssertTrue(center.launching.isEmpty)
        XCTAssertNil(center.lastError)
    }

    func testOneLaunchPerRequestUnderRepeatedPolls() async throws {
        let r = try await request()
        let gate = AsyncGate()
        starter.gate = gate
        let center = makeCenter()

        let first = Task { await center.tick() }
        await untilObserved { self.starter.calls.count == 1 }
        XCTAssertEqual(center.launching, [r.step])
        await center.tick()
        await center.tick()
        gate.release()
        await first.value

        XCTAssertEqual(starter.calls.count, 1)
        XCTAssertEqual(go.invocations.filter { $0[1] == "session-launched" }.count, 1)
        XCTAssertTrue(center.launching.isEmpty)
        // Attached: a later poll has nothing to do.
        await center.tick()
        XCTAssertEqual(starter.calls.count, 1)
        XCTAssertEqual(go.invocations.count, 1)
    }

    func testCrashBetweenCreateAndAttachAdoptsTheRow() async throws {
        let r = try await request()
        let orphan = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: r.workbench, kind: .claude, title: "⚙ Review", folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: r.run
            ))
        }
        starter.live = [orphan.id]
        let center = makeCenter()

        await center.tick()

        XCTAssertTrue(starter.calls.isEmpty)
        XCTAssertEqual(go.invocations, [launched(r.step, orphan.id)])
    }

    /// Board #1716: an unattached row of the run that the owner deleted
    /// (`delete_requested_at`, its background cleanup pending) is never
    /// adopted — the poll launches a new session for the step, as it did
    /// once the delete removed the row.
    func testDeletingRowNotAdoptedByAutomation() async throws {
        let r = try await request()
        let deleted = try await pool.write { db in
            let row = try TerminalSessionQueries.create(db, .init(
                projectID: r.workbench, kind: .claude, title: "⚙ Review", folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: r.run
            ))
            try TerminalSessionQueries.markDeleteRequested(db, ids: [row.id], at: Date())
            return row
        }
        let center = makeCenter()

        await center.tick()

        XCTAssertEqual(starter.calls.map(\.stepID), [r.step], "a new session is launched")
        let fresh = try await sessions(run: r.run).filter { $0.id != deleted.id }
        XCTAssertEqual(go.invocations, [launched(r.step, try XCTUnwrap(fresh.first).id)], "the deleting row is not attached")
    }

    /// An adopted row whose process is gone (the app crashed and came back)
    /// is attached and reported stopped at once: nothing would report it.
    func testAdoptedDeadRowIsReportedStopped() async throws {
        let r = try await request()
        let orphan = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: r.workbench, kind: .claude, title: "⚙ Review", folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: r.run
            ))
        }
        let center = makeCenter()

        await center.tick()

        XCTAssertTrue(starter.calls.isEmpty)
        XCTAssertEqual(go.invocations, [launched(r.step, orphan.id), stopped(r.step)])
    }

    func testAppLaunchedLaterPicksPendingRequest() async throws {
        let r = try await request()
        let center = makeCenter()

        center.start()
        await untilObserved { self.pacer.sleeps >= 1 }
        center.stop()

        XCTAssertEqual(starter.calls.map(\.stepID), [r.step])
        XCTAssertEqual(go.invocations.first?[1], "session-launched")
    }

    func testLaunchFailureReportsLaunchFailed() async throws {
        let r = try await request()
        starter.failure = "Codex was not found"
        let center = makeCenter()

        await center.tick()

        XCTAssertEqual(go.invocations, [[
            "automations", "session-ended", "--step", String(r.step), "--status", "launch_failed",
            "--error", "Codex was not found", "--json"
        ]])
    }

    /// A source ticked while the step waited: the session would send what the
    /// run read to a cloud model, so it does not start, and the run gets the
    /// refusal. So it is while the setting cannot be read; any other tick
    /// holds nothing up.
    func testSourceTickedWhileWaitingRefusesTheLaunch() async throws {
        for (yaml, refused) in [
            (LocalOnlyConfigFile.on("email"), true),
            ("ai: [broken\nlocal_only: x\n", true),
            (LocalOnlyConfigFile.on("slack"), false),
            ("ai:\n  provider: claude\n", false)
        ] {
            let r = try await request()
            try await pool.write { db in
                try db.execute(sql: "UPDATE automation_run_steps SET result_summary = ? WHERE id = ?",
                               arguments: [#"{"raw_reads":[{"source":"email","by":"list_emails"}]}"#, r.step])
            }
            let file = FileManager.default.temporaryDirectory.appendingPathComponent("center-\(UUID().uuidString).yaml")
            try LocalOnlyConfigFile.write(yaml, to: file.path)
            defer { try? FileManager.default.removeItem(at: file) }
            let center = makeCenter()

            await LocalOnlySettings.$testConfigPath.withValue(file.path) { await center.tick() }

            XCTAssertEqual(starter.calls.contains { $0.stepID == r.step }, !refused, yaml)
            let answer = try XCTUnwrap(go.invocations.last)
            XCTAssertEqual(answer[1], refused ? "session-ended" : "session-launched", yaml)
            if refused {
                XCTAssertTrue(answer.contains("launch_failed"), yaml)
                XCTAssertTrue(answer.contains { $0.hasPrefix("session(): Email is kept on this Mac") }, "\(answer)")
            }
        }
    }

    /// The refused launch's row stays in SESSIONS, but it is no longer the
    /// run's: a report that did not go through is retried, never turned
    /// into an adoption, and the run's next `session()` launches anew.
    func testRefusedLaunchIsReportedOnceAndNeverAdopted() async throws {
        let r = try await request()
        starter.failure = "Codex was not found"
        go.failEnds(1)
        let center = makeCenter()
        var disowned: [Int64] = []
        center.onDisowned = { disowned += $0 }

        await center.tick()
        XCTAssertNotNil(center.lastError)
        await center.tick()
        await center.tick()

        XCTAssertEqual(starter.calls.count, 1)
        let calls = go.invocations
        XCTAssertEqual(calls.map { $0[1] }, ["session-ended", "session-ended"], "retried, then done: \(calls)")
        XCTAssertTrue(calls.allSatisfy { $0.contains("launch_failed") })
        XCTAssertNil(center.lastError)
        let runRows = try await sessions(run: r.run)
        XCTAssertTrue(runRows.isEmpty, "the refused row is no longer the run's")
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: r.workbench) }
        XCTAssertEqual(rows.count, 1, "the row itself stays")
        XCTAssertEqual(disowned, rows.map(\.id), "the terminal center drops its marker too")

        // The run's next session() step gets a session of its own.
        starter.failure = nil
        let next = try await pool.write { db in
            try TestDatabase.insertAutomationStep(db, runID: r.run, seq: 2, kind: "session",
                                                  argsJSON: #"{"agent":"claude","prompt":"again","title":"t"}"#,
                                                  status: "waiting")
        }
        await center.tick()
        XCTAssertEqual(starter.calls.map(\.stepID), [r.step, next])
        let freshRows = try await sessions(run: r.run)
        let fresh = try XCTUnwrap(freshRows.first)
        XCTAssertEqual(go.invocations.last, launched(next, fresh.id))
    }

    /// `stop()` cancels a launch in flight: that is not a failed launch.
    /// Nothing is reported or disowned, and the next start picks the
    /// request up again — here adopting the row the cancelled launch left.
    func testStopDuringALaunchIsNotAFailure() async throws {
        let r = try await request()
        let gate = AsyncGate()
        starter.gate = gate
        let center = makeCenter()
        var disowned: [Int64] = []
        center.onDisowned = { disowned += $0 }

        center.start()
        // The row is written and the launch is held: a stop before the
        // write would cancel the write itself, and leave nothing to adopt.
        await untilObserved { self.starter.created.count == 1 }
        center.stop()
        gate.release()
        await untilObserved { center.launching.isEmpty }

        XCTAssertTrue(go.invocations.isEmpty, "nothing reported: \(go.invocations)")
        XCTAssertTrue(disowned.isEmpty)
        XCTAssertNil(center.lastError)
        let left = try await sessions(run: r.run)
        XCTAssertEqual(left.map(\.id), starter.created, "the row keeps its run marker")
        let row = try XCTUnwrap(left.first)

        starter.gate = nil
        center.start()
        await go.until { !$0.isEmpty }
        await untilObserved { self.pacer.sleeps >= 1 && center.launching.isEmpty }
        center.stop()

        XCTAssertEqual(starter.calls.count, 1, "adopted, not launched again")
        XCTAssertEqual(go.invocations.filter { $0[1] == "session-launched" }, [launched(r.step, row.id)])
        XCTAssertFalse(go.invocations.contains { $0.contains("launch_failed") })
    }

    /// A disowned row relaunched from SESSIONS runs without the run marker,
    /// even from a copy of the row that still names the run.
    func testDisownedRowLaunchesWithoutTheRunMarker() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt asc \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        var processes: [FakeTerminalSession] = []
        let terminals = TerminalCenter {
            let process = FakeTerminalSession(pid: 0)
            processes.append(process)
            return process
        }
        terminals.shell = { "/bin/zsh" }
        let r = try await request()
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: r.workbench, kind: .claude, title: "⚙ Review", folderPath: folder.path,
                claudeSessionID: UUID().uuidString.lowercased(), automationRunID: r.run
            ))
        }
        XCTAssertEqual(row.automationRunID, r.run, "the caller's copy still names the run")

        terminals.dropAutomationRun(sessionIDs: [row.id])
        terminals.start(row, fresh: true, prompt: "Review PR 7")

        let env = try XCTUnwrap(processes.last?.launches.last?.environment)
        XCTAssertFalse(env.contains { $0.hasPrefix("WATCHTOWER_AUTOMATION_RUN_ID=") }, "\(env)")
    }

    func testAttachRefusedLeavesSessionAlone() async throws {
        let r = try await request()
        go.refuseAttach()
        let center = makeCenter()

        await center.tick()
        await center.tick()

        XCTAssertEqual(starter.calls.count, 1, "no second launch")
        XCTAssertEqual(go.invocations.count, 1, "no second attach: \(go.invocations)")
        let runRows = try await sessions(run: r.run)
        XCTAssertEqual(runRows.count, 1, "the session is left as is")
    }

    /// A step whose args cannot be read is logged once, not on every poll.
    func testUnreadableStepIsLoggedOnce() async throws {
        let step = try await pool.write { db -> Int64 in
            let p = try TestDatabase.insertWorkbench(db)
            let a = try TestDatabase.insertAutomation(db, workbenchID: p)
            let run = try TestDatabase.insertAutomationRun(db, automationID: a, status: "waiting", waitingReason: "app")
            return try TestDatabase.insertAutomationStep(db, runID: run, seq: 1, kind: "session", argsJSON: "not json",
                                                         status: "waiting")
        }
        let center = makeCenter()
        var logged: [Int64] = []
        center.logUnreadable = { logged.append($0) }

        await center.tick()
        await center.tick()

        XCTAssertEqual(logged, [step])
        XCTAssertTrue(starter.calls.isEmpty)
    }

    // MARK: - Stopped

    func testExitWhileWaitingReportsStopped() async throws {
        let (step, session) = try await attachedStep()
        starter.live = [session]
        let center = makeCenter()
        center.start()
        await untilObserved { self.pacer.sleeps >= 1 }
        XCTAssertTrue(go.invocations.isEmpty, "a live session is not reconciled")

        starter.live = []
        await center.sessionExited(rowID: session)

        XCTAssertEqual(go.invocations, [stopped(step)])
    }

    func testExitAfterFinishReportsNothing() async throws {
        let (_, finished) = try await attachedStep(finished: true)
        let (_, failed) = try await attachedStep(failed: true)
        starter.live = [finished, failed]
        let center = makeCenter()
        center.start()
        await untilObserved { self.pacer.sleeps >= 1 }

        starter.live = []
        await center.sessionExited(rowID: finished)
        await center.sessionExited(rowID: failed)

        XCTAssertTrue(go.invocations.isEmpty, "\(go.invocations)")
    }

    func testReconcileOnStartReportsStoppedForDeadSessions() async throws {
        let (dead, _) = try await attachedStep()
        let (_, alive) = try await attachedStep()
        starter.live = [alive]
        let center = makeCenter()

        center.start()
        await untilObserved { self.pacer.sleeps >= 1 }

        XCTAssertEqual(go.invocations, [stopped(dead)])
    }

    // MARK: - Feature off

    func testFeatureOffDoesNothing() async throws {
        let (_, session) = try await attachedStep()
        _ = try await request()
        let center = makeCenter()

        // Never started (the feature is off): an exit is left to the
        // reconcile of the next start.
        await center.sessionExited(rowID: session)
        center.start()
        center.stop()
        await center.sessionExited(rowID: session)

        XCTAssertFalse(center.isRunning)
        XCTAssertTrue(starter.calls.isEmpty)
        XCTAssertTrue(go.invocations.isEmpty, "\(go.invocations)")
    }

    func testAppStateRunsTheCenterOnlyOnceTheFeaturesAreLoaded() async throws {
        let appState = AppState()
        appState.terminalCenter.makeProcess = { FakeTerminalSession(pid: 0) }
        appState.featureVisibility.isLoaded = false
        appState.initWorkbenches(dbPool: pool, cliRunner: go, notifier: RecordingWorkbenchNotifier(),
                                 sessionNotifier: RecordingSessionNotifier())
        defer { stopWorkbenchWiring(appState) }
        let center = try XCTUnwrap(appState.automationSessionCenter)
        XCTAssertFalse(center.isRunning)

        appState.featureVisibility.isLoaded = true
        appState.syncAutomationSessionCenter()
        XCTAssertTrue(center.isRunning)

        // The fail-open empty set before any load is not "ready".
        appState.featureVisibility.isLoaded = false
        appState.syncAutomationSessionCenter()
        XCTAssertFalse(center.isRunning)
    }

    /// The feature state is unknown until `features list` loads: the center
    /// neither reconciles nor polls before that, a failed load leaves it
    /// stopped, and the first successful one starts it.
    func testCenterWaitsForASuccessfulFeatureLoad() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt asc \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let p = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        _ = try await request(workbench: p)
        let features = FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8), error: CLIRunnerError.binaryNotFound)
        let manager = FeatureManagerService(runner: features)
        let appState = AppState(featureManager: manager)
        appState.wireFeatureVisibility()
        appState.terminalCenter.makeProcess = { FakeTerminalSession(pid: 0) }
        appState.terminalCenter.shell = { "/bin/zsh" }
        let cli = await goStarting(appState)
        appState.initWorkbenches(dbPool: pool, cliRunner: cli, notifier: RecordingWorkbenchNotifier(),
                                 sessionNotifier: RecordingSessionNotifier())
        defer { stopWorkbenchWiring(appState) }
        let center = try XCTUnwrap(appState.automationSessionCenter)
        XCTAssertFalse(center.isRunning, "no load yet")

        await manager.load()
        XCTAssertNotNil(manager.loadError)
        XCTAssertFalse(center.isRunning, "a failed load leaves it stopped")
        // A stopped center has no loop (`isRunning` above), and only the loop
        // launches: nothing queued on the main actor can launch either.
        await Task { @MainActor in }.value
        XCTAssertTrue(go.invocations.isEmpty, "nothing launched: \(go.invocations)")

        features.shouldThrow = nil
        await manager.load()
        XCTAssertNil(manager.loadError)
        XCTAssertTrue(center.isRunning)
        await go.until { calls in calls.contains { $0[1] == "session-launched" } }
    }

    // MARK: - Navigation

    /// The AppState wiring's CLI since Go hub 3 Task 8: `go`, with `workbench
    /// session start` played as Go's (the row written, its run listed in a
    /// fake session host on `appState`'s terminal center), so a `session()`
    /// step starts and attaches as it did when Swift launched it.
    private func goStarting(_ appState: AppState) async -> ScriptedSessionStartRunner {
        let host = await FakeGoSessionHost.install(on: appState.terminalCenter)
        let runner = ScriptedSessionStartRunner(pool: pool, base: go)
        runner.onStarted = { id in await MainActor.run { host.launch(row: id) } }
        addTeardownBlock { @MainActor in host.detachAll(appState.terminalCenter) }
        return runner
    }

    private func stopWorkbenchWiring(_ appState: AppState) {
        appState.automationSessionCenter?.stop()
        appState.sessionReportCenter?.stop()
        appState.sessionAgentStateCenter?.stop()
        appState.workbenchNotificationCenter?.stop()
        appState.workbenchesViewModel?.asks.stop()
        appState.ownerPresenceCenter?.stop()
    }

    /// Started → the owner leaves the Workbench page mid-launch → comes
    /// back: the AppState-owned center attaches the session it launched.
    func testRequestSurvivesNavigation() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt asc \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let p = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        let r = try await request(workbench: p)
        let gate = go.holdAttach()
        let appState = AppState()
        appState.terminalCenter.makeProcess = { FakeTerminalSession(pid: 0) }
        appState.terminalCenter.shell = { "/bin/zsh" }
        appState.selectedDestination = .workbench
        appState.featureVisibility.isLoaded = true
        let cli = await goStarting(appState)
        appState.initWorkbenches(dbPool: pool, cliRunner: cli, notifier: RecordingWorkbenchNotifier(),
                                 sessionNotifier: RecordingSessionNotifier())
        defer { stopWorkbenchWiring(appState) }
        let center = try XCTUnwrap(appState.automationSessionCenter)
        XCTAssertTrue(center.isRunning, "started with the Workbench wiring, the feature on")

        await go.until { calls in calls.contains { $0[1] == "session-launched" } }
        XCTAssertEqual(center.launching, [r.step])
        appState.selectedDestination = .inbox
        appState.selectedDestination = .workbench
        gate.release()

        await untilObserved { center.launching.isEmpty }
        XCTAssertTrue(appState.automationSessionCenter === center, "the same AppState-owned center")
        let attached = try await pool.read { db in
            try Int64.fetchOne(db, sql: "SELECT session_id FROM automation_run_steps WHERE id = ?", arguments: [r.step])
        }
        let rows = try await sessions(run: r.run)
        let row = try XCTUnwrap(rows.first)
        XCTAssertEqual(attached, row.id)
        XCTAssertEqual(appState.terminalCenter.states[row.id], .running)
    }
}
