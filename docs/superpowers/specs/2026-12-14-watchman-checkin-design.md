# Watchman check-in — a short progress report in the goal chat every few hours

**Target:** #3048. **Status:** draft (decisions pending ask #2597).

## Problem

While a goal is handed to Watchman, the owner hears from it only when a decision line lands or the goal is
reached. Hours of work can pass in silence, and nothing makes Watchman look over the plan as a whole: the
judge reads criteria, drive.go starts the next leaf, but nobody asks "what moved, what is stuck, why".

## What it does

Every N hours (default 2, per project) while a goal is handed over, the daemon runs one **check-in turn** in the
goal's existing chat. The turn gets a digest of what changed since the last check-in (targets, sessions, PRs, asks)
plus the goal chat's read tools, and may take up to three session actions (message, restart, start, stop) to unstick
work. It writes a short report as a normal Watchman reply. The Mac shows it in the goal chat; the phone gets a push
while the owner is away. No new screen.

## Decisions

Filled from ask #2597 (interval, nothing-changed, night, rights) and the session brief:

| # | Decision | Source |
|---|---|---|
| D1 | Interval: project setting `checkin_every` = off / 1h / 2h / 3h / 4h / 6h, default 2h | ask #2597 (pending) |
| D2 | Nothing changed: one line «стоим, потому что X» | ask #2597 (pending) |
| D3 | Night: silent inside the owner's `sleep_window`; the first check-in after it covers the night | ask #2597 (pending) |
| D4 | Rights: message / restart / start / stop sessions, at most 3 actions per check-in; never close, answer an ask or change the goal | ask #2597 (pending) |
| D5 | Model = the goal chat's; ledger purpose `watchman.checkin`; at most 12 check-ins per goal per day | conversation (brief), ask #2597 summary |
| D6 | No report while background AI is paused; after the pause one report, no catch-up | ask #2597 summary |
| D7 | Check-ins stop when the goal is reached or taken back | ask #2597 summary |
| D8 | Report = Watchman's message in the existing goal chat; no new screens | conversation (brief) |

## Design

### 1. State (migration 00235)

`watchman_goals` gains:

- `checkin_due_at TEXT` — when the next check-in is due (RFC 3339 UTC), NULL = not scheduled. Set at handover to
  `now + interval` (each new handover resets it); reached or disarmed goals are filtered out by the claim, nothing
  clears it.
- `checkin_slot TEXT` — the due time the current claim is for (the slot id), NULL when none is in flight.
- `checkin_at TEXT` — when the last check-in reply landed (the digest's "since", and the push's stamp).
- `checkin_runs_day TEXT`, `checkin_runs INTEGER NOT NULL DEFAULT 0` — the daily cap (12), the same shape as
  `judge_runs_day`/`judge_runs`.

`db.WatchmanProjectSettingKeys` gains `checkin_every: {"off","6h","4h","3h","2h","1h"}` (strictest first = rarest),
default `2h` (`watchmanProjectSettingDefault`).

Separate columns, never `judge_due_at`: the judge's due tests (internal/db/watchman_judge_test.go) stay untouched.

### 2. The loop (internal/daemon/watchman_checkin.go)

A goroutine of its own, the judge's shape (`startWatchmanJudge`): a 60 s ticker, `stop` cancels and waits,
`watchmanCheckinAllowed()` reads `aiconsent.Current().Allowed()` on every pass, the context is admitted as
`phase:watchman-checkin` and routed through `d.routingJob`. Each pass:

1. `db.ClaimWatchmanCheckin(ctx, now)` — one `BEGIN IMMEDIATE` transaction: pick goals that are armed
   (`WatchmanGoalArmed`), not reached, `checkin_due_at <= now`, interval not `off`, under the daily cap, and not
   inside the owner's sleep window; for each, `UPDATE … SET checkin_slot = checkin_due_at, checkin_due_at = now +
   lease (15 min), checkin_runs = … WHERE target_id = ? AND checkin_due_at = <read value>`. The compare on the old
   value makes two daemons claim a slot at most once each lease.
2. For each claim, call the wired `RunCheckin(ctx, goal, slot)` (cmd side, below).
3. On success: `db.FinishWatchmanCheckin(goal, slot, replyAt)` sets `checkin_at = replyAt`,
   `checkin_due_at = replyAt + interval`, `checkin_slot = NULL` — only `WHERE checkin_slot = slot`.
4. On `conversation_busy`: leave the lease; set `checkin_due_at = now + 5 min` (the owner's turn wins, we retry).
5. On any other failure: leave the lease (15 min) to fire it again with the same slot; after 3 failures of one
   slot, skip the slot (`checkin_due_at = now + interval`) and log.

### 3. The turn (cmd/watchman_checkin.go)

`RunCheckin` spawns the CLI itself, as the hub's tune runner does:
`watchtower ai query --persist --events v2 --compose watchman_goal --tools chat --surface watchman
--conversation <goal chat> --turn <new id> --turn-origin watchman --checkin <slot> --purpose watchman.checkin`,
with `WATCHTOWER_AI_ORIGIN=background` (BGAI-01), a process-group kill on cancel. The goal chat is created if the
goal has none (same helper the Mac uses).

- `--checkin <slot>` makes compose (`composeWatchmanGoal`) write the owner row with
  `client_key = watchman:checkin:<goal>:<slot>` and the text «Плановая проверка» (no owner text from stdin), and add a
  check-in section to the prompt: the digest (§4), the "nothing changed" rule (D2), the action rules (D4), and
  "reply in at most ~8 lines".
- The key is unique per conversation (migration 00194). If the row already exists (a retry after a crash), the turn
  reruns as a retry of that row (the `ownerText == nil` path of `beginEmbedded`) — never a second trigger row.
- If the slot's reply already exists (crash after the reply, before step 3), `RunCheckin` returns success without a
  turn.
- `NotWatchmanNoteSQL` already drops `watchman:` keyed rows from the replay, so later owner turns do not see the
  trigger as owner text; the check-in reply (unkeyed) stays in the replay.

### 4. The digest (internal/watchmangoal/checkin.go)

Pure, from the DB, since `checkin_at` (or the handover): target status changes under the goal (status history), the
goal subtree's live and finished sessions with their last activity, PRs linked to targets, open/answered asks, the
decision lines written. Bounded (top N per kind). Facts only; the model reads more through its read tools if needed.

### 5. Rights (internal/orchestrator/access.go)

New origin `OriginWatchman = "watchman"`: `ParseAccess` reads it; `Allows` lets through `message_session`,
`restart_session`, `start_project_session`, `stop_session` and refuses every other write (close_session,
answer_ask, the three `watchman_*` tools). A per-turn counter in the gate refuses the 4th write
(«at most 3 actions per check-in»). The turn origin is never accepted from the phone or the Mac path (the hub's
`TuneArgv` and the Desktop never pass it).

### 6. Show and push

- Mac: `WatchmanChatMark` gains `.checkin` for `watchman:checkin:` keys; `WatchmanFeed` draws that row as a small
  caption («Плановая проверка · 14:05»), not an owner bubble. The reply is an ordinary Watchman message.
- Phone: the feed has no `client_key` and a new part kind would touch the CHAT contracts, so the tune feed
  (`internal/chatengine/tune_feed.go`, `tuneWindowTx`) leaves the trigger row out (`role = 'user' AND client_key LIKE
  'watchman:checkin:%'`); the phone shows only Watchman's reply. A Tune chat is linear, so dropping a row breaks no
  branch. Test: `TestReadTuneFeed_DropsCheckinTrigger`.
- Push: work alerts (`internal/hub/slices/sources/work_alert.go`) read `watchman_goals.checkin_at` within
  `WorkAlertLifetime`, the same way `reachedGoals` does; key `checkin-<goal>-<ms>`, body = the reply's first line.
  Pushed only while the owner is away, as every work alert.

## Writers of the goal chat and who wins

| Writer | Path | Lock | Race outcome |
|---|---|---|---|
| Owner turn (Mac) | `ai query --compose watchman_goal` | turn lock | wins: holds the lock; a check-in gets `conversation_busy` and retries in 5 min |
| Owner turn (phone) | hub `tune_runner` → same CLI | turn lock | same as Mac |
| Check-in turn | daemon → same CLI, `--checkin` | turn lock | loses to an owner turn already running; an owner turn that arrives during a check-in gets `conversation_busy` (today's behaviour for two turns) |
| Decision lines | `insertChatNote`, key `watchman:item:<id>` | none (one INSERT, `ON CONFLICT DO NOTHING`) | interleaves; no conflict |
| Goal-reached note | `insertChatNote`, key `watchman:reached:…` | none | interleaves; reached stops further check-ins (D7) |
| `chat.message.append` | hub/engine | none | interleaves |

## Failure paths

| Failure | Result | Test |
|---|---|---|
| Daemon killed mid-turn | lease (15 min) expires, same slot reruns as a retry of its trigger row; one trigger row, one reply | `TestCheckin_CrashMidTurnRetriesSameSlot` |
| Daemon killed after the reply, before finish | next claim finds the slot's reply, finishes without a turn | `TestCheckin_ReplyExistsFinishesWithoutTurn` |
| Two daemons | the compare-and-set claim gives the slot to one; the unique key blocks a second trigger row | `TestClaimWatchmanCheckin_TwoClaimersOneWins` |
| Owner turn running | `conversation_busy` → due + 5 min | `TestCheckin_BusyRetriesLater` |
| Background AI paused | no claim; after resume one report | `TestWatchmanCheckin_PausedNoClaim`, `TestCheckin_AfterPauseOneReport` |
| Restart | due time is in the DB; loop picks it up | `TestWatchmanCheckin_OwnLoop` |
| Goal reached / taken back mid-turn | the reply lands (the turn was already running); the claim filters on armed and `reached_at IS NULL`, so no further check-in; a later handover resets `checkin_due_at` | `TestClaimWatchmanCheckin_SkipsReachedAndDisarmed` |
| Sleep window | no claim inside it | `TestClaimWatchmanCheckin_SleepWindowSkips` |
| Daily cap | 13th claim refused | `TestClaimWatchmanCheckin_DailyCap` |
| A 4th action | refused by the gate | `TestWatchmanAccess_CheckinCapsActions` |

All tests use a test clock (`now` passed in) or `synctest`; none waits on wall-clock time.

## Guard tests

| Guard | Fails? | Fix |
|---|---|---|
| `TestNarrowSurfaces_Pinned` / `_OnlyTheRowsTools` (AGENT-04) | no — no tool or surface added | — |
| `TestChatSurfaces_*` | no | — |
| `TestWatchmanJudgePhase_OwnLoop` / `_StopWaits` / `TestWatchmanJudge_Wired` / `_ReadsConsentDuringThePass` | no — the check-in is its own loop | mirrored by new `TestWatchmanCheckin_*` |
| `TestBGAI01_EveryDaemonSpawnSetsOrigin` | yes until the new spawn file is a root | add `cmd/watchman_checkin.go` to `bgaiSpawnRoots` as `spawnBackground`; the spawn sets the origin env |
| `TestBGAI01_*` (consent) | no | the loop reads consent each pass |
| `TestLLMUSAGE01_LeavesRecord` | no | new purpose added to `queryPurposes` |
| `TestWATCHMAN07_OnlyJudgeWritesVerdicts` | no — no verdict writes | — |
| `TestWATCHMAN08_GoalReachedDisarmsOnly` | no — it pins merges, sessions, targets, items and the report, not goal columns; reach writes nothing new | — |
| `TestHandOver_*` (WATCHMAN-09) | no — the interval has a default and never gates a handover | — |
| `TestGoalReached_*`, `TestDecisionLine_*` | no — new key prefix, old ones untouched | — |
| `TestSchemaDrift_*`, `TestSchemaGolden`, `TestDesktopTestSchema` | yes (new columns) | regenerate with `-update` |
| `TestWatchmanJudge*` in internal/db | no — separate columns | — |
| `TestWatchmanCompose_*` incl. `ReplayWithoutWatchmansNotes` | no | new `TestWatchmanCompose_Checkin*` |
| `TestQueryCompose_*`, `TestCheckQueryCompose_WatchmanTurnFlags` | yes for flag validation | extend the table with `--checkin` / `--turn-origin watchman` rows |
| `TestWatchmanTurn_*` | no | new origin rows added |
| `TestGoalScope_*` | no | — |
| `TestDaemon_RunSyncInvokesAllTrackedPhases` | no — own loop, not a sync phase | — |
| `watchman_session_test.go:75` (ChangeTables) | no — `watchman_goals` already a change table | — |

## Out of scope

Adaptive intervals, a separate quiet-hours setting, check-ins outside a handover.
