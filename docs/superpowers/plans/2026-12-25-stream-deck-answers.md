# Answering an Ask from the Stream Deck — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner presses an option of a Quick ask on the Stream Deck, and the answer is saved and delivered as if they had clicked it on the Mac.

**Architecture:** The plugin posts a distributed notification signed with a key from the login keychain. A small receiver in the Desktop checks it and calls the existing `WorkbenchesViewModel.answerQuick`. The plugin learns the result from the database, which it already polls.

**Tech Stack:** Swift (CryptoKit, Security, SwiftUI), Node 24 without dependencies (`node:test`, `node:crypto`), Elgato plugin manifest. No Go code, no migration.

**Spec:** [docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md](../specs/2026-12-25-stream-deck-answers-design.md) (approved, ask #3046). **Mockups:** `docs/design/mockups/stream-deck-answers/`. Targets #3583, #3585.

## Global Constraints

- Keychain service `com.watchtower.deck`, account = the key id (a new UUID), value = 32 random bytes as unpadded base64url text. The HMAC key is the 32 decoded bytes, not the text.
- Defaults key `streamDeck.keyID` in `com.watchtower.desktop`. Absent = the switch is off.
- Notification `com.watchtower.desktop.deck-answer`; object = `{"v":1,"key","ask","project","option","nonce","at","mac"}`; `ask`, `project`, `option`, `at` are JSON integers; `at` is Unix seconds, rounded down.
- MAC: lowercase hex HMAC-SHA256 over the fields, each `<UTF-8 byte length>:<bytes>`, integers in decimal, in this order: `watchtower-deck-answer`, v, key, ask, project, question id, option, option label, nonce, at.
- `option` is the zero-based index in the **stored** order, never the drawn order.
- Limits: the app accepts `at` up to 4 s old and 1 s ahead, remembers a nonce for 30 s, and refuses over 4 KiB. The deck waits 8 s.
- The key never goes to a file, a log or a command's arguments. A log line carries a reason and an ask id, never ask text.
- `NotificationForwarding`, `answerQuick` and every existing guard test stay as they are. If a guard would fail, stop and tell the controller.
- The plugin's look does not change: no icons, no scenery, full titles, large text.
- No test waits on real time: inject the clock. No `sleep` or polling loops in Bash.
- Public repo: neutral samples only, no live data. Never run a repo-built CLI on the live database.
- Swift: `make test-swift FILTER=…` and `make lint-swift` (`lint-diff` does not check Swift). Run only the checks a task names.
- Self-review against `docs/review/review-rules.md` ("Swift / Desktop conventions" for Tasks 1–3) before hand-back.
- Commit messages end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

Cases the spec implies but does not list. Each has a test in the task named.

1. The recommended option is not the first one stored: the deck draws it first, and the press answers **that** option. — Task 2 `testTheOptionIndexIsTheStoredOrder`, Task 5 `recommended option sends its stored index`.
2. A data read fails or is slow while the deck shows `Sending`: the state still ends after 8 s, and a failed read is not shown as `Already closed`. — Task 5 `a failed read is not a closed ask`.
3. The owner presses `Back` during `Sending` and opens another ask: the late result does not close or mark the new one. — Task 5 `a result belongs to its own ask`.
4. The Mac clock is moved back: a nonce is still refused as repeated within its 30 s. — Task 2, a row of `testAgent07_OldOrRepeatedPressWritesNothing` (nonce ages use a monotonic clock).
5. Two switch clicks in a row, or a relaunch right after the first: one key id is stored, and it names an item that exists. — Task 1 `testTurningOnTwiceKeepsOneKey`.

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 0. Gate G1: the Keychain dialog | none | controller, with the owner | mechanical |
| 1. Shared fixture and key store | Task 0 | Swift | hard |
| 2. Receiver | Task 1 | Swift | hard |
| 3. Switch | Task 1 | Swift | mechanical |
| 4. Move the plugin | Task 0 | Node | mechanical |
| 5. Answer from the deck | Tasks 1 (fixture), 4 | Node | hard |
| 6. The real signal, end to end | Tasks 2, 5 | after both lanes are merged | hard |
| 7. Docs and contracts | Tasks 1–6 | after Task 6 | mechanical |

`feature/stream-deck-answers` is the umbrella and holds the Swift lane. The Node lane has its own locked worktree and branch; the controller merges Task 1's fixture into it before Task 5. The lanes share no file except the fixture, which only Task 1 writes. After Task 7: the full gate once, then one PR into main.

---

### Task 0: Gate G1 — does macOS ask, and does Allow work

**Weight:** mechanical. **Depends on:** none. Run by the controller; no product code before it passes.

**Files:**
- Create: `docs/features/stream-deck.md` (only the section "Keychain check")
- The throwaway app lives in the session scratchpad and is not committed.

- [ ] **Step 1:** Build a small command-line app that, with an account name as argument, either adds the item with `SecItemAdd` as Global Constraints say (`add`), reads it with `kSecUseAuthenticationUIFail` (`read`), or deletes it (`delete`). Use service `com.watchtower.deck.g1`, so nothing collides with the real one. Sign it with the Developer ID identity that signs the app. Build a second copy with another version string, signed the same way.
- [ ] **Step 2:** Ask the owner to be at the Mac: one ask with the whole instruction inline, and the exact words of each step (press Deny, then Allow, then Allow).
- [ ] **Step 3:** Run `security find-generic-password -s com.watchtower.deck.g1 -a <id> -w` three times and record the dialog and exit code of each.

| Run | Owner presses | Must be |
|---|---|---|
| 1 | Deny | dialog; non-zero exit; no key printed |
| 2 | Allow | dialog; exit 0; the key |
| 3 | Allow | the dialog **again**; exit 0; the key |

- [ ] **Step 4:** `read` from both copies: the first copy reads without a dialog; record what the second copy (the "app update" case) does. A failure there is not a stop: it is spec §9 "The app's own Keychain read fails". If it fails, tell the owner before Task 1, because every app update would then need the switch turned off and on.
- [ ] **Step 5:** Kill any `security` process left from this check by its process id, and delete the item. Write the results and the macOS version into the note. Commit: `docs(stream-deck): Keychain check for the deck key`.

**Stop rule:** no dialog in run 1 or 3, or no key in run 2 → stop and return to the owner. Do not fall back to a file.

---

### Task 1: Shared fixture and key store

**Weight:** hard. **Depends on:** Task 0.

**Files:**
- Create: `streamdeck/testdata/answer-mac.json`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckMessage.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeyStore.swift`
- Test: `WatchtowerDesktop/Tests/Core/StreamDeckMessageTests.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckKeyStoreTests.swift`
- Modify: `.github/workflows/ci.yml` (the gate's `swift` paths gain `streamdeck/testdata/**`)

**Interfaces — produces:**

```swift
package struct StreamDeckMessage: Codable, Equatable, Sendable {
    package let v: Int, key: String, ask: Int64, project: Int64, option: Int, nonce: String, at: Int64, mac: String
    package static let maxBytes = 4096
    package static func parse(_ raw: String) -> StreamDeckMessage?          // nil: too big or not this shape
    package func hasValidMAC(key: Data, questionID: String, label: String) -> Bool   // constant time
}
package protocol StreamDeckKeychain: Sendable {
    func add(_ value: Data, account: String) throws
    func read(account: String) throws -> Data?      // never shows a dialog
    func delete(account: String) throws
}
package struct LoginKeychain: StreamDeckKeychain    // login keychain, service com.watchtower.deck
@MainActor package final class StreamDeckKeyStore {
    package static let defaultsKey = "streamDeck.keyID"
    package init(defaults: UserDefaults, keychain: any StreamDeckKeychain, log: @escaping (String) -> Void)
    package var keyID: String? { get }              // nil = off
    package func turnOn() throws                    // no-op when already on
    package func turnOff()
    package func key() throws -> Data?              // 32 decoded bytes; nil when off
}
```

`LoginKeychain` does not reuse `SecItemKeychainBackend`: that one always asks for the data protection keychain and updates in place, and the spec forbids both. It has a pure `addAttributes(_:account:) -> [String: Any]`, so the attributes can be tested.

- [ ] **Step 1: Write the fixture.** `notification`: `com.watchtower.desktop.deck-answer`. `limits`: `{"app_max_age_s": 4, "app_max_ahead_s": 1, "deck_wait_s": 8}`. `key` = bytes 0…31 as base64url. `examples`: these two, and one more with an empty question id and an emoji in the label, whose MAC is computed with Python's `hmac`, not with either implementation:

| ask | project | question id | option | label | mac |
|---|---|---|---|---|---|
| 7 | 3 | `q1` | 0 | `Yes` | `3bc3e7b88f23c4418b786bf7171225756bd0ae5580d7eaba9b407fad2ebde3d7` |
| 8 | 3 | `q:2` | 2 | `Да: в базе — 5:x` | `fb0994793721479796bafe5ba3748b6eea5893728972594cf685f9d0426354b5` |

Both: v 1, key id `11111111-1111-4111-8111-111111111111`, nonce `00000000-0000-4000-8000-000000000001`, at 1700000000.

- [ ] **Step 2: Write the failing tests.**

| Test | Asserts |
|---|---|
| `testEveryFixtureExampleVerifies` | `hasValidMAC` is true for each example |
| `testAnyChangedFieldFailsTheMAC` | one row per field, question id and label included: false |
| `testParseRefuses` | 4097 bytes, not JSON, a missing field, a string `ask`: nil |
| `testTheItemGoesToTheLoginKeychainWithNoWiderAccess` | attributes hold the service, account and value, and hold none of `kSecUseDataProtectionKeychain`, `kSecAttrAccess`, `kSecAttrAccessControl`, `kSecAttrSynchronizable` |
| `testTheKeyIDIsSavedOnlyAfterTheAdd` | the fake's `add` throws: `turnOn` throws, `keyID` is nil |
| `testTurningOffRefusesEvenWhenTheDeleteFails` | the fake sees `keyID` already nil inside `delete`, which throws: `turnOff` returns, `key()` is nil, one log line |
| `testOffAndOnMakesANewKeyAndANewID` | both differ |
| `testTurningOnTwiceKeepsOneKey` | one `add`; a second store over the same defaults and keychain reads the same key |
| `testAFailedOrMissingReadIsReported` | keychain throws, returns nil, or returns text that is not 32 bytes: `key()` throws |

- [ ] **Step 3:** Run `make test-swift FILTER='StreamDeckMessageTests|StreamDeckKeyStoreTests'`. Expected: does not compile, the types are missing.
- [ ] **Step 4:** Implement both files. `key()` reads the keychain on each call; nothing caches the key.
- [ ] **Step 5:** Same command: PASS. `make lint-swift`: clean.
- [ ] **Step 6:** Commit: `feat(desktop): Stream Deck answer message and its Keychain key`.

---

### Task 2: The receiver

**Weight:** hard. **Depends on:** Task 1.

**Files:**
- Create: `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift`
- Modify: `WatchtowerDesktop/Sources/App/WatchtowerApp.swift` (one statement after `NotificationForwarding.observe { … }`, in the survivor branch only)
- Modify: `WatchtowerDesktop/Sources/ViewModels/OwnerAsksViewModel.swift` (one read-only function, beside `linkedAsk`)
- Test: `WatchtowerDesktop/Tests/StreamDeckAnswerReceiverTests.swift`

**Interfaces:**
- Consumes: Task 1's types; `OwnerAskQuickRow(ask:)`, `row.answer(picking:)`, `WorkbenchesViewModel.answerQuick(_:with:)`, `OwnerPresenceCenter.sessionScreenIsLocked()`, `NotificationDelegate.sharedAppState?.workbenchesViewModel`.
- Produces:

```swift
// OwnerAsksViewModel: always from the database, never from the open list
func storedAsk(askID: Int64, projectID: Int64) async throws -> OwnerAsk?

@MainActor final class StreamDeckAnswerReceiver {
    static let notificationName = Notification.Name("com.watchtower.desktop.deck-answer")
    static let maxAge: TimeInterval = 4, maxAhead: TimeInterval = 1, nonceMemory: Duration = .seconds(30)
    enum Refusal: String { case off, unreadable, otherKey, old, repeated, locked, notOpenYet, askClosed, notQuick, badOption, keyUnreadable, badMAC, readFailed }
    struct Environment { var now: () -> Date; var uptime: () -> Duration; var isLocked: () -> Bool
                         var workbenches: () -> WorkbenchesViewModel?; var log: (String) -> Void }
    init(keys: StreamDeckKeyStore, environment: Environment)
    @discardableResult func receive(_ raw: String) async -> Refusal?       // nil = handed to answerQuick
    // The app passes no name; a test passes its own, so it never reaches a running Watchtower.
    @discardableResult static func observe(_ receiver: StreamDeckAnswerReceiver, name: Notification.Name = notificationName) -> any NSObjectProtocol
}
```

The order of checks is spec §5, 1 to 7. The label comes from `ask.payload.questions[0].options[option]`, not from `row.choices`, which is reordered. The nonce is remembered only after a valid MAC, and before `answerQuick` is awaited, so a second copy that arrives during the write is refused.

- [ ] **Step 1: Write the failing tests.** Set up as `OwnerAsksViewModelTests` does (real `DatabasePool`, `makeVM`, `makeQuick`), with a fake keychain and a test clock. A helper signs a press with overrides. Every refusal test asserts the refusal, that the ask row is unchanged, that nothing was typed, and that the one log line has the ask id (when the message parsed) and no question or label text.

| Test | Cases |
|---|---|
| `testAgent07_SwitchOffWritesNothing` | never on; turned off after the press was signed; off and on, press signed with the old key |
| `testAgent07_BadMACWritesNothing` | another key; the option, ask or project changed after signing; signed with another label or question id |
| `testAgent07_LockedScreenWritesNothing` | locked |
| `testAgent07_OldOrRepeatedPressWritesNothing` | 5 s old; 2 s ahead; the clock passes 4 s during the ask read; the same message twice; the same message after the wall clock moved back |
| `testAgent07_FullAskWritesNothing` | a Full question, a multi question, a review, a check, a permission ask, a Quick ask without options |
| `testUnreadableMessagesWriteNothing` | v 2, garbage, 4097 bytes, option −1 and option = count |
| `testNoWorkspaceYetWritesNothing` | `workbenches` returns nil |
| `testAnUnreadableKeyWritesNothing` | the keychain read throws |
| `testAnAskClosedFirstKeepsItsAnswer` | the ask answered by another writer before the press: that answer stays |
| `testTheOptionIndexIsTheStoredOrder` | options No, Yes (recommended); option 1 stores `Yes` |
| `testProj12_DeckPressStoresTheCardsAnswerAndDelivery` | two equal asks, one answered by `answerQuick` with the card's row and one by a press: same answer JSON, status and delivery, same typed bytes apart from the ask's number |
| `testTwoPressesWriteOnce` | two valid presses with different nonces, started together: one stored answer |
| `testLimitsAndNameMatchTheSharedFixture` | `maxAge`, `maxAhead` and `notificationName` equal the fixture's |
| `testOnlyTheSurvivingInstanceObserves` | in the text of `WatchtowerApp.swift` (read as `AppBodyObservationTests` reads it), `StreamDeckAnswerReceiver.observe(` occurs once, after the duplicate branch's `return` |

- [ ] **Step 2:** Run `make test-swift FILTER=StreamDeckAnswerReceiverTests`. Expected: does not compile, the type is missing.
- [ ] **Step 3:** Implement the receiver and `storedAsk` (`OwnerAskQueries.visibleAsk`, throwing). Add the `observe` statement.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeckAnswerReceiverTests|OwnerAsksViewModelTests|NotificationForwardingTests|NotificationRouteTests|AppBodyObservationTests|RunAutomationShortcutTests|RecordingIndicatorViewTests|AppSpawnsCarryNoAgentMarkersTests'`: PASS. `make lint-swift`: clean.
- [ ] **Step 5:** Commit: `feat(desktop): answer a Quick ask from a signed Stream Deck press`.

---

### Task 3: The switch

**Weight:** mechanical. **Depends on:** Task 1.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift`
- Modify: `WatchtowerDesktop/Sources/Views/Settings/GeneralSettings.swift` (one line below `AutomationLeaderKeySection()`)
- Test: `WatchtowerDesktop/Tests/StreamDeckSectionTests.swift`; `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+KeyLauncher.swift` gains the section's shot

**Interfaces:**
- Consumes: `StreamDeckKeyStore`.
- Produces: `@MainActor @Observable final class StreamDeckSwitch` with `init(keys:pluginFolder:fileExists:)`, `isShown: Bool`, `isOn: Bool`, `error: String?`, `func refresh()`, `func set(_ on: Bool)`; the view `StreamDeckSection` (the pattern of `AutomationLeaderKeySection`: a section and a pure `StreamDeckContent(isOn:error:onChange:)`).

Exact copy: section `Stream Deck`; toggle `Answer asks from the Stream Deck`; caption `macOS asks once after each start of the Stream Deck software. Press Allow, not Always Allow. If you pressed Always Allow, turn this off and on again.`; write failure `Could not save the key in the Keychain: <reason>`; read failure `Could not read the key from the Keychain. Turn this off and on again.`

- [ ] **Step 1: Write the failing tests.**

| Test | Asserts |
|---|---|
| `testHiddenWithoutThePluginUnlessOn` | the four combinations of folder and switch |
| `testAFailedKeychainWriteLeavesItOff` | `isOn` false, `error` is the write text |
| `testAFailedReadSaysToTurnItOffAndOn` | on, keychain read throws, `refresh()`: `isOn` true, `error` is the read text; off and on clears it |

- [ ] **Step 2:** Run `make test-swift FILTER=StreamDeckSectionTests`. Expected: does not compile.
- [ ] **Step 3:** Implement. `refresh()` runs when the section appears. The folder is the one in spec §7.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeckSectionTests|AppStateTests'`: PASS. `make lint-swift`: clean.
- [ ] **Step 5:** `make desktop-shots DESKTOP_SHOTS=<scratchpad>/shots`; compare the section, light and dark, with `settings.png`. Report differences; do not change the copy.
- [ ] **Step 6:** Commit: `feat(desktop): Settings switch for answering from the Stream Deck`.

---

### Task 4: Move the plugin into the repository

**Weight:** mechanical. **Depends on:** Task 0. The look and behaviour of the installed concept stay the same.

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/` from the spike (path in the brief): `manifest.json`, `bin/{plugin,data,screen,draw}.js`, `bin/widths.json`, `img/`; `streamdeck/build.py`; `streamdeck/widths.js`
- Create: `streamdeck/package.json` (`{"private": true, "engines": {"node": ">=24"}}`, no dependencies), `streamdeck/test/screen.test.js`, `streamdeck/test/data.test.js`, `streamdeck/testdata/*.svg`
- Modify: `Makefile` (`deck-plugin`, `deck-test`, `.PHONY`), `.gitignore`, `.github/workflows/ci.yml`

- [ ] **Step 1:** Copy the files. The manifest's name becomes `Watchtower Deck`; its UUID stays. `build.py` stays the one writer of `img/`, the profile and the installable file; the profile and `build/Watchtower.streamDeckPlugin` are build output and are gitignored. It ships only the plugin folder, no tests.
- [ ] **Step 2:** Write the tests. `screen.test.js`: the main screen and today's ask screen for a fixed neutral snapshot (the sample texts of `boards.png`) equal the committed SVG files; a locked Mac draws 32 empty keys; a failed read draws `No data`. `data.test.js`: `state()` for each state the deck draws, and `show()` passes the payload as an argument to a fake runner. Export what the tests need; `data.js` takes its runner as a parameter with today's as the default.
- [ ] **Step 3:** `make deck-test` runs `node --test streamdeck/test/*.test.js`: PASS. `make deck-plugin` writes the file; `unzip -l` lists the manifest, `bin`, `img` and the profile.
- [ ] **Step 4:** CI: a job `Deck Plugin` on `ubuntu-24.04`, `needs: gate`, run when the gate's run output is true and its new `deck` paths match (`streamdeck/**`, `Makefile`, `.github/workflows/ci.yml`): checkout, `actions/setup-node@v4` with Node 24, `make deck-test`. Wire the `deck` output the way `guide` is wired.
- [ ] **Step 5:** Run `make test-scripts` (it checks the workflow scripts) and `bash scripts/leak-check.sh origin/main..HEAD` after the commit: clean. Commit: `feat(streamdeck): the Stream Deck plugin joins the repository`.

---

### Task 5: Answer from the deck

**Weight:** hard. **Depends on:** Task 1 (fixture), Task 4.

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/{sign,key,answer}.js`, `bin/post.jxa` (today's `JXA` string moved out of `data.js` to a file, so Task 6 can run the same script)
- Modify: `bin/{data,screen,draw,plugin}.js`, `manifest.json` (version `0.2.0.0`)
- Test: `streamdeck/test/{sign,key,answer}.test.js`, `streamdeck/test/screen.test.js`, new SVG files in `streamdeck/testdata/`

**Interfaces — produces:**

```js
// sign.js
message({ key, keyID, ask, project, questionID, option, label, nonce, at }) // -> the JSON string to post
// key.js — one read at a time; run and spawn are injected
class KeyReader { current(keyID); read(keyID); stop(); get busy() }  // current: Buffer or null; read: Promise<boolean>
// answer.js — the state machine; no timers of its own, tick() is called by plugin.js's 250 ms frame
class Answerer { constructor({ keys, post, now, random }); press(ask, option); update(snapshot); tick(); state(askID) }
// state: null | { name: 'allow'|'sending'|'sent'|'closed'|'failed', option }
```

`data.snapshot(watch)` adds: `keyID` (null when off, from `defaults read`); per ask `project`, `questionID`, `quick` (level `quick`, kind `question`, one non-multi question with options), and options as `{ label, description, recommended, index }`; and `watched`, the status and answer of the ask ids in `watch`, read with `OwnerAskAnswer`'s stored shape (`answers[].labels`). An ask is answered when its status is `answered` or `delivered`; `withdrawn` covers superseded too.

Rules the tests pin:
- A press reads the key first if it is not in memory: `allow`, nothing sent. While a read runs, a press in any ask is `allow`, starts no second read and sends nothing.
- A changed `keyID` drops the key in memory. A read that ends after the key id changed is dropped too.
- `sending` blocks every press in that ask. While one runs, `plugin.js` polls every 500 ms instead of 2 s. An ask that is `sending`, `sent` or `closed` stays on screen after it leaves the open list, so `Screen.update` does not close it.
- `Back` and `On Mac` always work.
- `security` runs through `spawn` with the arguments of spec §3; `stop()` ends it on `ws.onclose`, `SIGTERM` and `exit`.
- The message is posted the way `show()` posts today: `osascript -l JavaScript bin/post.jxa <json> <notification name>`, after the check that the app runs. An app that is not running: `failed` at once (spec §9).
- `draw.js` gains `state(name)` and `dimmed(option)`; colours as in `states.png`.

- [ ] **Step 1: Write the failing tests** (fake clock, fake runner).

| File | Tests |
|---|---|
| `sign.test.js` | `every fixture example has the fixture's mac`; `the message holds no label and no question id`; `the notification name is the fixture's` |
| `key.test.js` | `Deny is false and keeps no key`; `Allow keeps the decoded key`; `text that is not 32 bytes is refused`; `two reads start one process`; `stop ends the process`; `the key is never in arguments or logs` |
| `answer.test.js` | `the first press asks and is not sent`; `a press in a second ask during the read starts nothing and sends nothing`; `Allow or Deny makes options live in every ask`; `sent after the answer has this label, then home after 2 s`; `closed for another label, withdrawn and superseded`; `failed at 8 s, live again 2 s later`; `a press during sending does nothing`; `recommended option sends its stored index`; `a failed read is not a closed ask`; `a result belongs to its own ask`; `a new key id asks again`; `the app is not running: failed at once`; `8 s is at least twice the app's limit` (both from the fixture) |
| `screen.test.js` | fixed SVG of: the ask screen of `boards.png` with 2 and 3 options; each row of `states.png`; `Turn on in Settings`; `Open on Mac` for a Full ask and for a Quick ask without options; a long question ending in `…`; a recommended option without a description showing `Best pick.` alone |

- [ ] **Step 2:** `make deck-test`. Expected: the new tests fail, the modules are missing.
- [ ] **Step 3:** Implement. Layout from spec §6: the question on keys 0–7; option rows start at keys 8, 16 and 24, the description on the six keys beside each; `Back` 23, `On Mac` 31.
- [ ] **Step 4:** `make deck-test`: PASS. Render the new SVG files to one image and compare with `boards.png` and `states.png`.
- [ ] **Step 5:** Commit: `feat(streamdeck): answer a Quick ask from the deck`.

---

### Task 6: The real signal, end to end

**Weight:** hard. **Depends on:** Tasks 2, 5, merged into one tree. The other tests call `receive` or use a fake runner; this one proves that a post from the plugin's own script reaches the receiver and writes the answer.

**Files:**
- Test: `WatchtowerDesktop/Tests/StreamDeckDeliveryTests.swift`
- Modify: `.github/workflows/ci.yml` (the gate's `swift` paths gain `streamdeck/com.watchtower.deck.sdPlugin/bin/post.jxa`)

- [ ] **Step 1:** Write `testAPostFromThePluginsScriptWritesTheAnswer`: a seeded Quick ask whose option label is not ASCII; a receiver registered with `observe(_:name:)` under a name unique to the test; a signed message posted by `/usr/bin/osascript -l JavaScript <repo>/streamdeck/…/bin/post.jxa <json> <name>`. It asserts exit 0 and the stored answer. The test waits for the receiver's result through an expectation that the environment fulfils, not by polling or a delay. In CI the test is skipped (`XCTSkipIf` on the `CI` environment variable, with that reason in the message): a hosted runner may have no login session that carries distributed notifications, and the result there would say nothing about the owner's Mac. The gate on this Mac runs it before the PR and must show it passed, not skipped. CI still pins the name and the `observe` call (Tasks 2 and 5). `tearDown` removes the observer and ends the `osascript` process group if it still runs.
- [ ] **Step 2:** Run `make test-swift FILTER=StreamDeckDeliveryTests`: PASS. This test was never red, so break it once: change the name passed to `observe`, see it fail, restore it.
- [ ] **Step 3:** `make lint-swift`: clean. Commit: `test(desktop): a press posted by the plugin's script reaches the receiver`.

---

### Task 7: Docs and contracts

**Weight:** mechanical. **Depends on:** Tasks 1–6.

**Files:**
- Modify: `docs/inventory/agent-actions.md` (AGENT-07 text, Test guards, Changelog), `docs/inventory/workbench.md` (PROJ-12 the same)
- Modify: `docs/features/stream-deck.md` (complete the note), `docs/features/README.md`, `CLAUDE.md` (one line in Feature Notes; `make deck-test` and `make deck-plugin` in Build & Test)
- Create: `docs/guide/features/stream-deck.md`; modify `docs/guide/README.md`, `docs/guide/reference/settings.md`
- Regenerate: the chat prompt golden in `internal/chat`, which holds the guide's page list (`docs/guide/WRITING.md`)

- [ ] **Step 1:** Copy both amendments and guard names from spec §10 word for word. The changelog entries name ask #3046.
- [ ] **Step 2:** Feature note: the message, the key's life, the order of checks, the deck's states, the v1 limits of spec §1, and that the plugin is installed by hand.
- [ ] **Step 3:** Guide page, following `docs/guide/WRITING.md`: install the plugin first, then where the switch appears; Allow, not Always Allow, and the remedy; which asks the deck answers; what each state means.
- [ ] **Step 4:** Run `go test -trimpath ./internal/chat -run TestBuildSystemPrompt_Golden -update`; the diff must be the new page's line only. Then `go test -trimpath ./docs/guide ./internal/kb ./internal/chat ./internal/learn ./internal/connectplay ./internal/inventory`: PASS. Leak check: clean.
- [ ] **Step 5:** Commit: `docs(stream-deck): contracts, feature note and guide page`.

---

## After the tasks

1. Whole-branch review by Claude and `codex-review` together; fixes.
2. The full gate once: `make test`, `make test-swift`, `make lint-all`, `make deck-test`, and the other CI jobs that run locally.
3. PR into main; merge after the review converges and CI is green.
4. `make deck-plugin`, and tell the owner how to install the file. After the first app build with the receiver, check the owner's first real press by its result: the ask's stored answer is the pressed option, and the deck showed `Sent`. The log is for a refusal only; a success writes no line there. Record the result in the feature note. The plugin's version is new, so the Stream Deck software replaces the concept. Answering works once the owner runs an app build that has the receiver; before that the deck shows `Turn on in Settings`.

## Spec coverage

| Spec | Task |
|---|---|
| §3 key; gate G1 | 1; 0 |
| §4 message | 1, 5, 6 |
| §5 receiver, §8 writers and races | 2, 6 |
| §6 deck | 4, 5 |
| §7 switch | 3 |
| §9 failures | app rows: 1, 2, 3; plugin rows: 5. A quit after the write, a stopped session and a held line are today's `answerQuick` paths, pinned by the PROJ-12 test in 2 |
| §10 amendments and guards | 2, 7 |
| §11 existing guards | 2 step 4, 3 step 4 |
