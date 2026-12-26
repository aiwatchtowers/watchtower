import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// On This Mac Only (`ai.local_only`): the block about earlier actions is part
/// of the turn's prompt, so what filters the replayed history never sees it. A
/// model elsewhere gets the status of each action; what they answered may quote
/// a source kept on this Mac.
@MainActor
final class OutcomesLocalOnlyTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath = ""
    private var provider = "claude"
    private var localOnly = LocalOnlySettings.off
    private let ai = MockClaudeService(eventSequence: Array(repeating: [.text("ok"), .done], count: 4))

    override func setUp() async throws {
        try await super.setUp()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        ProviderCatalogFixture.seedShared()
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private func makeCenter() -> EmbeddedChatCenter {
        let pool = dbManager.dbPool
        return EmbeddedChatCenter { [self] spec, gate in
            let store = DatabaseEmbeddedChatStore(dbPool: pool, writes: .fake(pool),
                                                  conversationID: spec.key.conversationID ?? 0, branches: spec.branches)
            return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: gate,
                                      currentProvider: { [self] in provider },
                                      localOnly: { [self] in localOnly })
        }
    }

    /// A local answer's edit titled by a mail, a connector's result, and an
    /// error that quotes the source.
    private func settleActions(_ conversationID: Int64) throws {
        let rows = [("artifact_edit", "applied", #"{"key":"plan","title":"RAW-TITLE"}"#, ""),
                    ("claude_ai_connector_call", "applied", #"{"result":"RAW-RESULT"}"#, ""),
                    ("claude_ai_connector_call", "failed", "", "no channel named RAW-ERROR")]
        try dbManager.dbPool.write { db in
            for (tool, status, result, error) in rows {
                try TestDatabase.insertAgentAction(db, tool: tool, conversationID: conversationID, status: status,
                                                   resultJSON: result, error: error, decidedAt: "2099-01-01T00:00:00Z",
                                                   appliedAt: "2099-01-01T00:00:00Z")
            }
        }
    }

    private func prompt(_ engine: EmbeddedChatEngine, _ text: String) async throws -> String {
        XCTAssertTrue(engine.send(text))
        await engine.finished()
        let idle = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(idle)
        return try XCTUnwrap(ai.prompts.last)
    }

    private func assertOnlyAModelHereGetsTheAnswers(_ engine: EmbeddedChatEngine, _ conversationID: Int64) async throws {
        _ = try await prompt(engine, "one")
        try settleActions(conversationID)

        let off = try await prompt(engine, "two")
        localOnly = LocalOnlySettings(ticked: [.email])
        let cloud = try await prompt(engine, "three")
        provider = "ollama"
        let here = try await prompt(engine, "four")

        for marker in ["RAW-TITLE", "RAW-RESULT", "RAW-ERROR"] {
            XCTAssertTrue(off.contains(marker), "nothing is ticked: \(off)")
            XCTAssertFalse(cloud.contains(marker), cloud)
            XCTAssertTrue(here.contains(marker), "a model on this Mac: \(here)")
        }
        XCTAssertTrue(cloud.contains("""
            === ACTIONS SINCE YOUR LAST MESSAGE ===
            - #1 artifact_edit: applied
            - #2 claude_ai_connector_call: applied
            - #3 claude_ai_connector_call: failed

            """), cloud)
    }

    func testTheTargetChat() async throws {
        let target = try makeTarget()
        let conversationID = try makeTargetConversation(target)
        let chat = TargetChatViewModel(target: target, viewModel: TargetsViewModel(dbManager: dbManager, tower: dbManager.fakeTower),
                                       dbManager: dbManager, conversationID: conversationID, center: makeCenter())
        try await assertOnlyAModelHereGetsTheAnswers(chat.engine, conversationID)
        chat.stop()
    }

    func testTheAutomationEditorChat() async throws {
        let pool = dbManager.dbPool
        let automation = try makeAutomation()
        let conversationID = try await AutomationEditorChatSurface.conversationID(for: automation, dbPool: pool)
        let chat = AutomationEditorChat(
            conversationID: conversationID, dbPool: pool, toolsAvailable: true, center: makeCenter(),
            cliRunner: FakeCLIRunner(), onSaved: { _ in },
            makeSpec: { outcomes in
                AutomationEditorChatSurface.spec(automation: automation, provider: "claude", conversationID: conversationID,
                                                 dbPool: pool, outcomes: outcomes, skillsDir: nil)
            }
        )
        try await assertOnlyAModelHereGetsTheAnswers(chat.engine, conversationID)
        chat.close()
    }

    func testTheNewAutomationChat() async throws {
        let pool = dbManager.dbPool
        let contextID = AutomationEditorChatSurface.draftContextID(draftID: "draft-1", workbenchID: nil)
        let conversationID = try await AutomationEditorChatSurface.newConversationID(contextID: contextID, dbPool: pool)
        let chat = AutomationEditorChat(
            conversationID: conversationID, dbPool: pool, toolsAvailable: true, center: makeCenter(),
            cliRunner: FakeCLIRunner(), onSaved: { _ in },
            makeSpec: { outcomes in
                AutomationEditorChatSurface.newSpec(provider: "claude", contextID: contextID, workbench: nil,
                                                    conversationID: conversationID, dbPool: pool, outcomes: outcomes, skillsDir: nil)
            }
        )
        try await assertOnlyAModelHereGetsTheAnswers(chat.engine, conversationID)
        chat.close()
    }

    /// The target chat offers no tool that Go hides for a ticked source.
    func testTheTargetChatOffersNoToolOfATickedSource() throws {
        let target = try makeTarget()
        func system(_ sources: String?) throws -> String {
            try LocalOnlyConfigFile.with(sources.map(LocalOnlyConfigFile.on) ?? "ai:\n  provider: claude\n") { _ in
                TargetChatViewModel.buildSystemPrompt(target: target, dbPool: dbManager.dbPool, skillsDir: nil)
            }
        }
        let off = try system(nil)
        XCTAssertTrue(off.contains("""
            for Russian word forms.
            - list_messages — search/list the user's Slack messages by person, channel, and/or keyword, \
            newest first. This is how you check what happened in Slack (it is already synced locally).
            - list_targets / get_target
            """))
        XCTAssertTrue(off.contains("- list_messages returns channel_id"))
        XCTAssertTrue(off.contains("- list_transcripts / get_transcript — recorded meeting transcripts."))
        XCTAssertEqual(try system("email"), off, "neither tool reads mail")

        let slack = try system("slack")
        XCTAssertFalse(slack.contains("list_messages"))
        XCTAssertTrue(slack.contains("for Russian word forms.\n- list_targets / get_target"))
        XCTAssertTrue(slack.contains("get_transcript"))
        let meetings = try system("meetings")
        XCTAssertFalse(meetings.contains("get_transcript"))
        XCTAssertTrue(meetings.contains("- list_transcripts — recorded meetings, without their text."))
        XCTAssertTrue(meetings.contains("list_messages"))
    }

    private func makeTarget() throws -> Target {
        try dbManager.dbPool.write { db in
            let id = try TargetQueries.create(db, text: "ship feature", intent: "x", periodStart: "2026-06-01", periodEnd: "2026-06-30")
            return try XCTUnwrap(TargetQueries.fetchByID(db, id: id))
        }
    }

    private func makeTargetConversation(_ target: Target) throws -> Int64 {
        try dbManager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(target.id)).id
        }
    }

    private func makeAutomation() throws -> Automation {
        try dbManager.dbPool.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "digest", name: "Digest")
            return try XCTUnwrap(try AutomationQueries.fetchAutomation(db, id: id))
        }
    }
}
