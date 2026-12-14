import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `loadBenchFolders` keeps its failure for the Agent Settings Automations
/// section (#2596), which shows it instead of a spinner.
@MainActor
final class WorkbenchBenchFoldersLoadTests: XCTestCase {
    func testAFailedReadIsKeptUntilAReadSucceeds() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchBenchFoldersLoadTests-\(UUID().uuidString)"))
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme-app", folder: "/tmp/acme-app") }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        try await pool.write { try $0.execute(sql: "ALTER TABLE workbench_folders RENAME TO workbench_folders_away") }
        await vm.loadBenchFolders(projectID: id)
        XCTAssertNil(vm.benchFolders[id])
        XCTAssertTrue(vm.benchFolderErrors[id]?.hasPrefix("Couldn't read this bench's folders") ?? false)
        try await pool.write { try $0.execute(sql: "ALTER TABLE workbench_folders_away RENAME TO workbench_folders") }
        await vm.loadBenchFolders(projectID: id)
        XCTAssertNotNil(vm.benchFolders[id])
        XCTAssertNil(vm.benchFolderErrors[id])
    }
}
