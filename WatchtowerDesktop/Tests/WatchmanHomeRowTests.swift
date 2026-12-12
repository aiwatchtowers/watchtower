import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Home's Watchman row after the journal moved into each project's console
/// (#2731 §4.2): Journal › opens the Watchman tab of the project with the
/// newest twin item, through the one AppState entry point.
@MainActor
final class WatchmanHomeRowTests: XCTestCase {
    func testJournalOpensConsole() async throws {
        var opened = 0
        let open: () -> Void = { opened += 1 }
        let counts = WatchmanNightCounts(start: .distantPast, decided: 3, unsure: 1, waiting: 0)
        let row = WatchmanHomeRow(counts: counts, onOpen: open)
        try row.inspect().find(button: "Journal ›").tap()
        XCTAssertEqual(opened, 1)

        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let ids = try await pool.write { db -> (web: Int64, api: Int64) in
            let api = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
            let web = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            for (ref, (id, at)) in [(web, "2026-12-08T10:00:00Z"), (api, "2026-12-09T10:00:00Z")].enumerated() {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, created_at)
                    VALUES (?, 'ask', 'ask', ?, 'done', ?)
                    """, arguments: [id, ref + 5, at])
            }
            return (web, api)
        }
        let appState = AppState.isolated()
        appState.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        addTeardownBlock { @MainActor in
            appState.workbenchesViewModel?.stop()
            appState.workbenchNotificationCenter?.stop()
        }
        appState.selectedDestination = .home

        await appState.openWatchmanConsole()
        XCTAssertEqual(appState.pendingWorkbenchRoute, WorkbenchRoute(projectID: ids.api, pane: .watchman),
                       "the project with the newest twin item")
        XCTAssertEqual(appState.selectedDestination, .workbench)

        appState.selectedDestination = .home
        await appState.openWatchmanConsole(workbenchID: ids.web)
        XCTAssertEqual(appState.pendingWorkbenchRoute, WorkbenchRoute(projectID: ids.web, pane: .watchman))
    }
}
