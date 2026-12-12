import Foundation
import GRDB

/// The owner's morning feedback on the journal (spec §8.3, §10): the
/// writers of `watchman_items.check_done_at`, `owner_done_at` and
/// `correction_sent_at`, and with the phone's OK and Correct… (Go
/// `db.WatchmanItemFeedback`, on this same predicate — whoever judges first
/// wins) of `feedback`, `feedback_text` and `feedback_at`. Learning reads an OK'd or
/// corrected twin decision as a precedent (WATCHMAN-03), so OK and
/// Correct… take only a finished twin decision; a second tap, or an item
/// already given feedback, writes nothing. Each returns whether it wrote.
package enum WatchmanFeedbackQueries {
    /// A finished twin decision the owner has not judged yet: what OK and
    /// Correct… may write on. A parked, handed or owner-first item and a
    /// check are not the twin's decisions.
    private static let undecidedTwinDecision = "id = ? AND feedback = '' AND \(judgeableSQL)"

    /// `WatchmanItem.isJudgeable` in SQL, alias-free.
    package static let judgeableSQL = "state = 'done' AND kind != 'check' AND outcome IN ('answered', 'approved', 'changes')"

    /// The outcomes of a finished twin decision (the rule above).
    package static let decisionOutcomes: Set<String> = ["answered", "approved", "changes"]

    /// The rule above in Swift, for what the screen offers: a finished twin
    /// decision (feedback aside). A queued, deciding, parked or handed item
    /// and a check are not, so they are neither counted as decided nor
    /// offered OK / Correct… a write would refuse.
    package static func isTwinDecision(state: String, kind: String, outcome: String) -> Bool {
        state == "done" && kind != "check" && decisionOutcomes.contains(outcome)
    }

    /// OK: the twin's decision stands and becomes a precedent.
    @discardableResult
    package static func ok(_ db: Database, itemID: Int64, now: Date = Date()) throws -> Bool {
        try db.execute(sql: """
            UPDATE watchman_items SET feedback = 'ok', feedback_at = ?
            WHERE \(undecidedTwinDecision)
            """, arguments: [AutomationDates.format(now), itemID])
        return db.changesCount > 0
    }

    /// Correct…: the owner's own decision, stored as written (trimmed);
    /// learning weighs it above an OK. A blank correction is refused.
    @discardableResult
    package static func correct(_ db: Database, itemID: Int64, text: String, now: Date = Date()) throws -> Bool {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { throw WatchmanFeedbackError.blankCorrection }
        try db.execute(sql: """
            UPDATE watchman_items SET feedback = 'corrected', feedback_text = ?, feedback_at = ?
            WHERE \(undecidedTwinDecision)
            """, arguments: [text, AutomationDates.format(now), itemID])
        return db.changesCount > 0
    }

    /// A check Watchman passed on has been run: it leaves Checks nobody ran.
    @discardableResult
    package static func checkDone(_ db: Database, itemID: Int64, now: Date = Date()) throws -> Bool {
        try db.execute(sql: """
            UPDATE watchman_items SET check_done_at = ?
            WHERE id = ? AND kind = 'check' AND check_done_at IS NULL
            """, arguments: [AutomationDates.format(now), itemID])
        return db.changesCount > 0
    }

    /// Mark done on a waiting item (parked, handed, a guard denial, a
    /// handover whose next session did not start): it leaves Waiting for
    /// you. Not feedback: learning never reads it.
    @discardableResult
    package static func ownerDone(_ db: Database, itemID: Int64, now: Date = Date()) throws -> Bool {
        try db.execute(sql: """
            UPDATE watchman_items SET owner_done_at = ?
            WHERE id = ? AND owner_done_at IS NULL AND state = 'done'
              AND (outcome IN ('parked', 'handed') OR \(WatchmanItem.failedStepSQL))
            """, arguments: [AutomationDates.format(now), itemID])
        return db.changesCount > 0
    }

    /// The owner's correction reached a session (typed into it, or a new
    /// session started with it): it is no longer `Not sent` after a relaunch.
    @discardableResult
    package static func correctionSent(_ db: Database, itemID: Int64, now: Date = Date()) throws -> Bool {
        try db.execute(sql: """
            UPDATE watchman_items SET correction_sent_at = ?, correction_problem = ''
            WHERE id = ? AND feedback = 'corrected' AND correction_sent_at IS NULL
            """, arguments: [AutomationDates.format(now), itemID])
        return db.changesCount > 0
    }

    /// Why this Mac's courier did not send the correction: the phone shows it as Not sent (#2732 H7). Only while
    /// it is unsent, so a late failure never lands on a sent one; the send clears it.
    @discardableResult
    package static func correctionProblem(_ db: Database, itemID: Int64, reason: String) throws -> Bool {
        try db.execute(sql: """
            UPDATE watchman_items SET correction_problem = ?
            WHERE id = ? AND feedback = 'corrected' AND correction_sent_at IS NULL AND correction_problem != ?
            """, arguments: [reason, itemID, reason])
        return db.changesCount > 0
    }

    /// Whether Undo may reopen the leaf of relevance item `i` (an alias of
    /// `watchman_items`): the item is a finished close not overridden or
    /// undone, the leaf still has the status Watchman closed it with, Watchman
    /// still may close it (`owner_kept = 0`), and the leaf's newest status
    /// history row is the very row Watchman's close wrote
    /// (`closed_history_id`): nobody, agent, owner or sync, moved it since.
    /// The journal reads it per item (Undo shows only then); the write is
    /// Go's (`watchman.undo_relevance`, `db.UndoWatchmanRelevanceTx`), which
    /// re-checks the same test in its own transaction: `targets.status` is
    /// Go-owned.
    package static func undoEligibleSQL(_ i: String) -> String {
        """
        (\(i).kind = 'relevance' AND \(i).ref_kind = 'target' AND \(i).state = 'done'
         AND \(i).outcome != 'overridden' AND \(i).owner_done_at IS NULL
         AND EXISTS (SELECT 1 FROM watchman_relevance r JOIN targets t ON t.id = r.target_id
                     WHERE r.target_id = \(i).ref_id AND r.owner_kept = 0 AND r.closed_status != ''
                       AND r.closed_history_id > 0 AND t.status = r.closed_status
                       AND (SELECT h.id FROM target_status_history h
                            WHERE h.target_id = t.id ORDER BY h.id DESC LIMIT 1) = r.closed_history_id))
        """
    }
}

package enum WatchmanFeedbackError: Error, Equatable {
    /// Correct… with nothing written: no decision to learn.
    case blankCorrection
}

/// One of the owner's feedback writes, as a value (the journal's actions).
package enum WatchmanFeedbackWrite: Equatable, Sendable {
    case ok(Int64)
    case correct(Int64, String)
    case checkDone(Int64)
    case ownerDone(Int64)
    case correctionSent(Int64)
    case correctionProblem(Int64, String)

    /// Runs it; whether it wrote.
    package func apply(_ db: Database, now: Date = Date()) throws -> Bool {
        switch self {
        case let .ok(id): try WatchmanFeedbackQueries.ok(db, itemID: id, now: now)
        case let .correct(id, text): try WatchmanFeedbackQueries.correct(db, itemID: id, text: text, now: now)
        case let .checkDone(id): try WatchmanFeedbackQueries.checkDone(db, itemID: id, now: now)
        case let .ownerDone(id): try WatchmanFeedbackQueries.ownerDone(db, itemID: id, now: now)
        case let .correctionSent(id): try WatchmanFeedbackQueries.correctionSent(db, itemID: id, now: now)
        case let .correctionProblem(id, reason): try WatchmanFeedbackQueries.correctionProblem(db, itemID: id, reason: reason)
        }
    }
}
