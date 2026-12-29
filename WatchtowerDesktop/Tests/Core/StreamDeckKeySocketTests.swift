import Foundation
import os
import XCTest
@testable import WatchtowerCore

/// The socket the Stream Deck plugin reads its signing key from (#3908).
final class StreamDeckKeySocketTests: XCTestCase {
    private static let line = "{\"id\":\"k1\",\"key\":\"abc\"}\n"

    private var folder = ""
    private var path: String { folder + "/deck.sock" }
    private var listeners: [StreamDeckKeySocket] = []
    private var fds: [Int32] = []
    private let logged = OSAllocatedUnfairLock(initialState: [String]())

    override func setUpWithError() throws {
        folder = "/tmp/wt-\(UUID().uuidString)"
        try FileManager.default.createDirectory(atPath: folder, withIntermediateDirectories: false)
    }

    override func tearDownWithError() throws {
        listeners.forEach { $0.stop() }
        listeners = []
        fds.forEach { close($0) }
        fds = []
        try FileManager.default.removeItem(atPath: folder)
    }

    private func listener(
        path: String? = nil, check: @escaping @Sendable (Int32) -> StreamDeckPeerRefusal? = { _ in nil }
    ) -> StreamDeckKeySocket {
        let logged = logged
        let listener = StreamDeckKeySocket(path: path ?? self.path, check: check) { line in
            logged.withLock { $0.append(line) }
        }
        listeners.append(listener)
        return listener
    }

    private func start(_ listener: StreamDeckKeySocket, line: String = StreamDeckKeySocketTests.line) throws {
        try listener.start(answer: Data(line.utf8)) { _ in }
    }

    private func connect() throws -> Int32 {
        let fd = try UnixSocket.connect(path)
        fds.append(fd)
        return fd
    }

    /// Everything the listener sends, up to the end; nil when the read fails.
    private func readToEnd(_ fd: Int32) -> String? {
        var data = Data()
        var buf = [UInt8](repeating: 0, count: 1024)
        while true {
            let n = read(fd, &buf, buf.count)
            if n < 0, errno == EINTR { continue }
            guard n >= 0 else { return nil }
            guard n > 0 else { return String(bytes: data, encoding: .utf8) }
            data.append(contentsOf: buf[0..<n])
        }
    }

    private func mode() throws -> mode_t {
        var info = stat()
        XCTAssertEqual(lstat(path, &info), 0, "errno \(errno)")
        XCTAssertEqual(info.st_mode & S_IFMT, S_IFSOCK)
        return info.st_mode & 0o777
    }

    func testAnAcceptedPeerGetsTheLineAndTheEnd() throws {
        try start(listener())
        XCTAssertEqual(readToEnd(try connect()), Self.line)
        XCTAssertEqual(logged.withLock { $0 }, [])
    }

    func testARefusedPeerGetsNoByte() throws {
        let refusals = OSAllocatedUnfairLock(initialState: [StreamDeckPeerRefusal]())
        let told = DispatchSemaphore(value: 0)
        try listener { _ in .notPlugin }.start(answer: Data(Self.line.utf8)) { refusal in
            refusals.withLock { $0.append(refusal) }
            told.signal()
        }
        XCTAssertEqual(readToEnd(try connect()), "")
        told.wait()
        XCTAssertEqual(refusals.withLock { $0 }, [.notPlugin])
        XCTAssertEqual(logged.withLock { $0 }, ["Stream Deck: key not given: notPlugin"])
    }

    /// The app asks a peer for nothing: one that stays silent and open still gets the line, and the app's end closes.
    func testAnIdlePeerIsClosed() throws {
        try start(listener())
        let idle = try connect()
        var hangup = pollfd(fd: idle, events: Int16(POLLHUP), revents: 0)
        XCTAssertEqual(poll(&hangup, 1, -1), 1)
        XCTAssertNotEqual(hangup.revents & Int16(POLLHUP), 0)
        XCTAssertEqual(readToEnd(idle), Self.line)
    }

    func testAStaleFileDoesNotStopTheListener() throws {
        XCTAssertTrue(FileManager.default.createFile(atPath: path, contents: Data("old".utf8)))
        try start(listener())
        XCTAssertEqual(readToEnd(try connect()), Self.line)
    }

    func testTheSocketFileIsOwnerOnly() throws {
        try start(listener())
        XCTAssertEqual(try mode(), 0o600)
    }

    func testStopRemovesTheFileAndRefusesConnections() throws {
        let listener = listener()
        try start(listener)
        listener.stop()
        XCTAssertFalse(FileManager.default.fileExists(atPath: path))
        XCTAssertThrowsError(try connect()) { XCTAssertEqual($0 as? UnixSocket.Failure, .absent) }
        listener.stop()
    }

    /// Four connections inside a `check` that a test holds. A later connection's check does not wait.
    private final class HeldChecks: Sendable {
        private let checks = OSAllocatedUnfairLock(initialState: (entered: 0, released: false, early: false))
        private let entered = DispatchSemaphore(value: 0)
        private let gate = DispatchSemaphore(value: 0)

        var count: Int { checks.withLock { $0.entered } }
        /// Whether a fifth check ran while all four places were taken.
        var fifthWasEarly: Bool { checks.withLock { $0.early } }

        func check() -> StreamDeckPeerRefusal? {
            let mustWait = checks.withLock { state in
                state.entered += 1
                if state.entered > 4, !state.released { state.early = true }
                return state.entered <= 4
            }
            entered.signal()
            if mustWait { gate.wait() }
            return nil
        }

        func waitForFour() { for _ in 0..<4 { entered.wait() } }

        func release(_ count: Int) {
            checks.withLock { $0.released = true }
            for _ in 0..<count { gate.signal() }
        }
    }

    func testAFifthConnectionAtATimeWaitsAndIsAnswered() throws {
        let held = HeldChecks()
        try start(listener { _ in held.check() })
        let four = try (0..<4).map { _ in try connect() }
        held.waitForFour()
        let fifth = try connect()
        var byte: UInt8 = 0
        let got = recv(fifth, &byte, 1, MSG_DONTWAIT)
        let err = errno
        XCTAssertEqual(got, -1, "a byte or the end came while the listener is full")
        XCTAssertEqual(err, EAGAIN)
        held.release(1)
        XCTAssertEqual(readToEnd(fifth), Self.line)
        XCTAssertFalse(held.fifthWasEarly)
        held.release(3)
        XCTAssertEqual(four.map(readToEnd), Array(repeating: Self.line, count: 4))
    }

    /// The plugin gives up after a second: a connection it left in the queue is not a refused program.
    func testAPeerThatLeftTheQueueIsNotChecked() throws {
        let held = HeldChecks()
        try start(listener { _ in held.check() })
        let four = try (0..<4).map { _ in try connect() }
        held.waitForFour()
        close(try UnixSocket.connect(path))
        let next = try connect()
        held.release(4)
        XCTAssertEqual(readToEnd(next), Self.line)
        XCTAssertEqual(four.map(readToEnd), Array(repeating: Self.line, count: 4))
        XCTAssertEqual(held.count, 5)
    }

    /// The write to a closed socket must not end the app with SIGPIPE.
    func testAPeerThatLeavesDuringTheCheckEndsNothing() throws {
        let held = HeldChecks()
        try start(listener { _ in held.check() })
        let leaving = try (0..<4).map { _ in try UnixSocket.connect(path) }
        held.waitForFour()
        leaving.forEach { close($0) }
        held.release(4)
        XCTAssertEqual(readToEnd(try connect()), Self.line)
    }

    func testASecondListenerTakesThePathFromALiveOne() throws {
        try start(listener(), line: "a\n")
        try start(listener(), line: "b\n")
        XCTAssertEqual(readToEnd(try connect()), "b\n")
    }

    func testStopOfTheOlderListenerKeepsTheNewersFile() throws {
        let older = listener()
        try start(older, line: "a\n")
        try start(listener(), line: "b\n")
        older.stop()
        XCTAssertEqual(try mode(), 0o600)
        XCTAssertEqual(readToEnd(try connect()), "b\n")
    }

    func testAPathThatCannotBeBoundThrows() {
        XCTAssertThrowsError(try start(listener(path: folder + "/none/deck.sock"))) {
            XCTAssertEqual($0 as? UnixSocket.Failure, .io(ENOENT))
        }
    }

    /// `sockaddr_un` would cut a longer path and bind another file.
    func testAPathThatDoesNotFitThrows() {
        let long = folder + "/" + String(repeating: "a", count: 104)
        XCTAssertThrowsError(try start(listener(path: long))) {
            XCTAssertEqual($0 as? UnixSocket.Failure, .pathTooLong)
        }
    }

    func testASecondStartAnswersWithTheNewLine() throws {
        let listener = listener()
        try start(listener, line: "a\n")
        try start(listener, line: "b\n")
        XCTAssertEqual(readToEnd(try connect()), "b\n")
    }
}
