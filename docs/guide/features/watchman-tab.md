# Watchman tab: the project console

Each workbench has a **Watchman** tab, next to **Session** and **Board**. It says where the project stands, holds Watchman's journal and the cards that wait for you, and has a chat that runs the project when you tell it to. The iPhone shows the same tab as the workbench's **Watchman** segment.

## Why use it

You hand sessions to [Watchman](watchman.md) and come back later. One place tells you what happened, what waits for you and what to do next. You can also steer every session with one line: "stop #58 and restart it on the plan", "hand #62 to Watchman".

## How it works

The tab is a feed, newest at the bottom; earlier days are folded ("▸ Yesterday · 14 events, 3 messages").

- **Now**: one paragraph about the whole project, with its time and what triggered it, and **Refresh**. A light AI model rewrites it after something happens (a session starts or finishes, an ask opens or is answered, a card moves), at most once every 5 minutes. It never acts.
- **Sessions**: one group per session Watchman worked on, with what it decided, folded to one line.
- **Merge is yours**: a branch Watchman approved whose merge your project leaves to you, with **Open PR** (only when the PR's link is known) or the commands and **Copy**, then **I merged it**.
- **Coach cards**: the [coach's](agent-coach.md) suggestions for this workbench, with **Accept** and **Decline**.
- **The chat**: your lines, its answers, and under each answer one line per thing it did, with **undo** where an undo is possible.

The chat acts only on what you write, right away and without asking, inside the [limits](watchman.md#edit-what-it-learned-and-its-limits) you set. It can start, stop, restart and message sessions, hand them to Watchman or take them back, set a goal, move board cards, and change the instructions, the board columns and the project's Watchman settings. One thing waits for you: a change that gives Watchman more freedom (**Who merges** set to Watchman, a document's approval given to Watchman) becomes a card with **Confirm** and **Cancel**. The first hand-over on a workbench also turns on learning and Agent analytics there. The chat never merges, pushes, releases or messages people, and it reads no Slack, Jira or mail.

## Using it

### Talk to the project
<!-- learn
id: watchman-tab-chat
title: Run a project from one chat
text: In a workbench's **Watchman** tab, write what you want ("restart #58"): the chat does it, each step with **undo**.
area: development
level: power
kind: feature
since: 0.31.0
-->

1. Open the workbench's **Watchman** tab.
2. Write in the field at the bottom ("Ask about the project, nudge a session, change the setup…") and press ⌘↩.
3. Read the action lines under the answer: ✓ done, ⊘ refused with the reason, ✗ failed. **Open #62** shows that session.
4. Press **undo** on a line to put that change back. It works while nothing changed the same thing since; a take-back can be undone for about half a minute.

The ⋯ menu has **Clear chat**: the messages go on every device, what the chat did stays in the feed. The gear and the workbench's ⋯ menu open **Project Setup…**: the workflow, the board columns and Watchman's settings (**Who merges**, **Who approves**, **Limits**, **Learning**, **Learned rules**).

### Read the night's journal
<!-- learn
id: watchman-tab-journal
title: Read what Watchman decided overnight
text: Open a workbench's **Watchman** tab to see each session's decisions, what waits for you and what it cost.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-journal]
changed: The journal moved from the Inbox into each workbench's **Watchman** tab.
-->

Home's **Journal ›** opens the **Watchman** tab of the workbench Watchman worked in last; a session's **Journal** opens its own workbench's tab. Each session group lists what Watchman chose, why and how sure it was (**Unsure** in this version). A parked item says why and has **Open session**. What waits for your hands (a hard limit, a failure, a stopped agent, a review with questions) also stays in **Inbox → Watchman** under **WAITING FOR YOU**, whose **Open the journal** brings you here.

### OK and Correct…
<!-- learn
id: watchman-tab-feedback
title: Teach Watchman from its night
text: In a workbench's **Watchman** tab, press **OK** on a decision you agree with, or **Correct…** to say what you'd pick.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-feedback]
changed: The buttons moved from the Inbox into each workbench's **Watchman** tab.
-->

**OK** keeps a decision and teaches it to Watchman. **Correct…** asks what you would have decided and types it into the session, or, if it ended, starts a new one on its target (not handed to Watchman); one from the iPhone goes only into a session live on your Mac, if the iPhone may type. If not, you see "Not sent — …" with **Retry**.

### On the iPhone

A workbench's **Watchman** segment shows the same Now, feed and chat. The phone can write to the chat, **undo**, **Confirm** or **Cancel**, **Refresh**, **Clear chat** and settle a merge card. **Accept**/**Decline** of a coach card and **OK**/**Correct…** stay on your tower: the phone says "Decide on the Mac" (or "Decide on your tower"). The chat needs the phone's chat permission; where your company allows only the workbench on the phone, the segment keeps the journal, the merge cards and Project setup. A tap that waited more than 10 minutes for an asleep tower is dropped, and a chat line that old only gets an answer, not actions.

## When it's empty or wrong

- **No sessions handed**: nothing was handed to Watchman in this workbench yet.
- "paused — Refresh to update" under Now: background AI is paused, so Now is not rewritten by itself; **Refresh** rewrites it once.
- "could not refresh" under Now: the last rewrite failed; the feed below is live.
- "Interrupted — result unknown." on an action line: the chat stopped mid-step; check the session or setting it names, then say it again.
- "changed after — not undone": something else changed the same thing after the chat; change it by hand.
- No **Open PR** on a merge card: the PR's link is unknown; open it from GitHub, then press **I merged it**.

## Related

- [Watchman](watchman.md)
- [Watchman finishes the target](watchman-finish.md)
- [Agent coach](agent-coach.md)

For developers: docs/features/watchman-orchestrator.md
