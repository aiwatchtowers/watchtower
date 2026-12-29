import Foundation
import GRDB

/// Which sessions Watchman has, with the progress of their goals (spec
/// 2026-12-09-watchman-mode §4). Read only: `watchman_arming` is written by
/// Go alone — the CLI (this app's buttons), the daemon (the phone's commands,
/// the prune of finished sessions) — and the first transaction to delete a
/// row wins. The session rules are those of Go's
/// `internal/db/watchman_arming.go`: an agent session with its own row, or a
/// live one under an armed target at any depth (the oldest arming gives the
/// time; every one is named, as each authorizes by itself). A finished
/// session's own row stays while Watchman has its handover or its merge
/// (`PruneWatchmanArming`): it can be taken back, but has no Watchman view,
/// so it comes without a goal. An armed target above it still authorizes that
/// work (Go's `WatchmanItemArmed`), so it is named too; a finished session
/// without its own row is not listed.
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
    private static var takenKinds: String { "ts.kind <> 'shell' AND ts.kind NOT IN \(AgentKind.sqlUnguardedKinds)" }

    /// Every session Watchman has, by id.
    package static func armedSessions(_ db: Database) throws -> [Int64: WatchmanArmedState] {
        let direct = try Row.fetchAll(db, sql: """
            SELECT ts.id, ts.target_id, ts.finished_at IS NOT NULL AS finished, a.armed_at FROM watchman_arming a
            JOIN terminal_sessions ts ON ts.id = a.ref_id
            WHERE a.scope = 'session' AND ts.delete_requested_at IS NULL AND \(takenKinds)
            """)
        let covered = try Row.fetchAll(db, sql: """
            \(armedSubtrees)
            SELECT ts.id, ts.target_id, ts.finished_at IS NOT NULL AS finished, sub.root, a.armed_at FROM terminal_sessions ts
            JOIN sub ON ts.target_id = sub.id
            JOIN watchman_arming a ON a.scope = 'target' AND a.ref_id = sub.root
            WHERE ts.delete_requested_at IS NULL AND \(takenKinds)
              AND (ts.finished_at IS NULL OR EXISTS (
              SELECT 1 FROM watchman_arming own WHERE own.scope = 'session' AND own.ref_id = ts.id))
            ORDER BY ts.id, a.armed_at, sub.root
            """)
        guard !direct.isEmpty || !covered.isEmpty else { return [:] }

        let goals = try self.goals(db)
        var states: [Int64: WatchmanArmedState] = [:]
        for row in direct {
            let target: Int64? = row["target_id"]
            let finished: Bool = row["finished"]
            let goal = try finished ? nil : nearestGoal(db, from: target, goals: goals)
            states[row["id"]] = WatchmanArmedState(
                arming: .direct(since: AutomationDates.parse(row["armed_at"])), ownRow: true,
                goal: goal, isFinished: finished
            )
        }
        // One row per covering target, the session's oldest first.
        let roots = Dictionary(grouping: covered) { row -> Int64 in row["id"] }
        for (id, rows) in roots {
            guard let row = rows.first else { continue }
            let finished: Bool = row["finished"]
            let goal = try finished ? nil : nearestGoal(db, from: row["target_id"], goals: goals)
            states[id] = WatchmanArmedState(
                arming: .viaTarget(since: AutomationDates.parse(row["armed_at"])), ownRow: states[id] != nil,
                targets: rows.map { row -> Int64 in row["root"] }, goal: goal, isFinished: finished
            )
        }
        return states
    }

    /// The session whose Watchman view lists `target`: of those Watchman has with a goal, the one on the target or on
    /// the nearest one above it, the newest first. nil: Watchman has none over it.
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
        return nearestFirst.first { held[$0] != nil }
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

    private static func goals(_ db: Database) throws -> [Int64: WatchmanArmedState.Progress] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT g.target_id, COUNT(c.id) AS total, COALESCE(SUM(c.verdict = 'met'), 0) AS met
            FROM watchman_goals g LEFT JOIN watchman_criteria c ON c.target_id = g.target_id
            GROUP BY g.target_id
            """)
        return Dictionary(uniqueKeysWithValues: rows.map { ($0["target_id"], .init(met: $0["met"], total: $0["total"])) })
    }

    /// The goal of `target`, else of its nearest ancestor with one.
    private static func nearestGoal(
        _ db: Database, from target: Int64?, goals: [Int64: WatchmanArmedState.Progress]
    ) throws -> WatchmanArmedState.Progress? {
        guard !goals.isEmpty else { return nil }
        var visited: Set<Int64> = []
        var next = target
        while let id = next, visited.insert(id).inserted {
            if let goal = goals[id] { return goal }
            next = try Int64.fetchOne(db, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [id])
        }
        return nil
    }
}
