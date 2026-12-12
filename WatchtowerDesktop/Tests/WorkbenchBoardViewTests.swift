import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Board pane's header.
@MainActor
final class WorkbenchBoardViewTests: XCTestCase {
    /// The columns are edited in Project setup (#2731 §4.3): the board's
    /// "Columns…" link opens it on the Board section.
    func testColumnsLinkOpensSetup() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchBoardViewTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)

        try WorkbenchBoardColumnsLink(vm: vm, projectID: 7).inspect().find(button: "Columns…").tap()
        XCTAssertEqual(vm.pageScreen(projectID: 7), .projectSetup)
        XCTAssertEqual(vm.takeProjectSetupSection(projectID: 7), .board)
    }
}
