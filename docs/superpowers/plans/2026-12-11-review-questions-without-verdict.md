# Review Asks With Questions Answered Without a Verdict: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A `review` ask whose payload has questions and whose `doc_type` is neither `spec` nor `plan` can be answered with no verdict (**Send answer**) on the Mac and the phone. Agents are taught to file a decision with long context this way. Watchman parks these asks and learns from them.

**Architecture:** There is one pure rule, `asks.VerdictOptional(kind, docType, payload)`, with a Swift twin, `OwnerAsk.isVerdictOptional`. The rule is pinned by shared fixtures in `internal/asks/testdata/answers`, which gain a `doc_type` key. `ValidateAnswer`/`RenderStored` take the row's `doc_type`. The phone has no `doc_type`, so it learns the rule from a new hub slice key, `verdict_optional`. There is no migration, no new kind and no new table.

**Tech Stack:** Go (`internal/asks`, `internal/tools`, `internal/hub`, `internal/watchman`, `internal/watchmanact`, `internal/devpack`), SwiftUI Desktop (`WatchtowerCore`), `WatchtowerKit`, `WatchtowerMobile`.

**Spec:** docs/superpowers/specs/2026-12-11-review-questions-without-verdict-design.md (owner-approved, ask #1182, all 11 items)

**Target:** #1260. **Branch:** `feature/question-ask-doc`. Go lanes run in their own worktrees and branches off it, and the controller merges them back locally; Swift tasks run in this feature worktree itself (see the disk rule).

## Global Constraints

- The spec is binding. Every quoted text below is copied verbatim from spec §7 (schema, description, error hint, three skill edits), §5 (button labels "Send answer", "Request changes") and §6 (park reasons `the decision's context is in a document the twin does not read`, `the review's questions are the owner's`).
- The unchanged error text is `verdict: required for a review`. Only the conditions under which it fires change.
- The rule is: `kind == review` && `len(payload.Questions) > 0` && `docType` ∉ {`spec`, `plan`}. The value `''` counts as not spec/plan.
- Do not add a migration, a new ask kind or a new `owner_asks` column.
- No guard test may be weakened. These stay green unchanged: `TestAReviewWithoutAVerdictIsInvalidAnswer`, `TestGosInvalidAnswerFixtureIsInvalidAnswerWithGosMessage`, Swift `OwnerAskAnswerValidationTests` (line 31), `OwnerAsksStructuredAnswerTests` (line 255), `invalid_review_no_verdict.json`, and every `TestWATCHMAN0*`. Read `docs/inventory/README.md` for the module → inventory file of each task before you edit.
- Repo text is English. Fixtures avoid `<`, `>`, `&`, `/`, U+2028 and U+2029 (`internal/asks/testdata/README.md`).
- Agent-driven run rules (CLAUDE.md) apply. Each task runs only the checks it lists. The full gate runs once at the phase end, run by the controller. Do not use `-count=1`. Do not poll. Send each command's output to a log file and print `exit=$?`.

## Review Focus

1. **A stale verdict in the draft.** The owner presses Request changes, the send fails (or the owner taps it and goes back), and then the owner presses **Send answer**. The answer must go with *no* verdict on the Mac and on the phone. Pinned in Task 8 (`testSendAnswerClearsAStaleVerdict`) and Task 11 (`testSendAnswerAfterRequestChangesSendsNoVerdict`).
2. **A row filed before `doc_type` existed (`''`) with questions** is verdict-optional, on both twins. Pinned in Task 1 (`TestVerdictOptional` row) and Task 7 (`testIsVerdictOptional`).
3. **A spec/plan review with questions** keeps Approve and its verdict everywhere: the Mac bar, the phone (no slice key), and the twin, which parks it. Pinned in Tasks 4, 5, 7 and 8.
4. **A verdict-less review answered in the same session as a spec under review.** The spec-author inputs (`specreview/inputs.go:354,406`) render *every* answered ask of the session and target, not only spec/plan ones. They must pass `DocType`, or the ask is "left out". Pinned in Task 1 (`TestInputsKeepAVerdictlessReviewAsk`).
5. **A closed or non-optional ask in the slice.** `verdict_optional` appears only on an open verdict-optional review. A closed one, or an open spec review with questions, has no key, so every existing Kit fixture stays byte-compatible. Pinned in Task 4.

---

## Lanes and dependencies

| Lane (worktree) | Tasks, in order |
|---|---|
| **G-core** (Go, `internal/asks` + callers + `internal/tools`) | 1 → 2 |
| **G-pack** (Go, `internal/devpack`) | 3 (independent) |
| **G-hub** (Go hub slice + Kit fixture JSON) | 4 (after 1) |
| **G-watchman** (Go) | 5 and 6 (after 1). They touch different packages (`watchmanact` and `watchman`), so they may run as two lanes. |
| **S-desktop** (Swift Desktop) | 7 (after 1) → 8. Task 9 is independent of 7/8 but shares the Desktop tree, so run it in the same lane. |
| **S-phone** (Kit + mobile) | 10 (after 4) → 11 |
| **Docs** | 12 (after all) |

Swift lanes run **one at a time** (Desktop Tasks 7–9, then Kit/phone Tasks 10–11), **in this feature worktree** (`feature/question-ask-doc`), which already holds a warm `WatchtowerDesktop/.build`: no Swift lane clones another `.build`, so no second tree grows. Go lanes may run in parallel in their own worktrees (Go needs no `.build`).

Disk rule. Before each Swift task the controller runs `df -h /System/Volumes/Data`. At **10 GB free or more** it goes on. Below 10 GB it may remove, in this order and nothing else: (1) the Go lane worktrees of this plan already merged into the feature branch (through `watchtower workbench cleanup --apply` for this session); (2) the phone's simulator build products for this worktree (`xcodebuild … clean` through `make mobile-*`'s DerivedData path, never `~/Library/Developer/Xcode/DerivedData` as a whole). It never deletes any `.build` (CLAUDE.md cache hygiene), another session's worktree, or anything outside this plan. If still below 10 GB, it stops the Swift lanes, keeps the Go lanes going, and files one `ask_owner` (`kind: check`) asking the owner to free space, naming the free space measured; Swift work resumes after the answer. Each lane still needs its own worktree; warm `.build` with `cp -c`. One file belongs to one lane: `workbench_asks.go` is owned only by G-core (Tasks 1, 2), `owner_ask.go` only by G-hub, and the Kit fixture folder only by G-hub (Task 4) and S-phone (Task 10, sequential).

---

### Task 1: The rule, the answers fixtures and every Go caller

**Depends on:** none
**Review checklist:** `docs/review/review-rules.md` §§2, 6, 7, 8, 9 and "Go ↔ Swift dual-path contracts"

**Files:**
- Modify: `internal/asks/answer.go` (`ValidateAnswer`, around :115), `internal/asks/render.go` (`Render` :17, `RenderStored` :156)
- Modify: `internal/asks/answer_test.go` (`answerFixture` gains `DocType string \`json:"doc_type"\``; `checkAnswer` passes it), `internal/asks/render_test.go` (if it loads fixtures itself, it passes `doc_type`)
- Create: `internal/asks/testdata/answers/valid_review_questions_no_verdict.json`, `valid_review_questions_changes.json`, `invalid_review_questions_spec_no_verdict.json`, `invalid_review_questions_unanswered_no_verdict.json` (the table in spec §2)
- Create: `internal/asks/testdata/render/valid_review_questions_no_verdict.txt` and `valid_review_questions_changes.txt` (via `-update`), and `internal/asks/testdata/lines/review_answered.json`
- Modify: `internal/asks/testdata/README.md` (the `answers/*.json` bullet: optional `doc_type`, absent = `""`)
- Modify callers: `internal/tools/workbench_asks.go:667` (`a.DocType`), `internal/hub/actions/handlers/ask.go` (`answerProblem` :306 gains `docType`; call site :101 passes `ask.DocType`), `internal/automations/sdk_ask.go:196` (`row.DocType`), `internal/watchmanact/answer_map.go:70` (`""`), `internal/specreview/inputs.go:354,406,584` (`a.DocType` / `prev.DocType`), `internal/sessionfeed/read.go:31` (`a.DocType`)
- Test: `internal/asks/answer_test.go`, `internal/tools/workbench_asks_test.go`, `internal/hub/actions/handlers/ask_test.go`, `internal/specreview/inputs_test.go` (or the file that tests `inputs.asks`)

**Interfaces (produces):**
- `func VerdictOptional(kind, docType string, p Payload) bool` in `internal/asks/answer.go`
- `func ValidateAnswer(kind, docType string, p Payload, a Answer) error`. The review case becomes `kind == KindReview && a.Verdict == "" && !VerdictOptional(kind, docType, p)`.
- `func RenderStored(kind, docType, payloadJSON, answerJSON string) (string, Answer, error)`
- `Render(kind string, p Payload, a Answer) string`. The signature is unchanged. When `kind == KindReview` and `a.Verdict == ""`, it writes no `Verdict:` section.
- Fixture key `doc_type` (string, optional) in `testdata/answers/*.json`. Task 7 reads it.

- [ ] **Step 1: Write the fixtures and the failing tests**
  - The four answers fixtures follow spec §2's table. `valid_review_questions_no_verdict`: `doc_type: other`, 2 questions, both answered, `verdict: ""`, one comment with a non-blank body. `valid_review_questions_changes`: `doc_type: other`, 2 questions answered, `verdict: changes`, a note. `invalid_review_questions_spec_no_verdict`: `doc_type: spec`, 1 question answered, no verdict, `error: "verdict: required for a review"`. `invalid_review_questions_unanswered_no_verdict`: `doc_type: other`, 2 questions with only `"1"` answered, `error: "answers: question \"2\" has no answer"`. Write `canonical` as Go's `json.Marshal` of the parsed answer (`"verdict":""` stays in it, because `Answer.Verdict` has no `omitempty`).
  - `lines/review_answered.json`: `{"id": 9, "kind": "review", "answer": {…no verdict…}, "line": "Ask #9 answered (review: answered) — read it with get_ask 9 using the watchtower-workbench skill."}`
  - `TestVerdictOptional` (table) in `answer_test.go`:
    - review + 1 question + `other` → true
    - review + 1 question + `''` → true
    - review + 1 question + `spec` → false
    - review + 1 question + `plan` → false
    - review + no questions + `other` → false
    - question + questions + `''` → false
    - check → false
  - `TestValidateAnswerVerdictOnAVerdictOptionalReview`: the `approved` and `changes` verdicts still pass; the verdict `maybe` is refused by `ParseAnswer` as today.
  - `TestRenderGolden` picks the new valid fixtures up automatically. `TestRenderOmitsTheVerdictLineWhenThereIsNone`: the output of `valid_review_questions_no_verdict` has no line starting `Verdict:`.
- [ ] **Step 2: Run and confirm the failures.** `go test ./internal/asks > /tmp/t1.log 2>&1; echo "exit=$?"`. Expect: compile errors (`VerdictOptional` undefined) or fixture mismatches.
- [ ] **Step 3: Implement** the three signatures above in `internal/asks`. Then regenerate the goldens with `go test ./internal/asks -run TestRenderGolden -update`. Read the regenerated `.txt` and confirm it has no `Verdict:` line.
- [ ] **Step 4: Update every caller** in the Files list so it passes the row's `DocType` (`answer_map.go` passes `""`). Mechanical change: no logic moves.
- [ ] **Step 5: Caller tests**
  - `TestGetAskReadsAVerdictlessReviewAnswer` (`internal/tools`): file a review ask with `doc_path`, `doc_type: other` and 2 questions; store a verdict-less answer through the DB; call `get_ask`. Expect: no error; `answer.verdict == ""`; `answer_text` holds both questions' picks and the comment, and contains no `Verdict:`.
  - `TestAVerdictlessAnswerToASpecReviewIsInvalidAnswer` (`handlers`): a review with `doc_type: spec` and one question, answered from the phone with no verdict. Expect: `failed` with `invalid_answer` and message `verdict: required for a review`; the ask is still `open`.
  - `TestAVerdictlessPhoneAnswerToAVerdictOptionalReviewIsStored` (`handlers`): the same ask with `doc_type: other` → applied; the stored answer has `"verdict":""`.
  - `TestAVerdictlessPhoneAnswerAfterTheMacsIsNotOpen` (`handlers`): copy the shape of `TestAnAskAnsweredOnTheMacIsNotOpen`, on a verdict-optional review. Expect: `ask_not_open`; the Mac's stored answer is unchanged.
  - `TestInputsKeepAVerdictlessReviewAsk` (`internal/specreview`): the session of a spec under review also has an answered `other` review with questions and no verdict. The author inputs contain its rendered text, and no `ask #N left out` note.
- [ ] **Step 6: Verify.** `go test ./internal/asks ./internal/tools ./internal/hub/actions/handlers ./internal/automations ./internal/watchmanact ./internal/specreview ./internal/sessionfeed > /tmp/t1.log 2>&1; echo "exit=$?"` → exit=0. Then `make lint-diff`.
- [ ] **Step 7: Commit** with `feat(asks): a review with questions is verdict-optional unless spec/plan (#1260)`.

---

### Task 2: `ask_owner` texts and the long-summary hint

**Depends on:** Task 1 (same file `internal/tools/workbench_asks.go`)
**Review checklist:** §§3, 6, 7; DEV-06 in `docs/inventory/dev-surface.md` (texts only, the tool set is unchanged)

**Files:**
- Modify: `internal/tools/workbench_asks.go`: the `askOwnerArgs` tags `kind` (:259), `summary` (:261), `questions` (:263) and `doc_type` (:267); `Description` (:301); `Validate` hook (:322); handler (:432)
- Test: `internal/tools/workbench_asks_test.go`, `internal/specreview/specreview_test.go`

**Interfaces:**
- `func withReviewRouteHint(err error) error` (unexported, in `workbench_asks.go`). If `err.Error() == "summary: at most 2000 characters"`, it returns that text followed by ` — put the long context in a .md file of this folder and file kind review with doc_path, doc_type other and questions`. Otherwise it returns `err` unchanged. Both `asks.Validate` call sites wrap their error with it before building `ValidationError`. `asks.Validate` itself does not change, because automations and chat escalation share it.

- [ ] **Step 1: Failing tests**
  - `TestAskOwnerLongSummaryNamesTheReviewRoute`: a 2001-rune summary is refused with exactly `summary: at most 2000 characters — put the long context in a .md file of this folder and file kind review with doc_path, doc_type other and questions`, both through the tool's `Validate` and through the handler. No row and no audit row is written.
  - `TestAskOwnerSchemaTeachesTheReviewRoute`: the `ask_owner` input schema's `kind`, `summary`, `questions` and `doc_type` descriptions, and the tool `Description`, equal spec §7's strings byte for byte.
  - `TestClassifyDocTakesASpecsPathAsSpec` (`internal/specreview`): `ClassifyDoc("", "docs/superpowers/specs/decision.md") == Spec` and `ClassifyDoc("other", "docs/superpowers/specs/decision.md") == Other`. This pins today's behaviour, so it passes at once. That is expected.
- [ ] **Step 2: Run them** with `go test ./internal/tools -run 'TestAskOwnerLongSummary|TestAskOwnerSchema'`. They fail on the texts.
- [ ] **Step 3: Implement.** Paste the spec §7 strings verbatim into the four tags and the description. Add `withReviewRouteHint`.
- [ ] **Step 4: Verify.** `go test ./internal/tools ./internal/specreview > /tmp/t2.log 2>&1; echo "exit=$?"`, then `make lint-diff`. If a golden of tool schemas exists (`grep -rn "ask_owner" internal/mcp/testdata cmd/testdata`), regenerate it with its `-update` flag and name it in the commit.
- [ ] **Step 5: Commit** with `feat(tools): ask_owner teaches the review-with-questions route (#1260)`.

---

### Task 3: Workbench skill pack v27

**Depends on:** none
**Review checklist:** §§6, 8; DEV-04 in `docs/inventory/dev-surface.md` (follow commit `d7fe7bb71`'s v26 diff exactly)

**Files:**
- Create: `internal/devpack/testdata/watchtower-workbench-v26.md`, a byte-for-byte copy of today's `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md`. Copy it *before* any edit (`cp`, then confirm with `cmp`).
- Modify: `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md`: marker `x-watchtower-pack: v26` → `v27`, plus the three edits of spec §7
- Modify: `internal/devpack/methodology.go`: add the `v26CoreSHA256` constant (the `shasum -a 256` of the fixture); the comment "v10 … v25" / "-v25.md" → "v26"; `adoptShippedSingleFile`'s comment and digest list gain `v26CoreSHA256`
- Modify: `internal/devpack/workbench_methodology_test.go`: `TestShippedCoreDigestsAreTheFixtures` map, `TestInstallWorkbench_AdoptsTheShippedSingleFileWithoutASidecar` list
- Modify: `internal/devpack/workbench_test.go`: the marker test expects `v27` and its comment gains `v27: board #1260, a decision with long context is a review with questions`; the every-previous-version loop (v1..v26 → v27) and `assertUpgradeLayout`'s `splitCore` list gain `-v26.md`; new test below
- Modify: `docs/inventory/dev-surface.md`: a history line at the top of the list, `- 2026-12-11 (board #1260): marker bump only — the workbench skill is pack **v27**: …` (what the three edits teach; the v26 text joins `v26CoreSHA256` and the DEV-04 fixtures; no tool, contract or guard changed; the watchtower-flow preset is unchanged)

**SKILL.md edits (verbatim from spec §7):**
1. Line 29 (`ask_owner` bullet): after `or a decision (\`kind: question\`, \`questions\`, each with two to four options),` insert `` or a decision that needs a document (`kind: review`, `doc_path`, `doc_type: other` and `questions`),``.
2. Line 86 (**When to ask**): after `a decision with no sensible default (\`kind: question\`);` insert the spec's sentence that begins `` a decision whose context does not fit the 2000-character summary — `` and ends `` gets the independent reviewer and needs Approve);``.
3. Line 93 (**The answer**): after `an approved review lets you build on the document (…);` insert `` a review with questions answered without a verdict is a decision: act on the answers (and on any comments and the note) as on a question's;``.

- [ ] **Step 1: Copy the fixture and write the failing test** `TestWorkbenchSkillV27_DecisionWithLongContext`. It checks that the skill body contains each of these three strings: `` or a decision that needs a document (`kind: review`, `doc_path`, `doc_type: other` and `questions`)``, `a decision whose context does not fit the 2000-character summary`, and `a review with questions answered without a verdict is a decision`.
- [ ] **Step 2: Make the edits, the marker bump and the digest plumbing.**
- [ ] **Step 3: Verify.** `go test ./internal/devpack > /tmp/t3.log 2>&1; echo "exit=$?"`, then `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(devpack): workbench skill v27, a decision with long context is a review with questions (#1260)`.

---

### Task 4: Hub slice `verdict_optional` and its Kit fixture

**Depends on:** Task 1 (`asks.VerdictOptional`)
**Review checklist:** §§6, 7, 8; "Go ↔ Swift dual-path contracts"

**Files:**
- Modify: `internal/hub/slices/sources/owner_ask.go`: `askRow` gains `docType string`; the SELECT (:136) adds `doc_type` and the Scan reads it; `ownerAskPayload` gains `VerdictOptional *bool \`json:"verdict_optional,omitempty"\``; `askPayload` (:187) sets it to `true` only when `isOpen && asks.VerdictOptional(r.kind, r.docType, parsed payload)`. An unreadable payload leaves it nil.
- Modify: `internal/hub/slices/sources/owner_ask_test.go`: add `"verdict_optional"` to `askOptional`
- Modify: `internal/hub/slices/sources/alert_helpers_test.go`: `askSpec` gains `docType string`, which `seedAsk` writes
- Create: `WatchtowerKit/Tests/Fixtures/workbench/owner_ask_review_questions.json`. Base it on `owner_ask_review.json`, with a payload of 2 questions and `"verdict_optional": true`.

**Interfaces (produces):** slice key `verdict_optional: true`, present only on an open verdict-optional review and absent everywhere else. Task 10 decodes it.

- [ ] **Step 1: Failing tests**
  - `TestOwnerAskSliceCarriesVerdictOptional`. Each case seeds asks in one workbench. The open review with 2 questions and `doc_type other` → `verdict_optional == true`. Open review + questions + `''` → true. Open review + questions + `spec` → key absent. Open review without questions + `other` → absent. The same verdict-optional review once answered (closed) → absent. An open question ask → absent.
  - `TestOwnerAskReviewWithQuestionsMatchesTheKitFixture`: `assertKitKeys(t, payload, "owner_ask_review_questions.json", askOptional...)`, and the fixture's `verdict_optional` is `true`.
  - The existing `TestOwnerAskReviewAndClosedCheckMatchTheKitFixtures` and `TestOwnerAskOpenQuestionMatchesTheKitFixture` stay unchanged and green.
- [ ] **Step 2: Run and see them fail.** Then implement.
- [ ] **Step 3: Verify.** `go test ./internal/hub/slices/... > /tmp/t4.log 2>&1; echo "exit=$?"`, then `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(hub): owner_ask slice carries verdict_optional (#1260)`.

---

### Task 5: Watchman twin parks the two review shapes

**Depends on:** Task 1
**Review checklist:** §§2, 6, 7, 8; WATCHMAN entries in the inventory file `docs/inventory/README.md` maps `internal/watchmanact` to

**Files:**
- Modify: `internal/watchmanact/twin_review.go`. Add two reason constants next to the others (:78–86):
  - `reasonDocContextUnread = "the decision's context is in a document the twin does not read"`
  - `reasonReviewQuestionsOwners = "the review's questions are the owner's"`

  In `decideReviewDoc` (:172), as its **first** step — before `readSpecReview`, the `reviewBusy(row)` deferral, `reviewFindings` and `decide` (a review with `doc_type other` has no spec review, and a failing spec-review read must not turn a rule park into a fail-and-retry):
  - verdict-optional ask (`asks.VerdictOptional(asks.KindReview, j.ask.DocType, p)`) → `j.park(ctx, reasonDocContextUnread)`; return.
  - else if `len(p.Questions) > 0` (a spec/plan review with questions) → `j.park(ctx, reasonReviewQuestionsOwners)`; return.

  `j.park` on a `review_doc` item already goes through `loopReopened` and `finishParked`, which write nothing to the ask. Test case `TestTwinParksBeforeReadingTheSpecReview`: with a spec-review reader stub that returns an error (not NotFound), a verdict-optional review still parks with `reasonDocContextUnread` and the item is not failed.
- Test: `internal/watchmanact/twin_review_test.go`

- [ ] **Step 1: Failing tests** (`newTwinEnv`; `e.fileAsk(asks.KindReview, …, "review_doc")`, then set `doc_type` with an UPDATE)
  - `TestTwinParksAVerdictOptionalReview`: `doc_type other`, 2 questions. Expect: the item is `done`, `outcome parked`, `park_reason` = `reasonDocContextUnread`; the ask is still `open`, `answer` empty; no model call (the fake decider counts 0).
  - `TestTwinParksASpecReviewWithQuestions`: `doc_type spec`, 1 question, the spec review `done`. Expect: parked with `reasonReviewQuestionsOwners`; the ask is untouched; no marks written; no model call.
  - The existing `TestTwin_ReviewDocWritesVerdictAndMarksInOneTx` (spec without questions) is unchanged.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `go test ./internal/watchmanact > /tmp/t5.log 2>&1; echo "exit=$?"`, then `make lint-diff`.
- [ ] **Step 4: Commit** with `fix(watchman): twin parks a verdict-optional review and a spec review with questions (#1260)`.

---

### Task 6: Watchman learning and backtest

**Depends on:** Task 1
**Review checklist:** §§2, 6, 7; WATCHMAN-03 (sources) in the Watchman inventory file

**Files:**
- Modify: `internal/watchman/source_asks.go` (`askPrecedent`, the `case asks.KindReview` at :85). If `answer.Verdict == ""`, the ask becomes a question precedent and is no longer an error:
  - `Situation = joinNonEmpty("\n", doc, AskSituation(r.Title, r.Summary, r.Changes, payload.Questions))`, where `doc` is today's `"Review of <doc_path> (<doc_type>)"`
  - `Choice, OwnerWords = questionChoice(payload.Questions, answer.Answers)`, then `OwnerWords = joinNonEmpty("\n", OwnerWords, commentsText(answer.Comments), answer.Note)`
  - `Category` is left `""` (the labeller decides, as for questions)
  - `IsDecision = &true, Parked = &true`, so `db.WatchmanBacktestCandidates` (`COALESCE(parked,0)=0`) never hides it, while retrieval still sees it. This is how "the backtest leaves them out" is done (see Spec deviations): there is no skipped counter; these rows are simply not candidates and do not appear in the backtest report. `parked` thereby also means "not a backtest candidate" for these rows; `flags_at` is set on insert, so the flag re-check never revisits them. `docs/features/watchman.md` (Task 12) states both.

  A review with a verdict is unchanged.
- Modify: `internal/watchman/backtest.go` `askOptions` (:455): for a review whose precedent `Choice` is not `approved`/`changes`, return nil. This is a defensive branch; `backtestOptions` already drops a non-matching choice.
- Test: `internal/watchman/source_asks_test.go`, `internal/watchman/backtest_test.go`

- [ ] **Step 1: Failing tests**
  - `TestAVerdictlessReviewIsAQuestionPrecedent`: an answered `review`, `doc_type other`, 2 questions, no verdict, one comment and a note. Expect: one precedent, `ok == true`, no error; `Situation` starts with `Review of <path> (other)` and contains both questions with their options; `Choice` is the picks as `questionChoice` writes them; `OwnerWords` holds the comment body and the note; `Category == ""` before labelling; `IsDecision` and `Parked` are both `true`.
  - `TestAsksSource_MapsRows` (existing) is unchanged: a review with a verdict maps as before.
  - `TestBacktestSkipsAVerdictOptionalReview`: 30 `review_doc` precedents with verdicts plus 5 verdict-less review precedents learned through the source, all in `CategoryReviewDoc`. Expect: `gen.decideIn` has 30 items and none of their situations names the verdict-less asks; the row's `Total` is 30.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `go test ./internal/watchman ./internal/db -run 'Watchman' > /tmp/t6.log 2>&1; echo "exit=$?"`, then `go test ./internal/watchman` and `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(watchman): learn a verdict-less review as a question precedent; backtest leaves it out (#1260)`.

---

### Task 7: Swift Core twin of the rule

**Depends on:** Task 1 (fixtures)
**Review checklist:** "Swift / Desktop conventions" → "Go ↔ Swift dual-path contracts", "Tests"; §§6, 7

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/OwnerAskAnswerRules.swift`: `problem(kind:payload:)` → `problem(kind: OwnerAskKind, docType: String, payload: OwnerAskPayload) -> OwnerAskAnswerProblem?`. The `.verdictRequired` line is guarded by `!OwnerAsk.verdictOptional(kind:docType:payload:)`.
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/OwnerAsk.swift`: add `package static func verdictOptional(kind: OwnerAskKind, docType: String, payload: OwnerAskPayload) -> Bool` and `package var isVerdictOptional: Bool`, both computed from `kind`, `docType` and `payload.questions`.
- Modify callers: `Services/OwnerAskDrafts.swift:70`, `ViewModels/OwnerAsksViewModel.swift:1092`, `ViewModels/SpecReviewModel.swift:569` (each passes `ask.docType`)
- Modify tests: `Tests/Core/OwnerAskAnswerTests.swift` (`testProblemMatchesGoOnEveryAnswersFixture` reads `fixture["doc_type"] as? String ?? ""`; the other call sites pass `docType: ""`), `Tests/Core/OwnerAskAnswerValidationTests.swift:26` (passes `ask.docType`)

- [ ] **Step 1: Failing tests**
  - The fixture loop above picks up the four new fixtures (with the old signature it fails on `valid_review_questions_no_verdict`).
  - `OwnerAskTests.testIsVerdictOptional`: the same seven rows as Go's `TestVerdictOptional`.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `make test-swift FILTER='OwnerAskAnswerTests|OwnerAskAnswerValidationTests|OwnerAskTests|OwnerAsksStructuredAnswerTests|OwnerAskPromptTests' > /tmp/t7.log 2>&1; echo "exit=$?"`. `OwnerAskPromptTests` reads the new `lines/review_answered.json` unchanged. Then `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(desktop): Swift twin of the verdict-optional review rule (#1260)`.

---

### Task 8: Mac drawer answer bar, keys and view model

**Depends on:** Task 7
**Review checklist:** "Swift / Desktop conventions" (all), `docs/design/desktop-style-guide.md`; §§6, 7

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/OwnerAskPresentation.swift`
  - `answerActions(for kind:)` → `answerActions(for ask: OwnerAsk) -> [AnswerAction]`. On an open `ask.isVerdictOptional`, it returns `[AnswerAction(label: "Request changes", verdict: .changes, isPrimary: false), AnswerAction(label: "Send answer", verdict: nil, isPrimary: true)]`. Every other ask gets today's list for its kind.
  - `keyAction(for:shift:)` reads `answerActions(for: ask)`. `keyLabel` is unchanged.
  - New `package static func draft(_ draft: OwnerAskDraft, for ask: OwnerAsk, with action: AnswerAction) -> OwnerAskDraft`. On a review it sets `draft.verdict = action.verdict` (nil included). On other kinds it leaves the draft unchanged. `canAnswer` and `blocker` use it instead of `if let verdict`.
- Modify: `WatchtowerDesktop/Sources/ViewModels/OwnerAsksViewModel.swift`: `press(_:on:)` (:1017) on a review first writes `action.verdict` (nil included) into the stored draft through `editDraft`, then answers. `answer(_:verdict:)` keeps its signature.
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/Asks/OwnerAskAnswerBar.swift:25`, which calls `answerActions(for: ask)`. The `ForEach` `id: \.verdict` stays unique (`.changes` / `nil`).
- Modify: `WatchtowerDesktop/Tests/OwnerAskViewsTests.swift:254`, which calls `answerActions(for: shown)`.
- Test: `Tests/Core/OwnerAskPresentationTests.swift`, `Tests/OwnerAsksViewModelTests.swift`

- [ ] **Step 1: Failing tests**
  - `OwnerAskPresentationTests.testAnswerActionsOnAVerdictOptionalReview`: labels `["Request changes", "Send answer"]`, verdicts `[.changes, nil]`, primary last. A `spec` review with questions and an `other` review without questions → `["Request changes", "Approve"]`.
  - `testKeyActionOnAVerdictOptionalReview`: ⌘↩ (`shift: false`) → "Send answer"; ⌘⇧↩ → "Request changes"; on a plain review ⌘↩ → "Approve"; on a check → "Send"; on a question → "Answer".
  - `testBlockerOnAVerdictOptionalReviewNamesUnansweredQuestions`: one question open → "Answer every question", for both actions. Every question answered → nil.
  - `OwnerAsksViewModelTests.testSendAnswerWritesNoVerdict`: press "Send answer" with every question answered. The stored answer's JSON holds `"verdict":""` (both encoders always write the key; an absent key is never expected), and it decodes to no verdict. `problem(kind:docType:payload:)` returns nil. The answer goes down the delivery path as today.
  - `testSendAnswerOffUntilEveryQuestionAnswered`: `press` returns nil and writes nothing while a question is open.
  - `testSendAnswerClearsAStaleVerdict`: the draft holds `.changes` from an earlier press. "Send answer" stores `verdict == nil`.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `make test-swift FILTER='OwnerAskPresentationTests|OwnerAsksViewModelTests|OwnerAskViewsTests|OwnerAskKeysTests|OwnerAsksStructuredAnswerTests' > /tmp/t8.log 2>&1; echo "exit=$?"`, then `make lint-diff`. **Required:** render the drawer of a verdict-optional review (open with nothing picked, and all picked) in light and dark with `make desktop-shots DESKTOP_SHOTS=<scratch dir>` (add the fixture to `DesignShotsTests` and keep it), compare against mockups M1/M2 (`docs/design/mockups/review-questions-without-verdict/index.html`) and the style guide, and attach the shots to the task's done comment.
- [ ] **Step 4: Commit** with `feat(desktop): Send answer on a review with questions (#1260)`.

---

### Task 9: Mac closed asks list shows the picks

**Depends on:** none (same lane as 7/8)
**Review checklist:** "Swift / Desktop conventions" → "Tests"; §6

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/ClosedAskList.swift`, `outcome(of:replacedBy:)` (:139). In `case .review` with `answer.verdict == nil`, the parts become: the picks in question order joined with `"; "` (the same code as the `.question` branch, extracted into `private static func picks(_ ask: OwnerAsk, _ answer: OwnerAskAnswer) -> String`), then `Copy.comments(n)`, then the quoted one-line note, all joined with `" · "`. Empty parts are dropped.
- Test: `WatchtowerDesktop/Tests/Core/ClosedAskListModelTests.swift`

- [ ] **Step 1: Failing test** `testDetailOfAVerdictlessReview`: 2 questions answered `"B"` and Other `"none fits"`, 1 comment, note `"go"`. Expect: `B; none fits · 1 comment · “go”`. The existing `testDetailOfAReview` (with a verdict) is unchanged.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `make test-swift FILTER='ClosedAskListModelTests|ClosedAskListCopyTests' > /tmp/t9.log 2>&1; echo "exit=$?"`, then `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(desktop): closed asks list shows the picks of a verdict-less review (#1260)`.

---

### Task 10: Kit model decodes `verdict_optional`

**Depends on:** Task 4 (fixture `owner_ask_review_questions.json`)
**Review checklist:** "Go ↔ Swift dual-path contracts", "Tests"

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/OwnerAsk.swift`: `public let verdictOptional: Bool? // swiftlint:disable:this discouraged_optional_boolean`; `CodingKeys` gains `verdictOptional`; `init(from:)` uses `decodeIfPresent`; any memberwise `init` gains `verdictOptional: Bool? = nil`.
- Modify: `WatchtowerKit/Tests/WatchtowerKitTests/WorkbenchMirrorFixtureTests.swift`: `allFixtures` and `decodeAny` gain `owner_ask_review_questions`.

- [ ] **Step 1: Failing tests**
  - `testAReviewWithQuestionsDecodesVerdictOptional`: the `owner_ask_review_questions` fixture decodes with `verdictOptional == true`.
  - `testAnAskWithoutVerdictOptionalDecodesNil`: `owner_ask_review` decodes with `verdictOptional == nil`.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `make kit-test FILTER='WorkbenchMirrorFixtureTests|OwnerAskDecodingTests' > /tmp/t10.log 2>&1; echo "exit=$?"`, then `make lint-diff`.
- [ ] **Step 4: Commit** with `feat(kit): OwnerAsk.verdictOptional (#1260)`.

---

### Task 11: iPhone review bar: Request changes + Send answer

**Depends on:** Task 10
**Review checklist:** "Swift / Desktop conventions" (lifecycle, tests); §§6, 7

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Asks/AskDraft.swift:73` (`isAnswerable`). The review-verdict line becomes `if ask.kind == .review && answer.verdict == nil && ask.verdictOptional != true { return false }`.
- Modify: `WatchtowerMobile/Sources/Features/Asks/AskFormModel.swift`. Add `let isVerdictOptional: Bool` (= `ask.kind == .review && ask.verdictOptional == true`) and `let reviewPrimaryTitle: String` (`AskText.send` when verdict-optional, else `AskText.approve`). `canSendVerdict`/`canRequestChanges`/`requestChangesHint` are unchanged (Request changes still means: every question answered, plus a note or a comment). Add `let canSendReviewPrimary: Bool`, which is `canSend` when verdict-optional and `canSendVerdict` otherwise.
- Modify: `WatchtowerMobile/Sources/Features/Asks/AskViewModel.swift`. `review(_ verdict: OwnerAskAnswer.Verdict, _ ask:)` → `review(_ verdict: OwnerAskAnswer.Verdict?, _ ask: OwnerAsk)`. It writes the verdict, nil included, into the draft, then sends. **Send answer** calls `review(nil, ask)`.
- Modify: `WatchtowerMobile/Sources/Features/Asks/AskView.swift`. In `AskSendBar.verdictButtons` (:355), the prominent button shows `form.reviewPrimaryTitle`, is disabled by `!form.canSendReviewPrimary`, and sends `form.isVerdictOptional ? nil : .approved`. Update the bar's doc comments.
- Test: `WatchtowerMobile/Tests/AskFormTests.swift`

- [ ] **Step 1: Failing tests**
  - `testVerdictOptionalReviewIsAnswerableWithoutAVerdict`: `verdictOptional == true`, every question answered, no verdict → `isAnswerable` true; one question open → false.
  - `testAnAskWithoutVerdictOptionalNeedsAVerdict`: the same ask with `verdictOptional == nil` → `isAnswerable` without a verdict is false; the bar title is "Approve".
  - `testVerdictOptionalReviewBarOffersSendAnswer`: `reviewPrimaryTitle == "Send answer"`; `canSendReviewPrimary` follows `canSend`; Request changes still needs a note or a comment (`requestChangesHint` == `AskText.requestChangesNeedsWords`).
  - `testSendAnswerAfterRequestChangesSendsNoVerdict`: the draft verdict is `.changes`; `review(nil, ask)` sends an answer whose `verdict == nil`.
  - The existing `testRequestChangesNeedsANoteOrAComment` and `testAReviewCommentAnchorsOnTheShownTextAndApproveSends` stay green.
- [ ] **Step 2: Implement.** **Step 3: Verify.** `make mobile-test MOBILE_FILTER=AskFormTests > /tmp/t11.log 2>&1; echo "exit=$?"`, then `make lint-diff`. **Required visual check:** add a review-with-questions ask (verdict-optional, open; and the same answered) to the phone screenshot tour's demo data (`make mobile-shots`), render both frames, compare them against mockups P1/P2 and attach them to the task's done comment.
- [ ] **Step 4: Commit** with `feat(mobile): Send answer on a review with questions (#1260)`.

---

### Task 12: Docs

**Depends on:** Tasks 1–11
**Review checklist:** `docs/guide/WRITING.md`; CLAUDE.md "Feature Notes" (a summary changes when a contract does); public repo hygiene

**Files (exact edits from spec §8):**
- `docs/features/workbench.md`, the Owner asks line (:51): `` `ValidateAnswer`: a review needs a verdict `` → `` a review needs a verdict, except a review with questions whose `doc_type` is not spec/plan (`asks.VerdictOptional`, board #1260: Send answer, no verdict) ``. Add one sentence: the phone learns it from the owner-ask slice key `verdict_optional` (set only on an open such review). Add one sentence: `ask_owner`'s long-summary error names the review route, and the skill is v27.
- `docs/features/watchman.md`: the twin parks a verdict-optional review (`the decision's context is in a document the twin does not read`) and a spec/plan review with questions (`the review's questions are the owner's`); learning reads a verdict-less review as a question precedent, stored parked so the backtest leaves it out.
- `docs/features/README.md`: the Watchman summary adds the two park reasons. The Workbench summary does not change.
- `docs/guide/features/workbench/asks.md`: the Review row (:15) gains "A review with questions (a decision with a longer write-up) is answered with **Send answer**; there is nothing to approve."; step 4 (:77) → "**Answer**, **Send**, **Send answer** or **Approve**". The shortcuts line (:130) stays.
- `docs/guide/features/iphone.md:95`: after "**Request changes** needs a comment or note" add "; a review with questions has **Send answer** instead of **Approve**".
- `docs/guide/troubleshooting/workbench-session-or-ask-stuck.md`: add the symptom line from spec §8 verbatim.

- [ ] **Step 1: Edit.** **Step 2: Check.** `make lint-diff` (markdown lint, if configured) and `scripts/leak-check.sh` over the diff. **Step 3: Commit** with `docs: review asks answered without a verdict (#1260)`.

---

## Phase end (controller, once, on `feature/question-ask-doc` after every lane is merged)

```bash
make test > /tmp/gate-go.log 2>&1; echo "exit=$?"
go test ./cmd/... > /tmp/gate-cmd.log 2>&1; echo "exit=$?"
make test-swift > /tmp/gate-swift.log 2>&1; echo "exit=$?"     # Desktop + Kit + interface
make lint-all > /tmp/gate-lint.log 2>&1; echo "exit=$?"        # incl. gen-interface-check
make mobile-test > /tmp/gate-mobile.log 2>&1; echo "exit=$?"
scripts/leak-check.sh > /tmp/gate-leak.log 2>&1; echo "exit=$?"
```

Run every other job in `.github/workflows/*.yml` by its own command, and name in the report any job that cannot run locally. Before the PR into main: run `local-review` / `debate-review`.

---

## Spec deviations (for the controller)

1. **`specreview/inputs.go:354,406` are not "spec/plan only".** `inputs.asks` and `askOwnerWords` render every answered ask of the session and target. A verdict-optional review there is read through `RenderStored`, so it must get `DocType`, or it is "left out". Only `:584` (the previous round of the reviewed spec) is spec/plan only. The plan passes `DocType` at all three and adds `TestInputsKeepAVerdictlessReviewAsk`.
2. **The backtest has no "skipped" count.** Parked kinds are left out by `db.WatchmanBacktestCandidates` (`COALESCE(parked,0)=0`), not counted. The plan stores a verdict-less review precedent with `IsDecision=true, Parked=true` (as `source_permission.go` does for hard-limited permissions), so the precedent stays retrievable and is never hidden. Spec §6's "counted as `skipped`" is read as "left out of the candidates".
3. **"Stored answer has `verdict` absent"** (spec §5.1 `testSendAnswerWritesNoVerdict`) cannot hold. Both encoders always write `"verdict":""` (Go `Answer.Verdict` has no `omitempty`; Swift `encode` writes `verdict?.rawValue ?? ""`; Kit test `testAnEmptyAnswerWritesEveryKey`). The test asserts `"verdict":""`.
4. **The Kit answers loop** (`WorkbenchMirrorFixtureTests.swift:856`) only re-encodes; it never validates. It needs no `doc_type` read. The new fixtures pass through it unchanged.
5. **`AskDraft.swift` is in `WatchtowerMobile/Sources/Features/Asks/`** (line 73), not in the Kit. Spec §9's "new Kit test `testAnAskWithoutVerdictOptionalNeedsAVerdict`" therefore lives in `WatchtowerMobile/Tests/AskFormTests.swift`. The Kit gets only the decode tests (Task 10).
6. **No `ClosedAskListTests` class exists.** The detail tests live in `Tests/Core/ClosedAskListModelTests.swift` (`testDetailOfAReview`, …), so the spec's `ClosedAskListTests.testOutcomeOfAVerdictlessReview` becomes `ClosedAskListModelTests.testDetailOfAVerdictlessReview` (`outcome` is private and reached through `detail`).
7. **The phone has no "bar model".** Spec §5.3 `testVerdictOptionalReviewBarOffersSendAnswer` asserts the new `AskFormModel.reviewPrimaryTitle` / `canSendReviewPrimary` instead.
8. **A stale verdict** in the Mac and phone drafts is not covered by the spec. `OwnerAskPresentation.canAnswer`/`blocker` set a verdict only `if let verdict`, and `answer(_:verdict:)` only writes a non-nil one, so without the plan's change **Send answer** after a refused Request changes would send `changes`. The plan clears the verdict on a review action (Tasks 8 and 11).
9. **Spec §9 row "Twin on a verdict-optional review — answers the questions like a question ask"** contradicts §6 and approved item 7 (the twin parks it). The plan follows §6.
10. **`doc_type` schema text (§7)** says a file under `specs/` or named `*-design.md` is a spec. `ClassifyDoc` also classifies `plans/` as a plan. The text is kept verbatim, since it is owner-approved; this is only a note.
11. **Slice key scope.** §2 says the key is written "when `asks.VerdictOptional` holds"; the §5.3 test says "only on an open review". The plan writes it only on open asks; the phone reads it only there.
12. **Line references checked; minor drift.** `askOwnerArgs` tags are at :260–268 (spec :261–268); `AskDraft.isAnswerable` is at :73 (spec :75). Everything else cited matches today's code.
13. **The phone pages a review's questions** (found in Task 11's review). The phone form shows one question at a time and the review bar had no Next question, so page 2 of any review with more than one question — spec and plan reviews included — was unreachable and the review could not be answered. Every such review now gets Previous / Next question in its bar; spec §5.3 says so.
