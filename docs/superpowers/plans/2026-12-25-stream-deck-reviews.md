# Approving a Review from the Stream Deck — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner reads a document on the Mac and presses **Approve** on the Stream Deck, with the same result as the Mac's **Approve**.

**Architecture:** The plugin posts a second kind of signed message (`v: 2`) on the existing notification. `StreamDeckAnswerReceiver` checks it, builds the drawer's `SpecReviewModel` and sends the answer that model builds through the existing `answerQuick`. The plugin learns from the database whether a review is ready for the deck and what became of the press.

**Tech Stack:** Swift (CryptoKit, SwiftUI, GRDB), Node 24 without dependencies (`node:test`, `node:crypto`; `node:sqlite` in tests only). No Go code, no migration.

**Spec:** [docs/superpowers/specs/2026-12-25-stream-deck-reviews-design.md](../specs/2026-12-25-stream-deck-reviews-design.md) (approved, ask #3087). **Mockups:** `docs/design/mockups/stream-deck-reviews/`. Targets #3583, #3590.

The spec's task 2 is split here into Task 2 (what the Mac reports) and Task 3 (the receiver), because each can be reviewed alone. The spec's task 3 is Task 4, and its task 4 is Task 5.

## Global Constraints

- Notification name, key, key id, switch storage and the 4096-byte limit do not change. Version 1 does not change.
- Version 2 is `{"v":2,"key","ask","project","verdict":"approved","nonce","at","mac"}`. MAC: lowercase hex HMAC-SHA256 over the fields, each `<UTF-8 byte length>:<bytes>`, integers in decimal, in this order: `watchtower-deck-review`, v, key, ask, project, document type, title, verdict, nonce, at. Document type and title are the stored values, untrimmed, and are never sent.
- A press is accepted up to 4 s old and 1 s ahead. The deck waits 8 s and shows a result for 2 s.
- A refusal writes no answer. A log line carries the reason and the ask number only: no ask text, key or MAC.
- The Mac's own **Approve** and its fields do not change. No existing guard test is relaxed or renamed; if one would fail, stop and tell the controller.
- The plugin writes nothing to the database. Its look does not change: no icons, no scenery, full titles, large text.
- User-facing texts are copied from spec §1, §4, §5 and §6 word for word.
- No test waits on real time: inject the clock. No `sleep` or polling loops in Bash.
- Public repo: neutral samples only, no live data. Never run a repo-built CLI on the live database.
- Swift: `make test-swift FILTER=…` and `make lint-swift` (`lint-diff` does not check Swift). Run only the checks a task names.
- Self-review against `docs/review/review-rules.md` ("Swift / Desktop conventions" for Tasks 1–3) before hand-back.
- Commit messages end with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.

## Review Focus

Cases the spec implies but does not list. Each has a test in the task named.

1. The same comment field is on screen twice, or a page redraws: one copy going away does not clear the report of the other. — Task 2 `testTwoFieldsOfOneAskReportSeparately`.
2. The drawer moves from one ask to the next with text in a field: the old ask is no longer reported, the new one is. — Task 2 `testAFieldThatMovesToAnotherAskReportsTheNewOne`.
3. A ledger entry that is not an object, or a ledger that is an object: neither side errors, and neither says ready. One bad row must not empty the whole deck. — Task 1, two rows of the shared cases; Task 4 `the shared cases, in SQL`.
4. The owner approves on the Mac while the deck shows **Allow on Mac**: the screen closes and nothing is sent. — Task 4 `closed while the Keychain dialog is open`.
5. The title has an emoji, a quote or spaces at its ends: the MAC still verifies. — Task 1, signed examples.

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 1. Message version 2 and the shared cases | none | Swift | hard |
| 2. Unfinished comments are reported | none | Mac fields | hard |
| 3. The receiver approves | Tasks 1, 2 | Swift | hard |
| 4. Approve on the deck | Task 1 | Node | hard |
| 5. Label, contracts and docs | Tasks 3, 4 | after both lanes | mechanical |

`feature/stream-deck-reviews` is the umbrella. Tasks 1 and 2 run in parallel, then Tasks 3 and 4. Each parallel task has its own locked worktree and branch, which the controller merges into the umbrella locally. The lanes share no file: `streamdeck/testdata/answer-mac.json`, `review-ready.json` and `sign.js` are written in Task 1 only.

---

### Task 1: Message version 2 and the shared cases

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckReviewMessage.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckReviewMessageTests.swift`
- Create: `streamdeck/testdata/review-ready.json`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckMessage.swift` (share the field encoding and the MAC decoding; no change in behaviour), `streamdeck/testdata/answer-mac.json` (new list `review_examples`), `streamdeck/com.watchtower.deck.sdPlugin/bin/sign.js`, `streamdeck/test/sign.test.js`

**Interfaces:**
- Produces (Swift):
  - `package struct StreamDeckReviewMessage: Codable, Equatable, Sendable` with `v: Int, key: String, ask: Int64, project: Int64, verdict: String, nonce: String, at: Int64, mac: String`; `static func parse(_ raw: String) -> Self?`; `func hasValidMAC(key: Data, docType: String, title: String) -> Bool`
  - `package enum StreamDeckPress { case answer(StreamDeckMessage), review(StreamDeckReviewMessage) }` with `static func parse(_ raw: String) -> Self?`: reads `v` first; 1 gives `.answer`, 2 with verdict `approved` gives `.review`, anything else nil
- Produces (Node): `reviewMessage({ key, keyID, ask, project, docType, title, nonce, at }) -> string`, exported beside `message`
- Produces (shared): `review-ready.json` = `{"about", "cases": [{"name", "doc_type", "row": null | {"status","loop","loop_end","ledger","open_items"}, "deck": "ready" | "open" | "other"}]}`. `ledger` and `open_items` are the stored text, as strings.

- [ ] **Step 1:** Add at least three `review_examples`: a spec with an ASCII title, a design with a Cyrillic title that has quotes and an emoji, and a title with spaces at its ends. Compute each MAC with a one-off script in the scratchpad that uses neither implementation under test.
- [ ] **Step 2:** Write `review-ready.json` with these cases:

| Case | `deck` |
|---|---|
| spec, and plan: done, owner, settled, every entry `resolved` | ready |
| the same with ledger `""` and with `[]` | ready |
| design, and other: no row | ready |
| settled, with one `disputed` entry; the same with `unsettled` | open |
| settled, with an entry that has no verdict | open |
| `loop_end` `stalled`, `cap`, `reviewer_failed`, with an empty ledger | open |
| spec: no row | other |
| spec: status `queued`, `running`, `failed`, `skipped` | other |
| spec: done, `loop` `""` (a plain review), and `loop_end` `""` | other |
| design with a row | other |
| ledger `not json`; ledger `{}`; ledger `["x"]` | other |
| settled, every entry `resolved`, but `open_items` is `not json`, `{}` or `["x"]` | other |

- [ ] **Step 3:** Write the failing tests. Swift: `testEveryReviewExampleVerifies`, `testAnyChangedReviewFieldFails` (one row per signed field, the two unsent ones included), `testAMACOfOneKindFailsForTheOther` (both directions), `testAWrongVerdictIsRefused`, `testAMissingFieldOrAnOversizedMessageIsRefused`, `testVersionOneStillParses`. Node: every `review_examples` entry gives exactly its MAC, and the posted JSON holds neither the title nor the document type.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeckReviewMessageTests|StreamDeckMessageTests'` and `make deck-test`. Expected: the new tests fail.
- [ ] **Step 5:** Implement. Run both again, then `make lint-swift`. Expected: PASS.
- [ ] **Step 6:** Commit: `feat(stream-deck): signed review message, version 2`.

---

### Task 2: Unfinished comments are reported

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Workbench/Asks/UnsavedCommentReport.swift` (a view modifier), `WatchtowerDesktop/Tests/UnsavedCommentReportTests.swift`
- Modify: `WatchtowerDesktop/Sources/ViewModels/OwnerAsksViewModel.swift`
- Modify, one modifier line per field: `OwnerAskReviewBody` and `SpecReviewChapterDocument` (margin composers); `SpecReviewDisputeCard`, `SpecReviewFixRow`, `SpecReviewMarkComment`, `SpecReviewMarkControls` (comment fields); `SpecReviewThreadView` (discussion composer)
- Modify: `WatchtowerDesktop/Sources/ViewModels/SpecReviewModel.swift` (`setThreadDraft`, and `threadTitle` readable from the view model)
- Modify: `WatchtowerChat/Sources/ChatUI/Platform/macOS/ComposedText.swift`; test in `WatchtowerDesktop/Tests/ComposedTextSubmitTests.swift`

**Interfaces:**
- Produces:
  - `OwnerAsksViewModel.reportUnsavedComment(askID: Int64, field: UUID, holdsText: Bool)` and `func hasUnsavedComment(askID: Int64) -> Bool`. The storage is `@ObservationIgnored`, so typing redraws nothing.
  - `View.reportsUnsavedComment(_ text: String, askID: Int64, to asks: OwnerAsksViewModel)`. Each view instance has its own `field` UUID. It reports on appear, on a change of the text or of the ask, and withdraws on disappear. Text of spaces and newlines only does not count.
  - `OwnerAsksViewModel.trackDiscussionDrafts(of: SpecReviewModel)`, called by `setThreadDraft`. A discussion text outlives its field: the model keeps it in `threadDrafts` after **Hide** or a page change. The view model holds the model weakly, and `hasUnsavedComment` also reads the `threadDrafts` of each live model of that ask. The text counts until it is sent or cleared, or until the drawer lets its model go.
  - `OwnerAsksViewModel.unsentDiscussionTitle(askID: Int64) -> String?`: the title (the model's own `threadTitle`, no longer private) of the discussion with such text whose item key sorts first, or nil. With several, the next press names the next one. When a field of another kind also holds text, `hasUnsavedComment` is true and this is nil.
  - `ComposedText.isComposing: Bool` (public, `@MainActor`): a focused text view of any of the app's windows has marked text.

- [ ] **Step 1:** Write the failing tests. `testEachOfTheSevenFieldsReportsAndStops` is a table: it hosts each real view in a window, types into its `NSTextView` as `ComposedTextSubmitTests` does, and checks `hasUnsavedComment` after typing, after typing spaces only, after the save or clear, and after the view is removed (for the discussion composer the text still counts then). `testAHiddenDiscussionTextStillCounts`: type, **Hide**, and it counts; go to another page, and it counts; send or clear it, or release the drawer's model, and it does not. A withdrawn message that **Stop** puts back counts too. `testAnUnsentDiscussionIsNamed`: the title of a hidden discussion; of two, the one whose key sorts first, then the other once that text is sent; nil when a comment field also holds text. Also `testTwoFieldsOfOneAskReportSeparately`, `testAFieldThatMovesToAnotherAskReportsTheNewOne`, `testAnotherAsksTextDoesNotCount`, `testIsComposingFollowsMarkedText` (true with marked text, false after `commit()`).
- [ ] **Step 2:** Run `make test-swift FILTER='UnsavedCommentReportTests|ComposedTextSubmitTests'`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. No field's behaviour or look changes. If one field cannot be hosted in a test, tell the controller; do not replace it with a scan of the source.
- [ ] **Step 4:** Run `make test-swift FILTER='UnsavedCommentReportTests|ComposedText|SpecReviewViewTests|SpecReviewModelTests|SpecReviewChapterCommentTests|OwnerAsksViewModelTests'`, `make chat-test` and `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(asks): the review screen reports unsaved comment text`.

---

### Task 3: The receiver approves

**Weight:** hard. **Depends on:** Tasks 1, 2.

**Files:**
- Create: `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+DeckApproval.swift`, `WatchtowerDesktop/Tests/StreamDeckApprovalTests.swift`
- Modify: `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift`, `WatchtowerDesktop/Sources/ViewModels/OwnerAsksViewModel.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Models/SpecReviewLoop.swift`
- Modify: `WatchtowerDesktop/Tests/StreamDeckAnswerReceiverTests.swift` (only its environment builder, for the new fields), `WatchtowerDesktop/Tests/StreamDeckMessage+Signed.swift` (signing helper for version 2), `WatchtowerDesktop/Tests/StreamDeckDeliveryTests.swift` (one new test)

**Interfaces:**
- Consumes: `StreamDeckPress`, `StreamDeckReviewMessage`, `review-ready.json` (Task 1); `hasUnsavedComment`, `ComposedText.isComposing` (Task 2)
- Produces:
  - `SpecReviewLoop.readyForDeck(docType: String, row: SpecReviewRow?) -> Bool`: rule 3 of spec §1, `loopUnreadable` included
  - `StreamDeckAnswerReceiver.Refusal` gains `notApprovable, commentOpen, commentNotSaved`
  - `Environment` gains `threadCenter: () -> SpecReviewThreadCenter?`, `commitText: () -> Void`, `isComposing: () -> Bool`; `.live()` passes the app's shared thread center and the two `ComposedText` calls
  - `WorkbenchesViewModel.approveFromDeck(_ ask: OwnerAsk, threadCenter: SpecReviewThreadCenter?, commitText: () -> Void, isComposing: () -> Bool, recheck: () -> StreamDeckAnswerReceiver.Refusal?) async -> StreamDeckAnswerReceiver.Refusal?`; nil = handed to `answerQuick`
  - `OwnerAsksViewModel.reportDeckRefusal(askID: Int64, _ sentence: String)`: sets `answerErrors`

`approveFromDeck` does this, in this order:

1. `commitText()`. No CLI: `notOpenYet`.
2. Build the model with `threadCenter`, then `load()`. `lastError` set: `readFailed`.
3. `readyForDeck` false, `needsApproveConfirm` true or `answerBlocker` set: `notApprovable`.
4. A Fix draft with `isDrafting`, or `hasUnsavedComment`: `commentOpen`.
5. `flushFixDrafts()` false: `commentNotSaved`.
6. `recheck()` (age, lock): its refusal.
7. `isComposing()` or `hasUnsavedComment`: `commentOpen`. No `await` stands between this line and the call in 8.
8. `answerQuick(ask, with: model.answer(verdict: .approved))`.

`commentOpen` and `commentNotSaved` report their own sentences from spec §4. `commentOpen` that comes only from an unsent discussion text names the discussion, by `unsentDiscussionTitle`; a Fix still being drafted or text being composed keeps the general sentence. The title goes to the drawer, never to the log. `notApprovable`, `readFailed` and `notOpenYet` from this function report `The Stream Deck did not approve this: open the review here.` A refusal of `recheck` reports none, and neither does any refusal before the MAC check.

- [ ] **Step 1:** Write the failing tests in `StreamDeckApprovalTests`. Every refusal test checks that the whole `owner_asks` row is unchanged, that nothing was typed, and that the log line holds only the reason and the ask number.

| Test | Pins |
|---|---|
| `testAgent07_ReviewWithOpenPointsWritesNothing` | every case of `review-ready.json` against the real receiver: `ready` is approved, all others refused as `notApprovable`; the disputed one also with the dispute marked on the Mac |
| `testAgent07_ReviewBadMACWritesNothing` | a wrong key; a changed title or document type; a MAC of the answer kind; no sentence in `answerErrors` |
| `testAgent07_ReviewSwitchOffLockedOldOrRepeatedWritesNothing` | each refused with its own reason |
| `testProj12_DeckApproveStoresTheDrawersAnswerAndDelivery` | with a margin comment, a note, a Fix text and a mark: the stored JSON equals what the drawer's **Approve** stores for the same state, and the typed line is the same |
| `testOnlyAReviewWithoutQuestionsIsApproved` | a question, a check, a permission request, a folder suggestion, a review with questions, an unreadable payload |
| `testAFailedReadIsNotAMissingRow` | a design with a dropped `spec_reviews` table: `readFailed` |
| `testAnUnfinishedCommentStopsTheApproval` | unsaved text; a Fix still being drafted; a composing phrase that `commitText` turns into field text; each writes the first sentence. A hidden discussion text writes the sentence with the discussion's title, and the log does not hold that title |
| `testAComposedNoteGoesWithTheApproval` | the phrase is in the stored note |
| `testComposingThatStartsDuringTheLoadStopsTheApproval` | the second look |
| `testAFixThatCannotBeSavedStopsTheApproval` | `commentNotSaved` and its sentence |
| `testAgeAndLockAreCheckedAgainAfterTheLoad` | both; no sentence |
| `testAFailedWriteLeavesTheReviewOpen` | a trigger makes the `owner_asks` update fail: the row stays open and unchanged, nothing is typed, `answerErrors` has the app's own message; once the trigger is gone, a new press approves |
| `testNoCLIIsNotOpenYet`, `testATooLongNoteIsNotApproved` | the refusals |
| `testAClosedAskAndAnEarlierRoundStayAsTheyAre` | answered, and withdrawn for a new round: `askClosed`; the new round stays open |
| `testDeckAndMacTogetherWriteOnce` | one answer; both orders |
| `testAHeldLineLeavesTheMacsNotice` | the approval is stored and `quickNotices` has the notice |
| `testTheNextAnswerClearsTheSentence` | `answerErrors` is empty after the Mac's **Approve** |

  In `StreamDeckDeliveryTests`, `testAnApprovalFromThePluginsScriptReachesTheApp`: the plugin's own `post.jxa` posts a version 2 message on the real notification bus, and the review is stored as approved. It shares the set-up of the version 1 test. The message text comes from the Swift signer; Task 1's shared examples prove that `sign.js` writes the same MAC.

- [ ] **Step 2:** Run `make test-swift FILTER='StreamDeckApprovalTests|StreamDeckDeliveryTests'`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. The checks before the ask is read are shared by both kinds, not copied. The nonce store is one for both.
- [ ] **Step 4:** Run `make test-swift FILTER='StreamDeck|SpecReview|OwnerAsk|WorkbenchesViewModel|AppBodyObservation|LLMTransport'` and `make lint-swift`. Expected: PASS, with `testAgent07_FullAskWritesNothing` and the source-reading tests untouched.
- [ ] **Step 5:** Commit: `feat(stream-deck): approve a review through the drawer's own path`.

---

### Task 4: Approve on the deck

**Weight:** hard. **Depends on:** Task 1.

**Files:**
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/bin/` `data.js`, `answer.js`, `screen.js`, `draw.js`; `manifest.json` (version `0.3.0.0`)
- Modify: `streamdeck/test/` `data.test.js`, `answer.test.js`, `screen.test.js`, `plugin.test.js`; new snapshots in `streamdeck/testdata/`

**Interfaces:**
- Consumes: `reviewMessage` and `review-ready.json` (Task 1)
- Produces:
  - a review in `snapshot().wait` has `docType` and `review: 'ready' | 'questions' | 'open' | 'other'`. SQL gives the rule 3 part with the values of `review-ready.json`; the payload then turns it to `questions`, or to `other` when it cannot be read.
  - `results` entries gain `verdict` (`null` when there is none)
  - `Answerer.approve(ask)`; its states are those of `press`, with `approved` in place of `sent`
  - `draw.js` states `approve` (amber, **Approve**) and `approved` (green, **Approved**)

- [ ] **Step 1:** Write the failing tests.
  - `data.test.js`, `the shared cases, in SQL`: run the plugin's real query with `node:sqlite` on a small in-memory schema, one ask per case plus one Quick ask. Every case gives its `deck` value, and the query never errors.
  - `data.test.js`: questions win over every rule 3 value; an unreadable payload gives `other`; the result query returns the verdict.
  - `screen.test.js`: one test per row of both tables in spec §5, with the exact texts (`Spec.`, `Design.`, `Plan.`, `Document.`); keys 8, 23 and 31; **Not sent** has its text beside it; a review that stops being ready changes the key at the next update, also in the **Allow on Mac** state, but not while **Sending**.
  - `answer.test.js`: the answer verdict `changes` gives **Already closed**; an approval made on the Mac gives **Approved**; a write that lands during **Not sent** gives **Approved**; 8 s and 2 s by the fake clock; app not running gives **Not sent** at once; `closed while the Keychain dialog is open`; after a restart the first press shows **Allow on Mac** and posts nothing.
  - Snapshots `review-ready.svg`, `review-open.svg`, `review-approved.svg`, `review-failed.svg`. Compare each with `boards.png` and `boards-2.png` by eye and say so in the report.
- [ ] **Step 2:** Run `make deck-test`. Expected: the new tests fail.
- [ ] **Step 3:** Implement. In the SQL, for `ledger` and `open_items` alike, test `json_valid`, then that the value is an array, then that each entry is an object, each inside a `CASE`, so bad data is a value and not an error. The fixture of `an ask the deck cannot answer: Open on Mac` keeps a review with open points.
- [ ] **Step 4:** Run `make deck-test`. Expected: PASS.
- [ ] **Step 5:** Commit: `feat(stream-deck): Approve key for a finished review`.

---

### Task 5: Label, contracts and docs

**Weight:** mechanical. **Depends on:** Tasks 3, 4.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift` (`title`), `WatchtowerDesktop/Tests/StreamDeckSectionTests.swift`
- Modify: `docs/inventory/agent-actions.md` (AGENT-07), `docs/inventory/workbench.md` (PROJ-12): text, test guards, changelog
- Modify: `docs/features/stream-deck.md`, its summary in `docs/features/README.md`, `docs/guide/features/stream-deck.md`, `docs/guide/reference/settings.md`, the Stream Deck line of `docs/guide/README.md`

- [ ] **Step 1:** Add `testTheLabelNamesApprovals` (the exact label of spec §6) and `testAStoredKeyKeepsTheSwitchOn`. Run `make test-swift FILTER=StreamDeckSectionTests`: the first fails. Change the label; run again: PASS.
- [ ] **Step 2:** Copy both amendments and the four guard names from spec §9 word for word. The changelog entries name ask #3087.
- [ ] **Step 3:** Feature note: the version 2 message, the receiver's checks, which reviews are ready and where the shared cases are, unfinished comments, and that a real press is not checked yet because the owner waits for the release (ask #3080).
- [ ] **Step 4:** Guide, following `docs/guide/WRITING.md`: which reviews the deck approves, what each state means, and what to do after **Not sent**.
- [ ] **Step 5:** Run `go test -trimpath ./docs/guide ./internal/kb ./internal/chat ./internal/learn ./internal/connectplay ./internal/inventory`, `make lint-swift` and `bash scripts/leak-check.sh origin/main..HEAD`. Expected: PASS and clean.
- [ ] **Step 6:** Commit: `docs(stream-deck): approvals in the label, contracts and guide`.

---

## After the tasks

1. Whole-branch review by Claude and `codex-review` together; fixes.
2. The full gate once: `make test`, `make test-swift`, `make lint-all`, `make chat-test`, `make deck-test`, and the other CI jobs that run locally.
3. Release check of spec §6: `git fetch --tags && git tag --contains 819e4f9c78`. It must print no release tag. If it prints one, do not merge; ask the owner how approvals are turned on.
4. One PR into main; merge after the review converges and CI is green, with step 3 repeated just before the merge.
5. `make deck-plugin`, and give the owner the path of the built file. The owner's earlier copy and the installed plugin are not touched; the final report says that **Approve** works only with an app version that has this change. No app build and no release (ask #3080). After the release, check the first real press by the stored answer and record it in the feature note.

## Spec coverage

| Spec | Task |
|---|---|
| §1 ready rule | 1 (cases), 3 (Swift), 4 (SQL) |
| §3 message | 1 |
| §4 receiver; unsaved fields; the sentence in the drawer | 3; 2; 3 |
| §5 deck | 4 |
| §6 switch and release check | 5; "After the tasks" 3 and 4 |
| §7 writers and races | 3 (`testDeckAndMacTogetherWriteOnce`, `testAClosedAskAndAnEarlierRoundStayAsTheyAre`); 4 (another verdict) |
| §8 failures | app rows, a failed write included: 3; plugin rows: 4. A quit after the write and a stopped session are today's `answerQuick` paths, pinned by the PROJ-12 tests |
| §9 amendments and guards | 3, 5 |
| §10 existing tests | 2 step 4, 3 step 4, 4 step 3 |
