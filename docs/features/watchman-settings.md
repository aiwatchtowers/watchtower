# Watchman — settings of a project

Each workbench has its own Watchman settings: who merges, who approves documents, how often Watchman reports and how many sessions run at once. Part of [watchman.md](watchman.md). Guide: [watchman-finish.md](../guide/features/watchman-finish.md).

Spec: `docs/superpowers/specs/2026-12-08-watchman-settings-design.md`.

## The keys

`watchman_project_settings` (`workbench_id`, `key`, `value`, `updated_at`). The closed list is `db.WatchmanProjectSettingKeys`, strictest value first.

| Key | Values | No row reads |
|---|---|---|
| `auto_merge` | `off` (owner merges all), `umbrella` (Watchman merges tasks into their umbrella), `all` | `all` |
| `review_design`, `review_spec`, `review_plan` | `me`, `watchman` | `watchman` |
| `checkin_every` | `off`, `6h`, `4h`, `3h`, `2h`, `1h`, `30m`, `15m` | `30m` |
| `parallel_sessions` | `1` to `6` | `3` |

- A stored value outside the list reads as the strictest, in Go and Swift.
- **A new hand-over never runs on a default** for who merges and who approves: it is refused (`ErrAutoMergeUnset`, `ErrReviewsUnset`) until the project chooses or the hand-over sends a choice. Exceptions: Undo of a Take back, a session already covered by an armed target, and an edit of the goal alone. `arm --check` does not refuse. `arm --all-running` refuses the batch and names the sessions.
- `auto_merge` can only stop a merge of armed work, never start one (WATCHMAN-04). How it meets a goal's own cap: [watchman-merge.md](watchman-merge.md).
- A change of `parallel_sessions` applies to the next start and stops nothing ([watchman-finish.md](watchman-finish.md)).
- `db.WatchmanEffectiveSettings` gives each value with its source (`project`, `default`), whether the workbench has armed work, and a pre-fill: `all` when armed with no row, else the last value saved on any project, else `umbrella`.

**When two workbenches merge** (`stricterWatchmanSettings`, `TestMergeWorkbench_WatchmanSettingsStricterWins`) the stricter value of each key stays, with its own `updated_at`. A value only the merged-in workbench stored moves over, except one that would let Watchman do more: a lone `auto_merge` `all`, a review left to `watchman`, `parallel_sessions` above 3. Those are dropped, so the survivor is asked or keeps its default. A lone shorter `checkin_every` does move.

## CLI and tower command

- `watchman settings get --workbench N [--json]`: `workbench_id`, `auto_merge`, `checkin_every`, `parallel_sessions`, `sources`, `last_saved`, `armed`, `pre_fill`, `learning_line`, `reviews`, `review_pre_fill`.
- `watchman settings set --workbench N [--key K (--value V [--if-unset] | --inherit)] [--set KEY=VALUE]... [--goal TEXT]`: settings, project goal or both in one transaction; prints the previous values. `--inherit` deletes the row. `--if-unset` stores only where the workbench has no value of its own, else it exits 0 and prints what stays. An owner verb, refused under an AI agent's markers.
- `watchman.settings_set {workbench_id, key?, value?, settings?, goal?}` → `{prev}`. A key both in `settings` and in `key` is refused. `unsupported`: nothing to save, a key without a value, an unlisted key or value. `not_found`: the workbench is gone. An explicit empty `value` deletes the row.

The command checks the caller itself: a socket caller must be the signed Desktop, a hub caller must hold the `permissions` grant ([tower-interface.md](tower-interface.md)). The phone sends it inside `watchman_act` ([go-hub.md](go-hub.md), "Watchman from the phone").

## Mac

The **Watchman** section of Project setup (`WatchmanProjectSettingsSection`), opened from the header's **⋯ → Project Setup…** or the session view's "Project" link (`AppState.openWatchmanProjectSetup`): who approves, who merges, sessions at once, the goal, **Limits, all projects** (Remove only), **Learning**, **Learned rules**.

- `WatchmanProjectSetupModel`, one per workbench (`WatchmanCenter.setup(workbench:)`), reads the database and writes through the CLI verbs. `merged(item:anyway:)` backs the merge card's gestures. The Goal field writes the database itself with a compare-and-set ([watchman-arming.md](watchman-arming.md)).
- Adding a limit and the backtest table are CLI only.
- On the iPhone it is **Project Setup…** in the workbench switcher's menu (`ProjectSetupPage`), fed by the hub slice `orchestrator_setup` ([go-hub.md](go-hub.md)).

## iPhone

The workbench switcher's **Project Setup…** opens `ProjectSetupPage` with the same section (`WatchmanSettingsView`, `WatchmanSettingsCenter`; Kit `WatchmanSettingsModel`, `WatchmanFieldSaves`). Limits and learning are read-only. A save shows at once and rolls back on a refusal or after 10 minutes with no answer. Nothing can be edited before the first record arrives.

## Last write wins

The Mac, the CLI and the phone write the same rows; the last commit wins. A hand-over that sends a choice stores it only when none was stored meanwhile ([watchman-goal.md](watchman-goal.md)).
