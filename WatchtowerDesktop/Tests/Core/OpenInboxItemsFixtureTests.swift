import Foundation
import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// `HomeFeedQueries.openMessageClause` and `openMessageOrder` answer the
/// fixture Go's `db.OpenInboxItems` answers
/// (`internal/inbox/testdata/open_items.json`, `TestOpenInboxItems_SharedFixture`).
final class OpenInboxItemsFixtureTests: XCTestCase {
    private static let fixture = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()  // …/Core
        .deletingLastPathComponent()  // …/Tests
        .deletingLastPathComponent()  // …/WatchtowerDesktop
        .deletingLastPathComponent()  // the repository
        .appendingPathComponent("internal/inbox/testdata/open_items.json")

    /// An item a rule folds does not wait; one a rule raises comes first.
    func testFoldedItemsAreNotWaiting() throws {
        let object = try JSONSerialization.jsonObject(with: Data(contentsOf: Self.fixture))
        let fx = try XCTUnwrap(object as? [String: Any])
        let nowText = try XCTUnwrap(fx["now"] as? String)
        let now = try XCTUnwrap(ISO8601DateFormatter().date(from: nowText))
        let db = try TestDatabase.create()
        try db.write { conn in
            for table in ["users", "channels"] {
                for row in try XCTUnwrap(fx[table] as? [[String: Any]]) { try Self.insert(conn, table, row) }
            }
            let account = try TestDatabase.insertJiraAccount(conn)
            for issue in try XCTUnwrap(fx["jira_issues"] as? [[String: Any]]) {
                try TestDatabase.insertJiraIssue(conn, account: account, key: try XCTUnwrap(issue["key"] as? String)) {
                    $0.deleted = (issue["is_deleted"] as? Int) == 1
                }
            }
            for item in try XCTUnwrap(fx["items"] as? [[String: Any]]) { try Self.insert(conn, "inbox_items", item) }
        }
        let open = try db.read { try HomeFeedQueries.openMessageRows($0, now: now, since: nil, limit: 200).map(\.item.id) }
        XCTAssertEqual(open, try XCTUnwrap(fx["expected_open_ids"] as? [Int]))
        let folded = try XCTUnwrap(fx["expected_folded_ids"] as? [Int])
        XCTAssertFalse(folded.isEmpty)
        XCTAssertTrue(Set(open).isDisjoint(with: folded))
    }

    /// Each key but `note` is a column.
    private static func insert(_ db: Database, _ table: String, _ row: [String: Any]) throws {
        let columns = row.keys.filter { $0 != "note" }.sorted()
        let marks = columns.map { _ in "?" }.joined(separator: ", ")
        let values = columns.map { column -> DatabaseValue in
            switch row[column] {
            case let text as String: text.databaseValue
            case let number as NSNumber: number.int64Value.databaseValue
            default: .null
            }
        }
        try db.execute(
            sql: "INSERT INTO \(table) (\(columns.joined(separator: ", "))) VALUES (\(marks))",
            arguments: StatementArguments(values))
    }
}
