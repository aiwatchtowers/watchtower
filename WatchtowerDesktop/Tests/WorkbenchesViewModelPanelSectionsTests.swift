import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The sessions panel's main list and "▸ N finished" group as the view
/// model serves them (board #480, spec 2026-10-12-sessions-panel-design
/// §3): the remembered fold, ⌘1…⌘9, the drag, the on-screen session that
/// never jumps, and the one order the switcher and ⌘K share. No subprocess
/// is spawned: the terminal center runs fake processes, the states come
/// from a fixed reader.
@MainActor
final class WorkbenchesViewModelPanelSectionsTests: XCTestCase {
    /// The rows the state center reads, set by the test.
    private final class StateRows: @unchecked Sendable {
        private let lock = NSLock()
        private var stored: [SessionAgentStateRow] = []
        var value: [SessionAgentStateRow] {
            get { lock.withLock { stored } }
            set { lock.withLock { stored = newValue } }
        }
    }

    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var center: TerminalCenter!
    private var rows: StateRows!
    private var agentStates: SessionAgentStateCenter!
    private var projectID: Int64 = 0

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelPanelSectionsTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt sections \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        center = TerminalCenter { FakeTerminalSession(pid: 0) }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
        let rows = StateRows()
        self.rows = rows
        agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: center, interval: .seconds(3600),
            notifier: RecordingSessionNotifier(), notificationCenter: NotificationCenter()
        ) { _ in rows.value }
        projectID = try await workbench("acme")
    }

    override func tearDown() async throws {
        agentStates.stop()
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Harness

    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center, agentStates: agentStates)
        vm.titleService = { _ in .init(title: "", written: false) }
        return vm
    }

    private func workbench(_ name: String) async throws -> Int64 {
        let path = folder.appendingPathComponent(name).path
        try FileManager.default.createDirectory(atPath: path, withIntermediateDirectories: true)
        return try await pool.write { try TestDatabase.insertWorkbench($0, name: name, folder: path) }
    }

    private func insertSession(_ title: String) async throws -> TerminalSession {
        let projectID = projectID
        let folderPath = folder.path
        return try await pool.write {
            try TerminalSessionQueries.create($0, .init(
                projectID: projectID, kind: .claude, title: title, folderPath: folderPath,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
    }

    /// A state row; `finishedAt` set = finished (with no open ask: the group).
    private func stateRow(_ session: TerminalSession, finishedAt: String? = nil) -> SessionAgentStateRow {
        SessionAgentStateRow(id: session.id, projectID: projectID, title: session.title, agentState: nil,
                             agentStateAt: nil, workbenchName: "acme", finishedAt: finishedAt)
    }

    /// The states read now, as the poll would.
    private func setStates(_ next: [SessionAgentStateRow]) async {
        rows.value = next
        await agentStates.poll()
    }

    /// The workbench page with its list loaded.
    private func page(_ vm: WorkbenchesViewModel) async {
        await vm.reload()
        vm.selectedWorkbenchID = projectID
        await vm.loadSessions(projectID: projectID)
    }

    private func putOnScreen(_ session: TerminalSession, _ vm: WorkbenchesViewModel) {
        var layout = WorkspaceLayout.default
        layout.primary = .session(session.id)
        vm.setLayout(layout, projectID: projectID)
    }

    private func onScreen(_ vm: WorkbenchesViewModel) -> WorkspacePane? {
        vm.layout(projectID: projectID).visiblePanes.first
    }

    // MARK: - Tests

    func testFinishedFoldIsRememberedPerWorkbench() async throws {
        let other = try await workbench("beta")
        let vm = makeVM()
        XCTAssertFalse(vm.isFinishedGroupExpanded(projectID: projectID), "folded until the owner opens it")
        vm.setFinishedGroupExpanded(true, projectID: projectID)
        XCTAssertTrue(vm.isFinishedGroupExpanded(projectID: projectID))
        XCTAssertTrue(vm.panelSections(projectID: projectID).expanded)
        XCTAssertFalse(vm.isFinishedGroupExpanded(projectID: other), "per workbench")

        let relaunched = makeVM()
        XCTAssertTrue(relaunched.isFinishedGroupExpanded(projectID: projectID), "remembered across launches")
        XCTAssertFalse(relaunched.isFinishedGroupExpanded(projectID: other))
        relaunched.setFinishedGroupExpanded(false, projectID: projectID)
        XCTAssertFalse(makeVM().isFinishedGroupExpanded(projectID: projectID))
    }

    /// ⌘2 is the second main row; a folded group's rows have no number,
    /// an open group's follow the main list.
    func testShortcutOpensTheNumberedRowWithTheGroupFolded() async throws {
        let done = try await insertSession("Session A")
        let second = try await insertSession("Session B")
        let first = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        await setStates([stateRow(done, finishedAt: "2026-10-12T10:00:00.000Z")])
        XCTAssertEqual(vm.panelSections(projectID: projectID).shortcutOrder, [first.id, second.id])

        await vm.openSession(atShortcut: 2)
        XCTAssertEqual(onScreen(vm), .session(second.id))
        await vm.openSession(atShortcut: 3)
        XCTAssertEqual(onScreen(vm), .session(second.id), "a folded group's row is unreachable by ⌘N")

        vm.setFinishedGroupExpanded(true, projectID: projectID)
        await vm.openSession(atShortcut: 3)
        XCTAssertEqual(onScreen(vm), .session(done.id), "the open group is numbered after the main list")
    }

    /// A drag in the main list keeps a group session's saved slot: once it
    /// leaves the group it is back where it was.
    func testDragInMainKeepsAGroupSessionsSlot() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        vm.moveSessions(vm.orderedSessions(projectID: projectID), projectID: projectID, from: [0], to: 3)
        XCTAssertEqual(vm.orderedSessions(projectID: projectID).map(\.id), [b.id, a.id, c.id])

        await setStates([stateRow(a, finishedAt: "2026-10-12T10:00:00.000Z")])
        let main = vm.panelSections(projectID: projectID).main.map(\.session)
        XCTAssertEqual(main.map(\.id), [b.id, c.id])
        vm.moveSessions(main, projectID: projectID, from: [1], to: 0)
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [c.id, b.id])

        await setStates([stateRow(a)])
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [c.id, a.id, b.id],
                       "resumed: back in its own slot, not on top")
    }

    /// §3.3: the session on screen finishing stays in its main-list slot;
    /// once another session comes on screen it moves to the group.
    func testSessionFinishingOnScreenStaysInMainUntilSwitchedAway() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let vm = makeVM()
        await page(vm)
        putOnScreen(a, vm)
        await setStates([stateRow(a), stateRow(b)])
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [b.id, a.id])

        await setStates([stateRow(a, finishedAt: "2026-10-12T10:00:00.000Z"), stateRow(b)])
        let kept = vm.panelSections(projectID: projectID)
        XCTAssertEqual(kept.main.map(\.id), [b.id, a.id], "does not jump under the owner's eyes")
        XCTAssertEqual(kept.finishedCount, 0)

        putOnScreen(b, vm)
        let moved = vm.panelSections(projectID: projectID)
        XCTAssertEqual(moved.main.map(\.id), [b.id])
        XCTAssertEqual(moved.finishedCount, 1)
        XCTAssertNil(moved.pinned, "not on screen: nothing pinned")

        putOnScreen(a, vm)
        let pinned = vm.panelSections(projectID: projectID)
        XCTAssertEqual(pinned.pinned?.id, a.id, "back on screen from the folded group: pinned under its header")
        XCTAssertEqual(pinned.main.map(\.id), [b.id])
    }

    func testGoToCurrentSectionListsMainThenFinished() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        await setStates([
            stateRow(a, finishedAt: "2026-10-12T09:00:00.000Z"), stateRow(c, finishedAt: "2026-10-12T10:00:00.000Z")
        ])
        await vm.loadGoToPalette()
        let current = try XCTUnwrap(vm.goToSections(query: "").first)
        XCTAssertEqual(current.kind, .currentSessions)
        XCTAssertEqual(current.items.map(\.id), ["session-\(b.id)", "session-\(c.id)", "session-\(a.id)"],
                       "the main list, then the group newest finished first — folded or not")
    }

    func testSwitcherListsFinishedAfterTheMainRows() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        await setStates([stateRow(b, finishedAt: "2026-10-12T10:00:00.000Z")])
        let sections = vm.panelSections(projectID: projectID)
        XCTAssertEqual(sections.main.map(\.id), [c.id, a.id])
        XCTAssertEqual(sections.groupRows.map(\.id), [b.id], "listed by the switcher while folded in the panel")
        XCTAssertEqual(sections.searchRows.map(\.shortcut), [1, 2, nil])
        XCTAssertEqual(vm.panelOrderedSessions(projectID: projectID).map(\.id), [c.id, a.id, b.id])
    }

    /// The switcher's order is worked out without the rows' place lines
    /// (it is read on every render): it is still the panel's own order,
    /// row for row, with a drag, a finished group and place lines in play.
    func testTheOrderWithoutPlaceLinesIsThePanelsSearchOrder() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let d = try await insertSession("Session D")
        let vm = makeVM()
        await page(vm)
        vm.moveSessions(vm.orderedSessions(projectID: projectID), projectID: projectID, from: [0], to: 4)
        await setStates([
            stateRow(a, finishedAt: "2026-10-12T09:00:00.000Z"), stateRow(c, finishedAt: "2026-10-12T10:00:00.000Z")
        ])
        let panel = vm.panelSections(projectID: projectID).searchRows
        XCTAssertEqual(panel.count, 4)
        XCTAssertTrue(panel.allSatisfy { $0.place != nil }, "the panel's rows carry their place lines")
        XCTAssertEqual(Set(panel.map(\.session.id)), [a.id, b.id, c.id, d.id])
        XCTAssertEqual(vm.panelOrderedSessions(projectID: projectID).map(\.id), panel.map(\.session.id))
    }

    /// PROJ-11(b): a session strip's sessions menu — the page's session
    /// switcher — lists the main rows, then every finished one (folded in
    /// the panel or not), as Go to… does.
    func testStripSessionsMenuListsFinishedAfterTheMainRows() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        await setStates([stateRow(b, finishedAt: "2026-10-12T10:00:00.000Z")])
        let project = try XCTUnwrap(vm.summaries.first { $0.id == projectID }?.project)
        let menu = WorkbenchSessionsMenu(vm: vm, project: project, slot: .session(a.id))
        let titles = try menu
            .inspect()
            .findAll(ViewType.Button.self)
            .compactMap { try? $0.labelView().text().string() }
            .filter { $0.hasPrefix("Session ") }
        XCTAssertEqual(titles, ["Session C", "Session A", "Session B"])
    }

    // MARK: - Opening a finished session (#480 fix round)

    private let finishStamp = "2026-10-12T10:00:00.000Z"

    private func showBoard(_ vm: WorkbenchesViewModel) {
        var layout = WorkspaceLayout.default
        layout.primary = .board
        vm.setLayout(layout, projectID: projectID)
    }

    /// A finished session opened from the folded group through `open` —
    /// launched, as a click on a row not running does — stays in the group,
    /// pinned under the header, before and after the states are read again.
    func testOpenLaunchingAFinishedSessionKeepsItPinnedInTheGroup() async throws {
        try await assertOpeningKeepsItPinned { vm, session in await vm.open(session) }
    }

    /// The same through `showSession` (a row or pinned-row click, the
    /// switcher, ⌘K).
    func testShowSessionLaunchingAFinishedSessionKeepsItPinnedInTheGroup() async throws {
        try await assertOpeningKeepsItPinned { vm, session in await vm.showSession(id: session.id) }
    }

    private func assertOpeningKeepsItPinned(
        _ openIt: (WorkbenchesViewModel, TerminalSession) async -> Void, line: UInt = #line
    ) async throws {
        let done = try await insertSession("Session A")
        let other = try await insertSession("Session B")
        let vm = makeVM()
        await page(vm)
        await setStates([stateRow(done, finishedAt: finishStamp), stateRow(other)])
        await openIt(vm, done)
        XCTAssertTrue(center.liveIDs.contains(done.id), "opening launched it", line: line)
        XCTAssertEqual(onScreen(vm), .session(done.id), line: line)
        let launched = vm.panelSections(projectID: projectID)
        XCTAssertEqual(launched.main.map(\.id), [other.id], "a launch is not a resume", line: line)
        XCTAssertEqual(launched.pinned?.id, done.id, "pinned under the folded header", line: line)

        await agentStates.poll()
        let reread = vm.panelSections(projectID: projectID)
        XCTAssertEqual(reread.main.map(\.id), [other.id], "still finished once the states are read", line: line)
        XCTAssertEqual(reread.pinned?.id, done.id, line: line)
    }

    /// ⌘N reaches a group row only while the group is open: launched by it,
    /// the row stays in the open group.
    func testShortcutLaunchingAnOpenGroupRowKeepsItInTheGroup() async throws {
        let done = try await insertSession("Session A")
        let other = try await insertSession("Session B")
        let vm = makeVM()
        await page(vm)
        vm.setFinishedGroupExpanded(true, projectID: projectID)
        await setStates([stateRow(done, finishedAt: finishStamp), stateRow(other)])

        await vm.openSession(atShortcut: 2)
        XCTAssertTrue(center.liveIDs.contains(done.id))
        XCTAssertEqual(onScreen(vm), .session(done.id))
        await agentStates.poll()
        let sections = vm.panelSections(projectID: projectID)
        XCTAssertEqual(sections.main.map(\.id), [other.id])
        XCTAssertEqual(sections.finished.map(\.id), [done.id], "stays in the open group")
    }

    /// The kept section lasts while the session stays on screen: A
    /// finishing on screen keeps its main slot, the owner switches to the
    /// Board, and A shown again is decided afresh — pinned, not main.
    func testFinishedOnScreenThenBoardThenBackIsPinned() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let vm = makeVM()
        await page(vm)
        putOnScreen(a, vm)
        await setStates([stateRow(a), stateRow(b)])
        await setStates([stateRow(a, finishedAt: finishStamp), stateRow(b)])
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [b.id, a.id], "kept while on screen")

        showBoard(vm)
        XCTAssertNil(vm.stickySection, "no session on screen: nothing kept")
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [b.id])

        putOnScreen(a, vm)
        let back = vm.panelSections(projectID: projectID)
        XCTAssertEqual(back.main.map(\.id), [b.id])
        XCTAssertEqual(back.pinned?.id, a.id, "shown again from the folded group: pinned")
    }

    /// A new prompt (Go clears `finished_at`) brings the pinned on-screen
    /// session back to its saved main-list slot.
    func testNewPromptReturnsThePinnedSessionToItsMainSlot() async throws {
        let a = try await insertSession("Session A")
        let b = try await insertSession("Session B")
        let c = try await insertSession("Session C")
        let vm = makeVM()
        await page(vm)
        await setStates([stateRow(b, finishedAt: finishStamp)])
        await vm.showSession(id: b.id)
        let pinned = vm.panelSections(projectID: projectID)
        XCTAssertEqual(pinned.pinned?.id, b.id)

        await setStates([stateRow(b)])
        let resumed = vm.panelSections(projectID: projectID)
        // The panel's scroll follows the row to its new place (#561).
        XCTAssertEqual(PanelSelectionScrollPolicy<Int64>.movedSelection(
            from: pinned.panelScrollPath(to: b.id), to: resumed.panelScrollPath(to: b.id)
        ), b.id)
        XCTAssertEqual(resumed.main.map(\.id), [c.id, b.id, a.id], "back in its own slot")
        XCTAssertNil(resumed.pinned)
        XCTAssertEqual(resumed.finishedCount, 0)
    }

    // MARK: - A workbench shell (spec 2026-11-27 workbench shell session)

    /// A plain terminal started from the workbench lists in the main list as
    /// a plain running row; once its process exits it stays there "Not
    /// running" and never folds into the finished group. Its state is never
    /// an agent state, whatever the poll reads for it.
    func testExitedShellStaysInMainAsNotRunningNeverFinished() async throws {
        let agent = try await insertSession("Session A")
        let vm = makeVM()
        await page(vm)
        await vm.newShell(projectID: projectID)
        let shell = try XCTUnwrap(vm.terminalSessions[projectID]?.first { $0.kind == .shell })
        XCTAssertTrue(center.liveIDs.contains(shell.id), "started on a fake process")

        // The reader lists a live shell row (kind shell, no agent columns).
        let shellRow = SessionAgentStateRow(id: shell.id, projectID: projectID, title: shell.title, agentState: nil,
                                            agentStateAt: nil, workbenchName: "acme", kind: "shell")
        await setStates([stateRow(agent, finishedAt: finishStamp), shellRow])
        let running = vm.panelSections(projectID: projectID)
        let live = try XCTUnwrap(running.main.first { $0.id == shell.id }, "a running shell is in the main list")
        XCTAssertEqual(live.state.kind, .running)
        XCTAssertEqual(live.caption, "Running")

        try XCTUnwrap(center.process(for: shell.id) as? FakeTerminalSession).onExit?(0)
        XCTAssertFalse(center.liveIDs.contains(shell.id), "the shell's process exited")
        await setStates([stateRow(agent, finishedAt: finishStamp)])
        putOnScreen(agent, vm)
        vm.setFinishedGroupExpanded(true, projectID: projectID)

        let exited = vm.panelSections(projectID: projectID)
        let row = try XCTUnwrap(exited.main.first { $0.id == shell.id }, "an exited shell stays in the main list")
        XCTAssertEqual(row.state.kind, .notStarted)
        XCTAssertFalse(row.state.live)
        XCTAssertEqual(row.caption?.hasPrefix("Not running"), true, row.caption ?? "nil")
        XCTAssertFalse(exited.groupRows.contains { $0.id == shell.id }, "never in the finished group")
        XCTAssertEqual(exited.groupRows.map(\.id), [agent.id], "the finished agent folds, the shell does not")
        let agentKinds: Set<SessionSwitcherPresentation.State.Kind> = [
            .working, .waitingOnAsk, .readyToCheck, .needsApproval, .finished, .stopped, .background,
            .specReview, .subSessionsWorking, .failed
        ]
        for state in [live.state, row.state] {
            XCTAssertFalse(agentKinds.contains(state.kind), "a shell never shows an agent state: \(state.kind)")
        }
        XCTAssertFalse(row.caption?.contains("Waiting") ?? false)
        XCTAssertFalse(row.caption?.contains("Working") ?? false)
    }

    // MARK: - A goal's sessions under its umbrella (spec 2026-12-31-watchman-sub-sessions-view, part 2)

    /// A center that read `goals`: each one's target, the session that shows its view, then the goal's other sessions.
    private func watchman(_ goals: [(target: Int64, sessions: [Int64])], waiting: Set<Int64> = []) -> WatchmanCenter {
        var armings: [Int64: WatchmanArmedState] = [:]
        for goal in goals {
            for id in goal.sessions {
                armings[id] = WatchmanArmedState(
                    arming: .viaTarget(since: nil), targets: [goal.target], goal: .init(met: 0, total: 1),
                    goalTarget: goal.target, umbrella: id == goal.sessions[0] ? nil : goal.sessions[0], workbench: projectID)
            }
        }
        return WatchmanCenter(runner: FakeCLIRunner(), armings: armings, waiting: waiting)
    }

    private func sessions(_ count: Int) async throws -> [Int64] {
        var ids: [Int64] = []
        for index in 0..<count { ids.append(try await insertSession("Session \(index)").id) }
        return ids
    }

    private func fold(_ vm: WorkbenchesViewModel, _ umbrella: Int64) -> GoalFold? {
        vm.panelSections(projectID: projectID).folds[umbrella]
    }

    func testAGoalsFoldIsRememberedPerGoal() async throws {
        let ids = try await sessions(5)
        let center = watchman([(70, [ids[0], ids[1], ids[2]]), (80, [ids[3], ids[4]])])
        let vm = makeVM()
        vm.watchman = center
        await page(vm)
        XCTAssertEqual(fold(vm, ids[0])?.expanded, false, "folded until the owner opens it")
        XCTAssertEqual(fold(vm, ids[0])?.rows.count, 2)

        vm.setGoalFoldExpanded(true, goalTarget: 70, projectID: projectID)
        XCTAssertEqual(fold(vm, ids[0])?.expanded, true)
        XCTAssertEqual(fold(vm, ids[3])?.expanded, false, "a second goal is not touched")

        let relaunched = makeVM()
        relaunched.watchman = center
        await page(relaunched)
        XCTAssertEqual(fold(relaunched, ids[0])?.expanded, true, "remembered across launches")
        XCTAssertEqual(fold(relaunched, ids[3])?.expanded, false)

        let moved = watchman([(70, [ids[1], ids[0], ids[2]]), (80, [ids[3], ids[4]])])
        relaunched.watchman = moved
        XCTAssertNil(fold(relaunched, ids[0]))
        XCTAssertEqual(fold(relaunched, ids[1])?.expanded, true, "another session shows the goal's view: the fold goes along")

        relaunched.setGoalFoldExpanded(false, goalTarget: 70, projectID: projectID)
        XCTAssertEqual(fold(relaunched, ids[1])?.expanded, false)
        let again = makeVM()
        XCTAssertFalse(again.isGoalFoldExpanded(goalTarget: 70, projectID: projectID))
        withExtendedLifetime((center, moved)) {}
    }

    /// Until the arming is read nobody knows who has a view: the panel is today's, as the panes are.
    func testNothingFoldsBeforeTheArmingIsRead() async throws {
        let ids = try await sessions(2)
        let unread = WatchmanCenter(runner: FakeCLIRunner(), waiting: [ids[1]])
        let vm = makeVM()
        vm.watchman = unread
        await page(vm)
        XCTAssertTrue(vm.panelSections(projectID: projectID).folds.isEmpty)
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [ids[1], ids[0]])
        let read = watchman([(70, ids)])
        vm.watchman = read
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [ids[0]])
        withExtendedLifetime((unread, read)) {}
    }

    /// ⌘2 under a closed fold is the next row of the main list; with the fold open, the first row in it.
    func testShortcutsSkipAClosedFold() async throws {
        let ids = try await sessions(4)
        let center = watchman([(70, [ids[3], ids[2], ids[1]])])
        let vm = makeVM()
        vm.watchman = center
        await page(vm)
        XCTAssertEqual(vm.panelSections(projectID: projectID).shortcutOrder, [ids[3], ids[0]])
        XCTAssertEqual(vm.panelOrderedSessions(projectID: projectID).map(\.id), ids.reversed(), "the switcher lists all")
        await vm.openSession(atShortcut: 2)
        XCTAssertEqual(onScreen(vm), .session(ids[0]))
        vm.setGoalFoldExpanded(true, goalTarget: 70, projectID: projectID)
        await vm.openSession(atShortcut: 2)
        XCTAssertEqual(onScreen(vm), .session(ids[2]), "it opens in its own pane")
        withExtendedLifetime(center) {}
    }

    /// The owner drags sessions while a goal is folded: its hidden rows keep their saved places.
    func testDragKeepsHiddenRowsPlaces() async throws {
        let ids = try await sessions(5)
        let center = watchman([(70, [ids[0], ids[1], ids[2]])])
        let vm = makeVM()
        vm.watchman = center
        await page(vm)
        XCTAssertEqual(vm.orderedSessions(projectID: projectID).map(\.id), ids.reversed())
        let main = vm.panelSections(projectID: projectID).main.map(\.session)
        XCTAssertEqual(main.map(\.id), [ids[4], ids[3], ids[0]])

        vm.moveSessions(main, projectID: projectID, from: [2], to: 0)
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [ids[0], ids[4], ids[3]])
        XCTAssertEqual(fold(vm, ids[0])?.rows.map(\.id), [ids[2], ids[1]])
        let none = watchman([])
        vm.watchman = none
        XCTAssertEqual(vm.panelSections(projectID: projectID).main.map(\.id), [ids[0], ids[4], ids[2], ids[1], ids[3]],
                       "taken back: 2 and 1 are still third and fourth")
        withExtendedLifetime((center, none)) {}
    }

    /// The rows of an open fold are dragged among themselves, as sub-sessions were.
    func testADragInsideAnOpenFoldMovesNoOtherRow() async throws {
        let ids = try await sessions(4)
        let center = watchman([(70, [ids[3], ids[2], ids[1]])])
        let vm = makeVM()
        vm.watchman = center
        await page(vm)
        vm.setGoalFoldExpanded(true, goalTarget: 70, projectID: projectID)
        let rows = try XCTUnwrap(fold(vm, ids[3])).shown.map(\.session)
        vm.moveSessions(rows, projectID: projectID, from: [1], to: 0)
        XCTAssertEqual(vm.panelSections(projectID: projectID).visibleOrder, [ids[3], ids[1], ids[2], ids[0]])
        withExtendedLifetime(center) {}
    }

    /// Who waits comes with the arming, in one read of the database: the panel's count follows an ask and its answer.
    func testTheFoldsCountIsReadWithTheArming() async throws {
        let ids = try await sessions(3)
        let project = projectID
        let goal = try await pool.write { db -> Int64 in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", goal)
            for id in ids { try TestDatabase.setSessionTarget(db, session: id, target: goal) }
            // The umbrella's own ask is on its own row, not in the fold's count.
            for id in ids.prefix(2) { try TestDatabase.insertOwnerAsk(db, projectID: project, sessionID: id) }
            return goal
        }
        let time = StepSleep()
        let center = WatchmanCenter(runner: FakeCLIRunner()) { try await time.sleep($0) }
        let vm = makeVM()
        vm.watchman = center
        await page(vm)
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }
        XCTAssertEqual(center.sessionsWaiting, [ids[1]])
        XCTAssertEqual(fold(vm, ids[0])?.goalTarget, goal)
        XCTAssertEqual(fold(vm, ids[0])?.waiting, 1)

        let other = try DatabaseQueue(path: path)
        try await other.write { try $0.execute(sql: "UPDATE owner_asks SET status = 'answered', answer = '{}'") }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.sessionsWaiting.isEmpty }
        XCTAssertEqual(fold(vm, ids[0])?.waiting, 0)

        try await other.write { _ = try TestDatabase.insertOwnerAsk($0, projectID: project, sessionID: ids[2]) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.sessionsWaiting == [ids[2]] }
        XCTAssertEqual(fold(vm, ids[0])?.waiting, 1)
    }

    /// The fold line is a button that reads its words and whether it is open.
    func testTheFoldLineIsAButtonThatSaysItsState() async throws {
        let rows = SessionSwitcherPresentation.rows(
            [try await insertSession("Session A"), try await insertSession("Session B")], liveIDs: [], statuses: [:], now: Date())
        func fold(_ waiting: Int, expanded: Bool) -> GoalFold {
            GoalFold(umbrella: 1, goalTarget: 70, rows: rows, shown: [], waiting: waiting, expanded: expanded)
        }
        var taps = 0
        let closed = SessionsPanelGoalFold(fold: fold(1, expanded: false)) { taps += 1 }
        let button = try closed.inspect().find(ViewType.Button.self)
        XCTAssertEqual(try button.accessibilityLabel().string(), "2 sessions · 1 waiting for you")
        XCTAssertEqual(try button.accessibilityValue().string(), "Collapsed")
        try button.tap()
        XCTAssertEqual(taps, 1)
        let open = try SessionsPanelGoalFold(fold: fold(0, expanded: true)) {}.inspect()
        XCTAssertEqual(try open.find(ViewType.Button.self).accessibilityValue().string(), "Expanded")
        XCTAssertNoThrow(try open.find(text: "2 sessions"))
        let texts = try open.findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertFalse(texts.contains { $0.contains("waiting") }, "\(texts)")
    }

    /// `· 2 sub-sessions` is drawn on a parent, not on an umbrella over its fold.
    func testAnUmbrellasRowDoesNotCountWhatItsFoldCounts() async throws {
        let parent = try await insertSession("Parent")
        var child = try await insertSession("Child")
        child.parentSessionID = parent.id
        let status = SessionAgentStatus(sessionID: parent.id, workbenchID: projectID, workbenchName: "acme", title: "Parent",
                                        state: .live(.subSessionsWorking, liveSubSessions: 2), at: nil)
        for (umbrellas, isDrawn) in [([child.id: parent.id], false), ([:], true)] as [([Int64: Int64], Bool)] {
            let row = try XCTUnwrap(SessionPanelSections.grouping(
                sessions: [parent, child], savedOrder: [parent.id, child.id], statuses: [parent.id: status], liveIDs: [parent.id],
                now: Date(), expanded: false, sticky: nil, umbrellas: umbrellas, goals: [parent.id: 70, child.id: 70]
            ).main.first)
            let view = TerminalSessionRow(row: row, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }))
            let texts = try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
            XCTAssertEqual(texts.contains("· 2 sub-sessions"), isDrawn, "\(texts)")
            XCTAssertTrue(texts.contains("Sub-sessions working"))
        }
    }

    /// The panel itself: the line under the umbrella, a click that opens the goal's fold, the rows in it.
    func testThePanelsFoldLineOpensTheGoal() async throws {
        let ids = try await sessions(3)
        let center = watchman([(70, [ids[2], ids[1]])])
        let vm = makeVM()
        vm.watchman = center
        await vm.reload()
        vm.drill(into: projectID)
        await page(vm)
        let project = try XCTUnwrap(vm.drilledWorkbench)
        let view = WorkbenchSessionsPanel(
            vm: vm, project: project, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }),
            switcherActions: WorkbenchSwitcherActions(openFolder: {}, showAll: {})
        )
        func rows() throws -> [Int64] {
            try view.inspect().findAll(SessionsPanelSessionRow.self).map { try $0.actualView().row.id }
        }
        XCTAssertEqual(try rows(), [ids[2], ids[0]])
        try view.inspect().find(SessionsPanelGoalFold.self).find(ViewType.Button.self).tap()
        XCTAssertTrue(vm.isGoalFoldExpanded(goalTarget: 70, projectID: projectID))
        XCTAssertEqual(try rows(), [ids[2], ids[1], ids[0]])
        withExtendedLifetime(center) {}
    }
}
