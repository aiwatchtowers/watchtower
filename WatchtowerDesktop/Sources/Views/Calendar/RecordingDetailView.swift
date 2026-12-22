import SwiftUI
import WatchtowerCore
import WatchtowerInterface

enum RecordingDetailTab: String, CaseIterable {
    case recap, notes, transcript, chat

    var title: String {
        switch self {
        case .recap: return "Recap"
        case .notes: return "Notes"
        case .transcript: return "Transcript"
        case .chat: return "Chat"
        }
    }
}

/// Single-view screen for one recording: header (title/date/duration/badges,
/// Private toggle, Export menu, link-to-event, delete) + four tabs. A private
/// recording (MEETPRIV) shows no AI action and no chat. The full transcript row is fetched
/// asynchronously on selection; the chat VM is created lazily on first
/// opening of the Chat tab (perf: opening a recording must not pay for the
/// heavy tabs).
struct RecordingDetailView: View {
    let transcriptID: Int64
    let onDeleted: () -> Void
    let onChanged: () -> Void
    /// Navigate to the Events tab with the given event expanded (linked-event
    /// header tap); the link carries the start time so the host can pin the
    /// event's day into the rendered window first. nil = no navigation
    /// affordance available from this host.
    var onOpenEvent: ((CalendarQueries.EventLink) -> Void)?
    /// Deselects the entry in the host list, dismissing this pane. nil when
    /// embedded under an event header that already carries the close button.
    var onClose: (() -> Void)?

    @Environment(AppState.self) private var appState
    @State private var transcript: MeetingTranscript?
    @State private var utterances: [TranscriptUtterance]?
    @State private var linkedEvent: CalendarQueries.EventLink?
    @State private var recapContent: MeetingRecap.Content?
    /// The recap the meeting chat's prompt carries
    /// (`MeetingChatSurface.recapContent`): unlike `recapContent`, never an
    /// event recap a private recording owns (MEETPRIV-02).
    @State private var chatRecapContent: MeetingRecap.Content?
    /// True when `recapContent` came from the event's `meeting_recaps` row and
    /// that row was generated from a different recording's transcript (or
    /// another source) than this one — the Recap tab needs a provenance note
    /// so it doesn't read like AI hallucination.
    @State private var recapFromOtherSource = false
    /// The `meeting_recaps` row on screen (only when it decoded — otherwise
    /// the tab shows the transcript's own `summary_json`, stamped by
    /// `summary_updated_at`) — feeds `showRecapRefreshHint`.
    @State private var shownRecap: RecordingRecap?
    @State private var chapters: MeetingChapters?
    @State private var tab: RecordingDetailTab = .recap
    /// The recording's chat conversation, resolved when the Chat tab opens.
    /// The chat itself lives in `AppState.embeddedChatCenter`: switching
    /// recordings or leaving never stops a reply.
    @State private var chatConversationID: Int64?
    @State private var chatError: String?
    /// Recordings whose first chat is being written (board #670), keyed by
    /// recording: another recording opened meanwhile starts its own.
    @State private var chatCreates = ChatCreateGate()
    @State private var isRetryingRecap = false
    @State private var showDeleteConfirm = false
    @State private var linkTarget: MeetingTranscript?
    @State private var errorMessage: String?
    @State private var transcriptScrollTarget: Int?
    /// The recording this pane shows now. `MeetingDetailView` reuses one
    /// pane across an event's recordings, and a write's completion runs
    /// against the struct it started from — so after an `await`, a write
    /// touches the screen only while `isShowing(_:)` its own recording.
    @State private var shownTranscriptID: Int64?
    /// The notes saves handed to the writer, in order (`saveNotes`).
    @State private var notesSaves = NotesSaveChain()
    /// Recordings whose Generate waits for the notes' save. A set, not the
    /// one on screen: the pane can move on and start a second one meanwhile.
    @State private var preparingNotesFor: Set<Int64> = []
    @State private var followup: FollowupState?
    /// `CallAudioGapNote` for this recording, read off-main from its
    /// activity sidecar in `load()`. Gone once retention sweeps the audio
    /// (the sidecar goes with it).
    @State private var callAudioNote: String?

    /// One in-flight follow-up draft request (sheet-scoped, ephemeral by
    /// design — the draft is never persisted; dismissing the sheet discards
    /// it, so no navigation-surviving center is needed).
    struct FollowupState: Identifiable {
        let id = UUID()
        let chapter: Int?
        let chapterTitle: String?
        var draft = ""
        var errorMessage: String?
        var isLoading = true
    }

    /// The pane's own error and the header action's, each once.
    private var errorLines: [String] {
        let lines = [errorMessage, appState.recordingActionsCenter.lastError[transcriptID]].compactMap { $0 }
        return lines.count == 2 && lines[0] == lines[1] ? [lines[0]] : lines
    }

    private var notesService: TranscriptSaveService? {
        guard let runner = ProcessCLIRunner.makeDefault() else { return nil }
        return TranscriptSaveService(runner: runner)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let transcript {
                header(transcript)
                Picker("", selection: $tab) {
                    ForEach(RecordingDetailTab.allCases, id: \.self) { t in
                        Text(t.title).tag(t)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .padding(.horizontal, 12)
                .padding(.bottom, 6)

                // Both lines: a stale load error must not hide a fresh
                // header-action failure, nor the other way round.
                ForEach(errorLines, id: \.self) { error in
                    Label(error, systemImage: "exclamationmark.triangle.fill")
                        .font(.caption)
                        .foregroundStyle(.red)
                        .padding(.horizontal, Spacing.medium)
                }
                if let notice = appState.recordingActionsCenter.notice[transcriptID] {
                    Label(notice, systemImage: "checkmark.circle")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Spacing.medium)
                }
                if let callAudioNote {
                    Label(callAudioNote, systemImage: "speaker.slash")
                        .font(.caption)
                        .foregroundStyle(.orange)
                        .padding(.horizontal, 12)
                        .padding(.bottom, 4)
                }

                tabContent(transcript)
            } else if let error = errorMessage {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.red)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ProgressView()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task(id: transcriptID) {
            shownTranscriptID = transcriptID
            tab = .recap
            chatConversationID = nil
            chatError = nil
            utterances = nil
            chapters = nil
            transcriptScrollTarget = nil
            followup = nil
            callAudioNote = nil
            await load()
        }
        // A run started from a pane that is gone reports to that pane:
        // without this read, the owner would type over the new notes.
        .onChange(of: appState.transcriptNotesCenter.generating.contains(transcriptID)) { wasRunning, isRunning in
            if wasRunning && !isRunning { Task { await load() } }
        }
        .sheet(isPresented: Binding(
            get: { followup != nil },
            set: { if !$0 { followup = nil } }
        )) {
            FollowupDraftSheet(
                chapterTitle: followup?.chapterTitle,
                isLoading: followup?.isLoading ?? true,
                errorMessage: followup?.errorMessage,
                draft: followup?.draft ?? ""
            ) { followup = nil }
        }
        .confirmationDialog(
            "Delete this recording?",
            isPresented: $showDeleteConfirm,
            titleVisibility: .visible
        ) {
            Button("Delete recording, notes and chat", role: .destructive) { deleteRecording() }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("The transcript, its meeting notes, chat and audio file will be removed. This cannot be undone.")
        }
        .sheet(item: $linkTarget) { t in
            LinkTranscriptSheet(transcript: t) {
                Task { await load() }
                onChanged()
            }
            .environment(appState)
        }
    }

    @ViewBuilder
    private func tabContent(_ transcript: MeetingTranscript) -> some View {
        let center = appState.transcriptNotesCenter
        let chaptersCenter = appState.transcriptChaptersCenter
        switch tab {
        case .recap:
            RecordingRecapTab(
                transcript: transcript,
                recapContent: recapContent,
                recapFromOtherSource: recapFromOtherSource,
                chapters: chapters,
                hasSegments: utterances != nil,
                isPrivate: transcript.isPrivate,
                onRetryRecap: retryRecap,
                isRetrying: isRetryingRecap,
                onGenerateChapters: generateChapters,
                isGeneratingChapters: chaptersCenter.generating.contains(transcriptID),
                chaptersError: chaptersCenter.lastError[transcriptID],
                onOpenChapter: openChapterInTranscript,
                onConvertActionItem: convertActionItem,
                onFollowup: generateFollowup)
        case .notes:
            // Bound to the row on screen, not to `transcriptID`: the pane
            // gets its next id before that recording's row is read, and the
            // tab's last flush must reach the recording it was typed for.
            let notesID = transcript.id ?? transcriptID
            let save: (String) -> Void = { saveNotes($0, for: notesID) }
            RecordingNotesTab(
                notesMD: transcript.notesMD,
                isPrivate: transcript.isPrivate,
                onGenerate: { generateNotes(transcript, id: notesID) },
                isGenerating: RecordingNotesRules.isLocked(
                    notesID, preparing: preparingNotesFor, generating: center.generating),
                generationError: center.lastError[notesID],
                onSave: save)
            .id(notesID)
        case .transcript:
            RecordingTranscriptTab(
                transcriptText: transcript.transcriptText,
                utterances: utterances,
                scrollTarget: $transcriptScrollTarget,
                // A private recording has no recap to regenerate (MEETPRIV-01).
                showRecapRefreshHint: showRecapRefreshHint && !transcript.isPrivate,
                onSetUtteranceDeleted: setUtteranceDeleted,
                onListenToSamples: { speaker in
                    Task { await appState.voiceRegistryCenter.relabel(transcriptID: transcriptID, clusterLabel: speaker) }
                },
                onRegenerateRecap: retryRecap
            )
        case .chat:
            if transcript.isPrivate {
                // MEETPRIV-01: no chat engine is ever built for it.
                PrivateRecordingNotice()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if let chatConversationID, let db = appState.databaseManager,
                      let spec = MeetingChatSurface.spec(
                        transcript: transcript, transcriptID: transcriptID, recapContent: chatRecapContent,
                        conversationID: chatConversationID, dbPool: db.dbPool) {
                let engine = appState.embeddedChatCenter.engine(for: spec)
                RecordingChatTab(engine: engine, transcriptID: transcriptID)
                    .embeddedChatVisibility(engine.spec.key, in: appState.embeddedChatCenter)
            } else if let chatError {
                VStack(spacing: 8) {
                    Label(chatError, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(.red)
                    Button("Try again") {
                        self.chatError = nil
                        openChat(transcript)
                    }
                    .controlSize(.small)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ProgressView()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .onAppear { openChat(transcript) }
            }
        }
    }

    private func header(_ transcript: MeetingTranscript) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 8) {
                if transcript.isPrivate {
                    PrivateRecordingBadge()
                }
                Text(transcript.title)
                    .font(.title3)
                    .fontWeight(.semibold)
                    .lineLimit(2)
                Spacer()
                RecordingHeaderActions(
                    transcript: transcript,
                    hasSegments: utterances != nil,
                    hasContent: utterances.map { $0.contains { !$0.deleted } }
                        ?? !transcript.transcriptText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                    center: appState.recordingActionsCenter,
                    readPrivate: readStoredPrivate,
                    onPrivateChanged: privateChanged
                ) { message in
                    if isShowing(transcript.id ?? -1) { errorMessage = message }
                }
                if transcript.eventID == nil {
                    Button {
                        linkTarget = transcript
                    } label: {
                        Label("Link to event…", systemImage: "link")
                            .font(.caption)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }
                Button(role: .destructive) {
                    showDeleteConfirm = true
                } label: {
                    Image(systemName: "trash")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .help("Delete recording with all its content")

                if let onClose {
                    // Close affordance for a detail pane — without it the pane
                    // can only be swapped, never dismissed.
                    Button(action: onClose) {
                        Image(systemName: "xmark.circle.fill")
                            .font(.title3)
                            .foregroundStyle(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help("Close")
                }
            }
            HStack(spacing: 8) {
                Text(TranscriptFormatting.formattedDate(transcript.createdAt))
                Text(TranscriptFormatting.formatDuration(transcript.durationSec))
                TranscriptLangBadges(langStatsJSON: transcript.langStats)
            }
            .font(.caption)
            .foregroundStyle(.secondary)

            // Linked-event affordance: resolvable event → tappable deep link
            // into the Events tab; event row pruned by sync retention → plain
            // informational label (never an error, never navigation).
            if transcript.eventID != nil {
                LinkedEventHeader(linkedEvent: linkedEvent, onOpenEvent: onOpenEvent)
            }

            // Audio playback (single-slot app-wide center; hidden once the
            // retention phase has swept the file).
            TranscriptAudioControl(transcript: transcript, center: appState.audioPlaybackCenter)
        }
        .padding(12)
    }

    // MARK: - Data

    /// One detail load's off-main fetch result (row + everything derived from
    /// its event), decoded once here so `body` never touches heavy blobs.
    private struct LoadedDetail {
        var row: MeetingTranscript?
        var recap: RecordingRecap?
        var chatRecap: MeetingRecap.Content?
        var link: CalendarQueries.EventLink?
        var utterances: [TranscriptUtterance]?
        var chapters: MeetingChapters?
        var callAudioNote: String?
    }

    private func load() async {
        guard let db = appState.databaseManager else { return }
        let transcriptID = transcriptID
        // Notes on their way to the row come first, or the read below would
        // put the text before them back on screen.
        _ = await notesSaves.save(for: transcriptID)?.value
        let notesTicket = notesSaves.ticket(for: transcriptID)
        do {
            let loaded = try await Task.detached(priority: .userInitiated) {
                try db.dbPool.read { conn -> LoadedDetail in
                    let row = try MeetingTranscriptQueries.fetch(conn, id: transcriptID)
                    // Durable transcript_id link first (survives the event's
                    // deletion), then the event_id lookup, then (below) the
                    // transcript's summary_json.
                    let recap = try MeetingRecapQueries.fetchForRecording(
                        conn, transcriptID: transcriptID, eventID: row?.eventID)
                    let chatRecap = try row.flatMap {
                        try MeetingChatSurface.recapContent(conn, transcript: $0, transcriptID: transcriptID)
                    }
                    var link: CalendarQueries.EventLink?
                    if let eventID = row?.eventID {
                        // Lightweight (title + start_time); nil when the event
                        // row is gone — the header degrades to a plain label.
                        link = try CalendarQueries.fetchEventLink(conn, id: eventID)
                    }
                    // The sidecar is read here, off-main with the rest, so
                    // every field lands in one main-actor turn.
                    return LoadedDetail(row: row, recap: recap, chatRecap: chatRecap, link: link,
                                        utterances: row?.utterances, chapters: row?.parsedChapters,
                                        callAudioNote: CallAudioGapNote.load(audioPath: row?.audioPath))
                }
            }.value
            // The pane moved to another recording during the read: its own
            // load fills the screen, this one must not overwrite it.
            guard isShowing(transcriptID) else { return }
            var row = loaded.row
            if let shown = transcript, shown.id == transcriptID, notesSaves.ticket(for: transcriptID) != notesTicket {
                // Saved during the read: the row on screen follows that save.
                row?.notesMD = shown.notesMD
            }
            transcript = row
            if loaded.row?.isPrivate == true {
                // Made private elsewhere (the CLI, another window) while a
                // chat engine of it was alive.
                MeetingChatSurface.recordingTurnedPrivate(transcriptID, shownRow: &transcript,
                                                          chats: appState.embeddedChatCenter)
            }
            linkedEvent = loaded.link
            callAudioNote = loaded.callAudioNote
            // Segments and chapters decoded ONCE here (off-main, alongside
            // the fetch), never in body evaluations or row builders.
            utterances = loaded.utterances
            chapters = loaded.chapters
            // Event recap wins; ad-hoc (or collision-guarded) recap falls back
            // to the transcript's own summary_json. Decoded ONCE here, never
            // in row builders.
            let eventRecapContent = loaded.recap?.recap.parsed
            recapContent = eventRecapContent ?? loaded.row?.parsedSummary
            chatRecapContent = loaded.chatRecap
            // An exact source-text match means the event recap WAS generated
            // from this recording's own transcript; anything else (including
            // no event recap at all, or a recap row whose recap_json failed
            // to decode so `parsed` is nil and the tab falls back to this
            // recording's own summary) is either this recording's own
            // summary or none, so no note is needed. Gating on `parsed` (not
            // just `recap != nil`) keeps the note tied to what is actually
            // displayed.
            //
            // Known limitation: this exact-match formula does not survive a
            // later utterance soft-delete, which rewrites `transcript_text`
            // (see `setUtteranceDeleted`) — a recording's own recap can then
            // read as "from a different source" even though nothing else
            // changed. The caption's "different recording or source" wording
            // keeps this only mildly over-cautious; a robust fix would need
            // the originating transcript id persisted on `meeting_recaps`
            // (out of scope here).
            recapFromOtherSource = eventRecapContent != nil
                && loaded.recap?.recap.sourceText != loaded.row?.transcriptText
            shownRecap = eventRecapContent != nil ? loaded.recap : nil
        } catch {
            if isShowing(transcriptID) { errorMessage = error.localizedDescription }
        }
    }

    /// Soft delete / undo for one utterance: the transactional
    /// `segments_json` + `transcript_text` rewrite (see
    /// `MeetingTranscriptQueries.setUtteranceDeleted`), then a reload so
    /// every tab sees the rebuilt text. Returns whether the write landed —
    /// the transcript tab gates its "deleted" toast on it. The write runs off
    /// the main thread, so a busy database never freezes the screen; a pane
    /// that moved to another recording meanwhile shows no toast for it.
    private func setUtteranceDeleted(idx: Int, deleted: Bool) async -> Bool {
        guard let db = appState.databaseManager else { return false }
        let transcriptID = transcriptID
        do {
            try await db.dbPool.write { conn in
                try MeetingTranscriptQueries.setUtteranceDeleted(
                    conn, id: transcriptID, idx: idx, deleted: deleted)
            }
            // The chat's prompts are rebuilt from the reloaded row on the next
            // render (`MeetingChatSurface.spec`), so a later first turn never
            // carries the deleted utterance; a reply in flight keeps going.
            onChanged()
            guard isShowing(transcriptID) else { return false }
            Task { await load() }
            return true
        } catch {
            if isShowing(transcriptID) { errorMessage = error.localizedDescription }
            return false
        }
    }

    private func isShowing(_ id: Int64) -> Bool {
        shownTranscriptID == id
    }

    /// Whether speaker names changed after the recap on screen was generated
    /// (`MeetingTranscript.recapPredatesSpeakerNames`).
    private var showRecapRefreshHint: Bool {
        transcript?.recapPredatesSpeakerNames(shownRecap: shownRecap) ?? false
    }

    /// An existing conversation opens at once (a read); a recording's first
    /// chat is created off the main thread (board #670) and shows once
    /// written, while this pane still shows that recording. The spinner stays
    /// meanwhile; one create per recording at a time.
    private func openChat(_ transcript: MeetingTranscript) {
        guard let db = appState.databaseManager else {
            chatError = "Couldn't open the chat: the database isn't open."
            return
        }
        let id = transcriptID
        do {
            if let existing = try MeetingChatSurface.existingConversationID(transcriptID: id, dbPool: db.dbPool) {
                chatConversationID = existing
                return
            }
        } catch {
            chatOpenFailed(error, transcriptID: id)
            return
        }
        let key = String(id)
        guard chatCreates.begin(key) else { return }
        Task {
            defer { chatCreates.end(key) }
            do {
                let created = try await MeetingChatSurface.conversationID(
                    transcriptID: id, title: transcript.title, dbPool: db.dbPool, writes: appState.chatWrites)
                if isShowing(id) { chatConversationID = created }
            } catch {
                if isShowing(id) { chatOpenFailed(error, transcriptID: id) }
            }
        }
    }

    private func chatOpenFailed(_ error: Error, transcriptID id: Int64) {
        NSLog("RecordingDetailView: opening the chat of recording %lld failed: %@", id, String(describing: error))
        chatError = "Couldn't open the chat: \(error.localizedDescription)"
    }

    /// The row's stored flag, for `RecordingActionsCenter.setPrivate`'s
    /// read-back after a failed change.
    private var readStoredPrivate: @Sendable () async throws -> Bool {
        let db = appState.databaseManager
        let transcriptID = transcriptID
        return {
            guard let db else { throw DatabaseNotOpen() }
            return try await db.dbPool.read { try MeetingTranscriptQueries.fetch($0, id: transcriptID)?.isPrivate == true }
        }
    }

    private struct DatabaseNotOpen: LocalizedError {
        var errorDescription: String? { "the database isn't open" }
    }

    /// The CLI set the flag. Turning it on stops this recording's chat
    /// (`MeetingChatSurface.recordingTurnedPrivate`); then the row reloads
    /// so every tab follows the flag.
    private func privateChanged(_ isPrivate: Bool) {
        let id = transcriptID
        if isPrivate {
            MeetingChatSurface.recordingTurnedPrivate(id, shownRow: &transcript, chats: appState.embeddedChatCenter)
        }
        onChanged()
        guard isShowing(id) else { return }
        Task { await load() }
    }

    /// MEETPRIV-01: the AI actions (and the action item → Target button,
    /// whose Target feeds AI prompts) are off for a private recording; this
    /// guard keeps a stale button from reaching the CLI or the query, which
    /// refuse too.
    private var aiActionsAllowed: Bool {
        transcript?.isPrivate == false
    }

    private func retryRecap() {
        guard aiActionsAllowed else { return }
        guard let service = notesService else {
            errorMessage = "watchtower CLI not found"
            return
        }
        isRetryingRecap = true
        Task {
            defer { isRetryingRecap = false }
            do {
                _ = try await service.retryRecap(transcriptID: transcriptID)
                await load()
                onChanged()
            } catch {
                errorMessage = error.localizedDescription
            }
        }
    }

    private func generateChapters() {
        guard aiActionsAllowed else { return }
        guard let service = notesService else {
            errorMessage = "watchtower CLI not found"
            return
        }
        appState.transcriptChaptersCenter.generate(
            transcriptID: transcriptID, service: service
        ) {
            Task { await load() }
            onChanged()
        }
    }

    /// Chapter → transcript jump: scroll target = the first non-deleted
    /// utterance at or after the chapter start, then switch tabs.
    private func openChapterInTranscript(_ chapter: MeetingChapter) {
        if let utterances {
            transcriptScrollTarget = MeetingChapters.firstUtteranceIdx(
                in: utterances, atOrAfter: chapter.startSec)
        }
        tab = .transcript
    }

    /// Action item → Target: one query-layer call
    /// (`MeetingTranscriptQueries.convertActionItemToTarget`) creates the
    /// Target and stamps converted_target_id inside chapters_json in ONE
    /// write transaction (link, not delete — DASH-03 spirit; any stamp
    /// failure rolls the Target insert back), then reloads so the recap tab
    /// shows the converted state.
    private func convertActionItem(chapterIdx: Int, itemIdx: Int) {
        guard aiActionsAllowed, let db = appState.databaseManager else { return }
        let transcriptID = transcriptID
        Task {
            do {
                _ = try await db.dbPool.write { conn in
                    try MeetingTranscriptQueries.convertActionItemToTarget(
                        conn, transcriptID: transcriptID,
                        chapterIdx: chapterIdx, itemIdx: itemIdx)
                }
                onChanged()
            } catch MeetingTranscriptQueries.ActionItemConversionError.alreadyConverted {
                // Benign double-click / stale view — reload to show the stamp.
            } catch {
                if isShowing(transcriptID) { errorMessage = error.localizedDescription }
            }
            // Another recording on screen now: its own load stands.
            guard isShowing(transcriptID) else { return }
            await load()
        }
    }

    /// Follow-up draft (per chapter, or whole meeting when chapterIdx nil):
    /// opens the sheet in its loading state and fills it when the CLI
    /// returns. The draft is shown copyable only — never auto-sent.
    private func generateFollowup(chapterIdx: Int?) {
        guard aiActionsAllowed else { return }
        guard let service = notesService else {
            errorMessage = "watchtower CLI not found"
            return
        }
        let title = chapterIdx.flatMap { idx in
            chapters.flatMap { $0.chapters.indices.contains(idx) ? $0.chapters[idx].title : nil }
        }
        let state = FollowupState(chapter: chapterIdx, chapterTitle: title)
        followup = state
        Task {
            do {
                let result = try await service.generateFollowup(
                    transcriptID: transcriptID, chapter: chapterIdx)
                guard followup?.id == state.id else { return } // sheet closed/replaced
                followup?.draft = result.draft
                followup?.isLoading = false
            } catch {
                guard followup?.id == state.id else { return }
                followup?.errorMessage = error.localizedDescription
                followup?.isLoading = false
            }
        }
    }

    /// Starts once the notes' last save landed; a failed one starts nothing
    /// and its error is on screen. The pane may show another recording by
    /// then: `id` stays the one Generate was pressed for.
    private func generateNotes(_ row: MeetingTranscript, id: Int64) {
        guard !row.isPrivate, !preparingNotesFor.contains(id) else { return }
        // At once, not when the task starts: nothing typed in between.
        preparingNotesFor.insert(id)
        let lastSave = notesSaves.save(for: id)
        Task {
            _ = await NotesGeneration.run(
                lastSave: lastSave,
                preparing: { waits in
                    if waits { preparingNotesFor.insert(id) } else { preparingNotesFor.remove(id) }
                },
                generate: { startNotesRun(row, id: id) })
        }
    }

    private func startNotesRun(_ row: MeetingTranscript, id: Int64) {
        // MEETPRIV-01: made private while the save ran.
        let current = transcript.flatMap { $0.id == id ? $0 : nil } ?? row
        guard !current.isPrivate else { return }
        guard let service = notesService else {
            if isShowing(id) { errorMessage = "watchtower CLI not found" }
            return
        }
        // The new notes are read by the `generating` change in `body`.
        appState.transcriptNotesCenter.generate(transcriptID: id, service: service, onFinished: onChanged)
    }

    /// Saves in its own task (not the caller's), so the tab cancels its
    /// debounce task freely and a save already handed over still lands. Each
    /// save awaits the one before it (`NotesSaveChain`): an older draft can
    /// never land after a newer one (the debounced save, then the flush as
    /// the pane goes away). A queued save that a newer draft of the same
    /// recording overtook while it waited skips its write — only the newest
    /// draft is written; another recording's save never skips this one.
    private func saveNotes(_ markdown: String, for transcriptID: Int64) {
        guard let db = appState.databaseManager else { return }
        // The chain object itself, not the @State: the flush's task outlives
        // the pane.
        let chain = notesSaves
        let (previous, ticket) = chain.enqueue(transcriptID)
        chain.last = Task {
            _ = await previous?.value
            guard chain.isNewest(ticket, for: transcriptID) else { return true }
            do {
                try await db.dbPool.write { conn in
                    try MeetingTranscriptQueries.saveNotes(conn, id: transcriptID, markdown: markdown)
                }
                // The row on screen follows, so the tab opened again shows
                // this text; a newer draft on its way brings its own.
                if transcript?.id == transcriptID, chain.isNewest(ticket, for: transcriptID) {
                    transcript?.notesMD = markdown
                }
                onChanged()
                return true
            } catch {
                // The final flush runs as the pane goes away, with nobody left to
                // read `errorMessage`: keep a trace as well.
                NSLog("RecordingDetailView: could not save notes: %@", error.localizedDescription)
                if isShowing(transcriptID) { errorMessage = error.localizedDescription }
                chain.dropFailed(ticket, for: transcriptID)
                return false
            }
        }
    }

    private func deleteRecording() {
        let transcriptID = transcriptID
        if appState.audioPlaybackCenter.activeTranscriptID == transcriptID {
            appState.audioPlaybackCenter.pause()
        }
        let writes = appState.chatWrites
        Task {
            do {
                // Go deletes the recording with its meeting chat, then its
                // audio file after the commit (`meetings.delete`).
                let _: MeetingsDeleteResponse = try await writes.perform(.meetingsDelete) {
                    MeetingsDeleteRequest(requestID: $0, transcriptID: transcriptID)
                }
                appState.embeddedChatCenter.dropContext(type: MeetingChatSurface.contextType, id: String(transcriptID))
                // The pane moved to another of the event's recordings
                // meanwhile: keep it open, only refresh the list.
                if isShowing(transcriptID) { onDeleted() } else { onChanged() }
            } catch {
                if isShowing(transcriptID) { errorMessage = error.localizedDescription }
            }
        }
    }
}
