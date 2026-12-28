# OpenCode

A workbench session can run OpenCode instead of Claude Code, Codex or GitHub Copilot. The board, asks, comments, reports and resume work the same way. Use this page to start OpenCode sessions, see what is different, and fix an OpenCode install.

## Why use it

You may already use OpenCode with your own AI provider, or want one more agent on the same board. A session's agent is its own choice, so one workbench can hold sessions of different agents side by side.

OpenCode can also be the provider for Watchtower's own AI features. That is a separate choice; see [AI providers, models and cost](../../concepts/ai-providers-and-cost.md).

## How it works

**Settings → System → Workbench → Default Agent** picks the agent for a plain new session and **Work on It**. The new-session menus can start any installed agent; one that is not installed shows "(not installed)". Watchtower needs OpenCode 2; an older version counts as not installed.

There is nothing to set up per folder. For each session Watchtower makes a config folder of its own with its plugin and tools in it. Your own OpenCode settings still apply, and Watchtower never writes to your OpenCode folder.

Differences from Claude Code you may notice:

- **Permissions.** If your settings say nothing about permissions, Watchtower makes OpenCode ask before it runs a command or changes a file. Rules of yours that OpenCode can read are never changed; if some cannot be read, Watchtower says so in the terminal and adds the questions. Answer in the terminal; there is no card in Workchat or on the iPhone.
- **Model.** The session uses the model OpenCode picks or the one you last used in it. Change it inside OpenCode.
- **Your session instructions and the board summary** are read each time a session is started or resumed. The summary leaves out recent Slack, Jira and Confluence activity; the agent can search for it.
- **Session titles** are written by AI from your own first messages. A name you give a session yourself stays.
- **Lines and answers** wait while OpenCode works, and go in when its turn ends.
- **Questions in the terminal.** When OpenCode itself opens a question or a form, the session shows **Needs approval**. Answer it in the terminal; the session then shows **Working** again, or **Idle** when no turn runs.
- **iPhone.** You can write to a session; you cannot answer its permission or stop its turn.
- **A failed turn** shows a red **Error: …** state with the kind of error when OpenCode names it. The full text is in the terminal. The next turn clears it.
- **Messages from other sessions** never wake a stopped OpenCode session.
- **Idle notices** are not available.
- **Watchman** takes a session once OpenCode has loaded Watchtower's plugin. If the plugin stays silent or its check stops answering, Watchtower stops the handed-over session and tells you in **Inbox → Watchman**.
- **Switching conversation** inside OpenCode is not followed by Watchtower.

## Using it
<!-- learn
id: opencode-agent
title: Run OpenCode as the agent
text: Pick OpenCode from the new-session menu, or make it the **Default Agent** in **Settings → System → Workbench**.
area: development
level: next
kind: feature
since: 0.36.0
action: nav:projects
-->

1. Install OpenCode in Terminal: `curl -fsSL https://opencode.ai/v2/install | bash`, or `npm install -g @opencode/cli`.
2. Run `opencode auth login` and pick your provider there.
3. In a workbench, hold **+** and choose **New OpenCode session**, or open a target's menu and choose **Work on It with OpenCode**. When OpenCode is the default agent, just click **+** or **Work on It**.

### Hand a session to Watchman
<!-- learn
id: opencode-watchman
title: Hand an OpenCode session to Watchman
text: Press **Watchman** on the session's strip: it answers the agent's asks and reviews until you take the session back.
area: development
level: power
kind: feature
since: 0.36.0
action: nav:projects
-->

Press **Watchman** on the session's strip, or hand over its target; see [Watchman](../watchman.md). OpenCode's own permission questions are answered only when the call is plainly allowed or refused. The rest wait for you in the terminal.

## When it's empty or wrong

- **"OpenCode can't enforce Watchman's limits".** The plugin has not reported since the session started. Exit OpenCode in its terminal, press **Restart**, then hand the session over again. If Watchtower was updated while sessions were running, they still run in the old helper (the message calls it the terminal host), and a restart alone does not help: stop all sessions and terminals and wait a little over a minute, so the old helper quits, then start the session again. See [Updates and quitting](updates-and-quitting.md).
- **"Stopped: OpenCode did not load Watchtower's plugin…"** in **Inbox → Watchman**. Nothing checked the agent's calls, so the session was stopped. **Restart** it; if it stops again, update OpenCode and Watchtower. Watchman does not go on to the target's next task by itself until a restarted session works or you mark the item done. You can also finish or delete the stopped session, take the target back and hand it over again.
- **"(not installed)" next to OpenCode.** Watchtower cannot find OpenCode 2. Run `opencode upgrade` if you have an older one. If it is installed in an unusual place, type its path into **OpenCode CLI path**: in **Settings → System → AI** when OpenCode is your preferred provider, otherwise in **Settings → System → Workbench** when it is the **Default Agent**.
- **Watchtower prints a line in the terminal as the session starts.** It says what could not be applied, for example an `opencode.json` of yours that cannot be read. The session starts without the settings in that file.
- **Working · not watched.** Watchtower lost the session's events and holds everything it would type. Exit OpenCode in its terminal, then press **Restart**. You can still type in the terminal.
- **The session stays on Running and never shows its turns.** OpenCode did not load Watchtower's plugin, often after an OpenCode update. Exit OpenCode in its terminal, then press **Restart**.
- **Couldn't read OpenCode's transcript** in Workchat. Part of the chat may be missing there; the terminal has all of it. Watchtower tries again by itself. If Workchat says that this OpenCode writes a chat format Watchtower does not know, use the terminal and update Watchtower.

## Related

- [Sessions](sessions.md)
- [Codex](codex.md)
- [GitHub Copilot](copilot.md)
- [Antigravity](antigravity.md)
- [Workbench](README.md)

For developers: [docs/features/opencode-harness.md](../../../features/opencode-harness.md)
