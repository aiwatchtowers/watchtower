# The session's Watchman view
What you see in place of the terminal while a session with a goal is handed to Watchman: a chat with Watchman, the goal's side panel, and Progress. Handing over is on [Watchman](watchman.md); what it does by itself is on [Watchman finishes the target](watchman-finish.md).

## Why use it
<!-- learn: none -->
Instead of a terminal you are not meant to type in, the view shows what the goal needs: what is met, what Watchman decided, how the tasks move, and a place to talk to it.

## How it works
<!-- learn: none -->
### The chat
<!-- learn
id: watchman-view-chat-edit
title: Edit and regenerate in the goal chat
text: **Edit** your message or **Regenerate** an answer, then flip versions. On the phone, press and hold the message.
area: assistant
level: next
kind: feature
since: 0.33.0
-->
Talk to Watchman about the goal: ask how far it is, or ask it to change the goal, the criteria or its instruction. By default it acts at once, with no card, and the chat shows what it did and what it replaced ("Was: …"). A tool you unchecked under **Watchman** in **Run without approval in:** (Settings → Profile → Assistant tools), or that was already set that way, still waits for **Approve**. It can move tasks its sessions do under another target to the goal; on its own, it asks with a card. Attach a screenshot, PDF or text file as in any chat: the paperclip, drag and drop, **+** or paste; files alone are fine.

As in any chat: quote part of an answer, **Edit** a message of yours, **Regenerate** an answer, and flip between versions with the arrows. On the phone, press and hold a message for the same actions (once your Mac is updated); the phone shows the last 60 messages and says "Earlier messages are on your tower" above them; edit an older one on the Mac.

The pill under the message field (on the phone: a tap on the title) picks who answers: **Auto** (the provider in Settings) or one provider: **Claude**, **Codex**, **OpenCode**, **Antigravity** or **GitHub Copilot**. On the Mac the pick is saved at once and applies from the next message, also one from the phone; if it can't be saved, the old pick stays and a line says why. On the phone it goes with your next message.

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
It reads the board and the sessions' answers and code, leaves them notes, edits tasks, and can **stop**, **restart**, **start**, **close** and message them, and answer their questions. It touches only sessions under this goal, and it does not start a session handed to Watchman: hand it over from its own strip (see [Watchman](watchman.md#hand-a-session-to-watchman)). A line to an agent is typed into the session and sent when the session can take it. Taking the session back from Watchman before then drops the line, or leaves it typed but not sent if the take-back lands during the paste; taking the session back does not cancel a message to a session still under the goal. Such a message is not promised to arrive: it fails if the session is not running when its turn comes, or after 24 hours held. The chat tells you when a line waits over a minute and why, when it did not go in, when it is typed without Return, and when a line that waited is delivered. A restarted sub-session keeps its parent; one started without a target cannot be restarted, so ask for a new one.

**Close** never loses unmerged work: a branch or worktree with unmerged work stays, and so does the session's row until you close it again. A session with sub-sessions keeps its row until they are gone, and a close is refused while one of them is running or still starting.

On the iPhone the chat needs the phone's grants. Messaging, stopping, closing a session and sending the agent a line need typing. Starting or restarting needs starting sessions and typing. Answering a question, and changing the goal or the instruction, need permissions. Without the grant that step is refused.

### Sub-sessions
<!-- learn
id: watchman-sub-sessions
title: Let Watchman answer sub-sessions
text: Hand over a session and Watchman also answers the questions and permission prompts of its sub-sessions.
area: development
level: power
kind: feature
since: 0.37.2
-->
A session's sub-sessions in the same workbench go to Watchman with it, theirs too: it answers their questions, reviews and permission prompts by the same rules. It does not merge, start or restart them, unless you hand one over itself or its target is handed over. They come back only with the parent. A finished parent is taken back on the Mac, in its **Watchman** button's menu, or on its target's panel.

### Decisions in the chat
<!-- learn
id: watchman-view-live-log
title: Follow the work in the goal chat
text: After a hand-over the Watchman chat logs commands, task statuses and sessions that finish, fail or wait for you.
area: development
level: power
kind: feature
since: 0.37.1
-->
Each decision shows in the chat as one line with **OK** and **Correct…**, as in the journal. **OK** turns it into **✓ OK'd** at once. The line under the chat says what the agent is doing now.

About once a minute the chat logs the work: commands checked and refused, task status changes, and sessions that finished, failed or have waited a few minutes.

### The side panel
<!-- learn
id: watchman-goal-merge-rule
title: Have Watchman merge less for one goal
text: In the Watchman view's side panel, click the line under **Merging** and pick a stricter rule for this goal.
area: development
level: power
kind: feature
since: 0.37.2
-->
- **Goal**, with its target's link. Under it: merged tasks and a bar by stage: merged, in review, coding, needs you, waiting, planned. A press opens Progress.
- **Done when**, with **Edit**: each criterion as met, not met or open, and the tasks it waits for. Click one for why, evidence and history. If one can't be checked, Watchman offers a clearer text.
- **The tasks are elsewhere**: a target outside the goal where the session works. Click to open it.
- **In work**, with **Report**: tasks that move now, those that need you first. A blocked task shows [what to do](watchman-blocked.md#unblock-a-task); others show a running tool call, a stall or a Watchman line that waits or failed. Click a task for what its agent does, its review rounds and **Diff ›**.
- **Next**: three planned tasks; "15 more ›" shows the rest.
- **22 merged**: **Show ›** lists them.
- **Decisions**, with **Journal ›**: the latest, new ones marked; yours from the chat start with "You:". Click one for the question, the answer, how sure it was, and **In chat ›**.
- **Merging**: who merges, set per project (**Project ›**); click it to have Watchman merge less for this goal.

### Progress
<!-- learn
id: watchman-view-task-progress
title: See a goal's progress at a glance
text: The bar under the goal in the Watchman view shows its tasks by stage; press it to open **Progress**.
area: development
level: next
kind: feature
since: 0.37.2
replaces: [watchman-view-progress]
changed: One bar now shows the tasks by stage, in place of the two bars.
-->

The bar under the goal opens Progress: the counters, a table of tasks by stage (plan, code, review, merged) with each task's review rounds, and today's timeline (status changes, criteria, Watchman's decisions, merges). **‹ Chat** goes back.

A long tool call, such as a test run, counts as work. When one call runs for 2 hours, Watchman asks once in the goal's chat on the Mac: "#421: tests run 2 h 10 min. Restart?". **Approve** stops that session and starts a new one on the same task. If the call ends first, the card closes and nothing restarts.

### Goal reached
When every criterion is met, Watchman stops, gives the session back and posts a report in the chat: the criteria, the tasks merged, its decisions, and what is left for you (such as merging the umbrella into main). **Finish session** cleans the session up, **New goal…** hands it over again, **Progress ›** shows the way there. The strip reads "Goal reached". The view and its report stay after a restart.

### On the iPhone
A session handed over with a goal opens a Watchman chat on the phone, and Watchman can be started there too: see [iPhone: Watchman](iphone-watchman.md).

## Using it
<!-- learn: none -->
1. Hand a session over with a goal; its strip reads "Watchman · 2/5 tasks · 6 h" and the view opens.
2. Read the side panel, open a row for detail, ask the chat for the rest.

## When it's empty or wrong
<!-- learn: none -->
- "Couldn't judge · retry": its last checks failed; it retries.
- "Couldn't read the goal again — this may be out of date": the panel shows the last good read and retries.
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
