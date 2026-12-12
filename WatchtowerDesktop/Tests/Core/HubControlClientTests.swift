import Darwin
import Foundation
import XCTest
@testable import WatchtowerCore

/// A stand-in for the Go hub's control socket: a unix listener in a temp
/// dir whose `answer` turns each request line into the lines sent back. A
/// connection whose request is `desktop_watch` stays open and gets every
/// line passed to `push` afterwards.
///
/// Descriptor numbers are reused as soon as they are closed, so no thread
/// ever touches a number another thread may have closed: the accept thread
/// alone closes the listener (woken through a pipe, `stop` waits for it),
/// and a connection is shut down, written to or closed only under `lock`
/// while it is still listed (a stopped server's accept loop once took the
/// next test's connection on a reused listener number and closed it).
final class FakeHubSocket: @unchecked Sendable {
    let path: String
    private let dir: String
    private let fd: Int32
    private let wake: (read: Int32, write: Int32)
    private let acceptDone = DispatchSemaphore(value: 0)
    private let lock = NSLock()
    private var requests: [[String: Any]] = []
    private var watchers: [Int32] = []
    private var open: [Int32] = []
    private var stopped = false
    private var closedConnections = 0
    /// Waits on (watchers, closed connections), woken by each change.
    private var waiters: [(due: (Int, Int) -> Bool, continuation: CheckedContinuation<Void, Never>)] = []
    var answer: @Sendable ([String: Any]) -> [String] = { _ in [#"{"ok":true}"#] }

    init() throws {
        // A short name: sockaddr_un holds 104 bytes.
        dir = (NSTemporaryDirectory() as NSString).appendingPathComponent("wthc-\(UUID().uuidString.prefix(8))")
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        path = dir + "/hub.sock"
        let listener = socket(AF_UNIX, SOCK_STREAM, 0)
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(path.utf8)
        withUnsafeMutableBytes(of: &addr.sun_path) { raw in for (i, b) in bytes.enumerated() { raw[i] = b } }
        let bound = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(listener, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        guard bound == 0, listen(listener, 8) == 0 else { throw HubControlError.io(errno) }
        var pipeFDs: [Int32] = [0, 0]
        guard pipe(&pipeFDs) == 0 else { throw HubControlError.io(errno) }
        fd = listener
        wake = (pipeFDs[0], pipeFDs[1])
        Thread.detachNewThread { [self] in acceptAll() }
    }

    var received: [[String: Any]] { lock.withLock { requests } }
    var watcherCount: Int { lock.withLock { watchers.count } }
    /// Connections the client closed (its side hung up).
    var closedCount: Int { lock.withLock { closedConnections } }

    /// Returns once `count` watches are registered.
    func untilWatchers(_ count: Int) async { await until { watchers, _ in watchers >= count } }

    /// Returns once the client closed `count` connections.
    func untilClosed(_ count: Int) async { await until { _, closed in closed >= count } }

    private func until(_ due: @escaping (Int, Int) -> Bool) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now: Bool = lock.withLock {
                if due(watchers.count, closedConnections) { return true }
                waiters.append((due, continuation))
                return false
            }
            if now { continuation.resume() }
        }
    }

    /// The waiters whose condition now holds, taken off; call under `lock`.
    private func dueWaiters() -> [CheckedContinuation<Void, Never>] {
        let due = waiters.filter { $0.due(watchers.count, closedConnections) }
        waiters.removeAll { $0.due(watchers.count, closedConnections) }
        return due.map(\.continuation)
    }

    func push(_ line: String) {
        lock.withLock { watchers.forEach { Self.send($0, line) } }
    }

    /// Shuts every open connection down (the hub went away) but keeps
    /// listening; each serving thread then closes its own.
    func dropConnections() {
        lock.withLock {
            open.forEach { Darwin.shutdown($0, SHUT_RDWR) }
            open = []
            watchers = []
        }
    }

    /// Stops listening and returns once the accept thread closed the
    /// listener, so its number cannot reach the next test's socket.
    func stop() {
        lock.withLock { stopped = true }
        dropConnections()
        _ = Darwin.write(wake.write, [UInt8(1)], 1)
        acceptDone.wait()
        close(wake.write)
        unlink(path)
        try? FileManager.default.removeItem(atPath: dir)
    }

    private func acceptAll() {
        defer {
            close(fd)
            close(wake.read)
            acceptDone.signal()
        }
        while true {
            var fds = [pollfd(fd: fd, events: Int16(POLLIN), revents: 0),
                       pollfd(fd: wake.read, events: Int16(POLLIN), revents: 0)]
            guard poll(&fds, 2, -1) >= 0 || errno == EINTR else { return }
            if fds[1].revents != 0 || lock.withLock({ stopped }) { return }
            guard fds[0].revents != 0 else { continue }
            let c = accept(fd, nil, nil)
            guard c >= 0 else { continue }
            let kept = lock.withLock { () -> Bool in
                guard !stopped else { return false }
                open.append(c)
                return true
            }
            guard kept else {
                close(c)
                return
            }
            Thread.detachNewThread { [self] in serve(c) }
        }
    }

    private func serve(_ c: Int32) {
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 4096)
        while true {
            let n = read(c, &chunk, chunk.count)
            guard n > 0 else {
                let woken = lock.withLock {
                    closedConnections += 1
                    open.removeAll { $0 == c }
                    watchers.removeAll { $0 == c }
                    close(c)
                    return dueWaiters()
                }
                woken.forEach { $0.resume() }
                return
            }
            buffer.append(contentsOf: chunk[0..<n])
            while let end = buffer.firstIndex(of: UInt8(ascii: "\n")) {
                let line = Data(buffer[buffer.startIndex..<end])
                buffer = Data(buffer[buffer.index(after: end)...])
                guard let request = try? JSONSerialization.jsonObject(with: line) as? [String: Any] else { continue }
                lock.withLock { requests.append(request) }
                let lines = answer(request)
                let woken = lock.withLock {
                    for out in lines { Self.send(c, out) }
                    if request["op"] as? String == "desktop_watch" { watchers.append(c) }
                    return dueWaiters()
                }
                woken.forEach { $0.resume() }
            }
        }
    }

    private static func send(_ c: Int32, _ line: String) {
        let data = Array((line + "\n").utf8)
        _ = data.withUnsafeBufferPointer { Darwin.write(c, $0.baseAddress, $0.count) }
    }
}

final class HubControlClientTests: XCTestCase {
    private var server: FakeHubSocket!

    override func setUpWithError() throws {
        signal(SIGPIPE, SIG_IGN)
        server = try FakeHubSocket()
    }

    override func tearDown() {
        server.stop()
        super.tearDown()
    }

    func testDecodesPinnedStatusKeys() throws {
        let json = """
            {"state":"running","reason":"","hub_id":"hub-acme","relay_device_id":"r1","transport":"cloudkit",
             "impl":"go","dir":"/x","phones":2,"host":"desktop","mode":"live","recordings":"on","adoption":"done"}
            """
        let status = try JSONDecoder().decode(HubStatus.self, from: Data(json.utf8))
        XCTAssertEqual(status, HubStatus(
            state: "running", reason: nil, hubID: "hub-acme", transport: "cloudkit", host: "desktop", mode: "live",
            recordings: "on", adoption: "done", phones: 2
        ))
        XCTAssertEqual(status.with(state: "paused", reason: "needs_relay").phones, 2, "a watch event keeps the count")
        // A desktop host's CLI answer before the Go hub runs there.
        let off = try JSONDecoder().decode(HubStatus.self, from: Data(#"{"state":"off","reason":"desktop_host"}"#.utf8))
        XCTAssertEqual(off.reason, "desktop_host")
        XCTAssertNil(off.hubID)
        XCTAssertNil(off.phones)
    }

    func testHeartbeatAnswerCarriesViewNeeded() async throws {
        server.answer = { _ in [#"{"op":"desktop_heartbeat","ok":true,"at":"2026-11-01T10:00:00Z","view_needed":true}"#] }
        let answer = try await HubControlClient(socketPath: server.path).send(.heartbeat)
        XCTAssertTrue(answer.ok)
        XCTAssertTrue(answer.viewNeeded)
        XCTAssertEqual(server.received.first?["op"] as? String, "desktop_heartbeat")
    }

    /// Unified chat (§9.3): the Mac writes no chat turns, so the heartbeat no longer says it honours
    /// `chat_turn_leases` (the hub accepts and ignores an old app's flag for one release).
    func testHeartbeatCarriesNoChatLeaseFlag() async throws {
        server.answer = { _ in [#"{"op":"desktop_heartbeat","ok":true}"#] }
        _ = try await HubControlClient(socketPath: server.path).send(.heartbeat)
        XCTAssertEqual(server.received.first?["op"] as? String, "desktop_heartbeat")
        XCTAssertNil(server.received.first?["chat_lease"])
    }

    func testPairEventsBeforeTheAnswerAreSkipped() async throws {
        server.answer = { _ in [#"{"event":"pair","ok":false,"pair":"waiting"}"#, #"{"op":"desktop_view","ok":true}"#] }
        let answer = try await HubControlClient(socketPath: server.path).send(.view(hidden: [], displayOver: []).request)
        XCTAssertEqual(answer.op, "desktop_view")
        XCTAssertTrue(answer.ok)
    }

    /// The Go `hub.ShownOverWire` shape: `{id, run, reported_at}`, nulls
    /// spelled out, the run in the agent-state stamp layout.
    func testViewWireShape() async throws {
        let run = Date(timeIntervalSince1970: 1_799_999_000.123_9)
        let (request, capped) = HubControlRequest.view(hidden: [9, 4], displayOver: [
            HubShownOver(id: 6, run: nil, reportedAt: nil),
            HubShownOver(id: 5, ShownOverCount(run: run, reportedAt: "2027-01-15T07:43:21.000Z"))
        ])
        XCTAssertFalse(capped)
        _ = try await HubControlClient(socketPath: server.path).send(request)
        let sent = try XCTUnwrap(server.received.first)
        XCTAssertEqual(sent["op"] as? String, "desktop_view")
        XCTAssertEqual(sent["hidden"] as? [Int64], [4, 9])
        let over = try XCTUnwrap(sent["display_over"] as? [[String: Any]])
        XCTAssertEqual(over.count, 2)
        XCTAssertEqual(over[0]["id"] as? Int64, 5)
        XCTAssertEqual(over[0]["run"] as? String, "2027-01-15T07:43:20.123Z")
        XCTAssertEqual(over[0]["reported_at"] as? String, "2027-01-15T07:43:21.000Z")
        XCTAssertEqual(over[1]["id"] as? Int64, 6)
        XCTAssertTrue(over[1]["run"] is NSNull)
        XCTAssertTrue(over[1]["reported_at"] is NSNull)
    }

    func testWatchYieldsTheSnapshotThenEvents() async throws {
        server.answer = { request in
            request["op"] as? String == "desktop_watch"
                ? [#"{"op":"desktop_watch","ok":true,"state":"off","reason":"disabled"}"#] : []
        }
        var events = HubControlClient(socketPath: server.path).watch().makeAsyncIterator()
        let first = try await events.next()
        XCTAssertEqual(first, .snapshot(HubStatus(state: "off", reason: "disabled")))
        await server.untilWatchers(1)
        server.push(#"{"event":"status","ok":false,"state":"running"}"#)
        server.push(#"{"event":"recording_queued","ok":false,"upload_id":"u-1"}"#)
        server.push(#"{"event":"pair","ok":false,"pair":"linked","device_id":"d-1"}"#)
        server.push(#"{"event":"later","ok":false}"#)
        let rest = [try await events.next(), try await events.next(), try await events.next(), try await events.next()]
        XCTAssertEqual(rest, [
            .status(HubStatus(state: "running")), .recordingQueued(uploadID: "u-1"),
            .pair(kind: "linked", deviceID: "d-1"), .unknown
        ])
        server.dropConnections()
        do {
            _ = try await events.next()
            XCTFail("a closed connection ends the stream with an error")
        } catch {
            XCTAssertEqual(error as? HubControlError, .closed)
        }
    }

    /// The hub's `session_closed {workbench_id, session_id}` (a phone closed
    /// a session); one without its ids is skipped as unknown.
    func testSessionClosedEventDecodes() async throws {
        server.answer = { request in
            request["op"] as? String == "desktop_watch"
                ? [#"{"op":"desktop_watch","ok":true,"state":"running"}"#] : []
        }
        var events = HubControlClient(socketPath: server.path).watch().makeAsyncIterator()
        _ = try await events.next()
        await server.untilWatchers(1)
        server.push(#"{"event":"session_closed","ok":false,"workbench_id":3,"session_id":41}"#)
        server.push(#"{"event":"session_closed","ok":false,"workbench_id":3}"#)
        let rest = [try await events.next(), try await events.next()]
        XCTAssertEqual(rest, [.sessionClosed(workbenchID: 3, sessionID: 41), .unknown])
    }

    /// Cancelling the consumer shuts the socket down at once (no timer):
    /// the hub sees the connection closed and the stream's thread ends.
    func testCancellingTheWatchClosesItsSocket() async throws {
        server.answer = { _ in [#"{"op":"desktop_watch","ok":true,"state":"running"}"#] }
        let stream = HubControlClient(socketPath: server.path).watch()
        let (seen, seenSignal) = AsyncStream<Void>.makeStream()
        let consumer = Task {
            var count = 0
            for try await _ in stream {
                count += 1
                seenSignal.yield()
            }
            return count
        }
        var seenEvents = seen.makeAsyncIterator()
        _ = await seenEvents.next()
        await server.untilWatchers(1)
        consumer.cancel()
        await server.untilClosed(1)
        let count = try await consumer.value
        XCTAssertEqual(count, 1, "the snapshot, then a clean end")
    }

    func testViewListsAreCappedToTheNewestIDs() {
        let ids = Set((1...Int64(HubControlRequest.maxViewIDs + 5)))
        let (request, capped) = HubControlRequest.view(hidden: ids, displayOver: [HubShownOver(id: 1, run: nil, reportedAt: nil)])
        XCTAssertTrue(capped)
        XCTAssertEqual(request.hidden?.count, HubControlRequest.maxViewIDs)
        XCTAssertEqual(request.hidden?.first, 6, "the lowest ids go")
        XCTAssertEqual(request.displayOver?.map(\.id), [1])
    }

    func testSocketPathHonoursTheHubDirOverride() {
        XCTAssertEqual(HubControlClient.defaultSocketPath(environment: ["WATCHTOWER_HUB_DIR": "/tmp/hubtest-acme"]),
                       "/tmp/hubtest-acme/hub.sock")
        let live = (Constants.databasePath as NSString).appendingPathComponent(".hub/hub.sock")
        XCTAssertEqual(HubControlClient.defaultSocketPath(environment: [:]), live)
        XCTAssertEqual(HubControlClient.defaultSocketPath(environment: ["WATCHTOWER_HUB_DIR": "relative"]), live,
                       "a relative dir, refused by Go, is ignored")
    }

    func testNoSocketIsNoHub() async {
        let client = HubControlClient(socketPath: "/tmp/wt-hc-missing-\(UUID().uuidString.prefix(8))/hub.sock")
        do {
            _ = try await client.send(.heartbeat)
            XCTFail("no socket, no answer")
        } catch {
            XCTAssertEqual(error as? HubControlError, .noHub)
        }
        var events = client.watch().makeAsyncIterator()
        do {
            _ = try await events.next()
            XCTFail("no socket, no watch")
        } catch {
            XCTAssertEqual(error as? HubControlError, .noHub)
        }
    }

    func testStampTruncatesToMilliseconds() {
        XCTAssertEqual(HubShownOver.stamp(Date(timeIntervalSince1970: 0.9999)), "1970-01-01T00:00:00.999Z")
        XCTAssertEqual(HubShownOver.stamp(Date(timeIntervalSince1970: 1_799_999_000)), "2027-01-15T07:43:20.000Z")
    }
}
