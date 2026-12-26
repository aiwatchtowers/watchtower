import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

final class SecretaryProfileQueriesTests: XCTestCase {
    func test_fetch_emptyByDefault_and_saveRoundTrip() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }

        try pool.write { db in
            // No workspace row yet — fetch must return "" rather than throw.
            XCTAssertEqual(try SecretaryProfileQueries.fetch(db), "")

            try TestDatabase.insertWorkspace(db)
            try SecretaryProfileQueries.save(db, text: "I own direction X")
            XCTAssertEqual(try SecretaryProfileQueries.fetch(db), "I own direction X")
        }
    }

    /// A fresh install has no workspace row (nothing inserts it any more):
    /// the save creates it instead of updating no row and losing the text.
    func test_save_withoutWorkspaceRow_createsTheRow() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }

        try pool.write { db in
            try SecretaryProfileQueries.save(db, text: "no workspace yet")
            XCTAssertEqual(try SecretaryProfileQueries.fetch(db), "no workspace yet")
            try SecretaryProfileQueries.saveStyle(db, text: "terse")
            XCTAssertEqual(try SecretaryProfileQueries.fetchStyle(db).text, "terse")
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM workspace"), 1)
        }
    }

    /// An existing row (an older install's, with its Slack team id) is kept:
    /// no second row, the id untouched.
    func test_save_keepsTheExistingRow() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }

        try pool.write { db in
            try TestDatabase.insertWorkspace(db)
            let id = try String.fetchOne(db, sql: "SELECT id FROM workspace")
            try SecretaryProfileQueries.save(db, text: "brief")
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM workspace"), 1)
            XCTAssertEqual(try String.fetchOne(db, sql: "SELECT id FROM workspace"), id)
            XCTAssertEqual(try String.fetchOne(db, sql: "SELECT secretary_profile FROM workspace"), "brief")
        }
    }
}
