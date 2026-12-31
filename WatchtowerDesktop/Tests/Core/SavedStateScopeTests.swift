import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

final class SavedStateScopeTests: XCTestCase {
    private var path: String!
    private var pool: DatabasePool!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    private var scope: String { SavedStateScope.read(pool, path: path) }

    func testTheSameDatabaseKeepsItsScope() async throws {
        let before = scope
        XCTAssertEqual(before, "\(path!)@2026-01-01 00:00:00")
        try await pool.write {
            try $0.execute(sql: "INSERT INTO goose_db_version (version_id, is_applied) VALUES (1, 1)")
        }
        try pool.close()
        pool = try DatabasePool(path: path)
        XCTAssertEqual(scope, before, "opened again after a migration")
    }

    func testADatabaseReplacedAtTheSamePathHasItsOwn() throws {
        let before = scope
        pool = try TestDatabase.startFresh(at: path)
        XCTAssertNotEqual(scope, before)
    }

    /// Never the bare path, and never the same for two opens: ids must not be taken for another database's.
    func testWithoutACreationTimeTheScopeLastsOneOpen() async throws {
        for sql in ["UPDATE goose_db_version SET tstamp = NULL", "DELETE FROM goose_db_version", "DROP TABLE goose_db_version"] {
            try await pool.write { try $0.execute(sql: sql) }
            let first = scope
            XCTAssertTrue(first.hasPrefix("\(path!)@"), sql)
            XCTAssertGreaterThan(first.count, path.count + 1, sql)
            XCTAssertNotEqual(first, scope, sql)
        }
    }
}
