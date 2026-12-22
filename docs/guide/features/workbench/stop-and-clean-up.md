# Stop what holds a worktree

A deleted session stays under **▸ N finished** while a program still runs in one of its worktrees. **Stop and Clean Up…** ends the programs you confirm, then [cleans up](worktrees-and-cleanup.md#what-a-delete-cleans-up).

## Why use it
<!-- learn: none -->

A forgotten dev server or shell can keep gigabytes on disk. This finds it for you and stops it, with no terminal and no process ids to look up.

## How it works
<!-- learn: none -->

The button replaces **Clean Up Again** while a program runs in a worktree. It lists the programs and whose they are, your own included, such as a shell you opened there.

On confirm Watchtower asks them to quit, waits up to 5 seconds and cleans up. Nothing is force-quit, and uncommitted and unpushed work stays.

Some programs are never stopped, and their row says **Will not stop** and why:

- one of a session that is not finished;
- one of another Watchtower workspace or another user;
- Watchtower itself;
- one whose folder or owner cannot be read;
- one that shares a worktree with any of these, one that started an unfinished or other-workspace program, and one in a worktree where an unfinished session's agent works.

## Using it
<!-- learn
id: stop-and-clean-up-button
title: Stop what keeps a worktree
text: If a deleted session reads **Not fully cleaned**, **Stop and Clean Up…** lists what runs there before stopping it.
area: development
level: power
kind: feature
since: next
action: nav:projects
-->

1. Hover the **Not fully cleaned** row under **▸ N finished** (in a narrow panel, use its **⋯** menu) and choose **Stop and Clean Up…**. If nothing runs there any more, it cleans up at once.
2. Read the list. Each row shows the program, its folder, the session it belongs to, and the programs it started. Watchtower does not ask one working outside the worktree to quit.
3. Check any row reading **Could not tell whose it is: it has no running parent**. It is a leftover, usually a program that outlived what started it, and may be anyone's: check its name and folder.
4. Press **Stop and Clean Up**, or **Cancel** to leave everything as it is.

## When it's empty or wrong
<!-- learn: none -->

- **A program did not stop.** The row says so, such as **zsh (pid 5410) did not stop**, and its worktree stays. Quit it yourself, then choose **Stop and Clean Up…** again.
- **"Nothing to stop for “T”".** None of the listed programs may be stopped. Each row says why; the worktrees stay while they run.
- **"Its worktree will stay: …".** Something else, such as uncommitted changes, keeps that worktree even after the stop.
- **Not fully cleaned: could not list the processes.** Choose **Clean Up Again**.

## Related
<!-- learn: none -->

- [Worktrees and cleanup](worktrees-and-cleanup.md): what cleanup removes and what it keeps.

For developers: [docs/features/workbench.md](../../../features/workbench.md)
