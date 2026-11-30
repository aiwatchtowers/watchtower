import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox card pane (Inbox redesign Tasks 9 and 10). Task 9: the
/// automatic selection shows a card without marking it read; only the
/// owner's click writes the read mark (global constraint, STRIP-02).
/// Task 10 (mockup §1, §2, §7): the Workbench's header (list toggle, title,
/// segments, ⋯) and status bar (dot, crumbs, bordered buttons with the
/// primary last), the brief's History and day before, the gone states, and
/// a legacy list card's items in the pane (P6).
@MainActor
final class InboxCardPaneTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    func testAutoSelectionDoesNotMarkRead() async throws {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        // Go's case: artifact o1, unread, waits on one of its idea rows.
        let tower = try FeedCaseTransport.seeded("desktop_rows_idea_refs", pool: pool)
        let suite = "InboxCardPaneTests.\(UUID().uuidString)"
        suites.append(suite)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)))
        await vm.followWriting(tower)
        let first = try XCTUnwrap(vm.listModel?.groups.first { $0.group == .waiting }?.entries.first)
        XCTAssertEqual(first.cardID, "o1")
        XCTAssertEqual(vm.feedCard("o1")?.unread, true)

        // Entering the Inbox selects the first waiting row and shows its card.
        vm.autoSelect()
        XCTAssertEqual(vm.selectedEntryID, first.id)
        XCTAssertEqual(vm.selection, .output(1), "the card is in the pane")
        await vm.refresh()
        XCTAssertFalse(tower.acts.contains { $0.verb == .read }, "the automatic selection writes nothing")

        // The owner's click on it sends one read mark.
        await vm.selectListEntry(first.id, byOwner: true)
        XCTAssertEqual(tower.acts.filter { $0.verb == .read }.map(\.target), ["o1"])
    }

    // MARK: - Fixtures

    private struct Fixture {
        let vm: ActionStripViewModel
        let tower: FeedCaseTransport
        let runner: FakeCLIRunner
    }

    private func defaults() throws -> UserDefaults {
        let suite = "InboxCardPaneTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    private func pool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        return pool
    }

    /// A view model following a tower that serves `feed` (the list's clock fixed).
    private func serving(_ feed: Feed, runner: FakeCLIRunner = FakeCLIRunner()) async throws -> Fixture {
        let pool = try pool()
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: try defaults(),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return Fixture(vm: vm, tower: tower, runner: runner)
    }

    /// A view model following Go's case `name`.
    private func following(_ name: String) async throws -> Fixture {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded(name, pool: pool)
        let runner = FakeCLIRunner()
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: try defaults())
        await vm.followWriting(tower)
        return Fixture(vm: vm, tower: tower, runner: runner)
    }

    private func actionsView(_ vm: ActionStripViewModel) -> ActionStripActionsView {
        var view = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        view.now = InboxListFeeds.now
        return view
    }

    /// The status bar's buttons, in their order.
    private func stripTitles(_ bar: InspectableView<ViewType.View<InboxCardStatusBar>>) throws -> [String] {
        try bar.findAll(InboxStripButton.self).map { try $0.actualView().title }
    }

    private func tapStrip(_ title: String, in bar: InspectableView<ViewType.View<InboxCardStatusBar>>) throws {
        let button = try bar.find(InboxStripButton.self) { try $0.actualView().title == title }
        try button.find(ViewType.Toggle.self).tap()
    }

    /// Bounded: a press runs in a task.
    private func waitUntil(_ done: () -> Bool) async {
        for _ in 0..<20000 where !done() { await Task.yield() }
    }

    private func removing(_ id: String, from feed: Feed) -> Feed {
        var feed = feed
        feed.cards.removeAll { $0.id == id }
        return feed
    }

    // MARK: - Header and status bar

    /// C9: a native approval has no automation behind it, so its header has
    /// Card alone and no tab row; a recipe's card or an artifact adds
    /// Automation. The status bar reads the mockup's crumbs, and its buttons
    /// are the row's, primary last.
    func testApprovalHeaderAndStatusBar() async throws {
        let native = try InboxListFeeds.approval("a1", title: "Create target “Upgrade SDK to 4.2”")
        XCTAssertNil(native.automation)
        XCTAssertEqual(InboxCardSegment.segments(for: native), [.card])
        var recipe = native
        recipe.automation = CardAutomation(id: 4, name: "Needs approval", builtinID: "needs-approval", runID: 1)
        XCTAssertEqual(InboxCardSegment.segments(for: recipe).map(\.title), ["Card", "Automation"])
        XCTAssertEqual(InboxCardSegment.segments(for: try InboxListFeeds.artifact("o5")), [.card, .automation])

        var card = native
        card.approval?.reason = ""
        card.approval?.summary = "workbench acme-api"
        let fx = try await serving(InboxListFeeds.feed(cards: [card]))
        await fx.vm.selectListEntry("a1", byOwner: true)
        XCTAssertEqual(fx.vm.cardCrumbs.joined(separator: " · "), "Needs approval · agent · workbench acme-api · 12 min")
        let sut = actionsView(fx.vm)
        let header = try sut.inspect().find(InboxCardHeader.self)
        XCTAssertNoThrow(try header.find(text: "Create target “Upgrade SDK to 4.2”"))
        XCTAssertThrowsError(try header.find(KitSegmentedPicker<InboxCardSegment>.self), "one segment: no tab row")
        XCTAssertNoThrow(try header.find(viewWithAccessibilityLabel: "Hide List Panel"))
        let crumbs = "Needs approval · agent · workbench acme-api · 12 min"
        XCTAssertNoThrow(try sut.inspect().find(InboxCardStatusBar.self).find(text: crumbs))

        // The buttons come from the proposal's record (Go's case): primary last.
        let go = try await following("desktop_rows_action_kinds")
        await go.vm.selectListEntry("a1", byOwner: true)
        let bar = try actionsView(go.vm).inspect().find(InboxCardStatusBar.self)
        XCTAssertEqual(try stripTitles(bar), ["Discuss in Chat", "Reject", "Approve"])
        let shown = try XCTUnwrap(go.vm.feedCard("a1")?.approval?.argsSHA256)
        try tapStrip("Approve", in: bar)
        await waitUntil { go.tower.acts.contains { $0.verb == .approval } }
        let act = try XCTUnwrap(go.tower.acts.last { $0.verb == .approval })
        XCTAssertEqual(act.params.approvalVerb, .approve)
        XCTAssertEqual(act.params.argsSHA256, shown, "pinned to the digest shown")

        // A save_automation opens its draft: no Approve there either.
        await go.vm.selectListEntry("a5", byOwner: true)
        let save = try actionsView(go.vm).inspect().find(InboxCardStatusBar.self)
        XCTAssertEqual(try stripTitles(save), ["Discuss in Chat", "Reject"])
    }

    /// The brief: Today and History (Automation only with its automation);
    /// the crumbs end with the day before, which opens it (`FeedRequest.day`).
    func testBriefSegmentsAndPreviousDay() async throws {
        var brief = try InboxListFeeds.brief(history: 0)
        brief.legacy?.history = [
            BriefDay(date: "2025-11-14", stamp: "", unread: true, title: "2 meetings · release review"),
            BriefDay(date: "2025-11-13", stamp: "", unread: false, title: "Your day")
        ]
        XCTAssertEqual(InboxCardSegment.segments(for: brief), [.today, .history])
        var built = brief
        built.automation = CardAutomation(id: 9, name: "Morning brief", builtinID: "morning-brief", runID: 1)
        XCTAssertEqual(InboxCardSegment.segments(for: built).map(\.title), ["Today", "History", "Automation"])

        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        XCTAssertEqual(Array(fx.vm.cardCrumbs.prefix(2)), ["Daily brief", "Sun, Nov 16"])
        XCTAssertEqual(fx.vm.previousBriefDay?.date, "2025-11-14")
        let sut = actionsView(fx.vm)
        let header = try sut.inspect().find(InboxCardHeader.self)
        XCTAssertNoThrow(try header.find(KitSegmentedPicker<InboxCardSegment>.self))
        XCTAssertNoThrow(try header.find(text: "Today"))
        XCTAssertNoThrow(try header.find(text: "History"))
        XCTAssertThrowsError(try header.find(text: "Automation"), "no automation behind it")

        let bar = try sut.inspect().find(InboxCardStatusBar.self)
        let previous = try bar.find(button: "‹ Fri 14")
        try previous.tap()
        await waitUntil { fx.tower.feedRequests.last?.day == "2025-11-14" && !fx.vm.openingDay }
        XCTAssertEqual(fx.tower.feedRequests.last?.day, "2025-11-14")
        XCTAssertEqual(fx.vm.openDay, "2025-11-14")
    }

    /// History lists its 30 days; Older… asks for the 30 before the oldest.
    func testHistoryListsThirtyAndOlder() async throws {
        var brief = try InboxListFeeds.brief(history: 30)
        brief.legacy?.historyMore = true
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        fx.vm.cardSegment = .history
        XCTAssertEqual(fx.vm.cardCrumbs, ["Daily brief", "History", "30 days"])
        let list = try actionsView(fx.vm).inspect().find(InboxBriefHistoryList.self)
        XCTAssertEqual(try list.findAll(InboxBriefHistoryRow.self).count, 30)
        XCTAssertNoThrow(try list.find(text: "PAST DAYS"))
        try list.find(button: "Older…").tap()
        await waitUntil { fx.tower.feedRequests.last?.historyBefore != nil }
        XCTAssertEqual(fx.tower.feedRequests.last?.historyBefore, "2025-10-30")
    }

    // MARK: - Gone

    /// The owner's card leaves the feed (done on the phone): "This card is
    /// gone", and the selection does not jump.
    func testCardGone() async throws {
        let feed = try InboxListFeeds.mockup()
        let fx = try await serving(feed)
        await fx.vm.selectListEntry("a3", byOwner: true)
        fx.vm.receiveTowerFeed(removing("a3", from: feed))
        await fx.vm.refresh()

        XCTAssertEqual(fx.vm.selectedEntryID, "a3", "the selection stays")
        XCTAssertTrue(fx.vm.selectedCardGone)
        XCTAssertEqual(fx.vm.cardCrumbs, ["Gone"])
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertNoThrow(try sut.find(text: "This card is gone"))
        XCTAssertNoThrow(try sut.find(text: "It was handled on another device or closed by its automation."))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(text: "Save “Weekly mail roundup”"))
        XCTAssertThrowsError(try sut.find(button: "Show List"), "the list is on screen")
    }

    /// The same with the list hidden: the pane offers Show List.
    func testCardGoneWithListHidden() async throws {
        let feed = try InboxListFeeds.mockup()
        let fx = try await serving(feed)
        await fx.vm.selectListEntry("a3", byOwner: true)
        fx.vm.listPanelHidden = true
        fx.vm.receiveTowerFeed(removing("a3", from: feed))
        await fx.vm.refresh()

        let sut = try actionsView(fx.vm).inspect()
        XCTAssertThrowsError(try sut.find(InboxListPanel.self), "the list is hidden")
        XCTAssertNoThrow(try sut.find(text: "This card is gone"))
        XCTAssertNoThrow(try sut.find(text: "The list is hidden."))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(viewWithAccessibilityLabel: "Show List Panel"))
        try sut.find(button: "Show List").tap()
        XCTAssertFalse(fx.vm.listPanelHidden)
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(InboxListPanel.self))
    }

    /// Review Focus 4: a row closed elsewhere before any pick of the owner
    /// never leaves an empty selection; a thread row the owner picked and
    /// that is closed elsewhere shows "This card is gone" and stays; one
    /// this Mac's own press closed opens the next row.
    func testExplodedRowGoneKeepsSelection() async throws {
        let approval = try InboxListFeeds.approval("a1", title: "Create target")
        let threads = try InboxListFeeds.threads(n: 3)
        let fx = try await serving(InboxListFeeds.feed(cards: [approval, threads]))
        XCTAssertEqual(fx.vm.selectedEntryID, "a1", "the automatic selection")
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [threads]))
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:1", "the next waiting row, never an empty selection")
        XCTAssertFalse(fx.vm.selectedCardGone)

        await fx.vm.selectListEntry("o7#inbox_item:2", byOwner: true)
        var closed = threads
        closed.refFacts[1].open = false
        closed.waiting = 2
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [closed]))
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:2", "the selection does not jump")
        XCTAssertTrue(fx.vm.selectedCardGone)
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(text: "This card is gone"))

        // This Mac's own Done on the owner's row: the next row opens.
        await fx.vm.selectListEntry("o7#inbox_item:3", byOwner: true)
        await fx.vm.pressThread("o7#inbox_item:3", verb: .resolve)
        var done = closed
        done.refFacts[2].open = false
        done.waiting = 1
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [done]))
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:1")
        XCTAssertFalse(fx.vm.selectedCardGone)
    }

    // MARK: - A legacy list card (P6)

    /// Track my threads opens in the card pane as its list of tracks; a
    /// track opens inside it with "‹ Track my threads", which goes back.
    func testLegacyTracksCardShowsItsItems() async throws {
        let fx = try await following("desktop_kinds_two_tracks_with_updates")
        await fx.vm.selectListEntry("tracks", byOwner: true)
        XCTAssertEqual(fx.vm.legacyList, .tracks)
        let items = fx.vm.sections.flatMap(\.items)
        XCTAssertEqual(items.count, 2)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(text: "Track my threads"))
        let pane = try sut.find(viewWithAccessibilityIdentifier: InboxLegacyListPane<EmptyView>.identifier)
        XCTAssertEqual(try pane.findAll(InboxListRow.self).count, 2, "the card's items, in the pane")
        XCTAssertThrowsError(try pane.find(text: "Select a card"), "no reading pane beside the list")

        await fx.vm.select(items[0].id)
        let opened = try actionsView(fx.vm).inspect()
            .find(viewWithAccessibilityIdentifier: InboxLegacyListPane<EmptyView>.identifier)
        XCTAssertThrowsError(try opened.find(InboxListRow.self), "the item opens in place of the list")
        try opened.find(button: "‹ Track my threads").tap()
        await waitUntil { fx.vm.selection == nil }
        XCTAssertNil(fx.vm.selection)
        XCTAssertEqual(fx.vm.legacyList, .tracks, "back on the card's list")
    }

    // MARK: - Task 6 carry: a failed approval's offer

    /// The pane offers a failed approval exactly what its list row's step
    /// says: Retry where the row says Retry, never on a connector call.
    func testFailedApprovalPaneOffersWhatItsRowSays() async throws {
        let fx = try await following("desktop_rows_action_kinds")
        for row in fx.vm.listEntries where fx.vm.feedCard(row.cardID)?.approval?.status == "failed" {
            await fx.vm.selectListEntry(row.id, byOwner: true)
            let id = try XCTUnwrap(Int64(row.cardID.dropFirst()))
            XCTAssertEqual(fx.vm.paneOffersRetry(id), row.nextStep == "Retry", row.id)
            let card = try actionsView(fx.vm).inspect().find(MacAgentActionCard.self).actualView()
            XCTAssertEqual(card.offersRetry, row.nextStep == "Retry", row.id)
        }
        XCTAssertTrue(fx.vm.paneOffersRetry(2), "a failed create_target retries")
        XCTAssertFalse(fx.vm.paneOffersRetry(7), "a failed connector call never retries")
    }
}
