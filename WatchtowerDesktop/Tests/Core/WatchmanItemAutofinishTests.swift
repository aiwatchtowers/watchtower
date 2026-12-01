import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The autofinish columns of `watchman_items` (00214) decode into `WatchmanItem`.
final class WatchmanItemAutofinishTests: XCTestCase {
    func testMergeItemColumnsDecode() throws {
        let queue = try TestDatabase.create()
        let item = try queue.write { db -> WatchmanItem in
            let workbench = try TestDatabase.insertWorkbench(db)
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, approved_head,
                    fix_reason, fix_head, fix_requests, fix_requested_at, created_at)
                VALUES (?, 'merge', 'target', 5, 'waiting_fix', 'abc', 'conflict', 'def', 2, '2026-12-01T09:00:00Z', '2026-12-01T10:00:00Z')
                """, arguments: [workbench])
            return try XCTUnwrap(try WatchmanItem.fetchOne(db, sql: "SELECT * FROM watchman_items"))
        }
        XCTAssertEqual(item.kind, "merge")
        XCTAssertEqual(item.state, "waiting_fix")
        XCTAssertEqual(item.approvedHead, "abc")
        XCTAssertEqual(item.fixReason, "conflict")
        XCTAssertEqual(item.fixHead, "def")
        XCTAssertEqual(item.fixRequests, 2)
        XCTAssertEqual(item.fixRequestedAt, AutomationDates.parse("2026-12-01T09:00:00Z"))
    }

    func testRowWithoutAutofinishColumnsDecodesWithDefaults() throws {
        let item = try WatchmanItem(row: Row([
            "id": 1, "workbench_id": 1, "kind": "ask", "state": "done", "outcome": "answered",
            "question": "", "choice": "", "rationale": "", "confidence": "", "category": "",
            "park_reason": "", "delivery": "", "cost_usd": 0.0, "created_at": "2026-12-01T10:00:00Z",
            "feedback": ""
        ]))
        XCTAssertEqual(item.approvedHead, "")
        XCTAssertEqual(item.fixReason, "")
        XCTAssertEqual(item.fixHead, "")
        XCTAssertEqual(item.fixRequests, 0)
        XCTAssertNil(item.fixRequestedAt)
    }
}
