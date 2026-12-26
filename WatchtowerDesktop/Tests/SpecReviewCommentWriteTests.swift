import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The owner's comment on a review from **Save** to the answer: an answer waits for the writes under way, and a write
/// that fails keeps the words and stops the answer. A write is held by a gate the test opens, never by time.
@MainActor
final class SpecReviewCommentWriteTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var asks: OwnerAsksViewModel!
    private var projectID: Int64 = 0
    private var askID: Int64 = 0
    private var otherAskID: Int64 = 0

    private let words = "Say why a day"

    override func setUp() async throws {
        ProviderCatalogFixture.seedShared()
        (pool, path) = try TestDatabase.createPool()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "SpecReviewCommentWriteTests-\(UUID().uuidString)"))
        (projectID, askID, otherAskID) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d, folder: NSTemporaryDirectory())
            let ids = try (0..<2).map { _ in
                let id = try TestDatabase.insertOwnerAsk(d, projectID: project, kind: "review", docPath: "spec.md")
                try d.execute(sql: "UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?",
                              arguments: ["# Title\nIntro text\n## Behaviour\nMuting lasts a day\n", id])
                return id
            }
            return (project, ids[0], ids[1])
        }
        try setReview(Self.result)
        asks = OwnerAsksViewModel(
            dbPool: pool, terminalCenter: nil, lineDelivery: SessionLineDelivery(terminalCenter: nil), defaults: defaults
        )
        await asks.load(projectID: projectID)
    }

    override func tearDown() async throws {
        (asks, pool) = (nil, nil)
        if let path { try? FileManager.default.removeItem(atPath: path) }
    }

    // MARK: - The answer waits

    func testAnAnswerWaitsForACommentStillBeingWritten() async throws {
        let model = try await makeModel()
        let writer = HeldWriter(pool)
        defer { writer.release() }
        model.saveComment("bs:1", body: words)
        let approving = Task { await model.approve() }
        await turns()
        XCTAssertTrue(asks.isAnswering(askID))

        writer.release()
        let result = await approving.value
        guard case .delivered = result else { return XCTFail("\(result)") }
        let answer = try await storedAnswer(askID)
        XCTAssertTrue(answer.contains(words), answer)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    /// A write that begins while the answer waits (or reads) is in the answer too.
    func testAnAnswerWaitsForAWriteBegunMeanwhile() async throws {
        let model = try await makeModel()
        let (first, second) = (Gate(), Gate())
        asks.markWrites.start(askID: askID, key: "da:1") { await first.wait() }
        let approving = Task { await model.approve() }
        await turns()
        asks.markWrites.start(askID: askID, key: "x") { await second.wait() }
        first.open()
        await turns()
        XCTAssertTrue(asks.isAnswering(askID))
        model.saveComment("bs:1", body: words)
        second.open()
        let result = await approving.value
        guard case .delivered = result else { return XCTFail("\(result)") }
        let answer = try await storedAnswer(askID)
        XCTAssertTrue(answer.contains(words), answer)
    }

    /// Only the ask whose comment is being written waits.
    func testAnotherAsksAnswerDoesNotWait() async throws {
        try await assertDoesNotWait(ask: otherAskID, OwnerAskAnswer(verdict: .approved))
    }

    /// A dismissal carries no comments, so it waits for none.
    func testADismissalDoesNotWait() async throws {
        try await assertDoesNotWait(ask: askID, OwnerAskAnswer(dismissed: true))
    }

    /// `answer` to the ask goes while a comment on `askID` is still being written.
    private func assertDoesNotWait(ask id: Int64, _ answer: OwnerAskAnswer, line: UInt = #line) async throws {
        let gate = Gate()
        defer { gate.open() }
        asks.markWrites.start(askID: askID, key: "bs:1", comment: words) { await gate.wait() }
        let ask = try openAsk(id)
        let answering = Task { await asks.answer(ask, with: answer) }
        let ended = await settles { !asks.isAnswering(id) && asks.openAsks[projectID]?.contains { $0.id == id } != true }
        XCTAssertTrue(ended, "waited", line: line)
        gate.open()
        guard case .delivered = await answering.value else { return XCTFail("not sent", line: line) }
    }

    /// The classic view's margin composer: its text goes with the ask's answer, and only that ask's.
    func testASentAnswerDropsTheComposersText() async throws {
        for id in [askID, otherAskID] { asks.setComposerText(try openAsk(id), words) }
        let model = try await makeModel()
        guard case .delivered = await model.approve() else { return XCTFail("not sent") }
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        XCTAssertEqual(asks.composerText(askID: otherAskID), words)
    }

    // MARK: - A failed write

    /// A mark without words that could not be stored stops the answer that waited for it; there is nothing to keep.
    func testAFailedPlainMarkStopsTheAnswerThatWaited() async throws {
        let model = try await makeModel()
        let gate = Gate(result: "refused")
        asks.markWrites.start(askID: askID, key: "bs:1") { await gate.wait() }
        let approving = Task { await model.approve() }
        await turns()
        gate.open()
        guard case .invalid(let reason) = await approving.value else { return XCTFail("sent") }
        XCTAssertEqual(reason, "A mark could not be saved, so nothing was sent. Check your marks and try again.")
        XCTAssertEqual(asks.answerErrors[askID], reason)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        guard case .delivered = await model.approve() else { return XCTFail("not sent") }
    }

    /// The failure comes while the answer waits for another item's write, which is stored: it is not forgotten.
    func testAMarkThatFailsWhileAnotherIsAwaitedStopsTheAnswer() async throws {
        let model = try await makeModel()
        let (awaited, failing) = (Gate(), Gate(result: "refused"))
        asks.markWrites.start(askID: askID, key: "da:1") { await awaited.wait() }
        let approving = Task { await model.approve() }
        await turns()
        let fix = asks.markWrites.start(askID: askID, key: "bs:1") { await failing.wait() }
        failing.open()
        _ = await fix.value
        awaited.open()
        let result = await approving.value
        guard case .invalid = result else { return XCTFail("\(result)") }
        let status = try await status(askID)
        XCTAssertEqual(status, "open")
    }

    /// The re-run dropped the finding: the comment saved again still says what it was about.
    func testARetryAfterARerunKeepsTheFindingsText() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("bs:1", body: words).value
        try await allowMarks()
        try setReview(Self.result.replacingOccurrences(of: "bs:1", with: "bs:2"))
        let rerun = try await makeModel()
        let stored = await rerun.saveComment("bs:1", body: words).value
        XCTAssertTrue(stored)
        XCTAssertEqual(rerun.marks["bs:1"]?.about, "No undo")
    }

    /// The sentence that stopped the answer goes with the last failed comment, saved or dropped; another one stays.
    func testTheAnswersErrorGoesWithTheLastFailedComment() async throws {
        for saves in [false, true] {
            let model = try await makeModel()
            try await refuseMarks()
            for key in ["bs:1", "da:1"] { _ = await model.saveComment(key, body: words).value }
            _ = await model.approve()
            XCTAssertNotNil(asks.answerErrors[askID])
            try await allowMarks()
            func end(_ key: String) async {
                if saves { _ = await model.saveComment(key, body: words).value } else { model.discardFailedComment(key) }
            }
            await end("bs:1")
            XCTAssertNotNil(asks.answerErrors[askID], "one comment is still not saved (saves: \(saves))")
            await end("da:1")
            XCTAssertNil(asks.answerErrors[askID], "saves: \(saves)")
        }
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("bs:1", body: words).value
        asks.reportDeckRefusal(askID: askID, "Another reason.")
        model.discardFailedComment("bs:1")
        XCTAssertEqual(asks.answerErrors[askID], "Another reason.")
    }

    /// A comment that is being saved again may fail again: the sentence stays until that is known.
    func testTheAnswersErrorWaitsForACommentSavedAgain() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        for key in ["bs:1", "da:1"] { _ = await model.saveComment(key, body: words).value }
        _ = await model.approve()
        let gate = Gate(result: "refused")
        let again = asks.markWrites.start(askID: askID, key: "bs:1", comment: words) { await gate.wait() }
        model.discardFailedComment("da:1")
        XCTAssertNotNil(asks.answerErrors[askID], "bs:1 is still being saved")
        gate.open()
        _ = await again.value
        XCTAssertNotNil(asks.answerErrors[askID], "bs:1 failed again")
        model.discardFailedComment("bs:1")
        XCTAssertNil(asks.answerErrors[askID])
    }

    /// The sentence about a mark goes once every mark that failed is stored.
    func testTheAnswersErrorGoesWithTheStoredMark() async throws {
        let model = try await makeModel()
        let gate = Gate(result: "refused")
        for key in ["bs:1", "da:1"] { asks.markWrites.start(askID: askID, key: key) { await gate.wait() } }
        let approving = Task { await model.approve() }
        await turns()
        gate.open()
        _ = await approving.value
        await model.mark("bs:1", .ok)
        XCTAssertNotNil(asks.answerErrors[askID], "da:1 is not stored")
        await model.mark("da:1", .ok)
        XCTAssertNil(asks.answerErrors[askID])
    }

    /// A failed mark without words has its own sentence: it does not keep the one about comments.
    func testTheCommentSentenceDoesNotWaitForAPlainMark() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        await model.mark("da:1", .ok)
        _ = await model.saveComment("bs:1", body: words).value
        _ = await model.approve()
        XCTAssertEqual(asks.answerErrors[askID], OwnerAsksViewModel.commentNotSavedMessage)
        model.discardFailedComment("bs:1")
        XCTAssertNil(asks.answerErrors[askID])
    }

    /// **Remove** on a closed ask takes the listed comments only: one still being written may join the list.
    func testRemoveKeepsACommentStillBeingWritten() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("bs:1", body: words).value
        let gate = Gate(result: "refused")
        let writing = asks.markWrites.start(askID: askID, key: "da:1", comment: "Other words") { await gate.wait() }
        asks.markWrites.discardFailed(askID: askID)
        XCTAssertEqual(asks.markWrites.failedKeys(askID: askID), [])
        gate.open()
        _ = await writing.value
        XCTAssertEqual(model.failedComment("da:1")?.text, "Other words")
    }

    /// The ask was answered elsewhere and this screen does not know yet: no answer would carry the comment.
    func testACommentIsNotStoredOnAClosedAsk() async throws {
        let model = try await makeModel()
        try await close(askID)
        let stored = await model.saveComment("bs:1", body: words).value
        XCTAssertFalse(stored)
        let body = try await storedBody("bs:1")
        XCTAssertNil(body)
        XCTAssertEqual(model.failedComment("bs:1")?.text, words, "the words are kept")
        XCTAssertEqual(model.lastError, "Could not save the mark: This ask is closed.")
    }

    /// An answer from this Mac, which only a dismissal can be while a comment failed, ends the list.
    func testADismissalClearsTheList() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("bs:1", body: words).value
        guard case .delivered = await asks.answer(model.ask, with: OwnerAskAnswer(dismissed: true)) else {
            return XCTFail("not sent")
        }
        XCTAssertEqual(asks.markWrites.failedKeys(askID: askID), [])
    }

    /// The dispute card's field after a failed write: the words that are in the list now go, other words stay.
    func testAFailedWriteLeavesOtherWordsOnTheCard() async throws {
        let model = try await makeModel()
        XCTAssertEqual(model.cardText("bs:1", typed: words), words, "nothing failed")
        try await refuseMarks()
        _ = await model.pick("bs:1", reviewerRight: true, body: words + " \n").value
        XCTAssertEqual(model.cardText("bs:1", typed: words + " \n"), "")
        XCTAssertEqual(model.cardText("bs:1", typed: "Other words"), "Other words")
    }

    func testPickAndReopenTellAFailedWrite() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        let picked = await model.pick("bs:1", reviewerRight: true, body: words).value
        XCTAssertFalse(picked)
        XCTAssertEqual(model.failedComment("bs:1")?.text, words)
        let reopened = await model.reopen("da:1", body: words).value
        XCTAssertFalse(reopened)
        XCTAssertEqual(model.failedComment("da:1")?.text, words)
        XCTAssertNotNil(model.lastError)

        model.discardFailedComment("bs:1")
        XCTAssertNil(model.failedComment("bs:1"))
        XCTAssertNotNil(model.failedComment("da:1"), "the other comment stays")
        model.discardFailedComment("da:1")
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        XCTAssertNil(model.lastError)
    }

    /// The drawer went to another ask and back during the write: the new screen's model shows the stored mark.
    func testAScreenOpenedDuringTheWriteShowsTheMark() async throws {
        let gone = try await makeModel()
        let writer = HeldWriter(pool)
        defer { writer.release() }
        gone.saveComment("bs:1", body: words)
        let model = try await makeModel()
        XCTAssertEqual(model.keptComment("bs:1")?.text, words)
        let following = Task { await model.followMarkWrites() }
        await turns()
        writer.release()
        await following.value
        XCTAssertEqual(model.marks["bs:1"]?.body, words)
    }

    /// The write ends after the new screen read the marks and before it looks for running writes.
    func testAWriteThatEndsDuringTheLoadShowsItsMark() async throws {
        let gone = try await makeModel()
        let writer = HeldWriter(pool)
        defer { writer.release() }
        let write = gone.saveComment("bs:1", body: words)
        let model = try await makeModel()
        writer.release()
        _ = await write.value
        XCTAssertNil(model.marks["bs:1"], "the load read the marks before the write")
        await model.followMarkWrites()
        XCTAssertEqual(model.marks["bs:1"]?.body, words)
    }

    /// One list for every state: the item has a card, a re-run dropped it, there is no result.
    func testAFailedCommentIsListedInEveryState() async throws {
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("bs:1", body: words).value
        XCTAssertEqual(model.failedCommentKeys, ["bs:1"])
        try setReview(Self.result.replacingOccurrences(of: "bs:1", with: "bs:2"))
        let rerun = try await makeModel()
        XCTAssertEqual(rerun.failedCommentKeys, ["bs:1"])
        try setReview(nil, status: "queued")
        let queued = try await makeModel()
        XCTAssertEqual(queued.failedCommentKeys, ["bs:1"])
    }

    func testAFailedCommentStopsApproveAndSendUntilItIsStored() async throws {
        let model = try await makeModel()
        await model.mark("da:1", .comment)
        try await refuseMarks()
        model.saveComment("bs:1", body: words)
        let message = "A comment could not be saved, so nothing was sent. Save it again or cancel it."
        // The first answer waits for the write that fails; the others find it failed.
        for (name, press) in [("waited for", model.approve), ("approve", model.approve), ("send", model.send)] {
            let result = await press()
            guard case .invalid(let reason) = result else { return XCTFail("\(name): \(result)") }
            XCTAssertEqual(reason, message, name)
            XCTAssertEqual(asks.answerErrors[askID], message, name)
            let status = try await status(askID)
            XCTAssertEqual(status, "open", name)
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "\(name): the Stream Deck refuses too")
            XCTAssertFalse(asks.isAnswering(askID), name)
        }

        try await allowMarks()
        model.saveComment("bs:1", body: words)
        let result = await model.approve()
        guard case .delivered = result else { return XCTFail("\(result)") }
        let answer = try await storedAnswer(askID)
        XCTAssertTrue(answer.contains(words), answer)
        XCTAssertNil(asks.answerErrors[askID])
        XCTAssertNil(model.lastError, "the failed write's error went with the saved words")
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    // MARK: - Two writes of one comment

    /// The newer write begins only after the older one ended, whose failure is not about the newer words.
    func testTheWritesOfOneItemRunInOrder() async throws {
        let (older, newer) = (Gate(result: "refused"), Gate())
        var begun = false
        asks.markWrites.start(askID: askID, key: "bs:1", comment: "old words") { await older.wait() }
        let last = asks.markWrites.start(askID: askID, key: "bs:1", comment: words) {
            begun = true
            return await newer.wait()
        }
        await turns()
        XCTAssertFalse(begun)
        older.open()
        await turns()
        XCTAssertTrue(begun)
        let kept = asks.markWrites.comment(askID: askID, key: "bs:1")
        XCTAssertEqual(kept?.text, words)
        XCTAssertNil(kept?.error)
        newer.open()
        let stored = await last.value
        XCTAssertTrue(stored)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    /// **Remove** pressed while the comment is written: no comment and no words, whichever way the write ends.
    func testRemoveDuringAWriteWins() async throws {
        for fails in [false, true] {
            let model = try await makeModel()
            if fails { try await refuseMarks() }
            let writer = HeldWriter(pool)
            defer { writer.release() }
            model.saveComment("bs:1", body: words)
            let removing = Task { await model.unmark("bs:1") }
            await turns()
            XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "removed (fails: \(fails))")
            writer.release()
            await removing.value
            XCTAssertNil(model.marks["bs:1"], "fails: \(fails)")
            let stored = try await storedBody("bs:1")
            XCTAssertNil(stored, "fails: \(fails)")
            XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "fails: \(fails)")
        }
    }

    // MARK: - Fixture

    private static let result = """
    {"summary":"s","chapters":[{"key":"ch:0","heading":"Title","start":0,"end":19}],
    "decided_alone":[{"key":"da:1","text":"Local db","chapter":"ch:0"}],
    "blind_spots":[{"key":"bs:1","text":"No undo","chapter":"ch:0"}]}
    """

    private func setReview(_ result: String?, status: String = "done") throws {
        let id = askID
        try pool.write { d in
            try d.execute(sql: "DELETE FROM spec_reviews WHERE ask_id = ?", arguments: [id])
            try d.execute(sql: "INSERT INTO spec_reviews (ask_id, status, result, queued_at) VALUES (?, ?, ?, '2026-12-25T10:00:00Z')",
                          arguments: [id, status, result ?? ""])
        }
    }

    private func makeModel() async throws -> SpecReviewModel {
        let ask = try openAsk(askID)
        let model = SpecReviewModel(ask: ask, dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), asks: asks) { _ in
            try await parkUntilTaskCancelled()
        }
        await model.load()
        return model
    }

    private func openAsk(_ id: Int64) throws -> OwnerAsk {
        try XCTUnwrap(asks.openAsks[projectID]?.first { $0.id == id })
    }

    private func refuseMarks(when condition: String = "1") async throws {
        try await pool.write { d in
            for event in ["INSERT", "UPDATE"] {
                try d.execute(sql: """
                    CREATE TRIGGER refuse_mark_\(event) BEFORE \(event) ON spec_review_marks WHEN \(condition)
                    BEGIN SELECT RAISE(ABORT, 'refused'); END
                    """)
            }
        }
    }

    private func allowMarks() async throws {
        try await pool.write { d in
            for event in ["INSERT", "UPDATE"] { try d.execute(sql: "DROP TRIGGER refuse_mark_\(event)") }
        }
    }

    private func storedBody(_ key: String) async throws -> String? {
        let id = askID
        return try await pool.read { d in
            try String.fetchOne(d, sql: "SELECT body FROM spec_review_marks WHERE ask_id = ? AND item_key = ?", arguments: [id, key])
        }
    }

    private func storedAnswer(_ id: Int64) async throws -> String {
        try await pool.read { d in
            try String.fetchOne(d, sql: "SELECT answer FROM owner_asks WHERE id = ?", arguments: [id]) ?? ""
        }
    }

    /// The ask is withdrawn, or answered from the phone.
    private func close(_ id: Int64) async throws {
        try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET status = 'withdrawn' WHERE id = ?", arguments: [id])
        }
    }

    private func status(_ id: Int64) async throws -> String? {
        try await pool.read { d in try String.fetchOne(d, sql: "SELECT status FROM owner_asks WHERE id = ?", arguments: [id]) }
    }

    /// Lets everything already started on the main actor and in the pool's readers run.
    private func turns() async {
        for _ in 0..<200 { await Task.yield() }
        for _ in 0..<5 { _ = try? await pool.read { d in try Int.fetchOne(d, sql: "SELECT 1") } }
    }

    private func settles(_ condition: () -> Bool) async -> Bool {
        for _ in 0..<100_000 {
            if condition() { return true }
            await Task.yield()
        }
        return condition()
    }

    /// A write that ends when the test says so.
    @MainActor
    private final class Gate {
        private let result: String?
        private var isOpen = false
        private var waiting: [CheckedContinuation<Void, Never>] = []

        init(result: String? = nil) { self.result = result }

        func wait() async -> String? {
            if !isOpen { await withCheckedContinuation { waiting.append($0) } }
            return result
        }

        func open() {
            isOpen = true
            waiting.forEach { $0.resume() }
            waiting = []
        }
    }

    /// Holds the pool's writer until `release()`; a second release does nothing more.
    private final class HeldWriter {
        private let gate = DispatchSemaphore(value: 0)

        init(_ pool: DatabasePool) {
            pool.asyncWriteWithoutTransaction { [gate] _ in gate.wait() }
        }

        func release() { gate.signal() }
    }
}
