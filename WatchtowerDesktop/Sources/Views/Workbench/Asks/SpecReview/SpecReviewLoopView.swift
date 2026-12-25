import ChatUI
import SwiftUI
import WatchtowerCore

/// A finished reviewer↔author loop, the owner's turn (spec 2026-10-26 §6):
/// why the loop ended early when it did, **Disputed** on top — each card
/// with **Reviewer is right** / **Author is right** and an optional
/// comment —, **Not answered by the author** (findings the loop ended on:
/// **Fix** / **Skip**), **Fixed by the author** folded with **Reopen**, then the note.
/// The verdicts — **Request changes (N)** with the **Fix**, **Reviewer is
/// right**, **Reopen** and **Comment** marks, or **Approve** when nothing
/// goes back — sit in the drawer's footer (`SpecReviewVerdictButtons`).
struct SpecReviewLoopView: View {
    let model: SpecReviewModel
    @State private var fixesExpanded: Bool

    init(model: SpecReviewModel) {
        self.model = model
        // The owner's own items that the author fixed are shown, not folded
        // (spec 2026-11-08 §1: whether each of their items was fixed).
        _fixesExpanded = State(initialValue: model.fixes.contains { $0.item.isOwners })
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.large) {
                if let line = model.row.flatMap(SpecReviewLoop.endLine) {
                    Label(line, systemImage: "exclamationmark.triangle")
                        .font(.callout)
                        .foregroundStyle(Tone.warning)
                        .padding(Spacing.medium)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .card()
                }
                if model.row?.loopUnreadable == true {
                    Text("Part of the loop's history could not be read.")
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                }
                disputed
                unanswered
                fixed
                SpecReviewMarginCommentList(model: model)
                SpecReviewStrandedComments(model: model)
                CommentTextEditor(
                    text: Binding(get: { model.note }, set: { model.note = $0 }),
                    draftKey: model.ask.id,
                    placeholder: "Note for the author (optional)",
                    minHeight: CommentTextEditor.formMinHeight,
                    maxHeight: CommentTextEditor.formMaxHeight
                )
            }
            .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
            .padding(Spacing.page)
            .frame(maxWidth: .infinity)
        }
        .onAppear {
            // A fix the owner already reopened stays in view.
            if model.fixes.contains(where: { model.marks[$0.item.key]?.state == .comment }) { fixesExpanded = true }
        }
    }

    @ViewBuilder
    private var disputed: some View {
        let disputes = model.disputes
        VStack(alignment: .leading, spacing: Spacing.regular) {
            SectionHeader(title: "Disputed", systemImage: "exclamationmark.bubble", count: disputes.count)
            if disputes.isEmpty {
                Text(model.unanswered.isEmpty
                     ? "Nothing is disputed: the reviewer and the author settled every finding."
                     : "Nothing is disputed.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            } else {
                Text("Pick a side on each. One you leave counts as Author is right.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                ForEach(disputes, id: \.item.key) { SpecReviewDisputeCard(model: model, entry: $0) }
            }
        }
    }

    @ViewBuilder
    private var unanswered: some View {
        let items = model.unanswered
        if !items.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SectionHeader(title: "Not answered by the author", systemImage: "questionmark.bubble", count: items.count)
                Text("The loop ended before the author answered these (or before the reviewer checked the fix). " +
                     "Nobody argued over them. One you leave counts as Skip.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                ForEach(items, id: \.item.key) { SpecReviewDisputeCard(model: model, entry: $0, unanswered: true) }
            }
        }
    }

    @ViewBuilder
    private var fixed: some View {
        let fixes = model.fixes
        if !fixes.isEmpty {
            // A Reopen comment that could not be stored is never folded away.
            let failed = fixes.contains { model.failedComment($0.item.key) != nil }
            DisclosureGroup(isExpanded: Binding(get: { fixesExpanded || failed }, set: { fixesExpanded = $0 })) {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    ForEach(fixes, id: \.item.key) { SpecReviewFixRow(model: model, entry: $0) }
                }
                .padding(.top, Spacing.small)
            } label: {
                SectionHeader(title: "Fixed by the author", systemImage: "checkmark.seal", count: fixes.count)
            }
        }
    }
}

/// One dispute: the finding, where the document says it, the reviewer's
/// argument, the author's reason, why it is still open, then the owner's
/// pick. An unanswered one picks **Fix** / **Skip** (the same marks). Both
/// add **Discuss** (spec 2026-11-08 §2) when the screen has threads.
struct SpecReviewDisputeCard: View {
    let model: SpecReviewModel
    let entry: SpecReviewLedgerEntry
    var unanswered = false
    @State private var comment = ""
    @State private var thread = SpecReviewThreadVisibility.auto
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                SpecReviewChips(severity: entry.item.severity, kind: SpecReviewPresentation.loopBadge(entry))
                Text(entry.item.text).font(.callout.weight(.semibold)).fixedSize(horizontal: false, vertical: true)
            }
            if let anchor = entry.item.anchor, !anchor.quote.isEmpty {
                SpecReviewQuote(label: anchor.heading.isEmpty ? "The document says" : "The document says · \(anchor.heading)",
                                quote: anchor.quote)
            }
            if let position = SpecReviewPresentation.reviewerPosition(entry) {
                SpecReviewQuote(label: "Reviewer", quote: position, quoted: false)
            }
            if let reason = SpecReviewPresentation.authorReason(entry) {
                SpecReviewQuote(label: "Author", quote: reason, quoted: false)
            }
            if let status = SpecReviewPresentation.loopStatus(entry) {
                Text(status).font(.caption).foregroundStyle(.secondary)
            }
            if let line = SpecReviewLoop.ownerItemLine(entry) {
                Text(line).font(.caption.weight(.medium)).foregroundStyle(.secondary)
            }
            pick
            SpecReviewCardThreadSection(key: entry.item.key, visibility: $thread)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder
    private var pick: some View {
        let key = entry.item.key
        Group {
            switch model.marks[key]?.state {
            case .comment:
                VStack(alignment: .leading, spacing: Spacing.small) {
                    HStack(spacing: Spacing.regular) {
                        SpecReviewPickedLabel(
                            title: unanswered ? "Fix — the author fixes it" : "Reviewer is right — the author fixes it",
                            systemImage: "text.bubble.fill"
                        )
                        Spacer()
                        Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                    }
                    SpecReviewMarkComment(model: model, key: key)
                }
            case .ok:
                HStack(spacing: Spacing.regular) {
                    Label(unanswered ? "Skip — the document stays" : "Author is right — the document stays",
                          systemImage: "checkmark.circle.fill")
                        .font(.caption.weight(.medium))
                        .foregroundStyle(Tone.success)
                    Spacer()
                    Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                }
            case .notUseful:
                // Marked on the findings screen; never sent to the author
                // (SpecReviewAnswer sends comment marks only).
                HStack(spacing: Spacing.regular) {
                    Label("Not useful", systemImage: "hand.thumbsdown.fill")
                        .font(.caption.weight(.medium))
                        .foregroundStyle(Color.secondary)
                    Spacer()
                    Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                }
            case .viewed, nil:
                VStack(alignment: .leading, spacing: Spacing.small) {
                    CommentTextEditor(
                        text: Binding(
                            get: { model.keptComment(key)?.text ?? comment },
                            set: { if model.keptComment(key) == nil { comment = $0 } else { model.editFailedComment(key, text: $0) } }
                        ),
                        placeholder: unanswered ? "Comment for the author (optional, goes with Fix)"
                            : "Comment for the author (optional, goes with Reviewer is right)",
                        minHeight: CommentTextEditor.formMinHeight,
                        maxHeight: CommentTextEditor.formMaxHeight
                    )
                    .disabled(model.keptComment(key) != nil && model.failedComment(key) == nil)
                    // A pick's own words count until they are stored (`SpecReviewMarkWrites`).
                    .reportsUnsavedComment(model.keptComment(key) == nil ? comment : "", askID: model.ask.id, to: model.asks)
                    SpecReviewCommentError(model: model, key: key)
                    HStack(spacing: Spacing.regular) {
                        if model.failedComment(key) != nil {
                            Button("Cancel") {
                                comment = ""
                                model.discardFailedComment(key)
                            }
                            .buttonStyle(.kitQuiet)
                        }
                        ForEach(SpecReviewCardActions.buttons(for: unanswered ? .unanswered : .dispute), id: \.self) {
                            button($0, key: key)
                        }
                    }
                }
            }
        }
        .controlSize(.small)
        .disabled(model.isAnswering)
    }

    @ViewBuilder
    private func button(_ button: SpecReviewCardButton, key: String) -> some View {
        switch button {
        case .reviewerRight, .fix:
            Button(button == .fix ? "Fix" : "Reviewer is right") {
                ComposedText.commit()
                comment = model.keptComment(key)?.text ?? comment
                model.pick(key, reviewerRight: true, body: comment)
            }
            .buttonStyle(.kitSecondary)
            .help("The author must fix it")
        case .authorRight, .skip:
            Button(button == .skip ? "Skip" : "Author is right") {
                model.pick(key, reviewerRight: false)
            }
            .buttonStyle(.kitSecondary)
            .help("Keep the document as it is")
        case .discuss:
            // The comment field above already carries a note for the author.
            if threads != nil {
                Button("Discuss") { thread = .discussed }
                    .buttonStyle(.kitSecondary)
                    .help("Ask the assistant about this finding")
            }
        case .checked, .notUseful, .reopen:
            EmptyView()
        }
    }
}

/// One fix the reviewer confirmed: the finding, its round, the author's
/// note (or, for the owner's own item, that the author fixed it), and
/// **Reopen** (a comment the owner must write) beside **Discuss**.
struct SpecReviewFixRow: View {
    let model: SpecReviewModel
    let entry: SpecReviewLedgerEntry
    @State private var editing = false
    @State private var text = ""
    @State private var thread = SpecReviewThreadVisibility.auto
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        let key = entry.item.key
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                if let severity = SpecReviewPresentation.severityBadge(entry.item.severity) {
                    Chip(text: severity.title, color: severity.tint.color)
                }
                Text(entry.item.text).font(.callout).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.regular)
                Text(SpecReviewPresentation.fixRound(entry)).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
            }
            let note = SpecReviewPresentation.fixNote(entry)
            Text(note)
                .font(.caption)
                .foregroundStyle(SpecReviewPresentation.authorReason(entry) == nil ? .tertiary : .secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let line = SpecReviewLoop.ownerItemLine(entry) {
                Text(line).font(.caption.weight(.medium)).foregroundStyle(.secondary)
            }
            if editing {
                editor
            } else if model.failedComment(key) != nil {
                SpecReviewFailedCommentEditor(model: model, key: key, placeholder: Self.placeholder, saveTitle: "Reopen")
            } else if model.marks[key]?.state == .comment {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    HStack(spacing: Spacing.regular) {
                        SpecReviewPickedLabel(title: "Reopened", systemImage: "arrow.uturn.backward.circle.fill")
                        Spacer()
                        Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                    }
                    Text(model.marks[key]?.body ?? "")
                        .font(.callout)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                }
            } else {
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    ForEach(SpecReviewCardActions.buttons(for: .fixedByAuthor), id: \.self) { button in
                        switch button {
                        case .reopen:
                            Button("Reopen") { text = ""; editing = true }
                                .buttonStyle(.kitQuiet)
                                .help("Send it back to the author with your comment")
                        case .discuss where threads != nil:
                            Button("Discuss") { thread = .discussed }
                                .buttonStyle(.kitSecondary)
                                .help("Ask the assistant about this fix")
                        default:
                            EmptyView()
                        }
                    }
                }
            }
            SpecReviewCardThreadSection(key: key, visibility: $thread, placeholder: "Ask about this fix")
        }
        .controlSize(.small)
        .disabled(model.isAnswering)
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }

    private static let placeholder = "What is wrong with the fix?"

    private var editor: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            CommentTextEditor(
                text: $text,
                placeholder: Self.placeholder,
                focusOnAppear: true,
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: save
            ) { editing = false }
            .reportsUnsavedComment(text, askID: model.ask.id, to: model.asks)
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel") { editing = false }.buttonStyle(.kitQuiet)
                Button("Reopen", action: save)
                    .buttonStyle(.kitSecondary)
                    .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Shortcut: ⌘↩")
            }
        }
    }

    private func save() {
        ComposedText.commit()
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        model.reopen(entry.item.key, body: text)
        editing = false
    }
}
