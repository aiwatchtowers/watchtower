import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox list panel (Inbox redesign Task 9, mockup `final.html` §1):
/// Waiting for you as the Workbench's ask stack, Today as session rows,
/// Earlier folded; the selected waiting row's inline buttons; the row's
/// context menu and Move Automation to Folder ▸; the thread folds (P3a)
/// and a thread's own Done (P3b). Then the reading pane through the whole
/// composition (`ActionStripActionsView`), as `ActionStripFolderPaneTests`
/// did for the folder list.
@MainActor
final class InboxListPanelTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    private struct Fixture {
        let vm: ActionStripViewModel
        let tower: FeedCaseTransport
        let runner: FakeCLIRunner
    }

    private func defaults() throws -> UserDefaults {
        let suite = "InboxListPanelTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    /// A view model following a tower that serves `feed`, every press an
    /// `inbox.act` the tower records.
    private func fixture(_ feed: Feed, runner: FakeCLIRunner = FakeCLIRunner()) async throws -> Fixture {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: try defaults(),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return Fixture(vm: vm, tower: tower, runner: runner)
    }

    private func panel(_ vm: ActionStripViewModel) -> InboxListPanel {
        InboxListPanel(vm: vm, now: InboxListFeeds.now)
    }

    private func entries(_ vm: ActionStripViewModel, _ group: CardGroup) -> [InboxListEntry] {
        vm.listModel?.groups.first { $0.group == group }?.entries ?? []
    }

    // MARK: - Groups

    func testGroupsAreWaitingTodayEarlierWithEarlierFolded() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        let sut = panel(fx.vm)
        XCTAssertNoThrow(try sut.inspect().find(text: "Waiting for you (6)"))
        XCTAssertNoThrow(try sut.inspect().find(text: "Today"))
        XCTAssertNoThrow(try sut.inspect().find(text: "Earlier"))
        XCTAssertNoThrow(try sut.inspect().find(text: "▸ 9"), "Earlier is a fold with its count")
        XCTAssertThrowsError(try sut.inspect().find(text: "Digest 1"), "folded: its rows are not drawn")
        XCTAssertNoThrow(try sut.inspect().find(text: "Morning brief"))

        try sut.inspect().find(button: "▸ 9").tap()
        XCTAssertFalse(fx.vm.earlierFolded)
        XCTAssertNoThrow(try panel(fx.vm).inspect().find(text: "Digest 1"))
        XCTAssertNoThrow(try panel(fx.vm).inspect().find(text: "▾ 9"))
    }

    func testSelectedWaitingRowShowsInlineButtons() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        XCTAssertEqual(fx.vm.selectedEntryID, "a1", "entering selects the first waiting row")
        await fx.vm.selectListEntry("a1", byOwner: true)
        let sut = panel(fx.vm)
        // Approve needs the proposal's record (`InboxListPanelActionTests`); this feed has none.
        for label in ["Reject", "Discuss…"] {
            XCTAssertNoThrow(try sut.inspect().find(button: label), label)
        }
        let rejects = try sut.inspect().findAll(ViewType.Button.self) { button in
            (try? button.labelView().text().string()) == "Reject"
        }
        XCTAssertEqual(rejects.count, 1, "only the selected row shows its buttons")

        // A thread row offers its own Reply…, Done and Dismiss.
        await fx.vm.selectListEntry("o7#inbox_item:1", byOwner: true)
        let thread = panel(fx.vm)
        for label in ["Reply…", "Done", "Dismiss"] {
            XCTAssertNoThrow(try thread.inspect().find(button: label), label)
        }
        XCTAssertThrowsError(try thread.inspect().find(button: "Approve"))
    }

    func testConfluenceEditRowOffersNoInlineApprove() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        await fx.vm.selectListEntry("a10", byOwner: true)
        let sut = panel(fx.vm)
        XCTAssertEqual(fx.vm.selectedListEntry?.nextStep, "Review the edit")
        XCTAssertEqual(fx.vm.selectedListEntry?.canDecideInline, false)
        XCTAssertThrowsError(try sut.inspect().find(button: "Approve"))
        XCTAssertNoThrow(try sut.inspect().find(button: "Reject"), "rejected without its content, never approved")
        XCTAssertNoThrow(try sut.inspect().find(button: "Discuss…"))
    }

    func testTodayRowShowsHistoryLink() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        XCTAssertNoThrow(try panel(fx.vm).inspect().find(button: "▸ 30 days"))
    }

    // MARK: - Thread folds (P3a) and a thread's own Done (P3b)

    func testThreadFoldExpandsInPlace() async throws {
        let feed = InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 8)])
        let fx = try await fixture(feed)
        XCTAssertEqual(entries(fx.vm, .waiting).count, 5)
        let sut = panel(fx.vm)
        XCTAssertNoThrow(try sut.inspect().find(text: "Waiting for you (8)"))
        XCTAssertThrowsError(try sut.inspect().find(text: "Colleague 6 · #release-acme"))

        try sut.inspect().find(button: "▸ 3 more threads").tap()
        XCTAssertEqual(entries(fx.vm, .waiting).count, 8, "the hidden rows open under the fold")
        let open = panel(fx.vm)
        XCTAssertNoThrow(try open.inspect().find(text: "Colleague 6 · #release-acme"))
        XCTAssertNoThrow(try open.inspect().find(text: "Waiting for you (8)"))
        XCTAssertTrue(fx.vm.expandedThreadFolds.contains("o7"), "remembered per card")

        try open.inspect().find(button: "▾ 3 more threads").tap()
        XCTAssertEqual(entries(fx.vm, .waiting).count, 5)
    }

    func testDoneOnThreadTwoLeavesThreadOneAndTheCard() async throws {
        let feed = InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 2)])
        let fx = try await fixture(feed)
        await fx.vm.selectListEntry("o7#inbox_item:2", byOwner: false)
        try panel(fx.vm).inspect().find(button: "Done").tap()
        for _ in 0..<500 where fx.tower.acts.isEmpty { await Task.yield() }
        await fx.vm.refresh()

        let acts = fx.tower.acts
        XCTAssertEqual(acts.count, 1, "\(acts)")
        XCTAssertEqual(acts.first?.target, "o7")
        XCTAssertEqual(acts.first?.verb, .ref)
        XCTAssertEqual(acts.first?.params, ActParams(refKind: .inboxItem, refID: 2, refVerb: .resolve))
        XCTAssertFalse(acts.contains { $0.verb == .done }, "never the card's own done")
        XCTAssertEqual(entries(fx.vm, .waiting).map(\.id), ["o7#inbox_item:1", "o7#inbox_item:2"])
    }

    // MARK: - The row's context menu

    private func titles(_ items: [InboxRowMenuItem]) -> [String] { items.map(\.title) }

    private func menu(_ fx: Fixture, _ entryID: String) throws -> [InboxRowMenuItem] {
        let entry = try XCTUnwrap(fx.vm.listModel?.groups.flatMap(\.entries).first { $0.id == entryID })
        return InboxRowContextMenu.items(for: entry, vm: fx.vm)
    }

    func testRowContextMenu() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        fx.vm.earlierFolded = false

        // An approval offers nothing but its Approve (`InboxListPanelActionTests`
        // checks it against the native card): no record here, so nothing.
        XCTAssertEqual(titles(try menu(fx, "a1")), [])
        XCTAssertFalse(titles(try menu(fx, "a10")).contains("Approve"), "a Confluence edit is approved in its card")

        // An unread artifact of the root (Earlier): Open, Mark as Read, the
        // move with its first line, and Done.
        var feed = try InboxListFeeds.mockup()
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == "o101" })
        feed.cards[index].unread = true
        let unread = try await fixture(feed)
        unread.vm.earlierFolded = false
        let artifact = try menu(unread, "o101")
        XCTAssertEqual(titles(artifact), ["Open", "Mark as Read", "Move Automation to Folder", "Done"])
        let move = try XCTUnwrap(artifact.first { $0.title == "Move Automation to Folder" })
        XCTAssertEqual(move.children.first?.title, "Moves “Weekly mail roundup” and its 9 cards")
        XCTAssertEqual(move.children.first?.command, nil, "the first line is not a choice")
        XCTAssertEqual(titles(Array(move.children.dropFirst())), ["Inbox", "Release acme 2.0"])
        XCTAssertEqual(move.children.last?.command, .moveTo(folderID: 10))
    }

    func testMoveToFolderDisabledWithoutAutomation() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        for id in ["a1", "a10", "r1", "brief-2025-11-16", "ideas"] {
            XCTAssertFalse(titles(try menu(fx, id)).contains("Move Automation to Folder"), id)
        }
    }

    func testMoveToFolderRoutesTheAutomation() async throws {
        let fx = try await fixture(try InboxListFeeds.mockup())
        let revision = fx.vm.folderMenu.tree.revision
        XCTAssertGreaterThanOrEqual(revision, 1)
        await fx.vm.moveCard("o105", to: 10)
        XCTAssertEqual(fx.runner.invocations.filter { $0.contains("route") }, [[
            "inbox", "folders", "route", "2", "--folder", "10", "--expect-revision", String(revision), "--json"
        ]])
    }

    func testMoveToFolderStaleRevisionShowsConflictCopy() async throws {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(
            code: 1, stderr: "the Inbox menu changed (revision 8, expected 1)\n"))
        let fx = try await fixture(try InboxListFeeds.mockup(), runner: runner)
        await fx.vm.moveCard("o105", to: 10)
        XCTAssertEqual(fx.vm.lastError, "Couldn't move it: \(InboxFolderMenuModel.routeMenuChanged)")
        XCTAssertEqual(fx.vm.folderMenu.note, .menuChanged)
        XCTAssertEqual(runner.invocations.filter { $0.contains("route") }.count, 1, "never retried")
    }

    func testDropRowOnSwitcherItemRoutes() async throws {
        XCTAssertEqual(InboxCardDrop.cardID(from: Data("o105".utf8)), "o105")
        XCTAssertNil(InboxCardDrop.cardID(from: nil))
        XCTAssertNil(InboxCardDrop.cardID(from: Data([0xFF, 0xFE])))

        let fx = try await fixture(try InboxListFeeds.mockup())
        let menu = InboxListSwitcherMenu(vm: fx.vm)
        try menu.inspect().find(InboxFolderMenu.self).actualView().onAction(.dropCard(cardID: "o105", folderID: 10))
        for _ in 0..<500 where fx.runner.invocations.isEmpty { await Task.yield() }
        XCTAssertEqual(fx.runner.invocations.first { $0.contains("route") }?.prefix(6),
                       ["inbox", "folders", "route", "2", "--folder", "10"])
    }

    // MARK: - The reading pane through the whole composition

    private static let release: Int64 = 3

    /// Go's case `name` with the owner folder `release` (3) listed, its
    /// artifact opened by the owner.
    private func folderPane(_ name: String, folder: Int64? = InboxListPanelTests.release) async throws -> Fixture {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let tower = try FeedCaseTransport.seeded(name, pool: pool)
        let runner = FakeCLIRunner()
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: try defaults())
        await vm.follow(tower)
        guard let folder else { return Fixture(vm: vm, tower: tower, runner: runner) }
        vm.setListFilter(.folder(folder))
        let first = try XCTUnwrap(vm.listModel?.groups.flatMap(\.entries).first, "the routed artifact is listed")
        await vm.selectListEntry(first.id, byOwner: true)
        return Fixture(vm: vm, tower: tower, runner: runner)
    }

    private func actionsView(_ vm: ActionStripViewModel, menu: InboxArtifactMenuModel? = nil) -> ActionStripActionsView {
        var view = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        view.artifactMenu = menu
        return view
    }

    func testPendingTargetProposalShowsWaitingInAFolder() async throws {
        let fx = try await folderPane("desktop_folder_pane_target_pending")
        let button = try actionsView(fx.vm).inspect().find(ArtifactTargetButton.self)
        XCTAssertNoThrow(try button.find(text: "Waiting for approval"))
        XCTAssertThrowsError(try button.find(text: "Make a task"), "not idle")
    }

    func testAppliedTargetProposalWithItsTaskShowsTaskCreatedInAFolder() async throws {
        let fx = try await folderPane("desktop_folder_pane_target_applied")
        let button = try actionsView(fx.vm).inspect().find(ArtifactTargetButton.self)
        XCTAssertNoThrow(try button.find(text: "Task created"))
    }

    /// One artifact through the card pane: its list row's native actions,
    /// its ⋯, and a Reply whose reason names the artifact.
    func testCardPaneDrawsRowActionsMenuAndReplyHost() async throws {
        let fx = try await folderPane("desktop_folder_pane_reply_row")
        let item: Int64 = 1
        let menu = InboxArtifactMenuModel(folderMenu: fx.vm.folderMenu, hooks: .init(
            automations: { nil }, setBuiltinEnabled: { _, _ in nil }, openEditor: { _, _ in },
            openRunHistory: { _ in }, refresh: {}))
        let sut = actionsView(fx.vm, menu: menu)
        XCTAssertNoThrow(try sut.inspect().find(InboxArtifactMenuButton.self), "the ⋯ outside Needs approval")
        // The card's own row (the list's selected thread row has a Reply… too).
        let replies = try sut.inspect().findAll(ViewType.Button.self) { button in
            (try? button.labelView().text().string()) == "Reply…"
        }
        XCTAssertEqual(replies.count, 2, "the list's selected row and the card's row")
        try XCTUnwrap(replies.last).tap()
        fx.vm.editReply(Int(item), text: "On it")
        try actionsView(fx.vm, menu: menu).inspect().find(button: "Propose Reply").tap()

        for _ in 0..<2000 where fx.runner.invocations.isEmpty { await Task.yield() }
        let args = try XCTUnwrap(fx.runner.invocations.first).joined(separator: " ")
        XCTAssertTrue(args.contains(InboxReplyPolicy.reason(host: "Release checklist")), args)

    }

    /// An approval selected under Needs approval draws its card with no artifact ⋯.
    func testApprovalCardDrawsNoArtifactMenu() async throws {
        let fx = try await folderPane("desktop_output_with_run_proposal_and_reminder", folder: nil)
        let menu = InboxArtifactMenuModel(folderMenu: fx.vm.folderMenu, hooks: .init(
            automations: { nil }, setBuiltinEnabled: { _, _ in nil }, openEditor: { _, _ in },
            openRunHistory: { _ in }, refresh: {}))
        fx.vm.setListFilter(.needsApproval)
        guard case .approval? = fx.vm.selectedCardEntry else {
            return XCTFail("an approval is selected: \(String(describing: fx.vm.selectedCardEntry?.id))")
        }
        XCTAssertNoThrow(try actionsView(fx.vm, menu: menu).inspect().find(MacAgentActionCard.self))
        XCTAssertThrowsError(try actionsView(fx.vm, menu: menu).inspect().find(InboxArtifactMenuButton.self))
    }
}
