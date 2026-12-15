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
| 4 | No voice input on the iPhone in a Watchman chat — dropped (D7): the keyboard's dictation covers it | The phone has no app mic at all (`voice-dictation.md:13`: "the phone sets none"); only the keyboard's own mic |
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
- D7 — No voice button of our own on the iPhone: the ChatUI composer is a SwiftUI `TextField`, so the iOS keyboard's
  dictation already works in every phone chat, the Watchman ones included. Source: conversation (the owner, 2026-12-14:
  «нахуя этот микрофон? … Есть же диктовка на айфонах?»), overriding ask #2567's «во всех чатах телефона»; mockup ask
  #2572 withdrawn.
- D11 — The model pill of a Watchman chat offers Auto and the runtimes that run the tool child — today Claude and
  Codex — and nothing else; the three tool gates (D-M4) read the chat's pick instead of the configured provider, with
  their rules unchanged. Source: ask #2574 («Только Claude и Codex + Auto»). The filter is the `providers.RunsChild`
  capability, never a provider name (LLMTRANSPORT-01), so a future runtime with tools shows up by itself.
- D8 — Files of a deleted Watchman chat (goal cleared, target deleted, workbench deleted, console cleared) are removed
  at once; the import cycle that kept `watchmangoal` from calling `chatstore` is broken. Source: #436's brief (scope 5).
- D9 — The rules of the Watchman chats' tools and approval (narrow surfaces, trust, AGENT-04) are untouched: session
  #438 / target #2986 owns them. Source: #436's brief. The only change near them is the input of three tool gates
  (D-M4: the chat's picked provider instead of the configured one); #438 confirmed it touches none of those lines
  (message from #438, 2026-12-14). The pick is limited to tool runtimes (D11, ask #2574).
- D9b — A turn reads the chat's history once, at its start; a branch switch during a running turn does not change
  that turn (same as the work chat): its history is the path read at its compose, and its start is refused if the leaf left that path (D3b).
  Source: conversation (parity, D5).
- D9c — A message of files only is replayed to later turns as `[files: a.png, notes.pdf]` (B5): the file names go
  into the model's prompt. My call: without it a later turn does not know the owner sent anything; the model already
  got the files themselves in that turn.
- D10b — On the phone, a console that has never had a message takes text only in its first message, and shows no
  model pill: the hub creates the console chat with that first message, so there is no chat to hang files or a pick
  on before it. My call: creating an empty chat on the first tap of the paperclip would leave empty consoles behind.
  From the second message on the console is like the goal chat. The Mac creates the chat itself, so it has no limit.
- D12 — Retry leaves the Watchman notes written after a failed reply on the hidden branch (D1b): they are not replayed
  into the rerun and are not copied. Source: ask #2589.
- D13 — The Watchman project console (the Watchman tab's console chat, the phone segment, Now, `orchestrator.*`
  commands) is removed by session #488 / target #3058; this work keeps no console-only feature alive. Console code
  already merged here stays until that removal, which wins any modify/delete conflict. The goal chat
  (`watchman_goal`) and `internal/orchestrator` stay. Source: ask #2622.
- D14 — The model pill offers Claude, Codex and Auto. A NULL provider follows the global provider setting; a provider
  that managed preferences (MDM) do not offer is shown as Auto and the stored columns are left alone (POLICY-03). Source: ask #2574.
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

**A2. Migration 00235.** `chat_attachments_media` skips rows of both Watchman chats: the `NOT EXISTS` clause becomes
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

**D2b. Migration 00236.** Chains the existing rows of every `watchman_goal` and `orchestrator` chat in id order
(00076's `UPDATE … SET parent_id = (SELECT MAX(p.id) … p.id < id)`, limited to those chats and to rows with a NULL
parent) and sets each chat's leaf to its highest id. A flat chat so reads the same after the migration as before. Data
only, in goose's transaction; Down sets those parents and leaves back to NULL. No schema change, so no `schema.sql`
diff; the golden snapshot is unchanged.

**D3b. The replays walk the turn's own branch.** `watchmangoal.chatHistory` and `orchestrator.history` read
the path root → a start row (`db.ChatPathFrom`) instead of `ORDER BY created_at`. The compose runs before the turn
writes any row, so the start row is chosen there: a new turn walks from the conversation's leaf; a Retry walks from
the owner message it reruns (`chatstore.RetryOwner`, the cmd passes it as `from`), so the failed or partial answer it
reruns is not in its prompt. `Compose` answers the row it walked from (the anchor), and the start
(`chatstore.WithTreeAnchor`, checked in `beginEmbedded` under the write lock) refuses the turn and writes nothing when
the leaf is then neither the anchor nor a row under it — a select or a clear committed between the compose and the
start. The refusal is `branch_moved` (`chat.ReasonBranchMoved`), mapped in `composeNotFound` like `stale_retry`; a
Watchman note written under the leaf meanwhile does not refuse. Their other filters stay (the current turn's rows,
Watchman notes out of the goal replay, console owner rows only when `orchestrator_turns` names them).
Every reader of a Watchman chat — both replays, the anchor check (`db.ChatLeafUnderTx`) and `ActiveChatPath` — goes
through one rule, `db.ChatPathTx`, the same one `LinkChatRowTx` writes: the base is the leaf, or the newest linked
row when the leaf's row is gone; rows with no parent newer than the base and every linked row (an older binary
appended them) are the unlinked tail and count as chained under the base in id order, so the effective leaf is the
tail's newest row. A dangling leaf thus replays a tail's question with its answer, a new send's prompt holds the tail
the link then puts above it, and a Retry of a tail answer is on the branch (`TestQueryCompose_WatchmanLegacyTail`,
`TestChatPathTx_DanglingLeaf`, `TestLinkChatRowTx_ChainsRowsAnOlderBinaryLeftUnlinked`). When the walked row sits
in the tail, the anchor (`db.ChatAnchor`) also carries the base the compose walked and the tail's first row: the start
refuses when that first row now hangs under another base — a branch picked meanwhile re-hangs an unchained tail
under it, though the tail still holds the anchor (`TestQueryCompose_WatchmanLegacyTail` "another branch picked",
`TestChatLeafUnderTx_TailBase`). The 14-day console sweep re-roots the survivors of a deleted row, and those roots
are roots on purpose, not a tail: in its write transaction it first chains any unlinked tail of each chat it touches
(the leaf moves to the tail's end, as a link would), then sets `chat_conversations.tail_floor` (00238) to the chat's
newest id; a row with no parent at or below the floor is never a tail
(`TestOrchestratorRetention_SiblingRootsAreNotATail`, `TestOrchestratorRetention_ChainsAnOlderBinarysTailFirst`).
When the sweep deleted the chat's leaf (or the leaf is NULL), the same write moves it to the chat's newest surviving
row, so the path, the replay and the next link go on from there rather than from nothing; a leaf that survives is left
alone (`TestOrchestratorRetention_DeletedLeafMovesToTheNewestSurvivor`). An anchor whose tail had no base (an older
binary left the whole chat unlinked) still holds when a note chained the tail meanwhile: its first row is then the
root of the active path (`TestChatLeafUnderTx_UnlinkedChatChainedByANote`, `TestQueryCompose_WatchmanLegacyTail`
"a note chains an unlinked chat"). An older binary's own sweep sets no floor, so its re-rooted siblings read as a
tail, and the next link or sweep chains them under the base: the gap is permanent for such siblings (they become one
chain, not siblings), not closed by a later binary.
`ActiveChatPath` reads the path's bounds and its rows in one read-only transaction.

**D4b. Two more turn forms of `ai query --persist --compose`.**

- `--edit <owner message id>` with the new text on stdin (`owner_text`, may be empty when the edited message has
  files): a new owner row as a sibling of that message, its files sent again, then the reply. The new owner row gets
  `chat_attachments` rows of its own naming the same stored files (path, sha256; the originals stay linked to the
  edited message), so its replay, a Retry with no text and a regenerate of its reply send them too. The edit's own send
  keeps the precheck's order (the edited message's files, then the new ones in request order); a later replay reads
  the rows by id, so the new files come first there; a file is removed
  only when no row names its path (`sweepStalePendingTx`, the console Clear count every row). Console: a new `orchestrator_turns` row for the new
  owner with this turn's access (`orchestratorTurnAccess()`), as a send.
- `--regenerate <reply id>` with no `owner_text`: a new reply as a sibling of that reply, under the replaced reply's own
  parent (its owner; in a chat an older binary wrote, the first reply a Retry's reply was chained under by 00236); the
  owner's files are sent again (goal: `messageAttachmentsTx(owner)`, generalising `newestOwnerAttachmentsTx`); console:
  `copyRetriedTurnTx` keyed by that reply, as Retry.
- Both refuse, writing nothing (`stale_retry`, the Retry's existing reason and text pattern): the message is not on
  the chat's active path, has the wrong role, or is a Watchman note (`client_key` under `db.WatchmanChatKeyPrefix`).
  `--edit`, `--regenerate` and `--expect-reply` are mutually exclusive; each needs `--persist` and `--compose`.
  Retry (`--expect-reply`) keeps its rule (the newest reply only); its new reply now hangs under the same owner too.
- Built as `chatstore.TurnForm{EditOf, RegenerateOf}` (`WithTurnForm`). One check, `formTargetTx`, runs twice: at the
  compose (`chatstore.FormStart`, read-only) and again in the start's write transaction, both over `db.ChatPathTx`
  (the one path rule). The compose replays from the edited message's parent (`db.ChatPathNone` for an edit of the
  first message: no history, the new owner row is a root) or from the replaced reply's owner, so the replaced
  message is never in the prompt. Its anchor is the edited or replaced message's own, so a select that takes that
  message off the branch between the compose and the start is `branch_moved` (D3b's rule), nothing written. A console
  regenerate also needs the replaced reply's turn key to name the owner above it (else `stale_retry`). The start also
  gets the row the compose replayed from (`WithTurnForm(form, from)`) and refuses with `branch_moved` when its own
  `formTargetTx` answers another one: retention (`DeleteOrchestratorHistoryBefore`) that deleted the edited message's
  parent meanwhile re-roots it, and the edit would land as a root whose prompt held the deleted history. An edit
  that drops its text of a message with no files, with no new files, is `ErrEditEmpty`, refused at the compose
  (`FormStart`) with its own sentence ("An edit needs text or a file to send."), nothing written; the start checks
  it again. The file precheck (`precheckQueryFiles`) checks the edited message's files with the new `--attachment`
  ones against the provider before anything is written (`attachment_unsupported`); a chat deleted between that read
  and the check is `not_found`, as the start would answer. Known gap: an older ancestor swept by console retention
  between compose and start is not detected (only the edited message's parent is compared); moot once the console
  goes (ask #2622).
- The goal chat's Retry owner is the owner the newest reply answers (the nearest owner row above it on its path; 0
  when none is above it, so the Retry's reply hangs under the leaf), not the newest owner row, so a Retry of a regenerated reply stays under its own owner when another branch holds a
  newer owner row. Writers of the same rows: another device's send, edit, regenerate or Retry (the conversation's
  compose lock serialises `ai query` children; the start's write transaction decides), a branch select (the leaf;
  the anchor check decides: the select that commits first wins, the later turn is refused), console retention (it
  deletes and re-roots rows; the start's from check decides: retention that commits first refuses the turn, a turn
  that commits first is newer than the cutoff), a clear or delete (the conversation is gone, `ErrConversationGone`).

**D5b. Branch select.** `chatstore.SelectEmbeddedBranch(ctx, conv, messageID)`: a Watchman chat only (others
`ErrNotFound`, as `SelectBranch` answers for them today) moves the leaf to `newestLeaf(messageID)` in one write
transaction. It works mid-turn, as the work chat's (`TestChatstore_BranchSelectMidTurn`): a turn's owner and reply rows
are linked before the model runs (D1b), so a running reply keeps streaming into its row on the branch it was started
on and is there when the owner switches back; the next turn hangs under the leaf it reads at its start. Two callers, one
function: tower command `chat.select_branch` (Mac; `refuseMainChatTx` like `chat.set_model`) and hub action
`tune_branch_select {conversation_id, message_id}` (phone).

**D6b. Feeds carry siblings.** Each row on the active path carries the main feed's `FeedSiblings` (`index`, `count`,
`ids` when more than one):

- Go: `tuneWindowTx` (`chatengine/tune_feed.go:89`) windows the active path instead of the newest ids and fills
  siblings with `chatBranchTx` instead of the hard-coded 1/1; `orchestrator.Feed` filters its messages to the active
  path and gives each `MessageEntry` `Siblings` (`json:"siblings,omitempty"`). A new tower tells the phone it can
  branch with an explicit flag: the `tune_feed` record carries `"branches": true` (`TuneFeedPayload.Branches`,
  omitempty) only for a `watchman_goal` chat (`TestTuneFeed_BranchesOnlyOnTheWatchmanChat`). Sibling presence cannot
  be the signal: released towers (v0.29.12 and later) already send `siblings {1,1}` on every Watchman row. Without
  the flag the phone shows no Edit, Regenerate or switcher (an old tower would ignore `mode` and run an edit as a new
  message). The console part is dropped by ask #2622.
- Phone window limit: the record carries the newest 60 messages of the active path (`more` says there are older
  ones) and the phone does not page. A fork or an edit of a message beyond the window cannot be made from the phone;
  the owner does it on the Mac.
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

Resend after a failure or a restart: an edit and a regenerate travel through the phone's outbox with their own key,
as a send does. The hub turns it into the turn id (`tune-<key>`, `tune.go:402`); the new rows carry that turn id, and
`tuneTurnFound` already answers a resend of the key with the first turn (`already: true`) instead of starting
another. For a regenerate there is no new owner row, so `tuneTurnFound` looks the turn id up on the reply row
too. A resend so never makes a second sibling. On the Mac the engine runs the turn once per tap; a host that dies
after the commit leaves the sibling with a `partial` reply and Retry, as a send (see Failure modes).

### M. Model choice per chat (gap 3, rest; D6, D11)

Today a Watchman turn runs on the configured provider at the strong tier, with the Claude ↔ Codex fallback when it is
on (`toolRoutingEnabled`: no `--provider`, no `--model`). `chat.set_model` already stores `provider`/`model` on an
embedded chat (`chatstore/commands.go:360`), and nothing reads it for a compose turn.

**D-M1. Storage.** The chat's `chat_conversations.provider` / `model`. Auto = both NULL. `chat.set_model` accepts an
empty provider as Auto for a Watchman chat only (today it refuses it as unknown; code-question chats keep refusing it,
their pill has no Auto) and refuses a provider that does not run the tool child for a
Watchman chat (D11). One store function, `chatstore.SetEmbeddedModel(tx, conv, provider, model)`, behind both writers.

**D-M2. The turn reads it.** `ai query --compose` with no `--provider`/`--model` of its own reads the chat's pick in
its first read and applies it as those flags would (`applyProviderOverride`, `aiFlagModel`): a pinned turn, no
fallback, as the work chat's pinned pick. A provider only = that provider's strong tier. Auto = today's path, fallback
included. The reply row records the provider and model that ran (today: `cfg.AI.Provider`). A stored provider the
registry no longer offers (uninstalled, renamed) is ignored for that turn (Auto), the class logged; the pill shows
Auto. Mac and phone pass nothing: one reader, in Go.

*Amendment (Task 7, ask #2574):* a pinned provider whose CLI is not installed fails visibly on that turn instead of
falling back to Auto. There is no cheap installed check that does not name a provider (LLMTRANSPORT-01); the owner
switches the pill to Auto. A provider the registry or policy no longer offers still runs Auto, as above.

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
console composer (A7) gets the same pill, shown only once the record carries a `conversation_id` (as the paperclip):
before the first message there is no chat row to store a pick on, so the first turn runs Auto.

### F. Files of a deleted chat go at once (gap 5)

The cycle: `chatstore` → `internal/diagnostics` (only for `ErrorClass`, `commands.go:16,609`) → `internal/daemon` →
`internal/orchestrator` → `internal/watchmangoal`, so `watchmangoal` and `orchestrator` cannot import `chatstore`. The
fix needs no import from them: the deleters return the ids, the caller removes the folders.

- **F1. Goal cleared (undo of a first goal).** `watchmangoal.ClearTx` returns the deleted conversation ids (`DELETE …
  RETURNING id`). `orchestrator.ToolDeps` gains `ChatsGone func(ids []int64)`, filled in `cmd/orchestrator_tools.go`
  with `chatstore.RemoveConversationFiles`; `undoGoal` calls it after its transaction commits.
- **F2. Target deleted.** `cmd/targets.go` reads the target's goal conversation ids before `DeleteTarget` and calls
  `RemoveConversationFiles` after it (the trigger deletes the rows). The Desktop board deletes through this CLI
  (`WorkbenchCLI.deleteTarget`). The Targets tab's delete (`TargetsViewModel.deleteTarget`, a GRDB `DELETE`) moves to
  the same CLI command, so every target delete removes its chat files at once, wherever it is pressed.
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
| A2 migration | crash mid-migration | goose's transaction: old trigger stays | `TestMigration00235_ConsoleImagesNotMedia` (up and down) |
| A4 hub | phone sends ids in the by-context form | refused `tuneNoFilesMessage` before the chat is made | existing `TestOrchestratorTurn_FilesRefusedBeforeTheChat` (kept) |
| A4 | older tower, newer phone | the tower refuses files on a console chat with `tuneNoFilesMessage`; the phone shows it on the message, the files stay in the outbox row | `WatchmanChatClientAttachTests.testOldTowerRefusalShowsOnTheMessage` |
| A7 phone | app killed after upload, before send | the files are pending on the tower; the composer is in-memory, so they are lost from the phone and swept after 7 days | `TestSweep_ConsolePendingOlderThanAWeek` |
| A7 | app killed after the outbox write | the resend carries the same ids and `client_key`; the tower answers the first turn | `WatchmanChatClientAttachTests.testResendCarriesTheSameFilesAndKey` |
| B2 `ai query` | empty prompt with no files | refused as today | `TestQueryInput_EmptyPromptNeedsFiles` |
| B3 hub | blank text, no files | refused as today | `TestTuneTurn_BlankTextNeedsFiles` |
| B5 replay | a file-only owner row | replayed as `[files: …]` | `TestChatHistory_FileOnlyRowNamesItsFiles` (goal, console) |
| C1 | send refused (host gone) | quotes and text stay in the composer | `EmbeddedChatEngineQuoteTests.testRefusedSendKeepsQuotes` |
| F1–F3 | folder removal fails | logged by class, delete stands, the next turn's orphan sweep removes it | no test makes removal fail. `TestTargetsDelete_RemovesGoalChatFiles`, `TestWorkbenchDelete_RemovesConsoleFiles` and `TestOrchestratorUndo_FirstGoalClearRemovesItsFiles` cover the removal that works |
| F4 | crash after commit, before the file removal | rows gone, files left in the live chat's folder with no row; they go with the folder when the chat goes (F3) — a known window of one crash, not swept earlier | `TestOrchestratorClear_RemovesSentFilesKeepsPending` |
| D4b edit/regenerate | the target message left the active path (another device switched branch, a newer edit) | `stale_retry`, nothing written, the composer keeps the edit text | `TestQueryCompose_EditOffThePathWritesNothing`, `…RegenerateOffThePathWritesNothing` |
| D4b | a select moves the edited message off the branch between the compose and the start | `branch_moved`, nothing written, the select stands | `TestQueryCompose_EditLeafMovedBeforeStart` |
| D4b | wrong role, a Watchman note, an unknown id, both forms, a form in a chat with no tree | `stale_retry` (ErrNotOnBranch) or refused as invalid; nothing written | `TestEmbeddedTurn_FormOffThePathWritesNothing`, `TestQueryCompose_EditRegenerateExpectReplyExclusive` |
| D4b | retention deletes the edited message's parent between the compose and the start | `branch_moved`, nothing written | `TestEmbeddedTurn_EditRefusedWhenRetentionMovedItsParent` |
| D4b | an edit resends a file the provider cannot take (a PDF under codex) | `attachment_unsupported` at the precheck, nothing written, the leaf stays | `TestQueryCompose_EditFilesPrecheckedBeforeTheTurn` |
| D4b | an edit adds a file to a message with files | sent in the precheck's order: the edited message's files, then the new ones | `TestEmbeddedTurn_EditSendsItsFilesInThePrecheckOrder` |
| D4b | the chat is deleted between the precheck's read of an edit's resent files and their check | `not_found`, nothing written | `TestPrecheckQueryFiles_EditOfADeletedChatIsNotFound` |
| D4b | a turn names one file twice (`--attachment` repeated) | sent once and bound once; a replay reads back the sent set | `TestEmbeddedTurn_RepeatedAttachmentIsSentOnce` |
| D4b | the precheck's chat recheck cannot read the database | its error is returned, no refusal | `TestPrecheckQueryFiles_FailedChatLookupIsAnError` |
| D4b | console retention sweeps an older ancestor (not the edited message's parent) between compose and start | not detected; moot once the console goes (ask #2622) | — |
| D4b | an edit blanks the text of a message with no files | refused at the compose ("An edit needs text or a file to send."), nothing written | `TestQueryCompose_EditWithNothingToSendWritesNothing`, `TestEmbeddedTurn_FormOffThePathWritesNothing` |
| D4b | a file-only edit fails, then Retry with no text | the Retry resends the edit's files (rows of its own) | `TestEmbeddedTurn_FileOnlyEditKeepsItsFiles` |
| D4b | a regenerate of a Retry reply in a chat an older binary wrote (chained under the first reply) | a sibling of the replaced reply | `TestEmbeddedTurn_RegenerateOfALegacyRetryIsItsSibling` |
| D4b | a regenerate of a reply on the active path that is not the newest | a sibling under that reply's own owner | `TestQueryCompose_WatchmanGoalRegenerateOfAnOlderBranch` |
| D4b | the provider fails part-way | the edit's rows stay linked, the reply ends `error` with Retry | `TestQueryCompose_EditKeepsItsRowsWhenTheProviderFails` |
| D4b | host dies after commit | the new owner/reply rows and the leaf stay; the reply is `partial` with Retry, as a send | `TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf` (rows before spawn) |
| D8b phone edit/regenerate | the phone resends the same action after a lost answer or an app restart | the hub answers the first turn (`already: true`), no second sibling | `TestTuneTurn_EditResendIsOneTurn`, `TestTuneTurn_RegenerateResendIsOneTurn` |
| D2b migration | crash mid-migration | goose's transaction: chats stay flat, the next start runs it again | `TestMigration00236_ChainsWatchmanChats` (up, down, a flat chat reads the same) |
| D3b replay | a branch select or a clear commits between the turn's compose and its start | the start sees the leaf off the anchor, refuses with `branch_moved` and writes nothing; the owner sends again | `TestQueryCompose_WatchmanLeafMovedBeforeStart`, `TestQueryCompose_ConsoleLeafMovedBeforeStart`, `TestEmbeddedTurn_RefusesALeafOffTheComposedBranch` |
| D3b Retry | a Retry of a failed or partial answer | the prompt walks from the rerun owner, so that answer is not replayed | `TestQueryCompose_WatchmanGoalRetryLeavesTheRerunAnswerOut`, `TestCompose_RetryWalksFromTheRerunOwner` (goal, console) |
| D5b branch select | a turn is running | the leaf moves; the running reply keeps writing into its own row on the old branch | `TestSelectEmbeddedBranch_MidTurnKeepsTheRunningReply` |
| D6b | old tower, new phone | no `branches` flag in the `tune_feed` record (old towers send `siblings {1,1}` too) → no Edit, Regenerate, switcher; no `models` → no pill | `InboxTuneSessionBranchTests.testOldTowerFeedHidesBranchControls`, `…testOldTowerFeedHasNoPill` |
| D-M2 | stored provider no longer offered | that turn runs Auto, class logged; pill shows Auto | `TestQueryCompose_UnknownStoredProviderRunsAuto` |
| D-M2 | the pinned provider fails (not signed in, quota) | the turn fails like a pinned work-chat turn, error on the reply with Retry; no silent fallback | `TestQueryCompose_PinnedPickHasNoFallback` |
| D-M5 | hub stores the pick, then the spawn fails | the pick stays (it is the owner's choice), the turn shows its error | `TestTuneTurn_RoutingStoredBeforeSpawn` |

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
  `tune_branch_select`), `orchestrator.clear`, migration 00236. All link in the insert's own transaction under the
  write lock, so each reads the leaf and moves it atomically; the order of the commits decides. A note or a turn's rows
  committed just before a branch select end up on the branch the select leaves (visible by switching back) — accepted,
  as in the work chat, nothing is lost. Mac vs phone select at the same moment: the second commit wins (last writer).
  A select during a running turn: the turn's reply stays on its branch (D5b), and its prompt was built before
  it started (D9b); a select landing between the turn's compose and its start refuses the turn (`branch_moved`, D3b),
  so it never hangs its rows off a branch its prompt did not read.
- **A chat's model pick:** Mac `chat.set_model`, hub `tune_turn` `routing`. Last write wins; a turn reads the pick once,
  at its start, so a pick made mid-turn applies to the next turn on both devices.

## Guard tests touched

| Guard | Falls? | How |
|---|---|---|
| CHAT-04 `TestChat04_TuneArgvCarriesAttachmentIdsOnly`, `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly`, `TestChat04_TuneTurnArgvCarriesNoContent`, `TestChat04_ClaudeSendsRealAttachmentAsContentBlock` | no | ids stay on argv; a console case is added beside the goal case |
| CHAT-01 `TestEmbeddedTurn_MainChatIsRefusedAndWritesNothing`, `TestQueryPersist_MainChatIsRefusedAndWritesNothing`, `TestQueryCompose_SecondTurnInOneConversationIsBusy`, `TestQueryCompose_StaleRetryWritesNothing`, `TestChatstore_MatchesSwiftFixture`, `TestChat01_RegenerateAndEditRowsBeforeTheTurnIsSent` | no | untouched paths |
| `testHostGoneMidSendKeepsDraftQuotesAndChips` | no | main chat; C1 mirrors it for the engine |
| AGENT-04 `testBuildArgsWithoutToolModeNeverEmitsToolsFlag`, `testBuildArgsEmitsChatToolModeFlags`, `TestAgent04_Orchestrator*` | no | no tool change (D9) |
| LIVE01 `internal/db/live01_test.go` | list grows, no assertion changes | the tree (`db/chat_tree.go`), the form and select readers and the feed readers join `displayOnlyReadersAt` with reasons: ids, roles and existence probes, no text, except `tuneFormPrecheck`, which reads a regenerated reply's owner text as that same chat's next prompt (allowlisted with that reason; feeds no lasting store) (listed in `docs/inventory/chat.md`) |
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
| `compose_cases.json` (goal and console compose) | no | 00236 makes old flat chats read the same; new cases add a branch |
| `InboxTuneSheetTests.testCopyAndArtifactsWork` (`:745`) | check in Task D8b | if it asserts "no edit" on a Watchman chat it is turned around (D5); on the inbox tune chat it stays |
| `SessionChatViewTests` (`:534`), `ChatUIMacRowTests` (`:42`) "no edit" | no | other chats |
| `TestChatSetModel_*` (none in Go today), Swift `CodeQuestionSurfaceTests` | no | set_model keeps its behaviour for code-question chats; Auto and the D11 refusal get new tests |
| LLMTRANSPORT-01 | no | D11 filters by the `RunsChild` capability, never by name |
| AGENT-04 `TestAgent04_*`, the Swift `decideTools` tests (`agent-actions.md:62`) | no | rules unchanged; their input becomes the effective provider, equal to the configured one when no pick is stored (every existing test) |
| Watchman/orchestrator daemon routing `watchman_twin_test.go:99`, `orchestrator_test.go:204` | no | daemon calls, not the chat |
| CHAT-05 `testChat05ComposerOnlyEditsItsBindingAndCallsClosures`, `MacComposerStyleScanTests` | no | phone code lives in the app; ChatUI only gains `public ChatBranchSwitcher` (Feed/, not Composer/) |

None is weakened; the four "by intent" changes follow D1–D3. They are what the brief asks to change, so no extra ask.

## Tasks → tests

Depends on: A1 → A3, A4, A6; A2 alone; B1–B5 alone; C alone; F alone; D1b–D3b → D4b → D5b–D6b → D7b, D8b; D-M1–M2 →
D-M3–M5. Lanes: Go (A1–A4, A6, B2, B3, B5, F, D1b–D6b, D-M1, D-M2, D-M4 Go part), Mac (A5, B1, C1, C2, D7b,
D-M3, D-M4 Swift part), phone (A7, B4, C3, D8b, D-M5) after the Go lane merges.

| Task | Promise | Tests |
|---|---|---|
| A1 store | console binds files, Retry resends, sweep | `TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow`, `…ConsoleForeignFileWritesNothing`, `…ConsoleRetryResendsTheFiles`, `…ConsoleFailedStartLeavesFilesPending`, `TestSweep_ConsolePendingOlderThanAWeek`, `TestConversationOps_MainChatsOnly` (updated) |
| A2 migration 00235 | console images not media | `TestMigration00235_ConsoleImagesNotMedia`, `TestSchemaGolden`, `TestDesktopTestSchema` |
| A3 `ai query` | `--attachment` with `--compose orchestrator` | `TestAIQuery_ConsoleAttachmentBlocksAndArgv`, `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly` (console case) |
| A4 hub | console by conversation id takes files | `TestTuneTurn_ConsoleByConversationTakesFiles`, `TestChat04_TuneArgvCarriesAttachmentIdsOnly` (console case) |
| A5 Mac | paperclip, feed chips | `OrchestratorChatSurfaceTests.testTakesFiles`, `OrchestratorFeedQueriesTests.testMessageCarriesItsFiles` |
| A6 Go feed + Kit | record carries files | `TestFeed_MessageCarriesItsFiles`, `TestOrchestratorRecord_Attachments`, Kit `OrchestratorRecordTests.testDecodesAttachmentsAndTheirAbsence` |
| A7 phone | ChatUI composer, upload, send by id, outbox | `WatchmanChatClientAttachTests` (send form, resend, old tower), `WatchmanSegmentStateTests.testComposerTakesFilesOnceTheChatExists` |
| B1–B4 | file-only send | `EmbeddedChatEngineAttachmentTests.testFilesWithoutTextAreSent`, `TestQueryInput_EmptyPromptNeedsFiles`, `TestAIQuery_FilesOnlyTurnClaudeAndCodex`, `TestTuneTurn_BlankTextNeedsFiles`, `TuneChatClientAttachTests.testWatchmanFilesWithoutTextAreSent` |
| B5 replay | file-only rows named | `TestChatHistory_FileOnlyRowNamesItsFiles` (goal, console) |
| C1–C3 quotes | quote in both chats, both devices | `EmbeddedChatEngineQuoteTests` (compose, refused send keeps quotes, quotes-only send), `ProjectConsoleQuoteTests`, phone `WatchmanQuoteTests` |
| F1–F4 cleanup | files go at once | `TestOrchestratorUndo_FirstGoalClearRemovesItsFiles`, `TargetsViewModelDeleteTests.testDeleteGoesThroughTheCLI`, `TestTargetsDelete_RemovesGoalChatFiles`, `TestWorkbenchDelete_RemovesConsoleFiles`, `TestOrchestratorClear_RemovesSentFilesKeepsPending`, `TestGoalClear_ReturnsTheDeletedChats` |
| D1b–D3b tree | link rule, migration 00236, branch replays | `TestLinkChatRowTx_*`, `TestChatMessageInserts_AllLink` (scan), `TestMigration00236_ChainsWatchmanChats`, `TestChatPathFrom_*`, `TestCompose_RetryWalksFromTheRerunOwner`, `TestQueryCompose_WatchmanLeafMovedBeforeStart`, `TestQueryCompose_ConsoleLeafMovedBeforeStart`, `TestQueryCompose_WatchmanLegacyTail`, `TestChatPathTx_DanglingLeaf`, `TestOrchestratorRetention_ChainLongerThanTheTriggerDepth`, `TestChatHistory_WalksTheActiveBranch` (goal, console), `TestOrchestratorClear_ResetsTheLeaf` |
| D4b `ai query` forms | edit, regenerate, stale refusals, files resent | `TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf`, `…RegenerateIsASiblingReply`, `TestQueryCompose_EditOffThePathWritesNothing`, `…RegenerateOffThePathWritesNothing`, `…EditRegenerateExpectReplyExclusive`, `TestChat04_AIQueryEditArgvCarriesIdsOnly` |
| D5b–D6b select + feeds | one select function, siblings in both feeds | `TestSelectEmbeddedBranch_*`, `TestTuneFeed_SiblingsOnTheActivePath`, `TestFeed_MessagesOnTheActivePathWithSiblings`, `TestTuneBranchSelect_*` |
| D7b Mac | edit, regenerate, switcher in both chats | `EmbeddedChatEngineBranchTests`, `ProjectConsoleBranchTests`, `ChatBranchSwitcherTests` |
| D8b phone | modes over the hub, feed-gated controls | `TestTuneTurn_ModesMapToFlags`, `TestTuneTurn_EditResendIsOneTurn`, `TestTuneTurn_RegenerateResendIsOneTurn`, `TuneChatClientBranchTests`, `InboxTuneSessionBranchTests`, `WatchmanChatClientBranchTests` |
| D-M1–M4 model, Go + Mac | Auto/pinned per chat, read by compose, tool gates on the effective provider | `TestChatSetModel_AutoAndToolRuntimesOnly`, `TestQueryCompose_StoredPickPinsTheTurn`, `…UnknownStoredProviderRunsAuto`, `…PinnedPickHasNoFallback`, `WatchmanModelPillTests` (`pill.effectiveProvider`), `WatchmanChatToolsTests.testGoalChatAlwaysMountsChatTools`, `WatchmanModelPillTests` |
| D-M5 model, phone | feed carries routing + models, pick with the turn | `TestTuneFeed_CarriesRoutingAndModels`, `TestTuneTurn_RoutingStoredBeforeSpawn`, `TuneChatPaneRoutingTests` |
| Docs | `watchman.md`, `watchman-orchestrator.md`, `unified-chat.md`, `chat-redesign.md`, `iphone-chat.md`, `docs/guide` Watchman and phone pages, `docs/inventory/chat.md` (#3014 entry), `docs/features/README.md` summary | `go test ./docs/guide` |

## Not in scope

Tools and approval of the Watchman chats (D9, #438). The inbox tune chat (no files, no quotes). A file sent before the
console chat exists (A7: first message text-only).
