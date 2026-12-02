# Watchman autofinish — follow-ups after PR #1155

**Target:** #2568 (under #1859). **Base:** `main` at b77e74591 (contains #1155, merge 86fdc73f1).
**Parent spec:** `docs/superpowers/specs/2026-12-01-watchman-autofinish-design.md`.

## Goal

Close the items the autofinish final review deferred (target #2568 intent, groups 1–7). Each one is either fixed here with a test or dropped with a reason. No new feature and no new owner-visible screen. The one visible change: a few silent stalls now end in the cards Watchman already shows.

## Decisions

- D1 — do the follow-ups now, as a separate session with a spec, a plan and reviews — ask #2035 ("Сделать сейчас").
- D2 — umbrella procedure: task branches merge into one umbrella branch locally after every CI job has run locally; one PR from the umbrella into `main` — target procedure of #2568 / conversation.
- D3 — the "armed root" for the start cap and the one-live-session rule is the **topmost** armed ancestor of the session's target. One armed tree gets one budget of 10 starts a day and one live session — proposed, confirm in this review.
- D4 — repository filter drivers are switched off only for worktrees made by **unattended** starts (Watchman's fix, umbrella and restart places). A worktree the owner asked for keeps the owner's filters, so nothing changes for the owner's own clicks — proposed, confirm in this review.
- D5 — a `.claude/worktrees/br-<branch>` worktree that Watchman made is removed automatically once its target or PR is finished. Removal only goes through the existing cleanup catches. This adds one ownership rule to PROJ-18 ("kept unless Watchtower made it and recorded that"); it never loosens an existing keep rule — proposed, needs the owner's OK on the PROJ-18 amendment in this review.

## Recon: what is still real

Checked on b77e74591. Items that are not real are dropped.

| # | Item | Verdict |
|---|------|---------|
| 1 | Cap and live check keyed on the exact leaf | real → §1 |
| 2a | Filters run during `git worktree add` | real for filters → §2. Hooks are already off: `readConfig` sets `core.hooksPath=/dev/null` (`internal/gitbin/run.go:34`) |
| 2b | Symlink escape | real for a symlinked `.claude` / `.claude/worktrees` → §2. The session cwd and include copies are already guarded (`realFolderUnder`, `os.Root` copies) |
| 3 | Open retarget vs merged into the wrong base share one park prefix | real → §3 |
| 4 | `br-<branch>` worktrees never removed automatically | real → §4 |
| 5 | Undo: owner-write report, stable key, `applied=false`, helper errors, docs | real, except `notFeedTables` (fixed as F9) and the watchman.md Undo mention (present at :204/:216) → §5 |
| 6a | Fix line typed again after a failed `WaitFix` | real → §6 |
| 6b | `errPlaceDeferred` repeats forever without a card | real on the drive path → §6. The fix path ends in the 6 h park |
| 6c | Purged session → item superseded silently | real → §6 |
| 6d | Final item's folder drifts when the target's folder changes | real, rare → §6 |
| 6e | Fetch before a local-only branch | **dropped.** Both callers only reach `branchCheckout` for a branch already on origin: the fix path reads the PR on GitHub, the umbrella path runs after `RemoteBranchHead` says `onGitHub` (`drive.go:244-274`). A transient fetch failure is bounded by §6b |
| 7a | Test helpers | real: `TestMerge_MarkedMergedIntoAnotherBaseStaysParked` checks only "not merged"; `starts_test.go:67` drops the `startForTarget` error; `drive_test.go:43` seeds the fake clock from `time.Now()` → §7 |
| 7b | PR body capped by bytes | cut is already rune-safe (`ghpr.go:320-326`, `TestPRText`); only over-truncation is left → §7 (cap by runes, as the title) |
| 7c | `LimitMainRef` reason text | **dropped.** The ask path uses `askLimitReason` ("a push or rebase onto main"). The permission path's "a merge, push or rebase" is correct, because the permission table still parks every `gh pr merge` (`internal/watchman/hardlimit.go:1178`) |
| 7d | No test of the daemon's twin wiring | real → §7 |
| 7e | Dead code: `WatchmanCapParkSince`, `FetchRef`; `CheckProtection` duplicates `DefaultBranch` | real → §7 |

## 1. Cap and live session per armed root

**Now.** `canStartCarded` (`internal/watchmanact/starts.go:150-222`) keys the live check, the 24 h count, the in-process lock `targetStarts` and the claim on `r.TargetID`. Drive and umbrella starts pass the armed target. A stall restart (`stall_restart.go:59,266`) and a fix start (`merge.go:1255`) pass the session's own target, which can be a leaf. With root R armed and sessions on leaves L1 and L2:
- a restart on L1 starts while L2 has a live session;
- each leaf gets its own budget of 10 a day.

**Change.**
- `canStartCarded` resolves `root := topmost armed ancestor of r.TargetID` (D3; a new `db.WatchmanArmedRoot`, the same CTE as `WatchmanArmedAncestor` with the order reversed).
- The live check runs on `root`: any live session on the root or its subtree blocks the start. This is the existing `LiveForTarget` rule, now on the root.
- The count (`CountWatchmanStartsUnder(root)`, the subtree CTE), the claim's in-transaction count, the cap card and `targetStarts` all key on `root`.
- `watchman_starts.target_id` keeps the leaf. The retry count (`WatchmanFailedStarts`) and `WatchmanFixStartMade` stay per leaf, because they describe that leaf's start.

**Failure modes.**
- The target is disarmed between resolve and claim: the claim's own arming check (`ClaimWatchmanStartArmed`) refuses, as today.
- The target moves to another parent between resolve and claim: the count may use the old root once; the next pass uses the new one. Bounded, no double start, because the live check runs again in the claim.
- No armed ancestor: no start, as today (WATCHMAN-04).

**Writers.** Only `claimWatchmanStart` writes `watchman_starts`. Drive, restart and fix starts race on the same root: `targetStarts` per root serializes them in-process, and the claim transaction (BEGIN IMMEDIATE) serializes them across processes.

**Tests.**
- db: `CountWatchmanStartsUnder` counts starts on sibling leaves and the root; a claim is refused at 10 across leaves; `WatchmanArmedRoot` picks the topmost armed ancestor.
- watchmanact: a restart on L1 is refused while L2 is live; a fix start on L2 is refused after 10 starts split across R and L1.
- The existing tests are re-run unchanged: `TestStart_OneLivePerTarget`, `TestStart_SecondLiveSessionBlocksARestart`, `TestDrive_CapHitParksOnceWithCause`, `TestStart_ConcurrentCapHitsWriteOneCard`, `TestCountWatchmanStarts_Window`, `TestClaimWatchmanStart_CapAndZeroTime`, `TestMerge_FixStartWaitsForOtherLiveSession`, `TestDrive_NoStartWhileASessionLives`.

**Docs.** watchman.md and the guide's Watchman page say "per target" → "per armed target, counting its sub-targets".

## 2. Worktree creation hardening

### 2a. Filter drivers

**Now.** Every `git worktree add` that is not an owner write runs through `gitbin.ReadArgsIn` (`internal/workbenchgit/run.go:115-136`). That turns hooks off but leaves filter drivers on. Only spare work goes through `gitbin.BackgroundWriteArgsIn`, which blanks the repository's own (non-global) `filter.*` keys. An agent can write `filter.x.smudge`/`.process` into the shared `.git/config` and route files to it via `.gitattributes`; the next unattended Watchman start then runs that command in the daemon.

**Change (D4).**
- A context marker for unattended checkouts. Spare work and Watchman's places set it: `BranchWorktreeIn`, and the placement of a session Watchman starts.
- Under that marker, `execRunner` guards `worktree add` (and the `checkout` it implies) with `BackgroundWriteArgsIn`, the same as spare work.
- A leading `-c k=v` pair (`BranchWorktree` passes `-c branch.autoSetupMerge=true`) is kept in front of the guarded argv.
- The owner's own worktree clicks and owner-started sessions are unchanged.

**Cost.** A repository with LFS installed only locally (`git lfs install --local`) gets pointer files in a Watchman-made worktree until `git lfs pull`. That is already the v1 limit for spares (docs/features/workbench.md, "Session place"). A global `git lfs install` keeps working, because global filters are not blanked.

### 2b. Symlinked worktrees folder

**Now.** `RegisterSpare` refuses a `.claude` or `.claude/worktrees` that is a symlink (`realFolderUnder(p.topLevel, worktreesDir)`, `spare.go:497-501`). `placeWorktree` (`worktree.go:135-157`), `BranchWorktree` (`worktree_branch.go:62-95`) and `EnsureWorktree` (`worktree.go:~286-308`) do not check this. With `.claude -> elsewhere`, git creates the worktree outside the repository, and the include copies and later cleanup act there.

**Change.** All three call `realFolderUnder(p.topLevel, worktreesDir)` under `LockWorktrees`, before `worktree add`, and refuse on error. The refusal reaches the caller as the existing "could not place" errors.

**Failure modes.**
- The folder becomes a symlink after the check: the check and the add run under the same worktree lock. A swap from outside Watchtower in that window is out of scope, as it is for spares.
- `.claude/worktrees` does not exist yet: `realFolderUnder` accepts a missing tail; git creates it.

**Tests.**
- Copy `TestUntrustedConfig_NoFilterDriverRuns` (`untrusted_test.go:72`): a planted `filter.planted.smudge`/`.process` and `info/attributes`, then `BranchWorktree` (local branch and `origin/` cases) and an unattended `CreateWorktree`. The marker file is never written and the worktree is created.
- The owner's `CreateWorktree` still runs the filter (no UX change).
- Add `worktree add` rows to `TestExecRunner_HooksOnlyForTheOwnersWrites` (`untrusted_test.go:49`).
- Copy `TestSpareBuildRefusesASymlinkedWorktreesFolder` (`spare_owner_test.go:406`) for the three entry points.

**Guard tests.**
- PROJ-10 (`TestProj10_*` in `internal/workbenchgit`): switch and create stay owner writes, so they do not change.
- The SPARE entry and REVIEW-05 (`ReadArgsIn`, `readsContent`) do not change.

## 3. Open retarget vs merged into the wrong base

**Now.** One park prefix, `db.WatchmanParkWrongBasePrefix = "the PR targets "` (`db/watchman_drive.go:294`), covers two fates:
- `reconcileCalled` (`merge.go:821`): the PR is still OPEN but was retargeted after our merge call;
- `finishMerged` (`merge.go:981`): the PR was MERGED into another base.

`WatchmanClosedMergeCalls` (:378) holds only `the PR was closed`. So if the owner points the PR back at `main`, a later approved item on the same branch calls `gh pr merge` on the same PR a second time. That breaks "no second merge call is ever made" (docs/inventory/watchman.md, WATCHMAN-01).

**Change.**
- A new prefix `WatchmanParkMergedWrongBasePrefix = "the PR merged into "` for the MERGED fate (:981). The open retarget (:821) and the pre-call check (:590) keep "the PR targets ".
- `WatchmanUnsettledMergeCalls` and its mirror `unsettledCall` (`drive.go:321`) exclude both prefixes, as today.
- `WatchmanClosedMergeCalls` (renamed `WatchmanReleasedMergeCalls`) holds `the PR was closed` **and** "the PR targets ". `closedCallOn` therefore refuses PR #N after an open retarget, while a new PR on the branch may still merge.
- At `merge.go:671`, a refusal for a PR that is not closed parks with an "earlier merge call" reason, not `reasonPRClosed`.
- Rows written before this change carry "the PR targets " for both fates. That fails safe: a PR already merged elsewhere cannot merge again.

**Tests.**
- Extend `TestWatchmanUnsettledMergeCalls` (`db/watchman_drive_test.go:300`) with both prefixes, plus a released-calls case.
- New `TestMerge_RetargetedBackToMainNeverMergedAgain`: item A marked on #7, #7 OPEN with base `release` → A parks; #7 back to `main`, approved item B → no merge call, and B parked with the earlier-call reason.
- Tighten `TestMerge_MarkedMergedIntoAnotherBaseStaysParked` (`merge_test.go:722`): assert the second item's actual outcome and reason, not only "not merged".

**Guard.** `TestWATCHMAN01_MergeOnlyThroughGate` gets one more refusal row. Nothing is relaxed.

## 4. Removing Watchman-made `br-` worktrees

**Now.** `branchCheckout` → `BranchWorktreeIn` → `workbenchgit.BranchWorktree` makes `.claude/worktrees/br-<branch>` when no checkout holds the branch. Session cleanup keeps it, because it existed before the session (`ReasonExistedBeforeSession`). `WorktreeOrigin` reads it as `manual`. Only the owner's manual sweep can remove it. Until then it holds the branch checked out (`git branch -d` or a checkout elsewhere fails) and uses disk.

**Change (D5).**
- `BranchWorktree` writes an ownership marker into the new worktree's admin dir (`<common>/worktrees/<name>/`), the same mechanism spares use (`spare.go:24-25, 461`). It writes only when it created the worktree; reusing an existing one writes nothing.
- `WorktreeOrigin` gains `OriginWatchmanBranch` (a `br-` name and the marker).
- Removal is triggered from Watchman's side. When a merge item finishes `merged`, or a target is journalled finished, Watchman asks sessioncleanup to remove that worktree.
- Removal runs only through the existing catches: no uncommitted or ignored work (W5), no unpushed commits, no running process, no live or unfinished session whose cwd is inside it, not locked, no git operation in progress.
- It uses `git worktree remove` without `--force`, under `LockWorktrees`. The branch is never deleted, because it predates the worktree.
- A refusal leaves the worktree; the owner's manual sweep still sees it.

**Failure modes.**
- The daemon restarts between the merge finishing and the removal: the next drive pass for a finished target, or the cleanup sweep for a marked `br-` worktree whose target is finished, removes it.
- A worktree is reused by a later fix session while the removal is pending: the removal sees the live session and keeps it.
- The marker write fails after `worktree add`: the worktree stays unmarked, which keeps today's behaviour (kept until a manual sweep), and the failure is logged.
- An unmarked `br-` worktree (made before this change, or by the owner) is never removed automatically.

**PROJ-18.** Additive rule: "a worktree Watchtower made and marked as its own may be removed by the automatic cleanup when every catch passes". `TestCleanupUnplacedOldWorktreeStillKept` and `TestProj18_CommandNamedBranchOlderThanSessionIsKept` stay unchanged and must pass. The inventory entry gets an amendment line naming this spec and the approving ask.

**Tests.**
- workbenchgit: `BranchWorktree` writes the marker only when it creates the worktree; `WorktreeOrigin` classifies it.
- sessioncleanup: a marked `br-` worktree is removed after its target finishes; it is kept when dirty, unpushed, in use by a live session, or locked; its branch always stays; an unmarked `br-` stays.
- watchmanact: `finishMerged` triggers the removal once; a removal refusal is logged and not retried in a loop.

## 5. Undo in the Watchman journal

- **Owner-write report.** `AppState+Watchman.swift:26-31` drops `result.rolledUp`, never calls `onOwnerWrite` and never bumps `boardReloads`. The parents moved by the rollup trigger get `actor=system` history rows, so the owner is notified about their own Undo, and the open board shows the leaf as done until its next poll.
  - Fix: `Actions.undo` gets the item's workbench and target ids. On `applied`, it reports `[target] + rolledUp` through `onOwnerWrite` and bumps `boardReloads[workbench]`, the same as `markInProgressOnWorkOn` (`WorkbenchesViewModel+Sessions.swift:414-421`). One small shared helper serves both call sites.
- **Stable press key.** `perform(.watchmanUndoRelevance, key: "watchman.undo_relevance:<itemID>")`, so a retried press after a lost answer is the same press.
- **`applied=false`.** `WatchmanJournalViewModel.save` (:497-507) discards the Bool. On false it shows a journal line: "This task changed after Watchman closed it, so there is nothing to undo."
- **Helper errors.** `setTargetStatusOn` (`internal/db/targets.go:519, 537`) drops the parent-id read error and the progress UPDATE error. Both join `cascadeErr`, as lines 548-566 do. This is a shared helper: owner writes, MCP and the CLI all get the error instead of a silently wrong parent progress.
- **Docs.** docs/features/inbox-core.md (:126, the `targets.status` writers list) adds Watchman's relevance close (system) and its Undo (owner).

**Tests.**
- Go:
  - `undoRelevance` asserts a non-empty `rolled_up` for a leaf under a parent.
  - Guard-clause cases: outcome `overridden`, `owner_kept=1`, `closed_history_id=0`, a non-relevance kind, an already undone item.
  - The inboxfeed golden `screen_writes.json` gets a rolled-up case.
  - A fake querier whose progress Exec fails → the error is returned.
- Swift:
  - `WatchmanJournalViewModelTests`: a fake undo returning false → the message is shown.
  - An AppState test: an applied Undo reports the rolled-up ids and bumps `boardReloads`.

**Guard tests.** PROJ-05/06: the writes still go through `SetTargetStatusOwnerTx`, so they do not change. Returning an error that was dropped before is the only behaviour change in the shared helper; its callers already handle an error.

## 6. Silent spots

### 6a. Fix line typed twice

**Now.** `requestFix` delivers the line (`merge.go:1157`) and then calls `WaitFixWatchmanItem` (:1171). If that errors or loses the lease, the failure is only logged. The item stays `deciding` with no `fix_head`, so on the next lease the same line is typed again, up to `MaxAttempts` times. A crash between the two calls does the same.

**Change.**
- Before `DeliverLine`, record the request under the lease (`NoteFixRequestWatchmanItem`: `fix_head = head`, `fix_requested_at = now`, state stays `deciding`).
- On re-entry with the same head inside `fixWaitMax`, skip delivery and go straight to the wait.
- At most one delivery per head; a lost line ends in the existing 6 h park card.

**Failure modes.**
- The note write fails → nothing is delivered on this pass (deferred like any DB error).
- A crash after the note and before delivery → no line, and the 6 h park card follows (the stall watch's rule, `TestStall_DeliveredNotSavedNoStuckPark`).

**Test.** The trigger technique (`stall_test.go:956`): abort the `waiting_fix` update, run a pass, drop the trigger, expire the lease with the fake clock, run again. Exactly one `DeliverLine`.

### 6b. Place deferred forever on the drive path

**Now.** `startUmbrellaSession` (`drive.go:378-393`) returns the `branchCheckout` error and `Drive` only logs it (:83-85). Every `driveLookEvery` it runs worktree list, fetch and worktree add again, with no card.

**Change.** A `placeFails` counter in `driveMemo`, the same as `readFailed` (:646-661). After `driveMaxFailures` consecutive failures it calls `ParkWatchmanDriveCard` with "Watchman could not make a place for <branch>: <error>". A successful place resets it. The fix path's 6 h park keeps its card; its text gains the place error when the last refusal was a place error.

**Test.** A fake `BranchWorktree` that always fails: no card before N passes and one card after N, advancing the fake clock by `driveLookEvery`. Unarmed → no card (WATCHMAN-04 "no drive" row unchanged).

### 6c. Purged session

**Now.** `handleMerge` checks `mergeOwed` (`merge.go:217-224`, and :656) before `stillWanted`, which is the only place that parks with `reasonSessionDeleted`. After a purge, `review_rounds.session_id` is NULL, `roundStillApproved` is false, and the item is superseded with no card.

**Change.** When not owed, `RefKind == "round"`, `SessionID != 0`, the target is still armed and the session row is gone or deleting, Watchman parks with `reasonSessionDeleted` instead of superseding. The arming check stays first.

**Tests.**
- Armed target with a purged session → parked with the card.
- Disarmed target → still superseded, no card.
- `TestWATCHMAN04_NothingActsOnUnarmedSession` passes unchanged.

### 6d. Folder drift of a queued item

**Now.** The item stores its folder at queue time (`watchmanMergeFolderTx`). `mergePlaceOf` uses the target's current folder for git and gh, while the DB reads use the stored one. A target moved to another folder while its final item is queued is merged in one repository and attributed to the other. The drive step misses the landing, and WATCHMAN-03 can learn Watchman's own merge as the owner's.

**Change.**
- `db.WatchmanItem` carries `WorkbenchFolderID`.
- After `mergeOwed`, a stored folder that differs from the target's current one leads to:
  - no merge-call mark → supersede; the drive step queues a new item in the new folder;
  - a mark → park with "the target moved to another folder after the merge call".

**Writers.** `SetTargetFolderTx` (`update_target`) and folder removal (targets FK SET NULL). Watchman reads the folder only; it never writes a target's folder.

**Tests.**
- Queue, move, run a pass → superseded, no merge call; the next drive queues the item with the new folder.
- Marked and moved → parked.
- `TestWATCHMAN03_GitSourceSkipsWatchmanMerges` passes unchanged.

## 7. Small items

- **Tests.**
  - `starts_test.go:67` returns and checks the `startForTarget` error.
  - `drive_test.go:43` seeds the fake clock from a fixed date.
  - The merged-elsewhere test asserts the outcome (§3).
- **PR body.** Capped by runes (65 536), as the title is.
- **Daemon wiring.** Extract `(*Daemon).watchmanTwinDeps(...) watchmanact.TwinDeps` out of `SetWatchmanTwin` (`internal/daemon/watchman_twin.go:51-92`). A daemon test asserts:
  - the wired fields are non-nil: ReadRun, BranchWorktree, PRBase, ReviewPlace, Live, LiveForTarget, Relevance, WakeRelevance, Wake, StartSession, StartSessionIn, StopSession, Feed, AIAllowed;
  - `ErrRunChanged` maps from sessionstart to watchmanact;
  - `StartSessionIn` passes Dir, Agent and FolderID through.
- **Dead code.**
  - Delete `db.WatchmanCapParkSince`, plus `watchmanact.FetchRef` and its test. `FetchRef` runs over plain `Run`, not the unattended fetch, so keeping it invites unsafe reuse.
  - `CheckProtection` calls `DefaultBranch` (`protection.go:40-44`).

## Contracts (inventory) and guard tests

| Guard | Touched by | Effect |
|-------|-----------|--------|
| WATCHMAN-01 `TestWATCHMAN01_MergeOnlyThroughGate` | §3 | one refusal row added |
| WATCHMAN-03 `TestWATCHMAN03_GitSourceSkipsWatchmanMerges` | §6d | unchanged, must pass |
| WATCHMAN-04 `TestWATCHMAN04_NothingActsOnUnarmedSession` | §1, §6b, §6c | unchanged, must pass |
| PROJ-05/06 (target status writes) | §5 | unchanged, must pass |
| PROJ-10 `TestProj10_*` | §2 | unchanged, must pass |
| PROJ-17 (delete/purge) | §6c reads only | unchanged |
| PROJ-18 (`internal/sessioncleanup`, `TestProj18_*`) | §4 | additive amendment (D5); every existing test passes unchanged |
| REVIEW-05 (`ReadArgsIn`, `readsContent`) | §2 | unchanged |

No migration: §4 uses a marker file and §6d an existing column.

## Docs

- docs/features/watchman.md: cap/live per armed root; `br-` worktree removal; the place card; folder drift.
- docs/features/workbench.md: the unattended-checkout filter rule and its LFS limit; the symlinked worktrees folder refusal.
- docs/features/inbox-core.md: `targets.status` writers.
- docs/features/README.md: summary lines touched by the above.
- docs/inventory/workbench.md: PROJ-18 amendment line.
- docs/guide Watchman page: cap wording.

## Tasks (for the plan)

1. Cap and live per armed root (§1) — db, watchmanact.
2. Merge guard: split the wrong-base fates; test tightening (§3, §7 merged-elsewhere test) — db, watchmanact.
3. Worktree hardening: unattended filter guard, symlinked worktrees folder (§2) — workbenchgit, sessionstart, watchmanact.
4. `br-` worktree marker and removal (§4) — workbenchgit, sessioncleanup, watchmanact. Depends on 3.
5. Undo in the journal (§5) — Swift, db, inboxfeed.
6. Silent spots 6a–6d (§6) — watchmanact, db. Depends on 1 and 2 (both touch merge.go and starts.go).
7. Small items (§7) — daemon, watchmanact, db.
