import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

@MainActor
final class EmbeddedChatCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var ai: ScriptedAIService!
    private var clock = ChatTestClock()
    private var center: EmbeddedChatCenter!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        ai = ScriptedAIService()
        clock = ChatTestClock(now: Date())
        let pool = try XCTUnwrap(self.pool), ai = try XCTUnwrap(self.ai), clock = self.clock
        center = EmbeddedChatCenter(idleTTL: 300, clock: { clock.now }, makeEngine: { spec, gate in
            let store: EmbeddedChatStore = spec.key.conversationID.map {
                DatabaseEmbeddedChatStore(dbPool: pool, conversationID: $0)
            } ?? MemoryEmbeddedChatStore()
            return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: gate) { clock.now }
        })
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    private func trackSpec(_ trackID: Int = 1) throws -> ChatSurfaceSpec {
        let conv = try pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "track") }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "track", contextID: String(trackID), conversationID: conv),
            persistence: .database(conversationID: conv), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "S" }, emptyHint: "")
    }

    /// A key whose engine is gone (released, or moved by `adopt`) keeps no
    /// hide clock: hiding a view of it never reads the clock (board #2383).
    func testHidingAKeyWithNoEngineKeepsNoClock() throws {
        let spec = try trackSpec()
        var reads = 0
        let pool = try XCTUnwrap(self.pool), ai = try XCTUnwrap(self.ai)
        let counted = EmbeddedChatCenter(idleTTL: 300, clock: { reads += 1; return Date() }, makeEngine: { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        })
        _ = counted.engine(for: spec)
        counted.markShown(spec.key)
        counted.release(spec.key)
        reads = 0
        counted.markHidden(spec.key)
        XCTAssertEqual(reads, 0, "no clock for a key with no engine")

        _ = counted.engine(for: spec)
        counted.markShown(spec.key)
        reads = 0
        counted.markHidden(spec.key)
        XCTAssertEqual(reads, 1, "a held engine's hide is timed")
    }

    func testTheSameKeyGivesTheSameEngine() throws {
        let spec = try trackSpec()
        let first = center.engine(for: spec)
        XCTAssertTrue(first === center.engine(for: spec))
        XCTAssertEqual(center.count, 1)
    }

    /// review-rules "Lifecycle & state": start → navigate away → return.
    func testAStreamSurvivesTheViewGoingAwayAndComingBack() async throws {
        let spec = try trackSpec()
        center.markShown(spec.key)
        let engine = center.engine(for: spec)
        engine.send("What changed?")
        await engine.finished()
        center.markHidden(spec.key)
        clock.advance(3600)
        center.sweep()
        XCTAssertTrue(center.loaded(spec.key) === engine, "a busy engine is never released")

        ai.emit(.text("Two things."))
        ai.finish()
        center.markShown(spec.key)
        let back = center.engine(for: spec)
        XCTAssertTrue(back === engine)
        expectTrue(await waitForCondition { !back.isStreaming })
        XCTAssertEqual(back.messages.last?.message.text, "Two things.")
    }

    func testSweepReleasesOnlyIdleHiddenEnginesPastTheTTL() throws {
        let hidden = try trackSpec(1), shown = try trackSpec(2), recent = try trackSpec(3)
        _ = center.engine(for: hidden)
        _ = center.engine(for: shown)
        center.markShown(shown.key)
        clock.advance(301)
        _ = center.engine(for: recent)
        center.sweep()
        XCTAssertNil(center.loaded(hidden.key))
        XCTAssertNotNil(center.loaded(shown.key), "a shown engine stays")
        XCTAssertNotNil(center.loaded(recent.key), "hidden for less than the TTL")
    }

    /// Unsent pills live in the tray's memory only: a hidden engine holding files outlives the TTL; once they go,
    /// the next sweep releases it (#3001).
    func testSweepKeepsAnEngineHoldingFiles() throws {
        let spec = try trackSpec()
        let tray = HeldFilesTray()
        center.engine(for: spec).attachmentTray = tray
        clock.advance(301)
        center.sweep()
        XCTAssertNotNil(center.loaded(spec.key), "the pills stay")
        tray.sendableIDs = []
        center.sweep()
        XCTAssertNil(center.loaded(spec.key))
    }

    /// Text in the field lives in the engine only (a queue that came back sits there): it outlives the TTL.
    func testSweepKeepsAnEngineWithTextInItsField() throws {
        let spec = try trackSpec()
        center.engine(for: spec).draft = "two\nthree"
        clock.advance(301)
        center.sweep()
        XCTAssertEqual(center.loaded(spec.key)?.draft, "two\nthree")
        center.engine(for: spec).draft = " \n"
        center.sweep()
        XCTAssertNil(center.loaded(spec.key), "a blank field holds nothing")
    }

    func testTwoViewsShowingOneEngineKeepItUntilBothHide() throws {
        let spec = try trackSpec()
        _ = center.engine(for: spec)
        center.markShown(spec.key)
        center.markShown(spec.key)
        center.markHidden(spec.key)
        clock.advance(1000)
        center.sweep()
        XCTAssertNotNil(center.loaded(spec.key))
    }

    /// After a relaunch no engine holds a deleted chat's unsent text: it is cleared by key.
    func testADeletedChatWithNoEngineLosesItsUnsentText() {
        let mirror = MemoryDraftMirror()
        let key = EmbeddedChatKey(contextType: "track", contextID: "1", conversationID: 10)
        let sibling = EmbeddedChatKey(contextType: "track", contextID: "1", conversationID: 11)
        mirror.save("gone", for: key)
        mirror.save("kept", for: sibling)
        let center = EmbeddedChatCenter(draftMirror: mirror) { spec, gate in
            EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(), gate: gate)
        }
        center.drop(key)
        XCTAssertNil(mirror.restore(for: key))
        XCTAssertEqual(mirror.restore(for: sibling), "kept")
    }

    func testDropContextStopsQuietly() async throws {
        let spec = try trackSpec(9)
        let engine = center.engine(for: spec)
        engine.send("q")
        await engine.finished()
        let conv = try XCTUnwrap(spec.key.conversationID)
        try await pool.write { db in try ChatConversationQueries.delete(db, id: conv) }
        center.dropContext(type: "track", id: "9")
        await engine.finished()
        XCTAssertNil(center.loaded(spec.key))
        XCTAssertFalse(engine.isBusy)
        XCTAssertNil(engine.bannerError)
        XCTAssertEqual(center.gate.active.count, 0)
    }

    /// One deleted conversation of a context (a code question) stops
    /// quietly; another conversation of the same context keeps running.
    func testDropStopsOneConversationQuietlyAndSparesItsSibling() async throws {
        let deleted = try trackSpec(4)
        let sibling = try trackSpec(4)
        let engine = center.engine(for: deleted)
        engine.send("q")
        await engine.finished()
        let other = center.engine(for: sibling)
        let conv = try XCTUnwrap(deleted.key.conversationID)
        try await pool.write { db in try ChatConversationQueries.delete(db, id: conv) }
        center.drop(deleted.key)
        await engine.finished()
        XCTAssertNil(center.loaded(deleted.key))
        XCTAssertFalse(engine.isBusy)
        XCTAssertNil(engine.bannerError, "quiet: the conversation is gone")
        XCTAssertTrue(center.loaded(sibling.key) === other)
    }

    func testReleaseDropsAMemoryChat() {
        let key = EmbeddedChatKey(contextType: "setup", contextID: "calendar", conversationID: nil)
        let spec = ChatSurfaceSpec(key: key, persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false,
                                   systemPrompt: { "S" }, emptyHint: "")
        _ = center.engine(for: spec)
        center.release(key)
        XCTAssertNil(center.loaded(key))
    }

    func testFinishAllAsPartialKeepsRunningText() async throws {
        let spec = try trackSpec()
        let engine = center.engine(for: spec)
        engine.send("q")
        await engine.finished()
        ai.emit(.text("streamed"))
        expectTrue(await waitForCondition { engine.liveTurn?.fullText == "streamed" })
        await center.finishAllAsPartialForQuit()
        XCTAssertFalse(engine.isStreaming)
        XCTAssertEqual(engine.messages.last?.message.status, "partial")
        XCTAssertEqual(engine.messages.last?.message.text, "streamed")
    }
}

/// `XCTAssertTrue` for an awaited verdict — XCTest's autoclosures cannot await.
@MainActor
private func expectTrue(_ verdict: Bool, _ message: String = "", file: StaticString = #filePath, line: UInt = #line) {
    XCTAssertTrue(verdict, message, file: file, line: line)
}

@MainActor
final class EmbeddedChatCenterSpecTests: XCTestCase {
    private func spec(_ id: String, hint: String) -> ChatSurfaceSpec {
        ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "track", contextID: id, conversationID: nil),
                        persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
                        turnPrompt: { "\(hint): \($0.text)" }, emptyHint: hint)
    }

    private func center(ai: ScriptedAIService) -> EmbeddedChatCenter {
        EmbeddedChatCenter { spec, gate in
            EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ai, gate: gate)
        }
    }

    /// A surface asking again gets the same engine with its fresh closures —
    /// never the first screen's snapshot.
    func testAskingAgainRefreshesTheSpec() async {
        let ai = ScriptedAIService()
        let center = center(ai: ai)
        let first = center.engine(for: spec("1", hint: "old"))
        let again = center.engine(for: spec("1", hint: "new"))
        XCTAssertTrue(first === again)
        again.send("q")
        await again.finished()
        XCTAssertEqual(ai.calls.first?.prompt, "new: q", "the latest spec's closures build the turn")
    }

    func testDropContextSparesOtherContexts() {
        let center = center(ai: ScriptedAIService())
        _ = center.engine(for: spec("1", hint: ""))
        _ = center.engine(for: spec("2", hint: ""))
        center.dropContext(type: "track", id: "1")
        XCTAssertEqual(center.count, 1)
        XCTAssertNotNil(center.loaded(spec("2", hint: "").key))
    }

    func testSweepKeepsAnEngineHoldingFollowUps() async {
        let ai = ScriptedAIService()
        let center = EmbeddedChatCenter(idleTTL: 0) { spec, gate in
            EmbeddedChatEngine(spec: spec, store: MemoryEmbeddedChatStore(), aiService: ai, gate: gate)
        }
        let key = spec("1", hint: "").key
        let engine = center.engine(for: spec("1", hint: ""))
        engine.send("q")
        await engine.finished()
        engine.sendFollowUp(prompt: "Action applied.")
        await engine.finished()
        engine.stop()
        await engine.finished()
        center.sweep(now: Date().addingTimeInterval(3600))
        XCTAssertNotNil(center.loaded(key), "its follow-up still has to reach the assistant")
    }
}

/// A tray holding one attached file.
@MainActor
private final class HeldFilesTray: EmbeddedAttachmentTray {
    var sendableIDs: [Int64] = [7]
    var isBusy = false
    func turnStarted(_ sent: [Int64]) {}
    func filesExpired(_ sent: [Int64]) {}
    func setAside(_ ids: [Int64]) {}
    func takeBack(_ ids: [Int64], behind sent: [Int64]) {}
    func discardAside(_ ids: [Int64]) {}
}
