import Foundation
import GRDB
import os
import WatchtowerInterface

/// The Mac's view of the notification rules: decides for one kind and
/// device. The real one is `NotificationRoutesStore`; tests pass their own.
package protocol NotificationRouting: Sendable {
    func decision(_ kind: NotificationKind, _ device: NotificationDevice, now: Date) -> NotificationDecision
    /// iPhones linked to the hub, for the screen's caption only (deviation 4).
    var phoneCount: PhoneCount { get }
    var reminderMinutes: Int { get }
    /// When the old preferences were imported (the database's, never the
    /// overlay's); nil until then.
    var importedAt: Date? { get }
    /// Waits until the rules are known (a read of the tables applied, or the
    /// legacy overlay set), at most `timeout`; true when they are. A caller
    /// that decides once, not on every poll, waits here first.
    func waitUntilLoaded(timeout: Duration) async -> Bool
}

extension NotificationRouting {
    /// A test's fixed rules are known from the start.
    package func waitUntilLoaded(timeout: Duration) async -> Bool { true }
}

/// How many iPhones the hub has linked, as the Mac last counted them.
package enum PhoneCount: Equatable, Sendable {
    /// Not counted yet.
    case unread
    case known(Int)
    /// The last count failed: neither "none" nor a number may be shown.
    case unknown
}

/// Reads the notification tables (`notification_settings`,
/// `notification_routes`), which only the daemon writes. An absent settings
/// row is the defaults; a route row for a kind this build does not know is
/// kept (the rule ignores it).
package enum NotificationQueries {
    package static func load(_ db: Database) throws -> (NotificationSettingsSnapshot, [String: NotificationRoute]) {
        var settings = NotificationSettingsSnapshot.defaults
        if let row = try Row.fetchOne(db, sql: """
            SELECT paused_mac, paused_phone, quiet_enabled, quiet_start_min, quiet_end_min,
                   phone_mode, reminder_minutes, imported_at
            FROM notification_settings WHERE id = 1
            """) {
            settings.pausedMac = row["paused_mac"] as Int == 1
            settings.pausedPhone = row["paused_phone"] as Int == 1
            settings.quietEnabled = row["quiet_enabled"] as Int == 1
            settings.quietStartMin = row["quiet_start_min"]
            settings.quietEndMin = row["quiet_end_min"]
            settings.phoneMode = row["phone_mode"]
            settings.reminderMinutes = row["reminder_minutes"]
            if let stamp = row["imported_at"] as String? {
                // Only "imported or not" carries meaning (as in Go): a time
                // this reader cannot parse still counts as imported.
                settings.importedAt = parseEventTime(stamp) ?? .distantPast
            }
        }
        var routes: [String: NotificationRoute] = [:]
        for row in try Row.fetchAll(db, sql: "SELECT kind_id, mac, phone FROM notification_routes") {
            routes[row["kind_id"]] = NotificationRoute(mac: row["mac"] as Int == 1, phone: row["phone"] as Int == 1)
        }
        return (settings, routes)
    }

    /// Go `notify.EventTimeLayout`, always UTC.
    private static func parseEventTime(_ stamp: String) -> Date? {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = "yyyy-MM-dd'T'HH:mm:ss.SSS'Z'"
        return formatter.date(from: stamp)
    }
}

/// The notification rules the Mac gate decides with: a lock-protected
/// snapshot of the tables, re-read on every `notifications.watch` change and
/// on a 60 s backstop (deviation 3: GRDB observation never sees the daemon's
/// writes). Until a read succeeds, and when one fails, it decides with the
/// last good state, at first the catalog defaults, so an unreadable store
/// never silences the Mac; a failure is logged once until a read succeeds.
///
/// It also stamps the Mac's time zone into `quiet_tz`, so a hub on another
/// host reads the quiet hours in it: after a good `notifications.get` whose
/// `quiet_tz` is not this Mac's zone, and again when the zone changes
/// (`NSSystemTimeZoneDidChange`). A zone that landed is not sent again in
/// the run. A stamp that did not land (the hub unreachable, or an unsigned
/// dev build's socket refusing the Mac's writes) is tried again on the next
/// pass (the backstop, a watch re-read, a zone change) and logged once per
/// run of failures for that zone; the store goes on deciding as before.
package final class NotificationRoutesStore: NotificationRouting {
    package typealias Snapshot = (NotificationSettingsSnapshot, [String: NotificationRoute])
    package typealias Read = @Sendable () throws -> Snapshot

    private static let logger = Logger(subsystem: "com.watchtower.desktop", category: "notifications")

    package static let shared = NotificationRoutesStore(read: { throw NotStarted() }, log: logError)

    private static let logError: @Sendable (String) -> Void = { line in
        logger.error("\(line, privacy: .public)")
    }

    /// The backstop's interval: a missed watch event or a phone that linked
    /// shows within this.
    static let backstop: Duration = .seconds(60)

    private struct NotStarted: Error {}

    /// This Mac's IANA time zone now.
    package static let systemZone: @Sendable () -> String = {
        NSTimeZone.resetSystemTimeZone()
        return TimeZone.current.identifier
    }

    private struct State: Sendable {
        var read: Read
        var settings = NotificationSettingsSnapshot.defaults
        var routes: [String: NotificationRoute] = [:]
        var overlay: Snapshot?
        var phoneCount = PhoneCount.unread
        var phoneWatchers: [UUID: AsyncStream<Void>.Continuation] = [:]
        var failing = false
        /// The last read started and the newest one applied: a read that
        /// finishes after a newer one never overwrites it.
        var readsStarted = 0
        var readApplied = 0
        var tasks: [Task<Void, Never>] = []
        /// The rules are known: a read applied, or an overlay set.
        var loaded = false
        var loadWaiters: [UUID: AsyncStream<Void>.Continuation] = [:]
        /// `quiet_tz` as the tower last answered or took it; nil while not
        /// stamped or not read.
        var stampedZone: String?
        /// The zone of the stamp in flight or landed: it is not sent again.
        /// A failed send clears it, so a later pass tries again.
        var stampSent: String?
        /// The zone whose failed stamp was logged: further failures for it
        /// stay quiet until one lands or the zone changes.
        var stampFailureLogged: String?

        /// Marks the rules known; returns the waiters to wake.
        mutating func markLoaded() -> [AsyncStream<Void>.Continuation] {
            loaded = true
            defer { loadWaiters = [:] }
            return Array(loadWaiters.values)
        }
    }

    private let state: OSAllocatedUnfairLock<State>
    private let log: @Sendable (String) -> Void
    private let zone: @Sendable () -> String
    private let zoneChanges: NotificationCenter

    /// `zone` is this Mac's time zone and `zoneChanges` posts
    /// `NSSystemTimeZoneDidChange` (tests pass their own).
    package init(
        read: @escaping Read,
        zone: @escaping @Sendable () -> String = NotificationRoutesStore.systemZone,
        zoneChanges: NotificationCenter = .default,
        log: @escaping @Sendable (String) -> Void
    ) {
        state = OSAllocatedUnfairLock(initialState: State(read: read))
        self.zone = zone
        self.zoneChanges = zoneChanges
        self.log = log
    }

    deinit {
        state.withLock { $0.tasks }.forEach { $0.cancel() }
    }

    // MARK: - NotificationRouting

    package func decision(_ kind: NotificationKind, _ device: NotificationDevice, now: Date) -> NotificationDecision {
        let (settings, routes) = effective()
        return NotificationRule.resolve(kindID: kind.rawValue, device: device, now: now,
                                        calendar: .autoupdatingCurrent, settings: settings, routes: routes)
    }

    package var phoneCount: PhoneCount {
        state.withLock { $0.phoneCount }
    }

    /// One element each time `phoneCount` changes (a phone linked or
    /// unlinked, a count that failed), so an open screen re-reads.
    package func phoneCountChanges() -> AsyncStream<Void> {
        let (stream, continuation) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let id = UUID()
        state.withLock { $0.phoneWatchers[id] = continuation }
        continuation.onTermination = { [weak self] _ in
            self?.state.withLock { $0.phoneWatchers[id] = nil }
        }
        return stream
    }

    package var reminderMinutes: Int {
        effective().0.reminderMinutes
    }

    package var importedAt: Date? {
        state.withLock { $0.settings.importedAt }
    }

    // MARK: - Reading

    /// Reads the tables now. A failure keeps the last good state; a read
    /// that finishes after a newer one is dropped. True when this read
    /// succeeded and its state is the one the store now decides with.
    @discardableResult
    package func refresh() -> Bool {
        let (read, generation) = state.withLock { state in
            state.readsStarted += 1
            return (state.read, state.readsStarted)
        }
        let result = Result { try read() }
        let (applied, firstFailure, woken): (Bool, Error?, [AsyncStream<Void>.Continuation]) = state.withLock { state in
            guard generation > state.readApplied else { return (false, nil, []) }
            state.readApplied = generation
            switch result {
            case .success(let (settings, routes)):
                state.settings = settings
                state.routes = routes
                state.failing = false
                return (true, nil, state.markLoaded())
            case .failure(let error):
                defer { state.failing = true }
                return (false, state.failing ? nil : error, [])
            }
        }
        woken.forEach { $0.finish() }
        if let firstFailure {
            log("notification routes unreadable, deciding with the last known rules: \(firstFailure)")
        }
        return applied
    }

    /// Reads from `dbPool` from now on: once at once, again on every
    /// `notifications.watch` change and on the backstop, which also reads
    /// the linked phones and `quiet_tz` through `notifications.get` (and
    /// stamps the zone when it differs); a zone change stamps the new zone.
    /// A second call replaces the first.
    package func start(dbPool: DatabasePool, tower: TowerClient?) {
        var tasks = [Task<Void, Never>]()
        if let tower {
            tasks.append(Task { [weak self] in
                for await _ in await tower.watch(.notificationsWatch) {
                    guard !Task.isCancelled else { break }
                    self?.refresh()
                }
            })
            let center = zoneChanges
            tasks.append(Task { [weak self] in
                for await _ in center.notifications(named: .NSSystemTimeZoneDidChange) {
                    guard !Task.isCancelled else { break }
                    await self?.stampZone(tower)
                }
            })
        }
        tasks.append(Task { [weak self] in
            while !Task.isCancelled {
                if let tower { await self?.readLinkedPhones(tower) }
                try? await Task.sleep(for: Self.backstop)
                guard !Task.isCancelled else { break }
                self?.refresh()
            }
        })
        let started = tasks
        let previous = state.withLock { state in
            state.read = { try dbPool.read(NotificationQueries.load) }
            defer { state.tasks = started }
            return state.tasks
        }
        previous.forEach { $0.cancel() }
        refresh()
    }

    /// Stops the watch, the backstop and the zone observer; the last state
    /// stays.
    package func stop() {
        let tasks = state.withLock { state in
            defer { state.tasks = [] }
            return state.tasks
        }
        tasks.forEach { $0.cancel() }
    }

    /// Decides with `overlay` instead of the tables until it is cleared
    /// (nil). The legacy import sets it before its first write lands, so
    /// the launch before the import neither drops nor adds a notification.
    package func setOverlay(_ overlay: Snapshot?) {
        let woken = state.withLock { state in
            state.overlay = overlay
            return overlay == nil ? [] : state.markLoaded()
        }
        woken.forEach { $0.finish() }
    }

    package func waitUntilLoaded(timeout: Duration) async -> Bool {
        let (stream, continuation) = AsyncStream<Void>.makeStream()
        let id = UUID()
        let known = state.withLock { state -> Bool in
            if state.loaded { return true }
            state.loadWaiters[id] = continuation
            return false
        }
        if known { return true }
        let timer = Task {
            try? await Task.sleep(for: timeout)
            continuation.finish()
        }
        for await _ in stream {}
        timer.cancel()
        return state.withLock { state in
            state.loadWaiters[id] = nil
            return state.loaded
        }
    }

    private func effective() -> Snapshot {
        state.withLock { $0.overlay ?? ($0.settings, $0.routes) }
    }

    /// Counts the linked phones through `notifications.get`; a failed read,
    /// or an answer without `linked_phones` (the hub could not count them),
    /// makes the count unknown, never zero.
    private func readLinkedPhones(_ tower: TowerClient) async {
        let answer: NotificationsState? = await tower.readAside(.notificationsGet, params: NotificationsGetRequest())
        // The stamp is decided before the count lands and sent after it, so
        // a slow or refused stamp never holds the count back.
        var stamp: String?
        if let answer {
            state.withLock { $0.stampedZone = answer.settings.quietTZ }
            stamp = zoneToStamp()
        }
        setPhoneCount(answer?.linkedPhones.map(PhoneCount.known) ?? .unknown)
        if let stamp { await sendStamp(stamp, tower) }
    }

    /// Sends this Mac's zone as `quiet_tz` unless the tower already has it
    /// or this zone's stamp is in flight or landed. A stamp that did not
    /// land is tried again on the next pass.
    private func stampZone(_ tower: some TowerSending) async {
        if let zone = zoneToStamp() { await sendStamp(zone, tower) }
    }

    /// This Mac's zone when it is to be stamped (marked sent until the send
    /// fails), else nil.
    private func zoneToStamp() -> String? {
        let zone = zone()
        return state.withLock { state -> String? in
            guard zone != state.stampedZone, zone != state.stampSent else { return nil }
            state.stampSent = zone
            return zone
        }
    }

    private func sendStamp(_ zone: String, _ tower: some TowerSending) async {
        do {
            let result: NotificationsWriteResult = try await tower.perform(.notificationsSetSettings) { id in
                NotificationsSetSettingsRequest(requestID: id, quietTZ: zone)
            }
            state.withLock { state in
                state.stampedZone = result.state.settings.quietTZ
                state.stampFailureLogged = nil
            }
        } catch {
            let first = state.withLock { state -> Bool in
                if state.stampSent == zone { state.stampSent = nil }
                guard state.stampFailureLogged != zone else { return false }
                state.stampFailureLogged = zone
                return true
            }
            if first {
                log("couldn't stamp the Mac's time zone for quiet hours, the hub keeps the last one: \(error)")
            }
        }
    }

    /// Sets the count and tells the watchers when it changed.
    package func setPhoneCount(_ count: PhoneCount) {
        let watchers = state.withLock { state -> [AsyncStream<Void>.Continuation] in
            guard state.phoneCount != count else { return [] }
            state.phoneCount = count
            return Array(state.phoneWatchers.values)
        }
        watchers.forEach { $0.yield() }
    }
}
