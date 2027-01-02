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
    private func center(_ ai: ScriptedAIService, mirror: ThreadDraftMirror? = nil, gate: EmbeddedStreamGate? = nil) throws -> EmbeddedChatCenter {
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
    /// the screen still lists them, or a Stream Deck press would be refused over words nobody can find.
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

    /// A draft goes with its review: an approved or withdrawn one leaves nothing, one sent back for changes keeps the
    /// words for the next round.
    func testADraftGoesWithItsReview() async throws {
        let ai = ScriptedAIService()
        for (status, answer, kept) in [("answered", #"{"verdict":"approved"}"#, false), ("withdrawn", "", false),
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

    /// Two screens on one thread have one draft: the last change wins, and returned words go ahead of it.
    func testTwoScreensOnOneThreadShareItsDraft() async throws {
        let ai = ScriptedAIService()
        let threads = try questions()
        defer { threads.stop() }
        let earlier = try await drawnModel(ai, threads: threads)
        try await sendBehind(earlier, ai, ["first"])
        let later = try await makeThreadModel(ai, threads: threads)
        await later.load()
        earlier.setThreadDraft(Self.key, "earlier")
        later.setThreadDraft(Self.key, "later")
        XCTAssertEqual(earlier.threadDrafts[Self.key], "later")
        earlier.stopThread(Self.key)
        await earlier.threadEngine(Self.key)?.finished()
        XCTAssertEqual(later.threadDrafts[Self.key], "first\nlater")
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
