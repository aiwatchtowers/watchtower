import Foundation

/// The open workbench in the app's preferences, where the Stream Deck plugin
/// reads it with `defaults read`. Only the running app has one.
package struct StreamDeckWorkbenchPublisher {
    /// `<id>:<Unix ms>` of the last opening.
    package static let workbenchKey = "streamDeck.workbenchID"
    /// The path of the database the id belongs to.
    package static let databaseKey = "streamDeck.workbenchDatabase"
    /// The app's answer to a press of an automation key.
    package static let automationReplyKey = "streamDeck.automationReply"

    private let defaults: UserDefaults
    private let now: () -> Date

    package init(defaults: UserDefaults, now: @escaping () -> Date = Date.init) {
        self.defaults = defaults
        self.now = now
    }

    /// The time marks each opening: the same workbench after a restart of the
    /// app is a new value to the plugin.
    package func opened(workbench id: Int64) {
        let milliseconds = Int64(now().timeIntervalSince1970 * 1000)
        defaults.set("\(id):\(milliseconds)", forKey: Self.workbenchKey)
    }

    /// Ids belong to one database: another one forgets the workbench, first,
    /// so its id is never read beside the new path.
    package func databaseOpened(path: String) {
        guard defaults.string(forKey: Self.databaseKey) != path else { return }
        defaults.removeObject(forKey: Self.workbenchKey)
        defaults.set(path, forKey: Self.databaseKey)
    }
}
