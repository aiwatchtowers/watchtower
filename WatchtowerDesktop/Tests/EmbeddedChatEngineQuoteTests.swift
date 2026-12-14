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

    private func makeEngine(gate: EmbeddedStreamGate? = nil,
                            mirror: EmbeddedDraftMirror? = nil) -> EmbeddedChatEngine {
        EmbeddedChatEngine(spec: spec(), store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                           aiService: ai, gate: gate ?? EmbeddedStreamGate(limit: 3), draftMirror: mirror)
    }

    private func spec() -> ChatSurfaceSpec {
        WatchmanChatSurface.spec(target: 1, conversationID: conversationID, tools: false) {}
    }

    /// A gate whose only slot another chat holds: the next send waits in the queue.
    private func fullGate() -> EmbeddedStreamGate {
        let gate = EmbeddedStreamGate(limit: 1)
        XCTAssertTrue(gate.tryAcquire(UUID()))
        return gate
    }

    private final class FakeMirror: EmbeddedDraftMirror {
        var texts: [EmbeddedChatKey: String] = [:]
        func save(_ text: String, for key: EmbeddedChatKey) { texts[key] = text }
        func clear(for key: EmbeddedChatKey) { texts[key] = nil }
        func restore(for key: EmbeddedChatKey) -> String? { texts[key] }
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

    /// Cancelling a queued quoted send: the draft gets the typed words only, the quotes stay in the batch.
    func testCancelQueuedKeepsQuotesAndGivesBackTypedText() {
        let engine = makeEngine(gate: fullGate())
        engine.addQuote("the plan has two phases")
        engine.draft = "explain"
        XCTAssertTrue(engine.sendDraft())
        XCTAssertTrue(engine.isQueued)
        engine.cancelQueued()
        XCTAssertEqual(engine.draft, "explain")
        XCTAssertEqual(engine.quotes.map(\.quote), ["the plan has two phases"])
    }

    /// A restart while queued: the mirror holds the composed text (quote markup included), because the in-memory
    /// batch does not survive a restart. The opposite of cancel, which keeps the batch alive.
    func testQueuedQuotedMessageMirrorsComposedText() throws {
        let mirror = FakeMirror()
        let engine = makeEngine(gate: fullGate(), mirror: mirror)
        engine.addQuote("the plan has two phases")
        engine.draft = "explain"
        let composed = try XCTUnwrap(ChatQuoteReply.compose(quotes: engine.quotes, typed: "explain"))
        XCTAssertTrue(engine.sendDraft())
        XCTAssertEqual(mirror.texts[spec().key], composed)
        let restarted = makeEngine(mirror: mirror)
        XCTAssertEqual(restarted.draft, composed)
        XCTAssertTrue(restarted.quotes.isEmpty)
    }

    /// A quote added while the turn starts is not the turn's: it stays for the next message.
    func testQuoteAddedWhileStartingStays() async {
        let engine = makeEngine()
        engine.addQuote("first")
        engine.draft = "explain"
        XCTAssertTrue(engine.sendDraft())
        engine.addQuote("late")
        await engine.started()
        XCTAssertEqual(engine.quotes.map(\.quote), ["late"])
        ai.finish()
        await engine.finished()
    }

    /// While a send waits in the queue its quotes are read-only (the queued text already carries them).
    func testQueuedSendQuotesAreReadOnly() {
        let engine = makeEngine(gate: fullGate())
        engine.addQuote("first")
        engine.draft = "explain"
        XCTAssertTrue(engine.sendDraft())
        let queuedID = engine.quotes[0].id
        engine.removeQuote(id: queuedID)
        engine.editQuoteComment(id: queuedID, comment: "changed")
        XCTAssertEqual(engine.quotes.map(\.comment), [""], "the queued quote is neither removed nor edited")
        engine.addQuote("next")
        XCTAssertEqual(engine.visibleQuotes.map(\.quote), ["next"], "the composer shows only what the next send takes")
        let nextID = engine.quotes.last?.id ?? UUID()
        engine.removeQuote(id: nextID)
        XCTAssertEqual(engine.quotes.map(\.quote), ["first"])
        engine.cancelQueued()
        engine.removeQuote(id: queuedID)
        XCTAssertTrue(engine.quotes.isEmpty, "after the cancel the quote is the owner's again")
    }

    /// The idle sweep keeps an engine whose batch holds quotes (memory only, like files).
    func testSweepKeepsEngineHoldingQuotes() {
        var now = Date(timeIntervalSince1970: 1_000)
        let service: ScriptedAIService = ai
        let center = EmbeddedChatCenter(idleTTL: 300, clock: { now }, makeEngine: { spec, gate in
            EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: service, gate: gate)
        })
        let engine = center.engine(for: spec())
        engine.addQuote("keep me")
        now = now.addingTimeInterval(1_000)
        center.sweep()
        XCTAssertNotNil(center.loaded(spec().key), "an engine with unsent quotes is not evicted")
        engine.removeQuote(id: engine.quotes.first?.id ?? UUID())
        center.sweep()
        XCTAssertNil(center.loaded(spec().key), "an idle engine without quotes still goes")
    }
}
