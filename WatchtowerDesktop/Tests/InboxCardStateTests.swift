import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The card pane's states (Inbox redesign Task 10, spec failure table):
/// a History day deleted meanwhile, the header's ⋯ (Move Automation to
/// Folder ▸ with sub-project B's conflict copy), and a press on a card that
/// changed since it was drawn (STRIP-02's refusal, its words Go's).
@MainActor
final class InboxCardStateTests: XCTestCase {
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

    private func serving(_ feed: Feed, runner: FakeCLIRunner = FakeCLIRunner()) async throws -> Fixture {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let suite = "InboxCardStateTests.\(UUID().uuidString)"
        suites.append(suite)
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner,
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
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

    /// Bounded: a press runs in a task.
    private func waitUntil(_ done: () -> Bool) async {
        for _ in 0..<20000 where !done() { await Task.yield() }
    }

    private func brief() throws -> Card {
        var brief = try InboxListFeeds.brief(history: 0)
        brief.legacy?.history = [
            BriefDay(date: "2025-11-14", stamp: "", unread: false, title: "2 meetings"),
            BriefDay(date: "2025-11-13", stamp: "", unread: false, title: "Your day")
        ]
        return brief
    }

    /// A History day the feed no longer lists (deleted meanwhile) shows
    /// "Nothing for this day."; back returns to the feed's own brief.
    func testDeletedPastDayShowsNothingForThisDay() async throws {
        let brief = try brief()
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        fx.vm.cardSegment = .history
        let history = try actionsView(fx.vm).inspect().find(InboxBriefHistoryList.self)
        try history.find(text: "Fri, Nov 14").find(ViewType.Button.self, relation: .parent).tap()
        await waitUntil { fx.tower.feedRequests.last?.day == "2025-11-14" && !fx.vm.openingDay }

        XCTAssertEqual(fx.vm.shownSegment, .today, "the day opens on Today")
        XCTAssertTrue(fx.vm.historyDayMissing)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertNoThrow(try sut.find(text: "Nothing for this day."))
        try sut.find(button: "Back to Today").tap()
        await waitUntil { fx.vm.openDay == nil && fx.tower.feedRequests.last?.day == nil }

        XCTAssertNil(fx.vm.openDay)
        XCTAssertNil(fx.tower.feedRequests.last?.day, "the feed is read without the day")
        XCTAssertFalse(fx.vm.historyDayMissing)
        XCTAssertThrowsError(try actionsView(fx.vm).inspect().find(text: "Nothing for this day."))
        XCTAssertEqual(fx.vm.selectedEntryID, brief.id, "still the brief")
    }

    /// A History day whose read failed says why, with Retry: never
    /// "Nothing for this day.", which needs an answer for that day.
    func testDayReadFailureIsNotNothingForThisDay() async throws {
        let brief = try brief()
        let fx = try await serving(InboxListFeeds.feed(cards: [brief]))
        await fx.vm.selectListEntry(brief.id, byOwner: true)
        let sentence = "The database is busy."
        fx.tower.feedRefusal = sentence
        await fx.vm.openHistoryDay("2025-11-14")
        XCTAssertEqual(fx.vm.dayReadFailure, sentence)
        XCTAssertFalse(fx.vm.historyDayMissing)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertNoThrow(try sut.find(text: "Couldn't read this day."))
        XCTAssertThrowsError(try sut.find(text: "Nothing for this day."))

        XCTAssertNoThrow(try sut.find(button: "Retry"))
        // A later read of the open day that lands (the watch's) clears the failure.
        fx.tower.feedRefusal = nil
        let loader = try XCTUnwrap(fx.vm.feedLoader)
        loader.reload()
        while let read = loader.pendingRead { await read.value }
        fx.vm.receiveTowerFeed(try XCTUnwrap(loader.feed))
        XCTAssertNil(fx.vm.dayReadFailure, "a read for that day answered")
        XCTAssertEqual(fx.tower.feedRequests.last?.day, "2025-11-14")
        await fx.vm.retryDayRead() // the failure view's Retry still reads it
        XCTAssertNil(fx.vm.dayReadFailure)
        XCTAssertTrue(fx.vm.historyDayMissing, "answered, and the day is not listed")
    }

    /// Learned Rules, Assistant Profile or the cheat sheet in the pane: the
    /// header keeps only the list toggle (no segments, no ⋯).
    func testAuxPaneHeaderHasNoCardControls() async throws {
        let fx = try await serving(try InboxListFeeds.mockup())
        await fx.vm.selectListEntry("brief-2025-11-16", byOwner: true)
        let cardHeader = try actionsView(fx.vm).inspect().find(InboxCardHeader.self)
        XCTAssertNoThrow(try cardHeader.find(KitSegmentedPicker<InboxCardSegment>.self))
        let sut = ActionStripActionsView(
            vm: fx.vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, now: InboxListFeeds.now, aux: .reactionCommands)
        let header = try sut.inspect().find(InboxCardHeader.self)
        XCTAssertThrowsError(try header.find(KitSegmentedPicker<InboxCardSegment>.self))
        XCTAssertThrowsError(try header.find(viewWithAccessibilityLabel: "Card actions"))
        XCTAssertNoThrow(try header.find(viewWithAccessibilityLabel: "Hide List Panel"))
    }

    /// The header's ⋯ holds the row menu's card items: Move Automation to
    /// Folder ▸ routes the automation (Task 9's `moveCard`), never Open.
    func testCardMoreMenuMoveToFolder() async throws {
        let fx = try await serving(try InboxListFeeds.mockup())
        await fx.vm.selectListEntry("o105", byOwner: true)
        let items = InboxCardHeader.menuItems(vm: fx.vm)
        XCTAssertEqual(items.map(\.title), ["Move Automation to Folder", "Done"])
        let move = try XCTUnwrap(items.first)
        XCTAssertEqual(move.children.map(\.title), ["Moves “Weekly mail roundup” and its 9 cards", "Inbox", "Release acme 2.0"])

        let revision = fx.vm.folderMenu.tree.revision
        let header = try actionsView(fx.vm).inspect().find(InboxCardHeader.self)
        try header.find(button: "Release acme 2.0").tap()
        await waitUntil { fx.runner.invocations.contains { $0.contains("route") } }
        XCTAssertEqual(fx.runner.invocations.filter { $0.contains("route") }, [[
            "inbox", "folders", "route", "2", "--folder", "10", "--expect-revision", String(revision), "--json"
        ]])
    }

    /// A lost race on the menu's revision: sub-project B's conflict copy, never retried.
    func testCardMoreMenuMoveConflictCopy() async throws {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(
            code: 1, stderr: "the Inbox menu changed (revision 8, expected 1)\n"))
        let fx = try await serving(try InboxListFeeds.mockup(), runner: runner)
        await fx.vm.selectListEntry("o105", byOwner: true)
        let header = try actionsView(fx.vm).inspect().find(InboxCardHeader.self)
        try header.find(button: "Release acme 2.0").tap()
        await waitUntil { fx.vm.lastError != nil }
        XCTAssertEqual(fx.vm.lastError, "Couldn't move it: \(InboxFolderMenuModel.routeMenuChanged)")
        XCTAssertNoThrow(try actionsView(fx.vm).inspect().find(text: "Couldn't move it: \(InboxFolderMenuModel.routeMenuChanged)"))
        XCTAssertEqual(runner.invocations.filter { $0.contains("route") }.count, 1, "never retried")
    }

    /// A press on a card rewritten since it was drawn: Go refuses it with
    /// STRIP-02's words, and the card stays in the pane with them.
    func testChangedCardRedraws() async throws {
        let fx = try await serving(try InboxListFeeds.mockup())
        await fx.vm.selectListEntry("o105", byOwner: true)
        let sentence = "This card changed — look again."
        fx.tower.actRefusal = sentence
        let header = try actionsView(fx.vm).inspect().find(InboxCardHeader.self)
        try header.find(button: "Done").tap()
        await waitUntil { fx.vm.lastError != nil }

        XCTAssertEqual(fx.tower.acts.last?.verb, .done)
        XCTAssertEqual(fx.vm.lastError, sentence)
        XCTAssertEqual(fx.vm.selectedEntryID, "o105", "the card stays")
        XCTAssertFalse(fx.vm.selectedCardGone)
        let sut = try actionsView(fx.vm).inspect()
        XCTAssertNoThrow(try sut.find(text: sentence))
        XCTAssertNoThrow(try sut.find(InboxCardHeader.self).find(text: "Digest 5"))
    }
}
