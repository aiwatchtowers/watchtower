import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// A Watchman merge card's Open PR (#2731 §4.2): the PR of the repository
/// its item was queued for. The cards live in the Inbox's journal (#3058).
extension WorkbenchesViewModelSessionsTests {
    /// A merge card's Open PR is the PR of the repository its item was queued
    /// for: an attached folder's #12 never opens the home repository's #12,
    /// and a final merge (no session) is the home folder's. Each remote is
    /// read once, so the journal's next read reads nothing more.
    func testMergePullRequestUsesTheItemsFolder() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let reads = try await seedMergeItems(p, vm: vm)
        let feed = try await mergeFeed(p)
        XCTAssertNil(openPR(vm, feed, 501), "not read yet")
        await vm.loadMergeRepositories(feed)
        XCTAssertEqual(openPR(vm, feed, 501), "https://github.com/acme/side/pull/12", "the attached folder's PR")
        XCTAssertEqual(openPR(vm, feed, 502), "https://github.com/acme/web/pull/12", "a final merge: the home folder's PR")
        await vm.loadMergeRepositories(try await mergeFeed(p))
        XCTAssertEqual(reads.count, 2, "every remote is read once")
    }

    /// A requeued item pinned to another folder: the card of the new read
    /// carries its new folder, so Open PR waits for that folder's remote
    /// (never the old repository with the new number), then opens it.
    func testRequeuedMergeOpensItsNewFolder() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        await vm.loadMergeRepositories(try await mergeFeed(p))
        let other = folder.appendingPathComponent("other").path
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
                VALUES (78, ?, ?, 2, 'owner', 'other')
                """, arguments: [p, other])
            try db.execute(sql: "UPDATE watchman_items SET workbench_folder_id = 78 WHERE id = 501")
        }
        let requeued = try await mergeFeed(p)
        XCTAssertNil(openPR(vm, requeued, 501), "the new folder's remote is unread: no Open PR")
        await vm.loadMergeRepositories(requeued)
        XCTAssertEqual(openPR(vm, requeued, 501), "https://github.com/acme/other/pull/12", "the new folder's PR")
    }

    /// A pinned folder whose row is gone has no Open PR (Go's `itemFolder`
    /// errors then), never the home repository's.
    func testMergeWithAGoneFolderHasNoPullRequest() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        try await pool.write { try $0.execute(sql: "UPDATE watchman_items SET workbench_folder_id = 88 WHERE id = 501") }
        let feed = try await mergeFeed(p)
        await vm.loadMergeRepositories(feed)
        XCTAssertNil(openPR(vm, feed, 501), "the pinned folder is gone")
        XCTAssertNotNil(openPR(vm, feed, 502))
    }

    /// A read with no merge card (the journal scoped elsewhere) leaves the
    /// Open PR already read in place.
    func testAReadWithoutMergesKeepsPullRequests() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        let feed = try await mergeFeed(p)
        await vm.loadMergeRepositories(feed)
        await vm.loadMergeRepositories([])   // a read with no merge cards
        XCTAssertEqual(openPR(vm, feed, 501), "https://github.com/acme/side/pull/12")
        XCTAssertEqual(openPR(vm, feed, 502), "https://github.com/acme/web/pull/12")
    }

    /// A notice's task (#1397): in the panel of the session that shows the Watchman view of its goal; on the Board when
    /// Watchman has none.
    func testATaskNoticeOpensItsPanelOrTheBoard() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let session = try await liveSession(p, "lead")
        let lead = try await liveSession(p, "goal")
        let (goal, task, loose) = try await pool.write { db -> (Int64, Int64, Int64) in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: p, text: "Goal")
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: p, text: "Task", parentID: goal)
            let loose = try TestDatabase.insertWorkbenchTarget(db, projectID: p, text: "Loose")
            try TestDatabase.setSessionTarget(db, session: lead.id, target: goal)
            try TestDatabase.setSessionTarget(db, session: session.id, target: task)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            return (goal, task, loose)
        }
        let route = { (id: Int64) in WorkbenchRoute(projectID: p, pane: .task, subjectID: id) }
        await vm.reveal(route(task))?.value
        XCTAssertEqual(vm.boardFocus[p], task, "nothing is handed over")
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.board])

        // The goal's session alone, then every session under the goal: the one on the goal shows the view for both.
        for (scope, id, shown) in [("session", lead.id, lead.id), ("target", goal, lead.id)] {
            try await pool.write { try TestDatabase.armWatchman($0, scope, id) }
            let armings = try await pool.read { try WatchmanArmingQueries.armedSessions($0) }
            let center = WatchmanCenter(runner: FakeCLIRunner(stdout: Data()), armings: armings)
            vm.watchman = center
            _ = vm.takeBoardFocus(projectID: p)
            await vm.reveal(route(task))?.value
            XCTAssertNil(vm.boardFocus[p])
            XCTAssertEqual(vm.takeWatchmanTask(sessionID: shown), task)
            XCTAssertNil(vm.takeWatchmanTask(sessionID: shown), "once")
            XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.sessionWatchman(shown)])
            withExtendedLifetime(center) {} // the view model holds it weakly
        }
        await vm.reveal(route(loose))?.value
        XCTAssertEqual(vm.boardFocus[p], loose, "no goal is over it")
    }

    /// The database says Watchman has the session, the app does not know it yet: its panel is not on screen, so the
    /// Board has the task, and no later visit to the session jumps to it.
    func testATaskWhosePanelDidNotOpenGoesToTheBoard() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let lead = try await liveSession(p, "goal")
        let goal = try await pool.write { db -> Int64 in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: p, text: "Goal")
            try TestDatabase.setSessionTarget(db, session: lead.id, target: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "session", lead.id)
            return goal
        }
        await vm.reveal(WorkbenchRoute(projectID: p, pane: .task, subjectID: goal))?.value
        XCTAssertEqual(vm.boardFocus[p], goal)
        XCTAssertNil(vm.takeWatchmanTask(sessionID: lead.id))
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.board])
    }

    private func openPR(_ vm: WorkbenchesViewModel, _ merges: [WatchmanOwnerMerge], _ item: Int64) -> String? {
        let merge = merges.first { $0.itemID == item }
        return vm.pullRequestURL(folder: merge?.folder, number: 12)?.absoluteString
    }

    /// Items 501 (folder 77, `side`) and 502 (a final merge, the home
    /// folder), both armed and waiting for the owner; the remotes are fakes.
    private func seedMergeItems(_ p: Int64, vm: WorkbenchesViewModel) async throws -> RemoteReads {
        let side = folder.appendingPathComponent("side").path
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
                VALUES (77, ?, ?, 1, 'owner', 'side')
                """, arguments: [p, side])
            try db.execute(sql: """
                INSERT INTO watchman_items
                    (id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, workbench_folder_id,
                     created_at, owner_merge_since)
                VALUES (501, ?, 40, NULL, 'merge', 'session', 40, 77, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z'),
                       (502, ?, NULL, 9, 'merge', 'target', 9, NULL, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')
                """, arguments: [p, p])
            try db.execute(sql: """
                INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by)
                VALUES ('session', 40, '2026-12-01T09:00:00Z', 'cli'), ('target', 9, '2026-12-01T09:00:00Z', 'cli')
                """)
        }
        let reads = RemoteReads()
        vm.readOriginRemote = { url in
            reads.count += 1
            let name = url.lastPathComponent
            return "git@github.com:acme/\(["side", "other"].contains(name) ? name : "web").git" // leak-check:allow
        }
        return reads
    }

    private func mergeFeed(_ p: Int64) async throws -> [WatchmanOwnerMerge] {
        try await pool.read { try WatchmanJournalQueries.ownerMerges($0, workbench: p, session: nil) }
    }
}

private final class RemoteReads {
    var count = 0
}
