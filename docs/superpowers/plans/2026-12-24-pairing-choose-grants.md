# Choose What a Phone May Do Before Link — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner chooses the phone's four grants with switches on the pairing sheet's code step, and Link saves the link and the grants together.

**Architecture:** The hub reads the starting grants in the transaction that saves the request and sends them on the `sas` event. The CLI passes them to the sheet, and passes the owner's choice back in the stdin answer. `Center.ConfirmRequest` writes the choice in the transaction that links the phone.

**Tech Stack:** Go (`internal/hub`, `cmd`), SwiftUI and `@Observable` (`WatchtowerDesktop`), SQLite sidecar. No migration.

**Spec:** [docs/superpowers/specs/2026-12-24-pairing-choose-grants-design.md](../specs/2026-12-24-pairing-choose-grants-design.md) (approved, ask #3011). **Mockup:** [index.html](../../design/mockups/pairing-sheet-choose-grants/index.html). Target #3547.

## Global Constraints

- JSON grants object, on `sas` and in the answer: `{"chat":bool,"typing":bool,"start_sessions":bool,"permissions":bool}`. All four keys are required; an absent or `null` object means "no grants given".
- New phone: chat true, the rest false. Stored phone: the stored columns, with `start_sessions` = `start_sessions_granted AND typing_allowed`.
- Old-hub text, exact: `The hub is out of date: restart Watchtower, then link again.`
- Terminal pairing (`hub pair` without `--json`) and `aoh link` do not change. `cmd/hub_pair_tty*_test.go` and `cmd/aoh_link_test.go` pass unedited.
- `testProj16_*`, `TestProj16_*` and `TestProj21_*` pass unedited. If one would fail, stop and tell the controller.
- No test waits on real time: use `synctest`, fakes, or the test's clock. No `sleep` or polling loops in Bash.
- Public repo: neutral samples only ("iPhone A", `example.com`), no live data. Never run a repo-built CLI on the live database.
- Go: `-trimpath`; lint with `make lint-diff`. Swift: `make lint-swift` (`lint-diff` does not check Swift). Run only the checks a task names.
- Self-review against `docs/review/review-rules.md` before hand-back: Go sections for Tasks 1–2, "Swift / Desktop conventions" for Tasks 3–4. Task 4 also reads `docs/design/desktop-style-guide.md`.
- Commit messages end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

Cases the spec implies but does not list. Each has a test in the task named.

1. A saved phone with every grant off: `grants` with four `false` values must be sent, not dropped as empty, and the owner's all-off choice must be written. — Task 1 `TestAllGrantsOffIsStillAChoice`, Task 2 (the all-off row of `TestHubPairStreamPassesTheChosenGrants`).
2. The owner leaves typing off, then the phone's first device record repeats its typing request: no "Allow to type?" ask. — Task 1 `TestNoTypingAskAfterTheOwnersChoice`.
3. A phone linked before whose id comes back in another letter case: its saved access is shown, and the same row is written. — Task 1, a row of `TestSASEventCarriesStartingGrants`.
4. A `sas` whose `grants` lacks a key: the sheet fails with the old-hub text; it does not drop the line and wait forever. — Task 3 `testASASWithoutGrantsSaysTheHubIsOld`.
5. The owner re-links a phone that was reset and allows permission prompts: the phone's first record must not take the grant away because of a request saved by the old link. — Task 1 `TestAStaleRequestDoesNotTakeChosenPermissions`.
6. A `refused` or `linked` line that was already queued when the sheet failed on an old hub: the failure text stays. — Task 3, same test.

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 1. Go hub | none | Go | hard |
| 2. CLI | Task 1 | Go | mechanical |
| 3. Swift model | none | Swift | hard |
| 4. Swift views | Task 3 | Swift | hard |
| 5. Docs | Tasks 1–4 | after both lanes are merged | mechanical |

The Go lane runs in this session's worktree, the Swift lane in its own locked worktree and branch. The controller merges the Swift lane into `wt/session-9-4` after Task 4's review, then starts Task 5. The lanes share no file.

---

### Task 1: The hub sends starting grants and saves the choice with the link

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `internal/hub/link/phone_grants.go`, `internal/hub/link/phone_grants_test.go` (`grants.go` exists: it builds the grant records and keyboxes, and is not touched)
- Modify: `internal/hub/link/events.go` (`PairEvent`), `internal/hub/link/hello.go` (`decideHello`), `internal/hub/link/keybox.go` (`ConfirmRequest`, `Confirm`, `ConfirmLinked`)
- Modify: `internal/hub/control.go` (`ControlRequest`, `ControlAnswer`, `broadcast`, `hubRuntime.confirm`, `LinkErrClass`)
- Test: `internal/hub/control_test.go`; a new `internal/hub/link_grants_test.go`; `internal/hub/link/center_test.go` (four `ConfirmRequest` calls gain `nil`, nothing else)

**Interfaces — produces:**

```go
// package link (phone_grants.go)
type PhoneGrants struct {
	Chat          bool `json:"chat"`
	Typing        bool `json:"typing"`
	StartSessions bool `json:"start_sessions"`
	Permissions   bool `json:"permissions"`
}
func (g *PhoneGrants) UnmarshalJSON(b []byte) error // an error when any of the four keys is missing or null
var ErrStartNeedsTyping = errors.New("starting sessions needs typing")

func startGrantsTx(tx *sql.Tx, device string) (g PhoneGrants, linkedBefore bool, err error)
func saveGrantsTx(tx *sql.Tx, device string, g PhoneGrants, now time.Time) (typingTaken bool, err error)

func (c *Center) ConfirmRequest(device, code, requestID string, ok bool, grants *PhoneGrants) (linked bool, err error)

// PairEvent gains (sas only)
Grants       PhoneGrants
LinkedBefore bool

// package hub
// ControlRequest gains
Grants *link.PhoneGrants `json:"grants,omitempty"`
// ControlAnswer gains (both set on every sas, nil on any other line)
Grants       *link.PhoneGrants `json:"grants,omitempty"`
LinkedBefore *bool        `json:"linked_before,omitempty"`
```

- [ ] **Step 1: Write the failing link tests** in `phone_grants_test.go`, on the rig `center_test.go` uses. Assertions:
  - `TestSASEventCarriesStartingGrants` (table): no row → `{Chat: true}`, `LinkedBefore` false; a row with chat off and typing and permissions on → those values, true; `start_sessions_granted` on with typing off → `StartSessions` false; a row whose id differs only in letter case → its stored values, true.
  - `TestLinkSavesTheChosenGrants`: a new phone confirmed with `{Chat: false, Typing: true, StartSessions: true, Permissions: true}` → the four columns equal the choice and `decided_at` equals the rig's clock.
  - `TestAllGrantsOffIsStillAChoice`: a stored phone with all grants on, confirmed with `PhoneGrants{}` → all four columns are 0.
  - `TestARelinkCanTakeTypingAway`: typing on, re-link with typing off → column 0 and `onRevoke` called exactly once with the device. A re-link that keeps typing on, and a new phone with typing off, call it zero times.
  - `TestAFailedGrantWriteLinksNothing`: a trigger created through `WithTx`, `BEFORE UPDATE OF chat_allowed ON devices` with `RAISE(ABORT, 'test')`. Confirm returns an error; no `devices` row, the code is not used, the request is still in `PendingLinks`, no `linked` event. Drop the trigger, confirm again → linked with the chosen grants.
  - `TestAnAnswerThatDoesNotLinkGrantsNothing` (table: refuse; replaced request; expired code; a second confirm after the first linked with other grants): the `devices` grant columns and `decided_at` are the same before and after.
  - `TestNoTypingAskAfterTheOwnersChoice`: the hello asks for typing. Confirm with typing off → `onTypingAsk` not called, then the phone's device record with the same request → still not called. Confirm with `nil` grants → called once.
  - `TestLinkAndAllowLastWriteWins`: `Allow(chat, false)` between the `sas` and a Link with chat on → chat on; `Allow(chat, false)` after that Link → chat off.
  - `TestAPhoneCanStillWithdrawChosenTyping`: Link with typing on, then a device record that withdraws the request → typing off. The same for permissions: Link with permissions on, a record that asks, then one that does not → permissions off.
  - `TestAStaleRequestDoesNotTakeChosenPermissions`: a stored phone with `permissions_requested` 1. Link with permissions on, then its first device record with no permission request → `permissions_allowed` stays 1. The same record with a request → `permissions_requested` is 1 and the grant stays. A re-link with `nil` grants keeps `permissions_requested`, as today.
  - `TestStartWithoutTypingIsRefused`: `ConfirmRequest(…, true, &PhoneGrants{StartSessions: true})` → `ErrStartNeedsTyping`; the request still waits.
  - `TestGrantsJSONNeedsEveryKey`: each of the four objects with one key missing, and one with a `null` value, fails to decode; the full object round-trips.
- [ ] **Step 2: Run red.** `go test -trimpath ./internal/hub/link` — expected: a compile failure on `PhoneGrants`.
- [ ] **Step 3: Implement the link side.**
  - `decideHello` calls `startGrantsTx` in its transaction, only on the path that emits the `sas`.
  - `ConfirmRequest` checks `ErrStartNeedsTyping` before it opens the transaction, and only for a yes. `saveGrantsTx` runs after `linkPending` in the same transaction, only when `grants != nil`. It reads `typing_allowed` before it writes; `typingTaken` is "was on, is now off".
  - `saveGrantsTx` also sets `permissions_requested = 0`. The hello carries no permission request, so the stored one is from the old link; `Center.rewrite` would read the phone's first "not asked" as a withdrawal and take the grant just given. The phone's next record sets the request again. `typing_requested` needs nothing: `linkPending` takes it from the hello.
  - When `grants != nil`, `asks` stays false. When `typingTaken` and the transaction committed, append the device to `c.revoked`.
  - `decisionUsedByThisDevice` writes no grant. `Confirm` and `ConfirmLinked` pass `nil`.
  - All device lookups use `COLLATE NOCASE`.
- [ ] **Step 4: Run green.** `go test -trimpath ./internal/hub/link ./internal/hub/state` — expected: PASS, with `TestARelinkKeepsGrantsAndRefreshesFacts` and `TestChatGrant_SurvivesRelink` unedited.
- [ ] **Step 5: Write the failing hub tests.**
  - `TestPairSASAnswerCarriesTypingRequested` gains: the marshalled `sas` has `grants` with four keys and `linked_before`, also when all are false; a `waiting` line has neither key.
  - `TestConfirmRefusesStartWithoutTyping`: the answer's error is `bad_request`; the request still waits; a corrected yes then links.
  - `TestAFailedLinkAnswersFailed`: with the trigger of Step 1 the answer's error is `failed` and the phone is not linked.
  - `TestLinkWithGrantsRepublishesChat`: a re-link with chat off reaches the publisher's past-retry path with exactly `grantKinds`; a confirm without grants, and a refusal with grants, do not.
- [ ] **Step 6: Run red.** `go test -trimpath ./internal/hub -run 'PairSAS|ConfirmRefuses|FailedLink|LinkWithGrants'` — expected: FAIL.
- [ ] **Step 7: Implement the hub side.** `broadcast` sets both pointers on a `sas` only. `hubRuntime.confirm` passes `r.Grants`; after a confirm that linked with grants it calls `h.publishPastRetry(grantKinds...)`. `LinkErrClass` maps `link.ErrStartNeedsTyping` to `ErrClassBadRequest`.
- [ ] **Step 8: Run green and lint.** `go test -trimpath ./internal/hub/link ./internal/hub/state ./internal/hub`, `go vet -trimpath ./cmd` (it must still compile), `make lint-diff` — expected: PASS.
- [ ] **Step 9: Commit** — `feat(hub): save the owner's grants with the phone's link (#3547)`.

---

### Task 2: The CLI carries the grants both ways

**Weight:** mechanical. **Depends on:** Task 1.

**Files:**
- Modify: `cmd/hub_link.go` (`hubPairSAS`, `hubPairConfirm`, `pairAnswer`, `readPairConfirm`, `pairConfirmRequest`, `pairStream`)
- Test: `cmd/hub_test.go` (expected `sas` keys at ~1025, 1077 and 1237; new tests beside the scripted-hub tests)

**Interfaces:**
- Consumes: `link.PhoneGrants` (strict decode), `ControlAnswer.Grants`, `ControlAnswer.LinkedBefore`, `ControlRequest.Grants` from Task 1.
- Produces, on stdout and stdin:

```go
// hubPairSAS gains; both absent when the hub sent none
Grants       *link.PhoneGrants `json:"grants,omitempty"`
LinkedBefore *bool        `json:"linked_before,omitempty"`
// hubPairConfirm gains
Grants *link.PhoneGrants `json:"grants,omitempty"`
// pairAnswer gains
grants *link.PhoneGrants
```

- [ ] **Step 1: Write the failing tests.**
  - The three key and line assertions gain `grants` and `linked_before`. The scripted hub's `sas` answers gain both fields.
  - `TestHubPairStreamPassesTheChosenGrants` (table: all on; all off; only chat; typing and permissions): the control request the hub receives has exactly those four values, and `confirm` is true.
  - `TestHubPairGrantsNeedAHubThatTakesThem`: a scripted `sas` with a request id and no `grants`, then a yes with grants → the command returns `errPairHubTooOld` and the hub receives no confirm. The same `sas` and a yes without grants → the confirm is sent, as today.
  - `TestHubPairPartialGrantsIsANo` (table, one missing key each): the hub receives `confirm: false`.
  - `TestHubPairEqualSASPrintsOnce`: the hub sends the same `sas` twice, each decoded into its own pointers → one line printed.
  - A no with grants reaches the hub without `grants` (a row in the first table's sibling test `TestHubPairRefusalSendsNoGrants`).
- [ ] **Step 2: Run red.** `go test -trimpath ./cmd -run 'TestHubPair'` — expected: FAIL on the new keys and tests.
- [ ] **Step 3: Implement.**
  - `pairStream` compares with `reflect.DeepEqual(line, shown)` instead of `==`, because the pointers differ.
  - `pairConfirmRequest`: a yes with `ans.grants != nil` and `shown.Grants == nil` is `errPairHubTooOld`, checked next to the `shown.Request == ""` case and before `replaced`. A yes copies `ans.grants` into the request; a no never does.
  - `cmd/hub_pair_tty.go` is not changed: it leaves both fields nil, so its `==` stays correct.
- [ ] **Step 4: Run green and lint.** `go test -trimpath ./cmd -run 'Hub|AOH'`, `make lint-diff` — expected: PASS, with the terminal and `aoh` tests unedited.
- [ ] **Step 5: Commit** — `feat(cli): pass the pairing grants through hub pair --stream (#3547)`.

---

### Task 3: The pairing model holds the choice and locks while linking

**Weight:** hard. **Depends on:** none (the line's shape is in Global Constraints).

**Files:**
- Create: `WatchtowerDesktop/Sources/ViewModels/PairingGrants.swift`
- Modify: `MobilePairingModel.swift`, `MobileSettingsModel.swift` (drop `pairingPhoneRow` and its argument; drop `lastReadRows` too if nothing else reads it), both in `WatchtowerDesktop/Sources/ViewModels/`
- Modify, only enough to compile: `Views/Settings/MobileLinkSheet.swift`, `Views/Settings/MobilePairingGrantsPreview.swift` (drop `make`), `Tests/DesignShots/DesignShotFixtures+MobileSettings.swift` (its `sas` lines gain `grants` and `linked_before`; `markConfirmed()` becomes `markSent(.link)`)
- Test: `MobilePairingModelTests.swift`, `PairingSheetGrantsTests.swift`, `MobileSettingsModelTests.swift` (one `sas` fixture), in `WatchtowerDesktop/Tests/`

**Interfaces — produces:**

```swift
struct PairingGrants: Equatable, Sendable {
    var chat, typing, startSessions, permissions: Bool
    /// Turning typing off also turns startSessions off; startSessions cannot turn on while typing is off.
    mutating func set(_ grant: Kind, _ on: Bool)
    enum Kind: CaseIterable { case chat, typing, startSessions, permissions }
    /// Keys in alphabetical order.
    var json: String { get }
}

// MobilePairingModel
case sas(code: String, phone: String, deviceID: String, typingRequested: Bool, linkedBefore: Bool)   // Step
enum Sent: Equatable { case link, refuse }
private(set) var choice: PairingGrants?      // non-nil only in .sas
private(set) var sent: Sent?                 // non-nil while the step is locked
var isLocked: Bool { get }                   // sent != nil
func setGrant(_ grant: PairingGrants.Kind, _ on: Bool)   // does nothing when locked or outside .sas
func confirm(_ ok: Bool, answering shown: Question)      // unchanged signature
func markSent(_ answer: Sent)                            // replaces markConfirmed()
nonisolated static func answerLine(confirm: Bool, _ shown: Question, grants: PairingGrants?) -> String
nonisolated static let hubTooOldText = "The hub is out of date: restart Watchtower, then link again."
```

A yes, exact line: `{"code":"0513","confirm":true,"grants":{"chat":true,"permissions":false,"start_sessions":false,"typing":true},"moves_to_relay":false,"request":"r1"}`. A no has no `grants` key.

- [ ] **Step 1: Write the failing tests.** In `MobilePairingModelTests`:
  - `testLinkLocksTheStepAndSendsOnce`: set typing on, confirm twice → one line sent, equal to the line above; the step is still `.sas`; `sent == .link`; `setGrant` then changes nothing.
  - `testRefuseLocksAndSendsNoGrants`: one line, `"confirm":false`, no `grants`; `sent == .refuse`.
  - `testANewQuestionResetsTheChoice`: once while choosing and once while locked. A `sas` with another request → `choice` equals the new line's grants and `sent` is nil.
  - `testAReprintKeepsTheChoice`: the same question again, then the same question with another name → `choice` unchanged, `phone` updated. While locked → still locked. An answered question with an empty `request` unlocks, as today, with its choice kept.
  - `testASASWithoutGrantsSaysTheHubIsOld` (table: no key; `null`; one key missing): the step is `.failed(hubTooOldText)`, the session was stopped, nothing was sent. A `refused` and a `linked` line delivered after that change nothing, and `onLinked` is not called.
  - `testAFailedLinkShowsTheErrorAndNoGrants`: Link, then the child ends with stderr `Error: the hub refused the request (failed)` → `.failed` with that text; `choice` and `sent` are nil.
  - `testTheRelayWarningStaysWhileLinking`: `relayMoveWarning` is set before and after `confirm(true, …)`, and nil after `linked`.
  - `testDismissingWhileWaitingAfterLinkStopsQuietly` becomes `testDismissingWhileLinkingStopsQuietly`: `cancel()` while locked stops the session, and later lines change nothing.
  - `testFailedStepShowsNoGrantBox` checks `choice == nil`, for a stream that ends before Link too.
  - Existing tests: `sas` fixtures gain `grants`; `.waiting` after an answer becomes the locked `.sas`; expected yes lines gain `grants`. `testAnEmptyRequestStillAnswersAndAnOldHubFailsWithItsText` keeps its subject, the empty `request`.

  In `PairingSheetGrantsTests`: `testTypingOffTurnsStartOff` (typing and start on, typing off → both off; `set(.startSessions, true)` while typing is off changes nothing). Remove the tests of the stored preview: `testNewPhonePreview`, `testRelinkShowsStoredGrants`, `testRelinkStartSessionsOffWithoutTyping`, `testSASBeforePhonesLoadedShowsNewPhoneDefaults`, `testFailedReadKeepsStoredGrantsInThePreview`. The starting values are now the hub's (Task 1 `TestSASEventCarriesStartingGrants`).
- [ ] **Step 2: Run red.** `make test-swift FILTER='MobilePairing|PairingSheetGrants|MobileSettings'` — expected: a compile failure on `PairingGrants`.
- [ ] **Step 3: Implement.**
  - `Line.grants` decodes into a private struct of four optional Bools, so a partial object still decodes the line; any nil means "no grants".
  - The old-hub failure increments `generation` before `stopSession()`, so queued lines are ignored; `receive` also returns at once in `.failed`, for lines fed directly.
  - `finish` and `start()` clear `choice` and `sent`. `confirm` keeps the step, the question and the relay warning.
  - `grantsPreview` stays for this task as a read-only value built from `choice`, `typingRequested` and `linkedBefore`; Task 4 removes it.
- [ ] **Step 4: Run green and lint.** The Step 2 command, then `make lint-swift` — expected: PASS.
- [ ] **Step 5: Commit** — `feat(desktop): hold the phone's grants on the pairing step (#3547)`.

---

### Task 4: The switches box and the result step

**Weight:** hard. **Depends on:** Task 3.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Settings/MobilePairingGrantsChoice.swift` (the switches box), `WatchtowerDesktop/Sources/Views/Settings/MobilePairingResult.swift` (the linked box)
- Delete: `MobilePairingGrantsPreview.swift` (move `MobilePairingGrantsBox` to the choice file)
- Modify: `MobileLinkSheet.swift` (drop the `settings` parameter and its dialogs), `MobileSettingsView.swift:98`, `MobilePairingModel.swift` (drop `grantsPreview`)
- Modify: `WatchtowerDesktop/.swiftlint-baseline.json` only if moved lines need it; no new violation is added to it
- Test: `PairingSheetGrantsTests.swift`, `DesignShotFixtures+MobileSettings.swift`

**Interfaces:**
- Consumes: Task 3's `choice`, `setGrant`, `sent`, `isLocked`, `linkedPhone`, `PairingGrants.Kind`.
- Produces: `MobilePairingSheet(model:width:onDone:)`; `static func allowedText(_ row: MobileSettingsModel.PhoneRow) -> String` on `MobilePairingResult`.

**Copy (exact):**

| Place | Text |
|---|---|
| Box title, first line | `What this phone may do` / `It always sees this Mac's board and sessions.` |
| Chat | `Ask the AI from the phone` |
| Typing into sessions | `Sends text to sessions on this Mac`; when the phone asks and the switch is off, in the accent colour: `The phone asks for it. Sends text to sessions on this Mac` |
| Starting sessions | `Starts a session on a board target`; typing off: `Needs typing`, disabled |
| Permission prompts | `Approves commands, one at a time` |
| Footer | `You can change this later in Settings → Mobile.`; linked before, prefix: `Linked before: this is its saved access.` |
| Locked after Link | primary button `Linking…`, disabled |
| Locked, either answer | `Done` (`.cancelAction`) in place of `Refuse` |
| Linked box | title `Allowed`; the granted names joined with `, `, or `Only viewing the board and sessions`; then, by what is granted, `Typing also needs its own switch on the iPhone.`, `Permission prompts also need their own switch on the iPhone.` or, with both, `Typing and permission prompts also need their own switch on the iPhone.` (no line with neither); footer `Change access in Settings → Mobile.` |

- [ ] **Step 1: Write the failing tests** in `PairingSheetGrantsTests`:
  - `testCodeStepCopy`: the texts of the table for a new phone, a requesting phone (off, then on), and a phone linked before.
  - `testTheLockedStepCanBeClosed`: after Link the sheet has `Linking…` and `Done`, no `Refuse`; Done calls `onDone`. After Refuse: `Done`, and the primary button still reads `Link`, disabled.
  - `testLinkedStepShowsOnlyStoredGrants`: Link sent with typing on; no row, or a failed read → `Loading…` and no grant name; the row then arrives with typing off → `Typing into sessions` is not shown.
  - `testLinkedStepResultCopy`: all four → `Chat, Typing into sessions, Starting sessions, Permission prompts`; none → `Only viewing the board and sessions`; start granted with typing off → not listed. The "own switch on the iPhone" line: typing only, permissions only and both each give their own text; only chat or nothing gives no line. The work-alerts and in-touch lines are there. No Allow… or Revoke button.
  - Keep `testLinkedRowAppearsOnRefresh`, `testLinkedRowMatchesIdCaseInsensitively`, `testLinkedRowMissingShowsLoading` and `testFailedReadOnTheLinkedStepShowsLoading`, adapted to the new initialiser. Remove `testGrantFailureShowsInSheet`, `testStaleNoticeIsNotShownInTheSheet` and `testNoticeShowsWhileTheRowIsLoading`: the sheet writes nothing through Settings any more. `testDismissClearsPendingAllows` stays unedited.
- [ ] **Step 2: Run red.** `make test-swift FILTER='PairingSheetGrants'` — expected: FAIL on the new copy.
- [ ] **Step 3: Implement both views** from the design kit's switch and card, with `Spacing` and `Tone` tokens. The relay warning stays above the code. Each switch has its title as the accessibility label and its caption as the hint. Settings' own row, `MobilePhoneGrantsView`, `MobileGrantDialogs` and `pairingDismissed()` do not change.
- [ ] **Step 4: Design shots.** `mobilePairingConfirming` shows the locked state with the relay warning. Add `mobilePairingLinking` and `mobilePairingLinking-narrow` (locked, no warning), `mobilePairingSAS-asksTyping`, and `mobilePairingLinked-viewOnly`. Run `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare every `mobilePairing*` image, light, dark and narrow, with the mockup: nothing clipped, no text cut. Report the differences.
- [ ] **Step 5: Run green and lint.** `make test-swift FILTER='MobilePairing|PairingSheetGrants|MobileSettings|DesignShot'`, `make lint-swift` — expected: PASS.
- [ ] **Step 6: Commit** — `feat(desktop): choose the phone's access before Link (#3547)`.

---

### Task 5: Guide, feature notes and inventory

**Weight:** mechanical. **Depends on:** Tasks 1–4.

**Files (modify):** `docs/guide/reference/settings.md` (~63), `docs/guide/features/iphone.md` (54, 124–126), `docs/features/go-hub.md` (83, 574+), `docs/features/mobile-companion.md` (138), `docs/features/README.md`, `docs/superpowers/specs/2026-12-12-pairing-sheet-grants-design.md` (D5), `docs/inventory/workbench.md` (PROJ-16 at 2170 and ~2253, PROJ-21 at 2639 and ~2687)

- [ ] **Step 1: Guide**, following `docs/guide/WRITING.md`. Step 4 of "Link a phone": check the code, choose what the phone may do, then Link. "Let the phone do more": access is given when linking, or later with **Allow…** in Settings → Mobile; typing and permission prompts also need their own switch on the iPhone, both off at first, in either case. The settings page's pairing bullet says the same.
- [ ] **Step 2: Feature notes.** `go-hub.md`: the `grants` and `linked_before` keys, the answer's optional `grants` and their absence rule, one transaction, `bad_request`, the old-hub refusal. `mobile-companion.md`: the #2865 entry now describes the switches, the locked step and the read-only result. Update the summaries in `README.md`.
- [ ] **Step 3: Superseded line** at D5 of the #2865 spec, linking the new spec.
- [ ] **Step 4: Inventory**, dated 2026-12-24, "approved in ask #3011", with the spec's A6 wording. PROJ-16 and its 2026-10-17 amendment gain "or with its switch on the pairing sheet, saved by Link". PROJ-21 gains "or with its own switch on the pairing sheet, saved by Link, with no separate confirmation: the switch says what it gives ("Approves commands, one at a time"), starts off for a new phone, and Link is the confirmation". Guard test names do not change.
- [ ] **Step 5: Check.** `go test -trimpath ./docs/guide` — expected: PASS (it enforces the 8 KB page cap). `bash scripts/leak-check.sh origin/main..HEAD` — expected: clean.
- [ ] **Step 6: Commit** — `docs: choosing a phone's access before Link (#3547)`.

---

## After the tasks (controller)

1. Each task is reviewed by a Claude reviewer with `codex-review` beside it; the fix rounds go to `implementer`.
2. Merge `origin/main`, then run the full gate once: `make test`, `make test-swift`, `make lint-all`, and every other job of `.github/workflows/*.yml` by its own command. No phone code changes, so `make mobile-test` runs only as part of those jobs.
3. A final review of the whole branch, then a PR into `main`, merged when CI's job conclusions are green.
