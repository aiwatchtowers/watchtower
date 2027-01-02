import SwiftUI
import WatchtowerCore
import ChatUI

/// One row of a Discuss thread, in the order it happened (spec 2026-11-08
/// §3): the owner's words, the assistant's replies, a question the
/// assistant put to the author, a finding it proposes, a line from
/// Watchtower, and a reply that failed.
enum SpecReviewThreadEntry: Identifiable {
    case owner(id: String, text: String)
    case assistant(id: String, text: String)
    case question(SpecReviewQuestionRow)
    case finding(id: String, SpecReviewProposedFinding)
    case notice(id: String, text: String)
    /// The embedded chat's error card: what went wrong, the provider's own
    /// text, and Retry on the last failed reply while nothing runs.
    case failed(id: String, message: String, detail: String?, canRetry: Bool)

    var id: String {
        switch self {
        case let .owner(id, _), let .assistant(id, _), let .finding(id, _), let .notice(id, _): id
        case let .failed(id, _, _, _): id
        case let .question(row): "question:\(row.id)"
        }
    }
}

/// What one item's thread holds.
struct SpecReviewThreadContent {
    var entries: [SpecReviewThreadEntry] = []
    /// The assistant is writing its next reply.
    var isReplying = false
    /// Drawn open (an open thread survives closing the drawer).
    var isOpen = false
    /// The item is gone after a re-run: "from the previous run", readable
    /// only.
    var isOrphaned = false
    /// The owner's and the assistant's finished messages on disk, for the
    /// folded line of a thread not loaded in this screen yet.
    var persistedMessageCount = 0
    /// A dropped item's thread holds unsent words its draft here does not have yet: a saved queue, or a chat not drawn.
    var hasUnsentWords = false
    /// The owner's message waits for a free slot (3 embedded turns at once).
    var isQueued = false
    /// The owner's messages sent while the assistant replies, oldest first: one goes after each complete reply.
    var waiting: [QueuedMessagesView.Row] = []
    /// The reply is being written down: nothing can stop it any more.
    var isFinishing = false
    /// The thread is being opened (its conversation and the reviewer's data).
    var isOpening = false
    /// It is read (opened, or read again) and its registration's pass —
    /// which may bring the author's answer — is not done: Send waits.
    var isReading = false
    /// The review's workbench was deleted or merged away: this screen gets no chat any more.
    var isWorkbenchGone = false
    /// Opening the thread failed; **Retry** opens it again.
    var loadError: String?
    /// Bumped each time the screen itself rewrote the thread's draft (Stop
    /// put a withdrawn message back): an open composer takes that draft.
    var draftRestore = 0
    /// The thread chat's approval cards (#2595: a built-in call it holds, a write it proposes), drawn under the
    /// thread's rows; nil before the thread's chat exists.
    var actionFeed: AgentActionFeed?

    /// "thread · N": the owner's and the assistant's messages.
    var messageCount: Int {
        let loaded = entries.filter {
            switch $0 {
            case .owner, .assistant: true
            case .question, .finding, .notice, .failed: false
            }
        }.count
        return entries.isEmpty ? persistedMessageCount : loaded
    }

    /// Whether a thread that is not open has its line, the way to open it: with messages, and on a dropped item (no
    /// **Discuss** button there) with words that were not sent. `draft` is the thread's own.
    func showsFoldedLine(draft: String) -> Bool {
        messageCount > 0 || (isOrphaned && (hasUnsentWords || !draft.isEmpty))
    }
}

/// The Discuss threads a spec review screen can show, set on its
/// environment. Nil: the screen has no threads — **Discuss** is not
/// offered and **Comment** stays where it was.
struct SpecReviewThreads {
    /// An item's thread by key; an empty one when none was started.
    let thread: (String) -> SpecReviewThreadContent
    /// False when the thread did not take the message (it stays in the
    /// composer).
    var send: (_ key: String, _ text: String) -> Bool = { _, _ in true }
    var addToReview: (_ key: String, _ finding: SpecReviewProposedFinding) -> Void = { _, _ in }
    /// **Discuss** or the folded line: the thread opens (its conversation,
    /// the reviewer's data); again after a failure.
    var open: (_ key: String) -> Void = { _ in }
    /// **Hide**: the thread folds; a reply in flight keeps going.
    var hide: (_ key: String) -> Void = { _ in }
    var retry: (_ key: String) -> Void = { _ in }
    var stop: (_ key: String) -> Void = { _ in }
    /// Edit and Remove on a waiting message.
    var editWaiting: (_ key: String, _ id: UUID) -> Void = { _, _ in }
    var removeWaiting: (_ key: String, _ id: UUID) -> Void = { _, _ in }
    /// The thread is drawn / no longer drawn: its chat stays in the app's
    /// center while it is on screen.
    var shown: (_ key: String) -> Void = { _ in }
    var hidden: (_ key: String) -> Void = { _ in }
    /// The composer's unsent words, kept by the screen's model: a thread
    /// drawn again (another page, after a poll) shows them.
    var draft: (_ key: String) -> String = { _ in "" }
    var setDraft: (_ key: String, _ text: String) -> Void = { _, _ in }
}

extension EnvironmentValues {
    @Entry var specReviewThreads: SpecReviewThreads?
}

/// Whether a card shows its thread: as the thread itself says (open when
/// it was left open), or as the owner set it — **Discuss** (the composer
/// takes the focus), the folded line, **Hide**.
enum SpecReviewThreadVisibility {
    case auto, shown, discussed, hidden

    /// The owner asked for it: open it.
    var isRequested: Bool { self == .shown || self == .discussed }
}

/// A card's thread under its buttons: open, or folded to its "thread · N"
/// line, or nothing when no thread was started.
struct SpecReviewCardThreadSection: View {
    let key: String
    @Binding var visibility: SpecReviewThreadVisibility
    var placeholder = "Ask about this finding"
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        if let threads {
            let content = threads.thread(key)
            Group {
                if visibility.isRequested || (visibility == .auto && content.isOpen) {
                    SpecReviewThreadView(
                        content: content,
                        placeholder: placeholder,
                        chipsKey: "spec-review.\(key)",
                        autoFocus: visibility == .discussed,
                        onSend: { threads.send(key, $0) },
                        onAddToReview: { threads.addToReview(key, $0) },
                        onHide: {
                            visibility = .hidden
                            threads.hide(key)
                        },
                        initialDraft: threads.draft(key),
                        onDraftChange: { threads.setDraft(key, $0) },
                        onRetry: { threads.retry(key) },
                        onStop: { threads.stop(key) },
                        onEditWaiting: { threads.editWaiting(key, $0) },
                        onRemoveWaiting: { threads.removeWaiting(key, $0) },
                        onReopen: { threads.open(key) }
                    )
                    .onAppear { threads.shown(key) }
                    .onDisappear { threads.hidden(key) }
                } else if content.showsFoldedLine(draft: threads.draft(key)) {
                    SpecReviewThreadFoldedLine(count: content.messageCount) { visibility = .shown }
                }
            }
            .onChange(of: visibility) { _, new in
                if new.isRequested { threads.open(key) }
            }
        }
    }
}

/// A part of the document with its own Discuss thread (spec 2026-12-08
/// §4): its heading with **Discuss** at the right, the thread under it. A
/// chapter's key is `hd:…`, the whole document's `doc`. With no threads on
/// the screen it is the heading alone.
struct SpecReviewPartDiscussHeader<Heading: View>: View {
    let key: String
    var title = "Discuss"
    let placeholder: String
    let help: String
    @ViewBuilder let heading: () -> Heading
    @State private var visibility = SpecReviewThreadVisibility.auto
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                heading()
                Spacer(minLength: Spacing.regular)
                if threads != nil {
                    Button { visibility = .discussed } label: {
                        Label(title, systemImage: "bubble.left.and.bubble.right")
                    }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .help(help)
                }
            }
            SpecReviewCardThreadSection(key: key, visibility: $visibility, placeholder: placeholder)
        }
    }
}

/// A folded thread: "thread · N", one click opens it. With no message it
/// holds only words that were not sent.
struct SpecReviewThreadFoldedLine: View {
    let count: Int
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            Label(count == .zero ? "thread · not sent" : "thread · \(count)", systemImage: "bubble.left.and.bubble.right")
                .font(.caption.monospacedDigit())
        }
        .buttonStyle(.kitQuiet)
        .controlSize(.small)
        .help("Open the discussion")
    }
}

/// A Discuss thread inside a card (spec 2026-11-08 §3): the owner's and
/// the assistant's messages, a question to the author while it waits and
/// once it is answered or not, a proposed finding with **Add to review**,
/// then the composer. The assistant explains and proposes; it never sets a
/// mark — the card's buttons decide.
struct SpecReviewThreadView: View {
    let content: SpecReviewThreadContent
    var placeholder = "Ask about this finding"
    /// Where the composer keeps its pasted-text chips across a rebuild (#2833 D8): one per thread.
    var chipsKey: String?
    /// The composer takes the focus: on an explicit **Discuss** press only.
    var autoFocus = false
    let onSend: (String) -> Bool
    let onAddToReview: (SpecReviewProposedFinding) -> Void
    let onHide: () -> Void
    /// The unsent words the screen kept for this thread, and where each
    /// change goes.
    var initialDraft = ""
    var onDraftChange: (String) -> Void = { _ in }
    var onRetry: () -> Void = {}
    var onStop: () -> Void = {}
    var onEditWaiting: (UUID) -> Void = { _ in }
    var onRemoveWaiting: (UUID) -> Void = { _ in }
    /// Opens a thread whose opening failed again.
    var onReopen: () -> Void = {}
    @State private var draft = ""
    /// The last Send was not taken (the thread was reading again): said
    /// under the field until the owner types or sends again.
    @State private var refused = false

    /// Said when a Send was not taken; the words stay in the field.
    static func refusedLine(isWorkbenchGone: Bool) -> String {
        isWorkbenchGone
            ? "Not sent: this review moved or was deleted. Close it and open it again."
            : "Not sent: the discussion is reloading. Send again in a moment."
    }
    /// Over the words an orphaned thread never sent: it has no field to show them in.
    static let unsentLabel = "Not sent"

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.compact) {
                Label("Discuss", systemImage: "bubble.left.and.bubble.right")
                    .font(.caption.weight(.semibold))
                Spacer()
                Button("Hide", action: onHide).buttonStyle(.kitQuiet).controlSize(.small)
            }
            if content.isOrphaned {
                Text("From the previous run: you can read this thread, but it takes no new messages.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            ForEach(content.entries) { row($0) }
            if let feed = content.actionFeed {
                // The thread's rows are its own (no stored reply carries a card), so every card shows here, settled
                // ones too: a past decision and its rule line stay readable when the thread opens again.
                EmbeddedChatActionCards(feed: feed, turnID: "", takesUnattached: false, messages: [], takesAll: true)
            }
            if let error = content.loadError {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                    Label(error, systemImage: "exclamationmark.triangle.fill")
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: Spacing.regular)
                    Button("Retry", action: onReopen).buttonStyle(.kitSecondary).controlSize(.small)
                }
            } else if content.isOpening {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.mini)
                    Text("Opening the discussion…").font(.caption).foregroundStyle(.secondary)
                }
            }
            if content.isQueued {
                // A thread with a field says it there, with Cancel.
                if content.isOrphaned {
                    Text("Queued: other chats are replying. It starts when one finishes.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            } else if content.isReplying {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.mini)
                    Text("The assistant is replying…").font(.caption).foregroundStyle(.secondary)
                }
            }
            if !content.waiting.isEmpty {
                QueuedMessagesView(
                    messages: content.waiting,
                    caption: ChatComposerModel.queuedCaption,
                    onEdit: onEditWaiting,
                    onRemove: onRemoveWaiting
                )
            }
            if content.isOrphaned, !initialDraft.isEmpty {
                SpecReviewQuote(label: Self.unsentLabel, quote: initialDraft, quoted: false)
            }
            if !content.isOrphaned {
                composer(composerText)
                if refused {
                    Text(Self.refusedLine(isWorkbenchGone: content.isWorkbenchGone))
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
        .showsActionCards(of: content.actionFeed)
        // The unsent words outlive this view: kept by the screen.
        .onAppear { if draft.isEmpty { draft = initialDraft } }
        // Something else rewrote the draft: Stop put a withdrawn message
        // back, ahead of the screen's copy of what was typed, or the owner
        // typed or sent in another window. Each keystroke here reaches that
        // copy through `onDraftChange`, so replacing the field with it loses
        // no word; this field's own typing never comes back this way.
        .onChange(of: content.draftRestore) { draft = initialDraft }
    }

    func composer(_ text: Binding<String>) -> some View {
        ChatComposerBar(
            status: content.isQueued ? .queued : nil,
            onCancelQueued: onStop,
            // Esc needs the focus in the field: with text in it, this is the Stop to click.
            onStop: content.isReplying && !content.isQueued && !content.isFinishing ? onStop : nil,
            // Nothing to type for while the thread could not open; what runs or waits can still be stopped.
            inputDisabled: content.loadError != nil,
            input: ChatComposerField(
                text: text,
                isStreaming: streams,
                // While it reads again the owner keeps typing; Send waits.
                config: ChatComposerFieldConfig(placeholder: placeholder, autoFocus: autoFocus,
                                                sendBlocked: content.isReading,
                                                sendWhileStreaming: true, chipsKey: chipsKey),
                onSend: send,
                // Nothing stops a reply that is being written down.
                onStop: content.isFinishing ? nil : onStop,
                // A filled field has Send, not Stop: Esc stops then. With nothing to stop it stays the drawer's.
                onEscape: streams ? onStop : nil
            )
        )
        .macComposerStyle()
    }

    @ViewBuilder
    private func row(_ entry: SpecReviewThreadEntry) -> some View {
        switch entry {
        case let .owner(_, text):
            SpecReviewQuote(label: "You", quote: text, quoted: false)
        case let .assistant(_, text):
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Assistant").font(.caption.weight(.semibold))
                MarkdownView(text: text).font(.callout)
            }
        case let .question(question):
            SpecReviewAuthorQuestionRow(question: question)
        case let .finding(_, finding):
            SpecReviewProposedFindingCard(finding: finding) { onAddToReview(finding) }
        case let .notice(_, text):
            Text(text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        case let .failed(_, message, detail, canRetry):
            HStack(alignment: .top, spacing: Spacing.compact) {
                Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.error)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(message).font(.callout).fixedSize(horizontal: false, vertical: true)
                    if let detail {
                        Text(detail).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                    }
                }
                Spacer(minLength: Spacing.regular)
                if canRetry {
                    Button("Retry", action: onRetry).buttonStyle(.kitSecondary).controlSize(.small)
                }
            }
            .padding(Spacing.regular)
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
        }
    }

    /// The composer's text: each keystroke goes to the screen too, so a
    /// page swap in the same update keeps it.
    var composerText: Binding<String> {
        Binding(get: { draft }, set: { text in
            draft = text
            refused = false
            onDraftChange(text)
        })
    }

    /// Something runs or waits: Stop has work to do.
    private var streams: Bool { content.isReplying || content.isQueued || !content.waiting.isEmpty }

    private func send() { submit(draft) }

    /// Sends `text`; once the thread took it the field and the screen's copy
    /// are cleared at once, so a page swap never brings a sent message back.
    func submit(_ text: String) {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return }
        refused = !onSend(text)
        if !refused {
            draft = ""
            onDraftChange("")
        }
    }
}

/// A question the assistant put to the author: waiting, answered, or not
/// answered (timed out, or the session ended before it was sent).
struct SpecReviewAuthorQuestionRow: View {
    let question: SpecReviewQuestionRow

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.compact) {
                if question.state == .open {
                    ProgressView().controlSize(.mini)
                } else {
                    Image(systemName: "person.crop.circle.badge.questionmark").foregroundStyle(.secondary)
                }
                Text(title).font(.caption.weight(.semibold))
            }
            SpecReviewQuote(label: "Question", quote: question.question)
            switch question.state {
            case .answered:
                SpecReviewQuote(label: "Author", quote: question.answer, quoted: false)
            case .expired:
                Text("The author did not answer").font(.caption).foregroundStyle(.secondary)
            case .gone:
                Text("The author's session has ended: the question was not sent.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            case .unknown:
                Text("This version of the app does not know the question's state.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            case .open:
                EmptyView()
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private var title: String {
        switch question.state {
        case .open: "Asked the author…"
        case .answered: "The author answered"
        case .expired, .gone, .unknown: "Asked the author"
        }
    }
}

/// A finding the assistant proposes: what it is, the quote it rests on,
/// and **Add to review** — nothing is added without that press. Go checks
/// the quotes; a refusal ("not added: quote not found") stays on the card.
struct SpecReviewProposedFindingCard: View {
    let finding: SpecReviewProposedFinding
    let onAdd: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                SpecReviewChips(severity: finding.severity, kind: SpecReviewPresentation.proposedBadge(finding))
                Text(finding.title).font(.callout.weight(.semibold)).fixedSize(horizontal: false, vertical: true)
            }
            if !finding.text.isEmpty {
                Text(finding.text).font(.callout).fixedSize(horizontal: false, vertical: true)
            }
            if !finding.quote.text.isEmpty {
                SpecReviewQuote(label: finding.quote.source == "thread" ? "You said in this thread" : "The document says",
                                quote: finding.quote.text)
            }
            if let anchor = finding.anchor, !anchor.quote.isEmpty, anchor.quote != finding.quote.text {
                SpecReviewQuote(label: anchor.heading.isEmpty ? "The document says" : "The document says · \(anchor.heading)",
                                quote: anchor.quote)
            }
            status
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder
    private var status: some View {
        switch finding.status {
        case .proposed:
            HStack(spacing: Spacing.regular) {
                Text("Proposed by the assistant: nothing is added until you press it.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.regular)
                Button("Add to review", action: onAdd)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .help("Add it to the review as a new finding")
            }
        case .added:
            Label("Added to the review", systemImage: "checkmark.circle.fill")
                .font(.caption.weight(.medium))
                .foregroundStyle(Tone.success)
        case let .refused(reason):
            Label(reason, systemImage: "exclamationmark.triangle.fill")
                .font(.caption)
                .foregroundStyle(Tone.error)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
