# One Watchman (drop the project console) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Delete the project console (Mac tab, iPhone Watchman segment, orchestrator chat, Now, undo/confirm, six `orchestrator.*` tower commands). Move the merge card, the journal and Project setup into screens that already exist.

**Architecture:** This is mostly deletion. The goal chat (`watchman_goal`) and its tools in `internal/orchestrator` stay, and so do the `orchestrator_feed` and `orchestrator_setup` hub slices, `watchman.merged` and every table. The Mac merge card moves into the Inbox's Watchman journal, which reads `watchman_items` directly. The phone merge card moves to the top of Sessions.

**Tech Stack:** Go 1.26 (cmd, internal/*), SwiftUI macOS (WatchtowerDesktop, GRDB), WatchtowerKit, the iPhone app, and the generated `WatchtowerInterface`.

**Spec:** `docs/superpowers/specs/2026-12-14-one-watchman-design.md`. Read it with this plan. Its "What goes", "Compatibility", "Failures" and "Guard tests" sections are the per-file lists that these tasks carry out. This plan does not repeat them.

## Global Constraints

- No migrations. No table, column or seed is dropped or rebuilt (#3048 owns 00238).
- Do not touch `internal/db/chat_tree.go`, `LinkChatRowTx`, migrations 00235–00237, `db.DeleteOrchestratorHistoryBefore` (including `chainTailTx` and `tail_floor`) or the goal-chat tools (`tools_sessions.go`, `tools_close.go`, `access.go`, `fence.go`, `settle.go`, `GoalToolGrants`, `answer_ask`). These areas belong to #3014 or are shared with it.
- `LLMPurposeNames` keeps its `orchestrator.*` rows.
- Exact copy:
  - CLI refusal: `the project console was removed (#3058); talk to Watchman in a session's goal chat`.
  - Home merges part: `1 merge waits for you` / `N merges wait for you`, amber like the unsure part.
  - Phone switcher item: `Project Setup…`.
  - Legacy pane link: `Journal ›`.
- Guard tests change only as the spec's "Guard tests" section lists. The inventory edits cite ask #2622.
- Public repo hygiene: fixtures use `acme-web` / `example.com`.
- Inner loop only: run the touched package's tests (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…` with `OS=26.4` in `MOBILE_DEST`), `make lint-diff` for Go and `make lint-swift` for Swift. The full gate runs once, in Task 8.

## Review Focus

1. **A saved window with the console tab, or with an unknown pane key.** It must restore to Board and must not reset the layout. → Task 3, `testConsoleDecodesToBoard` with both inputs.
2. **A merge item on a workbench outside the journal's scope, or opened from a session.** The card must follow the scope and the session filter exactly as the Waiting cards do. → Task 4, `testOwnerMergesFollowScope` and `testOwnerMergesFollowSession`.
3. **A merge item that settles while its card is on screen** (the daemon or the phone tapped first). The card must leave on the next read. A late tap must not raise an error line. → Task 4, `testSettledElsewhereLeavesAndLateTapIsQuiet`.
4. **An older phone still sends console verbs or a console `tune_turn`.** It gets `unsupported` and nothing is written. → Task 2, the two tests the spec names.
5. **The Home row with merges but no night yet** (no decisions tonight). The merges part must still show, and `homeNight` must not return nil only because the night is empty. → Task 4, `testHomeNightMergesWithoutNight`.

---

## Lanes and order

The `OrchestratorMergeEntry` / `OrchestratorWatchmanItem` Swift types the Mac uses are generated from the `orchestrator.feed` command. Task 2 deletes that command, so the Mac has to stop using those types first (Task 4). This changes the spec's Task 2 dependency from "1" to "1 and 4". The spec's task numbers are kept.

- Lane Go: Task 1 → Task 2 (after Task 4 is merged).
- Lane Mac: Task 3 → Tasks 4 and 5 in parallel.
- Task 6 (phone) after Task 2. Task 7 (docs) after 4, 5 and 6. Task 8 last.
- Lanes merge only into the umbrella branch `wt/3058-watchman`; nothing between Task 3 and Task 4 ships to main on its own (between them the Mac shows no merge card — fine inside the umbrella, wrong in a release).
- Tasks 1 and 3 run in parallel lanes. Task 1 is Go only: it leaves `AgentToolsContractTests` to Task 3, so a filtered Swift run in the Task 1 lane is not expected to pass that test until both lanes are merged.

---

### Task 1: Go — remove the console turn path, surface, tools, Now and undo

**Files** (the spec's "What goes / Go", minus the hub and the tower commands):
- Delete: `internal/orchestrator/{prompt.go,compose.go,brief.go,now.go,undo.go,tools_handover.go,tools_setup.go}` and their `_test.go` files; `cmd/orchestrator_handover_test.go`; `cmd/orchestrator_closed_test.go`, except any case that guards the goal chat (move those to `cmd/ai_query_compose_watchman_test.go`).
- Modify:
  - `cmd/ai_query_compose.go`: `composeOrchestrator` becomes the refusal.
  - `cmd/ai_query_persist.go`, `cmd/ai.go`, `cmd/orchestrator_tools.go`, `cmd/mcp.go`, `cmd/sync.go`.
  - `internal/orchestrator/tools.go`: `WriteTools` = the five goal writes; `ToolGrants` without the console rows; the no-goal branches of `goalWriteTool` and `goalScope` go.
  - `internal/tools` (surface rows, `workbench_scope.go`, `registry.go`, `testdata/chat_surfaces.txt`), `internal/chat/{chat_workbench.go,actions_contract.go}` and its testdata.
  - `internal/chatstore` (console branch, `EnsureOrchestratorChatTx`, `ComposedContextTypes`).
  - `internal/daemon/orchestrator.go`, `internal/prompts`, `internal/digest/models.go`.
  - `internal/db/orchestrator.go`: Now and undo functions only.
  - `internal/watchmangoal/handover.go` (the `"orchestrator"` origin).
  - `internal/db/live01_test.go`, `internal/mcp` (the fence tests and `TestMCP_NoWatchmanSettingsWrite`).
  - `docs/inventory/{agent-actions.md,watchman.md,chat.md}`.

**Interfaces:**
- Produces: `orchestrator.WriteTools` holding only the goal-chat writes. No `tools.SurfaceOrchestrator`. No `orchestrator.ChatPurpose`. `orchestrator.Feed` is unchanged here (Task 2 trims it).

- [ ] **Step 1: Write the failing test** `TestComposeOrchestrator_RemovedSaysSo` in `cmd/ai_query_compose_test.go`. Run `ai query --compose orchestrator` through the test harness. Assert a non-zero exit, assert that stderr contains the exact refusal line, and assert that no `chat_messages` and no `orchestrator_turns` row is written.
- [ ] **Step 2: Run it.** `go test ./cmd -run TestComposeOrchestrator_RemovedSaysSo`. Expected: FAIL (it composes today).
- [ ] **Step 3: Delete and trim** the files above, following the spec's Go list. Keep `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`, `TestBeginOrchestratorTurn_WatchmanGoal` and `TestOrchestratorRetention_GoalChatKeysStayWithTheirChat` unchanged.
- [ ] **Step 4: Apply the Go guard edits** from the spec's "Guard tests" — named here so none is missed:
  - `internal/tools/narrow_surface_test.go` `TestNarrowSurfaces_Pinned`: key set `[watchman]`.
  - `cmd/mcp_test.go`: the `--surface must be one of …` message loses `orchestrator`; the `tools.SurfaceOrchestrator` branch (conversation 7 / `OrchestratorContextType`) goes; the writer allow-list keeps `internal/orchestrator/commands.go` until Task 2 deletes it.
  - The deleted AGENT-04/07 and WATCHMAN-04 tests go.
  - The LIVE-01 allowlist loses its rows.
  - `TestHandOver_WithoutReviews` loses the orchestrator row.
  - Move `TestTools_AskFirstHoldsATrustedWrite` into the `internal/tools` registry tests.
- [ ] **Step 5: Edit the inventory:** `agent-actions.md` (AGENT-04/07 paragraphs and a changelog line citing ask #2622), `watchman.md` (WATCHMAN-04/09) and `chat.md` (LIVE-01).
- [ ] **Step 6: Run the tests.**
  - `go build ./... && go test ./cmd ./internal/orchestrator ./internal/tools ./internal/chat ./internal/chatstore ./internal/db ./internal/daemon ./internal/watchmangoal ./internal/mcp ./internal/prompts ./internal/tuning ./internal/inboxfeed ./internal/workbenchfolders ./internal/digest`
  - Then `make lint-diff`.
  - Expected: all PASS. `TestComposeOrchestrator_RemovedSaysSo` passes.
- [ ] **Step 7: Commit** `refactor(watchman): drop the console turn path, surface, tools, Now and undo (#3058)`.

### Task 2: Go — tower commands and the hub

Depends on: Task 1 and Task 4 merged (the Mac no longer uses the generated `Orchestrator*` feed types).

**Files:**
- Delete:
  - `internal/orchestrator/commands.go` and `commands_test.go`. Before deleting, move any registration that the goal chat needs into a small `register.go`.
  - From `internal/tower/api/orchestrator.go`, the six commands' request and result types and their `testdata`.
  - `internal/hub/orchestrator_slices_test.go`, the chat cases.
- Modify:
  - `internal/orchestrator/feed.go`: keep `feedWatchman` and `feedMerges`; delete `feedMessages`, `feedActions`, `feedCoach`, `ChatOf`, and the `Message`/`Action`/`Coach` kinds.
  - `internal/orchestrator/testdata/feed_cases.json`: keep the log and merge cases.
  - The tower command registry: drop the six commands.
  - `internal/hub/slices/{kinds.go,sources/orchestrator.go,sources/registry.go}`: no `KindOrchestratorChat`.
  - `internal/hub/chat_wiring.go`, `internal/hub/actions/handlers/{tune.go,chat.go,nudge.go,watchman.go,deps.go}`, `internal/hub/secure/record.go`.
  - `cmd/hub_tune_test.go`, `cmd/orchestrator.go`.
  - Regenerate with `make gen-interface`, which rewrites `WatchtowerInterface/…/Generated/` and `internal/tower/interface_version.go`.

**Interfaces:**
- Consumes: Task 4's Mac Core type `WatchmanOwnerMerge`, so that the generated `OrchestratorMergeEntry` can disappear.
- Produces:
  - Hub kinds `orchestrator_feed` and `orchestrator_setup` only.
  - `watchman_act` verbs `orchestrator.undo`, `orchestrator.confirm`, `orchestrator.clear` and `orchestrator.now_refresh` answer `unsupported`. `watchman.merged` is unchanged.

- [ ] **Step 1: Write the failing tests.**
  - `TestWatchmanAct_ConsoleVerbsUnsupported` (converted from `orchestrator_act_test.go`): a table over the four verbs. For each verb, assert that the response is `unsupported` and that the row counts of `orchestrator_undo`, `chat_messages` and `orchestrator_turns` do not change.
  - `TestTuneTurn_OrchestratorContextUnsupported`: a `tune_turn` with context `orchestrator` gets `unsupported`, and no turn row is written.
- [ ] **Step 2: Run them.** `go test ./internal/hub/... -run 'ConsoleVerbsUnsupported|OrchestratorContextUnsupported'`. Expected: FAIL.
- [ ] **Step 3: Delete and trim** following the spec's "What goes / Go" for the tower and hub parts.
- [ ] **Step 4: Fix the guards.**
  - `TestOrchestratorSetupSlice_MatchesCommand` → `TestOrchestratorSetupSlice_MatchesSetup`, which compares the slice payload with `orchestrator.Setup(ctx, d, wb, logf)` marshalled.
  - `TestOrchestratorKinds_PublishedThroughTheRealSealer` drops `orchestrator_chat-7`.
  - `watchman_act_test.go`'s grant table maps the four verbs to `unsupported`.
  - `TestOrchestratorFeed_SharedCases` keeps the log and merge cases.
  - `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json` drops `orchestrator_chat`, if a Go test reads it.
- [ ] **Step 5: Regenerate and check.**
  - `make gen-interface && make gen-interface-check && make interface-test`
  - `go build ./... && go test ./internal/orchestrator ./internal/hub/... ./internal/tower/... ./cmd`
  - `make lint-diff`
  - Expected: PASS.
- [ ] **Step 6: Build the Mac against the regenerated interface.** `make test-swift FILTER='WatchmanJournal|WorkspaceLayout'`. Expected: it compiles and passes, which proves that no Mac code uses the removed generated types.
- [ ] **Step 7: Commit** `refactor(watchman): drop the orchestrator tower commands and the chat slice (#3058)`.

### Task 3: Mac — remove the console tab and views

Depends on: none (it runs in parallel with Task 1).

**Files:**
- Delete:
  - `WatchtowerDesktop/Sources/Views/Workbench/Console/*`
  - `Sources/ViewModels/OrchestratorFeedViewModel.swift`
  - `Sources/App/AppState+Orchestrator.swift`
  - The `OrchestratorChatSurface` file and its `EmbeddedChatWiring` entry
  - The tests and shots that the spec's "Desktop and phone tests that go with their views" lists for the Mac
- Modify:
  - `WorkspacePane` gets a hand-written `init(from:)`, and `WorkspaceView` loses `.console`.
  - The header capsule becomes Session | Board.
  - `AgentToolsContract` and `AssistantToolSurface` lose `.orchestrator`.
  - `WatchmanChat.swift` receives `turnOriginArgs`, moved from `OrchestratorChatSurface`.
  - `AppState`: the console state goes. `openWatchmanConsole()` stays until Task 4, temporarily pointing at the Inbox's Watchman entry.
  - `OrchestratorFeedQueries.swift` stays until Task 4, but its `now`, `conversationID`, messages, actions and coach reads go.

**Interfaces:**
- Produces: `WorkspacePane` without `.console`. Decoding `{"console":{}}` or an unknown key gives `.board`. `turnOriginArgs` is available from `WatchmanChat`.

- [ ] **Step 1: Write the failing test** `WorkspaceLayoutTests.testConsoleDecodesToBoard`. Decode `{"console":{}}` and `{"someFuturePane":{}}` as `WorkspacePane`, and assert that both are `.board`. Also decode a whole saved layout that holds a console tab, and assert that the other tabs survive.
- [ ] **Step 2: Run it.** `make test-swift FILTER=WorkspaceLayoutTests`. Expected: FAIL (the decode throws today).
- [ ] **Step 3: Implement** `WorkspacePane.init(from decoder: Decoder) throws`. Read the single key. Map the known keys as the synthesized code did. Map `console` and unknown keys to `.board`.
- [ ] **Step 4: Delete** the console views, view model, surface and capsule segment, and move `turnOriginArgs`. Fix `WorkbenchHeaderControlsTests` (the capsule has two segments), `AgentToolsContractTests` (no `testOrchestratorMatchesGo`), `AssistantToolSurfaceTests`, `EmbeddedChatEngineTests`, `WorkbenchesViewModelRouteTests` (delete `testWatchmanRouteShowsConsole`) and `WorkbenchesViewModelSessionsTests`.
- [ ] **Step 5: Run the tests.**
  - `make test-swift FILTER='WorkspaceLayoutTests|WorkbenchHeaderControlsTests|AgentToolsContractTests|AssistantToolSurfaceTests|EmbeddedChatEngineTests|WorkbenchesViewModel'`
  - `make lint-swift`
  - Expected: PASS.
- [ ] **Step 6: Commit** `refactor(watchman): remove the project console tab on the Mac (#3058)`.

### Task 4: Mac — the journal back in the Inbox, with merge cards

Depends on: Task 3.

**Files:**
- Create:
  - `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanOwnerMerge.swift`
  - `WatchtowerDesktop/Sources/Views/Inbox/WatchmanMergeCard.swift`
- Modify:
  - `WatchmanJournalQueries.swift` (`ownerMerges`, `homeNight`)
  - `WatchmanItem.swift` (`WatchmanNightCounts.merges`)
  - `WatchmanJournalCopy.swift` (`homeRowParts`)
  - `OrchestratorMergeCardText.swift`, so that it takes `WatchmanOwnerMerge`
  - `WatchmanJournalViewModel.swift` (`merges`, `allWaiting`, `merged(itemID:anyway:)`, deps `merged`)
  - `WatchmanJournalView.swift`, where the cards render first under Waiting
  - `ActionStripView.swift`, where the Inbox entry shows `WatchmanJournalView` and `WatchmanWaitingView` is deleted
  - `AppState+Watchman.swift`: the deps' `merged` goes through `watchman.merged`, as `AppState+Orchestrator` did
  - `AppState`, `AppState+Home`, `WatchmanCenter.openJournal`, `WatchmanArmControl` and `WatchmanSidePanel`: `openWatchmanConsole()` → `openWatchmanJournal(session: Int64?)`
  - `WatchmanSessionView.swift`: `WatchmanLegacyPane` gets a `Journal ›` link
  - `WatchmanHomeRow`
- Delete: `OrchestratorFeedQueries.swift` and `OrchestratorFeedQueriesTests` (the merge cases move first).
- Test: `WatchmanJournalQueriesTests`, `WatchmanJournalViewModelTests`, `WatchmanHomeRowTests`, `WatchmanJournalCopyTests`, `LiveSlack01GuardTests`, and a new design shot `watchman-journal-merge` in `Tests/DesignShots/`.

**Interfaces:**
- Produces:
  - `package struct WatchmanOwnerMerge: Identifiable, Equatable, Sendable`. Fields: `itemID: Int64`, `sessionID: Int64`, `targetID: Int64`, `workbenchID: Int64`, `folder: String`, `since: Date`, `card: Card?` (nil = malformed JSON, which gives the placeholder card) and `ask: String`. The nested `Card` has `pr: Int`, `prURL: String?`, `base: String`, `branch: String`, `title: String`, `hasCI: Bool` and `notLandedAt: Date?`. The fields mirror `api.OrchestratorMergeCard`, and the JSON keys are the same.
  - `WatchmanJournalQueries.ownerMerges(_ db: Database, workbench: Int64?, session: Int64?) throws -> [WatchmanOwnerMerge]`.
  - `WatchmanNightCounts.merges: Int`.
  - `AppState.openWatchmanJournal(session: Int64?)`.

- [ ] **Step 1: Move the query tests and write the failing ones in `WatchmanJournalQueriesTests`.**
  - Move the `OrchestratorFeedQueriesTests` merge cases here, including the malformed-card case, which expects `card == nil`.
  - `testOwnerMergesFollowScope`: two workbenches with one merge each. Assert that `workbench: A` gives only A's merge and `nil` gives both.
  - `testOwnerMergesFollowSession`: assert that `session: S` gives only S's merge.
  - `testHomeNightCountsMerges`: two open merges and one settled. Assert `merges == 2`.
  - `testHomeNightMergesWithoutNight`: no decisions tonight and one merge. Assert that the result is non-nil and that `merges == 1`.
- [ ] **Step 2: Write the failing tests in `WatchmanJournalViewModelTests`.**
  - `testMergeReadFailureShowsRetry`: the reader throws. Assert that `phase == .failed` and `merges.isEmpty`.
  - `testMergedFailureKeepsCard`: the deps' `merged` throws. Assert that `actionError != nil` and the card is still in `allWaiting`.
  - `testMergesListedFirst`: assert that the first element of `allWaiting` is the merge.
  - `testSettledElsewhereLeavesAndLateTapIsQuiet`: the item is settled before the tap, and `merged` returns normally. After the reread, assert that the card is gone and `actionError == nil`.
- [ ] **Step 3: Write the failing tests in `WatchmanHomeRowTests` and `WatchmanJournalCopyTests`.**
  - `testJournalOpensInboxJournal` (replaces `testJournalOpensConsole`): Journal › calls `openWatchmanJournal(session: nil)`.
  - `testReadFailureShowsNoMergeCount`: the read throws. Assert that the row is in its failed state and shows no merges part.
  - In `WatchmanJournalCopyTests`, assert that `homeRowParts` gives `"1 merge waits for you"` for one merge, `"3 merges wait for you"` for three, and nil for zero.
- [ ] **Step 4: Run them.** `make test-swift FILTER='WatchmanJournalQueriesTests|WatchmanJournalViewModelTests|WatchmanHomeRowTests|WatchmanJournalCopyTests'`. Expected: FAIL.
- [ ] **Step 5: Implement.**
  - `ownerMerges`: the console `merges` SQL, moved (`state IN ('queued','deciding') AND owner_merge_since IS NOT NULL`, the folder pinned at queue time), plus the workbench and session filters.
  - `homeNight`: reads it in the same read.
  - `WatchmanMergeCard`: extracted from the deleted console view, with the same buttons (**Open PR**, **I merged it** / **Check again**, **Settle anyway**).
  - `openWatchmanJournal(session:)`: selects the Inbox's Watchman entry and sets `WatchmanJournalViewModel.session`. Every caller passes its session; Home passes nil.
  - The legacy pane's `Journal ›` calls it with its session.
- [ ] **Step 6: Add the design shots**, light and dark:
  - `watchman-journal-merge`: a night with one merge card and one Waiting card.
  - `watchman-home-merges`: the Home row with 4 decisions, 1 unsure and 2 merges.
  - `watchman-legacy-journal`: the goal-less `WatchmanLegacyPane` with its `Journal ›` link.
- [ ] **Step 7: Update `LiveSlack01GuardTests.testReaderList`**: `OrchestratorFeedQueries.swift` comes off the list. `WatchmanJournalQueries.swift` stays off, because it reads no chat text.
- [ ] **Step 8: Run the tests.**
  - `make test-swift FILTER='WatchmanJournal|WatchmanHomeRow|LiveSlack01Guard|DesignShot'`
  - `make lint-swift`
  - `make desktop-shots DESKTOP_SHOTS=<scratch>`, then look at the three new shots against the mockup `docs/design/mockups/watchman-one/index.html`.
  - Expected: PASS, and the card shows first under WAITING FOR YOU.
- [ ] **Step 9: Commit** `feat(watchman): journal back in the Inbox with merge cards (#3058)`.

### Task 5: Mac — Project setup without the console

Depends on: Task 3. It runs in parallel with Task 4.

**Files:**
- Modify:
  - `WatchtowerDesktop/Sources/App/AppState+Watchman.swift:60`: `watchmanCenter.openProjectSettings` today navigates to `WorkbenchRoute(projectID:, pane: .watchman)` — the console. It becomes `workbenchesViewModel?.openProjectSetup(projectID: workbench, section: .watchman)`. This one closure serves the session panel's `Project ›` link (`WatchmanSessionView.swift:103`), the arm sheet's project-settings button (`WatchmanArmSheet.swift:255`) and `WatchmanCenter.swift:1285`.
  - The `WorkbenchRoute` pane `.watchman` (a stored route or a deep link) maps to the Board pane plus the setup sheet, the same way.
  - The workbench header ⋯ menu (`WorkbenchHeaderControls.swift`) keeps `Project Setup…`.
  - `ProjectSetupScreen` drops the first-run "Two things for …" card if it lives there.
- Test: `ProjectSetupScreenTests`, `WorkbenchHeaderControlsTests`, `WorkbenchesViewModelRouteTests`, and a new `WatchmanProjectLinkTests` (`WatchtowerDesktop/Tests/WatchmanProjectLinkTests.swift`).

- [ ] **Step 1: Write the failing tests.**
  - `WatchmanProjectLinkTests.testProjectLinkOpensSetupSheet`: calling the wired `openProjectSettings(wb)` leaves the selected pane as it was (not a console/watchman pane) and sets the page screen to Project setup with section `.watchman`. Fails today (it routes to `.watchman`).
  - `WorkbenchesViewModelRouteTests.testWatchmanRouteOpensSetup`: a route with pane `.watchman` shows Board and opens the setup sheet. Fails today (it shows the console).
  - `WorkbenchHeaderControlsTests.testMoreMenuHasProjectSetup`: the ⋯ menu has `Project Setup…` and its action opens the setup sheet. It may already pass — it is a regression pin, not a red test.
- [ ] **Step 2: Write the failing test** `ProjectSetupScreenTests.testNoFirstRunCard`: the first-run card is never produced, whatever the setup state.
- [ ] **Step 3: Run them.** `make test-swift FILTER='ProjectSetupScreenTests|WorkbenchHeaderControlsTests|WorkbenchesViewModelRouteTests|WatchmanProjectLinkTests'`. Expected: the two routing tests and `testNoFirstRunCard` FAIL; `testMoreMenuHasProjectSetup` may PASS (pin).
- [ ] **Step 4: Implement** the routing above, then remove the first-run card and any strip-gear leftovers.
- [ ] **Step 5: Run the tests** again with Step 3's filter (all four suites), then `make lint-swift`. Expected: PASS.
- [ ] **Step 6: Commit** `refactor(watchman): Project setup lives in the ⋯ menu only (#3058)`.

### Task 6: Phone — drop the Watchman segment, merge cards on Sessions, gear into the switcher

Depends on: Task 2.

**Files:**
- Delete: `WatchtowerMobile/Sources/Features/Workbench/Watchman/{WatchmanSegmentView,WatchmanSegmentModel,WatchmanSegmentContent}.swift`, and `WorkbenchWatchmanSegmentTests`, keeping `ProjectSetupPageTests`.
- Create:
  - `WatchtowerMobile/Sources/Features/Workbench/Watchman/WatchmanMergeCardView.swift`, moved out of the segment
  - `ProjectSetupPolicy.swift` next to `ProjectSetupPage`, holding `policyOff` moved from `WatchmanSegmentView`
  - `WatchtowerMobile/Tests/WorkbenchSessionsMergeCardsTests.swift`
  - `WatchtowerMobile/Tests/WorkbenchViewSwitcherTests.swift`
- Modify:
  - `WorkbenchView.swift`: no `.watchman` segment; merge cards above Sessions; the switcher menu gets `Project Setup…`; the gear leaves the toolbar.
  - `WatchmanChatClient`: only the `watchman.merged` tap stays.
  - Kit: the `orchestratorChat` slice kind, `ActionEffectKinds`, `OrchestratorFeed` (no Now, Message, Action or Coach), and `OrchestratorActParams.Command` = `merged` only.
  - `NotDeliveredModel`: no console labels.
  - `WatchmanShots`: drop the console frames; redraw `watchman-merge-cards` on Sessions.
  - `SliceKindTests`, `TuneKindsTests`, `hub_contract_cases.json`.

**Interfaces:**
- Consumes: the hub kinds from Task 2 (`orchestrator_feed`, `orchestrator_setup`).

- [ ] **Step 1: Write the failing tests in `WorkbenchSessionsMergeCardsTests`.**
  - `testCardsShownAboveSessions`: a feed record with one merge gives one card, before the session rows.
  - `testNoFeedNoCards`: no record gives no cards, and the sessions list is unchanged.
  - `testTapSendsMerged`: the tap sends `watchman_act` with command `watchman.merged` and the item id.
  - `testTapNotDeliveredKeepsCardAndShowsLine`: the send fails as not delivered. Assert that the card is still there and that the `NotDeliveredModel` line uses the `watchman.merged` label.
- [ ] **Step 2: Write the failing test** `WorkbenchViewSwitcherTests.testProjectSetupItemOpensSetup`: the switcher menu has `Project Setup…`, and choosing it routes to `ProjectSetupPage` for the current workbench.
- [ ] **Step 3: Run them.** `make mobile-test MOBILE_FILTER='WorkbenchSessionsMergeCardsTests|WorkbenchViewSwitcherTests'` (OS=26.4). Expected: FAIL.
- [ ] **Step 4: Implement and trim** following the files list.
- [ ] **Step 5: Run the tests.**
  - `make kit-test FILTER='SliceKindTests|TuneKindsTests|OrchestratorFeedMergeTests|OrchestratorWatchmanItemTests'`
  - `make mobile-test MOBILE_FILTER='WorkbenchSessionsMergeCardsTests|WorkbenchViewSwitcherTests|ProjectSetupPageTests|NotDeliveredModelTests|WatchmanShots'`
  - `make lint-swift` (it lints `WatchtowerKit`, `WatchtowerMobile`, `WatchtowerInterface` and the Desktop with `--strict`)
  - Expected: PASS.
- [ ] **Step 6: Commit** `feat(iphone): merge cards on Sessions, Project setup in the switcher, no Watchman segment (#3058)`.

### Task 7: Docs

Depends on: Tasks 4, 5 and 6.

**Files:** the spec's "Docs" list: `docs/features/{watchman-orchestrator.md,watchman.md,agent-actions.md,tower-interface.md,go-hub.md,README.md}`, `CLAUDE.md`'s feature line, `docs/guide/features/watchman-tab.md` (delete it and fix the links), the guide pages the spec names, and `docs/inventory/{features.md,agent-browser.md}`.

- [ ] **Step 1: Edit** the pages following `docs/guide/WRITING.md`. `watchman-orchestrator.md` becomes a short "removed by #3058" note with a where-it-went table, and its old body moves under a History heading.
- [ ] **Step 2: Check the links and the guide.** `grep -rn "watchman-tab.md\|project console\|Watchman tab" docs CLAUDE.md`. The only hits left are history lines. Run `go test ./docs/guide`. Expected: PASS.
- [ ] **Step 3: Commit** `docs(watchman): one Watchman — console removed (#3058)`.

### Task 8: Land after #3014 if it is in main first, then the gate

Depends on: Tasks 1–7.

- [ ] **Step 1:** Run `git fetch origin`, then check with `git branch -r --contains origin/wt/3014-watchman-chat-parity origin/main` and the merged-PR list whether #3014 is in main.
- [ ] **Step 2: If it is,** `git merge origin/main`.
  - Resolve each modify/delete conflict on a console file by deleting the file.
  - Repair the goal-chat code it changed (`ai_query_compose.go`'s goal branch, `tools.go`, `chatstore`), so that it builds without the console.
  - Do not edit `chat_tree.go` or migrations 00235–00237.
- [ ] **Step 2b: If it is not,** do nothing here (the spec's rule); the PR lands first and #3014 rebases onto it.
- [ ] **Step 3: Run the full gate in the background:**
  - `make test`, `make test-swift`, `make lint-all`
  - `make mobile-test` (OS=26.4)
  - `scripts/leak-check.sh`
  - `go test ./cmd/...`
  - Name `TestBeginOrchestratorTurn_WatchmanGoal` and `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` in the report.
  - Expected: all green.
- [ ] **Step 4: Commit** the merge resolution, if there is one.
