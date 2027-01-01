# Live line, agents and steps of a session

While an agent works, the Workchat shows what it does now, its running agents and the steps of the current turn. None of it is an entry of the feed or stored. Part of [session-chat-feed.md](session-chat-feed.md).

Specs: [agents and progress](../superpowers/specs/2026-11-19-workchat-agents-and-progress-design.md), [Workchat polish](../superpowers/specs/2026-11-24-workchat-polish-design.md). The phone's row is built from the hub's own small `activity` object: [session-chat-feed-phone.md](session-chat-feed-phone.md).

## What the CLI sends

`session-feed --json` has two objects, both read from the end of the transcript and both independent of the cursor (FEED-03).

**`activity`** is `{tool, summary, started_at, more}` or null: the newest open tool call in the last 256 KiB (of the subagent's file with `--subagent`).

- Several Reads show as "N files". The summary has one line of at most 120 runes, from a per-tool table.
- Codex: `custom_tool_call` and `function_call`, paired with their outputs by `call_id`.
- A missing file gives null without a word. Any other read error gives a note on stderr and null.

**`live`**, with `live_ok` and an optional `live_error`, is the snapshot the Mac draws: `observed_at`, `conversation`, `turn_at`, `turn_active`, `current`, `latest`, `agents`, `agents_state`, `agents_more`, `steps`, `steps_more`.

- It reads at most the last 4 MiB of the main transcript.
- `steps` are the turn's tool calls in start order, the last 40 plus any older one still open. `steps_more` counts the finished steps that were cut. Arrays are always arrays, never null.
- At most 32 agents, active first. `agents_more` counts active ones left out.
- What cannot be known is `unknown`, never a zero count. A failed read has `live_ok: false`; a good feed must not keep an earlier action as current.
- The end of the main turn clears `current` and `latest` but keeps running background agents.

## Which agents run

**Claude.** The set comes from the sidecars `subagents/agent-*.meta.json`: every launched agent has one, in the background or not. So a long transcript does not make the count unknown.

- A launch refused with `is_error` has no sidecar and counts as finished. The end of the launch call does not finish a background agent.
- Each poll reads up to 1024 sidecars; more is `unknown`. Up to 128 unfinished candidates are inspected; more is `unknown`. Finished ones past that budget are dropped.
- An unfinished sidecar whose launch is outside the window and whose own transcript was silent for over an hour belongs to an agent killed with its process. It is not counted. An unreadable one makes the state `unknown`.
- A cut window with no sidecars at all stays `unknown`. So does a cut in a sidechain read.

**Codex.** Agents are seen only inside the 4 MiB window, so a cut is `unknown`. The reader knows response-item function and custom calls, the older `collab_agent_*` events and `CollabAgentToolCall` items. A child's own later end of turn updates its status before the parent waits for it.

- The drill-in selector is `codex:<UUID>` and must be found in the parent's lifecycle. The file is searched only under the parent's sessions root, and the child's first `session_meta` must name exactly that parent. Links, escaped paths and other threads are refused.

Each child hint reads at most 256 KiB and does not go into its own children.

## The live line on the Mac

`LiveWorkLine` with the pure `WorkchatLivePresentation`, in one row of fixed height between the feed and the composer. `LiveWorkSnapshot` is its input, shared with the AI chat; `SessionFeedLive` is adapted to it.

- It shows the current call, or `Last · …` between calls, or `Working…` with no known action. It never shows two of them.
- At 10 s without a good snapshot it says `Activity out of date · Ns ago`. A failed read says `Activity unavailable` with **Retry**. Both remove the timers and close the agents list. The old snapshot is kept only to count its age.
- An older CLI without `live` shows `Activity unavailable`.
- A permission card hides the activity text and timer. The agents button stays with its count, because "busy" is working, background **or** needs approval (`WorkchatLivePresentation.busy`).
- Idle and Stop drop reads in flight, so an old read cannot come back in the next turn.
- The glyph pulses only for a current call, and not under Reduce Motion.

## The agents button and list

The feed draws no agent cards: `WorkchatFeedAdapter` maps a `subagent` entry to no message. The button on the live line opens the list (`LiveAgentsList`) instead.

- The button shows the working count, or a dimmed `✓ N` when only finished agents remain, or `?` when the status is unknown. Without subagents there is no button.
- **WORKING** has the type, "task · action" and a timer per row, or a note. **Done · N** has the finished markers, newest `started_at` first, undated ones last. About five rows show, the rest scroll.
- Done opens by itself when nothing is known to work; the owner's choice is kept per pane in memory (`WorkchatPaneMemory`).
- Before the first read the list says "Loading agents…". A first read that failed says "Couldn’t read the agents" with **Retry**. Later failures keep the last good Done.
- An id in Done is removed from Working. The list stays open when work stops and closes when the conversation changes.
- A marker with a status other than `running` or `finished` shows in neither section, on the Mac and on the phone.
- In a subagent's own screen, Done comes from that screen's markers. They have no start time and keep the CLI's order.

## Steps of the turn

`LiveStepsList` stands above the line: the newest six steps, at a fixed height, under "N earlier steps". It does not scroll.

- Closed by default. A click on the line opens it, and so does ⌥↓ in the composer, only while there is a list; otherwise ⌥↓ moves the caret.
- The line says "This turn · N steps" with the turn's timer. Closed, it also shows the running call with its own timer.
- It hides when the session is not busy, under a permission card, on a failed or stale read, and with no steps. Steps start over with each turn.
- A turn longer than the window shows the steps the window holds and counts nothing for the rest. The phone shows no steps.

## Tests

`internal/sessionfeed/live_test.go`, `live_steps_test.go`, `live_agents_count_test.go`, `live_sidechain_test.go`, `activity_test.go`. Codex fixtures are synthetic.
