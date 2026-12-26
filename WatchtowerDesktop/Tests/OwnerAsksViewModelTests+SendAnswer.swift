import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Send answer on a review with questions whose doc is no spec or plan
/// (board #1260, spec 2026-12-11 §5.1): the answer goes with no verdict.
extension OwnerAsksViewModelTests {
    /// A review with one question on a doc that is no spec or plan, filed
    /// from the session row (board #1260: verdict-optional).
    private func seedVerdictOptionalReview(_ p: Int64, _ s: TerminalSession) async throws -> Int64 {
        try await pool.write { d in
            let id = try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, kind: "review", payload: Self.questions,
                                                     docPath: "docs/notes.md")
            try d.execute(sql: "UPDATE owner_asks SET doc_type = 'other' WHERE id = ?", arguments: [id])
            return id
        }
    }

    private func sendAnswer(on ask: OwnerAsk) throws -> OwnerAskPresentation.AnswerAction {
        let action = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).last)
        XCTAssertEqual(action.label, "Send answer")
        return action
    }

    /// Board #1260: Send answer stores the answer with no verdict, which
    /// Go's reader takes, and delivers it down the usual path.
    func testSendAnswerWritesNoVerdict() async throws {
        let (p, s, _) = try await seed()
        let askID = try await seedVerdictOptionalReview(p, s)
        center.start(s, fresh: true)
        let vm = makeVM()
        let ask = try await openAsk(vm, project: p, id: askID)
        XCTAssertTrue(ask.isVerdictOptional)
        pick(vm, askID)

        let send = try sendAnswer(on: ask)
        await vm.asks.press(send, on: ask)?.value

        let stored = try await status(askID)
        XCTAssertEqual(stored.status, "answered")
        XCTAssertTrue(stored.answer.contains(#""verdict":"""#), "the key is always written, empty: \(stored.answer)")
        let answer = try OwnerAskAnswer.decode(stored.answer)
        XCTAssertNil(answer.verdict)
        XCTAssertEqual(answer.answers, [.init(id: "a", labels: ["Yes"])])
        XCTAssertNil(answer.problem(kind: ask.kind, docType: ask.docType, payload: ask.payload))
        let line = OwnerAskPrompt.line(id: askID, kind: .review, answer: answer)
        XCTAssertEqual(typed.count, 2, "one paste, then its Return")
        XCTAssertTrue(String(bytes: typed[0], encoding: .utf8)?.contains(line) == true)
        XCTAssertEqual(typed[1], [0x0D])
        XCTAssertTrue(vm.asks.drafts.askDraft(for: askID).isEmpty, "the draft goes with the write")
    }

    func testSendAnswerOffUntilEveryQuestionAnswered() async throws {
        let (p, s, _) = try await seed()
        let askID = try await seedVerdictOptionalReview(p, s)
        let vm = makeVM()
        let ask = try await openAsk(vm, project: p, id: askID)

        let send = try sendAnswer(on: ask)
        XCTAssertNil(vm.asks.press(send, on: ask))
        XCTAssertNil(vm.asks.pressKey(on: ask, shift: false), "⌘↩ presses the same button")

        let stored = try await status(askID)
        XCTAssertEqual(stored.status, "open")
        XCTAssertTrue(vm.asks.drafts.askDraft(for: askID).isEmpty, "a button that is off writes nothing, not even the draft")
    }

    /// A Request changes press that did not go out (its answer refused)
    /// leaves `.changes` in the draft; Send answer sends none.
    func testSendAnswerClearsAStaleVerdict() async throws {
        let (p, s, _) = try await seed()
        let askID = try await seedVerdictOptionalReview(p, s)
        let vm = makeVM()
        let ask = try await openAsk(vm, project: p, id: askID)
        pick(vm, askID)
        vm.asks.drafts.update(askID) { $0.verdict = .changes }

        let send = try sendAnswer(on: ask)
        await vm.asks.press(send, on: ask)?.value

        let stored = try await status(askID)
        XCTAssertEqual(stored.status, "answered")
        XCTAssertNil(try OwnerAskAnswer.decode(stored.answer).verdict)
    }

    /// PROJ-12: an answer held by an approval, whose session then loses its
    /// events, stays held with its own reason; so does one written after.
    func testProj12_AnAnswerIsHeldOnceTheEventsAreLost() async throws {
        let (p, s, askID) = try await seed()
        let otherID = try await fileAnotherAsk(project: p, sessionID: s.id)
        center.start(s, fresh: true)
        let vm = makeVM()
        await vm.asks.load(projectID: p)
        let asks = try XCTUnwrap(vm.asks.openAsks[p])
        pick(vm, askID)
        pick(vm, otherID)
        var approval = true
        vm.asks.needsApproval = { _ in approval }
        let first = await vm.asks.answer(try XCTUnwrap(asks.first { $0.id == askID }))
        XCTAssertEqual(first, .held)
        XCTAssertEqual(vm.asks.answerNotices[askID], .delivered(.held))

        approval = false
        vm.asks.eventsLost = { _ in true }
        await vm.asks.deliverHeldAnswers()
        XCTAssertEqual(vm.asks.answerNotices[askID], .heldEventsLost)
        XCTAssertEqual(vm.asks.answerNotices[askID]?.text, OwnerAsksViewModel.answerEventsLostNote(for: .primary))
        let second = await vm.asks.answer(try XCTUnwrap(asks.first { $0.id == otherID }))

        XCTAssertEqual(second, .held)
        XCTAssertEqual(vm.asks.answerNotices[otherID], .heldEventsLost)
        XCTAssertEqual(center.answerHints[s.id], .heldEventsLost)
        XCTAssertTrue(typed.isEmpty, "nothing pasted, no Return")
        let stored = try await status(otherID)
        XCTAssertEqual(stored.status, "answered")
    }
}
