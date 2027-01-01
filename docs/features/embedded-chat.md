# Embedded assistant chats

Every assistant chat outside the main AI Chat (task, track, idea, meeting, automation editor, Inbox Tune, Watchman goal, code question, reviewer, spec review thread, "Not clear?", setup assistants) is one value, `ChatSurfaceSpec`, run by one engine, `EmbeddedChatEngine`. Each turn is one `watchtower ai query --events v2` process. The warm `ai session` process belongs to the main chat only ([chat-redesign.md](chat-redesign.md)).

Spec: `docs/superpowers/specs/2026-10-01-shared-chat-component-design.md`. Question cards: `docs/superpowers/specs/2026-10-02-chat-question-card-design.md`. Contracts: AGENT-04 (`docs/inventory/agent-actions.md`), CHAT-02, CHAT-04 and CHAT-05 (`docs/inventory/chat.md`).

## The pieces

Under `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/Embedded/` unless a path is given.

- `ChatSurfaceSpec`: the key, persistence (`.database` or `.memory`), an **explicit** `toolAccess` with no default, the prompts, `postTurn`, `runOptions` (provider, model, a folder to read; read when each turn starts) and what the surface lets the composer do. Each field is documented in the file.
- `EmbeddedChatEngine`: one chat's turns, its rows, queue, draft, Retry and banner.
- `EmbeddedChatStore`: `DatabaseEmbeddedChatStore`, or `MemoryEmbeddedChatStore` with negative ids that never meet a stored row. Every write throws and is `async`, queued in order, so a write lock never freezes the main thread.
- `EmbeddedChatCenter` (`AppState.embeddedChatCenter`): one engine a key, so a turn goes on when its screen goes away. It releases an engine that is idle and was not shown for 5 minutes. `dropContext` (the thing was deleted) stops quietly; `finishAllAsPartial` runs at quit.
- `EmbeddedStreamGate`: at most 3 embedded turns at once, later ones in order. A queued owner text is mirrored (`DatabaseDraftMirror`) and comes back as a draft after a restart.
- `EmbeddedChatView`, `EmbeddedChatRows`, `EmbeddedChatComposer` (`Sources/Views/Chat/Embedded/EmbeddedChatView.swift`): use the last two apart when the chat sits inside its pane's own scroll.
- The surfaces are in `Sources/Services/ChatSurfaces/`, with `ReviewerSurface`, `TargetChatViewModel`, `SetupAssistantChat` and `ConnectAssistantSession` beside their features.

Drawing is the shared `ChatUI` package ([unified-chat.md](unified-chat.md)). `EmbeddedChatFeedAdapter` maps the rows and the running `LiveTurn` to feed messages, and the Mac's look comes through `DesignKitChatStyle`. Embedded rows have Copy, and Retry on the last failed reply; no Continue and no sources pill. An artifact opens in a sheet (`EmbeddedArtifactSheet`).

## One turn

1. `send` refuses blank text, a busy chat, or a history that could not be read (it retries the read first).
2. **Database chat.** The process starts first, with `--persist --conversation N --turn T` and the owner's text on stdin. Go writes the owner row and the reply's `partial` row (`chatstore.EmbeddedTurn`) and then says `started`; the turn begins there. Anything else first means nothing was saved, and the text goes back to the composer.
   **Memory chat.** The engine writes the same two rows before the process starts.
3. Each turn is a fresh provider run; no session is resumed. So the system prompt goes every time, with the replay of the earlier turns (`EmbeddedChatReplay`: the newest messages that fit in 24,000 characters, and a count of the rest).
4. Text goes to the `LiveTurn`, so only the running row draws again. For a database chat Go saves text, steps, provider and usage as they come. A failed write there is a `save_error` line, which stays in the banner.
5. The turn ends exactly once: `complete` (then `postTurn`), `partial` (Stop or quit; also a spent quota after some text) or `error` with the real text and a code. A turn with no output for the inactivity limit ends as an error, unless its child waits on the owner's approval card.

The Mac's own writes after a database turn go through the tower: `chat.reply.finish` (the shown reply) and `chat.message.append` (a notice row).

## Rules to keep

- **`postTurn` runs only for a completed turn**, so a half-streamed directive is never applied. It gets the whole reply and `finalText`, the text after the last tool call. Directives are read from `finalText` only, because the model may revise a block after a tool result (TGT-BRIEF-03).
- **While `postTurn` and the last writes run, the turn is live but cannot be stopped** (`isFinishing`), so Stop, quit and a late event cannot end it twice. Whoever deletes the conversation awaits `finished()` first. The reply is on disk as `partial` meanwhile.
- **Nothing is applied twice.** When the final save fails, the error names what `postTurn` already applied ("Already applied: …"). A Retry hands that list back (`alreadyApplied`), and the task chat skips a change with the same `ProposedAction.changeKey`. The next owner message starts clean. If even the error row cannot be written, the row stays `partial`, and Retry lives only in memory.
- **A reply of proposals only is not empty.** It completes with a status line. When the recorded actions cannot be read, the turn ends `tools_unverified` and Retry is never offered, since a pre-approved tool may have run.
- **Text before a tool call is never wiped** (CHAT-02). Embedded chats have no sources panel; a memory chat's finished reply shows no steps.
- **Content stays off argv** (CHAT-04): prompt, system prompt and owner text go on stdin.
- **Stop** ends `ai query` with SIGTERM; it interrupts the provider's process group and kills it a second later (`ai.GroupKillGrace`). A failure of the stopped process's own last save is not visible; the Mac's `chat.reply.finish` after it is the write that reports.
- A queued turn that is withdrawn, or an engine that is let go, calls `onTurnDropped`, because no `onTurnFinished` follows. Anything waiting for an outcome needs both.

## Tools

- `.draftOnly` never sends a tool mode (AGENT-04): the setup assistants and the session-decision chat. The task, automation editor and Inbox Tune chats fall back to it while their provider has no tools.
- `.actions(surface:)` is the normal case: surface `target` for the task chat, `main` for idea, track, meeting, "Not clear?", reviewer and spec review, `watchman` for the goal chat. All but the last mount Quick Connections.
- `.actionsIfChatGate` (code question) gives tools only to a provider whose capability row has `chat_gate`. On any other provider a turn that reads a folder runs without tools on every surface, since `ai query` refuses that pair.
- `.connect` is the connect assistant ([agent-connect.md](agent-connect.md)): a memory chat with the run's socket and token in the child's environment only.
- `feedDrawsActionCards` makes the engine hold an `AgentActionFeed` and draw the approval cards under each reply, the built-in call card included. The task, automation editor and Tune chats draw their own.

See [chat-workbench-parity.md](chat-workbench-parity.md).

## Composing surfaces

The Inbox Tune chat ([tuning-chat.md](tuning-chat.md)) and the Watchman goal chat ([watchman.md](watchman.md)) set `compose` and `historyInPrompt: false`. The Go child builds the whole prompt and the replay (`--compose <context type>`), stores a `remember:` line and titles the chat, because the phone's turns run the same child through the hub.

- The child takes the conversation's turn lock (`<db dir>/chat_turns/<conversation>.lock`). A busy chat refuses with `conversation_busy` before `started`, and the text goes back to the composer.
- While another process holds the turn, `turnHeldElsewhere` (from `ChatTurnLockProbe`) turns off Stop and every Retry, and the feed draws that process's reply as pending.
- A Retry names the reply it reruns (`--expect-reply`). A newer reply drops it, checked first in the engine and again under the lock (`stale_retry`).
- Only the goal chat takes files and quotes, and only it is a tree with Edit, Regenerate and branches. Watchman's own notes are rows but not replies (`isNote`).

## Question cards

A reply may end with a `watchtower-question` JSON block. The Go prompts and the Swift ones carry the same text (`internal/chat/questions_contract.md`, pinned by `ChatQuestionsContractFixtureTests`). `ChatQuestionParser` (`WatchtowerChatText/`) reads it and `QuestionPartView` (`ChatUI`) draws it.

- A malformed block stays plain text; an open one is hidden while the reply streams.
- The answer goes out as the owner's next message, one line a question (`ChatQuestionAnswer.format`, line breaks of an Other answer folded to spaces). The answered card reads its choices back from that message, so nothing new is stored. Only the latest reply takes answers, and only while nothing runs.
- In the Other field Return is a new line and ⌘↩ or ⌃↩ sends a complete card. On an owner ask the keys press the ask's own buttons (`OwnerAsksViewModel.pressKey`).
- An option's description sits outside its button, so its links open instead of picking the option.
- Copy and Quote take the readable text (`ChatQuestionParser.readableText`), never the JSON.

## While a source is kept on this Mac

The replay leaves out the turns a local model answered ([local-only-raw-data.md](local-only-raw-data.md)). The Mac knows only the provider's name, and a local server can serve a cloud model, so a turn on one carries two prompts: `prompt` without those turns and `local_prompt` with them (`EmbeddedChatEngine.turnPrompt`). `ai query` sends `local_prompt` only after it confirmed that the model runs on this Mac; such a turn connects to this Mac only, and its tool loop checks the model again before each request.

Both parts are needed: an app older than `local_prompt` still puts its full prompt in `prompt`, and a newer CLI cannot tell. A composed turn decides before its prompt is built and checks again before the send.

## Errors

The v2 `error` event arrives as `StreamEvent.failure` with its code. `EmbeddedChatErrorClassifier` picks the hint from the code, and from the text when the code is `internal`; the card shows the provider's own words below it.

## Limits

- On a provider without the chat gate (Codex, OpenCode, `agy`, Copilot) a turn that reads a folder has no write tools and no Quick Connections, and no chat has built-ins.
- `EmbeddedChatReplay.historyUnreadableContextTypes` is a copy of Go's `boundConversation` list. Both are checked against `internal/tools/testdata/history_unreadable_context_types.json`, so a new bound context type goes to all three.
- The task chat's `watchtower-action` cards live in memory only.
- `TargetBriefCenter` runs count against the 3-turn limit. A brief whose turn cannot start lands in the task chat's composer, after any draft there; a brainstorm whose mark was not written puts nothing there.
- The setup assistants own their memory engines directly; the window is their lifetime, and nothing of theirs survives a restart. They share the app's gate.
