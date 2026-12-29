# Antigravity

A workbench session can run Antigravity CLI (`agy`), Google's coding agent, instead of Claude Code. The board, asks, comments, reports and resume work the same way. Use this page to start Antigravity sessions, see what is different, and fix an install.

## Why use it

You may already have an Antigravity plan, or want one more agent on the same board. A session's agent is its own choice, so one workbench can hold sessions of several agents side by side.

Antigravity can also be the provider for Watchtower's own AI features. That is a separate choice; see [AI providers, models and cost](../../concepts/ai-providers-and-cost.md).

## How it works

**Settings → System → Workbench → Default Agent** picks the agent for a plain new session and **Work on It**. The new-session menus can start any installed agent. Antigravity sessions carry an **Antigravity** tag.

Watchtower keeps its hooks and board connection in two files of the workbench folder, `.agents/hooks.json` and `.agents/mcp_config.json`, and its skill in `.agents/skills`. Your own entries stay, and new files are kept out of git unless that would hide a file of yours. A new workbench or added folder gets them when Antigravity is installed; so does a new worktree made for an Antigravity session, or made in the terminal with no agent named. If that step fails, the workbench shows why, and its first setup session runs Claude Code even when Antigravity is the default: choose **Re-run Setup** in the **…** menu next to the workbench's name.

Differences from Claude Code you may notice:

- **Start brief.** The board summary and your [session instructions](instructions.md) reach the session with its first message, and again with the first message after a resume.
- **Start.** A session starts in `accept-edits` mode. Before its first signal the row says **May be waiting in the terminal**: Antigravity may be asking whether to trust the folder, or showing its first-run setup. Look at the terminal.
- **Permissions.** Antigravity reports no permission question, so the session never shows **Needs approval**. Answer in the terminal.
- **While a tool call is open**, Watchtower types a line or an answer but does not press Return, so it cannot answer a permission question by accident. Return follows by itself when the tool ends. It does not when you typed there, the session ended, or something else may be waiting: if the line is still in the prompt after the tool ends, look at the terminal and press Return. If you press Return while the tool call is open, Watchtower cannot tell whether that sent the line, and never sends it again: look at the terminal.
- **A session started without a first prompt** (a plain new session), or resumed, needs your first message in the terminal on the Mac. Until then, lines from the chat field, the iPhone and other sessions wait.
- **Workchat.** A line you send while Antigravity works waits for the end of the turn: **Queued · sends when the agent stops**.
- **iPhone.** You can write to the session and finish it once a turn has ended. You cannot stop a turn or answer a permission question.
- **Messages from other sessions** never wake a stopped Antigravity session.
- **Idle notices** are not available for Antigravity sessions.
- **Watchman** cannot take an Antigravity session.
- **Usage** shows tokens, not money.

## Using it
<!-- learn
id: antigravity-agent
title: Run Antigravity as the agent
text: Pick Antigravity from the new-session menu, or make it the **Default Agent** in **Settings → System → Workbench**.
area: development
level: next
kind: feature
since: 0.37.0
action: nav:projects
-->

1. Install Antigravity CLI in Terminal: `curl -fsSL https://antigravity.google/cli/install.sh | bash`.
2. Run `agy login` and sign in.
3. In a workbench that was there before, choose **Re-run Setup** in the **…** menu.
4. Start a session with **+** or **Work on It**, and pick Antigravity if it is not the default.

## When it's empty or wrong

- **"(not installed)" next to Antigravity.** Watchtower cannot find the `agy` command. When Antigravity is the default, **Settings → System → Workbench** shows a path field for it. If it is also your AI provider or reserve, the field is under **Settings → System → AI**.
- **The row stays at "May be waiting in the terminal".** Answer the question in the terminal, or type your first message. If nothing is asked there, the folder may not have the files yet: choose **Re-run Setup**, then start the session again.
- **Setup reports one of the two files.** Watchtower cannot merge into it safely (it is not a JSON object, its `mcpServers` or the `watchtower-workbench` entry there is not one, or it links out of the folder), so it left it alone. Fix it and run setup again.
- **A resumed session starts a new conversation.** The saved one is gone, and Watchtower says so instead of opening an empty one without a word.
- **A state changes late after you stop a turn.** Antigravity sends no signal for a stopped or declined turn; Watchtower reads it from the conversation file.

## Related

- [Sessions](sessions.md)
- [Codex](codex.md)
- [GitHub Copilot](copilot.md)
- [Workbench](README.md)

For developers: [docs/features/agy-harness.md](../../../features/agy-harness.md)
