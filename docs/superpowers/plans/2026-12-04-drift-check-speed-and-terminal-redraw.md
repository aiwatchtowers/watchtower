# Drift check speed (#2553) and terminal redraw (#2554) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the board drift check costs ~1 s warm with the same findings as today, and a session's Metal terminal draws when opened without a scroll.

**Architecture:** Part A adds per-run memo fixes and a persistent per-repository verdict cache (`Options.CacheDir`, off when empty) to `internal/workbenchcheck`, wired by the CLI's three entry points. Part B stops sizing the terminal from an empty container and keeps an owed Metal frame that is paid on the first moment the view can draw.

**Tech Stack:** Go 1.26 (`internal/workbenchcheck`, `internal/gitbin`, `cmd`), Swift/AppKit + SwiftTerm 1.20 (`WatchtowerDesktop`).

**Spec:** `docs/superpowers/specs/2026-12-04-drift-check-speed-and-terminal-redraw-design.md` (approved, ask #2106)

## Global Constraints

- Invariant: a check run with the cache reports exactly what a run without it reports (spec Part A "The invariant").
- Squash window stays the newest 200 commits of `<fork>..<base>`; cherry runs only while behind ≤ 200.
- Cache file: `<CacheDir>/<first 16 hex of sha256(git common dir)>.json`; CLI `CacheDir` = `<cfg.WorkspaceDir()>/cache/drift`.
- Only git subcommands allowed: today's whitelist (`TestProj07_ReadsNothingButGit`) plus `merge-base --is-ancestor`; the cache is the check's only file write.
- Writes: temp file in the same directory + rename; merge over a fresh read just before the rename; no lock.
- Pruning: drop an entry only if its ref was asked for and not returned, or unused 30 days; delete other files in the dir untouched 30 days.
- Unwritable cache: findings unchanged; `workbench check` note `drift cache not saved: <reason>; every check runs in full`; hooks print nothing extra.
- No wall-clock waits in tests (memory "tests: no real time"); git test repos keep `gittest.DisableBackgroundGit()` (package TestMain already does).
- Repo files in English; no live-install data.

## Review Focus

- A case-insensitive repository (`core.ignorecase`): the narrow `for-each-ref` must still find a board branch written in another case (`hasFoldedKey` today) — Task 1 test.
- A board where the same branch is on a closed target only (hooks' `OpenOnly`): the Desktop's next run stays warm — Task 2 test `TestDriftCache_OpenOnlyKeepsClosedEntries`.
- A fresh workspace with no `cache/` directory: the first write creates it — Task 3 test.
- A Metal terminal that is opened while the app is hidden, then the app is unhidden — Task 4 test.
- Switching back and forth between two sessions quickly (container sized, then emptied by SwiftUI): no frame set to zero — Task 4 test.

---

### Task 1: Per-run savings — filter-guard memo and narrow ref read

**Depends on:** none

**Files:**
- Modify: `internal/gitbin/run.go` (`readArgsPinned`, `filterOverrides` callers)
- Modify: `internal/workbenchcheck/git.go` (`branchRefs`, `gitState`)
- Test: `internal/gitbin/*_test.go`, `internal/workbenchcheck/check_test.go`

**Interfaces:**
- Produces: `gitState.branchRefs(ctx)` reads only the board's branch names; `gitState` gains `wanted []string` (board branch names, set by `Check` before the walk). Later tasks rely on `refs` containing every asked ref that exists (a `for-each-ref` pattern also matches nested refs such as `<b>/x`, which may come back too and are harmless), plus the set of asked names (`g.asked`) for pruning: entries are stored under the ref name `for-each-ref` returned, and an entry is pruned only when its ref matches an asked name case-insensitively (the same rule as `--ignore-case`) and this run's `for-each-ref` did not return it.

- [ ] **Step 1: tests.** `TestFilterGuardReadOncePerRun` — a recording runner over a repo with three unmerged branches on the squash path sees `config --get-regexp` once per folder per run (today once per `diff`). `TestNarrowRefReadAsksBoardBranches` — the `for-each-ref` call carries `--ignore-case` and, as patterns, only `refs/heads/<b>` and `refs/remotes/origin/<b>` for each board branch; findings equal today's on the existing fixture. `TestNarrowRefReadOldGit` — a runner that refuses the `%(ahead-behind` atom (git < 2.41): the fallback read and `markMerged`'s `--merged` listings use the same narrowed patterns, and findings equal today's. `TestNarrowRefReadCaseFolded` — a board branch `Feature/X` whose ref is `feature/x` gets the same verdict as today, with no `config` read added. `TestNoBranchesNoRefRead` — a board without branches runs no `for-each-ref`.
- [ ] **Step 2:** run `go test ./internal/gitbin ./internal/workbenchcheck -run 'FilterGuard|NarrowRef|NoBranchesNoRefRead'` → fail.
- [ ] **Step 3:** memoise the filter-override read per (bin, dir, gitDir) for the life of one `gitState` (pass a memo through, or a `gitbin` reader value the check holds) — never a package-global cache. Narrow `branchRefs` — its main read, the pre-2.41 fallback read and `markMerged`'s listings — to the wanted names, always with `--ignore-case` so a ref in another case comes back and today's folded lookup (`hasFoldedKey`) still finds it; when the narrow read fails, read all refs as today.
- [ ] **Step 4:** `go test ./internal/gitbin ./internal/workbenchcheck` → pass (all existing guards unchanged).
- [ ] **Step 5:** commit `perf(workbenchcheck): one filter-guard read per run, ref read narrowed to the board's branches (#2553)`.

### Task 2: Verdict cache in `internal/workbenchcheck`

**Depends on:** Task 1

**Files:**
- Create: `internal/workbenchcheck/cache.go`, `internal/workbenchcheck/cache_test.go`
- Modify: `internal/workbenchcheck/check.go` (`Options.CacheDir`, load/save around the walk, notes), `internal/workbenchcheck/git.go` (`mergedInto`, `cherryMerged`, `squashMerged`, `reflogOf` consult/fill the cache)

**Interfaces:**
- Consumes: Task 1's `g.asked` and narrowed `refs`.
- Produces: `Options.CacheDir string`; `Report.Notes` may carry `drift cache not saved: <reason>; every check runs in full` (added only when `CacheDir` != "" and the save failed). Task 3 sets `CacheDir`.

The cache follows spec Part A "A1" steps 1–5 exactly: entry keyed by (ref, tip sha) holding per base the fork sha, the ahead count, the squash diff patch id, the unmatched cherry patch ids, the squash-matching commit; the reflog result with the reflog file's size+mtime (`<common dir>/logs/<ref>`); `lastUsed`; per base `checked`; `version`. Merged-by-containment is never cached.

- [ ] **Step 1: tests** (each from the spec's failure table, on real git fixture repos built in the test, no sleeps; mtime changes via `os.Chtimes`): `TestDriftCache_WarmEqualsCold` (every branch kind — merge commit, fast-forward, rebase, squash, partly merged so the fork moves, open, fresh, deleted — after each base move, warm report == empty-cache report), `TestDriftCache_TipMovedRecomputes`, `TestDriftCache_ForkMovedRecomputes`, `TestDriftCache_BaseRewrittenDropsEntries`, `TestDriftCache_NewSquashFoundWarm`, `TestDriftCache_SquashWindowSameAsCold`, `TestDriftCache_BigBaseJumpFullPath`, `TestDriftCache_RebaseMergeFoundWarm`, `TestDriftCache_MergeCommitFoundWarm`, `TestDriftCache_ReflogChangeRereads`, `TestDriftCache_DeletedBranchPruned`, `TestDriftCache_OpenOnlyKeepsClosedEntries`, `TestDriftCache_CaseFoldedBranchKept` (board branch `Feature/X`, ref `feature/x`: the entry survives the run and the second run is warm), `TestDriftCache_CorruptFileIgnored`, `TestDriftCache_VersionMismatchDiscards`, `TestDriftCache_UnwritableDirStillReports` (note present, findings equal), `TestDriftCache_WriteIsAtomic` (a leftover temp file and a failed rename leave the old file readable), `TestDriftCache_DeadlineStoresFinishedOnly`, `TestDriftCache_ConcurrentWritersMerge` (two saves from different runs: the result holds both runs' entries for different refs), `TestDriftCache_StaleFilesPruned` (a 31-day-old file in the dir is deleted, a 29-day-old kept), `TestDriftCache_WarmRunGitCalls` (warm run, nothing moved: no per-branch git command runs — the number of git processes is the same for a board of 3 branches and of 30), and `TestProj07_ReadsNothingButGit_WithCache` (same whitelist + `merge-base --is-ancestor`; the only files written are inside `CacheDir`).
- [ ] **Step 2:** `go test ./internal/workbenchcheck -run 'DriftCache|WithCache'` → fail.
- [ ] **Step 3:** implement `cache.go` (load, lookup, store, merge-and-save, prune) and wire the git paths. `version` constant starts at 1.
- [ ] **Step 4:** `go test ./internal/workbenchcheck` → pass; `go test -race ./internal/workbenchcheck -run DriftCache` once at the end.
- [ ] **Step 5:** commit `perf(workbenchcheck): verdict cache across runs, same findings as a cold run (#2553)`.

### Task 3: CLI wiring, inventory and docs

**Depends on:** Task 2

**Files:**
- Modify: `cmd/workbench_check.go` (`runWorkbenchCheck` :119, `stopHookDrift` :602), `cmd/workbench_brief.go:219` — pass `CacheDir: filepath.Join(cfg.WorkspaceDir(), "cache", "drift")`.
- Modify: `docs/inventory/workbench.md` PROJ-07 (spec's amended text), `docs/features/workbench.md` (one paragraph: the cache, its file, the invariant), `docs/features/README.md` summary line if it names the check's contract.
- Test: `cmd/workbench_check_test.go`, `cmd/workbench_brief_test.go`

**Interfaces:**
- Consumes: `Options.CacheDir`, the note text from Task 2.

- [ ] **Step 1: tests.** `TestWorkbenchCheck_WritesCacheUnderWorkspace` — a CLI run on a test workspace without `cache/` creates `<ws>/cache/drift/<hash>.json`; a second run's report equals the first. `TestStopHook_CacheWriteFailureSilent` — cache dir made a file (unwritable): Stop hook stdout/stderr identical to a run with a working cache. `TestWorkbenchCheck_CacheFailureNote` — `--json` shows the note.
- [ ] **Step 2:** `go test ./cmd -run 'WorkbenchCheck_|StopHook_Cache|ProjectBrief'` → fail.
- [ ] **Step 3:** wire the three call sites; update inventory and docs (English, no live data).
- [ ] **Step 4:** `go test ./cmd -run 'Workbench|Brief|StopHook|Codex'` and `go test ./internal/workbenchcheck` → pass; `make lint-diff` clean.
- [ ] **Step 5:** commit `feat(workbench): drift check keeps its verdict cache in the workspace (#2553)`.

### Task 4: Terminal owed Metal frame (#2554)

**Depends on:** none (parallel lane)

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/WorkbenchSessionView.swift` (`TerminalHostAttachment.attach` :434, `TerminalContainerView.resizeSubviews` :590)
- Modify: `WatchtowerDesktop/Sources/Services/PalettedTerminalView+Metal.swift` (owed frame, triggers), `WatchtowerDesktop/Sources/Services/TerminalCenter.swift` only if a stored property must live on `PalettedTerminalView` (:1435)
- Test: `WatchtowerDesktop/Tests/TerminalMetalTests.swift`, `WatchtowerDesktop/Tests/TerminalHostAttachmentTests.swift`

**Interfaces:**
- Produces: `PalettedTerminalView.metalFrameOwed: Bool` (internal), `func requestMetalFrame()` — the one entry every redraw request goes through (`syncFocusWithWindow` uses it); pays at once when in a window with non-empty bounds, else sets owed. Paying calls `Self.redrawMetal` on each `MTKView` subview now and once more on the next main-queue turn.

- [ ] **Step 1: tests** (use the `redrawMetal` seam and `drainMainQueue()`, no waits; record the MTKView bounds at each redraw): `testRedrawAfterEmptyToSizedFrame`, `testReplayedTextDrawsOnceLaidOut` (feed before any window → zero container in a window → container resized), `testRedrawWhileEmptyIsOwedNotDropped`, `testOwedFrameClearedAfterPaying`, `testUnhideAndBackingChangeRedraw` (post `NSApplication.didUnhideNotification`; call `viewDidChangeBackingProperties()`), `testQuickSwitchNeverZeroesFrame` (container sized, attach, container emptied and resized) and in `TerminalHostAttachmentTests` `testAttachToEmptyContainerKeepsFrame`. The first two must fail before Step 3 — record that in the report.
- [ ] **Step 2:** `make test-swift FILTER='TerminalMetalTests|TerminalHostAttachmentTests'` → the new ones fail.
- [ ] **Step 3:** `attach` skips the frame when `container.bounds` is empty; `resizeSubviews` sets it. Owed frame per spec B2/B3; triggers: `setFrameSize` (empty → non-empty), `viewDidMoveToWindow`, `viewDidUnhide`, `viewDidChangeBackingProperties`, `NSApplication.didUnhideNotification` (observer added/removed with the window observers). Core Graphics path untouched.
- [ ] **Step 4:** `make test-swift FILTER='TerminalMetalTests|TerminalHostAttachmentTests|HostedTerminalSessionTests'` → pass; `make lint-swift` clean (lint-diff does not cover Swift).
- [ ] **Step 5:** commit `fix(desktop): terminal draws on open — no zero frame, owed Metal frame paid when it can draw (#2554)`.
