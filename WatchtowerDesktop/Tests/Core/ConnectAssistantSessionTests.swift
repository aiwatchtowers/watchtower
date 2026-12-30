import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The connect assistant's session (agent connect spec §5.2, §8): the argv
/// and environment of a connect turn, failures, run ends (close, quit,
/// switch, retry) and resuming from status. The Start line and the run's
/// browser are in `ConnectAssistantSessionTests+Browser.swift`.
@MainActor
final class ConnectAssistantSessionTests: XCTestCase {
    let browserHarness = ConnectHarness(id: "harness-b", name: "Agent B", capability: .browser)
    let wordsHarness = ConnectHarness(id: "harness-w", name: "Agent W", capability: .words)
    var ai = ScriptedAIService()
    var driver = FakeConnectDriver()
    var browsers = FakeConnectBrowserRuns()
    var clock = ConnectTestClock()

    override func setUp() async throws {
        ai = ScriptedAIService()
        driver = FakeConnectDriver()
        browsers = FakeConnectBrowserRuns()
        clock = ConnectTestClock()
    }

    // MARK: - Fixtures

    func make(_ initial: ConnectHarness) -> ConnectAssistantSession {
        let session = ConnectAssistantSession(
            service: "slack", displayName: "Slack", harnesses: [browserHarness, wordsHarness], initial: initial,
            driver: driver, aiService: ai, browsers: browsers, gate: EmbeddedStreamGate(), clock: clock)
        addTeardownBlock { @MainActor in session.close() }
        return session
    }

    /// Opens the panel, waits for the Start line's hosts and presses Start;
    /// returns the index of the run's first turn's call.
    func startRun(_ session: ConnectAssistantSession) async -> Int {
        session.opened()
        await session.hostsAnswered()
        session.start()
        await session.prepared()
        await session.engine?.started()
        return ai.calls.count - 1
    }

    func request(_ tool: String, _ args: String = "{}") -> ConnectWireRequest {
        ConnectWireRequest(id: 3, tool: tool, args: Data(args.utf8))
    }

    private func socket(_ turn: Int) -> String {
        ai.calls[turn].extraEnvironment[ConnectWire.socketEnv] ?? ""
    }

    // MARK: - The connect turn

    func testConnectSurfaceArgv() async throws {
        let words = make(wordsHarness)
        let turn = await startRun(words)
        let call = ai.calls[turn]
        XCTAssertEqual(call.connectArgs, ["--tools", "connect", "--connect-service", "slack", "--connect-mode", "words"])
        XCTAssertEqual(words.engine?.ownSends, 0, "the app starts the run's first turn, the reader pressed nothing")
        XCTAssertEqual(call.provider, "harness-w", "a connect turn always names its harness: never routed")
        XCTAssertNil(call.toolMode)

        let env = call.extraEnvironment
        XCTAssertEqual(Set(env.keys), [ConnectWire.socketEnv, ConnectWire.tokenEnv])
        let socketPath = try XCTUnwrap(env[ConnectWire.socketEnv])
        let token = try XCTUnwrap(env[ConnectWire.tokenEnv])
        XCTAssertTrue(FileManager.default.fileExists(atPath: socketPath))
        XCTAssertEqual(token.count, 64)

        let args = WatchtowerAIService.buildArgs(dbPath: nil, model: nil, provider: call.provider, toolMode: nil,
                                                 connectArgs: call.connectArgs)
        XCTAssertEqual(args, ["ai", "query", "--prompt-stdin", "--events", "v2", "--tools", "connect",
                              "--connect-service", "slack", "--connect-mode", "words", "--provider", "harness-w"])
        XCTAssertFalse(args.contains("chat"), "no --tools chat")
        XCTAssertFalse(args.contains("--tool-mode"))
        XCTAssertFalse(args.contains("--system-prompt-stdin"), "both prompts go in the --prompt-stdin JSON")
        XCTAssertFalse(args.contains { $0.contains(token) || $0.contains(socketPath) }, "never in argv")

        let merged = WatchtowerAIService.environment(merging: env)
        XCTAssertEqual(merged[ConnectWire.socketEnv], socketPath)
        XCTAssertEqual(merged[ConnectWire.tokenEnv], token)
        let payload = try XCTUnwrap(JSONSerialization.jsonObject(
            with: WatchtowerAIService.stdinPayload(prompt: call.prompt, systemPrompt: call.systemPrompt)) as? [String: String])
        XCTAssertEqual(Set(payload.keys), ["prompt", "system_prompt"])

        // A browser run names its mode in argv and its browser's number in the environment.
        let browser = ConnectAssistantSession(
            service: "jira", displayName: "Jira", harnesses: [browserHarness], initial: browserHarness,
            driver: FakeConnectDriver(service: "jira", secretKinds: []), aiService: ai,
            browsers: browsers, gate: EmbeddedStreamGate(), clock: clock)
        addTeardownBlock { @MainActor in browser.close() }
        let browserTurn = await startRun(browser)
        let run = try XCTUnwrap(browsers.registered.first)
        XCTAssertEqual(browserTurn, turn + 1, "no turn before the first one")
        XCTAssertEqual(ai.calls[browserTurn].connectArgs,
                       ["--tools", "connect", "--connect-service", "jira", "--connect-mode", "browser"])
        XCTAssertEqual(Set(ai.calls[browserTurn].extraEnvironment.keys),
                       [ConnectWire.socketEnv, ConnectWire.tokenEnv, "WATCHTOWER_CONNECT_BROWSER"])
        XCTAssertEqual(ai.calls[browserTurn].extraEnvironment["WATCHTOWER_CONNECT_BROWSER"], String(run))
        XCTAssertEqual(browser.presentation.modeLine, "Using the browser in Watchtower")
    }

    func testPersistenceIsMemoryAndNoOwnerInstructions() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let spec = try XCTUnwrap(session.engine?.spec)
        XCTAssertEqual(spec.persistence, .memory)
        XCTAssertFalse(spec.ownerInstructions)
        XCTAssertNil(spec.key.conversationID)
        XCTAssertEqual(spec.toolAccess, .connect(service: "slack", mode: .words))
        XCTAssertFalse(spec.toolAccess.readsChatHistory)
        XCTAssertEqual(spec.runOptions().provider, "harness-w")
        XCTAssertFalse(ai.calls[turn].ownerInstructions)
        let conversation = EmbeddedChatKey(contextType: "connect", contextID: "slack", conversationID: 42)
        XCTAssertNil(spec.toolAccess.toolMode(key: conversation, turnID: "t", provider: "claude"), "connect is no chat surface (AGENT-04)")
        XCTAssertEqual(ai.calls[turn].prompt, ConnectAssistantSession.startPrompt)
    }

    // MARK: - Failures

    func testQuotaIsErrorWithRetryAndHand() async {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let firstController = session.controller
        ai.emit(.failure(ChatSessionError(turnID: "t", code: .rateLimit, message: "You've hit your usage limit",
                                          retryable: false, reason: "quota_exhausted")), call: turn)
        ai.finish(call: turn)
        await untilObserved { session.state == .failed(.quota) }
        XCTAssertEqual(session.presentation.actions, [.retry, .setUpByHand])
        XCTAssertEqual(session.harness, wordsHarness, "no fallback to another harness")
        XCTAssertEqual(ai.calls.count, turn + 1, "no automatic rerun")

        session.retry()
        await session.prepared()
        await session.engine?.started()
        XCTAssertFalse(session.controller === firstController, "Retry builds a fresh controller")
        XCTAssertEqual(ai.calls.count, turn + 2)
        XCTAssertEqual(session.state, .thinking)
        XCTAssertNotEqual(socket(turn + 1), socket(turn), "and a fresh socket")

        // The CLI missing.
        ai.finish(call: turn + 1, throwing: WatchtowerAIError.cliNotFound)
        await untilObserved { session.state == .failed(.harnessMissing) }
        XCTAssertEqual(session.presentation.actions, [.retry, .setUpByHand])
    }

    func testFailureMapping() {
        typealias Failure = EmbeddedChatErrorClassifier.Failure
        XCTAssertEqual(ConnectAssistantSession.failure(Failure(code: .quotaExhausted, message: "limit")), .quota)
        XCTAssertEqual(ConnectAssistantSession.failure(EmbeddedChatErrorClassifier.classify(WatchtowerAIError.cliNotFound)),
                       .harnessMissing)
        XCTAssertEqual(ConnectAssistantSession.failure(Failure(code: .providerUnavailable,
                                                               message: #"exec: "agent": executable file not found in $PATH"#)),
                       .harnessMissing)
        XCTAssertEqual(ConnectAssistantSession.failure(Failure(code: .providerUnavailable, message: "timed out")),
                       .agent(reason: "timed out"))
        XCTAssertEqual(ConnectAssistantSession.failure(Failure(code: nil, message: "boom")), .agent(reason: "boom"))
        XCTAssertEqual(ConnectAssistantSession.failure(nil), .agent(reason: nil))
    }

    // MARK: - Run ends

    func testSwitchHarnessEndsRunAndKeepsNoFallback() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let controller = try XCTUnwrap(session.controller)
        let engine = try XCTUnwrap(session.engine)
        let socketPath = socket(turn)

        session.switchHarness(browserHarness)
        XCTAssertEqual(session.harness, browserHarness)
        XCTAssertEqual(session.state, .empty)
        XCTAssertEqual(session.presentation.actions, [.start, .guideInWords, .setUpByHand])
        XCTAssertNil(session.controller)
        XCTAssertFalse(FileManager.default.fileExists(atPath: socketPath))
        let late = await controller.handle(request("connect_status"))
        XCTAssertEqual(late.error?.code, .closed)
        await engine.finished()
        XCTAssertTrue(ai.terminated[turn], "the run's turn is stopped")
        XCTAssertEqual(ai.calls.count, turn + 1, "nothing starts by itself on the new harness")

        session.switchHarness(ConnectHarness(id: "other", name: "Other", capability: .browser))
        XCTAssertEqual(session.harness, browserHarness, "only an offered harness")
    }

    /// The panel closed mid-turn, with a call held behind a card.
    func testCloseStopsServerAndEngine() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let controller = try XCTUnwrap(session.controller)
        let engine = try XCTUnwrap(session.engine)
        let socketPath = socket(turn)
        let held = Task { await controller.handle(request("request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)) }
        await untilObserved { session.state == .secret(label: "Token") }

        session.close()
        let answer = await held.value
        XCTAssertEqual(answer.error?.code, .closed)
        XCTAssertNil(session.engine)
        XCTAssertNil(session.controller)
        XCTAssertEqual(session.state, .empty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: socketPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: (socketPath as NSString).deletingLastPathComponent))
        await engine.finished()
        XCTAssertTrue(ai.terminated[turn])
        XCTAssertTrue(driver.cancels.isEmpty, "a flow on the driver keeps today's behaviour")
    }

    /// App quit: the center ends every run.
    func testAppQuitEndsEveryRun() async {
        let session = make(wordsHarness)
        let center = ConnectAssistantCenter { _ in session }
        let turn = await startRun(center.session(for: "slack") ?? session)
        let socketPath = socket(turn)
        center.closeAll()
        XCTAssertEqual(session.state, .empty)
        XCTAssertNil(session.controller)
        XCTAssertFalse(FileManager.default.fileExists(atPath: socketPath))
    }

    func testCancelEndsRunAndKeepsTheChat() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let socketPath = socket(turn)
        XCTAssertEqual(session.presentation.actions, [.cancel])
        session.cancel()
        XCTAssertEqual(session.state, .empty)
        XCTAssertNotNil(session.engine, "the chat stays in view")
        XCTAssertFalse(FileManager.default.fileExists(atPath: socketPath))
    }

    func testReopenResumesFromStatus() async throws {
        let session = make(wordsHarness)
        let first = await startRun(session)
        XCTAssertEqual(ai.calls[first].systemPrompt, ConnectAssistantSession.systemPrompt(
            status: #"{"accounts":[],"flow":null,"policy_locked":false,"service":"slack","setup":null}"#))

        // Mid-flow the Slack app was created; the panel closes and reopens.
        driver.currentStatus = ConnectStatus(service: "slack", setup: .init(stage: "pending_create"))
        session.close()
        let second = await startRun(session)
        let prompt = try XCTUnwrap(ai.calls[second].systemPrompt)
        XCTAssertTrue(prompt.contains(#""setup":{"stage":"pending_create"}"#), prompt)
        XCTAssertNotEqual(socket(second), socket(first))
    }

    /// Each run's socket is bound to that run's controller: after Retry, a
    /// late call of the old run answers `closed` and never opens a card on
    /// the new one.
    func testLateCallOfAnEndedRunNeverReachesTheNext() async throws {
        let session = make(wordsHarness)
        _ = await startRun(session)
        let first = try XCTUnwrap(session.controller)
        let firstSocket = session.handler(for: first)
        session.retry()
        await session.prepared()
        await session.engine?.started()
        let second = try XCTUnwrap(session.controller)
        XCTAssertFalse(first === second)

        let late = await firstSocket(request("request_secret", #"{"kind":"slack_config_token","label":"Token"}"#))
        XCTAssertEqual(late.error?.code, .closed)
        XCTAssertNil(second.pendingCard, "the new run never saw the old run's call")
        let current = await session.handler(for: second)(request("connect_status"))
        XCTAssertNil(current.error, "the new run's own socket still serves")
    }

    func testOneSessionPerService() {
        var made: [String] = []
        let center = ConnectAssistantCenter { [self] service in
            made.append(service)
            guard service != "none" else { return nil }
            return ConnectAssistantSession(
                service: service, displayName: service, harnesses: [wordsHarness], initial: wordsHarness,
                driver: FakeConnectDriver(service: service, secretKinds: []), aiService: ai,
                browsers: browsers, gate: EmbeddedStreamGate())
        }
        let slack = center.session(for: "slack")
        XCTAssertNotNil(slack)
        XCTAssertTrue(center.session(for: "slack") === slack, "a second panel is the same session")
        XCTAssertFalse(center.session(for: "jira") === slack)
        XCTAssertNil(center.session(for: "none"))
        XCTAssertEqual(made, ["slack", "jira", "none"])
    }

    func testSecretNeverInEngineRows() async throws {
        let secret = "s3cret-value-for-the-test"
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let controller = try XCTUnwrap(session.controller)
        let args = #"{"kind":"slack_config_token","label":"Token"}"#
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "s1", name: "request_secret", argsJSON: args)), call: turn)
        let held = Task { await controller.handle(request("request_secret", args)) }
        await untilObserved { session.state == .secret(label: "Token") }

        session.controller?.sendSecret(secret)
        let response = await held.value
        XCTAssertEqual(driver.secrets.map(\.value), [secret])
        let answer = try XCTUnwrap(String(bytes: JSONEncoder().encode(response), encoding: .utf8))
        XCTAssertFalse(answer.contains(secret))

        ai.emit(.toolEnd(ChatToolEnd(turnID: "t", id: "s1", ok: true, summary: answer, sources: [])),
                .text("Thanks, the token is in."), call: turn)
        ai.finish(call: turn)
        await untilObserved { session.state == .listening }
        let engine = try XCTUnwrap(session.engine)
        XCTAssertFalse(engine.messages.isEmpty)
        for item in engine.messages {
            XCTAssertFalse(item.message.text.contains(secret))
            XCTAssertFalse(item.steps.contains { "\($0)".contains(secret) })
        }
        XCTAssertFalse("\(session.presentation)".contains(secret))
        XCTAssertEqual(session.presentation.actions, [.cancel])
        XCTAssertNil(session.presentation.status)
    }
}
