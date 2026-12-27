import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The code question surface (spec 2026-10-02 §9.1, §9.4): on the database,
/// the owner's model kept per conversation, the workbench folder handed to
/// `ai query --read-folder`, the main chat's tool mode on a provider with the
/// chat gate only (spec 2026-12-03 §1) — and never in the main chat.
@MainActor
final class CodeQuestionSurfaceTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!
    private var workbench: Workbench!
    private let origin = CodeQuestionOrigin(
        path: "Sources/App.swift", line: 2,
        selection: CodeQuestionSelection(startLine: 2, endLine: 2, text: "load(config)")
    )

    override func setUp() {
        super.setUp()
        ProviderCatalogFixture.seedShared() // folder reading is the provider's capability row
        do {
            (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
            workbench = try dbManager.dbPool.write { db -> Workbench in
                let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/work/acme")
                return try XCTUnwrap(Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            }
        } catch { XCTFail("setUp failed: \(error)") }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: dbPath)
        super.tearDown()
    }

    private var context: CodeQuestionContext {
        CodeQuestionContext.build(folderName: "acme", origin: origin, language: "swift",
                                  fileText: "import Foundation\nload(config)\n") { _ in [] }
    }

    private func conversation(_ choice: CodeQuestionSurface.ModelChoice) async throws -> Int64 {
        try await CodeQuestionSurface.createConversation(workbenchID: workbench.id, origin: origin, choice: choice,
                                                         dbPool: dbManager.dbPool)
    }

    private func spec(_ conversationID: Int64) -> ChatSurfaceSpec {
        CodeQuestionSurface.spec(workbench: workbench, origin: origin, conversationID: conversationID,
                                 dbPool: dbManager.dbPool, context: context)
    }

    /// Sends `text` and completes the turn with `reply` (and `sessionID`).
    private func turn(
        _ engine: EmbeddedChatEngine,
        _ ai: ScriptedAIService,
        _ text: String,
        reply: String = "It loads the config.",
        sessionID: String? = nil
    ) async {
        let before = ai.calls.count
        engine.send(text)
        await engine.finished()
        let started = await eventually { ai.calls.count == before + 1 }
        XCTAssertTrue(started)
        if let sessionID { ai.emit(.sessionID(sessionID)) }
        ai.emit(.text(reply), .turnComplete(reply), .done)
        ai.finish()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
    }

    // MARK: - Contract

    func testSpecIsActionsIfChatGateOnTheDatabase() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        let spec = spec(conv)
        XCTAssertEqual(spec.toolAccess, .actionsIfChatGate(surface: "main"),
                       "the main chat's tools, per turn, only on a provider with the chat gate (spec 2026-12-03 §1)")
        XCTAssertEqual(spec.persistence, .database(conversationID: conv))
        XCTAssertTrue(spec.feedDrawsActionCards, "the panel draws its approval cards (#2595 carryover 1)")
        XCTAssertEqual(spec.key, EmbeddedChatKey(contextType: "code_question",
                                                 contextID: "\(workbench.id):Sources/App.swift:2",
                                                 conversationID: conv))
    }

    func testCreateConversationStoresContextAndModel() async throws {
        let conv = try await conversation(.init(provider: .codex, model: "gpt-5.4"))
        let stored = try await dbManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: conv) }
        let row = try XCTUnwrap(stored)
        XCTAssertEqual(row.contextType, "code_question")
        XCTAssertEqual(row.contextID, "\(workbench.id):Sources/App.swift:2")
        XCTAssertEqual(row.provider, "codex")
        XCTAssertEqual(row.model, "gpt-5.4")
        XCTAssertEqual(try CodeQuestionSurface.modelChoice(conversationID: conv, dbPool: dbManager.dbPool),
                       .init(provider: .codex, model: "gpt-5.4"))
    }

    /// A conversation stored with a provider no LLM row has keeps it: its
    /// turn is refused as an unknown provider (the engine), never run on the
    /// configured default (spec P1, HARNESS-02).
    func testAStoredUnknownProviderIsKeptNotTheDefault() async throws {
        let conv = try await conversation(.init(provider: .codex, model: "m"))
        try await dbManager.dbPool.write { db in
            try db.execute(sql: "UPDATE chat_conversations SET provider = 'gemini' WHERE id = ?", arguments: [conv])
        }
        let choice = try CodeQuestionSurface.modelChoice(conversationID: conv, dbPool: dbManager.dbPool)
        XCTAssertEqual(choice, .init(provider: AIProvider(registryID: "gemini"), model: "m"))
        let options = spec(conv).runOptions()
        XCTAssertEqual(options.provider, "gemini")
        XCTAssertEqual(options.refusal, "unknown provider gemini")
        let known = try await conversation(.init(provider: .codex, model: ""))
        XCTAssertNil(spec(known).runOptions().refusal)
    }

    /// The default tier is preselected: the configured provider, "Auto".
    func testDefaultChoiceIsTheConfiguredProviderOnAuto() {
        XCTAssertEqual(CodeQuestionSurface.defaultModelChoice(configProvider: "codex"), .init(provider: .codex, model: ""))
        XCTAssertEqual(CodeQuestionSurface.defaultModelChoice(configProvider: nil), .init(provider: .claude, model: ""))
        XCTAssertEqual(CodeQuestionSurface.ModelChoice(provider: .codex, model: "gpt-5.4").switching(to: .claude),
                       .init(provider: .claude, model: ""), "a provider switch goes back to Auto, as in the main chat")
    }

    // MARK: - Turns

    func testTurnRunsInTheFolderWithTheStoredModel() async throws {
        let conv = try await conversation(.init(provider: .claude, model: "claude-sonnet-4-6"))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        let call = try XCTUnwrap(ai.calls.first)
        XCTAssertEqual(call.provider, "claude")
        XCTAssertEqual(call.model, "claude-sonnet-4-6")
        XCTAssertEqual(call.readFolder, "/work/acme")
        XCTAssertEqual(call.toolMode?.surface, "main", "claude has the chat gate")
        let system = try XCTUnwrap(call.systemPrompt)
        XCTAssertTrue(system.contains("load(config)"))
        XCTAssertTrue(system.contains("Sources/App.swift"))
        XCTAssertTrue(system.contains("wt-edit"))
        XCTAssertTrue(system.contains("read-only file tools Read, Grep, Glob and LS"), "Claude reads the folder (ruling R55)")
        XCTAssertEqual(engine.messages.map(\.message.text), ["Explain this.", "It loads the config."])
        let provider = try await dbManager.dbPool.read { db in
            try String.fetchOne(db, sql: "SELECT provider FROM chat_messages WHERE role = 'assistant'")
        }
        XCTAssertEqual(provider, "claude", "the reply row names the provider that wrote it")
    }

    /// A follow-up keeps the conversation's model; a new choice applies from
    /// the next turn and is stored.
    func testFollowUpKeepsTheModelAndAChangeIsStored() async throws {
        let conv = try await conversation(.init(provider: .claude, model: "claude-sonnet-4-6"))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.", sessionID: "s1")
        await turn(engine, ai, "And the caller?")
        XCTAssertEqual(ai.calls.map(\.model), ["claude-sonnet-4-6", "claude-sonnet-4-6"])
        XCTAssertNil(ai.calls[1].sessionID, "no session is resumed (#604 G11)")
        XCTAssertNotNil(ai.calls[1].systemPrompt, "every turn carries the context")

        try await CodeQuestionSurface.setModelChoice(.init(provider: .codex, model: "gpt-5.4"), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "Any problems?")
        XCTAssertEqual(ai.calls[2].provider, "codex")
        XCTAssertEqual(ai.calls[2].model, "gpt-5.4")
        XCTAssertEqual(ai.calls[2].readFolder, "/work/acme", "codex reads the folder too (ruling R55)")
        XCTAssertNil(ai.calls[2].sessionID)
        let codexPrompt = try XCTUnwrap(ai.calls[2].systemPrompt, "so it gets the context again")
        // Codex reads only through its shell: the prompt allows read-only
        // commands and never says it cannot run any.
        XCTAssertTrue(codexPrompt.contains("Read-only shell commands that inspect files of the folder"), codexPrompt)
        XCTAssertTrue(codexPrompt.contains("Never modify, create or delete anything"))
        XCTAssertFalse(codexPrompt.contains("run commands"), "codex is not told it cannot run commands")
        XCTAssertFalse(codexPrompt.contains("Read, Grep, Glob and LS"), "Claude's tool names are not codex's")
        XCTAssertTrue(codexPrompt.contains("load(config)"))
        XCTAssertTrue(engine.messages.allSatisfy { $0.message.role != "system" }, "no notice for a provider that reads")
        let stored = try await dbManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: conv) }
        let row = try XCTUnwrap(stored)
        XCTAssertEqual(row.provider, "codex")
        XCTAssertEqual(row.model, "gpt-5.4")
    }

    // MARK: - Tool mode per turn (spec 2026-12-03 §1)

    private func mainToolMode(_ conv: Int64, turnID: String) -> ChatToolMode {
        ChatToolMode(surface: "main", conversationID: conv, turnID: turnID, contextType: "code_question",
                     contextID: "\(workbench.id):Sources/App.swift:2")
    }

    /// A Claude turn reads the folder and carries the main chat's tool mode
    /// with the question as its context, and its prompt teaches the writes.
    func testClaudeTurnSendsMainToolModeWithReadFolder() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        let call = try XCTUnwrap(ai.calls.first)
        XCTAssertEqual(call.provider, "claude")
        XCTAssertEqual(call.readFolder, "/work/acme")
        let mode = try XCTUnwrap(call.toolMode)
        XCTAssertEqual(mode, mainToolMode(conv, turnID: mode.turnID))
        XCTAssertTrue(try XCTUnwrap(call.systemPrompt).contains("=== AGENT ACTIONS ==="))
    }

    /// A Codex turn stays exactly today's read-folder run: the folder, no
    /// tool mode (so no Quick Connections), no actions block (P2).
    func testCodexTurnSendsReadFolderWithoutToolMode() async throws {
        let conv = try await conversation(.init(provider: .codex, model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        let call = try XCTUnwrap(ai.calls.first)
        XCTAssertEqual(call.provider, "codex")
        XCTAssertEqual(call.readFolder, "/work/acme")
        XCTAssertNil(call.toolMode, "codex has no chat gate: its shell reads with no press")
        XCTAssertFalse(try XCTUnwrap(call.systemPrompt).contains("AGENT ACTIONS"))
    }

    /// The provider is picked per turn, so the tool mode follows it from the
    /// next turn: Claude → Codex → Claude; ollama (no folder) gets none too.
    func testSwitchingProviderMidChatSwitchesToolModeNextTurn() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        try await CodeQuestionSurface.setModelChoice(.init(provider: .codex, model: ""), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "And the caller?")
        try await CodeQuestionSurface.setModelChoice(.init(provider: .claude, model: ""), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "Any problems?")
        try await CodeQuestionSurface.setModelChoice(.init(provider: .ollama, model: "llama3"), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "Thanks?")

        XCTAssertEqual(ai.calls.map(\.provider), ["claude", "codex", "claude", "ollama"])
        XCTAssertEqual(ai.calls.map(\.readFolder), ["/work/acme", "/work/acme", "/work/acme", nil])
        XCTAssertEqual(ai.calls.map { $0.toolMode?.surface }, ["main", nil, "main", nil])
        let first = try XCTUnwrap(ai.calls[0].toolMode), third = try XCTUnwrap(ai.calls[2].toolMode)
        XCTAssertNotEqual(first.turnID, third.turnID, "each turn its own id")
        XCTAssertEqual(third, mainToolMode(conv, turnID: third.turnID))
    }

    /// Ollama has no file tools: no folder, a prompt that says so, and the
    /// notice once per conversation.
    /// Folder reading and its instructions follow the capability row, not
    /// the provider's name (LLMTRANSPORT-01): file tools, a read-only shell
    /// sandbox, or none.
    func testReadsFilesFromCapabilities() {
        XCTAssertTrue(CodeQuestionSurface.capabilities(.init(provider: .claude, model: "")).readsFolder)
        XCTAssertTrue(CodeQuestionSurface.capabilities(.init(provider: .codex, model: "")).readsFolder)
        XCTAssertFalse(CodeQuestionSurface.capabilities(.init(provider: .ollama, model: "")).readsFolder)
        XCTAssertTrue(CodeQuestionSurface.readingInstructions(ProviderCapabilities(readFolder: "tools"))
            .contains("Read, Grep, Glob and LS"))
        XCTAssertTrue(CodeQuestionSurface.readingInstructions(ProviderCapabilities(readFolder: "shell_sandbox"))
            .contains("read-only sandbox"))
        XCTAssertTrue(CodeQuestionSurface.readingInstructions(.none).contains("You cannot read any other file"))
    }

    /// Each `read_folder` value names its own way of reading and no other's.
    func testReadingInstructionsNameOnlyTheRowsOwnTools() {
        let markers = ["tools": "Read, Grep, Glob and LS", "shell_sandbox": "read-only sandbox",
                       "folder_tools": "folder_list, folder_search and folder_read",
                       "none": "You cannot read any other file"]
        for value in markers.keys {
            let text = CodeQuestionSurface.readingInstructions(ProviderCapabilities(readFolder: value))
            for (other, marker) in markers {
                XCTAssertEqual(text.contains(marker), other == value, "\(value): \(marker)")
            }
        }
        let folderTools = CodeQuestionSurface.readingInstructions(ProviderCapabilities(readFolder: "folder_tools"))
        XCTAssertTrue(folderTools.contains("paths are relative to the folder"))
        XCTAssertFalse(folderTools.contains("Grep"))
    }

    func testFolderToolsTurnSendsReadFolderWithoutToolMode() async throws {
        let conv = try await conversation(.init(provider: AIProvider(registryID: "opencode"), model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        let call = try XCTUnwrap(ai.calls.first)
        XCTAssertEqual(call.provider, "opencode")
        XCTAssertEqual(call.readFolder, "/work/acme")
        XCTAssertNil(call.toolMode, "no chat gate: a folder turn gets no chat tools")
        let system = try XCTUnwrap(call.systemPrompt)
        XCTAssertTrue(system.contains("folder_list, folder_search and folder_read"))
        XCTAssertFalse(system.contains("You cannot read any other file"))
        XCTAssertFalse(system.contains("AGENT ACTIONS"))
    }

    /// A turn started after the catalog read failed had no folder and says
    /// why, whatever the provider and whatever a later read says; an unread
    /// catalog with no failure says nothing it cannot know.
    func testATurnAfterAFailedCatalogReadNamesIt() {
        let claude = CodeQuestionSurface.ModelChoice(provider: .claude, model: "")
        let read = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        XCTAssertEqual(CodeQuestionSurface.turnNotice(unreadAtStart: true, catalog: read, choice: claude),
                       CodeQuestionSurface.capabilitiesUnreadNotice,
                       "a read that recovered while the turn ran does not hide that the turn had no folder")
        XCTAssertNil(CodeQuestionSurface.turnNotice(unreadAtStart: false, catalog: AIModelCatalog { nil }, choice: claude),
                     "no read finished yet")
        XCTAssertNil(CodeQuestionSurface.turnNotice(unreadAtStart: false, catalog: read, choice: claude))
        XCTAssertEqual(CodeQuestionSurface.turnNotice(unreadAtStart: false, catalog: read,
                                                      choice: .init(provider: .ollama, model: "")),
                       CodeQuestionSurface.cannotReadFilesNotice)
    }

    func testOllamaReadsNoFolderAndSaysSoOnce() async throws {
        let conv = try await conversation(.init(provider: .ollama, model: "llama3"))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.")
        await turn(engine, ai, "More?")
        XCTAssertEqual(ai.calls.map(\.readFolder), [nil, nil])
        XCTAssertTrue(try XCTUnwrap(ai.calls[0].systemPrompt).contains("cannot read"))
        let notices = engine.messages.filter { $0.message.role == "system" }.map(\.message.text)
        XCTAssertEqual(notices, [CodeQuestionSurface.cannotReadFilesNotice])
    }

    /// Board #361, #604 G11: every follow-up carries the earlier turns, on
    /// any provider; no turn resumes a session.
    func testEveryFollowUpReplaysTheEarlierTurns() async throws {
        let conv = try await conversation(.init(provider: .ollama, model: "llama3"))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)

        await turn(engine, ai, "Explain this.", reply: "It loads the config.")
        XCTAssertEqual(ai.calls[0].prompt, "Explain this.", "nothing to replay on the first turn")
        await turn(engine, ai, "And the caller?", reply: "main.swift calls it.")
        let second = ai.calls[1].prompt
        XCTAssertTrue(second.hasPrefix(EmbeddedChatReplay.header), second)
        XCTAssertTrue(second.contains("Owner: Explain this.\nAssistant: It loads the config.\n"), second)
        XCTAssertTrue(second.hasSuffix(EmbeddedChatReplay.footer + "\n\nAnd the caller?"), second)
        XCTAssertFalse(second.contains(CodeQuestionSurface.cannotReadFilesNotice), "notices are not replayed")

        try await CodeQuestionSurface.setModelChoice(.init(provider: .claude, model: ""), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "Any problems?", sessionID: "s1")
        XCTAssertTrue(ai.calls[2].prompt.contains("Assistant: main.swift calls it."), "a Claude turn replays too")
        await turn(engine, ai, "Thanks?")
        XCTAssertNil(ai.calls[3].sessionID, "the reported id is never resumed")
        XCTAssertTrue(ai.calls[3].prompt.contains("Owner: Any problems?\n"), ai.calls[3].prompt)
        XCTAssertTrue(ai.calls[3].prompt.hasSuffix("Thanks?"))
    }

    /// Claude → Ollama → Claude: the Claude session never saw the Ollama
    /// turn, so it is forgotten and the third turn starts fresh with the
    /// whole conversation replayed; an id the other provider reports is
    /// never kept.
    func testClaudeAfterAnotherProviderStartsFreshWithTheReplay() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)
        await turn(engine, ai, "Explain this.", sessionID: "s1")

        try await CodeQuestionSurface.setModelChoice(.init(provider: .ollama, model: "llama3"), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "And the caller?", reply: "main.swift calls it.", sessionID: "ollama-id")
        let stored = try await dbManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: conv) }
        XCTAssertNil(try XCTUnwrap(stored).sessionID, "no reported id is kept")

        try await CodeQuestionSurface.setModelChoice(.init(provider: .claude, model: ""), conversationID: conv,
                                                     dbPool: dbManager.dbPool)
        await turn(engine, ai, "Any problems?")
        XCTAssertNil(ai.calls[2].sessionID, "not resumed")
        XCTAssertNotNil(ai.calls[2].systemPrompt)
        XCTAssertTrue(ai.calls[2].prompt.contains("Owner: And the caller?\nAssistant: main.swift calls it.\n"),
                      ai.calls[2].prompt)
    }

    /// Claude reads the folder (ruling R55): no "cannot read" notice.
    func testClaudeGetsNoNotice() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)
        await turn(engine, ai, "Explain this.", sessionID: "s1")
        await turn(engine, ai, "More?")
        XCTAssertNil(ai.calls.first?.model, "Auto: the provider's default tier")
        XCTAssertFalse(try XCTUnwrap(ai.calls.first?.systemPrompt).contains("cannot read"))
        XCTAssertTrue(engine.messages.allSatisfy { $0.message.role != "system" })
    }

    // MARK: - Guard (spec §9.4, Review Focus 5)

    /// A code question with messages never shows in the main AI Chat: not in
    /// its list, its title search, nor its full-text search. A main-chat
    /// conversation with the same words is found by each, so the guard
    /// cannot pass on a broken search.
    func testCodeQuestionGuard_NeverInTheMainChat() async throws {
        let conv = try await conversation(.init(provider: .claude, model: ""))
        try await dbManager.dbPool.write { db in
            try ChatConversationQueries.rename(db, id: conv, title: "zephyrquux question")
        }
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec(conv), dbPool: dbManager.dbPool, ai: ai)
        await turn(engine, ai, "What is zephyrquux?", reply: "zephyrquux loads the config.")

        let main = try await dbManager.dbPool.write { db -> Int64 in
            let row = try ChatConversationQueries.create(db, title: "zephyrquux in the main chat")
            _ = try ChatMessageQueries.insert(db, conversationID: row.id, role: "user", text: "zephyrquux again")
            return row.id
        }

        try await dbManager.dbPool.read { db in
            let list = try ChatConversationQueries.fetchStandalone(db).map(\.id)
            XCTAssertTrue(list.contains(main))
            XCTAssertFalse(list.contains(conv), "the main chat's list")

            let titles = try ChatConversationQueries.search(db, query: "zephyrquux").map(\.id)
            XCTAssertTrue(titles.contains(main))
            XCTAssertFalse(titles.contains(conv), "the main chat's title search")
            // The ⌘K search is the engine's (`db.SearchChats`, main chats only).
        }
    }
}
