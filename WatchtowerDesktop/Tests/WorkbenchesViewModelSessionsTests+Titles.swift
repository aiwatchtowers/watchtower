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
}
