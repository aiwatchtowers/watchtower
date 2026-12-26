import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Watchman's way to a project's settings (`WatchmanCenter.openProjectSettings`):
/// the session view's `Project ›`, the arm sheet's project-settings button and
/// the sheet's leave-for-settings path. The project console it opened is gone
/// (#3058); Project setup opens over the workspace at its Watchman section.
@MainActor
final class WatchmanProjectLinkTests: XCTestCase {
    func testProjectLinkOpensSetupSheet() async throws {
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
        var layout = WorkspaceLayout.default
        layout.show(.files)
        vm.setLayout(layout, projectID: projectID)
        appState.selectedDestination = .home
        let center = WatchmanCenter(runner: FakeCLIRunner())
        appState.watchmanCenter = center
        appState.wireWatchmanProjectLinks()

        let openProjectSettings = try XCTUnwrap(center.openProjectSettings, "the app wires the center's project links")
        openProjectSettings(projectID)

        XCTAssertEqual(appState.selectedDestination, .workbench)
        XCTAssertEqual(vm.selectedWorkbenchID, projectID)
        XCTAssertEqual(vm.layout(projectID: projectID), layout, "the panes stay as they were")
        XCTAssertNil(appState.pendingWorkbenchRoute, "no Watchman route")
        XCTAssertEqual(vm.pageScreen(projectID: projectID), .projectSetup)
        XCTAssertEqual(vm.takeProjectSetupSection(projectID: projectID), .watchman)
    }
}
