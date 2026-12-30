import Foundation
import GRDB

/// A chat remembered outside the database (`UserDefaults`), by its id and when it was created. The id alone names another
/// chat once a new database lies at the same path: Start fresh numbers its chats from 1 again.
package struct SavedChat: Hashable, Sendable {
    package let id: Int64
    package let createdAt: Double

    package init(id: Int64, createdAt: Double) {
        self.id = id
        self.createdAt = createdAt
    }

    /// Nil for anything else, also for the bare id earlier versions saved: nobody knows which chat that names.
    package init?(defaultsValue: Any?) {
        guard let value = defaultsValue as? [String: Any], let id = value["id"] as? Int,
              let createdAt = value["createdAt"] as? Double else { return nil }
        self.init(id: Int64(id), createdAt: createdAt)
    }

    package var defaultsValue: [String: Any] { ["id": Int(id), "createdAt": createdAt] }

    /// Chat `id` as the database has it now; nil when it has none.
    package static func read(_ db: Database, id: Int64) throws -> Self? {
        try ChatConversationQueries.fetchByID(db, id: id).map { Self(id: id, createdAt: $0.createdAt) }
    }

    /// The database still has this very chat under its id.
    package func isCurrent(_ db: Database) throws -> Bool { try Self.read(db, id: id) == self }
}
