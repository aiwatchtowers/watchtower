import GRDB

/// What the hand-over sheet opens with. Read only: the goal is written by
/// Go alone (`internal/watchmangoal`), each write a compare-and-set on the
/// revision.
package enum WatchmanGoalQueries {
    /// What the sheet of `scope` opens with; nil: no such session or target.
    package static func snapshot(_ db: Database, scope: WatchmanArmScope, shown: Bool) throws -> WatchmanGoalSnapshot? {
        switch scope {
        case let .session(id): try snapshot(db, session: id, shown: shown)
        case let .target(id): try snapshot(db, target: id)
        case .allRunning: nil
        }
    }

    /// How every session stands with the tray, which asks for neither a goal
    /// (Go's `WithoutGoal` refuses a session whose own target has none), nor who
    /// merges (a project without a readable choice of its own never chose), nor
    /// who approves (Go's `watchmanNeedReviews` wants all three `review_*` rows).
    /// A session in no project never reaches the tray: Go's `--all-running`
    /// check lists only sessions on a workbench. A session short of several
    /// counts once: no goal first, then merging.
    package static func trayStandings(_ db: Database) throws -> [Int64: WatchmanTrayStanding] {
        let held = try WatchmanArmingQueries.armedSessions(db)
        let rows = try Row.fetchAll(db, sql: """
            SELECT ts.id, ts.project_id, s.value AS auto_merge,
              EXISTS (SELECT 1 FROM watchman_goals g WHERE g.target_id = ts.target_id) AS has_goal,
              (SELECT COUNT(*) FROM watchman_project_settings r WHERE r.workbench_id = ts.project_id
                 AND r.key IN ('review_design', 'review_spec', 'review_plan')) AS reviews
            FROM terminal_sessions ts
            LEFT JOIN watchman_project_settings s ON s.workbench_id = ts.project_id AND s.key = 'auto_merge'
            WHERE ts.delete_requested_at IS NULL
            """)
        return Dictionary(uniqueKeysWithValues: rows.map { row -> (Int64, WatchmanTrayStanding) in
            let (id, project, hasGoal): (Int64, Int64?, Bool) = (row["id"], row["project_id"], row["has_goal"])
            let choice = (row["auto_merge"] as String?).flatMap(WatchmanMergeChoice.init(rawValue:))
            let merging = project == nil || choice != nil
            let reviewed = (row["reviews"] as Int) == WatchmanReviewDoc.allCases.count
            if hasGoal, merging, reviewed { return (id, .ready(mergesMain: choice == .all)) }
            if held[id] != nil { return (id, .held) }
            if !hasGoal { return (id, .noGoal) }
            return (id, merging ? .reviewsUnset : .mergingUnset)
        })
    }

    private static func snapshot(_ db: Database, target: Int64) throws -> WatchmanGoalSnapshot? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT t.project_id, t.text, p.name AS workbench_name,
              EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'target' AND a.ref_id = t.id) AS own_row
            FROM targets t LEFT JOIN projects p ON p.id = t.project_id WHERE t.id = ?
            """, arguments: [target]) else { return nil }
        let stored = try Self.stored(db, target: target)
        return WatchmanGoalSnapshot(
            scope: .target(target), workbenchID: row["project_id"], sessionTarget: target, text: row["text"],
            goal: stored.goal, criteria: stored.criteria, revision: stored.revision, ownRow: row["own_row"],
            workbenchName: row["workbench_name"])
    }

    private static func stored(
        _ db: Database, target: Int64
    ) throws -> (goal: String?, criteria: [String], revision: Int) {
        let goal = try Row.fetchOne(
            db, sql: "SELECT goal, revision FROM watchman_goals WHERE target_id = ?", arguments: [target])
        let criteria = try String.fetchAll(
            db, sql: "SELECT text FROM watchman_criteria WHERE target_id = ? ORDER BY pos", arguments: [target])
        return (goal?["goal"], criteria, goal?["revision"] ?? 0)
    }

    /// `shown`: the goal the session's Watchman view shows, which for one
    /// under an armed target may be a parent's; otherwise the session's own
    /// target's, where a hand-over writes. nil: no such agent session.
    package static func snapshot(_ db: Database, session: Int64, shown: Bool) throws -> WatchmanGoalSnapshot? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT ts.project_id, ts.target_id, COALESCE(t.text, ts.title) AS text, p.name AS workbench_name,
              EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id) AS own_row
            FROM terminal_sessions ts LEFT JOIN targets t ON t.id = ts.target_id
              LEFT JOIN projects p ON p.id = ts.project_id
            WHERE ts.id = ? AND ts.delete_requested_at IS NULL AND ts.kind <> 'shell'
            """, arguments: [session]) else { return nil }
        let target: Int64 = row["target_id"] ?? 0
        let goalTarget = shown ? try shownGoalTarget(db, from: target) : target
        let stored = try Self.stored(db, target: goalTarget)
        return WatchmanGoalSnapshot(
            scope: .session(session), workbenchID: row["project_id"], sessionTarget: target, goalTarget: goalTarget,
            text: row["text"], goal: stored.goal, criteria: stored.criteria, revision: stored.revision,
            ownRow: row["own_row"], workbenchName: row["workbench_name"])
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
