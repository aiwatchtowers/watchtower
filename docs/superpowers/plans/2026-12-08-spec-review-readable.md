# Spec review screen — readable chapters, comments, short cards, clear steps, chapter threads — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the spec/plan review screen readable and usable: rendered chapter text with margin comments, cards that say a finding once, step names that say where they go, and **Discuss** on a chapter and on the whole document.

**Architecture:** Swift presentation changes in `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/` and `WatchtowerCore`, reusing the **Read the spec** rendering (`RenderedDocument`, `CommentableDocumentText`, the ask's comment draft) and the 2026-11-08 Discuss threads. One Go change: `findThreadItem` resolves two new item keys (`hd:<hash>`, `doc`).

**Tech Stack:** SwiftUI (macOS 14), GRDB, Go 1.26.

**Spec:** `docs/superpowers/specs/2026-12-08-spec-review-readable-design.md` (approved in ask #2176). Target #2685.

## Global Constraints

- No migration, no change to the reviewer, its prompt, its result format, the loop or `SpecReviewAnswer`.
- `ReviewPhase` keeps its cases `meaning`, `chapters`, `wrapup`; only titles change.
- Step names: **Summary**, **Read by chapter**, **Answer**. Plain review order 1 Summary · 2 Read by chapter · 3 Answer; finished loop 1 Answer · 2 Summary · 3 Read by chapter. Bottom buttons: "Next: Read by chapter →", "Next: Answer →", loop "Back to Answer →".
- Reviewer note hidden only when the whole trimmed note matches `^(D\d+|ask #\d+|#\d+)\.?$`; the hidden id becomes a label on the source quote ("Decisions · D4").
- Chapter thread key: `hd:` + first 12 hex of SHA-256 of the heading trimmed, whitespace runs collapsed to one space, lowercased. Document thread key: `doc`.
- A comment made in a chapter is an `OwnerAskCommentDraft` in the ask's one draft (`asks.editDraft`), anchored against the whole rendered snapshot.
- Desktop style guide (`docs/design/desktop-style-guide.md`) and `docs/review/review-rules.md` "Swift / Desktop conventions" apply; `make lint-swift` in every Swift task (lint-diff is Go-only).
- Public repo: fixtures use sample data only (`acme`, `example.com`).

## Review Focus

1. A chapter whose heading appears twice in the document (e.g. two "Tests" sections): each chapter pane shows its own text, because chapters are matched to rendered headings in order (Go `specreview.Chapters`), never by a first-match lookup; only the Discuss thread is shared (spec §4). Pinned in Task 2 (`testDuplicateHeadingChaptersShowTheirOwnText`) and Task 5 (`TestThreadContext_ChapterKeyDuplicateHeading`).
2. The Intro (`ch:0`, a synthetic "Intro" heading the document does not have) and a plan's `### Task N:` chapters: both come from Go's `Chapters`, matched in order to the full render. Pinned in Task 2 (`testChapterRangesFollowGoOrder`, `testPlanTaskChapters`) and Task 5 (`TestThreadContext_DocKeyListsPlanTasks`).
3. A selection that runs past the chapter's end is impossible in the pane (the slice ends there); a stored comment whose quote spans two chapters shows in both and is sent once. Pinned in Task 2 (`testCrossChapterCommentSentOnce`).
4. A chapter with no text under its heading, whose render has not finished, or whose heading the render cannot place: the folded label stays; opened, a progress view until the render lands, "No text in this section" for an empty one, the excerpt rendered read-only for an unplaced one; no Comment in any of them. Pinned in Task 2 (`testChapterPaneStates`).
5. A closed (answered) ask: chapter comments shown read-only, no Comment on selection. Pinned in Task 2 (`testClosedAskChapterIsReadOnly`).

---

## Dependencies

- Task 1: none. **Gate:** its owner review ask must be approved before Tasks 2, 3, 4, 6 start.
- Task 5: Task 1 approved (spec D6: no logic before the screens are approved). Go only, so it may run in parallel with Tasks 2 and 3.
- Tasks 2, 3: Task 1 approved; independent (Task 2 touches `SpecReviewChaptersView.swift` and new files, Task 3 `SpecReviewFindingCard.swift` and `SpecReviewPresentation`).
- Task 4: Task 3 (both edit `SpecReviewView.swift` and `SpecReviewViewTests.swift`; run after it in the same lane).
- Task 6: Tasks 2 and 5.
- Task 7: all.

### Task 1: Mockups for the owner

**Files:**
- Create: `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+SpecReviewReadableMock.swift`
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift` (append `SpecReviewReadableMockShotFixtures.shots`, next to the `AskExplainItemsMockShotFixtures.shots` line)
- Create: `docs/design/mockups/spec-review-readable/README.md` + PNGs

**Interfaces:** Produces nothing for later tasks; design-only, static sample data, no production view or model changed (pattern: `DesignShotFixtures+AskExplainItemsMock.swift`).

- [ ] **Step 1:** Build `struct SpecReviewReadableMock: View` with `enum Screen { case chapterRendered, chapterComment, chapterRendering, chapterEmpty, cards, cardsLoop, stepsPlain, stepsLoop, chapterThread, documentThread }`, light and dark. Content: a sample spec "Acme: export button" with a Decisions section, a chapter with bold, code span and a list; cards: a Differs with source + anchor quotes, a Major blind spot with a long Russian title in a narrow pane (the owner's screenshot case: chips above, title full width, buttons in one row), an As agreed as one row, an id-only note hidden as "Decisions · D4".
- [ ] **Step 2:** In the background: `make desktop-shots DESKTOP_SHOTS=build/desktop-shots > build/shots.log 2>&1; echo exit=$?`. Expected `exit=0` and 20 `spec-review-readable-*.png` files (10 screens × light/dark) in `build/desktop-shots`.
- [ ] **Step 3:** Copy the PNGs to `docs/design/mockups/spec-review-readable/`, write README (one line per screen, which complaint it answers, link to the spec).
- [ ] **Step 4:** `make lint-swift`; commit `docs(spec-review): readable screen mockups (#2685)`.
- [ ] **Step 5:** `ask_owner` kind `review`, `doc_type: other`, `doc_path` the README. Tasks 2, 3, 4, 6 wait for its approval; apply requested changes to the mockups first.

### Task 2: Rendered chapter text with margin comments

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/SpecReviewChapterText.swift`
- Create: `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/SpecReviewChapterDocument.swift`
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/SpecReviewChaptersView.swift` (remove `SpecReviewExcerpt`, chapter text above the cards)
- Test: `WatchtowerDesktop/Tests/Core/SpecReviewChapterTextTests.swift`, `WatchtowerDesktop/Tests/SpecReviewChapterCommentTests.swift`

**Interfaces:**
- Consumes: the result's chapters in order (`SpecReviewResult.Chapter`: key, heading, `start`/`end` in UTF-8 bytes, cut by Go `specreview.Chapters`: the Intro, `## ` chapters, a plan's `### Task N:`) and the whole snapshot rendered once per ask (`asks.reviewDocuments`, the **Read the spec** render). The chapter's text is a range of that one full render, so selections, anchors and highlights all live in full-document coordinates, exactly as under **Read the spec**.
- Produces (in `WatchtowerCore`):
  - `package enum SpecReviewChapterText`
  - `static func folded(wordCount: Int) -> String` — `"Section text · \(wordCount) words"` (the heading is already the pane's title above it).
  - `static func wordCount(_ excerpt: Substring) -> Int` — whitespace-separated words, Markdown markers not counted as words.
  - `static func ranges(of chapters: [SpecReviewResult.Chapter], in full: RenderedDocument) -> [String: NSRange]` — chapter key → its range in the full render. Walk the chapters in order, matching each (the Intro excepted) to the **next** rendered heading after the previous match whose title equals the chapter heading with Markdown code/emphasis markers stripped and whitespace collapsed; a chapter runs to the next matched chapter's start, or the end. The Intro runs from 0 to the first match. A chapter with no match is left out (sequential matching gives two "Tests" chapters their own ranges).
  - `static func slice(_ full: RenderedDocument, _ range: NSRange) -> RenderedDocument` — text substring; runs clipped and shifted by `-range.location`; headings inside, shifted.
  - `enum PaneState: Equatable { case folded, loading, empty, text(slice: RenderedDocument, range: NSRange), unplaced }` and `static func paneState(expanded: Bool, full: RenderedDocument?, range: NSRange?) -> PaneState` — `folded` while closed; `loading` while `full` is nil; `unplaced` when `range` is nil (the chapter's raw excerpt is shown rendered on its own, read-only, no comments); `empty` when the range holds only its heading line or whitespace; else `text`.
  - Selections are shifted by `range.location` and anchored with `OwnerAskReviewText.anchor(selection:in: full)`; highlights are `OwnerAskReviewText.range(of:in: full)` intersected with `range` and shifted back.
- Produces (Desktop): `struct SpecReviewChapterDocument: View` (`asks: OwnerAsksViewModel`, `ask: OwnerAsk`, `chapter: SpecReviewChapterVM`, `range: NSRange?`) — shows `paneState`; in `text`, `CommentableDocumentText` over the slice plus margin comments for every draft/answer comment whose full-render range intersects `range`; hint "Select text to comment" and Comment only when `isEditable(ask)` (`ask.answer == nil && ask.status == .open`). The synthetic **Other** chapter (`SpecReviewChapterVM.otherKey`, findings outside every chapter) gets no text pane at all.

- [ ] **Step 1: Failing core tests** in `SpecReviewChapterTextTests` (fixtures: a markdown snapshot and its Go-cut chapters written out by hand with byte offsets):
  - `testFoldedLabel` — `folded(wordCount: 240) == "Section text · 240 words"`; `wordCount("**Target:** board `#2`") == 3`.
  - `testChapterPaneStates` — closed → `.folded`; nil full → `.loading`; nil range → `.unplaced`; a range holding only `## A` → `.empty`; else `.text`.
  - `testChapterRangesFollowGoOrder` — chapters Intro, A, ``1. The recipe: `inputs:` ``, B: each range starts at its rendered heading (the Intro at 0) and ends at the next one's start.
  - `testDuplicateHeadingChaptersShowTheirOwnText` — two "Tests" chapters with different text get two disjoint ranges, each holding its own text.
  - `testPlanTaskChapters` — a plan with `### Task 1:` / `### Task 2:` chapters gets one range per task.
  - `testChapterAnchorIsTheReadTheSpecAnchor` — a selection in chapter B's slice, shifted by B's range, gives an anchor equal (`==`) to the one `OwnerAskReviewText.anchor(selection:in: full)` gives for the same full-render range, and `range(of:in: full)` returns that exact range (place, not just text) — also when the same quote occurs in chapter A.
  - `testUnmatchedChapterIsUnplaced` — a chapter whose heading the render does not have is left out of `ranges`.
- [ ] **Step 2:** `make test-swift FILTER=SpecReviewChapterTextTests` → FAIL (type missing).
- [ ] **Step 3:** Implement `SpecReviewChapterText`.
- [ ] **Step 4:** Same command → PASS.
- [ ] **Step 5: Failing view-model tests** in `SpecReviewChapterCommentTests` (the `OwnerAsksViewModel` harness of `SpecReviewModelTests`):
  - `testChapterCommentLandsInAskDraft` — after `asks.editDraft` with an anchor from `SpecReviewChapterText.anchor`, the draft has 1 comment that `OwnerAskReviewText.range(of:in:)` places in the full rendered snapshot (so **Read the spec** shows it).
  - `testChapterCommentIsInTheAnswer` — `SpecReviewAnswer` output contains its body once.
  - `testCrossChapterCommentSentOnce` — a draft comment (made under Read the spec) whose quote spans A's end and B's start: the answer lists it once.
  - `testClosedAskChapterIsReadOnly` — `isEditable` false for an answered ask.
- [ ] **Step 6:** Run, FAIL; implement `SpecReviewChapterDocument`; compute `ranges` once per rendered ask in `SpecReviewChaptersView` and pass each chapter its range; wire it above the findings (not for **Other**); delete `SpecReviewExcerpt`.
- [ ] **Step 7:** `make test-swift FILTER='SpecReviewChapterTextTests|SpecReviewChapterCommentTests|SpecReviewModelTests|SpecReviewViewTests'` → PASS; `make lint-swift` clean.
- [ ] **Step 8:** Commit `feat(spec-review): rendered chapter text with margin comments (#2685)`.

### Task 3: Cards say it once

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/SpecReviewFindingCard.swift`, `SpecReviewView.swift` (`SpecReviewPresentation`)
- Test: `WatchtowerDesktop/Tests/SpecReviewViewTests.swift`

**Interfaces:**
- Produces on `SpecReviewPresentation`:
  - `static func cardQuotes(for finding: SpecReviewChapterFinding) -> [(label: String, quote: String)]` — the anchor quote first (label "The document says" or "The document says · <heading>"); the source quote added only when its text differs from the anchor's; for an agreement with no anchor, the source alone.
  - `static func reviewerNote(_ note: String) -> (shown: String?, refLabel: String?)` — id-only note → `(nil, "D4")` (trailing dot dropped); else `(note, nil)`; empty → `(nil, nil)`.
  - `static func isCompact(_ finding: SpecReviewChapterFinding) -> Bool` — true for an agreement with status `as_agreed`.
- Consumes: `sourceLabel(_:)` (unchanged). The ref label goes on the **first** quote `cardQuotes` returns (`"<label> · D4"`), so it survives when the source quote is dropped as equal to the anchor's.

- [ ] **Step 1: Failing tests** in `SpecReviewViewTests`:
  - `testReviewerNoteIdOnlyIsHidden` — `"D4."` → `(nil, "D4")`; `"ask #12"` → `(nil, "ask #12")`; `"#7"` → `(nil, "#7")`.
  - `testReviewerNoteWithWordsStays` — `"D4 says the values are not hashed"` → shown; a note equal to the card title → shown.
  - `testDiffersCardKeepsBothQuotes` — source quote ≠ anchor quote → 2 quotes, anchor first.
  - `testSameQuoteShownOnce` — source quote == anchor quote → 1; with an id-only note `"D4."` that one quote's label ends with `" · D4"`.
  - `testCardHeadPutsChipsAboveTitle` — `SpecReviewPresentation.cardHeadLayout` (a static constant the card reads: `.chipsAbove`) is `.chipsAbove`; the shot in Task 1 is the visual check.
  - `testAsAgreedIsCompactAndHasNoFixInLoop` — `isCompact` true; `SpecReviewCardActions` (existing) for an As agreed card with `commentOnly: true` has no `.fix`.
- [ ] **Step 2:** `make test-swift FILTER=SpecReviewViewTests` → FAIL.
- [ ] **Step 3:** Implement the three functions; rebuild `SpecReviewFindingCard.body` on them: chips on their own line, the title below at full width (`SpecReviewCheckCard` the same), the buttons in one flow row (`SpecReviewMarkControls`; the DesignKit flow layout if there is one, else SwiftUI `Layout`), the chapter list in `SpecReviewChaptersView` capped at `PaneWidth.sideListIdeal`; compact As agreed row (chips, text, Discuss, Not useful, a disclosure for its quotes); the loop's `commentOnly` branch no longer gives Fix to As agreed.
- [ ] **Step 4:** Same command → PASS (existing `sourceLabel` and `nextStep` asserts unchanged); `make lint-swift`.
- [ ] **Step 5:** Commit `feat(spec-review): cards state a finding once (#2685)`.

### Task 4: Step names and the picker

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/SpecReviewView.swift`
- Test: `WatchtowerDesktop/Tests/SpecReviewViewTests.swift`

**Interfaces:**
- Produces: `static func phases(loop: Bool) -> [(phase: ReviewPhase, title: String)]` replacing `loopPhases` — plain `[(.meaning,"1 Summary"),(.chapters,"2 Read by chapter"),(.wrapup,"3 Answer")]`, loop `[(.wrapup,"1 Answer"),(.meaning,"2 Summary"),(.chapters,"3 Read by chapter")]`. `nextStep` titles per Global Constraints.

- [ ] **Step 1: Failing tests:** `testPhasesPlainOrderAndTitles`, `testPhasesLoopOrderAndTitles`, `testNextStepTitles` (plain: meaning → "Next: Read by chapter →", chapters → "Next: Answer →"; loop: chapters → "Back to Answer →"; the existing phase asserts stay).
- [ ] **Step 2:** Run `make test-swift FILTER=SpecReviewViewTests` → FAIL.
- [ ] **Step 3:** Implement; show `KitSegmentedPicker` over `phases(loop:)` in the plain flow too (same placement as `loopBody`); grep the Sources for other "Wrap-up"/"Meaning"/"Decide" user-facing step strings and rename them.
- [ ] **Step 4:** PASS; `make lint-swift`; commit `feat(spec-review): steps named for what you do there (#2685)`.

### Task 5: Go — `hd:` and `doc` thread keys

**Files:**
- Modify: `internal/specreview/thread.go`
- Create: `internal/specreview/testdata/chapter_keys.json`
- Modify: `internal/specreview/testdata/thread_keys.json` (add `{"workbench_id": 2, "root_ask_id": 8, "item_key": "hd:<hash of a fixture heading>", ...}` and `{"workbench_id": 2, "root_ask_id": 8, "item_key": "doc", "context_id": "2:8:doc"}`; Go `TestThreadContextID_Fixture` and Swift `SpecReviewThreadQueriesTests` both read it)
- Test: `internal/specreview/thread_test.go`

**Interfaces:**
- Produces: `func ChapterThreadKey(heading string) string`; `const DocumentThreadKey = "doc"`; kinds `KindChapter = "chapter"`, `KindDocument = "document"`. `findThreadItem` checks `DocumentThreadKey` before reading `row.Result`; item JSON for `doc`: `{"path": ask.DocPath, "chapters": [...]}` — the headings of `Chapters(ask.DocSnapshot, docType)` (the same cut the reviewer and the screen use: Intro, `## `, a plan's tasks), so `findThreadItem` takes the ask; for `hd:`: `{"heading": ch.Heading, "text": snapshot[ch.Start:ch.End]}` (bounds clamped).
- `chapter_keys.json`: `[{"heading": "...", "item_key": "hd:..."}]` with at least: plain heading, heading with a code span, heading with extra spaces and capitals (same key as its normalised twin), a Cyrillic heading.

- [ ] **Step 1: Failing tests:**
  - `TestChapterThreadKey_Fixture` — every fixture case.
  - `TestThreadContext_ChapterKeyFollowsHeading` — result with chapters "A","B": key of "B" resolves to "B"; after a re-run whose result inserts "Z" before "B", same key still resolves to "B"; a result where "B" is renamed → `ErrNoSuchItem`.
  - `TestThreadContext_ChapterKeyDuplicateHeading` — two "Tests" chapters → the first, no error.
  - `TestThreadContext_DocKeyWithoutResult` — row `queued`, `Result == ""` → kind `document`, chapters from the snapshot.
  - `TestThreadContext_DocKeyListsPlanTasks` — a plan snapshot with `### Task 1:` / `### Task 2:` → its chapters list both tasks.
- [ ] **Step 2:** `go test ./internal/specreview -run 'ChapterThreadKey|ThreadContext' ` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/specreview ./cmd -run 'SpecReview|ThreadContext|ChapterThreadKey'` → PASS (includes `TestThreadContextID_Fixture`, `TestThreadContext_BlocksAndLookup` unchanged); `make lint-diff` clean.
- [ ] **Step 5:** Commit `feat(specreview): chapter and document thread keys (#2685)`.

### Task 6: Discuss on a chapter and on the document (Swift)

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/SpecReviewThread.swift`, `WatchtowerDesktop/Sources/Services/ChatSurfaces/SpecReviewThreadSurface.swift`, `SpecReviewChaptersView.swift`, `SpecReviewMeaningView.swift`
- Test: `WatchtowerDesktop/Tests/Core/SpecReviewThreadQueriesTests.swift`, `WatchtowerDesktop/Tests/SpecReviewThreadSurfaceTests.swift`

**Interfaces:**
- Consumes: Go's `chapter_keys.json` (Task 5), `SpecReviewCardThreadSection(key:visibility:placeholder:)`.
- Produces: `SpecReviewThreadKey.chapterKey(heading: String) -> String`, `SpecReviewThreadKey.documentKey = "doc"`, `SpecReviewThreadKey.isDocumentPart(_ itemKey: String) -> Bool` (`hd:` prefix or `doc`).

- [ ] **Step 1: Failing tests:** `testChapterKeyMatchesGoFixture` (reads `internal/specreview/testdata/chapter_keys.json` in place, as the existing `thread_keys.json` test does); `testDocumentPartPromptSaysItIsNotAFinding` — the surface's system prompt for `hd:…` and `doc` contains "part of the document" and not "the reviewer did"; for `ag:…` it is unchanged.
- [ ] **Step 2:** `make test-swift FILTER='SpecReviewThreadQueriesTests|SpecReviewThreadSurfaceTests'` → FAIL.
- [ ] **Step 3:** Implement the key helpers (CryptoKit SHA-256), the prompt branch, **Discuss** next to the chapter heading in `SpecReviewChaptersView.detail` (thread section under the chapter text, placeholder "Ask about this chapter"), **Discuss the document** on the Summary step (placeholder "Ask about the document").
- [ ] **Step 4:** Same command plus `SpecReviewThreadCenterTests|SpecReviewViewTests` → PASS; `make lint-swift`.
- [ ] **Step 5:** Commit `feat(spec-review): Discuss a chapter or the whole document (#2685)`.

### Task 7: Guide and feature note

**Files:**
- Modify: `docs/guide/features/workbench/spec-review.md` (steps renamed, comment in a chapter, short cards), `docs/guide/features/workbench/spec-review-discuss.md` (Discuss on a chapter and the document), `docs/features/spec-review.md` (a dated "Readable screen (2026-12-08)" section: keys `hd:`/`doc`, `ChapterThreadKey`, chapter comments share the draft), `docs/features/README.md` summary line if it names the steps.

- [ ] **Step 1:** Edit per `docs/guide/WRITING.md`.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB cap per page).
- [ ] **Step 3:** Commit `docs(spec-review): readable screen in the guide and the feature note (#2685)`.

## Final gate (controller, once)

`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every other job in `.github/workflows/*.yml` by its command; then the final review (Claude reviewer + `codex-review` in parallel) and the PR into main.
