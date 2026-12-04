# The repository pass prunes the build of an idle worktree whose owner session is still active

**Board:** #2632 (under #2402). **Contract:** PROJ-18 (`docs/inventory/workbench.md`), amended.

## Problem

Lane worktrees under `.claude/worktrees/`, idle for days, held over 100 GB of `.build`/`DerivedData`. The automatic cleanup ran every hour, and the daemon's log showed the repository pass keeping them as `session_recent` without touching their builds.

The cause is in `internal/sessioncleanup`:

1. The repository pass is a sweep. A sweep swaps W2 for `catchRecentOwner`: a worktree that a session recorded is kept as `session_recent` while that session is live or was active in the last 7 days and has not finished (`catches.go`).
2. `session_recent` is not in `pruneReasons` (`builds.go`), so a worktree kept for it never reaches the build prune.
3. Even if it did, `pruneCatches` runs `catchRecentOwner` again in a sweep and stops the prune.

A controller session (subagent-driven development, a long `claude --resume`) lives for days and records every lane worktree it makes. While it lives, none of those lanes lose their build, even when nothing has touched them for a week. The user guide already promises otherwise (`docs/guide/features/workbench/worktrees-and-cleanup.md`: a kept worktree "the sweep above looks at" loses its build "after 3 idle days").

## Change

In the repository pass only:

- `session_recent` joins the reasons whose build output may be pruned. The worktree itself still stays: removal is unchanged.
- The prune's re-check (`pruneCatches`) no longer runs the recent-owner rule in the repository pass. What still holds the build back, re-checked on fresh facts right before each folder, exactly as today: no process in the worktree (`catchAnyProcess`), no session working in it (W6, `catchSessionInIt`: live in the session host, or a row not ended that reported from inside within 24 h), no git operation in progress, the worktree idle for 3 days (`catchPruneIdle`, `idleFor`), not under `~/.claude`, not a workbench folder.
- The last check right before each build folder's move (`liveClear`) no longer counts a live session's ledger record of the worktree as a hold for the build (review round 1): a live controller that recorded the lane but works elsewhere would otherwise keep every build it ever recorded. A live session working inside, one with no row, an agent that has not said where it works, and a shell opened in the worktree still hold it. Worktree removal, unlock and branch deletion keep the ledger-owner hold.

Nothing else moves: the owner's sweep (Clean Up screen) never prunes; a session's own pass still uses W2 (`catchOwnWorktree`) and prunes at the session's end as today; the 3-day wait, the build-folder recognition, the trash-and-finish deletion and the per-folder re-check are unchanged.

## Failure modes

- **Host closes, crash or restart in the middle of a prune.** Unchanged mechanism: a build folder is renamed into a marked trash folder first and deleted after; an interrupted delete is finished by the next pass (`TestFinishTrash_InterruptedDeleteIsFinishedLater`). The worktree's sources are never touched. Test: existing.
- **The owner session comes back to the worktree during the prune.** Its shell or build is a process in the worktree, or its row reports from inside: the per-folder re-check (`mayPrune`) stops before the next folder, and `pruneBuildDir`'s last check stops the current one (`TestProj18_BuildStartedDuringThePruneStops`, `TestProj18_PruneRechecksBeforeEachFolder`). New test: an owner session reports from inside between the plan and the prune → build stays.
- **Checks a `session_recent` item never met (residual, review round 1).** In the sweep's catch order the recent-owner rule (W2) comes before W3 (locked), W4 (uncommitted), W7 (unpushed), W9 (nested) and W10 (ignored work), so a worktree kept as `session_recent` never met the checks that would have made it `check_failed` — a leftover unlock marker after a failed relock, a `git status` or walk that failed — and `pruneCatches` does not re-run them. Accepted, no code: only gitignored build output is at stake; the prune's own checks still keep a build folder that git tracks a file in, that holds a repository or checkout of its own, or that a linked worktree lives in, and the sources are never touched.
- **The lane is open in an IDE but untouched for 3 days.** Xcode or another IDE holding the lane's package open, with no process whose cwd or executable is inside the worktree and no build in 3 days, does not hold the build: it goes, and the IDE's next build is cold. Before this change a `session_recent` worktree never lost its build; now it is the same 3-day rule every other kept worktree already follows (a locked one, one nobody owns). Proposed in Decisions: an IDE that builds or indexes moves the build folder's mtime, which resets the 3 days.
- **The owner session comes back after the prune.** Its next build is cold (a few minutes for the Desktop package). That is the trade the owner accepted for any worktree idle 3 days (ask #2103); the sources and git state are intact.
- **The facts cannot be read** (process list, ledger, git): fail closed as today — the build stays (`haltOnLiveUnreadable`, `isIdle` failing is "not idle").

## Writers of the same data and races

The build folders of a linked worktree have three writers:

1. **The owner session's tools** (SwiftPM, Xcode, sourcekit-lsp) building in it. Wins: any process in the worktree, or a 3-day-recent mtime in the build folder (`lastActivity` walks build folders down to `buildActivityDepth`), stops the prune.
2. **The daemon's automatic cleanup** — the session part and the repository pass. Both take the repository's lock first (`TestApply_TakesTheRepositoryLockFirst`), so they never prune one folder at once.
3. **The owner's Clean Up screen** — a sweep, which never prunes builds (unchanged); its apply of a worktree removal is serialised by the same lock.

## Decisions

- Prune the build of stale worktrees regardless of what happens to the worktree; make it a target and do it — ask #2103 ("заводим и делаем").
- Threshold stays the existing 3 days (`idleFor`) rather than the 2 days floated in ask #2103: one idle rule for every prune, no new constant — target #2632's intent ("простоял 3 дня"); approved in ask #2117.
- A lane open in an IDE with no process inside the worktree and no build for 3 days loses its build (its next build is cold), like every other kept worktree under the 3-day rule — proposed by the author; approved in ask #2117.
- "The session is not alive" in ask #2103 is read as "no session works in this worktree" (W6 + no process), not "the session that once recorded it has ended" — approved in ask #2117.

## Tests and guards

New (`internal/sessioncleanup/repopass_test.go`):

- `TestProj18_RepositoryPassPrunesTheBuildOfARecentOwnersIdleWorktree` — owner session active 1 day ago, not in the worktree, build idle 4 days → build gone, worktree and branch stay. (Promise: "session_recent joins the prune".)
- `TestProj18_RepositoryPassPrunesTheBuildWhileItsOwnerIsLiveElsewhere` — the owner session is live in the host but works elsewhere → build gone, worktree and branch stay. (Promise: the last live check does not hold a build for a ledger owner.)
- `TestProj18_RepositoryPassKeepsTheBuildOfARecentOwnerWorkingInIt` — the owner session reports from inside within 24 h → the pass does not take the tree at all (`passCandidates`), build stays. This is the plan-stage guard; W6 at the prune's re-check is the race test below.
- `TestProj18_RepositoryPassKeepsTheBuildWhileAProcessRunsInIt` — a process with cwd in the worktree → build stays (fails with `catchAnyProcess` out of `pruneCatches`).
- `TestProj18_RepositoryPassKeepsARecentOwnersFreshBuild` — the pass takes the idle tree, then the build is touched (1 day ago) right before the prune's re-check → build stays. (Promise: the 3-day wait; fails with `catchPruneIdle` out of `pruneCatches`.)
- `TestProj18_RecentOwnerReportingInsideDuringThePruneKeepsTheBuild` — the plan keeps the worktree as `session_recent` with nobody in it; right before the prune's re-check (the `rechecking` hook) the owner session reports from inside → build stays. (Promise: the race in Failure modes; fails with `catchSessionInIt` out of `pruneCatches`.)
- `TestProj18_RepositoryPassKeepsTheBuildOfALiveOwnerWorkingInIt` — the pass takes the tree while its live owner works elsewhere; the owner moves into it after the prune's re-check, right before the folder's move → the last live check keeps the build.
- `TestProj18_OwnersSweepKeepsARecentOwnersBuild` — the owner's sweep (`Sweep`, `PruneBuilds`, the worktree named) keeps it as `session_recent` and its build stays.

Existing guards that read the touched code (`grep pruneReasons|pruneCatches|catchRecentOwner` over `internal/sessioncleanup/*_test.go`), all expected to stay green unchanged:

- `TestProj18_RepositoryPassKeepsATreeASessionOfAnyWorkbenchSawLately` — asserts the worktree and branch stay; its fixture has no build. Green.
- `TestProj18_BuildOfAWorktreeInUseStays`, `TestProj18_RecentBuildStays`, `TestProj18_BuildStartedDuringThePruneStops`, `TestProj18_PruneRechecksBeforeEachFolder` — the holds this change keeps. Green.
- `TestProj18_RepositoryPassPrunesAKeptIdleWorktreesBuild`, `TestProj18_IdleLockedWorktreeLosesItsBuild` — the existing positive paths. Green.
- `TestProj18_BuildPruneTouchesOnlyTheSessionsWorktrees`, `TestProj18_BuildStaysUnlessTheSessionEndedAndNothingIsNamed` — a session's pass, which this change does not reach. Green.
- `TestLiveClear_EveryWayALiveSessionHoldsTheTree`, `TestAutoRun_RepositoryPassLiveLedgerOwnerKeepsIt` — `liveClear` as removal and unlock call it, ledger-owner hold included. Green.
- `placed_test.go`, `plan_test.go` reference `ReasonSessionRecent` for the plan's keep reason, which does not change. Green.

No guard is relaxed, renamed or split. The PROJ-18 inventory gets a dated amendment naming this loosening (the build of a worktree kept as `session_recent` may now go in the repository pass) and the new guards.

## Docs

- `docs/inventory/workbench.md` — PROJ-18 amendment + changelog line.
- `docs/features/workbench.md` — the "Builds and language servers" bullet names `session_recent`.
- `docs/guide/features/workbench/worktrees-and-cleanup.md` — already says the sweep's kept worktrees lose their build after 3 idle days; add "even while the session that made it is still open".

## Tasks

One task: the Go change, the five tests, the three doc edits. Go only — no Swift, no migration, no tower interface change.
