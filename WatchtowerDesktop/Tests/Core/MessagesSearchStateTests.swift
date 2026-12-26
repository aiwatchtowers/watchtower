import XCTest
import GRDB
import WatchtowerCore
import WatchtowerTestSupport

/// `MessagesSearchState.pending`, the Swift twin of Go's
/// `messagesSearchPending`, case for case.
final class MessagesSearchStateTests: XCTestCase {
    private struct Case: Decodable {
        let name: String
        let noMaintenanceTable: Bool
        let ftsRebuildPending: Bool
        let legacyTable: Bool
        let pending: Bool

        enum CodingKeys: String, CodingKey {
            case name
            case noMaintenanceTable = "no_maintenance_table"
            case ftsRebuildPending = "fts_rebuild_pending"
            case legacyTable = "legacy_table"
            case pending
        }
    }

    /// The cases Go's `TestMessagesSearchPendingCases` writes
    /// (`internal/db/testdata/messages_search_pending_cases.json`).
    func testMessagesSearchStateMatchesGoCases() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/db/testdata/messages_search_pending_cases.json")
        struct File: Decodable { let cases: [Case] }
        let cases = try JSONDecoder().decode(File.self, from: Data(contentsOf: url)).cases
        XCTAssertTrue(cases.contains { $0.pending } && cases.contains { !$0.pending }, "both answers covered")
        for item in cases {
            let db = try TestDatabase.create()
            try db.write { db in
                if item.noMaintenanceTable {
                    try db.execute(sql: "DROP TABLE db_maintenance")
                }
                if item.ftsRebuildPending {
                    try db.execute(sql: "INSERT INTO db_maintenance (key, value) VALUES ('fts_rebuild_pending', '1')")
                }
                if item.legacyTable {
                    try db.execute(sql: "CREATE TABLE messages_fts_legacy (x)")
                }
            }
            XCTAssertEqual(try db.read { try MessagesSearchState.pending($0) }, item.pending, item.name)
        }
    }

    /// Any value of the key means pending, as in Go (the key's presence is
    /// the flag).
    func testPendingKeyIsAFlagWhateverItsValue() throws {
        let db = try TestDatabase.create()
        try db.write { try $0.execute(sql: "INSERT INTO db_maintenance (key, value) VALUES ('fts_rebuild_pending', '')") }
        XCTAssertTrue(try db.read { try MessagesSearchState.pending($0) })
        try db.write { try $0.execute(sql: "DELETE FROM db_maintenance WHERE key = 'fts_rebuild_pending'") }
        XCTAssertFalse(try db.read { try MessagesSearchState.pending($0) })
    }
}
