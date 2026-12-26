import GRDB
import XCTest
import WatchtowerTestSupport
@testable import WatchtowerCore

/// The Watchman route (`openWatchmanJournal`, #3058) against a tower feed
/// that lands after it: the route stays pending until a feed lists the
/// Watchman entry, then selects it; any other navigation drops it.
@MainActor
final class InboxWatchmanRouteTests: XCTestCase {
    private var path = ""
    private let suite = "InboxWatchmanRouteTests.\(UUID().uuidString)"

    override func tearDown() {
        if !path.isEmpty { TestDatabase.cleanup(path: path) }
        UserDefaults.standard.removePersistentDomain(forName: suite)
        super.tearDown()
    }

    private func seeded() async throws -> (DatabasePool, ActionStripViewModel) {
        let (pool, path) = try TestDatabase.createPool()
        self.path = path
        _ = try await pool.write { db in try InboxFolderFixtures.seed(db) }
        let defaults = UserDefaults(suiteName: suite) ?? .standard
        defaults.removePersistentDomain(forName: suite)
        // Labeled: a trailing closure would bind to `automationsWake`.
        // swiftlint:disable:next trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults, clock: { Date() })
        return (pool, vm)
    }

    func testListedAtOnceSelectsWatchman() async throws {
        let (pool, vm) = try await seeded()
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.watchman]))

        await vm.open(folder: nil, select: .watchman)

        assertShowsWatchman(vm)
    }

    /// The pane, not only the folder's selection, is on the Watchman entry.
    private func assertShowsWatchman(_ vm: ActionStripViewModel, line: UInt = #line) {
        XCTAssertEqual(vm.entrySelection, InboxFolderEntry.watchman.id, line: line)
        XCTAssertNotNil(vm.selectedEntryID, "the list's row is selected", line: line)
        XCTAssertEqual(vm.selectedCardEntry?.id, InboxFolderEntry.watchman.id, "the pane shows it", line: line)
    }

    /// The first feed comes after the route: it still ends on Watchman.
    func testDelayedFirstFeedStillSelectsWatchman() async throws {
        let (pool, vm) = try await seeded()

        await vm.open(folder: nil, select: .watchman)
        XCTAssertNil(vm.entrySelection, "no feed yet: nothing listed, nothing selected")

        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.watchman]))
        assertShowsWatchman(vm)
    }

    /// A feed without the entry keeps the route waiting for the next one.
    func testFeedWithoutTheEntryKeepsTheRoutePending() async throws {
        let (pool, vm) = try await seeded()

        await vm.open(folder: nil, select: .watchman)
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.day("2026-11-16")]))
        XCTAssertNotEqual(vm.entrySelection, InboxFolderEntry.watchman.id)

        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.day("2026-11-16"), .watchman]))
        assertShowsWatchman(vm)
    }

    /// The feed came while the local read failed (nothing listed): the
    /// local read that lands afterwards finishes the route.
    func testLocalReadAfterTheFeedSettlesTheRoute() async throws {
        let (pool, vm) = try await seeded()
        try await pool.write { db in
            try db.execute(sql: "ALTER TABLE automations RENAME TO automations_kept")
            try db.execute(sql: "CREATE VIEW automations AS SELECT 1 AS unrelated")
        }

        await vm.open(folder: nil, select: .watchman)
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.day("2026-11-16"), .watchman]))
        XCTAssertFalse(vm.hasRead, "the local read still fails")

        try await pool.write { db in
            try db.execute(sql: "DROP VIEW automations")
            try db.execute(sql: "ALTER TABLE automations_kept RENAME TO automations")
        }
        await vm.refresh()
        XCTAssertTrue(vm.hasRead)
        assertShowsWatchman(vm)
    }

    /// The owner picks a filter while the route still awaits its read: the
    /// resumed route does not wait on, so a later feed selects nothing.
    func testDropWhileTheRouteAwaitsItsRead() async throws {
        let (pool, vm) = try await seeded()

        // Main-actor jobs run in order: the route starts and suspends in its
        // read, then the filter pick runs, then the route resumes.
        let route = Task { await vm.open(folder: nil, select: .watchman) }
        let pick = Task { vm.setListFilter(.all) }
        await route.value
        await pick.value

        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.day("2026-11-16"), .watchman]))
        XCTAssertNotEqual(vm.entrySelection, InboxFolderEntry.watchman.id)
    }

    /// The owner went elsewhere before the feed: the late feed leaves the owner's pick.
    func testOtherNavigationDropsThePendingRoute() async throws {
        let (pool, vm) = try await seeded()

        await vm.open(folder: nil, select: .watchman)
        vm.setListFilter(.all)
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.watchman]))
        XCTAssertNotEqual(vm.entrySelection, InboxFolderEntry.watchman.id)

        await vm.showFeed(try TestInboxFeeds.feed(pool))
        await vm.open(folder: nil, select: .watchman)
        await vm.selectEntry(nil)
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.watchman]))
        XCTAssertNotEqual(vm.entrySelection, InboxFolderEntry.watchman.id)

        await vm.showFeed(try TestInboxFeeds.feed(pool))
        await vm.open(folder: nil, select: .watchman)
        vm.setOnScreen(false)
        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [.watchman]))
        XCTAssertNotEqual(vm.entrySelection, InboxFolderEntry.watchman.id)
    }
}
