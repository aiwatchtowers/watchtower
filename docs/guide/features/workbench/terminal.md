# Terminals in a workbench

A terminal is a plain shell that lives in a workbench's sessions panel next to its agent sessions. Use it to run a build, a test or `git` in the folder a session works in, without leaving Watchtower.

## Why use it

An agent session's terminal belongs to the agent. To look at its worktree yourself, you would open your own terminal and find the folder. **New Terminal** opens a shell right there, and it stays in the list with the sessions of that workbench.

## How it works

A terminal opens where the work is. The top **New Terminal** entry and ⇧⌘T use the session in focus (else the first one on screen) and open in the folder it works in, its own worktree included. With no session on screen, the terminal opens in the root of the bench folder ⌘T would use. If the session's worktree is gone, it opens in the bench folder's root.

A terminal opened in a worktree works in that worktree: ⌘-click a file path it prints and the file opens from the worktree, not from the bench folder's main checkout. Paths resolve against the folder the terminal started in, not a folder you `cd` into later.

It is named after your shell and the folder, such as **zsh — acme**. It is a shell, not an agent: it has no target, no AI title, no Workchat, no **Report** and no **Review**. Its caption reads only **Running** or **Not running**, and ⌃` does nothing in it.

It lives as long as a session does. Updating Watchtower or **Keep Sessions and Quit** leaves it running. The iPhone does not list terminals.

## Using it

### Open a terminal
<!-- learn
id: terminal-new-terminal
title: Open a terminal with ⇧⌘T
text: Press ⇧⌘T on a workbench page to open a shell where the focused session works.
area: development
level: next
kind: shortcut
since: 0.29.9
action: nav:projects
-->

- **Workbench → New Terminal** (⇧⌘T) opens one where the focused session works.
- Every New session menu has **New Terminal** after the agents: the panel's **+** (hold it for the menu; a click starts your default agent), a session strip's menu and an empty pane. On a bench with several folders, each **in <folder>** submenu has one too; it opens in that folder's root.
- **In This Folder** and **In Its Own Worktree** have no terminal: a worktree belongs to an agent session.

### Keep or clear it

- Right-click it for **Rename…** and **Delete…**, as on any session.
- Type `exit` and it stays in the list as **Not running**; **Restart** on its pane starts a new shell in the same folder.
- A terminal never moves to **▸ N finished**. It stays until you delete it.

## When it's empty or wrong

- **The terminal opened in the bench folder's root, not the worktree.** The session's worktree was removed; `cd` to where you want to be.
- **It opened in the home folder and the panel says the folder left the bench.** The **in <folder>** entry named a folder removed from the bench since.
- **It does not start and its pane reads "The folder <path> no longer exists."** The bench folder itself was removed or moved, so there is nowhere to open it. Put the folder back or delete the terminal.
- **A terminal's strip has no Report or Review.** A terminal has no Workchat, report or branch of its own; reports and Branch review are for agent sessions. With no agent on the bench, the title row's **Session** tab shows the terminal.

## Related

- [Sessions](sessions.md), [Folders and sub-sessions](folders.md), [Updates and quitting](updates-and-quitting.md)

For developers: [docs/features/workbench.md](../../../features/workbench.md)
