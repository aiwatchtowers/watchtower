# Watchman autofinish follow-ups — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close the autofinish final-review follow-ups of target #2568: each is fixed with a test or locked with a test.

**Architecture:** These are small, local changes in the Watchman merge, start and drive steps (`internal/watchmanact`, `internal/db`), the worktree code (`internal/workbenchgit`), one sessioncleanup test, and the Desktop journal Undo (Swift). There is no migration and no new screen.

**Tech Stack:** Go 1.26 (SQLite via `internal/sqlcipher`), SwiftUI/GRDB (WatchtowerDesktop).

**Spec:** `docs/superpowers/specs/2026-12-02-watchman-autofinish-tails-design.md`

## Global Constraints

- Owner decisions (spec `## Decisions`):
  - D3: the cap and the live check use the **nearest** armed ancestor (`db.WatchmanArmedAncestor`).
  - D4: unattended worktree adds blank every local filter except a `filter.lfs.*` key holding git-lfs's standard value.
  - D5: a PR retargeted back to main after a merge call is never merged again; it parks.
  - D6: a purged session parks with the "session deleted" card.
- Tests never wait on the wall clock. Use the fake `Clock`/`now`, triggers or fakes; no `time.Sleep`, no raised timeouts.
- Tests that create git repositories call `gittest.DisableBackgroundGit()` in `TestMain`. The packages touched here already do; keep it that way.
- Read `docs/inventory/watchman.md` and `docs/inventory/workbench.md` before editing `internal/watchmanact`, `internal/db`, `internal/workbenchgit` or `internal/sessioncleanup`. Never relax a guard test (`TestWATCHMAN0N_*`, `TestProj10_*`, `TestProj18_*`, PROJ-05/06/17).
- Inner loop only: `go test ./internal/<pkg>` for the touched packages, `make lint-diff`. For Swift, `make test-swift FILTER=…` and `make lint-swift`. The full gate is the controller's job.
- Repo docs are in English. No real ids, emails or local paths in the repo.
- Copy, verbatim:
  - `WatchmanJournalCopy.undoNothing` = `This task changed after Watchman closed it, so there is nothing to undo.`
  - Drive place card = `Watchman could not make a place for <branch>: <error>`
  - Folder-drift park = `the target moved to another folder after the merge call`
  - Merged-elsewhere prefix = `the PR merged into `
  - `reasonEarlierMergeCall` = `Watchman already called merge on this PR before it was retargeted; merge it by hand`
  - Fix-path place park = `the PR could not be fixed: ` (`fixParkPrefix`) + `Watchman could not make a place for <branch>: <error>`
- Standard git-lfs values kept under D4:
  - `filter.lfs.clean` = `git-lfs clean -- %f`
  - `filter.lfs.smudge` = `git-lfs smudge -- %f`
  - `filter.lfs.process` = `git-lfs filter-process`
  - `filter.lfs.required` = `true`

## Review Focus

1. A leaf session restarted while a sibling leaf of the same armed target is live must not start (Task 1, `TestStart_SiblingLeafLiveBlocksRestart`).
2. A repository with a local LFS install keeps real LFS content in a Watchman-made worktree; a planted filter does not run (Task 3, both tests).
3. A PR moved back to `main` after a retarget gets no second `gh pr merge` (Task 2, `TestMerge_RetargetedBackToMainNeverMergedAgain`).
4. After a daemon crash between noting a fix request and delivering it, the session gets at most one fix line and the owner gets a card (Task 6, `TestMerge_FixNotedNotDeliveredParksWithoutTyping`).
5. A target moved to another folder while its final item is queued is never merged in the old folder's repository (Task 6, `TestMerge_FolderDriftSupersedesUnmarked`).

## Lanes and dependencies

| Task | Depends on | Packages |
|------|-----------|----------|
| 1 Cap/live per armed target | none | db, watchmanact |
| 2 Merge guard: retarget vs merged elsewhere | none | db, watchmanact |
| 3 Worktree hardening | none | gitbin, workbenchgit, watchmanact, sessionstart |
| 4 `br-` worktree repository-pass test | none | sessioncleanup, docs |
| 5 Journal Undo | none | WatchtowerDesktop, db, inboxfeed |
| 6 Silent spots 6a–6d | 1, 2 | watchmanact, db |
| 7 Small items | 2 | daemon, watchmanact, db |

Wave 1 (parallel lanes): 1, 2, 3, 4, 5. Wave 2: 6, 7.

Shared files inside wave 1: `internal/watchmanact/merge.go` (Task 2; Task 3 touches only `BranchWorktreeIn`) and `docs/features/watchman.md` (Tasks 1, 2, 4, each in its own paragraph). These are textual conflicts; the controller resolves them when it merges the wave into the umbrella and runs the touched packages' tests after the merge. `docs/features/README.md` summary lines are written once, by Task 7, after every doc edit has landed.

---

### Task 1: Cap and live session per armed target (spec §1)

**Files:**
- Modify: `internal/watchmanact/starts.go` (`canStartCarded` :144-230, `targetStarts` key)
- Modify: `internal/db/watchman_autofinish.go` (`CountWatchmanStarts` :329, `ClaimWatchmanStartArmed` :261, count at :287)
- Modify: `internal/db/watchman_starts.go` (cap card key)
- Test: `internal/db/watchman_autofinish_test.go`, `internal/watchmanact/starts_test.go`
- Docs: `docs/features/watchman.md`, the guide's Watchman page (`docs/guide/…watchman…`; run `go test ./docs/guide`)

**Interfaces:**
- Produces:
  - `func (db *DB) CountWatchmanStartsUnder(rootID int64, since time.Time) (int, error)`: starts whose `target_id` is `rootID` or in its subtree (`ticketSubtreeCTE`).
  - `WatchmanStart` gains `RootID int64`. `ClaimWatchmanStartArmed` counts under `RootID` and, inside its transaction, re-reads the nearest armed ancestor of `s.TargetID`. A result `!= s.RootID` refuses the claim with the new `WatchmanClaimMoved`; the arming refusal is unchanged.
  - `canStartCarded` keys `LiveForTarget`, the count, the cap card and `targetStarts` on `root := WatchmanArmedAncestor(r.TargetID)`. `root == 0` → no start.
  - `watchman_starts.target_id` stays the leaf.

- [ ] **Step 1: Write the failing db tests.**
  - `TestWatchmanArmedAncestor_Nearest`: L1 under armed R → R; armed L1 → L1; R and child C both armed, leaf under C → C; nothing armed → 0.
  - `TestCountWatchmanStartsUnder_CountsSubtree`: R with leaves L1, L2; starts on R, L1, L2 → 3; a start on an unrelated target is not counted.
  - `TestClaimWatchmanStart_CapAcrossLeaves`: 10 starts split over R and L1 → claim on L2 with `RootID=R` refused as cap.
  - `TestClaimWatchmanStart_DisarmedAfterResolve`: disarm R, then claim with `RootID=R` → refused, no row.
  - `TestClaimWatchmanStart_ReparentedAfterResolve`: move L1 under an unarmed parent, then claim with `RootID=R` → refused, no row.
  - `TestClaimWatchmanStart_MovedToOtherArmedRoot`: move L1 under armed R2, then claim with `RootID=R` → `WatchmanClaimMoved`, no row; a claim with `RootID=R2` then counts under R2.
- [ ] **Step 2: Write the failing watchmanact tests.**
  - `TestStart_SiblingLeafLiveBlocksRestart`: armed R, live session on L2, restart on L1 → `canStart` false, no start.
  - `TestStart_CapSharedAcrossLeaves`: 10 starts over R and L1 → fix start on L2 refused, one cap card keyed on R.
  - `TestStart_NestedArmedKeepsOwnBudget`: R and child C armed, 10 starts under R outside C → a start on C's leaf is allowed.
  - `TestStart_ArmedAncestorReadErrorNoStart`: the ancestor read fails (fake DB hook) → no start, no card.
- [ ] **Step 3: Run them.** `go test ./internal/db ./internal/watchmanact -run 'CountWatchmanStartsUnder|ClaimWatchmanStart_|TestStart_'` → FAIL.
- [ ] **Step 4: Implement** the Interfaces above.
- [ ] **Step 5: Run the touched packages in full.** `go test ./internal/db ./internal/watchmanact` → PASS, including unchanged `TestStart_OneLivePerTarget`, `TestStart_SecondLiveSessionBlocksARestart`, `TestDrive_CapHitParksOnceWithCause`, `TestStart_ConcurrentCapHitsWriteOneCard`, `TestCountWatchmanStarts_Window`, `TestClaimWatchmanStart_CapAndZeroTime`, `TestMerge_FixStartWaitsForOtherLiveSession`, `TestDrive_NoStartWhileASessionLives` and `TestWATCHMAN04_NothingActsOnUnarmedSession`.
- [ ] **Step 6: Update the docs.** watchman.md and the guide page: "per target" → "per armed target, counting its sub-targets". Then run `go test ./docs/guide`.
- [ ] **Step 7: Commit** `fix(watchman): count starts and live sessions per armed target (#2568)`.

### Task 2: Merge guard — open retarget vs merged elsewhere (spec §3)

**Files:**
- Modify: `internal/db/watchman_drive.go` (:294 prefix, :370-399 predicates)
- Modify: `internal/watchmanact/merge.go` (:75 `wrongBaseReason`, :590, :671, :821, :892 `closedCallOn`, :981)
- Modify: `internal/watchmanact/drive.go` (:321 `unsettledCall`)
- Test: `internal/db/watchman_drive_test.go`, `internal/watchmanact/merge_test.go`

**Interfaces:**
- Produces:
  - `const WatchmanParkMergedWrongBasePrefix = "the PR merged into "`
  - `func mergedElsewhereReason(base, want string) string`, used at :981.
  - `WatchmanClosedMergeCalls` is renamed `WatchmanReleasedMergeCalls(ctx, itemID) ([]WatchmanItem, error)`. It returns marked items parked `the PR was closed` **or** with the prefix `the PR targets `.
  - `closedCallOn` is renamed `releasedCallOn`.
  - New park reason `reasonEarlierMergeCall` (copy in Global Constraints) for a refusal on a PR that is not closed.

- [ ] **Step 1: Write the failing tests.**
  - Extend `TestWatchmanUnsettledMergeCalls` with rows for both prefixes; both are excluded.
  - `TestWatchmanReleasedMergeCalls`: closed and "targets" are included; "merged into" is not.
  - `TestMerge_RetargetedBackToMainNeverMergedAgain`: item A is marked on #7; #7 is OPEN with base `release` → A parks "the PR targets …". Then #7's base is `main` and approved item B runs → `wantNoMerge`, and B is parked with `reasonEarlierMergeCall`.
  - Tighten `TestMerge_MarkedMergedIntoAnotherBaseStaysParked` (`merge_test.go:722`): assert A's reason starts with `the PR merged into `, and assert B's actual outcome and reason. Run it first and record the real outcome; it must not be merged.
  - Add a row to `TestWATCHMAN01_MergeOnlyThroughGate` for the retarget-back refusal.
- [ ] **Step 2: Run them.** `go test ./internal/db ./internal/watchmanact -run 'MergeCalls|RetargetedBack|MergedIntoAnother|WATCHMAN01'` → FAIL.
- [ ] **Step 3: Implement** the Interfaces above. `unsettledCall` and `WatchmanUnsettledMergeCalls` exclude both prefixes.
- [ ] **Step 4: Run the touched packages in full.** `go test ./internal/db ./internal/watchmanact` → PASS.
- [ ] **Step 5: Update the docs.** watchman.md: the retarget-back park (the owner merges by hand).
- [ ] **Step 6: Commit** `fix(watchman): never call merge again on a PR retargeted back to main (#2568)`.

### Task 3: Worktree hardening (spec §2)

**Files:**
- Modify: `internal/gitbin/run.go` (`overridesFor` :141, a variant that keeps the standard LFS values)
- Modify: `internal/workbenchgit/run.go` (`execRunner` :103-140, a new ctx marker)
- Modify: `internal/workbenchgit/worktree.go` (`placeWorktree` :136, `EnsureWorktree` :267)
- Modify: `internal/workbenchgit/worktree_branch.go` (`BranchWorktree` :32)
- Modify: `internal/watchmanact/merge.go` (`BranchWorktreeIn` :~1455), plus the start path a Watchman session's placement takes (find where `StartSession`/`StartSessionIn` reach `sessionstart` placement)
- Test: `internal/gitbin/run_test.go`, `internal/workbenchgit/untrusted_test.go`, `internal/workbenchgit/worktree_test.go` (or the files holding `TestSpareBuildRefusesASymlinkedWorktreesFolder`)
- Docs: `docs/features/workbench.md` ("Session place" v1 limit)

**Interfaces:**
- Produces:
  - `func WithUnattendedCheckout(ctx context.Context) context.Context` in workbenchgit (exported, so watchmanact and sessionstart can set it). It is separate from `withSpareWork`.
  - Under it, `execRunner` builds a `worktree add` argv with `gitbin.UnattendedCheckoutArgsIn(ctx, bin, dir, args...)`. That is `BackgroundWriteArgsIn`'s readConfig plus filter overrides that keep the standard LFS values (Global Constraints), and it keeps a leading `-c k=v` pair in front.
  - Also `func IsUnattendedCheckout(ctx context.Context) bool`, for tests.
  - The ctx reaches placement: `sessionstart.Port.Start` → `Start` → `placement.go:125` `CreateWorktree(ctx, …)`. Start detaches with `context.WithoutCancel`, which keeps values. No start-request field.
  - Watchman sets the marker at every start it makes, in one place each:
    - `startForTarget` (`starts.go:~230-240`), before both `StartSessionIn` and `StartSession`. That covers drive, umbrella, fix and stall-restart starts, because they all go through it.
    - The handover start (`twin_ask.go:477`).
    - `BranchWorktreeIn`.
  - `placeWorktree`, `BranchWorktree` and `EnsureWorktree` call `realFolderUnder(p.topLevel, worktreesDir)` under `LockWorktrees`, before `worktree add`. An error refuses the add.

- [ ] **Step 1: Write the failing gitbin unit test** `TestOverridesKeepStandardLFS`. Fields `local filter.lfs.smudge` with value `git-lfs smudge -- %f` → no override for it. The same key with `sh -c evil` → blanked. `filter.x.process` → blanked. A `-c` pair in the args → kept first.
- [ ] **Step 2: Write the failing workbenchgit tests.**
  - `TestBranchWorktree_PlantedFilterNeverRuns` (local branch and `origin/` cases) and `TestUnattendedCreateWorktree_PlantedFilterNeverRuns`: copy `TestUntrustedConfig_NoFilterDriverRuns` (`untrusted_test.go:72`). The marker file is absent and `Created` is true.
  - `TestOwnerCreateWorktree_FilterStillRuns`: without the marker, the filter runs (no change for the owner).
  - Add `worktree add` rows (unattended/owner) to `TestExecRunner_HooksOnlyForTheOwnersWrites` (:49).
  - `Test{Place,Branch,Ensure}Worktree_RefusesSymlinkedWorktreesFolder`: copy `TestSpareBuildRefusesASymlinkedWorktreesFolder` (`spare_owner_test.go:406`). The add is refused and nothing is created outside.
  - `TestBranchWorktree_NoClaudeFolderYet`: a repository without `.claude` → created under `.claude/worktrees`.
  - `TestBranchWorktree_UnreadableClaudeRefused`: `.claude` with mode 000 → refused. Restore the mode in `t.Cleanup`.
- [ ] **Step 2b: Write the failing marker-reach tests.**
  - watchmanact `TestStarts_EveryWatchmanStartIsUnattended`: fake `StartSession`/`StartSessionIn` record `workbenchgit.IsUnattendedCheckout(ctx)`. Drive, umbrella, fix, stall-restart and handover starts → all true. Also a fake `BranchWorktree` → true.
  - sessionstart `TestPlacement_UnattendedCtxBlanksPlantedFilter`: `Start` with a marked ctx in a repository with a planted filter → the worktree is placed and the filter never runs. The same start without the marker → the filter runs (owner start unchanged).
- [ ] **Step 3: Run them.** `go test ./internal/gitbin ./internal/workbenchgit ./internal/watchmanact ./internal/sessionstart -run 'StandardLFS|PlantedFilter|FilterStillRuns|HooksOnlyForTheOwnersWrites|SymlinkedWorktreesFolder|NoClaudeFolder|UnreadableClaude|EveryWatchmanStartIsUnattended|UnattendedCtxBlanks'` → FAIL.
- [ ] **Step 4: Implement** the Interfaces above.
- [ ] **Step 5: Run the touched packages in full.** `go test ./internal/gitbin ./internal/workbenchgit ./internal/watchmanact ./internal/sessionstart` → PASS, including `TestProj10_*`, the SPARE tests and the REVIEW-05 tests, all unchanged.
- [ ] **Step 6: Update the docs.** workbench.md: the unattended-checkout rule, the standard-LFS exception, the symlinked folder refusal, and the session's own git commands as out of scope.
- [ ] **Step 7: Commit** `fix(workbench): no repository filter driver and no symlinked worktrees folder in unattended worktree adds (#2568)`.

### Task 4: `br-` worktree removal locked by a test (spec §4)

**Files:**
- Test: `internal/sessioncleanup/repopass_test.go`
- Docs: `docs/features/watchman.md` (:196)

- [ ] **Step 1: Write the tests.** They should pass with no code change, because they lock existing behaviour.
  - `TestRepoPass_RemovesIdleWatchmanBranchWorktree`: `.claude/worktrees/br-task-x` with branch `task/x`, clean, pushed, last activity older than `idleFor` (fake clock), no session → removed; the branch `task/x` is kept (it predates the worktree).
  - `TestRepoPass_KeepsBranchWorktreeWithLiveSession`: the same with a live session whose cwd is inside it → kept.
- [ ] **Step 2: Run them.** `go test ./internal/sessioncleanup -run 'BranchWorktree'` → PASS. If either fails, stop and report: the spec's §4 premise is wrong.
- [ ] **Step 3: Run the package.** `go test ./internal/sessioncleanup` → PASS (`TestProj18_*` unchanged).
- [ ] **Step 4: Update the docs.** watchman.md :196: add "the automatic repository pass removes it once idle for 72 h, clean and pushed".
- [ ] **Step 5: Commit** `test(cleanup): the repository pass removes an idle Watchman branch worktree (#2568)`.

### Task 5: Undo in the Watchman journal (spec §5)

**Files:**
- Modify: `WatchtowerDesktop/Sources/App/AppState+Watchman.swift` (:21-31)
- Modify: `WatchtowerDesktop/Sources/ViewModels/WatchmanJournalViewModel.swift` (`Actions.undo`, :416-418, `save` :497-507)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/WatchmanJournalCopy.swift`
- Modify: `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+Sessions.swift` (:414-421, share the helper)
- Modify: `internal/db/targets.go` (:519, :537)
- Test: `WatchtowerDesktop/Tests/WatchmanJournalViewModelTests.swift`, `WatchtowerDesktop/Tests/Core/WatchmanJournalCopyTests.swift`, `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+Watchman.swift`, `internal/db/watchman_relevance_undo_test.go`, `internal/db/targets_test.go`, `internal/inboxfeed/testdata/screen_writes.json`
- Docs: `docs/features/inbox-core.md` (:126)

**Interfaces:**
- Produces:
  - `Actions.undo: (_ item: WatchmanJournalItem) async throws -> Bool`, which needs the item's workbench and target ids.
  - `WorkbenchesViewModel.reportOwnerWrites(workbenchID: Int64, targetIDs: [Int64])`: calls `onOwnerWrite` and bumps `boardReloads[workbenchID]`. Used by Undo and `markInProgressOnWorkOn`.
  - `WatchmanJournalCopy.undoNothing`.
  - The perform key is `watchman.undo_relevance:<itemID>`.

- [ ] **Step 1: Write the failing Go tests.**
  - `TestUndoWatchmanRelevance_ReportsRolledUpParent`: a leaf under a parent → `rolled_up` contains the parent id.
  - Guard-clause tests, each with `applied=false` and nothing written: outcome `overridden`, `owner_kept=1`, `closed_history_id=0`, a non-relevance kind, an already undone item.
  - `TestSetTargetStatusOn_ReturnsProgressError` and `TestSetTargetStatusOn_ReturnsParentReadError` use a fake querier that fails that statement.
  - Add a rolled-up case to the inboxfeed golden `screen_writes.json` (regenerate per that test's `-update` flag).
- [ ] **Step 2: Write the failing Swift tests.**
  - `testUndoNotAppliedShowsNothingToUndo`: the fake undo returns false → `actionError == WatchmanJournalCopy.undoNothing`.
  - `testUndoAppliedReportsOwnerWrites`: the fake returns rolledUp `[parent]` → the report holds `[leaf, parent]`, `boardReloads[wb]` is incremented, and `actionError == nil`.
  - `testUndoUsesStablePressKey`: the AppState undo closure, over a fake tower `perform`, passes `key: "watchman.undo_relevance:<itemID>"`; two presses for the same item use the same key.
  - `WatchmanJournalCopyTests` gets the new line.
  - A DesignShot of the journal with the line.
- [ ] **Step 3: Run them.** `go test ./internal/db ./internal/inboxfeed -run 'UndoWatchmanRelevance|SetTargetStatusOn'` and `make test-swift FILTER='WatchmanJournalViewModelTests|WatchmanJournalCopyTests'` → FAIL.
- [ ] **Step 4: Implement** the Interfaces above. In `setTargetStatusOn`, join both errors into `cascadeErr`, as :548-566 do.
- [ ] **Step 5: Run everything touched.** `go test ./internal/db ./internal/inboxfeed`, the same Swift filter, `make lint-swift`, and `make desktop-shots DESKTOP_SHOTS=<scratch dir>` → PASS. Look at the new shot.
- [ ] **Step 6: Update the docs.** inbox-core.md :126 adds Watchman's relevance close (system) and Undo (owner).
- [ ] **Step 7: Commit** `fix(watchman): Undo reports the owner's writes and says when there is nothing to undo (#2568)`.

### Task 6: Silent spots (spec §6a–6d)

Depends on Tasks 1 and 2 (same files).

**Files:**
- Modify: `internal/watchmanact/merge.go` (`requestFix` :~1130-1180, `handleMerge` :217-224 and :638-660, `mergePlaceOf` :362-402)
- Modify: `internal/watchmanact/drive.go` (`driveMemo` :65, `startUmbrellaSession` callers :288/:513, `readFailed` pattern :646-661)
- Modify: `internal/db/watchman_autofinish.go` (a new note write), `internal/db/watchman_items.go` (the `WatchmanItem` scan)
- Test: `internal/watchmanact/fixstart_test.go`, `drive_test.go`, `merge_test.go`, `internal/db/watchman_autofinish_test.go`

**Interfaces:**
- Produces:
  - `func (db *DB) NoteFixRequestWatchmanItem(id int64, lease time.Time, head string, at time.Time) (bool, error)`: sets `fix_head` and `fix_requested_at` while the state stays `deciding`; false means a stale lease.
  - `db.WatchmanItem.WorkbenchFolderID int64` (0 = home), scanned everywhere the struct is read.
  - `driveMemo.placeFails int`.

- [ ] **Step 1: Write the failing 6a tests.**
  - `TestMerge_WaitFixFailureTypesLineOnce`: a trigger (as at `stall_test.go:956`) aborts the `waiting_fix` update. Run a pass, drop the trigger, expire the lease with the fake clock, run again → exactly one `DeliverLine`.
  - `TestMerge_FixNoteFailureDeliversNothing`: a trigger aborts the note → zero `DeliverLine`; the item is `deciding`.
  - `TestMerge_FixNotedNotDeliveredParksWithoutTyping`: write the note directly, skip delivery, advance past `fixWaitMax` → parked with the fix card, zero `DeliverLine`.
  - `TestMerge_FixNoteStaleLeaseDeliversNothing`.
- [ ] **Step 2: Write the failing 6b tests.**
  - `TestDrive_PlaceFailureCardsAfterMaxFailures`: a fake `BranchWorktree` always errors → no card for the first `driveMaxFailures-1` passes, then exactly one drive card `Watchman could not make a place for <branch>: <error>`, advancing the clock by `driveLookEvery`.
  - `TestDrive_PlaceSuccessResetsFailures`.
  - `TestMerge_FixPlaceFailureCardNamesPlace`: the fix start's `branchCheckout` keeps failing (fake `BranchWorktree`), so `DeferFixStartWatchmanItem` records the place error as the item's reason. Past `fixWaitMax` → the park reason is `the PR could not be fixed: Watchman could not make a place for <branch>: <error>`. A non-place refusal keeps today's text.
  - Unarmed → no card. Check that `TestWATCHMAN04_NothingActsOnUnarmedSession` stays unchanged.
- [ ] **Step 3: Write the failing 6c tests.**
  - `TestMerge_PurgedSessionParksWithCard`: armed target, a round item, the `terminal_sessions` row deleted (FK SET NULL on `review_rounds`) → parked `reasonSessionDeleted` with a card.
  - `TestMerge_PurgedSessionDisarmedSupersedes`: the same while disarmed → superseded, no card.
- [ ] **Step 4: Write the failing 6d tests.**
  - `TestMerge_FolderDriftSupersedesUnmarked`: queue a final item, run `SetTargetFolderTx` to another folder, run a pass → superseded, no merge call; the next drive queues an item with the new folder.
  - `TestMerge_FolderDriftMarkedParks`: marked → parked with `the target moved to another folder after the merge call`.
- [ ] **Step 5: Run them.** `go test ./internal/db ./internal/watchmanact -run 'WaitFixFailure|FixNote|FixNoted|PlaceFailure|PlaceSuccess|PurgedSession|FolderDrift'` → FAIL.
- [ ] **Step 6: Implement.**
  - 6a: note before `DeliverLine`. On re-entry with `FixHead == head` inside `fixWaitMax`, skip delivery and go to the wait.
  - 6b: count the place failures and card them on the drive path. On the fix path, `fixStartReady` passes the place error as the defer reason, and the 6 h park uses it.
  - 6c: check for a gone or deleting session after the arming check, at both `mergeOwed` sites.
  - 6d: compare the stored folder with the current one right after `mergeOwed`.
- [ ] **Step 7: Run the touched packages in full.** `go test ./internal/db ./internal/watchmanact ./internal/watchman` → PASS, including `TestWATCHMAN03_GitSourceSkipsWatchmanMerges`, `TestWATCHMAN04_*` and `TestWatchmanMergeItem_FolderSurvivesSessionDelete`, all unchanged.
- [ ] **Step 8: Update the docs.** watchman.md: the place card and folder drift.
- [ ] **Step 9: Commit** `fix(watchman): one fix line per head, cards for place failures, purged sessions and folder drift (#2568)`.

### Task 7: Small items and the README (spec §7, Docs)

Depends on Task 2 (`merge_test.go`). Runs after the wave-1 doc edits have landed.

**Files:**
- Modify: `cmd/sync.go` (`wireWatchmanTwin` :1358-1380)
- Modify: `internal/daemon/watchman_twin.go` (`SetWatchmanTwin` :51-92)
- Modify: `internal/watchmanact/ghpr.go` (:320-326 body cap; delete `FetchRef` :348-354), `internal/watchmanact/ghpr_test.go` (delete `FetchRef`'s test :297)
- Modify: `internal/watchmanact/protection.go` (:40-44 → `DefaultBranch`)
- Modify: `internal/db/watchman_starts.go` (delete `WatchmanCapParkSince` :37-49)
- Modify: `internal/watchmanact/starts_test.go` (:65-69), `internal/watchmanact/drive_test.go` (:43)
- Modify: `docs/features/README.md` (the Watchman and Workbench summary lines: cap per armed target, the retarget-back park, the place card, unattended-checkout filters with the standard-LFS exception, the `br-` removal by the repository pass)
- Test: `cmd/sync_watchman_test.go` (new), `internal/daemon/watchman_twin_test.go` (new)

**Interfaces:**
- Produces:
  - In cmd: `type watchmanPort interface { Start(context.Context, handlers.StartRequest) (handlers.StartResult, error); StopLaunch(context.Context, int64, uint64) error }`.
  - `func watchmanStarts(port watchmanPort) (start func(context.Context, int64, int64, string) (int64, error), stop func(context.Context, int64, uint64) error, startIn func(context.Context, watchmanact.StartPlace) (int64, error))`: today's three closures, moved out of `wireWatchmanTwin` unchanged.
  - In daemon: `func (d *Daemon) watchmanTwinDeps(/* SetWatchmanTwin's params */) watchmanact.TwinDeps`, which `SetWatchmanTwin` calls.

- [ ] **Step 1: Write the failing cmd tests** (fake `watchmanPort`):
  - `TestWatchmanStarts_StopMapsRunChanged`: StopLaunch returns `sessionstart.ErrRunChanged` → `stop` returns `watchmanact.ErrRunChanged`; another error passes through as is.
  - `TestWatchmanStarts_StartInPassesPlace`: `startIn` with Dir, Agent and FolderID → the port's request carries all three plus Workbench, Target and Brief.
  - `TestWatchmanStarts_StartPassesTargetAndBrief`.
- [ ] **Step 2: Write the failing daemon test** `TestWatchmanTwinDeps_Wired`. These fields are non-nil: ReadRun, BranchWorktree, PRBase, ReviewPlace, Live, LiveForTarget, Relevance, WakeRelevance, Wake, StartSession, StartSessionIn, StopSession, Feed, AIAllowed.
- [ ] **Step 3: Write the failing test** `TestPRText_BodyCappedByRunes`. A body of 65 537 Cyrillic runes → 65 536 runes, valid UTF-8.
- [ ] **Step 4: Run them.** `go test ./cmd -run WatchmanStarts`, `go test ./internal/daemon -run WatchmanTwinDeps` and `go test ./internal/watchmanact -run PRText` → FAIL.
- [ ] **Step 5: Implement.**
  - Both extractions, and the rune cap.
  - Delete `FetchRef` (and its test) and `WatchmanCapParkSince`.
  - `CheckProtection` calls `DefaultBranch`.
  - `starts_test.go` helper returns `(bool, error)`; its callers check the error.
  - `drive_test.go:43`: the clock starts at `time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)`.
  - README summary lines.
- [ ] **Step 6: Run everything touched.** `go test ./internal/daemon ./internal/watchmanact ./internal/db` and `go test ./cmd -run 'Watchman|Sync'` → PASS. Then `make lint-diff` → clean.
- [ ] **Step 7: Commit** `chore(watchman): test the twin wiring; drop dead code; feature summaries (#2568)`.
