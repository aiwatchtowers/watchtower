# Board drift check speed (#2553) and terminal redraw (#2554)

Two independent fixes found during #2544, shipped together on one umbrella
branch (`fix/drift-terminal`). Part A makes the board ↔ git drift check cheap
enough to finish inside the session brief's budget and to stop the Board pane
from running it back to back. Part B makes a workbench session's terminal draw
its content when it is opened or switched to, without the owner scrolling.

## Decisions

- Do both findings in this session — conversation ("давай их тоже сделаем", 2026-12-04).
- Part A keeps every finding the check reports today; only the cost changes — conversation (the target's intent: "make it fast or cacheable").
- Part A writes a verdict cache file (amends PROJ-07's "never writes") — proposed here, needs the owner's approval in this review.
- Part B fixes the redraw gaps the code shows; no switch to Core Graphics and no feature flag — proposed here.

## Part A — drift check speed (#2553)

### What is slow (measured 2026-12-04, installed 0.29.12, workbench 1, git trace2)

- A full `workbench check --json --no-network` (what the Desktop runs): 45 s,
  316 git processes. The owner's 244 s / 1051 calls was a loaded machine.
- Git's own runtime is 19 s of it; ~28 s is the ~88 ms gap between one git
  process exiting and the next starting (process spawn), at 10 % CPU. So the
  cost is the number of processes, not the git work.
- 52 unmerged branches take the squash path: `merge-base`, `diff -U0`, a
  filter-guard `config --get-regexp` (`gitbin.readArgsPinned`), `patch-id`,
  `rev-list --max-count=200`, plus a shared `log -p` — 5–6 processes each.
  42 of them are > 200 commits behind, so `cherry` is skipped but the squash
  path still runs.
- The one `for-each-ref` with `%(ahead-behind)` over all 1337 refs takes
  1.4 s — a third of the brief's 4 s budget.
- Nothing survives between runs; the Desktop's 30 s poll (`driftMinInterval`)
  is shorter than a run, so the check runs continuously while the Board pane
  is open.

### Design

**A1. Verdict cache.** `workbenchcheck.Options` gains `CacheDir string`
(empty = no cache: every existing test and caller keeps today's behaviour).
The CLI (`workbench check`, the Stop hook, the brief) passes
`<workspace>/cache/drift`. The cache is one JSON file per repository,
`<CacheDir>/<first 16 hex of sha256(git common dir)>.json`, so every worktree
of one repository shares it. It holds:

- `version` — the algorithm version; a different one discards the file.
- per base (`origin/main`, `main`): `checked` — the base sha the entries were
  last brought up to.
- per branch ref (`refs/heads/x`, `refs/remotes/origin/x`): its tip sha, the
  verdict per base (merged / not merged / unknown never stored), the ahead
  count, the local reflog result (`tipHere`, `ownCommit`), the fork sha, the
  patch id of the branch's whole diff and the patch ids of its own commits.

A run loads the file once, then per branch:

1. Tip sha equal to the entry's and the base's `checked` sha equal to the
   current base tip → the stored verdict is used, no git call.
2. Tip equal, base moved forward (`checked` is an ancestor of the new base
   tip — read from the first-parent map the check already loads, else one
   `merge-base --is-ancestor`) → a stored "merged" stays merged; a stored
   "not merged" is re-decided only from the commits the base gained:
   ahead/behind still comes from `for-each-ref` (a fast-forward or merge
   commit shows as ahead = 0 and goes through today's `containedVerdict`), and
   the squash/rebase test compares the stored patch ids with the patch ids of
   `checked..tip` — one `log -p` batch shared by every branch.
3. Anything else (no entry, tip moved, base rewritten, version changed) →
   today's full path, and its result is stored.

The squash window: today a squash counts only within the newest 200 commits
since the fork. With the cache, a branch already checked keeps being compared
against every new base commit, so a squash older than 200 commits that the
first run could not see is still never found, and a new one is always found.
For a branch checked for the first time the 200 window stays.

**A2. Narrow ref read.** `for-each-ref` reads only the board's branch names
(`refs/heads/<b>`, `refs/remotes/origin/<b>` patterns) instead of every ref.
A board with no branches runs none.

**A3. One filter-guard read per run.** `filterOverrides` (the `config
--get-regexp` behind `readArgsPinned`) is read once per folder per run, not
once per `diff`.

**A4. Deadlines.** Only verdicts completed before the deadline are stored
(the existing `ctx.Err()` rule for `tips`). A brief cut short still saves what
it finished, so the next start goes further; the Desktop's poll warms the
cache for the hooks.

Expected: warm run ~4–6 git processes, ~1 s for the whole board; the brief
checks the whole open board inside 4 s.

### Writers and races

Writers of the cache file: `workbench check` (CLI and Desktop poll), the Stop
hook, the brief hook, and every other `Repository` user that passes a
`CacheDir` (`sessioncleanup/unlock.go`, `sessionreport/refresh.go` keep no
cache in v1 — they pass none). Each entry is a pure function of its key
(branch, tip, base sha, version), so any writer's entry is correct. A write
re-reads the file, merges its entries over it (newer `checked` wins per base;
per branch, the entry whose key matches the current tip wins), writes a temp
file in the same directory and renames it. Two writers racing: the last
rename wins; the loser's entries are recomputed next run. No lock, because a
lost entry costs one recompute and never a wrong verdict.

### Failure modes

| Case | Handling | Test |
|---|---|---|
| Branch force-pushed or rebased | tip differs → full path | `TestDriftCache_TipMovedRecomputes` |
| Default branch rewritten (force-push of main) | `checked` not an ancestor → that base's entries dropped, full path | `TestDriftCache_BaseRewrittenDropsEntries` |
| New squash merge lands on main | step 2 matches the stored diff patch id → `merged_but_open` | `TestDriftCache_NewSquashFoundWarm` |
| New merge commit / fast-forward | ahead = 0 from `for-each-ref` → `containedVerdict` as today | `TestDriftCache_MergeCommitFoundWarm` |
| Branch deleted | not in `for-each-ref` → `branch_missing` as today; entry pruned on write | `TestDriftCache_DeletedBranchPruned` |
| Corrupt, truncated or unreadable file | ignored, cold run, rewritten | `TestDriftCache_CorruptFileIgnored` |
| Version bump | file discarded | `TestDriftCache_VersionMismatchDiscards` |
| Cache dir not writable | the run's findings are unchanged and the failed write is ignored (no note, no stderr line in the hooks); every run is cold, as today | `TestDriftCache_UnwritableDirStillReports` |
| Process killed mid-write | temp file never renamed; old file intact | covered by temp+rename; `TestDriftCache_WriteIsAtomic` |
| Deadline mid-run | only finished verdicts stored; `incomplete` as today | `TestDriftCache_DeadlineStoresFinishedOnly` |
| Two writers | last rename wins, both results valid | `TestDriftCache_ConcurrentWritersMerge` |
| Warm and cold give the same report | property test over the fixture repo's branch kinds | `TestDriftCache_WarmEqualsCold` |

### Guards (PROJ-07, `docs/inventory/workbench.md:685`)

Amended text (owner approval in this review): "…never writes — no DB row, no
ref, no object; its only write is its own verdict cache under
`<workspace>/cache/drift` (2026-12-04, #2553)…" and the squash bullet gains
"(newest 200 on a branch's first check; a cached branch is compared with every
commit the default branch gains after it)".

Guard tests (none is weakened; the cache is off unless `CacheDir` is set):

- `internal/workbenchcheck/check_test.go` `TestProj07_ReadsNothingButGit`
  (:378): passes unchanged (no `CacheDir`); a twin with `CacheDir` set asserts
  the same git whitelist plus `merge-base --is-ancestor`, and that the only
  file written is inside `CacheDir`.
- `check_test.go` :166, :235, :255, :276, :305, :486, :500, :519, :710, :796,
  :851, :915 and `base_test.go`: unchanged, no cache — pass.
- `cmd/workbench_check_test.go` :92, :123, :141, :209, :248, :274, :299,
  :340; `cmd/workbench_brief_test.go:286`;
  `cmd/workbench_codex_hooks_test.go:647`: the CLI now passes a `CacheDir`
  under the test workspace; findings are unchanged, so they pass. Any that
  counts git calls gets the cache dir cleared per run.
- Desktop: `WorkbenchesViewModelDriftTests`, `Tests/Core/WorkbenchDriftReportTests`,
  `WorkbenchCLITests.testMissingStopHookNeedsRepair` — JSON shape unchanged, untouched.

## Part B — terminal redraw (#2554)

### What the code shows (read, not reproduced)

The owner opens a session and the terminal pane stays blank until a scroll.
The terminal is SwiftTerm 1.20's Metal renderer: its `MTKView` is paused
with `enableSetNeedsDisplay`, so a frame draws only when something calls
`setNeedsDisplay` with a non-empty rect while the view is in a visible window
with a non-zero size.

- Every session open or switch builds a new `TerminalHost` (`.id(id)` in
  `WorkspacePaneView.swift:149`; `.running`/`.exited` are separate hosts).
  `TerminalHostAttachment.attach` (`WorkbenchSessionView.swift:434`) sets
  `terminal.frame = contentFrame(in: container.bounds)` while the new
  container is still 0×0, so the terminal and its `MTKView` shrink to empty.
- In that state every redraw request is lost: SwiftTerm's own
  `viewDidMoveToWindow` request, our `syncFocusWithWindow` →
  `redrawMetal` (`setNeedsDisplay(bounds)` with empty bounds is a no-op), and
  a draw at zero size gets no drawable and SwiftTerm schedules no retry
  (`MetalRendererRecovery.swift:381`, not eligible).
- Recovery then hangs on SwiftTerm's `setFrameSize` request when the
  container is laid out. A stopped session's text was replayed before the
  view had a size, so no further output arrives to trigger a frame; the layer
  keeps its blank or stale contents until a scroll.
- Not covered at all: app unhide (`NSApplication.didUnhideNotification`) and
  a backing-scale change (`viewDidChangeBackingProperties`).

### Design

**B1. Never size the terminal from an empty container.** `attach` sets the
frame only when `container.bounds` is non-empty; `TerminalContainerView.resizeSubviews`
sets it once the container has a size.

**B2. An owed frame.** `PalettedTerminalView` keeps `metalFrameOwed`. A redraw
request (`syncFocusWithWindow`, window key/occlusion, the new triggers below)
made while the view has no window or empty bounds sets it instead of being
dropped. It is paid — `redrawMetal` on every Metal subview, then once more on
the next main-queue turn to cover SwiftUI's layout order — when the view is in
a window with non-empty bounds: from `setFrameSize` (empty → non-empty),
`viewDidMoveToWindow`, `viewDidUnhide`, `viewDidChangeBackingProperties` and
`NSApplication.didUnhideNotification`. Paying clears it.

**B3.** Any size change from empty to non-empty under Metal asks for a frame
even with nothing owed (the replay case).

Core Graphics fallback: unaffected (it draws through `draw(_:)` on resize).

### Failure modes and tests (no wall-clock waits; `redrawMetal` seam and `drainMainQueue()`)

| Case | Test |
|---|---|
| Metal terminal in a window: frame 0×0 → 400×300 | `testRedrawAfterEmptyToSizedFrame` — ≥1 redraw recorded with non-empty bounds |
| Output fed before any window, then attached to a 0×0 container, then laid out | `testReplayedTextDrawsOnceLaidOut` |
| Focus sync while empty | `testRedrawWhileEmptyIsOwedNotDropped` — owed, then paid on first size |
| App unhide / backing change | `testUnhideAndBackingChangeRedraw` |
| Attach to a zero-bounds container | `TerminalHostAttachmentTests.testAttachToEmptyContainerKeepsFrame` |
| Owed frame never paid twice for one request | `testOwedFrameClearedAfterPaying` |

The first two tests fail on today's code: that pins the gap the owner saw.
Existing `TerminalMetalTests` (:47, :56, :76, :95, :106, :119, :150, :166,
:194, :210), `TerminalHostAttachmentTests` and `HostedTerminalSessionTests`
must pass unchanged. No inventory entry covers drawing (`PalettedTerminalView+Metal.swift`
and `TerminalCenter.swift` are not in `docs/inventory/README.md`; PROJ's
`Views/Workbench/` mapping covers `WorkbenchSessionView.swift` but no PROJ
guard is about drawing).

## Out of scope

- The ~88 ms per git process spawn on this Mac (system, not ours).
- A cache for `sessioncleanup` / `sessionreport` drift reads.
- A Desktop setting to turn Metal off.
