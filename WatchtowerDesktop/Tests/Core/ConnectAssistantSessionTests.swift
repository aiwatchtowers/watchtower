import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The connect assistant's session (agent connect spec §5.2, §8): the argv
/// and environment of a connect turn, the S1 probe and mid-run fallback,
/// failures, run ends (close, quit, switch, retry) and resuming from status.
@MainActor
final class ConnectAssistantSessionTests: XCTestCase {
    private let browserHarness = ConnectHarness(id: "harness-b", name: "Agent B", capability: .browser)
    private let wordsHarness = ConnectHarness(id: "harness-w", name: "Agent W", capability: .words)
    private var ai = ScriptedAIService()
    private var driver = FakeConnectDriver()

    override func setUp() async throws {
        ai = ScriptedAIService()
        driver = FakeConnectDriver()
    }

    // MARK: - Fixtures

    private func make(_ initial: ConnectHarness, gate: EmbeddedStreamGate? = nil) -> ConnectAssistantSession {
        let session = ConnectAssistantSession(
            service: "slack", displayName: "Slack", harnesses: [browserHarness, wordsHarness], initial: initial,
            driver: driver, aiService: ai, probe: ConnectBrowserProbe(aiService: ai), gate: gate ?? EmbeddedStreamGate())
        addTeardownBlock { @MainActor in session.close() }
        return session
    }

    /// Starts a run and returns the index of its first turn's call. A
    /// browser run's probe (the call before it) answers `probe`.
    private func startRun(_ session: ConnectAssistantSession, probe: String? = nil) async -> Int {
        let before = ai.calls.count
        session.start()
        if let probe {
            await ai.untilCalls(before + 1)
            ai.emit(.toolStart(ChatToolStart(turnID: "p", id: "probe",
                                             name: "claude-in-chrome:list_connected_browsers", argsJSON: "{}")),
                    .toolEnd(ChatToolEnd(turnID: "p", id: "probe", ok: true, summary: probe, sources: [])),
                    call: before)
        }
        await session.prepared()
        await session.engine?.started()
        return ai.calls.count - 1
    }

    /// Answers the probe turn at `call` with `result` as the list tool's;
    /// false when that turn's stream was already torn down (nothing reads it).
    @discardableResult
    private func answerProbe(_ result: String, call: Int) -> Bool {
        ai.emit(.toolStart(ChatToolStart(turnID: "p", id: "probe\(call)",
                                         name: "claude-in-chrome:list_connected_browsers", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "p", id: "probe\(call)", ok: true, summary: result, sources: [])),
                call: call)
    }

    /// A browser run whose probe found no browser: paused before its first turn.
    private func pausedRun() async -> ConnectAssistantSession {
        let session = make(browserHarness)
        session.start()
        await ai.untilCalls(1)
        answerProbe("[]", call: 0)
        await session.prepared()
        return session
    }

    private func request(_ tool: String, _ args: String = "{}") -> ConnectWireRequest {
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

        // A browser harness whose probe finds a browser runs in browser mode.
        let browser = ConnectAssistantSession(
            service: "jira", displayName: "Jira", harnesses: [browserHarness], initial: browserHarness,
            driver: FakeConnectDriver(service: "jira", secretKinds: []), aiService: ai,
            probe: ConnectBrowserProbe(aiService: ai), gate: EmbeddedStreamGate())
        addTeardownBlock { @MainActor in browser.close() }
        let browserTurn = await startRun(browser, probe: #"[{"id":"b1","name":"Chrome"}]"#)
        XCTAssertEqual(ai.calls[browserTurn - 1].prompt, ConnectBrowserProbe.prompt)
        XCTAssertEqual(ai.calls[browserTurn - 1].connectArgs,
                       ["--tools", "connect", "--connect-service", "jira", "--connect-mode", "probe"])
        XCTAssertEqual(ai.calls[browserTurn - 1].extraEnvironment, [:], "the probe gets no socket and no token")
        XCTAssertEqual(ai.calls[browserTurn].connectArgs,
                       ["--tools", "connect", "--connect-service", "jira", "--connect-mode", "browser"])
        XCTAssertEqual(browser.presentation.modeLine, "Using Agent B in Chrome")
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

    // MARK: - Browser

    func testBrowserToolErrorSwitchesToWords() async {
        let session = make(browserHarness)
        let turn = await startRun(session, probe: #"[{"id":"b1"}]"#)
        XCTAssertEqual(session.mode, .browser)

        // A refused navigation is no lost extension.
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "n0", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n0", ok: false, summary: "hook error: host not allowed",
                                     sources: [])),
                .toolStart(ChatToolStart(turnID: "t", id: "n1", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n1", ok: true,
                                     summary: "Browser extension is not connected. Ask the user to connect it.",
                                     sources: [])),
                call: turn)
        await untilObserved { session.mode == .words }
        XCTAssertEqual(session.presentation.modeLine, "I'll tell you each step")
        XCTAssertTrue(session.presentation.wordsOnly)

        ai.emit(.text("The browser is gone; let's continue in words."), call: turn)
        ai.finish(call: turn)
        await ai.untilCalls(turn + 2)
        let followUp = ai.calls[turn + 1]
        XCTAssertTrue(followUp.prompt.contains(ConnectBrowserProbe.lostFollowUp))
        XCTAssertEqual(followUp.connectArgs?.last, "words")
        XCTAssertEqual(session.state, .thinking, "not an error state")
    }

    /// A browser lost mid-run leaves no dead end: the guide and Check again
    /// stay beside the run in words, and a browser found again switches back.
    func testBrowserLostMidRunOffersCheckAgain() async {
        let session = make(browserHarness)
        let turn = await startRun(session, probe: #"[{"id":"b1"}]"#)
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "n1", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n1", ok: true, summary: ConnectBrowserProbe.lostMarker,
                                     sources: [])),
                call: turn)
        await untilObserved { session.mode == .words }
        XCTAssertEqual(session.state, .thinking)
        XCTAssertEqual(session.presentation.actions, [.cancel, .checkBrowser])
        XCTAssertNotNil(session.presentation.browserGuide?.lead)

        // Still none: the guide says so.
        session.checkBrowser()
        XCTAssertEqual(session.presentation.actions, [.cancel], "one check at a time")
        await ai.untilCalls(turn + 2)
        XCTAssertEqual(ai.calls[turn + 1].prompt, ConnectBrowserProbe.prompt)
        answerProbe("[]", call: turn + 1)
        await session.browserChecked()
        XCTAssertEqual(session.presentation.browserGuide?.note, "Still not connected.")
        XCTAssertEqual(session.mode, .words)

        // Found: back to the browser, told in a hidden turn after the current one.
        session.checkBrowser()
        await ai.untilCalls(turn + 3)
        answerProbe(#"[{"id":"b1"}]"#, call: turn + 2)
        await session.browserChecked()
        XCTAssertEqual(session.mode, .browser)
        XCTAssertNil(session.presentation.browserGuide)
        XCTAssertEqual(session.presentation.actions, [.cancel])
        // A turn that ends with no text counts as failed and holds its follow-ups.
        ai.emit(.text("Continuing in words for now."), call: turn)
        ai.finish(call: turn)
        await ai.untilCalls(turn + 4)
        XCTAssertTrue(ai.calls[turn + 3].prompt.contains(ConnectBrowserProbe.foundFollowUp))
        XCTAssertEqual(ai.calls[turn + 3].connectArgs?.last, "browser")
    }

    func testProbeWithNoBrowserOffersToConnect() async {
        let session = await pausedRun()
        XCTAssertEqual(session.state, .browserMissing, "the choice comes before the agent's first turn")
        XCTAssertNil(session.engine)
        XCTAssertEqual(ai.calls.count, 1, "only the probe ran")
        XCTAssertTrue(ai.terminated[0], "the probe's process ends once it answered")
        XCTAssertFalse(session.browserAvailable)
        let presentation = session.presentation
        XCTAssertEqual(presentation.actions, [.checkBrowser, .continueWithoutBrowser, .setUpByHand])
        XCTAssertEqual(presentation.browserGuide?.note, nil)
        XCTAssertEqual(presentation.browserGuide?.link.absoluteString, "https://claude.ai/chrome")
        let refused = await session.handle(request("connect_status"))
        XCTAssertEqual(refused.error?.message, ConnectAssistantSession.probingMessage, "no call before the first turn")

        // A words harness and Guide me in words never probe.
        let words = make(wordsHarness)
        let wordsTurn = await startRun(words)
        XCTAssertEqual(ai.calls[wordsTurn].prompt, ConnectAssistantSession.startPrompt)
        let chosen = make(browserHarness)
        let before = ai.calls.count
        chosen.guideInWords()
        await chosen.prepared()
        await chosen.engine?.started()
        XCTAssertEqual(ai.calls.count, before + 1)
        XCTAssertEqual(ai.calls[before].connectArgs?.last, "words")
        XCTAssertTrue(chosen.browserAvailable)
        XCTAssertNil(chosen.presentation.browserGuide)
    }

    func testCheckAgainFindsTheBrowser() async throws {
        let session = await pausedRun()
        let controller = try XCTUnwrap(session.controller)
        session.checkBrowser()
        XCTAssertEqual(session.browserCheck, .checking)
        XCTAssertEqual(session.presentation.actions, [.cancel])
        XCTAssertEqual(session.presentation.browserGuide?.note, "Checking for Agent B in Chrome…")
        await ai.untilCalls(2)
        XCTAssertEqual(ai.calls[1].prompt, ConnectBrowserProbe.prompt, "Check again is a probe, not a run")
        XCTAssertTrue(session.controller === controller, "the same run")
        answerProbe(#"[{"id":"b1","name":"Chrome"}]"#, call: 1)
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(ai.calls.count, 3)
        XCTAssertEqual(ai.calls[2].prompt, ConnectAssistantSession.startPrompt)
        XCTAssertEqual(ai.calls[2].connectArgs?.last, "browser")
        XCTAssertEqual(session.mode, .browser)
        XCTAssertEqual(session.presentation.modeLine, "Using Agent B in Chrome")
        XCTAssertNil(session.presentation.browserGuide)
        let status = await session.handle(request("connect_status"))
        XCTAssertNil(status.error, "the run's first turn started: its calls reach the controller")
    }

    func testCheckAgainStillMissing() async {
        let session = await pausedRun()
        session.checkBrowser()
        await ai.untilCalls(2)
        answerProbe("[]", call: 1)
        await session.prepared()
        XCTAssertEqual(session.state, .browserMissing)
        XCTAssertEqual(session.browserCheck, .stillMissing)
        XCTAssertEqual(session.presentation.browserGuide?.note, "Still not connected.")
        XCTAssertEqual(session.presentation.actions, [.checkBrowser, .continueWithoutBrowser, .setUpByHand])
        XCTAssertNil(session.engine)
        XCTAssertEqual(ai.calls.count, 2, "no turn started")

        // A failed probe says nothing about the browser: its own note.
        session.checkBrowser()
        await ai.untilCalls(3)
        ai.finish(call: 2, throwing: WatchtowerAIError.exitCode(1, "probe failed"))
        await session.prepared()
        XCTAssertEqual(session.browserCheck, .failed)
        XCTAssertEqual(session.presentation.browserGuide?.note, "Couldn't check the browser — try again.")
        XCTAssertEqual(session.state, .browserMissing)
        XCTAssertEqual(session.presentation.actions, [.checkBrowser, .continueWithoutBrowser, .setUpByHand])
    }

    /// A mid-run Check again whose probe fails is not "still not connected".
    func testMidRunCheckAgainProbeFailure() async {
        let session = make(browserHarness)
        let turn = await startRun(session, probe: #"[{"id":"b1"}]"#)
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "n1", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n1", ok: true, summary: ConnectBrowserProbe.lostMarker,
                                     sources: [])),
                call: turn)
        await untilObserved { session.mode == .words }
        session.checkBrowser()
        await ai.untilCalls(turn + 2)
        ai.finish(call: turn + 1, throwing: WatchtowerAIError.exitCode(1, "probe failed"))
        await session.browserChecked()
        XCTAssertEqual(session.browserCheck, .failed)
        XCTAssertEqual(session.presentation.browserGuide?.note, "Couldn't check the browser — try again.")
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(session.presentation.actions, [.cancel, .checkBrowser])
    }

    /// Once the run failed, Check again is neither offered nor run.
    func testCheckAgainIgnoredAfterTheRunFailed() async {
        let session = make(browserHarness)
        let turn = await startRun(session, probe: #"[{"id":"b1"}]"#)
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "n1", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n1", ok: true, summary: ConnectBrowserProbe.lostMarker,
                                     sources: [])),
                .failure(ChatSessionError(turnID: "t", code: .rateLimit, message: "You've hit your usage limit",
                                          retryable: false, reason: "quota_exhausted")),
                call: turn)
        ai.finish(call: turn)
        await untilObserved { session.state == .failed(.quota) }
        XCTAssertFalse(session.presentation.actions.contains(.checkBrowser))
        let calls = ai.calls.count
        session.checkBrowser()
        XCTAssertEqual(session.browserCheck, .notChecked, "ignored")
        XCTAssertEqual(ai.calls.count, calls, "no probe")
    }

    /// A list tool step that ends with an error is an answer: no browser.
    func testProbeListToolErrorIsMissing() async {
        let session = make(browserHarness)
        session.start()
        await ai.untilCalls(1)
        ai.emit(.toolStart(ChatToolStart(turnID: "p", id: "probe", name: "claude-in-chrome:list_connected_browsers",
                                         argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "p", id: "probe", ok: false, summary: "MCP error: server not running",
                                     sources: [])),
                call: 0)
        await session.prepared()
        XCTAssertEqual(session.state, .browserMissing)
        XCTAssertNotNil(session.presentation.browserGuide)
    }

    func testContinueWithoutTheBrowserStartsInWords() async {
        let session = await pausedRun()
        session.continueWithoutBrowser()
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertEqual(ai.calls[1].prompt, ConnectAssistantSession.startPrompt)
        XCTAssertEqual(ai.calls[1].connectArgs?.last, "words")
        XCTAssertEqual(session.state, .thinking)
        XCTAssertEqual(session.presentation.modeLine, "I'll tell you each step")
        XCTAssertNil(session.presentation.browserGuide, "declined: no guide during the run")
        XCTAssertEqual(session.presentation.actions, [.cancel])
    }

    func testCancelWhilePausedEndsTheRun() async {
        let session = await pausedRun()
        session.checkBrowser()
        await ai.untilCalls(2)
        session.cancel()
        XCTAssertEqual(session.state, .empty)
        XCTAssertNil(session.controller)
        answerProbe(#"[{"id":"b1"}]"#, call: 1)
        await session.prepared()
        XCTAssertEqual(session.state, .empty, "a late answer of the cancelled check starts nothing")
        XCTAssertNil(session.engine)
        XCTAssertEqual(ai.calls.count, 2)
    }

    /// Defence in depth behind `--connect-mode probe`: a connect tool call
    /// that reaches the socket while the probe runs never gets to the controller.
    func testProbeNeverReachesTheController() async {
        let session = make(browserHarness)
        session.start()
        await ai.untilCalls(1)
        XCTAssertEqual(ai.calls[0].connectArgs, ConnectBrowserProbe.connectArgs(service: "slack"))
        XCTAssertEqual(ai.calls[0].extraEnvironment, [:])

        for tool in ["connect_start", "request_secret", "connect_status"] {
            let answer = await session.handle(request(tool, #"{"kind":"slack_config_token","label":"Token"}"#))
            XCTAssertEqual(answer.error?.code, .closed, tool)
            XCTAssertEqual(answer.error?.message, ConnectAssistantSession.probingMessage, tool)
        }
        XCTAssertTrue(driver.starts.isEmpty)
        XCTAssertNil(session.controller?.pendingCard)
        XCTAssertEqual(session.state, .thinking)

        answerProbe(#"[{"id":"b1"}]"#, call: 0)
        await session.prepared()
        let status = await session.handle(request("connect_status"))
        XCTAssertNil(status.error, "after the probe the run's calls reach the controller")
    }

    /// The probe's answer holds for one run only: closed with no browser,
    /// reopened once the extension is connected, the run drives the browser.
    func testEveryRunProbesAgain() async {
        let session = await pausedRun()
        XCTAssertEqual(session.mode, .words)

        session.close()
        XCTAssertTrue(session.browserAvailable)
        let second = await startRun(session, probe: #"[{"id":"b1"}]"#)
        XCTAssertEqual(ai.calls[second - 1].prompt, ConnectBrowserProbe.prompt, "the reopened run probed")
        XCTAssertEqual(session.mode, .browser)
        XCTAssertEqual(ai.calls[second].connectArgs?.last, "browser")

        // Retry probes again too.
        session.retry()
        await ai.untilCalls(second + 2)
        XCTAssertEqual(ai.calls[second + 1].prompt, ConnectBrowserProbe.prompt)
    }

    func testProbeReadsResultDefensively() {
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: "[]"), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: " [ ] "), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: #"[{"id":"b1","name":"Chrome"}]"#), .browser)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: #"{"browsers":[{"id":"b1"}]}"#), .browser)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: #"{"browsers":[]}"#), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: #"[{"id":"b1","name":"Chr"#), .browser, "a cut summary")
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: "["), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: "Browser extension is not connected."), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: "No browsers found"), .words)
        XCTAssertEqual(ConnectBrowserProbe.mode(fromResult: ""), .words)
        XCTAssertTrue(ConnectBrowserProbe.isBrowserTool("mcp__claude-in-chrome__navigate"))
        XCTAssertTrue(ConnectBrowserProbe.isBrowserTool("claude-in-chrome:list_connected_browsers",
                                                        named: ConnectBrowserProbe.listTool))
        XCTAssertFalse(ConnectBrowserProbe.isBrowserTool("claude-in-chrome:navigate", named: ConnectBrowserProbe.listTool))
        XCTAssertFalse(ConnectBrowserProbe.isBrowserTool("connect_start"))
    }

    func testProbeFailureIsWords() async {
        let session = make(browserHarness)
        session.start()
        await ai.untilCalls(1)
        ai.finish(call: 0, throwing: WatchtowerAIError.exitCode(1, "probe failed"))
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(ai.calls[1].connectArgs?.last, "words")
        XCTAssertNotEqual(session.state, .browserMissing, "no answer is no pause")
        XCTAssertNil(session.presentation.browserGuide, "no answer offers no guide")
    }

    // MARK: - Probe timeout (#2352)

    /// A browser session whose probe runs on `clock`.
    private func makeTimed(_ clock: ConnectTestClock) -> ConnectAssistantSession {
        let session = ConnectAssistantSession(
            service: "slack", displayName: "Slack", harnesses: [browserHarness, wordsHarness], initial: browserHarness,
            driver: driver, aiService: ai, probe: ConnectBrowserProbe(aiService: ai, clock: clock),
            gate: EmbeddedStreamGate())
        addTeardownBlock { @MainActor in session.close() }
        return session
    }

    /// Runs the probe at `call` out of time: its timer registered, then due.
    private func timeOut(_ clock: ConnectTestClock, call: Int) async {
        await ai.untilCalls(call + 1)
        _ = await clock.sleepers(1, orAnswer: [Task<Void, Never>]())
        clock.advance(by: ConnectBrowserProbe.answerTimeout)
    }

    /// No answer before the first turn: the run goes on in words, as for a
    /// failed probe, and the probe's late answer changes nothing.
    func testProbeTimeoutBeforeFirstTurnGoesOnInWords() async {
        let clock = ConnectTestClock()
        let session = makeTimed(clock)
        session.start()
        XCTAssertEqual(session.state, .thinking)
        await timeOut(clock, call: 0)
        await session.prepared()
        await session.engine?.started()
        XCTAssertTrue(ai.terminated[0], "the probe's turn ended at the timeout")
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(ai.calls[1].connectArgs?.last, "words")
        XCTAssertNil(session.presentation.browserGuide, "no answer offers no guide")

        // The late answer finds the stream torn down: nothing is enqueued, so
        // nothing can reach the session after these checks either.
        XCTAssertFalse(answerProbe(#"[{"id":"b1"}]"#, call: 0), "a late answer is never read")
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(ai.calls.count, 2)
    }

    /// Check again while paused gets no answer: the pause stays with
    /// "Couldn't check the browser", and a second Check again probes afresh.
    func testCheckAgainTimeoutKeepsThePause() async {
        let clock = ConnectTestClock()
        let session = makeTimed(clock)
        session.start()
        await ai.untilCalls(1)
        answerProbe("[]", call: 0)
        await session.prepared()
        XCTAssertEqual(session.state, .browserMissing)

        session.checkBrowser()
        await timeOut(clock, call: 1)
        await session.prepared()
        XCTAssertTrue(ai.terminated[1])
        XCTAssertEqual(session.browserCheck, .failed)
        XCTAssertEqual(session.state, .browserMissing)
        XCTAssertEqual(session.presentation.browserGuide?.note, "Couldn't check the browser — try again.")
        XCTAssertEqual(session.presentation.actions, [.checkBrowser, .continueWithoutBrowser, .setUpByHand])
        XCTAssertFalse(answerProbe(#"[{"id":"b1"}]"#, call: 1), "the timed-out check's late answer is never read")
        XCTAssertEqual(session.state, .browserMissing)
        XCTAssertNil(session.engine)

        session.checkBrowser()
        await ai.untilCalls(3)
        answerProbe(#"[{"id":"b1"}]"#, call: 2)
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(session.mode, .browser, "the next check is its own probe")
        XCTAssertEqual(ai.calls[3].connectArgs?.last, "browser")
    }

    /// Check again mid-run gets no answer: the run stays in words with the
    /// guide, and no follow-up turn is sent.
    func testMidRunCheckAgainTimeout() async {
        let clock = ConnectTestClock()
        let session = makeTimed(clock)
        session.start()
        await ai.untilCalls(1)
        answerProbe(#"[{"id":"b1"}]"#, call: 0)
        await session.prepared()
        await session.engine?.started()
        let turn = ai.calls.count - 1
        ai.emit(.toolStart(ChatToolStart(turnID: "t", id: "n1", name: "claude-in-chrome:navigate", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "t", id: "n1", ok: true, summary: ConnectBrowserProbe.lostMarker,
                                     sources: [])),
                call: turn)
        await untilObserved { session.mode == .words }
        session.checkBrowser()
        await timeOut(clock, call: turn + 1)
        await session.browserChecked()
        XCTAssertTrue(ai.terminated[turn + 1])
        XCTAssertEqual(session.browserCheck, .failed)
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(session.presentation.actions, [.cancel, .checkBrowser])
        XCTAssertFalse(answerProbe(#"[{"id":"b1"}]"#, call: turn + 1), "a late answer is never read")
        XCTAssertEqual(session.mode, .words)
        // Follow-ups wait for the open turn: end it and read what goes out.
        ai.emit(.text("Continuing in words."), call: turn)
        ai.finish(call: turn)
        await ai.untilCalls(turn + 3)
        let followUp = ai.calls[turn + 2]
        XCTAssertTrue(followUp.prompt.contains(ConnectBrowserProbe.lostFollowUp))
        XCTAssertFalse(followUp.prompt.contains(ConnectBrowserProbe.foundFollowUp), "a timed-out check finds nothing")
        XCTAssertEqual(followUp.connectArgs?.last, "words")
    }

    /// Cancel while the probe waits wins over the timeout: the probe ends
    /// at once, and the timer it leaves behind is gone with it.
    func testCancelDuringProbeBeatsTheTimeout() async {
        let clock = ConnectTestClock()
        let session = makeTimed(clock)
        session.start()
        await ai.untilCalls(1)
        _ = await clock.sleepers(1, orAnswer: [Task<Void, Never>]())
        session.cancel()
        XCTAssertEqual(session.state, .empty)
        await untilTurn { self.ai.terminated[0] && clock.sleeperCount == 0 }
        clock.advance(by: ConnectBrowserProbe.answerTimeout)
        XCTAssertEqual(session.state, .empty)
        XCTAssertNil(session.engine)
        XCTAssertEqual(ai.calls.count, 1)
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

    // MARK: - Words typed during a turn

    private func queue(_ text: String, on session: ConnectAssistantSession) throws -> EmbeddedChatEngine {
        let engine = try XCTUnwrap(session.engine)
        engine.draft = text
        XCTAssertTrue(engine.sendDraft())
        XCTAssertEqual(engine.waiting.map(\.typed), [text])
        return engine
    }

    private func turnBusy(_ session: ConnectAssistantSession) async throws {
        driver.startResults = [.failure(.busy)]
        _ = await session.handler(for: try XCTUnwrap(session.controller))(request("connect_start"))
        XCTAssertEqual(session.state, .busy)
    }

    /// Another window holds the sign-in: the panel hides the composer, so what waited goes back to it at once.
    func testBusyReturnsTheWaitingWords() async throws {
        let session = make(wordsHarness)
        _ = await startRun(session)
        let engine = try queue("which workspace?", on: session)
        try await turnBusy(session)
        let returned = await metWithinTurns { engine.waiting.isEmpty }
        XCTAssertTrue(returned)
        XCTAssertEqual(engine.draft, "which workspace?")

        // The agent's next start goes through: the composer is back, with the words.
        _ = await session.handler(for: try XCTUnwrap(session.controller))(request("connect_start"))
        XCTAssertTrue(session.state.acceptsQuestions)
        XCTAssertEqual(session.engine?.draft, "which workspace?")
    }

    /// The turn ends in the same moment, before the words went back: it starts no next one.
    func testATurnEndingWhileBusyStartsNoWaitingMessage() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let engine = try queue("which workspace?", on: session)
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: turn)
        driver.startResults = [.failure(.busy)]
        _ = await session.handler(for: try XCTUnwrap(session.controller))(request("connect_start"))
        ai.finish(call: turn)
        let ended = await metWithinTurns { !engine.isBusy && engine.waiting.isEmpty }
        XCTAssertTrue(ended)
        XCTAssertEqual(ai.calls.count, turn + 1, "nobody would see that turn")
        XCTAssertEqual(engine.draft, "which workspace?")
    }

    /// The message waits for its slot while another window takes the sign-in: its turn would run behind a hidden panel.
    func testAWaitingMessageGetsNoSlotWhileBusy() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let session = make(wordsHarness, gate: gate)
        let turn = await startRun(session)
        let engine = try queue("which workspace?", on: session)
        let other = UUID()
        gate.enqueue(other) {}
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: turn)
        ai.finish(call: turn)
        let waits = await metWithinTurns { engine.isQueued }
        XCTAssertTrue(waits)

        try await turnBusy(session)
        gate.release(other)
        await engine.started()
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.draft, "which workspace?")
        XCTAssertEqual(ai.calls.count, turn + 1)
        XCTAssertEqual(gate.active, [])
    }

    func testRetryKeepsTheWordsOfTheFailedRun() async throws {
        let session = make(wordsHarness)
        let turn = await startRun(session)
        let old = try queue("which workspace?", on: session)
        ai.finish(call: turn, throwing: WatchtowerAIError.exitCode(1, "boom"))
        await untilObserved { if case .failed = session.state { true } else { false } }
        XCTAssertEqual(old.draft, "which workspace?")

        session.retry()
        await session.prepared()
        let engine = try XCTUnwrap(session.engine)
        await engine.started()
        XCTAssertFalse(engine === old)
        XCTAssertEqual(engine.draft, "which workspace?", "in the field")
        XCTAssertTrue(engine.waiting.isEmpty)
        XCTAssertEqual(ai.calls.last?.prompt, ConnectAssistantSession.startPrompt, "not sent by itself")
        XCTAssertEqual(ai.calls.count, turn + 2)
    }

    /// Through the browser pause too, where the session has no engine; Close lets them go.
    func testStartAfterCancelKeepsTheWordsUntilClose() async throws {
        let session = make(wordsHarness)
        _ = await startRun(session)
        _ = try queue("which workspace?", on: session)
        session.cancel()
        session.switchHarness(browserHarness)
        let probe = ai.calls.count
        session.start()
        await ai.untilCalls(probe + 1)
        answerProbe("[]", call: probe)
        await session.prepared()
        XCTAssertEqual(session.state, .browserMissing)
        session.retry()
        await ai.untilCalls(probe + 2)
        answerProbe("[]", call: probe + 1)
        await session.prepared()
        session.continueWithoutBrowser()
        await session.prepared()
        XCTAssertEqual(session.engine?.draft, "which workspace?")

        session.close()
        session.switchHarness(wordsHarness)
        _ = await startRun(session)
        XCTAssertEqual(session.engine?.draft, "", "a closed panel starts afresh")
    }

    /// The run's own first message, withdrawn from a slot wait, is no words of the customer's.
    func testTheStartPromptNeverReachesTheField() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let session = make(wordsHarness, gate: gate)
        let other = make(wordsHarness, gate: gate)
        _ = await startRun(other)
        session.start()
        await session.prepared()
        XCTAssertEqual(session.engine?.isQueued, true)
        _ = try queue("which workspace?", on: session)
        session.cancel()
        session.start()
        await session.prepared()
        XCTAssertEqual(session.engine?.draft, "which workspace?")
    }

    /// The composer's own Cancel and Stop during the slot wait, with the run still going.
    func testCancelAndStopInTheSlotWaitReturnOnlyTheCustomersWords() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let other = make(wordsHarness, gate: gate)
        _ = await startRun(other)
        let presses: [(EmbeddedChatEngine) -> Void] = [{ $0.cancelQueued() }, { $0.stop() }]
        for press in presses {
            let session = make(wordsHarness, gate: gate)
            session.start()
            await session.prepared()
            let engine = try queue("which workspace?", on: session)
            XCTAssertTrue(engine.isQueued)
            press(engine)
            XCTAssertFalse(engine.isQueued)
            XCTAssertEqual(engine.draft, "which workspace?")
        }
    }

    /// Words the customer typed stay theirs, also when they read like the run's first message.
    func testATypedStartIsCarriedIntoTheNextRun() async throws {
        let session = make(wordsHarness)
        for typed in ["Start", "Start\nwith the test workspace"] {
            _ = await startRun(session)
            session.engine?.draft = typed
            session.cancel()
            _ = await startRun(session)
            XCTAssertEqual(session.engine?.draft, typed)
            session.close()
        }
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
                probe: ConnectBrowserProbe(aiService: ai), gate: EmbeddedStreamGate())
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
