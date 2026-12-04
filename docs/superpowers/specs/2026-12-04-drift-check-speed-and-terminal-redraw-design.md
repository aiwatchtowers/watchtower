# Board drift check speed (#2553) and terminal redraw (#2554)

Two independent fixes found during #2544, shipped together on one umbrella
branch (`fix/drift-terminal`). Part A makes the board ↔ git drift check cheap
enough to finish inside the session brief's budget and to stop the Board pane
from running it back to back. Part B makes a workbench session's terminal draw
its content when it is opened or switched to, without the owner scrolling.

## Decisions

- Do both findings in this session — conversation ("давай их тоже сделаем", 2026-12-04).
- Part A makes the check fast or cacheable — target #2553's intent.
- Part A reports exactly the findings a run without the cache reports (the squash window stays the newest 200, the cherry limit stays behind ≤ 200); only the cost changes — approved, ask #2106.
- Part A writes a verdict cache file (amends PROJ-07's "never writes") — approved, ask #2106.
- Part B fixes the redraw gaps the code shows; no switch to Core Graphics and no feature flag — approved, ask #2106.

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
- per base (`origin/main`, `main`): `checked` — the base tip sha the entries
  were last brought up to.
- per branch ref (`refs/heads/x`, `refs/remotes/origin/x`), keyed by
  (ref, tip sha): per base the fork sha and the ahead count it was computed
  with; the entry's last-used time; the patch id of the branch's whole
  diff (squash test); the patch ids of the branch's own commits not yet found
  on the base (cherry test); the squash-matching base commit when one was
  found; and for a local branch the reflog result (`tipHere`, `ownCommit`)
  together with the reflog file's identity — size and mtime of
  `<common dir>/logs/<ref>` (one `stat`, no git process; "absent" when the
  file does not exist).

The invariant: **a run with the cache reports exactly what a run without it
reports.** Merged-by-containment (merge commit, fast-forward) is never cached:
`for-each-ref`'s ahead/behind decides it every run, as today. Per branch and
base:

1. No entry, tip moved, the ahead count from this run's `for-each-ref`
   differs from the stored one (with the tip fixed, the fork moves only when
   the base gained some of the branch's commits, and that lowers ahead — the
   cold run would diff from the new fork), base rewritten (`checked` is not an ancestor of the
   base tip — read from the first-parent map the check already loads, else
   one `merge-base --is-ancestor`), or version changed → today's full path;
   its results are stored.
2. Reflog result: reused only while the reflog file's size and mtime equal
   the stored ones; otherwise one `reflog show` as today. A `stat` error other
   than "does not exist" → no reuse.
3. Cherry (rebase merge) — today it runs only while behind ≤ 200: the stored
   unmatched patch ids are compared with the patch ids of the commits the
   base gained (`<checked>..<base tip>`); matches are removed; empty → merged.
   When behind > 200 the cherry test is skipped, exactly as today.
4. Squash — today a match counts only among the newest 200 commits of
   `<fork>..<base>` (`rev-list --max-count=200`):
   - stored "no match": the old window had none, so only the commits the base
     gained can match. If it gained fewer than 200, their patch ids are
     compared with the stored diff patch id; if 200 or more, today's full
     squash path runs.
   - stored match at commit M: it still counts only while M is among the
     newest 200 of `<fork>..<base tip>` — one `rev-list --count
     M..<base tip>` (< 200 keeps it); otherwise today's full squash path.
5. The patch ids of `<checked>..<base tip>` are read once per base with one
   `log -p` batch shared by every branch (the existing `commitPatch` memo).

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
cache in v1 — they pass none). Each entry is a pure function of its key —
(ref, tip sha, version) plus, per base, the `checked` sha it was brought up
to, and for the reflog result the reflog file's size and mtime — so any
writer's entry is correct for its key. A write
re-reads the file, merges its entries over it (newer `checked` wins per base;
per branch, the entry whose key matches the current tip wins), writes a temp
file in the same directory and renames it. Two writers racing: the last
rename wins; the loser's entries are recomputed next run. No lock, because a
lost entry costs one recompute and never a wrong verdict.

Pruning: a write drops an entry only when its ref was asked for in this
run's `for-each-ref` and not returned (the branch is gone) or when it was not
used for 30 days. Entries this run never asked about — a closed target's
branch skipped by the hooks' `OpenOnly` — are kept as they are. A write also
deletes any other `*.json` (and stray temp file) in the cache
directory not modified for 30 days — a deleted repository's file goes then.

### Failure modes

| Case | Handling | Test |
|---|---|---|
| Branch force-pushed or rebased | tip differs → full path | `TestDriftCache_TipMovedRecomputes` |
| Default branch rewritten (force-push of main) | `checked` not an ancestor → that base's entries dropped, full path | `TestDriftCache_BaseRewrittenDropsEntries` |
| New squash merge lands on main | step 4 compares the base's new commits with the stored diff patch id → `merged_but_open` | `TestDriftCache_NewSquashFoundWarm` |
| Base gains part of the branch's commits (fork moves) | ahead differs from the stored count → full path → same verdict as a cold run | `TestDriftCache_ForkMovedRecomputes` |
| Hook run (`OpenOnly`) after a full Desktop run | closed targets' entries are kept, the next Desktop run stays warm | `TestDriftCache_OpenOnlyKeepsClosedEntries` |
| Squash match falls out of the newest 200 | `rev-list --count M..<base>` ≥ 200 → full path → same verdict as a cold run | `TestDriftCache_SquashWindowSameAsCold` |
| Base gains ≥ 200 commits at once | full squash path | `TestDriftCache_BigBaseJumpFullPath` |
| Rebase merge lands while behind ≤ 200 | step 3 empties the unmatched set → merged | `TestDriftCache_RebaseMergeFoundWarm` |
| Reflog changed at the same tip (branch reset away and back, reflog expired) | reflog file size/mtime differ → `reflog show` again | `TestDriftCache_ReflogChangeRereads` |
| Cache deleted or version bumped after findings | cold run gives the same findings (invariant) | `TestDriftCache_WarmEqualsCold` |
| New merge commit / fast-forward | ahead = 0 from `for-each-ref` → `containedVerdict` as today | `TestDriftCache_MergeCommitFoundWarm` |
| Branch deleted | not in `for-each-ref` → `branch_missing` as today; entry pruned on write | `TestDriftCache_DeletedBranchPruned` |
| Corrupt, truncated or unreadable file | ignored, cold run, rewritten | `TestDriftCache_CorruptFileIgnored` |
| Version bump | file discarded | `TestDriftCache_VersionMismatchDiscards` |
| Cache dir not writable | findings unchanged; `workbench check` adds the note "drift cache not saved: <reason>; every check runs in full" (the Desktop banner shows the report's notes); the hooks print nothing extra — a Stop hook prints only its decision | `TestDriftCache_UnwritableDirStillReports` |
| Process killed mid-write | temp file never renamed; old file intact | covered by temp+rename; `TestDriftCache_WriteIsAtomic` |
| Deadline mid-run | only finished verdicts stored; `incomplete` as today | `TestDriftCache_DeadlineStoresFinishedOnly` |
| Two writers | last rename wins, both results valid | `TestDriftCache_ConcurrentWritersMerge` |
| Warm and cold give the same report | for every branch kind of the fixture repo (merged by merge commit, fast-forward, rebase, squash, partly merged so the fork moves, open, fresh, deleted) and after each base move, a run with the warm cache and one with an empty cache give equal reports | `TestDriftCache_WarmEqualsCold` |

### Guards (PROJ-07, `docs/inventory/workbench.md:685`)

Amended text (owner approval in this review): "…never writes — no DB row, no
ref, no object; its only write is its own verdict cache under
`<workspace>/cache/drift`, and a run with it reports exactly what a run
without it reports (2026-12-04, #2553)…". The squash window (newest 200) and
the cherry limit (behind ≤ 200) are unchanged.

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

### Implementation notes (2026-12-04)

What was built differs from the design above in these points: **A3 (one filter-guard read per run) was dropped for security** — every content read lists the folder's filter config again, and a cached squash answer is reused only after one `diff --quiet <base> <base>` probe shows the guard still allows content reads (a refusal makes it unknown, as a cold run). The cache file is keyed by sha256(git common dir, NUL, the folder's resolved absolute path), one file per bench folder rather than per repository (`<CacheDir>/<first 16 hex>.json`). `for-each-ref` reads only the board's branches (`refs/heads/<b>`, `refs/remotes/origin/<b>`, `--ignore-case`) with a full read as fallback; a narrow miss counts as absent only for an ASCII name, non-ASCII names go through `rev-parse --verify --symbolic-full-name`, and a tag never counts as the branch. Git subcommands beyond the old whitelist: `merge-base --is-ancestor`, and `rev-parse --git-common-dir` / `--symbolic-full-name`. The PROJ-07 sentence about reading all branches with one `for-each-ref` changed accordingly. A stored squash match is re-checked by window arithmetic rather than `rev-list --count M..<base>`: it stands while the stored window size plus the non-merge commits the base gained since `checked` stays at most 200, otherwise the full path runs. `checked` is stored per entry and base (`bases.<base>.checked` in each ref's entry), not once per file.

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
