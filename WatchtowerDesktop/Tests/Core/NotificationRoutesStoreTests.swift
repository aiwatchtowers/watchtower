import Foundation
import GRDB
import os
import WatchtowerInterface
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

final class NotificationRoutesStoreTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!

    /// Noon on a fixed day, outside the default quiet window.
    private var noon = Date.distantPast

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        noon = try XCTUnwrap(Calendar.current.date(from: DateComponents(year: 2026, month: 1, day: 15, hour: 12)))
    }

    override func tearDown() {
        pool = nil
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    private func reader() throws -> NotificationRoutesStore.Read {
        let pool = try XCTUnwrap(pool)
        return { try pool.read(NotificationQueries.load) }
    }

    func testReadsOverridesFromTestSchema() throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_routes(kind_id, mac, phone, updated_at)
                VALUES ('briefing.ready', 1, 1, '2026-01-15T10:00:00.000Z')
                """)
        }
        let store = NotificationRoutesStore(read: try reader()) { _ in }
        XCTAssertEqual(store.decision(.briefingReady, .phone, now: noon).reason, .routeOff, "defaults before the first read")

        store.refresh()

        XCTAssertEqual(store.decision(.briefingReady, .phone, now: noon), NotificationDecision(deliver: true, reason: .ok))
        XCTAssertEqual(store.decision(.briefingDecision, .phone, now: noon).reason, .routeOff, "a kind without a row keeps its defaults")
    }

    func testReadsSettingsRow() throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_settings(id, paused_mac, paused_phone, quiet_enabled, quiet_start_min,
                    quiet_end_min, phone_mode, reminder_minutes, imported_at, updated_at)
                VALUES (1, 1, 0, 1, 60, 120, 'always', 15, '2026-01-15T10:00:00.000Z', '2026-01-15T10:00:00.000Z')
                """)
        }
        let (settings, routes) = try pool.read(NotificationQueries.load)
        XCTAssertTrue(routes.isEmpty)
        XCTAssertTrue(settings.pausedMac)
        XCTAssertFalse(settings.pausedPhone)
        XCTAssertTrue(settings.quietEnabled)
        XCTAssertEqual(settings.quietStartMin, 60)
        XCTAssertEqual(settings.quietEndMin, 120)
        XCTAssertEqual(settings.phoneMode, "always")
        XCTAssertEqual(settings.reminderMinutes, 15)
        XCTAssertEqual(settings.importedAt, ISO8601DateFormatter().date(from: "2026-01-15T10:00:00Z"))

        let store = NotificationRoutesStore(read: try reader()) { _ in }
        store.refresh()
        XCTAssertEqual(store.decision(.agentAsk, .mac, now: noon).reason, .paused)
        XCTAssertEqual(store.reminderMinutes, 15)
        XCTAssertEqual(store.importedAt, settings.importedAt)
    }

    /// An absent settings row is the defaults; an imported_at Go wrote but
    /// this reader cannot parse still counts as imported.
    func testAbsentRowIsDefaultsAndUnparsableImportStillCounts() throws {
        XCTAssertEqual(try pool.read(NotificationQueries.load).0, .defaults)
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_settings(id, imported_at, updated_at) VALUES (1, 'garbage', 'x')
                """)
        }
        XCTAssertNotNil(try pool.read(NotificationQueries.load).0.importedAt)
    }

    /// Review focus 5: the routes store unreadable at launch — every Mac
    /// notification still posts with catalog defaults, one log line.
    func testUnreadableStoreFailsOpenAndLogsOnce() {
        struct Unreadable: Error {}
        let lines = OSAllocatedUnfairLock(initialState: [String]())
        let store = NotificationRoutesStore(read: { throw Unreadable() }, log: { line in lines.withLock { $0.append(line) } })

        store.refresh()
        store.refresh()

        XCTAssertEqual(store.decision(.briefingDecision, .mac, now: noon), NotificationDecision(deliver: true, reason: .ok))
        for kind in NotificationKind.allCases where kind.info.macCapable {
            XCTAssertTrue(store.decision(kind, .mac, now: noon).deliver, "\(kind) must post on the Mac")
        }
        XCTAssertEqual(lines.withLock { $0.count }, 1)
    }

    /// A read that fails after a good one keeps the last good state.
    func testFailedReadKeepsTheLastGoodState() {
        struct Unreadable: Error {}
        let fails = OSAllocatedUnfairLock(initialState: false)
        let lines = OSAllocatedUnfairLock(initialState: 0)
        var paused = NotificationSettingsSnapshot.defaults
        paused.pausedMac = true
        let snapshot = paused
        let store = NotificationRoutesStore(read: {
            if fails.withLock({ $0 }) { throw Unreadable() }
            return (snapshot, [:])
        }, log: { _ in lines.withLock { $0 += 1 } })

        store.refresh()
        fails.withLock { $0 = true }
        store.refresh()
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .paused)

        fails.withLock { $0 = false }
        store.refresh()
        fails.withLock { $0 = true }
        store.refresh()
        XCTAssertEqual(lines.withLock { $0 }, 2, "a new failure after a good read logs again")
    }

    func testOverlayAppliesUntilCleared() {
        let imported = Date(timeIntervalSince1970: 1_768_471_200)
        var dbSettings = NotificationSettingsSnapshot.defaults
        dbSettings.reminderMinutes = 10
        dbSettings.importedAt = imported
        let stored = dbSettings
        let store = NotificationRoutesStore(read: { (stored, [:]) }, log: { _ in })
        store.refresh()
        XCTAssertTrue(store.decision(.briefingReady, .mac, now: noon).deliver)

        var overlaySettings = NotificationSettingsSnapshot.defaults
        overlaySettings.reminderMinutes = 30
        store.setOverlay((overlaySettings, ["briefing.ready": NotificationRoute(mac: false, phone: false)]))
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .routeOff)
        XCTAssertEqual(store.reminderMinutes, 30)
        XCTAssertEqual(store.importedAt, imported, "importedAt is the database's, never the overlay's")

        store.refresh()
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .routeOff, "a refresh keeps the overlay")

        store.setOverlay(nil)
        XCTAssertTrue(store.decision(.briefingReady, .mac, now: noon).deliver)
        XCTAssertEqual(store.reminderMinutes, 10)
    }

    /// The rules count as known after a good read or an overlay, never
    /// after a failed read; a waiter past its timeout gets false.
    func testWaitUntilLoaded() async {
        struct Unreadable: Error {}
        let readable = OSAllocatedUnfairLock(initialState: false)
        let store = NotificationRoutesStore(read: {
            guard readable.withLock({ $0 }) else { throw Unreadable() }
            return (.defaults, [:])
        }, log: { _ in })

        store.refresh()
        let afterFailure = await store.waitUntilLoaded(timeout: .milliseconds(20))
        XCTAssertFalse(afterFailure, "a failed read leaves the rules unknown")

        async let waited = store.waitUntilLoaded(timeout: .seconds(30))
        readable.withLock { $0 = true }
        store.refresh()
        let afterRead = await waited
        XCTAssertTrue(afterRead, "a good read wakes the waiter")

        let overlaid = NotificationRoutesStore(read: { throw Unreadable() }, log: { _ in })
        overlaid.setOverlay((.defaults, [:]))
        let afterOverlay = await overlaid.waitUntilLoaded(timeout: .milliseconds(20))
        XCTAssertTrue(afterOverlay, "the legacy overlay counts as known rules")
    }

    /// `start` with no tower reads the database at once.
    func testStartWithoutTowerReadsTheDatabase() throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_routes(kind_id, mac, phone, updated_at)
                VALUES ('briefing.ready', 0, 0, '2026-01-15T10:00:00.000Z')
                """)
        }
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        store.start(dbPool: pool, tower: nil)
        defer { store.stop() }
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .routeOff)
        XCTAssertEqual(store.phoneCount, .unread, "no tower, no count")
    }

    /// A read that started first but finishes last never overwrites the
    /// newer snapshot.
    @MainActor
    func testAnOlderReadNeverOverwritesANewerOne() async {
        let gate = DispatchSemaphore(value: 0)
        let calls = OSAllocatedUnfairLock(initialState: 0)
        var stale = NotificationSettingsSnapshot.defaults
        stale.pausedMac = true
        let older = stale
        let store = NotificationRoutesStore(read: {
            let call = calls.withLock { count -> Int in
                count += 1
                return count
            }
            if call == 1 {
                gate.wait()
                return (older, [:])
            }
            return (.defaults, [:])
        }, log: { _ in })
        let finished = expectation(description: "the older read finished")
        Thread {
            store.refresh()
            finished.fulfill()
        }.start()
        let started = await settles { calls.withLock { $0 } == 1 }
        XCTAssertTrue(started, "the older read never started")

        store.refresh()
        gate.signal()
        await fulfillment(of: [finished], timeout: 10)

        XCTAssertEqual(store.decision(.agentAsk, .mac, now: noon), NotificationDecision(deliver: true, reason: .ok))
    }

    /// Deviation 3: a `notifications.watch` changed event re-reads the
    /// tables (GRDB observation never sees the daemon's writes).
    @MainActor
    func testWatchChangeRereadsTheTables() async throws {
        let transport = NotificationsTowerTransport()
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        store.start(dbPool: try XCTUnwrap(pool), tower: transport.client())
        defer { store.stop() }
        XCTAssertTrue(store.decision(.briefingReady, .mac, now: noon).deliver)
        let watching = await settles { transport.openWatches == 1 }
        XCTAssertTrue(watching, "the store never opened notifications.watch")
        XCTAssertEqual(transport.watchedCommands, [TowerCommand.notificationsWatch.rawValue])

        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_routes(kind_id, mac, phone, updated_at)
                VALUES ('briefing.ready', 0, 0, '2026-01-15T10:00:00.000Z')
                """)
        }
        transport.changed()

        let noon = noon
        let reread = await settles { store.decision(.briefingReady, .mac, now: noon).reason == .routeOff }
        XCTAssertTrue(reread, "the changed event did not re-read the tables")
    }

    /// Deviation 4: the backstop fills `linkedPhones` from `notifications.get`.
    @MainActor
    func testBackstopReadsLinkedPhones() async throws {
        let transport = NotificationsTowerTransport(linkedPhones: 2)
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        store.start(dbPool: try XCTUnwrap(pool), tower: transport.client())
        defer { store.stop() }

        let filled = await settles { store.phoneCount == .known(2) }
        XCTAssertTrue(filled, "phoneCount = \(store.phoneCount), want 2")
        XCTAssertGreaterThanOrEqual(transport.getCalls, 1)
    }

    /// A count that fails is unknown, never zero (silent-failure M1).
    @MainActor
    func testFailedPhoneCountIsUnknown() async throws {
        let transport = NotificationsTowerTransport(linkedPhones: 2, refuseGet: true)
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        store.start(dbPool: try XCTUnwrap(pool), tower: transport.client())
        defer { store.stop() }

        let unknown = await settles { store.phoneCount == .unknown }
        XCTAssertTrue(unknown, "phoneCount = \(store.phoneCount), want unknown")
    }

    /// An answer without `linked_phones` (the hub's count failed) is
    /// unknown, never zero.
    @MainActor
    func testAbsentLinkedPhonesIsUnknown() async throws {
        let transport = NotificationsTowerTransport(linkedPhones: nil)
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        store.start(dbPool: try XCTUnwrap(pool), tower: transport.client())
        defer { store.stop() }

        let unknown = await settles { store.phoneCount == .unknown }
        XCTAssertTrue(unknown, "phoneCount = \(store.phoneCount), want unknown")
        XCTAssertGreaterThanOrEqual(transport.getCalls, 1)
    }

    /// A changed count tells the watchers; the same count again does not.
    func testPhoneCountChangesYieldOnChangeOnly() async {
        let store = NotificationRoutesStore(read: { (.defaults, [:]) }, log: { _ in })
        let changes = store.phoneCountChanges()
        var iterator = changes.makeAsyncIterator()

        store.setPhoneCount(.known(1))
        store.setPhoneCount(.known(1))
        let first: Void? = await iterator.next()
        XCTAssertNotNil(first)

        store.setPhoneCount(.unknown)
        let second: Void? = await iterator.next()
        XCTAssertNotNil(second)
        XCTAssertEqual(store.phoneCount, .unknown)
    }
}

/// A tower that answers `tower.hello` with this build's version and
/// `notifications.get` with a canned state, and keeps every watch open
/// until the consumer stops; the test pushes `changed` events into them.
private final class NotificationsTowerTransport: TowerTransport, @unchecked Sendable {
    private struct State {
        var getCalls = 0
        var watched: [String] = []
        var watches: [AsyncThrowingStream<ChangedEvent, Error>.Continuation] = []
        var closed = 0
    }

    private let state = OSAllocatedUnfairLock(initialState: State())
    private let linkedPhones: Int?
    private let refuseGet: Bool

    init(linkedPhones: Int? = 0, refuseGet: Bool = false) {
        self.linkedPhones = linkedPhones
        self.refuseGet = refuseGet
    }

    var getCalls: Int { state.withLock { $0.getCalls } }
    var openWatches: Int { state.withLock { $0.watches.count - $0.closed } }
    var watchedCommands: [String] { state.withLock { $0.watched } }

    func client() -> TowerClient {
        TowerClient(transport: self, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
    }

    /// Pushes one `changed` event into every open watch.
    func changed() {
        state.withLock { $0.watches }.forEach { $0.yield(ChangedEvent(id: "w", event: "changed", tables: nil)) }
    }

    func call(_ request: Request) async throws -> Response {
        switch request.command {
        case TowerCommand.towerHello.rawValue:
            return try Self.ok(request, HelloResponse(
                interfaceVersion: InterfaceVersion.current, build: "test", syncPaused: false, noSync: false))
        case TowerCommand.notificationsGet.rawValue:
            state.withLock { $0.getCalls += 1 }
            if refuseGet {
                return Response(id: request.id, status: .refused, refusal: Refusal(code: .unsupported, sentence: "no"))
            }
            let settings = NotificationSettings(pausedMac: false, pausedPhone: false, quietEnabled: false,
                                                quietStartMin: 1320, quietEndMin: 480, phoneMode: "away",
                                                reminderMinutes: 5)
            return try Self.ok(request, NotificationsState(categories: [], kinds: [], settings: settings,
                                                           linkedPhones: linkedPhones, phoneLimitedToAgents: false))
        default:
            return Response(id: request.id, status: .refused, refusal: Refusal(code: .unsupported, sentence: "no"))
        }
    }

    func watch(_ request: Request) -> AsyncThrowingStream<ChangedEvent, Error> {
        let (stream, continuation) = AsyncThrowingStream<ChangedEvent, Error>.makeStream()
        continuation.onTermination = { [weak self] _ in self?.state.withLock { $0.closed += 1 } }
        state.withLock {
            $0.watched.append(request.command)
            $0.watches.append(continuation)
        }
        return stream
    }

    private static func ok(_ request: Request, _ value: some Encodable) throws -> Response {
        Response(id: request.id, status: .ok, result: try RawJSON(data: JSONEncoder().encode(value)))
    }
}
