import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The session decisions journal's reads (spec 2026-12-04, board #2640).
/// The Desktop never writes the table; the rows here stand in for
/// `record_decision`'s inserts.
final class SessionDecisionQueriesTests: XCTestCase {
    private struct Fixture {
        let workbench: Int64
        let other: Int64
        let session7: Int64
        let session4: Int64
        let target: Int64
        let otherTarget: Int64
    }

    private func makeFixture(_ db: Database) throws -> Fixture {
        let workbench = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
        let other = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
        let target = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, text: "Single-user lock file")
        let otherTarget = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, text: "Export format")
        let session7 = try insertSession(db, workbench: workbench, title: "Session 7")
        let session4 = try insertSession(db, workbench: workbench, title: "Session 4")
        return Fixture(workbench: workbench, other: other, session7: session7, session4: session4,
                       target: target, otherTarget: otherTarget)
    }

    private func insertSession(_ db: Database, workbench: Int64, title: String) throws -> Int64 {
        try db.execute(sql: """
            INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', ?, '/tmp/acme')
            """, arguments: [workbench, title])
        return db.lastInsertedRowID
    }

    @discardableResult
    private func insertDecision(
        _ db: Database,
        workbench: Int64,
        session: Int64?,
        target: Int64? = nil,
        ask: Int64? = nil,
        by: String = "agent",
        decision: String,
        quote: String = "",
        created: String
    ) throws -> Int64 {
        try db.execute(sql: """
            INSERT INTO session_decisions (workbench_id, session_id, target_id, ask_id, decided_by, decision,
                why, if_wrong, owner_quote, created_at)
            VALUES (?, ?, ?, ?, ?, ?, 'a reason', 'a risk', ?, ?)
            """, arguments: [workbench, session, target, ask, by, decision, quote, created])
        return db.lastInsertedRowID
    }

    private func seed(_ queue: DatabaseQueue) throws -> Fixture {
        try queue.write { db in
            let fixture = try makeFixture(db)
            try insertDecision(db, workbench: fixture.workbench, session: fixture.session7, target: fixture.target,
                               decision: "Lock file is created 0600", created: "2026-12-04T10:42:00Z")
            try insertDecision(db, workbench: fixture.workbench, session: fixture.session7,
                               target: fixture.otherTarget, by: "owner",
                               decision: "The Learn card links to the projects tab", created: "2026-12-04T11:05:00Z")
            try insertDecision(db, workbench: fixture.workbench, session: fixture.session7, target: fixture.target,
                               decision: "Keep the old export format", created: "2026-12-04T11:31:00Z")
            try insertDecision(db, workbench: fixture.workbench, session: fixture.session4, by: "owner",
                               decision: "Skip the Linux build", quote: "skip linux, we do it later",
                               created: "2026-12-04T12:08:00Z")
            try insertDecision(db, workbench: fixture.workbench, session: fixture.session4, target: fixture.target,
                               by: "watchman", decision: "Retry the upload once", created: "2026-12-04T13:20:00Z")
            // Another workbench's row never shows here.
            let foreign = try insertSession(db, workbench: fixture.other, title: "Session 1")
            try insertDecision(db, workbench: fixture.other, session: foreign, decision: "Elsewhere",
                               created: "2026-12-04T14:00:00Z")
            return fixture
        }
    }

    /// A quote of several lines (a whole message from the Watchman chat) shows
    /// on the row's one line with its line breaks as spaces; the text is kept.
    func testOwnerQuoteLineFoldsLineBreaks() {
        func line(_ quote: String) -> String {
            SessionDecision(
                id: 1, workbenchID: 1, sessionID: nil, targetID: 1, askID: nil, decidedBy: .owner,
                decision: "Keep task 8", why: "", ifWrong: "", ownerQuote: quote,
                createdAt: "2026-12-30T10:00:00Z", sessionTitle: nil, targetTitle: nil
            ).ownerQuoteLine
        }
        XCTAssertEqual(line("Keep task 8.\r\n\r\n  Drop task 9.\nNot before Friday."), "Keep task 8. Drop task 9. Not before Friday.")
        XCTAssertEqual(line("keep  task 8 for now"), "keep  task 8 for now")
        XCTAssertEqual(line(""), "")
    }

    func testFetchSessionScopeNewestFirst() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        let rows = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .session(fixture.session7), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(rows.map(\.decision), [
            "Keep the old export format", "The Learn card links to the projects tab", "Lock file is created 0600"
        ])
        let first = try XCTUnwrap(rows.first)
        XCTAssertEqual(first.decidedBy, .agent)
        XCTAssertEqual(first.why, "a reason")
        XCTAssertEqual(first.ifWrong, "a risk")
        XCTAssertEqual(first.sessionTitle, "Session 7")
        XCTAssertEqual(first.targetTitle, "Single-user lock file")
        XCTAssertEqual(first.targetID, fixture.target)
        XCTAssertEqual(first.workbenchID, fixture.workbench)
    }

    func testFetchTargetScope() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        let rows = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .target(fixture.target), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(rows.map(\.decision), [
            "Retry the upload once", "Keep the old export format", "Lock file is created 0600"
        ])
    }

    func testFetchWorkbenchScopeWithSessionFilter() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        let all = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .workbench(fixture.workbench), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(all.count, 5, "the other workbench's row stays out")
        let session4 = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .workbench(fixture.workbench), decidedBy: nil,
                                             sessionID: fixture.session4)
        }
        XCTAssertEqual(session4.map(\.decision), ["Retry the upload once", "Skip the Linux build"])
        XCTAssertEqual(session4.last?.ownerQuote, "skip linux, we do it later")
        let options = try queue.read { try SessionDecisionQueries.sessions($0, workbenchID: fixture.workbench) }
        XCTAssertEqual(options.map(\.title), ["Session 4", "Session 7"], "newest session first")
    }

    func testFilterByDecidedBy() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        let owner = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .workbench(fixture.workbench), decidedBy: .owner, sessionID: nil)
        }
        XCTAssertEqual(owner.map(\.decision), ["Skip the Linux build", "The Learn card links to the projects tab"])
        let watchman = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .session(fixture.session4), decidedBy: .watchman, sessionID: nil)
        }
        XCTAssertEqual(watchman.map(\.decision), ["Retry the upload once"])
    }

    func testCounts() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        let workbench = try queue.read { try SessionDecisionQueries.counts($0, scope: .workbench(fixture.workbench)) }
        XCTAssertEqual(workbench, [.owner: 2, .watchman: 1, .agent: 2])
        let session = try queue.read { try SessionDecisionQueries.counts($0, scope: .session(fixture.session7)) }
        XCTAssertEqual(session, [.owner: 1, .agent: 2])
        let empty = try queue.read { try SessionDecisionQueries.counts($0, scope: .target(fixture.otherTarget + 100)) }
        XCTAssertEqual(empty, [:])
    }

    func testDeletedSessionRowHasNilSessionTitle() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        try queue.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [fixture.session4]) }
        let rows = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .workbench(fixture.workbench), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(rows.count, 5, "the journal outlives the session row")
        let removed = rows.filter { $0.sessionID == nil }
        XCTAssertEqual(removed.map(\.decision), ["Retry the upload once", "Skip the Linux build"])
        XCTAssertTrue(removed.allSatisfy { $0.sessionTitle == nil })
        let options = try queue.read { try SessionDecisionQueries.sessions($0, workbenchID: fixture.workbench) }
        XCTAssertEqual(options.map(\.title), ["Session 7"], "a removed session is not a pick")
    }

    /// PROJ-17: a session whose delete is under way already reads as
    /// removed; its decisions stay.
    func testSessionBeingDeletedReadsAsRemoved() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        try queue.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-04T15:00:00Z' WHERE id = ?",
                           arguments: [fixture.session4])
        }
        let rows = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .workbench(fixture.workbench), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(rows.count, 5)
        XCTAssertEqual(rows.filter { $0.sessionTitle == nil }.map(\.decision),
                       ["Retry the upload once", "Skip the Linux build"])
        let options = try queue.read { try SessionDecisionQueries.sessions($0, workbenchID: fixture.workbench) }
        XCTAssertEqual(options.map(\.title), ["Session 7"])
    }

    func testDeletedTargetRowHasNilTargetTitle() throws {
        let queue = try TestDatabase.create()
        let fixture = try seed(queue)
        try queue.write { try $0.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [fixture.target]) }
        let rows = try queue.read {
            try SessionDecisionQueries.fetch($0, scope: .session(fixture.session7), decidedBy: nil, sessionID: nil)
        }
        XCTAssertEqual(rows.count, 3)
        let lock = try XCTUnwrap(rows.first { $0.decision == "Lock file is created 0600" })
        XCTAssertNil(lock.targetID)
        XCTAssertNil(lock.targetTitle)
        XCTAssertEqual(rows.first { $0.decidedBy == .owner }?.targetTitle, "Export format")
    }
}
