# Stop and Clean Up — end the processes that hold a deleted session's worktrees

**Board:** #2999. **Size:** small. **Mockup (approved, ask #2923):** [docs/design/mockups/stop-and-clean-up](../../design/mockups/stop-and-clean-up/README.md).

## Why

A deleted session whose worktree has a live process in it comes back as **Not fully cleaned: 1 worktree — a process is running in it.** The row does not say which process, and **Clean Up Again** gives the same answer until the owner finds and ends the process in a terminal. Typical holders are agent processes of sessions that finished days ago.

## Goals

1. From the row, the owner sees which processes hold the worktrees and whose they are.
2. One confirmed press ends them and runs the cleanup again.
3. Nothing else changes: what the cleanup keeps, it still keeps.

Not in scope: the Clean Up screen, the iPhone, SIGKILL, ending a process without a confirmation, finding old agent processes that hold no worktree.

## Decisions

| Decision | Source |
|---|---|
| The button exists and works after a confirmation; this amends PROJ-18 | ask #2922 |
| SIGTERM only, at most 5 s of waiting, never SIGKILL; then the cleanup runs again by itself | ask #2922 |
| The process id and start time are checked again right before the signal | ask #2922 |
| A process of an unfinished session is not stopped; the session is named | ask #2922 |
| Uncommitted and unpushed work is never removed; automatic cleanup never stops these processes | ask #2922 |
| Button place, sheet, wording, "Will not stop" rows, no sheet when nothing runs | ask #2923 |
| A process is matched to its session through its environment, then its ancestors' | own choice, see "Whose process it is" |
| Programs a listed process started are shown on its row and stopped with it | own choice, see "Rows" |

## Approaches considered

- **Go lists and stops, inside the cleanup command — picked.** The scan, the re-check, the SIGTERM and the lock are already there, and only one place decides what may be signalled.
- Swift sends the signals: a second scanner and a second set of safety rules. Rejected.
- Ask the session host to end its runs: it does not know processes that outlived a host, which are the common case. Rejected.

## Design

### Terms

A **holder** of a worktree is a process `catchProcesses` (W5) counts against it: a blocker of `OrphansIn`. Language servers are not holders. Orphans keep today's path and are not listed.

Holders are read only from worktrees of the session's plan that are kept with `process_running` or `process_unknown`. A worktree kept for an earlier catch (uncommitted changes, a lock) offers nothing to stop.

### Whose process it is

`WATCHTOWER_TERMINAL_SESSION_ID` is read from the process's environment (`sysctl kern.procargs2`). macOS returns no environment for its own binaries (`/bin/zsh`), so a process without the variable takes the one of its nearest ancestor that has it. A new optional `Deps.SessionOf` holds the read (nil = the real one).

| Result | Shown as | Stopped |
|---|---|---|
| A finished or delete-requested session | Session “T”, finished N days ago / Session “T” | yes |
| An unfinished session | Will not stop: session “T” is not finished | no |
| An id with no row | A deleted Watchtower session | yes |
| No variable up to pid 1, or up to an ancestor of another user | Not a Watchtower session | yes |
| The read failed for the process or an ancestor of the same user | Will not stop: could not tell whose it is | no |

These are never stopped either, whatever the session:

- a process of another user: "Will not stop: it runs as another user";
- a process whose folder the scan cannot see: "Will not stop: could not see its folder";
- Watchtower itself (an executable in a `Watchtower*.app`, a `watchtower` binary that no stoppable holder started) and every ancestor of the cleanup command: "Will not stop: it is part of Watchtower";
- every holder of a worktree an unfinished session works in (W6's rule for `!Finished` and not delete-requested). Stopping it would gain nothing, because W6 keeps the worktree.

**Limit:** the environment is the process's own claim. A program that clears or forges the variable is shown under the wrong session. The owner still sees its name, pid and folder before confirming.

### Rows

One row per topmost holder. A holder started by another listed holder joins that row when both are stoppable and belong to the same session ("and 2 programs it started: node, watchtower"); otherwise it has a row of its own. This covers an agent's MCP servers. Confirming a row confirms its programs too, and each has its own key.

### The command

Both forms belong to `watchtower workbench cleanup --session N`:

- `--processes --json` — read-only, on the read-only database handle, signals nothing. Prints `{"processes":[{"key","pid","name","worktree","folder","session_id","session_title","finished_at","stoppable","refusal","programs":[{"key","pid","name"}]}]}`. `refusal` is a code: `session_unfinished`, `unknown_owner`, `other_user`, `unknown_folder`, `watchtower`.
- `--apply --stop-process <key>` (repeatable) — `<key>` is today's `process:<pid>:<start>`.

Both are refused with exit 2 inside a terminal session (`WATCHTOWER_TERMINAL_SESSION_ID` is set), and with `--sweep` or `--automatic`. `--stop-process` also needs `--apply` and refuses `--item`. The agents' allow rule covers `workbench cleanup`, so the refusal is what keeps an agent out. `Request.StopProcesses` is set by this flag only: `AutoRun`, the repository pass, the daemon and the phone's close never set it, and `NoTerminate` wins over it.

### The apply with confirmed processes

Under the locks `Apply` already takes:

1. Evaluate, as today. A failed read of the scan, database or git ends the run before any signal.
2. Compute the holders again from that evaluation. A confirmed key is signalled only if it is a stoppable holder now. A key that is gone counts as exited. A key that is no longer stoppable is `refused`.
3. `Terminate` each one. It re-reads the start time and user, then sends SIGTERM. One failure does not stop the others.
4. Re-scan until all have exited or 5 s have passed. The limit is shared, not per process.
5. A session given in `--live-session` stops counting as live for this run when it is finished in a fresh read, one of its processes was stopped, and no process in the scan is its own any more. Without this, W6 would keep the worktree of the run just ended.
6. Evaluate again on fresh facts and go on exactly as an apply does today, with every catch.

The result gains an optional `stopped` list: `{key,pid,name,outcome,error}`, outcome `exited | survived | refused | failed`. It is absent when the flag is, so today's JSON does not change.

A holder that appeared after the listing was not confirmed. It is not signalled, and its worktree stays.

### The app

- `SessionAutoCleanupOutcome.notFullyCleaned` carries a `NotFullyCleanedMark {text, heldByProcess}` instead of a `String`; `notFullyCleaned` in the view model stores it. `heldByProcess` is true when a `couldNot` item has `process_running` or `process_unknown`.
- The row shows **Stop and Clean Up…** in place of **Clean Up Again** when `heldByProcess`; the ⋯ and context menus follow the same rule.
- A press checks `markedRowIsFree`, turns the row's actions off and runs `--processes` (60 s limit). An empty list runs the cleanup at once. Otherwise the sheet opens. The sheet scrolls past six rows, its title counts what will be stopped, and its button is off at zero.
- Confirming checks `markedRowIsFree` again, then queues the row as Clean Up Again does, with the confirmed keys. `applyInBackground` passes them as `--stop-process` flags. The keys live only in the queue entry and are dropped once used.
- After the run, a `survived` or `failed` process is named: "Not fully cleaned: 1 worktree — zsh (pid 5410) did not stop." For several: "zsh (pid 5410) and 2 more did not stop." In every other case the text is today's.

## Failures

| What happens | Result |
|---|---|
| The listing fails or times out | No sheet, nothing signalled. The row reads "Not fully cleaned: could not list the processes" and offers Clean Up Again |
| The pid was reused | Its start time differs: the old key counts as exited, the new process is not signalled |
| A process ignores SIGTERM | Its worktree stays and the row names it; the others are cleaned |
| SIGTERM is refused by the system | Outcome `failed`, same row text |
| The command dies after the signals | The worktrees stay. The row reads the run's error and offers Clean Up Again |
| The app quits while the sheet is open | Nothing was signalled; the next launch runs an ordinary cleanup |
| The app quits during the run | The quit ends the command as today. The next launch runs an ordinary cleanup without the keys: a confirmation is never stored and never repeated |
| The session host is closed or restarts | Not involved: the listing and the stop read processes, not the host |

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

PROJ-18 is amended (ask #2922): besides orphans, the cleanup signals a process inside the session's worktrees only when the owner confirmed that process in the app, only with SIGTERM, and never one of an unfinished session. Automatic, sweep, phone and agent runs never do. `docs/inventory/workbench.md` (entry and changelog), `docs/features/workbench.md`, its summary in `docs/features/README.md` and the guide page change in the same PR.

PR #1195 is open and touches `deps.go` and the same docs; whichever merges second resolves the conflict.

## Promises, tasks, tests

| Promise | Task | Test |
|---|---|---|
| Session from own environment, then ancestors; a failed read refuses | 1 | `TestProj18_HolderSessionFromAncestors`, `TestProj18_UnreadableHolderIsNotStoppable` |
| Refusals: unfinished session, W6 worktree, other user, unknown folder, Watchtower | 1 | `TestProj18_HoldersThatAreNeverStopped` (table) |
| Rows and their programs | 1 | `TestHolderRowsGroupPrograms` |
| Only confirmed keys are signalled; a new holder and a reused pid are not | 2 | `TestProj18_OnlyConfirmedHoldersAreSignalled`, `TestProj18_ReusedPidIsNotSignalled` |
| A session reopened after the listing is refused | 2 | `TestProj18_ReopenedSessionsProcessIsRefused` |
| One shared 5 s limit; a survivor keeps its worktree, others go | 2 | `TestProj18_SurvivorKeepsOnlyItsWorktree` (fake clock) |
| Uncommitted and unpushed work stays after a stop | 2 | `TestProj18_StopNeverRemovesUnsavedWork` |
| The finished session just stopped no longer counts as live | 2 | `TestProj18_StoppedFinishedSessionIsNotLive` |
| A failed evaluation signals nothing; a stop mid-wait removes nothing | 2 | `TestProj18_FailedReadSignalsNothing`, `TestProj18_CancelledStopRemovesNothing` |
| Flags refused for agents, sweep, automatic; the listing signals nothing | 3 | `TestProj18_StopFlagsAreTheOwnersOnly`, `TestProj18_ProcessListingSignalsNothing` |
| JSON shared by Go and Swift | 3, 4 | one golden file read by `cmd` and `SessionHoldersDecodingTests` |
| `heldByProcess` and "did not stop" wording | 4 | `SessionAutoCleanupOutcomeTests` |
| Press, empty list, listing failure, confirm, keys used once | 5 | `WorkbenchesViewModelStopAndCleanUpTests` |
| Quit with the sheet open and during the run; relaunch without keys | 5 | same class |
| Resume, Delete Anyway and a hub decision during the sheet | 5 | same class |
| Row buttons, sheet states | 6 | copy tests in `Tests/Core`, design shots of the four mockup states |
| Contract, feature note, guide | 7 | `go test ./docs/guide`, review |

Tasks 1 → 2 → 3 are Go and sequential. Task 4 needs only the JSON shape above, so it can run beside them; 5 needs 4, 6 needs 5. Task 7 is last.
