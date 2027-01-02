# Watchman — the goal's chat on the iPhone

On the iPhone the goal's chat has its own screen, and a message sent while a turn runs waits on the Mac instead of being refused. The Mac's chat and the Inbox Tune chat do not work this way.

Overview: [watchman.md](watchman.md). The chat: [watchman-chat.md](watchman-chat.md). Transport: [go-hub-tune.md](go-hub-tune.md). Contract CHAT-01. Guide: [iphone-watchman.md](../guide/features/iphone-watchman.md). Spec: `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` Part 6.

## The screen

- The session screen keeps the goal card (`WatchmanStatusPanel`), the row **Chat with Watchman** and **Latest in the journal** (`WatchmanSessionOverview`). The row pushes `WatchmanChatScreen` (around `WatchmanChatView`) under a one-line goal header; a tap on it opens the goal sheet. The chat starts when its screen opens. Details and **In chat** are pushed over it. A Take back closes the chat when nothing lies over it; the draft is kept.
- **Jump to latest** is a round button in its own 44 pt strip under the feed (`jumpButtonInStrip`, off elsewhere).
- **The field after a send**: the model keeps the draft until `applied`; the field hides the part on its way (`hidesSentDraft`), so it is empty at once and text typed meanwhile stays. A refusal puts the sent text back ahead of the typed one, once, with the Mac's reason or "Couldn't send that. Try again.". Files sent without a text stay in the tray, and Send is held until the answer.

## A message that waits

- **Taken**: a text `tune_turn` of mode `send` is stored in `chat_taken_turns` (00289) and answered `applied` with `owner_message_id` 0. A send with files is stored only when the chat is not free (a waiting message, the turn lock held, or `Tune.Start` answers busy or full). Edit, Regenerate and the Inbox Tune chat are refused with `conversation_busy`.
- **Room**: at most five wait (`maxTakenTurns`) and their texts share 400,000 bytes (`MaxTakenTextBytes`). The refusal still stores the model pick, and comes before the file check.
- **Model**: a waiting message runs on the pick it was sent with. A provider no longer offered runs on Auto and sets `orchestrator_turns.pick_dropped`. A pick that cannot be read is a failed start.
- **Age**: up to 30 minutes of waiting do not count against the 10-minute rule (`PhoneTurnMaxAge`); after that the turn may only read.

- **The Mac's own composer** does not use `chat_taken_turns`: a message typed there during a turn waits in the app ([embedded-chat.md](embedded-chat.md), "Sending while a turn runs"). Both queues take the same turn lock; a Mac message that loses it stays first and goes at the view's next look at the lock, so only while the chat is on screen.

## The drain (`DrainTakenTurns`)

It runs on a store, a child's end, the hub's start and its 5 s tick, and starts the oldest waiting message of a free chat with the stored turn id.

- **Once only**: the start reads the row again once the chat is marked as starting, and the child deletes the row in the transaction that writes the owner row (`writeOwnerRowTx`). A row that is gone or has an `error` writes nothing.
- **Three failed starts** set "couldn't start": a silent failure, a `Start` error, a start that timed out and left nothing, an unreadable pick or hand-over. Busy, full, stopping or a running turn are not counted.
- **Other errors before the start** (`branch_moved`, a gone or unusable file) return the message at once. Exceptions: `conversation_busy` leaves it waiting; a `turn_exists` whose turn or row cannot be settled rests the chat until the next tick; `taken_gone` and `hand_over_ended` go to another pass.
- **Grants** are read from the device record at the start, not when the message was sent ([watchman-chat-sessions.md](watchman-chat-sessions.md)). `ErrTuneUnlinked` deletes the phone's messages; `ErrTuneNotAllowed` (Chat is off) returns this one. An unreadable record starts nothing and counts as a failed start.
- A check-in yields, as `conversation_busy`, to a message taken in the last 30 minutes.

## Take back, Stop, and a message that cannot run

- **Take back** sends `tune_cancel {conversation_id, turn_id, waiting: true}`: only the sending phone, only while the message waits (`already: true` once it is in the chat; a repeat is safe). Another phone gets `not_permitted`.
- **Stop** on a message still being prepared is a plain `tune_cancel` and then the `waiting: true` one; only `already: false` to the second returns the text. The phone stores the text durably before it asks, else it asks nothing.
- **Cannot run**: the end of the hand-over, a bad file, three failed starts, an error that returns it, or a revoked chat grant write `error` on the row. The sending phone puts the text ahead of what is typed, once, under "Watchman couldn't start this message.", then deletes the row. With the chat closed the session screen says so.

## The record (`tune_feed`)

- `taken`: `[{turn_id, text, created_at, started_by, error}]`, oldest first, `[]` when none, absent on Inbox Tune. `checking`: a check-in holds the chat. On owner messages `read_only` and `pick_dropped`.
- For branches: `siblings` per row, `branches: true`, `running_message_id`, `routing`, `models`.
- It holds the newest 60 messages of the active path. A full record drops old messages, then the oldest failed rows, never a waiting one. `more` shows "Earlier messages are on your tower" (`TuneText.earlierOnTower`).
- A `tune_turn` gets a `received` echo before its answer, and the phone says **Received**. With an older Mac (no echo, no `taken`) the phone queues by itself.
- The phone keeps its own side in the tables `chat_taken` and `chat_watchman` of `ChatOfflineCopy`.

## Writers

| Data | Writers | Who wins |
|---|---|---|
| `chat_taken_turns` | `tune_turn` (`chatstore.TakeTurn`); the turn's child (delete with the owner row); the drain (attempts, `error`, failed rows over ten, unlinked phones); hub unlink; `tune_cancel`; a chat delete (cascade). A check-in only reads | the first commit, so a message is in the chat or waiting, never both, and the text comes back once |
| The chat's model pick | `chat.set_model`, an immediate send, `TakeTurn` | the last write; a waiting message has its own copy |
| The phone's draft | the composer, the send coordinator, `ChatTakenMessages`, `InboxTuneSession` (`adopted`, `draftChanged`) | a returned text goes ahead of the typed one, never while a send of the chat is unsettled |

## Failures

- **Mac closed**: nothing runs; after the start the drain runs the messages, or returns them when the hand-over ended.
- **Hub dies half-way**: the writes are single transactions and the next pass repeats them. Closed after the store and before the answer, the resend finds the row.
- **Phone killed after `applied`**: the Mac has the message. Killed during a Take back: it asks again. A reopened chat shows the bubble once.

## Limits

- No fork or edit beyond the 60-message window; Edit is hidden on a clipped message (`text_cut`).
- A relaunch drops a branch select that was not sent, and quotes lose their comments (shared `ChatSendCoordinator`).
- The model pill can show the old model until the next record. A pick sent with a turn that failed to write is applied with the next turn.
- Files of a message sent while the chat was busy do not come back with its text; attach them again. After a reinstall the text returns without the line that says so.
- The Mac's chat shows no waiting message until it runs, and no line about a model that was not available. The Mac draws Watchman's notes as system rows, the iPhone as assistant replies.
- An older phone app does not show a waiting message after a relaunch and does not get a late failure back. The row shows after the update.
- After a Take back the phone shows the workchat: a returned text is seen after a new hand-over. The session screen has no returned line for a chat this phone never opened.
- A message with files that meets a free chat is not stored, so the end of the hand-over does not reach it.
- A failed row of a phone that never opens the chat again stays until ten newer ones push it out, the phone is unlinked or the chat is deleted, so its text can be lost.
- An edited returned text is kept in memory only: if the owner cuts it out, leaves other words and never sends, it comes back after a relaunch.
- A send lost twice after the chat screen closed comes back without a notice. An app killed between a lost try and its resend has the text in the field and no bubble.
- A message the record never named whose row has paged out keeps its bubble until Take back. The same words sent twice may match one row.

## Tests

`TestTuneTurn_*`, `TestTakenDrain_*`, `TestTuneCancel_*` (`internal/hub/actions/handlers`), `TestQueryCompose_Taken*` (`cmd`), `WatchmanSendTests`, `WatchmanChatScreenTests`, ChatUI `ChatFeedJumpStripTests`.
