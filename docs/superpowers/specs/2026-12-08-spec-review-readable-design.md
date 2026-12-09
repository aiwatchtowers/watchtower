# Spec review screen — readable chapters, comments where you read, short cards, clear steps, a chat on a chapter (design)

**Target:** board #2685. **Feature note:** `docs/features/spec-review.md` (updated by the last task). **Guide:** `docs/guide/features/workbench/spec-review.md`, `spec-review-discuss.md`. **Contracts:** `docs/inventory/spec-review.md`, SPECREVIEW-01..05, all unchanged (see "Guard tests").

## Why

The owner's five complaints about the findings screen (conversation, 2026-12-08, with three screenshots attached to #2685):

1. A chapter's **Section text** shows raw Markdown: `**Target:**`, backticks and `#` are printed as typed. `SpecReviewExcerpt` (`SpecReviewChaptersView.swift`) puts the chapter's slice of the snapshot into a bare monospaced `Text`.
2. A finding card is hard to read. One thought is printed three times: the title (the reviewer's language), **Decisions** (the source quote) and **The document says** (the anchor quote). The **Reviewer** note is often only the decision's id (`D4.`). An **As agreed** card, which needs nothing, is as tall as a blocker. The folded text's label is the chapter's first line, so it can read "Section text — ```yaml".
3. **Back to Decide →** says nothing: "Decide" is the inner name of the last step, and nothing on the Chapters step explains it.
4. The owner cannot see how to add their own edits. Margin comments exist, but only under **Read the spec**, a small button in the header. The chapter text, where the owner actually reads, takes no comments.
5. Asks have a "Not clear?" chat. The review has **Discuss** on each card, but there is no chat about a chapter, or about the whole document.

6. (added 2026-12-08: the owner called the card head very hard to read, screenshot on #2685) A card's head squeezes its title into a column of two or three words beside the chips, and its four buttons wrap to two rows.

## Decisions

- D1. Do all five as one target, with a spec and mockups first — ask #2172.
- D2. The five complaints above are the scope — conversation (the owner's message of 2026-12-08).
- D3. The chat on a chapter and on the whole document is a **Discuss thread** (the 2026-11-08 machinery: it reads the reviewer's folder, can ask the author, can propose a finding with **Add to review**), not the ask "Not clear?" chat, which only knows questions and check steps — decided alone by the agent, for the owner's review.
- D4. Margin comments made in a chapter and under **Read the spec** are the same comments (one draft per ask) — decided alone by the agent, for the owner's review.
- D5. One small Go change (`findThreadItem` takes two new keys), although the first diagnosis in the conversation said "Swift only": D3 needs it — decided alone by the agent, for the owner's review.
- D7. The card head fix (complaint 6) is in scope — conversation (the owner asked for it to be fixed too).
- D6. The screens are approved in their own review ask, on rendered mockups, before any logic is wired (Task 1 gates Tasks 2–6); the target is done only when both this spec and the mockups are approved — decided alone by the agent, as in `spec-review-discuss` (screens approved in ask #602 after its spec).

## Specs and plans

The screen is the same for a spec and a plan review (`doc_type` `spec` or `plan`), and so is everything here. A plan's chapters are its `## ` headings, usually one per task; the chapter text, comments, short cards, step names and **Discuss** on a chapter work on them unchanged. The word "spec" in a label ("Read the spec", "Discuss the document") follows today's rule: the drawer already names the document by its type.

## Goals

- A chapter's text reads like the document under **Read the spec**: rendered Markdown, the same typography.
- The owner can select text in a chapter and comment on it; the comment goes to the author the way a **Read the spec** comment does.
- A finding card states the finding once, then shows only what adds to it.
- Every step button says where it goes in plain words, and the steps are visible on every screen.
- Every chapter, and the document as a whole, has a **Discuss** that opens a thread.

## Non-goals

- No change to the reviewer, its prompt, its result format, the loop or the answer builder.
- No phone changes (the phone shows one status line; `mobile-companion.md`).
- No new storage: no migration.

## Anti-goals (failure even if it technically works)

- A comment made in a chapter that the author never receives, or receives twice.
- A card that hides the only line saying why the finding matters.
- A chapter thread that talks about a different chapter after a re-run.

## How it works

### 1. The chapter text renders (complaints 1 and 4)

`SpecReviewExcerpt` goes away. The Chapters step shows the chapter's slice of `doc_snapshot` through the same pieces **Read the spec** uses (`OwnerAskReviewBody`: `ReviewTypography`, `CommentableDocumentText`, `OwnerAskMarginComments`), folded by default as today. The folded label is the chapter's heading and a word count ("Section text · 240 words"), never a raw line.

Comments: selecting text in an open chapter offers **Comment**, as under **Read the spec**. The comment is an `OwnerAskCommentDraft` in the ask's draft (`asks.editDraft`), the same draft **Read the spec** writes. So a chapter comment shows in **Read the spec** at its passage and in the Wrap-up list, and `SpecReviewAnswer` sends it with the answer, unchanged. A comment's anchor (`CommentAnchor`: quote, prefix, suffix, heading) is computed against the whole snapshot, not the slice, so it resolves the same in both views.

On the Chapters step the chapter text sits above the cards, so the owner reads, then marks. A one-line hint under the folded label says "Select text to comment".

**Writers.** The ask's comment draft has two writers on the main actor, the chapter view and **Read the spec**, through the one `asks.editDraft`. Only one view is on screen at a time, and edits apply in order, so there is no race. A closed ask (answered) shows its stored comments read-only in both.

**Failure.**
- The app quits with a comment typed but not saved: lost, as under **Read the spec** today. A saved comment is in the draft and survives as the draft does. Test: a comment saved in a chapter is in the ask's draft and in `SpecReviewAnswer`'s output (`SpecReviewChapterCommentTests`).
- The slice cannot be rendered (an empty chapter, or the renderer still working): the folded label stays and opening it shows a progress view, then the text. Test: an empty slice shows no **Comment** and no crash.
- A comment whose passage spans two chapters: it shows in **Read the spec** and in each chapter whose slice holds its quote (it is one comment, sent once). Test: an anchor across the boundary resolves in the whole document and `SpecReviewAnswer` lists it once.

### 2. The card says it once (complaint 2)

`SpecReviewFindingCard` becomes:

- **Head:** severity chip, kind chip, the finding's text.
- **Layout (complaint 6):** the chips sit on their own line above the title, and the title takes the card's full width. The buttons sit on one line when they fit and wrap as a whole row otherwise (a flow layout, never a two-by-two grid). The detail pane gets the width the chapter list does not need: the list keeps `PaneWidth.sideListMin`…`sideListIdeal` and the detail pane takes the rest.
- **One quote:** the document's words (the anchor) when present, else the source quote. The second quote is shown only when it differs from the first: the source of a **Differs** card, which is the point of that card, stays.
- **Reviewer note:** hidden only when it is nothing but a reference id (`D4`, `D4.`, `ask #12`: the whole trimmed note matches `^(D\d+|ask #\d+|#\d+)\.?$`). A hidden id becomes a small reference label on the source quote ("Decisions · D4"). Any note with more words stays, even when it repeats the title: a note that adds one word may be the reason the finding matters (anti-goal).
- **As agreed** collapses to one row: the chip, the text, **Discuss** and **Not useful**, with a disclosure for the quotes. It never shows **Fix** (the 2026-11-08 spec §2 already says As agreed takes Discuss and Not useful; the screenshot shows **Fix** on an As agreed card in a finished loop, where `commentOnly` gives Fix to every card: that branch stops giving Fix to As agreed).

All of this lives in `SpecReviewPresentation` (pure functions, tested): `cardQuotes(for:)`, `reviewerNote(for:)`, `isCompact(_:)`.

**Failure.** Pure presentation over the stored result; a result missing a field shows the card without that line. Test per rule in `SpecReviewViewTests`: an id-only note is hidden and becomes the label; a note that says more stays, also when it repeats the title; a Differs card keeps both quotes; an As agreed card in a finished loop has no Fix.

### 3. The steps say where they go (complaint 3)

The step names become what the owner does there:

| Today | New |
|---|---|
| Meaning | **Summary** |
| Chapters | **Read by chapter** |
| Wrap-up / Decide | **Answer** (what you marked, the note, Approve or Request changes) |

The step picker shows on both flows (today only a finished loop shows it), numbered by the flow's order: a plain review 1 Summary · 2 Read by chapter · 3 Answer; a finished loop 1 Answer · 2 Summary · 3 Read by chapter. Both orders are today's (`loopPhases`, spec 2026-10-28 §4: a finished loop opens on its disputes); only the names change. The bottom button reads "Next: Read by chapter →", "Next: Answer →", and in a loop "Back to Answer →". `ReviewPhase` keeps its cases (`meaning`, `chapters`, `wrapup`), so nothing stored changes.

**Failure.** None beyond presentation. Test: `nextStep` titles and `phases(loop:)` order in `SpecReviewViewTests`.

### 4. Discuss on a chapter and on the document (complaint 5)

A chapter gets **Discuss** next to its heading; the Summary step gets **Discuss the document**. Each opens a thread in the existing thread pane (`SpecReviewCardThreadSection`, `SpecReviewThreadSurface`), keyed as every thread is: `<workbench>:<root ask>:<item key>`.

New item keys:

- `hd:` + the first 12 hex digits of SHA-256 of the chapter's normalised heading (trimmed, spaces collapsed, lowercased). Keyed by heading, not by `ch:<n>`: a re-run that inserts a chapter shifts the numbers, and the thread would then talk about another chapter (anti-goal). The same heading continues the same thread.
- `doc` — the whole document.

Go: `findThreadItem` (`internal/specreview/thread.go`) checks `doc` first, before it reads `row.Result`, so **Discuss the document** works while the reviewer has no result yet (queued, running, failed). It then resolves `hd:…` to the current result's chapter with that heading hash (kind `chapter`, the item JSON holds the heading and the chapter's text) and `doc` to kind `document` (the item holds the document's path and its `## ` headings, read from `doc_snapshot` itself, so it needs no result; the snapshot is already the `document` block). A `hd:` key with no chapter of that heading in the current result is `ErrNoSuchItem`, as a finding a re-run dropped. `thread-context`, `question` and `add-finding` all go through `findThreadItem` or the context id, so they take the new keys with no further change. The shared key fixture `internal/specreview/testdata/thread_keys.json` gains a `hd:` and a `doc` case, read by both Go and Swift.

Swift: `SpecReviewThreadKey.chapterKey(heading:)` computes the same hash (fixture-tested). The thread's system prompt (`SpecReviewThreadSurface`) says, for kind `chapter` or `document`, that the item is a part of the document, not a reviewer's finding: explain it, check it against the conversation and the code, and use **Add to review** when the owner finds something wrong. For a finding it stays as today.

**Writers and races.** The thread's conversation rows are written by the Desktop's embedded chat, as for every thread; thread findings by the `add-finding` CLI (Go only); questions by the `question` CLI. These are the same writers as 2026-11-08 with a new key value; one thread per key, so two chapters never share rows. Two Desktop windows on the same thread are the existing case (one conversation row, appended in order).

**Failure.**
- The app quits mid-turn: as for any thread, the turn is lost and the thread shows what was stored (existing behaviour, `SpecReviewThreadCenterTests`). No new test: same code path.
- A re-run renames a chapter: its old thread is not found (`ErrNoSuchItem`); the chapter shows a fresh **Discuss**. The old conversation stays in the database, unreachable from the screen, as a dropped finding's does. Test: `TestThreadContext_ChapterKeyFollowsHeading` (renamed heading gives `ErrNoSuchItem`; an inserted chapter before it keeps the same key resolving to the same heading).
- No result yet (reviewer queued, running or failed): `doc` resolves; `hd:` keys are `ErrNoSuchItem` (there are no chapters to show). Test: `TestThreadContext_DocKeyWithoutResult`.
- Two chapters with the same heading: the key resolves to the first; both chapters open the same thread. Acceptable (rare, and the thread holds the whole document anyway). Test: the duplicate resolves to the first and does not error.
- An older CLI with a newer Desktop cannot happen: the app ships its own CLI.

### 5. Mockups

Screens are rendered from fixtures by `make desktop-shots` (sample data only), committed to `docs/design/mockups/spec-review-readable/` with a README, and reviewed by the owner before the logic tasks are wired, as for `spec-review-discuss`. Screens: the Chapters step with a rendered chapter and a margin comment; a short card, a Differs card and an As agreed row; the step picker on both flows; a chapter thread and the document thread.

## Guard tests

Grep for tests reading the touched files and functions (`SpecReviewChaptersView`, `SpecReviewFindingCard`, `SpecReviewPresentation.nextStep`/`loopPhases`/`sourceLabel`, `findThreadItem`, `ThreadContext`, `thread_keys.json`):

- `SpecReviewViewTests` — `nextStep(.chapters, loop: true)?.phase == .wrapup` and `nextStep(.wrapup, loop: true) == nil`: still pass (phases unchanged; only titles change). `sourceLabel` cases: unchanged, still pass.
- `internal/specreview/thread_test.go` — `TestThreadContextID_Fixture` reads `thread_keys.json`: the new cases are added, existing cases unchanged, still pass. `TestThreadContext_BlocksAndLookup` asserts `ag:000000000000` is `ErrNoSuchItem`: still true.
- `SpecReviewThreadSurfaceTests`, `SpecReviewThreadCenterTests`, `SpecReviewModelTests`: no assertion on the removed excerpt view or the step titles; expected to pass unchanged, run in Task 2–5.
- Inventory: SPECREVIEW-01..05 guards (`cmd/workbench_spec_review_test.go`, `internal/specreview/*_test.go`, the sweep tests) read none of the changed code paths except `findThreadItem`, which only gains keys; SPECREVIEW-03 (every stored quote is a real substring) is unchanged because `add-finding` still runs `ValidateThreadFinding`. No guard is weakened.

## Tasks (the plan follows after approval)

Every promise maps to a task and a test:

| Promise | Task | Test |
|---|---|---|
| Mockups for owner review (§5, D6) | 1 | owner review ask on the rendered screens; Tasks 2–6 wait for its approval |
| Rendered chapter + comments in a chapter (§1) | 2 | `SpecReviewChapterCommentTests` (draft, answer, empty slice, cross-chapter anchor) |
| Short cards (§2) | 3 | `SpecReviewViewTests` card rules |
| Step names and picker (§3) | 4 | `SpecReviewViewTests` `nextStep`/`phases` |
| `hd:`/`doc` keys in Go (§4) | 5 | `TestThreadContext_ChapterKeyFollowsHeading`, `TestThreadContext_DocKeyWithoutResult`, duplicate heading, fixture |
| Chapter/document Discuss in Swift (§4) | 6 | `SpecReviewThreadKey` fixture test, prompt kind test |
| Guide pages + feature note | 7 | `go test ./docs/guide` |

## Left to the builder

- Exact copy of the hint and the folded label; whether the chapter text opens by default when the chapter has no findings.
- How the chapter slice reuses `OwnerAskReviewDocuments` (a rendered slice per chapter, or the whole document clipped to the chapter range), as long as anchors are computed against the whole snapshot.
