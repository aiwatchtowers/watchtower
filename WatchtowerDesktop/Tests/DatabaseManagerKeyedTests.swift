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
    private var agentlogPath: String { directory.appendingPathComponent("agentlog.db").path }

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
        let otherKey = directory.appendingPathComponent("dbkey.dev")
        try Data(repeating: 0x5a, count: 32).write(to: otherKey)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: otherKey.path)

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

    /// Go's sibling rule (spec §8.1, O15): a page-aligned file the key does
    /// not open is damaged when the same key opens agentlog.db beside it.
    func testSiblingThatOpensMakesItDamaged() throws {
        try makeDevWorkspace()
        try makeDevWorkspace(at: agentlogPath)
        try corruptPageOne(dbPath)
        let sibling = try Data(contentsOf: URL(fileURLWithPath: agentlogPath))

        XCTAssertThrowsError(try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .damaged)
        }
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: agentlogPath)), sibling, "the probe writes nothing")
    }

    /// No sibling: no proof, the wrong-key variant.
    func testMissingSiblingStaysWrongKey() throws {
        try makeDevWorkspace()
        try corruptPageOne(dbPath)

        XCTAssertThrowsError(try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .wrongKey)
        }
    }

    /// A sibling the key does not open either: no proof, the wrong-key
    /// variant.
    func testUnreadableSiblingStaysWrongKey() throws {
        try makeDevWorkspace()
        try makeDevWorkspace(at: agentlogPath)
        try corruptPageOne(dbPath)
        try corruptPageOne(agentlogPath)

        XCTAssertThrowsError(try DatabaseManager(path: dbPath, keyStore: Self.unentitledStore())) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .wrongKey)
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

    /// Overwrites the start of `path`'s first page, keeping its size, and
    /// drops its `-wal`/`-shm`: the key's check of page 1 fails
    /// (`SQLITE_NOTADB`), as with a wrong key.
    private func corruptPageOne(_ path: String) throws {
        for suffix in ["-wal", "-shm"] { try? FileManager.default.removeItem(atPath: path + suffix) }
        let handle = try XCTUnwrap(FileHandle(forWritingAtPath: path))
        try handle.write(contentsOf: Data((0..<1024).map { UInt8(truncatingIfNeeded: $0 &* 7 &+ 3) }))
        try handle.close()
    }

    private func makeDevWorkspace() throws {
        try makeDevWorkspace(at: dbPath)
    }

    /// A dev-keyed database at `path` (the workspace's one dev key).
    private func makeDevWorkspace(at path: String) throws {
        let created: [String: Any]
        do {
            created = try GoInteropHelper.json(["dev-workspace", "--path", path], cwd: directory)
        } catch let unavailable as GoInteropHelper.Unavailable {
            throw XCTSkip(unavailable.description)
        }
        XCTAssertEqual(created["keyed"] as? Bool, true)
        XCTAssertEqual(created["kind"] as? String, "dev")
        XCTAssertEqual(try DatabaseFileState.classify(path: path), .encrypted)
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
