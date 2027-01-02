# Automations: scheduler, runs, restart and budgets

How an automation's run is queued, claimed, executed, paused, resumed after a restart and bounded. Part of [automations.md](automations.md). Contracts AUTO-04, 08, 09, 10, 11: [inventory](../inventory/automations.md).

## Daemon wiring

- `wireAutomations` (`cmd/automations_daemon.go`) builds the indexer, the executor (on `buildAutomationRegistry` and the daemon's generator), the scheduler and the event bus. `Daemon.Run` runs scheduler and executor as goroutines **beside** the sync loop, never as a sync phase, and waits for them before it removes the PID file.
- There is no on/off switch: an install without recipes spends nothing, and a recipe runs only after the owner confirms and enables it.
- **One-time step for installs that had automations off** (`runAutomationsUpgradeStep`, `cmd/automations_upgrade.go`), before the wiring. When `config.yaml` still has `automations.enabled: false`, every enabled automation of every workspace is paused with a reason the Desktop shows, queued runs are cancelled, and the key is removed. A failure keeps the key, so the next start retries, and wires no automations in that process (fail closed). The marker `automations-upgrade-paused` in a workspace folder keeps a retry from pausing what the owner turned on again.

## Wake

- `SIGUSR2` (`daemon.AutomationWakeSignal`) wakes the scheduler and the executor, and Watchman's wait point ([watchman.md](watchman.md)). `SIGUSR1` means "sync".
- The daemon writes `<pidfile>.caps` after its PID file: its pid, then one capability per line. `automations-wake` is there only when automations are wired. The CLI's `wakeAutomations` signals only a confirmed daemon that advertises it; otherwise it says that the run starts at the next poll, and exits 0.
- When `Run` ends, the watcher leaves `SIGUSR2` **ignored** (`signal.Ignore`, not `signal.Stop`) until the process exits. A CLI that read the caps file just before its removal must get a no-op.

## Scheduler

`automations.NewScheduler` ticks at every minute boundary and on a wake.

- Each tick rescans the personal folder when it changed, retires the recipes of folders that left their workbench (`retireLeftFolders`, database only) and rescans the recipe folder of every live workbench folder. A privacy-protected folder is skipped **before any filesystem call** (`fsutil.PrivacyProtected`): a background read there raises a macOS privacy prompt, and a dead network mount can block it. The Desktop's own rescan indexes such a folder.
- For every runnable `schedule` automation it finds the due times in `(last_scheduled_for, now]` in the local zone. The latest one within `ScheduleGrace` (2 min) becomes one `schedule` run, older ones folded into it. Otherwise `missed: run_once` gives one `catch_up` run and `skip` gives none (AUTO-10).
- The schedule point moves in the same transaction as the insert, as a compare-and-set. A row changed since it was read gives `db.ErrScheduleChanged` and is skipped for that tick.
- **No catch-up for a time the automation could not run.** First index, enable, a confirmation of another hash, and a file put back to its confirmed text all set `last_scheduled_for = now`. `db.PrimeAutomationSchedule` writes only while the row is not a runnable schedule, so a stale indexer cannot rewind the scheduler.

### Time zone and clock

- The zone is read again every tick, so a change applies without a restart.
- An hour field without `*` is a wall-clock appointment: a time repeated in autumn fires once (the first), a time skipped in spring fires once at the jump (02:30 → 03:00). An hour field with `*` follows elapsed time. This differs from Vixie cron on purpose: only the hour field decides.
- Clock stepped back: nothing fires until it passes `last_scheduled_for` again. `last_scheduled_for` more than a day ahead: restart from now, a due time may repeat. A clock set forward by less than a day holds the schedule until real time catches up.

## Executor

`automations.NewExecutor` polls every 10 s, on a wake, and after each finished run.

- **Order of a poll:** sweep dry runs past their deadline, cancel queued runs of automations that are not runnable, resume ready waits and runs kept for a resume, then claim the oldest queued runs.
- **Bounds:** the automation's own `concurrency` (running and waiting runs count) and `MaxConcurrentRuns` = 2 running runs in all (waiting runs do not count).
- The claim copies `recipe_text`, `approval_hash` and budgets into the run. The run parses **that copy**, never the file, with the scope from the index row.
- `db.NextQueuedAutomationRuns` never returns a `dry_run` row: a dry run executes in the process that asked for it.
- A slot automation (`RunsAtSlot`: most built-ins, watch recipes) is never claimed by a poll; its slot runs it in place (`ExecuteBuiltinInline`, [built-in-automations.md](built-in-automations.md)).
- A run of a `slack:live` recipe that starts less than an hour after the previous one is ended unstarted (`limitLiveSlack`).

### How a run ends

| Cause | `status` / `error_kind` |
|---|---|
| the script returns | `succeeded`, with its buffered state and outputs in the same transaction |
| uncaught error / uncaught `PermissionDenied` | `failed` / `script`, `failed` / `permission` |
| active time used up | `timed_out` / `timeout` |
| tokens used up | `budget_exceeded` / `budget` |
| cancel | `cancelled` / `cancelled` |
| pause timeout in a wait | `expired` / `expired` |
| daemon stop while running | `failed` / `interrupted` |
| values that do not fit the start form | `failed` / `input` |
| malformed `event_json`, a finish the database refused, an `mcp()` connection that is not signed in on the always-on host (it also leaves one living Inbox card, `unavailableCard`) | `failed` / `backend` |

- The run's `summary` is its last `output.report` title, else the returned value, clipped to 1 KiB.
- **A lost journal write does not fail a successful run.** Its registry writes and commands already happened; failing it would drop its state and make the next run repeat them. The run's error then starts "the run succeeded, but its journal is incomplete: ".
- `writeFinish` retries a refused finish three times (1, 2, 3 s), but not for a run that is gone, for `db.ErrInvalidRunFinish`, or once the daemon stops. A finish with a commit that still fails is written as `failed`/`backend` without the commit, so the run frees its slot. If that fails too, the next start's sweep ends the run.
- Ending a run closes its open steps in the same transaction.
- **A run that started before the second the Inbox was cleared** ([inbox-clearing.md](inbox-clearing.md)) commits without its `inbox` outputs, living ones too, and its journal says "The Inbox was cleared while this ran, so its card was not added" (`db.dropClearedCardsTx`, in the finish's transaction). Its state, removals, reports and briefs are committed, and the cards Watchtower itself writes about a run (`RunFinish.Card`, `SettleStrandedEffectUnknown`) always stay (`TestFreshStart_RunStartedBefore`).

### Waiting

- `(*Executor).Waiter()` serves `ask()`, a write's `{wait: true}` and `session()`. The run is `waiting` with a reason (`ask`, `approval`, `app`, `session`), and its active time is paused.
- The wait polls every 10 s or on a wake, honours a cancel, and ends `expired` after `pause_timeout_hours` (default 72). A ready wait resumes only when a running slot is free.

### Dark wake

In a Power Nap the Mac is awake for seconds, and work started then hangs for many minutes. Scheduler and executor ask `powerstate.Probe` (`SetFullWakeProbe`, `ExecutorOptions.FullWake`).

- Scheduler: the tick is skipped whole and `last_scheduled_for` stays, so at full wake the usual grace and `missed` rules decide.
- Executor: claims no queued run and resumes no kept run.
- Not held: runs already running, a live wait whose answer arrives, and inline runs (the sync cycle has its own gate).

### Background AI paused

See [background-ai-consent.md](background-ai-consent.md) (BGAI-01). A recipe is AI when `automations.PermissionsUseAI` holds for its manifest; permissions that cannot be decoded count as AI. While background AI is not allowed:

- the scheduler moves an AI recipe's schedule point without a run, so allowing it again never catches up the pause;
- the event bus leaves AI recipes out of the cycle;
- the executor ends a queued `schedule`, `catch_up`, `event` or `sync` run of one as `cancelled` ("Background AI is paused").

`manual`, `button`, `dry_run` and `reply` runs are the owner's gesture and always run. A run claimed while allowed finishes after a pause. Recipes without AI keep running. Child processes get `aiconsent.ChildEnv`. A nil reader falls back to `aiconsent.Current`, which fails closed.

### Two hosts: the writer lease

With an [always-on hub](always-on-hub.md) linked, two daemons share the automation rows. `SetLeaseProbe` gives both parts a `HostLease{Held, Epoch, AOH}`; without a link the lease is always held.

- **No lease:** the scheduler only moves the schedule points of workbench recipes, without a run. The executor runs only workbench runs the owner started (button, manual, reply), which are never journalled for the other host.
- **Lease lost during a run:** `fenceLive` stops the journalled live runs, and they write nothing more. The new holder sweeps them (`sweepOthers`): each is ended or kept for a resume.
- **On the always-on host** a `slack:live` or workbench recipe never runs: its due times pass, and a queued run is ended unstarted (`endOnAOHHost`).
- **Before an External effect** the run and action rows are shipped to the other host (`beforeEffect`), so the effect is never unknown to it. A row left `executing` by a host that lost the lease is settled by the holder: looked up where the tool can tell, otherwise marked failed with an "outcome unknown" Inbox card (`settleStrandedEffects`). Nothing is retried.

## Resume after a restart

A run that waits on the owner (`ask()`, `{wait: true}`, `session()`) survives a daemon stop, update or crash (AUTO-08). Spec: `docs/superpowers/specs/2026-10-21-automation-wait-survives-restart-design.md`.

- **Replay log** (`automation_run_replay`): each completed SDK call of a live run writes one row in the transaction that closes its step: kind, name, hash of the arguments, the whole result or thrown error, and the clock values the script read since the previous call. The call the run waits in has a `pending` row. A trigger deletes the log when the run ends.
- **Not resumable** (`automation_runs.not_resumable`): a result over 1 MiB (`MaxReplayResultBytes`), a log over 16 MiB (`MaxReplayLogBytes`, earlier daemon lives counted), or more than 10 000 clock reads between two calls. Such a run ends `interrupted` at a restart.
- **Determinism:** `Date.now()`, `new Date()` and `Date()` read through the run's `Replay`; `Math.random` is seeded with `automation_runs.random_seed` and the run id.
- **Stop:** a resumable wait leaves the run `waiting`, with its step, ask, proposal or session open. Any other run ends `failed`/`interrupted`.
- **Start:** `MarkInterruptedAutomationRuns` sets `resume_pending` on every waiting run that `resumableRunSQL` admits: not a dry run, a complete log, its last step the only open one, the automation runnable and confirmed at the run's hash. It ends every other active run, except a CLI dry run still inside its deadline.
- **Claim:** kept runs come before queued ones. One whose recipe or confirmation changed ends "…so the run was not resumed".
- **Replay:** the run executes its copied recipe again. Each call is checked against its record; a match returns the recorded result or error, with no backend call and no new step. `state.set` and outputs run again so that the commit buffer is rebuilt. At the waiting call the old step is adopted, and its pause timeout counts from the step's start. Recorded tokens and active time carry over; replayed calls spend nothing.
- `agent()` and `session()` are compared by what the script asked (`Env.CallWithReplayKey`), because their step arguments hold a carved budget or a default agent that may differ after the restart.
- **Divergence** (another call, a clock read past the record, an end before the waiting call) ends the run `failed`/`script` "the recipe ran differently after the restart"; nothing was executed, and its ask is withdrawn.
- **Stop during a replay** puts the run back to `waiting`; the next start judges it again.
- **Limits:** a crash during a replay ends the run `interrupted`. The state a resumed run starts from is the committed state at the resume, which another run may have changed. A CLI killed during a dry run leaves a `running` row until the daemon sweeps it, one minute after its deadline.

## Budgets

Tokens, never dollars. A recipe has `budget.tokens` and `budget.minutes` of active time, copied onto the run. There is no daily cap over runs: `error_kind = 'daily_cap'` is in the CHECK but nothing writes it.

- `BeforeCall` refuses a model call with `BudgetExceeded` when nothing is left. A call that crosses the budget interrupts the run.
- **What a call debits:** fresh input plus output. Cache reads and writes are not counted, on any provider and with routing on or off. Claude reports fresh input that way; codex reports the whole input, so `internal/harness/codex` hands back claude's shape (`InputTokens` = input minus cached, `TotalAPITokens` = all). Do not "fix" either side: the same `agent()` loop would cost far more on one provider. The usage ledger keeps the full split.
- The in-process loop for HTTP providers debits the reported prompt tokens whole: it reads no cache split, so it over-debits.
- **No reported usage:** a successful call debits `ceil(length / 4)` of prompt, input and reply and marks the run `tokens_estimated`. A failed call is charged an estimate of what was sent and what came back; its unknown rest then bars later model calls in that run. That mark is kept in the replay log (`clock_json` metadata), so a resumed run keeps the bar; metadata that cannot be read fails closed.
- `reported_cost_usd` is display only and set only when a provider reports a cost.
- **With provider routing on**, `llm()` and built-in model calls admit and debit every physical attempt, and reserve input across parallel workers, but keep one SDK step. Schema retry and provider fallback share the run's budget. An `agent()` may pick another provider before its child starts; a started loop is never replayed. Details: [provider-fallback.md](provider-fallback.md).
- `agent()` carves its own budget out of the run's: [automations-tools.md](automations-tools.md#agent).

## Tests

- Dark wake: `TestScheduler_DarkWakeHoldsTheSchedule`, `TestExecutor_NoClaimsInDarkWake`, `TestExecutor_DarkWakeDoesNotResumeKeptRun`, `TestPowerstate_DarkWakeGateWired`.
- Resume: the `TestAuto08_*` tests in `internal/automations/replay_test.go`, `replay_internal_test.go` and `internal/db/automation_run_replay_test.go`.
- Budgets: `TestAgent_BudgetDebitsUncachedInputOnEveryProvider`, `TestLLMBudgetDebitsUncachedInputOnEveryProvider`, `TestRoutingUnknownUsageSurvivesPersistedReplay`, `TestSuccessfulPrimitiveRecordsUnknownUsageMetadata`.
- Upgrade step: `TestPauseAutomationsTurnedOff_*`, `TestPauseAutomationsForUpgrade_PausesEnabledAndCancelsQueued`.
