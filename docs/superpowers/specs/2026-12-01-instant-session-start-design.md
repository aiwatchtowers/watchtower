# Instant session start — a spare worktree per workbench

**Board:** #2544 · **Owner asks:** #2019, #2021 · **Status:** draft for review

## 1. Problem

A new workbench session whose home folder already has a live agent starts in
its own git worktree. Today that start waits for `workbench worktree create`
before the agent launches. Measured on a repository of about 10k tracked
files with many linked worktrees (2026-12-01):

| step | time |
|---|---|
| `git worktree add -b wt/<slug> …` (checkout of every file) | 6.3–6.7 s |
| `devpack.InstallWorkbench` — of it one `claude mcp add` (Node CLI start) ≈ 2 s | ≈ 6 s |
| Claude Code's own start (not ours) | 3–5 s |

The pane shows "Starting…" at once, but the owner waits 12–13 s before the
agent is there. The owner (ask #2019) reported waiting about ten seconds
for a new session to open.

A second fault was found on the way: Claude Code keys the `local` MCP scope of
a **linked git worktree** under the main checkout's path. Measured: the
Claude config holds no key for any of the linked worktrees, and
`claude mcp remove --scope local` run inside a worktree printed
`File modified … [project: <main checkout>]` and removed the main folder's
`watchtower-workbench` registration. So every `claude mcp add` in a new
worktree only rewrites the main checkout's entry (≈ 2 s for nothing), and
every unregister in a worktree (`workbench worktree forget`, a workbench
delete's placed-session cleanup) removes the registration every session of
the workbench relies on.

## 2. Goal

- A start that needs a worktree launches its agent without making one on the
  click path: no `git worktree add`, no `claude` CLI process before the
  agent's own launch. What remains is Claude Code's own start.
- No regression: guard tests count the processes a start with a ready spare
  runs, so a later change that puts a checkout or a `claude` call back on the
  path fails a test. The guard counts processes and file writes, not seconds:
  the repository's rule is that tests never wait on or measure wall-clock time
  (a timing assertion would flake under load and pass on a fast machine with
  the regression in). The two costs it would miss — a slow file copy or a slow
  install write — are bounded by §5's own limits.
- Unregistering in a linked worktree never touches the main checkout's MCP
  registration.

Out of scope:
- Claude Code's own start time.
- **Opening an existing session** (a click on a live row, or a resume). The
  owner's answers in ask #2019 named those, then corrected them in the
  conversation (the answer was meant for another question; the slow case is
  opening a new session, about ten seconds): the slow case is a new session. The "the panel appears
  only after I scroll up" answer describes a separate fault — a terminal that
  is not redrawn until a scroll, most likely since the Metal renderer moved in
  (2026-11-20, `PalettedTerminalView+Metal.swift`). It is filed as its own
  target (§10), not fixed here.
- The slow board drift check — its own target, §10.

## 3. Design overview

Each git workbench keeps **one spare worktree** of its home folder's
repository, made ahead of time in the background with everything a placed
worktree gets (checkout, `.worktreeinclude` copies, the workbench install).
A start that decides on a worktree **claims** the spare: it moves it to the
slug's name and points its new branch at the folder's current `HEAD` — a
checkout of only the files that differ. Then a new spare is prepared in the
background. With no ready spare the start makes a worktree exactly as today.

**Base:** the claimed branch starts where a worktree starts today — the home
folder's `HEAD` (`CreateWorktree` bases on `rev-parse HEAD` of the folder).
The proposal in ask #2021 said the base is brought up to a fresh `main`; for a
workbench whose folder is on `main` that is the same commit. A spare made
earlier is brought to that `HEAD` at the claim, so it is never staler than
today's fresh worktree. No fetch and no switch to `origin/main` is added:
that would change where every worktree session starts, which nobody asked for.

```
start (needs worktree) ── placement lock ──┬─ ready spare? ── claim (≈0.2 s) ──┐
                                           └─ none ─────────── create (today) ─┤
                                                                               ├─ launch agent
                                                                               └─ spawn `workbench worktree spare` (detached)
```

## 4. The spare

- **Where:** `<top>/.claude/worktrees/spare-<workbenchID>` on branch
  `wt/spare-<workbenchID>`, made from the home folder's `HEAD` with
  `workbenchgit.CreateWorktree`'s own steps (exclude line, `worktree add`,
  cwd for a subfolder workbench, `includeInto`). `spare-` names are refused as
  session slugs (`Slug` never yields one; `freeSlug` skips them).
- **Ready marker:** the last prep step is
  `git worktree lock --reason "watchtower spare <workbenchID> ready"`. Only a
  worktree locked with exactly that reason is claimable. The lock also keeps
  it out of every cleanup: `catchLocked` keeps a locked tree with no commit of
  its own (PROJ-18 `TestProj18_CommitlessLockedBranchStays`, unchanged).
- **Install:** prep runs `devpack.InstallWorkbench` (files, hooks, skills) for
  the workbench and the agent integration both agents need, with §6's MCP
  rule. Hook commands carry no path (`WorkbenchHookCommand`), so a later
  `git worktree move` keeps them valid.
- **Who makes it:** `watchtower workbench worktree spare --workbench N`
  (new, hidden). It is spawned detached (own session, like `session-host`)
  by `sessionstart` after every agent start of a git workbench — in the
  folder or in a worktree — once the run is listed. A start in the folder
  triggers it too, on purpose: the second session of the day is the one that
  needs a worktree, and it is instant only if the first one's start already
  prepared the spare. The command is a no-op (a few `git worktree list`
  reads, no checkout) when a ready spare exists, so the common case costs
  nothing.
- **Out of the new session's way:** the build must not slow down the Claude
  start it follows (Claude's 3–5 s is what the owner still waits for). So the
  command (a) waits `spareStartDelay` = 30 s before any git call, and
  (b) puts itself, and so every git and `claude` child it starts, in macOS's
  background band (`setpriority(PRIO_DARWIN_PROCESS, 0, PRIO_DARWIN_BG)`:
  lowest CPU and I/O priority, the way Time Machine runs). The delay is a
  constant in the command, not a test wait: tests inject it as 0.
- **The window it leaves, accepted:** a spare is used up only by a worktree
  start, and it stays ready across days and app restarts. So the owner's
  usual day — one session in the folder, then a second one that needs a
  worktree, minutes or hours later — always finds it ready. Only two
  worktree starts within about a minute of each other (the third and fourth
  concurrent sessions opened back to back; the build in the background band
  may take longer than 12 s) leave the second one on today's path: slow, as
  now, never broken. Keeping two spares would close that window at the cost of
  a second worktree on disk per workbench; not done in v1 (simplest design;
  the owner can ask for it once it shows).
- **One builder:** the command takes a non-blocking flock
  `<db>.spare-<workbenchID>.lock`; a second builder exits at once.

## 5. Claim

In `sessionstart.Prepare`, under the placement lock the start already holds
(`GoSessionStartContract.lockPath`, cross-process), when the placement is a
worktree and the folder to use is the home folder:

1. Find the ready spare (`git worktree list --porcelain`: path
   `<top>/.claude/worktrees/spare-<id>`, `locked watchtower spare <id> ready`).
   None → today's `CreateWorktree`.
2. `git worktree unlock <spare>`.
3. In the spare: `git checkout -q -B wt/<slug> <folder HEAD>` — the tree is
   clean (prep left it clean, nobody works in it), so only differing files
   are written. The new branch's reflog starts now, so cleanup's
   `bornByRecord` owns it by the row as for a fresh worktree.
4. `git worktree move <spare> <top>/.claude/worktrees/<slug>`.
5. `git branch -D wt/spare-<id>` (fully merged by construction; `-D` only on
   that exact name).
6. `includeInto` again (the `.worktreeinclude` files may have changed since
   prep); then `InstallWorkbench` files-only (no `claude` process, §6) so a
   skill pack updated since prep is current.

What stays on the click path, and its bound: steps 2–5 are four git
processes (unlock, `checkout -B` writing only the files that differ, move,
branch delete); step 6 copies the `.worktreeinclude` list (this repository has
none) and rewrites the install's few dozen small files. Task 3 measures the
claim on a scratch clone and records it in the feature note; the
guard (SPARE01) fixes what may run — no `worktree add`, no `claude`, no copy
outside the include list — so the cost cannot grow by a new kind of work
without a test failing.

The result is a `WorktreeResult` identical in shape to `CreateWorktree`'s
(`Created`, `Path`, `Branch`, `Base`, `Cwd`, `BaseDirty`, includes), so
everything after `Prepare` — placing the row, the setup command on first
launch (`worktree_setup`, start.go), notices — is unchanged.

A step that fails before 4 leaves the spare where it is: the start goes on
with today's `CreateWorktree`, and the broken spare is repaired by the next
prep (§7). A failure at or after 4 is reported like a failed create today
("Started in the folder: …"), the moved worktree stays (go hub spec §11: a
start never removes a worktree).

## 6. MCP registration in a linked worktree

`devpack` learns that a folder inside a linked worktree shares the main
checkout's Claude `local` scope (`git rev-parse --git-common-dir` ≠
`--git-dir`; main checkout = the common dir's parent).

- **Register** (`registerWorkbenchMCP`, also prep): in a linked worktree, run
  `claude mcp add` with the main checkout as cwd only when the main
  checkout's registration is missing or differs. The check reads
  `~/.claude.json` read-only (`projects[<main>].mcpServers[watchtower-workbench]`,
  same command and args); unreadable or unexpected shape → run the add as
  today. No other writer of that file is added.
- **Unregister**: only `workbench worktree forget` changes. It never
  unregisters: the path it accepts is a session worktree (linked by
  construction) and the Desktop calls it after the directory is removed, so
  the registration is the main checkout's, which the workbench's home install
  owns. Its result says so (`"mcp": "kept: the registration is the main
  checkout's"`). `UnregisterWorkbenchMCP` itself and a workbench delete's
  placed-session cleanup stay as they are (PROJ-02): a delete also removes
  the home folder's own install, so no registration is left behind.

## 6a. The Swift start path

The Desktop's own placement (`WorkbenchesViewModel+Placement.swift`,
`placementForNewSession` → `workbench worktree create`) runs only when
`goSessionStart` is nil, which `AppState` sets only without a CLI runner — and
without the CLI no worktree can be made at all. So in practice every worktree
start is Go's, and the spare needs no Swift claim. The Swift path never touches
a spare: it can only reach `workbench worktree create`, whose slug check
refuses `spare-` names (SPARE07), and its `freeSlug` already skips an existing
directory or branch. No Swift change beyond the Clean Up label (§8).

## 7. Failure modes

| what | state left | what happens next |
|---|---|---|
| prep killed mid-`worktree add` or mid-install (app quit, crash) | `spare-<id>` not locked, or a leftover dir | next prep (under the placement lock) removes an **unlocked** `spare-<id>` worktree with plain `git worktree remove` (refuses a dirty one → logged, left for the owner) and deletes `wt/spare-<id>`; then builds again. A git-unlisted leftover dir is today's leftover rule. |
| claim fails at 2–3 | spare unlocked, possibly on `wt/<slug>` | start falls back to `CreateWorktree`; next prep repairs as above (a `wt/<slug>` branch is deleted only when no row holds it — `HeldWorktreeBranches`) |
| claim fails at 4–6 | worktree at `<slug>`, row not placed | reported as a failed create; cleanup lists it (today's rule) |
| folder `HEAD` far ahead of the spare | many files differ | step 3 writes them — never slower than today's full checkout |
| spare's repository is no longer the workbench's (folder moved to another repo) | spare in the old repo | claim checks the spare is under the resolved `<top>`; not found → create as today; the old spare is removed by workbench delete or the sweep (§8) |
| workbench deleted while a prep runs | prep may finish a spare | prep re-reads the workbench before locking; gone → removes its build |
| two starts at once | — | placement lock: the first claims, the second sees no ready spare and creates as today |
| `git worktree move` unsupported (git < 2.17) | — | prep refuses to build (note in log); starts create as today |

## 8. Writers and races

Writers of a spare: the prep command (build, repair), the claim (in a start),
workbench delete, the owner's Clean Up sweep.

- **Prep vs claim:** the claim holds the placement lock. Prep builds without
  it (a 12 s build must not block starts) but takes it for the two short
  moments that touch an existing spare: the repair scan before building and
  the final `lock` that makes the spare ready. So a claim never sees a spare
  half-repaired, and prep never removes a spare a claim has unlocked
  (an unlocked spare under the placement lock is either broken or being
  claimed by the lock holder — prep does not hold it then).
- **Cleanup's repository pass:** keeps the ready spare (locked, no commit of
  its own). A broken unlocked spare idle 72 h may be removed by it — harmless,
  prep rebuilds.
- **Workbench delete:** removes the workbench's spare (unlock, plain
  `worktree remove`, delete `wt/spare-<id>`). The Clean Up sweep shows a
  spare as "Spare worktree for new sessions" (origin `spare`), unticked; the
  owner may remove it, the next start rebuilds it.
- **Winner on a race:** the placement lock holder. Nothing else writes a
  ready spare.

## 9. Visible changes

- New sessions that need a worktree start as fast as Claude Code starts.
- The header branch picker lists `wt/spare-<id>` as checked out in a worktree
  (as it lists every session branch).
- Clean Up shows the spare as one row with its own label.
- Disk: one worktree per git workbench that has started an agent session.
- User guide `docs/guide/features/workbench/worktrees-and-cleanup.md`: a
  paragraph under "Where a new session starts" and the Clean Up row.

## 10. Follow-up targets (not in this spec)

- **#2553** — the board drift check is slow on a large board: the
  squash-merge search runs `diff`/`patch-id`/`cherry` per branch (244 s, 1051
  git calls) and the Board pane runs it every 30 s; the brief's run hits its
  4 s budget on every session start. It does not delay a session's screen
  (measured: a 4 s SessionStart hook did not delay Claude Code's first frame),
  but it loads the machine. The owner is told it is split out (§Decisions).
- **#2554** — the session terminal is not redrawn until a scroll (ask
  #2019: the panel appears only after a scroll up).

## 11. Guard tests

New (all count processes through the fake runner — no wall clock):

- `TestProj07`-style naming is not used; new guards are `TestSPARE01_…` in a
  new inventory entry **SPARE** (docs/inventory/workbench.md):
  - `TestSPARE01_StartWithReadySpareRunsNoCheckoutAndNoClaude` — a worktree
    start with a ready spare runs no `worktree add` and no `claude` process
    before the launch.
  - `TestSPARE02_ClaimLandsOnFolderHead` — the claimed branch `wt/<slug>`
    points at the folder's `HEAD`, path `<top>/.claude/worktrees/<slug>`,
    includes copied, spare branch gone.
  - `TestSPARE03_NoReadySpareCreatesAsToday` — unlocked/absent spare →
    `CreateWorktree`.
  - `TestSPARE04_BrokenSpareIsRepairedNotClaimed`.
  - `TestSPARE05_ReadySpareSurvivesCleanup` — repository pass and session
    cleanup keep it.
  - `TestSPARE06_WorkbenchDeleteRemovesItsSpare`.
  - `TestSPARE07_SpareSlugNeverHandedOut`.
  - `TestSPARE08_ForgetInLinkedWorktreeKeepsMainRegistration` — a fake
    `claude` that keys a linked worktree under the main checkout, like the
    real one; forget and placed-session delete leave it registered.
  - `TestSPARE09_LinkedWorktreeInstallSkipsAddWhenRegistered`.
- Existing guards, expected to pass unchanged: every `TestProj18_*`
  (cleanup), `TestCleanupPlacedRowOwnsItsWorktreeAndBranch` (the claimed
  branch is born after the row's `created_at` re-date), PROJ-02
  `TestWorkbenchDelete_*`, PROJ-11 `TestProj11_LedgerRecordsANewWorktreeOnce`,
  `TestProj18_PlacementNeverForcesOrDiscards` (claim uses no `--force`;
  prep's repair uses plain `remove`), `TestInstallWorkbenchNewFolderRegistersWithOneAdd`
  (a plain folder, not a linked worktree: unchanged).

## 12. Tasks

1. `workbenchgit`: `PrepareSpare`, `ClaimSpare`, the ready marker, repair —
   SPARE02–04, SPARE07.
2. `devpack`: linked-worktree MCP register/unregister — SPARE08, SPARE09.
3. `cmd` + `sessionstart`: `workbench worktree spare` (flock, placement lock
   moments), claim in `Prepare`, detached spawn after a listed start —
   SPARE01, SPARE03.
4. Cleanup and delete: delete removes the spare, Clean Up's `spare` origin
   and label (Go plan + Desktop row text) — SPARE05, SPARE06.
5. Docs: feature note (`docs/features/workbench.md` "Session placement"),
   inventory entry SPARE, user guide paragraph.

## Decisions

- New session waits ~10 s; it is the new-session case, not opening a live
  one — ask #2019 (owner's follow-up message in the conversation).
- Build a spare worktree per workbench; write the spec and implement — ask #2021.
- The main folder's MCP registration removed during measurement was restored
  by the agent — ask #2021.
- Unregister in a linked worktree becomes a no-op (the registration is the
  main checkout's) — the agent's proposal, from the measurement in §1; it is
  put to the owner in this spec's review (ask #2023), not decided before.
- The drift check's slowness is split out as target #2553 — the agent's
  proposal, put to the owner in this spec's review (ask #2023).
- Opening an existing session and the terminal-redraw fault are out of scope
  here, each its own target — the owner's correction in the conversation
  (opening a new session) narrowed #2544 to the new session.
- A start in the folder also prepares the spare, delayed 30 s and in the
  background band — the agent's proposal, put to the owner in ask #2023.
