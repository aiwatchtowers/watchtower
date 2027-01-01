# Unified chat: helpers, live line and left panel

A helper is a short sub-agent of one answer in the main chat. This note says how its rows are written, who asks for an approval, how the Mac shows it, and how a card settled by another process reaches the feed. Overview: [unified-chat.md](unified-chat.md). Spec: `docs/superpowers/specs/2026-12-19-chat-finish-spec.md` §6-§8. Guide: [helpers](../guide/features/ai-chat-helpers.md).

## Rows and writers

- A helper is a `chat_turn_helpers` row keyed by the answer's `Agent` call. Its texts and tool calls are `chat_turn_helper_events` rows, keyed by the line and block or by the call's id.
- `chatstore.Turn.Apply` writes each `helper_*` event (`internal/chat/events.go`) at once as an upsert, so a replay after a daemon restart adds nothing.
- **Three writers end a helper:** `Apply`; the answer's end (`finalize`); and `db.MarkChatTurnSessionLost`, which fails it. `finalize` closes helpers still running as `stopped` when the owner stopped the answer (its lease holds the cancel request), else `failed`. A quit, a wipe or a purge cuts the answer with no request, so its helpers fail with the lost session's reason.
- **A closed helper stays closed.** A late event may add a text or a step's result, never move the helper's status, result, error or end.

## Where the events come from

- `internal/harness/claude/helper_lines.go` reads the CLI's lines into the neutral `internal/chat/helperline`; `internal/chat/helpers.go` keeps the turn's books.
- The main chat's warm session (`ClaudeOptions.ForwardHelpers`) starts the CLI with `--forward-subagent-text` and `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`, so a helper never outlives its answer. The owner's own value of that variable loses. Embedded chats keep their own arguments and environment.
- **An older CLI** exits before its first line with `unknown option '--forward-subagent-text'`. The backend starts it once more without the flag, sends the same message and remembers the binary's path and modification time for the life of the process (`helper_forward.go`). A child that refuses while idle is replaced at once. Such a CLI shows a helper's start and end only.
- The translator sends every line with a `parent_tool_use_id`, and the `task_*` notices, to the helper branch before anything else, so a helper's tool result is never a nameless step of the answer (CHAT-02).
- `task_started` names a helper; a line that comes first starts it as "Helper" under its `Agent` call's description. The result is the notification's summary, else the helper's last text, else the `Agent` call's result without the CLI's hand-back frame and `<usage>` block (`Stream.HelperReport`).
- **No end seen.** A turn that ended by itself fails such a helper ("the helper did not finish"). An interrupted turn leaves it to `finalize`, because the owner's Stop and a closing engine interrupt the CLI alike. `Cancel` marks the translator before the gate denies the waiting calls, so a helper reported failed on that deny is not told either.
- The next turn waits until the interrupt is written. When the child has stopped reading, `InterruptGrace` (5 s) kills it, whatever turn runs by then, and the waiting turn goes to a new child with the history. A late line of an earlier turn's helper gives no event.
- **Limits per helper:** 500 events, 256 KB of text, 64 KB each for task and result. Past them texts are dropped and a call keeps its name and sources only. A helper whose texts were dropped after its last event is started again at its end, only to carry the count.

## Who asked

- `internal/chat/asked_by.go`. A `can_use_tool` request of a helper carries its `agent_id`, the `task_id` of `task_started`. The gate adds `Asked by: <description>` as the last line of the approval row's `reason` (one plain line, at most 120 characters; `Asked by: a helper` for an unnamed id).
- The model wrote that text, so it goes in no log, no decision and no Allow always rule.
- The wait is `helper_tool_wait` on the helper's step. The gate and the reader of the CLI's lines race, so the helper is also found by the call's id, and a nameless waiting step of the answer moves to the helper when its own `helper_tool_start` comes (`takeWaitTx`). A call that waited and whose line never came starts when its result comes. A call of an earlier answer's helper is named `a helper` and gives no wait.
- **The `waiting` mark** is set by `Apply`, and for `browser_request`, which the gate never sees, by the chat's MCP server on a step that is still open (`db.MarkChatHelperStepWaiting`; [agent-browser-request.md](agent-browser-request.md), "Who asked"). It is cleared by the step's or helper's end, the answer's end and the next start of the engine, so an end always wins.

## Rows another process settles

Some rows change after their turn ended or in the middle of a silent call, with no turn event. One ticker of the engine reads those of the subscribed conversations once a second and wakes a conversation once per change; with nothing to watch there is no ticker and no read. It writes nothing, and a restarted engine watches again from the first snapshot.

- **Open `artifact_edit` rows** (`internal/chatengine/edit_rows.go`): settled by the Mac's `actions apply` or the daemon. The feed wakes when one settles, is deleted or becomes interrupted. An interrupted row is read no more; a pending one has no age limit.
- **A helper's `browser_request`** (`helper_waits.go`): open steps of the running helpers that are not marked as waiting yet.
- **The main agent's `browser_request`** (`card_waits.go`): its `browser_grant` card is filed by the chat's MCP server and the call then waits up to 15 minutes. While the live turn has the call open (`asksBrowser`), a pending card newer than the last one noted wakes the conversation once (`checkCardWaits`).
- **Waiting lines to agents** (`line_state.go`): the daemon's deliverer settles their message rows; each change of state or hold wakes the feed.

## The Mac's live line and helper view

- `ChatLiveLine` (22 pt, above the composer; the main surface and the ⌘/ panel only) says the answer's current action, its working helpers and its time. Its list is the shared `LiveWorkLine`/`LiveAgentsList`, which Workchat uses too.
- A helper opens from the list or from its `Agent` step (`step` on a helper in the feed). It reads through `chat_helper` (`helpers`, `helpers_more`, `rev`; the client asks again from "the lowest tool step not settled, less one").
- It is read-only: no Stop (the answer's Stop stops it) and no composer. The open helper is memory only and closes when the chat is switched, deleted or regenerated.
- **A helper's approval is in the chat's feed.** The view says "Waiting for your approval in the chat" with **Show**, which clears `focusMessageID` and bumps `ChatViewModel.feedEndJumps`; the feed gets it as `ChatFeedContext.jumpToEnd`. Every feed reads `jumpToEnd` (`ChatFollowingScroll`): a new value also turns following on and wins over a focused message. With four or more cards under the answer the awaited card can sit above the window; there is no other scroll target.
- `requestComposerFocus()` (⌘/) closes an open helper first, and a covered composer refuses the keyboard. Esc closes the helper, then open steps, then whatever the host closes.
- Limits: past 50 helpers the finished count leaves the extras out. A lease that goes stale changes no row, so a helper that ended that way shows it at the next read. The phone has no helpers.

## The Mac's left panel

- `ChatPanelLayout`: `chat.historyWidth` (default 300, drag 200...480, a stored value is clamped) and `chat.historyVisible` (default true).
- `ChatPanelModel` with `Placement`/`FrozenRows`: while the pointer is over the panel the order and sections are frozen. Text, counts and deletions stay live, and the owner's own pins and selected chat take their place once. The freeze ends on pointer exit or `releaseFreeze()` (the window lost key, closed or hid, or the panel was hidden), so it never depends on an exit event the app may not get.
- `ChatHistoryGrouping` puts the kind `waiting` first (`state == .waiting`, oldest wait first, equal times by higher id, each chat listed once). `ChatWaitingCard` shows title, `pending_title`, age and **Open**. It never approves or rejects, and says **Answered** while frozen.
- Counts (helpers while answering, then artifacts) come from the list row's `agents_running` and `artifact_count`. An older engine sends none; its card shows the tool's title with no age.
