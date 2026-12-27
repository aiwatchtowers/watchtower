# The iPhone chat looks like Messenger: bubbles only, actions on a long press

**Board:** #3525 (parent); #3689 (menu), #3690 (bubbles), #3691 (composer and title menu), #3692 (demo, guide, pictures). **Size:** a project, Swift only. **Design approved:** ask #3151. **Mockup:** [docs/design/mockups/iphone-chat-messenger](../../design/mockups/iphone-chat-messenger/README.md).

No behavior contract changes. No Go, wire or database changes.

## Why

The big AI chat on the iPhone is full of buttons: Copy, Edit, Regenerate, Ask about this and a version switcher under messages, a model pill and a project chip over the field. The owner does not need them in sight. He wants the chat to look like Messenger: clean bubbles, and the controls appear when he presses a message.

## Goals

1. No action button stands under a message on the iPhone. A long press on a message opens its actions.
2. The composer is a field, an attach button and one round button. Model and project live in a menu on the chat's title.
3. Every action that exists today can still be reached, by touch and with VoiceOver.
4. The Mac looks and works as before.

**Not in scope:** the Mac; the workbench session chat (its rows only show); reactions, swipe to reply; new actions; what Edit, Regenerate and version switching do.

**Would make this a failure:** an action that can no longer be reached, a long press that also opens a link or presses a card's button, or a waiting approval hidden behind a press.

## Decisions

| Decision | Source |
|---|---|
| Long press opens the actions; nothing under messages | ask #3151 |
| Reply: Copy, Ask about this, Regenerate. Own message: Copy, Edit | ask #3151 |
| Versions: a quiet "Version 2 of 2" line, and Previous/Next version in the menu | ask #3151 |
| Own bubble in the accent colour on the right, reply in a grey bubble on the left | ask #3151 |
| Model and project move to a menu on the title; one round Send/Stop button | ask #3151 |
| Stays in sight: Retry and Continue, approval and question cards, "Worked · N steps", sources, the provider line when something is off | ask #3151 |
| No partial text selection in own messages and code blocks on the phone | ask #3151 |
| Covers the main chat and the Tune and Watchman chats on the phone | ask #3151 |
| The menu is the app's own layer, not the system context menu | own choice, decision 624, after a prototype (#3688) |
| The layer covers the feed and the composer; the navigation bar stays usable | own choice: Back must always work |
| The menu closes when the size of the chat changes | own choice: simpler than moving the bubble, and never wrong |
| The title menu is the system one (`toolbarTitleMenu`) | own choice: it keeps the title, its cutting and its accessibility |
| Only the reply's text and its error stand in a grey bubble; "Worked", cards, sources and the rest stand on the page as today | own choice: matches the mockup, and a card does not blend into a grey bubble |
| In question and approval cards, and in "Worked", only the title lines open the menu | own choice: the cards hold text fields, and a press there must still paste |
| Copy on a failed reply also takes the error's detail | own choice: that text can no longer be selected |
| No hint about the long press in the app; the guide explains it | own choice: the owner asked for less on this screen, and Messenger's users know the gesture |
| While a turn runs the menu keeps Copy and Ask about this, and hides the rest | own choice: the same rule as today's row |

## Approaches considered

- **A. System `.contextMenu`.** Least code. In the prototype a tall reply became a thin strip and disappeared while the menu was up. Rejected.
- **B. `.contextMenu` with our own preview.** The bubble jumped and its text wrapped again. Rejected.
- **C. Our own layer over the chat. Picked.** A blurred cover, a copy of the pressed bubble in its place, the menu under it. In the prototype it passed on iOS 26.4 and 27.2: a press on text, a link, code, a button inside a reply and a tall reply opened only the menu; taps still worked; a drag scrolled.

## What the owner sees

### Messages (#3690)

- Own message: accent bubble, white text, on the right, with an inset on the left. Reply: grey bubble on the left. Both use the phone's design tokens (`Radius.bubble`, `Spacing.hero`), as `DesignSystem/ChatBubble.swift` does.
- "Worked · N steps" stands above the reply's bubble, outside it, as on the mockup.
- Only text stands in the grey bubble. An error is a grey bubble of its own, with Retry and Continue inside. Approval and question cards, artifacts, attachments, sources and marks stand on the page between the bubbles, in the reply's order, and look as they do today. So text before and after a card makes two bubbles.
- A wide table or code block scrolls sideways inside the bubble; the bubble never grows wider than the screen.
- "Version 2 of 2" stands under a message that has versions. It is text, not a button.
- Notices that stand under a row today (`caption`, `captionView`, Watchman's OK/Correct row, Approve all) stay.
- A message on its way (`ChatProvisionalBubble`) has the same bubble and no menu: it has no saved row yet.

### The menu (#3689)

| Item | On | Shown when |
|---|---|---|
| Copy | both | the chat allows copy |
| Ask about this | reply | the chat takes quotes |
| Edit | own | the chat and this message allow it, no turn runs |
| Regenerate | reply | the chat and this message allow it, no turn runs |
| Previous version, Next version | both | there is one in that direction, no turn runs |

- These are today's conditions, taken from `ChatRowActions` and `ChatMessageRow.actionsShown`. A message with no item opens no menu.
- **Where a press works:** anywhere on a message, whichever part of it: its text, an artifact, an error. The pressed part is lifted; the menu is always about the whole message.
- **In question and approval cards the press works on the card's title only:** the question's text, the approval's header line. The rest of the card keeps its own touches: a press in "Other…" or in an approval's editor places the cursor and offers Paste, an approval's text can be selected, buttons and options work as today. There are no exceptions to this, so a reply made of cards alone still has its menu.
- **"Worked" follows the same rule.** Its own line ("Worked · N steps") opens the menu, and so does the one-line headline of each answered action inside it. What an action shows when it is open (its call, its error, Retry, Dismiss) keeps its own touches: its text can be selected and a press there opens no menu, also for a failed action, which starts open. A press on a step's line does nothing; its tap works as today.
- Copy takes the reply's readable text, as today, then the text of an error's detail and of a fallback card, if the reply has them.
- A tap outside, a choice, or VoiceOver's escape gesture closes the menu.
- Ask about this closes the menu and opens today's passage sheet. The sheet belongs to the screen, not to the menu, so it outlives it.
- Retry and Continue stay in the reply as buttons.
- VoiceOver: the same items are custom actions of the message, so no long press is needed. While the layer is up, it is modal.
- The keyboard stays as it was; the layer uses the space above it.

### Composer and title (#3691)

- The button is round: an arrow for Send, a square for Stop. Its accessibility labels stay "Send" and "Stop", its ids stay `chat.composer.send` and `chat.composer.stop`. Which of the two shows, and when it is off, does not change.
- The title of the chat opens a menu: the model choices of today's pill, then Project. A new chat picks its project there; a saved chat shows its project as a line that cannot be pressed. While a turn runs the model choices are off.
- With no model list yet and nothing to choose, the title is plain text.
- The Watchman chat's title offers the model only. Its own two-line header takes the title's place, so there the same menu hangs on the header. The Inbox Tune chat has no model choice today and gets none.
- Over the field, a routing line shows only when there is something to know: the reply came from another provider than the one asked for, the provider lacks something, the fallback card, a failed status, a failed **Use preferred**, and today's two warnings: commands and file edits need Claude (`builtinsNeedClaudeLine`), and claude.ai tools are not available on the fallback provider (`nativeToolsNotice`). "Current provider: …" no longer shows when it is the one asked for. With no line the strip takes no height.

## How it is built

- **Style members with defaults.** `ChatUIStyle` gets `actionsInMenu` (default false), `replyBubble` (default: the content as it is) and `routingInTitle` (default false). `PhoneChatStyle` overrides them and `ownerBubble`, `sendStopButton` and `stepsFirst` (true). The Mac's style and test styles need no change.
- **One pure list of items.** `ChatMessageMenu.items(message:rowActions:siblings:isTurnRunning:)` gives the menu and the VoiceOver actions. `actionsShown(...)` and `ChatBranchSwitcher.target(...)` stay as they are and are reused.
- **The reply is split into pieces.** `ChatReplyPieces.split(parts)` is pure: each text part is a bubble, an error is a bubble, any other part stands on the page. A piece keeps the part's identity (`partIDs`), so an approval card with unsent edits keeps its view.
- **The menu's state is a message id and a frame.** `ChatMessageMenuModel` holds nothing else; the id names the message and the pressed piece. The bubble and the items are read from the feed's current messages on each draw.
- **One host.** A modifier `chatMessageMenuHost()` puts the layer over the feed and composer; the shared conversation view and `TuneChatPane` use it. If a style asks for the menu and there is no host, the row shows its buttons as before, so actions are never lost.
- **While the menu is up** the feed takes no touch (`allowsHitTesting(false)`), links open nothing, and each press target turns off its own piece's controls, so the finger that opened the menu cannot also press something under it. The feed is not disabled as a whole: a card's text field would lose its focus, the keyboard would go, the screen would change its size and the menu would close at once. So Return on a hardware keyboard still works in such a field.
- **The press in a card.** A modifier, `chatPressTarget()`, marks the title in the shared question and approval cards, the "Worked" line (`StepsPartView`) and the headline of an answered action (`ActionRow`). It takes the row's press action from the environment; with none (the Mac, the Inbox, the sheets) it returns the title as it is. The row puts its own gesture on every other piece and never on a card or on "Worked", so no gesture lies over a field.
- **Long press and selection.** `.textSelection` takes the same gesture. An environment value, `chatTextSelectable` (default true), turns it off in the phone feed's messages: own text, reply text, code, the error's detail and the fallback card. Approval cards read it as true. Outside the feed (the Inbox approval card, sheets, the artifact viewer) and on the Mac nothing changes.
- **Routing.** `ChatRoutingAccessory` stays mounted on the phone and draws only the lines; its refresh hooks (chat changed, turn ended, app active) keep running. A new `ChatTitleMenu` draws the choices from the same `ChatRoutingModel` and the same `projectID` binding. It checks a pick against the current list before it passes it on, because `ChatRoutingModel.pick` takes any id.
- UIKit stays under `Platform/iOS/`.

## When something goes wrong

| Case | What happens | Test | Task |
|---|---|---|---|
| A turn starts while the menu is up (from the Mac too) | Edit, Regenerate and versions leave the menu; Copy stays | T1 | #3689 |
| A turn starts between the finger and the action | The action checks the current items again and does nothing if its item is gone; if the engine is first, it refuses with today's busy notice | T2 | #3689 |
| The pressed message disappears (chat deleted, another version chosen on the Mac) | The menu closes | T3 | #3689 |
| The reply changes while the menu is up | Copy takes the text of now, not of the press | T4 | #3689 |
| New messages arrive while the menu is up | The bubble copy stays put; the menu stays | T5 | #3689 |
| Rotation, split size or keyboard changes the size | The menu closes | T6 | #3689 |
| The app goes to the background and comes back | The menu is still up; nothing was sent | T7 | #3689 |
| The app is killed with the menu or title menu up | The chat opens without a menu. An open menu had started nothing. The menu keeps no state on disk, so text in the field and sends on their way are treated exactly as today | T8 | #3689 |
| The owner leaves the chat with the menu up | The menu goes with the screen; `leave()` and `keepDraft()` run as today | T8 | #3689 |
| The Mac is closed or unreachable | Copy and Ask about this work. Edit fills the field. Regenerate and versions go through today's calls: Regenerate waits for the connection with the same key, then shows today's notice. No second turn, no wrong version | T9 | #3689 |
| The message disappears while the passage sheet is up | The sheet keeps the text it opened with; the quote still goes to the field | T10 | #3689 |
| The reply is taller than the screen | The copy is cut and its top shows; the menu is always whole | T11 | #3689 |
| The model list never comes | The title is plain and there is no routing line, as today: the text of a routing failure travels inside the list, so there is nothing to show. The next question runs on automatic. A lost Mac shows in today's line at the top (`chat.phoneLine`) | T12 | #3691 |
| The model list came, its routing status could not be read (`statusError`) | The title menu works; the failure shows over the field | T12 | #3691 |
| The model list changes while the title menu is up | A choice that is no longer offered changes nothing | T13 | #3691 |
| The first send makes the chat while the title menu is up | The project becomes a fixed line; a late choice does not move the chat | T14 | #3691 |
| The screen is left or the app is killed after a model or project choice in an unsent chat | The choice is lost, as today (`keepDraft` keeps text and quotes only); a saved chat shows its own routing | T15 | #3691 |

## Who writes the same data

The change adds no writer. It moves the buttons that call the existing ones.

| Data | Writers | Who wins |
|---|---|---|
| Text in the field | typing, Edit, the kept draft, a refused send giving its text back | Edit replaces the text in the field, as it does today. The rest is unchanged |
| Quotes | Ask about this, removing a quote, a send | Each quote is added to the list; none replaces another |
| Turns (send, edit, regenerate, retry) | the phone and the Mac, through the engine | The first to take the chat's turn lease; the other is refused and writes nothing (CHAT-01) |
| Shown version | the phone and the Mac, `branch_select` | The last one the engine applied; both screens follow the feed |
| Model of the next turn | the title menu, each screen for itself | The last choice on that screen; a turn carries its own choice, so the Mac's does not change the phone's |
| Project of a new chat | the title menu, until the first send | The value at the first send. Later moves are the chat list's |

## Contracts and guard tests

No guard is weakened. Verdicts come from reading the tests; none has been run yet.

| Guard | Verdict |
|---|---|
| CHAT-01 (`ChatConversationModelTests`, `ChatComposerModelPickerTests`) | Green: the models do not change. The picker tests hold a fake style, so new style members need defaults |
| CHAT-02, "no silent tool activity" | Green: "Worked · N steps" stays in sight, above the bubble. T16 pins it |
| CHAT-05 `testChat05FallbackAndArtifactActionsOnlyOpenOrCopy`, `testChat05ComposerOnlyEditsItsBindingAndCallsClosures` | Green. The scan takes new files under `Composer/` by itself; the new menu files under `Feed/` are **added** to its list. `ChatRoutingAccessory.swift` and `ChatRoutingPill.swift` must stay where they are |
| CHAT-06, a fallback for every part | Green: the part registry does not change |
| `ChatBranchSwitcherTests` | Green: `actionsShown` and `target` stay |
| `ChatRoutingModelTests`, `ChatRoutingPresentationTests` | Green: the "only when something is off" rule is the phone view's, not the presentation's |
| Desktop `ChatRoutingAccessoryViewTests`, `ChatUIMacRowTests` | Green only if the Mac's view tree does not change; run in #3689 to #3691, with the Desktop tests of the question and approval cards, and of "Worked", whose titles get the modifier |
| `WatchmanQuoteTests`, `TuneChatClientBranchTests`, `TuneChatPaneRoutingTests`, `ChatRoutingPhoneTests` | Green: they read the models |
| `ChatReadingPlacePhoneTests` (finds the button by "Send") | Green while the label stays |
| Scroll and hosted feed tests (`BottomAnchoredScrollPhoneTests`, `BottomUpScrollBarEdgeTests`, `ChatFeedBlankProbeTests`, `ChatFeedScrollCostTests`) | Expected green. Row heights change on the phone, so a test with a fixed offset may need a new number; its assertion stays |
| `ScreenshotTourTests` (`iphone-chat-routing-*`) | **Changes:** the pill is no longer in the composer. The frames are drawn for the title menu instead (#3691) |
| `docs/guide` size test (8 KB a page) | **Would fail** on added text: the page has about 50 bytes free. The old text on buttons and the pill is replaced, not added to (#3692) |

## Tests

| Test | Promise | Task |
|---|---|---|
| T1–T4 | The item list per role, chat and turn state; the action checks again; a missing message closes the menu; Copy takes the current text | #3689 |
| T5–T8 | The menu's state over new messages, a size change, background, and a new screen | #3689 |
| T9–T10 | With no Mac nothing is written and the notice shows; the passage sheet outlives the menu and its message | #3689 |
| T11 | The place of bubble and menu as a pure function: short, tall, near the top, near the bottom, keyboard up, landscape | #3689 |
| T12–T15 | The title menu: no list (plain title, no line), a list with a failed status (menu and line), a changed list, a chat made meanwhile, a new composer | #3691 |
| T16 | Hosted phone row: Retry, Continue, steps, sources and cards are there; steps come first and outside the bubble (#3690); no action button in it (#3689) | #3690, #3689 |
| T17 | The VoiceOver actions of a row equal the menu's items | #3689 |
| T18 | A style that asks for the menu without a host shows the buttons | #3689 |
| T19 | A wide table and a long code line do not widen the bubble; own and reply bubbles at the largest text size | #3690 |
| T20 | The round button's labels, ids and on/off states equal today's | #3691 |
| T21 | The routing line: same provider gives none; fallback, missing capability, failed status, failed Use preferred, "needs Claude" and "no claude.ai tools" each give theirs | #3691 |
| T23 | `ChatReplyPieces.split`: text, text–card–text, an error, cards only, an unknown kind; identities hold when a settled approval folds into the steps | #3690 |
| T24 | Which pieces open the menu, and where text is selectable: every kind; in a question and an approval card the title only, never a field, an option or a button; in "Worked" its line and each action's headline, not an open action's details (a failed action, open from the start, included); a reply of cards alone has its menu; Copy of a failed reply and of a fallback card | #3689 |
| T25 | The demo's chat list has routing: the title menu offers its providers and models, a pick reaches the next turn, a healthy status gives no line | #3692 |
| T22 | The Mac's row and accessory are unchanged (the existing Desktop tests) | #3689 to #3691 |

Tests use fakes and never wait on real time.

**Not covered by a test in the repository:** the long press itself. The phone project has no UI test target, and adding one for this is not worth it. In #3692 the prototype's UI tests run once against the real app in its demo mode, on iOS 26.4 and 27.2: a press on own text, a link, code, an error's detail, a question's text, "Worked", an approval's header, an answered action's headline; a press on the error text of a failed action open in "Worked" (selection, no menu), in "Other…" (Paste is offered, no menu), on an approval button and on an approval's text (no menu) and a tall reply; a tap on a link; a drag that starts on a bubble. The result goes into the target's comment.

**Not proven by the prototype, checked in the tasks:** VoiceOver, dark mode, the largest text size, landscape and the keyboard (#3689, #3690), and `toolbarTitleMenu` set from inside the Watchman pane (#3691; if it does not reach the title, `WatchmanChatView` sets it).

## Order

#3690 → #3689 (the same row file; the menu lifts the pieces #3690 makes). Until #3689 lands, the row on this branch still shows its buttons. #3691 depends on nothing and runs beside them. #3692 comes last: demo chat with versions, a failed reply, a wide table, a question card and a failed action in "Worked", and routing in the demo's chat list (two providers with models, a healthy status), since today it lists one provider and no routing; pictures of each state in light and dark; the guide page `docs/guide/features/iphone-chat.md`, `watchman-view.md`, and the note `docs/features/iphone-chat.md`. All land on this feature branch, then one pull request into main.
