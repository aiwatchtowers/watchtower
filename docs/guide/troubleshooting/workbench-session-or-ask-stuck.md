# A Workbench session or ask is stuck

You answered an ask and the agent did nothing, a session shows only a green dot, or it says **Working** while nothing happens.

## What you see

A highlighted line over the terminal after you answered an ask:

- "Answer saved — it goes to Claude once the permission prompt is resolved" (the agent's name varies), later "Still waiting for the permission prompt — Dismiss to send the answer through the session's brief instead".
- "Answer typed into the terminal — press Return to send".
- "Answer typed into the terminal — it goes by itself when the tool ends": nothing to do, Return now would answer the agent's permission prompt. If the line is still in the prompt after the tool ends, look at the terminal and press Return.
- "Answer copied — paste it into the terminal and press Return".
- "Answer saved — it goes to the session's brief when it starts".
- "The agent withdrew this ask — your draft is kept".
- "May not have reached the session. The answer is saved." beside the ask: it is not sent again, and the agent reads it in its next brief.

Or on the session row: only a green dot with no caption, an orange install icon next to the workbench name, or **Working** that never changes.

An agent says it can't read your answer (`verdict: required for a review`) → the session started before Watchtower updated; relaunch it (or run `/mcp` to reconnect). Your answer is kept.

## Why

Watchtower saves your answer first, then sends one line to that session through the agent's own input, or types it when there is none. It sends nothing into a permission prompt or to a session that is not running, and it does not submit a line typed next to your unsent text. The state captions come from the agent's own hooks, which exist only for sessions started in Watchtower's terminal and only when the folder install is complete.

A session that was running when Watchtower updated keeps the old ask tools, which read only answers with a verdict; a review answered with **Send answer** has none.

## Fix

1. **Waiting for the permission prompt:** answer the prompt in the terminal; the line follows. Or press **Dismiss** on the line, and the agent reads the answer from the session's next brief.
2. **Typed, press Return:** the agent's input already held text, or Watchtower could not tell whether the agent was free to take the line. Click the terminal and press Return. Pressing Shift+Tab before you answer does not cause this; Esc and Ctrl+C can, since they may put a queued message back in the input.
3. **Copied:** paste with ⌘V in the terminal and press Return.
4. **Session not running:** press **Resume** or **Restart**. The agent reads the answer when it starts.
5. **Green dot only, or an orange install icon:** open the **…** menu in the workbench's title row and choose **Repair install**; it only adds what is missing. **Re-run Setup** brings an older folder fully up to date.
6. **Working that never changes:** you may have interrupted the agent with Esc or Ctrl+C. That reports nothing, so send a prompt.
7. **"Claude Code was not found …" "Codex was not found …", "OpenCode 2 is needed …", "Antigravity CLI was not found …" or "GitHub Copilot CLI was not found …":** see [The Claude or Codex tool is not found or not signed in](ai-tool-not-found-or-not-signed-in.md).
8. A Codex session with no state: **Repair install**, then start a new session.
9. **"verdict: required for a review":** press **Restart** on the session, or in Claude Code type `/mcp` to reconnect. Your answer is kept, and the agent reads it then.

## How to check

The caption changes (**Working**, **Waiting for you**) after the agent reads the answer, and the ask moves to **▸ N closed**.

## If it did not help

A session started in your own terminal app, or in a standalone terminal under **Terminals**, never reports a state and has no board tools; start it from the workbench instead. The ask drawer is on [Asks](../features/workbench/asks.md), the ask guard on [The ask guard](../features/workbench/ask-guard.md); states are on [Sessions](../features/workbench/sessions.md).
