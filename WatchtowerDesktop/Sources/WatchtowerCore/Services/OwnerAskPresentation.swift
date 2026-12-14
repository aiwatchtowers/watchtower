import Foundation
import WatchtowerChatText

/// What the ask views show (spec 2026-10-03 Part 8): the answer bar's
/// buttons and when they act, the check summary, the drawer's "k of N", a
/// closed ask's status. Pure.
package enum OwnerAskPresentation {
    /// One answer button. A review's two carry the verdict they answer with.
    package struct AnswerAction: Equatable, Sendable {
        package let label: String
        package let verdict: OwnerAskAnswer.Verdict?
        package let isPrimary: Bool

        package init(label: String, verdict: OwnerAskAnswer.Verdict?, isPrimary: Bool) {
            self.label = label
            self.verdict = verdict
            self.isPrimary = isPrimary
        }
    }

    /// The answer bar's buttons for `ask`, in the bar's order (the primary
    /// last). An open verdict-optional review (`OwnerAsk.isVerdictOptional`,
    /// board #1260) offers Request changes and Send answer, which sends no
    /// verdict, instead of Approve; every other ask its kind's buttons.
    package static func answerActions(for ask: OwnerAsk) -> [AnswerAction] {
        if ask.isOpen, ask.isVerdictOptional {
            return [AnswerAction(label: "Request changes", verdict: .changes, isPrimary: false),
                    AnswerAction(label: "Send answer", verdict: nil, isPrimary: true)]
        }
        return switch ask.kind {
        case .review:
            [AnswerAction(label: "Request changes", verdict: .changes, isPrimary: false),
             AnswerAction(label: "Approve", verdict: .approved, isPrimary: true)]
        case .check: [AnswerAction(label: "Send", verdict: nil, isPrimary: true)]
        case .question: [AnswerAction(label: "Answer", verdict: nil, isPrimary: true)]
        // A folder suggestion is answered on its own card (Put on Bench, Not
        // Now, Never for This Folder), never with a plain answer.
        case .folder: []
        }
    }

    /// "N not checked" over a check's Send: the items still unmarked
    /// (they go as Didn't check; it does not block — spec 2026-10-03
    /// Part 3, board #502); nil when there are none or `ask` is no check.
    package static func notChecked(_ ask: OwnerAsk, draft: OwnerAskDraft) -> String? {
        guard ask.kind == .check else { return nil }
        let unmarked = ask.payload.checklist.filter { draft.checks[$0.id] == nil }.count
        return unmarked > 0 ? "\(unmarked) not checked" : nil
    }

    /// A check item's buttons (board #502): what the owner found, with its
    /// SF Symbol; the stored values stay `ok`/`broken`/`skipped`.
    package struct CheckStateOption: Sendable {
        package let state: OwnerAskAnswer.CheckState
        package let label: String
        package let icon: String
    }

    package static let checkStates: [CheckStateOption] = [
        CheckStateOption(state: .ok, label: "Works", icon: "checkmark"),
        CheckStateOption(state: .broken, label: "Doesn't work", icon: "xmark"),
        CheckStateOption(state: .skipped, label: "Didn't check", icon: "minus")
    ]

    /// The answer button a key presses (owner ask #90): ⌘↩ the primary
    /// one — a review's Approve (Send answer on a verdict-optional one), a
    /// check's Send, a question's Answer — and
    /// ⌘⇧↩ (`shift`) a review's Request changes; nil when the key names no
    /// button of `ask`. Never inferred from the draft: whether it can
    /// answer is still `canAnswer`'s.
    package static func keyAction(for ask: OwnerAsk, shift: Bool) -> AnswerAction? {
        answerActions(for: ask).first { $0.isPrimary != shift }
    }

    /// The key that presses `action`, for its button's help.
    package static func keyLabel(_ action: AnswerAction) -> String {
        action.isPrimary ? "⌘↩" : "⌘⇧↩"
    }

    /// `draft` as `action` sends it: on a review the button's verdict
    /// replaces the draft's — none for Send answer, so a verdict left by an
    /// earlier Request changes press does not go with it. Any other kind's
    /// draft is unchanged.
    package static func draft(_ draft: OwnerAskDraft, for ask: OwnerAsk, with action: AnswerAction) -> OwnerAskDraft {
        guard ask.kind == .review else { return draft }
        var draft = draft
        draft.verdict = action.verdict
        return draft
    }

    /// Whether `action` may answer `ask` from `draft` now: the ask still
    /// open, no answer being written, and — with the button's verdict — an
    /// answer Go's reader takes (`OwnerAskDraft.problem`). A check answers
    /// with items left unmarked.
    package static func canAnswer(_ ask: OwnerAsk, draft: OwnerAskDraft, with action: AnswerAction, answering: Bool) -> Bool {
        guard ask.isOpen, !answering else { return false }
        return Self.draft(draft, for: ask, with: action).isAnswerable(for: ask)
    }

    /// Why `action` cannot answer an open `ask` from `draft`, in the owner's
    /// words; nil when it can (or the ask is closed).
    package static func blocker(_ ask: OwnerAsk, draft: OwnerAskDraft, with action: AnswerAction) -> String? {
        guard ask.isOpen, let problem = Self.draft(draft, for: ask, with: action).problem(for: ask) else { return nil }
        switch problem {
        case .brokenWithoutNote: return "Say what happened on each item that doesn't work"
        case .noteTooLong: return "Shorten the note to \(OwnerAskAnswerProblem.maxNoteRunes) characters"
        case .questionUnanswered, .emptyQuestionAnswer: return "Answer every question"
        case .verdictRequired: return "Choose Approve or Request changes"
        default: return "This answer cannot be sent: \(problem.message)"
        }
    }

    /// "Works 1 · Doesn't work 1": the marks of the payload's items by
    /// their button labels, empty counts left out; the unmarked ones are
    /// `notChecked`'s.
    package static func checkSummary(_ items: [OwnerAskCheckItem], marks: [String: OwnerAskAnswer.CheckState]) -> String {
        let states = items.compactMap { marks[$0.id] }
        let parts = checkStates.compactMap { option in
            let count = states.filter { $0 == option.state }.count
            return count > 0 ? "\(option.label) \(count)" : nil
        }
        return parts.joined(separator: " · ")
    }

    /// The drawer's place in the stack, "k of N".
    package static func positionLabel(_ position: Int, of count: Int) -> String {
        "\(position) of \(count)"
    }

    /// What became of an ask; a superseded one names the round that replaced
    /// it (`OwnerAskQueries.replacements`).
    package static func askStatusLine(_ ask: OwnerAsk, replacedBy: Int64?) -> String {
        if ask.answer?.dismissed == true { return "Dismissed" }
        return switch ask.status {
        case .open: "Waiting for you"
        case .answered: "Answered"
        case .delivered: "Delivered"
        case .withdrawn:
            if ask.withdrawnReason == "superseded" {
                replacedBy.map { "replaced by #\($0)" } ?? "replaced by a newer ask"
            } else {
                "withdrawn by the agent"
            }
        }
    }

    /// A folder suggestion's next step in "Waiting for you".
    package static let folderNextStep = FolderSuggestionPresentation.putOnBench

    /// A "Waiting for you" row's next step (board #366): "Review doc",
    /// "Answer 2 questions", "Run 1 check".
    package static func nextStep(for ask: OwnerAsk) -> String {
        switch ask.kind {
        case .review: "Review doc"
        case .question: counted("Answer", ask.payload.questions.count, "question")
        case .check: counted("Run", ask.payload.checklist.count, "check")
        case .folder: folderNextStep
        }
    }

    /// "Answer 1 question", "Answer 3 questions"; the bare verb and plural
    /// noun when there are none (a payload Go would not file).
    private static func counted(_ verb: String, _ count: Int, _ noun: String) -> String {
        switch count {
        case 0: "\(verb) \(noun)s"
        case 1: "\(verb) 1 \(noun)"
        default: "\(verb) \(count) \(noun)s"
        }
    }

    /// The line under the title on an `ask #N` link's hover card (board
    /// #500): "#12 · Check · Waiting for you".
    package static func linkCardDetail(_ ask: OwnerAsk) -> String {
        ["#\(ask.id)", askKindLabel(ask.kind), askStatusLine(ask, replacedBy: nil)].joined(separator: " · ")
    }

    /// The caption of an ask raised from the agent's terminal question
    /// (spec 2026-10-10 Part 9.1): "From chat · 12 min", its age in whole
    /// minutes and "<1 min" under a minute — a stamp ahead of `now` (another
    /// clock) included. Nil when `askedAt` is no `agent_state_at` stamp, as
    /// on an ask the agent filed.
    package static func chatMark(askedAt: String, now: Date) -> String? {
        guard let asked = SessionAgentStatus.parseStamp(askedAt) else { return nil }
        let minutes = Int(now.timeIntervalSince(asked) / 60)
        return minutes < 1 ? "From chat · <1 min" : "From chat · \(minutes) min"
    }

    /// An ask's summary as the drawer's header card shows it: `body` in the
    /// bubble (none when empty) and, under it, `reason` as a caption.
    package struct SummaryParts: Equatable, Sendable {
        package let body: String
        package let reason: String?

        /// Nothing for the header card to show from the summary.
        package var isEmpty: Bool { body.isEmpty && reason == nil }
    }

    /// The summary split for the drawer. An ask Watchtower raised from the
    /// agent's terminal question (`origin: chat`, Go's `escalatedAsk`) ends
    /// with a reason line (`escalateReasonLine`); that line becomes the
    /// caption. The rest is the agent's context — or, on an ask raised before
    /// the context existed, the question itself.
    ///
    /// The question is shown once in full, on the question card: the drawer
    /// header keeps the title (Go's `escalatedTitle`: the question's start on
    /// one line without inline Markdown marks, at most 120 runes, cut again by the header's line limit), and the bubble drops
    /// every paragraph — else every line — that is a question's text or the
    /// title, whitespace aside — the whole rest first, as a full request's
    /// several paragraphs are one question. Every other ask's summary is
    /// shown as written.
    package static func summaryParts(for ask: OwnerAsk) -> SummaryParts {
        guard ask.origin == .chat else { return SummaryParts(body: ask.summary, reason: nil) }
        var lines = ask.summary.replacingOccurrences(of: "\r\n", with: "\n").components(separatedBy: "\n")
        while let last = lines.last, last.trimmingCharacters(in: .whitespaces).isEmpty { lines.removeLast() }
        var reason: String?
        if let last = lines.last?.trimmingCharacters(in: .whitespaces), isChatReasonLine(last) {
            reason = last
            lines.removeLast()
        }
        let repeats = Set((ask.payload.questions.map(\.question) + [ask.title]).map(normalisedText).filter { !$0.isEmpty })
        let isRepeat = { (text: String) in repeats.contains(normalisedText(text)) }
        // A recorded full request's whole text, in the summary of an ask raised
        // before #1202 (Go's `escalatedSummary` now writes the reason line
        // alone): its paragraphs alone are no question, the text as one is.
        if isRepeat(lines.joined(separator: "\n")) { return SummaryParts(body: "", reason: reason) }
        let paragraphs = lines.joined(separator: "\n").components(separatedBy: "\n\n").compactMap { paragraph -> String? in
            if isRepeat(paragraph) { return nil }
            let kept = paragraph.components(separatedBy: "\n").filter { !isRepeat($0) }
            return kept.allSatisfy { $0.trimmingCharacters(in: .whitespaces).isEmpty } ? nil : kept.joined(separator: "\n")
        }
        let body = paragraphs.joined(separator: "\n\n").trimmingCharacters(in: .whitespacesAndNewlines)
        return SummaryParts(body: body, reason: reason)
    }

    /// Go's three reason lines (`escalateReasonLine`), exactly.
    private static func isChatReasonLine(_ line: String) -> Bool {
        if line == "Asked in the terminal; you left the session." || line == "Asked in the terminal while you were away." {
            return true
        }
        let prefix = "Asked in the terminal; no answer for ", suffix = " min."
        guard line.hasPrefix(prefix), line.hasSuffix(suffix), line.count > prefix.count + suffix.count else { return false }
        let minutes = line.dropFirst(prefix.count).dropLast(suffix.count)
        return minutes.allSatisfy(\.isASCII) && minutes.allSatisfy(\.isNumber)
    }

    /// Words joined by single spaces: two texts that differ only in their
    /// whitespace compare equal.
    private static func normalisedText(_ text: String) -> String {
        text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    package static func askKindIcon(_ kind: OwnerAskKind) -> String {
        switch kind {
        case .review: "doc.text.magnifyingglass"
        case .check: "checklist"
        case .question: "questionmark.bubble"
        case .folder: FolderSuggestionPresentation.icon
        }
    }

    package static func askKindLabel(_ kind: OwnerAskKind) -> String {
        switch kind {
        case .review: "Review"
        case .check: "Check"
        case .question: "Question"
        case .folder: "Folder"
        }
    }

    /// A stored answer's question picks, as the question card shows them.
    package static func answerPicks(from answer: OwnerAskAnswer) -> [String: ChatQuestionAnswer.Entry] {
        Dictionary(answer.answers.map { ($0.id, .init(labels: $0.labels, other: $0.other.isEmpty ? nil : $0.other)) }) { first, _ in first }
    }

    /// A stored answer's check marks.
    package static func answerMarks(from answer: OwnerAskAnswer) -> [String: OwnerAskAnswer.CheckState] {
        Dictionary(answer.checklist.map { ($0.id, $0.state) }) { first, _ in first }
    }

    /// A stored answer's notes on check items, the empty ones left out.
    package static func answerNotes(from answer: OwnerAskAnswer) -> [String: String] {
        Dictionary(answer.checklist.filter { !$0.note.isEmpty }.map { ($0.id, $0.note) }) { first, _ in first }
    }

    /// "Changes since #N" as written, or — for one long line of four or
    /// more `; `-joined parts (an agent's run-on summary) — a bullet list,
    /// one part per line (spec 2026-10-28 §3). A short line, prose with one
    /// or two semicolons, or text with a line break stays as it is.
    package static func changesMarkdown(_ text: String) -> String {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.contains("\n"), trimmed.count > 200 else { return text }
        let parts = trimmed.components(separatedBy: "; ")
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
        guard parts.count >= 4 else { return text }
        return parts.map { "- \($0)" }.joined(separator: "\n")
    }
}
