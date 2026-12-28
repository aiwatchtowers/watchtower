# Terminals in a workbench

A terminal is a plain shell that lives in a workbench's sessions panel next to its agent sessions. Use it to run a build, a test or `git` in the workbench's folder, without leaving Watchtower.

## Why use it

An agent session's terminal belongs to the agent. **New Terminal** gives you a shell of your own in the workbench's folder, and it stays in the list with the sessions of that workbench.

## How it works

A new terminal opens in the root of a bench folder, never in an agent's worktree. On a bench with several folders, the top **New Terminal** entry and ⇧⌘T use the folder ⌘T would: that of the session in focus, else of the first one on screen; with none, the folder opened in Files, then the home folder. A worktree is removed after its session, and an open terminal in it would block that. To look inside one, `cd` there, and leave it when you are done.

⌘-click a file path the terminal prints to open the file. Paths resolve against the folder the terminal started in, not a folder you `cd` into later.

It is named after your shell and the folder, such as **zsh — acme**. It is a shell, not an agent: it has no target, no AI title, no Workchat, no **Report** and no **Review**. Its caption reads only **Running** or **Not running**, and ⌃` does nothing in it.

It lives as long as a session does. Updating Watchtower or **Keep Sessions and Quit** leaves it running. The iPhone does not list terminals.

## Using it

### Open a terminal
<!-- learn
id: terminal-new-in-bench-folder
title: Open a terminal with ⇧⌘T
text: Press ⇧⌘T on a workbench page to open a shell in the workbench's folder.
replaces: [terminal-new-terminal]
changed: It opens in the bench folder's root, no longer in an agent's worktree.
area: development
level: next
kind: shortcut
since: 0.36.0
action: nav:projects
-->

- **Workbench → New Terminal** (⇧⌘T) opens one in the bench folder's root.
- Every New session menu has **New Terminal** after the agents: the panel's **+** (hold it for the menu; a click starts your default agent), a session strip's menu and an empty pane. On a bench with several folders, each **in <folder>** submenu has one too; it opens in that folder's root.
- **In This Folder** and **In Its Own Worktree** have no terminal: a worktree belongs to an agent session.

### Keep or clear it

- Right-click it for **Rename…** and **Delete…**, as on any session.
- Type `exit` and it stays in the list as **Not running**; **Restart** on its pane starts a new shell in the same folder.
- A terminal never moves to **▸ N finished**. It stays until you delete it.

## When it's empty or wrong

- **The terminal opened in the bench folder's root, not the session's worktree.** It always does; `cd` to the worktree if you need it.
- **It opened in the home folder and the panel says the folder left the bench.** The **in <folder>** entry, or the session in focus, uses a folder removed from the bench since.
- **It does not start and its pane reads "The folder <path> no longer exists."** The folder it started in was removed or moved, so there is nowhere to open it. Put the folder back or delete the terminal.
- **A terminal's strip has no Report or Review.** A terminal has no Workchat, report or branch of its own; reports and Branch review are for agent sessions. With no agent on the bench, the title row's **Session** tab shows the terminal.

## Related

- [Sessions](sessions.md), [Folders and sub-sessions](folders.md), [Updates and quitting](updates-and-quitting.md)

For developers: [docs/features/workbench.md](../../../features/workbench.md)
