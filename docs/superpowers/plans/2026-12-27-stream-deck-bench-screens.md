# Stream Deck: One Workbench at a Time, a Picker, a Screensaver — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The deck shows the workbench that is open on the Mac: what waits, its sessions, its automations, and a bottom row that is always the same. It has a picker, one key for everything that waits elsewhere, and a logo animation while the Mac is locked.

**Architecture:** The app stores the open workbench in its preferences, and the plugin reads it at each poll. A press on an automation posts a fourth kind of signed message (`v: 4`); `StreamDeckAnswerReceiver` checks it and starts the automation through `QuickRunCenter`, the app's own quick run. In the plugin, `data.js` reads, `screen.js` chooses the keys, and three new modules hold what can be tested alone: `others.js`, `launch.js` and `sleep.js`.

**Tech Stack:** Swift (CryptoKit, GRDB), Node 24 without dependencies (`node:test`, `node:crypto`; `node:sqlite` in tests only), JXA for one helper. No Go code, no migration.

**Spec:** [docs/superpowers/specs/2026-12-27-stream-deck-bench-screens-design.md](../specs/2026-12-27-stream-deck-bench-screens-design.md) (approved, ask #3205). **Mockup:** `docs/design/mockups/stream-deck-bench-screens/` (approved, ask #3200). Target #3730.

How the spec's tasks are split: the spec's task 1 is Task 1, 2 is Task 2, 3 is Task 3, 4 is Task 5, 5 is Tasks 4 and 6–9, 6 is Task 10. One change of order: the shared file `automation-keys.json` is made in Task 1, not with the plugin's data, because Tasks 3 and 5 both need it.

Two changes to the spec's text; where they differ, this plan is right. (1) Spec §5 starts a deck run through the private `start`; Task 3 uses `launch`, which `start` itself calls, so that a deck run never changes the error the Mac shows. The start form, the CLI call and the finish notice stay the same. (2) The helper of spec §6 prints one more line, `ready`, once it listens (Task 9).

## Global Constraints

- The notification name, the key, the switch's storage and the 4096-byte limit do not change. Message versions 1–3 do not change.
- Version 4 is `{"v":4,"key","automation","confirmed":0|1,"nonce","at","mac"}`. MAC: lowercase hex HMAC-SHA256 over the fields, each `<UTF-8 byte length>:<bytes>`, integers in decimal, in this order: `watchtower-deck-automation`, v, key, automation, shown label, `confirmed_hash`, confirmed, nonce, at. The label and the hash are never sent.
- Preferences of `com.watchtower.desktop`: `streamDeck.workbenchID` = `<id>:<Unix ms>`, `streamDeck.workbenchDatabase` = the database's path, `streamDeck.automationReply` = `<nonce>:opened` or `<nonce>:refused`. Only the app writes them.
- Times: frame 250 ms, poll 2 s, message at most 4 s old and 1 s ahead, wait 8 s, result 2 s, second press 5 s, blink 30 s, black after 30 min, limits every 60 s.
- An active run is `queued`, `running` or `waiting`, dry runs included.
- The plugin writes nothing to the database. Every outside command goes through a parameter that tests replace.
- While the Mac is locked no name, count or limit is drawn, and only the lock is read.
- A log line has a reason and a number only: no name, label, text, key or MAC.
- Texts on keys are copied from the spec word for word. Drawings are those of the mockup.
- No existing guard test is relaxed or renamed. If one would fail and spec §11 does not say so, stop and tell the controller.
- No test waits on real time: inject the clock or use fake timers. No `sleep` or polling loops in Bash.
- Public repo: neutral samples only (`acme`, `Nightly check`), no live data, no local absolute paths. Never run a repo-built CLI on the live database.
- Swift: `make test-swift FILTER=…` and `make lint-swift` (`lint-diff` does not check Swift). Node: `make deck-test`. Run only the checks a task names. `make deck-test` is green at the end of every task.
- Self-review against `docs/review/review-rules.md` before hand-back ("Swift / Desktop conventions" for Swift).
- Commit messages end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

Cases the spec implies but does not list. Each has a test in the task named.

1. The automations row shifts between two frames (one is added or disabled), so the owner's second press lands on another automation: it never runs that one. — Task 8 `the row moves under the finger`.
2. The owner chooses workbench A and then B quickly, and the Mac publishes A late: the deck may show A for a moment, but it ends on B, and an echo of the workbench already on screen closes nothing. — Task 6 `the Mac's echo of a choice`.
3. A row is on its second page when its items go away: it shows the last page that has items, never an empty row with items hidden. — Task 6 `a page that is gone`.
4. Two automations are pressed within a second, and the app has one answer value: an answer counts only for its own nonce, and the other press ends by its run or by 8 s. — Task 8 `two presses at once`.
5. An automation or a workbench has a long name, an emoji, `<` or `&`, or a blank button label: the key is valid SVG, shows readable text, and the signed label is the same on both sides. — Task 1 `testEverySharedAutomationCase`, Task 4 `names that are hard to draw`.

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 1. Message version 4 and the shared rules | none | Swift Core and `sign.js` | mechanical |
| 2. The app publishes the open workbench | none | Swift app | mechanical |
| 3. The receiver starts an automation | Task 1 | Swift app | hard |
| 4. The new keys and the logo frames | none | Node, drawing | hard |
| 5. The plugin's data | Task 1 | Node, data | hard |
| 6. Workbench, all sessions, picker, bottom row | Tasks 4, 5 | Node, screens | hard |
| 7. The Others key | Task 6 | Node, screens | hard |
| 8. A press on an automation | Task 7 | Node, screens | hard |
| 9. The screensaver and falling asleep | Task 6 | Node, plugin | hard |
| 10. Label, contracts and docs | Tasks 2, 3, 8, 9, 11 | last | mechanical |
| 11. A key opened by "Always Allow" is replaced | none | Swift Core | hard |

`feature/stream-deck-bench-screens` is the umbrella. Tasks 1, 2 and 4 run in parallel; then 3 and 5; then 6; then 7 → 8 beside 9. Each parallel task has its own locked worktree and branch, and the controller merges it into the umbrella locally. Tasks that run at the same time share no file: Task 9 owns `plugin.js`, Tasks 7 and 8 own `screen.js`. What Task 8 needs in `plugin.js` (the fast poll, the answer's read, the log line) is wired in Task 6.

---

### Task 1: Message version 4 and the shared rules

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckAutomationMessage.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckAutomationMessageTests.swift`
- Create: `streamdeck/testdata/automation-keys.json`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckReviewMessage.swift` (`StreamDeckPress`), `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift` (only what the new enum case needs to compile: refused as `unreadable` until Task 3)
- Modify: `streamdeck/testdata/answer-mac.json` (new list `automation_examples`, and `about`), `streamdeck/com.watchtower.deck.sdPlugin/bin/sign.js`, `streamdeck/test/sign.test.js`

**Interfaces:**
- Produces (Swift):
  - `package struct StreamDeckAutomationMessage: Codable, Equatable, Sendable` with `v: Int, key: String, automation: Int64, confirmed: Int, nonce: String, at: Int64, mac: String`; `static func parse(_ raw: String) -> Self?` (nil unless `confirmed` is 0 or 1); `func hasValidMAC(key: Data, label: String, confirmedHash: String) -> Bool`
  - `StreamDeckPress` gains `case automation(StreamDeckAutomationMessage)`; `parse` gives it for `v` 4
  - `extension Automation`: `package var deckLabel: String` (button label, else name, else slug; a value that is empty after `.whitespacesAndNewlines` trimming counts as missing, and the result is the trimmed one) and `package var isDeckStartable: Bool` (`isRunnable`, origin `owner`, trigger not `sync`)
- Produces (Node): `automationMessage({ key, keyID, automation, label, hash, confirmed, nonce, at }) -> string` in `sign.js`
- Produces (shared): `automation_examples` entries `{v, key, automation, label, confirmed_hash, confirmed, nonce, at, mac}`. `automation-keys.json` is `{about, cases}`; a case is `{name, row, expect}`: `row` has columns of `automations`, `expect` is `{startable, form: "none"|"readable"|"unreadable", asks_first, label}`

- [ ] **Step 1:** Add four signed examples: a button label; a Cyrillic name with quotes; a slug only; `confirmed` 1. Compute each MAC with a one-off Python script in the scratchpad that uses neither implementation under test. Write the cases, one per condition: startable by hand, button, schedule, event; `sync`; built-in; disabled; removed; parse error; not confirmed; confirmed text not the approved one; no form, readable form, unreadable form (broken JSON); `confirm` true, false and missing; label from the button, a blank button label, a blank name, a label with spaces at its ends, an emoji with `<&`.
- [ ] **Step 2:** Write the failing tests. Swift: `testEveryAutomationExampleVerifies`, `testAnyChangedAutomationFieldFails` (one row per signed field, label, hash and `confirmed` included), `testAMACOfOneKindFailsForTheOthers` (all four kinds, each way), `testAWrongConfirmedAMissingFieldOrAnOversizedMessageIsRefused` (`confirmed` 2, `"1"`, `true`), `testVersionsOneToThreeStillParse`, `testEverySharedAutomationCase` (inserts each `row` in a test database, fetches it with `AutomationQueries.fetchAutomation`, compares the four expected values with `isDeckStartable`, the row's form and `confirmsFirst` from `QuickRunCatalog`, and `deckLabel`). Node: every example gives exactly its MAC, and the posted JSON has neither the label nor the hash.
- [ ] **Step 3:** Run `make test-swift FILTER='StreamDeck.*MessageTests'` and `make deck-test`. Expected: the new tests fail.
- [ ] **Step 4:** Implement. A test that uses 4 as an unknown version takes 5. Run both again, then `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): signed automation message, version 4`.

---

### Task 2: The app publishes the open workbench

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckWorkbenchPublisher.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckWorkbenchPublisherTests.swift`, `WatchtowerDesktop/Tests/StreamDeckWorkbenchPublishingTests.swift`
- Modify: `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel.swift` (`selectedWorkbenchID`'s `didSet`), `WatchtowerDesktop/Sources/App/AppState.swift` (`initWorkbenches`), `WatchtowerDesktop/Sources/App/AppState+DatabaseLaunch.swift` (`wireOnboardingDatabase`), `WatchtowerDesktop/Sources/App/WatchtowerApp.swift`

**Interfaces:**
- Produces:
  - `package struct StreamDeckWorkbenchPublisher` with `init(defaults: UserDefaults, now: @escaping () -> Date = Date.init)`, `func opened(workbench id: Int64)`, `func databaseOpened(path: String)`; keys as `package static let` beside each other
  - `WorkbenchesViewModel.workbenchOpened: ((Int64) -> Void)?`, called from `didSet` when the new value is not nil and differs from `oldValue`
  - `AppState.streamDeckWorkbench: StreamDeckWorkbenchPublisher?`, nil until the running app sets it, before any database opens. `initWorkbenches` hands it to the view model; `wireOnboardingDatabase` calls `databaseOpened` first, before any view model exists

Set it only in the copy of the app that stays: next to `StreamDeckAnswerReceiver.observe(.live())` if that runs before the database opens, else at the earliest point after the "second copy" check. Say in the report which one and why. If another path also sets `databaseManager`, it calls `databaseOpened` too.

- [ ] **Step 1:** Write the failing tests, each with its own `UserDefaults(suiteName:)`, removed in `tearDown`.

| Test | Pins |
|---|---|
| `testOpeningStoresTheIDAndTheTime` | id 12 at a fixed clock gives `12:<ms>`, a string |
| `testTheSameWorkbenchLaterStoresANewTime` | a second publisher, a later clock |
| `testAnotherDatabaseRemovesTheWorkbench` | another path removes the id and stores the path; the same path keeps it; no stored path yet: the id is removed |
| `testChoosingPublishesOnceAndTheSameValueNothing` | through the view model: one call for a change, none for the same id |
| `testNilAndADeletedWorkbenchKeepTheValue` | closing and `delete` leave the string |
| `testAViewModelWithoutTheClosureWritesNothing` | `initWorkbenches` on a test `AppState` leaves `UserDefaults.standard`'s three keys as they were |
| `testThePluginsCommandReadsTheStoredForm` | `/usr/bin/defaults read <suite> streamDeck.workbenchID` prints exactly the string and a new line |

- [ ] **Step 2:** Run `make test-swift FILTER='StreamDeckWorkbench'`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeckWorkbench|WorkbenchSwitcherTests|WorkbenchSessionSwitchTests|HomeLink|WorkbenchesViewModel|AppBodyObservation'` and `make lint-swift`. Expected: PASS. If the guard over `harness_allow_swift.txt` fails, stop and tell the controller.
- [ ] **Step 5:** Commit: `feat(desktop): publish the open workbench for the Stream Deck`.

---

### Task 3: The receiver starts an automation

**Weight:** hard. **Depends on:** Task 1.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/QuickRunCenter.swift`
- Create: `WatchtowerDesktop/Tests/StreamDeckAutomationTests.swift`
- Modify: `WatchtowerDesktop/Tests/StreamDeckMessage+Signed.swift`, `WatchtowerDesktop/Tests/StreamDeckDeliveryTests.swift` (one new test), `WatchtowerDesktop/Tests/Core/QuickRunCenterTests.swift` (new tests only), the helpers that build the receiver's `Environment` in the three existing receiver suites

**Interfaces:**
- Consumes: `StreamDeckAutomationMessage`, `Automation.deckLabel`, `Automation.isDeckStartable` (Task 1)
- Produces, in `QuickRunCenter`:
  - `Origin.deck`
  - `package struct DeckAutomation: Sendable { let automation: Automation; let row: QuickRunRow; let hasActiveRun: Bool }`
  - `package func deckAutomation(id: Int64) async throws -> DeckAutomation?`: one read of the automation and its active run; nil when the row is gone
  - `package func startFromDeck(_ row: QuickRunRow, opened: () -> Void) async -> Outcome`
- Produces, in the receiver: `Refusal` gains `automationGone, notRunnable, alreadyRunning, needsConfirm, startFailed`; `Environment` gains `quickRun: () -> QuickRunCenter?` (live: `NotificationDelegate.sharedAppState?.quickRunCenter`) and `reply: (String) -> Void` (live: stores `streamDeck.automationReply`)

The order is spec §5, "The receiver", steps 1–7. The checks before the switch, the nonce store and `checkAgain` are shared with the other kinds, not copied. An automation press needs `quickRun()` and not `workbenches()`; the other kinds keep their check.

`startFromDeck`: with another start form open it calls `opened()`, brings that form forward and returns `.cancelled`. For a row with a readable form it calls `opened()` just before it starts. It calls the private `launch`, which the palette, the tray and the keys use too, and turns an error into `.refused` itself. It does not go through `start`, which is only `launch` plus writes of `lastError`: the palette and the "Run?" sheet show that value, and a form can stay open for minutes. `launch` has one write of its own: its `rebuildRows()` stores a failed read of the workbench names. For `Origin.deck` that failure is not stored (`rebuildRows` takes a flag; every other caller stores it as today), and the run still counts as started. So the entry never reads or writes `pendingConfirm`, `pendingOrigin` or `lastError`. The receiver maps `.refused` to `startFailed`. `.cancelled` is no refusal.

The reply: `<nonce>:refused` once for every refusal of a version 4 message whose nonce can be read, also when the switch is off or the signature is wrong. `unreadable` has no reply unless the message parsed. Log: `StreamDeckAnswer: press on automation #N refused: <reason>`, with an SQLite code or an error's type as detail.

- [ ] **Step 1:** Write the failing tests. The CLI is the recording fake of `QuickRunCenterTests`. Every refusal test checks: no CLI call, no new row in `automation_runs`, exactly one reply, and a log line with only the reason and the number.

| Test | Pins |
|---|---|
| `testAuto09_DeckPressOnlyQueues` | the only CLI call is `automations run <id> --json`; the app writes no run |
| `testAgent07_AutomationBadMACStartsNothing` | a wrong key; a changed label, hash, id or `confirmed`; a MAC of another kind |
| `testAgent07_AutomationSwitchOffLockedOldOrRepeatedStartsNothing` | each with its own reason |
| `testAgent07_AutomationUnconfirmedOrDisabledStartsNothing` | not confirmed, disabled, removed, parse error, approved text changed |
| `testAgent07_AutomationAskFirstNeedsTheSecondPress` | `confirmed` 0 is `needsConfirm`; 1 starts it |
| `testARecipeEditedDisabledOrDeletedAfterThePress` | `badMAC`, `notRunnable`, `automationGone` |
| `testABuiltInAndASyncOneAreRefused` | `automationGone`, `notRunnable` |
| `testAnActiveRunStartsNoSecondOne` | queued, running, waiting and a dry run: `alreadyRunning` |
| `testSwitchAgeAndLockAreCheckedAgainAfterTheRead` | off, a new key, too old, locked |
| `testAFormIsAnsweredOpenedBeforeItShows` | order of `opened` and the presenter; its cancel starts nothing and adds no reply |
| `testAnotherOpenFormComesForward` | `opened`, no CLI call |
| `testAnUnreadableFormAndACLIFailureAreRefused` | `startFailed`; a CLI failure inside a form leaves the reply at `opened` |
| `testNoWorkspaceAndAFailedRead` | `notOpenYet`; a dropped table is `readFailed` |
| `testTheMacsRunSheetStays` | `pendingConfirm` and `lastError` are the same before and after a start, a refusal and a failure; an error that the palette sets or clears while the deck's form is open is still so after the form ends |
| `testAFailedReadOfTheNamesAfterADeckStart` | in `QuickRunCenterTests`: the fake CLI drops the workbenches table as it answers; the outcome is `.started`, `lastError` is unchanged; the same start from the palette stores the error |
| `testAMessageWithoutANonceGetsNoReply` | a broken message |

  In `StreamDeckDeliveryTests`: `testAnAutomationFromThePluginsScriptReachesTheApp`, set up as the other three.

- [ ] **Step 2:** Run `make test-swift FILTER='StreamDeckAutomationTests|StreamDeckDeliveryTests|QuickRunCenterTests'`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeck|QuickRun|AutomationRunLauncherTests|KeyLauncherAppStateTests|Auto09'` and `make lint-swift`. Expected: PASS, with every existing `testAgent07_*`, `testProj12_*`, `testProj21_*` and `testAuto09_*` assertion untouched.
- [ ] **Step 5:** Commit: `feat(stream-deck): start an automation through the app's quick run`.

---

### Task 4: The new keys and the logo frames

**Weight:** hard. **Depends on:** none.

**Files:**
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/draw.js`
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/saver.js`, `streamdeck/test/draw.test.js`, `streamdeck/test/saver.test.js`, new snapshots in `streamdeck/testdata/`

**Interfaces:**
- Produces, in `draw.js` (each returns one SVG; `t` is the frame number):
  - `logo()`, `benches(lit)`, `others(count, t, blink)`, `plan(name, level)` with `level` null for no number
  - `bench({ name, live, waits, work }, t)` (`work`: a session there is working, it gives the running light), `all(count)`
  - `auto({ label, where, look }, t)`: `where` is null or the workbench's name; `look` is `ready`, `running`, `waits`, `runAgain`, `sending`, `seeMac`, `done`, `failed`, `notSent`, `off` or `allow`
- Produces, in `saver.js`: `FRAMES = 88`, `frame(n) -> string[32]` (made once per frame number and kept), `STILL = frame(62)`, `BLACK: string`

The drawing code is in `docs/design/mockups/stream-deck-bench-screens/index.html` (`bench`, `others`, `auto`, `saver`, `states` and the logo's path). Port it; do not redraw. The texts for `off` and `allow` are those `state('off')` and `state('allow')` already draw.

- [ ] **Step 1:** Write the failing tests.
  - `every look of an automation`: the eleven looks differ; `runAgain` has `Run?` and `Press again`; `seeMac` has `See Mac`; the label is on the key when `look` is `ready`, `running` or `waits`.
  - `names that are hard to draw`: a name of 80 letters, one long word, an emoji, `<b>&"`, an empty string, for `bench` and `auto`: well-formed XML, no raw `<` or `&` in a text, no line wider than `ROOM`.
  - `Others`: 0 is dark, 1 and 120 are amber; with `blink` the picture changes between frames, without it it does not.
  - `a limit without a number`: `plan('Codex', null)` has the name and no digit.
  - `the loop`: 88 frames of 32 pictures; frame 88 is frame 0; `frame(5)` returns the same array twice; frame 62 has the big logo over three columns.
  - `no text in the animation`: no picture of any frame, of `STILL` or `BLACK` has a `<text` element.
  - Snapshots `bench-keys.svg`, `automation-looks.svg`, `bottom-row.svg`, `saver-20.svg`, `saver-62.svg`: compare with the mockup's PNG files by eye and say so in the report.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `UPDATE_SNAPSHOTS=1 make deck-test` once, look at the new files, then `make deck-test`. Expected: PASS, and no old snapshot changed.
- [ ] **Step 5:** Commit: `feat(stream-deck): keys for workbenches, automations and the logo`.

---

### Task 5: The plugin's data

**Weight:** hard. **Depends on:** Task 1.

**Files:**
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/data.js`, `streamdeck/test/data.test.js`, `streamdeck/test/support.js`
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/automations.js` (queries of automations and runs), `streamdeck/test/automations.test.js`

**Interfaces:**
- Consumes: `automation-keys.json` (Task 1)
- Produces: `snapshot(watch = [], run = exec, requests = [], wantsReply = false)`. The first three parameters and all fields of today stay. New fields:
  - `benches: [{ id, name }]` in the app's order (`name COLLATE NOCASE, id`)
  - `published: string | null | undefined`: the raw string; null when there is no such key; undefined when `defaults` failed
  - `automations: [{ id, bench, where, label, hash, form, asksFirst, runs }] | null`: only startable ones, in the order of the app's quick run; `form` is `none`, `readable` or `unreadable`; `runs` is every active run and the newest five, newest first, each `{ id, status, reason, dry }`; null when this read failed
  - `approvals: [{ key: 'm<run id>', kind: 'run', id, automation, bench, title, at }]`, newest first; `bench` null is personal
  - `automationError: string`, empty when the read worked
  - `appUp: boolean`: the `pgrep` that `notify` uses, once per poll. Only its exit code 1 is false; another error counts as true, because `post` checks again
  - `reply: { nonce, result } | null`: read only when `wantsReply`; null for a broken value, an unknown result, no key or an error
  - every item of `wait` gains `at` (an ask's `created_at`, a waiting agent's `agent_state_at`) and `id` (the ask's or the session's id)
- Produces: `limits(run = exec) -> { claude: number | null, codex: number | null }`; `launch(run = exec) -> Promise<void>` (`/usr/bin/open -b com.watchtower.desktop`)

`week` stays until Task 6 removes its last caller. The session query loses `LIMIT 60`, and the list loses its 16: a session is read when it is live, was active in the last 12 hours, waits for a permission or has an open ask. The host list is known only after the query starts, so read it first and pass the live ids as numbers. An approval's `at` is the `started_at` of the run's newest step with status `waiting`, else the run's own `started_at`.

- [ ] **Step 1:** Write the failing tests, on a `node:sqlite` database built from `internal/db/schema.sql` as `data.test.js` does.
  - `every shared case`: each case of `automation-keys.json` is in the list or not, with its form, `asksFirst` and label.
  - `the order of automations`: hand and button before schedule and event; by name without case or accents, then id; workbenches by name, **Personal** last.
  - `runs of an automation`: each active status, a dry run, more than five ended ones with an old active one, none.
  - `what waits for an approval`: reasons approval, ask, session and app; personal; of a disabled, a built-in and a removed automation; the time from the waiting step, and from the run when there is no step.
  - `sessions beyond the old limits`: 70 sessions, the oldest one live; each of the four reasons alone; none of them: not read.
  - `the published string`: a value with its new line cut, no key (exit code 1), another error.
  - `the app's answer`: own form, no colon, an unknown result, no key; not read without `wantsReply`.
  - `both limits`: both; one provider; stale; missing; no weekly Codex limit; two of 10080 minutes give the highest; a failed call throws; the call is `usage plans --json --provider all`.
  - `the automations read alone fails`: `automations` null, `approvals` empty, `automationError` without SQL, the rest whole.
  - `whether the app runs`: found, exit code 1, another error.
  - `a locked Mac reads only the lock`: one command.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. In `data.test.js` change only the assertions on the session limits.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): read workbenches, automations, runs and both limits`.

---

### Task 6: Workbench, all sessions, picker, bottom row

**Weight:** hard. **Depends on:** Tasks 4, 5.

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/follow.js` (which workbench), `streamdeck/test/follow.test.js`
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/screen.js`, `bin/plugin.js`, `bin/data.js` (`week` goes), `streamdeck/test/screen.test.js`, `streamdeck/test/plugin.test.js`, `streamdeck/test/data.test.js` (`week`), `streamdeck/testdata/main.svg`

**Interfaces:**
- Consumes: Task 4's drawings, Task 5's snapshot
- Produces, in `follow.js`: `class Follow` with `bench: number | null`, `choose(id)`, `update(published, benches) -> boolean` (true when `bench` changed)
- Produces, in `screen.js`:
  - `new Screen(answers, { now })`; `unsettled`: the answerer's until Task 8 joins the launcher's; `view`: `bench`, `sessions` or `picker`; an open ask or request stays its own state, as today
  - `waits(bench) -> items`: the first row of one workbench, `wait` items in today's order and then its approvals; `waits(null)` is the personal approvals. Tasks 7 and this one count from it
  - `enter(bench)`: chooses the workbench on the deck and shows its screen
  - `wants() -> { watch, requests, reply }` for the next poll; `reply` is false until Task 8
  - `limits({ claude, codex })`
  - a key is `{ image, go?, act?, launch? }`; `launch: true` starts the app when `go` finds it not running. `act()` may return a payload to show, as `go`
- `plugin.js`, for this task and for Task 8:
  - calls `data.limits` instead of `data.week`
  - polls every 500 ms while `screen.unsettled`, in `schedule` and after a press, and no longer reads `answers.unsettled`
  - passes `screen.wants()` to `data.snapshot`, `reply` included
  - names a failed post by its id: a number is `ask N`, `'r7'` is `request 7`, `'m7'` is `automation 7`
  - logs `automationError` once until it changes, as `requestError`

The follow table is spec §3; the rows, the picker and the bottom row are spec §4. A view with nothing to show falls back: no workbench gives the picker. The three bands of a screen are built by one function per row, and one `page(items, size, turn)` serves every **More**: it cuts `turn` to the pages there are. The first row's ripple starts only for an item that is new in the workbench on screen; `compare` keeps its old list per workbench, so a switch starts none.

Until Task 8 a press on an automation opens its active run, or does nothing. Until Task 7 key 26 shows its count and a press does nothing. While locked `keys()` stays 32 empty keys.

- [ ] **Step 1:** Write the failing tests.
  - `follow.test.js`, one per row of spec §3's table: start; nothing published; an unknown id; the open one deleted; the Mac opens another; an unchanged string after a deck choice; the same id with a new time after a restart of the app; a string that does not parse; `undefined` keeps the workbench.
  - `the Mac's echo of a choice`: choose A, choose B, A's string arrives, then B's: ends on B. An echo of the workbench on screen leaves all-sessions, an open ask and the row pages as they are.
  - `a switch while an ask is open`: the ask stays; **Back** goes to the new workbench.
  - `the four rows`: 0, 8 and 9 waiting items; 8, 9, 23 and 24 sessions; 8 and 9 automations; an empty row has no text; items of another workbench are on no key.
  - `an approval on the first row`: after the asks, **Waits** and the name, also for a disabled automation; a press is `{type: 'automation_run', automationId: '<id>', runId: '<id>'}`.
  - `all sessions`: opens, turns its page, **Back**; closes on a switch and when fewer than nine are left.
  - `the picker`: 16 and 17 workbenches with their counts; personal approvals first, newest first; the workbench's name or **Personal**; a press goes to the workbench with `{type: 'project', projectId, pane: 'board'}`; **Benches** opens it and returns, and does nothing without a workbench.
  - `a page that is gone`: on page 2 of each paged row, the items fall to one page.
  - `the bottom row`: the same on the three views; absent on an open ask; both limits, one missing, none after a failure; the logo `{}` with `launch`.
  - `a failed read`: **No data** in the middle, the logo and the limits stay and work, the workbench is kept. `only the automations fail`: row 3 empty, one log line.
  - `switching starts no wave`, `a new item starts the ripple from its key`.
  - `plugin.test.js`: the logo without the app calls `launch`; a failed `launch` gives the alert and a log line; a chosen workbench without the app switches the deck and gives the alert; only changed keys are sent; `screen.unsettled` alone makes the poll fast, also after a press; `wants().reply` reaches `snapshot`; a failed post with the id `'m7'` logs `automation 7 not sent: …`.
  - Snapshots `main.svg` (rewritten), `picker.svg`, `all-sessions.svg`: compare with the mockup and say so in the report.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail, and the old ones named in spec §11.
- [ ] **Step 3:** Implement. Rewrite only the tests spec §11 names. "A press does nothing while locked" and "a press between the lock and the next frame does nothing" keep their assertions.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): one workbench on the deck, a picker and a fixed bottom row`.

---

### Task 7: The Others key

**Weight:** hard. **Depends on:** Task 6.

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/others.js`, `streamdeck/test/others.test.js`
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/screen.js`, `streamdeck/test/screen.test.js`

**Interfaces:**
- Consumes: `Screen.waits(bench)`, `Screen.enter(bench)` (Task 6)
- Produces: `class Others({ now })` with `update(all, bench)` (`all` is every waiting item of every workbench and the personal approvals; `bench` is the one on screen, null on the picker), `count`, `blinks`, `next() -> item | null` (marks it opened)

Rules are spec §4, "Others". Newest first by `at`; on a tie an ask, then an agent, then an approval; then the higher id. Opened items are remembered by `key` and forgotten when they stop waiting. "New" for the blink compares with all items of the last read, not with those outside the workbench: a switch makes nothing blink.

- [ ] **Step 1:** Write the failing tests.
  - `counts what the other first rows show`: asks, agents and approvals; not the workbench on screen; everything on the picker; personal ones always.
  - `newest first, and ties`.
  - `repeated presses reach every item`: three workbenches and a personal approval, each press switching the workbench on screen; then again from the newest.
  - `a new item between two presses comes next`.
  - `an item that went away and came back` can be opened again.
  - `it blinks for 30 seconds`: not on the first read, not after a switch, yes for a new item elsewhere, no longer at 30 s.
  - In `screen.test.js`: a press switches the deck, opens the item and goes to its session; an ask without a session goes to the board; an approval opens its run and a personal one keeps the screen; **Back** leads to the new workbench; at zero a press does nothing; without the app the deck still switches.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): one key for everything that waits elsewhere`.

---

### Task 8: A press on an automation

**Weight:** hard. **Depends on:** Task 7 (and Task 1 through Task 5).

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/launch.js`, `streamdeck/test/launch.test.js`
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/screen.js`, `streamdeck/test/screen.test.js`, `streamdeck/test/support.js`

**Interfaces:**
- Consumes: `automationMessage` (Task 1), `automations[].runs` and `reply` (Task 5), `Keys` of `key.js` as it is
- Produces: `class Launcher({ keys, post, now, random })`:
  - `press(automation) -> payload | undefined`: the press table of spec §5; a returned payload is shown on the Mac
  - `cancel()`: forgets a pending second press; `Screen` calls it on any other press, a new view and a lock
  - `update(snapshot)`: runs, answer, key id and `appUp`; `tick()`: ends what is over
  - `look(automation) -> look` of Task 4; `unsettled: boolean`; `wantsReply: boolean`
- `answer.js` does not change. `Screen` makes the launcher from the answerer's `keys`, `post`, `now` and `random`, and joins both into `unsettled` (polls every 500 ms) and `wants().reply`

Row 4 of the table is `appUp` of the last poll, so it needs no wait and comes before the form and **Run? Press again**. If the app quit after that poll, `post` rejects and the key shows **Not sent** then. If the app started after it, the key says **Not sent** for at most one poll too long.

`post` gets the id `'m' + automation id`. `plugin.js` does not change here: Task 6 wired it.

A press remembers its nonce, the time, and the id of the automation's newest run. A pending second press remembers the automation's id, hash and label. **Failed**, **Done** and **Not sent** last 2 s. A run seen running that is in no later list ended unseen: the key is live again.

- [ ] **Step 1:** Write the failing tests.
  - `the press table`: seven tests, one per row, each with the later rows true as well, so the order counts. Row 3: nothing is posted and the key is read. Row 4: **Not sent** in the same frame and nothing is posted, for a plain recipe, one with a form and one that asks first (no **Run?**).
  - `the second press`: in time sends `confirmed` 1; at 5 s it is a first press; another key, a new view, a changed hash, a changed label and a lock each cancel it.
  - `the row moves under the finger`: automation B takes A's key between the presses: B is only asked, A is not sent.
  - `two presses at once`: one answer value with the second nonce; the first ends by its run, and in another case by 8 s.
  - `sending`: more presses post nothing; `opened` gives **See Mac** for 2 s; `refused` gives **Not sent**; an active run wins over `refused`; another nonce counts for nothing; 8 s without anything is **Not sent**, with a form too.
  - `runs`: queued and running show running, whoever started them; waiting shows **Waits**; `succeeded` is **Done**; each of `failed`, `budget_exceeded`, `timed_out`, `cancelled` and `expired` is **Failed**; a run that starts and ends between two polls; a dry run's end shows nothing; runs that ended before the plugin started show nothing.
  - `the app quits after the poll`: `appUp` is true and `post` rejects: **Not sent**, at a first press and at a second one. `post` got the id `'m7'`.
  - `a lock while sending`: the state is gone after the unlock unless a run is active.
  - In `screen.test.js`: a press on the bench and on the picker gives the same message; a press with the switch off goes to `{}`; `unsettled` while sending; an old answer's tests still pass.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS, with `answer.test.js`, `request.test.js` and `key.test.js` untouched.
- [ ] **Step 5:** Commit: `feat(stream-deck): start an automation from its key`.

---

### Task 9: The screensaver and falling asleep

**Weight:** hard. **Depends on:** Task 6 (and Task 4 through it).

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/watch.jxa`, `bin/sleep.js`, `streamdeck/test/sleep.test.js`, `WatchtowerDesktop/Tests/StreamDeckWatchScriptTests.swift`
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/plugin.js`, `streamdeck/test/plugin.test.js`, `.github/workflows/ci.yml` (the `swift` filter gets `bin/watch.jxa` beside `bin/post.jxa`)

**Interfaces:**
- Consumes: `saver.js` (Task 4), `screen.locked` as today
- Produces, in `sleep.js`:
  - `class Sleeper({ now })`: `lock(isLocked)`, `asleep()`, `awake()`, `tick()`, `state` (`awake`, `saver`, `black` or `asleep`), `picture() -> string[32] | null` (null: the screens draw). `state` leaves `asleep` after 240 ticks; the logo stays until the next `lock(…)`
  - `watch({ spawn, onLine, log, now })`: runs `osascript -l JavaScript watch.jxa`, gives whole lines, starts it again at most once a minute; `stop()`
- Produces: `watch.jxa` prints `ready` once all four observers are registered, then `lock`, `unlock`, `sleep` or `wake` and a new line for the four notifications of spec §6; it blocks the sleep notification for 1 second after the line; it ends within 5 seconds when its parent process is gone

`plugin.js`: `picture()` wins over `screen.keys()`. A poll carries a number; one that started before the last `sleep` line is dropped when it ends. While `asleep` no poll starts and nothing but the still logo is drawn. A `lock` or `unlock` line only polls. Limits are read only when the Mac is known to be unlocked, and at once after an unlock. Black starts 30 minutes after the lock was seen.

- [ ] **Step 1:** Write the failing tests. Timers, clock, `spawn` and the socket are fakes.
  - `locked from the first poll`: the animation from frame 0, no text in any sent picture, presses do nothing; the only command is `ioreg`.
  - `the loop and a second lock`: frame 88 is frame 0; a new lock starts at 0.
  - `black after 30 minutes`: not at 29:59; then one send and no more; the unlock gives the workbench back; the next lock animates.
  - `limits`: none while locked, one read at the unlock, old numbers until it ends.
  - `a lock line only polls`: with an unlocked Mac the screen stays. `ready` and an unknown line do nothing; a half line does nothing until it is whole.
  - `sleep`: the still logo goes to all 32 keys, from the workbench, from the animation and from black; a poll that is due does not start; a poll in flight is dropped, with an unlocked answer too.
  - `four ways to wake`: `systemDidWakeUp`, the `wake` line, a press (which does nothing else), 240 ticks. For each: no poll before it, one at once after it, and the logo until the answer.
  - `waking after more than 30 minutes locked` gives black.
  - `the helper`: it ends, starts again after 60 s and not before; a failed `spawn` logs once; `stop()` with the plugin.
  - `StreamDeckWatchScriptTests`, in the Desktop suite because CI runs the deck's Node tests on Linux and this suite on macOS: `testItPrintsALineForANotification` (the script takes the lock notification's name as an optional argument; the test reads `ready` first and only then posts a name of its own, so the notification cannot come before the observer) and `testItEndsWithItsParent`. They wait for the output and for the exit, not for a time; the end of the output before the expected line fails the test at once, with the script's stderr. They kill the process group in the clean-up, also when they fail.
- [ ] **Step 2:** Run `make deck-test` and `make test-swift FILTER=StreamDeckWatchScriptTests`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both again and `make lint-swift`, then `make deck-plugin`, and check that the package has `saver.js`, `sleep.js` and `watch.jxa`. Expected: PASS, and "a press between the lock and the next frame does nothing" unchanged.
- [ ] **Step 5:** Commit: `feat(stream-deck): the logo while the Mac is locked`.

---

### Task 10: Label, contracts and docs

**Weight:** mechanical. **Depends on:** Tasks 2, 3, 8, 9, 11.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift` (`StreamDeckContent.title`), `WatchtowerDesktop/Tests/StreamDeckSectionTests.swift`
- Modify: `docs/inventory/agent-actions.md` (AGENT-07), `docs/inventory/automations.md` (AUTO-09): the texts of spec §10 word for word, and the new guard tests in each entry's list
- Modify: `docs/features/stream-deck.md`, its summary in `docs/features/README.md`, `docs/features/automations.md` (one line: the deck is a fourth way into the quick run)
- Modify: `docs/guide/features/stream-deck.md`, `docs/guide/reference/settings.md`, the guide's contents if the page's title changes; follow `docs/guide/WRITING.md`

- [ ] **Step 1:** Change the title in `StreamDeckSectionTests` to **Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck**. Run `make test-swift FILTER=StreamDeckSectionTests`. Expected: FAIL.
- [ ] **Step 2:** Change `StreamDeckContent.title`. Run it again and `make lint-swift`. Expected: PASS. `grep -rn "allow agents' requests from the Stream Deck" docs WatchtowerDesktop` finds the old label only in dated specs and plans.
- [ ] **Step 3:** Write the documents. The feature note says: the three preferences and who writes them, the follow rule, message version 4, the app's answer, the helper and its limits, and what is still to check on a real deck after the release (full sleep, Elgato's own sleep timer). The guide says what each row does, **Run? Press again**, **See Mac**, **Not sent**, **Others**, and what a locked Mac shows.
- [ ] **Step 4:** Run `go test ./docs/guide` and `scripts/leak-check.sh origin/main..HEAD`. Expected: PASS. Run `git fetch --tags && git tag --contains 819e4f9c78`. Expected: no output. If there is a tag, tell the controller: the owner is asked before the merge (spec §7).
- [ ] **Step 5:** Commit: `docs(stream-deck): one workbench at a time, automations and the screensaver`.

---

### Task 11: A key opened by "Always Allow" is replaced

**Weight:** hard. **Depends on:** none. Spec §10, "A key opened by Always Allow".

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeyStore.swift`, `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift`, `WatchtowerDesktop/Tests/Support/FakeStreamDeckKeychain.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckKeyStoreTests.swift`, `WatchtowerDesktop/Tests/StreamDeckAnswerReceiverTests.swift`, `WatchtowerDesktop/Tests/StreamDeckSectionTests.swift`, `docs/features/stream-deck.md`, `docs/guide/features/stream-deck.md`

**Interfaces:**
- `StreamDeckKeychain` gains `func isOpenToOthers(account: String) throws -> Bool`; no item gives `false`. Never shows a dialog, never returns the secret.
- `StreamDeckKeyError` gains `case replaced`: the key was open and a new one took its place (or the switch went off, when the new one could not be stored).
- `StreamDeckKeyStore.key()`: list first, then the value. Open: `turnOff()`, `turnOn()`, throw `.replaced`. An error of the list: throw it, keep the key.

`LoginKeychain.isOpenToOthers` takes the item with `kSecReturnRef`, then `SecKeychainItemCopyAccess`, `SecAccessCopyACLList`, `SecACLCopyAuthorizations`, `SecACLCopyContents`. Only entries that authorize `ACLAuthorizationDecrypt` or an "any" authorization count. Open: no application list (nil means every program), or more than one application. These calls are deprecated with no replacement for the login keychain: check that the build and `make lint-swift` accept them.

- [ ] **Step 1:** Write the failing tests.

| Test | Pins |
|---|---|
| `testAKeyOpenToOthersIsReplacedAndNotUsed` | `.replaced`, a new id and key, the old item deleted, the value of the old item never read |
| `testTheReplacementThatCannotBeStoredTurnsTheSwitchOff` | `.replaced`, `keyID` nil, one log line |
| `testAListThatCannotBeReadRefusesAndKeepsTheKey` | the status is thrown, the same id |
| `testAKeyOnlyTheAppCanReadIsKept` | the same id and key |
| `testAgent07_AMessageSignedWithAnOpenedKeyIsRefused` (receiver) | a valid message, the key open: no answer saved; the same message again: refused; a message under the new key: saved |
| `testTheAccessRule` | the pure rule over app lists: one, none, two, nil, and nil on an entry for encryption only |
| section test | opening Settings with an open key leaves the switch on with a new key and no error |

- [ ] **Step 2:** Run `make test-swift FILTER='StreamDeckKeyStoreTests|StreamDeckAnswerReceiverTests|StreamDeckSectionTests'`. Expected: FAIL.
- [ ] **Step 3:** Implement. No test touches a real keychain. The Settings caption's last sentence becomes `If you press Always Allow, Watchtower makes a new key and asks again.` Correct the texts about Always Allow in both docs.
- [ ] **Step 4:** Run the same filter, `make lint-swift` and `go test ./docs/guide`. Expected: PASS.
- [ ] **Step 5:** Commit: `fix(desktop): replace a Stream Deck key that Always Allow opened`.

---

## After the last task

The controller, once, on the umbrella:

1. Merge `origin/main`. Then a review of the whole branch with `codex-review` beside it, and fixes.
2. The full gate of `CLAUDE.md` and every CI job by its own command. No phone file changes, so `make mobile-test` is not needed.
3. One PR into main. Merge it when CI is green and the review has converged, and report the link: the owner's standing decision for our own PRs (ask #69). The exception is spec §7: a release tag that contains `819e4f9c78`.

The check on the owner's deck follows the release (ask #3080).
