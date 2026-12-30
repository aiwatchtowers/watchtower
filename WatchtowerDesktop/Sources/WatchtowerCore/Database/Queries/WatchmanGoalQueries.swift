import Foundation
import GRDB

/// What the hand-over sheet opens with, and what the session's Watchman view
/// shows. Read only: the goal is written by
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

    /// `shown`: the goal the session's Watchman view shows (the rule of
    /// `panel`: the one it just reached, else the one it is held by), which
    /// may be the goal of a target above its own; otherwise the
    /// session's own target's, where a hand-over writes. nil: no such agent
    /// session.
    package static func snapshot(_ db: Database, session: Int64, shown: Bool) throws -> WatchmanGoalSnapshot? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT ts.project_id, ts.target_id, COALESCE(t.text, ts.title) AS text, p.name AS workbench_name,
              EXISTS (SELECT 1 FROM watchman_arming a WHERE a.scope = 'session' AND a.ref_id = ts.id) AS own_row
            FROM terminal_sessions ts LEFT JOIN targets t ON t.id = ts.target_id
              LEFT JOIN projects p ON p.id = ts.project_id
            WHERE ts.id = ? AND ts.delete_requested_at IS NULL AND ts.kind <> 'shell'
            """, arguments: [session]) else { return nil }
        let target: Int64 = row["target_id"] ?? 0
        let goalTarget = shown ? try shownGoalTarget(db, session: session, from: target) : target
        let stored = try Self.stored(db, target: goalTarget)
        return WatchmanGoalSnapshot(
            scope: .session(session), workbenchID: row["project_id"], sessionTarget: target, goalTarget: goalTarget,
            text: row["text"], goal: stored.goal, criteria: stored.criteria, revision: stored.revision,
            ownRow: row["own_row"], workbenchName: row["workbench_name"])
    }

    /// The nearest target with a goal from `target` up when `session` is
    /// handed over by its own row or with its parent
    /// (`WatchmanArmingQueries.rowCovers`), an armed target covers it, or that
    /// goal is reached (reaching it deletes the arming, and its card stays
    /// shown), else `target`. Mirrors Go's
    /// `watchmangoal.ShownGoalTarget` step for step; a parent cycle ends the
    /// walk.
    private static func shownGoalTarget(_ db: Database, session: Int64, from target: Int64) throws -> Int64 {
        var visited: Set<Int64> = []
        var nearest: Int64?
        var covered = try WatchmanArmingQueries.rowCovers(db, session: session)
        var next: Int64? = target
        while let id = next, visited.insert(id).inserted {
            if nearest == nil, let reached = try Bool.fetchOne(
                db, sql: "SELECT reached_at IS NOT NULL FROM watchman_goals WHERE target_id = ?", arguments: [id]) {
                nearest = id
                covered = covered || reached
            }
            covered = try covered || Bool.fetchOne(
                db, sql: "SELECT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = ?)",
                arguments: [id]) == true
            next = try Int64.fetchOne(db, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [id])
        }
        return covered ? nearest ?? target : target
    }

    // MARK: - The session's Watchman view

    /// How many parent links the walk over the goals above follows: Go's `watchmanUpLimit`.
    static let goalsUpLimit = 64

    /// The goal of `session`'s Watchman view: the one it is held by, or the
    /// one it just reached (`shownGoalTarget`). nil: the session, its target or
    /// the goal is gone, and the view has nothing to show.
    package static func panel(_ db: Database, session: Int64) throws -> WatchmanGoalPanel? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT project_id, target_id FROM terminal_sessions
            WHERE id = ? AND delete_requested_at IS NULL AND kind <> 'shell' AND target_id IS NOT NULL
            """, arguments: [session]) else { return nil }
        let own: Int64 = row["target_id"]
        let target = try shownGoalTarget(db, session: session, from: own)
        guard let goal = try Row.fetchOne(db, sql: """
            SELECT goal, revision, reached_at, judge_failures, merge_cap
            FROM watchman_goals WHERE target_id = ?
            """, arguments: [target]) else { return nil }
        let workbench: Int64? = row["project_id"]
        return try WatchmanGoalPanel(
            session: session, workbenchID: workbench, targetID: target, goal: goal["goal"], revision: goal["revision"],
            criteria: criteria(db, target: target),
            reachedAt: (goal["reached_at"] as String?).flatMap(AutomationDates.parse),
            judgeFailures: goal["judge_failures"],
            sessions: sessions(db, under: target, workbench: workbench),
            autoMerge: String.fetchOne(db, sql: """
                SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'
                """, arguments: [workbench]),
            mergeCap: WatchmanMergeCap(rawValue: goal["merge_cap"]) ?? .off,
            treeMergeCap: treeMergeCap(db, over: target, session: session))
    }

    /// The narrowest merge rule the gate applies to `session` on `target`: of the goals at and above it, and of those
    /// over the sessions that cover it. Mirrors Go's `WatchmanMergeRuleOn`.
    private static func treeMergeCap(_ db: Database, over target: Int64, session: Int64) throws -> WatchmanMergeCap {
        let targets = try [target] + WatchmanArmingQueries.coveringTargets(db, session: session)
        let caps = try targets.map { try treeMergeCap(db, over: $0) }
        // The list goes from the widest to the narrowest.
        return WatchmanMergeCap.allCases.last(where: caps.contains) ?? .project
    }

    /// The narrowest merge rule of the goals at and above `target`. Mirrors Go's `capsOver`: a walk cut at
    /// `goalsUpLimit` counts as `off`, for a goal it did not reach may narrow the rule; a parent loop is no cut.
    private static func treeMergeCap(_ db: Database, over target: Int64) throws -> WatchmanMergeCap {
        let caps = try String.fetchAll(db, sql: """
            WITH RECURSIVE up(id, depth) AS (
              SELECT ?1, 0
              UNION
              SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
              WHERE t.parent_id IS NOT NULL AND up.depth < ?2
            )
            SELECT merge_cap FROM watchman_goals WHERE target_id IN (SELECT id FROM up)
            UNION ALL
            SELECT 'off' FROM up JOIN targets t ON t.id = up.id
            WHERE up.depth = ?2 AND t.parent_id IS NOT NULL AND t.parent_id NOT IN (SELECT id FROM up)
            """, arguments: [target, goalsUpLimit])
        // The list goes from the widest to the narrowest.
        let found = Set(caps.map { WatchmanMergeCap(rawValue: $0) ?? .off })
        return WatchmanMergeCap.allCases.last(where: found.contains) ?? .project
    }

    /// The live agent sessions whose goal is reached and that Watchman gave
    /// back: their pane stays on the Watchman chat (spec §5).
    package static func reachedSessions(_ db: Database) throws -> Set<Int64> {
        guard try Bool.fetchOne(
            db, sql: "SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE reached_at IS NOT NULL)") == true else { return [] }
        // One walk up from every session's target at once (#2811: no query per session); a session's goal is the
        // nearest one up, and it counts only when that one is reached.
        return try Set(Int64.fetchAll(db, sql: """
            WITH RECURSIVE up(session, id, depth) AS (
              SELECT id, target_id, 0 FROM terminal_sessions
              WHERE delete_requested_at IS NULL AND finished_at IS NULL AND kind <> 'shell' AND target_id IS NOT NULL
              UNION ALL
              SELECT up.session, t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
              WHERE t.parent_id IS NOT NULL AND up.depth < 64
            ), nearest AS (
              SELECT up.session, g.reached_at,
                     ROW_NUMBER() OVER (PARTITION BY up.session ORDER BY up.depth) AS nth
              FROM up JOIN watchman_goals g ON g.target_id = up.id
            )
            SELECT session FROM nearest WHERE nth = 1 AND reached_at IS NOT NULL
            """))
    }

    /// Of `sessions` under a reached goal, the ones Watchman had for that goal (the nearest one up, as in
    /// `reachedSessions`). The reach deletes the arming rows, so it is read from the rows that stay (none of them is
    /// pruned): the hand-over's own line to the session about that goal, an item Watchman handled in it, or a start of
    /// it by Watchman, each for a target of the goal's tree. An item without a target (a permission, an ask of no task)
    /// counts. A held first prompt is filed as a guard item without a key also for a session nobody handed over, so it
    /// is no sign. The tree test differs by arm: items are found by session, so one list of pairs serves them; starts
    /// are indexed by target only, and the tuple form would probe them under every goal shown.
    package static func hadWatchman(_ db: Database, among sessions: Set<Int64>) throws -> Set<Int64> {
        guard !sessions.isEmpty else { return [] }
        return try Set(Int64.fetchAll(db, sql: """
            WITH RECURSIVE up(session, id, depth) AS (
              SELECT id, target_id, 0 FROM terminal_sessions
              WHERE id IN (\(databaseQuestionMarks(count: sessions.count))) AND delete_requested_at IS NULL
                AND target_id IS NOT NULL
              UNION ALL
              SELECT up.session, t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
              WHERE t.parent_id IS NOT NULL AND up.depth < 64
            ), nearest AS (
              SELECT up.session, g.target_id AS goal, g.reached_at,
                     ROW_NUMBER() OVER (PARTITION BY up.session ORDER BY up.depth) AS nth
              FROM up JOIN watchman_goals g ON g.target_id = up.id
            ), shown(session, goal) AS (
              SELECT session, goal FROM nearest WHERE nth = 1 AND reached_at IS NOT NULL
            ), tree(goal, id) AS (
              SELECT goal, goal FROM shown
              UNION
              SELECT tree.goal, t.id FROM targets t JOIN tree ON t.parent_id = tree.id
            )
            SELECT h.session FROM shown h
            WHERE EXISTS (SELECT 1 FROM session_messages m
                          WHERE m.to_session_id = h.session AND m.goal_armed = 1 AND m.goal_target_id = h.goal)
              OR EXISTS (SELECT 1 FROM watchman_items i
                         WHERE i.session_id = h.session AND NOT (i.kind = 'guard' AND i.guard_key = '')
                           AND (i.target_id IS NULL OR (h.goal, i.target_id) IN (SELECT goal, id FROM tree)))
              OR EXISTS (SELECT 1 FROM watchman_starts st
                         WHERE st.session_id = h.session AND st.ok = 1
                           AND st.target_id IN (SELECT id FROM tree WHERE goal = h.goal))
            """, arguments: StatementArguments(sessions)))
    }

    private static func criteria(_ db: Database, target: Int64) throws -> [WatchmanGoalPanel.Criterion] {
        let events = try Row.fetchAll(db, sql: """
            SELECT e.id, e.criterion_id, e.at, e.verdict, e.why, e.by FROM watchman_criterion_events e
            JOIN watchman_criteria c ON c.id = e.criterion_id
            WHERE e.target_id = ? ORDER BY e.at DESC, e.id DESC
            """, arguments: [target])
        let history = Dictionary(grouping: events) { row -> Int64 in row["criterion_id"] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, text, verdict, why, evidence, judged_at FROM watchman_criteria WHERE target_id = ? ORDER BY pos, id
            """, arguments: [target])
        return rows.map { row in
            WatchmanGoalPanel.Criterion(
                id: row["id"], text: row["text"], verdict: .init(rawValue: row["verdict"]) ?? .open, why: row["why"],
                evidence: try? JSONDecoder().decode([WatchmanGoalPanel.Evidence].self, from: Data((row["evidence"] as String).utf8)),
                judgedAt: (row["judged_at"] as String?).flatMap(AutomationDates.parse),
                history: (history[row["id"]] ?? []).map { event in
                    WatchmanGoalPanel.Event(
                        id: event["id"], at: AutomationDates.parse(event["at"]),
                        verdict: .init(rawValue: event["verdict"]) ?? .open, why: event["why"],
                        byOwner: event["by"] == "owner_edit")
                })
        }
    }

    private static func sessions(
        _ db: Database, under target: Int64, workbench: Int64?
    ) throws -> [WatchmanGoalPanel.Session] {
        let rows = try Row.fetchAll(db, sql: """
            WITH RECURSIVE sub(id) AS (SELECT ? UNION SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id)
            SELECT id, title, target_id FROM terminal_sessions
            WHERE target_id IN (SELECT id FROM sub) AND project_id IS ? AND delete_requested_at IS NULL
              AND finished_at IS NULL AND kind <> 'shell' ORDER BY id
            """, arguments: [target, workbench])
        return rows.map { .init(id: $0["id"], title: $0["title"], targetID: $0["target_id"]) }
    }

    /// The newest chat of `target`'s goal: Go's `watchmangoal.ConversationFor` picks the same one.
    package static func conversation(_ db: Database, target: Int64) throws -> Int64? {
        try Int64.fetchOne(db, sql: """
            SELECT id FROM chat_conversations WHERE context_type = 'watchman_goal' AND context_id = ?
            ORDER BY updated_at DESC, id DESC LIMIT 1
            """, arguments: [String(target)])
    }

    /// Which messages of `conversation` are Watchman's own notes, by message id.
    package static func chatMarks(_ db: Database, conversation: Int64) throws -> [Int64: WatchmanChatMark] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, client_key FROM chat_messages WHERE conversation_id = ? AND client_key LIKE 'watchman:%'
            """, arguments: [conversation])
        return Dictionary(uniqueKeysWithValues: rows.compactMap { row in
            WatchmanChatMark(clientKey: row["client_key"]).map { (row["id"], $0) }
        })
    }
}
