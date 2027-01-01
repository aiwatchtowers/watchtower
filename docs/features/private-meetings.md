# Private meetings and transcript export

The owner can mark a recording **private**: it is transcribed on the Mac and never sent to an AI provider. The owner can also **export** any transcript, private or not. Guide: [private recordings and export](../guide/features/meeting-recording-private-and-export.md). Contracts, with the full list of readers and guard tests: [meetings inventory](../inventory/meetings.md), MEETPRIV-01 to MEETPRIV-05. The recorder itself: [meeting-transcriber.md](meeting-transcriber.md).

## Data

- `meeting_transcripts.private` (0 or 1, default 0). It can be set at capture start, changed while the recording captures or waits in the queue, and toggled on the saved recording. Before the save the flag lives in `pending_transcripts.private` and `ProcessingJob`.
- Trigger `meeting_transcripts_private_kb_dirty` marks the recording, the recaps it owns and the artifacts kept from its meeting chat in `kb_dirty` on every flip. The Desktop writes the flag without moving any index cursor, so without the trigger the knowledge index would never notice.
- Trigger `meeting_transcripts_private_delete_recaps` deletes the recaps a private recording owns when the recording is deleted. The foreign key `meeting_recaps.transcript_id` is `ON DELETE SET NULL`, and a recap without a recording (its `source_text` is the full transcript) is one every reader serves. A public recording's recap outlives it.

## Rules for code that reads recordings

- **A reader whose output can reach a model skips private rows and the recaps they own.** A new reader does the same and gets a guard test.
- The safe call is the default one. `ListMeetingTranscripts` leaves private rows out unless `IncludePrivate` is set (only the CLI `transcript list` sets it). For recaps use `GetMeetingRecapForAI` (in Swift `MeetingRecapQueries.fetchForRecordingForAI`) or the SQL condition `db.RecapNotPrivate`; for chat rows `db.ChatNotPrivateMeeting`.
- The plain `GetMeetingRecap`, and Swift's `MeetingRecapQueries.fetch` and `fetchForRecording`, do not filter. They serve writers and the owner's own views and must never feed a prompt.
- `meeting.TranscriptForAI` guards every generator: `recording <id> is private`, exit 1, nothing written. The save path uses it too, so a flag that lands during a save still stops the generators.
- The recap upsert keeps a private recording's `transcript_id` whatever the writer passes, so no rewrite can strip the ownership that hides the recap. A public recording's row follows the writer: a pasted recap unlinks it. `meeting-prep recap --event-id E` refuses when a private recording owns E's recap.
- The owner's search on the Meetings tab does show private recordings. Its index `transcripts_prefix_fts` includes them, so no Go code may read it.
- Linking a private recording to an event copies nothing into `meeting_recaps` (`MeetingTranscriptQueries.linkToEvent`).
- Ideas and memory already mined from a recording stay when it turns private; the toggle's confirmation says so.

Out of reach of the contract: a workbench agent with a shell can read the database or the recordings folder. The phone receives the recording (end-to-end encrypted, the owner's own device), but its chat uses the same tools and sees nothing.

## CLI

All under `watchtower meeting-prep transcript`; code in `cmd/meeting_transcript.go`, `cmd/meeting_transcript_export.go`, renderer in `internal/meeting/export.go`.

- `save … --private` stores the row and skips the recap and chapters. Envelope: `recap_ok: false`, `recap_skipped: true`, `recap_skipped_reason: "private"`, and the same three keys for chapters. The too-short skip carries no reason key.
- `private <id> on|off` prints `{"id":N,"private":true|false}`. `on` also drops the knowledge documents in the same process (`kb.DropPrivateRecording`). If that fails after the flag is set, the command still exits 0, because the flag is the main effect; it adds `kb_drop_error` to the JSON and warns on stderr, and the next index pass removes the documents.
- `export <id> --format txt|md|srt|json [--output <file>]` writes to stdout, or atomically to a 0600 file. Deleted utterances are never exported.
  - `srt` without timed segments fails: `transcript <id>: no timed segments`. The other formats with nothing left fail: `transcript <id>: nothing to export`. Both exit 1 and write no file.
  - `json` keys: `id`, `title`, `event_id`, `created_at`, `duration_sec`, `private`, `segments` (`start_sec`, `end_sec`, `speaker`, `text`), `transcript_text`.
  - A row without segments exports its flat `transcript_text`. A failed event lookup only drops the event from the `md` header.
  - An AI agent is refused while On This Mac Only keeps meetings on the Mac, or when that setting cannot be read (MEETPRIV-05).

## Desktop

- **The flag.** `transcription.privateByDefault` applies to the plain Record button, Join's auto-record and iPhone recordings (the phone has no choice of its own). Stop reads the flag only after the recorder has finalized the file, so a lock flipped during Stop reaches the job. The lock on a pill works until `.summarizing`.
- **Recovery fails closed.** A recording with no pending row, and the legacy imports (sidecars, the single-slot `UserDefaults` pointer), recover as private. `PendingTranscriptQueries.saveTranscript` writes the job's flag on insert and on conflict, so a recording whose first write never landed does not turn public.
- **Detail view.** All AI actions are off, and so is the action item → Target button, because targets feed the briefing, the day plan and chat prompts. On the calendar event page `EventRecapGate` turns off the AI actions of a recap a private recording owns.
- **Turning it on.** The row on screen flips first, then `MeetingChatSurface.recordingTurnedPrivate` drops the chat engine; the other order would rebuild an engine from the stale row. A failed `on` reads the row back and, when it is private, runs the same path. A save whose generators met a row that turned private shows the private notice, not "recap needs retry".
- **Export.** The CLI renders to stdout and the **app** writes the file the save panel chose. A file written by the CLI child into a folder macOS guards would be checked without the panel's grant. `RecordingActionsCenter.writeOwnerOnly` writes a temp file beside the target (`O_EXCL`, mode 0600) and renames it, so the file is never readable with a wider mode.
- `RecordingActionsCenter` lives on `AppState` and keeps busy flags, failures and the success line per recording, so they survive navigation.
