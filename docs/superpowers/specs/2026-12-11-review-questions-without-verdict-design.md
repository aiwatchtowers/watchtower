# Review asks with questions: answering the questions is the answer

**Target:** #1260 · **Status:** approved (ask #1182) · **Mockups:** `docs/design/mockups/review-questions-without-verdict/index.html` · **Shots of today's screens:** `docs/design/mockups/review-questions-without-verdict/current-*.png`

## Goal

An agent that needs a decision with more context than an ask's `summary` holds (2000 characters, `internal/asks/asks.go:105`) files it as a **review** of a Markdown file of its folder, with `doc_type: other` and `questions`. The owner reads the document, answers the questions and presses **Send answer**: no Approve, no verdict. Spec and plan reviews keep their verdict.

Today the pieces exist but do not fit:

| Piece | Today |
|---|---|
| `ask_owner` with `kind: review`, `doc_path` and `questions` | accepted by `asks.Validate`; stored |
| Mac drawer | shows the questions above the document (`OwnerAskDrawer.questionLayer` → `topSections`) |
| iPhone | shows `QuestionAskView` and `ReviewAskView` (`AskView.swift:107-117`) |
| Answer | needs a verdict (`asks.ValidateAnswer`, Swift `OwnerAskAnswerProblem.verdictRequired`): the owner must press Approve or Request changes after picking "A, B or C" |
| Agents | the skill and the tool text say questions belong to `kind: question` and documents to `kind: review`; nobody files the combination |

No migration, no new kind, no new table.

## Decisions

- Create target #1260 — conversation (ask #1163).
- Work it now — ask #1174.
- Approach 2: teach agents to file `review` + `doc_path` + `questions` for a decision with long context, and make the verdict optional on a review that has questions — answering the questions is the answer — on the Mac and the phone; no migration, no new kind — ask #1177. Rejected there: (1) docs only, the verdict still required; (3) `kind: question` with a `doc_path`, which needs a table rebuild of `owner_asks`' CHECK.
- Every Proposal below and all 11 items of "For the owner's ask" — approved with the spec, ask #1182 (round 2 of ask #1181), no comments.
- The phone's question pager (Previous / Next question) on every review with questions, spec and plan reviews included (§5.3) — ask #1200.

## 1. The rule (Proposal)

**A review is verdict-optional** when all three hold:

1. `kind = review`;
2. its payload has at least one question;
3. its stored `doc_type` is neither `spec` nor `plan` (that is `other`, or `''` on a row filed before `doc_type` existed).

On a verdict-optional review an answer may carry no verdict (`verdict: ""`). Every other rule of `ValidateAnswer` is unchanged: every question answered once with known labels or an Other, comments only with a non-blank body, nothing on a dismissal. A verdict, when given, is still `approved` or `changes`. Every other review still needs a verdict (`verdict: required for a review`, same text).

**Why `doc_type` and not "has questions" alone.** A spec or plan review runs the spec review loop and the Watchman twin's `review_doc` decision, and both read the verdict: `specreview.AnsweredChanges` (`owner_items.go:40`) seeds the author loop from Request changes, the spec review screen's own **Send** / **Approve** always write one (`SpecReviewModel.answer(verdict:)`), and the skill tells the agent that an approved spec lets it build. A spec with a question about §3 must still say whether the spec is approved. The simpler rule would make a spec's verdict optional whenever an agent adds a question, and the agent could no longer tell "approved" from "only answered". The cost of `doc_type` is a parameter on two functions (§2); the stored value is always set by `ask_owner` (`ClassifyDoc`, `workbench_asks.go:458`), so no reader has to guess.

**Comments without a verdict: allowed.** A margin comment ("option C's cost is wrong") is context for the decision, exactly as the note is. No reader treats a comment as "changes requested": `AnsweredChanges` reads only the verdict and only on spec/plan asks; `Render` lists comments under their quotes whatever the verdict. Forbidding them would add a rule (and an error) to both twins for no reader that needs it.

**Request changes stays possible** on a verdict-optional review (§5): the owner may reject the document itself ("none of these, rewrite it"). It still needs every question answered — the existing rule; the Other field takes "none of these".

## 2. Go and Swift twins

**Go (`internal/asks`).**
- New `func VerdictOptional(kind, docType string, p Payload) bool` — the rule of §1.
- `ValidateAnswer(kind, docType string, p Payload, a Answer) error` — gains `docType`; `case kind == KindReview && a.Verdict == "" && !VerdictOptional(kind, docType, p)` → `verdict: required for a review`.
- `RenderStored(kind, docType, payloadJSON, answerJSON string)` — gains `docType`, passes it on.
- `Render`: a review whose verdict is `""` has no `Verdict:` section (today it would print `Verdict: none`, a state that never occurs). Everything else unchanged.
- `DeliveryLine` / `short`: unchanged — a review without a verdict already reads `Ask #N answered (review: answered) — …`.

Callers, each passing the row's `doc_type`: `internal/tools/workbench_asks.go:667` (`get_ask`), `internal/hub/actions/handlers/ask.go:321` (`answerProblem`, the phone's answer), `internal/automations/sdk_ask.go:196` (automations never file a review — `sdk_ask.go:72` — so `row.DocType` is always `''` and nothing changes), `internal/watchmanact/answer_map.go:70` (validates as `KindQuestion`; passes `""`, unchanged), `RenderStored` in `internal/specreview/inputs.go:354,406,584` (spec/plan only) and `internal/sessionfeed/read.go:31` (the session chat feed's answer text).

**Swift (`WatchtowerCore`).**
- `OwnerAskAnswer.problem(kind:docType:payload:)` (`OwnerAskAnswerRules.swift`) — the same rule; `OwnerAsk.isVerdictOptional` (computed from `kind`, `docType`, `payload.questions`).
- Callers: `OwnerAsksViewModel.swift:1092`, `SpecReviewModel.swift:569` (spec/plan only: never optional), `OwnerAskDrafts.swift:70`.

**Fixtures (`internal/asks/testdata/answers`).** An answers fixture gains an optional `doc_type` key (absent = `""`); the Go loop (`answer_test.go`), the Swift Core loop (`Tests/Core/OwnerAskAnswerTests.swift`) and the Kit loop (`WorkbenchMirrorFixtureTests.swift:843`) read it. New files:

| File | `doc_type` | Payload | Answer | Expect |
|---|---|---|---|---|
| `valid_review_questions_no_verdict.json` | `other` | 2 questions | both answered, no verdict, one comment | canonical form |
| `valid_review_questions_changes.json` | `other` | 2 questions | both answered, `changes`, a note | canonical form |
| `invalid_review_questions_spec_no_verdict.json` | `spec` | 1 question | answered, no verdict | `verdict: required for a review` |
| `invalid_review_questions_unanswered_no_verdict.json` | `other` | 2 questions | one answered, no verdict | `answers: question "2" has no answer` |

The existing `invalid_review_no_verdict.json` (no questions) stays as it is and still fails — the guard that a plain review needs its verdict. `render/valid_review_questions_no_verdict.txt` pins the rendered text (no `Verdict:` line); `lines/review_answered.json` pins `Ask #N answered (review: answered) …` for both `DeliveryLine` and `OwnerAskPrompt`.

**Phone (Kit and hub slice).** The phone has no `doc_type`. The owner-ask slice (`internal/hub/slices/sources/owner_ask.go`) gains `verdict_optional: true`, written only when `asks.VerdictOptional` holds (absent otherwise, so every existing slice fixture is unchanged); the Kit `OwnerAsk` gains `verdictOptional: Bool?`. `AskDraft.isAnswerable` (`AskDraft.swift:75`) requires a verdict on a review unless `ask.verdictOptional == true`. One golden slice fixture with the key; the Kit mirror decode test reads it, and one without it decodes to `nil`.

## 3. Every reader of a review's verdict, with no verdict

| Reader | Where | With `verdict: ""` on a verdict-optional review |
|---|---|---|
| `get_ask` answer + `answer_text` | `workbench_asks.go:667`, `asks.Render` | reads it (new rule); the text has the answers, comments and note, no `Verdict:` line |
| Delivery line (Go + Swift) | `asks.DeliveryLine`, `OwnerAskPrompt.short` | `(review: answered)` — unchanged code |
| Spec review loop | `specreview.AnsweredChanges`, `SeedOf`, `inputs.go` | never reached: spec/plan reviews are never verdict-optional |
| Watchman learning | `watchman/source_asks.go:86` | today skips the row ("review answer has no verdict") — **changes**: becomes a question-shaped precedent (§6) |
| Watchman spec marks | `watchman/source_spec.go:74` | spec/plan only; unchanged |
| Watchman backtest options | `watchman/backtest.go:456` | today `approved`/`changes` for every review — **changes**: a verdict-optional review is skipped, the twin parks it (§6) |
| Watchman twin | `watchmanact/twin_ask.go:170` → `decideReviewDoc` | **changes**: a verdict-optional review, and a spec/plan review with questions, park for the owner (§6) |
| `record_decision` | `tools/workbench_decisions.go:222` | parses only; unchanged |
| Held answers | `askanswer/held.go:113` | parses, builds the line; unchanged |
| Hub answer from the phone | `handlers/ask.go` `decodeAnswer` / `answerProblem` | `decodeAnswer` already takes `""`; `answerProblem` passes the row's `doc_type` |
| Mac drawer status line | `OwnerAskPresentation.askStatusLine` | "Answered" / "Delivered" — no verdict in it; unchanged |
| Mac closed asks list | `ClosedAskList.outcome` | today: only comments and note (an empty line for answers alone) — **changes**: the picks (§5.2) |
| Mac decision discuss | `SessionDecisionDiscuss.swift:104` | `if let verdict` — no line; unchanged |
| Phone closed answer | `AskFormModel.closedLines` | no Verdict line, one line per question — unchanged code |
| Phone "on its way" caption | `AskAnswerer.answerLabel` | falls back to the picks — unchanged code |
| Phone Now "not delivered" | `NotDeliveredModel.verdict` | falls back to the first question's picks — unchanged code |
| Notifications | — | a new ask notifies; an answer does not read the verdict anywhere (grep `\.verdict` over `WatchtowerDesktop/Sources`, `WatchtowerKit/Sources`, `WatchtowerMobile/Sources`) |
| Search indexing | — | no indexer reads `owner_asks.answer` (grep `ParseAnswer` over `internal/`: the readers above only) |

## 4. Level

A review is always Full (`asks.LevelNote`: "a review is always a Full ask"). Confirmed; unchanged. The drawer opens by itself as for any Full ask.

## 5. Screens

### 5.1 Mac: the drawer's answer bar (Proposal)

Shots of today (rendered with a temporary `DesignShotsTests` fixture through `swift test --filter DesignShotsTests/…`, the `make desktop-shots` path; the fixture was not kept): `current-open-light.png` / `-dark.png` — the ask with doc_type other and two questions, open, nothing picked: the bar reads "Answer every question" over **Dismiss · Request changes · Approve**, both answer buttons off. `current-answered-light.png` / `-dark.png` — the same ask answered (today with Approve): the picks read-only, "Delivered", **Close**; no verdict is shown in the closed drawer, so a verdict-less answer looks the same and that screen does not change. Mockups M1, M2.

On a verdict-optional review (`OwnerAsk.isVerdictOptional`, open, not under the spec review screen — that screen only applies to spec/plan):

- `OwnerAskPresentation.answerActions(for ask: OwnerAsk)` (was `for kind:`) returns **Request changes** (verdict `changes`, secondary) and **Send answer** (verdict `nil`, primary). **Approve** is not offered. Every other ask gets today's buttons.
- **⌘↩** presses Send answer, **⌘⇧↩** Request changes (`keyAction(for:shift:)` reads the new `answerActions`; `keyLabel` unchanged). Help texts: "Shortcut: ⌘↩" / "Shortcut: ⌘⇧↩", as today.
- Both are off until every question is answered; the line above them says "Answer every question" (`blocker`, existing text). Request changes also needs nothing more than today.
- `OwnerAsksViewModel.press(_:on:)` with `verdict: nil` writes the draft's answer with no verdict; `canAnswer` checks it with `problem(kind:docType:payload:)`.
- Tests (WatchtowerCore `Tests/Core` where the type lives there, else Desktop): `OwnerAskPresentationTests.testAnswerActionsOnAVerdictOptionalReview` (Request changes + Send answer, no Approve; a spec review and a review without questions keep today's buttons); `testKeyActionOnAVerdictOptionalReview` (⌘↩ → Send answer, ⌘⇧↩ → Request changes, and today's mapping on other asks); `OwnerAsksViewModelTests.testSendAnswerWritesNoVerdict` (stored answer has `verdict` absent and passes `problem(...)`); `testSendAnswerOffUntilEveryQuestionAnswered`.

Not changed: Dismiss, the note field, margin comments, the questions card, the document, **Not clear?** (none on reviews), the "k of N" header, the closed drawer (status line, the picks read-only, the note).

### 5.2 Mac: closed asks list (Proposal)

Shot of today: the closed list as it ships, `docs/design/mockups/closed-asks-list/closed-asks-big-light.png` (its review rows read "Approved · 3 comments" / "Changes requested · 2 comments · “…”"; a verdict-less review cannot be stored today, so no shot of one exists). Mockup M3.

`ClosedAskList.outcome` for a review with no verdict: the picks in question order joined with "; " (the question row's rule), then "N comments" and the quoted note, joined with " · ". A review with a verdict is unchanged, and so is the rest of the row (title, status chip, time). Test: `ClosedAskListTests.testOutcomeOfAVerdictlessReview` (picks, comments and note in that order; a review with a verdict unchanged).

### 5.3 iPhone: the ask screen (Proposal)

No phone shot is attached: the phone's screenshot tour (`make mobile-shots`) has no review with questions in its demo data (frames 14 / 14b are reviews without questions, 13 a question), and adding one is product test code this spec does not write. To see today's state: file a `review` ask with `doc_type: other` and one question from a workbench session, then open it on a linked phone — the bottom bar shows **Request changes · Approve** under the note. Mockups P1, P2.

On a verdict-optional review (`ask.verdictOptional == true`):

- The bottom bar (`AskSendBar.reviewBar`) keeps the note field (1–4 lines) and **Request changes** (secondary, enabled under today's rule: every question answered and a note or a comment, with the existing hint "Add a comment or a note to request changes"); **Send answer** (prominent) replaces **Approve** and sends the draft with no verdict (`AskViewModel.send`). Send answer is enabled when `form.canSend` (every question answered, the ask editable).
- `ReviewAskView`'s "Your verdict: …" line shows only when a verdict is set, as today.

On every review with more than one question — spec and plan reviews included, not only verdict-optional ones — the bar also carries the question pager (**Previous** / **Next question**, `AskFormModel`), and the form shows the counter ("1 of 2"). The form shows one question at a time; without the pager the second question could not be reached, so it stayed unanswered and **Send answer** and **Request changes** never enabled. A page change brings the question into view.
- Closed: `closedLines` lists one line per question and no Verdict line (P2) — today's code.

On an older Mac or hub (no `verdict_optional` key) the phone keeps Approve, which is still a valid answer.

Tests (Kit / mobile): `AskFormTests.testVerdictOptionalReviewIsAnswerableWithoutAVerdict` (`AskDraft.isAnswerable` true with every question answered and no verdict when `verdictOptional == true`, false with a question open); `testVerdictOptionalReviewBarOffersSendAnswer` (the bar model lists Request changes + Send answer); the existing no-key test stays (Approve kept); Go `TestOwnerAskSliceCarriesVerdictOptional` (the key is true only on an open review with questions and doc_type not spec/plan) and a Kit fixture test decoding it.

## 6. Watchman (Proposal)

- **Twin.** A `review_doc` item whose ask is verdict-optional is **parked for the owner**, before `decide`, with the new reason `the decision's context is in a document the twin does not read`. The point of such an ask is that its context lives in the document; `decideQuestion` builds the model's situation and the contract detector's `factText` from the title, summary, changes and questions only, so it would pick A/B/C blind and miss a contract named only in the document. Nothing is written to the ask. Test: `TestTwinParksAVerdictOptionalReview` — the item parked with that reason, the ask untouched. (Feeding the snapshot to the twin is a later target, if wanted.)
- **Found while checking (today's bug, same fix area):** on a spec/plan review that carries questions, `decideReviewDoc` writes a verdict with `Answers: []` (`twin_review.go:216`), and `Answerer.Answer` does not validate, so `get_ask` then fails on that ask for good (`answers: question "1" has no answer`). Proposal: before `decide`, such an item parks with the new reason `the review's questions are the owner's` (the owner answers it at the Mac). Test: `TestTwinParksASpecReviewWithQuestions` — nothing written to the ask, the item parked with that reason.
- **Learning.** `askPrecedent` (`source_asks.go`): a review with no verdict is no longer an error; it becomes a precedent like a question's — `Situation` = "Review of <doc_path> (<doc_type>)" plus `AskSituation(...)`, `Choice`/`OwnerWords` from `questionChoice`, then comments and the note; category left to the labeller, as for questions. A review with a verdict is unchanged. Test: `TestAVerdictlessReviewIsAQuestionPrecedent`.
- **Backtest.** The twin never answers these asks (above), so the backtest leaves them out (counted as `skipped`, not scored), like the other parked kinds. Test: `TestBacktestSkipsAVerdictOptionalReview`.

## 7. Agents (Proposal: exact texts)

**`ask_owner` schema (`internal/tools/workbench_asks.go:261-268`).**
- `kind`: `review (the owner reads a document of this folder and approves or requests changes; a review with questions and doc_type other is answered by its questions, no verdict), check (the owner runs a checklist) or question (the owner picks answers)`
- `summary`: `the context the owner needs, at most 2000 characters; longer context goes in a .md file of this folder filed as kind review with doc_type other and questions`
- `questions`: `up to 4 questions (1-4 for kind question), each with 2-4 options; multi allows several labels. On a review with doc_type other they are the decision: answering them is the answer`
- `doc_type`: `review only: spec | plan | other; a spec or plan gets an independent reviewer agent before the owner opens it and always needs a verdict (default: from the path — a file under specs/ or named *-design.md is a spec, so pass other for a decision document)`

**Description (`:301`).** `Ask the owner for a document review (kind review, doc_path), a check they run (kind check, checklist) or a decision (kind question, questions). A decision that needs more context than summary holds is a review of a .md file of this folder with doc_type other and questions: the owner reads it and answers the questions, without a verdict. Returns at once with the ask id — do not wait: the answer reaches this session as a typed line; read it with get_ask. A follow-up round names the earlier ask in previous_ask_id (and what changed in changes). Applied immediately.`

**The summary error.** `asks.Validate` keeps `summary: at most 2000 characters` (automations and chat escalation share it). The `ask_owner` tool — its `Validate` hook (`:322`) and its handler (`:432`) — appends, when the error is that one and the ask is kind question (the hint tells the agent to file a review, which makes no sense on a review or a check): ` — put the long context in a .md file of this folder and file kind review with doc_path, doc_type other and questions`. Test: `TestAskOwnerLongSummaryNamesTheReviewRoute`.

**Skill pack v27** (`internal/devpack/workbenchskill/watchtower-workbench/SKILL.md`, marker `x-watchtower-pack: v26` → `v27`). Bump procedure (DEV-04 in `docs/inventory/dev-surface.md`, as #1170 did for v26): copy today's v26 file byte for byte to `internal/devpack/testdata/watchtower-workbench-v26.md`; add `v26CoreSHA256` (its sha256) to `methodology.go`, to the comment ("v10 … v26") and to `adoptShippedSingleFile`'s list; add the fixture to `TestShippedCoreDigestsAreTheFixtures`' map and to the every-previous-version loop in `workbench_test.go` (v1..v26 → v27); the marker test expects v27 and its comment gains "v27: board #1260, a decision with long context is a review with questions"; a dev-surface inventory history line "2026-12-xx (board #1260): marker bump only — pack v27 …". New test `TestWorkbenchSkillV27_DecisionWithLongContext` checks the sentences below are present.

Exact new skill text — three edits:

1. Tools list, the `ask_owner` line, after "…or a decision (`kind: question`, `questions`, each with two to four options),": insert ` or a decision that needs a document (`kind: review`, `doc_path`, `doc_type: other` and `questions`),`.
2. "Asking the owner" → **When to ask**, after "a decision with no sensible default (`kind: question`);": insert ` a decision whose context does not fit the 2000-character summary — write the context and the options into a `.md` file of this folder and file `kind: review` with `doc_path` = that file, `doc_type: other` and the `questions` (the owner answers the questions, there is no verdict to give; without `doc_type: other` a file under `specs/` or named `*-design.md` counts as a spec, gets the independent reviewer and needs Approve);`.
3. **The answer**, after "an approved review lets you build on the document (…);": insert ` a review with questions answered without a verdict is a decision: act on the answers (and on any comments and the note) as on a question's;`.

## 8. Docs (Proposal)

- `docs/features/workbench.md`, the Owner asks line: "`ValidateAnswer`: a review needs a verdict" → "a review needs a verdict, except a review with questions whose `doc_type` is not spec/plan (`asks.VerdictOptional`, board #1260: Send answer, no verdict)"; one sentence on the phone's `verdict_optional` slice key.
- `docs/features/watchman.md`: the twin parks a verdict-optional review and a spec/plan review with questions; the two new park reasons; learning reads a verdict-less review as a question precedent; the backtest skips these asks.
- `docs/features/README.md`: the Workbench summary does not mention the verdict; no change. The Watchman summary lists park reasons — add the two new ones.
- `docs/guide/features/workbench/asks.md`: the kinds table's Review row gains "A review with questions (a decision with a longer write-up) is answered with **Send answer**; there is nothing to approve."; step 4 "**Answer**, **Send** or **Approve**" → "**Answer**, **Send**, **Send answer** or **Approve**"; the shortcuts line "**⌘⇧Return** presses **Request changes** on a review" stays true.
- `docs/guide/features/iphone.md` (line 95): "a review (hold a paragraph to comment; **Request changes** needs a comment or note)" gains "; a review with questions has **Send answer** instead of **Approve**".
- `docs/guide/troubleshooting/workbench-session-or-ask-stuck.md`: a new symptom line — "An agent says it can't read your answer (`verdict: required for a review`) → the session started before Watchtower updated; relaunch it (or run `/mcp` to reconnect). Your answer is kept."
- `docs/inventory/`: no guard test pins "a review with questions needs a verdict"; the guards that pin a review's verdict (`TestAReviewWithoutAVerdictIsInvalidAnswer`, `TestGosInvalidAnswerFixtureIsInvalidAnswerWithGosMessage`, Swift `OwnerAskAnswerValidationTests` line 31, `OwnerAsksStructuredAnswerTests` line 255) use payloads without questions and keep passing unchanged. No inventory entry changes; DEV-04 gains its history line (§7).

## 9. Failure paths

| Failure | What happens | Exit | Test |
|---|---|---|---|
| New Mac writes a verdict-less answer; the agent's `watchtower mcp` is an **old binary** still running (a session alive across the update — PROJ-20 adopts hosted sessions without a relaunch) | its `get_ask` fails on every call: `ask N: stored answer: verdict: required for a review`; the stored answer is correct | the answer is kept; a session relaunch (or Claude Code's `/mcp` reconnect) starts the new binary, which reads it. v1 limit, named in the guide's troubleshooting line. No data is lost and nothing is retried automatically | Go `TestGetAskReadsAVerdictlessReviewAnswer` (the new reader); the old reader cannot be tested from the new tree |
| Old Mac, new daemon | the old drawer offers Approve / Request changes; both write a verdict, valid under the new rule | none needed | covered by the existing `valid_review_*` fixtures |
| New phone, old hub | the old hub publishes no `verdict_optional`; the phone keeps Approve | none needed | new Kit test `testAnAskWithoutVerdictOptionalNeedsAVerdict`: no key → `verdictOptional == nil`, `isAnswerable` without a verdict is false |
| Old phone, new hub | the old phone sends Approve / Request changes; valid | none needed | existing hub fixture tests |
| New phone sends no verdict for an ask the hub does not consider optional (a mirror out of date: `doc_type` cannot change, questions cannot change after filing) | `answerProblem` refuses: `failed` `invalid_answer` "verdict: required for a review"; the ask stays open, the phone shows the message and keeps the draft | the owner answers with a verdict (on an older phone build the buttons are there) | `TestAVerdictlessAnswerToASpecReviewIsInvalidAnswer` |
| Mac and phone answer at once | the guarded `UPDATE … WHERE status = 'open'` lets one write; the phone's loses with `ask_not_open`, the Mac's loser keeps its draft — unchanged | the owner sees the stored answer | existing `TestAnAskAnsweredOnTheMacIsNotOpen`; new `TestAVerdictlessPhoneAnswerAfterTheMacsIsNotOpen` |
| The phone's action is replayed (`outcome_unknown`) | the delivery ledger stores once — unchanged | — | existing `TestTheSameActionDeliveredTwiceStoresOnceAndTypesOneLine` |
| An agent forgets `doc_type: other` on a file under `specs/` | classified spec: the reviewer launches, the verdict is required (Approve with the answers still works) | the skill and schema say to pass `other`; the owner can still answer | new `TestClassifyDocTakesASpecsPathAsSpec` (today's behaviour, pinned for this case) |
| Twin on a verdict-optional review | parks it for the owner with "the decision's context is in a document the twin does not read"; nothing is written to the ask | — | §6 tests |
| Twin on a spec/plan review with questions (today stores an unreadable answer) | parks: "the review's questions are the owner's" | the owner answers at the Mac | `TestTwinParksASpecReviewWithQuestions` |
| Spec review loop | unaffected: spec/plan always need a verdict | — | `invalid_review_questions_spec_no_verdict.json` |

No call can hang in a new way: the answer is one guarded `UPDATE` as today; no new timeout, no new process.

## 10. v1 limits

- An agent session alive across the update reads a verdict-less answer only after its MCP server restarts (§9 row 1).
- An older phone keeps Approve on a verdict-optional review (§5.3).
- The "Waiting for you" row of a verdict-optional review still says **Review doc**, not "Answer N questions".

## For the owner's ask

One ask approved all of this: ask #1182, the spec's review (approved, no comments). Each item says what happens on a no.

1. **Rule includes `doc_type`** (§1): verdict optional only on reviews with questions whose `doc_type` is not spec/plan. *If no* (optional on any review with questions): `ValidateAnswer` keeps its signature, but the spec review screen must also get a Send answer path and the skill must tell agents an answered spec is not approved — more UI, weaker spec loop.
2. **Comments allowed without a verdict** (§1). *If no:* a new error `comments: only with a verdict` in both twins and a fixture; the drawer hides margin comments on such asks.
3. **Mac answer bar: Request changes + Send answer, no Approve** (§5.1, M1/M2), ⌘↩ Send answer, ⌘⇧↩ Request changes. *If no — keep Approve too:* three buttons, ⌘↩ stays Approve, Send answer gets no key. *If no — Send answer only:* no ⌘⇧↩ on such asks; the owner rejects the document with a note.
4. **Mac closed asks list shows the picks for a verdict-less review** (§5.2, M3). *If no:* the row shows only comments and the note, often an empty line.
5. **Phone bottom bar: Request changes + Send answer** (§5.3, P1), via a new slice key `verdict_optional`. *If no:* the phone keeps Approve on such asks (answers still valid) and the slice is unchanged.
6. **`get_ask` text drops the `Verdict:` line when there is none** (§2). *If no:* it prints `Verdict: none`.
7. **Watchman twin parks a verdict-optional review for the owner** (§6) — it does not read the document. *If no:* the twin answers it like a question from the title, summary and questions only (blind to the document), or the snapshot is fed to the twin (a separate target).
8. **Watchman twin parks a spec/plan review that has questions** (§6, a bug found here). *If no:* left as is — the twin can store an answer `get_ask` never reads; to be fixed separately.
9. **Watchman learns from a verdict-less review as a question precedent; the backtest skips these asks** (§6). *If no:* learning skips them too (counted as unreadable).
10. **Tool, schema, error hint and skill v27 texts** (§7). *If no:* agents keep not knowing the route; the verdict change alone helps only asks the owner prompts by hand.
11. **v1 limit: an old MCP server cannot read the new answer until the session relaunches** (§9). *If no:* the Mac must not write a verdict-less answer until it knows every live session's MCP server is new — needs a version handshake that does not exist today (a separate target).
