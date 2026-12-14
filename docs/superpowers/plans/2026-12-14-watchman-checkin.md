# Watchman check-in Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** While a goal is handed to Watchman, the daemon runs a check-in turn in the goal chat every `checkin_every` (default 2h). The turn reads a digest, acts with the goal chat's tools, writes a short report, and files an owner ask when it needs the owner.

**Architecture:** The schedule lives in five new `watchman_goals` columns. A daemon loop of its own, shaped like the judge loop, claims due slots with compare-and-set and runs `cmd`'s `RunCheckin`. `RunCheckin` spawns `ai query --compose watchman_goal --turn-origin watchman --checkin <slot>`. Compose writes a hidden, keyed trigger row through `beginEmbedded`, and the reply is an ordinary Watchman message. Work alerts push the reply. The Mac and the phone get one settings row.

**Tech Stack:** Go (internal/db, daemon, cmd, chatstore, chatengine, hub), goose SQL migration, SwiftUI (Desktop + Kit + iPhone), tower interface codegen.

**Spec:** `docs/superpowers/specs/2026-12-14-watchman-checkin-design.md` (approved, ask #2604). Mockup: `docs/design/mockups/watchman-checkin/settings-row.md`.

## Global Constraints

- **Base branch:** the local #3014 umbrella `wt/3014-watchman-chat-parity`. The feature branch is `wt/3048-watchman-checkin`, and each lane branches from it. Rebase on the umbrella when #3014 lands a task. The PR into main goes after #3014's.
- **Migration number:** the next free number after #3014's migrations, which is `00238` today. Main and #3014 both have a `00234`, so renumber at rebase time if #3014 renumbers. The spec's "00238" means "the check-in migration".
- **Settings key:** `checkin_every`. Values are `{"off","6h","4h","3h","2h","1h"}`, in that order (rarest first), and the default is `"2h"`.
- **Trigger row:** `client_key = "watchman:checkin:<goal>:<slot RFC3339 UTC>"`, role `user`, text `Плановая проверка`.
- **Origin** `watchman`, purpose `watchman.checkin`, admitted phase `phase:watchman-checkin`, spawn env `WATCHTOWER_AI_ORIGIN=background`.
- **Lease** 15 min, **busy back-off** 5 min, **failures before skip** 3, **loop tick** 60 s.
- **Push key** `checkin-<goal>-<ms>`.
- **Owner-ask fence:** ```` ```owner-ask ```` holding `{"title","question","options":[2–4 labels]}`. Fallback text: `Вопрос: <question> (<opt> / <opt>)`.
- **Tests:** no wall-clock waits. Take `now` as an argument or use `synctest`. A test that spawns a process reaps its process group in `t.Cleanup`.
- **Checks per task:** the task's own packages (`go test ./internal/<pkg>`), `make lint-diff`, and `make lint-swift` for Swift. The full gate runs once, before the PR.
- **Repo is public:** no live ids, names or paths in tests or docs.

## Review Focus

1. **A goal handed back after being taken back**, even within one 60 s pass. Expected: the first report comes one interval after the new handover, never on the old due time. Task 1 keys the schedule to the handover itself. A new column, `checkin_armed_at`, holds the handover the due time belongs to. Its value is the `armed_at` of the target-scope arming row that hands the goal over (the goal's own row or the armed ancestor's). Session rows never count: sessions close and restart all the time in a tree. When the goal is armed only through session rows, the value is the fixed marker `sessions`, and the claim clears `checkin_armed_at` whenever it reads the goal not armed. When the claim reads a different value, it sets `checkin_due_at = now + interval`, stores the new value and resets the failures (`TestClaimWatchmanCheckins_RearmStartsFresh`, `_RearmWithinOnePassStartsFresh`). It works for every arming writer (`UpsertWatchmanArming`, `armWatchman`, `ArmWatchmanSetTx`) without touching them. Arming rows also come and go for single sessions, so a reset at write time would shift the due on every newly armed session; this rule moves it only when a new armed period starts.
2. **An interval changed from 6h to 1h mid-wait.** Expected: the stored due time stands, and the new interval applies from the next finish. The owner does not wait more than one old interval (Task 1, `TestClaimWatchmanCheckins_IntervalChangeAppliesAfterNextFinish`).
3. **A model reply with two `owner-ask` fences, or one inside other text.** Expected: only the last fence counts, and the others stay as text (Task 4, `TestParseOwnerAsk_LastFenceOnly`).
4. **The goal chat deleted while a slot is in flight.** This happens when the goal is reached and its chats are deleted. Expected: the run fails cleanly, and the next claim skips the goal because it is reached. No retry storm (Task 4, `TestRunCheckin_ConversationGoneIsFailure`).
5. **A phone feed page that starts right after a hidden trigger row.** Expected: the reply still renders, and the paging cursors stay unchanged (Task 6, `TestReadTuneFeed_DropsCheckinTrigger` asserts the cursor too).

---

## Board

Each task has a sub-target under #3048: Task N maps to #3060+N (#3061–#3069). The controller moves it to `in_progress` (with the lane branch) at dispatch, to `in_review` when the task review starts, and to `done` after the review passes, with one done comment. A task sent back returns to `in_progress`. #3048 itself follows its children.

## Dependencies and lanes

| Task | Depends on | Lane |
|---|---|---|
| 1 DB state + claim | none | go-a |
| 2 Digest | none | go-b |
| 3 Compose `--checkin` + origin + purpose | Task 2 | go-b |
| 4 `RunCheckin` + owner ask + wiring | Tasks 1, 3, 5 | go-a |
| 5 Daemon loop | Task 1 | go-a |
| 6 Phone feed + push | Task 1 | go-c |
| 7 Settings plumbing (CLI, tower API, hub) | Task 1 | go-c |
| 8 Swift: settings rows + Mac feed hide | Task 7 | swift |
| 9 Docs + guide | Tasks 1–8 | controller |

---

### Task 1: DB state, settings key, claim/finish/defer/fail

**Files:**
- Create: `internal/db/migrations/00238_watchman_checkin.sql`, `internal/db/watchman_checkin.go`, `internal/db/watchman_checkin_test.go`
- Modify: `internal/db/schema.sql` (watchman_goals), `internal/db/watchman_project_settings.go:22-55`, the golden snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (regenerated)

**Interfaces:**
- Produces:
  - `type WatchmanCheckinClaim struct { TargetID, WorkbenchID int64; Slot time.Time; Interval time.Duration; Failures int }`
  - `func (db *DB) ClaimWatchmanCheckins(ctx context.Context, now time.Time) ([]WatchmanCheckinClaim, error)`
  - `func (db *DB) FinishWatchmanCheckin(ctx context.Context, targetID int64, slot, replyAt time.Time, replyID int64) error`: sets `checkin_reply_id`
  - `func (db *DB) DropWatchmanCheckin(ctx context.Context, targetID int64, slot time.Time) error`: the goal was reached or taken back while the slot was in flight; slot NULL, failures 0, due untouched (the claim skips the goal anyway)
  - `func (db *DB) DeferWatchmanCheckin(ctx context.Context, targetID int64, slot, now time.Time) error`: busy, due = now+5m, failures untouched
  - `func (db *DB) FailWatchmanCheckin(ctx context.Context, targetID int64, slot, now time.Time) (skipped bool, err error)`
  - `func SetWatchmanCheckinAskTx(tx *sql.Tx, targetID, askID int64) error`
  - `func WatchmanCheckinInterval(value string) (time.Duration, bool)`: `"off"` → `(0, false)`
  - `const WatchmanCheckinLease = 15 * time.Minute`, `WatchmanCheckinBusyBackoff = 5 * time.Minute`, `WatchmanCheckinMaxFailures = 3`
  - Every write is guarded `WHERE target_id = ? AND checkin_slot = ?`, so a stale writer changes nothing.

- [ ] **Step 1: Write the migration.** Follow the `add-migration` skill. Use plain `ALTER TABLE watchman_goals ADD COLUMN` for `checkin_due_at TEXT`, `checkin_slot TEXT`, `checkin_failures INTEGER NOT NULL DEFAULT 0`, `checkin_at TEXT`, `checkin_ask_id INTEGER`, `checkin_reply_id INTEGER` (the slot's reply, which the push reads) and `checkin_armed_at TEXT` (the armed period the due time belongs to; Review Focus 1). Write a Down migration. Mirror the columns into `schema.sql` with one comment each, worded as in spec §1.
- [ ] **Step 2: Add the settings key.** Add `"checkin_every": {"off","6h","4h","3h","2h","1h"}` to `WatchmanProjectSettingKeys` and `"checkin_every": "2h"` to `watchmanProjectSettingDefault`.
- [ ] **Step 3: Write the failing tests** in `watchman_checkin_test.go`. Use a temp DB, an armed goal (the fixtures `watchman_judge_test.go` uses) and an explicit `now`:
  - `TestClaimWatchmanCheckins_SchedulesNullDue`: a NULL due becomes `now+2h`, and nothing is claimed. At `now+2h` the goal is claimed with `Slot == now+2h`, and its due becomes `now+2h+15m`.
  - `TestClaimWatchmanCheckins_TwoClaimersOneWins`: two handles on one file claim at the same `now`. Exactly one gets the slot.
  - `TestClaimWatchmanCheckins_SkipsReachedAndDisarmed`: neither goal is claimed, and the disarmed goal's due becomes NULL.
  - `TestClaimWatchmanCheckins_RearmStartsFresh`: disarm, a pass, re-arm with an old due. The next pass schedules `now+interval`.
  - `TestClaimWatchmanCheckins_RearmWithinOnePassStartsFresh`: disarm and re-arm with no pass between, with the old due in the past. The next pass claims nothing and schedules `now+interval`.
  - `TestClaimWatchmanCheckins_NewSessionArmKeepsDue`: arming one more session of an armed goal leaves the due as it was.
  - `TestClaimWatchmanCheckins_EarliestSessionClosedKeepsDue`: deleting the oldest session arming row of a goal handed over by its target row leaves the due and `checkin_armed_at` as they were.
  - `TestClaimWatchmanCheckins_RepressHandoverStartsFresh`: `UpsertWatchmanArming` on the goal's target row with a new `armed_at` (the owner pressed Hand over again) schedules `now+interval`.
  - `TestClaimWatchmanCheckins_OffNeverClaims`
  - `TestClaimWatchmanCheckins_AfterPauseOneSlot`: the due is 10h in the past, and one claim returns one slot.
  - `TestClaimWatchmanCheckins_AnsweredAskClaimsEarlyOnce`: an answered `checkin_ask_id` sets `due=now` and `ask_id=NULL`. The second pass claims nothing extra.
  - `TestClaimWatchmanCheckins_AnsweredAskWaitsForSlotInFlight`: with `checkin_slot` set, the ask id stays.
  - `TestClaimWatchmanCheckins_LeaseExpiryReclaimsSameSlot`: claim, no finish, then claim at `+15m`. The slot is the same.
  - `TestClaimWatchmanCheckins_IntervalChangeAppliesAfterNextFinish`
  - `TestWatchmanCheckin_BusyRetriesWithoutCounting`: defer gives due `now+5m`, failures stay 0, and the slot is kept.
  - `TestWatchmanCheckin_ThirdFailureSkipsSlot`: fail ×3 → the third returns `skipped=true`, the slot is NULL, failures are 0 and due is `now+interval`. Reopen the DB between the second and the third fail, so the count is shown to survive a restart.
  - `TestFinishWatchmanCheckin_StaleSlotNoop`: finishing with an old slot changes nothing.
- [ ] **Step 4:** `go test ./internal/db -run 'WatchmanCheckin'` → FAIL (undefined).
- [ ] **Step 5: Implement `internal/db/watchman_checkin.go`.**
  - The claim is one write transaction.
  - First it reads candidate goals (unreached rows of `watchman_goals` joined to their target's workbench).
  - Per goal it reads the handover key: the `armed_at` of the target-scope row among `WatchmanGoalArming`'s rows (the goal's own target), else that of the armed ancestor's target row, else `sessions` when only session rows arm it. Not armed → `checkin_armed_at = NULL`, skip. A value different from `checkin_armed_at` → `due = now+interval`, store it, failures 0. It also checks `WatchmanEffectiveSettings(workbench)["checkin_every"]` (off → skip).
  - Then step 0 (NULL → `now+interval`; answered ask with no slot → `due=now, ask_id=NULL`).
  - Then the compare-and-set `UPDATE … SET checkin_slot = COALESCE(checkin_slot, checkin_due_at), checkin_due_at = ?lease WHERE target_id = ? AND checkin_due_at = ?read`. Count the row as claimed only when `RowsAffected == 1`.
  - Answered means `owner_asks.status` is answered or delivered, with an answered time after `checkin_at`. Use the same status constants the asks package uses.
- [ ] **Step 6:** `go test ./internal/db -run 'WatchmanCheckin|TestSchemaGolden|TestDesktopTestSchema|TestAllTablesExist|TestSchemaDrift' -update`, then again without `-update` → PASS. Also run `go test ./internal/db` and `make lint-diff`.
- [ ] **Step 7: Commit** `feat(watchman): check-in schedule columns and claim (#3048)`.

### Task 2: The digest

**Files:**
- Create: `internal/watchmangoal/checkin.go`, `internal/watchmangoal/checkin_test.go`

**Interfaces:**
- Produces:
  - `type CheckinDigest struct { Since time.Time; Targets []DigestTarget; Sessions []DigestSession; PRs []DigestPR; Asks []DigestAsk; Decisions []string }`
  - `func ReadCheckinDigest(ctx context.Context, d *db.DB, goalID int64, since time.Time, limit int) (CheckinDigest, error)`: one `ReadOnly` transaction
  - `func (c CheckinDigest) Render() string`: plain text with fixed headings: `Targets:`, `Sessions:`, `PRs:`, `Asks:`, `Decisions:`. The line `Ничего не изменилось.` appears when everything is empty.

- [ ] **Step 1: Write the failing tests.**
  - `TestReadCheckinDigest_SinceFilters`: a status change before `since` is absent, and one after is present with old→new.
  - `TestReadCheckinDigest_GoalSubtreeOnly`: a target outside the goal is absent.
  - `TestReadCheckinDigest_AnsweredAskCarriesAnswer`: an answered ask on the goal shows its `answer_text`.
  - `TestReadCheckinDigest_TopN`: 30 changes with `limit 10` give 10 entries plus `… and 20 more`.
  - `TestCheckinDigest_RenderEmpty` gives `Ничего не изменилось.`
- [ ] **Step 2:** `go test ./internal/watchmangoal -run CheckinDigest` → FAIL.
- [ ] **Step 3: Implement.**
  - Get the subtree from the goal's own CTE (the one `WatchmanGoalArming` uses: `watchmanGoalOwnCTE`; export a helper if needed).
  - Status changes come from the target status history. Sessions come from `terminal_sessions` bound to the subtree, with their last activity.
  - PRs come from the subtree targets' `pr` field. Asks come from `owner_asks` with `target_id` in the subtree. Decision lines come from the session decisions or Watchman item notes written since.
- [ ] **Step 4:** `go test ./internal/watchmangoal` → PASS, then `make lint-diff`.
- [ ] **Step 5: Commit** `feat(watchman): check-in digest (#3048)`.

### Task 3: Compose `--checkin`, origin `watchman`, purpose

**Files:**
- Modify: `internal/orchestrator/access.go:119+` (`OriginWatchman`, `ParseAccess`), `cmd/ai.go` (flag `--checkin`, `queryPurposes` += `watchman.checkin`), `cmd/ai_query_compose.go:125-230` (`composeWatchmanGoal`, `checkQueryCompose`), `internal/chatstore/embedded.go` (trigger insert via `beginEmbedded` with a client key), the Watchman goal prompt file (`internal/watchmangoal` prompt; add a check-in section)
- Test: `internal/orchestrator/access_test.go`, `cmd/ai_query_compose_test.go`, `internal/chatstore/embedded_test.go`, `internal/hub/tune_runner_test.go`

**Interfaces:**
- Consumes: `watchmangoal.ReadCheckinDigest`, `CheckinDigest.Render` (Task 2).
- Produces:
  - `const OriginWatchman = "watchman"`
  - The CLI contract: `ai query … --compose watchman_goal --turn-origin watchman --checkin <RFC3339 slot>`. It writes the trigger row (key `watchman:checkin:<goal>:<slot>`) or retries the existing one. The NDJSON v2 events are unchanged; the done event carries the reply id.
  - `func CheckinTriggerKey(goalID int64, slot time.Time) string` in `internal/db` (next to `WatchmanChatKeyPrefix`)

- [ ] **Step 1: Write the failing tests.**
  - `TestParseAccess_WatchmanHasMacGrants`: `ParseAccess("watchman","")` equals `ParseAccess("mac","")` on Grants, and `Origin == "watchman"`.
  - `TestTuneArgv_NeverWatchmanOrigin`: for every `TuneTurn` shape, the argv has no `watchman` after `--turn-origin`.
  - `TestCheckQueryCompose_CheckinFlagNeedsWatchmanOrigin`: a row table where `--checkin` without `--compose watchman_goal` is refused, `--checkin` without `--turn-origin watchman` is refused, and `--turn-origin watchman` without `--checkin` is refused. Add the rows to `TestCheckQueryCompose_WatchmanTurnFlags`; do not weaken the existing rows.
  - `TestWatchmanCompose_CheckinWritesKeyedTriggerOnce`: two runs with the same slot leave one trigger row and two replies under it (the second is a retry). Every row is linked (`parent_id` set per #3014).
  - `TestWatchmanCompose_CheckinTriggerNotInReplay`: the replay of a later owner turn has no `Плановая проверка`.
  - `TestWatchmanCompose_CheckinPromptHasDigest`: the system prompt carries `Render()` output and the check-in rules.
  - `TestLLMUSAGE01_LeavesRecord` still passes with the new purpose.
- [ ] **Step 2:** Run `go test ./internal/orchestrator ./cmd -run 'ParseAccess|CheckQueryCompose|WatchmanCompose'` and `go test ./internal/hub -run TuneArgv` → FAIL.
- [ ] **Step 3: Implement.**
  - **Origin:** `ParseAccess` handles `OriginWatchman` like `mac` for grants and keeps the origin.
  - **Validation:** `checkQueryCompose` gets the three refusals.
  - **Trigger row:** `composeWatchmanGoal` gets `checkinSlot *time.Time`. When set, it calls the new `chatstore` entry that runs `beginEmbedded` with text `Плановая проверка` and the key. If a row with the key exists, it takes the `ownerText == nil` retry path on that row.
  - **Prompt:** add a check-in section with the digest; rule D2 («стоим, потому что X» in one line when nothing moved); "act on what is stuck with your tools, then report what you did"; at most ~8 lines; and the `owner-ask` fence format of spec §5.
  - **Purpose:** add `watchman.checkin` to `queryPurposes`.
- [ ] **Step 4:** Rerun the tests from Step 2, plus `go test ./internal/chatstore ./internal/watchmangoal`, the AGENT-04 guards (`go test ./internal/... -run 'NarrowSurfaces|ChatSurfaces|ChatMessageInserts_AllLink'`) and `make lint-diff` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): check-in compose turn and watchman origin (#3048)`.

### Task 4: `RunCheckin`, the owner ask, daemon wiring

**Files:**
- Create: `cmd/watchman_checkin.go`, `cmd/watchman_checkin_test.go`
- Modify: `internal/daemon/bgai_spawn_test.go` (`bgaiSpawnRoots` += `cmd/watchman_checkin.go` as `spawnBackground`), `cmd/sync.go:1384` (`d.SetWatchmanCheckin(watchmanCheckinDeps(cfg, database))`)

**Interfaces:**
- Consumes: Task 1 functions, the Task 3 CLI contract, Task 5's `daemon.CheckinDeps`.
- Produces:
  - `func runCheckin(ctx context.Context, d *db.DB, spawn checkinSpawner, c db.WatchmanCheckinClaim) (daemon.CheckinOutcome, error)`
  - `type checkinSpawner func(ctx context.Context, argv []string, env []string) (exitCode int, stderr string, err error)`. The real spawner sets its own process group and kills and waits on cancel.
  - `func parseOwnerAsk(text string) (ask ownerAskBlock, rest string, ok bool)`: only the last fence counts.
  - `func fileCheckinAsk(ctx context.Context, d *db.DB, goal int64, replyID int64, ask ownerAskBlock, rest string) error`

- [ ] **Step 1: Write the failing tests.** Use a fake spawner that writes rows the way compose would.
  - `TestRunCheckin_TriggerWithoutReplyRetries`: a trigger row exists without a done reply. The spawn is called once and no second trigger is written.
  - `TestRunCheckin_DoneReplyFinishesWithoutTurn`: the spawner is never called, and the outcome is done.
  - `TestRunCheckin_DoneReplyWithFenceFilesAsk`: a crash after the reply and before the ask leaves a done reply that still holds the fence. The rerun spawns nothing, files the ask once and strips the fence. A third run files nothing more, because the fence is gone.
  - `TestRunCheckin_GoalReachedBeforeSpawnDrops`: the goal is reached (its chats deleted) after the claim. No chat is created and nothing is spawned. The outcome is `CheckinGone`, and the slot is dropped.
  - `TestRunCheckin_BusyIsBusy`: stderr/event `conversation_busy` gives `OutcomeBusy`.
  - `TestRunCheckin_ConversationGoneIsFailure`: the chat is deleted during the turn (compose answers `ErrConversationGone`), so the outcome is failed. The next claim skips the reached goal.
  - `TestRunCheckin_FilesOwnerAsk`: one ask with kind question, origin agent, target = goal and no session. `checkin_ask_id` is set and the reply text has no fence.
  - `TestRunCheckin_FilesOwnerAsk_OpenAskKeepsQuestionAsText`, `_CapKeepsQuestionAsText` (`db.ErrTooManyOpenAsks`), `_MalformedLeftAsIs`
  - `TestParseOwnerAsk_LastFenceOnly`
  - `TestRunCheckin_SpawnSetsBackgroundOrigin`: the env has `WATCHTOWER_AI_ORIGIN=background`, and the argv has `--purpose watchman.checkin` and `--turn-origin watchman`.
- [ ] **Step 2:** `go test ./cmd -run 'RunCheckin|ParseOwnerAsk'` → FAIL.
- [ ] **Step 3: Implement.**
  - **Before the spawn**, run one write transaction. It checks that the goal is still armed and not reached (else `CheckinGone`), and only then creates the goal chat if it is missing (the helper the Mac uses). Because it is one `BEGIN IMMEDIATE` transaction, goal-reached's chat delete runs entirely before or entirely after it, so a deleted chat is never re-created for a reached goal. Then find the trigger row by key and its done reply by `turn_id`.
  - **A done reply** (fresh or found on a rerun) always goes through `fileCheckinAsk`. The ask insert, `checkin_ask_id` and the text rewrite are one transaction, so a rerun after a crash files the ask exactly once.
  - **Spawn argv:** the argv per spec §3.
  - **Map the result:** `conversation_busy` → busy, non-zero exit or error status → failed, done → `fileCheckinAsk` → done.
  - **`fileCheckinAsk`:** one write transaction holding the ask insert (the `fileAutomationAsk` shape with `asks.Validate`), `SetWatchmanCheckinAskTx` and the reply text `UPDATE`. In the open-ask and cap cases it only does the text `UPDATE` with the fallback line.
  - **Wiring:** build `watchmanCheckinDeps` in `cmd/sync.go`.
- [ ] **Step 4:** Run `go test ./cmd -run 'RunCheckin|ParseOwnerAsk|LLMUSAGE01'` and `go test ./internal/daemon -run 'BGAI01'`, then `make lint-diff` → PASS. Kill any stub processes with their process group in `t.Cleanup`.
- [ ] **Step 5: Commit** `feat(watchman): run check-ins and file owner asks (#3048)`.

### Task 5: Daemon loop

**Files:**
- Create: `internal/daemon/watchman_checkin.go`, `internal/daemon/watchman_checkin_test.go`
- Modify: the daemon start/stop where `startWatchmanJudge` is called (start the new loop beside it)

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `type CheckinOutcome int` with `CheckinDone`, `CheckinBusy`, `CheckinFailed` and `CheckinGone`
  - `type CheckinResult struct { Outcome CheckinOutcome; ReplyAt time.Time; ReplyID int64 }`
  - `type CheckinDeps struct { Run func(ctx context.Context, c db.WatchmanCheckinClaim) (CheckinResult, error); Now func() time.Time }`
  - `func (d *Daemon) SetWatchmanCheckin(deps CheckinDeps)`
  - `func (d *Daemon) startWatchmanCheckin(ctx context.Context) (stop func())`

- [ ] **Step 1: Write the failing tests.** Use `synctest` and the judge tests' fixture style.
  - `TestWatchmanCheckin_OwnLoop`: a pass runs without a sync.
  - `TestWatchmanCheckin_StopWaits`
  - `TestWatchmanCheckin_PausedNoClaim`: with consent not allowed, nothing is claimed and the due time is untouched.
  - `TestWatchmanCheckin_ReadsConsentDuringThePass`
  - `TestWatchmanCheckin_OutcomesMapToDB`: done → Finish (with the reply id), busy → Defer, failed → Fail, gone → Drop.
  - `TestWatchmanCheckin_Wired`: without deps the loop does not start.
- [ ] **Step 2:** `go test ./internal/daemon -run WatchmanCheckin` → FAIL.
- [ ] **Step 3: Implement** the loop on the judge's shape: a 60 s ticker; `aiconsent.WithAdmitted(ctx, "phase:watchman-checkin")`; `d.routingJob`; claims run one at a time.
- [ ] **Step 4:** Run `go test ./internal/daemon -run 'WatchmanCheckin|WatchmanJudge|BGAI01|RunSyncInvokesAllTrackedPhases'`, then `make lint-diff` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): check-in daemon loop (#3048)`.

### Task 6: Phone feed hides the trigger; work-alert push

**Files:**
- Modify: `internal/chatengine/tune_feed.go` (path filter), `internal/hub/slices/sources/work_alert.go:278-360` (`checkinGoals` beside `reachedGoals`)
- Test: `internal/chatengine/tune_feed_test.go`, `internal/hub/slices/sources/work_alert_test.go`

**Interfaces:**
- Consumes: the Task 1 columns and `db.CheckinTriggerKey`'s prefix `watchman:checkin:`. If Task 3 has not landed in this lane, define the prefix const here and have Task 3 reuse it.

- [ ] **Step 1: Write the failing tests.**
  - `TestReadTuneFeed_DropsCheckinTrigger`: the path has no user row with that key; the reply is present; the page cursors equal those of the same feed without the filter.
  - `TestWorkAlert_CheckinPushesOnce`: a fresh `checkin_at` gives one candidate with key `checkin-<goal>-<ms>` (ms of `checkin_at`), event `eventSessionStopped`, the goal's session id (as `goalCandidates`), and body = the first non-empty line of the `checkin_reply_id` message, cut to the alert body limit. Two reads give the same key, and an old `checkin_at` (past `WorkAlertLifetime`) gives none.
- [ ] **Step 2:** `go test ./internal/chatengine ./internal/hub/slices/sources -run 'DropsCheckinTrigger|CheckinPushesOnce'` → FAIL.
- [ ] **Step 3: Implement.**
  - **Feed:** filter on output in the path builder (after #3014 task 6 it reads `ChatPathTx`; before it, the linear window). The rule is `role = 'user' AND client_key LIKE 'watchman:checkin:%'`.
  - **Push:** `checkinGoals(ctx, tx, names, shown, now)` mirrors `reachedGoals`. The text comes from `chat_messages` by `watchman_goals.checkin_reply_id`; a missing row (chat deleted) means no alert. Like "Goal reached", it travels as a session stop with the goal's session id. The phone's event list is closed, so a tap opens the goal's session, as the reached alert does. A dedicated event that opens the goal chat is out of scope: it would change the closed event list on both ends.
- [ ] **Step 4:** Run `go test ./internal/chatengine ./internal/hub/...`, then `make lint-diff` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): hide check-in trigger on the phone, push the report (#3048)`.

### Task 7: Settings plumbing (CLI, tower API, hub)

**Files:**
- Modify: `cmd/watchman_settings.go` (+ `_test.go` pinned keys), `internal/tower/api/watchman.go` (`WatchmanSettingsSetRequest`, result), `internal/tower/api/testdata/*WatchmanSettings*`, `internal/hub/actions/handlers/watchman.go`, `internal/hub/slices/sources/watchman_session.go`; regenerate with `make gen-interface`

**Interfaces:**
- Produces: the JSON field `checkin_every` (string, one of the key's values) in `watchman settings get/set --json`, in the tower API request/result, and in the session slice's settings.

- [ ] **Step 1: Write the failing tests.** Add `checkin_every` to `TestWatchmanSettings_JSONKeysPinned`. Add a handler test where setting `"1h"` stores it and `"5h"` is refused with the validation error. Add a slice test showing the effective value (default `2h`). Update the golden testdata.
- [ ] **Step 2:** `go test ./cmd ./internal/hub/... ./internal/tower/... -run 'WatchmanSettings'` → FAIL.
- [ ] **Step 3: Implement.** Thread the field through, and validate with `db.ValidWatchmanProjectSetting`.
- [ ] **Step 4:** Run `make gen-interface`, `make gen-interface-check`, `make interface-test FILTER=GoldenRoundTripTests`, the Go tests above and `make lint-diff` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): checkin_every setting over CLI, tower API and hub (#3048)`.

### Task 8: Swift: settings rows and the Mac feed hide

**Files:**
- Modify: `WatchtowerDesktop/Sources/…/WatchmanProjectSettings.swift`, `WatchmanProjectSettingsSection.swift` (row after "Who merges"), `WatchmanSetupCopy.swift` (copy), `WatchmanGoalPanel.swift:179` (`WatchmanChatMark.checkin`), `WatchmanChatPane.swift` / `WatchmanFeed` (drop `.checkin` rows); Kit `WatchmanSettingsModel.swift` (`setCheckinEvery`); phone `WatchmanSettingsView.swift` (section after WHO MERGES)
- Test: Desktop `WatchmanFeedTests`, `WatchmanProjectSettingsTests`; Kit `WatchmanSettingsModelTests`

**Interfaces:**
- Consumes: Task 7's generated Swift types (`checkinEvery`).
- Copy (verbatim from the mockup): the row title `Progress report`; the caption `While a goal is handed over, Watchman checks the plan and writes a short report in the goal chat.`; the menu `Off · Every hour · Every 2 h · Every 3 h · Every 4 h · Every 6 h`; the phone section label `PROGRESS REPORT`.

- [ ] **Step 1: Write the failing tests.**
  - `WatchmanFeedTests.testCheckinTriggerHidden`: a `watchman:checkin:` user row is not in `messages`, and the reply is.
  - `WatchmanProjectSettingsTests.testCheckinEveryDefault2h`
  - `WatchmanSettingsModelTests.testSetCheckinEverySubmits`
- [ ] **Step 2:** `make test-swift FILTER='WatchmanFeedTests|WatchmanProjectSettingsTests'` and `make kit-test FILTER=WatchmanSettingsModelTests` → FAIL.
- [ ] **Step 3: Implement** the rows with `WatchmanSetupRow` + a menu like `WatchmanMergeMenu` and `WatchmanErrorLine` for save errors. On the phone, use a menu picker like `WatchmanMergePicker`.
- [ ] **Step 4:** Rerun the tests from Step 2, plus `make lint-swift`, `make mobile-build`, and `make desktop-shots DESKTOP_SHOTS=<scratch>`; compare the shots with the mockup → PASS.
- [ ] **Step 5: Commit** `feat(watchman): progress report setting on Mac and iPhone (#3048)`.

### Task 9: Docs

**Files:**
- Modify: `docs/features/watchman.md` (a "Check-in" section: loop, columns, origin, ask fence, writers table), `docs/features/README.md` (the Watchman line: `checkin_every`, the migration, the `watchman` origin), `docs/guide/features/watchman.md` (the report and the setting, written per `docs/guide/WRITING.md`)

- [ ] **Step 1:** Write the three edits.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB cap).
- [ ] **Step 3: Commit** `docs(watchman): check-in (#3048)`.

## Phase gate (controller)

After Tasks 1–9 are merged into `wt/3048-watchman-checkin`, run the full gate once:
- `make test`, `make test-swift`, `make lint-all`, `make mobile-test`
- `go test ./cmd/...`, `scripts/leak-check.sh`

Then run local-review with codex alongside, open the PR into main (after #3014's), and merge after green CI and a converged review.
