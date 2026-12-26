import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// A plaintext `watchtower.db.encrypting` beside a missing or empty
/// `watchtower.db` is the only copy of the data (spec 2026-12-25 D10, F39):
/// the app opens nothing and creates no file, as Go's `db.Open` does.
final class DatabaseManagerOrphanTests: XCTestCase {
    private var directory: URL!
    private var workspace: URL { directory.appendingPathComponent("acme") }
    private var dbPath: String { workspace.appendingPathComponent("watchtower.db").path }

    override func setUpWithError() throws {
        directory = URL(fileURLWithPath: try TestTempDirectories.make(prefix: "DatabaseManagerOrphanTests-"))
        try FileManager.default.createDirectory(at: workspace, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }

    func testMissingDatabaseBesideItsOriginalIsRefused() throws {
        try assertRefused()
    }

    func testEmptyDatabaseBesideItsOriginalIsRefused() throws {
        try Data().write(to: URL(fileURLWithPath: dbPath))
        try assertRefused()
    }

    /// The launch resolves the path first: a missing file beside its original
    /// says so instead of "not found".
    func testResolveNamesTheOriginal() throws {
        try makeOriginal()
        let config = directory.appendingPathComponent("config.yaml").path
        try "active_workspace: acme\n".write(toFile: config, atomically: true, encoding: .utf8)
        XCTAssertThrowsError(try DatabaseManager.resolveDBPath(configPath: config, basePath: directory.path)) { error in
            Self.assertOrphan(error)
        }
    }

    /// A temp that is not plaintext is a leftover copy, not an original.
    func testAnEncryptedLeftoverDoesNotRefuse() throws {
        try Data(repeating: 0x5a, count: 4096).write(to: URL(fileURLWithPath: dbPath + ".encrypting"))
        XCTAssertNoThrow(try DatabaseManager.refuseOrphanOriginal(besideDatabaseAt: dbPath))
    }

    /// Two unencrypted files (D13): only the encryption is refused. The app
    /// opens the database and leaves the other file alone.
    func testAPlaintextTempBesideAPlaintextDatabaseOpens() throws {
        try makeOriginal()
        try FileManager.default.copyItem(atPath: dbPath + ".encrypting", toPath: dbPath)
        let before = try contents()["watchtower.db.encrypting"]
        for _ in 0..<2 {
            let manager = try DatabaseManager(path: dbPath)
            try manager.dbPool.close()
            XCTAssertEqual(try contents()["watchtower.db.encrypting"], before)
        }
    }

    private func assertRefused(line: UInt = #line) throws {
        try makeOriginal()
        let before = try contents()
        for _ in 0..<2 {
            XCTAssertThrowsError(try DatabaseManager(path: dbPath), line: line) { error in
                Self.assertOrphan(error, line: line)
            }
            XCTAssertEqual(try contents(), before, "no file created or changed", line: line)
        }
        // The way out the sentence names.
        try? FileManager.default.removeItem(atPath: dbPath)
        try FileManager.default.moveItem(atPath: dbPath + ".encrypting", toPath: dbPath)
        let manager = try DatabaseManager(path: dbPath)
        try manager.dbPool.close()
    }

    private static func assertOrphan(_ error: any Error, line: UInt = #line) {
        guard case WatchtowerDatabaseError.orphanOriginal("watchtower.db") = error else {
            return XCTFail("expected orphanOriginal, got \(error)", line: line)
        }
        // Go's orphanTempSentence, word for word (cmd/dbkey_errors_test.go).
        XCTAssertEqual(
            error.localizedDescription,
            "Watchtower found watchtower.db.encrypting, an unencrypted copy of its database, "
                + "but watchtower.db is missing or empty, so it changed nothing. "
                + "If you moved watchtower.db, stop Watchtower, then put that same file back, "
                + "with its -wal and -shm if you moved them, not an older copy: "
                + "Watchtower could then delete watchtower.db.encrypting. "
                + "If you do not have it, stop Watchtower, move watchtower.db-wal and watchtower.db-shm out of the folder "
                + "if they are there, then rename watchtower.db.encrypting to watchtower.db.",
            line: line
        )
    }

    private func makeOriginal() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        try pool.writeWithoutTransaction { _ = try $0.checkpoint(.truncate) }
        try pool.close()
        try FileManager.default.copyItem(atPath: path, toPath: dbPath + ".encrypting")
    }

    private func contents() throws -> [String: Data] {
        let names = try FileManager.default.contentsOfDirectory(atPath: workspace.path)
        return try Dictionary(uniqueKeysWithValues: names.map {
            ($0, try Data(contentsOf: workspace.appendingPathComponent($0)))
        })
    }
}
