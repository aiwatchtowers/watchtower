# One Watchman: drop the project console (#3058)

**Mockup:** https://claude.ai/artifact/FGgjis5ftQCbVxKdGMxYhH (real shots from `make desktop-shots`, the changes marked on them; `index.html` here).

## The problem

Two things are called **Watchman** side by side on one workbench, with the same icon:

- the header tab **Session | Board | Watchman**: the project console (#2731), with the Now paragraph, a feed and a chat with the orchestrator;
- the **Watchman** button on the session strip: it hands the session over, and the handed session's pane becomes the session's Watchman view, with its goal, criteria and goal chat (#2732, #2986).

Since #2986, both chats start, stop, restart and message sessions and answer asks. The owner cannot tell which one to talk to, and says: "maybe the big one isn't needed".

## What each one does today

### Mac

| Capability | Console (tab) | Goal chat (session view) |
|---|---|---|
| Start / stop / restart / message a session, answer an ask, read a session | yes, project-wide | yes, within the goal's session tree |
| Hand a session over / take it back | yes (chat tools) | no (the strip button and its chip menu do it) |
| Goal, criteria, judge, "goal reached" report | — | yes |
| Instruction to Watchman, a line to the agent, close the session | — | yes |
| Files in the chat | refused | yes (#3001) |
| The twin's decisions with OK / Correct… | the feed, folded per session per day | Progress, for its own session |
| Merge-is-yours card (I merged it / Settle anyway) | yes, the only place | — |
| Now paragraph (the project in one paragraph) | yes | — (#3048 adds a report into the goal chat every 2 h) |
| Coach suggestions for the project | yes | — (the Analytics pane already lists them, with Accept / Decline) |
| Project setup: Workflow, Board columns, Watchman settings | the strip gear, the ⋯ menu, chat tools | the "Project" link opens the same sheet |
| First-run card "Two things for <name>" | yes | — |
| Move a target, edit columns or the workflow by chat, Undo | yes | — |

The header ⋯ menu's **Project Setup…** opens the same sheet without the console.

### iPhone

| Capability | Watchman segment (console) | Session screen (goal chat) |
|---|---|---|
| Chat with session control | yes (`orchestrator_chat`, chat grant) | yes (`WatchmanChatView`, `GoalToolGrants`) |
| The twin's log, folded per session | yes (`orchestrator_feed`) | its own session's decision lines in the chat |
| Merge-is-yours card | yes, the only place | — |
| Setup card, Project setup rows (`WatchmanSetupCardView`, `WatchmanSettingsView`; the card was deleted later in #3058) | the setup card at the top of the segment | — |
| Now, Confirm cards, Undo, Clear | yes | — |

## Proposal

**There is one Watchman, and it lives on the session.** The project console goes away: the header tab on the Mac, the Watchman segment on the phone, and the orchestrator chat. The strip button **Watchman** and the session's Watchman view stay as they are.

Each thing that only the console has moves to a place that already exists:

| Console-only thing | New place |
|---|---|
| Project setup | Header ⋯ → **Project Setup…** (already there) and the "Project" link in the session view (already there). The strip gear goes with the tab. |
| First-run card "Two things for <name>" | Not needed: the hand-over sheet already asks who merges before the first hand-over (decision 53, `ErrAutoMergeUnset`). The project goal sits in Project Setup. |
| Merge-is-yours card | The Inbox's Watchman entry, as a **Waiting for you** card, which is what it is; Home's Watchman row counts it. The Inbox already keeps exactly the Watchman items that wait for the owner (D12 of #2731). The session may be finished by then, so its view cannot host the card. Phone: the top of the **Sessions** segment, from the same `orchestrator_feed` slice. |
| The twin's decisions | The session view's **Progress** (already there). **Journal** in the chip menu and Home's **Journal ›** open that view instead of the tab. A session handed over without a goal gets the same Progress list in its plain pane. |
| Now | Dropped. The goal chat's report every 2 h (#3048, session #485) replaces it, per goal. |
| Coach suggestions | Dropped from the feed. The Analytics pane already lists them with Accept / Decline. |
| Project chat (orchestrator) | Dropped. Hand-over and take-back stay on the strip button; columns, workflow and settings stay in Project Setup; start, stop and message stay in the goal chat; move a target on the board. Undo and Confirm cards go with the chat. |
| Phone Project setup | The gear that shows only on the Watchman segment today moves into the workbench switcher menu in the title, under the workbench list. It opens the same Project setup screen, and the Who merges / Goal card shows there. |

The header capsule becomes **Session | Board**, so a single "Watchman" is left on screen: the session's.

Other options, one line each:
- *Rename them* ("Project" and "Watchman"): cheap, but two chats would still steer the same sessions.
- *One Watchman tab, project at the root and the goal as its focus*: this needs a new list-and-chat layout, and two chat engines would still sit behind one screen. It is more UI than it removes.

## Migration and compatibility

- **Old console chats.** The `chat_conversations`/`chat_messages` rows with `context_type='orchestrator'` stay in the database. They get no migration and no UI; nothing reads them. Deleting the workbench still removes them (`TestDeleteWorkbench_RemovesOrchestratorRows`). A turn that is already running when the app updates finishes and is never shown.
- **Orchestrator tables** (`orchestrator_now`, `orchestrator_undo`, the 00225 trust seed) stay in place without readers in v1. This means no table rebuild and no risk for a file that is open in an older app.
- **`internal/orchestrator` package.** The goal chat's tools live here (`tools_sessions.go`, `tools_close.go`, `access.go`, `GoalToolGrants`), so the package stays. Only the console's pieces go: `ai query --compose orchestrator`, the `orchestrator` surface and its prompt, the Now refresher, feed, setup chat tools, undo and the `orchestrator.*` tower commands. The goal chat keeps running on the `watchman` surface.
- **Hub slices.** `orchestrator_setup` stays, because it feeds Project setup on the phone. `orchestrator_feed` stays too: it carries the merge cards and the per-session log. `orchestrator_chat` is no longer published. An older phone build keeps its Watchman segment with the setup card and the log, the way a `workbench_only` phone already sees it today (D25). `watchman_act` keeps `orchestrator.undo/confirm/clear/now_refresh`, but they refuse with `unsupported` once there is no chat, and an old phone shows its usual failure line.
- **Mac layout state.** A saved `WorkspacePane.console` or `WorkspaceView.console` decodes to `.board`, so an old window restore never lands on a dead tab.
- **Deep links.** `AppState.openWatchmanConsole()` is renamed and opens the session's Watchman view. With no session, it opens the Inbox's Watchman entries. (Superseded by the spec: it became `openWatchmanJournal(session:)`, which selects the Inbox's Watchman entry, filtered to the session when there is one.)

## Guard tests touched (names are exact; the spec gives each one's fix)

- **AGENT-04 / AGENT-07** (`docs/inventory/agent-actions.md`): the console's turn path, the `orchestrator` surface and its tools are deleted. Together with what they guard go `TestAgent04_OrchestratorMountsExactlyTheSpecSet`, `TestAgent04_OrchestratorToolSetIsClosed`, `TestAgent04_OrchestratorMountsNoConnections`, `TestAgent07_Orchestrator*` (trust seed-only, Confirm phone-owner-only, undo/clear need Desktop), `TestOrchestratorChat_*` and `TestActionsContract_OrchestratorNamesItsWrites`. `TestNarrowSurfaces_Pinned` loses its `orchestrator` row, and both inventory entries drop their orchestrator paragraphs. `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` is untouched. The Go package stays, because it also runs the goal chat's turn (`TestBeginOrchestratorTurn_WatchmanGoal`). **Removing a surface from a closed set is an inventory change: this ask is the owner's approval.**
- **WATCHMAN-0x**: no assertion is weakened. WATCHMAN-01/03/06 guard the twin and the merge, and both stay. The orchestrator paragraph of the WATCHMAN-04 changelog becomes history. `TestWATCHMAN03_OrchestratorAnswerIsNotASource` stays, because `answer_ask` stays in the goal chat.
- **WATCHMAN-09** `TestHandOver_WithoutReviews` ("every origin, the orchestrator's too"): the orchestrator origin goes and the other origins stay.
- **BROWSER-04** `TestBROWSER04_WatchmanChatRefusesGrant`, `…RefusesSignin`, `…CheckErrorFailsClosed`: they stay. They guard the shared `answer_ask`.
- **Desktop and Kit tests of the console views** go with those views: `OrchestratorFeedQueriesTests` (its merge-card cases move to the Inbox card's tests), the `orchestrator-console-*` shots and the phone `WatchmanSegment*` tests. `OrchestratorFeedMergeTests` and `WatchmanFeedFixture` stay for the merge cards on Sessions.
- **LIVE-01** `LiveSlack01GuardTests.testReaderList`: `OrchestratorFeedQueries.swift` leaves the list.
- **MCP** `TestMCP_NoWatchmanSettingsWrite`: the `internal/orchestrator/commands.go` allowance goes once `orchestrator.setup` moves under `watchman.settings`.

## Coordination

- **#3014 (session #457)** is chat parity. Its console-chat half becomes unnecessary, and the goal-chat half stands. #457 has been told to hold the console part until this ask is answered.
- **#3048 (session #485)** is the 2-hour report. It goes into the goal chat, and it is what replaces Now. #485 has been told.
