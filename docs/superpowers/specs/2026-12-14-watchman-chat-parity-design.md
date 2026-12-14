# Watchman chats behave like the work chat, part 2 — design

**Target:** #3014 · **Date:** 2026-12-14 · **Status:** draft for review · **Follows:** #3001 (PR #1239,
`2026-12-13-watchman-chat-attachments-design.md`) · **Mockup:**
[`docs/design/mockups/watchman-chat-parity/phone-voice.html`](../../design/mockups/watchman-chat-parity/phone-voice.html)
(phone voice, ask #2572; every other change switches on an existing work-chat control and needs none)

## Problem

The owner: «чат вочмена должен вести себя как обычный воркчат». #3001 gave the Watchman **goal chat**
(`context_type = 'watchman_goal'`) files on the Mac and the iPhone. Its comments #1480 and #1487 list what is still
different from the work chat (the main AI chat):

| # | Gap | Where it stops today |
|---|---|---|
| 1 | The Watchman **console chat** (`context_type = 'orchestrator'`, one per workbench, the Watchman tab) takes no files | Mac `OrchestratorChatSurface.spec` has no `attachments:` (default false, `ChatSurfaceSpec.swift:401`); `chatstore.beginEmbedded` refuses ids unless goal (`embedded.go:134`); `attachableConversation` opens goal only (`attachments.go:244`); `cmd/ai_query_persist.go:45` refuses `--attachment` with `--compose orchestrator`; hub `tune_turn` refuses files on a by-context turn (`handlers/tune.go:373`) and on any non-goal chat (`:399`); phone console composer is a bare `TextField` (`WatchmanSegmentView.swift:438`); neither console feed shows files; trigger `chat_attachments_media` (00233) keeps only goal files out of the image knowledge base |
| 2 | A message of files only (no text) cannot be sent in a Watchman chat | Mac `EmbeddedChatComposer` hard-codes `filesNeedText: true` (`EmbeddedChatView.swift:361`) and `EmbeddedChatEngine.send` returns on blank text (`EmbeddedChatEngine.swift:319`); phone `InboxTuneSession` sets `filesNeedText` for Watchman (`InboxTuneSession.swift:64`); `ai query` needs a prompt (`cmd/ai.go:294`, `:320`); hub `tune_turn` refuses blank text (`tune.go:367`); the replay drops an owner row with no text (`chat/embedded_replay.go:71`) |
| 3 | No quote-reply, no edit of the owner's message, no branches, no model choice | Mac `EmbeddedChatView.rowActions` passes `quote: nil`, `allowsEdit: false` (`:176-181`); phone `InboxTuneSession` builds rows without `quote` (`:251-254`); flat rows, no `parent_id` (`embedded.go`), replay by `created_at`; no model control on either surface |
| 4 | No voice input on the iPhone in a Watchman chat | The phone has no app mic at all (`voice-dictation.md:13`: "the phone sets none"); only the keyboard's own mic |
| 5 | Files of a deleted Watchman chat stay on disk until the next goal turn | `removeOrphanConversationDirs` runs only inside a goal turn (`embedded.go:195`); `watchmangoal.ClearTx` (`goal.go:347`, undo of a first goal), target delete (trigger `targets_watchman_chat_ad`), workbench delete (`cmd/workbench.go:548`) and console Clear chat (`orchestrator/commands.go:250`) never touch the files |

## Decisions

- D1 — Both Watchman chats (goal and console) behave like the work chat; the gaps are #3001's comments #1480 and #1487,
  points 1, 2, 3, 5, 6. Source: owner's words via session #436's brief («чат вочмена должен вести себя как обычный
  воркчат»).
- D2 — Console files take the path #1239 built for the goal chat, no second path. Source: #436's brief (scope 1).
- D3 — A message of files only is sent everywhere the work chat sends one: the Mac engine, `ai query`, the hub.
  Source: #436's brief (scope 2).
- D4 — Quote-reply is switched on in both Watchman chats on the Mac and the iPhone. Source: #436's brief (scope 3:
  "Включи то, что у воркчата есть через общий ChatUI").
- D5 — Edit of the owner's message, Regenerate and branches with the 1/2 switcher, as in the work chat, in both
  Watchman chats on the Mac and the iPhone. Source: ask #2567 («Полные ветки, как в воркчате»).
- D6 — Model choice per Watchman chat, as in the work chat (Auto or a pinned provider/model, kept per chat). Source:
  ask #2567 («Да, как в воркчате, на чат»).
- D7 — Voice input in every phone chat built on ChatUI's composer, not only the Watchman ones. Source: ask #2567
  («Делать во всех чатах телефона»). The mockup is ask #2572.
- D11 — The model pill of a Watchman chat offers only runtimes that run the tool child (`providers.RunsChild`, a
  capability, LLMTRANSPORT-01), plus Auto. My call: a Watchman chat on a runtime without tools is refused today ("the
  %s chat's tools need Claude or Codex", `cmd/generator.go:261`), so offering one would be a pick that always fails; it
  also keeps the tool gates (#438's area, D9) out of this change except for reading the chat's pick (D-M4).
- D12 — On the phone, the words show live in the field while you speak, but the field's text changes once, at Stop,
  as one outside append (one undo step, as `ChatComposerPhoneTests` pins for dictation). My call: writing every partial
  result into the binding would make each one an undo step.
- D13 — Phone dictation is on-device only (`requiresOnDeviceRecognition`); a language without an on-device model
  shows "Voice input isn't available for <language> on this iPhone". My call: no speech leaves the phone, as with the
  Mac's engines.
- D8 — Files of a deleted Watchman chat (goal cleared, target deleted, workbench deleted, console cleared) are removed
  at once; the import cycle that kept `watchmangoal` from calling `chatstore` is broken. Source: #436's brief (scope 5).
- D9 — Tools and approval of the Watchman chats (narrow surfaces, trust, AGENT-04) are untouched: session #438 / target
  #2986 owns them. Source: #436's brief. #438 was told of the overlapping files by `send_to_session` (message 284).
- D10 — The phone console composer becomes the shared ChatUI composer (the one the phone goal chat and the work chat
  use), so it gets the paperclip, quotes and Send rules from one place. My call: the alternative, growing the bare
  `TextField` into a second composer, is the copy D2 rules out. No mockup: it is the work chat's existing control
  (brief: "Где просто включаешь существующий контрол воркчата, мокап не нужен").

## Design

### A. The console chat takes files (gap 1)

**A1. Store (`internal/chatstore`).** `attachableConversation` opens `context_type IN ('watchman_goal',
'orchestrator')`; one helper `takesFiles(contextType)` is the single list, used by `attachableConversation`,
`ConversationAttachable` and `beginEmbedded`. `beginEmbedded` binds the ids of a console turn the way it binds a goal
turn's (`pendingAttachmentsTx`, `linkAttachmentsTx`, `et.Attachments`), and after commit runs the same stale-pending
sweep (`sweepStalePendingTx`, 7 days) and `removeOrphanConversationDirs`. Every other embedded chat (meeting, idea,
track, Discuss, inbox tune) stays refused.

A console **Retry** (no owner text, `copyRetriedTurnTx`) resends the files of the owner message it retries:
`et.Attachments` = the attachments bound to that message (the goal chat's `newestOwnerAttachmentsTx`, keyed by the
retried owner row instead of "newest").

**A2. Migration 00234.** `chat_attachments_media` skips rows of both Watchman chats: the `NOT EXISTS` clause becomes
`c.context_type IN ('watchman_goal','orchestrator')`. Trigger only, rows already in `media_items` stay; Down restores
00233's trigger. Mirrored in `schema.sql`, the golden snapshot and the Swift test schema.

**A3. `ai query`.** `cmd/ai_query_persist.go` drops the "the Watchman console takes no files" refusal. The console
branch already hands `aiFlagAttachments` to `BeginEmbeddedWithFiles` the same way as the goal branch (verify in Task
A3's test; wire it if not). CHAT-04 is unchanged: ids on argv, content read from the store.

**A4. Hub (`handlers/tune.go`).** The second refusal (`len(files) > 0 && chatContext.Type != watchman_goal`) opens the
console too, through the same `takesFiles` list. The by-context form (it creates the console chat) keeps refusing
files: a phone can only upload into a chat that exists, so it never has ids before the chat does. `TuneArgv` already
carries `--attachment` for any chat (`tune_runner.go:236`).

**A5. Mac.** `OrchestratorChatSurface.spec` passes `attachments: true`. `ProjectConsoleComposer` wraps
`EmbeddedChatComposer`, so the paperclip, drop and paste come with the flag (`EmbeddedChatWiring.swift:102`). The
console feed shows the files of an owner message: `OrchestratorFeedQueries` reads `chat_attachments` of the messages it
reads (one query, `message_id IN (…)`), `OrchestratorMessageView` draws them with ChatUI's `AttachmentPartView` (made
`public`, no other change).

**A6. Go feed and the phone record.** `orchestrator.MessageEntry` gains `Attachments []MessageFile` (`id`, `name`,
`mime`, `size`; `json:"attachments,omitempty"`), read by `orchestrator.Feed` in the same read transaction. The
`orchestrator_chat-<wb>` record carries it; `OrchestratorEntry` in the Kit decodes it (absent = none, so an old tower's
record still decodes and a new tower's record still decodes on an old phone — unknown keys are ignored).

**A7. iPhone.** The console composer in `WatchmanSegmentView` becomes ChatUI's `ChatComposerView` configured like
`TuneChatPane`'s (D10): paperclip and paste once the record carries a `conversation_id` (a workbench whose console has
never had a message has none: its first message is text-only — the hub creates the chat with it). Uploads go through the
same `chat_attachment` hub action the phone goal chat uses (shared uploader, moved out of `TuneChatClient` so both
clients call one). `WatchmanChatClient.send` carries `attachment_ids`; a send with files goes in the
`conversation_id` form of `tune_turn` (accepted for console chats today, `tune.go:389`), a send without files keeps
the by-context form. The outbox row stores the ids, so a resend after a failure or an app restart carries the same
files under the same `client_key`. The bubble draws the entry's files with `AttachmentPartView`.

The More menu (Clear chat) and the `sendLine` / `clearFailure` lines stay where they are, above the composer.

### B. A message of files only (gap 2)

**B1. Mac.** `EmbeddedChatComposer` takes `filesNeedText` from the spec (false for both Watchman chats; true stays the
default for every other embedded chat, none of which takes files anyway). `EmbeddedChatEngine.send` accepts blank text
when the tray holds files: the base prompt is then empty and the owner row is stored with `text = ''` — what the main
chat stores (`chatstore.validateStart` accepts `composed == ""` with ids, `store.go:487`).

**B2. `ai query`.** `queryInput` accepts an empty prompt when `--persist` and at least one `--attachment` are set;
otherwise both refusals (`a prompt is required`, `the query has no prompt`) stand. The provider gets the main chat's
input: claude `claudeUserLine` omits the empty text block (`chat/attachments.go:345`), codex gets `--image` and an empty
prompt joined by `TurnAttachments`.

**B3. Hub.** `tune_turn` refuses blank text only when `attachment_ids` is empty.

**B4. iPhone.** `InboxTuneSession` stops setting `filesNeedText` for Watchman; `TuneChatClient.turn` and
`WatchmanChatClient.send` send blank text with files (the inbox tune chat takes no files, so it still needs text).

**B5. The replay names the files.** `watchmangoal.chatHistory` and `orchestrator.history` read the names of an owner
row's files (`group_concat` over `chat_attachments` of that message) and, when the row's text is empty, replay it as
`[files: a.png, notes.pdf]` instead of dropping it. A later turn so still sees that the owner sent something and what.
The running turn's own files reach the model as content blocks (A1), not through the replay. File names are the
owner's own data; they are replayed under the replay's existing fence, like the owner's text.

### C. Quote-reply (gap 3, part)

Quotes are client-side in the work chat: `ChatQuoteReply.compose(quotes, text)` folds them into the turn text, Go
stores and replays that text. The Watchman chats take the same: no Go change.

**C1. Mac goal chat.** `EmbeddedChatEngine` holds the composer's quotes (`[ChatQuote]`, as `ChatComposerModel` does),
`EmbeddedChatView.rowActions` passes `quote:` (the row's text, or the selected passage through `FeedSelectionQuote`),
`EmbeddedChatComposer` shows `QuoteBatchView`, `send` composes with `ChatQuoteReply.compose` and clears the quotes only
after the turn is accepted (a refused send keeps them, as `testHostGoneMidSendKeepsDraftQuotesAndChips` pins for the
main chat). Send is enabled with quotes and no text, as in the main chat (`ChatComposerModel.canSend`).

**C2. Mac console.** The console feed is its own view: `OrchestratorMessageView` gains the same Quote row action
(hover button and context menu, the main chat's control) wired to the console engine's quotes; the composer part comes
from C1 through `EmbeddedChatComposer`.

**C3. iPhone.** The goal chat sets `rows.quote = composer.addQuote` for Watchman (`InboxTuneSession.swift:251`); the
console gets it from the ChatUI composer (A7) plus a Quote action on the bubble (`QuoteRowAction`). `TuneChatClient`
already sends `request.text` with quotes composed in (`ChatDraft(text:quotes:)`).

Quotes are only for the Watchman chats here; the inbox tune chat keeps its rows as they are.

### D. Edit, Regenerate, branches (gap 3, rest; D5)

Today both Watchman chats are flat: `beginEmbedded` writes rows with no `parent_id`, the leaf never moves, the
replays read by `created_at`, and every main-chat entry point (`Store.Start`, `SelectBranch`, `ReadFeed`) refuses a chat
with a `context_type`. The work chat's tree (`parent_id` + `active_leaf_message_id`, `activePath`, `newestLeaf`,
`db.ActiveChatPath`) is reused as is; the turn path stays `ai query --persist --compose` (its turn lock, its compose
kinds, CHAT-04), it only learns two more forms.

**D1b. One rule for the tree.** A Watchman chat (`branches(contextType)`: `watchman_goal`, `orchestrator` — one list,
next to `takesFiles`) is a tree like the main chat. A new helper in `internal/db` (every writer can import it, so the
`chatstore` ↔ `watchmangoal` cycle does not matter): `LinkChatRowTx(tx, conv, id, parent *int64)` sets the row's
`parent_id` (`parent`, or the chat's current leaf when nil) and moves `active_leaf_message_id` to it. It is a no-op
for any other chat. Every writer of a Watchman chat's rows calls it in the same transaction as its insert:

| Writer | Row | Parent |
|---|---|---|
| `beginEmbedded`, send | owner | current leaf |
| `beginEmbedded`, any | reply | the turn's owner row |
| `beginEmbedded`, Retry / Regenerate | reply | the owner of the reply it reruns (a sibling of that reply) |
| `beginEmbedded`, Edit | owner | the edited message's parent (a sibling; NULL for the first message = a root sibling) |
| `chat.message_append` (`chatstore/commands.go:644`) | note | current leaf |
| `watchmanact.insertChatNote` (`goal_reached.go:340`) | Watchman note | current leaf |

`orchestrator.clear` deletes every message of the console chat and sets the leaf NULL in the same transaction (the
rows are gone; `parent_id` cascades anyway). A writer test scans the Go tree for `INSERT INTO chat_messages` and fails
on a new one that does not call `LinkChatRowTx` (allow-list of the main chat's `insertMessageTx`, which links itself).

**D2b. Migration 00235.** Chains the existing rows of every `watchman_goal` and `orchestrator` chat in id order
(00076's `UPDATE … SET parent_id = (SELECT MAX(p.id) … p.id < id)`, limited to those chats and to rows with a NULL
parent) and sets each chat's leaf to its highest id. A flat chat so reads the same after the migration as before. Data
only, in goose's transaction; Down sets those parents and leaves back to NULL. No schema change, so no `schema.sql`
diff; the golden snapshot is unchanged.

**D3b. The replays walk the branch.** `watchmangoal.chatHistory` and `orchestrator.history` read
`db.ActiveChatPath(conv)` (root → leaf) instead of `ORDER BY created_at`. Their other filters stay (the current turn's
rows, Watchman notes out of the goal replay, console owner rows only when `orchestrator_turns` names them). Because the
turn's own rows are linked before the compose runs, the path from the new leaf is the right history for an edit and a
regenerate too: the edited branch's later rows are not on it.

**D4b. Two more turn forms of `ai query --persist --compose`.**

- `--edit <owner message id>` with the new text on stdin (`owner_text`, may be empty when the edited message has
  files): a new owner row as a sibling of that message, its files sent again (they stay linked to the original, as the
  main chat's `prepareEditTx` does — v1 limit), then the reply. Console: a new `orchestrator_turns` row for the new
  owner with this turn's access (`orchestratorTurnAccess()`), as a send.
- `--regenerate <reply id>` with no `owner_text`: a new reply as a sibling of that reply, under the same owner; the
  owner's files are sent again (goal: `messageAttachmentsTx(owner)`, generalising `newestOwnerAttachmentsTx`); console:
  `copyRetriedTurnTx` keyed by that reply, as Retry.
- Both refuse, writing nothing (`stale_retry`, the Retry's existing reason and text pattern): the message is not on
  the chat's active path, has the wrong role, or is a Watchman note (`client_key` under `db.WatchmanChatKeyPrefix`).
  `--edit`, `--regenerate` and `--expect-reply` are mutually exclusive; each needs `--persist` and `--compose`.
  Retry (`--expect-reply`) keeps its rule (the newest reply only); its new reply now hangs under the same owner too.

**D5b. Branch select.** `chatstore.SelectEmbeddedBranch(ctx, conv, messageID)`: a Watchman chat only (others
`ErrNotFound`, as `SelectBranch` answers for them today), takes the chat's compose turn lock without waiting (a running
turn answers `turn_running`; the main chat's `TestChatstore_BranchSelectMidTurn` behaviour is not copied, because an
embedded turn links its rows under the leaf it read), and moves the leaf to `newestLeaf(messageID)`. Two callers, one
function: tower command `chat.select_branch` (Mac; `refuseMainChatTx` like `chat.set_model`) and hub action
`tune_branch_select {conversation_id, message_id}` (phone).

**D6b. Feeds carry siblings.** Each row on the active path carries the main feed's `FeedSiblings` (`index`, `count`,
`ids` when more than one):

- Go: `tuneWindowTx` (`chatengine/tune_feed.go:89`) windows the active path instead of the newest ids and fills
  siblings with `chatBranchTx` instead of the hard-coded 1/1; `orchestrator.Feed` filters its messages to the active
  path and gives each `MessageEntry` `Siblings` (`json:"siblings,omitempty"`). A new tower so tells the phone it can
  branch: an old tower's feed has no `siblings`, and the phone then shows no Edit, Regenerate or switcher (an old
  tower would ignore `mode` and run an edit as a new message).
- Mac goal chat: `EmbeddedChatStore.loadMessages` reads a Watchman chat through `ChatTreeQueries.thread` (the main
  chat's tree read, siblings included); every other embedded chat keeps `fetchByConversation`.
- Mac console: `OrchestratorFeedQueries.messages` reads the active path through the same tree read.

**D7b. Mac.** `EmbeddedChatView.rowActions` sets `allowsEdit`, `allowsRegenerate` and `selectBranch` for the Watchman
chats (every other embedded chat keeps them off). `EmbeddedChatEngine` gains `beginEditing(message)` (the composer
fills with the message's text, as `ChatComposerModel.beginEditing`; Cancel restores the draft) and
`regenerate(reply)`; both run `ChatQueryPersist` with the new flag; `selectBranch` calls `chat.select_branch` and
reloads. The console's `OrchestratorMessageView` gets the same actions (hover row and context menu: Quote, Edit on
an owner message, Regenerate on a reply) and the 1/2 switcher, ChatUI's own view (`ChatMessageRow.swift:138-180`
moved into a `public struct ChatBranchSwitcher`, no visual change).

**D8b. iPhone.** `tune_turn` gains `mode` (`send` | `edit` | `regenerate`, default `send`) and `message_id`;
`TuneArgv` maps them to `--edit` / `--regenerate` (ids only, CHAT-04). `TuneChatClient` sends `.edit` and
`.regenerate` and answers `.branchSelect` through `tune_branch_select` instead of `unsupported`; `InboxTuneSession`
turns on edit, regenerate and the switcher for Watchman when the feed carries siblings (the inbox tune chat stays
as it is). The console bubbles in `WatchmanSegmentView` get the same actions as a context menu and
`ChatBranchSwitcher`; `WatchmanChatClient` sends the two modes by `conversation_id`.

### M. Model choice per chat (gap 3, rest; D6, D11)

Today a Watchman turn runs on the configured provider at the strong tier, with the Claude ↔ Codex fallback when it is
on (`toolRoutingEnabled`: no `--provider`, no `--model`). `chat.set_model` already stores `provider`/`model` on an
embedded chat (`chatstore/commands.go:360`), and nothing reads it for a compose turn.

**D-M1. Storage.** The chat's `chat_conversations.provider` / `model`. Auto = both NULL. `chat.set_model` accepts an
empty provider as Auto (today it refuses it as unknown) and refuses a provider that does not run the tool child for a
Watchman chat (D11). One store function, `chatstore.SetEmbeddedModel(tx, conv, provider, model)`, behind both writers.

**D-M2. The turn reads it.** `ai query --compose` with no `--provider`/`--model` of its own reads the chat's pick in
its first read and applies it as those flags would (`applyProviderOverride`, `aiFlagModel`): a pinned turn, no
fallback, as the work chat's pinned pick. A provider only = that provider's strong tier. Auto = today's path, fallback
included. The reply row records the provider and model that ran (today: `cfg.AI.Provider`). A stored provider the
registry no longer offers (uninstalled, renamed) is ignored for that turn (Auto), the class logged; the pill shows
Auto. Mac and phone pass nothing: one reader, in Go.

**D-M3. Mac.** The goal pane's and the console's composer show ChatUI's `ChatRoutingAccessory` (the work chat's pill),
built with `ChatRoutingModel` from `AIModelCatalog` filtered to tool-running providers, with Auto. A pick writes
`chat.set_model` at once (the code-question pill's pattern, `CodeQuestionSurface.setModelChoice`) and applies from the
next turn; a turn already running keeps its model.

**D-M4. The tool gates read the same pick.** Three places decide "tools or draft-only" from the configured provider:
Mac `WatchmanChat.decideTools` (`WatchmanChat.swift:157`), the hub's `withTools` (`tune_runner.go:248`) and
`newQueryClientWith` (`generator.go:261`). They read the chat's effective provider (its pick, else the configured one)
through one Go helper (`chatstore.EffectiveProvider`) and its GRDB twin; their rules do not change. These lines sit in
#438's files: the change is announced to #438 before the task starts, and whichever lands second rebases.

**D-M5. iPhone.** `tune_feed` carries the chat's `routing` (`provider`, `model`, or none = Auto) and the main chat
list's `models` catalog (`chatengine/list.go:62`), filtered as in D11. `TuneChatPane` passes ChatUI's
`ChatRoutingModel` to `ChatComposerView(routing:)` (the phone main chat's pill) when the feed carries `models`; an old
tower sends none, so there is no pill. A pick travels with the next `tune_turn` as `routing {mode: auto|pinned,
provider, model}` (the main chat's shape); the hub stores it with `SetEmbeddedModel` before it spawns the turn. The
console composer (A7) gets the same pill.

### E. Voice in every phone chat (gap 4; D7, D12, D13; mockup ask #2572)

ChatUI already has the slot: `ChatComposerServices.dictation` (`ChatComposerServices.swift:5-12`), used by
`ChatComposerField.dictated()` when the field has a `dictationTargetID`. The Mac fills it (`MacDictatedField`); the
phone fills nothing. CHAT-05 keeps the phone's code out of `ChatUI/Composer/`, so all of it lives in the app.

**E1. Engine.** `WatchtowerMobile/Sources/Features/Dictation/PhoneDictation.swift`: one `@MainActor` `PhoneDictation`
(app-wide, in `AppEnvironment`), phases `idle`, `preparing`, `recording(target)`, `failed(reason)`. Speech:
`SFSpeechRecognizer(locale: .current)` with `requiresOnDeviceRecognition = true` (iOS 17, the app's floor), audio
from an `AVAudioEngine` input tap, partial results as a live preview. `supportsOnDeviceRecognition == false` → the
D13 line. One target at a time: starting in another field stops the first and keeps its text.

**E2. Field.** `PhoneDictatedField` (app target) wraps the field the slot hands it: a mic button after it (mockup
screen 1); while recording, the button becomes the capsule (time, level, stop) and the field shows `text + partial`
as a non-editable preview (screen 2). Stop writes the final transcript into the binding once, as an outside append
(a space before it when the text does not end in one) — one undo step (D12). The `ChatComposerServices` value the app
sets at its root carries `dictation`, so every `ChatComposerView` gets it; each composer config gets a
`dictationTargetID` (main chat: its conversation key; `InboxTuneSession.fieldConfig`: `tune.<context>.<id>`;
console: `orchestrator.<workbench>`).

**E3. The meeting recorder wins.** While `PhoneRecorderController.holdsMicrophoneOrScreen` is true the mic is greyed
with "Voice input is off while a meeting is recording." (screen 5). The recorder's start calls
`PhoneDictation.stop(keepText: true)` before it configures the audio session, so a recording that starts
mid-dictation ends it with the words kept. Dictation never changes the audio session while the recorder holds it:
it activates `.record` only when the recorder is idle and deactivates with `notifyOthersOnDeactivation` at stop.

**E4. Stops.** An audio-session interruption (a call, Siri), the app going to the background, the composer's view
going away, a recognizer error or the one-minute recognition limit: dictation stops and keeps what it heard (the final
text if the recognizer gave one, else the last partial). A send while recording first stops and appends, then sends.

**E5. Permission.** The first tap asks for the microphone (`AVAudioApplication.requestRecordPermission`) and speech
recognition (`SFSpeechRecognizer.requestAuthorization`). Refused or restricted → "Watchtower can't use the
microphone." / "…speech recognition." with a Settings link (screen 6); the keyboard and its own mic still work.
`Info.plist` gains `NSSpeechRecognitionUsageDescription`; `NSMicrophoneUsageDescription` names voice input beside
meetings.

**E6. Where not.** The workchat terminal bar (`WorkchatComposerBar`) and the board's comment fields are not ChatUI
composers and keep the keyboard's mic (mockup rules).

### F. Files of a deleted chat go at once (gap 5)

The cycle: `chatstore` → `internal/diagnostics` (only for `ErrorClass`, `commands.go:16,609`) → `internal/daemon` →
`internal/orchestrator` → `internal/watchmangoal`, so `watchmangoal` and `orchestrator` cannot import `chatstore`. The
fix needs no import from them: the deleters return the ids, the caller removes the folders.

- **F1. Goal cleared (undo of a first goal).** `watchmangoal.ClearTx` returns the deleted conversation ids (`DELETE …
  RETURNING id`). `orchestrator.ToolDeps` gains `ChatsGone func(ids []int64)`, filled in `cmd/orchestrator_tools.go`
  with `chatstore.RemoveConversationFiles`; `undoGoal` calls it after its transaction commits.
- **F2. Target deleted.** `cmd/targets.go` reads the target's goal conversation ids before `DeleteTarget` and calls
  `RemoveConversationFiles` after it (the trigger deletes the rows). The Desktop board deletes through this CLI
  (`WorkbenchCLI.deleteTarget`). The Targets tab's GRDB delete lists `project_id IS NULL` targets only; Task F checks
  that a goal is set only on a workbench target and, if not, routes that delete through the CLI too.
- **F3. Workbench deleted.** `cmd/workbench.go` already gets the ids from `DeleteWorkbenchChats`; it calls
  `RemoveConversationFiles` for each, next to `RemoveFreeChatWorkDirs`.
- **F4. Console Clear chat.** `orchestrator.clear` deletes the cleared messages' attachment rows in its transaction
  (`DELETE FROM chat_attachments WHERE conversation_id = ? AND message_id IS NOT NULL`, before the messages) and
  removes their files after commit through `CommandDeps.FilesGone func(paths []string)` (filled in cmd with
  `chatstore`'s unreferenced-file removal). Without it the rows would turn pending (`message_id ON DELETE SET NULL`)
  and wait a week for the sweep. Pending files (not yet sent) stay: they are the composer's.

A folder removal that fails is logged by class only and never undoes the delete; the orphan sweep of the next turn
(`removeOrphanConversationDirs`) is the backstop.

## Failure modes

| Path | Failure | What happens | Test |
|---|---|---|---|
| A1 console turn with files | an id is not a pending file of this chat (sent already, other chat, deleted) | `ErrNotAttachable`/`ErrInvalid`, nothing written | `TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow`, `TestEmbeddedTurn_ConsoleForeignFileWritesNothing` |
| A1 | host (`ai query`) dies after commit, before the reply | the owner row and its bound files stay, reply `partial`; Retry resends the files | `TestEmbeddedTurn_ConsoleRetryResendsTheFiles` |
| A1 | crash before commit | nothing bound, files stay pending, tray still lists them (Mac) / outbox resends (phone) | `TestEmbeddedTurn_ConsoleFailedStartLeavesFilesPending` |
| A2 migration | crash mid-migration | goose's transaction: old trigger stays | `TestMigration00234_ConsoleImagesNotMedia` (up and down) |
| A4 hub | phone sends ids in the by-context form | refused `tuneNoFilesMessage` before the chat is made | existing `TestOrchestratorTurn_FilesRefusedBeforeTheChat` (kept) |
| A4 | older tower, newer phone | the tower refuses files on a console chat with `tuneNoFilesMessage`; the phone shows it on the message, the files stay in the outbox row | `WatchmanChatClientAttachTests.testOldTowerRefusalShowsOnTheMessage` |
| A7 phone | app killed after upload, before send | the files are pending on the tower; the composer is in-memory, so they are lost from the phone and swept after 7 days | `TestSweep_ConsolePendingOlderThanAWeek` |
| A7 | app killed after the outbox write | the resend carries the same ids and `client_key`; the tower answers the first turn | `WatchmanChatClientAttachTests.testResendCarriesTheSameFilesAndKey` |
| B2 `ai query` | empty prompt with no files | refused as today | `TestQueryInput_EmptyPromptNeedsFiles` |
| B3 hub | blank text, no files | refused as today | `TestTuneTurn_BlankTextNeedsFiles` |
| B5 replay | a file-only owner row | replayed as `[files: …]` | `TestChatHistory_FileOnlyRowNamesItsFiles` (goal, console) |
| C1 | send refused (host gone) | quotes and text stay in the composer | `EmbeddedChatEngineQuoteTests.testRefusedSendKeepsQuotes` |
| F1–F3 | folder removal fails | logged by class, delete stands, the next turn's orphan sweep removes it | `TestTargetsDelete_RemovesGoalChatFiles`, `TestWorkbenchDelete_RemovesConsoleFiles`, `TestOrchestratorUndo_FirstGoalClearRemovesItsFiles` |
| F4 | crash after commit, before the file removal | rows gone, files left in the live chat's folder with no row; they go with the folder when the chat goes (F3) — a known window of one crash, not swept earlier | `TestOrchestratorClear_RemovesSentFilesKeepsPending` |
| D4b edit/regenerate | the target message left the active path (another device switched branch, a newer edit) | `stale_retry`, nothing written, the composer keeps the edit text | `TestQueryCompose_EditOffThePathWritesNothing`, `…RegenerateOffThePathWritesNothing` |
| D4b | host dies after commit | the new owner/reply rows and the leaf stay; the reply is `partial` with Retry, as a send | `TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf` (rows before spawn) |
| D2b migration | crash mid-migration | goose's transaction: chats stay flat, the next start runs it again | `TestMigration00235_ChainsWatchmanChats` (up, down, a flat chat reads the same) |
| D5b branch select | a turn is running | `turn_running`, leaf unchanged; the switcher shows the refusal line | `TestSelectEmbeddedBranch_RefusedMidTurn` |
| D6b | old tower, new phone | no `siblings` in the feed → no Edit, Regenerate, switcher; no `models` → no pill | `InboxTuneSessionBranchTests.testOldTowerFeedHidesBranchControls`, `…testOldTowerFeedHasNoPill` |
| D-M2 | stored provider no longer offered | that turn runs Auto, class logged; pill shows Auto | `TestQueryCompose_UnknownStoredProviderRunsAuto` |
| D-M2 | the pinned provider fails (not signed in, quota) | the turn fails like a pinned work-chat turn, error on the reply with Retry; no silent fallback | `TestQueryCompose_PinnedPickHasNoFallback` |
| D-M5 | hub stores the pick, then the spawn fails | the pick stays (it is the owner's choice), the turn shows its error | `TestTuneTurn_RoutingStoredBeforeSpawn` |
| E3 | the recorder starts mid-dictation | dictation stops first, words kept, the recorder gets the session | `PhoneDictationTests.testRecorderStartStopsAndKeepsText` |
| E4 | interruption, background, view gone, recognizer error | stops, keeps the last words, session released | `PhoneDictationTests.testInterruptionKeepsText`, `…testBackgroundStops`, `…testRecognizerErrorKeepsPartial` |
| E5 | permission refused | error line with Settings, no audio started | `PhoneDictationTests.testDeniedPermissionShowsTheLine` |
| E1 | no on-device model for the language | D13 line, nothing recorded | `PhoneDictationTests.testNoOnDeviceModelRefuses` |

## Writers of the same data and races

- **`chat_attachments` of a console chat:** Mac engine `attach` (pending insert), hub `chat_attachment` (pending
  insert), `beginEmbedded` (bind), the stale sweep, `orchestrator.clear` (F4), the conversation's cascade on delete.
  Every write is one transaction under the database's write lock (`BEGIN IMMEDIATE`). Bind vs sweep: the sweep runs in
  the binding turn's transaction after the link, and only takes rows older than 7 days, so a file attached now is never
  swept by a turn that binds it. Bind vs clear: clear holds the console's compose turn lock (`turnLockPath`, taken
  without waiting) across its delete, so no turn binds meanwhile; a turn starting during a clear waits.
- **Two sends of one owner message (Mac + phone, or a resend):** the per-conversation turn lock and the
  `client_key` / turn id keep it to one turn (`TestQueryCompose_SecondTurnInOneConversationIsBusy`); the loser gets
  `turn_running` and keeps its draft and files.
- **The chat folder:** `SaveAttachment` (creates), `removeUnreferenced`, `RemoveConversationFiles`,
  `removeOrphanConversationDirs`. A late upload into a chat that was just deleted: `SaveAttachment` checks the chat row
  in its transaction and refuses `ErrConversationGone`, removing the file it wrote; the delete's folder removal wins.
- **The tree of a Watchman chat (`parent_id`, `active_leaf_message_id`):** `beginEmbedded` (send, edit, regenerate,
  Retry), `chat.message_append`, `watchmanact.insertChatNote`, `SelectEmbeddedBranch` (Mac `chat.select_branch`, hub
  `tune_branch_select`), `orchestrator.clear`, migration 00235. All link in the insert's own transaction under the
  write lock. Turns and branch select both take the chat's compose turn lock, so they never interleave; a note may
  land between two turns and simply hangs under the leaf it read. A note written while a branch select waits for the
  lock lands under the old leaf, then the select moves the leaf off it: the note stays on the old branch (visible by
  switching back) — accepted, notes are rare and never lost. Mac vs phone select at the same moment: the lock orders
  them, the second wins (last writer).
- **A chat's model pick:** Mac `chat.set_model`, hub `tune_turn` `routing`. Last write wins; a turn reads the pick once,
  at its start, so a pick made mid-turn applies to the next turn on both devices.
- **The phone microphone:** `PhoneDictation` and `PhoneRecorderController`. The recorder always wins (E3): its start
  stops dictation synchronously on the main actor before touching the session; dictation refuses to start while the
  recorder holds the mic.

## Guard tests touched

| Guard | Falls? | How |
|---|---|---|
| CHAT-04 `TestChat04_TuneArgvCarriesAttachmentIdsOnly`, `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly`, `TestChat04_TuneTurnArgvCarriesNoContent`, `TestChat04_ClaudeSendsRealAttachmentAsContentBlock` | no | ids stay on argv; a console case is added beside the goal case |
| CHAT-01 `TestEmbeddedTurn_MainChatIsRefusedAndWritesNothing`, `TestQueryPersist_MainChatIsRefusedAndWritesNothing`, `TestQueryCompose_SecondTurnInOneConversationIsBusy`, `TestQueryCompose_StaleRetryWritesNothing`, `TestChatstore_MatchesSwiftFixture`, `TestChat01_RegenerateAndEditRowsBeforeTheTurnIsSent` | no | untouched paths |
| `testHostGoneMidSendKeepsDraftQuotesAndChips` | no | main chat; C1 mirrors it for the engine |
| AGENT-04 `testBuildArgsWithoutToolModeNeverEmitsToolsFlag`, `testBuildArgsEmitsChatToolModeFlags`, `TestAgent04_Orchestrator*` | no | no tool change (D9) |
| LIVE01 `internal/db/live01_test.go` | no | no new reader of live tables |
| PROJ-02 `TestProj02_DeleteProjectLeavesNoRows`, `TestDeleteWorkbenchDropsAskExplainChats` | no | F3 adds file removal after the same deletes |
| `TestConversationOps_MainChatsOnly` (`attachments_test.go:181`) | yes, by intent | its console row moves to the "takes files" side; every other embedded type stays refused |
| `TestEmbeddedTurn_AttachmentMissingWritesNothing` (`embedded_files_test.go:57`) | yes, by intent | its console case (`ErrNotAttachable`, `:74`) becomes a case with a missing id (`ErrInvalid`); the "writes nothing" assertion stays |
| `TestAIQuery_AttachmentFlagNeedsAPersistedTurn` (`ai_query_files_test.go:123`) | yes, by intent | the console case (`:129`) is dropped; the "needs --persist" cases stay |
| `TestOrchestratorTurn_FilesRefusedBeforeTheChat` (`orchestrator_turn_test.go:127`) | no | the by-context form keeps refusing (A4) |
| `EmbeddedChatEngineAttachmentTests.testSendNeedsTextBesideTheFiles` (`:141`), `TuneChatClientAttachTests.testWatchmanSendNeedsTextBesideTheFiles` (`:173`) | yes, by intent | turned around: a Watchman send with files and no text goes; a surface with `filesNeedText` still needs text |
| `ChatComposerFilesNeedTextTests` | no | the flag stays in ChatUI; only the Watchman specs set it false |
| `EmbeddedChatEngineAttachmentTests.testASurfaceWithoutAttachmentsHasNoPaperclip` (`:190`) | no | it uses a surface other than the console (check in Task A5; if it uses the console, switch it to a meeting chat) |
| `TuneChatClientAttachTests.testInboxTuneTakesNoFiles` (`:264`) | no | inbox tune unchanged |
| `TestGoalClear_*` (`goal_test.go:289-326`), `TestOrchestratorUndo_FirstGoalCleared` (`undo_test.go:533`) | no | `ClearTx` gains a return value; callers updated, assertions kept |
| `TestEmbeddedTurn_RemovesGoneChatsFolders` | no | the console turn runs the same sweep |
| `compose_cases.json`, `cmd/ai_query_compose_watchman_test.go`, `routing_test.go` | no | B5 adds a case; existing cases have text |
| CHAT-01 `TestChat01_RegenerateAndEditRowsBeforeTheTurnIsSent`, `TestChatstore_BranchSelectMidTurn`, `TestSelectBranch_NewestLeafUnderSibling`, hub `chat_branch_select` cases | no | main chat path untouched; embedded select is a separate function |
| `TestQueryCompose_StaleRetryWritesNothing` | no | Retry keeps its rule; the new forms get their own stale tests |
| `TestGetChatHistory_ActivePathOnly`, `TestHistoryBefore_*` | no | main chat replay untouched |
| `compose_cases.json` (goal and console compose) | no | 00235 makes old flat chats read the same; new cases add a branch |
| `InboxTuneSheetTests.testCopyAndArtifactsWork` (`:745`) | check in Task D8b | if it asserts "no edit" on a Watchman chat it is turned around (D5); on the inbox tune chat it stays |
| `SessionChatViewTests` (`:534`), `ChatUIMacRowTests` (`:42`) "no edit" | no | other chats |
| `TestChatSetModel_*` (none in Go today), Swift `CodeQuestionSurfaceTests` | no | set_model keeps its behaviour for code-question chats; Auto and the D11 refusal get new tests |
| LLMTRANSPORT-01 | no | D11 filters by the `RunsChild` capability, never by name |
| AGENT-04 `TestAgent04_*`, the Swift `decideTools` tests (`agent-actions.md:62`) | no | rules unchanged; their input becomes the effective provider, equal to the configured one when no pick is stored (every existing test) |
| Watchman/orchestrator daemon routing `watchman_twin_test.go:99`, `orchestrator_test.go:204` | no | daemon calls, not the chat |
| `ChatComposerPhoneTests` dictation append (`:461`) | no | E2 writes once, as that test's outside append |
| CHAT-05 `testChat05ComposerOnlyEditsItsBindingAndCallsClosures`, `MacComposerStyleScanTests` | no | phone code lives in the app; ChatUI only gains `public ChatBranchSwitcher` (Feed/, not Composer/) |

None is weakened; the four "by intent" changes follow D1–D3. They are what the brief asks to change, so no extra ask.

## Tasks → tests

Depends on: A1 → A3, A4, A6; A2 alone; B1–B5 alone; C alone; F alone; D1b–D3b → D4b → D5b–D6b → D7b, D8b; D-M1–M2 →
D-M3–M5; E alone. Lanes: Go (A1–A4, A6, B2, B3, B5, F, D1b–D6b, D-M1, D-M2, D-M4 Go part), Mac (A5, B1, C1, C2, D7b,
D-M3, D-M4 Swift part), phone (A7, B4, C3, D8b, D-M5) after the Go lane merges, voice (E) from the start.

| Task | Promise | Tests |
|---|---|---|
| A1 store | console binds files, Retry resends, sweep | `TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow`, `…ConsoleForeignFileWritesNothing`, `…ConsoleRetryResendsTheFiles`, `…ConsoleFailedStartLeavesFilesPending`, `TestSweep_ConsolePendingOlderThanAWeek`, `TestConversationOps_MainChatsOnly` (updated) |
| A2 migration 00234 | console images not media | `TestMigration00234_ConsoleImagesNotMedia`, `TestSchemaGolden`, `TestDesktopTestSchema` |
| A3 `ai query` | `--attachment` with `--compose orchestrator` | `TestAIQuery_ConsoleAttachmentBlocksAndArgv`, `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly` (console case) |
| A4 hub | console by conversation id takes files | `TestTuneTurn_ConsoleByConversationTakesFiles`, `TestChat04_TuneArgvCarriesAttachmentIdsOnly` (console case) |
| A5 Mac | paperclip, feed chips | `OrchestratorChatSurfaceTests.testTakesFiles`, `OrchestratorFeedQueriesTests.testMessageCarriesItsFiles` |
| A6 Go feed + Kit | record carries files | `TestFeed_MessageCarriesItsFiles`, `TestOrchestratorRecord_Attachments`, Kit `OrchestratorRecordTests.testDecodesAttachmentsAndTheirAbsence` |
| A7 phone | ChatUI composer, upload, send by id, outbox | `WatchmanChatClientAttachTests` (send form, resend, old tower), `WatchmanSegmentStateTests.testComposerTakesFilesOnceTheChatExists` |
| B1–B4 | file-only send | `EmbeddedChatEngineAttachmentTests.testFilesWithoutTextAreSent`, `TestQueryInput_EmptyPromptNeedsFiles`, `TestAIQuery_FilesOnlyTurnClaudeAndCodex`, `TestTuneTurn_BlankTextNeedsFiles`, `TuneChatClientAttachTests.testWatchmanFilesWithoutTextAreSent` |
| B5 replay | file-only rows named | `TestChatHistory_FileOnlyRowNamesItsFiles` (goal, console) |
| C1–C3 quotes | quote in both chats, both devices | `EmbeddedChatEngineQuoteTests` (compose, refused send keeps quotes, quotes-only send), `ProjectConsoleQuoteTests`, phone `WatchmanQuoteTests` |
| F1–F4 cleanup | files go at once | `TestOrchestratorUndo_FirstGoalClearRemovesItsFiles`, `TestTargetsDelete_RemovesGoalChatFiles`, `TestWorkbenchDelete_RemovesConsoleFiles`, `TestOrchestratorClear_RemovesSentFilesKeepsPending`, `TestGoalClear_ReturnsTheDeletedChats` |
| D1b–D3b tree | link rule, migration 00235, branch replays | `TestLinkChatRowTx_*`, `TestChatMessageInserts_AllLink` (scan), `TestMigration00235_ChainsWatchmanChats`, `TestChatHistory_WalksTheActiveBranch` (goal, console), `TestOrchestratorClear_ResetsTheLeaf` |
| D4b `ai query` forms | edit, regenerate, stale refusals, files resent | `TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf`, `…RegenerateIsASiblingReply`, `TestQueryCompose_EditOffThePathWritesNothing`, `…RegenerateOffThePathWritesNothing`, `…EditRegenerateExpectReplyExclusive`, `TestChat04_AIQueryEditArgvCarriesIdsOnly` |
| D5b–D6b select + feeds | one select function, siblings in both feeds | `TestSelectEmbeddedBranch_*`, `TestTuneFeed_SiblingsOnTheActivePath`, `TestFeed_MessagesOnTheActivePathWithSiblings`, `TestTuneBranchSelect_*` |
| D7b Mac | edit, regenerate, switcher in both chats | `EmbeddedChatEngineBranchTests`, `ProjectConsoleBranchTests`, `ChatBranchSwitcherTests` |
| D8b phone | modes over the hub, feed-gated controls | `TestTuneTurn_ModesMapToFlags`, `TuneChatClientBranchTests`, `InboxTuneSessionBranchTests`, `WatchmanChatClientBranchTests` |
| D-M1–M4 model, Go + Mac | Auto/pinned per chat, read by compose, tool gates on the effective provider | `TestChatSetModel_AutoAndToolRuntimesOnly`, `TestQueryCompose_StoredPickPinsTheTurn`, `…UnknownStoredProviderRunsAuto`, `…PinnedPickHasNoFallback`, `TestEffectiveProvider`, `WatchmanChatToolsTests.testDecideToolsReadsThePick`, `WatchmanModelPillTests` |
| D-M5 model, phone | feed carries routing + models, pick with the turn | `TestTuneFeed_CarriesRoutingAndModels`, `TestTuneTurn_RoutingStoredBeforeSpawn`, `TuneChatPaneRoutingTests` |
| E1–E6 voice | mic in every ChatUI composer on the phone | `PhoneDictationTests` (start/stop append once, one target, recorder wins, interruption, background, permission, no on-device model), `PhoneComposerServicesTests.testEveryComposerHasADictationTarget` |
| Docs | `watchman.md`, `watchman-orchestrator.md`, `voice-dictation.md`, `unified-chat.md`, `chat-redesign.md`, `iphone-chat.md`, `docs/guide` Watchman and phone pages, `docs/inventory/chat.md` (#3014 entry), `docs/features/README.md` summary | `go test ./docs/guide` |

## Not in scope

Tools and approval of the Watchman chats (D9, #438). The inbox tune chat (no files, no quotes). A file sent before the
console chat exists (A7: first message text-only).
