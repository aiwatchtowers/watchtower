import Darwin
import Foundation
import WatchtowerTestSupport
import XCTest

/// The Stream Deck plugin's helper `watch.jxa`, run for real (spec 2026-12-27
/// Stream Deck bench screens §6). It is here and not beside the plugin's Node
/// tests, because CI runs those on Linux. The script listens for a lock
/// notification of the test's own name, so nothing else on the Mac hears it.
///
/// The tests wait for the script's output and for its end, which closes the
/// output, never for a time.
final class StreamDeckWatchScriptTests: XCTestCase {
    private static let script = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appendingPathComponent("streamdeck/com.watchtower.deck.sdPlugin/bin/watch.jxa")

    private var folder: URL!
    private var notification = ""
    private var process: GroupProcess?
    private var output: Int32 = -1
    private var pending = Data()
    /// The output ended: no process of the group that could write is left.
    private var ended = false

    override func setUpWithError() throws {
        continueAfterFailure = false // no signal to a shell that is already gone
        notification = "com.watchtower.desktop.deck-watch.\(UUID().uuidString)"
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(notification, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    }

    override func tearDown() {
        if let process {
            // The shell of the second test is gone before the script. While
            // the output is open the script lives, so its group id is its own.
            if !ended { _ = killpg(process.pid, SIGKILL) }
            process.terminateGroup()
        }
        if output >= 0 { close(output) }
        if let folder { try? FileManager.default.removeItem(at: folder) }
    }

    func testItPrintsALineForANotification() throws {
        try XCTSkipIf(
            ProcessInfo.processInfo.environment["CI"] != nil,
            "A hosted runner may have no login session that carries distributed notifications; the gate on a Mac runs this test")
        try start("/usr/bin/osascript", ["-l", "JavaScript", Self.script.path, notification])
        // Only now the observers are there: an earlier post would be lost.
        XCTAssertEqual(try line(), "ready")
        DistributedNotificationCenter.default().postNotificationName(
            Notification.Name(notification), object: nil, userInfo: nil, deliverImmediately: true)
        XCTAssertEqual(try line(), "lock")
    }

    func testItEndsWithItsParent() throws {
        // The shell is the script's parent, as the plugin is.
        let shell = try start(
            "/bin/sh", ["-c", #"/usr/bin/osascript -l JavaScript "$0" "$1" & wait"#, Self.script.path, notification])
        XCTAssertEqual(try line(), "ready")
        XCTAssertEqual(kill(shell.pid, SIGKILL), 0)
        XCTAssertNil(try nextLine(), "the script printed after its parent ended")
    }

    // MARK: - Helpers

    /// Starts a program whose output comes through a named pipe: its end is
    /// the end of every process that holds it.
    @discardableResult
    private func start(_ program: String, _ args: [String]) throws -> GroupProcess {
        let pipe = folder.appendingPathComponent("stdout")
        XCTAssertEqual(mkfifo(pipe.path, 0o600), 0)
        // Opened for reading first and without waiting, or the open for
        // writing inside `spawn` would wait for a reader for ever.
        let reader = open(pipe.path, O_RDONLY | O_NONBLOCK | O_CLOEXEC)
        XCTAssertGreaterThanOrEqual(reader, 0)
        output = reader
        let process = try GroupProcess.spawn(
            URL(fileURLWithPath: program), args, cwd: folder, env: ProcessInfo.processInfo.environment,
            stdout: pipe, stderr: folder.appendingPathComponent("stderr"))
        self.process = process
        XCTAssertEqual(fcntl(reader, F_SETFL, 0), 0)
        return process
    }

    /// The next whole line. The end of the output before it fails the test
    /// with what the script wrote to stderr.
    private func line() throws -> String {
        if let line = try nextLine() { return line }
        let errors = try String(contentsOf: folder.appendingPathComponent("stderr"), encoding: .utf8)
        throw Ended(description: "the script ended early: \(errors)")
    }

    /// The next whole line, or nil at the end of the output.
    private func nextLine() throws -> String? {
        while true {
            if let end = pending.firstIndex(of: UInt8(ascii: "\n")) {
                defer { pending = Data(pending[pending.index(after: end)...]) }
                return try XCTUnwrap(String(bytes: pending[..<end], encoding: .utf8))
            }
            // Not `FileHandle.read(upToCount:)`: on a pipe it waits for the
            // whole count, and a line would come only with the end.
            var buffer = [UInt8](repeating: 0, count: 256)
            let count = read(output, &buffer, buffer.count)
            if count < 0, errno == EINTR { continue }
            guard count >= 0 else { throw Ended(description: "read: \(String(cString: strerror(errno)))") }
            guard count > 0 else {
                ended = true
                return nil
            }
            pending.append(contentsOf: buffer[..<count])
        }
    }

    private struct Ended: Error, CustomStringConvertible {
        let description: String
    }
}
