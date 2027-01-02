# Workbench: the spare worktree

Each git workbench keeps one ready worktree, so that a new session which needs one starts in about a second instead of waiting for `git worktree add` and the install.

Spec: `docs/superpowers/specs/2026-12-01-instant-session-start-design.md`. Contract: SPARE ([inventory](../inventory/workbench.md)). Code: `internal/workbenchgit/spare*.go`, `internal/sessionstart`, the hidden `watchtower workbench worktree spare --workbench N`. Placement rules: [workbench-worktrees.md](workbench-worktrees.md).

## What it is

- `<top>/.claude/worktrees/spare-<id>` on the branch `wt/spare-<id>`, from the home folder's `HEAD`, with the workbench install, locked with the reason `watchtower spare <id> ready`.
- It is always clean: `SpareCleanHead` refuses a dirty one before it is marked.
- **Ownership marker:** `<common dir>/worktrees/<admin>/watchtower-spare` (`spare_owner.go`). Its only forms are `<id> building`, `<id>` and `<id> claim wt/<slug>`; anything else reads as no marker.
- A tree at the spare's path is the workbench's only with a marker that names the workbench **and** the right branch. Anything else there is foreign: never claimed or removed, and reported (`ErrSpareForeign`).

## Claim

A start in the home folder that needs a worktree (`sessionstart.Prepare`, under the placement lock) runs `workbenchgit.ClaimSpare`: unlock, marker `claim wt/<slug>`, `checkout -b wt/<slug> <folder HEAD>` (writes only the files that differ), `worktree move`, marker dropped, spare branch deleted, includes again. Then `Deps.InstallFiles` instead of the full install.

- The claim runs no `claude` command, unless the main checkout's MCP registration is missing, differs or cannot be read. Then it runs one `claude mcp add`: a session without its MCP server is worse than a slow start.
- Includes at a claim replace the spare's copies, but never a path that `HEAD` tracks (case-folded under `core.ignoreCase`) and never a folder that holds the worktree.
- No ready spare: `CreateWorktree`.
- A claim that fails before the move: the spare stays unlocked for the next prep, and `CreateWorktree` runs. A failed **move** is a failed create: the owner's session starts in the folder (`TestSPARE13_ClaimErrorStartsInTheFolder`), a start by Watchman fails, and the marker's branch lets the next prep take the tree back.

## Prep

Every agent start in the home folder that launched, a start in the folder too, touches `<db>.spare-<id>.pending` and spawns the prep detached (`Deps.PrepareSpare`).

- One builder at a time: a non-blocking flock `<db>.spare-<id>.lock`. A second prep exits; the holder sees the `.pending` file and goes round again, at most 3 rounds, then hands over to a new process. So a start that claims while a prep runs still gets a next spare.
- A spare that the owner removes is made again only when a start asks.

A round waits 30 s, then finds the spare:

1. **Ready**: done.
2. **Broken**: `RepairSpare` removes it with a plain `worktree remove`, never a dirty or held one. A spare still marked `building` (a prep killed in the middle) goes with `--force` only when it holds nothing but files of its `HEAD` that are complete or not written yet, no ignored work, and a `HEAD` found elsewhere (`unbuiltWork`).
3. **Built, install unfinished**: the install runs again in place when `SpareReusable` allows it.
4. **Build**: `RegisterSpare` (`worktree add --no-checkout`, marker) under the worktree lock, then `SpareBuild.Populate` (`read-tree -m -u HEAD`, includes) outside every lock, then the install, `SpareCleanHead`, and `LockSpareAt`.

What keeps it safe:

- **Starts never wait for a checkout.** Work that holds no lock runs in macOS's background band (`inBackground`) and leaves it before any lock. Under the placement lock the prep makes only a few small git calls and never waits for the worktree lock there. A start can still wait on the worktree lock behind a prep's `add` or `remove`.
- **Lock order:** builder flock, folder, placement, the repository's worktree lock.
- **Never into the home repository.** Populate names the spare's admin folder explicitly, and the spare's `.git` file must point at it before the read-tree and again before the marker turns built. `CheckSpareCheckout` looks once more right before the installer writes.
- Filters and hooks are off in every spare git command: it is unattended work.
- A failed Codex install leaves the spare unmarked, because a claim skips the hook trust. A failed Claude install still marks it ready and is logged.
- Failures are one line on stderr and one in the workspace's `watchtower.log` (workbench id and class, no path), with exit 0. Only a missing `--workbench` exits non-zero. A folder outside git, missing or unborn prepares nothing.

## When the home folder changes

- Before the install and once more after marking, the prep reads the workbench and its home folder again under the folder lock. A spare built for a folder that is no longer home is removed (`retireLeftHome`).
- `workbench folder remove` of the home, and `folder locate` to another checkout, retire the old spare (`retireOldHomeSpare`). What stays is a note in the command's JSON `notes`. A probe that fails retires nothing.
- A `wt/spare-<id>` branch is deleted only when this call saw the spare on it or the branch carries the build's record (`branch.wt/spare-<id>.watchtowerSpare`).
- A dirty or held spare stays and is a warning. A workbench delete or folder remove that finds the builder flock held leaves a `building` spare to that prep.
- A start that waited behind a workbench delete checks that its row still exists before it claims.

## Limits

- One spare per workbench: a second worktree start within about a minute takes the slow path.
- LFS configured only in the repository's local config gives pointer files in a claimed spare until `git lfs pull`.
- A workbench whose home is a linked worktree of another workbench's checkout shares its MCP registration; the last install's `--workbench` id wins for both.
- Two workspaces with the same workbench id and one checkout share `spare-<id>`; one prep may repair the other's build.
- A prep killed inside `worktree add`, before the marker, leaves a foreign tree: remove it by hand with `git worktree remove`.
- `folder locate` after the whole checkout moved finds no spare at the old path. Neither does one of a home folder that held no committed file.
- A half-built spare with a file that differs from its commit (an edit, a cut write, a `core.autocrlf` conversion) is kept and reported.
- A deleted workbench leaves its `.lock` and `.pending` files beside the database. They are harmless.
