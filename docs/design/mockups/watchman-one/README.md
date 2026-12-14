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
| Setup card, Project setup rows (`WatchmanSetupCardView`, `WatchmanSettingsView`) | the setup card at the top of the segment | — |
| Now, Confirm cards, Undo, Clear | yes | — |

## Proposal

**There is one Watchman, and it lives on the session.** The project console goes away: the header tab on the Mac, the Watchman segment on the phone, and the orchestrator chat. The strip button **Watchman** and the session's Watchman view stay as they are.

Each thing that only the console has moves to a place that already exists:

| Console-only thing | New place |
|---|---|
| Project setup | Header ⋯ → **Project Setup…** (already there) and the "Project" link in the session view (already there). The strip gear goes with the tab. |
| First-run card "Two things for <name>" | The top of a handed session's Watchman view, while the project has no merge choice. The hand-over is when the question matters. |
| Merge-is-yours card | The Inbox, as a Watchman entry "waiting for you". The Inbox already keeps exactly the Watchman items that wait for the owner (D12 of #2731). The session may be finished by then, so its view cannot host the card. Phone: the top of the workbench's Sessions list, using the same card component the segment draws today. |
| The twin's decisions | The session view's **Progress** (already there). **Journal** in the chip menu and Home's **Journal ›** open that view instead of the tab. A session handed over without a goal gets the same Progress list in its plain pane. |
| Now | Dropped. The goal chat's report every 2 h (#3048, session #485) replaces it, per goal. |
| Coach suggestions | Dropped from the feed. The Analytics pane already lists them with Accept / Decline. |
| Project chat (orchestrator) | Dropped. Hand-over and take-back stay on the strip button; columns, workflow and settings stay in Project Setup; start, stop and message stay in the goal chat; move a target on the board. Undo and Confirm cards go with the chat. |
| Phone Project setup | A **Project setup** row in the phone's workbench screen (the built `WatchmanSettingsView`, which no screen mounts today apart from the segment's card). |

The header capsule becomes **Session | Board**, so a single "Watchman" is left on screen: the session's.

Other options, one line each:
- *Rename them* ("Project" and "Watchman"): cheap, but two chats would still steer the same sessions.
- *One Watchman tab, project at the root and the goal as its focus*: this needs a new list-and-chat layout, and two chat engines would still sit behind one screen. It is more UI than it removes.

## Migration and compatibility

- **Old console chats.** The `chat_conversations`/`chat_messages` rows with `context_type='orchestrator'` stay in the database. They get no migration and no UI; nothing reads them. Dropping them is a later cleanup, if ever.
- **Orchestrator tables** (`orchestrator_now`, `orchestrator_undo`, the 00225 trust seed) stay in place without readers in v1. This means no table rebuild and no risk for a file that is open in an older app.
- **`internal/orchestrator` package.** The goal chat's tools live here (`tools_sessions.go`, `tools_close.go`, `access.go`, `GoalToolGrants`), so the package stays. Only the console's pieces go: `ai query --compose orchestrator`, the `orchestrator` surface and its prompt, the Now refresher, feed, setup chat tools, undo and the `orchestrator.*` tower commands. The goal chat keeps running on the `watchman` surface.
- **Hub slices.** `orchestrator_feed` and `orchestrator_chat` are no longer published, and the hub deletes the stale ones on its next publish. `orchestrator_setup` stays, because the phone's Project setup reads it. A new slice `watchman_merge_cards-<wb>`, or the existing feed's merge kind under the setup slice (the spec picks), carries the merge cards to the phone. `watchman_act` stops accepting `orchestrator.undo/confirm/clear/now_refresh` and answers `unsupported`. An older phone build shows an empty Watchman segment and can still merge through the card's CLI path on the Mac. The phone ships with the release, so there is no long overlap.
- **Mac layout state.** A saved `WorkspacePane.console` or `WorkspaceView.console` decodes to `.board`, so an old window restore never lands on a dead tab.
- **Deep links.** `AppState.openWatchmanConsole()` is renamed and opens the session's Watchman view. With no session, it opens the Inbox's Watchman entries.

## Guard tests touched (names are exact; the spec gives each one's fix)

- **AGENT-04** (`docs/inventory/agent-actions.md`): the `orchestrator` narrow-surface row goes. `TestNarrowSurfaces_Pinned` loses one surface and `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` is unchanged. **Removing a surface from a closed set is an inventory change: this ask is the owner's approval.**
- **AGENT-07**: `TestAgent07_OrchestratorTrustIsSeedOnly` stays (the seed stays). `TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly` goes with the Confirm command, and the inventory notes the removal.
- **WATCHMAN-04**: the orchestrator amendment (a project's orchestrator acts only on armed sessions) becomes moot for the console. Its goal-chat half stays. `TestWATCHMAN03_OrchestratorAnswerIsNotASource` stays, because `answer_ask` stays in the goal chat.
- **WATCHMAN-09** `TestHandOver_WithoutReviews` ("every origin, the orchestrator's too"): the orchestrator origin goes and the other origins stay.
- **BROWSER-04** `TestBROWSER04_WatchmanChatRefusesGrant`, `…RefusesSignin`, `…CheckErrorFailsClosed`: they stay. They guard the shared `answer_ask`.
- **LIVE-01** `LiveSlack01GuardTests.testReaderList`: `OrchestratorFeedQueries.swift` leaves the list.
- **MCP** `TestMCP_NoWatchmanSettingsWrite`: the `internal/orchestrator/commands.go` allowance goes once `orchestrator.setup` moves under `watchman.settings`.

## Coordination

- **#3014 (session #457)** is chat parity. Its console-chat half becomes unnecessary, and the goal-chat half stands. #457 has been told to hold the console part until this ask is answered.
- **#3048 (session #485)** is the 2-hour report. It goes into the goal chat, and it is what replaces Now. #485 has been told.
