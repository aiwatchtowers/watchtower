# Clean Up shows leftovers git does not know, and the automatic cleanup's follow-ups

**Board:** #2402 (group) · #2404 (leftovers in Clean Up) · #2414 (follow-ups) · **Amends:** PROJ-18 (`docs/inventory/workbench.md`) · **Builds on:** `docs/superpowers/specs/2026-11-25-cleanup-leftover-worktrees-design.md` (merged as PR #1126), `docs/superpowers/specs/2026-10-26-worktree-cleanup-screen-design.md` (the Clean Up screen)

## Problem

1. **Leftovers under `.claude/worktrees/` are seen by nobody.** Directories that `git worktree list` no longer lists (a worktree whose admin entry was pruned, a folder a script made there, `release-*` build trees) and loose files (`*.log`) sat there with about 2 GB on 2026-11-25. Clean Up lists only what git lists (`worktreeItems`, `internal/sessioncleanup/plan.go`), and PROJ-18 forbids removing "a path that is not a linked worktree", so the owner had to find and delete them by hand.
2. **Eleven small defects** were parked by the #2402 reviews (board #2414). Each is narrow, none is a regression of #2402, and most fail closed today (keep more than needed or wait one pass longer). They are listed in §2 with one fix each.

## Decisions

- Leftovers are shown in the Clean Up screen as their own section with a size, removed only by the owner's tick, never by the automatic cleanup — ask #1853 (owner approved the split-off), target #2404 intent.
- The whole spec, the "Proposed by the author" lines and the PROJ-18 exception included — ask #1913 (approved).
- The #2414 follow-ups are done in this same piece of work — ask #1902 ("Нет, сделай ещё #2404/#2414").
- Native language servers keep being recognised by executable name only; no change — ask #1864.
- **Proposed by the author (this review is the owner's approval):** "Select All That Can Go" does not tick leftovers; each leftover is ticked by itself. A leftover is not a worktree, its content is unknown to git, so a bulk tick must not reach it.
- **Proposed by the author:** a leftover directory that carries live git data (a `.git` directory, or a `.git` file whose `gitdir` still exists), one a live process or session works in, one changed in the last hour, or a symlink, is shown as kept with the reason, never offered. A former worktree — a `.git` file whose `gitdir` is gone, the common case (`agent-*` after `git worktree prune`) — is offered, marked as a former worktree whose uncommitted changes cannot be checked.
- **Proposed by the author:** leftovers are listed only in the workbench-wide Clean Up (sweep), not in a session's Clean Up scope, and only for the main checkout of each workbench folder's repository.
- **Proposed by the author:** the mockups for this screen change are DesignShot frames (`DesignShotCatalog`, `CleanupShotFixtures`), one per state, rendered with `make desktop-shots` and committed to `docs/design/mockups/worktree-cleanup/leftovers/` with this spec (light and dark per frame; the Swift that draws them is the starting point of task T2 and is reviewed there); the after-implementation shots are compared with them.

## Design

### 1. Leftovers in Clean Up (#2404)

#### Go: what a leftover is

In a sweep plan (`Request.Sweep`), for every repository the plan already loads, the planner reads the top level of `<main checkout>/.claude/worktrees/` (`claudeWorktrees()`, `repopass.go`) once, with `Lstat` per entry, no recursion and no symlink followed. An entry is a **leftover** when its resolved path is not the root of any worktree `git worktree list --porcelain` reports for that repository (prunable entries included) and is not a parent of one (a nested layout `group/wt` keeps `group`). Everything else in the directory is ignored. A bare repository, or a main checkout without `.claude/worktrees/`, has no leftovers.

Each leftover becomes one item:

- `Kind` `leftover`, key `leftover:<device>:<inode>:<absolute path>` (the `Lstat` identity the owner saw is part of the key, so the ticked key carries it into the apply), `Name` the entry's base name, `Detail` `dir`, `file` or `link` (shown as the row's folder / file / link tag), `ModifiedAt` the newest mtime of the entry itself (and, for a directory, of its direct children — one `ReadDir`, no walk).
- `Action` `remove`, `Reason` `leftover`, unless one of the catches below holds; then `keep` with that catch's reason:

| Catch | Reason code | Phrase |
|---|---|---|
| L1 the entry is a symlink | `leftover_symlink` | "a link, not a folder" |
| `claude_home` / W1 *(as built, final fixes)*: the entry lies under the owner's `~/.claude` (by spelling, a case/NFC-folded spelling or an ancestor's identity), `~/.claude` or a workbench folder is the entry or inside it (by identity, or a spelling equal but for case and Unicode normalisation; a folder by its stored and its resolved spelling), or the home directory is unknown (`check_failed`) — the worktree catches' own rules, in the plan and the apply's re-check | `claude_home` / `workbench_folder` / `check_failed` (existing codes) | existing |
| L2 a directory has a `.git` directory at its top level, or a `.git` file whose `gitdir:` target (resolved against the entry when relative) exists, or a `.git` file that cannot be read or parsed. *As built (final fixes):* a relative target is resolved as git resolves it — the entry's symlinks first, each `..` after the link before it — and the gitdir counts as gone only when every reading (physical, lexical, against the resolved entry) is gone; an entry that cannot be resolved is kept | `leftover_git_data` | "has git data of its own" |
| L3 a live process's cwd or executable is inside (`Procs.Scan` + `OrphansIn`, the W1 builder) or a live session's `folder_path` or agent cwd is inside (*as built:* both by identity, or a spelling equal but for case and Unicode normalisation, each as stored and resolved — never by spelling alone) | `process_running` / `process_unknown` / `session_in_it` (existing codes) | existing ("A process is running in it") |
| L4 the entry or a direct child changed in the last `leftoverQuiet = 1 h` | `leftover_recent` | "changed in the last hour" |
| L5 the entry is not a regular file or directory (FIFO, socket, device) | `leftover_special` | "not a regular file or folder" |

- A directory whose top-level `.git` is a file pointing at a `gitdir` that no longer exists is a **former worktree**: offered like any leftover, with `Detail` `former_worktree` (the row's tag reads "former worktree"), and the confirmation adds "Former worktrees have lost their git record; uncommitted changes in them cannot be checked." when one is ticked. Typical leftovers are, e.g., former `agent-*` worktrees, old `release-*` trees and loose `*.log` files.
- Size: `DiskSizer` (`size.go`) over the entry, under the existing `sizeBudget`, streamed as `sized` like a worktree's. `measureAll` measures `leftover:` keys too (its `worktree:` prefix becomes the item's path field). `NoSize` skips them like worktrees.
- A session plan (no `Sweep`), the automatic cleanup (`AutoRun`) and the repository pass never produce `leftover` items: the read happens only on the sweep path, and the guard test pins it.

#### Go: removing a ticked leftover

A sweep apply names its items (`--item`, `ErrSweepNeedsItems` without one, as today). For each named `leftover:` key the apply re-plans (as for every item) and, right before the removal, re-checks under the repository's cleanup lock:

1. The entry still exists, its `Lstat` device and inode equal the ones in the **ticked key** (not the apply's own re-plan, so a swap between the owner's plan and the tick is caught too), it is still not a listed worktree root or parent (a fresh `git worktree list`), and L1–L5 still do not hold.
2. Its parent, resolved, is exactly the resolved `.claude/worktrees` of that repository (no symlink in the chain was swapped).
3. It is moved with one `rename` to `<parent>/<name>.removing-by-watchtower-<random>` (the builds' `trashInfix` naming, same directory); nothing is written into the owner's entry before the rename. Only after the rename does the apply write its own marker into a trashed directory: `.watchtower-leftover-trash`, body "a leftover Watchtower's Clean Up is deleting\n" — a marker of its own, never the builds' `trashMarker`, so neither recovery takes the other's trash. Then the trash is deleted; a file is renamed and unlinked. A failed rename leaves the entry untouched.

*As built (T1):* the rename is exclusive (`renamex_np(RENAME_EXCL)` on darwin, `renameat2(RENAME_NOREPLACE)` on linux; other platforms refuse the removal). The moved entry's identity is checked again under its trash name, and `git worktree list` is read once more after the rename: a swapped entry, or a path git now lists (or a root under it), is moved back and kept `check_failed`. The marker is written whole (temp file, then an exclusive rename), and a foreign entry already holding the marker's name puts the entry back. The delete goes by handle, not by path: the trash is opened without following links, its identity checked, and every child removed through `unlinkat`/`openat` with no symlink followed, the marker last; a directory on another device (a mounted volume) or one `rmdir` refuses with anything but "not empty" is never entered and fails the item. A failure after the re-check stops the apply (the rest `not_attempted`), as a failed worktree removal does.

A failure at step 1 or 2 keeps the item (`check_failed` with the reason). A failure after the rename leaves only the trash path. The next sweep's leftover read recognises a trash-named entry carrying the leftover marker with its exact body and offers it as one leftover (`Detail` `interrupted_removal`, tag "interrupted removal"), exempt from L4 — the marker is Watchtower's own write, so a fresh one does not hold the entry for an hour (L1–L3 and L5 still apply); a trash-named entry without the marker (a crash between the rename and the marker) is an ordinary leftover under L1–L5. The build prune's recovery never touches an entry without its own `trashMarker`. The apply never follows a symlink and never removes anything that is not a named, re-checked leftover.

Selecting by key keeps PROJ-18's "when items are named, only on those" true; `removedBytes` counts leftovers.

#### Swift: the section

The Clean Up screen gets a third section under **Can go** and **Kept**: **Not worktrees** ("Folders and files git does not know"). It is shown only when the sweep plan has at least one `leftover` item, and only under the **All** filter and a new **Leftovers** filter (the **Worktrees** and **Branches** filters hide it, the age/owner/merged filters do not apply to it, search matches names).

- Row: checkbox, name, `folder` / `file` / `link` tag, size (pending: the existing measuring placeholder), "Changed <relative date>" in the date column, and for a kept one the reason phrase in the row's existing kept style. A kept leftover has no checkbox.
- `SessionCleanupItem.Kind` gains `.leftover`; `CleanupScreenModel` builds one row per leftover item (no pairing), `canChoose` only for `remove` items, never part of **Select All That Can Go**.
- Footer and confirmation count leftovers with their own nouns ("folder"/"folders", "file"/"files") and add their sizes to the freed total; the confirmation lists the ticked leftovers by name when any is ticked (at most 8, then "and N more"), since they are not worktrees ("These are not worktrees; their contents are deleted.").
- *As built (T2, controller ruling):* the confirmation's closing line for ticked leftovers is "Each one is checked again right before it goes: one that was replaced, is in use, or changed at its top level in the last hour is kept. A change deeper inside a folder is not noticed." With worktrees or branches ticked too, the line first keeps their own guarantee ("A worktree or branch with unsaved or unpushed work, or that changed since the check, is kept; so is a folder or file that …"). When a ticked leftover is an interrupted removal it adds "An interrupted removal is finished unless it was replaced or is in use." The screen's subtitle reads "Nothing goes until you select it and confirm. A worktree or branch with unsaved or unpushed work is never removed." Go's plan notes show above the list in Go's words (at most 3).
- Result rows: removed → gone with the freed size; failed → the existing failed state with the error; changed since the check → the existing changed state.
- Every text above lives in `CleanupScreenModel` (or its row model) and is covered by a model test. Colours only through `Tone`, no stock list style, no row separators (the screen's existing look).

States, each a DesignShot frame (new frames `h`–`m`; the shots are in [`docs/design/mockups/worktree-cleanup/leftovers/`](../../design/mockups/worktree-cleanup/leftovers/), `<frame>-light.png` / `<frame>-dark.png`). The new `leftover_*` reason codes are Go constants added in T1 (with `testdata/reason_codes.json`), and the Desktop's `SessionCleanupReason.Code` gains them in T2:

| Frame | State |
|---|---|
| h | Leftovers listed, sizes still measuring; one former worktree and one interrupted removal among them |
| i | Three leftovers ticked (a folder, a former worktree, a file): footer total and the confirmation with the not-worktrees and former-worktree lines |
| j | Kept leftovers: git data, in use, changed in the last hour, a link |
| k | The result: one removed, one failed with its error |
| k-busy | Removing (busy): the two ticked leftovers in progress |
| l | Plan failed: the screen's existing error with **Retry** (no section) |
| m | Narrow scope: the **Leftovers** filter with a search that matches nothing ("No leftovers match") |
| n | Plan note: an unreadable `.claude/worktrees` — Go's note ("Couldn't read .claude/worktrees: …") above the list, no section; a linked one shows its own note the same way (added in T2) |

Empty (no leftovers) is today's screen without the section; frames `a`–`g` stay unchanged and pin it.

### 2. Follow-ups (#2414)

Each item: the defect, the fix, the test.

1. **Branch left behind when a pass stops between the worktree and the branch.** The repository pass deletes a branch only when its worktree item ended Done in the same apply; a ctx end between the two leaves the branch for ever. Fix: before removing a worktree, the repository pass appends the branch name to a pending file in Watchtower's own state, not in the repository — `<workspace>/cleanup/pending-branches/<sha256 of the resolved git common dir>` (one name per line, written to a temp file and renamed); after the branch item settles (removed, or kept for any reason) the name is dropped. Each repository pass first plans the pending names as branch items (sweep rules: merged, no worktree, not checked out, own-commit evidence) and applies the removable ones; a name whose branch is gone is dropped. Test `TestProj18_RepositoryPassFinishesAPendingBranch`, `TestProj18_PendingBranchWithNewWorkStays`.
   *As built (T3):* the file is `<workspace>/cleanup/pending-branches/<full sha256 hex of the resolved git common dir>` (dir `0700`, file `0600`, temp file + sync + rename; an empty list removes it), one entry per line: `<branch> <tip sha> <base64url(worktree root)> <device>:<inode>` — the last the identity of the resolved git common dir the entry was recorded in: the one the pass checked when it found the repository, written only while a fresh `Stat` still sees that directory (else the record is refused and the worktree kept; final fixes; a line without it is malformed and dropped). An entry is written right before its own worktree's `git worktree remove`, **before** the final live check, and taken back when the worktree is kept before the remove starts; a record that cannot be made (unreadable existing file, write failure, over the size cap) keeps the worktree `check_failed`. On replay, in the pass's first hold of the lock: a common dir of another device or inode than the entry's (a repository replaced at the same path, whatever its branches) drops the entry and keeps the branch (`moved`), one that cannot be read keeps both; a branch whose recorded worktree is still registered stays with its entry; a tip that differs from the recorded one drops the entry and keeps the branch (`moved`); otherwise the sweep branch rules (B1–B4) plus merged-with-own-commit evidence decide, and an answer git could not give keeps the entry (`check_failed`). A branch counts as gone only when `git for-each-ref refs/heads/<name>` exits 0 without that exact ref.
2. **The first repositories can starve the rest.** The pass walks repositories in a fixed order under one 10-minute budget. Fix: `AutoRun` keeps a rotation offset in memory (per daemon process): each pass starts at the repository after the last one it reached, wrapping around; a restart starts from the first. Test `TestAutoRun_RepositoryPassRotatesTheStart`.
3. **`liveClear` re-reads owners per tree, and `terminal_session_worktrees.root` has no index.** Fix: migration `00NNN_terminal_session_worktrees_root_idx.sql` (`CREATE INDEX IF NOT EXISTS … ON terminal_session_worktrees(root)`, down drops it), mirrored in `schema.sql` and the snapshots; `liveClear` reads the live owners once per repository pass into a map. Test: the existing liveClear cases plus `TestRepoPass_LiveOwnersReadOncePerPass` (a counting fake).
4. **`EndedSessionsForCleanup` reads every never-finished row of the bench.** Fix: a SQL prefilter drops rows whose `finished_at` is NULL and whose three activity stamps all start (first 19 characters, `YYYY-MM-DDTHH:MM:SS`) before `since` — sound because every writer stores these stamps in UTC with a `Z` (the task verifies each writer first; if one is not, the item is dropped with a note in the ledger). Go still decides quietness exactly as today. Test `TestEndedSessionsForCleanup_PrefilterKeepsEveryCandidate` (same result with and without the prefilter over mixed layouts).
5. **W9 skips any `.build` by name** and so never looks for a foreign clone inside one. Fix: W9 skips a `.build` only when it is a SwiftPM build folder (has `workspace-state.json`, or `checkouts/` or `repositories/`); any other `.build` is walked like a normal directory. Test `TestProj18_CloneInsideAPlainDotBuildKeepsTheWorktree`.
6. **`loadRepo` does not re-resolve folder paths after waiting for the cleanup lock** (sessions and manual Clean Up). Fix: after the lock is taken, re-resolve each folder path and compare with the resolution before the wait; a change makes the plan fail closed (`check_failed`, "the folder moved while waiting"). Test `TestLoadRepo_FolderRetargetedWhileWaitingFailsClosed`.
7. **`lockRepositories` has no nil check on `r.scope`.** Fix: a nil scope returns an error instead of panicking. Test `TestLockRepositories_NilScopeIsAnError`.
8. **A FIFO in place of a worktree's `locked` file stalls `git worktree list` for 30 s.** Fix: `readLocksBefore` reports a non-regular `locked` file as an error and the repository is skipped for this pass before git runs. Test `TestProj18_FIFOLockSkipsTheRepositoryBeforeGit`.
9. **Own-commit evidence by reachability** treats a child of a squash-merged, deleted parent branch as having commits of its own. Fix: `hasOwnCommit` first reads the branch's reflog (`git reflog show --format=%H %gs refs/heads/<b>`, hooks-off, pinned): an entry of type `commit` (not `branch: Created from`, `rebase`, `reset`, `merge`) on that branch is own work; with no reflog it falls back to today's reachability rule. Test `TestProj18_ChildOfASquashedParentHasNoOwnCommit`, `TestProj18_CommitOnTheBranchIsOwnWork`.
   *As built (T5):* own work is an allowlist of subjects (`commit:`, `commit (initial):`, `commit (amend):`, `cherry-pick:`), and an entry counts only while its commit is still an ancestor of the branch; a commit reset away is not own work, but one gone after a newer `rebase` or `git pull` rebase step answers unknown (reachability decides). Reading newest-first stops at a `Branch: copied` entry (unknown); a rename is no boundary. With no own commit found, the reflog answers "no" only when the oldest entry of git's own `reflog show` output is a creation (`branch: Created from`, `commit (initial)`, `clone:`, a `fetch` that stored the head); any other oldest entry (an expired or rewritten log) is unknown, and unknown falls back to reachability.
10. **Volume remount race** between the `Lstat` of a worktree and git's read of its `config.worktree` filters. Today `gitbin.filterOverrides` lists the filter keys with `git config` run in the worktree directory, so a mount swapped after the `Lstat` could hide a filter the later pinned read then runs. Fix: on the pinned path the listing itself runs with `--git-dir=<locked admin dir>` (the same pin as the read it protects), so it reads exactly the `config.worktree` and common `config` the read will use; every key found is blanked as today (`overridesFor`). Test `TestGitbin_PinnedFilterOverridesCoverConfigWorktree`.
11. **README punctuation:** the #2402 clause in the Workbench line of `docs/features/README.md` sits between list items after a `;`; it moves inside the #2131 entry's parentheses.

## Failure modes

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Leftover read | `.claude/worktrees` unreadable | no leftover items, a plan note "Couldn't read .claude/worktrees: <err>"; worktrees unaffected | `TestLeftovers_UnreadableDirIsANote` |
| Leftover read | git listing failed | no leftover items (cannot tell leftovers from worktrees) | `TestLeftovers_NoListingNoLeftovers` |
| Every `git worktree list` (final fixes) | output not whole NUL-separated records (`--porcelain -z`; a path may hold a newline) | the plan fails (`listing worktrees`), a re-list puts the entry back or fails the branch item — never a list read in part | `TestParseWorktrees_FailsClosed`, `TestLeftovers_WorktreePathWithANewlineIsKnown` |
| Apply | the marker cannot be written into the trash (any error) | moved back, kept `check_failed`, nothing deleted | `TestLeftovers_UnmarkableTrashIsPutBack`, `TestLeftovers_ForeignMarkerNamePutsTheEntryBack` |
| Leftover size | budget overrun | `bytes_known` false, row shows "size unknown", still removable | `TestLeftovers_SizeOverrunIsUnknown` |
| Apply | a worktree was created at that path after the plan | step 1 sees it listed → kept `check_failed` | `TestProj18_LeftoverThatBecameAWorktreeStays` |
| Apply | the entry was replaced (other inode) | kept `check_failed` | `TestProj18_ReplacedLeftoverStays` |
| Apply | `.claude/worktrees` became a symlink elsewhere | step 2 → kept `check_failed` | `TestProj18_LeftoverParentSwappedStays` |
| Apply | process started inside after the plan | L3 at re-check → kept `process_running` | `TestProj18_LeftoverInUseAtApplyStays` |
| Apply | host closes / app quits mid-`RemoveAll` | only the marked trash path remains; next sweep offers it as "interrupted removal" | `TestLeftovers_InterruptedRemovalIsOfferedAgain` (with a marker written a minute ago) |
| Apply | the `rename` to the trash name fails | the entry is untouched, item failed with the error | `TestLeftovers_FailedRenameLeavesTheEntry` |
| Apply | `RemoveAll` fails part-way (permission) | item failed with the error; trash path stays and is offered again | `TestLeftovers_PartialRemoveFails` |
| Desktop | an older CLI without `leftover` | no section (kind never arrives) | existing tolerant-decoder tests |
| Desktop | a newer CLI with an unknown kind | listed, never offered (unchanged) | existing |
| Pending branches | file unreadable or garbage | pass logs one line and ignores the file (branch stays, as today) | `TestRepoPass_UnreadablePendingFileIsIgnored` |
| Pending branches | the repository replaced at the same path between passes | the entry dropped, nothing deleted | `TestPending_RepositoryReplacedAtThePathDeletesNothing` |
| Pending branches | crash between append and worktree removal | the name is planned next pass; the branch still has its worktree → kept, name kept until the worktree item settles | `TestProj18_PendingBranchWithItsWorktreeStays` |
| Rotation | the daemon restarts | starts from the first repository | covered by item 2's test |
| Lock wait (item 6) | folder retargeted | fail closed | item 6's test |
| Reflog (item 9) | reflog unreadable | falls back to reachability (today's rule) | `TestProj18_NoReflogFallsBackToReachability` |

## Writers of the same data

- **`.claude/worktrees/` entries:** `git worktree add/remove` (agents, Claude Code, Watchtower's placement), the owner, scripts, and now the Clean Up apply. The apply removes only a named entry whose identity and catches hold right before the rename, under the repository's cleanup lock (other Watchtower cleanups wait). A concurrent `git worktree add` at the same path wins: either it registered before the re-check (kept), or it registered while the rename moved the unregistered directory, and the apply's second `git worktree list` right after the rename sees it, moves the entry back and keeps it `check_failed`; a registration after that re-list finds the path gone, and git fails or creates a fresh one — never a removed registered worktree. A writer outside Watchtower that is still writing is caught by L4 (an hour) at plan time and by the inode check.
- **The pending-branches file** (Watchtower's state dir): written only by the repository pass under the repository's cleanup lock; temp file + rename, so a reader sees an old or a new list, never half.
- **Rotation offset:** in memory, one writer (`AutoRun`).
- **The new index:** created by the migration; no runtime writer.

## Contract change (PROJ-18 amendment)

A dated amendment paragraph in `docs/inventory/workbench.md` PROJ-18, citing asks #1853/#1902 and this spec:

- The rule "never removes … a path that is not a linked worktree" gains one exception: **an entry directly under a workbench repository's `<main checkout>/.claude/worktrees/` that git does not list, named by the owner's tick in the workbench-wide Clean Up**, re-checked (identity, not listed, L1–L5) right before it is moved to a marked trash path and deleted. Never in a session's Clean Up, never in the automatic cleanup or the repository pass, never by **Select All**.
- The repository pass may delete a branch named in its pending file under the sweep branch rules (item 1).
- New guards: `TestProj18_LeftoversOnlyInTheSweep`, `TestProj18_AutomaticCleanupNeverRemovesALeftover`, `TestProj18_LeftoverNeedsItsOwnTick` (Swift model: Select All does not tick it), `TestProj18_LeftoverThatBecameAWorktreeStays`, `TestProj18_ReplacedLeftoverStays`, `TestProj18_LeftoverParentSwappedStays`, `TestProj18_LeftoverInUseAtApplyStays`, `TestProj18_LeftoverWithGitDataIsKept`, `TestProj18_FormerWorktreeIsOffered`, `TestLeftovers_BuildTrashIsNotALeftoverTrash`, `TestProj18_RepositoryPassFinishesAPendingBranch`, `TestProj18_PendingBranchWithNewWorkStays`, `TestProj18_CloneInsideAPlainDotBuildKeepsTheWorktree`, `TestProj18_FIFOLockSkipsTheRepositoryBeforeGit`, `TestProj18_ChildOfASquashedParentHasNoOwnCommit`, `TestProj18_CommitOnTheBranchIsOwnWork`. No existing guard is relaxed, renamed or split.
- *As built:* the amendment (2026-11-29, asks #1853, #1902, #1913, #1916) also lists `TestProj18_PendingBranchWithItsWorktreeStays`, `TestProj18_NoReflogFallsBackToReachability` and `TestProj18_FetchCreatedChildOfASquashedParentIsKept`; the Swift guard is `CleanupScreenModelLeftoverTests.testProj18_LeftoverNeedsItsOwnTick`.

## Promises → tasks → tests

| Promise | Task | Tests |
|---|---|---|
| Leftovers listed with size, kept reasons L1–L5 | T1 | `TestLeftovers_*`, `TestProj18_LeftoverWithGitDataIsKept` |
| Removal only by key, re-checked, via marked trash | T1 | the apply rows of the failure table |
| Never automatic, never in a session scope | T1 | `TestProj18_LeftoversOnlyInTheSweep`, `TestProj18_AutomaticCleanupNeverRemovesALeftover` |
| Section, filter, texts, own tick, nouns, confirmation | T2 | `CleanupScreenModelLeftoverTests`, `TestProj18_LeftoverNeedsItsOwnTick`, frames h–m |
| Items 1, 2, 3 (liveClear), 6, 7, 8 | T3 | item tests |
| Items 3 (index), 4 | T4 | migration + `TestEndedSessionsForCleanup_PrefilterKeepsEveryCandidate`, `TestAllTablesExist`/golden |
| Items 5, 9, 10 | T5 | item tests |
| Contract, docs, guide, item 11 | T6 | `go test ./docs/guide ./internal/inventory` |

## Known limits

- A former worktree's uncommitted changes cannot be checked once git has dropped its record; the row's tag and the confirmation line say so, and the owner's tick decides.
- A leftover is judged by its top level only; a leftover holding someone's uncommitted work without git data (a plain copied folder) is offered if quiet for an hour. The owner's tick and the confirmation's "their contents are deleted" line are the guard.
- The rotation offset is lost on a daemon restart.
- L3 sees a process whose cwd or executable is inside a leftover (the W1 builder's `Proc` carries no open files): a process that only holds an open file inside one does not keep it.

## Out of scope

- Leftovers anywhere else than directly under `.claude/worktrees/` of a workbench repository's main checkout.
- Any automatic removal of leftovers.
