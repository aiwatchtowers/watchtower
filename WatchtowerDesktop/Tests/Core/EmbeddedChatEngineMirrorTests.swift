import ChatWire
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The unsent texts of a chat (the turn not started yet, then what waits) survive a quit, a crash and a let-go engine
/// through the draft mirror, in order and never twice.
@MainActor
final class EmbeddedChatEngineMirrorTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!
    private var mirror: RecordingMirror!
    private var clock = ChatTestClock()
    private var allowsSend = true
    private var ended = 0
    private let lockLost = ChatSessionError(turnID: nil, code: .internalError, message: "busy", retryable: true,
                                            reason: "conversation_busy")

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        conversationID = try pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
        ai = ScriptedAIService()
        mirror = RecordingMirror()
        clock = ChatTestClock(now: Date())
        allowsSend = true
        ended = 0
    }

    override func tearDown() {
        ai.releasePersistStart()
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    private func key(_ contextID: String = "1") -> EmbeddedChatKey {
        EmbeddedChatKey(contextType: "idea", contextID: contextID, conversationID: conversationID)
    }

    private func spec(_ contextID: String = "1", follower: Bool = false) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: key(contextID), persistence: .database(conversationID: conversationID), toolAccess: .draftOnly,
            ownerInstructions: false, systemPrompt: { "SYSTEM" }, compose: follower ? "idea" : nil,
            willSend: { [weak self] _ in self?.allowsSend ?? false }, emptyHint: "", filesNeedText: false, quotes: true)
    }

    private func makeEngine(_ spec: ChatSurfaceSpec, gate: EmbeddedStreamGate) -> EmbeddedChatEngine {
        let clock = self.clock
        let engine = EmbeddedChatEngine(
            spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID), aiService: ai,
            gate: gate, draftMirror: mirror, localOnly: { .off }, clock: { clock.now })
        engine.onTurnFinished = { [weak self] _ in self?.ended += 1 }
        return engine
    }

    /// A new process's engine, or the first one: it reads the same mirror.
    private func makeEngine(gate: EmbeddedStreamGate? = nil, follower: Bool = false) -> EmbeddedChatEngine {
        makeEngine(spec(follower: follower), gate: gate ?? EmbeddedStreamGate(limit: 3))
    }

    private func makeCenter() -> EmbeddedChatCenter {
        let clock = self.clock, build = makeEngine(_:gate:)
        return EmbeddedChatCenter(idleTTL: 300, clock: { clock.now }, makeEngine: { spec, gate in build(spec, gate) })
    }

    @discardableResult
    private func press(_ text: String, in engine: EmbeddedChatEngine) -> Bool {
        engine.draft = text
        return engine.sendDraft()
    }

    /// "one" streams on `engine`, and "two" and "three" wait.
    private func fill(_ engine: EmbeddedChatEngine) async {
        press("one", in: engine)
        await engine.started()
        XCTAssertTrue(engine.isStreaming)
        press("two", in: engine)
        press("three", in: engine)
    }

    /// The running turn's reply ends whole; returns once its end was settled and the next turn, if any, started.
    private func completeReply(of engine: EmbeddedChatEngine) async {
        guard engine.isStreaming else { return XCTFail("no turn runs") }
        let done = ended
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        await waitForCondition { self.ended > done }
        await engine.started()
    }

    private func stop(_ engine: EmbeddedChatEngine) async {
        engine.stop()
        await engine.finished()
    }

    // MARK: - Every change

    func testStartedKeepsOnlyTheWaitingTextsInTheMirror() async {
        let engine = makeEngine()
        press("one", in: engine)
        XCTAssertEqual(mirror.text(key()), "one", "not started yet: a crash now would lose it")
        press("two", in: engine)
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
        await engine.started()
        XCTAssertEqual(mirror.text(key()), "two", "its row is stored: it must not come back")
        press("three", in: engine)
        XCTAssertEqual(mirror.text(key()), "two\nthree")

        await completeReply(of: engine)
        XCTAssertEqual(mirror.text(key()), "three")
        await completeReply(of: engine)
        XCTAssertNil(mirror.text(key()))
        XCTAssertEqual(mirror.writes, ["one", "one\ntwo", "two", "two\nthree", "three", nil],
                       "the head's text never leaves the mirror before it started")
        await stop(engine)
    }

    func testRemoveUpdatesTheMirror() async throws {
        let engine = makeEngine()
        await fill(engine)
        XCTAssertEqual(mirror.text(key()), "two\nthree")
        engine.removeWaiting(id: try XCTUnwrap(engine.waiting.first).id)
        XCTAssertEqual(mirror.text(key()), "three")
        engine.removeWaiting(id: try XCTUnwrap(engine.waiting.first).id)
        XCTAssertNil(mirror.text(key()))
        await stop(engine)
    }

    func testEditingAWaitingMessageUpdatesTheMirror() async throws {
        let engine = makeEngine()
        await fill(engine)
        engine.editWaiting(id: try XCTUnwrap(engine.waiting.first).id)
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(mirror.text(key()), "three", "an ordinary draft again")
        await stop(engine)
    }

    func testStopClearsTheMirror() async {
        let engine = makeEngine()
        await fill(engine)
        await stop(engine)
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertNil(mirror.text(key()), "in the composer: a restart must not bring them twice")
    }

    func testAFailedTurnClearsTheMirror() async {
        let engine = makeEngine()
        await fill(engine)
        ai.finish(throwing: ChatWriteError(sentence: "gone"))
        await waitForCondition { self.ended == 1 }
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertNil(mirror.text(key()))
    }

    func testARefusedHeadClearsTheMirror() async {
        let engine = makeEngine()
        await fill(engine)
        allowsSend = false
        await completeReply(of: engine)
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertNil(mirror.text(key()))
    }

    func testAHeadThatCannotBeSavedClearsTheMirror() async {
        let engine = makeEngine()
        await fill(engine)
        ai.persistStartError = ChatWriteError(sentence: "disk full")
        await completeReply(of: engine)
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertNil(mirror.text(key()))
    }

    /// The head lost the turn lock and stays first: its text stays first in the mirror too.
    func testAHeadKeptAfterALostLockStaysInTheMirror() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        press("two", in: engine)
        ai.persistStartSessionError = lockLost
        engine.setTurnHeldElsewhere(false)
        await engine.finished()
        XCTAssertEqual(engine.waiting.map(\.typed), ["one", "two"])
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
        XCTAssertEqual(mirror.writes, ["one", "one\ntwo"])
    }

    /// A turn queued for a slot and the messages behind it: the withdrawn turn comes back, and so do they.
    func testATurnQueuedForASlotLeadsTheWaitingTexts() {
        let gate = EmbeddedStreamGate(limit: 1)
        XCTAssertTrue(gate.tryAcquire(UUID()))
        let engine = makeEngine(gate: gate)
        press("one", in: engine)
        press("two", in: engine)
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
        engine.cancelQueued()
        XCTAssertEqual(engine.draft, "one\ntwo")
        XCTAssertNil(mirror.text(key()))
    }

    // MARK: - Another key

    func testRekeyMovesTheQueuedTexts() async {
        let center = makeCenter()
        let engine = center.engine(for: spec("1"))
        await fill(engine)
        XCTAssertTrue(center.adopt(spec("2")) === engine)
        XCTAssertNil(mirror.text(key("1")))
        XCTAssertEqual(mirror.text(key("2")), "two\nthree")
        await completeReply(of: engine)
        XCTAssertEqual(mirror.text(key("2")), "three")
        XCTAssertNil(mirror.text(key("1")))
        await stop(engine)
    }

    /// A merge moved a row the engine's clear had not reached yet: the new key is cleared too.
    func testRekeyWithNothingUnsentClearsAMovedRow() {
        let center = makeCenter()
        _ = center.engine(for: spec("1"))
        mirror.save("sent long ago", for: key("2"))
        XCTAssertNotNil(center.adopt(spec("2")))
        XCTAssertNil(mirror.text(key("2")))
    }

    // MARK: - Texts one write cannot carry

    /// Only the leading whole messages that fit are saved; the queue keeps them all.
    func testOnlyTheLeadingTextsThatFitAreSaved() async {
        let engine = makeEngine()
        await fill(engine)
        // Each fits alone; the quotes are counted as escaped.
        let half = String(repeating: "\"", count: EmbeddedDraftLimit.encodedBytes / 4)
        press(half, in: engine)
        XCTAssertEqual(mirror.text(key()), "two\nthree\n" + half)
        press(half, in: engine)
        press("last", in: engine)
        XCTAssertEqual(mirror.text(key()), "two\nthree\n" + half, "not a cut message, nor one after the gap")
        XCTAssertEqual(engine.waiting.map(\.typed), ["two", "three", half, half, "last"])
        await stop(engine)
    }

    func testAFirstTextThatDoesNotFitSavesNothing() async {
        let engine = makeEngine()
        press("one", in: engine)
        await engine.started()
        press(String(repeating: "a", count: EmbeddedDraftLimit.encodedBytes), in: engine)
        press("two", in: engine)
        XCTAssertNil(mirror.text(key()))
        XCTAssertEqual(engine.waiting.count, 2)
        await stop(engine)
    }

    // MARK: - Quit and restart

    func testQuitKeepsTheMirror() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        await fill(engine)
        await center.finishAllAsPartialForQuit()
        XCTAssertEqual(ai.calls.count, 1, "nothing starts any more")
        XCTAssertEqual(mirror.text(key()), "two\nthree")
        XCTAssertEqual(engine.messages.last?.message.status, "partial")
    }

    /// The turn queued for a slot is withdrawn by the quit: it stays ahead of what waits behind it.
    func testQuitKeepsATurnQueuedForASlotFirst() async {
        let gate = EmbeddedStreamGate(limit: 1)
        XCTAssertTrue(gate.tryAcquire(UUID()))
        let engine = makeEngine(gate: gate)
        press("one", in: engine)
        press("two", in: engine)
        engine.abandonQueuedForQuit()
        engine.finishAsPartial()
        await engine.finished()
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
        XCTAssertEqual(ai.calls.count, 0)
    }

    /// The quit comes while the head starts, and then the head loses the turn lock: nothing was stored, all comes back.
    func testQuitWhileAHeadThatLosesTheLockStarts() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        press("two", in: engine)
        ai.persistStartSessionError = lockLost
        ai.holdPersistStart()
        engine.setTurnHeldElsewhere(false)
        XCTAssertTrue(engine.isStarting)
        engine.abandonQueuedForQuit()
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"], "the head is no waiting message of an app that ends")
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
        engine.setTurnHeldElsewhere(false)
        XCTAssertEqual(ai.calls.count, 1, "nothing drains")
        XCTAssertEqual(makeEngine(follower: true).draft, "one\ntwo")
    }

    /// The quit comes while the head starts, and its rows land all the same: only the rest comes back.
    func testQuitWhileAHeadThatIsStoredStarts() async {
        let engine = makeEngine()
        await fill(engine)
        ai.holdPersistStart()
        let done = ended
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        await waitForCondition { self.ended > done && engine.isStarting }
        XCTAssertEqual(mirror.text(key()), "two\nthree")
        engine.abandonQueuedForQuit()
        engine.finishAsPartial()
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(engine.messages.filter(\.message.isUser).map(\.message.text), ["one", "two"])
        XCTAssertEqual(mirror.text(key()), "three")
    }

    /// The process was killed while a turn ran: a new one puts every waiting text into the composer, once, and sends
    /// nothing by itself. Quotes come back as text; files do not.
    func testARestartRestoresTheQueuedTexts() async {
        let killed = makeEngine()
        await fill(killed)
        killed.addQuote("a passage")
        press("four", in: killed)
        let quoted = killed.waiting.last?.text ?? ""
        XCTAssertTrue(quoted.contains("a passage"))

        let engine = makeEngine()
        XCTAssertEqual(engine.draft, "two\nthree\n" + quoted, "the stored \"one\" does not come back")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(engine.quotes, [])
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertEqual(makeEngine().draft, "", "not twice")
        killed.abandonQueuedForQuit()
        killed.finishAsPartial()
        await killed.finished()
    }

    // MARK: - Closing

    func testAClosedChatWithAQueueIsNotSwept() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        center.markShown(engine.spec.key)
        await fill(engine)
        center.markHidden(engine.spec.key)
        clock.now += 3600
        center.sweep()
        XCTAssertTrue(center.engine(for: spec()) === engine)
        XCTAssertEqual(engine.waiting.map(\.typed), ["two", "three"], "reopened, the queue is there")

        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.count, 2, "no view is needed: the next message goes")
        center.sweep()
        XCTAssertTrue(center.loaded(key()) === engine)
        await completeReply(of: engine)
        await completeReply(of: engine)
        center.sweep()
        XCTAssertNil(center.loaded(key()), "swept once nothing is left")
        XCTAssertNil(mirror.text(key()))
    }

    /// Closed while another process holds the turn: the engine stays, idle, and the next look sends the message.
    func testAClosedChatBehindAHeldTurnWaitsForTheNextLook() async {
        let center = makeCenter()
        let engine = center.engine(for: spec(follower: true))
        center.markShown(engine.spec.key)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        center.markHidden(engine.spec.key)
        clock.now += 3600
        center.sweep()
        XCTAssertTrue(center.loaded(key()) === engine)
        XCTAssertEqual(ai.calls.count, 0)
        XCTAssertEqual(mirror.text(key()), "one")

        engine.setTurnHeldElsewhere(false)
        await engine.started()
        XCTAssertEqual(ai.calls.count, 1)
        await stop(engine)
    }

    func testAReleasedChatKeepsItsQueuedTexts() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        await fill(engine)
        center.release(key())
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
        let reopened = center.engine(for: spec())
        XCTAssertFalse(reopened === engine)
        XCTAssertEqual(reopened.draft, "two\nthree")
        XCTAssertNil(mirror.text(key()))
    }

    /// Released while a turn starts: it is stored, so only the rest comes back.
    func testAReleaseWhileATurnIsStoredKeepsOnlyTheRest() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        ai.holdPersistStart()
        press("one", in: engine)
        press("two", in: engine)
        center.release(key())
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(engine.messages.filter(\.message.isUser).map(\.message.text), ["one"])
        XCTAssertEqual(mirror.text(key()), "two")
    }

    /// Released while a turn starts, and that turn is refused: it comes back too, first.
    func testAReleaseWhileATurnIsRefusedKeepsAll() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        ai.persistStartError = ChatWriteError(sentence: "disk full")
        ai.holdPersistStart()
        press("one", in: engine)
        press("two", in: engine)
        center.release(key())
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(mirror.text(key()), "one\ntwo")
    }

    /// The chat's subject was deleted: nothing is kept for a chat that never opens again.
    func testADroppedContextClearsTheMirror() async {
        let center = makeCenter()
        let engine = center.engine(for: spec())
        await fill(engine)
        center.dropContext(type: "idea", id: "1")
        await engine.finished()
        XCTAssertNil(mirror.text(key()))
    }
}

/// An in-memory mirror that keeps the order of its writes (nil: a clear).
@MainActor
private final class RecordingMirror: EmbeddedDraftMirror {
    private var drafts: [EmbeddedChatKey: String] = [:]
    private(set) var writes: [String?] = []

    func text(_ key: EmbeddedChatKey) -> String? { drafts[key] }

    func save(_ text: String, for key: EmbeddedChatKey) {
        drafts[key] = text
        writes.append(text)
    }

    func clear(for key: EmbeddedChatKey) {
        drafts[key] = nil
        writes.append(nil)
    }

    func restore(for key: EmbeddedChatKey) -> String? { drafts[key] }
}
