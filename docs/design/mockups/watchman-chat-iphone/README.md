# Watchman chat on the iPhone: its own screen

Sections A–E are approved (ask #3439). Section F and the missing Stop during a check were added after that, for the choices E–H in 6.5 of `docs/superpowers/specs/2026-12-29-watchman-manager-design.md`. No app code is written yet. Open `index.html` in a browser. All data is a neutral sample.

"Today" is drawn from the app's code. Sizes come from the code and from usual system heights (status bar, keyboard), not from a phone screenshot, so the line counts are close, not exact.

## The three problems

1. **Almost no chat is visible with the keyboard open.** The goal card and the field keep their height, so only the chat shrinks. "Jump to latest" lies on the text because no space is kept for it. The header running into the buttons is not explained: the code gives only a guess, and we have not reproduced it. The new screen has only the goal line above the chat, and a test holds that layout with the keyboard open.
2. **A sent message is processed for a very long time.**
3. **The sent text shows again after the send.**

Causes of 2 and 3 were read from the code. Nothing was timed on a real phone or Mac.

- **Cause of 2.** The time goes on the Mac: it starts a process and prepares the whole prompt before it confirms the message, and the phone says only "Sending…". If Watchman is answering or on its own check, the message first waits on the phone (a check can hold the chat for up to 15 minutes). We do not know which of the two you saw.
- **Cause of 3.** The bubble appears at once, but the field keeps the same text until the Mac confirms. A test proves that both show at once; that this is what you saw is likely, not proven. A queued text also returns to the field if the answer fails or you leave the chat.

## The proposal

| | Today | After |
|---|---|---|
| A. Screen | Goal card and chat share the session screen | The session screen keeps the card and gets a row "Chat with Watchman". The chat opens as its own screen, with the goal as one line; a tap on the line opens the goal sheet |
| B. Keyboard open, small phone | About 4 lines of chat | About 10 |
| B. Keyboard open, regular phone | About 7 lines | About 13 |
| C. Jump to latest | A wide button on the text | A small round button at the right, in its own strip, so it covers nothing. The strip takes two lines and shows only when you scroll up |
| D. After a send | Text in the bubble and in the field | Text in the bubble only. The app keeps a copy until the Mac confirms; if the send fails, the text is back in the field with the error line |
| E. Slow send | "Sending…" until the answer starts | "Sending…", then "Received", then "Thinking…". During Watchman's own check a line says "Watchman is finishing a check. It answers you next." |
| F. A message that waits on the Mac | It waits on the phone; Edit and remove are there | It waits on the Mac, with "Take back" on the phone that sent it (choice G). A sixth message, a late failure and a message that waited too long each have their own line |

Section F draws the recommended options. What changes with another one:

| Frame of section F | Needs | With another option |
|---|---|---|
| waiting, this phone | E (a), G (a) | G (b): the same frame without "Take back" |
| waiting, your second phone | E (a), G (a) | G (b): the frame falls away, both phones look the same |
| a sixth message; the Mac could not start it | E (a) | the same with every F, G and H |
| it waited too long | E (a) | the same frame with every F; only the time after which it shows changes: 10 min on the way or 30 min on the Mac with F (b), 10 min in all with F (a), the new limit with F (c) |

With E (b) section F falls away. Not drawn, text only (spec, 6.3 and 6.4): the line about a model that is not available, and what choice H adds — with (a) one line on the session screen, with (b) another text in the frame "it waited too long".

## Where the real code changed the drawing

- **A.** Today the chat is not inside the goal sheet; it is the session screen itself, under the goal card. So the new row is on that screen. The "Latest in the journal" card, which an empty chat shows today, moves there too.
- **C.** The Mac uses the same chat view. The new button is for the iPhone only.
- **E, typing row.** The app's typing row is "Thinking…"; the drawing keeps it.
- **E, during a check.** The phone cannot tell a check from any other answer; the Mac must send one new field. The message also waits on the phone today, so "It answers you next" is true only if the Mac takes the message at once. The page draws that, and a smaller variant next to it.

## Not in it

- **A faster answer.** The Mac now saves and confirms a text message before it prepares the prompt, so "Received" comes sooner and you can close the app. The answer itself takes as long as today.
- New settings, changes to the goal sheet, the Progress screen or the ⋯ menu, and any change to the Mac app's chat.

## Choices for you

Answered as recommended (ask #3439). The open ones, E, F, G and H, are in the spec, 6.5.

1. **What opens when you tap a session that Watchman runs?** (a) The session screen with the goal card and the chat row, as drawn. (b) The chat at once: one tap less, but the progress is then one tap away. Recommended: **(a)**.
2. **A message sent during Watchman's own check.** (a) The Mac takes it at once and answers after the check; you can close the app. (b) It waits on the phone as today, with a plain line; smaller to build, but the chat must stay open. Recommended: **(a)**.
3. **The word when the Mac has the message.** (a) "Received". (b) "Tower picked it up", the words other phone chats use today. Recommended: **(a)**, changed in the shared text so that all chats say the same.

## For the build

- **CHAT-01** (`docs/inventory/chat.md`): the field after a send does not change it; the Mac taking a message at once does (choice E of the spec, 6.5). The draft stays in the model until the Mac confirms; only the view hides the part that is on its way. Its guard `testChat01DraftStaysUntilApplied` must pass untouched. Text typed while a send is on its way must show and stay, as today.
- **CHAT-04, WATCHMAN-04 and WATCHMAN-06**: no sentence changes (spec, 6.5). Any change to a guard goes to the owner first.
- "Received" needs `tune_turn` in `ReceivedEchoKinds` (`internal/hub/actions/dispatcher.go`); the check line needs a field in the `tune_feed` record.
- Tests in the area: `ChatComposerProvisionalTests`, `ChatComposerQueueTests`, `ComposerFieldStateTests`; on the phone `InboxTuneSheetTests`, `ChatSendTests`, `ChatSendRecoveryTests`, `ChatKeptDraftTests`, `WatchmanModeTests`, `WatchmanModeShots`, `TuneChatPaneRoutingTests`, `ChatReadingPlacePhoneTests`; on the Mac `ChatReadingPlaceMacTests`, because the chat view is shared; in Go `internal/hub/actions`, `internal/hub/slices/sources` and `internal/chatengine`.
