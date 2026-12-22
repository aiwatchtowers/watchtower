# macOS dictation in every text field: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One app-wide mic starts macOS dictation in whatever text field has the keyboard, and the app's own dictation is gone.

**Architecture:** `DictationMicController` watches the key window and its first responder, and resolves a dictation target with a pure rule. A mic presenter draws one non-key panel (a subview in popovers) beside that target and sends `startDictation:` on a click. Quick Capture and the web editors use the same controller. The old engine, its Settings, its recorder handshake and the Go cleanup command are deleted after the new path works.

**Tech Stack:** Swift 5.10 language mode, AppKit and SwiftUI (macOS 14+), WKWebView, XCTest, Go 1.26.

**Spec:** `docs/superpowers/specs/2026-12-22-macos-dictation-design.md` (approved, ask #2968; its section "Changes after the approval" came from the review of this plan, ask #2969, and wins over the older text). "S1", "F1" and "P1" below are its parts. Read the ones a task names before you start it.

**Board:** target #3483. Branch `wt/session-13-3`, one PR into main.

## Global Constraints

- The repository is public: synthetic test texts, no live-install data, no local absolute paths.
- The selector is `startDictation:`. `NSApp.responds(to:)` is asked first. A click only starts; nothing in the app stops dictation.
- **No test sends the real action, reads the real preference or opens System Settings.** They use the injected closures of `MacDictation`.
- Preference: `Dictation Enabled`, domain `com.apple.assistant.support`, read at each use, never cached. 1 = on. 0 or missing = not known to be on.
- Copy, exactly: accessibility label "Dictate"; tooltip "Dictate with macOS"; popover title "Turn on Dictation"; menu item "Open Dictation Settings…"; alert "Replace your notes?" with "Replace" and "Cancel".
- Numbers: anchor narrower than 80 pt → mic outside; mic 26 pt, inset 6 pt; web editor strip 30 pt; Quick Capture title 80 characters.
- The mic never takes the keyboard, never covers text, and never appears for a `SecureField` or a `DictationExcluded` field.
- `learn.dictationUsed` (`LearnInputs.dictationUsedKey`) is only ever set to true. No text is stored or logged, only lengths are compared.
- No migration. Old `UserDefaults` keys and downloaded models stay where they are.
- Tests wait for no real seconds: the next main-loop turn is an injected `schedule` closure.
- Every test is seen failing first, for the reason it names. No guard test is loosened except as the spec's "Guard tests touched" says.
- Desktop rules: `docs/design/desktop-style-guide.md` and "Swift / Desktop conventions" in `docs/review/review-rules.md`.
- Inner loop: `make test-swift FILTER='<A|B>'`, `make chat-test FILTER=<Class>`, `go test ./internal/<pkg>`, `make lint-swift` (Swift) or `make lint-diff` (Go). The full gate runs once, in Task 11.

## Review Focus

1. The user sends a chat message right after dictating: the field empties before it loses focus, and the use must still count for Learn. `testGrowthCountsEvenWhenTheFieldIsClearedAfterwards` (Task 1).
2. The "Turn on Dictation" popover opens and becomes key: the field's window resigns key, and the mic with its popover must not vanish. `testTheMicStaysWhileItsOwnPopoverIsKey` (Task 3).
3. The user types into the notes between "Replace" and the start of the run: the editor must already be locked, or that text is lost. `testTheEditorLocksFromReplaceOn` (Task 5).
4. A field at the edge of a small window or inside a popover has no room outside it: the mic goes below, else hides; it never lands on text or off the window. `testNoRoomAnywhereHidesTheMic` (Task 2).
5. An installed database still holds a `dictation.clean` prompt row, perhaps edited by the owner: the prompt list must not offer a prompt nothing uses. `TestGetAllSkipsRetiredPrompts` (Task 8).

## Files

| File | What it is for |
|---|---|
| `Sources/Services/MacDictation/MacDictation.swift` (new) | The system calls behind injected closures |
| `Sources/Services/MacDictation/DictationTarget.swift` (new) | Pure rule: first responder → target |
| `Sources/Services/MacDictation/DictationMicController.swift` (new) | Observing, starting, Learn growth |
| `Sources/Services/MacDictation/DictationMicPlacement.swift` (new) | Pure geometry of the mic |
| `Sources/Services/MacDictation/DictationTextRects.swift` (new) | Where the text and the caret are |
| `Sources/Services/MacDictation/DictationMicPresenter.swift` (new) | Panel, popover subview, following the anchor |
| `Sources/Services/MacDictation/DictationRepeatRule.swift` (new) | Pure rule: when to show our popover |
| `Sources/Views/Components/DictationMicView.swift` (new) | The button, its menu, the popover's content |
| `WatchtowerChat/Sources/ChatUI/Platform/macOS/DictationMicRoom.swift` (new) | How a text view says it reserved room |
| `Sources/Views/Calendar/RecordingNotesRules.swift` (new) | Pure rules of the Notes tab |
| `Sources/CodeEditorWeb/dictation.js` (new) | Reports an editable focus |
| `Sources/Views/Workbench/DictationWebEditor.swift` (new) | Web view subclass and the strip |

`Sources/…` and `Tests/…` are under `WatchtowerDesktop/` everywhere in this plan.

Order: 1 → 2 → 3; 4 after 1; 5 after 1; 6 after 2; 7 after 3, 4, 5, 6; 8 after 7; 9 after 3; 10 after 8 and 9; 11 last. Tasks 2, 4 and 5 may run side by side, and so may 9 with 4–8. Each parallel lane has its own worktree.

Spec task → plan task: T1 → 1; T2 → 2, 3; T3 → 4; T4 → 5, 6, 7; T5 → 8; T7 → 9; T6 → 10; T8 → 11.

---

### Task 1: The target rule and the controller

**Depends on:** none. **Weight:** hard. **Spec:** S1, P4, F1, F3, F4.

**Files:**
- Create: `Sources/Services/MacDictation/{MacDictation,DictationTarget,DictationMicController}.swift`
- Modify: `Sources/App/AppState.swift` (a `let dictationMic`, started in `initialize()`), `Sources/App/RecoveryPhraseField.swift` (`RecoveryPhraseTextField` conforms to `DictationExcluded`)
- Test: `Tests/DictationTargetTests.swift`, `Tests/DictationMicControllerTests.swift`

**Interfaces:**
- Consumes: `LearnInputs.dictationUsedKey`.
- Produces:

```swift
@MainActor struct MacDictation {
    var isAvailable: () -> Bool      // live: NSApp.responds(to: startDictation:)
    var send: () -> Bool             // live: NSApp.sendAction(startDictation:, to: nil, from: nil)
    var preference: () -> Int?       // live: CFPreferencesAppSynchronize, then CFPreferencesCopyAppValue
    var openSettings: () -> Void     // live: x-apple.systempreferences:com.apple.Keyboard-Settings.extension
    static let live: MacDictation
    func start() -> Bool             // false without sending when not available
}

/// A field that holds a secret but is not an `NSSecureTextField`.
@MainActor protocol DictationExcluded: NSView {}

@MainActor struct DictationTarget {
    let view: NSView                 // the first responder
    let anchor: NSView
    let length: () -> Int            // UTF-16 length of the text now
    static func resolve(_ responder: NSResponder?) -> DictationTarget?
    func isSame(as other: DictationTarget?) -> Bool   // identity of view and anchor
}

@MainActor @Observable final class DictationMicController {
    init(dictation: MacDictation, defaults: UserDefaults = .standard,
         schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } })
    private(set) var target: DictationTarget?
    let dictation: MacDictation
    func start()                     // observers; does nothing when not available
    func stop()                      // removes every observer (tests)
    func refresh()                   // resolves again on the next turn
    @discardableResult func startInTarget() -> Bool   // the only caller of dictation.start()
    @ObservationIgnored var ownsWindow: (NSWindow) -> Bool   // Task 3; default false
}
```

- [ ] **Step 1: Write `DictationTargetTests`.** Host each view in a real `NSWindow` (precedent: `DesignKitNewComponentsTests.swift:160`), make it first responder, resolve on the next turn.

```swift
func testTextFieldResolvesToItsFieldNotTheFieldEditor()   // target.anchor is NSTextField, target.view is its currentEditor()
func testVerticalTextFieldResolves()                      // TextField(axis: .vertical): target not nil
func testTextEditorResolvesToItsScrollView()              // target.anchor is NSScrollView
func testSecureFieldNeverResolves()                       // SecureField focused: XCTAssertNil
func testTheRecoveryPhraseFieldNeverResolves()             // RecoveryPhraseTextField focused, its own field editor: XCTAssertNil
func testReadOnlyTextNeverResolves()                      // selectable, isEditable == false: XCTAssertNil
func testSearchFieldResolves()                            // target.anchor is NSSearchField
func testAButtonNeverResolves()                           // XCTAssertNil
```

- [ ] **Step 2: Write `DictationMicControllerTests`** with a manual `schedule` queue and a counting `send`.

```swift
func testFocusChangeSetsTheTargetOnTheNextTurn()          // nil before the queue runs, the field after
func testAResolveForAnOlderFocusIsDropped()               // focus A, focus B, run both turns: target is B, and A was never published
func testClosingTheWindowClearsTheTargetAndLeavesNoReference()  // target nil; weak window is nil after release
func testLosingKeyClearsTheTarget()
func testAMissingSelectorObservesNothing()                // isAvailable false: focus a field, target nil, sends == 0
func testStartInTargetSendsOnce()                         // sends == 1, returns true
func testStartWithoutATargetSendsNothing()                // returns false, sends == 0
func testGrowthAfterAnAcceptedStartSetsLearn()            // insertText after start: defaults.bool(dictationUsedKey) == true
func testNoGrowthLeavesLearnUnset()                       // start, blur: false
func testARefusedStartNeverCounts()                       // send returns false, insertText: false
func testGrowthCountsEvenWhenTheFieldIsClearedAfterwards()// start, insertText("hello"), string = "", blur: true
func testGrowthInAnotherFieldDoesNotCount()               // start in A, focus B, type in B: false
```

- [ ] **Step 3: Run** `make test-swift FILTER='DictationTargetTests|DictationMicControllerTests|RecoveryPhraseFieldTests'`. Expected: does not compile, the types are missing.
- [ ] **Step 4: Implement the three files.** Window notifications: `didBecomeKey`, `didResignKey`, `willClose`; KVO on `firstResponder` of the key window only. A generation counter drops an old resolve. Secure check: the text view or any superview is an `NSSecureTextField`, or the class of the text view is named `NSSecureTextView`. The same walk refuses a view that is `DictationExcluded`. Learn: `startInTarget()` keeps the start length; each `NSText.didChangeNotification` of that view compares and sets the flag at the first growth.
- [ ] **Step 5: Wire `AppState`:** `let dictationMic = DictationMicController(dictation: .live)`; `dictationMic.start()` in `initialize()` beside the other UI wiring.
- [ ] **Step 6: Run** the same filter. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 7: Commit** `feat(desktop): find the text field that macOS dictation types into (#3483)`.

### Task 2: The mic beside the field

**Depends on:** 1. **Weight:** hard. **Spec:** S2 (look, position, "It never covers text", popovers), D3, F3.

**Files:**
- Create: `Sources/Services/MacDictation/{DictationMicPlacement,DictationTextRects,DictationMicPresenter}.swift`, `Sources/Views/Components/DictationMicView.swift`, `WatchtowerChat/Sources/ChatUI/Platform/macOS/DictationMicRoom.swift`
- Modify: `Sources/Views/Comments/CommentTextEditor.swift` (reserve room), `Sources/App/AppState.swift` (own the presenter)
- Test: `Tests/DictationMicPlacementTests.swift`, `Tests/DictationMicPanelTests.swift`

**Interfaces:**
- Consumes: `DictationMicController.target`, `startInTarget()`.
- Produces:

```swift
// ChatUI
public enum DictationMicMetrics { public static let size: CGFloat = 26; public static let inset: CGFloat = 6
                                  public static let room: CGFloat = 32 }
/// A text view whose host keeps `dictationMicRoom` points free on the right of its scroll view.
@MainActor public protocol DictationMicRoom: NSTextView { var dictationMicRoom: CGFloat { get } }

// Desktop; all rects in screen coordinates, y grows upwards
enum DictationMicPlacement {
    struct Field { var anchor: CGRect; var visible: CGRect; var window: CGRect
                   var room: CGFloat; var clearButton: CGRect?; var text: [CGRect] }
    struct Result: Equatable { var frame: CGRect; var isOutside: Bool }
    static func place(_ field: Field, wasOutside: Bool) -> Result?    // nil = hide
}
@MainActor enum DictationTextRects { static func rects(of textView: NSTextView) -> [CGRect] }  // lines and caret, visible part only
@MainActor final class DictationMicPresenter {
    init(controller: DictationMicController)
    func start()
    private(set) var host: Host?                 // .panel(NSPanel) or .subview(NSView), for tests
    enum Host { case panel(NSPanel); case subview(NSView) }
}
```

Rules `place` carries, in this order:
1. `field` = `anchor` ∩ `visible` ∩ `window`. Empty → nil. Every rule below uses `field`, so in a long editor whose lower edge is scrolled away the mic stands in the lower right corner of the part on screen. `field` lower than 16 pt → outside.
2. Side = `min(26, max(16, field.height - 4))`; vertical inset = `max(0, min(6, (field.height - side) / 2))`. One-line fields are lower than the 26 pt mic of the mockup, so there it shrinks and centres.
3. `room > 0` → inside that room, right of the scroll view; never outside.
4. `anchor.width < 80` → outside.
5. A search field: right edge = `clearButton.minX - 2`.
6. Text touches the inside frame (when `wasOutside`, the frame widened by one side on the left) → outside.
7. Outside, first that fits in `window`: 4 pt right of the field; above its right corner; below its right corner; else nil.

- [ ] **Step 1: Write `DictationMicPlacementTests`** (plain rects):

```swift
func testInsideTheLowerRightCorner()        // anchor (100,100,300,80): frame (368,106,26,26), isOutside false
func testAOneLineFieldGetsASmallerCentredMic()  // height 22: side 18, midY == anchor.midY
func testASearchFieldKeepsItsClearButtonFree()  // frame.maxX <= clearButton.minX
func testANarrowFieldPutsItOutside()        // width 79 outside, width 80 inside
func testTextAtTheMicMovesItOutside()       // isOutside true and no text rect intersects frame
func testItReturnsOnlyWhenClearByOneMicWidth()  // wasOutside: text 10 pt left stays outside, 27 pt left is inside
func testNoRoomOnTheRightGoesAbove()
func testNoRoomAnywhereHidesTheMic()        // field fills the window: nil
func testReservedRoomIsUsedAndTextNeverMovesIt()
func testAHalfScrolledFieldKeepsItInTheVisiblePart()  // anchor 300 pt high, lower 200 pt clipped: frame inside visible, at its lower right
func testAScrolledOutFieldHidesIt()         // visible empty: nil
```

- [ ] **Step 2: Write `DictationMicPanelTests`** with real windows, a counting `send` and `NSPopover` with `animates = false`:

```swift
func testThePanelNeverBecomesKeyOrMain()        // canBecomeKey == false, .nonactivatingPanel in styleMask
func testAClickKeepsTheKeyboardInTheField()     // press the button: window.firstResponder unchanged, sends == 1
func testOneStartPerClick()                     // two presses: sends == 2
func testOnePanelIsReusedBetweenFields()        // same NSPanel after A → B
func testItFollowsTheFieldAndTheWindow()        // move anchor, resize the window: the frame follows
func testItHidesWhenTheFieldScrollsOut()
func testItHidesWhenTheWindowCloses()           // panel has no parent, host nil
func testInAPopoverItIsASubview()               // host is .subview in the popover's contentView; popover.isShown after a click
func testLongTextInATextFieldIsNeverUnderTheMic()   // TextKit rects of the real field against the panel frame
func testCommentTextEditorKeepsRoom()           // full line of text: no rect intersects the mic, isOutside false
func testAccessibilityLabelAndTooltip()         // "Dictate", "Dictate with macOS"
```

- [ ] **Step 3: Run** `make test-swift FILTER='DictationMicPlacementTests|DictationMicPanelTests'`. Expected: does not compile.
- [ ] **Step 4: Implement placement and text rects.** `DictationTextRects` uses `textLayoutManager` when it is not nil and touches `layoutManager` only otherwise: reading `layoutManager` moves a TextKit 2 view to TextKit 1 for good.
- [ ] **Step 5: Implement the presenter and the view.** Precedent: `OpenQuicklyPanel.swift`. Child panel ordered above the field's window, `acceptsFirstMouse` true. A popover's window is known by `window.className.contains("Popover")`; `testInAPopoverItIsASubview` guards that private name. Follow: frame and bounds notifications of the anchor and each ancestor, window move and resize, text changes, selection changes. Look: DesignKit tokens as in the mockup.
- [ ] **Step 6: Reserve room in `CommentTextEditor`:** trailing padding of `DictationMicMetrics.room` around the representable, inside the well; its text view conforms to `DictationMicRoom`. The content height follows the narrower width.
- [ ] **Step 7: Run** the filter plus `PopoverSurfaceTests` and the existing `CommentTextEditor` tests. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 8: Commit** `feat(desktop): one mic follows the focused text field (#3483)`.

### Task 3: When dictation is off

**Depends on:** 2. **Weight:** hard. **Spec:** S2 "Dictation is off" and right click, P2, F2, F11.

**Files:**
- Create: `Sources/Services/MacDictation/DictationRepeatRule.swift`
- Modify: `DictationMicPresenter.swift`, `DictationMicView.swift`
- Test: `Tests/DictationRepeatRuleTests.swift`, `Tests/DictationMicPanelTests.swift`

**Interfaces:**
- Consumes: `MacDictation.preference`, `openSettings`, `DictationMicController.ownsWindow`.
- Produces:

```swift
struct DictationRepeatRule {
    /// Called for every click, after the start was sent. True = show "Turn on Dictation".
    mutating func click(length: Int, preference: () -> Int?) -> Bool
    mutating func reset()     // the app resigned active, or the target changed
}
```

- [ ] **Step 1: Write the tests.**

```swift
// DictationRepeatRuleTests
func testAFirstClickNeverShowsIt()                 // preference 0: false
func testARepeatWithoutNewTextShowsItWhenOff()     // second click, preference 0: true
func testAMissingPreferenceShowsIt()               // second click, nil: true
func testOnNeverShowsIt()                          // second click, 1: false
func testGrownTextStartsTheCountAgain()            // 5, then 9: false; then 9: true
func testAResetStartsTheCountAgain()               // click, reset, click: false
func testThePreferenceIsReadAtEachRepeatClick()    // 1, then 0: false, then true
// DictationMicPanelTests
func testEveryClickSendsTheStartEvenWhenThePopoverShows()  // sends == 2, popover shown
func testTheAppGoingInactiveResetsTheCount()       // post NSApplication.didResignActiveNotification between clicks: no popover
func testTheMicStaysWhileItsOwnPopoverIsKey()      // popover window key: target and host kept; popover closed: focus back in the field
func testThePopoverButtonOpensSettings()           // openSettings count == 1
func testRightClickOffersDictationSettings()       // menu item title "Open Dictation Settings…", action counts 1, sends == 0
```

- [ ] **Step 2: Run** `make test-swift FILTER='DictationRepeatRuleTests|DictationMicPanelTests'`. Expected: does not compile.
- [ ] **Step 3: Implement.** The popover is a transient `NSPopover` on the mic, with the text of the approved mockup. The presenter sets `ownsWindow` so that the controller keeps its target while that popover is key.
- [ ] **Step 4: Run** the filter plus `DictationMicControllerTests`. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 5: Commit** `feat(desktop): show the way to turn macOS dictation on (#3483)`.

### Task 4: Quick Capture

**Depends on:** 1. **Weight:** hard. **Spec:** S3, D6, P8, F1, F2, F5, F6, F12.

**Files:**
- Modify: `Sources/Views/QuickCapture/QuickCaptureView.swift`
- Test: `Tests/QuickCaptureViewModelTests.swift`, `Tests/QuickCaptureTowerTests.swift` (rewritten)

**Interfaces:**
- Consumes: `DictationMicController.target`, `startInTarget()`, `MacDictation.preference`; `tower.perform(.ideasCreate, key:)` as today.
- Produces:

```swift
@MainActor @Observable final class QuickCaptureViewModel {
    enum State: Equatable { case editing, saving, saved }
    var text: String
    private(set) var state: State
    private(set) var error: String?
    private(set) var savedIdeaID: Int?          // 0 = queued for the hub, as today
    init(preference: @escaping () -> Int?, startDictation: @escaping () -> Bool)
    func opened()
    func editorIsTarget()                       // the controller's target is in this window
    func closed()                               // drops the pending start and the text
    func save(tower: (any TowerSending)?, endEditing: () -> Void, nextTurn: () async -> Void) async
    var closesOnEscape: Bool { get }            // the text is empty or white space, and state is .editing
    static func title(of text: String) -> String?   // first non-empty line, trimmed, first 80 characters
}
```

- [ ] **Step 1: Rewrite the tests.** Keep the assertions that a retry makes one idea and that Swift writes no row.

```swift
func testOneStartPerOpening()                    // editorIsTarget twice: starts == 1
func testAnotherOpeningStartsAgainAndReadsThePreferenceAgain()  // 0 then 1: starts 0, then 1
func testNoStartWhenThePreferenceReadsZeroOrIsMissing()         // starts == 0; text can be set and saved
func testAPreferenceThatTurnsOnLaterDoesNotStartInTheSameOpening()
func testNoStartAfterClose()                     // opened, closed, editorIsTarget: starts == 0
func testSaveReadsTheTextAfterEditingEnds()      // endEditing + nextTurn append " last": essence ends with "last"
func testTitleIsTheFirstNonEmptyLineCutTo80()    // "\n  Buy milk \nmore" → "Buy milk"; 100 letters → 80
func testTheWholeTextIsTheBody()
func testEmptyTextIsNotSaved()                   // "  \n": error "Nothing to save.", no call, state .editing
func testAFailedSaveKeepsTheTextAndARetryMakesOneIdea()  // both calls carry the same request id
func testASecondSaveWhileSavingIsIgnored()       // one call
func testEscapeNeverDropsText()                  // "a": closesOnEscape false; "" and " \n": true
func testAQueuedCreateShowsTheHubLine()          // savedIdeaID == 0
```

- [ ] **Step 2: Run** `make test-swift FILTER='QuickCaptureViewModelTests|QuickCaptureTowerTests'`. Expected: does not compile.
- [ ] **Step 3: Implement the model.** The request key stays `"quick-capture|\(title)|\(text)"`. `QuickCaptureState.derive`, `saveRaw`, pause, resume and the cleaned result go.
- [ ] **Step 4: Implement the view:** a focused `TextEditor`, Save (⌘↩) and Discard. Discard and the window's own close button drop the text, without a question, as today. Esc closes the window only while `closesOnEscape`; otherwise it does nothing, because people press Esc to end macOS dictation; scene id `quick-capture`, width 360, title "New Voice Idea", the close after 2 s and "Open Ideas" stay. The view calls `editorIsTarget()` when `dictationMic.target?.view.window` is its own window. `endEditing` is `window.makeFirstResponder(nil)`. ⌃⌥D and the tray item do not change.
- [ ] **Step 5: Run** the filter. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 6: Commit** `feat(desktop): Quick Capture takes text from macOS dictation (#3483)`.

### Task 5: Meeting notes

**Depends on:** 1. **Weight:** hard. **Spec:** S2b, P7, F9, F10; "Writers" → `notes_md`.

**Files:**
- Create: `Sources/Views/Calendar/RecordingNotesRules.swift`
- Modify: `Sources/Views/Calendar/RecordingDetailTabs.swift` (`RecordingNotesTab`), `Sources/Views/Calendar/RecordingDetailView.swift` (`generateNotes`, `saveNotes`), `Sources/WatchtowerCore/Services/NotesSaveChain.swift`
- Test: `Tests/RecordingNotesTabTests.swift` (new), `Tests/RecordingDetailViewTests.swift`, `Tests/Core/NotesSaveChainTests.swift` (its tasks return a Bool, assertions unchanged)

**Interfaces:**
- Consumes: nothing of Task 1 in code; the mic reaches the `TextEditor` by itself.
- Produces:

```swift
enum RecordingNotesRules {
    static func opensAsEditor(notes: String?) -> Bool            // nil, empty or white space
    static func asksBeforeGenerate(draft: String) -> Bool        // the draft has more than white space
}
// NotesSaveChain
package var last: Task<Bool, Never>?      // true = written, or overtaken by a newer draft
package func enqueue(_ recordingID: Int64) -> (previous: Task<Bool, Never>?, ticket: Int)
// RecordingDetailView: the order Replace needs, testable without the view
@MainActor enum NotesGeneration {
    /// Calls `preparing(true)` first and `preparing(false)` last, on every path.
    static func run(lastSave: Task<Bool, Never>?, preparing: (Bool) -> Void, generate: () -> Void) async -> Bool   // false: the save failed, generate not called
}
```

- [ ] **Step 1: Write the tests.**

```swift
func testEmptyNotesOpenAsAnEditor()                  // nil, "", " \n": a TextEditor, no Edit button
func testAPrivateRecordingWithoutNotesIsAnEditorToo()
func testTypingTheFirstLetterStaysInTheEditor()
func testGeneratedNotesSwitchToTheRenderedView()     // notesMD nil → "# Notes": no TextEditor
func testGenerateWithoutTextStartsAtOnce()           // onGenerate == 1, no question
func testGenerateWithTextAsksFirst()                 // "Replace your notes?" shown, onGenerate == 0
func testCancelStartsNothing()                       // onGenerate == 0, onSave == 0, draft kept
func testReplaceSavesThePendingEditThenGenerates()   // events == ["save:draft", "generate"]
func testAFailedSaveStartsNoRun()                    // run(lastSave: false) == false, generate not called
func testAFailedRunKeepsTheNotes()                   // generationError set: draft unchanged
func testTheEditorLocksFromReplaceOn()               // disabled before the run reports isGenerating
func testTheEditorUnlocksWhenTheSaveFails()          // preparing calls == [true, false]
func testTheEditorUnlocksWhenTheRunIsRefused()       // generate returns without a run (no CLI, AI not allowed): preparing calls == [true, false], isGenerating false
func testSwitchingRecordingsWhileSavingLocksOnlyTheFirst()  // preparing id 1, pane shows 2: the editor of 2 is enabled, the run is for 1
func testTheEditorIsLockedWhileNotesAreGenerated()
```

- [ ] **Step 2: Run** `make test-swift FILTER='RecordingNotesTabTests|RecordingDetailViewTests|NotesSaveChain'`. Expected: does not compile.
- [ ] **Step 3: Implement.** The host holds `preparingNotesFor: Int64?`, the recording whose Replace waits for its save, and passes `isGenerating || preparingNotesFor == transcriptID` to the tab. `TranscriptNotesCenter.generate` marks the run before it returns, so `run` can clear the lock right after `generate()`: a started run already locks the editor, and a refused one leaves it open with today's error. A run started from an empty draft flushes a pending edit the same way. A failed save shows today's save error. `DictationButton` and `.dictationHighlight` leave this tab; the hint text stays above the editor.
- [ ] **Step 4: Run** the filter plus `TranscriptNotesCenterTests`. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 5: Commit** `feat(desktop): meeting notes start as a text field, Generate asks before it replaces them (#3483)`.

### Task 6: The chat composer

**Depends on:** 2. **Weight:** mechanical. **Spec:** S4, D5; S2 "reserve room".

**Files:**
- Modify in `WatchtowerChat/Sources/ChatUI/`: `Composer/ChatComposerField.swift`, `Platform/macOS/{ChatComposerTextInput,PastingTextView}.swift`; comments in `Composer/{ChatComposerBar,ComposerFieldState}.swift` and `PastingTextView+Chips.swift`
- Delete: `WatchtowerChat/Sources/ChatUI/Style/ChatComposerServices.swift`
- Modify in `Sources/Views/`: `Chat/DesignKitChatStyle.swift`, `EmbeddedChatView` and every host that passes `dictationTargetID` (`grep -rn dictationTargetID WatchtowerDesktop WatchtowerChat WatchtowerMobile`)
- Test: `ComposerFieldStateTests`, `ComposerChipHostedTests`, `ChatComposerPhoneTests`, `ChatComposerFieldViewTests`, `ChatReadingPlaceMacTests`, `MacComposerStyleScanTests` (comment), `DesignShots/DesignShotFixtures+Composer.swift`

**Interfaces:**
- Consumes: `DictationMicRoom`, `DictationMicMetrics.room`.
- Produces: `ChatComposerField` config without `dictationTargetID` and `effectiveChipsKey`; `chipsKey: String?` alone. `macComposerStyle()` keeps its name and sets the look only.

- [ ] **Step 1: Write the failing tests:** in `ChatComposerFieldViewTests` `testTheMicNeverCoversTheText` (Mac style, a full line: no text rect intersects the mic frame, `isOutside` false) and `testAChipsKeyKeepsTheDraftsChips` (switch key A → B → A: the chips of A are back).
- [ ] **Step 2: Run** `make test-swift FILTER=ChatComposerFieldViewTests`. Expected: FAIL, the mic is over the text.
- [ ] **Step 3: Implement.** On macOS the input gets a trailing padding of `DictationMicMetrics.room` inside the field's background, and `PastingTextView` conforms to `DictationMicRoom`. Each host passes as `chipsKey` the exact string it passes today; where both exist `chipsKey` stays and the other goes. The phone code changes only where the parameter name occurs.
- [ ] **Step 4: Run** `make chat-test FILTER='Composer'`, then `make test-swift FILTER='ChatComposerFieldViewTests|ChatReadingPlaceMacTests|MacComposerStyleScanTests'`. Expected: PASS, chip assertions unchanged. Then `make mobile-test MOBILE_FILTER=ChatComposerPhoneTests`. `make lint-swift`.
- [ ] **Step 5: Commit** `refactor(chat): the composer drops its own mic, chipsKey names the draft (#3483)`.

### Task 7: The old dictation leaves the Mac app

**Depends on:** 3, 4, 5, 6. **Weight:** hard. **Spec:** S5 Desktop, P3, D8, F7.

**Files:**
- Delete: `Sources/Views/Components/{DictationButton,DictationHighlight}.swift`, `Sources/Services/{DictationCenter,DictationCleanService}.swift`, `Sources/Services/Transcription/{DictationEngineChoice,DictationSession,AppleDictationSession,MicRecorder}.swift`; `Tests/`: `AppleDictationAccumulatorTests`, `DictationButtonTests`, `DictationCenterAppleLaneTests`, `DictationCenterRealtimeTests`, `DictationCenterTests`, `DictationCleanServiceTests`, `DictationEngineChoiceTests`, `DictationHighlightTests`, `DictationModelDownloadTests`, `DictationSessionTests`, `MicRecorderTests`, `Helpers/DictationTestSupport`
- Modify: `Sources/App/{AppState,AppState+CodeViewer,AppState+TranscriptionModel,WatchtowerApp}.swift`; `Sources/Services/{MeetingRecorderCenter,CodeQuestionCenter,TranscriptionModelProvisioner}.swift`; `Sources/Services/Transcription/TranscriptionEngine.swift`, `…/Providers/AppleProvider.swift`; `Sources/Views/Settings/{FeatureManagerSection,MeetingsSettings}.swift`; `Sources/Views/Ideas/IdeaCreateSheet.swift`; `Sources/Views/Workbench/CodeNav/{CodeQuestionPopover,OpenQuicklyView,QuestionsView}.swift`; `scripts/build-app.sh`
- Test: `Tests/OldDictationScanTests.swift` (new); `MeetingRecorderCenterTests`, `MeetingRecorderLiveJobQueueTests`, `Helpers/MeetingRecorderTestSupport`, `TranscriptionModelProvisionerTests`, `TranscriptionSettingsTests`

**Interfaces:**
- Consumes: the finished replacements of Tasks 2–6.
- Produces: `MeetingRecorderCenter` without `captureWillStart`, `dictationEngineResident`, `dictationEngineDidRelease()`; `TranscriptionConfig` without `model`.

- [ ] **Step 1: Write the failing tests.**

```swift
// OldDictationScanTests: walks Sources, precedent MacComposerStyleScanTests
func testTheMicrophoneTextNamesOnlyMeetings()   // the usage string in scripts/build-app.sh has no "dictation"
func testNoSourceNamesTheOldDictation()   // none of "DictationCenter", "DictationButton", "DictationCleanService", "dictationCenter", "dictate"+" clean"
                                          // the only allowed file for the last one is ModelCommands.swift, until Task 8
// TranscriptionSettingsTests
func testMeetingPreloadKeepsItsStoredValue()   // preloadBeforeMeetingsKey stored false reads false; absent reads true
```

- [ ] **Step 2: Run** `make test-swift FILTER='OldDictationScanTests'`. Expected: FAIL, with a list of files.
- [ ] **Step 3: Delete and unwire.** `IdeaCreateSheet` keeps its `TextEditor` without a button. The recorder's live pass parks only for its own batch job or a draining tail; `pendingLiveStart` stays for those. The two dictation handoff tests go with the seam, no other recorder test changes its assertions. `SpeechGate`, `MicLevelBars`, `AppleProvider`, `NSMicrophoneUsageDescription`, `LLMPurposeNames` and the `dictation-<UUID>.txt` sweep rule stay. The microphone permission text in `scripts/build-app.sh` becomes "Watchtower uses the microphone to record your side of meetings, transcribed locally.": macOS dictation records by itself and does not use this permission.
- [ ] **Step 4: Run** `make test-swift FILTER='OldDictationScanTests|MeetingRecorder|TranscriptionModelProvisionerTests|TranscriptionSettingsTests|FeatureManager|StaleTempSweep|LLMPurposeNames'`. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 5: Commit** `refactor(desktop): remove the app's own dictation (#3483)`.

### Task 8: The old dictation leaves the CLI

**Depends on:** 7. **Weight:** mechanical. **Spec:** S5 Go, D7.

**Files:**
- Delete: `cmd/dictate.go`, `cmd/dictate_test.go`
- Modify: `internal/prompts/{store,defaults}.go`, `internal/digest/models.go`, `cmd/chat.go` (comment), `internal/aiconsent/testdata/model_commands.json` and `ModelCommands.swift` (one commit), `docs/guide/reference/cli.md:189`
- Test: `cmd/audit_cli_test.go`, `cmd/ai_background_test.go`, `internal/digest/models_test.go`, `internal/prompts/{defaults_extra_test,store_test}.go`, `OldDictationScanTests` (its exception goes)

**Interfaces:**
- Consumes: no app code calls `dictate clean` any more.
- Produces: `Store.GetAll()` leaves out ids in an unexported `retiredPrompts` set, which holds `dictation.clean`. The row stays in the database: there is no migration.

- [ ] **Step 1: Write the failing test** in `internal/prompts/store_test.go`: `TestGetAllSkipsRetiredPrompts`: insert a `dictation.clean` row and an edited `digest.channel` row; `GetAll` has no `dictation.clean` and returns the edited text of the other.
- [ ] **Step 2: Run** `go test ./internal/prompts -run TestGetAllSkipsRetiredPrompts`. Expected: FAIL.
- [ ] **Step 3: Remove** the command, the prompt with its version, title and description entries, `DictationModeInstructions`, the model line, the test entries and both copies of the command list. The Learn signal `dictation.used` stays in both languages.
- [ ] **Step 4: Run** `go test ./internal/prompts ./internal/digest ./internal/aiconsent ./internal/learn ./docs/guide`, `go test ./cmd -run 'Audit|Background|Consent'`, `make test-swift FILTER='ModelCommandsTests|OldDictationScanTests|LearnModelTests'`, `make lint-diff`. Expected: PASS.
- [ ] **Step 5: Commit** `refactor(cli): remove dictate clean and its prompt (#3483)`.

### Task 9: The web editors

**Depends on:** 3. **Weight:** hard. **Spec:** S2a, P6, F8. It stays in commits of its own, so that Task 11 can revert it.

**Files:**
- Create: `Sources/CodeEditorWeb/dictation.js`, `Sources/Views/Workbench/DictationWebEditor.swift`
- Modify: `Sources/CodeEditorWeb/{index.html,editor.js}`, `Sources/Views/Workbench/CodeFilesPaneView.swift`, `Sources/Views/Automations/RecipeEditorView.swift`, `Sources/Services/MacDictation/DictationTarget.swift`, `DictationMicController.swift`, `DictationMicPresenter.swift`
- Test: `Tests/DictationWebEditorTests.swift` (new; loads the bundled page in a `WKWebView`, precedent `WelcomeTourWebViewTests`), `Tests/CodeEditorPageTests.swift`

**Interfaces:**
- Consumes: `DictationTarget`, `DictationMicController.refresh()`, `DictationMicPresenter`.
- Produces:

```swift
@MainActor final class DictationWebView: WKWebView {
    var hasEditableFocus: Bool                 // didSet posts focusChanged
    weak var strip: NSView?                    // the anchor
    var textLength: () -> Int
    func textChanged()                         // posts NSText.didChangeNotification with self as object
    static let focusChanged: Notification.Name
}
struct DictationStrip: NSViewRepresentable { let webView: DictationWebView }   // 30 pt high
```

Page → Swift message: `{type: "editable", on: Bool}`, posted only when the value changes. Document it in the header of `index.html`.

- [ ] **Step 1: Write the tests.**

```swift
// the page
func testFocusInTheEditorReportsEditable()        // wt.focus(): last report on == true
func testAReadOnlyEditorReportsNothing()          // setReadOnly(true), focus: no report with on == true
func testTurningReadOnlyWhileFocusedReportsOff()  // the recipe editor while it saves
func testBlurReportsOff()
// the app
func testAnEditableReportWithTheKeyboardMakesTheStripTheTarget()   // target.anchor === strip
func testAnEditableReportWithoutTheKeyboardShowsNothing()
func testAReloadClearsTheReport()                 // didCommit navigation: hasEditableFocus false, target nil
func testADeadWebProcessClearsTheReport()         // webViewWebContentProcessDidTerminate
func testFocusAloneStartsNothing()                // sends == 0 after the report
func testLearnComparesTheBufferLength()           // start, buffer grows, textChanged(): flag true
func testTheStripShowsOnlyForAnEditableEditor()   // recipe editable: 30 pt; RecipeTextDisclosure, no open file: none
```

- [ ] **Step 2: Run** `make test-swift FILTER='DictationWebEditorTests|CodeEditorPageTests'`. Expected: does not compile.
- [ ] **Step 3: Implement the page script.** `focusin` and `focusout` on the document; editable = a `textarea` or `input` that is neither read-only nor disabled, or a content-editable element; for Monaco's own input the editor's `readOnly` option decides. No inline script: `CodeEditorPageTests` guards the page policy.
- [ ] **Step 4: Implement the app side.** `DictationTarget.resolve` also accepts a `DictationWebView` with `hasEditableFocus` and a `strip`; its anchor is the strip, so the placement needs no text rects. While a recipe is saved the strip stays, only the mic goes, so nothing jumps. Lengths come from `CodeFileBuffer` and `RecipeBufferModel`; each `text` message calls `textChanged()`.
- [ ] **Step 5: Run** the filter plus `DictationTargetTests|DictationMicControllerTests|RecipeBuffer|CodeFile`. Expected: PASS. Then `make lint-swift`.
- [ ] **Step 6: Commit** `feat(desktop): the mic in the code and recipe editors (#3483)`.

### Task 10: Documents

**Depends on:** 8, 9. **Weight:** mechanical. **Spec:** S6, P5.

**Files:**
- Modify in `docs/guide/`: `features/voice-dictation.md` (rewritten), `features/{menu-bar-and-updates,meeting-recording,ai-chat-composer}.md`, `concepts/ai-providers-and-cost.md`, `reference/settings.md`, `README.md:133`
- Modify in `docs/features/`: `voice-dictation.md` (rewritten), `README.md:88`, `meeting-transcriber.md`, `unified-chat.md`, `chat-redesign.md`, `learn.md`, `files-outside-db.md`, `onboarding-v2.md`
- Modify: `WatchtowerDesktop/Sources/WelcomeTourWeb/data/where.json:43`, `docs/security/surfaces.md:360-361` (model downloads are for transcription only)

- [ ] **Step 1: Rewrite the guide page,** under 8 KB, by `docs/guide/WRITING.md`: where the mic appears and where it does not (passwords, the recovery phrase, HTML previews, pages in the built-in browser, terminal); click, speak, leave the field; a second click does not stop it; how to turn dictation on; Quick Capture; empty notes; "Replace your notes?"; words not typed yet are lost at Save. It says that macOS does the recognition, so its settings and privacy text apply, and never "runs on your Mac". It names the folder of a model that was downloaded for the old dictation and says when it may be deleted (take the path from `TranscriptionModelProvisioner`, written with `~`).
- [ ] **Step 2: Learn blocks:** `dictation-raw` and `dictation-engine` go. `dictation-mic` and `dictation-quick-capture-finder` keep their ids and get the new text and a `changed:` line.
- [ ] **Step 3: Correct the other pages.** `where.json`: speech stays on the Mac "for meetings" only. Feature notes describe `DictationMicController`, the target rule, the preference and the web editor message.
- [ ] **Step 4: Check that nothing old is left:** `grep -rniE 'dictate clean|Dictation model|DictationCenter|Keep ML engines' docs/guide docs/features docs/security WatchtowerDesktop/Sources` prints nothing, and `grep -rni dictat docs/security` shows only the link to `voice-dictation.md`.
- [ ] **Step 5: Run** `go test ./docs/guide ./internal/learn` and `make test-swift FILTER='WelcomeTour|Learn'`. Expected: PASS.
- [ ] **Step 6: Commit** `docs: macOS dictation in the guide and the feature notes (#3483)`.

### Task 11: Gate and the check with a real voice

**Depends on:** all. **Weight:** hard, run by the controller, not a subagent. **Spec:** T8, F2, F11.

- [ ] **Step 1: Rebase on `origin/main`, then the full gate once:** `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, and every other job of `.github/workflows/ci.yml` by its own command, `scripts/leak-check.sh origin/main..HEAD` included.
- [ ] **Step 2: Whole-branch review** by a Claude reviewer with `codex-review` beside it. Fix, then repeat until both find nothing important.
- [ ] **Step 3: Look at the screens:** `make desktop-shots` for the chat, a comment field, notes and Quick Capture, light and dark, against the mockup.
- [ ] **Step 4: Real voice in the built app.** The owner is asked once, with all steps in the ask, because only a person can speak:

| Place | Expected |
|---|---|
| Chat field; a one-line field; a comment field | Text arrives; the mic never covers it |
| A field in a transient popover and in a semitransient one | Text arrives; the popover stays open |
| Quick Capture with dictation on | Listens at once; Save makes one idea with the right title |
| Quick Capture, Esc while dictating | Dictation may end; the window and its text stay |
| Code editor and recipe editor | Text arrives in the editor |
| Dictation off, click on the mic | macOS offers to turn it on; if it shows nothing, a second click shows our popover, and its button opens the Keyboard pane |
| Dictation off, Quick Capture | Opens for typing; nothing starts |

- [ ] **Step 5: If a web editor takes no text,** revert the commits of Task 9 and its guide lines, run its neighbours' tests again, and tell the owner.
- [ ] **Step 6: Open one PR into main** with the results of Step 4 in it. Merge after a converged review and green CI.

## Spec promises → tests

| Spec | Task | Test |
|---|---|---|
| F1 | 1, 4 | `testAMissingSelectorObservesNothing`; without a target `editorIsTarget()` is never called |
| F2 | 3, 4, 11 | `testARepeatWithoutNewTextShowsItWhenOff`, `testNoStartWhenThePreferenceReadsZeroOrIsMissing` |
| F3 | 1, 2 | `testClosingTheWindowClearsTheTargetAndLeavesNoReference`, `testItHidesWhenTheWindowCloses` |
| F4 | 1 | Nothing is stored except the Learn flag: `testNoGrowthLeavesLearnUnset` |
| F5 | 4 | `testAFailedSaveKeepsTheTextAndARetryMakesOneIdea` |
| F6 | 4 | `testNoStartAfterClose` |
| Esc with text | 4, 11 | `testEscapeNeverDropsText` |
| F7 | 7 | The recorder's live-pass tests without the seam |
| F8 | 9 | `testAReloadClearsTheReport`, `testADeadWebProcessClearsTheReport` |
| F9, F10 | 5 | `testTheEditorIsLockedWhileNotesAreGenerated`, `testCancelStartsNothing`, `testAFailedRunKeepsTheNotes` |
| F11 | 2, 11 | `testOneStartPerClick`: another click tries again |
| F12 | 4 | `testSaveReadsTheTextAfterEditingEnds` |
| Race: older focus | 1 | `testAResolveForAnOlderFocusIsDropped` |
| Race: notes edit against Generate | 5 | `testReplaceSavesThePendingEditThenGenerates`, `testTheEditorLocksFromReplaceOn` |
| Race: two Saves | 4 | `testASecondSaveWhileSavingIsIgnored` |
