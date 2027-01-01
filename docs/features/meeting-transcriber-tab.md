# Meeting Transcriber: the Meetings tab

The Desktop screen with events and recordings, its search, and what the Recap tab says while a recap is missing. Overview: [meeting-transcriber.md](meeting-transcriber.md). Spec: [Meetings tab](../superpowers/specs/2026-12-25-meetings-tab-design.md).

## The list and the recording

- The tab (`SidebarDestination.calendar`, titled Meetings) is always in the menu.
- `MeetingListBuilder` makes one chronology: a recording folds into the row of its event, or stands alone when it has none or the event left the window.
- The list reads `RecordingListItem` (`fetchRecordingList`), the 200 newest recordings. **Keep it light:** it never selects `transcript_text`, `summary_json` or `segments_json`, only a 200-character snippet and flags.
- `RecordingDetailView` reads the full row when a recording is selected. It has four tabs: Recap, Notes, Transcript, Chat. The chat is made on first use.
- The recap of the event (`meeting_recaps`) wins over the transcript's `summary_json`. It is decoded once in `load()`, never while rows are built.
- `RecordingTranscriptTab` shows utterances with the speaker and the time when there are segments, else the flat text.

## Without a calendar

- `CalendarPresence` (`checking`, `checkFailed`, `none`, `connected`) comes from the Google status and the CalDAV and ICS accounts, and is kept on `AppState`.
- `none` with recordings shows them all under a Connect line, or under the sync banner when a Google account is broken. `none` without recordings shows the connect screen.
- A link to an event waits while the presence is `checking` or `checkFailed`, and while it is `none` with a Google sign-in running (`linkAction`).

## Search

- The magnifier opens `RecordingSearchView` over `RecordingSearchModel`, which `AppState` owns: the text, the filters and the open recording survive a tab switch; `close()` clears them.
- It reads every recording, reads again every 15 s while on screen and after a change, and drops the result of an older read.
- Every word must start a word of the title, event title, notes, attendee names or transcript. `RecordingSearch` folds case, "ё" to "е" and Latin marks, but keeps "й" and "и" apart.
- Filters (`RecordingSearchFilters`): When, Person, and Only (notes, recap, no meeting, private).
- Ask AI adds the search to the chat composer and sends nothing. It is hidden while Private is on.

### The index

- `transcripts_prefix_fts` is a contentless FTS5 table of the transcript words as written, kept by triggers on `meeting_transcripts`. `transcripts_fts` keeps word stems, so a half-typed word finds nothing there.
- **It is for the owner only.** It has private recordings, and no Go reader uses it (MEETPRIV-02, [private-meetings.md](private-meetings.md)). The Swift reads are in `RecordingSearchQueries`; nothing they return may reach a model.

### Limits

- A recording whose text has "й" as two code points is not found.
- A word joined to an emoji with a variation selector is not found in a transcript.
- If the read of the connected sources fails just as a Google sign-in ends, Home shows the calendar only after the next account reload.

## Why a recap is missing

For meetings kept on this Mac ([local-only-raw-data.md](local-only-raw-data.md)).

- The Recap tab and the recording's row give the reason from the `meeting.recap` and `meeting.chapters` rows of `ai_local_state` (`RecordingLocalStateQueries`, read-only; text in `RecordingLocalState`, view `LocalWaitCard`). One line serves both when the reason is the same.
- A `waiting` row shows until it is gone. A `skipped` row outlives a later success, so it shows only while the recap (or the chapters) is missing. A private recording shows no line.
- While something on screen waits, the rows are read every 15 s, because the daemon makes the result in another process.
- Retry runs in `TranscriptRecapCenter`. `transcript recap <id>` also exits 0 when no recap was made, so the reason comes from `recap_error`. The end of a run reloads every screen that shows the recording; `TranscriptChaptersCenter` does the same for chapters.
- A reason (`GenerationErrors`) goes when the recording has its own recap, when the wait it was about ends, or when the recording becomes private. Another source's recap for the event does not clear it. A reason that the save gave beside the wait is lost with a restart.
- The notification after a recording says that the recap or chapters wait (`recap_waiting`, `chapters_waiting` from `transcript save`), or that the meeting is too long for the local model, and does not ask for a retry.
- The Go texts that the app shows or looks for are pinned on both sides by `internal/localonly/testdata/item_texts.json`.

## Code and tests

- `WatchtowerDesktop/Sources/Views/Calendar/`, `WatchtowerDesktop/Sources/Models/MeetingList.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/RecordingSearch.swift`.
- Tests: `MeetingListBuilderTests`, `RecordingSearchTests`, `RecordingSearchQueriesTests`, `RecordingSearchFiltersTests`, `RecordingSearchModelTests`, `RecordingSearchViewTests`, `MeetingTranscriptQueriesTests`.
