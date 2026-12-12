import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Where a `WorkbenchRoute` lands on the workbench page.
@MainActor
final class WorkbenchesViewModelRouteTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelRouteTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    /// A Watchman route (the Inbox journal, Home) opens the project's
    /// Watchman tab (#2731), not the board.
    func testWatchmanRouteShowsConsole() {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.layout.show(.files)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .watchman))
        XCTAssertEqual(vm.selectedWorkbenchID, 4)
        XCTAssertEqual(vm.layout.visiblePanes, [.console])
    }

    /// A page screen over the workspace (Project setup, Clean Up,
    /// Decisions) closes first, so the console is on screen.
    func testWatchmanRouteClosesThePageScreen() {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.openProjectSetup(projectID: 4)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .watchman))
        XCTAssertNil(vm.pageScreen(projectID: 4))
        XCTAssertEqual(vm.layout(projectID: 4).visiblePanes, [.console])
        vm.openDecisionsScreen(projectID: 4)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .watchman))
        XCTAssertNil(vm.pageScreen(projectID: 4))
    }
}
