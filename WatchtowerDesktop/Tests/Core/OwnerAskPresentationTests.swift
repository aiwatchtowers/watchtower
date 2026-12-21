import XCTest
import GRDB
@testable import WatchtowerCore

final class OwnerAskPresentationTests: XCTestCase {
    private static let question = #"{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}"#

    private func ask(
        _ kind: OwnerAskKind,
        questions: Bool = false,
        checklist: String = "[]",
        status: String = "open",
        reason: String = "",
        docType: String = ""
    ) throws -> OwnerAsk {
        let payload = #"{"questions":[\#(questions ? Self.question : "")],"checklist":\#(checklist)}"#
        return try OwnerAsk(row: Row([
            "id": 4, "project_id": 1, "level": "full", "origin": "agent", "kind": kind.rawValue, "title": "t", "payload": payload,
            "status": status, "withdrawn_reason": reason, "doc_type": docType
        ]))
    }

    /// Board #366: a "Waiting for you" row's next step by kind, counted.
    func testNextStepPerKindSingularAndPlural() throws {
        let step = { (ask: OwnerAsk) in OwnerAskPresentation.nextStep(for: ask) }
        XCTAssertEqual(step(try ask(.review)), "Review doc")
        XCTAssertEqual(step(try ask(.question, questions: true)), "Answer 1 question")
        XCTAssertEqual(step(try ask(.check, checklist: #"[{"text":"Launch"}]"#)), "Run 1 check")
        XCTAssertEqual(step(try ask(.check, checklist: #"[{"text":"Launch"},{"text":"Quit"}]"#)), "Run 2 checks")
        XCTAssertEqual(step(try ask(.check)), "Run checks", "no items: the verb and the plural noun")
        XCTAssertEqual(step(try ask(.question)), "Answer questions")
        let second = Self.question.replacingOccurrences(of: #""id":"a""#, with: #""id":"b""#)
        let two = try OwnerAsk(row: Row([
            "id": 5, "project_id": 1, "level": "full", "origin": "agent", "kind": "question", "title": "t", "status": "open",
            "payload": #"{"questions":[\#(Self.question),\#(second)]}"#
        ]))
        XCTAssertEqual(step(two), "Answer 2 questions")
    }

    func testAnswerActionsPerKind() throws {
        let labels = { (ask: OwnerAsk) in OwnerAskPresentation.answerActions(for: ask).map(\.label) }
        XCTAssertEqual(labels(try ask(.review)), ["Request changes", "Approve"])
        XCTAssertEqual(labels(try ask(.check)), ["Send"])
        XCTAssertEqual(labels(try ask(.question, questions: true)), ["Answer"])
        XCTAssertEqual(OwnerAskPresentation.answerActions(for: try ask(.review)).map(\.verdict), [.changes, .approved],
                       "a review's buttons carry the verdict they answer with")
        XCTAssertEqual(OwnerAskPresentation.answerActions(for: try ask(.check)).map(\.verdict), [nil])
    }

    /// Board #1260: a review with questions on a doc that is no spec or
    /// plan offers Send answer, with no verdict, instead of Approve.
    func testAnswerActionsOnAVerdictOptionalReview() throws {
        let actions = OwnerAskPresentation.answerActions(for: try ask(.review, questions: true, docType: "other"))
        XCTAssertEqual(actions.map(\.label), ["Request changes", "Send answer"])
        XCTAssertEqual(actions.map(\.verdict), [.changes, nil])
        XCTAssertEqual(actions.map(\.isPrimary), [false, true], "Send answer is the primary, last")
        let labels = { (ask: OwnerAsk) in OwnerAskPresentation.answerActions(for: ask).map(\.label) }
        XCTAssertEqual(labels(try ask(.review, questions: true, docType: "spec")), ["Request changes", "Approve"],
                       "a spec review always needs a verdict")
        XCTAssertEqual(labels(try ask(.review, docType: "other")), ["Request changes", "Approve"],
                       "a review without questions needs a verdict")
    }

    func testKeyActionOnAVerdictOptionalReview() throws {
        let key = { (ask: OwnerAsk, shift: Bool) in OwnerAskPresentation.keyAction(for: ask, shift: shift)?.label }
        let optional = try ask(.review, questions: true, docType: "other")
        XCTAssertEqual(key(optional, false), "Send answer")
        XCTAssertEqual(key(optional, true), "Request changes")
        XCTAssertEqual(key(try ask(.review, docType: "other"), false), "Approve")
        XCTAssertEqual(key(try ask(.check, checklist: #"[{"text":"Launch"}]"#), false), "Send")
        XCTAssertEqual(key(try ask(.question, questions: true), false), "Answer")
    }

    func testBlockerOnAVerdictOptionalReviewNamesUnansweredQuestions() throws {
        let ask = try ask(.review, questions: true, docType: "other")
        let actions = OwnerAskPresentation.answerActions(for: ask)
        var draft = OwnerAskDraft()
        for action in actions {
            XCTAssertEqual(OwnerAskPresentation.blocker(ask, draft: draft, with: action), "Answer every question", action.label)
            XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: false), action.label)
        }
        draft.picks["a"] = .init(labels: ["Yes"])
        for action in actions {
            XCTAssertNil(OwnerAskPresentation.blocker(ask, draft: draft, with: action), action.label)
            XCTAssertTrue(OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: false), action.label)
        }
    }

    /// A review's button replaces the draft's verdict, none included;
    /// another kind's draft is left as it is.
    func testDraftTakesTheButtonsVerdictOnAReviewOnly() throws {
        let review = try ask(.review, questions: true, docType: "other")
        let actions = OwnerAskPresentation.answerActions(for: review)
        var draft = OwnerAskDraft()
        draft.verdict = .changes
        XCTAssertNil(OwnerAskPresentation.draft(draft, for: review, with: try XCTUnwrap(actions.last)).verdict,
                     "Send answer clears a stale verdict")
        XCTAssertEqual(OwnerAskPresentation.draft(OwnerAskDraft(), for: review, with: try XCTUnwrap(actions.first)).verdict, .changes)
        let question = try ask(.question, questions: true)
        let answer = try XCTUnwrap(OwnerAskPresentation.answerActions(for: question).first)
        XCTAssertEqual(OwnerAskPresentation.draft(draft, for: question, with: answer), draft)
    }

    /// Owner ask #90: ⌘↩ presses the primary button, ⌘⇧↩ a review's
    /// Request changes and nothing on the other kinds.
    func testKeyActionPerKind() throws {
        let key = { (ask: OwnerAsk, shift: Bool) in OwnerAskPresentation.keyAction(for: ask, shift: shift) }
        XCTAssertEqual(key(try ask(.review), false)?.verdict, .approved)
        XCTAssertEqual(key(try ask(.review), true)?.verdict, .changes)
        XCTAssertEqual(key(try ask(.question, questions: true), false)?.label, "Answer")
        XCTAssertNil(key(try ask(.question, questions: true), true))
        let check = try ask(.check, checklist: #"[{"text":"Launch"}]"#)
        XCTAssertEqual(key(check, false)?.label, "Send", "the button as the bar shows it")
        XCTAssertNil(key(check, true))
        let review = OwnerAskPresentation.answerActions(for: try ask(.review))
        XCTAssertEqual(review.map(OwnerAskPresentation.keyLabel), ["⌘⇧↩", "⌘↩"])
    }

    func testAQuestionAnswersOnlyOnceEveryQuestionHasAPick() throws {
        let ask = try ask(.question, questions: true)
        let action = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).first)
        var draft = OwnerAskDraft()
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: false))
        draft.picks["a"] = .init(labels: ["Yes"])
        XCTAssertTrue(OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: false))
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: true),
                       "never while an answer is being written")
    }

    func testAReviewNeedsAVerdictWhichItsButtonsGive() throws {
        let ask = try ask(.review, questions: true, docType: "spec")
        let approve = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).last)
        var draft = OwnerAskDraft()
        XCTAssertFalse(draft.isAnswerable(for: ask), "no verdict, no pick")
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: approve, answering: false),
                       "a review's questions still need their picks")
        draft.picks["a"] = .init(labels: ["No"])
        XCTAssertFalse(draft.isAnswerable(for: ask), "the draft alone still has no verdict")
        XCTAssertTrue(OwnerAskPresentation.canAnswer(ask, draft: draft, with: approve, answering: false))
        let plain = OwnerAskPresentation.AnswerAction(label: "Answer", verdict: nil, isPrimary: true)
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: plain, answering: false),
                       "a spec review is never answered without a verdict")
    }

    func testACheckAnswersWithUnmarkedItems() throws {
        let ask = try ask(.check, checklist: #"[{"text":"Launch"},{"text":"Quit"}]"#)
        let send = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).first)
        XCTAssertTrue(OwnerAskPresentation.canAnswer(ask, draft: OwnerAskDraft(), with: send, answering: false))
    }

    func testAClosedAskIsNeverAnswered() throws {
        let ask = try ask(.check, status: "withdrawn", reason: "agent")
        let send = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).first)
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: OwnerAskDraft(), with: send, answering: false))
    }

    /// The marks so far by their button labels; the unmarked items are
    /// "N not checked" over Send, not here.
    func testCheckSummary() {
        let items = ["1", "2", "3", "4"].map { OwnerAskCheckItem(id: $0, text: "step \($0)") }
        XCTAssertEqual(OwnerAskPresentation.checkSummary(items, marks: ["1": .ok, "2": .broken]), "Works 1 · Doesn't work 1")
        XCTAssertEqual(OwnerAskPresentation.checkSummary(items, marks: ["1": .ok, "2": .ok, "3": .skipped, "4": .ok]),
                       "Works 3 · Didn't check 1", "an empty count is left out")
        XCTAssertEqual(OwnerAskPresentation.checkSummary(items, marks: ["gone": .ok]), "",
                       "a mark for an item the payload lacks counts for nothing")
        XCTAssertEqual(OwnerAskPresentation.checkSummary([], marks: [:]), "")
    }

    /// An `ask #N` link's hover card (board #500): under the title, the
    /// number, kind and status.
    func testLinkCardDetailNamesNumberKindAndStatus() throws {
        let ask = try OwnerAsk(row: Row([
            "id": 12, "project_id": 1, "level": "full", "origin": "agent", "kind": "check", "title": "Try the export", "payload": "{}",
            "status": "open", "withdrawn_reason": ""
        ]))
        XCTAssertEqual(OwnerAskPresentation.linkCardDetail(ask), "#12 · Check · Waiting for you")
    }

    func testPositionLabel() {
        XCTAssertEqual(OwnerAskPresentation.positionLabel(2, of: 5), "2 of 5")
    }

    func testStatusLineOfAClosedAsk() throws {
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(try ask(.question, status: "answered"), replacedBy: nil), "Answered")
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(try ask(.question, status: "delivered"), replacedBy: nil), "Delivered")
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(try ask(.question, status: "withdrawn", reason: "agent"), replacedBy: nil),
                       "withdrawn by the agent")
        let superseded = try ask(.review, status: "withdrawn", reason: "superseded")
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(superseded, replacedBy: 12), "replaced by #12")
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(superseded, replacedBy: nil), "replaced by a newer ask")
        XCTAssertEqual(OwnerAskPresentation.askStatusLine(try ask(.question), replacedBy: nil), "Waiting for you")
    }

    /// Board #223: a dismissed ask reads as dismissed, read by its agent or not.
    func testStatusLineOfADismissedAsk() throws {
        for status in ["answered", "delivered"] {
            let dismissed = try OwnerAsk(row: Row([
                "id": 4, "project_id": 1, "level": "full", "origin": "agent", "kind": "check", "title": "t", "payload": "{}",
                "status": status, "answer": try OwnerAskAnswer.dismissal.encoded()
            ]))
            XCTAssertEqual(OwnerAskPresentation.askStatusLine(dismissed, replacedBy: nil), "Dismissed", status)
        }
    }

    func testAStoredAnswerReadsBackAsPicksAndMarks() {
        let answer = OwnerAskAnswer(
            answers: [.init(id: "a", labels: ["Yes"]), .init(id: "b", labels: [], other: "Later")],
            checklist: [.init(id: "1", state: .broken, note: "crashes")]
        )
        XCTAssertEqual(OwnerAskPresentation.answerPicks(from: answer), ["a": .init(labels: ["Yes"]), "b": .init(labels: [], other: "Later")])
        XCTAssertEqual(OwnerAskPresentation.answerMarks(from: answer), ["1": .broken])
        XCTAssertEqual(OwnerAskPresentation.answerNotes(from: answer), ["1": "crashes"])
    }

    /// Board #502: Send stays "Send"; above it "N not checked" counts the
    /// items left unmarked (they go as Didn't check), hidden at zero and on
    /// any other kind.
    func testNotCheckedCountsTheUnmarkedItems() throws {
        let ask = try ask(.check, checklist: #"[{"text":"Launch"},{"text":"Quit"},{"text":"Undo"}]"#)
        var draft = OwnerAskDraft()
        XCTAssertEqual(OwnerAskPresentation.notChecked(ask, draft: draft), "3 not checked")
        draft.checks["1"] = .ok
        XCTAssertEqual(OwnerAskPresentation.notChecked(ask, draft: draft), "2 not checked")
        draft.checks["2"] = .skipped
        draft.checks["3"] = .ok
        XCTAssertNil(OwnerAskPresentation.notChecked(ask, draft: draft), "hidden when every item is marked")
        draft.checks = ["gone": .ok]
        XCTAssertEqual(OwnerAskPresentation.notChecked(ask, draft: draft), "3 not checked",
                       "a mark for an item the payload lacks counts for nothing")
        XCTAssertNil(OwnerAskPresentation.notChecked(try self.ask(.review), draft: OwnerAskDraft()))
    }

    /// Board #502: the buttons name what the owner found — the JSON values
    /// stay `ok`/`broken`/`skipped`.
    func testCheckStatesAreLabelledByWhatTheOwnerFound() {
        XCTAssertEqual(OwnerAskPresentation.checkStates.map(\.state), [.ok, .broken, .skipped])
        XCTAssertEqual(OwnerAskPresentation.checkStates.map(\.label), ["Works", "Doesn't work", "Didn't check"])
        XCTAssertEqual(OwnerAskPresentation.checkStates.map(\.icon), ["checkmark", "xmark", "minus"])
        XCTAssertEqual(OwnerAskPresentation.checkStates.map(\.state.rawValue), ["ok", "broken", "skipped"])
    }

    func testABrokenItemWithoutANoteBlocksSendAndSaysWhy() throws {
        let ask = try ask(.check, checklist: #"[{"text":"Launch"},{"text":"Quit"}]"#)
        let send = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).first)
        var draft = OwnerAskDraft()
        draft.checks["1"] = .broken
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: send, answering: false))
        XCTAssertEqual(OwnerAskPresentation.blocker(ask, draft: draft, with: send), "Say what happened on each item that doesn't work")
        draft.checkNotes["1"] = "crashes on launch"
        XCTAssertTrue(OwnerAskPresentation.canAnswer(ask, draft: draft, with: send, answering: false))
        XCTAssertNil(OwnerAskPresentation.blocker(ask, draft: draft, with: send))
        draft.note = String(repeating: "x", count: 4001)
        XCTAssertFalse(OwnerAskPresentation.canAnswer(ask, draft: draft, with: send, answering: false))
        XCTAssertEqual(OwnerAskPresentation.blocker(ask, draft: draft, with: send), "Shorten the note to 4000 characters")
    }

    /// Spec 2026-10-10 Part 9.1: an ask raised from chat says so with its
    /// age in whole minutes, "<1 min" under a minute.
    func testChatMarkAge() throws {
        let askedAt = "2026-10-10T09:15:00.000Z"
        let asked = try XCTUnwrap(SessionAgentStatus.parseStamp(askedAt))
        func mark(after seconds: TimeInterval) -> String? {
            OwnerAskPresentation.chatMark(askedAt: askedAt, now: asked.addingTimeInterval(seconds))
        }
        XCTAssertEqual(mark(after: 0), "From chat · <1 min")
        XCTAssertEqual(mark(after: 59), "From chat · <1 min")
        XCTAssertEqual(mark(after: 60), "From chat · 1 min")
        XCTAssertEqual(mark(after: 12 * 60), "From chat · 12 min")
        XCTAssertEqual(mark(after: 12 * 60 + 59), "From chat · 12 min", "whole minutes, never rounded up")
        XCTAssertEqual(mark(after: -120), "From chat · <1 min", "a stamp ahead of this clock is a fresh question")
    }

    func testChatMarkOfAnUnparsableStampIsNil() {
        let now = Date()
        XCTAssertNil(OwnerAskPresentation.chatMark(askedAt: "", now: now), "not raised from chat")
        XCTAssertNil(OwnerAskPresentation.chatMark(askedAt: "yesterday", now: now))
        XCTAssertNil(OwnerAskPresentation.chatMark(askedAt: "2026-10-10 09:15:00", now: now), "not the agent_state_at layout")
    }

    func testAnUnpickedQuestionSaysWhy() throws {
        let ask = try ask(.question, questions: true)
        let action = try XCTUnwrap(OwnerAskPresentation.answerActions(for: ask).first)
        XCTAssertEqual(OwnerAskPresentation.blocker(ask, draft: OwnerAskDraft(), with: action), "Answer every question")
    }

    /// "Changes since #N" (spec 2026-10-28 §3): only a long run-on line of
    /// four or more `; `-joined parts becomes a list.
    func testChangesMarkdownSplitsOnlyALongRunOnLine() {
        let long = (1...4).map { "part \($0) " + String(repeating: "x", count: 60) }.joined(separator: "; ")
        XCTAssertEqual(OwnerAskPresentation.changesMarkdown(long).components(separatedBy: "\n").count, 4)
        XCTAssertTrue(OwnerAskPresentation.changesMarkdown(long).hasPrefix("- part 1"))
        let short = "a; b; c; d"
        XCTAssertEqual(OwnerAskPresentation.changesMarkdown(short), short)
        let prose = String(repeating: "word ", count: 50) + "; and then; more"
        XCTAssertEqual(OwnerAskPresentation.changesMarkdown(prose), prose, "two semicolons are prose")
        let lines = long.replacingOccurrences(of: "part 2", with: "part\n2")
        XCTAssertEqual(OwnerAskPresentation.changesMarkdown(lines), lines, "a line break means the author laid it out")
    }
}
