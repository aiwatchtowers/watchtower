import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The workbench row's `[Session | Board] … ⚡ ▥ ◫ ⋯` (spec
/// 2026-10-20-workbench-header §1, calls 2 and 7): the tabs, the Session
/// tab's lit rule, Analytics and split as icons, the ⚡ menu's New
/// Automation… and the ⋯ menu's actions.
@MainActor
final class WorkbenchHeaderControlsTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var center: TerminalCenter!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchHeaderControlsTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt controls \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        center = TerminalCenter { FakeTerminalSession(pid: 0) }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeVM(_ runner: FakeCLIRunner = FakeCLIRunner()) -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        return vm
    }

    private struct Seeded {
        let project: Workbench
        let first: TerminalSession
        let second: TerminalSession
    }

    /// A workbench on a real folder with two `claude` sessions, none started.
    private func seed() async throws -> Seeded {
        let dir = folder.path
        return try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: dir)
            let claude = { (title: String) in
                try TerminalSessionQueries.create(d, .init(projectID: p, kind: .claude, title: title, folderPath: dir,
                                                           agentSessionID: UUID().uuidString.lowercased()))
            }
            let first = try claude("one")
            let second = try claude("two")
            let project = try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
            return Seeded(project: project, first: first, second: second)
        }
    }

    /// `first` and `second` side by side.
    private static func split(_ first: WorkspacePane, _ second: WorkspacePane) -> WorkspaceLayout {
        var layout = WorkspaceLayout.default
        layout.show(first)
        layout.split(with: second)
        return layout
    }

    private func controls(
        _ vm: WorkbenchesViewModel,
        _ project: Workbench,
        automations: WorkbenchAutomationsMenu? = nil,
        onCleanUp: @escaping () -> Void = {},
        onDelete: @escaping () -> Void = {}
    ) -> WorkbenchHeaderControls {
        WorkbenchHeaderControls(vm: vm, project: project, automations: automations, onDelete: onDelete,
                                onCleanUpOldWorktrees: onCleanUp)
    }

    private static func title(_ toggle: InspectableView<ViewType.Toggle>) throws -> String {
        try toggle.labelView().label().title().text().string()
    }

    /// The tab capsule's toggle titled `title`, read off a fresh body (each
    /// body captures the layout it was drawn for).
    private func toggle(_ title: String, _ sut: WorkbenchHeaderControls) throws -> InspectableView<ViewType.Toggle> {
        try sut.inspect().find(ViewType.Toggle.self) { try Self.title($0) == title }
    }

    /// The icon button whose help is `help` (ViewInspector reads a Button's
    /// help, not its accessibility label, on this SDK).
    private func button(help: String, _ sut: WorkbenchHeaderControls) throws -> InspectableView<ViewType.Button> {
        try sut.inspect().find(ViewType.Button.self) { try $0.help().string() == help }
    }

    private static let analyticsHelp = "Agent time, cost and hints for this workbench"

    // MARK: - View tabs

    /// The tab capsule holds exactly Session | Board (spec 2026-10-20 §1;
    /// the project's Watchman tab is gone, #3058): Terminal, Workchat,
    /// Report and Changes moved to the session strip, Analytics is an icon.
    /// The ⋯ menu's archive choices are plain-titled toggles, not tabs.
    func testTheViewTabsReadSessionBoard() async throws {
        let s = try await seed()
        let sut = controls(makeVM(), s.project)

        let titles = try sut.inspect().findAll(ViewType.Toggle.self).compactMap { try? Self.title($0) }
        XCTAssertEqual(titles, ["Session", "Board"])
        XCTAssertThrowsError(try sut.inspect().find(WorkbenchSessionsMenu.self), "the sessions menu is the strip's")
    }

    /// Review belongs to the session (board #712 on the 2026-10-20 header):
    /// even with something to review the title row has no Review button —
    /// the session strip carries it.
    func testTheTitleRowHasNoReviewButton() async throws {
        let s = try await seed()
        let vm = makeVM()
        await vm.loadSessions(projectID: s.project.id)
        vm.gitStatus[s.project.id] = WorkbenchGitStatus(branch: "feature/x", dirty: true, changes: 2)
        vm.setLayout(Self.split(.session(s.first.id), .changes(s.first.id)), projectID: s.project.id)

        let titles = try controls(vm, s.project).inspect().findAll(ViewType.Toggle.self).compactMap { try? Self.title($0) }
        XCTAssertEqual(titles, ["Session", "Board"])
    }

    // MARK: - Branch crumb

    /// The place and branch crumbs are on screen once: in the title row
    /// while no session strip carries them (a Board page, a lone Changes
    /// pane, a session hidden under an expanded Board), on the owning
    /// session's strip otherwise — never in both.
    func testTheTitleRowCarriesTheCrumbsOnlyWithoutAnOwningSessionPane() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        let hasCrumbs = { () throws -> Bool in
            let sut = try self.controls(vm, s.project).inspect()
            let branch = (try? sut.find(WorkbenchBranchCrumb.self)) != nil
            XCTAssertEqual(branch, (try? sut.find(WorkbenchPlaceCrumb.self)) != nil, "the crumbs go together")
            return branch
        }
        let single = { (pane: WorkspacePane) -> WorkspaceLayout in
            var layout = WorkspaceLayout.default
            layout.show(pane)
            return layout
        }

        vm.setLayout(.default, projectID: p)
        XCTAssertTrue(try hasCrumbs(), "a Board-only page: the main folder's branch is in the title row")
        vm.setLayout(single(.changes(s.first.id)), projectID: p)
        XCTAssertTrue(try hasCrumbs(), "a lone Changes pane")
        var expanded = Self.split(.session(s.first.id), .board)
        expanded.toggleExpand(.board)
        vm.setLayout(expanded, projectID: p)
        XCTAssertTrue(try hasCrumbs(), "the session under an expanded Board draws no strip")

        vm.setLayout(single(.session(s.first.id)), projectID: p)
        XCTAssertFalse(try hasCrumbs(), "the session pane's strip carries them")
        vm.setLayout(Self.split(.board, .session(s.first.id)), projectID: p)
        XCTAssertFalse(try hasCrumbs())
    }

    /// Analytics is an icon button: in a split it shows the Analytics view
    /// beside the session, and a second click closes it again.
    func testAnalyticsIsAnIconToggle() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        let terminal = WorkspacePane.session(s.first.id)
        vm.setLayout(Self.split(terminal, .board), projectID: p)
        let panes = { vm.layout(projectID: p).visiblePanes }

        try button(help: Self.analyticsHelp, controls(vm, s.project)).tap()
        await untilObserved { panes() == [terminal, .analytics] }
        try button(help: Self.analyticsHelp, controls(vm, s.project)).tap()
        XCTAssertEqual(panes(), [terminal], "off closes the Analytics pane, the session stays")
    }

    /// Call 7: Session is lit while any pane shows a session view. In a
    /// split, off leaves the other pane alone; on a single pane the tabs
    /// pick — an unlit Session shows a session in its remembered mode, the
    /// lit one does nothing.
    func testSessionTabFollowsTheLitRule() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        let layout = { vm.layout(projectID: p) }

        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        XCTAssertTrue(try toggle("Session", controls(vm, s.project)).isOn())
        XCTAssertTrue(try toggle("Board", controls(vm, s.project)).isOn())
        try toggle("Session", controls(vm, s.project)).tap()
        XCTAssertEqual(layout().visiblePanes, [.board])
        XCTAssertFalse(layout().isSplit)

        XCTAssertFalse(try toggle("Session", controls(vm, s.project)).isOn())
        try toggle("Session", controls(vm, s.project)).tap()
        await untilObserved { !layout().shownSessionIDs.isEmpty }
        XCTAssertFalse(layout().isSplit, "a single pane is replaced")
        XCTAssertFalse(layout().isShowing(.board))

        let single = layout()
        XCTAssertTrue(try toggle("Session", controls(vm, s.project)).isOn())
        try toggle("Session", controls(vm, s.project)).tap()
        XCTAssertEqual(layout().visiblePanes, single.visiblePanes, "the lit tab never empties the page")

        // A session last shown in Workchat comes back in Workchat.
        var board = WorkspaceLayout.default
        board.workchatSessions = [s.first.id, s.second.id]
        vm.setLayout(board, projectID: p)
        try toggle("Session", controls(vm, s.project)).tap()
        await untilObserved { !layout().shownSessionIDs.isEmpty }
        XCTAssertEqual(layout().visiblePanes.count, 1)
        XCTAssertTrue(layout().visiblePanes[0].isWorkchat, "the remembered mode: \(layout().visiblePanes)")
    }

    /// Call 7 in a split of two non-session views: Session on shows the
    /// session beside the first pane, in its remembered mode — the
    /// terminal or the Workchat — and never replaces both panes.
    func testSessionTabInABoardFilesSplitKeepsTheFirstPane() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        let panes = { vm.layout(projectID: p).visiblePanes }
        let isTerminal = { (pane: WorkspacePane) in if case .session = pane { true } else { false } }

        vm.setLayout(Self.split(.board, .files), projectID: p)
        try toggle("Session", controls(vm, s.project)).tap()
        await untilObserved { panes().count == 2 && isTerminal(panes()[1]) }
        XCTAssertEqual(panes().first, .board, "terminal mode: \(panes())")

        var chat = Self.split(.board, .files)
        chat.workchatSessions = [s.first.id, s.second.id]
        vm.setLayout(chat, projectID: p)
        try toggle("Session", controls(vm, s.project)).tap()
        await untilObserved { panes().count == 2 && panes()[1].isWorkchat }
        XCTAssertEqual(panes().first, .board, "Workchat mode: \(panes())")
    }

    /// With no session, Session is not disabled: it runs today's Terminal
    /// path (`showView(.terminal)`), which opens the most recent session —
    /// here a new one, as there is none.
    func testSessionTabWithNoSessionDoesWhatTerminalDid() async throws {
        let dir = folder.appendingPathComponent("empty", isDirectory: true).path
        let empty = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, name: "empty", folder: dir)
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
        }
        let vm = makeVM()
        vm.selectedWorkbenchID = empty.id
        await vm.loadSessions(projectID: empty.id)
        XCTAssertNil(vm.sessionViewTarget(projectID: empty.id))
        let session = try toggle("Session", controls(vm, empty))
        XCTAssertFalse(try session.isDisabled())
        XCTAssertFalse(try session.isOn())

        try session.tap()
        await untilObserved { !vm.layout(projectID: empty.id).shownSessionIDs.isEmpty }
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: empty.id) }
        XCTAssertEqual(rows.count, 1, "Terminal's path with none: the most recent session, here a new one")
    }

    /// Board toggles its view: on puts it beside the session in a split, in
    /// place of another project-wide pane; off closes that pane.
    func testBoardTogglesItsView() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        let terminal = WorkspacePane.session(s.first.id)
        vm.setLayout(Self.split(terminal, .analytics), projectID: p)
        let panes = { vm.layout(projectID: p).visiblePanes }

        XCTAssertFalse(try toggle("Board", controls(vm, s.project)).isOn())
        try toggle("Board", controls(vm, s.project)).tap()
        await untilObserved { panes() == [terminal, .board] }
        try toggle("Board", controls(vm, s.project)).tap()
        XCTAssertEqual(panes(), [terminal])
    }

    // MARK: - A shell session (spec 2026-11-27-workbench-shell-session rule 6)

    /// A shell row of `project`.
    private func insertShell(_ project: Workbench, title: String = "zsh") async throws -> TerminalSession {
        let dir = folder.path
        let shell = try await pool.write { d in
            try TerminalSessionQueries.create(d, .init(projectID: project.id, kind: .shell, title: title, folderPath: dir))
        }
        return shell
    }

    /// A shell and an agent side by side: Session and Changes act on the agent.
    func testSessionViewTargetSkipsAShownShell() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        await vm.loadSessions(projectID: s.project.id)
        vm.setLayout(Self.split(.session(shell.id), .session(s.second.id)), projectID: s.project.id)
        XCTAssertEqual(vm.sessionViewTarget(projectID: s.project.id), s.second.id)
    }

    /// Only a shell on screen: the first agent of the panel's list.
    func testSessionViewTargetFallsBackToAnAgentPastAShell() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(shell.id), .board), projectID: p)
        let firstAgent = vm.orderedSessions(projectID: p).first { $0.kind.isAgent }?.id
        XCTAssertNotNil(firstAgent)
        XCTAssertEqual(vm.sessionViewTarget(projectID: p), firstAgent)
    }

    /// A workbench of shells only: no session to report on or review.
    func testSessionViewTargetIsNilWithOnlyShells() async throws {
        let dir = folder.appendingPathComponent("shells", isDirectory: true).path
        let project = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, name: "shells", folder: dir)
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
        }
        let one = try await insertShell(project, title: "one")
        _ = try await insertShell(project, title: "two")
        let vm = makeVM()
        await vm.loadSessions(projectID: project.id)
        var layout = WorkspaceLayout.default
        layout.show(.session(one.id))
        vm.setLayout(layout, projectID: project.id)
        XCTAssertNil(vm.sessionViewTarget(projectID: project.id))
    }

    /// A listed row of workbench `p`, of `kind`, never started.
    private static func row(_ id: Int64, _ kind: TerminalSession.Kind, projectID p: Int64) -> TerminalSession {
        TerminalSession(
            id: id, projectID: p, kind: kind, title: "row \(id)", titleSource: .auto, targetID: nil,
            folderPath: FileManager.default.temporaryDirectory.path, agentSessionID: nil,
            createdAt: "2026-11-08T10:00:00Z", lastActiveAt: "2026-11-08T10:00:00Z"
        )
    }

    /// Step 3 is the spec's "first agent in the panel" (rule 6): a kind
    /// this build does not know is no agent, even listed first.
    func testSessionViewTargetFallsBackPastAnUnsupportedRowToTheAgent() async throws {
        let vm = makeVM()
        let p: Int64 = 7
        vm.terminalSessions[p] = [Self.row(12, .unsupported("gemini"), projectID: p), Self.row(11, .claude, projectID: p)]
        vm.setLayout(.default, projectID: p)
        XCTAssertEqual(vm.orderedSessions(projectID: p).map(\.id), [12, 11], "the unsupported row is listed first")
        XCTAssertEqual(vm.sessionViewTarget(projectID: p), 11)

        vm.terminalSessions[p] = [Self.row(12, .unsupported("gemini"), projectID: p)]
        XCTAssertNil(vm.sessionViewTarget(projectID: p), "no agent: nothing to report on or review")
    }

    /// [shell | Board] with the Board expanded: the Session tab brings an
    /// agent's terminal back, never the shell's (spec rule 6: the header's
    /// Session button skips shell rows).
    func testTheSessionTabRevealsTheAgentNotAShellInASlot() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)
        var layout = Self.split(.session(shell.id), .board)
        layout.expanded = .board
        vm.setLayout(layout, projectID: p)
        let agent = try XCTUnwrap(vm.sessionViewTarget(projectID: p))
        XCTAssertNotEqual(agent, shell.id)
        XCTAssertFalse(vm.layout(projectID: p).pane(forSession: agent).isWorkchat, "the agent's terminal mode")

        await vm.showSessionTab(project: s.project)

        let visible = vm.layout(projectID: p).visiblePanes
        XCTAssertTrue(visible.contains(.session(agent)), "\(visible)")
        XCTAssertFalse(visible.contains(.session(shell.id)), "\(visible)")
    }

    /// With no agent on the bench the Session tab still shows the shell.
    func testTheSessionTabShowsTheShellWithNoAgent() async throws {
        let dir = folder.appendingPathComponent("shells", isDirectory: true).path
        let project = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, name: "shells", folder: dir)
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
        }
        let shell = try await insertShell(project)
        let vm = makeVM()
        vm.selectedWorkbenchID = project.id
        await vm.loadSessions(projectID: project.id)
        var layout = Self.split(.session(shell.id), .board)
        layout.expanded = .board
        vm.setLayout(layout, projectID: project.id)

        await vm.showSessionTab(project: project)

        XCTAssertTrue(vm.layout(projectID: project.id).visiblePanes.contains(.session(shell.id)))
    }

    /// No terminal in a slot and no agent active (after a restart): the
    /// Session tab opens the listed agent, never the shell `openMostRecentSession`
    /// would pick by its newer `last_active_at` (spec rule 6).
    private func assertTheSessionTabOpensTheAgentNotTheNewerShell(
        from layout: WorkspaceLayout, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        try await pool.write { d in
            try d.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2099-01-01T00:00:00Z' WHERE id = ?",
                          arguments: [shell.id])
        }
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)
        vm.setLayout(layout, projectID: p)
        XCTAssertEqual(vm.terminalSessions[p]?.first?.id, shell.id, "the shell is the most recent row", file: file, line: line)
        XCTAssertNil(vm.activeSessionID(projectID: p), file: file, line: line)
        let agent = try XCTUnwrap(vm.sessionViewTarget(projectID: p), file: file, line: line)
        XCTAssertNotEqual(agent, shell.id, file: file, line: line)

        await vm.showSessionTab(project: s.project)

        let visible = vm.layout(projectID: p).visiblePanes
        XCTAssertTrue(visible.contains(.session(agent)), "\(visible)", file: file, line: line)
        XCTAssertFalse(visible.contains(.session(shell.id)), "\(visible)", file: file, line: line)
        XCTAssertNil(center.process(for: shell.id), "the shell is not opened", file: file, line: line)
    }

    func testTheSessionTabOverTheBoardAloneOpensTheAgentNotTheNewerShell() async throws {
        var layout = WorkspaceLayout.default
        layout.show(.board)
        try await assertTheSessionTabOpensTheAgentNotTheNewerShell(from: layout)
    }

    func testTheSessionTabOverBoardAndFilesOpensTheAgentNotTheNewerShell() async throws {
        try await assertTheSessionTabOpensTheAgentNotTheNewerShell(from: Self.split(.board, .files))
    }

    /// ⌃` over a shell: no Workchat to switch to, the layout stays.
    func testToggleWorkchatOverAShellChangesNothing() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        var layout = WorkspaceLayout.default
        layout.show(.session(shell.id))
        vm.setLayout(layout, projectID: s.project.id)
        let before = vm.layout(projectID: s.project.id)

        XCTAssertNil(vm.workchatToggleSession(projectID: s.project.id))
        vm.toggleWorkchat(projectID: s.project.id)
        XCTAssertEqual(vm.layout(projectID: s.project.id), before)
    }

    /// ⌃` in a split with a shell follows the focused pane (spec rule 6:
    /// it does nothing while a shell pane is focused): [shell (focused) |
    /// agent] → nothing; [agent (focused) | shell] → the agent.
    func testToggleWorkchatBesideAShellFollowsTheFocusedPane() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)

        vm.setLayout(Self.split(.session(shell.id), .session(s.first.id)), projectID: p)
        center.focus(shell.id)
        XCTAssertNil(vm.workchatToggleSession(projectID: p), "a focused shell: no toggle, not the agent beside it")

        vm.setLayout(Self.split(.session(s.first.id), .session(shell.id)), projectID: p)
        center.focus(s.first.id)
        XCTAssertEqual(vm.workchatToggleSession(projectID: p), s.first.id, "a focused agent beside a shell toggles")
        let before = vm.layout(projectID: p)
        vm.toggleWorkchat(projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionChat(s.first.id), .session(shell.id)])
        XCTAssertNotEqual(vm.layout(projectID: p), before)
    }

    /// [agent's Workchat | shell]: a click into the shell, then into the
    /// Workchat — the Workchat has the keyboard, so ⌃` toggles the agent
    /// back to its terminal (spec rule 6: only a focused shell toggles
    /// nothing).
    func testToggleWorkchatFollowsTheWorkchatFocusedAfterAShell() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)
        vm.setLayout(Self.split(.sessionChat(s.first.id), .session(shell.id)), projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionChat(s.first.id), .session(shell.id)])

        center.focus(shell.id)
        XCTAssertNil(vm.workchatToggleSession(projectID: p), "the shell has the keyboard")
        vm.workchatFocused(sessionID: s.first.id)

        XCTAssertEqual(vm.workchatToggleSession(projectID: p), s.first.id)
        vm.toggleWorkchat(projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(s.first.id), .session(shell.id)])
    }

    /// The View menu's item is titled by the pane ⌃` swaps out: beside a
    /// shell that is the focused agent's, never the shell's.
    func testTheTogglePaneIsTheFocusedAgentsBesideAShell() async throws {
        let s = try await seed()
        let shell = try await insertShell(s.project)
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)

        vm.setLayout(Self.split(.sessionChat(s.first.id), .session(shell.id)), projectID: p)
        vm.workchatFocused(sessionID: s.first.id)
        XCTAssertEqual(vm.workchatTogglePane(projectID: p), .sessionChat(s.first.id), "reads Show Terminal")

        vm.setLayout(Self.split(.session(s.first.id), .session(shell.id)), projectID: p)
        center.focus(s.first.id)
        XCTAssertEqual(vm.workchatTogglePane(projectID: p), .session(s.first.id), "reads Show Workchat")

        center.focus(shell.id)
        XCTAssertNil(vm.workchatTogglePane(projectID: p), "a focused shell: the item is off")
    }

    /// Two agents side by side: the second pane, in the mode it shows.
    func testTheTogglePaneOverTwoAgentsIsTheSecond() async throws {
        let s = try await seed()
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)

        vm.setLayout(Self.split(.session(s.first.id), .sessionChat(s.second.id)), projectID: p)
        center.focus(s.first.id)
        XCTAssertEqual(vm.workchatTogglePane(projectID: p), .sessionChat(s.second.id))
        vm.setLayout(Self.split(.sessionChat(s.first.id), .session(s.second.id)), projectID: p)
        XCTAssertEqual(vm.workchatTogglePane(projectID: p), .session(s.second.id))
    }

    /// Two agents side by side keep #711's pick (the second pane), whatever
    /// the focus.
    func testToggleWorkchatOverTwoAgentsKeepsTheSecondPane() async throws {
        let s = try await seed()
        let vm = makeVM()
        let p = s.project.id
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)
        vm.setLayout(Self.split(.session(s.first.id), .session(s.second.id)), projectID: p)

        center.focus(s.first.id)
        XCTAssertEqual(vm.workchatToggleSession(projectID: p), s.second.id)
        center.focus(s.second.id)
        XCTAssertEqual(vm.workchatToggleSession(projectID: p), s.second.id)
    }

    // MARK: - Split

    /// The split button splits the pane, and then reads as its way back to
    /// one pane (#562 restyled it; its label and help still flip).
    func testTheSplitButtonSplitsAndThenOffersOnePane() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        vm.toggleSplit(projectID: p)
        XCTAssertFalse(vm.layout(projectID: p).isSplit)

        XCTAssertThrowsError(try button(help: "Show one pane", controls(vm, s.project)))
        try button(help: "Split: show two panes side by side", controls(vm, s.project)).tap()
        XCTAssertTrue(vm.layout(projectID: p).isSplit)

        XCTAssertNoThrow(try button(help: "Show one pane", controls(vm, s.project)))
        XCTAssertThrowsError(try button(help: "Split: show two panes side by side", controls(vm, s.project)))
    }

    // MARK: - ⋯ menu

    /// Show in Finder leads the menu (call 2: the folder crumb is gone);
    /// Repair install, Re-run Setup and Delete… keep their actions; Repair
    /// stays off while nothing needs repairing.
    func testTheMoreMenuItemsKeepTheirActions() async throws {
        let s = try await seed()
        let p = s.project.id
        let more = try controls(makeVM(), s.project).inspect()
            .find(ViewType.Menu.self) { try $0.help().string() == "Workbench actions" }
        let first = try more.find(ViewType.Button.self)
        XCTAssertEqual(try first.labelView().label().title().text().string(), "Show in Finder")
        XCTAssertEqual(try first.help().string(), "\(s.project.folderPath)\nShow in Finder")

        let healthy = makeVM(FakeCLIRunner(stdout: Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8)))
        await healthy.refreshInstallStatus(projectID: p)
        XCTAssertThrowsError(try controls(healthy, s.project).inspect().find(button: "Repair install").tap(),
                             "nothing to repair")

        let runner = FakeCLIRunner(stdout: Data(#"{"skill":"missing","hook":false,"mcp":true}"#.utf8))
        let installs = CallSignal()
        let resyncs = CallSignal()
        runner.onRun = { args in
            if args == ["integrate", "claude-code", "--workbench", String(p)] { installs.hit() }
            if args == ["workbench", "resync", String(p), "--json"] { resyncs.hit() }
        }
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: p)
        var deletes = 0
        let sut = controls(vm, s.project) { deletes += 1 }

        try sut.inspect().find(button: "Repair install").tap()
        await installs.until(1)
        await untilObserved { !vm.isInstalling(projectID: p) }
        try controls(vm, s.project).inspect().find(button: "Re-run Setup").tap()
        await resyncs.until(1)
        try sut.inspect().find(button: "Delete…").tap()
        XCTAssertEqual(deletes, 1)
    }

    /// The ⋯ menu's Project Setup… (#2731 §4.3, was Agent Settings…) opens
    /// the screen with no tab lit (the Watchman tab it sat under is gone,
    /// #3058) and no crumb beside the tabs; Edit Columns on the Kanban is
    /// gone — the columns are the screen's.
    func testProjectSetupOpensTheScreenWithNoTabLit() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: s.project.id)
        XCTAssertThrowsError(try controls(vm, s.project).inspect().find(button: "Edit Columns on the Kanban"))
        XCTAssertThrowsError(try controls(vm, s.project).inspect().find(button: "Agent Settings…"))

        try controls(vm, s.project).inspect().find(button: "Project Setup…").tap()
        XCTAssertEqual(vm.pageScreen(projectID: s.project.id), .projectSetup)
        let sut = controls(vm, s.project)
        XCTAssertFalse(try toggle("Session", sut).isOn())
        XCTAssertFalse(try toggle("Board", sut).isOn())
        XCTAssertThrowsError(try toggle("Project setup ✕", sut), "the screen's own strip closes it")

        try toggle("Board", sut).tap()
        XCTAssertNil(vm.pageScreen(projectID: s.project.id), "a tab closes the screen")
        XCTAssertTrue(vm.layout(projectID: s.project.id).isShowing(.board))
    }

    /// Project setup's home on the Mac is the ⋯ menu (#3058: the console's
    /// strip gear went with the tab): its Project Setup… opens the screen.
    func testMoreMenuHasProjectSetup() async throws {
        let s = try await seed()
        let vm = makeVM()
        let more = try controls(vm, s.project).inspect()
            .find(ViewType.Menu.self) { try $0.help().string() == "Workbench actions" }
        try more.find(button: "Project Setup…").tap()
        XCTAssertEqual(vm.pageScreen(projectID: s.project.id), .projectSetup)
    }

    /// The file tab (#2731 §4.1): there only while a file is open, titled
    /// with the active file; it shows Files, and its ✕ closes every open
    /// file and gives the pane's place back.
    func testTheFileTabShowsOnlyWhileAFileIsOpen() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        XCTAssertThrowsError(try button(help: "Close the open files", controls(vm, s.project)), "no file, no tab")

        let root = vm.activeCodeRoot(project: s.project)
        vm.codeFiles.open("docs/README.md", root: root, preview: false)
        let titles = try controls(vm, s.project).inspect().findAll(ViewType.Toggle.self).compactMap { try? Self.title($0) }
        XCTAssertEqual(titles, ["Session", "Board", "README.md"])
        try toggle("README.md", controls(vm, s.project)).tap()
        await untilObserved { vm.layout(projectID: p).isShowing(.files) }

        try button(help: "Close the open files", controls(vm, s.project)).tap()
        await untilObserved { !vm.layout(projectID: p).isShowing(.files) }
        XCTAssertTrue(vm.codeFiles.tabs(for: root).paths.isEmpty)
        XCTAssertThrowsError(try toggle("README.md", controls(vm, s.project)))
    }

    /// A file whose save is refused stays open: the ✕ shows Files with the
    /// Files pane's own refusal dialog (its reasons, Close and Discard).
    func testTheFileTabsCloseShowsARefusedSave() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        try "all:\n".write(to: folder.appendingPathComponent("Makefile"), atomically: true, encoding: .utf8)
        let root = vm.activeCodeRoot(project: s.project)
        vm.codeFiles.open("Makefile", root: root, preview: false)
        let buffer = vm.codeFiles.buffer(for: root, relPath: "Makefile")
        buffer.loadIfNeeded()
        try "all: agent\n".write(to: folder.appendingPathComponent("Makefile"), atomically: false, encoding: .utf8)
        buffer.edited("all: mine\n", base: 0)

        await vm.closeOpenFiles(project: s.project)

        let pending = try XCTUnwrap(vm.pendingFileCloseRefusals(project: s.project))
        XCTAssertEqual(pending.refusals.map(\.path), ["Makefile"])
        XCTAssertEqual(pending.refusals.first?.reason, CodeFileBuffer.Problem.conflict.message)
        XCTAssertEqual(pending.root, root)
        XCTAssertTrue(vm.layout(projectID: p).isShowing(.files))
        XCTAssertEqual(vm.codeFiles.tabs(for: root).paths, ["Makefile"])

        // The page moves to another root: the dialog waits (it never sits
        // over another root's files), and its Discard — the action the
        // header's button calls — closes only the refused root's tab.
        let otherDir = folder.appendingPathComponent("other", isDirectory: true)
        try FileManager.default.createDirectory(at: otherDir, withIntermediateDirectories: true)
        let otherPath = otherDir.path
        let other = try await pool.write { d -> Workbench in
            let id = try TestDatabase.insertWorkbench(d, folder: otherPath)
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
        }
        let otherRoot = CodeRoot(main: other)
        vm.selectedFilesRoot[p] = FilesRootSelection(root: otherRoot, sessionID: vm.pageSessionID(projectID: p))
        XCTAssertEqual(vm.activeCodeRoot(project: s.project), otherRoot)
        try "x\n".write(to: otherDir.appendingPathComponent("Makefile"), atomically: true, encoding: .utf8)
        vm.codeFiles.open("Makefile", root: otherRoot, preview: false)
        XCTAssertNil(vm.pendingFileCloseRefusals(project: s.project), "no dialog over the other root")
        vm.selectedFilesRoot[p] = nil
        XCTAssertEqual(vm.pendingFileCloseRefusals(project: s.project)?.root, root, "back on its root, it shows again")
        vm.selectedFilesRoot[p] = FilesRootSelection(root: otherRoot, sessionID: vm.pageSessionID(projectID: p))
        vm.discardFileCloseRefusals(pending, project: s.project)
        XCTAssertNil(vm.fileCloseRefusals[p])
        XCTAssertEqual(vm.codeFiles.tabs(for: root).paths, [], "the refused root's tab closed")
        XCTAssertEqual(vm.codeFiles.tabs(for: otherRoot).paths, ["Makefile"], "the other root's tab is untouched")
    }

    /// `path` open in `root` with an edit whose save is refused (the file
    /// changed on disk under it: a conflict).
    private func openConflicted(_ path: String, root: CodeRoot, in vm: WorkbenchesViewModel) throws {
        let url = root.folder.appendingPathComponent(path)
        try "a\n".write(to: url, atomically: true, encoding: .utf8)
        vm.codeFiles.open(path, root: root, preview: false)
        let buffer = vm.codeFiles.buffer(for: root, relPath: path)
        buffer.loadIfNeeded()
        try "b\n".write(to: url, atomically: false, encoding: .utf8)
        buffer.edited("mine\n", base: 0)
    }

    /// The header's refusal dialog as rendered now.
    private func refusalDialog(_ sut: WorkbenchHeaderControls) throws -> InspectableView<ViewType.ConfirmationDialog> {
        try sut.inspect().find(ViewType.HStack.self) { (try? $0.confirmationDialog()) != nil }.confirmationDialog()
    }

    /// The dialog's Close and Discard acts on the refusal it showed: a newer
    /// close that refused again before the owner confirmed is left alone
    /// (its own dialog takes the place), nothing it lists is discarded.
    func testDiscardActsOnTheRefusalTheDialogShowed() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        let root = vm.activeCodeRoot(project: s.project)
        try openConflicted("Makefile", root: root, in: vm)
        await vm.closeOpenFiles(project: s.project)
        let shown = try refusalDialog(controls(vm, s.project))
        let discard = try shown.actions().find(button: "Close and Discard Edits")

        try openConflicted("b.txt", root: root, in: vm)
        await vm.closeOpenFiles(project: s.project)
        try discard.tap()

        XCTAssertEqual(vm.codeFiles.tabs(for: root).paths, ["Makefile", "b.txt"], "nothing the newer refusal lists is discarded")
        XCTAssertEqual(vm.pendingFileCloseRefusals(project: s.project)?.refusals.map(\.path), ["Makefile", "b.txt"])
        XCTAssertEqual(try refusalDialog(controls(vm, s.project)).title().string(), "2 tabs have edits that could not be saved")
    }

    /// Refusals wait per root: a close refused in another root keeps the
    /// first root's refusal, which shows again on return.
    func testARefusalInAnotherRootKeepsTheFirstRootsRefusal() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)
        let root = vm.activeCodeRoot(project: s.project)
        try openConflicted("Makefile", root: root, in: vm)
        await vm.closeOpenFiles(project: s.project)

        let otherDir = folder.appendingPathComponent("other", isDirectory: true)
        try FileManager.default.createDirectory(at: otherDir, withIntermediateDirectories: true)
        let otherPath = otherDir.path
        let other = try await pool.write { d -> Workbench in
            let id = try TestDatabase.insertWorkbench(d, folder: otherPath)
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
        }
        let otherRoot = CodeRoot(main: other)
        vm.selectedFilesRoot[p] = FilesRootSelection(root: otherRoot, sessionID: vm.pageSessionID(projectID: p))
        try openConflicted("Makefile", root: otherRoot, in: vm)
        await vm.closeOpenFiles(project: s.project)
        XCTAssertEqual(vm.pendingFileCloseRefusals(project: s.project)?.root, otherRoot)

        vm.selectedFilesRoot[p] = nil
        XCTAssertEqual(vm.pendingFileCloseRefusals(project: s.project)?.root, root, "the first root's refusal is still there")
        XCTAssertEqual(vm.pendingFileCloseRefusals(project: s.project)?.refusals.map(\.path), ["Makefile"])

        // Its tab closed elsewhere (the Files pane's own dialog): the
        // refusal is no longer live, and the next close drops it.
        vm.codeFiles.discardAndClose(["Makefile"], root: root)
        XCTAssertNil(vm.pendingFileCloseRefusals(project: s.project))
        vm.selectedFilesRoot[p] = FilesRootSelection(root: otherRoot, sessionID: vm.pageSessionID(projectID: p))
        await vm.closeOpenFiles(project: s.project)
        XCTAssertEqual(vm.fileCloseRefusals[p].map { Array($0.keys) }, [otherRoot])
    }

    /// A refusal belongs to the tab it was refused for: the tab closed and
    /// the same path opened again (a new tab, a new buffer) does not bring
    /// the old dialog back, and its Discard never closes the new tab.
    func testARefusalDoesNotComeBackForTheSamePathOpenedAgain() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: s.project.id)
        let root = vm.activeCodeRoot(project: s.project)
        try openConflicted("Makefile", root: root, in: vm)
        await vm.closeOpenFiles(project: s.project)
        let stale = try XCTUnwrap(vm.pendingFileCloseRefusals(project: s.project))

        vm.codeFiles.discardAndClose(["Makefile"], root: root)
        vm.codeFiles.open("Makefile", root: root, preview: false)

        XCTAssertNil(vm.pendingFileCloseRefusals(project: s.project), "the reopened tab has no refusal")
        vm.discardFileCloseRefusals(stale, project: s.project)
        XCTAssertEqual(vm.codeFiles.tabs(for: root).paths, ["Makefile"], "the new tab stays open")
    }

    /// Expanding and collapsing a pane is not a replacement: Files still
    /// gives its place back to the pane it took.
    func testExpandingDoesNotForgetThePaneFilesReplaced() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        var layout = WorkspaceLayout.default
        layout.show(.analytics)
        vm.setLayout(layout, projectID: p)
        let root = vm.activeCodeRoot(project: s.project)
        vm.codeFiles.open("docs/README.md", root: root, preview: false)
        await vm.showView(.files, project: s.project)
        var split = vm.layout(projectID: p)
        split.split(with: .board)
        vm.setLayout(split, projectID: p)
        vm.toggleExpand(.board, projectID: p)
        vm.toggleExpand(.board, projectID: p)
        var single = vm.layout(projectID: p)
        single.unsplit()
        vm.setLayout(single, projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.files])

        await vm.closeOpenFiles(project: s.project)

        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.analytics])
    }

    /// Files gives its place back to the pane it replaced — Analytics
    /// here — when its last file closes.
    func testClosingTheLastFileReturnsToThePaneFilesReplaced() async throws {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        let p = s.project.id
        var layout = WorkspaceLayout.default
        layout.show(.analytics)
        vm.setLayout(layout, projectID: p)
        let root = vm.activeCodeRoot(project: s.project)
        vm.codeFiles.open("docs/README.md", root: root, preview: false)
        await vm.showView(.files, project: s.project)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.files])

        await vm.closeOpenFiles(project: s.project)

        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.analytics])
        XCTAssertNil(vm.fileCloseRefusals[p])
    }

    /// A long file name does not push the header's controls off: the tab
    /// shortens it in the middle and its help names the whole path.
    func testALongFileNameIsShortenedInTheTab() {
        XCTAssertEqual(WorkbenchHeaderControls.fileTabTitle("docs/README.md"), "README.md")
        let long = WorkbenchHeaderControls.fileTabTitle("Sources/WorkbenchesViewModel+PanelCursorRestoration.swift")
        XCTAssertEqual(long, "WorkbenchesV…ation.swift")
        XCTAssertLessThanOrEqual(long.count, WorkbenchHeaderControls.fileTabMaxLength)
    }

    /// #2732's session Watchman view is the Session tab's: a session
    /// Watchman has shows under Session (no project Watchman tab, #3058).
    func testTheSessionWatchmanViewStaysUnderSession() async throws {
        let s = try await seed()
        let vm = makeVM()
        let state = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: .init(met: 0, total: 1))
        let center = WatchmanCenter(runner: FakeCLIRunner(), armings: [s.first.id: state])
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.session(s.first.id))
        vm.setLayout(layout, projectID: s.project.id)
        XCTAssertEqual(vm.layout(projectID: s.project.id).visiblePanes, [.sessionWatchman(s.first.id)])

        let sut = controls(vm, s.project)
        XCTAssertTrue(try toggle("Session", sut).isOn())
        XCTAssertThrowsError(try toggle("Watchman", sut), "no project Watchman tab")
        withExtendedLifetime(center) {}
    }

    /// "Clean Up Old Worktrees…" opens the sweep (board #535); off without a
    /// cleanup center.
    func testCleanUpOldWorktreesOpensTheSweep() async throws {
        let s = try await seed()
        let vm = makeVM(FakeCLIRunner())
        XCTAssertTrue(try controls(vm, s.project).inspect().find(button: "Clean Up Old Worktrees…").isDisabled())

        vm.sessionCleanup = SessionCleanupCenter(runner: nil)
        var opened = 0
        let open = { opened += 1 }
        try controls(vm, s.project, onCleanUp: open).inspect().find(button: "Clean Up Old Worktrees…").tap()
        XCTAssertEqual(opened, 1)
    }

    /// "New Automation…" lives in the ⚡ menu (spec 2026-10-20 §1) and
    /// opens the New automation sheet for this workbench; no ⚡ menu (the
    /// Automations view model not up yet), no item — the ⋯ menu has none.
    func testNewAutomationOpensTheSheetForThisWorkbench() async throws {
        let s = try await seed()
        let vm = makeVM(FakeCLIRunner())
        XCTAssertThrowsError(try controls(vm, s.project).inspect().find(button: "New Automation…"))

        var opened = 0
        let automations = WorkbenchAutomationsMenu(
            project: s.project,
            vm: AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: FakeCLIRunner())) { _ in },
            openRun: { _, _ in },
            onNewAutomation: { opened += 1 }
        )
        let sut = controls(vm, s.project, automations: automations)
        let bolt = try sut.inspect().find(ViewType.Menu.self) { try $0.help().string() == "Automations of this workbench" }
        try bolt.find(button: "New Automation…").tap()
        XCTAssertEqual(opened, 1)
        let items = try sut.inspect().findAll(ViewType.Text.self) { try $0.string() == "New Automation…" }
        XCTAssertEqual(items.count, 1, "only the ⚡ menu has it")
    }

    /// "Archive Closed Targets Now" sets the stamp and a second press moves
    /// it forward; "Undo Archive Now" shows only while it is set and clears
    /// it (board #415).
    func testArchiveNowAndUndoArchiveNow() async throws {
        let s = try await seed()
        let p = s.project.id
        let vm = makeVM()
        await vm.reload()
        let stamp = { try await self.pool.read { try WorkbenchQueries.fetch($0, id: p)?.archivedThrough } }
        XCTAssertThrowsError(try controls(vm, s.project).inspect().find(button: "Undo Archive Now"), "nothing to undo")

        try controls(vm, s.project).inspect().find(button: "Archive Closed Targets Now").tap()
        await untilObserved { vm.summaries.first?.project.archivedThrough != nil }
        let stamped = try XCTUnwrap(vm.summaries.first?.project)
        let stored = try await stamp()
        XCTAssertNotNil(stored)

        // Pressing again moves the moment forward. The stamp has second
        // precision, so date the first one back before the second press.
        let earlier = "2000-01-01T00:00:00Z"
        try await pool.write { d in
            try d.execute(sql: "UPDATE projects SET archived_through = ? WHERE id = ?", arguments: [earlier, p])
        }
        await vm.reload()
        XCTAssertEqual(vm.summaries.first?.project.archivedThrough, earlier)
        try controls(vm, stamped).inspect().find(button: "Archive Closed Targets Now").tap()
        await untilObserved { (vm.summaries.first?.project.archivedThrough ?? earlier) > earlier }
        let restamped = try await stamp()
        let moved = try XCTUnwrap(restamped, "pressing again keeps a stamp")
        XCTAssertGreaterThan(moved, earlier, "pressing again moves the moment")

        try controls(vm, stamped).inspect().find(button: "Undo Archive Now").tap()
        await untilObserved { vm.summaries.first?.project.archivedThrough == nil }
        let cleared = try await stamp()
        XCTAssertNil(cleared)
    }
}
