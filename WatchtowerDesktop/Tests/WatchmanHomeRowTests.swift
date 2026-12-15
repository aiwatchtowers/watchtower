import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Home's Watchman row: Journal › opens the Inbox's journal through the one
/// AppState entry point (`openWatchmanJournal(session:)`, #3058), and its
/// line counts the merges that wait for the owner.
@MainActor
final class WatchmanHomeRowTests: XCTestCase {
    func testJournalOpensInboxJournal() async throws {
        var opened = 0
        let open: () -> Void = { opened += 1 }
        let counts = WatchmanNightCounts(start: .distantPast, decided: 3, unsure: 1, waiting: 0)
        let row = WatchmanHomeRow(counts: counts, onOpen: open)
        try row.inspect().find(button: "Journal ›").tap()
        XCTAssertEqual(opened, 1)

        let appState = AppState.isolated()
        let journal = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        appState.watchmanJournal = journal
        appState.selectedDestination = .home
        // A session's Journal › narrows it to that session; Home's opens it whole.
        await appState.openWatchmanJournal(session: 62)
        XCTAssertEqual(appState.selectedDestination, .inbox)
        XCTAssertNil(appState.pendingWorkbenchRoute, "no workbench tab opens")
        XCTAssertEqual(journal.session?.id, 62)
        XCTAssertEqual(journal.session?.title, "Session 62")
        await appState.openWatchmanJournal(session: nil)
        XCTAssertEqual(appState.selectedDestination, .inbox)
        XCTAssertNil(journal.session)
    }

    /// Home's Journal › clears a workbench scope picked before (no session
    /// filter was on), so the journal shows every merge Home counted.
    func testHomeJournalClearsAPickedScope() async {
        let appState = AppState.isolated()
        let journal = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        appState.watchmanJournal = journal
        journal.pick(scope: 2)
        XCTAssertEqual(journal.scope, 2)
        await appState.openWatchmanJournal(session: nil)
        XCTAssertNil(journal.scope)
        XCTAssertNil(journal.session)
        XCTAssertEqual(appState.selectedDestination, .inbox)
    }

    /// The merges part is amber like the unsure part, after it.
    func testMergesPartFollowsTheNight() {
        var counts = WatchmanNightCounts(start: .distantPast, decided: 4, unsure: 1, waiting: 0)
        counts.merges = 2
        XCTAssertEqual(String(WatchmanHomeRow.nightLine(counts).characters),
                       "Night: 4 decisions · 1 unsure · 2 merges wait for you")
    }

    /// A failed read shows the failure and Retry, never a merges count.
    func testReadFailureShowsNoMergeCount() throws {
        var counts = WatchmanNightCounts(start: .distantPast, decided: 4, unsure: 0, waiting: 0)
        counts.merges = 2
        let row = WatchmanHomeRow(counts: counts, failed: true) {}
        XCTAssertNoThrow(try row.inspect().find(text: WatchmanHomeRow.failedLine))
        XCTAssertNoThrow(try row.inspect().find(button: "Retry"))
        XCTAssertThrowsError(try row.inspect().find(ViewType.Text.self) { try $0.string().contains("merge") })
    }
}
