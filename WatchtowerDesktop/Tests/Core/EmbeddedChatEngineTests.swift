import XCTest
import GRDB
import ChatWire
import WatchtowerTestSupport
@testable import WatchtowerCore

@MainActor
final class EmbeddedChatEngineTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!
    private var gate: EmbeddedStreamGate!
    private var clock = ChatTestClock()

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        conversationID = try pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
        ai = ScriptedAIService()
        gate = EmbeddedStreamGate(limit: 3)
        clock = ChatTestClock(now: Date())
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    private func spec(
        conversationID: Int64? = nil,
        toolAccess: ChatSurfaceSpec.ToolAccess = .draftOnly,
        ownerInstructions: Bool = false,
        postTurn: @escaping @MainActor (ChatPostTurnInput) async -> ChatPostTurnResult = ChatPostTurnResult.identity
    ) -> ChatSurfaceSpec {
        let id = conversationID ?? self.conversationID
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: id),
            persistence: .database(conversationID: id),
            toolAccess: toolAccess,
            ownerInstructions: ownerInstructions,
            systemPrompt: { "SYSTEM" },
            turnPrompt: { $0.text },
            postTurn: postTurn,
            emptyHint: "Ask about this idea"
        )
    }

    /// A turn's own prompt, without the replayed history every turn after
    /// the first carries (#604 G11).
    private func ownTurn(_ prompt: String) -> String {
        guard let end = prompt.range(of: EmbeddedChatReplay.footer + "\n\n") else { return prompt }
        return String(prompt[end.upperBound...])
    }

    /// A spec whose provider the test switches between turns.
    private func switchingSpec(_ options: @escaping @MainActor () -> ChatRunOptions) -> ChatSurfaceSpec {
        let base = spec()
        let system = { @MainActor () -> String in "SYSTEM" }
        return ChatSurfaceSpec(key: base.key, persistence: base.persistence, toolAccess: .draftOnly, ownerInstructions: false,
                               systemPrompt: system, emptyHint: "", runOptions: options)
    }

    private func makeEngine(
        spec: ChatSurfaceSpec? = nil,
        store: EmbeddedChatStore? = nil,
        mirror: EmbeddedDraftMirror? = nil
    ) -> EmbeddedChatEngine {
        let spec = spec ?? self.spec()
        let clock = self.clock
        let store = store ?? DatabaseEmbeddedChatStore(dbPool: pool, conversationID: spec.key.conversationID ?? 0)
        return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: gate, draftMirror: mirror,
                                  localOnly: { .off }, clock: { clock.now })
    }

    private func rows(_ id: Int64? = nil) throws -> [ChatMessageRecord] {
        let conv = id ?? conversationID
        return try pool.read { db in try ChatMessageQueries.fetchByConversation(db, conversationID: conv) }
    }

    private func waitIdle(_ engine: EmbeddedChatEngine) async -> Bool {
        await waitForCondition { !engine.isStreaming }
    }

    // MARK: - Full turn

    func testTheSpecsOwnerInstructionsChoiceReachesTheCliCall() async throws {
        let on = makeEngine(spec: spec(ownerInstructions: true))
        XCTAssertTrue(on.send("hi"))
        await on.finished()
        XCTAssertEqual(ai.calls.last?.ownerInstructions, true)
        let off = makeEngine(spec: spec(conversationID: nil, ownerInstructions: false))
        XCTAssertTrue(off.send("hi"))
        await off.finished()
        XCTAssertEqual(ai.calls.last?.ownerInstructions, false)
    }

    /// Only a database chat with the owner's instructions looks up remember
    /// marks: a setup assistant's in-memory ids can collide with another
    /// chat's ledger row, and its Undo would forget a real line.
    func testOnlyADatabaseChatWithInstructionsShowsRememberMarks() {
        XCTAssertTrue(spec(ownerInstructions: true).showsRememberMarks)
        XCTAssertFalse(spec(ownerInstructions: false).showsRememberMarks)
        let memory = ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "setup", contextID: "", conversationID: nil),
                                     persistence: .memory, toolAccess: .draftOnly, ownerInstructions: true,
                                     systemPrompt: { "S" }, emptyHint: "")
        XCTAssertFalse(memory.showsRememberMarks)
    }

    func testFullTurnStreamsIntoTheLiveRowAndCommitsTheReply() async throws {
        let engine = makeEngine()
        XCTAssertTrue(engine.send("What is this idea about?"))
        await engine.finished()
        XCTAssertTrue(engine.isStreaming)
        XCTAssertEqual(try rows().map(\.role), ["user", "assistant"], "owner row on disk before any event")
        XCTAssertEqual(ai.calls.first?.systemPrompt, "SYSTEM")
        XCTAssertEqual(ai.calls.first?.prompt, "What is this idea about?")
        XCTAssertNil(ai.calls.first?.toolMode, "draft-only surface (AGENT-04)")
        XCTAssertEqual(ai.calls.first?.dbPath, pool.path)

        ai.emit(.sessionID("s1"), .text("It is "), .text("about X."))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "It is about X." })
        let liveID = try XCTUnwrap(engine.liveTurn?.messageID)
        XCTAssertEqual(engine.messages.last?.message.text, "", "deltas never touch the rows")

        ai.emit(.turnComplete("It is about X."), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.id, liveID)
        XCTAssertEqual(reply.text, "It is about X.")
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(engine.messages.map(\.message.text), ["What is this idea about?", "It is about X."])
        let conv = conversationID
        let sessionID = try await pool.read { db in try ChatConversationQueries.fetchByID(db, id: conv)?.sessionID }
        XCTAssertNil(sessionID, "no session is resumed, so its id is not kept (#604 G11)")
    }

    /// `ai query --persist` could not write the reply (`save_error`): the
    /// embedded chat shows Go's sentence as the main chat does, and it stays
    /// after the turn ends — the answer is not silently gone on reload.
    func testAProcessSaveErrorIsShownAndOutlivesTheTurn() async throws {
        let engine = makeEngine()
        XCTAssertTrue(engine.send("Hi"))
        await engine.finished()
        ai.emit(.text("Answer."), .saveError("Couldn't save the reply: disk I/O error"))
        expectTrue(await waitForCondition { engine.bannerError != nil })
        XCTAssertEqual(engine.bannerError, "Couldn't save the reply: disk I/O error", "Go's sentence, no doubled prefix")
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(engine.bannerError, "Couldn't save the reply: disk I/O error", "raised while the turn ran: it stays")
    }

    /// The same save failure on two turns in a row: the second turn's
    /// warning survives its end too (tracked per turn, not by its text).
    func testTheSameSaveErrorOnTheNextTurnStillOutlivesIt() async throws {
        let sentence = "Couldn't save the reply: disk I/O error"
        let engine = makeEngine()
        for turn in 1...2 {
            XCTAssertTrue(engine.send("Hi \(turn)"))
            await engine.finished()
            ai.emit(.text("Answer."), .saveError(sentence))
            expectTrue(await waitForCondition { [ai] in ai?.calls.count == turn && engine.bannerError == sentence })
            ai.emit(.done)
            ai.finish()
            expectTrue(await waitIdle(engine))
            XCTAssertEqual(engine.bannerError, sentence, "turn \(turn): raised while it ran, so it stays")
        }
    }

    /// `ai query --events v2` (claude and codex): a tool call is a step on the
    /// live row and in `chat_turn_steps` as it happens, the text streamed
    /// before it stays (no reset, CHAT-02), the usage lands on the reply,
    /// and the finished row still shows its steps.
    func testToolStepsAndUsageReachTheLiveRowAndTheDatabase() async throws {
        let engine = makeEngine()
        XCTAssertTrue(engine.send("Which targets are open?"))
        await engine.finished()
        let turnID = try XCTUnwrap(engine.liveTurn?.turnID)
        let messageID = try XCTUnwrap(engine.liveTurn?.messageID)

        ai.emit(.text("Let me check."),
                .toolStart(ChatToolStart(turnID: "query", id: "t1", name: "list_targets", argsJSON: "{}")))
        expectTrue(await waitForCondition { engine.liveTurn?.steps.map(\.id) == ["t1"] })
        expectTrue(await waitForCondition {
            (try? self.pool.read { db in try ChatStepQueries.fetch(db, messageIDs: [messageID])[messageID]?.count }) == 1
        }, "the step is written as it starts, not at the turn's end")

        ai.emit(.toolEnd(ChatToolEnd(turnID: "query", id: "t1", ok: false, summary: "no access", sources: [])),
                .text("\n\nTwo are open."),
                .usage(ChatUsage(turnID: "query", tokensIn: 50, tokensOut: 7, model: "gpt-x")), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))

        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.turnID, turnID)
        XCTAssertEqual(reply.text, "Let me check.\n\nTwo are open.", "the pre-tool text is never wiped")
        XCTAssertEqual(reply.tokensIn, 50)
        XCTAssertEqual(reply.tokensOut, 7)
        XCTAssertEqual(reply.model, "gpt-x")
        let stored = try await pool.read { db in try ChatStepQueries.fetch(db, messageIDs: [messageID])[messageID] ?? [] }
        XCTAssertEqual(stored.map(\.toolID), ["t1"])
        XCTAssertEqual(stored.first?.okFlag, 0, "a failed tool is a red step, not a turn error")
        XCTAssertEqual(engine.messages.last?.steps.map(\.toolID), ["t1"], "the finished row keeps its steps")
    }

    /// postTurn reads directives from the text after the reply's last tool
    /// call started only (TGT-BRIEF-03); the stored reply keeps the whole
    /// text, and a late synthetic step end moves nothing.
    func testPostTurnGetsTheTextAfterTheLastToolStep() async throws {
        var input: ChatPostTurnInput?
        let engine = makeEngine(spec: spec { input = $0; return .identity($0) })
        engine.send("q")
        await engine.finished()
        ai.emit(.text("Draft."),
                .toolStart(ChatToolStart(turnID: "query", id: "t1", name: "list_targets", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "query", id: "t1", ok: true, summary: "ok", sources: [])),
                .text(" Middle."),
                .toolStart(ChatToolStart(turnID: "query", id: "t2", name: "get_target", argsJSON: "{}")),
                .toolEnd(ChatToolEnd(turnID: "query", id: "t2", ok: true, summary: "ok", sources: [])),
                .text(" Final."),
                // A provider closing a step whose result line it skipped,
                // after the final text: not a cutoff.
                .toolEnd(ChatToolEnd(turnID: "query", id: "t3", ok: false, summary: "", sources: [])), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(input?.reply, "Draft. Middle. Final.")
        XCTAssertEqual(input?.finalText, " Final.")
    }

    /// A stored session id is never resumed (#604 G11): a Claude turn of a
    /// chat with history sends the system prompt and replays the history.
    func testAStoredSessionIsNeverResumedAndTheHistoryIsReplayed() async throws {
        let conv = conversationID
        try await pool.write { db in
            try ChatConversationQueries.updateSessionID(db, id: conv, sessionID: "old")
            try ChatMessageQueries.insert(db, conversationID: conv, role: "user", text: "first question")
            try ChatMessageQueries.insert(db, conversationID: conv, role: "assistant", text: "first answer")
        }
        let engine = makeEngine()
        engine.send("again")
        await engine.finished()
        let call = try XCTUnwrap(ai.calls.first)
        XCTAssertEqual(call.systemPrompt, "SYSTEM")
        XCTAssertNil(call.sessionID)
        XCTAssertTrue(call.prompt.hasPrefix(EmbeddedChatReplay.header), call.prompt)
        XCTAssertTrue(call.prompt.contains("Owner: first question\nAssistant: first answer\n"), call.prompt)
        XCTAssertTrue(call.prompt.hasSuffix(EmbeddedChatReplay.footer + "\n\nagain"), call.prompt)
    }

    /// The streamed text shows live and reaches the reply's `partial` row, so
    /// a crash keeps it. The row is the `--persist` run's: its flush cadence
    /// (first delta at once, then at most once a second) is pinned in Go by
    /// `TestEmbeddedTurn_FlushCadence`.
    func testStreamedTextReachesThePartialRow() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("a"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "a" })
        ai.emit(.text("b"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "ab" })
        expectTrue(await waitForCondition { (try? self.rows().last?.text) == "ab" })
        XCTAssertEqual(try rows().last?.status, "partial", "a crash now keeps the partial text")
    }

    func testHundredDeltasLeaveTheRowsAlone() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        let before = engine.messages
        for _ in 0..<100 { ai.emit(.text("x")) }
        expectTrue(await waitForCondition { engine.liveTurn?.fullText.count == 100 })
        XCTAssertEqual(engine.messages, before, "only the live row changes while streaming")
    }

    // MARK: - Stop / error / retry

    func testStopKeepsThePartialTextAndEndsTheProcess() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("half an ans"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "half an ans" })
        engine.stop()
        await engine.finished()
        XCTAssertFalse(engine.isStreaming)
        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.text, "half an ans")
        XCTAssertEqual(reply.status, "partial")
        expectTrue(await waitForCondition { self.ai.terminated.first == true }, "the ai query stream is torn down")
        XCTAssertFalse(engine.canRetry)
    }

    func testErrorEventKeepsPartialTextWithTheRealMessage() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("Partial"), .error("Not logged in · Please run /login"), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.text, "Partial")
        XCTAssertEqual(reply.errorCode, "auth")
        XCTAssertEqual(reply.errorMessage, "Not logged in · Please run /login")
        XCTAssertTrue(engine.canRetry)
    }

    func testThrownErrorBecomesAnErrorRow() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "claude crashed"))
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.errorCode, "internal")
        XCTAssertEqual(reply.errorMessage, "AI query failed (exit 1): claude crashed")
    }

    func testEmptyCompletedReplyIsAnError() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(try rows().last?.status, "error")
        XCTAssertEqual(try rows().last?.errorMessage, EmbeddedChatEngine.emptyReplyMessage)
    }

    /// A tool-mode turn whose tool calls recorded a proposal but wrote no
    /// prose is not an empty reply: it completes with a line naming the
    /// proposals, and offers no Retry that would propose them again.
    func testProposalOnlyTurnCompletesWithoutRetry() async throws {
        let reply = try await actionsOnlyReply([("pending", "", "")])
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Proposed 1 change(s) — approve or reject them in Inbox › Needs approval.")
    }

    /// A tool the owner pre-approved ran at once: the line says what was
    /// done, not that it waits for approval.
    func testActionsOnlyTurnNamesWhatRanUnderTrust() async throws {
        let reply = try await actionsOnlyReply([("applied", "Call Vasya", "")])
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Done: create_target (Call Vasya).")
        XCTAssertFalse(reply.text.contains("Needs approval"))
    }

    /// A tool call that failed says so.
    func testActionsOnlyTurnNamesWhatFailed() async throws {
        let reply = try await actionsOnlyReply([("failed", "r", "jira refused"), ("pending", "r", "")])
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, """
            Failed: create_target (jira refused).
            Proposed 1 change(s) — approve or reject them in Inbox › Needs approval.
            """)
    }

    /// A chat's built-in call that failed is named by its tool and a fixed
    /// word: its error is the command's raw output, never copied into the
    /// reply (#2595 final review, codex P2-6).
    func testActionsOnlyTurnNeverCopiesABuiltinCallsOutput() {
        func row(_ error: String) -> AgentAction {
            AgentAction(id: 1, tool: BuiltinCallProposal.tool, external: true,
                        argsJSON: #"{"tool":"Bash","input":{"command":"cat secrets"},"cwd":"/w"}"#,
                        status: "failed", error: error)
        }
        XCTAssertEqual(EmbeddedChatEngine.actionsOnlyText([row("AKIA-raw-output\nmore")]), "Failed: Bash (failed).")
        XCTAssertEqual(EmbeddedChatEngine.actionsOnlyText([row(BuiltinCallProposal.interrupted)]),
                       "Failed: Bash (interrupted).")
    }

    /// One tool-mode turn that wrote no prose while its tool calls recorded
    /// `actions` (status, reason, error); returns its stored reply, and
    /// checks no Retry is offered (it would repeat the calls).
    private func actionsOnlyReply(_ actions: [(String, String, String)]) async throws -> ChatMessageRecord {
        let engine = makeEngine(spec: spec(toolAccess: .actions(surface: "main")))
        engine.send("make a task of it")
        await engine.finished()
        let turnID = try XCTUnwrap(ai.calls.first?.toolMode?.turnID)
        let conv = conversationID
        try await pool.write { db in
            for (status, reason, error) in actions {
                _ = try TestDatabase.insertAgentAction(db, reason: reason, conversationID: conv, turnID: turnID,
                                                       status: status, error: error)
            }
        }
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertFalse(engine.canRetry, "a Retry would run the tool calls again under a new turn id")
        return try XCTUnwrap(try rows().last)
    }

    /// A tool-mode turn with no prose whose recorded tool calls cannot be
    /// read fails as `tools_unverified` with no Retry — live, and again when
    /// the chat is reopened: a pre-approved tool may already have run.
    func testUnreadableActionsFailTheTurnWithoutRetryEvenAfterReopen() async throws {
        let engine = makeEngine(spec: spec(toolAccess: .actions(surface: "main")))
        engine.send("q")
        await engine.finished()
        // The receipts table is gone: the lookup throws.
        try await pool.write { db in try db.execute(sql: "DROP TABLE agent_actions") }
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(try rows().last)
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.errorCode, "tools_unverified")
        XCTAssertTrue(reply.errorMessage?.hasPrefix("Couldn't read what this reply's tools did") == true)
        XCTAssertFalse(engine.canRetry)

        let reopened = makeEngine(spec: spec(toolAccess: .actions(surface: "main")))
        reopened.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertFalse(reopened.canRetry, "a reopened chat never reruns tools that may have run")
    }

    /// Whether a turn ran with a tool mode lives and ends with that turn: a
    /// tool-mode turn that failed leaves nothing behind, so its Retry —
    /// started on a provider without the chat gate, so without a tool mode
    /// — has its empty reply judged as tool-less (retryable, no receipt
    /// lookup), not as the failed turn's.
    func testToolModeFlagEndsWithItsTurn() async throws {
        ProviderCatalogFixture.seedShared()
        var configured = "claude"
        let store = FlakyStore()
        store.failActions = true
        let base = spec(toolAccess: .actions(surface: "main"))
        let folderRun = { @MainActor () -> ChatRunOptions in ChatRunOptions(readFolder: "/work/acme") }
        let folderSpec = ChatSurfaceSpec(key: base.key, persistence: .memory, toolAccess: base.toolAccess,
                                         ownerInstructions: false, systemPrompt: { "SYSTEM" }, emptyHint: "",
                                         runOptions: folderRun)
        let clock = self.clock
        let engine = EmbeddedChatEngine(spec: folderSpec, store: store, aiService: ai, gate: gate,
                                        currentProvider: { configured }, clock: { clock.now })
        engine.send("q")
        await engine.finished()
        XCTAssertNotNil(ai.calls.last?.toolMode)
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "crashed"))
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)

        configured = "codex"
        engine.retry()
        await engine.finished()
        XCTAssertNil(ai.calls.last?.toolMode)
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(engine.messages.last?.message.errorMessage, EmbeddedChatEngine.emptyReplyMessage)
        XCTAssertTrue(engine.canRetry)
    }

    /// A turn without a tool mode recorded nothing: its empty reply keeps
    /// the retryable empty-reply path, and no receipt is looked up.
    func testToolLessEmptyReplyKeepsRetryWithoutAReceiptLookup() async throws {
        let store = FlakyStore()
        store.failActions = true
        let engine = makeEngine(store: store)
        engine.send("q")
        await engine.finished()
        XCTAssertNil(ai.calls.last?.toolMode)
        ai.emit(.done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(engine.messages.last?.message)
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.errorMessage, EmbeddedChatEngine.emptyReplyMessage)
        XCTAssertTrue(engine.canRetry)
    }

    /// The configured provider is read at each turn's start, not when the
    /// cached engine was made: a folder turn after the owner switched to a
    /// provider without the chat gate sends no tool mode, and the switch back
    /// sends it again.
    func testFolderTurnFollowsTheConfiguredProviderAtTurnStart() async throws {
        ProviderCatalogFixture.seedShared()
        var configured = "claude"
        let base = spec(toolAccess: .actions(surface: "main"))
        let folderRun = { @MainActor () -> ChatRunOptions in ChatRunOptions(readFolder: "/work/acme") }
        let folderSpec = ChatSurfaceSpec(key: base.key, persistence: base.persistence, toolAccess: base.toolAccess,
                                         ownerInstructions: false, systemPrompt: { "SYSTEM" }, emptyHint: "",
                                         runOptions: folderRun)
        let clock = self.clock
        let engine = EmbeddedChatEngine(
            spec: folderSpec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
            aiService: ai, gate: gate, currentProvider: { configured }, clock: { clock.now })
        let turn = { (text: String) async in
            let before = self.ai.calls.count
            engine.send(text)
            await engine.finished()
            _ = await waitForCondition { self.ai.calls.count == before + 1 }
            self.ai.emit(.text("ok"), .turnComplete("ok"), .done)
            self.ai.finish()
            _ = await self.waitIdle(engine)
        }
        await turn("one")
        configured = "codex"
        await turn("two")
        configured = "claude"
        await turn("three")
        XCTAssertEqual(ai.calls.map { $0.toolMode?.surface }, ["main", nil, "main"])
        XCTAssertEqual(ai.calls.map(\.provider), [nil, nil, nil], "the CLI resolves the configured provider itself")
    }

    /// The replay names the chat-history reads only for a turn that mounts
    /// them on a conversation the reads accept; a code question (whose
    /// history stays out of tools) or a turn without a tool mode gets the
    /// bare count.
    func testReplayNamesHistoryReadsOnlyWhenTheTurnCanUseThem() {
        let mode = ChatToolMode(surface: "main", conversationID: 1, turnID: "t")
        func spec(_ contextType: String, _ access: ChatSurfaceSpec.ToolAccess) -> ChatSurfaceSpec {
            ChatSurfaceSpec(key: EmbeddedChatKey(contextType: contextType, contextID: "1", conversationID: 1),
                            persistence: .database(conversationID: 1), toolAccess: access, ownerInstructions: false,
                            systemPrompt: { "" }, emptyHint: "")
        }
        XCTAssertTrue(EmbeddedChatEngine.namesHistoryReads(spec("idea", .actions(surface: "main")), toolMode: mode))
        XCTAssertFalse(EmbeddedChatEngine.namesHistoryReads(spec("idea", .actions(surface: "main")), toolMode: nil),
                       "a turn without a tool mode has no history reads")
        for unreadable in ["code_question", "spec_review_thread", "owner_ask_explain", "review_reviewer"] {
            XCTAssertFalse(EmbeddedChatEngine.namesHistoryReads(spec(unreadable, .actions(surface: "main")), toolMode: mode),
                           "\(unreadable): boundConversation refuses its history")
        }
        XCTAssertFalse(EmbeddedChatEngine.namesHistoryReads(spec("setup", .draftOnly), toolMode: mode))
    }

    func testRetryRerunsTheTurnWithoutASecondOwnerRow() async throws {
        let engine = makeEngine()
        engine.send("the question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))

        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertEqual(ownTurn(ai.calls[1].prompt), "the question")
        ai.emit(.text("answer"), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
        let all = try rows()
        XCTAssertEqual(all.filter(\.isUser).count, 1, "the owner row is never written twice")
        XCTAssertEqual(all.map(\.status), ["complete", "error", "complete"])
        XCTAssertFalse(engine.canRetry)
    }

    func testRetryIsRefusedAfterASuccessfulTurn() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("fine"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
    }

    // MARK: - postTurn

    func testPostTurnReplacesTheReplyAndAppendsNotices() async throws {
        var seen: ChatPostTurnInput?
        let engine = makeEngine(spec: spec { input in
            seen = input
            return ChatPostTurnResult(displayText: "(proposed 1 action(s))", notices: ["Applied: x"],
                                      failure: "Couldn't read one block")
        })
        engine.send("do it")
        await engine.finished()
        ai.emit(.text("```watchtower-action {}```"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(seen?.reply, "```watchtower-action {}```")
        let all = try rows()
        XCTAssertEqual(all.map(\.role), ["user", "assistant", "system"])
        XCTAssertEqual(all[1].text, "(proposed 1 action(s))")
        XCTAssertEqual(all[2].text, "Applied: x")
        XCTAssertEqual(engine.postTurnResults[all[1].id]?.failure, "Couldn't read one block")
    }

    func testPostTurnNeverRunsOnAStoppedOrFailedTurn() async throws {
        var calls = 0
        let engine = makeEngine(spec: spec { calls += 1; return .identity($0) })
        engine.send("q")
        await engine.finished()
        ai.emit(.text("partial directive"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "partial directive" })
        engine.stop()
        await engine.finished()
        engine.send("q2")
        await engine.finished()
        ai.finish(call: 1, throwing: WatchtowerAIError.exitCode(1, "x"))
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(calls, 0)
    }

    func testOnTurnFinishedReportsTheOutcome() async throws {
        var outcomes: [EmbeddedChatEngine.TurnOutcome] = []
        let engine = makeEngine()
        engine.onTurnFinished = { outcomes.append($0) }
        engine.send("q")
        await engine.finished()
        ai.emit(.text("a"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        guard case .completed = outcomes.first else { return XCTFail("\(outcomes)") }
    }

    /// Board #670: an action surface's postTurn awaits its writes. Until it
    /// returns the turn stays live and keeps its slot; Stop and a new send
    /// do nothing meanwhile, and the reply then completes as usual.
    func testAnAwaitingPostTurnKeepsTheTurnLiveUntilItReturns() async throws {
        var release: CheckedContinuation<Void, Never>?
        let engine = makeEngine(spec: spec { input in
            await withCheckedContinuation { release = $0 }
            return ChatPostTurnResult(displayText: input.reply, notices: ["Applied: x"])
        })
        engine.send("q")
        await engine.finished()
        ai.emit(.text("answer"))
        ai.finish()
        expectTrue(await waitForCondition { release != nil })

        XCTAssertTrue(engine.isStreaming, "the turn is live while postTurn runs")
        XCTAssertTrue(engine.isFinishing, "and says it can no longer be stopped")
        XCTAssertEqual(gate.active.count, 1, "it keeps its slot")
        engine.stop()
        XCTAssertFalse(engine.send("again"), "no second turn meanwhile")
        var finished = false
        let waiting = Task { await engine.finished(); finished = true }
        // postTurn is still parked on its continuation (never resumed yet),
        // so the turn cannot have ended: finished() must not have returned.
        XCTAssertNotNil(release)
        XCTAssertTrue(engine.isFinishing)
        XCTAssertFalse(finished, "finished() waits for postTurn")
        release?.resume()
        await waiting.value
        XCTAssertTrue(finished)

        XCTAssertFalse(engine.isFinishing)
        XCTAssertFalse(engine.isStreaming, "the turn has ended once finished() returned")
        let all = try rows()
        XCTAssertEqual(all.map(\.role), ["user", "assistant", "system"])
        XCTAssertEqual(all[1].status, "complete", "Stop meanwhile did not cut the turn")
        XCTAssertEqual(gate.active.count, 0)
        XCTAssertEqual(ai.calls.count, 1)
    }

    // MARK: - Tool access

    func testActionSurfaceSendsItsToolMode() async {
        let engine = makeEngine(spec: spec(toolAccess: .actions(surface: "target")))
        engine.send("q")
        await engine.finished()
        let mode = ai.calls.first?.toolMode
        XCTAssertEqual(mode?.surface, "target")
        XCTAssertEqual(mode?.conversationID, conversationID)
        XCTAssertEqual(mode?.contextType, "idea")
    }

    /// A database chat's run writes the owner's row (review I3): the
    /// message shows at once while it does, and Stop is offered — the turn
    /// ends as stopped once the rows landed (the owner's message stays with
    /// a `partial` reply), as for a Stop after the start.
    func testTheOwnersMessageShowsWhileItsRunWritesItAndStopsThere() async throws {
        let engine = makeEngine()
        engine.draft = "my words"
        XCTAssertTrue(engine.sendDraft())
        XCTAssertTrue(engine.isStarting)
        XCTAssertEqual(engine.pendingOwnerText, "my words", "shown before the run wrote it")
        engine.stop()
        await engine.finished()
        expectTrue(await waitIdle(engine))
        XCTAssertNil(engine.pendingOwnerText)
        let stored = try rows()
        XCTAssertEqual(stored.map(\.role), ["user", "assistant"])
        XCTAssertEqual(stored.first?.text, "my words")
        expectTrue(await waitForCondition { (try? self.rows().last?.status) == "partial" })
        XCTAssertEqual(engine.draft, "", "the message was sent, not given back")
    }

    // MARK: - Failures writing

    func testASendThatCannotBeSavedSendsNothingAndKeepsTheText() async throws {
        let conv = conversationID
        let engine = makeEngine()
        try await pool.write { db in try ChatConversationQueries.delete(db, id: conv) }
        engine.draft = "my words"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        // The send is the `--persist` run alone: it found no chat, wrote no
        // row and never reached the provider (Go:
        // TestEmbeddedTurn_GoneConversationWritesNothing).
        XCTAssertEqual(ai.calls.map { $0.persist?.conversationID }, [conv], "only the --persist run")
        XCTAssertTrue(try rows().isEmpty, "nothing goes out without the owner row")
        XCTAssertEqual(engine.draft, "my words")
        XCTAssertEqual(engine.bannerError, "This chat no longer exists.")
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(gate.active.count, 0, "the slot is given back")
    }

    /// A step that cannot be saved raises the banner and leaves the turn
    /// running: bookkeeping never ends the owner's answer (as in the main chat).
    func testAFailedStepWriteRaisesTheBannerAndTheReplyStillCompletes() async throws {
        let store = FlakyStore()
        store.failSteps = true
        let engine = makeEngine(store: store)
        engine.send("q")
        await engine.finished()
        ai.emit(.toolStart(ChatToolStart(turnID: "query", id: "t1", name: "list_targets", argsJSON: "{}")))
        expectTrue(await waitForCondition { engine.bannerError?.contains("Couldn't save a step of the reply") == true })
        ai.emit(.text("Done."), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(engine.messages.last?.message)
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Done.")
        XCTAssertNotNil(engine.bannerError, "a banner raised while the turn ran stays")
    }

    func testAFailedProgressWriteFailsTheTurnAndFreesTheSlot() async throws {
        let store = FlakyStore()
        var postTurnRan = false
        var outcome: EmbeddedChatEngine.TurnOutcome?
        let engine = makeEngine(spec: spec { postTurnRan = true; return .identity($0) }, store: store)
        engine.onTurnFinished = { outcome = $0 }
        engine.send("q")
        await engine.finished()
        store.failProgress = true
        clock.advance(2)
        ai.emit(.text("lost"))
        expectTrue(await waitIdle(engine))
        let reply = try XCTUnwrap(engine.messages.last?.message)
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.errorCode, "internal")
        XCTAssertFalse(postTurnRan)
        guard case .failed = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertEqual(gate.active.count, 0)
        XCTAssertFalse(engine.canRetry, "a storage fault is not fixed by rerunning the AI turn")
        expectTrue(await waitForCondition { self.ai.terminated.first == true }, "the process is ended")
    }

    func testAFailedFinalWriteIsNotACompletedTurn() async throws {
        let store = FlakyStore()
        var outcome: EmbeddedChatEngine.TurnOutcome?
        let engine = makeEngine(store: store)
        engine.onTurnFinished = { outcome = $0 }
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied.")
        await engine.finished()
        store.failFinalize = true
        ai.emit(.text("answer"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        guard case .failed = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertTrue(engine.postTurnResults.isEmpty)
        XCTAssertEqual(ai.calls.count, 1, "no follow-up after a turn that was not saved")
        XCTAssertNotNil(engine.bannerError)
    }

    /// Actions applied for a reply that then cannot be saved are named in
    /// the error, which can be retried; the row is marked failed when the
    /// second write goes through.
    func testAnUnsavedReplyNamesWhatWasAlreadyApplied() async throws {
        let store = FlakyStore()
        let change = ChatAppliedChange(key: "k1", summary: "set status to done")
        var outcome: EmbeddedChatEngine.TurnOutcome?
        var handedBack: [[ChatAppliedChange]] = []
        let engine = makeEngine(spec: spec { input in
            handedBack.append(input.alreadyApplied)
            return ChatPostTurnResult(displayText: input.reply, applied: input.alreadyApplied.isEmpty ? [change] : [])
        }, store: store)
        engine.onTurnFinished = { outcome = $0 }
        engine.send("mark it done")
        await engine.finished()
        store.failFinalizeOnce = true
        ai.emit(.text("Done."))
        ai.finish()
        expectTrue(await waitIdle(engine))
        guard case .failed(_, let message) = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertTrue(message.contains("Already applied: set status to done"))
        XCTAssertTrue(message.contains("Retry won't apply them again"))
        XCTAssertTrue(engine.canRetry)
        XCTAssertEqual(engine.messages.last?.message.status, "error", "the second write marked the row")
        XCTAssertEqual(engine.bannerError, message)

        // Retry hands the applied change back to the surface.
        engine.retry()
        await engine.finished()
        ai.emit(.text("Done."), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(handedBack, [[], [change]])
    }

    /// A Retry whose reply also cannot be saved keeps the first attempt's
    /// changes even when it did not propose them again.
    func testASecondUnsavedReplyStillCarriesTheFirstAttemptsChanges() async throws {
        let store = FlakyStore()
        let first = ChatAppliedChange(key: "k1", summary: "added x")
        let second = ChatAppliedChange(key: "k2", summary: "set due")
        var outcome: EmbeddedChatEngine.TurnOutcome?
        var handedBack: [[ChatAppliedChange]] = []
        let engine = makeEngine(spec: spec { input in
            handedBack.append(input.alreadyApplied)
            return ChatPostTurnResult(displayText: input.reply, applied: input.alreadyApplied.isEmpty ? [first] : [second])
        }, store: store)
        engine.onTurnFinished = { outcome = $0 }
        engine.send("do it")
        await engine.finished()
        store.failFinalizeOnce = true
        ai.emit(.text("Done."))
        ai.finish()
        expectTrue(await waitIdle(engine))

        engine.retry()
        await engine.finished()
        store.failFinalizeOnce = true
        ai.emit(.text("Done."), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
        guard case .failed(_, let message) = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertTrue(message.contains("Already applied: added x; set due"), message)

        engine.retry()
        await engine.finished()
        ai.emit(.text("Done."), call: 2)
        ai.finish(call: 2)
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(handedBack, [[], [first], [first, second]])
    }

    /// Only a Retry carries the list: the owner's next message after a
    /// failed turn is a new turn with nothing already applied.
    func testANewOwnerTurnAfterAnUnsavedReplyCarriesNothingApplied() async throws {
        let store = FlakyStore()
        var handedBack: [[ChatAppliedChange]] = []
        let engine = makeEngine(spec: spec { input in
            handedBack.append(input.alreadyApplied)
            return ChatPostTurnResult(displayText: input.reply, applied: [ChatAppliedChange(key: "k", summary: "s")])
        }, store: store)
        engine.send("first")
        await engine.finished()
        store.failFinalizeOnce = true
        ai.emit(.text("Done."))
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)

        engine.send("something else")
        await engine.finished()
        ai.emit(.text("ok"), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(handedBack.map(\.count), [0, 0])
    }

    /// The error row could not be written either: it stays `partial` on
    /// disk, and the message says Retry exists only in this session.
    func testAnUnsavedReplyThatCannotBeMarkedFailedSaysSo() async throws {
        let store = FlakyStore()
        var outcome: EmbeddedChatEngine.TurnOutcome?
        let engine = makeEngine(spec: spec {
            ChatPostTurnResult(displayText: $0.reply, applied: [ChatAppliedChange(key: "k", summary: "added x")])
        }, store: store)
        engine.onTurnFinished = { outcome = $0 }
        engine.send("add x")
        await engine.finished()
        store.failFinalize = true
        ai.emit(.text("Done."))
        ai.finish()
        expectTrue(await waitIdle(engine))
        guard case .failed(_, let message) = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertTrue(message.contains("Already applied: added x"))
        XCTAssertTrue(message.contains("retry now"), message)
        XCTAssertTrue(engine.canRetry)
        XCTAssertEqual(engine.bannerError, message)
    }

    /// A turn whose options carry a refusal (a code question pinned to a
    /// provider no LLM row has) is refused before anything runs, saying so:
    /// never sent to another provider (spec P1, HARNESS-02).
    func testATurnWithARefusalIsRefusedNotRerouted() async throws {
        var outcome: EmbeddedChatEngine.TurnOutcome?
        let engine = makeEngine(spec: switchingSpec {
            ChatRunOptions(provider: "gemini", refusal: AIProvider.unknownLabel("gemini"))
        })
        engine.onTurnFinished = { outcome = $0 }
        engine.send("hi")
        await engine.finished()
        XCTAssertTrue(ai.calls.isEmpty, "no run on any provider")
        XCTAssertEqual(engine.draft, "hi", "the text goes back to the composer")
        XCTAssertEqual(engine.bannerError, "Couldn't send: unknown provider gemini")
        guard case .notStarted(let message) = outcome else { return XCTFail("\(String(describing: outcome))") }
        XCTAssertEqual(message, "Couldn't send: unknown provider gemini")
        XCTAssertTrue(try rows().isEmpty, "nothing written")
    }

    /// Every provider's turn is a fresh run (#604 G11): each gets the system
    /// prompt and, after the first, the replayed history; no session id is
    /// sent or kept, whoever answered before.
    func testEveryProviderGetsTheSystemPromptAndTheReplay() async throws {
        var provider: String? = "claude"
        let switching = switchingSpec { ChatRunOptions(provider: provider) }
        let engine = makeEngine(spec: switching, store: MemoryEmbeddedChatStore())
        engine.send("one")
        await engine.finished()
        ai.emit(.sessionID("s1"), .text("a"), .turnComplete("a"), .done)
        ai.finish()
        expectTrue(await waitIdle(engine))

        provider = "ollama"
        engine.send("two")
        await engine.finished()
        ai.emit(.text("b"), .turnComplete("b"), .done)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))

        provider = "claude"
        engine.send("three")
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 3)
        XCTAssertEqual(ai.calls.map(\.systemPrompt), ["SYSTEM", "SYSTEM", "SYSTEM"])
        XCTAssertEqual(ai.calls.map(\.sessionID), [nil, nil, nil])
        XCTAssertEqual(ai.calls[0].prompt, "one")
        XCTAssertTrue(ai.calls[2].prompt.contains("Owner: one\nAssistant: a\nOwner: two\nAssistant: b\n"),
                      ai.calls[2].prompt)
        ai.emit(.text("c"), .turnComplete("c"), .done)
        ai.finish(call: 2)
    }

    func testAFailedHistoryLoadBlocksSendingUntilItLoads() async throws {
        let store = FlakyStore()
        store.failLoad = true
        let engine = makeEngine(store: store)
        XCTAssertNotNil(engine.bannerError)
        engine.draft = "hello"
        XCTAssertFalse(engine.sendDraft(), "a send would fork the stored provider session")
        await engine.finished()
        XCTAssertEqual(engine.draft, "hello")
        XCTAssertTrue(ai.calls.isEmpty)
        store.failLoad = false
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testBlankOrBusySendsAreRefused() async {
        let engine = makeEngine()
        XCTAssertFalse(engine.send("   \n "))
        await engine.finished()
        XCTAssertTrue(engine.send("first"))
        await engine.finished()
        XCTAssertFalse(engine.send("second"), "one turn at a time")
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testAnInactiveTurnTimesOut() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("start"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "start" })
        clock.advance(601)
        engine.checkInactivity()
        await engine.finished()
        XCTAssertFalse(engine.isStreaming)
        XCTAssertEqual(engine.messages.last?.message.status, "error")
        XCTAssertEqual(engine.messages.last?.message.text, "start")
        XCTAssertTrue(engine.canRetry)
        XCTAssertEqual(gate.active.count, 0)
    }

    /// A child blocked on the owner's built-in card (15-minute window) is
    /// not idle: the 10-minute watchdog leaves the turn alone while the
    /// card waits, and an answer just before the deadline still gets a
    /// whole fresh interval (#2595 final review, codex P2-5; residual P2-6).
    func testAPendingCardKeepsTheTurnAlive() async throws {
        let engine = makeEngine(spec: spec(toolAccess: .actions(surface: "main")))
        engine.send("run it")
        await engine.finished()
        let turnID = try XCTUnwrap(ai.calls.first?.toolMode?.turnID)
        let conv = conversationID
        let cardID = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true,
                                               argsJSON: #"{"tool":"Bash","input":{"command":"make"}}"#,
                                               conversationID: conv, turnID: turnID, status: "pending")
        }
        ai.emit(.text("start"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "start" })
        clock.advance(601)
        engine.checkInactivity()
        await engine.finished()
        XCTAssertTrue(engine.isStreaming, "the card still waits")

        clock.advance(599)
        try await pool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'approved' WHERE id = ?", arguments: [cardID])
        }
        clock.advance(2)
        engine.checkInactivity()
        await engine.finished()
        XCTAssertTrue(engine.isStreaming, "answered 2 s ago: a fresh interval, not the end")

        clock.advance(601)
        engine.checkInactivity()
        await engine.finished()
        XCTAssertFalse(engine.isStreaming, "a whole interval with no output after the answer")
        XCTAssertEqual(engine.messages.last?.message.status, "error")
    }

    func testAnActionSurfaceMayAnswerWithNoText() async throws {
        var seen: String?
        let engine = makeEngine(spec: spec(toolAccess: .actions(surface: "target")) {
            seen = $0.reply
            return ChatPostTurnResult(displayText: "(proposed 1 action(s))")
        })
        engine.send("do it")
        await engine.finished()
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(seen, "")
        XCTAssertEqual(engine.messages.last?.message.status, "complete")
        XCTAssertEqual(engine.messages.last?.message.text, "(proposed 1 action(s))")
    }

    // MARK: - Queue

    func testTheFourthConcurrentTurnIsQueuedAndStartsWhenASlotFrees() async throws {
        var engines: [EmbeddedChatEngine] = []
        for index in 0..<4 {
            let conv = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
            let engine = makeEngine(spec: spec(conversationID: conv))
            engines.append(engine)
            engine.send("q\(index)")
            await engine.finished()
        }
        XCTAssertEqual(ai.calls.count, 3)
        let fourth = engines[3]
        XCTAssertTrue(fourth.isQueued)
        XCTAssertEqual(fourth.queuedText, "q3")
        XCTAssertTrue(try rows(fourth.spec.key.conversationID).isEmpty, "a queued turn writes nothing yet")

        ai.emit(.text("done"), call: 0)
        ai.finish(call: 0)
        expectTrue(await waitForCondition { self.ai.calls.count == 4 })
        XCTAssertFalse(fourth.isQueued)
        // Streaming from the run's `started`, once its rows are written.
        expectTrue(await waitForCondition { fourth.isStreaming })
        XCTAssertEqual(try rows(fourth.spec.key.conversationID).map(\.role), ["user", "assistant"])
    }

    func testStopOnAQueuedTurnPutsTheTextBackAndClearsTheMirror() async throws {
        let mirror = MemoryDraftMirror()
        for _ in 0..<3 {
            let conv = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
            makeEngine(spec: spec(conversationID: conv)).send("busy")
        }
        let engine = makeEngine(mirror: mirror)
        engine.draft = "my question"
        engine.sendDraft()
        await engine.finished()
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(mirror.restore(for: engine.spec.key), "my question", "survives a restart as a draft")

        engine.stop()
        await engine.finished()
        XCTAssertFalse(engine.isQueued)
        XCTAssertEqual(engine.draft, "my question")
        XCTAssertNil(mirror.restore(for: engine.spec.key))
        XCTAssertEqual(gate.waiting, 0)
    }

    func testAMirroredQueuedTextComesBackAsADraft() {
        let mirror = MemoryDraftMirror()
        mirror.save("left in the queue", for: spec().key)
        let engine = makeEngine(mirror: mirror)
        XCTAssertEqual(engine.draft, "left in the queue")
        XCTAssertNil(mirror.restore(for: engine.spec.key), "an ordinary draft from now on")
    }

    func testCancellingAQueuedTurnKeepsItsFollowUps() async throws {
        var fillers: [EmbeddedChatEngine] = []
        for _ in 0..<3 {
            let conv = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
            let filler = makeEngine(spec: spec(conversationID: conv))
            filler.send("busy")
            await filler.finished()
            fillers.append(filler)
        }
        let engine = makeEngine()
        engine.sendFollowUp(prompt: "Action applied: x.")
        await engine.finished()
        XCTAssertTrue(engine.isQueued, "the follow-up waits for a slot")
        engine.stop()
        await engine.finished()
        XCTAssertFalse(engine.isQueued)
        XCTAssertTrue(engine.hasPendingWork, "the follow-up is kept, never dropped")
        ai.finish(call: 0)
        expectTrue(await waitForCondition { !fillers[0].isStreaming })
        engine.send("next")
        await engine.finished()
        XCTAssertEqual(ai.calls.last.map { ownTurn($0.prompt) }, "Action applied: x.\n\nnext")
    }

    func testQuitNeverStartsAQueuedTurn() async throws {
        let mirror = MemoryDraftMirror()
        gate = EmbeddedStreamGate(limit: 1)
        let pool = try XCTUnwrap(self.pool), ai = try XCTUnwrap(self.ai)
        let center = EmbeddedChatCenter(gate: gate) { spec, gate in
            let store = DatabaseEmbeddedChatStore(dbPool: pool, conversationID: spec.key.conversationID ?? 0)
            return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: gate, draftMirror: mirror)
        }
        let other = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
        let running = center.engine(for: spec(conversationID: other))
        running.send("running")
        await running.finished()
        let queued = center.engine(for: spec())
        queued.draft = "wait for me"
        queued.sendDraft()
        await queued.finished()
        XCTAssertTrue(queued.isQueued)

        center.finishAllAsPartial()
        XCTAssertEqual(ai.calls.count, 1, "no process is started during termination")
        XCTAssertTrue(try rows().isEmpty, "no owner row for the queued text")
        XCTAssertEqual(mirror.restore(for: queued.spec.key), "wait for me", "it returns as a draft after restart")
    }

    // MARK: - Follow-ups and hidden prompts

    func testFollowUpWhileStreamingIsSentAfterTheTurnEnds() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied: x.", notice: "Action applied: x")
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "waits for the running turn")
        ai.emit(.sessionID("s1"), .text("ok"))
        ai.finish()
        expectTrue(await waitForCondition { self.ai.calls.count == 2 })
        XCTAssertEqual(ownTurn(ai.calls[1].prompt), "Action applied: x.")
        XCTAssertEqual(try rows().filter(\.isUser).count, 1, "a follow-up writes no owner row")
        XCTAssertTrue(try rows().contains { $0.role == "system" && $0.text == "Action applied: x" })
    }

    func testAFollowUpBehindAFailedTurnWaitsAndRetryStaysAvailable() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied: x.")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(ai.calls.count, 1, "no follow-up on a session that just failed")
        XCTAssertTrue(engine.canRetry)
        XCTAssertTrue(engine.hasPendingWork)
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ownTurn(ai.calls[1].prompt), "Action applied: x.\n\nq", "Retry carries what waited")
        ai.emit(.text("ok"), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(ai.calls.count, 2, "the follow-up went out once, with the retried turn")
        XCTAssertFalse(engine.hasPendingWork)
    }

    func testFollowUpsQueuedBehindAStoppedTurnRideTheNextOwnerTurn() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "User rejected the action.")
        await engine.finished()
        engine.stop()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "a stop never starts the queued follow-up")
        engine.send("next")
        await engine.finished()
        XCTAssertEqual(ownTurn(ai.calls[1].prompt), "User rejected the action.\n\nnext")
    }

    func testHiddenPromptWritesNoOwnerRow() async throws {
        let engine = makeEngine(store: MemoryEmbeddedChatStore())
        engine.appendLocal(role: "assistant", text: "Do people report to you?")
        await engine.finished()
        engine.sendHidden("The user completed the questionnaire.")
        await engine.finished()
        XCTAssertEqual(engine.messages.map(\.message.role), ["assistant", "assistant"])
        XCTAssertNil(ai.calls.first?.dbPath, "a memory chat reads no workspace data")
    }

    // MARK: - Review round 2

    func testTheWatchdogEndsAnInactiveTurn() async throws {
        let engine = EmbeddedChatEngine(spec: spec(), store: MemoryEmbeddedChatStore(), aiService: ai, gate: gate,
                                        inactivityTimeout: 0.05) { self.clock.now }
        engine.send("q")
        await engine.finished()
        clock.advance(10)
        expectTrue(await waitForCondition { !engine.isStreaming }, "the real watchdog task fires")
        XCTAssertEqual(engine.messages.last?.message.status, "error")
    }

    func testQuietShutdownStillShowsAnErrorThatIsNotContextGone() async throws {
        let store = FlakyStore()
        let engine = makeEngine(store: store)
        engine.send("q")
        await engine.finished()
        store.failFinalize = true
        engine.shutdown(quietly: true)
        await engine.finished()
        XCTAssertNotNil(engine.bannerError, "only \"not found\" is swallowed")
    }

    /// A hidden turn that cannot start says so until the next turn starts;
    /// an owner send that cannot start never does.
    func testHiddenTurnNotStartedIsReportedForAHiddenTurnOnly() async throws {
        let store = FlakyStore()
        let engine = makeEngine(store: store)
        store.failBegin = true
        XCTAssertTrue(engine.startFirstTurnIfEmpty(hidden: "Explain."))
        await engine.finished()
        XCTAssertTrue(engine.hiddenTurnNotStarted)
        XCTAssertNotNil(engine.bannerError)

        engine.send("Why?")
        await engine.finished()
        XCTAssertFalse(engine.hiddenTurnNotStarted, "the owner's own send failed, not the hidden turn")
        XCTAssertEqual(engine.draft, "Why?")

        store.failBegin = false
        XCTAssertTrue(engine.startFirstTurnIfEmpty(hidden: "Explain."))
        XCTAssertFalse(engine.hiddenTurnNotStarted, "cleared when a turn starts")
        await engine.finished()
        XCTAssertFalse(engine.hiddenTurnNotStarted)
    }

    func testFollowUpsComeBackWhenTheirTurnCannotBeSaved() async throws {
        let store = FlakyStore()
        let engine = makeEngine(store: store)
        store.failBegin = true
        engine.sendFollowUp(prompt: "Action applied: x.")
        await engine.finished()
        XCTAssertTrue(engine.hasPendingWork)
        store.failBegin = false
        engine.send("next")
        await engine.finished()
        XCTAssertEqual(ai.calls.last.map { ownTurn($0.prompt) }, "Action applied: x.\n\nnext")
    }

    func testFollowUpsOfAFailedTurnRideItsRetry() async throws {
        let engine = makeEngine()
        engine.sendFollowUp(prompt: "Action applied: x.")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        engine.sendFollowUp(prompt: "Action applied: y.")
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "nothing runs on the session that just failed")
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.last.map { ownTurn($0.prompt) }, "Action applied: x.\nAction applied: y.")
    }

    func testANoticeThatCannotBeSavedKeepsItsBanner() async throws {
        let store = FlakyStore()
        let engine = makeEngine(spec: spec { _ in ChatPostTurnResult(displayText: "a", notices: ["Applied: x"]) },
                                store: store)
        engine.send("q")
        await engine.finished()
        store.failAppend = true
        ai.emit(.text("a"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertNotNil(engine.bannerError, "not wiped by the completed turn it belongs to")
    }

    func testABannerRaisedDuringATurnSurvivesItsCompletion() async throws {
        let store = FlakyStore()
        let engine = makeEngine(store: store)
        engine.send("q")
        await engine.finished()
        store.failAppend = true
        engine.sendFollowUp(prompt: "Action applied.", notice: "Applied: x")
        await engine.finished()
        XCTAssertNotNil(engine.bannerError)
        store.failAppend = false
        ai.emit(.text("ok"))
        ai.finish()
        expectTrue(await waitForCondition { self.ai.calls.count == 2 })
        XCTAssertNotNil(engine.bannerError, "the unsaved notice belongs to this turn")
    }

    func testAStoppedTurnDoesNotSendItsFollowUpsAgain() async throws {
        let engine = makeEngine()
        engine.sendFollowUp(prompt: "Action applied: x.")
        await engine.finished()
        engine.stop()
        await engine.finished()
        engine.send("next")
        await engine.finished()
        XCTAssertEqual(ai.calls.last.map { ownTurn($0.prompt) }, "next", "the provider already has it")
    }

    func testAStopAfterAFailureLetsFollowUpsRunAgain() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        engine.send("again")
        await engine.finished()
        engine.stop()
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied: y.")
        await engine.finished()
        XCTAssertEqual(ai.calls.last.map { ownTurn($0.prompt) }, "Action applied: y.")
    }

    // MARK: - Lifecycle

    func testQuietShutdownMidStreamShowsNothing() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        let conv = conversationID
        try await pool.write { db in try ChatConversationQueries.delete(db, id: conv) }
        engine.shutdown(quietly: true)
        await engine.finished()
        XCTAssertFalse(engine.isBusy)
        XCTAssertNil(engine.bannerError)
        XCTAssertEqual(gate.active.count, 0)
    }

    func testFinishAsPartialKeepsTheStreamedText() async throws {
        let engine = makeEngine()
        engine.send("q")
        await engine.finished()
        ai.emit(.text("so far"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "so far" })
        engine.finishAsPartial()
        await engine.finished()
        XCTAssertEqual(try rows().last?.status, "partial")
        XCTAssertEqual(try rows().last?.text, "so far")
    }

    func testMemoryStoreRunsTheSameTurn() async throws {
        let engine = makeEngine(store: MemoryEmbeddedChatStore())
        engine.send("hello")
        await engine.finished()
        ai.emit(.text("hi there"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertEqual(engine.messages.map(\.message.text), ["hello", "hi there"])
        XCTAssertEqual(engine.messages.last?.message.status, "complete")
        XCTAssertTrue(try rows().isEmpty, "nothing reaches the database")
    }
}

@MainActor
final class MemoryDraftMirror: EmbeddedDraftMirror {
    private var drafts: [EmbeddedChatKey: String] = [:]
    func save(_ text: String, for key: EmbeddedChatKey) { drafts[key] = text }
    func clear(for key: EmbeddedChatKey) { drafts[key] = nil }
    func restore(for key: EmbeddedChatKey) -> String? { drafts[key] }
}

/// `XCTAssertTrue` for an awaited verdict — XCTest's autoclosures cannot await.
@MainActor
private func expectTrue(_ verdict: Bool, _ message: String = "", file: StaticString = #filePath, line: UInt = #line) {
    XCTAssertTrue(verdict, message, file: file, line: line)
}

/// A memory store whose reads and writes fail on demand.
@MainActor
private final class FlakyStore: EmbeddedChatStore {
    struct Failure: LocalizedError {
        var errorDescription: String? { "disk I/O error" }
    }

    private let base = MemoryEmbeddedChatStore()
    var failLoad = false
    var failBegin = false
    var failProgress = false
    var failFinalize = false
    /// Fails the next finalize only (a transient lock).
    var failFinalizeOnce = false
    var failAppend = false
    var failSteps = false
    var failActions = false

    var dbPath: String? { nil }

    func actions(turnID: String) throws -> [AgentAction] {
        if failActions { throw Failure() }
        return []
    }

    func stepStarted(messageID: Int64, seq: Int, start: ChatToolStart, at date: Date) async throws {
        if failSteps { throw Failure() }
    }

    func loadMessages() throws -> [ChatMessageRecord] {
        if failLoad { throw Failure() }
        return try base.loadMessages()
    }

    func beginTurn(ownerText: String?, turnID: String, provider: String?) async throws -> (ownerID: Int64?, assistantID: Int64) {
        if failBegin { throw Failure() }
        return try await base.beginTurn(ownerText: ownerText, turnID: turnID, provider: provider)
    }

    func saveProgress(messageID: Int64, text: String) async throws {
        if failProgress { throw Failure() }
        try await base.saveProgress(messageID: messageID, text: text)
    }

    func finalize(messageID: Int64, text: String, status: String, errorCode: String?, errorMessage: String?) async throws {
        if failFinalize { throw Failure() }
        if failFinalizeOnce {
            failFinalizeOnce = false
            throw Failure()
        }
        try await base.finalize(messageID: messageID, text: text, status: status, errorCode: errorCode, errorMessage: errorMessage)
    }

    func append(role: String, text: String) async throws -> Int64 {
        if failAppend { throw Failure() }
        return try await base.append(role: role, text: text)
    }
}

@MainActor
final class EmbeddedChatEngineWillSendTests: XCTestCase {
    func testARefusedSendKeepsTheDraftAndStartsNothing() async {
        let ai = ScriptedAIService()
        var allow = false
        var seen: [String] = []
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "target", contextID: "1", conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            willSend: { seen.append($0); return allow }, emptyHint: "")
        let engine = EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ai,
                                        gate: EmbeddedStreamGate())
        engine.draft = "  do it  "
        XCTAssertFalse(engine.sendDraft())
        await engine.finished()
        XCTAssertEqual(engine.draft, "  do it  ")
        XCTAssertTrue(ai.calls.isEmpty)
        XCTAssertTrue(engine.messages.isEmpty)
        allow = true
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertEqual(seen, ["do it", "do it"], "the trimmed owner text")
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testAnActionSurfaceReplyWithNothingToShowIsAnError() async {
        let ai = ScriptedAIService()
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "target", contextID: "1", conversationID: nil),
            persistence: .memory, toolAccess: .actions(surface: "target"), ownerInstructions: false, systemPrompt: { "S" }, emptyHint: "")
        let engine = EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ai,
                                        gate: EmbeddedStreamGate())
        engine.send("q")
        await engine.finished()
        ai.finish()
        let done = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertEqual(engine.messages.last?.message.status, "error")
    }
}

@MainActor
final class EmbeddedChatEngineSurfaceHookTests: XCTestCase {
    private func spec(mayContinue: @escaping @MainActor () -> Bool) -> ChatSurfaceSpec {
        ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "target", contextID: "1", conversationID: nil),
                        persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
                        mayContinue: mayContinue, emptyHint: "")
    }

    func testFollowUpsStopOnceTheSurfaceSaysItsContextIsGone() async {
        let ai = ScriptedAIService()
        var alive = true
        let engine = EmbeddedChatEngine(spec: spec { alive }, store: MemoryEmbeddedChatStore(), aiService: ai,
                                        gate: EmbeddedStreamGate())
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied.")
        await engine.finished()
        alive = false
        ai.emit(.text("ok"))
        ai.finish()
        let done = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertEqual(ai.calls.count, 1, "no turn about a context that is gone")
        XCTAssertFalse(engine.hasPendingWork)
    }
}

extension EmbeddedChatEngineTests {
    func testTypedStartedQuotaPersistsActualAndNeverRetriesEvenAfterReload() async throws {
        for provider in ["claude", "codex"] {
            for text in ["", "Partial before quota"] {
                let engine = makeEngine()
                XCTAssertTrue(engine.send("A new owner message"))
                await engine.finished()
                ai.emit(.routing(provider: provider, model: "actual-model", metadata: nil))
                ai.emit(.text(text))
                ai.emit(.failure(ChatSessionError(turnID: nil, code: .rateLimit, message: "Quota reached", retryable: false,
                                                  reason: "quota_exhausted")))
                ai.finish()
                expectTrue(await waitIdle(engine))
                let reply = try XCTUnwrap(try rows().last)
                XCTAssertEqual(reply.provider, provider)
                XCTAssertEqual(reply.model, "actual-model")
                XCTAssertEqual(reply.errorCode, "quota_exhausted")
                XCTAssertEqual(reply.text, text)
                XCTAssertEqual(reply.status, text.isEmpty ? "error" : "partial")
                XCTAssertFalse(engine.canRetry)
                let convID = conversationID
                let actionID = try await pool.write { db in
                    try db.execute(sql: """
                        INSERT INTO agent_actions (tool, args_json, conversation_id, turn_id, status)
                        VALUES ('fake_write', '{}', ?, ?, 'applied')
                        """, arguments: [convID, reply.turnID])
                    return db.lastInsertedRowID
                }
                let callCount = ai.calls.count
                engine.reviewActions(messageID: reply.id)
                XCTAssertEqual(engine.reviewedActions.map(\.id), [actionID])
                engine.retry()
                XCTAssertEqual(ai.calls.count, callCount)
                let reloaded = makeEngine()
                XCTAssertEqual(reloaded.messages.last?.message.errorCode, "quota_exhausted")
                XCTAssertFalse(reloaded.canRetry)
                reloaded.reviewActions(messageID: reply.id)
                XCTAssertEqual(reloaded.reviewedActions.map(\.id), [actionID])
                XCTAssertEqual(ai.calls.count, callCount)
                XCTAssertFalse(ChatErrorPresentation.isRetryable(reply.errorCode))
            }
        }
    }
}

extension EmbeddedChatEngineTests {
    func testTypedQuotaBeforeStreamEOFStillWinsLaterStopAndReload() async throws {
        for text in ["", "Partial before quota"] {
            let engine = makeEngine()
            XCTAssertTrue(engine.send("A new owner message"))
            await engine.finished()
            let failure = ChatSessionError(turnID: nil, code: .rateLimit, message: "Quota reached",
                                           retryable: false, reason: "quota_exhausted")
            // The run writes the typed error (Go ends an embedded turn at its
            // error event) BEFORE the event reaches the engine, and the
            // scripted process deliberately keeps stdout/EOF open. The save
            // error behind it is a marker: events are consumed in order, so
            // its banner means the engine has seen the failure. Stopping on
            // the row alone could win the race against the event (under load
            // it did) and end the turn as a plain stop.
            ai.emit(.text(text), .failure(failure), .saveError("marker"))
            await untilObserved { engine.bannerError != nil }
            XCTAssertEqual(try rows().last?.errorCode, "quota_exhausted")
            XCTAssertTrue(engine.isStreaming)
            let beforeStop = try XCTUnwrap(try rows().last)
            let convID = conversationID
            let actionID = try await pool.write { db in
                try db.execute(sql: """
                    INSERT INTO agent_actions (tool, args_json, conversation_id, turn_id, status)
                    VALUES ('fake_write', '{}', ?, ?, 'applied')
                    """, arguments: [convID, beforeStop.turnID])
                return db.lastInsertedRowID
            }
            let calls = ai.calls.count
            engine.stop()
            ai.finish() // release EOF only AFTER the later owner Stop
            expectTrue(await waitIdle(engine))
            let saved = try XCTUnwrap(try rows().last)
            XCTAssertEqual(saved.text, text)
            XCTAssertEqual(saved.status, text.isEmpty ? "error" : "partial")
            XCTAssertEqual(saved.errorCode, "quota_exhausted")
            XCTAssertEqual(saved.errorMessage, "Quota reached")
            XCTAssertFalse(engine.canRetry)
            engine.retry()
            XCTAssertEqual(ai.calls.count, calls)
            let reloaded = makeEngine()
            XCTAssertEqual(reloaded.messages.last?.message.errorCode, "quota_exhausted")
            reloaded.reviewActions(messageID: saved.id)
            XCTAssertEqual(reloaded.reviewedActions.map(\.id), [actionID])
            reloaded.retry()
            XCTAssertEqual(ai.calls.count, calls)
        }
    }
}

extension EmbeddedChatEngineTests {
    /// A reopened chat whose stored latest reply ended partial (a quit) or in
    /// a retryable error offers Retry, rerunning the owner row before it or
    /// the hidden prompt when it had none (spec 2026-11-24 "The first message").
    func testStoredPartialReplyOffersRetryOfTheHiddenPrompt() async throws {
        let conversationID = self.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                   text: "Half", status: "partial")
        }
        let engine = makeEngine()
        XCTAssertFalse(engine.canRetry)
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        await engine.started()
        XCTAssertTrue(ownTurn(try XCTUnwrap(ai.calls.last?.prompt)).hasSuffix("EXPLAIN"))
        XCTAssertNil(ai.calls.last?.persist?.ownerText, "no owner row is written again")
    }

    func testStoredErrorReplyRetriesTheOwnerRowBeforeIt() async throws {
        let conversationID = self.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "user", text: "Why?")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                   text: "", status: "error")
        }
        let engine = makeEngine()
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        await engine.started()
        XCTAssertTrue(ownTurn(try XCTUnwrap(ai.calls.last?.prompt)).hasSuffix("Why?"))
    }

    func testCompletedReplyOffersNoRetry() async throws {
        let conversationID = self.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant", text: "Done")
        }
        let engine = makeEngine()
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertFalse(engine.canRetry)
    }

    /// provider-fallback's no-replay contract: a reply cut by an exhausted
    /// quota never replays, `partial` (with text) or `error` alike.
    func testStoredQuotaReplyOffersNoRetry() async throws {
        let conversationID = self.conversationID
        try await pool.write { db in
            let id = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                        text: "Half", status: "partial")
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'quota_exhausted', error_message = 'quota' WHERE id = ?",
                           arguments: [id])
        }
        let engine = makeEngine()
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertFalse(engine.canRetry)
        engine.retry()
        await engine.finished()
        XCTAssertTrue(ai.calls.isEmpty)
    }

    /// Retry re-sends the nearest owner row before the failed reply, past a
    /// notice row between them.
    func testStoredFailedFollowUpRetriesTheNearestOwnerRow() async throws {
        let conversationID = self.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant", text: "Explained")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "user", text: "And option B?")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "system", text: "A notice")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                   text: "", status: "error")
        }
        let engine = makeEngine()
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        await engine.started()
        let own = ownTurn(try XCTUnwrap(ai.calls.last?.prompt))
        XCTAssertTrue(own.hasSuffix("And option B?"), own)
        XCTAssertFalse(own.contains("EXPLAIN"))
    }

    func testFirstTurnStartsOnlyOnAnEmptyHistory() async throws {
        let engine = makeEngine()
        XCTAssertTrue(engine.startFirstTurnIfEmpty(hidden: "EXPLAIN"))
        XCTAssertFalse(engine.startFirstTurnIfEmpty(hidden: "EXPLAIN"), "busy")
        await engine.started()
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertNil(ai.calls[0].persist?.ownerText)
    }

    /// A history whose read failed is not an empty one: the re-read before
    /// the first turn finds the replies, and nothing starts.
    func testAFailedHistoryReadNeverStartsAFirstTurnOverReplies() async throws {
        let store = FlakyStore()
        try await store.append(role: "assistant", text: "Explained before")
        store.failLoad = true
        let engine = makeEngine(store: store)
        XCTAssertTrue(engine.messages.isEmpty)
        XCTAssertFalse(engine.startFirstTurnIfEmpty(hidden: "EXPLAIN"), "still unreadable")
        store.failLoad = false
        XCTAssertFalse(engine.startFirstTurnIfEmpty(hidden: "EXPLAIN"), "read now: it holds a reply")
        await engine.finished()
        XCTAssertTrue(ai.calls.isEmpty)
        XCTAssertEqual(engine.messages.count, 1)
    }
}

// MARK: - Tune turns composed in Go (spec 2026-11-28, "Phone Tune over the hub")

extension EmbeddedChatEngineTests {
    private func composedSpec() -> ChatSurfaceSpec {
        let base = spec()
        let system = { @MainActor () -> String in "" }
        return ChatSurfaceSpec(key: base.key, persistence: base.persistence, toolAccess: .draftOnly,
                               ownerInstructions: true, systemPrompt: system, historyInPrompt: false,
                               compose: "inbox_tuning", emptyHint: "")
    }

    /// A Watchman goal chat's turn (spec 2026-12-13 §4): Go composes it, and
    /// the surface's flags ride after `--compose` (`--turn-origin mac`).
    func testComposeArgsFollowTheCompose() async throws {
        let base = spec()
        let goal = ChatSurfaceSpec(key: base.key, persistence: base.persistence,
                                   toolAccess: .actions(surface: "watchman"), ownerInstructions: true,
                                   systemPrompt: { "" }, historyInPrompt: false, compose: "watchman_goal",
                                   composeArgs: ["--turn-origin", "mac"], emptyHint: "")
        let engine = makeEngine(spec: goal)
        engine.send("stop the docs session")
        await engine.finished()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.composeArgs, ["--turn-origin", "mac"])
        let argv = WatchtowerAIService.persistArgs(persist)
        let compose = try XCTUnwrap(argv.firstIndex(of: "--compose"))
        XCTAssertEqual(Array(argv[compose...]), ["--compose", "watchman_goal", "--turn-origin", "mac"])
        XCTAssertFalse(argv.contains("stop the docs session"), "the owner's text travels on stdin")
        ai.finish()
        expectTrue(await waitIdle(engine))

        // A surface with no compose keeps its argv: no compose flag, no compose args.
        let plain = makeEngine(spec: base)
        plain.send("hello")
        await plain.finished()
        let plainPersist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(plainPersist.composeArgs, [])
        let plainArgv = WatchtowerAIService.persistArgs(plainPersist)
        XCTAssertFalse(plainArgv.contains("--compose"))
        XCTAssertFalse(plainArgv.contains("--turn-origin"))
        ai.finish()
        expectTrue(await waitIdle(plain))
    }

    /// Every other surface keeps its Swift replay and sends no compose flag;
    /// a surface whose history the CLI builds (`historyInPrompt: false`)
    /// sends the text alone.
    func testOtherSurfacesStillSendTheirReplay() async throws {
        let engine = makeEngine()
        engine.send("first")
        await engine.finished()
        ai.emit(.text("one"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        engine.send("second")
        await engine.finished()
        let replayed = try XCTUnwrap(ai.calls.last)
        XCTAssertTrue(replayed.prompt.hasPrefix(EmbeddedChatReplay.header), replayed.prompt)
        XCTAssertNil(replayed.persist?.compose, "no --compose for another surface")
        ai.emit(.text("two"))
        ai.finish()
        expectTrue(await waitIdle(engine))

        let composed = makeEngine(spec: composedSpec())
        composed.send("third")
        await composed.finished()
        let call = try XCTUnwrap(ai.calls.last)
        XCTAssertEqual(call.prompt, "third", "Go builds the replay: none from Swift")
        XCTAssertEqual(call.persist?.compose, "inbox_tuning")
        XCTAssertEqual(call.systemPrompt ?? "", "", "Go builds the system prompt")
    }

    /// A turn another process ran after this engine's failed one: Retry no
    /// longer resends the old text over the newer turn.
    func testRefreshAfterAForeignTurnDropsTheOldRetry() async throws {
        let engine = makeEngine(spec: composedSpec())
        engine.send("old question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)

        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "from the phone",
                                                   turnID: "hub-1")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "phone answer",
                                                   turnID: "hub-1")
        }
        engine.refresh()
        XCTAssertEqual(engine.messages.last?.message.text, "phone answer")
        XCTAssertFalse(engine.canRetry, "the newest reply is not this engine's failed one")
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "nothing resent")
    }

    /// While another process holds the turn, no Retry is offered: neither
    /// the engine's own nor a stored reply's (its `partial` row still streams).
    func testNoStoredRetryWhileTheTurnIsHeldElsewhere() async throws {
        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "Why?", turnID: "hub-1")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "Half",
                                                   status: "partial", turnID: "hub-1")
        }
        let engine = makeEngine()
        engine.setTurnHeldElsewhere(true)
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertFalse(engine.canRetry)
        engine.setTurnHeldElsewhere(false)
        engine.offerRetryOfStoredReply(hiddenPrompt: "EXPLAIN")
        XCTAssertTrue(engine.canRetry)
        engine.setTurnHeldElsewhere(true)
        engine.retry()
        await engine.finished()
        XCTAssertTrue(ai.calls.isEmpty, "no Retry while another process holds the turn")
    }

    /// A Retry that waited for a stream slot while another process's turn
    /// landed: it would resend the old text over the newer turn, so it is
    /// dropped when it would start.
    func testQueuedRetryIsDroppedWhenANewerReplyLanded() async throws {
        gate = EmbeddedStreamGate(limit: 1)
        let engine = makeEngine(spec: composedSpec())
        engine.send("old question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)

        let otherConv = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
        let other = makeEngine(spec: spec(conversationID: otherConv))
        other.send("holds the only slot")
        await other.finished()
        XCTAssertEqual(ai.calls.count, 2)
        engine.retry()
        XCTAssertTrue(engine.isQueued)

        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "from the phone",
                                                   turnID: "hub-1")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "phone answer",
                                                   turnID: "hub-1")
        }
        ai.finish(call: 1)
        expectTrue(await waitIdle(other))
        expectTrue(await waitForCondition { !engine.isQueued && !engine.isStarting })
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 2, "the stale Retry never ran")
        XCTAssertFalse(engine.canRetry)
        XCTAssertEqual(engine.messages.last?.message.text, "phone answer")
    }

    /// Only a composing surface (another process may run its turns) drops
    /// its Retry on rows it did not write: the target chat's own rows
    /// written by others (a brief run's) leave its Retry alone.
    func testTargetChatKeepsItsRetryAfterOtherRows() async throws {
        let engine = makeEngine()
        engine.send("the question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)
        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "brief run done",
                                                   turnID: "brief-1")
        }
        engine.refresh()
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        await engine.started()
        XCTAssertEqual(ai.calls.count, 2, "the target chat's Retry runs")
        XCTAssertNil(ai.calls.last?.persist?.expectReply, "no --expect-reply outside a composing surface")
        ai.emit(.text("answer"), call: 1)
        ai.finish(call: 1)
        expectTrue(await waitIdle(engine))
    }

    /// A composed Retry names the reply it reruns; the CLI checks it under
    /// the turn lock and refuses a stale one (`stale_retry`, nothing
    /// written): the Retry goes, with no error shown and no text moved.
    func testStaleRetryRefusalDropsTheRetry() async throws {
        let engine = makeEngine(spec: composedSpec())
        engine.send("old question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        let failed = try XCTUnwrap(engine.messages.last?.id)
        XCTAssertTrue(engine.canRetry)
        var outcomes: [EmbeddedChatEngine.TurnOutcome] = []
        engine.onTurnFinished = { outcomes.append($0) }

        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        ai.holdPersistStart()
        engine.retry()
        // The phone's turn lands after the Mac's own check and before its
        // child takes the lock: only the child sees it.
        await ai.untilCalls(2)
        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "from the phone",
                                                   turnID: "hub-1")
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "phone answer",
                                                   turnID: "hub-1")
        }
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(engine.messages.last?.message.text, "phone answer", "the chat is read again")
        XCTAssertEqual(ai.calls.last?.persist?.expectReply, failed)
        XCTAssertFalse(engine.canRetry, "the stale Retry is dropped")
        XCTAssertNil(engine.bannerError)
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(outcomes.count, 1)
        if case .notStarted? = outcomes.first {} else { XCTFail("not started, got \(outcomes)") }
    }
}

extension EmbeddedChatEngineTests {
    /// A clock that went back: the reply last in the chat's order is not the
    /// last written. The CLI refuses a Retry of it (`--expect-reply` needs
    /// both), so none is offered.
    func testNoRetryOfferedWhenTheNewestByTimeIsNotTheLastWritten() async throws {
        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "Why?",
                                                   turnID: "hub-1", createdAt: 9)
            let failed = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "",
                                                            status: "error", turnID: "hub-1", createdAt: 10)
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'rate_limit' WHERE id = ?", arguments: [failed])
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "later write",
                                                   turnID: "hub-2", createdAt: 5)
        }
        let engine = makeEngine(spec: composedSpec())
        engine.refresh()
        XCTAssertEqual(engine.messages.last?.message.status, "error", "last in the chat's order")
        XCTAssertFalse(engine.canRetry, "not the last written: no Retry the CLI would refuse")
        engine.offerRetryOfStoredReply(hiddenPrompt: "")
        XCTAssertFalse(engine.canRetry)
    }
}

extension EmbeddedChatEngineTests {
    /// A Retry already shown, then a reply written later with an earlier
    /// created_at (a clock that went back): the failed reply is still last
    /// in the chat's order but no longer the last written, so the CLI would
    /// refuse its Retry; it goes.
    func testShownRetryDroppedByABackdatedLaterWrite() async throws {
        let engine = makeEngine(spec: composedSpec())
        engine.send("old question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        expectTrue(await waitIdle(engine))
        XCTAssertTrue(engine.canRetry)
        let failed = try XCTUnwrap(engine.messages.last?.id)

        let conv = conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "backdated",
                                                   turnID: "hub-1", createdAt: 1)
        }
        engine.refresh()
        XCTAssertEqual(engine.messages.last?.id, failed, "still last in the chat's order")
        XCTAssertFalse(engine.canRetry, "no longer the last written")
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
    }
}

extension EmbeddedChatEngineTests {
    private func footerSpec(proposed: String, runOptionsCalls: Box<Int>? = nil) -> ChatSurfaceSpec {
        let base = spec()
        let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        return ChatSurfaceSpec(key: base.key, persistence: base.persistence, toolAccess: .actions(surface: "main"),
                               ownerInstructions: false, systemPrompt: { "SYSTEM" }, catalog: catalog, emptyHint: "",
                               runOptions: { runOptionsCalls?.value += 1; return ChatRunOptions() },
                               proposedProvider: { proposed })
    }

    final class Box<T> { var value: T; init(_ value: T) { self.value = value } }

    /// Rendering the footer never runs the surface's turn-start hook (`runOptions`).
    func testFooterLineReadsNoTurnStartHook() {
        let calls = Box(0)
        let engine = makeEngine(spec: footerSpec(proposed: "codex", runOptionsCalls: calls))
        XCTAssertEqual(engine.builtinsNeedClaudeLine, ChatRoutingPresentation.builtinsUnavailable)
        _ = engine.builtinsNeedClaudeLine
        XCTAssertEqual(calls.value, 0)
    }

    /// A turn that the engine's routing event says ran on codex shows the line, though claude was proposed; the
    /// proposal is back after the turn.
    func testFooterLineFollowsTheRoutedProviderOfTheRunningTurn() async {
        let engine = makeEngine(spec: footerSpec(proposed: "claude"))
        XCTAssertNil(engine.builtinsNeedClaudeLine)
        XCTAssertTrue(engine.send("hello"))
        await engine.finished()
        ai.emit(.routing(provider: "codex", model: "m", metadata: nil))
        let routed = await waitForCondition { engine.routedProvider == "codex" }
        XCTAssertTrue(routed)
        XCTAssertEqual(engine.builtinsNeedClaudeLine, ChatRoutingPresentation.builtinsUnavailable)
        ai.emit(.text("ok"))
        ai.finish()
        expectTrue(await waitIdle(engine))
        XCTAssertNil(engine.routedProvider)
        XCTAssertNil(engine.builtinsNeedClaudeLine)
    }
}
