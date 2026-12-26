import Foundation
import GRDB

/// Reads of `ai_local_sent` and `ai_local_outage` (migration 00262), which
/// only Go writes: calls of ticked data sent to a provider because the local
/// model was missing. An outage is named by its `since`, as stored.
package enum LocalSentQueries {
    package struct Entry: Sendable {
        package let outage: String
        /// `server_down` or `model_missing`.
        package let reason: String
    }

    package struct Outage: Sendable {
        package let since: String
        /// The last look that found the model missing; nil when unreadable.
        package let seen: Date?
    }

    /// False on a database older than the two tables.
    package static func tablesExist(_ db: Database) throws -> Bool {
        try db.tableExists("ai_local_sent") && db.tableExists("ai_local_outage")
    }

    /// The entry written last.
    package static func newest(_ db: Database) throws -> Entry? {
        try Row.fetchOne(db, sql: "SELECT outage, reason FROM ai_local_sent ORDER BY id DESC LIMIT 1")
            .map { Entry(outage: $0["outage"], reason: $0["reason"]) }
    }

    /// The outage recorded now.
    package static func openOutage(_ db: Database) throws -> Outage? {
        try Row.fetchOne(db, sql: "SELECT since, seen FROM ai_local_outage")
            .map { Outage(since: $0["since"], seen: ISO8601DateFormatter().date(from: $0["seen"])) }
    }
}
