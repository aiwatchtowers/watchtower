# iPhone: Watchman

On the iPhone you can see which sessions [Watchman](watchman.md) has, and start a session that Watchman runs from the first minute. It is for anyone with a linked phone (see [iPhone](iphone.md)).

## Why use it

Hand a task over while you are away from your desk, and tell at a glance which sessions still need you.

## How it works

A Watchman session wears a shield, and its purple colour never stands alone. A workbench lists these sessions in a **With Watchman** block above the other sections (below **Asks**), one row per goal, with a count like **1 of 4 tasks** and the time. A line such as **2 sessions** under it opens the goal's [other sessions](watchman-sub-sessions.md), which keep their workchat; you can write there.

The goal's row opens a screen with the goal, **Chat with Watchman** and **Latest in the journal**. **Progress** and the criteria are one tap away. **Progress** shows what each task does now and what each criterion waits for. Its times stop while your Mac is asleep. Changes Watchman proposes there are cards with **Approve** and **Reject**. **OK** and **Correct…** on a decision send your judgement; the first one wins, wherever it was made.

Your Mac types a correction only into the live session, never starting one or using the clipboard, and only while the phone may type. Until it reports, the phone says "Saved. Your tower sends it to the session when it can." A failed one reads **Not sent — …** with the reason; press **Retry** in the journal on your Mac. One the session did not confirm may have been sent: look at its terminal on your Mac.

## Using it

### Start a session with Watchman
<!-- learn
id: iphone-watchman-start
title: Start Watchman from your iPhone
text: Tap **Watchman** on a board target, check the goal and press **Start with Watchman**.
area: iphone
level: next
kind: feature
since: 0.36.0
-->

1. On a board target tap **Watchman**, or open **New session** and pick **Watchman** under **Who runs it**. Without a target, write the **Task**.
2. Check **Goal** and **Done when**. A target's draft comes by itself. Without a target, press **Draft goal and criteria**; it also appears after a failed draft or a reached goal.
3. Pick who merges or approves documents, if the project has not chosen.
4. Press **Start with Watchman**. The steps run from **Sent to your tower** to **Watchman works on it**; you can leave the screen, or tap **Open Watchman** at the end.

The phone needs **Start sessions from this phone** on, and your Mac must allow it permission answers, typing and starting sessions. See [Let the phone do more](iphone.md#let-the-phone-do-more).

### Watch or take back a session
<!-- learn: none -->
A session you can hand over shows a shield in its header, and **Hand to Watchman** in **⋯**. It asks for a goal, **Done when** lines and, if the project has not chosen, who approves the design, spec and plan and who merges: you or Watchman. It needs your Mac on and the phone allowed to answer permission prompts.

Once handed over, **⋯** on the session and in the Watchman chat has **Progress**, **Goal and criteria…**, **Instruction…**, **Journal for this session** and **Take back**; a session handed over without a goal has the same entries, except **Instruction…**, behind the shield in the toolbar. A session Watchman has through its parent or target has neither **Instruction…** nor **Take back**. A reached goal shows **Finish**, **New goal…** and **Progress**.

### Talk to Watchman
<!-- learn
id: iphone-watchman-chat-queue
title: Write to Watchman while it works
text: Tap **Chat with Watchman** and send; your Mac runs it next. **Take back** returns a message that still waits.
area: iphone
level: next
kind: feature
since: 0.37.2
-->

Tap **Chat with Watchman**. The chat is its own screen with the goal in one line on top. The field empties as soon as you send, and the line under your message goes from **Sending…** to **Received**.

You can write while Watchman answers or runs a check. Your Mac keeps the message and runs it next, five at most. **Take back** under it returns the text to the field, as long as it still waits.

A message Watchman cannot start comes back to the field. Its files do not come back: attach them again. If the chat was closed, the session screen says so.

Once nothing of the goal is handed over any more, a parent target included, waiting messages no longer run: they come back. That is what usually happens when you take the last session back or the goal is reached. Such a text is kept in Watchman's chat, not in the workchat, so you see it after the next hand-over.

After more than 30 minutes of waiting on your Mac, Watchman only reads the message and says so under it. Send it again if it still counts.

## When it's empty or wrong
<!-- learn: none -->
A start that did not finish stays with its goal and criteria, on the target or in **New session**, until you press **Dismiss**, Watchman gets the session, or you start Watchman again for the same target, or again without a target.

- **Five messages wait for Watchman already. Send this one later.**: wait for an answer, or take one back.
- **Watchman couldn't start this message.**: send it again from the field.
- **Not handed to Watchman**: the session runs without Watchman. Press **Try again** (it may open the filled hand-over form first) or **Open the session**; if that session is over, press **Start with a new session**.
- **Not confirmed by your tower**: your tower never confirmed the hand-over (it may have restarted). Press **Open the session** and look: if it is not a Watchman chat, press **Hand to Watchman**.
- **Session may have started**: press **Show sessions** and look before you start again. If it is there, open it and tap the shield.
- **This iPhone may not hand sessions to Watchman.**: allow what the line names (permission answers, typing, starting sessions) on your Mac.
- **Start sessions from this phone is off in Settings.**: turn it on.
- **Update Watchtower on your tower**: Watchtower there is too old for this.
- **Watchman already works on this task.**: press **Open it**.
- **The goal changed on your tower. Check it and start again.**: read the new goal, then start.
- **OpenCode can't enforce Watchman's limits…**: OpenCode did not load Watchtower's plugin within 30 seconds of its start, so the session was not handed over. See [OpenCode](workbench/opencode.md).
- **Restart Watchtower's terminal host, then start the session.**: the Mac still runs sessions in an older helper. See [Updates and quitting](workbench/updates-and-quitting.md).
- **Not delivered** offers no **Retry** for a start your Mac got and never finished; check Workbench. A start that never reached the Mac has **Retry**.

## Related
<!-- learn: none -->
- [Watchman](watchman.md)
- [The session's Watchman view](watchman-view.md)
- [iPhone: the workchat](iphone-workbench.md)

For developers: docs/features/watchman.md
