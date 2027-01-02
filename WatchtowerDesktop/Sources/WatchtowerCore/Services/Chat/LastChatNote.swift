import Foundation

/// The chat last on screen, noted in `UserDefaults` for the next launch (`ChatLandingPolicy`'s inputs): its id, when it was
/// created, when it was last seen, and in which workspace database. A note of another workspace reads as none.
package struct LastChatNote {
    private static let idKey = "chat.lastConversationID"
    private static let createdKey = "chat.lastCreatedAt"
    private static let viewedKey = "chat.lastViewedAt"
    private static let workspaceKey = "chat.lastWorkspace"

    private let defaults: UserDefaults
    private let workspace: String

    package init(defaults: UserDefaults = .standard, workspace: String) {
        self.defaults = defaults
        self.workspace = workspace
    }

    private var isOfWorkspace: Bool { defaults.string(forKey: Self.workspaceKey) == workspace }

    /// Nil on the landing.
    package var id: Int64? { value(Self.idKey).map { Int64($0) } }
    /// Nil until it was read, and in an earlier version's note.
    package var createdAt: Double? { value(Self.createdKey) }
    package var viewedAt: Date? { value(Self.viewedKey).map(Date.init(timeIntervalSince1970:)) }

    private func value(_ key: String) -> Double? {
        let value = isOfWorkspace ? defaults.double(forKey: key) : 0
        return value == 0 ? nil : value
    }

    /// Chat `id` (nil: the landing) is on screen now.
    package func seen(_ id: Int64?, now: Date = Date()) {
        if id != self.id { defaults.removeObject(forKey: Self.createdKey) }
        defaults.set(Int(id ?? 0), forKey: Self.idKey)
        defaults.set(now.timeIntervalSince1970, forKey: Self.viewedKey)
        defaults.set(workspace, forKey: Self.workspaceKey)
    }

    /// `chat` is on screen now, and when it was created is known.
    package func seen(_ chat: SavedChat, now: Date = Date()) {
        seen(chat.id, now: now)
        defaults.set(chat.createdAt, forKey: Self.createdKey)
    }
}
