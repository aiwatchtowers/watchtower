import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// What waits for learning (tuning spec §3, D5): the journal's count is Go's
/// `WatchmanWaitingForLearning` case for case — both read
/// `internal/db/testdata/watchman_waiting_learning_cases.json` (its shape is
/// documented in `internal/db/watchman_learning_test.go`).
extension WatchmanJournalQueriesTests {
    func testWaitingForLearningSharedCases() throws {
        for item in try Self.sharedCases() {
            let name = try XCTUnwrap(item["name"] as? String)
            let want = try XCTUnwrap(item["want"] as? Int, name)
            let (count, byWorkbench) = try Self.waiting(item)
            XCTAssertEqual(count, want, name)
            let workbench = try XCTUnwrap((item["workbench_id"] as? NSNumber)?.int64Value, name)
            XCTAssertEqual(byWorkbench[workbench] ?? 0, want, "\(name) (by workbench)")
            XCTAssertFalse(byWorkbench.values.contains(0), "\(name): a workbench with nothing waiting is left out")
        }
    }

    /// Go's `armedSessionsFrom` leaves out a kind Watchman takes no session of, armed by its own row or its target.
    @MainActor
    func testAnUnguardedAgentsQuestionDoesNotWaitForLearning() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(unguarded: "opencode"))
        let kinds = AgentKind.allCases.map(TerminalSession.Kind.init)
        let unguarded = try XCTUnwrap(kinds.first { !$0.canBeHandedToWatchman })
        for (scope, ref) in [("session", 10), ("target", 5)] {
            var item = Self.armedQuestion(scope: scope, ref: ref)
            for (kind, want) in [(TerminalSession.Kind.claude, 1), (unguarded, 0)] {
                item["terminal_sessions"] = Self.session(kind)
                let (count, byWorkbench) = try Self.waiting(item)
                XCTAssertEqual(count, want, "\(kind.rawValue) armed by its \(scope)")
                XCTAssertEqual(byWorkbench[1] ?? 0, want, "\(kind.rawValue) armed by its \(scope), by workbench")
            }
        }
    }

    /// The app reads the registry again while it runs: the next count goes by the kinds of that answer.
    @MainActor
    func testWaitingForLearningFollowsAReplacedRegistry() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        var item = Self.armedQuestion(scope: "session", ref: 10)
        item["terminal_sessions"] = Self.session(.codex)
        for (unguarded, want) in [(false, 1), (true, 0), (false, 1)] {
            var snapshot = AgentRegistry.bundled
            let codex = try XCTUnwrap(snapshot.rows.firstIndex { $0.id == "codex" })
            snapshot.rows[codex].caps.unguarded = unguarded
            AgentRegistry.shared.replace(snapshot)
            let (count, byWorkbench) = try Self.waiting(item)
            XCTAssertEqual(count, want, "unguarded: \(unguarded)")
            XCTAssertEqual(byWorkbench[1] ?? 0, want, "unguarded: \(unguarded), by workbench")
        }
    }

    /// An open question of session 10 on target 5, armed by one row, in a workbench still learning.
    private static func armedQuestion(scope: String, ref: Int) -> [String: Any] {
        [
            "workbench_id": 1,
            "projects": [["id": 1, "name": "acme", "folder_path": "/tmp/acme"]],
            "targets": [["id": 5, "project_id": 1, "text": "Ship the export", "level": "custom", "custom_label": "project",
                         "period_start": "2026-11-20", "period_end": "2026-11-20", "source_type": "chat"]],
            "watchman_arming": [["scope": scope, "ref_id": ref, "armed_at": "2026-11-20T08:00:00Z", "armed_by": "cli"]],
            "watchman_workbenches": [["workbench_id": 1, "enabled_at": "2026-11-20T08:00:00Z"]],
            "owner_asks": [["id": 1, "project_id": 1, "session_id": 10, "kind": "question", "title": "Which store?", "status": "open"]],
            "watchman_items": [["id": 1, "workbench_id": 1, "session_id": 10, "target_id": 5, "kind": "ask", "ref_kind": "ask",
                                "ref_id": 1, "state": "queued", "created_at": "2026-11-20T09:00:00Z"]]
        ]
    }

    private static func session(_ kind: TerminalSession.Kind) -> [[String: Any]] {
        [["id": 10, "project_id": 1, "kind": kind.rawValue, "agent_session_id": "uuid",
          "title": "New session", "folder_path": "/tmp/acme", "target_id": 5]]
    }

    private static func sharedCases() throws -> [[String: Any]] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/db/testdata/watchman_waiting_learning_cases.json")
        let cases = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [[String: Any]])
        XCTAssertFalse(cases.isEmpty)
        return cases
    }

    /// The case's count in its workbench, and in every one.
    private static func waiting(_ item: [String: Any]) throws -> (Int, [Int64: Int]) {
        let workbench = try XCTUnwrap((item["workbench_id"] as? NSNumber)?.int64Value)
        let queue = try TestDatabase.create()
        try queue.write { db in try seed(db, item) }
        return try queue.read { db in
            (try WatchmanJournalQueries.waitingForLearning(db, workbench: workbench),
             try WatchmanJournalQueries.waitingForLearningByWorkbench(db))
        }
    }

    /// The case's rows, table by table in the file's order, as Go's `seed`.
    private static func seed(_ db: Database, _ item: [String: Any]) throws {
        let tables = ["projects", "targets", "terminal_sessions", "owner_asks", "watchman_arming",
                      "watchman_workbenches", "watchman_precedents", "watchman_items"]
        for table in tables {
            for row in item[table] as? [[String: Any]] ?? [] {
                let columns = row.keys.sorted()
                let values: [(any DatabaseValueConvertible)?] = columns.map { column in
                    switch row[column] {
                    case let text as String: text
                    case let number as NSNumber:
                        number.doubleValue == number.doubleValue.rounded() ? number.int64Value : number.doubleValue
                    default: nil
                    }
                }
                try db.execute(sql: """
                    INSERT INTO \(table) (\(columns.joined(separator: ", ")))
                    VALUES (\(columns.map { _ in "?" }.joined(separator: ", ")))
                    """, arguments: StatementArguments(values))
            }
        }
    }
}
