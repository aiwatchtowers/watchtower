# GitHub Copilot

A workbench session can run GitHub Copilot CLI instead of Claude Code or Codex. The board, asks, comments, reports and resume work the same way. Use this page to start Copilot sessions, see what is different, and fix a Copilot install.

## Why use it

You may already have a GitHub Copilot plan, or want one more agent on the same board. A session's agent is its own choice, so one workbench can hold Claude Code, Codex, OpenCode and Copilot sessions side by side.

Copilot can also be the provider for Watchtower's own AI features. That is a separate choice; see [AI providers, models and cost](../../concepts/ai-providers-and-cost.md).

## How it works

**Settings → System → Workbench → Default Agent** picks the agent for a plain new session and **Work on It**. The new-session menus can start any installed agent; one that is not installed shows "(not installed)". Copilot sessions carry a **Copilot** tag.

There is nothing to set up per folder. Before each start Watchtower checks one small file of its own, `hooks/watchtower.json` in Copilot's home folder (`~/.copilot`, or the folder your `COPILOT_HOME` names), and writes it when it is missing. Copilot uses it to tell Watchtower what a session is doing. Outside a Watchtower terminal it does nothing, and Watchtower never changes a file there that it did not write.

Differences from Claude Code you may notice:

- **State** appears with your first message. Until then the session shows no state.
- **Permissions.** Copilot asks in its own terminal, and the session shows **Needs approval**. There is no card to answer in Workchat or on the iPhone.
- **The first message** goes in the terminal on the Mac, not in the chat field or from the iPhone. Before it, a line in the chat field shows **Waiting: sends after a turn ends. Start one in the terminal**.
- **Workchat.** A line you send while Copilot works waits for the end of the turn: **Queued · sends when the agent stops**. Waiting lines in the chat field are lost when you restart Watchtower.
- **Answers to asks.** An answer you give while Copilot works goes into the current turn. A command Copilot was waiting for goes on in the background, and Copilot may reply only to your answer. While the session shows **Needs approval**, the answer waits.
- **iPhone.** You can write to a Copilot session once a turn has ended. Until then your line waits. A session opened or resumed with no message yet holds your lines until its first turn ends, so type the first message in the terminal on the Mac. You cannot stop a turn from the phone.
- **Messages from other sessions** never wake a stopped Copilot session. They wait until you resume it, type a message on the Mac and that turn ends.
- **Idle notices** are not available for Copilot sessions.
- **Watchman** can take Copilot sessions.
- **Usage** shows in Copilot's own **AI credits**, not in money.

## Using it
<!-- learn
id: copilot-agent
title: Run GitHub Copilot as the agent
text: Pick Copilot from the new-session menu, or make it the **Default Agent** in **Settings → System → Workbench**.
area: development
level: next
kind: feature
since: 0.36.0
action: nav:projects
-->

1. Install Copilot in Terminal: `brew install copilot-cli`, or `npm install -g @github/copilot`.
2. Run `copilot login` and sign in.
3. In a workbench, start a session with **+** or **Work on It**, and pick Copilot from the menu if it is not the default.

## When it's empty or wrong

- **"(not installed)" next to Copilot.** Watchtower cannot find the `copilot` command. When Copilot is the default, **Settings → System → Workbench** shows a path field for it. If it is also your AI provider or reserve, the field is under **Settings → System → AI**.
- **"Watchtower's Copilot hooks are not installed, so the board will not follow this session".** The notice gives the reason. The session still runs, but shows no state, and a line in the chat field says **Cannot send: the agent's hooks are missing, so Watchtower cannot see when it is free. Type in the terminal**. Press **Cancel** to get the text back, and type it in the terminal. Fix the cause and start the session again. If the file `hooks/watchtower.json` is another tool's, rename it first.
- **The first session in a new `COPILOT_HOME` shows no state.** Watchtower does not create that folder; Copilot does. Stop and resume the session.
- **Resume ends with an error from Copilot.** It has no saved conversation for this session. Press **Start fresh**.
- **"Watchtower could not check for an earlier Copilot conversation of this session".** Copilot's home folder could not be found or read, for example on a disk that is not connected. A new conversation starts.
- **You changed `COPILOT_HOME` and an old session still uses the old folder.** A session keeps the folder it started in, so its conversation is not lost. It moves only when its conversation is in the new folder too. Start a new session to use the new folder.
- **A session still shows Working after you stopped its very first turn.** Watchtower sees the stop only from the second turn on. Your next message on the Mac corrects it; a line from the iPhone waits until then.
- **Needs approval, but the terminal has no question.** Your own Copilot rules allowed the command. The state changes when the command ends.

## Related

- [Sessions](sessions.md)
- [Codex](codex.md)
- [Antigravity](antigravity.md)
- [Workbench](README.md)

For developers: [docs/features/copilot-harness.md](../../../features/copilot-harness.md)
