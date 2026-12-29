import Foundation
import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

final class ModuleStateQueriesTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Case: Decodable {
            let name: String
            let sql: [String]
            let setUp: [String]

            enum CodingKeys: String, CodingKey {
                case name, sql
                case setUp = "set_up"
            }
        }

        let modules: [String]
        let cases: [Case]
    }

    private func fixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/db/testdata/module_output_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    /// The conditions here and in migration 00277 answer the same on every
    /// case (Go: the migration's own test over the same file).
    func testOutputTableMatchesTheMigration() throws {
        let fixture = try fixture()
        XCTAssertEqual(fixture.modules, ModuleID.allCases.map(\.rawValue))
        XCTAssertGreaterThan(fixture.cases.count, 20)
        for item in fixture.cases {
            let queue = try TestDatabase.create()
            try queue.write { db in
                for sql in item.sql { try db.execute(sql: sql) }
                let found = try ModuleStateQueries.withOutput(db)
                XCTAssertEqual(found.map(\.rawValue).sorted(), item.setUp.sorted(), item.name)
            }
        }
    }

    /// An install mid-migration: a missing table is no output, not an error.
    func testMissingTableReadsAsNoOutput() throws {
        let queue = try DatabaseQueue()
        try queue.write { db in
            try db.execute(sql: "CREATE TABLE projects (id INTEGER); INSERT INTO projects VALUES (1)")
            XCTAssertEqual(try ModuleStateQueries.withOutput(db), [.workbench])
        }
    }

    func testSetUpWinsOverRemoveWhicheverComesFirst() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            XCTAssertTrue(try ModuleStateQueries.remove(db, .people, at: 10))
            XCTAssertEqual(try ModuleStateQueries.fetch(db), [.people: ModuleState(removedAt: 10)])
            try ModuleStateQueries.markSetUp(db, .people, at: 20)
            XCTAssertEqual(try ModuleStateQueries.fetch(db), [.people: ModuleState(setUpAt: 20)])

            XCTAssertFalse(try ModuleStateQueries.remove(db, .people, at: 30))
            try ModuleStateQueries.markSetUp(db, .people, at: 40)
            XCTAssertEqual(try ModuleStateQueries.fetch(db), [.people: ModuleState(setUpAt: 20)], "the first time stays")
        }
    }

    func testBringBackClearsTheMarkOnly() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            _ = try ModuleStateQueries.remove(db, .memory, at: 10)
            try ModuleStateQueries.bringBack(db, .memory)
            XCTAssertEqual(try ModuleStateQueries.fetch(db), [.memory: ModuleState()])
            XCTAssertTrue(try ModuleStateQueries.remove(db, .memory, at: 11), "it can be removed again")
        }
    }

    func testUnknownModuleIsLeftOut() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "INSERT INTO module_state (module_id, removed_at) VALUES ('from-a-newer-version', 1)")
            XCTAssertEqual(try ModuleStateQueries.fetch(db), [:])
        }
    }
}
