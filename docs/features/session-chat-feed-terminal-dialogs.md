# Dialogs that only the terminal can answer

Claude Code draws the dialogs of `mcp__computer-use__request_access` and `mcp__computer-use__request_full_control` itself and sends no `PermissionRequest` for them. Watchtower sees such a dialog through the hooks of the tool call, shows a card that sends the owner to the terminal, and holds every line meanwhile. Part of [session-chat-feed.md](session-chat-feed.md).

The code is in `cmd/workbench_terminal_dialog.go` and `internal/db/terminal_dialogs.go`. The two tool names live in Claude Code's module only: `Normalize` marks the event (`harness.Event.DrawsDialog`), so no other agent ever has such a row. The missing hook was seen for `request_access`; `request_full_control` is assumed to be the same.

## Row and state

- PreToolUse inserts a `pending` row in `permission_requests`, after that event's own state write and the session ledger. `terminal_call_id` holds the call's `tool_use_id` (unique when set). `terminal_agent_id` holds the subagent that made the call; empty means the main agent.
- The same async hook writes the state `approval` 3 s after the call started (`terminalDialogDelay`), and only if the row is still pending. So a call that returns at once (already granted, no such app) gives no state change, notice, sound or card. The hook holds no lock while it waits.
- While a dialog is open, another tool's `working` never replaces `approval`. A subagent's dialog counts for its session.

## The card

- It says "Claude asks for access to apps" or "Claude asks to take over the screen", says that the terminal answers it, and has only **Show in Terminal** (`PermissionPrompt.answeredInTerminal`). It also waits 3 s from `created_at`.
- The 1 s state poll carries the id of the request the card shows (`SessionAgentStatus.shownRequestID`): a pending ordinary prompt first, else the newest dialog past the delay. The poll and the card's read share this order (`TerminalSessionQueries.shownRequestClause`). So the card is right also when the state was Needs approval already, or when an ordinary prompt beside the dialog is decided elsewhere.
- No key is ever sent for a dialog.

## Lines and Stop

- Lines wait from the moment the row is inserted, whatever the state says: `SessionAgentStatus.promptUp` on the Mac, `sessionstate.MayShowDialog` in Go (`sessionline`, `askanswer`). Each later state read tries them again.
- A dialog that may have opened during a line's pause leaves the line typed with no Return (`TerminalCenter.dialogMayBeUp`).
- The same pending row refuses Stop, whether or not a dialog is drawn.

## Who may answer

Only the terminal. An answer from anywhere else is refused and the row stays pending.

- **Phone:** its slice leaves these rows out, so there is no alert and no button; the session reads Needs approval. `SessionControl.answerPermission` answers `terminalOnly`, and `permission_answer` answers `answer_on_mac`. `askanswer.ClosePermission` does not take such a row.
- **Stream Deck:** no Allow or Deny is drawn, and the app refuses the press ([stream-deck.md](stream-deck.md)).
- **Watchman:** never decides one. His scan skips it, his twin drops the item, and a guarded call's pass answers ordinary prompts only.

## Who closes the row

Every write is a compare-and-set on `pending`: the first wins and none reopens a row.

| Writer | What it closes |
|---|---|
| The call's own PostToolUse or PostToolUseFailure | The row with the same `tool_use_id`. If it runs before the start's hook, it leaves a closed row. |
| Stop, StopFailure, the idle notice, a new prompt, an interrupted main-thread tool | Rows they read open that started at or before their own time. Never one inserted after the read. |
| SessionStart (start, resume, clear) | The same, both before and after its own writes, so a late start of the ended run leaves none. |
| The Watchman guard hook | The dialog of a call it denied, in either order with the start's hook. |
| The hub's expiry | A row whose session is not live, or that is a day old. |

A newer request of the permission-wait hook, and the row stored for a guard pass, replace ordinary rows only.

**A background subagent's dialog** outlives the main agent's Stop when that Stop's `background_tasks` lists the subagent (or the one that launched it) and its turn has not ended. A StopFailure lists no tasks, so it keeps the dialog of every subagent whose turn has not ended, or of every subagent when the turns cannot be read. Either writes `waiting` and then `approval` again for a dialog past its 3 s. After a StopFailure this replaces the failed state and its error text. The dialog ends with its own result, a later Stop without that subagent, a prompt, the idle notice, SessionStart or the expiry.

**Esc.** PostToolUseFailure closes the row if it fires. If no hook fires, the idle notice (about a minute later), the next prompt, a Stop or a restart does. The longest window is the one-day expiry.

## Limits

- **Keys before the card.** Until the state reads Needs approval, the app and the session host read a key pressed in the dialog as a key pressed in the prompt. A Return empties the draft in both. If the prompt held unsent text, a line released later can be submitted together with it. Another key counts as typed text, so lines wait until the owner's next Return. A full fix needs an optional field in the host's `PromptHintMsg`. An ordinary prompt has the same misread for about 1 s.
- **Long calls.** A call that runs over 3 s without a dialog shows the card until it returns. While a call runs on after its dialog was answered, the state stays Needs approval and keys typed into the prompt are not counted as a draft, so a later line can join them.
- **A lost card.** A background subagent's dialog loses its card when a new prompt starts a main turn, or when its start's hook runs after the main agent's Stop. An interrupted main-thread tool closes it too, because a foreground subagent cannot be told apart. Lines are then no longer held, though the dialog may still be on the screen.
- **A row that stays.** A call denied by a deny rule, by another hook, or by the guard without the database keeps its row until the turn ends. A hook killed during its 3 s wait leaves the row (lines wait, Stop is refused, an open Workchat shows the card) but writes no Needs approval, so there is no notice or sound.
- It is not known whether Claude Code sends a Notification while such a dialog is open.
