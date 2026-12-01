# Instant Session Start Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A new workbench session that needs a worktree claims a pre-made spare instead of running `git worktree add` and `claude mcp add` on the click path.

**Architecture:** `workbenchgit` gains a spare worktree per workbench (build, ready marker = `git worktree lock` reason, claim, repair). `sessionstart.Start` claims it under the existing placement lock and, after a listed start, spawns a detached `watchtower workbench worktree spare` that builds the next one in the background band. `devpack` stops re-adding/removing the Claude `local` MCP registration from a linked worktree (Claude keys it under the main checkout).

**Tech Stack:** Go 1.26 (cmd, internal/workbenchgit, internal/sessionstart, internal/devpack, internal/sessioncleanup), git CLI, SwiftUI Desktop (one label).

**Spec:** `docs/superpowers/specs/2026-12-01-instant-session-start-design.md` (approved, ask #2025)

## Global Constraints

- Spare path `<top>/.claude/worktrees/spare-<workbenchID>`, branch `wt/spare-<workbenchID>`.
- Ready marker: `git worktree lock --reason "watchtower spare <workbenchID> ready"` — exact string.
- Claim: `unlock` → `checkout -q -B wt/<slug> <folder HEAD>` → `worktree move` → `branch -D wt/spare-<id>` → `includeInto` → install files-only. No `--force` anywhere (PROJ-18 `TestProj18_PlacementNeverForcesOrDiscards`).
- Base = the home folder's `HEAD` (no fetch).
- Prep: non-blocking flock `<dir of db>/workbench-<id>.spare.lock`; `spareStartDelay = 30 * time.Second` (test seam, 0 in tests); `setpriority(PRIO_DARWIN_PROCESS, 0, PRIO_DARWIN_BG)` on darwin.
- Prep takes the placement lock (`sessionstart.PlacementLockPath`) only for the repair scan and the final `lock`.
- Tests never wait on wall-clock time; processes spawned by tests are reaped in `t.Cleanup`; packages creating git repos call `gittest.DisableBackgroundGit()` in `TestMain` (most already do).
- Inner loop only per task (`go test ./internal/<pkg>`, `make lint-diff`; Swift: `make test-swift FILTER=…` + `make lint-swift`). Full gate once before merging the umbrella.
- Repo is public: no live paths/ids in tests or docs.

## Review Focus

1. A spare whose tree is dirty (someone opened it by hand) → never claimed, never force-removed; start creates as today. Test in Task 1 (`TestSPARE04_DirtySpareIsNotClaimedOrRemoved`).
2. A workbench whose folder is a subfolder of the repository → claimed `Cwd` is `<new path>/<prefix>` like `CreateWorktree`. Test in Task 1 (`TestSPARE02` subfolder case).
3. The folder sits on a branch other than main / detached HEAD → claim bases on that `HEAD`. Task 1 (`TestSPARE02` detached case).
4. Two starts in two processes at once → only one claims; the other creates. Task 3 (`TestSPARE10_TwoStartsOneClaim`, two goroutines with separate `placementTurn` maps is not enough — use two `Start` calls sharing `PlacementLockPath`).
5. A non-git workbench folder → prep is a no-op, no error, nothing spawned twice. Task 3 (`TestSPARE11_NonGitFolderPreparesNothing`).

---

### Task 1: Spare worktree in workbenchgit

**Depends on:** none

**Files:**
- Create: `internal/workbenchgit/spare.go`
- Create: `internal/workbenchgit/spare_test.go`
- Modify: `internal/workbenchgit/worktree.go` (refuse `spare-` slugs in `CreateWorktree`/`freeSlug`; `OriginSpare`)

**Interfaces:**
- Produces:
  - `func SpareName(workbenchID int64) string` → `"spare-<id>"`
  - `func SpareReadyReason(workbenchID int64) string` → `"watchtower spare <id> ready"`
  - `type SpareState int` with `SpareNone`, `SpareReady`, `SpareBroken`
  - `func FindSpare(ctx context.Context, o Options, workbenchID int64) (path string, state SpareState, err error)` — reads `git worktree list --porcelain` of `o.Folder`'s repository; only `<top>/.claude/worktrees/spare-<id>`.
  - `func BuildSpare(ctx context.Context, o Options, workbenchID int64) (WorktreeResult, error)` — `CreateWorktree`'s steps at the spare name (base = folder `HEAD`); does **not** lock.
  - `func MarkSpareReady(ctx context.Context, o Options, workbenchID int64) error` — the lock with the reason.
  - `func RepairSpare(ctx context.Context, o Options, workbenchID int64, held []string) error` — an unlocked or broken spare: plain `git worktree remove` (a dirty tree → returns `ErrSpareDirty`, left in place), delete `wt/spare-<id>` and any `wt/<slug>` branch the spare dir is on unless in `held`.
  - `func ClaimSpare(ctx context.Context, o Options, workbenchID int64, slug string, taken []string) (WorktreeResult, bool)` — false = no ready spare or a step before the move failed (spare left for repair); true = result shaped like `CreateWorktree` (`Created`, `Path`, `Branch`, `Base`, `BaseBranch`, `BaseDirty`, `Cwd`, `Included`, `IncludeWarnings`; a failure at/after the move → `Created` true with `Warning`, or `Error` with `Created` false as `CreateWorktree` reports).
  - `const OriginSpare Origin = "spare"`; `WorktreeOrigin` returns it for a direct child named `spare-<digits>`.
  - `var ErrSpareDirty = errors.New(...)`

- [ ] **Step 1: Write failing tests** in `spare_test.go` (real git in `t.TempDir()`, helpers from the existing `worktree_test.go`):
  - `TestSPARE02_ClaimLandsOnFolderHead`: build + mark, commit twice more in the folder, `ClaimSpare(slug "session-2")` → ok; `Branch == "wt/session-2"`, `rev-parse wt/session-2 == folder HEAD`, `Path == <top>/.claude/worktrees/session-2`, `spare-<id>` gone from `worktree list`, branch `wt/spare-<id>` gone, worktree not locked. Subcases: workbench folder is `<repo>/sub` → `Cwd == Path/sub`; folder on detached HEAD → branch at that commit.
  - `TestSPARE03_NoReadySpareMeansNoClaim`: no spare → `(_, false)`; built but not marked → `(_, false)` and the spare untouched.
  - `TestSPARE04_BrokenSpareIsRepairedNotClaimed`: unlocked spare → `FindSpare` = `SpareBroken`; `RepairSpare` removes dir and branch. `TestSPARE04_DirtySpareIsNotClaimedOrRemoved`: write a file in a ready spare → `ClaimSpare` false (checkout of a dirty tree refused → spare re-locked), `RepairSpare` returns `ErrSpareDirty`, dir still there.
  - `TestSPARE07_SpareSlugNeverHandedOut`: `CreateWorktree(Slug: "spare-1")` → `Refused == RefusedInvalidName`; `WorktreeOrigin(top, top+"/.claude/worktrees/spare-3", "wt/spare-3") == OriginSpare`.
  - `TestSPARE13_ClaimFailingAtOrAfterMove`: through the runner seam fail (a) `worktree move` → `(res, true)` with `Created == false`, `Error` set, the spare dir still at `spare-<id>` on `wt/<slug>`, unlocked — the next `RepairSpare(held=[])` removes it and deletes `wt/<slug>`; (b) `branch -D wt/spare-<id>` → `Created == true`, `Warning` names the leftover branch, worktree at `<slug>` usable; (c) `includeInto` warning → `Created == true`, `IncludeWarnings` set (as `CreateWorktree`).
  - Every test asserts no git argv contains `--force` (wrap `Options.Run` / the package's runner seam to record argv).
- [ ] **Step 2:** `go test ./internal/workbenchgit -run 'SPARE'` → FAIL (undefined).
- [ ] **Step 3: Implement** `spare.go`. `BuildSpare` reuses `CreateWorktree`'s internals (extract the body after `freeSlug` into an unexported `addWorktree(ctx, r, p, st, base, prefix, slug)`; `CreateWorktree` keeps its behaviour). `ClaimSpare` order exactly as Global Constraints; if `checkout -B` fails, re-lock with the ready reason and return false. `FindSpare` parses `worktree <path>` / `locked <reason>` porcelain lines.
- [ ] **Step 4:** `go test ./internal/workbenchgit` → PASS (all existing tests too, incl. `TestProj18_PlacementNeverForcesOrDiscards`). `make lint-diff` clean.
- [ ] **Step 5: Commit** `feat(workbenchgit): spare worktree — build, ready marker, claim, repair (#2544)`

---

### Task 2: MCP registration in a linked worktree

**Depends on:** none

**Contracts touched:** none locked. PROJ-02 ("every placed session's local MCP
entry is unregistered" on a workbench delete) is **kept as is**: the delete
path is not changed, and a delete also removes the home folder's install
(`removeEveryFolderInstall`), so no registration with a dead id is left. Only
`workbench worktree forget` (a session's cleanup while the workbench lives —
the path that removed the main folder's registration on 2026-12-01) stops
unregistering from a linked worktree. Its guard
`TestWorkbenchDelete_KeepsAWorktreeThePlanDoesNotList` runs unchanged.

**Owner decision asked in this review:** the install reads `~/.claude.json`
read-only to tell whether the main checkout is already registered. It is
Claude Code's private file; the alternative, `claude mcp get`, costs ~1.9 s
— the very cost being removed. Any read error or unexpected shape falls back
to today's `claude mcp add`, so a format change costs time, never a broken
registration.

**Files:**
- Modify: `internal/devpack/workbench.go` (`registerWorkbenchMCP`)
- Modify: `cmd/workbench_worktree.go` (`runWorkbenchWorktreeForget`: skip `UnregisterWorkbenchMCP` in a linked worktree, result says `"mcp": "kept: the registration is the main checkout's"`)
- Create: `internal/devpack/mcp_linked.go`, `internal/devpack/mcp_linked_test.go`, a case in `cmd/workbench_worktree_test.go`

**Interfaces:**
- Produces:
  - `func MainCheckout(ctx context.Context, folder string, run Runner) (main string, linked bool)` (exported for cmd) — `git rev-parse --git-dir --git-common-dir` in folder; linked when they differ; main = parent of the common dir.
  - `func mcpRegisteredInConfig(configPath, project string) (args []string, command string, found bool, ok bool)` — reads `projects[project].mcpServers["watchtower-workbench"]`; ok=false on any read/shape error. Path seam: `var claudeConfigPath = func() string { … ~/.claude.json }`.
- Consumes: none.

Register rule in a linked worktree (main = its main checkout) — skip only on an exact match, otherwise exactly today's behaviour:
- main registered with **exactly** this install's command and args → no `claude` process;
- anything else → one `claude mcp add` with cwd = main, as today: not registered, config unreadable (`ok` false), the same workbench with another command (the app's binary moved — the add refreshes the dead path), or another workbench's args (two workbenches in one repository — the add gives this session its own workbench, last add wins, as today; that pre-existing conflict is neither fixed nor made worse here).

- [ ] **Step 1: Failing tests** (fake `claude` via the existing `o.Run` seam, keyed like the real one: a linked worktree's registration is stored under its main checkout):
  - `TestSPARE08_ForgetInLinkedWorktreeKeepsMainRegistration` (cmd): main registered; `workbench worktree forget --path <linked worktree>` → no `claude mcp remove`, main still registered.
  - `TestSPARE09_LinkedWorktreeInstallSkipsAddWhenRegistered`: config says main registered with the same command/args → `InstallWorkbench(NewFolder, linked worktree)` runs no `claude`.
  - `TestSPARE12_LinkedWorktreeAddsUnlessExactMatch` (table): config missing; unreadable JSON; same workbench, other command path; other workbench's args (`--workbench 7` for an install of 9) → each runs exactly one `claude mcp add` with cwd = main checkout and this install's command/args.
  - Run unchanged: `TestInstallWorkbenchNewFolderRegistersWithOneAdd`, `TestWorkbenchDelete_KeepsAWorktreeThePlanDoesNotList`, `TestWorkbenchDelete_CleansPlacedWorktreesKeepsDirtyOnes`.
- [ ] **Step 2:** `go test ./internal/devpack -run 'SPARE|NewFolderRegisters'`; `go test ./cmd -run 'SPARE08'` → FAIL.
- [ ] **Step 3: Implement** the register rule above in `registerWorkbenchMCP` before the `NewFolder` fast path; the forget skip in cmd.
- [ ] **Step 4:** `go test ./internal/devpack` and `go test ./cmd -run 'Worktree|WorkbenchDelete|SPARE'` → PASS. `make lint-diff`.
- [ ] **Step 5: Commit** `fix(devpack): a linked worktree's MCP registration is its main checkout's (#2544)`

---

### Task 3: Claim in sessionstart, `workbench worktree spare`, docs

**Depends on:** Task 1, Task 2

**Files:**
- Modify: `internal/sessionstart/placement.go` (`Prepare` tries `ClaimSpare` first), `internal/sessionstart/start.go` (`Deps.PrepareSpare`, call after a successful listed start; claim path calls `Deps.InstallFiles` instead of `Integrate`)
- Modify: `cmd/workbench_worktree.go` (new `spare` subcommand), `cmd/workbench_session.go` (`sessionStartDeps` wires `PrepareSpare`, `InstallFiles`)
- Create: `cmd/workbench_worktree_spare.go`, `cmd/workbench_worktree_spare_test.go`, `internal/sessionstart/spare_test.go`
- Modify docs: `docs/features/workbench.md` ("Session placement" bullet: spare + measured claim time), `docs/features/README.md` summary line, `docs/inventory/workbench.md` (new entry **SPARE** with guards SPARE01–11), `docs/guide/features/workbench/worktrees-and-cleanup.md` ("Where a new session starts" paragraph, ≤ guide size cap; run `go test ./docs/guide`)

**Interfaces:**
- Consumes: Task 1 `FindSpare`, `ClaimSpare`, `BuildSpare`, `MarkSpareReady`, `RepairSpare`; Task 2 behaviour (no `claude` for a registered linked worktree).
- Produces:
  - `Prepare(ctx, o, p, slug, folder, held, workbenchID int64) Prepared` — new trailing parameter; `Prepared.Claimed bool`.
  - `Deps.PrepareSpare func(workbenchID int64)` — nil = no spare; cmd sets it to spawn detached `<CLIPath> workbench worktree spare --workbench <id>` (`Setsid`, stdio to /dev/null, not waited).
  - `Deps.InstallFiles func(ctx, workbenchID int64, folder string, agent agentkind.Kind) error` — `devpack.InstallWorkbench` without any `claude`/`codex` process (Task 2 makes the linked-worktree MCP step a no-op when registered).
  - `cmd`: `watchtower workbench worktree spare --workbench N` (hidden): flock non-blocking → sleep `spareStartDelay` → darwin BG priority → resolve workbench folder (non-git / missing → exit 0) → under placement lock: `FindSpare`; ready → exit 0; broken → `RepairSpare(held)` → unlock → `BuildSpare` + `installIntegration(newFolder)` → under placement lock: workbench still exists? `MarkSpareReady` : `RepairSpare`. Always exit 0; failures one stderr line.

- [ ] **Step 1: Failing tests** (`internal/sessionstart/spare_test.go`, fake host as the existing `start_test.go` does; count processes through the recording runner/`CLIPath` stub):
  - `TestSPARE01_StartWithReadySpareRunsNoCheckoutAndNoClaude`: occupied folder, ready spare → recorded argv has no `worktree add`, no `claude`, no `codex`; row placed at `wt/<slug>`; `Integrate` not called, `InstallFiles` called once; `PrepareSpare` called once with the workbench id after the run is listed.
  - `TestSPARE03_NoReadySpareCreatesAsToday`: no spare → `worktree add` once, `Integrate` once, `PrepareSpare` once.
  - `TestSPARE14_ClaimErrorStartsInTheFolder`: `ClaimSpare` returns `Created == false` with `Error` → the row stays in the folder with notice `Started in the folder: …` (today's create failure), `wt/<slug>` not held by the row.
  - `TestSPARE10_TwoStartsOneClaim`: two concurrent `Start`s on one workbench with a shared `DBPath` (placement lock file) and one ready spare → exactly one result `Claimed`, the other `worktree add`.
  - `cmd/workbench_worktree_spare_test.go`: `TestSPARE11_NonGitFolderPreparesNothing` (exit 0, no git worktree), `TestSpareCommandBuildsMarksAndIsIdempotent` (run twice → one spare, ready; second run runs no `worktree add`), `TestSpareCommandSecondBuilderExits` (flock held → exits 0 at once), `TestSpareCommandDeletedWorkbenchRemovesItsBuild` (delete the row between build and mark via the seam → no spare left). `spareStartDelay` set to 0.
- [ ] **Step 2:** `go test ./internal/sessionstart -run SPARE` and `go test ./cmd -run 'Spare|SPARE'` → FAIL.
- [ ] **Step 3: Implement** as Interfaces says. In `start.go`'s placement turn: when `prep.Claimed`, call `s.d.InstallFiles` (error → notice as today's `Integrate` error); else `Integrate` as today. `PrepareSpare` is called at the end of `Start` only for a git workbench agent start whose launch check passed (folder or worktree).
- [ ] **Step 4:** `go test ./internal/sessionstart ./internal/workbenchgit ./internal/devpack` and `go test ./cmd -run 'Worktree|Session|Spare|SPARE'` → PASS. Guard suites named in CLAUDE.md for cmd changes: `go test ./cmd -run 'TestProj|LIVE01'`. `make lint-diff`. **Acceptance measurement (manual, not a test — tests never time):** on a scratch clone of this repository with ≥ 10 000 tracked files (never the live install), time `ClaimSpare` through a start (log line `sessionstart: session N: spare claimed in <ms>`). Pass: the claim takes **≤ 1 s** with the folder `HEAD` ≤ 20 commits ahead of the spare, against 12–13 s measured today for `worktree create`. Record both numbers in `docs/features/workbench.md`; a claim over 1 s blocks the task.
- [ ] **Step 5: Commit** `feat(sessionstart): claim the workbench's spare worktree; build the next one in the background (#2544)`

---

### Task 4: Cleanup, delete and the Clean Up label

**Depends on:** Task 1

**Contract amendment (PROJ-02), owner approval asked in this review:**
PROJ-02 says "a workbench delete runs no sweep of the repository (only the
placed sessions' own cleanup below)". The delete now also removes **the
workbench's own spare** (`spare-<id>` on `wt/spare-<id>`, made by Watchtower
for that workbench, never a session's work): without it a deleted
workbench's spare stays locked forever (cleanup keeps a commitless locked
tree) and carries a dead workbench's install. It is still no sweep — no other
worktree is looked at. A dirty spare is kept and listed in `kept_worktrees`.
The inventory text of PROJ-02 gains that sentence (this task), and every
PROJ-02 guard runs unchanged; `TestSPARE06` is added to its guard list.

**Files:**
- Modify: `cmd/workbench.go` (`cleanPlacedWorktrees`' caller: also remove the workbench's spare via `RepairSpare` after unlocking — a delete removes a ready spare too)
- Modify: `internal/sessioncleanup/plan.go` (`ownerHint`/item origin carries `spare`; a spare is never ticked by default)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/CleanupScreenModel.swift` (`case .spare: return "Spare worktree for new sessions"`, origin enum + filter), its decoding of the Go origin
- Tests: `internal/sessioncleanup/spare_test.go`, `cmd/workbench_cleanup_test.go` (new case), `WatchtowerDesktop/Tests/Core/CleanupScreenModelTests.swift` (new case)

**Interfaces:**
- Consumes: Task 1 `OriginSpare`, `RepairSpare`, `SpareName`, `SpareReadyReason`.
- Produces: nothing new for other tasks.

- [ ] **Step 1: Failing tests:**
  - `TestSPARE05_ReadySpareSurvivesCleanup`: repository pass (`AutoRun` with idle clock past 72 h via the existing fake clock) and session-mode cleanup keep a ready spare; the sweep plan lists it with origin `spare`, unticked.
  - `TestSPARE06_WorkbenchDeleteRemovesItsSpare`: `workbench delete` → spare dir and `wt/spare-<id>` gone; a dirty spare is kept and named in the kept list.
  - Swift `testSpareWorktreeRowSaysWhatItIs`: an item with origin `spare` and no owner → owner text `"Spare worktree for new sessions"`, not ticked.
  - Existing `TestProj18_*`, `TestWorkbenchDelete_*` run unchanged.
- [ ] **Step 2:** `go test ./internal/sessioncleanup ./cmd -run 'SPARE|WorkbenchDelete|Proj18'`; `make test-swift FILTER=CleanupScreenModelTests` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** same commands → PASS; `make lint-diff`; `make lint-swift`. Docs: add the Clean Up row to `docs/guide/features/workbench/worktrees-and-cleanup.md` ("What cleanup removes") and the spare sentence to "What a delete cleans up"; amend PROJ-02 in `docs/inventory/workbench.md` as above, dated, citing the ask in which the owner approved this plan (the controller puts that ask's number in the brief; without an approval the amendment and the spare removal are not made and the task stops); `go test ./docs/guide`.
- [ ] **Step 5: Commit** `feat(cleanup): the spare worktree in Clean Up and workbench delete (#2544)`
