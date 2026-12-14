# One Watchman: drop the project console — design

**Target:** #3058. **Status:** spec, design approved in ask #2622 (mockup: [`docs/design/mockups/watchman-one/`](../../design/mockups/watchman-one/README.md)).

## Problem

A workbench shows two things called **Watchman**, with the same icon:

- the header tab **Session | Board | Watchman** opens the project console (#2731). The console has the Now paragraph, a feed and a chat with the orchestrator.
- the session strip's **Watchman** button hands a session over. The session's pane then becomes the session's Watchman view, with the goal, the criteria and the goal chat (#2732, #2986).

Since #2986, both chats can start, stop, restart and message sessions and answer asks. The owner can't tell which one to talk to.

## The idea in one line

Only the session's Watchman stays. The project console is deleted: the Mac tab, the iPhone Watchman segment, the orchestrator chat and its backend. Every console-only feature that is still needed moves to a screen that already exists.

## What stays as it is

- The strip button **Watchman**, its chip menu, the hand-over sheet (it already makes the owner choose who merges, decision 53, `ErrAutoMergeUnset`), the session's Watchman view, the goal chat (`watchman_goal`, surface `watchman`) and its tools.
- The `internal/orchestrator` package. The goal chat's tools live there: `tools_sessions.go`, `tools_close.go`, `access.go`, `fence.go`, `settle.go`, `GoalToolGrants`, `answer_ask`. So does the goal chat's turn start: `chatstore.BeginOrchestratorTurn(WithFiles)` for `watchman_goal`.
- The tables `orchestrator_turns` (goal-chat turns are keyed there too) and `orchestrator_answers` (written by `answer_ask`, read by `db/watchman.go` and `db/browser.go`), and the 14-day retention in `db.DeleteOrchestratorHistoryBefore`. It stays because goal-chat turns use it. It keeps ageing the old console keys out too, so no console-only retention code is left to delete.
- The hub slices `orchestrator_setup` (the phone's Project setup) and `orchestrator_feed` (merge cards and the per-session log), the `watchman.merged` tower command and the `watchman_act` verb of the same name.
- Migrations. Nothing is dropped and nothing is rebuilt (see "Compatibility").

## What goes

### Go

- **The console turn path:**
  - `ai query --compose orchestrator`: the `composeKinds` row, `composeOrchestrator`, `orchestratorContextID`.
  - The attachment refusal for it in `cmd/ai_query_persist.go`.
  - `orchestrator.ChatPurpose` in the `cmd/ai.go` purposes map and in its help.
  - `prompt.go`, `compose.go`, `brief.go`.
  - `chatstore`'s `console` branch (`ErrConsoleNeedsCompose`), `EnsureOrchestratorChatTx`, and the `orchestrator` row of `ComposedContextTypes`.
- **The `orchestrator` surface:**
  - `tools.SurfaceOrchestrator` and its `narrowSurfaces` and chat-surface rows.
  - `orchestratorWorkbench` in `workbench_scope.go`.
  - The `SurfaceOrchestrator` and `OrchestratorContextType` cases in `registry.go`, `chat_workbench.go` and `cmd/mcp.go` (`checkOrchestratorBinding`).
  - The orchestrator block of the actions contract (`internal/chat/actions_contract.go` and its testdata).
- **The console-only tools:**
  - `tools_handover.go`: hand_over, take_back, set_goal.
  - `tools_setup.go`: set_watchman_setting, move_target, set_instructions, set_board_columns, set_project_goal, add_hard_limit.
  - `undo.go` and the confirm card.
  - `WriteTools` shrinks to the five goal-chat writes. `ToolGrants` loses the ten console rows. `goalWriteTool` and `goalScope` lose the "no goal = console binding" branch.
- **Now:** `now.go` (`NowRefresher`, `BuildNow`), its daemon wiring (`internal/daemon/orchestrator.go`'s `SetOrchestratorNow`, `cmd/sync.go`'s `orchestratorLive`), the `orchestrator_now` prompt (`prompts.OrchestratorNow` with its default and map rows, `digest/models.go`), and `db`'s `Get`/`Save`/`FailOrchestratorNow`.
- **Undo:** `db.InsertOrchestratorUndo`, `GetOrchestratorUndo`, `ClaimOrchestratorUndoTx`.
- **The feed's console part:** `feedMessages`, `feedActions`, `feedCoach`, `ChatOf` and the `Message`/`Action`/`Coach` entry kinds. `orchestrator.Feed` keeps `feedWatchman` and `feedMerges`, which the `orchestrator_feed` slice uses.
- **All six `orchestrator.*` tower commands:** `feed`, `setup`, `now_refresh`, `undo`, `clear`, `confirm`. No app calls `orchestrator.setup`: the phone reads the slice and the Mac sheet reads the database. Their `internal/tower/api` types and testdata go too, and `make gen-interface` regenerates the Swift.
- **Hub:**
  - The `orchestrator_chat` slice: `OrchestratorChat`, `OrchestratorTurnWatch`, the chat-grant drop-and-republish, the chat turn timer.
  - The `orchestrator` row of the tune runner's context map.
  - `newOrchestratorChat` and the by-context `tune_turn` form.
  - The chat kind in the nudge lists.
  - The `orchestrator.*` verbs of `watchman_act` stay registered and answer `unsupported` (see "Compatibility").

### Mac

- The header capsule segment (`WorkspaceView.console`, `WorkspacePane.console`), which leaves **Session | Board**.
- `Views/Workbench/Console/*` (`ProjectConsoleView`, `ProjectConsoleStrip`, `ProjectConsoleFeedView`), `OrchestratorFeedViewModel`, `AppState+Orchestrator.swift`, `OrchestratorChatSurface` and its `EmbeddedChatWiring` entry.
- The `.orchestrator` case of `AgentToolsContract` and `AssistantToolSurface`.
- The console's tower perform sites.
- `OrchestratorFeedQueries`' `now`, `conversationID`, messages, actions and coach. Its merge read moves (see below), and the file goes.
- `OrchestratorChatSurface.turnOriginArgs` moves to `WatchmanChat.swift` first, its only other user.
- `LLMPurposeNames` keeps its `orchestrator.*` rows, so old ledger rows still get a name.

### Phone

- The **Watchman** segment of `WorkbenchView` (`WatchmanSegmentView`, `WatchmanSegmentModel`, `WatchmanSegmentContent`).
- `WatchmanChatClient`'s console turn and its undo, confirm, clear and now-refresh taps. The `watchman.merged` tap stays.
- The Kit's `orchestratorChat` slice kind, and the `orchestrator_chat` entries in `ActionEffectKinds`.
- `OrchestratorFeed`'s `Now`, `Message`, `Action` and `Coach`.
- `OrchestratorActParams.Command` shrinks to `merged`.
- `NotDeliveredModel`'s console labels.
- `WatchmanSegmentView.policyOff`, which `ProjectSetupPage` uses, moves next to `ProjectSetupPage` first.

## What moves where

| Console-only thing | New place | Task |
|---|---|---|
| Project setup on the Mac | Header ⋯ → **Project Setup…** and the session view's "Project" link. Both already exist; the strip gear goes with the tab. | 5 |
| First-run card "Two things for <name>" | Dropped. Hand-over already asks who merges; the project goal is in Project Setup. | 5 |
| Merge-is-yours card, Mac | The Inbox's Watchman entry, at the top of **Waiting for you**, one card per open merge item on any workbench. The Inbox is not tied to a workbench, and its scope menu narrows it to one workbench, as it does for the other Waiting cards. Home's Watchman row adds "N merges wait for you". | 4 |
| Merge-is-yours card, phone | The top of the workbench's **Sessions** segment, read from the same `orchestrator_feed` slice. | 6 |
| The twin's decisions | The Inbox's Watchman entry goes back to the full journal (`WatchmanJournalView`: nights, Waiting for you, Decided with OK / Correct…, scope and session filters). The session view's side panel keeps its last 8 decisions. | 4 |
| Journal links | The chip menu's **Journal**, the session view's **Journal**, and Home's **Journal ›** open the Inbox's Watchman entry. From a session, it is filtered to that session. | 4 |
| Goal-less armed session (older hand-overs; `arm` without a goal is refused today) | The plain pane (`WatchmanLegacyPane`) gets a **Journal** link that opens the session-filtered journal. | 4 |
| Now | Dropped. #3048's report into the goal chat every 2 h replaces it. | 1 |
| Coach suggestions | Dropped from the feed; the Analytics pane lists them with Accept / Decline. | 1 |
| Project chat, Undo, Confirm | Dropped. | 1–3 |
| Phone Project setup gear | The workbench switcher menu in the title: **Project Setup…** under the workbench list. It opens the same `ProjectSetupPage` with its Who merges / Goal card. | 6 |

**A change from the approved mockup.** The mockup now draws it (https://claude.ai/artifact/FGgjis5ftQCbVxKdGMxYhH, `docs/design/mockups/watchman-one/index.html`): the Inbox journal with the merge card, the Home row's merges part, the goal-less pane's Journal link, and the phone's Sessions cards and switcher item. The mockup routed Journal to the session's view. That view only lists 8 decisions, and its own Journal link needs a fuller place to go. The Inbox entry was the journal's home before #2731, and its view, scope menu and session filter still exist (`WatchmanJournalView`, `WatchmanJournalViewModel.scope` / `.session`). So Journal lands there, filtered to the session when opened from one. The mockup's "same Progress list in the plain pane" for a goal-less session becomes a Journal link for the same reason: a goal-less session has no Progress to show.

`AppState.openWatchmanConsole()` is renamed `openWatchmanJournal(session:)`. With a session, it selects the Inbox's Watchman entry filtered to that session; without one, unfiltered. Its callers are `AppState+Home`, `ActionStripView`, `WatchmanCenter.openJournal` and `WatchmanWaitingView`. The Waiting-only view `WatchmanWaitingView` and its "moved to the Watchman tab" line go, because the full journal replaces them.

### The Mac merge card

- **Read.** `WatchmanJournalQueries.ownerMerges(db, workbench: Int64?)` is the console's `merges` query, moved: `watchman_items` with `state IN ('queued','deciding') AND owner_merge_since IS NOT NULL`, the card JSON decoded as before, and the folder pinned at queue time. The journal's `scope` filters it.
- **Model.** `WatchmanJournalViewModel` holds it as `merges`, and `allWaiting` lists merges first.
- **Home.** Home's Watchman row (`WatchmanHomeRow`, today "Night: N decisions · K unsure") gains a third part, "1 merge waits for you" / "N merges wait for you", drawn amber like the unsure part. `WatchmanNightCounts` gains `merges`, which `homeNight` fills from the same `ownerMerges` read.
- **View.** The card view is extracted from `ProjectConsoleFeedView` into `Views/Inbox/WatchmanMergeCard.swift` with its copy (`OrchestratorMergeCardText`, unchanged). The buttons are the same: **Open PR**, **I merged it** / **Check again**, **Settle anyway**. They call the journal model's `merged(itemID:anyway:)`. That goes through the same `watchman.merged` tower command the console used, on the deps that `AppState+Orchestrator` wired before and `AppState+Watchman` wires now.
- **Changes.** The journal model already watches `watchman_items`, so a settled item leaves on the next read.

### The phone merge cards and the setup gear

`WorkbenchView`'s Sessions segment reads `orchestrator_feed-<workbench>` through the existing `OrchestratorFeed` decoder and shows its merge cards (`WatchmanMergeCardView`, moved out of the segment) above the session list. A tap goes to `watchman_act watchman.merged` as before. The gear leaves the toolbar. The switcher `Menu` gains a **Project Setup…** item that opens `ProjectSetupPage` for the current workbench.

## Compatibility

- **Old console chats.** `chat_conversations`/`chat_messages` rows with `context_type='orchestrator'` stay. They get no migration and no UI, and nothing reads them. Workbench delete and merge still clean them (`deleteWorkbenchOrchestratorTx`, `MergeOrchestratorChatTx`, `closeOrchestratorActionsTx`; `TestDeleteWorkbench_RemovesOrchestratorRows` and a trimmed `TestMerge_OrchestratorChat` stay).
- **`orchestrator_now`, `orchestrator_undo` and the 00225 trust seed** stay, with no reader. Only the cleanup code touches them. Nothing is rebuilt, so a database opened by an older app still has every table that app expects.
- **A console turn running when the app updates.** The old `ai query` process finishes on its own and writes its row; nothing shows it. Its `orchestrator_turns` row is settled by `settle.go`, which handles both context types and stays.
- **An older phone** keeps its Watchman segment. Its setup card and log still come from `orchestrator_setup` and `orchestrator_feed`, but `orchestrator_chat` is never published again, so its chat stays on "Waiting for your Mac", the same as a `workbench_only` phone today (D25). Its taps:
  - undo, confirm, clear and now_refresh get `unsupported`, and it shows its usual failure line;
  - a chat turn sent as `tune_turn` by context gets the same `unsupported`;
  - merge taps keep working.
- **A newer phone with an older Mac** finds no Watchman segment and still finds the merge cards on Sessions, because the slice exists on both.
- **Mac window state.** `WorkspacePane` is the persisted enum (synthesized `Codable`; a saved console tab is `{"console":{}}`). It gets a hand-written `init(from:)` that maps `console`, and any key it does not know, to `.board`. `WorkspaceView` is not persisted and just loses the case.
- **The CLI.** `ai query --compose orchestrator` refuses with a line of its own: "the project console was removed (#3058); talk to Watchman in a session's goal chat". It exits non-zero and writes nothing. Nothing in the apps sends it after this change, and old phones don't run the CLI. Test: `TestComposeOrchestrator_RemovedSaysSo` (task 1).

## Writers of the same data, and who wins

| Data | Writers after the change | Race |
|---|---|---|
| A merge item's owner-merge check (`watchman_items`, `RequestWatchmanOwnerMergeCheck`) | The Mac Inbox card, a phone Sessions card, an older phone's Watchman segment and the daemon's merge watcher | Unchanged and conditional on the item's state. The first request wins; a later tap on a settled item changes nothing, and its card goes on the next read. The Mac card now sits in a different view, but it writes the same way. |
| Watchman settings, the goal, columns and instructions | Project Setup (Mac sheet, phone page), the goal chat's proposal tools and the strip's hand-over sheet | The console's `set_*` chat tools leave, so there is one writer fewer. Each remaining writer works as it does today. |
| `orchestrator_turns` | Goal-chat turns only | The console writer leaves. Retention keeps running over both context types, so old console keys age out. |
| `chat_messages` with context `orchestrator` | None once this ships, except an in-flight old turn's final row | Nothing reads them. Delete and merge of a workbench clean them. |

## Failures

- **The journal's merge read fails** (database busy or locked). The journal already has a `failed` phase with Retry, and the merges read sits inside the same read, so it fails and retries with it. Test: `WatchmanJournalViewModelTests.testMergeReadFailureShowsRetry`, which fails the reader and expects `.failed`, with no cards.
- **The merge card's JSON is malformed** (an older writer). The placeholder card is shown with **Open PR** disabled, as the console did. Test: the moved `OrchestratorFeedQueriesTests` malformed-card case, in `WatchmanJournalQueriesTests`.
- **"I merged it" fails** (the CLI exits non-zero, or the Mac host closed mid-call). The card shows the journal's `actionError` line and stays, so a later tap retries. The server side is conditional, so a request that landed before the failure is not doubled. Test: `WatchmanJournalViewModelTests.testMergedFailureKeepsCard`.
- **The app crashes between the request and the reread.** On relaunch, the next journal read shows the item as the daemon left it: still waiting, or settled. Nothing is held in memory. Covered by the read test above, because the state comes only from the database.
- **The phone's Sessions segment gets no `orchestrator_feed` record** (an older Mac, or the slice is not yet synced). It shows no merge cards and the session list as before. Test: `WorkbenchSessionsMergeCardsTests.testNoFeedNoCards`.
- **A phone merge-card tap fails.** Causes: the Mac is away, or the relay drops the tap. The tap goes through the existing `watchman_act` path, so it gets the same not-delivered line that the Watchman segment's card showed (`NotDeliveredModel`, whose `watchman.merged` label stays). The card stays until the slice says the item is settled. A tap that did land is not doubled, because the server side is conditional. Test: `WorkbenchSessionsMergeCardsTests.testTapNotDeliveredKeepsCardAndShowsLine`.
- **A newer phone with an older Mac answers `unsupported` to a merge tap.** This can't happen: `watchman.merged` exists on every Mac that publishes merge cards. There is no new case.
- **The Home merge count fails to read.** `homeNight` reads the merges inside the same read as the night counts. A failure leaves the row in its existing failed state (no count, the row's retry), never a stale or zero merges count. Test: `WatchmanJournalQueriesTests.testHomeNightCountsMerges` (the count) and `WatchmanHomeRowTests.testReadFailureShowsNoMergeCount`.
- **An old phone sends `orchestrator.undo` and the other console verbs.** It gets `unsupported` with no write. Test: `orchestrator_act_test.go` is converted to `TestWatchmanAct_ConsoleVerbsUnsupported`, one case per verb, which asserts that nothing is written.
- **An old phone sends a console `tune_turn`.** It gets `unsupported`. Test: `TestTuneTurn_OrchestratorContextUnsupported`.
- **A saved window has the console tab open.** It restores to Board. Test: `WorkspaceLayoutTests.testConsoleDecodesToBoard` (a saved `{"console":{}}` and an unknown key both decode to `.board`).
- **The daemon restarts with Now gone.** It no longer starts a refresher; an `orchestrator_now` row left over from before has no reader. Test: the trimmed daemon tests (`TestOrchestratorDaemon_SettlesInterrupted` stays) and `go build ./...`.

## Guard tests

Grepped over the repository. The inventory entries named here change with the owner's approval in ask #2622.

**Deleted with the code they guard:**
- AGENT-04:
  - `TestAgent04_OrchestratorMountsExactlyTheSpecSet` (`cmd/orchestrator_closed_test.go`)
  - `TestAgent04_OrchestratorToolSetIsClosed` and `TestAgent04_OrchestratorMountsNoConnections` (`cmd/orchestrator_chat_test.go`)
- AGENT-07:
  - `TestAgent07_OrchestratorConfirmAndTrustOwnerOnly` (`cmd/orchestrator_closed_test.go`)
  - `TestAgent07_OrchestratorTrustIsSeedOnly` (`internal/db/orchestrator_test.go`)
  - `TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly` and `TestAgent07_OrchestratorUndoClearNeedDesktop` (`internal/orchestrator/commands_test.go`)
- `TestOrchestratorChat_OnePerWorkbench` and `TestOrchestratorChat_ReachableByTurn`
- `TestActionsContract_OrchestratorNamesItsWrites`
- WATCHMAN-04: `TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP`, `TestWATCHMAN04_OrchestratorArmsOnlyInOwnerTurn` and `TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver`. They guard the console's hand-over tool, which goes; hand-over itself keeps its strip-button guards.
- `TestOrchestratorNow_*`, `TestOrchestratorUndo_ClaimOnce`, `TestGetAgentSession_OrchestratorChat`, `TestOrchestratorChatSlice_*` and `TestOrchestratorTurnWatch_*`
- The console cases of `internal/mcp/orchestrator_fence_test.go` (`TestOrchestratorTools_*`)
- `internal/tools/orchestrator_surface_test.go`, except `TestTools_AskFirstHoldsATrustedWrite`, which is generic and moves to `internal/tools`' registry tests
- `TestMigration00225_DownKeepsOwnerOverride` stays: it tests a migration, and migrations are kept.

**Amended:**
- **AGENT-04** `TestNarrowSurfaces_Pinned` loses the `orchestrator` row; its key set becomes `[watchman]`. `cmd/narrow_surface_test.go` loses its `SurfaceOrchestrator` assertion, and `cmd/mcp_test.go` its orchestrator branch.
- `internal/tools/testdata/chat_surfaces.txt` loses the `orchestrator` line.
- `docs/inventory/agent-actions.md`: the AGENT-04 and AGENT-07 paragraphs on the orchestrator are dropped, and a changelog line cites ask #2622.
- **WATCHMAN-09** `TestHandOver_WithoutReviews` drops only the orchestrator origin row (`internal/watchmangoal/handover.go`'s `"orchestrator"` origin goes). `docs/inventory/watchman.md` is updated to match.
- **LIVE-01:**
  - The Go allowlist in `internal/db/live01_test.go` loses `feed.go:{ChatOf,feedMessages,feedActions}`, `compose.go:{ContextID,history}`, `commands.go:{RegisterCommands,clear,confirm}`, `hub/slices/sources/orchestrator.go:Read` (the chat reader) and `chatstore/commands.go:EnsureOrchestratorChatTx`.
  - The Swift `LiveSlack01GuardTests.testReaderList` drops `OrchestratorFeedQueries.swift`. If the moved merge read touches no chat text, `WatchmanJournalQueries.swift` stays off the list; it reads `watchman_items` only.
  - `docs/inventory/chat.md`'s LIVE-01 note is updated.
- **MCP** `TestMCP_NoWatchmanSettingsWrite` loses its `internal/orchestrator/commands.go` allowance, because `commands.go` goes.
- `watchman_act_test.go`'s grant table: the four console verbs map to `unsupported`.
- `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`, `SliceKindTests` and `TuneKindsTests` drop `orchestrator_chat`.
- `TestOrchestratorSetupSlice_MatchesCommand` (`internal/hub/slices/sources/orchestrator_test.go`) calls the `orchestrator.setup` command, which goes. It is renamed `TestOrchestratorSetupSlice_MatchesSetup` and compares the slice's payload with `orchestrator.Setup` directly, the function the command wrapped. It checks the same thing.
- `TestOrchestratorKinds_PublishedThroughTheRealSealer` (`internal/hub/secure/orchestrator_test.go`) drops `orchestrator_chat-7` from its list. `registry_test.go`'s `workbenchOnlyKinds` keeps `orchestrator_feed` and `orchestrator_setup`.
- `TestOrchestratorFeed_SharedCases` and `internal/orchestrator/testdata/feed_cases.json` keep only the log and merge cases. CI's `ci.yml` lists that testdata, and it stays.
- **The interface golden:** `make gen-interface` drops the six commands. `GoldenRoundTripTests` and `internal/tower/api/testdata` lose their files, and `make gen-interface-check` passes.

**Untouched and still green:**
- `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`
- `TestBeginOrchestratorTurn_WatchmanGoal`
- WATCHMAN-01/03/06, including `TestWATCHMAN03_OrchestratorAnswerIsNotASource` and `TestWATCHMAN06_NoActingImports`
- `TestBROWSER04_WatchmanChat*`
- `TestOrchestratorRetention_GoalChatKeysStayWithTheirChat` and `TestDeleteWorkbench_RemovesOrchestratorRows`
- `OrchestratorFeedMergeTests`, `OrchestratorWatchmanItemTests`, `WatchmanSetupReadingTests`, `WatchmanFeedFixture`, `InboxApprovalSharedCardTests`

**Desktop and phone tests that go with their views:**
- `OrchestratorFeedViewModelTests`, `OrchestratorChatSurfaceTests`, `ProjectConsoleStripTests` and `ProjectConsoleQuoteTests`
- The `orchestrator-console-*` shots (`DesignShotFixtures+OrchestratorConsole`, `+Console`, `testOrchestratorConsoleShotsRender`)
- `AgentToolsContractTests.testOrchestratorMatchesGo`
- The console cases in `EmbeddedChatEngineTests`, `WorkbenchHeaderControlsTests`, `WorkspaceLayoutTests`, `WorkbenchesViewModelRouteTests.testWatchmanRouteShowsConsole`, `WorkbenchesViewModelSessionsTests` and `ProjectSetupScreenTests`
- On the phone, `WorkbenchWatchmanSegmentTests` (its `ProjectSetupPageTests` stay), the `watchman-feed*`, `watchman-mac-away` and `watchman-policy` frames of `WatchmanShots` (`watchman-merge-cards` is redrawn on Sessions) and the console rows of `NotDeliveredModelTests`
- `WatchmanHomeRowTests.testJournalOpensConsole` becomes `testJournalOpensInboxJournal`
- `OrchestratorFeedQueriesTests`' merge cases move to `WatchmanJournalQueriesTests`

## Docs

- **`docs/features/`:**
  - `watchman-orchestrator.md`: a short note saying the console was removed by #3058, and where each part went. The old body moves to the history.
  - `watchman.md`: the journal's home, the merge card and Project setup.
  - `agent-actions.md`, `tower-interface.md`, `go-hub.md` and the `README.md` summaries.
  - The CLAUDE.md feature line: "Watchman orchestrator — the project console" becomes "removed".
- **`docs/guide/`:**
  - `features/watchman-tab.md` is deleted and its links are fixed.
  - `features/watchman.md`, `home.md`, `workbench/README.md`, `watchman-finish.md`, `watchman-view.md` and `iphone-workbench.md` are updated (the setup gear, the merge cards).
- **`docs/inventory/`:** `agent-actions.md`, `watchman.md`, `chat.md`, `features.md` and `agent-browser.md`, where they mention the console.

## Coordination with #3014

The umbrella `wt/3014-watchman-chat-parity` (#3014, session #457) is not in main yet. It already edits console files:
- Swift: `ProjectConsoleFeedView`, `ProjectConsoleView`, `OrchestratorChatSurface`, `OrchestratorFeedViewModel`, `OrchestratorFeedQueries` and their tests.
- Go: `cmd/ai_query_compose.go`, `cmd/orchestrator_chat_test.go`, `cmd/orchestrator_tools.go`, `internal/orchestrator/{commands,compose,feed,tools,undo}.go`, `internal/db/orchestrator.go`, the hub orchestrator tests.

The order agreed with #457: whichever branch lands in main second resolves the modify/delete conflicts by deleting the console file. That branch then repairs the shared helpers its own changes need (the goal-chat branch of `ai_query_compose.go`, `tools.go`, `chatstore`, the tree code in `db/chat_tree.go` and migrations 00235–00237, which this branch never touches). Task 8 does this on our side. #3048 (session #485) adds migration 00238; this branch adds no migration.

## Tasks (each promise above → a task → its test)

1. **Go: remove the console turn path, surface, tools, Now and undo.** Covers "What goes / Go" except the hub and the tower commands, the guard deletions and amendments on the Go side, the inventory edits and `TestHandOver_WithoutReviews`. Tests: `go test` of `cmd`, `internal/orchestrator`, `internal/tools`, `internal/chat`, `internal/chatstore`, `internal/db`, `internal/daemon`, `internal/watchmangoal`, `internal/mcp`, `internal/prompts`, `internal/tuning`, `internal/inboxfeed`, `internal/workbenchfolders`, plus `TestNarrowSurfaces_Pinned`, the LIVE-01 allowlist and `TestMCP_NoWatchmanSettingsWrite`.
2. **Go: tower commands and the hub.** Delete the six commands and their api types, run `make gen-interface`, stop publishing `orchestrator_chat`, make the console verbs of `watchman_act` and the console `tune_turn` answer `unsupported`, and trim `orchestrator.Feed`. Tests: `TestWatchmanAct_ConsoleVerbsUnsupported`, `TestTuneTurn_OrchestratorContextUnsupported`, `TestOrchestratorFeed_SharedCases`, the hub slice tests, `make gen-interface-check`, `make interface-test`. Depends on 1.
3. **Mac: remove the console tab and views.** Delete the views, view model, surface, AppState extension and capsule segment. Move `turnOriginArgs`. Saved `.console` decodes to `.board`. Tests: `WorkspaceLayoutTests.testConsoleDecodesToBoard`, `WorkbenchHeaderControlsTests`, `AgentToolsContractTests`, `AssistantToolSurfaceTests`, `make lint-swift`. Depends on 2 (generated Swift).
4. **Mac: the journal back in the Inbox, with merge cards.** `ownerMerges`, `WatchmanMergeCard`, `allWaiting` with merges first, `openWatchmanJournal(session:)` and its callers, the legacy pane's Journal link, and `WatchmanWaitingView` removed. Tests: `WatchmanJournalQueriesTests` (with the merge cases moved in), `WatchmanJournalViewModelTests.testMergeReadFailureShowsRetry`, `.testMergedFailureKeepsCard`, `WatchmanHomeRowTests.testJournalOpensInboxJournal`, `WatchmanJournalCopyTests` (the Home row's merges part), `WatchmanJournalQueriesTests.testHomeNightCountsMerges`, `WatchmanHomeRowTests.testReadFailureShowsNoMergeCount`, `LiveSlack01GuardTests`, a journal shot with a merge card. Depends on 3.
5. **Mac: Project setup without the console.** Remove the strip gear and the first-run card. Confirm that ⋯ → Project Setup… and the session view's Project link open the sheet. Tests: `ProjectSetupScreenTests`, `WorkbenchHeaderControlsTests` (the menu item exists). Depends on 3. Can run alongside 4.
6. **Phone: drop the Watchman segment, merge cards on Sessions, gear into the switcher.** Kit trims (`OrchestratorFeed`, `OrchestratorActParams`, slice kind, `ActionEffectKinds`). Tests: `WorkbenchSessionsMergeCardsTests` (cards shown, `testNoFeedNoCards`, tap sends `watchman.merged`, `testTapNotDeliveredKeepsCardAndShowsLine`), `WorkbenchViewSwitcherTests.testProjectSetupItemOpensSetup`, `ProjectSetupPageTests`, `SliceKindTests`, `TuneKindsTests`, `OrchestratorFeedMergeTests`, the `watchman-merge-cards` shot on Sessions, `make mobile-test`, `make kit-test`. Depends on 2.
7. **Docs.** Features, guide and inventory as listed. Tests: `go test ./docs/guide`. Depends on 4, 5 and 6.
8. **Land after #3014 if it is in main first.** Before the PR, `git fetch`. If `wt/3014-watchman-chat-parity` is in main, merge main and resolve each conflict on a console file by deleting it. Then repair the shared goal-chat code it changed, so it compiles without the console. Then run the full gate. If #3014 is not in main yet, nothing to do: #457 deletes the console pieces on its rebase. Tests: the full gate (`make test`, `make test-swift`, `make lint-all`, `make mobile-test`), plus `TestBeginOrchestratorTurn_WatchmanGoal` and `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` named explicitly. Depends on 1–7.

## Decisions

- One Watchman lives on the session; the project console goes (the Mac tab, the phone segment and the orchestrator chat). Ask #2622 (design approved; first round ask #2621).
- Project chat: removed («Не нужен, сносим»). Ask #2622.
- The Now paragraph: removed («Выкидываем»); #3048's 2-hour report replaces it. Ask #2622.
- The console backend is deleted now, not later («Удалять сейчас»). This includes the AGENT-04/07 inventory amendments. Ask #2622.
- Moves approved with the design: Project setup stays in ⋯ and the session view's Project link; the merge card goes to the Inbox's Waiting for you (Mac) and to the top of Sessions (phone); the phone gear goes into the workbench switcher menu; the first-run card and the coach entries are dropped. Ask #2622.
- The merge order with #3014: the branch that lands second deletes the console files and repairs shared helpers. Conversation with session #457 (no owner authority needed: a process default).
- No migration: console tables and rows stay without readers. Conversation, from the approved design's "Migration and compatibility".
- Journal routes to the Inbox's full journal, filtered by session, instead of to the session view. This refines the approved mockup and is explained above. Conversation (this spec); the owner confirms it in this review.
