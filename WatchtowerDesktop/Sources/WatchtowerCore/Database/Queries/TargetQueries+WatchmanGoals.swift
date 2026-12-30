import Foundation
import GRDB

extension TargetQueries {

    /// Makes Watchman's judge due, 2 minutes from now, for the goal of each
    /// parent and of every target above it: a task was moved from one to
    /// another (watchman manager spec 5.5). A nil parent (the top level) has
    /// none, a due time that is earlier stays, a reached goal is left alone.
    /// Runs in the write that moves the task.
    ///
    /// Dual path of Go `markGoalsDueOn` (internal/db/watchman_judge.go: its
    /// `watchmanUpCTE`, `WatchmanJudgeDelay` and the RFC 3339 UTC text) —
    /// change them together.
    static func markWatchmanGoalsDue(_ db: Database, overParents parents: [Int64?]) throws {
        guard try db.tableExists("watchman_goals") else { return }
        for parent in parents.compactMap({ $0 }) {
            try db.execute(
                sql: """
                    WITH RECURSIVE up(id, depth) AS (
                        SELECT ?1, 0
                        UNION
                        SELECT t.parent_id, up.depth + 1 FROM targets t JOIN up ON t.id = up.id
                        WHERE t.parent_id IS NOT NULL AND up.depth < 64
                    ), due(at) AS (SELECT strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '+2 minutes'))
                    UPDATE watchman_goals SET judge_due_at = (SELECT at FROM due)
                    WHERE target_id IN (SELECT id FROM up) AND reached_at IS NULL
                      AND (judge_due_at IS NULL OR judge_due_at > (SELECT at FROM due))
                    """,
                arguments: [parent]
            )
        }
    }
}
