# Spec review: the Desktop screen and threads

The Mac app's side of [spec review](spec-review.md): the findings screen in the ask drawer, the owner's marks, how an answer is sent, and the Discuss threads with their questions to the author. The storage, the reviewer and the author loop are in the main note.

- Guide: [Reviewing a spec or plan](../guide/features/workbench/spec-review.md), [Discussing a spec review](../guide/features/workbench/spec-review-discuss.md).
- Specs: [readable screen](../superpowers/specs/2026-12-08-spec-review-readable-design.md), [severity and verdicts](../superpowers/specs/2026-10-28-spec-review-severity-design.md), [discuss](../superpowers/specs/2026-11-08-spec-review-discuss-design.md). Mockups: `docs/design/mockups/spec-review-readable/`, `docs/design/mockups/spec-review-discuss/`.

## The screen

- `SpecReviewModel` drives one open review ask: its `spec_reviews` row, the marks, a 3-second poll while the reviewer works, and Run / Re-run (`workbench spec-review start --force`; exit 3 means one is already running). `followReviewer` looks for a row that is not written yet, 10 polls at most.
- `SpecReviewPresentation.drawerMode` picks the view. `loading` shows nothing until the first read returns, so the classic view never flashes. `review` is the screen. `classic` has a status strip (failed, skipped, or the owner chose **Read the spec**) or a banner (the result arrived while the classic view was open).
- `ReviewPhase` has the cases `meaning`, `chapters` and `wrapup`, shown as **Summary**, **Read by chapter** and **Answer**. After a finished loop **Answer** comes first.
- Only the severity chip is coloured; kind and loop status are one grey chip. Lists sort by severity.
- The reviewer's note on a card is hidden only when the whole note is an id (`D4`, `ask #12`, `#12`); the id then becomes a label on the quote.

### Buttons per kind

`SpecReviewCardKind` and `SpecReviewCardActions` hold them.

| Card | Buttons |
|---|---|
| As agreed | Discuss, Not useful (Comment when no thread is available); never Fix |
| Differs, missing, decided alone, blind spot, concern, thread finding | Fix, Skip, Discuss, Not useful |
| A check to verify | Discuss, Checked |
| An `n/a` check | none |
| A point of the short version | Discuss |
| Disputed after a loop | Reviewer is right, Author is right, Discuss |
| Not answered by the author | Fix, Skip, Discuss |
| Fixed by the author | Reopen, Discuss |

- In the chapters of a review after an author loop (`model.isLoop`), a finding or concern card takes only Fix and Discuss, and a check to verify has no buttons. An As agreed card keeps its two. The last three rows are the loop's own cards (`SpecReviewLoopView`).
- **Disputed** is `disputed`, or `unsettled` after a `disagree`. **Not answered by the author** is `unsettled` with no reply, or with a fix nobody checked.
- **Fixed by the author** lists findings resolved after a `fixed` reply. A finding resolved after the author's `disagree` fixed nothing and is in neither list.
- After a seeded loop the owner's own items read "Your item — fixed by the author" or "Your item — still open".

### Chapter text

- **Section text** shows the chapter's slice of the snapshot. A comment on a selection is an `OwnerAskCommentDraft` in the ask's one draft, anchored against the whole rendered snapshot, so it lands in the same place as in **Read the spec** and is sent once.
- A chapter is placed by the source line of its Go `start`, never by its title (`SpecReviewChapterText.ranges`). Lines end at LF, CR or CRLF, as cmark counts them. It runs to the next placed chapter.
- Limit: a `## ` line inside an HTML block draws no heading. That chapter stays unplaced, shows its Go excerpt, and its text stays on the previous chapter's page.

## Marks

`state` is `ok` (Skip, Checked, Author is right), `comment` (Fix, Reviewer is right, a comment), `viewed` or `not_useful`. An unknown state is skipped.

- **Fix** is a `comment` mark with an empty body: the finding goes out as it stands.
- `about` keeps the finding's text, so a comment whose finding a re-run dropped still says what it was about ("From the previous run: …").
- **Not useful** is the coach's noise signal and is never sent to the author.

### A mark is stored before the answer is sent

- Every mark write goes through `SpecReviewMarkWrites`, held by `OwnerAsksViewModel`, one after another for one item. An answer waits for the writes of its ask, then reads the marks from the database. A dismissal and other asks do not wait.
- The words of a comment stay there until their write is stored; an editor opened meanwhile starts with them. `activity(askID:)` grows when a write begins or ends: an answer and a new screen read the marks again when it changed.
- A failed write stops the answer. `SpecReviewFailedComments` lists each comment with its words, the reason, **Save** and **Cancel**, above the drawer's buttons in every state of the review. Nothing is sent while one is listed. A failed mark without words has nothing to list and gives one sentence instead.
- A comment is stored only while its ask is open, checked in the write's own transaction. For an ask that closed, `SpecReviewUnsentComments` shows the words to copy, with **Remove** in place of **Save**.
- These words live for the app run, not in the database.
- The classic view's margin composer keeps its text per ask (`composerText(askID:)`). An answer drops only its own ask's text. Text in an open editor that was never saved does not stop **Approve**.

## The answer

- Every answer given on the Mac ends in `OwnerAsksViewModel.answer(_:with:)`: the classic footer, the screen, a Quick answer and the Stream Deck. It reads the row and the marks at that moment and appends `SpecReviewAnswer`'s comments, so nothing depends on the screen having been open and nothing is sent twice. The phone and Watchman use the Go twin ([main note](spec-review.md#one-answer-three-writers)).
- Comment marks go out in findings order, each with `item_key`, placed in the rendered snapshot off the main actor. With no result every comment goes out as "From the previous run". A marked thread finding goes with its title, text and anchor, never as an orphan. For an item the author never answered, `loopBody` sends the finding's note.
- The verdict buttons stay in the drawer's footer on every step (`SpecReviewVerdictButtons`, ⌘↩ and ⌘⇧↩ while no field has focus).
- **Approve** is never off for findings. With comment marks it means approved with fixes to make, not another round. Approve on the reviewer's status page, or after an early exit, asks once. An unsettled dispute counts as Author is right.
- **Request changes** is on with a comment mark, a margin comment or a note, and starts a new round.
- The ask's own questions sit above the verdicts (`SpecReviewQuestionsPanel`), because an unanswered one keeps both off. They share the ask's one draft with the classic view.

## Discuss threads

A thread is a `chat_conversations` row with context type `spec_review_thread` and context id `<workbench>:<root ask>:<item key>` (`specreview.ThreadContextID`, Swift `SpecReviewThreadKey`). The root is the first ask of the chain, so a card with the same key in the next round continues the thread.

- Two keys are not items: `hd:` and 12 hex digits of the normalised heading for a chapter (`ChapterThreadKey`), which needs a result, and `doc` for the whole document, which does not. Go and Swift compute the same keys from `chapter_keys.json` and `thread_keys.json` in `internal/specreview/testdata/`.
- `SpecReviewThreadSurface` is an [embedded chat](embedded-chat.md). It runs at the strong tier with `ai query --read-folder-ask <ask>` and purpose `spec_review.discuss`: the CLI picks the folder the reviewer read, so the Desktop computes none. Tools follow the embedded chat's `.actions(surface: "main")` rules. A provider that reads no folder answers from the data and says so once.
- The first turn's context comes from `workbench spec-review thread-context --ask N --item K` (read-only): the snapshot, the item, the result, the ledger and the same conversation blocks the reviewer got. Exit 3 for an unknown item.
- Thread text stays out of the ideas miner (`ListChatTurnsForIdeas`), in-place knowledge prefixes (`savesKnowledge`; `remember:` still works), chat-artifact knowledge and the Chats list. The coach's `ListOwnerChatTurnsSince` does read the owner's lines. `DeleteWorkbench` deletes the threads.
- A thread on an item that a re-run dropped is listed under **From the previous run** and takes no new turns.

### Sending while a thread replies

The thread's field queues the message ([embedded-chat.md](embedded-chat.md), "Sending while a turn runs"), with Edit and Remove on a waiting one. Esc is Stop while something replies or waits, else it is the drawer's. A filled field has a small **Stop** above it while the assistant replies, and **Cancel** while the message waits for a slot. There is no Stop while a reply is written down.

- **A changed result.** On an open screen a waiting message does not go against a stale or reloading context, a slot wait included: the words return to the thread's own draft, ahead of what is typed. A review opened again behind an earlier turn sends the message if its result is unchanged, else the words return; it decides from the moment it finds the turn, before its `thread-context` call, also when that call fails. With the drawer closed the message goes.
- **Unsent words** (`SpecReviewModel.threadDrafts`) live in `SpecReviewThreadCenter` by thread key, for the app run. A closed or switched drawer keeps them. Screens on one thread share them: the last change wins, and the other screens' fields follow it. An entry goes when it is sent or erased, or once its review is approved or its ask is gone (`dropEndedDrafts`, as a review opens); a withdrawn ask may be filed again with the same threads. The Stream Deck counts them as unsent text only while a screen of the ask is open, and with them the messages waiting in (for a slot too), or returned to, a loaded chat of the review that this screen has not opened (`loadedThreadChats`).
- **A thread that is not drawn** keeps returned words in its chat until it is drawn. A thread whose item a re-run dropped shows them above the read-only thread under **Not sent**, and is listed even without a message, after a relaunch too (by its saved queue, `chat_queued_drafts`).
- **Retry** on a failed reply shows only once this screen's context is read and current, as Send needs. When the discussion could not open, the field is off, but **Cancel** and **Stop** work.

### Blocks at the end of a reply

The assistant may end a reply with one `watchtower-ask-author` block (`{"question": "…"}`) and one `watchtower-finding` block (`specreview.ThreadFindingInput`). `SpecReviewThreadBlocks` takes the last valid one; fixtures are in `internal/specreview/testdata/thread_blocks/`. An invalid block becomes a notice row that says why.

The blocks stay in the stored text and are removed at render. Do not strip them in storage: a proposal the owner has not added yet would be lost when the drawer closes.

### Questions to the author

1. `workbench spec-review question --ask N --item K` files the question from stdin (at most 1000 characters). Exit 3 when the thread has an open question or the ask has no session. `--close ID --reason gone` closes one the Desktop could not deliver.
2. `SpecReviewThreadCenter` types one line into the author's session (`asks.SpecReviewQuestionLine`, fixtures `spec_review_question_lines`) through `SessionLineDelivery`. `SpecReviewLineOrder` keeps this line and the loop's findings line one at a time per session, in filing order.
3. The author answers with the workbench tool `answer_review_question` (`question_id`, `answer` of at most 2000 runes, `reason`). `reason` is required because the registry refuses a write without one. A foreign, unknown or closed question is refused.
4. The thread gets a notice row with the answer, and the assistant takes its next turn. The row keeps the answer from being handed over twice, so one that landed while the app was closed is picked up when the thread opens.

An expired or `gone` question tells the assistant to continue without the author. A question open at an app restart is **not** typed again: the app cannot know whether it was delivered, and a double paste is worse. It expires, and the thread says "The question may not have reached the author". When the session host holds the line's Return for an open tool call, the center hears how that ended (`onHeldEvent`): an unknown end is told and never sent again, one surely not sent is tried again. The center polls every 3 seconds only while a question is open or undelivered.

### Add to review

`workbench spec-review add-finding --ask N --thread ID` validates the block on stdin (at most 64 KiB) with `ValidateThreadFinding`: the quote is a real substring of the snapshot, or of the owner's own rows of that thread (`db.OwnerThreadLines`). It stores the finding under a `tf:` key. Adding the same finding again returns the same key; a different finding with that key is refused. The card shows Go's refusal word for word.

`question` and `add-finding` refuse a caller with an AI agent's marker (AGENT-07): a new finding exists only after the owner presses for it.

### Fix on a card with a thread

**Fix** writes the mark at once, opens a comment field and asks the thread for a one-paragraph conclusion, which fills the field unless the owner typed meanwhile (30-second limit). That turn files no question and proposes no finding; its reply does show in the thread, because the engine has no hidden reply. An answer first stores every open field with text (`flushFixDrafts`), and a field that cannot be stored stops the answer. The fields live in `SpecReviewThreadCenter`, so closing the drawer keeps them; quitting keeps only the plain Fix.

## The loop on the Desktop

- `SpecReviewLoopCenter` types the findings line when a loop row is done, holds it until hosted sessions have reattached, and reveals `session_gone` when the session is gone. After **Show Now** it forgets the line.
- The session panel's **Reviewer and author** rows come from `SpecReviewLoopQueries.hidden`. The end lines come from `SpecReviewLoop.endLine`.

## Where the code is

- Views: `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/`.
- State: `SpecReviewModel.swift` and `SpecReviewMarkWrites.swift` in `WatchtowerDesktop/Sources/ViewModels/`; `SpecReviewLoopCenter.swift`, `SpecReviewThreadCenter.swift` and `SessionLineDelivery.swift` in `WatchtowerDesktop/Sources/Services/`.
- Shared fixtures with Go: `SpecReviewAnswerFixtureTests`, `OwnerAskPromptTests`.
