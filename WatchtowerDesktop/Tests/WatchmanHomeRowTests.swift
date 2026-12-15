import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Home's Watchman row: Journal › opens the Inbox's Watchman entry through
/// the one AppState entry point (the project console is gone, #3058).
@MainActor
final class WatchmanHomeRowTests: XCTestCase {
    func testJournalOpensTheInbox() async throws {
        var opened = 0
        let open: () -> Void = { opened += 1 }
        let counts = WatchmanNightCounts(start: .distantPast, decided: 3, unsure: 1, waiting: 0)
        let row = WatchmanHomeRow(counts: counts, onOpen: open)
        try row.inspect().find(button: "Journal ›").tap()
        XCTAssertEqual(opened, 1)

        let appState = AppState.isolated()
        appState.selectedDestination = .home
        await appState.openWatchmanConsole()
        XCTAssertEqual(appState.selectedDestination, .inbox)
        XCTAssertNil(appState.pendingWorkbenchRoute, "no workbench tab opens")
    }
}
