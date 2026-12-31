import Foundation

/// A workbench's tuning session remembered in `UserDefaults`, by its id and when it was created, as `SavedChat` keeps a
/// chat: the id alone names another session once Start fresh put a new database at the same path.
package struct SavedTuningSession: Equatable, Sendable {
    package let id: Int64
    package let createdAt: String

    package init(id: Int64, createdAt: String) {
        self.id = id
        self.createdAt = createdAt
    }

    package init(_ session: TerminalSession) {
        self.init(id: session.id, createdAt: session.createdAt)
    }

    /// Nil for anything else, also for the bare id earlier versions saved: nobody knows which session that names.
    package init?(defaultsValue: Any?) {
        guard let value = defaultsValue as? [String: Any], let id = value["id"] as? Int,
              let createdAt = value["createdAt"] as? String else { return nil }
        self.init(id: Int64(id), createdAt: createdAt)
    }

    package var defaultsValue: [String: Any] { ["id": Int(id), "createdAt": createdAt] }
}
