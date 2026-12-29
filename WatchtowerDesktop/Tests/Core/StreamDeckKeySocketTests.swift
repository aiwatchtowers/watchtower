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
        path: String? = nil,
        onLog: @escaping @Sendable () -> Void = {},
        check: @escaping @Sendable (Int32) -> StreamDeckPeerRefusal? = { _ in nil }
    ) -> StreamDeckKeySocket {
        let logged = logged
        let listener = StreamDeckKeySocket(path: path ?? self.path, check: check) { line in
            logged.withLock { $0.append(line) }
            onLog()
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

    /// The peer goes away.
    private func leave(_ fd: Int32) {
        fds.removeAll { $0 == fd }
        close(fd)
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

    /// The plugin connects to this path.
    func testTheAppListensWhereThePluginLooks() {
        XCTAssertTrue(
            StreamDeckKeySocket.defaultPath.hasSuffix("/Library/Application Support/Watchtower/deck.sock"),
            StreamDeckKeySocket.defaultPath)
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

    /// The first four connections wait inside `check` until the test lets them go. A later one does not wait.
    private final class HeldChecks: Sendable {
        private struct State {
            var entered = 0
            var released = false
            var early = false
            var open = false
        }

        private let refusal: StreamDeckPeerRefusal?
        private let state = OSAllocatedUnfairLock(initialState: State())
        private let entered = DispatchSemaphore(value: 0)
        private let gate = DispatchSemaphore(value: 0)

        init(refusal: StreamDeckPeerRefusal?) { self.refusal = refusal }

        var count: Int { state.withLock { $0.entered } }
        /// Whether a fifth check ran while all four places were taken.
        var fifthWasEarly: Bool { state.withLock { $0.early } }

        func check() -> StreamDeckPeerRefusal? {
            let mustWait = state.withLock { state in
                state.entered += 1
                if state.entered > 4, !state.released { state.early = true }
                return state.entered <= 4 && !state.open
            }
            entered.signal()
            if mustWait { gate.wait() }
            return refusal
        }

        func waitFor(_ count: Int) { for _ in 0..<count { entered.wait() } }

        func releaseOne() {
            state.withLock { $0.released = true }
            gate.signal()
        }

        /// Nothing waits from here on. Safe to call twice.
        func releaseAll() {
            state.withLock {
                $0.released = true
                $0.open = true
            }
            for _ in 0..<4 { gate.signal() }
        }
    }

    /// Held checks that are let go however the test ends: teardown blocks run before `tearDown` stops the listeners.
    private func heldChecks(refusal: StreamDeckPeerRefusal? = nil) -> HeldChecks {
        let held = HeldChecks(refusal: refusal)
        addTeardownBlock { held.releaseAll() }
        return held
    }

    func testAFifthConnectionAtATimeWaitsAndIsAnswered() throws {
        let held = heldChecks()
        try start(listener { _ in held.check() })
        let four = try (0..<4).map { _ in try connect() }
        held.waitFor(4)
        let fifth = try connect()
        var byte: UInt8 = 0
        let got = recv(fifth, &byte, 1, MSG_DONTWAIT)
        let err = errno
        XCTAssertEqual(got, -1, "a byte or the end came while the listener is full")
        XCTAssertEqual(err, EAGAIN)
        held.releaseOne()
        XCTAssertEqual(readToEnd(fifth), Self.line)
        XCTAssertFalse(held.fifthWasEarly)
        held.releaseAll()
        XCTAssertEqual(four.map(readToEnd), Array(repeating: Self.line, count: 4))
    }

    /// The plugin gives up after a second: a connection it left in the queue is not a refused program.
    func testAPeerThatLeftTheQueueIsNotChecked() throws {
        let held = heldChecks()
        try start(listener { _ in held.check() })
        let four = try (0..<4).map { _ in try connect() }
        held.waitFor(4)
        leave(try connect())
        let next = try connect()
        held.releaseAll()
        XCTAssertEqual(readToEnd(next), Self.line)
        XCTAssertEqual(four.map(readToEnd), Array(repeating: Self.line, count: 4))
        XCTAssertEqual(held.count, 5)
    }

    /// The write to a closed socket must not end the app with SIGPIPE.
    func testAPeerThatLeavesDuringTheCheckEndsNothing() throws {
        let held = heldChecks()
        let told = DispatchSemaphore(value: 0)
        try start(listener(onLog: { told.signal() }, check: { _ in held.check() }))
        let leaving = try connect()
        held.waitFor(1)
        leave(leaving)
        held.releaseAll()
        told.wait()
        XCTAssertEqual(logged.withLock { $0 }, ["Stream Deck: the key was not delivered"])
        XCTAssertEqual(readToEnd(try connect()), Self.line)
    }

    // MARK: - A peer whose check ends with a refusal

    /// The plugin gave up during the check, so its process could not be read: that is not a refused program.
    func testAPeerThatLeftDuringAnUnreadableCheckIsNotARefusal() throws {
        let leaving = heldChecks(refusal: .unreadable)
        let later = heldChecks()
        let calls = OSAllocatedUnfairLock(initialState: 0)
        let listener = listener { _ in
            let call = calls.withLock { count -> Int in
                count += 1
                return count
            }
            return call == 1 ? leaving.check() : later.check()
        }
        let refusals = OSAllocatedUnfairLock(initialState: [StreamDeckPeerRefusal]())
        let finished = DispatchSemaphore(value: 0)
        try listener.start(answer: Data(Self.line.utf8)) { [use = LastUse(finished)] refusal in
            withExtendedLifetime(use) { refusals.withLock { $0.append(refusal) } }
        }
        let peer = try connect()
        leaving.waitFor(1)
        leave(peer)
        leaving.releaseAll()
        // Four more are checked at once only when the first one's place is free, so the stop comes after it.
        for _ in 0..<4 { _ = try connect() }
        later.waitFor(4)
        listener.stop()
        later.releaseAll()
        finished.wait()
        XCTAssertEqual(refusals.withLock { $0 }, [])
        XCTAssertEqual(logged.withLock { $0 }, [])
    }

    /// One connection is inside `check` when `peer` acts; then its check ends with `refusal`, and that is told.
    private func assertTold(
        _ refusal: StreamDeckPeerRefusal, when peer: (Int32) -> Void, line: UInt = #line
    ) throws {
        let held = heldChecks(refusal: refusal)
        let refusals = OSAllocatedUnfairLock(initialState: [StreamDeckPeerRefusal]())
        let told = DispatchSemaphore(value: 0)
        logged.withLock { $0 = [] }
        try listener { _ in held.check() }.start(answer: Data(Self.line.utf8)) { refusal in
            refusals.withLock { $0.append(refusal) }
            told.signal()
        }
        let fd = try connect()
        held.waitFor(1)
        peer(fd)
        held.releaseAll()
        told.wait()
        XCTAssertEqual(refusals.withLock { $0 }, [refusal], line: line)
        XCTAssertEqual(logged.withLock { $0 }, ["Stream Deck: key not given: \(refusal.rawValue)"], line: line)
    }

    func testAPeerThatStaysAndCannotBeReadIsARefusal() throws {
        try assertTold(.unreadable) { _ in }
        // It only ended its own side: it still reads.
        try assertTold(.unreadable) { XCTAssertEqual(shutdown($0, SHUT_WR), 0) }
    }

    func testAProgramThatFailedACheckIsARefusalAlsoWhenItLeft() throws {
        for refusal in [StreamDeckPeerRefusal.notNode, .notStreamDeck, .notPlugin] {
            try assertTold(refusal) { leave($0) }
        }
    }

    // MARK: - A connection whose check runs while its listener ends

    /// Signals when the last closure that holds it is gone: the listener can call nothing after that.
    private final class LastUse: Sendable {
        private let signal: DispatchSemaphore

        init(_ signal: DispatchSemaphore) { self.signal = signal }
        deinit { signal.signal() }
    }

    /// One connection is inside `check` when `end` runs; then its check finishes with `refusal`. The peer gets
    /// no byte, and nothing is logged or told.
    private func assertNothingIsGiven(
        refusal: StreamDeckPeerRefusal?, endedBy end: (StreamDeckKeySocket) throws -> Void, line: UInt = #line
    ) throws {
        let held = heldChecks(refusal: refusal)
        let listener = listener { _ in held.check() }
        let refusals = OSAllocatedUnfairLock(initialState: [StreamDeckPeerRefusal]())
        let finished = DispatchSemaphore(value: 0)
        try listener.start(answer: Data(Self.line.utf8)) { [use = LastUse(finished)] refusal in
            withExtendedLifetime(use) { refusals.withLock { $0.append(refusal) } }
        }
        let peer = try connect()
        held.waitFor(1)
        try end(listener)
        held.releaseAll()
        XCTAssertEqual(readToEnd(peer), "", line: line)
        finished.wait()
        XCTAssertEqual(refusals.withLock { $0 }, [], line: line)
        XCTAssertEqual(logged.withLock { $0 }, [], line: line)
    }

    func testAStopDuringTheCheckGivesNoKey() throws {
        try assertNothingIsGiven(refusal: nil) { $0.stop() }
    }

    func testAStopDuringTheCheckTellsNoRefusal() throws {
        try assertNothingIsGiven(refusal: .notPlugin) { $0.stop() }
    }

    func testASecondStartDuringTheCheckGivesNoOldKey() throws {
        try assertNothingIsGiven(refusal: nil) { try start($0, line: "b\n") }
        XCTAssertEqual(readToEnd(try connect()), "b\n")
    }

    func testASecondStartDuringTheCheckTellsNoRefusal() throws {
        try assertNothingIsGiven(refusal: .notPlugin) { try start($0, line: "b\n") }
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

    func testAPathThatCannotBeBoundThrows() throws {
        try Data().write(to: URL(fileURLWithPath: folder + "/file"))
        XCTAssertThrowsError(try start(listener(path: folder + "/file/deck.sock"))) {
            XCTAssertEqual($0 as? UnixSocket.Failure, .io(ENOTDIR))
        }
    }

    func testAMissingFolderIsMadeForTheOwnerOnly() throws {
        try start(listener(path: folder + "/none/deck.sock"))
        var info = stat()
        XCTAssertEqual(lstat(folder + "/none", &info), 0)
        XCTAssertEqual(info.st_mode & 0o777, 0o700)
        XCTAssertEqual(lstat(folder + "/none/deck.sock", &info), 0)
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
