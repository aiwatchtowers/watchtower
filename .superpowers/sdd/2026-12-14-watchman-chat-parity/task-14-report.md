# Task 14 report: the model pill in the phone's Watchman goal chat (#3014 D-M5)

Status: DONE. Console parts dropped (ask #2622); choices Claude / Codex / Auto (ask #2574).

Changes (WatchtowerMobile/Sources/Features):
- Inbox/TuneWire.swift: `TuneTurnParams.routing` (key absent without a pick); `TuneFeed.routing` and `.models` (absent from an older tower).
- Inbox/TuneChatClient.swift: the feed's conversation shows the record's pick; `routingCatalog` builds the pill's catalog from `models` (nil for non-Watchman chats or old towers); a Watchman turn carries the composer's routing.
- Chats/ChatSendCoordinator.swift: the tune turn params carry `request.routing` (also in the kept outbox params, so a resend repeats it).
- Inbox/InboxTuneSession.swift: `routing` (shared `ChatRoutingModel`), `syncRouting()` sets the catalog and lets the composer drop a pick once the record reports it (so the Mac's later pick is not overridden).
- Inbox/InboxTuneSheet.swift: `ChatComposerView(routing:)` only in the Watchman (takesFiles) branch and only when `showsPill`. The Draft path is untouched.

Tests (WatchtowerMobile/Tests/TuneChatPaneRoutingTests.swift, 8): pill from models, old tower no pill, pick travels with next turn (and wire shape), Auto goes as auto, pick while a turn is in flight goes with the next turn only, settled pick is let go and the record shows (Mac pick wins), refused routing keeps text + error + pick (CHAT-01), relaunch shows the feed's pick.
Run: mobile-test with TuneChatPaneRoutingTests|WatchmanBranchReviewTests|InboxTuneSheetTests|TuneWireTests|TuneChatPaneTests|TuneChatClientBranchTests on iPhone 17 Pro / iOS 26.4 (temporary sim, deleted): 111 tests, 0 failures. make lint-swift: 0 violations.

Notes: the shared control refuses a pick while a turn runs or a send is on its way (`isBusy`), so "in flight" is covered by a pick carried on the composer; the control itself stays off. The shared menu labels read "Preferred + reserve" for Auto and "Only Claude/Codex" (the shared control, unchanged). No Go, schema or inventory change; CHAT-01 guard unchanged.

## Fix round 1

- Codex 1: `TuneChatClient.turn` takes the composer's pending pick (`pendingPick`) when the request carries none, so Retry and Regenerate send `routing`. Test `testRegenerateCarriesThePendingPick`.
- Codex 3: the carried pick is settled when the hub confirms the turn that carried it (`pickSettled`), not on a feed match; a refusal keeps it. The feed-echo clearing in `syncRouting` is gone. Tests `testConfirmedPickIsLetGoAndTheRecordShows`, `testMacPickInBetweenIsNotOverriddenByTheNextTurn`, `testASendRepeatedAfterARefusalRepeatsTheRouting`; the refusal test is unchanged.
- Minor 1: `testWatchmanTuneFeedDecodesTheGoFixture` asserts `routing` and `models` (`displayName`, `pdf`, `model`).
- Minor 2: the `InboxTuneSheet` doc comment lists "routing pill" for the Inbox sheet and says the Watchman goal chat has it.
- Minor 3: the mid-turn test is renamed `testACarriedPickGoesWithTheNextTurnNotTheOneOnItsWay`, with a comment.
- Minor 4: `testOutboxResendRepeatsTheRouting`.
- Codex 2 (staging a pick mid-turn) not done, per the ruling (D6).
- Found: `TuneChatPaneRoutingTests.swift` was not in the committed `project.pbxproj`, so the round-0 suite never ran. `make mobile-gen` regenerated the project; the suite (now 12 tests) passes.
- Tests: filtered run 122 tests, 0 failures (before the outbox test was added); `TuneChatPaneRoutingTests` alone 12 tests, 0 failures. `make lint-swift` clean.
