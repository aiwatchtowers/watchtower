import Foundation
import Network
import os
import WatchtowerCore

/// One connection to the session host (board #496): frames out, frames in.
/// `open` throws when the host cannot be reached. `onClose` reports a
/// connection that ended on its own (the host closed it, or a broken
/// stream) — never one this side ended with `close()`. Callbacks arrive on
/// the main actor.
@MainActor
protocol SessionHostTransport: AnyObject {
    func open(onFrame: @escaping (SessionHostFrame) -> Void, onClose: @escaping () -> Void) async throws
    func send(_ frame: SessionHostFrame)
    func close()
}

enum SessionHostError: Error, Equatable {
    /// The host answered a request with an Error frame.
    case host(String)
    /// No connection to the host, or it ended before the reply.
    case disconnected
    /// A delivery's connection ended, or the host did not answer in time,
    /// after the Deliver went out: the line may have been typed.
    case deliveryInterrupted
    /// The host sent a reply of another type than the request expects.
    case unexpectedReply(UInt8)
}

extension SessionHostError: LocalizedError {
    var errorDescription: String? {
        switch self {
        case let .host(message):
            "The session host refused the request (\(message)). Try again; if it keeps failing, quit and reopen Watchtower."
        case .disconnected:
            "Watchtower could not reach the session host. Try again in a moment; if it keeps failing, quit and reopen Watchtower."
        case .deliveryInterrupted:
            "The connection to the session host ended before it answered, so the line may have been typed. Check the terminal."
        case let .unexpectedReply(type):
            "The session host gave an unexpected answer (frame \(type)). Try again; if it keeps failing, quit and reopen Watchtower."
        }
    }
}

/// Hello and Error payloads (Go `HelloMsg`/`ErrorMsg`, a dual path).
struct SessionHostHello: Codable, Equatable {
    /// v2: `Deliver`, `PromptHint` and `Stop` (Go `ProtocolVersion`). A v2
    /// host accepts a v1 or v2 hello and answers 2. A v1 host — the one an
    /// app update leaves running, since sessions outlive it — refuses any
    /// other version with an Error frame (`unsupportedVersionPrefix`) and
    /// closes the connection: the client then says Hello v1 on a new one
    /// and treats the host as v1-only (`SessionHostClient.hostVersion`).
    static let protocolVersion = 2
    /// The oldest version, every host's.
    static let v1 = 1
    /// The start of a v1 host's refusal of another version (Go
    /// `"unsupported protocol version %d (host speaks %d)"`).
    static let unsupportedVersionPrefix = "unsupported protocol version"

    let version: Int
    var pid: Int?
    /// The optional requests the host serves (Go `HelloMsg.Features`, a
    /// HelloOK's only; nil in a hello the app sends and from a host that
    /// predates it).
    var features: [String]?

    /// The read-only prompt request (Go `FeaturePromptState`, spec
    /// 2026-11-18 §5, D41): the daemon learns a prompt was cleared through
    /// it, so the owner needs no Dismiss.
    static let promptStateFeature = "prompt_state"
    /// A delivery may go through the run's own channel (Go
    /// `FeatureNativeLine`, `DeliverReq.AllowNative`): a host without it
    /// never gets `allow_native` and never answers `unknown`.
    static let nativeLineFeature = "native_line"
    /// The host watches the plugin of a hook-plugin agent and types a held
    /// first prompt (Go `FeaturePluginWatch`): an older one would run a
    /// session Watchman covers with nothing checking it.
    static let pluginWatchFeature = "plugin_watch"
}

struct SessionHostErrorMessage: Codable, Equatable {
    let message: String
    /// A refusal's machine-readable kind (Go `ErrorMsg.Code`); nil for the
    /// rest, and from a host that predates it.
    var code: String?
    /// With `rowRunning`: the live run that holds the row.
    var run: String?

    /// The host's message to a connection whose run a newer attach took
    /// over (Go `sessionhost.TakenOver`); matched by value.
    static let takenOver = "taken over"
    /// A launch refused because the row already has a live run (Go
    /// `sessionhost.ErrorRowRunning`): another client — the daemon's wake,
    /// the phone's open — launched it first.
    static let rowRunning = "row_running"
}

extension SessionHostFrame {
    /// A frame carrying `value` as its JSON payload; the protocol's
    /// messages always encode.
    static func json(_ type: SessionHostFrameType, _ value: some Encodable) -> Self {
        // swiftlint:disable:next force_try
        Self(type: type, payload: Array(try! JSONEncoder().encode(value)))
    }

    func decoded<T: Decodable>(_: T.Type) throws -> T {
        try JSONDecoder().decode(T.self, from: Data(payload))
    }
}

/// The app's side of the session host: makes sure a host serves the socket
/// (starting `watchtower session-host` when none does) and holds the control
/// connection that lists and forgets sessions. Each terminal session talks
/// to the host over a connection of its own (`makeSessionTransport`, one
/// session per connection). Main actor.
@MainActor
final class SessionHostClient {
    private static let logger = Logger(subsystem: Constants.bundleID, category: "SessionHost")
    /// How long a request on the control connection waits for its reply.
    static let replyTimeout: Duration = .seconds(2)
    /// How long a started host gets to serve the socket, and the retry step.
    static let spawnWait: Duration = .seconds(3)
    static let spawnRetryStep: Duration = .milliseconds(100)

    let socketPath: String
    private let cliPath: () -> String?
    private let makeTransport: (String) -> any SessionHostTransport
    /// Starts the host detached (`cli`, `socket`). A seam for tests.
    var spawnHost: (_ cli: String, _ socket: String) throws -> Void = { try SessionHostClient.spawnDetached(cli: $0, socket: $1) }
    /// The pause between connection attempts after a spawn. A seam for tests.
    var sleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// Signals a hosted session's process group (`killpg`). A seam for tests.
    var signalGroup: (pid_t, Int32) -> Void = { _ = killpg($0, $1) }

    private var control: (any SessionHostTransport)?
    private var waiters: [Waiter] = []
    private var lastWaiterID = 0
    private var starting: Task<Bool, Never>?
    private var connecting: Task<Bool, Never>?

    private struct Waiter {
        let id: Int
        let expecting: SessionHostFrameType
        let continuation: CheckedContinuation<SessionHostFrame, any Error>
    }

    /// `makeTransport` defaults to `UnixSocketTransport` (nil: a closure
    /// default argument would not be main-actor isolated, see
    /// `TerminalCenter.init`).
    init(
        socketPath: String,
        cliPath: @escaping () -> String?,
        makeTransport: ((String) -> any SessionHostTransport)? = nil
    ) {
        self.socketPath = socketPath
        self.cliPath = cliPath
        self.makeTransport = makeTransport ?? { UnixSocketTransport(path: $0) }
    }

    /// Whether a host serves the socket: connects (Hello), and when nothing
    /// answers starts `<cli> session-host --socket <path>` and retries every
    /// `spawnRetryStep` for up to `spawnWait`. Concurrent calls share one
    /// attempt.
    func ensureRunning() async -> Bool {
        if control != nil, connecting == nil { return true }
        if let starting { return await starting.value }
        let task = Task { await self.connectOrSpawn() }
        starting = task
        let running = await task.value
        starting = nil
        return running
    }

    /// The host's sessions, sorted by row and run.
    func list() async throws -> [SessionHostSessionInfo] {
        let reply = try await request(SessionHostFrame(type: .list), expecting: .listed)
        return try reply.decoded(SessionHostListResponse.self).sessions
    }

    /// Drops an exited session's record; best effort (a running session's
    /// forget is refused by the host, and logged). False when it was not
    /// dropped.
    @discardableResult
    func forget(row: Int64, run: String) async -> Bool {
        do {
            _ = try await request(.json(.forget, SessionHostAttachRequest(row: row, run: run)), expecting: .forgot)
            return true
        } catch {
            Self.logger.error("forget row \(row) run \(run, privacy: .public): \(String(describing: error), privacy: .public)")
            return false
        }
    }

    /// A new, unopened connection for one terminal session.
    func makeSessionTransport() -> any SessionHostTransport {
        makeTransport(socketPath)
    }

    // MARK: Protocol v2

    /// How long a delivery waits for the host's answer: its pause (Go
    /// `MaxSettle`, 5 s) and the re-check (`CheckTimeout`, 5 s), with room.
    static let deliverTimeout: Duration = SessionHostDeliverLimits.pasteTimeout
    /// How long a delivery with `allowNative` waits: above the host's
    /// longest native delivery (Go `HostLongestNative`, 25 s; P22,
    /// `internal/sessionhost/testdata/native_limits.json`).
    static let nativeDeliverTimeout: Duration = SessionHostDeliverLimits.nativeTimeout
    private var lastDeliveryID = 0
    /// The wait of a delivery's watchdog (a test seam: a test clock).
    var deliverSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }

    /// The host announced `native_line` in its last HelloOK.
    var hostSendsNative: Bool {
        hostFeatures?.contains(SessionHostHello.nativeLineFeature) == true
    }

    /// Asks the host to type `request.text` into the session `request`
    /// names (PROJ-12): the host pastes it, and only after its pause and a
    /// re-check — `check`, the caller's fresh read — writes a Return of its
    /// own. A delivery holds a connection of its own for its whole run, so
    /// the control connection's requests never wait behind its pause. An
    /// empty `id` is filled in. Throws when the host cannot be reached,
    /// speaks protocol 1, refuses the request or does not answer within
    /// `deliverTimeout`; nothing is known to be typed then. A request with
    /// `allowNative` goes only to a host that announced `native_line` (an
    /// older one gets today's paste request) and waits
    /// `nativeDeliverTimeout`; once it went out, a closed connection or no
    /// answer in time is `.unknown` (P25), never `deliveryInterrupted`.
    func deliver(_ request: DeliverRequest, check: @escaping @MainActor () async -> DeliverCheckReply) async throws -> DeliverOutcome {
        guard speaksV2 else { throw SessionHostError.host("the session host speaks protocol \(hostVersion)") }
        var request = request
        if request.id.isEmpty {
            lastDeliveryID += 1
            request.id = "d\(lastDeliveryID)"
        }
        if request.allowNative, !hostSendsNative {
            request.allowNative = false
            request.conversation = ""
        }
        let transport = makeTransport(socketPath)
        let call = DeliverCall(request: request, transport: transport, check: check)
        defer { transport.close() }
        do {
            try await transport.open(
                onFrame: { [weak call] frame in call?.received(frame) },
                onClose: { [weak call] in call?.broke() }
            )
        } catch {
            throw SessionHostError.disconnected
        }
        let limit = request.allowNative ? Self.nativeDeliverTimeout : Self.deliverTimeout
        let sleep = deliverSleep
        let watchdog = Task { [weak call] in
            await sleep(limit)
            guard !Task.isCancelled else { return }
            call?.broke()
        }
        defer { watchdog.cancel() }
        return try await call.run()
    }

    /// Asks the host to stop a run (SIGHUP to its group, SIGKILL after the
    /// host's grace); its Exit then carries `requested`. Returns once the
    /// host took the request.
    func stop(row: Int64, run: String, launch: UInt64) async throws {
        // A v1 host skips an unknown frame: no reply would come.
        guard speaksV2 else { throw SessionHostError.host("the session host speaks protocol \(hostVersion)") }
        _ = try await request(.json(.stop, SessionHostStopRequest(row: row, run: run, launch: launch)), expecting: .stopping)
    }

    // MARK: Control connection

    private func connectOrSpawn() async -> Bool {
        if await connectOnce() { return true }
        guard let cli = cliPath() else {
            Self.logger.error("no session host: the watchtower CLI was not found")
            return false
        }
        do {
            try spawnHost(cli, socketPath)
        } catch {
            Self.logger.error("could not start the session host: \(error.localizedDescription, privacy: .public)")
            return false
        }
        // Steps and the clock both bound the wait: a connect attempt itself
        // takes time (up to `UnixSocketTransport.openTimeout`).
        let deadline = ContinuousClock.now + Self.spawnWait
        var waited: Duration = .zero
        while waited < Self.spawnWait, ContinuousClock.now < deadline {
            await sleep(Self.spawnRetryStep)
            waited += Self.spawnRetryStep
            if await connectOnce() { return true }
        }
        Self.logger.error("the session host did not answer on \(self.socketPath, privacy: .public)")
        return false
    }

    /// The control connection, opened when there is none; concurrent
    /// callers share one attempt, its hello included (`replyTimeout` ends a
    /// hello with no answer).
    private func connectOnce() async -> Bool {
        if let connecting { return await connecting.value }
        if control != nil { return true }
        // Over before any of its callers goes on, in whatever order they do.
        let task = Task {
            defer { self.connecting = nil }
            return await self.connect()
        }
        connecting = task
        return await task.value
    }

    /// The protocol version the connected host speaks: `protocolVersion`
    /// until a v1 host refused that hello. Session connections say Hello
    /// with it, and `deliver`, `stop` and prompt hints need 2. Settled on
    /// every new control connection, so a v2 host that replaced a v1 one
    /// (it exited idle after the old app's sessions ended) is used as v2.
    private(set) var hostVersion = SessionHostHello.protocolVersion

    /// The connected host's pid, from its HelloOK (nil from a host that
    /// does not send it). The one-time v1-host restart (`HostRestartStep`)
    /// sends it SIGTERM once its runs are gone. Cleared whenever the control
    /// connection drops: a pid is only trusted while its connection lives.
    private(set) var hostPID: Int?

    /// The connected host's optional requests from its last HelloOK; nil
    /// until a control connection said Hello. Kept when the connection
    /// drops: the host that answered last is still the one running, and a
    /// native delivery goes over a connection of its own. A launch asks the
    /// host anew (`answerForLaunch`).
    private(set) var hostFeatures: [String]?

    /// The host is known to lack `PromptState` (spec 2026-11-18 §5): an
    /// agent message left in a prompt is cleared only by the run's end or a
    /// submit, so the notice offers Dismiss. False while unknown.
    var lacksPromptState: Bool {
        hostFeatures.map { !$0.contains(SessionHostHello.promptStateFeature) } ?? false
    }

    /// Ends the control connection — the host it reached was replaced (the
    /// v1-host restart stopped it) — so the next `ensureRunning` connects
    /// afresh, or starts a host, and settles `hostVersion` again.
    func dropConnection() {
        dropControl()
    }

    /// The pid of whatever host answers on the socket now: a fresh
    /// connection, Hello v1 (every host answers it), its HelloOK's pid, then
    /// closed. nil when nothing answers or the host sends no pid. The v1-host
    /// restart checks it against `hostPID` before its SIGTERM, so the signal
    /// never reaches a process that took the pid over.
    func helloPID() async -> Int? {
        try? await ask(version: SessionHostHello.v1, listing: false, within: Self.replyTimeout).pid
    }

    // MARK: A launch's own question

    /// What the host answers a launch, over a connection of its own.
    struct Answer {
        /// The version to say Hello with.
        let version: Int
        var pid: Int?
        var features: [String] = []
        /// Its runs; empty when not asked for.
        var sessions: [SessionHostSessionInfo] = []
    }

    /// How long a launch that may not go without the host's answer waits for
    /// it (a hook-plugin agent's: the look for a live run, the host's
    /// features). A machine under heavy load answers after `replyTimeout`.
    static let launchAnswerTimeout: Duration = .seconds(10)
    /// The wait of `ask`'s watchdog. A seam for tests.
    var answerSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }

    /// Asks whatever host answers now for its features and, with `listing`,
    /// its runs, starting a host when none listens. Never over the control
    /// connection: its requests wait for each other, and the first one
    /// without an answer in `replyTimeout` fails them all, so a slow answer
    /// here holds up no other session's launch.
    func answerForLaunch(listing: Bool) async throws -> Answer {
        do {
            return try await askEitherVersion(listing: listing)
        } catch is NoHost {
            _ = await ensureRunning() // starts one; its own short wait does not decide
        }
        do {
            return try await askEitherVersion(listing: listing)
        } catch is NoHost {
            throw SessionHostError.disconnected
        }
    }

    /// The version a launch says Hello with, once the host has shown that it
    /// answers; nil when it does not.
    func versionForLaunch() async -> Int? {
        if control != nil, connecting == nil { return hostVersion }
        return try? await answerForLaunch(listing: false).version
    }

    private struct NoHost: Error {}

    private func askEitherVersion(listing: Bool) async throws -> Answer {
        let limit = Self.launchAnswerTimeout
        let answer: Answer
        do {
            answer = try await ask(version: SessionHostHello.protocolVersion, listing: listing, within: limit)
        } catch let SessionHostError.host(message) where message.hasPrefix(SessionHostHello.unsupportedVersionPrefix) {
            answer = try await ask(version: SessionHostHello.v1, listing: listing, within: limit)
        }
        // The control connection may not have had this host's hello yet.
        hostVersion = answer.version
        hostFeatures = answer.features
        return answer
    }

    /// Hello, then with `listing` List, on a new connection closed after.
    /// Throws `NoHost` when none could be opened.
    private func ask(version: Int, listing: Bool, within limit: Duration) async throws -> Answer {
        let transport = makeTransport(socketPath)
        let call = HostQuestion(version: version, listing: listing, transport: transport)
        defer { transport.close() }
        do {
            try await transport.open(
                onFrame: { [weak call] frame in call?.received(frame) },
                onClose: { [weak call] in call?.finish(.failure(SessionHostError.disconnected)) }
            )
        } catch {
            throw NoHost()
        }
        let watchdog = Task { [weak call, answerSleep] in
            await answerSleep(limit)
            guard !Task.isCancelled else { return }
            call?.finish(.failure(SessionHostError.disconnected))
        }
        defer { watchdog.cancel() }
        return try await call.run()
    }

    /// Whether the connected host has v2's `Deliver`, `Stop` and
    /// `PromptHint`; a v1-only host gets the app's own typing and hang-up.
    var speaksV2: Bool { hostVersion >= SessionHostHello.protocolVersion }

    /// Opens the control connection and says Hello v2, falling back to v1
    /// once when the host refuses v2 as a v1 host does.
    private func connect() async -> Bool {
        switch await connect(version: SessionHostHello.protocolVersion) {
        case .connected:
            hostVersion = SessionHostHello.protocolVersion
            return true
        case .versionRefused:
            Self.logger.info("the session host speaks protocol 1: lines are typed by the app, stops are hang-ups")
            guard await connect(version: SessionHostHello.v1) == .connected else { return false }
            hostVersion = SessionHostHello.v1
            return true
        case .failed:
            return false
        }
    }

    private enum ConnectResult { case connected, versionRefused, failed }

    private func connect(version: Int) async -> ConnectResult {
        let transport = makeTransport(socketPath)
        do {
            try await transport.open(
                onFrame: { [weak self, weak transport] frame in
                    guard let self, let transport, control === transport else { return }
                    reply(frame)
                },
                onClose: { [weak self, weak transport] in
                    guard let self, let transport, control === transport else { return }
                    dropControl()
                }
            )
        } catch {
            return .failed
        }
        control = transport
        do {
            let reply = try await request(.json(.hello, SessionHostHello(version: version)), expecting: .helloOK)
            let hello = try? reply.decoded(SessionHostHello.self)
            hostPID = hello?.pid
            hostFeatures = hello?.features ?? []
            return .connected
        } catch {
            if control === transport { dropControl() }
            if case let .host(message) = error as? SessionHostError,
               message.hasPrefix(SessionHostHello.unsupportedVersionPrefix), version > SessionHostHello.v1 {
                return .versionRefused
            }
            Self.logger.error("session host hello failed: \(String(describing: error), privacy: .public)")
            return .failed
        }
    }

    /// Sends `frame` on the control connection — reconnecting once, never
    /// starting a host — and waits for its reply. Replies come in request
    /// order. No reply within `replyTimeout` drops the connection.
    private func request(_ frame: SessionHostFrame, expecting: SessionHostFrameType) async throws -> SessionHostFrame {
        if frame.type != .hello, !(await connectOnce()) { throw SessionHostError.disconnected }
        guard let transport = control else { throw SessionHostError.disconnected }
        lastWaiterID += 1
        let id = lastWaiterID
        let watchdog = Task { [weak self] in
            try? await Task.sleep(for: Self.replyTimeout)
            guard !Task.isCancelled, let self, waiters.contains(where: { $0.id == id }) else { return }
            Self.logger.error("session host did not reply to frame \(frame.type.rawValue)")
            dropControl()
        }
        defer { watchdog.cancel() }
        return try await withCheckedThrowingContinuation { continuation in
            waiters.append(Waiter(id: id, expecting: expecting, continuation: continuation))
            transport.send(frame)
        }
    }

    private func reply(_ frame: SessionHostFrame) {
        switch frame.type {
        case .helloOK, .listed, .forgot, .stopping, .error:
            guard !waiters.isEmpty else { return }
            let waiter = waiters.removeFirst()
            if frame.type == .error {
                let message = (try? frame.decoded(SessionHostErrorMessage.self).message) ?? "unreadable error"
                waiter.continuation.resume(throwing: SessionHostError.host(message))
            } else if frame.type != waiter.expecting {
                waiter.continuation.resume(throwing: SessionHostError.unexpectedReply(frame.type.rawValue))
            } else {
                waiter.continuation.resume(returning: frame)
            }
        default:
            break // pushes belong to session connections
        }
    }

    /// Closes the control connection and fails every waiting request; the
    /// next request reconnects.
    private func dropControl() {
        control?.close()
        control = nil
        hostPID = nil
        let failed = waiters
        waiters = []
        for waiter in failed { waiter.continuation.resume(throwing: SessionHostError.disconnected) }
    }

    // MARK: Starting the host

    /// The size over which a spawn empties the host's log first.
    nonisolated static let logCap: UInt64 = 1 << 20

    /// `~/Library/Application Support/Watchtower/session-host.log`, the
    /// host's stdout and stderr.
    nonisolated static func logFileURL() -> URL {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Application Support")
        return base.appendingPathComponent("Watchtower/session-host.log")
    }

    /// Runs `<cli> session-host --socket <socket>` with stdio to the log
    /// file. The host leaves the app's session itself (`setsid`), so the
    /// app's exit does not reach it; one already serving the socket makes
    /// the new one exit at once.
    nonisolated static func spawnDetached(cli: String, socket: String) throws {
        let logURL = logFileURL()
        try FileManager.default.createDirectory(at: logURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        if !FileManager.default.fileExists(atPath: logURL.path) {
            FileManager.default.createFile(atPath: logURL.path, contents: nil)
        }
        let log = try FileHandle(forWritingTo: logURL)
        defer { try? log.close() }
        // Kept small without rotation: over the cap it starts afresh.
        if try log.seekToEnd() > logCap { try log.truncate(atOffset: 0) }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: cli)
        process.arguments = ["session-host", "--socket", socket]
        // Its terminals are the owner's: no marker of the shell that launched the app.
        process.environment = Constants.appEnvironment()
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = log
        process.standardError = log
        try process.run()
    }
}

/// One `SessionHostClient.deliver` on its own connection: Hello, Deliver,
/// each DeliverCheck of this request answered by `check`, then the
/// Delivered that ends it. A Hello answered below v2, an Error frame or a
/// closed connection ends it with an error.
@MainActor
private final class DeliverCall {
    private let request: DeliverRequest
    private let transport: any SessionHostTransport
    private let check: @MainActor () async -> DeliverCheckReply
    private var continuation: CheckedContinuation<DeliverOutcome, any Error>?
    private var result: Result<DeliverOutcome, any Error>?
    /// The Deliver frame went out.
    private var sent = false

    init(request: DeliverRequest, transport: any SessionHostTransport, check: @escaping @MainActor () async -> DeliverCheckReply) {
        self.request = request
        self.transport = transport
        self.check = check
    }

    func run() async throws -> DeliverOutcome {
        try await withCheckedThrowingContinuation { continuation in
            if let result {
                continuation.resume(with: result)
                return
            }
            self.continuation = continuation
            transport.send(.json(.hello, SessionHostHello(version: SessionHostHello.protocolVersion)))
            transport.send(.json(.deliver, request))
            sent = true
        }
    }

    /// The connection ended, or no answer came in time. A request with
    /// `allowNative` that went out may have reached the session through
    /// its channel: `.unknown`, never sent again and never "typed" (P25).
    /// One that never went out wrote nothing. A paste request keeps
    /// `deliveryInterrupted` (it may sit in the prompt).
    func broke() {
        guard request.allowNative else {
            finish(.failure(SessionHostError.deliveryInterrupted))
            return
        }
        finish(sent ? .success(.unknown) : .failure(SessionHostError.disconnected))
    }

    func received(_ frame: SessionHostFrame) {
        switch frame.type {
        case .helloOK:
            let version = (try? frame.decoded(SessionHostHello.self))?.version ?? 0
            if version < SessionHostHello.protocolVersion {
                finish(.failure(SessionHostError.host("the session host speaks protocol \(version)")))
            }
        case .deliverCheck:
            guard (try? frame.decoded(DeliverCheck.self))?.id == request.id else { return }
            Task { [weak self] in
                guard let self else { return }
                var reply = await check()
                reply.id = request.id
                guard result == nil else { return }
                transport.send(.json(.deliverCheckReply, reply))
            }
        case .delivered:
            guard let message = try? frame.decoded(DeliveredMessage.self), message.id == request.id else { return }
            finish(.success(DeliverOutcome(message)))
        case .error:
            let message = (try? frame.decoded(SessionHostErrorMessage.self).message) ?? "unreadable error"
            finish(.failure(SessionHostError.host(message)))
        default:
            break
        }
    }

    /// Ends the call once; later results are dropped.
    func finish(_ result: Result<DeliverOutcome, any Error>) {
        guard self.result == nil else { return }
        self.result = result
        continuation?.resume(with: result)
        continuation = nil
    }
}

/// One `SessionHostClient.ask`: Hello and, with `listing`, List; an Error
/// frame or a closed connection ends it with an error.
@MainActor
private final class HostQuestion {
    private let version: Int
    private let listing: Bool
    private let transport: any SessionHostTransport
    private var answer: SessionHostClient.Answer
    private var continuation: CheckedContinuation<SessionHostClient.Answer, any Error>?
    private var result: Result<SessionHostClient.Answer, any Error>?

    init(version: Int, listing: Bool, transport: any SessionHostTransport) {
        self.version = version
        self.listing = listing
        self.transport = transport
        answer = SessionHostClient.Answer(version: version)
    }

    func run() async throws -> SessionHostClient.Answer {
        try await withCheckedThrowingContinuation { continuation in
            if let result {
                continuation.resume(with: result)
                return
            }
            self.continuation = continuation
            transport.send(.json(.hello, SessionHostHello(version: version)))
        }
    }

    func received(_ frame: SessionHostFrame) {
        guard result == nil else { return }
        switch frame.type {
        case .helloOK:
            let hello = try? frame.decoded(SessionHostHello.self)
            answer.pid = hello?.pid
            answer.features = hello?.features ?? []
            if listing { transport.send(SessionHostFrame(type: .list)) } else { finish(.success(answer)) }
        case .listed:
            do {
                answer.sessions = try frame.decoded(SessionHostListResponse.self).sessions
                finish(.success(answer))
            } catch {
                finish(.failure(error))
            }
        case .error:
            let message = (try? frame.decoded(SessionHostErrorMessage.self).message) ?? "unreadable error"
            finish(.failure(SessionHostError.host(message)))
        default:
            break
        }
    }

    /// Ends the call once; later results are dropped.
    func finish(_ result: Result<SessionHostClient.Answer, any Error>) {
        guard self.result == nil else { return }
        self.result = result
        continuation?.resume(with: result)
        continuation = nil
    }
}

/// The live transport: a unix stream socket through `NWConnection`. A path
/// over `sockaddr_un`'s limit is refused before Network sees it (Network
/// traps on one).
@MainActor
final class UnixSocketTransport: SessionHostTransport {
    enum TransportError: Error {
        case pathTooLong
        case unreachable(String)
    }

    /// `sun_path` holds 104 bytes on macOS, the terminating NUL included.
    static let maxPathBytes = 103
    /// How long `open` waits for the connection to become ready: one stuck
    /// preparing must not hold a caller (`ensureRunning`'s 3 s budget).
    static let openTimeout: Duration = .seconds(1)

    private let path: String
    private var connection: NWConnection?
    private var decoder = SessionHostFrameDecoder()
    private var onFrame: ((SessionHostFrame) -> Void)?
    private var onClose: (() -> Void)?
    private var opening: CheckedContinuation<Void, any Error>?

    init(path: String) {
        self.path = path
    }

    /// A transport dropped without `close()` (its owner went away) still
    /// ends its connection, so the host stops queueing to a dead reader.
    deinit {
        connection?.stateUpdateHandler = nil
        connection?.cancel()
    }

    func open(onFrame: @escaping (SessionHostFrame) -> Void, onClose: @escaping () -> Void) async throws {
        guard path.utf8.count <= Self.maxPathBytes else { throw TransportError.pathTooLong }
        let connection = NWConnection(to: .unix(path: path), using: .tcp)
        self.connection = connection
        self.onFrame = onFrame
        self.onClose = onClose
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
            opening = continuation
            connection.stateUpdateHandler = { [weak self] state in
                // Started on the main queue: handlers run there.
                MainActor.assumeIsolated { self?.stateChanged(state, of: connection) }
            }
            connection.start(queue: .main)
            Task { [weak self] in
                try? await Task.sleep(for: Self.openTimeout)
                guard let self, self.connection === connection, let opening else { return }
                self.opening = nil
                close()
                opening.resume(throwing: TransportError.unreachable("timed out connecting"))
            }
        }
        receive(on: connection)
    }

    func send(_ frame: SessionHostFrame) {
        guard let connection else { return }
        connection.send(content: Data(frame.encoded()), completion: .contentProcessed { [weak self] error in
            guard error != nil else { return }
            MainActor.assumeIsolated { self?.finish(connection) }
        })
    }

    func close() {
        onFrame = nil
        onClose = nil
        connection?.stateUpdateHandler = nil
        connection?.cancel()
        connection = nil
        opening?.resume(throwing: CancellationError())
        opening = nil
    }

    private func stateChanged(_ state: NWConnection.State, of connection: NWConnection) {
        guard self.connection === connection else { return }
        switch state {
        case .ready:
            opening?.resume()
            opening = nil
        case let .waiting(error), let .failed(error):
            // A missing socket or a refused connection waits for a network
            // change that never comes: either is unreachable.
            if let opening {
                self.opening = nil
                close()
                opening.resume(throwing: TransportError.unreachable(error.localizedDescription))
            } else {
                finish(connection)
            }
        case .cancelled:
            finish(connection)
        default:
            break
        }
    }

    private func receive(on connection: NWConnection) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 1 << 16) { [weak self] data, _, isComplete, error in
            MainActor.assumeIsolated { self?.received(data, isComplete: isComplete || error != nil, on: connection) }
        }
    }

    private func received(_ data: Data?, isComplete: Bool, on connection: NWConnection) {
        guard self.connection === connection else { return }
        if let data, !data.isEmpty {
            let frames: [SessionHostFrame]
            do {
                frames = try decoder.append([UInt8](data))
            } catch {
                finish(connection)
                return
            }
            for frame in frames {
                onFrame?(frame)
                // A frame's handler may have closed the connection.
                guard self.connection === connection else { return }
            }
        }
        if isComplete {
            finish(connection)
        } else {
            receive(on: connection)
        }
    }

    /// The connection ended on its own: reported once through `onClose`.
    private func finish(_ connection: NWConnection) {
        guard self.connection === connection else { return }
        let onClose = onClose
        close()
        onClose?()
    }
}
