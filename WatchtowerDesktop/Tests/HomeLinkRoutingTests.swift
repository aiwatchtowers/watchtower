import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Home links the switches redesign adds land where their block says:
/// Day's "Calendar ›" on the Calendar tab, a workbench's waiting line on
/// that workbench with its Waiting for You shown.
@MainActor
final class HomeLinkRoutingTests: XCTestCase {
    func testCalendarAndWorkbenchWaitingRoute() async throws {
        let calendar = AppState.isolated()
        calendar.selectedDestination = .home
        calendar.openHomeLink(.calendar)
        XCTAssertEqual(calendar.selectedDestination, .calendar)

        // Before the Workbench view model exists: the plain tab.
        let early = AppState.isolated()
        early.selectedDestination = .home
        early.openHomeLink(.workbenchWaiting(projectID: 1))
        XCTAssertEqual(early.selectedDestination, .workbench)

        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let projectID = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let appState = AppState.isolated()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        defer { vm.stop() }
        vm.panelVisible = false
        appState.selectedDestination = .home
        appState.openHomeLink(.workbenchWaiting(projectID: projectID))
        XCTAssertEqual(appState.selectedDestination, .workbench)
        XCTAssertEqual(vm.selectedWorkbenchID, projectID)
        for _ in 0..<2000 where !vm.panelVisible { await Task.yield() }
        XCTAssertTrue(vm.panelVisible, "Waiting for You shows the sessions panel")
    }
}
