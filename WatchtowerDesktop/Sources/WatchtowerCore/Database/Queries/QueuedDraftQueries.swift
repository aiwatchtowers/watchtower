import Foundation
import GRDB

/// `chat_queued_drafts` (migration 00157, #604 S15): an embedded chat's queued
/// owner message, kept so an app quit before its turn starts brings it back
/// as an unsent draft (CHAT-01). The Desktop is the only reader and writer.
package enum QueuedDraftQueries {

    /// The surface's queued text; nil without one.
    package static func text(_ db: Database, key: String) throws -> String? {
        try String.fetchOne(db, sql: "SELECT text FROM chat_queued_drafts WHERE surface_key = ?", arguments: [key])
    }

    /// The surface keys that start with `prefix` and have a queued text.
    package static func keys(_ db: Database, prefix: String) throws -> [String] {
        try String.fetchAll(db, sql: "SELECT surface_key FROM chat_queued_drafts WHERE substr(surface_key, 1, length(?)) = ?",
                            arguments: [prefix, prefix])
    }
}
