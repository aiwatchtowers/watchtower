import Foundation
import GRDB

extension TestDatabase {
    /// An arming row as Go writes one; `scope` is "session" or "target".
    package static func armWatchman(
        _ db: Database, _ scope: String, _ id: Int64, at: String = "2026-12-09T02:00:00Z"
    ) throws {
        try db.execute(sql: "INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES (?, ?, ?, 'cli')",
                       arguments: [scope, id, at])
    }

    /// The line the hand-over leaves for `session` about `goal` (Go's `watchmangoal.Deps.tellSession`).
    package static func insertHandOverLine(_ db: Database, session: Int64, goal: Int64, armed: Bool = true) throws {
        try db.execute(sql: """
            INSERT INTO session_messages (workbench_id, to_session_id, kind, text, goal_target_id, goal_armed)
            SELECT project_id, id, 'message', 'Handed over', ?, ? FROM terminal_sessions WHERE id = ?
            """, arguments: [goal, armed, session])
    }

    /// The goal of `target`, with one criterion per verdict.
    package static func insertWatchmanGoal(_ db: Database, target: Int64, verdicts: [String] = []) throws {
        try db.execute(sql: """
            INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by)
            VALUES (?, 'Ship it', '2026-12-09T02:00:00Z', 'owner_ui')
            """, arguments: [target])
        for (pos, verdict) in verdicts.enumerated() {
            try db.execute(sql: "INSERT INTO watchman_criteria (target_id, pos, text, verdict) VALUES (?, ?, ?, ?)",
                           arguments: [target, pos, "Criterion \(pos)", verdict])
        }
    }

    /// Stores `cap` as the merge rule of `target`'s goal, as Go's `watchman goal merge-cap` does.
    package static func setMergeCap(_ db: Database, target: Int64, _ cap: String) throws {
        try db.execute(sql: "UPDATE watchman_goals SET merge_cap = ? WHERE target_id = ?", arguments: [cap, target])
    }

    /// Puts `session` on `target`.
    package static func setSessionTarget(_ db: Database, session: Int64, target: Int64?) throws {
        try db.execute(sql: "UPDATE terminal_sessions SET target_id = ? WHERE id = ?", arguments: [target, session])
    }
}
