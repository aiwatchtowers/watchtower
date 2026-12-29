import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// "Folded by your rules" in the Mac's Inbox (quiet start spec §1.4,
/// INBOX-10): the last group, closed; its rows open their message, whose
/// buttons work; **Show 200 More** until every folded item is here.
@MainActor
final class InboxFoldedPanelTests: XCTestCase {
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
    }

    /// A view model on a tower serving `feed`, `messages` real `inbox_items`
    /// (ids 1...messages) behind the folded rows.
    private func fixture(_ feed: Feed, messages: Int = 0) async throws -> Fixture {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        try await pool.write { db in
            for index in 0..<messages {
                try TestDatabase.insertInboxItem(db, messageTS: "17000000\(index).000100", snippet: "Build \(index + 1) is green")
            }
        }
        let suite = "InboxFoldedPanelTests.\(UUID().uuidString)"
        suites.append(suite)
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return Fixture(vm: vm, tower: tower)
    }

    private func panel(_ vm: ActionStripViewModel) -> InboxListPanel {
        InboxListPanel(vm: vm, now: InboxListFeeds.now)
    }

    private func inbox(_ vm: ActionStripViewModel) -> ActionStripActionsView {
        ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
    }

    /// The texts the panel draws, top to bottom.
    private func texts(_ vm: ActionStripViewModel) throws -> [String] {
        try panel(vm).inspect().findAll(ViewType.Text.self).compactMap { try? $0.string() }
    }

    // MARK: - The group

    func testFoldedGroupIsLastAndClosed() async throws {
        let fx = try await fixture(try InboxListFeeds.withFolded(rows: 2, total: 2))
        XCTAssertFalse(fx.vm.foldedOpen)
        let closed = try texts(fx.vm)
        XCTAssertEqual(closed.last, "Folded by your rules · 2", "after Earlier, nothing below it")
        XCTAssertFalse(closed.contains("Colleague 1 in #release"))
        XCTAssertTrue(closed.contains("Waiting for you (1)"), "folded items are not counted as waiting")
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:900", "entering never selects a folded row")
        XCTAssertFalse(fx.vm.shownListEntries.contains { $0.cardID == "legacy:folded" }, "↑/↓ skip closed rows")

        try panel(fx.vm).inspect().find(button: "Folded by your rules · 2").tap()
        XCTAssertTrue(fx.vm.foldedOpen)
        let open = try texts(fx.vm)
        XCTAssertTrue(open.contains("Colleague 1 in #release"))
        XCTAssertTrue(open.contains("Thread replies in #release"), "the rule's label is the second line")
        XCTAssertEqual(fx.vm.shownListEntries.suffix(2).map(\.id), ["legacy:folded#inbox_item:1", "legacy:folded#inbox_item:2"])
        XCTAssertFalse(fx.vm.selectionInOlderFold)

        await fx.vm.selectListEntry("legacy:folded#inbox_item:2", byOwner: true)
        try panel(fx.vm).inspect().find(button: "Folded by your rules · 2").tap()
        XCTAssertFalse(fx.vm.foldedOpen)
        XCTAssertEqual(fx.vm.selectedEntryID, "o7#inbox_item:900", "a selection is never hidden in the closed group")
    }

    func testOnlyFoldedItemsIsNotNothing() async throws {
        var feed = try InboxListFeeds.withFolded(rows: 1, total: 1)
        feed.cards = feed.cards.filter { $0.group == .folded }
        let fx = try await fixture(feed)
        XCTAssertEqual(try texts(fx.vm).suffix(1), ["Folded by your rules · 1"])
        XCTAssertThrowsError(try panel(fx.vm).inspect().find(text: "Nothing here"))
        XCTAssertNil(fx.vm.selectedEntryID)
    }

    func testNoFoldedGroupBeforeTheSetupOrUnderAnotherFilter() async throws {
        let new = try await fixture(try InboxListFeeds.withFolded(rows: 2, total: 2, state: "new"))
        XCTAssertFalse(try texts(new.vm).contains { $0.hasPrefix("Folded by") })

        let fx = try await fixture(try InboxListFeeds.withFolded(rows: 2, total: 2))
        for filter in [InboxListFilter.needsApproval, .waitingForMe] {
            fx.vm.setListFilter(filter)
            XCTAssertFalse(try texts(fx.vm).contains { $0.hasPrefix("Folded by") }, "\(filter)")
        }
    }

    /// The last folded item left: the group goes, and one that comes back is closed.
    func testGroupComesBackClosed() async throws {
        let feed = try InboxListFeeds.withFolded(rows: 1, total: 1)
        let fx = try await fixture(feed)
        fx.vm.toggleFolded()
        var none = feed
        none.cards.removeAll { $0.group == .folded }
        none.folded = nil
        fx.vm.receiveTowerFeed(none)
        XCTAssertFalse(fx.vm.foldedOpen)
        fx.vm.receiveTowerFeed(feed)
        XCTAssertFalse(fx.vm.foldedOpen)
    }

    // MARK: - Show 200 More

    func testShowMoreRaisesTheLimitUntilAllAreShown() async throws {
        let fx = try await fixture(try InboxListFeeds.withFolded(rows: 200, total: 450))
        XCTAssertNil(fx.tower.feedRequests.last?.foldedLimit, "Go's own 200 until asked")
        fx.vm.toggleFolded()
        for (asked, served) in [(400, 400), (600, 450)] {
            fx.tower.feedOverride = try InboxListFeeds.withFolded(rows: served, total: 450)
            try panel(fx.vm).inspect().find(button: "Show 200 More").tap()
            // Pressed again before the answer: the same number.
            fx.vm.showMoreFolded()
            await fx.vm.feedLoader?.pendingRead?.value
            // The fixture's loader lists nothing by itself (`follow`).
            fx.vm.receiveTowerFeed(try XCTUnwrap(fx.vm.feedLoader?.feed))
            XCTAssertEqual(fx.tower.feedRequests.last?.foldedLimit, asked)
            XCTAssertEqual(fx.vm.listModel?.folded?.entries.count, served)
            XCTAssertTrue(fx.vm.foldedOpen, "a longer list stays open")
        }
        XCTAssertThrowsError(try panel(fx.vm).inspect().find(button: "Show 200 More"), "all are here")
        // Every later read keeps the number, so the rows do not leave by themselves.
        fx.vm.feedLoader?.reload()
        await fx.vm.feedLoader?.pendingRead?.value
        XCTAssertEqual(fx.tower.feedRequests.last?.foldedLimit, 600)
    }

    func testNoShowMoreWhenAllAreHere() async throws {
        let fx = try await fixture(try InboxListFeeds.withFolded(rows: 3, total: 3))
        fx.vm.toggleFolded()
        XCTAssertThrowsError(try panel(fx.vm).inspect().find(button: "Show 200 More"))
        fx.vm.showMoreFolded()
        XCTAssertNil(fx.vm.foldedLimit)
    }

    // MARK: - A folded row's message

    func testFoldedRowOpensItsMessage() async throws {
        let fx = try await fixture(try InboxListFeeds.withFolded(rows: 2, total: 2), messages: 2)
        await fx.vm.selectListEntry("legacy:folded#inbox_item:2", byOwner: true)
        XCTAssertEqual(fx.vm.selection, .message(2))
        XCTAssertNil(fx.vm.legacyList, "the message alone, not the Messages list")
        let pane = try inbox(fx.vm).inspect().find(InboxMessagePane.self)
        XCTAssertEqual(try pane.actualView().row.item.id, 2)
        XCTAssertEqual(try inbox(fx.vm).inspect().findAll(InboxStripButton.self).count, 0,
                       "the message has its own buttons; the status bar repeats none")

        // The next feed keeps it on screen.
        fx.vm.receiveTowerFeed(try InboxListFeeds.withFolded(rows: 2, total: 2))
        await fx.vm.refresh()
        XCTAssertEqual(fx.vm.selection, .message(2))
        XCTAssertNoThrow(try inbox(fx.vm).inspect().find(InboxMessagePane.self))
    }

    /// Done, Hide and Snooze on a folded message act on it (spec §1.4).
    func testFoldedMessageButtonsAct() async throws {
        let presses: [(verb: RefVerb, press: (InboxMessagePane) -> Void)] = [
            (.resolve, { $0.onDone() }), (.dismiss, { $0.onHide() }), (.snooze, { $0.onSnooze("1d") })
        ]
        for (verb, press) in presses {
            let fx = try await fixture(try InboxListFeeds.withFolded(rows: 2, total: 2), messages: 2)
            await fx.vm.selectListEntry("legacy:folded#inbox_item:2", byOwner: true)
            press(try inbox(fx.vm).inspect().find(InboxMessagePane.self).actualView())
            for _ in 0..<20000 where !fx.tower.acts.contains(where: { $0.params.refVerb == verb }) { await Task.yield() }
            let act = try XCTUnwrap(fx.tower.acts.last { $0.params.refVerb == verb })
            XCTAssertEqual(act.verb, .ref)
            XCTAssertEqual(act.params.refKind, .inboxItem)
            XCTAssertEqual(act.params.refID, 2)
        }
    }
}
