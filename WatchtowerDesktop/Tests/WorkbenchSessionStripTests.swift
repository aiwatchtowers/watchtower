import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The session strip on top of every session pane (spec 2026-10-20 §2 and
/// calls 8–10): where it shows, its toggles, its sessions menu and its
/// Terminal | Workchat acting on its own slot, the crumbs on the strip that
/// owns the code root, and expand / close in a split only.
@MainActor
final class WorkbenchSessionStripTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var center: TerminalCenter!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchSessionStripTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt strip \(UUID().uuidString)", isDirectory: true)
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

    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        return vm
    }

    private struct Seeded {
        let project: Workbench
        let first: TerminalSession
        let second: TerminalSession
    }

    /// A workbench on a real folder with two `claude` sessions, "one" and
    /// "two", none started.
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

    private func loaded() async throws -> (WorkbenchesViewModel, Seeded) {
        let s = try await seed()
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        return (vm, s)
    }

    /// `first` and `second` side by side.
    private static func split(_ first: WorkspacePane, _ second: WorkspacePane) -> WorkspaceLayout {
        var layout = WorkspaceLayout.default
        layout.show(first)
        layout.split(with: second)
        return layout
    }

    /// A session pane is inspected hidden: its content (the terminal, the
    /// report…) reads the app's state, the strip above it does not.
    private func pane(
        _ vm: WorkbenchesViewModel,
        _ project: Workbench,
        _ pane: WorkspacePane,
        isSplit: Bool
    ) throws -> InspectableView<ViewType.ClassifiedView> {
        try WorkspacePaneView(vm: vm, project: project, pane: pane, isSplit: isSplit, isExpanded: false,
                              isHidden: WorkspaceLayout.sessionID(ofAny: pane) != nil)
            .inspect()
    }

    /// The strip of session pane `pane`, as the layout now draws it.
    private func strip(_ vm: WorkbenchesViewModel, _ project: Workbench, _ pane: WorkspacePane) -> WorkbenchSessionStrip {
        let layout = vm.layout(projectID: project.id)
        return WorkbenchSessionStrip(
            vm: vm, project: project, pane: pane, sessionID: WorkspaceLayout.sessionID(ofAny: pane) ?? -1,
            isSplit: layout.isSplit, isExpanded: layout.expanded == pane
        )
    }

    private static func title(_ toggle: InspectableView<ViewType.Toggle>) throws -> String {
        try toggle.labelView().label().title().text().string()
    }

    private func toggle(_ title: String, _ sut: WorkbenchSessionStrip) throws -> InspectableView<ViewType.Toggle> {
        try sut.inspect().find(ViewType.Toggle.self) { try Self.title($0) == title }
    }

    // MARK: - Where it shows

    /// Every pane of a session — terminal, Workchat, report, Branch review — has
    /// the strip, single and split; a Files pane (Board's and Analytics'
    /// twin here) has none single and keeps the old picker header in a split.
    func testStripShowsOnEverySessionPaneOnly() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        for sessionPane: WorkspacePane in [.session(id), .sessionChat(id), .sessionReport(id), .changes(id)] {
            for isSplit in [false, true] {
                XCTAssertNoThrow(try pane(vm, s.project, sessionPane, isSplit: isSplit).find(WorkbenchSessionStrip.self),
                                 "\(sessionPane) split=\(isSplit) has the strip")
            }
        }
        let picker = { (isSplit: Bool) in
            try self.pane(vm, s.project, .files, isSplit: isSplit)
                .find(ViewType.Menu.self) { try $0.help().string() == "Show something else in this pane" }
        }
        XCTAssertThrowsError(try pane(vm, s.project, .files, isSplit: false).find(WorkbenchSessionStrip.self))
        XCTAssertThrowsError(try picker(false), "a single Files pane has no header")
        XCTAssertThrowsError(try pane(vm, s.project, .files, isSplit: true).find(WorkbenchSessionStrip.self))
        XCTAssertNoThrow(try picker(true), "a split Files pane keeps its picker")
    }

    // MARK: - Toggles

    /// With something to review the strip reads Terminal | Workchat, Report,
    /// Review (board #712); the old Changes title is gone.
    func testStripTogglesReadTerminalWorkchatReportReview() async throws {
        let (vm, s) = try await loaded()
        vm.gitStatus[s.project.id] = Self.status(branch: "feature/x", dirty: false)
        let titles = try strip(vm, s.project, .session(s.first.id))
            .inspect()
            .findAll(ViewType.Toggle.self)
            .map(Self.title)
        XCTAssertEqual(titles, ["Workchat", "Report", "Review"])
    }

    private static func status(branch: String, dirty: Bool) -> WorkbenchGitStatus {
        WorkbenchGitStatus(branch: branch, dirty: dirty, changes: dirty ? 2 : 0)
    }

    /// The Review button (board #712, spec §5) shows only with something to
    /// review: an unread status or a clean `main` hide it; a dirty tree or a
    /// feature branch shows it; this session's open Branch review pane keeps
    /// it, lit — on that session's strips only, not on another session's
    /// (spec 2026-10-20 call 8).
    func testStripReviewShowsOnlyWithSomethingToReview() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let (one, two) = (s.first.id, s.second.id)
        XCTAssertThrowsError(try toggle("Review", strip(vm, s.project, .session(one))), "status not read yet: absent")

        vm.gitStatus[p] = Self.status(branch: "main", dirty: false)
        XCTAssertThrowsError(try toggle("Review", strip(vm, s.project, .session(one))), "clean main: absent")
        vm.gitStatus[p] = Self.status(branch: "main", dirty: true)
        XCTAssertFalse(try toggle("Review", strip(vm, s.project, .session(one))).isOn(), "dirty main: present, off")
        vm.gitStatus[p] = Self.status(branch: "feature/x", dirty: false)
        XCTAssertNoThrow(try toggle("Review", strip(vm, s.project, .session(one))), "feature branch: present")
        XCTAssertThrowsError(try toggle("Changes", strip(vm, s.project, .session(one))), "the old Changes button is gone")

        vm.gitStatus[p] = Self.status(branch: "main", dirty: false)
        vm.setLayout(Self.split(.session(two), .changes(two)), projectID: p)
        XCTAssertTrue(try toggle("Review", strip(vm, s.project, .session(two))).isOn(), "pane on screen: present and on")
        XCTAssertTrue(try toggle("Review", strip(vm, s.project, .changes(two))).isOn(), "on the review pane's own strip too")
        vm.setLayout(Self.split(.session(one), .changes(two)), projectID: p)
        XCTAssertThrowsError(try toggle("Review", strip(vm, s.project, .session(one))),
                             "another session's open review does not show this strip's button")
    }

    /// The strip's Review drives its session's Branch review pane: on puts
    /// it beside the session's terminal, off closes it.
    func testStripReviewShowsAndHidesTheBranchReviewPane() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let terminal = WorkspacePane.session(s.first.id)
        vm.gitStatus[p] = Self.status(branch: "feature/x", dirty: false)
        vm.setLayout(Self.split(terminal, .board), projectID: p)
        try toggle("Review", strip(vm, s.project, terminal)).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [terminal, .changes(s.first.id)] }
        XCTAssertEqual(try toggle("Review", strip(vm, s.project, terminal)).help().string(), "Review this session's branch")
        try toggle("Review", strip(vm, s.project, terminal)).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [terminal])
    }

    /// One button per strip, naming the mode it switches to; it is never lit.
    func testStripModeButtonNamesTheOtherMode() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        vm.setLayout(Self.split(.session(id), .sessionChat(id)), projectID: s.project.id)
        XCTAssertNoThrow(try toggle("Workchat", strip(vm, s.project, .session(id))))
        XCTAssertThrowsError(try toggle("Terminal", strip(vm, s.project, .session(id))))
        XCTAssertNoThrow(try toggle("Terminal", strip(vm, s.project, .sessionChat(id))))
        XCTAssertFalse(try toggle("Workchat", strip(vm, s.project, .session(id))).isOn())
    }

    func testModeButtonOnTerminalNamesWorkchat() {
        let r = WorkbenchSessionStrip.modeButton(pane: .session(7), sessionID: 7, layout: .default)
        XCTAssertEqual(r.label, "Workchat")
        XCTAssertEqual(r.target, .sessionChat(7))
    }

    func testModeButtonOnWorkchatNamesTerminal() {
        let r = WorkbenchSessionStrip.modeButton(pane: .sessionChat(7), sessionID: 7, layout: .default)
        XCTAssertEqual(r.label, "Terminal")
        XCTAssertEqual(r.target, .session(7))
    }

    func testModeButtonOverReportUsesRememberedMode() {
        var layout = WorkspaceLayout.default
        XCTAssertEqual(WorkbenchSessionStrip.modeButton(pane: .sessionReport(7), sessionID: 7, layout: layout).label, "Terminal")
        layout.workchatSessions = [7]
        let r = WorkbenchSessionStrip.modeButton(pane: .sessionReport(7), sessionID: 7, layout: layout)
        XCTAssertEqual(r.label, "Workchat")
        XCTAssertEqual(r.target, .sessionChat(7))
    }

    /// Report keeps today's action: on puts the report beside its
    /// session's terminal, off closes it.
    func testStripReportTogglesTheReportBesideItsSession() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let terminal = WorkspacePane.session(s.first.id)
        vm.setLayout(Self.split(terminal, .board), projectID: p)
        try toggle("Report", strip(vm, s.project, terminal)).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [terminal, .sessionReport(s.first.id)] }
        XCTAssertTrue(try toggle("Report", strip(vm, s.project, terminal)).isOn())
        try toggle("Report", strip(vm, s.project, terminal)).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [terminal])
    }

    /// Report and Review follow the strip's own session: two sessions side
    /// by side, the second strip's Report puts the second session's report
    /// beside the second session's own terminal — the pane the strip sits
    /// on stays, the other one gives way — and lights on that strip only;
    /// the same from the second session's Workchat; Review is never
    /// disabled.
    func testStripReportAndReviewFollowTheStripsSession() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let (one, two) = (s.first.id, s.second.id)
        vm.gitStatus[p] = Self.status(branch: "feature/x", dirty: false)
        vm.setLayout(Self.split(.session(one), .session(two)), projectID: p)
        XCTAssertFalse(try toggle("Review", strip(vm, s.project, .session(two))).isDisabled())

        try toggle("Report", strip(vm, s.project, .session(two))).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionReport(two), .session(two)])
        XCTAssertTrue(try toggle("Report", strip(vm, s.project, .session(two))).isOn())
        XCTAssertFalse(try toggle("Report", strip(vm, s.project, .sessionReport(two))).isDisabled())

        vm.setLayout(Self.split(.session(one), .session(two)), projectID: p)
        try toggle("Review", strip(vm, s.project, .session(two))).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.changes(two), .session(two)])
        XCTAssertTrue(try toggle("Review", strip(vm, s.project, .changes(two))).isOn())
        vm.setLayout(Self.split(.session(one), .changes(two)), projectID: p)
        XCTAssertFalse(try toggle("Review", strip(vm, s.project, .session(one))).isOn(),
                       "another session's Branch review does not light this strip")

        vm.setLayout(Self.split(.session(one), .sessionChat(two)), projectID: p)
        try toggle("Report", strip(vm, s.project, .sessionChat(two))).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionReport(two), .sessionChat(two)],
                       "beside the session's Workchat, which stays")

        vm.setLayout(Self.split(.session(one), .board), projectID: p)
        try toggle("Report", strip(vm, s.project, .session(one))).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(one), .sessionReport(one)],
                       "the first pane's session keeps its place too")
    }

    // MARK: - Its own slot

    /// On a report or Changes pane, the mode button puts this strip's
    /// session in this pane only, in its remembered mode; the other pane stays.
    func testStripModeOnAReportPaneReplacesThisPaneOnly() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let one = s.first.id
        vm.setLayout(Self.split(.sessionReport(one), .board), projectID: p)
        try toggle("Terminal", strip(vm, s.project, .sessionReport(one))).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.session(one), .board] }

        var remembered = Self.split(.changes(one), .board)
        remembered.workchatSessions = [one]
        vm.setLayout(remembered, projectID: p)
        try toggle("Workchat", strip(vm, s.project, .changes(one))).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.sessionChat(one), .board] }
        XCTAssertEqual(vm.layout(projectID: p).pane(forSession: one), .sessionChat(one), "the mode is recorded")
    }

    /// A mode already on screen in the other pane is disabled on this
    /// strip, not a click that does nothing or only flips the recorded mode.
    func testStripModeShownInTheOtherPaneIsDisabled() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let one = s.first.id
        vm.setLayout(Self.split(.session(one), .sessionChat(one)), projectID: p)
        XCTAssertTrue(try toggle("Workchat", strip(vm, s.project, .session(one))).isDisabled())
        XCTAssertTrue(try toggle("Terminal", strip(vm, s.project, .sessionChat(one))).isDisabled())

        vm.setLayout(Self.split(.session(one), .board), projectID: p)
        XCTAssertFalse(try toggle("Workchat", strip(vm, s.project, .session(one))).isDisabled())

        vm.setLayout(Self.split(.session(one), .sessionReport(one)), projectID: p)
        XCTAssertTrue(try toggle("Terminal", strip(vm, s.project, .sessionReport(one))).isDisabled())
    }

    /// The sessions menu ticks off the pane's own session on a report or
    /// Changes pane too; the other sessions stay enabled.
    func testStripSessionsMenuDisablesThePanesOwnSession() async throws {
        let (vm, s) = try await loaded()
        vm.setLayout(Self.split(.sessionReport(s.first.id), .board), projectID: s.project.id)
        for pane: WorkspacePane in [.sessionReport(s.first.id), .changes(s.first.id), .sessionChat(s.first.id)] {
            let menu = try strip(vm, s.project, pane).inspect().find(WorkbenchSessionsMenu.self)
            XCTAssertTrue(try menu.find(button: "one").isDisabled(), "\(pane)")
            XCTAssertFalse(try menu.find(button: "two").isDisabled(), "\(pane)")
        }
    }

    /// In a split, the strip's sessions menu replaces its own slot only.
    func testStripSessionsMenuActsOnItsOwnSlot() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .board), projectID: p)

        let sessions = try strip(vm, s.project, .session(s.first.id)).inspect().find(WorkbenchSessionsMenu.self)
        XCTAssertNoThrow(try sessions.find(text: "one"), "the menu's label names the pane's session")
        try sessions.find(button: "two").tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.session(s.second.id), .board] }
    }

    /// A split of a terminal and its report stays paired when the session
    /// changes, from the terminal strip's sessions menu and from a panel click.
    func testASplitKeepsTheTerminalAndItsReportPairedWhenTheSessionChanges() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .sessionReport(s.first.id)), projectID: p)

        let sessions = try strip(vm, s.project, .session(s.first.id)).inspect().find(WorkbenchSessionsMenu.self)
        try sessions.find(button: "two").tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.session(s.second.id), .sessionReport(s.second.id)] }

        await vm.showSession(id: s.first.id)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(s.first.id), .sessionReport(s.first.id)])
    }

    /// Terminal | Workchat swaps this pane only: in place on a single pane,
    /// and in a split the other pane stays.
    func testStripTerminalWorkchatSwapsThisPaneOnly() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let one = s.first.id
        vm.setLayout({ var l = WorkspaceLayout.default; l.show(.session(one)); return l }(), projectID: p)

        try toggle("Workchat", strip(vm, s.project, .session(one))).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.sessionChat(one)] }
        try toggle("Terminal", strip(vm, s.project, .sessionChat(one))).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.session(one)] }

        vm.setLayout(Self.split(.session(one), .board), projectID: p)
        try toggle("Workchat", strip(vm, s.project, .session(one))).tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes == [.sessionChat(one), .board] }
        XCTAssertEqual(vm.layout(projectID: p).pane(forSession: one), .sessionChat(one), "the mode is recorded")
    }

    // MARK: - Crumbs

    /// Whether the pane's folder chip opens the branch popover (spec
    /// 2026-12-09 workbench-header-compact §2): every strip has the chip and
    /// none has the old crumbs.
    private func hasCrumbs(_ vm: WorkbenchesViewModel, _ project: Workbench, _ pane: WorkspacePane) throws -> Bool {
        let sut = try strip(vm, project, pane).inspect()
        XCTAssertThrowsError(try sut.find(WorkbenchBranchCrumb.self), "the branch crumb left the strip")
        XCTAssertThrowsError(try sut.find(WorkbenchPlaceCrumb.self), "the worktree crumb left the strip")
        return try sut.find(WorkbenchFolderChip.self).actualView().ownsCodeRoot
    }

    /// Two sessions side by side: the crumbs sit on the strip of the
    /// focused session only — the one whose place sets the page's root.
    func testCrumbsOnlyOnTheStripThatOwnsTheCodeRoot() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .session(s.second.id)), projectID: p)
        XCTAssertEqual(vm.crumbsPane(projectID: p), .session(s.first.id), "with no focus the first held session owns it")
        XCTAssertTrue(try hasCrumbs(vm, s.project, .session(s.first.id)))
        XCTAssertFalse(try hasCrumbs(vm, s.project, .session(s.second.id)))
    }

    /// One session in both panes — its terminal or Workchat beside its
    /// report or Changes: the crumbs show once, on the terminal's or the
    /// Workchat's strip, whichever side it is on; a report beside its own
    /// Changes carries them on the first pane.
    func testCrumbsShowOnceInASameSessionSplit() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let one = s.first.id
        let cases: [(WorkspacePane, WorkspacePane, WorkspacePane)] = [
            (.session(one), .sessionReport(one), .session(one)),
            (.sessionReport(one), .session(one), .session(one)),
            (.session(one), .changes(one), .session(one)),
            (.changes(one), .sessionChat(one), .sessionChat(one)),
            (.sessionChat(one), .sessionReport(one), .sessionChat(one)),
            (.sessionReport(one), .changes(one), .sessionReport(one))
        ]
        for (first, second, owner) in cases {
            vm.setLayout(Self.split(first, second), projectID: p)
            XCTAssertEqual(vm.crumbsPane(projectID: p), owner, "\(first) | \(second)")
            XCTAssertEqual(try hasCrumbs(vm, s.project, first), first == owner, "\(first) | \(second)")
            XCTAssertEqual(try hasCrumbs(vm, s.project, second), second == owner, "\(first) | \(second)")
        }
    }

    /// The popover header names a worktree only over the checkout its menu
    /// acts on: a FILES root elsewhere, or a lookup that fell back to the
    /// main checkout, gets no worktree block; a removed worktree still says so.
    func testFolderPopoverHeaderNamesOnlyTheMenusWorktree() {
        let main = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/acme"))
        let worktree = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/acme-wt"))
        let label = SessionPlacePresentation.placeLabel(.main, mainStatus: nil)
        let place = (label: label, folder: Optional(URL(fileURLWithPath: "/tmp/acme-wt")))
        XCTAssertEqual(WorkbenchFolderChip.headerPlace(place, root: worktree, sessionRoot: worktree)?.label, label)
        XCTAssertNil(WorkbenchFolderChip.headerPlace(place, root: main, sessionRoot: main), "fell back to main")
        XCTAssertNil(WorkbenchFolderChip.headerPlace(place, root: main, sessionRoot: worktree), "FILES root elsewhere")
        let removed = (label: label, folder: URL?.none)
        XCTAssertEqual(WorkbenchFolderChip.headerPlace(removed, root: main, sessionRoot: main)?.label, label)
    }

    /// Show in Workchat is disabled while the session's Workchat is a pane:
    /// a click would only swap the split's panes.
    func testShowInWorkchatIsOffWhileItsWorkchatIsOnScreen() {
        XCTAssertTrue(SessionStatusPopover.workchatOnScreen(sessionID: 7, layout: Self.split(.session(7), .sessionChat(7))))
        XCTAssertFalse(SessionStatusPopover.workchatOnScreen(sessionID: 7, layout: Self.split(.session(7), .board)))
        XCTAssertFalse(SessionStatusPopover.workchatOnScreen(sessionID: 7, layout: Self.split(.session(7), .sessionChat(8))))
    }

    /// With a repository status read, only the root owner's chip is a
    /// button (it opens the branch popover); the other strip's chip is the
    /// folder's name alone. Without git the owner's chip is a label too, its
    /// tooltip saying why (spec §2 failure rows "Two panes", "No git").
    func testOnlyTheOwnersFolderChipOpensTheBranchPopover() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.session(s.first.id), .session(s.second.id)), projectID: p)
        let root = vm.activeCodeRoot(project: s.project)
        vm.gitStatus[root] = WorkbenchGitStatus(branch: "main")
        let owner = try strip(vm, s.project, .session(s.first.id)).inspect().find(WorkbenchFolderChip.self)
        let other = try strip(vm, s.project, .session(s.second.id)).inspect().find(WorkbenchFolderChip.self)
        XCTAssertNoThrow(try owner.find(ViewType.Button.self), "the owner's chip opens the popover")
        XCTAssertThrowsError(try other.find(ViewType.Button.self), "the other strip's chip opens nothing")

        vm.gitStatus[root] = WorkbenchGitStatus(gitAvailable: false, git: false, note: "git is not available")
        vm.gitStatusErrors[root] = "boom"
        let noGit = try strip(vm, s.project, .session(s.first.id)).inspect().find(WorkbenchFolderChip.self)
        XCTAssertThrowsError(try noGit.find(ViewType.Button.self), "no git: a label")
        XCTAssertTrue(WorkbenchFolderChip.noButtonHelp(trail: "t", error: "boom", note: nil)
            .contains("Git status unavailable — boom"))
    }

    /// The focused session owns the root even when it is the second pane:
    /// the crumbs move to its strip.
    func testCrumbsFollowTheFocusedSession() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        await vm.showSession(id: s.first.id)
        await vm.showSession(id: s.second.id)
        vm.setLayout(Self.split(.session(s.first.id), .session(s.second.id)), projectID: p)
        center.focus(s.second.id)
        XCTAssertEqual(vm.activeSessionID(projectID: p), s.second.id)

        XCTAssertEqual(vm.crumbsPane(projectID: p), .session(s.second.id))
        XCTAssertTrue(try hasCrumbs(vm, s.project, .session(s.second.id)))
        XCTAssertFalse(try hasCrumbs(vm, s.project, .session(s.first.id)))
    }

    // MARK: - Session state

    /// The sessions menu's label carries the session's live dot; its state
    /// is the strip's status chip, not words inside the menu (spec
    /// 2026-12-09 workbench-header-compact §3).
    func testSessionsMenuLabelCarriesTheLiveDot() async throws {
        let (vm, s) = try await loaded()
        let sut = try strip(vm, s.project, .session(s.first.id)).inspect()
        let sessions = try sut.find(WorkbenchSessionsMenu.self)
        let dot = try sessions.find(SessionLiveDot.self).actualView()
        XCTAssertEqual(dot.state, vm.sessionState(s.first))
        XCTAssertThrowsError(try sessions.find(SessionStateLabel.self), "the state left the menu's label")
        XCTAssertEqual(try sut.find(SessionStatusChip.self).actualView().session.id, s.first.id)
    }

    /// The status popover lists this session's open asks and its own
    /// sub-sessions, never another session's, never one being deleted.
    func testStatusPopoverListsOwnAsksAndChildren() async throws {
        let s = try await seed()
        let (parent, other) = (s.first.id, s.second.id)
        let (askID, kids) = try await pool.write { d -> (Int64, [Int64]) in
            let mine = try TestDatabase.insertOwnerAsk(d, projectID: s.project.id, sessionID: parent, title: "Mine")
            try TestDatabase.insertOwnerAsk(d, projectID: s.project.id, sessionID: other, title: "Theirs")
            let kids = try ["kid", "gone"].map { title in
                try TerminalSessionQueries.create(d, .init(projectID: s.project.id, kind: .claude, title: title,
                                                           folderPath: s.project.folderPath,
                                                           agentSessionID: UUID().uuidString.lowercased())).id
            }
            for kid in kids {
                try d.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, kid])
            }
            return (mine, kids)
        }
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        await vm.asks.load(projectID: s.project.id)
        vm.pendingDeletes.enqueueSessionDelete(.init(sessionID: kids[1], workbenchID: s.project.id, title: "gone"), now: Date())

        let content = vm.statusPopoverContent(session: try XCTUnwrap(vm.session(parent, projectID: s.project.id)),
                                              projectID: s.project.id)
        XCTAssertEqual(content.asks.map(\.id), [askID])
        XCTAssertEqual(content.children.map(\.id), [kids[0]])
        XCTAssertFalse(content.isEmpty)
    }

    /// An open popover follows live data (spec §3 "Stale rows"): an ask
    /// answered elsewhere and a child deleted while it is open leave its
    /// rows at the next read, and a Go to that raced the delete reports the
    /// session gone instead of opening anything.
    func testStatusPopoverDropsRowsThatWentAwayMeanwhile() async throws {
        let s = try await seed()
        let parent = s.first.id
        let (askID, kid) = try await pool.write { d -> (Int64, Int64) in
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: s.project.id, sessionID: parent, title: "Mine")
            let kid = try TerminalSessionQueries.create(d, .init(projectID: s.project.id, kind: .claude, title: "kid",
                                                                 folderPath: s.project.folderPath,
                                                                 agentSessionID: UUID().uuidString.lowercased())).id
            try d.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, kid])
            return (ask, kid)
        }
        let vm = makeVM()
        vm.selectedWorkbenchID = s.project.id
        await vm.loadSessions(projectID: s.project.id)
        await vm.asks.load(projectID: s.project.id)
        let session = try XCTUnwrap(vm.session(parent, projectID: s.project.id))
        let before = vm.statusPopoverContent(session: session, projectID: s.project.id)
        XCTAssertEqual(before.asks.map(\.id), [askID])
        XCTAssertEqual(before.children.map(\.id), [kid])

        try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?",
                          arguments: [askID])
            try d.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [kid])
        }
        // The click that raced the delete: the row was still on screen.
        await vm.goToChildSession(id: kid, projectID: s.project.id)
        XCTAssertEqual(vm.sessionActionErrors[s.project.id], "That session no longer exists.")

        await vm.asks.load(projectID: s.project.id)
        let after = vm.statusPopoverContent(session: try XCTUnwrap(vm.session(parent, projectID: s.project.id)),
                                            projectID: s.project.id)
        XCTAssertTrue(after.asks.isEmpty)
        XCTAssertTrue(after.children.isEmpty)
    }

    /// A Go to whose re-read fails opens nothing; the read's error is on the
    /// sessions' error line (spec §3 "Stale rows").
    func testGoToChildWhoseListReadFailsOpensNothing() async throws {
        struct ReadFailed: Error {}
        let (vm, s) = try await loaded()
        var layout = WorkspaceLayout.default
        layout.show(.session(s.first.id))
        vm.setLayout(layout, projectID: s.project.id)
        vm.readWorkbenchSessions = { _ in throw ReadFailed() }
        await vm.goToChildSession(id: s.second.id, projectID: s.project.id)
        XCTAssertFalse(vm.layout(projectID: s.project.id).showsSession(s.second.id))
        XCTAssertNotNil(vm.sessionErrors[s.project.id])
    }

    /// Every strip of a split names its folder; only the owner's opens.
    func testEveryStripOfASplitNamesItsFolder() async throws {
        let (vm, s) = try await loaded()
        vm.setLayout(Self.split(.session(s.first.id), .session(s.second.id)), projectID: s.project.id)
        for pane in [WorkspacePane.session(s.first.id), .session(s.second.id)] {
            let chip = try strip(vm, s.project, pane).inspect().find(WorkbenchFolderChip.self).actualView()
            XCTAssertEqual(chip.sessionID, WorkspaceLayout.sessionID(ofAny: pane))
            XCTAssertEqual(vm.stripFolderName(sessionID: chip.sessionID, project: s.project),
                           URL(fileURLWithPath: s.project.folderPath).lastPathComponent)
        }
    }

    // MARK: - Expand and close

    func testExpandAndCloseOnlyInASplit() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let terminal = WorkspacePane.session(s.first.id)
        // By help: ViewInspector reads no accessibility label on this SDK.
        let close = { (sut: WorkbenchSessionStrip) in
            try sut.inspect().find(ViewType.Button.self) { try $0.help().string() == "Close this pane" }
        }
        let expand = { (sut: WorkbenchSessionStrip) in
            try sut.inspect().find(ViewType.Button.self) { try $0.help().string() == "Expand this pane" }
        }
        vm.setLayout({ var l = WorkspaceLayout.default; l.show(terminal); return l }(), projectID: p)
        XCTAssertThrowsError(try close(strip(vm, s.project, terminal)))
        XCTAssertThrowsError(try expand(strip(vm, s.project, terminal)))

        vm.setLayout(Self.split(terminal, .board), projectID: p)
        XCTAssertNoThrow(try expand(strip(vm, s.project, terminal)))
        try close(strip(vm, s.project, terminal)).tap()
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.board])
    }

    // MARK: - A workbench shell (spec 2026-11-27-workbench-shell-session rule 6)

    /// A `shell` row of `project`, as New Terminal inserts it.
    private func addShell(to project: Workbench, vm: WorkbenchesViewModel) async throws -> TerminalSession {
        let dir = folder.path
        let shell = try await pool.write { d in
            try TerminalSessionQueries.create(d, .init(projectID: project.id, kind: .shell, title: "zsh — acme",
                                                       folderPath: dir, agentSessionID: nil))
        }
        await vm.loadSessions(projectID: project.id)
        return shell
    }

    /// A shell's strip (spec rule 6, Tests): no Terminal/Workchat mode
    /// button, no Report, no Review even with something to review — but its
    /// name, its live dot and the crumbs stay.
    func testAShellsStripHasNoModeButtonReportOrReview() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let shell = try await addShell(to: s.project, vm: vm)
        vm.gitStatus[p] = Self.status(branch: "feature/x", dirty: true)
        vm.setLayout({ var l = WorkspaceLayout.default; l.show(.session(shell.id)); return l }(), projectID: p)

        let sut = try strip(vm, s.project, .session(shell.id)).inspect()
        XCTAssertEqual(try sut.findAll(ViewType.Toggle.self).map(Self.title), [],
                       "no Terminal/Workchat mode button, Report or Review")
        let sessions = try sut.find(WorkbenchSessionsMenu.self)
        XCTAssertNoThrow(try sessions.find(text: "zsh — acme"), "the session's name")
        XCTAssertNoThrow(try sessions.find(SessionLiveDot.self), "its live dot")
        XCTAssertTrue(try hasCrumbs(vm, s.project, .session(shell.id)), "its crumbs")
    }

    private func filesPicker(_ vm: WorkbenchesViewModel, _ project: Workbench) throws -> InspectableView<ViewType.Menu> {
        try pane(vm, project, .files, isSplit: true)
            .find(ViewType.Menu.self) { try $0.help().string() == "Show something else in this pane" }
    }

    /// [shell | Files] (Board's twin here): the Files picker's Branch review and Workchat are the
    /// first agent's, never the shell's (a shell has neither).
    func testPanePickerBesideAShellOffersTheAgentsWorkchat() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let shell = try await addShell(to: s.project, vm: vm)
        vm.setLayout(Self.split(.session(shell.id), .files), projectID: p)
        let agent = try XCTUnwrap(vm.orderedSessions(projectID: p).first { $0.kind.isAgent }).id

        try filesPicker(vm, s.project).find(button: "Workchat").tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes != [.session(shell.id), .files] }
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(shell.id), .sessionChat(agent)])
    }

    /// [shell | Files] with no agent on the bench: neither entry shows.
    func testPanePickerBesideAShellWithNoAgentHidesBranchReviewAndWorkchat() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        try await pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions") }
        let shell = try await addShell(to: s.project, vm: vm)
        vm.setLayout(Self.split(.session(shell.id), .files), projectID: p)

        let picker = try filesPicker(vm, s.project)
        XCTAssertThrowsError(try picker.find(button: "Workchat"))
        XCTAssertThrowsError(try picker.find(button: "Branch review"))
        XCTAssertNoThrow(try picker.find(button: "Board"), "the picker itself is there")
    }

    /// The picker offers Files only while a file is open (#2731): never an
    /// empty Files pane.
    func testPanePickerOffersFilesOnlyWithAnOpenFile() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.board, .analytics), projectID: p)
        let appState = AppState(workbenchDefaults: AppState.isolatedDefaults)
        let picker = {
            try WorkspacePaneView(vm: vm, project: s.project, pane: .board, isSplit: true, isExpanded: false, isHidden: false)
                .environment(appState)
                .inspect()
                .find(ViewType.Menu.self) { try $0.help().string() == "Show something else in this pane" }
        }
        XCTAssertThrowsError(try picker().find(button: "Files"))

        vm.codeFiles.open("README.md", root: vm.activeCodeRoot(project: s.project), preview: false)
        XCTAssertNoThrow(try picker().find(button: "Files"))
    }

    // MARK: - Watchman (spec 2026-12-09-watchman-mode §4)

    private static let since = Date(timeIntervalSince1970: 1_796_000_000)

    /// A center that has `id`, six hours in; with a goal, 2 of its 5 tasks merged.
    /// The view model holds it weakly: keep it.
    private func watchman(
        _ vm: WorkbenchesViewModel, has id: Int64?, goal: Bool = true, ownRow: Bool = true, targets: [Int64] = []
    ) -> WatchmanCenter {
        let arming: WatchmanArmedState.Arming = targets.isEmpty ? .direct(since: Self.since) : .viaTarget(since: Self.since)
        let state = WatchmanArmedState(arming: arming, ownRow: ownRow, targets: targets,
                                       goal: goal ? .init(met: 1, total: 3, merged: 2, tasks: 5) : nil)
        let center = WatchmanCenter(runner: FakeCLIRunner(), clock: { Self.since.addingTimeInterval(6 * 3600) },
                                    armings: id.map { [$0: state] } ?? [:])
        vm.watchman = center
        return center
    }

    private func toggleTitles(_ sut: WorkbenchSessionStrip) throws -> [String] {
        try sut.inspect().findAll(ViewType.Toggle.self).map(Self.title)
    }

    func testArmedStripHasOneDoubleWatchmanButton() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        let center = watchman(vm, has: id)
        var layout = WorkspaceLayout.default
        layout.show(.session(id))
        vm.setLayout(layout, projectID: s.project.id)
        XCTAssertEqual(vm.layout(projectID: s.project.id).visiblePanes, [.sessionWatchman(id)])

        let sut = strip(vm, s.project, .sessionWatchman(id))
        XCTAssertEqual(try toggleTitles(sut), ["Report"], "no Terminal/Workchat button (nothing to review here)")
        let menu = try sut.inspect().find(WatchmanArmControl.self).find(ViewType.Menu.self)
        XCTAssertNoThrow(try menu.labelView().find(text: "Watchman · 2/5 tasks · 6 h"))
        let items = try menu.findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
        XCTAssertEqual(items, ["Goal and criteria…", "Instruction…", "Journal", "Take back"])
        center.readGoalSnapshot = { scope, _ in
            WatchmanGoalSnapshot(scope: scope, sessionTarget: 9, goal: "Ship it", criteria: ["Tests pass"], revision: 3)
        }
        try menu.find(button: "Goal and criteria…").tap()
        await untilObserved { center.sheet != nil }
        XCTAssertEqual(center.sheet?.scope, .session(id))
        XCTAssertEqual(center.sheet?.content.mode, .goal)
        XCTAssertEqual(center.sheet?.goal?.goal, "Ship it")
        withExtendedLifetime(center) {}
    }

    /// The armed button is as wide as the two it replaces with their gap.
    func testStripGroupWidthConstant() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        func width(_ pane: WorkspacePane) -> CGFloat {
            let sut = strip(vm, s.project, pane).fixedSize()
            return NSHostingController(rootView: sut).sizeThatFits(in: CGSize(width: 4000, height: 100)).width
        }
        let free = watchman(vm, has: nil)
        let unarmed = width(.session(id))
        let held = watchman(vm, has: id)
        XCTAssertEqual(width(.sessionWatchman(id)), unarmed, accuracy: 0.5)
        withExtendedLifetime((free, held)) {}
    }

    /// Unarmed, armed and reached take the same room, alone and in a split (spec 2026-12-09-watchman-mode D8).
    func testStripGroupWidthTheSameInEveryState() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        let free = watchman(vm, has: nil)
        let held = watchman(vm, has: id)
        let reached = WatchmanCenter(runner: FakeCLIRunner(), clock: { Self.since }, armings: [:], reached: [id])
        for isSplit in [false, true] {
            func width(_ center: WatchmanCenter, _ pane: WorkspacePane) -> CGFloat {
                vm.watchman = center
                let sut = WorkbenchSessionStrip(vm: vm, project: s.project, pane: pane, sessionID: id, isSplit: isSplit, isExpanded: false)
                return NSHostingController(rootView: sut.fixedSize()).sizeThatFits(in: CGSize(width: 4000, height: 100)).width
            }
            let unarmed = width(free, .session(id))
            XCTAssertEqual(width(held, .sessionWatchman(id)), unarmed, accuracy: 0.5, "armed, split \(isSplit)")
            XCTAssertEqual(width(reached, .sessionWatchman(id)), unarmed, accuracy: 0.5, "reached, split \(isSplit)")
        }
        let strip = strip(vm, s.project, .sessionWatchman(id))
        XCTAssertEqual(try toggleTitles(strip), ["Terminal", "Report"], "the way back to the terminal stays")
        withExtendedLifetime((free, held, reached)) {}
    }

    /// Armed without a goal (handed over before goals): the terminal and
    /// its mode button stay, the button says since when.
    func testLegacyGoallessKeepsPhase2Pane() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        let center = watchman(vm, has: id, goal: false)
        vm.setLayout(Self.split(.session(id), .files), projectID: s.project.id)
        XCTAssertEqual(vm.layout(projectID: s.project.id).visiblePanes, [.session(id), .files])
        let sut = strip(vm, s.project, .session(id))
        XCTAssertEqual(try toggleTitles(sut), ["Workchat", "Report"])
        let since = WatchmanArmingCopy.stripArmed(since: Self.since)
        XCTAssertTrue(since.hasPrefix("Watchman · since "))
        XCTAssertEqual(try sut.inspect().find(WatchmanArmControl.self).find(ViewType.Menu.self).accessibilityLabel().string(),
                       since)
        withExtendedLifetime(center) {}
    }

    func testPanePickerOffersWatchmanForAHeldSession() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        vm.setLayout(Self.split(.board, .files), projectID: p)
        let id = try XCTUnwrap(vm.sessionViewTarget(projectID: p))
        let center = watchman(vm, has: id)
        let picker = try filesPicker(vm, s.project)
        XCTAssertThrowsError(try picker.find(button: "Workchat"))
        try picker.find(button: "Watchman").tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes != [.board, .files] }
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.board, .sessionWatchman(id)])
        withExtendedLifetime(center) {}
    }

    /// The session is deleted elsewhere while its Watchman view is open:
    /// the pane goes with it.
    func testSessionDeletedWithItsWatchmanPaneOpen() async throws {
        let (vm, s) = try await loaded()
        let p = s.project.id
        let center = watchman(vm, has: s.first.id)
        vm.setLayout(Self.split(.session(s.first.id), .files), projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).primary, .sessionWatchman(s.first.id))
        try await pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [s.first.id]) }
        await vm.loadSessions(projectID: p)
        XCTAssertFalse(vm.layout(projectID: p).visiblePanes.contains { WorkspaceLayout.sessionID(ofAny: $0) == s.first.id })
        withExtendedLifetime(center) {}
    }

    /// The Branch review of a session Watchman has opens neither its
    /// terminal nor its Workchat: both are behind the Watchman view.
    func testReviewOfAHeldSessionLinksToNoTerminalOrWorkchat() async throws {
        let (vm, s) = try await loaded()
        let id = s.first.id
        func identity() -> ReviewSessionIdentity {
            WorkspacePaneView(vm: vm, project: s.project, pane: .changes(id), isSplit: false, isExpanded: false, isHidden: false)
                .reviewIdentity(sessionID: id)
        }
        XCTAssertNotNil(identity().openWorkchat)
        let center = watchman(vm, has: id)
        XCTAssertNil(identity().openTerminal)
        XCTAssertNil(identity().openWorkchat)
        withExtendedLifetime(center) {}
    }

    /// A session held through its targets has no Take back of its own: its
    /// Watchman view names each target and opens it on the Board. With no goal
    /// (#2732): a goal's view names them in its side panel instead.
    func testWatchmanViewLinksToEveryTargetThatCoversTheSession() async throws {
        let (vm, s) = try await loaded()
        let (p, id) = (s.project.id, s.first.id)
        let view = SessionWatchmanView(vm: vm, projectID: p, sessionID: id)
        let direct = watchman(vm, has: id, goal: false)
        XCTAssertNoThrow(try view.inspect().find(text: "Watchman has this session"))
        XCTAssertThrowsError(try view.inspect().find(ViewType.Button.self))

        let covered = watchman(vm, has: id, goal: false, ownRow: false, targets: [7, 4])
        vm.setLayout(Self.split(.session(id), .files), projectID: p)
        XCTAssertNoThrow(try view.inspect().find(text: "Handed over through #7 and #4 — take #7 and #4 back on their panels"))
        for target: Int64 in [7, 4] {
            try view.inspect().find(button: "Open #\(target) on the board").tap()
            XCTAssertEqual(vm.boardFocus[p], target)
        }
        XCTAssertTrue(vm.layout(projectID: p).visiblePanes.contains(.board))
        withExtendedLifetime((direct, covered)) {}
    }

    /// ⌃`'s help and the hint over the Watchman view name what the session
    /// on screen is taken back with.
    func testToggleHelpAndHintNameTheTarget() async throws {
        let (vm, s) = try await loaded()
        let (p, id) = (s.project.id, s.first.id)
        center.start(s.first, fresh: true)
        center.answerHints[id] = .copied
        let view = SessionWatchmanView(vm: vm, projectID: p, sessionID: id)
        let ways = [(false, "Take #7 back on its panel first."),
                    (true, "Take back both this session and #7 (on its panel) first.")]
        for (ownRow, way) in ways {
            let watchman = watchman(vm, has: id, ownRow: ownRow, targets: [7])
            vm.setLayout(Self.split(.session(id), .files), projectID: p)
            XCTAssertEqual(vm.workchatToggleHelp(projectID: p), way)
            XCTAssertNoThrow(try view.inspect().find(text: "\(way) \(OwnerAsksViewModel.answerCopiedNote)"))
            withExtendedLifetime(watchman) {}
        }
    }

    /// Two held sessions side by side: the help speaks of the one ⌃` picks,
    /// not of the one focused last.
    func testToggleHelpSpeaksOfTheSessionTheShortcutPicks() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let goal = WatchmanArmedState.Progress(met: 0, total: 1)
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: [
            one: WatchmanArmedState(arming: .viaTarget(since: nil), targets: [7], goal: goal),
            two: WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: goal)
        ])
        vm.watchman = watchman
        vm.setLayout(Self.split(.session(one), .session(two)), projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(one), .sessionWatchman(two)])
        center.focus(one)
        XCTAssertEqual(vm.visibleSession(projectID: p), .session(two))
        XCTAssertNil(vm.workchatTogglePane(projectID: p))
        XCTAssertEqual(vm.workchatToggleHelp(projectID: p), WatchmanArmingCopy.toggleHeldHelp)
        withExtendedLifetime(watchman) {}
    }

    /// ⌃`'s help names Watchman only while the item is off because of it.
    func testToggleHelpNamesWatchmanOnlyWhenItTurnsTheItemOff() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let shell = try await addShell(to: s.project, vm: vm)
        let watchman = watchman(vm, has: one)
        vm.setLayout(Self.split(.session(one), .files), projectID: p)
        XCTAssertNil(vm.workchatTogglePane(projectID: p))
        XCTAssertEqual(vm.workchatToggleHelp(projectID: p), "Watchman has this session — Take back to switch")

        vm.setLayout(Self.split(.session(one), .session(two)), projectID: p)
        XCTAssertNotNil(vm.workchatTogglePane(projectID: p), "the other session still switches")
        XCTAssertEqual(vm.workchatToggleHelp(projectID: p), "")

        vm.setLayout(Self.split(.session(one), .session(shell.id)), projectID: p)
        center.focus(shell.id)
        XCTAssertNil(vm.workchatTogglePane(projectID: p), "a focused shell has no Workchat")
        XCTAssertEqual(vm.workchatToggleHelp(projectID: p), "")
        withExtendedLifetime(watchman) {}
    }

    // MARK: - Under another session's Watchman view (spec 2026-12-31-watchman-sub-sessions-view, Part 3)

    /// The goal #7 is shown by `umbrella`; `under` are its other sessions, `handed` those of them handed over themselves.
    private func goal(
        _ vm: WorkbenchesViewModel, umbrella: Int64, under: [Int64], handed: Set<Int64> = []
    ) -> WatchmanCenter {
        var armings: [Int64: WatchmanArmedState] = [:]
        for id in [umbrella] + under {
            armings[id] = WatchmanArmedState(
                arming: .viaTarget(since: Self.since), ownRow: handed.contains(id), targets: [7],
                goal: .init(met: 1, total: 3, merged: 2, tasks: 5), goalTarget: 7, umbrella: id == umbrella ? nil : umbrella
            )
        }
        let center = WatchmanCenter(runner: FakeCLIRunner(), clock: { Self.since.addingTimeInterval(6 * 3600) }, armings: armings)
        vm.watchman = center
        return center
    }

    private static func single(_ pane: WorkspacePane) -> WorkspaceLayout {
        var layout = WorkspaceLayout.default
        layout.show(pane)
        return layout
    }

    private func link(_ sut: WorkbenchSessionStrip) throws -> InspectableView<ViewType.Button> {
        try sut.inspect().find(WithWatchmanLink.self).find(ViewType.Button.self)
    }

    /// The link's tooltip and spoken name.
    private func group(_ sut: WorkbenchSessionStrip) throws -> InspectableView<ViewType.Group> {
        try sut.inspect().find(WithWatchmanLink.self).find(ViewType.Group.self)
    }

    private func hasFrom(_ sut: WorkbenchSessionStrip) throws -> Bool {
        let inspected = try sut.inspect()
        return (try? inspected.find(SessionFromParentButton.self)) != nil
    }

    private func setParent(_ vm: WorkbenchesViewModel, _ s: Seeded, of child: Int64, to parent: Int64) async throws {
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, child])
        }
        await vm.loadSessions(projectID: s.project.id)
    }

    /// Mockup 2a: the line in place of the Watchman button, the session's own buttons beside it.
    func testTheLineNamesTheUmbrellaAndOpensItsWatchmanView() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        vm.setLayout(Self.single(.sessionChat(one)), projectID: p)
        let sut = strip(vm, s.project, .sessionChat(one))
        let line = try link(sut)
        XCTAssertNoThrow(try line.labelView().find(text: "With Watchman · “two”"))
        XCTAssertEqual(try group(sut).help().string(), "With Watchman · “two”\nHanded over through #7 — take #7 back on its panel",
                       "a cut title in full, and where Take back is")
        XCTAssertThrowsError(try sut.inspect().find(WatchmanArmControl.self).find(button: "Take back"), "no Watchman button")
        XCTAssertEqual(try toggleTitles(sut), ["Terminal", "Report"])

        try line.tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes != [.sessionChat(one)] }
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(two)])
        withExtendedLifetime(center) {}
    }

    /// The session's own instruction still acts under the goal: the line's context menu has the button's two items for it,
    /// and VoiceOver gets the same view as actions (a context menu itself cannot be inspected).
    func testTheLinesContextMenuActsOnItsOwnSession() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        var journals: [Int64?] = []
        center.openJournal = { journals.append($0) }
        for layout in [Self.single(.session(one)), Self.split(.session(one), .board)] {
            vm.setLayout(layout, projectID: p)
            let menu = try group(strip(vm, s.project, .session(one))).accessibilityActions()
            let items = try menu.findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
            XCTAssertEqual(items, ["Instruction…", "Journal"])
            try menu.find(button: "Journal").tap()
            try menu.find(button: "Instruction…").tap()
            await untilObserved { center.sheet != nil }
            XCTAssertEqual(center.sheet?.scope, .session(one))
            center.sheet = nil
        }
        XCTAssertEqual(journals, [one, one])
    }

    /// Mockup 2b.
    func testInASplitTheLineIsItsIcon() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        vm.setLayout(Self.split(.session(one), .board), projectID: p)
        let sut = strip(vm, s.project, .session(one))
        let line = try link(sut)
        XCTAssertThrowsError(try line.labelView().find(ViewType.Text.self))
        XCTAssertNoThrow(try line.labelView().find(ViewType.Image.self))
        XCTAssertTrue(try group(sut).help().string().hasPrefix("With Watchman · “two”"))
        XCTAssertEqual(try group(sut).accessibilityLabel().string(), "With Watchman · “two”")
        withExtendedLifetime(center) {}
    }

    /// Mockup 2c: the button holds Take back, so it stays, and the line is in its menu.
    func testASessionHandedOverItselfHasTheLineInItsMenu() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        try await setParent(vm, s, of: one, to: two)
        let center = goal(vm, umbrella: two, under: [one], handed: [one, two])
        vm.setLayout(Self.single(.session(one)), projectID: p)
        let sut = strip(vm, s.project, .session(one))
        let menu = try sut.inspect().find(WatchmanArmControl.self).find(ViewType.Menu.self)
        let items = try menu.findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
        XCTAssertEqual(items, ["With Watchman · “two”", "Goal and criteria…", "Instruction…", "Journal", "Take back"])
        XCTAssertThrowsError(try sut.inspect().find(WithWatchmanLink.self), "named once")
        XCTAssertFalse(try hasFrom(sut))
        XCTAssertEqual(try toggleTitles(sut), ["Workchat", "Report"])
        XCTAssertNoThrow(try menu.labelView().find(text: "Watchman"))
        XCTAssertTrue(try menu.help().string().hasPrefix("Watchman · 2/5 tasks · 6 h"), "the goal's count is the umbrella's")

        try menu.find(button: "With Watchman · “two”").tap()
        await untilObserved { vm.layout(projectID: p).visiblePanes != [.session(one)] }
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(two)])
        withExtendedLifetime(center) {}
    }

    /// Its mode button stays, so its Watchman button takes the place of one: the strip is as wide as before the hand-over.
    func testASessionHandedOverUnderAnUmbrellaKeepsTheStripsWidth() async throws {
        let (vm, s) = try await loaded()
        let (one, two) = (s.first.id, s.second.id)
        for isSplit in [false, true] {
            func width() -> CGFloat {
                let sut = WorkbenchSessionStrip(vm: vm, project: s.project, pane: .session(one), sessionID: one, isSplit: isSplit,
                                                isExpanded: false)
                return NSHostingController(rootView: sut.fixedSize()).sizeThatFits(in: CGSize(width: 4000, height: 100)).width
            }
            let free = watchman(vm, has: nil)
            let unarmed = width()
            let held = goal(vm, umbrella: two, under: [one], handed: [one])
            XCTAssertEqual(width(), unarmed, accuracy: 0.5, "split \(isSplit)")
            let listed = vm.terminalSessions[s.project.id]
            vm.terminalSessions[s.project.id]?.removeAll { $0.id == two }
            XCTAssertEqual(width(), unarmed, accuracy: 0.5, "the umbrella in the Undo batch, split \(isSplit)")
            vm.terminalSessions[s.project.id] = listed
            withExtendedLifetime((free, held)) {}
        }
    }

    func testTheLineReplacesTheWayBackOnlyToTheSameSession() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        try await setParent(vm, s, of: one, to: two)
        XCTAssertTrue(try hasFrom(strip(vm, s.project, .session(one))), "no Watchman: today's link")
        let same = goal(vm, umbrella: two, under: [one])
        XCTAssertNoThrow(try link(strip(vm, s.project, .session(one))))
        XCTAssertFalse(try hasFrom(strip(vm, s.project, .session(one))))

        let third = try await addAgent("three", vm: vm, projectID: p)
        let other = goal(vm, umbrella: third, under: [one, two])
        let sut = strip(vm, s.project, .session(one))
        XCTAssertNoThrow(try link(sut).labelView().find(text: "With Watchman · “three”"))
        XCTAssertEqual(try sut.inspect().find(button: "↖ from “two”").help().string(),
                       "↖ from “two”\nOpen the session that started this one", "a cut title in full")
        withExtendedLifetime((same, other)) {}
    }

    private func addAgent(_ title: String, vm: WorkbenchesViewModel, projectID: Int64) async throws -> Int64 {
        let dir = folder.path
        let id = try await pool.write { d in
            try TerminalSessionQueries.create(d, .init(projectID: projectID, kind: .claude, title: title, folderPath: dir,
                                                       agentSessionID: UUID().uuidString.lowercased())).id
        }
        await vm.loadSessions(projectID: projectID)
        return id
    }

    /// The umbrella's own strip, one whose goal is not read yet, and one whose umbrella is in the Undo batch.
    func testNoLineWithoutAnUmbrellaToOpen() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        XCTAssertEqual(vm.umbrellaSession(of: one, projectID: p)?.id, two)
        XCTAssertNil(vm.umbrellaSession(of: two, projectID: p))
        XCTAssertThrowsError(try link(strip(vm, s.project, .sessionWatchman(two))))

        vm.terminalSessions[p]?.removeAll { $0.id == two }
        XCTAssertNil(vm.umbrellaSession(of: one, projectID: p))
        XCTAssertNoThrow(try strip(vm, s.project, .session(one)).inspect().find(WatchmanArmControl.self), "today's button")

        await vm.loadSessions(projectID: p)
        let unread = WatchmanCenter(runner: FakeCLIRunner())
        vm.watchman = unread
        XCTAssertNil(vm.umbrellaSession(of: one, projectID: p))
        XCTAssertThrowsError(try link(strip(vm, s.project, .session(one))))
        withExtendedLifetime((center, unread)) {}
    }

    /// Wherever the umbrella's pane is, the click ends with its Watchman view uncovered on screen.
    func testTheLineOpensTheViewOverAFileAndInASplit() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        let view = WorkspacePane.sessionWatchman(two)
        func open(_ layout: WorkspaceLayout) async -> [WorkspacePane] {
            vm.setLayout(layout, projectID: p)
            await vm.openUmbrella(two, of: one, projectID: p)
            return vm.uncoveredPanes(projectID: p)
        }
        // A file stands in the view's place.
        vm.setLayout(Self.split(.session(one), view), projectID: p)
        var panes = await open(Self.split(.session(one), .files))
        XCTAssertEqual(panes, [.session(one), view])
        // The view is in the other half, seen or behind an expanded pane.
        panes = await open(Self.split(view, .session(one)))
        XCTAssertEqual(panes, [view, .session(one)])
        var expanded = Self.split(view, .session(one))
        expanded.toggleExpand(.session(one))
        panes = await open(expanded)
        XCTAssertEqual(panes, [view, .session(one)])
        // An ask of this session covers it.
        vm.setLayout(Self.split(view, .session(one)), projectID: p)
        let ask = try await pool.write { try TestDatabase.insertOwnerAsk($0, projectID: p, sessionID: one, title: "Mine") }
        await vm.asks.load(projectID: p)
        await vm.showAsk(ask, projectID: p)
        XCTAssertEqual(vm.coveredPane(projectID: p), view)
        await vm.openUmbrella(two, of: one, projectID: p)
        XCTAssertEqual(vm.uncoveredPanes(projectID: p), [view, .session(one)])
        withExtendedLifetime(center) {}
    }

    /// The umbrella moves while the strip is on screen, and once more between the click and the open.
    func testTheLineFollowsTheUmbrella() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let three = try await addAgent("three", vm: vm, projectID: p)
        let before = goal(vm, umbrella: two, under: [one, three])
        vm.setLayout(Self.single(.session(one)), projectID: p)
        XCTAssertNoThrow(try link(strip(vm, s.project, .session(one))).labelView().find(text: "With Watchman · “two”"))
        let after = goal(vm, umbrella: three, under: [one, two])
        XCTAssertNoThrow(try link(strip(vm, s.project, .session(one))).labelView().find(text: "With Watchman · “three”"))

        await vm.openUmbrella(two, of: one, projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(three)])
        withExtendedLifetime((before, after)) {}
    }

    func testAnUmbrellaDeletedBeforeTheClickOpensNothing() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let center = goal(vm, umbrella: two, under: [one])
        vm.setLayout(Self.single(.session(one)), projectID: p)
        try await pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [two]) }
        try link(strip(vm, s.project, .session(one))).tap()
        await untilObserved { vm.sessionActionErrors[p] != nil }
        XCTAssertEqual(vm.sessionActionErrors[p], "That session no longer exists.")
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(one)])
        withExtendedLifetime(center) {}
    }

    /// The umbrella finished while the list was read and this session shows the view now: its agent is not resumed. One
    /// taken back is live, so it opens.
    func testAnUmbrellaFinishedBeforeTheOpenIsNotResumed() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        vm.setLayout(Self.single(.session(one)), projectID: p)
        let center = goal(vm, umbrella: one, under: [])
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T02:00:00Z' WHERE id = ?", arguments: [two])
        }
        await vm.openUmbrella(two, of: one, projectID: p)
        XCTAssertEqual(vm.sessionActionErrors[p], "That session no longer exists.")
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(one)])
        XCTAssertFalse(self.center.liveIDs.contains(two))

        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = NULL WHERE id = ?", arguments: [two]) }
        await vm.openUmbrella(two, of: one, projectID: p)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(two)])
        withExtendedLifetime(center) {}
    }

    /// Review Focus 5: a long title is cut in the middle and takes no room from the buttons, the way back's too; a
    /// blank one reads as the session's number.
    func testALongOrEmptyUmbrellaTitleKeepsTheStripsButtons() async throws {
        let (vm, s) = try await loaded()
        let (p, one, two) = (s.project.id, s.first.id, s.second.id)
        let three = try await addAgent("three", vm: vm, projectID: p)
        try await setParent(vm, s, of: one, to: three)
        let center = goal(vm, umbrella: two, under: [one, three])
        func rename(_ id: Int64, _ title: String) {
            guard let index = vm.terminalSessions[p]?.firstIndex(where: { $0.id == id }) else { return XCTFail("no session \(id)") }
            vm.terminalSessions[p]?[index].title = title
        }
        let project = try await pool.write { d in
            try d.execute(sql: "UPDATE projects SET folder_path = '/tmp/acme' WHERE id = ?", arguments: [p])
            return try XCTUnwrap(try Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
        }
        func width(in room: CGFloat) -> CGFloat {
            NSHostingController(rootView: strip(vm, project, .session(one))).sizeThatFits(in: CGSize(width: room, height: 100)).width
        }
        let long = { (words: String) in String(repeating: words, count: 40) }
        let names = [("one", long("Quiet start "), long("Export reports ")),
                     ("Inbox cleanup", "Quiet start for every workspace without the morning noise of yesterday", "Export reports to PDF")]
        for (own, umbrella, parent) in names {
            rename(one, own)
            rename(two, umbrella)
            rename(three, parent)
            for room: CGFloat in stride(from: 480, through: 900, by: 10) {
                XCTAssertLessThanOrEqual(width(in: room), room, own)
            }
        }
        let text = try link(strip(vm, s.project, .session(one))).labelView().find(ViewType.Text.self)
        XCTAssertEqual(try text.truncationMode(), .middle)

        rename(two, " ")
        XCTAssertNoThrow(try link(strip(vm, s.project, .session(one))).labelView().find(text: "With Watchman · “#\(two)”"))
        withExtendedLifetime(center) {}
    }
}
