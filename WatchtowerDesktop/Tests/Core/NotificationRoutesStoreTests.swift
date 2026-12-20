import Foundation
import GRDB
import os
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

final class NotificationRoutesStoreTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        pool = nil
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    /// Noon on a fixed day, outside the default quiet window.
    private var noon: Date {
        Calendar.current.date(from: DateComponents(year: 2026, month: 1, day: 15, hour: 12)) ?? Date()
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
        var dbSettings = NotificationSettingsSnapshot.defaults
        dbSettings.reminderMinutes = 10
        let stored = dbSettings
        let store = NotificationRoutesStore(read: { (stored, [:]) }, log: { _ in })
        store.refresh()
        XCTAssertTrue(store.decision(.briefingReady, .mac, now: noon).deliver)

        var overlaySettings = NotificationSettingsSnapshot.defaults
        overlaySettings.reminderMinutes = 30
        store.setOverlay((overlaySettings, ["briefing.ready": NotificationRoute(mac: false, phone: false)]))
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .routeOff)
        XCTAssertEqual(store.reminderMinutes, 30)

        store.refresh()
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: noon).reason, .routeOff, "a refresh keeps the overlay")

        store.setOverlay(nil)
        XCTAssertTrue(store.decision(.briefingReady, .mac, now: noon).deliver)
        XCTAssertEqual(store.reminderMinutes, 10)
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
        XCTAssertEqual(store.linkedPhones, 0)
    }
}
