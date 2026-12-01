import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The owner's feedback writes (spec §8.3, §10; WATCHMAN-03): OK, Correct…
/// and check done each write once, and only on what they are for.
final class WatchmanFeedbackQueriesTests: XCTestCase {
    private let first = AutomationDates.parse("2026-11-17T08:00:00Z") ?? .distantPast
    private let second = AutomationDates.parse("2026-11-17T09:00:00Z") ?? .distantPast

    @discardableResult
    private func item(_ db: Database, kind: String = "ask", outcome: String = "answered", state: String = "done") throws -> Int64 {
        let workbench = try Int64.fetchOne(db, sql: "SELECT id FROM projects LIMIT 1") ?? TestDatabase.insertWorkbench(db)
        let ref = try Int64.fetchOne(db, sql: "SELECT COALESCE(MAX(ref_id), 0) + 1 FROM watchman_items") ?? 1
        try db.execute(sql: """
            INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, question, choice,
                created_at)
            VALUES (?, ?, 'ask', ?, ?, ?, 'Store the window per workbench?', 'Per workbench', '2026-11-17T02:14:00Z')
            """, arguments: [workbench, kind, ref, state, outcome])
        return db.lastInsertedRowID
    }

    private func feedback(_ queue: DatabaseQueue, _ id: Int64) throws -> Row? {
        try queue.read {
            try Row.fetchOne($0, sql: "SELECT feedback, feedback_text, feedback_at, check_done_at FROM watchman_items WHERE id = ?",
                             arguments: [id])
        }
    }

    /// OK writes once: a second tap, and a Correct… after it, write nothing.
    func testOKWritesOnce() throws {
        let queue = try TestDatabase.create()
        let id = try queue.write { try item($0) }
        let (first, second) = (first, second)
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: id, now: first) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: id, now: second) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correct($0, itemID: id, text: "Global", now: second) })
        let row = try XCTUnwrap(feedback(queue, id))
        XCTAssertEqual(row["feedback"], "ok")
        XCTAssertEqual(row["feedback_text"], "")
        XCTAssertEqual(row["feedback_at"], "2026-11-17T08:00:00Z")
    }

    /// Correct… stores the owner's words, trimmed, once; a blank one is refused.
    func testCorrectStoresTextOnce() throws {
        let queue = try TestDatabase.create()
        let id = try queue.write { try item($0) }
        let (first, second) = (first, second)
        XCTAssertThrowsError(try queue.write { try WatchmanFeedbackQueries.correct($0, itemID: id, text: "  \n ") }) {
            XCTAssertEqual($0 as? WatchmanFeedbackError, .blankCorrection)
        }
        XCTAssertTrue(try queue.write {
            try WatchmanFeedbackQueries.correct($0, itemID: id, text: "  Global, one window for all.\n", now: first)
        })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correct($0, itemID: id, text: "Other", now: second) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: id, now: second) })
        let row = try XCTUnwrap(feedback(queue, id))
        XCTAssertEqual(row["feedback"], "corrected")
        XCTAssertEqual(row["feedback_text"], "Global, one window for all.")
        XCTAssertEqual(row["feedback_at"], "2026-11-17T08:00:00Z")
    }

    /// Only a finished twin decision takes OK or Correct…: a parked, handed,
    /// owner-first or superseded item, a check and an item still deciding are not the
    /// twin's decisions, so learning must never read them as one.
    func testOnlyTwinDecisionsTakeFeedback() throws {
        let queue = try TestDatabase.create()
        let ids = try queue.write { db in
            [try item(db, outcome: "parked"), try item(db, outcome: "handed"), try item(db, outcome: "owner_first"),
             try item(db, outcome: "superseded"),
             try item(db, kind: "check"), try item(db, outcome: "", state: "deciding")]
        }
        for id in ids {
            XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: id) }, "item \(id)")
            XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correct($0, itemID: id, text: "x") }, "item \(id)")
            XCTAssertEqual(try feedback(queue, id)?["feedback"], "")
        }
        let approved = try queue.write { try item($0, kind: "review_code", outcome: "approved") }
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: approved) })
    }

    /// A leaf Watchman closed as the system (from `prior`), its relevance row and the journal item.
    private func closedLeaf(
        _ db: Database, prior: String, verdict: String = "done_already", closedAs: String = "done", parent: Int64? = nil
    ) throws -> (item: Int64, leaf: Int64) {
        let workbench = try Int64.fetchOne(db, sql: "SELECT id FROM projects LIMIT 1") ?? TestDatabase.insertWorkbench(db)
        let leaf = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, status: prior, parentID: parent)
        try db.execute(sql: "UPDATE targets SET status = ?, status_actor = 'system', progress = 1.0 WHERE id = ?",
                       arguments: [closedAs, leaf])
        try db.execute(sql: """
            INSERT INTO watchman_relevance (target_id, main_head, verdict, closed_status, closed_history_id, checked_at)
            VALUES (?, 'abc', ?, ?, (SELECT MAX(id) FROM target_status_history WHERE target_id = ?), '2026-11-17T02:00:00Z')
            """, arguments: [leaf, verdict, closedAs, leaf])
        try db.execute(sql: """
            INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, question,
                choice, unsure, created_at)
            VALUES (?, ?, 'relevance', 'target', ?, 'done', 'answered', 'Task closed', ?, 1, '2026-11-17T02:14:00Z')
            """, arguments: [workbench, leaf, leaf, verdict == "obsolete" ? "obsolete" : "done"])
        return (db.lastInsertedRowID, leaf)
    }

    /// Undo on a relevance close reopens the leaf at the status it held before the
    /// close, as the owner, and keeps it open.
    func testUndoRelevanceReopensTargetAsOwner() throws {
        let queue = try TestDatabase.create()
        let (id, leaf) = try queue.write { try closedLeaf($0, prior: "in_progress") }
        XCTAssertTrue(try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first?.undoable } ?? false)
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id, now: first) })
        try queue.read { db in
            XCTAssertEqual(try String.fetchOne(db, sql: "SELECT status FROM targets WHERE id = ?", arguments: [leaf]), "in_progress")
            XCTAssertEqual(try String.fetchOne(db, sql: """
                SELECT actor FROM target_status_history WHERE target_id = ? ORDER BY id DESC LIMIT 1
                """, arguments: [leaf]), "owner")
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT owner_kept FROM watchman_relevance WHERE target_id = ?",
                                            arguments: [leaf]), 1)
            XCTAssertEqual(try String.fetchOne(db, sql: "SELECT owner_done_at FROM watchman_items WHERE id = ?",
                                               arguments: [id]), "2026-11-17T08:00:00Z")
        }
        // Once only.
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id, now: second) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id + 99) })
    }

    /// An agent finished the task after Watchman closed it as obsolete: Undo changes nothing.
    func testUndoRelevanceIsNoOpWhenAgentMovedTheLeaf() throws {
        let queue = try TestDatabase.create()
        let (id, leaf) = try queue.write { try closedLeaf($0, prior: "todo", verdict: "obsolete", closedAs: "dismissed") }
        try queue.write { try $0.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'agent' WHERE id = ?", arguments: [leaf]) }
        XCTAssertFalse(try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first?.undoable } ?? true)
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id, now: first) })
        try queue.read { db in
            XCTAssertEqual(try String.fetchOne(db, sql: "SELECT status FROM targets WHERE id = ?", arguments: [leaf]), "done")
            XCTAssertEqual(try Int.fetchOne(db, sql: "SELECT owner_kept FROM watchman_relevance WHERE target_id = ?",
                                            arguments: [leaf]), 0)
            XCTAssertNil(try String.fetchOne(db, sql: "SELECT owner_done_at FROM watchman_items WHERE id = ?", arguments: [id]))
        }
    }

    /// A later system transition to the same status (a sync, a rollup) is not Watchman's close: no Undo.
    func testUndoRelevanceIsNoOpAfterALaterSystemTransition() throws {
        let queue = try TestDatabase.create()
        let (id, leaf) = try queue.write { try closedLeaf($0, prior: "in_progress") }
        try queue.write { db in
            try db.execute(sql: "UPDATE targets SET status = 'todo', status_actor = 'system' WHERE id = ?", arguments: [leaf])
            try db.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'system' WHERE id = ?", arguments: [leaf])
        }
        XCTAssertFalse(try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first?.undoable } ?? true)
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id) })
        XCTAssertEqual(try queue.read { try String.fetchOne($0, sql: "SELECT status FROM targets WHERE id = ?", arguments: [leaf]) }, "done")
    }

    /// Reopening a done leaf takes its progress and its parent's back, and touches updated_at.
    func testUndoRelevanceRecomputesProgress() throws {
        let queue = try TestDatabase.create()
        let (id, leaf, parent) = try queue.write { db -> (Int64, Int64, Int64) in
            let workbench = try Int64.fetchOne(db, sql: "SELECT id FROM projects LIMIT 1") ?? TestDatabase.insertWorkbench(db)
            let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, status: "in_progress")
            let closed = try closedLeaf(db, prior: "todo", parent: parent)
            try db.execute(sql: "UPDATE targets SET progress = 1.0, updated_at = '2020-01-01T00:00:00Z' WHERE id IN (?, ?)",
                           arguments: [closed.leaf, parent])
            return (closed.item, closed.leaf, parent)
        }
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.undoRelevance($0, itemID: id) })
        try queue.read { db in
            XCTAssertEqual(try Double.fetchOne(db, sql: "SELECT progress FROM targets WHERE id = ?", arguments: [leaf]), 0.0)
            XCTAssertEqual(try Double.fetchOne(db, sql: "SELECT progress FROM targets WHERE id = ?", arguments: [parent]), 0.0)
            XCTAssertNotEqual(try String.fetchOne(db, sql: "SELECT updated_at FROM targets WHERE id = ?", arguments: [leaf]),
                              "2020-01-01T00:00:00Z")
        }
    }

    /// Check done stamps the check once, and it leaves Checks nobody ran.
    func testCheckDoneLeavesChecksList() throws {
        let queue = try TestDatabase.create()
        let (check, ask) = try queue.write { (try item($0, kind: "check"), try item($0)) }
        let (first, second) = (first, second)
        let checks = { try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.checks.map(\.id) } }
        XCTAssertEqual(try checks(), [check])
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.checkDone($0, itemID: check, now: first) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.checkDone($0, itemID: check, now: second) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.checkDone($0, itemID: ask) })
        XCTAssertEqual(try checks(), [])
        let row = try XCTUnwrap(feedback(queue, check))
        XCTAssertEqual(row["check_done_at"], "2026-11-17T08:00:00Z")
        XCTAssertEqual(row["feedback"], "", "check done is not feedback")
    }

    /// The journal reads the owner's correction back.
    func testJournalReadsTheCorrection() throws {
        let queue = try TestDatabase.create()
        let id = try queue.write { try item($0) }
        try queue.write { _ = try WatchmanFeedbackQueries.correct($0, itemID: id, text: "Global") }
        let decided = try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided }
        XCTAssertEqual(decided?.first?.feedback, "corrected")
        XCTAssertEqual(decided?.first?.feedbackText, "Global")
    }

    /// Mark done on a waiting item: it leaves Waiting for you, once;
    /// feedback is untouched and a decision refuses it. (The Inbox entry's
    /// waiting count is Go's: `db.WatchmanJournalSummaryTx`.)
    func testOwnerDoneClearsWaitingOnce() throws {
        let queue = try TestDatabase.create()
        let (parked, answered) = try queue.write { (try item($0, outcome: "parked"), try item($0)) }
        let shown = { try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.waiting.map(\.id) } }
        XCTAssertEqual(try shown(), [parked])
        let first = first
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: parked, now: first) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: parked) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: answered) })
        XCTAssertEqual(try shown(), [])
        let night = try XCTUnwrap(queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first })
        XCTAssertFalse(night.decided.contains { $0.id == parked }, "a done waiting item is not a decision")
        let row = try XCTUnwrap(feedback(queue, parked))
        XCTAssertEqual(row["feedback"], "", "Mark done is not feedback")
    }

    /// Mark done takes a stall item (parked by Go's stall watch); OK and
    /// Correct… do not — it is not a decision (tuning spec §4b).
    func testOwnerDoneTakesAStall() throws {
        let queue = try TestDatabase.create()
        let stall = try queue.write { try item($0, kind: "stall", outcome: "parked") }
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: stall) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correct($0, itemID: stall, text: "Go on") })
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: stall) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: stall) }, "once")
    }

    /// correction_sent_at is written once, and only on a corrected item.
    func testCorrectionSentOnce() throws {
        let queue = try TestDatabase.create()
        let id = try queue.write { try item($0) }
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correctionSent($0, itemID: id) }, "not corrected")
        try queue.write { _ = try WatchmanFeedbackQueries.correct($0, itemID: id, text: "Global") }
        XCTAssertEqual(try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first?.correctionUnsent },
                       true)
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.correctionSent($0, itemID: id) })
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correctionSent($0, itemID: id) })
        XCTAssertEqual(try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first?.correctionUnsent },
                       false)
    }
}
