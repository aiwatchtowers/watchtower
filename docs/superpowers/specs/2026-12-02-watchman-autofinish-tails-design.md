# Watchman autofinish — follow-ups after PR #1155

**Target:** #2568 (under #1859). **Base:** `main` at b77e74591 (contains #1155, merge 86fdc73f1).
**Parent spec:** `docs/superpowers/specs/2026-12-01-watchman-autofinish-design.md`.

## Goal

Close the items the autofinish final review deferred (target #2568 intent, groups 1–7). Each one is either fixed here with a test or dropped with a reason. No new feature and no new screen. The visible changes:
- a few silent stalls now end in the cards Watchman already shows (§3, §6b, §6c, §6d);
- the Watchman journal shows one new line when an Undo finds nothing to undo (§5), in the journal's existing error line.

## Decisions

- D1 — do the follow-ups now, as a separate session with a spec, a plan and reviews — ask #2035 ("Сделать сейчас").
- D2 — umbrella procedure: task branches merge into one umbrella branch locally after every CI job has run locally; one PR from the umbrella into `main` — target procedure of #2568 / conversation.
- D3 — the start budget (the 24 h cap of 10) and the cap card key on the **nearest** armed ancestor of the session's target (`WatchmanArmedAncestors`' nearest). Leaves share their armed target's budget; a nested target armed on its own keeps its own budget, as its drive does today — ask #2055. *Amended at the final review (#2568, owner OK):* the one-live-session check and the in-process launch lock (`targetStarts`) key on the **outermost** armed ancestor and cover its whole tree, nested armed targets included. Keyed on the nearest, an armed parent and an armed child each saw only their own subtree, so two agents could work one leaf: a start under the child while a session lived on the parent's other leaves, and the other way round.
- D4 — repository filter drivers are switched off only for worktrees made by **unattended** starts (Watchman's fix, umbrella and restart places), except a local `filter.lfs.*` whose value is exactly git-lfs's standard one. A worktree the owner asked for keeps the owner's filters — ask #2055.
- D5 — after a retarget away from `main` and back, Watchman never calls merge on that PR again; it parks and the owner merges by hand — ask #2055.
- D6 — a purged session whose merge item is still queued on an armed target parks with the "session deleted" card instead of a silent supersede — ask #2055.
- D7 — `br-` worktree removal needs no new rule: the automatic repository pass already removes it (see §4) — from the code check in this spec's recon (`internal/sessioncleanup/repopass.go`), reported to the owner in ask #2055's summary; approved with this spec — ask #2102.

## Recon: what is still real

Checked on b77e74591. Items that are not real are dropped.

| # | Item | Verdict |
|---|------|---------|
| 1 | Cap and live check keyed on the exact leaf | real → §1 |
| 2a | Filters run during `git worktree add` | real for filters → §2. Hooks are already off: `readConfig` sets `core.hooksPath=/dev/null` (`internal/gitbin/run.go:34`) |
| 2b | Symlink escape | real for a symlinked `.claude` / `.claude/worktrees` → §2. The session cwd and include copies are already guarded (`realFolderUnder`, `os.Root` copies) |
| 3 | Open retarget vs merged into the wrong base share one park prefix | real → §3 |
| 4 | `br-<branch>` worktrees never removed automatically | **dropped as a bug, locked with a test (§4).** The automatic repository pass (`internal/sessioncleanup/repopass.go`, #2402/#2414) removes any worktree under `<main checkout>/.claude/worktrees/` that is idle for 72 h with no session or process in it, clean and pushed, through the sweep catches; `br-<branch>` is one of them |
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
- `canStartCarded` resolves `root, outer := db.WatchmanArmedAncestors(r.TargetID)`: `root` the nearest armed ancestor (D3; the target itself when it is armed), `outer` the outermost one.
- The live check runs on `outer`: any live session in the outermost armed tree, nested armed targets included, blocks the start. This is the existing `LiveForTarget` rule, now on the outermost root. *As implemented (D3 amendment):* keyed on the nearest root, an armed child and its armed parent each checked only their own subtree, so the parent's start and the child's could put two agents on one leaf, in both directions.
- The count (`CountWatchmanStartsUnder(root)`, the subtree CTE), the claim's in-transaction count and the cap card key on `root` (the nearest); `targetStarts` keys on `outer`, so one start at a time runs per outermost armed tree. The claim refuses ("target moved") when either root changed since the resolve.
- `watchman_starts.target_id` keeps the leaf. The retry count (`WatchmanFailedStarts`) and `WatchmanFixStartMade` stay per leaf, because they describe that leaf's start.

**Failure modes.**
- The target is disarmed between resolve and claim: the claim's own arming check (`ClaimWatchmanStartArmed`) refuses, as today.
- The target moves to another parent between resolve and claim: the claim re-resolves the armed ancestor inside its transaction and counts under that one, so the count and the arming read the same tree. A changed root since the resolve refuses this pass ("target moved"), with no start and no card; the next pass resolves again.
- No armed ancestor: no start, as today (WATCHMAN-04).
- The ancestor read fails: no start this pass; the error is logged like any other `canStart` read error.

**Writers.** Only `claimWatchmanStart` writes `watchman_starts`. Drive, restart and fix starts race on the same root: `targetStarts` per root serializes them in-process, and the claim transaction (BEGIN IMMEDIATE) serializes them across processes.

**Tests.**
- db: `CountWatchmanStartsUnder` counts starts on sibling leaves and the root; a claim is refused at 10 across leaves; `WatchmanArmedAncestor` picks the nearest armed ancestor (the target itself when armed; a nested armed target over its armed parent).
- watchmanact: a restart on L1 is refused while L2 is live; a fix start on L2 is refused after 10 starts split across R and L1.
- Failure modes, each with a test:
  - db: disarm R between the resolve and the claim (the test calls the claim after disarming) → refused, no row.
  - db: move L1 under an unarmed parent between the resolve and the claim → refused, no row; and the next resolve returns 0 → no start.
  - db: move L1 under another armed target R2 between the resolve and the claim (resolved root R) → refused "target moved", no row; R2's count is not charged. The next pass resolves R2 and counts under R2.
  - watchmanact: an ancestor read error (a fake DB hook) → no start, no card.
  - D3 nesting: R and its child C both armed; 10 starts under R outside C do not block a start on C's leaf.
- The existing tests are re-run unchanged: `TestStart_OneLivePerTarget`, `TestStart_SecondLiveSessionBlocksARestart`, `TestDrive_CapHitParksOnceWithCause`, `TestStart_ConcurrentCapHitsWriteOneCard`, `TestCountWatchmanStarts_Window`, `TestClaimWatchmanStart_CapAndZeroTime`, `TestMerge_FixStartWaitsForOtherLiveSession`, `TestDrive_NoStartWhileASessionLives`.

**Docs.** watchman.md and the guide's Watchman page say "per target" → "per armed target, counting its sub-targets".

## 2. Worktree creation hardening

### 2a. Filter drivers

**Now.** Every `git worktree add` that is not an owner write runs through `gitbin.ReadArgsIn` (`internal/workbenchgit/run.go:115-136`). That turns hooks off but leaves filter drivers on. Only spare work goes through `gitbin.BackgroundWriteArgsIn`, which blanks the repository's own (non-global) `filter.*` keys. An agent can write `filter.x.smudge`/`.process` into the shared `.git/config` and route files to it via `.gitattributes`; the next unattended Watchman start then runs that command in the daemon.

**Change (D4).**
- A new context marker for unattended checkouts, separate from spare work's: Watchman's places set it (`BranchWorktreeIn`, and the placement of a session Watchman starts).
- Under that marker, `execRunner` guards `worktree add` (and the `checkout` it implies) with `BackgroundWriteArgsIn`'s filter blanking, plus the LFS exception below.
- A leading `-c k=v` pair (`BranchWorktree` passes `-c branch.autoSetupMerge=true`) is kept in front of the guarded argv.
- The owner's own worktree clicks and owner-started sessions are unchanged.
- LFS (D4): a local `filter.lfs.clean`, `.smudge`, `.process` or `.required` whose value is exactly git-lfs's standard one (`git-lfs clean -- %f`, `git-lfs smudge -- %f`, `git-lfs filter-process`, `true`) is not blanked under this marker. Any other value, or any other filter, is blanked. A planted command cannot pass, because changing the command changes the value. A global `git lfs install` keeps working as today, since global filters are never blanked.
- Spare work keeps its current rule (every local filter blanked); this spec does not change spares.

**Out of scope.** The guard covers only the checkout Watchtower runs. The session Watchman starts then runs its own git commands in that worktree, and those still run whatever filters `.git/config` names. A filter planted by one agent session can therefore still run inside a later agent session. That is the agent sandbox's concern, not the daemon's, and it is unchanged by this spec.

### 2b. Symlinked worktrees folder

**Now.** `RegisterSpare` refuses a `.claude` or `.claude/worktrees` that is a symlink (`realFolderUnder(p.topLevel, worktreesDir)`, `spare.go:497-501`). `placeWorktree` (`worktree.go:135-157`), `BranchWorktree` (`worktree_branch.go:62-95`) and `EnsureWorktree` (`worktree.go:~286-308`) do not check this. With `.claude -> elsewhere`, git creates the worktree outside the repository, and the include copies and later cleanup act there.

**Change.** All three call `realFolderUnder(p.topLevel, worktreesDir)` under `LockWorktrees`, before `worktree add`, and refuse on error. The refusal reaches the caller as the existing "could not place" errors.

**Failure modes.**
- The folder becomes a symlink after the check: the check and the add run under the same worktree lock. A swap from outside Watchtower in that window is out of scope, as it is for spares.
- `.claude/worktrees` (or `.claude`) does not exist yet: `realFolderUnder` accepts a missing tail; git creates it. Test: a repository without `.claude` → the worktree is created under `.claude/worktrees`.
- The check itself fails to read (permission): the add is refused. Test: an unreadable `.claude` → refused, nothing created.

**Tests.**
- Copy `TestUntrustedConfig_NoFilterDriverRuns` (`untrusted_test.go:72`): a planted `filter.planted.smudge`/`.process` and `info/attributes`, then `BranchWorktree` (local branch and `origin/` cases) and an unattended `CreateWorktree`. The marker file is never written and the worktree is created.
- A local `filter.lfs.smudge` with the standard value is kept (the argv carries no override for it); the same key with any other value is blanked. Unit test on the override builder; no real git-lfs needed.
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
- Consequence (D5): a PR retargeted away from `main` after Watchman's merge call and then pointed back is never merged by Watchman again. The item parks with the earlier-call card and the owner merges it by hand.

**Tests.**
- Extend `TestWatchmanUnsettledMergeCalls` (`db/watchman_drive_test.go:300`) with both prefixes, plus a released-calls case.
- New `TestMerge_RetargetedBackToMainNeverMergedAgain`: item A marked on #7, #7 OPEN with base `release` → A parks; #7 back to `main`, approved item B → no merge call, and B parked with the earlier-call reason.
- Tighten `TestMerge_MarkedMergedIntoAnotherBaseStaysParked` (`merge_test.go:722`): assert the second item's actual outcome and reason, not only "not merged".

**Guard.** `TestWATCHMAN01_MergeOnlyThroughGate` gets one more refusal row. Nothing is relaxed.

## 4. `br-` worktrees: already removed, lock it with a test

**Now.** `branchCheckout` → `BranchWorktreeIn` → `workbenchgit.BranchWorktree` makes `.claude/worktrees/br-<branch>` when no checkout holds the branch. The per-session cleanup keeps it (it existed before the session). The automatic repository pass (`internal/sessioncleanup/repopass.go`, PROJ-18 as amended by #2402/#2414) is what removes it:
- it plans every linked worktree under `<main checkout>/.claude/worktrees/`;
- the worktree must be idle for `idleFor` (72 h) with no session working in it;
- the sweep catches apply: no recent owner session, clean, no ignored work, pushed, no process, not locked, no git operation.

The final review's follow-up was written against the per-session cleanup only. No code change and no PROJ-18 amendment.

**Test.** A sessioncleanup repository-pass test locks this in:
- a `br-<branch>` worktree, clean, pushed and idle past `idleFor` → removed; its local branch goes with it under the pass's existing branch rules (B1–B4: never a branch with unpushed commits or one checked out elsewhere), so the branch stays on origin and a later Watchman start re-creates it from there (corrected during Task 4: the first draft said the branch is kept);
- the same worktree with a live session in it → kept.

**Docs.** docs/features/watchman.md (:196) says a `br-` worktree is kept "so a session cleanup never removes it". It gains "the repository pass removes it once idle for 72 h, clean and pushed".

## 5. Undo in the Watchman journal

- **Owner-write report.** `AppState+Watchman.swift:26-31` drops `result.rolledUp`, never calls `onOwnerWrite` and never bumps `boardReloads`. The parents moved by the rollup trigger get `actor=system` history rows, so the owner is notified about their own Undo, and the open board shows the leaf as done until its next poll.
  - Fix: `Actions.undo` gets the item's workbench and target ids. On `applied`, it reports `[target] + rolledUp` through `onOwnerWrite` and bumps `boardReloads[workbench]`, the same as `markInProgressOnWorkOn` (`WorkbenchesViewModel+Sessions.swift:414-421`). One small shared helper serves both call sites.
- **Stable press key.** `perform(.watchmanUndoRelevance, key: "watchman.undo_relevance:<itemID>")`, so a retried press after a lost answer is the same press.
- **`applied=false`.** `WatchmanJournalViewModel.save` (:497-507) discards the Bool. On false it sets `actionError`, the journal's existing error line (the one `WatchmanJournalCopy.saveFailed` already uses), to a new `WatchmanJournalCopy.undoNothing`: "This task changed after Watchman closed it, so there is nothing to undo." No new component. The Desktop has no localization catalog; the copy lives in `WatchmanJournalCopy` and is checked by `WatchmanJournalCopyTests`. A design shot of the journal with this line is added to the Watchman DesignShots fixtures and looked at with `make desktop-shots` before review.
- **Helper errors.** `setTargetStatusOn` (`internal/db/targets.go:519, 537`) drops the parent-id read error and the progress UPDATE error. Both join `cascadeErr`, as lines 548-566 do. This is a shared helper: owner writes, MCP and the CLI all get the error instead of a silently wrong parent progress.
- **Docs.** docs/features/inbox-core.md (:126, the `targets.status` writers list) adds Watchman's relevance close (system) and its Undo (owner).

**Tests.**
- Go:
  - `undoRelevance` asserts a non-empty `rolled_up` for a leaf under a parent.
  - Guard-clause cases: outcome `overridden`, `owner_kept=1`, `closed_history_id=0`, a non-relevance kind, an already undone item.
  - The inboxfeed golden `screen_writes.json` gets a rolled-up case.
  - A fake querier whose progress Exec fails → the error is returned.
- Swift:
  - `WatchmanJournalViewModelTests`: a fake undo returning false → `actionError == WatchmanJournalCopy.undoNothing`; true → no error.
  - `WatchmanJournalCopyTests`: the new line.
  - DesignShots: the journal with the line.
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
- The lease is lost at the note (`ok=false`) → nothing is delivered; another holder owns the item.

**Tests.** All with the fake clock, no wall-clock waits.
- The trigger technique (`stall_test.go:956`): abort the `waiting_fix` update, run a pass, drop the trigger, expire the lease, run again → exactly one `DeliverLine`.
- A trigger that aborts the note's update → zero `DeliverLine`; the item stays `deciding` and is retried on the next lease.
- Noted but not delivered (simulate the crash: write the note, skip the delivery), then pass `fixWaitMax` → parked with the fix card, and still zero `DeliverLine`.
- A stale lease at the note → zero `DeliverLine`.

### 6b. Place deferred forever on the drive path

**Now.** `startUmbrellaSession` (`drive.go:378-393`) returns the `branchCheckout` error and `Drive` only logs it (:83-85). Every `driveLookEvery` it runs worktree list, fetch and worktree add again, with no card.

**Change.** A `placeFails` counter in `driveMemo`, the same as `readFailed` (:646-661). After `driveMaxFailures` consecutive failures it calls `ParkWatchmanDriveCard` with "Watchman could not make a place for <branch>: <error>". A successful place resets it. The fix path's 6 h park keeps its card; its text gains the place error when the last refusal was a place error.

**Test.** A fake `BranchWorktree` that always fails: no card before N passes and one card after N, advancing the fake clock by `driveLookEvery`. Unarmed → no card (WATCHMAN-04 "no drive" row unchanged).

### 6c. Purged session

**Now.** `handleMerge` checks `mergeOwed` (`merge.go:217-224`, and :656) before `stillWanted`, which is the only place that parks with `reasonSessionDeleted`. After a purge, `review_rounds.session_id` is NULL, `roundStillApproved` is false, and the item is superseded with no card.

**Change (D6).** When not owed, `RefKind == "round"`, `SessionID != 0`, the target is still armed and the session row is gone or deleting, Watchman parks with `reasonSessionDeleted` instead of superseding. The arming check stays first. Consequence: the owner gets one card per such item where today there is none.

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
  - *Note (as implemented):* the body now goes to `gh pr create` through `--body-file` (a 0600 temporary file, absolute path, removed after the call), not `--body`: a 65 536-rune body of multi-byte runes can pass the argv size limit.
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
| PROJ-18 (`internal/sessioncleanup`, `TestProj18_*`) | §4 | no change; one test added for the existing rule |
| REVIEW-05 (`ReadArgsIn`, `readsContent`) | §2 | unchanged |

No migration: §6d uses an existing column.

## Docs

- docs/features/watchman.md: cap/live per armed target; `br-` worktree removal by the repository pass; the place card; folder drift; the retarget-back park.
- docs/features/workbench.md: the unattended-checkout filter rule and its standard-LFS exception; the symlinked worktrees folder refusal.
- docs/features/inbox-core.md: `targets.status` writers.
- docs/features/README.md: summary lines touched by the above.
- docs/guide Watchman page: cap wording.

## Tasks (for the plan)

1. Cap and live per armed root (§1) — db, watchmanact.
2. Merge guard: split the wrong-base fates; test tightening (§3, §7 merged-elsewhere test) — db, watchmanact.
3. Worktree hardening: unattended filter guard, symlinked worktrees folder (§2) — workbenchgit, sessionstart, watchmanact.
4. `br-` worktree: repository-pass test and docs line (§4) — sessioncleanup, docs.
5. Undo in the journal (§5) — Swift, db, inboxfeed.
6. Silent spots 6a–6d (§6) — watchmanact, db. Depends on 1 and 2 (both touch merge.go and starts.go).
7. Small items (§7) — daemon, watchmanact, db.
