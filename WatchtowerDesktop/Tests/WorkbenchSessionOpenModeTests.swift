import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// #2465 on the Swift paths: the mode a session opens in (the workbench's
/// preferred one, `WorkspaceLayout.prefersWorkchat`), who writes it, and
/// the Workchat of a session that is not up yet.
@MainActor
final class WorkbenchSessionOpenModeTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var center: TerminalCenter!
    /// Runs as the launch makes its process: after the start placed its
    /// row, before the launch returns and places it again.
    private var onLaunch: (() -> Void)?

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchSessionOpenModeTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt open mode \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder.appendingPathComponent("acme"), withIntermediateDirectories: true)
        onLaunch = nil
        center = TerminalCenter { [weak self] in
            self?.onLaunch?()
            return FakeTerminalSession(pid: 0)
        }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        vm.now = { Date(timeIntervalSince1970: 1_000_000) }
        vm.resolveAgentHome = { _ in URL(fileURLWithPath: "/Users/example/.codex") }
        vm.tower = FakeScreenTower.applying(pool)
        return vm
    }

    private func workbench() async throws -> Int64 {
        let path = folder.appendingPathComponent("acme").path
        return try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: path) }
    }

    private func session(_ p: Int64, _ title: String) async throws -> TerminalSession {
        let folderPath = folder.appendingPathComponent("acme").path
        return try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: p, kind: .claude, title: title, folderPath: folderPath,
                                                        claudeSessionID: UUID().uuidString.lowercased()))
        }
    }

    /// The toggle-during-start race on the Swift path (createAndActivate,
    /// then activate's placement after the launch): the toggle wins.
    func testAToggleWhileASwiftStartLaunchesSurvivesIt() async throws {
        let p = try await workbench()
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        var toggled: Int64?
        onLaunch = {
            guard let id = vm.layout.shownSessionIDs.first else { return }
            toggled = id
            vm.toggleMode(sessionID: id, projectID: p)
        }
        await vm.newSession(projectID: p, agent: .claude)

        let id = try XCTUnwrap(toggled, "the start placed its row before the launch")
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(id)])
        XCTAssertTrue(vm.layout.workchatSessions.contains(id), "the placement after the launch keeps the toggled mode")
        XCTAssertTrue(vm.layout.prefersWorkchat)
        XCTAssertFalse(vm.freshModeRecorded.contains(id), "the start's bookkeeping ends with it")
    }

    /// Start fresh keeps the mode the session is shown in — no fresh-mode
    /// record over it — and its Workchat reads Starting… until the launch.
    func testStartFreshKeepsTheModeShownAndIsStarting() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        var layout = vm.layout
        layout.setMode(true, sessionID: one.id) // shown in Workchat, Terminal preferred
        layout.show(.sessionChat(one.id))
        vm.layout = layout
        var phase: WorkchatStartPresentation.Phase?
        onLaunch = { phase = vm.workchatStartPhase(sessionID: one.id, projectID: p) }
        await vm.startFresh(one, placement: .inPlace)

        XCTAssertEqual(phase, .starting, "the Workchat says Starting…, not Session finished")
        XCTAssertFalse(vm.preparingSessions.contains(one.id))
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(one.id)])
        XCTAssertTrue(vm.layout.workchatSessions.contains(one.id), "the record matches the pane on screen")
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }

    /// The strip's Workchat over a report: an open that fails (the session
    /// is gone) gives the session's mode back and never writes the
    /// workbench's preferred one.
    func testAFailedOpenRollsBackAndNeverPrefers() async throws {
        let p = try await workbench()
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showSession(9_999, workchat: true, inPane: vm.layout.primary, projectID: p)
        XCTAssertFalse(vm.layout.workchatSessions.contains(9_999))
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }

    /// A superseded open (A) never rolls back a later choice (B): A's
    /// preferred mode is written only after its own success.
    func testASupersededFailedOpenKeepsALaterChoice() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showTerminal(sessionID: one.id, projectID: p)
        XCTAssertFalse(vm.layout.prefersWorkchat)
        // A suspends in its list read (the session is unknown), B chooses
        // meanwhile, then A resumes and fails.
        let read = vm.readWorkbenchSessions
        var gate: CheckedContinuation<Void, Never>?
        vm.readWorkbenchSessions = { id in
            await withCheckedContinuation { gate = $0 }
            return try await read(id)
        }
        let a = Task { await vm.showSession(9_999, workchat: true, inPane: .board, projectID: p) }
        for _ in 0..<100_000 where gate == nil { await Task.yield() }
        let suspended = try XCTUnwrap(gate, "A waits in its read")
        XCTAssertTrue(vm.layout.workchatSessions.contains(9_999), "A's speculative session mode is written")
        vm.toggleMode(sessionID: one.id, projectID: p) // B: Workchat chosen while A waits
        vm.readWorkbenchSessions = read
        suspended.resume()
        await a.value

        XCTAssertTrue(vm.layout.prefersWorkchat, "B's choice stands")
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(one.id)])
    }

    /// The Session tab restores the recorded mode: a detour, never a
    /// choice — the workbench's preferred mode stays, either half.
    func testTheSessionTabNeverWritesThePreferredMode() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let fetched = try await pool.read { try WorkbenchQueries.fetch($0, id: p) }
        let project = try XCTUnwrap(fetched)
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showTerminal(sessionID: one.id, projectID: p)
        var layout = vm.layout
        layout.setMode(true, sessionID: one.id)
        layout.show(.board)
        vm.layout = layout
        await vm.showSessionTab(project: project)
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(one.id)])
        XCTAssertFalse(vm.layout.prefersWorkchat, "Workchat restored, not chosen")

        layout = vm.layout
        layout.chooseMode(true, sessionID: 9_999)
        layout.setMode(false, sessionID: one.id)
        layout.show(.board)
        vm.layout = layout
        await vm.showSessionTab(project: project)
        XCTAssertEqual(vm.layout.visiblePanes, [.session(one.id)])
        XCTAssertTrue(vm.layout.prefersWorkchat, "Terminal restored, not chosen")
    }

    /// The prompt notice's Show in Terminal is a detour too.
    func testThePromptNoticesShowInTerminalKeepsThePreferredMode() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showWorkchat(sessionID: one.id, projectID: p)
        XCTAssertTrue(vm.layout.prefersWorkchat)
        await vm.showTerminalFromWorkchat(sessionID: one.id, projectID: p) // SessionPromptNotice's action
        XCTAssertEqual(vm.layout.visiblePanes, [.session(one.id)])
        XCTAssertTrue(vm.layout.prefersWorkchat)
    }

    /// The line where the composer goes: unsupported beats everything, a
    /// launch refusal beats Starting…, Starting… beats the finished line.
    func testEndedLineOrder() {
        XCTAssertEqual(SessionChatView.endedLine(kind: .claude, finishedShown: true, starting: true),
                       WorkchatStartPresentation.startingLine)
        XCTAssertEqual(SessionChatView.endedLine(kind: .claude, finishedShown: false, starting: true),
                       WorkchatStartPresentation.startingLine)
        XCTAssertEqual(SessionChatView.endedLine(kind: .unsupported("gemini"), finishedShown: true, starting: true,
                                                 launchRefusal: "refused"),
                       TerminalSession.Kind.unsupported("gemini").unsupportedMessage)
        XCTAssertEqual(SessionChatView.endedLine(kind: .claude, finishedShown: true, starting: true, launchRefusal: "refused"),
                       "refused")
        XCTAssertEqual(SessionChatView.endedLine(kind: .claude, finishedShown: true), SessionChatView.finishedLine)
    }

    /// Round 3, item 1: an open refused while the session's terminal is on
    /// screen never makes the requested Workchat the preferred mode.
    func testARefusedOpenNeverPrefers() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        var layout = vm.layout
        layout.show(.session(one.id))
        vm.layout = layout
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }
        await vm.showWorkchat(sessionID: one.id, projectID: p)
        XCTAssertEqual(vm.layout.visiblePanes, [.session(one.id)])
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }

    /// Round 3, item 2: the choice is committed with the placement, so a
    /// switch that begins during the open's bookkeeping (here, the title
    /// refresh of the session focused before) does not drop it.
    func testAChoiceSurvivesASwitchDuringItsOpensBookkeeping() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let two = try await session(p, "two")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showSession(id: two.id)
        var switched = false
        vm.titleService = { [weak vm] _ in
            if !switched {
                switched = true
                vm?.beginSwitch(projectID: p) // a new session's switch begins
            }
            return .init(title: "", written: false)
        }
        await vm.showWorkchat(sessionID: one.id, projectID: p)
        XCTAssertTrue(switched, "the later switch ran during the open")
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(one.id)])
        XCTAssertTrue(vm.layout.prefersWorkchat)
    }

    /// Round 3, item 4: Show in Terminal over a Workchat hidden under another
    /// pane's expansion puts the terminal on screen, and stays a detour.
    func testShowInTerminalUnderAnotherPanesExpansion() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        var layout = WorkspaceLayout.default // the Board
        layout.split(with: .sessionChat(one.id))
        layout.toggleExpand(.board)
        XCTAssertEqual(layout.visiblePanes, [.board], "the Workchat is hidden under the Board's expansion")
        layout.chooseMode(true, sessionID: one.id)
        vm.layout = layout
        await vm.showTerminalFromWorkchat(sessionID: one.id, projectID: p)
        XCTAssertEqual(vm.layout.visiblePanes, [.session(one.id)])
        XCTAssertEqual(vm.layout.secondary, .session(one.id))
        XCTAssertTrue(vm.layout.prefersWorkchat, "a detour")
    }

    /// Round 3, item 5: a launch that ended with a non-zero code shows the
    /// terminal pane's exit line in the Workchat; a normal exit keeps the
    /// finished line.
    func testLaunchProblemFollowsTheTerminalPane() {
        let problem = WorkbenchesViewModel.launchProblem
        XCTAssertEqual(problem(.exited(127), .claude), TerminalLaunch.exitMessage(code: 127, agent: .claude))
        XCTAssertEqual(problem(.exited(1), .codex), TerminalLaunch.exitMessage(code: 1, agent: .codex))
        XCTAssertNil(problem(.exited(0), .claude))
        XCTAssertNil(problem(.exited(nil), .claude))
        XCTAssertNil(problem(.running, .claude))
        XCTAssertEqual(problem(.unavailable("refused"), .claude), "refused")
        XCTAssertEqual(SessionChatView.endedLine(kind: .claude, finishedShown: true, launchRefusal: problem(.exited(0), .claude)),
                       SessionChatView.finishedLine)
    }

    /// Round 4, item 1: Open in Workchat on a session whose folder is gone
    /// places its error pane, and is no choice to keep.
    func testAFailedLaunchIsNoChoice() async throws {
        let p = try await workbench()
        let gone = folder.appendingPathComponent("gone").path
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: p, kind: .claude, title: "gone", folderPath: gone,
                                                        claudeSessionID: UUID().uuidString.lowercased()))
        }
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showWorkchat(sessionID: row.id, projectID: p)
        XCTAssertEqual(vm.layout.visiblePanes, [.sessionChat(row.id)])
        XCTAssertEqual(vm.launchProblem(sessionID: row.id, projectID: p), "The folder \(gone) no longer exists.")
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }

    /// Round 4, item 2: a split pane's picker choosing a session's Workchat
    /// is a choice of mode; a session pick there stays a restore.
    func testTheSplitPickersWorkchatIsAChoice() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        await vm.showInPane(vm.layout.primary, item: .session(one.id), projectID: p)
        XCTAssertFalse(vm.layout.prefersWorkchat, "a session pick restores its mode")
        var layout = vm.layout
        layout.split(with: .board)
        vm.layout = layout
        await vm.showInPane(.board, item: .sessionChat(one.id), projectID: p)
        XCTAssertEqual(vm.layout.visiblePanes, [.session(one.id), .sessionChat(one.id)])
        XCTAssertTrue(vm.layout.workchatSessions.contains(one.id))
        XCTAssertTrue(vm.layout.prefersWorkchat)
    }

    /// Round 4, items 3 and 4: the root follow restarts when the waiting
    /// notice appears under an unchanged state; only the root feed polls
    /// for it, the subagent views stay on the session's busy state.
    func testTheRootFollowRestartsAndOnlyItPollsForTheNotice() {
        typealias Key = SessionChatView.MainFollowKey
        XCTAssertNotEqual(Key(state: .waitingOnAsk, root: true, waiting: false), Key(state: .waitingOnAsk, root: true, waiting: true))
        let waiting = SessionChatView.follows(busy: false, phase: .waitingInTerminal)
        XCTAssertTrue(waiting.rootFeed)
        XCTAssertFalse(waiting.subagents)
        let busy = SessionChatView.follows(busy: true, phase: .none)
        XCTAssertTrue(busy.rootFeed)
        XCTAssertTrue(busy.subagents)
        XCTAssertFalse(SessionChatView.follows(busy: false, phase: .none).rootFeed)
    }

    /// Round 5, item 1: a Codex resume whose saved-session check fails
    /// launches nothing; Open in Workchat there is no choice to keep.
    func testAFailedCodexResumeCheckIsNoChoice() async throws {
        let p = try await workbench()
        let folderPath = folder.appendingPathComponent("acme").path
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: p, kind: .codex, title: "codex", folderPath: folderPath,
                                                        claudeSessionID: UUID().uuidString.lowercased()))
        }
        let vm = makeVM()
        vm.resolveAgentHome = { _ in nil } // the check cannot resolve Codex's home: it fails
        await vm.reload()
        vm.drill(into: p)
        await vm.showWorkchat(sessionID: row.id, projectID: p)
        XCTAssertTrue(vm.sessionErrors[p]?.hasPrefix("Could not check") == true, String(describing: vm.sessionErrors[p]))
        XCTAssertFalse(center.liveIDs.contains(row.id))
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }

    /// Round 5, item 2: a phone-started session is a new session — shown in
    /// the workbench's preferred mode, which its placement never writes.
    func testAPhoneStartedSessionOpensInThePreferredMode() async throws {
        let p = try await workbench()
        let one = try await session(p, "one")
        let two = try await session(p, "two")
        let vm = makeVM()
        await vm.reload()
        vm.drill(into: p)
        var layout = vm.layout
        layout.chooseMode(true, sessionID: 9_999)
        vm.layout = layout
        await vm.showPhoneStartedSession(one.id, projectID: p)
        XCTAssertTrue(vm.layout.visiblePanes.contains(.sessionChat(one.id)))
        XCTAssertTrue(vm.layout.prefersWorkchat)

        layout = vm.layout
        layout.prefersWorkchat = false
        vm.layout = layout
        await vm.showPhoneStartedSession(two.id, projectID: p)
        XCTAssertTrue(vm.layout.visiblePanes.contains(.session(two.id)))
        XCTAssertFalse(vm.layout.prefersWorkchat)
    }
}
