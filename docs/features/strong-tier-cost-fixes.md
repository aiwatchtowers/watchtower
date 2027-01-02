# Attempt budgets and cadence gates of background AI

Background pipelines must not repeat an expensive model call when there is nothing new, or after every failure. This note covers the gates that decide whether a daemon pipeline calls the model again. Every threshold is a code constant on purpose (owner decision): there are no config keys.

Related: [daemon-cycle.md](daemon-cycle.md) (the order of phases), [background-ai-consent.md](background-ai-consent.md) (the pause), [memory.md](memory.md) (memory's "done today" memo in `memory_step_state`), [spec-review.md](spec-review.md) (its own attempt limit).

## Daily budgets in the daemon

`maxDailyAIAttempts = 3` failed attempts a day for each of these pipelines (`internal/daemon/daemon.go`). The count is a marker file in the workspace directory, so a daemon restart keeps it.

| Pipeline | Marker file | Day |
|---|---|---|
| Day plan | `day_plan_attempts.txt` | Local date |
| Briefing | `briefing_attempts.txt` | Local date |
| Daily rollup | `rollup_attempts.txt` | UTC date (`rollupBudgetDate`), because the rollup's window is a UTC day |
| People cards | `people_attempts.txt` | Local date |

- **A benign skip does not count:** no current user, or nothing to summarize.
- **Which errors of a started run do not count** differs by pipeline; every other error does:
  - Day plan: paused background AI (`aiconsent.ErrPaused`).
  - Briefing: paused background AI, and a wait for the local model (`localonly.AsWait`).
  - Daily rollup: paused background AI, and a deferred provider (`digest.ProviderDeferred`).
  - People cards: a deferred provider, which includes a wait for the local model, and a shutdown (`isBenignShutdownErr`).
- **A shutdown in the middle** of a day plan, a briefing or a rollup therefore spends one attempt.
- **When the budget is spent**, one log line says "giving up for `<date>` after 3 failed attempts, will retry tomorrow"; later cycles that day skip silently. For the daily rollup that line is the only sign, because it writes no `pipeline_runs` row.
- **Briefing on a fresh install** skips the hour gate (`briefingFresh`, Swift twin in `FeatureReadiness.swift`), but the budget still applies.
- **People cards** also run at most once in 24 h (`lastPeople`); a failed run does not stamp that time. Neither does a run that left people waiting for the local model: the next runs that day are for those people alone and need no cloud model (`HasWaiting`). The people step of the history backfill has its own marker.

## The daily rollup runs only on new material

`runDailyRollupForDate` (`internal/digest/pipeline.go`) leaves today's row alone unless a channel digest is newer than the row's `created_at`. The comparison is of strings in the shared `created_at` format. A channel digest stored again with changed content always gets a new `created_at`, so "new" and "changed" are the same signal.

`storeDigest` takes `resetReadOnWrite`. Only the daily call passes `true`: a rollup whose content changed becomes unread again (`db.ResetDigestReadAt`). The channel and weekly calls pass `false`, which never clears `read_at`.

## Next step: a budget per target

The next-step generator (`internal/targets/nextstep.go`, `nextAttemptCount`) allows 3 attempts a UTC day per target, in `targets.next_step_attempts` and `next_step_attempted_at`. A target edited since its last attempt (`updated_at`), or last tried on an earlier day, gets a full budget again. `GetTargetsNeedingNextStep` leaves out only a target that spent today's budget with no edit since.

- **A parent's progress must not look like an edit.** `recomputeParentProgressOn`, the one path for every parent recompute, writes the row only when the progress differs (`AND progress != ?`). Without that condition a parent with busy children would get a fresh budget in every cycle. The walk up the ancestors does not depend on it, so a wrong stored value is still repaired at every level.
- **A batch where every attempt failed is an error.** `GenerateAllNextSteps` returns `(done, attempted, err)`; `attempted > 0` with `done == 0` records `error` in `pipeline_runs`, not a silent success.

## Jira board refresh

`maxDailyBoardRefreshAttempts = 3` per board and config hash per UTC day (`internal/jira/board_analyzer.go`). This count is in memory, so a daemon restart resets it.

## Open question

`digest.channel` runs on the strong tier and `digest.channel_batch` on the light one. Whether they should match needs an owner decision.

## Tests

- **Daemon:** `TestDayPlanAttempts_*`, `TestBriefingAttempts_*`, `TestMorningBrief_ThreeFailedAttemptsStopForTheDay`.
- **Rollup:** `TestRunDailyRollup_SkipsWithoutNewChannelDigest`, `TestRunDailyRollup_RegeneratesAndResetsReadAtOnNewChannelDigest`, `TestStoreDigest_FalseDoesNotResetReadAt`, `TestStoreDigest_TrueResetsReadAtOnlyOnContentChange`.
- **Next step:** `TestGetTargetsNeedingNextStep_AttemptBudgetPerTargetIsolation`, `_UTCDayRolloverGrantsFreshBudget`, `_FreshEditGrantsBudgetSameDay`, `_ParentBudgetUnaffectedByNoOpChildEdit`.
- **Jira boards:** `TestCheckAndRefreshProfiles_GivesUpAfterDailyBudgetThenResumesNextDay`.
