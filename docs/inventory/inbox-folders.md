# Behavior Inventory — Inbox folders

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when changing how the Inbox menu's folders are written,
> deleted or routed, or how Needs approval picks and draws its cards, read
> this file first. Any proposed change that would
> break a guard test or remove a contract must be raised as a question
> before touching code.

**Module:** `internal/inboxfolders/`; `internal/inboxtune/` (FOLDER-02, the Tune chat's route tool); Needs approval's cards: `internal/inboxfeed/` (`approvals.go`, `Build`); the Mac draws them from `inbox.feed` (`InboxTowerEntries`)
**Last full audit:** 2026-11-06 (FOLDER-02 added 2026-12-01)

## FOLDER-01 — Deleting a folder never deletes content

**Status:** Enforced

**Observable:** Deleting an Inbox folder removes that folder's row and nothing else, in one compare-and-set write on the tree's revision. Its child folders move to its parent, appended after the parent's children in their own order (their subtrees move with them); the automations routed to it are routed to the parent; the artifacts placed in it explicitly (`automation_outputs.folder_id`) are placed in the parent. No folder below it, automation, route or artifact is deleted, and the write reports how many folders, automations and artifacts it moved. A moved child whose title equals, ignoring case, a title among its new siblings is renamed with " (2)", " (3)"… (cut to fit 60 characters, slug unchanged) and reported; the delete is never refused for it. The root (Inbox) and Needs approval cannot be deleted. A stale revision writes nothing.

**Test guards:**
- Guard: `internal/inboxfolders/folders_test.go::TestFolder01_DeleteMovesContentsUp`
- Supporting: `internal/inboxfolders/folders_test.go::TestDelete_EmptyFolderMovesNothing`, `TestDelete_TitleClashIgnoringCaseRenamesMovedChild`, `TestDelete_TitleClashChainsNumbers`, `TestDelete_TitleClashRenameKeepsTheCap`, `TestDelete_AtMaxDepthChildrenMoveUpOneLevel`, `TestDelete_Refusals`, `TestWrites_StaleRevisionWritesNothing`

**Why locked:** A folder is the owner's arrangement of the Inbox menu, not a store of items (STRIP-02). If deleting a folder took its contents with it, tidying the menu would silently lose artifacts and stop automations from showing anywhere the owner looks; moving everything up one level keeps every item reachable and the delete safe to press.

**One-time exception (2026-12-31, approved by the owner in ask #3265):** the fresh start after the quiet start update deletes the owner's folders and the routes together with the Inbox cards in them, once, in one transaction (INBOX-11, [inbox-pulse.md](inbox-pulse.md)). It is no folder delete: it does not go through `internal/inboxfolders`, moves nothing up and raises the tree's revision once. The root and Needs approval stay, and so do the automations, whose next cards go to the main Inbox. Every delete by the owner, before and after it, keeps the contract above; its guards are unchanged.

**Locked since:** 2026-11-06

## FOLDER-02 — An agent-proposed route runs only on the owner's Approve

**Status:** Enforced

**Observable:** The Inbox Tune chat (`inbox_tuning`) can propose sending an automation's cards to a folder with `propose_inbox_route` (`internal/inboxtune/tools_route.go`). The tool itself writes nothing but one pending `agent_actions` row (its `tool` is `propose_inbox_route`; there is no kind column): `inbox_folder_routes`, `inbox_folder_state.revision` and every card's placement are unchanged by the call. It is `AlwaysAsk` (no trust level, `DirectApply` or stray `tool_trust` row ever runs it) and `NoRetry`: a failed route is never applied a second time, its card offers **Dismiss** beside "Ask Tune to propose it again." and never **Retry**, and a dismissed failure no longer waits (`db.AwaitingOwnerClause`, ask #1971). Only the owner's Approve of that row routes: the approved action calls `inboxfolders.Store.Route` in the applying process, as other approved actions run their tools, with the folder tree's `revision` the proposal pinned (`expect_revision`, the same compare-and-set as `watchtower inbox folders route`), so a stale revision fails the action with sub-project B's conflict copy and writes nothing; a pending, rejected or failed row never routes. The `inbox folders route` CLI stays refused under every agent marker (`refuseUnderAgent`). The proposal is refused for Needs approval's automation, for a target the automation already goes to and past the folder cap, and its card says how many past cards move (a card the recipe placed with `output.inbox` `folder` stays).

**Test guards:**
- Guard: `internal/inboxtune/tools_route_test.go::TestFolder02_RouteToolWritesNothing`
- Guard: `internal/inboxtune/tools_route_test.go::TestFolder02_RouteRunsOnlyOnApprove`
- Guard: `cmd/inbox_folders_test.go::TestFolder02_RouteRefusedUnderAgent`
- Supporting: `internal/inboxtune/tools_route_test.go` (`TestFolder02_ApprovedRouteRunsInProcess`, `TestInboxRouteAction_StaleRevision`, `TestInboxRouteAction_PastCardsCountedAndExplicitStay`, `TestInboxRoute_TrustCannotBeExecute`, `TestInboxRouteAction_FailedRouteIsDismissed`, `TestInboxRoute_ProposalRefusals`, `TestInboxRoute_NotOnOtherSurfaces`), `internal/tools/registry_noretry_test.go` (`TestApply_NoRetryStaleReadDoesNotReRunAFailedRow`, `TestApply_NoRetryFailedRowRefusedBeforeClaim`, `TestDismissFailed_OnlyAFailedNoRetryRow`), `internal/inboxfeed/act_approval_export_test.go::TestRetryAction_NoRetryToolFailedIsUnsupported`, `cmd/inbox_tuning_surface_test.go` (`TestBuildToolRegistry_InboxTuningSurfaceMainSetPlusInboxTools`, `TestBuildToolRegistry_NoRetryToolsMatchFixture`), Swift `AgentActionCardDecisionTests.testFailedRouteOffersDismissNotRetry` and `InboxApprovalModelTests.testFailedRouteOffersNoRetry`.

**Why locked:** A folder route moves an automation and its existing cards, so a chat that could route on its own would rearrange the owner's Inbox, and could hide a kind of card, with nothing to see; the owner's Approve on a card that says what moves is the only consent (the COACH-01 spirit for the Inbox). Running in the owner's process with the pinned revision keeps the write on the same compare-and-set as every other folder write, so a stale proposal loses instead of overwriting, and never retrying keeps a stale revision from being replayed.

**Locked since:** 2026-12-01 (owner approval: ask #1898, the Inbox redesign spec §4)

## APPROVAL-01 — An open approval is always on screen, a closed one never

**Status:** Enforced

**Observable:** Needs approval draws every open approval — an `agent_actions` row that waits on the owner (`db.AwaitingOwnerClause` and its Swift twin `AgentActionQueries.awaitingOwnerClause`, the Inbox badge's own predicate: pending or failed, never a failed row the owner dismissed, whatever its tool) and every due reminder (`status='pending' AND remind_at <= now`) — read in the same one read of the tower's `inbox.feed` (`internal/inboxfeed`) as the folder. Each is drawn by the `needs-approval` recipe's card only while all four hold: the `approval-cards` feature is on and the built-in is not stopped (`disabled_reason` empty), its latest finished run succeeded, its living card `action:<id>` / `reminder:<id>` exists, and that card's `written_at` is at or after the approval's last change (an action's latest of `created_at`, `decided_at`, `applied_at`; a reminder's latest of `created_at`, `remind_at` — Go's `OpenApproval.ChangedAt`). Otherwise today's native card draws it (`MacAgentActionCard` over `ChatUI.AgentActionCard`, `SaveAutomationProposalPane`, the reminder card), so an approval never waits on a run, a failed, stopped, capped (more than 50) or behind run never hides one, and a new one shows at once (native above the recipe's cards). The built-in's cards are drawn only through the open approvals they show: a card whose approval is closed (decided, applied, dismissed, done, gone) is drawn in no folder and counted in none, whatever the run did, even before the run removes it.

**Test guards:**
- Guard: `internal/inboxfeed/approval01_test.go::TestApproval01_NativeCardWhenRecipeOff`
- Guard: `internal/inboxfeed/approval01_test.go::TestApproval01_NativeCardWhenBehind`
- Guard: `internal/inboxfeed/approval01_test.go::TestApproval01_ClosedNeverDrawn`
- Supporting: `internal/inboxfeed/approvals_test.go` (more than 50, mixed order, settled rows uncounted), `internal/db/approvals_all_test.go`, the parity cases `internal/inboxfeed/testdata/inbox_feed_cases.json` (`approvals_*`), `internal/inboxfeed/strip_test.go::TestStrip02_RefreshIsAPureRead` (STRIP-02)

**Why locked:** Approvals are the one place the assistant waits on the owner before it acts. If the recipe-drawn view could hide an open approval (off, failed, behind) the action would wait unseen; if it could show a closed one, the owner would approve or dismiss something already decided. Reading the records at render time, in the same read as the folder, and falling back to the native card keeps Needs approval exactly the set of open approvals whatever the built-in did.

**Locked since:** 2026-11-08

## Changelog

- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **FOLDER-02** guard name corrected; no guard relaxed.
- 2027-01-01 (contract text check, #4178; owner approval: ask #3551): **APPROVAL-01** text only: the rows and the folder come in one read of the tower's feed (since 2026-11-17, ask #1368), not of the Swift view model; no guard relaxed.
- 2026-12-31 (quiet start Task 10; owner approval in ask #3265): FOLDER-01 has a one-time exception, the fresh start (INBOX-11). The contract's text and its guards are unchanged, and so are FOLDER-02 and APPROVAL-01.

- 2026-12-06 (Home with switches, #1198; owner ask #1079, D13, C17): the Inbox list folds waiting rows older than 7 days under "Older than 7 days · M" at the end of Waiting for you **under All only**, never under Needs approval, Waiting for me or a folder. APPROVAL-01 is intact: Needs approval still draws every open approval on screen, and `Approval01Tests` run unchanged. The group header still counts every waiting row; only the badge counts New.

- 2026-12-01 (Inbox redesign Task 18, #2427; spec `docs/superpowers/specs/2026-11-28-inbox-redesign-design.md` §4, owner approval ask #1898): FOLDER-02 added — an agent-proposed folder route (`propose_inbox_route`, the Inbox Tune chat) writes nothing until the owner's Approve, then routes through `inboxfolders.Store.Route` in the owner's process with the proposal's revision; the `inbox folders route` CLI stays refused under every agent marker; `AlwaysAsk` and `NoRetry` (a failed route is dismissed, never retried). FOLDER-01 and APPROVAL-01 unchanged by it; Tune is the new writer of `inbox_folder_routes` beside the CLI, the indexer's seed and a folder delete.

- 2026-11-30 (Inbox redesign Task 18, #2427; owner-approved 2026-11-30 (ask #1971): a dismissed failed row no longer counts): the "waits on the owner" predicate (`db.AwaitingOwnerClause`, Swift `AgentActionQueries.awaitingOwnerClause`, and the strip's `fetchStrip`) leaves out every failed row with a `dismissed_at`, whatever its tool. Before, only a dismissed `claude_ai_connector_call` left it; Dismiss now also stamps a failed `propose_inbox_route` (a `tools.Tool.NoRetry` tool, `Registry.DismissFailed`), which has no Retry. A dismissed failed row is closed: off the badge, Needs approval's count and drawing, Home's Waiting on you and the strip's waiting group (it sorts into the strip's terminal tail by `dismissed_at`). Strengthening, no guard relaxed: `TestApproval01_ClosedNeverDrawn` adds a dismissed failed action and asserts it is not drawn and counts nowhere (it fails on the old clause); `internal/db/approvals_all_test.go::TestReadNeedsApprovalTx_SpansEveryAutomation` now asserts a dismissed failed row is not open (it asserted the old rule); new `AgentActionQueriesTests::testDismissedFailedRowNoLongerWaits` and `internal/inboxtune::TestInboxRouteAction_FailedRouteIsDismissed`.

- 2026-11-17 (#1170 Task 11d-a, spec `2026-11-15-mobile-inbox-design.md` §4.1/§5.3, owner approved in ask #1368): APPROVAL-01 re-pointed to Go. The Mac lists Needs approval from `inbox.feed` (`inboxfeed.Build`). The Swift builder (`NeedsApprovalSelection`, `InboxFolderEntries`) and its guards `Approval01Tests` are deleted. The guards are the Go `TestApproval01_*`, which have the same names and meaning; none was relaxed. FOLDER-01's guard was already Go's.

- 2026-11-16 (#1170, the Inbox core in Go, Task 7): Go guards added beside the Swift ones; same meaning; no guard relaxed. `inboxfeed` ports `NeedsApprovalSelection` over `db.ReadNeedsApprovalTx`, which reads the open approvals with `db.AwaitingOwnerClause` (the Swift `awaitingOwnerClause`, moved into `db` as the one "waits on the owner" rule). The Swift guards stay listed until the Swift builder is deleted.

- 2026-11-10 (Inbox builder final review, board #919; owner approval in ask #610): APPROVAL-01 amended — below the open approvals, Needs approval also draws the actions the owner already approved that are still `approved` or `executing` (applied in the background, stuck or still running), natively and uncounted: they are not open approvals, so neither the folder count nor the Inbox badge includes them, and they leave the folder once applied, failed or dismissed. Supporting: `InboxFolderEntriesTests::testNeedsApprovalKeepsApprovedAndExecutingRowsUncounted`.

- 2026-11-08 (Inbox builder B Task 12, board #1400; owner approval in ask #451): APPROVAL-01 added — Needs approval's native fallback and render-time check (`NeedsApprovalSelection`, `InboxFolderEntries`, the `needs-approval` cards taken out of every folder's artifact list in `InboxFolderMenuSnapshot.read`). New guards `Approval01Tests` (three), supporting `NeedsApprovalSelectionTests`, `InboxFolderEntriesTests`.

- 2026-11-06: file created with FOLDER-01, introduced by the Inbox builder's folders (sub-project B, board #1400; owner approval in ask #451).
