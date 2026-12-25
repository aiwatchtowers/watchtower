# Reviewing a spec or plan

When an agent asks you to review a spec or a plan, a second, independent agent has already read it against what you actually said. The agent fixes what the reviewer finds before you see the ask, so you open it with the corrections already made and only the real disagreements left. You can approve a plan without rereading the whole conversation.

## Why use it

A plan can read well and still drift from your idea: it answers a question you never asked, or settles a choice you never made. The reviewer looks for exactly that, so you spend your time on the places that need a human.

## How it works
<!-- learn
id: spec-review-reviewer
title: Have specs checked against your words
text: A spec or plan the agent sends for review comes with an independent reviewer's findings against what you said.
area: development
level: next
kind: feature
since: 0.25.0
action: nav:projects
-->

The reviewer starts at once when the agent files a review ask for a spec or a plan. It reads the document, the session's conversation, your answers to earlier asks, the task and its comments, the spec's Decisions section and any linked mockups. It also reads the code, read-only. It cannot change anything and the ask is filed whether or not it finishes.

It checks every claim against a quote. A finding whose quote it cannot show in the sources is dropped.

### The agent answers the reviewer first
<!-- learn
id: spec-review-author-loop
title: Let the agent answer the reviewer
text: For a session's spec or plan, the agent fixes the reviewer's findings first; you see only the disputes.
area: development
level: next
kind: feature
since: 0.26.0
action: nav:projects
-->

For a spec or a plan the agent works on, the ask stays hidden while the reviewer and the agent go back and forth. The agent fixes each finding or disagrees with a reason, the reviewer checks the new version, and the loop goes on while the fixes hold up. The session row shows **Spec review · round 2** meanwhile, and nothing reaches your notifications.

New nitpicks cannot keep the loop alive. From round 2 a new finding must be about changed text (a **Blocker** or an answer to you excepted); from round 3 it must be **Major** or **Blocker**, and nothing settled comes back.

The ask appears when nothing is left for the agent: every finding is fixed or disputed. It also appears when the two **stopped making progress**: a round in which none of the agent's fixes held up ends the loop. So does round 8. It also appears at once if the reviewer fails or cannot start, the session is gone, or the agent does not answer a round within 30 minutes. Findings the agent never answered (for example, new findings of the last round) are listed under **Not answered by the author** with the reviewer's reason: press **Fix** to send one to the agent, or **Skip**.

The order is design (a mockup), spec, plan. Each waits until you approve or dismiss the one before. A design has no reviewer.

Specs and plans from a session with no reviewer, other documents and asks that were already open keep the plain review ask.

### Open the review before the loop ends
<!-- learn
id: spec-review-show-now
title: Open a spec review early
text: Press **Show Now** under **Reviewer and author** in the session panel to stop the loop and open the review.
area: development
level: power
kind: tip
since: 0.26.1
action: nav:projects
-->

At the top of the session panel, **Reviewer and author** lists the asks still in the loop, with their round. Press **Show Now** on one to stop the loop and open the review at once. Findings the agent had not answered yet come to you as not settled. If the reviewer has not finished its first round, the ask opens as a plain review and its findings appear when the reviewer is done.

## Using it
<!-- learn
id: spec-review-findings-severity
title: Go through the reviewer's findings
text: Open the review ask: red **Blocker** findings come first. Mark each, then **Request changes** or **Approve**.
changed: Findings show how much they matter, and the verdict buttons stay at the bottom.
replaces: [spec-review-findings-fix, spec-review-findings]
area: development
level: next
kind: tip
since: 0.26.2
action: nav:projects
-->

### After the agent's loop

You open one ask. **Disputed** comes first: each card shows the finding, the reviewer's position and the agent's reason. Press **Reviewer is right** to make the agent fix it, or **Author is right** to keep the document; a comment is optional. Below it, **Fixed by the author** is folded: every finding the agent fixed on its own, with its note and round. **Reopen** turns one into a dispute. Findings the agent never answered sit under **Not answered by the author**, each with **Fix** or **Skip**.

Press **Request changes** at the bottom of the drawer for a new review round: the agent fixes your picks, comments and note and files the document again. For a session's spec or plan, the reviewer checks those fixes with the agent first, and the next ask marks each of your items **Your item — fixed by the author** or **Your item — still open**.

**Approve** with comments means "fix these and go on": the agent applies them without another review. A dispute you left open counts as **Author is right**.

### The review without a loop
<!-- learn
id: spec-review-chapter-comment
title: Comment right in a spec's chapter
text: Open **Section text** in a chapter of a spec review, select a passage and press **Comment**.
area: development
level: next
kind: feature
since: 0.30.4
action: nav:projects
-->

Open the review ask. The drawer shows three steps, with a step picker on every step once the reviewer has a result (a running review shows its status page).

1. **Summary.** The ask's summary and what changed since the last round. Then **In short**: what the document builds and why, with its key points by kind, each open to **Discuss** (see [Discussing a spec review](spec-review-discuss.md)), your idea next to the document's goal and a spec's Decisions list (a plan has none). **Discuss the document** asks about the whole text. **Next: Read by chapter →** goes on.
2. **Read by chapter.** Each section with the reviewer's findings as cards, most serious first. Chips above the title give the kind (**As agreed**, **Differs**, **Missing**, **Decided alone**, **Blind spot**) and how much it matters: red **Blocker**, orange **Major**, grey **Minor**.

   A card shows one quote per source. The reviewer's note appears only when it says more than an id, and an id such as D4 becomes a label on the quote ("Decisions · D4").

   **Fix** sends the finding to the author, **Skip** keeps the document, **Discuss** asks, **Not useful** drops noise, **Checked** closes a check. **As agreed** is one line with **Discuss** and **Not useful** (**Comment** when no thread is available), never **Fix**.

   Mark the chapter **Viewed** when done; **Next: Answer →** goes on.
3. **Answer.** Every finding with your mark, **Your comments in the text**, **From the previous run** (with the finding each comment was about), and a note for the author.

After a finished author loop the order is 1 **Answer**, 2 **Summary**, 3 **Read by chapter**; **Back to Answer →** returns you.

Each chapter's **Section text · N words** opens it as formatted text. Select a passage, then press **Comment**: it is the same comment as in **Read the spec**, in the same one draft, sent once with your answer. **Other** (findings outside the document's chapters) shows no section text. **Discuss** beside a chapter heading (**Ask about this chapter**) opens a thread about it.

**Request changes** and **Approve** stay at the bottom of the drawer on every step (⌘⇧↩ and ⌘↩). **Request changes** returns your comments, the margin ones under **Read the spec** included; it stays off until you mark a finding **Fix**, comment or write a note, and shows how many comments go; **Approve** accepts the document, asking once if items are unmarked. The agent's questions, if any, sit above both buttons, which stay off until you answer.

**Read the spec** always opens the classic document view with margin comments. Its **Request changes** and **Approve** also send your comments on findings.

**Re-run reviewer** starts a fresh review of the same document. **Run reviewer** appears instead when the reviewer failed or was skipped.

## When it's empty or wrong

- **No findings yet.** While the reviewer works, the drawer shows its progress with **Read the spec**, and the findings open there when it is done. If you opened the ask before the reviewer started, you stay in the classic view and a banner offers the findings when they are ready.
- **A closed ask shows the classic read-only view.**
- **Comments not saved** above the buttons. They could not be stored, and nothing is sent while one is listed. Press **Save** to try again, or **Cancel** to drop it. If the ask has closed meanwhile, copy the text you need and press **Remove**. Quitting Watchtower loses them.
- **Only the classic view, with a reason above it.** The reviewer failed or was skipped. Press **Run reviewer** to start it.
- **Nothing about the code.** With Ollama the reviewer cannot read files, so it judges from the document and the conversation, and says so.
- **"The reviewer and the author stopped making progress".** Decide the open findings yourself, or **Discuss** one.
- **On the iPhone** you see a one-line reviewer summary above the classic review. The findings screen and threads are on the Mac.

## Related

- [Discussing a spec review](spec-review-discuss.md), [Asks](asks.md), [Workbench overview](README.md)

For developers: [docs/features/spec-review.md](../../../features/spec-review.md)
