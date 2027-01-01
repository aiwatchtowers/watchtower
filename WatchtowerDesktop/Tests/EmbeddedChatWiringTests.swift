import XCTest
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// Which embedded chats save a knowledge prefix: a spec review Discuss thread,
/// a code question and Branch review's reviewer thread stay out of the ideas
/// registry (spec 2026-11-08 §3, like Go's `ListChatTurnsForIdeas` filter);
/// other chats save it.
@MainActor
final class EmbeddedChatWiringTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    func testSavesKnowledgeByContext() {
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: SpecReviewThreadKey.contextType))
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: CodeQuestionList.contextType))
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: ReviewerSurface.contextType))
        XCTAssertTrue(EmbeddedChatEngineFactory.savesKnowledge(contextType: "target"))
    }

    func testAskExplainSavesNoKnowledge() {
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: "owner_ask_explain"))
    }

    /// A decision's Discuss chat holds the agent's decision and the
    /// folder's text: it never saves a decision or fact (board #2640).
    func testDiscussDoesNotSaveKnowledge() {
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: "session_decision_discuss"))
    }

    /// A target's Watchman chat repeats its sessions' text (#2732).
    func testWatchmanChatDoesNotSaveKnowledge() {
        XCTAssertFalse(EmbeddedChatEngineFactory.savesKnowledge(contextType: "watchman_goal"))
    }

    /// The owner's `решили:` line stored in a Discuss thread writes no idea;
    /// the same line in another embedded chat does.
    func testADecisionPrefixInAThreadWritesNoIdea() async throws {
        let factory = EmbeddedChatEngineFactory()
        factory.chatWrites = .fake(pool)
        factory.dbPool = pool
        let knowledge = try XCTUnwrap(factory.knowledgeCenter)
        func stored(_ contextType: String, message: Int64) async {
            let spec = ChatSurfaceSpec(
                key: EmbeddedChatKey(contextType: contextType, contextID: "3:7:da:abc", conversationID: nil),
                persistence: .memory, toolAccess: .draftOnly, ownerInstructions: true,
                systemPrompt: { "" }, turnPrompt: { $0.text }, emptyHint: "")
            let engine = factory.center.engine(for: spec)
            engine.onOwnerMessageStored?("решили: mute ends at midnight", 3, message)
            await knowledge.waitForIdle()
        }
        await stored(SpecReviewThreadKey.contextType, message: 11)
        var count = try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM ideas") ?? 0 }
        XCTAssertEqual(count, 0, "a thread line never becomes a chat-born idea")

        await stored("target", message: 12)
        count = try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM ideas") ?? 0 }
        XCTAssertEqual(count, 1)
    }

    /// The quit returns only once the unsent texts are on disk.
    func testTheQuitWaitsForTheUnsentTexts() async throws {
        let conversationID = try await pool.write { db in
            try TestDatabase.insertChatConversation(db, contextType: "idea")
        }
        let factory = EmbeddedChatEngineFactory()
        factory.chatWrites = .fake(pool)
        factory.dbPool = pool
        let key = EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: conversationID)
        let engine = factory.center.engine(for: ChatSurfaceSpec(
            key: key, persistence: .database(conversationID: conversationID), toolAccess: .draftOnly,
            ownerInstructions: false, systemPrompt: { "" }, emptyHint: ""))
        engine.setTurnHeldElsewhere(true)
        for text in ["one", "two"] {
            engine.draft = text
            XCTAssertTrue(engine.sendDraft())
        }
        await factory.finishAllForQuit()
        let text = try await pool.read { try QueuedDraftQueries.text($0, key: key.description) }
        XCTAssertEqual(text, "one\ntwo")
    }

    /// A context deleted with no engine loaded (after a relaunch) leaves no unsent text behind.
    func testADeletedContextWithNoEngineClearsItsRows() async throws {
        let key = EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: 7)
        try await pool.write { try QueuedDraftQueries.save($0, key: key.description, text: "unsent", at: Date()) }
        let mirror = DatabaseDraftMirror()
        let factory = EmbeddedChatEngineFactory(draftMirror: mirror)
        factory.chatWrites = .fake(pool)
        factory.dbPool = pool
        factory.center.dropContext(type: "idea", id: "1")
        await mirror.writesSettled()
        let text = try await pool.read { try QueuedDraftQueries.text($0, key: key.description) }
        XCTAssertNil(text)
    }
}
