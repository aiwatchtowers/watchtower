import Foundation

/// Where a reader stopped in one chat. It holds no message text, title or chat name: only row names and a distance.
public struct ChatReadingPlaceRecord: Codable, Equatable, Sendable {
    /// The row's name (a message id; the entry id in a phone session chat).
    public var item: String
    /// Points of that row above the view's top. Less than 0 when the view's top is in the gap above the row: the row
    /// starts that far below it (`widestGap` at most).
    public var hidden: Double
    /// The newest row's name when this was captured.
    public var newest: String
    /// The feed was at its end and no turn was running.
    public var atEnd: Bool
    public var savedAt: Date

    /// The most that can be above a row and is no row: the feed's margin, the loading row, the spacing. It bounds a
    /// corrupt record too.
    static let widestGap: Double = 100

    public init(item: String, hidden: Double, newest: String, atEnd: Bool, savedAt: Date) {
        self.item = item
        self.hidden = hidden
        self.newest = newest
        self.atEnd = atEnd
        self.savedAt = savedAt
    }
}

/// Runs the work after the seconds; the returned closure cancels it.
public typealias ChatPlaceSchedule = @MainActor (TimeInterval, @escaping @MainActor () -> Void) -> @MainActor () -> Void

public enum ChatPlaceTimer {
    /// On the main run loop.
    public static let main: ChatPlaceSchedule = { seconds, work in
        // Common modes, so a menu or a tracked list does not hold the write back.
        let timer = Timer(timeInterval: seconds, repeats: false) { _ in
            MainActor.assumeIsolated { work() }
        }
        RunLoop.main.add(timer, forMode: .common)
        return { timer.invalidate() }
    }
}

/// The reading places of one scope (a workspace on the Mac, a hub on the phone), kept in memory and written as one
/// JSON value under one `UserDefaults` key.
@MainActor
public final class ChatReadingPlaceStore {
    public static let limit = 200
    public static let writeDelay: TimeInterval = 2

    private let defaults: UserDefaults
    private let key: String
    private let schedule: ChatPlaceSchedule
    private var records: [String: ChatReadingPlaceRecord]
    private var dirty = false
    private var closed = false
    private var cancelWrite: (@MainActor () -> Void)?

    public init(defaults: UserDefaults, scope: String, schedule: @escaping ChatPlaceSchedule = ChatPlaceTimer.main) {
        self.defaults = defaults
        self.key = Self.defaultsKey(scope: scope)
        self.schedule = schedule
        // A value that does not decode is treated as empty; the next write replaces it.
        records = defaults.data(forKey: key)
            .flatMap { try? JSONDecoder().decode([String: ChatReadingPlaceRecord].self, from: $0) }?
            .mapValues(Self.bounded) ?? [:]
    }

    private static func bounded(_ record: ChatReadingPlaceRecord) -> ChatReadingPlaceRecord {
        var record = record
        record.hidden = max(-ChatReadingPlaceRecord.widestGap, record.hidden)
        return record
    }

    public static func defaultsKey(scope: String) -> String { "chat.readingPlaces.\(scope)" }

    public func record(for key: String) -> ChatReadingPlaceRecord? { records[key] }

    public func keep(_ record: ChatReadingPlaceRecord, for key: String) {
        guard !closed else { return }
        // A non-finite distance cannot be encoded, and one such record would stop every later write.
        guard record.hidden.isFinite else { return }
        records[key] = Self.bounded(record)
        if records.count > Self.limit,
           let oldest = records.min(by: { $0.value.savedAt < $1.value.savedAt })?.key {
            records[oldest] = nil
        }
        writeLater()
    }

    /// The chat's place is its end from now on.
    func forget(_ key: String) {
        guard !closed, records.removeValue(forKey: key) != nil else { return }
        writeLater()
    }

    private func writeLater() {
        dirty = true
        // Every change starts the delay anew, so a reader who is scrolling writes once, after stopping.
        cancelWrite?()
        cancelWrite = schedule(Self.writeDelay) { [weak self] in self?.flush() }
    }

    /// Writes now if something changed.
    public func flush() {
        cancelWrite?()
        cancelWrite = nil
        guard dirty, !closed else { return }
        guard let data = try? JSONEncoder().encode(records) else { return }
        dirty = false
        defaults.set(data, forKey: key)
    }

    /// Drops the records, cancels the write, removes the defaults key and refuses later writes.
    public func close() {
        // A second close must not wipe what a successor store of the same scope has written.
        guard !closed else { return }
        closed = true
        cancelWrite?()
        cancelWrite = nil
        dirty = false
        records = [:]
        defaults.removeObject(forKey: key)
    }
}

/// The stores of one app, one per scope.
@MainActor
public final class ChatReadingPlaceStores {
    private let defaults: UserDefaults
    private let schedule: ChatPlaceSchedule
    private var stores: [String: ChatReadingPlaceStore] = [:]
    private var allClosed = false

    public init(defaults: UserDefaults, schedule: @escaping ChatPlaceSchedule = ChatPlaceTimer.main) {
        self.defaults = defaults
        self.schedule = schedule
    }

    /// The same object for the same scope.
    public func store(scope: String) -> ChatReadingPlaceStore {
        if let store = stores[scope] { return store }
        let store = ChatReadingPlaceStore(defaults: defaults, scope: scope, schedule: schedule)
        if allClosed { store.close() }
        stores[scope] = store
        return store
    }

    public func flushAll() { stores.values.forEach { $0.flush() } }

    /// Closes the scope's store; the next `store(scope:)` is new and empty.
    public func remove(scope: String) {
        if let store = stores.removeValue(forKey: scope) {
            store.close()
        } else {
            defaults.removeObject(forKey: ChatReadingPlaceStore.defaultsKey(scope: scope))
        }
    }

    /// "Remove everything": every store is closed, and so are the ones made later.
    public func closeAll() {
        allClosed = true
        stores.values.forEach { $0.close() }
    }
}

/// What a host hands to a feed.
public struct ChatReadingPlace {
    public let key: String
    public let store: ChatReadingPlaceStore

    public init(key: String, store: ChatReadingPlaceStore) {
        self.key = key
        self.store = store
    }
}
