import XCTest
import AppKit
@testable import WatchtowerDesktop
import WatchtowerCore

/// A session host connection that records what goes out and lets the test
/// push what comes in. With `autoReply` it answers Hello, List and Forget
/// the way the host does.
@MainActor
final class FakeSessionHostTransport: SessionHostTransport {
    private(set) var sent: [SessionHostFrame] = []
    private(set) var opened = false
    private(set) var closed = false
    var openError: (any Error)?
    var autoReply = true
    var listed: [SessionHostSessionInfo] = []
    /// How many Forgets are refused (as for a run not reaped yet) before
    /// they are answered.
    var refusedForgets = 0
    /// A forgotten run leaves `listed`, as in a real host.
    var forgetDropsListed = false
    /// How many Lists fail with an Error frame before they are answered.
    var failedLists = 0
    /// The protocol version the host answers a Hello with.
    var helloVersion = SessionHostHello.protocolVersion
    /// Answers as a v1 host does: a hello of any other version is refused
    /// with an Error frame and a closed connection.
    var v1Host = false
    /// The optional requests its HelloOK names (Go `HelloMsg.Features`);
    /// nil = a host that predates them.
    var helloFeatures: [String]?
    private var onFrame: ((SessionHostFrame) -> Void)?
    private var onClose: (() -> Void)?
    private var sendWaiters: [(type: SessionHostFrameType, count: Int, resume: CheckedContinuation<Void, Never>)] = []

    func open(onFrame: @escaping (SessionHostFrame) -> Void, onClose: @escaping () -> Void) async throws {
        if let openError { throw openError }
        opened = true
        self.onFrame = onFrame
        self.onClose = onClose
    }

    func send(_ frame: SessionHostFrame) {
        sent.append(frame)
        let count = sent(frame.type).count
        let woken = sendWaiters.filter { $0.type == frame.type && $0.count <= count }
        sendWaiters.removeAll { $0.type == frame.type && $0.count <= count }
        woken.forEach { $0.resume.resume() }
        guard autoReply else { return }
        switch frame.type {
        case .hello where v1Host:
            // A v1 host (tag v0.26.3 `server.go`): any version but 1 gets an
            // Error frame and the connection closes.
            let version = (try? frame.decoded(SessionHostHello.self))?.version ?? 0
            if version == 1 {
                push(.json(.helloOK, SessionHostHello(version: 1, pid: 99)))
            } else {
                push(.json(.error, SessionHostErrorMessage(message: "unsupported protocol version \(version) (host speaks 1)")))
                hangUp()
            }
        case .stop where v1Host, .deliver where v1Host, .promptHint where v1Host:
            break // a v1 host skips frame types it does not know
        case .hello: push(.json(.helloOK, SessionHostHello(version: helloVersion, pid: 99, features: helloFeatures)))
        case .stop: push(.json(.stopping, ["already_exited": false]))
        case .list where failedLists > 0:
            failedLists -= 1
            push(.json(.error, SessionHostErrorMessage(message: "list failed")))
        case .list: push(.json(.listed, SessionHostListResponse(sessions: listed)))
        case .forget where refusedForgets > 0:
            refusedForgets -= 1
            push(.json(.error, SessionHostErrorMessage(message: "forget: session is running")))
        case .forget:
            if forgetDropsListed, let req = try? frame.decoded(SessionHostAttachRequest.self) {
                listed.removeAll { $0.row == req.row && $0.run == req.run }
            }
            push(SessionHostFrame(type: .forgot))
        default: break
        }
    }

    func close() { closed = true }

    func push(_ frame: SessionHostFrame) { onFrame?(frame) }
    func hangUp() { onClose?() }

    func sent(_ type: SessionHostFrameType) -> [SessionHostFrame] { sent.filter { $0.type == type } }

    /// Returns once `count` frames of `type` have gone out — at once if they
    /// already have. A wait on the send itself, not a count of yields a
    /// loaded runner can exhaust first (#2400).
    func untilSent(_ type: SessionHostFrameType, count: Int = 1) async {
        guard sent(type).count < count else { return }
        await withCheckedContinuation { sendWaiters.append((type, count, $0)) }
    }
}

@MainActor
final class HostedTerminalSessionTests: XCTestCase {
    private var transports: [FakeSessionHostTransport] = []
    /// Failures for the next opens, in order.
    private var openErrors: [(any Error)?] = []
    private var spawned: [(String, String)] = []
    private var signals: [(pid_t, Int32)] = []
    /// `startedSession`'s clock and reconnect pauses.
    private var clock: HostedSessionTestClock!

    override func setUp() {
        super.setUp()
        transports = []
        openErrors = []
        spawned = []
        signals = []
        clock = HostedSessionTestClock()
    }

    private func makeClient(cli: String? = "/opt/watchtower") -> SessionHostClient {
        let client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { cli }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            if let self, !openErrors.isEmpty { transport.openError = openErrors.removeFirst() }
            self?.transports.append(transport)
            return transport
        })
        client.spawnHost = { [weak self] cli, socket in self?.spawned.append((cli, socket)) }
        client.sleep = { _ in }
        client.signalGroup = { [weak self] pid, sig in self?.signals.append((pid, sig)) }
        return client
    }

    /// A client already holding its control connection, the first transport.
    private func connectedClient() async -> SessionHostClient {
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        return client
    }

    /// A session's connection is the transport after the control one.
    private func startedSession(
        _ launch: TerminalLaunch = TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme",
                                                  environment: ["WATCHTOWER_TERMINAL_SESSION_ID=7"], rowID: 7)
    ) async throws -> (HostedTerminalSession, FakeSessionHostTransport) {
        let session = HostedTerminalSession(client: await connectedClient())
        clock.drive(session)
        session.start(launch)
        await session.connecting?.value
        XCTAssertEqual(transports.count, 2)
        let transport = try XCTUnwrap(transports.last)
        return (session, transport)
    }

    private func launched(_ transport: FakeSessionHostTransport, session: HostedTerminalSession, pid: Int = 5150, launch: UInt64 = 0) throws {
        let key = try XCTUnwrap(session.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: pid, startedAtMs: 1, exited: false, code: nil, launch: launch
        )))
    }

    private func terminalView(_ session: HostedTerminalSession) throws -> PalettedTerminalView {
        try XCTUnwrap(session.view as? PalettedTerminalView)
    }

    private func waitUntil(_ condition: () -> Bool) async {
        while !condition() { await Task.yield() }
    }

    /// `waitUntil` that gives up after `yields` turns (a count, not a
    /// clock) and fails, so a regression fails instead of hanging.
    private func waitBounded(
        _ condition: () -> Bool, yields: Int = 100_000, file: StaticString = #filePath, line: UInt = #line
    ) async {
        for _ in 0..<yields where !condition() { await Task.yield() }
        if !condition() { XCTFail("condition never held", file: file, line: line) }
    }

    func testStartSendsLaunchWithRowEnvAndSize() async throws {
        let (session, transport) = try await startedSession()
        XCTAssertEqual(transport.sent.map(\.type), [.hello, .launch])
        XCTAssertEqual(try transport.sent[0].decoded(SessionHostHello.self).version, 2, "v2: Deliver, PromptHint, Stop")
        let request = try transport.sent[1].decoded(SessionHostLaunchRequest.self)
        XCTAssertEqual(request.row, 7)
        XCTAssertEqual(request.run, session.key?.run)
        XCTAssertNotNil(UUID(uuidString: request.run))
        XCTAssertEqual(request.executable, "/bin/zsh")
        XCTAssertEqual(request.args, ["-l"])
        XCTAssertEqual(request.cwd, "/tmp/acme")
        XCTAssertTrue(request.env.contains("TERM=xterm-256color"))
        XCTAssertTrue(request.env.contains("SHELL=/bin/zsh"))
        XCTAssertTrue(request.env.contains("WATCHTOWER_TERMINAL_SESSION_ID=7"))
        let terminal = try terminalView(session).getTerminal()
        XCTAssertEqual(request.cols, terminal.cols)
        XCTAssertEqual(request.rows, terminal.rows)
        XCTAssertGreaterThan(request.cols, 0)
    }

    /// The session's stored hooks and MCP server read the app's config file.
    func testAConfigFileOfTheAppGoesToTheSession() {
        let launch = TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme")
        let name = "WATCHTOWER_CONFIG_PATH"
        XCTAssertTrue(launch.processEnvironment(app: [name: "/data/other.yaml"]).contains("\(name)=/data/other.yaml"))
        XCTAssertFalse(launch.processEnvironment(app: [:]).contains { $0.hasPrefix(name) })
    }

    /// The owner's profile may export another config file, so an agent's
    /// command sets the app's one after it, the built-in one too. The owner's
    /// own shell is left as it is.
    func testAnAgentsCommandSetsTheAppsConfigFile() async throws {
        let (session, transport) = try await startedSession(
            .make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .resumeClaude(uuid: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"), rowID: 7)
        )
        let request = try transport.sent[1].decoded(SessionHostLaunchRequest.self)
        XCTAssertTrue(request.env.contains("WATCHTOWER_SESSION_CONFIG_PATH=\(Constants.configPath)"))
        let command = try XCTUnwrap(request.args.last)
        XCTAssertTrue(command.contains("WATCHTOWER_CONFIG_PATH=\"$WATCHTOWER_SESSION_CONFIG_PATH\""), command)
        XCTAssertTrue(command.hasSuffix(" claude --resume 0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"), command)
        withExtendedLifetime(session) {}

        let shell = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .shell, rowID: 7)
        XCTAssertEqual(shell.withConfigFile("/data/other.yaml"), shell)
    }

    /// With nothing kept on this Mac an agent's request is the launch as it
    /// was, but for the config file's variable and the `/bin/sh` that moves it
    /// (what the agent then gets: `TerminalLaunchConfigFileTests`).
    func testAnAgentsRequestDiffersByTheConfigFileOnly() async throws {
        XCTAssertEqual(LocalOnlySettings.current(), .off)
        let uuid = "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"
        let launch = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .resumeClaude(uuid: uuid), rowID: 7)
        let (session, transport) = try await startedSession(launch)
        let request = try transport.sent[1].decoded(SessionHostLaunchRequest.self)
        XCTAssertEqual(request.env, launch.processEnvironment() + ["WATCHTOWER_SESSION_CONFIG_PATH=\(Constants.configPath)"])
        XCTAssertEqual(request.executable, launch.executable)
        XCTAssertEqual(request.cwd, launch.currentDirectory)
        XCTAssertEqual(request.args.dropLast(), launch.args.dropLast())
        let agent = try XCTUnwrap(launch.args.last?.dropFirst("exec ".count))
        XCTAssertEqual(request.args.last, "exec /bin/sh -c 'WATCHTOWER_CONFIG_PATH=\"$WATCHTOWER_SESSION_CONFIG_PATH\"; "
            + "export WATCHTOWER_CONFIG_PATH; unset WATCHTOWER_SESSION_CONFIG_PATH; exec \"$@\"' sh \(agent)")
        withExtendedLifetime(session) {}
    }

    func testARelaunchUsesANewRunOnANewConnection() async throws {
        let (session, first) = try await startedSession()
        let firstRun = try XCTUnwrap(session.key?.run)
        first.push(.json(.exit, SessionHostExit(code: 0)))
        session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme", rowID: 7))
        await session.connecting?.value
        let second = try XCTUnwrap(transports.last)
        XCTAssertFalse(second === first)
        let request = try second.sent[1].decoded(SessionHostLaunchRequest.self)
        XCTAssertNotEqual(request.run, firstRun)
    }

    func testOutputIsFedAndOwnerInputGoesToHost() async throws {
        let (session, transport) = try await startedSession()
        var ownerInputs: [[UInt8]] = []
        session.onOwnerInput = { ownerInputs.append($0) }
        try launched(transport, session: session)
        XCTAssertEqual(session.pid, 5150)

        transport.push(SessionHostFrame(type: .output, payload: Array("x".utf8)))
        let view = try terminalView(session)
        XCTAssertEqual(view.getTerminal().getLine(row: 0)?.translateToString(trimRight: true), "x")

        session.sendInput([0x61])
        XCTAssertEqual(transport.sent(.input).last?.payload, [0x61])
        XCTAssertTrue(ownerInputs.isEmpty)

        view.send(source: view, data: [0x62][...])
        XCTAssertEqual(transport.sent(.input).last?.payload, [0x62])
        XCTAssertEqual(ownerInputs, [[0x62]])
    }

    func testInputOverOneMiBIsSplit() async throws {
        let (session, transport) = try await startedSession()
        session.sendInput([UInt8](repeating: 0x61, count: SessionHostFrame.maxPayload + 10))
        XCTAssertEqual(transport.sent(.input).map(\.payload.count), [SessionHostFrame.maxPayload, 10])
    }

    /// Before the host reported the launch, the app's input goes as plain
    /// `input`: an `inputTo` refused then would read as the launch failing.
    func testAppInputBeforeTheLaunchIsReportedGoesAsInput() async throws {
        let (session, transport) = try await startedSession()
        session.sendInput([0x1B])
        XCTAssertEqual(transport.sent(.input).map(\.payload), [[0x1B]])
        XCTAssertTrue(transport.sent(.inputTo).isEmpty)
    }

    /// A large `inputTo` is split so each frame, base64 and JSON included,
    /// stays within the host's limit; the bytes arrive whole and in order.
    func testInputToOverTheFrameLimitIsSplit() async throws {
        let (session, transport) = try await startedSession()
        try launched(transport, session: session, launch: 2)
        let bytes = (0..<(HostedTerminalSession.inputToChunk + 10)).map { UInt8(truncatingIfNeeded: $0) }
        session.sendInput(bytes)
        let frames = transport.sent(.inputTo)
        XCTAssertEqual(frames.count, 2)
        XCTAssertTrue(frames.allSatisfy { $0.payload.count <= SessionHostFrame.maxPayload })
        let sent = try frames.flatMap { try Array($0.decoded(SessionHostInputTo.self).data) }
        XCTAssertEqual(sent, bytes)
        XCTAssertTrue(transport.sent(.input).isEmpty)
    }

    func testAResizeGoesToTheHost() async throws {
        let (session, transport) = try await startedSession()
        let view = try terminalView(session)
        view.setFrameSize(NSSize(width: 400, height: 200))
        let resize = try XCTUnwrap(transport.sent(.resize).last).decoded(SessionHostResize.self)
        XCTAssertEqual(resize, SessionHostResize(cols: view.getTerminal().cols, rows: view.getTerminal().rows))
        let count = transport.sent(.resize).count
        view.setFrameSize(NSSize(width: 400, height: 200))
        XCTAssertEqual(transport.sent(.resize).count, count, "an unchanged grid sends nothing")
    }

    func testExitFrameReportsCodeAndForgets() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        transport.push(.json(.exit, SessionHostExit(code: 3)))
        XCTAssertEqual(exits, [3])
        XCTAssertFalse(session.neverStarted, "a run the host took is the session's own")
        XCTAssertTrue(transport.closed)
        // Output after Exit is ignored.
        transport.push(SessionHostFrame(type: .output, payload: Array("late".utf8)))
        XCTAssertEqual(try terminalView(session).getTerminal().getLine(row: 0)?.translateToString(trimRight: true), "")

        let control = transports[0]
        await waitUntil { !control.sent(.forget).isEmpty }
        let forget = try XCTUnwrap(control.sent(.forget).first).decoded(SessionHostAttachRequest.self)
        XCTAssertEqual(forget, session.key)
    }

    func testAnExitBySignalReportsNil() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transport.push(SessionHostFrame(type: .exit, payload: Array(#"{"code":null}"#.utf8)))
        XCTAssertEqual(exits, [nil])
        XCTAssertFalse(session.neverStarted, "the host reported the run's exit")
    }

    func testAConnectionLostBeforeLaunchedReportsNilExit() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transport.hangUp()
        transport.hangUp()
        XCTAssertEqual(exits, [nil])
        XCTAssertTrue(session.neverStarted, "the host never took the run")
        XCTAssertNil(session.recovering, "an unbound run is not looked up")
        XCTAssertTrue(transports[0].sent(.list).isEmpty)
    }

    /// The host no longer lists the run: it is gone, nothing to forget.
    func testTransportCloseReportsNilExit() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        transport.hangUp()
        await session.recovering?.value
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports[0].sent(.list).count, 1)
        XCTAssertTrue(transports[0].sent(.forget).isEmpty, "a lost connection forgets nothing")
    }

    /// A dropped connection (a slow reader, a takeover) of a run still
    /// going reattaches it on a fresh connection; nothing is reported.
    func testADroppedRunStillRunningIsReattached() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)
        transports[0].listed = [info]
        transport.hangUp()
        await session.recovering?.value
        await session.connecting?.value
        XCTAssertTrue(exits.isEmpty)
        let fresh = try XCTUnwrap(transports.last)
        XCTAssertFalse(fresh === transport)
        XCTAssertEqual(fresh.sent.map(\.type), [.hello, .attach])
        XCTAssertEqual(try fresh.sent[1].decoded(SessionHostAttachRequest.self), key)
        fresh.push(.json(.attached, info))
        fresh.push(SessionHostFrame(type: .output, payload: Array("y".utf8)))
        XCTAssertEqual(try terminalView(session).getTerminal().getLine(row: 0)?.translateToString(trimRight: true), "y")

        XCTAssertEqual(session.hostLink, .connected)
        XCTAssertTrue(clock.pauses.isEmpty, "the first look-up of an outage goes at once")
        fresh.hangUp()
        await session.settled()
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(transports[0].sent(.list).count, 2)
        let second = try XCTUnwrap(transports.last)
        XCTAssertFalse(second === fresh)
        XCTAssertEqual(second.sent.map(\.type), [.hello, .attach], "the second drop reattaches too")
        session.detachFromHost()
    }

    /// Another app instance attached the run: the pane says so and lets go,
    /// with no reattach, no exit and no forget; closing it signals nothing.
    func testATakenOverRunIsNeitherReattachedNorReported() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        transports[0].listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)]

        transport.push(.json(.error, SessionHostErrorMessage(message: SessionHostErrorMessage.takenOver)))
        transport.hangUp()

        XCTAssertNil(session.recovering, "a taken-over run is not looked up")
        XCTAssertTrue(exits.isEmpty)
        XCTAssertTrue(transport.closed)
        XCTAssertEqual(transports.count, 2, "no reattach connection")
        XCTAssertTrue(transports[0].sent(.list).isEmpty)
        XCTAssertTrue(transports[0].sent(.forget).isEmpty)
        XCTAssertEqual(session.pid, 0)
        let terminal = try terminalView(session).getTerminal()
        let text = (0..<terminal.rows).compactMap { terminal.getLine(row: $0)?.translateToString(trimRight: true) }.joined(separator: "\n")
        XCTAssertTrue(text.contains("[Watchtower] Another Watchtower window took this session over."), text)
        session.sendInput([0x61])
        XCTAssertTrue(transport.sent(.input).isEmpty)
    }

    /// #1086: a long session's connection can drop more than once; every
    /// drop of a run the host still runs is reattached, nothing reported.
    func testTwoDropsInOneRunBothReattach() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)
        transports[0].listed = [info]

        for drop in 1...2 {
            try XCTUnwrap(transports.last).hangUp()
            await session.settled()
            let fresh = try XCTUnwrap(transports.last)
            XCTAssertEqual(fresh.sent.map(\.type), [.hello, .attach], "drop \(drop) reattaches")
            XCTAssertEqual(session.hostLink, .reconnecting, "disconnected until the host answers")
            fresh.push(.json(.attached, info))
            XCTAssertEqual(session.hostLink, .connected)
        }
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(transports.count, 4, "control, launch, two reattaches")
        XCTAssertEqual(session.pid, 5150)
        session.detachFromHost()
    }

    /// A reattach dropped before Attached is tried again after a pause
    /// while the host lists the run running: never an exit.
    func testAReattachDroppedBeforeAttachedIsRetried() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        transports[0].listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)]
        transport.hangUp()
        await session.settled()
        try XCTUnwrap(transports.last).hangUp()
        await session.settled()

        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(transports[0].sent(.list).count, 2)
        XCTAssertEqual(try XCTUnwrap(transports.last).sent.map(\.type), [.hello, .attach])
        XCTAssertEqual(clock.pauses, [.milliseconds(500)])
        XCTAssertEqual(session.hostLink, .reconnecting)
        session.detachFromHost()
    }

    /// The pauses grow while the host does not answer and start over once
    /// a reattach is answered.
    func testTheRetryPauseResetsAfterAttached() async throws {
        let (session, transport) = try await startedSession()
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)
        let control = transports[0]
        control.listed = [info]

        control.failedLists = 3
        transport.hangUp()
        await session.settled()
        XCTAssertEqual(clock.pauses, [.milliseconds(500), .seconds(1), .seconds(2)])
        try XCTUnwrap(transports.last).push(.json(.attached, info))

        clock.advance(by: HostedTerminalSession.stableAfter)
        clock.clearPauses()
        control.failedLists = 1
        try XCTUnwrap(transports.last).hangUp()
        await session.settled()
        XCTAssertEqual(clock.pauses, [.milliseconds(500)], "the outage before is over: the pauses start over")
        XCTAssertEqual(try XCTUnwrap(transports.last).sent.map(\.type), [.hello, .attach])
        session.detachFromHost()
    }

    /// A drop soon after a reattach continues the outage: the pauses keep
    /// growing, so a run dropped again and again under load is not
    /// replayed in a tight loop.
    func testAQuickRedropKeepsThePause() async throws {
        let (session, transport) = try await startedSession()
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)
        let control = transports[0]
        control.listed = [info]
        control.failedLists = 2
        transport.hangUp()
        await session.settled()
        XCTAssertEqual(clock.pauses, [.milliseconds(500), .seconds(1)])
        try XCTUnwrap(transports.last).push(.json(.attached, info))

        clock.advance(by: .seconds(1))
        clock.clearPauses()
        try XCTUnwrap(transports.last).hangUp()
        await session.settled()
        XCTAssertEqual(clock.pauses, [.seconds(2)], "dropped again within stableAfter: the same outage")
        XCTAssertEqual(try XCTUnwrap(transports.last).sent.map(\.type), [.hello, .attach])
        session.detachFromHost()
    }

    /// A host that cannot answer is never an exit: the pane stays
    /// disconnected, the automatic retries stop at `reconnectGiveUp`, and
    /// the owner's Reconnect later reattaches the run.
    func testAListFailureIsDisconnectedNotAnExitAndReconnectReattaches() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        var links: [HostedTerminalSession.HostLink] = []
        session.onHostLinkChange = { links.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)
        let control = transports[0]
        control.listed = [info]
        control.failedLists = 1000

        transport.hangUp()
        await session.settled()

        let reason = SessionHostError.host("list failed").localizedDescription
        XCTAssertTrue(exits.isEmpty, "no answer is not an exit")
        XCTAssertEqual(session.hostLink, .lost(reason), "the last reason goes on the bar")
        XCTAssertEqual(links, [.reconnecting, .lost(reason)])
        XCTAssertEqual(transports.count, 2, "nothing reattached")
        let waited = clock.pauses.reduce(Duration.zero, +)
        XCTAssertGreaterThanOrEqual(waited, HostedTerminalSession.reconnectGiveUp, "wall time from the outage's start")
        XCTAssertLessThan(waited, HostedTerminalSession.reconnectGiveUp + HostedTerminalSession.maxReconnectDelay)
        XCTAssertTrue(clock.pauses.allSatisfy { $0 <= HostedTerminalSession.maxReconnectDelay })
        XCTAssertEqual(session.pid, 5150, "a close still reaches the run")

        control.failedLists = 0
        session.reconnectNow()
        await session.settled()
        let fresh = try XCTUnwrap(transports.last)
        XCTAssertEqual(fresh.sent.map(\.type), [.hello, .attach])
        fresh.push(.json(.attached, info))
        XCTAssertEqual(links, [.reconnecting, .lost(reason), .reconnecting, .connected])
        XCTAssertTrue(exits.isEmpty)
        session.detachFromHost()
    }

    /// A reattach the host refuses (the run went meanwhile) asks the list
    /// again; a run it no longer lists is gone.
    func testARefusedReattachLooksTheRunUpAgain() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        transports[0].listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)]
        transport.hangUp()
        await session.settled()

        transports[0].listed = []
        try XCTUnwrap(transports.last).push(.json(.error, SessionHostErrorMessage(message: "no such session")))
        await session.settled()

        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports[0].sent(.list).count, 2)
        XCTAssertEqual(session.hostLink, .connected, "an ended run is not disconnected")
        XCTAssertFalse(session.neverStarted, "the run did run before its connection was lost")
    }

    /// The host refusing the reattach of a run it lists running the same
    /// way, again and again, stops the retries with its message on the bar.
    func testARepeatedRefusalStopsTheRetriesWithTheMessage() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        transports[0].listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)]
        transport.hangUp()
        await session.settled()
        for _ in 0..<HostedTerminalSession.refusalsBeforeLost {
            try XCTUnwrap(transports.last).push(.json(.error, SessionHostErrorMessage(message: "attach: busy")))
            await session.settled()
        }
        XCTAssertEqual(session.hostLink, .lost("attach: busy"))
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(transports[0].sent(.list).count, HostedTerminalSession.refusalsBeforeLost)
    }

    /// No host answers at all inside a look-up (`ensureRunning` is false:
    /// the control connection is gone and nothing can be started): never
    /// an exit, retried until the pane reads `.lost`.
    func testAHostThatCannotBeStartedIsNotAnExit() async throws {
        let client = makeClient(cli: nil)
        _ = await client.ensureRunning()
        let session = HostedTerminalSession(client: client)
        clock.drive(session)
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme", rowID: 7))
        await session.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        try launched(transport, session: session)
        openErrors = Array(repeating: CocoaError(.fileNoSuchFile), count: 500)
        transports[0].hangUp()
        transport.hangUp()
        await session.settled()

        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(session.hostLink, .lost(SessionHostError.disconnected.localizedDescription))
        XCTAssertTrue(transports.allSatisfy { $0.sent(.attach).isEmpty }, "nothing to reattach to")
        XCTAssertTrue(spawned.isEmpty, "no CLI: no host started")
    }

    /// A disconnected run is stopped with the host's Stop on the control
    /// connection, naming its run and launch; it is then looked up until it
    /// ended, its exit reported and the run forgotten.
    func testStoppingADisconnectedRunUsesTheHostsStopAndForgetsIt() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session, launch: 4)
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        control.failedLists = 1000
        transport.hangUp()
        await session.settled()
        XCTAssertEqual(session.hostLink, .lost(SessionHostError.host("list failed").localizedDescription))

        control.failedLists = 0
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: true, code: 0)]
        let stopped = await session.requestStop()
        await session.settled()

        XCTAssertTrue(stopped)
        XCTAssertEqual(try control.sent(.stop).map { try $0.decoded(SessionHostStopRequest.self) },
                       [SessionHostStopRequest(row: key.row, run: key.run, launch: 4)])
        XCTAssertTrue(session.exitRequested, "the owner's stop: no PROJ-18 cleanup")
        XCTAssertEqual(exits, [0])
        XCTAssertEqual(session.hostLink, .connected)
        await waitUntil { !control.sent(.forget).isEmpty }
        XCTAssertEqual(try control.sent(.forget).first?.decoded(SessionHostAttachRequest.self), key)
        XCTAssertTrue(signals.isEmpty)
    }

    /// A disconnected run's pid is signalled only while the host lists the
    /// run running with that pid: the child may be reaped and its pid reused.
    func testADisconnectedRunsPidIsSignalledOnlyWhenTheHostVouchesForIt() async throws {
        let (session, transport) = try await startedSession()
        try launched(transport, session: session, launch: 1)
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        control.failedLists = 1000
        transport.hangUp()
        await session.settled()
        control.failedLists = 0

        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil)]
        let vouched = await session.signalablePID()
        XCTAssertEqual(vouched, 5150)
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 6000, startedAtMs: 1, exited: false, code: nil)]
        let otherPID = await session.signalablePID()
        XCTAssertEqual(otherPID, 0)
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: true, code: 0)]
        let reaped = await session.signalablePID()
        XCTAssertEqual(reaped, 0)
        control.failedLists = 1
        let unknown = await session.signalablePID()
        XCTAssertEqual(unknown, 0, "the host cannot vouch: no signal")
        session.detachFromHost()
    }

    /// Closing a disconnected run (its view let go of) stops the
    /// reconnects; once the host lists the run exited it is forgotten.
    func testDetachingADisconnectedRunStopsReconnectingAndForgetsIt() async throws {
        let (session, transport) = try await startedSession()
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        control.failedLists = 1000
        transport.hangUp()
        await session.settled()

        control.failedLists = 0
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: true, code: nil)]
        session.onExit = nil
        session.detach()
        await session.settled()
        let lists = control.sent(.list).count
        session.reconnectNow()
        await session.settled()

        XCTAssertEqual(control.sent(.list).count, lists, "no reconnect after the close")
        XCTAssertEqual(session.hostLink, .connected)
        await waitUntil { !control.sent(.forget).isEmpty }
        XCTAssertEqual(try control.sent(.forget).first?.decoded(SessionHostAttachRequest.self), key)
        XCTAssertEqual(transports.count, 2, "nothing reattached")
    }

    func testADroppedRunThatExitedReportsItsCodeAndForgets() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        let key = try XCTUnwrap(session.key)
        transports[0].listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: true, code: 2)]
        transport.hangUp()
        await session.recovering?.value
        XCTAssertEqual(exits, [2])
        let control = transports[0]
        await waitUntil { !control.sent(.forget).isEmpty }
        XCTAssertEqual(try control.sent(.forget).first?.decoded(SessionHostAttachRequest.self), key)
    }

    /// The replay re-runs a device-attributes query: its answer must not
    /// reach the program; once the replay is in, the terminal answers again.
    func testTerminalRepliesDuringTheReplayAreDropped() async throws {
        let client = await connectedClient()
        let session = HostedTerminalSession(client: client)
        var release: (() -> Void)?
        session.sleep = { _ in await withCheckedContinuation { release = $0.resume } }
        let info = SessionHostSessionInfo(row: 4, run: "run-a", pid: 777, startedAtMs: 1, exited: false, code: nil)
        session.attach(info)
        await session.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        transport.push(.json(.attached, info))
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[c".utf8)))
        XCTAssertTrue(transport.sent(.input).isEmpty, "a replayed query is not answered")
        session.sendInput([0x61])
        XCTAssertEqual(transport.sent(.input).map(\.payload), [[0x61]], "the app's own input still goes")

        await waitUntil { release != nil }
        release?()
        let view = try terminalView(session)
        await waitUntil { !view.dropsTerminalReplies }
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[c".utf8)))
        XCTAssertEqual(transport.sent(.input).count, 2, "a live query is answered")
    }

    func testALaunchRefusedByTheHostEndsTheRun() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transport.push(.json(.error, SessionHostErrorMessage(message: "fork/exec /bin/zsh: no such file")))
        XCTAssertEqual(exits, [nil])
        XCTAssertTrue(transport.closed)
    }

    /// The host refused the launch because another client (the daemon's
    /// wake) launched the row first: the pane attaches that run on a new
    /// connection, with no error line and no exit.
    func testALaunchRefusedAsRowRunningAttachesTheLiveRun() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transport.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row 7 already running run \"wake-run\"",
            code: SessionHostErrorMessage.rowRunning, run: "wake-run"
        )))
        await session.connecting?.value
        XCTAssertTrue(exits.isEmpty)
        XCTAssertTrue(transport.closed)
        let fresh = try XCTUnwrap(transports.last)
        XCTAssertFalse(fresh === transport)
        XCTAssertEqual(fresh.sent.map(\.type), [.hello, .attach])
        let live = SessionHostAttachRequest(row: 7, run: "wake-run")
        XCTAssertEqual(try fresh.sent[1].decoded(SessionHostAttachRequest.self), live)
        XCTAssertEqual(session.key, live)
        fresh.push(.json(.attached, SessionHostSessionInfo(
            row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
        )))
        XCTAssertEqual(session.pid, 4242)
        XCTAssertEqual(session.hostLink, .connected)
        let terminal = try terminalView(session).getTerminal()
        let text = (0..<terminal.rows).compactMap { terminal.getLine(row: $0)?.translateToString(trimRight: true) }.joined()
        XCTAssertFalse(text.contains("[Watchtower]"), text)
        session.detachFromHost()
    }

    /// A row_running refusal with no run named (a malformed reply) ends the
    /// run as any refused launch does.
    func testARowRunningRefusalWithoutARunEndsTheRun() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transport.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row 7 already running", code: SessionHostErrorMessage.rowRunning
        )))
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no attach")
    }

    func testAnUnreachableHostEndsTheRun() async throws {
        let session = HostedTerminalSession(client: await connectedClient())
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        openErrors = [CocoaError(.fileNoSuchFile)]
        session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp", rowID: 1))
        await session.connecting?.value
        XCTAssertEqual(exits, [nil])
        let terminal = try terminalView(session).getTerminal()
        let text = (0..<terminal.rows).compactMap { terminal.getLine(row: $0)?.translateToString(trimRight: true) }.joined()
        XCTAssertTrue(text.contains("[Watchtower] could not reach the session host"), text)
    }

    func testReattachedSessionReportsBracketedPaste() async throws {
        let session = HostedTerminalSession(client: await connectedClient())
        var release: (() -> Void)?
        session.sleep = { _ in await withCheckedContinuation { release = $0.resume } }
        let info = SessionHostSessionInfo(row: 4, run: "run-a", pid: 777, startedAtMs: 1, exited: false, code: nil)
        session.attach(info)
        await session.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        XCTAssertEqual(transport.sent.map(\.type), [.hello, .attach])
        XCTAssertEqual(try transport.sent[1].decoded(SessionHostAttachRequest.self), SessionHostAttachRequest(row: 4, run: "run-a"))
        XCTAssertEqual(session.pid, 777)
        XCTAssertFalse(session.bracketedPasteMode)
        transport.push(.json(.attached, info))
        // One column narrower at once; the real size only after the
        // replay's quiet period, so the child sees a real change.
        let terminal = try terminalView(session).getTerminal()
        let resizes = { try transport.sent(.resize).map { try $0.decoded(SessionHostResize.self) } }
        XCTAssertEqual(try resizes(), [SessionHostResize(cols: terminal.cols - 1, rows: terminal.rows)])
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[?2004h".utf8)))
        XCTAssertTrue(session.bracketedPasteMode)
        // Board #1271: mouse reporting follows the program's mouse mode.
        let view = try terminalView(session)
        XCTAssertFalse(view.allowMouseReporting)
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[?1000h".utf8)))
        XCTAssertTrue(view.allowMouseReporting)
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[?1000l".utf8)))
        XCTAssertFalse(view.allowMouseReporting)

        await waitUntil { release != nil }
        XCTAssertEqual(try resizes().count, 1, "the real size waits for the quiet period")
        release?()
        await waitUntil { transport.sent(.resize).count == 2 }
        XCTAssertEqual(try resizes(), [
            SessionHostResize(cols: terminal.cols - 1, rows: terminal.rows),
            SessionHostResize(cols: terminal.cols, rows: terminal.rows)
        ])
    }

    /// An exited run's pid may be reused: the session never holds it, so a
    /// close before the Exit arrives signals nothing.
    func testAttachingAnExitedRunHoldsNoPid() async throws {
        let session = HostedTerminalSession(client: await connectedClient())
        let info = SessionHostSessionInfo(row: 4, run: "run-a", pid: 777, startedAtMs: 1, exited: true, code: 0)
        session.attach(info)
        XCTAssertEqual(session.pid, 0)
        await session.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        transport.push(.json(.attached, info))
        XCTAssertEqual(session.pid, 0)
        session.detach()
        XCTAssertTrue(signals.isEmpty)
    }

    func testAttachingAnExitedRunReportsItsExitAndForgets() async throws {
        let session = HostedTerminalSession(client: await connectedClient())
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        let info = SessionHostSessionInfo(row: 4, run: "run-a", pid: 777, startedAtMs: 1, exited: true, code: 0)
        session.attach(info)
        await session.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        transport.push(.json(.attached, info))
        transport.push(.json(.exit, SessionHostExit(code: 0)))
        XCTAssertEqual(exits, [0])
        XCTAssertTrue(transport.sent(.resize).isEmpty)
        let control = transports[0]
        await waitUntil { !control.sent(.forget).isEmpty }
        XCTAssertEqual(try control.sent(.forget).first?.decoded(SessionHostAttachRequest.self), SessionHostAttachRequest(row: 4, run: "run-a"))
    }

    func testDetachFromHostNeverReportsExit() async throws {
        let (session, transport) = try await startedSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        try launched(transport, session: session)
        session.detachFromHost()
        XCTAssertTrue(transport.closed)
        XCTAssertNil(session.onExit)
        transport.push(.json(.exit, SessionHostExit(code: 0)))
        transport.hangUp()
        XCTAssertTrue(exits.isEmpty)
        XCTAssertTrue(transport.sent(.input).isEmpty)
        session.sendInput([0x61])
        XCTAssertTrue(transport.sent(.input).isEmpty)
    }

    /// Closed before the host reported the pid: the app could not hang the
    /// group up, so the session does once the pid arrives.
    func testDetachBeforeLaunchedHangsUpOnceThePidArrives() async throws {
        let (session, transport) = try await startedSession()
        session.detach()
        try launched(transport, session: session, pid: 4321)
        XCTAssertEqual(signals.map(\.0), [4321])
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
    }

    /// Closed before a row_running refusal: the pane attaches the live run
    /// and hangs it up once its pid arrives, as a closed launch would be.
    func testDetachBeforeARowRunningRefusalHangsUpTheAttachedRun() async throws {
        let (session, transport) = try await startedSession()
        session.detach()
        transport.push(rowRunning("wake-run"))
        await session.connecting?.value
        let live = try XCTUnwrap(transports.last)
        XCTAssertEqual(live.sent.map(\.type), [.hello, .attach])
        live.push(.json(.attached, SessionHostSessionInfo(
            row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
        )))
        XCTAssertEqual(signals.map(\.0), [4242])
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
    }

    private func rowRunning(_ run: String) -> SessionHostFrame {
        .json(.error, SessionHostErrorMessage(
            message: "launch: session row 7 already running run \"\(run)\"", code: SessionHostErrorMessage.rowRunning, run: run
        ))
    }

    /// The row's run mark, as an agent's runs write it.
    @MainActor
    private final class FakeRunMark {
        var value: String?
        var unreadable = false
        private(set) var reads = 0
        init(_ value: String?) { self.value = value }
        func read() throws -> String? {
            reads += 1
            if unreadable { throw WorkbenchCLIError.refused("the database is busy") }
            return value
        }
    }

    /// A Start fresh session; `calls` counts its hooks. `holdStop` holds
    /// the winner's stop until `calls.stopGate` resumes; `reclaimed` is the
    /// row's answer to the retry's reclaim; `stopFailure` is the stop's
    /// answer (nil: the winner stopped); `owns` is the row's answer to
    /// `stillOwns` (false: launched since Start fresh). `unread`: from the
    /// stop on, the row can neither be read nor written.
    private func freshSession(
        holdStop: Bool = false,
        reclaimed: Bool = true,
        stopFailure: String? = nil,
        owns: Bool = true,
        unread: Bool = false,
        undoFailure: String? = nil,
        mark: FakeRunMark? = nil,
        prepare: (@MainActor (FreshCalls) async throws -> TerminalLaunch)? = nil
    ) async throws -> (HostedTerminalSession, FakeSessionHostTransport, FreshCalls) {
        let calls = FreshCalls()
        let session = HostedTerminalSession(client: await connectedClient())
        clock.drive(session)
        session.freshStart = .init(
            stillOwns: {
                if calls.unreadable { throw WorkbenchCLIError.refused("the database is busy") }
                return owns && !calls.launchedByAnother
            },
            stopLive: { run in
                calls.stops += 1
                calls.stoppedRuns.append(run)
                if holdStop { await withCheckedContinuation { calls.stopGate = $0 } }
                calls.stopCancelled = Task.isCancelled
                calls.stopDone = true
                return stopFailure
            },
            reclaim: { [weak self] in
                if unread { throw WorkbenchCLIError.refused("the database is busy") }
                calls.transportsAtReclaim.append(self?.transports.count ?? -1)
                return reclaimed
            },
            undo: {
                calls.undos += 1
                if let undoFailure { throw WorkbenchCLIError.refused(undoFailure) }
            }
        )
        if let mark { session.runMark = { try mark.read() } }
        if let prepare { session.freshStart?.prepare = { try await prepare(calls) } }
        session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme",
                                     environment: ["WATCHTOWER_TERMINAL_SESSION_ID=7"], rowID: 7))
        await session.connecting?.value
        return (session, try XCTUnwrap(transports.last), calls)
    }

    private func paneText(_ session: HostedTerminalSession) throws -> String {
        let terminal = try terminalView(session).getTerminal()
        return (0..<terminal.rows).compactMap { terminal.getLine(row: $0)?.translateToString(trimRight: true) }.joined()
    }

    /// Start fresh refused because a wake won the row (#2965): the old
    /// conversation is not attached; the winning run is stopped and the
    /// fresh launch goes once more, under a new run token.
    func testAStartFreshRefusedAsRowRunningStopsTheWinnerAndLaunchesAgain() async throws {
        let (session, first, calls) = try await freshSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        let firstKey = try XCTUnwrap(session.key)
        first.push(rowRunning("wake-run"))
        XCTAssertTrue(first.closed)
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        XCTAssertEqual(calls.stops, 1)
        XCTAssertEqual(calls.stoppedRuns, ["wake-run"], "only the run the refusal named is stopped")
        XCTAssertEqual(calls.transportsAtReclaim, [2], "the row is taken back once, before the retry launches")
        let retry = try XCTUnwrap(transports.last)
        XCTAssertEqual(retry.sent.map(\.type), [.hello, .launch], "launched again, never attached")
        XCTAssertNotEqual(session.key, firstKey)
        try launched(retry, session: session, pid: 5151)
        XCTAssertEqual(session.pid, 5151)
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(calls.undos, 0)
        XCTAssertFalse(try paneText(session).contains("[Watchtower]"))
        session.detachFromHost()
    }

    private func preparedLaunch(_ id: String) -> TerminalLaunch {
        TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme",
                       environment: ["WATCHTOWER_TERMINAL_SESSION_ID=7", "PREPARED_FOR=\(id)"], rowID: 7)
    }

    /// The winner's launch may have had the session's files prepared for its
    /// own conversation: the retry runs what is prepared again once the row
    /// is taken back, never the launch the host refused.
    func testAStartFreshRetryRunsWhatIsPreparedAgain() async throws {
        let (session, first, calls) = try await freshSession { [self] calls in
            calls.reclaimsAtPrepare.append(calls.transportsAtReclaim.count)
            return preparedLaunch("fresh")
        }
        XCTAssertTrue(calls.reclaimsAtPrepare.isEmpty, "the first launch was prepared by its caller")
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value

        XCTAssertEqual(calls.reclaimsAtPrepare, [1], "once, after the row is taken back")
        let sent = try XCTUnwrap(transports.last?.sent(.launch).first).decoded(SessionHostLaunchRequest.self)
        XCTAssertTrue(sent.env.contains("PREPARED_FOR=fresh"), "\(sent.env)")
        XCTAssertEqual(calls.undos, 0)
        session.detachFromHost()
    }

    /// The retry's files could not be prepared: nothing launches, the
    /// replaced conversation comes back and the pane says why.
    func testAStartFreshRetryThatCannotBePreparedUndoes() async throws {
        let (session, first, calls) = try await freshSession { _ in
            throw WorkbenchCLIError.refused("the plugin could not be made")
        }
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { !exits.isEmpty && calls.undos == 1 }

        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no relaunch")
        let text = try paneText(session)
        XCTAssertTrue(text.contains("Start fresh did not happen: the plugin could not be made"), text)
        XCTAssertFalse(text.contains(HostedTerminalSession.freshRefusedLine), "one reason, the true one")
    }

    /// The pane closed while the retry's files are prepared: nothing
    /// launches, and the replaced conversation comes back.
    func testAStartFreshClosedWhileTheRetryIsPreparedLaunchesNothing() async throws {
        let (session, first, calls) = try await freshSession { [self] calls in
            await withCheckedContinuation { calls.prepareGate = $0 }
            return preparedLaunch("fresh")
        }
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { calls.prepareGate != nil }
        session.detach()
        calls.prepareGate?.resume()
        await waitBounded { !exits.isEmpty && calls.undos == 1 }

        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no relaunch")
    }

    /// Another launch of the row while the retry's files are prepared: they
    /// may be prepared for its conversation. It has the row: nothing is
    /// launched, nothing undone.
    func testAStartFreshRetryLosesToALaunchDuringItsPrepare() async throws {
        let (session, first, calls) = try await freshSession { [self] calls in
            calls.launchedByAnother = true
            return preparedLaunch("another")
        }
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { !exits.isEmpty }

        XCTAssertEqual(transports.count, 2, "no relaunch")
        XCTAssertEqual(calls.undos, 0, "the newer launch decides the conversation")
        XCTAssertTrue(try paneText(session).contains(HostedTerminalSession.freshRefusedLine))
    }

    /// The row cannot be read or written once the winner is stopped: that is
    /// not a row lost to another launch. The pane says why, and the replaced
    /// conversation comes back.
    func testAStartFreshRetryThatCannotReadTheRowUndoes() async throws {
        for unread in [true, false] {
            transports = []
            let (session, first, calls) = try await freshSession(unread: unread) { [self] calls in
                calls.unreadable = true
                return preparedLaunch("fresh")
            }
            var exits: [Int32?] = []
            session.onExit = { exits.append($0) }
            first.push(rowRunning("wake-run"))
            await waitBounded { !exits.isEmpty && calls.undos == 1 }

            XCTAssertEqual(calls.stops, 1)
            XCTAssertEqual(exits, [nil])
            XCTAssertTrue(transports.last === first, "no relaunch")
            let text = try paneText(session)
            XCTAssertTrue(text.contains("Start fresh did not happen: the database is busy"), text)
            XCTAssertFalse(text.contains(HostedTerminalSession.freshRefusedLine), "one reason, the true one")
        }
    }

    /// A row that cannot be read before the stop is unproven: the running
    /// session is never stopped for it, and the row goes back to its
    /// conversation (the undo itself yields to a newer launch).
    func testAStartFreshRefusedOverAnUnreadableRowStopsNothing() async throws {
        let (session, first, calls) = try await freshSession()
        calls.unreadable = true
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        XCTAssertEqual(calls.stops, 0)
        XCTAssertEqual(transports.last?.sent.map(\.type), [.hello, .attach])
        await waitBounded { calls.undos == 1 }
        XCTAssertEqual(calls.undos, 1)
        session.detachFromHost()
    }

    /// The host ran the launch, but the run ended without its mark on the row,
    /// whatever its code: no agent ran. The replaced conversation comes back,
    /// once, and the end is no session's end (no cleanup). An older run's mark
    /// is not this run's. A run that marked itself ends as any other, the code
    /// of an unmarked run included: nothing is undone.
    func testAStartFreshWhoseRunLeftNoMarkUndoes() async throws {
        for (code, marks) in [(119, false), (1, false), (119, true), (1, true)] {
            for old in ["100", nil] {
                let mark = FakeRunMark(old)
                let (session, first, calls) = try await freshSession(mark: mark)
                var exits: [Int32?] = []
                session.onExit = { [weak session] in
                    exits.append($0)
                    XCTAssertEqual(session?.neverStarted, !marks)
                }
                try launched(first, session: session)
                XCTAssertFalse(session.neverStarted)
                XCTAssertEqual(session.runRecord, .pending)
                if marks { mark.value = "200" }
                first.push(.json(.exit, SessionHostExit(code: code)))
                XCTAssertEqual(exits, [Int32(code)])
                if !marks { await waitBounded { calls.undos == 1 } }
                for _ in 0..<5 { await Task.yield() }
                XCTAssertEqual(calls.undos, marks ? 0 : 1)
                mark.value = "300"
                XCTAssertEqual(session.runRecord, marks ? .recorded : .missing, "the answer stays: a later run's mark is not this run's")
            }
        }
    }

    /// The row cannot be read when the run ends: the code of a run that could
    /// not mark itself is all there is to go by, and any other code says
    /// nothing.
    func testAnUnreadableRowFallsBackToTheCode() async throws {
        for (code, record) in [(119, SessionRunRecord.missing), (1, .unknown)] {
            let mark = FakeRunMark(nil)
            let (session, first, calls) = try await freshSession(mark: mark)
            try launched(first, session: session)
            mark.unreadable = true
            first.push(.json(.exit, SessionHostExit(code: code)))
            XCTAssertEqual(session.runRecord, record)
            for _ in 0..<5 { await Task.yield() }
            XCTAssertEqual(calls.undos, record == .missing ? 1 : 0)
        }
    }

    /// Another agent's runs leave no mark: its 119 is its own exit, and a
    /// Start fresh stays on its conversation.
    func testAnotherAgentsExitWithThatCodeUndoesNothing() async throws {
        let (session, first, calls) = try await freshSession()
        try launched(first, session: session)
        first.push(.json(.exit, SessionHostExit(code: 119)))
        for _ in 0..<5 { await Task.yield() }
        XCTAssertFalse(session.neverStarted)
        XCTAssertEqual(session.runRecord, .unknown)
        XCTAssertEqual(calls.undos, 0)
    }

    /// A launch that never reached the host is no unmarked run: the pane has
    /// its own reason.
    func testALaunchThatNeverReachedTheHostIsUnreached() async throws {
        let (session, first, _) = try await freshSession(mark: FakeRunMark("100"))
        first.push(.json(.error, SessionHostErrorMessage(message: "launch: no shell")))
        XCTAssertTrue(session.neverStarted)
        XCTAssertEqual(session.runRecord, .unreached)
    }

    /// A first Start fresh lost before Launched whose run marked itself and
    /// ended with its host: the agent ran on the new conversation, which
    /// stays. Without a new mark the launch never happened.
    func testALostStartFreshWhoseRunMarkedItselfUndoesNothing() async throws {
        for marks in [true, false] {
            transports = []
            let mark = FakeRunMark("100")
            let (session, first, calls) = try await freshSession(mark: mark)
            var exits: [Int32?] = []
            session.onExit = { [weak session] in
                exits.append($0)
                XCTAssertEqual(session?.neverStarted, !marks)
            }
            if marks { mark.value = "200" }
            transports[0].listed = []
            first.hangUp()
            await waitBounded { exits.count == 1 }
            for _ in 0..<5 { await Task.yield() }
            XCTAssertEqual(exits, [nil])
            XCTAssertEqual(session.runRecord, marks ? .recorded : .unreached)
            XCTAssertEqual(calls.undos, marks ? 0 : 1)
        }
    }

    /// Only the pane's attach failed, not the run the host lists: the row
    /// goes on answering for it, and an absent or unread mark is no failure.
    func testAFailedAttachIsNoFailedStart() async throws {
        for refused in [false, true] {
            for old in ["100", nil] {
                transports = []
                let mark = FakeRunMark(old)
                let session = HostedTerminalSession(client: await connectedClient())
                clock.drive(session)
                session.runMark = { try mark.read() }
                session.attach(SessionHostSessionInfo(row: 7, run: "go-run", pid: 4242, startedAtMs: 1, exited: false, code: nil))
                await session.connecting?.value
                let pane = try XCTUnwrap(transports.last)
                if refused {
                    pane.push(.json(.error, SessionHostErrorMessage(message: "attach: refused")))
                } else {
                    pane.hangUp()
                }
                XCTAssertTrue(session.neverStarted)
                let reads = mark.reads
                XCTAssertFalse(session.endedUnmarked)
                XCTAssertEqual(mark.reads, reads, "the pane's caption reads no row")
                XCTAssertEqual(session.runRecord, old == nil ? .pending : .unknown)
                mark.unreadable = true
                XCTAssertEqual(session.runRecord, .pending, "asked again at the next look")
                mark.unreadable = false
                mark.value = "200"
                XCTAssertEqual(session.runRecord, .unknown, "marked: not a failed start")
            }
        }
    }

    /// A launch refused for another client's run attaches it: the mark read
    /// at the open is compared, so the start waits for the run's own. One
    /// that marked before the open is never called failed, but by its code.
    func testARunAttachedInsteadWaitsForItsMark() async throws {
        for (code, marks, record) in [(1, false, SessionRunRecord.unknown), (119, false, .missing), (1, true, .recorded), (119, true, .recorded)] {
            transports = []
            let mark = FakeRunMark("100")
            let session = HostedTerminalSession(client: await connectedClient())
            clock.drive(session)
            session.runMark = { try mark.read() }
            session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme",
                                         environment: ["WATCHTOWER_TERMINAL_SESSION_ID=7"], rowID: 7))
            await session.connecting?.value
            transports.last?.push(rowRunning("wake-run"))
            await waitBounded { transports.count == 3 }
            await session.connecting?.value
            let pane = try XCTUnwrap(transports.last)
            XCTAssertEqual(pane.sent.map(\.type), [.hello, .attach])
            pane.push(.json(.attached, SessionHostSessionInfo(
                row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
            )))
            XCTAssertEqual(session.runRecord, .pending, "the older mark is no answer")
            if marks {
                mark.value = "200"
                XCTAssertEqual(session.runRecord, .recorded)
            }
            pane.push(.json(.exit, SessionHostExit(code: code)))
            XCTAssertEqual(session.runRecord, record, "\(code), marks: \(marks)")
        }
    }

    /// The same run marked, its attach lost before Attached: the run may go
    /// on, so the pane's end is not the session's own (no placed cleanup).
    func testAMarkedRunWhoseAttachIsLostIsNotOurEnd() async throws {
        let mark = FakeRunMark("100")
        let session = HostedTerminalSession(client: await connectedClient())
        clock.drive(session)
        session.runMark = { try mark.read() }
        session.start(TerminalLaunch(executable: "/bin/zsh", args: ["-l"], currentDirectory: "/tmp/acme",
                                     environment: ["WATCHTOWER_TERMINAL_SESSION_ID=7"], rowID: 7))
        await session.connecting?.value
        transports.last?.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        mark.value = "200"
        try XCTUnwrap(transports.last).hangUp()
        XCTAssertEqual(session.runRecord, .recorded)
        XCTAssertTrue(session.neverStarted)
    }

    /// The undo's write fails: the pane says that the previous conversation
    /// was not given back, once, with no second try.
    func testAnUndoThatFailsIsSaidInThePane() async throws {
        let (session, first, calls) = try await freshSession(undoFailure: "the database is busy", mark: FakeRunMark(nil))
        try launched(first, session: session)
        first.push(.json(.exit, SessionHostExit(code: 119)))
        await waitBounded { (try? self.paneText(session).contains("not given back")) == true }
        let text = try paneText(session)
        XCTAssertTrue(text.contains("The previous conversation was not given back: the database is busy"), text)
        XCTAssertEqual(calls.undos, 1)
    }

    /// The same while the pane goes over to the winner's run, whose replay
    /// clears the screen: the line comes after the replay.
    func testAnUndoThatFailsBeforeAReplayIsSaidAfterIt() async throws {
        let (session, first, calls) = try await freshSession(undoFailure: "the database is busy")
        calls.unreadable = true
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 && calls.undos == 1 }
        await session.connecting?.value
        for _ in 0..<5 { await Task.yield() }
        transports.last?.push(.json(.attached, SessionHostSessionInfo(
            row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
        )))
        transports.last?.push(SessionHostFrame(type: .output, payload: Array("\u{1B}[2J\u{1B}[H".utf8)))
        await waitBounded { (try? self.paneText(session).contains("not given back")) == true }
        let text = try paneText(session)
        XCTAssertTrue(text.contains(HostedTerminalSession.freshRefusedLine), text)
        XCTAssertTrue(text.contains("The previous conversation was not given back: the database is busy"), text)
        session.detachFromHost()
    }

    /// The FIRST Start fresh launch went out and its connection dropped before
    /// Launched: the host's list decides, as for the retry. Not listed: the
    /// undo, once. Listed running: attached, no undo.
    func testAFirstStartFreshLostBeforeLaunchedIsLookedUpByItsToken() async throws {
        for running in [false, true] {
            transports = []
            let (session, first, calls) = try await freshSession()
            var exits: [Int32?] = []
            session.onExit = { exits.append($0) }
            let key = try XCTUnwrap(session.key)
            let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5151, startedAtMs: 1, exited: false, code: nil)
            transports[0].listed = running ? [info] : []
            first.hangUp()
            XCTAssertEqual(calls.undos, 0, "no undo before the host answered")
            await session.settled()
            if !running { await waitBounded { calls.undos == 1 } }
            for _ in 0..<5 { await Task.yield() }
            XCTAssertEqual(calls.undos, running ? 0 : 1)
            XCTAssertEqual(exits, running ? [] : [nil])
            XCTAssertEqual(transports.last?.sent.map(\.type), running ? [.hello, .attach] : first.sent.map(\.type))
            session.detachFromHost()
        }
    }

    /// #2965 round 5: the row was launched since Start fresh (a Go wake's
    /// reopen bumped the generation), so the run the host refused for is
    /// newer than Start fresh. It is never stopped: nothing is reclaimed or
    /// relaunched, nothing is undone; the pane shows the line and attaches
    /// the winner (final review I1: the pane no longer exits while it runs).
    func testAStartFreshRefusedByANewerRunNeverStopsIt() async throws {
        let (session, first, calls) = try await freshSession(owns: false)
        session.sleep = { _ in }
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        XCTAssertEqual(calls.stops, 0, "the newer run is not stopped")
        XCTAssertTrue(calls.transportsAtReclaim.isEmpty, "the row is not taken back")
        let live = try XCTUnwrap(transports.last)
        XCTAssertEqual(live.sent.map(\.type), [.hello, .attach], "the winner is attached, never relaunched")
        XCTAssertEqual(try live.sent[1].decoded(SessionHostAttachRequest.self),
                       SessionHostAttachRequest(row: 7, run: "wake-run"))
        live.push(.json(.attached, SessionHostSessionInfo(
            row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
        )))
        XCTAssertEqual(session.pid, 4242)
        XCTAssertEqual(calls.undos, 0)
        XCTAssertTrue(exits.isEmpty, "the pane stays on the running winner")
        await waitBounded { (try? self.paneText(session).contains(HostedTerminalSession.freshRefusedLine)) == true }
        let text = try paneText(session)
        XCTAssertEqual(text.components(separatedBy: HostedTerminalSession.freshRefusedLine).count - 1, 1, text)
        session.detachFromHost()
    }

    /// The winner's replay clears the screen (#2965): the refusal line comes
    /// after the replay is in, so it is still on screen, once.
    func testAStartFreshRefusalLineSurvivesAReplayThatClearsTheScreen() async throws {
        let (session, first, _) = try await freshSession(owns: false)
        var release: (() -> Void)?
        session.sleep = { _ in await withCheckedContinuation { release = $0.resume } }
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        let live = try XCTUnwrap(transports.last)
        live.push(.json(.attached, SessionHostSessionInfo(
            row: 7, run: "wake-run", pid: 4242, startedAtMs: 1, exited: false, code: nil
        )))
        live.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[2J\u{1b}[Hreplayed screen".utf8)))
        await waitBounded { release != nil }
        XCTAssertFalse(try paneText(session).contains(HostedTerminalSession.freshRefusedLine),
                       "held until the replay is in")
        release?()
        await waitBounded { (try? self.paneText(session).contains(HostedTerminalSession.freshRefusedLine)) == true }
        let text = try paneText(session)
        XCTAssertTrue(text.contains("replayed screen"), text)
        XCTAssertEqual(text.components(separatedBy: HostedTerminalSession.freshRefusedLine).count - 1, 1, text)
        session.detachFromHost()
    }

    /// Refused again after the stop: one line in the pane, the replaced
    /// conversation comes back (`undo`), the run ends, nothing attaches.
    func testAStartFreshRefusedTwiceUndoesAndEndsWithOneLine() async throws {
        let (session, first, calls) = try await freshSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        let retry = try XCTUnwrap(transports.last)
        retry.push(rowRunning("wake-run-2"))
        await waitBounded { calls.undos == 1 }
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(calls.stops, 1)
        XCTAssertEqual(transports.count, 3, "no attach")
        let text = try paneText(session)
        XCTAssertEqual(text.components(separatedBy: HostedTerminalSession.freshRefusedLine).count - 1, 1, text)
    }

    /// The pane closed while the winning run stops: nothing launches, and
    /// the replaced conversation comes back.
    func testAStartFreshClosedWhileTheWinnerStopsLaunchesNothing() async throws {
        let (session, first, calls) = try await freshSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        session.detach()
        await waitBounded { !exits.isEmpty && calls.undos == 1 }
        XCTAssertEqual(calls.stops, 1)
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no relaunch")
        XCTAssertTrue(calls.transportsAtReclaim.isEmpty, "the row is not taken back")
        XCTAssertEqual(calls.undos, 1)
    }

    /// A row deleted (or marked deleting, or on another conversation) while
    /// the winner stops cannot be taken back: nothing launches, nothing is
    /// undone, the run ends with the line.
    func testAStartFreshWhoseRowCannotBeTakenBackLaunchesNothing() async throws {
        let (session, first, calls) = try await freshSession(reclaimed: false)
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { !exits.isEmpty }
        XCTAssertEqual(calls.transportsAtReclaim, [2])
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no relaunch")
        XCTAssertEqual(calls.undos, 0)
        let text = try paneText(session)
        XCTAssertEqual(text.components(separatedBy: HostedTerminalSession.freshRefusedLine).count - 1, 1, text)
    }

    /// Fix round 5, item 3: the winner's stop could not be confirmed (the
    /// host was not reachable): the row is not taken back, nothing
    /// launches, the replaced id comes back, and the pane says why.
    func testAStartFreshWhoseWinnerWasNotStoppedLaunchesNothing() async throws {
        let (session, first, calls) = try await freshSession(stopFailure: "the session host is not running")
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { !exits.isEmpty && calls.undos == 1 }
        XCTAssertEqual(calls.stops, 1)
        XCTAssertTrue(calls.transportsAtReclaim.isEmpty, "no reclaim over a winner that may still run")
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 2, "no relaunch")
        XCTAssertEqual(calls.undos, 1)
        let text = try paneText(session)
        XCTAssertEqual(text.components(separatedBy: HostedTerminalSession.freshRefusedLine).count - 1, 1, text)
    }

    /// Fix round 5, item 4: the retry refused before its child starts with
    /// another error (a removed folder, a generic launch failure) gives the
    /// replaced id back once, as a second row_running refusal does.
    func testAStartFreshRetryRefusedWithAnotherErrorUndoesOnce() async throws {
        let (session, first, calls) = try await freshSession()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        let retry = try XCTUnwrap(transports.last)
        retry.push(.json(.error, SessionHostErrorMessage(message: "launch: chdir /tmp/acme: no such file or directory")))
        await waitBounded { !exits.isEmpty && calls.undos == 1 }
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(calls.undos, 1, "exactly one undo")
        XCTAssertEqual(transports.count, 3, "no further launch")
        XCTAssertTrue(try paneText(session).contains("no such file or directory"))
    }

    /// Keep Sessions and Quit (or an update) while the winner stops: the
    /// stop is cancelled, so it signals nothing, and nothing launches.
    func testDetachFromHostDuringTheWinnersStopCancelsIt() async throws {
        let (session, first, calls) = try await freshSession(holdStop: true)
        first.push(rowRunning("wake-run"))
        await waitBounded { calls.stopGate != nil }
        session.detachFromHost()
        calls.stopGate?.resume()
        await waitBounded { calls.stopDone }
        XCTAssertTrue(calls.stopCancelled)
        XCTAssertTrue(calls.transportsAtReclaim.isEmpty)
        XCTAssertEqual(transports.count, 2, "no relaunch")
        XCTAssertEqual(calls.undos, 0)
    }

    /// A Start fresh whose retry launch went out on its connection.
    private func freshRetrySent() async throws -> (HostedTerminalSession, FakeSessionHostTransport, FreshCalls) {
        let (session, first, calls) = try await freshSession()
        first.push(rowRunning("wake-run"))
        await waitBounded { transports.count == 3 }
        await session.connecting?.value
        let retry = try XCTUnwrap(transports.last)
        XCTAssertEqual(retry.sent.map(\.type), [.hello, .launch])
        return (session, retry, calls)
    }

    /// T5 cap ruling: the retry's connection is lost after its launch went
    /// out, before Launched; the host still runs it (PROJ-20). The pane
    /// reattaches it and the row keeps Start fresh's conversation: no undo.
    func testAStartFreshRetryLostBeforeLaunchedButRunningIsReattachedWithoutUndo() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        let key = try XCTUnwrap(session.key)
        let info = SessionHostSessionInfo(row: key.row, run: key.run, pid: 5151, startedAtMs: 1, exited: false, code: nil)
        transports[0].listed = [info]
        retry.hangUp()
        await session.settled()
        let reattach = try XCTUnwrap(transports.last)
        XCTAssertFalse(reattach === retry)
        XCTAssertEqual(reattach.sent.map(\.type), [.hello, .attach])
        XCTAssertEqual(try reattach.sent[1].decoded(SessionHostAttachRequest.self), key)
        reattach.push(.json(.attached, info))
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(session.pid, 5151)
        XCTAssertEqual(session.hostLink, .connected)
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(calls.undos, 0, "the retry's run lives: the row stays on the new conversation")
        session.detachFromHost()
    }

    /// The retry's connection is lost after its launch went out and the
    /// host does not list the run: it never started, the undo runs once.
    func testAStartFreshRetryLostBeforeLaunchedAndNotListedUndoesOnce() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transports[0].listed = []
        retry.hangUp()
        XCTAssertEqual(calls.undos, 0, "no undo before the host answered")
        await session.settled()
        await waitBounded { calls.undos == 1 }
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(calls.undos, 1, "exactly one undo")
        XCTAssertEqual(transports[0].sent(.list).count, 1)
        XCTAssertEqual(transports.count, 3, "no attach")
    }

    /// The pane closed while the lost retry's look-up is pending and the
    /// host does not list the run: the undo runs once.
    func testAStartFreshRetryLostThenClosedUndoesOnce() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        transports[0].listed = []
        retry.hangUp()
        session.detach()
        await waitBounded { calls.undos == 1 }
        await session.settling?.value
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(calls.undos, 1, "exactly one undo")
        XCTAssertEqual(exits, [nil])
        XCTAssertEqual(transports.count, 3, "no attach")
    }

    /// Keep Sessions and Quit while the lost retry's look-up is pending:
    /// the host keeps any run for the next launch, so nothing is undone.
    func testDetachFromHostWhileALostRetryIsPendingUndoesNothing() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        transports[0].listed = []
        retry.hangUp()
        session.detachFromHost()
        session.detach()
        await session.settled()
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(calls.undos, 0)
    }

    /// The pane closed while the lost retry's run still goes in the host:
    /// the undo waits until the host lists the run exited (the close's stop
    /// landed), then runs once.
    func testAStartFreshRetryLostThenClosedUndoesOnlyAfterItsRunStopped() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        func info(exited: Bool) -> SessionHostSessionInfo {
            SessionHostSessionInfo(row: key.row, run: key.run, pid: 5151, startedAtMs: 1, exited: exited, code: exited ? 0 : nil)
        }
        control.listed = [info(exited: false)]
        var polls = 0
        var undosAtStop: Int?
        session.sleep = { _ in
            polls += 1
            if polls == 3 {
                undosAtStop = calls.undos
                control.listed = [info(exited: true)]
            }
            await Task.yield()
        }
        retry.hangUp()
        session.detach()
        await session.settled()
        await waitBounded { calls.undos == 1 }
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(undosAtStop, 0, "no undo while the retry's run goes")
        XCTAssertEqual(calls.undos, 1, "the undo lands once the run stopped")
        await waitBounded { !control.sent(.forget).isEmpty }
        XCTAssertEqual(transports.count, 3, "no attach")
    }

    /// The pane closed while the lost retry's run goes, and it outlives the
    /// settle wait: the row stays on Start fresh's conversation, no undo.
    func testAStartFreshRetryLostThenClosedThatSurvivesDropsTheUndo() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5151, startedAtMs: 1, exited: false, code: nil)]
        retry.hangUp()
        session.detach()
        await session.settled()
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(calls.undos, 0)
        XCTAssertTrue(control.sent(.forget).isEmpty)
        XCTAssertEqual(transports.count, 3, "no attach")
    }

    /// The lost retry's run is listed as already exited: its child started,
    /// so the row keeps Start fresh's conversation; the exit is reported
    /// and forgotten, no undo.
    func testAStartFreshRetryLostAndListedExitedReportsTheExitWithoutUndo() async throws {
        let (session, retry, calls) = try await freshRetrySent()
        var exits: [Int32?] = []
        session.onExit = { exits.append($0) }
        let key = try XCTUnwrap(session.key)
        let control = transports[0]
        control.listed = [SessionHostSessionInfo(row: key.row, run: key.run, pid: 5151, startedAtMs: 1, exited: true, code: 3)]
        retry.hangUp()
        await session.settled()
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertEqual(exits, [3])
        XCTAssertEqual(calls.undos, 0)
        await waitBounded { !control.sent(.forget).isEmpty }
        XCTAssertEqual(transports.count, 3, "no attach")
    }

    // MARK: SessionHostClient

    func testEnsureRunningConnectsWithoutStartingAHost() async {
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertTrue(spawned.isEmpty)
        XCTAssertEqual(transports.first?.sent.map(\.type), [.hello])
        let again = await client.ensureRunning()
        XCTAssertTrue(again)
        XCTAssertEqual(transports.count, 1, "a connected client opens nothing new")
    }

    func testEnsureRunningStartsTheHostWhenNoneAnswers() async {
        let client = makeClient()
        openErrors = [CocoaError(.fileNoSuchFile), CocoaError(.fileNoSuchFile)]
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertEqual(spawned.map(\.0), ["/opt/watchtower"])
        XCTAssertEqual(spawned.map(\.1), ["/tmp/wt-test.sock"])
        XCTAssertEqual(transports.count, 3)
    }

    func testEnsureRunningFailsWithoutACLI() async {
        let client = makeClient(cli: nil)
        openErrors = [CocoaError(.fileNoSuchFile)]
        let running = await client.ensureRunning()
        XCTAssertFalse(running)
        XCTAssertTrue(spawned.isEmpty)
    }

    func testListDecodesTheHostSessions() async throws {
        let client = makeClient()
        _ = await client.ensureRunning()
        let info = SessionHostSessionInfo(row: 2, run: "r", pid: 10, startedAtMs: 5, exited: true, code: nil)
        transports[0].listed = [info]
        let sessions = try await client.list()
        XCTAssertEqual(sessions, [info])
    }

    func testAHostErrorFailsTheRequest() async throws {
        let client = makeClient()
        _ = await client.ensureRunning()
        let control = transports[0]
        control.autoReply = false
        async let listing = client.list()
        await waitUntil { !control.sent(.list).isEmpty }
        control.push(.json(.error, SessionHostErrorMessage(message: "nope")))
        do {
            _ = try await listing
            XCTFail("expected an error")
        } catch {
            XCTAssertEqual(error as? SessionHostError, .host("nope"))
        }
    }

    func testALostControlConnectionReconnectsOnTheNextRequest() async throws {
        let client = makeClient()
        _ = await client.ensureRunning()
        transports[0].hangUp()
        _ = try await client.list()
        XCTAssertEqual(transports.count, 2)
        XCTAssertEqual(transports[1].sent.map(\.type), [.hello, .list])
    }
}

@MainActor
private final class FreshCalls {
    var stops = 0
    /// The run each stop was asked to stop (the refusal's named winner).
    var stoppedRuns: [String] = []
    var undos = 0
    /// The transport count at each reclaim (the retry opens the next one).
    var transportsAtReclaim: [Int] = []
    var stopGate: CheckedContinuation<Void, Never>?
    /// The reclaims seen at each `prepare`: it comes after the reclaim.
    var reclaimsAtPrepare: [Int] = []
    var prepareGate: CheckedContinuation<Void, Never>?
    /// Another launch bumped the row's generation: `stillOwns` says no.
    var launchedByAnother = false
    /// The row cannot be read: `stillOwns` throws.
    var unreadable = false
    var stopDone = false
    var stopCancelled = false
}
