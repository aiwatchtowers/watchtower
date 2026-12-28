import Foundation
import GRDB

/// One row of Go's push queue as the Desktop reads it: enough to tell whether
/// a run is due and whether the queue changed. Its texts are Go's business.
package struct AutomationPushRow: FetchableRecord, Equatable, Sendable {
    package let path: String
    package let op: String
    package let state: AutomationPushState
    package let generation: Int64
    package let synced: Bool
    package let detail: String
    package let nextAttemptAt: String?
    package let queuedAt: String

    package init(row: Row) throws {
        path = row["path"]
        op = row["op"]
        state = AutomationPushState(rawValue: row["state"])
        generation = row["generation"]
        synced = row["synced"]
        detail = row["detail"]
        nextAttemptAt = row["next_attempt_at"]
        queuedAt = row["queued_at"]
    }

    /// The row has work a run without `--retry-now` would take: not sent yet,
    /// or sent with its folder not brought into step, and its wait is over.
    package func isDue(at now: Date) -> Bool {
        if let next = AutomationDates.parse(nextAttemptAt), next > now { return false }
        return switch state {
        case .pending, .waitingNetwork: true
        case .pushed, .idle: !synced
        default: false
        }
    }
}

/// Reads of `automation_pushes`; every write to it is Go's.
package enum AutomationPushQueries {
    /// The queue and the text hashes of the workbench recipes, in one read:
    /// what a change of makes the recipes' git status worth reading again.
    package struct Snapshot: Equatable, Sendable {
        package var rows: [AutomationPushRow] = []
        package var contentHashes: [String: String] = [:]

        /// Nothing a recipe's git status is worded from differs: a new time to
        /// wait for alone is no news.
        package func shows(sameAs other: Self) -> Bool {
            contentHashes == other.contentHashes
                && rows.count == other.rows.count
                && zip(rows.sorted { $0.path < $1.path }, other.rows.sorted { $0.path < $1.path }).allSatisfy {
                    $0.path == $1.path && $0.op == $1.op && $0.state == $1.state && $0.generation == $1.generation
                        && $0.synced == $1.synced && $0.detail == $1.detail
                }
        }
    }

    /// A database the installed Go has not migrated yet has no queue: empty.
    package static func fetchSnapshot(_ db: Database) throws -> Snapshot {
        let rows = try !db.tableExists("automation_pushes") ? [] : AutomationPushRow.fetchAll(db, sql: """
            SELECT path, op, state, generation, synced, detail, next_attempt_at, queued_at
            FROM automation_pushes ORDER BY queued_at, path
            """)
        let recipes = try Row.fetchAll(db, sql: """
            SELECT path, content_hash FROM automations WHERE scope = 'workbench' AND removed_at IS NULL
            """)
        let hashes = recipes.map { ($0["path"] as String, $0["content_hash"] as String) }
        return Snapshot(rows: rows, contentHashes: Dictionary(hashes) { _, last in last })
    }
}
