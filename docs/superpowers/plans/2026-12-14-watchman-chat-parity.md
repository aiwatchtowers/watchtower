# Watchman chats behave like the work chat, part 2 — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Both Watchman chats (goal and console) take files, send a message of files only, quote, edit, regenerate,
switch branches and pick a model like the work chat, on the Mac and the iPhone; files of a deleted Watchman chat go at
once.

**Architecture:** Every turn stays `ai query --persist --compose watchman_goal|orchestrator` (Mac `ChatQueryPersist`,
phone hub `tune_turn` → `TuneArgv`). The store learns the console's files, file-only turns, the work chat's tree
(`parent_id` + `active_leaf_message_id`) through one `db.LinkChatRowTx`, two more turn forms (`--edit`,
`--regenerate`), one branch select and a per-chat model pick read in Go. The Mac and the phone switch on the shared
ChatUI controls the work chat already has.

**Tech Stack:** Go 1.26 (`internal/chatstore`, `internal/db`, `cmd`, `internal/hub`, `internal/chatengine`,
`internal/orchestrator`, `internal/watchmangoal`), goose SQL migrations, SwiftUI (WatchtowerDesktop, WatchtowerChat
ChatUI, WatchtowerKit, WatchtowerMobile), GRDB.

**Spec:** `docs/superpowers/specs/2026-12-14-watchman-chat-parity-design.md` (approved, ask #2576). Section ids below
(A1, B5, D4b, D-M2, F3 …) are the spec's.

**Scope change (ask #2622, target #3058):** the owner removes the Watchman project console (tab, phone segment,
project chat, Now, the `orchestrator` compose and commands). Tasks 6, 7 and 10–14 drop their `orchestrator`
(console) parts and keep the `watchman_goal` parts. Console code that Tasks 1, 4, 5, 8 and 9 already landed stays
until #3058 deletes it; the shared tree (`db.LinkChatRowTx`, `ChatPathTx`, migrations 00236–00238) stays.

## Global Constraints

- CHAT-04: argv carries ids only (`--attachment <id>`, `--edit <id>`, `--regenerate <id>`), never content.
- LLMTRANSPORT-01: the model pill filter is the `providers.RunsChild` capability, never a provider name (D11).
- D9: no change to the Watchman tool/approval rules (#438 owns them); D-M4 only changes the gates' input.
- Only `watchman_goal` and `orchestrator` change; meeting, idea, track, Discuss and inbox tune chats keep every
  refusal. One list each: `takesFiles(contextType)` and `branches(contextType)` in `internal/chatstore`.
- Migrations: `00235_watchman_console_images_not_media.sql` (trigger), `00236_watchman_chat_tree.sql` (data), as the
  spec names them. If main takes either number before the task lands, the task stops and the controller reports it
  (renumbering touches test names and docs, so it is decided then, not here).
- Every write in one `BEGIN IMMEDIATE` transaction; no network or LLM call inside one.
- Guard tests from the spec's "Guard tests touched" table: only the five "by intent" ones change, as the spec says;
  none is weakened, none renamed.
- Inner loop only: `go test ./internal/<pkg>` / `go test ./cmd -run …`, `make test-swift FILTER=…`,
  `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=… MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'`;
  Swift lint `make lint-swift`; Go lint `make lint-diff`. After any `internal/tower/api` change: `make gen-interface`.
- Repo files in English; no live-install data (placeholders only).
- Board (owner's rule): sub-targets #3017–#3031 are Tasks 1–15 in order. The controller moves each to `in_progress`
  at dispatch, `in_review` when its review starts, `done` after the review passes with one done-summary comment.

## Review Focus

1. A Watchman chat created before migration 00236 (flat rows, NULL leaf) — it must read and replay exactly as before,
   and its first edit must hang under the right parent. Test: `TestMigration00236_ChainsWatchmanChats` asserts the
   flat chat's `ActiveChatPath` equals its id-ordered rows, and Task 5 adds
   `TestEmbeddedTurn_EditOnAMigratedChatIsASiblingOfTheOriginal`.
2. The Mac and the phone open the same chat; one edits while the other's feed still shows the old branch — the
   second device's Regenerate must refuse with `stale_retry`, not write a sibling on a hidden branch. Test in Task 5:
   `TestQueryCompose_RegenerateOffThePathWritesNothing`.
3. A file-only message whose files are all text (not images) on codex — codex gets no `--image`; the turn must still
   carry the files (as the main chat's codex path does) and not send an empty prompt. Test in Task 2:
   `TestAIQuery_FilesOnlyTurnClaudeAndCodex` includes a `.md` file on codex.
4. A pick of a provider that is later signed out — the turn must fail visibly with Retry, never fall back silently.
   Test in Task 7: `TestQueryCompose_PinnedPickHasNoFallback`.
5. Deleting a target from the Targets tab while its goal chat has a turn running — the CLI delete must not leave the
   chat folder half-removed under a still-writing turn. Test in Task 3: `TestTargetsDelete_RemovesGoalChatFiles`
   runs with a pending file and asserts the folder is gone and the delete stands when the removal fails;
   `TestTargetsDelete_MidTurnLeavesNoFolder` begins a goal turn, deletes the target, then finishes the turn and
   saves a file for it: the finish and the save fail with `ErrConversationGone`, no row and no folder come back.

## Lanes and dependencies

| Task | Lane | Depends on |
|---|---|---|
| 1 Console files (Go) | Go | none |
| 2 File-only send (Go) | Go | 1 |
| 3 Files of deleted chats (Go + Targets tab) | Go | 1 |
| 4 Tree: link rule, path walk, migration 00236, replays | Go | 2 |
| 5 `--edit` / `--regenerate` | Go | 4 |
| 6 Branch select, feeds with siblings, hub modes | Go | 5 |
| 7 Model pick (Go) | Go | 6 |
| 8 Mac console files + file-only send | Mac | none (Go behaviour behind fakes) |
| 9 Mac quotes | Mac | 8 |
| 10 Mac edit/regenerate/switcher | Mac | 9, 6 (generated `chat.select_branch`) |
| 11 Mac model pill + `decideTools` | Mac | 10, 7 |
| 12 Phone console composer, files, file-only, quotes | phone | 1–7, 8, #461 in main |
| 13 Phone branches | phone | 12, 6, 10 |
| 14 Phone model pill | phone | 13, 7 |
| 15 Docs | any | 1–14 |

The Go lane (1–7) and the Mac lane (8–11) run in parallel worktrees off `wt/3014-watchman-chat-parity`; the
controller merges each task back. The phone lane starts once the whole Go lane (1–7) and Task 8 are merged, as the
spec orders it. Before Task 12 the controller checks that session #461's change to
`WatchtowerMobile/Sources/Features/Inbox/TuneChatClient.swift` (target #3015) is in main and rebases the branch on it
(agreed with #461: it lands first); if it is not in main, the phone lane waits.

---

### Task 1: The console chat takes files (Go: A1–A4, A6 Go)

**Files:**
- Modify: `internal/chatstore/embedded.go` (`beginEmbedded`, `newestOwnerAttachmentsTx` → keyed by owner row),
  `internal/chatstore/attachments.go` (`attachableConversation`, `ConversationAttachable`)
- Create: `internal/db/migrations/00235_watchman_console_images_not_media.sql`; modify `internal/db/schema.sql`, the
  golden snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (via `-update`)
- Modify: `cmd/ai_query_persist.go:45` (drop the console refusal; wire `aiFlagAttachments` into the console branch if
  absent), `internal/hub/actions/handlers/tune.go:399` (second refusal uses `takesFiles`)
- Modify: `internal/orchestrator/feed.go` (`MessageEntry.Attachments`, read in `Feed`'s read transaction)
- Tests: `internal/chatstore/embedded_files_test.go`, `internal/chatstore/attachments_test.go`,
  `internal/db/migrations_test.go` (or the package's migration test file), `cmd/ai_query_files_test.go`,
  `internal/hub/actions/handlers/tune_test.go`, `internal/orchestrator/feed_test.go`

**Interfaces:**
- Produces: `func takesFiles(contextType string) bool` (`watchman_goal`, `orchestrator`);
  `BeginOrchestratorTurn(ctx, conv, ownerText, turnID, provider, access, retryReply, attachmentIDs []int64)`;
  `func ownerAttachmentsTx(tx *sql.Tx, ownerID int64) ([]chat.Attachment, error)` (replaces
  `newestOwnerAttachmentsTx`; the goal Retry passes the newest owner, the console Retry the retried reply's owner);
  `orchestrator.MessageFile{ID int64; Name, Mime string; Size int64}` and
  `MessageEntry.Attachments []MessageFile \`json:"attachments,omitempty"\``.

- [ ] **Step 1: Write the failing tests** — `TestEmbeddedTurn_ConsoleFilesBoundToTheOwnerRow` (ids bound to the
  owner row, `et.Attachments` has them), `TestEmbeddedTurn_ConsoleForeignFileWritesNothing` (id of another chat →
  `ErrAttachmentMissing`, zero new rows), `TestEmbeddedTurn_ConsoleRetryResendsTheFiles` (Retry of the reply →
  `et.Attachments` equals the retried owner's files), `TestEmbeddedTurn_ConsoleFailedStartLeavesFilesPending`,
  `TestSweep_ConsolePendingOlderThanAWeek`, `TestMigration00235_ConsoleImagesNotMedia` (up: a console image makes no
  `media_items` row; down: 00233's trigger back), `TestAIQuery_ConsoleAttachmentBlocksAndArgv`, a console case in
  `TestChat04_AIQueryAttachmentArgvCarriesIdsOnly` and `TestChat04_TuneArgvCarriesAttachmentIdsOnly`,
  `TestTuneTurn_ConsoleByConversationTakesFiles`, `TestFeed_MessageCarriesItsFiles`,
  `TestOrchestratorRecord_Attachments`. Update by intent (spec table): `TestConversationOps_MainChatsOnly` (console
  moves to the takes-files side), `TestEmbeddedTurn_AttachmentMissingWritesNothing` (console case → missing id,
  `ErrInvalid`), `TestAIQuery_AttachmentFlagNeedsAPersistedTurn` (drop the console case).
- [ ] **Step 2: Run** `go test ./internal/chatstore ./internal/db ./internal/orchestrator ./internal/hub/... && go test ./cmd -run 'AIQuery|Chat04'` — new tests FAIL.
- [ ] **Step 3: Implement** per spec A1–A4, A6. Migration 00235 recreates the trigger with
  `c.context_type IN ('watchman_goal','orchestrator')`; regenerate with
  `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- [ ] **Step 4: Run** the Step 2 command — PASS; `TestOrchestratorTurn_FilesRefusedBeforeTheChat` still passes.
- [ ] **Step 5: Commit** `feat(chat): the Watchman console chat takes files (#3014)`.

### Task 2: A message of files only (Go: B2, B3, B5)

**Files:**
- Modify: `cmd/ai.go:294,320` (`queryInput`), `internal/hub/actions/handlers/tune.go:367`,
  `internal/watchmangoal` (`chatHistory`), `internal/orchestrator` (`history`), `internal/chat/embedded_replay.go:71`
- Tests: `cmd/ai_query_files_test.go`, `internal/hub/actions/handlers/tune_test.go`, `internal/watchmangoal/*_test.go`,
  `internal/orchestrator/*_test.go`, compose cases (`compose_cases.json`: add a file-only case)

**Interfaces:**
- Consumes: Task 1's `takesFiles`, `ownerAttachmentsTx`.
- Produces: replay text `"[files: " + strings.Join(names, ", ") + "]"` for an owner row with empty text and files.

- [ ] **Step 1: Failing tests** — `TestQueryInput_EmptyPromptNeedsFiles` (empty + no `--attachment` → `a prompt is
  required`; empty + `--persist --attachment 7` → accepted), `TestAIQuery_FilesOnlyTurnClaudeAndCodex` (claude: user
  line has the file block and no empty text block; codex: `--image` for the PNG, the `.md` content joined by
  `TurnAttachments`, Review Focus 3), `TestTuneTurn_BlankTextNeedsFiles` (blank + no ids → refused as today; blank +
  ids → spawned), `TestChatHistory_FileOnlyRowNamesItsFiles` (goal and console: row replayed as
  `[files: a.png, notes.pdf]`).
- [ ] **Step 2: Run** `go test ./internal/watchmangoal ./internal/orchestrator ./internal/chat ./internal/hub/... && go test ./cmd -run 'QueryInput|AIQuery|Compose'` — FAIL.
- [ ] **Step 3: Implement** per spec B2, B3, B5 (`group_concat` of the row's attachment names, under the replay's
  existing fence).
- [ ] **Step 4: Run** Step 2 — PASS.
- [ ] **Step 5: Commit** `feat(chat): a Watchman message of files only (#3014)`.

### Task 3: Files of a deleted Watchman chat go at once (F1–F4, Targets tab)

**Files:**
- Modify: `internal/watchmangoal/goal.go:347` (`ClearTx` returns ids), its callers; `internal/orchestrator`
  (`ToolDeps.ChatsGone`, `undoGoal`; `CommandDeps.FilesGone`, `clear`); `cmd/orchestrator_tools.go`; `cmd/targets.go`
  (delete); `cmd/workbench.go:548`; `internal/chatstore` (exported `RemoveUnreferenced(paths []string)` wrapping
  `removeUnreferenced`)
- Modify: `WatchtowerDesktop/Sources/ViewModels/TargetsViewModel.swift:590` (delete through `WorkbenchCLI.deleteTarget`)
- Tests: `internal/watchmangoal/goal_test.go`, `internal/orchestrator/undo_test.go`, `internal/orchestrator/*clear*_test.go`,
  `cmd/targets_test.go`, `cmd/workbench*_test.go`, `WatchtowerDesktop/Tests/…/TargetsViewModelDeleteTests.swift`

**Interfaces:**
- Produces: `func ClearTx(ctx context.Context, tx *sql.Tx, targetID int64, revision int) (convs []int64, err error)`;
  `ToolDeps.ChatsGone func(ids []int64)`; `CommandDeps.FilesGone func(paths []string)`.

- [ ] **Step 1: Failing tests** — `TestGoalClear_ReturnsTheDeletedChats`,
  `TestOrchestratorUndo_FirstGoalClearRemovesItsFiles` (ChatsGone called with the goal chat id after commit),
  `TestTargetsDelete_RemovesGoalChatFiles` (folder gone; with a removal that fails the delete still stands and the
  class is logged — Review Focus 5), `TestTargetsDelete_MidTurnLeavesNoFolder` (Review Focus 5: a turn running
  across the delete recreates neither its rows nor the folder), `TestWorkbenchDelete_RemovesConsoleFiles`,
  `TestOrchestratorClear_RemovesSentFilesKeepsPending`, `TargetsViewModelDeleteTests.testDeleteGoesThroughTheCLI`
  (fake `WorkbenchCLI` gets `deleteTarget(id)`, no GRDB delete). Existing `TestGoalClear_*`,
  `TestOrchestratorUndo_FirstGoalCleared`, PROJ-02 keep their assertions.
- [ ] **Step 2: Run** `go test ./internal/watchmangoal ./internal/orchestrator ./internal/chatstore && go test ./cmd -run 'Targets|Workbench'` and `make test-swift FILTER=TargetsViewModelDeleteTests` — FAIL.
- [ ] **Step 3: Implement** per spec F1–F4; no new import into `watchmangoal`/`orchestrator` from `chatstore` (the
  callbacks are filled in `cmd`).
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `fix(watchman): files of a deleted Watchman chat go at once (#3014)`.

### Task 4: The tree — link rule, path walk, migration 00236, replays (D1b–D3b)

**Files:**
- Create: `internal/db/chat_tree.go` (`LinkChatRowTx`, `ChatPathFrom`); modify `internal/db/chat.go:179`
  (`ActiveChatPath` calls `ChatPathFrom`)
- Create: `internal/db/migrations/00236_watchman_chat_tree.sql`
- Modify every Watchman row writer: `internal/chatstore/embedded.go` (`beginEmbedded`), `internal/chatstore/commands.go:644`
  (`chat.message_append`), `internal/watchmanact/goal_reached.go:340` (`insertChatNote`), `internal/orchestrator`
  (`clear` resets the leaf), `internal/watchmangoal` (`chatHistory`), `internal/orchestrator` (`history`)
- Tests: `internal/db/chat_tree_test.go`, `internal/db/chat_migration_test.go`, `internal/chatstore/*_test.go`,
  `internal/watchmangoal/*_test.go`, `internal/orchestrator/*_test.go`, a repo scan test
  `internal/db/chat_inserts_scan_test.go`

**Interfaces:**
- Produces: `func LinkChatRowTx(tx *sql.Tx, conv, id int64, parent *int64) error` (no-op unless the chat's
  `context_type` is in `branches`; nil parent = current leaf; sets `parent_id`, moves the leaf to `id`);
  `func (db *DB) ChatPathFrom(conv, messageID int64) ([]ChatMessage, error)` (root → messageID);
  `func branches(contextType string) bool` (in `internal/db`, exported as `db.ChatBranches` for `chatstore`).
  `beginEmbedded` records the owner row id it linked on `EmbeddedTurn.OwnerID int64`; the replays take it.

- [ ] **Step 1: Failing tests** — `TestLinkChatRowTx_LinksUnderTheLeafAndMovesIt`, `TestLinkChatRowTx_NoOpOnOtherChats`,
  `TestChatPathFrom_RootToTheRow`, `TestChatMessageInserts_AllLink` (scans `*.go` outside `_test.go` for
  `INSERT INTO chat_messages`; each file must call `LinkChatRowTx`, allow-list `insertMessageTx`),
  `TestMigration00236_ChainsWatchmanChats` (up: parents chained by id, leaf = max id, a flat chat's `ActiveChatPath`
  equals its id order — Review Focus 1; other chats untouched; down: NULLs back), `TestChatHistory_WalksTheActiveBranch`
  and `TestCompose_RetryWalksFromTheRerunOwner` (goal and console), `TestQueryCompose_WatchmanLeafMovedBeforeStart`
  (move the leaf between compose and start: `branch_moved`, nothing written), `TestOrchestratorClear_ResetsTheLeaf`.
- [ ] **Step 2: Run** `go test ./internal/db ./internal/chatstore ./internal/watchmangoal ./internal/watchmanact ./internal/orchestrator` — FAIL.
- [ ] **Step 3: Implement** per spec D1b–D3b. 00236 is data only (00076's `MAX(p.id) … p.id < id` limited to the two
  context types and NULL parents); no schema diff.
- [ ] **Step 4: Run** Step 2 plus `go test ./cmd -run Compose` (compose cases read the same) — PASS.
- [ ] **Step 5: Commit** `feat(chat): Watchman chats are trees like the work chat (#3014)`.

### Task 5: `ai query --edit` / `--regenerate` (D4b)

**Files:**
- Modify: `cmd/ai.go` (flags), `cmd/ai_query_persist.go`; `internal/chatstore/embedded.go` (turn forms)
- Tests: `internal/chatstore/embedded_branch_test.go`, `cmd/ai_query_branch_test.go`, `cmd/chat04_*_test.go`

**Interfaces:**
- Consumes: Task 4 (`LinkChatRowTx`, `EmbeddedTurn.OwnerID`), Task 1 (`ownerAttachmentsTx`).
- Produces: `type TurnForm struct{ EditOf, RegenerateOf int64 }` passed to `beginEmbedded` (zero = send/Retry);
  flags `--edit <id>` (text on stdin, may be empty when the edited message has files), `--regenerate <id>`; refusal
  reason `stale_retry` with Retry's text pattern; `--edit`, `--regenerate`, `--expect-reply` mutually exclusive.

- [ ] **Step 1: Failing tests** — `TestEmbeddedTurn_EditLinksASiblingAndMovesTheLeaf` (new owner's parent = edited
  message's parent, files of the original resent, rows exist before the spawn),
  `TestEmbeddedTurn_RegenerateIsASiblingReply`, `TestEmbeddedTurn_EditOnAMigratedChatIsASiblingOfTheOriginal`
  (Review Focus 1), `TestQueryCompose_EditOffThePathWritesNothing`, `TestQueryCompose_RegenerateOffThePathWritesNothing`
  (Review Focus 2), `TestQueryCompose_EditRegenerateExpectReplyExclusive`, a Watchman-note target refused,
  `TestChat04_AIQueryEditArgvCarriesIdsOnly`; console: the edit records a new `orchestrator_turns` row.
- [ ] **Step 2: Run** `go test ./internal/chatstore && go test ./cmd -run 'Compose|Chat04|AIQuery'` — FAIL.
- [ ] **Step 3: Implement** per spec D4b.
- [ ] **Step 4: Run** Step 2 — PASS; `TestQueryCompose_StaleRetryWritesNothing` unchanged.
- [ ] **Step 5: Commit** `feat(chat): edit and regenerate in the Watchman chats (#3014)`.

### Task 6: Branch select, feeds with siblings, hub modes (D5b, D6b, D8b Go)

**Files:**
- Modify: `internal/chatstore` (`SelectEmbeddedBranch`; `chat.select_branch` registered in `commands.go` beside
  `chat.set_model`), `internal/tower/api` types → `make gen-interface`; `internal/chatengine/tune_feed.go:89`
  (`tuneWindowTx` walks the active path, siblings via `chatBranchTx`); `internal/orchestrator/feed.go`
  (active path, `MessageEntry.Siblings`); `internal/hub/actions/handlers/tune.go` (`mode`, `message_id`,
  `tune_branch_select`, `tuneTurnFound` matches the reply row by turn id), `internal/hub/actions/dispatcher.go:55`
  (`tune_branch_select` idempotent: it is a set, so not in `NonIdempotentKinds`), hub `tune_runner.go` (`TuneArgv`
  maps modes)
- Tests: `internal/chatstore/select_branch_test.go`, `internal/chatengine/tune_feed_test.go`,
  `internal/orchestrator/feed_test.go`, `internal/hub/actions/handlers/tune_test.go`

**Interfaces:**
- Produces: `func (s *Store) SelectEmbeddedBranch(ctx context.Context, conv, messageID int64) error`; tower command
  `chat.select_branch {conversation_id, message_id}`; hub `tune_turn` fields `mode` (`send|edit|regenerate`) and
  `message_id`; hub action `tune_branch_select {conversation_id, message_id}`; feed field
  `siblings {index, count, ids}` (`omitempty`) on tune feed rows and on `MessageEntry`.

- [ ] **Step 1: Failing tests** — `TestSelectEmbeddedBranch_MovesTheLeafToTheNewestUnder`,
  `TestSelectEmbeddedBranch_OtherChatsNotFound`, `TestSelectEmbeddedBranch_MidTurnKeepsTheRunningReply`,
  `TestTuneFeed_SiblingsOnTheActivePath`, `TestFeed_MessagesOnTheActivePathWithSiblings`,
  `TestTuneBranchSelect_Applies`, `TestTuneBranchSelect_RefusesNonWatchman`, `TestTuneTurn_ModesMapToFlags`,
  `TestTuneTurn_EditResendIsOneTurn`, `TestTuneTurn_RegenerateResendIsOneTurn` (second call with the same key →
  `already: true`, one sibling). Main chat guards (`TestChatstore_BranchSelectMidTurn`, hub `chat_branch_select`)
  untouched.
- [ ] **Step 2: Run** `go test ./internal/chatstore ./internal/chatengine ./internal/orchestrator ./internal/hub/... ./internal/tower/...` — FAIL.
- [ ] **Step 3: Implement** per spec D5b, D6b, D8b; `make gen-interface`.
- [ ] **Step 4: Run** Step 2, `make gen-interface-check`, `make interface-test` — PASS.
- [ ] **Step 5: Commit** `feat(chat): branch select and siblings for the Watchman chats (#3014)`.

### Task 7: The model pick per chat (D-M1, D-M2, D-M4 Go, D-M5 Go)

**Files:**
- Modify: `internal/chatstore/commands.go:360` (`chat.set_model`: `""` = Auto for Watchman chats only; refuse a
  provider without `RunsChild` there), new `internal/chatstore/model.go` (`SetEmbeddedModel`, `EffectiveProvider`);
  `cmd/ai_query_persist.go` / compose path (read the pick when no `--provider`/`--model`); hub `tune_runner.go:248`
  (`withTools`), `cmd/generator.go:197` (`newQueryClientWith`) read `EffectiveProvider`;
  `internal/chatengine/tune_feed.go` (`routing`, `models` filtered by `RunsChild`); hub `tune.go` (`routing` stored
  with `SetEmbeddedModel` before the spawn)
- Tests: `internal/chatstore/model_test.go`, `cmd/ai_query_model_test.go`, `internal/chatengine/tune_feed_test.go`,
  `internal/hub/actions/handlers/tune_test.go`

**Interfaces:**
- Produces: `func SetEmbeddedModel(tx *sql.Tx, conv int64, provider, model string) error` (`""` provider = Auto:
  both NULL); `func EffectiveProvider(ctx context.Context, d *db.DB, conv int64, configured string) string`; tune feed
  `routing {mode: auto|pinned, provider, model}` and `models` (the main list's catalog shape, `chatengine/list.go:62`);
  hub `tune_turn` field `routing` (same shape).

- [ ] **Step 1: Failing tests** — `TestChatSetModel_AutoAndToolRuntimesOnly` (Watchman: `""` → NULLs; a provider
  without `RunsChild` refused; code-question: `""` still refused), `TestQueryCompose_StoredPickPinsTheTurn` (reply
  row records the picked provider/model), `TestQueryCompose_UnknownStoredProviderRunsAuto`,
  `TestQueryCompose_PinnedPickHasNoFallback` (Review Focus 4), `TestEffectiveProvider` (pick, else configured),
  `TestTuneFeed_CarriesRoutingAndModels`, `TestTuneTurn_RoutingStoredBeforeSpawn`. AGENT-04 tests unchanged.
- [ ] **Step 2: Run** `go test ./internal/chatstore ./internal/chatengine ./internal/hub/... && go test ./cmd -run 'Compose|Model|Agent04'` — FAIL.
- [ ] **Step 3: Implement** per spec D-M1, D-M2, D-M4 (Go), D-M5 (Go). Before starting, `send_to_session` #438 that
  the three gate lines change now (D-M4).
- [ ] **Step 4: Run** Step 2 — PASS.
- [ ] **Step 5: Commit** `feat(chat): a model per Watchman chat (#3014)`.

### Task 8: Mac — console files and the file-only send (A5, B1)

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/ChatSurfaces/OrchestratorChatSurface.swift` (`attachments: true`,
  `filesNeedText: false`), the goal surface spec (`filesNeedText: false`),
  `WatchtowerDesktop/Sources/Views/Chat/Embedded/EmbeddedChatView.swift:361` (flag from the spec),
  `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/Embedded/EmbeddedChatEngine.swift:319` (blank text with
  files), `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/OrchestratorFeedQueries.swift` (files of the
  messages, one `IN (…)` query), `WatchtowerDesktop/Sources/Views/Workbench/Console/ProjectConsoleFeedView.swift`
  (draw files), `WatchtowerChat/Sources/ChatUI/Parts/AttachmentPartView.swift` (`public`)
- Tests: `OrchestratorChatSurfaceTests`, `OrchestratorFeedQueriesTests`, `EmbeddedChatEngineAttachmentTests`

**Interfaces:**
- Produces: `ChatSurfaceSpec.filesNeedText: Bool` (default `true`); `public struct AttachmentPartView`;
  `OrchestratorFeedQueries` message rows carry `attachments: [ChatAttachmentRow]`.

- [ ] **Step 1: Failing tests** — `OrchestratorChatSurfaceTests.testTakesFiles`,
  `OrchestratorFeedQueriesTests.testMessageCarriesItsFiles`,
  `EmbeddedChatEngineAttachmentTests.testFilesWithoutTextAreSent` (owner text `""`, ids on the `ChatQueryPersist`
  argv); turn `testSendNeedsTextBesideTheFiles` around by intent (a surface with `filesNeedText` still needs text).
  Check `testASurfaceWithoutAttachmentsHasNoPaperclip`: if it uses the console, switch it to a meeting chat.
- [ ] **Step 2: Run** `make test-swift FILTER='OrchestratorChatSurfaceTests|OrchestratorFeedQueriesTests|EmbeddedChatEngineAttachmentTests'` — FAIL.
- [ ] **Step 3: Implement** per spec A5, B1.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`; `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and look at
  the console with a file.
- [ ] **Step 5: Commit** `feat(desktop): files and file-only messages in the Watchman console (#3014)`.

### Task 9: Mac — quotes in both Watchman chats (C1, C2)

**Files:**
- Modify: `EmbeddedChatEngine.swift` (`quotes: [ChatQuote]`, `addQuote`, compose with `ChatQuoteReply.compose`, clear
  only after the turn is accepted), `EmbeddedChatView.swift:176-181` (`quote:` for Watchman), the embedded composer
  (`QuoteBatchView`, Send enabled with quotes and no text), `ProjectConsoleFeedView.swift` (Quote hover button and
  context menu)
- Tests: `EmbeddedChatEngineQuoteTests`, `ProjectConsoleQuoteTests`

**Interfaces:**
- Produces: `EmbeddedChatEngine.addQuote(_ quote: ChatQuote)`, `removeQuote(id:)`, `quotes: [ChatQuote]`.

- [ ] **Step 1: Failing tests** — `EmbeddedChatEngineQuoteTests.testSendComposesQuotes`,
  `.testRefusedSendKeepsQuotes`, `.testQuotesOnlySendGoes`, `ProjectConsoleQuoteTests.testQuoteActionAddsToTheComposer`.
- [ ] **Step 2: Run** `make test-swift FILTER='EmbeddedChatEngineQuoteTests|ProjectConsoleQuoteTests'` — FAIL.
- [ ] **Step 3: Implement** per spec C1, C2.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `feat(desktop): quote-reply in the Watchman chats (#3014)`.

### Task 10: Mac — edit, regenerate and the branch switcher (D7b)

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatBranchSwitcher.swift` (moved from `ChatMessageRow.swift:138-180`,
  `public`, no visual change)
- Modify: `EmbeddedChatView.swift` (`allowsEdit`, `allowsRegenerate`, `selectBranch` for Watchman),
  `EmbeddedChatEngine.swift` (`beginEditing`, `cancelEditing`, `regenerate`, `selectBranch`),
  `EmbeddedChatStore.swift` (Watchman chats read through `ChatTreeQueries.thread`), `OrchestratorFeedQueries.swift`
  (active path through the tree read), `ProjectConsoleFeedView.swift` (Edit, Regenerate, switcher)
- Tests: `EmbeddedChatEngineBranchTests`, `ProjectConsoleBranchTests`, `ChatBranchSwitcherTests`

**Interfaces:**
- Consumes: Task 5 flags `--edit`/`--regenerate`; Task 6 generated `chat.select_branch` request type.
- Produces: `public struct ChatBranchSwitcher: View` (`index`, `count`, `onSelect: (Int) -> Void`).

- [ ] **Step 1: Failing tests** — `EmbeddedChatEngineBranchTests.testEditRunsTheEditForm` (argv has `--edit <id>`, no
  text), `.testCancelRestoresTheDraft`, `.testRegenerateRunsTheRegenerateForm`, `.testStaleRetryKeepsTheEditText`,
  `.testSelectBranchCallsTheTowerAndReloads`, `ProjectConsoleBranchTests.testOwnerRowOffersEditReplyOffersRegenerate`,
  `ChatBranchSwitcherTests.testArrowsStepTheIndex`. `SessionChatViewTests`, `ChatUIMacRowTests` unchanged.
- [ ] **Step 2: Run** `make test-swift FILTER='EmbeddedChatEngineBranchTests|ProjectConsoleBranchTests|ChatBranchSwitcherTests|ChatUIMacRowTests'` — FAIL.
- [ ] **Step 3: Implement** per spec D7b.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`; desktop shot of a goal chat with two branches.
- [ ] **Step 5: Commit** `feat(desktop): edit, regenerate and branches in the Watchman chats (#3014)`.

### Task 11: Mac — the model pill and the tool gate (D-M3, D-M4 Swift)

**Files:**
- Modify: the goal pane's and the console's composer (`ChatRoutingAccessory` with `ChatRoutingModel` from
  `AIModelCatalog` filtered by the runs-child capability, with Auto; a pick writes `chat.set_model` at once, as
  `CodeQuestionSurface.setModelChoice`; hidden until the console has a conversation id),
  `WatchtowerDesktop/Sources/Services/ChatSurfaces/WatchmanChat.swift:157` (`decideTools` reads the effective
  provider: the chat's `provider` column, else the configured one)
- Tests: `WatchmanModelPillTests`, `WatchmanChatToolsTests`

**Interfaces:**
- Consumes: Task 7 (`chat.set_model` Auto, the capability flag in the catalog).

- [ ] **Step 1: Failing tests** — `WatchmanModelPillTests.testOffersAutoAndToolRuntimesOnly`,
  `.testPickWritesSetModel`, `.testConsolePillHiddenBeforeTheChatExists`,
  `WatchmanChatToolsTests.testDecideToolsReadsThePick`. AGENT-04 Swift tests unchanged.
- [ ] **Step 2: Run** `make test-swift FILTER='WatchmanModelPillTests|WatchmanChatToolsTests|testBuildArgs'` — FAIL.
- [ ] **Step 3: Implement** per spec D-M3, D-M4.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `feat(desktop): a model per Watchman chat (#3014)`.

### Task 12: Phone — console composer, files, file-only send, quotes (A6 Kit, A7, B4, C3)

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/OrchestratorFeed.swift` (decode `attachments`), the console
  bubble in `WatchmanSegmentView.swift` (draws a message's files with `AttachmentPartView`, A7),
  `WatchtowerMobile/Sources/Features/Workbench/Watchman/WatchmanSegmentView.swift:438` (ChatUI `ChatComposerView`
  configured like the tune pane), `WatchmanChatClient.swift` (`attachment_ids`, conversation-id form with files,
  outbox stores ids), `WatchtowerMobile/Sources/Features/Inbox/TuneChatClient.swift` (uploader moved out into a
  shared `ChatAttachmentUploader`), `InboxTuneSession.swift:64,251` (no `filesNeedText` for Watchman; `rows.quote`)
- Tests: Kit `OrchestratorRecordTests`, phone `WatchmanChatClientAttachTests`, `WatchmanSegmentStateTests`,
  `TuneChatClientAttachTests`, `WatchmanQuoteTests`

**Interfaces:**
- Consumes: Task 1 (`attachments` on the record, hub accepts console files by conversation id), Task 2 (blank text
  with files), Task 8 (`public AttachmentPartView`).
- Produces: `final class ChatAttachmentUploader` (the `chat_attachment` hub action, used by both clients).

- [ ] **Step 1: Failing tests** — `OrchestratorRecordTests.testDecodesAttachmentsAndTheirAbsence`,
  `WatchmanSegmentStateTests.testConsoleBubbleShowsItsFiles` (a record with two files yields two attachment parts in
  the bubble model; a record without them yields none),
  `WatchmanChatClientAttachTests.testSendWithFilesUsesTheConversationForm`, `.testResendCarriesTheSameFilesAndKey`,
  `.testOldTowerRefusalShowsOnTheMessage`, `WatchmanSegmentStateTests.testComposerTakesFilesOnceTheChatExists`,
  `TuneChatClientAttachTests.testWatchmanFilesWithoutTextAreSent` (turn around
  `testWatchmanSendNeedsTextBesideTheFiles` by intent), `WatchmanQuoteTests.testQuoteComposesIntoTheTurn` (goal and
  console). `testInboxTuneTakesNoFiles` unchanged.
- [ ] **Step 2: Run** `make kit-test FILTER=OrchestratorRecordTests` and `make mobile-test MOBILE_FILTER='WatchmanChatClientAttachTests|WatchmanSegmentStateTests|TuneChatClientAttachTests|WatchmanQuoteTests' MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'` — FAIL.
- [ ] **Step 3: Implement** per spec A6 (Kit), A7, B4, C3.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `feat(mobile): files, file-only messages and quotes in the Watchman chats (#3014)`.

### Task 13: Phone — edit, regenerate, branches (D8b Swift)

**Files:**
- Modify: `TuneChatClient.swift` (`.edit`, `.regenerate` with `mode`/`message_id`; `.branchSelect` →
  `tune_branch_select`), `InboxTuneSession.swift` (edit, regenerate, switcher for Watchman only when the
  `tune_feed` record carries `"branches": true`; never on sibling presence, which old towers send as `{1,1}`), `WatchmanSegmentView.swift` / `WatchmanChatClient.swift` (console bubble context menu, `ChatBranchSwitcher`)
- Tests: `TuneChatClientBranchTests`, `InboxTuneSessionBranchTests`, `WatchmanChatClientBranchTests`;
  check `InboxTuneSheetTests.testCopyAndArtifactsWork` (turn around only a Watchman "no edit" assertion)

**Interfaces:**
- Consumes: Task 6 (hub fields and action, feed `siblings`, the record's `branches` flag), Task 10
  (`public ChatBranchSwitcher`).
- Fixture: add a `tune_branch_select` case to `WatchtowerKit/Tests/Fixtures/chat/tune.json` (with its phone params
  type in `TuneWire.swift` and `TuneWireTests`' kind set), and remove the `tune_branch_select` exception in
  `TestTuneKinds_MatchTheKitFixture` (`internal/hub/actions/handlers/tune_test.go`), so it cannot outlive this task.

- [ ] **Step 1: Failing tests** — `TuneChatClientBranchTests.testEditSendsModeAndMessageID`,
  `.testRegenerateSendsMode`, `.testBranchSelectUsesTuneBranchSelect`,
  `InboxTuneSessionBranchTests.testWatchmanFeedWithBranchesShowsControls`, `.testOldTowerFeedHidesBranchControls`
  (a feed with `siblings {1,1}` and no `branches` hides them),
  `.testInboxTuneStaysWithoutEdit`, `WatchmanChatClientBranchTests.testConsoleEditGoesByConversationID`,
  `WatchmanChatClientBranchTests.testOutboxResendKeepsModeMessageAndKey` (an edit and a regenerate queued offline are
  stored with `mode`, `message_id` and their idempotency key, and the resend sends the same three).
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='TuneChatClientBranchTests|InboxTuneSessionBranchTests|WatchmanChatClientBranchTests|InboxTuneSheetTests' MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'` — FAIL.
- [ ] **Step 3: Implement** per spec D8b.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `feat(mobile): edit, regenerate and branches in the Watchman chats (#3014)`.

### Task 14: Phone — the model pill (D-M5 Swift)

**Files:**
- Modify: the tune pane (`InboxTuneSheet.swift`: `ChatComposerView(routing:)` when the feed carries `models`),
  `TuneChatClient.swift` (`routing` with the next `tune_turn`), the console composer (pill once the record has a
  `conversation_id`)
- Tests: `TuneChatPaneRoutingTests`

**Interfaces:**
- Consumes: Task 7 (feed `routing`/`models`, `tune_turn.routing`).

- [ ] **Step 1: Failing tests** — `TuneChatPaneRoutingTests.testPillFromTheFeedModels`, `.testOldTowerFeedHasNoPill`,
  `.testPickTravelsWithTheNextTurn`, `.testConsolePillHiddenBeforeTheChatExists`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=TuneChatPaneRoutingTests MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'` — FAIL.
- [ ] **Step 3: Implement** per spec D-M5.
- [ ] **Step 4: Run** Step 2 — PASS; `make lint-swift`.
- [ ] **Step 5: Commit** `feat(mobile): a model per Watchman chat on the phone (#3014)`.

### Task 15: Docs

**Files:** `docs/features/watchman.md`, `docs/features/watchman-orchestrator.md`, `docs/features/unified-chat.md`,
`docs/features/chat-redesign.md`, `docs/features/iphone-chat.md`, `docs/features/README.md` (summary lines),
`docs/inventory/chat.md` (#3014 entry: Watchman chats are trees, `LinkChatRowTx` rule, `stale_retry` for the new
forms), `docs/guide` Watchman and phone pages (per `docs/guide/WRITING.md`).

- [ ] **Step 1:** Update each note: what changed, the v1 limits (D10b first console message text-only on the phone;
  edited message's files stay linked to the original), migrations 00235/00236, CLI flags `--edit`/`--regenerate`,
  tower `chat.select_branch`, hub `tune_branch_select`, `tune_turn.mode/message_id/routing`.
- [ ] **Step 2: Run** `go test ./docs/guide` — PASS (8 KB cap per page).
- [ ] **Step 3: Commit** `docs: Watchman chats like the work chat (#3014)`.

---

## After the last task

Full gate once on `wt/3014-watchman-chat-parity` (CLAUDE.md "Gate": `make test`, `make test-swift`, `make lint-all`,
`make mobile-test` with OS=26.4, every other `.github/workflows/*.yml` job locally, `scripts/leak-check.sh`), then
`local-review` (it includes codex-wrapper), then one PR into main.
