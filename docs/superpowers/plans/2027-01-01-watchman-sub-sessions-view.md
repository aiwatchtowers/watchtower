# Watchman sub-sessions view — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax. Implementers are `subagent_type: "implementer"`.

**Goal:** One goal shows one Watchman; its other sessions open as their own conversations, and Watchman takes into account what the owner writes in them.

**Architecture:** A pure ordering rule names the *umbrella* session of each goal, in Go and in Swift, pinned by one JSON fixture. The Mac and the phone build their lists and panes from it. A new Go package `internal/ownerlines` reads the owner's lines of a session (transcript joined with saved rows); the twin, the merge step, the guard hook and the check-in all read through it.

**Tech Stack:** Go (`internal/db`, `internal/ownerlines`, `internal/watchman`, `internal/watchmanact`, `internal/watchmangoal`, `internal/orchestrator`, `internal/hub/slices/sources`, `internal/daemon`, `cmd`), one goose SQL migration, Swift (WatchtowerCore/Desktop, WatchtowerKit, WatchtowerMobile).

**Spec:** [docs/superpowers/specs/2026-12-31-watchman-sub-sessions-view-design.md](../specs/2026-12-31-watchman-sub-sessions-view-design.md) (approved, ask #1756). "Part N", "D N" and the rows of "Failures and races" below are the spec's. A task's tests include every row of that table the task names.

**Branches:** umbrella `wt/session-4-4` (board #1509). Each task gets a branch off it, in its own worktree, and is merged into it locally after its review. One PR into main at the end.

## Global Constraints

- Contracts WATCHMAN-01, 04, 10 and PROJ-11 change additively, as the spec's table says. WATCHMAN-02 and PROJ-12 do not change. No `Test<Module>NN_` guard is edited; if one fails, stop and tell the controller, who asks the owner.
- An owner's line never lifts a hard limit. It can stop a merge, never cause one.
- A failed read is never "no lines". No path merges, asks for a merge or gives a merge pass on an unread session.
- Limits: a read 5 s; an ordinary decision the newest 10 lines and 4,000 characters; the review before a merge 40,000 characters and no count limit; quiet time 60 s; read retries 30 s, then 5 min; `MaxAttempts` stays 3.
- Exact texts (copy them from here):
  - `could not read what you wrote in this session` (park, to the owner)
  - `could not read what the owner wrote in this session; try again in a minute` (refusal, to the agent)
  - `the owner is writing in this session; try again in a minute`
  - `could not read what the owner wrote in this session; report it` and `the owner wrote in this session since this check-in began; leave it` (check-in)
  - `the conversation of “<title>” is gone; check that you did not ask to wait`
  - `you wrote more in these sessions than Watchman can read before a merge`
  - `the owner wrote in this session after the last review`
  - `Watchman: The owner wrote after the review: do not merge <branch> into <umbrella> unless the owner tells you to.`
  - UI: `N sessions` / `1 session`, `· M waiting for you`, `With Watchman · “<umbrella title>”`, `You wrote after the review, so merging into <base> is yours.`, `You wrote after the review, so merging it into <base> is yours:`
- No transcript read, `git` or `gh` inside a write transaction. Logs name ids and error classes, never an owner's text (FILES-01).
- The model reads the lines as data in the field `owner_lines`, redacted with `watchman.Redact`.
- Migration number: the next free one when Task 8 starts (00290 today). Only Task 8 adds a migration.
- Swift: UI strings English, kit components and tokens only. An older phone or tower must keep today's look.
- Tests use a fake clock. No hardcoded dates compared with the real clock. Neutral sample data only.
- Task scope checks: `go test ./internal/<pkg>` of the touched packages, `make lint-diff`; Swift `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…`. Full gate once, Task 18.
- Tasks 1–16 do not edit `docs/features`, `docs/guide` or `docs/inventory`; the done comment names what changed for them. Task 17 writes them all.
- Every task: failing test first, run red, implement, run green, self-review against `docs/review/review-rules.md`, commit.

## Decisions of this plan

| # | Decision | Why |
|---|---|---|
| P1 | `watchman_session` also gains `waits_for_owner` (bool, omitted when false) | the phone has no Watchman items, so it cannot compute `M waiting for you`; the rule stays in Go. With an older Mac app the phone shows no count, as it shows no fold: both fields come in one version |
| P2 | `M waiting for you` has one fixture too, beside the umbrella's | the Mac computes it from its own database read |
| P3 | What an approval has read is stored per session and branch (`watchman_owner_reads`) | `review_rounds.branch` is empty for a folder round, and a review's set can change |
| P4 | A saved row keeps one *cursor* (`sessionfeed.Cursor`: conversation, byte offset, mark) for each conversation of the session. A read goes through every conversation and parses only what each got after its own cursor, in any process. One cursor for the session would skip a conversation the agent went back to (A → B → A). `sessionagent.FeedCache` is not used: it lives in one process's memory, and the guard hook is a new process each time | a working agent's transcript grows at every step; reading it whole would not fit 5 s, nor the hook's 1 s. The cache's reason not to use a cursor (a later result of an earlier call is lost) does not touch the owner's own lines |
| P5 | Approvals made before the update have no stored read, so their lines count from the hand-over. At worst each branch approved and not yet merged at the update goes to the owner once, one card a branch | no guess about what an old review saw |
| P6 | A line is saved whole. The review before a merge gets it whole, within its 40,000 characters. Only an ordinary decision shortens a line over 4,000 characters, in the middle: its first and last 2,000 stay, with `… [cut] …` between. A single line over 40,000 is saved as its first and last 20,001 characters: still over the review's limit, so that review goes to the owner | a pasted log must hide neither the sentence before it nor the one after it |
| P7 | Saved lines are not pruned while any Take back can still be undone (`WatchmanTakebackKeep`, 38 s) | for a closed session they are the only copy |
| P8 | A conversation that is gone (`ErrGone`) is not a failed read: a new try cannot help. Every kind of item is left to the owner at once, command checks and permission prompts included, with the reason `the conversation of “<title>” is gone; check that you did not ask to wait`. For an ordinary decision it is settled by the owner's first act after that: a line in that session, his answer to any item left for this reason, or an approval that covers the session. **For the review before a merge, the merge itself and a merge pass, only an approval by the owner that covers the session settles it**: a line about something else does not say that he did not ask to wait. Until then other items of the session are left to him too | it never comes back; a refusal “try again in a minute” would stop the agent for good, and without settling every later decision would go to the owner |

## Review Focus

1. **A long transcript of an agent at work:** a read parses only the bytes after the saved cursor; a whole first parse happens in the daemon's background save, which has its own 60 s limit. Tests in Tasks 9 and 14.
2. **The owner writes from the phone:** the line counts as the owner's, though Watchtower typed it into the terminal. Test in Task 8.
3. **A line in the same second as the approval:** it counts as written after it. Test in Task 12.
4. **The owner drags sessions while a goal is folded:** the hidden rows keep their saved places. Test in Task 4.
5. **A long or empty umbrella title:** the strip line truncates in the middle and never pushes out the mode buttons; an empty title reads as the row's own fallback title. Test in Task 5.

## Files

| File | Responsibility |
|---|---|
| Create `internal/db/watchman_umbrella.go` | the umbrella order; who waits for the owner |
| Create `internal/db/testdata/watchman_umbrella_cases.json` | the shared fixture (P2 included) |
| Create `internal/db/watchman_owner_lines.go` + migration | saved lines and approval reads |
| Create `internal/ownerlines/{reader,save,mergeset}.go` | reading, saving, the merge set |
| Create `internal/watchmanact/owner_lines.go` | the twin's retry, hold and re-read rules |
| Create `internal/watchmanact/merge_owner_lines.go` | the merge step's rule |
| Create `WatchtowerCore/Services/GoalFoldPresentation.swift` | fold split and its words (Mac) |
| Create `Views/Workbench/SessionsPanelGoalFold.swift`, `Views/Workbench/WithWatchmanLink.swift` | fold line; strip line |
| Modify | named in each task |

## Dependencies

| Lane | Tasks |
|---|---|
| A (Go view, then phone) | 1 → 6 → 7 |
| B (Mac view) | 1 → 2 → 3 → 4 → 5 |
| C (owner's lines) | 8 → 9 → 10 (also after 1) → 11 → 12 → 13 → 14 → 15; 16 after 9 |
| End | 17 after all, 18 last |

Lanes may run in parallel (at most 3). Tasks 15 (card text on both apps) and 5 or 7 touch different files.

---

### Task 1: The umbrella rule in Go and in the phone's record

**Depends on:** none

**Files:** create `internal/db/watchman_umbrella.go`, `internal/db/watchman_umbrella_test.go`, `internal/db/testdata/watchman_umbrella_cases.json`; modify `internal/hub/slices/sources/watchman_session.go` and its test.

**Interfaces — produces:**
- `type UmbrellaCandidate struct { SessionID, GoalTarget, TargetID, ParentID int64; OwnRow bool }`
- `func WatchmanUmbrellas(list []UmbrellaCandidate) map[int64]int64` — session → its umbrella; an umbrella and a session with no goal are not in the map. Pure.
- `func WatchmanSessionsWaiting(ctx context.Context, q Querier, sessions []int64) (map[int64]bool, error)` — Part 2's "Waiting for the owner".
- Record fields `umbrella_session_id` (int64, omitted at 0), `waits_for_owner` (bool, omitted when false).

**Notes:** the goal of a session is `watchmangoal.ShownGoalTarget`, as the record uses today. Only live sessions of agents Watchman takes are candidates. Order: own row, bound to the goal's target, no parent, lowest id.

- [ ] **Step 1:** Write the fixture: `umbrella` cases, one per row of Part 1's first table (a loop of parents and "covered, no goal" included), each `{name, sessions:[{id, goal, target, parent, own_row}], want:{"<id>": <umbrella>}}`; `waiting` cases, one per kind in the `M waiting for you` row, each `{name, item, ask, permission, want}`.
- [ ] **Step 2:** Tests `TestWatchmanUmbrellas_Cases` and `TestWatchmanSessionsWaiting_Cases` run every case of the file; `TestWatchmanUmbrellas_OrderOfInput` shuffles the list, same answer. Run `go test ./internal/db -run 'Umbrella|SessionsWaiting'`, expect FAIL.
- [ ] **Step 3:** Implement both functions. Run again, expect PASS.
- [ ] **Step 4:** Slice test `TestWatchmanSession_Umbrella`: a parent with two sub-sessions → both records name the parent, the parent's has no such key; the parent finishes → the older sub-session has no key, the younger names it; a parked item on one sub-session → only its record has `waits_for_owner: true`. Red, implement, green: `go test ./internal/hub/slices/sources`.
- [ ] **Step 5:** Commit `feat(watchman): name the umbrella session of a goal`.

### Task 2: The umbrella on the Mac

**Depends on:** Task 1

**Files:** modify `WatchtowerCore/Models/WatchmanArmedState.swift`, `WatchtowerCore/Database/Queries/WatchmanArmingQueries.swift`, `Services/WatchmanCenter.swift:1428`, `Views/Workbench/WorkbenchesView.swift:176`, `ViewModels/WorkbenchesViewModel.swift:1019`; tests `Tests/Core/WatchmanArmingQueriesTests.swift`, `Tests/WatchmanArmingTests.swift`, `Tests/WatchmanCenterTests.swift`.

**Interfaces — produces:**
- `WatchmanArmedState.umbrella: Int64?` and `.goalTarget: Int64?` (both default nil)
- `WatchmanArmedState.showsWatchmanView: Bool` — `goal != nil && umbrella == nil`
- `WatchmanArmingQueries.umbrellas(_ list: [UmbrellaCandidate]) -> [Int64: Int64]` and `WatchmanArmingQueries.sessionsWaiting(_ db: Database, sessions: Set<Int64>) throws -> Set<Int64>`
- `WatchmanCenter.coveredWithGoal: Set<Int64>?` — today's meaning of `heldSessions`, for readers that need it

**Notes:** `heldSessions` and `heldState` use `showsWatchmanView`. For every reader of `heldSessions`, `heldState` and `armedState(…).goal`, decide "shows the view" or "is covered" and list the choice in the done comment: the ask drawer's `heldState` closure asks "is covered"; the row's shield (`isWithWatchman`) means "shows the view". `session(_:showing:)` returns the umbrella.

- [ ] **Step 1:** `testUmbrellaCasesSharedWithGo` and `testWaitingCasesSharedWithGo` read the fixture by `#filePath`, as `ChannelStatsTests.swift:338` does. Add `testSubSessionIsCoveredButShowsItsOwnModes`, `testHeldMovesToTheNextSessionWhenTheUmbrellaFinishes`, `testSessionShowingATargetIsTheUmbrella`.
- [ ] **Step 2:** Red: `make test-swift FILTER='WatchmanArmingQueriesTests|WatchmanArmingTests|WatchmanCenterTests'`. Implement. Green.
- [ ] **Step 3:** Tests that assert the old view for a covered sub-session change to Part 1's rule; name each in the done comment. None may be a `…NN_` guard.
- [ ] **Step 4:** Commit `feat(desktop): a covered sub-session keeps its own modes`.

### Task 3: Panes when the umbrella moves

**Depends on:** Task 2

**Files:** modify `WatchtowerCore/Services/WorkspaceLayout.swift:457`, `ViewModels/WorkbenchesViewModel+Sessions.swift:139`; test `Tests/Core/WorkspaceLayoutTests.swift`.

**Interfaces — produces:** `reconcile(watchmanSessions:reached:moved:)` where `moved: [Int64: Int64]` (default empty) maps an old umbrella still live to the new one. The view model derives it from the previous and the current `armings`, by goal target.

- [ ] **Step 1:** Tests, each in a single pane and a split: the view of the old umbrella becomes the view of the new one; the new umbrella's terminal becomes the view; both on screen → one view, split closed; the old umbrella opens later in the mode it had; the umbrella finishes with its sub-session on screen → the sub-session becomes the view; Take back → its terminal stays; `heldSessions == nil` changes nothing; a stored layout with a sub-session's Watchman view (today's build) opens in the sub-session's own mode.
- [ ] **Step 2:** `make test-swift FILTER=WorkspaceLayoutTests` red, implement, green. Add one `WatchmanArmingTests` case: a draft typed in the new umbrella's prompt survives the move.
- [ ] **Step 3:** Commit `feat(desktop): the Watchman view follows its goal to the new umbrella`.

### Task 4: The fold in the Mac's sessions panel

**Depends on:** Task 3

**Files:** create `WatchtowerCore/Services/GoalFoldPresentation.swift`, `Views/Workbench/SessionsPanelGoalFold.swift`, `Tests/Core/GoalFoldPresentationTests.swift`; modify `WatchtowerCore/Services/SessionPanelSections.swift`, `ViewModels/WorkbenchesViewModel+PanelSections.swift`, the panel view that lists `main`; tests `Tests/Core/SessionPanelSectionsTests.swift`, `Tests/WorkbenchesViewModelPanelSectionsTests.swift`.

**Interfaces — produces:**
- `struct GoalFold { umbrella: Int64; goalTarget: Int64; rows: [Row]; shown: [Row]; waiting: Int; expanded: Bool }` (`Row` = `SessionSwitcherPresentation.Row`)
- `GoalFoldPresentation.line(count: Int, waiting: Int) -> String?`
- `SessionPanelSections.folds: [Int64: GoalFold]` by umbrella id; `grouping(…, umbrellas: [Int64: Int64] = [:], goals: [Int64: Int64] = [:], waiting: Set<Int64> = [], openGoals: Set<Int64> = [])`
- `WorkbenchesViewModel.setGoalFoldExpanded(_:goalTarget:projectID:)`; stored in `UserDefaults` per goal target

**Notes:** folded rows leave `main` and sit under their umbrella at depth 1. `shortcutOrder`, `visibleOrder`, `panelScrollIDs` and `searchRows` keep their present contracts: a folded row is in `searchRows` only, the shown one also in `visibleOrder` and `panelScrollIDs`. With no umbrellas the output equals today's. Mockup 1a–1d.

- [ ] **Step 1:** Tests: Part 2's table, rows 1–5; `testNoUmbrellasGivesTodaysSections`; `testDragKeepsHiddenRowsPlaces` (Review Focus 4); `testDeletingTheShownRowMovesTheCursorToAVisibleNeighbour`; `testFinishedSessionGoesToTheFinishedGroupNotTheFold`.
- [ ] **Step 2:** `make test-swift FILTER='GoalFoldPresentationTests|SessionPanelSectionsTests|WorkbenchesViewModelPanelSectionsTests|SessionsPanelKeyViewTests|WorkbenchesViewModelPanelCursorTests'` red, implement, green. The fold line is a button with the accessibility value Expanded or Collapsed, and ↑ ↓ skips it as it skips the finished header.
- [ ] **Step 3:** `make desktop-shots DESKTOP_SHOTS=<dir>`: compare light and dark with 1a–1d; attach to the done comment.
- [ ] **Step 4:** Commit `feat(desktop): fold a goal's sessions under its umbrella`.

### Task 5: The strip line and the menu item on the Mac

**Depends on:** Task 4

**Files:** create `Views/Workbench/WithWatchmanLink.swift`; modify `WorkbenchSessionStrip.swift:39`, `SessionNestingViews.swift` (`SessionFromParentLink`), `WatchmanArmControl.swift:296`, `SessionNestingPresentation.swift`; tests `Tests/WorkbenchSessionStripTests.swift`, `Tests/Core/SessionNestingPresentationTests.swift`.

**Interfaces — produces:** `SessionNestingPresentation.withWatchman(title: String) -> String`; `WorkbenchesViewModel.umbrellaSession(of: Int64, projectID: Int64) -> TerminalSession?`.

- [ ] **Step 1:** Tests: the line shows for a session with an umbrella and opens it; it takes the place of `↖ from` only when both name the same session, else both show; a split shows the icon with the words as tooltip; a session with an own row keeps the Watchman button, with the line as the first menu item; an umbrella has no line; an umbrella deleted before the click gives `That session no longer exists.`; Review Focus 5.
- [ ] **Step 2:** `make test-swift FILTER='WorkbenchSessionStripTests|SessionNestingPresentationTests'` red, implement, green. Shots against 2a–2c.
- [ ] **Step 3:** Commit `feat(desktop): a session under Watchman names its umbrella`.

### Task 6: The phone's screen choice and list

**Depends on:** Task 1

**Files:** modify `WatchtowerKit/Sources/WatchtowerKit/Models/WatchmanSession.swift`, `…/Watchman/WatchmanSessionViewModel.swift:160`, `WatchtowerMobile/Sources/Features/Workbench/WorkbenchModels.swift:346`, `…/Watchman/WatchmanListBlock.swift`, `WorkbenchView.swift`; tests `WatchmanSessionDecodingTests`, `WatchmanSessionViewModelTests` (Kit), `WatchmanListBlockTests`, `SessionRowTests`, `WorkbenchSessionsOrderTests` (phone).

**Interfaces — produces:** `WatchmanSession.umbrellaSessionID: Int64` (0 = none), `.waitsForOwner: Bool`; `WatchmanListRow.folded: [SessionRowModel]`, `.foldWaiting: Int`, `.goalTarget: Int64`; `WatchmanFoldStore` (`UserDefaults`, per goal target).

**Notes:** a session whose umbrella is not in this list (an older record, another workbench) is shown as its own row, never lost. Check the other readers of `.armed` (`SessionStarter.swift:102,108,864`, `BoardTargetDetailModel.swift:119`, `WatchmanStartModel.swift:37`): they ask "is covered" and do not change; every *count* of sessions with Watchman counts rows without an umbrella.

- [ ] **Step 1:** Kit tests: decode with and without both fields; `screen` is `.workchat` with an umbrella, `.watchman` without.
- [ ] **Step 2:** Phone tests: one umbrella and two others → one row, header count 1, no repeat in the sections, `2 sessions` and `1 waiting for you`; fold remembered; missing umbrella → own row; no umbrellas → today's list.
- [ ] **Step 3:** `make kit-test FILTER='WatchmanSessionDecodingTests|WatchmanSessionViewModelTests'`, `make mobile-test MOBILE_FILTER=WatchmanListBlockTests` (then `SessionRowTests`, `WorkbenchSessionsOrderTests`) red, implement, green. Shots against 3a, 3b.
- [ ] **Step 4:** Commit `feat(mobile): one Watchman row per goal`.

### Task 7: Inside a session on the phone, and the moving umbrella

**Depends on:** Task 6

**Files:** modify `WatchtowerMobile/Sources/Features/Workbench/Watchman/SessionScreen.swift`, `WorkchatView` (its top inset); tests `WatchmanModeTests`, `SessionDetailWiringTests`.

**Interfaces — consumes:** Task 6's fields. **Produces:** `WatchmanPhoneText.withWatchman(title:) -> String`; `SessionScreenContent.followedSession: Int64?`.

- [ ] **Step 1:** Tests: the line on the Workchat names the umbrella and opens its route; no line without an umbrella; an open overview, its umbrella replaced while live → the overview of the new umbrella, same goal, route kept; the new umbrella's open Workchat → overview; the draft in the Workchat is kept; the umbrella's session gone → the overview closes as today; an older tower → today's screen.
- [ ] **Step 2:** `make mobile-test MOBILE_FILTER=WatchmanModeTests` red, implement, green. Shot against 3c.
- [ ] **Step 3:** Commit `feat(mobile): a session under Watchman opens its own Workchat`.

### Task 8: Saved lines: the tables and the line filter

**Depends on:** none

**Files:** create migration `internal/db/migrations/<next>_watchman_owner_lines.sql`, `internal/db/watchman_owner_lines.go` and its test, `internal/ownerlines/reader.go` (filter only) and its test; modify `internal/db/schema.sql`, `TestAllTablesExist`, the goldens (`-update`), `internal/daemon/watchman_upkeep.go` and its test. Follow the `add-migration` skill.

**Interfaces — produces:**
- Table `watchman_owner_sessions`: `session_id` PK (no foreign key), `workbench_id`, `title`, `target_id`, `parent_session_id`, `goal_targets` (JSON, nearest first), `conversations` (JSON: id → `{cursor, read_at, complete, gone_at}`), `read_to`, `first_saved_at`, `saved_at`
- Table `watchman_owner_lines`: `id` (order of saving), `session_id`, `conv`, `entry_id`, `at`, `text`; unique (`session_id`, `conv`, `entry_id`)
- Table `watchman_owner_reads`: `round_id`, `workbench_id`, `folder_root`, `branch`, `session_id`, `read_to`; PK (`round_id`, `session_id`)
- `type db.OwnerLine struct { Conv, EntryID string; At time.Time; Text string }`, `type db.OwnerSession struct {…}` (the columns)
- `func (db *DB) SaveOwnerLines(s OwnerSession, from map[string]string, lines []OwnerLine) (saved bool, err error)` (lines and cursors in one transaction; false when the stored cursors are no longer `from`, another process having saved first), `OwnerSessionSaved(id int64) (*OwnerSession, []OwnerLine, error)`, `SaveOwnerReadsTx(tx *sql.Tx, roundID, workbenchID int64, folderRoot, branch string, readTo map[int64]time.Time) error`, `PruneOwnerLines(ctx context.Context, now time.Time) (int64, error)`
- `func ownerlines.Filter(entries []sessionfeed.Entry, since time.Time) []db.OwnerLine`

**Data:** the migration only creates the three tables; existing sessions are saved by Task 9's first pass. `-- +goose Down` drops them. `PruneOwnerLines` runs in the daemon's upkeep pass (`watchman_upkeep.go`), after `PruneWatchmanArmingAt` and before `PruneWatchmanTakebacks`. It deletes nothing while a `watchman_takebacks` row younger than `WatchmanTakebackKeep` exists (P7); the next pass does it. It removes a session's rows from all three tables.

- [ ] **Step 1:** DB tests: a Take back, a prune, an Undo → the lines of a closed session are still there; the same without an Undo → gone at the first pass after 38 s; two savers from the same cursors → the second gets false and no line is doubled or lost; save twice → same rows; a later save keeps earlier lines; the session's delete leaves the rows; prune removes a session with no handed-over goal above its target, keeps one under a live outer goal and another goal's rows, and uses the saved `goal_targets` when the target is deleted.
- [ ] **Step 2:** Filter tests: an owner's line, one typed by another session, a start prompt alone, a start prompt with the owner's text, a line before `since`, a line sent from the phone (Review Focus 2), a secret is redacted, a 9,000-character paste is saved whole, a line over 40,000 as P6 says, two lines in one second keep their order.
- [ ] **Step 3:** `go test ./internal/db ./internal/ownerlines` and `go test ./internal/daemon -run Upkeep` red, implement, regenerate goldens, green.
- [ ] **Step 4:** Commit `feat(watchman): tables for the owner's lines`.

### Task 9: The reader and the saving

**Depends on:** Task 8

**Files:** modify `internal/ownerlines/reader.go`, `internal/sessionfeed/read_main.go` and its test; create `internal/ownerlines/save.go`; modify `internal/daemon/watchman_twin.go`, `internal/orchestrator/close_unattended.go:23`, `internal/orchestrator/tools_close.go:125`, `internal/watchmanact/close_merged.go`; tests beside each.

**Interfaces — produces:**
- In `internal/sessionfeed/read_main.go`: `func ReadMainFrom(ctx context.Context, c Conversation, after *Cursor) (*Result, error)` — `ReadMain` from a cursor, with its errors: a compressed rollout that does not decode or is too large is an error, `Partial` gives `ErrPartial`. A transcript shorter than the offset, compressed ones included, is `ErrShort` (new). `ReadMain` becomes a call of it with nil.
- `type Source interface { Conversations(ctx context.Context, sessionID int64) ([]sessionfeed.Conversation, error); Read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) }`; `func NewSource(d *db.DB, e harness.Env) Source` — through `sessionagent` and `ReadMainFrom`
- `func New(d *db.DB, read Source, now func() time.Time) *Reader`
- `type Read struct { SessionID int64; Title string; Lines []db.OwnerLine; ReadTo time.Time; GoneAt time.Time }` (`GoneAt`: when the newest lost conversation was found gone, zero = none; set also when `Session` returns no error because the loss is settled for ordinary decisions)
- `func (r *Reader) Session(ctx context.Context, id int64) (Read, error)` — 5 s limit inside
- `func (r *Reader) Save(ctx context.Context, id int64) error` — 60 s limit
- `func (r *Reader) SaveDue(ctx context.Context) error` — every covered session whose turn ended or that finished since its last save, and a working one whose transcript grew by 1 MB or more; on the first pass all of them
- `var ErrUnread`, `var ErrGone` (`errors.Is`); `ErrGone` = a conversation's transcript is missing and was not saved to the end
- `func Newest(lines []db.OwnerLine) []db.OwnerLine` — 10 lines, 4,000 characters, a long one shortened in the middle (P6)

**Notes:** `read_to` is the newest entry's time in the transcript, of any kind, over all its conversations; a read with nothing new keeps the saved one; with none at all it is the read's start. A read takes every conversation the session has, each from its own cursor, a conversation with no cursor from its start; it returns saved and new lines together by time, then saves (P4). `ErrShort` and `Result.Replaced` mean a whole read of that conversation; lines already saved stay. Every error of `ReadMainFrom` is `ErrUnread` for the whole session, `ErrPartial` and an unreadable compressed rollout included: `sessionfeed.BuildContext` only counts the latter, so the reader does not use it. The list comes from `sessionagent`'s `AllConversations`, which keeps a conversation whose transcript is not found (empty `Path`); `Conversations` drops it silently and is not used here. A conversation is `complete` when it was read with no turn running in it, and stops being so when it is the current one and the agent has reported since. `saved_at` is the last save in which every conversation was read or known. A missing transcript (empty `Path`, or the file gone at the read) is judged for each conversation, first match wins:

| The missing conversation | Result |
|---|---|
| the session has never reported a turn | no lines |
| `complete` | its saved lines |
| the current one, a turn running | `ErrUnread` |
| no record of it, first seen after `first_saved_at`, and `saved_at` is not older than the session's last report | it never started (every turn since would have been read): no lines |
| any other | `gone_at` is set once; `ErrGone` for the session until settled (P8) |

`ErrGone` comes with the lines of the other conversations, which are read and saved as usual. A line copied into a resumed conversation (same time and text) is returned once. A session that never ran → empty, no error. A close saves first: `ErrUnread` → `CloseRefusal{Why: "could not save what you wrote in this session"}`; `ErrGone` → `gone_at` is saved with the other conversations' lines and the close goes on.

- [ ] **Step 1:** Reader tests: the read-result table of Part 4, one test a row; a blocked reader ends at 5 s with `ErrUnread`; `TestSession_ReadsOnlyTheNewBytes`: after a save, the source gets each conversation's saved cursor, not nil (Review Focus 1); `TestSession_BackToAnEarlierConversation`: A, then B, then A again with “do not merge yet” in it → the line is returned, and again when B goes on after it; `TestSession_OneOfSeveralConversationsMissing`: A with “do not merge yet” and B, A's file removed: A never saved → `ErrGone` with B's lines; A saved to the end → its line is returned; A saved, then a turn in it, then removed → `ErrGone`; both for A first and A last, through the real `AllConversations` of Claude and Codex; `TestSession_ConversationThatNeverStarted`: a conversation cleared before its first message → no lines, no error; the same one from before the first save → `ErrGone` once; `TestSession_GoneIsSettled`: after the owner's next line in the session, or his answer to an item left for it (Task 10 adds that case), the error is not returned again, and a second conversation found gone later returns it again; `TestSession_UnreadableCompressedRollout`: a corrupt one and a too large one, each as the only and as the earlier conversation → `ErrUnread`, never “no lines”; `TestSession_CursorEqualsWholeRead`: for each agent's transcript fixture, cut after every record, the lines read in two parts equal the lines of one whole read, and the same for a session of three conversations read after every step of A → B → A; a compacted or replaced transcript is read whole with no doubled line; `Newest` keeps the end of a long line.
- [ ] **Step 2:** Save tests: at a turn's end, at the finish, at 1 MB of growth in a running turn, first pass after the update; one session's failure does not stop the others; the twin's loop is not blocked while a save runs.
- [ ] **Step 3:** Close tests (`close_merged_test.go`, `tools_close` tests): rows "The lines cannot be saved before a close" and "Watchman closed a task's session…".
- [ ] **Step 4:** `go test ./internal/sessionfeed ./internal/ownerlines` and `go test ./internal/watchmanact ./internal/orchestrator ./internal/daemon -run 'Owner|Close|Save'` red, implement, green. Commit `feat(watchman): keep the owner's lines past a closed session`.

### Task 10: The twin reads the lines: asks, documents, handovers, checks

**Depends on:** Tasks 1, 9

**Files:** create `internal/watchmanact/owner_lines.go` and its test; modify `internal/watchman/decide.go` (`Item`, `decideInput`), `internal/prompts/defaults.go` (`WatchmanDecide` text and version), `internal/watchmanact/twin.go` (`TwinDeps`, `LiveDecide`), `twin_ask.go` (`decide`, `decideFailed`, `park`), `internal/daemon/watchman_twin.go`; tests `decide_test.go`, `internal/prompts/watchman_test.go`, `twin_test.go`.

**Interfaces — produces:**
- `watchman.Item.OwnerLines []watchman.OwnerLine` (`{At time.Time; Session, Text string}`), input key `owner_lines`, omitted when empty
- `TwinDeps.OwnerLines *ownerlines.Reader`; nil reads none (the backtest and old tests)
- `func (j *job) ownerLines(ctx context.Context) ([]watchman.OwnerLine, bool)` — false: the item was settled
- `func (j *job) ownerWroteSince(ctx context.Context, read ownerlines.Read) (newest time.Time, wrote, ok bool)`
- `const db.OwnerLinesGone = "owner_lines_gone"`, written to `watchman_items.error` of an item left for `ErrGone`
- In `internal/db/watchman_owner_lines.go`: `func (db *DB) OwnerLinesGoneSettled(ctx context.Context, sessionID int64, goneAt time.Time) (bool, error)` — true when an item of the session with that `error`, decided at or after `goneAt`, was settled by the owner: it waited for him and no longer does by Task 1's rule, and it was not withdrawn, superseded or dropped. `Reader.Session` calls it, and looks for an owner's line after `gone_at`, before it returns `ErrGone`
- `func (j *job) holdForOwner(newest time.Time)` — back to the queue until `newest + 60 s`, no attempt spent, through `ReleaseWatchmanItem`

**Notes:** `decideFailed` queues again at once today; a read failure needs its own waits (30 s, then 5 min) and its own park reason. `ErrGone` parks at once, with no attempt and no wait (P8). The re-read stands right before each apply, outside the transaction.

- [ ] **Step 1:** Tests, from "Failures and races": *The feed read fails* (the mixes too), *The feed read hangs*, *The daemon dies between the read and the apply*, *The owner writes while the model decides*, *The owner writes after the decision was applied*. Plus, for a gone conversation: an ask is parked on the first try with the reason above; a second ask before the owner acts is parked too; `TestGoneIsSettledByTheOwnersAnswer`, one case each for an answered ask, a parked check allowed once, a permission prompt answered, an item marked done → the next ask is decided; an ask the agent withdrew and an item superseded settle nothing. Plus `TestWATCHMAN01_OwnerLineDoesNotLiftAHardLimit` (new guard) and a prompt test that `owner_lines` is named as the owner's words that win, the newest first.
- [ ] **Step 2:** `go test ./internal/watchman ./internal/watchmanact ./internal/prompts` red, implement, green. Check the prompt on both providers as the `add-ai-prompt` skill says.
- [ ] **Step 3:** Commit `feat(watchman): decide with what the owner wrote in the session`.

### Task 11: Command checks and permission prompts

**Depends on:** Task 10

**Files:** modify `internal/watchmanact/twin_guard.go`, `twin_permission.go`, `internal/db/watchman_guard.go` (`newestGuardState`, `AnswerGuardCheckTx`); tests `twin_guard_test.go`, `twin_permission_test.go`, `internal/db` guard tests.

**Interfaces — produces:** `AnswerGuardCheckTx` takes `o.Error` = `db.GuardOwnerUnread` or `db.GuardOwnerWriting` (new constants); `newestGuardState` does not return such a refusal as `Refused`. The failure streak counts the first and not the second. `ErrGone` gives neither refusal: the check is left to the owner as one a hard limit stopped is today (his card with Allow once, the same line to the agent), a permission prompt stays his (P8).

- [ ] **Step 1:** Tests: the three guard and permission rows of "Failures and races", word for word; a gone conversation → the first check makes the owner's card at once, with its reason and no “try again in a minute”, and the failure streak does not count it; after Allow once the next check is decided; the same for a permission prompt; a hard limit and learning still park or refuse as today; a request the owner answers first stays his.
- [ ] **Step 2:** `go test ./internal/watchmanact ./internal/db -run 'Guard|Permission'` red, implement, green. Commit `feat(watchman): a waiting agent is refused, not parked, when the lines cannot be read`.

### Task 12: The review before a merge reads the whole set

**Depends on:** Task 10

**Files:** create `internal/ownerlines/mergeset.go` and its test; modify `internal/watchmanact/twin_review.go` (`handleReviewCode`, `approveRound`, `parkReview`), `internal/prompts/defaults.go` (`WatchmanDecide`: the rule below, next version), `internal/prompts/watchman_test.go`.

**Interfaces — produces:**
- `type Place struct { WorkbenchID, SessionID, TargetID, UmbrellaTarget int64; FolderRoot, Branch string }` (`UmbrellaTarget` ≠ 0: this is that umbrella's own branch)
- `func (r *Reader) MergeSet(ctx context.Context, p Place) ([]int64, error)`
- `type SetRead struct { Lines []SetLine; ReadTo map[int64]time.Time; Gone []string }`, `type SetLine struct { SessionID int64; Title string; db.OwnerLine }`
- `func (r *Reader) Unread(ctx context.Context, p Place) (SetRead, error)` — lines no approval of this branch has read; `Gone` are the titles of sessions whose `Read.GoneAt` is not covered by an approval of the owner's for this branch (P8); it never looks at whether `Session` returned `ErrGone`, nor at `OwnerLinesGoneSettled`

**Prompt rule to add** (the review of code is decided by `WatchmanDecide`): in an item of category `review_code`, when the owner's words in any of `owner_lines` say to wait or not to merge and no later line takes that back, do not approve: `handoff` is `owner_only`, and `rationale` quotes the line and names its session. The prompt's own text on when `owner_only` is allowed names this case as an exception. `handleReviewCode` already leaves such a reply to the owner. Judge the meaning: thanks or a question stops nothing.

**Notes:** the set is Part 4's "One set of sessions" (an umbrella's by the board's subtree, whatever goal). A session with no turn after an approval that covers it is not read. An approved round with no twin item is the owner's own and covers the whole set up to its `sent_at`. `approveRound` writes `SaveOwnerReadsTx` in the approval's transaction. A line counts as read only when `At < ReadTo`'s second or it was in the list the review got.

- [ ] **Step 1:** Set tests: sub-sessions at two levels with the middle one deleted; a closed and a deleted session; helpers; an inner goal live, reached and two deep; a target moved out; a deleted target; a goal not under the umbrella's target.
- [ ] **Step 2:** Unread tests: a task's own approval does not hide its line from the umbrella; the owner's approval covers all; a session added later; the same second (Review Focus 3).
- [ ] **Step 3:** Review tests: the prompt holds the rule and the exception; with a fake reply `owner_only`, a line that says wait → left to the owner, no approval, no merge queued; a 9,000-character paste that ends with “do not merge yet” reaches the input whole; then a run on both providers, as the `add-ai-prompt` skill says, with three inputs (wait; wait, then “go on, merge”; thanks); 40,000 characters and one more → left to the owner; the 11th line is in the input; a gone conversation → left at once with its title, no retries, and after the owner's approval the next pass goes on, also when the same session has new turns in its other conversation; `TestMergeReview_OnlyAnApprovalSettlesAGoneConversation`: after the owner's line about something else, and after his answer to an ask left for the loss, ordinary decisions go on and the review is still left to him, and Watchman's own approval does not settle it either; a new line in any session of the set before the apply drops the approval.
- [ ] **Step 4:** `go test ./internal/ownerlines ./internal/watchmanact ./internal/prompts -run 'Set|Unread|Review|Watchman'` red, implement, green. Commit `feat(watchman): the review before a merge reads every session it covers`.

### Task 13: The merge step

**Depends on:** Task 12

**Files:** create `internal/watchmanact/merge_owner_lines.go` and its test; modify `merge.go` (`handleMerge`, `mergeIntoUmbrella`, `callMerge`, `waitFix`), `merge_owner.go` (`leftToOwner`, `mergeStillOurs`, `fixStillOurs`, `tellOwnerMerges`, `stopForOwner`), `internal/db/watchman_owner_merge.go` (`OwnerMergeCard.Reason string` `json:"reason,omitempty"`; constant `OwnerMergeWrote = "owner_wrote"`).

**Interfaces — produces:** `func (j *job) ownerWrote(ctx context.Context) (wrote bool, err error)`, read at each place of Part 4's table "How the branch lands", the agent's own merge excepted. `leftToOwner` is true when the setting says so **or** the card's reason is `owner_wrote`; the reason is written only when the setting alone would leave the merge to Watchman, and stays for this approval.

**Notes:** `fixStillOurs` and `mergeStillOurs` run right before typing or starting: a failed read there drops the line (`fixDropped`) and the next pass starts over. A conflict or CI fix request does not ask `ownerWrote`. The check never runs inside a transaction.

- [ ] **Step 1:** Tests, one per row: *…between the approval and the merge call*, *…before the agent is asked*, *…after that request was typed*, *The owner merges after such a stop*, *A session joins the goal…*, *A session cannot be read before the merge*, *…an inner goal*; a gone conversation found first here parks at once, also when the owner has written in the session since; a CI fix request is still sent after a line; the setting changed to "Watchman merges" does not take a stopped merge back; a new approved round merges.
- [ ] **Step 2:** `go test ./internal/watchmanact -run 'Merge|Fix'` red, implement, green. All of `merge_owner_test.go` passes unchanged.
- [ ] **Step 3:** Commit `feat(watchman): an owner's line after the review stops the merge`.

### Task 14: The agent's own merge

**Depends on:** Task 13

**Files:** modify `internal/watchmanact/twin_guard_merge.go`, `internal/db/watchman_guard.go` (`TakeMergeGuardPass`, new `WithdrawMergePass`), `cmd/workbench_watchman_guard.go:640`; tests `twin_guard_merge_test.go`, `cmd/watchman_guard_merge_test.go`.

**Interfaces — produces:**
- `func (r *Reader) SinceMergeMoment(ctx context.Context, p Place, runner int64) (wrote bool, err error)` in `mergeset.go` — counted from the latest of Part 4's four moments
- `func (db *DB) WithdrawMergePass(itemID int64, reason string, now time.Time) (bool, error)` — the pass becomes the owner's stop
- `watchmanGuardDeps.ownerWrote func(ctx context.Context, sessionID int64, pr db.GuardPR) (bool, error)`

**Notes:** the hook reads before `TakeMergeGuardPass`, with its own limit of 1 s for the whole set, inside the hook's 5 s. The running agent's transcript has just changed, so each read parses the bytes after the saved cursor (P4), at most about 1 MB a session by `SaveDue`. A session with no save yet can exceed the limit: the agent is refused with “try again in a minute”, and the daemon's pass saves it meanwhile. A pass the owner gave is taken without the read.

- [ ] **Step 1:** Tests: the three rows *The agent runs `gh pr merge` itself…*, *…gave that pass…*, *The lines cannot be read for that merge*; a 200 MB transcript with a saved cursor near its end: only the tail is read, and the pass is given; the same with no save: refused, and given after one `SaveDue`; a gone conversation → the owner's stop, also when the owner has written in the session since; a sub-session covered through its parent only → today's stop.
- [ ] **Step 2:** `go test ./internal/watchmanact -run GuardMerge` and `go test ./cmd -run 'GuardMerge|WATCHMAN'` red, implement, green. Commit `feat(watchman): no merge pass after the owner wrote`.

### Task 15: The merge card's reason on both apps

**Depends on:** Task 13

**Files:** modify `WatchtowerCore/Models/WatchmanOwnerMerge.swift`, `WatchtowerCore/Models/OrchestratorMergeCardText.swift`, the interface type of the merge card (`internal/tower/api`, then `make gen-interface`), `WatchtowerMobile/…/Watchman/WatchmanMergeCardView.swift`; tests `Tests/Core/WatchmanJournalQueriesTests+Merges.swift`, `WorkbenchSessionsMergeCardsTests`, `internal/hub/slices/sources/orchestrator_test.go`.

- [ ] **Step 1:** Tests on both apps: `owner_wrote` with a PR → `PR #12 is approved and green. You wrote after the review, so merging into main is yours.`; with a task → `Task Inbox cleanup is approved. You wrote after the review, so merging it into feature/quiet-start is yours:`; no CI keeps `(this repo has no CI)`; no reason and an unknown one → today's text; "Not in … yet" and "Checking…" unchanged; the buttons are today's. Go: the reason reaches the record.
- [ ] **Step 2:** Red, implement, green: `make test-swift FILTER=WatchmanJournalQueriesTests`, `make mobile-test MOBILE_FILTER=WorkbenchSessionsMergeCardsTests`, `make gen-interface-check`. Shots against 4a, 4b, and on both apps against 3d: the Waiting for you card with the reasons `could not read what you wrote in this session` and `the conversation of “<title>” is gone; check that you did not ask to wait`, the long one wrapping and not cut.
- [ ] **Step 3:** Commit `feat(watchman): the merge card says the owner's line stopped it`.

### Task 16: The check-in

**Depends on:** Task 9

**Files:** modify `internal/watchmangoal/digest_data.go`, `cmd/watchman_checkin_digest.go:117`, the check-in turn's composer and prompt, `internal/orchestrator/checkin_gate.go`; tests `digest_data_test.go`, `checkin_gate_test.go`.

**Interfaces — produces:**
- `CheckinDigestData(…, lines func(ctx context.Context, sessionID int64) (ownerlines.Read, error))`; each session gets `owner_lines` or `owner_lines_unread: true`
- `CheckinGate(a Access, d *db.DB, conversationID int64, turnID string, owner CheckinOwner)` with `type CheckinOwner struct { Since time.Time; Wrote func(ctx context.Context, sessionID int64, since time.Time) (bool, error) }`

**Notes:** six tools are refused: `message_session`, `watchman_agent_line`, `answer_ask`, `restart_session`, `stop_session`, `close_session`. `answer_ask` is judged by its ask's session. A new owner's line changes the digest, so the slot is not quiet. `Since` is the digest's read time, kept with the turn, so a second MCP child of the turn has it too. `CheckinActs` does not change.

- [ ] **Step 1:** Tests: both refusals for each of the six tools; a second session unaffected; a refused call leaves the budget as it was; the digest's hash changes with a new line and not with an unchanged one; the closing session's read failure refuses, others go on.
- [ ] **Step 2:** `go test ./internal/watchmangoal ./internal/orchestrator` and `go test ./cmd -run 'Checkin|WATCHMAN|WatchmanTurn'` red, implement, green. Commit `feat(watchman): a check-in knows what the owner wrote`.

### Task 17: Docs, guide, contracts

**Depends on:** Tasks 1–16

**Files:** `docs/features/watchman.md`, `workbench.md`, `mobile-companion.md`, `go-hub.md` (the `watchman_session` record: `umbrella_session_id`, `waits_for_owner`), `docs/features/README.md`; `docs/inventory/watchman.md` (additive notes to WATCHMAN-01, 04, 10 and its Changelog), `docs/inventory/workbench.md` (PROJ-11); `docs/guide/features/watchman-view.md`, `iphone-watchman.md`, `workbench/sessions.md` (by `docs/guide/WRITING.md`).

- [ ] **Step 1:** Write them from the tasks' done comments. The guide says: how to enter a sub-session, that a line there goes straight to the agent, that any line after the review leaves the merge to the owner, and where Take back is.
- [ ] **Step 2:** `go test ./docs/guide/...`, `scripts/leak-check.sh origin/main..HEAD`. Commit `docs: Watchman sub-sessions`.

### Task 18: Gate, review, PR

**Depends on:** Task 17. Done by the controller.

- [ ] **Step 1:** Merge fresh `origin/main` into the umbrella; renumber the migration if its number was taken.
- [ ] **Step 2:** `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `go test ./cmd/... -timeout 20m`, and the other CI jobs by their own commands. Logs to files, exit codes checked.
- [ ] **Step 3:** `debate-review` over the whole branch; fix until it converges.
- [ ] **Step 4:** File a `check` ask with the manual steps: a goal with two sub-sessions on the Mac and the phone; write in one; a line after the review; take back.
- [ ] **Step 5:** PR into main. Merge only with the owner's OK in the terminal. Then the board, the worktrees.

## Spec coverage

| Spec | Tasks |
|---|---|
| Part 1 | 1, 2, 3, 6, 7 |
| Part 2 | 1, 4, 6 |
| Part 3 | 5, 7 |
| Part 4: lines, saved lines | 8, 9 |
| Part 4: the twin | 10, 11 |
| Part 4: the merge, the card | 12, 13, 14, 15 |
| Part 4: the check-in | 16 |
| Contracts, docs | 10, 17 |
