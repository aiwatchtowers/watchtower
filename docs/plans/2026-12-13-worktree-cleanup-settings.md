# Worktree Cleanup Settings Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give each workbench a "Worktrees" section in Project setup. It has a cleanup mode that only the automatic passes obey, a cache folder list (detected kinds plus folders the owner or an agent adds) that every cleanup path uses, and an "On disk" line.

**Architecture:** Settings are stored in a new `projects.worktree_cleanup` column and a new `workbench_cache_folders` table (migration 00235). One Go table, `cacheKinds`, in `internal/sessioncleanup` drives detection, W10, the build prune and the activity measure. A builder function, `settingsOf(w)`, decides which workbench's settings a worktree follows. The Desktop reads and writes through a new CLI verb, `workbench worktree-cleanup`. Agents edit only added folders, through a new MCP tool, `set_cache_folder`.

**Tech Stack:** Go 1.26 (goose migrations, cobra CLI, `internal/tools` MCP registry), SwiftUI Desktop (DesignKit, `WorkbenchCLI`), WatchtowerKit.

**Spec:** docs/superpowers/specs/2026-12-13-worktree-cleanup-settings-design.md (approved in ask #2538; the approval covers the §11 PROJ-18 amendment)

## Global Constraints

- The mode values are exactly `remove_merged` | `caches_only` | `leave`. NULL means `remove_merged`. The CLI spells them `remove-merged|caches-only|leave`.
- The mode governs only the automatic passes: the session part of `AutoRun` and the repository pass. A Desktop delete, the phone's close (`ApplyClose`) and the Clean Up screen ignore it. The cache list applies on every path.
- `settingsOf(w)`:
  - In the session part, delete and close, a worktree follows the applied session's workbench.
  - In the repository pass and the Clean Up sweep, it follows the workbenches of its owners (`rootOwners`).
  - With no owner, it takes the strictest mode across the repository's workbenches and the **union** of their cache lists.
  - Strictest is `leave` > `caches_only` > `remove_merged`.
  - Under the union, a detected kind is off only if every workbench switched it off, and an added path counts if any workbench lists it.
  - Owners in several workbenches likewise take the strictest of their modes and the union of their lists (D12).
- The mode is re-read in every re-check, the cache prune's `mayPrune` included. A switch to `leave` stops the next prune; `caches_only` still prunes caches.
- The new reason code is exactly `cleanup_setting`. It goes in `closeGroups` under `GroupKeptOnPurpose`. `leftWork` treats it as may-change.
- Detected kinds:
  - unchanged: `.build` (proof `workspace-state.json` inside) and `DerivedData` (proof by content, any name);
  - new: `node_modules` (`package.json`); `target` (`Cargo.toml` or `pom.xml`); `.next` (`next.config.js|mjs|ts`); `.venv` and `.pytest_cache` (`pyproject.toml` or `requirements.txt`); `.gradle` and `build` (`settings.gradle(.kts)` or `build.gradle(.kts)`). For each new kind the marker must sit in the same parent.
  - `dist` and `out` are not kinds.
- The protected elements of an added path are `.git`, `.superpowers`, `.watchtower`, `.claude`, `.codex`, and `.env*`. An added folder that holds `.git`, `.superpowers`, `.watchtower` or `.env*` anywhere inside is kept at prune time.
- Refusal texts are Go constants in `cachefolders.go`, verbatim from spec §8.1. The CLI, the MCP tool and the Desktop show the same text.
- Mode captions are verbatim from spec §8.2:
  - "Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, or after 3 idle days for a locked worktree or one with no session."
  - "Worktrees stay; their caches go when the session ends."
  - "Nothing is removed automatically. Delete and Clean Up… still work."
- Agent: it adds folders, removes only rows with `added_by = agent`, never sets the mode, and never switches a detected kind. CLI writes are refused under an agent (`refuseUnderAgent`).
- Unchanged:
  - process holding (`catchAnyProcess` over the whole worktree, D13/D14; changes belong to target #2999);
  - merge and push rules (W3, W7);
  - the #1878 rule (an ignored file outside the cache set keeps the worktree);
  - engine timing (prune at session end; 72 h idle for locked worktrees and in the repository pass).
- No new git run in `internal/sessioncleanup` may carry `--force`, `-f`, `fetch` or `prune`.
- Public repo: fixtures use `acme`/`example.com` names and temp dirs only, with no local absolute paths or live-install data.
- Docs are in English. The guide page stays at or under 8192 bytes without learn cards, so split it into a sibling page if needed.

## Review Focus

- **A monorepo marker at depth.** `apps/web/package.json` with an ignored `apps/web/node_modules` counts as a cache. A root `node_modules` without a root `package.json` does not. The test goes in T3 (`TestProj18_DetectedKindBesideItsMarkerIsACache` covers both depths).
- **A path with a trailing slash, `./` or backslashes typed by the owner.** `./.cache/` is stored as `.cache`, and `a//b` as `a/b`. A backslash is an ordinary character on macOS, so `a\b` is stored literally. The test goes in T2 (`TestCacheFolderPath_CleansSpellings`).
- **The same folder added by an owner on one workbench and an agent on another, sharing a repository.** The union applies to an unowned worktree. Each workbench's screen shows only its own rows. The test goes in T4 (`TestProj18_UnownedWorktreeUsesTheUnionOfLists` covers it).
- **Switching a kind off while its folder sits in trash.** The trash is still finished, because the marker decides. The test goes in T3 (`TestProj18_TrashOfARemovedRowIsStillFinished` gains an off-kind case).
- **An "On disk" line on a workbench with no git folder.** It shows zeros, not an error. The test goes in T5 (`TestWorktreeCleanupCmd_DiskWithNoRepositoryIsZero`).

## Coverage map (each spec row has exactly one owning task)

| Owner | Spec rows |
|---|---|
| T1 | F1, F17, P1, P20 |
| T2 | F5, P14, P29 |
| T3 | F7, F8, F9, F11, F12, P5b, P8, P9, P10, P11, P12, P21, P22, P23, P24, P28, P30 |
| T4 | F6, F10, F13, F18, P2, P3, P4, P5, P5a, P5c, P6, P7 |
| T5 | F14, F15, P19, P25 |
| T6 | F4, F16, P16, P17, P18 |
| T7 | F2, F3, P13, P15, P26, P27, the §4.5 empty state and "not detected now" |
| T8 | docs, the amendment, and the README row (spec §10, §11) |

A row whose tests span several tasks (P13, F2, F14, P16, P17, P21) is owned by the task that finishes it. Each test is written in the task named after it in the steps below.

## Parallel lanes

- T1 and T2 have no dependencies and run in parallel, each in its own worktree and branch.
- T3 starts after T1 and T2. T4 starts after T3.
- T5 (after T1–T3) and T6 (after T1 and T2) can run in parallel.
- T7 starts after T5. T8 starts after T3–T7.
- The controller merges each lane. Two implementers never share one working tree.

## Review checklist (every implementer self-checks before hand-back)

- Read `docs/review/review-rules.md` §§2, 5, 6, 7, 8 and 9. Swift tasks also read "Swift / Desktop conventions" (lifecycle and state, Go ↔ Swift dual-path contracts, error handling, design kit, tests).
- `docs/inventory/workbench.md` PROJ-18: no existing `TestProj18_*` assertion is edited. New guards use the `TestProj18_` prefix. A fixture that would flip is a stop-and-report, never an edit.
- `internal/sessioncleanup`: no git argv with `--force`, `-f`, `fetch` or `prune`. Every deletion goes through `removeBuildDir` (rename into marked trash) after a fresh `mayPrune` and `lastCheck`.
- Write transactions are single statements. No git or disk work happens inside a transaction (CLAUDE.md "Database & Migrations").
- Tests that create git repositories run `gittest.DisableBackgroundGit()` in `TestMain`. They never wait on wall-clock time; use the injected clock and fakes. Any subprocess is reaped in `t.Cleanup`.
- Public-repo hygiene: no live ids, names, domains or local absolute paths in code, fixtures, goldens or commit messages.
- Go: `make lint-diff`. Swift: `make lint-swift` (lint-diff does not check Swift).

---

### Task 1: Storage — migration 00235 and the db API

**Depends on:** none

**Files:**
- Create: `internal/db/migrations/00235_worktree_cleanup.sql` (exact SQL in spec §4.1), `internal/db/worktree_cleanup.go`, `internal/db/worktree_cleanup_test.go`
- Modify: `internal/db/schema.sql` (the `projects` column after `ask_guard_mode`'s neighbours, and the new table with comments), `internal/db/db_test.go` (`TestAllTablesExist` gains `workbench_cache_folders`), `internal/db/testdata` snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (both regenerated)

**Interfaces — Produces:**
```go
type WorktreeCleanupMode string
const (CleanupRemoveMerged WorktreeCleanupMode = "remove_merged"; CleanupCachesOnly = "caches_only"; CleanupLeave = "leave")
type CacheFolderRow struct { Path, State, AddedBy, SessionLabel string; CreatedAt time.Time } // State "added"|"off", AddedBy "owner"|"agent"
type WorktreeCleanupSettings struct { Mode WorktreeCleanupMode; ModeIsDefault bool; Rows []CacheFolderRow }
func (db *DB) WorktreeCleanup(ctx context.Context, wbID int64) (WorktreeCleanupSettings, error)
func (db *DB) SetWorktreeCleanupMode(ctx context.Context, wbID int64, m WorktreeCleanupMode) error // remove_merged writes NULL
func (db *DB) AddCacheFolder(ctx context.Context, wbID int64, row CacheFolderRow) (stored CacheFolderRow, existed bool, err error) // INSERT … ON CONFLICT DO NOTHING, then read back
func (db *DB) RemoveCacheFolder(ctx context.Context, wbID int64, path string, agentOnly bool) (removed bool, err error) // state='added'; agentOnly adds AND added_by='agent'
func (db *DB) SetCacheKindOff(ctx context.Context, wbID int64, kind string, off bool) error // off inserts an 'off' row (added_by owner), on deletes it
```

- [ ] **Step 1: Write the failing tests** in `worktree_cleanup_test.go`:
  - `TestMigration00235_UpDownRoundTrip`: up, then down, then up on a temp db. The column and the table exist after up and are gone after down. A CHECK rejects `mode='sometimes'`.
  - `TestWorktreeCleanup_DefaultIsRemoveMerged`: a new workbench reads `Mode == CleanupRemoveMerged`, `ModeIsDefault == true`, and no rows. Setting `remove_merged` stores NULL.
  - `TestWorktreeCleanup_FailedWriteLeavesTheOldValue`: on a closed or cancelled ctx the write errors and a re-read shows the old mode and rows.
  - `TestCacheFolders_AddKeepsTheFirstWriter`: an agent adds `.derived-mobile` with label "Phone tabs", then the owner adds the same path. The result is `existed == true`, and the stored row stays agent, "Phone tabs", with the first `CreatedAt`.
  - `TestCacheFolders_ConcurrentAddAndRemoveSerialise`: 20 goroutines add and remove distinct paths. The final set equals the adds minus the removes, and no error is `SQLITE_BUSY`.
  - `TestCacheFolders_AgentRemoveNeverTakesAnOwnersRow`: with an owner row for `.cache`, `RemoveCacheFolder(…, agentOnly=true)` returns false and the row stays.
  - Workbench delete cascades the rows.
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./internal/db -run 'Migration00235|WorktreeCleanup|CacheFolders'`. Expected: FAIL (undefined or no such table).
- [ ] **Step 3: Implement.** Write the migration (goose's default transaction), mirror `schema.sql`, and add the API above.
- [ ] **Step 4: Regenerate the goldens.** Run `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db`. Expected: PASS, including `TestAllTablesExist`.
- [ ] **Step 5:** Run `make lint-diff`, then commit with `feat(db): worktree cleanup settings storage (#2987)`.

### Task 2: Cache kinds, path checks and detection

**Depends on:** none

**Files:**
- Create: `internal/sessioncleanup/cachefolders.go`, `internal/sessioncleanup/cachefolders_test.go`

**Interfaces — Produces:**
```go
type CacheKind struct { Name, Label string; Markers []string; ByContent bool } // ByContent: DerivedData
func CacheKinds() []CacheKind                                   // the cacheKinds table, in display order
func cacheKindProven(dir, name string) (CacheKind, bool)         // sibling-marker / content proof for a folder named name in dir
func CleanCacheFolderPath(raw string) (string, *CacheFolderRefusal) // empty/absolute/outside/protected/already_detected
type CacheFolderRefusal struct { Code, Message string }         // codes and texts = spec §8.1
func CheckCacheFolderAdd(ctx context.Context, git GitRunner, folders []string, path string) *CacheFolderRefusal // + tracked/not_ignored/no_repository/check_failed
type DetectedKind struct { Name, Marker string }
func DetectCacheKinds(ctx context.Context, git GitRunner, folder string) ([]DetectedKind, error)
```

- [ ] **Step 1: Write the failing tests.**
  - `TestCacheFolderPath_RefusesAbsoluteDotDotAndEmpty`: `""` gives `empty`, `/tmp/x` gives `absolute`, and `a/../../b` gives `outside`. `.` is `empty`.
  - `TestCacheFolderPath_RefusesProtectedNames`: `.env.local`, `x/.git/y`, `.superpowers` and `.claude/z` each give `protected`, with the message naming the element.
  - `TestCacheFolderPath_CleansSpellings` (Review Focus): `./.cache/` becomes `.cache`, and `a//b` becomes `a/b`.
  - `TestCacheFolderAdd_RefusesTrackedOrUnignored`: on a temp git repo, a tracked `src/generated` gives `tracked`, with the message exactly "git tracks files in src/generated. Only folders git ignores can be caches." An unignored folder gives `not_ignored`. A path ignored in one folder and tracked in another gives `tracked`. `node_modules` gives `already_detected`.
  - `TestCacheFolderAdd_GitFailureRefusesAndWritesNothing`: a fake `GitRunner` error gives `check_failed`, and its message holds the error.
  - `TestDetectCacheKinds_FromTrackedMarkersAtAnyDepth`: tracked `apps/web/package.json` and `Package.swift` detect `node_modules` and `.build`. An ignored `vendor/x/package.json` detects nothing.
  - `TestDetectCacheKinds_NonGitFolderDetectsNothing`.
  - `TestDetectCacheKinds_NextAndMaven`: `next.config.mjs` detects `.next`, and `pom.xml` detects `target`. No kind is named `dist`.
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./internal/sessioncleanup -run 'CacheFolder|DetectCacheKinds'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Detection: `git ls-files -z -- ':(glob)**/<marker>'` per marker.
  - Ignore check: `git check-ignore -q -- <path>/` (exit 0 means ignored, exit 1 means not ignored, anything else is `check_failed`).
  - Tracked check: `git ls-files -z --cached -- ':(literal)<path>'`.
  - Every git call goes through `GitRunner`.
- [ ] **Step 4: Run** `go test ./internal/sessioncleanup -run 'CacheFolder|DetectCacheKinds|NoForce'`. Expected: PASS, and `TestProj18_NoForceNoFetchAnywhere` stays green.
- [ ] **Step 5:** Run `make lint-diff`, then commit with `feat(sessioncleanup): cache kinds and folder checks (#2987)`.

### Task 3: Engine — cache set in W10, the prune, idle and trash

**Depends on:** Task 1, Task 2

**Files:**
- Modify: `internal/sessioncleanup/deps.go` (`Store` gains a method), `store.go` (`DBStore` implements it), `plan.go` (builder field and fresh re-read), `ignored.go` (`cacheAt`), `builds.go` (`findBuilds`, `buildDirKind`, `holdsForeignGit`, `trashMarkerOf`, `isTrashLeftover`), `idle.go` (`activityNewest`), `helpers_test.go` and `folders_test.go` (the fakes)
- Test: `internal/sessioncleanup/cachefolders_engine_test.go`

**Interfaces:**
- Consumes: T1 `db.WorktreeCleanupSettings`; T2 `CacheKinds`, `cacheKindProven`.
- Produces:
```go
// Store
WorktreeCleanup(ctx context.Context, workbenchID int64) (db.WorktreeCleanupSettings, error)
type CacheSet struct { /* enabled kinds, added paths, off kinds */ }
func cacheSetOf(settings ...db.WorktreeCleanupSettings) CacheSet // one arg: that workbench; several: the union rule (Global Constraints)
func (b *builder) cacheSet(w worktree) CacheSet                  // T3: the request's workbench; T4 replaces its body with settingsOf(w)
```

- [ ] **Step 1: Write the failing tests** (temp repositories and fake `Store` settings; every `TestProj18_*` here is a new PROJ-18 guard):
  - `TestProj18_DetectedKindBesideItsMarkerIsACache`: ignored `node_modules` next to `package.json` at the root and at `apps/web/` lets W10 pass.
  - `TestProj18_KindWithoutItsMarkerKeepsTheWorktree`: `node_modules` with no `package.json` gives `ignored_files`.
  - `TestProj18_PruneDropsEveryDetectedKind`: a table over every new kind, `.next` and Maven `target` included. A kept worktree's folder ends in trash and is gone after `finishTrash`.
  - `TestProj18_DistIsNotACacheUnlessDeclared`: an ignored `dist` gives `ignored_files`. Once `dist` is an added row, it is pruned.
  - `TestProj18_SwitchedOffKindKeepsTheWorktreeAndItsFolder`.
  - `TestProj18_AddedFolderIsACacheOnlyAtItsPath`: `.derived-mobile` at the root is a cache, and `sub/.derived-mobile` is not.
  - `TestProj18_AddedFolderThroughASymlinkIsNotTouched`.
  - `TestProj18_AddedFolderGitTracksIsKept`.
  - `TestProj18_AddedFolderHoldingAPlanLedgerIsKept`: `.superpowers/` inside it keeps it.
  - `TestProj18_UndeclaredJunkFolderKeepsTheWorktreeUntilDeclared`.
  - `TestProj18_ListChangeIsSeenByTheNextRecheck`: the fake `Store` flips to `off` between plan and `mayPrune`, so the folder stays.
  - `TestProj18_ActivityInANewKindKeepsTheWorktreeBusy`: a fresh `target/` mtime makes a locked worktree not idle.
  - `TestProj18_InterruptedPruneOfANewKindIsFinishedLater`.
  - `TestProj18_TrashOfARemovedRowIsStillFinished`: it has cases for a removed added row and for a kind switched off (Review Focus).
  - `TestProj18_BuildInANewKindKeepsItsFolder`: a fake process with its cwd at the worktree root gives `process_running`, and `node_modules` stays.
  - `TestProj18_BuildStartedDuringThePruneOfANewKindStops`.
  - `TestProj18_SettingsReadFailureFailsTheExplicitApply`: the `Store` errors, an unnamed apply returns the error, and nothing is removed.
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./internal/sessioncleanup -run 'TestProj18_(DetectedKind|KindWithout|PruneDropsEvery|DistIs|SwitchedOff|AddedFolder|UndeclaredJunk|ListChange|ActivityInANew|InterruptedPruneOfANew|TrashOfARemoved|BuildInANew|BuildStartedDuringThePruneOfANew|SettingsReadFailureFails)'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - The builder reads `WorktreeCleanup` with its facts, and again in `a.fresh`.
  - `cacheAt`, `findBuilds` and `activityNewest` read `b.cacheSet(w)`. `regenerableCaches` stays for W9 only.
  - The trash marker body for added paths is kind `added`.
  - `holdsForeignGit` also reports the protected names inside an added folder.
  - The fakes in `helpers_test.go` and `folders_test.go` return `db.WorktreeCleanupSettings{Mode: db.CleanupRemoveMerged, ModeIsDefault: true}`.
- [ ] **Step 4: Run the guards.**
  - `go test ./internal/sessioncleanup`. Expected: PASS. This covers all existing `TestProj18_*` (P1, P5a, P28, P30 among them) unchanged.
  - `go test ./cmd -run 'Cleanup'`. Expected: PASS, so the cmd cleanup goldens hold.
  - Before editing anything, grep the existing fixtures for a new kind beside its marker. Any flip is reported to the controller, not edited.
- [ ] **Step 5:** Run `make lint-diff`, then commit with `feat(sessioncleanup): cache set drives W10, prune and idle (#2987)`.

### Task 4: Engine — the mode, `settingsOf`, `cleanup_setting`

**Depends on:** Task 3

**Files:**
- Modify: `internal/sessioncleanup/plan.go` (`Request.keepWorktrees`, `settingsOf`), `builds.go` (`mayPrune` refuses when the fresh `settingsOf(w)` mode is `leave` and the pass is automatic: the prune stops as `check_failed`, "the workbench's cleanup setting changed"), `auto.go` (`sessionPart` skips `leave` without saving a result, `autoApply` sets keep, `leftWork`), `repopass.go` (`passRepo.workbenchIDs []int64`, `passCandidates` drops `leave`, `passBatch` sets keep, `finishPending` only when all workbenches are `remove_merged`), `apply.go` (the removal re-check), `reasons.go` (the reason and `closeGroups`)
- Modify (compile only): `followups_test.go`, `pending_test.go` (`passRepo{…}` literals)
- Regenerate: `internal/sessioncleanup/testdata/reason_codes.json` (`-update`), `outcome_groups.json`
- Modify Swift: `WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionAutoCleanupOutcome.swift`, `SessionCleanupPresentation.swift`, `WatchtowerKit/Sources/WatchtowerKit/Workbench/CleanupReasonText.swift`
- Test: `internal/sessioncleanup/mode_test.go`

**Interfaces — Produces:**
```go
const ReasonCleanupSetting = "cleanup_setting"
func (b *builder) settingsOf(w worktree) (mode db.WorktreeCleanupMode, set CacheSet) // rule in Global Constraints; b.cacheSet(w) now returns settingsOf's set
```

- [ ] **Step 1: Write the failing tests:**
  - `TestProj18_CachesOnlyKeepsAMergedWorktreeAndDropsItsCaches`: the item reads keep / `cleanup_setting`, and `.build` is in trash.
  - `TestProj18_CachesOnlyKeepsAMergedBranch`.
  - `TestProj18_LeaveEverythingSkipsTheSessionPass`: no git removal, no prune, and no stored result, so the session is still due on the next run.
  - `TestProj18_LeaveEverythingSkipsTheRepositoryPass`.
  - `TestProj18_ExplicitDeleteIgnoresTheMode`, `TestProj18_ApplyCloseIgnoresTheMode`, `TestProj18_SweepIgnoresTheMode`: under `leave`, each still removes.
  - `TestProj18_OwnedWorktreeFollowsItsSessionsWorkbench`: workbench A is `leave` and B is `remove_merged`. A worktree owned by a B session goes.
  - `TestProj18_UnownedWorktreeTakesTheStrictestMode`.
  - `TestProj18_UnownedWorktreeUsesTheUnionOfLists`: an added path on A only is pruned in an unowned worktree, and a kind off on A only is still a cache.
  - `TestProj18_OwnersInTwoWorkbenchesTakeTheStrictest`.
  - `TestProj18_PendingBranchesWaitOutsideRemoveMerged`.
  - `TestProj18_ModeChangedMidApplyStopsTheNextStep`: the `Store` flips to `leave` before the second removal. The second item is `check_failed` with detail "the workbench's cleanup setting changed", and the rest are `not_attempted`.
  - `TestProj18_ModeChangedMidApplyStopsTheNextPrune`: in the session part, the fake `Store` flips to `leave` after the first `mayPrune`. The second cache folder stays outside trash and the prune reports `check_failed`. A flip to `caches_only` instead lets both prunes go.
  - `TestProj18_SettingsReadFailureRemovesNothing`.
  - `TestProj18_OwnerReadFailureUsesNoSettings`.
  - `TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass`: an owner ended 20 days ago, the mode was `leave` and then `remove_merged`, and the worktree is 72 h idle under `.claude/worktrees`. The repository pass removes it.
  - `TestLeftWork_CleanupSettingIsRetried`.
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./internal/sessioncleanup -run 'TestProj18_(CachesOnly|LeaveEverything|LeaveOver|ExplicitDelete|ApplyClose|SweepIgnores|OwnedWorktree|UnownedWorktree|OwnersInTwo|PendingBranchesWait|ModeChangedMidApply|SettingsReadFailureRemoves|OwnerReadFailure)|TestLeftWork_CleanupSetting'`. Expected: FAIL.
- [ ] **Step 3: Implement** to the spec §3.1 and §4.2. Add `cleanup_setting` to `closeGroups` and run `go test ./internal/sessioncleanup -run TestReasonCodesFixture -update`. Then hand-add the code to `outcome_groups.json` and give it the group `kept_on_purpose` in the Swift and Kit tables. Desktop words: "Kept by this workbench's cleanup setting".
- [ ] **Step 4: Run the guards.** Each must PASS.
  - `go test ./internal/sessioncleanup ./internal/daemon`
  - `go test ./cmd -run 'Cleanup'`
  - `make test-swift FILTER='SessionCloseOutcomeGroupsTests|SessionAutoCleanupOutcomeTests'`
  - `make kit-test FILTER=SessionCloseResultTests`
- [ ] **Step 5:** Run `make lint-diff` and `make lint-swift`, then commit with `feat(sessioncleanup): per-workbench cleanup mode (#2987)`.

### Task 5: CLI `workbench worktree-cleanup`

**Depends on:** Task 1, Task 2, Task 3

**Files:**
- Create: `cmd/workbench_worktree_cleanup.go`, `cmd/workbench_worktree_cleanup_test.go`, `cmd/testdata/worktree_cleanup.golden.json`
- Modify: nothing else. The command registers through `workbenchCmd.AddCommand`, like `cmd/workbench_methodology.go:83`.

**Interfaces — Produces:** a command, `watchtower workbench worktree-cleanup <id> [--json] [--mode remove-merged|caches-only|leave | --add P | --remove P | --off K | --on K | --disk]`. Its JSON shapes are exactly as in spec §4.3:
- `{workbench_id, mode, mode_is_default, folders[{path, source, label, marker, by_content, enabled, added_by, session, added_at, detected}], detect_errors[], refused}`
- `{worktrees, idle, cache_bytes, total_bytes, partial}`

Behaviour:
- At most one write flag per call.
- Writes run through `refuseUnderAgent("change the worktree cleanup")`.
- A refusal with `--json` exits 0 with `refused{code,message}`.
- A database or git error exits 1, with the error on stderr.

- [ ] **Step 1: Write the failing tests:**
  - `TestWorktreeCleanupCmd_JSONShapeForTheDesktop`: the golden, generated with `-update`.
  - `TestWorktreeCleanupCmd_AddRefusalTextIsTheEngines`: equals T2's `Message`.
  - `TestWorktreeCleanupCmd_OffRowShownWhenNotDetected`: `"detected": false`.
  - `TestWorktreeCleanupCmd_OwnerRemovesAnAgentsRow`.
  - `TestWorktreeCleanupCmd_WritesRefusedUnderAnAgent`: with the agent marker env set, each write flag exits non-zero and nothing changes.
  - `TestWorktreeCleanupCmd_FailedWriteExitsNonZeroAndChangesNothing`.
  - `TestWorktreeCleanupCmd_DetectionErrorIsNamed`.
  - `TestWorktreeCleanupCmd_DiskCountsWorktreesIdleAndCaches`: fake sizer and clock.
  - `TestWorktreeCleanupCmd_DiskOverBudgetIsPartial`: the budget is injected, never waited on.
  - `TestWorktreeCleanupCmd_DiskWithNoRepositoryIsZero` (Review Focus).
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./cmd -run 'WorktreeCleanupCmd'`. Expected: FAIL.
- [ ] **Step 3: Implement.** `--disk` uses `DiskSizer` and `findBuilds` with the workbench's set. It has a 60 s budget passed as a variable the test overrides, and it takes no lock.
- [ ] **Step 4: Run** `go test ./cmd -run 'WorktreeCleanupCmd|Cleanup'`. Expected: PASS.
- [ ] **Step 5:** Run `make lint-diff`, then commit with `feat(cmd): workbench worktree-cleanup verb (#2987)`.

### Task 6: MCP tool `set_cache_folder`

**Depends on:** Task 1, Task 2

**Files:**
- Create: `internal/tools/workbench_cache_folders.go`, `internal/tools/workbench_cache_folders_test.go`
- Modify: `internal/tools/workbench_names.go` (the name), `internal/tools/workbench_names_test.go` (count 26 to 27, with a comment line), `internal/tools/workbenches_test.go` (a smuggled-field row), `cmd/actions_registry_test.go` (`pinProjectSurface`: add it to `workbenchTools` and `projectOnly`)

**Interfaces — Produces:**
- Tool `set_cache_folder` with arguments `{action: "add"|"remove", path, reason}` (`decodeStrict`) and `Surfaces: sessionToolSurfaces`.
- Results: `{path, added_by, session, added_at, existing}` for an add, and `{removed}` for a remove.
- The session label is the title of `Binding.TerminalSessionID` at call time, or "an agent" with a NULL label when there is none.

- [ ] **Step 1: Write the failing tests:**
  - `TestSetCacheFolder_AddNamesTheSession`.
  - `TestSetCacheFolder_RetryReturnsTheStoredRow`: `existing: true`.
  - `TestSetCacheFolder_RefusalTextMatchesTheCLI`: equals the T2 constant.
  - `TestSetCacheFolder_HasNoModeArgument`: `{"mode":"leave"}` is refused by `decodeStrict`, and the schema has no `mode`.
  - `TestSetCacheFolder_CannotRemoveADetectedKind`: the text is "detected folders can only be switched off by the owner, in Project setup".
  - `TestSetCacheFolder_CannotOverrideAnOff`: `already_detected`.
  - `TestSetCacheFolder_CannotRemoveAnOwnersRow`: the text is "`<path>` was added by the owner; only the owner removes it, in Project setup".
  - `TestSetCacheFolder_RemovesAnotherAgentsRow`.
  - `TestSetCacheFolder_DeletedWorkbenchIsAnError`.
- [ ] **Step 2: Run them to make sure they fail.** Run `go test ./internal/tools -run 'SetCacheFolder'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Follow the shape of `record_decision` (`workbench_decisions.go`): Validate, then Scope, then Execute, with one `agent_actions` record per call.
- [ ] **Step 4: Run the guards.**
  - `go test ./internal/tools ./internal/mcp`. Expected: PASS, including `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` at 27.
  - `go test ./cmd -run 'Registry|Actions'`. Expected: PASS (`pinProjectSurface`).
  - The chat contract goldens (`go test ./internal/chat`) stay unchanged, because the tool is not on chat surfaces.
- [ ] **Step 5:** Run `make lint-diff`, then commit with `feat(tools): set_cache_folder for workbench agents (#2987)`.

### Task 7: Desktop — the Worktrees section

**Depends on:** Task 5

**Files:**
- Modify: `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+PageScreen.swift` (`ProjectSetupSection.worktrees` between `.board` and `.watchman`), `WatchtowerDesktop/Sources/Views/Workbench/ProjectSetupScreen.swift` (stack the new section), `WatchtowerDesktop/Sources/Services/WorkbenchCLI.swift`
- Create: `WatchtowerDesktop/Sources/Views/Workbench/ProjectSetupWorktreesSection.swift`, `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+WorktreeCleanup.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Models/WorktreeCleanupSettings.swift` (Decodable for the T5 JSON), `WatchtowerDesktop/Tests/WorktreeCleanupSettingsTests.swift`, `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+WorktreeCleanup.swift` (fixtures on `acme`: detected and added rows, an empty list, and an off row not detected now)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift` (register the three shots, per `docs/design/desktop-style-guide.md` "See your screen")
- Modify test: `WatchtowerDesktop/Tests/ProjectSetupScreenTests.swift` (rename `testTheThreeSectionsInOrder` to `testTheFourSectionsInOrder`, asserting `[.workflow, .board, .worktrees, .watchman]`)

**Interfaces:**
- Consumes: the T5 JSON and flags.
- Produces:
  - `WorkbenchCLI.worktreeCleanup(projectID:) async throws -> WorktreeCleanupSettings`
  - `setWorktreeCleanup(projectID:change: WorktreeCleanupChange) async throws -> WorktreeCleanupSettings`, with `enum WorktreeCleanupChange { mode(String), add(String), remove(String), off(String), on(String) }`
  - `worktreeDisk(projectID:) async throws -> WorktreeDisk`
  - The VM maps `worktreeCleanup`, `worktreeCleanupErrors`, `worktreeDisk`, keyed by projectID.

- [ ] **Step 1: Write the failing tests** (a fake CLI runner; no real process):
  - `testTheFourSectionsInOrder`.
  - `testCleanUpButtonOpensTheCleanupScreen`: calls `openCleanupScreen(projectID:)`.
  - `testAddRefusalShowsTheGoText`: the typed text is kept.
  - `testDetectedRowHasNoRemoveButton`.
  - `testAddedRowReadsWhoAndWhen`: "Added by an agent · session “Phone tabs” · Dec 12" and "Added by you · …".
  - `testFailedWriteShowsTheErrorAndKeepsTheStoredRows`.
  - `testReopenShowsTheStoredState`.
  - `testDiskLineShowsPartial`: "≥".
  - `testDiskLineLoadsLazilyAndShowsPartial`: loaded after settings, cancelled on leave.
  - `testEmptyListShowsTheMockupText`: with no rows, the text is exactly "No cache folders found in this project's files. Add one if your build leaves one."
  - `testOffRowNotDetectedReadsNotDetectedNow`: an off row with `detected: false` shows "not detected now".
  - The three mode captions equal the Global Constraints strings.
- [ ] **Step 2: Run them to make sure they fail.** Run `make test-swift FILTER='ProjectSetupScreenTests|WorktreeCleanupSettingsTests'`. Expected: FAIL.
- [ ] **Step 3: Implement** from the DesignKit `SettingsSection`/`SettingRow`, following the approved mockup (`docs/design/mockups/worktree-cleanup/`) with the §8.2 captions. Writes are not optimistic: the state is replaced by the returned JSON.
- [ ] **Step 4: Run** `make test-swift FILTER='ProjectSetupScreenTests|WorktreeCleanupSettingsTests'`, then `make lint-swift`. Expected: PASS. Then run `make desktop-shots DESKTOP_SHOTS=<scratch dir>`, open the light and dark PNGs of the three shots, and compare them with the mockup.
- [ ] **Step 5:** Commit with `feat(desktop): Worktrees section in Project setup (#2987)`.

### Task 8: Docs, guide and the PROJ-18 amendment

**Depends on:** Task 3, Task 4, Task 5, Task 6, Task 7

**Files:**
- Modify: `docs/features/workbench.md` (the bullet from spec §10), `docs/features/README.md` (the summary line), `docs/guide/features/workbench/worktrees-and-cleanup.md`, `docs/inventory/workbench.md` (append the spec §11 amendment text verbatim, dated with the merge day, after the 2026-12-12 amendment, and list the new `TestProj18_*` names), `docs/inventory/README.md` (the Workbench row's PROJ-18 files: `cmd/workbench_worktree_cleanup.go`, `internal/db/worktree_cleanup.go`, `internal/db/migrations/00235_worktree_cleanup.sql`, `internal/sessioncleanup/cachefolders.go`, `internal/tools/workbench_cache_folders.go`)
- Create if the 8192-byte cap needs it: `docs/guide/features/workbench/worktree-cleanup-settings.md`, linked from the existing page. The existing page is 10395 bytes with cards.

- [ ] **Step 1:** Write the guide section "Choose how a workbench cleans up" (modes, cache folders, why a folder is refused, the disk line), following `docs/guide/WRITING.md`.
- [ ] **Step 2:** Run `go test ./docs/guide`. Expected: PASS (size cap and links).
- [ ] **Step 3:** Write the feature note, the README summary, and the inventory amendment and README row.
- [ ] **Step 4:** Run `go test ./docs/guide`. Expected: PASS. Grep that every `TestProj18_*` named in the amendment exists: `grep -rn "func TestProj18_<name>" internal cmd`.
- [ ] **Step 5:** Commit with `docs(workbench): worktree cleanup settings (#2987)`.

---

## Gate (run once, by the controller, before the merge)

- `make test`
- `make test-swift` (includes the Kit)
- `make lint-all` (includes `make gen-interface-check`; no tower API changes are expected)
- `scripts/leak-check.sh`

Any failure blocks the merge. Run each command once, in the background, and fix the cause before running it again.
