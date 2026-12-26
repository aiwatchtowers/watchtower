# Stop what holds a worktree

A deleted session can come back under **▸ N finished** because a program still runs in one of its worktrees. **Stop and Clean Up…** ends the programs you confirm, then [cleans up](worktrees-and-cleanup.md#what-a-delete-cleans-up).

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
- one whose folder cannot be read, or whose session Watchtower fails to read or to match (a leftover, below, is the exception);
- one that shares a worktree with any of these, one that started an unfinished or other-workspace program, and one in a worktree where an unfinished session's agent works.

## Using it
<!-- learn
id: stop-and-clean-up-button
title: Stop what keeps a worktree
text: **Not fully cleaned** because a program runs in it? **Stop and Clean Up…** lists it before stopping it.
area: development
level: power
kind: feature
since: 0.35.2
action: nav:projects
-->

1. Under **▸ N finished**, hover a row that reads **Not fully cleaned** because a program runs in it (in a narrow panel, use its **⋯** menu) and choose **Stop and Clean Up…**. If nothing runs there any more, it cleans up at once.
2. Read the list. Each row shows the program, its folder, the session it belongs to, and the programs it started. Watchtower does not ask one to quit that neither works in the worktree nor runs from a file inside it.
3. Check the name and folder of any row reading **Could not tell whose it is: it has no running parent**: this is a leftover, whose session macOS hides, and the label does not prove its parent is gone. Confirming stops it too. The list has no per-program choice, so **Cancel** is the only way to spare it.
4. Press **Stop and Clean Up**, or **Cancel** to leave everything as it is.

## When it's empty or wrong
<!-- learn: none -->

- **A program did not stop.** The row says so, such as **zsh (pid 5410) did not stop**, and its worktree stays. The row says it also when your uncommitted changes keep that worktree anyway. Quit it yourself, then choose **Stop and Clean Up…** again.
- **"Nothing to stop for “T”".** None of the listed programs may be stopped. Each row says why; the worktrees stay while they run.
- **"Its worktree will stay: …".** Something else, such as unpushed commits, keeps that worktree even after the stop.
- **Not fully cleaned: could not list the processes.** Choose **Clean Up Again**.

## Related
<!-- learn: none -->

- [Worktrees and cleanup](worktrees-and-cleanup.md): what cleanup removes and what it keeps.

For developers: [docs/features/workbench.md](../../../features/workbench.md)
