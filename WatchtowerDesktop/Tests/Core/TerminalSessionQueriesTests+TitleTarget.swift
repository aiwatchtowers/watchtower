import XCTest
import GRDB
import WatchtowerCore
import WatchtowerTestSupport

/// `title_target_id` (00213, board #2464): which titles a later binding may
/// rename, and the title reads of the Desktop's title poll.
extension TerminalSessionQueriesTests {
    private func session(_ project: Int64, _ title: String, target: Int64?, fromTarget: Bool)
        -> TerminalSessionQueries.NewSession {
        .init(projectID: project, kind: .claude, title: title, targetID: target, folderPath: "/tmp/acme",
              claudeSessionID: UUID().uuidString, titleFromTarget: fromTarget)
    }

    private func titleTarget(_ db: Database, _ id: Int64) throws -> Int64? {
        let row = try Row.fetchOne(db, sql: "SELECT title_target_id FROM terminal_sessions WHERE id = ?", arguments: [id])
        return row?["title_target_id"]
    }

    /// The Desktop's own insert (no Go start) records a target-derived title
    /// as Go's start does, so Go's `SetSessionTarget` renames it on a rebind;
    /// a title the caller chose records nothing.
    func testCreateRecordsATargetDerivedTitle() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Ship it")
            let derived = try TerminalSessionQueries.create(db, session(project, "Ship it", target: target, fromTarget: true))
            let chosen = try TerminalSessionQueries.create(db, session(project, "Mine", target: target, fromTarget: false))
            XCTAssertEqual(try titleTarget(db, derived.id), target)
            XCTAssertNil(try titleTarget(db, chosen.id))
        }
    }

    /// An owner rename clears the marker, so no binding renames the title.
    func testRenameClearsTheTitleTarget() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Ship it")
            let row = try TerminalSessionQueries.create(db, session(project, "Ship it", target: target, fromTarget: true))
            try TerminalSessionQueries.rename(db, id: row.id, title: "Mine")
            XCTAssertNil(try titleTarget(db, row.id))
            XCTAssertEqual(try TerminalSessionQueries.fetch(db, id: row.id)?.titleSource, .user)
        }
    }

    /// A database before 00213: create and rename still work.
    func testCreateAndRenameWithoutTheTitleTargetColumn() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "ALTER TABLE terminal_sessions DROP COLUMN title_target_id")
            let project = try TestDatabase.insertWorkbench(db)
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Ship it")
            let row = try TerminalSessionQueries.create(db, session(project, "Ship it", target: target, fromTarget: true))
            try TerminalSessionQueries.rename(db, id: row.id, title: "Mine")
            let stored = try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
            XCTAssertEqual(stored.title, "Mine")
            XCTAssertEqual(stored.titleSource, .user)
        }
    }

    /// More ids than one statement binds are read in chunks; ids past the
    /// first chunk are found too, a gone or deleting row is left out.
    func testTitlesReadsMoreIDsThanOneChunk() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let first = try TerminalSessionQueries.create(db, session(project, "One", target: nil, fromTarget: false))
            let last = try TerminalSessionQueries.create(db, session(project, "Two", target: nil, fromTarget: false))
            let deleting = try TerminalSessionQueries.create(db, session(project, "Three", target: nil, fromTarget: false))
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-11-29T10:00:00Z' WHERE id = ?",
                           arguments: [deleting.id])
            let gone = (1...(2 * TerminalSessionQueries.titlesChunk)).map { Int64(1_000_000 + $0) }
            let titles = try TerminalSessionQueries.titles(db, ids: [first.id, deleting.id] + gone + [last.id])
            XCTAssertEqual(titles, [first.id: "One", last.id: "Two"])
        }
    }
}
