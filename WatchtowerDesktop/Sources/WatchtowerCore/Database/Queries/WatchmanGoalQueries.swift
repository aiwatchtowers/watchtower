import GRDB

/// What the hand-over sheet opens with. Read only: the goal is written by
/// Go alone (`internal/watchmangoal`), each write a compare-and-set on the
/// revision.
package enum WatchmanGoalQueries {
    /// `shown`: the goal the session's Watchman view shows, which for one
    /// under an armed target may be a parent's; otherwise the session's own
    /// target's, where a hand-over writes. nil: no such agent session.
    package static func snapshot(_ db: Database, session: Int64, shown: Bool) throws -> WatchmanGoalSnapshot? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT ts.project_id, ts.target_id, COALESCE(t.text, ts.title) AS text,
              EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id) AS own_row
            FROM terminal_sessions ts LEFT JOIN targets t ON t.id = ts.target_id
            WHERE ts.id = ? AND ts.delete_requested_at IS NULL AND ts.kind <> 'shell'
            """, arguments: [session]) else { return nil }
        let target: Int64 = row["target_id"] ?? 0
        let goalTarget = shown ? try shownGoalTarget(db, from: target) : target
        let goal = try Row.fetchOne(
            db, sql: "SELECT goal, revision FROM watchman_goals WHERE target_id = ?", arguments: [goalTarget])
        let criteria = try String.fetchAll(
            db, sql: "SELECT text FROM watchman_criteria WHERE target_id = ? ORDER BY pos", arguments: [goalTarget])
        return WatchmanGoalSnapshot(
            sessionID: session, workbenchID: row["project_id"], sessionTarget: target, goalTarget: goalTarget,
            text: row["text"], goal: goal?["goal"], criteria: criteria, revision: goal?["revision"] ?? 0,
            ownRow: row["own_row"])
    }

    /// The nearest target with a goal from `target` up when an armed target
    /// covers it (the rule of `WatchmanArmingQueries`), else `target`.
    private static func shownGoalTarget(_ db: Database, from target: Int64) throws -> Int64 {
        var visited: Set<Int64> = []
        var nearest: Int64?
        var covered = false
        var next: Int64? = target
        while let id = next, visited.insert(id).inserted {
            if nearest == nil, try Bool.fetchOne(
                db, sql: "SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ?)", arguments: [id]) == true {
                nearest = id
            }
            covered = try covered || Bool.fetchOne(
                db, sql: "SELECT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = ?)",
                arguments: [id]) == true
            next = try Int64.fetchOne(db, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [id])
        }
        return covered ? nearest ?? target : target
    }
}
