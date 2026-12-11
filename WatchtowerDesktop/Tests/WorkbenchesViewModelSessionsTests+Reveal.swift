import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Open #N from the project console (#2731 §4.2): the session goes on screen,
/// read first when the list does not hold it yet, and nothing is started.
extension WorkbenchesViewModelSessionsTests {
    /// The console's Open #N: a stopped session created after the last read
    /// is read, shown and not started; a gone one is reported gone, with no
    /// other session put in its place.
    func testRevealSessionOnlyReadsFirstAndStartsNothing() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let live = try await liveSession(p, "live")
        await vm.open(live)
        let stopped = try await insertSession(.init(
            projectID: p, kind: .claude, title: "stopped", folderPath: acme,
            claudeSessionID: UUID().uuidString.lowercased()
        ))
        XCTAssertNil(vm.terminalSessions[p]?.first { $0.id == stopped.id }, "created after the last read")
        let launchesBefore = launches.count

        let shown = await vm.revealSessionOnly(projectID: p, sessionID: stopped.id)
        XCTAssertEqual(shown, .shown)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(stopped.id)])
        XCTAssertEqual(launches.count, launchesBefore, "Open #N never resumes a session")

        let gone = try await liveSession(p, "gone")
        try await pool.write { try TerminalSessionQueries.delete($0, id: gone.id) }
        let missing = await vm.revealSessionOnly(projectID: p, sessionID: gone.id)
        XCTAssertEqual(missing, .gone)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(stopped.id)], "nothing in its place")
    }

    /// A cached row deleted by another process is read again: gone, not shown.
    func testRevealSessionOnlyRereadsACachedRow() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let row = try await liveSession(p, "cached")
        _ = await vm.loadSessions(projectID: p)
        XCTAssertNotNil(vm.terminalSessions[p]?.first { $0.id == row.id }, "cached")
        try await pool.write { try TerminalSessionQueries.delete($0, id: row.id) }

        let found = await vm.revealSessionOnly(projectID: p, sessionID: row.id)
        XCTAssertEqual(found, .gone)
        XCTAssertFalse(vm.layout(projectID: p).visiblePanes.contains(.session(row.id)))
    }

    /// A running session is placed, not opened: its row is not touched, so
    /// no resume path (`open` → `activate`) runs.
    func testRevealSessionOnlyNeverOpensALiveSession() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let live = try await liveSession(p, "live")
        await vm.open(live)
        let other = try await liveSession(p, "other")
        await vm.open(other)
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET last_active_at = '2026-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [live.id])
        }

        let shown = await vm.revealSessionOnly(projectID: p, sessionID: live.id)
        XCTAssertEqual(shown, .shown)
        XCTAssertTrue(vm.layout(projectID: p).visiblePanes.contains(.session(live.id)))
        let stamp = try await pool.read {
            try String.fetchOne($0, sql: "SELECT last_active_at FROM terminal_sessions WHERE id = ?", arguments: [live.id])
        }
        XCTAssertEqual(stamp, "2026-01-01T00:00:00Z", "Open #N never goes through open()")
    }

    /// A click taken while Open #N reads the sessions wins: the reveal
    /// takes its ticket at entry and moves nothing once superseded.
    func testRevealSessionOnlyYieldsToALaterSwitch() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let first = try await liveSession(p, "first")
        await vm.open(first)
        let stopped = try await insertSession(.init(
            projectID: p, kind: .claude, title: "stopped", folderPath: acme,
            claudeSessionID: UUID().uuidString.lowercased()
        ))
        let before = vm.layout(projectID: p).visiblePanes
        let gate = gateSessionReads(vm)

        let reveal = Task { await vm.revealSessionOnly(projectID: p, sessionID: stopped.id) }
        try await yieldUntil { gate.waiting != nil }
        _ = vm.beginSwitch(projectID: p)
        gate.waiting?.resume()
        let found = await reveal.value
        XCTAssertEqual(found, .superseded)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, before, "the later click keeps the screen")
    }

    /// The owner went to another workbench while Open #N read: the session's
    /// pane is placed in its own workbench, which is not reselected.
    func testRevealSessionOnlyKeepsTheWorkbenchTheOwnerMovedTo() async throws {
        let p = try await workbenchWithFolder()
        let other = try await workbenchWithFolder("other")
        let vm = makeVM()
        let stopped = try await insertSession(.init(
            projectID: p, kind: .claude, title: "stopped", folderPath: acme,
            claudeSessionID: UUID().uuidString.lowercased()
        ))
        vm.drill(into: p)
        let gate = gateSessionReads(vm)

        let reveal = Task { await vm.revealSessionOnly(projectID: p, sessionID: stopped.id) }
        try await yieldUntil { gate.waiting != nil }
        vm.drill(into: other)
        gate.waiting?.resume()
        let found = await reveal.value
        XCTAssertEqual(found, .superseded)
        XCTAssertEqual(vm.selectedWorkbenchID, other, "the owner's later choice stays")
        XCTAssertTrue(vm.layout(projectID: p).visiblePanes.contains(.session(stopped.id)), "placed for his return")
    }

    /// Holds the next sessions read until the test resumes it.
    private func gateSessionReads(_ vm: WorkbenchesViewModel) -> SessionReadGate {
        let gate = SessionReadGate()
        let read = vm.readWorkbenchSessions
        vm.readWorkbenchSessions = { projectID in
            if gate.waiting == nil, !gate.used {
                gate.used = true
                await withCheckedContinuation { gate.waiting = $0 }
            }
            return try await read(projectID)
        }
        return gate
    }

    /// A merge card's Open PR is the PR of the repository its item was queued
    /// for: an attached folder's #12 never opens the home repository's #12,
    /// and a final merge (no session) is the home folder's. Each remote is
    /// read once, so the console's tick reads nothing more.
    func testMergePullRequestUsesTheItemsFolder() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let reads = try await seedMergeItems(p, vm: vm)
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 501, number: 12), "not read yet")
        await vm.loadMergeRepositories(try await mergeFeed(p))
        XCTAssertEqual(vm.pullRequestURL(mergeItemID: 501, number: 12)?.absoluteString,
                       "https://github.com/acme/side/pull/12", "the attached folder's PR")
        XCTAssertEqual(vm.pullRequestURL(mergeItemID: 502, number: 12)?.absoluteString,
                       "https://github.com/acme/web/pull/12", "a final merge: the home folder's PR")
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 999, number: 12), "no such item: no Open PR")
        await vm.loadMergeRepositories(try await mergeFeed(p))
        XCTAssertEqual(reads.count, 2, "every remote is read once")
    }

    /// A requeued item pinned to another folder opens that folder's PR: the
    /// folder comes with each feed read, never from an earlier one.
    func testRequeuedMergeOpensItsNewFolder() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        await vm.loadMergeRepositories(try await mergeFeed(p))
        try await pool.write { try $0.execute(sql: "UPDATE watchman_items SET workbench_folder_id = NULL WHERE id = 501") }
        await vm.loadMergeRepositories(try await mergeFeed(p))
        XCTAssertEqual(vm.pullRequestURL(mergeItemID: 501, number: 12)?.absoluteString,
                       "https://github.com/acme/web/pull/12", "requeued for the home folder")
    }

    /// A pinned folder whose row is gone has no Open PR (Go's `itemFolder`
    /// errors then), never the home repository's.
    func testMergeWithAGoneFolderHasNoPullRequest() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        try await pool.write { try $0.execute(sql: "UPDATE watchman_items SET workbench_folder_id = 88 WHERE id = 501") }
        await vm.loadMergeRepositories(try await mergeFeed(p))
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 501, number: 12), "the pinned folder is gone")
        XCTAssertNotNil(vm.pullRequestURL(mergeItemID: 502, number: 12))
    }

    /// The remote already read, the folder landing is what shows Open PR:
    /// the view watching `pullRequestURL` is told.
    func testMergeFolderLandingRedrawsOpenPR() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        _ = try await seedMergeItems(p, vm: vm)
        let entries = try await mergeFeed(p)
        let home = try XCTUnwrap(entries.first { $0.merge?.itemID == 502 }?.mergeFolder)
        vm.folderGitHubRepositories[home] = .some(URL(string: "https://github.com/acme/web"))
        await vm.loadMergeRepositories(entries.filter { $0.merge?.itemID != 502 })
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 502, number: 12))
        let changed = ChangeFlag()
        withObservationTracking {
            _ = vm.pullRequestURL(mergeItemID: 502, number: 12)
        } onChange: {
            changed.fired = true
        }
        await vm.loadMergeRepositories(entries)
        XCTAssertTrue(changed.fired, "Open PR is redrawn")
        XCTAssertNotNil(vm.pullRequestURL(mergeItemID: 502, number: 12))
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
            return url.path.hasSuffix("/side") ? "git@github.com:acme/side.git" : "git@github.com:acme/web.git" // leak-check:allow
        }
        return reads
    }

    private func mergeFeed(_ p: Int64) async throws -> [OrchestratorFeedEntry] {
        try await pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: p, since: Date(timeIntervalSince1970: 0)) }
    }
}

private final class RemoteReads {
    var count = 0
}

private final class ChangeFlag: @unchecked Sendable {
    var fired = false
}

@MainActor
private final class SessionReadGate {
    var waiting: CheckedContinuation<Void, Never>?
    var used = false
}
