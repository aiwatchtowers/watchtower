import XCTest
@testable import WatchtowerCore

/// Which event logs make a "session_state" agent's session resumable, over a
/// home of the test's own. Go twin: `LocateEvents`
/// (internal/harness/copilot/feed_events.go).
final class SessionStateTranscriptTests: XCTestCase {
    private let id = "00000000-0000-4000-8000-000000000031"
    private let other = "00000000-0000-4000-8000-000000000032"
    private var root: URL!
    private var home: URL { root.appendingPathComponent("home", isDirectory: true) }

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("wt state \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: root)
        super.tearDown()
    }

    @discardableResult
    private func writeLog(_ id: String, under folder: URL) throws -> URL {
        let dir = folder.appendingPathComponent(id, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let log = dir.appendingPathComponent("events.jsonl")
        try Data("{}\n".utf8).write(to: log)
        return log
    }

    private var sessions: URL { home.appendingPathComponent("session-state", isDirectory: true) }

    func testTheHomesLogIsFoundByIDAlone() throws {
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home), "no home folder yet")
        try writeLog(id, under: sessions)
        XCTAssertTrue(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home))
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: other, storedPath: nil, home: home))
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: nil))
    }

    /// The stored path is this session's own log, wherever the home was then.
    func testTheStoredPathMustNameThisSessionsLog() throws {
        let log = try writeLog(id, under: root.appendingPathComponent("earlier home"))
        XCTAssertTrue(SessionStateTranscript.exists(sessionID: id, storedPath: log.path, home: nil))
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: other, storedPath: log.path, home: nil), "another session's")
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: "\(id)/events.jsonl", home: nil), "relative")
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: log.deletingLastPathComponent().path, home: nil))
        try FileManager.default.removeItem(at: log)
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: log.path, home: nil), "deleted meanwhile")
    }

    /// A session created but closed before its first event has a folder and
    /// no log: nothing to resume.
    func testAFolderWithoutARegularLogIsNoTranscript() throws {
        let dir = sessions.appendingPathComponent(id, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home))
        try FileManager.default.createDirectory(at: dir.appendingPathComponent("events.jsonl"), withIntermediateDirectories: true)
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home), "a folder of that name")
    }

    func testLinksAreFollowedOnlyToThisSessionsOwnLog() throws {
        let outside = root.appendingPathComponent("outside", isDirectory: true)
        try writeLog(id, under: outside)
        try writeLog(other, under: sessions)
        let link = sessions.appendingPathComponent(id)
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: sessions.appendingPathComponent(other))
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home), "another session's folder")
        try FileManager.default.removeItem(at: link)
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: outside.appendingPathComponent(id))
        XCTAssertFalse(SessionStateTranscript.exists(sessionID: id, storedPath: nil, home: home), "outside the home")

        // A home that is itself a link is the owner's own arrangement.
        let linkedHome = root.appendingPathComponent("linked home")
        try FileManager.default.createSymbolicLink(at: linkedHome, withDestinationURL: home)
        XCTAssertTrue(SessionStateTranscript.exists(sessionID: other, storedPath: nil, home: linkedHome))
    }

    func testAnInvalidIDIsNeverAPath() throws {
        try writeLog("evil", under: home)
        for bad in ["", "../evil", "evil", id.uppercased() + "/"] {
            XCTAssertFalse(SessionStateTranscript.exists(sessionID: bad, storedPath: nil, home: home), bad)
        }
    }

    func testTheHomeIsTheVariableWhenAbsolute() {
        XCTAssertEqual(SessionStateTranscript.home(environment: ["COPILOT_HOME": "/x/cp"]).path, "/x/cp")
        for env in [[:], ["COPILOT_HOME": ""], ["COPILOT_HOME": "rel"]] {
            XCTAssertEqual(SessionStateTranscript.home(environment: env).path, NSHomeDirectory() + "/.copilot")
        }
    }
}
