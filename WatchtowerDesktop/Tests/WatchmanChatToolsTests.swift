import ChatUI
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The goal chat's tool gate on the Mac (#3014 D-M4, controller ruling): as the hub does for the phone
/// (`--tools chat --surface watchman`), every Mac turn mounts the chat's tools whatever the pick, and never names a
/// provider or a model on argv (CHAT-04): `ai query` reads the pick from the chat's row and decides from it.
@MainActor
final class WatchmanChatToolsTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() async throws {
        try await super.setUp()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
    }

    override func tearDown() async throws {
        ProviderCatalogFixture.seedShared()
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func center(_ ai: ScriptedAIService) -> EmbeddedChatCenter {
        let pool = self.pool
        return EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
    }

    private func chat(_ ai: ScriptedAIService, writes: ChatWrites? = nil) -> WatchmanChat {
        WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center(ai), writes: writes ?? .fake(pool),
                     decide: { _, _ in nil }, lockHeld: { _ in false })
    }

    private func start(
        _ chat: WatchmanChat,
        _ ai: ScriptedAIService,
        _ text: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws -> ScriptedAIService.Call {
        let calls = ai.calls.count
        // A refused send fails here rather than waiting for a call that never comes.
        let sent = chat.engine.send(text)
        try XCTUnwrap(sent ? true : nil, "send refused: busy \(chat.engine.isBusy), held \(chat.engine.spec.holdsTurns())",
                      file: file, line: line)
        await chat.engine.started()
        await ai.untilCalls(calls + 1)
        return try XCTUnwrap(ai.calls.last)
    }

    private func finish(_ chat: WatchmanChat, _ ai: ScriptedAIService) async {
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
    }

    private func assertToolsAndNoPick(
        _ call: ScriptedAIService.Call,
        _ label: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) throws {
        let mode = try XCTUnwrap(call.toolMode, "\(label): the chat's tools are mounted", file: file, line: line)
        XCTAssertEqual(mode.surface, WatchmanChatSurface.surface, label, file: file, line: line)
        XCTAssertEqual(mode.conversationID, 1, label, file: file, line: line)
        XCTAssertNil(call.provider, "\(label): Go reads the pick from the row", file: file, line: line)
        XCTAssertNil(call.model, "\(label): Go reads the pick from the row", file: file, line: line)
        let args = WatchtowerAIService.buildArgs(dbPath: call.dbPath, model: call.model, provider: call.provider,
                                                 toolMode: call.toolMode, ownerInstructions: call.ownerInstructions,
                                                 purpose: call.purpose)
        let tools = try XCTUnwrap(args.firstIndex(of: "--tools"), label, file: file, line: line)
        XCTAssertEqual(args[tools + 1], "chat", label, file: file, line: line)
        XCTAssertFalse(args.contains("--provider"), label, file: file, line: line)
        XCTAssertFalse(args.contains("--model"), label, file: file, line: line)
    }

    /// Auto, a pinned pick, and a catalog that knows no CLI provider (the old gate failed closed there): every turn
    /// mounts `--tools chat` and carries no provider or model.
    func testGoalChatAlwaysMountsChatTools() async throws {
        AIModelCatalog.shared.replaceProviders([])
        let ai = ScriptedAIService()
        let chat = chat(ai)
        XCTAssertEqual(chat.engine.spec.toolAccess, .actions(surface: WatchmanChatSurface.surface))

        try assertToolsAndNoPick(try await start(chat, ai, "How is the goal going?"), "Auto")
        await finish(chat, ai)

        await chat.modelPick.pick(.init(label: "", pick: .provider("codex")))
        XCTAssertNil(chat.modelPick.error)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "pinned codex")
        await finish(chat, ai)
    }

    /// A pick made while a turn runs is stored at once and leaves the running turn as it started; the turn after it
    /// reads the new pick in Go (the Mac still names none).
    func testAPickDuringATurnIsStoredForTheNextTurn() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let chat = chat(ai)
        let running = try await start(chat, ai, "How is the goal going?")
        XCTAssertTrue(chat.engine.isStreaming)
        await chat.modelPick.pick(.init(label: "", pick: .provider("claude")))
        XCTAssertEqual(chat.modelPick.label, "Claude")
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertEqual(stored, "claude", "stored while the turn runs")
        XCTAssertEqual(ai.calls.count, 1, "the running turn is not restarted")
        try assertToolsAndNoPick(running, "running")
        await finish(chat, ai)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "next")
        await finish(chat, ai)
    }

    /// The composer's attachment controls follow the provider the turn runs on (the pill's offered pick, else the
    /// configured one), never the app-wide one alone: configured Codex refuses PDFs, a chat pinned to Claude takes them.
    func testAttachmentControlsFollowThePick() async throws {
        ProviderCatalogFixture.seedShared()
        let (writes, _) = FakeChatTower.writes(pool)
        let configured: @MainActor () -> String = { "codex" }
        let pill = WatchmanModelPill(conversationID: 1, dbPool: pool, writes: writes,
                                     catalog: AIModelCatalog(providers: ProviderCatalogFixture.providers()),
                                     configured: configured)
        let engine = center(ScriptedAIService())
            .engine(for: WatchmanChatSurface.spec(target: 4, conversationID: 1, pick: pill))
        XCTAssertEqual(engine.nextTurnProvider, "codex")
        XCTAssertNotNil(AIModelCatalog.shared.capabilities(for: engine.nextTurnProvider).pdfUnavailableReason)

        await pill.pick(.init(label: "", pick: .provider("claude")))
        XCTAssertEqual(engine.nextTurnProvider, "claude")
        XCTAssertNil(AIModelCatalog.shared.capabilities(for: engine.nextTurnProvider).pdfUnavailableReason)
    }

    /// While a pick is being stored no turn starts, so none runs on the old pick: Send and Regenerate start nothing,
    /// a follow-up waits in its queue and goes out once the write settles; Send works again after.
    func testNoTurnStartsWhileAPickIsBeingStored() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let (writes, tower) = FakeChatTower.writes(pool)
        let chat = chat(ai, writes: writes)
        _ = try await start(chat, ai, "How is the goal going?")
        await finish(chat, ai)
        let reply = try XCTUnwrap(chat.engine.newestReply?.id)

        let held = TowerHold(tower)
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        XCTAssertTrue(chat.engine.spec.holdsTurns())
        XCTAssertFalse(chat.engine.send("And now?"))
        chat.engine.regenerate(replyID: reply)
        chat.engine.sendFollowUp(prompt: "The change was approved.")
        XCTAssertFalse(chat.engine.isBusy)
        XCTAssertEqual(ai.calls.count, 1, "nothing started on the old pick")

        held.release()
        await picking.value
        XCTAssertFalse(chat.engine.spec.holdsTurns())
        await chat.engine.started()
        await ai.untilCalls(2)
        try assertToolsAndNoPick(try XCTUnwrap(ai.calls.last), "the held follow-up")
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertEqual(stored, "codex", "stored before the held turn started")
        await finish(chat, ai)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "after the pick")
        await finish(chat, ai)
    }
}
