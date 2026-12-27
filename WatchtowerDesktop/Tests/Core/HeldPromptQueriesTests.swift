import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// `HeldPromptQueries` and what Start fresh and the deletes do through it.
final class HeldPromptQueriesTests: XCTestCase {
    private struct Case: Decodable {
        struct Line: Decodable {
            let line, delivery: String
            /// The line has a target of its own, not the row's.
            let otherTarget: Bool? // swiftlint:disable:this discouraged_optional_boolean
        }
        struct Want: Decodable {
            /// The kind of the error, "" for none.
            let error, returns, held: String
            let waiting, items: [String]
            let otherWaiting: [String]? // swiftlint:disable:this discouraged_optional_collection
        }

        let name, op, held: String
        let since, start, text, before, item: String?
        let deleting, noPlugin: Bool? // swiftlint:disable:this discouraged_optional_boolean
        let lines: [Line]?
        let want: Want
    }

    private let line = "The owner did it: Sign in."
    private var prompt: String { "Work.\n\n\(line)" }
    private let stamp = "2026-12-01T10:00:00Z"

    private func pluginKind() throws -> TerminalSession.Kind {
        let agent = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.hookPlugin == true })
        return try XCTUnwrap(TerminalSession.Kind(rawValue: agent.rawValue))
    }

    private func newRow(_ db: Database) throws -> (id: Int64, target: Int64) {
        let workbench = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
        try db.execute(sql: """
            INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)
            """, arguments: [workbench])
        let target = db.lastInsertedRowID
        let row = try TerminalSessionQueries.create(db, .init(
            projectID: workbench, kind: try pluginKind(), title: "s", folderPath: "/tmp/acme", agentSessionID: "old-id"
        ))
        try db.execute(sql: "UPDATE terminal_sessions SET target_id = ? WHERE id = ?", arguments: [target, row.id])
        return (row.id, target)
    }

    private func setHeld(_ db: Database, _ id: Int64, _ text: String) throws {
        try db.execute(sql: "UPDATE terminal_sessions SET held_prompt = NULLIF(?, '') WHERE id = ?", arguments: [text, id])
    }

    private func addLine(_ db: Database, _ id: Int64, _ line: String, _ delivery: String, target: Int64? = nil) throws {
        try db.execute(sql: """
            INSERT INTO watchman_lines (session_id, line, created_at, delivered_at, delivery, target_id)
            VALUES (?1, ?2, ?3, CASE WHEN ?4 != '' THEN ?3 END, ?4, ?5)
            """, arguments: [id, line, stamp, delivery, target])
    }

    private func addItem(_ db: Database, _ id: Int64, _ text: String) throws {
        try db.execute(sql: """
            INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, park_reason, created_at)
            SELECT project_id, id, 'guard', 'guard', 1, 'done', 'parked', ?, 'the first prompt was not sent', ?
            FROM terminal_sessions WHERE id = ?
            """, arguments: ["The first prompt was not sent.\n\n\(text)", stamp, id])
    }

    private func waiting(_ db: Database, _ id: Int64, _ target: Int64) throws -> [String] {
        try String.fetchAll(db, sql: """
            SELECT line FROM watchman_lines WHERE delivered_at IS NULL AND delivery = ''
            AND (session_id = ? OR target_id = ?) ORDER BY id
            """, arguments: [id, target])
    }

    private func openItems(_ db: Database, _ id: Int64) throws -> [String] {
        try String.fetchAll(db, sql: """
            SELECT question FROM watchman_items WHERE session_id = ? AND kind = 'guard' AND owner_done_at IS NULL ORDER BY id
            """, arguments: [id])
    }

    /// The rules Go's `TestHeldPrompt_SharedCases` runs too.
    func testSharedCases() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/db/testdata/held_prompt_cases.json")
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let cases = try decoder.decode([Case].self, from: Data(contentsOf: url))
        XCTAssertFalse(cases.isEmpty)
        for item in cases {
            try TestDatabase.create().write { db in try run(item, db) }
        }
    }

    private func run(_ item: Case, _ db: Database) throws {
        let (id, target) = try newRow(db)
        try setHeld(db, id, item.held)
        if let since = item.since {
            try db.execute(sql: "UPDATE terminal_sessions SET agent_turns = json_object('since', ?) WHERE id = ?", arguments: [since, id])
        }
        if item.deleting == true || item.op == "delete" {
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = 'mark' WHERE id = ?", arguments: [id])
        }
        if item.noPlugin == true {
            try db.execute(sql: "UPDATE terminal_sessions SET kind = 'claude' WHERE id = ?", arguments: [id])
        }
        try db.execute(sql: """
            INSERT INTO targets (text, period_start, period_end, project_id)
            SELECT 'Sail it', '2026-01-01', '2026-12-31', project_id FROM terminal_sessions WHERE id = ?
            """, arguments: [id])
        let other = db.lastInsertedRowID
        for line in item.lines ?? [] {
            try addLine(db, id, line.line, line.delivery, target: line.otherTarget == true ? other : nil)
        }
        if let text = item.item { try addItem(db, id, text) }

        var returns = "", failed = ""
        do {
            switch item.op {
            case "hold":
                returns = try HeldPromptQueries.hold(db, id: id, start: item.start ?? "", text: item.text ?? "")
            case "take_back":
                returns = try HeldPromptQueries.takeBack(db, id: id, text: item.text ?? "", before: item.before ?? "") ? "taken" : ""
            case "delete":
                XCTAssertTrue(try TerminalSessionQueries.delete(db, id: id, ifMark: "mark"), item.name)
            default:
                XCTFail("unknown op \(item.op)")
            }
        } catch { failed = errorKind(error) }
        XCTAssertEqual(failed, item.want.error, item.name)
        // As bytes, like Go: two Swift strings are equal when only their
        // composition differs.
        func same(_ got: [String], _ want: [String], line: UInt = #line) {
            XCTAssertEqual(got.map { Array($0.utf8) }, want.map { Array($0.utf8) }, "\(item.name): \(got)", line: line)
        }
        same([returns], [item.want.returns])
        same([try HeldPromptQueries.held(db, id: id) ?? ""], [item.want.held])
        same(try waiting(db, id, target), item.want.waiting)
        same(try String.fetchAll(db, sql: """
            SELECT line FROM watchman_lines WHERE delivered_at IS NULL AND delivery = '' AND target_id = ? ORDER BY id
            """, arguments: [other]), item.want.otherWaiting ?? [])
        same(try openItems(db, id), item.want.items)
    }

    private func errorKind(_ error: any Error) -> String {
        switch error {
        case HeldPromptError.otherRun: "other_run"
        case HeldPromptError.notStored: "empty"
        case TerminalSessionQueryError.notFound: "not_found"
        default: "\(error)"
        }
    }

    /// A delete of another mark leaves the row, its prompt and its lines; the
    /// unmarked delete gives the lines to the row's target like the marked one.
    func testDeletesGiveTheOwnersLinesBack() throws {
        try TestDatabase.create().write { db in
            let (id, target) = try newRow(db)
            try setHeld(db, id, prompt)
            try addLine(db, id, line, "opened")
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = 'theirs' WHERE id = ?", arguments: [id])
            XCTAssertFalse(try TerminalSessionQueries.delete(db, id: id, ifMark: "ours"))
            XCTAssertEqual(try waiting(db, id, target), [])
            XCTAssertEqual(try HeldPromptQueries.held(db, id: id), prompt)

            try TerminalSessionQueries.delete(db, id: id)
            XCTAssertEqual(try waiting(db, id, target), [line])
        }
    }

    /// Start fresh clears the prompt, its lines wait again, and the item that
    /// holds the text for the owner stays. The undo puts the prompt back, and
    /// the line is then only inside it.
    func testStartFreshAndItsUndo() throws {
        try TestDatabase.create().write { db in
            let (id, target) = try newRow(db)
            try setHeld(db, id, prompt)
            try addLine(db, id, line, "opened")
            try addItem(db, id, prompt)
            let item = try openItems(db, id)

            try TerminalSessionQueries.replaceAgentSessionID(db, id: id, uuid: "fresh-id")
            let gen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: id))
            XCTAssertNil(try HeldPromptQueries.held(db, id: id))
            XCTAssertEqual(try waiting(db, id, target), [line])
            XCTAssertEqual(try openItems(db, id), item)

            func undo(_ launchGen: Int64) throws -> Bool {
                try TerminalSessionQueries.restoreConversation(
                    db, id: id, replaced: "fresh-id", launchGen: launchGen, sessionID: "old-id",
                    transcriptPath: nil, agentTurns: nil, heldPrompt: prompt
                )
            }
            XCTAssertFalse(try undo(gen + 1), "launched since")
            XCTAssertNil(try HeldPromptQueries.held(db, id: id), "a refused undo writes no prompt")
            XCTAssertEqual(try waiting(db, id, target), [line])

            XCTAssertTrue(try undo(gen))
            XCTAssertEqual(try HeldPromptQueries.held(db, id: id), prompt)
            XCTAssertEqual(try waiting(db, id, target), [], "not waiting and in the prompt at once")
            XCTAssertEqual(try openItems(db, id), item)
        }
    }

    /// A prompt stored between Start fresh and its undo is the newer one; a
    /// retry's reclaim drops what the winning run's launch left.
    func testUndoKeepsANewerPromptAndReclaimClearsIt() throws {
        try TestDatabase.create().write { db in
            let (id, target) = try newRow(db)
            try TerminalSessionQueries.replaceAgentSessionID(db, id: id, uuid: "fresh-id")
            let gen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: id))
            try setHeld(db, id, "Theirs. \(line)")
            try addLine(db, id, line, "opened")
            XCTAssertNil(try TerminalSessionQueries.reclaimFreshConversation(
                db, id: id, fresh: "fresh-id", winner: "old-id", launchGen: gen + 1
            ))
            XCTAssertEqual(try waiting(db, id, target), [], "a refused reclaim changes nothing")
            XCTAssertTrue(try TerminalSessionQueries.restoreConversation(
                db, id: id, replaced: "fresh-id", launchGen: gen, sessionID: "old-id",
                transcriptPath: nil, agentTurns: nil, heldPrompt: "Old."
            ))
            XCTAssertEqual(try HeldPromptQueries.held(db, id: id), "Theirs. \(line)")

            XCTAssertNotNil(try TerminalSessionQueries.reclaimFreshConversation(
                db, id: id, fresh: "fresh-id", winner: "old-id", launchGen: gen
            ))
            XCTAssertNil(try HeldPromptQueries.held(db, id: id))
            XCTAssertEqual(try waiting(db, id, target), [line])
        }
    }

    /// A database without 00271: Start fresh, its undo and the deletes work,
    /// and a prompt that must be held is refused, not lost.
    func testWithoutTheColumn() throws {
        try TestDatabase.create().write { db in
            let (id, _) = try newRow(db)
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN held_prompt")
            XCTAssertNil(try HeldPromptQueries.held(db, id: id))
            XCTAssertThrowsError(try HeldPromptQueries.hold(db, id: id, start: "", text: "Work.")) {
                XCTAssertEqual($0 as? HeldPromptError, .notStored)
            }
            XCTAssertFalse(try HeldPromptQueries.takeBack(db, id: id, text: "Work.", before: ""))
            try TerminalSessionQueries.replaceAgentSessionID(db, id: id, uuid: "fresh-id")
            let gen = try XCTUnwrap(TerminalSessionQueries.touch(db, id: id))
            XCTAssertTrue(try TerminalSessionQueries.restoreConversation(
                db, id: id, replaced: "fresh-id", launchGen: gen, sessionID: "old-id",
                transcriptPath: nil, agentTurns: nil, heldPrompt: "Old."
            ))
            try TerminalSessionQueries.delete(db, id: id)
            XCTAssertNil(try TerminalSessionQueries.fetch(db, id: id))
        }
    }
}
