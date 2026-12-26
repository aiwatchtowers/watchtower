import WatchtowerChatText

/// The chips of each composer surface, in memory for the app's run (#2833 D8): a field rebuilt by a pane, tab or
/// conversation switch reads its key's entry and shows its pasted texts as chips again. Keyed by
/// `ChatComposerFieldConfig.chipsKey` (no two live fields share one); the least recently used key goes past
/// `capacity`. Nothing reaches disk: after a relaunch a kept draft is its raw text.
@MainActor
public final class ComposerChipsCache {
    public static let shared = ComposerChipsCache()

    private let capacity: Int
    private var entries: [String: ComposerChips] = [:]
    /// Keys from least to most recently used.
    private var order: [String] = []

    public init(capacity: Int = 32) {
        self.capacity = capacity
    }

    public func chips(for key: String) -> ComposerChips? {
        guard let chips = entries[key] else { return nil }
        touch(key)
        return chips
    }

    public func store(_ chips: ComposerChips, for key: String) {
        entries[key] = chips
        touch(key)
        while order.count > capacity {
            entries[order.removeFirst()] = nil
        }
    }

    public func remove(_ key: String) {
        entries[key] = nil
        order.removeAll { $0 == key }
    }

    private func touch(_ key: String) {
        order.removeAll { $0 == key }
        order.append(key)
    }
    /// Keeps a field's chips under the key they belong to; chips with no payload take the entry away.
    public func save(_ entry: ComposerFieldState.CacheEntry) {
        guard let key = entry.key else { return }
        if entry.chips.payloads.isEmpty {
            remove(key)
        } else {
            store(entry.chips, for: key)
        }
    }
}
