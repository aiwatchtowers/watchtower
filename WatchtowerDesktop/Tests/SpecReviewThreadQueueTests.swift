import SwiftUI
import ViewInspector
import XCTest
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// A Discuss thread's messages sent while the assistant replies. The thread has its own composer and draft
/// (`threadDrafts`), so what the chat gives back must reach that draft.
extension SpecReviewModelTests {
    private static let key = "ag:2"

    /// The thread as the drawer has it: on screen and idle.
    private func drawnModel(_ ai: ScriptedAIService, threads: SpecReviewThreadCenter? = nil) async throws -> SpecReviewModel {
        let model = try await discussedModel(ai, threads: threads)
        model.threadShown(Self.key)
        return model
    }

    /// Sends `running` as a turn that streams, then `waiting` behind it.
    private func sendBehind(_ model: SpecReviewModel, _ ai: ScriptedAIService, _ waiting: [String]) async throws {
        let calls = ai.calls.count
        XCTAssertTrue(model.sendToThread(Self.key, "And per user?"))
        await waitUntil { ai.calls.count == calls + 1 }
        for text in waiting where !model.sendToThread(Self.key, text) {
            XCTFail("the thread refused \(text)")
            throw CancellationError() // what follows would wait for a turn that never comes
        }
        XCTAssertEqual(model.threadContent(Self.key).waiting.map(\.preview), waiting)
    }

    /// The running turn breaks off: the process lost its connection.
    private func fail(_ engine: EmbeddedChatEngine?, _ ai: ScriptedAIService) async {
        ai.finish(throwing: URLError(.networkConnectionLost))
        await waitUntil { engine?.isBusy != true }
        await engine?.finished()
    }

    private func complete(_ ai: ScriptedAIService, _ reply: String = "No.") {
        ai.emit(.text(reply), .turnComplete(reply), .done)
        ai.finish()
    }

    /// A chats center whose engines save their unsent texts in `mirror`.
    private func center(_ ai: ScriptedAIService, mirror: EmbeddedDraftMirror? = nil, gate: EmbeddedStreamGate? = nil) throws -> EmbeddedChatCenter {
        let pool = try XCTUnwrap(pool)
        let counter = CallCountingAI(ai)
        aiCounters.append(counter) // `waitUntil` sees each call
        return EmbeddedChatCenter(gate: gate) { spec, gate in
            guard case .database(let conversationID) = spec.persistence else { preconditionFailure("database chat") }
            return EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                      aiService: counter, gate: gate, draftMirror: mirror)
        }
    }

    func testAThreadMessageQueuesWhileTheReviewerAnswers() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["And per team?"])
        XCTAssertEqual(ai.calls.count, 2, "it waits for the running turn")

        complete(ai)
        let went = await metWithinTurns { ai.calls.count == 3 }
        guard went else { return XCTFail("the waiting message did not go") }
        XCTAssertTrue(ai.calls[2].prompt.contains("And per team?"))
        XCTAssertTrue(model.threadContent(Self.key).waiting.isEmpty)
        XCTAssertNil(model.threadDrafts[Self.key])
        complete(ai)
        await model.threadEngine(Self.key)?.finished()
    }

    func testStoppingAThreadReturnsItsQueueToTheThreadsDraft() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first", "second"])
        model.setThreadDraft(Self.key, "typed")

        model.stopThread(Self.key)
        let engine = try XCTUnwrap(model.threadEngine(Self.key))
        await engine.finished()
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond\ntyped")
        XCTAssertEqual(engine.draft, "", "the text is held once")
        XCTAssertEqual(model.threadContent(Self.key).draftRestore, 1)
        XCTAssertTrue(model.threadContent(Self.key).waiting.isEmpty)
        XCTAssertEqual(ai.calls.count, 2)
    }

    func testAFailedThreadTurnReturnsItsQueueToTheThreadsDraft() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first", "second"])
        model.setThreadDraft(Self.key, "typed")

        await fail(model.threadEngine(Self.key), ai)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond\ntyped")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "")
        XCTAssertEqual(ai.calls.count, 2)
    }

    /// The CLI did not take the message: nothing was stored, so the words come back to the thread's own field.
    func testARefusedThreadTurnReturnsItsWordsToTheThreadsDraft() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        ai.persistStartError = URLError(.cannotOpenFile)
        ai.holdPersistStart()
        XCTAssertTrue(model.sendToThread(Self.key, "first"))
        XCTAssertTrue(model.sendToThread(Self.key, "second"), "a turn that starts is busy too")
        ai.releasePersistStart()
        let back = await metWithinTurns { model.threadDrafts[Self.key] != nil }
        XCTAssertTrue(back)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "")
    }

    /// The review closes with a message waiting and its turn fails: no field is there to take the words, so the chat
    /// keeps them, and the next drawer's field has them.
    func testAClosedReviewLeavesItsReturnedWordsForTheNextDrawer() async throws {
        let ai = ScriptedAIService()
        var earlier: SpecReviewModel? = try await drawnModel(ai)
        try await sendBehind(try XCTUnwrap(earlier), ai, ["first"])
        let engine = try XCTUnwrap(earlier?.threadEngine(Self.key))
        earlier?.threadHidden(Self.key)
        earlier = nil
        await fail(engine, ai)
        XCTAssertEqual(engine.draft, "first")
        XCTAssertTrue(engine.hasUnsentInput, "the idle sweep keeps the chat")

        let model = try await makeThreadModel(ai)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        let back = await metWithinTurns { model.threadDrafts[Self.key] != nil }
        XCTAssertTrue(back)
        XCTAssertEqual(model.threadDrafts[Self.key], "first")
        XCTAssertEqual(engine.draft, "")
    }

    /// The review closes with a message waiting and nothing fails: the message goes, as in every closed chat.
    func testAClosedReviewSendsItsWaitingMessage() async throws {
        let ai = ScriptedAIService()
        var model: SpecReviewModel? = try await drawnModel(ai)
        try await sendBehind(try XCTUnwrap(model), ai, ["first"])
        let engine = try XCTUnwrap(model?.threadEngine(Self.key))
        model?.threadHidden(Self.key)
        model = nil
        complete(ai)
        let went = await metWithinTurns { ai.calls.count == 3 }
        XCTAssertTrue(went)
        complete(ai)
        await engine.finished()
    }

    /// The drawer opens again while the earlier one's turn runs: its waiting message goes after that turn, on the
    /// context it was written for, and the reading follows.
    func testAReopenedReviewLetsTheEarlierWaitingMessageGo() async throws {
        let ai = ScriptedAIService()
        let earlier = try await drawnModel(ai)
        try await sendBehind(earlier, ai, ["first"])
        earlier.threadHidden(Self.key)

        let model = try await makeThreadModel(ai)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        await waitUntil { model.threadStates[Self.key]?.waitsForOtherTurn == true }
        XCTAssertEqual(model.threadContent(Self.key).waiting.map(\.preview), ["first"], "the reopened screen shows it")
        complete(ai)
        let went = await metWithinTurns { ai.calls.count == 3 }
        guard went else { return XCTFail("the waiting message did not go") }
        XCTAssertTrue(ai.calls[2].prompt.contains("first"))
        complete(ai)
        await waitUntil { model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil }
        XCTAssertNil(model.threadDrafts[Self.key])
    }

    /// A folded thread has no field: the words wait in its chat until it is unfolded, ahead of what was typed there.
    func testAFoldedThreadTakesItsReturnedWordsWhenItIsDrawnAgain() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first"])
        model.setThreadDraft(Self.key, "typed")
        model.threadHidden(Self.key)
        await fail(model.threadEngine(Self.key), ai)
        XCTAssertEqual(model.threadDrafts[Self.key], "typed")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "first")

        model.threadShown(Self.key)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\ntyped")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "")
        XCTAssertEqual(model.threadContent(Self.key).draftRestore, 1, "the field is told to take it")
    }

    /// The app quit with messages waiting: the next launch's chat restores them, and the thread's field takes them.
    func testARelaunchPutsTheWaitingTextsInTheThreadsDraft() async throws {
        let ai = ScriptedAIService()
        let mirror = ThreadDraftMirror()
        threadCenter = try center(ai, mirror: mirror)
        let earlier = try await drawnModel(ai)
        try await sendBehind(earlier, ai, ["first", "second"])
        let chatKey = try XCTUnwrap(earlier.threadStates[Self.key]?.chatKey)
        let stored = await metWithinTurns { mirror.texts[chatKey] == "first\nsecond" }
        XCTAssertTrue(stored, "the running turn's own words are in the chat")
        let running = try XCTUnwrap(earlier.threadEngine(Self.key))
        running.shutdown(quietly: false)
        await running.finished()
        XCTAssertEqual(mirror.texts[chatKey], "first\nsecond", "nobody cleared the saved texts")
        XCTAssertNil(earlier.threadDrafts[Self.key], "the saved texts are not held twice")

        threadCenter = try center(ai, mirror: mirror)
        let model = try await makeThreadModel(ai)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        await waitUntil { model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil }
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "")
        XCTAssertEqual(model.threadContent(Self.key).draftRestore, 1)
        XCTAssertEqual(ai.calls.count, 2, "restored words are a draft, never a turn")
    }

    /// Each thread has its own chat: words that come back go to the thread they were typed in.
    func testWaitingWordsComeBackToTheirOwnThread() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["about the mute"])
        let other = SpecReviewThreadKey.documentKey
        model.openThread(other)
        model.threadShown(other)
        await waitUntil { model.threadEngine(other) != nil && model.threadStates[other]?.preparing == nil }
        XCTAssertTrue(model.threadContent(other).waiting.isEmpty)
        model.setThreadDraft(other, "about the document")

        model.stopThread(Self.key)
        await model.threadEngine(Self.key)?.finished()
        XCTAssertEqual(model.threadDrafts[Self.key], "about the mute")
        XCTAssertEqual(model.threadDrafts[other], "about the document")
        XCTAssertEqual(model.threadContent(other).draftRestore, 0)
    }

    /// A re-run stored another result while the message waited: it is not answered against the old one.
    func testAWaitingMessageComesBackWhenTheResultChanged() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first"])
        let changed = kindsResultJSON().replacingOccurrences(of: "\"summary\":\"s\"", with: "\"summary\":\"new\"")
        try setRow(status: "done", result: changed)
        await model.load()

        let engine = try XCTUnwrap(model.threadEngine(Self.key))
        complete(ai)
        await engine.finished()
        let back = await metWithinTurns { model.threadDrafts[Self.key] != nil }
        XCTAssertTrue(back)
        XCTAssertEqual(model.threadDrafts[Self.key], "first")
        XCTAssertEqual(ai.calls.count, 2)
        await waitUntil {
            let state = model.threadStates[Self.key]
            return state?.context != nil && state?.preparing == nil && state?.fetchedFor == model.row?.resultFingerprint
        }
        guard model.sendToThread(Self.key, "first") else { return XCTFail("it goes once the thread was read again") }
        await waitUntil { ai.calls.count == 3 }
        complete(ai)
        await model.threadEngine(Self.key)?.finished()
    }

    private func changedResult() -> String {
        kindsResultJSON().replacingOccurrences(of: "\"summary\":\"s\"", with: "\"summary\":\"new\"")
    }

    /// The same when the message had left the queue and waited for its slot.
    func testAMessageWaitingForItsSlotComesBackWhenTheResultChanged() async throws {
        let ai = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        threadCenter = try center(ai, gate: gate)
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first"])
        let other = UUID()
        gate.enqueue(other) {}
        complete(ai)
        let waits = await metWithinTurns { model.threadEngine(Self.key)?.isQueued == true }
        XCTAssertTrue(waits)

        try setRow(status: "done", result: changedResult())
        await model.load()
        gate.release(other)
        XCTAssertEqual(model.threadDrafts[Self.key], "first")
        XCTAssertEqual(model.threadContent(Self.key).draftRestore, 1)
        XCTAssertEqual(gate.active, [])
        await waitUntil {
            let state = model.threadStates[Self.key]
            return state?.context != nil && state?.preparing == nil && state?.fetchedFor == model.row?.resultFingerprint
        }
        XCTAssertEqual(ai.calls.count, 2, "the thread was read again and nothing was sent")
    }

    /// The drawer closes and opens again while the turn runs; `result` is what the review holds by then. Returns with
    /// the turn ended.
    private func reopenedBehindATurn(
        _ ai: ScriptedAIService, _ threads: SpecReviewThreadCenter, result: String
    ) async throws -> SpecReviewModel {
        let earlier = try await drawnModel(ai, threads: threads)
        try await sendBehind(earlier, ai, ["first"])
        earlier.threadHidden(Self.key)
        try setRow(status: "done", result: result)
        let model = try await makeThreadModel(ai, threads: threads)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        await waitUntil { model.threadStates[Self.key]?.waitsForOtherTurn == true }
        complete(ai)
        return model
    }

    func testAReopenedReviewSendsTheWaitingMessageWhenItsResultIsTheSame() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let model = try await reopenedBehindATurn(ai, threads, result: kindsResultJSON())
        let went = await metWithinTurns { ai.calls.count == 3 }
        guard went else { return XCTFail("the waiting message did not go") }
        complete(ai)
        await waitUntil { model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil }
        XCTAssertNil(model.threadDrafts[Self.key])
    }

    /// A re-run stored another result before the drawer opened again: the message is not answered against the old one.
    func testAReopenedReviewReturnsTheWaitingMessageWhenItsResultChanged() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let model = try await reopenedBehindATurn(ai, threads, result: changedResult())
        let back = await metWithinTurns { model.threadDrafts[Self.key] != nil || ai.calls.count > 2 }
        XCTAssertTrue(back)
        XCTAssertEqual(model.threadDrafts[Self.key], "first")
        XCTAssertEqual(ai.calls.count, 2)
        if ai.calls.count > 2 { complete(ai) }
        await waitUntil { model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil }
        XCTAssertEqual(model.threadStates[Self.key]?.fetchedFor, model.row?.resultFingerprint)
    }

    /// The drawer opens again while the turn runs, and its `thread-context` call is held; `result` is what the review
    /// holds by then. The call fails once `fails` and `park` let it.
    private func reopenedWithItsDataHeld(
        _ ai: ScriptedAIService,
        _ threads: SpecReviewThreadCenter,
        result: String,
        park: FetchPark,
        fails: Bool = false
    ) async throws -> SpecReviewModel {
        let earlier = try await drawnModel(ai, threads: threads)
        try await sendBehind(earlier, ai, ["first"])
        earlier.threadHidden(Self.key)
        try setRow(status: "done", result: result)
        let held = FakeCLIRunner(stdout: Data("data".utf8))
        if fails { held.shouldThrow = URLError(.cannotOpenFile) }
        let fetch = ["workbench", "spec-review", "thread-context", "--ask=\(askID)", "--item=\(Self.key)"]
        held.onRun = { args in if args == fetch { await park.hold() } }
        runner = held
        let model = try await makeThreadModel(ai, threads: threads)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        let isHeld = await metWithinTurns { park.parked }
        guard isHeld else {
            XCTFail("the data is not fetched with that call")
            throw CancellationError()
        }
        return model
    }

    /// The earlier turn ends while the reopened screen still fetches its data: that screen decides already.
    func testAWaitingMessageObeysTheReopenedScreenWhileItsDataLoads() async throws {
        try await checkAWaitingMessageObeysTheReopenedScreenWhileItsDataLoads(changed: false)
    }

    func testAWaitingMessageObeysTheReopenedScreenWhileItsDataLoadsWithAnotherResult() async throws {
        try await checkAWaitingMessageObeysTheReopenedScreenWhileItsDataLoads(changed: true)
    }

    private func checkAWaitingMessageObeysTheReopenedScreenWhileItsDataLoads(changed: Bool) async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let park = FetchPark()
        defer { park.open() }
        try fileNextAsk(after: nil)
        let model = try await reopenedWithItsDataHeld(
            ai, threads, result: changed ? changedResult() : kindsResultJSON(), park: park)
        XCTAssertEqual(model.threadContent(Self.key).waiting.map(\.preview), ["first"], "the screen shows it")
        complete(ai)
        let settled = await metWithinTurns { model.threadDrafts[Self.key] != nil || ai.calls.count > 2 }
        XCTAssertTrue(settled)
        XCTAssertEqual(model.threadDrafts[Self.key], changed ? "first" : nil)
        XCTAssertEqual(ai.calls.count, changed ? 2 : 3)
        if ai.calls.count > 2 { complete(ai) }
        park.open()
        let opened = await metWithinTurns {
            model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil
        }
        guard opened else { return XCTFail("the thread did not open") }
        XCTAssertEqual(model.threadStates[Self.key]?.fetchedFor, model.row?.resultFingerprint)
        XCTAssertEqual(model.threadStates[Self.key]?.waitsForOtherTurn, false)
    }

    /// The fetch fails first: the waiting message still goes, or comes back when the result changed.
    func testAWaitingMessageOutlivesAFailedFetch() async throws {
        try await checkAWaitingMessageOutlivesAFailedFetch(changed: false)
    }

    func testAWaitingMessageOutlivesAFailedFetchWithAnotherResult() async throws {
        try await checkAWaitingMessageOutlivesAFailedFetch(changed: true)
    }

    private func checkAWaitingMessageOutlivesAFailedFetch(changed: Bool) async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let park = FetchPark()
        defer { park.open() }
        try fileNextAsk(after: nil)
        let model = try await reopenedWithItsDataHeld(
            ai, threads, result: changed ? changedResult() : kindsResultJSON(), park: park, fails: true)
        park.open()
        let failed = await metWithinTurns { model.threadContent(Self.key).loadError != nil }
        XCTAssertTrue(failed)
        XCTAssertEqual(model.threadContent(Self.key).waiting.map(\.preview), ["first"], "the screen still shows it")
        XCTAssertFalse(model.sendToThread(Self.key, "second"), "the thread is not open")
        complete(ai)
        let settled = await metWithinTurns { model.threadDrafts[Self.key] != nil || ai.calls.count > 2 }
        XCTAssertTrue(settled)
        XCTAssertEqual(model.threadDrafts[Self.key], changed ? "first" : nil)
        XCTAssertEqual(ai.calls.count, changed ? 2 : 3)
        if ai.calls.count > 2 { complete(ai) }
        let ended = await metWithinTurns { model.threadEngine(Self.key)?.isBusy != true }
        guard ended else { return XCTFail("the turn did not end") }

        runner.shouldThrow = nil
        model.openThread(Self.key)
        let opened = await metWithinTurns {
            model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil
        }
        guard opened else { return XCTFail("the thread did not open") }
        XCTAssertNil(model.threadContent(Self.key).loadError)
        XCTAssertEqual(model.threadStates[Self.key]?.waitsForOtherTurn, false)
    }

    /// The earlier screen's reply fails while the reopened one could not fetch its data: a Retry would run on the
    /// earlier context, so it is offered only once this screen's own is in.
    func testRetryWaitsForThisScreensData() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let park = FetchPark()
        defer { park.open() }
        try fileNextAsk(after: nil)
        let model = try await reopenedWithItsDataHeld(ai, threads, result: kindsResultJSON(), park: park, fails: true)
        park.open()
        let failed = await metWithinTurns { model.threadContent(Self.key).loadError != nil }
        XCTAssertTrue(failed)
        await fail(model.threadEngine(Self.key), ai)
        let calls = ai.calls.count
        XCTAssertEqual(offersRetry(model), [false], "the failed reply shows, without Retry")
        try XCTUnwrap(model.threads).retry(Self.key)
        await turns()
        XCTAssertEqual(ai.calls.count, calls, "a late press starts nothing")

        runner.shouldThrow = nil
        model.openThread(Self.key)
        let opened = await metWithinTurns {
            model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil
        }
        guard opened else { return XCTFail("the thread did not open") }
        XCTAssertEqual(offersRetry(model), [true])
        try XCTUnwrap(model.threads).retry(Self.key)
        let went = await metWithinTurns { ai.calls.count == calls + 1 }
        XCTAssertTrue(went)
        complete(ai)
        await model.threadEngine(Self.key)?.finished()
    }

    /// Whether Retry is offered, for each failed reply in the thread.
    private func offersRetry(_ model: SpecReviewModel) -> [Bool] {
        model.threadContent(Self.key).entries.compactMap {
            guard case let .failed(_, _, _, canRetry) = $0 else { return nil }
            return canRetry
        }
    }

    private func turns() async { _ = await metWithinTurns(10_000) { false } }

    /// A message sent while Fix drafts its conclusion is an ordinary turn: its reply is not taken for a conclusion.
    func testAMessageBehindAConclusionIsNoConclusion() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        let fixing = Task { await model.fix(key: Self.key) }
        await waitUntil { ai.calls.count == 2 }
        guard model.sendToThread(Self.key, "first") else {
            complete(ai)
            await fixing.value
            return XCTFail("the thread refused it")
        }
        let turns = try XCTUnwrap(model.threadStates[Self.key]?.context?.turns)
        XCTAssertTrue(turns.concluding)
        let engine = try XCTUnwrap(model.threadEngine(Self.key))
        var concludingAtTheEnd: [Bool] = []
        let previous = engine.onTurnFinished
        engine.onTurnFinished = { outcome in
            previous?(outcome)
            concludingAtTheEnd.append(turns.concluding)
        }
        complete(ai, "Keep it per channel.")
        await fixing.value
        XCTAssertEqual(model.fixDrafts[Self.key]?.text, "Keep it per channel.")
        XCTAssertEqual(concludingAtTheEnd, [false], "the next turn has started by then")
        let went = await metWithinTurns { ai.calls.count == 3 }
        XCTAssertTrue(went)
        complete(ai)
        await engine.finished()
    }

    func testEditAndRemoveOnAThreadsWaitingMessages() async throws {
        let ai = ScriptedAIService()
        let model = try await drawnModel(ai)
        try await sendBehind(model, ai, ["first", "second"])
        model.setThreadDraft(Self.key, "typed")
        let threads = try XCTUnwrap(model.threads)
        let rows = threads.thread(Self.key).waiting
        threads.editWaiting(Self.key, rows[1].id)
        XCTAssertEqual(model.threadDrafts[Self.key], "second\ntyped")
        XCTAssertEqual(model.threadEngine(Self.key)?.draft, "")
        XCTAssertEqual(threads.thread(Self.key).waiting.map(\.preview), ["first"])
        threads.removeWaiting(Self.key, rows[0].id)
        XCTAssertTrue(threads.thread(Self.key).waiting.isEmpty)
        XCTAssertEqual(model.threadDrafts[Self.key], "second\ntyped")
        complete(ai)
        await model.threadEngine(Self.key)?.finished()
        XCTAssertEqual(ai.calls.count, 2)
    }

    // MARK: - The draft's life

    private func questions() throws -> SpecReviewThreadCenter {
        SpecReviewThreadCenter(dbPool: try XCTUnwrap(pool), cli: WorkbenchCLI(runner: FakeCLIRunner(stdout: Data("1".utf8))),
                               delivery: SessionLineDelivery(terminalCenter: nil), pollInterval: .seconds(3600))
    }

    /// The drawer as it opens on `askID`: a new model, the thread drawn and read.
    private func reopened(_ ai: ScriptedAIService, _ threads: SpecReviewThreadCenter) async throws -> SpecReviewModel {
        let model = try await makeThreadModel(ai, threads: threads)
        await model.load()
        model.openThread(Self.key)
        model.threadShown(Self.key)
        await waitUntil { model.threadStates[Self.key]?.context != nil && model.threadStates[Self.key]?.preparing == nil }
        return model
    }

    /// Two messages came back to the field and the drawer closed.
    private func closeWithReturnedWords(_ ai: ScriptedAIService, _ threads: SpecReviewThreadCenter) async throws {
        let model = try await drawnModel(ai, threads: threads)
        try await sendBehind(model, ai, ["first", "second"])
        model.stopThread(Self.key)
        await model.threadEngine(Self.key)?.finished()
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond")
        model.threadHidden(Self.key)
    }

    /// The next ask of `previous`'s review, its status row with the same result.
    private func fileNextAsk(after previous: Int64?, result: String? = nil) throws {
        let (project, document) = (projectID, snapshot)
        askID = try XCTUnwrap(pool).write { d in
            let id = try TestDatabase.insertOwnerAsk(d, projectID: project, kind: "review", docPath: "spec.md")
            try d.execute(sql: "UPDATE owner_asks SET doc_snapshot = ?, previous_ask_id = ? WHERE id = ?",
                          arguments: [document, previous, id])
            return id
        }
        try setRow(status: "done", result: result ?? kindsResultJSON())
    }

    private func close(_ ask: Int64, status: String, answer: String) throws {
        try XCTUnwrap(pool).write { d in
            try d.execute(sql: "UPDATE owner_asks SET status = ?, answer = ? WHERE id = ?", arguments: [status, answer, ask])
        }
    }

    func testReturnedWordsOutliveTheDrawer() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        try await closeWithReturnedWords(ai, threads)

        let model = try await reopened(ai, threads)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond")
        let section = SpecReviewCardThreadSection(key: Self.key, visibility: .constant(.shown))
            .environment(\.specReviewThreads, try XCTUnwrap(model.threads))
        let drawn = try section.inspect().find(SpecReviewThreadView.self).actualView()
        XCTAssertEqual(drawn.initialDraft, "first\nsecond", "the field opens with them")
        XCTAssertEqual(ai.calls.count, 2, "nothing was sent")
    }

    func testReturnedWordsStayWithTheirAskWhileTheDrawerShowsAnother() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        try await closeWithReturnedWords(ai, threads)
        let first = askID

        try fileNextAsk(after: nil)
        let other = try await reopened(ai, threads)
        XCTAssertNil(other.threadDrafts[Self.key], "another review's thread on the same item key")
        other.setThreadDraft(Self.key, "other")
        other.threadHidden(Self.key)

        askID = first
        let model = try await reopened(ai, threads)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond")
    }

    func testASentDraftDoesNotComeBack() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        try await closeWithReturnedWords(ai, threads)
        let model = try await reopened(ai, threads)
        let surface = try XCTUnwrap(model.threads)
        let section = SpecReviewCardThreadSection(key: Self.key, visibility: .constant(.shown))
            .environment(\.specReviewThreads, surface)
        let drawn = try section.inspect().find(SpecReviewThreadView.self).actualView()
        drawn.submit(drawn.initialDraft)
        let went = await metWithinTurns { ai.calls.count == 3 }
        guard went else { return XCTFail("the draft did not go") }
        complete(ai)
        await model.threadEngine(Self.key)?.finished()
        model.threadHidden(Self.key)

        let next = try await reopened(ai, threads)
        XCTAssertNil(next.threadDrafts[Self.key])
        XCTAssertEqual(threads.threadDrafts, [:], "nothing is left behind")
    }

    /// The owner asked for changes and the next round's review dropped the item: its thread shows the words, read only.
    func testAKeptDraftShowsOnTheItemTheNextRoundDropped() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        try await closeWithReturnedWords(ai, threads)
        try close(askID, status: "answered", answer: #"{"verdict":"changes"}"#)
        try fileNextAsk(after: askID, result: kindsResultJSON().replacingOccurrences(of: "\"ag:2\"", with: "\"ag:3\""))

        let model = try await reopened(ai, threads)
        XCTAssertTrue(model.isOrphanedItem(Self.key))
        let section = SpecReviewCardThreadSection(key: Self.key, visibility: .constant(.shown))
            .environment(\.specReviewThreads, try XCTUnwrap(model.threads))
        let unsent = try section.inspect().find(SpecReviewQuote.self) {
            try $0.actualView().label == SpecReviewThreadView.unsentLabel
        }
        XCTAssertEqual(try unsent.actualView().quote, "first\nsecond")
    }

    /// Words typed in a thread that has no message yet are on no list of discussions once a re-run drops their item:
    /// the screen still lists them, or nobody could find them.
    func testAKeptDraftOfAThreadWithoutMessagesIsListedOnceItsItemIsDropped() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        runner = FakeCLIRunner(stdout: Data("data".utf8))
        try setRow(status: "done", result: kindsResultJSON())
        let earlier = try await reopened(ai, threads)
        earlier.setThreadDraft(Self.key, "typed")
        earlier.hideThread(Self.key)
        try setRow(status: "done", result: kindsResultJSON().replacingOccurrences(of: "\"ag:2\"", with: "\"ag:3\""))

        let model = try await makeThreadModel(ai, threads: threads)
        await model.load()
        XCTAssertEqual(model.orphanThreads.map(\.key), [Self.key])
        XCTAssertNotEqual(model.orphanThreads.first?.title, Self.key, "it is named as the discussion was")
        let section = SpecReviewCardThreadSection(key: Self.key, visibility: .constant(.auto))
            .environment(\.specReviewThreads, try XCTUnwrap(model.threads))
        XCTAssertNoThrow(try section.inspect().find(SpecReviewThreadFoldedLine.self), "folded, with a way to open it")
    }

    /// The app restarts with a message that waited for a slot in a thread without one, and a re-run dropped the item: the
    /// saved queue alone keeps the thread listed, and its words show once it opens.
    func testASavedQueueOfAThreadWithoutMessagesIsListedOnceItsItemIsDropped() async throws {
        let ai = ScriptedAIService()
        let mirror = ThreadDraftMirror()
        let pool = try XCTUnwrap(pool)
        let threads = try questions()
        defer { threads.stop() }
        threadCenter = try center(ai, mirror: mirror)
        runner = FakeCLIRunner(stdout: Data("data".utf8))
        try setRow(status: "done", result: kindsResultJSON())
        let earlier = try await reopened(ai, threads)
        let key = try XCTUnwrap(earlier.threadEngine(Self.key)).spec.key
        mirror.save("waited", for: key)
        func saveQueue() async throws {
            try await pool.write { d in
                try d.execute(sql: "INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'waited', 0)",
                              arguments: [key.description])
            }
        }
        try await saveQueue()
        try setRow(status: "done", result: kindsResultJSON().replacingOccurrences(of: "\"ag:2\"", with: "\"ag:3\""))

        let relaunched = try questions()
        defer { relaunched.stop() }
        threadCenter = try center(ai, mirror: mirror)
        let model = try await makeThreadModel(ai, threads: relaunched)
        await model.load()
        XCTAssertEqual(model.orphanThreads.map(\.key), [Self.key])
        guard !model.orphanThreads.isEmpty else { return }
        XCTAssertNil(model.threadEngine(Self.key), "no chat before it opens")
        try assertFoldedLine(model, "a way to open it")

        // The words were sent or cleared elsewhere, then saved again.
        try await pool.write { try $0.execute(sql: "DELETE FROM chat_queued_drafts") }
        await model.loadThreads()
        XCTAssertFalse(foldedLineShows(model))
        try await saveQueue()
        await model.loadThreads()
        try assertFoldedLine(model, "back")

        model.openThread(Self.key)
        model.threadShown(Self.key)
        await waitUntil { model.threadStates[Self.key]?.preparing == nil && model.threadEngine(Self.key) != nil }
        XCTAssertEqual(model.threadDrafts[Self.key], "waited")
        XCTAssertTrue(foldedLineShows(model), "folded again, the words are its draft")
        model.setThreadDraft(Self.key, "")
        XCTAssertFalse(foldedLineShows(model), "nothing left to show")
    }

    private func foldedLineShows(_ model: SpecReviewModel) -> Bool {
        model.threadContent(Self.key).showsFoldedLine(draft: model.threadDrafts[Self.key] ?? "")
    }

    /// The value and what the section draws.
    private func assertFoldedLine(_ model: SpecReviewModel, _ why: String, line: UInt = #line) throws {
        XCTAssertTrue(foldedLineShows(model), why, line: line)
        let section = SpecReviewCardThreadSection(key: Self.key, visibility: .constant(.auto))
            .environment(\.specReviewThreads, try XCTUnwrap(model.threads))
        XCTAssertNoThrow(try section.inspect().find(SpecReviewThreadFoldedLine.self), why, line: line)
    }

    /// Words that came back to a chat no screen drew are in no draft and no saved row: the dropped item is listed by them.
    func testReturnedWordsInAnUndrawnChatListTheDroppedItem() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        runner = FakeCLIRunner(stdout: Data("data".utf8))
        try setRow(status: "done", result: kindsResultJSON())
        let earlier = try await reopened(ai, threads)
        let chat = try XCTUnwrap(earlier.threadEngine(Self.key))
        earlier.threadHidden(Self.key)
        earlier.hideThread(Self.key)
        chat.draft = "returned"
        try setRow(status: "done", result: kindsResultJSON().replacingOccurrences(of: "\"ag:2\"", with: "\"ag:3\""))

        let model = try await makeThreadModel(ai, threads: threads)
        await model.load()
        XCTAssertEqual(model.orphanThreads.map(\.key), [Self.key])
        XCTAssertTrue(foldedLineShows(model))
    }

    /// A draft goes with its approved review. One sent back for changes keeps the words for the next round, and a
    /// withdrawn ask for the one the agent files in its place.
    func testADraftGoesWithItsReview() async throws {
        let ai = ScriptedAIService()
        for (status, answer, kept) in [("answered", #"{"verdict":"approved"}"#, false), ("withdrawn", "", true),
                                       ("delivered", #"{"verdict":"changes"}"#, true), ("open", "", true)] {
            let threads = try questions()
            defer { threads.stop() }
            runner = FakeCLIRunner(stdout: Data("data".utf8))
            try fileNextAsk(after: nil)
            let (ended, thread) = (askID, SpecReviewThreadKey.contextID(workbenchID: projectID, rootAskID: askID, itemKey: Self.key))
            try await makeThreadModel(ai, threads: threads).setThreadDraft(Self.key, "typed")
            XCTAssertEqual(threads.threadDrafts, [thread: "typed"])
            if status != "open" { try close(ended, status: status, answer: answer) }

            try fileNextAsk(after: nil)
            await (try await makeThreadModel(ai, threads: threads)).load()
            XCTAssertEqual(threads.threadDrafts[thread], kept ? "typed" : nil, "\(status) \(answer)")
        }
    }

    /// Words kept for a closed drawer hold nothing back; a screen that shows the ask again counts them at once.
    func testKeptWordsCountOnlyWhileTheirReviewIsOpen() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        weak var released: SpecReviewModel?
        do {
            try await closeWithReturnedWords(ai, threads)
        }
        let isReleased = await metWithinTurns { !self.asks.hasUnsavedComment(askID: self.askID) }
        XCTAssertTrue(isReleased, "the drawer is closed")
        XCTAssertFalse(threads.threadDrafts.isEmpty)

        do {
            let model = try await makeThreadModel(ai, threads: threads)
            released = model
            await model.load()
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "nothing was typed on this screen yet")
            XCTAssertNotNil(asks.unsentDiscussionTitle(askID: askID))
        }
        let isGone = await metWithinTurns { released == nil }
        XCTAssertTrue(isGone)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    /// Two screens on one thread have one draft: the last change wins, returned words go ahead of it, and the other
    /// screen's field is told of each change. The one typed in is not: it holds what it shows.
    func testTwoScreensOnOneThreadShareItsDraft() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let earlier = try await drawnModel(ai, threads: threads)
        try await sendBehind(earlier, ai, ["first"])
        let later = try await makeThreadModel(ai, threads: threads)
        await later.load()
        later.threadShown(Self.key)
        func told() -> [Int] { [earlier, later].map { $0.threadContent(Self.key).draftRestore } }
        earlier.setThreadDraft(Self.key, "earlier")
        XCTAssertEqual(told(), [0, 1])
        later.setThreadDraft(Self.key, "later")
        XCTAssertEqual(told(), [1, 1])
        later.setThreadDraft(Self.key, "later")
        XCTAssertEqual(told(), [1, 1], "nothing changed")
        XCTAssertEqual(earlier.threadDrafts[Self.key], "later")
        earlier.stopThread(Self.key)
        await earlier.threadEngine(Self.key)?.finished()
        XCTAssertEqual(later.threadDrafts[Self.key], "first\nlater")
        XCTAssertEqual(told(), [2, 2])

        later.setThreadDraft(SpecReviewThreadKey.documentKey, "elsewhere")
        XCTAssertEqual(told(), [2, 2], "another thread's words")
        later.setThreadDraft(Self.key, "")
        XCTAssertNil(earlier.threadDrafts[Self.key], "sent there")
        XCTAssertEqual(told(), [3, 2])
    }

    private static let waitingDrafts = """
        SELECT surface_key || '=' || text FROM chat_queued_drafts WHERE surface_key LIKE 'spec_review_thread.%' ORDER BY 1
        """

    /// What `workbench merge` leaves: the asks, the thread's conversation and its saved words under the new workbench,
    /// the old one gone. Returns the thread's key and the new one's prefix.
    private func merge(into folder: String) async throws {
        let (from, pool) = (projectID, try XCTUnwrap(pool))
        projectID = try await pool.write { d in
            let into = try TestDatabase.insertWorkbench(d, folder: NSTemporaryDirectory() + folder)
            try d.execute(sql: "UPDATE owner_asks SET project_id = ? WHERE project_id = ?", arguments: [into, from])
            try d.execute(sql: """
                UPDATE chat_conversations SET context_id = ? || substr(context_id, length(?) + 1) WHERE context_type = ?
                """, arguments: ["\(into):", "\(from):", SpecReviewThreadKey.contextType])
            let (old, new) = ("\(SpecReviewThreadKey.contextType).\(from):", "\(SpecReviewThreadKey.contextType).\(into):")
            try d.execute(sql: "UPDATE chat_queued_drafts SET surface_key = replace(surface_key, ?, ?)", arguments: [old, new])
            try d.execute(sql: "DELETE FROM projects WHERE id = ?", arguments: [from])
            return into
        }
    }

    /// The bench vanished under the running app: the reload cuts the thread's reply, and the words Go moved come back
    /// as a draft once, when the review opens under its new bench. Nothing is saved or answered under the old key.
    func testAMergedWorkbenchsThreadGivesItsWaitingWordsBackOnce() async throws {
        let ai = ScriptedAIService()
        let pool = try XCTUnwrap(pool)
        let mirror = DatabaseDraftMirror(defaults: try XCTUnwrap(UserDefaults(suiteName: "SpecReviewMerge-\(UUID().uuidString)")))
        mirror.reader = pool
        mirror.writes = .fake(pool)
        threadCenter = try center(ai, mirror: mirror)
        let appState = AppState()
        appState.initWorkbenches(dbPool: pool, cliRunner: FakeCLIRunner(stdout: Data("1".utf8)),
                                 notifier: RecordingWorkbenchNotifier(), sessionNotifier: RecordingSessionNotifier())
        let benches = try XCTUnwrap(appState.workbenchesViewModel)
        defer { benches.asks.stop() }
        let threads = try XCTUnwrap(appState.specReviewThreadCenter)
        defer { threads.stop() }
        await benches.reload()

        let earlier = try await drawnModel(ai, threads: threads)
        earlier.setThreadDraft(Self.key, "typed")
        try await sendBehind(earlier, ai, ["first", "second"])
        let chat = try XCTUnwrap(earlier.threadEngine(Self.key))
        let old = chat.spec.key
        await mirror.writesSettled()
        earlier.threadHidden(Self.key)
        // Words that came back while the thread was hidden are in its chat, beside the ones still waiting.
        chat.draft = "returned"

        try await merge(into: "merged")
        let moved = try await pool.read { try String.fetchAll($0, sql: Self.waitingDrafts) }
        await benches.reload()
        await chat.finished()
        await mirror.writesSettled()
        XCTAssertFalse(chat.isBusy, "its reply is cut")
        XCTAssertNil(threadCenter?.loaded(old))
        let afterDrop = try await pool.read { try String.fetchAll($0, sql: Self.waitingDrafts) }
        XCTAssertEqual(moved.count, 1)
        XCTAssertEqual(afterDrop, moved, "the drop touches nothing under the new key")

        // The old screen, drawn again: it must not make the chat anew under the old key.
        earlier.threadShown(Self.key)
        await earlier.threadStates[Self.key]?.preparing?.value
        XCTAssertNil(threadCenter?.loaded(old), "no chat under the old key")
        XCTAssertTrue(earlier.threadContent(Self.key).isWorkbenchGone)
        earlier.threadHidden(Self.key)

        let model = try await reopened(ai, threads)
        XCTAssertEqual(model.ask.projectID, projectID)
        XCTAssertEqual(model.threadDrafts[Self.key], "first\nsecond\nreturned\ntyped")
        XCTAssertFalse(model.threadContent(Self.key).isWorkbenchGone)
        XCTAssertEqual(threads.threadDrafts.count, 1, "nothing stays under the old key")
        XCTAssertEqual(ai.calls.count, 2, "nothing was sent again")
    }

    // MARK: - The thread's view

    private func view(
        _ content: SpecReviewThreadContent,
        draft: String = "",
        sent: @escaping (String) -> Bool = { _ in true },
        edited: @escaping (UUID) -> Void = { _ in },
        removed: @escaping (UUID) -> Void = { _ in }
    ) -> SpecReviewThreadView {
        SpecReviewThreadView(content: content, onSend: sent, onAddToReview: { _ in }, onHide: {}, initialDraft: draft,
                             onEditWaiting: edited, onRemoveWaiting: removed)
    }

    func testARefusedSendSaysWhetherAnotherOneHelps() {
        XCTAssertTrue(SpecReviewThreadView.refusedLine(isWorkbenchGone: false).contains("Send again in a moment"))
        let gone = SpecReviewThreadView.refusedLine(isWorkbenchGone: true)
        XCTAssertFalse(gone.contains("Send again"), "no later Send goes from that screen")
        XCTAssertTrue(gone.contains("open it again"), gone)
    }

    func testAThreadsFieldSendsWhileTheAssistantReplies() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        content.isReplying = true
        var sent: [String] = []
        let drawn = view(content, sent: {
            sent.append($0)
            return true
        }, edited: { _ in })
        let field = try drawn.inspect().find(ChatComposerField.self).actualView()
        XCTAssertTrue(field.config.sendWhileStreaming, "Send whenever there is something to send")
        XCTAssertEqual(field.buttonMode, .stopButton(active: true), "Stop with nothing to send")
        drawn.submit("first")
        XCTAssertEqual(sent, ["first"])
    }

    func testAThreadsFieldOffersNoStopWhileTheReplyIsWrittenDown() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        content.isReplying = true
        content.isFinishing = true
        XCTAssertNil(try view(content).inspect().find(ChatComposerField.self).actualView().onStop)
    }

    /// Esc stops only with the focus in the field, so words in it must not take the only Stop away.
    func testAThreadKeepsAStopWhileItsFieldHasText() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        var stops = 0
        func stop(_ text: String) throws -> InspectableView<ViewType.Button> {
            try SpecReviewThreadView(content: content, onSend: { _ in true }, onAddToReview: { _ in }, onHide: {},
                                     onStop: { stops += 1 })
                .composer(.constant(text)).inspect().find(button: "Stop")
        }
        XCTAssertThrowsError(try stop("next"), "nothing runs")
        content.isReplying = true
        let small = try stop("next")
        XCTAssertFalse(small.isDisabled())
        XCTAssertEqual(try small.opacity(), 1)
        try small.tap()
        XCTAssertEqual(stops, 1)
        let reserved = try stop("")
        XCTAssertTrue(reserved.isDisabled(), "the round button is Stop")
        XCTAssertEqual(try reserved.opacity(), 0, "its line keeps its height")
        content.isFinishing = true
        XCTAssertThrowsError(try stop("next"), "nothing stops a reply that is being written down")
        content.isFinishing = false
        content.isQueued = true
        XCTAssertThrowsError(try stop("next"), "a slot wait is no running turn")
    }

    /// A message waiting for a slot has its own Cancel, which a filled field does not hide. The thread's own line is
    /// for an orphaned thread, which has no field to say it.
    func testASlotWaitCanBeCancelledWithTextInTheField() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        content.isReplying = true
        let replying = try view(content, draft: "next").composer(.constant("next")).inspect()
        XCTAssertThrowsError(try replying.find(button: "Cancel"), "it runs")
        content.isQueued = true
        let line = "Queued: other chats are replying. It starts when one finishes."
        var stops = 0
        let stop = { stops += 1 }
        let drawn = SpecReviewThreadView(content: content, onSend: { _ in true }, onAddToReview: { _ in }, onHide: {},
                                         initialDraft: "next", onStop: stop)
        XCTAssertThrowsError(try drawn.inspect().find(text: line), "said once")
        try drawn.composer(.constant("next")).inspect().find(button: "Cancel").tap()
        XCTAssertEqual(stops, 1)
        content.isOrphaned = true
        XCTAssertNoThrow(try view(content).inspect().find(text: line))
        XCTAssertThrowsError(try view(content).inspect().find(button: "Cancel"))
    }

    /// The fetch failed: nothing can be typed or sent, but a message waiting for its slot can still be withdrawn.
    func testASlotWaitCanBeCancelledAfterAFailedFetch() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        content.isReplying = true
        content.isQueued = true
        content.loadError = "no data"
        var stops = 0
        let stop = { stops += 1 }
        let drawn = SpecReviewThreadView(content: content, onSend: { _ in true }, onAddToReview: { _ in }, onHide: {},
                                         initialDraft: "next", onStop: stop)
        let composer = try drawn.composer(.constant("next")).inspect()
        let cancel = try composer.find(button: "Cancel")
        XCTAssertFalse(cancel.isDisabled())
        try cancel.tap()
        XCTAssertEqual(stops, 1)
        XCTAssertTrue(try composer.find(ChatComposerField.self).isDisabled(), "no typing, no Send")
        content.loadError = nil
        XCTAssertFalse(try view(content).composer(.constant("next")).inspect().find(ChatComposerField.self).isDisabled())
    }

    func testAThreadShowsItsWaitingMessages() throws {
        let row = QueuedMessagesView.Row(id: UUID(), preview: "first")
        var content = SpecReviewThreadContent(isOpen: true)
        content.isReplying = true
        XCTAssertThrowsError(try view(content).inspect().find(QueuedMessagesView.self), "nothing waits yet")
        content.waiting = [row]
        var edited: [UUID] = []
        var removed: [UUID] = []
        let drawn = try view(content, edited: { edited.append($0) }, removed: { removed.append($0) }).inspect()
        XCTAssertNoThrow(try drawn.find(text: "first"))
        XCTAssertNoThrow(try drawn.find(text: ChatComposerModel.queuedCaption))
        try drawn.find(button: ChatComposerModel.editQueuedLabel).tap()
        XCTAssertEqual(edited, [row.id])
        let remove = try drawn.find(ViewType.Button.self) {
            (try? $0.accessibilityLabel().string()) == ChatComposerModel.removeQueuedLabel
        }
        try remove.tap()
        XCTAssertEqual(removed, [row.id])
    }

    /// A re-run dropped the item: the thread has no field, so its unsent words show above instead of vanishing.
    func testAnOrphanedThreadShowsItsUnsentWords() throws {
        var content = SpecReviewThreadContent(isOpen: true)
        content.isOrphaned = true
        XCTAssertThrowsError(try view(content).inspect().find(text: SpecReviewThreadView.unsentLabel))
        let drawn = try view(content, draft: "first").inspect()
        XCTAssertNoThrow(try drawn.find(text: SpecReviewThreadView.unsentLabel))
        XCTAssertNoThrow(try drawn.find(text: "first"))
    }
}

@MainActor
private final class ThreadDraftMirror: EmbeddedDraftMirror {
    private(set) var texts: [EmbeddedChatKey: String] = [:]
    func save(_ text: String, for key: EmbeddedChatKey) { texts[key] = text }
    func clear(for key: EmbeddedChatKey) { texts[key] = nil }
    func restore(for key: EmbeddedChatKey) -> String? { texts[key] }
}
