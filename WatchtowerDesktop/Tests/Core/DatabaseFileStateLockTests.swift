import Foundation
import GRDB
import Security
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Reading a database file's header must not drop the SQLite locks this
/// process holds on it: closing any descriptor on a file drops every POSIX
/// lock the process holds on that file, the SHARED lock of a GRDB WAL
/// connection included. The Swift side of Go's `internal/dbfile`
/// `lock_unix_test.go`.
final class DatabaseFileStateLockTests: XCTestCase {
    private var directory: URL!
    private var dbPath: String { directory.appendingPathComponent("watchtower.db").path }

    override func setUpWithError() throws {
        directory = URL(fileURLWithPath: try TestTempDirectories.make(prefix: "DatabaseFileStateLockTests-"))
    }

    override func tearDownWithError() throws {
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }

    /// A WAL pool on the scratch database with its writer and a reader open,
    /// so the process holds SQLite's SHARED lock on the file.
    private func openPool(at path: String) throws -> DatabasePool {
        var config = Configuration()
        config.prepareDatabase { db in try db.execute(sql: "PRAGMA journal_mode = WAL") }
        let pool = try DatabasePool(path: path, configuration: config)
        try pool.write { try $0.execute(sql: "CREATE TABLE IF NOT EXISTS t (x INTEGER); INSERT INTO t VALUES (1)") }
        _ = try pool.read { try Int.fetchOne($0, sql: "SELECT count(*) FROM t") }
        return pool
    }

    /// Settings → System → Database reads the status while the app's pool is
    /// open; another process must still be refused the file exclusively.
    func testStatusKeepsThePoolsLocks() throws {
        let pool = try openPool(at: dbPath)
        defer { try? pool.close() }
        XCTAssertEqual(try Self.exclusiveProbe(dbPath), .busy, "the pool holds no lock to keep")

        let store = DatabaseKeyStore(keychain: NoKeychain())
        for _ in 0..<3 {
            XCTAssertEqual(store.status(forDatabaseAt: dbPath).kind, .plaintext)
            XCTAssertNil(try store.key(forDatabaseAt: dbPath))
            XCTAssertFalse(DatabaseKeyStore.encryptionSwapped(besideDatabaseAt: dbPath))
        }

        XCTAssertEqual(try Self.exclusiveProbe(dbPath), .busy, "reading the header dropped the pool's lock")
    }

    /// The swapped check reads `<file>.encrypting` too: a database this
    /// process classified, renamed to that temp name, keeps its lock.
    func testTransientReadOfAKeptFileKeepsItsLocks() throws {
        let pool = try openPool(at: dbPath)
        defer { try? pool.close() }
        XCTAssertEqual(try DatabaseFileState.classify(path: dbPath), .plaintext)
        let temp = dbPath + ".encrypting"
        try FileManager.default.moveItem(atPath: dbPath, toPath: temp)

        let before = DatabaseFileState.heldDescriptorCount
        for _ in 0..<3 {
            XCTAssertEqual(try DatabaseFileState.classifyTransient(path: temp), .plaintext)
        }
        XCTAssertEqual(DatabaseFileState.heldDescriptorCount, before)
        XCTAssertEqual(try Self.exclusiveProbe(temp), .busy, "the transient read dropped the pool's lock")
    }

    /// Repeated reads keep one descriptor per file; a missing file keeps none.
    func testHeldDescriptorsAreBounded() throws {
        let paths = try (0..<3).map { index -> String in
            let path = directory.appendingPathComponent("db\(index)").path
            try Data("SQLite format 3\u{0}".utf8).write(to: URL(fileURLWithPath: path))
            return path
        }
        let missing = directory.appendingPathComponent("missing.db").path
        let before = DatabaseFileState.heldDescriptorCount
        for _ in 0..<20 {
            for path in paths + [missing] { _ = try DatabaseFileState.classify(path: path) }
        }
        XCTAssertEqual(DatabaseFileState.heldDescriptorCount - before, paths.count)
        XCTAssertFalse(FileManager.default.fileExists(atPath: missing))
    }

    /// Temps and copies read transiently keep no descriptor, so a removed
    /// one frees its space.
    func testTransientKeepsNoDescriptor() throws {
        let before = DatabaseFileState.heldDescriptorCount
        for index in 0..<10 {
            let path = directory.appendingPathComponent("copy\(index).db").path
            try Data("SQLite format 3\u{0}".utf8).write(to: URL(fileURLWithPath: path))
            XCTAssertEqual(try DatabaseFileState.classifyTransient(path: path), .plaintext)
            try FileManager.default.removeItem(atPath: path)
        }
        XCTAssertEqual(DatabaseFileState.heldDescriptorCount, before)
    }

    /// A new file renamed over the path is read from its own bytes.
    func testSwappedInodeIsReadAfresh() throws {
        let header = Data("SQLite format 3\u{0}".utf8)
        try header.write(to: URL(fileURLWithPath: dbPath))
        XCTAssertEqual(try DatabaseFileState.classify(path: dbPath), .plaintext)
        let next = dbPath + ".next"
        try Data(repeating: 0xA5, count: 32).write(to: URL(fileURLWithPath: next))
        XCTAssertEqual(rename(next, dbPath), 0)
        XCTAssertEqual(try DatabaseFileState.classify(path: dbPath), .encrypted)
        try FileManager.default.removeItem(atPath: dbPath)
        XCTAssertEqual(try DatabaseFileState.classify(path: dbPath), .absent)
    }

    // MARK: - The child process

    enum ProbeResult: Equatable { case busy, locked }

    /// Asks `/usr/bin/sqlite3` in a child process to take the file
    /// exclusively (`locking_mode=EXCLUSIVE`, whose first read of a WAL
    /// database takes the file's EXCLUSIVE lock, as `db encrypt`'s proof
    /// that no one holds it does): `.busy` when it is refused. The child is
    /// killed and reaped on a timeout.
    private static func exclusiveProbe(_ path: String) throws -> ProbeResult {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/sqlite3")
        process.arguments = [path, "PRAGMA locking_mode = EXCLUSIVE; SELECT count(*) FROM sqlite_master;"]
        process.standardInput = FileHandle.nullDevice
        let output = Pipe()
        process.standardOutput = output
        process.standardError = output
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        try process.run()
        if exited.wait(timeout: .now() + 30) == .timedOut {
            kill(process.processIdentifier, SIGKILL)
            process.waitUntilExit()
            throw NSError(domain: "probe", code: -1, userInfo: [NSLocalizedDescriptionKey: "sqlite3 probe did not finish in 30 s"])
        }
        let text = String(bytes: output.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
        if process.terminationStatus == 0 { return .locked }
        guard text.contains("database is locked") else {
            throw NSError(domain: "probe", code: Int(process.terminationStatus),
                          userInfo: [NSLocalizedDescriptionKey: "sqlite3: \(text)"])
        }
        return .busy
    }
}

/// A plaintext database never reaches the Keychain; any call fails the test.
private struct NoKeychain: DatabaseKeychain {
    func accessGroup() throws -> String { throw CancellationError() }
    func wrapped(account: String, group: String) throws -> Data? { throw CancellationError() }
    func seKey(tag: String, group: String) throws -> SecKey? { throw CancellationError() }
}
