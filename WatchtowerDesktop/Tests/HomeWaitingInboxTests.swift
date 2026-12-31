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

    /// The app's sender over `tower` (`AppState.sendFromHome`): through
    /// `strip` where it sends the press, else `inbox.act` on the tower.
    private func sender(
        _ tower: FeedCaseTransport, strip: ActionStripViewModel? = nil, onSidebar: @escaping () -> Void = {}
    ) -> (HomeWaitingRow) async -> String? {
        let writes = InboxTowerWrites(client: TowerClient(
            transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil))
        let sender = HomeInboxSender(strip: strip, writes: writes) { onSidebar() }
        return { await sender.send($0) }
    }

    private func records(_ vm: ActionStripViewModel) -> [Int64: AgentAction] {
        Dictionary(vm.actionRows.map { ($0.id, $0) }) { first, _ in first }
    }

    private func zone(
        _ waiting: HomeWaitingModel,
        failures: [String: String] = [:],
        onAct: @escaping (HomeWaitingRow) -> Void = { _ in },
        onOpen: @escaping (HomeInboxDestination) -> Void = { _ in }
    ) -> HomeWaitingZoneView {
        let switchView: (HomeWaitingView) -> Void = { _ in }
        return HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting, failures: failures), view: .new, onView: switchView, onAct: onAct,
            onOpen: onOpen) {}
    }

    /// `feed` as a tower reading it within 7 days of its stamps flags it:
    /// every row New (the Go cases' rows are older than 7 days).
    private func asNew(_ feed: Feed) -> Feed {
        var feed = feed
        feed.folders = feed.folders.map { folder in
            var folder = folder
            folder.waitingOlder = 0
            return folder
        }
        feed.cards = feed.cards.map { card in
            var card = card
            card.waitingOlder = 0
            card.refFacts = card.refFacts.map { facts in
                var facts = facts
                facts.older = false
                return facts
            }
            return card
        }
        return feed
    }

    /// Home's center over `tower`: every press through the app's sender.
    private func center(
        _ tower: FeedCaseTransport, feed: Feed? = nil, strip: ActionStripViewModel? = nil
    ) -> HomeInboxCenter {
        let client = TowerClient(transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        return HomeInboxCenter(
            readFeed: {
                if let feed { return feed }
                return await HomeInboxCenter.readAside(client)
            },
            readRecords: { _ in [:] },
            send: sender(tower, strip: strip))
    }

    /// The row the zone's button handed over.
    private func pressed(_ label: String, in waiting: HomeWaitingModel) throws -> HomeWaitingRow {
        var rows: [HomeWaitingRow] = []
        let tapped = HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting), view: .new, onView: { _ in }, onAct: { rows.append($0) },
            onOpen: { _ in }, onRetry: {})
        try tapped.inspect().find(button: label).tap()
        return try XCTUnwrap(rows.first)
    }

    // MARK: - The badge's count (C13)

    /// Home's New and Older together count every waiting row: `Folder.waiting`
    /// of the shown folders, on every Go case tried. The `waiting-older-*`
    /// cases put rows on both sides; `waiting-older-limit` is left out of the
    /// row parity because its limit cuts rows Go still counts.
    func testWaitingCountEqualsTheBadge() async throws {
        for name in ["desktop_rows_action_kinds", "desktop_folder_pane_reply_row", "desktop_rows_idea_refs",
                     "desktop_folders_menu_tree", "waiting-older-approval", "waiting-older-reminder",
                     "waiting-older-thread-rows"] {
            let (vm, _) = try await following(name)
            let feed = try XCTUnwrap(vm.towerFeed, name)
            let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
            // The folder tree case waits on nothing: the badge and Home agree on 0 (the all-clear).
            let total = waiting.newCount + waiting.olderCount
            if name != "desktop_folders_menu_tree" { XCTAssertGreaterThan(total, 0, name) }
            XCTAssertEqual(total, InboxRootModel(feed: feed, platform: .mac).badge, name)
            // Swift's listed rows against Go's counts: nothing is hidden or
            // cut on these cases, so every waiting row Go counts is listed,
            // New beside N and Older beside M.
            XCTAssertEqual(waiting.newRows.count, waiting.newCount, name)
            XCTAssertEqual(waiting.olderRows.count, waiting.olderCount, name)
            if name.hasPrefix("waiting-older") {
                XCTAssertGreaterThan(waiting.newCount, 0, name)
                XCTAssertGreaterThan(waiting.olderCount, 0, name)
            }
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
            send: { _ in nil })
        await center.refresh()
        XCTAssertEqual(tower.feedRequests.last, FeedRequest(tz: TimeZone.current.identifier))
        XCTAssertNotNil(center.feed)
        XCTAssertFalse(center.readFailed)

        tower.feedRefusal = "The database is busy."
        await center.refresh()
        XCTAssertTrue(center.readFailed)
    }

    /// N is Go's New count, the number the sidebar badge shows for the same
    /// read (D7): `InboxRootModel.newBadge`; N + M is every waiting row.
    func testNewCountIsTheBadge() async throws {
        for name in ["desktop_rows_action_kinds", "desktop_folder_pane_reply_row", "desktop_rows_idea_refs",
                     "desktop_folders_menu_tree"] {
            let (vm, _) = try await following(name)
            let feed = try XCTUnwrap(vm.towerFeed, name)
            let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
            let root = InboxRootModel(feed: feed, platform: .mac)
            XCTAssertEqual(waiting.newCount, root.newBadge, name)
            XCTAssertEqual(waiting.newCount, ActionStripViewModel.sidebarBadge(feed), name)
            XCTAssertEqual(waiting.newCount + waiting.olderCount, root.badge, name)
        }
    }

    /// An Inbox open on a folder changes neither N nor M, nor Home's rows.
    func testCountsIgnoreTheInboxFolder() async throws {
        let (vm, _) = try await following("desktop_folder_pane_reply_row")
        let loader = try XCTUnwrap(vm.feedLoader)
        loader.open()
        defer { loader.close() }
        while let read = loader.pendingRead { await read.value }
        let whole = HomeWaitingModel(feed: try XCTUnwrap(vm.towerFeed), records: [:], now: Date())
        XCTAssertGreaterThan(whole.olderCount, 0)
        vm.setListFilter(.folder(2))
        while let read = loader.pendingRead { await read.value }
        let center = HomeInboxCenter(
            readFeed: { await HomeInboxCenter.feed(strip: vm) { nil } },
            readRecords: { _ in [:] },
            send: { _ in nil })
        await center.refresh()
        let shown = try XCTUnwrap(center.state(now: Date()).waiting)
        XCTAssertEqual(shown.newCount, whole.newCount)
        XCTAssertEqual(shown.olderCount, whole.olderCount)
        XCTAssertEqual(shown.olderRows.map(\.id), whole.olderRows.map(\.id))
    }

    /// A row Go flags older on the next read leaves New for Older: N − 1, M + 1.
    func testRowMovesToOlderOnTheNextRead() async throws {
        let now = Date()
        var aging = try InboxListFeeds.approval("a1", title: "Create target “Aging”")
        aging.stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-7 * 86400 + 60))
        let fresh = try InboxListFeeds.approval("a2", title: "Create target “Fresh”")
        let first = InboxListFeeds.counted(InboxListFeeds.feed(cards: [aging, fresh]))
        aging.waitingOlder = 1
        var reads = [first, InboxListFeeds.counted(InboxListFeeds.feed(cards: [aging, fresh]))]
        let center = HomeInboxCenter(
            readFeed: { reads.isEmpty ? nil : reads.removeFirst() },
            readRecords: { _ in [:] },
            send: { _ in nil })
        await center.refresh()
        let before = try XCTUnwrap(center.state(now: now).waiting)
        XCTAssertEqual(before.newRows.map(\.entry.cardID), ["a1", "a2"])
        XCTAssertTrue(before.olderRows.isEmpty)
        await center.refresh()
        let after = try XCTUnwrap(center.state(now: now).waiting)
        XCTAssertEqual(after.newRows.map(\.entry.cardID), ["a2"])
        XCTAssertEqual(after.olderRows.map(\.entry.cardID), ["a1"])
        XCTAssertEqual(after.newCount, before.newCount - 1)
        XCTAssertEqual(after.olderCount, before.olderCount + 1)
    }

    // MARK: - Presses

    /// Approve from Home is the Inbox's own: shown only where the row may
    /// decide and its native card offers it (STRIP-03), sent as
    /// `inbox.act approval` pinned to the digest the feed showed.
    func testApproveFromHomeSendsInboxAct() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let feed = asNew(try XCTUnwrap(vm.towerFeed))
        let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
        let first = try XCTUnwrap(waiting.newRows.first)
        XCTAssertEqual(first.entry.cardID, "a1")
        XCTAssertEqual(first.press.label, "Approve")
        let shown = try XCTUnwrap(vm.feedCard("a1")?.approval?.argsSHA256)

        let row = try pressed("Approve", in: waiting)
        XCTAssertEqual(row, first)
        let before = tower.acts.count
        await center(tower, feed: feed, strip: vm).press(row)
        XCTAssertEqual(tower.acts.count, before + 1, "one act, sent by the Inbox's own approve")
        let act = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(act.target, "a1")
        XCTAssertEqual(act.verb, .approval)
        XCTAssertEqual(act.params.approvalVerb, .approve)
        XCTAssertEqual(act.params.argsSHA256, shown)

        // Every row agrees with the Inbox's gate.
        for row in waiting.newRows {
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
        var feed = asNew(try XCTUnwrap(vm.towerFeed))
        feed.cards = feed.cards.filter { $0.id == "a10" }
        let waiting = HomeWaitingModel(feed: feed, records: records(vm), now: Date())
        let row = try XCTUnwrap(waiting.newRows.first)
        XCTAssertFalse(row.entry.canDecideInline)
        XCTAssertEqual(row.press, .review)
        var opened: [HomeInboxDestination] = []
        var acted: [HomeWaitingRow] = []
        let view = zone(waiting, onAct: { acted.append($0) }, onOpen: { opened.append($0) })
        XCTAssertThrowsError(try view.inspect().find(button: "Approve"))
        let before = tower.acts.count
        try view.inspect().find(button: "Review").tap()
        XCTAssertEqual(opened, [.card("a10")])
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
        XCTAssertEqual(waiting.newRows.map(\.entry.id), ["o7#inbox_item:2"])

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
        let feed = asNew(try XCTUnwrap(vm.towerFeed))
        let center = HomeInboxCenter(
            readFeed: { feed }, readRecords: { _ in self.records(vm) }, send: sender(tower, strip: vm))
        await center.refresh()
        let state = center.state(now: Date())
        let row = try XCTUnwrap(state.waiting?.newRows.first)
        tower.actRefusal = "Couldn't approve it: the database is busy."
        await center.press(row)
        XCTAssertEqual(center.failures[row.entry.id], "Couldn't approve it: the database is busy.")
        XCTAssertEqual(vm.actionFeed.rowErrors[1]?.message, "Couldn't approve it: the database is busy.",
                       "the Inbox's card shows the same failure")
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
        let waiting = HomeWaitingModel(feed: asNew(try XCTUnwrap(vm.towerFeed)), records: [:], now: Date())
        var opened: [HomeInboxDestination] = []
        let before = tower.acts.count
        try zone(waiting, onAct: { _ in XCTFail("Reply writes nothing from Home") }, onOpen: { opened.append($0) })
            .inspect().find(button: "Reply").tap()
        XCTAssertEqual(opened, [.reply(cardID: "o1", itemID: 1)])

        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
        XCTAssertEqual(vm.selectedEntryID, "o1#inbox_item:1")
        XCTAssertNil(vm.pendingReply)
        XCTAssertFalse(tower.acts.contains { $0.verb != .read }, "Home proposes no reply: \(tower.acts.dropFirst(before))")
    }

    /// Reply on a row behind the card's "▸ N more threads": the fold opens on it.
    func testHomeReplyOpensTheThreadFold() async throws {
        let pool = try pool()
        try await pool.write { db in
            for id in 1...8 {
                try db.execute(sql: """
                    INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, permalink, status)
                    VALUES (?, '1:C1', ?, '1:U2', 'mention', 'Can you look?', '', 'pending')
                    """, arguments: [id, "\(id).0"])
            }
        }
        let tower = FeedCaseTransport(serving: InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 8)]), pool: pool)
        try tower.seedFolders()
        let vm = try strip(pool)
        await vm.followWriting(tower)
        XCTAssertFalse(vm.listEntries.contains { $0.id == "o7#inbox_item:8" }, "folded before the press")
        await vm.openFromHome(cardID: "o7", replyTo: 8)
        XCTAssertEqual(vm.selectedEntryID, "o7#inbox_item:8")
        XCTAssertEqual(vm.replyState(8), .composing(text: "", error: nil))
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
    /// no draft opens (the card pane's gone line is Task 10's).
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

    // MARK: - Fix round 1

    /// A reminder's Done from Home: `inbox.act ref` done on the reminder.
    /// Without an Inbox view model it is sent as is and the sidebar reads
    /// itself; with one that holds the reminder it is the Inbox's own press
    /// (its row keeps the refusal), and the Inbox's refresh reads the badge.
    func testReminderDoneFromHomeSendsItsRef() async throws {
        let held = try pool()
        let id = try await held.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO reminders (message_ref, note, remind_at, status)
                VALUES ('C1@1', 'call the contractor', '2000-01-01T00:00:00Z', 'pending')
                """)
            return db.lastInsertedRowID
        }
        var card = try InboxListFeeds.reminder("r\(id)")
        card.refFacts = [InboxListFeeds.ref(.reminder, id)]
        let feed = InboxListFeeds.feed(cards: [card])
        let waiting = HomeWaitingModel(feed: feed, records: [:], now: InboxListFeeds.now)
        let row = try XCTUnwrap(waiting.newRows.first)
        XCTAssertEqual(row.press, .reminderDone(id: id))
        XCTAssertEqual(try pressed("Done", in: waiting), row)
        let expected = ActParams(refKind: .reminder, refID: id, refVerb: .done)

        let lone = try FeedCaseTransport.serving(feed, pool: try pool())
        var sidebar = 0
        _ = await sender(lone) { sidebar += 1 }(row)
        XCTAssertEqual(lone.acts.map(\.target), ["r\(id)"])
        XCTAssertEqual(lone.acts.first?.verb, .ref)
        XCTAssertEqual(lone.acts.first?.params, expected)
        XCTAssertEqual(sidebar, 1, "no Inbox view model: the badge reads itself")

        let tower = try FeedCaseTransport.serving(feed, pool: held)
        let vm = try strip(held)
        await vm.followWriting(tower)
        XCTAssertTrue(vm.feed.reminders.map(\.id).contains(id), "the Inbox holds the reminder")
        tower.actRefusal = "Couldn't mark it done: the database is busy."
        let before = tower.acts.count
        let failure = await sender(tower, strip: vm) { sidebar += 1 }(row)
        XCTAssertEqual(tower.acts.dropFirst(before).map(\.params), [expected])
        XCTAssertEqual(failure, "Couldn't mark it done: the database is busy.")
        XCTAssertEqual(vm.rowErrors[.reminder(id)]?.message, failure, "the Inbox's own press: its row shows the refusal")
        XCTAssertEqual(sidebar, 1, "the Inbox's refresh reads the badge; no second read")
    }

    /// The row stays busy until a read started after its press publishes:
    /// a minute read that supersedes the press's own read keeps it busy
    /// (a second press then sends nothing) until that minute read lands.
    func testSecondPressWhileASupersedingReadRunsSendsNothing() async throws {
        let feed = InboxListFeeds.feed(cards: [try InboxListFeeds.reminder("r1")])
        let tower = try FeedCaseTransport.serving(feed, pool: try pool())
        let gate = ReadGate()
        var holding = false
        let center = HomeInboxCenter(
            readFeed: {
                if holding { await gate.wait() }
                return feed
            },
            readRecords: { _ in [:] },
            send: sender(tower))
        await center.refresh()
        let row = try XCTUnwrap(center.state(now: InboxListFeeds.now).waiting?.newRows.first)
        holding = true
        let press = Task { await center.press(row) }
        await gate.waitForHeldReads(1)
        XCTAssertEqual(tower.acts.count, 1)
        let minute = Task { await center.refresh() }
        await gate.waitForHeldReads(2)
        await gate.releaseNext() // the press's own read lands, superseded
        await press.value
        XCTAssertTrue(center.busy.contains(row.id), "a superseded read does not release the row")
        await center.press(row)
        XCTAssertEqual(tower.acts.count, 1, "the second press sends nothing")
        await gate.releaseNext() // the minute read publishes
        await minute.value
        XCTAssertFalse(center.busy.contains(row.id))
    }

    /// Home never falls back to the `watchtower` CLI: an Inbox view model
    /// with no tower writer is passed over, and the press goes to the tower
    /// (or fails at once without one).
    func testNoCLIFallbackFromHome() async throws {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
        let runner = FakeCLIRunner()
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: try defaults(), clock: { Date() })
        // swiftlint:enable trailing_closure
        await vm.follow(tower)
        XCTAssertNil(vm.towerWrites)
        let feed = asNew(try XCTUnwrap(vm.towerFeed))
        let row = try XCTUnwrap(HomeWaitingModel(feed: feed, records: records(vm), now: Date()).newRows.first)
        XCTAssertEqual(row.press.label, "Approve")

        _ = await sender(tower, strip: vm)(row)
        XCTAssertTrue(runner.invocations.isEmpty, "no CLI: \(runner.invocations)")
        XCTAssertEqual(tower.acts.last?.target, "a1")
        XCTAssertEqual(tower.acts.last?.params.approvalVerb, .approve)

        let none = HomeInboxSender(strip: vm, writes: nil) {}
        let failure = await none.send(row)
        XCTAssertEqual(failure, TowerText.couldNotSend)
        XCTAssertTrue(runner.invocations.isEmpty)
    }

    /// A thread row's press is the Inbox's own when it lists that row: its
    /// failure stays on the Inbox's row too.
    func testThreadPressGoesThroughTheInbox() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        let feed = try XCTUnwrap(vm.towerFeed)
        let entry = try XCTUnwrap(vm.listEntries.first { $0.id == "o1#inbox_item:1" })
        let request = try XCTUnwrap(entry.refRequest(.resolve, requestID: ""))
        let row = HomeWaitingRow(entry: entry, press: .ref(label: "Done", request))
        _ = feed
        tower.actRefusal = "Couldn't mark it done: the database is busy."
        let failure = await sender(tower, strip: vm)(row)
        XCTAssertEqual(failure, "Couldn't mark it done: the database is busy.")
        XCTAssertEqual(vm.entryFailure(row.id), failure, "the Inbox's row shows it")
        XCTAssertEqual(tower.acts.last?.params, ActParams(refKind: .inboxItem, refID: 1, refVerb: .resolve))
    }

    /// A read already on its way at Home's press neither settles nor drops
    /// the open; the answer of the open's own read settles it.
    func testAnInFlightOlderReadNeitherSettlesNorDrops() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        let loader = try XCTUnwrap(vm.feedLoader)
        loader.onFeed = { [weak vm] in vm?.receiveTowerFeed($0) }
        let full = try XCTUnwrap(vm.towerFeed)
        var empty = full
        empty.cards = []
        let gate = ReadGate()
        tower.feedGate = { await gate.wait() }
        loader.reload() // the older read, on its way
        await gate.waitForHeldReads(1)
        let open = Task { await vm.openFromHome(cardID: "o1", replyTo: 1) }
        // The open has recorded its request (it sets `pendingReply` before its reload).
        await untilObserved { vm.pendingReply != nil }
        tower.feedOverride = empty // the older read answers a feed without the card
        await gate.releaseNext()
        // The open's own read, on its way.
        await gate.waitForHeldReads(1)
        let heldReads = await gate.waiting
        XCTAssertEqual(heldReads, 1, "the open's reload is read after the older one")
        await vm.refresh()
        XCTAssertEqual(vm.pendingReply, 1, "the older answer did not drop it")
        XCTAssertNil(vm.replyState(1), "nor settle it")
        tower.feedOverride = full
        tower.feedGate = nil
        await gate.releaseNext()
        await open.value
        await vm.refresh()
        XCTAssertNil(vm.pendingReply)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil), "the open's own read settles it")
    }

    /// A cardless open before the Inbox's first read lands on All: the
    /// saved filter is not restored over it, and stays saved.
    func testColdCardlessOpenLandsOnAll() async throws {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
        let saved = try defaults()
        saved.set(ActionStripViewModel.storedValue(.needsApproval), forKey: ActionStripViewModel.folderKey)
        let vm = try strip(pool, defaults: saved)
        await vm.openFromHome(cardID: nil, replyTo: nil)
        await vm.followWriting(tower)
        XCTAssertEqual(vm.listFilter, .all)
        XCTAssertEqual(saved.string(forKey: ActionStripViewModel.folderKey), "needs-approval",
                       "the owner's saved filter is not overwritten")
    }

    /// Home's forced All never overwrites the owner's saved filter.
    func testHomeOpenKeepsTheSavedFilter() async throws {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
        let saved = try defaults()
        let vm = try strip(pool, defaults: saved)
        await vm.followWriting(tower)
        vm.setListFilter(.needsApproval)
        for cardID in ["a10", nil] as [String?] {
            await vm.openFromHome(cardID: cardID, replyTo: nil)
            XCTAssertEqual(vm.listFilter, .all)
            XCTAssertEqual(saved.string(forKey: ActionStripViewModel.folderKey), "needs-approval")
        }
    }

    /// The pane says Home's card is gone; never "Select a card", the empty
    /// Inbox or another card.
    func testGoneHomeCardIsSaidInThePane() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        await vm.openFromHome(cardID: "a99", replyTo: nil)
        XCTAssertTrue(vm.selectedCardGone, "Task 10's gone state drives the pane")
        let pane = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        XCTAssertNoThrow(try pane.inspect().find(viewWithAccessibilityIdentifier: "inbox.cardGone").find(text: "This card is no longer in the Inbox"))
        XCTAssertThrowsError(try pane.inspect().find(text: "Select a card"))
    }

    /// A hidden folder's waiting card leaves both Home and the badge.
    func testHiddenFolderLeavesHomeAndTheBadge() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        var feed = try XCTUnwrap(vm.towerFeed)
        let before = HomeWaitingModel(feed: feed, records: [:], now: Date()).total
        XCTAssertEqual(before, InboxRootModel(feed: feed, platform: .mac).badge)
        // a5 moves into an owner folder of its own, which is then hidden.
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == "a5" })
        feed.cards[index].folderID = 30
        feed.folders = feed.folders.map { folder in
            var folder = folder
            if folder.kind == .approvals { folder.count -= 1; folder.waiting -= 1 }
            return folder
        } + [InboxListFeeds.folder(30, title: "Hidden", count: 1, waiting: 1, hidden: true)]
        let home = HomeWaitingModel(feed: feed, records: [:], now: Date()).total
        let badge = InboxRootModel(feed: feed, platform: .mac).badge
        XCTAssertEqual(home, badge)
        XCTAssertLessThan(home, before)
        XCTAssertGreaterThan(home, 0)
    }

    /// Home reuses the open Inbox's feed only while its last read succeeded;
    /// after a failed read it reads for itself, and a failure there is said.
    func testHomeFeedReusesTheOpenInboxOnlyAfterASuccessfulRead() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let loader = try XCTUnwrap(vm.feedLoader)
        loader.open()
        defer { loader.close() }
        while let read = loader.pendingRead { await read.value }
        var asides = 0
        let open = await HomeInboxCenter.feed(strip: vm) {
            asides += 1
            return nil
        }
        XCTAssertNotNil(open)
        XCTAssertEqual(asides, 0, "the open Inbox's current feed")

        tower.feedRefusal = "The database is busy."
        loader.reload()
        while let read = loader.pendingRead { await read.value }
        XCTAssertNotNil(loader.failure)
        XCTAssertNotNil(vm.towerFeed, "the Inbox keeps its last feed")
        let center = HomeInboxCenter(
            readFeed: {
                await HomeInboxCenter.feed(strip: vm) {
                    asides += 1
                    return nil
                }
            },
            readRecords: { _ in [:] },
            send: { _ in nil })
        await center.refresh()
        XCTAssertEqual(asides, 1, "a fresh read, not the failed Inbox's kept feed")
        XCTAssertTrue(center.readFailed)
        let zone = HomeWaitingZoneView(
            state: center.state(now: Date()), view: .new, onView: { _ in }, onAct: { _ in }, onOpen: { _ in },
            onRetry: {})
        XCTAssertNoThrow(try zone.inspect().find(text: "Couldn't read the Inbox."))
        XCTAssertThrowsError(try zone.inspect().find(text: "All clear — nothing waits for you."))
    }

    /// Retry goes through the tower's own retry (which starts a stopped
    /// daemon), then reads.
    func testRetryRestartsTheTowerThenReads() async {
        var calls: [String] = []
        let center = HomeInboxCenter(
            readFeed: {
                calls.append("read")
                return nil
            },
            readRecords: { _ in [:] },
            send: { _ in nil },
            retryTower: { calls.append("tower") })
        await center.retry()
        XCTAssertEqual(calls, ["tower", "read"])
    }

    /// A reload that fails replays the kept feed: nothing settles and
    /// nothing is dropped until a new answer.
    func testFailedReloadNeitherSettlesNorDrops() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        tower.feedRefusal = "The database is busy."
        await vm.openFromHome(cardID: "o1", replyTo: 99)
        XCTAssertEqual(vm.pendingReply, 99, "not dropped on a feed from before the press")
        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.pendingReply, 1)
        XCTAssertNil(vm.replyState(1), "not settled on a feed from before the press")

        tower.feedRefusal = nil
        await vm.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
    }

    /// The owner's next filter or row pick, or leaving the Inbox, cancels
    /// what Home opened and is still pending.
    func testOwnerPickCancelsThePendingOpen() async throws {
        let first = try pool()
        let tower = try FeedCaseTransport.seeded("desktop_folder_pane_reply_row", pool: first)
        let filtered = try strip(first)
        await filtered.openFromHome(cardID: "o1", replyTo: 1)
        XCTAssertEqual(filtered.pendingReply, 1)
        filtered.setListFilter(.needsApproval)
        XCTAssertNil(filtered.pendingReply)
        await filtered.followWriting(tower)
        XCTAssertEqual(filtered.listFilter, .needsApproval, "the owner's pick stands")
        XCTAssertNil(filtered.replyState(1))

        let other = try pool()
        let picked = try strip(other)
        await picked.openFromHome(cardID: "o1", replyTo: 1)
        await picked.selectListEntry("o1", byOwner: true)
        XCTAssertNil(picked.pendingReply)
        await picked.followWriting(try FeedCaseTransport.seeded("desktop_folder_pane_reply_row", pool: other))
        XCTAssertNil(picked.replyState(1))

        let third = try pool()
        let left = try strip(third)
        left.setOnScreen(true)
        await left.openFromHome(cardID: "o1", replyTo: 1)
        left.setOnScreen(false)
        XCTAssertNil(left.pendingReply, "leaving the Inbox cancels it")
    }

    /// Home's card left the feed: its id is selected as the owner's pick,
    /// never another card, and later reads keep it so.
    func testGoneHomeCardSelectsNoOtherCard() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        // Every row of this case is older than 7 days: entering selects none
        // inside the closed Older fold (Home switches §8).
        XCTAssertNil(vm.selectedEntryID, "entering selected no row inside the closed fold")
        await vm.openFromHome(cardID: "a99", replyTo: nil)
        XCTAssertEqual(vm.selectedEntryID, "a99")
        XCTAssertNil(vm.selectedCardEntry, "no unrelated card in the pane")
        await vm.refresh()
        XCTAssertEqual(vm.selectedEntryID, "a99")
    }

    /// "N more ›" and "Inbox ›" open the Inbox on All, with no card.
    func testMoreOpensAll() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        vm.setListFilter(.needsApproval)
        await vm.openFromHome(cardID: nil, replyTo: nil)
        XCTAssertEqual(vm.listFilter, .all)
        XCTAssertNil(vm.pendingReply)
    }
}

/// Holds each `inbox.feed` answer until the test releases it, one at a time.
private actor ReadGate {
    private var held: [CheckedContinuation<Void, Never>] = []
    var waiting: Int { held.count }

    func wait() async {
        await withCheckedContinuation {
            held.append($0)
            wakeWaiters()
        }
    }

    private var waiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    /// Returns once `count` reads are held: at once when they already are,
    /// else when `wait()` holds the one that makes `count`. No clock.
    func waitForHeldReads(_ count: Int) async {
        guard held.count < count else { return }
        await withCheckedContinuation { waiters.append((count, $0)) }
    }

    private func wakeWaiters() {
        let ready = waiters.filter { held.count >= $0.count }
        waiters.removeAll { held.count >= $0.count }
        ready.forEach { $0.continuation.resume() }
    }

    func releaseNext() {
        guard !held.isEmpty else { return }
        held.removeFirst().resume()
    }
}

private extension HomeWaitingModel {
    /// Every waiting row, New and Older: the shown folders' `waiting`.
    var total: Int { newCount + olderCount }
}
