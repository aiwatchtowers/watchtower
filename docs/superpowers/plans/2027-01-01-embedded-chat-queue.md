# Embedded chats on the Mac: send while the assistant answers

**Goal:** in every embedded chat on the Mac (Watchman, Tune, task, spec review, "Not clear?", code questions, automation editor, setup and connect assistants) a message sent while a turn runs waits in a queue and goes when the turn ends, as in the main chat. The phone already does this and is not touched.

**Why:** `EmbeddedChatEngine.send` refuses while `isBusy`, and `EmbeddedChatComposer` does not set `sendWhileStreaming`.

**Model:** the main chat's `ChatComposerModel` queue (`docs/features/unified-chat.md`, "Send while the assistant answers").

## Approaches

1. **A queue in `EmbeddedChatEngine`** (picked). One place covers every surface; the engine already owns the turn's end, the draft mirror, quotes and files.
2. Reuse `ChatComposerModel`. It is tied to the `chat.sock` engine's echoes and client keys; the embedded chats run one process per turn and would need a second transport.
3. A queue in the view. It dies with the view, while an engine outlives it.

## Rules

- **R1. Who queues.** Only the composer's `sendDraft`. A programmatic `send(...)` is refused while busy, as today. An edit of an old message is never queued. Blank text, a tray still loading, `holdsTurns()` and unread history refuse as today.
  An app-written prompt (a task brief, a next-step button) is programmatic too, also when it goes through the field.
- **R2. When.** A composer send queues when a turn is busy, when the turn is held elsewhere, or when messages already wait.
- **R3. Order.** One message per turn, in order, and the next only after a complete reply. The head takes the collected follow-ups with it; a follow-up starts nothing by itself while messages wait.
- **R4. A message owns its quotes and files.** They leave the composer at the press. Quotes and files of a request not yet `started` belong to that request and never join a queued message.
- **R5. Back to the field.** Stop, a failed or not-started turn, a cancelled queued turn, `spec.willSend` = false at the drain, and `shutdown` put every waiting message back in order, ahead of what is typed: text, quotes, files. During an edit they go into the kept draft (`draftBeforeEdit`, `quotesBeforeEdit`), not into the edit.
- **R6. `willSend` runs at the drain**, when the turn starts; `ownSends` counts once, at the press.
- **R7. Held elsewhere.** `setTurnHeldElsewhere(false)` drains on every call, with or without a transition. A queued head refused with `conversation_busy` stays at the front on a surface with a follower (`spec.compose != nil`); elsewhere it returns to the field with the banner. A direct send that loses the race behaves as today.
- **R8. Mirror.** One `syncMirror()` writes the unsent texts (in flight before `started`, then waiting) under the chat's key, or clears the key when there are none. `started` rewrites the remainder. Quit keeps the mirror; `rekey` moves it.
- **R9. Lifetime.** `hasPendingWork` is true while messages wait, so the engine is not swept. Words, quotes or files in the field keep it too (`hasUnsentInput`), in the sweep and in the targets' tab eviction. Nothing drains while quitting. `beginEditing` is refused while messages wait.
- **R10. Screen.** Send works during a turn (not in an edit); `QueuedMessagesView` above the field with Edit and Remove. Stop shows with an empty field, and Esc stops. A surface with its own Esc (close the panel) shows a small Stop in the status line while a turn runs, because with text in the field the round button is Send; a review thread's field has one too, because Esc needs the focus in the field. With an empty field the round button is Stop and the small one only keeps its line, so the composer does not move at the first letter. While a file attaches or the surface holds its turns, a filled field shows Send, off, never a Stop under the pointer; a file claimed by a turn not started yet is no content of the next message. A surface that hides the composer sends nothing meanwhile (the connect assistant in `busy` and `failed`): the waiting texts go back to the draft, and the next run's field gets that draft, unsent. Edit puts the message back in the field; Remove discards it and its files. While messages wait on an idle engine (another process holds the turn), the actions the engine refuses are off on the screen too: Retry, Regenerate, Edit of an old message, the version switcher and "Hand to Claude" (`isTurnRunning` and `offersRetry` in `EmbeddedChatView` take `waiting` into account). A question card's submit (`sendFixedText`) is not refused in silence, and Stop can be reached.

## Failure paths

| Path | What happens | Task, test |
|---|---|---|
| The process dies mid-answer | Turn fails, queue returns to the field (R5) | 1, `testAFailedTurnReturnsTheQueueToTheField` |
| Stop | Same | 1, `testStopReturnsTheQueueToTheFieldInOrder` |
| Rows cannot be written for the head | Head and the rest return, mirror cleared | 1, `testAHeadThatCannotBeSavedReturnsTheQueue` |
| `willSend` refuses at the drain | Queue returns | 1, `testWillSendRefusalAtTheDrainReturnsTheQueue` |
| The phone or a Watchman check holds the turn | Messages wait, go on release | 2, `testAMessageQueuedWhileHeldGoesOnRelease` |
| Lock lost between the look and the start | Head stays first, goes at the next look | 2, `testAQueuedHeadThatLosesTheLockStaysFirst` |
| Same, no follower | Head returns with the banner | 2, `testALostLockWithoutAFollowerReturnsTheQueue` |
| The view closes | Engine lives on and drains | 3, `testAClosedChatWithAQueueIsNotSwept` |
| Quit or crash | Mirror restores the texts as a draft | 3, `testARestartRestoresTheQueuedTexts` |
| Crash after the head started | Only the rest is restored | 3, `testStartedKeepsOnlyTheWaitingTextsInTheMirror` |
| Quit while the daemon is down or silent | The quit waits 3 seconds at most for the mirror; what did not land is lost | 3, `testAHeldWriteDoesNotHoldTheQuitBeyondTheLimit` |
| A mirror write fails | It goes again, with the value of that moment, with the next mirror write and once at quit; no timer | 3, `testAFailedClearGoesWithTheNextWrite`, `testTheQuitTriesARefusedTextOnlyOnce` |
| The texts are over one request (1 MiB) | The leading whole messages that fit are saved and the rest is logged; the queue in memory keeps all | 3, `testOnlyTheLeadingTextsThatFitAreSaved` |
| A chat is deleted with no engine loaded | Its row is cleared by key | 3, `testClosingATabThatWasNeverOpenedClearsItsUnsentText`, `testADeletedContextWithNoEngineClearsItsRows` |
| A crash during `rekey` | The moved row is replaced in one write, so it is never gone between two | 3, `testAForgottenKeyIsNotWrittenAgain` |
| The connect panel stops taking questions (`busy`) with messages waiting | They go back to the draft at once; no turn starts | 4, `testBusyReturnsTheWaitingWords`, `testATurnEndingWhileBusyStartsNoWaitingMessage` |
| Retry or Start in the connect panel makes a new engine | The old draft is in the new field, unsent; Close drops it | 4, `testRetryKeepsTheWordsOfTheFailedRun`, `testStartAfterCancelKeepsTheWordsUntilClose`, `testATypedStartIsCarriedIntoTheNextRun` |
| The connect run's own `Start` is withdrawn from its slot wait (composer's Cancel or Stop, the panel's Cancel) | The request is marked as the app's (`send(appWritten:)`): its text goes neither to the draft nor to the mirror; the owner's words come back | 4, `testCancelAndStopInTheSlotWaitReturnOnlyTheCustomersWords`, `testTheStartPromptNeverReachesTheField` |
| A fifth target chat opens while an idle one holds unsent words | That one is not evicted | 3, `testNeverEvictsAContainerWithUnsentWords` |
| A recording turns private | Its chat's saved text is cleared, engine or not | 3, `testTurnedPrivateClearsTheSavedUnsentText` |
| A re-key while the old key's legacy default is not moved yet | The default goes once the write under the new key lands | 3, `testARekeyedLegacyDraftGoesOnceTheNewKeyIsWritten` |
| A review thread's turn is stopped, fails or is refused with messages waiting | The words go to the thread's own draft in the step that returns them, ahead of what is typed there | 4b, `testStoppingAThreadReturnsItsQueueToTheThreadsDraft`, `testAFailedThreadTurnReturnsItsQueueToTheThreadsDraft`, `testARefusedThreadTurnReturnsItsWordsToTheThreadsDraft` |
| The thread is folded or its review closes with a message waiting | The message goes, as in every closed chat; if the turn fails, the words stay in the chat (the sweep keeps it) until the thread is drawn again | 4b, `testAClosedReviewSendsItsWaitingMessage`, `testAClosedReviewLeavesItsReturnedWordsForTheNextDrawer`, `testAFoldedThreadTakesItsReturnedWordsWhenItIsDrawnAgain` |
| The review opens again while the earlier one's turn runs | With the result unchanged, the waiting message goes on the context it was written for; with the result changed, the words return to the field of the open thread. Then the thread is read | 4b, `testAReopenedReviewLetsTheEarlierWaitingMessageGo`, `testAReopenedReviewSendsTheWaitingMessageWhenItsResultIsTheSame`, `testAReopenedReviewReturnsTheWaitingMessageWhenItsResultChanged` |
| A relaunch with a message waiting in a thread | The thread's field has the texts, unsent | 4b, `testARelaunchPutsTheWaitingTextsInTheThreadsDraft` |
| The result changes while a message waits, in the queue or for a free slot | On an open screen it is not answered against the old one: the words return to the field. With the review closed it goes, as above | 4b, `testAWaitingMessageComesBackWhenTheResultChanged`, `testAMessageWaitingForItsSlotComesBackWhenTheResultChanged` |
| A surface stops taking messages while one waits for its slot or through a hold | The message and the ones behind it return to the draft, the slot goes to the next chat in the gate, and follow-ups go without it | 4b, `testAHeadRefusedAtItsSlotComesBackAndTheNextChatGoes`, `testFollowUpsOfAHeadRefusedAtItsSlotStillGo`, `testAHeadRefusedAfterAHoldComesBack`, `testAPressedMessageIsNotAskedAtItsSlot`, `testAWaitingMessageGetsNoSlotWhileBusy` |
| The review closes, or shows another ask, with words in a thread's field | The app keeps them until it quits; the thread's field has them when the review opens again | 4b, `testReturnedWordsOutliveTheDrawer`, `testReturnedWordsStayWithTheirAskWhileTheDrawerShowsAnother`, `testASentDraftDoesNotComeBack` |
| A review is over with words in a thread's field | They go when the next review opens; changes asked for keep them for the next round | 4b, `testADraftGoesWithItsReview`, `testEndedReviewsReadTheLastAskOfTheChain` |
| The Stream Deck's Approve with words kept in a closed review | They hold nothing back; once a screen shows that review again they count as unsent | 4b, `testADiscussionsKeptWordsDoNotHoldAPressBack`, `testKeptWordsCountOnlyWhileTheirReviewIsOpen` |
| A re-run drops the item | The thread has no field: its unsent words show above, read only, also in a thread with no message | 4b, `testAnOrphanedThreadShowsItsUnsentWords`, `testAKeptDraftShowsOnTheItemTheNextRoundDropped`, `testAKeptDraftOfAThreadWithoutMessagesIsListedOnceItsItemIsDropped` |
| A kill between the stored owner row and the clear | The text shows again as a draft (accepted) | none |

**Known limits.** Files and the quotes' link to a message are lost on a restart, as today for a queued turn. A message waiting for a turn held elsewhere goes only while a view shows the chat, because only the view looks at the lock.

## Writers and races

- `waiting`: the main actor only (composer press, Edit, Remove, drain, return). Settle and Stop race on the main actor: the first one to settle the turn decides; a turn settles once.
- `chat_queued_drafts` for a key: the engine's `syncMirror()`, and the center's clear when a deleted chat has no engine. One write at a time with each key's latest value; the last one wins. The phone does not write Mac keys.
- A review thread's draft (`SpecReviewThreadCenter.threadDrafts`, one entry for each thread, read through `SpecReviewModel.threadDrafts`): the owner's keystrokes, the clear after a send that was taken, and the words the engine returns (Stop, a failed or refused turn, Edit on a waiting row, a relaunch), and the removal of reviews that are over (`dropEndedDrafts`). All on the main actor; returned words go ahead of what is typed, so none replaces another. Two screens on one thread share the entry: the last change wins. The one that drew the thread or pressed last shows the returned words in its field. Like the typed draft of every embedded chat, they live in memory: a quit after they came back loses them.
- The conversation's turn lock: the Mac's `ai query`, the hub's phone turn and the Watchman check. The lock decides; the loser writes no rows (CHAT-01, `conversation_busy`) and R7 applies.
- Conversation rows: the process that holds the lock.

## Guard tests

Stay unchanged and green: `testBlankOrBusySendsAreRefused` (it calls `send`, not `sendDraft`), the queue, stop, mirror and refusal tests in `EmbeddedChatEngineTests`, `EmbeddedChatEngineBranchTests`, `EmbeddedChatEngineQuoteTests`, `EmbeddedChatEngineAttachmentTests`, `EmbeddedDraftMirrorTests`, `InboxTuningPanel{Compose,Follow,Ownership}Tests`, `TargetChatViewModelTests`, `ReviewerCenterTests`, `CodeQuestionCenterTests`, `WatchmanChatToolsTests`, `AskExplainModelTests`, `ChatReaderSignalsTests`, `ChatComposerQueueTests`. CHAT-01 is extended, never weakened. A non-guard view test that asserts Send off during a turn may change in Task 4 and is named in the report; any other red test stops the task and comes back to the controller.

## Tasks

Tasks 1 to 3 share `EmbeddedChatEngine.swift`, so they run one after another. TDD; `make test-swift FILTER=...` for the touched classes only; SwiftLint on changed files.

### Task 1: the queue in the engine
**Weight:** hard. **Depends on:** none. R1 to R6, R9 (without the sweep).
- Files: `EmbeddedChatEngine.swift`, `EmbeddedAttachmentTray.swift`, a new `EmbeddedChatQueue.swift` if it keeps the engine smaller; new `Tests/Core/EmbeddedChatEngineQueueTests.swift`.
- The engine publishes the waiting messages and has `removeWaiting(id:)` and `editWaiting(id:)`. The tray can set files aside, take them back and discard them.
- Tests: the four of the table, and `testSendsDuringATurnGoOneByOneInOrder`, `testAProgrammaticSendIsStillRefusedWhileBusy`, `testAQueuedMessageLeavesTheStartingTurnsQuotesAndFiles`, `testQueuedFilesGoWithTheirMessage`, `testRemoveDiscardsTheFiles`, `testEditPutsTheMessageBackInTheField`, `testReturnedTextGoesAheadOfTheTypedText`, `testTheHeadTakesTheFollowUps`, `testAnEditIsNotQueued`, `testQueueReturnedDuringAnEditGoesIntoTheKeptDraft`, `testNothingDrainsWhileQuitting`.

### Task 2: a turn held elsewhere
**Weight:** hard. **Depends on:** Task 1. R7. An idle engine with waiting messages becomes possible here: `sendHidden`, `startFirstTurnIfEmpty`, `selectBranch`, `retry`, `regenerate`, `releaseWhenIdle` and `CodeQuestionCenter.handToClaude` check only `isBusy`; each gets a decision and a test where it can jump the queue. `beginEditing`'s refusal while messages wait (R9) is proved on that idle engine.
- Files: the engine; `InboxTuningChat.swift` and `WatchmanChat.swift` only if their follow loop needs it. `InboxTuningChat.followTurns` calls `setTurnHeldElsewhere` twice per look, the first with `held && !isStreaming`: no drain may start between the two while the turn is really held.
- Tests: the three of the table, and `testRepeatedReleaseDrainsOnce`.

### Task 3: close and restart
**Weight:** hard. **Depends on:** Task 2. R8, R9.
- Files: the engine, `EmbeddedChatCenter.swift`, the draft mirror.
- Tests: the three of the table, and `testRemoveUpdatesTheMirror`, `testRekeyMovesTheQueuedTexts`, `testQuitKeepsTheMirror`.

### Task 4: the screen
**Weight:** mechanical. **Depends on:** Task 3. R10.
- Files: `EmbeddedChatView.swift`, `QueuedMessagesView.swift` (a light public row type: id, preview, is sending; the main chat and the phone keep their look), view tests.
- Tests: `testSendWorksWhileTheAssistantAnswers`, `testTheQueueShowsWithEditAndRemove`, `testSendIsOffInAnEditDuringATurn`, `testStopShowsWithAnEmptyField`, `testActionsAreOffWhileMessagesWaitOnAnIdleEngine`, `testACardsAnswerIsNotRefusedInSilenceWhileMessagesWait`, `testAFilledFieldKeepsAStopWhereEscIsTheSurfaces`, `testTheSmallStopWaitsForTheRoundButtonToBecomeSend`, `testASlotWaitOffersCancelAndStop`, `testSendStaysSendWhileAFileAttaches`, `testSendStaysSendWhileTheSurfaceHoldsItsTurns`, `testAClaimedFileIsNothingToSend`, `testTheStartPromptNeverReachesTheField`.

### Task 4b: spec review threads
**Weight:** hard. **Depends on:** Task 4. The thread has its own composer and draft (`threadDrafts`) and calls `engine.send`, so it gets neither the queue nor the screen of Task 4.
- Files: `SpecReviewModel.swift` (`sendToThread`, `stopThread`), `SpecReviewThreadView.swift`, their tests.
- The owner's typed message queues; the model's own sends do not.
- Each thread has its own conversation, so its own engine, queue and mirror row (`SpecReviewThreadKey.contextID` has the item's key): a returned text cannot reach another thread. Several screens can share that engine (an earlier drawer and the reopened one).
- The engine calls `onDraftReturned` in the step that puts words back in `draft`, not on a quit or a shutdown. The screen that drew the thread last moves them into `threadDrafts` (`claimThread`, `takeReturnedWords`), so `stopThread` needs no save and restore. Its `sendsWaiting` applies the rules of `sendToThread` at the drain, and again when a message that waited for a slot gets it.
- The drafts live in `SpecReviewThreadCenter`, which lives as long as the app, as the Fix fields do: the drawer makes a new model at each load.
- A conclusion's `concluding` mark ends in the step its turn ends, because the next turn has started before the waiting task runs again.
- The view follows R10, the small Stop included (`ChatComposerBar`). Esc is Stop while something runs or waits; else it stays the drawer's.
- Tests: in `SpecReviewThreadQueueTests`, the ones of the table and `testAThreadMessageQueuesWhileTheReviewerAnswers`, `testWaitingWordsComeBackToTheirOwnThread`, `testAMessageBehindAConclusionIsNoConclusion`, `testEditAndRemoveOnAThreadsWaitingMessages`, `testAThreadsFieldSendsWhileTheAssistantReplies`, `testAThreadsFieldOffersNoStopWhileTheReplyIsWrittenDown`, `testAThreadKeepsAStopWhileItsFieldHasText`, `testTwoScreensOnOneThreadShareItsDraft`, `testAThreadShowsItsWaitingMessages`.

### Task 5: documents and the gate
**Weight:** mechanical. **Depends on:** Task 4b.
- `docs/features/embedded-chat.md`, `watchman.md`, `unified-chat.md`, `docs/features/README.md` if its summary changes, the guide page, a changelog line for CHAT-01 in `docs/inventory/chat.md`; `go test ./docs/guide`.
- Then the full gate once, a PR into main, merge on green.

## Decisions

- Every embedded chat on the Mac, not only Watchman: ask #3544.
- Only composer sends queue; programmatic ones are refused as today: recorded in the session, by the author.
