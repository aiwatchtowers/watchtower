import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class IdeaChatSurfaceTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() {
        super.setUp()
        do {
            (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        } catch { XCTFail("setUp failed: \(error)") }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: dbPath)
        super.tearDown()
    }

    private func makeIdea(
        title: String = "Ship a weekly digest email",
        essence: String = "Send a Friday digest email to stakeholders"
    ) throws -> Idea {
        let id = try dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, title: title, essence: essence)
        }
        let idea = try dbManager.dbPool.read { db in
            try Idea.fetchOne(db, sql: "SELECT * FROM ideas WHERE id = ?", arguments: [id])
        }
        return try XCTUnwrap(idea)
    }

    /// Looks up the persisted `chat_conversations.id` for an idea's conversation.
    private func conversationID(for idea: Idea) throws -> Int64 {
        let conv = try dbManager.dbPool.read { db in
            try ChatConversationQueries.fetchByContext(db, type: "idea", id: String(idea.id))
        }
        return try XCTUnwrap(conv).id
    }

    private func engine(for idea: Idea, ai: any AIServiceProtocol, mentions: [IdeaMention] = []) async throws -> EmbeddedChatEngine {
        let conv = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)
        return makeSurfaceEngine(IdeaChatSurface.spec(idea: idea, mentions: mentions, conversationID: conv,
                                                      dbPool: dbManager.dbPool),
                                 dbPool: dbManager.dbPool, ai: ai)
    }

    // MARK: - Conversation lifecycle

    func testCreatesConversationWithIdeaContext() async throws {
        let idea = try makeIdea()
        _ = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)

        let conv = try await dbManager.dbPool.read { db in
            try ChatConversationQueries.fetchByContext(db, type: "idea", id: String(idea.id))
        }
        let unwrapped = try XCTUnwrap(conv)
        XCTAssertTrue(unwrapped.title.hasPrefix("Idea:"))
    }

    func testReopensExistingConversationWithHistory() async throws {
        let idea = try makeIdea()
        let first = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)
        try await dbManager.dbPool.write { db in
            _ = try ChatMessageQueries.insert(db, conversationID: first, role: "user", text: "earlier question")
        }

        let again = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)
        XCTAssertEqual(again, first)
        let engine = try await engine(for: idea, ai: MockClaudeService())
        XCTAssertEqual(engine.messages.map(\.message.text), ["earlier question"])
    }

    // MARK: - Sending

    func testSendStreamsUserIntentVerbatim() async throws {
        let idea = try makeIdea()
        let mock = MockClaudeService(events: [.text("Draft reply"), .done])
        let engine = try await engine(for: idea, ai: mock)

        engine.draft = "what's the risk here?"
        engine.sendDraft()
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        XCTAssertEqual(mock.prompts.first, "what's the risk here?")
        XCTAssertEqual(engine.messages.last?.message.text, "Draft reply")
        XCTAssertEqual(engine.messages.first?.message.text, "what's the risk here?")
        // A `main` tool-mode chat (spec 2026-12-03 §1, D2; AGENT-04
        // rewritten): the main tool mode with the idea as its context.
        XCTAssertEqual(engine.spec.toolAccess, .actions(surface: "main"))
        XCTAssertTrue(engine.spec.feedDrawsActionCards, "the panel draws its approval cards (#2595 carryover 1)")
        XCTAssertEqual(mock.toolModes.count, 1)
        let mode = try XCTUnwrap(mock.toolModes.first.flatMap { $0 })
        XCTAssertEqual([mode.surface, mode.contextType, mode.contextID], ["main", "idea", String(idea.id)])
        // The tool-mode turn's prompt says writes are proposals; it does not
        // claim the tools are read-only sources only (no live access).
        let system = try XCTUnwrap(mock.systemPrompts.first.flatMap { $0 })
        XCTAssertTrue(system.contains(ChatPromptRules.toolModeSourcesRule))
        XCTAssertTrue(system.contains("A write tool records a proposal the owner approves; a tool the owner has pre-approved runs at once"),
                      "the rule matches AGENT ACTIONS under trust")
        XCTAssertFalse(system.contains(ChatPromptRules.noLiveSourcesRule))
        XCTAssertTrue(system.contains("=== AGENT ACTIONS ==="))
    }

    /// A stored session id is never resumed (#604 G11): the turn sends the
    /// system prompt, which carries the idea context (mirrors
    /// TargetChatViewModelTests.testALaterTurnSendsTheSystemPromptAndTheReplay).
    func testAStoredSessionIsNotResumedAndTheTurnCarriesTheSystemPrompt() async throws {
        let idea = try makeIdea()
        try await dbManager.dbPool.write { db in
            let conv = try ChatConversationQueries.create(
                db, title: "Idea: seed", contextType: "idea", contextID: String(idea.id))
            try ChatConversationQueries.updateSessionID(db, id: conv.id, sessionID: "s1")
        }
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let engine = try await engine(for: idea, ai: mock)

        engine.send("again")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        XCTAssertEqual(mock.prompts, ["again"])
        let system = try XCTUnwrap(mock.systemPrompts.first.flatMap { $0 })
        XCTAssertTrue(system.contains("=== IDEA ==="))
        XCTAssertTrue(system.contains(idea.title))
    }

    func testFirstTurnSendsTheSystemPrompt() async throws {
        let idea = try makeIdea()
        let mock = MockClaudeService(events: [.sessionID("s9"), .text("ok"), .done])
        let engine = try await engine(for: idea, ai: mock)
        engine.send("hello")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertTrue(try XCTUnwrap(mock.systemPrompts.first.flatMap { $0 }).contains("=== IDEA ==="))
        let conv = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)
        let sessionID = try await dbManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: conv)?.sessionID }
        XCTAssertNil(sessionID, "never resumed, so never kept (#604 G11)")
    }

    /// The Go prompt (internal/ai/prompt.go) and this Swift copy are a
    /// deliberate dual path: the tool list must mention search_knowledge.
    func testSystemPromptBriefsSearchKnowledge() async throws {
        let idea = try makeIdea()
        let prompt = IdeaChatSurface.buildSystemPrompt(idea: idea, mentions: [], dbPool: dbManager.dbPool)
        XCTAssertTrue(prompt.contains("search_knowledge"))
        XCTAssertTrue(prompt.contains("Slack, mail, Jira, Confluence, calendar"), "Confluence is an indexed source")
    }

    func testStreamErrorSurfacesInline() async throws {
        let idea = try makeIdea()
        struct Boom: LocalizedError { var errorDescription: String? { "boom" } }
        let engine = try await engine(for: idea, ai: MockClaudeService(error: Boom()))

        engine.send("hello")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        let reply = try XCTUnwrap(engine.messages.last?.message)
        XCTAssertEqual(reply.status, "error", "the failure renders as the error card under the reply")
        XCTAssertEqual(reply.errorMessage, "boom")
    }

    func testStopKeepsThePartialReply() async throws {
        let idea = try makeIdea()
        let engine = try await engine(for: idea, ai: MockClaudeService(events: [.text("half")], thenHangs: true))
        engine.send("q")
        await engine.finished()
        let streamed = await eventually { engine.liveTurn?.fullText == "half" }
        XCTAssertTrue(streamed)
        engine.stop()
        await engine.finished()
        XCTAssertEqual(engine.messages.last?.message.status, "partial")
        XCTAssertEqual(engine.messages.last?.message.text, "half")
    }

    func testPersistedMessageCount() async throws {
        let idea = try makeIdea()
        let before = try await dbManager.dbPool.read { try IdeaChatSurface.persistedMessageCount($0, ideaID: idea.id) }
        XCTAssertEqual(before, 0)

        let convID = try await IdeaChatSurface.conversationID(for: idea, dbPool: dbManager.dbPool)
        try await dbManager.dbPool.write { db in
            _ = try ChatMessageQueries.insert(db, conversationID: convID, role: "user", text: "hi")
        }
        let after = try await dbManager.dbPool.read { try IdeaChatSurface.persistedMessageCount($0, ideaID: idea.id) }
        XCTAssertEqual(after, 1)
    }

    /// Collapsing the Discuss section only hides the rows: the center keeps
    /// the engine and the reply completes (review-rules "Lifecycle & state").
    func testCollapsingDiscussNeverStopsTheReply() async throws {
        let idea = try makeIdea()
        let mock = MockClaudeService(events: [.text("still coming")], thenAwaitsRelease: true)
        let pool = dbManager.dbPool
        let center = EmbeddedChatCenter { spec, _ in makeSurfaceEngine(spec, dbPool: pool, ai: mock) }
        var state = IdeaDiscussState(isExpanded: true,
                                     conversationID: try await IdeaChatSurface.conversationID(for: idea, dbPool: pool))
        let engine = try XCTUnwrap(state.engine(idea: idea, mentions: [], dbManager: dbManager, center: center))
        center.markShown(engine.spec.key)
        engine.send("q")
        await engine.finished()
        state.isExpanded = false
        center.markHidden(engine.spec.key)
        XCTAssertNil(state.engine(idea: idea, mentions: [], dbManager: dbManager, center: center))
        mock.release()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        state.isExpanded = true
        let reopened = try XCTUnwrap(state.engine(idea: idea, mentions: [], dbManager: dbManager, center: center))
        XCTAssertTrue(reopened === engine)
        XCTAssertEqual(reopened.messages.last?.message.text, "still coming")
    }

    // MARK: - Context block

    func testIdeaContextBlockContainsEssenceAndMentionQuote() async throws {
        let idea = try makeIdea(essence: "Automate weekly stakeholder updates")
        let mention = try makeMention(ideaID: Int64(idea.id), quote: "we should really automate this")

        let block = IdeaChatSurface.ideaContextBlock(idea, mentions: [mention])

        XCTAssertTrue(block.contains("=== IDEA ==="))
        XCTAssertTrue(block.contains("=== MENTIONS ==="))
        XCTAssertTrue(block.contains("Automate weekly stakeholder updates"))
        XCTAssertTrue(block.contains("we should really automate this"))
    }

    /// The Discuss chat's context never carries an assistant chat mention:
    /// its quote is a model's words (ask #516).
    func testIdeaContextBlockLeavesOutAssistantChatMentions() async throws {
        let idea = try makeIdea(essence: "Ship on Monday")
        let assistant = IdeaMention(row: Row(["id": 1, "idea_id": idea.id, "source": "chat", "ref": "chat:1:2",
                                              "quote": "model conclusion", "author": "assistant"]
            as [String: (any DatabaseValueConvertible)?]))
        let block = IdeaChatSurface.ideaContextBlock(idea, mentions: [assistant])
        XCTAssertFalse(block.contains("model conclusion"), block)
        XCTAssertTrue(block.contains("(none recorded)"), block)
    }

    /// On This Mac Only: the quotes of a ticked source leave the prompt, who
    /// said it, when and the ref stay.
    func testLocalOnlyDropsTheQuotesOfTickedSources() async throws {
        let idea = try makeIdea(essence: "Ship on Monday")
        let quotes = [("slack", "slack words"), ("gmail", "mail words"), ("jira", "jira words"), ("chat", "chat words")]
        let mentions = quotes.map { (source: String, quote: String) in
            IdeaMention(row: Row(["id": 1, "idea_id": idea.id, "source": source, "ref": "R-\(source)", "quote": quote,
                                  "author": "Ann", "said_at": "2026-10-01"] as [String: (any DatabaseValueConvertible)?]))
        }
        func prompt(_ localOnly: LocalOnlySettings) -> String {
            IdeaChatSurface.buildSystemPrompt(idea: idea, mentions: mentions, dbPool: dbManager.dbPool, skillsDir: nil,
                                              localOnly: localOnly)
        }
        let kept = prompt(.init(ticked: [.slack]))
        XCTAssertTrue(kept.contains("""
        Essence: Ship on Monday

        === MENTIONS ===
        - [Ann at 2026-10-01] (ref: R-slack)
        - [Ann at 2026-10-01] mail words (ref: R-gmail)
        - [Ann at 2026-10-01] jira words (ref: R-jira)
        - [Ann at 2026-10-01] (ref: R-chat)
        \(LocalOnlySettings.notice([.slack]))

        """), kept)
        XCTAssertFalse(kept.contains("list_messages"), kept)
        let mail = prompt(.init(ticked: [.email]))
        XCTAssertFalse(mail.contains("mail words"))
        XCTAssertTrue(mail.contains("slack words") && mail.contains("- list_messages — "))

        let off = prompt(.off)
        XCTAssertTrue(off.contains("- [Ann at 2026-10-01] chat words (ref: R-chat)\n\n=== WHO THE OWNER IS ==="), off)
        XCTAssertTrue(off.contains("""
        for Russian word forms.
        - list_messages — search/list the user's Slack messages by person, channel, and/or keyword.
        - get_person / list_people
        """), off)
        XCTAssertFalse(off.contains("kept on this Mac"))
    }

    // MARK: - Helpers

    private func makeMention(ideaID: Int64, quote: String) throws -> IdeaMention {
        let mentionID = try dbManager.dbPool.write { db in
            try TestDatabase.insertIdeaMention(db, ideaID: ideaID, quote: quote, author: "alice")
        }
        let mention = try dbManager.dbPool.read { db in
            try IdeaMention.fetchOne(db, sql: "SELECT * FROM idea_mentions WHERE id = ?", arguments: [mentionID])
        }
        return try XCTUnwrap(mention)
    }

    /// Once the switch was on, a config file that is missing or cut keeps the
    /// quotes out too.
    func testLocalOnlyOutlivesABadConfigFile() throws {
        let idea = try makeIdea(essence: "Ship on Monday")
        let mention = IdeaMention(row: Row(["id": 1, "idea_id": idea.id, "source": "slack", "quote": "slack words", "author": "Ann"]
            as [String: (any DatabaseValueConvertible)?]))
        try LocalOnlyConfigFile.afterTheSwitchWasOn("slack") { state in
            let prompt = IdeaChatSurface.buildSystemPrompt(idea: idea, mentions: [mention], dbPool: dbManager.dbPool)
            XCTAssertTrue(prompt.contains("Ship on Monday"), state)
            XCTAssertFalse(prompt.contains("slack words") || prompt.contains("list_messages"), state)
        }
    }

    /// The question card is taught on this surface too (spec 2026-10-02).
    func testSystemPromptTeachesTheQuestionCard() async throws {
        let idea = try makeIdea()
        let prompt = IdeaChatSurface.buildSystemPrompt(idea: idea, mentions: [], dbPool: dbManager.dbPool)
        XCTAssertTrue(prompt.hasSuffix(ChatQuestionsContract.promptBlock))
    }
}
