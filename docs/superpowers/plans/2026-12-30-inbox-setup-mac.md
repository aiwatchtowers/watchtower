# Inbox Setup on the Mac Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Implementers are `subagent_type: "implementer"`, model Opus. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner sets the Inbox up on the Mac in their own words, checks the rules before anything is saved, and changes them later in Tune and Learned Rules.

**Architecture:** One `InboxSetupViewModel`, owned by `AppState` through a small `InboxSetupCenter`, serves the first setup and Tune. It knows three protocols only: the tower, the draft command, the kept words. `ActionStripView` shows the setup only while the state is `new` and the tab was opened by itself.

**Tech Stack:** Swift 5.10 mode, SwiftUI, macOS 14, GRDB, `WatchtowerInterface`, DesignKit. Go only for two tests.

**Spec:** `docs/superpowers/specs/2026-12-30-inbox-setup-mac-design.md` (approved, ask #1714), on top of `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §1.5 and §1.7. Screens 1, 2, 9, 10, 11, 13 are in `docs/design/mockups/quiet-start/index.html`, A–L in `docs/design/mockups/inbox-setup-mac/index.html`.

## Global Constraints

- UI words are copied from the spec and the two mockups, character for character. Repo text and UI strings are in English.
- No migration. No change of a tower type or a guard test. The one change of a Go command: `inbox setup draft` cancels its model call on SIGTERM, as the spec's "ended with everything it started" needs.
- `AppState.swift` and `ActionStripViewModel.swift` are at their limit of 2,100 lines: each ends this work with no more lines than now. New code goes into extensions and new files.
- Not touched: `Views/Home/*`, the sidebar's contents, Settings, `TabEmptyState` calls (T12); `ChatViewModel`, `ChatView`, `AppState+HelpChat` (#1478), except the one line of Task 8, Step 3, agreed with #276.
- At most 20 rules; words at most 4,000 characters.
- Nothing calls the save before Looks Right or Skip.
- Words are never logged and never in a process's arguments (`CHAT-04`).
- Tests use fakes, a temporary database and a hand-moved clock; they never wait on real time. A test that starts a process kills its group in `tearDown`.
- DesignKit only: no `Form`, no raw metric or colour, no divider between rows, one `.kitPrimary` per screen, `ComposedText.commit` before a button reads the field.
- Neutral samples only: "Colleague A", `DEMO-12`, `#release`. A repo build never opens the live database.
- Inner loop only: `make test-swift FILTER=…`, `make lint-swift`, `go test ./internal/<pkg>`. The full gate runs once, in Task 8.

## Review Focus

| Input or condition | Expected | Pinned in |
|---|---|---|
| Looks Right pressed twice quickly | one save | Task 2 `testDoubleLooksRightSavesOnce` |
| Typing goes on while the kept words are being written | the last text is the one kept | Task 2 `testTypingDuringAWriteKeepsTheLastText` |
| A dictated or half-composed word (Japanese, accents) when Set Up Inbox is pressed | the whole word is sent | Task 4, `ComposedTextRedrawTests` case |
| The workspace changes while the AI works | the call ends, the answer goes nowhere | Task 3 `testAnotherWorkspaceGetsItsOwnModel` |
| A guess marked Important is not offered at the next read of the setup | its mark stays in the kept row and goes with the next draft, which answers with a rule or with the line that says the guess is gone; alone it enables no button | Task 2 `testMarkOnAGoneGuessIsSentWithTheDraft` |

## Files

| File (under `WatchtowerDesktop/`) | Holds |
|---|---|
| Create `Sources/Services/InboxSetupServices.swift` | the three protocols and their live versions |
| Create `Sources/ViewModels/InboxSetupRules.swift` | pure: a draft meets saved rules; the summary line |
| Create `Sources/ViewModels/InboxSetupViewModel.swift` | the state and every action |
| Create `Sources/App/AppState+InboxSetup.swift` | `InboxSetupCenter`, opening by itself, `receive` |
| Create `Sources/Views/Inbox/Setup/InboxSetupView.swift` | screens 1, 9, B, F, H and the switch between them |
| Create `Sources/Views/Inbox/Setup/InboxSetupCheckView.swift` | screens 2, C, D, I |
| Create `Sources/Views/Inbox/Setup/InboxGuessRow.swift` | one guess |
| Create `Sources/Views/Inbox/Setup/InboxSetupLines.swift` | the approvals line, "not set up yet", the clearing |
| Create `Sources/Views/Inbox/Tune/InboxTuneSetupRow.swift` | the row of screens 10 and G |
| Modify | `ActionStripView.swift`, `InboxTuningPanel.swift`, `InboxLearnedRulesView.swift`, `InboxLearnedRulesViewModel.swift`, `AppState.swift`, `AppState+Tower.swift`, `Navigation.swift`, `TrayAppDelegate.swift`; `WatchtowerInterface/…/Client/TowerClient.swift` |

Phase 1 is Tasks 1–5: the first setup, usable alone. Phase 2 is Tasks 6–7. If the work has to be split between sessions, it is split there.

---

### Task 1: The three services

**Depends on:** none

**Files:** Create `Sources/Services/InboxSetupServices.swift`, `Tests/InboxSetupServicesTests.swift`, `internal/db/queued_drafts_setup_test.go`. Modify `TowerClient.swift` (next to `readAside`) and its test, `AppState+Tower.swift`.

**Interfaces — Produces:**

```swift
protocol InboxSetupTower: Sendable {
    func get() async throws -> InboxSetupGetResponse            // TowerWriteError with the sentence
    func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws
}
struct InboxSetupDraft: Decodable, Equatable, Sendable { var rules: [InboxRule]; var wishes: [String] }
struct InboxSetupMark: Codable, Hashable, Sendable { var kind: String; var id: String }
protocol InboxSetupDrafting: Sendable {
    func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft
}   // cancelling the task ends the process group
struct InboxSetupKept: Codable, Equatable, Sendable {
    var words: String; var important: [InboxSetupMark]; var notReally: [InboxSetupMark]
}
enum InboxSetupKeptRead: Equatable, Sendable { case none, kept(InboxSetupKept), damaged }
protocol InboxSetupWordsStore: Sendable {
    func read() async throws -> InboxSetupKeptRead              // throws: could not be read
    func write(_ kept: InboxSetupKept?) async throws            // nil: remove the row
}
// TowerClient
public func readAsideResult<Resp: Decodable & Sendable>(_ command: TowerCommand, params: some Encodable & Sendable) async -> Result<Resp, TowerFailure>
```

- `readAside` becomes `try? readAsideResult(...).get()`; its behaviour stays. Go's refusal keeps its sentence.
- The save's key is `inbox.setup.save|<sha256 of the JSON of state, words, revision, rules, sorted keys>`.
- The draft runs `Constants` CLI `inbox setup draft --json` with `CodeCLIProcess` and origin `.owner`; the words go through `send` and `closeInput`. After 100 s (an injected clock) it ends the group and throws "No answer from the AI in 90 seconds". A failure's line is the command's, without a leading `Error: ` and only its last non-empty line.
- The store reads `QueuedDraftQueries.text(key: "inbox_setup.draft")` from the pool and writes with `.chatDraftSave` / `.chatDraftClear`. Text that is not the JSON above is `.damaged`.

- [ ] **Step 1: Write the failing tests**

```swift
func testSameListSameKeyOtherListOtherKey() async        // the fake TowerSending records keys
func testRefusalKeepsItsCodeAndSentence() async          // code == .changed
func testReadAsideResultKeepsTheReason() async           // interface package: down → TowerText.daemonDown
func testDraftSendsWordsOnStandardInputOnly() async      // stub script writes argv and stdin to files: the word is in stdin, not in argv
func testDraftFailureIsTheCommandsLine() async           // stderr "Error: no provider\n" → "no provider"
func testDraftUnreadableAnswer() async                   // stdout "{" → "the AI's answer could not be read"
func testWatchdogEndsAHungCall() async                   // 100 s on the hand clock: group ended, the 90-second line
func testCancelEndsTheWholeGroup() async                 // a stub with a child: both gone
func testKeptWordsRoundTripAndRemoval() async
func testUnreadableIsNotNone() async                     // a closed pool throws; a missing row is .none
func testDamagedTextIsDamaged() async                    // "x", "{}" → .damaged
func testNoChatReadsTheSetupDraft()                      // no EmbeddedChatKey description starts with "inbox_setup."
```

```go
// Seeds the row, runs each cleanup that touches the table (workbench deleted,
// target deleted); merge is covered in internal/workbenchfolders, goal in internal/watchmangoal.
func TestQueuedDraft_SetupRowSurvivesChatCleanups(t *testing.T)
func TestQueuedDraft_SetupRowSurvivesAnAccountPurge(t *testing.T)
```

Add the same row and one assertion to a merge test in `internal/workbenchfolders/merge_test.go` and a goal test in `internal/watchmangoal/goal_test.go`.

- [ ] **Step 2:** Run `make test-swift FILTER=InboxSetupServicesTests` and `make interface-test FILTER=TowerClient`. Expected: FAIL (types missing). The Go tests pass at once: they pin present behaviour.
- [ ] **Step 3:** Implement. `InboxSetupTowerLive`, `InboxSetupDraftCLI`, `InboxSetupWordsTable` are the live versions; `AppState+Tower.swift` gets `func makeInboxSetupTower() -> (any InboxSetupTower)?`, nil in a test run as `screenTower` is.
- [ ] **Step 4:** Run the same, `go test ./internal/db ./internal/workbenchfolders ./internal/watchmangoal`, `make lint-swift`, `make lint-diff`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(inbox): the setup's tower, draft and kept words on the Mac`.

---

### Task 2: The view model

**Depends on:** Task 1

**Files:** Create `Sources/ViewModels/InboxSetupRules.swift`, `Sources/ViewModels/InboxSetupViewModel.swift`, `Tests/InboxSetupViewModelTests.swift`, `Tests/InboxSetupRulesTests.swift`.

**Interfaces — Produces:**

```swift
enum InboxSetupRules {
    static let limit = 20
    static func merged(draft: [InboxRule], shown: [InboxRule]) -> [InboxRule]
    static func same(_ a: InboxRule, _ b: InboxRule) -> Bool     // action + the four lists as sets
    static func tooManyLine(_ count: Int) -> String?             // "Up to 20 rules. Remove 2 to go on"
    static func summary(_ rules: [InboxRule]) -> String          // "2 on top, 1 folded", "No rules"; unreadable ones not counted
}
@MainActor @Observable final class InboxSetupViewModel {
    enum Place { case first, tune }
    enum Screen: Equatable { case loading, unreadable(String), damaged, words, drafting, check }
    private(set) var screen: Screen
    var words: String                                   // didSet keeps it after 0.5 s
    private(set) var guesses: [InboxGuess]
    private(set) var rules: [InboxRule]
    private(set) var wishes: [String]
    private(set) var waiting: Int
    private(set) var state: String                      // "new", "rules", "skipped"; "" before the first read
    private(set) var draftError: String?                // screen 9's reason
    private(set) var saveError: String?                 // Looks Right's (K); Skip's is "Couldn't save: …" on the words screen (L)
    private(set) var changedLine: String?               // "The rules changed meanwhile. Look again."
    private(set) var unsavedLine: String?               // "Not saved yet: …"
    private(set) var isSaving: Bool
    var tooLongLine: String? { get }
    var tooManyLine: String? { get }
    var wordsChangedLine: String? { get }               // C108
    var canSetUp: Bool { get }                          // (words or an Important) and not too long
    var canLookRight: Bool { get }                      // not too many, not too long, not saving
    var canSaveGuesses: Bool { get }                    // an Important one, after a failure
    var skipTitle: String { get }                       // "Just show what waits for me · N", without it at 0
    func mark(of guess: InboxGuess) -> Bool?            // true Important, false Not really
    func setMark(_ value: Bool?, for guess: InboxGuess)
    init(tower: any InboxSetupTower, draft: any InboxSetupDrafting, store: any InboxSetupWordsStore, clock: any Clock<Duration>)
    func load() async                                   // also Try Again; keeps typed words, a list on the check screen and a running call
    func startOver() async
    func setUp()                                        // starts the call; the model owns its task
    func cancelDraft()
    func saveGuesses()                                  // to the check screen without AI
    func editWords()
    func backFromWords() -> Bool                        // ‹: true when it went to the rules, false: leave to the chat
    func leaveCheck()                                   // ‹ from the rules: an unsaved list is dropped
    func remove(_ rule: InboxRule)
    @discardableResult func looksRight() async -> Bool
    @discardableResult func skip() async -> Bool
    func openEdit() async                               // Tune's Edit: the check screen with saved rules, or the words
    func receive(words: String)                         // T8
    func stop()                                         // another workspace, and every way the app ends
    func finishForQuit() async                          // stop(), then the unwritten words, at most 2 s on the clock
}
```

Rules that the signatures do not say:

- A draft's rule that is `same` as a shown saved one is replaced by the saved one, in the draft's place. After the draft's rules come the other shown rules that have a key and are `guess` or unreadable, in their order.
- `saveGuesses` puts the Important guesses' own `rule` through the same merge.
- Each call has a number; an answer with an older number is dropped.
- The words a list was made from are remembered with it; C108 compares them, trimmed.
- `RefusalCode.changed`: read again; with saved rules the check screen, else the words screen; both with `changedLine`. It is cleared by the next action of the owner.
- After a successful save: `write(nil)`, state and rules read again. A failed `write(nil)` is tried again like any other write.
- Empty words and no marks also remove the row. When there is no kept row the field starts with the saved words.
- Too long words: `canLookRight` is false, with the line. Skip then saves the words read last and leaves the kept row.
- The retry of a failed write waits 5 s on the injected clock and writes the newest text.

- [ ] **Step 1: Write the failing tests** — every test named in either table of the spec that is not in Tasks 1, 3, 4, 6 or 7, `testKeptWordsGoOnlyAfterASave` among them, and:

```swift
// InboxSetupRulesTests
func testKeptImportantRuleFollowsTheDraft()       // draft [A], shown saved guess B → [A, B]
func testSavedWordsRuleIsReplaced()
func testUnreadableRuleStays()
func testSameRuleOnceAndTheSavedOneStays()        // lists in another order; the key survives
func testNeverSavedGuessIsReplaced()              // key ""
func testRemovedRuleDoesNotComeBack()
func testTooManyLine()                            // 20 nil; 22 "Up to 20 rules. Remove 2 to go on"
func testSummary()
// InboxSetupViewModelTests
func testKeptWordsGoOnlyAfterASave() async        // cancel, failure, ‹, stop: the row stays; Looks Right, Skip, all emptied: gone
func testQuitWritesTheLastWords() async           // typed, no 0.5 s passed: finishForQuit writes them; a hanging store: returns after 2 s
func testSkipFailureStaysWithTheReason() async
func testSkipWithTooLongWordsKeepsThem() async    // the old words are sent, no write(nil)
func testLooksRightIsOffWithTooLongWords()
func testNothingIsSavedBeforeLooksRight() async   // load, setUp, cancel, failure, saveGuesses, remove, edit, ‹: 0 saves
func testSetUpNeedsWordsOrAGuess()
func testWordsTooLong()                           // 4,000 on; 4,001 off with "Your words are too long: 4,000 characters at most"
func testLeavingTheTabKeepsTheCall() async        // load() while drafting: still drafting, one draft call
func testStopEndsTheCallAndKeepsTheWords() async
func testSaveMyGuessesOnlyWithAnImportantOne() async
func testNoRulesLeftStillSaves() async            // state "rules", rules []
func testSkipSavesSkippedAndNoRules() async       // the typed words are sent with it
func testNoDataShowsOnlyTheField() async
func testDoubleLooksRightSavesOnce() async
func testTypingDuringAWriteKeepsTheLastText() async
func testMarkOnAGoneGuessIsSentWithTheDraft() async
func testWordsChangedLine() async
func testBackFromWordsKeepsTheList() async
func testReceiveAddsANewLineAndCallsNothing() async // "a" + "b" → "a\nb"; words that already end the field are not added again
func testSetUpWhilePendingThenCleared() async     // a later get with fresh_start done: the rules are still there
```

- [ ] **Step 2:** Run `make test-swift FILTER='InboxSetupViewModelTests|InboxSetupRulesTests'`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same and `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(inbox): the setup's view model`.

---

### Task 3: One model, and which screen the tab shows

**Depends on:** Task 2

**Files:** Create `Sources/App/AppState+InboxSetup.swift`, `Tests/InboxSetupRoutingTests.swift`. Modify `AppState.swift:21-23` and one line at `initActionStrip`'s end, `Navigation.swift:405`, `TrayAppDelegate.swift` (`applicationShouldTerminate`, `applicationWillTerminate`).

**Interfaces — Produces:**

```swift
@MainActor @Observable final class InboxSetupCenter {
    private(set) var model: InboxSetupViewModel?
    private(set) var openedByItself: Bool
    var tuneRequests: Int                                // counts requests to open the setup in Tune
    func destinationSet()                                // from selectedDestination's didSet, on every assignment
    func attach(_ model: InboxSetupViewModel?)           // stops the one before
    func showsSetup(_ feed: Feed?) -> Bool               // feed?.setup?.isNew == true && openedByItself
}
extension AppState {
    func openInboxByItself()                             // sets the tab, then the mark
    var pickedDestination: SidebarDestination { get set } // the menu's binding: .inbox → openInboxByItself()
    func receiveInboxSetup(words: String)                // T8
}
```

`AppState` holds `let inboxSetup = InboxSetupCenter()`; the lines for it are won by moving a small private helper of `AppState.swift` into an existing extension, unchanged. `selectedDestination`'s `didSet` runs on an equal value too, so a second press on a notification clears the mark. The app has no tab shortcut and always starts on Home, so the two callers of `openInboxByItself` are the menu and the bare link `watchtower-nav://inbox`; **Set Up** is the third.

- [ ] **Step 1: Write the failing tests**

```swift
func testOnlyAPlainOpenShowsTheSetup()       // a table of every way in: menu → true (the bare link joins in Task 8); openHomeLink(.inbox), openInbox, openFromHome,
                                             // openBriefMessage, navigateToBriefing, navigateToIdea, openBuiltinInInbox,
                                             // selectedDestination = .inbox (notification, automation step) → false;
                                             // each from Targets and again with the setup on the screen
func testNoSetupWithoutAFeed()               // feed nil, or an old tower's feed without setup → false
func testSetupShowsNothingWhenRulesOrSkipped()
func testTheMarkEndsWithTheTab()             // Inbox → Targets → a card's link
func testTwoViewsShareOneModel()             // same instance after leaving the tab
func testAnotherWorkspaceGetsItsOwnModel() async // the old call is cancelled, its answer changes nothing
func testQuitFinishesTheSetupBeforeTheDaemonStops() async // beginStopForGood, commit, finishForQuit, …, stopDaemon
func testQuitKeepsAWordStillBeingComposed() async // marked text in the field: the kept row has it
func testQuitIsNotHeldByADeadTower() async   // the live store over a tower that never answers: the step returns at 2 s on the hand clock
func testReceiveOpensTheRightPlace()         // new → the setup; rules → tuneRequests + 1
```

- [ ] **Step 2:** Run `make test-swift FILTER=InboxSetupRoutingTests`. Expected: FAIL.
- [ ] **Step 3:** Implement. `openNavLink` in `AppState+HelpChat.swift` is not edited here: until Task 8, Step 3 the bare link opens the usual Inbox, and its row of the table test is added there. In `applicationShouldTerminate`'s `shutdownChat`, right after `beginStopForGood()` (which stays first, so no new turn or daemon start slips in), `ComposedText.commit()` brings a word still being composed or dictated into the model, then `finishForQuit()` is awaited, while the background process still runs. `applicationWillTerminate` calls `stop()` for the ways out that skip those steps.
- [ ] **Step 4:** Run the same, `wc -l` on `AppState.swift` (at most 2,100), `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(inbox): the tab opens on the setup only by itself`.

---

### Task 4: The screens of the first setup

**Depends on:** Task 3

**Files:** Create the four files of `Views/Inbox/Setup/`, `Tests/InboxSetupViewTests.swift`, `Tests/DesignShots/DesignShotFixtures+InboxSetup.swift`. Modify `ActionStripView.swift`, `DesignShotCatalog.swift`, `ComposedTextRedrawTests`.

**Interfaces — Produces:**

```swift
struct InboxSetupView: View { let model: InboxSetupViewModel; let place: InboxSetupViewModel.Place
    var approvals = 0; var onOpenApprovals: () -> Void = {}; var notice: InboxFreshStartNotice?; var onSaved: () -> Void = {} }
struct InboxSetupCheckView: View { let model: InboxSetupViewModel; var onSaved: () -> Void = {} }
struct InboxSetupLine: View                              // text, optional button; yellow fill as in A
struct InboxFreshStartLine: View { let notice: InboxFreshStartNotice; var onClose: (() -> Void)? }
enum InboxFreshStartClosed { static func at(dbPath: String) -> Int64; static func close(_ at: Int64, dbPath: String) }
```

- `ActionStripActionsView` gets `setup: InboxSetupViewModel?`, `showsSetup: Bool`, `onSetUp: () -> Void` with defaults, so tests and shots that do not pass them draw today's Inbox.
- The order in the tab: today's error banner, the feed's status line, then either the setup (approvals line, clearing, screen) over the whole tab, or the "not set up yet" line while the state is new, the clearing, and today's list and pane. The clearing's close button is only in the list.
- **Open** in the approvals line selects the Needs approval filter and shows the usual Inbox; the "?" card's cheat sheet request does the same with its sheet.
- After `onSaved` the feed is refreshed; Looks Right and Skip also close a `done` clearing.
- The column is `InboxCardColumn.readableWidth`. The field is `CommentTextEditor` with `EditorPlaceholder`.

- [ ] **Step 1: Write the failing tests**

```swift
func testApprovalsAreAboveTheSetup()         // 0 none; 1 "1 approval waits for you"; 3 "3 approvals wait for you"; on every screen case
func testFeedFailureKeepsTheWords()          // error over the setup, the model untouched
func testSetUpElsewhereKeepsTheWords() async // a feed with "rules": usual Inbox, the row still kept
func testNotSetUpLineOnlyWhileNew()
func testClearingLineClosesPerDatabase()     // closed for one path, shown for another; a later moment shows again
func testPendingClearingHasNoCloseButton()
func testLooksRightClosesTheDoneClearing() async
func testDefaultsDrawTodaysInbox()
```

Shots, light and dark: `inbox-setup-` + `words`, `words-long`, `drafting`, `failed`, `check`, `check-empty`, `check-many`, `check-unreadable`, `check-changed`, `check-save-failed`, `skip-failed`, `words-changed`, `unreadable`, `damaged`, `unsaved`, `approvals`, `clearing`, `from-home`.

- [ ] **Step 2:** Run `make test-swift FILTER='InboxSetupViewTests|ComposedTextRedrawTests'`. Expected: FAIL.
- [ ] **Step 3:** Implement; read `docs/design/desktop-style-guide.md` first.
- [ ] **Step 4:** Run the same with `|InboxReadingPane|ActionStrip` added, and `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** `make desktop-shots DESKTOP_SHOTS=<scratchpad>/shots`; compare each with its mockup screen and list the differences in the report.
- [ ] **Step 6:** Commit `feat(inbox): set up from the owner's words`.

---

### Task 5: Phase 1 review

**Depends on:** Task 4

- [ ] **Step 1:** An independent review of the branch's diff against the spec, with `docs/review/review-rules.md` and `docs/inventory/inbox-pulse.md`.
- [ ] **Step 2:** Fix what is accepted, each with its test. Commit per finding.

---

### Task 6: "What matters to you" in Tune

**Depends on:** Task 5

**Files:** Create `Views/Inbox/Tune/InboxTuneSetupRow.swift`, `Tests/InboxTuneSetupTests.swift`. Modify `InboxTuningPanel.swift`, `ActionStripView.swift`, the shot catalog.

**Interfaces — Consumes:** `InboxSetupViewModel`, `InboxSetupView(place: .tune)`, `InboxSetupCenter.tuneRequests`. **Produces:** `enum InboxTuneSetupRowState { case summary(String), notSetUp, unreadable, loading; static func of(_ model: InboxSetupViewModel) -> Self }`; the panel's `setup: InboxSetupViewModel?`, default nil: no row.

The row stands under the title. Edit and Set Up put the setup in the chat's place under a `KitPaneHeader` with ‹, "What matters to you" and ✕; the chat's model and its draft stay alive behind it. The pane is open or closed in `ActionStripActionsView`'s state, beside `tuneOpen`.

- [ ] **Step 1: Write the failing tests**

```swift
func testRowStates()                         // "2 on top, 1 folded"/Edit; "No rules"/Edit; "Not set up yet"/Set Up; "Couldn't read the setup"/Try Again
func testEditOpensTheSavedRules() async
func testNewDraftInTuneChangesTheShownListOnly() async // the saved list is untouched until Looks Right
func testBackGoesOneStep() async             // words → rules → chat; an unsaved list is gone, the words are not
func testBackDuringTheCallKeepsIt() async    // Edit comes back to it
func testLooksRightReturnsToTheChat() async  // the row has the new numbers
func testNoSkipInTune()
func testTuneRequestOpensTheEditor()
```

Shots: `inbox-tune-setup-row`, `-row-states`, `-check`, `-words`, light and dark.

- [ ] **Step 2:** Run `make test-swift FILTER='InboxTuneSetupTests|InboxTuningPanel'`. Expected: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** Run the same and `make lint-swift`. Expected: PASS; compare the shots with screens 10, E and G.
- [ ] **Step 5:** Commit `feat(inbox): change what matters in Tune`.

---

### Task 7: The Inbox section in Learned Rules

**Depends on:** Task 5. May run beside Task 6 in its own worktree: the files do not overlap but for `ActionStripView.swift` (one argument) and the shot catalog.

**Files:** Modify `InboxLearnedRulesView.swift`, `InboxLearnedRulesViewModel.swift`, `ActionStripView.swift`, `Tests/InboxLearnedRulesViewModelTests.swift`, the shot catalog.

**Interfaces — Consumes:** `InboxSetupTower`, `RefusalCode.changed`. **Produces:** `init(db: DatabasePool, tower: (any InboxSetupTower)? = nil)`, `inboxRules: [InboxRule]`, `inboxError: String?` (J), `func removeInboxRule(_ rule: InboxRule) async`, `func loadInbox() async`.

A trash press saves the state `rules`, with `words` and `revision` as read, without that rule: a save as `skipped` touches no rules (`TestSetupSave_SkippedTouchesNoRules`), so the press would look done and change nothing. While it runs every Inbox trash button is off. The section is hidden when the state is `new` or there is no tower. After a removal the setup model of `AppState` is read again, so Tune's row is right.

- [ ] **Step 1: Write the failing tests**

```swift
func testLearnedRulesRemoveSavesTheRest() async        // also from "skipped", which becomes "rules"; the words stay as read
func testLearnedRulesRemoveFailureKeepsTheRule() async
func testLearnedRulesStaleRemoveShowsTheCurrentList() async // "The rules changed meanwhile. Look again."
func testLearnedRulesInboxUnreadable() async           // mutes and boosts still load; Try Again reads again
func testLearnedRulesUnreadableRuleCanBeRemoved() async
func testLearnedRulesNoSectionBeforeSetup() async
```

- [ ] **Step 2:** Run `make test-swift FILTER=InboxLearnedRules`. Expected: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** Run the same and `make lint-swift`. Expected: PASS; compare the shots with screens 11 and J.
- [ ] **Step 5:** Commit `feat(inbox): the Inbox rules in Learned Rules`.

---

### Task 8: Documents, review, gate, merge

**Depends on:** Tasks 6, 7

- [ ] **Step 1:** `docs/features/inbox-core.md`: a section on the Mac's setup (the one model, the mark, the kept words' row, the save's key), and its summary in `docs/features/README.md`. The user guide is T20a's.
- [ ] **Step 2:** An independent review of the whole branch to a verdict; accepted findings are fixed with tests.
- [ ] **Step 3:** Merge the fresh umbrella (after #1495 and #1478) and run the inner loop again; count `AppState.swift` again, since `main` changed it too (at most 2,100 lines). Then, as the last commit of its own: `openNavLink` calls `openInboxByItself()` for a bare Inbox link, with the link's row in `testOnlyAPlainOpenShowsTheSetup` beside the menu's. A reviewer reads this commit.
- [ ] **Step 4:** Take the claim `quiet-start:full-gate`; run every job of the umbrella plan's gate list one at a time, `cmd` apart from Swift; release the claim. A failure that is not on the known list stops the merge.
- [ ] **Step 5:** Merge `--no-ff` into `feature/quiet-start` as `quiet start T07: The setup screens on the Mac`. Never into `main`.
- [ ] **Step 6:** Target #1458 to `done`. Write to #276: the merge commit, the review's verdict, the gate's result, what was not run, and the contracts of the spec's "What other tasks get" for T8, T10, T19 and T20a with the final names. Clean up with the session's own cleanup command, then `finish_session`.
