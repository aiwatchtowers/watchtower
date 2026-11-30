import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Home's Waiting for you over the tower (Inbox redesign Task 15, spec §5,
/// mockup `final.html` §6): it counts what the badge counts, presses
/// `inbox.act` through the app's writer with the Inbox's own approve gate,
/// acts on a thread row's ref (P3b), and opens the Inbox on a card or on a
/// thread's Reply composer once a read holds the item.
@MainActor
final class HomeWaitingInboxTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    private func pool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        return pool
    }

    private func defaults() throws -> UserDefaults {
        let suite = "HomeWaitingInboxTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    private func strip(_ pool: DatabasePool, defaults: UserDefaults? = nil) throws -> ActionStripViewModel {
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults ?? self.defaults(),
                             clock: { Date() })
        // swiftlint:enable trailing_closure
    }

    /// Go's case `name`, its records in the database, followed by an Inbox.
    private func following(_ name: String) async throws -> (vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded(name, pool: pool)
        let vm = try strip(pool)
        await vm.followWriting(tower)
        return (vm, tower)
    }

    /// The app's writer over `tower`: what `AppState.actFromHome` sends through.
    private func writer(_ tower: FeedCaseTransport) -> (ActRequest) async -> String? {
        let writes = InboxTowerWrites(client: TowerClient(
            transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil))
        return { request in
            if case let .failed(sentence) = await writes.act(target: request.target, verb: request.verb, params: request.params) {
                return sentence
            }
            return nil
        }
    }

    private func records(_ vm: ActionStripViewModel) -> [Int64: AgentAction] {
        Dictionary(vm.actionRows.map { ($0.id, $0) }) { first, _ in first }
    }

    private func zone(
        _ waiting: HomeWaitingModel,
        failures: [String: String] = [:],
        onAct: @escaping (HomeWaitingRow) -> Void = { _ in },
        onOpen: @escaping (String?, Int?) -> Void = { _, _ in }
    ) -> HomeWaitingZoneView {
        HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting, failures: failures), onAct: onAct, onOpen: onOpen) {}
    }

    /// Home's center over `tower`: every press through the app's writer.
    private func center(_ tower: FeedCaseTransport, feed: Feed? = nil) -> HomeInboxCenter {
        let client = TowerClient(transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        return HomeInboxCenter(
            readFeed: {
                if let feed { return feed }
                return await HomeInboxCenter.readAside(client)
            },
            readRecords: { _ in [:] },
            act: writer(tower))
    }

    /// The row the zone's button handed over.
    private func pressed(_ label: String, in waiting: HomeWaitingModel) throws -> HomeWaitingRow {
        var rows: [HomeWaitingRow] = []
        let tapped = HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting), onAct: { rows.append($0) }, onOpen: { _, _ in }, onRetry: {})
        try tapped.inspect().find(button: label).tap()
        return try XCTUnwrap(rows.first)
    }

    // MARK: - The badge's count (C13)

    /// Home counts what the sidebar badge counts: `Folder.waiting` of the
    /// shown folders, through Task 6's list model, on every Go case tried.
    func testWaitingCountEqualsTheBadge() async throws {
        for name in ["desktop_rows_action_kinds", "desktop_folder_pane_reply_row", "desktop_rows_idea_refs"] {
            let (vm, _) = try await following(name)
            let feed = try XCTUnwrap(vm.towerFeed, name)
            let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
            XCTAssertGreaterThan(waiting.count, 0, name)
            XCTAssertEqual(waiting.count, InboxRootModel(feed: feed, platform: .mac).badge, name)
            XCTAssertEqual(waiting.rows.count + waiting.more, waiting.count, name)
        }
    }

    /// Home reads its own whole feed beside the Inbox's (no folder, no
    /// limit, the owner's zone), never the badge's one-card read; a failed
    /// read is said, and the last feed is not shown as current.
    func testHomeReadsItsOwnWholeFeed() async throws {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
        let client = TowerClient(transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        let center = HomeInboxCenter(
            readFeed: { await HomeInboxCenter.readAside(client) },
            readRecords: { _ in [:] },
            act: { _ in nil })
        await center.refresh()
        XCTAssertEqual(tower.feedRequests.last, FeedRequest(tz: TimeZone.current.identifier))
        XCTAssertNotNil(center.feed)
        XCTAssertFalse(center.readFailed)

        tower.feedRefusal = "The database is busy."
        await center.refresh()
        XCTAssertTrue(center.readFailed)
    }

    // MARK: - Presses

    /// Approve from Home is the Inbox's own: shown only where the row may
    /// decide and its native card offers it (STRIP-03), sent as
    /// `inbox.act approval` pinned to the digest the feed showed.
    func testApproveFromHomeSendsInboxAct() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let feed = try XCTUnwrap(vm.towerFeed)
        let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
        let first = try XCTUnwrap(waiting.rows.first)
        XCTAssertEqual(first.entry.cardID, "a1")
        XCTAssertEqual(first.press.label, "Approve")
        let shown = try XCTUnwrap(vm.feedCard("a1")?.approval?.argsSHA256)

        let row = try pressed("Approve", in: waiting)
        XCTAssertEqual(row, first)
        let before = tower.acts.count
        await center(tower, feed: feed).press(row)
        XCTAssertEqual(tower.acts.count, before + 1)
        let act = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(act.target, "a1")
        XCTAssertEqual(act.verb, .approval)
        XCTAssertEqual(act.params.approvalVerb, .approve)
        XCTAssertEqual(act.params.argsSHA256, shown)

        // Every row agrees with the Inbox's gate.
        for row in waiting.rows {
            let card = try XCTUnwrap(feed.cards.first { $0.id == row.entry.cardID })
            let record = InboxRowActions.actionID(card).flatMap { records(vm)[$0] }
            let gate = InboxRowActions.approveDigest(row.entry, card: card, record: record) != nil
            XCTAssertEqual(row.press.label == "Approve", gate, row.entry.id)
        }
    }

    /// A Confluence edit cannot be approved unseen: Review, never Approve,
    /// even with its record read; Review opens that card in the Inbox.
    func testHomeRowThatCannotDecideInlineShowsReview() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        var feed = try XCTUnwrap(vm.towerFeed)
        feed.cards = feed.cards.filter { $0.id == "a10" }
        let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
        let row = try XCTUnwrap(waiting.rows.first)
        XCTAssertFalse(row.entry.canDecideInline)
        XCTAssertEqual(row.press, .review)
        var opened: [String?] = []
        var acted: [HomeWaitingRow] = []
        let view = zone(waiting, onAct: { acted.append($0) }, onOpen: { cardID, replyTo in
            opened.append(cardID)
            XCTAssertNil(replyTo)
        })
        XCTAssertThrowsError(try view.inspect().find(button: "Approve"))
        let before = tower.acts.count
        try view.inspect().find(button: "Review").tap()
        XCTAssertEqual(opened, ["a10"])
        XCTAssertTrue(acted.isEmpty)
        await center(tower, feed: feed).press(row)
        XCTAssertEqual(tower.acts.count, before, "Review writes nothing")
    }

    /// Done on a Waiting for me thread row acts on that row's ref (P3b):
    /// `inbox.act ref` resolve on the item, never the card's own done.
    func testHomeThreadRowDoneActsOnTheRow() async throws {
        var card = try InboxListFeeds.artifact(
            "o7", automation: 1, title: "Waiting for me", unread: true, waiting: 1, group: .waiting,
            refs: [InboxListFeeds.ref(.inboxItem, 2) {
                $0.title = "Colleague B · #release-acme"
                $0.triggerType = "mention"
            }])
        card.automation = CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 7)
        let feed = InboxListFeeds.feed(cards: [card])
        let tower = try FeedCaseTransport.serving(feed, pool: try pool())
        let waiting = HomeWaitingModel(feed: feed, records: [:], now: InboxListFeeds.now)
        XCTAssertEqual(waiting.rows.map(\.entry.id), ["o7#inbox_item:2"])

        let row = try pressed("Done", in: waiting)
        await center(tower, feed: feed).press(row)
        XCTAssertEqual(tower.acts.count, 1)
        XCTAssertEqual(tower.acts.first?.target, "o7")
        XCTAssertEqual(tower.acts.first?.verb, .ref)
        XCTAssertEqual(tower.acts.first?.params, ActParams(refKind: .inboxItem, refID: 2, refVerb: .resolve))
    }

    /// A press Go refuses stays under its row with Go's sentence.
    func testRefusedPressShowsItsSentence() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let feed = try XCTUnwrap(vm.towerFeed)
        let center = HomeInboxCenter(readFeed: { feed }, readRecords: { _ in self.records(vm) }, act: writer(tower))
        await center.refresh()
        let state = center.state(now: Date())
        let row = try XCTUnwrap(state.waiting?.rows.first)
        tower.actRefusal = "Couldn't approve it: the database is busy."
        await center.press(row)
        XCTAssertEqual(center.failures[row.entry.id], "Couldn't approve it: the database is busy.")
        let view = zone(try XCTUnwrap(center.state(now: Date()).waiting), failures: center.failures)
        XCTAssertNoThrow(try view.inspect().find(text: "Couldn't approve it: the database is busy."))

        tower.actRefusal = nil
        await center.press(row)
        XCTAssertNil(center.failures[row.entry.id], "the next press clears it")
    }

    // MARK: - Reply opens the Inbox's composer

    /// Reply on a thread row opens the Inbox on that row with its own
    /// inline composer open and empty; Home writes nothing itself.
    func testHomeThreadReplyOpensTheInboxComposer() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        let waiting = HomeWaitingModel(feed: try XCTUnwrap(vm.towerFeed), records: [:], now: Date())
        var opened: [(String?, Int?)] = []
        let before = tower.acts.count
        try zone(waiting, onAct: { _ in XCTFail("Reply writes nothing from Home") }, onOpen: { opened.append(($0, $1)) })
            .inspect().find(button: "Reply").tap()
        XCTAssertEqual(opened.count, 1)
        XCTAssertEqual(opened.first?.0, "o1")
        XCTAssertEqual(opened.first?.1, 1)

        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
        XCTAssertEqual(vm.selectedEntryID, "o1#inbox_item:1")
        XCTAssertNil(vm.pendingReply)
        XCTAssertFalse(tower.acts.contains { $0.verb != .read }, "Home proposes no reply: \(tower.acts.dropFirst(before))")
    }

    /// On an Inbox that has not read yet the draft waits for the first read
    /// holding the item, so the read's cleanup cannot drop it.
    func testHomeReplyOnColdInboxOpensAfterFirstRead() async throws {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_folder_pane_reply_row", pool: pool)
        let vm = try strip(pool)
        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.pendingReply, 1)
        XCTAssertNil(vm.replyState(1), "not seeded before a read holds the item")

        await vm.followWriting(tower)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
        XCTAssertEqual(vm.selectedEntryID, "o1#inbox_item:1")
        XCTAssertNil(vm.pendingReply)
        await vm.refresh()
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil), "a later read keeps it")
    }

    /// The Inbox shows All, so no folder filter hides the row.
    func testHomeReplySwitchesFilterToAll() async throws {
        let (vm, _) = try await following("desktop_folder_pane_reply_row")
        vm.setListFilter(.needsApproval)
        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.listFilter, .all)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))

        // A cold Inbox restores the owner's saved filter on its first read: All wins.
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_folder_pane_reply_row", pool: pool)
        let saved = try defaults()
        saved.set(ActionStripViewModel.storedValue(.needsApproval), forKey: ActionStripViewModel.folderKey)
        let cold = try strip(pool, defaults: saved)
        await cold.openFromHome(cardID: "o1", replyTo: 1)
        await cold.followWriting(tower)
        XCTAssertEqual(cold.listFilter, .all)
        XCTAssertEqual(cold.replyState(1), .composing(text: "", error: nil))
    }

    /// An item answered elsewhere meanwhile: the pending reply is dropped,
    /// no draft opens (the card pane's "This card is gone" is Task 10's).
    func testHomeReplyItemGoneClearsThePendingReply() async throws {
        let (vm, _) = try await following("desktop_folder_pane_reply_row")
        await vm.openFromHome(cardID: "o1", replyTo: 99)
        XCTAssertNil(vm.pendingReply)
        XCTAssertNil(vm.replyState(99))
    }

    /// Review opens the card's row on All.
    func testHomeReviewSelectsTheCardsRow() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        vm.setListFilter(.waitingForMe)
        await vm.openFromHome(cardID: "a10", replyTo: nil)
        XCTAssertEqual(vm.listFilter, .all)
        XCTAssertEqual(vm.selectedEntryID, "a10")
    }
}
