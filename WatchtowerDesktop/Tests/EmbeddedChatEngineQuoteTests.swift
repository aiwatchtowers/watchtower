import ChatWire
import GRDB
import WatchtowerChatText
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// Quote-reply in the Watchman goal chat (#3014 C1): the engine holds the composer's quotes, folds them into the
/// turn text with `ChatQuoteReply.compose`, and clears them only once the turn started.
@MainActor
final class EmbeddedChatEngineQuoteTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        conversationID = try pool.write { db in
            try TestDatabase.insertChatConversation(db, contextType: WatchmanChatSurface.contextType)
        }
        ai = ScriptedAIService()
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    private func makeEngine() -> EmbeddedChatEngine {
        let spec = WatchmanChatSurface.spec(target: 1, conversationID: conversationID, tools: false) {}
        return EmbeddedChatEngine(spec: spec,
                                  store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                  aiService: ai, gate: EmbeddedStreamGate(limit: 3))
    }

    func testSendComposesQuotes() async throws {
        let engine = makeEngine()
        engine.addQuote("the plan has two phases")
        engine.addQuote("  ")
        XCTAssertEqual(engine.quotes.count, 1, "a blank passage is no quote")
        engine.editQuoteComment(id: engine.quotes[0].id, comment: "why two?")
        let expected = try XCTUnwrap(ChatQuoteReply.compose(quotes: engine.quotes, typed: "explain"))
        engine.draft = "explain"
        XCTAssertTrue(engine.sendDraft())
        await engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.ownerText, expected)
        XCTAssertTrue(expected.contains("the plan has two phases") && expected.contains("explain"))
        XCTAssertTrue(engine.quotes.isEmpty, "a started turn took the quotes")
        ai.finish()
        await engine.finished()
    }

    /// A refused send (host gone): the quotes stay, and the typed text comes back without them folded in.
    func testRefusedSendKeepsQuotes() async throws {
        let engine = makeEngine()
        engine.addQuote("the plan has two phases")
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "host gone",
                                                       retryable: false, reason: nil)
        engine.draft = "explain"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertEqual(engine.quotes.map(\.quote), ["the plan has two phases"])
        XCTAssertEqual(engine.draft, "explain", "the typed words only; the quote is still in the batch")
    }

    func testQuotesOnlySendGoes() async throws {
        let engine = makeEngine()
        engine.addQuote("the plan has two phases")
        XCTAssertTrue(engine.sendDraft(), "quotes with no typed text still send")
        await engine.started()
        let text = try XCTUnwrap(ai.calls.last?.persist?.ownerText)
        XCTAssertTrue(text.contains("the plan has two phases"))
        XCTAssertTrue(engine.quotes.isEmpty)
        ai.finish()
        await engine.finished()
    }

    func testRemoveQuote() {
        let engine = makeEngine()
        engine.addQuote("one")
        engine.addQuote("two")
        engine.removeQuote(id: engine.quotes[0].id)
        XCTAssertEqual(engine.quotes.map(\.quote), ["two"])
    }

    func testBothWatchmanChatsTakeQuotes() {
        XCTAssertTrue(WatchmanChatSurface.spec(target: 1, conversationID: 5, tools: false) {}.quotes)
        XCTAssertTrue(OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5).quotes)
    }
}
