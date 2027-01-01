# Workbench: starting a session and its worktree

How a new agent session starts, when it gets its own git worktree, how the app knows which checkout a session works in, and the guards around `git worktree` commands.

Specs: `docs/superpowers/specs/2026-10-14-session-worktrees-design.md`, `docs/superpowers/specs/2026-10-12-session-worktree-design.md`, `docs/superpowers/specs/2026-12-02-watchman-autofinish-tails-design.md` §2. Contracts: PROJ-03, PROJ-10, PROJ-11, PROJ-18 ([inventory](../inventory/workbench.md)). Related: [workbench-spare-worktree.md](workbench-spare-worktree.md), [workbench-cleanup.md](workbench-cleanup.md), [workbench-session-host.md](workbench-session-host.md).

## Where a session starts

- Plain **+** and **Work on It** (`WorktreeChoice.auto`) use a worktree only when a live agent already works in the workbench folder, so parallel agents never share files. An agent in an unknown place counts as in the folder, unless its row has its own worktree.
- The owner overrides it with **In This Folder** or **In Its Own Worktree** (New Session menu, board card).
- When a worktree is not possible (no git, not a repository, no first commit, unreadable status), a session the owner started begins in the folder with the line "Started in the folder: <reason>", never silently. A start by Watchman has no such fallback: it fails with the reason and launches nothing (`TestPlacement_UnattendedStartFailsWithoutItsWorktree`).
- The decision is pure: Swift `SessionStartPlacement` and Go `internal/sessionstart`.

## The start itself is Go's

New Session, Work on It, the setup assistant, Hand to a new session and an automation's `session()` run `watchtower workbench session start --workbench N [--target T] --agent A --place folder|worktree|auto … --json` (`WorkbenchCLI.sessionStart`). The first prompt travels on stdin only and reaches the detached `session finish` over an inherited pipe.

1. Go writes the row and answers at once (`session_id`, `state`, `folder_path`, `worktree_branch`). The pane shows **Starting…**.
2. The placement runs under the per-workbench flock `workbench-<id>.place.lock` beside the database, from the decision until the run is in the host. The Swift path takes the same lock, so two starts never both land in the folder.
3. The row moves to its worktree, and Go launches the agent in the session host.
4. `WorkbenchesViewModel.startInGo` waits (`GoSessionStartWait`: the host's list and the row every 200 ms, at most 200 s of wall-clock time) and attaches the pane with `TerminalCenter.adopt`. Swift launches nothing.

Failures:

- Refused before any row: the page's error line. A missing agent is exit 3, `agent_not_found`.
- Go recorded a failure on the row (`agent_failed_at`, `agent_error`): the pane shows it and the row stays.
- The row could not move into its worktree: the row is deleted, and the message names the kept worktree.
- The row was deleted while **Starting…** (PROJ-17): it never shows, and a run that Go launched for it is stopped. A worktree that was still being made stays on disk, for **Clean Up Old Worktrees…**.
- `workbench session start` answers as soon as the row is written; the Desktop ends the call after 30 s and shows the timeout.
- While a row is **Starting…**, a click, Start fresh or the phone's open launches nothing. A quit at that time leaves a never-launched row that can be resumed.

Other paths:

- **Swift launch** (`startForTarget`) is used by a drift **Fix** and by a Watchman correction that opens a new session; it follows the same rules.
- **Phone starts** go through the hub's `sessionstart.Port`, which may answer before the placement ends. See [go-hub-actions.md](go-hub-actions.md), "Early session start".
- Codex turn ends are read from its rollout, so a Go launch of Codex asks the host to watch it (`sessionstart.watchSpec`, the twin of `TerminalCenter.watchSpec`).

### The start notice

`startNotice` is one dismissable block per workbench above the sessions. Every path (Go, Swift, shells, background, automations) writes only through `setStartNotice`, with a ticket taken at its entry point before its first await (`WorkbenchesViewModel+Switches.swift`).

- The start that **began last** replaces only the lines that were shown when it began. Lines added since then stay.
- A start that a later one superseded adds its line and removes nothing.
- A start refused before it did anything does not count (`withdrawStart`).
- "The worktree setup command did not run" is always added to the start's own lines.
- Limits: a quiet latest start clears the lines of a start that finished before it; only the 16 newest starts are remembered (`startsKept`).

## The config file of a session

An agent session always reads the config file of what started it, so its hooks and MCP server judge On This Mac Only by the same file.

The login shell runs the owner's profile after the launch's environment is set, and an `export WATCHTOWER_CONFIG_PATH` there would win. So the path travels in `WATCHTOWER_SESSION_CONFIG_PATH`, and a fixed `exec /bin/sh -c '…'` literal moves it into `WATCHTOWER_CONFIG_PATH` (Go `sessionstart.Spec.WithConfigFile`, Swift `TerminalLaunch.withConfigFile`; a dual path pinned by `launch_cases.json`). New and resumed agent sessions go through it. A plain shell and the setup command keep the owner's environment.

## Making a worktree

Code: `internal/workbenchgit/worktree.go`. CLI: `watchtower workbench worktree create|ensure|forget`.

- **create** makes the branch `wt/<slug>` at `<top>/.claude/worktrees/<slug>` from the folder's `HEAD` and hides `/.claude/worktrees/` in `info/exclude`. The folder's uncommitted changes are not carried over; the answer says so (`base_dirty`).
- **Names.** A slug has at most 40 characters and gets `-2`, `-3`… while the branch or path exists, or while any session row still holds the name (`db.HeldWorktreeBranches`), even after a cleanup removed the branch.
- **`.worktreeinclude`** at the repository root (`.gitignore` syntax, also read by Claude Code): a path is copied only when it matches **and** git ignores it. It uses `clonefile(2)`; without clones at most 1 GiB is copied and the rest is listed in `include_warnings`. Symlinks stay symlinks and an existing entry is left alone.
- **Install.** The workbench integration runs in the worktree, only for the session's agent (`--agent`). Without the flag it installs every agent.
- **Session folder** (`finishWorktree`): a workbench in a subfolder starts in the same subfolder of the worktree, made empty with a warning when it holds no committed file. Folders are read and made through `os.Root`. A committed symlink on that path leaves the session at the worktree's top with a warning and is never written through.
- **Setup command.** One shell command per workbench (`projects.worktree_setup`, **Worktree Setup Command…**). It travels in `WATCHTOWER_WORKTREE_SETUP` and runs in a subshell before the agent's exec, on a new start only. A failure prints one line and the agent starts anyway.

### The row

`terminal_sessions.worktree_branch` and `worktree_base` are set only when Watchtower made the row's worktree; `folder_path` is then the worktree. `worktree_branch` is never rewritten, because cleanup's ownership by record keys on it.

### Resume

- The folder is gone and the branch exists: `worktree ensure` adds it again at the same path, without the setup command. The branch is gone too: the row is unavailable ("cleaned up — start a new session"). Never a silent start in the folder.
- The folder exists: the launch runs only on a branch that this row's own agent used there, which is `worktree_branch` or a pair in `terminal_session_worktrees` (row, resolved worktree top, branch; '' for a detached `HEAD`).
- Everything else is refused, fail closed: another session's worktree at a reused path, one made by hand, an unreadable status or ledger.
- Known refusals of a valid session: more than 64 pairs (`db.MaxSessionWorktrees`), a reftable repository, an unreadable `HEAD`, a workbench folder that itself lies under a `.claude/worktrees/` path.

## Where a session works now

A session may move to another worktree by itself. The app follows it.

- **Recorded by hooks.** `terminal_sessions.agent_cwd`/`agent_cwd_at`: the `cwd` of main-agent events only (`hookCwd`), written when it changed, is newer, and is not before the run mark (`AgentCwd.WouldRecord`). It never moves a state column.
- **Resolved by Go.** `workbenchgit.ResolveFolder` places a folder as `main`, `worktree`, `outside` or `missing`, or unresolved when git or the folder could not be read (never `outside` then). `workbench git … --folder F` runs in that root. For `outside` and `missing`, status answers the main folder's, and branches, switch and create refuse `folder_not_a_worktree`.
- **Shown by Swift.** `SessionPlace` (`.unknown`, `.main`, `.worktree`, `.removed`) through `SessionPlaceCenter`. A live row's `cwd` counts only when stamped at or after its run mark (`trustedCwd`). Anything that is not proven keeps the last place, marked stale.
- **Code root.** `CodeRoot` keys every code-viewer store, so each worktree keeps its own tabs, buffers and models. The worktree root is used only for a read, non-stale `.worktree` place whose folder exists. With Files on screen and no session pane, the root is that of the workbench's active live session (`CodeRootPolicy.activeSessionID`).
- **Branch menu.** A worktree root may write only when its own status confirms it (`gitRootIsPlaced`); else the menu is unavailable and nothing is sent.

### A worktree that is removed

The root is marked `rootRemoved`. Its buffers are locked for the app session (`lockWrites`) and never write again, and the page falls back to the main folder. A banner lists the files with unsaved edits, each with **Copy** and **Discard**. A folder that only reappears at the path does not lift the lock; a worktree that the session's place resolves to shows again with new buffers, while the old ones stay in the banner. These edits live only for the app session.

### The line on the session row

`SessionPlacePresentation.rowLabel`, display only:

- It leads with the branch that the session's work merges into: `SessionTargetBranch.resolve` over the bound target's own `branch`, else its nearest ancestor's. An unbound session uses the targets its agent linked; several branches read `⎇ N target branches`.
- When that branch is the place's own, or there is none, the line shows the place.
- ` · N lanes` counts the session's other worktrees (`SessionLanes.roots` over `terminal_session_worktrees`, last seen in this run, folder still there). `last_at` moves forward once per run; `first_at` never changes, and cleanup reads only `first_at`.

## Locks and guards around git

**Worktree lock.** Every `git worktree add`, `remove` and `prune` that Watchtower runs holds a flock on `<git common dir>/watchtower-worktree.lock` (`workbenchgit.LockWorktrees`), so parallel starts, coach publishes and cleanups never read a registration that another one is changing.

- A coach publish also fetches under it, because a fetch walks every worktree's `HEAD`, and an add in progress has a placeholder one. So a placement or a cleanup may wait one fetch budget (60 s).
- A lock file that cannot be created (read-only `.git`) runs git without the lock. Any other lock failure fails the call. The owner's own git commands do not take it.

**Symlinked worktrees folder.** Every add refuses a `.claude` or `.claude/worktrees` that is not a real folder, checked under the lock right before `worktree add`, because git would follow the link out of the repository.

**Unattended adds.** Worktrees that Watchman makes carry `workbenchgit.WithUnattendedCheckout`, because a repository's config can name commands and nobody watches. The one `worktree add` then runs as `gitbin.ExecUnattendedCheckout`:

- No hook, fsmonitor, signature check or alternate-refs command; transports `http:https:ssh` only, narrowed by the daemon's own `GIT_ALLOW_PROTOCOL` and never widened; its own process group, killed whole when the call ends.
- Filter drivers and git-lfs extensions that are not in the owner's global or system config are blanked. The exception is `filter.lfs.*` whose winning value is exactly git-lfs's own, so real LFS content is checked out.
- The folder's credential helpers, `core.sshCommand` and `core.askPass` are replaced by the owner's, because a kept git-lfs may download.
- A repository whose own config has any `include.path` or `includeIf` is refused before anything is made (`gitbin.ErrRepositoryInclude`): such an include may hold only inside the new worktree. So is a key that `-c` cannot express (`gitbin.ErrFilterGuard`).
- Only the checkout is guarded. Git commands that the session runs later use the repository's config. Worktrees that the owner starts are not guarded.

## Limits

- Ports and databases are shared between worktrees.
- An agent started outside Watchtower is not seen as working in the folder.
- A `cd` inside one long tool call shows at its `PostToolUse`. A plain copy of the repository counts as `outside`. Standalone terminals record no `cwd`.
- Knowledge search and the phone's branch stay on the main folder.
- A lane worktree counts until it is cleaned up.
