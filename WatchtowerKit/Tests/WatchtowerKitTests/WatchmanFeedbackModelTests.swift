import Foundation
import XCTest
@testable import WatchtowerKit
@testable import WatchtowerSync

/// OK and Correct… from the phone (task 10b): sent to the tower as `watchman_feedback`, waiting for a sleeping Mac,
/// and refused when the decision was judged elsewhere first.
@MainActor
final class WatchmanFeedbackModelTests: XCTestCase {
    private struct Sent {
        let id: String
        let kind: ActionKind
        let entity: String
        let params: [String: JSONValue]
    }

    private struct NoLink: Error {}

    private var sent: [Sent] = []
    private var dismissed: [String] = []
    private var error: Error?
    private lazy var model = WatchmanFeedbackModel(link: .init(
        send: { [weak self] id, kind, entity, params in
            guard let self else { return }
            if let error { throw error }
            sent.append(Sent(id: id, kind: kind, entity: entity, params: params))
        },
        dismiss: { [weak self] in self?.dismissed.append($0) },
        sendError: { _ in "Not sent" },
        undelivered: { "Not delivered" }
    ))

    private let decision = WatchmanSession.Decision(itemID: 7, messageID: 91, sessionID: 412, question: "Which cache?", choice: "SQLite")

    private func row(
        _ sent: Sent,
        _ state: PendingAction.State = .pending,
        message: String? = nil,
        delivery: Delivery? = nil,
        result: [String: JSONValue]? = nil
    ) -> PendingAction {
        PendingAction(
            id: sent.id, action: action(sent), entityRecordName: sent.entity, createdAt: Date(timeIntervalSince1970: 1_765_000_000),
            state: state, errorMessage: message, reason: state == .failed && delivery == nil ? .conflict : nil, result: result,
            echoStatus: nil, actionSeq: nil, epoch: nil, delivery: delivery, undeliveredReason: nil)
    }

    private func action(_ sent: Sent, result: [String: JSONValue]? = nil) -> ActionRequestPayload {
        var action = ActionRequestPayload(
            id: sent.id, kind: sent.kind, entityID: ActionOutbox.entityID(from: sent.entity), params: sent.params,
            createdAt: Date(timeIntervalSince1970: 1_765_000_000))
        action.result = result
        return action
    }

    private func record(
        feedback: String = "", text: String = "", sessionID: Int64 = 412, decisionSession: Int64 = 0
    ) -> WatchmanSession {
        WatchmanSession(
            sessionID: sessionID, targetID: 318, armed: true, since: nil, armedTargetID: 0, instruction: "",
            goal: .init(
                targetID: 318, text: "G", revision: 1, criteria: [],
                decisions: [.init(itemID: 7, messageID: 91, sessionID: decisionSession, feedback: feedback, feedbackText: text)]),
            merging: .stored(.all), reviews: nil, reviewsUnreadable: false, progress: nil)
    }

    func testOKIsSentForTheItemAndWaitsForTheMac() async throws {
        XCTAssertTrue(model.canJudge(decision))
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        XCTAssertEqual(first.kind, .watchmanFeedback)
        XCTAssertEqual(first.entity, "watchman_item-7")
        XCTAssertEqual(action(first).entityID, "7", "the tower reads the item id")
        XCTAssertEqual(first.params, ["verdict": .string("ok"), "text": .string("")])
        XCTAssertFalse(model.canJudge(decision), "one judgement at a time")

        model.receive(rows: [row(first)])
        XCTAssertEqual(model.state(of: 7), .waits(.ok, ""))
        XCTAssertEqual(model.judgement(of: decision)?.verdict, "ok", "shown while it waits")

        // The Mac wakes and applies it: the row goes, the echo says what is stored.
        model.receiveApplied(action(first, result: ["feedback": .string("ok"), "feedback_text": .string("")]))
        model.receive(rows: [])
        XCTAssertEqual(model.state(of: 7), .applied(.ok, ""))
        // The record shows it: nothing from here any more.
        model.receive(records: [record(feedback: "ok")])
        XCTAssertNil(model.state(of: 7))
    }

    /// A correction is a session line's length at most, as the tower takes it: a longer one is not sent (F5).
    func testCorrectionOverTheLimitIsNotSent() async throws {
        XCTAssertTrue(WatchmanFeedbackModel.canSend(correction: String(repeating: "a", count: WatchmanFeedbackModel.correctionLimit)))
        XCTAssertFalse(WatchmanFeedbackModel.canSend(correction: String(repeating: "a", count: WatchmanFeedbackModel.correctionLimit + 1)))
        XCTAssertFalse(WatchmanFeedbackModel.canSend(correction: " \n "))
        // Within the characters, over the bytes the tower takes (a family emoji is 25 bytes).
        XCTAssertFalse(WatchmanFeedbackModel.canSend(correction: String(repeating: "👨‍👩‍👧‍👦", count: WatchmanFeedbackModel.correctionLimit)))
        model.correct(decision, text: String(repeating: "a", count: WatchmanFeedbackModel.correctionLimit + 1))
        await model.sending?.value
        XCTAssertTrue(sent.isEmpty)
        XCTAssertNil(model.state(of: 7))
    }

    /// A refusal whose decision has left every record (an older line pushed out, a goal replaced) stays visible
    /// among the strays until dismissed; one whose decision is shown is not a stray (F7).
    func testRefusalOfADecisionNoRecordShowsIsAStray() async throws {
        model.receive(records: [record()])
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        model.receive(rows: [row(first, .failed, message: "Your tower could not save your judgement — try again")])
        XCTAssertEqual(model.strayProblems(in: 412), [], "its decision is on screen")

        model.receive(records: [])
        XCTAssertEqual(model.strayProblems(in: 412), [.init(itemID: 7, text: "Your tower could not save your judgement — try again")])
        model.dismissProblem(7)
        XCTAssertEqual(model.strayProblems(in: 412), [])
        XCTAssertEqual(dismissed, [first.id])
    }

    /// A stray refusal belongs to its decision's session: another session's screen does not show it (#2811).
    func testAStrayShowsOnItsOwnSessionOnly() async throws {
        model.receive(records: [record()])
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        model.receive(rows: [row(first, .failed, message: "Refused")])
        model.receive(records: [])
        XCTAssertEqual(model.strayProblems(in: 412), [.init(itemID: 7, text: "Refused")])
        XCTAssertEqual(model.strayProblems(in: 500), [], "another session")
    }

    /// Two sessions sharing a goal both list its decisions: the refusal stays on the decision's own session, named by
    /// the decision, or (an older tower names none) by the first record that showed it (#2811).
    func testAStrayOfASharedGoalStaysOnItsDecisionsSession() async throws {
        model.receive(records: [record(sessionID: 412, decisionSession: 412), record(sessionID: 500, decisionSession: 412)])
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        model.receive(rows: [row(first, .failed, message: "Refused")])
        model.receive(records: [])
        XCTAssertEqual(model.strayProblems(in: 412), [.init(itemID: 7, text: "Refused")])
        XCTAssertEqual(model.strayProblems(in: 500), [], "the sibling sharing the goal")

        let older = WatchmanFeedbackModel(link: .init(
            send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
        older.receive(records: [record(sessionID: 412)])
        older.receive(records: [record(sessionID: 412), record(sessionID: 500)])
        older.receive(records: [record(sessionID: 500), record(sessionID: 412)])
        older.receive(rows: [row(first, .failed, message: "Refused")])
        older.receive(records: [])
        XCTAssertEqual(older.strayProblems(in: 412), [.init(itemID: 7, text: "Refused")], "the first record that showed it")
        XCTAssertEqual(older.strayProblems(in: 500), [])
    }

    /// A decision whose own session is not among the records (out of the phone's window) stays on the first session
    /// that showed it, so its refusal can still be seen and dismissed.
    func testAStrayOfASessionOutOfTheRecordsStaysOnTheSessionThatShowedIt() async throws {
        model.receive(records: [record(sessionID: 412, decisionSession: 300), record(sessionID: 500, decisionSession: 300)])
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        model.receive(rows: [row(first, .failed, message: "Refused")])
        model.receive(records: [])
        XCTAssertEqual(model.strayProblems(in: 412), [.init(itemID: 7, text: "Refused")])
        XCTAssertEqual(model.strayProblems(in: 500), [])
    }

    /// After a relaunch the row's session is read off a record that showed the decision; a refusal whose session
    /// nothing tells is shown on every session's screen rather than on none.
    func testAStrayFromBeforeARelaunchFindsItsSessionInTheRecords() async throws {
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        let relaunched = WatchmanFeedbackModel(link: .init(
            send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
        relaunched.receive(rows: [row(first, .failed, message: "Refused")])
        XCTAssertEqual(relaunched.strayProblems(in: 500), [.init(itemID: 7, text: "Refused")], "no session known yet")
        relaunched.receive(records: [record()])
        relaunched.receive(records: [])
        XCTAssertEqual(relaunched.strayProblems(in: 412), [.init(itemID: 7, text: "Refused")])
        XCTAssertEqual(relaunched.strayProblems(in: 500), [], "its session is known now")
    }

    func testCorrectionIsTrimmedAndBlankIsNotSent() async throws {
        model.correct(decision, text: "   ")
        await model.sending?.value
        XCTAssertTrue(sent.isEmpty)
        model.correct(decision, text: "  Use Redis \n")
        await model.sending?.value
        XCTAssertEqual(sent.first?.params, ["verdict": .string("corrected"), "text": .string("Use Redis")])
    }

    /// The Mac judged it first: the tower refuses with its sentence, and the record shows the Mac's judgement.
    func testJudgedElsewhereShowsTheTowerSentence() async throws {
        model.approve(decision)
        await model.sending?.value
        let first = try XCTUnwrap(sent.first)
        model.receive(rows: [row(first, .failed, message: "You already judged this decision")])
        XCTAssertEqual(model.state(of: 7), .failed("You already judged this decision"))
        XCTAssertTrue(model.canJudge(decision), "a refusal does not lock the buttons by itself")
        model.receive(records: [record(feedback: "corrected", text: "From the Mac")])
        XCTAssertEqual(model.state(of: 7), .failed("You already judged this decision"), "the refusal stays until dismissed")
        let judged = try XCTUnwrap(record(feedback: "corrected", text: "From the Mac").goal?.decisions.first)
        XCTAssertFalse(model.canJudge(judged))
        XCTAssertEqual(model.judgement(of: judged)?.text, "From the Mac", "the record's judgement wins")

        model.dismissProblem(7)
        XCTAssertNil(model.state(of: 7))
        XCTAssertEqual(dismissed, [first.id])
        // The dismissed row, still in the outbox a moment, is not shown again.
        model.receive(rows: [row(first, .failed, message: "You already judged this decision")])
        XCTAssertNil(model.state(of: 7))
    }

    /// #2732 S4: the tower refused the judgement as judged already (or not judgeable) while the replica still shows
    /// the decision new: OK and Correct… stay off — Dismiss too — until the record catches up.
    func testRefusedAsJudgedKeepsTheButtonsOffUntilTheRecordCatchesUp() async throws {
        for code in ["judged", "not_judgeable"] {
            let model = WatchmanFeedbackModel(link: .init(
                send: { [weak self] id, kind, entity, params in self?.sent.append(Sent(id: id, kind: kind, entity: entity, params: params)) },
                dismiss: { _ in }, sendError: { _ in "Not sent" }, undelivered: { "Not delivered" }))
            sent = []
            model.receive(records: [record()])
            model.approve(decision)
            await model.sending?.value
            let first = try XCTUnwrap(sent.first)
            model.receive(rows: [row(first, .failed, message: "Refused", result: ["code": .string(code)])])
            XCTAssertFalse(model.canJudge(decision), "\(code): the replica still shows it new")
            model.dismissProblem(7)
            model.receive(records: [record()])
            XCTAssertFalse(model.canJudge(decision), "\(code): Dismiss does not open it while the record lags")
            model.approve(decision)
            XCTAssertEqual(sent.count, 1, "\(code): nothing sent again")

            model.receive(records: [record(feedback: "ok")])
            model.receive(records: [record()])
            XCTAssertTrue(model.canJudge(decision), "\(code): a record that caught up ends the hold")
        }
    }

    func testSendThatThrowsFailsWithoutARow() async {
        error = NoLink()
        model.approve(decision)
        await model.sending?.value
        XCTAssertEqual(model.state(of: 7), .failed("Not sent"))
        model.dismissProblem(7)
        XCTAssertTrue(dismissed.isEmpty, "nothing in the outbox to remove")
        XCTAssertNil(model.state(of: 7))
    }

    func testUndeliveredSaysSo() async throws {
        model.approve(decision)
        await model.sending?.value
        model.receive(rows: [row(try XCTUnwrap(sent.first), .failed, delivery: .undelivered)])
        XCTAssertEqual(model.state(of: 7), .failed("Not delivered"))
    }

    /// After a relaunch the outbox still has it: the decision shows it waiting, with no second send.
    func testRowFromBeforeARelaunchIsShownWaiting() throws {
        let earlier = Sent(
            id: "earlier", kind: .watchmanFeedback, entity: WatchmanFeedbackParams.recordName(itemID: 7),
            params: try WatchmanFeedbackParams(verdict: .corrected, text: "Use Redis").wireParams())
        model.receive(rows: [row(earlier)])
        XCTAssertEqual(model.state(of: 7), .waits(.corrected, "Use Redis"))
        XCTAssertFalse(model.canJudge(decision))
    }

    /// A row of another kind, or one whose entity is not an item id, is not ours.
    func testOtherRowsAreIgnored() {
        let other = Sent(id: "x", kind: .watchmanTakeBack, entity: "terminal_session-7", params: [:])
        let broken = Sent(id: "y", kind: .watchmanFeedback, entity: "watchman_item-abc", params: [:])
        model.receive(rows: [row(other), row(broken)])
        XCTAssertNil(model.state(of: 7))
    }

    /// Not a twin's decision, or already judged: no OK, and a tap does nothing.
    func testNothingToJudge() async {
        for undecidable in [
            WatchmanSession.Decision(itemID: 7, messageID: 91, judgeable: false),
            WatchmanSession.Decision(itemID: 7, messageID: 91, feedback: "ok")
        ] {
            XCTAssertFalse(model.canJudge(undecidable))
            model.approve(undecidable)
            await model.sending?.value
        }
        XCTAssertTrue(sent.isEmpty)
    }
}
