# Calendar becomes Meetings, with a search in recordings — design

**Issue:** #274. **Mockup:** [docs/design/mockups/meetings-tab/index.html](../../design/mockups/meetings-tab/index.html), described in its [README](../../design/mockups/meetings-tab/README.md) (approved in conversation).

## Problem

Recordings live only inside the Calendar tab. Two things follow:

- With no calendar connected the tab is hidden, so a user who records without a calendar cannot open their own recordings.
- The list loads the newest 200 recordings and has no search. An older recording cannot be reached at all, and a recent one is found only by scrolling through days.

## Goals

- The tab is always reachable, and is named for what it holds.
- A recording is found by a word, a person or a day in a few seconds, on the Mac, without AI.
- The search takes no room until it is asked for.

**Not goals:** filters by language or length; an AI search inside the tab (the chat already does that); any change to the recording screen, to recording itself, or to the phone app.

## Decisions

- D1. The tab is always available and is renamed to Meetings; with no calendar it offers to connect one and lists the recordings. — ask #3063
- D2. No new sidebar item, and recordings must not take much space: the search hides behind a small button. — conversation
- D3. The search finds by a word, a person or a day. — ask #3067
- D4. It has filters: one **Filter** button. — conversation
- D5. The mockup is approved as drawn, seven screens. — conversation

### Author's choices (the owner confirms in this review)

- A1. A second search index over transcripts is added by a migration. The existing one stores word stems, so a half-typed English word finds nothing (see Approaches). It runs once for every user on update: about 2 s and 3 MB per 1,000 recordings, measured on synthetic data.
- A2. "ё" and "е" are the same letter for this search. "й" and "и" are not, nor are "ї" and "і". Latin letters match with or without their marks: "cafe" finds "café".
- A3. Several words must all be found in the recording, but each may be in a different place: "acme launch" finds a recording whose guest is Acme and whose transcript says "launch".
- A4. A person is found by the name the calendar gives, or by the email if there is no name. A speaker still called "Speaker 2" is found only under that label.
- A5. **Ask AI** puts one line in the composer: `Find in my meeting recordings: launch. Person: Anna Smith. When: 30 days.` The filters go in under the names they have in the Filter window, so none is lost silently. With neither text nor filters it only opens the chat. With the **Private** filter on there is no Ask AI, because the chat cannot see those recordings. The Person label may be a name known only from a private recording. The app does not warn about it: you picked the name and you send the message.
- A6. The recording open on the right stays open when typing or a filter removes its row from the list. It closes by its own close button, by picking another row, or by closing the search.
- A7. Closing the search clears the text and the filters, as does restarting the app. Going to another tab and back keeps the search as it was.
- A8. The schedule keeps its 200-recording limit. Only the search and the no-calendar list are unlimited.
- A9. In the no-calendar state a broken Google account shows today's "Google Calendar can't sync" banner with **Reconnect** in place of the Connect line.
- A10. **7 days** means today and the six days before it, in the Mac's time zone; **30 days** likewise.

## Approaches

The hard part is matching a word that is still being typed. The existing `transcripts_fts` uses the `porter` tokenizer. Checked on a scratch database: `"meetin"*`, `"launchi"*` and `"pricin"*` find nothing in a text with "meeting", "launching" and "pricing", because the index holds `meet`, `launch`, `price`. Results would vanish and come back as the user types.

1. **A second, unstemmed index (chosen).** Exact by construction, and the query stays one line of SQL. Cost, measured on 1,000 synthetic transcripts of 7,000 words (88 MB of text): 3.2 MB of index, about 2 s to build once, under 5 ms per query.
2. **Read every transcript and match in Swift.** No migration, but each refresh reads all transcript text into memory, and it grows with the archive.
3. **Query the existing index with a shortened prefix, then check the text.** No migration, but stems do not always share a prefix with the word ("pricing" → `price`), so it still misses, and needs the check of approach 2.

Changing the tokenizer of `transcripts_fts` itself is ruled out: Go's `SearchTranscripts`, which feeds the chat, relies on stems.

## What changes

### 1. The prefix index

Next free migration number (00255 today), plain SQL, one transaction:

```sql
CREATE VIRTUAL TABLE transcripts_prefix_fts USING fts5(
    text, content='', contentless_delete=1, detail=none,
    tokenize="unicode61 remove_diacritics 2 categories 'L* N* Co M*'"
);
```

- `M*` keeps combining marks inside a word: without it a Hindi or pointed Hebrew word splits into a phrase, and `detail=none` answers a phrase query with an error.
- `rowid` = `meeting_transcripts.id`. The text is stored nowhere twice: the table is contentless.
- Triggers `meeting_transcripts_prefix_ai/ad/au` mirror the existing three, keyed by rowid. The indexed text is `replace(replace(transcript_text, 'ё', 'е'), 'Ё', 'Е')`. An empty transcript has no row. The update trigger fires only when `transcript_text` changes.
- The migration fills the index from the existing rows. Down drops the triggers and the table.
- The bundled SQLite is 3.53.4; `contentless_delete` needs 3.43.
- Speaker names need no column of their own: the transcript is rendered as `[Speaker] text` lines, by Go `RenderTranscriptSegments` and Swift `TranscriptSegments.render`.

### 2. Reading and matching (Desktop)

- `MeetingTranscriptQueries.fetchRecordingList(limit:)` accepts `nil` for "all". Its rule that heavy columns are never selected stays.
- New `RecordingSearchQueries`, all reads:
  - `fetchFields`: per recording the notes, and the names of the linked event's attendees (rooms left out, a missing organizer included);
  - `transcriptMatches(word)`: the ids from `transcripts_prefix_fts` for one word;
  - `fetchPeople`: per recording, the distinct speakers of `segments_json` (deleted lines excluded) and the attendee names (rooms left out, a missing organizer included). Read when the Filter popover opens, never on a plain 15-second refresh, because it parses every transcript's segments.
- New pure `RecordingSearch` in `WatchtowerCore`:
  - `words(text)`: split on everything that is not a letter or a digit, except that marks stay with their word, drop empties, fold;
  - `fold`: NFC, lower case, "ё" as "е", marks removed from Latin letters, common standalone accents dropped after any letter ("за́мок" is "замок"), final "ς" as "σ". It is the index's own rule: `unicode61 remove_diacritics 2` strips these marks but keeps "й" and "ї" (checked: `"дизай"*` finds "дизайн", `"дизаи"*` does not). Foundation's `diacriticInsensitive` is not used, because it turns "й" into "и". One table of cases (й, ё, ї, é, upper case) runs through the real index and through `fold`, and both must agree;
  - a recording matches when every word begins some word of its title, event title, notes, attendee names or transcript;
  - `place(in:words:)`: about 80 characters around the first match, with the matched range. As on screen 3 of the mockup, a match in the title is highlighted there, and the row also gets one extra line from the first other field that matched: event title, people, notes, transcript. An event title equal to the recording's title is skipped, because the row shows that text already. No other field matched, or no place found: the row has no extra line.
- Known limits: a transcript stored decomposed (NFD "й") is not found by "й"; a transcript word glued to the end of an emoji that carries U+FE0F (such as "❤️") is not found; text written without spaces counts as one long word, found only from its beginning; capital letters newer than SQLite's Unicode tables (Georgian Mtavruli) may match in titles but not in transcripts.
- FTS input is only the output of `words`, each quoted, so quotes, `*`, `AND` or `NEAR` typed by the user cannot change or break the query. Text with no letter or digit counts as nothing typed.

### 3. The search

`RecordingSearchModel` (`@MainActor @Observable`) is owned by `AppState`, so it outlives a tab switch. It holds the text, the filters, the rows, the open recording and the state: `loading`, `rows`, `nothingFound`, `failed`. `RecordingSearchView` draws it. Both are new files; `CalendarEventsView` only gains the button and the switch.

- Every read runs off the main thread. Each change of text or filter starts a new numbered request and cancels the last; a result with an old number is dropped, so the newest typed text always wins.
- The place of a transcript match is read per row when the row appears on screen, not for the whole list.
- It refreshes when the tab comes back on screen, when the recorder saves (`savedTick`), after a delete or an edit in the recording screen, and every 15 seconds while the search is on screen, for writes by the daemon or the CLI. A refresh keeps the text, the filters, the scroll and the open recording.
- An open recording that was deleted elsewhere closes on the next refresh.
- The magnifier or Esc closes the search. Esc first closes an open popover. A link to an event (`pendingCalendarEventID`, or **Open event** in a recording) also closes it, then lands on the event in the schedule as today.
- **Filter**: When, Person, Only, as in the mockup. "With notes" and "With recap" use the same rule as the row badges. "No meeting" is `event_id IS NULL`. Several "Only" boxes must all hold.
- **Loading and errors** have no screen of their own in the mockup. They use the place and the block of screen 5 (icon, one line, one button), which is the style guide's shared empty state: a spinner with "Loading recordings…" only when there are no rows yet, or the error line with **Try again**. Both are in the design shots.
- **Ask AI** calls `AppState.openHelpChat(prefill:)` with the line of A5. It keeps an existing draft and adds the text on a new line. It sends nothing.

### 4. The sidebar

- `SidebarDestination.calendar` has the title "Meetings" and no source gate. Its raw value stays `calendar`: saved selections, Learn and tour links use it.
- The orange mark and the "Google is not connected" hints go, in the wide sidebar and in the rail.
- `homeFeedSourcesAllowed` used the tab's visibility to decide whether Home shows calendar rows. It now asks for a connected calendar directly, so Home shows the same rows.
- Home's **Calendar ›** button leads to this tab and becomes **Meetings ›**. In the welcome tour the "Calendar" card stays "Calendar": it is the callout of the calendar source, beside a separate "Meetings" node. The Meetings line "A connected calendar for the tab" becomes "A connected calendar for the schedule", and "Calendar puts meetings and recordings on one timeline" becomes "Meetings puts your calendar and your recordings on one timeline". The phone's Calendar card stays: the phone app is not renamed.
- The welcome tour stops listing the calendar module as hidden, and its **Open** works without a calendar.

### 5. Without a calendar

The tab has three states, not two: `checking`, `connected`, `none`. Today "not read yet" and "read failed" both look like "not connected".

- `checking` lasts until both the Google status and the CalDAV/ICS accounts have been read once, unless one is already known to be connected. The tab shows the loading block, never the connect screen. An event link waits.
- A failed read keeps the last known state, or `checking` if there is none, and the 15-second loop reads again. Until the first success the tab shows "Couldn't check your calendars" with **Try again**. Today a failed read makes a connected calendar look disconnected.
- A Google sign-in never hides the schedule of a calendar that is already connected, whether it was started here, from the Inbox banner or in Settings. (Today any run of the shared `GoogleConnectFlow` hides it.) Only the step from `none` to `connected` waits for the running sign-in to end, so the Connect line keeps its progress and **Cancel** until then. An event link waits for that too. An open search and an open recording stay through all of it.

`none` looks like this:

| | Recordings | None |
|---|---|---|
| Header | title, search, Record | title, Record |
| Body | Connect line, then all recordings, newest first | today's connect screen |

- **Connect ▾** has Google Calendar and iCloud / CalDAV / ICS, wired to the same actions as today's two buttons. While a Google sign-in runs, the line shows its progress and **Cancel**.
- The recordings are read before the state is chosen. If that read fails, the tab shows "Couldn't load recordings" and **Try again**, never "no recordings".
- The event name in a recording is plain text here: there is no schedule to open.
- An event link is dropped only in `none`, with no sign-in running, so it does not jump the tab later when a calendar is connected.

## Privacy

This search shows private recordings: its reader is the owner, on this Mac. Nothing reaches a model by itself. **Ask AI** puts only the typed text and the chosen filter labels in the composer, never a title, a row or a match. A chosen person's name may be known only from a private recording; the owner picked it, sees it in the composer and decides whether to send it. MEETPRIV-01 and MEETPRIV-02 hold unchanged. `docs/inventory/meetings.md` gains a line under MEETPRIV-02 naming `transcripts_prefix_fts` as owner-only: no Go reader may use it. A guard test pins both halves. This adds a guard and weakens none.

## Who writes the data, and who wins

| Data | Writers | On a race |
|---|---|---|
| `transcripts_prefix_fts` | Only the three triggers, inside the transaction of whoever writes `meeting_transcripts` (CLI save, Desktop utterance edits, speaker renames, delete) | SQLite's write lock orders the writers; the index commits or rolls back with its row |
| `meeting_transcripts`, `calendar_events` | Unchanged. This feature only reads them | A read sees one committed state; the next refresh catches up |
| Search text and filters | Only the owner, in this view | The newest request number wins |
| Chat composer | The owner; Ask AI appends | The existing merge keeps the owner's draft |

## Failure modes and tests

| What goes wrong | What happens | Test |
|---|---|---|
| The app or Mac stops during the migration | The transaction rolls back; the next open runs it again | T1: a failing migration leaves neither the table nor a trigger, and a second run succeeds |
| The search read fails (database busy or closed) | "Couldn't search recordings" with **Try again**; text and filters stay. Never "nothing found" | T3: model with a failing reader, then a working one |
| Reading people for the filter fails | The Person part says so with **Try again**; the other filters work | T3 |
| An older read finishes last | Its result is dropped | T3: two held readers released in reverse order |
| An event link arrives before the calendar status is read, or during a sign-in | It waits, then opens the event | T6: link first, status second; and a link during a first sign-in |
| A sign-in starts elsewhere while a calendar is connected | The schedule, the search and the open recording stay | T6: connected, then a sign-in runs |
| The daemon saves a recording while another tab is shown | The search reads again as soon as the tab is back | T4 |
| The calendar status read fails | The last known state stays; the next tick reads again | T6: connected, then a failing read, then a good one |
| A recording is deleted while it is open or listed | The row goes on refresh, the pane closes | T3 |
| The app quits with the search open | It opens on the schedule | T4: a new model starts closed, and one kept over a tab switch keeps its text |
| A bad `attendees` or `segments_json` value | That recording has no people; the others are not affected | T2 |
| A place cannot be read | The row shows without it | T2 |

## Guard tests touched

| Test | Verdict |
|---|---|
| `SidebarSectionTests.testInboxHasNoGateAndCalendarNeedsItsSource` | Fails: asserts the tab is hidden with no source. Renamed and turned round (D1) |
| `SidebarSectionTests.testSourceMatrix` | Fails on its row "calendar without a calendar source is hidden". The row becomes visible (D1) |
| `SidebarSectionTests.testFallbackIsHomeEvenWhenInboxShows` | Fails: uses the calendar tab as its hidden example. Uses `.statistics` with Jira only |
| `SidebarSectionTests.testRailDotForCalendarConnection` | Fails to compile: the parameter goes. Replaced by "Meetings never has a dot" |
| `SidebarSectionTests` root items, line 34 | Stays: same items, same order |
| `HomeCenterTests.testFeedSourcesFollowTheCalendar` | Stays green unedited: it proves §4's Home rule |
| `HomeViewTests+Day` lines 228-229 | Fail: they look for the button "Calendar ›". The name changes to "Meetings ›" |
| `WelcomeTourDataTests`, `WelcomeTourPageTests`, `WelcomeTourRoutesTests` | Stay: ids and routes do not change, only two texts. T5 runs them |
| `EmptyStateTabWiringTests.testCalendarEmptyOffersConnect` | Stays: the connect screen keeps its text and actions |
| `MeetingsScreenTests`, `CalendarEventsViewTests`, `HomeLinkTests`, `GoogleSignInWaitViewTests` | Stay: the schedule and its statics are not changed |
| `MeetingTranscriptQueriesTests` list tests | Stay: the default limit is still 200 |
| `fts_rowid_test.go`, `search_indexes_contract_test.go` (SEARCHIDX-01) | Stay: the old index and its triggers are not touched; the new one follows the same rule and joins SEARCHIDX-01's text |
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | Fail until the table is added and the snapshots regenerated |
| `internal/aoh/journal/tables_test.go` | Fails until the table has a class: `Never`, as `transcripts_fts` |

None of the failing sidebar tests is in `docs/inventory/`.

## Tasks

| Promise | Task | Test |
|---|---|---|
| Half-typed words, "ё", "й", index follows insert, edit, clear and delete; migration refills and is safe to stop; private guard | T1 index and migration (Go) | `internal/db` trigger, migration and guard tests |
| Words, folding, a Russian word with "й" typed and found in a transcript end to end, matching across fields, place, odd input, unlimited list, people | T2 queries and `RecordingSearch` (Core and Desktop) | table tests; queries on a test database |
| Newest wins, filters combine, refresh, failure states, Ask AI text | T3 `RecordingSearchModel` | model tests with fake readers |
| Button, Esc, chips, popover, open recording stays, links close the search | T4 search view in the tab | view tests; design shots light and dark, screens 1–5, loading and error |
| Title, always visible, no mark, Home's rows and button, tour | T5 sidebar | the sidebar, Home and tour tests above |
| `checking` and `none`, failed reads, waiting and dropped links, a sign-in with the search open | T6 no-calendar states | view tests; design shots light and dark: screens 6–7, checking, "Couldn't check your calendars", "Couldn't load recordings", a running sign-in |
| Words in the app and the guide | T7 docs | `go test ./docs/guide` |

T1 and T5 depend on nothing. T2 needs T1, T3 needs T2, T4 needs T3, T6 needs T4 and T5, T7 comes last.

**Docs in T7:** guide pages `README`, `features/calendar-and-meeting-prep`, `features/meeting-recording*`, `start/first-week`, `troubleshooting/{README,calendar-events-missing,account-needs-attention,recording-or-transcript-problems}`; `docs/features/meeting-transcriber.md` (its "Events | Recordings" paragraph is already out of date) and its summary in `docs/features/README.md`; the sidebar line of `docs/features/first-run.md`. "Calendar" stays wherever it means the source.
