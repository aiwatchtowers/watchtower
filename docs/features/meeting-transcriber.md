# Meeting Transcriber

Records a meeting on the Mac (microphone and system audio), transcribes it on the device, names the speakers, and stores the transcript with a recap, chapters, notes and a chat. Swift captures and transcribes; Go owns most of the persistence and every AI call.

The parts:

- [meeting-transcriber-recording.md](meeting-transcriber-recording.md): capture, mic gain and mute, device changes, the audio file, the job queue, crash recovery, phone recordings, the recording indicator, playback.
- [meeting-transcriber-engines.md](meeting-transcriber-engines.md): providers, windows, live and batch decoding, the silence defence, the warm engine, model downloads.
- [meeting-transcriber-speakers.md](meeting-transcriber-speakers.md): speaker roles and the voice registry.
- [meeting-transcriber-tab.md](meeting-transcriber-tab.md): the Meetings tab, recordings without a calendar, search, the Recap tab's states.
- [private-meetings.md](private-meetings.md): recordings that never reach an AI provider, and export.
- [local-only-raw-data.md](local-only-raw-data.md): meetings kept on this Mac.

Specs: [base design](../superpowers/specs/2026-07-13-meeting-transcriber-design.md), [live transcription](../superpowers/specs/2026-07-14-live-transcription-design.md), [segments and roles](../superpowers/specs/2026-07-31-transcript-stack-design.md).

## Data and writers

- `meeting_transcripts` is the row of a recording. `event_id` is `ON DELETE SET NULL`: a transcript outlives its event.
- The calendar cleanups (`DeleteStaleCalendarEvents`, `ClearGoogleAccountCalendarData`) keep an event that a transcript or a recap still names, so a recorded meeting that was cancelled later stays. They use `NOT EXISTS` on purpose: with `NOT IN` one NULL `event_id` would match nothing.
- `watchtower meeting-prep transcript save|recap|list|show|notes` is the Go side. The transcript travels in `--transcript-file`, never on argv.
- The Desktop writes directly: the notes (`MeetingTranscriptQueries.saveNotes`), the soft delete of an utterance (`setUtteranceDeleted`) and the link to an event (`linkToEvent`).
- `pending_transcripts` holds recordings not yet saved. The Desktop is its only writer and Go never reads it.
- Audio is the source of truth until the transcript is saved: the file survives every failure.
- MCP tools `list_transcripts` and `get_transcript` give transcripts to the assistant chats.

## Save

- `transcript save` exits 0 when the transcript was stored, even if the recap failed. The envelope says so in `recap_ok` and `recap_error`; `transcript recap <id>` retries.
- `save --event-id <id>` for an event that no longer exists (calendar sync can delete it while the job waits) prints one stderr warning, `calendar event <id> no longer exists`, and saves an unlinked recording.
- An event deleted between the lookup and the insert is caught by the foreign-key error (`db.IsForeignKeyViolation`), and the insert is tried once more, unlinked.
- A real lookup error (`looking up calendar event <id>`) fails the save with nothing stored.

## Segments: two renderers

- `meeting_transcripts.segments_json` is a JSON array of utterances (idx, start_sec, end_sec, speaker, text, deleted). It is NULL for a row without segments.
- **Invariant:** when it is not NULL, `transcript_text` equals the render of the segments that are not deleted.
- There is one renderer on each side, a deliberate dual path: Go `meeting.RenderTranscriptSegments` and Swift `TranscriptSegments.render`. Matching fixtures pin them: `internal/meeting/segments_test.go` and `TranscriptUtteranceTests`.
- `transcript save` checks the invariant, and that `idx` equals the array position. A missing, malformed or mismatched `--segments-file` sets the column to NULL and still exits 0, with `segments_ok` and `segments_error` in the envelope.
- `setUtteranceDeleted` rewrites `segments_json` and `transcript_text` in one transaction (soft delete with an undo toast). There is no hard delete of an utterance.
- Every Swift save path (live, batch, retry) writes the segments file beside the transcript file.

## Recap

- `Pipeline.GenerateTranscriptRecap` uses the `meeting.recap` prompt. For a recording linked to an event the recap goes to `meeting_recaps`, **unless the event already has one**: then it goes to the transcript's `summary_json`. An existing row of another source is never overwritten; Swift `linkToEvent` follows the same rule.
- The recording's own row (`meeting_recaps.transcript_id` = its id) is the exception: `transcript recap <id>` refreshes it in place, together with the `summary_json` copy when there is one, so Regenerate replaces what the Recap tab shows.
- Without an event the recap is in `summary_json`.
- Dual path: `storeRecap` in `internal/meeting/save_generations.go` and `MeetingRecapQueries.fetchForRecording` must agree on which copy belongs to a recording.

## Meetings kept on this Mac

- While On This Mac Only has Meetings ticked, the recap, chapters, notes and follow-up run on the local model.
- A recap or chapters that the app started and that cannot run now wait in `ai_local_state`; `Daemon.phaseWaitingRecaps` makes them later. `transcript recap <id>` then exits 0 with `recap_ok: false`. A recap asked for by hand is not queued.

## Notes

- `meeting_transcripts.notes_md` is publishable markdown, made by `watchtower meeting-prep transcript notes <id>` (`meeting.notes` prompt, strong tier). It exits 1 on a failure and stores nothing, unlike `save`.
- Two writers: the CLI run and the Notes tab's debounced `saveNotes`. The text is read-only from Generate until the new notes are on screen, so a run that ends never overwrites edits made meanwhile.
- `TranscriptNotesCenter` on `AppState` holds the lock, the ordered saves and any text not stored yet. They survive navigation, not a quit.

## Chat

- Each recording has a chat: `chat_conversations.context_type = 'meeting'`, `context_id` = the transcript id. `MeetingChatSurface` runs on the shared embedded engine ([embedded-chat.md](embedded-chat.md)), so a reply survives switching recordings.
- The system prompt carries at most 12,000 characters of the transcript (`MeetingChatSurface.transcriptExcerptLimit`) and points the model at `get_transcript` for the rest.

## Delete and retention

- The tower command `meetings.delete` (`internal/chatstore/commands.go`) is the only delete. It removes the transcript row, its chat and the messages in one write, then removes the audio file, best effort; a missing file is a success.
- The event's `meeting_recaps` row stays, except for a private recording: a trigger deletes the recaps it owns (MEETPRIV-02 in [private-meetings.md](private-meetings.md)).
- `phaseTranscriptAudioCleanup` in the daemon deletes audio older than `transcripts.audio_retention_days` (30 by default) and sets `audio_path` to NULL. The transcript text is permanent.
- The same phase sweeps `transcripts.recordings_dir` (by default `recordings` in the app's Application Support folder) for `rec_*` files older than the window that no `audio_path` names.

## Model input

Every user message to `claude` and `codex` goes through stdin, and the system prompt through a file with mode 0600. Nothing is on argv, where `ps` shows it and `ARG_MAX` limits it.
