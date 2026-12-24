import SwiftUI
import WatchtowerCore

/// Recordings attached to a calendar event, shown under the recap in
/// `MeetingNotesView`. Each transcript is a `DisclosureGroup` exposing duration,
/// date, per-language window counts, the selectable transcript text, and — when
/// applicable — retry-recap / re-transcribe actions.
struct TranscriptSectionView: View {
    let eventID: String
    /// Whether the event already has a recap; drives whether "Retry recap" shows.
    let hasRecap: Bool
    /// Called after an action changes the DB so the host can refresh its recap.
    let onChanged: () -> Void

    @Environment(AppState.self) private var appState
    @State private var transcripts: [MeetingTranscript] = []
    /// Why a recording's recap is missing (`ai_local_state`).
    @State private var localStates: [Int64: RecordingLocalState] = [:]
    /// The recordings with a recap of their own, not only their event's.
    @State private var ownRecaps: Set<Int64> = []
    @State private var errorMessage: String?
    /// Reads begun so far; only the last one's rows are shown.
    @State private var loads = 0

    static let bottomGap: CGFloat = 20

    var body: some View {
        // Not a Group: an empty one runs no `onAppear`, so nothing would ever load.
        VStack(alignment: .leading, spacing: 0) {
            if !transcripts.isEmpty {
                VStack(alignment: .leading, spacing: 10) {
                    HStack(spacing: 6) {
                        Image(systemName: "waveform")
                            .foregroundStyle(.blue)
                        Text("Recordings")
                            .font(.headline)
                    }

                    if let errorMessage {
                        Text(errorMessage)
                            .font(.caption)
                            .foregroundStyle(.red)
                    }

                    ForEach(transcripts, id: \.id) { transcript in
                        transcriptRow(transcript)
                    }
                }
                // The host's gap, here so that an event without recordings has none.
                .padding(.bottom, Self.bottomGap)
            }
        }
        .onAppear(perform: load)
        .onChange(of: hasRecap) { load() }
        // A run for one of these ended, whichever screen started it.
        .onChange(of: appState.transcriptRecapCenter.ended) { before, now in
            guard transcripts.compactMap(\.id).contains(where: { before[$0] != now[$0] }) else { return }
            load()
            onChanged()
        }
        .followsLocalWaits(localStates, in: appState.databaseManager) {
            load()
            onChanged()
        }
        .onChange(of: appState.meetingRecorderCenter.savedTick) { _, _ in
            // A just-saved transcription lands as a new row — and its save may
            // have generated the event's recap, so the host must refetch too
            // (record → recap appears without reopening the event). Keyed on the
            // save counter rather than the recorder settling: `phase` stays
            // non-idle while the rest of the queue drains.
            load()
            onChanged()
        }
    }

    private func transcriptRow(_ transcript: MeetingTranscript) -> some View {
        DisclosureGroup {
            VStack(alignment: .leading, spacing: 8) {
                TranscriptLangBadges(langStatsJSON: transcript.langStats)

                // A transcript saved while the event already had a recap keeps
                // its own recap in summary_json (the Go guard never overwrites
                // the event's) — surface it so it isn't invisible.
                if let summary = transcript.parsedSummary?.summary, !summary.isEmpty {
                    Text(summary)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }

                TranscriptTextBox(transcript: transcript)

                TranscriptAudioControl(transcript: transcript, center: appState.audioPlaybackCenter)

                if transcript.isPrivate {
                    PrivateRecordingNotice()
                }

                recapStatus(transcript)

                HStack(spacing: 8) {
                    // MEETPRIV-01: no AI action on a private recording.
                    if !hasRecap && !transcript.isPrivate && recapLine(transcript) == nil {
                        Button {
                            retryRecap(transcript)
                        } label: {
                            Label("Retry recap", systemImage: "arrow.triangle.2.circlepath")
                                .font(.caption)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(isRetrying(transcript))
                    }

                    if transcript.audioPath != nil {
                        Button {
                            reTranscribe(transcript)
                        } label: {
                            Label("Re-transcribe", systemImage: "waveform.badge.magnifyingglass")
                                .font(.caption)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(appState.meetingRecorderCenter.isBusy)
                    }
                }
            }
            .padding(.top, 6)
        } label: {
            HStack(spacing: 8) {
                if transcript.isPrivate {
                    PrivateRecordingBadge()
                }
                Text(TranscriptFormatting.formatDuration(transcript.durationSec))
                    .font(.callout)
                Text(TranscriptFormatting.formattedDate(transcript.createdAt))
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
    }

    // MARK: - Missing recap

    /// A recap is on screen: the event's, or the one the recording keeps.
    private func showsRecap(_ transcript: MeetingTranscript) -> Bool {
        hasRecap || transcript.parsedSummary != nil
    }

    private func localState(_ transcript: MeetingTranscript) -> RecordingLocalState? {
        transcript.id.flatMap { localStates[$0] }
    }

    private func recapLine(_ transcript: MeetingTranscript) -> String? {
        transcript.isPrivate ? nil : localState(transcript)?.recapLine(hasRecap: showsRecap(transcript))
    }

    private func isRetrying(_ transcript: MeetingTranscript) -> Bool {
        transcript.id.map { appState.transcriptRecapCenter.retrying.contains($0) } ?? false
    }

    @ViewBuilder
    private func recapStatus(_ transcript: MeetingTranscript) -> some View {
        let state = localState(transcript)
        let error = transcript.id.flatMap { appState.transcriptRecapCenter.error($0, state: state) }
        if let line = recapLine(transcript) {
            LocalWaitCard(title: "Recap", line: line, isWaiting: state?.recap == .waiting, error: error,
                          buttonTitle: "Retry recap", isRunning: isRetrying(transcript)) { retryRecap(transcript) }
        } else if !transcript.isPrivate {
            GenerationErrorLine(error: error)
        }
    }

    // MARK: - Actions

    private func retryRecap(_ transcript: MeetingTranscript) {
        // MEETPRIV-01: the button is hidden for a private recording; this
        // keeps a stale one from reaching the CLI (which refuses too).
        guard !transcript.isPrivate, let id = transcript.id else { return }
        guard let runner = ProcessCLIRunner.makeDefault() else {
            errorMessage = "watchtower CLI not found"
            return
        }
        appState.transcriptRecapCenter.retry(
            transcriptID: id, service: TranscriptSaveService(runner: runner), hasOwnRecap: ownRecaps.contains(id)
        ) { [pool = appState.databaseManager?.dbPool] in
            await RecordingLocalStateQueries.current(pool, transcriptID: id)?.recap == .waiting
        }
    }

    private func reTranscribe(_ transcript: MeetingTranscript) {
        guard let audioPath = transcript.audioPath else { return }
        let center = appState.meetingRecorderCenter
        Task {
            // The kept transcript is cleared before the retry reads it.
            await center.prepareRetry(
                audioURL: URL(fileURLWithPath: audioPath),
                eventID: transcript.eventID,
                title: transcript.title,
                isPrivate: transcript.isPrivate
            )
            await center.retryTranscription(config: .fromDefaults())
            load()
            onChanged()
        }
    }

    // MARK: - Data

    private func load() {
        guard let db = appState.databaseManager else { return }
        let eventID = eventID
        loads += 1
        let turn = loads
        Task {
            do {
                let loaded = try await db.dbPool.read { conn in
                    let rows = try MeetingTranscriptQueries.fetchForEvent(conn, eventID: eventID)
                    let ids = rows.compactMap(\.id)
                    let own = try ids.filter { try MeetingRecapQueries.fetch(conn, transcriptID: $0) != nil }
                        + rows.filter { $0.parsedSummary != nil }.compactMap(\.id)
                    return (rows, try RecordingLocalStateQueries.fetch(conn, transcriptIDs: ids), Set(own))
                }
                guard turn == loads else { return } // a later read has newer rows
                (transcripts, localStates, ownRecaps) = loaded
                for transcript in transcripts {
                    guard let id = transcript.id else { continue }
                    appState.transcriptRecapCenter.seen(
                        transcriptID: id, hasOwnRecap: ownRecaps.contains(id),
                        state: localStates[id], isPrivate: transcript.isPrivate)
                }
            } catch {
                // Render-nothing on failure, but never silently: an empty section
                // and a failed read must be distinguishable in the logs.
                print("TranscriptSectionView load failed: \(error)")
            }
        }
    }
}

/// A recording's text, read once its row is open (`fetchForEvent` leaves it out).
private struct TranscriptTextBox: View {
    let transcript: MeetingTranscript

    @Environment(AppState.self) private var appState
    @State private var text = ""
    @State private var errorMessage: String?

    var body: some View {
        ScrollView {
            Text(errorMessage ?? text)
                .font(.callout)
                .foregroundStyle(errorMessage == nil ? AnyShapeStyle(.primary) : AnyShapeStyle(Tone.error))
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .frame(maxHeight: 300)
        .task(id: transcript.updatedAt) {
            guard let id = transcript.id, let db = appState.databaseManager else { return }
            do {
                text = try await db.dbPool.read { try MeetingTranscriptQueries.fetchText($0, id: id) } ?? ""
                errorMessage = nil
            } catch is CancellationError { // the row was closed
            } catch {
                errorMessage = error.localizedDescription
            }
        }
    }
}
