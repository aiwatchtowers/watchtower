# Watchman chats behave like the work chat, part 2 — design

**Target:** #3014 · **Date:** 2026-12-14 · **Status:** draft for review · **Follows:** #3001 (PR #1239,
`2026-12-13-watchman-chat-attachments-design.md`)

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
- D5 — Edit of the owner's message and branches: **pending ask #2567** (full branches / goal chat only / cheap edit).
- D6 — Model choice per Watchman chat: **pending ask #2567**.
- D7 — Voice input on the iPhone: **pending ask #2567** (every phone chat / Watchman chats only / not now).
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

### D. Edit, branches, model choice (gap 3, rest) — pending ask #2567

Filled after the answer. What exists:

- Edit/branches: the main chat's `chat_messages.parent_id` + `active_leaf_message_id`, `prepareEditTx`,
  `chat_branch_select`; the Watchman chats are flat, their replay reads by `created_at`, `ai query` has no edit form,
  `tune_feed` fakes siblings 1/1.
- Model: `ai query` has `--model`/`--provider`; the Watchman surfaces pass none (configured provider, strong tier, the
  Claude↔Codex fallback); tools follow the provider (`decideTools`, `providers.RunsChild`); `chat.set_model` already
  stores a choice for an embedded chat; `CodeQuestionModelPill` is the Mac template. The phone needs `--compose` to read
  the stored choice (or `tune_turn` to carry it).

### E. Voice on the iPhone (gap 4) — pending ask #2567

Filled after the answer. What exists: ChatUI's `ChatComposerServices.dictation` hook and `dictationTargetID`; no phone
implementation; `NSSpeechRecognitionUsageDescription` missing; mic contention with the meeting recorder
(`PhoneRecorderController.holdsMicrophoneOrScreen`). Any new control gets a mockup ask first.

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

None is weakened; the four "by intent" changes follow D1–D3. They are what the brief asks to change, so no extra ask.

## Tasks → tests

Depends on: A1 → A3, A4, A6; A2 alone; B1–B5 alone; C alone; F alone. Lanes: Go (A1–A4, A6, B2, B3, B5, F), Mac
(A5, B1, C1, C2), phone (A7, B4, C3) after the Go lane merges.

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
| Docs | `watchman.md`, `watchman-orchestrator.md`, `docs/guide` Watchman pages, `docs/inventory/chat.md` (#3014 entry), `docs/features/README.md` summary | `go test ./docs/guide` |

## Not in scope

Tools and approval of the Watchman chats (D9, #438). The inbox tune chat (no files, no quotes). A file sent before the
console chat exists (A7: first message text-only).
