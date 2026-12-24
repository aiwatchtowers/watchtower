import SwiftUI
import AppKit
import WatchtowerCore
import ChatUI

// MARK: - Recap tab

/// Structured recap. With generated chapters: overall summary on top, then
/// chapters as disclosure groups (per-chapter decisions / action items / open
/// questions, Action item → Target conversion, follow-up drafts). Without:
/// the legacy flat recap rendering (same plain-Text rendering as
/// MeetingNotesView.recapSection — a deliberate copy, both stay functional)
/// plus a "Generate chapters" button when segments exist.
struct RecordingRecapTab: View {
    let transcript: MeetingTranscript
    let recapContent: MeetingRecap.Content?
    /// True when `recapContent` is the event's recap and it was generated
    /// from a different recording's transcript (or another source) than this
    /// one. Only the legacy flat-recap path renders the note — chapters are
    /// always generated from this transcript's own segments.
    let recapFromOtherSource: Bool
    let chapters: MeetingChapters?
    let hasSegments: Bool
    /// MEETPRIV-01: every AI action (recap, chapters, follow-up) gives way to
    /// `PrivateRecordingNotice`; what was generated before stays readable.
    let isPrivate: Bool
    /// Why the recap or the chapters are missing, when they stay on this Mac.
    let localState: RecordingLocalState?
    let onRetryRecap: () -> Void
    let isRetrying: Bool
    let recapError: String?
    let onGenerateChapters: () -> Void
    let isGeneratingChapters: Bool
    let chaptersError: String?
    let onOpenChapter: (MeetingChapter) -> Void
    let onConvertActionItem: (_ chapterIdx: Int, _ itemIdx: Int) -> Void
    let onFollowup: (_ chapterIdx: Int?) -> Void

    @State private var showRegenerateConfirm = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 10) {
                if let recapLine {
                    LocalWaitCard(title: "Recap", line: recapLine, isWaiting: localState?.recap == .waiting,
                                  error: recapError, buttonTitle: "Retry recap", isRunning: isRetrying,
                                  action: onRetryRecap)
                }
                if let chapters {
                    chaptersView(chapters)
                } else {
                    legacyRecap
                }
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    // MARK: Missing results

    /// MEETPRIV-01: nothing waits for a private recording.
    private var recapLine: String? {
        isPrivate ? nil : localState?.recapLine(hasRecap: recapContent != nil)
    }

    private var chaptersLine: String? {
        isPrivate ? nil : localState?.chaptersLine(hasRecap: recapContent != nil, hasChapters: chapters != nil)
    }

    /// The errors that no card shows.
    @ViewBuilder
    private var errorLines: some View {
        if recapLine == nil { GenerationErrorLine(error: recapError) }
        if chaptersLine == nil { GenerationErrorLine(error: chaptersError) }
    }

    // MARK: Chapters rendering

    @ViewBuilder
    private func chaptersView(_ chapters: MeetingChapters) -> some View {
        if !chapters.overallSummary.isEmpty {
            Text(chapters.overallSummary)
                .font(.callout)
                .textSelection(.enabled)
        }
        if !isPrivate {
            followupButton(chapterIdx: nil, label: "Follow-up draft (whole meeting)")
        }

        ForEach(Array(chapters.chapters.enumerated()), id: \.offset) { idx, chapter in
            chapterGroup(idx: idx, chapter: chapter)
        }

        chaptersFooter
    }

    private func chapterGroup(idx: Int, chapter: MeetingChapter) -> some View {
        DisclosureGroup {
            VStack(alignment: .leading, spacing: 8) {
                if !chapter.summary.isEmpty {
                    Text(chapter.summary)
                        .font(.callout)
                        .textSelection(.enabled)
                }
                if !chapter.decisions.isEmpty {
                    recapSubsection(title: "Decisions", items: chapter.decisions)
                }
                if !chapter.actionItems.isEmpty {
                    actionItemsSection(chapterIdx: idx, items: chapter.actionItems)
                }
                if !chapter.openQuestions.isEmpty {
                    recapSubsection(title: "Open questions", items: chapter.openQuestions)
                }
                if !isPrivate {
                    followupButton(chapterIdx: idx, label: "Follow-up draft")
                }
            }
            .padding(.top, 6)
        } label: {
            HStack(spacing: 8) {
                Text(chapter.title)
                    .font(.subheadline)
                    .fontWeight(.medium)
                // Tapping the time range jumps to the chapter's first
                // utterance in the Transcript tab.
                Button {
                    onOpenChapter(chapter)
                } label: {
                    Text("\(TranscriptFormatting.formatTimecode(chapter.startSec))–\(TranscriptFormatting.formatTimecode(chapter.endSec))")
                        .font(.caption)
                        .monospacedDigit()
                }
                .buttonStyle(.plain)
                .foregroundStyle(Color.accentColor)
                .help("Show in transcript")
                if !chapter.participants.isEmpty {
                    Text(chapter.participants.joined(separator: ", "))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
        }
    }

    /// Action items with the per-item Target conversion. A converted item
    /// keeps its row (link, not delete — DASH-03 spirit) and shows the
    /// created Target instead of the button.
    private func actionItemsSection(chapterIdx: Int, items: [ChapterActionItem]) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Action items")
                .font(.subheadline)
                .fontWeight(.medium)
            ForEach(Array(items.enumerated()), id: \.offset) { itemIdx, item in
                HStack(alignment: .top, spacing: 6) {
                    Text("•").foregroundStyle(.secondary)
                    Text(item.text)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    if let targetID = item.convertedTargetID {
                        Label("Target #\(targetID)", systemImage: "checkmark.circle.fill")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .help("Already converted to a Target")
                    } else {
                        // MEETPRIV: a Target feeds the briefing, day plan and
                        // chat prompts, so a private recording makes none.
                        Button("Target") {
                            onConvertActionItem(chapterIdx, itemIdx)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                        .disabled(isPrivate)
                        .help(isPrivate
                              ? "\(PrivateRecordingCopy.notSentToAI): no Target is made from it"
                              : "Create a Target from this action item")
                    }
                }
            }
        }
    }

    private func followupButton(chapterIdx: Int?, label: String) -> some View {
        Button {
            onFollowup(chapterIdx)
        } label: {
            Label(label, systemImage: "paperplane")
                .font(.caption)
        }
        .buttonStyle(.bordered)
        .controlSize(.small)
    }

    @ViewBuilder
    private var chaptersFooter: some View {
        if isPrivate {
            PrivateRecordingNotice()
        } else {
            chaptersActions
        }
    }

    @ViewBuilder
    private var chaptersActions: some View {
        errorLines
        HStack(spacing: 8) {
            // Destructive-ish: regeneration replaces the chapters wholesale.
            // Target links are re-keyed onto matching action items by the CLI
            // (CarryConvertedTargets), but items whose text changed lose the
            // link marker — hence the confirmation.
            Button {
                showRegenerateConfirm = true
            } label: {
                Label("Re-generate chapters",
                      systemImage: isGeneratingChapters ? "hourglass" : "arrow.triangle.2.circlepath")
                    .font(.caption)
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
            .disabled(isGeneratingChapters)
            .confirmationDialog(
                "Re-generate chapters?",
                isPresented: $showRegenerateConfirm,
                titleVisibility: .visible
            ) {
                Button("Re-generate", role: .destructive) { onGenerateChapters() }
                Button("Cancel", role: .cancel) {}
            } message: {
                Text(
                    "The current chapters are replaced. Links to created Targets are kept for "
                        + "action items whose text is unchanged; the Targets themselves are never deleted."
                )
            }

            // Recap regeneration must stay reachable once chapters exist —
            // the chapters view replaces the flat recap (with its retry
            // button), and for ad-hoc recordings this is the only path.
            if recapLine == nil {
                Button {
                    onRetryRecap()
                } label: {
                    Label(recapContent == nil ? "Generate recap" : "Re-generate recap",
                          systemImage: isRetrying ? "hourglass" : "arrow.triangle.2.circlepath")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(isRetrying)
            }
        }
    }

    // MARK: Legacy flat recap

    @ViewBuilder
    private var legacyRecap: some View {
        if let content = recapContent {
            if recapFromOtherSource {
                Label(
                    "Event recap — generated from a different recording or source of this meeting, not from this recording.",
                    systemImage: "info.circle")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            if !content.summary.isEmpty {
                Text(content.summary)
                    .font(.callout)
                    .textSelection(.enabled)
            }
            if !content.keyDecisions.isEmpty {
                recapSubsection(title: "Decisions", items: content.keyDecisions)
            }
            if !content.actionItems.isEmpty {
                recapSubsection(title: "Action items", items: content.actionItems)
            }
            if !content.openQuestions.isEmpty {
                recapSubsection(title: "Open questions", items: content.openQuestions)
            }
        } else if recapLine == nil {
            VStack(spacing: 8) {
                Text("No recap yet")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 24)
        }

        if isPrivate {
            PrivateRecordingNotice()
        } else {
            legacyRecapActions
        }
    }

    @ViewBuilder
    private var legacyRecapActions: some View {
        if let chaptersLine {
            LocalWaitCard(title: "Chapters", line: chaptersLine, isWaiting: localState?.chapters == .waiting,
                          error: chaptersError, buttonTitle: "Generate chapters", isRunning: isGeneratingChapters,
                          action: onGenerateChapters)
        }
        HStack(spacing: 8) {
            if recapLine == nil {
                Button {
                    onRetryRecap()
                } label: {
                    Label(recapContent == nil ? "Generate recap" : "Re-generate",
                          systemImage: isRetrying ? "hourglass" : "arrow.triangle.2.circlepath")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(isRetrying)
            }

            // Chapters need per-utterance timecodes — the button only shows
            // when segments exist (legacy rows re-transcribe first).
            if hasSegments, chaptersLine == nil {
                Button {
                    onGenerateChapters()
                } label: {
                    Label("Generate chapters",
                          systemImage: isGeneratingChapters ? "hourglass" : "sparkles")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(isGeneratingChapters)
            }
        }

        errorLines
    }

    private func recapSubsection(title: String, items: [String]) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(.subheadline)
                .fontWeight(.medium)
            ForEach(Array(items.enumerated()), id: \.offset) { _, text in
                HStack(alignment: .top, spacing: 6) {
                    Text("•").foregroundStyle(.secondary)
                    Text(text)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
    }
}

// MARK: - Follow-up draft sheet

/// Copyable follow-up draft (per chapter or whole meeting). The draft is
/// ephemeral: nothing is persisted and nothing is ever auto-sent — the only
/// exit is Copy or Close.
struct FollowupDraftSheet: View {
    let chapterTitle: String?
    let isLoading: Bool
    let errorMessage: String?
    let draft: String
    let onClose: () -> Void

    @State private var copied = false

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text(chapterTitle.map { "Follow-up: \($0)" } ?? "Follow-up: whole meeting")
                    .font(.headline)
                Spacer()
                Button("Close") { onClose() }
                    .keyboardShortcut(.cancelAction)
            }

            if isLoading {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Drafting in your voice…")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
                .frame(maxWidth: .infinity, minHeight: 120)
            } else if let errorMessage {
                Label(errorMessage, systemImage: "exclamationmark.triangle.fill")
                    .font(.callout)
                    .foregroundStyle(.red)
                    .frame(maxWidth: .infinity, minHeight: 120, alignment: .topLeading)
            } else {
                ScrollView {
                    Text(draft)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(8)
                }
                .frame(minHeight: 120, maxHeight: 320)
                .background(Color(.textBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: 8))

                HStack {
                    Spacer()
                    Button {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(draft, forType: .string)
                        copied = true
                        Task { try? await Task.sleep(for: .seconds(2)); copied = false }
                    } label: {
                        Label(copied ? "Copied" : "Copy", systemImage: copied ? "checkmark" : "doc.on.doc")
                    }
                    .buttonStyle(.borderedProminent)
                    .controlSize(.small)
                    .disabled(draft.isEmpty)
                }
            }
        }
        .padding(16)
        .frame(width: 440)
    }
}

// MARK: - Notes tab

/// Publishable meeting notes: generate (AI, via TranscriptNotesCenter) →
/// rendered markdown by default (pencil toggles the raw TextEditor with its
/// debounced autosave) → Copy puts HTML + raw markdown on the pasteboard so
/// pasting into Slack/Mail keeps the formatting.
struct RecordingNotesTab: View {
    let notesMD: String?
    /// Text of an earlier tab that is not in the row.
    let unsaved: UnsavedNotes?
    /// MEETPRIV-01: Generate gives way to `PrivateRecordingNotice`; the
    /// owner's own notes stay editable.
    let isPrivate: Bool
    let onGenerate: () -> Void
    /// From Generate until the new notes are here: the text is read-only.
    let isGenerating: Bool
    let generationError: String?
    let onSave: (String) -> Void

    @State private var draft: RecordingNotesDraft
    @State private var copied = false

    /// `draft` is given by tests only.
    init(
        notesMD: String?,
        unsaved: UnsavedNotes? = nil,
        isPrivate: Bool,
        onGenerate: @escaping () -> Void,
        isGenerating: Bool,
        generationError: String?,
        onSave: @escaping (String) -> Void,
        draft: RecordingNotesDraft? = nil
    ) {
        self.notesMD = notesMD
        self.unsaved = unsaved
        self.isPrivate = isPrivate
        self.onGenerate = onGenerate
        self.isGenerating = isGenerating
        self.generationError = generationError
        self.onSave = onSave
        _draft = State(initialValue: draft ?? RecordingNotesDraft(notes: notesMD, unsaved: unsaved))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                if isPrivate {
                    PrivateRecordingNotice()
                } else {
                    Button {
                        generatePressed()
                    } label: {
                        Label(RecordingNotesRules.opensAsEditor(notes: notesMD) ? "Generate" : "Re-generate",
                              systemImage: "sparkles")
                            .font(.caption)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(isGenerating)
                }

                if isGenerating {
                    ProgressView().controlSize(.small)
                    Text("Generating notes…")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }

                Spacer()

                if hasText {
                    Button {
                        ComposedText.commit { draft.isEditing.toggle() }
                    } label: {
                        Label(draft.isEditing ? "Done" : "Edit", systemImage: draft.isEditing ? "checkmark" : "pencil")
                            .font(.caption)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(isGenerating)

                    Button {
                        ComposedText.commit { copyNotes() }
                    } label: {
                        Label(copied ? "Copied" : "Copy", systemImage: copied ? "checkmark" : "doc.on.doc")
                            .font(.caption)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }
            }

            if let error = generationError {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.red)
            }

            if !hasText && !isGenerating {
                Text("Generate publishable meeting notes from the transcript, edit them, then copy anywhere.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            if draft.isEditing && isGenerating {
                lockedText
            } else if draft.isEditing {
                TextEditor(text: editorText)
                    .font(.callout)
                    .scrollContentBackground(.hidden)
                    .padding(Spacing.compact)
                    .background(Color(.textBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: Radius.row))
            } else {
                ScrollView {
                    MarkdownView(text: draft.text)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Spacing.cozy)
                }
                .background(Color(.textBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: Radius.row))
            }
        }
        .padding(12)
        .onChange(of: draft.text) { draft.edited(save: onSave) }
        .onChange(of: notesMD) { draft.notesChanged(to: notesMD, unsaved: unsaved) }
        .onChange(of: unsaved) { draft.notesChanged(to: notesMD, unsaved: unsaved) }
        .onDisappear { draft.leave(isLocked: isGenerating, save: onSave) }
        .alert("Replace your notes?", isPresented: $draft.asksReplace) {
            Button("Replace", role: .destructive) { generate() }
            Button("Cancel", role: .cancel) {}
        }
    }

    /// Not a disabled editor: that one stays editable for AppKit, so it would
    /// keep the focus and the dictation mic.
    private var lockedText: some View {
        ScrollView {
            Text(draft.text)
                .font(.callout)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Spacing.cozy)
        }
        .background(Color(.textBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: Radius.row))
    }

    /// Refuses text while locked: the second guard, for a key that arrives
    /// before the editor has left the screen.
    private var editorText: Binding<String> {
        Binding(get: { draft.text }, set: { if !isGenerating { draft.text = $0 } })
    }

    private var hasText: Bool {
        !RecordingNotesRules.opensAsEditor(notes: draft.text)
    }

    /// HTML + raw markdown together: rich-text targets (Slack, Mail, Notes)
    /// take the HTML, plain-text editors get the markdown.
    private func copyNotes() {
        let item = NSPasteboardItem()
        item.setString(MarkdownToHTML.convert(draft.text), forType: .html)
        item.setString(draft.text, forType: .string)
        NSPasteboard.general.clearContents()
        NSPasteboard.general.writeObjects([item])
        copied = true
        Task { try? await Task.sleep(for: .seconds(2)); copied = false }
    }

    /// The phrase still being composed first: it is text to ask about and to save.
    private func generatePressed() {
        ComposedText.commit {
            if RecordingNotesRules.asksBeforeGenerate(draft: draft.text) {
                draft.asksReplace = true
            } else {
                generate()
            }
        }
    }

    /// The pending edit first, so its save can't land over the new notes.
    private func generate() {
        draft.flush(save: onSave)
        onGenerate()
    }
}

// MARK: - Transcript tab

/// Full transcript — the ONLY place the heavy blob is rendered. Rows with
/// persisted segments get the utterance list (speaker + timecode header per
/// merged utterance, hover-revealed delete, undo toast); legacy rows (NULL
/// segments) keep the flat text view. Soft delete only: the utterance is
/// flagged `deleted` and hidden, never removed — `onSetUtteranceDeleted`
/// performs the transactional `segments_json` + `transcript_text` rewrite.
///
/// Speaker identity: tapping a non-«Я» speaker label opens the Voices window
/// scoped to that speaker's samples (`onListenToSamples`) — labeling itself
/// now happens there, through the voice registry, not in a rename sheet.
struct RecordingTranscriptTab: View {
    let transcriptText: String
    let utterances: [TranscriptUtterance]?
    /// One-shot chapter → transcript jump: when set, the utterance list
    /// scrolls to this utterance idx and clears the binding (RecordingDetailView
    /// sets it before switching to this tab).
    @Binding var scrollTarget: Int?
    /// Whether speaker names changed since this recording's recap/notes were
    /// last generated — offers a one-tap regenerate instead of leaving stale
    /// names silently baked into them.
    let showRecapRefreshHint: Bool
    /// Returns whether the transactional rewrite landed — the toast only
    /// shows (and the undo only clears) on success.
    let onSetUtteranceDeleted: (_ idx: Int, _ deleted: Bool) async -> Bool
    let onListenToSamples: (_ speaker: String) -> Void
    let onRegenerateRecap: () -> Void

    @State private var hoveredIdx: Int?
    @State private var undoIdx: Int?
    @State private var undoDismissTask: Task<Void, Never>?

    var body: some View {
        Group {
            if let utterances {
                utteranceList(utterances)
            } else {
                legacyFlatText
            }
        }
        .overlay(alignment: .bottom) { undoToast }
        .onDisappear { clearUndo() }
    }

    private var legacyFlatText: some View {
        ScrollView {
            Text(transcriptText)
                .font(.callout)
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(12)
        }
    }

    private func utteranceList(_ utterances: [TranscriptUtterance]) -> some View {
        let visible = utterances.filter { !$0.deleted }
        return ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 8) {
                    if showRecapRefreshHint {
                        recapRefreshHint
                    }
                    if visible.isEmpty {
                        // Degenerate but valid: every utterance soft-deleted.
                        Text("All utterances deleted")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .frame(maxWidth: .infinity, alignment: .center)
                            .padding(.top, 24)
                    }
                    ForEach(visible) { utterance in
                        utteranceRow(utterance)
                            .id(utterance.idx)
                    }
                }
                .padding(12)
            }
            .onAppear { consumeScrollTarget(proxy) }
            .onChange(of: scrollTarget) { _, _ in consumeScrollTarget(proxy) }
        }
    }

    private func consumeScrollTarget(_ proxy: ScrollViewProxy) {
        guard let target = scrollTarget else { return }
        proxy.scrollTo(target, anchor: .top)
        scrollTarget = nil
    }

    /// Shown once a speaker relabel lands after this recording's recap/notes
    /// were generated — they still carry the old names until regenerated.
    private var recapRefreshHint: some View {
        HStack(spacing: 8) {
            Label("Speaker names were updated — regenerate the recap?", systemImage: "arrow.triangle.2.circlepath")
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer()
            Button("Regenerate", action: onRegenerateRecap)
                .buttonStyle(.bordered)
                .controlSize(.small)
        }
    }

    private func utteranceRow(_ utterance: TranscriptUtterance) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 8) {
                speakerLabel(utterance.speaker)
                Text(TranscriptFormatting.formatTimecode(utterance.startSec))
                    .font(.caption)
                    .monospacedDigit()
                    .foregroundStyle(.tertiary)
                Spacer()
                Button {
                    deleteUtterance(utterance.idx)
                } label: {
                    Image(systemName: "trash")
                        .font(.caption)
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .opacity(hoveredIdx == utterance.idx ? 1 : 0)
                // Invisible must also mean untappable — an opacity-0 button
                // stays hit-testable otherwise.
                .allowsHitTesting(hoveredIdx == utterance.idx)
                .help("Delete utterance")
            }
            Text(utterance.text)
                .font(.callout)
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(Color(.textBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: 8))
        .onHover { hovering in
            if hovering {
                hoveredIdx = utterance.idx
            } else if hoveredIdx == utterance.idx {
                hoveredIdx = nil
            }
        }
    }

    /// «Я» stays a plain label (the owner's cluster is not renameable); every
    /// other speaker label opens the Voices window on that speaker's samples.
    @ViewBuilder
    private func speakerLabel(_ speaker: String) -> some View {
        let label = Text(speaker)
            .font(.caption)
            .fontWeight(.semibold)
        if speaker == "Я" {
            label.foregroundStyle(Color.accentColor)
        } else {
            Button {
                onListenToSamples(speaker)
            } label: {
                label.foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            .help("Listen to samples")
        }
    }

    @ViewBuilder
    private var undoToast: some View {
        if let idx = undoIdx {
            HStack(spacing: 12) {
                Text("Utterance deleted")
                    .font(.callout)
                Button("Undo") {
                    // Keep the toast when the restore write failed, so the
                    // utterance stays recoverable without reopening the row.
                    Task {
                        if await onSetUtteranceDeleted(idx, false) {
                            clearUndo()
                        }
                    }
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 8)
            .background(.regularMaterial, in: Capsule())
            .shadow(radius: 4)
            .padding(.bottom, 12)
        }
    }

    private func deleteUtterance(_ idx: Int) {
        // No toast when the write failed — the detail view surfaces the error
        // and the transcript is unchanged, so "Utterance deleted" would lie.
        Task {
            guard await onSetUtteranceDeleted(idx, true) else { return }
            undoDismissTask?.cancel()
            undoIdx = idx
            undoDismissTask = Task {
                try? await Task.sleep(for: .seconds(5))
                guard !Task.isCancelled else { return }
                clearUndo()
            }
        }
    }

    private func clearUndo() {
        undoDismissTask?.cancel()
        undoDismissTask = nil
        undoIdx = nil
    }
}

// MARK: - Chat tab

/// Assistant chat about this meeting, on the shared embedded chat component
/// (the composer sits below the feed, outside its scroll).
struct RecordingChatTab: View {
    let engine: EmbeddedChatEngine
    let transcriptID: Int64

    var body: some View {
        EmbeddedChatView(engine: engine, placeholder: "Ask about this meeting…",
                         chipsKey: "chat.meeting.\(transcriptID)")
    }
}
