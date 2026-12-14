# Watchman chat takes files — design

**Target:** #3001 · **Date:** 2026-12-13 · **Status:** draft for review

## Problem

The owner cannot attach an image to the Watchman goal chat (`chat_conversations.context_type = 'watchman_goal'`), on
the Mac or on the iPhone. The main AI chat takes images, PDFs and text files; the Watchman chat must behave the same.

Root cause: the Watchman chat has no attachment path at any layer. Not a cause: the narrow surface's checks.
`checkNarrowContext` (`cmd/mcp.go:476`) only checks that the conversation is the chat of its surface and context; it
reads no attachment and is unchanged. The narrow surface's other limits (no read folder, no Quick Connection, no
built-in; `newQueryClientWith`) are about tools, and files are no tool: a narrow turn takes files like any other.

| Layer | Today | Evidence |
|---|---|---|
| Mac view | `WatchmanChatPane` → `EmbeddedChatComposer` builds `ChatComposerField` with no `onAttachFiles`, no `onPasteData`: no paperclip, no drop, no paste | `EmbeddedChatView.swift:347` |
| Go store | `chatstore.SaveAttachment` inserts only `WHERE context_type IS NULL`: a Watchman chat gets `ErrConversationGone` | `attachments.go:277`; red test `TestSaveAttachment_WatchmanGoalChat` |
| Turn | `ai query --persist` → `BeginEmbedded` takes no attachment ids; `queryStream` sends text only; the claude `ai.Client.Query` has no image input (codex has `SetImages`) | `cmd/ai.go`, `internal/chatstore/embedded.go:49` |
| Phone view | `TuneChatPane` builds `ChatComposerView` with no `attachButton`/`onPasteData` | `InboxTuneSheet.swift:208` |
| Hub | `tune_turn` (`TuneTurnParams`, `handlers.TuneTurn`, `TuneArgv`) carries no ids; `chat_attachment` intake refuses the chat twice (`ConversationExists` + `SaveAttachment`, both `context_type IS NULL`) | `handlers/tune.go:109`, `tune_runner.go:211`, `conversations.go:58` |

## Decisions

- D1 — The Watchman chat takes files the way the main chat does: images, PDFs where the provider takes them, text
  files; paperclip, drop and paste on the Mac; picker and paste on the iPhone. Source: owner's words on #3001 («Он
  должен себя вести как обычный воркчат»), via session #436's brief.
- D2 — Same path, no copy: the files go through the engine's `attach` / the relay's `chat_attachment` into
  `chat_attachments`, are bound to the owner message in the turn's transaction, and reach the model by the main chat's
  rules (`chat.TurnAttachments`, `chat.BuildContentBlocks`, `ChatAttachmentLimits`). Source: #436's brief.
- D3 — Only `watchman_goal` is opened; every other embedded chat (meeting, idea, track, Discuss, project console) stays
  refused, as `TestConversationOps_MainChatsOnly` guards. The project console is listed as a gap, not opened here.
  Source: #436's brief (the bug and the fix name the Watchman chat; D5 sends a big gap to a comment) and the owner's
  answer on ask #2548 (comment 1: small gaps here, big ones as a comment); #2731 owns the console's turn path.
- D4 — Tools and approval of the Watchman chat (narrow surfaces, trust) are untouched: session #438 / target #2986 owns
  them. Source: #436's brief. G3 changes how a claude turn *with files* is started (its input format), which #438 may
  also touch; #438 was told by `send_to_session` (2026-12-13) and G3 works whether the run is gated or not.
- D5 — Small gaps with the main chat are fixed in this PR, big ones go to #3001 as a comment. Source: #436's brief.
  The split is in "Other gaps with the main chat".
- D6 — Stale pending files are swept (S1). Source: the owner's answer on ask #2548 (comment 5: orphans must not live
  until the chat is deleted). The age (7 days) and the moment (a Watchman turn's start) are this spec's proposal,
  open for the owner in this review: 7 days, so a tray or draft left open over a weekend is not swept.
- D7 — On the iPhone only the Watchman chat's pane takes files (`takesFiles`); the Inbox Tune sheet does not. Source:
  the owner's answer on ask #2548 (comment 6).
- D8 — The iPhone offers the main chat's picker as is (photos, camera, Files) and does not learn the provider's
  capabilities: a file the provider cannot take is refused by the tower at the turn, with the main chat's reason line,
  and the draft is kept. Source: the phone's main chat does the same (`ChatConversationView`, `allowsFiles: true`, no
  capability check); D1/D2 (same path as the main chat).

## Design

### G1. Store: a Watchman chat owns attachments

`SaveAttachment`'s insert and the hub's `chat_attachment` existence check accept `context_type IS NULL OR
context_type = 'watchman_goal'` (one shared SQL predicate, `attachableConversation`). `ConversationExists` itself is not
widened (feed, pin, rename, delete stay main-chat only); the intake calls a new `ConversationAttachable`. Files live
under `conversations/<id>/` as today, so deleting the chat removes them (`RemoveConversationFiles`, existing).
`DiscardAttachment` needs no change (it already keys by conversation + pending row).

### G2. Turn: `ai query --attachment <id>`

New repeatable flag `--attachment <id>` (ids only on argv — CHAT-04 forbids content and paths, ids are allowed). Valid
only with `--persist`, `--conversation` and a new owner turn (a Retry carries none: it reruns the stored message, whose
files are re-read from `chat_attachments` by message id). `BeginEmbedded` gets the ids: in its one transaction it
reads them with `pendingAttachmentsTx` (pending, this conversation) and links them with `linkAttachmentsTx` to the
owner row. A missing or already-linked id fails the turn with `ErrAttachmentMissing` before any row is written (exit
code `attachment_missing`, the composer keeps the draft). Only a `watchman_goal` conversation accepts ids; any other
refuses them (`ErrNotAttachable`).

### G3. Provider handoff — the main chat's rules

`cmd/ai.go` turns the bound `[]chat.Attachment` into the provider's input with the main chat's helpers:

- **claude** — `ai.Client.SetUserBlocks(blocks)` (blocks from `chat.BuildContentBlocks`, same caps and base64
  encoding as the warm chat). A run with blocks sends its user message as one stream-json line (`--input-format
  stream-json`), text block last. When the run is not already a gated stream-json run, `--strict-mcp-config` stays and
  no `--permission-prompt-tool` is added: only the input format changes. stdin closes after the result, as today.
  A turn with no files starts exactly as today (argv byte-identical). A gated run (if #438 gates the Watchman chat)
  already sends a stream-json line: the blocks go into that same line, the gate's argv is unchanged.
- **codex** — `chat.TurnAttachments` (text inlined, images through `SetImages` → `--image <0600 temp>`), as
  `turnBackend` does.
- **ollama / no image caps** — refused before the turn starts by `AttachmentCapsOf(caps)` (same message as the main
  chat's composer). The Mac composer hides the paperclip via `attachUnavailableReason` first (the Mac knows the
  provider's capabilities); the phone does not check them (D8) and gets the tower's refusal at the turn.
- **routed provider** (`newToolRouteProvider`) hands the files to the leaf of each attempt, by the same rules, right
  before that attempt's query. A leaf that cannot take a file (a fallback provider with no image input) fails that
  attempt with the `*chat.AttachmentError` reason line ("this model can't see images"); the files are never dropped
  silently. The router does not fall back on that error (it falls back only on quota/health errors), so the turn ends
  with the reason and the owner's message keeps its files for a Retry on another provider. Test:
  `TestToolRoute_LeafWithoutImagesRefusesTheTurn`.

### M1. Mac composer

The embedded engine gains an optional attachment tray, on only when the `ChatSurfaceSpec` says
`attachments: true` (Watchman only). The tray is the main chat's: `ChatComposerModel`'s attach/remove/notice code is
moved into a shared `ChatAttachmentTray` (WatchtowerChat ChatUI) that both `ChatComposerModel` and the engine use,
talking `.attach(.path)` / `.attachDiscard` over `chat.sock` — no copy of the logic. `EmbeddedChatComposer` passes
`onAttachFiles`, `onPasteData` (temp file, as `ChatViewModel.attachPasted`), `attachUnavailableReason` and
`pdfUnavailableReason` into `ChatComposerField`, which already draws the paperclip, drop target and chips. The send
passes the tray's ids as `--attachment` and clears the tray only when `ai query` reports `started`.

### P1. iPhone

`TuneChatPane` is shared by the Inbox Tune sheet and the Watchman chat. It gets a `takesFiles` flag (default `false`);
only `WatchmanChatView` passes `true`, so the Inbox Tune sheet draws no paperclip and pastes no file (the hub would
refuse an `inbox_tuning` upload anyway: `ConversationAttachable` is `watchman_goal` only). `TuneChatPane` with
`takesFiles` passes `attachButton` (`ImageAddMenu`, files on) and `onPasteData`.
`TuneChatClient` handles `.attach(.sealedUpload)` with the same sealed relay upload as `RelayChatClient.attach`;
`TuneTurnParams` gets `attachment_ids`; `ChatSendCoordinator`'s tune branch keeps the uploaded ids; `handlers.TuneTurn`
carries them and `TuneArgv` appends `--attachment <id>` per id (ids on argv, CHAT-04-safe). A refused tune turn
goes through the coordinator's existing refusal path, the main chat's, with one rule on both platforms:
- `attachment_missing` (a file swept or discarded elsewhere): the text comes back into the field, every pill of the
  draft is dropped and the line "Attached files expired — attach them again" shows;
- any other refusal (`attachment_unsupported`, host gone, tower unreachable): the text comes back and the staged
  pills stay, so the owner can send again or remove one.

### S1. Stale pending files are swept

A file attached and never sent (the Mac's tray is memory only, so an app quit leaves its rows; a phone draft
abandoned) stays a pending row. When a Watchman turn starts, `beginEmbedded` deletes, in the same transaction, the
chat's pending rows older than 7 days that the turn does not bind, and after the commit removes each file no row
points at any more (as `DiscardAttachment` does). The main chat keeps its drafts in memory too and has the same
orphans; it is not changed here (a sweep for it is noted in the #3001 comment).

## Failure modes

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| attach (Mac, `chat.sock`) | host (engine) closed mid-call | tray shows `attachUnreachableLine`; no row, or a pending row that a later attach/discard/chat delete cleans; draft kept | `ChatAttachmentTrayTests.testUnreachableHostNamesTheFile` |
| attach | file too big / unsupported | `ValidateAttachment` refuses, chip names why, nothing stored | existing `TestChatAttachment_LimitsSharedCases` + `TestSaveAttachment_WatchmanGoalChat` |
| upload (phone) | relay drops mid-upload | `TestChatAttachment_PartialUploadWritesNothing` holds for the Watchman chat (no row, no file); retry with the same upload id stores once | `TestChatAttachment_WatchmanChatUpload` (new, hub handlers) |
| turn | id already linked / discarded meanwhile | `BeginEmbedded` fails `ErrAttachmentMissing`, no owner row, draft kept | `TestEmbeddedTurn_AttachmentMissingWritesNothing` |
| turn | daemon/app restart after attach, before send | pending rows survive; the Mac tray is memory only, so after an app quit its rows are not shown; the next turn in the chat sweeps those older than 7 days with their files (S1) | `TestEmbeddedTurn_LinksPendingAttachments` (linking by id survives a restart), `TestEmbeddedTurn_SweepsStalePendingFiles` |
| sweep | crash after the commit, before the file removal | the rows are gone, the file stays on disk until the chat is deleted (`RemoveConversationFiles`) | `TestEmbeddedTurn_SweepsStalePendingFiles` (file kept while another row shares its path) |
| phone turn | hub refuses `attachment_missing` | text back, all pills dropped, "attach them again" line | `TuneChatClientAttachTests.testMissingFilesDropPillsKeepText` |
| phone turn | hub refuses otherwise or the tower is gone | text back, pills kept | `TuneChatClientAttachTests.testRefusedTurnKeepsDraftAndPills` |
| turn | `ai query` killed after `BeginEmbedded` | the owner row and its links committed together; the reply ends `interrupted` as today; Retry re-reads the files by message id | `TestQueryPersist_RetryReReadsAttachments` |
| claude | content blocks exceed the encoded cap | `BuildContentBlocks` refuses before the CLI starts; turn ends with the main chat's error text | `TestAIQuery_ClaudeAttachmentBlocksAndArgv` |
| turn | a file the provider cannot take (a PDF for codex) | `precheckQueryFiles` reads the pending rows read-only and checks them with `planTurnFiles` (the rule `handTurnFiles` applies) before `beginQueryPersist`: error event `attachment_unsupported`, nothing written, the file still pending; the hub's `tune_turn` answers refused `attachment_unsupported` (pills kept) | `TestAIQuery_UnsupportedFileRefusedBeforeTheTurn`, `TestTuneTurn_UnsupportedFileIsRefused`, `TestTuneRunner_StartReadByEventsNotExitStatus` |
| chat delete / goal cleared | a file saved while its chat was deleted, or a goal chat cleared with its target (`watchmangoal.ClearTx` cannot reach the files root) | the next Watchman turn, after its commit, removes every `conversations/<id>` folder with no chat row (numeric names up to the id sequence; never a link) | `TestEmbeddedTurn_RemovesGoneChatsFolders` |
| save vs sweep | a save shares a pending file's path (sha256 dedup) while a turn's sweep deletes that file's last row | first commit under the write lock wins: the save's insert re-checks a row still points at the path, and writes a file of its own when none does | `TestSaveAttachment_SweptSharedFileGetsAFreshOne` |
| knowledge | a Watchman chat image would become a `media_items` row | migration 00233: `chat_attachments_media` skips a `watchman_goal` chat | `TestMigration00233_WatchmanChatImagesAreNotMedia` |

## Writers of the same data and races

- `chat_attachments` rows of a Watchman chat: the chat engine (`attach`, `attach_discard`, Mac and hub), `ai query`'s
  `BeginEmbedded` (links `message_id`), chat delete (cascade + `RemoveConversationFiles`). Race discard vs turn: both
  are guarded by `message_id IS NULL` in one transaction each under `BEGIN IMMEDIATE`; whoever commits first wins —
  discard first → the turn fails `ErrAttachmentMissing` (draft kept); turn first → discard finds no pending row and is a
  no-op (the file is now the message's).
- The sweep (S1) is a fourth writer of pending rows: it and a discard both delete only `message_id IS NULL` rows under
  `BEGIN IMMEDIATE`; first commit wins, the loser finds no row (discard answers not found, the composer drops the
  chip). A turn never sweeps the ids it binds. A live draft on another device (a Mac tray or a phone draft holding a
  file attached more than 7 days ago) can lose a row to a turn sent elsewhere: its next send is refused
  `attachment_missing` with nothing written; the composer keeps the text, drops every pill of that draft and shows
  "Attached files expired — attach them again" (the refusal does not name ids; dropping all pills is the simple
  rule, and only files older than 7 days can be missing). The same rule on the Mac and the phone (P1). Tests:
  `EmbeddedChatEngineAttachmentTests.testMissingFilesDropPillsKeepText`,
  `TuneChatClientAttachTests.testMissingFilesDropPillsKeepText`; any other refusal keeps the pills
  (`TuneChatClientAttachTests.testRefusedTurnKeepsDraftAndPills`).
- Owner message rows of the chat: `BeginEmbedded` only (turn lock from `ai query --compose watchman_goal`). Unchanged.

## Guard tests touched

| Guard | Fails? | Fate |
|---|---|---|
| `TestConversationOps_MainChatsOnly` (chatstore) | no — `meeting` stays refused | unchanged |
| `TestEmbeddedTurn_MainChatIsRefusedAndWritesNothing` | no | unchanged |
| `TestChat04_*` (CHAT-04, chat/codex/cmd) | no — only ids on argv | add `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly` |
| `TestChatAttachment_*` (hub handlers) | no — main chat paths unchanged | unchanged, Watchman case added |
| `TuneArgv` tests (`tune_runner_test.go`, `cmd/hub_tune_test.go`) | no — no ids → argv byte-identical | one case with ids added |
| Desktop `testBuildArgs*` (AGENT-04) | no — attachment flags only when ids exist | unchanged |
| Main chat composer (CHAT-01): `ChatComposerModelPickerTests.testHostGoneMidSendKeepsDraftQuotesAndChips`, `ChatComposerQueueTests`, `ChatSendTests`, `ChatConversationModelTests`, `ChatMacShellModelTests`, `ChatComposerFieldAttachmentTests` | no — the tray move keeps `ChatComposerModel`'s API (`attachments`, `attach`, `removeAttachment`, `attachUnreachableLine`) as forwarding members | unchanged; all run after M1 as the main chat's regression check (`make test-swift FILTER='ChatComposer|ChatSend|ChatConversationModel|ChatMacShell'` and the ChatUI package's tests) |
| claude argv tests (`internal/ai`: `TestQuery_StreamJSON*`, builtin-tools args) | no — argv changes only when blocks exist | `TestQuery_UserBlocksGoAsOneStreamJSONLine` added, gated case `TestQuery_UserBlocksGatedRunKeepsOneInputFormat` |
| `TestLIVE01_ReaderList` (`internal/db/live01_test.go`) | yes — new chat readers and the `isConsoleTx` → `contextTypeTx` rename | entries added with reasons (`ConversationAttachable`, `contextTypeTx`, `newestOwnerAttachmentsTx`, `removeOrphanConversationDirs`), the stale key dropped; no assertion changed |

## Tasks → tests

1. G1 store + hub intake — `TestSaveAttachment_WatchmanGoalChat`, `TestChatAttachment_WatchmanChatUpload`.
2. G2 `--attachment` + `BeginEmbedded` linking — `TestEmbeddedTurn_LinksPendingAttachments`,
   `TestEmbeddedTurn_AttachmentMissingWritesNothing`, `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly`.
3. G3 provider handoff — `TestQuery_UserBlocksGoAsOneStreamJSONLine`, `TestQuery_UserBlocksGatedRunKeepsOneInputFormat`, `TestAIQuery_ClaudeAttachmentBlocksAndArgv`,
   `TestAIQuery_CodexAttachmentImages`, `TestQueryPersist_RetryReReadsAttachments`; refusal before the turn —
   `TestAIQuery_UnsupportedFileRefusedBeforeTheTurn`, `TestTuneTurn_UnsupportedFileIsRefused`.
3a. S1 sweep — `TestEmbeddedTurn_SweepsStalePendingFiles`, `TestEmbeddedTurn_RemovesGoneChatsFolders`,
   `TestSaveAttachment_SweptSharedFileGetsAFreshOne`; images not knowledge — `TestMigration00233_WatchmanChatImagesAreNotMedia`.
4. M1 Mac tray + composer — `ChatAttachmentTrayTests`, `EmbeddedChatEngineAttachmentTests` (send carries ids, tray
   clears only on `started`; a surface without `attachments` has no paperclip), the main chat composer guards above
   unchanged and green, desktop shot of the paperclip.
5. P1 phone + hub turn — `TuneArgv` ids case, `TuneChatClientAttachTests` (upload, ids on the turn,
   `testMissingFilesDropPillsKeepText`, `testRefusedTurnKeepsDraftAndPills`), a view test that the Inbox Tune pane has no paperclip
   (`TuneChatPaneTests.testInboxTuneTakesNoFiles`), Kit `TuneTurnParams` round-trip.
6. Docs — `docs/features/watchman.md` (attachments), guide page for the Watchman chat, inventory history note.

## Other gaps with the main chat

Compared against the main chat on each platform (Mac `ChatConversationView`/`ChatComposerView` with routing; phone
`ChatConversationView`). Small = the main chat's existing code is reused with a few lines of wiring and no new path;
big = a new path in Go or the engine, or a product decision.

| Gap | Size | Where |
|---|---|---|
| Paperclip, drag & drop, paste of an image or file (Mac) | small | this PR, M1 |
| Picker, camera, paste (phone) | small | this PR, P1 |
| PDFs and text files, not only images | small | this PR, G3 (claude takes PDFs; codex inlines text and refuses PDFs, as the main chat) |
| Chip remove / retry of a failed upload, limits and refusal lines | small | this PR, M1/P1 (the main chat's tray and pills) |
| Voice | none | the Mac pane already has dictation (`dictationTargetID`); the phone's main chat has no voice either |
| Quote-reply from a reply in the feed | big | comment on #3001: the embedded feed has no selection tracker and `ai query --compose` takes no quotes |
| Model / provider picker per turn | big | comment on #3001: the Watchman chat runs on the configured provider by design; a picker is a product decision |
| Edit or branch a sent message | big | comment on #3001: embedded chats have no branches; that is the engine's main-chat model |
| Files in the project console chat (`orchestrator`) | big | comment on #3001: D3; #2731 owns the console's turn path |
