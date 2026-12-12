import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The stored instruction the arm and edit sheets pre-fill (tuning spec §2,
/// D7), read from the generated test schema's `watchman_instructions`.
final class WatchmanInstructionQueriesTests: XCTestCase {
    func testReadsTheScopesOwnText() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: """
                INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES
                    ('session', 5, 'ship task 3 only', '2026-11-21T01:00:00Z'),
                    ('target', 5, 'keep the public API', '2026-11-21T01:00:00Z')
                """)
        }
        try queue.read { db in
            XCTAssertEqual(try WatchmanInstructionQueries.text(db, scope: .session(5)), "ship task 3 only")
            XCTAssertEqual(try WatchmanInstructionQueries.text(db, scope: .target(5)), "keep the public API")
            XCTAssertEqual(try WatchmanInstructionQueries.text(db, scope: .session(6)), "", "none stored")
            XCTAssertEqual(try WatchmanInstructionQueries.text(db, scope: .allRunning), "")
        }
    }

    /// The project goal the Settings Goal field pre-fills: the workbench's
    /// own row, apart from a session or target with the same id.
    func testReadsTheWorkbenchGoal() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: """
                INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES
                    ('workbench', 3, 'ship the acme importer', '2026-12-08T01:00:00Z'),
                    ('session', 4, 'not a goal', '2026-12-08T01:00:00Z')
                """)
        }
        try queue.read { db in
            XCTAssertEqual(try WatchmanInstructionQueries.workbenchText(db, workbenchID: 3), "ship the acme importer")
            XCTAssertEqual(try WatchmanInstructionQueries.workbenchText(db, workbenchID: 4), "", "none stored")
        }
    }

    // MARK: - Goal Save (#2727 §6)

    private let now = Date(timeIntervalSince1970: 1_765_155_600) // 2025-12-08T01:00:00Z

    private func benchWithGoal(_ goal: String?) throws -> DatabaseQueue {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')")
            if let goal {
                try db.execute(sql: """
                    INSERT INTO watchman_instructions (scope, ref_id, text, updated_at)
                    VALUES ('workbench', 1, ?, '2025-01-01T00:00:00Z')
                    """, arguments: [goal])
            }
        }
        return queue
    }

    private func save(_ queue: DatabaseQueue, loaded: String, text: String) throws -> WatchmanGoalSaveOutcome {
        try queue.write {
            try WatchmanInstructionQueries.saveWorkbenchText($0, workbenchID: 1, loaded: loaded, text: text, now: now)
        }
    }

    private func row(_ queue: DatabaseQueue) throws -> Row? {
        try queue.read { try Row.fetchOne($0, sql: "SELECT text, updated_at FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = 1") }
    }

    /// The loaded text is still stored: the Save writes, stamped now.
    func testGoalSaveOverTheCurrentTextWrites() throws {
        let queue = try benchWithGoal("the goal")
        XCTAssertEqual(try save(queue, loaded: "the goal", text: "  the new goal\n"), .saved("the new goal"))
        let stored = try XCTUnwrap(row(queue))
        XCTAssertEqual(stored["text"] as String, "the new goal")
        XCTAssertEqual(stored["updated_at"] as String, "2025-12-08T01:00:00Z", "the seed's 2025-01-01 stamp moved to now")
    }

    /// The row's text was rewritten after the load — in the same second, so
    /// `updated_at` did not move: the text compare still refuses it.
    func testGoalSaveOverAStaleLoadWritesNothing() throws {
        let queue = try benchWithGoal("the goal")
        try queue.write { db in
            try db.execute(sql: "UPDATE watchman_instructions SET text = 'the goal, merged' WHERE scope = 'workbench' AND ref_id = 1")
        }
        XCTAssertEqual(try save(queue, loaded: "the goal", text: "my edit"), .changed)
        XCTAssertEqual(try row(queue)?["text"] as String?, "the goal, merged")
        XCTAssertEqual(try save(queue, loaded: "the goal", text: ""), .changed, "clearing a stale goal deletes nothing")
        XCTAssertEqual(try row(queue)?["text"] as String?, "the goal, merged")
    }

    /// The Save loaded no goal: it inserts while there is still none, and
    /// writes nothing when another insert got there first.
    func testGoalSaveOverNoGoalInsertsOnlyWhileThereIsNone() throws {
        let queue = try benchWithGoal(nil)
        XCTAssertEqual(try save(queue, loaded: "", text: "the first goal"), .saved("the first goal"))
        XCTAssertEqual(try row(queue)?["text"] as String?, "the first goal")
        XCTAssertEqual(try save(queue, loaded: "", text: "a racing goal"), .changed, "an insert raced by another insert")
        XCTAssertEqual(try row(queue)?["text"] as String?, "the first goal")
        XCTAssertEqual(try save(queue, loaded: "", text: "  "), .changed, "an empty field over a goal inserted meanwhile")
        XCTAssertEqual(try row(queue)?["text"] as String?, "the first goal")
    }

    /// An empty field clears the loaded goal; over no goal it writes nothing.
    func testGoalSaveOfAnEmptyFieldClearsTheGoal() throws {
        let queue = try benchWithGoal("the goal")
        XCTAssertEqual(try save(queue, loaded: "the goal", text: " \n"), .saved(""))
        XCTAssertNil(try row(queue))
        XCTAssertEqual(try save(queue, loaded: "", text: ""), .saved(""))
        XCTAssertNil(try row(queue))
    }

    /// A workbench merged or deleted: nothing is written, whatever was loaded.
    func testGoalSaveForADeletedWorkbenchWritesNothing() throws {
        let queue = try benchWithGoal(nil)
        try queue.write { try $0.execute(sql: "DELETE FROM projects WHERE id = 1") }
        XCTAssertEqual(try save(queue, loaded: "", text: "a goal"), .benchGone)
        XCTAssertEqual(try save(queue, loaded: "", text: ""), .benchGone)
        XCTAssertNil(try row(queue))

        let orphan = try benchWithGoal("the goal")
        try orphan.write { try $0.execute(sql: "DELETE FROM projects WHERE id = 1") }
        XCTAssertEqual(try save(orphan, loaded: "the goal", text: "my edit"), .benchGone)
        XCTAssertEqual(try save(orphan, loaded: "the goal", text: ""), .benchGone)
        XCTAssertEqual(try row(orphan)?["text"] as String?, "the goal", "a goal row left behind is not touched")
    }

    /// Trimmed and clipped to 2000 runes as Go's `ClipWatchmanInstruction`.
    func testGoalSaveClipsAsGoDoes() throws {
        let queue = try benchWithGoal(nil)
        let long = String(repeating: "я", count: 1999) + " " + String(repeating: "g", count: 10)
        XCTAssertEqual(try save(queue, loaded: "", text: "  " + long), .saved(String(repeating: "я", count: 1999)),
                       "cut at 2000 runes, then the trailing blank trimmed")
    }

    /// Trimmed by Go's blanks (`unicode.IsSpace`): U+200B is not one, so a
    /// goal the CLI stored with it re-saves byte for byte; U+3000 and NBSP are.
    func testGoalSaveTrimsAsGoTrims() throws {
        let queue = try benchWithGoal(nil)
        XCTAssertEqual(try save(queue, loaded: "", text: "\u{200B}the goal\u{200B}"), .saved("\u{200B}the goal\u{200B}"))
        XCTAssertEqual(try row(queue)?["text"] as String?, "\u{200B}the goal\u{200B}")
        XCTAssertEqual(WatchmanInstructionQueries.storedText("\u{3000}\u{A0}\u{2028} the goal\u{85}\u{0B}"), "the goal")
        XCTAssertEqual(WatchmanInstructionQueries.storedText("\u{FEFF}x"), "\u{FEFF}x")
    }

    /// Over Go's 64 KiB instruction limit (counted in UTF-8 before any trim,
    /// as the CLI reads it): refused with nothing written, not cut. At the
    /// limit it is clipped and saved as the CLI would.
    func testGoalSaveRefusesTextOverTheByteLimit() throws {
        let queue = try benchWithGoal("the goal")
        let max = WatchmanArmingCopy.instructionMaxBytes
        XCTAssertEqual(max, 64 << 10, "Go's db.WatchmanInstructionMaxBytes")
        let over = String(repeating: " ", count: max) + "x"
        XCTAssertEqual(try save(queue, loaded: "the goal", text: over), .tooLarge)
        XCTAssertEqual(try row(queue)?["text"] as String?, "the goal")
        XCTAssertEqual(try row(queue)?["updated_at"] as String?, "2025-01-01T00:00:00Z")

        let atLimit = String(repeating: " ", count: max - 1) + "x"
        XCTAssertEqual(try save(queue, loaded: "the goal", text: atLimit), .saved("x"))
    }

    /// A NUL is refused with nothing written (GRDB would store the text cut
    /// at it), as Go's `watchman instruct` refuses it.
    func testGoalSaveRefusesANUL() throws {
        let queue = try benchWithGoal("the goal")
        XCTAssertEqual(try save(queue, loaded: "the goal", text: "cut\u{0}here"), .containsNUL)
        XCTAssertEqual(try row(queue)?["text"] as String?, "the goal")
        let none = try benchWithGoal(nil)
        XCTAssertEqual(try save(none, loaded: "", text: "\u{0}"), .containsNUL)
        XCTAssertNil(try row(none))
    }
}
