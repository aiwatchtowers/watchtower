# Meetings Tab and Recording Search Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Calendar tab becomes Meetings, is always reachable, and finds a recording by a word, a person or a day.

**Architecture:** A migration adds a second, unstemmed, contentless FTS index over transcripts, kept by triggers. Pure matching rules live in `WatchtowerCore`; a model owned by `AppState` reads through injected readers and numbers its requests; one new view draws it inside the existing tab. The tab's calendar state becomes a pure function with four values.

**Tech Stack:** Go 1.26, goose SQL migration, FTS5 in the in-repo SQLCipher build; Swift 5.10 / SwiftUI / GRDB, macOS 14+.

**Spec:** [docs/superpowers/specs/2026-12-25-meetings-tab-design.md](../specs/2026-12-25-meetings-tab-design.md) (approved, ask #3073). Mockup: [docs/design/mockups/meetings-tab/](../../design/mockups/meetings-tab/README.md).

## Global Constraints

- Copy is verbatim from the spec and the mockup. "Calendar" stays wherever it means the source.
- `transcripts_fts`, its triggers and Go's `SearchTranscripts` are not touched. No Go reader uses `transcripts_prefix_fts`.
- `fetchRecordingList` keeps its default limit of 200 and never selects heavy columns.
- `SidebarDestination.calendar` keeps the raw value `calendar`.
- The search only reads the database. Every read runs off the main thread. Nothing is sent to a model.
- Guard tests change only as the spec's "Guard tests touched" table says. Any other guard that would need weakening: stop and ask the owner.
- Tests never wait on real time: injected clock, held readers, no sleeps.
- New UI uses `Sources/DesignKit/` and passes `make lint-swift`; read `docs/design/desktop-style-guide.md` first. Go passes `make lint-diff`.
- Public repo: neutral samples only (`Acme`, `Anna Smith`, `example.com`).

## Decisions this plan adds to the spec

1. **Labels in the Ask AI line** are those of the popover, not of the chip: the spec's own line says `When: 30 days.` while the chip on screen 4 reads "Last 30 days". The order is text, Person, When, Only. A picked day reads `When: 14 May 2026.`; several Only boxes read `Only: with notes, no meeting.` With no text the line starts `Find in my meeting recordings.`
2. **The no-calendar list is the search's own list** with nothing typed and the field hidden, so there is one list, one refresh and one open recording.
3. **"Couldn't check your calendars"** is a fourth value, `checkFailed`, beside the spec's three. It is `checking` after a failed first read.
4. **A recording whose date cannot be parsed** stays in the list under the oldest day, as in the schedule, and matches no When filter: the app cannot say it is from the last 7 days. The app writes this date itself, so only a damaged row is affected.
5. **An open recording when the first calendar connects.** The tab goes from the no-calendar layout to the open search with that recording, not to the schedule, so nothing closes while you read. Closing the search shows the schedule. A waiting event link wins over this: it closes the search as always.

## Review Focus

- "й" pasted in its two-character form (NFD) must find the same recordings as the typed one (T2 `testDecomposedQueryFindsTheSameWord`).
- A query with punctuation, such as `follow-up` or `anna@example.com`, must search its parts, not fail or find nothing (T2 `testPunctuationSplitsTheQuery`).
- With a thousand recordings each key press must not read notes and attendees again (T3 `testTypingDoesNotReadTheFieldsAgain`).
- Midnight passes with **7 days** on: the next refresh uses the new day (T3 `testSevenDaysMovesWithTheClock`).
- The chosen person disappears (renamed speaker, deleted recording): the chip stays and can be removed; the list says nothing found (T3 `testAPersonThatDisappearedKeepsItsChip`).

## Lanes and gates

| Phase | Tasks | Lanes |
|---|---|---|
| A | T1, T5 | in parallel |
| B | T2, T3, T4 | one lane, in order |
| C | T6, then T7 | one lane |

- Umbrella branch: `wt/session-6-2`. Each task has its own worktree and branch from it, reviewed by a Claude reviewer beside `codex-review` on the same range, then merged locally. No GitHub PR per task.
- A task runs only the checks it names. Before the single PR into `main`, every job of `.github/workflows/ci.yml` and `linux-build.yml` runs once by its own command. A job that cannot run locally is named in the report.

## File map

| File | Role |
|---|---|
| `internal/db/migrations/00255_transcripts_prefix_fts.sql` | table, triggers, backfill |
| `WatchtowerDesktop/Sources/WatchtowerCore/Services/RecordingSearch.swift` | words, fold, match, place (pure) |
| `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/RecordingSearchQueries.swift` | fields, transcript ids, people, one transcript |
| `WatchtowerDesktop/Sources/ViewModels/RecordingSearchFilters.swift` | filters, their labels, the Ask AI line |
| `WatchtowerDesktop/Sources/ViewModels/RecordingSearchModel.swift` | state, requests, refresh |
| `WatchtowerDesktop/Sources/Views/Calendar/RecordingSearchView.swift`, `RecordingFilterPopover.swift` | the search |
| `WatchtowerDesktop/Sources/Models/CalendarPresence.swift` | the tab's calendar state (pure) |
| `WatchtowerDesktop/Sources/Views/Calendar/MeetingsNoCalendarView.swift` | the Connect line and the no-calendar layout |

---

### Task 1: The prefix index

**Depends on:** none. **Weight:** hard. **Promise:** half-typed words; the index follows its row; safe to stop; no Go reader.

**Files:**
- Create: `internal/db/migrations/00255_transcripts_prefix_fts.sql` (take the next free number at start; rename everywhere if it moved)
- Modify: `internal/db/schema.sql` (after the `transcripts_fts` triggers), `internal/db/db_test.go` (`TestAllTablesExist`), `internal/aoh/journal/tables.go:1206`, `internal/aoh/journal/tables_test.go:397`, `docs/inventory/meetings.md` (MEETPRIV-02 and changelog), `docs/inventory/search-indexes.md` (SEARCHIDX-01 text and changelog)
- Regenerate: the schema snapshot and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`
- Test: create `internal/db/transcripts_prefix_fts_test.go`; add to `internal/db/meeting_private_test.go` and `internal/dbencrypt/encrypt_test.go`

**Interfaces:**
- Produces: table `transcripts_prefix_fts(text)`, `rowid = meeting_transcripts.id`; triggers `meeting_transcripts_prefix_ai`, `_ad`, `_au`. Query form: `SELECT rowid FROM transcripts_prefix_fts WHERE transcripts_prefix_fts MATCH '"meetin"*'`.

Follow the `add-migration` skill. The DDL is in the spec §1; ordinary goose transaction, no `NO TRANSACTION`.

- [ ] **Step 1: Write the failing tests** (`rawFileDBAt(t, 254)` seeds before the migration)
  - `TestTranscriptsPrefixFTS_FindsHalfTypedWords`: a text with "meeting launching pricing дизайн ёлка café" is found by `"meetin"*`, `"launchi"*`, `"pricin"*`, `"дизай"*`, `"елк"*`, `"cafe"*`; not by `"дизаи"*`.
  - `TestTranscriptsPrefixFTS_TriggersFollowTheRow`: insert, edit of the text (old word gone, new word found), set to `''` (no row), set back, delete; a change of `title` alone keeps the row. The row count of the index is checked after each step.
  - `TestTranscriptsPrefixFTS_RolledBackWriteLeavesNoRow`.
  - `TestMigrationTranscriptsPrefix_Backfills`: rows from version 254, one of them empty; after `migrate()` the index has the non-empty ones.
  - `TestMigrationTranscriptsPrefix_FailureLeavesNothing`: a trigger named `meeting_transcripts_prefix_au` made before the migration makes it fail; then neither the table nor `_ai`/`_ad` exists; drop the blocker, `migrate()` succeeds and the words are found.
  - `TestTranscriptsPrefixFTS_SurvivesCompact`: `Compact` with `Force: true`; search, then an edit and a delete, still right.
  - In `internal/dbencrypt/encrypt_test.go`, `TestEncrypt_KeepsTranscriptsPrefixIndex`: the same three checks after the encryption run (`sqlcipher_export`).
  - `TestMeetPriv02_NoGoReaderOfThePrefixIndex`: scans non-test `.go` files under `internal/` and `cmd/` for `transcripts_prefix_fts`; the only allowed file is `internal/aoh/journal/tables.go`. It fails when fewer than `searchIdxScanMinFiles` files were read.
- [ ] **Step 2: Run them, see them fail.** `go test ./internal/db -run 'TranscriptsPrefix|MeetPriv02_NoGoReader'` → "no such table" (the scan passes already).
- [ ] **Step 3: Write the migration, mirror it in `schema.sql`** with the comment "owner-only: includes private recordings; no Go reader (MEETPRIV-02)"; journal class `Never`; add the table to `TestAllTablesExist` and to the journal's named list. Down drops the triggers, then the table.
- [ ] **Step 4: Regenerate.** `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`
- [ ] **Step 5: Write the inventory lines** (additions only).
- [ ] **Step 6: Run.** `go test ./internal/db ./internal/aoh/journal ./internal/dbencrypt` and `make lint-diff` → pass. If compact or encrypt breaks the index, stop and report: the table's shape is a spec decision.
- [ ] **Step 7: Commit.** `feat(db): prefix index over meeting transcripts (#274)`

### Task 2: Matching rules and reads

**Depends on:** Task 1. **Weight:** hard. **Promise:** words, folding, matching across fields, place, odd input, unlimited list, people.

**Files:**
- Create: `RecordingSearch.swift`, `RecordingSearchQueries.swift` (see the file map)
- Modify: `WatchtowerDesktop/Sources/Database/Queries/MeetingTranscriptQueries.swift:75` (`limit: Int? = 200`; `nil` = no limit)
- Test: create `WatchtowerDesktop/Tests/Core/RecordingSearchTests.swift`, `WatchtowerDesktop/Tests/Core/RecordingSearchQueriesTests.swift`; add to `WatchtowerDesktop/Tests/MeetingTranscriptQueriesTests.swift`

**Interfaces — Produces:**

```swift
package enum RecordingSearch {
    package static func fold(_ word: String) -> String
    package static func words(_ text: String) -> [String]
    /// Ranges in `text` of the tokens that begin with one of `words`.
    package static func matches(in text: String, words: [String]) -> [Range<String.Index>]
    /// About 80 characters around the first match, cut at word edges, "…" where cut.
    package static func place(in text: String, words: [String]) -> RecordingPlace.Excerpt?
    /// True when each word begins a word of a field, or its transcript set holds `id`.
    package static func isMatch(id: Int64, haystack: RecordingHaystack, words: [String],
                                transcriptIDs: [String: Set<Int64>]) -> Bool
}
package struct RecordingHaystack: Equatable, Sendable {   // folded once per refresh
    package init(title: String, eventTitle: String?, notes: String?, people: [String])
}
package struct RecordingPlace: Equatable, Sendable {
    package enum Source: Sendable { case event, people, notes, transcript }
    package struct Excerpt: Equatable, Sendable { package let text: String; package let match: Range<String.Index> }
    package let source: Source
    package let excerpt: Excerpt
}
package struct RecordingFields: Equatable, Sendable { package let id: Int64; package let notes: String?; package let attendees: [String] }
package struct RecordingPeople: Equatable, Sendable { package let id: Int64; package let names: [String] }

package enum RecordingSearchQueries {
    package static func fetchFields(_ db: Database) throws -> [RecordingFields]
    package static func transcriptMatches(_ db: Database, word: String) throws -> Set<Int64>
    package static func fetchPeople(_ db: Database) throws -> [RecordingPeople]
    package static func fetchTranscript(_ db: Database, id: Int64) throws -> String?
}
```

A token is a run of scalars of general category L*, N* or Co, with the marks that follow them. `words` applies NFC first. An attendee's name is `displayName`, or `email` when it is empty. `transcriptMatches` takes a word from `words` and binds `"<word>"*`.

- [ ] **Step 1: Write the failing tests**
  - `testFoldAgreesWithTheIndex`: one table (`дизайн/дизай` yes, `дизайн/дизаи` no, `ёлка/елка` yes, `елка/ёлка` yes, `їжак/іжак` no, `café/cafe` yes, `cafe/café` yes, `ACME/acme` yes, `МОСКВА/моск` yes). Each case is asked twice: through `RecordingSearch.isMatch` on a title, and through `transcriptMatches` on a stored transcript. Both must give the expected value.
  - `testRussianWordWithShortIEndToEnd`: transcript "обсудили новый дизайн", typed "дизай" → found.
  - `testDecomposedQueryFindsTheSameWord`, `testPunctuationSplitsTheQuery` (`words("follow-up") == ["follow", "up"]`, `words("anna@example.com") == ["anna", "example", "com"]`).
  - `testQuerySyntaxIsPlainText`: `"`, `*`, `a AND b`, `NEAR(a b)`, `col:x` neither throw nor act as syntax; `words("—!?") == []`.
  - `testWordsMayMatchInDifferentFields`: "acme launch" with the guest Acme and "launch" in the transcript → match; "acme budget" → none.
  - `testPlaceIsAboutEightyCharactersAroundTheMatch` (start, middle, end of a long text; an emoji beside the match), `testPlaceIsNilWithoutAMatch`.
  - `testFetchPeopleSkipsDeletedLinesAndBadJSON`: a broken `segments_json` or `attendees` gives that recording no people and leaves the others.
  - `testFetchTranscriptOfAMissingRowIsNil`; `testPrivateRecordingsAreFound`.
  - `testListWithoutLimitReturnsEveryRecording` (201 rows: default gives 200, `nil` gives 201).
- [ ] **Step 2: Run, see them fail.** `make test-swift FILTER='RecordingSearchTests|RecordingSearchQueriesTests|MeetingTranscriptQueriesTests'`
- [ ] **Step 3: Implement** with the signatures above.
- [ ] **Step 4: Run the same filter plus `DigestFeedTests`, and `make lint-swift`** → pass.
- [ ] **Step 5: Commit.** `feat(desktop): matching rules and reads for the recording search (#274)`

### Task 3: The search model

**Depends on:** Task 2. **Weight:** hard. **Promise:** newest wins, filters combine, refresh, failure states, Ask AI text.

**Files:**
- Create: `RecordingSearchFilters.swift`, `RecordingSearchModel.swift`
- Modify: `WatchtowerDesktop/Sources/App/AppState.swift` (property `private(set) var recordingSearch: RecordingSearchModel?`, made beside `calendarAccountsViewModel`, line 1672), `WatchtowerDesktop/Sources/Models/MeetingList.swift:124` (`label` no longer private)
- Test: create `WatchtowerDesktop/Tests/RecordingSearchModelTests.swift`, `WatchtowerDesktop/Tests/RecordingSearchFiltersTests.swift`

**Interfaces — Produces:**

```swift
struct RecordingSearchFilters: Equatable {
    enum When: Equatable { case any, days7, days30, day(Date) }
    enum Only: CaseIterable { case withNotes, withRecap, noMeeting, isPrivate }
    var when: When = .any; var person: String?; var only: Set<Only> = []
    var isEmpty: Bool { get }
    func allows(_ item: RecordingListItem, people: [String]?, now: Date, calendar: Calendar) -> Bool
    /// Chips in the order When, Person, Only.
    func chips(calendar: Calendar, locale: Locale) -> [Chip]        // Chip: id, label, removing(from:)
    /// nil when Private is on (no Ask AI); "" when there is nothing to put in the composer.
    func askAILine(text: String, calendar: Calendar, locale: Locale) -> String?
}
struct RecordingSearchReaders: Sendable {
    var list: @Sendable () async throws -> [RecordingListItem]
    var fields: @Sendable () async throws -> [RecordingFields]
    var transcriptMatches: @Sendable (String) async throws -> Set<Int64>
    var people: @Sendable () async throws -> [RecordingPeople]
    var transcript: @Sendable (Int64) async throws -> String?
    static func live(_ pool: DatabasePool) -> Self
}
@MainActor @Observable final class RecordingSearchModel {
    enum State: Equatable { case loading, rows, nothingFound, failed }
    enum People: Equatable { case notRead, loading, names([String]), failed }
    struct Row: Identifiable, Equatable { let item: RecordingListItem; let titleMatches: [Range<String.Index>]; var place: RecordingPlace? }
    struct Section: Identifiable, Equatable { let id: Date; let label: String; let rows: [Row] }
    private(set) var isOpen: Bool; var text: String; var filters: RecordingSearchFilters
    private(set) var state: State; private(set) var sections: [Section]; private(set) var people: People
    /// nil until the list was read once: the no-calendar layout waits for it.
    private(set) var hasRecordings: Bool?
    var openRecordingID: Int64?
    init(readers: RecordingSearchReaders, now: @escaping () -> Date = Date.init, calendar: Calendar = .current)
    func open(); func close(); func refresh(peopleChanged: Bool = false) async; func loadPeople() async; func rowAppeared(_ id: Int64) async; func rowDisappeared(_ id: Int64)
}
```

Rules: a change of `text` or `filters` raises the request number and cancels the running request; a result with an old number is dropped. `refresh()` reads list and fields again and keeps text, filters, sections and `openRecordingID` until the new result is in. `close()` clears text, filters and `openRecordingID`. A refresh whose list lacks `openRecordingID` clears it. `state` is `.loading` only while there are no rows; a failed refresh is `.failed` and keeps text and filters.

People: read every time Filter opens (`loadPeople()`); the names of the last read stay on screen until the new ones are in. Once they were read, a refresh reads them again only with `peopleChanged: true` (an edit in the recording screen, or the search coming back on screen, because a speaker may have been renamed in the schedule or by the CLI) or when the new list has an id that the last people read did not have. A plain 15-second refresh parses no `segments_json`.

Transcript places: the model keeps the set of rows on screen (`rowAppeared`, `rowDisappeared`). After every new result it reads the place of each such row again, under the request number of that result. A change of text removes the old places at once; a refresh keeps them until the new ones are in.

- [ ] **Step 1: Write the failing tests**
  - Requests: `testNewestTextWinsWhenReadsFinishInReverse` (two held readers), `testClearingTheTextDuringAReadShowsEverything`, `testTypingDoesNotReadTheFieldsAgain`.
  - Failures: `testFailedReadKeepsTextAndFiltersThenRecovers` (`.failed`, never `.nothingFound`), `testFailedPeopleReadLeavesTheOtherFilters`, `testFailedPlaceReadShowsTheRowWithoutIt`.
  - Filters: `testFiltersAndTextCombine`, `testSeveralOnlyBoxesAllHold`, `testSevenDaysIsTodayAndSixBefore` (23:59 and 00:01 in a non-UTC zone), `testSevenDaysMovesWithTheClock`, `testAnUnparsableDateMatchesNoWhenFilter`, `testAPersonThatDisappearedKeepsItsChip`.
  - Open recording: `testOpenRecordingStaysWhenItsRowIsFilteredOut`, `testOpenRecordingClosesWhenDeleted`, `testCloseClearsTextFiltersAndOpenRecording`, `testANewModelStartsClosed`.
  - Rows: `testTitleMatchAndFirstOtherField` (order event, people, notes, transcript), `testTranscriptPlaceIsReadOnlyForAnAppearedRow`, `testNewTextReadsThePlaceOfRowsAlreadyOnScreen` (the old place is gone at once, the new one comes without a second `rowAppeared`), `testRefreshReadsThePlaceAgainAfterTheTranscriptChanged`, `testALatePlaceForOldTextIsDropped`.
  - People: `testPlainRefreshDoesNotReadPeopleAgain`, `testANewRecordingOrAnEditReadsPeopleAgain`, `testOpeningFilterAgainShowsARenamedSpeaker` (same recording id, new name: it is suggested and the filter finds the recording).
  - Ask AI: `testAskAILine` with exactly `Find in my meeting recordings: launch. Person: Anna Smith. When: 30 days.`, the no-text form, `""` for nothing, nil with Private; `testMeetPriv02AskAILineHoldsOnlyTextAndLabels` (a private row's title, notes and transcript are not in the line).
- [ ] **Step 2: Run, see them fail.** `make test-swift FILTER='RecordingSearchModelTests|RecordingSearchFiltersTests'`
- [ ] **Step 3: Implement**, wire `AppState`, and add the two Ask AI guards to MEETPRIV-02's guard list in `docs/inventory/meetings.md`.
- [ ] **Step 4: Run the same filter plus `AppStateTests|MeetingListBuilderTests`, and `make lint-swift`** → pass.
- [ ] **Step 5: Commit.** `feat(desktop): recording search model (#274)`

### Task 4: The search in the tab

**Depends on:** Task 3. **Weight:** hard. **Promise:** button, Esc, chips, popover, the open recording stays, links close the search.

**Files:**
- Create: `RecordingSearchView.swift`, `RecordingFilterPopover.swift`, `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+Meetings.swift`
- Modify: `Views/Calendar/CalendarEventsView.swift` (header button, the switch, close on event links), `Views/Calendar/MeetingRecordingRow.swift` (optional `titleMatches` and `place`, default none, so the schedule's rows do not change), `Tests/DesignShots/DesignShotCatalog.swift`
- Test: create `WatchtowerDesktop/Tests/RecordingSearchViewTests.swift`

**Interfaces:**
- Consumes: `RecordingSearchModel`, `AppState.openHelpChat(prefill:)`, `SearchField`, `RecordingDetailView`, `MeetingRecorderCenter.savedTick`.
- Produces: `RecordingSearchView(model: RecordingSearchModel, onOpenEvent: ((CalendarQueries.EventLink) -> Void)?)`, which draws list and recording pane, and hides the field row while `model.isOpen` is false (Task 6 uses that).

Behaviour that the spec leaves to the code: the placeholder is "Word, person or title"; the magnifier is lit while open. The view refreshes on appear and on the recording screen's `onChanged` (both with `peopleChanged: true`), on `savedTick`, on `onDeleted`, and in a `.task` loop every 15 s. `.onExitCommand` closes the filter popover if it is open, else the search. **Open event** and `pendingCalendarEventID` call `model.close()` before `openLinkedEvent`.

- [ ] **Step 1: Write the failing tests**
  - `testMagnifierOpensAndClosesTheSearch`; `testEscClosesThePopoverFirstThenTheSearch`.
  - `testChipRemovesOnlyItsFilter`.
  - `testRefreshOnAppearShowsARecordingSavedMeanwhile` (a row is written while the view is away).
  - `testTabSwitchKeepsTheSearch` (the same `AppState` model in a second view instance).
  - `testAnEventLinkClosesTheSearchAndSelectsTheEvent`, from `pendingCalendarEventID` and from an open recording.
  - `testAskAIPrefillsAndSendsNothing` (an existing draft is kept); `testAskAIIsHiddenWithThePrivateFilter`.
  - `testFailedSearchOffersTryAgain`: text "Couldn't search recordings"; a press reads again.
  - `testFailedPeopleReadShowsTryAgainOnlyInThePersonPart`: When and Only still work; a press reads people again.
- [ ] **Step 2: Run, see them fail.** `make test-swift FILTER=RecordingSearchViewTests`
- [ ] **Step 3: Implement.** Loading and error use the shared empty state in `Views/Components/`.
- [ ] **Step 4: Add design shots** `meetings-schedule`, `meetings-search-open`, `meetings-search-typed`, `meetings-search-filter`, `meetings-search-nothing`, `meetings-search-loading`, `meetings-search-failed`, `meetings-search-people-failed`; run `make desktop-shots DESKTOP_SHOTS=<scratch dir>`; compare the light and dark images with mockup screens 1–5.
- [ ] **Step 5: Run** `make test-swift FILTER='RecordingSearchViewTests|MeetingsScreenTests|CalendarEventsViewTests|MeetingRecordingRowTests|MeetingDetailViewTests|HomeLinkTests|HomeLinkRoutingTests'` and `make lint-swift` → pass, the existing suites unedited.
- [ ] **Step 6: Commit.** `feat(desktop): search in recordings (#274)`

### Task 5: The sidebar, Home and the tour

**Depends on:** none. **Weight:** mechanical. **Promise:** title, always visible, no mark, Home's rows and button, tour.

**Files:**
- Modify: `Sources/App/SidebarDestination.swift` (title "Meetings", `requiredSources` without `.calendar` case), `Sources/Views/Sidebar/SidebarView.swift:233-240,472,546-556` (mark, dot parameter and help hint go), `Sources/App/AppState+Home.swift:46-56`, `Sources/Views/Home/HomeDayZoneView.swift:263`, `Sources/WatchtowerCore/Models/Home.swift:134` (comment), `Sources/Views/Calendar/CalendarEventsView.swift:507` (header text only), `Sources/WelcomeTourWeb/data/where.json:347-348`, `Sources/WelcomeTourWeb/data/catalog.json:512,515`
- Test: `Tests/SidebarSectionTests.swift`, `Tests/HomeViewTests+Day.swift:228-229`, `Tests/WelcomeTourAppStateTests.swift`

(All paths under `WatchtowerDesktop/`.)

- [ ] **Step 1: Change the tests first**
  - `testInboxHasNoGateAndCalendarNeedsItsSource` → `testInboxAndMeetingsHaveNoGate`: `.calendar` is visible with `connected: .none` and everything disabled; its title is "Meetings" and its raw value `calendar`.
  - `testSourceMatrix`: the row without a calendar source becomes `true`; add `(.calendar, .none, true)`.
  - `testFallbackIsHomeEvenWhenInboxShows`: `current: .statistics`, `ConnectedSources(jira: true)` → `.home`.
  - `testRailDotForCalendarConnection` → `testMeetingsNeverHasADot`; the helper loses `calendarConnected`.
  - `HomeViewTests+Day`: "Meetings ›".
  - New `testTourOpensMeetingsWithoutACalendar`: the calendar module is not in `welcomeTourHiddenModules`, and `openTourModule` selects `.calendar`.
- [ ] **Step 2: Run, see them fail.** `make test-swift FILTER='SidebarSectionTests|HomeViewTests|WelcomeTourAppStateTests'`
- [ ] **Step 3: Implement.** `homeFeedSourcesAllowed` inserts `.calendar` when `featureVisibility.connectedSources.calendar` is true. Tour texts are the three in the spec §4.
- [ ] **Step 4: Run** `make test-swift FILTER='Sidebar|HomeViewTests|HomeCenterTests|HomeLandingTests|WelcomeTour|AppStateTests|FeatureVisibility'` and `make lint-swift` → pass; `HomeCenterTests.testFeedSourcesFollowTheCalendar` unedited.
- [ ] **Step 5: Commit.** `feat(desktop): Calendar tab becomes Meetings and is always shown (#274)`

### Task 6: Without a calendar

**Depends on:** Task 4, Task 5. **Weight:** hard. **Promise:** `checking` and `none`, failed reads, waiting and dropped links, a sign-in with the search open.

**Files:**
- Create: `CalendarPresence.swift`, `MeetingsNoCalendarView.swift`
- Modify: `Services/GoogleAuthService.swift:115`, `ViewModels/CalendarAccountsViewModel.swift:49`, `Views/Calendar/CalendarEventsView.swift` (`body`, `openPendingEvent`, `refreshSyncHealth`, `notConnectedView`), design shots
- Test: create `WatchtowerDesktop/Tests/CalendarPresenceTests.swift`, `WatchtowerDesktop/Tests/MeetingsNoCalendarViewTests.swift`; add to `GoogleConnectFlowTests`

**Interfaces — Produces:**

```swift
enum CalendarPresence: Equatable {
    case checking, checkFailed, none, connected
    /// nil = never read. `readFailed` = the latest read of either source failed.
    static func next(after previous: Self, google: Bool?, other: Bool?, readFailed: Bool, signInRunning: Bool) -> Self
    enum LinkAction { case wait, open, drop }
    func linkAction(signInRunning: Bool) -> LinkAction
}
```

- `GoogleAuthService` gains `private(set) var hasRead: Bool` and `private(set) var readFailed: Bool`; a failed read no longer changes `isConnected`. A check with no database yet (`dbPool == nil`) is not a read: it leaves `hasRead`, `readFailed` and `isConnected` as they are. `CalendarAccountsViewModel` gains `private(set) var hasRead: Bool`; it already keeps `accounts` and has `readError`. While `AppState.calendarAccountsViewModel` is nil, `other` is nil.
- `refreshSyncHealth()`, the body of the 15-second loop and of **Try again**, also awaits `calendarAccountsViewModel.refreshAsync()`. Today the loop reads only the Google status. A successful `refreshAsync()` also clears `error` when it still holds the text that a failed read put there; the error of an action (add, rename, remove) stays.
- The change from `none` to `connected` with `openRecordingID` set and no waiting link calls `model.open()` (decision 5). `open()` keeps `openRecordingID`.
- `appState.autoDownloadTranscriptionModel()`, called today only by the schedule's `onAppear` (line 326), moves to the tab's own `onAppear`, so it runs in every state.
- `signInRunning` = `google.isRunning` or `googleAccountsViewModel.isConnecting`.
- `next`: a source never read → `checkFailed` when `readFailed`, else `checking`. Either source connected → `connected`, except from `none` with a sign-in running, which stays `none`. Both false → `none`.
- `linkAction`: `connected` → open; `none` with no sign-in → drop; everything else → wait. A waiting link stays in `pendingCalendarEventID` and is looked at again on each change of presence.

- [ ] **Step 1: Write the failing tests**
  - `testNextTable`: every row of the rules above, among them connected + failed read → connected, connected + running sign-in → connected, none + sign-in that has already landed → none until it ends, checking + sign-in + connected → connected.
  - `testLinkActionTable`.
  - `testFailedStatusReadKeepsIsConnected` (Google) with connected → failing read → good read; a failed first read has `hasRead == false`; `testCheckWithoutADatabaseIsNotARead`: no pool → `hasRead == false`, presence stays `checking`, a waiting link stays.
  - `testFailedCalDAVReadRecoversOnTheNextLoopPass`: the accounts read fails first, then works; one more `refreshSyncHealth()` leaves `checkFailed` for `connected`, with Google read and not connected.
  - In `CalendarAccountsViewModelTests`: `testGoodReadClearsTheReadErrorButNotAnActionError`.
  - Views: `testLinkBeforeStatusOpensOnceConnected`; `testLinkDuringAFirstSignInOpensAfterIt`; `testLinkInNoneIsDropped` (a calendar connected later opens nothing); `testSignInElsewhereKeepsScheduleSearchAndOpenRecording`; `testFirstCalendarKeepsTheOpenRecording` (search closed, recording open in `none`, sign-in ends → search open, same recording); `testAWaitingLinkWinsOverTheOpenRecording`; `testModelDownloadIsAskedForWithoutACalendar`; `testNoneWithRecordingsShowsConnectLineAndList`; `testNoneWithoutRecordingsShowsTheConnectScreenAndRecordButNoMagnifier`; `testFailedRecordingReadIsNeverNoRecordings` ("Couldn't load recordings", **Try again**); `testCheckFailedOffersTryAgain` ("Couldn't check your calendars"); `testBrokenGoogleAccountShowsReconnectInsteadOfTheConnectLine`; `testEventNameIsPlainTextWithoutACalendar`.
- [ ] **Step 2: Run, see them fail.** `make test-swift FILTER='CalendarPresenceTests|MeetingsNoCalendarViewTests|GoogleConnectFlowTests'`
- [ ] **Step 3: Implement.** In `none` the list is `RecordingSearchView(model:onOpenEvent: nil)`. **Connect ▾** calls the same actions as today's two buttons, and both sheets stay attached in every state. The line reads "Connect a calendar to see your meetings here."; while a sign-in runs it shows its progress and **Cancel**.
- [ ] **Step 4: Add design shots** `meetings-none-recordings`, `meetings-none-empty`, `meetings-checking`, `meetings-check-failed`, `meetings-recordings-failed`, `meetings-none-signing-in`; compare the first two with screens 6–7, light and dark.
- [ ] **Step 5: Run** `make test-swift FILTER='CalendarPresenceTests|MeetingsNoCalendarViewTests|RecordingSearchViewTests|GoogleConnectFlowTests|GoogleSignInWaitViewTests|EmptyStateTabWiringTests|MeetingsScreenTests|CalendarEventsViewTests|CalendarAccounts|HomeLinkTests'` and `make lint-swift` → pass.
- [ ] **Step 6: Commit.** `feat(desktop): Meetings without a calendar (#274)`

### Task 7: The guide and the notes

**Depends on:** Task 6. **Weight:** mechanical. **Promise:** the words in the guide are those of the app.

**Files** (follow `docs/guide/WRITING.md`):
- `docs/guide/README.md`, `docs/guide/features/{calendar-and-meeting-prep,meeting-recording,meeting-recording-private-and-export}.md`, `docs/guide/start/first-week.md`, `docs/guide/troubleshooting/{README,calendar-events-missing,account-needs-attention,recording-or-transcript-problems}.md`
- `docs/features/meeting-transcriber.md` (the "Events | Recordings" paragraph; the search, its index and its owner-only rule), `docs/features/private-meetings.md`, `docs/features/README.md`, `docs/features/first-run.md:576`

- [ ] **Step 1: Rename the tab** to Meetings where the text means the tab. "Calendar" stays for the source. Check each remaining hit of `grep -rn "Calendar" docs/guide`.
- [ ] **Step 2: Describe the search** in `features/meeting-recording.md`: the magnifier, what it looks in, Filter, Ask AI, and that private recordings are found here but not by the chat. In `recording-or-transcript-problems.md`: "I can't find an old recording". A page at the 8 KB cap moves text to a neighbour page instead of losing it.
- [ ] **Step 3: Run** `go test ./docs/guide` → pass.
- [ ] **Step 4: Commit.** `docs: Meetings tab and the recording search (#274)`

---

## Spec coverage

| Spec part | Task |
|---|---|
| §1 index, Privacy (Go half) | T1 |
| §2 reading and matching | T2 |
| §3 model, filters, Ask AI line, Privacy (chat half) | T3 |
| §3 view, loading and errors | T4 |
| §4 sidebar, Home, tour | T5 |
| §5 states, event links, sign-in | T6 |
| Docs | T7 |

Every row of the spec's failure table keeps the task it names there.
