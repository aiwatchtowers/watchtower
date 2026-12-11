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
    /// and a final merge (no session) is the home folder's. Each folder and
    /// remote is read once, so the console's tick reads nothing more.
    func testMergePullRequestUsesTheItemsFolder() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let side = folder.appendingPathComponent("side").path
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
                VALUES (77, ?, ?, 1, 'owner', 'side')
                """, arguments: [p, side])
            try db.execute(sql: """
                INSERT INTO watchman_items
                    (id, workbench_id, session_id, kind, ref_kind, ref_id, workbench_folder_id, created_at)
                VALUES (501, ?, 40, 'merge', 'session', 40, 77, '2026-12-01T10:00:00Z'),
                       (502, ?, NULL, 'merge', 'target', 9, NULL, '2026-12-01T10:00:00Z')
                """, arguments: [p, p])
        }
        var reads = 0
        vm.readOriginRemote = { url in
            reads += 1
            return url.path.hasSuffix("/side") ? "git@github.com:acme/side.git" : "git@github.com:acme/web.git" // leak-check:allow
        }
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 501, number: 12), "not read yet")
        await vm.loadMergeRepositories(projectID: p, itemIDs: [501, 502, 999])
        XCTAssertEqual(vm.pullRequestURL(mergeItemID: 501, number: 12)?.absoluteString,
                       "https://github.com/acme/side/pull/12", "the attached folder's PR")
        XCTAssertEqual(vm.pullRequestURL(mergeItemID: 502, number: 12)?.absoluteString,
                       "https://github.com/acme/web/pull/12", "a final merge: the home folder's PR")
        XCTAssertNil(vm.pullRequestURL(mergeItemID: 999, number: 12), "no such item: no Open PR")
        await vm.loadMergeRepositories(projectID: p, itemIDs: [501, 502, 999])
        XCTAssertEqual(reads, 2, "every folder and remote is read once")
    }
}

@MainActor
private final class SessionReadGate {
    var waiting: CheckedContinuation<Void, Never>?
    var used = false
}
