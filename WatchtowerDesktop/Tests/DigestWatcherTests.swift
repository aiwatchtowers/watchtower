import Foundation
import GRDB
import Testing
import UserNotifications
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

// Serialized: every test shares the watermarks in `UserDefaults.standard`,
// and an async test would let another run between its polls.
@Suite("DigestWatcher", .serialized)
@MainActor
struct DigestWatcherTests {
    private func makePool() throws -> DatabasePool {
        let (manager, _) = try TestDatabase.createDatabaseManager()
        return manager.dbPool
    }

    /// A throwaway suite for the service's emit-failure time, so a test never
    /// writes `notifications.lastEmitFailureAt` into the process's standard
    /// defaults.
    private static func emitDefaults() throws -> (UserDefaults, String) {
        let suite = "DigestWatcherTests.emit.\(UUID().uuidString)"
        return (try #require(UserDefaults(suiteName: suite)), suite)
    }

    /// Spies on `DigestWatcher.poll()`'s two notification calls without
    /// touching the real `UNUserNotificationCenter` — which requires a
    /// proper app bundle and crashes under `swift test`.
    private final class SpyNotifier: DigestWatcherNotifying {
        private(set) var decisionCalls: [(ideaID: Int, title: String)] = []
        private(set) var briefingCalls: [(briefingID: Int, attention: Int)] = []
        private(set) var emitted: [(kind: NotificationKind, key: String)] = []

        func sendDecisionNotification(ideaID: Int, title: String) {
            decisionCalls.append((ideaID, title))
        }

        func sendBriefingNotification(briefingID: Int, attentionCount: Int) {
            briefingCalls.append((briefingID, attentionCount))
        }

        func emitOnly(kind: NotificationKind, request: UNNotificationRequest) {
            emitted.append((kind, request.identifier))
        }
    }

    /// Records the Mac's posts instead of reaching `UNUserNotificationCenter`.
    private final class RecordingCenter: NotificationPosting, @unchecked Sendable {
        private let lock = NSLock()
        private var added: [String] = []
        var identifiers: [String] { lock.withLock { added } }
        func add(_ request: UNNotificationRequest) { lock.withLock { added.append(request.identifier) } }
        func addConfirmed(_ request: UNNotificationRequest) async throws { add(request) }
    }

    /// Records every emit's key.
    private final class RecordingEmitter: NoticeEmitting, @unchecked Sendable {
        private let lock = NSLock()
        private var emitted: [String] = []
        var keys: [String] { lock.withLock { emitted } }
        func emit(key: String, kind: NotificationKind, title: String, body: String, deeplink: String) async throws {
            lock.withLock { emitted.append(key) }
        }
    }

    private func resetDefaults() {
        UserDefaults.standard.removeObject(forKey: "lastCheckedDecisionID")
        UserDefaults.standard.removeObject(forKey: "lastCheckedBriefingID")
    }

    @Test("init seeds lastChecked from UserDefaults defaults")
    func initSeedsLastChecked() throws {
        let pool = try makePool()
        resetDefaults()

        let watcher = DigestWatcher(dbPool: pool)
        // Init alone doesn't trigger DB lookups; that happens on start().
        _ = watcher
    }

    @Test("start initializes lastCheckedDecisionID from max ledger decision id when first run")
    func startSeedsFromDB() throws {
        resetDefaults()

        let pool = try makePool()
        // Seed an existing ledger decision so max id is non-zero.
        _ = try pool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Ship it")
        }

        let watcher = DigestWatcher(dbPool: pool)
        watcher.start()
        // Stop quickly to avoid the 60s polling loop racing in tests.
        watcher.stop()

        let stored = UserDefaults.standard.integer(forKey: "lastCheckedDecisionID")
        #expect(stored > 0, "lastCheckedDecisionID should be seeded from max ledger decision id, got \(stored)")
    }

    @Test("stop cancels watch task safely when called before start")
    func stopBeforeStart() throws {
        let pool = try makePool()
        let watcher = DigestWatcher(dbPool: pool)
        watcher.stop() // should not crash
    }

    @Test("stop is idempotent")
    func stopIdempotent() throws {
        let pool = try makePool()
        let watcher = DigestWatcher(dbPool: pool)
        watcher.start()
        watcher.stop()
        watcher.stop()
    }

    // MARK: - poll(): ledger decision notifications

    @Test("poll notifies once for a new ledger decision")
    func pollNotifiesNewLedgerDecision() throws {
        resetDefaults()
        let pool = try makePool()
        let ideaID = try pool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Adopt the new vendor")
        }

        let spy = SpyNotifier()
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: TestNotificationRoutes().store)
        watcher.poll()

        #expect(spy.decisionCalls.count == 1)
        #expect(spy.decisionCalls.first?.ideaID == Int(ideaID))
        #expect(spy.decisionCalls.first?.title == "Adopt the new vendor")
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedDecisionID") == Int(ideaID))
    }

    @Test("poll does not re-notify the same ledger decision on a second run")
    func pollDoesNotDuplicateNotification() throws {
        resetDefaults()
        let pool = try makePool()
        _ = try pool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Adopt the new vendor")
        }

        let spy = SpyNotifier()
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: TestNotificationRoutes().store)
        watcher.poll()
        watcher.poll()

        #expect(spy.decisionCalls.count == 1)
    }

    /// A busy mining cycle must not carpet-bomb Notification Center: at most
    /// 5 banners per poll. The watermark deliberately still advances past the
    /// capped-out decisions (they are "seen" as far as notification is
    /// concerned), so the next poll doesn't re-announce them — pinning the
    /// current behavior, not proposing a different one.
    @Test("poll sends at most 5 decision notifications per cycle but consumes them all")
    func pollCapsNotificationsAtFive() throws {
        resetDefaults()
        let pool = try makePool()
        var lastID: Int64 = 0
        try pool.write { db in
            for i in 1...7 {
                lastID = try TestDatabase.insertIdea(db, kind: "decision", title: "Decision \(i)")
            }
        }

        let spy = SpyNotifier()
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: TestNotificationRoutes().store)
        watcher.poll()

        #expect(spy.decisionCalls.count == 5, "expected the 5-per-cycle cap, got \(spy.decisionCalls.count)")
        // The first five in id order — the cap truncates the tail, not the head.
        #expect(spy.decisionCalls.map(\.title) == (1...5).map { "Decision \($0)" })
        // Watermark past ALL seven, so the two silenced ones never come back.
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedDecisionID") == Int(lastID))

        watcher.poll()
        #expect(spy.decisionCalls.count == 5, "a second poll must not re-announce the capped tail")
    }

    /// The 5-per-poll cap is the Mac's: every decision reaches the phone's
    /// outbox once, each under its own key (deviation 13).
    @Test("the banner cap stops at the Mac: all seven decisions are emitted")
    func capDoesNotCapThePhone() async throws {
        resetDefaults()
        let pool = try makePool()
        let ids = try await pool.write { db in
            try (1...7).map { try TestDatabase.insertIdea(db, kind: "decision", title: "Decision \($0)") }
        }
        let routes = TestNotificationRoutes()
        let center = RecordingCenter()
        let emitter = RecordingEmitter()
        let (defaults, suite) = try Self.emitDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }
        let service = NotificationService(routes: routes.store, center: center, emitter: emitter, defaults: defaults)
        let watcher = DigestWatcher(dbPool: pool, notificationService: service, routes: routes.store)

        watcher.poll()
        await service.emitsSettled()

        #expect(center.identifiers == ids.prefix(5).map { "decision-\($0)" }, "five banners on the Mac")
        #expect(Set(emitter.keys) == Set(ids.map { "decision-\($0)" }), "seven emits")
        #expect(emitter.keys.count == 7, "one emit per decision")
    }

    /// The decision route off on the Mac silences the banners, but the poll
    /// still consumes the rows — turning it back on must not replay
    /// everything that happened while it was off. The phone still gets them.
    @Test("a Mac route off suppresses banners, emits, and still advances the watermark")
    func pollSuppressesWhenDecisionRouteOff() throws {
        resetDefaults()
        let pool = try makePool()
        let ideaID = try pool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Adopt the new vendor")
        }

        let spy = SpyNotifier()
        let routes = TestNotificationRoutes(routes: [.briefingDecision: NotificationRoute(mac: false, phone: true)])
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: routes.store)
        watcher.poll()

        #expect(spy.decisionCalls.isEmpty)
        #expect(spy.emitted.map(\.key) == ["decision-\(ideaID)"])
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedDecisionID") == Int(ideaID))

        routes.route(.briefingDecision, mac: true, phone: true)
        watcher.poll()
        #expect(spy.decisionCalls.isEmpty, "turning the route back on does not replay the decision")
    }

    /// A Mac pause holds both kinds (the watermarks stay put) and emits
    /// them for the phone at detection; once the pause ends the Mac posts
    /// them, and every emit and the post carry one key (deviation 13).
    @Test("a held notice emits once with one key and the Mac shows it after the pause")
    func heldNoticeEmitsOnceWithOneKeyAndMacShowsItAfterUnpause() async throws {
        resetDefaults()
        let pool = try makePool()
        let ideaID = try await pool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Adopt the new vendor")
        }
        var paused = NotificationSettingsSnapshot.defaults
        paused.pausedMac = true
        let routes = TestNotificationRoutes(settings: paused)
        let center = RecordingCenter()
        let emitter = RecordingEmitter()
        let (defaults, suite) = try Self.emitDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }
        let service = NotificationService(routes: routes.store, center: center, emitter: emitter, defaults: defaults)
        let watcher = DigestWatcher(dbPool: pool, notificationService: service, routes: routes.store)

        for _ in 0..<3 { watcher.poll() }
        await service.emitsSettled()
        #expect(center.identifiers.isEmpty, "paused: nothing on the Mac")
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedDecisionID") == 0, "the watermark holds")

        routes.pauseMac(false)
        watcher.poll()
        await service.emitsSettled()
        #expect(center.identifiers == ["decision-\(ideaID)"], "the Mac shows the held decision")
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedDecisionID") == Int(ideaID))
        #expect(emitter.keys == ["decision-\(ideaID)"], "one emit, keyed as the post, across three polls and the post")
    }

    @Test("poll ignores a digest's decisions JSON when it has no ledger row")
    func pollIgnoresDigestDecisionsWithoutLedgerRow() throws {
        resetDefaults()
        let pool = try makePool()
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO digests (channel_id, period_from, period_to, type, summary, topics, decisions, action_items, message_count, model)
                VALUES ('C1', 100, 200, 'channel', 'x', '[]', '[{"text":"Ship it"}]', '[]', 1, 'm')
                """)
        }

        let spy = SpyNotifier()
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: TestNotificationRoutes().store)
        watcher.poll()

        #expect(spy.decisionCalls.isEmpty)
    }

    /// The briefing route off on the Mac consumes new briefings without a
    /// banner, like decisions — turning it back on never replays them.
    @Test("a Mac briefing route off suppresses the banner but advances the watermark")
    func pollSuppressesBriefingWhenRouteOff() throws {
        resetDefaults()
        let pool = try makePool()
        try pool.write { try TestDatabase.insertBriefing($0) }

        let spy = SpyNotifier()
        let routes = TestNotificationRoutes(routes: [.briefingReady: NotificationRoute(mac: false, phone: false)])
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: routes.store)
        watcher.poll()

        #expect(spy.briefingCalls.isEmpty)
        #expect(UserDefaults.standard.integer(forKey: "lastCheckedBriefingID") > 0)

        routes.route(.briefingReady, mac: true, phone: false)
        watcher.poll()
        #expect(spy.briefingCalls.isEmpty, "turning the route back on does not replay the briefing")
    }

    @Test("the default routes send the briefing banner, keyed by the briefing")
    func pollNotifiesBriefingByDefault() throws {
        resetDefaults()
        let pool = try makePool()
        try pool.write { try TestDatabase.insertBriefing($0) }

        let spy = SpyNotifier()
        let watcher = DigestWatcher(dbPool: pool, notificationService: spy, routes: TestNotificationRoutes().store)
        watcher.poll()

        #expect(spy.briefingCalls.count == 1)
        #expect(spy.briefingCalls.first?.briefingID == UserDefaults.standard.integer(forKey: "lastCheckedBriefingID"))
    }
}
