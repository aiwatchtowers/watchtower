import Foundation
import GRDB
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The app's notification wiring (`AppState.startNotificationRoutes` makes
/// this one call): the store reads the database, the importer runs, and the
/// service emits through the tower.
@MainActor
final class NotificationRoutesLauncherTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var suite = ""
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "NotificationRoutesLauncherTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        pool = nil
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    /// The tables Go has written: the import done, `briefing.ready` off on the Mac.
    private func writeImportedTables() throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO notification_settings(id, imported_at, updated_at)
                VALUES (1, '2026-01-15T10:00:00.000Z', '2026-01-15T10:00:00.000Z');
                INSERT INTO notification_routes(kind_id, mac, phone, updated_at)
                VALUES ('briefing.ready', 0, 1, '2026-01-15T10:00:00.000Z');
                """)
        }
    }

    func testStartWiresTheStoreTheImporterAndTheEmitter() async throws {
        try writeImportedTables()
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        defer { store.stop() }
        let center = RecordingNotificationCenter()
        let service = NotificationService(routes: store, center: center, defaults: defaults)
        let tower = FakeScreenTower()
        let launcher = NotificationRoutesLauncher()

        launcher.start(dbPool: try XCTUnwrap(pool), watcher: nil, tower: tower,
                       store: store, service: service, defaults: defaults)

        // The store reads the database.
        XCTAssertEqual(store.decision(.briefingReady, .mac, now: Date()).reason, .routeOff)
        // The importer ran: it found the import done and noted it.
        XCTAssertNotNil(launcher.importer)
        XCTAssertTrue(defaults.bool(forKey: LegacyNotificationImporter.seenKey))
        // The service emits through the tower.
        service.sendBriefingNotification(briefingID: 7, attentionCount: 1)
        let emitted = await settles { tower.calls(.notificationsEmit).count == 1 }
        XCTAssertTrue(emitted, "the notice never reached notifications.emit")
        XCTAssertEqual(center.identifiers, [], "briefing.ready is off on the Mac")
    }

    /// A second start (the database reopened) stops the previous importer
    /// and runs a new one.
    func testSecondStartReplacesTheImporter() throws {
        try writeImportedTables()
        let store = NotificationRoutesStore(read: { throw CancellationError() }, log: { _ in })
        defer { store.stop() }
        let service = NotificationService(routes: store, center: RecordingNotificationCenter(), defaults: defaults)
        let launcher = NotificationRoutesLauncher()
        let pool = try XCTUnwrap(pool)

        launcher.start(dbPool: pool, watcher: nil, tower: FakeScreenTower(), store: store, service: service, defaults: defaults)
        let first = try XCTUnwrap(launcher.importer)
        launcher.start(dbPool: pool, watcher: nil, tower: FakeScreenTower(), store: store, service: service, defaults: defaults)

        XCTAssertFalse(try XCTUnwrap(launcher.importer) === first)
    }
}
