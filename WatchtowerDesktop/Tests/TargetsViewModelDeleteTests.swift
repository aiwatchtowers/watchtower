import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Targets screen deletes through Go's `targets delete` (#3014 F2): Go
/// removes the target's Watchman chat folders and stored images after its
/// commit, which a GRDB delete here would leave on disk.
@MainActor
final class TargetsViewModelDeleteTests: XCTestCase {
    private struct Boom: LocalizedError {
        var errorDescription: String? { "boom" }
    }

    private func seeded() async throws -> (DatabaseManager, String, Target) {
        let (mgr, path) = try TestDatabase.createDatabaseManager()
        _ = try await mgr.dbPool.write { try TestDatabase.insertTarget($0) }
        let fetched = try await mgr.dbPool.read { try TargetQueries.fetchByID($0, id: 1) }
        return (mgr, path, try XCTUnwrap(fetched))
    }

    func testDeleteGoesThroughTheCLI() async throws {
        let (mgr, path, target) = try await seeded()
        defer { TestDatabase.cleanup(path: path) }
        let runner = FakeCLIRunner(stdout: Data(#"{"id":1,"removed":true}"#.utf8))
        let vm = TargetsViewModel(dbManager: mgr, cliRunner: runner)

        let deleted = await vm.deleteTarget(target)

        XCTAssertTrue(deleted)
        XCTAssertEqual(runner.invocations, [["targets", "delete", "1", "--json"]])
        // The fake deletes nothing: no GRDB delete ran beside the CLI.
        let row = try await mgr.dbPool.read { try TargetQueries.fetchByID($0, id: 1) }
        XCTAssertNotNil(row)
        XCTAssertNil(vm.errorMessage)
    }

    func testFailedFileCleanupStillDeletesAndSaysSo() async throws {
        let (mgr, path, target) = try await seeded()
        defer { TestDatabase.cleanup(path: path) }
        let reply = #"{"id":1,"removed":true,"files_ok":false,"files_error":"denied"}"#
        let vm = TargetsViewModel(dbManager: mgr, cliRunner: FakeCLIRunner(stdout: Data(reply.utf8)))

        let deleted = await vm.deleteTarget(target)

        XCTAssertTrue(deleted)
        XCTAssertEqual(vm.errorMessage, "Deleted the target, but could not remove its stored files: denied")
    }

    func testUnreadableReplyAfterExitZeroIsADelete() async throws {
        let (mgr, path, target) = try await seeded()
        defer { TestDatabase.cleanup(path: path) }
        let vm = TargetsViewModel(dbManager: mgr, cliRunner: FakeCLIRunner(stdout: Data("Target #1 removed".utf8)))

        let deleted = await vm.deleteTarget(target)

        XCTAssertTrue(deleted)
        XCTAssertNil(vm.errorMessage)
    }

    func testFailedCommandReportsAndKeepsTheRow() async throws {
        let (mgr, path, target) = try await seeded()
        defer { TestDatabase.cleanup(path: path) }
        let runner = FakeCLIRunner()
        runner.shouldThrow = Boom()
        let vm = TargetsViewModel(dbManager: mgr, cliRunner: runner)

        let deleted = await vm.deleteTarget(target)

        XCTAssertFalse(deleted)
        XCTAssertEqual(vm.errorMessage, "Failed to delete: boom")
    }
}
