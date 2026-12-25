import SwiftUI
import WatchtowerCore
import ChatUI

/// One finding of a chapter (spec §7): its badge and text, where it comes
/// from (the owner's words only when the source is the owner's), what the
/// document says, the reviewer's note, then the buttons its kind offers
/// (spec 2026-11-08 §2) and its Discuss thread, open or folded. Each thing
/// is said once: one quote when the source and the anchor match, the
/// reviewer's note only when it says more than an id; an As agreed finding
/// is one compact row.
struct SpecReviewFindingCard: View {
    let model: SpecReviewModel
    let finding: SpecReviewChapterFinding
    @State private var thread = SpecReviewThreadVisibility.auto
    @State private var quotesOpen = false
    @State private var commenting = false
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        if SpecReviewPresentation.isCompact(finding) {
            compact
        } else {
            card
        }
    }

    private var card: some View {
        let kind = SpecReviewPresentation.cardKind(for: finding)
        let reviewerNote = SpecReviewPresentation.reviewerNote(finding.reviewerNote).shown
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            chips(kind)
            Text(text).font(.callout.weight(.semibold)).fixedSize(horizontal: false, vertical: true)
            quotes
            if let reviewerNote {
                SpecReviewQuote(label: "Reviewer", quote: reviewerNote, quoted: false)
            }
            if let assistant = assistantNote {
                SpecReviewQuote(label: "Assistant", quote: assistant, quoted: false)
            }
            if case let .blindSpot(spot) = finding, let evidence = spot.evidence, !evidence.path.isEmpty {
                Text(evidence.line > 0 ? "\(evidence.path):\(evidence.line)" : evidence.path)
                    .font(.caption.monospaced())
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
            }
            // A finished author loop takes Fix and Discuss (or Comment)
            // only: the sides are picked on Answer (spec 2026-10-28 §4).
            SpecReviewMarkControls(
                model: model,
                key: finding.key,
                kind: kind,
                commentOnly: model.isLoop,
                onDiscuss: threads == nil ? nil : { thread = .discussed }
            )
            SpecReviewCardThreadSection(key: finding.key, visibility: $thread)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    /// An As agreed finding as one row: chip, text, quiet Discuss and Not
    /// useful, and a disclosure for its quotes. Text that does not fit the
    /// row goes below it at full width, never squeezed between the chip and
    /// the buttons. Once marked, the usual controls take the buttons' place.
    private var compact: some View {
        let mark = model.marks[finding.key]?.state
        // A comment that could not be stored needs the controls' editor.
        let unmarked = (mark == nil || mark == .viewed) && model.failedComment(finding.key) == nil
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            // One line beside the chip when it fits; a text with a line
            // break never goes inline, where its first line would hide the rest.
            ViewThatFits(in: .horizontal) {
                if !text.contains(where: \.isNewline) {
                    compactHead(showsButtons: unmarked && !commenting, inlineText: true)
                }
                VStack(alignment: .leading, spacing: Spacing.small) {
                    compactHead(showsButtons: unmarked && !commenting, inlineText: false)
                    Text(text)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.leading, IconSize.chevron + Spacing.compact)
                }
            }
            if quotesOpen {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    quotes
                    if let note = SpecReviewPresentation.reviewerNote(finding.reviewerNote).shown {
                        SpecReviewQuote(label: "Reviewer", quote: note, quoted: false)
                    }
                }
                .padding(.leading, IconSize.chevron + Spacing.compact)
            }
            if !unmarked || commenting {
                SpecReviewMarkControls(
                    model: model,
                    key: finding.key,
                    kind: .asAgreed,
                    commentOnly: model.isLoop,
                    opensEditor: commenting,
                    onEditingEnded: { commenting = false },
                    onDiscuss: threads == nil ? nil : { thread = .discussed }
                )
            }
            SpecReviewCardThreadSection(key: finding.key, visibility: $thread)
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }

    private func compactHead(showsButtons: Bool, inlineText: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Button { quotesOpen.toggle() } label: {
                Image(systemName: quotesOpen ? "chevron.down" : "chevron.right")
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: IconSize.chevron)
            }
            .buttonStyle(.plain)
            .help(quotesOpen ? "Hide the quotes" : "Show the quotes")
            .accessibilityLabel(quotesOpen ? "Hide the quotes" : "Show the quotes")
            HStack(spacing: Spacing.small) { chipViews(.asAgreed) }.fixedSize()
            if inlineText { Text(text).lineLimit(1) }
            Spacer(minLength: Spacing.small)
            if showsButtons {
                HStack(spacing: Spacing.compact) {
                    ForEach(SpecReviewCardActions.buttons(for: .asAgreed, commentOnly: model.isLoop), id: \.self) {
                        compactButton($0)
                    }
                }
                .controlSize(.small)
                .disabled(model.isAnswering)
            }
        }
    }

    /// The card's quotes, source first; identified by position (two can share a label).
    private var quotes: some View {
        let all = SpecReviewPresentation.cardQuotes(for: finding)
        return ForEach(Array(all.enumerated()), id: \.offset) {
            SpecReviewQuote(label: $0.element.label, quote: $0.element.quote)
        }
    }

    /// One of the compact row's quiet buttons. Without threads, Discuss opens
    /// the inline comment editor, as the card's controls do.
    @ViewBuilder
    private func compactButton(_ button: SpecReviewCardButton) -> some View {
        switch button {
        case .discuss:
            Button(SpecReviewPresentation.discussTitle(hasThreads: threads != nil)) {
                if threads == nil { commenting = true } else { thread = .discussed }
            }
            .buttonStyle(.kitQuiet)
            .fixedSize()
        case .notUseful:
            Button("Not useful") { Task { await model.mark(finding.key, .notUseful) } }
                .buttonStyle(.kitQuiet)
                .fixedSize()
        default:
            EmptyView()
        }
    }

    /// The head's chips wrap onto lines of their own on a card.
    private func chips(_ kind: SpecReviewCardKind) -> some View {
        FlowLayout(spacing: Spacing.small) { chipViews(kind) }
    }

    private func chipViews(_ kind: SpecReviewCardKind) -> some View {
        SpecReviewChips(
            severity: finding.severity,
            kind: SpecReviewPresentation.badge(for: finding),
            origin: kind == .fromDiscussion ? SpecReviewPresentation.fromDiscussionBadge : nil
        )
    }

    private var text: String {
        switch finding {
        case let .agreement(f): f.text
        case let .decidedAlone(f): f.text
        case let .blindSpot(f): f.text
        case let .fromDiscussion(f): f.headline
        }
    }

    /// The text of a finding the assistant wrote in a thread (its title
    /// heads the card).
    private var assistantNote: String? {
        guard case let .fromDiscussion(f) = finding, !f.title.isEmpty, !f.text.isEmpty else { return nil }
        return f.text
    }
}

extension SpecReviewChapterFinding {
    var anchor: SpecReviewResult.Anchor? {
        switch self {
        case let .agreement(f): f.anchor
        case let .decidedAlone(f): f.anchor
        case let .blindSpot(f): f.anchor
        case let .fromDiscussion(f): f.anchor
        }
    }

    /// Where it comes from, labelled: an agreement's source, or what a
    /// thread finding quotes — the owner's own words, or the document.
    var sourceQuote: (label: String, quote: String)? {
        switch self {
        case let .agreement(f): f.source.map { (SpecReviewPresentation.sourceLabel($0), $0.quote) }
        case let .fromDiscussion(f) where f.quote.source == "thread": ("What you said in the discussion", f.quote.text)
        case let .fromDiscussion(f): ("The document says", f.quote.text)
        default: nil
        }
    }

    /// The reviewer's note ("" for a finding from a thread).
    var reviewerNote: String {
        switch self {
        case let .agreement(f): f.note
        case let .decidedAlone(f): f.note
        case let .blindSpot(f): f.why
        case .fromDiscussion: ""
        }
    }
}

/// A label over a quote: upright text in the primary colour with a bar on
/// its left, inline Markdown rendered (code spans, emphasis; links as text), so it reads
/// at a glance in dark mode (spec 2026-10-28 §3). `quoted` marks words
/// copied from a source (the bar is drawn); the reviewer's and the author's
/// own lines go without it.
struct SpecReviewQuote: View {
    let label: String
    let quote: String
    var quoted = true

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(label).font(.caption.weight(.semibold)).foregroundStyle(.primary)
            HStack(alignment: .top, spacing: Spacing.compact) {
                if quoted {
                    Rectangle().fill(.secondary).frame(width: Spacing.tight)
                }
                Text(MarkdownView.inlineLabel(quote))
                    .font(.callout)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// A finding's head chips: the coloured severity, when the reviewer gave
/// one, then the neutral kind (and loop status), then where it came from
/// (**From discussion**).
struct SpecReviewChips: View {
    let severity: SpecReviewSeverity?
    let kind: SpecReviewPresentation.Badge
    var origin: SpecReviewPresentation.Badge?

    var body: some View {
        if let badge = SpecReviewPresentation.severityBadge(severity) {
            Chip(text: badge.title, color: badge.tint.color)
        }
        Chip(text: kind.title, color: kind.tint.color)
        if let origin {
            Chip(text: origin.title, color: origin.tint.color)
        }
    }
}

/// The owner's pick on a finding, in the primary colour: only severity is
/// coloured on this screen.
struct SpecReviewPickedLabel: View {
    let title: String
    let systemImage: String

    var body: some View {
        Label {
            Text(title).foregroundStyle(.primary)
        } icon: {
            Image(systemName: systemImage).foregroundStyle(.secondary)
        }
        .font(.caption.weight(.medium))
    }
}

/// The comment under a picked **Fix** / **Reviewer is right**: the owner's
/// words with **Edit**, or **Add comment**; it writes the body of the same
/// `comment` mark (spec 2026-10-28 §4).
struct SpecReviewMarkComment: View {
    let model: SpecReviewModel
    let key: String
    @State private var editing = false
    @State private var text = ""

    var body: some View {
        let body = model.marks[key]?.body ?? ""
        if editing {
            VStack(alignment: .leading, spacing: Spacing.small) {
                CommentTextEditor(
                    text: $text,
                    placeholder: "Your comment for the author",
                    focusOnAppear: true,
                    minHeight: CommentTextEditor.formMinHeight,
                    maxHeight: CommentTextEditor.formMaxHeight,
                    onSubmit: save
                ) { editing = false }
                .reportsUnsavedComment(text, saved: body, askID: model.ask.id, to: model.asks)
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    Button("Cancel") { editing = false }.buttonStyle(.kitQuiet)
                    Button("Save", action: save)
                        .buttonStyle(.kitSecondary)
                        .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                        .help("Shortcut: ⌘↩")
                }
            }
        } else if model.failedComment(key) != nil {
            SpecReviewFailedCommentEditor(model: model, key: key)
        } else if body.isEmpty {
            HStack {
                Spacer()
                Button("Add Comment") { text = ""; editing = true }.buttonStyle(.kitQuiet)
            }
        } else {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(body).font(.callout).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                HStack {
                    Spacer()
                    Button("Edit") { text = body; editing = true }.buttonStyle(.kitQuiet)
                }
            }
        }
    }

    private func save() {
        ComposedText.commit()
        let body = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else { return }
        model.saveComment(key, body: body)
        editing = false
    }
}

/// The owner's mark on one finding: the buttons its kind offers while
/// unmarked (`SpecReviewCardActions`: **Fix**, **Skip**, **Checked**,
/// **Discuss**, **Not useful**); the mark with Undo, or the comment with Edit
/// and Remove, once marked. **Fix** is a comment with no words of the owner's:
/// the finding goes to the author as it is (`SpecReviewAnswer`); a picked Fix
/// keeps **Add Comment** for a one-line note. **Skip** and **Checked** are the
/// one `ok` mark. Where the screen has no threads, **Comment** stands in
/// **Discuss**'s place. A comment is written in place (⌘↩ saves, Esc cancels).
struct SpecReviewMarkControls: View {
    let model: SpecReviewModel
    let key: String
    var kind: SpecReviewCardKind = .actionable
    /// A finished author loop: **Fix** and **Discuss** (or **Comment**) only.
    var commentOnly = false
    /// Starts with the comment editor open (a compact row's Discuss where
    /// the screen has no threads).
    var opensEditor = false
    /// Called when the comment editor closes (saved or cancelled).
    var onEditingEnded: (() -> Void)?
    /// Opens the card's thread; nil when the screen has no threads.
    var onDiscuss: (() -> Void)?
    @State private var editing = false
    @State private var text = ""

    var body: some View {
        Group {
            if editing {
                editor
            } else if model.failedComment(key) != nil {
                SpecReviewFailedCommentEditor(model: model, key: key)
            } else {
                switch model.marks[key]?.state {
                case .ok:
                    HStack(spacing: Spacing.regular) {
                        // In a loop the mark comes from the Answer step's Author is right / Skip.
                        Label(SpecReviewPresentation.okLabel(kind), systemImage: "checkmark.circle.fill")
                            .font(.caption.weight(.medium))
                            .foregroundStyle(Tone.success)
                        Spacer()
                        Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                    }
                case .notUseful:
                    HStack(spacing: Spacing.regular) {
                        Label("Not useful", systemImage: "hand.thumbsdown.fill")
                            .font(.caption.weight(.medium))
                            .foregroundStyle(Color.secondary)
                        Spacer()
                        Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                    }
                case .comment where model.marks[key]?.body.isEmpty ?? true:
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        HStack(spacing: Spacing.regular) {
                            SpecReviewPickedLabel(title: "Fix", systemImage: "wrench.and.screwdriver.fill")
                            Spacer()
                            if model.fixDrafts[key] == nil {
                                Button("Add Comment") { startEditing() }.buttonStyle(.kitQuiet)
                            }
                            Button("Undo") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                        }
                        if let draft = model.fixDrafts[key] {
                            SpecReviewFixDraftEditor(model: model, key: key, draft: draft)
                        }
                    }
                case .comment:
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        SpecReviewPickedLabel(title: "Your comment", systemImage: "text.bubble.fill")
                        Text(model.marks[key]?.body ?? "").font(.callout).textSelection(.enabled)
                        HStack(spacing: Spacing.regular) {
                            Spacer()
                            Button("Edit") { startEditing() }.buttonStyle(.kitQuiet)
                            Button("Remove") { Task { await model.unmark(key) } }.buttonStyle(.kitQuiet)
                        }
                    }
                case .viewed, nil:
                    let buttons = SpecReviewCardActions.buttons(for: kind, commentOnly: commentOnly)
                    // One flow row: a narrow drawer wraps it, never into 2x2.
                    FlowLayout(spacing: Spacing.regular) { ForEach(buttons, id: \.self) { button($0) } }
                }
            }
        }
        .controlSize(.small)
        .disabled(model.isAnswering)
        .onAppear { if opensEditor { startEditing() } }
        .onChange(of: editing) { _, now in if !now { onEditingEnded?() } }
    }

    /// One of the card's buttons. The loop's own picks (Reviewer is right,
    /// Author is right, Reopen) live on the loop's cards, not here.
    @ViewBuilder
    private func button(_ button: SpecReviewCardButton) -> some View {
        switch button {
        case .fix: fixButton
        case .skip:
            Button("Skip") { Task { await model.mark(key, .ok) } }
                .buttonStyle(.kitSecondary)
                .help("Keep the document as it is")
        case .checked:
            Button("Checked") { Task { await model.mark(key, .ok) } }
                .buttonStyle(.kitSecondary)
                .help("You checked it: nothing goes to the author")
        case .notUseful: notUsefulButton
        case .discuss:
            if let onDiscuss {
                Button("Discuss", action: onDiscuss)
                    .buttonStyle(.kitSecondary)
                    .help("Ask the assistant about this finding")
            } else {
                commentButton
            }
        case .reviewerRight, .authorRight, .reopen:
            EmptyView()
        }
    }

    private var fixButton: some View {
        Button("Fix") { Task { await model.fix(key: key) } }
            .buttonStyle(.kitSecondary)
            .help("The reviewer is right: send this finding to the author as it is")
    }

    private var commentButton: some View {
        Button("Comment") { startEditing() }.buttonStyle(.kitSecondary)
    }

    private var notUsefulButton: some View {
        Button("Not useful") { Task { await model.mark(key, .notUseful) } }.buttonStyle(.kitSecondary)
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            CommentTextEditor(
                text: $text,
                placeholder: "Your comment for the author",
                focusOnAppear: true,
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: save,
                onCancel: cancelEditing
            )
            .reportsUnsavedComment(text, saved: savedComment, askID: model.ask.id, to: model.asks)
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel") { editing = false }.buttonStyle(.kitQuiet)
                Button("Save", action: save)
                    .buttonStyle(.kitSecondary)
                    .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Shortcut: ⌘↩")
            }
        }
    }

    private func cancelEditing() {
        editing = false
    }

    /// The comment mark's words; empty under any other mark.
    private var savedComment: String {
        model.marks[key]?.state == .comment ? model.marks[key]?.body ?? "" : ""
    }

    private func startEditing() {
        text = savedComment
        editing = true
    }

    private func save() {
        ComposedText.commit()
        let body = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else { return }
        model.saveComment(key, body: body)
        editing = false
    }
}

/// A comment whose write failed: the owner's words in an open editor with the reason. The words live in the app
/// (`SpecReviewMarkWrites`), so another page or ask keeps them; Save writes them again, Cancel drops them.
struct SpecReviewFailedCommentEditor: View {
    let model: SpecReviewModel
    let key: String
    var placeholder = "Your comment for the author"
    var saveTitle = "Save"

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            CommentTextEditor(
                text: Binding(get: { model.keptComment(key)?.text ?? "" }, set: { model.editFailedComment(key, text: $0) }),
                placeholder: placeholder,
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: save
            ) { model.discardFailedComment(key) }
            SpecReviewCommentError(model: model, key: key)
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel") { model.discardFailedComment(key) }.buttonStyle(.kitQuiet)
                Button(saveTitle, action: save)
                    .buttonStyle(.kitSecondary)
                    .disabled((model.keptComment(key)?.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Shortcut: ⌘↩")
            }
        }
    }

    private func save() {
        ComposedText.commit()
        let body = (model.failedComment(key)?.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else { return }
        model.saveComment(key, body: body)
    }
}

/// Why the item's comment is not stored.
struct SpecReviewCommentError: View {
    let model: SpecReviewModel
    let key: String

    var body: some View {
        if let error = model.failedComment(key)?.error {
            Text(error).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Failed comments with no card of their own any more; nothing without one.
struct SpecReviewStrandedComments: View {
    let model: SpecReviewModel

    var body: some View {
        let keys = model.strandedCommentKeys
        if !keys.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.small) {
                SectionHeader(title: "Comments not saved", systemImage: "exclamationmark.bubble", count: keys.count)
                ForEach(keys, id: \.self) { SpecReviewFailedCommentEditor(model: model, key: $0) }
            }
            .controlSize(.small)
            .disabled(model.isAnswering)
        }
    }
}

/// **Fix** on a card with a thread (spec 2026-11-08 §3): the comment field
/// opens at once, empty; the thread's conclusion fills it when it arrives,
/// unless the owner typed first. A failed or slow draft leaves the field as
/// it is with "Couldn't draft a conclusion". Save writes the comment mark's
/// body; Cancel keeps the plain Fix.
struct SpecReviewFixDraftEditor: View {
    let model: SpecReviewModel
    let key: String
    let draft: SpecReviewFixDraft

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            CommentTextEditor(
                text: Binding(get: { model.fixDrafts[key]?.text ?? "" }, set: { model.editFixDraft(key, text: $0) }),
                placeholder: "Your comment for the author",
                focusOnAppear: true,
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: save,
                onCancel: cancel
            )
            HStack(spacing: Spacing.regular) {
                if draft.isDrafting {
                    ProgressView().controlSize(.mini)
                    Text("Drafting a conclusion from the discussion…").font(.caption).foregroundStyle(.secondary)
                } else if draft.couldNotDraft {
                    Text("Couldn't draft a conclusion").font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                Button("Cancel", action: cancel).buttonStyle(.kitQuiet)
                Button("Save", action: save)
                    .buttonStyle(.kitSecondary)
                    .disabled(draft.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Shortcut: ⌘↩")
            }
        }
    }

    private func save() {
        ComposedText.commit()
        Task { await model.saveFixDraft(key) }
    }

    private func cancel() {
        model.closeFixDraft(key)
    }
}
