import Foundation
import GRDB

/// Which sessions Watchman has, with the progress of their goals (spec
/// 2026-12-09-watchman-mode §4). Read only: `watchman_arming` is written by
/// Go alone — the CLI (this app's buttons), the daemon (the phone's commands,
/// the prune of finished sessions) — and the first transaction to delete a
/// row wins. The session rules are those of Go's
/// `internal/db/watchman_arming.go`: an agent session with its own row, or a
/// live one under an armed target at any depth (the oldest arming gives the
/// time; every one is named, as each authorizes by itself), or a live
/// sub-session, at any depth on one workbench, of a session so held (Go's
/// `coveredCTE`; the nearest one is named as `through`). A finished
/// session's own row stays while Watchman has its handover or its merge
/// (`PruneWatchmanArming`): it can be taken back, but has no Watchman view,
/// so it comes without a goal. An armed target above it still authorizes that
/// work (Go's `WatchmanItemArmed`), so it is named too; a finished session
/// without its own row is not listed. Of the sessions that show one goal, one
/// shows its Watchman view (`WatchmanUmbrellaQueries.swift`).
package enum WatchmanArmingQueries {
    /// Every armed target (`root`) with each target under it, itself included.
    private static let armedSubtrees = """
        WITH RECURSIVE sub(root, id) AS (
          SELECT ref_id, ref_id FROM watchman_arming WHERE scope = 'target'
          UNION
          SELECT sub.root, t.id FROM targets t JOIN sub ON t.parent_id = sub.id
        )
        """

    /// The kinds Watchman takes: no shell, and no agent whose tool calls
    /// nothing checks (Go's `agentkind.SQLGuarded`), under an armed target
    /// either.
    private static var takenKinds: String { taken("ts") }

    private static func taken(_ session: String) -> String {
        "\(session).kind <> 'shell' AND \(session).kind NOT IN \(AgentKind.sqlUnguardedKinds)"
    }

    /// Go's `coveredCTE`, after a CTE `sub` with the column `id`: the sessions,
    /// finished ones included, held in their own right (`own`), and with them
    /// their sub-sessions on the same workbench at any depth (`covered`);
    /// `via` is the nearest session of `own` at or above. UNION ends a loop of
    /// parents.
    static var coveredCTE: String {
        """
        own(id, project_id) AS (
          SELECT o.id, o.project_id FROM terminal_sessions o
          WHERE o.delete_requested_at IS NULL AND \(taken("o"))
            AND (o.id IN (SELECT ref_id FROM watchman_arming WHERE scope = 'session') OR o.target_id IN (SELECT id FROM sub))
        ), covered(id, project_id, via) AS (
          SELECT id, project_id, id FROM own
          UNION
          SELECT c.id, c.project_id, covered.via FROM covered
          JOIN terminal_sessions c ON c.parent_session_id = covered.id AND c.project_id = covered.project_id
          WHERE c.id NOT IN (SELECT id FROM own) AND c.delete_requested_at IS NULL AND \(taken("c"))
        )
        """
    }

    /// Whether `session`, live or finished, has an arming row of its own or is
    /// covered through its parents (Go's `WatchmanSessionRowCovers`): the part
    /// of the cover its own target does not show.
    static func rowCovers(_ db: Database, session: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: """
            SELECT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'session' AND ref_id = ?1)
              OR ?1 IN (\(armedSubtrees), \(coveredCTE) SELECT id FROM covered WHERE via <> id)
            """, arguments: [session]) == true
    }

    /// The goals of `session` and of the sessions above it on the same workbench, up to the one held in its own right.
    /// Mirrors Go's `coveringTargets` (internal/db/watchman_merge_cap.go) — change them together.
    static func coveringTargets(_ db: Database, session: Int64) throws -> [Int64] {
        try Int64.fetchAll(db, sql: """
            \(armedSubtrees), \(coveredCTE), above(id, parent, project_id, target, depth) AS (
              SELECT id, parent_session_id, project_id, target_id, 0 FROM terminal_sessions
              WHERE id = ? AND delete_requested_at IS NULL
              UNION
              SELECT p.id, p.parent_session_id, p.project_id, p.target_id, above.depth + 1
              FROM above JOIN terminal_sessions p ON p.id = above.parent AND p.project_id = above.project_id
              WHERE above.depth < 64 AND p.delete_requested_at IS NULL AND above.id NOT IN (SELECT id FROM own)
            )
            SELECT DISTINCT target FROM above WHERE target IS NOT NULL
            """, arguments: [session])
    }

    /// Every live session with the session above it that covers it, one row
    /// per armed target of that one (none when it has a row of its own),
    /// the oldest arming first.
    private static func throughParents(_ db: Database) throws -> [Int64: [Row]] {
        let rows = try Row.fetchAll(db, sql: """
            \(armedSubtrees), \(coveredCTE)
            SELECT ts.id, ts.target_id, ts.project_id, p.via, sub.root, COALESCE(mine.armed_at, a.armed_at) AS armed_at
            FROM terminal_sessions ts
            JOIN covered p ON p.id = ts.parent_session_id AND p.project_id = ts.project_id AND p.via <> ts.id
            JOIN terminal_sessions v ON v.id = p.via AND v.delete_requested_at IS NULL
            LEFT JOIN watchman_arming mine ON mine.scope = 'session' AND mine.ref_id = v.id
            LEFT JOIN sub ON mine.ref_id IS NULL AND sub.id = v.target_id
            LEFT JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
            WHERE ts.finished_at IS NULL AND ts.delete_requested_at IS NULL AND \(takenKinds)
            ORDER BY ts.id, a.armed_at, sub.root
            """)
        return Dictionary(grouping: rows) { row -> Int64 in row["id"] }
    }

    /// Every session Watchman has, by id.
    package static func armedSessions(_ db: Database) throws -> [Int64: WatchmanArmedState] {
        let direct = try Row.fetchAll(db, sql: """
            SELECT ts.id, ts.target_id, ts.project_id, ts.finished_at IS NOT NULL AS finished, a.armed_at FROM watchman_arming a
            JOIN terminal_sessions ts ON ts.id = a.ref_id
            WHERE a.scope = 'session' AND ts.delete_requested_at IS NULL AND \(takenKinds)
            """)
        let covered = try Row.fetchAll(db, sql: """
            \(armedSubtrees)
            SELECT ts.id, ts.target_id, ts.project_id, ts.finished_at IS NOT NULL AS finished, sub.root, a.armed_at FROM terminal_sessions ts
            JOIN sub ON ts.target_id = sub.id
            JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
            WHERE ts.delete_requested_at IS NULL AND \(takenKinds)
              AND (ts.finished_at IS NULL OR EXISTS (
              SELECT 1 FROM watchman_arming own WHERE own.scope = 'session' AND own.ref_id = ts.id))
            ORDER BY ts.id, a.armed_at, sub.root
            """)
        // Alone when the parent finished: under an armed target it is in neither list above.
        let parents = try throughParents(db)
        guard !direct.isEmpty || !covered.isEmpty || !parents.isEmpty else { return [:] }

        var goals = try Goals(db)
        var states: [Int64: WatchmanArmedState] = [:]
        for (id, rows) in parents {
            guard let row = rows.first else { continue }
            let goal = try nearestGoal(db, from: row["target_id"], goals: &goals)
            states[id] = WatchmanArmedState(
                arming: .viaSession(since: AutomationDates.parse(row["armed_at"])), through: through(rows),
                goal: goal?.progress, goalTarget: goal?.target, workbench: goal == nil ? nil : row["project_id"]
            )
        }
        for row in direct {
            let id: Int64 = row["id"]
            let target: Int64? = row["target_id"]
            let finished: Bool = row["finished"]
            let goal = try finished ? nil : nearestGoal(db, from: target, goals: &goals)
            states[id] = WatchmanArmedState(
                arming: .direct(since: AutomationDates.parse(row["armed_at"])), ownRow: true,
                through: through(parents[id] ?? []), goal: goal?.progress, isFinished: finished, goalTarget: goal?.target,
                workbench: goal == nil ? nil : row["project_id"]
            )
        }
        // One row per covering target, the session's oldest first.
        let roots = Dictionary(grouping: covered) { row -> Int64 in row["id"] }
        for (id, rows) in roots {
            guard let row = rows.first else { continue }
            let finished: Bool = row["finished"]
            let goal = try finished ? nil : nearestGoal(db, from: row["target_id"], goals: &goals)
            states[id] = WatchmanArmedState(
                arming: .viaTarget(since: AutomationDates.parse(row["armed_at"])), ownRow: states[id]?.ownRow == true,
                targets: rows.map { row -> Int64 in row["root"] }, goal: goal?.progress, isFinished: finished,
                goalTarget: goal?.target, workbench: goal == nil ? nil : row["project_id"]
            )
        }
        return try withUmbrellas(db, states)
    }

    /// The covering session of one session's `throughParents` rows.
    private static func through(_ rows: [Row]) -> WatchmanArmedState.Through? {
        guard let first = rows.first else { return nil }
        return .init(session: first["via"], targets: rows.compactMap { row -> Int64? in row["root"] })
    }

    /// The session whose Watchman view lists `target`: of those Watchman has with a goal, the one on the target or on
    /// the nearest one above it, the newest first, or the umbrella that shows the view for it. nil: Watchman has none
    /// over it.
    package static func session(_ db: Database, showing target: Int64) throws -> Int64? {
        let held = try armedSessions(db).filter { $0.value.goal != nil }
        guard !held.isEmpty else { return nil }
        let nearestFirst = try Int64.fetchAll(db, sql: """
            WITH RECURSIVE up(id, depth) AS (
              SELECT ?, 0
              UNION ALL
              SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
              WHERE t.parent_id IS NOT NULL AND up.depth < 64
            )
            SELECT ts.id FROM up JOIN terminal_sessions ts ON ts.target_id = up.id AND ts.delete_requested_at IS NULL
            ORDER BY up.depth, ts.id DESC
            """, arguments: [target])
        return nearestFirst.first { held[$0] != nil }.map { held[$0]?.umbrella ?? $0 }
    }

    /// The armed targets over each finished session of `sessions`, the
    /// oldest arming first, whether or not the session has its own row; one
    /// with none, or not finished, is left out.
    package static func armedTargets(_ db: Database, overFinished sessions: Set<Int64>) throws -> [Int64: [Int64]] {
        guard !sessions.isEmpty else { return [:] }
        let rows = try Row.fetchAll(db, sql: """
            \(armedSubtrees)
            SELECT ts.id, sub.root FROM terminal_sessions ts
            JOIN sub ON ts.target_id = sub.id
            JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
            WHERE ts.delete_requested_at IS NULL AND \(takenKinds)
              AND ts.finished_at IS NOT NULL AND ts.id IN (\(databaseQuestionMarks(count: sessions.count)))
            ORDER BY ts.id, a.armed_at, sub.root
            """, arguments: StatementArguments(sessions))
        return Dictionary(grouping: rows) { row -> Int64 in row["id"] }.mapValues { rows in
            rows.map { row -> Int64 in row["root"] }
        }
    }

    /// The goals by their target. The tasks of one are counted when a session first shows it: this is read every second.
    private struct Goals {
        private var progress: [Int64: WatchmanArmedState.Progress]
        private var counted: Set<Int64> = []

        var isEmpty: Bool { progress.isEmpty }

        init(_ db: Database) throws {
            let rows = try Row.fetchAll(db, sql: """
                SELECT g.target_id, g.reached_at IS NOT NULL AS reached,
                       COUNT(c.id) AS total, COALESCE(SUM(c.verdict = 'met'), 0) AS met
                FROM watchman_goals g LEFT JOIN watchman_criteria c ON c.target_id = g.target_id
                GROUP BY g.target_id
                """)
            progress = Dictionary(uniqueKeysWithValues: rows.map {
                ($0["target_id"], .init(met: $0["met"], total: $0["total"], isReached: $0["reached"]))
            })
        }

        mutating func goal(_ db: Database, on target: Int64) throws -> WatchmanArmedState.Progress? {
            guard let goal = progress[target] else { return nil }
            guard counted.insert(target).inserted else { return goal }
            let (merged, tasks) = try WatchmanArmingQueries.tasks(db, under: target)
            let whole = WatchmanArmedState.Progress(
                met: goal.met, total: goal.total, merged: merged, tasks: tasks, isReached: goal.isReached)
            progress[target] = whole
            return whole
        }
    }

    /// Go's `watchmangoal` count: the goal's tasks are the leaves under it on its workbench. A dismissed target and all
    /// under it count for nothing, so a target whose children are all dismissed is a leaf; a merged task is a done one.
    private static func tasks(_ db: Database, under goal: Int64) throws -> (merged: Int, tasks: Int) {
        let row = try Row.fetchOne(db, sql: """
            WITH RECURSIVE sub(id, project_id) AS (
              SELECT id, project_id FROM targets WHERE id = :goal
              UNION
              SELECT t.id, sub.project_id FROM targets t JOIN sub ON t.parent_id = sub.id
              WHERE +t.project_id = sub.project_id AND t.status <> 'dismissed'
            )
            SELECT COUNT(*) AS tasks, COALESCE(SUM(t.status = 'done'), 0) AS merged
            FROM sub JOIN targets t ON t.id = sub.id
            WHERE t.id <> :goal AND NOT EXISTS (
              SELECT 1 FROM targets c
              WHERE c.parent_id = t.id AND +c.project_id = sub.project_id AND c.status <> 'dismissed')
            """, arguments: ["goal": goal])
        return (row?["merged"] ?? 0, row?["tasks"] ?? 0)
    }

    /// The goal of `target`, else of its nearest ancestor with one, and the target that has it.
    private static func nearestGoal(
        _ db: Database, from target: Int64?, goals: inout Goals
    ) throws -> (target: Int64, progress: WatchmanArmedState.Progress)? {
        guard !goals.isEmpty else { return nil }
        var visited: Set<Int64> = []
        var next = target
        while let id = next, visited.insert(id).inserted {
            if let goal = try goals.goal(db, on: id) { return (id, goal) }
            next = try Int64.fetchOne(db, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [id])
        }
        return nil
    }
}
