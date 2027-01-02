# Codex

A workbench session can run Codex instead of Claude Code. The board, asks, comments, session states, reports and resume work the same way. You use this page to choose which agent starts and to fix a Codex install.

## Why use it

You may prefer Codex for some tasks, or run both on one board. A session's agent is its own choice: the same workbench can hold a Claude Code session and a Codex session side by side.

## How it works

**Settings → System → Workbench → Default Agent** picks the agent for a plain new session, **Work on It** and a session started from the iPhone. The new-session menus list each agent and can start any installed one. An agent that is not installed shows "(not installed)" and is disabled. Codex rows carry a **Codex** tag.

When Watchtower sets up a workbench and finds Codex, it also sets up the Codex part: the same skill in `.agents/skills`, and trust for Watchtower's hooks, asked from Codex itself.

Hook trust is a one-time setting for all folders. A workbench created before you installed Codex shows "Codex: not set up", and **Set up Codex** does it on demand. The notice is orange only after a setup failed.

Differences from Claude Code you may notice:

- Resume works only when Codex left a rollout file for the session. Without one, the session starts again.
- Session titles come from Codex's own history.
- Answers and review lines reach a running session through Codex's own input, so your draft stays. When Watchtower has to type a line, Return submits and Ctrl+J starts a new line.
- **Hand to Session** (⌥⌘↩ from a code question) works with either agent.
- A turn that stops on an error, such as a usage limit or a provider error, shows **Error: …** within a couple of seconds, for example "Error: usage limit exceeded". Your next prompt clears it. Watchtower reads this from Codex's session log, also while the app is closed.
- When Watchtower cannot read that log, the session shows **Working · not watched** instead of a plain **Working**. Hover over it for the reason. Watching starts again with your next prompt. An automation waiting on such a session gets "not watched" right away and reports it; it never counts it as done.
- A line you send from Workchat while Codex works waits for the end of the turn: Codex can open a form mid-turn that Watchtower cannot see.
- With a Codex version that reports its terminal state, an automatic permission check shows **Working**. When Codex opens a permission dialog, the session shows **Needs approval**. Open the terminal on the Mac to answer it. With an older Codex or session host, Watchtower uses the permission request from the hook, which can also fire for automatic checks.
- Idle notices rely on an idle hook that Codex does not provide. **Notifications** in the sidebar shows **Idle notices are not available for Codex, OpenCode, Antigravity and Copilot sessions.** under the **Session stopped or finished** row.

## Using it
<!-- learn
id: codex-agent
title: Run Codex as the agent
text: Set **Default Agent** to Codex in **Settings → System → Workbench**, or pick Codex from the new-session menu.
area: development
level: next
kind: feature
since: 0.24.0
action: nav:projects
-->

1. Install Codex. Set **Default Agent** to Codex if you want it by default.
2. In a workbench that predates Codex, click **Set up Codex** in the notice next to the workbench name or in the **…** menu. Use **Repair install** only if Codex hooks are not trusted.
3. Start a session with **+**, or **Work on It**, and pick Codex from the menu if it is not the default.

## When it's empty or wrong

- **"(not installed)" next to Codex.** Watchtower cannot find the `codex` command. **Settings → System → Workbench** shows a path field for it when Codex is the default. If it is also your AI provider or reserve, the field is under **Settings → System → AI**.
- **"Codex: not set up".** Click **Set up Codex**.
- **A Codex session shows no state.** The hooks may not be trusted yet. Try **Repair install** (it is available only when something is broken), then start a new session.
- **A Codex session stays Working after you press Esc.** A Watchtower update added a Codex hook that is not trusted yet. Click **Repair install**, then start a new session.
- **A Codex session shows Working · not watched.** Watchtower cannot read the session's log: it is missing, compressed in a way it cannot read, unreadable, or not permitted. The session still runs; check it in its terminal. Your next prompt starts watching again.
- **Sessions only report from Watchtower's terminal.** A Codex run elsewhere has no board tools.

## Related

- [Sessions](sessions.md)
- [Antigravity](antigravity.md)
- [Workbench](README.md)

For developers: [docs/features/workbench.md](../../../features/workbench.md)
