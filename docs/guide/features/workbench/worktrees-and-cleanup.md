# Worktrees and cleanup

Watchtower gives each agent session its own git worktree, so parallel agents never overwrite each other, and tidies up what a session leaves. It is for anyone running several agents in one repository.

## Why use it

Two agents in one folder edit the same files; a worktree gives each its own checkout and branch. The price is disk, several GB with a warm build, which cleanup frees safely.

## How it works

### Where a new session starts
<!-- learn
id: worktrees-parallel-agents
title: Run agents side by side in worktrees
text: Start a second session while an agent works and it gets its own git worktree, so they never clash.
area: development
level: next
kind: feature
since: 0.24.0
action: nav:projects
-->
<!-- learn
id: worktrees-starting-at-once
title: A new session shows up at once
text: A new session appears in the list right away and reads **Starting…** while its worktree is made.
area: development
level: next
kind: tip
since: 0.25.0
action: nav:projects
-->
<!-- learn
id: worktrees-setup-command
title: Prepare each new worktree
text: Set **Worktree Setup Command…** in the **…** menu, such as a dependency install, to run before the agent starts.
area: development
level: power
kind: feature
since: 0.24.0
action: nav:projects
-->

A plain new session, or **Work on It** on a card, starts in the folder, or in a new worktree if a live agent already works there. It is a branch `wt/<name>` under `.claude/worktrees/` at the folder's current commit, without uncommitted changes; the session reads **Starting…** until ready.

In the home folder a spare, made ahead, starts the next in about a second. With Git LFS set up only in the repository's settings, run `git lfs pull` in it.

The new-session and **Work on It** menus offer **In This Folder** and **In Its Own Worktree**. If git can't make one, the session starts in the folder and says why.

`.worktreeinclude` at the repository root lists ignored files, such as `.env`, copied into worktrees.

**Worktree Setup Command…** in the **…** menu sets a shell command each new worktree runs before the agent starts; a failure doesn't stop the agent. Not on resume.

**Show Worktree in Finder** opens a session's worktree. Resuming a session whose worktree was deleted re-creates it from its branch; with the branch gone, or one its agent never used there, the row says to start a new session.

### What the session line shows
<!-- learn
id: worktrees-session-line-branch
title: See a session's branch and lanes
text: The line under a session names the task's branch, such as **⎇ feature/login · 3 lanes**; hover for the folders.
area: development
level: next
kind: tip
since: 0.27.0
action: nav:projects
-->

The line under a session shows where its agent works: **main folder · main**, **⑂ name · branch** in a worktree, or **worktree removed**.

A session on a task with a branch shows the branch its work merges into, such as **⎇ feature/login** (a task without one uses its group's); different branches read **⎇ 2 target branches**.

A helper the agent starts in its own worktree is a lane, counted at the end: **⎇ feature/login · 3 lanes**. Only existing lanes of this run count.

### What cleanup removes

A session's own cleanup (Watchtower's: auto mode blocks an agent's `git worktree remove`) removes only what it created, never work:

- A worktree is kept when it has uncommitted or untracked changes, holds ignored files that are not build caches, is locked (unless merged and idle 3 days), is in use by a process or another session, or its HEAD is in neither the default branch nor any remote ref.
- A branch is kept when it is the default branch, is checked out anywhere, or has commits not pushed.

A kept item shows its reason. Nothing is forced.

### What a delete cleans up

Once a deleted session's **Undo** bar goes away, the merged or pushed worktrees and branches it and its agents created are removed without asking. The panel reads **Cleaning up 2 sessions…**, then a notice such as **Cleaned up “Fix login flow”: removed 3 worktrees and 12 branches (~2.1 GB).** shows for six seconds.

- Kept on purpose, and named in the notice: uncommitted changes, unsaved ignored files, unpushed commits, a locked worktree (unless merged and idle 3 days), a git operation in progress, and branches when the default branch is unknown ("default branch unknown"). The session still goes.
- If Claude Code's subagent records are unreadable, the notice says **Could not read the subagent records of “T” — check the Clean Up screen.**
- Never touched, not mentioned: what the session did not create (the main folder, the default branch, an older worktree), a worktree an agent made in a folder of its own, or a branch made in the main folder. Remove those in Clean Up.
- If something could not be removed (a process runs in a worktree, git refused, the cleanup failed), the session comes back in **▸ N finished** with an orange line such as **Not fully cleaned: 1 worktree — a process is running in it.** Click it for its report and **Cleanup** section. Hover it, or use its **⋯** menu in a narrow panel:
  - **Clean Up Again** runs the cleanup again; the row reads **Cleaning up…** and goes once nothing is left.
  - **Delete Anyway** deletes the session now; what was not removed stays on disk and in Clean Up.
  - **Show in Clean Up** opens **Clean Up** for this session.

### What a finished session cleans up on its own
<!-- learn
id: worktrees-auto-cleanup-sweep
title: Idle worktrees clean up by themselves
text: By default, merged or pushed worktrees under .claude/worktrees/ go when a session ends or after 3 idle days; idle builds go too.
area: development
level: next
kind: feature
since: 0.29.6
replaces: [worktrees-auto-cleanup]
changed: Idle worktrees outside any session now clean up too, locked merged ones included.
action: nav:projects
-->

By default, within an hour of a session's finish, the daemon removes its merged or pushed worktrees and branches, stopping no process. One that ends without **finish_session** counts as finished after 24 hours idle. It retries hourly for 14 days. A session Watchtower put in a worktree cleans it up as soon as it exits on its own.

Every linked worktree under `.claude/worktrees/`, hand-made ones too, that no session uses and nothing touched for 3 days is checked hourly and removed only when every cleanup check passes (a workbench folder, or a locked branch with no commits of its own, stays), at most 20 per repository an hour. A locked merged worktree goes too: it is unlocked just before removal and relocked if that fails. Half-removed ones go to Clean Up.

A kept worktree loses only its build folders (`.build`, `DerivedData`, …): a locked one, or one the sweep above looks at, after 3 idle days, even if its session is open; one kept only for work at its session's end, unless a process runs in it. A language server (`gopls`, `clangd`) doesn't keep a worktree; other processes do.

Each workbench can change this: [Cleanup settings](worktree-cleanup-settings.md).

## Using it
<!-- learn
id: worktrees-clean-up-screen
title: Free disk from old worktrees
text: Choose **Clean Up Old Worktrees…** in the **…** menu; the Clean Up screen keeps anything that holds work.
area: development
level: next
kind: feature
since: 0.26.0
replaces: [worktrees-clean-up]
changed: Clean Up is now a screen you can leave while it removes in the background.
action: nav:projects
-->
<!-- learn
id: worktrees-clean-up-leftovers
title: Clear folders git does not know
text: **Not worktrees** on the Clean Up screen lists stray folders and files in .claude/worktrees/; tick each to remove it.
area: development
level: power
kind: feature
since: 0.29.8
action: nav:projects
-->
- Deleting a session (**Delete…**, the ✕ or ⌘⌫) cleans it up once its **Undo** bar goes away ([What a delete cleans up](#what-a-delete-cleans-up)).
- **Clean Up…** in the row menu, or **Clean Up Old Worktrees…** in the title row's **…** menu, opens the **Clean Up** screen; you can leave it while it runs. From a row it shows that session's worktrees and branches under a "Session: …" chip; its ✕ widens it to the whole repository. From the menu it lists every worktree and branch, with an owner hint. The spare is **Spare worktree for new sessions**, always kept.
- Nothing starts ticked. Tick rows, **⇧-click** for a range, or choose **Select All That Can Go** (⌘A, except in the search box); Esc clears the ticks. Narrow the list by search, **All / Worktrees / Branches / Leftovers**, age, owner and **Merged only**. A worktree's row includes its branch when that can go too.
- **Clean Up Old Worktrees…** also lists, under **Not worktrees**, folders and files in `.claude/worktrees/` that git doesn't know, with their size; a session's Clean Up does not. Only you remove them, a tick each: **Select All That Can Go** skips them. A **former worktree** lost its git record, so its uncommitted changes can't be checked; an **interrupted removal** is one a cleanup began. A link, a folder with its own git data, or one in use or changed in the last hour is kept.
- **Clean Up…** waits until every row is checked, asks once, then removes in the background: rows leave as they go, a bar reports "Freed ~X · removed …", and kept rows fold away with their reason.
- Close it with **Clean Up ✕** or by picking a session. One cleanup runs per workbench at once.
- Past 1 GB of removable worktrees, a banner "Old worktrees use ~N GB." appears once, after 30 seconds on the page; its **Clean Up…** opens the screen.

## When it's empty or wrong

- **Something is "kept".** Its reason is next to it, often uncommitted changes or unpushed commits. Fix that and run cleanup again.
- **A deleted session reads "Not fully cleaned: …".** Fix what it names, then **Clean Up Again**, or **Delete Anyway** to keep the files ([What a delete cleans up](#what-a-delete-cleans-up)).
- **A deleted workbench says "Kept n worktree(s) with work in them".** Work or a session keeps them.

## Related

- [Cleanup settings](worktree-cleanup-settings.md): the mode and cache folders per workbench.
- [Sessions](sessions.md): the place label and the session report's **Cleanup** line.
- [Code viewer](code-viewer.md): follows the session's worktree.

For developers: [docs/features/workbench.md](../../../features/workbench.md)
