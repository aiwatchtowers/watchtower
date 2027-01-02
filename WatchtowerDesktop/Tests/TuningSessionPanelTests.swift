import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Tune's tuning session (spec 2026-11-28 §2.3, §3): which session the panel
/// shows, how a new one starts (Go's `workbench session start` through the
/// scripted runner, as `StartNewSessionViaCLITests` drives it), what a
/// failed start leaves, and the panel's four states.
@MainActor
final class TuningSessionPanelTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var transports: [FakeSessionHostTransport] = []
    private var center: TerminalCenter!
    private var client: SessionHostClient!
    private var runner: ScriptedSessionStartRunner!
    private var vm: WorkbenchesViewModel!
    private var projectID: Int64 = 0
    private var folder = ""

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "TuningSessionPanelTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.path
        projectID = try await pool.write { [folder] in try TestDatabase.insertWorkbench($0, name: "acme", folder: folder) }
        try await makeViewModel()
    }

    /// A launch of the app over `pool`: its own terminal center, session host and runner; `defaults` stay.
    private func makeViewModel() async throws {
        transports = []
        center = TerminalCenter { FakeTerminalSession() }
        center.shell = { "/bin/zsh" }
        client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            self?.transports.append(transport)
            return transport
        })
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        center.sessionHost = client
        runner = ScriptedSessionStartRunner(pool: pool)
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults, terminalCenter: center)
        vm.now = { Date(timeIntervalSince1970: 1_760_000_000) }
        // Go's detached finish: the started row's run is listed on the wait's first sleep.
        vm.goSessionStart = GoSessionStartWait(poll: .milliseconds(1), deadline: .seconds(5)) { [weak self] _ in
            guard let self, let id = runner.startedIDs.last else { return }
            if !control.listed.contains(where: { $0.row == id }) { launchRun(row: id) }
            await Task.yield()
        }
    }

    override func tearDown() async throws {
        for id in center.liveIDs { (center.process(for: id) as? HostedTerminalSession)?.detachFromHost() }
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    private var control: FakeSessionHostTransport { transports[0] }

    private func launchRun(row: Int64) {
        control.listed.removeAll { $0.row == row }
        control.listed.append(SessionHostSessionInfo(row: row, run: "run-\(row)", pid: 4242,
                                                     startedAtMs: 1_760_000_000_000, exited: false, code: nil))
    }

    private var startCalls: [[String]] {
        runner.invocations.filter { $0.starts(with: ["workbench", "session", "start"]) }
    }

    private static func value(of flag: String, in args: [String]) -> String? {
        args.firstIndex(of: flag).flatMap { args.indices.contains($0 + 1) ? args[$0 + 1] : nil }
    }

    private var storedID: Int64? { vm.savedTuningSession(projectID: projectID)?.id }

    private func store(_ id: Int64, for workbench: Int64? = nil) {
        let row = try? pool.read { try TerminalSessionQueries.fetch($0, id: id) }
        let saved = SavedTuningSession(id: id, createdAt: row?.createdAt ?? "2026-01-01T00:00:00Z")
        defaults.set(saved.defaultsValue, forKey: vm.tuningSessionKey(workbench ?? projectID))
    }

    /// A session row of `workbench` (this one by default) that is not running.
    private func row(workbench: Int64? = nil, title: String = "Tuning") async throws -> TerminalSession {
        try await pool.write { [projectID, folder] db in
            try TerminalSessionQueries.create(db, .init(
                projectID: workbench ?? projectID, kind: .claude, title: title, folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
    }

    // MARK: - Starting

    func testStartsInTheWorkbenchFolderEvenWhenOccupied() async throws {
        let live = try await row(title: "live")
        center.start(live, fresh: true)
        XCTAssertTrue(center.liveAgentIDs.contains(live.id), "another live agent occupies the folder")

        await vm.tuneSession(projectID: projectID)

        let call = try XCTUnwrap(startCalls.first)
        XCTAssertEqual(startCalls.count, 1)
        XCTAssertEqual(Self.value(of: "--place", in: call), "folder", "never its own worktree")
        XCTAssertNil(Self.value(of: "--folder", in: call), "the workbench's home folder")
        XCTAssertEqual(Self.value(of: "--title", in: call), "Tuning")
        XCTAssertTrue(call.contains("--brief-stdin"))
        let brief = try XCTUnwrap(String(bytes: XCTUnwrap(runner.stdinInputs.first), encoding: .utf8))
        XCTAssertTrue(brief.contains("workbench \(projectID) (\"acme\")"), brief)
        XCTAssertTrue(brief.contains("propose_tuning_edit"), brief)
        let id = try XCTUnwrap(runner.startedIDs.first)
        XCTAssertEqual(vm.tuningState[projectID], .running(id))
        XCTAssertFalse(vm.layout(projectID: projectID).showsSession(id), "off screen: the Analytics pane stays")
    }

    func testStartsWithTheDefaultAgent() async throws {
        vm.readDefaultAgent = { .codex }
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.map { Self.value(of: "--agent", in: $0) }, ["codex"])
    }

    func testIDStoredOnlyAfterStartReturns() async throws {
        let gate = StartGate()
        var seenWhileStarting: (stored: Int64?, state: TuningPanelState?)?
        runner.onStarted = { [weak self] _ in
            await MainActor.run {
                guard let self else { return }
                seenWhileStarting = (self.storedID, self.vm.tuningState[self.projectID])
            }
            await gate.wait()
        }
        // A panel reopened after a failure never shows the old banner meanwhile.
        vm.tuningState[projectID] = .failed("an earlier failure")
        let tune = Task { await vm.tuneSession(projectID: projectID) }
        while !vm.startingTuning.contains(projectID) { await Task.yield() }
        XCTAssertEqual(vm.tuningState[projectID], .starting, "Starting… before the lookup")
        while seenWhileStarting == nil { await Task.yield() }
        XCTAssertNil(seenWhileStarting?.stored, "the row exists, the id is not stored yet")
        XCTAssertEqual(seenWhileStarting?.state, .starting)
        XCTAssertNil(storedID)
        await gate.open()
        await tune.value
        XCTAssertEqual(storedID, try XCTUnwrap(runner.startedIDs.first))
    }

    func testStartFailureStoresNothing() async throws {
        runner.refusal = CLIRunnerError.nonZeroExit(code: 1, stderr: "workbench 9 not found\n")
        await vm.tuneSession(projectID: projectID)
        XCTAssertNil(storedID)
        XCTAssertTrue(runner.startedIDs.isEmpty)
        guard case .failed? = vm.tuningState[projectID] else {
            return XCTFail("a failed start shows Try Again, got \(String(describing: vm.tuningState[projectID]))")
        }
        XCTAssertTrue(vm.tuningOpen.contains(projectID), "the panel stays open on the error")
    }

    func testStartFailureShowsTheThrownMessage() async throws {
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }
        await vm.tuneSession(projectID: projectID)
        let refusal = try XCTUnwrap(ConnectionTest.policyRefusal(provider: "claude", policy: vm.managedPolicy()))
        XCTAssertEqual(vm.tuningState[projectID], .failed(refusal), "the policy refusal's own text")
        XCTAssertTrue(startCalls.isEmpty)
        XCTAssertNil(storedID)

        vm.managedPolicy = { .none }
        runner.refusal = CLIRunnerError.nonZeroExit(code: 1, stderr: "workbench 9 not found\n")
        await vm.tuneSession(projectID: projectID)
        let cliLine = "Could not start the session: workbench 9 not found"
        XCTAssertEqual(vm.tuningState[projectID], .failed(cliLine), "the CLI error's own text")
        XCTAssertNil(storedID)
        let shown = panel(try XCTUnwrap(vm.tuningState[projectID]))
        XCTAssertNoThrow(try shown.inspect().find(text: cliLine), "shown as it is")
        XCTAssertThrowsError(try shown.inspect().find(text: TuningChatTexts.startFailed(cliLine)), "never wrapped twice")
    }

    func testResumeFailureShowsTheReportedLineAsItIs() async throws {
        let stopped = try await row()
        store(stopped.id)
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }
        await vm.tuneSession(projectID: projectID)
        guard case let .failed(message)? = vm.tuningState[projectID] else {
            return XCTFail("a refused resume shows Try Again, got \(String(describing: vm.tuningState[projectID]))")
        }
        XCTAssertFalse(message.hasPrefix(TuningChatTexts.startFailed("")), message)
        XCTAssertNoThrow(try panel(.failed(message)).inspect().find(text: message))
        XCTAssertEqual(storedID, stopped.id, "a failed resume keeps the session")
        XCTAssertTrue(startCalls.isEmpty)
    }

    func testAFailedReadKeepsTheStoredID() async throws {
        let stopped = try await row()
        store(stopped.id)
        try await pool.write { try $0.execute(sql: "ALTER TABLE terminal_sessions RENAME TO terminal_sessions_gone") }
        await vm.tuneSession(projectID: projectID)
        guard case let .failed(message)? = vm.tuningState[projectID] else {
            return XCTFail("a failed read shows Try Again, got \(String(describing: vm.tuningState[projectID]))")
        }
        XCTAssertTrue(message.hasPrefix(TuningChatTexts.startFailed("")), message)
        XCTAssertEqual(storedID, stopped.id, "not replaced: the read failed, the session may well be there")
        XCTAssertTrue(startCalls.isEmpty)
    }

    /// Try Again runs what failed: a failed New Tuning Session starts a new
    /// one again, not the remembered running session.
    func testTryAgainRetriesTheOperationThatFailed() async throws {
        await vm.tuneSession(projectID: projectID)
        let first = try XCTUnwrap(storedID)
        runner.refusal = CLIRunnerError.nonZeroExit(code: 1, stderr: "disk full\n")
        await vm.newTuningSession(projectID: projectID)
        XCTAssertEqual(vm.tuningRetry[projectID], .newSession)
        runner.refusal = nil
        await vm.retryTuning(projectID: projectID)
        let second = try XCTUnwrap(storedID)
        XCTAssertNotEqual(second, first, "a new session, as asked")
        XCTAssertEqual(vm.tuningState[projectID], .running(second))

        // A failed Tune retries Tune.
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }
        store(9999)
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(vm.tuningRetry[projectID], .tune)
    }

    // MARK: - Which session

    func testStaleStoredIDStartsNew() async throws {
        // A finished row.
        let finished = try await row()
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00Z' WHERE id = ?",
                           arguments: [finished.id])
        }
        store(finished.id)
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 1, "a finished session is never shown")
        XCTAssertNotEqual(storedID, finished.id)

        // A missing row.
        store(9999)
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 2, "a deleted session")
        XCTAssertNotEqual(storedID, 9999)

        // A row of another workbench.
        let other = try await pool.write { try TestDatabase.insertWorkbench($0, name: "other", folder: "/tmp/other") }
        let foreign = try await row(workbench: other)
        store(foreign.id)
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 3, "another workbench's session")
        XCTAssertEqual(storedID, runner.startedIDs.last)
    }

    /// Start fresh puts a new database at the same path: its workbenches and sessions are numbered from 1 again, so
    /// the remembered id may name an ordinary session of it.
    func testASessionOfADatabaseReplacedAtTheSamePathIsNotResumed() async throws {
        await vm.tuneSession(projectID: projectID)
        let remembered = try XCTUnwrap(storedID)

        pool = try TestDatabase.startFresh(at: path)
        let workbench = try await pool.write { [folder] in try TestDatabase.insertWorkbench($0, name: "acme", folder: folder) }
        XCTAssertEqual(workbench, projectID)
        let ordinary = try await row(title: "ordinary")
        XCTAssertEqual(ordinary.id, remembered)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET created_at = '2027-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [ordinary.id])
        }
        // The app was started again: no process of the old database's sessions.
        for id in center.liveIDs { (center.process(for: id) as? HostedTerminalSession)?.detachFromHost() }
        try await makeViewModel()
        await vm.tuneSession(projectID: projectID)
        let started = try XCTUnwrap(runner.startedIDs.last, "a new tuning session")
        XCTAssertNotEqual(started, ordinary.id)
        XCTAssertEqual(vm.tuningState[projectID], .running(started))
        XCTAssertEqual(storedID, started)
        XCTAssertFalse(center.liveIDs.contains(ordinary.id), "the ordinary session is not resumed")
    }

    /// Earlier versions saved the id alone: nobody knows which session that names.
    func testABareSavedIDIsNotAccepted() async throws {
        let stopped = try await row()
        defaults.set(NSNumber(value: stopped.id), forKey: vm.tuningSessionKey(projectID))
        XCTAssertNil(storedID)
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 1, "a new session")
        XCTAssertFalse(center.liveIDs.contains(stopped.id), "not resumed")
    }

    func testStoppedSessionIsResumed() async throws {
        let stopped = try await row()
        store(stopped.id)
        XCTAssertFalse(center.liveIDs.contains(stopped.id))

        await vm.tuneSession(projectID: projectID)

        XCTAssertTrue(startCalls.isEmpty, "no new session")
        XCTAssertEqual(storedID, stopped.id)
        XCTAssertEqual(vm.tuningState[projectID], .running(stopped.id))
        XCTAssertTrue(center.liveIDs.contains(stopped.id), "resumed")
        XCTAssertFalse(vm.layout(projectID: projectID).showsSession(stopped.id), "off screen: the Analytics pane stays")
    }

    /// Tune on a session the owner is opening right now joins that open: the
    /// panel follows the session's live state, not a failed start.
    func testTuneDuringAnOpenOfTheSessionIsNoFailure() async throws {
        let stopped = try await row()
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?", arguments: [stopped.id])
        }
        let read = try await pool.read { try TerminalSessionQueries.fetch($0, id: stopped.id) }
        let codex = try XCTUnwrap(read)
        store(codex.id)
        center.rolloutExists = { _, _, _ in false }
        let home = PauseOnce()
        vm.resolveAgentHome = { _ in await home.pass(); return nil }
        let vm = try XCTUnwrap(vm)

        async let opened: Void = vm.open(codex)
        await home.reached()
        await vm.tuneSession(projectID: projectID)

        XCTAssertEqual(vm.tuningState[projectID], .running(codex.id))
        XCTAssertTrue(startCalls.isEmpty, "no new session")
        XCTAssertEqual(storedID, codex.id)
        home.open()
        await opened
    }

    /// The session list is not loaded first: Tune reads the process from
    /// the terminal center and loads the list for the panel's header.
    func testRunningSessionIsShownAsItIs() async throws {
        let live = try await row()
        center.start(live, fresh: true)
        store(live.id)
        XCTAssertNil(vm.session(live.id, projectID: projectID), "the list is not loaded")
        await vm.tuneSession(projectID: projectID)
        XCTAssertTrue(startCalls.isEmpty)
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .running(live.id))
        XCTAssertNotNil(vm.session(live.id, projectID: projectID), "loaded for the header's agent")
    }

    func testLivenessDoesNotNeedTheList() async throws {
        let live = try await row()
        center.start(live, fresh: true)
        vm.tuningState[projectID] = .running(live.id)
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .running(live.id))
    }

    /// PROJ-17: a session in the delete's Undo window is gone for Tune.
    func testASessionBeingDeletedIsNotResumed() async throws {
        let stopped = try await row()
        store(stopped.id)
        await vm.loadSessions(projectID: projectID)
        await vm.delete(stopped)
        XCTAssertTrue(vm.deletingSessionIDs.contains(stopped.id))
        await vm.tuneSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 1, "a new session")
        XCTAssertNotEqual(storedID, stopped.id)
        XCTAssertFalse(center.liveIDs.contains(stopped.id), "the deleted session is not resumed")
    }

    func testAStartEndingAfterTheWorkbenchWentAppliesNothing() async throws {
        let gate = StartGate()
        runner.onStarted = { _ in await gate.wait() }
        let tune = Task { await vm.tuneSession(projectID: projectID) }
        while runner.startedIDs.isEmpty { await Task.yield() }
        vm.tuningWorkbenchRemoved(projectID)
        await gate.open()
        await tune.value
        XCTAssertNil(vm.tuningState[projectID])
        XCTAssertNil(storedID)
        XCTAssertFalse(vm.tuningOpen.contains(projectID))
    }

    func testTwoWorkspacesKeepTheirOwnIDs() async throws {
        let (otherPool, otherPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: otherPath) }
        let other = WorkbenchesViewModel(dbPool: otherPool, cli: nil, defaults: defaults)
        store(42)
        XCTAssertEqual(vm.savedTuningSession(projectID: projectID)?.id, 42)
        XCTAssertNil(other.savedTuningSession(projectID: projectID)?.id, "the same workbench id in another workspace")
        XCTAssertTrue(vm.tuningSessionKey(projectID).hasPrefix("analytics.tuningSession."))
    }

    /// The panel hosts the session's ask drawer while it shows the session
    /// and no session pane does (it would host it there).
    func testThePanelHostsTheSessionsAskDrawer() async throws {
        let live = try await row()
        let askID = try await pool.write { [projectID] in
            try TestDatabase.insertOwnerAsk($0, projectID: projectID, sessionID: live.id, status: "answered", answer: "{}")
        }
        let ask = try await pool.read { db in
            try XCTUnwrap(OwnerAsk.fetchOne(db, sql: "SELECT * FROM owner_asks WHERE id = ?", arguments: [askID]))
        }
        vm.tuningOpen.insert(projectID)
        vm.tuningState[projectID] = .running(live.id)
        vm.asks.openDrawer(ask)
        XCTAssertEqual(vm.tuningDrawerAsk(projectID: projectID)?.id, askID)

        vm.tuningOpen.remove(projectID)
        XCTAssertNil(vm.tuningDrawerAsk(projectID: projectID), "the panel is closed")
        vm.tuningOpen.insert(projectID)
        vm.tuningState[projectID] = .running(live.id + 1)
        XCTAssertNil(vm.tuningDrawerAsk(projectID: projectID), "another session's ask")
        vm.tuningState[projectID] = .running(live.id)

        var layout = WorkspaceLayout.default
        layout.show(.sessionChat(live.id))
        vm.setLayout(layout, projectID: projectID)
        vm.asks.openDrawer(ask)
        XCTAssertNil(vm.tuningDrawerAsk(projectID: projectID), "its Workchat pane hosts it: never twice")
    }

    /// Proposed edits updates as soon as the Workchat shows a finished
    /// `propose_tuning_edit`, once per step.
    func testAFiledProposalReloadsTheCoachsList() async throws {
        let coachRunner = FakeCLIRunner(stdout: Data(#"{"ok":true,"proposals":[]}"#.utf8))
        let coach = CoachCenter(runner: coachRunner, interval: .seconds(3600))
        defer { coach.stop() }
        vm.coach = coach
        func live(_ steps: [SessionLiveAction]) -> SessionFeedLive { SessionFeedLive(observedAt: nil, steps: steps) }
        let running = SessionLiveAction(id: "s1", tool: "mcp__watchtower-workbench__propose_tuning_edit", summary: "")
        vm.tuningFeedChanged(live([running]), sessionID: 1)
        vm.tuningFeedChanged(live([SessionLiveAction(id: "s0", tool: "Read", summary: "", completedAt: Date())]), sessionID: 1)
        XCTAssertTrue(coachRunner.invocations.isEmpty, "nothing filed yet")

        var done = running
        done.completedAt = Date()
        vm.tuningFeedChanged(live([done]), sessionID: 1)
        await coachRunner.untilInvocations(1)
        XCTAssertEqual(coachRunner.invocations.first, ["coach", "proposals", "--status", "all", "--json"])
        vm.tuningFeedChanged(live([done]), sessionID: 1)
        await settleCoach()
        XCTAssertEqual(coachRunner.invocations.count, 1, "once per step")
    }

    private func settleCoach() async {
        for _ in 0..<20 { await Task.yield() }
    }

    /// The brief's per-task costs come from the coach only when its figures
    /// are for the pane's period and agent.
    func testCoachFiguresOnlyForTheirOwnQuery() async throws {
        let coach = CoachCenter(runner: FakeCLIRunner(stdout: AgentAnalyticsPaneViewTests.coachFixture("coach-status")),
                                interval: .seconds(3600))
        defer { coach.stop() }
        coach.show(workbench: 3, period: .week)
        while coach.status[3]?.value == nil { await Task.yield() }
        XCTAssertNotNil(coach.status(workbench: 3, matching: .init(period: .week)))
        XCTAssertNil(coach.status(workbench: 3, matching: .init(period: .month)), "a week's figures are not a month's")
    }

    func testFinishedSessionOffersOnlyANewSession() async throws {
        let ended = try await row()
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00Z' WHERE id = ?",
                           arguments: [ended.id])
        }
        vm.tuningState[projectID] = .running(ended.id)
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .notRunning(ended.id))
        await vm.checkTuningFinished(projectID: projectID, sessionID: ended.id)
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .finished(ended.id))

        let view = panel(.finished(ended.id))
        XCTAssertNoThrow(try view.inspect().find(text: ReviewAgentChatPanel.notRunningText))
        XCTAssertThrowsError(try view.inspect().find(button: TuningChatTexts.resume))
        XCTAssertThrowsError(try view.inspect().find(button: TuningChatTexts.openInTerminal))
        XCTAssertNoThrow(try view.inspect().find(button: TuningChatTexts.newSession))
    }

    func testDoubleTuneStartsOneSession() async throws {
        let gate = StartGate()
        runner.onStarted = { _ in await gate.wait() }
        let first = Task { await vm.tuneSession(projectID: projectID) }
        while runner.startedIDs.isEmpty { await Task.yield() }
        await vm.tuneSession(projectID: projectID)
        await vm.newTuningSession(projectID: projectID)
        XCTAssertEqual(startCalls.count, 1, "a press while the start runs is ignored")
        await gate.open()
        await first.value
        XCTAssertEqual(startCalls.count, 1)
    }

    func testNewTuningSessionReplacesTheStoredID() async throws {
        await vm.tuneSession(projectID: projectID)
        let first = try XCTUnwrap(storedID)
        await vm.newTuningSession(projectID: projectID)
        let second = try XCTUnwrap(storedID)
        XCTAssertNotEqual(first, second)
        XCTAssertEqual(vm.tuningState[projectID], .running(second))
        let rows = try await pool.read { [projectID] in try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) }
        XCTAssertTrue(rows.contains { $0.id == first }, "the old session stays in the list")
    }

    func testWorkbenchRemovedClearsTuningSession() async throws {
        store(7, for: 3)
        store(8, for: 4)
        vm.tuningOpen = [3, 4]
        vm.tuningState = [3: .running(7)]
        AppState().wireWorkbenchRemoved(vm)

        vm.onWorkbenchRemoved?(3)

        XCTAssertNil(vm.savedTuningSession(projectID: 3)?.id)
        XCTAssertEqual(vm.savedTuningSession(projectID: 4)?.id, 8)
        XCTAssertEqual(vm.tuningOpen, [4])
        XCTAssertNil(vm.tuningState[3])
    }

    func testAProcessThatEndedReadsAsNotRunning() async throws {
        let stopped = try await row()
        await vm.loadSessions(projectID: projectID)
        vm.tuningState[projectID] = .running(stopped.id)
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .notRunning(stopped.id))
    }

    /// C5: a turn's end reloads the proposals once, so a filing the feed's
    /// sampling missed before the live steps cleared still shows its card.
    func testATurnEndReloadsTheCoachsListOnce() async throws {
        let coachRunner = FakeCLIRunner(stdout: Data(#"{"ok":true,"proposals":[]}"#.utf8))
        let coach = CoachCenter(runner: coachRunner, interval: .seconds(3600))
        defer { coach.stop() }
        vm.coach = coach
        func live(active: Bool) -> SessionFeedLive { SessionFeedLive(observedAt: nil, turnActive: active, steps: []) }
        vm.tuningFeedChanged(live(active: false), sessionID: 1)
        await settleCoach()
        XCTAssertTrue(coachRunner.invocations.isEmpty, "no turn has ended yet")
        vm.tuningFeedChanged(live(active: true), sessionID: 1)
        vm.tuningFeedChanged(live(active: true), sessionID: 1)
        await settleCoach()
        XCTAssertTrue(coachRunner.invocations.isEmpty, "the turn runs")

        vm.tuningFeedChanged(live(active: false), sessionID: 1)
        await coachRunner.untilInvocations(1)
        vm.tuningFeedChanged(live(active: false), sessionID: 1)
        await settleCoach()
        XCTAssertEqual(coachRunner.invocations.count, 1, "once per transition")
        vm.tuningFeedChanged(live(active: false), sessionID: 2)
        await settleCoach()
        XCTAssertEqual(coachRunner.invocations.count, 1, "another session's first snapshot is no transition")
    }

    /// C4 (PROJ-11): a row finished by `finish_session` is finished even
    /// while its process still runs.
    func testAFinishedRowIsFinishedWhileItsProcessLives() async throws {
        let live = try await row()
        center.start(live, fresh: true)
        let states = SessionAgentStateCenter(dbPool: pool, terminalCenter: center, interval: .seconds(3600),
                                             notifier: RecordingSessionNotifier(),
                                             notificationCenter: NotificationCenter())
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults,
                                      terminalCenter: center, agentStates: states)
        vm.tuningState[projectID] = .running(live.id)
        await states.poll()
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .running(live.id))

        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00Z' WHERE id = ?",
                           arguments: [live.id])
        }
        await states.poll()
        XCTAssertTrue(center.liveIDs.contains(live.id), "its process still runs")
        XCTAssertEqual(vm.tuningPanelState(projectID: projectID), .finished(live.id))
    }

    /// C6 (PROJ-17): a delete landing while Tune reads the remembered
    /// session is seen after the read: it is never resumed.
    func testADeleteLandingMidReadIsNotResumed() async throws {
        let stopped = try await row()
        store(stopped.id)
        await vm.loadSessions(projectID: projectID)
        vm.tuningReadReturned = { [vm] in
            vm?.tuningReadReturned = nil
            await vm?.delete(stopped)
        }
        await vm.tuneSession(projectID: projectID)
        XCTAssertTrue(vm.deletingSessionIDs.contains(stopped.id), "the delete landed mid-read")
        XCTAssertFalse(center.liveIDs.contains(stopped.id), "the deleted session is not resumed")
        XCTAssertEqual(startCalls.count, 1, "a new session")
        XCTAssertNotEqual(storedID, stopped.id)
    }

    /// The Analytics pane on screen with analytics on and the panel open on
    /// a running tuning session.
    private func showTuningPanel(_ session: TerminalSession) async throws -> AgentAnalyticsCenter {
        await vm.reload()
        vm.selectedWorkbenchID = projectID
        var layout = WorkspaceLayout.default
        layout.show(.analytics)
        vm.setLayout(layout, projectID: projectID)
        let analytics = AgentAnalyticsCenter(
            runner: FakeCLIRunner(stdout: AgentAnalyticsPaneViewTests.coachFixture("agent-report-overview")),
            interval: .seconds(3600)
        )
        vm.agentAnalytics = analytics
        analytics.show(workbench: projectID, period: .week)
        while analytics.overviews[projectID]?.value == nil { await Task.yield() }
        center.start(session, fresh: true)
        vm.tuningOpen.insert(projectID)
        vm.tuningState[projectID] = .running(session.id)
        return analytics
    }

    /// C7: a new ask of the tuning session opens its drawer in the panel by
    /// itself, with no drawer opened before, once the pane has room.
    func testANewAskOfTheTuningSessionOpensItsDrawer() async throws {
        let live = try await row()
        let analytics = try await showTuningPanel(live)
        defer { analytics.hide(workbench: projectID) }
        XCTAssertEqual(vm.visibleTuningSessionID(projectID: projectID), live.id)
        let askID = try await pool.write { [projectID] in
            try TestDatabase.insertOwnerAsk(
                $0, projectID: projectID, sessionID: live.id,
                payload: #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
            )
        }
        vm.tuningPaneMeasured(projectID: projectID, fits: false)
        await vm.asks.load(projectID: projectID)
        XCTAssertNil(vm.tuningDrawerAsk(projectID: projectID), "too narrow: it waits")

        vm.tuningPaneMeasured(projectID: projectID, fits: true)
        XCTAssertEqual(vm.tuningDrawerAsk(projectID: projectID)?.id, askID)
        XCTAssertFalse(vm.asks.drawerExpanded)

        vm.asks.closeDrawer(projectID: projectID)
        vm.tuningOpen.remove(projectID)
        XCTAssertNil(vm.visibleTuningSessionID(projectID: projectID), "the panel is closed")
    }

    /// Under a split's drawer the tuning Workchat is no session's screen.
    func testACoveredTuningWorkchatIsNoSessionsScreen() async throws {
        let live = try await row()
        let analytics = try await showTuningPanel(live)
        defer { analytics.hide(workbench: projectID) }
        let other = try await row()
        await vm.loadSessions(projectID: projectID)
        var layout = WorkspaceLayout.default
        layout.show(.session(other.id))
        layout.split(with: .analytics)
        vm.setLayout(layout, projectID: projectID)
        center.focus(live.id)
        XCTAssertEqual(vm.ownerPresenceScreen().selectedSession, live.id)
        let askID = try await pool.write { [projectID] in
            try TestDatabase.insertOwnerAsk($0, projectID: projectID, sessionID: other.id)
        }
        await vm.asks.load(projectID: projectID)
        vm.asks.openDrawer(askID: askID, projectID: projectID)
        XCTAssertEqual(vm.coveredPane(projectID: projectID), .analytics)
        XCTAssertEqual(vm.ownerPresenceScreen(), .init(keyWindowShows: .workbenchSessionWithAskDrawer, selectedSession: other.id))
        XCTAssertEqual(vm.visibleTuningSessionID(projectID: projectID), live.id)
    }

    /// C8: the owner typing in the tuning Workchat is on that session's
    /// screen.
    func testTheTuningWorkchatIsItsSessionsScreen() async throws {
        let live = try await row()
        let analytics = try await showTuningPanel(live)
        defer { analytics.hide(workbench: projectID) }
        XCTAssertEqual(vm.ownerPresenceScreen(), .init(keyWindowShows: .workbenchSession, selectedSession: live.id))

        vm.tuningOpen.remove(projectID)
        XCTAssertEqual(vm.ownerPresenceScreen(), .other, "the panel is closed")
    }

    // MARK: - The panel

    private func panel(_ state: TuningPanelState, log: PanelLog? = nil, hasStoredSession: Bool = false) -> some View {
        let log = log ?? PanelLog()
        return TuningSessionPanel(state: state, agent: "Claude Code", hasStoredSession: hasStoredSession,
                                  onOpenTerminal: { log.terminals.append($0) },
                                  onNewSession: { log.newSessions += 1 },
                                  onTune: { log.tunes += 1 },
                                  onRetry: { log.retries += 1 },
                                  workchat: { _ in Text("WORKCHAT") })
    }

    func testRunningShowsTheWorkchatAndBothButtons() throws {
        let log = PanelLog()
        let view = panel(.running(5), log: log)
        XCTAssertNoThrow(try view.inspect().find(text: "WORKCHAT"))
        XCTAssertNoThrow(try view.inspect().find(text: TuningChatTexts.title))
        XCTAssertNoThrow(try view.inspect().find(text: "Claude Code · running"))
        try view.inspect().find(button: TuningChatTexts.openInTerminal).tap()
        try view.inspect().find(button: TuningChatTexts.newSession).tap()
        XCTAssertEqual(log.terminals, [5])
        XCTAssertEqual(log.newSessions, 1)
    }

    func testStartingShowsTheLineAndNoButtons() throws {
        let view = panel(.starting)
        XCTAssertNoThrow(try view.inspect().find(text: TuningChatTexts.starting))
        XCTAssertNoThrow(try view.inspect().find(text: TuningChatTexts.startingStatus))
        XCTAssertThrowsError(try view.inspect().find(button: TuningChatTexts.openInTerminal))
        XCTAssertThrowsError(try view.inspect().find(text: "WORKCHAT"))
    }

    func testFailedShowsTheErrorAndTryAgain() throws {
        let log = PanelLog()
        let view = panel(.failed("Your organization doesn't allow Claude Code."), log: log)
        XCTAssertNoThrow(try view.inspect().find(text: "Your organization doesn't allow Claude Code."))
        XCTAssertThrowsError(try view.inspect().find(button: TuningChatTexts.newSession))
        try view.inspect().find(button: TuningChatTexts.tryAgain).tap()
        XCTAssertEqual(log.retries, 1)
        XCTAssertEqual(log.tunes, 0)
    }

    /// C2: after a failed resume of a remembered session, New Tuning
    /// Session is offered beside Try Again.
    func testFailedWithAStoredSessionOffersANewSession() throws {
        let log = PanelLog()
        let view = panel(.failed("Your organization doesn't allow Claude Code."), log: log, hasStoredSession: true)
        try view.inspect().find(button: TuningChatTexts.newSession).tap()
        XCTAssertNoThrow(try view.inspect().find(button: TuningChatTexts.tryAgain))
        XCTAssertEqual(log.newSessions, 1)
    }

    func testNotRunningOffersResume() throws {
        let log = PanelLog()
        let view = panel(.notRunning(5), log: log)
        XCTAssertNoThrow(try view.inspect().find(text: ReviewAgentChatPanel.notRunningText))
        XCTAssertNoThrow(try view.inspect().find(text: "Claude Code · not running"))
        XCTAssertThrowsError(try view.inspect().find(text: "WORKCHAT"))
        try view.inspect().find(button: TuningChatTexts.resume).tap()
        try view.inspect().find(button: TuningChatTexts.openInTerminal).tap()
        XCTAssertEqual(log.tunes, 1)
        XCTAssertEqual(log.terminals, [5])
    }
}

/// Records what the panel's buttons asked for.
@MainActor
private final class PanelLog {
    var terminals: [Int64] = []
    var newSessions = 0
    var tunes = 0
    var retries = 0
}

/// A start the test holds until it opens it.
private actor StartGate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}
