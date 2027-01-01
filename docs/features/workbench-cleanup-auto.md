# Workbench: automatic cleanup and its settings

The daemon cleans up after ended sessions every hour, removes idle worktrees that no session owns, and deletes the build output of worktrees that must stay. A per-workbench setting turns this down or off.

Specs: `docs/superpowers/specs/2026-11-25-cleanup-leftover-worktrees-design.md`, `docs/superpowers/specs/2026-11-28-cleanup-orphans-and-followups-design.md`, `docs/superpowers/specs/2026-12-13-worktree-cleanup-settings-design.md`. Contract: PROJ-18 ([inventory](../inventory/workbench.md)). User page: [cleanup settings](../guide/features/workbench/worktree-cleanup-settings.md). The command, ownership and catches: [workbench-cleanup.md](workbench-cleanup.md).

## The hourly pass

`startSessionCleanup` (`internal/daemon/session_cleanup.go`) runs `sessioncleanup.AutoRun` at start and then every hour, in a goroutine of its own, so a paused sync or `--no-sync` does not hold it back. A pass has 20 minutes: 10 for sessions, 10 for the repository pass.

It signals no process (`NoTerminate`), fetches nothing and runs no repository hook.

### Sessions

- **Candidates** (`db.EndedSessionsForCleanup`): agent sessions that finished in the last 14 days, and quiet ones with no finish, no live run and no activity for 24 h. Not a row that is being deleted. Never-cleaned first. At most 10 applies a pass; a failed one does not count and stays first.
- **Retry** after an hour when the last result kept something for a reason that may change, or carries an error. So work that is merged or pushed later goes on a later pass. Reasons that no merge or push changes are settled: `main_folder`, `workbench_folder`, `claude_home`, `not_this_session`, `existed_before_session`, `created_unknown`, `default_branch`, `not_a_worktree`, `not_a_branch`, and `uncommitted_changes` once its builds were checked.
- The session must still be ended (`RequireEnded` for a finished one) on the facts read under the locks and before each removal and prune; else the apply stops.
- Live runs come from the session host, read right before each apply. Only a host that is certainly not running (no socket file, or nothing listening) counts as "no live runs"; any other failure skips the session.
- A session that ended more than 14 days ago is left to the owner.

### Idle worktrees of a repository

`repopass.go`: for each distinct git common dir of the workbenches' folders, linked worktrees under the literal `<main checkout>/.claude/worktrees/` are planned like a sweep.

- **Idle** is 72 h (`idleFor`): no change in the admin dir's `HEAD`, `index` and `logs/HEAD`, no ledger sighting, no change in the build folders down to 8 levels. A failed read or a walk over its budget counts as "now".
- Oldest first, in batches of 20 under the repository lock, at most 20 removals per repository per pass. `PassRotation` starts each pass after the last repository reached; a restart loses it.
- A session host that cannot be asked skips the repository. A live agent session that has not reported its directory holds every tree. A live plain shell holds only the tree it was opened in.
- A `prunable` worktree is never a candidate; it is left to the owner's Clean Up.

### Locked worktrees

`unlock.go`. A locked worktree is kept unless it is idle and its branch has commits of its own that are merged. Then the apply writes the old reason to `<admin dir>/watchtower-unlocked`, unlocks, removes, and locks again with the old reason when the remove fails.

- Every apply and pass first locks again each worktree with a leftover marker. A failed relock keeps the worktree. A plan made before that reads `check_failed`.
- "Commits of its own" (`hasOwnCommit`) reads the branch's reflog first (`ownCommitInReflog`), then falls back to reachability. It keeps a stacked branch whose commits another branch also holds. A branch made by `git update-ref` without `-m` has only reachability evidence.
- The lock is read with content, mtime and inode, so a lock that was replaced meanwhile is noticed.

### Pending branches

Before the repository pass removes a worktree, it writes the branch, its tip, the root and the repository's identity to `<workspace>/cleanup/pending-branches/<sha256 of the common dir>` (`pending.go`). The branch goes after the worktree. If the pass stops between the two, the next pass finishes it.

- An entry of a repository that was replaced at the path, or whose tip moved, is dropped and deletes nothing. An entry whose worktree is still registered waits. Otherwise the branch catches decide again.
- "The branch is gone" needs both `git for-each-ref` and no loose ref file (`noLooseRef`), because git ignores a loose ref that it cannot read.
- Branch names are read byte for byte.
- A pending file of a repository that leaves every workbench stays in the state folder.

## Build prune

An apply that names no item, outside a terminal session, for a session that ended, also deletes the build folders of each worktree it keeps only for work or for a lock (`builds.go`). The worktree stays; its item gains `builds_removed`, `build_error` or `builds_checked`. The Clean Up screen always names items, so it never prunes.

- A candidate is a real folder of an enabled cache kind (below), ignored by git, with no tracked file in it, and no `.git` outside the tool's own checkout folders. Anything unreadable or over the 20 s budget is kept.
- Right before each folder goes (`mayPrune`), the worktree passes the folder, ownership, process, session and git-operation catches again, and no registered worktree lies in the folder.
- A locked worktree, and every prune of the repository pass, also waits for the 72 h idle rule. In the repository pass a recent owner keeps the worktree but not its idle build.
- The folder is renamed into a trash folder `<name>.removing-by-watchtower-<random>` with the marker `.watchtower-build-trash`, then deleted. A later prune finishes a leftover trash folder only when it carries that marker.
- A build that starts right after the last check loses its folder. This window is inherent.

## Cache folders and the cleanup mode

Storage: `projects.worktree_cleanup` (`NULL` means `remove_merged`) and `workbench_cache_folders` (`internal/db/worktree_cleanup.go`).

- **Mode.** `remove_merged` is the full cleanup. `caches_only` keeps worktrees (`cleanup_setting`) and prunes their caches. `leave` skips the workbench. Only automatic runs obey it: the hourly pass and `workbench cleanup --automatic`. A delete, the phone's close and the Clean Up screen ignore it. The mode is read again at every check, so a switch stops a running apply at its next step.
- **Detected kinds** are the one table `cacheKinds` (`cachefolders.go`): `.build`, DerivedData, `node_modules`, `target`, `.next`, `.venv`, `.pytest_cache`, `.gradle` and Gradle's `build`. Each needs its marker file or its own content; DerivedData is known by content under any name. `dist` and `out` are not kinds, because they often hold work. A detected kind can be switched off, never deleted.
- **Added folders** have `added_by` `owner` or `agent`. `CheckCacheFolderAdd` refuses an absolute or `..` path, a protected name, a detected kind's name, a folder that git tracks or does not ignore. An added folder that holds `.git`, `.superpowers`, `.watchtower` or `.env*` is kept.
- An ignored file outside this set keeps its worktree (`ignored_files`).
- **Which workbench decides** (`settingsOf`): the session's own; the strictest of several owners; for a worktree that no session recorded, the strictest mode and the union of lists of the workbenches with a folder in its repository. If a pass cannot read every workbench, it treats that worktree as `leave`.

Writers:

- **CLI** `watchtower workbench worktree-cleanup <id>` with `--mode`, `--add`, `--remove`, `--on`, `--off`: one change per call, refused under an AI agent. `--disk` shows usage. A refused add exits 0 with `refused` set. The refusal texts are Go constants that the CLI, the MCP tool and the Desktop share.
- Limit: the git reads of an add through the CLI have no deadline of their own.
- **MCP** `set_cache_folder`: an agent may add a folder with a reason, and remove only what an agent added. It cannot change the mode or a detected kind.
- **Desktop:** Project Setup, **Worktrees** (`ProjectSetupWorktreesSection.swift`). Every change runs the CLI verb.

## Limits

- The scans have a 20 s budget each, so a very large `node_modules` or `target` may keep its worktree.
- A build that writes into a worktree from outside by absolute path is not seen.
- A worktree outside `.claude/worktrees` with no session is never reached by the automatic passes. A lane that someone touches every two days is never idle.
- The folder path is compared without case: on a case-sensitive volume two folders that differ only in case are one row.
- The disk line counts APFS clones in full and is partial past 60 s.
- An off row of a kind that a later version no longer has cannot be cleared from the CLI.
