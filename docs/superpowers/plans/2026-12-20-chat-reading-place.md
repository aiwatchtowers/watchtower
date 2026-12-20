# A chat opens where the reader left it: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every kept chat on the Mac and the iPhone opens at the text its reader last saw on that device, with no loss of speed.

**Architecture:** A store in `UserDefaults` keeps one small record per chat. A keeper beside `BottomUpPlace` captures the place when the feed is still; a pure restore policy decides where an opening feed goes, and the feed carries that out. First the plain scroll path goes, so that one path has to learn this.

**Tech Stack:** Swift 5.10 language mode, SwiftUI (macOS 14, iOS 17), XCTest, `UserDefaults`.

**Spec:** `docs/superpowers/specs/2026-12-20-chat-reading-place-design.md` (approved, ask #2801). "§" below means a section of it; read the sections a task names before starting the task.

**Board:** target #3252. Branch `feature/chat-reading-place`, one PR into main.

## Global Constraints

- The repository is public: test texts are synthetic, no live-install data, no local absolute paths.
- Numbers: capture 0.3 s after the last scroll or layout change; write 2 s after the last change; jump window 3 s; 15 s in sight at the end; 300 loaded messages; 200 chats; `RelayChatClient.recordPatience` (30 s).
- Keys: `chat:<conversation id>`, `context:<type>:<id>`, `session:<session id>`. Defaults keys: `chat.readingPlaces.<workspace>` (Mac), `chat.readingPlaces.<hubID>` (iPhone).
- A record holds no message text, title or chat name, and logs never print an item's text.
- `readingPlace == nil` means today's behaviour, exactly.
- A scroll step gains one timestamp and no measuring.
- No guard test of §7 is loosened, renamed or split. If one fails in a way §7 does not name, stop and report.
- Tests take time from an injected schedule and `now`; they wait for no real seconds. Hosted feed tests use the `settle` helpers that exist.
- Every test is seen failing first, for the reason it names. A test that passes at once is checked by breaking the code it guards.
- ChatUI calls no client and no database. Paging goes through closures of the host.
- Inner loop: `make chat-test FILTER=<Class>`, `make test-swift FILTER=<Class>`, `make lint-swift`, `make mobile-test SIM='iPhone 17' MOBILE_FILTER=<Class>` (one at a time). The full gate runs once, before the PR.
- Session #532 (the chat-finish branch) is warned before `ChatMessageRow.swift`, `ChatFeedLayout.swift` or `ChatThreadView.swift` is edited.

## Review Focus

1. The reader closes a chat less than 0.3 s after the last scroll: the place is the last one captured, never one measured from a feed being torn down. `testLeavingBeforeTheQuietTimeKeepsTheLastCapture` (Task 2).
2. The row at the place became shorter since (a long answer was regenerated, the window is wider): the feed opens inside that row, never past it. `testHiddenPointsAreClampedToAShorterRow` (Task 4).
3. A chat opened and closed again while its pages load: nothing of the first opening moves or overwrites the second. `testAPageOfAnEarlierOpeningIsIgnored` (Task 5).
4. Two chats switched quickly, A → B → A, inside the quiet time: B's rows are never stored under A's key. `testAQuickSwitchStoresNothingUnderTheWrongKey` (Task 2).
5. A hub removed and paired again in one run of the app: the old screens' store stays closed, the new one starts empty and keeps places. `testARemovedScopeStartsEmptyAndItsOldStoreStaysClosed` (Task 1).

## Files

| File | What it is for |
|---|---|
| `WatchtowerChat/Sources/ChatUI/Feed/ChatReadingPlaceStore.swift` (new) | Record, store of one scope, the app's set of stores |
| `WatchtowerChat/Sources/ChatUI/Feed/ChatReadingPlaceKeeper.swift` (new) | When to capture, and what must not be captured |
| `WatchtowerChat/Sources/ChatUI/Feed/ChatPlaceRestore.swift` (new) | Pure decisions: where an opening feed goes, when a wait ends |
| `WatchtowerChat/Sources/ChatUI/Feed/BottomUpScroll.swift` | Reading the topmost row, putting a row at a place, frames of a covered feed |
| `WatchtowerChat/Sources/ChatUI/Feed/ChatFollowingScroll.swift`, `ChatFeedView.swift` | The one path; wiring of keeper and restore |
| `WatchtowerChat/Sources/ChatUI/Models/ChatConversationModel.swift` | What a page answered; paging to a focus |
| Mac and iPhone hosts (Tasks 6, 7) | Key, store and `isInSight` |

Order: 1 → 2 → 4 → 5 → 6, 7 → 8; 3 before 4. Tasks 6 and 7 may run side by side.

---

### Task 1: The store

**Depends on:** none. **Weight:** mechanical. **Spec:** §5.1, §5.8, §5.9; P1.

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatReadingPlaceStore.swift`
- Test: `WatchtowerChat/Tests/ChatUITests/ChatReadingPlaceStoreTests.swift`

**Interfaces:**
- Consumes: nothing.
- Produces:

```swift
public struct ChatReadingPlaceRecord: Codable, Equatable, Sendable {
    public var item: String      // row name
    public var hidden: Double    // points of the row above the view's top, >= 0
    public var newest: String
    public var atEnd: Bool
    public var savedAt: Date
}

/// Runs the work after the seconds; the returned closure cancels it.
public typealias ChatPlaceSchedule = @MainActor (TimeInterval, @escaping @MainActor () -> Void) -> @MainActor () -> Void

@MainActor public final class ChatReadingPlaceStore {
    public static let limit = 200
    public static let writeDelay: TimeInterval = 2
    public init(defaults: UserDefaults, scope: String, schedule: @escaping ChatPlaceSchedule = ChatPlaceTimer.main)
    public static func defaultsKey(scope: String) -> String      // "chat.readingPlaces.<scope>"
    public func record(for key: String) -> ChatReadingPlaceRecord?
    public func keep(_ record: ChatReadingPlaceRecord, for key: String)
    public func flush()          // writes now if something changed
    public func close()          // drops the records, cancels the write, removes the defaults key, refuses later writes
}

@MainActor public final class ChatReadingPlaceStores {            // one per app
    public init(defaults: UserDefaults, schedule: @escaping ChatPlaceSchedule = ChatPlaceTimer.main)
    public func store(scope: String) -> ChatReadingPlaceStore     // the same object for the same scope
    public func flushAll()
    public func remove(scope: String)                             // closes it; the next store(scope:) is new and empty
    public func closeAll()                                        // "Remove everything": later stores are closed too
}

public struct ChatReadingPlace {                                  // what a host hands to a feed
    public let key: String
    public let store: ChatReadingPlaceStore
}

public enum ChatPlaceTimer { public static let main: ChatPlaceSchedule }   // on the main run loop
```

- [ ] **Step 1: Write the failing tests** in `ChatReadingPlaceStoreTests`, over `UserDefaults(suiteName: UUID().uuidString)`, removed in `tearDown`, and a hand-driven schedule `ManualSchedule` (in `ChatUIFixtures.swift`: `var schedule: ChatPlaceSchedule`, `func advance(_ seconds: TimeInterval)`).

| Test | Asserts |
|---|---|
| `testARecordSurvivesARestart` | keep, `advance(2)`, a second store over the same defaults returns an equal record |
| `testNothingIsWrittenBeforeTwoSeconds` | after `advance(1.9)` the defaults key is nil; a change at 1.9 s starts the 2 s anew |
| `testFlushWritesAtOnce` | keep, `flush()`, the second store has it; a second `flush()` with no change writes nothing (remove the key by hand, flush, still nil) |
| `testTheChatSavedLongestAgoGoesFirst` | 201 records with rising `savedAt`: 200 left, the first one is nil; keeping an old key again saves it from the next removal |
| `testADamagedValueIsEmptyAndIsReplaced` | defaults hold `Data([1, 2, 3])` and then a string: `record` is nil, the next write decodes |
| `testAClosedStoreRefusesWrites` | keep, `close()`, keep, `flush()`, `advance(2)`: `record` is nil and the defaults key is nil |
| `testScopesDoNotMix` | the same chat key in two scopes holds two records |
| `testARemovedScopeStartsEmptyAndItsOldStoreStaysClosed` | `remove`, then the new store keeps a record while the old one writes nothing over it |
| `testClosingAllClosesLaterStoresToo` | `closeAll()`, `store(scope:)`, keep, flush: no defaults key |

- [ ] **Step 2: Run** `make chat-test FILTER=ChatReadingPlaceStoreTests`. Expected: the build fails, `cannot find 'ChatReadingPlaceStore' in scope`.
- [ ] **Step 3: Implement** the types above. The value is `JSONEncoder` data of `[String: ChatReadingPlaceRecord]`, read once in `init`.
- [ ] **Step 4: Run** the same command, and `make chat-test FILTER=ChatUISourceScanTests`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(chat): a store of reading places`.

---

### Task 2: The keeper

**Depends on:** Task 1. **Weight:** hard. **Spec:** §5.3, §5.8; P2, P3.

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatReadingPlaceKeeper.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/BottomUpScroll.swift` (`BottomUpPlace`)
- Test: `WatchtowerChat/Tests/ChatUITests/ChatReadingPlaceKeeperTests.swift`, `BottomUpPlaceTests.swift` (new cases)

**Interfaces:**
- Consumes: Task 1.
- Produces:

```swift
extension BottomUpPlace {
    /// The named row at the top of the view and how many points of it are above the view; only names in `names` count.
    /// With no named row in view (a footer item fills it): the nearest named row above, hidden by its whole height.
    func topmost(among names: Set<String>) -> (name: String, hidden: CGFloat)?
    var onChange: (() -> Void)?        // a scroll or a layout change; the keeper notes the time, nothing else
}

@MainActor final class ChatReadingPlaceKeeper {
    static let quiet: TimeInterval = 0.3
    static let stay: TimeInterval = 15
    struct Reading: Equatable { var item: String; var hidden: CGFloat; var newest: String; var atEnd: Bool }
    enum Hold { case none, restoring, unfinished }      // §5.3, conditions 3 and 4

    init(schedule: @escaping ChatPlaceSchedule, now: @escaping () -> Date, read: @escaping () -> Reading?)
    func show(_ place: ChatReadingPlace?)   // another chat or none: flushes the old one, forgets its pending capture
    var isInSight: Bool { get set }         // false: flushes, cancels the pending capture and the 15 s
    var hold: Hold { get set }
    func changed()                          // BottomUpPlace.onChange
    func readerActed()                      // scroll, send, "Jump to latest": unfinished -> none, then changed()
    func atEndChanged(_ atEnd: Bool)        // starts or cancels the 15 s of an unfinished restore
    func leave()                            // flushes; never reads
}
```

`changed()` must not cancel and schedule on every scroll step: it sets a timestamp, and one pending timer looks at the timestamp when it fires and goes on for what is left.

- [ ] **Step 1: Write the failing tests** in `ChatReadingPlaceKeeperTests`, with `ManualSchedule`, a `read` closure that counts its calls, and a real store.

| Test | Asserts |
|---|---|
| `testAPlaceIsReadOnceAfterTheFeedIsQuiet` | 100 `changed()` 0.01 s apart: 0 reads; `advance(0.3)`: 1 read and the store has the record |
| `testNothingIsKeptOutOfSight` | `isInSight = false`, `changed()`, `advance(1)`: no read, the old record stays |
| `testNothingIsKeptDuringARestore` | `hold = .restoring`: no read; after `.none` and `changed()`, one |
| `testAnUnfinishedRestoreKeepsTheOldRecord` | `.unfinished`: `changed()` keeps nothing; `readerActed()` then 0.3 s keeps |
| `testFifteenSecondsAtTheEndInSightReplaceTheRecord` | `.unfinished`, `atEndChanged(true)`: at 14.9 s the old record, at 15 s the new one |
| `testTheFifteenSecondsMustBeInARow` | out of sight at 10 s and back: 15 s more are needed; the same for leaving the end |
| `testLeavingBeforeTheQuietTimeKeepsTheLastCapture` | a capture, `changed()`, `leave()` at 0.1 s: no new read, a second store over the defaults has the first capture |
| `testACrashLosesAtMostTwoSeconds` | captures at 0 and 3 s, no `leave()`: at 4 s a second store has the first one |
| `testAQuickSwitchStoresNothingUnderTheWrongKey` | show A, `changed()`, show B at 0.1 s, show A at 0.2 s, `advance(1)`: no record under B, and A's is unchanged unless `changed()` came after the last `show` |
| `testOneChatInTwoFeedsKeepsTheLastChange` | two keepers with one store: 2 captures after 1, then `leave()` of 1: the record of 2 stays |
| `testNoPlaceMeansNoReading` | `show(nil)`: no read, ever |

In `BottomUpPlaceTests`: `testTheTopmostRowAndItsHiddenPart` (rows of 100 pt, view of 300 pt, 40 pt of the third row above the top → that name, 40), `testARowOfThePreviousChatIsNotTheTopmost` (its frame is on screen, its name not in `names`), `testAFooterItemThatFillsTheViewGivesTheEndOfTheNewestRow` (the newest row, hidden = its height).

- [ ] **Step 2: Run** `make chat-test FILTER='ChatReadingPlaceKeeperTests|BottomUpPlaceTests'`. Expected: the build fails on the missing names.
- [ ] **Step 3: Implement** both. `onChange` is called from `scrolled()`, `itemMoved` and the end of a layout pass.
- [ ] **Step 4: Run** the same command and `make chat-test FILTER='BottomUpScrollInputTests|NewestRowsTests|ShortChatLayoutTests'`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(chat): capture the reading place when the feed is still`.

---

### Task 3: One scroll path

**Depends on:** none; must land before Task 4. **Weight:** hard. **Spec:** §5.5, §5.10 (first row of the limits), §7, §8, C3, C9; P4, P13.

**Files:**
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/ChatFollowingScroll.swift`, `ChatFeedView.swift`, `ChatConversationView.swift` (`feedContext(composer:partActions:)` sets `follow`: the iPhone's main chat), and the screens of the table below
- Test: create `WatchtowerChat/Tests/ChatUITests/ChatFeedOnePathTests.swift`; modify `ChatUIPhoneParityTests`, `ChatFeedScrollCostTests`, `ChatFeedReaderPlaceTests`, `ChatFeedNewestRowTests`, `ChatFeedBlankProbeTests`, and the plain-path case of `WatchtowerMobile/Tests/BottomAnchoredScrollPhoneTests.swift`

**Interfaces:**
- Consumes: nothing.
- Produces: `ChatFeedView` always builds `ChatFollowingScroll`; a context without `follow` gets `ChatFeedFollow(conversationID: conversationID)` with `anchorsBottom = true`. The reader's own send is told apart from a turn started elsewhere by a counter. **`reader` has no default**, so the compiler names every screen that does not pass it:

```swift
/// What the reader does on this screen, as counters the host's models raise. The feed notes both values when it opens
/// and acts on a change.
public struct ChatReaderSignals: Equatable, Sendable {
    public var ownSends: Int     // a press that sends: send, retry, regeneration, edit; a change goes to the end (C9)
    public var edits: Int        // the reader changed the composer's text by hand
    public static let none: ChatReaderSignals      // a feed with no composer
    public init(ownSends: Int, edits: Int)
}
extension ChatFeedView { public init(messages: [ChatFeed.Message], context: ChatFeedContext, reader: ChatReaderSignals) }
extension ChatConversationModel {
    public private(set) var ownSends: Int
    public func readerSignals(of composer: ChatComposerModel) -> ChatReaderSignals
}
extension ChatComposerModel { public private(set) var edits: Int }
```

A **queued message** that goes out by itself when the answer ends (`ChatComposerModel.sendHead`) does not count: the reader pressed nothing at that moment and may be reading above the end. A reader at the end follows it as any new row. `edits` rises from the text field's binding only: a draft restored on opening, a chat switch and a queue put back in the field do not raise it.

Every screen with a feed, and where its signals come from:

| Screen | Source of `reader` |
|---|---|
| iPhone main chat (`ChatUI/Feed/ChatConversationView.swift`); Mac main chat and ⌘/ panel (`ChatThreadView.swift`) | `conversation.readerSignals(of: composer)` |
| iPhone Tune and Watchman (`WatchtowerMobile/Sources/Features/Inbox/InboxTuneSheet.swift`; their context is built in `InboxTuneSession.swift`, not by the shared `feedContext`, so `follow` with `anchorsBottom` is set there too) | `session.conversation.readerSignals(of: session.composer)` |
| Mac embedded chats (`EmbeddedChatView.swift`), Tune (`InboxTuningPanel.swift`), Watchman (`WatchmanChatPane.swift`) | `EmbeddedChatEngine`'s own counters, raised where it sends and in its field's binding |
| Mac session chat (`Views/Workbench/SessionChatView.swift`) | its composer's counters |
| Mac subagent view (`SessionChatSubagentView.swift`) | `.none`: it has no composer |

- [ ] **Step 1: Measure before anything is deleted.** Add to `ChatFeedScrollCostTests` `testTheFollowingPathCostsAsMuchAsThePlainOne`: the main chat's context with `follow` + `anchorsBottom` against `plainContext()`, for opening 60 messages, 80 scroll steps, and an answer that grows by 40 lines; each the median of 3 after a warm-up, in `instructions()`; assert ratio ≤ 1.1. Add the same case to `BottomAnchoredScrollPhoneTests`. Run `make chat-test FILTER=ChatFeedScrollCostTests/testTheFollowingPathCostsAsMuchAsThePlainOne`, then the phone case. Write both rows of numbers into the task report. **Over 1.1: stop, keep `plainScroll`, report.** Commit `test(chat): the following path costs what the plain one does`.
- [ ] **Step 2: Write the failing tests** in `ChatFeedOnePathTests`, with `open`/`settle`/`scroll` moved from `ChatFeedReaderPlaceTests` into a shared helper file `HostedFeed.swift`:

| Test | Asserts |
|---|---|
| `testANewMessageLeavesAReaderAboveTheEnd` | main chat context, scrolled up 600 pt, a new agent message: every row in view keeps its y within 1 pt |
| `testAnOwnSendGoesToItsBubble` | scrolled up, `provisional` appears and `ownSends` rises: the bubble is in view; the same with a tall footer, where the newest end is shown |
| `testATurnOfSomeoneElseLeavesAReaderAboveTheEnd` | `isTurnRunning` and a new owner row with `ownSends` unchanged: nothing moves, in the main chat's and in an embedded chat's context |
| `testAQueuedMessageThatGoesByItselfLeavesAReaderAboveTheEnd` | a real `ChatComposerModel` over `FakeChatClient`: a message queued while an answer runs, the reader scrolls up 600 pt, the answer ends and the message goes: every row in view keeps its y, `ownSends` is unchanged; the same at the end: the sent row is in view |
| `testEveryPressThatSendsCounts` | send, `sendFixed`, `sendArtifactComments`, retry, regenerate, edit: `ownSends` rises by 1 each |
| `testAReaderAtTheEndFollowsATurnOfSomeoneElse` | at the end: the newest row is in view |
| `testJumpToLatestShowsAboveTheEndAndLeads` | the button is there only above the end; pressed, the newest row is in view |
| `testAShortMainChatSitsAtTheBottom` | 2 messages: the last row ends at the view's bottom margin |
| `testAFocusNotLoadedYetIsWaitedFor` | a focus on message 5 with 61–120 loaded: `onFocusApplied` is not called; 1–60 arrive: message 5 is in view, called once |

In `ChatUIPhoneParityTests`: `testTheMainChatFollows` — its context has a `follow` with `anchorsBottom`.

**One test per screen, over its real view and a fake client:** scrolled 600 pt up, a message is sent through the screen's own composer, and its row or bubble is in view. `testAnOwnSendInTheMainChatGoesToTheEnd`, `testAnOwnSendInAnEmbeddedChatGoesToTheEnd`, `testAnOwnSendInASessionChatGoesToTheEnd` in the new `WatchtowerDesktop/Tests/ChatReaderSignalsTests.swift`; `testAnOwnSendInTuneGoesToTheEnd`, `testAnOwnSendInWatchmanGoesToTheEnd`, `testAnOwnSendInTheMainChatGoesToTheEnd` in the new `WatchtowerMobile/Tests/ChatReaderSignalsPhoneTests.swift` (these also check `follow` with `anchorsBottom`). `testADraftPutBackIsNotTyping` (ChatUI): a restored draft, a chat switch and a returned queue leave `edits` as it was; a typed letter raises it.

- [ ] **Step 3: Run** `make chat-test FILTER='ChatFeedOnePathTests|ChatUIPhoneParityTests'`. Expected: the new tests FAIL on movement or on the missing button; the parity test on a nil `follow`.
- [ ] **Step 4: Implement**, and delete `plainScroll` and `focusRow(in:)` once unused. The callers of `ChatConversationModel.sendTurn` that answer a press (`send`, `sendFixed`, `sendArtifactComments`, `turn`) raise `ownSends` before they send; `sendHead` does not. `EmbeddedChatEngine` and the session chat's composer raise theirs in the same way, a queued line excepted. If `jumpToEnd` of the chat-finish branch is in main by now, merge main and move it into `ChatFollowingScroll`.
- [ ] **Step 5: Move the guard tests.** The "without `follow`" half of each case runs with `follow` + `anchorsBottom`; every assertion stays. The measuring test of Step 1 now has nothing to compare with: it goes with `plainContext()`, and its numbers stay in the report.
- [ ] **Step 6: Run** `make chat-test` (whole package, once), `make test-swift FILTER='EmbeddedChat|ChatViewModel|ChatReaderSignalsTests'`, `make lint-swift`, `make mobile-gen`, `make mobile-test SIM='iPhone 17' MOBILE_FILTER='BottomAnchoredScrollPhoneTests|ChatReaderSignalsPhoneTests'`. Expected: PASS.
- [ ] **Step 7: Look at the button** where it is new. Add one frame each of the Mac's main chat and ⌘/ panel (`DesignShotCatalog`) and of the iPhone's main chat, Tune and Watchman (`ScreenshotTourTests`, the `chat` and `inbox` shots), scrolled above the end. Run `make desktop-shots` and `make mobile-shots SIM='iPhone 17' SHOTS_ONLY=chat`, then `SHOTS_ONLY=inbox`. The button looks as it does in the session chat and covers neither the composer nor the Tune sheet's proposals. The frames go into the PR, beside one of the session chat's button; there is no new design to approve.
- [ ] **Step 8: Commit** `feat(chat): one scroll path for every chat`.

---

### Task 4: Open at the place

**Depends on:** Tasks 2, 3. **Weight:** hard. **Spec:** §5.2, §5.3 (footer items), §5.4 rules 1–4 and 6, §5.7, §8; P5, P6, P7, P7a, P7b, P7c, P7d.

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Feed/ChatPlaceRestore.swift`
- Modify: `BottomUpScroll.swift`, `ChatFollowingScroll.swift`, `ChatFeedView.swift`
- Test: create `WatchtowerChat/Tests/ChatUITests/ChatFeedReadingPlaceTests.swift`, `ChatPlaceRestoreTests.swift`; modify `ChatFeedScrollCostTests.swift`

**Interfaces:**
- Consumes: Tasks 1–3. `ChatReaderSignals.ownSends` changed since the opening is `.sent`, `edits` changed is `.typed`.
- Produces:

```swift
extension ChatFeedContext {
    public var readingPlace: ChatReadingPlace?        // nil: no place is kept
    public var isInSight: Bool                        // default true
    public var onFocusApplied: (() -> Void)?          // moved here from ChatFeedFollow
    public var onFocusAbandoned: (() -> Void)?
    public var liveReplyName: String?                 // the row name the answer in the footer will have
}
extension ChatFeedFollow { public var focusIsPager: Bool }     // Workchat's earlierAnchor: rule 1 ignores it

/// Pure: what an opening feed does. One value per opening.
struct ChatPlaceRestore {
    struct Row: Equatable { var name: String; var id: Int64?; var writtenAt: Date? }   // id: nil when not ordered
    struct Input { var rows: [Row]; var hasEarlier: Bool; var isTurnRunning: Bool; var focus: Int64?; var now: Date }
    enum Step: Equatable {
        case end, stay
        case place(item: String, hidden: CGFloat)
        case focus(Int64)
        case loadEarlier                              // Task 5 carries it out; here it counts as .stay
        case wait                                     // rows are not there yet
    }
    enum ReaderAct { case scrolled, sent, typed, jumped }

    init(record: ChatReadingPlaceRecord?, openedAt: Date)
    mutating func step(_ input: Input) -> Step        // asked on opening and at each change of the rows
    mutating func reader(_ act: ReaderAct)
    var hold: ChatReadingPlaceKeeper.Hold { get }
    var abandonsFocus: Bool { get }                   // the feed calls onFocusAbandoned, once
}

extension BottomUpPlace {
    /// Puts the top of the view `hidden` points below the row's top, clamped to the row, before the next frame is drawn.
    func show(_ name: String, hidden: CGFloat)
}
```

- [ ] **Step 1: Write the failing policy tests** in `ChatPlaceRestoreTests`: no record → `.end`; `atEnd` and the same newest row → `.end`; `atEnd`, newer rows written before `openedAt` → `.place`; the item loaded → `.place(item, hidden)`; a focus wins over a record, and `focusIsPager` does not; empty rows → `.wait`; a later change with a missed row (written before the opening, 60 s late) → `.place` again, with a live row only → `.stay`; a row without a time counts as missed in the first change only; after `reader(_:)` every change → `.stay`; a focus the reader left sets `abandonsFocus` once and `hold == .unfinished`.
- [ ] **Step 2: Run** `make chat-test FILTER=ChatPlaceRestoreTests`. Expected: the build fails. Implement `ChatPlaceRestore`, run again: PASS. Commit `feat(chat): decide where an opening chat goes`.
- [ ] **Step 3: Write the failing feed tests** in `ChatFeedReadingPlaceTests`, on `HostedFeed` with a real store. "At the same text" means the same row at the same y within 2 pt.

| Test | Promise | Asserts |
|---|---|---|
| `testAChatOpensAtTheSameTextInsideALongAnswer` | P5 | 400-line answer, 200 lines in: closed, built anew, the same y; "Jump to latest" shows |
| `testTheFirstFrameIsAlreadyAtThePlace` | P5 | the first drawn frame after mounting has the row, not the end |
| `testAnUnchangedChatLeftAtTheEndOpensAtTheEnd` | P5 | offset 0, following |
| `testAnAnswerThatGrewOpensAtTheTextLastSeen` | P5 | left at the end while a turn ran, 100 lines more: the same text at the top |
| `testHiddenPointsAreClampedToAShorterRow` | P5 | a row of 60 pt with `hidden` 900: its end is at the top of the view or the feed is at its end |
| `testAFeedBuiltAnewReturns`, `testASwitchAwayAndBackReturns` | P6 | A → B → A in one feed, and with two feeds |
| `testASearchHitWinsOnce` | P7, P7c | focus loaded: shown, `onFocusApplied` once; out of sight and back: the place, not the hit |
| `testThePagersFocusIsNotASearchHit` | P7 | `focusIsPager`: the place is restored, the record unchanged |
| `testOutOfSightNothingMovesAndNothingIsKept` | P7a | `isInSight` false, a new row, a started turn: the same y, the same record; back in sight: at the place |
| `testJumpToTheEndOutOfSightDropsThePlace` | P7a | only if `jumpToEnd` is in the branch; otherwise the test and the code come with the merge, and the report says so |
| `testAnAnswerInTheFooterStaysThePlaceWhenItBecomesARow` | P7b | `liveReplyName` |
| `testACardThatFillsTheViewGivesTheEndOfTheLastRow` | P7b | reopened: the first footer item at the top; without the items: the end |
| `testAFocusTheReaderLeftIsGivenUp` | P7d | a scroll, a send, a typed letter, a jump, each: `onFocusAbandoned` once, the late rows move nothing, the next return restores the place |
| `testALineUnderTheFeedLeavesItAtTheEnd` | §8 | the view gets 40 pt shorter at the end: still at the end |
| `testAFeedWithoutAPlaceIsAsBefore` | — | `readingPlace` nil: the end; the defaults have no key |

- [ ] **Step 4: Run** `make chat-test FILTER=ChatFeedReadingPlaceTests`. Expected: FAIL, the feed opens at offset 0.
- [ ] **Step 5: Implement.** `ChatFollowingScroll` owns one keeper and one `ChatPlaceRestore` per opening; a new opening is: mounting, another `readingPlace.key`, `isInSight` from false to true. An estimated row height may move the target, so `show` places again after each layout pass until the row's own frame is known, inside one `willJump(toEnd: false)`.
- [ ] **Step 6: Speed.** In `ChatFeedScrollCostTests`: `testOpeningAtAPlaceCostsAtMostTwice` (a place among 60 against the end, ≤ 2) and `testAStoreCostsNextToNothing` (with a store against without one: open at the end, scroll, growth, each ≤ 1.1), medians of 3 after a warm-up.
- [ ] **Step 7: Run** `make chat-test` once and `make lint-swift`. Expected: PASS. **Commit** `feat(chat): a chat opens where its reader left it`.

---

### Task 5: Places and hits that are not loaded

**Depends on:** Task 4. **Weight:** hard. **Spec:** §5.4 rules 1, 5, 6 and "two steps", §5.9, C6–C9; P7d, P7e, P8, P9.

**Files:**
- Modify: `ChatPlaceRestore.swift`, `ChatFollowingScroll.swift`, `ChatFeedView.swift`, `WatchtowerChat/Sources/ChatUI/Models/ChatConversationModel.swift`, `WatchtowerChat/Sources/ChatUI/Feed/ChatConversationView.swift`, `WatchtowerMobile/Sources/Features/Chats/RelayChatClient.swift`
- Test: create `WatchtowerChat/Tests/ChatUITests/ChatReadingPlaceLoadTests.swift`; modify `ChatPlaceRestoreTests`, `ChatFeedScrollCostTests`, `WatchtowerMobile/Tests/RelayChatClientTests.swift`, `BottomAnchoredScrollPhoneTests.swift`

**Interfaces:**
- Consumes: Task 4.
- Produces:

```swift
public enum ChatEarlierOutcome: Equatable, Sendable {
    case loaded          // the loaded messages changed
    case nothing         // no earlier messages
    case offline         // refused because the client is not connected
    case failed          // refused, or no answer, while connected
    case replaced        // the chat or its branch changed meanwhile
}
extension ChatConversationModel {
    @discardableResult public func loadEarlier() async -> ChatEarlierOutcome
    /// How long a hit waits for the engine's own feed or for a link; nil: the first snapshot judges (the Mac).
    public var focusPatience: TimeInterval?
    /// The feed shown is the client's kept copy; a copy never judges a hit.
    public private(set) var showsKeptCopy: Bool
    public func abandonFocus()
}
extension ChatFeedContext {
    /// Loads one earlier page for a restore; nil: the surface cannot load more.
    public var loadEarlierPage: (@MainActor () async -> ChatEarlierOutcome)?
}
extension ChatPlaceRestore {
    static let jumpWindow: TimeInterval = 3
    static let loadLimit = 300
    mutating func paged(_ outcome: ChatEarlierOutcome)
}
```

Two owners, no overlap: the **restore** pages for a place, the **model** (`followFocus`) pages for a hit, and a set focus keeps the restore from paging. How the kept copy is told from the Mac's feed: `RelayChatClient` yields its copy first; give `ChatClient`'s feed event for it its own mark (`.snapshot(feed, kept: true)` or the nearest existing shape) rather than guessing from its content.

- [ ] **Step 1: Write the failing policy tests** in `ChatPlaceRestoreTests`: an unloaded item with `hasEarlier` → `.loadEarlier`; at 300 rows, with nothing earlier, or with a first id already older than the item → `.stay` with `hold == .none` (the record may be replaced); `paged(.failed)` and `.offline` → `.stay`, `.unfinished`; the item loaded at 2.9 s → `.place`, at 3.1 s → `.stay` and `.unfinished` while pages go on; `.typed`, `.scrolled`, `.sent`, `.jumped` while loading → `.stay`.
- [ ] **Step 2: Write the failing model and feed tests** in `ChatReadingPlaceLoadTests`, with `FakeChatClient` (give it a scripted answer per page and a hand-driven clock):

| Test | Promise | Asserts |
|---|---|---|
| `testAPlaceFourPagesBackIsLoadedAndShown` | P8 | 60 loaded, item at 250 back: 4 pages asked, the row at its y |
| `testAtMostThreeHundredAreLoaded` | P8 | item at 400 back: 4 pages, the end |
| `testADeletedPlaceOpensAtTheEnd` | P8 | pages reach past the id: no further page, the end, the next capture replaces the record |
| `testAFailedPageKeepsTheRecord` | P8 | also after a new message; the next opening asks again |
| `testFifteenSecondsAtTheEndReplaceAnUnreachedPlace` | P8 | at 15 s in sight the record is the end |
| `testLoadingNeverMovesAReaderWhoActed` | P9 | scrolled, sent, typed, each: a late page leaves every row in place |
| `testNoJumpAfterThreeSeconds` | P9 | page at 3.1 s: the end stays, the record stays |
| `testSomeoneElsesTurnDuringALoadMovesNobody` | P9 | |
| `testAPageOfAnEarlierOpeningIsIgnored` | P9 | opened, closed, opened again before the page comes: one jump at most, the second opening's |
| `testADeletedHitIsGivenUp`, `testAHitOnAnotherBranchIsGivenUp`, `testAHitWhosePageFailsIsGivenUp` | P7d | `focusMessageID` nil, the view at the end, a late page moves nothing |
| `testAHitNewerThanTheCopyWaitsForTheMacsFeed` | P7e | kept copy to 100, hit 140: no page asked, focus kept; a feed to 120: still kept; a feed to 150: shown |
| `testAHitWithNothingLoadedIsNotJudged` | P7e | empty feed: no page, focus kept |
| `testAHitIsGivenUpAfterThePatience` | P7e | 30 s with no feed: nil |
| `testAPageRefusedOfflineIsAskedForAgainOnReconnect` | P7e | `.offline` at 0 s, `.connected` at 10 s: the page is asked for once more and the hit shown; offline until 30 s: given up |
| `testOnTheMacTheFirstSnapshotJudges` | P7e | `focusPatience` nil, hit missing: given up at once |

In `RelayChatClientTests`: `testTheKeptCopyIsMarked`, `testAPageRefusedOfflineIsNotAFailure` (the model gets `.offline`, not `.failed`), `testAPageTheCopyHoldsIsReadOffline`.

- [ ] **Step 3: Run** `make chat-test FILTER='ChatPlaceRestoreTests|ChatReadingPlaceLoadTests'`. Expected: the build fails on `ChatEarlierOutcome`, and after the type is there the tests FAIL.
- [ ] **Step 4: Implement.** `followFocus` pages only when the hit is older than the first loaded message and something is loaded. The page and the jump land in one layout, as in §5.10.
- [ ] **Step 5: Speed.** `testLoadingToThreeHundredAndJumpingCostsAtMostTwice` in `ChatFeedScrollCostTests` (against opening at the end, ≤ 2). Put this case and the two of Task 4 into `BottomAnchoredScrollPhoneTests` as well.
- [ ] **Step 6: Run** `make chat-test` once, `make lint-swift`, `make mobile-test SIM='iPhone 17' MOBILE_FILTER='RelayChatClientTests|BottomAnchoredScrollPhoneTests'` (if the recipe takes one class, two runs, one after the other). Expected: PASS. **Commit** `feat(chat): load the pages a reading place or a search hit needs`.

---

### Task 6: The Mac's chats

**Depends on:** Task 5. **Weight:** hard. **Spec:** §5.2, §5.7, §5.8, non-goals; P7a, P7c, P10.

**Files:**
- Create: `WatchtowerDesktop/Sources/Services/ChatReadingPlaces+Mac.swift` (the app's `ChatReadingPlaceStores`, the key rules, the feed-window probe)
- Modify: `App/AppState.swift`, `Views/Chat/ChatThreadView.swift`, `Views/Chat/Embedded/EmbeddedChatView.swift`, `InboxTuningPanel.swift`, `WatchmanChatPane.swift`, the workbench's `SessionChatView.swift`, `ViewModels/ChatViewModel.swift`, `Views/Settings/DataSettings.swift`, all under `WatchtowerDesktop/Sources/`
- Test: create `WatchtowerDesktop/Tests/ChatReadingPlaceMacTests.swift`; modify `ChatViewModelShellTests.swift`

**Interfaces:**
- Consumes: `ChatReaderSignals` (wired for every screen in Task 3), `ChatReadingPlaceStores`, `ChatReadingPlace`, `ChatFeedContext.readingPlace/isInSight/loadEarlierPage/onFocusApplied/onFocusAbandoned/liveReplyName`, `ChatFeedFollow.focusIsPager`.
- Produces:

```swift
enum ChatReadingPlaceKey {
    static func conversation(_ id: Int64) -> String                 // "chat:<id>"
    static func embedded(_ key: EmbeddedChatKey, isKept: Bool) -> String?
    static func session(_ id: Int64) -> String                      // "session:<id>"
}
extension AppState { var readingPlaces: ChatReadingPlaceStores { get } }   // scope: databaseManager.dbPool.path
extension View { func feedInSight(_ inSight: Binding<Bool>) -> some View } // the feed's own window
extension ChatThreadView { var isUnderHelper: Bool { get set } }            // init parameter, default false
enum ChatFeedSight { static func isInSight(window: Bool, underHelper: Bool) -> Bool }   // window && !underHelper
```

- [ ] **Step 1: Write the failing tests** in `ChatReadingPlaceMacTests`:
  - `testEverySurfaceHasItsKey`: the main chat and the ⌘/ panel `chat:7`; an embedded chat with a conversation id `chat:7`; a target's chat without one `context:target:3`; a session chat `session:5`; a subagent's view (`SessionChatSubagentView`) none, and scrolling it leaves the place of `session:5` unchanged.
  - `testTheNonGoalsHaveNone`: `SetupAssistantPanel`, `ConnectAssistantPanel`, the subagent view and `EmbeddedChatRows` give nil; a new chat with no id gives nil, and gets its key when its id comes without moving the view.
  - `testTwoWorkspacesDoNotMix`.
  - `testInSightFollowsTheFeedsOwnWindow`: a table over (visible, minimised, `occlusionState` has `.visible`, app hidden) → only (true, false, true, false) is in sight; a second visible window does not change it.
  - `testACoveredWindowKeepsThePlace`: hosted feed, the probe says covered, 5 rows and a started turn come: the same record; uncovered: the old text is in view.
  - `testAnOpenHelperKeepsThePlaceOfTheChatUnderIt` (§5.7): a hosted `ChatThreadView` with a visible window; `isUnderHelper` goes true, 5 rows and a started turn come: the text in view and the record are unchanged; it goes false: the old text is in view.
  - `testRemoveEverythingClosesTheStores`: `removeEverything`'s order is `closeAll()` first; a feed still on screen writes nothing after it. Inject the directories; never touch the real preferences.
  - `testTypingStopsALateJumpOnEveryScreen`: the main chat, an embedded chat, the session chat, each over its real view: a place 2 pages back, a letter typed in the screen's own field, then the page comes: no row in view moves.
  - `testQuittingWritesThePlace`: the app's terminate path calls `flushAll()`.

  In `ChatViewModelShellTests`: `testASearchHitIsClearedOnceShown` and `testASearchHitGivenUpIsCleared`, for `open(_ hit:)` and for `reviewActions`.
- [ ] **Step 2: Run** `make test-swift FILTER='ChatReadingPlaceMacTests|ChatViewModelShellTests'`. Expected: the build fails on the missing names.
- [ ] **Step 3: Implement.** Warn session #532 before `ChatThreadView.swift`. `EmbeddedChatFeed.context(follows:)` sets the key for every embedded chat in one place, plus `liveReplyName`; `SessionChatView` sets `focusIsPager` when the focus is `earlierAnchor`, and its `loadEarlierPage` wraps the window's and the store's paging. `ChatThreadView` sets `isInSight` from `ChatFeedSight`. The helper itself is on the chat-finish branch (`ChatHelperCover` in `ChatView.swift`). Whichever of the two lands second passes "a helper is open" as `isUnderHelper` in `ChatView` and adds `testAnOpenHelperPutsTheMainChatOutOfSight` over the real `ChatView` state; if this branch is first, session #532 is told so in writing before the merge, and the PR names it. The window probe listens to occlusion, miniaturise and app hide notifications; it does not poll.
- [ ] **Step 4: Run** the same command, `make test-swift FILTER='EmbeddedChat|SessionFeedWindowTests|SessionChatViewTests|WorkbenchesFeedStoreTests|RunAutomationShortcutTests'`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(desktop): every kept chat on the Mac opens where it was left`.

---

### Task 7: The iPhone's chats

**Depends on:** Task 5. **Weight:** hard. **Spec:** §5.2, §5.4 "two steps" and "phone session chat", §5.6, §5.7; P7a, P7c, P11, P12.

**Files:**
- Modify, under `WatchtowerMobile/Sources/`: `App/DeviceSettings.swift`, `App/AppRoot.swift`, `Features/Chats/ChatConversationView.swift`, `Features/Chats/ChatsCenter.swift`, `Features/Inbox/InboxTuneSheet.swift`, `Features/Workbench/SessionChatView.swift` (`BubbleFeed`), `Features/Workbench/WorkchatView.swift`, `Features/Workbench/SessionChatViewModel.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/BottomUpScroll.swift` (covered feed), `ChatConversationView.swift` (the focus is set once)
- Test: create `WatchtowerMobile/Tests/ChatReadingPlacePhoneTests.swift`; modify `SessionChatTimingTests`, `SettingsWiringTests`, `BottomAnchoredScrollPhoneTests`; run `make mobile-gen` for the new file

**Interfaces:**
- Consumes: as Task 6, plus `ChatConversationModel.focusPatience` (set to `RelayChatClient.recordPatience` in seconds).
- Produces: `BubbleFeed(readingPlace: ChatReadingPlace?, isInSight: Bool, reader: ChatReaderSignals, rows: [BubbleFeedRow], onPlaceReached: () -> Void, items:)` with `BubbleFeedRow { name: String; writtenAt: Date? }`. The keeper and the restore are those of Tasks 2 and 4; `BubbleFeed` has no copy of their rules. `reader` has no default here either. **The phone's session chat is the Workchat** (`WorkchatView`), the only one with a composer: it passes `session:<id>` and its composer's counters, raised as in Task 3. `SessionChatView` on the phone is a subagent's read-only report: it passes `readingPlace: nil` and `reader: .none`, so it opens at the end and never writes the place of its session, whose id it shares.

- [ ] **Step 1: Write the failing tests** in `ChatReadingPlacePhoneTests`:

| Test | Asserts |
|---|---|
| `testTheKeptCopyThenTheFreshOneKeepThePlace` | copy, then at 60 s a feed with 5 rows written before the opening: the same text at the top, the rows below it |
| `testALiveMessageIsFollowedAtTheEnd` | a row written after the opening, the reader at the end: in view |
| `testTheBackgroundAndBackReturnsToThePlace` | scene inactive: flushed to the defaults; rows come; active: the old text |
| `testAScreenOverTheChatKeepsItsPlace` | a pushed screen covers the feed, rows come, popped: the old text |
| `testAWorkchatOpensAtItsPlace` | `BubbleFeed` and `WorkchatEntryRow.feedItems` with entry ids as names |
| `testASubagentReportLeavesItsSessionsPlaceAlone` | `session:5` has a place; the real `SessionChatView` of a subagent of session 5 opens at the end, is scrolled and closed: the stored place is unchanged |
| `testTypingStopsALateMoveInAWorkchat` | the Workchat over its real view: opened at a place, a letter typed, missed rows come: no row in view moves |
| `testAnOwnSendInAWorkchatGoesToTheEnd` | the Workchat over its real view, scrolled 600 pt up, a message sent from its composer: its bubble is in view |
| `testASessionPlaceOutsideItsThreeHundredEntriesOpensAtTheEnd` | no page is asked for |
| `testTuneAndWatchmanHaveTheirPlaces` | key `chat:<id>`, the hub's store |
| `testTypingStopsALateJump` | the main chat, over its real view: a place 2 pages back, a letter typed in its field, then the page comes: no row in view moves |
| `testTypingInTuneAndWatchmanStopsALateMove` | their real sheet: opened at a place, a letter typed, then missed rows come: no row in view moves |
| `testATunePlaceOlderThanItsRecordOpensAtTheEnd` | `hasEarlier` false, `loadEarlierPage` nil: no page is asked for, the end, the next capture replaces the record |
| `testASearchHitIsUsedOnce` | the route's message is shown, the screen appears again: the place, not the hit |
| `testTwoHubsDoNotMix` | |

  In `SettingsWiringTests`: `testRemovingAHubRemovesItsPlaces` (the defaults key is gone, the old store writes nothing more). In `SessionChatTimingTests`: `testAChatOpenedAtAPlaceEndsItsMeasurementThere`. In `BottomAnchoredScrollPhoneTests`: `testACoveredFeedHoldsItsTextFromTheFirstGrowth` (cover, the newest row grows once: the rows in view keep their y within 1 pt; a second cover gives the same).
- [ ] **Step 2: Run** `make mobile-gen`, then `make mobile-test SIM='iPhone 17' MOBILE_FILTER=ChatReadingPlacePhoneTests`. Expected: the build fails on the new `BubbleFeed` parameters.
**The iPhone's Tune and Watchman chats load no older messages** (the phone pages no Tune record, `InboxTuneSession.feedContext`), so the 300-message search does not apply: a place older than the newest messages the tower sends opens at the end. This plan does not add paging there.

- [ ] **Step 3: Implement.** `AppRoot` owns one `ChatReadingPlaceStores`; a hub's screens take their store from it once; the hub's removal calls `remove(scope:)` next to `removeChoices`, which also removes the defaults key. `scenePhase` other than `.active` calls `flushAll()` and sets `isInSight` false. `BottomUpPlace` keeps the frames while the probe's view is out of the window, and drops them as today otherwise.
- [ ] **Step 4: Run** the four test classes one after the other, then `make chat-test FILTER='BottomUpPlaceTests|ChatUIPhoneParityTests'` and `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): every kept chat on the iPhone opens where it was left`.

---

### Task 8: The limits against the starting commit, and the documents

**Depends on:** Tasks 6, 7. **Weight:** mechanical. **Spec:** §5.10 (second row of the limits), §9; P13, P14.

**Files:**
- Modify: `docs/features/session-chat-feed.md`, `unified-chat.md`, `files-outside-db.md`, their summaries in `docs/features/README.md`; `docs/guide/features/ai-chat.md`, `iphone-chat.md`, `iphone-workbench.md`, and the session chat's page under `docs/guide/features/workbench/`, by `docs/guide/WRITING.md`
- Not committed: the measuring file

**Interfaces:** none.

- [ ] **Step 1: Measure.** One test file that uses only API both commits have, put into a checkout of the branch's starting commit (`git merge-base origin/main HEAD`) and into this branch: the main chat and an embedded chat, open at the end, 80 scroll steps, an answer that grows by 40 lines; the median of 3 after a warm-up, in instructions, on the Mac and in the simulator. Make a table old / new / ratio for the PR. **A ratio over 1.1 blocks the merge: report it, change no limit.**
- [ ] **Step 2: Write the notes.** They say: where a chat opens and when it opens at its end; per device; the limit of 300 messages and of 3 s, and that the iPhone's Tune and Watchman chats load nothing older; a queued message that goes by itself moves nobody; C3 (a message no longer pulls a reader down) and C9; the new preference, what it holds and when it is removed. In the guide, plain words, no internals.
- [ ] **Step 3: Check** `go test ./docs/...` (the guide's own tests) and `bash scripts/leak-check.sh origin/main..HEAD`. Expected: PASS, no findings.
- [ ] **Step 4: Commit** `docs(chat): a chat opens where it was left`.

## After the tasks (controller)

1. Claude and codex review the whole branch; findings are fixed.
2. The full gate once: `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, the leak check, and the other CI jobs that run locally.
3. One PR into main with the numbers of Tasks 3, 4, 5 and 8, and the manual checks of §6 listed as not done: a real iPhone (a drag during a restore, a return from the background, a long chat at a place next to the same chat at its end) and a Mac with a locked screen. They go to the owner as a check before the release.
