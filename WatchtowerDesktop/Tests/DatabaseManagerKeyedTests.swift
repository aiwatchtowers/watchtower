import Foundation
import GRDB
import Security
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `DatabaseManager(path:)` on a file Go encrypted (spec §5.1, §5.4, §5.5):
/// the interop helper's `dev-workspace` runs `db.Open` with a dev key store,
/// as an unentitled build does, and the Desktop opens what it wrote. Without
/// a Go toolchain the class skips, except under `WATCHTOWER_REQUIRE_GO=1`.
final class DatabaseManagerKeyedTests: XCTestCase {
    private var directory: URL!
    private var dbPath: String { directory.appendingPathComponent("watchtower.db").path }

    override static func tearDown() {
        GoInteropHelper.live.reapAll()
        GoInteropHelper.removeBuiltHelper()
        super.tearDown()
    }

    override func setUpWithError() throws {
        directory = URL(fileURLWithPath: try TestTempDirectories.make(prefix: "DatabaseManagerKeyedTests-"))
    }

    override func tearDownWithError() throws {
        GoInteropHelper.live.reapAll()
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }

    func testKeyedPoolOpensGoCreatedFile() throws {
        try makeDevWorkspace()

        let manager = try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())
        defer { try? manager.dbPool.close() }
        let (writerCache, tables) = try manager.dbPool.write { db in
            (try Int.fetchOne(db, sql: "PRAGMA cache_size"),
             try Int.fetchOne(db, sql: "SELECT count(*) FROM sqlite_master WHERE name = 'chat_turn_steps'"))
        }
        let readerCache = try manager.dbPool.read { try Int.fetchOne($0, sql: "PRAGMA cache_size") }
        XCTAssertEqual(writerCache, -DatabaseCacheSize.desktopKiB)
        XCTAssertEqual(readerCache, -DatabaseCacheSize.desktopKiB)
        XCTAssertEqual(tables, 1)
    }

    func testWrongKeyIsWrongKey() throws {
        try makeDevWorkspace()
        // Another valid dev key: it loads, and does not open the file.
        try Data(repeating: 0x5a, count: 32).write(to: directory.appendingPathComponent("dbkey.dev"))

        XCTAssertThrowsError(try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .wrongKey)
        }
    }

    /// A file cut short of one page that the workspace's own key does not
    /// open is damaged, never a wrong key (spec §8.1, O15).
    func testTruncatedFileIsDamaged() throws {
        try makeDevWorkspace()
        for suffix in ["-wal", "-shm"] { try? FileManager.default.removeItem(atPath: dbPath + suffix) }
        let handle = try XCTUnwrap(FileHandle(forWritingAtPath: dbPath))
        try handle.truncate(atOffset: 2000)
        try handle.close()

        XCTAssertThrowsError(try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .damaged)
        }
    }

    /// The key runs before `DBLockInstrumentation`'s statements on every
    /// connection: the reader's busy timeout and the writer's traced write
    /// both succeed on the keyed file.
    func testKeyPragmaRunsBeforeInstrumentation() throws {
        try makeDevWorkspace()

        let manager = try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())
        defer { try? manager.dbPool.close() }
        let busy = try manager.dbPool.read { try Int.fetchOne($0, sql: "PRAGMA busy_timeout") }
        XCTAssertEqual(busy, DBLockInstrumentation.busyTimeoutMS)
        try manager.dbPool.write { db in
            try db.execute(sql: "INSERT INTO channels (id, name, type) VALUES ('C1', 'general', 'public')")
        }
        XCTAssertEqual(try manager.dbPool.read { try Int.fetchOne($0, sql: "SELECT count(*) FROM channels") }, 1)
    }

    // MARK: - Helpers

    private func makeDevWorkspace() throws {
        let created: [String: Any]
        do {
            created = try GoInteropHelper.json(["dev-workspace", "--path", dbPath], cwd: directory)
        } catch let unavailable as GoInteropHelper.Unavailable {
            throw XCTSkip(unavailable.description)
        }
        XCTAssertEqual(created["keyed"] as? Bool, true)
        XCTAssertEqual(created["kind"] as? String, "dev")
        XCTAssertEqual(try DatabaseFileState.classify(path: dbPath), .encrypted)
    }

    /// A store for a build without the entitlement: a dev workspace never
    /// asks the Keychain anything.
    private static func unentitledStore() -> DatabaseKeyStore {
        DatabaseKeyStore(keychain: UnentitledKeychain())
    }
}

private struct UnentitledKeychain: DatabaseKeychain {
    func accessGroup() throws -> String { throw DatabaseKeyFailure.notThisBuild }

    func wrapped(account: String, group: String) throws -> Data? {
        XCTFail("a dev workspace reads no Keychain item")
        return nil
    }

    func seKey(tag: String, group: String) throws -> SecKey? {
        XCTFail("a dev workspace reads no Keychain item")
        return nil
    }
}
