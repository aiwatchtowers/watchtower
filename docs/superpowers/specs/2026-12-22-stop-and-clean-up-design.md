# Stop and Clean Up — end the processes that hold a deleted session's worktrees

**Board:** #2999. **Size:** small. **Mockup (approved, ask #2923):** [docs/design/mockups/stop-and-clean-up](../../design/mockups/stop-and-clean-up/README.md).

## Why

A deleted session whose worktree has a live process in it comes back as **Not fully cleaned: 1 worktree — a process is running in it.** The row does not say which process, and **Clean Up Again** gives the same answer until the owner finds and ends the process in a terminal. Typical holders are agent processes of sessions that finished days ago.

## Goals

1. From the row, the owner sees which processes hold the worktrees and whose they are.
2. One confirmed press ends them and runs the cleanup again.
3. Nothing else changes: what the cleanup keeps, it still keeps.

Not in scope: the Clean Up screen, the iPhone, SIGKILL, unticking single processes, ending a process without a confirmation, finding old agent processes that hold no worktree.

## Decisions

| Decision | Source |
|---|---|
| The button exists and works after a confirmation; this amends PROJ-18 | ask #2922 |
| SIGTERM, at most 5 s of waiting, never SIGKILL; then the cleanup runs again by itself | ask #2922 |
| **A shell gets SIGHUP together with SIGTERM** (goes beyond ask #2922, needs this review's approval) | own choice, see "Which signal" |
| The process id and start time are checked again right before the signal | proposed in the text of ask #2922; the code already does it |
| A process of an unfinished session is not stopped; the session is named | ask #2922 |
| Uncommitted and unpushed work is never removed; automatic cleanup never stops these processes | ask #2922 |
| Button place, sheet, wording, "Will not stop" rows, no sheet when nothing runs | ask #2923 |
| A process is matched to its session through the session hosts, then its environment | own choice, see "Whose process it is" |
| Programs a listed process started are shown on its row and stopped with it; they cannot be unticked | own choice, see "Rows" |
| Nothing is stopped in a worktree that a process or session we may not stop keeps | own choice: the worktree stays, or the process may be that session's. An unfinished session counts however long it has been silent |
| **A leftover whose owner macOS hides can be stopped; its row says the owner is unknown** (needs this review's approval) | own choice, see "Leftovers" |
| A process whose owner could not be read because of an error is not stopped; the owner ends it by hand | own choice: fail closed |
| Agents cannot list or stop processes with this command | own choice, see "The command" |
| A confirmation is used once and does not survive a restart of the app | own choice, see "Failures" |

## Approaches considered

- **Go lists and stops, inside the cleanup command — picked.** The scan, the re-check, the signal and the lock are already there, and only one place decides what may be signalled.
- Swift sends the signals: a second scanner and a second set of safety rules. Rejected.
- Let the session host end its runs: it does not know a process that outlived its host, and its stop ends in SIGKILL. Rejected for the stop; the hosts are still asked whose a process is.

## Design

### Terms

A **holder** of a worktree is a process `catchProcesses` (W5) counts against it: a blocker of `OrphansIn`. Language servers are not holders. Orphans keep today's path and are not listed.

Holders are read only from worktrees of the session's plan that are kept with `process_running` or `process_unknown`. A worktree kept for an earlier catch (uncommitted changes, a lock) offers nothing to stop.

The catches after W5 (unpushed commits, a git operation, a nested repository, ignored files) are run for the listing too. If one of them would keep the worktree, its rows say so before the owner confirms: "Its worktree will stay: unpushed commits". The stop is still offered, because without it the session itself cannot go.

### Whose process it is

The number of a session is unique only inside one workspace, so a number alone proves nothing. Two sources are used, in this order:

1. **The session hosts.** The current host and the earlier ones (`LegacySockets`) list their live runs with pid, row and `Scope` (the workspace). A process that is such a run, or descends from one, belongs to that row of that workspace.
2. **The environment.** Otherwise `WATCHTOWER_TERMINAL_SESSION_ID` is read from the process (`sysctl kern.procargs2`). macOS returns no environment for its own binaries (`/bin/zsh`), so such a process counts as **hidden**, not as one without the variable. The walk goes from the process up through its ancestors to the first one that is not hidden, and that one decides: it has the variable or it does not. If the walk reaches pid 1 with every process on it hidden, it is a **leftover**, see below. The number is believed only when that row exists here and belongs to the session's workbench.

A new optional `Deps.SessionOf` holds both reads (nil = the real ones).

| Result | Shown as | Stopped |
|---|---|---|
| A finished or delete-requested session of this workspace | Session “T”, finished N days ago / Session “T” | yes |
| An unfinished session of this workspace | Will not stop: session “T” is not finished | no |
| A host run of this workspace whose row is gone | A deleted Watchtower session | yes |
| A host run of another workspace | Will not stop: it belongs to another Watchtower workspace | no |
| Only the environment names it, and no such row is in this workbench | Will not stop: could not tell whose it is | no |
| The deciding process has no variable, or the walk meets an ancestor of another user (`login` in a terminal app) | Not a Watchtower session | yes |
| A leftover: every process up to pid 1 is hidden | Could not tell whose it is: it has no running parent | yes |
| A read failed on the way | Will not stop: could not tell whose it is | no |

**Leftovers.** A `/bin/zsh` or `/bin/sleep` that lost its parent is the case this button was asked for, and nothing can prove whose it was. Refusing it would keep its worktree for good. It is offered, and the row carries the warning in amber, because three things bound the risk:

- It is not a live session: the hosts name every live run, and a leftover neither is one nor descends from one. At most it is a background program some session left behind.
- If the agent folder of any unfinished session is in the same worktree, silent for days or not, nothing there is stopped (below).
- The owner confirms it by name, pid and folder.

What remains: a background program that an unfinished session of another worktree left running here can be stopped. The owner's rule from ask #2922 (never stop an unfinished session's process) cannot be checked for it, so the row says so and this review decides.

These are never stopped, whatever the session:

- a process of another user: "Will not stop: it runs as another user";
- a process whose folder the scan cannot see: "Will not stop: could not see its folder";
- Watchtower itself (an executable in a `Watchtower*.app`, a `watchtower` binary that no stoppable holder started) and every ancestor of the cleanup command: "Will not stop: it is part of Watchtower";
- every other holder of a worktree that will be kept by something this command may not stop: a refused holder ("Will not stop: claude (pid 5377) keeps this worktree") or an unfinished session whose agent folder is in it ("Will not stop: session “T” keeps this worktree"). Unfinished here means not finished and not delete-requested, **however long it has been silent**. The session guards every worktree the process's folder or executable is in, whatever keeps that worktree. "In" means the innermost worktree, for the process and for the agent folder; an executable in the main checkout does not count. This is wider than W6, which forgets a session that is not live and has not reported for 24 hours. The wider rule only limits the stop; W6 and what the cleanup removes do not change. To go on, the owner finishes or deletes the named session. A process whose folder cannot be seen holds every worktree of the plan, so then nothing is stoppable and the button is off.

**Limits.** For a process no host knows, the environment is the claim of the process or its ancestor: a program that clears or forges the variable is shown wrongly. Two workspaces with a workbench on the same folder and the same session number cannot be told apart that way either. The owner still sees the name, pid and folder before confirming.

### Rows

One row per topmost holder. A holder started by another listed holder joins that row when both are stoppable, belong to the same session and are in the same worktree ("and 2 programs it started: node, watchtower"); otherwise it has a row of its own. This covers an agent's MCP servers. Confirming a row confirms its programs too, and each has its own key.

A program the holder started that works outside the worktree is named on the row as well, because it may end with its parent. It gets no key and no signal, and the title does not count it. If any descendant belongs to an unfinished session, the row is refused as `session_unfinished`; if one is, or descends from, a live run of another workspace, as `other_workspace`. An unfinished session wins when both are present.

### Which signal

Interactive zsh and bash ignore SIGTERM and exit on SIGHUP; a shell script under `nohup` is the other way round. Sent one after the other, SIGTERM and SIGHUP end both kinds (all four cases checked on macOS). So a holder whose executable is a shell (`sh`, `bash`, `zsh`, `fish`, `dash`, `ksh`, `tcsh`) gets SIGTERM and SIGHUP at once, as systemd does with `SendSIGHUP`. Every other holder gets SIGTERM only. Nothing gets SIGKILL.

### The command

Both forms belong to `watchtower workbench cleanup --session N`:

- `--processes --json` — read-only, on the read-only database handle, signals nothing. Prints `{"processes":[{"key","pid","name","worktree","folder","worktree_stays","session_id","session_title","finished_at","stoppable","leftover","refusal","programs":[{"key","pid","name"}]}]}`. A program outside the worktree has an empty `key`; `worktree_stays` is a reason code of today or empty. `refusal` is a code: `session_unfinished`, `unknown_owner`, `other_workspace`, `other_user`, `unknown_folder`, `watchtower`, `worktree_kept` (with `kept_by`, the text of the holder or session that keeps it).
- `--apply --stop-process <key>` (repeatable) — `<key>` is today's `process:<pid>:<start>`.

Both are refused with exit 2 inside a terminal session (`WATCHTOWER_TERMINAL_SESSION_ID` is set), and with `--sweep` or `--automatic`. `--stop-process` also needs `--apply` and refuses `--item`. The agents' allow rule covers `workbench cleanup`, so the refusal is what keeps an agent out. `Request.StopProcesses` is set by this flag only: `AutoRun`, the repository pass, the daemon and the phone's close never set it, and `NoTerminate` wins over it.

### The apply with confirmed processes

Under the locks `Apply` already takes:

1. Evaluate, as today. A failed read of the scan, database or git ends the run before any signal.
2. Compute the holders again from that evaluation. A confirmed key is signalled only if it is a stoppable holder now. A key that is gone counts as exited. A key that is no longer stoppable is `refused`.
3. Signal each one through `Terminate`, which re-reads the start time and user right before the signal and now takes the signals to send. One failure does not stop the others, and an error here is not an outcome yet: a program often ends right after its parent, and `Terminate` then fails on a pid that is gone.
4. Re-scan until all have exited or 5 s have passed. The limit is shared, not per process. The scan decides the outcome: a key that is gone is `exited`, whatever `Terminate` said; one still there is `failed` when its signal failed, else `survived`.
5. A session stops counting as live for this run when it is finished or delete-requested in a fresh read, one of its processes was stopped, and no process in the scan is its own any more. This holds for the whole live list, whatever put the session there: the app's `--live-session` or an earlier session host the command asked itself (`addLegacyLive`). Without this, W6 would keep the worktree of the run just ended, also for an old agent in an earlier host.
6. Evaluate again on fresh facts and go on exactly as an apply does today, with every catch.

The result gains an optional `stopped` list: `{key,pid,name,outcome,error}`, outcome `exited | survived | refused | failed`. It is absent when the flag is, so today's JSON does not change.

A holder that appeared after the listing was not confirmed. It is not signalled, and its worktree stays.

### The app

- `SessionAutoCleanupOutcome.notFullyCleaned` carries a `NotFullyCleanedMark {text, heldByProcess}` instead of a `String`; `notFullyCleaned` in the view model stores it. `heldByProcess` is true when a `couldNot` item has `process_running` or `process_unknown`, or when a process that was signalled still runs.
- The row shows **Stop and Clean Up…** in place of **Clean Up Again** when `heldByProcess`; the ⋯ and context menus follow the same rule.
- A press checks `markedRowIsFree`, turns the row's actions off and runs `--processes` (60 s limit). An empty list runs the cleanup at once. Otherwise the sheet opens. The sheet scrolls past six rows, its title counts the processes that will be signalled (rows and the programs on them that have a key), and its button is off at zero, where the title reads "Nothing to stop for “T”".
- Confirming checks `markedRowIsFree` again, then queues the row as Clean Up Again does, with the confirmed keys. `applyInBackground` passes them as `--stop-process` flags. The keys live only in the queue entry and are dropped once used.
- After the run, a `survived` or `failed` process is named: "Not fully cleaned: 1 worktree — zsh (pid 5410) did not stop." For several: "zsh (pid 5410) and 2 more did not stop." It is named also when every worktree that stays is kept on purpose: "Not fully cleaned: zsh (pid 5410) did not stop." In every other case the text is today's.

## Failures

| What happens | Result |
|---|---|
| The listing fails or times out | No sheet, nothing signalled. The row reads "Not fully cleaned: could not list the processes" and offers Clean Up Again |
| A process ends by itself just before its signal | `Terminate` fails, the scan no longer has it: `exited` |
| The pid was reused | Its start time differs: the old key counts as exited, the new process is not signalled |
| A process ignores its signal | Its worktree stays and the row names it; the others are cleaned |
| The system refuses the signal | Outcome `failed`, same row text; the other processes are still stopped |
| The command dies after the signals | The worktrees stay, the lock is released by the system. The row reads the run's error and offers Clean Up Again |
| The app quits while the sheet is open | Nothing was signalled; the next launch runs an ordinary cleanup |
| The app quits during the run | The quit ends the command as today. The next launch runs an ordinary cleanup without the keys: a confirmation is never stored and never repeated |
| No session host runs | Its socket is absent: no runs there, the environment decides |
| A session host, current or earlier, does not answer | Owners cannot be told: the listing fails as in the first row, and an apply ends before any signal, as an apply does today for an earlier host |
| A session host closes or restarts between the listing and the stop | The runs are read again before the signal. A process the host no longer names falls back to its environment; a changed answer that is not stoppable is `refused` |

## Who writes the same data, and who wins

- **The row's mark** — the view model, from a cleanup's outcome. The hub can decide the same row (phone close, Resume). Today's guards stay: `markStillHeld`, `closedWhileCleaning`, `clearDeleteRequestForResume`. The hub's decision wins.
- **Resume or Delete Anyway while the sheet is open** — the first one wins: Confirm finds the row not free and does nothing. After Confirm the row is in `cleaningAgain`, which refuses both.
- **The session reopened after the listing** — the evaluation in step 2 reads it as unfinished, so its process is refused.
- **Two cleanups** (daemon, phone, Clean Up screen) — `workbenchCleanupLock` runs them one after another. The second one evaluates again.
- **The terminal of a stopped run** — the host reports an ended run as it does for any exit. This feature writes no session row.

## Guard tests

None is weakened or renamed.

| Guard | Effect |
|---|---|
| `TestProj18_LiveProcessKeepsTheWorktree`, `TestProj18_OnlyOrphansAreSignalled`, `TestProj18_AutoCleanupSignalsNoProcess` | Pass unchanged: without confirmed keys nothing new runs |
| `TestProj18_PlanWritesNothing`, `TestProj18_NoForceNoFetchAnywhere` | Pass unchanged |
| `TestProj18_CallerSession*` | Pass unchanged; new cases join them for the two flags |
| `cmd/workbench_cleanup_golden_test.go`, `reason_codes.json`, `outcome_groups.json` | Unchanged: no new reason code, `stopped` is optional |
| `testProj18_BackgroundApplyHasNoItemFilter` | Passes unchanged: a stop adds `--stop-process`, never `--item` |
| `testProj18_FailedCleanupKeepsTheSessionRow`, `WorkbenchesViewModelAutoCleanupTests`, `SessionAutoCleanupOutcomeTests` | Do not compile after the mark's type change. They compare `.text`; the expected strings stay |
| `docs/guide` `TestFeaturePagesUnder8KB` | The page is at the 8192-byte limit, so the new text needs an equal cut elsewhere on it |

## Contract and docs

PROJ-18 is amended (ask #2922): besides orphans, the cleanup signals a process inside the session's worktrees only when the owner confirmed that process in the app, only with SIGTERM (for a shell also SIGHUP), and never one it can tell belongs to an unfinished session. Automatic, sweep, phone and agent runs never do. `docs/inventory/workbench.md` (entry and changelog), `docs/features/workbench.md`, its summary in `docs/features/README.md` and the guide page change in the same PR.

PR #1195 is open and touches `deps.go` and the same docs; whichever merges second resolves the conflict.

## Promises, tasks, tests

| Promise | Task | Test |
|---|---|---|
| Session from the hosts first, then own environment, then ancestors; a failed read refuses | 1 | `TestProj18_HolderSessionFromHostRun`, `TestProj18_HolderSessionFromAncestors`, `TestProj18_UnreadableHolderIsNotStoppable`, `TestProj18_LeftoverIsOfferedAsUnknown`, `TestProj18_LeftoverBesideUnfinishedSessionIsNotStoppable` |
| The same number in another workspace is never stopped | 1 | `TestProj18_OtherWorkspacesSessionIsNotStoppable` (host run; environment only) |
| A silent host fails the listing and the apply before any signal; an absent one does not | 1, 3 | `TestProj18_SilentSessionHostSignalsNothing`, `TestHoldersWithoutASessionHost` |
| A host gone between listing and stop | 2 | `TestProj18_HostGoneAfterListingRechecksOwner` |
| The rows say when the worktree will stay anyway | 1 | `TestHolderRowsNameTheNextCatch` |
| Nothing is stopped in a worktree a refused holder or an unfinished session keeps, silent for over 24 hours included; an unknown folder keeps them all | 1 | `TestProj18_NothingStoppableInAKeptWorktree`, `TestProj18_SilentUnfinishedSessionStillGuardsItsWorktree` |
| Refusals: unfinished session, other user, unknown folder, Watchtower | 1 | `TestProj18_HoldersThatAreNeverStopped` (table) |
| Rows and their programs, those outside the worktree included | 1 | `TestHolderRowsGroupPrograms` |
| Shells get SIGTERM and SIGHUP, the rest SIGTERM, nothing gets SIGKILL | 2 | `TestProj18_ShellGetsHangupOthersTerm`; a real interactive zsh and a real `nohup` script in `procs_test.go`, reaped in cleanup |
| A process that ended before its signal is `exited` | 2 | `TestProj18_GoneBeforeItsSignalIsExited` |
| A refused signal is `failed` and the others are still stopped | 2 | `TestProj18_FailedSignalDoesNotStopTheRest` |
| Only confirmed keys are signalled; a new holder and a reused pid are not | 2 | `TestProj18_OnlyConfirmedHoldersAreSignalled`, `TestProj18_ReusedPidIsNotSignalled` |
| A session reopened after the listing is refused | 2 | `TestProj18_ReopenedSessionsProcessIsRefused` |
| One shared 5 s limit; a survivor keeps its worktree, others go | 2 | `TestProj18_SurvivorKeepsOnlyItsWorktree` (fake clock) |
| Uncommitted and unpushed work stays after a stop | 2 | `TestProj18_StopNeverRemovesUnsavedWork` |
| The session just stopped no longer counts as live, from the app's list or an earlier host | 2, 3 | `TestProj18_StoppedFinishedSessionIsNotLive`, `TestProj18_StoppedLegacyHostSessionIsNotLive` (`cmd`) |
| A failed evaluation signals nothing; a stop mid-wait removes nothing | 2 | `TestProj18_FailedReadSignalsNothing`, `TestProj18_CancelledStopRemovesNothing` |
| Flags refused for agents, sweep, automatic; the listing signals nothing | 3 | `TestProj18_StopFlagsAreTheOwnersOnly`, `TestProj18_ProcessListingSignalsNothing` |
| JSON shared by Go and Swift | 3, 4 | one golden file read by `cmd` and `SessionHoldersDecodingTests` |
| `heldByProcess` and "did not stop" wording | 4 | `SessionAutoCleanupOutcomeTests` |
| Press, empty list, listing failure, confirm, keys used once | 5 | `WorkbenchesViewModelStopAndCleanUpTests` |
| Quit with the sheet open and during the run; relaunch without keys | 5 | same class |
| The command dies after the signals: the row reads the error, no key is reused | 5 | same class (stream ends without `done`) |
| Resume, Delete Anyway and a hub decision during the sheet | 5 | same class |
| Row buttons, sheet states | 6 | copy tests in `Tests/Core` (every refusal), design shots of the six mockup states; the title's count in `WorkbenchesViewModelStopAndCleanUpTests` |
| Contract, feature note, guide | 7 | `go test ./docs/guide`, review |

Tasks 1 → 2 → 3 are Go and sequential. Task 4 needs only the JSON shape above, so it can run beside them; 5 needs 4, 6 needs 5. Task 7 is last.
