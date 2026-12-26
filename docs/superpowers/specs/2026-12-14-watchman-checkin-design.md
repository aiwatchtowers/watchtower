# Watchman check-in — a short progress report in the goal chat every few hours

**Target:** #3048. **Status:** draft for review, round 3.
**Base:** the #3014 umbrella (`wt/3014-watchman-chat-parity`): the Watchman chats become a tree there
(`db.LinkChatRowTx`, migrations 00235–00237, `ChatPathTx` feed). This work branches from that umbrella, rebases
on it while #3014 is open, and its PR into main follows #3014's.
**Mockup:** [docs/design/mockups/watchman-checkin/settings-row.md](../../design/mockups/watchman-checkin/settings-row.md)

## Problem

While a goal is handed to Watchman, the owner hears from it only when a decision line lands or the goal is
reached. Hours of work can pass in silence, and nothing makes Watchman look over the plan as a whole: the
judge reads criteria, drive.go starts the next leaf, but nobody asks "what moved, what is stuck, why".

## What it does

Every N hours (default 2, per project) while a goal is handed over, the daemon runs one **check-in turn** in the
goal's existing chat. The turn gets a digest of what changed since the last check-in (targets, sessions, PRs, asks)
and every tool the goal chat has, so it can unstick work the way the owner's turn would. It writes a short report
as an ordinary Watchman reply. When it needs the owner, it files an ask at once. The Mac shows the report in the
goal chat; the phone gets a push while the owner is away. The only new UI is one setting row (mockup above).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Interval: project setting `checkin_every` = off / 1h / 2h / 3h / 4h / 6h, default 2h, set from the Mac's and the phone's Watchman settings | ask #2597 (and #2596) |
| D2 | Nothing changed since the last report: one line «стоим, потому что X». (#2596 answered "stay silent"; #2597, answered later, chose the line — the later answer wins.) | ask #2597 |
| D3 | Round the clock: the owner's `sleep_window` does not pause check-ins | ask #2597 (and #2596) |
| D4 | Rights: a check-in only proposes. Of the goal chat's tools it may file the three goal-chat proposals (`watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line`), each as a card the owner approves or rejects whatever the owner's trust for that tool; every other write (`answer_ask`, `close_session`, `stop_session`, `restart_session`, `start_project_session`, `message_session`) is refused; reads (`get_agent_session`) stay. The owner's own turns in the goal chat keep their trust (#3014: execute). (Earlier drafts said "everything the goal chat can do"; since #3014 that meant execute trust and session writes on a turn nobody sent — narrowed in the final review, C1.) | ask #2597, final review C1 |
| D5 | When a check-in needs the owner, it files an ask at once | ask #2596 (owner's note: «если в рамках этого тика нужен я — аск сразу же») |
| D6 | Model = the goal chat's (no separate tier); ledger purpose `watchman.checkin` | ask #2597 summary (stated as the default; the owner answered without changing it) |
| D7 | No report while background AI is paused; after the pause one report, no catch-up of missed ones | ask #2597 summary (same) |
| D8 | Check-ins stop when the goal is reached or taken back | ask #2597 summary (same) |
| D9 | Report = Watchman's message in the existing goal chat; no new screens | conversation (brief) |

## Design

### 1. State (migration 00239)

`watchman_goals` gains:

- `checkin_due_at TEXT` — when the next check-in is due (RFC 3339 UTC). NULL = not scheduled yet: each handover sets
  it to `now + interval`, and the claim (§2 step 0) schedules any armed goal still NULL the same way — the goals
  already handed over when 00239 lands get their first report one interval later. Reached or disarmed goals are
  filtered out by the claim; nothing else clears it.
- `checkin_slot TEXT` — the due time the claim in flight is for (the slot id), NULL when none.
- `checkin_failures INTEGER NOT NULL DEFAULT 0` — failed runs of the current slot (§2 step 5).
- `checkin_at TEXT` — the last check-in's digest time, at most when its turn read the digest (the next digest's "since", the push's stamp); see §2 step 3.
- `checkin_ask_id INTEGER` — the ask the last check-in filed (§5), NULL when none.
- `checkin_reply_id INTEGER` — the chat message of the last check-in's reply; the finish of a slot writes it, and the hub's work alert reads it to show that reply.
- `checkin_armed_at TEXT` — the hand-over the schedule belongs to (the digest's floor); the claim writes it (and clears it when the goal is reached or disarmed), and a changed hand-over starts a fresh schedule.

No daily cap: the interval bounds the count (at most 24 a day at 1h), and a slot is retried at most three times.

`db.WatchmanProjectSettingKeys` gains `checkin_every: {"off","6h","4h","3h","2h","1h"}` (rarest first, the list's
strictest-first order), default `2h` in `watchmanProjectSettingDefault`. Separate columns, never `judge_due_at`: the
judge's due tests stay untouched. Mirrored into `schema.sql`, the golden snapshot and the Desktop test schema.

### 2. The loop (internal/daemon/watchman_checkin.go)

A goroutine of its own, the judge's shape (`startWatchmanJudge`): a 60 s ticker, `stop` cancels and waits,
`watchmanCheckinAllowed()` reads `aiconsent.Current().Allowed()` on every pass (D7), the context is admitted as
`phase:watchman-checkin` and routed through `d.routingJob`. Each pass:

0. In the same write transaction as step 1, two schedule fixes for armed, unreached goals whose interval is not
   `off`: `checkin_due_at IS NULL` → `now + interval`; and, only while no slot is in flight (`checkin_slot IS NULL`),
   an answered `checkin_ask_id` → `checkin_due_at = now, checkin_ask_id = NULL` (the early check-in, §5). Clearing
   the ask id consumes the trigger once, so the early check-in then goes through the ordinary claim, lease, busy
   back-off and failure count like any other slot.
1. `db.ClaimWatchmanCheckins(ctx, now)` — one write transaction: pick goals that are armed (`WatchmanGoalArmed`),
   not reached, whose project's `checkin_every` is not `off`, and with `checkin_due_at <= now`. For each:
   `UPDATE … SET checkin_slot = COALESCE(checkin_slot, checkin_due_at), checkin_due_at = now + 15 min
   WHERE target_id = ? AND checkin_due_at = <read value>`. The compare on the old value lets only one daemon take a
   pass at a slot; the 15-minute lease makes a lost run fire again.
2. For each claim, call the wired `RunCheckin(ctx, goal, slot)` (cmd side, §3), one goal at a time.
3. **Done** (the slot's reply landed): `db.FinishWatchmanCheckin(goal, slot, replyAt, digestAt)` sets
   `checkin_at = digestAt` (the host's time before the child started, which reads its digest after; the slot for a
   reply that had already landed), so a change made while the model wrote is in the next digest;
   `checkin_due_at = replyAt + interval` (replyAt: when the turn's reply was read), `checkin_slot = NULL`,
   `checkin_failures = 0` — `WHERE checkin_slot = slot`.
4. **Busy** (`conversation_busy`, an owner turn holds the lock): `checkin_due_at = now + 5 min`; slot kept,
   failures not counted. The owner's turn always wins.
5. **Failed** (any other error, a non-zero exit, a reply with status error): `checkin_failures += 1`, the lease stays
   (fires again in 15 min with the same slot). On the third failure: `checkin_slot = NULL`, `checkin_failures = 0`,
   `checkin_due_at = now + interval`, and the failure is logged. Stored in the DB, so a restart neither resets
   nor repeats the count.
6. `interval = off` set while a slot is in flight: the run finishes and step 3 schedules the next due as usual; the
   claim skips the goal while the setting is `off`. Switched back on, a due time already past fires on the next
   pass (one report, as after a pause: D7).

### 3. The turn (cmd/watchman_checkin.go)

`RunCheckin` spawns the CLI as the hub's tune runner does:
`watchtower ai query --persist --events v2 --compose watchman_goal --tools chat --surface watchman
--conversation <goal chat> --turn <id> --turn-origin watchman --checkin <slot> --purpose watchman.checkin`,
with `WATCHTOWER_AI_ORIGIN=background` (BGAI-01), its own process group, killed and waited on cancel. The goal chat is
created if the goal has none (the helper the Mac's goal chat uses).

- `--checkin <slot>` (only with `--compose watchman_goal` and `--turn-origin watchman`; refused otherwise) makes
  compose write the trigger row through `beginEmbedded` with `client_key = watchman:checkin:<goal>:<slot>` and the
  text «Плановая проверка» (stdin carries no owner text). `beginEmbedded` already links every row it inserts
  (`db.LinkChatRowTx`, #3014), so `TestChatMessageInserts_AllLink` holds with no new insert site.
- The prompt adds a check-in section: the digest (§4), D2's rule, "with tools: file a proposal for what is stuck (the owner confirms it); without: say what should be done", then
  "report what you did", D5's rule (§5) and "at most ~8 lines".
- **The slot's rows.** The trigger row is found by its key (unique per conversation, migration 00194); the slot's
  reply is the assistant row with the trigger row's `turn_id`. Before spawning, `RunCheckin` looks: a reply with
  status done → return done without a turn (a crash between the reply and step 3); a trigger row without a done
  reply → the turn reruns as a retry of that row (`ownerText == nil`, a new reply under it) — never a second trigger.
  A done reply counts only when its `turn_id` is the trigger's; a sibling from an owner Regenerate does not finish
  the slot.
- **A rerun never hides newer owner turns.** A rerun goes ahead only while the chat's active leaf is the trigger or
  one of its unfinished replies — any other row past them, a Watchman note included, makes it stale. If the owner chatted after the failed reply, the rerun refuses with
  `ErrCheckinStale` and the daemon skips the slot (next due = the interval); the next slot writes a fresh trigger on
  the current leaf.
- **Owner Retry/Regenerate on a check-in reply** reruns that check-in: the anchor is the trigger, the turn gets the
  check-in section again (digest re-read; since = `checkin_at` when it is before the slot, else the slot minus the
  interval floored at the handover — a rerun after a later report may repeat a few old lines), the reply's turn id is
  new. The owner-ask fence is processed only by the daemon's run, so this path's prompt tells the model to ask in
  plain text instead. The same leaf rule applies; off
  the leaf it is refused like any Regenerate off the branch.
- `NotWatchmanNoteSQL` already drops `watchman:` keyed rows from the replay, so later turns never read the trigger
  as owner text; the reply (unkeyed) stays in the replay.

### 4. The digest (internal/watchmangoal/checkin.go)

Pure, read in one read-only transaction, since the later of `checkin_at` and `checkin_armed_at` (the handover); with both NULL, the slot minus the interval, never before the goal's creation: status changes of the targets under
the goal (status history), the goal subtree's sessions with their last activity, PRs linked to those targets, open
and answered asks on them, the decision lines written. Top N per kind, facts only; the model reads more with its
read tools when it needs to.

### 5. Asking the owner (D5)

The goal chat has no ask tool, and adding one would change the pinned surface (AGENT-04). Instead the prompt lets
the reply end with one fenced block ```` ```owner-ask ```` holding `{"title", "question", "options": [2–4 labels]}`.
After a done reply, `RunCheckin`:

1. parses the block; validates it with `asks.Validate` (kind question, origin agent);
2. in one write transaction inserts a session-less owner ask on the goal's workbench, target = the goal
   (the `fileAutomationAsk` shape), sets `checkin_ask_id`, and rewrites the reply's text without the block
   (one `UPDATE chat_messages SET text` on the reply's id; the turn that wrote it has ended, no other writer);
3. does not file while the previous `checkin_ask_id` is still open (one open check-in ask per goal), nor at the
   open-ask cap (`db.ErrTooManyOpenAsks`, logged). In both cases the block is still replaced in the reply, by
   readable text — «Вопрос: <question> (<option> / <option>)» — so the question stays visible to the owner and no
   raw JSON is left; the prompt's digest shows the open ask, so the model normally asks nothing new while one is
   open.

A malformed block is left in the reply as is and logged. The answer reaches Watchman through the next check-in,
which the claim fires early once the ask is answered (§2 step 1); its digest carries the answer.

### 6. Rights (internal/orchestrator/access.go)

New origin `OriginWatchman = "watchman"`, its own origin, not `mac`. The narrowing (D4) is decided in one place,
`checkedChatBinding` (`cmd/mcp.go`), from the turn's stored origin, and holds in two layers:

- **Gate:** `Access.Allows` lets a `watchman` turn through only for `orchestrator.CheckinTools` (the three proposals);
  every other write is refused with `ErrCheckinNotAllowed`, before any action row. Reads are never gated.
- **Trust:** `Binding.AskOnly` (set from `Access.AsksOnly`, never stored) makes `resolveTrust` answer `ask`, so a
  proposal files a pending card even where the owner gave the tool execute trust (migration 00234).

The daemon's turn composes with `watchmangoal.ComposeCheckin`, whose tool rules say exactly that (`checkinToolRules`
in place of the owner's `chatToolRules`). An owner's Retry or Regenerate of a check-in reply is the owner's own turn
(origin `mac`/`phone`): it keeps the owner's rules and trust. The ledger tells a check-in's calls from the owner's by
the purpose `watchman.checkin`. Only the daemon's spawn passes the origin: the hub's `TuneArgv` passes `phone`, the
Desktop `mac`.

### 7. Show, set and push

- **Mac feed:** `WatchmanChatMark` gains `.checkin` for `watchman:checkin:` keys; `WatchmanFeed` leaves those rows
  out of the messages it draws. The reply draws as any Watchman message.
- **Phone feed:** the tune feed (`tune_feed.go`, on `ChatPathTx` after #3014 task 6) drops rows with
  `role = 'user' AND client_key LIKE 'watchman:checkin:%'` from the path it returns. The reply stays on the path
  (its parent is hidden, not removed), so siblings and paging are unchanged.
- **Setting:** the Mac's `WatchmanProjectSettingsSection` gets a "Progress report" row and the phone's
  `WatchmanSettingsView` a picker, as in the mockup. Go: `watchman settings get/set --json` carries `checkin_every`
  (keys pinned by `TestWatchmanSettings_JSONKeysPinned`); the tower API `WatchmanSettingsSetRequest` and its result
  gain the field, the hub handler (`internal/hub/actions/handlers/watchman.go`) writes it, the session slice reads
  it; `make gen-interface` regenerates the Swift and the golden testdata.
- **Push:** work alerts (`work_alert.go`) read `watchman_goals.checkin_at` within `WorkAlertLifetime`, as
  `reachedGoals` does; key `checkin-<goal>-<ms>`, body = the report's first line. Pushed only while the owner is
  away, as every work alert.

### 8. Docs

`docs/features/watchman.md` gets a "Check-in" section (loop, columns, origin, ask, writers); the Watchman line of
`docs/features/README.md` names `checkin_every`, migration 00239 and the `watchman` origin; the Watchman page in
`docs/guide/` explains the report and the setting (`go test ./docs/guide`).

## Writers of the goal chat and who wins

| Writer | Path | Lock | Race outcome |
|---|---|---|---|
| Owner turn (Mac) | `ai query --compose watchman_goal` | turn lock | wins: a check-in that finds the lock taken gets `conversation_busy` and tries again in 5 min |
| Owner turn (phone) | hub `tune_runner` → same CLI | turn lock | same as the Mac |
| Check-in turn | daemon → same CLI with `--checkin` | turn lock | an owner turn sent while a check-in runs gets `conversation_busy` — today's rule for any two turns |
| Check-in ask rewrite | `RunCheckin`, one UPDATE of its own reply | none needed | only after its turn ended; nobody else edits that row (#3014's edit/regenerate acts on owner rows and adds new replies) |
| Owner Retry/Regenerate of a check-in reply | `ai query … --regenerate` → reruns the check-in | turn lock | as any two turns; off the leaf → refused |
| Check-in rerun after a failure | daemon, same slot | turn lock | the owner wins: a leaf past the trigger → `ErrCheckinStale`, slot skipped |
| Decision lines | `insertChatNote`, `watchman:item:<id>` | none (INSERT … ON CONFLICT DO NOTHING) | interleave |
| Goal-reached note | `insertChatNote`, `watchman:reached:…` | none | interleaves; reaching stops further claims (D8) |
| `chat.message.append` | hub / engine | none | interleaves |

## Failure paths

| Failure | Result | Test |
|---|---|---|
| Daemon killed mid-turn | lease expires, the same slot reruns as a retry of its trigger row; one trigger row | `TestRunCheckin_TriggerWithoutReplyRetries` |
| Killed after the reply, before finish | the next run finds the slot's done reply and finishes without a turn | `TestRunCheckin_DoneReplyFinishesWithoutTurn` |
| Two daemons | the compare-and-set claim gives the slot to one; the key blocks a second trigger row | `TestClaimWatchmanCheckins_TwoClaimersOneWins` |
| Owner turn running | busy → due + 5 min, failures unchanged | `TestWatchmanCheckin_BusyRetriesWithoutCounting` |
| Three failures of a slot | slot skipped, next due = now + interval, survives a restart | `TestWatchmanCheckin_ThirdFailureSkipsSlot` |
| Background AI paused | no claim; after resume one report | `TestWatchmanCheckin_PausedNoClaim`, `TestClaimWatchmanCheckins_AfterPauseOneSlot` |
| Restart | the due time is in the DB; the loop picks it up | `TestWatchmanCheckin_OwnLoop`, `_StopWaits` |
| Goal reached / taken back | the claim skips it | `TestClaimWatchmanCheckins_SkipsReachedAndDisarmed` |
| Interval off | never claimed | `TestClaimWatchmanCheckins_OffNeverClaims` |
| Owner-ask block | filed once, block removed; while one is open or at the cap: not filed, block replaced by readable text; malformed: left as is | `TestRunCheckin_FilesOwnerAsk`, `TestRunCheckin_FilesOwnerAsk_OpenAskKeepsQuestionAsText`, `TestRunCheckin_FilesOwnerAsk_CapKeepsQuestionAsText`, `TestRunCheckin_FilesOwnerAsk_MalformedLeftAsIs` |
| Ask answered | next pass claims early, once: the ask id is cleared, a busy or failed early run backs off like any slot | `TestClaimWatchmanCheckins_AnsweredAskClaimsEarlyOnce`, `TestClaimWatchmanCheckins_AnsweredAskWaitsForSlotInFlight` |
| Goal armed before 00239 (NULL due) | scheduled `now + interval` on the first pass, then reported | `TestClaimWatchmanCheckins_SchedulesNullDue` |
| `--checkin` misuse | refused without the watchman compose and origin | `TestCheckQueryCompose_CheckinFlags` |
| Trigger row hidden | Mac feed and phone feed leave it out | `WatchmanFeedTests.testCheckinTriggerHidden`, `TestReadTuneFeed_DropsCheckinTrigger` |
| Push | a fresh `checkin_at` makes one alert | `TestWorkAlert_CheckinPushesOnce` |
| Origin | `watchman` files only the three proposals, each as a card; other writes refused; an owner turn keeps execute; the hub never passes it | `TestParseAccess_WatchmanOnlyProposes`, `TestWatchmanTurn_CheckinOnlyFilesCards`, `TestAskOnly_FilesCardDespiteExecuteTrust`, `TestComposeCheckin_ToolRulesAreTheCheckinsOnly`, `TestTuneArgv_NeverWatchmanOrigin` |
| Owner lines | a check-in's trigger row is not an owner line for memory or Watchman's learning | `TestListOwnerChatTurnsSince_SkipsCheckinTriggers` |
| Answer past the cap | the answer that brought a check-in forward is in its digest whatever opened after it | `TestReadCheckinDigest_AnswerSinceOutranksNewerOpenAsks` |
| Interval changed | a waiting due time moves by the difference; a slot in flight, a busy or a failure back-off stands; off keeps it | `TestClaimWatchmanCheckins_IntervalChangeRetimesPendingDue`, `_IntervalChangeLeavesInFlightAlone`, `_IntervalOffKeepsPendingDue` |
| Late in a serial pass | the child gets only what is left of the lease; a lease already over spawns nothing | `TestRunCheckin_ChildTimeoutIsTheLeaseLeft`, `TestRunCheckin_LeaseRanOutSpawnsNothing` |
| Daemon SIGKILLed mid-turn | the child (own process group) runs on past the lease; the reclaim's spawn finds the turn lock and backs off busy; a done reply finishes the slot once | `TestWatchmanCheckin_BusyRetriesWithoutCounting`, `TestRunCheckin_DoneReplyFinishesWithoutTurn` |
| Parent goal's push | opens a session that shows that goal, else the goal itself, never a child goal's session | `TestWorkAlert_CheckinOfAParentGoalSkipsAChildGoalsSession` |

All tests take `now` as an argument or run under `synctest`; none waits on wall-clock time.

## Guard tests

| Guard | Fails? | Fix |
|---|---|---|
| `TestNarrowSurfaces_Pinned` / `_OnlyTheRowsTools` (AGENT-04) | no — no tool or surface added (§5 uses a reply block, not a tool) | — |
| `TestChatSurfaces_*` | no | — |
| `TestChatMessageInserts_AllLink` (#3014) | no — the trigger goes through `beginEmbedded`, which links; the ask rewrite is an UPDATE | — |
| `TestWatchmanJudgePhase_OwnLoop` / `_StopWaits` / `TestWatchmanJudge_Wired` / `_ReadsConsentDuringThePass` | no — own loop | mirrored by `TestWatchmanCheckin_*` |
| `TestBGAI01_EveryDaemonSpawnSetsOrigin` | yes until the new spawn file is a root | add `cmd/watchman_checkin.go` to `bgaiSpawnRoots` as `spawnBackground`; the spawn sets the origin env |
| `TestBGAI01_*` (consent) | no | the loop reads consent each pass |
| `TestLLMUSAGE01_LeavesRecord` | no | `watchman.checkin` added to `queryPurposes` |
| `TestWATCHMAN07_OnlyJudgeWritesVerdicts` | no — no verdict writes | — |
| `TestWATCHMAN08_GoalReachedDisarmsOnly` | no — it pins merges, sessions, targets, items and the report | — |
| `TestHandOver_*` (WATCHMAN-09) | no — the interval has a default and never gates a handover | handover setting `checkin_due_at` gets its own test |
| `TestGoalReached_*`, `TestDecisionLine_*` | no — a new key prefix | — |
| `TestSchemaDrift_*`, `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | golden ones yes (new columns) | regenerate with `-update`; no new table |
| internal/db judge-due tests | no — separate columns | — |
| `TestWatchmanCompose_*` incl. `ReplayWithoutWatchmansNotes` | no | new `TestWatchmanCompose_Checkin*` |
| `TestQueryCompose_*`, `TestCheckQueryCompose_WatchmanTurnFlags` | the flag table, yes | add rows for `--checkin` and `--turn-origin watchman` (stricter, not weaker) |
| `TestWatchmanTurn_*` | no | new origin rows |
| `TestWatchmanSettings_JSONKeysPinned` | yes | add `checkin_every` to the pinned keys |
| `GoldenRoundTripTests`, `make gen-interface-check` | yes | regenerate (`make gen-interface`) |
| `TestGoalScope_*` | no | — |
| `TestDaemon_RunSyncInvokesAllTrackedPhases` | no — own loop, not a sync phase | — |
| `watchman_session_test.go:75` (ChangeTables) | no — `watchman_goals` already listed | — |

## Out of scope

Adaptive intervals, quiet hours (D3), an action cap (D4), check-ins outside a handover, a separate model tier (D6).
