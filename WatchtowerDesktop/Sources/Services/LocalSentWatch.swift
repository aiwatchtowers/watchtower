import Foundation
import GRDB
import WatchtowerCore

/// Tells the owner once per outage that ticked data goes to Claude or Codex
/// because the local model is missing (kind `account.local_sent`). Go writes
/// the list from other processes, so GRDB observation never fires: a 30 s
/// poll re-reads its newest entry (the `PlanUsageCenter` shape).
///
/// An outage counts as told before the notice is handed over, whatever the
/// routes or macOS then do with it: one that was held back would come long
/// after the fact. Nothing here asks for permission to notify.
@MainActor
final class LocalSentWatch {
    nonisolated static let pollInterval: Duration = .seconds(30)
    /// `UserDefaults` key of the last outage told (its `since`).
    private static let toldKey = "localSent.lastOutageTold"
    /// How long the daemon's last look counts; after a longer gap it starts a
    /// new outage, so the recorded one is over.
    private static let seenValid: TimeInterval = 120
    /// How long a notice waits for the notification rules' first read.
    private static let rulesWait: Duration = .seconds(10)

    private let dbPool: DatabasePool
    private let routes: NotificationRouting
    private let notifier: NotificationService
    private let defaults: UserDefaults
    private let pollInterval: Duration
    private let now: () -> Date
    private(set) var pollTask: Task<Void, Never>?
    /// When the list was last read; nil until the first good read.
    private var lastRead: Date?

    init(
        dbPool: DatabasePool,
        routes: NotificationRouting = NotificationRoutesStore.shared,
        notifier: NotificationService = .shared,
        defaults: UserDefaults = .standard,
        pollInterval: Duration = LocalSentWatch.pollInterval,
        now: @escaping () -> Date = Date.init
    ) {
        self.dbPool = dbPool
        self.routes = routes
        self.notifier = notifier
        self.defaults = defaults
        self.pollInterval = pollInterval
        self.now = now
    }

    func start() {
        pollTask?.cancel()
        pollTask = Task { [weak self, pollInterval] in
            while !Task.isCancelled {
                guard await self?.poll() == true else { return }
                try? await Task.sleep(for: pollInterval)
            }
        }
    }

    func stop() {
        pollTask?.cancel()
        pollTask = nil
    }

    /// One look at the list. False when the database is older than the list:
    /// there is nothing to watch.
    @discardableResult
    func poll() async -> Bool {
        let at = now()
        // After a long gap (the Mac slept) the look is a start again.
        let atStart = lastRead.map { at.timeIntervalSince($0) > Self.seenValid } ?? true
        let newest: LocalSentQueries.Entry?
        let open: LocalSentQueries.Outage?
        do {
            let read = try await dbPool.read { db -> (LocalSentQueries.Entry?, LocalSentQueries.Outage?)? in
                guard try LocalSentQueries.tablesExist(db) else { return nil }
                return (try LocalSentQueries.newest(db), atStart ? try LocalSentQueries.openOutage(db) : nil)
            }
            guard let read else { return false }
            (newest, open) = read
        } catch {
            if !Task.isCancelled { NSLog("LocalSentWatch: read failed: %@", String(describing: error)) }
            return true
        }
        guard !Task.isCancelled else { return true }
        guard let newest, newest.outage != defaults.string(forKey: Self.toldKey) else {
            lastRead = at
            return true
        }
        // What was sent while nobody looked is news only while it goes on.
        let isNews = !atStart || goesOn(newest.outage, open: open, at: at)
        if isNews {
            _ = await routes.waitUntilLoaded(timeout: Self.rulesWait)
            guard !Task.isCancelled else { return true }
        }
        lastRead = at
        defaults.set(newest.outage, forKey: Self.toldKey)
        // Every ticked source, not only the entry's: the others may follow
        // without another notice. With none ticked any more there is no
        // ticked data to tell about.
        let ticked = LocalOnlySettings.current().ticked
        if isNews, !ticked.isEmpty {
            notifier.sendLocalSentNotice(sources: ticked, reason: newest.reason)
        }
        return true
    }

    private func goesOn(_ outage: String, open: LocalSentQueries.Outage?, at: Date) -> Bool {
        guard let open, open.since == outage, let seen = open.seen else { return false }
        return (0...Self.seenValid).contains(at.timeIntervalSince(seen))
    }
}
