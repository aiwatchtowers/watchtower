# Workbench

A workbench is a folder on your Mac, usually a code repository, that a coding agent works in. It comes with a board of targets that outlives any one agent session. Watchtower keeps the overview: what is being worked on, what is blocked, and what the agent needs from you.

## Why use it

Coding agents are good at a task and bad at remembering the plan. A workbench gives the agent a shared place for the plan, and gives you one screen that answers "where are we, and is anything waiting on me?"

The agent files an ask when it needs your review or a decision. You come back to the Workbench tab and see the state without reading any terminal history.

## How it works

A workbench has four parts:

- **The folder.** Any folder; the workbench takes its name. Watchtower sets the folder up for the agent with a skill, hooks and a local connection to the board. All of it is local to your Mac and excluded from git.
- **The board.** Targets as a tree: a feature, its tasks, their status and comments. The agent reads and changes it through Watchtower's tools; you edit it on screen. See [Board and targets](board-and-targets.md).
- **Sessions.** Claude Code, Codex, OpenCode, Antigravity or Copilot in Watchtower's terminal there. A dot shows whether each works, waits or has finished. See [Sessions](sessions.md).
- **Asks.** When the agent needs a review, a check or a decision, it files an ask and works on what doesn't depend on you. See [Asks](asks.md).

Nothing here changes your own terminal workflow. A session started in your own terminal app sees the same board.

## Using it
<!-- learn
id: workbench-add-folder
title: Bind a folder to a workbench
text: Open **Workbench**, pick a folder, and the agent proposes a first board for you to agree to.
area: development
level: basics
kind: feature
since: 0.24.0
action: nav:projects
done_when: workbench.bound
-->

1. Open the **Workbench** tab. With no workbench yet, press **Choose Folder…** and pick a folder, or make an empty one. To add another, click the folder button next to **Workbenches** (or **Open Folder…** in the switcher). A folder that already has a workbench opens it; any other becomes a new one. Watchtower adds its setup files there.
2. The terminal opens with the agent running. It reads the folder's README and docs, fills in the description and proposes a first board. Nothing is created until you agree; the proposal arrives as an ask in **Waiting for you**.
3. Start work on a target with **Work on It** on its card. The agent takes it from there.
4. Check back on the board and answer asks as they come.

### Find your way around the workbench

The window's title row carries the workbench: its name (with the sessions panel hidden, click it to switch workbench), then the **Session** and **Board** tabs (and an open file's). At the right are the ⚡ automations menu, the **Analytics** icon, the split button and **…**. **…** starts with **Show in Finder**. Hovering the name shows the path.

**Session** shows a session; with none open it opens the most recent one, or starts one. A file's tab shows the editor, ✕ closes it. With the split on, a tab shows its view beside the other pane, and turning it off closes that pane.

Each session pane has a strip on top with the session's state dot and name and a ▾ to pick another session or start a new one, a [status chip](sessions.md#session-states), a folder chip, one button for the other mode (**Terminal** or **Workchat**), **Report** and **Review**. **Review** shows when there is something to review; see [Branch review](diff-review.md). The ▾ lists sessions in the panel's order, finished last. The [branch menu](branches.md) opens from the folder chip of the session the page follows, or the title row. In a split, a Board, Files or Analytics pane gets a like strip with a picker, expand and close.

### Run a workbench automation from the ⚡ menu
<!-- learn
id: workbench-automation-menu
title: Run a workbench automation
text: Every button-run automation of a workbench is an item in its ⚡ menu; one click starts the run.
area: development
level: power
kind: tip
since: 0.24.0
action: nav:projects
-->

Every automation of the workbench that runs **When I press a button** is an item in the ⚡ menu, in the order of their file names. **New Automation…** at its end makes a new one for this workbench. A click starts the run; one set to ask first shows "Run <label>?" with **Run** and **Cancel**. While a run is going, the ⚡ icon spins and its item shows the run in Automations.

An item that says why it is not runnable: **Needs your confirmation**, **Disabled** and **Parse error**. All three open its card. If the run could not start, "Could not run <label>" says why. See [Recipes and templates](../automations-recipes.md#workbench-recipes).

A folder inside Documents, Desktop, Downloads or a cloud-synced folder shows a warning first, because macOS may ask to allow access. The warning comes before anything is created.

The agent writes board text in the language you use with it. Write to it in another language and the board follows; what is already on the board is not translated.

## When it's empty or wrong

- **"A workbench is a folder where agents work for you".** You have no workbench. Press **Choose Folder…**; if it fails, the reason is under the button.
- **A session shows only a green dot, no state caption.** The folder was set up by an older Watchtower. In the title row's **…** menu, **Repair install** adds what is missing, or **Re-run Setup** brings it fully up to date. It only adds: the board, comments, asks and description stay as they are.
- **An orange install icon next to the workbench name.** Something in the folder install is missing. Hover it for the list, then use **Repair install**.
- **An orange install icon saying "Set up under the old Projects name".** The folder was set up before the rename to Workbench, and that setup no longer works. Choose **Repair install** (or **Re-run Setup**) in the **…** menu: it migrates the folder. If you edited the old skill, your copy is kept; delete it yourself.
- **A state shows only for sessions started in Watchtower's terminal.** A session in your own terminal app, or in a standalone terminal under **Terminals**, reports no state and has no board tools.
- **Workbench targets do not show elsewhere.** They live only on their board, not in Targets, the day plan or Catch Up. The daily briefing mentions workbench activity on its own.
- **Deleting a workbench** (**…** → **Delete…**) removes the board, asks and comments and what Watchtower installed in the folder. Your files stay. It also removes the spare worktree kept ready for the next new session, unless that has changes or a session holds it.

Session or ask stuck? See [A Workbench session or ask is stuck](../../troubleshooting/workbench-session-or-ask-stuck.md).

## More pages

- [Board and targets](board-and-targets.md): the board, Kanban, grouping, archive, drift check.
- [Sessions](sessions.md): states, the sessions panel, reports, starting and resuming.
- [Folders and sub-sessions](folders.md): several repositories on one bench, sub-sessions and agent messages.
- [Agents working together](agents-together.md): channels, claims and waking a stopped session.
- [Workchat](workchat.md): a session's dialog as a chat you can drive it from.
- [Asks](asks.md): reviews, checks and questions, how answers reach the agent, and **Not clear?**.
- [The ask guard](ask-guard.md): a question typed in the terminal still reaches you as an ask.
- [Code viewer](code-viewer.md): the Files pane, Open Quickly and go to definition.
- [Switching branches](branches.md): switch, fetch and check out branches safely.
- [Worktrees and cleanup](worktrees-and-cleanup.md): own worktree per session, cleaning up after a session.
- [Stop what holds a worktree](stop-and-clean-up.md): stop the programs that keep a deleted session's worktree.
- [Reviewing a spec or plan](spec-review.md): the independent reviewer for specs and plans.
- [Discussing a spec review](spec-review-discuss.md): the short version of a spec and a thread on every finding.
- [Branch review](diff-review.md): guided review of a session's changes.
- [Reviewing a big branch](big-branch-review.md): chapters at once, danger first, AI per chapter.
- [Branch reviewer](branch-reviewer.md): an independent, read-only reviewer to question about a branch.
- [Methodology](methodology.md): the workflow file and **Project Setup…**.
- [Your instructions](instructions.md): directions every agent follows, and suggestions.
- Other agents: [Codex](codex.md), [OpenCode](opencode.md), [Antigravity](antigravity.md), [Copilot](copilot.md).

For developers: [docs/features/workbench.md](../../../features/workbench.md)
