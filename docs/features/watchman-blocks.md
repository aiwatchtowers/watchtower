# Watchman — what holds a task

A held task is one the drive cannot go on with: it is `blocked`, or it waits for a step, an ask, a stopped command or another task. This note says how the one reason is chosen and shown, how blocks end by themselves, how a plan sets holds, and how the owner's answer reaches the agent. Overview: [watchman.md](watchman.md). How to use it: [the guide](../guide/features/watchman-blocked.md). Spec: `docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md`.

## Data

- `targets.blocked_who`, `_on`, `_step`, `_why`, `_until`, `_at`, `_asked_at`: the step. `needs_owner_at`, `needs_owner_text`: when the block first needed the owner. The trigger `targets_clear_block` empties them when the status changes.
- `targets.blocked_by_plan`, `targets.blocked_plan_line`: a hold that came from a plan, and the plan line the owner released.
- `watchman_lines`: lines to type into a session. `watchman_items` guard columns: [watchman-passes.md](watchman-passes.md).

## Which reason is shown (`internal/watchmanblock`)

A task is held while it is `blocked`, or carries the agent's step on a board where `blocked` is turned off (`db.TargetHeldSQL`). The first row that fits is shown:

| Row | Shown | Buttons |
|---|---|---|
| 0 the owner's hold | "You put this task on hold." | **Go on** |
| 1 a stop | the question about the command | **Allow**, **Don't allow…**; for a pull request that could not be read, or that nobody read within 2 minutes (`ReadWait`: the service may be off), **Try again** and **Don't allow…**; with no pull request number only **Don't allow…** |
| 2 an open ask | the ask's title | **Answer** |
| 3 a parked item | its text | **Decide** |
| 4 the owner's step | the step; the why is under **Details** | **Done**, **Can't do it…** |
| 5 a wait | "Waits for #N, …" or "Waits: <step>." | none while Watchman watches it; over: **Go on**, and **Keep waiting** for something outside |
| 6 no step, or the awaited task is gone | "Watchman is asking the agent what it needs.", then "Watchman asked…"; not handed over: "The agent did not say what it needs." or "#N, the task it waits for, is gone." | none for 30 minutes, then a text field and **Send**; not handed over: **Ask the agent**, **Unblock…** |

- Rows 1 to 4 are `needs you`; 5 and 6 are `waiting` until they are over or unanswered. When the agent's session has ended, **Start the agent again** stands in place of **Allow**, **Done**, **Ask the agent** and **Go on**.
- In place of **Go on** (rows 0 and 5) the block carries `start_verb: "go-on"`: the Mac runs that verb first and starts the agent only when the reply is `ok`.
- When that start fails the block is over and nobody works on the task, so the red notice ("Could not do it: …") carries **Start the agent again** in the panel and in the journal, and stays until a session of the task runs, however it was started (`TerminalCenter.onRowRunning`, `WorkbenchesViewModel.onWorkStarted`); on the board **Work on It** is the main button again.
- Without `start_verb` it only starts the agent and the block stays. **Unblock anyway…** is under **Details**; on a stop it also refuses the stopped command.
- For 30 minutes after an answered ask, rows 4 to 6 that would need the owner read "You answered. The agent goes on.", with no button and not `needs you`. The key stays the same. Two things end it early: the agent names its step again, the same one too (a new block), and the awaited task is done ("#N is finished. Go on?", or Watchman ends the wait).
- A wait for something outside shows "Checked again on <time>." in a handed-over session and "You are asked again on <time>." in another.
- A wait that Watchman should have asked about but did not within 10 minutes needs the owner, so a stopped daemon never hides a block.
- Each block has a **key** (16 hex digits over the row, the item or ask, the stored step with its times, and for a merge or a push what a yes would do).
- The words shown and the step's why are not in it: the same step with another `why` is the same block, and the owner is told once, unless he answered an ask on the task since.
- A press sends the key it saw; when something else holds the task now, nothing is written and the reply says `moved`.

## Where it is shown

The card is in the task's detail in Watchman's panel, in the journal and in the board's side panel (`WorkbenchTargetPanel`), all on one desk (`WatchmanBlockDesk`), so a press or a note begun in one place goes on in another.

On the board (`WorkbenchTargetHold`) the open target is read with `watchman block show` on open, when it changes, after a press and every 10 s, after a cheap database check, so only a target that may be blocked starts the CLI. During the first read an empty card keeps the place, and **Work on It** is not the main button. A read that fails keeps the question on screen; with none it shows "Could not read what this task waits for.", and the next look 10 s later reads again.

### Blocks that end by themselves (`watchmanact.CheckBlocks`)

A pass over the held tasks on every tick of the twin's loop, with no model and no network. Its lines go only to sessions that are handed over (WATCHMAN-04), at most one question per session and pass:

- the awaited task is done: the block ends, `Watchman: #A is finished. Go on with #B.`; dismissed or deleted: the agent is told and names a new step;
- nobody said what is needed: the agent is asked once; no answer in 30 minutes makes it the owner's;
- a wait for something outside is over (its `until`, else 24 hours): the agent is asked whether it still waits;
- an owner's pass unused for 10 minutes: one reminder; unused at its end: the stop comes back and holds its task again, with "The agent did not use it in time." A push that ran uses the pass up;
- the owner's own hold is never ended or asked about;
- after an ask on the task is answered the agent has 30 minutes before Watchman asks or the task needs the owner.

The first time a block needs the owner, `needs_owner_at` is stamped, and that sends `agent.task_needs_you` once per block ([notifications.md](notifications.md)). The notification's text is redacted; the card shows the step as the agent wrote it. An ask sends its own notification instead.

### Holds from the plan (`watchmanact.SetPlanHolds`)

A task whose intent names a plan task (`<path>.md — Task <n>`) waits for the targets of the tasks its "Depends on:" line names, so the drive does not start it before them. The hold is a block with `blocked_by_plan = 1` on the first unfinished one; when that finishes, `CheckBlocks` moves it to the next or frees the task.

- **Forms read** (`internal/plantask`): `Task 3, Task 5`, `Tasks 1, 2 and 4`, a range with a hyphen or a dash (`Tasks 25–34`: each task in it), and `all`, `all tasks`, `all above`, `all previous tasks`: every task of the plan with a lower number. `none`, `nothing`, `n/a`, `no`, `no other task` and `no dependencies` say there is none, alone or before a mark (`none. Task 19 waits for it`). Any other text (`No deploy until Task 3 is done`) names nothing and is logged; Watchman does not guess from file names.
- **A line that closes a circle** holds nothing; a circle is one of the board's unfinished targets, each read in the copy of the plan that counts for it (below).
- **When:** at a hand-over, at `watchman arm --target`, after `create_targets`, and in a daemon pass right before each drive (`HoldPlanTasks`). The pass goes over the armed targets, a single task armed alone included, and the targets of the armed sessions.
- **The daemon pass** covers what the others miss: a process that died before it set the holds, an intent changed by `update_target`, a task the owner made. It reads no plan for a target with no free `todo` task that names one and no task a plan holds, and opens no write transaction when nothing changes. It runs only while background AI is allowed, as the drive does.
- **The drive** starts a task of a plan only when that pass judged it, with the same intent, and stored its holds; the start's claim compares the intent once more. A task that has no hold only because somebody has it, or because it is not under control, does not count as judged: either may be over before the drive looks. A pass that failed, or an intent changed since, costs the task one pass.
- **Where:** only on a task under control (WATCHMAN-04): it or a target above it is armed, or an armed session is bound to it or to a target between it and its nearest goal. The tasks it waits for are looked up in the whole tree, from the topmost target above it, so they may be outside. After a Take back a hold only ends, it never moves.
- **Whose:** a hold is written only on a free leaf in `todo`, or over one a plan set. The block of an agent or of the owner stays, and a task that a session has (its own, or one on a group above it, as for the drive), or that has a start in flight, gets no new hold. All of this is read again inside the write transaction.
- **A target above that the owner moved last keeps its status.** Where the status `blocked` of the held task would change it, the hold is the step alone: the task stays in `todo` with its step, and the drive does not start it. A move he makes after the hold stands too.
- Limit: when a hold with the status `blocked` ends, the task goes back to `todo` and the targets above follow it (PROJ-05), one he moved during the hold included.
- **The owner's release stands.** When he takes a task out of a block (moves the card, **Unblock**, **Go on**), whether the plan, an agent or he himself wrote it, no pass and no arm holds it on the line its plan has for it, after a restart either. `targets.blocked_plan_line` keeps the line he released: the plan, the task and the numbers of the tasks it depends on (for `all`, those of every task before it). A new hold comes only when that changes.
- After a block that was not the plan's the column is `* ` and the task's intent until the next look at the plan puts the line in; a task that names another plan task by then is not released from that one. A snooze only puts the task off, so it is no release: the plan holds the task again when it is back. Limit: an agent's `update_target` is no release, even when the owner asked the agent for it; the plan holds the task again.
- **Which copy of the plan:** each lane works in its own checkout, and the copies may differ, so the copy nearest to the task counts: of an unfinished session bound to the task, then to its group, then elsewhere in that group, and so on up to the root; the newest session first among equals, the workbench's folders last. So a lane that starts, ends or has an older copy changes nothing for the tasks of another lane that has a session.
- **While a task is released**, the nearest copy that still has the released line counts before any other, however far it is, so a session that starts nearer does not undo the release.
- **Limits of the copy rule**: an old copy elsewhere can keep a release alive after the lane's own plan changed; when a lane's last session ends and no other copy has the released line, the next nearest copy counts, and the release does not cover its line; and for a task whose lane has no session of its own, the newest of the other lanes' copies counts.
- **A plan that no folder has** changes nothing, and neither does one that lacks the task: a log line names the plan and the tasks, once until it changes. The drive does start such a task when it is free. A hold already set still ends when its task finishes. An intent that names no plan task any more ends the hold.
- **Between the read of a plan and the write of the holds** the files are not locked, so the write compares, in its transaction, what the read went by (`db.PlanTask.staleFor`): the plan task the intent names, and the target's own mark (`blocked_plan_line` and whether it holds). Where the task names another plan task by then, or was released or held since by a line other than the one that was read, that look writes nothing on it and the drive does not start it; the daemon's next pass reads again.
- **Where such a task is held by a plan by then**, the whole look writes nothing and none of its tasks counts as judged: that hold may be turned round in the plan, so the wait of a task behind it would look like a circle and leave it free too early.
- **Who wins**: the owner's release wins over a hold worked out from another or an older copy of the plan, and an older read does not replace a newer hold. A hold that is over still ends on a task no longer handed over. A process that dies between the two has written nothing, and the next pass starts from the stored mark.
- **Limits of that compare**: a release of a block that was not the plan's, not yet put to a line at the read (`* ` and the intent), looks the same when the task is blocked and released again with that intent before the write, so if the plan changed meanwhile the older line is noted and the next pass can hold the task again; and a hold that a newer look ended leaves no mark, so an older read can bring it back until the next pass.

## Lines to the agent

- A press writes its line in `watchman_lines` in the same transaction as the settlement, and the daemon types it: into the session, else another unfinished session of the task, else as the first line of the task's next session.
- A line about a pass goes only to the stopped session and dies with the pass. A press is the owner's word, so its line is typed also into a session that is not handed over.
- No such line goes to the clipboard: a session that cannot take a paste gets it at its next start. A run that cannot take a paste is tried again after 5 minutes.
- A line caught by a crash in the middle is typed once more, starting `If you have not seen this yet: `, and never a third time. The line after a denied prompt is stored the same way, so it survives a restart.
- A start that ran ends its lines as `opened`; a line still `opening` after 2 minutes is offered again.

### Verbs

- `watchtower watchman guard allow|deny|retry <item> [--note] [--seen <key>] [--json]` settles a stop; `retry` reads the pull request again and takes neither a note nor `--seen`. `guard show <item>… [--json]` prints the question of a stop and writes nothing. `guard push-check` is the pre-push hook's own.
- `watchtower watchman block done|cant|unblock|go-on|keep|ask|send <target> [--note] [--seen <key>] [--json]` is each other button. `send` needs a note, `keep` takes none, a note has at most 2,000 characters. `--seen` is the key of the block the owner looked at; another key answers `ok: false, moved: true` and writes nothing. `ok: true, moved: true` from `guard allow` is another case: the pull request changed on GitHub and the new question is stored.
- `watchtower watchman block show <target>… [--json]` prints what holds 1 to 50 tasks and writes nothing: `{"blocks": [{"target": 6, "block": {…}}]}`, the block `watchman progress` has. A task that is not blocked, is unknown or has open or done sub-targets is left out.
- `cmd/testdata/watchman_press.golden.json` holds each press of the Mac with its arguments and reply; `TestWatchmanPress_ContractWithTheMac` (Go) and `testEveryPressSendsTheSharedCommand` (Swift) read it.
- JSON: `ok`, `settled` (somebody was faster), `moved`, `told` (the line was typed now), `later` (when the agent reads it, if not now: at its next run, or when the background service runs), `error`.

## "Run it yourself"

An ask that only requests "run this for me" is not handed to the owner: Go adds the choice `run it yourself` to an ask's options (`internal/watchman/runyourself.go`). The agent reads `Run it yourself in this session. If it is stopped, do what the message says.` The choice is not offered when the ask names a merge or a command that is the owner's.

## Limits

- With `blocked` turned off on the board and a lead session's stop on the parent target, the agent going on is not noted on that stop, so **Allow** there still gives a pass.
- With `blocked` turned off, a start check that was skipped because of a step is settled and not repeated after `blocked: null`; the merge gate still judges the task before its work lands.
- Blocking a task clears its board column, as before.
- In a session not handed over **Ask the agent** stays on the card after a press; a second press within 30 minutes says "Already settled."
- "You answered. The agent goes on." may stand for up to 30 minutes although the session has stopped: a session that is not finished counts as live, also when nothing runs in it (after a restart of the Mac).
- An armed agent that runs `watchman block show` is sent back, as for the other `block` verbs.
- A block is answered on the Mac only; the phone shows the notification.

## Tests

`TestWatchmanPress_ContractWithTheMac` (Go) and `testEveryPressSendsTheSharedCommand` (Swift) over `cmd/testdata/watchman_press.golden.json`; `internal/watchmanblock`, `internal/plantask`, `internal/watchmanact/plan_holds_test.go`. Contracts: WATCHMAN-01 ([watchman.md](../inventory/watchman.md)), PROJ-19 ([workbench.md](../inventory/workbench.md)).
