import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Session titles Go writes while the list is on screen.
extension WorkbenchesViewModelSessionsTests {
    /// Board #2464: `set_session_target` names a session bound later after its
    /// target in the database; the title poll shows it without a title call.
    func testATitleGoWroteShowsOnTheNextTitlePoll() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        await vm.reload()
        vm.selectedWorkbenchID = p
        await vm.newSession(projectID: p)
        let row = try XCTUnwrap(vm.sessions.first)
        let target = try await pool.write { try TestDatabase.insertWorkbenchTarget($0, projectID: p, text: "Ship it") }
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET target_id = ?, title = 'Ship it' WHERE id = ?",
                           arguments: [target, row.id])
        }
        titleCalls = []

        await vm.refreshTitles()

        XCTAssertEqual(vm.sessions.first?.title, "Ship it")
        XCTAssertTrue(titleCalls.isEmpty, "a target-bound session asks for no AI title")
    }

    /// A poll over a title nothing changed reads no list again.
    func testAnUnchangedTitleCausesNoReload() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        await vm.reload()
        vm.selectedWorkbenchID = p
        await vm.newSession(projectID: p)
        let loads = vm.workbenchLoads[p]?.started

        await vm.refreshTitles()

        XCTAssertEqual(vm.workbenchLoads[p]?.started, loads)
    }

    /// A session that is not running shows a title Go wrote too: the poll
    /// compares every listed row, not only the live ones.
    func testANotRunningRowShowsATitleGoWrote() async throws {
        let p = try await workbenchWithFolder()
        let row = try await insertSession(.init(projectID: p, kind: .claude, title: "New session · 21:38",
                                                folderPath: acme, claudeSessionID: UUID().uuidString.lowercased()))
        let vm = makeVM()
        await vm.reload()
        vm.selectedWorkbenchID = p
        await vm.loadSessions(projectID: p)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET title = 'Ship it' WHERE id = ?", arguments: [row.id])
        }

        await vm.refreshTitles()

        XCTAssertEqual(vm.session(row.id, projectID: p)?.title, "Ship it")
    }

    /// Board #2464: an owner rename is not derived from a target, so a later
    /// binding keeps it.
    func testAnOwnerRenameClearsTheTitleTarget() async throws {
        let p = try await workbenchWithFolder()
        let row = try await insertSession(.init(projectID: p, kind: .claude, title: "Ship it",
                                                folderPath: acme, claudeSessionID: UUID().uuidString.lowercased()))
        let target = try await pool.write { try TestDatabase.insertWorkbenchTarget($0, projectID: p, text: "Ship it") }
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET title_target_id = ? WHERE id = ?", arguments: [target, row.id])
            try TerminalSessionQueries.rename(db, id: row.id, title: "Mine")
        }
        let stored = try await pool.read { db in
            try Row.fetchOne(db, sql: "SELECT title_source, title_target_id FROM terminal_sessions WHERE id = ?",
                             arguments: [row.id])
        }
        XCTAssertEqual(stored?["title_source"], "user")
        XCTAssertNil(stored?["title_target_id"] as Int64?)
    }
}
