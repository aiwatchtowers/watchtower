import XCTest
import WatchtowerTestSupport
@testable import WatchtowerCore

/// The Tune chat's turn lock probe: Go's `fsutil.ProbeLockFile` rule
/// (`TestProbeLockFile_*`) and `chatstore.TurnLockPathFor`'s path, on the
/// Swift side (spec 2026-11-28, "The turn lock").
final class ChatTurnLockProbeTests: XCTestCase {
    private var folder: URL!

    override func setUpWithError() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("turnlock-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: folder)
    }

    private func dbFile(in dir: URL) throws -> String {
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let path = dir.appendingPathComponent("watchtower.db").path
        XCTAssertTrue(FileManager.default.createFile(atPath: path, contents: Data()))
        return path
    }

    /// The real folder of `path`, as `realpath` names it (`/var` → `/private/var`).
    private func real(_ path: String) -> String {
        guard let resolved = realpath(path, nil) else { return path }
        defer { free(resolved) }
        return String(cString: resolved)
    }

    func testMissingFileIsFreeAndCreatesNothing() throws {
        let db = try dbFile(in: folder)
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7), "no chat_turns folder: free")
        let turns = folder.appendingPathComponent(ChatTurnLockProbe.folderName)
        XCTAssertFalse(FileManager.default.fileExists(atPath: turns.path), "the probe creates no folder")
        try FileManager.default.createDirectory(at: turns, withIntermediateDirectories: true)
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7), "no lock file: free")
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: turns.path), [], "the probe creates no file")
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: folder.appendingPathComponent("gone.db").path,
                                                    conversationID: 7), "no database file: free")
    }

    func testHeldIsRunning() throws {
        let db = try dbFile(in: folder)
        let lock = try TestTurnLock(dbPath: db, conversationID: 7)
        XCTAssertEqual(lock.path, real(folder.path) + "/chat_turns/7.lock")
        XCTAssertTrue(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7))
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 8), "another conversation is free")
        lock.release()
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7), "the holder went: free")
    }

    /// A probe that got the lock lets it go at once: a turn can take it next.
    func testFreeIsReleasedAtOnce() throws {
        let db = try dbFile(in: folder)
        try TestTurnLock(dbPath: db, conversationID: 7).release()
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7))
        XCTAssertFalse(try ChatTurnLockProbe.isHeld(dbPath: db, conversationID: 7))
        XCTAssertNoThrow(try TestTurnLock(dbPath: db, conversationID: 7), "the probe left the lock free")
    }

    /// A database reached through a symlinked file names the lock beside the
    /// real file, as Go's `TurnLockPathFor` does.
    func testSymlinkedDatabaseFileNamesTheRealFolder() throws {
        let realDir = folder.appendingPathComponent("real")
        let db = try dbFile(in: realDir)
        let linkDir = folder.appendingPathComponent("link")
        try FileManager.default.createDirectory(at: linkDir, withIntermediateDirectories: true)
        let link = linkDir.appendingPathComponent("watchtower.db").path
        try FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: db)

        XCTAssertEqual(try ChatTurnLockProbe.lockPath(dbPath: link, conversationID: 3),
                       real(realDir.path) + "/chat_turns/3.lock")
        let lock = try TestTurnLock(dbPath: db, conversationID: 3)
        XCTAssertTrue(try ChatTurnLockProbe.isHeld(dbPath: link, conversationID: 3), "the link sees the real lock")
        XCTAssertFalse(FileManager.default.fileExists(atPath: linkDir.appendingPathComponent("chat_turns").path),
                       "nothing beside the symlink")
        lock.release()
    }
}
