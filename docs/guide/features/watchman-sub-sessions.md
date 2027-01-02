# A goal's other sessions

When [Watchman](watchman.md) has a goal, one session shows the [Watchman view](watchman-view.md). The goal's other sessions, such as sub-sessions, keep their own terminal and Workchat. This page is for when you want to look into one, write to its agent, or hold back a merge.

## Why use it
<!-- learn: none -->

You can step into any session of the goal and say something to the agent that does the work. Watchman goes on with its job, and it takes your words into account.

## How it works
<!-- learn: none -->

- **Your line goes straight to the agent**, as in any session. Watchman does not pass it on or change it.
- **Watchman reads it too**, before it answers a question, reviews or merges there. If you wrote "wait for me with this", the question stays yours. While you are writing, it holds its answer until a minute after your last line.
- **Any line you write after the review leaves the merge to you**, even "thanks". Watchman does not judge what it says.
- Your words never allow what [stays yours](watchman-blocked.md#what-stays-yours): a push to main still needs your **Allow**.

Watchman reads only sessions it has. What you write in another session does not reach it.

## Using it

### Open a session of the goal
<!-- learn
id: watchman-sub-sessions-open
title: Step into a session under Watchman
text: Click **N sessions** under a goal's row in the sessions panel, then a session, and write to its agent.
area: development
level: power
kind: feature
since: next
-->

**On the Mac**, the sessions panel shows one row per goal. Under it, **▸ 3 sessions · 1 waiting for you** folds the others. Click the line, then a session: its terminal or Workchat opens, and you can type.

To get back, click **With Watchman · “…”** on the session's strip (a shield in a split). It opens the session with the Watchman view.

**On the iPhone**, the workbench's **With Watchman** block has one row per goal and the same line under it. Tap the line, then a session: its workchat opens. Tap **With Watchman · “…”** on top to get back.

### Find Take back and Instruction…
<!-- learn: none -->

- **Instruction…** and **Journal**: right-click the **With Watchman** line on the Mac. On the iPhone, **Journal for this session** is behind the shield in the session's header; **Instruction…** is there only for a session you handed over by itself.
- **Take back**: on the **Watchman** button of the session with the Watchman view, or on the target's panel. A sub-session comes back only with its parent. On the iPhone, **Take back** works only for a session handed over by itself.
- On the Mac, a session you handed over by itself keeps its own **Watchman** button, with **Instruction…**, **Journal** and **Take back**.

### Hold a merge, or let it go on
<!-- learn
id: watchman-sub-sessions-hold-merge
title: Stop a merge with one line
text: Write in any session of the work after Watchman's review, and the merge waits for you on a card.
area: development
level: power
kind: feature
since: next
-->

Write anything in one of the sessions whose work goes into the merge. The card in **Inbox → Watchman** (iPhone: atop **Sessions**) then reads, for example, "PR #12 is approved and green. You wrote after the review, so merging into main is yours."

- **To merge**, do it yourself: press **Open PR**, or copy the command on a task's card. It stays yours for this review, even if you change **Who merges**.
- **If you asked for changes**, let the agent finish them. Watchman reviews again with your line read, and after its approval it merges as **Who merges** says.

When an agent runs the merge itself, your line stops that too. The agent reads that the merge waits for you, and the stopped command is in **Inbox → Watchman**. Press **Allow** to let that one merge through, whatever you wrote. The agent has 30 minutes to run it; if a new commit came before you pressed, you are asked again.

A conversation that **is gone** or a session that **is not handed to Watchman** stops the agent's merge the same way. For this card press **Allow**: **Approve** alone does not start the agent's merge.

Write "do not merge yet" before the review, and Watchman leaves the review to you.

### Approve a review left to you
<!-- learn: none -->

Watchman leaves the review to you when it can't know whether you asked to wait. Open the session's [Review](workbench/diff-review.md) and press **Approve**: that says you know what you wrote in all these sessions.

After **is gone** or **is not handed to Watchman**, your approval lets the branch go on, and Watchman does its own merge as **Who merges** says. After any other reason, merge it yourself. A merge the agent runs itself waits for **Allow** on its card.

## When it's empty or wrong
<!-- learn: none -->

- **"the conversation of “…” is gone; check that you did not ask to wait"**: the agent's record of it was deleted before Watchman read it to the end. Answer or approve yourself.
- **"“…” is not handed to Watchman; check that you did not ask to wait there"**: a session of this work is not Watchman's, so it did not read it. Approve yourself, or hand the session over.
- **"could not read what you wrote in this session"**: three tries failed. Decide it yourself.
- **"you wrote more in these sessions than Watchman can read before a merge"**: review and merge it yourself.
- **The iPhone shows no card for a review of an agent's changes left to you**, whatever the reason: look in **Inbox → Watchman** on the Mac. A document left to you stays open in **Asks** on both. On the iPhone, a question Watchman closed for you is under **N closed** at the bottom of the workbench; open it to read the reason.
- **"could not save what you wrote in this session"**: Watchman did not close the session, so your words are not lost. Close it yourself when you don't need them.
- **The agent reads "try again in a minute"**: you were writing, or your lines could not be read in time. The agent repeats the command; you need do nothing.
- **Your approval did not start the merge**: the work had uncommitted changes, or you pressed **Mark done** on its card: merge it yourself. Or its parent session still works on the same branch and lands it.
- **"That session no longer exists."**: the session with the view was closed. Pick another one in the panel.
- **The view opened in another session**: the one that had it finished, and the goal's next session took it over.

## Related
<!-- learn: none -->

- [Watchman](watchman.md)
- [The session's Watchman view](watchman-view.md)
- [Watchman finishes the target](watchman-finish.md)
- [iPhone: Watchman](iphone-watchman.md)

For developers: docs/features/watchman-owner-lines.md
