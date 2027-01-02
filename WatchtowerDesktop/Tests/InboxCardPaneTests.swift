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

        // Fix round 1 ruling: an approval's decision is its card body's
        // (draft-aware), so the bar has Discuss in Chat only, for every approval.
        let go = try await following("desktop_rows_action_kinds")
        for row in go.vm.listEntries {
            await go.vm.selectListEntry(row.id, byOwner: true)
            let bar = try actionsView(go.vm).inspect().find(InboxCardStatusBar.self)
            XCTAssertEqual(try stripTitles(bar), ["Discuss in Chat"], row.id)
        }
    }

    /// A Slack send whose draft the owner edited in the card body is
    /// approved through the body, with the edit as its patch; the bar
    /// offers no Approve that would skip it.
    func testSlackEditedDraftApprovesThroughTheBody() async throws {
        let fx = try await following("desktop_rows_action_kinds")
        await fx.vm.selectListEntry("a9", byOwner: true)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertFalse(try stripTitles(sut.find(InboxCardStatusBar.self)).contains("Approve"))
        let record = try XCTUnwrap(fx.vm.actionRows.first { $0.id == 9 })
        XCTAssertEqual(record.tool, "send_slack_message")
        let card = try sut.find(MacAgentActionCard.self).actualView()
        let patch = #"{"text":"edited reply"}"#
        card.services.decide(record, .approve(patch: patch))
        await waitUntil { fx.tower.acts.contains { $0.verb == .approval } }
        let act = try XCTUnwrap(fx.tower.acts.last { $0.verb == .approval })
        XCTAssertEqual(act.target, "a9")
        XCTAssertEqual(act.params.approvalVerb, .approve)
        let sent = try XCTUnwrap(act.params.patch).data
        let text = try XCTUnwrap(String(bytes: sent, encoding: .utf8))
        XCTAssertTrue(text.contains("edited reply"), "the edit is the patch: \(text)")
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
        XCTAssertEqual(fx.vm.previousBriefDay?.label, "‹ Fri 14")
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
        XCTAssertEqual(fx.vm.cardCrumbs, ["Daily brief", "History", "Last 30 days"], "older days exist")
        let list = try actionsView(fx.vm).inspect().find(InboxBriefHistoryList.self)
        XCTAssertEqual(try list.findAll(InboxBriefHistoryRow.self).count, 30)
        XCTAssertNoThrow(try list.find(text: "PAST DAYS"))
        try list.find(button: "Older…").tap()
        await waitUntil { fx.tower.feedRequests.last?.historyBefore != nil }
        XCTAssertEqual(fx.tower.feedRequests.last?.historyBefore, "2025-10-17", "the oldest day listed")
        let titles = try list.findAll(InboxBriefHistoryRow.self).map { try $0.actualView().day.date }
        XCTAssertEqual(titles.first, "2025-11-15", "newest first")
    }

    /// "‹ previous day" past the loaded page: the page before the day on
    /// screen is read (`history_before`), and its newest earlier day opens.
    func testPreviousDayReadsThePageBeforeIt() async throws {
        var brief = try InboxListFeeds.brief(history: 0)
        brief.legacy?.history = [
            BriefDay(date: "2025-11-15", stamp: "", unread: false, title: "Your day"),
            BriefDay(date: "2025-11-14", stamp: "", unread: false, title: "Your day")
        ]
        brief.legacy?.historyMore = true
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        var older = brief
        older.legacy?.history = [
            BriefDay(date: "2025-11-13", stamp: "", unread: false, title: "Your day"),
            BriefDay(date: "2025-11-12", stamp: "", unread: false, title: "Your day")
        ]
        older.legacy?.historyMore = false
        fx.tower.historyFeed = InboxListFeeds.feed(cards: [older])
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        XCTAssertEqual(fx.vm.previousBriefDay, .known(try XCTUnwrap(brief.legacy?.history.first)))

        await fx.vm.openHistoryDay("2025-11-14")
        XCTAssertEqual(fx.vm.previousBriefDay, .older, "the page has no earlier day, Go has")
        XCTAssertEqual(fx.vm.previousBriefDay?.label, "‹ Previous Day")
        // The page read fails: it says so, with Retry, never nothing at all.
        fx.tower.feedRefusal = "The database is busy."
        await fx.vm.openPreviousDay()
        XCTAssertEqual(fx.vm.dayReadFailure, "The database is busy.")
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(text: "Couldn't read this day."))
        fx.tower.feedRefusal = nil
        await fx.vm.retryDayRead() // the failure view's Retry
        XCTAssertNil(fx.vm.dayReadFailure)
        XCTAssertTrue(fx.tower.feedRequests.contains { $0.historyBefore == "2025-11-14" }, "the page before the day shown")
        XCTAssertEqual(fx.vm.openDay, "2025-11-13", "its newest earlier day")
        XCTAssertEqual(fx.tower.feedRequests.last?.day, "2025-11-13")
    }

    /// A failed "‹ Previous Day" page read is cleared by a later read of that page that lands (the watch's).
    func testPreviousDayPageFailureClearsOnALaterRead() async throws {
        var brief = try InboxListFeeds.brief(history: 0)
        brief.legacy?.history = [BriefDay(date: "2025-11-15", stamp: "", unread: false, title: "Your day")]
        brief.legacy?.historyMore = true
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        await fx.vm.openHistoryDay("2025-11-15")
        fx.tower.feedRefusal = "The database is busy."
        await fx.vm.openPreviousDay()
        XCTAssertEqual(fx.vm.dayReadFailure, "The database is busy.")
        fx.tower.feedRefusal = nil
        let loader = try XCTUnwrap(fx.vm.feedLoader)
        loader.reload()
        while let read = loader.pendingRead { await read.value }
        fx.vm.receiveTowerFeed(try XCTUnwrap(loader.feed))
        XCTAssertEqual(fx.tower.feedRequests.last?.historyBefore, "2025-11-15", "the page's read")
        XCTAssertNil(fx.vm.dayReadFailure)
    }

    /// History lists while its day is open: that day's own card is kept out of the list.
    func testOpenHistoryDayIsNotAListRow() async throws {
        var brief = try InboxListFeeds.brief(history: 0)
        brief.legacy?.history = [BriefDay(date: "2025-11-14", stamp: "", unread: false, title: "Your day")]
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        var past = brief
        past.id = "brief-2025-11-14"
        past.group = .earlier
        fx.tower.dayFeed = InboxListFeeds.feed(cards: [brief, past])
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        await fx.vm.openHistoryDay("2025-11-14")
        XCTAssertEqual(fx.vm.shownBriefDay?.id, "brief-2025-11-14", "the day is on screen")
        XCTAssertFalse(fx.vm.listEntries.contains { $0.cardID == "brief-2025-11-14" }, "not a row of its own")
        XCTAssertEqual(fx.vm.selectedEntryID, brief.id)
    }

    // MARK: - Gone

    /// The owner's card leaves the feed (done on the phone): "This card
    /// is no longer in the Inbox", and the selection does not jump.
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
        XCTAssertNoThrow(try sut.find(text: "This card is no longer in the Inbox"))
        XCTAssertThrowsError(try sut.find(text: "It was handled on another device or closed by its automation."))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(text: "Save “Weekly mail roundup”"))
        XCTAssertThrowsError(try sut.find(button: "Show List"), "the list is on screen")
    }

    /// C144: the Inbox was cleared under an open card, with every other
    /// card of the feed: the same line, the selection stays and nothing
    /// else opens. What comes later does not take the selection either.
    func testOpenCardGoneAfterFreshStart() async throws {
        let feed = try InboxListFeeds.mockup()
        for id in ["o105", "a3"] {
            let fx = try await serving(feed)
            await fx.vm.selectListEntry(id, byOwner: true)
            XCTAssertFalse(fx.vm.selectedCardGone, id)
            fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
            await fx.vm.refresh()

            for cards in [[], [try InboxListFeeds.artifact("o900", title: "New card", unread: true)]] {
                fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: cards))
                await fx.vm.refresh()
                XCTAssertEqual(fx.vm.selectedEntryID, id, "the selection stays")
                XCTAssertTrue(fx.vm.selectedCardGone, id)
                let gone = try actionsView(fx.vm).inspect().find(viewWithAccessibilityIdentifier: "inbox.cardGone")
                let words = gone.findAll(ViewType.Text.self).compactMap { try? $0.string() }
                XCTAssertEqual(words, ["This card is no longer in the Inbox"], "one line, no guess at the reason")
            }
        }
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
        XCTAssertNoThrow(try sut.find(text: "This card is no longer in the Inbox"))
        XCTAssertNoThrow(try sut.find(text: "The list is hidden."))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(viewWithAccessibilityLabel: "Show List Panel"))
        try sut.find(button: "Show List").tap()
        XCTAssertFalse(fx.vm.listPanelHidden)
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(InboxListPanel.self))
    }

    /// Review Focus 4: a row closed elsewhere before any pick of the owner
    /// never leaves an empty selection; a thread row the owner picked and
    /// that is closed elsewhere shows the gone line and stays; one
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
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(text: "This card is no longer in the Inbox"))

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

    /// Fix round 1: a card only filtered away is never "gone".
    /// - The owner's pick of a row another filter lists switches to that filter.
    /// - A card moved to another folder elsewhere stays selected under a filter that lists it.
    /// - This Mac's own move opens the next row.
    func testFilteredAwayCardIsNotGone() async throws {
        let fx = try await serving(try InboxListFeeds.mockup())
        fx.vm.setListFilter(.needsApproval)
        await fx.vm.selectListEntry("o105", byOwner: true)
        XCTAssertEqual(fx.vm.listFilter, .all, "the filter that lists it")
        XCTAssertEqual(fx.vm.selectedEntryID, "o105")
        XCTAssertFalse(fx.vm.selectedCardGone)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertThrowsError(try sut.find(text: "This card is no longer in the Inbox"))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(text: "Digest 5"))

        // Moved by another hand from the folder the list shows.
        let inFolder = try InboxListFeeds.artifact("o5", folder: 10, automation: 7, title: "Release status", unread: true)
        let other = try await serving(InboxListFeeds.feed(cards: [inFolder]))
        other.vm.setListFilter(.folder(10))
        await other.vm.selectListEntry("o5", byOwner: true)
        var moved = inFolder
        moved.folderID = 1
        moved.group = .today
        other.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [moved]))
        await other.vm.refresh()
        // A feed never changes the owner's filter: the card stays in the
        // pane, no row is highlighted, and nothing reads "gone".
        XCTAssertEqual(other.vm.listFilter, .folder(10), "the owner's filter stays")
        XCTAssertEqual(other.vm.selectedEntryID, "o5", "the selection stays")
        XCTAssertNil(other.vm.selectedListEntry, "no row of this filter is highlighted")
        XCTAssertEqual(other.vm.paneEntry?.cardID, "o5")
        XCTAssertEqual(other.vm.selectedCard?.id, "o5", "the pane keeps the card")
        XCTAssertFalse(other.vm.selectedCardGone)
        let pane = try actionsView(other.vm).inspect()
        XCTAssertThrowsError(try pane.find(text: "This card is no longer in the Inbox"))
        XCTAssertNoThrow(try pane.find(InboxCardHeader.self).find(text: "Release status"))
    }

    /// The owner's pick of a legacy card another filter lists: the filter
    /// switches and the legacy pane shows, and the next read keeps it.
    func testPickedLegacyCardFromAnotherFilterShowsItsList() async throws {
        let fx = try await serving(try InboxListFeeds.mockup())
        fx.vm.setListFilter(.needsApproval)
        await fx.vm.selectListEntry("ideas", byOwner: true)
        await fx.vm.refresh()
        fx.vm.autoSelect()
        XCTAssertEqual(fx.vm.listFilter, .all)
        XCTAssertEqual(fx.vm.legacyList, .ideas, "the automatic selection leaves the shown card alone")
        XCTAssertNoThrow(try actionsView(fx.vm).inspect()
            .find(viewWithAccessibilityIdentifier: InboxLegacyListPane<EmptyView>.identifier))
    }

    /// A thread row the pane shows from another filter (`paneEntry`, after
    /// a feed took it out of this one) still acts: Done in the bar sends its
    /// ref, and its busy state and failure follow it.
    func testPaneEntryThreadPressActs() async throws {
        var threads = try InboxListFeeds.threads(n: 2)
        threads.folderID = 10
        let fx = try await serving(InboxListFeeds.feed(cards: [threads]))
        // Thread 1's record (inbox item 1), so a failure stays on its row.
        try await fx.vm.databasePool.write { db in try TestDatabase.insertInboxItem(db) }
        await fx.vm.refresh()
        fx.vm.setListFilter(.folder(10))
        let id = "o7#inbox_item:1"
        await fx.vm.selectListEntry(id, byOwner: true)
        var moved = threads
        moved.folderID = 1
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [moved]))
        await fx.vm.refresh()
        XCTAssertNil(fx.vm.selectedListEntry, "out of this filter")
        XCTAssertEqual(fx.vm.paneEntry?.id, id, "the pane keeps it")
        XCTAssertEqual(fx.vm.entry(id)?.id, id)

        let (gate, open) = AsyncStream<Void>.makeStream()
        fx.tower.actGate = { for await _ in gate { break } }
        fx.tower.actRefusal = "Couldn't mark it done: the database is busy."
        let bar = try actionsView(fx.vm).inspect().find(InboxCardStatusBar.self)
        try tapStrip("Done", in: bar)
        await waitUntil { fx.vm.isWritingEntry(id) }
        XCTAssertTrue(fx.vm.isWritingEntry(id), "busy while the press runs")
        open.yield()
        open.finish()
        await waitUntil { !fx.vm.isWritingEntry(id) && fx.vm.entryFailure(id) != nil }
        let act = try XCTUnwrap(fx.tower.acts.last)
        XCTAssertEqual(act.verb, .ref)
        XCTAssertEqual(act.params.refID, 1)
        XCTAssertEqual(act.params.refVerb, .resolve)
        XCTAssertEqual(fx.vm.entryFailure(id), "Couldn't mark it done: the database is busy.")
        XCTAssertFalse(fx.vm.pressedEntryIDs.contains(id), "a failed press is not this Mac's close")
    }

    /// Fix round 4: this Mac's own press that landed opens the next waiting
    /// row even when another filter still lists the card (approved in All,
    /// it settles into Needs approval only): the pane is never stranded on it.
    func testOwnApproveInAllOpensTheNextRowThoughNeedsApprovalKeepsIt() async throws {
        let fx = try await following("desktop_rows_action_kinds")
        XCTAssertEqual(fx.vm.listFilter, .all)
        await fx.vm.selectListEntry("a1", byOwner: true)
        let digest = try XCTUnwrap(fx.vm.feedCard("a1")?.approval?.argsSHA256)
        await fx.vm.approve(1, digest: digest)
        XCTAssertTrue(fx.tower.acts.contains { $0.target == "a1" && $0.params.approvalVerb == .approve })
        XCTAssertTrue(fx.vm.pressedEntryIDs.contains("a1"), "the press landed")
        var feed = try XCTUnwrap(fx.vm.towerFeed)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == "a1" })
        feed.cards[index].approval?.status = "applied"
        feed.cards[index].waiting = 0
        feed.cards[index].group = .earlier
        fx.vm.receiveTowerFeed(feed)
        await fx.vm.refresh()
        XCTAssertNotNil(fx.vm.filterListing("a1"), "Needs approval still lists it")
        // Every row of this case is older: the next waiting row is the open Older fold's first.
        let next = try XCTUnwrap(fx.vm.shownListEntries.first?.id)
        XCTAssertEqual(fx.vm.selectedEntryID, next, "the next waiting row")
        XCTAssertNotEqual(fx.vm.paneEntry?.id, "a1", "not stranded on the approved card")
        XCTAssertFalse(fx.vm.selectedCardGone)
    }

    /// The feed that settles an approval can land before the act's answer:
    /// the selection stays the owner's meanwhile, and once the press answers
    /// (`approve` reads again after the decision) the next waiting row opens.
    func testOwnApproveWhoseFeedLandsFirstStillOpensTheNextRow() async throws {
        let fx = try await following("desktop_rows_action_kinds")
        await fx.vm.selectListEntry("a1", byOwner: true)
        let digest = try XCTUnwrap(fx.vm.feedCard("a1")?.approval?.argsSHA256)
        let (gate, open) = AsyncStream<Void>.makeStream()
        fx.tower.actGate = { for await _ in gate { break } }
        let approve = Task { await fx.vm.approve(1, digest: digest) }
        await waitUntil { fx.tower.acts.contains { $0.target == "a1" } }
        var feed = try XCTUnwrap(fx.vm.towerFeed)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == "a1" })
        feed.cards[index].approval?.status = "applied"
        feed.cards[index].waiting = 0
        feed.cards[index].group = .earlier
        fx.vm.receiveTowerFeed(feed)
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selectedEntryID, "a1", "still the owner's while the press is on its way")
        open.yield()
        open.finish()
        await approve.value
        // Every row of this case is older: the next waiting row is the open Older fold's first.
        let next = try XCTUnwrap(fx.vm.shownListEntries.first?.id)
        XCTAssertEqual(fx.vm.selectedEntryID, next, "the next waiting row")
        XCTAssertNotEqual(fx.vm.paneEntry?.id, "a1", "not stranded on the approved card")
    }

    /// The same for Done on a waiting output of an owner folder, seen in All.
    func testOwnDoneOnAFolderOutputInAllOpensTheNextRow() async throws {
        let output = try InboxListFeeds.artifact("o5", folder: 10, automation: 7, title: "Release status",
                                                 unread: true, waiting: 1, group: .waiting)
        let other = try InboxListFeeds.artifact("o6", automation: 8, title: "Mail", unread: true,
                                                waiting: 1, group: .waiting)
        let fx = try await serving(InboxListFeeds.feed(cards: [output, other]))
        XCTAssertEqual(fx.vm.listFilter, .all)
        await fx.vm.selectListEntry("o5", byOwner: true)
        await fx.vm.markOutputDone(5, contentHash: output.contentHash)
        XCTAssertEqual(fx.tower.acts.last?.verb, .done)
        XCTAssertTrue(fx.vm.pressedEntryIDs.contains("o5"))
        var read = output
        read.waiting = 0
        read.group = .earlier
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [read, other]))
        await fx.vm.refresh()
        XCTAssertNotNil(fx.vm.filterListing("o5"), "its folder still lists it")
        XCTAssertEqual(fx.vm.selectedEntryID, "o6", "the next waiting row")
        XCTAssertFalse(fx.vm.selectedCardGone)
    }

    /// The gone pane's title never goes blank, even when the owner picks the gone row again.
    func testGoneTitleStaysWhenTheGoneRowIsPickedAgain() async throws {
        let feed = try InboxListFeeds.mockup()
        let fx = try await serving(feed)
        await fx.vm.selectListEntry("a3", byOwner: true)
        fx.vm.receiveTowerFeed(removing("a3", from: feed))
        await fx.vm.refresh()
        await fx.vm.selectListEntry("a3", byOwner: true)
        XCTAssertTrue(fx.vm.selectedCardGone)
        XCTAssertEqual(fx.vm.lastSelectedEntry?.title, "Save “Weekly mail roundup”")
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(InboxCardHeader.self).find(text: "Save “Weekly mail roundup”"))
    }

    /// This Mac's own Move Automation to Folder on the selected card, in a
    /// folder filter: no gone copy; the next row opens.
    func testOwnMoveInAFolderFilterIsNotGone() async throws {
        let first = try InboxListFeeds.artifact("o5", folder: 10, automation: 7, title: "Release status", unread: true)
        let second = try InboxListFeeds.artifact("o6", folder: 10, automation: 8, title: "Release notes", unread: true)
        // `route --json`'s answer (the keys `AppStateInboxArtifactMenuTests` pins).
        let route = Data((#"{"revision":2,"automation_id":7,"created":false,"folder":{"id":1,"kind":"root","#
            + #""slug":"inbox","title":"Inbox","icon":"","parent_id":null,"position":0,"hidden":false,"#
            + #""automation_ids":[7]}}"#).utf8)
        let fx = try await serving(InboxListFeeds.feed(cards: [first, second]), runner: FakeCLIRunner(stdout: route))
        fx.vm.setListFilter(.folder(10))
        await fx.vm.selectListEntry("o5", byOwner: true)
        await fx.vm.moveCard("o5", to: 1)
        XCTAssertNil(fx.vm.lastError, "the route landed")
        XCTAssertTrue(fx.runner.invocations.contains { $0.contains("route") })
        var moved = first
        moved.folderID = 1
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [moved, second]))
        await fx.vm.refresh()
        XCTAssertFalse(fx.vm.selectedCardGone)
        XCTAssertThrowsError(try actionsView(fx.vm).inspect().find(text: "This card is no longer in the Inbox"))
        XCTAssertEqual(fx.vm.listFilter, .folder(10), "the owner's filter stays")
        XCTAssertNotEqual(fx.vm.selectedEntryID, "o5", "the move was this Mac's: the automatic selection takes over")
    }

    /// The press marker is the row pressed, not the selection, and a
    /// failed press takes it back: either way a row closed elsewhere is gone.
    func testPressMarksThePressedRowAndAFailureClearsIt() async throws {
        let threads = try InboxListFeeds.threads(n: 3)
        let fx = try await serving(InboxListFeeds.feed(cards: [threads]))
        await fx.vm.selectListEntry("o7#inbox_item:1", byOwner: true)
        await fx.vm.pressThread("o7#inbox_item:2", verb: .resolve)
        XCTAssertEqual(fx.vm.pressedEntryIDs, ["o7#inbox_item:2"], "the row pressed, not the one selected")
        var closed = threads
        closed.refFacts[0].open = false
        closed.waiting = 2
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [closed]))
        await fx.vm.refresh()
        XCTAssertTrue(fx.vm.selectedCardGone, "row 1 left by another hand")

        await fx.vm.selectListEntry("o7#inbox_item:3", byOwner: true)
        fx.tower.actRefusal = "Couldn't mark it done: the database is busy."
        await fx.vm.pressThread("o7#inbox_item:3", verb: .resolve)
        XCTAssertFalse(fx.vm.pressedEntryIDs.contains("o7#inbox_item:3"), "a failed press is not this Mac's close")
        closed.refFacts[2].open = false
        closed.waiting = 1
        fx.vm.receiveTowerFeed(InboxListFeeds.feed(cards: [closed]))
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:3")
        XCTAssertTrue(fx.vm.selectedCardGone)
    }

    /// Reply… from the Automation segment shows the card, where its composer is.
    func testReplyMovesToTheCardSegment() async throws {
        let fx = try await serving(InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 2)]))
        await fx.vm.selectListEntry("o7#inbox_item:1", byOwner: true)
        fx.vm.cardSegment = .automation
        XCTAssertEqual(fx.vm.shownSegment, .automation)
        fx.vm.startReply(1)
        XCTAssertEqual(fx.vm.shownSegment, .card)
    }

    /// Discuss in Chat on an artifact discusses its output, even with an action ref.
    func testDiscussOnAnArtifactNamesItsOutput() throws {
        let card = try InboxListFeeds.artifact("o12", refs: [InboxListFeeds.ref(.action, 4)])
        let entry = try XCTUnwrap(InboxListModel(
            feed: InboxListFeeds.feed(cards: [card]), filter: .all, platform: .mac, hidden: InboxHiddenRows(),
            now: InboxListFeeds.now).groups.flatMap(\.entries).first)
        guard case let .chat(subject, _) = InboxRowActions.discuss(card, entry: entry) else {
            return XCTFail("a chat")
        }
        XCTAssertEqual(subject.selection, .output(12))
    }

    // MARK: - A legacy list card (P6)

    /// Idea finder's list holds the ideas awaiting a verdict under the
    /// Inbox's own "Waiting for you", not the old "Needs your decision".
    func testLegacyIdeasWaitUnderWaitingForYou() async throws {
        let fx = try await following("desktop_kinds_track_and_idea")
        await fx.vm.selectListEntry("ideas", byOwner: true)
        XCTAssertEqual(fx.vm.legacyList, .ideas)
        XCTAssertEqual(fx.vm.sections.first?.title, "Waiting for you")
        XCTAssertFalse(fx.vm.sections.contains { $0.title == "Needs your decision" })
    }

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
