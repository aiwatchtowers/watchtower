import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// `HookNotice`, half of a Go/Swift pair: the table is Go's
/// `TestWithHookNotice` (internal/sessionstart/session_args_test.go), case
/// for case. A change on one side goes to the other.
final class HookNoticeTests: XCTestCase {
    private static func hooks(_ reason: String) -> String {
        "Watchtower's Copilot hooks are not installed, so the board will not follow this session: \(reason)"
            + ". Watchtower tries again at the next start."
    }

    private let old = hooks("a: b. c")
    private let now = hooks("other")

    func testReplacingIsGosWithHookNotice() {
        let cases: [(name: String, held: String, sentence: String, want: String)] = [
            ("nothing", "", "", ""),
            ("kept as it is", "Placed.  Twice", "", "Placed.  Twice"),
            ("added", "Placed.", now, "Placed. " + now),
            ("added alone", "", now, now),
            ("cleared", old, "", ""),
            ("cleared after", "Placed. " + old, "", "Placed."),
            ("cleared in between", "Placed. " + old + " Setup failed.", "", "Placed. Setup failed."),
            ("replaced", "Placed. " + old, now, "Placed. " + now),
            ("another agent's", "Watchtower's Acme hooks are not installed, x", "", "Watchtower's Acme hooks are not installed, x")
        ]
        for c in cases {
            XCTAssertEqual(HookNotice.replacing(in: c.held, agent: "Copilot", with: c.sentence), c.want, c.name)
            if c.sentence.isEmpty {
                XCTAssertEqual(HookNotice.replacing(in: c.held, agent: "Copilot", with: nil), c.want, c.name)
            }
        }
    }

    func testTheSentenceInANotice() {
        XCTAssertEqual(HookNotice.sentence(in: "Placed. " + old + " Setup failed.", agent: "Copilot"), old)
        XCTAssertNil(HookNotice.sentence(in: "Placed.", agent: "Copilot"))
        XCTAssertNil(HookNotice.sentence(in: old, agent: "Acme"))
    }

    // MARK: - The row

    private func withRow(_ body: (DatabasePool, Int64) async throws -> Void) async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let id = try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            return try TerminalSessionQueries.create(db, .init(
                projectID: workbench, kind: .init(rawValue: "copilot"), title: "c", folderPath: "/tmp/acme",
                agentSessionID: "00000000-0000-4000-8000-000000000031"
            )).id
        }
        try await body(pool, id)
    }

    private func notice(_ pool: DatabasePool, _ id: Int64) async throws -> String? {
        try await pool.read { try String.fetchOne($0, sql: "SELECT start_notice FROM terminal_sessions WHERE id = ?", arguments: [id]) }
    }

    private func set(_ text: String, _ pool: DatabasePool, _ id: Int64) async throws {
        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET start_notice = ? WHERE id = ?", arguments: [text, id]) }
    }

    func testRecordAddsReplacesAndClears() async throws {
        try await withRow { pool, id in
            for (sentence, want) in [(old, old), (now, now), (nil, nil)] as [(String?, String?)] {
                try await HookNotice.record(sentence, row: id, agent: "Copilot", in: pool)
                let held = try await notice(pool, id)
                XCTAssertEqual(held, want, "an emptied notice is NULL")
            }
        }
    }

    /// A write is good only over the text that was read: another writer's wins.
    func testAWriteOverAnotherWritersTextIsRefused() async throws {
        try await withRow { pool, id in
            try await set("Placed.", pool, id)
            let stale = try await pool.write { [now] in try TerminalSessionQueries.replaceStartNotice($0, id: id, held: "", with: now) }
            XCTAssertFalse(stale)
            var held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed.")
            try await HookNotice.record(now, row: id, agent: "Copilot", in: pool)
            held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed. " + now, "read again, both texts stay")
        }
    }

    /// A row that is gone or marked for deletion takes no notice, and that is
    /// no error.
    func testADeletingOrGoneRowIsLeftAlone() async throws {
        try await withRow { pool, id in
            try await pool.write {
                try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?", arguments: [id])
            }
            try await HookNotice.record(now, row: id, agent: "Copilot", in: pool)
            let held = try await notice(pool, id)
            XCTAssertNil(held)
            try await HookNotice.record(now, row: id + 100, agent: "Copilot", in: pool)
        }
    }
}
