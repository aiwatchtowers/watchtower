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

        let reveal = Task { await vm.revealSessionOnly(projectID: p, sessionID: stopped.id) }
        await Task.yield()
        _ = vm.beginSwitch(projectID: p)
        let found = await reveal.value
        XCTAssertEqual(found, .superseded)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, before, "the later click keeps the screen")
    }

    /// A merge card's Open PR is the PR of the repository its session works
    /// in: an attached folder's #12 never opens the home repository's #12.
    func testMergePullRequestUsesTheSessionsRepository() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let side = folder.appendingPathComponent("side").path
        let home = try await liveSession(p, "home")
        let attached = try await insertSession(.init(
            projectID: p, kind: .claude, title: "attached", folderPath: side, claudeSessionID: UUID().uuidString.lowercased()
        ))
        vm.readOriginRemote = { url in
            url.path.hasSuffix("/side") ? "git@github.com:acme/side.git" : "git@github.com:acme/web.git" // leak-check:allow
        }
        _ = await vm.loadSessions(projectID: p)
        XCTAssertNil(vm.pullRequestURL(projectID: p, sessionID: attached.id, number: 12), "not read yet")
        await vm.loadGitHubRepositories(projectID: p, sessionIDs: [attached.id, home.id, 999])
        XCTAssertEqual(vm.pullRequestURL(projectID: p, sessionID: attached.id, number: 12)?.absoluteString,
                       "https://github.com/acme/side/pull/12")
        XCTAssertEqual(vm.pullRequestURL(projectID: p, sessionID: home.id, number: 12)?.absoluteString,
                       "https://github.com/acme/web/pull/12")
        XCTAssertNil(vm.pullRequestURL(projectID: p, sessionID: 999, number: 12), "an unknown session: no Open PR")
    }
}
