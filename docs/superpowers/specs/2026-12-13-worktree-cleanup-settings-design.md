# Worktree cleanup settings — design

**Target:** #2987 · **Approved design:** `docs/design/mockups/worktree-cleanup/README.md` + `index.html` (ask #2534, approved with no comments) · **Inventory:** PROJ-18 amendment (§11) · **Date:** 2026-12-13

## 1. Summary

Today the hourly automatic cleanup (`internal/sessioncleanup`, #2131/#2402) removes merged worktrees and drops the build output of kept ones, for every workbench the same way, and its cache list is fixed in code. A Rust (`target`), Python (`.venv`) or Gradle (`.gradle`, `build`) project keeps its caches forever. Any other git-ignored folder (an agent's `.derived-mobile`, lane logs) keeps the whole worktree as `ignored_files`.

This spec adds a **Worktrees** heading to Desktop Project setup, after Board and before Watchman, with three parts:

1. **Clean up**: one choice per workbench, used only by the automatic passes. `Remove merged, drop caches` (today's behaviour, the default), `Drop caches only`, or `Leave everything`.
2. **Cache folders**: the folders this workbench treats as regenerable caches. Detected rows come from marker files the project tracks; they can be switched off but not deleted. Added rows come from the owner or an agent and show who added them and when; they can be removed. An added folder must be git-ignored and inside the worktree.
3. **On disk**: this workbench's worktree count, idle count, and cache size against total size, with a **Clean Up…** button that opens the existing Clean Up screen.

The agent can edit only the list of added folders, through a new workbench MCP tool. It can never change the mode or switch a detected row.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Cleaning up after itself is a per-workbench setting, and the agent can manage it. The agent manages the cache folder list only, never the mode. | Conversation 2026-12-13 (the mode exclusion: approved mockup README, "Not in it") |
| D2 | Must work for customers' projects in any ecosystem, not only our Swift `.build`. | Conversation 2026-12-13 |
| D3 | Git-ignored files count as "not unsaved work" only inside known or declared caches. `.env*`, secrets and SDD ledgers (`.superpowers`) are never deleted. | Conversation 2026-12-13; incident #1878 (PROJ-18 2026-11-18 amendment) |
| D4 | The design is approved as drawn. | Ask #2534 |
| D5 | The "disk over 90 %" alert is a separate target and is not part of this spec. | Conversation 2026-12-13 |
| D6 | Only the automatic passes (the session part of `AutoRun` and the repository pass) obey the mode. An explicit owner action still works under every mode: a Desktop delete (its background unnamed apply), the phone's session close (`ApplyClose`), and the Clean Up screen (sweep and apply of named items). The cache folder list is a fact that every path uses. | This spec. Recommended in the task brief; owner sign-off is part of the spec review. |
| D7 | The agent may add a folder and may remove only rows an agent added (any session's). A row the owner added is removed only by the owner (Desktop, or the CLI outside an agent). The agent cannot switch a detected row on or off. Adding goes through the same refusals as the owner's add. | This spec (review round 1; replaces the first draft, which let the agent remove owner rows) |
| D8 | Storage is a new column `projects.worktree_cleanup` for the mode plus a new table `workbench_cache_folders` for the rows, not a JSON column (§5.1). | This spec |
| D9 | **Differs from the approved mockup text.** The engine keeps today's prune timing: a kept worktree that is not locked loses its caches when the session ends; a locked worktree, and every worktree in the repository pass, loses them after 72 h idle. Dropping at session end frees more disk, which is the point of the feature. The approved caption ("once it has been idle 3 days") is corrected to match (§8.2); the owner sees the change at spec review. | This spec (review round 1) |
| D10 | The #1878 guard stays: an ignored file outside a known or declared cache still keeps the worktree whole (`ignored_files`; `TestProj18_IgnoredPlanLedgerKeepsTheWorktree` unchanged). The fix for agent junk such as `.derived-mobile` is to declare it as a cache folder, not to relax W10. | Incident #1878 / PROJ-18 guard; this spec (review round 1) |
| D11 | "Merged" in the mode label means what the engine does today: a worktree goes when its HEAD is in the default branch **or on a remote ref** (W7 `catchUnpushed` → `isContained` = `inDefault` or `onRemote`, `inventory.go:400`). A pushed, unmerged, unlocked worktree is therefore removed today; its commits are safe on the remote and the branch follows B4 (`catchBranchUnpushed`, same rule). A locked worktree is kept until its branch is merged with a commit of its own and it is 72 h idle (W3 `catchLocked` / `lockedMayGo`). This spec keeps both rules unchanged; the caption says "merged or pushed" (§8.2). | Code (verified 2026-12-13); this spec (review round 1) |
| D12 | A worktree that belongs to a session follows that session's workbench (mode and cache folders), on every path. A worktree whose owning sessions sit in several workbenches takes the strictest of their modes and the union of their cache lists. A worktree with no owning session uses the strictest mode and the union of cache lists across the workbenches whose folders are in that repository. In both cases the union is safe: every listed folder passed the git-ignored check and holds only rebuildable output, and the strictest mode still decides whether anything is pruned. A detected kind counts as switched off only if every workbench switched it off. | This spec (review rounds 1–2; replaces the first draft's per-repository rule) |
| D13 | Process holding is not changed: any process whose cwd or executable is inside the worktree (and any current-user process whose cwd is unknown) still keeps the worktree and its caches. Killing or ignoring processes is a separate decision, a separate target #2999. | This spec (review round 1) |
| D14 | The prune keeps its worktree-wide process check; it is not narrowed to "a process inside the cache folder". A build runs with its cwd at the project root (`swift build`, `npm i`, `cargo build`), not inside `.build`/`node_modules`/`target`, and the scanner reads only cwd and executable (`procs.go`, `lsof -d cwd,txt`), not open files; a narrowed check would delete under a running build. | Code (`builds.go` `catchAnyProcess`, `deps.go` `OrphansIn`); this spec (review round 1) |
| D15 | Detected kinds also cover Next.js `.next` (beside `next.config.js/mjs/ts`) and Maven `target` (beside `pom.xml`). `dist` and `out` are not kinds: they are often committed or hand-made release output, and a marker cannot tell them apart; a project adds them by hand. | This spec (review round 1) |
| D16 | A session skipped under `leave` for longer than the 14-day window is still cleaned up after the mode returns: the repository pass reaches every idle worktree under `.claude/worktrees` that no session works in, whatever the age of its owner (§3.5). No new code is needed. | Code (`repopass.go` `passCandidates`, `catches.go` `catchRecentOwner`); this spec (review round 1) |

## 2. What exists (verified 2026-12-13)

- **Catches.** `internal/sessioncleanup/catches.go` runs W1–W10 in order (`worktreeCatches`, :64–78). The reason codes are at :14–45; `ReasonIgnoredFiles` is at :22.
- **W10.** `ignored.go` `ignoredWork` (:65) and `ignoredJudge`. An ignored path is not work when it is inside a real cache folder (`cacheAt` :240, which uses W9's `regenerableCaches` in `nested.go:26-32`: `.build`, `node_modules`, `DerivedData`, `Pods`, `.swiftpm`), inside `build/` at a root, inside DerivedData recognised by content, or when it is a regular `.DS_Store`, an install file, or an unchanged `.worktreeinclude` copy.
- **Prune.** `builds.go` (#2131, #2402, #2632): `buildKinds` (:42) covers only SwiftPM `.build` (marker `workspace-state.json`) and Xcode DerivedData (by content, `derivedDataKind`). Other pieces:
  - `pruneReasons` (:79), `pruneCatches`, and `catchPruneIdle` (72 h, `idle.go` `idleFor`).
  - `pruneBuilds` / `pruneWorktreeBuilds`, which re-check on fresh facts before each folder (`mayPrune`).
  - `holdsForeignGit` and `worktreeInside`.
  - `pruneBuildDir`, which runs `git ls-files --cached --others --exclude-standard -- :(literal)<rel>`; any output keeps the folder.
  - `removeBuildDir`: a fresh `<name>.removing-by-watchtower-*` trash folder, a marker, one rename, then `finishTrash`.
  - `findBuilds` (also read by `idle.go` `activityNewest`) and `isTrashLeftover` / `trashMarkerOf`.
- **Automatic passes.**
  - `cmd/workbench_cleanup_auto.go` calls `sessioncleanup.AutoRun` (`auto.go`).
  - Session part: `sessionPart` → `autoApply`, with `PruneBuilds`, `NoTerminate`, `RequireEnded` or `Quiet`.
  - Repository pass: `repopass.go`. `passRepos` dedups repositories by git common dir and keeps the first workbench's folder. `passBatch` runs in sweep mode with `repoPass`.
  - `leftWork` / `settledReasons` decide the hourly retry.
  - Daemon loop: `internal/daemon/session_cleanup.go`.
- **Explicit paths.**
  - `ApplyClose` (`close.go:145`), used by the phone's close through `internal/hub/actions/handlers/session_close.go`.
  - The Desktop delete's background unnamed apply (`cmd/workbench_cleanup.go`; Desktop guard `testProj18_BackgroundApplyHasNoItemFilter`).
  - The Clean Up screen (`Views/Workbench/Cleanup/`, `SessionCleanupCenter.swift`, sweep with streamed plan and apply).
- **Removal.** `apply.go` `removeWorktree` runs `git worktree remove` without `--force`. `TestProj18_NoForceNoFetchAnywhere` (`apply_test.go:343`) checks the git runs, and `assertNoForceInSources` checks every non-test source of the package.
- **Locks.** Every apply takes the repository's cleanup lock, keyed by git common dir, beside the database. The daemon only tries it. The CLI waits up to 5 min. The owner's Clean Up holds the same lock.
- **Sizes.** `size.go` `DiskSizer`; `plan.go` `measureAll`.
- **Settings storage.** `projects` (`internal/db/schema.sql:2646`) has NULL-means-default settings columns (`ask_guard_mode`, `finish_check`, …). Go type `db.Workbench` is in `internal/db/workbenches.go:17`. The Desktop writes settings through the CLI (`Services/WorkbenchCLI.swift`, e.g. `workbench methodology <id> … --json`). `cmd/actions.go:509` `refuseUnderAgent` refuses owner-only CLI writes under an agent.
- **MCP.** `update_workbench` (`internal/tools/workbenches.go:372-410`) takes `description` and `reason` (`decodeStrict`). Tools that act for the calling terminal session use `sessionToolSurfaces` (`workbenches.go:36`, e.g. `record_decision`). The calling session is `Binding.TerminalSessionID`.
- **Desktop.** `enum ProjectSetupSection { workflow, board, watchman }` (`ViewModels/WorkbenchesViewModel+PageScreen.swift:25`). `ProjectSetupScreen.swift` stacks the sections.
- **Latest migration.** `00232_drop_stale_bash_rules.sql`, so this spec uses `00233`. The implementer takes the next free number at implementation time.

## 3. Behaviour

### 3.1 Modes

`projects.worktree_cleanup` takes one of three values:

| Value | Label | Session part of `AutoRun` | Repository pass |
|---|---|---|---|
| `NULL` / `remove_merged` | Remove merged, drop caches | Today's behaviour. | Today's behaviour. |
| `caches_only` | Drop caches only | Applies with `KeepWorktrees` (§4.2). A worktree or branch that would be removed is kept with the new reason `cleanup_setting`. The worktree still loses its caches under the existing prune rules. | A candidate whose mode (below) is `caches_only` is kept as `cleanup_setting`, its caches pruned. Pending branches (`pending.go`) are finished only when every workbench of the repository is `remove_merged`; otherwise they stay recorded. |
| `leave` | Leave everything | The workbench's candidates are skipped. No apply runs and no result is saved, so the session is still due when the mode changes within the 14-day window (later, §3.5). | A candidate whose mode is `leave` is dropped from the candidates: no removal, no prune, no item. |

**Which workbench a worktree follows (D12).** One function, `settingsOf(w)`, answers for every path:

- **Session part, Desktop delete, phone close, placed-session exit cleanup:** the applied session's workbench only (a session plan never reads the other workbenches; the strictest mode below is for the repository pass, the sweep ignoring the mode, and the union for both). Its worktrees are the session's own.
- **Repository pass and the Clean Up sweep:** the workbenches of the sessions that recorded the worktree (`b.rootOwners[w.Root]`, loaded by `loadOwners`; each owner's `SessionActivity.WorkbenchID`). One owner workbench → its mode and folders. Several (a rare cross-workbench reuse) → the strictest of their modes and the union of their cache lists (D12).
- **No owning session** (a Claude Code `agent-*` or hand-made lane worktree), or an owner whose activity row or workbench is gone (added to the owners' workbenches): in the repository pass, the strictest mode across the workbenches whose live folders are in this repository (`passRepos` sees them all once the dedup keeps the list of workbench ids per key), and the union of their cache lists (D12); in the owner's Clean Up sweep, the sweeping workbench and the workbenches of the sessions that recorded a listed worktree (`loadSweepOwners`).

Strictest is `leave` > `caches_only` > `remove_merged`. The union keeps a detected kind unless every workbench in the set switched it off, and an added path if any workbench in the set lists it. Each added path was checked as git-ignored when it was added, and is checked again in the worktree before pruning (an ignored-check miss keeps the folder).

**The placed-session exit cleanup follows the mode (§15).** When the agent of a session Watchtower put in a worktree exits, the Desktop runs `workbench cleanup --automatic`, an automatic path that reads the mode like the daemon's session part.

**Explicit paths ignore the mode** (D6). A Desktop delete, the phone's close and the Clean Up screen behave as today. All three use the cache list (§3.2).

**Re-check.** The automatic apply reads the settings with its facts and again in every fresh re-check (`a.fresh`, `mayPrune`, the re-check before each removal). The re-check before a worktree or branch removal requires an effective mode of `remove_merged`. The re-check before a prune requires a mode other than `leave`. When a re-check fails, the apply records `check_failed` with the detail "the workbench's cleanup setting changed", marks the rest `not_attempted`, and the next pass runs under the new setting.

### 3.2 Cache folders

There is one Go table, `cacheKinds` in `internal/sessioncleanup/cachefolders.go`. Detection, W10, the prune, the activity measure and the CLI all read it:

| Kind (folder name) | Label | Detected when the folder tracks | Proof at prune time, beside the folder in the worktree |
|---|---|---|---|
| `.build` | Swift package | `Package.swift` | Unchanged: `workspace-state.json` inside (today's `buildKinds`). |
| `DerivedData` | Xcode build, found by its contents | `Package.swift`, `*.xcodeproj`, `project.yml` | Unchanged: by content, any name (`derivedDataByContent`). |
| `node_modules` | Node | `package.json` | `package.json` in the same parent. |
| `target` | Rust or Maven | `Cargo.toml` or `pom.xml` | One of those in the same parent. |
| `.next` | Next.js | `next.config.js`, `next.config.mjs`, `next.config.ts` | One of those in the same parent. |
| `.venv`, `.pytest_cache` | Python | `pyproject.toml` or `requirements.txt` | One of those in the same parent. |
| `.gradle`, `build` | Gradle | `settings.gradle(.kts)` or `build.gradle(.kts)` | One of those in the same parent. |

Rules:

- **Detection (for the screen only).** In each live folder of the workbench, run `git ls-files -z -- ':(glob)**/<marker>'` for every marker. That finds markers at any depth, skips ignored trees such as `node_modules`, and is cheap. A folder that is not a git repository detects nothing. The screen shows the union over the workbench's folders. The engine never reads this result. At prune time it judges each worktree by the sibling proof in the table, so a monorepo's `app/node_modules` next to `app/package.json` qualifies at any depth. The proof is the walk the prune and W10 already do.
- **Detected rows and switch-off.** A detected row is identified by its kind name. When the owner switches one off, an `off` row is stored, and that kind stops being a cache for this workbench everywhere:
  - W10 counts its ignored files as work (`ignored_files`).
  - The prune never deletes it.
  - W9's `regenerableCaches` skip is left unchanged. That skip only decides where a nested repository is looked for.

  An `off` row stays visible even when the kind is no longer detected, so no switch acts invisibly.
- **Added rows** are a relative path from the worktree root. The path is cleaned, uses `/`, is not empty and not `.`, is not absolute, has no `..` element, and is not a detected kind name ("already a detected cache folder"). No element may be protected: `.git`, `.superpowers`, `.watchtower`, `.claude`, `.codex`, or a name starting with `.env`. The path matches at exactly that location in each worktree, and only when every element is a real directory (Lstat per element, no symlink). Add-time check: in at least one git folder of the workbench, `git check-ignore -q -- <path>/` must report the path ignored. In every such folder, `git ls-files -z --cached -- :(literal)<path>` must return nothing. Prune time is the safety net: the existing `ls-files --cached --others --exclude-standard` check in each worktree, `holdsForeignGit`, `worktreeInside`, and a new walk for protected names. An added folder holding `.superpowers`, `.env*`, `.git` or `.watchtower` anywhere inside is kept.
- **Silent built-ins.** W10 also keeps treating `Pods`, `.swiftpm` and a root `build/` as caches. These are not rows on the screen, are never pruned (as today), and are not switchable. This is today's behaviour, carried unchanged.
- **One cache set per apply.** Each apply resolves its cache set once per evaluation:

  ```
  (built-in W10 names) ∪ (enabled cacheKinds) ∪ (added paths) − (off kinds)
  ```

  The off kinds win over added paths too: an added path whose last element is a kind switched off is work (`CacheSet.isAdded`, P10a).

  The set is resolved per worktree by `settingsOf(w)` (§3.1). W10 (`cacheAt`), `findBuilds` (prune and activity) and the `--disk` count all read it. A fresh re-check reads it again.
- **Trash.** A new kind or an added path is moved aside with the existing `removeBuildDir`. The marker body is `trashMarkerOf(kind)`; for an added path the kind is `added`. `isTrashLeftover` accepts every body `cacheKinds` can write, plus `added`. A marked trash leftover is finished whatever the list says now, because the marker proves the folder is ours, as it does today.

### 3.3 Merged, pushed and ignored files (D10, D11)

The mode does not change what "may go" means; it only says whether the automatic passes act on it.

- **Merged or pushed.** An unlocked worktree passes W7 when its HEAD is in the default branch or on any remote ref (`catchUnpushed` → `isContained`, `inventory.go:400`). So a branch pushed and not merged loses its worktree today; the commits are on the remote, and the local branch goes under B4 by the same test. The PR may still change, but the worktree is recreated from the remote branch when needed. This spec keeps it. A **locked** worktree (Watchtower's plan worktrees) stays until its branch is merged with a commit of its own and it is 72 h idle (W3). That is unchanged too.
- **Ignored files.** W10 is unchanged in shape: an ignored file outside the cache set keeps the worktree as `ignored_files` (#1878). The cache set is what grows (§3.2). Junk such as `.derived-mobile` stops holding a worktree once the owner or an agent adds it as a cache folder.

### 3.4 On disk

`watchtower workbench worktree-cleanup <id> --disk --json` works over every linked worktree (not main, not prunable) that `git worktree list` gives for the repositories of the workbench's live folders. That is the set the Clean Up screen lists. It reports:

- `worktrees`: the count.
- `idle`: the worktrees with `lastActivity` at least 72 h ago. An activity that cannot be measured counts as not idle.
- `cache_bytes`: `DiskSizer` over the cache folders `findBuilds` finds with this workbench's set.
- `total_bytes`: `DiskSizer` over the worktree roots.
- `partial`: true when the 60 s budget ran out or a walk failed.

It is read-only and takes no lock. **Clean Up…** calls the existing `openCleanupScreen(projectID:)`.

### 3.5 After a long `leave` (D16)

The session part looks only at sessions that ended within `autoWindow` (14 days). A session skipped under `leave` for longer is no longer its candidate when the mode returns. The repository pass still reaches its worktree: `passCandidates` (`repopass.go`) takes every linked worktree under the main checkout's `.claude/worktrees` that no session works in and that is 72 h idle, whatever its owner's age. In the sweep the owner check is `catchRecentOwner`, which keeps only for a live or recently active, unfinished owner. Watchtower places session worktrees under `.claude/worktrees`, so every session worktree is in reach. After the switch back, the next pass removes or prunes it under the new mode, at most `sweepBatch` (20) removals per repository per pass. No new code; one test pins it (`TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass`).

### 3.6 Why caches piled up today

The owner saw about 110 GB of worktree caches even though the #2131 and #2402 prune had shipped. Reading the code gives these causes:

| # | Cause (code) | Fixed here? |
|---|---|---|
| C1 | **Lane worktrees with no Watchtower session.** SDD lanes (`.claude/worktrees/agent-*`, `lane-*`) come from Claude Code's `isolation: worktree` or a controller's `git worktree add`; no session row records them. The session part never sees them; only the repository pass does, and only when they sit under the main checkout's `.claude/worktrees`, are 72 h idle (`passCandidates`, `catchPruneIdle` in a sweep), and no live session's cwd is inside (W6). A lane worktree made elsewhere is never reached. | Partly. Caches of reached lane worktrees now include every kind and declared folder. A lane outside `.claude/worktrees` stays out of reach on purpose (it may be the owner's hand-made checkout): Known limits. |
| C2 | **Only Swift caches were prunable.** `buildKinds` knew `.build` and DerivedData only. `node_modules`, `target`, `.venv`, `.next` and the rest were never dropped, and any other ignored folder (`.derived-mobile`, logs) also kept the whole worktree (W10). | Yes: `cacheKinds` (§3.2) and declared folders. |
| C3 | **Any process in the worktree blocks the prune**, not only the removal: `pruneCatches` includes `catchAnyProcess`, which uses `OrphansIn` over the worktree root (cwd or executable inside). A shell, an editor's terminal or a dev server left open there keeps every cache in it. Worse, a current-user process whose cwd lsof could not read counts for every worktree (`OrphansIn`: `ProcUnknown`), so one such process blocks every prune on the machine for that pass. | No (D13, D14). Known limits; separate target #2999. |
| C4 | **The 72 h idle rule in the repository pass** waits for every worktree to be quiet three days; a lane touched every other day never qualifies. Activity is the newest mtime of the tree's build folders and admin dir (`idle.go`). | No: it is the guard that keeps a build in use. Known limits. |
| C5 | **Retries stop after 14 days.** The session part retries a kept session hourly while `leftWork` holds, but only within `autoWindow`. After that only the repository pass (C1, C4) can help. A worktree kept for uncommitted changes whose builds were checked is settled (`leftWork`), so it is not retried at all; that is right, its caches were already dropped. | Unchanged; covered by the repository pass (§3.5). |
| C6 | **Budgets.** The repository pass has 10 min (`repoPassBudget`) and the `holdsForeignGit`/W10 walks 20 s each (`nestedScanBudget`); a tree over budget is kept (`check_failed`). A huge `node_modules` can exceed it. | No: fail closed by design. Known limits. |
| C7 | **Counting.** APFS clones of `.build` (CLAUDE.md seeds worktrees with `cp -cR`) are counted in full by `du`-style sizes, so the shown total is higher than the space a prune frees. | No: the On disk line reports allocated bytes like the Clean Up screen. Known limits. |

## 4. Components

### 4.1 Storage (`internal/db`)

Migration `00233_worktree_cleanup.sql` runs in goose's default transaction:

```sql
-- +goose Up
ALTER TABLE projects ADD COLUMN worktree_cleanup TEXT NULL
  CHECK (worktree_cleanup IS NULL OR worktree_cleanup IN ('remove_merged','caches_only','leave'));
CREATE TABLE workbench_cache_folders (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  path          TEXT NOT NULL,                -- added: relative path; off: a cacheKinds name
  state         TEXT NOT NULL CHECK (state IN ('added','off')),
  added_by      TEXT NOT NULL CHECK (added_by IN ('owner','agent')),
  session_label TEXT NULL,                    -- agent rows: the session's title when it was added
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  UNIQUE (workbench_id, path)
);
-- +goose Down
DROP TABLE workbench_cache_folders;
ALTER TABLE projects DROP COLUMN worktree_cleanup;
```

Following CLAUDE.md, the change is mirrored into `schema.sql` (with comments), `TestAllTablesExist` gains the table, and the snapshot and Desktop test schema are regenerated (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`).

**Why a table and not a JSON column.** Two writers, the owner's CLI and the agent's MCP call, edit single rows. With a table, each edit is one autocommit `INSERT … ON CONFLICT DO NOTHING` or `DELETE`. There is no read-modify-write that could lose the other writer's row. `UNIQUE` makes "first writer's who and when are kept" a schema fact, and the workbench's delete cascades the rows. A JSON column would need a read-modify-write under `BEGIN IMMEDIATE` and hand-rolled uniqueness.

**`session_label` is a snapshot** of the session title, not a foreign key. A deleted session must not erase the "added by an agent · session X" line. A row added with no terminal session gets `NULL`, and the screen shows "an agent".

Go API (`internal/db/worktree_cleanup.go`):

- `WorktreeCleanup(ctx, wbID) (WorktreeCleanupSettings, error)`: the mode (NULL read as `remove_merged`) and the rows.
- `SetWorktreeCleanupMode(ctx, wbID, mode)`: `remove_merged` writes NULL.
- `AddCacheFolder(ctx, wbID, row) (stored CacheFolderRow, existed bool, err)`.
- `RemoveCacheFolder(ctx, wbID, path, onlyState) (removed bool, err)`.
- `SetCacheKindOff(ctx, wbID, name, off bool)`.

Each of these is one statement. None of them holds a transaction across git or disk work: the validation in §3.2 runs before the write.

### 4.2 Engine (`internal/sessioncleanup`)

- `cachefolders.go`: `cacheKinds`, `CacheSet` (resolved), the path checks and `CheckCacheFolderAdd(ctx, git, folders, path) *CacheFolderRefusal`, `DetectCacheKinds(ctx, git, folder)`, and the refusal texts. This is the one source of every text the owner and the agent see.
- `Store` (`deps.go:252`) gains `WorktreeCleanup(ctx, wbID)`. The builder reads it with its facts, and the fresh builder reads it again.
- `ignored.go` `cacheAt` / `cached` read the builder's `CacheSet` instead of `regenerableCaches` directly. `regenerableCaches` itself stays for W9.
- `builds.go`:
  - `findBuilds` takes the `CacheSet`. It recognises the kinds of the set before it skips a W9 cache, and finds added paths at their exact location.
  - `buildDirKind` checks the sibling proof.
  - `holdsForeignGit` also reports a protected name inside an added folder.
  - `isTrashLeftover` / `trashMarkerOf` cover every kind.
  - `pruneReasons` gains `cleanup_setting`.
- `idle.go` `activityNewest` goes through `findBuilds` with the set, so a busy `node_modules` or `target` counts as activity.
- `auto.go` and `repopass.go` apply the mode (§3.1):
  - `settingsOf(w)` on the builder (§3.1): the applied session's workbench, else the owners' workbenches from `rootOwners` + `activity`, else every workbench of the repository. `passRepo` keeps the list of workbench ids per key instead of the first one only.
  - `Request.KeepWorktrees` (unexported, set only by `autoApply` / `passBatch`): the removal step asks `settingsOf(w)` and keeps a `caches_only` worktree (and its branch) as `cleanup_setting`.
  - A `leave` skip in `sessionPart` (by the session's workbench) and in `passCandidates` (by `settingsOf(w)`).
  - No `finishPending` outside `remove_merged`.
  - The mode re-check in the removal and prune re-checks.
- `reasons.go` adds `ReasonCleanupSetting = "cleanup_setting"`. Its `closeGroups` entry is `GroupKeptOnPurpose`; the close never produces it, but the table must cover every code. `testdata/reason_codes.json` and `outcome_groups.json` are regenerated. `leftWork` treats it as "may change", so the hourly retry picks the session up again once the owner switches back within the 14-day window.

### 4.3 CLI (`cmd/workbench_worktree_cleanup.go`)

`watchtower workbench worktree-cleanup <id>` has these forms:

- No setting flag: print the state. With `--json`, print the object below.
- `--mode remove-merged|caches-only|leave`.
- `--add <path>` / `--remove <path>`: added rows; the CLI is the owner, so `added_by = owner`.
- `--off <kind>` / `--on <kind>`: detected rows.
- `--disk`: §3.4.

At most one write flag is allowed per call. Every write is refused under an agent (`refuseUnderAgent("change the worktree cleanup")`), because agents use the MCP tool. A refusal of an add exits 0 with `--json` and carries `refused: {code, message}`, following the methodology pattern. A database or git failure exits 1 with the error on stderr, and nothing is written.

```json
{"workbench_id":7,"mode":"remove_merged","mode_is_default":true,
 "folders":[
  {"path":".build","source":"detected","label":"Swift package","marker":"Package.swift","enabled":true},
  {"path":"DerivedData","source":"detected","label":"Xcode build","by_content":true,"enabled":true},
  {"path":".derived-mobile","source":"added","added_by":"agent","session":"Phone tabs","added_at":"2026-12-12T10:00:00Z"}],
 "detect_errors":[],
 "refused":null}
```

`--disk --json` prints:

```json
{"worktrees":14,"idle":9,"cache_bytes":33285996544,"total_bytes":50465865728,"partial":false}
```

`WorkbenchCLI.swift` gains `worktreeCleanup(projectID:)`, `setWorktreeCleanup(projectID:, change:)` and `worktreeDisk(projectID:)`.

No tower interface type changes: the Desktop calls the CLI directly, so `make gen-interface` is not affected.

### 4.4 MCP tool (`internal/tools/workbench_cache_folders.go`)

The spec adds a new tool, `set_cache_folder`, with `Surfaces: sessionToolSurfaces` (project surface only, like `record_decision`). Arguments go through `decodeStrict`:

```
{ "action": "add" | "remove", "path": "<relative path>", "reason": "<one sentence>" }
```

- **Why a new tool instead of extending `update_workbench`.** `update_workbench` requires `description` and replaces it. Making that optional changes a shipped contract and its guards (`internal/mcp/workbench_test.go`, `cmd/workbench_brief_test.go`). A separate tool keeps each tool's schema, refusals and `agent_actions` record about one thing.
- **Why project surface only.** The "added by an agent · session X" line names the calling terminal session (`Binding.TerminalSessionID`, title read once at add time). A chat has no session and does not work in worktrees.
- **Validate:** `action` is in the set, and `path` and `reason` are given. There is no `mode` field, and `decodeStrict` refuses unknown fields, so the agent cannot set the mode by any argument.
- **Scope / Execute.**
  - `add` runs `CheckCacheFolderAdd` against the bound workbench's folders and returns the refusal text verbatim as a `ValidationError`; it is the same text the CLI and the screen show. On success it writes `added_by = agent` with `session_label`. A duplicate returns the stored row (`existing: true`).
  - `remove` deletes an `added` row with `added_by = agent` only (`DELETE … WHERE added_by = 'agent'`, one statement, so an owner row is never touched even in a race). Removing a row the owner added is refused with "`<path>` was added by the owner; only the owner removes it, in Project setup". Removing a detected kind name is refused with "detected folders can only be switched off by the owner, in Project setup". Removing a path that is not on the list is `removed: false`, not an error. The CLI (owner, outside an agent) removes any added row.
- **The workbench skill is not edited.** The tool's description teaches it, so no devpack skill version bump is needed.

### 4.5 Desktop

- `ProjectSetupSection` gains `.worktrees`, titled "Worktrees", between `.board` and `.watchman`. `ProjectSetupScreen` stacks the new `ProjectSetupWorktreesSection(vm:projectID:)`, built from DesignKit `SettingsSection` / `SettingRow` as drawn.
- The view model (`WorkbenchesViewModel+WorktreeCleanup.swift`) keeps three in-memory maps: `worktreeCleanup[projectID]`, `worktreeCleanupErrors[projectID]` and `worktreeDisk[projectID]`.
  - Loading reads the CLI JSON when the section appears.
  - A write calls the CLI and replaces the state with the returned JSON. There is no optimistic edit, so the screen always shows what is stored.
  - A refusal shows `refused.message` under the add field and keeps the typed text.
  - A failure shows the Go error and keeps the last stored rows.
  - The disk line loads lazily after the settings, shows "—" while loading or on failure, prefixes "≥" when partial, and is cancelled on leave.
- **Rows.**
  - Detected rows have a ✓/off toggle and no remove button.
  - Added rows read "Added by you · Dec 12" or "Added by an agent · session “X” · Dec 12" and have a ⊖ button.
  - Off rows that are no longer detected show "not detected now".
  - With no rows, the screen shows the empty text from the mockup: "No cache folders found in this project's files. Add one if your build leaves one."
- **Design shots.** The section is registered in `DesignShotCatalog` on fixture data (`acme`), with rows, an empty list and an off row that is not detected now.
- **Mode menu captions:** §8.2.

## 5. Writers and races

### 5.1 The settings (`projects.worktree_cleanup`, `workbench_cache_folders`)

| Writer | Writes | Path |
|---|---|---|
| Owner, Desktop | mode, add, remove, off/on | `WorkbenchCLI` → `watchtower workbench worktree-cleanup` |
| Owner, a Terminal by hand | same | same CLI (refused under an agent marker) |
| Agent | add; remove agent-added rows | MCP `set_cache_folder` |
| Workbench delete | all rows | `ON DELETE CASCADE` |

Each write is a single autocommit statement under the database's `busy_timeout`. Races resolve like this:

- **Same path added twice** (owner and agent, or two agents): `UNIQUE` keeps the first row, its `added_by` and its date. The second writer gets `existed: true` and the stored row back.
- **Add and remove at once:** the later statement wins, and both callers get the state after their own statement. The Desktop re-reads after every write.
- **Mode against anything:** the mode is a separate column and does not conflict with row writes.
- **Agent against an owner's row:** the agent's delete carries `added_by = 'agent'` in its `WHERE`, so it cannot remove a row the owner added, even if the owner re-added the same path a moment before. A path an agent added and the owner later wants to keep stays agent-added (first writer wins); the owner can remove and re-add it to own it.
- **Agent against owner's off:** an agent's add of a kind the owner switched off is refused ("already a detected cache folder"), so the agent cannot override an off.
- **A pass reading while a write commits:** the pass sees the write at its next fresh re-check. A change committed before that re-check wins. A folder that was already renamed into trash when the change commits is finished, because the decision for it was made on the facts before the change.

### 5.2 The worktree folders

| Writer | What it does to a worktree | Serialised by |
|---|---|---|
| Session part of `AutoRun` | removes worktrees and branches (`remove_merged`), prunes caches | repository cleanup lock (tried) |
| Repository pass | same, plus unlock/restore and pending branches | repository cleanup lock (tried), per batch |
| Clean Up screen apply (owner) | removes named items | repository cleanup lock (waits ≤ 5 min) |
| Desktop delete / phone close (`ApplyClose`) | removes and prunes the session's items | repository cleanup lock |
| The owner or an agent building (`swift build`, `npm i`, `cargo build`…) | writes into cache folders | **not locked** |
| git (agent commits, checkouts, `worktree add`) | writes the admin dir and the tree | git's own locks; `internal/workbenchgit` worktree lock for add, remove and prune |

The cleanup writers exclude each other through the repository cleanup lock, unchanged. A build in progress against a prune is covered by the existing rules, which now apply to every kind and every added path:

1. **Before each folder**, `mayPrune` runs on fresh facts: `catchAnyProcess` (any process with its cwd in the worktree or running from it, orphan or not), W6 (a session working in it), W8 (a git operation in progress), and `catchPruneIdle`. A locked worktree, and every worktree in the repository pass, must be 72 h idle. The idle measure now counts the new kinds' directory mtimes, so a running `npm i` or `cargo build` makes the worktree active.
2. **Last check, then rename-then-remove.** `lastCheck` runs right before the move. The folder is renamed into a fresh, marked trash folder in one `rename(2)`. A build that starts after the rename recreates its folder and is not affected. A build that was writing during the rename writes into the trash and loses that output, which its next run rebuilds. This is the same exposure as today's `.build` prune.
3. **A build running from outside the worktree** (absolute paths, cwd elsewhere) is not seen by the process scan. The session part prunes only after the session ended. The repository pass, and the session part for locked worktrees, also require 72 h idle. This is the known limit of #2131/#2402, unchanged.

**Settings against a pass under D12.** A worktree's settings come from its owner session's workbench. If a session moves between workbenches (no code in `internal/db` updates a session's workbench after creation) or an owner row is added while a repository pass runs, the pass sees the new owner at its next batch (`loadOwners` runs per plan); a worktree already re-checked under the old answer finishes its step.

**Who wins:** a build that is visible at the last re-check keeps the folder. A build that starts after the rename keeps its new folder.

## 6. Failure modes and their tests

Every new path is listed below with what happens when the host or app closes, when it fails part-way, and on restart.

| # | Path | Failure | What happens | Test (task) |
|---|---|---|---|---|
| F1 | Migration 00233 | crash or error part-way | goose's single transaction rolls back the ALTER and the CREATE together, and the next open runs it again | `TestMigration00233_UpDownRoundTrip` (T1) |
| F2 | Settings write (any writer) | the app or the CLI is killed mid-statement; disk error | SQLite rolls the statement back and the old value stays. The CLI exits 1 and writes nothing. The screen re-reads on its next appearance | `TestWorktreeCleanup_FailedWriteLeavesTheOldValue` (T1), `TestWorktreeCleanupCmd_FailedWriteExitsNonZeroAndChangesNothing` (T5), `testFailedWriteShowsTheErrorAndKeepsTheStoredRows` (T7) |
| F3 | Desktop closes during a CLI write | the result never reaches the screen | the change either committed or did not; on the next launch the section reads the stored state | `testReopenShowsTheStoredState` (T7) |
| F4 | MCP `set_cache_folder` | the server dies after the insert | the row stands; the agent's retry gets `existing: true` | `TestSetCacheFolder_RetryReturnsTheStoredRow` (T6) |
| F5 | Add-time git check | git fails or times out | refused with `check_failed` ("git could not be asked whether … is ignored"); nothing is written | `TestCacheFolderAdd_GitFailureRefusesAndWritesNothing` (T2) |
| F6 | Settings read in an automatic apply | DB read fails | session part: that session is skipped and counted as a failure. Repository pass: the repository is skipped and counted. Nothing is removed or pruned. The next pass retries | `TestProj18_SettingsReadFailureRemovesNothing` (T4) |
| F7 | Settings read in an explicit apply | DB read fails | the apply fails with the error before any removal. A delete keeps the session row, as any failed cleanup does today | `TestProj18_SettingsReadFailureFailsTheExplicitApply` (T3) |
| F8 | Prune of a new kind or an added folder | daemon or host killed after the rename, mid-`RemoveAll` | a marked trash folder is left, and a later prune finishes it, moved folder first and marker last | `TestProj18_InterruptedPruneOfANewKindIsFinishedLater` (T3) |
| F9 | Trash leftover whose added row was removed meanwhile | — | still finished: the marker proves it is ours | `TestProj18_TrashOfARemovedRowIsStillFinished` (T3) |
| F10 | Mode or list changed mid-apply | owner switches to `leave` while the pass runs | the next re-check stops the apply (`check_failed`, rest `not_attempted`). A folder already in trash is finished | `TestProj18_ModeChangedMidApplyStopsTheNextStep`, `TestProj18_ModeChangedMidApplyStopsTheNextPrune` (T4), `TestProj18_ListChangeIsSeenByTheNextRecheck` (T3) |
| F11 | Build in progress during a prune of a new kind | the process cwd is in the worktree | `catchAnyProcess` keeps it | `TestProj18_BuildInANewKindKeepsItsFolder` (T3) |
| F12 | Build started between the ls-files and the move | — | `lastCheck` (and quiet or live re-reads) stops it; a build that starts after the move is unaffected | `TestProj18_BuildStartedDuringThePruneOfANewKindStops` (T3) |
| F13 | Daemon restart | — | settings persist; `PassRotation` restarts from the first repository (today); a `leave` session is still due later | `TestProj18_LeaveEverythingSkipsTheSessionPass` (also asserts no saved result) (T4) |
| F14 | `--disk` over budget or a walk fails | — | `partial: true` with what was counted, exit 0; the screen shows "≥". Nothing is written | `TestWorktreeCleanupCmd_DiskOverBudgetIsPartial` (T5), `testDiskLineShowsPartial` (T7) |
| F15 | Detection fails in one folder | git fails | `detect_errors` names the folder, the other folders' rows still show, and nothing is written | `TestWorktreeCleanupCmd_DetectionErrorIsNamed` (T5) |
| F16 | Workbench deleted during an agent add | FK violation | the tool returns an error and nothing is stored | `TestSetCacheFolder_DeletedWorkbenchIsAnError` (T6) |
| F17 | Owner re-adds a path while an agent removes it | race between the two statements | the agent's `DELETE … WHERE added_by='agent'` never matches the owner's row; the owner's row stands | `TestCacheFolders_AgentRemoveNeverTakesAnOwnersRow` (T1) |
| F18 | Owner sessions unreadable in the repository pass | `loadOwners` fails | the plan fails as today (`errLiveUnreadable`); nothing is removed or pruned, the next pass retries | existing `TestProj18_SessionApplyPruneGoesOnAfterAnUnreadableRead` stays; new `TestProj18_OwnerReadFailureUsesNoSettings` (T4) |

## 7. Promises → tasks → tests

| # | Promise | Task | Test(s) |
|---|---|---|---|
| P1 | The default mode is today's behaviour; a workbench with no setting row behaves exactly as now | T1, T3 | `TestWorktreeCleanup_DefaultIsRemoveMerged`; every existing `TestProj18_*` passes unchanged |
| P2 | `caches_only` keeps worktrees and branches the passes would remove (`cleanup_setting`) and prunes their caches | T4 | `TestProj18_CachesOnlyKeepsAMergedWorktreeAndDropsItsCaches`, `TestProj18_CachesOnlyKeepsAMergedBranch` |
| P3 | `leave` makes the automatic passes touch nothing in the workbench | T4 | `TestProj18_LeaveEverythingSkipsTheSessionPass`, `TestProj18_LeaveEverythingSkipsTheRepositoryPass` |
| P4 | Explicit delete, phone close and the Clean Up screen ignore the mode | T4 | `TestProj18_ExplicitDeleteIgnoresTheMode`, `TestProj18_ApplyCloseIgnoresTheMode`, `TestProj18_SweepIgnoresTheMode` |
| P5 | A worktree with an owning session follows that session's workbench; one with no session gets the strictest mode and the union of the repository's workbenches' cache lists | T4 | `TestProj18_OwnedWorktreeFollowsItsSessionsWorkbench`, `TestProj18_UnownedWorktreeTakesTheStrictestMode`, `TestProj18_UnownedWorktreeUsesTheUnionOfLists`, `TestProj18_OwnersInTwoWorkbenchesTakeTheStrictest` |
| P5a | Pushed-unmerged unlocked worktrees go and locked ones wait for merge, under `remove_merged`, as today | T4 | existing `TestProj18_MergedAndPushedWorkIsRemoved` and the W3 locked tests, unchanged |
| P5b | An ignored file outside the cache set still keeps the worktree (#1878) | T3 | existing `TestProj18_IgnoredPlanLedgerKeepsTheWorktree` unchanged; new `TestProj18_UndeclaredJunkFolderKeepsTheWorktreeUntilDeclared` |
| P5c | A worktree skipped by `leave` past the 14-day window is cleaned by the repository pass once the mode returns | T4 | `TestProj18_LeaveOverTheWindowIsCleanedByTheRepositoryPass` |
| P6 | Pending branches are finished only under `remove_merged` | T4 | `TestProj18_PendingBranchesWaitOutsideRemoveMerged` |
| P7 | `cleanup_setting` is retried hourly within the window | T4 | `TestLeftWork_CleanupSettingIsRetried`; `TestCloseOutcomeGroupsCoverEveryReasonCode` (updated fixture) |
| P8 | A detected kind's ignored folder, beside its marker, is a cache: W10 lets the worktree go and the prune drops it | T3 | `TestProj18_DetectedKindBesideItsMarkerIsACache`, `TestProj18_PruneDropsEveryDetectedKind` |
| P9 | A kind name without its sibling marker is not a cache | T3 | `TestProj18_KindWithoutItsMarkerKeepsTheWorktree` |
| P10 | A switched-off kind is work: it keeps the worktree and is never pruned | T3 | `TestProj18_SwitchedOffKindKeepsTheWorktreeAndItsFolder` |
| P10a | An added path whose last element is a switched-off kind is work too (the off wins): W10 keeps the worktree, the prune leaves the folder | final review | `TestProj18_AddedPathOfASwitchedOffKindIsWork` |
| P11 | An added folder is a cache only at its exact path, through real directories | T3 | `TestProj18_AddedFolderIsACacheOnlyAtItsPath`, `TestProj18_AddedFolderThroughASymlinkIsNotTouched` |
| P12 | An added folder holding tracked or unignored files, a `.git`, a ledger or `.env*` is kept at prune time | T3 | `TestProj18_AddedFolderGitTracksIsKept`, `TestProj18_AddedFolderHoldingAPlanLedgerIsKept` |
| P13 | The add is refused unless the path is relative, inside, not protected, ignored and untracked; the same text reaches the CLI, the screen and the agent | T2, T5, T6, T7 | `TestCacheFolderPath_RefusesAbsoluteDotDotAndEmpty`, `TestCacheFolderPath_RefusesProtectedNames`, `TestCacheFolderAdd_RefusesTrackedOrUnignored`, `TestWorktreeCleanupCmd_AddRefusalTextIsTheEngines`, `TestSetCacheFolder_RefusalTextMatchesTheCLI`, `testAddRefusalShowsTheGoText` |
| P14 | Detection reads tracked markers at any depth, in every folder of the workbench | T2, T5 | `TestDetectCacheKinds_FromTrackedMarkersAtAnyDepth`, `TestDetectCacheKinds_NonGitFolderDetectsNothing`, `TestWorktreeCleanupCmd_JSONShapeForTheDesktop` (golden) |
| P15 | Detected rows cannot be removed, only switched off; an off row stays visible | T5, T7 | `TestWorktreeCleanupCmd_OffRowShownWhenNotDetected`, `testDetectedRowHasNoRemoveButton` |
| P16 | Added rows show who and when; an agent row names its session | T1, T6, T7 | `TestCacheFolders_AddKeepsTheFirstWriter`, `TestSetCacheFolder_AddNamesTheSession`, `testAddedRowReadsWhoAndWhen` |
| P17 | The agent can change only added rows: no mode, no detected switch | T6 | `TestSetCacheFolder_HasNoModeArgument`, `TestSetCacheFolder_CannotRemoveADetectedKind`, `TestSetCacheFolder_CannotOverrideAnOff`, `TestSetCacheFolder_CannotRemoveAnOwnersRow`, `TestSetCacheFolder_RemovesAnotherAgentsRow`, `TestWorktreeCleanupCmd_OwnerRemovesAnAgentsRow` |
| P18 | The tool is on the project surface only | T6 | `pinProjectSurface` in `cmd/actions_registry_test.go` (lists extended) |
| P19 | CLI writes are refused under an agent | T5 | `TestWorktreeCleanupCmd_WritesRefusedUnderAnAgent` |
| P20 | Concurrent writers never lose a row | T1 | `TestCacheFolders_ConcurrentAddAndRemoveSerialise` |
| P21 | Re-checks see current settings; a mode change stops the next step, and a switch to `leave` stops the next cache prune (`mayPrune`) | T3, T4 | `TestProj18_ListChangeIsSeenByTheNextRecheck`, `TestProj18_ModeChangedMidApplyStopsTheNextStep`, `TestProj18_ModeChangedMidApplyStopsTheNextPrune` |
| P22 | New kinds count as activity for the 72 h idle rule | T3 | `TestProj18_ActivityInANewKindKeepsTheWorktreeBusy` |
| P23 | The prune of new kinds is crash-safe (trash and marker) | T3 | `TestProj18_InterruptedPruneOfANewKindIsFinishedLater`, `TestProj18_TrashOfARemovedRowIsStillFinished` |
| P24 | A build in progress keeps its folder | T3 | `TestProj18_BuildInANewKindKeepsItsFolder`, `TestProj18_BuildStartedDuringThePruneOfANewKindStops` |
| P25 | "On disk" counts worktrees, idle, caches and total; partial on budget | T5, T7 | `TestWorktreeCleanupCmd_DiskCountsWorktreesIdleAndCaches`, `TestWorktreeCleanupCmd_DiskOverBudgetIsPartial`, `testDiskLineShowsPartial`, `testDiskLineLoadsLazilyAfterTheSettings` |
| P26 | Section order: Workflow, Board, Worktrees, Watchman; Clean Up… opens the Clean Up screen | T7 | `testTheFourSectionsInOrder`, `testCleanUpButtonOpensTheCleanupScreen` |
| P27 | Settings failures fail closed (F2–F7, F14–F16) | T1–T7 | the §6 tests |
| P28 | No new git run carries a force flag, a fetch or a prune | T2, T3 | `TestProj18_NoForceNoFetchAnywhere` (unchanged, covers the new sources) |
| P29 | `.next` and Maven `target` are caches beside their marker; `dist` is not a kind | T2, T3 | `TestDetectCacheKinds_NextAndMaven`, `TestProj18_PruneDropsEveryDetectedKind` (cases), `TestProj18_DistIsNotACacheUnlessDeclared` |
| P30 | Process holding is unchanged: a process anywhere in the worktree keeps its caches | T3 | existing `TestProj18_BuildOfAWorktreeInUseStays`; `TestProj18_BuildInANewKindKeepsItsFolder` |

## 8. UI copy

### 8.1 Refusal texts (Go constants, `cachefolders.go`)

| Code | Text |
|---|---|
| `empty` | Give a folder inside the worktree, like .cache. |
| `absolute` | Give a folder inside the worktree, like .cache — not an absolute path. |
| `outside` | A cache folder stays inside the worktree: “..” is not allowed. |
| `protected` | `<name>` is never a cache: it can hold unsaved work. |
| `already_detected` | `<name>` is already a detected cache folder. |
| `tracked` | git tracks files in `<path>`. Only folders git ignores can be caches. *(mockup text)* |
| `not_ignored` | git does not ignore `<path>`. Only folders git ignores can be caches. |
| `no_repository` | None of this workbench's folders is a git repository, so nothing can be a cache. |
| `check_failed` | git could not be asked whether `<path>` is ignored: `<error>`. Nothing was saved. |

### 8.2 Mode captions (D9, D11; differ from the approved mockup)

**These captions differ from the text approved in ask #2534.** The approved caption for the default mode says "Unmerged: only its caches go, once it has been idle 3 days", and the one for Leave everything says "Nothing is removed on its own; use Clean Up…". Today's engine, which this spec keeps, drops an unlocked kept worktree's caches when its session ends; only a locked worktree, or one reached by the repository pass, waits 3 idle days. It also removes a pushed, unmerged worktree (D11). And a Desktop delete still removes the worktree under Leave everything (D6). The captions are corrected so none of them promises what the engine does not do:

- **Remove merged, drop caches:** "Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, or after 3 idle days for a locked worktree or one with no session."
- **Drop caches only:** "Worktrees stay; their caches go when the session ends."
- **Leave everything:** "Nothing is removed automatically. Delete and Clean Up… still work."

The section caption "Only folders git ignores are ever deleted." stays. The mockup in `docs/design/mockups/worktree-cleanup/` is not edited: it records what was approved. The Desktop task (T7) uses these captions, and the spec review shows the difference to the owner.

## 9. Guard tests

Every test below was found by grepping the touched files and functions. None is weakened. A test that must change only gains cases or counts. A fixture whose expectation would flip because of a new kind (for example an existing fixture with an ignored `target/` next to a `Cargo.toml` that today keeps its worktree) is a behaviour change. Such a case is listed in the amendment and needs the owner's approval; it is never edited quietly.

| Guard | Reads | Will it fail? | Fix |
|---|---|---|---|
| `internal/sessioncleanup` `TestProj18_NoForceNoFetchAnywhere` + `assertNoForceInSources` | every non-test source of the package | No, if the new code uses only `check-ignore` and `ls-files`. The test covers `cachefolders.go` too. The word "prune" appears in identifiers today and the test checks git argv tokens. | none |
| `TestProj18_*` in `builds_test.go` (18), `ignored_test.go` (12), `auto_test.go` (13), `repopass_test.go` (15), `idle_test.go`, `nested_test.go`, `apply_test.go`, `plan_test.go`, `close_test.go`, `followups_test.go`, `leftovers_test.go` and the rest (141 `TestProj18_` functions in `internal/sessioncleanup`, `internal/workbenchgit`, `cmd`) | `catches.go`, `ignored.go`, `builds.go`, `idle.go`, `auto.go`, `repopass.go` | Compile only: every fake `Store` must implement `WorktreeCleanup`. Behaviour must not change under the default settings (P1). The implementer greps each fixture for `node_modules`, `target`, `.venv`, `.pytest_cache`, `.gradle`, `build` beside a marker, and lists any flip in the amendment. | Fakes return the default settings. No assertion is edited. |
| `TestProj18_CacheNamesCountOnlyAsRealFolders`, `TestProj18_IgnoredPlanLedgerKeepsTheWorktree` | `cacheAt` | No. The #1878 guard is kept on purpose (D10): an ignored ledger outside the cache set still keeps the worktree | New cases go in new tests (P9–P12, P5b), not into these |
| `TestProj18_MergedAndPushedWorkIsRemoved`, the W3 locked tests (`TestProj18_IdleLockedWorktreeLosesItsBuild`, `…LockedWorktreeBuildStaysAtSessionEndUntilIdle`) | W7 `catchUnpushed`, W3 `catchLocked` | No: merge/push rules unchanged (D11) | none |
| `TestProj18_BuildOfAWorktreeInUseStays`, `TestProj18_AutoCleanupKeepsWhatIsInUse` | `catchAnyProcess`, `OrphansIn` | No: process holding unchanged (D13, D14) | none |
| `repopass_test.go` (`TestProj18_RepositoryPass*`, `TestProj18_RecentOwner*`), `followups_test.go`, `pending_test.go` | `passRepos`, `passRepo`, `passCandidates`, `catchRecentOwner` | No: `passRepo.workbenchID` becomes the list `workbenchIDs`, but the `passRepo{…}` literals in `followups_test.go` and `pending_test.go` never set it, so they compile unchanged. Behaviour under default settings is unchanged | none; no assertion edited |
| `TestFindBuildDirs_MarkedTrashOnly`, `TestFinishTrash_InterruptedDeleteIsFinishedLater`, `TestPrune_TrashOfADotNameIsNoLeftover`, `TestLeftovers_BuildTrashIsNotALeftoverTrash` | `isTrashLeftover`, `trashMarkerOf` | No: old marker bodies are still accepted | Add new-kind cases in new tests |
| `TestCloseOutcomeGroupsCoverEveryReasonCode`, `TestReasonCodesFixture` | `reasons.go`, `testdata/reason_codes.json`, `outcome_groups.json` | Yes, until the new code is in both fixtures | Add `cleanup_setting` to `closeGroups`, regenerate `reason_codes.json` (`-update`), add it to `outcome_groups.json` |
| Desktop `SessionCloseOutcomeGroupsTests`, `SessionAutoCleanupOutcomeTests` | the two JSON fixtures, `SessionAutoCleanupOutcome.swift` | Yes, until the Swift group table has the code | Add the code to `SessionAutoCleanupOutcome.group(reason:)` and its text to `SessionCleanupPresentation`; the Kit's `CleanupReasonText` gets words (`make kit-test FILTER=SessionCloseResultTests`) |
| Desktop `testProj18_BackgroundApplyHasNoItemFilter`, `testProj18_FailedCleanupKeepsTheSessionRow`, `testProj18_LeftoverNeedsItsOwnTick` | delete and Clean Up paths | No: explicit paths are unchanged | none |
| `cmd/workbench_cleanup_golden_test.go` (`TestCleanupCmd_StreamGoldenForTheDesktop`, `…LeftoverLinesGolden`, `…LeftoverApplyStreamGolden`), `TestCleanupRequest_PruneBuildsOnlyForAnUnnamedApply`, `cmd/workbench_cleanup_auto_test.go`, `cmd/workbench_cleanup_folders_test.go` | `cmd/workbench_cleanup*.go` | No: the stream shape is unchanged, and the fixtures have no setting rows | none; if a golden fixture holds a new kind, see the first paragraph of this section |
| `internal/db` `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | `schema.sql`, migrations | Yes (new table and column) | Add the table and regenerate with `-update` (CLAUDE.md) |
| `cmd/actions_registry_test.go` `pinProjectSurface` | the tool registry per surface | Yes (unknown workbench tool) | Add `set_cache_folder` to `workbenchTools` and to `projectOnly` |
| `internal/tools/workbench_names_test.go` `TestCanonicalToolName_MapsTheRenamedWorkbenchTools` | `WorkbenchTools` count (26) | Yes | 27, and the comment gains "plus set_cache_folder since 2026-12-…" |
| `internal/tools/workbenches_test.go` (smuggled `project_id` table) | workbench tool args | No | Add a row for the new tool (a `workbench_id` or `mode` field is refused) |
| `internal/mcp/workbench_test.go`, `cmd/workbench_brief_test.go`, `internal/devpack/workbench_test.go` (`TestProjectSkillTeachesEveryProjectTool`), chat contract goldens (`internal/chat/testdata/actions_contract_*.txt`, `system_prompt_main.golden`, `AgentToolsContract.swift`) | `update_workbench`, skill body, chat tool lists | No: `update_workbench` is unchanged, the skill is not edited, and the tool is not on chat surfaces | none |
| `WatchtowerDesktop/Tests/ProjectSetupScreenTests.testTheThreeSectionsInOrder` | `ProjectSetupSection.allCases` | Yes | Renamed `testTheFourSectionsInOrder`, asserting `[.workflow, .board, .worktrees, .watchman]` (not a PROJ guard; it gains a case) |
| `docs/guide` `guide_test.go` (8192 bytes without learn cards) | the guide page | Possibly | If `worktrees-and-cleanup.md` would exceed the limit, the new part goes into a sibling page linked from it |
| `make gen-interface-check` | `internal/tower/api` | No: no tower API type changes | none |

## 10. Docs

- `docs/features/workbench.md`: a new bullet after the #2632 / #2404 cleanup bullets, "Worktree cleanup settings (2026-12, target #2987, PROJ-18 amended)", covering the column and table, `cacheKinds`, `CacheSet`, `KeepWorktrees` / `cleanup_setting`, the shared-repository rule, the CLI verb, the MCP tool, the Desktop section, and the known limits (§12).
- `docs/features/README.md`: the workbench summary line names `worktree_cleanup`, `workbench_cache_folders`, `set_cache_folder` and `workbench worktree-cleanup`.
- `docs/guide/features/workbench/worktrees-and-cleanup.md`: a "Choose how a workbench cleans up" part covering the three modes, cache folders (detected, switched off, added; why a folder is refused) and the disk line, following `docs/guide/WRITING.md`. Run `go test ./docs/guide`.
- `docs/inventory/README.md`: the Workbench row lists `cmd/workbench_worktree_cleanup.go`, `internal/db/worktree_cleanup.go`, `internal/db/migrations/00233_worktree_cleanup.sql`, `internal/sessioncleanup/cachefolders.go` and `internal/tools/workbench_cache_folders.go` under PROJ-18.

## 11. Inventory amendment (PROJ-18)

This changes PROJ-18 behaviour. W10's cache list is no longer fixed, the prune deletes more kinds, and the automatic passes depend on a per-workbench mode. The following text is added to `docs/inventory/workbench.md` after the 2026-12-12 amendment. It needs the owner's approval in the spec review:

> *2026-12-xx amendment (target #2987, **owner decisions in the 2026-12-13 conversation, design approved in ask #2534**, spec `docs/superpowers/specs/2026-12-13-worktree-cleanup-settings-design.md`):*
> - **Mode.** `projects.worktree_cleanup` (NULL = `remove_merged`) governs only the daemon's automatic passes. `caches_only` keeps every worktree and branch they would remove, as `cleanup_setting`, and prunes the caches of those worktrees under the prune rules above. Pending branches are finished only when every workbench of the repository is `remove_merged`. `leave` skips the workbench's sessions in the session part and its worktrees in the repository pass. A worktree a session recorded follows that session's workbench (mode and cache folders) on every path; a worktree recorded by sessions of several workbenches takes the strictest of their modes and the union of their lists. A worktree no session recorded, or one an owner of which has lost its activity row or its workbench, also follows more workbenches: in the repository pass every workbench whose folders are in its repository, with the strictest mode (`leave` > `caches_only` > `remove_merged`) and the union of the cache lists (a detected kind is off only if every one switched it off; an added path counts if any one lists it); in the owner's sweep the sweeping workbench and the workbenches of the sessions that recorded a listed worktree. Merge/push rules (W3, W7), the #1878 ignored-files rule outside the cache set, and process holding are unchanged. The mode is re-read in every re-check, the cache prune's `mayPrune` included; a change stops the apply at the next step (`check_failed`), and a switch to `leave` stops the next prune (a switch to `caches_only` does not, since caches are still pruned under it). A Desktop delete, the phone's close and the Clean Up screen ignore the mode.
> - **Cache folders.** A git-ignored path is not work only inside a real directory that is one of:
>   - a built-in W10 name (`Pods`, `.swiftpm`, root `build/`, unchanged; it only stops keeping the worktree, the prune deletes enabled kinds and added rows only);
>   - an enabled kind of `cacheKinds` (`.build` and DerivedData as before; `node_modules`, `target` (Rust or Maven), `.next`, `.venv`, `.pytest_cache`, `.gradle`, `build` only beside their marker file in the same parent);
>   - a folder in `workbench_cache_folders` at its exact relative path, reached through real directories only.
>
>   A kind the owner switched off is work, and so is an added path whose last element is such a kind. The build prune deletes the enabled kinds and the added folders under every rule above (fresh re-check, ignored-only `ls-files`, no foreign `.git`, no worktree inside, trash and marker). An added folder is also kept when it holds `.git`, `.superpowers`, `.watchtower` or `.env*` anywhere inside. An added path must be relative, inside the worktree, and free of protected elements. When it is added it must be ignored in one of the workbench's git folders and tracked in none. The owner adds through the CLI or Desktop, and an agent through `set_cache_folder`, which cannot change the mode or a detected kind and removes only rows an agent added.
> - **Placed-session exit cleanup.** It is an automatic path and follows the mode through `workbench cleanup --automatic` (session plan or apply only; refused with `--sweep` and with `--apply` without `--item`); the branch of a kept worktree reports `checked_out`.
> - **Guards.** Every existing PROJ-18 guard is unchanged, apart from the fixtures listed here (none expected). New: the §7 tests named `TestProj18_*` in this spec.

## 12. Known limits (v1)

- `holdsForeignGit` walks a large `node_modules` within the 20 s budget. Over budget, the folder is kept, so a very large `node_modules` may never be pruned. This fails closed.
- A build that writes into a worktree from outside it, with absolute paths, is not seen by the process scan (as today).
- Detection lists only kinds in `cacheKinds`. Any other ecosystem's cache is added by hand or by an agent.
- The disk line is computed per view and is not cached. It counts allocated bytes; APFS clones (a `.build` seeded with `cp -cR`) are counted in full, so a prune may free less than the line suggests (§3.6 C7).
- **Process holding (D13).** Any process whose cwd or executable is inside a worktree keeps the worktree and all its caches; a current-user process whose cwd lsof cannot read keeps every worktree for that pass (`OrphansIn`). A forgotten shell or dev server therefore blocks the prune. Changing that (signalling, ignoring idle shells, narrowing to the cache folder) is a separate target #2999; D14 explains why this spec does not narrow it.
- **Worktrees outside `.claude/worktrees`** with no session are never reached by the automatic passes (§3.6 C1): such a checkout may be one the owner made by hand. The Clean Up screen lists them.
- **72 h idle** in the repository pass (§3.6 C4) keeps a lane touched every couple of days; that is the guard for a build in use.
- **`dist`, `out` and other ambiguous output folders** are not detected kinds (D15): they are often committed or hand-made release output and no marker tells a cache apart. A project adds them by hand.

## 13. Open questions

- **Captions differ from the approved mockup (D9, §8.2).** Decided in review round 1: keep the engine's timing and correct the captions. Listed here only so the owner sees the difference at spec review.

No other open question.

## 14. Proposed task breakdown

| Task | Scope | Depends on | Checks it runs |
|---|---|---|---|
| T1 | Migration 00233, `schema.sql`, goldens, Desktop test schema, `internal/db/worktree_cleanup.go` with tests, including the agent-only delete (F1, F2, F17, P1, P16, P20) | none | `go test ./internal/db` |
| T2 | `internal/sessioncleanup/cachefolders.go`: `cacheKinds` (with `.next` and Maven `target`), path checks, add check (git), detection, refusal texts (P13, P14, P29, F5) | none | `go test ./internal/sessioncleanup -run 'CacheFolder\|DetectCacheKinds\|NoForce'` |
| T3 | Engine: `Store.WorktreeCleanup`, `CacheSet` in W10, `findBuilds`, prune, idle, trash; fakes updated (P5b, P8–P12, P21–P24, P29, P30, F7–F12) | T1, T2 | `go test ./internal/sessioncleanup`, `go test ./cmd -run 'Cleanup'` |
| T4 | Engine: `settingsOf(w)` (session's workbench, else owners', else strictest across the repository), mode in `AutoRun` and the repository pass, `passRepo` workbench list, the mode in the prune re-check (`mayPrune`, builds.go), `KeepWorktrees`, `cleanup_setting` (Go + JSON fixtures + Desktop / Kit tables), `leftWork` (P2–P7, P5a, P5c, F6, F10, F13, F18) | T3 | `go test ./internal/sessioncleanup ./internal/daemon`, `go test ./cmd -run 'Cleanup'`, `make test-swift FILTER='SessionCloseOutcomeGroupsTests\|SessionAutoCleanupOutcomeTests'`, `make kit-test FILTER=SessionCloseResultTests` |
| T5 | CLI `workbench worktree-cleanup` (read, writes, `--disk`, JSON golden; the owner removes any added row) (P13–P15, P17, P19, P25, F2, F14, F15) | T1, T2, T3 | `go test ./cmd -run 'WorktreeCleanupCmd'` |
| T6 | MCP `set_cache_folder` (remove only agent rows) + registry pins (P16–P18, F4, F16, F17) | T1, T2 | `go test ./internal/tools ./internal/mcp`, `go test ./cmd -run 'Registry\|Actions'` |
| T7 | Desktop: section, VM, `WorkbenchCLI`, models, the §8.2 captions, design shot (P13, P15, P16, P25, P26, F2, F3, F14) | T5 | `make test-swift FILTER='ProjectSetupScreenTests\|WorktreeCleanupSettingsTests'`, `make lint-swift`, `make desktop-shots` |
| T8 | Docs: feature note, README summary, guide page, inventory README row, PROJ-18 amendment text (after owner approval) | T3–T7 | `go test ./docs/guide` |

T1 and T2 can run in parallel lanes. T5 and T6 can run in parallel after T3 (T6 needs only T1 and T2). The full gate runs once at the end (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`).

## 15. Amendments after implementation

Amended 2026-12-14 (implementation, T1 to T7). Each bullet replaces or adds to the text it names.

- **§4.1/§5.1, "one statement".** The cache-folder add runs its `INSERT … ON CONFLICT` and the read-back in one short write transaction, not as two autocommit statements: a same-path race test showed the autocommit pair loses the row to a concurrent remove (T1 ruling).
- **§4.1, collation.** `workbench_cache_folders.path` is `COLLATE NOCASE` (T1 ruling), so two paths that differ only in case are one row.
- **§3.1 and F10, a stop during the cache prune.** A change of mode during the cache prune (`mayPrune` re-reads the mode and returns `errSettingChanged` after a switch to `leave`) halts the apply but keeps the prune's own reason and `BuildError`; it is not recorded as `check_failed`, because the prune is not an item of its own and `check_failed` would move a kept worktree out of "kept on purpose" (T4 ruling). The re-checks before a worktree or branch removal still record `check_failed`.
- **§8.1, refusal texts.** The shipped constants (`internal/sessioncleanup/cachefolders.go`) match the table, with the placeholders written bare (no backticks), and add one code: `trash_name`, "`<path>` cannot be a cache folder: its name has “*” or “.removing-by-watchtower-” in it." The agent's two removal refusals, "detected folders can only be switched off by the owner, in Project setup" and "`<path>` was added by the owner; only the owner removes it, in Project setup", are constants there too.
- **Reason phrase.** The `cleanup_setting` reason reads "kept by this workbench's cleanup setting" in Go (`reasonPhrases`) and in Swift.
- **Known limits (adds to §12).** An idle walk or W10 scan over a very large `node_modules`, `target` or `.venv` may run past its budget; the worktree is kept (fails closed). An off row for a kind name a later version dropped cannot be cleared with `--on` or `--remove` (cross-version only). The cache-folder path is matched case-insensitively (`COLLATE NOCASE`): on a case-sensitive volume two folders differing only in case are one row. On the Desktop an off row of an unknown kind shows with its raw name, and switching it on sends `--on=<raw name>`. The CLI's git reads during a cache-folder add have no deadline of their own. A worktree no session recorded follows only the workbenches whose folders are in its repository; when a pass cannot read every workbench's folders, it treats such a worktree as `leave` (kept).
- **§3.1/§11, the placed-session exit cleanup follows the mode (source: controller ruling in the Task 8 review, recorded as a session decision).** The Desktop's cleanup of a placed session whose agent exited is an automatic path. `workbench cleanup` gets `--automatic` (`Request.Automatic`; `keepWorktrees` stays the daemon's unexported flag, both read through `automatic()`): session plan and apply only, refused with `--sweep` ("--automatic is a session's cleanup: the owner's sweep ignores the cleanup mode") and with `--apply` without `--item` ("--automatic --apply applies only named items: pass --item"). Plan and apply are two runs and each reads the mode, so the apply's read wins; an unreadable setting fails closed. Under `caches_only` and `leave` the worktree is kept as `cleanup_setting`; its branch is kept as `checked_out`, because its worktree stays. Guards: `TestProj18_PlacedExitCleanupFollowsTheMode`, `TestProj18_PlacedCleanupWithoutAutomaticIgnoresTheMode`, `TestProj18_PlacedExitApplyRereadsTheMode`, `TestProj18_PlacedApplyFailsClosedOnUnreadableSettings`, `TestProj18_CleanupAutomaticFlag`, and the Swift `testAutomaticCleanupArgumentsCarryTheFlag` and `testPlacedExitCleanupIsAutomatic`.
- **§3.2, a switched-off kind and the built-in `build/`.** A root `build/` stays a cache whatever the `build` kind's switch (`cacheAt`). An added folder matches by its exact spelling while the stored row is case-insensitive.
- **Final whole-branch review fixes.** An added path whose last element is a switched-off kind is work in W10 and the prune (`CacheSet.isAdded`, P10a). The prune runs `holdsForeignGit` again right before each folder's delete, so a repository or protected file that appeared after the first scan keeps the folder (`TestProj18_ProtectedFileAppearingBeforeThePruneKeepsTheFolder`). A worktree's cache bytes in `--disk` are clamped to its total (each size dedups hard links within its own folder only). `workbench cleanup` also refuses a database without migration 00233, with the same upgrade message as `workbench worktree-cleanup` (`openCleanupDB` now holds both checks).
