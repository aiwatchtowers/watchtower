import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The list panel's presses against the Inbox's contracts (Inbox redesign
/// Task 9, fix round 1): Approve only where the native card offers it
/// (STRIP-03) and at the digest shown; a recipe reminder acts on its
/// reminder (STRIP-01); Done and Mark as Read at the version shown
/// (STRIP-02); a thread press keyed by its record; Needs approval's ⋯; the
/// filter, fold, legacy, day and route upkeep.
@MainActor
final class InboxListPanelActionTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    private func defaults() throws -> UserDefaults {
        let suite = "InboxListPanelActionTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    private func pool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        return pool
    }

    /// Go's case `name`, every press through the tower.
    private func following(
        _ name: String, clock: @escaping @Sendable () -> Date = { Date() }
    ) async throws -> (vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let pool = try pool()
        let tower = try FeedCaseTransport.seeded(name, pool: pool)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults(),
                                      clock: clock)
        await vm.followWriting(tower)
        return (vm, tower)
    }

    /// A hand-built feed, every press through the tower.
    private func serving(
        _ feed: Feed, clock: @escaping @Sendable () -> Date = { InboxListFeeds.now }
    ) async throws -> (vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let pool = try pool()
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults(),
                                      clock: clock)
        await vm.followWriting(tower)
        return (vm, tower)
    }

    private func panel(_ vm: ActionStripViewModel, menu: InboxArtifactMenuModel? = nil) -> InboxListPanel {
        InboxListPanel(vm: vm, now: InboxListFeeds.now, artifactMenu: menu)
    }

    private func entry(_ vm: ActionStripViewModel, _ id: String) throws -> InboxListEntry {
        try XCTUnwrap(vm.listEntries.first { $0.id == id }, "\(id) not in \(vm.listEntries.map(\.id))")
    }

    private func waitForActs(_ tower: FeedCaseTransport, _ count: Int) async {
        for _ in 0..<5000 where tower.acts.count < count { await Task.yield() }
    }

    // MARK: - 1, 2: Approve only where the native card offers it, at the digest shown

    func testInlineApproveFollowsTheNativeCardsOffer() async throws {
        let (vm, _) = try await following("desktop_rows_action_kinds")
        var slackWithoutApprove = 0
        var inlineApproves = 0
        for row in vm.listEntries {
            await vm.selectListEntry(row.id, byOwner: false)
            let record = try XCTUnwrap(vm.actionRows.first { "a\($0.id)" == row.cardID })
            let native = MacAgentActionCard.rowButtons(for: record, sessionHolds: false).contains(.approve)
            let inline = (try? panel(vm).inspect().find(button: "Approve")) != nil
            XCTAssertEqual(inline, native && row.canDecideInline, "\(row.id) \(record.tool)")
            if inline { inlineApproves += 1 }
            let menu = InboxRowContextMenu.items(for: row, vm: vm).map(\.title)
            XCTAssertEqual(menu.contains("Approve"), inline, "the menu agrees: \(row.id)")
            if record.tool == "send_slack_message", record.isPending, !inline { slackWithoutApprove += 1 }
        }
        // The Mac sets no connector-call names (Task 10): Go's tool_class
        // alone keeps an ordinary row's inline Approve.
        XCTAssertGreaterThan(inlineApproves, 0, "an ordinary pending row keeps its inline Approve")
        await vm.selectListEntry("a5", byOwner: false)
        XCTAssertThrowsError(try panel(vm).inspect().find(button: "Approve"), "a save_automation opens its draft")
        XCTAssertNoThrow(try panel(vm).inspect().find(button: "Reject"))
        XCTAssertGreaterThan(slackWithoutApprove, 0, "a Slack send still waiting for its workspace pick")
        await vm.selectListEntry("a1", byOwner: false)
        XCTAssertNoThrow(try panel(vm).inspect().find(button: "Approve"), "a plain proposal is approved inline")
    }

    func testApprovePinsTheDigestTheRowShowed() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let shown = try XCTUnwrap(vm.feedCard("a1")?.approval?.argsSHA256)
        // The proposal's arguments change after the feed was read.
        try await vm.databasePool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET args_json = '{\"title\":\"changed\"}' WHERE id = 1")
        }
        await vm.refresh()
        await vm.selectListEntry("a1", byOwner: false)
        try panel(vm).inspect().find(button: "Approve").tap()
        await waitForActs(tower, 1)
        let act = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(act.verb, .approval)
        XCTAssertEqual(act.params.approvalVerb, .approve)
        XCTAssertEqual(act.params.argsSHA256, shown, "the digest shown, so Go refuses args_changed")
    }

    /// The menu's Done closes the stored card: a card the feed built ahead
    /// of its automation's write has none (quiet start C19).
    func testAnUnwrittenCardsMenuHasNoDone() async throws {
        var card = try InboxListFeeds.artifact("o50", title: "Waiting for me")
        let (written, _) = try await serving(InboxListFeeds.feed(cards: [card]))
        XCTAssertTrue(InboxRowContextMenu.items(for: try entry(written, "o50"), vm: written).map(\.title).contains("Done"))
        card.unwritten = true
        let (vm, _) = try await serving(InboxListFeeds.feed(cards: [card]))
        XCTAssertFalse(InboxRowContextMenu.items(for: try entry(vm, "o50"), vm: vm).map(\.title).contains("Done"))
    }

    // MARK: - 3: a recipe reminder acts on the reminder

    private func recipeReminder() throws -> Card {
        var card = try InboxListFeeds.artifact("o50", folder: 2, title: "Call the contractor", unread: true,
                                               waiting: 1, group: .waiting,
                                               refs: [InboxListFeeds.ref(.reminder, 9)])
        card.automation = CardAutomation(id: 4, name: "Needs approval", builtinID: "needs-approval", runID: 1)
        return card
    }

    func testRecipeReminderActsOnTheReminderOnly() async throws {
        let (vm, tower) = try await serving(InboxListFeeds.feed(cards: [try recipeReminder()]))
        let row = try entry(vm, "o50")
        XCTAssertEqual(InboxRowContextMenu.items(for: row, vm: vm).map(\.title), ["Done"],
                       "no Mark as Read, Move or card Done on Needs approval's own card")
        XCTAssertFalse(ActionStripViewModel.isMovable(try XCTUnwrap(vm.feedCard("o50"))), "no drag either")

        await vm.selectListEntry("o50", byOwner: false)
        try panel(vm).inspect().find(button: "Done").tap()
        await waitForActs(tower, 1)
        let act = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(act.target, "r9")
        XCTAssertEqual(act.params, ActParams(refKind: .reminder, refID: 9, refVerb: .done))
        XCTAssertFalse(tower.acts.contains { $0.verb == .done }, "never the presentation card's done")
    }

    // MARK: - 4: Done and Mark as Read at the version shown

    func testDoneAndMarkReadPinTheVersionTheRowShowed() async throws {
        var shown = try InboxListFeeds.artifact("o61", title: "Digest", unread: true)
        shown.contentHash = "drawn-v1"
        let (vm, tower) = try await serving(InboxListFeeds.feed(cards: [shown]))
        vm.earlierFolded = false
        let row = try entry(vm, "o61")
        let card = try XCTUnwrap(vm.feedCard("o61"))
        // The output is rewritten after the menu was drawn.
        var rewritten = shown
        rewritten.contentHash = "rewritten-v2"
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: [rewritten]))

        await InboxRowContextMenu.perform(.markRead, on: row, card: card, vm: vm)
        await InboxRowContextMenu.perform(.done, on: row, card: card, vm: vm)
        XCTAssertEqual(tower.acts.map(\.verb), [.read, .done])
        XCTAssertEqual(tower.acts.map(\.params.contentHash), ["drawn-v1", "drawn-v1"])
    }

    // MARK: - 5: Needs approval's ⋯

    func testNeedsApprovalMenuIsReachable() async throws {
        let (vm, _) = try await serving(try InboxListFeeds.mockup())
        let menu = InboxArtifactMenuModel(folderMenu: vm.folderMenu, hooks: .init(
            automations: { nil }, setBuiltinEnabled: { _, _ in nil }, openEditor: { _, _ in },
            openRunHistory: { _ in }, refresh: {}))
        XCTAssertThrowsError(try panel(vm, menu: menu).inspect().find(InboxApprovalsMenuLine.self), "only under it")
        vm.setListFilter(.needsApproval)
        let line = try panel(vm, menu: menu).inspect().find(InboxApprovalsMenuLine.self)
        for title in ["Edit the Look…", "Turn Off", "Run History"] {
            XCTAssertNoThrow(try line.find(button: title), title)
        }
        try line.find(button: "Run History").tap()
        for _ in 0..<1000 where menu.approvalsError == nil { await Task.yield() }
        let error = try XCTUnwrap(menu.approvalsError, "its error line")
        XCTAssertNoThrow(try panel(vm, menu: menu).inspect().find(text: error))
    }

    // MARK: - 6: a thread press is keyed by its record

    func testThreadPressFailureStaysOnTheRowAndHoldsTheCard() async throws {
        // Artifact o1's row is Slack mention 1, its record in the database.
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        let row = "o1#inbox_item:1"
        XCTAssertNotNil(vm.listEntries.first { $0.id == row })
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.actGate = { for await _ in gate { break } }
        tower.actRefusal = "Couldn't mark it done: the database is busy."
        let press = Task { await vm.pressThread(row, verb: .resolve) }
        await waitForActs(tower, 1)
        XCTAssertTrue(vm.isWriting(.message(1)), "the card's own row for the record waits too")
        XCTAssertTrue(vm.isWritingEntry(row))
        open.yield()
        await press.value
        XCTAssertEqual(vm.entryFailure(row), "Couldn't mark it done: the database is busy.")
        XCTAssertEqual(vm.rowErrors[.message(1)]?.press, .done, "the card's row shows it with Retry")

        await vm.selectListEntry(row, byOwner: false)
        tower.actGate = nil
        tower.actRefusal = nil
        try panel(vm).inspect().find(button: "Retry").tap()
        await waitForActs(tower, 2)
        XCTAssertEqual(tower.acts.last?.params, ActParams(refKind: .inboxItem, refID: 1, refVerb: .resolve))
    }

    // MARK: - 8, 9: upkeep

    func testOwnerPicksCloseTheHeadersPanesAndAutoSelectionDoesNot() async throws {
        let (vm, _) = try await serving(try InboxListFeeds.mockup())
        let before = vm.ownerPicks
        vm.autoSelect()
        XCTAssertEqual(vm.ownerPicks, before, "the automatic selection is not the owner's")
        await vm.selectListEntry("a3", byOwner: true)
        vm.setListFilter(.waitingForMe)
        XCTAssertEqual(vm.ownerPicks, before + 2, "a click (and Open, Reply…) and a filter pick")
    }

    func testClosingALegacyListDoesNotReopenOnTheNextRead() async throws {
        let (vm, _) = try await serving(try InboxListFeeds.mockup())
        await vm.selectListEntry("ideas", byOwner: true)
        XCTAssertEqual(vm.legacyList, .ideas)
        vm.closeLegacy()
        XCTAssertNil(vm.selectedEntryID)
        await vm.refresh()
        XCTAssertNil(vm.legacyList)
    }

    // MARK: - 11, 12: hidden folders

    func testAFilterOnAFolderHiddenSinceResetsEverything() async throws {
        let (vm, _) = try await serving(try InboxListFeeds.mockup())
        vm.setListFilter(.folder(10))
        XCTAssertEqual(vm.folderMenu.selectedFolderID, 10)
        var hidden = try InboxListFeeds.mockup()
        hidden.folders = [InboxListFeeds.root, InboxListFeeds.approvals,
                          InboxListFeeds.folder(10, title: "Release acme 2.0", position: 1, hidden: true)]
        vm.receiveTowerFeed(hidden)
        XCTAssertEqual(vm.listFilter, .all)
        XCTAssertEqual(vm.folderMenu.selectedFolderID, vm.folderMenu.tree.root.id, "+ never routes into it")
        let defaultsValue = UserDefaults(suiteName: try XCTUnwrap(suites.last))?
            .object(forKey: ActionStripViewModel.folderKey) as? String
        XCTAssertEqual(defaultsValue, "all")
    }

    func testMoveDestinationsLeaveHiddenSubtreesOut() async throws {
        var feed = try InboxListFeeds.mockup()
        feed.folders += [InboxListFeeds.folder(11, title: "Old", position: 2, hidden: true),
                         InboxListFeeds.folder(13, parent: 11, title: "Old child")]
        let (vm, _) = try await serving(feed)
        XCTAssertEqual(vm.moveDestinations.map(\.title), ["Inbox", "Release acme 2.0"])
    }

    // MARK: - 13: local midnight

    func testPollPastLocalMidnightReadsTheFeedAgain() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await serving(try InboxListFeeds.mockup()) { clock.now }
        let reads = tower.feedReads
        await vm.pollTick()
        XCTAssertEqual(tower.feedReads, reads, "the same day reads nothing more")
        clock.now = InboxListFeeds.now.addingTimeInterval(86_400)
        await vm.pollTick()
        while let read = vm.feedLoader?.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads + 1)
        XCTAssertEqual(tower.feedRequests.last?.tz, TimeZone.current.identifier)
    }

    // MARK: - 14, 16: folds and routes

    func testFoldingAwayTheSelectedThreadSelectsAShownRowWithoutARead() async throws {
        let (vm, tower) = try await serving(InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 8)]))
        vm.toggleThreadFold("o7")
        await vm.selectListEntry("o7#inbox_item:7", byOwner: false)
        vm.toggleThreadFold("o7")
        XCTAssertEqual(vm.selectedEntryID, "o7#inbox_item:1")
        XCTAssertTrue(tower.acts.isEmpty)
    }

    func testARouteIntoEarlierUnfoldsItForThisShowingOnly() async throws {
        let (vm, _) = try await following("desktop_output_lists_open")
        XCTAssertFalse(vm.showsEarlier)
        await vm.open(folder: nil, select: .card(.output(5)))
        XCTAssertEqual(vm.selectedEntryID, "o5")
        XCTAssertTrue(vm.showsEarlier)
        XCTAssertTrue(vm.earlierFolded, "the owner's fold is not changed")
        let saved = UserDefaults(suiteName: try XCTUnwrap(suites.last))?.object(forKey: ActionStripViewModel.earlierFoldedKey)
        XCTAssertNil(saved, "nothing saved")
        vm.setOnScreen(false)
        XCTAssertFalse(vm.showsEarlier, "the next showing folds it again")
    }

    // MARK: - Round 2

    /// Retry repeats the failed press the record holds, whichever surface made it.
    func testRetryRepeatsTheRecordsLastFailedPress() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        let row = "o1#inbox_item:1"
        tower.actRefusal = "Couldn't mark it done: the database is busy."
        await vm.pressThread(row, verb: .resolve)
        XCTAssertEqual(vm.rowErrors[.message(1)]?.press, .done)
        // The card pane's Hide on the same record fails next.
        await vm.hideMessage(1)
        XCTAssertEqual(vm.rowErrors[.message(1)]?.press, .hide)
        tower.actRefusal = nil
        await vm.retryThread(row)
        // The pane's own request again: its target and params.
        XCTAssertEqual(tower.acts.last?.target, "messages")
        XCTAssertEqual(tower.acts.last?.params, ActParams(refKind: .inboxItem, refID: 1, refVerb: .dismiss))
    }

    /// An idea row's verdicts show busy and failed, and a failed Not Now
    /// keeps its date for Retry.
    func testIdeaRowNotNowFailureAndRetry() async throws {
        let (vm, tower) = try await following("desktop_rows_idea_refs")
        let row = try XCTUnwrap(vm.listEntries.first { $0.refKey?.hasPrefix("idea:") == true })
        let ideaID = try XCTUnwrap(Int(row.refKey?.split(separator: ":").last ?? ""))
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.actGate = { for await _ in gate { break } }
        tower.actRefusal = "Couldn't save the verdict."
        let until = "2025-11-20T09:00:00Z"
        let press = Task { await vm.pressThread(row.id, verb: .notNow, until: until) }
        await waitForActs(tower, 1)
        XCTAssertTrue(vm.isWritingEntry(row.id), "an idea row shows busy")
        open.yield()
        await press.value
        XCTAssertEqual(vm.entryFailure(row.id), "Couldn't save the verdict.")
        XCTAssertEqual(vm.rowErrors[.idea(ideaID)]?.press, .notNow(until: until), "not Done")
        tower.actGate = nil
        tower.actRefusal = nil
        let sent = tower.acts.count
        await vm.retryThread(row.id)
        XCTAssertEqual(tower.acts.count, sent + 1, "Retry sent one request")
        XCTAssertEqual(tower.acts.last?.params.refVerb, .notNow)
        XCTAssertEqual(tower.acts.last?.params.until, until)
    }

    /// Past midnight a failed read is tried again on the next poll; once a
    /// feed of the new day lands, polls read nothing more.
    func testMidnightReadIsRetriedUntilAFeedLands() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await serving(try InboxListFeeds.mockup()) { clock.now }
        let loader = try XCTUnwrap(vm.feedLoader)
        clock.now = InboxListFeeds.now.addingTimeInterval(86_400)
        tower.feedRefusal = "The daemon is restarting."
        let reads = tower.feedReads
        await vm.pollTick()
        while let read = loader.pendingRead { await read.value }
        await vm.pollTick()
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads + 2, "the failed read is tried again")
        tower.feedRefusal = nil
        await vm.pollTick()
        while let read = loader.pendingRead { await read.value }
        // The app lists every answer (`attach`'s onFeed).
        vm.receiveTowerFeed(try XCTUnwrap(loader.feed))
        let landed = tower.feedReads
        await vm.pollTick()
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, landed, "the new day's feed landed")
    }

    func testMidnightPollWaitsWhileTheInboxIsHidden() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await serving(try InboxListFeeds.mockup()) { clock.now }
        vm.setOnScreen(false)
        clock.now = InboxListFeeds.now.addingTimeInterval(86_400)
        let reads = tower.feedReads
        await vm.pollTick()
        while let read = vm.feedLoader?.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads)
    }

    func testMidnightReadWaitsForTheWindow() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await serving(try InboxListFeeds.mockup()) { clock.now }
        let loader = try XCTUnwrap(vm.feedLoader)
        vm.setOnScreen(true)
        while let read = loader.pendingRead { await read.value }
        vm.setWindowOnScreen(false)
        clock.now = InboxListFeeds.now.addingTimeInterval(86_400)
        let reads = tower.feedReads
        await vm.pollTick()
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads, "no read while the window is off screen")
        vm.setWindowOnScreen(true)
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads + 1, "one read on its return")
        vm.setOnScreen(false)
    }

    /// Leaving the Inbox folds back the Earlier a route opened: its selected
    /// row gives way to a shown one, with no read mark.
    func testLeavingRefoldsEarlierAndMovesItsSelection() async throws {
        let (vm, tower) = try await following("desktop_output_with_run_proposal_and_reminder")
        await vm.open(folder: nil, select: .card(.output(1)))
        XCTAssertEqual(vm.selectedEntryID, "o1")
        XCTAssertTrue(vm.showsEarlier)
        // Every waiting row of this case is older than 7 days: the Older fold
        // open, its first row is the first waiting row drawn.
        vm.toggleOlderFold()
        let reads = tower.acts.filter { $0.verb == .read }.count
        vm.setOnScreen(false)
        XCTAssertFalse(vm.showsEarlier)
        let waiting = try XCTUnwrap(vm.waitingGroup?.olderFold?.entries.first)
        XCTAssertEqual(vm.selectedEntryID, waiting.id)
        XCTAssertEqual(tower.acts.filter { $0.verb == .read }.count, reads, "no read mark")
    }

    // MARK: - Round 3: Retry sends the very request

    /// A Snooze pressed in the card fails: the list's Retry sends the
    /// identical request (target, verb, params: the client's key, so a
    /// request whose answer was lost keeps its request_id, `TowerClient.act`).
    func testListRetryReplaysThePanesSnoozeExactly() async throws {
        let (vm, tower) = try await following("desktop_folder_pane_reply_row")
        tower.actRefusal = "Couldn't snooze it."
        await vm.snoozeMessage(1, duration: "1d")
        XCTAssertNotNil(vm.rowErrors[.message(1)])
        let first = try XCTUnwrap(tower.acts.last)
        XCTAssertTrue(vm.canRetryEntry("o1#inbox_item:1"))
        tower.actRefusal = nil
        await vm.retryThread("o1#inbox_item:1")
        XCTAssertEqual(tower.acts.count, 2)
        let again = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(again.target, first.target)
        XCTAssertEqual(again.verb, first.verb)
        XCTAssertEqual(again.params, first.params)
        XCTAssertEqual(first.target, "messages", "the card's own target, not the artifact")
    }

    // MARK: - Round 4

    /// A refused Snooze retried later snoozes from the retry's moment.
    func testReplayedSnoozeEndsInTheFuture() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await following("desktop_folder_pane_reply_row") { clock.now }
        tower.actRefusal = "Couldn't snooze it."
        await vm.snoozeMessage(1, duration: "1d")
        let first = try XCTUnwrap(tower.acts.last?.params.until)
        clock.now = InboxListFeeds.now.addingTimeInterval(3 * 86_400)
        tower.actRefusal = nil
        await vm.retryThread("o1#inbox_item:1")
        XCTAssertEqual(tower.acts.count, 2)
        let again = try XCTUnwrap(tower.acts.last?.params.until)
        let today = HomeFeedBuilder.dayString(clock.now, calendar: .current)
        XCTAssertGreaterThan(again, today, "after the retry's day")
        XCTAssertGreaterThan(again, first)
        // An hour's snooze likewise.
        let later = ActionStripViewModel.replayed(ActParams(until: "2025-11-16T13:00:00Z"), press: .snoozeHour,
                                                  mayHaveLanded: false, now: clock.now)
        let laterUntil = try XCTUnwrap(later.until.flatMap { ISO8601DateFormatter().date(from: $0) })
        XCTAssertGreaterThan(laterUntil, clock.now)
    }

    /// A snooze whose answer never came may have landed: its Retry re-sends
    /// the very request (the same `until`, so the same request_id, which Go
    /// answers from its ledger) — never a second snooze — while that snooze
    /// has not ended yet. A week's snooze: an hour later it is ahead in any
    /// time zone (a day's could end at the local midnight the hour crosses).
    func testUnansweredSnoozeReplaysTheSameRequest() async throws {
        let rig = try await unansweredSnooze("1w")
        let tower = rig.tower
        defer { rig.open.finish() }
        rig.clock.now = InboxListFeeds.now.addingTimeInterval(3600)
        try await retryAfterTheDrop(rig.vm, rig.towerClock)
        XCTAssertEqual(tower.acts.count, 2)
        XCTAssertEqual(tower.acts[1].params, tower.acts[0].params, "the same snooze")
        XCTAssertEqual(tower.acts[1].requestID, tower.acts[0].requestID)
    }

    /// The same, retried once that snooze's day has come: a fresh end from now,
    /// never a snooze into the past.
    func testUnansweredSnoozeRetriedAfterItsEndIsToldAgain() async throws {
        let rig = try await unansweredSnooze("1d")
        let (tower, clock) = (rig.tower, rig.clock)
        defer { rig.open.finish() }
        clock.now = InboxListFeeds.now.addingTimeInterval(3 * 86_400)
        try await retryAfterTheDrop(rig.vm, rig.towerClock)
        XCTAssertEqual(tower.acts.count, 2)
        let first = try XCTUnwrap(tower.acts[0].params.until)
        let again = try XCTUnwrap(tower.acts[1].params.until)
        // Both day strings are the local calendar's (`snoozeDate` and
        // `dayString` default to `.current`), so they compare in any zone.
        XCTAssertGreaterThan(again, HomeFeedBuilder.dayString(clock.now, calendar: .current))
        XCTAssertGreaterThan(again, first)
    }

    /// The replay rule on its own: kept only when it may have landed and has
    /// not ended; refused or never sent, a snooze is told again from now.
    func testReplayKeepsOnlyALiveSnoozeThatMayHaveLanded() throws {
        let now = try XCTUnwrap(ISO8601DateFormatter().date(from: "2025-11-16T12:00:00Z"))
        let hour = ActParams(until: "2025-11-16T12:30:00Z")
        XCTAssertEqual(ActionStripViewModel.replayed(hour, press: .snoozeHour, mayHaveLanded: true, now: now), hour)
        XCTAssertNotEqual(ActionStripViewModel.replayed(hour, press: .snoozeHour, mayHaveLanded: false, now: now), hour,
                          "refused or never sent: a new press")
        let ended = ActParams(until: "2025-11-16T12:00:00Z")
        XCTAssertEqual(ActionStripViewModel.replayed(ended, press: .snoozeHour, mayHaveLanded: true, now: now).until,
                       "2025-11-16T13:00:00Z", "an end at now is told again")
        let done = ActParams(refKind: .inboxItem, refID: 1, refVerb: .resolve)
        XCTAssertEqual(ActionStripViewModel.replayed(done, press: .done, mayHaveLanded: false, now: now), done)
    }

    /// Which failures may have landed: no answer in time, Go's `unknown` and
    /// an unreadable answer may; a refusal, a tool's error and a request that
    /// never left the Mac (another interface version) may not.
    func testOnlyASentWriteWithNoFinalAnswerMayHaveLanded() {
        func outcome(_ outcome: TowerActOutcome<ActResult>) -> InboxTowerWrites.Outcome {
            InboxTowerWrites.outcome(outcome)
        }
        XCTAssertEqual(outcome(.failed(TowerFailure(kind: .down, sentence: "down"))),
                       .failed("down", mayHaveLanded: true))
        XCTAssertEqual(outcome(.failed(TowerFailure(kind: .refused, sentence: TowerText.unreadableAnswer))),
                       .failed(TowerText.unreadableAnswer, mayHaveLanded: true))
        XCTAssertEqual(outcome(.unknown), .failed(TowerText.didntConfirmMac, mayHaveLanded: true))
        XCTAssertEqual(outcome(.failed(TowerFailure(kind: .version, sentence: "version"))), .failed("version"))
        XCTAssertEqual(outcome(.refused(Refusal(code: .unsupported, sentence: "no"))), .failed("no"))
        XCTAssertEqual(outcome(.ok(ActResult(error: "tool failed"))), .failed("tool failed"))
    }

    /// A snooze pressed through a write client on a test clock whose answer
    /// never comes (the client gives up after `writeAnswerLimit`).
    private struct UnansweredSnooze {
        let vm: ActionStripViewModel
        let tower: FeedCaseTransport
        let clock: TestClock
        let towerClock: TowerTestClock
        let open: AsyncStream<Void>.Continuation
    }

    private func unansweredSnooze(_ duration: String) async throws -> UnansweredSnooze {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await following("desktop_folder_pane_reply_row") { clock.now }
        let towerClock = TowerTestClock()
        vm.attachWrites(InboxTowerWrites(client: TowerClient(
            transport: tower, clock: towerClock, restartDaemon: nil, startDaemon: nil)))
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.actGate = { for await _ in gate { break } }
        let press = Task { await vm.snoozeMessage(1, duration: duration) }
        await waitForActs(tower, 1)
        await towerClock.waitForSleeper(at: TowerTiming.writeAnswerLimit)
        towerClock.advance(by: TowerTiming.writeAnswerLimit)
        await press.value
        XCTAssertNotNil(vm.entryFailure("o1#inbox_item:1"), "the row keeps its Retry")
        tower.actGate = nil
        return UnansweredSnooze(vm: vm, tower: tower, clock: clock, towerClock: towerClock, open: open)
    }

    /// Retry, once the client reconnected after its first wait from the drop.
    private func retryAfterTheDrop(_ vm: ActionStripViewModel, _ towerClock: TowerTestClock) async throws {
        let retry = Task { await vm.retryThread("o1#inbox_item:1") }
        await towerClock.waitForSleeper(at: TowerTiming.writeAnswerLimit + TowerTiming.retryStart)
        towerClock.advance(by: TowerTiming.retryStart)
        await retry.value
    }

    /// The window back after midnight with the Inbox hidden reads nothing;
    /// showing the Inbox reads once, for the new day, with the zone.
    func testWindowBackWithTheInboxHiddenWaitsForTheInbox() async throws {
        let clock = TestClock(InboxListFeeds.now)
        let (vm, tower) = try await serving(try InboxListFeeds.mockup()) { clock.now }
        let loader = try XCTUnwrap(vm.feedLoader)
        vm.setWindowOnScreen(false)
        clock.now = InboxListFeeds.now.addingTimeInterval(86_400)
        let reads = tower.feedReads
        vm.setWindowOnScreen(true)
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads, "the Inbox is not shown")
        vm.setOnScreen(true)
        while let read = loader.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads + 1)
        XCTAssertNil(tower.feedRequests.last?.day)
        XCTAssertEqual(tower.feedRequests.last?.tz, TimeZone.current.identifier)
        vm.setOnScreen(false)
    }

    /// Leaving the Inbox with a routed past brief selected in Earlier: the
    /// selection moves and the day is dropped, with no read off screen.
    func testRefoldingDropsTheRoutedDay() async throws {
        var withDay = try InboxListFeeds.mockup()
        var past = try InboxListFeeds.brief(history: 0)
        past.id = "brief-2025-11-10"
        past.group = .earlier
        past.unread = false
        withDay.cards.append(past)
        let pool = try pool()
        let tower = try FeedCaseTransport.serving(try InboxListFeeds.mockup(), pool: pool)
        tower.dayFeed = withDay
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults(),
                                      clock: clock)
        await vm.followWriting(tower)
        await vm.open(folder: nil, select: .card(.day("2025-11-10")))
        XCTAssertEqual(vm.feedRequest().day, "2025-11-10")
        XCTAssertEqual(vm.selectedEntryID, "brief-2025-11-10")
        XCTAssertTrue(vm.showsEarlier)
        let reads = tower.feedReads
        vm.setOnScreen(false)
        XCTAssertNotEqual(vm.selectedEntryID, "brief-2025-11-10")
        XCTAssertNil(vm.feedRequest().day, "the next read leaves the day out")
        while let read = vm.feedLoader?.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads, "no read while off screen")
    }

    private let clock: @Sendable () -> Date = { InboxListFeeds.now }

    /// A track's Done pressed in the card (target `tracks`): the list's
    /// Retry sends it to `tracks`, not to the artifact.
    func testListRetryKeepsThePanesTarget() async throws {
        let pool = try pool()
        let trackID = try await pool.write { db in try TestDatabase.insertTrack(db) }
        let card = try InboxListFeeds.artifact("o70", unread: true, waiting: 1, group: .waiting,
                                               refs: [InboxListFeeds.ref(.track, trackID)])
        let tower = try FeedCaseTransport.serving(InboxListFeeds.feed(cards: [card]), pool: pool)
        let clock: @Sendable () -> Date = { InboxListFeeds.now }
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults(), clock: clock)
        await vm.followWriting(tower)
        tower.actRefusal = "Couldn't mark it done."
        await vm.markTrackDone(Int(trackID))
        XCTAssertNotNil(vm.rowErrors[.track(Int(trackID))])
        tower.actRefusal = nil
        await vm.retryThread("o70#track:\(trackID)")
        XCTAssertEqual(tower.acts.map(\.target), ["tracks", "tracks"])
        XCTAssertEqual(tower.acts.last?.params, ActParams(refKind: .track, refID: trackID, refVerb: .done))
    }

    /// A route's folder hidden later: the list shows All, the owner's own
    /// saved pick (Waiting for me) stays.
    func testAHiddenRoutedFolderKeepsTheSavedPick() async throws {
        let (vm, _) = try await serving(try InboxListFeeds.mockup())
        vm.setListFilter(.waitingForMe)
        await vm.open(folder: 10, select: nil)
        XCTAssertEqual(vm.listFilter, .folder(10))
        var hidden = try InboxListFeeds.mockup()
        hidden.folders = [InboxListFeeds.root, InboxListFeeds.approvals,
                          InboxListFeeds.folder(10, title: "Release acme 2.0", position: 1, hidden: true)]
        vm.receiveTowerFeed(hidden)
        XCTAssertEqual(vm.listFilter, .all)
        let saved = UserDefaults(suiteName: try XCTUnwrap(suites.last))?.object(forKey: ActionStripViewModel.folderKey)
        XCTAssertEqual(saved as? String, "waiting-for-me")
    }

    /// A route's older day stays requested until the owner picks another
    /// row; then the feed is read without it.
    func testPickingAnotherRowDropsTheRoutesDayAndRereads() async throws {
        let (vm, tower) = try await serving(try InboxListFeeds.mockup())
        await vm.open(folder: nil, select: .card(.day("2025-11-10")))
        XCTAssertEqual(vm.feedRequest().day, "2025-11-10")
        let reads = tower.feedReads
        await vm.selectListEntry("a3", byOwner: true)
        XCTAssertNil(vm.feedRequest().day)
        while let read = vm.feedLoader?.pendingRead { await read.value }
        XCTAssertEqual(tower.feedReads, reads + 1)
        XCTAssertNil(tower.feedRequests.last?.day)
    }

    // MARK: - 15, 19: words

    func testEmptyWordsFollowTheFilter() {
        XCTAssertEqual(ActionStripActionsView.emptyCopyKey(.waitingForMe), InboxLegacyList.messages.emptyCopyKey)
        XCTAssertNotEqual(ActionStripActionsView.emptyCopyKey(.waitingForMe), ActionStripActionsView.emptyCopyKey(.all))
        XCTAssertEqual(ActionStripActionsView.emptyCopyKey(.needsApproval), "inboxApprovals")
    }

    func testMovesLineCountsCardsInTheirNumber() {
        XCTAssertEqual(InboxRowContextMenu.movesLine("Digest", cards: 1), "Moves “Digest” and its 1 card")
        XCTAssertEqual(InboxRowContextMenu.movesLine("Digest", cards: 9), "Moves “Digest” and its 9 cards")
    }
}

/// A clock a test moves by hand.
private final class TestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Date

    init(_ start: Date) { value = start }

    var now: Date {
        get { lock.withLock { value } }
        set { lock.withLock { value = newValue } }
    }
}
