import Foundation
import GRDB

/// Reads of `session_decisions` (board #2640). Read-only by contract: Go's
/// `record_decision` inserts, nothing updates, deletes come only from the
/// workbench-delete cascade (SDEC-02 scans the Swift sources for writes).
package enum SessionDecisionQueries {
    // MARK: - Fetch

    /// The scope's decisions, newest first, with the session's and target's
    /// titles joined in (nil when that row is gone, or the session is being
    /// deleted — PROJ-17: it reads as removed, the decision stays). `decidedBy` keeps one
    /// kind; `sessionID` narrows a workbench-wide list to one session.
    package static func fetch(
        _ db: Database, scope: SessionDecisionScope, decidedBy: SessionDecision.DecidedBy?, sessionID: Int64?
    ) throws -> [SessionDecision] {
        let (scopeSQL, scopeArg) = scopeFilter(scope)
        var conditions = [scopeSQL]
        var arguments: [any DatabaseValueConvertible] = [scopeArg]
        if let decidedBy {
            conditions.append("d.decided_by = ?")
            arguments.append(decidedBy.rawValue)
        }
        if let sessionID {
            conditions.append("d.session_id = ?")
            arguments.append(sessionID)
        }
        return try SessionDecision.fetchAll(db, sql: """
            \(selectSQL)
            WHERE \(conditions.joined(separator: " AND "))
            ORDER BY d.created_at DESC, d.id DESC
            """, arguments: StatementArguments(arguments))
    }

    /// One decision by id, joined as the list reads it; nil once it is gone
    /// (its workbench was deleted).
    package static func decision(_ db: Database, id: Int64) throws -> SessionDecision? {
        try SessionDecision.fetchOne(db, sql: "\(selectSQL) WHERE d.id = ?", arguments: [id])
    }

    /// `why` of a decision the owner said in the Watchman chat: Go's `db.OwnerChatDecisionWhy`, word for word.
    package static let ownerChatWhy = "Said in the Watchman chat"

    /// The decisions the owner said in the Watchman chat of the goal of `target` or of a target under it: the
    /// newest, and how many there are. The rows are those of Go's `ofOwnerChat` (`db.OwnerChatDecisionSQL`), the
    /// targets those of Go's `subtree`: of this workbench, without a dismissed one and what is under it.
    package static func saidInWatchmanChat(
        _ db: Database, target: Int64, workbench: Int64, limit: Int
    ) throws -> (newest: [SessionDecision], total: Int) {
        let subtree = """
            WITH RECURSIVE sub(id) AS (
              SELECT id FROM targets WHERE id = ?1 AND project_id = ?2
              UNION
              SELECT c.id FROM targets c JOIN sub ON c.parent_id = sub.id
              WHERE +c.project_id = ?2 AND c.status <> 'dismissed'
            )
            """
        let matching = """
            d.workbench_id = ?2 AND d.target_id IN (SELECT id FROM sub)
              AND d.decided_by = 'owner' AND d.session_id IS NULL AND d.why = '\(ownerChatWhy)'
            """
        let newest = try SessionDecision.fetchAll(db, sql: """
            \(subtree) \(selectSQL) WHERE \(matching) ORDER BY d.created_at DESC, d.id DESC LIMIT ?3
            """, arguments: [target, workbench, limit])
        let total = try Int.fetchOne(db, sql: """
            \(subtree) SELECT COUNT(*) FROM session_decisions d WHERE \(matching)
            """, arguments: [target, workbench])
        return (newest, total ?? 0)
    }

    private static let selectSQL = """
        SELECT d.id, d.workbench_id, d.session_id, d.target_id, d.ask_id, d.decided_by, d.decision,
               d.why, d.if_wrong, d.owner_quote, d.created_at,
               ts.title AS session_title, t.text AS target_title
        FROM session_decisions d
        LEFT JOIN terminal_sessions ts ON ts.id = d.session_id AND ts.delete_requested_at IS NULL
        LEFT JOIN targets t ON t.id = d.target_id
        """

    // MARK: - Counts

    /// How many decisions in the scope each kind of decider made; a kind
    /// with none is absent.
    package static func counts(
        _ db: Database, scope: SessionDecisionScope
    ) throws -> [SessionDecision.DecidedBy: Int] {
        let (scopeSQL, scopeArg) = scopeFilter(scope)
        let rows = try Row.fetchAll(db, sql: """
            SELECT d.decided_by, COUNT(*) AS n FROM session_decisions d
            WHERE \(scopeSQL) GROUP BY d.decided_by
            """, arguments: [scopeArg])
        var counts: [SessionDecision.DecidedBy: Int] = [:]
        for row in rows {
            guard let kind = SessionDecision.DecidedBy(rawValue: row["decided_by"]) else { continue }
            counts[kind] = row["n"]
        }
        return counts
    }

    // MARK: - Sessions

    /// The workbench's sessions that recorded a decision and still exist
    /// (none being deleted, PROJ-17), newest first: the workbench list's session picker.
    package static func sessions(_ db: Database, workbenchID: Int64) throws -> [SessionDecisionSessionOption] {
        try SessionDecisionSessionOption.fetchAll(db, sql: """
            SELECT ts.id, ts.title FROM terminal_sessions ts
            WHERE ts.delete_requested_at IS NULL
              AND ts.id IN (SELECT session_id FROM session_decisions WHERE workbench_id = ? AND session_id IS NOT NULL)
            ORDER BY ts.id DESC
            """, arguments: [workbenchID])
    }

    private static func scopeFilter(_ scope: SessionDecisionScope) -> (String, Int64) {
        switch scope {
        case let .session(id): ("d.session_id = ?", id)
        case let .target(id): ("d.target_id = ?", id)
        case let .workbench(id): ("d.workbench_id = ?", id)
        }
    }
}
