import Foundation
import os
import WatchtowerInterface
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

final class LegacyNotificationImporterTests: XCTestCase {
    private var suite = ""
    private var defaults: UserDefaults!

    /// The database the importer and the store read: what Go has written.
    private let database = OSAllocatedUnfairLock(initialState: NotificationSettingsSnapshot.defaults)

    override func setUpWithError() throws {
        suite = "LegacyNotificationImporterTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        // The old Pause on: while the overlay holds, the Mac answers paused.
        defaults.set(true, forKey: "quietHoursEnabled")
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    private func reader() -> LegacyNotificationImporter.Read {
        let database = database
        return { (database.withLock { $0 }, [:]) }
    }

    private func makeStore() -> NotificationRoutesStore {
        NotificationRoutesStore(read: reader()) { _ in }
    }

    private func macAnswer(_ store: NotificationRoutesStore) -> NotificationReason {
        store.decision(.agentAsk, .mac, now: Date()).reason
    }

    private func markImportedCalls(_ tower: FakeScreenTower) -> Int {
        tower.calls(.notificationsSetSettings).filter { $0.params["mark_imported"] != nil }.count
    }

    /// Go's write landing: `mark_imported` stamps `imported_at`.
    private func landWrites(_ tower: FakeScreenTower) {
        let database = database
        tower.onOK = { _, params in
            if params["mark_imported"] != nil {
                database.withLock { $0.importedAt = Date() }
            }
        }
    }

    func testFirstRunFailsALaterAttemptSucceedsAndClearsTheOverlay() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        landWrites(tower)
        tower.next(.notificationsSetSettings, .failed("Watchtower isn't running."))
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults,
            firstDelay: .milliseconds(10), maxDelay: .milliseconds(20), read: reader())

        let loop = try XCTUnwrap(importer.start())
        await loop.value

        XCTAssertTrue(importer.isDone)
        XCTAssertEqual(markImportedCalls(tower), 1)
        XCTAssertEqual(tower.calls(.notificationsSetSettings).count, 3, "the failed write, then the whole import")
        XCTAssertEqual(macAnswer(store), .ok, "the overlay is cleared; the database is not paused")

        await importer.attempt()
        XCTAssertEqual(tower.calls.count, 3, "no write once the import is done")
    }

    func testOverlayHoldsUntilTheImportLands() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        tower.always(.notificationsSetSettings, .failed("Watchtower isn't running."))
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults,
            firstDelay: .seconds(60), read: reader())

        XCTAssertNotNil(importer.start())
        XCTAssertEqual(macAnswer(store), .paused, "the old Pause holds before the import")
        await importer.attempt()
        XCTAssertFalse(importer.isDone)
        XCTAssertEqual(macAnswer(store), .paused, "a failed attempt keeps the overlay")
        XCTAssertEqual(markImportedCalls(tower), 0)
        importer.stop()
    }

    func testImportedElsewhereClearsTheOverlayWithoutWriting() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        tower.always(.notificationsSetSettings, .failed("Watchtower isn't running."))
        let database = database
        let reads = OSAllocatedUnfairLock(initialState: 0)
        // Read 1 is start's, read 2 the first attempt's; by read 3 another
        // writer has stamped imported_at.
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, firstDelay: .milliseconds(10)
        ) {
            let count = reads.withLock { $0 += 1; return $0 }
            if count >= 3 { database.withLock { $0.importedAt = Date() } }
            return (database.withLock { $0 }, [:])
        }

        let loop = try XCTUnwrap(importer.start())
        XCTAssertEqual(macAnswer(store), .paused)
        await loop.value

        XCTAssertTrue(importer.isDone)
        XCTAssertEqual(macAnswer(store), .ok, "the overlay is cleared")
        XCTAssertEqual(tower.calls.count, 1, "only the first attempt's failed write")
        XCTAssertEqual(markImportedCalls(tower), 0)
        await importer.attempt()
        XCTAssertEqual(tower.calls.count, 1, "no further runs")
    }

    func testAttemptsNeverOverlap() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        let database = database
        tower.onOK = { _, params in
            try? await Task.sleep(for: .milliseconds(50))
            if params["mark_imported"] != nil { database.withLock { $0.importedAt = Date() } }
        }
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults,
            firstDelay: .seconds(60), read: reader())

        // The loop's first attempt and two more fire together; whichever
        // claims first runs the import, the others return at once. A loop
        // attempt that found another running waits out its delay, so the
        // loop is stopped rather than awaited.
        let loop = try XCTUnwrap(importer.start())
        async let first: Void = importer.attempt()
        async let second: Void = importer.attempt()
        _ = await (first, second)
        await importer.attempt()
        importer.stop()
        await loop.value

        XCTAssertTrue(importer.isDone)
        XCTAssertEqual(markImportedCalls(tower), 1)
        XCTAssertEqual(tower.calls(.notificationsSetSettings).count, 2, "one import: settings, then mark_imported")
    }

    /// A failed first read sets the overlay from the old keys at once and
    /// writes nothing; the import lands in the session once a read succeeds.
    func testFirstReadFailsThenSucceedsOverlayAtOnceImportLandsInSession() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        landWrites(tower)
        struct Unreadable: Error {}
        let database = database
        let reads = OSAllocatedUnfairLock(initialState: 0)
        // Reads 1 (start's) and 2 (the first attempt's) fail.
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults,
            firstDelay: .milliseconds(10), maxDelay: .milliseconds(20)
        ) {
            let count = reads.withLock { $0 += 1; return $0 }
            if count <= 2 { throw Unreadable() }
            return (database.withLock { $0 }, [:])
        }

        let loop = try XCTUnwrap(importer.start(), "a failed first read still starts the attempts")
        XCTAssertFalse(defaults.bool(forKey: LegacyNotificationImporter.seenKey), "this Mac never saw the import")
        XCTAssertEqual(macAnswer(store), .paused, "the old Pause holds at once")
        await loop.value

        XCTAssertTrue(importer.isDone)
        XCTAssertGreaterThanOrEqual(reads.withLock { $0 }, 3)
        XCTAssertEqual(markImportedCalls(tower), 1, "the import landed in the session")
        XCTAssertEqual(tower.calls(.notificationsSetSettings).count, 2, "nothing written before a good read")
        XCTAssertEqual(macAnswer(store), .ok, "the overlay is cleared")
    }

    /// This Mac has seen the import done: a failed first read sets no
    /// overlay, so an owner who un-paused after the import is never silenced
    /// by the old keys.
    func testSeenImportAndFailedFirstReadSetsNoOverlay() async throws {
        defaults.set(true, forKey: LegacyNotificationImporter.seenKey)
        database.withLock { $0.importedAt = Date() }
        let store = makeStore()
        let tower = FakeScreenTower()
        struct Unreadable: Error {}
        let database = database
        let reads = OSAllocatedUnfairLock(initialState: 0)
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, firstDelay: .milliseconds(10)
        ) {
            let count = reads.withLock { $0 += 1; return $0 }
            if count == 1 { throw Unreadable() }
            return (database.withLock { $0 }, [:])
        }

        let loop = try XCTUnwrap(importer.start())
        XCTAssertEqual(macAnswer(store), .ok, "catalog defaults, not the old Pause")
        await loop.value
        XCTAssertTrue(importer.isDone)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    /// Rule §9: a failed read is logged, once per run of failures; a good
    /// read starts a new run.
    func testFailedReadsAreLoggedOncePerRun() async {
        let store = makeStore()
        let tower = FakeScreenTower()
        tower.always(.notificationsSetSettings, .failed("Watchtower isn't running."))
        struct Unreadable: Error {}
        let database = database
        let reads = OSAllocatedUnfairLock(initialState: 0)
        let lines = OSAllocatedUnfairLock(initialState: [String]())
        // Reads 1, 2, 4 and 5 fail; read 3 succeeds (its import write fails).
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults,
            log: { line in lines.withLock { $0.append(line) } },
            read: {
                let count = reads.withLock { $0 += 1; return $0 }
                if count != 3 { throw Unreadable() }
                return (database.withLock { $0 }, [:])
            }
        )

        await importer.attempt()
        await importer.attempt()
        XCTAssertEqual(lines.withLock { $0.count }, 1, "the second failure in a row is not logged")
        await importer.attempt()
        await importer.attempt()
        await importer.attempt()

        XCTAssertEqual(reads.withLock { $0 }, 5)
        XCTAssertEqual(lines.withLock { $0.count }, 2, "a good read starts a new run")
        XCTAssertTrue(lines.withLock { $0 }.allSatisfy { $0.contains("unreadable") })
        XCTAssertFalse(importer.isDone)
    }

    /// NOTIFY-03: the import landed but the store's re-read failed, so the
    /// store would decide with rules older than the import; the overlay
    /// holds until a re-read succeeds, and the import is not sent again.
    func testOverlayHoldsWhenTheRefreshAfterTheImportFails() async {
        let database = database
        let storeReadable = OSAllocatedUnfairLock(initialState: false)
        struct Unreadable: Error {}
        let store = NotificationRoutesStore(read: {
            guard storeReadable.withLock({ $0 }) else { throw Unreadable() }
            return (database.withLock { $0 }, [:])
        }, log: { _ in })
        let tower = FakeScreenTower()
        landWrites(tower)
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, firstDelay: .seconds(60), read: reader())

        // What `start` sets; the attempts are driven by hand.
        store.setOverlay(LegacyNotificationImport.overlay(defaults))
        await importer.attempt()

        XCTAssertEqual(markImportedCalls(tower), 1, "the import landed")
        XCTAssertFalse(importer.isDone)
        XCTAssertEqual(macAnswer(store), .paused, "the overlay holds while the store cannot read")

        storeReadable.withLock { $0 = true }
        await importer.attempt()

        XCTAssertTrue(importer.isDone)
        XCTAssertEqual(macAnswer(store), .ok, "the overlay is cleared after a good read")
        XCTAssertEqual(markImportedCalls(tower), 1, "the import is not sent again")
    }

    func testSuccessfulImportSetsTheSeenFlag() async throws {
        let store = makeStore()
        let tower = FakeScreenTower()
        landWrites(tower)
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, firstDelay: .milliseconds(10), read: reader())
        XCTAssertFalse(defaults.bool(forKey: LegacyNotificationImporter.seenKey))

        let loop = try XCTUnwrap(importer.start())
        await loop.value

        XCTAssertEqual(markImportedCalls(tower), 1)
        XCTAssertTrue(defaults.bool(forKey: LegacyNotificationImporter.seenKey))
        XCTAssertEqual(LegacyNotificationImporter.seenKey, "notifications.legacyImportSeen")
    }

    func testAlreadyImportedSetsTheSeenFlag() {
        database.withLock { $0.importedAt = Date() }
        let importer = LegacyNotificationImporter(
            store: makeStore(), tower: FakeScreenTower(), defaults: defaults, read: reader())
        XCTAssertNil(importer.start())
        XCTAssertTrue(defaults.bool(forKey: LegacyNotificationImporter.seenKey))
    }

    /// A failed first read over a database already imported, on a Mac that
    /// has not seen it (the flag absent): the overlay holds until the first
    /// good read, which clears it without a write.
    func testFirstReadFailsOverAnImportedDatabaseWritesNothing() async throws {
        database.withLock { $0.importedAt = Date() }
        let store = makeStore()
        let tower = FakeScreenTower()
        struct Unreadable: Error {}
        let database = database
        let reads = OSAllocatedUnfairLock(initialState: 0)
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, firstDelay: .milliseconds(10)
        ) {
            let count = reads.withLock { $0 += 1; return $0 }
            if count == 1 { throw Unreadable() }
            return (database.withLock { $0 }, [:])
        }

        let loop = try XCTUnwrap(importer.start())
        await loop.value

        XCTAssertTrue(importer.isDone)
        XCTAssertTrue(tower.calls.isEmpty)
        XCTAssertEqual(macAnswer(store), .ok, "the overlay is cleared")
    }

    func testAlreadyImportedStartsNothing() {
        database.withLock { $0.importedAt = Date() }
        let store = makeStore()
        let tower = FakeScreenTower()
        let importer = LegacyNotificationImporter(
            store: store, tower: tower, defaults: defaults, read: reader())
        XCTAssertNil(importer.start())
        XCTAssertTrue(importer.isDone)
        XCTAssertEqual(macAnswer(store), .ok, "no overlay")
        XCTAssertTrue(tower.calls.isEmpty)
    }
}
