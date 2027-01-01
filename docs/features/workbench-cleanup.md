# Workbench: session cleanup

A session leaves worktrees and branches behind, often several GB each. Watchtower removes them through one command, which keeps everything that is not proven safe to remove.

Specs: `docs/superpowers/specs/2026-10-12-session-cleanup-design.md`, `docs/superpowers/specs/2026-11-10-auto-cleanup-on-session-delete-design.md`, `docs/superpowers/specs/2026-10-26-worktree-cleanup-screen-design.md`, `docs/superpowers/specs/2026-11-28-cleanup-orphans-and-followups-design.md`, `docs/superpowers/specs/2026-12-22-stop-and-clean-up-design.md`. Contracts: PROJ-17, PROJ-18 ([inventory](../inventory/workbench.md)): the full list of catches, guards and v1 limits is there. User pages: [worktrees and cleanup](../guide/features/workbench/worktrees-and-cleanup.md), [stop and clean up](../guide/features/workbench/stop-and-clean-up.md).

The hourly cleanup, the build prune and the per-workbench settings are in [workbench-cleanup-auto.md](workbench-cleanup-auto.md).

Code: `internal/sessioncleanup`, `cmd/workbench_cleanup*.go`; Desktop `SessionCleanupCenter`, `WorkbenchesViewModel+AutoCleanup.swift`, `Views/Workbench/Cleanup/`.

## The command

`watchtower workbench cleanup` plans; `--apply` removes.

- `[--session N]`: one session; the default is `$WATCHTOWER_TERMINAL_SESSION_ID`. With that variable set, a caller acts only on its own session (another session, another workbench or a sweep is exit 2, and so is an empty variable).
- `--workbench N --sweep`: every linked worktree and local branch of the repository, with an owner hint. A sweep applies only named `--item`s and signals no process.
- `--item KEY` (repeatable) limits an apply to those items. Keys: `worktree:<root>`, `branch:<name>`, `process:<pid>:<start>`, `lsreg:<bundle path>`, `leftover:<dev>:<ino>:<path>`.
- `--worktree`/`--branch` declare candidates that the ledger missed; they still pass every catch. `--live-session` passes the Desktop's live terminals. `--no-size` skips measuring.
- `--stream` prints JSON lines (`listed`, `checked`, `sized`, `removing`, `removed`, `done`).
- Exit 0 is done (kept items are not a failure), 1 could not plan, 2 usage.

A plan opens the database read-only and writes nothing. An apply re-plans, acts only on what may be removed now, and stores its result in `terminal_sessions.cleanup_result`/`cleanup_at`.

**For the agent:** the SessionStart brief prints the command, the skill pack runs it before `finish_session`, and the install adds the permission rule `Bash(<bin> workbench cleanup:*)` (PROJ-04). A folder that lacks the rule needs one Repair or Re-run Setup.

## What belongs to a session

Outside a sweep, an item is the session's only when something names it **and** it was born after the session started (a worktree's admin dir birth time; a branch's reflog creation entry; no entry means kept as `created_unknown`).

Nothing parses the agent's commands. What may name an item:

- **The `cwd` ledger** `terminal_session_worktrees` (session, root, branch, `first_at`, `last_at`). Every hook event of any agent of the session, subagents and teammates too, records its worktree and branch, resolved without git (`internal/gitdir`). At most 64 pairs a session. A ledger failure is one stderr line.
- A linked target's `branch`, or a declaration on the command line.
- **Claude's subagent records** (`subagents.go`): `worktreePath`/`worktreeBranch` in `<projects dir>/<slug>/<uuid>/subagents/agent-*.meta.json`, and the scratchpad lanes. Only for harnesses with the `claude_session_files` capability. An unreadable record fails the plan; records that are missing where they should be add the note `subagent_records_unreadable`.
- **HEAD logs** (`headlog.go`) of worktrees that the sources above gave. A branch created there counts only when an entry of that log, within one second and with the same sha, switched to that very branch. Renames, a history that does not parse and a name that another worktree's log used later are all kept. Rules and the accepted limit: PROJ-18 (c).

An apply removes worktrees first, so their evidence is carried over (`ownedByRemoved`), and every branch is read fresh again right before its removal. A fresh `not_this_session` or `created_unknown` wins.

## What keeps an item

The first catch that fires sets `keep` and a reason (`ReasonPhrase` in Go, `SessionCleanupPresentation.reasonText` in Swift, a dual path). Any git failure or time budget that runs out is `check_failed`, which keeps.

- **Worktrees:** the main folder or a workbench folder, `~/.claude`, locked (with one exception, see [workbench-cleanup-auto.md](workbench-cleanup-auto.md)), uncommitted or untracked changes, a git operation in progress, a live process or one that cannot be read, a session working in it, a `HEAD` that is neither in the default branch nor on a remote, a nested worktree or repository, and ignored files that a removal would lose.
- **Ignored files** are safe to lose only inside a known cache folder, as `.DS_Store`, as Watchtower's own unedited install files, or as an unchanged copy of a path that `.worktreeinclude` names. Symlinks always count as work.
- **Language servers** (`gopls`, `sourcekit-lsp`, `clangd`, `rust-analyzer`, `jdtls`, `lua-language-server`, `zls`) do not keep a worktree and are never signalled. Node- and python-hosted servers still keep it.
- **Branches:** the default branch (unknown default keeps every branch), checked out anywhere, not this session's, or an unpushed tip.

## The apply

Per worktree: check again; SIGTERM the session's orphans (ppid 1, this user, executable inside the worktree; 5 s, never SIGKILL); unregister its `.app` bundles; check again; `git worktree remove` without `--force`. Then branches by `git update-ref -d refs/heads/<name> <checked sha>`, so a tip that moved is not deleted.

- No fetch, no `--force`, no `git worktree prune`. Git reads run nothing that the folder's config names. Writes nobody confirmed (the hourly pass, a Watchman check-in's close) run with the repository's hooks and fsmonitor off; the owner's Clean Up, the CLI and a workbench delete run its hooks, without fsmonitor (`gitArgv`, PROJ-18).
- **Repository lock.** An apply takes `repo-<hash>.cleanup.lock` beside the database for each git common dir in its scope, so two workbenches over one repository wait for each other. The CLI waits at most 5 minutes; the hourly pass only tries.
- The scope is read once and captures each folder's resolution and repository identity. A folder or repository that changed during the wait fails closed.
- Every removal also holds the worktree lock ([workbench-worktrees.md](workbench-worktrees.md)).

## Deleting a session

Every delete in the app cleans up.

1. The row is hidden at once, its process stops, and a 5 s **Undo** runs (`PendingSessionDeletes`, [workbench-sessions-panel.md](workbench-sessions-panel.md)).
2. `commitPendingDeletes` sets `terminal_sessions.delete_requested_at` and queues the row, one at a time per workbench. Standalone terminals are just deleted.
3. `SessionCleanupCenter.applyInBackground` runs the apply in its own process group. It waits for the workbench's slot, which the Clean Up screen also uses, and is stopped after 10 minutes.
4. Clean: the row is deleted and a 6 s notice shows. Not clean: the row stays under **Not fully cleaned** with the reason and **Clean Up Again**, **Delete Anyway**, **Show in Clean Up** and Resume. Resume clears `delete_requested_at` in its own write first.

Rules:

- Resume, Clean Up Again and Delete Anyway exclude each other (`autoCleanupBusy`, set before the first await). A non-zero exit after `done` is never clean.
- Every Swift read of `terminal_sessions` filters `delete_requested_at IS NULL`, unless it is on the allowlist of `SwiftDeletingRowsGuardTests`. An automation never adopts a row that is being deleted.
- Other sessions that are being deleted do not count as working in a worktree, unless their terminal is live.
- **Quit** marks the batch instead of deleting it and stops running applies (`stopAutoCleanupForQuit`). **Launch** queues every marked row with no live terminal (`requeueDeletingRowsAtLaunch`). The reasons shown are in memory only.

**From the iPhone.** The hub's `session_close` marks the row itself, runs `sessioncleanup.ApplyClose` and deletes the row, or clears the mark and keeps the session; the row does not go to **Not fully cleaned**. The Desktop drops it on the `session_closed` event, refuses Resume while the phone closes it, and queues its own marked rows again when the hub connection returns. A hub restarted from the Desktop's settings is not seen as a reconnect. See [mobile-companion.md](mobile-companion.md).

**Placed session whose agent exited.** The app runs `workbench cleanup --automatic`, which follows the workbench's cleanup mode. It marks the row busy only once it holds the slot, and re-checks the row there.

## The Clean Up screen

A screen over the workspace, per workbench (`cleanupScreens`, pure model `CleanupScreenModel`). It opens from the header's **Clean Up Old Worktrees…**, a session row's **Clean Up…** or the hint.

- Nothing is ticked at first. **Select All That Can Go** never ticks a leftover.
- Only the ticked known keys are applied, checked again at removal. One cleanup per workbench at a time.
- `SessionCleanupCenter` runs plans and applies with run ids, so an old run never writes into a newer one. It never runs git and never writes the database.
- The session report shows the stored result as its **Cleanup** section; the Go report never writes it (PROJ-14).

**Hint.** Once per workbench (`projects.cleanupHintShown.<id>`), after 30 s on the Workbench page, a background plan runs (one app-wide, at most 5 minutes). More than 1 GB of removable worktrees shows a banner. Less, with everything measured, asks again after 7 days; a failed plan asks again at the next launch.

## Leftovers: what git does not know

A sweep also lists the top level of `<main checkout>/.claude/worktrees/`: folders and files that no `git worktree list` record owns (`leftovers.go`). Only the sweep does; a session's plan and the automatic passes never do.

- **Kept:** a symlink, anything that holds or lies in `~/.claude` or a workbench folder, live git data, a process or session in it, changed in the last hour, a special file. The rest may go, with the reason "git does not know it".
- **Apply** (`removeLeftover`), a named key only. The entry must have the same device and inode as the ticked key and still be unknown to git. It is renamed without replacing anything to `<name>.removing-by-watchtower-<hex>`, checked again, marked with `.watchtower-leftover-trash`, and deleted by handle. A swap is put back. It never enters another device. A failure after the check stops the apply.
- A trash entry with exactly that marker is offered next time as an interrupted removal.
- Contract fixtures with the Desktop: `internal/sessioncleanup/testdata/leftover_plan.json`, `leftover_apply.jsonl`.
- Limits: a leftover is judged by its top level only, and a process that only holds an open file inside is missed.

## Stop and Clean Up

A **Not fully cleaned** row whose worktree a process holds offers **Stop and Clean Up…**: a sheet lists those processes, and Confirm stops them and runs the cleanup (`holders.go`, `stop.go`, `procenv.go`, `internal/sessionhost` `LiveRuns`).

- `--session N --processes --json` lists and signals nothing. `--apply --stop-process process:<pid>:<start>` stops those first. Both are refused with `--sweep`, with `--automatic` and inside a terminal session. Nothing else can set `Request.StopProcesses`, and `NoTerminate` wins over it.
- **Owner of a process**, first match: the nearest live host run above it; else the session variable in the environment of it or an ancestor. Another workspace, another user, an unfinished session, an unreadable owner or Watchtower's own binaries are refused one by one, and so is a process that shares the worktree with a refused one. A process hidden all the way up to pid 1 is a leftover and may be stopped.
- **Stop:** under the repository lock, each confirmed key that is still a stoppable holder gets SIGTERM, a shell SIGHUP too; never SIGKILL. All share one 5 s wait. After a failed wait nothing is removed. Outcomes are in `Result.Stopped`.
- A process that the stop itself orphaned is never signalled in the same run; it keeps its worktree (`orphansBefore`).
- The keys are used once and never saved; a quit drops them. The command cannot tell whether the sheet confirmed a key: a key is as good as typed.
- Limits: a program whose session cannot be read and that works outside the worktree is not noticed. The read before a signal covers the key's own session only, not a descendant's. The listing is cut off after 60 s.
