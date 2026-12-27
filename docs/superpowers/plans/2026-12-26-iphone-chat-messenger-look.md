# iPhone Chat: Messenger Look Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The AI chat on the iPhone shows clean bubbles, and a message's actions appear only in a menu under a long press.

**Architecture:** The shared `ChatUI` package keeps one feed for the Mac and the iPhone. New `ChatUIStyle` members, off by default, turn on the reply bubbles, the press menu and the title menu; only `PhoneChatStyle` sets them. The logic (reply pieces, menu items, layer placement, routing lines) is in pure functions; thin views draw it.

**Tech Stack:** Swift, SwiftUI (iOS 17+, macOS 14+), packages `WatchtowerChat` (`ChatUI`, `ChatWire`) and `WatchtowerDesign`, app `WatchtowerMobile`, XCTest.

**Spec:** [docs/superpowers/specs/2026-12-26-iphone-chat-messenger-look-design.md](../specs/2026-12-26-iphone-chat-messenger-look-design.md) (approved, ask #3165). Mockup: [iphone-chat-messenger](../../design/mockups/iphone-chat-messenger/README.md).

## Global Constraints

- In the steps, T1 to T25 are the tests of the spec's table; the tasks of this plan are always written "Task N".
- The Mac does not change. Every new style member has a default that keeps today's drawing, and the existing Desktop tests pass unedited.
- CHAT-01, CHAT-02, CHAT-05, CHAT-06 and LIVE-01 keep their guards as they are. A guard that must be weakened: stop and ask the owner. Adding a file to the CHAT-05 list in `ChatUISourceScanTests` is not weakening.
- No engine, wire or database change. The menu calls only the closures of `ChatRowActions`; no new `Feed/` file names a client or sends.
- Menu titles, exactly: "Copy", "Ask about this", "Edit", "Regenerate", "Previous version", "Next version". The version line: "Version 2 of 2". Button labels "Send" and "Stop", ids `chat.composer.send` and `chat.composer.stop`.
- Bubbles use tokens: `Radius.bubble` (continuous), padding `Spacing.medium` horizontal and `Spacing.regular` vertical, inset `Spacing.hero`.
- Long press: `LongPressGesture(minimumDuration: 0.4)` as a `simultaneousGesture`; never `.contextMenu`, never `.onLongPressGesture` (it opens links on iOS 27).
- UIKit and iOS-only views stay under `Platform/iOS/`. The shared package must still build and test on macOS.
- Tests never wait on real time (`ManualClock`, `ManualSchedule`). Samples are neutral (`acme`, `example.com`). Repo text and UI strings are in English.
- Swift lint is `make lint-swift`; `make lint-diff` checks Go only.

## Decisions this plan adds to the spec

1. **What is lifted from a card is its title line**, drawn as text in a reply bubble. A copy of the whole card would be a new view with empty picks and edits. So `chatPressTarget(_:id:)` passes the title's text beside the id and the frame. This is the one addition to "holds nothing else".
2. **The host gets the feed's data**: `chatMessageMenuHost(messages:context:)`. It reads the current message on each draw, as the spec asks.
3. **The press sits on the whole bubble, the VoiceOver actions on the texts inside it.** Custom actions on a container are not sure to be offered with its children, and an error's bubble holds a text and buttons. Both read the same `ChatPressAction.items`, so they cannot differ.
4. **The "Version N of M" line comes with the menu** (Task 4). Until then the row's switcher shows the same words.
5. **Selection is set back to on inside `AgentActionCard`**, so it covers approval cards and the open details in "Worked".
6. **"Another provider than the one asked for"** compares the reply's provider with the saved chat's own routing (automatic: the preferred provider). A pick for the next turn is not used: it says nothing about the last reply.
7. **The routing hooks move to the composer's background on the phone.** A child of no height in a `VStack` still takes spacing. The lines are put in the stack only when there is one.
8. **The title menu is conditional toolbar content** (`ToolbarTitleMenu`), not a modifier around the screen: the model list often comes late, and a changed wrapper would rebuild the chat and lose the feed's place and the field.
9. **Each lane that runs the phone's tests makes its own simulator** and deletes it at the end: `make mobile-test` uninstalls the app from the one it uses.

## Review Focus

- **The model list comes after the chat is open:** the feed and the text in the field stay (Task 6 `testLateListKeepsTheFieldAndFeed`).
- **A long press on a question with picks, or on an approval with an unsent edit:** both are still there when the menu closes (Task 4 `testMenuOverCardKeepsPicksAndEdits`).
- **Another model picked for the next question:** no line says that the last reply came from the wrong provider (Task 5 `testPendingPickRaisesNoLine`).
- **A message with versions from an older Mac, without ids:** the version line shows, the menu has no Previous or Next and nothing crashes (Task 2 `testSiblingsWithoutIDsGiveNoVersionItems`).
- **A press on the last message with the keyboard up:** the menu is whole and over the keyboard (Task 2 `testPlacementKeyboardUp`).

## Branches, lanes and gates

Umbrella: `feature/3525-iphone-chat-look`. Each lane works in its own worktree and branch from it and is merged back locally after its review.

| Lane | Target | Branch | Tasks |
|---|---|---|---|
| A, bubbles | #3690 | `feature/3690-chat-bubbles` | Task 1 |
| B, menu | #3689 | `feature/3689-chat-menu` | Task 2, Task 3 beside A; Task 4 after A is merged |
| C, composer and title | #3691 | `feature/3691-composer-title` | Task 5, Task 6, beside A and B |
| last | #3692 | `feature/3692-demo-docs` | Task 7, Task 8 |

Task 1 and Task 5 both add members to `ChatUIStyle` and `PhoneChatStyle`; Task 5 puts its members in the routing and composer sections, Task 1 in the row section.

An implementer runs only filtered tests and `make lint-swift`. Before a target is merged into the umbrella, and once more in Task 8, every job of `.github/workflows/*.yml` runs locally by its own command; a job that cannot run locally is named in the report. A Claude review and `codex-review` run beside each other on every task.

---

### Task 1: Bubbles and reply pieces

**Depends on:** none. **Weight:** hard. **Target:** #3690

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatReplyPieces.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Style/ChatUIStyle.swift`, `WatchtowerChat/Sources/ChatUI/Feed/ChatMessageRow.swift`, `WatchtowerMobile/Sources/Features/Chats/PhoneChatStyle.swift` (`ChatProvisionalBubble` already draws through `ownerBubble`)
- Test: `WatchtowerChat/Tests/ChatUITests/ChatReplyPiecesTests.swift`, `WatchtowerMobile/Tests/ChatBubblesPhoneTests.swift`

**Interfaces (produces):**
```swift
struct ChatReplyPiece: Identifiable { enum Kind { case bubble, page }; let id: String; let kind: Kind; let part: ChatPart }
enum ChatReplyPieces { static func split(_ parts: [ChatPart]) -> [ChatReplyPiece] }  // id = ChatMessageRow.partIDs
// ChatUIStyle, default returns content:
func replyBubble(_ content: AnyView) -> AnyView
```

- [ ] **Step 1: Write the failing tests** (T23)
  - `testTextIsOneBubble`: `[text]` → kinds `[.bubble]`.
  - `testTextCardTextKeepsOrder`: `[text, approval 7, text]` → `[.bubble, .page, .bubble]`, ids `["text#0", "a7", "text#1"]`.
  - `testErrorIsABubble`, `testCardsAloneStandOnThePage` (question, artifact), `testUnknownKindStandsOnThePage`.
  - `testApprovalKeepsItsIDWhenAnotherFolds`: parts before and after `ChatFeedLayout.fold` puts a settled approval into the steps; the open approval's id is `a<id>` in both.
- [ ] **Step 2:** `make chat-test FILTER=ChatReplyPiecesTests`. Expected: does not compile, `ChatReplyPieces` not found.
- [ ] **Step 3: Implement** `split` and `replyBubble`. The row draws `split(replyParts)`: a `.bubble` piece goes through `style.replyBubble`, a `.page` piece as today. View identity stays `ChatReplyPiece.id`. "Thinking…" and `EditedArtifactCard` stay on the page. The actions row does not change in this task.
- [ ] **Step 4:** Same command. Expected: PASS.
- [ ] **Step 5: Write the failing phone tests** (T16, T19), hosted with `PhoneChatStyle` at 390 pt width:
  - `testStepsStandFirstAndOutsideTheBubble`: parts `[text, steps]` → the steps' frame is above the text's bubble and does not cross it.
  - `testReplyPartsStayInSight`: a failed reply shows Retry and Continue; steps, sources and an approval card are there.
  - `testWideTableAndCodeKeepTheBubbleInside`: a 12-column table and a 400-character code line → the bubble's maxX ≤ the feed's width.
  - `testBubblesAtLargestTextSize`: `.accessibility5` → own and reply bubbles inside the feed, each taller than at `.large`.
  - `testOwnBubbleIsInsetFromTheLeft`: minX ≥ `Spacing.hero`, and the maxX of a short one is the row's right edge.
  - `testProvisionalBubbleLooksLikeOwn`: same frame as a sent message with the same text.
- [ ] **Step 6:** `make mobile-test MOBILE_FILTER=ChatBubblesPhoneTests`. Expected: FAIL on the frames.
- [ ] **Step 7: Implement in `PhoneChatStyle`** `ownerBubble` (accent, white text and chips), `replyBubble` (the grey of `DesignSystem/ChatBubble.swift`) and `stepsFirst = true`. An error keeps `ErrorPartView`'s content without a second card inside the bubble.
- [ ] **Step 8:** Same command, then the guards `make chat-test FILTER='ChatPartRegistryTests|ChatFeedLayoutTests|ChatMessageRowThinkingTests|ChatFeedScrollCostTests|ChatFeedBlankProbeTests|CompactActionCardsTests|ChatUISourceScanTests'`, `make mobile-test MOBILE_FILTER='ChatReadingPlacePhoneTests|BottomAnchoredScrollPhoneTests|InboxTuneSheetTests'`, `make test-swift FILTER='ChatUIMacRowTests|WorkchatStepsPresentationTests'` (T22), `make lint-swift`. Expected: PASS.
- [ ] **Step 9:** Look at the chat in light and dark (`make mobile-shots SHOTS_ONLY=chat SHOTS_DIR=<dir>`), compare with the mockup, commit `feat(mobile): chat bubbles like a messenger (#3690)`.

### Task 2: The menu's logic

**Depends on:** none. **Weight:** hard. **Target:** #3689

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatMessageMenu.swift`, `Feed/ChatMessageMenuModel.swift`, `Feed/ChatMenuPlacement.swift`
- Test: `WatchtowerChat/Tests/ChatUITests/ChatMessageMenuTests.swift`, `ChatMenuPlacementTests.swift`; add the three files to the CHAT-05 list in `ChatUISourceScanTests.swift`

**Interfaces:**
- Consumes: `ChatMessageRow.actionsShown(for:completeOnly:isTurnRunning:allowsRegenerate:)`, `ChatBranchSwitcher.target(_:from:count:)`, `ChatRowActions`.
- Produces:
```swift
enum ChatMessageMenuItem: Hashable { case copy, ask, edit, regenerate, previousVersion(Int64), nextVersion(Int64); var title: String }
@MainActor enum ChatMessageMenu {
    static func items(message: ChatFeed.Message, rowActions: ChatRowActions, siblings: ChatFeed.Message.Siblings, isTurnRunning: Bool) -> [ChatMessageMenuItem]
    static func copyText(_ message: ChatFeed.Message) -> String
    /// False, and nothing called, when the item is not in the current list or the message is gone.
    static func perform(_ item: ChatMessageMenuItem, messageID: Int64, messages: [ChatFeed.Message], rowActions: ChatRowActions,
                        isTurnRunning: Bool, ask: (String) -> Void) -> Bool
}
@MainActor @Observable final class ChatMessageMenuModel {
    struct Lifted: Equatable { let messageID: Int64; let pieceID: String; let title: String?; let frame: CGRect }  // title: a card's or "Worked" line's text
    private(set) var lifted: Lifted?
    func press(_ lifted: Lifted); func close()
    func messagesChanged(_ messages: [ChatFeed.Message]); func sizeChanged(_ size: CGSize)
}
enum ChatMenuPlacement {
    static func place(bubble: CGRect, menu: CGSize, area: CGRect, trailing: Bool) -> (bubble: CGRect, menu: CGRect)
}
```

- [ ] **Step 1: Write the failing tests for items and actions** (T1, T2, T4, T9)
  - `testReplyItems`: complete reply, everything allowed, version 2 of 3 with ids `[10, 11, 12]`, no turn → `[.copy, .ask, .regenerate, .previousVersion(10), .nextVersion(12)]`. `testOwnItems` → `[.copy, .edit]`.
  - `testRunningTurnLeavesCopyAndAsk`: same reply, turn running → `[.copy, .ask]`; own → `[.copy]`.
  - `testLooksWithoutAnActionLeaveItOut`: each of `allowsCopy`, `quote == nil`, `allowsEdit`, `canEdit`, `allowsRegenerate`, `canRegenerate` off removes exactly its item. `testPendingReplyHasNoItems` → `[]`.
  - `testSiblingsWithoutIDsGiveNoVersionItems`: count 2, ids `[]` → no version item.
  - `testActionIsCheckedAgain`: `.regenerate` performed while a turn runs → false, no closure called; the same for an unknown message id.
  - `testVersionThatMovedIsNotSelected`: `.nextVersion(12)` when the current list gives `.nextVersion(13)` → false.
  - `testCopyTakesTheTextOfNow`: text changed after the press → the new text. `testCopyOfFailedReplyAndFallback` (T24): readable text, then the error's detail, then the fallback card's text, joined with a blank line, empty ones left out; own message → body without the skill and REFERENCED lines.
  - `testNoMacWritesNothing`: a disconnected `FakeChatClient` with the real screen closures: Copy and Ask send nothing; Edit fills the field and sends nothing; Regenerate and both version items each go once through `ChatConversationModel`'s present call and end in today's notice, with the shown version unchanged.
- [ ] **Step 2: Write the failing tests for state and place** (T3, T5, T6, T8, T11)
  - `testMessageGoneCloses`, `testNewMessagesKeepItOpen` (the frame does not change), `testSizeChangeCloses` (the first size does not), `testSameSizeKeepsItOpen`, `testNewModelHasNoMenu`.
  - Area 390×700, menu 200×180, gap `Spacing.compact`: `testPlacementShort` (bubble does not move, menu under it), `testPlacementNearBottom` (both move up, menu whole), `testPlacementNearTop` (bubble under the area's top), `testPlacementTallIsCut` (bubble height = area − menu − gap, its top at the area's top), `testPlacementKeyboardUp` (area height 350), `testPlacementLandscape` (area 844×300), `testPlacementTrailing` (menu's maxX = bubble's maxX; both inside the area).
- [ ] **Step 3:** `make chat-test FILTER='ChatMessageMenuTests|ChatMenuPlacementTests'`. Expected: does not compile.
- [ ] **Step 4: Implement.** Item order is the order of the spec's table. `actionsShown == .none` gives no items. `press` is ignored while something is lifted. Placement: `h = min(bubble.height, area.height - menu.height - gap)`, `y = min(max(bubble.minY, area.minY), area.maxY - menu.height - gap - h)`.
- [ ] **Step 5:** Same command plus `ChatUISourceScanTests|ChatBranchSwitcherTests`, `make lint-swift`. Expected: PASS. Commit `feat(chatui): message menu logic (#3689)`.

### Task 3: Press targets and text selection in the shared parts

**Depends on:** Task 2. **Weight:** hard. **Target:** #3689

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatPressTarget.swift` (both environment values and both modifiers; add it to the CHAT-05 list)
- Modify, under `WatchtowerChat/Sources/ChatUI/`: `Parts/QuestionPartView.swift` (question text), `Parts/Approval/AgentActionCard.swift` (both header paths, selection back on), `Parts/StepsPartView.swift` (label), `Parts/ActionRow.swift` (headline), `Parts/ErrorPartView.swift`, `Parts/FallbackPartView.swift`, `Platform/iOS/MarkdownRuns.swift` (selection); `chatVoiceOverActions()` on the main text of every part kind: `Parts/TextPartView.swift`, the error's and the fallback's text, the names in `ArtifactPartView`, `EditedArtifactCard`, `AttachmentPartView` and `PublishedLinkPartView`, the lines of `SourcesPartView`, `RememberMarkPartView`, `KnowledgeMarkPartView` and `RoutingNotePartView`
- Test: `WatchtowerChat/Tests/ChatUITests/ChatPressTargetTests.swift`, `WatchtowerMobile/Tests/ChatPressZonesPhoneTests.swift`

**Interfaces (produces):**
```swift
struct ChatPressAction { let press: (_ pieceID: String, _ title: String?, _ frame: CGRect) -> Void; let items: [ChatMessageMenuItem]; let perform: (ChatMessageMenuItem) -> Void }
extension EnvironmentValues { var chatPressAction: ChatPressAction? /* nil */; var chatTextSelectable: Bool /* true */ }
extension View {
    func chatPressTarget(_ title: String?, id: String) -> some View   // no action or no items: the view as it is
    func chatVoiceOverActions() -> some View                          // one named action per item; no action: the view as it is
    func chatSelectableText() -> some View                            // .textSelection by chatTextSelectable
}
```
`ChatMessageMenuItem` comes from Task 2.

- [ ] **Step 1: Write the failing tests** (T24, zones and selection)
  - `testNoActionLeavesTheTitleAsItIs`: a question, an approval, "Worked" and an `ActionRow` without the environment value have the same size as before, and the host's gesture list is empty.
  - `testEachTitleReportsItself`: with an action, the registered targets are: question → its text; approval → the header's title; steps → "Worked · 3 steps"; each `ActionRow` → its headline. One target each.
  - `testVoiceOverActionsSitOnTexts` (T17, phone): with accessibility on in the hosted tree, for every part kind an element with text, not a container, has custom actions named as the items; the Retry button in an error has none.
  - `testFieldsOptionsAndButtonsAreNoTargets` (phone): the target's frame does not cross "Other…", an option, an approval's editor or any button.
  - `testOpenFailedActionKeepsItsDetails` (phone): a failed action, open from the start: the target is the headline only; the details' frame is outside it.
  - `testSelectionByPlace`: with `chatTextSelectable = false`, own text, reply text, code, the error's detail and the fallback card read false, and an approval card and an open action's details read true; without it all read true.
- [ ] **Step 2:** `make chat-test FILTER=ChatPressTargetTests` and `make mobile-test MOBILE_FILTER=ChatPressZonesPhoneTests`. Expected: does not compile.
- [ ] **Step 3: Implement.** `chatPressTarget` measures its frame in `.global` with `onGeometryChange`, adds the 0.4 s simultaneous gesture and, when it has a title, `chatVoiceOverActions()`, whose actions are named `item.title`. On a title that is a button (`ActionRow`, the `DisclosureGroup` label) the tap must still work and the finger's lift after a long press must not also toggle it. `chatSelectableText` is a `@ViewBuilder` branch, because `.enabled` and `.disabled` are different types.
- [ ] **Step 4:** Both commands, then the guards `make chat-test FILTER='CompactActionCardsTests|AgentActionCardDecisionTests|BuiltinCallCardTests|BrowserCardTests|ChatPartRegistryTests|ChatUISourceScanTests'`, `make mobile-test MOBILE_FILTER='ChatAgentActionInboxTests|InboxApprovalStateTests|InboxApprovalServicesTests|ChatApprovalCardModelTests'`, `make test-swift FILTER='ChatQuestionPartMacTests|AgentActionCard|ApprovalTextParityTests|StepsSummaryTests|MacBuiltinCallRowTests'` (T22), `make lint-swift`. Expected: PASS. Commit `feat(chatui): press targets on card titles and selectable text by place (#3689)`.

### Task 4: The menu on the screen

**Depends on:** Task 1, Task 2, Task 3. **Weight:** hard. **Target:** #3689

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatMessageMenuHost.swift`, `Feed/ChatMessageMenuLayer.swift`, `Feed/ChatOwnerMessageBubble.swift` (all in the CHAT-05 list), `Platform/iOS/ChatPassageSheet+Phone.swift`, `Platform/macOS/ChatPassageSheet+Mac.swift`
- Modify: `Style/ChatUIStyle.swift`, `Feed/ChatMessageRow.swift`, `Feed/ChatConversationView.swift`, `WatchtowerMobile/Sources/Features/Chats/PhoneChatStyle.swift`, `WatchtowerMobile/Sources/Features/Inbox/InboxTuneSheet.swift` (`TuneChatPane.chat`)
- Test: `WatchtowerChat/Tests/ChatUITests/ChatMessageMenuHostTests.swift`, `WatchtowerMobile/Tests/ChatMessageMenuPhoneTests.swift`

**Interfaces:**
- Consumes: everything Tasks 1 to 3 produce.
- Produces: `ChatUIStyle.actionsInMenu: Bool` (default false); `func chatMessageMenuHost(messages: [ChatFeed.Message], context: ChatFeedContext) -> some View`; environment `chatMessageMenu: ChatMessageMenuModel?` (nil without a host); `func chatPassageSheet(text: Binding<String?>, onQuote: @escaping (String) -> Void) -> some View` (macOS: returns self). Ids: `chat.menu.layer`, `chat.menu.copy|ask|edit|regenerate|previous|next`, `chat.message.version`.

- [ ] **Step 1: Write the failing shared tests**, with a fake style whose `actionsInMenu` is true
  - `testNoHostShowsButtons` (T18): Copy and Regenerate buttons are in the row; with a host they are not.
  - `testCaptionsStayWithoutButtons`: `caption` and `captionView` show with a host.
  - `testVersionLine`: siblings 2 of 2 → the text "Version 2 of 2", no arrow button; one version → no line.
  - `testRowActionsEqualTheMenu` (T17): for own, reply, pending and running-turn rows, `ChatPressAction.items` in the row's environment equals `ChatMessageMenu.items(...)`; provisional and pending rows have no press action.
  - `testFeedIsOffWhileMenuIsUp`: the feed is disabled, and the row's `openURL` returns `.handled` without calling the screen's.
- [ ] **Step 2: Write the failing phone tests**, driving `chatPressAction.press` in the hosted tree
  - `testNoActionButtonInTheRow` (T16).
  - `testMenuOverCardKeepsPicksAndEdits` (Review Focus): pick an option and change an approval's text, open and close the menu → both are still there.
  - `testReplyOfCardsAloneHasAMenu` (T24): press on the question's title → Copy and Ask are in the layer, and the lifted bubble holds the question's text.
  - `testBackgroundKeepsTheMenu` (T7): the app's background and foreground notifications → still up, the fake client got no call.
  - `testLeavingDropsTheMenu` (T8): remove the screen → `leave()` and `keepDraft()` ran as before; a new screen has no menu, and the draft's text is back.
  - `testPassageSheetOutlivesItsMessage` (T10): Ask about this, then remove the message → the sheet has the old text, and its quote reaches the composer.
  - `testOwnMessageIsLifted`: press on an own message with text, a skill chip and an attachment → the lifted copy is the own bubble at the pressed frame, the menu is right-aligned and has Copy and Edit; the same for an own message that is an attachment only.
  - `testEditedArtifactIsLifted`: a reply with text and an edited artifact → the card has its own target; a press on it lifts the card at the pressed frame, the menu has the message's items, and the viewer does not open.
  - `testEveryDrawnPieceHasATarget`: a reply with one part of every kind and an edited artifact → the registered ids are the ids of all pieces, the titles in the question, the approval and the steps, and the edited card.
  - `testTheMenuIsInTheTuneChat`: `TuneChatPane` has the host; Watchman's OK and Correct row stays.
- [ ] **Step 3:** `make chat-test FILTER=ChatMessageMenuHostTests` and `make mobile-test MOBILE_FILTER=ChatMessageMenuPhoneTests`. Expected: does not compile.
- [ ] **Step 4: Implement the host and the layer.** The host owns the model and the passage text. It puts the layer over the feed and composer, inside the safe area that the keyboard leaves, and turns global frames into its own space. The layer: `Rectangle().fill(.ultraThinMaterial)` (a tap closes), the lifted piece at `ChatMenuPlacement`'s frame with hit testing off, the menu. The piece is drawn from the current message through `ChatFeedLayout`, `ChatReplyPieces` and `ChatPartRegistry`; with a `title`, that text in `style.replyBubble`; with the piece id `own`, the own bubble, a view that the row and the layer share (`ChatOwnerMessageBubble`, taken out of `ChatMessageRow.ownerBubble`); with an edited card's id, that `EditedArtifactCard` from `ChatMessageRow.editedCards(of:)`. `.accessibilityAddTraits(.isModal)` and `.accessibilityAction(.escape)`. A choice closes the menu, then calls `ChatMessageMenu.perform`.
- [ ] **Step 5: Implement the row.** With `style.actionsInMenu` and a host: no buttons, the version line and captions stay, `chatTextSelectable` is false, and every piece except question, approval and steps gets `chatPressTarget(nil, id: piece.id)`. The titles inside those three get their action from the environment. An own message is not split: its whole bubble is one piece, `chatPressTarget(nil, id: "own")`. An `EditedArtifactCard` is not a part of the reply either: it gets `chatPressTarget(nil, id: "edited:" + ChatMessageRow.editedCardID(artifact))`. So everything a saved message draws, apart from its captions and the version line, is a press target. `PhoneChatStyle.actionsInMenu = true`.
- [ ] **Step 6:** Both commands. Expected: PASS. Then the guards `make chat-test FILTER='ChatBranchSwitcherTests|ChatConversationModelTests|ChatFeedGestureTests|BottomUpGestureTests|ChatFeedOnePathTests|ChatFeedScrollCostTests|ChatUISourceScanTests|SelectionQuoteWiringTests'`, `make mobile-test MOBILE_FILTER='WatchmanQuoteTests|TuneChatClientBranchTests|InboxTuneSheetTests|ChatOfflineCopyTests|ChatReadingPlacePhoneTests|BottomUpScrollBarEdgeTests'`, `make test-swift FILTER='ChatUIMacRowTests'` (T22), `make lint-swift`.
- [ ] **Step 7: Check what the prototype did not prove**, on a simulator: VoiceOver actions and the modal layer (Accessibility Inspector), dark mode, the largest text size, landscape, keyboard up. Write each result in the target's comment. A failed one is fixed in this task.
- [ ] **Step 8:** Commit `feat(mobile): message actions in a long-press menu (#3689)`.

### Task 5: Routing lines and the round button

**Depends on:** none. **Weight:** hard. **Target:** #3691

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Composer/Routing/ChatRoutingLines.swift`
- Modify: `Composer/Routing/ChatRoutingAccessory.swift`, `Composer/ChatComposerView.swift`, `Models/ChatRoutingModel.swift`, `Style/ChatUIStyle.swift` (`routingInTitle`, default false), `WatchtowerMobile/Sources/Features/Chats/PhoneChatStyle.swift` (`routingInTitle`, `sendStopButton`)
- Test: `WatchtowerChat/Tests/ChatUITests/ChatRoutingLinesTests.swift`, `WatchtowerMobile/Tests/ChatRoutingPhoneTests.swift` (add), `WatchtowerMobile/Tests/ChatComposerPhoneTests.swift` (add)

**Interfaces (produces):**
```swift
enum ChatRoutingLine: Equatable { case actual(String), missing(String), needsClaude(String), fallback, statusError(String), notice(String) }
extension ChatRoutingModel {
    var askedProvider: String? { get }         // the saved chat's own routing; automatic: the preference, nil when it is not known (then no .actual line)
    var phoneLines: [ChatRoutingLine] { get }  // [] = no strip
}
```

- [ ] **Step 1: Write the failing tests** (T21, T12)
  - `testSameProviderGivesNoLine`: automatic, preferred `claude`, actual `claude`, healthy → `[]`.
  - `testAnotherProviderGivesItsLine`: actual `codex` → `[.actual("Current provider: …")]`, the text `presentation.actual` gives today. A chat pinned to `codex` with actual `codex` → `[]`.
  - `testPendingPickRaisesNoLine` (Review Focus): saved automatic with actual `claude`, composer pick `codex` → `[]`.
  - One test for each of: missing capability, `builtinsNeedClaudeLine`, fallback card (with `nativeToolsNotice` in it), `statusError`, a failed **Use preferred** → exactly that line. `testNoListGivesNoLine`: catalog nil → `[]`.
  - Phone: `testStripTakesNoHeight`: the composer without lines is as high as one without routing; with a line it is higher. `testHooksRunWithoutLines`: a chat change, a turn's end and an app activation each call the model once.
  - Phone (T20): `testRoundButton`: idle → id `chat.composer.send`, label "Send"; running → `chat.composer.stop`, "Stop"; width = height; enabled in the same cases of `ComposerButtonMode` as before.
- [ ] **Step 2:** `make chat-test FILTER=ChatRoutingLinesTests`, `make mobile-test MOBILE_FILTER='ChatRoutingPhoneTests|ChatComposerPhoneTests'`. Expected: does not compile.
- [ ] **Step 3: Implement.** With `routingInTitle` the composer puts the lines in its stack only when `phoneLines` is not empty, draws them with today's style calls, and has the three hooks on its background. Without it the accessory draws as today. The project chip and the pill do not show on the phone. The button: `arrow.up` and `stop.fill` in a circle, at least 44 pt to touch.
- [ ] **Step 4:** Both commands, then the guards `make chat-test FILTER='ChatRoutingModelTests|ChatRoutingPresentationTests|ChatComposerModelPickerTests|ComposerButtonModeTests|ComposerFooterTests|ChatUISourceScanTests'`, `make mobile-test MOBILE_FILTER=TuneChatPaneRoutingTests`, `make test-swift FILTER=ChatRoutingAccessoryViewTests` (T22), `make lint-swift`. Expected: PASS. A phone test that looks for the pill by `chat.composer.model` is moved to the title menu in Task 6: keep it in the same commit range, do not delete it.
- [ ] **Step 5:** Commit `feat(mobile): round send button, routing line only when something is off (#3691)`.

### Task 6: The title menu

**Depends on:** Task 5. **Weight:** hard. **Target:** #3691

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Composer/Routing/ChatTitleMenu.swift`
- Modify: `Models/ChatRoutingModel.swift`, `WatchtowerMobile/Sources/Features/Chats/ChatConversationView.swift`, `WatchtowerMobile/Sources/Features/Workbench/Watchman/WatchmanChatView.swift`, `WatchtowerMobile/Sources/Features/Inbox/InboxTuneSheet.swift` (only to hand the routing model up), `WatchtowerMobile/Tests/ScreenshotTourTests.swift` (the `iphone-chat-routing-*` frames)
- Test: `WatchtowerChat/Tests/ChatUITests/ChatTitleMenuTests.swift`, `WatchtowerMobile/Tests/ChatTitleMenuPhoneTests.swift`

**Interfaces:**
- Consumes: `ChatRoutingModel.menu`, `.pick(_:)`, `.isBusy`; `ChatComposerModel.newChatChoices`, `.projectChip`, `.projectID`.
- Produces:
```swift
extension ChatRoutingModel { func pickIfOffered(_ item: ChatRoutingMenuItem) -> Bool }   // false: not in the current menu, or busy
struct ChatTitleMenuContent: Equatable {
    var models: [ChatRoutingMenuSection]; var modelsEnabled: Bool; var project: Project?  // nil: no Project section
    enum Project: Equatable { case choose([ChatList.Project], current: Int64?), fixed(String) }
    var isEmpty: Bool
    @MainActor static func make(routing: ChatRoutingModel?, composer: ChatComposerModel, offersProject: Bool) -> Self
}
public struct ChatTitleMenu: ToolbarContent { public init(routing: ChatRoutingModel?, composer: ChatComposerModel, offersProject: Bool) }
```

- [ ] **Step 1: Write the failing tests**
  - T12: `testNoListAndNoProjectIsEmpty`; `testFailedStatusStillOffersModels` (and `phoneLines` has `.statusError`).
  - T13: `testChoiceNoLongerOfferedChangesNothing`: replace the catalog, then pick the old item → false, `routing.request` as before.
  - T14: `testFirstSendFixesTheProject`: `.choose` before; after the send `.fixed(name)`, and a late project choice leaves the saved chat's project as it is.
  - T15: `testNewComposerLosesTheChoice`: pick a model and a project, `keepDraft()`, build a new composer → automatic, no project, the text is back; a saved chat gives its own routing.
  - `testRunningTurnTurnsModelsOff`: `modelsEnabled == false`, the project section stays. `testWatchmanOffersModelOnly`: `offersProject: false` → `project == nil`.
  - Phone, `testLateListKeepsTheFieldAndFeed` (Review Focus): open with no list, type "draft", scroll up, then deliver the list → same text, same place in the feed, the title has a menu. `testTuneChatHasPlainTitle`.
- [ ] **Step 2:** `make chat-test FILTER=ChatTitleMenuTests`, `make mobile-test MOBILE_FILTER=ChatTitleMenuPhoneTests`. Expected: does not compile.
- [ ] **Step 3: Implement.** The toolbar holds `ToolbarTitleMenu` only when the content is not empty. The present choice has a checkmark; the ids of the pill and the project chip (`chat.composer.model`, `chat.composer.project`) move to the two sections. A project choice checks `projectChip.editable` at the tap. On macOS the type compiles and is not used.
- [ ] **Step 4:** Check on a simulator that the title menu opens from the Watchman pane, whose title belongs to an outer view. If the pane cannot add toolbar content, `WatchmanChatView` adds it.
- [ ] **Step 5:** Both commands, then `make mobile-test MOBILE_FILTER='ChatRoutingPhoneTests|TuneChatPaneRoutingTests|WatchmanSheetTests|WatchmanFeedbackPhoneTests|WatchmanQuoteTests|ChatSendTests'`, `make chat-test FILTER='ChatRoutingModelTests|ChatComposerModelPickerTests|ChatUISourceScanTests'`, `make lint-swift`. Expected: PASS. Commit `feat(mobile): model and project in the chat's title (#3691)`.

### Task 7: Demo data

**Depends on:** Task 4, Task 6. **Weight:** mechanical. **Target:** #3692

**Files:**
- Modify: `WatchtowerMobile/Sources/App/DemoChatHub.swift` (messages get siblings, an error and parts), `WatchtowerMobile/Sources/App/DemoSeed+Chat.swift` (`listPayload`)
- Test: `WatchtowerMobile/Tests/DemoChatHubTests.swift`, `DemoTourFrameTests.swift`

**Interfaces (produces):** a demo chat "Release notes" with own and reply messages, a reply with two versions, a failed reply, a wide table, a code block, a reply taller than the screen, an artifact and an edited artifact, a question card and a failed action in "Worked"; `routing` in the list with providers `claude` and `codex`, two models each, healthy status. The JSON shape is the one in `ScreenshotTourTests.routingList`.

- [ ] **Step 1: Write the failing tests** (T25)
  - `testDemoOffersProvidersAndModels`: the list decodes; the title menu has both providers and their models; `phoneLines == []`.
  - `testDemoPickReachesTheNextTurn`: pick `codex`, send → the new reply's `actual_provider` is `codex`, `phoneLines == []`.
  - `testDemoChatHasEveryPiece`: the feed decodes with siblings of count 2 with ids, a status `error`, and the kinds `steps`, `question`, `text` with a table and with code; another demo chat still has an open `approval`.
  - `testDemoVersionSwitch`: selecting the other sibling changes the text.
- [ ] **Step 2:** `make mobile-test MOBILE_FILTER='DemoChatHubTests|DemoTourFrameTests'`. Expected: FAIL.
- [ ] **Step 3: Implement**, neutral names only. **Step 4:** Same command, then `make lint-swift`. Expected: PASS. Commit `feat(mobile): demo chat shows the new look (#3692)`.

### Task 8: Docs, pictures, the real app and the gate

**Depends on:** Task 7. **Weight:** hard. **Target:** #3692

**Files:**
- Modify: `docs/guide/features/iphone-chat.md` (8 KB cap: replace text, do not add), `docs/guide/features/watchman-view.md`, `docs/features/iphone-chat.md`, `docs/features/README.md` if its summary changes, the guide's chat pictures, `WatchtowerMobile/Tests/ScreenshotTourTests.swift` (frames with the menu open, light and dark)

- [ ] **Step 1: Docs.** The guide says: press and hold a message for Copy, Ask about this, Edit, Regenerate and versions; tap the title for model and project; which line can show over the field. The feature note records the style members, the press rule for cards, the host, and the hooks in the background. Run `go test ./docs/guide`. Expected: PASS.
- [ ] **Step 2: Pictures.** `make mobile-shots SHOTS_ONLY=chat SHOTS_DIR=<dir>`, light and dark: the chat, the menu over a reply, the menu over an own message, the title menu. Compare with the mockup and put them in the guide.
- [ ] **Step 3: Gestures in the real app.** Run the prototype's XCUITests, kept outside the repo, once against the app in demo mode on iOS 26.4 and once on iOS 27.2. The cases:
  - The menu opens on a press on: own text, reply text, a link (the browser does not open), code, a wide table, a tall reply (its top shows, the menu is whole), an error's detail, an artifact, an edited artifact (the viewer does not open), a question's text, an approval's header, "Worked", an answered action's headline.
  - No menu on a press: in "Other…" (Paste is offered), on an option, on an approval's button, on an approval's text (it is selected), on the error text of a failed action open in "Worked" (it is selected).
  - A tap works as before on a link, an artifact, an option, Retry, "Worked" and an action's headline. A drag that starts on a bubble scrolls.

  The approval cases use the demo chat that has an approval card; code and a tall reply come from Task 7. Write the results in #3692's comment. A failure goes back to its owning task.
- [ ] **Step 4: Gate.** `git fetch`, merge `origin/main`, then every CI job locally, `make mobile-test` whole (iOS 26.4) included; `bash scripts/leak-check.sh origin/main..HEAD`. Independent commands run at the same time where they do not share a build folder or a simulator. Expected: all PASS; a job that cannot run locally is named.
- [ ] **Step 5:** Commit `docs(mobile): the chat's new look (#3692)`, whole-branch review with `codex-review` beside it, one PR into main.
