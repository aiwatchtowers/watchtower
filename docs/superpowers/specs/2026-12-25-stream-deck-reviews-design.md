# Approving a review from the Stream Deck

**Status:** approved (ask #3087); §4 clarified after plan review round 1: a hidden discussion text still counts, and after round 2: the drawer names that discussion
**Targets:** #3583 (Stream Deck), #3590 (this spec)
**Mockup:** `docs/design/mockups/stream-deck-reviews/` (approved in ask #3084; `boards-2.png` there adds the text from review round 2)
**Builds on:** `docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md` ("the answers spec"), which is in main

## 1. What and why

The deck answers Quick asks. A review of a design, spec or plan also waits for the owner on the first row, but the deck can only open it on the Mac. The owner reads the document on the Mac and wants to approve it with a key on the deck (ask #3083).

**Goal:** press the review, read the document on the Mac, press **Approve** on the deck. The result is the same as the Mac's **Approve**.

**Not in this step:** Request changes, comments and notes; reviews that have questions; code-change reviews (they are not asks and are not on the deck); permission requests (#3588); Inbox cards (#3589).

### Which reviews the deck approves

An ask is **ready for the deck** when all of these hold:

1. It is open, its kind is `review`, and no author loop hides it.
2. Its payload can be read and has no questions.
3. Its reviewer has nothing left for the owner to decide:
   - `spec` or `plan`: its `spec_reviews` row has `status = 'done'`, `loop = 'owner'`, `loop_end = 'settled'`, and every entry of its `ledger` has the verdict `resolved`;
   - any other document type: it has no `spec_reviews` row.

A loop can settle with a dispute: the author disagreed and the reviewer kept the finding. The ledger check keeps such a review off the deck, also when the owner has already marked the dispute on the Mac. An empty ledger passes: a reviewer that found nothing stores an empty string, not `[]`. A ledger that is not empty and cannot be read fails the check. Swift reads such a ledger as an empty list with `loopUnreadable` set, so the receiver checks that flag too.

Everything else shows **Open on Mac** and one reason:

- `It has questions to answer.`
- `The review has open points.` when the loop ended early or its ledger has an entry that is not `resolved`.
- `Look at this review on your Mac.` in every other case: no finished loop (a skipped, failed, running or plain review), or data that cannot be read. This text is newer than the approved boards, because "open points" would be untrue there; `boards-2.png` shows it.

Rule 3 is narrower than the Mac on purpose. The Mac also approves with one press a spec whose review was skipped, or a plain review with every finding marked. The deck sends these to the Mac: the rule stays short enough to be the same in SQL and in Swift, and the most common finished review (a settled loop without a dispute) is covered.

## 2. Approaches

| | What | Trade-off |
|---|---|---|
| **A. A second signed message, and the Mac's own Approve path (chosen)** | The plugin posts a `review` message. The receiver checks it as it checks an answer, then builds the drawer's `SpecReviewModel` and sends the answer it builds | One new message and one new function. The comments, the Fix texts and the delivery come from existing code |
| B. The receiver builds an approved answer itself | Shortest | The owner's unsaved margin comments, note and Fix texts would be dropped without a word |
| C. The deck only opens the drawer and presses its Approve button | Nothing new to sign | Works only while that drawer is on the screen; a press could reach another review |

## 3. The message

The notification name, the key, the key id, the switch and the 4096-byte limit are unchanged. A review message is version 2:

| Field | Value |
|---|---|
| `v` | `2` |
| `key`, `ask`, `project`, `nonce`, `at` | as in version 1 |
| `verdict` | `approved`, the only value |
| `mac` | lowercase hex HMAC-SHA256 |

The MAC covers these fields, each as `<UTF-8 byte length>:<bytes>`, in this order: `watchtower-deck-review`, `v`, `key`, `ask`, `project`, document type, title, `verdict`, `nonce`, `at`.

The document type and the title are signed but not sent. The Mac takes them from its database, so a press counts only for the review that the deck showed. The first field differs from the answer's `watchtower-deck-answer`, so a MAC made for one kind never verifies for the other.

Each round of a review is a new ask with a new id. A press for round 1 can therefore never approve round 2.

**Different versions.** Version 1 does not change. An app that knows only version 1 cannot read a review message and refuses it as `unreadable`; the deck shows **Not sent**. An older plugin never sends version 2 and shows **Open on Mac**, as today.

## 4. The receiver

`StreamDeckAnswerReceiver` reads `v` first and then parses that version's message. The checks for a review, in order:

1. The switch is on (a key id is stored).
2. The message is readable, with `verdict = approved`.
3. The key id is the stored one.
4. The message is at most 4 s old and at most 1 s ahead.
5. The nonce is new.
6. The screen is unlocked.
7. The workspace is open.
8. The ask exists in that workbench and is open.
9. The ask is a review with a readable payload and no questions, else `notApprovable`.
10. The MAC is valid.
11. The nonce is still new after the reads; it is now used.
12. The review is loaded (below) and is ready for the deck, else `notApprovable`.
13. The age and the lock are checked again, because the reads take time.
14. The approval is sent.

A version 1 message for a review is still refused as `notQuick`. A version 2 message for a question, a check, a permission request or a folder suggestion is refused as `notApprovable`.

**Loading and sending.** A new function on `WorkbenchesViewModel` does steps 12 to 14, and the receiver passes in the check of step 13:

- It first calls `ComposedText.commit()`, as the Mac's **Approve** does. Text that macOS is still composing (dictation, an input method) then becomes ordinary text: in the note it goes with the approval, in a comment field it counts as unsaved text. The check for unsaved text runs after the load, when the fields have reported it.
- It builds a `SpecReviewModel` for the ask, with the app's shared `SpecReviewThreadCenter`, and calls `load()`. A failed read refuses with `readFailed`; it is never taken as "no review row".
- It refuses with `notApprovable` when rule 3 of §1 does not hold, when the model's `needsApproveConfirm` is true, or when its `answerBlocker` is set (for example the note is too long).
- It refuses with `commentOpen` when a comment on this review is not finished: a Fix comment that is still being drafted, or a comment field on the Mac that holds text the owner has not saved. Sending closes the drawer, and that text would be lost.
- It saves the open Fix texts with `flushFixDrafts()`. If one cannot be saved, it refuses with `commentNotSaved` and the approval is not sent.
- Just before it sends, it looks once more: if a field in a Watchtower window is composing again, or a comment field now holds unsaved text, it refuses with `commentOpen`.
- It sends `model.answer(verdict: .approved)` through `answerQuick`, the path the deck's answers already use. The answer carries the margin comments, the note and the loop's comments, as on the Mac. When the line is held or the session is stopped, the Mac shows its usual notice.

**Unsaved comment fields.** That text lives only in the review screen today, in seven places:

- the margin composers in `OwnerAskReviewBody` and `SpecReviewChapterDocument`;
- the comment fields in `SpecReviewDisputeCard`, `SpecReviewFixRow`, `SpecReviewMarkComment` and `SpecReviewMarkControls`;
- the discussion composer in `SpecReviewThreadView`.

The note, saved margin comments and Fix drafts are already kept outside the view and go with the approval. Each of the seven reports to `OwnerAsksViewModel`, by ask id, while it holds text that is not only spaces, and stops when the text is saved, cleared or its view goes away. A discussion text is the exception: the review screen keeps it after its field is hidden or the page changes, so it counts until it is sent or cleared, or until that screen is closed. The fields themselves do not change, and neither does the Mac's own **Approve**.

**The owner sees why.** After a valid MAC, a refusal at step 12 or while saving also puts one sentence in the ask's `answerErrors`, which the drawer already shows above its buttons: `The Stream Deck did not approve this: a comment is not finished.`, `… a Fix comment could not be saved.` or `… open the review here.` When an unsent discussion text is the only unfinished one, the sentence names the discussion instead, because its field may be hidden: `The Stream Deck did not approve this: you have an unsent message in the discussion of “<title>”.`, with the title the discussion's chat has. The next answer to that ask clears it. The deck shows **Not sent** with `Look at this review on your Mac.` beside it.

Without the bundled CLI the model cannot be built; the receiver refuses with `notOpenYet`.

A refusal writes no answer. The log holds the reason and the ask number only.

## 5. The deck

Pressing a review on the first row opens its document on the Mac, as today, and shows the review's screen: the full title on top, then one row.

| State of the review | Key 8 | Text beside it |
|---|---|---|
| Ready for the deck | amber **Approve** | `Spec. Read it on your Mac, then press.` (`Design`, `Plan` or `Document` for the other types) |
| Has questions | **Open on Mac** | `It has questions to answer.` |
| Ended early, or has a dispute | **Open on Mac** | `The review has open points.` |
| Anything else | **Open on Mac** | `Look at this review on your Mac.` |
| Switch off | **Turn on in Settings** | as today |

**Back** and **On Mac** stay on keys 23 and 31. After a press on **Approve**:

| State | When | What next |
|---|---|---|
| **Allow on Mac** | The plugin has no key yet; the Keychain dialog is open | Nothing is sent. The owner allows it and presses once more |
| **Sending** | The message is posted | Up to 8 s |
| **Approved** (green) | The ask is answered with the verdict `approved` | 2 s, then the main screen |
| **Already closed** | The ask is withdrawn, or answered with another verdict | 2 s, then the main screen |
| **Not sent** | The app is not running, or nothing changed in 8 s. `Look at this review on your Mac.` is beside it | 2 s, then **Approve** is live again. A write that lands late still shows **Approved** |

If a review stops being ready while its screen is open, the next refresh changes the key to **Open on Mac**.

The plugin's query also reads `doc_type` and whether rule 3 of §1 holds. The result query also reads the verdict. The plugin still writes nothing to the database.

## 6. The switch

One switch covers answers and approvals. Its label changes from `Answer asks from the Stream Deck` to **Answer asks and approve reviews from the Stream Deck**. It stays off by default. The stored setting and the key do not change, so an owner who already turned it on does not turn it on again. No released version has had this switch, so no released user gets approvals without seeing the new label.

This must still be true at the merge. Before the PR is merged, task 4 checks whether a release tag contains the receiver's merge (`819e4f9c78`). If one does, the PR is not merged as it is: a switch turned on under the old label must not allow approvals, so the owner is asked how they want to turn approvals on.

## 7. Who writes, and who wins

| Data | Writers | Who wins |
|---|---|---|
| The ask's answer (`owner_asks`) | The Mac drawer, the deck (same function), the phone through the hub, Watchman; the agent can withdraw it or file a new round | Each write is one update guarded by `status = 'open'`, and the owner's answers also by "not in an author loop". The first one wins and the others write nothing |
| Fix comments (`spec_review_marks`) | The Mac drawer, the deck's press, the phone through the hub | The last write of one item wins. The drawer and the deck save the same text from the same shared draft |
| The review row (`spec_reviews`) | Go only: the reviewer and the loop | The deck only reads it. A change after step 12 has the same effect as a change just after a click on the Mac |

If the Mac's **Approve** and the deck's are pressed together, one answer is written. The deck shows **Approved** in both cases, because the review is approved. If **Request changes** on the Mac wins, the deck shows **Already closed**. A Fix comment saved just before a lost race stays as a saved mark; it is not sent.

## 8. Failures

| Failure | Result |
|---|---|
| The app is not running | Nothing is posted; **Not sent** at once |
| The app quits before the answer is written | The ask stays open; **Not sent** after 8 s. Fix texts already saved stay as marks; unsent margin comments are lost, as on any quit |
| The app quits after the write, before the line is typed | The approval is saved; the session gets it as after a click on the Mac |
| The session is stopped, or the line is held (PROJ-12) | The approval is saved, the notice is on the Mac, the deck shows **Approved** |
| The review or its marks cannot be read | Refused; the ask stays open; **Not sent** |
| A Fix text cannot be saved or is still being drafted, or a comment field holds unsaved text | Refused; the ask stays open and the text stays in its field; the drawer says why; **Not sent** |
| The write fails (busy, disk) | The ask stays open; the Mac shows its error; **Not sent** |
| A new round is filed while the old one is on the deck | The old ask is withdrawn: **Already closed** |
| The Mac is locked | Refused; **Not sent** |
| The plugin or the deck software restarts | The key is gone from memory; the next press shows **Allow on Mac** |
| The app restarts and forgets the used nonces | A repeated message is refused by its age, or finds the ask closed |

## 9. Security and contracts

The protection and its limits are those of the answers spec §10. The new risk is that an approval lets an agent build on a document. A program running as the owner that has the key could send one; the switch is off by default for that reason. The deck cannot know that the owner has read the document. That is the owner's responsibility, as with the Mac's button.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec. The last part of "The Stream Deck (off by default)" now reads "It answers Quick asks only: it never approves an action, a permission request, a review or a check." It becomes:

> It answers Quick asks, and it approves a review of a document that has no questions and nothing left for the owner to decide (a spec or plan whose review loop settled with every finding resolved; another document with no reviewer). **Approve** pressed there counts as the owner's click on the Mac's **Approve** and carries the comments already left on the Mac. It never requests changes, and never approves an action, a permission request, a check or a review with open points.

New guard tests: `testAgent07_ReviewWithOpenPointsWritesNothing`, `testAgent07_ReviewBadMACWritesNothing`, `testAgent07_ReviewSwitchOffLockedOldOrRepeatedWritesNothing`.

**Proposed sentence for PROJ-12** (`docs/inventory/workbench.md`), after the existing Stream Deck sentence:

> **Approve** pressed on the Stream Deck sends the answer the review drawer would build through the same `answerQuick`, under the same gates.

New guard test: `testProj12_DeckApproveStoresTheDrawersAnswerAndDelivery`.

## 10. Existing tests

No guard test is relaxed or renamed.

| Test | Fails? |
|---|---|
| `StreamDeckAnswerReceiverTests.testAgent07_FullAskWritesNothing` | No. It presses a version 1 option on a review, which is still refused as `notQuick` |
| The other `testAgent07_*` and `testProj12_DeckPressStoresTheCardsAnswerAndDelivery` | No. Version 1 does not change |
| The two tests in `StreamDeckAnswerReceiverTests` that read `WatchtowerApp.swift` and the receiver as text | Not expected: the registration line stays. If one fails, stop and ask the owner |
| `StreamDeckMessageTests`, `sign.test.js` | No. The version 1 examples stay; version 2 examples go in their own list of the fixture |
| `StreamDeckSectionTests` | Only if it holds the old label; then the new label replaces it |
| `AppBodyObservationTests`, `RunAutomationShortcutTests`, `RecordingIndicatorViewTests` | No. They read `WatchtowerApp.swift`, which is not touched |
| `SpecReviewModelTests`, `SpecReviewViewTests`, `SpecReviewChapterCommentTests`, `OwnerAsksViewModelTests` | No. The Mac's path is called, not changed; the comment fields only report that they hold text |
| The Swift LLM transport allowlist, which lists `OwnerAsksViewModel.swift` | No. No provider name is added |
| `screen.test.js` "an ask the deck cannot answer: Open on Mac" | Yes, if its review fixture becomes ready. It keeps a review with open points; a ready one gets its own test |
| `data.test.js`, tests of the ask and result shapes | Yes. The new fields are added to the expected values |

## 11. Tasks and tests

| # | Task | Depends on | Tests |
|---|---|---|---|
| 1 | Message version 2 in Swift and Node, with shared signed examples (§3) | none | Each example verifies on both sides; any changed field fails; a MAC of one kind fails for the other; a wrong verdict, a missing field and an oversized message are refused; version 1 still parses |
| 2 | The receiver and the approve function (§4, §7, §8) | 1 | One test per refusal, each checking that no answer was written; each row of rule 3, including skipped, failed, running, early-ended and missing rows, a settled loop with a dispute (marked and not marked), an unreadable ledger, and an empty ledger that is ready; a review with questions; an unreadable payload; a failed read; the stored answer equals the drawer's for margin comments, a note and a Fix text; an unsaved and a still-drafted Fix text; unsaved text in each of the seven comment fields, and none after it is saved, cleared or closed; text still being composed in the note (it is in the stored answer) and in a comment field (refused), and composing that starts during the load (refused); the sentence in the drawer for each such refusal, and that a refusal before the MAC check writes none; age and lock changed during the load; a closed ask; a new round; deck and Mac pressed together give one write; a held line leaves the Mac's notice; the log holds no ask text |
| 3 | The plugin (§5) | 1 | Each row of both tables in §5; the same rule 3 cases as task 2, from one shared list of cases; an answer with another verdict; a late write; a review that stops being ready on the screen; app not running; plugin restart; snapshots against the mockup |
| 4 | The switch label and the documents (§6, §9) | 2, 3 | `StreamDeckSectionTests` for the label, and that a stored key id keeps the switch on; `go test ./docs/guide`; leak check; the release check of §6 before the merge. Documents: AGENT-07, PROJ-12, `docs/features/stream-deck.md`, its summary in `docs/features/README.md`, the guide pages `features/stream-deck.md` and `reference/settings.md`, and the Stream Deck line in the guide's contents (`docs/guide/README.md`) |

Tasks 2 and 3 can run in parallel. The rule 3 cases live in one file in `streamdeck/testdata/` that both the Swift and the Node tests read, so the two sides cannot drift.

A press on a real deck needs an installed build with the receiver. The owner chose to wait for the release (ask #3080), so that check happens after the release and is recorded in the feature note.

## Decisions

- Approve reviews from the deck next; permission requests go to the backlog — ask #3083.
- The screens, the texts, one Approve key, no Request changes on the deck, one switch with the new label, Mac comments go with the approval — ask #3084.
- A press on the deck counts as the owner's click on the Mac — conversation.
- Change Watchtower as little as possible — ask #3042.
- No build from main and no release for this; wait for the release — ask #3080.
- My calls, open to correction:
  - The deck approves fewer reviews than the Mac's one press does (§1, rule 3).
  - A comment that is not finished stops an approval from the deck, though not one on the Mac: at the deck the owner may not see the open field.
  - A third reason text, `Look at this review on your Mac.`, also shown beside **Not sent**. The boards approved in ask #3084 did not have it; `boards-2.png` shows it.
  - A second message version, instead of a change to the first.
  - The amendments to AGENT-07 and PROJ-12 (§9).
