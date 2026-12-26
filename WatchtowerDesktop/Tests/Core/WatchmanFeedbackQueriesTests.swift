import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerInterface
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

    /// The screen's rule (`WatchmanTwinDecision.isDecision`, the console's "decided" count and
    /// OK / Correct…) says yes exactly where the write does: a queued or
    /// deciding item, a parked one and a check are not decisions.
    func testScreenRuleMatchesTheWrite() throws {
        let queue = try TestDatabase.create()
        let cases: [(kind: String, outcome: String, state: String)] = [
            ("ask", "", "queued"), ("ask", "", "deciding"), ("ask", "parked", "done"), ("ask", "handed", "done"),
            ("check", "answered", "done"), ("ask", "answered", "done"), ("review_code", "changes", "done")
        ]
        for one in cases {
            let id = try queue.write { try item($0, kind: one.kind, outcome: one.outcome, state: one.state) }
            let wrote = try queue.write { try WatchmanFeedbackQueries.ok($0, itemID: id) }
            XCTAssertEqual(WatchmanTwinDecision.isDecision(state: one.state, kind: one.kind, outcome: one.outcome, choice: ""),
                           wrote, "\(one)")
        }
    }

    /// A leaf Watchman closed as the system (from `prior`), its relevance row and the journal item.
    private func closedLeaf(
        _ db: Database, prior: String, verdict: String = "done_already", closedAs: String = "done"
    ) throws -> (item: Int64, leaf: Int64) {
        let workbench = try Int64.fetchOne(db, sql: "SELECT id FROM projects LIMIT 1") ?? TestDatabase.insertWorkbench(db)
        let leaf = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, status: prior)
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

    private func undoable(_ queue: DatabaseQueue) throws -> Bool {
        let item = try queue.read { try WatchmanJournalQueries.nights($0, limit: 1).first?.decided.first }
        return try XCTUnwrap(item).undoable
    }

    /// Undo shows on a relevance close that still stands, and only once: an
    /// undone item (owner_done_at) or a leaf the owner keeps open loses it.
    /// The write itself is Go's (`watchman.undo_relevance`,
    /// `TestUndoWatchmanRelevance_*`), which re-checks the same test.
    func testUndoEligibleOnlyWhileTheCloseStands() throws {
        let queue = try TestDatabase.create()
        let (id, leaf) = try queue.write { try closedLeaf($0, prior: "in_progress") }
        XCTAssertTrue(try undoable(queue))
        try queue.write { try $0.execute(sql: "UPDATE watchman_relevance SET owner_kept = 1 WHERE target_id = ?", arguments: [leaf]) }
        XCTAssertFalse(try undoable(queue))
        try queue.write { db in
            try db.execute(sql: "UPDATE watchman_relevance SET owner_kept = 0 WHERE target_id = ?", arguments: [leaf])
            try db.execute(sql: "UPDATE watchman_items SET owner_done_at = '2026-11-17T08:00:00Z' WHERE id = ?", arguments: [id])
        }
        XCTAssertFalse(try undoable(queue))
    }

    /// An agent finished the task after Watchman closed it as obsolete: no Undo.
    func testUndoNotEligibleWhenAgentMovedTheLeaf() throws {
        let queue = try TestDatabase.create()
        let (_, leaf) = try queue.write { try closedLeaf($0, prior: "todo", verdict: "obsolete", closedAs: "dismissed") }
        try queue.write { try $0.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'agent' WHERE id = ?", arguments: [leaf]) }
        XCTAssertFalse(try undoable(queue))
    }

    /// A later system transition to the same status (a sync, a rollup) is not Watchman's close: no Undo.
    func testUndoNotEligibleAfterALaterSystemTransition() throws {
        let queue = try TestDatabase.create()
        let (_, leaf) = try queue.write { try closedLeaf($0, prior: "in_progress") }
        try queue.write { db in
            try db.execute(sql: "UPDATE targets SET status = 'todo', status_actor = 'system' WHERE id = ?", arguments: [leaf])
            try db.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'system' WHERE id = ?", arguments: [leaf])
        }
        XCTAssertFalse(try undoable(queue))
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

    /// Why the courier did not send it reaches the phone (H7): the Mac writes it only while the correction is
    /// unsent, and the send clears it, so the phone never shows Not sent beside Sent.
    func testCorrectionProblemOnlyWhileUnsent() throws {
        let queue = try TestDatabase.create()
        let id = try queue.write { try item($0) }
        let sql = "SELECT correction_problem FROM watchman_items WHERE id = ?"
        let problem = { try queue.read { try String.fetchOne($0, sql: sql, arguments: [id]) } }
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correctionProblem($0, itemID: id, reason: "x") },
                       "not corrected")
        try queue.write { _ = try WatchmanFeedbackQueries.correct($0, itemID: id, text: "Global") }
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.correctionProblem($0, itemID: id, reason: "no grant") })
        XCTAssertEqual(try problem(), "no grant")
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.correctionSent($0, itemID: id) })
        XCTAssertEqual(try problem(), "", "the send clears it")
        XCTAssertFalse(try queue.write { try WatchmanFeedbackQueries.correctionProblem($0, itemID: id, reason: "late") },
                       "a late failure never lands on a sent one")
        XCTAssertEqual(try problem(), "")
    }

    /// The corrections a Mac's courier owes a session (a phone's Correct…, #2732 H2): corrected on a phone, not
    /// sent, judged within the window; oldest first, with when it was judged and by which phone (F1, H3). One
    /// written on this Mac is never the courier's.
    func testUnsentCorrectionsWithinTheWindow() throws {
        let queue = try TestDatabase.create()
        let (old, fresh, sent, okd, mac) = try queue.write { db in
            (try item(db), try item(db), try item(db), try item(db), try item(db))
        }
        let now = second.addingTimeInterval(86_400)
        try queue.write { db in
            _ = try WatchmanFeedbackQueries.correct(db, itemID: old, text: "Too old", now: second.addingTimeInterval(-60))
            _ = try WatchmanFeedbackQueries.correct(db, itemID: fresh, text: "Global", now: second.addingTimeInterval(60))
            _ = try WatchmanFeedbackQueries.correct(db, itemID: sent, text: "Gone", now: second.addingTimeInterval(60))
            _ = try WatchmanFeedbackQueries.correctionSent(db, itemID: sent)
            _ = try WatchmanFeedbackQueries.ok(db, itemID: okd)
            _ = try WatchmanFeedbackQueries.correct(db, itemID: mac, text: "Mine", now: second.addingTimeInterval(60))
            try db.execute(sql: "UPDATE watchman_items SET feedback_device = 'phone-a' WHERE id IN (?, ?, ?, ?)",
                           arguments: [old, fresh, sent, okd])
        }
        let unsent = try queue.read { try WatchmanJournalQueries.unsentCorrections($0, since: now.addingTimeInterval(-86_400)) }
        XCTAssertEqual(unsent.map(\.id), [fresh])
        XCTAssertEqual(unsent.first?.feedbackText, "Global")
        XCTAssertEqual(unsent.first?.feedbackAt, second.addingTimeInterval(60))
        XCTAssertEqual(unsent.first?.feedbackDevice, "phone-a")
    }

    /// #2732 fix round 1 R2: a correction with a stored reason was tried by an earlier run — a cut-off one may already
    /// be in the agent's prompt — so the courier never sweeps it again after a relaunch; only the owner's Retry sends
    /// it. One never tried (no reason) is still swept.
    func testUnsentCorrectionsLeaveOutTheOnesWithAStoredReason() throws {
        let queue = try TestDatabase.create()
        let (tried, untried) = try queue.write { db in
            let tried = try item(db), untried = try item(db)
            for id in [tried, untried] {
                _ = try WatchmanFeedbackQueries.correct(db, itemID: id, text: "Fix", now: second.addingTimeInterval(60))
            }
            _ = try WatchmanFeedbackQueries.correctionProblem(
                db, itemID: tried, reason: "the line to session 3 was cut off and may be in its prompt")
            return (tried, untried)
        }
        try queue.write { try $0.execute(sql: "UPDATE watchman_items SET feedback_device = 'phone-a'") }
        let sweep = try queue.read {
            try WatchmanJournalQueries.unsentSweep($0, since: self.second, tried: [], held: [], limit: 20)
        }
        XCTAssertEqual(sweep.fresh.map(\.id), [untried])
        XCTAssertFalse(sweep.fresh.contains { $0.id == tried })
    }

    /// #2811 (P2): a phone's correction whose failure is already stored is not the courier's after a relaunch (only
    /// the owner's Retry sends it again); the journal's rows carry the stored reason for its Not sent.
    func testUnsentCorrectionsLeaveOutOnesWithAStoredProblem() throws {
        let queue = try TestDatabase.create()
        let (failed, fresh) = try queue.write { db in (try item(db), try item(db)) }
        try queue.write { db in
            _ = try WatchmanFeedbackQueries.correct(db, itemID: failed, text: "Global", now: second.addingTimeInterval(60))
            _ = try WatchmanFeedbackQueries.correct(db, itemID: fresh, text: "Later", now: second.addingTimeInterval(90))
            try db.execute(sql: "UPDATE watchman_items SET feedback_device = 'phone-a'")
            _ = try WatchmanFeedbackQueries.correctionProblem(db, itemID: failed, reason: "no grant")
        }
        let since = second
        let unsent = try queue.read { try WatchmanJournalQueries.unsentCorrections($0, since: since) }
        XCTAssertEqual(unsent.map(\.id), [fresh])
        let sweep = try queue.read { try WatchmanJournalQueries.unsentSweep($0, since: since, tried: [], held: []) }
        XCTAssertEqual(sweep.fresh.map(\.id), [fresh])
        let held = try queue.read { try WatchmanJournalQueries.unsentSweep($0, since: since, tried: [], held: [failed]) }
        XCTAssertEqual(held.held.first?.correctionProblem, "no grant", "the journal's rows carry the stored reason")
    }

    /// H4: the limit counts only the corrections not tried yet this run, so 21 held or failed ones never hide a
    /// newer one from the courier.
    func testUnsentCorrectionsLimitAfterTheTriedOnes() throws {
        let queue = try TestDatabase.create()
        let ids = try queue.write { db in
            try (0..<25).map { n in
                let id = try item(db)
                _ = try WatchmanFeedbackQueries.correct(db, itemID: id, text: "Fix \(n)",
                                                        now: second.addingTimeInterval(Double(n)))
                return id
            }
        }
        try queue.write { try $0.execute(sql: "UPDATE watchman_items SET feedback_device = 'phone-a'") }
        let tried = Set(ids.prefix(21))
        let unsent = try queue.read {
            try WatchmanJournalQueries.unsentCorrections($0, since: self.second, excluding: tried, limit: 20)
        }
        XCTAssertEqual(unsent.map(\.id), Array(ids.suffix(4)))
    }

    /// J1, J5 (#2732 fix round 3): a sweep's read. The limited part leaves out every id this run tried (held
    /// ones included), so 21 held ones never starve a newer one; the held ones are read again by id, whatever
    /// their number or age, and only while still a corrected, unsent row; and a phone's correction that is past
    /// the window, has no stored reason yet and was not tried is listed for its expiry reason.
    func testUnsentSweepReadsHeldOnesByIDAndListsExpiredOnes() throws {
        let queue = try TestDatabase.create()
        let since = second
        let (ids, old, oldWithReason, oldTried, okdHeld) = try queue.write { db in
            let ids = try (0..<25).map { n in
                let id = try item(db)
                _ = try WatchmanFeedbackQueries.correct(db, itemID: id, text: "Fix \(n)",
                                                        now: since.addingTimeInterval(Double(n)))
                return id
            }
            let old = try item(db), oldWithReason = try item(db), oldTried = try item(db), okdHeld = try item(db)
            for id in [old, oldWithReason, oldTried] {
                _ = try WatchmanFeedbackQueries.correct(db, itemID: id, text: "Late", now: since.addingTimeInterval(-60))
            }
            _ = try WatchmanFeedbackQueries.ok(db, itemID: okdHeld)
            _ = try WatchmanFeedbackQueries.correctionProblem(db, itemID: oldWithReason, reason: "waited")
            return (ids, old, oldWithReason, oldTried, okdHeld)
        }
        try queue.write { try $0.execute(sql: "UPDATE watchman_items SET feedback_device = 'phone-a'") }
        let held = Set(ids.prefix(21)).union([okdHeld])
        let sweep = try queue.read {
            try WatchmanJournalQueries.unsentSweep($0, since: since, tried: held.union([oldTried]), held: held, limit: 20)
        }
        XCTAssertEqual(sweep.fresh.map(\.id), Array(ids.suffix(4)), "no held one counts against the limit")
        XCTAssertEqual(sweep.held.map(\.id), Array(ids.prefix(21)), "every held one, by id; an OK'd one is gone")
        XCTAssertEqual(sweep.expired, [old], "past the window, no reason yet, never tried")
        XCTAssertFalse(sweep.expired.contains(oldWithReason))
    }
}
