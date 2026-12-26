# Allowing or Denying an Agent's Request from the Stream Deck — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner presses a waiting agent on the Stream Deck, reads the whole request and presses **Allow** or **Deny**, with the same result as the Mac's Workchat card.

**Architecture:** The plugin posts a third kind of signed message (`v: 3`) on the existing notification. `StreamDeckAnswerReceiver` checks it and calls `SessionControl.answerPermission`, the card's own function. The plugin reads `permission_requests` in a query of its own to show the request and what became of the press.

**Tech Stack:** Swift (CryptoKit, GRDB), Node 24 without dependencies (`node:test`, `node:crypto`; `node:sqlite` in tests only). No Go code, no migration.

**Spec:** [docs/superpowers/specs/2026-12-26-stream-deck-permissions-design.md](../specs/2026-12-26-stream-deck-permissions-design.md) (approved, ask #3126). **Mockups:** `docs/design/mockups/stream-deck-permissions/`. Targets #3583, #3588.

The spec's task 3 is split here into Task 3 (how a request is drawn, and when **Allow** is offered) and Task 4 (reading, states and the screen), because each can be reviewed alone. The spec's task 4 is Task 5.

One rule here is not in the spec: a request with no visible text gets no **Allow** (Review Focus 2). It only removes a key; the Mac's card does not change.

## Global Constraints

- Notification name, key, key id, switch storage and the 4096-byte limit do not change. Versions 1 and 2 do not change.
- Version 3 is `{"v":3,"key","request","session","behavior":"allow"|"deny","nonce","at","mac"}`. MAC: lowercase hex HMAC-SHA256 over the fields, each `<UTF-8 byte length>:<bytes>`, integers in decimal, in this order: `watchtower-deck-permission`, v, key, request, session, tool name, summary, behavior, nonce, at. Tool name and summary are the stored values, untrimmed, and are never sent.
- A press is accepted up to 4 s old and 1 s ahead. The deck waits 8 s and shows a result for 2 s.
- A refusal writes nothing. A log line, on either side, carries the reason and the request's number only: no tool name, text, key or MAC.
- An **Allow** is for one request. Nothing in this work makes a rule or changes `PermissionAllowBlock`, `SessionControl.answerPermission`, `WorkchatModel` or any Go file.
- The plugin writes nothing to the database. No icons, no scenery.
- User-facing texts are copied from spec §1, §5 and §6 word for word.
- No existing guard test is relaxed or renamed; if one would fail, stop and tell the controller.
- No test waits on real time: inject the clock. No `sleep` or polling loops in Bash.
- Public repo: neutral samples only, no live data. Never run a repo-built CLI on the live database.
- Swift: `make test-swift FILTER=…` and `make lint-swift` (`lint-diff` does not check Swift). Run only the checks a task names.
- Self-review against `docs/review/review-rules.md` ("Swift / Desktop conventions" for Tasks 1 and 2) before hand-back.
- Commit messages end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

Cases the spec implies but does not list. Each has a test in the task named.

1. The owner's finger is on **Allow** when the request is replaced by a newer one: the press never goes to the new request. — Task 4 `a newer request does not take the key`.
2. The summary is empty or has only spaces: the owner cannot see what they allow, so the deck draws an empty text and offers **Deny** and **Open on Mac**, with `Read it on your Mac.` — Task 3 `an empty request has no Allow`.
3. The summary has `\r`, or letters that look alone but are two characters (a letter with a combining accent): no measured width, so no **Allow**. — Task 3 `characters without a width`.
4. Two sessions wait at once, and each has its own request: a press answers the one on the screen. — Task 4 `two agents wait`; Task 2 `testARequestOfAnotherSessionIsClosed`.
5. The Workchat card is open and its own **Allow** runs at the same time as the deck's press: one decision is stored and the card shows no error that stays. — Task 2 `testDeckAndCardTogetherWriteOnce`.

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 1. Message version 3 | none | Swift and `sign.js` | mechanical |
| 2. The receiver answers a request | Task 1 | Swift | hard |
| 3. The request on the keys, and the Allow rule | none | Node | hard |
| 4. Reading, states and the screen | Tasks 1, 3 | Node | hard |
| 5. Label, contracts and docs | Tasks 2, 4 | after both lanes | mechanical |

`feature/stream-deck-agent-permissions` is the umbrella. Tasks 1 and 3 run in parallel, then Tasks 2 and 4. Each parallel task has its own locked worktree and branch, which the controller merges into the umbrella locally. The lanes share no file: `streamdeck/testdata/answer-mac.json`, `sign.js` and `sign.test.js` are written in Task 1 only.

---

### Task 1: Message version 3

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckPermissionMessage.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckPermissionMessageTests.swift`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckReviewMessage.swift` (`StreamDeckPress`), `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift` (only what the new enum case needs to compile: a permission press is refused as `unreadable` until Task 2)
- Modify: `streamdeck/testdata/answer-mac.json` (new list `permission_examples`, and `about`), `streamdeck/com.watchtower.deck.sdPlugin/bin/sign.js`, `streamdeck/test/sign.test.js`

**Interfaces:**
- Produces (Swift):
  - `package struct StreamDeckPermissionMessage: Codable, Equatable, Sendable` with `v: Int, key: String, request: Int64, session: Int64, behavior: Behavior, nonce: String, at: Int64, mac: String`; `package enum Behavior: String, Codable, Sendable { case allow, deny }`; `static func parse(_ raw: String) -> Self?`; `func hasValidMAC(key: Data, toolName: String, summary: String) -> Bool`
  - `StreamDeckPress` gains `case permission(StreamDeckPermissionMessage)`; `parse` gives it for `v` 3
- Produces (Node): `permissionMessage({ key, keyID, request, session, toolName, summary, behavior, nonce, at }) -> string`, exported beside `reviewMessage`
- Produces (shared): each `permission_examples` entry is `{v, key, request, session, tool_name, summary, behavior, nonce, at, mac}`

- [ ] **Step 1:** Add four examples: `allow` of a one-line Bash command; `deny` of a command of several lines with runs of spaces and a tab; `allow` of a Cyrillic summary with quotes; `deny` with an empty summary. Compute each MAC with a one-off Python script in the scratchpad that uses neither implementation under test.
- [ ] **Step 2:** Write the failing tests. Swift: `testEveryPermissionExampleVerifies`, `testAnyChangedPermissionFieldFails` (one row per signed field, tool name and summary included), `testAMACOfOneKindFailsForTheOthers` (all three kinds, each way), `testAnUnknownBehaviorIsRefused`, `testAMissingFieldOrAnOversizedMessageIsRefused`, `testVersionsOneAndTwoStillParse`. Node: every example gives exactly its MAC, and the posted JSON holds neither the tool name nor the summary.
- [ ] **Step 3:** Run `make test-swift FILTER='StreamDeckPermissionMessageTests|StreamDeckReviewMessageTests|StreamDeckMessageTests'` and `make deck-test`. Expected: the new tests fail.
- [ ] **Step 4:** Implement. Run both again, then `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): signed permission message, version 3`.

---

### Task 2: The receiver answers a request

**Weight:** hard. **Depends on:** Task 1.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift`, `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+Panel.swift`
- Create: `WatchtowerDesktop/Tests/StreamDeckPermissionTests.swift`
- Modify: `WatchtowerDesktop/Tests/StreamDeckMessage+Signed.swift` (signing helper for version 3), `WatchtowerDesktop/Tests/StreamDeckDeliveryTests.swift` (one new test)

**Interfaces:**
- Consumes: `StreamDeckPermissionMessage`, `StreamDeckPress.permission` (Task 1); `SessionControl.pendingPermission(_:)` and `answerPermission(requestID:sessionID:allow:decidedBy:)` as they are
- Produces:
  - `Refusal` gains `requestClosed, allowBlocked, notRunning, writeFailed`
  - `WorkbenchesViewModel.refreshOpenPermissionCard(sessionID: Int64) async`: calls `refreshPermission()` on `workchatModels[sessionID]` if there is one; never makes a model

The order is spec §4, steps 1–12. The checks before the reads, the nonce store and the second age and lock check are shared by all three kinds, not copied: `Envelope` holds only `key`, `nonce` and `at` for all, and the ask's id and project move to the two kinds that have an ask. The second check also compares `keys.keyID` with the message's key id, as `approve` does. A refusal of a permission press logs `StreamDeckAnswer: press on request #N refused: <reason>`; the lines for asks do not change. `answerPermission` results map as spec §4 says; its thrown error is `writeFailed`, with the SQLite code or the error's type as detail. The card is refreshed after every call of `answerPermission`, refused ones included.

- [ ] **Step 1:** Write the failing tests. Every refusal test compares the whole `permission_requests` row before and after, and checks that the log line has only the reason and the number.

| Test | Pins |
|---|---|
| `testProj21_DeckPressStoresTheCardsDecision` | allow and deny: the row equals what `WorkchatModel.answer(allow:)` stores for the same request at the same clock |
| `testAgent07_PermissionBadMACWritesNothing` | a wrong key; a changed tool name, summary, session or behavior; a MAC of another kind |
| `testAgent07_PermissionSwitchOffLockedOldOrRepeatedWritesNothing` | each with its own reason |
| `testAgent07_PermissionAllowOfShortenedOrSettingsWritesNothing` | clipped, a settings path, and a symlink to one in a temporary folder: allow is `allowBlocked`; deny is stored |
| `testABashCommandNamingASettingsFileIsAllowed` | as from the card |
| `testARequestDecidedOrReplacedIsClosed` | `allowed`, `denied`, `answered_on_mac`, `expired`, no row, and a newer pending request |
| `testARequestOfAnotherSessionIsClosed` | both sessions have a pending request; neither row changes |
| `testSwitchAgeAndLockAreCheckedAgainAfterTheRead` | off, off and on with a new key, too old, locked |
| `testAFailedReadAndAFailedWrite` | a dropped table: `readFailed`; a trigger that fails the update: `writeFailed`, the row stays pending, and a new press works once the trigger is gone |
| `testAStoppedSessionIsNotRunning`, `testNoSessionControlIsNotOpenYet` | the refusals |
| `testDeckAndCardTogetherWriteOnce` | both orders: one decision, the card empty after a refresh |
| `testAnOpenCardLeavesAndNoneIsMade` | the open model's `permission` is nil after the press; with no model `workchatModels` stays empty |

  In `StreamDeckDeliveryTests`, `testAPermissionFromThePluginsScriptReachesTheApp`, with the set-up of the other two.

- [ ] **Step 2:** Run `make test-swift FILTER='StreamDeckPermissionTests|StreamDeckDeliveryTests'`. Expected: the new tests fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeck|SessionControlTests|Workchat|ChatReaderSignalsTests|ChatReadingPlaceMacTests|WorkbenchesViewModel|AppBodyObservation'` and `make lint-swift`. Expected: PASS, with every existing `testAgent07_*` and `testProj12_*` untouched.
- [ ] **Step 5:** Commit: `feat(stream-deck): allow or deny an agent's request through the card's own function`.

---

### Task 3: The request on the keys, and the Allow rule

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `streamdeck/com.watchtower.deck.sdPlugin/bin/request.js` (the text's lines and the Allow rule, no drawing), `streamdeck/test/request.test.js`
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/draw.js` (draws the lines; exports what `request.js` needs), new snapshots in `streamdeck/testdata/`

**Interfaces:**
- Produces, in `request.js`:
  - `layout(summary) -> { size, rows, fits, lines }`: `size` 34 with `rows` 3, or 27 with `rows` 4; `lines` is a list of `{ text, starts, cut }`. `starts`: a stored line after the first begins here (blue mark). `cut`: a word goes on in the next line (amber mark). When it does not fit on 15 keys, `fits` is false and the last line's text is `…`.
  - `allowBlock(tool, summary, clipped) -> 'clipped' | 'settingsPath' | null`: the twin of `PermissionAllowBlock` without symlinks, with the raw values of the shared cases
  - `noAllow({ tool, summary, clipped }) -> string | null`: the text of the first row of spec §1's table that applies, else null
- Produces, in `draw.js`: `request(summary) -> string[]`: at most 15 key images

The approved layout (from the mockup's source): room 124 units a line, text at x 12, line height `size * 1.13`, first line at `72 - (rows - 1) * h / 2 + size * 0.34`; the amber mark is a 4 by 24 bar at x 138, the blue mark `#4da3ff` a 4 by 24 bar at x 4, both beside their line. A stored line is split by single spaces; a wrap leaves out exactly one space; a word wider than the room is cut where it stops fitting, without a hyphen. Spaces are drawn as U+00A0.

- [ ] **Step 1:** Write the failing tests.
  - `every shared case`: all of `WatchtowerKit/Tests/Fixtures/permissions/allow_block_cases.json` give their `block`.
  - `the lines give the request back`: joining the lines (a new line before `starts`, nothing after `cut`, one space else) gives the summary exactly, for one line, several, blank lines in the middle and at the end, runs of spaces, spaces at both ends, a word longer than a key, and a cut word after runs of spaces.
  - `sizes`: the longest text that fits in large letters, one character more, the longest that fits in small ones, one more (`fits` false, `Too long to read here.`). The four texts are made by the test, not typed in.
  - `no line is wider than the key`, over the same texts.
  - `characters without a width`: a tab, `\r`, U+00A0, a zero-width space, U+202E, an emoji, a Greek letter, a combining accent each give `Read it on your Mac.`; a new line (`\n`) does not, because it is drawn as a line break; every character of `widths.json` gives null.
  - `an empty request has no Allow`: `''`, spaces, and newlines only give `Read it on your Mac.`
  - `the first reason wins`: clipped and a settings path; a settings path and an emoji.
  - Snapshots `request-lines.svg` and `request-cut.svg`: compare with `boards.png` and `boards-2.png` by eye and say so in the report.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. Run it again. Expected: PASS, with no existing snapshot changed.
- [ ] **Step 4:** Commit: `feat(stream-deck): draw an agent's request exactly`.

---

### Task 4: Reading, states and the screen

**Weight:** hard. **Depends on:** Tasks 1, 3.

**Files:**
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/` `data.js`, `answer.js`, `screen.js`, `draw.js`, `plugin.js`; `manifest.json` (version `0.4.0.0`)
- Modify: `streamdeck/test/` `data.test.js`, `answer.test.js`, `screen.test.js`, `plugin.test.js`; new snapshots in `streamdeck/testdata/`

**Interfaces:**
- Consumes: `permissionMessage` (Task 1); `noAllow`, `draw.request` (Task 3)
- Produces:
  - `snapshot(watch = [], run = exec, requests = [])`; `requests` are ids to look up. The result gains `requests`: a Map of request id to its status, `null` for a row that is gone; or `null` as a whole when the query failed or did not run. It gains `requestError`: the message of a failed query, else `''`.
  - a waiting agent with a stored pending request is `{ key: 'r' + id, kind: 'hand', request, tool, summary, clipped, title, bench, session }`; without one it stays `{ key: 'p' + session, kind: 'hand', title, bench, session }`
  - `Answerer.decide(item, behavior)`; its states live under the key `'r' + id`, so they never meet an ask's number. `state('r5')`, and `tick()` returns `'r5'`. New state names `allowed` and `denied`. `watch` keeps only ask ids; `watchRequests` gives the request ids in the same states. `unsettled` is true while either list has an id, so the deck reads every 500 ms after **Allow** or **Deny** too, **Not sent** included.
  - `Screen.requests`: the id of the open request, if any, with `answers.watchRequests`. `plugin.js` passes it to `snapshot`.
  - `draw.js` states `allowed` (green, **Allowed**), `denied` (grey, **Denied**), `allowOnce` (amber, **Allow**) and `deny` (red, **Deny**). `allow` stays **Allow on Mac**.

**The same agent under two keys.** The hook writes the approval state before the request's row, and a query can fail, so one session can change between `'p' + session` and `'r' + id`. In `Screen`:

- A change between `p` and `r` of the same session is neither a new item nor a closed one: no wave, and the page stays. A change from one request to another is a new item.
- An agent that the last good read left out as answered comes back as `p` while the query fails (spec §5). It is shown, but the comparison for waves and for the page ignores it: no amber wave when it comes, no green one when it leaves. If the next good read gives it a new request, that is a new item. For this `snapshot` also gives `answered`, a Set of the session ids left out; `Screen` keeps the one of the last good read.
- An open screen without a request takes the session's request when it arrives.
- While `requests` is `null`, an open request's screen stays as it is, in `update` and in `tick`. After the next good read it follows that read.

The query runs after the sessions read, and only when a session is in `approval` or an id is asked for. For each such session it takes the row with the largest id. A session whose newest row is `allowed` or `denied` with `created_at` at or after `agent_state_at` (compared as times) is not in `wait`.

- [ ] **Step 1:** Write the failing tests.
  - `data.test.js`, with `node:sqlite` and the plugin's real query: every row of spec §5's first table; `created_at` one second before, equal to and after `agent_state_at`; an older allowed request under a newer pending one; `two agents wait`; ids asked for, one of them gone. The query does not run when nobody waits and nothing is asked for. A failed query keeps sessions, asks and the bare waiting agent, and gives `requestError`; a locked Mac reads nothing.
  - `answer.test.js`: each status gives its state from spec §5's table, whoever wrote it; 8 s and 2 s by the fake clock; app not running gives **Not sent** at once; a write that lands during **Not sent** shows its result; **Allow**, **Not sent**, **Deny**, then a stored `allowed` shows **Allowed**; request 5 and ask 5 at once, each with its own result; the first press after a restart shows **Allow on Mac** and posts nothing; the switch goes off while **Sending**; a snapshot with `requests` null changes nothing; `unsettled` is true with only a request in **Sending** and in **Not sent**, and false after its result.
  - `screen.test.js`: the exact keys of spec §5 (0, 1–7, 8–22, 23, 24, 25, 26, 27–30, 31); each text of §1 with **Open on Mac** and a live **Deny**; the switch off: **Turn on in Settings**, no **Deny**, the text still there; the other key dark and dead while **Sending**; `a newer request does not take the key`: both keys dead, **Already closed**, 2 s, then the main screen with the new agent; a request decided elsewhere before any press gives **Already closed** too; a failed query leaves the open screen as it is over several `update` and `tick` calls, and a good read after it shows the stored result; `p` to `r` and back on the main screen: no wave, the page stays; an open screen of `p` becomes the request's screen; one request to another: a wave; an answered agent through one failed read: on the row, no wave when it comes or leaves, the page stays; the same agent with a new request after the failure: a wave; an agent that first waits during a failed read: a wave; the existing test `an ask the deck cannot answer: Open on Mac` stays as it is.
  - `plugin.test.js`: the ids reach `snapshot`; after a press on **Allow** the next read is 500 ms away, not 2 s (by the fake timer); a failed permission query is logged once until it changes; no log line has the tool name or the text.
  - Snapshots `permission-allow.svg`, `permission-blocked.svg`, `permission-allowed.svg`, `permission-closed.svg`: compare with `boards.png` by eye and say so in the report.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. The states' life (the press, the key dialog, the 8 s, the 2 s) stays one code path for all three kinds.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS, with no existing snapshot changed.
- [ ] **Step 5:** Commit: `feat(stream-deck): Allow and Deny keys for an agent's request`.

---

### Task 5: Label, contracts and docs

**Weight:** mechanical. **Depends on:** Tasks 2, 4.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift` (`title`), `WatchtowerDesktop/Tests/StreamDeckSectionTests.swift`
- Modify: `docs/inventory/agent-actions.md` (AGENT-07), `docs/inventory/workbench.md` (PROJ-21): text, test guards, changelog
- Modify: `docs/features/stream-deck.md`, its summary in `docs/features/README.md`, `docs/guide/features/stream-deck.md`, `docs/guide/reference/settings.md`, the Stream Deck line of `docs/guide/README.md`

- [ ] **Step 1:** Change the expected label in `StreamDeckSectionTests` to the exact one of spec §6. `testAStoredKeyKeepsTheSwitchOn` stays. Run `make test-swift FILTER=StreamDeckSectionTests`: the label test fails. Change the label; run again: PASS.
- [ ] **Step 2:** Copy both amendments and the four guard names from spec §9 word for word. The changelog entries name ask #3126.
- [ ] **Step 3:** Feature note: the version 3 message, the receiver's checks, when there is no **Allow**, when an answered agent leaves the first row and its limit, the Bash limit of the settings rule, and that a real press is not checked yet because the owner waits for the release (ask #3080). Remove #3588 from the v1 limits.
- [ ] **Step 4:** The page's title and path stay, so `internal/chat/testdata/system_prompt_main.golden`, which holds only those two, does not change; Step 5's `./internal/chat` proves it. Guide, following `docs/guide/WRITING.md` (8 KB a page): how to read the request, the blue and amber marks, what **Allow** and **Deny** do, why **Allow** can be missing, what to do after **Not sent**.
- [ ] **Step 5:** Run `go test -trimpath ./docs/guide ./internal/kb ./internal/chat ./internal/learn ./internal/connectplay ./internal/inventory`, `make lint-swift` and `bash scripts/leak-check.sh origin/main..HEAD`. Expected: PASS and clean.
- [ ] **Step 6:** Commit: `docs(stream-deck): agents' requests in the label, contracts and guide`.

---

## After the tasks

1. Whole-branch review by Claude and `codex-review` together; fixes.
2. The full gate once: `make test`, `make test-swift`, `make lint-all`, `make deck-test`, and the other CI jobs that run locally. `StreamDeckDeliveryTests` are skipped when `CI` is set, so run them once more without it, `env -u CI make test-swift FILTER=StreamDeckDeliveryTests`, and read in the log that all three passed and none was skipped.
3. Release check of spec §6: `git fetch --tags && git tag --contains 819e4f9c78`. It must print no release tag. If it prints one, do not merge; ask the owner how permissions are turned on.
4. One PR into main; merge after the review converges and CI is green, with step 3 repeated just before the merge.
5. `make deck-plugin`, and give the owner the path of the built file. The installed plugin is not touched. No app build and no release (ask #3080). After the release, check the first real press by the stored decision and record it in the feature note.

## Spec coverage

| Spec | Task |
|---|---|
| §1 when **Allow** is offered | 3; the app's own part: 2 |
| §3 message | 1 |
| §4 receiver; the open card | 2 |
| §5 reading, screen, states | 4; the text of the request: 3 |
| §6 switch and release check | 5; "After the tasks" 3 and 4 |
| §7 writers and races | 2 (`testDeckAndCardTogetherWriteOnce`, `testARequestDecidedOrReplacedIsClosed`); 4 (each stored status) |
| §8 failures | app rows: 2; plugin rows: 4. The hook's side (a dead hook, a decision read after the app quits) is not changed and has its tests in `cmd/workbench_permission_wait_test.go` |
| §9 amendments and guards | 2, 5 |
| §10 existing tests | 2 step 4, 3 step 3, 4 step 4, 5 step 1 |
