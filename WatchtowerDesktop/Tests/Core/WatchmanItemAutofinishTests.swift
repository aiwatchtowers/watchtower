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
                    fix_reason, fix_head, fix_requests, created_at)
                VALUES (?, 'merge', 'target', 5, 'waiting_fix', 'abc', 'conflict', 'def', 2, '2026-12-01T10:00:00Z')
                """, arguments: [workbench])
            return try XCTUnwrap(try WatchmanItem.fetchOne(db, sql: "SELECT * FROM watchman_items"))
        }
        XCTAssertEqual(item.kind, "merge")
        XCTAssertEqual(item.state, "waiting_fix")
        XCTAssertEqual(item.approvedHead, "abc")
        XCTAssertEqual(item.fixReason, "conflict")
        XCTAssertEqual(item.fixHead, "def")
        XCTAssertEqual(item.fixRequests, 2)
    }

    func testOldRowsDecodeWithEmptyAutofinishFields() {
        let item = WatchmanItem(id: 1, createdAt: .distantPast)
        XCTAssertEqual(item.approvedHead, "")
        XCTAssertEqual(item.fixRequests, 0)
    }
}
