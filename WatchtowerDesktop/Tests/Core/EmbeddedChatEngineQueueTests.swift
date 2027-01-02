import ChatWire
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// A composer message sent while a turn runs waits in the engine and goes when that turn ends; whatever cannot go comes
/// back to the composer, in order.
@MainActor
final class EmbeddedChatEngineQueueTests: XCTestCase {
    private struct Failure: LocalizedError { var errorDescription: String? { "disk full" } }

    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!
    private var tray: QueueTray!
    private var allowsSend = true
    private var willSendTexts: [String] = []
    private var outcomes: [String] = []
    /// While true, `postTurn` waits: the reply streamed to its end and the turn is finishing.
    private var holdsPostTurn = false
    /// While true, the surface holds its turns (`ChatSurfaceSpec.holdsTurns`).
    private var holdsTurns = false

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        conversationID = try pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "idea") }
        ai = ScriptedAIService()
        tray = QueueTray()
        allowsSend = true
        willSendTexts = []
        outcomes = []
        holdsPostTurn = false
        holdsTurns = false
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    private func makeEngine(
        gate: EmbeddedStreamGate? = nil,
        mirror: EmbeddedDraftMirror? = nil,
        branches: Bool = false,
        follower: Bool = false
    ) -> EmbeddedChatEngine {
        let id = conversationID
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: id),
            persistence: .database(conversationID: id), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "SYSTEM" }, compose: branches || follower ? "idea" : nil,
            postTurn: { [weak self] input in
                await untilTurn { self?.holdsPostTurn != true }
                return ChatPostTurnResult.identity(input)
            },
            willSend: { [weak self] text in
                guard let self else { return false }
                willSendTexts.append(text)
                return allowsSend
            },
            holdsTurns: { [weak self] in self?.holdsTurns ?? false },
            emptyHint: "", filesNeedText: false, quotes: true, branches: branches)
        let clock = ChatTestClock(now: Date())
        let engine = EmbeddedChatEngine(
            spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: id), aiService: ai,
            gate: gate ?? EmbeddedStreamGate(limit: 3), draftMirror: mirror, localOnly: { .off }, clock: { clock.now })
        engine.attachmentTray = tray
        engine.onTurnFinished = { [weak self] outcome in
            guard let self else { return }
            switch outcome {
            case .completed: outcomes.append("completed")
            case .stopped: outcomes.append("stopped")
            case .failed: outcomes.append("failed")
            case .notStarted: outcomes.append("notStarted")
            }
        }
        return engine
    }

    /// Types `text` and presses Send.
    @discardableResult
    private func press(_ text: String, in engine: EmbeddedChatEngine) -> Bool {
        engine.draft = text
        return engine.sendDraft()
    }

    /// An engine whose turn "one" streams.
    private func running(
        gate: EmbeddedStreamGate? = nil, mirror: EmbeddedDraftMirror? = nil
    ) async -> EmbeddedChatEngine {
        let engine = makeEngine(gate: gate, mirror: mirror)
        press("one", in: engine)
        await engine.started()
        XCTAssertTrue(engine.isStreaming)
        return engine
    }

    /// The running turn's reply ends whole; returns once its end was settled.
    private func completeReply(of engine: EmbeddedChatEngine) async {
        guard engine.isStreaming else { return XCTFail("no turn runs") }
        let done = outcomes.count
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        await waitForCondition { self.outcomes.count > done }
        await engine.started()
    }

    private func idle(_ engine: EmbeddedChatEngine) async {
        await waitForCondition { !engine.isBusy }
    }

    /// A turn's own words, without the replayed history.
    private var turns: [String] {
        ai.calls.map { call in
            guard let end = call.prompt.range(of: EmbeddedChatReplay.footer + "\n\n") else { return call.prompt }
            return String(call.prompt[end.upperBound...])
        }
    }

    // MARK: - Sending

    func testSendsDuringATurnGoOneByOneInOrder() async throws {
        let engine = await running()
        XCTAssertTrue(press("two", in: engine))
        XCTAssertTrue(press("three", in: engine))
        XCTAssertEqual(engine.waiting.map(\.typed), ["two", "three"])
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(engine.ownSends, 3, "each press counts as it is made")
        XCTAssertEqual(willSendTexts, ["one"], "the surface is asked when the message goes")
        XCTAssertTrue(engine.hasPendingWork)

        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "two"])
        XCTAssertEqual(engine.waiting.map(\.typed), ["three"])
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "two", "three"])
        XCTAssertEqual(engine.waiting, [])
        await completeReply(of: engine)
        await idle(engine)
        XCTAssertEqual(engine.ownSends, 3, "a turn that starts by itself is no press")
        XCTAssertEqual(willSendTexts, ["one", "two", "three"])
        XCTAssertEqual(engine.messages.filter(\.message.isUser).map(\.message.text), ["one", "two", "three"])
        XCTAssertFalse(engine.hasPendingWork)
    }

    /// Two quick presses: the second comes while the first turn is still being written.
    func testAPressWhileTheTurnStartsWaitsToo() async {
        let engine = makeEngine()
        press("one", in: engine)
        XCTAssertTrue(engine.isStarting)
        XCTAssertTrue(press("two", in: engine))
        await engine.started()
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "two"])
        engine.stop()
        await engine.finished()
    }

    func testAProgrammaticSendIsStillRefusedWhileBusy() async {
        let engine = await running()
        XCTAssertFalse(engine.send("a card's answer"))
        engine.draft = "a brief the app sends"
        XCTAssertFalse(engine.sendDraft(pressed: false, queues: false))
        XCTAssertEqual(engine.draft, "a brief the app sends")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertFalse(press("  \n", in: engine), "blank text does not wait")
        tray.isBusy = true
        XCTAssertFalse(press("two", in: engine), "a file is still attaching")
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(engine.waiting, [])
        engine.stop()
        await engine.finished()
    }

    func testTheHeadTakesTheFollowUps() async {
        let engine = await running()
        press("two", in: engine)
        press("three", in: engine)
        engine.sendFollowUp(prompt: "It was approved.")
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "It was approved.\n\ntwo"])
        engine.sendFollowUp(prompt: "It ran.")
        await completeReply(of: engine)
        XCTAssertEqual(turns.last, "It ran.\n\nthree")
        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.count, 3)
    }

    /// Nothing waits any more after the surface refused: the follow-ups still go by themselves.
    func testFollowUpsGoWhenTheSurfaceRefusesTheHead() async {
        let engine = await running()
        XCTAssertTrue(press("two", in: engine))
        engine.sendFollowUp(prompt: "It was approved.")
        allowsSend = false
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "It was approved."])
        XCTAssertEqual(engine.draft, "two")
        engine.stop()
        await engine.finished()
    }

    // MARK: - Quotes and files

    func testAQueuedMessageLeavesTheStartingTurnsQuotesAndFiles() async throws {
        let engine = makeEngine()
        engine.addQuote("first passage")
        tray.files = [1]
        press("one", in: engine)
        XCTAssertTrue(engine.isStarting)
        XCTAssertEqual(engine.visibleQuotes, [], "they belong to the turn being started")
        XCTAssertFalse(press("", in: engine), "a second press has nothing of its own to send")
        engine.addQuote("second passage")
        tray.files.append(2)
        press("two", in: engine)
        let queued = try XCTUnwrap(engine.waiting.first)
        XCTAssertEqual(queued.quotes.map(\.quote), ["second passage"])
        XCTAssertEqual(queued.attachmentIDs, [2])
        XCTAssertEqual(engine.quotes.map(\.quote), ["first passage"])
        XCTAssertEqual(tray.files, [1])

        await engine.started()
        XCTAssertEqual(engine.quotes, [])
        XCTAssertEqual(tray.files, [])
        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.map { $0.persist?.attachmentIDs ?? [] }, [[1], [2]])
        XCTAssertTrue(turns[0].contains("first passage"))
        XCTAssertFalse(turns[0].contains("second passage"))
        XCTAssertTrue(turns.last?.contains("second passage") == true)
        XCTAssertFalse(turns.last?.contains("first passage") == true)
        engine.stop()
        await engine.finished()
    }

    /// The first turn never starts: its own quotes and files lead what waited behind it.
    func testAFailedStartReturnsBothMessagesInOrder() async {
        let engine = makeEngine()
        ai.persistStartError = Failure()
        engine.addQuote("first passage")
        tray.files = [1]
        press("one", in: engine)
        engine.addQuote("second passage")
        tray.files.append(2)
        press("two", in: engine)
        engine.addQuote("third passage")
        tray.files.append(3)
        engine.draft = "three"
        await engine.started()
        XCTAssertEqual(engine.draft, "one\ntwo\nthree")
        XCTAssertEqual(engine.quotes.map(\.quote), ["first passage", "second passage", "third passage"])
        XCTAssertEqual(tray.files, [1, 2, 3])
        XCTAssertEqual(engine.waiting, [])
        XCTAssertFalse(engine.isBusy)
    }

    func testQueuedFilesGoWithTheirMessage() async {
        let engine = await running()
        tray.files = [7]
        XCTAssertTrue(press("", in: engine), "files alone make a message")
        XCTAssertEqual(engine.waiting.map(\.preview), [EmbeddedWaitingMessage.filesPreview])
        XCTAssertEqual(tray.files, [], "they left the composer")
        tray.files = [8]
        press("three", in: engine)
        tray.files = [9]
        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [7])
        XCTAssertEqual(tray.aside, [8], "the started turn took its own")
        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [8])
        XCTAssertEqual(tray.aside, [])
        XCTAssertEqual(tray.files, [9])
        engine.stop()
        await engine.finished()
    }

    // MARK: - Remove and edit

    func testRemoveDiscardsTheFiles() async {
        let engine = await running()
        tray.files = [7]
        press("two", in: engine)
        press("three", in: engine)
        engine.removeWaiting(id: engine.waiting.first?.id ?? UUID())
        XCTAssertEqual(engine.waiting.map(\.typed), ["three"])
        XCTAssertEqual(tray.discarded, [7])
        XCTAssertEqual(tray.files, [])
        XCTAssertEqual(engine.draft, "")
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "three"])
        engine.stop()
        await engine.finished()
    }

    func testEditPutsTheMessageBackInTheField() async {
        let engine = await running()
        press("two", in: engine)
        engine.addQuote("a passage")
        tray.files = [7]
        press("three", in: engine)
        engine.addQuote("a later passage")
        tray.files = [8]
        engine.draft = "typed"
        engine.editWaiting(id: engine.waiting.last?.id ?? UUID())
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        XCTAssertEqual(engine.draft, "three\ntyped")
        XCTAssertEqual(engine.quotes.map(\.quote), ["a passage", "a later passage"])
        XCTAssertEqual(tray.files, [7, 8])
        XCTAssertEqual(tray.discarded, [])
        engine.stop()
        await engine.finished()
    }

    // MARK: - Back to the field

    func testAFailedTurnReturnsTheQueueToTheField() async {
        let engine = await running()
        press("two", in: engine)
        tray.files = [7]
        press("three", in: engine)
        engine.draft = "typed"
        ai.finish(throwing: Failure())
        await idle(engine)
        XCTAssertEqual(outcomes, ["failed"])
        XCTAssertEqual(engine.draft, "two\nthree\ntyped")
        XCTAssertEqual(tray.files, [7])
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testStopReturnsTheQueueToTheFieldInOrder() async {
        let engine = await running()
        press("two", in: engine)
        press("three", in: engine)
        engine.draft = "typed"
        engine.stop()
        await engine.finished()
        XCTAssertEqual(outcomes, ["stopped"])
        XCTAssertEqual(engine.draft, "two\nthree\ntyped")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testStopWhileTheTurnStartsReturnsTheQueue() async {
        let engine = makeEngine()
        press("one", in: engine)
        XCTAssertTrue(press("two", in: engine))
        engine.stop()
        await engine.started()
        await engine.finished()
        XCTAssertEqual(outcomes, ["stopped"])
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(engine.waiting, [])
    }

    func testAHeadThatCannotBeSavedReturnsTheQueue() async {
        let gate = EmbeddedStreamGate(limit: 1)
        let mirror = MemoryDraftMirror()
        let engine = await running(gate: gate, mirror: mirror)
        engine.addQuote("a passage")
        tray.files = [7]
        press("two", in: engine)
        press("three", in: engine)
        engine.draft = "typed"
        // Another chat waits for the slot, so the head waits behind it and is mirrored.
        let other = UUID()
        gate.enqueue(other) {}
        await completeReply(of: engine)
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(mirror.restore(for: engine.spec.key)?.hasSuffix("a passage\n\ntwo\nthree"), true)
        XCTAssertEqual(engine.visibleQuotes, [], "the head's quotes stay out of the composer")
        XCTAssertEqual(tray.files, [])

        ai.persistStartError = Failure()
        gate.release(other)
        await engine.started()
        XCTAssertEqual(outcomes, ["completed", "notStarted"])
        XCTAssertEqual(engine.draft, "two\nthree\ntyped")
        XCTAssertEqual(engine.quotes.map(\.quote), ["a passage"])
        XCTAssertEqual(tray.files, [7])
        XCTAssertEqual(engine.waiting, [])
        XCTAssertNil(mirror.restore(for: engine.spec.key))
        XCTAssertNotNil(engine.bannerError)
    }

    // MARK: - The surface is asked again after a slot wait

    /// The surface changed its mind while the head waited for its slot: nothing goes, and the slot goes on.
    func testAHeadRefusedAtItsSlotComesBackAndTheNextChatGoes() async {
        let gate = EmbeddedStreamGate(limit: 1)
        let engine = await running(gate: gate)
        var allowed = true
        var returns = 0
        engine.sendsWaiting = { allowed }
        engine.onDraftReturned = { returns += 1 }
        press("two", in: engine)
        press("three", in: engine)
        engine.draft = "typed"
        let (other, next) = (UUID(), UUID())
        var nextGoes = false
        gate.enqueue(other) {}
        await completeReply(of: engine)
        XCTAssertTrue(engine.isQueued)
        gate.enqueue(next) { nextGoes = true }

        allowed = false
        gate.release(other)
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.draft, "two\nthree\ntyped")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(returns, 1)
        XCTAssertTrue(nextGoes)
        XCTAssertEqual(gate.active, [next])
        await engine.started()
        XCTAssertEqual(turns, ["one"])
    }

    /// The head had taken the follow-ups along: they go without it, as after a refusal at the turn's end.
    func testFollowUpsOfAHeadRefusedAtItsSlotStillGo() async {
        let gate = EmbeddedStreamGate(limit: 1)
        let engine = await running(gate: gate)
        var allowed = true
        engine.sendsWaiting = { allowed }
        press("two", in: engine)
        engine.sendFollowUp(prompt: "It was approved.")
        let other = UUID()
        gate.enqueue(other) {}
        await completeReply(of: engine)
        XCTAssertTrue(engine.isQueued)

        allowed = false
        gate.release(other)
        await engine.started()
        XCTAssertEqual(turns, ["one", "It was approved."])
        XCTAssertEqual(engine.draft, "two")
        engine.stop()
        await engine.finished()
    }

    /// The same for a head that waited out a hold of the surface.
    func testAHeadRefusedAfterAHoldComesBack() async {
        let engine = await running()
        var allowed = true
        engine.sendsWaiting = { allowed }
        press("two", in: engine)
        holdsTurns = true
        await completeReply(of: engine)
        XCTAssertTrue(engine.isQueued)

        allowed = false
        holdsTurns = false
        engine.turnsReleased()
        await engine.started()
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(turns, ["one"])
    }

    /// A press never asks, after its slot wait neither.
    func testAPressedMessageIsNotAskedAtItsSlot() async {
        let gate = EmbeddedStreamGate(limit: 1)
        let other = UUID()
        XCTAssertTrue(gate.tryAcquire(other))
        let engine = makeEngine(gate: gate)
        engine.sendsWaiting = { false }
        press("one", in: engine)
        XCTAssertTrue(engine.isQueued)
        gate.release(other)
        await engine.started()
        XCTAssertEqual(turns, ["one"])
        engine.stop()
        await engine.finished()
    }

    func testWillSendRefusalAtTheDrainReturnsTheQueue() async {
        let engine = await running()
        press("two", in: engine)
        press("three", in: engine)
        engine.draft = "typed"
        allowsSend = false
        await completeReply(of: engine)
        XCTAssertEqual(willSendTexts, ["one", "two"])
        XCTAssertEqual(engine.draft, "two\nthree\ntyped")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(ai.calls.count, 1)
    }

    /// Cancel of a turn that waits for a slot: its words first, then what waited behind it, then what is typed.
    func testReturnedTextGoesAheadOfTheTypedText() {
        let gate = EmbeddedStreamGate(limit: 1)
        XCTAssertTrue(gate.tryAcquire(UUID()))
        let engine = makeEngine(gate: gate)
        engine.addQuote("first passage")
        press("one", in: engine)
        XCTAssertTrue(engine.isQueued)
        engine.addQuote("second passage")
        press("two", in: engine)
        engine.addQuote("third passage")
        engine.draft = "typed"
        engine.cancelQueued()
        XCTAssertEqual(engine.draft, "one\ntwo\ntyped")
        XCTAssertEqual(engine.quotes.map(\.quote), ["first passage", "second passage", "third passage"])
        XCTAssertEqual(engine.waiting, [])
    }

    func testShutdownReturnsTheQueue() async {
        let engine = await running()
        XCTAssertTrue(press("two", in: engine))
        engine.shutdown(quietly: false)
        await engine.finished()
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 1)
    }

    /// An engine whose turn "one" streamed to its end and is held in `postTurn`, with "two" waiting.
    private func finishingWithAMessageWaiting() async -> EmbeddedChatEngine {
        let engine = await running()
        holdsPostTurn = true
        XCTAssertTrue(press("two", in: engine))
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        await waitForCondition { engine.isFinishing }
        return engine
    }

    func testStopWhileATurnIsFinishingReturnsTheQueue() async {
        let engine = await finishingWithAMessageWaiting()
        engine.stop()
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(engine.waiting, [])
        holdsPostTurn = false
        await engine.finished()
        XCTAssertEqual(outcomes, ["completed"], "the finished reply is not stopped")
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testShutdownWhileATurnIsFinishingReturnsTheQueue() async {
        let engine = await finishingWithAMessageWaiting()
        engine.shutdown(quietly: false)
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(engine.waiting, [])
        holdsPostTurn = false
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
    }

    /// Another device's turn holds the conversation: the refused message and the one behind it come back in order.
    func testAMessageBehindATurnRefusedAsBusyComesBackAfterIt() async {
        let engine = makeEngine()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                       retryable: true, reason: "conversation_busy")
        ai.holdPersistStart()
        press("one", in: engine)
        await ai.untilCalls(1)
        XCTAssertTrue(press("two", in: engine))
        XCTAssertTrue(press("three", in: engine))
        engine.draft = "typed"
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(outcomes, ["notStarted"])
        XCTAssertEqual(engine.draft, "one\ntwo\nthree\ntyped")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 1)
    }

    /// An engine of a composing surface whose turn failed and offers Retry.
    private func failedWithRetry(gate: EmbeddedStreamGate? = nil) async -> EmbeddedChatEngine {
        let engine = makeEngine(gate: gate, branches: true)
        press("one", in: engine)
        await engine.started()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        await idle(engine)
        XCTAssertTrue(engine.canRetry)
        outcomes = []
        return engine
    }

    /// The CLI refuses the Retry as stale: what waited behind it comes back.
    func testAMessageBehindARetryRefusedAsStaleComesBack() async {
        let engine = await failedWithRetry()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        ai.holdPersistStart()
        engine.retry()
        await ai.untilCalls(2)
        XCTAssertTrue(press("two", in: engine))
        XCTAssertTrue(press("three", in: engine))
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(outcomes, ["notStarted"])
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 2)
    }

    /// A newer reply landed while the Retry waited for a slot: it never starts, and what waited behind it comes back.
    func testAMessageBehindARetryGoneStaleInTheGateComesBack() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let engine = await failedWithRetry(gate: gate)
        let slot = UUID()
        XCTAssertTrue(gate.tryAcquire(slot))
        engine.retry()
        XCTAssertTrue(engine.isQueued)
        XCTAssertTrue(press("two", in: engine))
        XCTAssertTrue(press("three", in: engine))
        let conv = conversationID
        let parent = engine.messages.first { $0.message.isUser }?.id
        try await pool.write { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "newer",
                                                   parentID: parent, turnID: "hub-1")
        }
        gate.release(slot)
        await waitForCondition { !self.outcomes.isEmpty }
        XCTAssertEqual(outcomes, ["notStarted"])
        XCTAssertEqual(engine.draft, "two\nthree")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(ai.calls.count, 1)
    }

    // MARK: - A turn held elsewhere

    private let lockLost = ChatSessionError(turnID: nil, code: .internalError, message: "busy", retryable: true,
                                            reason: "conversation_busy")

    /// An idle engine whose queue waits: its first message went when the lock looked free and lost it again.
    private func losesTheLock(_ engine: EmbeddedChatEngine, _ texts: String...) async {
        engine.setTurnHeldElsewhere(true)
        for text in texts { XCTAssertTrue(press(text, in: engine)) }
        ai.persistStartSessionError = lockLost
        engine.setTurnHeldElsewhere(false)
        await engine.finished()
        ai.persistStartSessionError = nil
        XCTAssertFalse(engine.isBusy)
    }

    func testAMessageQueuedWhileHeldGoesOnRelease() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        XCTAssertTrue(press("one", in: engine))
        XCTAssertTrue(press("two", in: engine))
        XCTAssertEqual(engine.waiting.map(\.typed), ["one", "two"])
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(engine.ownSends, 2)
        XCTAssertTrue(engine.hasPendingWork, "an idle engine that holds messages is kept")
        XCTAssertFalse(engine.isBusy)
        engine.setTurnHeldElsewhere(true)
        XCTAssertEqual(ai.calls.count, 0)

        engine.setTurnHeldElsewhere(false)
        await engine.started()
        XCTAssertEqual(turns, ["one"])
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["one", "two"])
        XCTAssertEqual(engine.ownSends, 2)
    }

    func testAProgrammaticSendIsNotQueuedWhileHeld() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        XCTAssertTrue(engine.send("a card's answer"))
        XCTAssertEqual(engine.waiting, [])
        await engine.started()
        XCTAssertEqual(turns, ["a card's answer"])
    }

    /// The engine's own turn took the lock, so the old look no longer holds the queue back at its end.
    func testAnOwnTurnThatStartedEndsTheHold() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        XCTAssertTrue(engine.send("a card's answer"))
        await engine.started()
        XCTAssertFalse(engine.turnHeldElsewhere)
        XCTAssertTrue(press("two", in: engine))
        await completeReply(of: engine)
        XCTAssertEqual(turns, ["a card's answer", "two"])
    }

    func testAQueuedHeadThatLosesTheLockStaysFirst() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        tray.files = [7]
        engine.addQuote("a passage")
        XCTAssertTrue(press("one", in: engine))
        XCTAssertTrue(press("two", in: engine))
        let queued = engine.waiting
        ai.persistStartSessionError = lockLost
        engine.setTurnHeldElsewhere(false)
        await engine.finished()
        XCTAssertEqual(engine.waiting, queued, "the head stays first, with its quote and its file")
        XCTAssertEqual(queued.first?.quotes.map(\.quote), ["a passage"])
        XCTAssertEqual(queued.first?.attachmentIDs, [7])
        XCTAssertEqual(tray.aside, [7])
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(engine.quotes, [])
        XCTAssertNil(engine.bannerError)
        XCTAssertEqual(outcomes, ["notStarted"], "the surface looks at the lock again")
        XCTAssertEqual(ai.calls.count, 1, "no retry in the same step")

        ai.persistStartSessionError = nil
        engine.setTurnHeldElsewhere(false)
        await engine.started()
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertEqual(ai.calls.last?.persist?.ownerText, queued.first?.text)
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [7])
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        XCTAssertEqual(engine.ownSends, 2, "a retry is no new press")
    }

    func testALostLockWithoutAFollowerReturnsTheQueue() async {
        let engine = makeEngine()
        await losesTheLock(engine, "one", "two")
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(engine.draft, "one\ntwo")
        XCTAssertNotNil(engine.bannerError)
    }

    func testRepeatedReleaseDrainsOnce() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        press("two", in: engine)
        for _ in 0..<3 { engine.setTurnHeldElsewhere(false) }
        await engine.started()
        engine.setTurnHeldElsewhere(false)
        XCTAssertEqual(turns, ["one"])
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
    }

    /// Stop while the head is starting: the owner took it back, so losing the lock does not keep it.
    func testAStoppedHeadThatLosesTheLockComesBack() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        press("two", in: engine)
        ai.persistStartSessionError = lockLost
        ai.holdPersistStart()
        engine.setTurnHeldElsewhere(false)
        engine.stop()
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(engine.draft, "one\ntwo")
    }

    func testStopOnAnIdleEngineReturnsTheQueue() {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        press("two", in: engine)
        engine.stop()
        XCTAssertEqual(engine.waiting, [])
        XCTAssertEqual(engine.draft, "one\ntwo")
        XCTAssertFalse(engine.hasPendingWork)
    }

    func testAKeptHeadKeepsItsFollowUps() async {
        let engine = makeEngine(follower: true)
        engine.setTurnHeldElsewhere(true)
        press("one", in: engine)
        engine.sendFollowUp(prompt: "APPLIED")
        ai.persistStartSessionError = lockLost
        engine.setTurnHeldElsewhere(false)
        await engine.finished()
        ai.persistStartSessionError = nil
        XCTAssertEqual(ai.calls.count, 1)
        engine.setTurnHeldElsewhere(false)
        await engine.started()
        XCTAssertEqual(ai.calls.last?.prompt.contains("APPLIED"), true)
        XCTAssertEqual(ai.calls.last?.persist?.ownerText, "one")
    }

    // MARK: - An idle engine whose messages wait

    func testAHiddenTurnDoesNotJumpTheQueue() async {
        let engine = makeEngine(follower: true)
        await losesTheLock(engine, "one")
        engine.sendHidden("HIDDEN")
        XCTAssertFalse(engine.isBusy)
        XCTAssertFalse(engine.startFirstTurnIfEmpty(hidden: "FIRST"))
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertEqual(engine.waiting.map(\.typed), ["one"])
    }

    func testRetryDoesNotJumpTheQueue() async {
        let engine = await failedWithRetry()
        await losesTheLock(engine, "two")
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
    }

    /// The waiting message was written under the version shown: it neither moves to another one nor waits behind a
    /// new answer.
    func testNoOtherVersionWhileMessagesWait() async throws {
        let conv = conversationID
        let reply = try await pool.write { db in
            let owner = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "Why?",
                                                           parentID: nil, turnID: "t1")
            return try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "Because.",
                                                      parentID: owner, turnID: "t1")
        }
        let engine = makeEngine(branches: true)
        XCTAssertTrue(engine.messages.contains { $0.id == reply })
        await losesTheLock(engine, "two")
        engine.regenerate(replyID: reply)
        XCTAssertFalse(engine.isBusy)
        await engine.selectBranch(messageID: reply)
        XCTAssertNil(engine.bannerError, "nothing was asked of the daemon")
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        XCTAssertEqual(ai.calls.count, 1)
    }

    // MARK: - Edits

    private func ownerMessage() throws -> Int64 {
        let conv = conversationID
        return try pool.write { db in
            try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "old words", parentID: nil)
        }
    }

    func testAnEditIsNotQueued() async throws {
        let id = try ownerMessage()
        let engine = makeEngine(branches: true)
        engine.beginEditing(messageID: id)
        XCTAssertTrue(engine.send("a card's answer"))
        XCTAssertFalse(press("new words", in: engine))
        XCTAssertEqual(engine.draft, "new words")
        XCTAssertEqual(engine.editing, id)
        XCTAssertEqual(engine.waiting, [])

        engine.stop()
        await engine.started()
        await engine.finished()
    }

    /// A quit keeps what waits on an engine whose turn then ends: idle, and still no edit opens over the queue.
    func testNoEditOpensOnAnIdleEngineWhileMessagesWait() async throws {
        let id = try ownerMessage()
        let engine = makeEngine(branches: true)
        press("one", in: engine)
        await engine.started()
        press("two", in: engine)
        engine.abandonQueuedForQuit()
        await completeReply(of: engine)
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        XCTAssertTrue(engine.messages.contains { $0.id == id })
        engine.beginEditing(messageID: id)
        XCTAssertNil(engine.editing)
    }

    /// A card's answer sent mid-edit comes back to the draft the edit set aside, never into the edit's words.
    func testQueueReturnedDuringAnEditGoesIntoTheKeptDraft() throws {
        let id = try ownerMessage()
        let gate = EmbeddedStreamGate(limit: 1)
        XCTAssertTrue(gate.tryAcquire(UUID()))
        let engine = makeEngine(gate: gate, branches: true)
        engine.draft = "typed"
        engine.beginEditing(messageID: id)
        XCTAssertTrue(engine.send("a card's answer"))
        engine.cancelQueued()
        XCTAssertEqual(engine.draft, "old words", "the edit keeps its own words")
        engine.cancelEditing()
        XCTAssertEqual(engine.draft, "a card's answer\ntyped")
    }

    // MARK: - Quit

    func testNothingDrainsWhileQuitting() async {
        let engine = await running()
        press("two", in: engine)
        engine.abandonQueuedForQuit()
        await completeReply(of: engine)
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertEqual(engine.waiting.map(\.typed), ["two"])
        XCTAssertTrue(engine.hasPendingWork)
        XCTAssertFalse(press("three", in: engine), "nothing is taken any more")
    }
}

/// The draft's files and those set aside, by id.
@MainActor
private final class QueueTray: EmbeddedAttachmentTray {
    var files: [Int64] = []
    var aside: [Int64] = []
    var discarded: [Int64] = []
    var isBusy = false
    var sendableIDs: [Int64] { files }

    func turnStarted(_ sent: [Int64]) {
        files.removeAll { sent.contains($0) }
        aside.removeAll { sent.contains($0) }
    }

    func filesExpired(_ sent: [Int64]) { turnStarted(sent) }

    func setAside(_ ids: [Int64]) {
        files.removeAll { ids.contains($0) }
        aside += ids
    }

    func takeBack(_ ids: [Int64], behind sent: [Int64]) {
        aside.removeAll { ids.contains($0) }
        files = files.filter { sent.contains($0) } + ids + files.filter { !sent.contains($0) }
    }

    func discardAside(_ ids: [Int64]) {
        aside.removeAll { ids.contains($0) }
        discarded += ids
    }
}
