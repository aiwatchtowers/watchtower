# Watchman live hand-over Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** After a hand-over, Watchman's panel and chat show the agent's work, and Watchman writes lines into the goal's chat when something happens.

**Architecture:** The hand-over puts the agent's targets under the goal's target and tells the session; `create_targets` nests new targets of a handed-over session. A minute pass in the daemon's check-in loop derives chat lines (command counts, task status changes, stopped sessions) from rows that already exist and inserts them as Watchman notes with idempotent keys. No migration, no model turn, no push, no new control.

**Tech Stack:** Go (`internal/watchmangoal`, `internal/db`, `internal/tools`, `internal/daemon`, `internal/hub`, `cmd`), one Swift test (`WatchtowerDesktop/Tests/Core`).

**Spec:** `docs/superpowers/specs/2026-12-29-watchman-live-handover-design.md` (approved in ask #3372). Section numbers below (1.1 … 2.3c, Part 3) are the spec's.

## Global Constraints

- No schema change. No new setting. No change to `decisionLine`, to the check-in's prompt, digest, tools or push.
- No line ever carries a guard item's command, path or tool argument (spec D5). Text that comes from a row — a target's title, a session's title, the first line of `finish_summary`, `agent_error` — goes through the clip decision lines already use (`oneLine` in `internal/watchmanact/judge.go`: `watchman.Redact`, then one line, then `watchman.Clip`), with the decision line's limit of 600 characters. Nothing new is invented: no other limit, no Markdown escaping. Task 4 exports it as `watchman.OneLine`. `finish_summary` is the agent's own summary for the owner and the session card already shows it; past the redaction it is not filtered.
- **Plan decision P1 (recorded with `record_decision`, not in the spec):** the minute pass's lines are written while background AI is paused too. They use no model and send nothing off the Mac; the consent gate (BGAI-01) covers model calls. Reports and the judge stay behind the gate.
- Every new step runs only for a goal that is armed and not reached (WATCHMAN-04). No WATCHMAN guard test is relaxed, renamed or split; `TestChatMessageInserts_AllLink` and the LIVE-01 list get new rows, never a looser assertion.
- Write transactions are short: reads and text building happen before the write transaction; a transaction that only reads uses `BeginTx(ctx, &sql.TxOptions{ReadOnly: true})`.
- Tests use a test clock and `testdata`/`os.Getwd()`; no wall-clock waits, no `runtime.Caller`.
- Each task runs only its own packages' tests (`go test ./internal/<pkg>` with `-run`), plus `make lint-diff`. The full gate runs once, before the merge into the umbrella.
- Public repo hygiene: neutral sample data only (`acme`, `example.com`, small ids).
- Exact copy (English, fixed by the spec):
  - brief line: `The owner handed this session to Watchman with goal #G; asks are answered by his twin; do not wait, keep working. Create this goal's tasks under #G.`
  - session message: the brief line + ` Break the goal into tasks under #G (create_targets) and set their statuses as you work.`
  - nesting result: `nested under goal #G; a target that is not part of this goal: update_target with parent_id 0`
  - outside-goal warning: `this session is handed to Watchman with goal #G; target #T is outside it, so Watchman's view will not show this work — move #T under #G (update_target parent_id) if it belongs to the goal`
  - hand-over line: `**Handed over** · <session title> · N criteria`
  - command line: `**Commands** · 3 allowed once · 1 sent back to rewrite · 1 refused (Bash · system_files) · 1 left for you (Bash · key_files)`
  - status lines: `**In progress** · #N <title>`, `**In review** · …`, `**Done** · …`, `**Blocked** · …`, `**Dismissed** · …`, `**Back to to-do** · …`, `**New task** · #N <title>`; suffix ` · automatic` for `actor = 'system'`
  - session lines: `**Session finished** · <title> · <first line of finish_summary>`, `**Session stopped with an error** · <title> · <agent_error>`, `**Session is waiting** · <title>`
- Keys: `watchman:handover:<armed_at ns>`, `watchman:guard:<highest item id>`, `watchman:status:<history id>`, `watchman:session:<id>:finished|failed|waiting:<stamp>`.

## Review Focus

1. A target title or session title with Markdown or a newline in a chat line → one line, clipped like a decision line's question (`oneLine`), never broken formatting. Tests in Task 6 (`TestFeed_TitlesAreOneLine`) and Task 7 (`TestFeed_SessionTextIsOneClippedLine`).
2. A goal whose chat conversation does not exist yet (nobody opened it) → `ConversationFor` creates it and the line lands; no error, no skipped goal. Test in Task 4 (`TestHandOver_LineCreatesTheChat`).
3. A session under the goal that is being deleted (PROJ-17, `db.NotDeletingSQL`) → no session line, no command counts from it. Test in Task 7 (`TestFeed_DeletingSessionIsSkipped`).
4. A workbench with many goals and nothing new → the minute pass opens no write transaction. Test in Task 6 (`TestWriteFeed_NothingNewWritesNothing`: `WriteFeed` takes its write step as an unexported function value; the test passes a counting one and asserts zero calls).
5. A hand-over repeated for an armed session (the sheet's Save on an armed session) → no second "Handed over" line, no second message, nothing adopted again. Test in Task 4 (`TestHandOver_RepeatAddsNothing`).

---

### Task 1: The hand-over adopts the session's own targets (spec 1.1)

**Weight:** hard. **Depends on:** none.

**Files:**
- Modify: `internal/watchmangoal/handover.go` (`handOverTarget`)
- Modify: `internal/db/session_report.go` (adoption query). `internal/tools/workbench_targets.go` is **not** touched here: Task 2 owns `insertTargetItems`.
- Test: `internal/watchmangoal/handover_test.go`, `internal/db/session_report_test.go`, `internal/tools/workbench_targets_test.go`

**Interfaces:**
- Produces: `func SessionAdoptableTargetsTx(tx *sql.Tx, sessionID, workbenchID int64) ([]int64, error)` in `internal/db/session_report.go` — top-level, open targets of the workbench that this session wrote a status to and whose whole subtree has no goal, no other bound session and no other session's status, ordered by id.
- Produces: `HandOverResult.Adopted []int64`.
- Consumes: the board's parent move with progress roll-up (find the Tx function `update_target`'s `parent_id` path calls in `internal/db/workbench_targets*.go`; use it, do not write `UPDATE targets SET parent_id` by hand).

- [ ] **Step 1: Failing tests for the query** — `TestSessionAdoptableTargets` (table test): returns a target with this session's `status_at` link; skips a link with `status_at IS NULL`, status `done`/`dismissed`, `parent_id` set, a target with a `watchman_goals` row, a target with a goal on a descendant, another workbench's target, a target another session has a `status_at` link to, a target another session's `terminal_sessions.target_id` names.
- [ ] **Step 2:** Run `go test ./internal/db -run TestSessionAdoptableTargets` — FAIL (undefined).
- [ ] **Step 3:** Implement `SessionAdoptableTargetsTx`.
- [ ] **Step 4: Pin the creation link** — `TestCreateTargets_LinksTheSessionWithStatus`: `create_targets` called from a session leaves a `terminal_session_targets` row with `status_at` set for each new target. The tool already does this after the insert (`linkSession(…, true, ids...)` in `NewCreateTargets`), so the test passes as written; it is a pin, no production change.
- [ ] **Step 5:** If Step 4's test fails, stop and report to the controller (the link's fix then goes into Task 2, which owns the function).
- [ ] **Step 6: Failing tests for the hand-over** — `TestHandOver_AdoptsTheSessionsTargets` (one and several; `res.Adopted` lists them; each now has `parent_id` = `res.TargetID`; the goal target's progress rolled up), `TestHandOver_BoundSessionAdoptsNothing`, `TestHandOver_AdoptionFailureWritesNothing` (make the move fail, e.g. a target deleted through a second connection is not possible inside one tx — use a trigger created in the test that aborts updates of `targets.parent_id`; assert no `watchman_goals`, no `watchman_arming`, no new target), `TestTakeBack_LeavesAdoptedTargets`.
- [ ] **Step 7:** In `handOverTarget`, after `SetSessionTargetTx`, call `SessionAdoptableTargetsTx` and move each id under the new target; return the ids (extend the function's results, set `res.Adopted` in `HandOver`).
- [ ] **Step 8:** Run `go test ./internal/watchmangoal ./internal/db -run 'HandOver|TakeBack|Adoptable' ` and `go test ./internal/tools -run TestCreateTargets` — PASS. `make lint-diff`.
- [ ] **Step 9:** Commit `feat(watchman): the hand-over adopts the session's own targets (#3907)`.

### Task 2: New targets of a handed-over session nest under the goal; a binding outside the goal is told (spec 1.2, 1.3)

**Weight:** hard. **Depends on:** none.

**Files:**
- Modify: `internal/tools/workbench_targets.go` (`insertTargetItems` and its caller's result), `internal/tools/workbench_session_target.go`
- Create: `internal/tools/workbench_watchman_goal.go`
- Test: `internal/tools/workbench_targets_test.go`, `internal/tools/workbench_session_target_test.go`

**Interfaces:**
- Produces (package-private, `workbench_watchman_goal.go`): `func sessionGoal(ctx context.Context, q db.Querier, sessionID int64) (bound, goal int64, err error)` — the session's bound target and the goal covering it, both 0 unless the session is armed (`db.WatchmanSessionArmings`) and `db.WatchmanGoalFor(bound) != 0`.

- [ ] **Step 1: Failing tests** — `TestCreateTargets_ArmedSessionNestsUnderGoal`: an armed session bound to goal target G creates two items without a parent → both have `parent_id` = the bound target; result text contains `nested under goal #G; a target that is not part of this goal: update_target with parent_id 0` once. Table cases: explicit `parent_id` kept; `parent_key` child kept under its batch parent while the batch parent is nested; not armed → top level, no line; armed with no goal → top level; session with no target → top level; a Take back committed before the call → top level. `TestCreateTargets_ArmingReadFailureWritesNothing`: a failing arming read (drop `watchman_arming` in the test) fails the call and creates no target.
- [ ] **Step 2:** Run `go test ./internal/tools -run TestCreateTargets` — FAIL.
- [ ] **Step 3:** Implement `sessionGoal`; change the signature to `insertTargetItems(d *db.DB, store workbenchfiles.Store, workbenchID int64, session sql.NullInt64, items []newTargetItem, folders []sql.NullInt64) (created []createdTarget, nestedUnder int64, err error)` (`session` from `terminalSessionOf`, invalid = no session = no nesting); call `sessionGoal` inside the `WithTx` (pass `tx`), set `ParentID` on inputs that have neither a parent id nor a batch parent; `nestedUnder` is the goal when anything was nested, and the tool's result then adds the line. This task is the only one that changes this function.
- [ ] **Step 4: Failing tests** — `TestSetSessionTarget_WarnsOutsideTheGoal`: armed session bound under G rebinding to a target G does not cover, and to 0 → the call succeeds and its result contains the warning text with G and T; under G, not armed, armed without a goal → no warning. `TestSetSessionTarget_WarningReadFailureKeepsTheResult`.
- [ ] **Step 5:** In `set_session_target`'s `Execute`: read `sessionGoal` before the write; after the write, when the old goal ≠ 0 and `db.WatchmanGoalFor(new) != old goal`, add the warning to the result; a failed read logs and returns the plain result.
- [ ] **Step 6:** Run `go test ./internal/tools -run 'TestCreateTargets|TestSetSessionTarget'` — PASS. `make lint-diff`.
- [ ] **Step 7:** Commit `feat(watchman): a handed-over session's new targets nest under its goal (#3907)`.

### Task 3: The brief names the goal (spec 1.4)

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Modify: `cmd/workbench_brief.go` (`briefWatchmanLineText`, `briefWatchmanLine`)
- Test: `cmd/workbench_brief_launch_test.go`

**Interfaces:**
- Produces: `func briefWatchmanLineText(goal int64) string` — goal 0 gives today's line unchanged; otherwise the Global Constraints' brief line with `#<goal>`.

- [ ] **Step 1: Failing tests** — armed session whose target a goal covers → the new line with the goal's id; armed with no goal → today's line byte for byte; a failing goal read → today's line and the brief still prints. Update the existing armed-with-goal expectation.
- [ ] **Step 2:** Run `go test ./cmd -run 'Brief.*Watchman'` — FAIL.
- [ ] **Step 3:** Implement: `briefWatchmanLine` reads `db.WatchmanGoalFor` for the session's target; an error logs and uses 0.
- [ ] **Step 4:** Run the same command — PASS. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): the brief names the session's goal (#3907)`.

### Task 4: Note rows, the hand-over line and the message to the session (spec Part 2 intro, 2.1, 1.5)

**Weight:** hard. **Depends on:** Task 1 (same function).

**Files:**
- Create: `internal/db/watchman_chat_note.go`
- Modify: `internal/watchmanact/goal_reached.go` (drop `insertChatNote`, call the moved one), `internal/watchmanact/decision_line.go` (call site only), `internal/watchmangoal/handover.go`, `internal/db/chat_inserts_scan_test.go` (allow-list entry renamed to the new path)
- Test: `internal/watchmangoal/handover_test.go`, `internal/db/watchman_chat_note_test.go`, `WatchtowerDesktop/Tests/Core/…` (beside the existing `WatchmanChatMark` tests), `internal/hub/slices/sources/tune_feed_test.go`

**Interfaces:**
- Produces: `func InsertWatchmanChatNoteTx(tx *sql.Tx, conv int64, text, key string) (inserted bool, err error)` in `internal/db/watchman_chat_note.go` — the body of today's `insertChatNote` (insert `ON CONFLICT DO NOTHING`, link under the chat's leaf only when a row was written). Tasks 6 and 7 use it.
- Produces: `func WatchmanHandoverChatKey(armedAt time.Time) string` → `watchman:handover:<UnixNano>`.
- Produces: `HandOverResult.New bool` — this call handed the session over: its arming row was inserted (`ArmingInserted`) **and** the session was not covered by an armed target before the call (the `covered` value `HandOver` already computes; a session under a target Watchman already has is covered). The line and the message go only when `New`.
- Produces: `HandOverResult.Told bool` (the message was queued).
- Produces: `func OneLine(s string, limit int) string` in `internal/watchman/redact.go` — today's `watchmanact.oneLine` moved and exported (redacted, one line, clipped); `watchmanact` calls it. Produces `func noteText(s string) string` in `internal/watchmangoal` = `watchman.OneLine(s, 600)`; the hand-over line and Tasks 6 and 7 use it. (`internal/db` cannot import `internal/watchman`: the import goes the other way.)
- Consumes: `watchmangoal.ConversationFor(tx, goal)`, `db.InsertSessionMessage`, `HandOverResult.ArmingInserted`, `res.ArmedAt`.

- [ ] **Step 1: Feed tests first** — Swift: `WatchmanChatMark(clientKey:)` gives `.note` for `watchman:handover:1`, `watchman:guard:5`, `watchman:status:9`, `watchman:session:3:waiting:x`. Go: find how `tune_feed.go` (the phone's feed) classifies a `watchman:` row; add `TestTuneFeed_UnknownWatchmanKeyIsAPlainNote` asserting such a row is in the feed as a system note with no decision id. Run `make test-swift FILTER=<the mark's test class>` and `go test ./internal/hub/slices/sources -run TestTuneFeed_UnknownWatchmanKey`. If either fails, fix the classifier to the Mac's rule (unknown key → plain note) in this task.
- [ ] **Step 2: Move the writer** — failing test `TestInsertWatchmanChatNoteTx` (first call inserts and becomes the leaf; second call with the same key inserts nothing and moves no leaf). Implement by moving the body; update both callers; rename the allow-list entry in `chat_inserts_scan_test.go`. Run `go test ./internal/db -run 'TestInsertWatchmanChatNoteTx|TestChatMessageInserts' ./internal/watchmanact` — PASS.
- [ ] **Step 3: Failing hand-over tests** — `TestHandOver_WritesTheHandedOverLine` (one assistant row in the goal's chat with key `WatchmanHandoverChatKey(res.ArmedAt)` and text `**Handed over** · <title> · 2 criteria`), `TestHandOver_LineCreatesTheChat` (no conversation before), `TestHandOver_RepeatAddsNothing` (second `HandOver` for the armed session: one line, one message, nothing adopted), `TestUndoTakeBack_AddsNoLineAndNoMessage`, `TestHandOver_UnderAnArmedTargetAddsNoLineAndNoMessage` (the session's target sits under a target armed by scope `target`; the session gets its own arming row, `res.ArmingInserted` is true, `res.New` is false, the chat has no hand-over line, `session_messages` has no row), `TestHandOver_QueuesTheMessage` (one `session_messages` row: `to_session_id` = the session, kind `message`, `from_session_id` NULL, `goal_target_id` = G, `goal_armed` true, text = Global Constraints' message), `TestHandOver_MessageFailureLeavesTheHandOver` (make the insert fail — drop `session_messages` in the test; the hand-over returns no error, `res.Told` is false).
- [ ] **Step 4:** In `HandOver`'s transaction set `res.New = res.ArmingInserted && !covered`; when `res.New`, insert the line through `ConversationFor` + `InsertWatchmanChatNoteTx`, the title through `noteText` (move `oneLine` with its tests; add `TestHandOver_LineRedactsTheTitle`: a session title holding a token the redactor knows, in the form `internal/watchman`'s own redaction tests use, is not in the line). After the transaction returns without error and `res.New`: `InsertSessionMessage`; an error is logged, `res.Told` stays false.
- [ ] **Step 5:** Run `go test ./internal/watchmangoal -run 'HandOver|UndoTakeBack'` — PASS. `make lint-diff`.
- [ ] **Step 6:** Commit `feat(watchman): a line and a message at the hand-over (#3907)`.

### Task 5: The first report comes 5 minutes after the hand-over (spec 2.2)

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Modify: `internal/db/watchman_checkin.go` (`claimWatchmanCheckin`, the new-hand-over branch)
- Test: `internal/db/watchman_checkin_test.go`, and the assertions "first due = now + interval" in `internal/daemon/watchman_checkin_test.go`, `cmd/watchman_checkin_test.go`

**Interfaces:**
- Produces: `const watchmanFirstCheckin = 5 * time.Minute`.

- [ ] **Step 1: Failing tests** — `TestWatchmanCheckin_FirstDueFiveMinutes` (2 h interval → `checkin_due_at` = now + 5 min after the first pass), `TestWatchmanCheckin_SecondDueIsTheInterval` (after `FinishWatchmanCheckin` the due time is completion + 2 h), `TestWatchmanCheckin_OffSchedulesNothing` (still NULL). Update the existing first-due expectations.
- [ ] **Step 2:** Run `go test ./internal/db -run TestWatchmanCheckin` — FAIL.
- [ ] **Step 3:** In the branch `!g.armedAt.Valid || g.armedAt.String != key` use `now.Add(min(watchmanFirstCheckin, interval))` when `interval > 0`. Touch nothing else.
- [ ] **Step 4:** Run `go test ./internal/db -run TestWatchmanCheckin`, `go test ./internal/daemon -run Checkin`, `go test ./cmd -run WatchmanCheckin` — PASS. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): the first progress report comes 5 minutes after the hand-over (#3907)`.

### Task 6: The minute pass — command counts and status lines (spec 2.3 a, b)

**Weight:** hard. **Depends on:** Task 4.

**Files:**
- Create: `internal/db/watchman_feed.go`, `internal/watchmangoal/feed.go`
- Modify: `internal/daemon/watchman_checkin.go` (`CheckinDeps`, `phaseWatchmanCheckin`), the place that calls `SetWatchmanCheckin` (wire `Feed`), `internal/db/live01_test.go` (rows for the new `chat_messages` reads), `internal/db/chat_inserts_scan_test.go` if the scan sees a new insert site
- Test: `internal/db/watchman_feed_test.go`, `internal/watchmangoal/feed_test.go`, `internal/daemon/watchman_checkin_test.go`, `internal/watchmanact/twin_test.go` (a case added to `TestWATCHMAN04_NothingActsOnUnarmedSession`; no assertion changed)

**Interfaces:**
- Produces (`internal/db/watchman_feed.go`):
  ```go
  type WatchmanFeedLine struct{ Key, Text string }
  type WatchmanFeedGoal struct {
      Goal        int64             // the goal's target
      GuardCursor int64             // highest item id a guard line covers; 0 = none
      Lines       []WatchmanFeedLine // oldest first; at most one guard line
  }
  // WatchmanFeed reads, in a read-only transaction, the lines every armed,
  // not reached goal lacks. Goals with nothing new are left out.
  // clip is applied to every text taken from a row (title, summary, error).
  func (db *DB) WatchmanFeed(ctx context.Context, now time.Time, clip func(string) string) ([]WatchmanFeedGoal, error)
  // WatchmanFeedStillValidTx: the goal is still armed and not reached, and
  // its guard cursor is still cursor.
  func WatchmanFeedStillValidTx(ctx context.Context, tx *sql.Tx, goal, cursor int64) (armed, cursorHolds bool, err error)
  ```
  Task 7 adds session lines inside `WatchmanFeed` (a third reader function in the same file).
- Produces (`internal/watchmangoal/feed.go`): `func WriteFeed(ctx context.Context, d *db.DB, now time.Time) (written int, err error)` — `d.WatchmanFeed(ctx, now, noteText)`, then per goal one `WithTx`: `WatchmanFeedStillValidTx` (not armed → nothing; cursor moved → drop the guard line, keep the rest), `ConversationFor`, `db.InsertWatchmanChatNoteTx` per line.
- Produces: `CheckinDeps.Feed func(ctx context.Context, now time.Time) (int, error)`; `phaseWatchmanCheckin` calls it first, before the background-AI gate (plan decision P1 in Global Constraints), and logs its error.
- Consumes: `db.InsertWatchmanChatNoteTx` (Task 4); the guard verdict wording in `internal/db/watchman_guard.go` (the SQL `CASE` that gives `Command allowed once` / `Command sent back to rewrite` / `Command refused`; a parked guard item is "left for you") — reuse it, do not write a second mapping; the hand-over time of a goal (`watchmanCheckinHandover`); the goal's session scope the check-in digest uses (`SessionInGoalScope`'s SQL).

- [ ] **Step 1: Failing tests for the readers** (`internal/db/watchman_feed_test.go`, a fixed `now`):
  - `TestFeed_CommandCounts`: 3 allowed, 1 rewrite, 1 refused (Bash, `system_files`), 1 parked (Bash, `key_files`) → one line, exactly the Global Constraints' example, key `watchman:guard:<max id>`.
  - `TestFeed_CommandLineNamesAtMostThree`: 5 refused → three `tool · rule` pairs then `+2 more`.
  - `TestFeed_CommandLineHoldsNoCommand`: no substring of any item's command or input in the text.
  - `TestFeed_CommandCursor`: with a note keyed `watchman:guard:10` in the chat only items with id > 10 count; none → no line.
  - `TestFeed_CommandsOfOtherSessionsDoNotCount`.
  - `TestFeed_OnlyTheTwinsDecisionsCount`: a guard item the owner decided himself (find how `watchman_items` tells the twin's answer from the owner's — the column `watchman progress`'s decisions count reads) is in no count; a parked item counts once, as `left for you`, and the owner's later answer to it adds nothing; an open item is in no count.
  - `TestFeed_SentBackPromptCounts`: a `permission` item with `db.WatchmanSentBack` true counts as `sent back to rewrite` (the same set `WatchmanShownChoiceSQL` covers); an item with `error != ''` (`Command not checked`) counts as `left for you`.
  - `TestFeed_StatusLines`: each `to_status` gives its text; `from_status IS NULL` gives `**New task**`; `actor = 'system'` ends with ` · automatic` and the text does not contain `Watchman`; key `watchman:status:<history id>`.
  - `TestFeed_StatusSkips`: `actor = 'owner'`; `changed_at` before the hand-over; the goal's own target; a target with sub-targets; a target outside the goal; a target under another goal (nearest goal wins); a row that already has its note.
  - `TestFeed_StatusCap`: 25 changes → 20 oldest; after their notes exist → 5.
  - `TestFeed_UndoneChangeGivesASecondLine`.
  - `TestFeed_TitlesAreOneLine`: with `clip` = a function that wraps its input in `‹›`, every title in every line is wrapped (so no row text skips the clip); `internal/watchmangoal/feed_test.go` adds `TestWriteFeed_RedactsRowText`: a target title with a newline and a known-form token gives one line without the token.
  - `TestFeed_UnarmedOrReachedGoalGivesNothing`.
- [ ] **Step 2:** Run `go test ./internal/db -run TestFeed` — FAIL.
- [ ] **Step 3:** Implement `WatchmanFeed` (read-only tx; one reader function per kind; text built in Go) and `WatchmanFeedStillValidTx`. Add the LIVE-01 rows the new `chat_messages` reads need.
- [ ] **Step 4: Failing tests for the writer** (`internal/watchmangoal/feed_test.go`): `TestWriteFeed_WritesAndIsIdempotent` (second call writes 0), `TestWriteFeed_NothingNewWritesNothing` (no write transaction: assert through the package's existing tx/lock-metrics hook, else through a counting wrapper around the write step), `TestWriteFeed_TakeBackBetweenReadAndWrite` (split read and write through an unexported seam: read, take back, write → 0 rows), `TestWriteFeed_CursorMovedDropsTheGuardLine`.
- [ ] **Step 5:** Implement `WriteFeed`.
- [ ] **Step 6: Daemon** — failing test `TestPhaseWatchmanCheckin_RunsTheFeedWithoutConsent` (background AI not allowed → `Feed` still called once, no claim); add the WATCHMAN-04 case (an unarmed session's goal gets no line). Implement the `Feed` field and its wiring.
- [ ] **Step 7:** Run `go test ./internal/db -run 'TestFeed|LIVE01|TestChatMessageInserts'`, `go test ./internal/watchmangoal -run TestWriteFeed`, `go test ./internal/daemon -run Checkin`, `go test ./internal/watchmanact -run TestWATCHMAN04` — PASS. `make lint-diff`.
- [ ] **Step 8:** Commit `feat(watchman): the goal chat gets lines for commands and task statuses (#3907)`.

### Task 7: Session lines (spec 2.3c)

**Weight:** hard. **Depends on:** Task 6.

**Files:**
- Modify: `internal/db/watchman_feed.go`
- Test: `internal/db/watchman_feed_test.go`, `internal/watchmangoal/feed_test.go`

**Interfaces:**
- Consumes: `WatchmanFeed`'s per-goal assembly from Task 6; `terminal_sessions` columns `finished_at`, `finish_summary`, `agent_failed_at`, `agent_error`, `agent_state`, `agent_state_at`, `agent_background`, `agent_background_shells`; `db.NotDeletingSQL`.
- Produces: `const watchmanWaitingAfter = 3 * time.Minute`.

- [ ] **Step 1: Failing tests** — `TestFeed_SessionFinished` (text with the first line of `finish_summary`, key `watchman:session:<id>:finished:<finished_at>`), `TestFeed_SessionFailed`, `TestFeed_SessionTextIsOneClippedLine` (with the wrapping `clip` of Task 6: the first line of `finish_summary` and the whole `agent_error` are wrapped; an empty `finish_summary` or `agent_error` gives the line without the last ` · ` part), and in `internal/watchmangoal/feed_test.go` `TestWriteFeed_RedactsAgentError` (an `agent_error` of 2000 characters with a newline and a known-form token: the chat row is one line, holds no token, the error part is at most 600 characters), `TestFeed_SessionWaiting` (waiting for 3 min → line; 2 min 59 s → none; with `agent_background > 0` or `agent_background_shells > 0` → none; finished → only the finished line), `TestFeed_SessionStateBeforeTheHandOverGivesNothing`, `TestFeed_SameStateAddsNothing` (the note exists), `TestFeed_NewStopAfterResumeGivesANewLine` (a later `agent_state_at`), `TestFeed_DeletingSessionIsSkipped` (also for command counts), `TestFeed_SessionOutsideTheGoalGivesNothing`.
- [ ] **Step 2:** Run `go test ./internal/db -run TestFeed_Session` — FAIL.
- [ ] **Step 3:** Implement the third reader, every row text through `clip`; apply `NotDeletingSQL` to the session scope of all three readers.
- [ ] **Step 4:** Run `go test ./internal/db -run TestFeed` — PASS. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): the goal chat says when a session stopped (#3907)`.

### Task 8: The "now" line (spec Part 3)

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Modify: `cmd/watchman_progress.go` (`sessionActivity`, `sessionCurrentAction`), `internal/watchmangoal/compose_progress.go` (`Activity`, `forPrompt`)
- Test: `cmd/watchman_progress_test.go`, `cmd/ai_query_compose_watchman_test.go`, `internal/watchmangoal/compose_progress_test.go`

**Interfaces:**
- Consumes: `sessionfeed.Live` (`Current`, `Latest`, `TurnActive`).
- The activity's text: an open call → as today; turn active, no open call, a completed call → `last: <summary>`, the summary of `Live.Latest` as the feed gives it (only `Activity.Text` holds it; `watchman progress --json` and the phone get `forPrompt`); turn active, none → `thinking` (as `Tool` too, so a prompt and the phone get it); turn ended → empty. `Detail` stays empty unless a call is open. Produces `Activity.Last bool` (the activity is a completed call, `Tool` holds its name, `Detail` is empty). `Activity.forPrompt()` — the text for the model and, through `ActivityFunc.Redacted()`, for the phone — returns `last: <tool name>` when `Last`, and is unchanged otherwise; neither reader ever gets the summary.

- [ ] **Step 1: Failing tests** — `TestSessionActivity` table: the four states above, the third asserting the full summary (`last: ` + the completed call's summary); `TestWatchmanProgress_PrintsTheLastAction` (the `--json` item `now` is `last: Bash` or `thinking`; the text output has no now line); `TestCompose_LastActionCarriesNoCommand`: a `last:` activity whose completed call was a Bash command gives `last: Bash` in the compose data block and no part of the command; `TestActivity_ForPromptLast` and `TestActivityFunc_RedactedLast` in `internal/watchmangoal` (a `Last` activity whose `Text` holds a command gives exactly `last: Bash` from both).
- [ ] **Step 2:** Run `go test ./cmd -run 'TestSessionActivity|TestCompose_LastAction'` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same command, `go test ./cmd -run WatchmanProgress` and `go test ./internal/watchmangoal -run 'TestActivity'` — PASS. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): a working session always has a now line (#3907)`.

### Task 9: Docs, guide, inventory changelog

**Weight:** mechanical. **Depends on:** Tasks 1–8.

**Files:**
- Modify: `docs/features/watchman.md` (hand-over: adoption, the line, the message; check-in: first run at 5 min; "Writers of the goal chat" table: the hand-over line and the minute pass; the "now" line; v1 limits from the spec), `docs/features/README.md` (Watchman summary: the new keys and `watchmangoal.WriteFeed`), `docs/guide/features/watchman.md` (what the owner sees after a hand-over; adopted targets stay after Take back), `docs/inventory/watchman.md` (Changelog line, additive: WATCHMAN-04 gains the minute pass's lines as something that never runs for a goal that is not armed)

- [ ] **Step 1:** Write the changes; follow `docs/guide/WRITING.md` for the guide page.
- [ ] **Step 2:** Run `go test ./docs/guide` (the 8 KB cap) — PASS.
- [ ] **Step 3:** Commit `docs(watchman): the live hand-over (#3907)`.

---

## Lanes

- Lane A: Task 1 → Task 4 → Task 6 → Task 7.
- Lane B: Task 2.
- Lane C: Task 3 → Task 8.
- Lane D: Task 5.
- Then Task 9 on the umbrella.

Each lane is its own worktree and branch off `feature/watchman-live-handover`; the controller merges a lane after its review. Lane D and Task 6 both touch check-in tests in `internal/daemon`; merge D before Task 6 starts.

## Guard suites every brief names

`go test ./internal/watchmanact -run TestWATCHMAN`, `go test ./internal/db -run 'LIVE01|TestChatMessageInserts|TestSchemaGolden'`, `go test ./cmd -run 'TestWATCHMAN|TestMCP_NoWatchmanSettingsWrite'` — run by the task that touches the matching package.
