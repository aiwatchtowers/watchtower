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

    /// A Watchman route (a stored one, a deep link) lands on the Board with
    /// Project setup over it, scrolled to its Watchman section: the project
    /// console it once opened is gone (#3058). The setup screen takes the
    /// place of another page screen that was open.
    func testWatchmanRouteOpensSetup() {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.openDecisionsScreen(projectID: 4)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .watchman))
        XCTAssertEqual(vm.selectedWorkbenchID, 4)
        XCTAssertEqual(vm.layout(projectID: 4).visiblePanes, [.board])
        XCTAssertEqual(vm.pageScreen(projectID: 4), .projectSetup)
        XCTAssertEqual(vm.takeProjectSetupSection(projectID: 4), .watchman)
    }

    /// A Board route after the Watchman one (a target's notice) puts the
    /// Board itself on screen: the setup sheet over it closes, as the header's
    /// Board tab does.
    func testBoardRouteClosesSetup() {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .watchman))
        XCTAssertEqual(vm.pageScreen(projectID: 4), .projectSetup)
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .board))
        XCTAssertNil(vm.pageScreen(projectID: 4))
        XCTAssertNil(vm.takeProjectSetupSection(projectID: 4))
        XCTAssertEqual(vm.layout(projectID: 4).visiblePanes, [.board])
    }
}
