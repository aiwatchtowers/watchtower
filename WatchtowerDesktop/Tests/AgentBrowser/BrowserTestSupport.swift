import Darwin
import Foundation
import GRDB
import os
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// A workspace of its own: a database in a folder short enough for a socket
/// address, one workbench whose folder is on disk, and a live session in it.
@MainActor
final class BrowserWorkspace {
    let dir: String
    let dbPath: String
    let folder: String
    let pool: DatabasePool
    let store: BrowserGrantStore
    let workbench: Int64
    let session: Int64
    var now = Date(timeIntervalSince1970: 1_800_000_000)

    var socket: String { BrowserSocketServer.socketPath(databasePath: dbPath) }
    var folders: BrowserGrantFolders { BrowserGrantFolders(dbPath: dbPath) }

    init() throws {
        // sun_path is 104 bytes: TestDatabase.createPool's folder name is too long.
        let dir = NSTemporaryDirectory() + "wb" + UUID().uuidString.prefix(8)
        let folder = dir + "/app"
        try FileManager.default.createDirectory(atPath: folder, withIntermediateDirectories: true)
        TestTempDirectories.register(dir)
        self.dir = dir
        self.folder = folder
        dbPath = dir + "/w.db"
        pool = try DatabasePool(path: dbPath)
        store = BrowserGrantStore(pool: pool)
        (workbench, session) = try pool.write { db in
            try db.execute(sql: TestDatabase.schema)
            let workbench = try TestDatabase.insertWorkbench(db, folder: folder)
            return (workbench, try Self.insertSession(db, workbench: workbench))
        }
    }

    nonisolated static func insertSession(_ db: Database, workbench: Int64?) throws -> Int64 {
        try db.execute(
            sql: "INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'shell', 'S', '/tmp/acme')",
            arguments: [workbench]
        )
        return db.lastInsertedRowID
    }

    func host(_ change: (inout BrowserHost.Parts) -> Void = { _ in }) -> BrowserHost {
        var parts = BrowserHost.Parts()
        // Tests ask for a check themselves.
        parts.timing = .init(busy: .seconds(3600), idle: .seconds(3600))
        // No window of a test goes to the owner's screen.
        parts.placement = nil
        change(&parts)
        let host = BrowserHost(dbPath: dbPath, store: store, clock: { [weak self] in self?.now ?? Date() }, parts: parts)
        // The owner says Run once to every script, as the tests before the question
        // expect; `BrowserQuestionTests` answer themselves.
        host.commands.asked = { $0.give(.runOnce) }
        return host
    }

    func chat(type: String? = nil, context: String? = nil) throws -> Int64 {
        try pool.write { db in
            let id = try TestDatabase.insertChatConversation(db, contextType: type)
            try db.execute(sql: "UPDATE chat_conversations SET context_id = ? WHERE id = ?", arguments: [context, id])
            return id
        }
    }

    func target() throws -> Int64 {
        try pool.write { try TestDatabase.insertWorkbenchTarget($0, projectID: workbench) }
    }

    /// The folder a big chat works in.
    func ownFolder(chat: Int64) -> String { dir + "/chat-work/w.db/\(chat)" }

    struct Grant {
        let id: Int64
        let ask: Int64?
        let action: Int64?
    }

    /// A grant as the CLI files it: an ask for a session, a card for a chat;
    /// answered when `granted` is given.
    func grant(_ key: BrowserKey, instance: String, granted: [String]? = nil) throws -> Grant {
        try pool.write { db in
            var ask: Int64?
            var action: Int64?
            switch key {
            case let .session(id):
                ask = try TestDatabase.insertOwnerAsk(
                    db, projectID: workbench, sessionID: id, status: granted == nil ? "open" : "answered",
                    answer: granted == nil ? "" : "{}"
                )
            case let .chat(id):
                action = try TestDatabase.insertAgentAction(
                    db, tool: "browser_grant", conversationID: id, status: granted == nil ? "pending" : "applied"
                )
            case .connect:
                // Nobody is asked: the run's own row, granted from the start.
                XCTAssertNotNil(granted, "a connect run's row has its grant")
            }
            try db.execute(sql: """
                INSERT INTO browser_grants (ask_id, action_id, instance_key, instance_id, domains, granted_domains,
                    cookie_source, created_at, granted_at)
                VALUES (?, ?, ?, ?, '["allowed.example.com"]', ?, ?, '2026-12-18T10:00:00.000000000Z', ?)
                """, arguments: [
                    ask, action, key.wire, instance,
                    try granted.flatMap { String(data: try JSONEncoder().encode($0), encoding: .utf8) } ?? "",
                    granted == nil ? "" : "none", granted == nil ? "" : "2026-12-18T10:00:01.000000000Z"
                ])
            return Grant(id: db.lastInsertedRowID, ask: ask, action: action)
        }
    }

    func endedAt(_ grant: Int64) throws -> String? {
        try string("SELECT ended_at FROM browser_grants WHERE id = \(grant)")
    }

    func string(_ sql: String) throws -> String? {
        try pool.read { try String.fetchOne($0, sql: sql) }
    }

    func execute(_ sql: String) throws {
        try pool.write { try $0.execute(sql: sql) }
    }

    /// The token the tests register connect run `run` with.
    static func token(_ run: Int64) -> String { "tok-\(run)" }

    /// A client let in as connect run `run`, which `host` knows from here on.
    func connectClient(_ run: Int64, on host: BrowserHost, agent: String? = nil) async throws -> BrowserTestClient {
        host.registerConnectRun(run, token: Self.token(run), agent: agent)
        return try await connectClient(run)
    }

    /// Another client of a run that is registered.
    func connectClient(_ run: Int64) async throws -> BrowserTestClient {
        let client = try BrowserTestClient(socket)
        let reply = await client.hello(.connect(run), cwd: folder, token: Self.token(run))
        XCTAssertEqual(reply, #"{"ok":true}"#)
        return client
    }

    /// A client let in as the session (or as a chat, from its folder).
    func client(_ key: BrowserKey? = nil, cwd: String? = nil) async throws -> BrowserTestClient {
        let client = try BrowserTestClient(socket)
        let reply = await client.hello(key ?? .session(session), cwd: cwd ?? folder)
        XCTAssertEqual(reply, #"{"ok":true}"#)
        return client
    }
}

/// The CLI's end of the socket.
final class BrowserTestClient: @unchecked Sendable {
    private let fd: Int32
    private var buffer = Data()
    /// Whether the test closed this end.
    private let left = OSAllocatedUnfairLock(initialState: false)

    /// What a call of a client that the test closed throws: the CLI left, no answer comes.
    struct Left: Error {}

    init(_ path: String) throws { fd = try UnixSocket.connect(path) }

    // Only here: a reader holds the client, so none can poll a number used again.
    deinit { Darwin.close(fd) }

    /// The CLI leaves: the app reads the end, and a call of this client that waits
    /// wakes at once. A descriptor closed under a blocked poll would wake nothing, and
    /// the call would fail at the end of its budget, in whichever test runs by then.
    func close() {
        left.withLock { hasLeft in
            guard !hasLeft else { return }
            hasLeft = true
            _ = Darwin.shutdown(fd, SHUT_RDWR)
        }
    }

    func send(_ line: String) throws {
        try UnixSocket.sendAll(fd, Data((line + "\n").utf8), deadline: Date().addingTimeInterval(5))
    }

    /// The next line; nil when the server closed the connection. It has no time
    /// limit: a loaded Mac answers late, and a late answer is not a failure (#3441).
    func line() async -> String? {
        await withCheckedContinuation { continuation in
            Thread.detachNewThread { [self] in continuation.resume(returning: blockingLine()) }
        }
    }

    private func blockingLine() -> String? {
        while true {
            if let end = buffer.firstIndex(of: 10) {
                defer { buffer = Data(buffer[(end + 1)...]) }
                return String(data: buffer[..<end], encoding: .utf8)
            }
            var chunk = [UInt8](repeating: 0, count: 65_536)
            let count = read(fd, &chunk, chunk.count)
            guard count > 0 else { return nil }
            buffer.append(contentsOf: chunk[..<count])
        }
    }

    func hello(_ key: BrowserKey, cwd: String, token: String? = nil) async -> String? {
        await hello(wire: key.wire, cwd: cwd, token: token)
    }

    func hello(wire key: String, cwd: String, version: Int = BrowserWire.version, token: String? = nil) async -> String? {
        let token = token.map { #""token":"\#($0)","# } ?? ""
        try? send(#"{"cwd":"\#(cwd)","key":"\#(key)","pid":1,\#(token)"v":\#(version)}"#)
        return await line()
    }

    func call(_ cmd: String, args: String = "null", id: Int64 = 1) async throws -> BrowserWire.Response {
        try send(#"{"args":\#(args),"cmd":"\#(cmd)","id":\#(id)}"#)
        let reply = await line()
        if reply == nil, left.withLock({ $0 }) { throw Left() }
        return try BrowserWire.decode(BrowserWire.Response.self, from: Data(try XCTUnwrap(reply).utf8))
    }

    /// Opens the browser and returns its instance id.
    func ensure() async throws -> String {
        let response = try await call("ensure")
        guard case let .object(fields) = response.result, case let .string(id) = fields["instance_id"] else {
            throw BrowserWire.Failure(.failed, "ensure answered \(response)")
        }
        return id
    }
}

@MainActor
final class FakeBoundary: BrowserBoundaryApplying {
    var applied: [[String]] = []
    var error: Error?
    var gate: BrowserGate?

    func prepare(_ grant: LiveGrant, for _: WKWebView) async throws -> @MainActor () -> Void {
        try await apply(domains: grant.domains)
        return {}
    }

    func apply(domains: [String]) async throws -> BrowserBoundary.Restart? {
        await gate?.pass()
        if let error { throw error }
        applied.append(domains)
        return nil
    }
}

/// Holds whoever passes until it is opened, and tells when somebody came.
@MainActor
final class BrowserGate {
    private(set) var arrived = 0
    private var isOpen = false
    private var held: [CheckedContinuation<Void, Never>] = []

    func pass() async {
        arrived += 1
        if !isOpen { await withCheckedContinuation { held.append($0) } }
    }

    func open() {
        isOpen = true
        held.forEach { $0.resume() }
        held = []
    }
}

/// A command handler made of a closure.
@MainActor
final class FakeHandler: BrowserCommandHandler {
    let body: (BrowserWire.Request, BrowserInstance) async -> BrowserWire.Response

    init(_ body: @escaping (BrowserWire.Request, BrowserInstance) async -> BrowserWire.Response) { self.body = body }

    func handle(_ req: BrowserWire.Request, on instance: BrowserInstance) async -> BrowserWire.Response {
        await body(req, instance)
    }
}

/// Waits for `op`; one that never ends hangs the run (see `eventually`).
@MainActor
func ending(_ what: String, file: StaticString = #filePath, line: UInt = #line, _ op: @escaping @MainActor () async -> Void) async {
    var hasEnded = false
    Task {
        await op()
        hasEnded = true
    }
    await eventually("\(what) ended", file: file, line: line) { hasEnded }
}

/// Waits for a condition another thread or process brings about. No wall-clock cap: a loaded
/// Mac may take far longer than any cap (#3441), and a condition that never holds hangs the run
/// until something outside stops it: the lane watchdog of scripts/swift-test-sharded.sh, which
/// names the test, or a CI step's timeout. After 1000 polls it prints, once, what it waits for
/// and `facts`, so the hung run's log tells why; the test goes on waiting.
@MainActor
func eventually(
    _ what: String,
    file: StaticString = #filePath,
    line: UInt = #line,
    facts: (() -> String)? = nil,
    _ condition: () throws -> Bool
) async rethrows {
    var polls = 0
    while try !condition() {
        polls += 1
        if polls == 1000 { print("still waiting at \(file):\(line): \(what)\(facts.map { "\n" + $0() } ?? "")") }
        try? await Task.sleep(for: .milliseconds(10))
    }
}

/// A command's time in a test: the Mac's own, which the test moves ahead at once,
/// so that no test waits for a command's time to run out. Give `now` and `sleep` to
/// the commands' `clock` and `sleep`.
@MainActor
final class BrowserTestTime {
    private var ahead: Duration = .zero
    private var jumps: [Duration] = []
    private var sleepers: [Int: CheckedContinuation<Void, Never>] = [:]
    private var woken: Set<Int> = []
    private var nextID = 0
    /// How many moves of `jumpAtNextSleeps` were taken.
    private(set) var jumped = 0

    func now() -> ContinuousClock.Instant { .now + ahead }

    /// Moves the time ahead; whoever sleeps looks at it again.
    func jump(by time: Duration) {
        ahead += time
        let all = sleepers
        sleepers = [:]
        all.values.forEach { $0.resume() }
    }

    /// The next sleeps move the time ahead, one move each, as they begin: what the
    /// command sent before its sleep is out already.
    func jumpAtNextSleeps(_ moves: [Duration]) { jumps = moves }

    /// Back to the Mac's time, with no moves left.
    func reset() {
        jumps = []
        ahead = .zero
    }

    func sleep(until end: ContinuousClock.Instant) async throws {
        if !jumps.isEmpty {
            jumped += 1
            jump(by: jumps.removeFirst())
        }
        while now() < end {
            try Task.checkCancellation()
            nextID += 1
            let id = nextID
            let real = end - ahead
            let timer = Task { [weak self] in
                try? await Task.sleep(until: real, clock: .continuous)
                self?.wake(id)
            }
            await withTaskCancellationHandler {
                await withCheckedContinuation { continuation in
                    if woken.remove(id) != nil { continuation.resume() } else { sleepers[id] = continuation }
                }
            } onCancel: {
                Task { @MainActor [weak self] in self?.wake(id) }
            }
            timer.cancel()
        }
    }

    private func wake(_ id: Int) {
        if let sleeper = sleepers.removeValue(forKey: id) { sleeper.resume() } else { woken.insert(id) }
    }
}

extension BrowserCommands {
    /// The run of every command goes by `time`.
    func use(_ time: BrowserTestTime) {
        clock = { MainActor.assumeIsolated { time.now() } }
        sleep = { try await time.sleep(until: $0) }
    }
}

/// The clock of `arrive`'s quiet second, a quarter of a second later at each look: a
/// second in which the end of a key may still come passes without a wait on the Mac's
/// clock.
@MainActor
final class BrowserKeyTime {
    private(set) var looks = 0
    private var time = ContinuousClock.now

    func look() -> ContinuousClock.Instant {
        looks += 1
        time += .milliseconds(250)
        return time
    }
}

extension BrowserCommands {
    /// Typing's quiet second goes by `time`.
    func use(_ time: BrowserKeyTime) {
        keyClock = { MainActor.assumeIsolated { time.look() } }
    }
}
