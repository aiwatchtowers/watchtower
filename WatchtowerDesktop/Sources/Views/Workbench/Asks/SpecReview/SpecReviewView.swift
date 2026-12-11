import SwiftUI
import WatchtowerCore

/// The spec review screen of a review ask (spec 2026-10-25 §7): the header
/// (title, the reviewer's state, **Read the spec**, **Re-run reviewer**),
/// then Summary → Read by chapter → Answer over the reviewer's findings, shaped
/// like Deep review. While the reviewer has no result the body is its
/// status page; **Read the spec** (the classic view) is always one click away.
/// `askContext` is the ask's own header (summary, focus points, what
/// changed), shown on Summary; its questions sit above the footer's verdicts
/// (`SpecReviewQuestionsPanel`).
struct SpecReviewView<AskContext: View>: View {
    let model: SpecReviewModel
    let onReadSpec: () -> Void
    @ViewBuilder let askContext: () -> AskContext

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
            if model.isLoop {
                loopBody
            } else if let result = SpecReviewPresentation.reviewedResult(model.row) {
                stepPicker(loop: false, trailing: SpecReviewPresentation.progressLine(model))
                Divider()
                phaseBody(result)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                Divider()
                // The header carries Read the spec.
                SpecReviewStatusView(model: model, style: .page)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(SpecReviewPresentation.title(docName: model.docName)).font(.headline)
                if let line = SpecReviewPresentation.statusLine(model.row) {
                    Text(line).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                }
                if let error = model.lastError {
                    Text(error).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: Spacing.regular)
            if model.row != nil, !model.isReviewerActive, !model.isLoop {
                Button("Re-run reviewer") { Task { await model.runReviewer(force: true) } }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .help("Run the reviewer again; your marks on findings it finds again are kept")
            }
            Button("Read the spec", action: onReadSpec)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
                .help("Open the document with margin comments")
        }
    }

    /// A finished author loop (spec 2026-10-26 §6): **Answer** (the
    /// disputes, the author's fixes, Approve) first, then Summary and the
    /// chapters to read, with no marks. Without a readable result there is
    /// only Answer.
    @ViewBuilder
    private var loopBody: some View {
        if let result = SpecReviewPresentation.reviewedResult(model.row) {
            stepPicker(loop: true, trailing: model.row.flatMap(SpecReviewSummary.loopLine))
            Divider()
            Group {
                switch model.phase {
                case .wrapup: SpecReviewLoopView(model: model)
                case .meaning:
                    SpecReviewMeaningView(model: model, result: result, askContext: askContext, onReadSpec: onReadSpec)
                case .chapters: SpecReviewChaptersView(model: model)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            Divider()
            SpecReviewLoopView(model: model)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    /// The step picker with its progress line beside it, in the plain flow
    /// and in a finished loop alike (only the step order differs).
    private func stepPicker(loop: Bool, trailing: String?) -> some View {
        HStack(spacing: Spacing.cozy) {
            KitSegmentedPicker(
                title: "Step",
                selection: Binding(get: { model.phase }, set: { model.phase = $0 }),
                segments: SpecReviewPresentation.phases(loop: loop).map { KitSegment(value: $0.phase, title: $0.title) }
            )
            if let trailing {
                Text(trailing)
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.bottom, Spacing.regular)
    }

    @ViewBuilder
    private func phaseBody(_ result: SpecReviewResult) -> some View {
        switch model.phase {
        case .meaning: SpecReviewMeaningView(model: model, result: result, askContext: askContext, onReadSpec: onReadSpec)
        case .chapters: SpecReviewChaptersView(model: model)
        case .wrapup: SpecReviewWrapUpView(model: model, result: result)
        }
    }
}

extension SpecReviewView where AskContext == EmptyView {
    init(model: SpecReviewModel, onReadSpec: @escaping () -> Void) {
        self.init(model: model, onReadSpec: onReadSpec) { EmptyView() }
    }
}

/// The way forward at the foot of a step, as in Deep review: Summary →
/// Read by chapter → Answer.
struct SpecReviewNextStepButton: View {
    let model: SpecReviewModel

    var body: some View {
        if let next = SpecReviewPresentation.nextStep(model.phase, loop: model.isLoop) {
            HStack {
                Spacer()
                Button(next.title) { model.phase = next.phase }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
    }
}

/// The screen's strings, badges and groupings, kept out of the views so
/// they are tested (`SpecReviewViewTests`).
enum SpecReviewPresentation {
    /// A badge's colour, named so tests can compare it. On a finding only
    /// its severity is coloured (spec 2026-10-28 §2); the kind and the loop
    /// status are neutral.
    enum Tint: Equatable {
        case success, warning, error, neutral

        var color: Color {
            switch self {
            case .success: Tone.success
            case .warning: Tone.warning
            case .error: Tone.error
            case .neutral: Tone.status("gray")
            }
        }
    }

    struct Badge: Equatable, Hashable {
        let title: String
        let tint: Tint
    }

    /// What the drawer shows for a review ask: the spec review screen, or
    /// the classic view with a strip above it (the reviewer's state, or the
    /// banner offering its findings).
    enum DrawerMode: Equatable {
        /// The first load has not returned: nothing yet, so the classic
        /// view does not flash before the screen.
        case loading
        case review
        case classic(Strip?)
    }

    enum Strip: Equatable {
        case status, banner
    }

    /// `showClassic`: the owner chose **Read the spec**, or the drawer
    /// opened before the reviewer's row existed. A review that finishes
    /// while the classic view is open offers a banner and never replaces
    /// it; a failed or skipped one leaves the classic view below its reason.
    /// A finished author loop (`loop == .owner`) always has its screen,
    /// whatever the reviewer's last status.
    static func drawerMode(row: SpecReviewRow?, showClassic: Bool, loaded: Bool = true) -> DrawerMode {
        guard loaded else { return .loading }
        guard let row else { return .classic(nil) }
        if row.loop == .owner { return showClassic ? .classic(.banner) : .review }
        if reviewedResult(row) != nil { return showClassic ? .classic(.banner) : .review }
        if row.status == .queued || row.status == .running { return showClassic ? .classic(.status) : .review }
        return .classic(.status)
    }

    /// Whether the drawer looks for a spec review: an open review ask of a
    /// spec or a plan (the only documents Go queues a reviewer for), with
    /// the CLI to run it. Any other ask opens straight into its own layout.
    static func applies(kind: OwnerAskKind, docType: String, isOpen: Bool, hasCLI: Bool) -> Bool {
        kind == .review && (docType == "spec" || docType == "plan") && isOpen && hasCLI
    }

    /// The result to review: only a done row's, decoded.
    static func reviewedResult(_ row: SpecReviewRow?) -> SpecReviewResult? {
        guard let row, row.status == .done else { return nil }
        return row.result
    }

    /// The most the questions card's box takes (board #2787): 240 pt, or
    /// a quarter of a short drawer, so the step above keeps most of it;
    /// never under 80 pt, which still shows a question with its options.
    static func questionsCardCap(drawerHeight: CGFloat) -> CGFloat {
        guard drawerHeight > 0 else { return 240 }
        return max(80, min(240, drawerHeight / 4))
    }

    /// The questions panel's title line.
    static func questionsTitle(count: Int, answered: Bool) -> String {
        let noun = count == 1 ? "question" : "questions"
        return answered ? "\(count) \(noun) from the agent · answered" : "\(count) \(noun) from the agent"
    }

    static func title(docName: String) -> String {
        docName.isEmpty ? "Spec review" : "Spec review · \(docName)"
    }

    /// The reviewer's state in one line; nil when there is no row.
    static func statusLine(_ row: SpecReviewRow?) -> String? {
        guard let row else { return nil }
        if let line = SpecReviewSummary.stateLine(row) { return line }
        switch row.status {
        case .queued, .running, .failed, .skipped: return nil
        case .done:
            if row.result == nil { return "The reviewer's result could not be read" }
            return row.model.isEmpty ? "Reviewer finished" : "Reviewer finished · \(row.model)"
        case .unknown: return "Reviewer state is not known to this version of the app"
        }
    }

    /// "2 blockers · 1 major — 9 as agreed · 1 differs · …": the severity
    /// counts lead when the reviewer gave any; zero counts are left out.
    static func countsLine(_ result: SpecReviewResult) -> String {
        let counts = SpecReviewSummary.countsLine(result)
        guard let severities = severityCounts(result) else { return counts }
        return "\(severities) — \(counts)"
    }

    /// "2 blockers · 3 major · 4 minor" over every finding to act on; nil
    /// when none has a severity (an old review, a customised prompt).
    static func severityCounts(_ result: SpecReviewResult) -> String? {
        let all = result.agreements.filter { $0.status != "as_agreed" }.map(\.severity)
            + result.decidedAlone.map(\.severity) + result.blindSpots.map(\.severity)
            + result.checks.filter { $0.answer == "concern" }.map(\.severity)
        let parts: [String] = SpecReviewSeverity.allCases.compactMap { level in
            let n = all.filter { $0 == level }.count
            guard n > 0 else { return nil }
            return level == .blocker ? "\(n) blocker\(n == 1 ? "" : "s")" : "\(n) \(level.rawValue)"
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// The coloured chip of a finding; nil without a severity.
    static func severityBadge(_ severity: SpecReviewSeverity?) -> Badge? {
        switch severity {
        case .blocker: Badge(title: "Blocker", tint: .error)
        case .major: Badge(title: "Major", tint: .warning)
        case .minor: Badge(title: "Minor", tint: .neutral)
        case nil: nil
        }
    }

    /// Items sorted blocker, major, minor, none; stable within a level.
    static func sortedBySeverity<T>(_ items: [T], _ severity: (T) -> SpecReviewSeverity?) -> [T] {
        func rank(_ item: T) -> Int {
            severity(item).flatMap { SpecReviewSeverity.allCases.firstIndex(of: $0) } ?? SpecReviewSeverity.allCases.count
        }
        let indexed = items.enumerated().map { (rank: rank($0.element), offset: $0.offset, element: $0.element) }
        let sorted = indexed.sorted { $0.rank != $1.rank ? $0.rank < $1.rank : $0.offset < $1.offset }
        return sorted.map(\.element)
    }

    /// An agreement's kind chip: As agreed stays green (it is not a
    /// finding); the others are neutral, their colour is the severity's.
    static func agreementBadge(status: String) -> Badge {
        switch status {
        case "as_agreed": Badge(title: "As agreed", tint: .success)
        case "differs": Badge(title: "Differs", tint: .neutral)
        case "missing": Badge(title: "Missing", tint: .neutral)
        default: Badge(title: status.isEmpty ? "Agreement" : status, tint: .neutral)
        }
    }

    /// A finding's kind chip, neutral beside its severity chip.
    static func badge(for finding: SpecReviewChapterFinding) -> Badge {
        switch finding {
        case let .agreement(f): agreementBadge(status: f.status)
        case .decidedAlone: Badge(title: "Decided alone", tint: .neutral)
        case .blindSpot: Badge(title: "Blind spot", tint: .neutral)
        case let .fromDiscussion(f): threadFindingBadge(kind: f.kind)
        }
    }

    /// A thread finding's kind chip (`differs`, `missing`, `decided_alone`,
    /// `blind_spot`); one this build does not know reads "Finding".
    static func threadFindingBadge(kind: String) -> Badge {
        switch kind {
        case "differs", "missing": agreementBadge(status: kind)
        case "decided_alone": Badge(title: "Decided alone", tint: .neutral)
        case "blind_spot": Badge(title: "Blind spot", tint: .neutral)
        default: Badge(title: "Finding", tint: .neutral)
        }
    }

    static func checkBadge(answer: String) -> Badge {
        switch answer {
        case "ok": Badge(title: "OK", tint: .success)
        case "concern": Badge(title: "Concern", tint: .neutral)
        case "n/a": Badge(title: "N/A", tint: .neutral)
        default: Badge(title: answer.isEmpty ? "—" : answer, tint: .neutral)
        }
    }

    static func verdictBadge(_ verdict: String) -> Badge {
        switch verdict {
        case "matches": Badge(title: "Matches", tint: .success)
        case "narrowed": Badge(title: "Narrowed", tint: .warning)
        case "differs": Badge(title: "Differs", tint: .error)
        default: Badge(title: verdict.isEmpty ? "No verdict" : verdict, tint: .neutral)
        }
    }

    /// A chapter row's badges with their counts: each finding (As agreed
    /// left out) and each concern counts under its severity, or under its
    /// neutral kind without one; severities first, most serious first.
    static func chapterBadges(_ chapter: SpecReviewChapterVM) -> [(badge: Badge, count: Int)] {
        var order: [Badge] = []
        var counts: [Badge: Int] = [:]
        func count(_ badge: Badge) {
            if counts[badge] == nil { order.append(badge) }
            counts[badge, default: 0] += 1
        }
        for finding in chapter.findings {
            let kind = badge(for: finding)
            if kind.tint == .success { continue }
            count(severityBadge(finding.severity) ?? kind)
        }
        for check in chapter.checks where check.answer == "concern" {
            count(severityBadge(check.severity) ?? checkBadge(answer: "concern"))
        }
        let severities = SpecReviewSeverity.allCases.compactMap(severityBadge)
        let ranked = severities.filter { counts[$0] != nil } + order.filter { !severities.contains($0) }
        return ranked.map { ($0, counts[$0] ?? 0) }
    }

    /// A note that is only a reference ("D4.", "ask #12", "#7") says nothing
    /// the source quote's label cannot: it is hidden and its id returned.
    static func reviewerNote(_ note: String) -> (shown: String?, refLabel: String?) {
        let trimmed = note.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return (nil, nil) }
        let pattern = #"^(D\d+|ask #\d+|#\d+)\.?$"#
        guard trimmed.range(of: pattern, options: .regularExpression) != nil else { return (note, nil) }
        return (nil, trimmed.hasSuffix(".") ? String(trimmed.dropLast()) : trimmed)
    }

    /// The quotes a card shows, source first, then the document's words (the
    /// anchor's), the latter only when they differ. A source equal to the
    /// anchor is dropped and its label goes on the kept quote; an agreement
    /// with no anchor shows the source alone. An id-only reviewer note ("D4")
    /// rides on the source's label, unless that label already carries it.
    static func cardQuotes(for finding: SpecReviewChapterFinding) -> [(label: String, quote: String)] {
        let ref = reviewerNote(finding.reviewerNote).refLabel
        func labelled(_ label: String) -> String {
            guard let ref, !endsWithToken(label, ref) else { return label }
            return "\(label) · \(ref)"
        }
        var anchor: (label: String, quote: String)?
        if let a = finding.anchor, !a.quote.isEmpty {
            anchor = (a.heading.isEmpty ? "The document says" : "The document says · \(a.heading)", a.quote)
        }
        if let source = finding.sourceQuote, !source.quote.isEmpty {
            if let anchor, anchor.quote != source.quote {
                return [(labelled(source.label), source.quote), anchor]
            }
            return [(labelled(source.label), anchor?.quote ?? source.quote)]
        }
        return anchor.map { [(labelled($0.label), $0.quote)] } ?? []
    }

    /// True when `label` ends with `token` as a whole word: the character
    /// before it is whitespace, or the label is the token ("RAID4" has no "D4").
    private static func endsWithToken(_ label: String, _ token: String) -> Bool {
        guard label.hasSuffix(token) else { return false }
        let head = label.dropLast(token.count)
        return head.isEmpty || head.last?.isWhitespace == true
    }

    /// The compact row's first button: Discuss opens a thread; where the
    /// screen has none it is Comment, as on the card's own controls.
    static func discussTitle(hasThreads: Bool) -> String { hasThreads ? "Discuss" : "Comment" }

    /// An As agreed finding is one row, not a card.
    static func isCompact(_ finding: SpecReviewChapterFinding) -> Bool {
        cardKind(for: finding) == .asAgreed
    }

    /// The label over an agreement's source quote. Only the owner's own
    /// words are "What you said"; anything else is named by where it came from.
    static func sourceLabel(_ source: SpecReviewResult.Source) -> String {
        let ref = refLabel(source.ref)
        if source.speaker == "owner" { return ref.map { "What you said · \($0)" } ?? "What you said" }
        let kind: String = switch source.kind {
        case "conversation": "The agent said"
        case "ask": "Ask"
        case "target": "Target"
        case "comment": "Comment"
        case "decisions": "Decisions"
        case "spec": "Spec"
        case "": "Source"
        default: source.kind.capitalized
        }
        return ref.map { "\(kind) · \($0)" } ?? kind
    }

    /// The label over the idea's quote: "Your idea" only for the owner's own words.
    static func ideaLabel(_ idea: SpecReviewResult.Idea) -> String {
        guard let source = idea.ownerSource else { return "The idea" }
        return source.speaker == "owner" ? "Your idea" : "The idea · \(sourceLabel(source))"
    }

    /// `ask:571` reads "ask #571", `target:12` "target #12"; other refs are not shown.
    private static func refLabel(_ ref: String) -> String? {
        let parts = ref.split(separator: ":", maxSplits: 1)
        guard parts.count == 2, ["ask", "target", "comment"].contains(parts[0]), Int(parts[1]) != nil else { return nil }
        return "\(parts[0]) #\(parts[1])"
    }

    /// Meaning's notes: what the reviewer could not see or kept back.
    static func notes(row: SpecReviewRow?, result: SpecReviewResult) -> [String] {
        var out = result.notes
        let dropped = max(result.dropped, row?.dropped ?? 0)
        if dropped > 0 {
            out.append("\(dropped) finding\(dropped == 1 ? " was" : "s were") dropped: the quote was not found in its source.")
        }
        if !result.codeRead { out.append("The reviewer did not read the code.") }
        return out
    }

    @MainActor static func progressLine(_ model: SpecReviewModel) -> String {
        let chapters = model.chapters
        let viewed = chapters.filter(\.viewed).count
        let unmarked = model.unmarkedCount
        let marks = unmarked == 0 ? "all marked" : "\(unmarked) not marked"
        return "\(viewed)/\(chapters.count) chapters viewed · \(marks)"
    }

    /// The steps of the screen: Summary, Read by chapter, Answer. A finished
    /// loop opens on Answer (the `.wrapup` slot), then Summary and chapters.
    static func phases(loop: Bool) -> [(phase: ReviewPhase, title: String)] {
        loop
            ? [(.wrapup, "1 Answer"), (.meaning, "2 Summary"), (.chapters, "3 Read by chapter")]
            : [(.meaning, "1 Summary"), (.chapters, "2 Read by chapter"), (.wrapup, "3 Answer")]
    }

    static func nextStep(_ phase: ReviewPhase, loop: Bool = false) -> (phase: ReviewPhase, title: String)? {
        switch phase {
        case .meaning: (.chapters, "Next: Read by chapter →")
        case .chapters: loop ? (.wrapup, "Back to Answer →") : (.wrapup, "Next: Answer →")
        case .wrapup: nil
        }
    }

    /// Whether a drawer field's own ⌘↩ / ⌘⇧↩ answers the ask: never while
    /// the spec review screen is up, where the verdicts go by the key
    /// catcher alone (no field focused) and a comment editor keeps ⌘↩.
    static func fieldAnswersAsk(screenUp: Bool) -> Bool { !screenUp }

    /// The verdict a key names: ⌘⇧↩ Request changes, ⌘↩ Approve; nil
    /// when that button is off.
    static func keyVerdict(shift: Bool, canSend: Bool, canApprove: Bool) -> OwnerAskAnswer.Verdict? {
        if shift { return canSend ? .changes : nil }
        return canApprove ? .approved : nil
    }

    /// A loop card's neutral chip: the finding's kind and where it stands —
    /// the reviewer kept it after the author's fix (Disputed), the author
    /// disagreed and the loop ended (Not settled), a fix nobody checked
    /// (Fix not checked), or a finding the author never saw an answer for
    /// (New in round N). Colour is the severity chip's.
    static func loopBadge(_ entry: SpecReviewLedgerEntry) -> Badge {
        let state: String
        if entry.verdict != "unsettled" {
            state = "Disputed"
        } else {
            switch entry.item.reply?.reply {
            case "disagree": state = "Not settled"
            case "fixed": state = "Fix not checked"
            default: state = "New in round \(max(entry.item.round, 1))"
            }
        }
        let kind = loopKindTitle(entry.item.kind)
        return Badge(title: kind.map { "\($0) · \(state)" } ?? state, tint: .neutral)
    }

    /// The kind of a loop item in words; nil for one this build does not know.
    static func loopKindTitle(_ kind: String) -> String? {
        switch kind {
        case "agreement": "Agreement"
        case "decided_alone": "Decided alone"
        case "blind_spot": "Blind spot"
        case "check": "Concern"
        case "owner_comment": "Your item"
        default: nil
        }
    }

    /// The reviewer's argument: on a dispute its answer to the author's
    /// reply (the verdict note), else the finding's own note — never a
    /// loop-end line such as "Not settled in 3 rounds".
    static func reviewerPosition(_ entry: SpecReviewLedgerEntry) -> String? {
        let verdict = entry.verdictNote.trimmingCharacters(in: .whitespacesAndNewlines)
        let own = entry.item.note.trimmingCharacters(in: .whitespacesAndNewlines)
        if entry.verdict == "disputed", !verdict.isEmpty { return verdict }
        return own.isEmpty ? nil : own
    }

    /// Why an unsettled card is still open: the loop-end note (the cap, a
    /// fix not checked, Show Now); nil on a dispute, when it only repeats
    /// the author's reason or the reviewer's argument, or when it is the
    /// stalled loop's line (`SpecReviewLoop.endLine` says it once).
    static func loopStatus(_ entry: SpecReviewLedgerEntry) -> String? {
        guard entry.verdict == "unsettled" else { return nil }
        let note = entry.verdictNote.trimmingCharacters(in: .whitespacesAndNewlines)
        if note.isEmpty || note == authorReason(entry) || note == reviewerPosition(entry) { return nil }
        // A stalled loop's line is the screen's end line, shown once above.
        if note == SpecReviewLoop.stalledNote { return nil }
        return note
    }

    /// The author's reason (its last reply's note); nil when it gave none.
    static func authorReason(_ entry: SpecReviewLedgerEntry) -> String? {
        let note = entry.item.reply?.note.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return note.isEmpty ? nil : note
    }

    /// "Round 2": the round the fix was confirmed in.
    static func fixRound(_ entry: SpecReviewLedgerEntry) -> String {
        "Round \(entry.settled > 0 ? entry.settled : entry.item.round)"
    }

    /// The author's note on a fix, or "no note".
    static func fixNote(_ entry: SpecReviewLedgerEntry) -> String {
        authorReason(entry) ?? "no note"
    }

    struct WrapUpItem: Equatable, Identifiable {
        let key: String
        let text: String
        let chapter: String
        var id: String { key }
    }

    struct WrapUpGroup: Equatable, Identifiable {
        let title: String
        let items: [WrapUpItem]
        var id: String { title }
    }

    /// Wrap-up's lists, in order: As agreed, Differs, Missing, Other (an
    /// agreement status this build does not know), Decided alone, Blind
    /// spots, Concerns (checks that raised one), From discussion (findings
    /// the owner added from a thread). Empty groups are left out.
    static func wrapUpGroups(
        _ result: SpecReviewResult, threadFindings: [SpecReviewProposedFinding] = []
    ) -> [WrapUpGroup] {
        func agreements(_ pick: (String) -> Bool) -> [WrapUpItem] {
            result.agreements.filter { pick($0.status) }.map { WrapUpItem(key: $0.key, text: $0.text, chapter: $0.chapter) }
        }
        let known: Set = ["as_agreed", "differs", "missing"]
        let groups = [
            WrapUpGroup(title: "As agreed", items: agreements { $0 == "as_agreed" }),
            WrapUpGroup(title: "Differs", items: agreements { $0 == "differs" }),
            WrapUpGroup(title: "Missing", items: agreements { $0 == "missing" }),
            WrapUpGroup(title: "Other", items: agreements { !known.contains($0) }),
            WrapUpGroup(title: "Decided alone", items: result.decidedAlone.map {
                WrapUpItem(key: $0.key, text: $0.text, chapter: $0.chapter)
            }),
            WrapUpGroup(title: "Blind spots", items: result.blindSpots.map {
                WrapUpItem(key: $0.key, text: $0.text, chapter: $0.chapter)
            }),
            WrapUpGroup(title: "Concerns", items: result.checks.filter { $0.answer == "concern" }.map {
                WrapUpItem(key: $0.key, text: $0.question, chapter: $0.chapter)
            }),
            WrapUpGroup(title: "From discussion", items: threadFindings.map {
                WrapUpItem(key: $0.key, text: $0.headline, chapter: $0.chapter)
            })
        ]
        return groups.filter { !$0.items.isEmpty }
    }

    // MARK: - Per-kind cards and the summary (spec 2026-11-08)

    /// What a chapter's finding card is, for its buttons: an agreement
    /// the document matches has nothing to fix; one added from a thread
    /// wears **From discussion**.
    static func cardKind(for finding: SpecReviewChapterFinding) -> SpecReviewCardKind {
        switch finding {
        case let .agreement(f) where f.status == "as_agreed": .asAgreed
        case .fromDiscussion: .fromDiscussion
        default: .actionable
        }
    }

    /// A check's card: a concern is fixable, an answered one is something
    /// to verify; nil for one the reviewer found not applicable (no buttons).
    static func checkCardKind(answer: String) -> SpecReviewCardKind? {
        switch answer {
        case "concern": .actionable
        case "n/a": nil
        default: .checkToVerify
        }
    }

    /// The label of an `ok` mark: **Checked** on a check to verify, else
    /// **Skip** (also on a card with no buttons, nil).
    static func okLabel(_ kind: SpecReviewCardKind?) -> String {
        kind == .checkToVerify ? "Checked" : "Skip"
    }

    static let fromDiscussionBadge = Badge(title: "From discussion", tint: .neutral)

    /// A proposed finding's neutral chip: "Proposed · <kind>".
    static func proposedBadge(_ finding: SpecReviewProposedFinding) -> Badge {
        let known: Set = ["differs", "missing", "decided_alone", "blind_spot"]
        guard known.contains(finding.kind) else { return Badge(title: "Proposed", tint: .neutral) }
        return Badge(title: "Proposed · \(threadFindingBadge(kind: finding.kind).title)", tint: .neutral)
    }

    struct ThesisGroup: Equatable {
        let title: String
        let systemImage: String
        let theses: [SpecReviewResult.Thesis]
    }

    /// The summary's theses grouped by kind, in the spec's order; a kind
    /// this build does not know goes to Other. Empty groups are left out.
    static func thesisGroups(_ theses: [SpecReviewResult.Thesis]) -> [ThesisGroup] {
        let known: [(kind: String, title: String, image: String)] = [
            ("goal", "Goals", "target"),
            ("decision", "Key decisions", "checkmark.seal"),
            ("owner_change", "What changes for you", "person.crop.circle"),
            ("non_goal", "Not in scope", "minus.circle"),
            ("risk", "Risks", "exclamationmark.triangle")
        ]
        let kinds = Set(known.map(\.kind))
        let groups = known.map { k in
            ThesisGroup(title: k.title, systemImage: k.image, theses: theses.filter { $0.kind == k.kind })
        } + [ThesisGroup(title: "Other", systemImage: "ellipsis.circle", theses: theses.filter { !kinds.contains($0.kind) })]
        return groups.filter { !$0.theses.isEmpty }
    }
}
