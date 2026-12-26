import Foundation
import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Board #603: the Go engine (`internal/sqlcipher`) and GRDB on the fork's
/// SQLCipher.swift read and write the same files, keyed and plaintext. The
/// Go half is `internal/sqlcipher/cmd/interop`, built from this checkout once
/// per class. Without a Go toolchain the class skips, except under
/// `WATCHTOWER_REQUIRE_GO=1` (the CI Swift Test job), where it fails.
final class SQLCipherInteropTests: XCTestCase {

    /// The fixed test key x'00…01' (31 zero bytes, then 0x01), the same
    /// literal as `internal/sqlcipher/wt_engine_test.go`. Never a real key.
    static let testKeyHex = String(repeating: "0", count: 62) + "01"

    private var tempDir: URL!
    /// The processes the helper started; tearDown kills and reaps the
    /// groups of those still running.
    private static var live: LiveGroups { GoInteropHelper.live }

    override static func tearDown() {
        live.reapAll()
        GoInteropHelper.removeBuiltHelper()
        super.tearDown()
    }

    override func setUpWithError() throws {
        tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("SQLCipherInteropTests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        Self.live.reapAll()
        if let tempDir { try? FileManager.default.removeItem(at: tempDir) }
    }

    // MARK: - Cases

    /// Go's `versions` equals GRDB's `cipher_version` and `sqlite_version()`.
    func testEnginesReportTheSameVersions() throws {
        try assertVersionsMatch()
    }

    func testKeyedFileRoundTrips() throws {
        try roundTrip(keyHex: Self.testKeyHex)
    }

    func testPlaintextFileRoundTrips() throws {
        try roundTrip(keyHex: nil)
    }

    /// A timed-out process is stopped with its whole group: a child it
    /// started (as `go build` starts compilers) does not outlive it. Driven
    /// by events, not a clock: the script hands over its child's pid through
    /// a FIFO once the child runs, and the child's exit arrives as a kqueue
    /// `NOTE_EXIT` (a zombie waiting for launchd to reap it has exited).
    func testTimeoutReapsTheWholeGroup() throws {
        let fifo = tempDir.appendingPathComponent("child.pid")
        XCTAssertEqual(mkfifo(fifo.path, 0o600), 0, "mkfifo: \(String(cString: strerror(errno)))")
        let process = try GroupProcess.spawn(
            URL(fileURLWithPath: "/bin/sh"), ["-c", "sleep 30 & echo $! > \"$0\"; wait", fifo.path],
            cwd: tempDir, env: ProcessInfo.processInfo.environment,
            stdout: tempDir.appendingPathComponent("out"), stderr: tempDir.appendingPathComponent("err"))
        Self.live.add(process)
        // A throw below must not leave the group running (a no-op once stopped).
        defer {
            process.terminateGroup()
            Self.live.remove(process)
        }
        // Opening the FIFO waits for the script to open it for writing.
        let reader = try FileHandle(forReadingFrom: fifo)
        defer { try? reader.close() }
        let written = try XCTUnwrap(String(bytes: try reader.readToEnd() ?? Data(), encoding: .utf8))
        let child = try XCTUnwrap(pid_t(written.trimmingCharacters(in: .whitespacesAndNewlines)))

        let queue = kqueue()
        XCTAssertGreaterThanOrEqual(queue, 0)
        defer { close(queue) }
        var watch = kevent(
            ident: UInt(child), filter: Int16(EVFILT_PROC), flags: UInt16(EV_ADD | EV_ONESHOT),
            fflags: NOTE_EXIT, data: 0, udata: nil)
        XCTAssertEqual(kevent(queue, &watch, 1, nil, 0, nil), 0, "the grandchild runs until the timeout")
        // `runProcess`'s timeout path, with the timeout already past.
        XCTAssertFalse(process.waitOrTerminateGroup(timeout: 0), "the script still waits for its child")

        // No timeout: the exit event is the wait (a hang is the lane watchdog's).
        var exited = kevent()
        XCTAssertEqual(kevent(queue, nil, 0, &exited, 1, nil), 1, "the grandchild outlived its group")
        XCTAssertEqual(exited.ident, UInt(child))
        XCTAssertNotEqual(exited.fflags & NOTE_EXIT, 0)
    }

    /// Go writes, GRDB searches and writes, Go reads GRDB's table back.
    private func roundTrip(keyHex: String?, file: StaticString = #filePath, line: UInt = #line) throws {
        try assertVersionsMatch()
        let path = tempDir.appendingPathComponent(keyHex == nil ? "plain.db" : "keyed.db").path
        let keyArgs = keyHex.map { ["--key-hex", $0] } ?? []

        let written = try helperJSON(["write", "--path", path] + keyArgs)
        XCTAssertEqual(written["journal_mode"] as? String, "wal", file: file, line: line)
        let keyword = try XCTUnwrap(written["keyword"] as? String, file: file, line: line)

        let header = try Data(contentsOf: URL(fileURLWithPath: path)).prefix(16)
        if keyHex == nil {
            XCTAssertEqual(header, Data("SQLite format 3\0".utf8), "plaintext file", file: file, line: line)
        } else {
            XCTAssertNotEqual(header, Data("SQLite format 3\0".utf8), "keyed file has a plaintext header", file: file, line: line)
        }

        var config = Configuration()
        if let keyHex {
            config.prepareDatabase { db in
                try db.execute(sql: "PRAGMA key = \"x'\(keyHex)'\"")
                try db.execute(sql: "PRAGMA cipher_compatibility = 4")
            }
        }
        do {
            let pool = try DatabasePool(path: path, configuration: config)
            let hits = try pool.read { db in
                try String.fetchAll(db, sql: """
                    SELECT kb_chunks.title FROM kb_fts JOIN kb_chunks ON kb_chunks.id = kb_fts.rowid
                    WHERE kb_fts MATCH ? ORDER BY bm25(kb_fts) LIMIT 5
                    """, arguments: [keyword])
            }
            XCTAssertEqual(hits.count, 5, "FTS5 hits from the Go-written index", file: file, line: line)
            try pool.write { db in
                try db.execute(sql: "CREATE TABLE swift_side (id INTEGER PRIMARY KEY, note TEXT NOT NULL)")
                try db.execute(sql: "INSERT INTO swift_side(note) VALUES ('written by GRDB')")
            }
            try pool.close()
        }

        let read = try helperJSON(["read", "--path", path, "--expect-table", "swift_side"] + keyArgs)
        XCTAssertEqual(read["rows"] as? Int, 1, file: file, line: line)
        XCTAssertEqual(read["integrity"] as? String, "ok", file: file, line: line)
        XCTAssertEqual(read["fts_hits"] as? Int, 200, file: file, line: line)

        if keyHex != nil {
            // Without the key the Go side cannot open the file at all.
            let unkeyed = try runHelper(["read", "--path", path, "--expect-table", "swift_side"])
            XCTAssertNotEqual(unkeyed.status, 0, file: file, line: line)
            XCTAssertTrue(unkeyed.stdout.contains("file is not a database"), unkeyed.stdout, file: file, line: line)
        }
    }

    // MARK: - Helpers

    private func assertVersionsMatch() throws {
        let go = try helperJSON(["versions"])
        let queue = try DatabaseQueue()
        let (cipher, sqlite) = try queue.read { db in
            (try String.fetchOne(db, sql: "PRAGMA cipher_version") ?? "",
             try String.fetchOne(db, sql: "SELECT sqlite_version()") ?? "")
        }
        let goCipher = go["cipher_version"] as? String ?? ""
        let goSQLite = go["sqlite_version"] as? String ?? ""
        guard goCipher == cipher, goSQLite == sqlite else {
            throw GoInteropHelper.Failure(Self.driftMessage(goCipher: goCipher, goSQLite: goSQLite, cipher: cipher, sqlite: sqlite))
        }
    }

    private static func driftMessage(goCipher: String, goSQLite: String, cipher: String, sqlite: String) -> String {
        "engine drift: Go internal/sqlcipher is SQLCipher \(goCipher) / SQLite \(goSQLite), "
            + "Swift GRDB fork is SQLCipher \(cipher) / SQLite \(sqlite). Upgrade both in lockstep "
            + "(docs/features/db-encryption.md, \"Upgrading the engine\")."
    }

    private func helperJSON(_ args: [String]) throws -> [String: Any] {
        try Self.skippingWithoutGo { try GoInteropHelper.json(args, cwd: tempDir) }
    }

    private func runHelper(_ args: [String]) throws -> GoInteropHelper.ProcessResult {
        try Self.skippingWithoutGo { try GoInteropHelper.run(args, cwd: tempDir) }
    }

    /// No Go toolchain skips the case (CI's `WATCHTOWER_REQUIRE_GO=1` fails it instead).
    private static func skippingWithoutGo<T>(_ body: () throws -> T) throws -> T {
        do {
            return try body()
        } catch let unavailable as GoInteropHelper.Unavailable {
            throw XCTSkip(unavailable.description)
        }
    }
}
