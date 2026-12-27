# The session's Watchman view
What you see in place of the terminal while a session with a goal is handed to Watchman: a chat with Watchman, the goal's side panel, and Progress. Handing over is on [Watchman](watchman.md); what it does by itself is on [Watchman finishes the target](watchman-finish.md).

## Why use it
<!-- learn: none -->
A handed session used to show a terminal you were not meant to type in. The view shows what the goal needs instead: what is met, what Watchman decided, how the tasks move, and a place to talk to it.

## How it works
<!-- learn: none -->
### The chat
<!-- learn
id: watchman-view-chat-edit
title: Edit and regenerate in the goal chat
text: Press **Edit** on your message or **Regenerate** on an answer in the goal chat, then flip between versions. On the phone, press and hold the message.
area: assistant
level: next
kind: feature
since: 0.33.0
-->
Talk to Watchman about the goal: ask how far it is, or ask it to change the goal, the criteria or its instruction. By default it acts right away, with no card to approve, and the chat shows what it did and what it replaced ("Was: …"). A tool you unchecked under **Watchman** in **Run without approval in:** (Settings → Profile → Assistant tools), or that was already set that way, still waits for **Approve**. Attach a screenshot, a PDF or a text file as in any chat: the paperclip, drag and drop, or paste on the Mac; **+** (Photo Library, Camera, Files) or paste on the phone. A message can be files alone.

The chat works like any chat: quote part of an answer into your next message, **Edit** a message of yours, **Regenerate** an answer, and flip between versions with the arrows. On the phone, press and hold a message for the same actions (once your Mac is updated); the phone shows the last 60 messages and says "Earlier messages are on your tower" above them; edit an older one on the Mac.

The pill under the message field (on the phone: a tap on the title) picks who answers: **Auto** (the provider in Settings) or **Claude** or **Codex**. On the Mac the pick is saved at once and applies from the next message, also one from the phone; if it can't be saved, the old pick stays and a line says why. On the phone it goes with your next message.

### What the chat does to the goal's sessions
<!-- learn
id: watchman-view-session-control
title: Let Watchman run the goal's sessions
text: Ask the chat to stop, restart, start or close a session under the goal, or to answer its question.
area: development
level: power
kind: feature
since: 0.33.0
-->
It sees the goal's sessions, including sub-sessions and finished ones, and can **stop**, **restart**, **start**, **close** and message them, and answer their questions. It touches only sessions under this goal, and it does not start a session handed to Watchman: hand it over from its own strip (see [Watchman](watchman.md#hand-a-session-to-watchman)). A line to an agent is typed into the session and sent when the session can take it. Taking the session back from Watchman before then drops the line, or leaves it typed but not sent if the take-back lands during the paste; taking the session back does not cancel a message to a session still under the goal. Such a message is not promised to arrive: it fails if the session is not running when its turn comes, or after 24 hours held, and it can end up typed in the prompt but not sent. The chat is not told: text left in the session's prompt was typed but not sent, while an empty prompt can still mean the line is waiting its turn. A restarted sub-session keeps its parent; one started without a target cannot be restarted, so ask for a new one.

**Close** never loses unmerged work: a branch or worktree with unmerged work stays, and so does the session's row until you close it again. A session with sub-sessions keeps its row until they are gone, and a close is refused while one of them is running or still starting.

On the iPhone the chat needs the phone's grants. Messaging, stopping, closing a session and sending the agent a line need typing. Starting or restarting needs starting sessions and typing. Answering a question, and changing the goal or the instruction, need permissions. Without the grant that step is refused.

### Decisions in the chat
Each decision Watchman makes shows in the chat as one line with **OK** and **Correct…**, as in the journal. Press **OK** and the line reads **✓ OK'd** at once. The line under the chat says what the agent is doing now.

### The side panel
- **Goal**, with its target's link. Under it are two bars, and a press on either opens Progress. The first has one step per criterion: green met, red not met, grey open. The second has all tasks, coloured by stage, with the counts below: merged, in review, coding, needs you, waiting and planned.
- **Done when**, with **Edit**: each criterion as met, not met or open. Click one for why, its evidence and its history.
- **In work**, with **Report**: the tasks that move now, those that need you first. A blocked task shows [what to do](watchman-blocked.md#unblock-a-task). Click a task, here or in the lists below, for what its agent does now, its review rounds and **Diff ›**.
- **Next**: the first three planned tasks; "15 more ›" shows the rest.
- **22 merged**: **Show ›** lists the finished tasks.
- **Decisions**, with **Journal ›**: Watchman's latest decisions, the newest marked "new". Click one for the question, the answer, how sure it was, and **In chat ›**.
- **Merging**: who merges, set per project (**Project ›**).

### Progress
A press on either bar under the goal opens the whole picture: the counters, a table of tasks by stage (plan, code, review, merged) with each task's review rounds, and today's timeline (status changes, criteria, Watchman's decisions, merges). **‹ Chat** goes back.

### Goal reached
When every criterion is met, Watchman stops, gives the session back and posts a report in the chat: the criteria, the tasks merged, its decisions, and what is left for you (for example, merging the umbrella into main). **Finish session** cleans the session up, **New goal…** hands it over again, **Progress ›** shows how it got there. The view stays as it is after a restart, so you can read the report before you go back to the terminal.

### On the iPhone
A session handed over with a goal opens a Watchman chat on the phone, with the goal, Progress and the criteria one tap away. **Hand to Watchman** is in the session's **⋯** menu. The changes Watchman proposes in its chat are cards there too, with **Approve** and **Reject**, as soon as the chat shows them. **OK** and **Correct…** on a decision work there too: the phone sends your judgement, and the first one wins, wherever it was made. A correction is typed into the session only by your Mac, only into the live session, and only while the phone may type into it; until your Mac reports, the phone says "Saved. Your tower sends it to the session when it can."; if your Mac could not send it, the decision says "Not sent — …" with the reason, and you press **Retry** in the journal on your Mac. The automatic send never starts a new session and never touches the clipboard, and each time it tries to send a correction it checks again that the phone may still type into the session.

## Using it
<!-- learn: none -->
1. Hand a session over with a goal; its strip reads "Watchman · 2/5 · 6 h" and the view opens.
2. Read the side panel, open a row for its detail, and ask the chat what you do not see.
3. Press **OK** or **Correct…** on a decision line, as in the journal.

## When it's empty or wrong
<!-- learn: none -->
- "Couldn't judge · retry": its last checks failed; it tries again by itself.
- "Couldn't read the goal again — this may be out of date": the panel shows the last good read; it reads again by itself.
- "Couldn't read the progress": press **Retry**.
- "The chat is off": the app could not open the chat; the panel still works.
- "Attached files expired — attach them again": a file you attached was removed before you sent it (files left unsent for a week are cleared); your text is still in the field.
- "images need a provider that reads them" (or "PDFs need …") under your message: the AI provider in use cannot read that file; remove the file, or switch the provider in Settings.
- "A Watchman decision no longer shown here" on the phone: your tower refused a judgement after its decision left the chat, or after **Take back**; it stays over the session until **Dismiss**.
- A session handed over without a goal keeps the plain look: what it was handed over through, and its links.

## Related
<!-- learn: none -->
- [Watchman](watchman.md)
- [Watchman finishes the target](watchman-finish.md)
- [Stopped commands and blocked tasks](watchman-blocked.md)

For developers: docs/features/watchman.md
