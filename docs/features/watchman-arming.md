# Watchman — handing a session over (arming)

Watchman acts only for a session or target the owner handed to it. This is the arming: one row in `watchman_arming`, written by an owner verb, the Desktop or the phone. Part of [watchman.md](watchman.md). What the hand-over writes about the goal: [watchman-goal.md](watchman-goal.md). Contracts WATCHMAN-04, 05 in [docs/inventory/watchman.md](../inventory/watchman.md), AGENT-07 in [docs/inventory/workbench.md](../inventory/workbench.md).

Specs: `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md` §2; `docs/superpowers/specs/2026-12-09-watchman-mode-design.md` §§3, 4; `docs/superpowers/specs/2026-12-26-opencode-watchman-design.md`.

## The arming rows

- `watchman_arming` has one row per armed session or target (`scope`, `ref_id`, `armed_at`, `armed_by`), UNIQUE `(scope, ref_id)`. Arming what is already armed changes nothing: the row keeps its `armed_at`, `armed_by` and `replaced_by_session_id`. An armed target covers every session under it, also those started later.
- **Writers**: `watchman arm` and `watchman disarm` (owner verbs, refused under an AI agent's markers), which the Desktop runs, and the Go hub for the phone ([go-hub.md](go-hub.md)). All write through `internal/watchmangoal` or `internal/db` and then run `watchmanact.SyncArming`, so the rows, the sidecar and the git hooks have one implementation.
- **Verbs**: `watchman arm --session N | --target N | --all-running [--only ids]` with `--check`, `--hand-over-file`, `--instructions-file`, `--undo-take-back`, `--json`; `watchman disarm --session N | --target N | --all`. `--check` writes nothing. The JSON keys are pinned by `TestWatchmanArm_JSONKeysPinned`.
- **The first hand-over on a workbench** turns Watchman and Agent analytics on in the arming's own transaction (`watchmangoal.PlanTurnOn` takes the learning estimate before it). A hand-over that is refused, or crashes before its commit, leaves both off. The learner is woken after the commit.
- **`--all-running`** arms all or nothing. A session that ended since the confirmation is dropped (`dropped`) and the rest are armed; a batch left empty refuses, and so does a single `--session` that ended.
- **Take back** stops new decisions. An item already deciding finishes and races normally (WATCHMAN-02). It removes the session's own row and the rows of the sessions it replaced ([watchman-sub-sessions.md](watchman-sub-sessions.md)). A session also covered by a target stays covered until the target is taken back.
- Every change nudges the daemon.

## The mode

`watchman.Mode` is pure: armed gives `sleep` since `armed_at`, else `off`. The owner's presence, away state and sleep window do not matter: the hand-over is the delegation. The app shows no mode word. `watchman status --json` has `mode`, `mode_since`, `armed_sessions` and `daemon_running`.

## Agents that cannot be handed over

- **An unguarded agent** (`Caps.Unguarded`, today Antigravity: [agy-harness.md](agy-harness.md)). No path arms it (`watchmangoal.ErrUnguarded`), an armed target does not cover it, and Watchman starts no session on it (`agent_unguarded`). The Desktop reads `caps.unguarded` of `agents --json`, and an answer without the field counts as unguarded. The iPhone offers no **Hand to Watchman**.
- **A silent plugin** (`Caps.HookPlugin`, today OpenCode). The plugin is what enforces the limits, so its heartbeat must be there: `terminal_sessions.hook_plugin_at`, set by a state or stop hook with `tool_guard: true`. `db.SilentHookPlugin` is asked inside every arming transaction. A session or the phone is refused (`watchmangoal.SilentAgentError`), `--all-running` leaves the session out, and `arm --target` writes nothing and names the session (`watchmangoal.TargetEnforced`).

**The heartbeat.** Only a run its session host watches gets it (`sessionhost.RunWatched`, the run's token in `WATCHTOWER_RUN_WATCHED`), so a session under an older host is refused (`TestWatchmanRefusesARunItsHostDoesNotWatch`). Each run clears the mark before its agent starts (`workbench run-started`, `db.StartHookPluginRun`), and a hook stamped before that start sets nothing.

**The host stops a covered session** whose plugin stays silent or whose guard is lost, and types its first prompt only after the plugin marked itself ([adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md), "The session host watches such a run"). After such a stop:

- Watchman does not start the session again, and no next task starts on its armed target (`db.WatchmanDriveHeld`, asked by the drive and in the start's claim).
- The hold ends when a session under the target was started since and ran, when the owner marks the item done or judges it, or when he takes the target back and hands it over again. Deleting the session that ended the hold brings it back.
- Fix sessions, handover starts, stall restarts and the target's finish do not ask for the hold.
- The host stops the program before it records the stop, so a tick between the two may start one more session, which is watched as well (`TestDrive_SilentPluginStopIsNotRestarted`, `TestDrive_PluginStopBeforeTheClaim`).

**Accepted gaps**

- Between the host accepting a run and the run marking itself, the previous run's mark still counts. The host's watch stops a session armed in that gap.
- A session under an older host that moves below an armed target is covered, and nothing stops it when its plugin is silent.
- Arming an armed target again is refused while one of its sessions is silent, though the target stays armed. `watchman instruct` still changes its text.

## Instructions

`watchman_instructions` holds the owner's text per `scope`: `session`, `target` or `workbench` (the project goal). It is apart from the arming, so Take back keeps it. Text is trimmed and clipped to 2000 runes (`db.ClipWatchmanInstruction`); an empty text deletes the row; a file over 64 KiB or with a NUL is refused.

- **Writers**: `watchman arm … --instructions-file F` (in the arming's transaction, `ArmWatchmanSet`; without the flag the stored text stays), the hand-over, the owner verb `watchman instruct --session|--target|--workbench N --text-file F`, and the Desktop's Goal field. A workbench is instructed, never armed.
- **Readers**: `LiveDecide` gives the model `Project: … / Target: … / Session: …` in that order, then who merges (`watchmanMerges`). The target is the oldest-armed one that covers the session. The narrower text wins, all win over the profile and the precedents, and none lifts a hard limit: the Go tables run before and after the model (WATCHMAN-01).
- A failed read is logged and the item is decided without that text. An item with the contract fact fails the attempt instead ([watchman-reviews.md](watchman-reviews.md)).
- The project goal is read for the workbench of the session's folder, else of the session (`db.WatchmanProjectInstruction`). A session being deleted reads none (PROJ-17).
- The backtest never sees these texts. Upkeep prunes rows whose session, target or workbench is gone.

**The Goal field** (`WatchmanGoalSection`). **Save** compares with the text it loaded (`WatchmanInstructionQueries.saveWorkbenchText`) and writes only when the stored goal is still that text and the workbench exists. Otherwise a banner says the goal changed (**Reload**) or the workbench was merged or deleted; the typed text stays. A failed read shows no field, so nothing is cleared unseen.

**A workbench merge carries the goal** (`workbenchfolders.Merge`): it moves to a survivor without one, else it is appended as `From workbench <name>:` (`goal_merged` `moved`/`appended`). A result over 2000 runes refuses the merge with `goal_too_long` before anything is written.

## The sidecar

`<workspace>/watchman.armed` lets hooks read the arming without the database (`watchmanact.WriteSidecar`, `RefreshSidecar`, `ReadSidecar`): `session <id>` and `worktree <path>` lines, `targets-armed`, one `limit <kind> <pattern>` per limit of the owner.

- It is replaced by an atomic rename under a flock held from the database read on, so a later read is a later write.
- `limits-unavailable` stands for limits that could not be written or read. When the guard cannot read the database either, it denies every tool call of an armed session. The line stays until the next sync rewrites the file.
- **Nothing in `SyncArming` fails the change**: it runs after the commit, so the hand-over or Take back stands. `arm` and `disarm` still succeed and print a warning (`sidecar_error` in the JSON), and upkeep repairs the file and the hooks at its next cycle. Unknown lines are skipped.

## Upkeep (`phaseWatchmanUpkeep`, every cycle)

1. It writes missing lines of the goal chats first. It runs at most 5 feed passes a cycle and prunes only once one writes nothing; an error keeps every row for the next cycle.
2. It prunes arming rows of ended or deleted sessions and removed targets. A session keeps its row while its handover or merge is open.
3. It rewrites the sidecar and checks the git hooks of each armed worktree.
4. It holds the Mac awake while any row exists (`Watchtower: Watchman has a session`), and releases it with the last.
5. It records a `watchman_gaps` row when the wall clock ran 10 min or more ahead of the monotonic clock while armed: the Mac slept. A forward clock jump looks the same.

Each failure is logged and retried on the next cycle.

## The brief

An armed session's brief carries `watchmangoal.HandedOverText` (PROJ-12): the owner handed the session to Watchman, do not wait, keep working; with a goal not reached also the goal's target and what to report. A failed read leaves it out, logged. The `watchtower-workbench` skill says a Watchman **Approve** counts as the owner's for merging into a branch other than main.

## Desktop

`WatchmanCenter` runs the CLI; all copy is in `WatchmanArmingCopy`.

**Following the arming.** `observeArming(pool:)` uses a GRDB observation for this process and a reread every second (`armingInterval`) for the CLI's and the daemon's writes. `armedState(sessionID:)` says directly or through a target, with the goal's criteria and merged tasks, counted as Go does. A changed count is published without a status reload (`WatchmanArmedState.withoutCounts`).

**Panes.** The one session that shows a goal's view (`heldSessions`) has it instead of its terminal and Workchat, and goes back to its earlier mode after Take back ([watchman-view.md](watchman-view.md)); the goal's other sessions keep theirs. Without a goal, or finished, it keeps its panes. A finished session has Take back without Undo, which Go refuses.

**The strip button** (`WatchmanArmControl`) reads `Watchman · 7/10 tasks · 10 h`, or `Watchman · learning <p>%` while the workbench learns (at most 99 %). It is as wide as the Watchman and mode buttons together, so the strip keeps its width.

**Goal reached.** The tower drops the arming rows when the goal is reached. After that the unarmed button says `Goal reached`, only for a session Watchman had (`WatchmanGoalQueries.hadWatchman`): a hand-over line about that goal, an item of the session under the goal's tree or without a target, or a successful start there.

- A session taken back before the reach still says it. So does one with an item without a target from an earlier goal.
- One held only through its target or parent, without such a row, does not say it. Neither does one handed over under an outer goal that then moved below a nested goal.

**Take back** appears only with a row of the session's own. A bar offers **Undo** for 8 s (`WatchmanTakeBackBar`, in memory only). `watchman disarm --json` prints `taken_at`, and `arm --undo-take-back --taken-at T` refuses when a newer Take back came. The first transaction to delete the row wins; a Take back that lost says nothing and offers no Undo. A refusal the CLI printed is final; only a lost reply is settled by reading the row.

**Still covered by a target.** The menu names every armed target above the session, and a notice stays after Take back while one of them is armed (`armNotice`). `SessionLineHint` says what to take back before a line left in the hidden terminal can be reached.

### The sheet (`WatchmanArmSheet`, `WatchmanArmSheetModel`)

Every hand-over opens it: `.firstTime` (what turns on, the limits, warnings, the accepted risk), `.short`, `.tray`, or `.edit` for the instruction alone. The instruction field is clipped at 2000 and filled from the database right before the sheet opens. When the stored text is unknown, an empty field is never sent, so nothing is cleared unseen. A failure keeps the sheet and its text.

**A session's goal**

- The sheet opens on one read of the goal (`WatchmanGoalQueries.snapshot`); a failed read opens no sheet. Without a goal `watchman goal draft` fills the fields the owner left alone. A draft that comes after the save or the close is dropped.
- It saves with `arm --session N --hand-over-file -`, naming the target and revision it opened on. A goal that moved meanwhile gives `Changed elsewhere — reload` and keeps the typed text.
- A lost reply is settled by the database: the sent goal one revision on, with the session's arming row, means it landed.
- **Goal and criteria…** edits the goal shown and leaves the arming alone. A directly armed session without a goal is saved with `only_armed`: `HandOver` refuses with `ErrTakenBack` in its transaction when the row is gone, so an edit never arms a session taken back.

**Who merges is settled before anything is written** (`mergingStops`). A setting that cannot be read refuses. One not chosen yet shows the picker; one that differs from the pick shows the stored value; both need a second confirmation. Another writer's choice stored first wins.

**A target** saves in steps (`handOverTarget`): `goal set --revision`, `settings set --if-unset`, `arm --target`. A failed step stops there: what is saved stays, nothing is armed, and **Retry** repeats only the rest. The arm carries no revision, so the target is armed on the newest goal.

**The tray** (**Hand all running sessions to Watchman**) takes only sessions whose own target has a goal and whose project has its choices (`trayStandings`), through `--only`. It counts the others by reason, and computes the set again at the confirmation. Go refuses the whole batch when a goal is lost after that.

### Profiles and limits

The workbench's Watchman section has **Edit** and **Unpin** on a category's rules and **Remove** on the owner's limits (`WatchmanProjectSettingsSection`). Adding a limit (`watchman limits add`) and setting the sleep window are CLI only. `limits add|remove` rewrite the sidecar; when that fails, the change stays and a warning is shown. Adding a limit that exists changes nothing: it returns the same id and keeps who added it first (`ON CONFLICT DO NOTHING`).

## Code and tests

`cmd/watchman_arming.go`, `cmd/watchman_instruct.go`, `internal/db/watchman_arming.go`, `internal/db/hook_plugin.go`, `internal/watchmangoal/turnon.go`, `internal/watchmanact/sidecar.go`, `internal/daemon/watchman_upkeep.go`; `WatchtowerDesktop/Sources/Services/WatchmanCenter.swift`.
