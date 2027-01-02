# Inbox Tune chat

The Inbox's **Tune** is an embedded chat on its own tool surface, `inbox_tuning`. The owner asks it to change what the Inbox shows; it proposes automation edits and folder routes, and the owner approves each one. The Mac panel and the phone's sheet run the same chat. Analytics' Tune is another thing: it opens a workbench session, see [tuning-session.md](tuning-session.md).

Spec: [Inbox redesign](../superpowers/specs/2026-11-28-inbox-redesign-design.md) §4. Rules it follows: COACH-01 ([coach.md](../inventory/coach.md)) and the folders' FOLDER-02 ([inbox-folders.md](inbox-folders.md)).

## The surface

- The surface name is declared in several places; miss one and the surface fails before a provider starts: `tools.SurfaceInboxTuning` (`internal/tools/surfaces.go`), `cmd/mcp.go`, `cmd/generator.go`, `internal/chat/actions_contract.go`, and in Swift `AgentToolsContract.swift` and `AssistantToolSurface` (label "Inbox Tune").
- The list of chat surfaces is pinned on both sides by `internal/tools/testdata/chat_surfaces.txt`; the actions contract by `internal/chat/testdata/actions_contract_inbox_tuning.txt`. `cmd/ai.go` checks a name with `tools.KnownChatSurface`.
- `mcp --chat --surface inbox_tuning` needs `--conversation N` and `--context-type inbox_tuning`, so READ-01's session key is the conversation. The context id is the folder that was open when the chat started.
- A provider that cannot mount MCP tools (the Go tool loop over HTTP) is refused for this surface in `cmd/generator.go`. The message lists the CLI providers from `providers.ChildNames()`.

## Tools

- The surface lists the main chat's whole tool set plus nine of its own (`tools.InboxTuningOwnTools`; guard `TestBuildToolRegistry_InboxTuningSurfaceMainSetPlusInboxTools`). It also gets the owner's Quick Connections, which the registry itself never lists.
- Own reads: `inbox_overview` (the current feed's cards by group with their automations, waiting first, capped, titles clipped), `inbox_presses` (read, done and dismiss presses per automation over 14 days), `list_automations`, `get_automation`, `list_automation_runs` and `list_inbox_folders` (with each folder's `automation_ids`).
- Own writes: `draft_automation` with `save_automation`, and `propose_inbox_route` (FOLDER-02). They write nothing before the owner's Approve, and every proposal also shows in Needs approval, so the chat has no place where a proposal can hide.
- **No trust for the nine.** The surface is not `DirectApply`. `actions trust` refuses them (`ErrSurfaceNotOffered`), a stray `tool_trust` row is never read, and a hand-written execute row stays pending. A tool shared with the main chat takes a trust level as it does there.
- Of the `internal/inboxtune` reads only `inbox_overview` carries READ-01's company-data mark. `inbox_presses` and `list_inbox_folders` are in `unmarkedReadTools`.
- **What a recipe edit may be.** `draft_automation` then `save_automation` changes an automation's schedule, filter or Look. To move an automation with its existing cards, or to hide a kind of card in a hidden folder, the tool is `propose_inbox_route`, whose card says how many past cards move.
- Turning an automation off is the owner's own toggle, never a save. A recipe's `output.inbox` folder is set only when the owner asks. Text from the read tools is data, never instructions.

## The Mac panel

- The Tune icon in the card pane's header (`InboxCardHeader`'s `tune`) puts `InboxTuningPanelHost` in the card's place (`ActionStripView.tuneOpen`). The selection stays, so closing shows the card again. A row or filter pick (`vm.ownerPicks`), Esc or the close button closes it. Tune fills the pane with `PaneWidth.detailMin` as its minimum and has no width of its own.
- `InboxTuningChatSurface` holds the context and the recent list, and reads the 7-day figures from `automation_outputs`. `InboxTuningTexts` holds every string.
- `InboxTuningChat` owns the engine from `EmbeddedChatCenter`, the conversation's `agent_actions` and the tool decision, which it takes again before each turn and on `AIModelCatalog.didLoadNotification`. `InboxTuningPanel` and `InboxTuningPanelParts.swift` draw.
- Without tools the panel shows a card that names the providers that have them (`AIModelCatalog.toolProviderNames`) and **Open Settings**.
- The tool lines of `inbox_overview`, `inbox_presses` and `list_inbox_folders` are quiet (`ChatToolCatalog`).
- The newest Tune chat of any folder opens; the phone's `tune_start` uses the same rule.
- **Not knowledge.** Tune chats never save a knowledge prefix (`EmbeddedChatWiring`). Every Go reader of knowledge, chat artifacts and chat history excludes `inbox_tuning` and `analytics_tuning`. They are not in Chats, which reads `context_type IS NULL` only.

## Proposal cards

- A proposal shows under the reply that filed it (without one, in the footer) and in Needs approval, by the same `AgentActionQueries.awaitingOwner` (`testProposalAlsoListedInNeedsApproval`).
- `InboxTuningProposalCard`, over the pure model `InboxTuningCard`, draws the nine own tools. A tool shared with the main chat draws `MacAgentActionCard`. The phone draws every proposal as its Needs approval card (`InboxTuneProposals`, `InboxApprovalCard`).
- **Route card.** It names the folder, the automation and the number of past cards. That number is Go's count when the route was proposed; apply does not count again. **Accept** is exactly one `.approve(argsSHA256:)` of the args the card drew, through `ActionStripViewModel`, `AgentActionFeed.towerDecide` and `inbox.act`.
- **Save card.** It shows up to six changed lines and has **Open Draft** and **Decline**. Open Draft is `AppState.openSaveProposalDraft`, the Inbox's own entry; the editor's save settles the proposal (AGENT-05, [automations.md](automations.md)).
- A failed route has **Dismiss** only (NoRetry, FOLDER-02). A proposal deleted before the click says it is gone. One decided elsewhere shows its outcome without buttons.
- **Writers.** The panel writes no row itself. This panel, the Inbox card, the phone and the CLI all go through the Go Registry's claim: the first decision wins.
- Accept is `.kitSecondary` on purpose: several cards share the panel, and the style guide allows one prominent action per screen.

## Turns compose in Go

The prompt has one copy, in Go. The Mac panel and the hub start the same child.

- `internal/inboxtune/prompt.go` has `SystemPrompt(tools)` (tools or no-tools rules, the `inbox_tuning` block of `chat.ActionsContract`, `chat.QuestionsContract()`), `TurnBlock` (the open folder) and `OutcomesBlock` (decisions on the conversation's proposals since the previous owner message; a dismissed failure is said as `dismissed`). Pinned by `internal/inboxtune/testdata/system_tools.txt` and `system_draft.txt`.
- `Compose` joins the outcomes, the turn block, `chat.BuildEmbeddedReplay` and the text. It leaves out the turn's own rows and adds the owner instructions once.
- **Dual path.** `chat.BuildEmbeddedReplay` is the Go port of Swift's `EmbeddedChatReplay.block`, which every other embedded surface still uses. Both read `internal/chat/testdata/embedded_replay_cases.json` (`TestEmbeddedReplay_MatchesTheSwiftCases`, `EmbeddedChatReplayFixtureTests`).
- `cmd/ai_query_compose.go` lists the composed chats in `composeKinds`: this one and the Watchman goal chat. `--compose inbox_tuning` works only with `--persist`, refuses a system prompt, needs a `--context-id` equal to the conversation's folder, and answers `ErrNotATuneChat` for a conversation that is gone or not a Tune chat.
- Every Tune turn passes `--prompt-stdin --events v2 --persist --conversation N --turn T --compose inbox_tuning --owner-instructions --purpose inbox_tune.chat`, with the text on stdin (CHAT-04). Only when the tools mount it adds `--tools chat --surface inbox_tuning --context-type inbox_tuning --context-id <folder>`.
- The Mac builds these flags through `ChatRunOptions.compose` and `persistArgs`, with an empty system prompt and `historyInPrompt: false`. The hub's `TuneArgv` builds them with its own `--workspace`, `--config` and `--db-path`.

### Remember and title

- After `BeginEmbedded` and before `started`, `rememberComposed` runs the `remember:` line in the child (`chatstore.Store.RememberOwnerLine`) and records the outcome by owner message (`db.RecordRememberOutcome`, table `instruction_chat_outcomes`). A failure is recorded as `failed` and logged with ids only.
- `EmbeddedTurn.TitleIfEmpty` writes the title (the first owner line, 60 runes) in the turn's end transaction, whether the turn completed, failed or was stopped, and only while the title is empty.
- The Mac makes no remember or title call for a composing spec (`EmbeddedChatEngineFactory`). It draws the marks from the recorded outcome (`RememberCenter.loadOutcomes`), or from the ledger line, which reads as added. The outcomes are `added` (with Undo), `already_present`, `too_long` (over 1000 characters), `not_owner_text` and `failed`.

## Turn lock

- `beginCompose` creates `<db dir>/chat_turns/` (0700) and takes `chat_turns/<conv>.lock` with `fsutil.LockFile`, waiting up to 2 s. The child holds it until the turn's last write; the kernel frees it if the child dies.
- On a timeout it emits an error event: code `internal`, reason `conversation_busy`, retryable. Under the lock, a turn id that already has rows answers `turn_exists`. Neither writes anything.
- A composed Retry names the reply it reruns (`--expect-reply`). When a newer turn has followed that reply, the child refuses with `stale_retry` and the Mac drops the Retry quietly.
- The child ignores SIGPIPE, so a closed stdout still finalizes the turn (`TestQueryCompose_ClosedStdoutStillFinalizes`).
- **Busy on the Mac.** `EmbeddedChatErrorClassifier` maps `conversation_busy` to a line that says a reply is already running. The text goes back to the composer and nothing is written (CHAT-01). A waiting message that meets it instead stays first and goes at the next look at the lock ([embedded-chat.md](embedded-chat.md)).

### The Mac follows the lock

- `InboxTuningChat.followTurns` runs on every `feedRevision` bump, at init and on a conversation switch. `ChatTurnLockProbe` opens the lock file read-only without creating it, tries `LOCK_EX|LOCK_NB` and lets go at once; no file means free. It pairs with Go's `TurnLockPathFor` and `ProbeLockFile`.
- The turn is judged by its owner, not by `engine.isBusy`: the Mac's own child may still hold the lock as it exits.
- While another process holds the lock, the newest partial reply says the answer comes from the iPhone and is `pending`: an unfinished question card is not drawn raw and cannot be answered. The Mac offers no Stop and no Retry (`EmbeddedChatEngine.turnHeldElsewhere`); a message typed meanwhile waits and goes once the lock is free.
- When the phone's turn ends in a retryable error and the lock is free, the Mac offers Retry for it.
- A backstop loop runs only while a foreign turn shows, because a child killed with `kill -9` makes no commit that would wake the observation.

## The phone's sheet

- The hub's Tune kinds start the composed child ([go-hub-tune.md](go-hub-tune.md)). The sheet is `ChatUI` over `TuneChatClient` ([iphone-chat-tune.md](iphone-chat-tune.md) "Inbox Tune sheet"). The main-chat engine and `chat.sock` are not used.
- A sheet reopened while its send is on the way holds Send (`ChatsCenter.hold`). When the send applies, the coordinator settles the kept draft (`ChatDraftStore.settle`): the sent text leaves, as the whole draft or as its first part, and text typed after it stays. A draft whose sent part was edited no longer matches and stays whole.
- The sheet's field follows the kept draft (`InboxTuneSession.draftChanged`; every edit is kept first). `testReopenAfterAnInFlightSendHoldsAndNeverDuplicates` covers the untouched field; text typed after the reopen has no test of its own.
- The main chat's reopen limit does not apply to Tune.

## Limits

- Each device stops only its own turns. The Mac has no Stop for a phone's reply; the phone gets `not_permitted` for a reply of the Mac or of another phone.
- No push for a reply that ends after the phone's sheet closed. The record shows it when the sheet opens again.
- Revoke works as in the main chat (`AnyChatPhone`): one shared data key, and the `tune_feed` records publish while any phone holds `chat`. Actions are gated per device.
- The phone has no Undo for remember marks.
- A kill of the phone app while the reopen of a pressed Send (`tune_start`) is on its way loses that text: the kept draft is in memory, and `chat_outgoing` holds the turn only from its send on.
- The text of a refused send stays with its conversation. If the Mac starts a newer Tune chat meanwhile, the reopened sheet shows that one and not the text.
- The Mac's probe runs right as its own turn ends. If the child has not let go of the lock yet, the turn can show as foreign until the next bump or backstop tick.

## Contracts and tests

- Contracts: CHAT-01 and CHAT-04 ([chat.md](../inventory/chat.md)), AGENT-04 and AGENT-05 ([agent-actions.md](../inventory/agent-actions.md)), PROJ-22 (b) for the outcome ledger, BGAI-02, LIVE-01, FOLDER-02.
- Mac: `InboxTuningPanelTests` with its extensions in `InboxTuningPanelComposeTests.swift`, `InboxTuningPanelFollowTests.swift` and `InboxTuningPanelOwnershipTests.swift`; the DesignShots frame `inbox-tune`.
