import XCTest
import GRDB
import os
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// A count other threads bump, with a wait for a count.
private final class Tally: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0
    private var waiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    var value: Int { lock.withLock { count } }

    @discardableResult
    func bump() -> Int {
        let (now, ready) = lock.withLock {
            count += 1
            let now = count
            let ready = waiters.filter { now >= $0.count }.map(\.continuation)
            waiters.removeAll { now >= $0.count }
            return (now, ready)
        }
        ready.forEach { $0.resume() }
        return now
    }

    func until(_ target: Int) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let met = lock.withLock {
                if count >= target { return true }
                waiters.append((target, continuation))
                return false
            }
            if met { continuation.resume() }
        }
    }
}

/// The table observation, handing out a value only when the view model asks
/// for one: the ask for value N + 1 means value N was applied.
private final class PulledChanges: @unchecked Sendable {
    let pulls = Tally()
    private var base: AsyncThrowingStream<Void, Error>.AsyncIterator?

    func changes(_ pool: DatabasePool) -> AsyncThrowingStream<Void, Error> {
        base = SidebarCountsViewModel.tableChanges(pool).makeAsyncIterator()
        return AsyncThrowingStream { [self] in
            pulls.bump()
            return try await base?.next()
        }
    }
}

@MainActor
final class SidebarCountsViewModelTests: XCTestCase {

    /// Waits for the latest tower badge read (a read a newer one replaced
    /// mid-way leaves its result to the newer one).
    private static func settleBadge(_ vm: SidebarCountsViewModel) async {
        while let read = vm.towerBadgeRead {
            await read.value
            if vm.towerBadgeRead == read { return }
        }
    }

    // MARK: - Catch-Up badge
    //
    // The badge is a single "there is a recap waiting for you" dot: one ready,
    // unacknowledged `catchup_recaps` row, never a count of unread sources.

    nonisolated private static func insertRecap(
        _ db: Database, status: String, acknowledgedAt: String? = nil
    ) throws {
        try db.execute(
            sql: """
                INSERT INTO catchup_recaps (period_from, period_to, status, acknowledged_at)
                VALUES (1000, 2000, ?, ?)
                """,
            arguments: [status, acknowledgedAt]
        )
    }

    func testCatchUpBadgeIsOneWhenReadyUnacknowledgedRecapExists() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            try Self.insertRecap(db, status: "ready")
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()
        // Unread source counts must not contribute to the Catch-Up badge anymore.
        vm.unreadDigestCount = 99

        XCTAssertEqual(vm.unacknowledgedRecapCount, 1)
        XCTAssertEqual(vm.catchUpTotalCount, 1)
    }

    func testCatchUpBadgeIsZeroWhenAcknowledged() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            try Self.insertRecap(db, status: "ready", acknowledgedAt: "2026-09-04T10:00:00Z")
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.catchUpTotalCount, 0)
    }

    func testCatchUpBadgeIgnoresBuildingAndFailed() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            try Self.insertRecap(db, status: "building")
            try Self.insertRecap(db, status: "failed")
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.catchUpTotalCount, 0, "only a finished recap asks to be read")
    }

    /// The Inbox badge counts what waits on the owner (Inbox redesign spec
    /// §2 "Sidebar", Go's `waiting`): proposals awaiting the owner (pending
    /// + failed) and due reminders. An unread open message (`inbox_items`,
    /// the Messages stand-in) is unread but waits on nothing, so it counts
    /// nothing now. The frozen situations backlog has no screen, so it is
    /// inserted here to prove it contributes zero; an applied proposal and a
    /// reminder not yet due count zero too. Since the badge counts only New
    /// (Home switches spec D7), the case's three waiting rows — all stamped
    /// more than 7 days before its `now`, Go's `waiting_older` 3 — count
    /// nothing either: Go's New count is 0, not the local count of 3.
    func testInboxBadgeCountsTheInboxCards() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        // An open situation, an unread message, proposals pending, failed and
        // applied, a due reminder and one not yet due.
        let tower = try FeedCaseTransport.seeded("desktop_badge_counts_the_inbox_cards", pool: manager.dbPool)

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { await tower.badge() }
        await vm.loadInitial()
        await Self.settleBadge(vm)

        XCTAssertEqual(vm.inboxStripCount, 0,
                       "2 proposals awaiting the owner + 1 due reminder wait, all Older; the unread message waits on nothing")
    }

    /// Inbox redesign spec §2 "Sidebar": the Mac badge counts only what
    /// waits on the owner (`InboxRootModel.badge`, the folders' `waiting`),
    /// never the unread plain cards a folder's `count` also holds.
    func testInboxBadgeCountsOnlyWaiting() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let plain = try (1...3).map { try InboxListFeeds.artifact("o\($0)", unread: true, group: .today) }
        let waiting = try [InboxListFeeds.approval("a1", title: "Create a target"),
                           InboxListFeeds.approval("a2", title: "Create another target")]
        let feed = InboxListFeeds.feed(folders: [
            InboxListFeeds.folder(1, kind: .root, parent: nil, title: "Inbox", count: 3, waiting: 0),
            InboxListFeeds.folder(2, kind: .approvals, title: "Needs approval", count: 2, waiting: 2)
        ], cards: plain + waiting)
        let tower = try FeedCaseTransport.serving(feed, pool: manager.dbPool)

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { await tower.badge() }
        await vm.loadInitial()
        await Self.settleBadge(vm)

        XCTAssertEqual(vm.inboxStripCount, 2, "the two approvals; the three unread plain cards count nothing")
    }

    /// A message written out of this pool's sight (another connection, as
    /// the daemon's writes are) reaches the badge through the Inbox read's
    /// `onFeedRefreshed`, the hook AppState wires to the counts' refresh:
    /// the badge reads Go's feed with the write in it. The message waits on
    /// nothing, so the waiting badge stays 0 (Inbox redesign spec §2).
    func testInboxBadgeFollowsAWriteTheObservationNeverSees() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        // Empty; Go's next feed once a message is written.
        let tower = try FeedCaseTransport.seeded("desktop_badge_message_written_elsewhere", pool: manager.dbPool)
        let counts = SidebarCountsViewModel(dbPool: manager.dbPool)
        counts.towerInboxBadge = { await tower.badge() }
        await counts.loadInitial()
        await Self.settleBadge(counts)
        let strip = ActionStripViewModel(dbPool: manager.dbPool, cliRunner: FakeCLIRunner())
        strip.onFeedRefreshed = { await counts.refresh() }
        XCTAssertEqual(counts.inboxStripCount, 0)

        let other = try DatabaseQueue(path: manager.dbPool.path)
        try await other.write { db in
            try TestDatabase.insertInboxItem(db, channelID: "C001", messageTS: "1700000000.000100")
        }
        try other.close()
        XCTAssertEqual(counts.inboxStripCount, 0, "no observation runs")
        XCTAssertTrue(tower.hasNewStep, "the badge has not read the write yet")

        await strip.refresh()
        await Self.settleBadge(counts)
        XCTAssertFalse(tower.hasNewStep, "the Inbox read's hook re-read the badge, the write in it")
        XCTAssertEqual(counts.inboxStripCount, 0, "an unread message is not waiting")
    }

    /// Attention detection turned off (the CLI's config write, which no
    /// observation sees) reaches the badge through `disabledFeatures`:
    /// neither Waiting for me nor the Messages stand-in counts, even on a
    /// row the daemon stopped earlier (the owner's off wins). Since the
    /// badge counts only what waits (Inbox redesign spec §2), the stand-in's
    /// unread message counts nothing while the feature is on either, so the
    /// two states are told apart by which of Go's feeds the badge read.
    func testInboxBadgeCountsNoWaitingForMeWhileAttentionDetectionIsOff() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        // An unread message; Waiting for me stopped by the daemon. Go builds the
        // feed with the Mac's feature switches: one case per setting.
        let stopped = try FeedCaseTransport.seeded("desktop_badge_waiting_for_me_stopped_by_daemon", pool: manager.dbPool)
        let turnedOff = try FeedCaseTransport("desktop_badge_waiting_for_me_turned_off", pool: manager.dbPool)
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { [weak vm] in
            await (vm?.disabledFeatures.contains(InboxFolderQueries.waitingForMeFeatureID) == true ? turnedOff : stopped)
                .badge()
        }
        await vm.loadInitial()
        await Self.settleBadge(vm)
        XCTAssertEqual(vm.inboxStripCount, 0, "stopped by the daemon: the Messages entry stands in, unread, not waiting")
        XCTAssertEqual(stopped.feedReads, 1, "on: the badge reads the feed built with the feature on")
        XCTAssertEqual(turnedOff.feedReads, 0)

        vm.disabledFeatures = [InboxFolderQueries.waitingForMeFeatureID]
        await vm.refresh()
        await Self.settleBadge(vm)
        XCTAssertGreaterThan(turnedOff.feedReads, 0, "off: the badge reads the feed built with the feature off")
        XCTAssertEqual(stopped.feedReads, 1, "and no longer the one built with it on")
        XCTAssertEqual(vm.inboxStripCount, 0, "turned off by the owner: nothing counts")
    }

    /// A tower that never answers (the daemon down, its 15 s failure not yet
    /// due) holds back neither `refresh()` nor the other badges: a write
    /// still moves Catch-Up while the Inbox badge's read waits.
    /// The first load waits for the tower's badge, so the Inbox badge is
    /// right before the splash hides when the daemon answers; a read that
    /// ends without a badge (the link failed) ends the wait and keeps the
    /// last value.
    func testTheFirstLoadWaitsForTheTowersBadge() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { 7 }
        await vm.loadInitial()
        XCTAssertEqual(vm.inboxStripCount, 7, "set when loadInitial returns")

        let failed = SidebarCountsViewModel(dbPool: manager.dbPool)
        failed.towerInboxBadge = { nil }
        await failed.loadInitial()
        XCTAssertEqual(failed.inboxStripCount, 0, "a failed link ends the wait; the badge shows the local count (none here)")
    }

    func testATowerThatNeverAnswersHoldsBackNoOtherBadge() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let gate = BadgeGate()
        addTeardownBlock { await gate.open() } // a failed assertion never leaves the read waiting
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = {
            await gate.wait()
            return 9
        }
        await vm.refresh() // returns while the badge's read waits
        vm.startObserving()
        defer { vm.stopObserving() }
        try await manager.dbPool.write { try Self.insertRecap($0, status: "ready") }
        await untilObserved { vm.catchUpTotalCount == 1 }
        XCTAssertEqual(vm.inboxStripCount, 0, "the tower has not answered")

        await gate.open()
        await Self.settleBadge(vm)
        XCTAssertEqual(vm.inboxStripCount, 9, "the latest read lands once the tower answers")
    }

    func testInboxBadgeIsZeroOnEmptyDB() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.inboxStripCount, 0)
    }

    /// The Digests sidebar badge sums Slack + stream + decision unread — the
    /// same three sources the Digests screen's tab header shows, not Slack
    /// only (owner reversed the v1 Slack-only scoping).
    func testDigestsBadgeCountIncludesStreamAndDecisionUnread() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            // A workspace user (account #1) so fetch() runs its full path,
            // where unreadDigestCount is computed (the no-uid path leaves it 0).
            _ = try TestDatabase.insertSlackAccount(db, currentUserID: "U042")
            // 2 unread Slack digests (insertDigest leaves read_at NULL);
            // distinct channels to clear the (channel,type,period) UNIQUE key.
            try TestDatabase.insertDigest(db, channelID: "C001")
            try TestDatabase.insertDigest(db, channelID: "C002")
            // Stream digests: 1 unread, 1 read.
            _ = try TestDatabase.insertStreamDigest(db, readAt: nil)
            _ = try TestDatabase.insertStreamDigest(db, readAt: "2026-06-20T00:00:00Z")
            // Decisions: 1 never-seen (unread), 1 seen (read),
            // 1 seen-but-re-flagged (unread).
            _ = try TestDatabase.insertIdea(db, kind: "decision", seenAt: nil)
            _ = try TestDatabase.insertIdea(db, kind: "decision", seenAt: "2026-06-20T00:00:00Z")
            _ = try TestDatabase.insertIdea(
                db, kind: "decision", needsReview: true, seenAt: "2026-06-20T00:00:00Z"
            )
            // A non-decision idea must NOT contribute to the decision unread.
            _ = try TestDatabase.insertIdea(db, kind: "idea", status: "proposed")
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.unreadDigestCount, 2)
        XCTAssertEqual(vm.unreadStreamCount, 1)
        XCTAssertEqual(vm.unreadDecisionCount, 2)
        XCTAssertEqual(vm.digestsBadgeCount, 2 + 1 + 2)
        XCTAssertEqual(
            vm.digestsBadgeCount,
            vm.unreadDigestCount + vm.unreadStreamCount + vm.unreadDecisionCount
        )
    }

    func testDigestsBadgeCountIsZeroOnEmptyDB() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.digestsBadgeCount, 0)
    }

    // MARK: - Owner (OWNER-01)

    /// A Google-only install has an owner, so the owner-gated counts (tracks,
    /// targets) are real — before OWNER-01 they zeroed out without Slack.
    func testOwner01GoogleOnlyInstallCountsTracks() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@x.com")
            try TestDatabase.insertTrack(db, text: "Ship it", hasUpdates: true)
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.totalTrackCount, 1)
        XCTAssertEqual(vm.updatedTrackCount, 1)
        XCTAssertEqual(vm.recommendationCount, 0, "channel recommendations need a Slack owner")
    }

    /// The recommendations badge uses the value signals the Statistics
    /// screen uses: a pending Inbox item blocks the bot channel's suggestion in both.
    func testRecommendationBadgeHonoursValueSignals() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, currentUserID: "U042")
            try TestDatabase.insertChannel(db, id: "C001", name: "alerts")
            for i in 0..<60 {
                try TestDatabase.insertMessage(db, channelID: "C001", ts: String(format: "1700000%03d.000000", i),
                                               userID: "", text: "alert")
            }
        }
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()
        XCTAssertEqual(vm.recommendationCount, 1, "a bot channel is suggested for Stop syncing")

        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertInboxItem(db, channelID: "C001", messageTS: "1700000001.000000")
        }
        let blocked = SidebarCountsViewModel(dbPool: manager.dbPool)
        await blocked.loadInitial()
        XCTAssertEqual(blocked.recommendationCount, 0, "the pending Inbox item blocks it, as on the screen")
    }

    /// BEHAVIOR PROJ-01 — the Targets sidebar badge (activeTaskCount /
    /// overdueTaskCount) never counts a project target.
    func testProj01_TargetsBadgeIgnoresProjectTargets() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, currentUserID: "U042")
            try db.execute(sql: "INSERT INTO projects (name, folder_path) VALUES ('acme', '/tmp/acme')")
            let projectID = db.lastInsertedRowID
            _ = try TestDatabase.insertTarget(db, text: "Ordinary", dueDate: "2020-01-01T09:00")
            let boardTarget = try TestDatabase.insertTarget(db, text: "Board", dueDate: "2020-01-01T09:00", sourceType: "chat")
            try db.execute(sql: "UPDATE targets SET project_id = ? WHERE id = ?", arguments: [projectID, boardTarget])
        }

        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()

        XCTAssertEqual(vm.activeTaskCount, 1)
        XCTAssertEqual(vm.overdueTaskCount, 1)
    }

    // MARK: - Observation restart (board #526)

    /// One read error used to end the observation for good, freezing every
    /// badge until a relaunch. Now it starts again after the backoff pause
    /// and reloads the counts, so a change made meanwhile shows.
    func testAFailedObservationStartsAgainAndReloadsTheCounts() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let starts = Tally()
        let vm = SidebarCountsViewModel(
            dbPool: manager.dbPool,
            changes: { _ in
                let start = starts.bump()
                return AsyncThrowingStream { continuation in
                    // The first start fails at once; the restart delivers
                    // its start value and stays open.
                    if start == 1 {
                        continuation.finish(throwing: CocoaError(.fileReadUnknown))
                    } else {
                        continuation.yield()
                    }
                }
            },
            backoff: RestartBackoff(first: .milliseconds(10)),
            pause: { _ in } // swiftlint:disable:this trailing_closure
        )
        await vm.loadInitial()
        XCTAssertEqual(vm.catchUpTotalCount, 0)
        try await manager.dbPool.write { try Self.insertRecap($0, status: "ready") }

        vm.startObserving()
        defer { vm.stopObserving() }
        await untilObserved { vm.catchUpTotalCount == 1 } // the restart's first value reloads the counts
        XCTAssertEqual(starts.value, 2, "observing again after the pause, and only once")
    }

    /// The live observation follows this process's writes, one made right
    /// after the start included (it may land in the start's own value).
    func testTheTableObservationRefreshesOnAWrite() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        await vm.loadInitial()
        vm.startObserving()
        defer { vm.stopObserving() }
        try await manager.dbPool.write { try Self.insertRecap($0, status: "ready") }
        await untilObserved { vm.catchUpTotalCount == 1 }
    }

    /// A write to `automations` (Waiting for me turned off in this process)
    /// re-reads the badge: the observation tracks the table. The stand-in's
    /// unread message waits on nothing, so the waiting badge is 0 before and
    /// after (Inbox redesign spec §2); the re-read is what is checked.
    func testTheTableObservationRefreshesOnAnAutomationsWrite() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        // An unread message; Waiting for me on, no run yet; Go's next feed once it is turned off.
        let tower = try FeedCaseTransport.seeded("desktop_badge_waiting_for_me_disabled_in_process",
                                                 pool: manager.dbPool)
        let changes = PulledChanges()
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool) { changes.changes($0) }
        vm.towerInboxBadge = { await tower.badge() }
        await vm.loadInitial()
        await Self.settleBadge(vm)
        XCTAssertEqual(vm.inboxStripCount, 0, "no run yet: the Messages entry stands in, unread, not waiting")
        vm.startObserving()
        defer { vm.stopObserving() }
        // The start's own value lands first (the view model asks for the
        // next one once it applied it), so only the write can re-count.
        await changes.pulls.until(2)
        await Self.settleBadge(vm)
        XCTAssertFalse(tower.hasNewStep)
        try await manager.dbPool.write { db in
            try db.execute(sql: "UPDATE automations SET enabled = 0 WHERE builtin_id = 'waiting-for-me'")
        }
        // Turned off: the badge is read again without another table's write
        // (the ask for the next value means this one was applied).
        await changes.pulls.until(3)
        await Self.settleBadge(vm)
        XCTAssertFalse(tower.hasNewStep, "the badge read the feed the write made")
        XCTAssertEqual(vm.inboxStripCount, 0)
    }

    /// Every start delivers a value, so an error right after each start must
    /// keep doubling the pause; a delivered change resets it.
    func testTheBackoffDoublesWhenEachStartFailsAfterItsFirstValue() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let starts = Tally()
        let pauses = OSAllocatedUnfairLock<[Duration]>(initialState: [])
        let vm = SidebarCountsViewModel(
            dbPool: manager.dbPool,
            changes: { _ in
                let start = starts.bump()
                return AsyncThrowingStream { continuation in
                    continuation.yield()
                    // The fourth run delivers a change too, then fails.
                    if start == 4 { continuation.yield() }
                    if start <= 4 { continuation.finish(throwing: CocoaError(.fileReadUnknown)) }
                }
            },
            backoff: RestartBackoff(first: .seconds(2), max: .seconds(60)),
            // Labelled, like the `changes:` closure above it.
            pause: { duration in pauses.withLock { $0.append(duration) } } // swiftlint:disable:this trailing_closure
        )
        vm.startObserving()
        defer { vm.stopObserving() }
        // Each pause is taken before the start it leads to.
        await starts.until(5)

        XCTAssertEqual(pauses.withLock { $0 }, [.seconds(2), .seconds(4), .seconds(8), .seconds(2)])
    }
}

/// A wait the test opens: a tower read that does not answer until then.
private actor BadgeGate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}

// MARK: - New-only badge and its local fallback (Home switches spec, "Inbox badge counts only New")

extension SidebarCountsViewModelTests {
    /// Two proposals waiting on the owner and two due reminders: the local
    /// count of everything waiting, with no age split, is 4.
    private static func seedLocalFour(_ pool: DatabasePool) async throws {
        let dueAt = ISO8601DateFormatter().string(from: Date().addingTimeInterval(-3600))
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "turn-1")
            try TestDatabase.insertAgentAction(db, turnID: "turn-2")
            for ref in ["C1@1", "C2@2"] {
                try db.execute(sql: """
                    INSERT INTO reminders (message_ref, note, remind_at, status) VALUES (?, 'note', ?, 'pending')
                    """, arguments: [ref, dueAt])
            }
        }
    }

    func testBadgeFallsBackToLocalCountBeforeTower() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try await Self.seedLocalFour(manager.dbPool)
        let gate = BadgeGate()
        addTeardownBlock { await gate.open() }
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = {
            await gate.wait()
            return 3
        }
        await vm.refresh() // returns while the tower's read waits

        XCTAssertEqual(vm.inboxStripCount, 4, "before the tower answers: everything waiting, New and Older together")
    }

    func testBadgeShowsNewCountAfterTowerAnswers() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try await Self.seedLocalFour(manager.dbPool)
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { 3 }
        await vm.loadInitial()

        XCTAssertEqual(vm.inboxStripCount, 3, "Go's New count replaces the local count")
    }

    func testBadgeFallsBackToLocalCountWhenTowerFails() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try await Self.seedLocalFour(manager.dbPool)
        let answers = ScriptedBadges([3, nil, 2])
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool)
        vm.towerInboxBadge = { answers.next() }
        await vm.loadInitial()
        XCTAssertEqual(vm.inboxStripCount, 3)

        await vm.refresh()
        await Self.settleBadge(vm)
        XCTAssertEqual(vm.inboxStripCount, 4, "a failed read shows the local count: never 0, never the stale 3")

        await vm.refresh()
        await Self.settleBadge(vm)
        XCTAssertEqual(vm.inboxStripCount, 2, "the next successful read shows Go's New count again")
    }

    func testBadgeTickRereadsTheTower() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let answers = ScriptedBadges([3, 5])
        let ticks = HandOpenedSleeps()
        // No table change ever arrives: only the tick re-reads the tower.
        let noChanges: SidebarCountsViewModel.Changes = { _ in AsyncThrowingStream { _ in } }
        let vm = SidebarCountsViewModel(dbPool: manager.dbPool, changes: noChanges)
        vm.towerBadgeTickSleep = { _ in await ticks.sleep() }
        vm.towerInboxBadge = { answers.next() }
        await vm.loadInitial()
        XCTAssertEqual(vm.inboxStripCount, 3)

        vm.startObserving()
        defer { vm.stopObserving() }
        await ticks.untilCalled(1)
        XCTAssertEqual(answers.calls, 1, "the tick waits before its first read")
        ticks.open()
        await ticks.untilCalled(2) // the next sleep begins after the tick's read was asked for
        await Self.settleBadge(vm)

        XCTAssertEqual(answers.calls, 2, "load + one tick")
        XCTAssertEqual(vm.inboxStripCount, 5, "the tick's answer is shown")
        XCTAssertEqual(SidebarCountsViewModel.towerBadgeTick, .seconds(300))
    }
}

/// Tower badge answers in order (nil = a failed read); past the end, nil.
@MainActor
private final class ScriptedBadges {
    private var answers: [Int?]
    private(set) var calls = 0

    init(_ answers: [Int?]) { self.answers = answers }

    func next() -> Int? {
        calls += 1
        return answers.isEmpty ? nil : answers.removeFirst()
    }
}
