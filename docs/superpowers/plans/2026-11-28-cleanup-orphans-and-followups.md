# Plan: Clean Up shows leftovers git does not know, and the automatic cleanup's follow-ups

**Spec:** `docs/superpowers/specs/2026-11-28-cleanup-orphans-and-followups-design.md` (approved in ask #1913)
**Board:** #2402 (group) · #2404 · #2414 · **Umbrella branch:** `feature/cleanup-orphans-followups` (each task on its own branch cut from the umbrella in its own worktree, merged into it locally after the task review and the lane gate; one PR umbrella → main at the end)

Go + Swift. One migration (an index, T4). No Tower interface change (Clean Up is a CLI subprocess).

## Order (lanes)

Tasks that edit the same Go files never run in parallel:

- **Wave 1 (parallel):** T1 (`plan.go`, `apply.go`, `result.go`, new `leftovers.go`), T4 (`internal/db` only), T5 (`nested.go`, `unlock.go` `hasOwnCommit`, `internal/gitbin`). No file is shared between them.
- **Wave 2 (parallel), after T1 and T5 are merged:** T2 (Swift only) and T3 (`repopass.go`, `auto.go`, `apply.go`, `plan.go`, `unlock.go`/`inventory.go` — cut from the umbrella after T1 and T5, so it edits their merged code rather than racing it).
- **Wave 3:** T6.

## Rules for every task

- Read `docs/inventory/workbench.md` PROJ-18 before touching `internal/sessioncleanup` or the Clean Up screen. No existing `TestProj18_*` (Go) or `testProj18_*` (Swift) assertion is relaxed, renamed or split; new guards carry the names the spec lists.
- Self-review against `docs/review/review-rules.md` (Go sections; Swift / Desktop conventions for T2) before hand-back.
- Inner loop only: `go test ./internal/<pkg>` for touched packages, `make lint-diff` (Go), `make test-swift FILTER=…` and `make lint-swift` (Swift). The full gate runs per lane before its merge and once on the umbrella.
- **Guard suites every Go task runs before hand-back:** `go test ./internal/sessioncleanup ./internal/inventory`, `go test ./internal/db -run 'Proj17|Proj18|Cleanup|Ended|Finished|Schema|AllTables'`, `go test ./cmd -run 'Cleanup|Proj18'`, `go test ./internal/daemon -run Cleanup`, `go test ./internal/gitbin`.
- Tests use fakes and test clocks for time (no wall-clock waits); subprocesses are reaped in `t.Cleanup`; packages creating git repositories keep `gittest.DisableBackgroundGit()` in `TestMain`.
- Every new path names its failure and has the test the spec's "Failure modes" table lists.

## Task 1 — Leftovers in the Go plan and apply

**Depends on:** none · **Spec:** §1 "Go: what a leftover is", "Go: removing a ticked leftover", Failure modes (leftover rows), Contract change

Files: new `internal/sessioncleanup/leftovers.go` (+ `leftovers_test.go`), `result.go` (`KindLeftover`, reason phrases; the leftover key is `leftover:<device>:<inode>:<absolute path>` — the identity travels inside the ticked key, and the apply compares the fresh `Lstat` with the key's device and inode, never with its own re-plan), `reasons.go` + `testdata/reason_codes.json` (`leftover`, `leftover_symlink`, `leftover_git_data`, `leftover_recent`, `leftover_special`), `plan.go` (sweep path reads leftovers per loaded repository; `measureAll` measures `leftover:` keys via the item's path), `apply.go` (re-check + rename-to-trash + marker + `RemoveAll`; `kindOfKey` knows `leftover:`), `cmd/workbench_cleanup.go` (text line for a leftover), `cmd/workbench_cleanup_golden_test.go` (the golden gains leftover items: one removable folder, one former worktree, one interrupted removal, one kept per catch L1–L5), and a new shared fixture `internal/sessioncleanup/testdata/leftover_plan.json` written by a Go golden test from a real sweep plan over a test repository (`-update` regenerates it), normalised like the existing golden: the temp repository root → `<base>`, device and inode in keys → `<dev>`/`<ino>`, every mtime set with `os.Chtimes` to fixed stamps and the plan run on a fixed test clock (so `modified_at` and the L4 decision are stable), sizes → fixed values or `bytes_known: false`; the test fails on any unnormalised absolute path — the Go↔Swift contract T2 decodes, the same way the Desktop already reads `testdata/reason_codes.json`.

Steps:
1. Leftover read (sweep only): one `ReadDir` of `<main checkout>/.claude/worktrees/`, `Lstat` per entry, catches L1–L5 with `leftoverQuiet = 1 h` on the deps clock; L3 through the existing W1 builder (`Procs.Scan`, `OrphansIn`) and the live set; former worktree and interrupted-removal detection exactly as the spec says (interrupted removal exempt from L4; a trash name without the leftover marker is an ordinary leftover).
2. Apply for named `leftover:` keys under the repository's cleanup lock: re-check identity (dev+inode recorded on the plan item), fresh `git worktree list`, L1–L5, parent resolution; `rename` to `<name>.removing-by-watchtower-<random>`; then (directory) write `.watchtower-leftover-trash` with body `a leftover Watchtower's Clean Up is deleting\n`; `os.RemoveAll`. The builds' `trashMarker` and its recovery stay untouched.
3. Never in a session plan, `AutoRun` or the repository pass.
4. Tests: `TestLeftoverPlanFixture` (the shared fixture is current and machine-independent), `TestProj18_ReplacedLeftoverStays` covers both windows — swapped before the tick (key identity differs from the entry) and between the apply's re-plan and the rename, every `TestLeftovers_*` and `TestProj18_*Leftover*` / `TestProj18_FormerWorktreeIsOffered` the spec names, `TestLeftovers_BuildTrashIsNotALeftoverTrash`, `TestReasonCodesFixture` passing.

## Task 2 — The Clean Up section (Swift)

**Depends on:** Task 1 (reason codes and JSON) · **Spec:** §1 "Swift: the section", frames h–m

Start from branch `feature/cleanup-orphans-followups-mock` (commits `050792de6`, `6c9da53b9`, `8045b6b94`: the model, view, fixtures and frames that drew the approved mockups) — merge it into the task branch first; that code is reviewed in this task like new code.

Files: `WatchtowerDesktop/Sources/WatchtowerCore/Models/SessionCleanup.swift` (`.leftover`, `modifiedAt`, `SessionCleanupReason.Code` gains the five `leftover*` codes — replacing the mock's string matching), `Sources/WatchtowerCore/Services/CleanupScreenModel.swift`, `Sources/WatchtowerCore/Services/SessionCleanupProgress.swift` (if the mock touched it), `Sources/Views/Workbench/Cleanup/*`, `Tests/Core/CleanupScreenModelLeftoverTests.swift`, `Tests/DesignShots/DesignShotFixtures+Cleanup.swift`, `DesignShotCatalog.swift`, the Desktop's `SessionAutoCleanupOutcome` groups if `TestReasonCodesFixture` needs them.

Steps:
1. Merge the mock branch; replace string-matched `leftover_*` codes with `SessionCleanupReason.Code` cases; a new test decodes `internal/sessioncleanup/testdata/leftover_plan.json` (T1's shared fixture, read by path like `SessionAutoCleanupOutcomeTests` reads `reason_codes.json`) and builds the screen model from it — no hand-written leftover JSON in the Swift tests.
2. Every text in the model with a test; `testProj18_LeftoverNeedsItsOwnTick`.
3. Render frames a–m (+k-busy) and compare with `docs/design/mockups/worktree-cleanup/leftovers/` and frames a–g on main: a–g unchanged, h–m match the mockups; attach the comparison in the report.
4. Tests and Swift guard suites: `make test-swift FILTER='CleanupScreen|SessionCleanup|SessionAutoCleanup|WorkbenchSessionDelete|WorkbenchesViewModel.*Cleanup|DesignShots'` (covers every `testProj18_*` class: `WorkbenchSessionDeleteTests`, and `SessionAutoCleanupOutcomeTests` for the reason codes), `make lint-swift`.

## Task 3 — Repository pass follow-ups (#2414 items 1, 2, 3-liveClear, 6, 7, 8)

**Depends on:** Task 1, Task 5 (same files; see Order) · **Spec:** §2 items 1, 2, 3 (liveClear part), 6, 7, 8

Files: `internal/sessioncleanup/repopass.go`, `auto.go` (rotation offset), `apply.go` (`lockRepositories` nil scope), `plan.go` (`loadRepo` re-resolve after the lock wait), `unlock.go`/`inventory.go` (`readLocksBefore` non-regular `locked` → skip before git), new `pending.go` (+ test) for `<workspace>/cleanup/pending-branches/<sha256 of resolved common dir>` (temp + rename), `cmd/workbench_cleanup_auto.go` (the workspace dir into deps).

Tests: `TestProj18_RepositoryPassFinishesAPendingBranch`, `TestProj18_PendingBranchWithNewWorkStays`, `TestProj18_PendingBranchWithItsWorktreeStays`, `TestRepoPass_UnreadablePendingFileIsIgnored`, `TestAutoRun_RepositoryPassRotatesTheStart`, `TestRepoPass_LiveOwnersReadOncePerPass`, `TestLoadRepo_FolderRetargetedWhileWaitingFailsClosed`, `TestLockRepositories_NilScopeIsAnError`, `TestProj18_FIFOLockSkipsTheRepositoryBeforeGit`.

## Task 4 — Database: root index and the ended-sessions prefilter (#2414 items 3-index, 4)

**Depends on:** none · **Spec:** §2 items 3 (index), 4

Files: new `internal/db/migrations/00NNN_terminal_session_worktrees_root_idx.sql` (next free number; `CREATE INDEX IF NOT EXISTS idx_terminal_session_worktrees_root ON terminal_session_worktrees(root)`; down drops it), `internal/db/schema.sql`, snapshots (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`), `internal/db/terminal_session_worktrees.go` (`EndedSessionsForCleanup` prefilter).

Steps: 1. Verify every writer of `last_active_at`, `agent_state_at`, `closed_at` stores UTC with `Z` (grep the writers, Go and Swift); if any does not, skip the prefilter and record it in the report. 2. Prefilter on the first 19 characters vs `since`. 3. Tests: `TestEndedSessionsForCleanup_PrefilterKeepsEveryCandidate`, the existing `TestEndedSessionsForCleanup_*`, schema golden.

## Task 5 — Git safety follow-ups (#2414 items 5, 9, 10)

**Depends on:** none · **Spec:** §2 items 5, 9, 10

Files: `internal/sessioncleanup/nested.go` (W9: skip `.build` only when SwiftPM-shaped), `unlock.go` (`hasOwnCommit` reflog first, hooks-off pinned read, fallback to reachability), `internal/gitbin/run.go` (`filterOverrides` pinned with `--git-dir=<locked admin dir>` on the pinned path).

Tests: `TestProj18_CloneInsideAPlainDotBuildKeepsTheWorktree`, `TestProj18_ChildOfASquashedParentHasNoOwnCommit`, `TestProj18_CommitOnTheBranchIsOwnWork`, `TestProj18_NoReflogFallsBackToReachability`, `TestGitbin_PinnedFilterOverridesCoverConfigWorktree`.

## Task 6 — Contract and docs

**Depends on:** Tasks 1–5 · **Spec:** "Contract change", item 11

Files: `docs/inventory/workbench.md` (PROJ-18 dated amendment citing asks #1853/#1902/#1913 and the spec, the new guard list, changelog line), `docs/features/workbench.md` (Clean Up leftovers, pending branches, rotation, the follow-ups), `docs/features/README.md` (summary line; item 11 punctuation fix), `docs/guide/features/workbench/worktrees-and-cleanup.md` ("Using it": the Not worktrees section; keep under the 8 KB page cap), then `go test ./docs/guide ./internal/kb ./internal/chat ./internal/learn ./internal/inventory` (a title change updates the chat golden with `-update`).
