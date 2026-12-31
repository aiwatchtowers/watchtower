# iPhone: the workchat

On the iPhone, a Workbench session opens as its chat: what you and the agent said, the prompts and asks waiting on you, and a field to write to the session. It needs a linked phone (see [iPhone](iphone.md)).

## Why use it

Follow an agent, write to it, answer it.

## How it works
<!-- learn
id: iphone-workchat-reopen
title: Reopen a recent chat at once
text: The phone keeps your latest chats; one reopens at once with **as of** under it and is replaced when the tower answers.
area: iphone
level: next
kind: tip
since: 0.30.3
-->

No terminal output reaches the phone. The Mac sends the dialog while the screen is open and five minutes after, every few seconds while the agent works. You see your lines, the agent's text and Watchtower's notes, no tool calls; the newest 300 entries, with **N earlier messages — open on the tower** above them.

The phone keeps up to 20 chats from the last 7 days, encrypted. A kept chat shows at once with **as of 12 min ago** under it until the fresh one arrives. A long chat can show its newest 40 messages first, under **Loading earlier messages…**. A chat opens where you left it: [Where a chat opens](where-a-chat-opens.md).

Claude Code takes your line at its next step, even while working. Codex, OpenCode, Antigravity and Copilot take it once idle; the Mac holds it. A refusal shows why. Writing needs **Type into sessions from this phone**, and typing allowed on the Mac; see [Let the phone do more](iphone.md#let-the-phone-do-more).

## Using it

### Now and sessions
<!-- learn
id: iphone-now-answer-chips
title: Answer from Inbox in one tap
text: A question's suggested answers are chips on the phone's **Inbox**; finished sessions move to **Ended**.
area: iphone
level: basics
kind: feature
since: 0.28.3
-->

The top of **Inbox** is the old Now. The top row is the status chip and its actions (**All ▾**, **Tune** on Inbox, New chat on Chats). It starts with your tower: **MacBook Pro · online**, or **asleep · last seen 40 min ago** after 35 minutes without a heartbeat. Then:

- **Waiting for you**, newest first, while something waits: asks, permission prompts, failed runs you can **Continue**. Suggested answers are one-tap chips; many or long ones open via **Answer…**. Once answered, it shows **Sending answer…**, **Answer waiting to send**, **Answer not delivered** with **Retry**, or why the tower refused it, with **Retry** if a retry can help, else **Dismiss**. Past 20: **N more on your tower**.
- **Working**: sessions at work, with a timer (**as of 40 min ago** while the Mac is asleep).
- **Ended**: sessions that stopped, finished or failed in the last 24 hours. One with an open ask shows as that ask. **Clear** hides them all on this phone; **Seen** (hold) hides one.
- **Next meeting**, with **Record** from 10 minutes before it starts to 10 minutes after. **Apps** shows it too if today. The Mac's Inbox follows **Ended**.

The **Inbox** tab's badge counts the waiting rows plus the tower's asks, prompts and failed runs on screen; the app icon counts only the latter, over all towers.

A workbench opens on its sessions, split as on **Inbox** (checks count as waiting), **N older** folded. **N closed** at the end holds answered asks. A group on **Board** counts its sub-targets as **0/2 · 1 archived**: done of those on the board, then archived, and **N more on the tower** for any the phone lacks. Merge cards sit on top; **Project Setup…** ends the title menu.

### Follow a session
<!-- learn
id: iphone-workchat
title: Steer a session from your iPhone
text: Tap a session on the phone to follow its chat, answer what waits and send it a line while it works.
area: iphone
level: next
kind: feature
since: 0.26.0
replaces: [iphone-session-chat]
changed: A session's chat on the phone now takes your lines and answers.
-->
<!-- learn
id: iphone-session-next-step
title: See what a session needs next
text: A session on the phone ends with a card: its summary and **Report**, or **Continue** after an error.
area: iphone
level: next
kind: tip
since: 0.28.3
-->
<!-- learn
id: iphone-workchat-live
title: See the agent work from your phone
text: A session's chat on the phone shows the agent's current tool with a timer, and **Agent took it** under your line.
area: iphone
level: next
kind: feature
since: 0.32.0
-->

Tap a session in **Inbox** or a workbench. The top shows the workbench, title and one state line: a timer like **Working · 3:14** while the agent works, an age like **Needs approval · 1m** while it waits for you. **Brief** opens the session's start prompt. The agents button (**✓ N** once all finish) opens **Working** and **Done · N**; a row opens its read-only chat.

While the agent works, a line above the field or its hint shows its tool and what it runs, or **Thinking…**, with a timer; between tools, **Last · <tool> · <summary>**. With the Mac away or a kept chat, the timer reads **as of <time>**. Once the turn is over, a card says what's next: a finished session's summary, PR and **Report**; after an error, **Continue** and **New session** on its target; a session no longer running, **New session**; this card can't restart one.

### Answer what waits at the bottom

A permission prompt and the session's open asks sit at the chat's end. **Allow once** and **Deny** answer the prompt ([more](iphone-agent-prompts.md)). Suggested answers take one tap, other asks **Open** the full form; a failed answer says why.

The full form has **Open session** (the chat that asked) and **Task #N** (its board target), each only when the phone has it. If you opened that chat lately, the agent's last message shows above it.

### Write to the session
<!-- learn
id: iphone-write-to-codex
title: Write to a Codex session from the phone
text: Send a line to a Codex session from the phone; the Mac hands it over once Codex finishes its turn.
area: iphone
level: next
kind: tip
since: 0.27.0
-->

Type into **Message the session…** and send; **+** [adds images](iphone-images.md). The field grows to five lines, then scrolls and keeps the line you are writing in view. Your line shows under it:

- **Queued · the agent reads it at its next step**: a Claude Code session took it while working.
- **Sent**: the agent was idle and got it at once; then **Agent took it** once the phone sees it working, until the line shows in the chat.
- **Queued · sends when the agent stops**: the Mac holds it until the session can take it, with **Cancel**.
- **Typed into the session — press Return on the tower**: text was already typed there.

### Stop, finish or see the report

**⋯** has **Stop**, **Finish** (wrap up), **Interrupt**, **Report and timeline**, **Open board target** and [**Close Session…**](iphone-close-session.md). **Stop**, **Interrupt**, **Close Session…** need **Type into sessions** and typing allowed on the Mac. Codex, OpenCode, Antigravity and Copilot take no phone **Interrupt**.

### Find a target on the board
<!-- learn
id: iphone-board-find
title: Find a task on the phone's board
text: Search the phone's **Board** by title, `#number` or branch, or tap **Waiting for me** for what needs you.
area: iphone
level: next
kind: feature
since: 0.28.3
-->

The **Board** opens on **Waiting for me** (an ask or prompt on the target or its session), else **Sessions running**, else **All**. **High**, **Blocked**, **Done** and **Archive** sit beside them. Search by title, `#number` or branch covers the whole board, archive too. Lanes follow the Mac's columns. Under **All**, groups and the **Backlog** and **Done** lanes start folded (remembered).

Your board changes show at once; until your tower confirms they read **Sending…**, or **Waiting for your tower** while asleep; a refused one reverts with **Your tower could not make this change**.

### Run an automation

<!-- learn
id: iphone-workbench-run-automation
title: Run workbench automations from iPhone
text: Open a workbench's **Automations** tab on the phone and press **Run**; the Mac runs it now.
area: iphone
level: next
kind: feature
since: 0.26.2
-->

Workbenches with automations get an **Automations** tab. **Run** runs one on the Mac now; a form opens first ([Start form](automations-start-form.md)), a recipe that asks first asks here. Rows show the last run or **Running**; yours reads **Sending…**, then **Received by your tower** (**Waiting for your tower** offline). Confirm, edit or switch recipes on the Mac; results land in its **Inbox**. Run needs the same allow as sessions ([Let the phone do more](iphone.md#let-the-phone-do-more)).

### Keep the Mac awake for the phone
<!-- learn
id: iphone-keep-mac-awake
title: Keep the Mac awake for the phone
text: While a session runs and the phone is in touch, the Mac stays awake; switch it in Settings → **Mobile**.
area: iphone
level: power
kind: tip
since: 0.26.0
-->

While a session runs and the phone was in touch in the last 24 hours, the Mac does not idle-sleep (a sleep you ask for still happens). Switch it off under Settings → **Mobile** → **Keep this Mac awake for the iPhone**.

## When it's empty or wrong

- **Asking your tower…** then **Your tower has not sent this chat yet. Is it awake?**: it is asleep or offline.
- **as of 12 min ago** under the chat, after a minute **Is it awake?**: the kept copy; the tower is silent.
- **Unlock this iPhone to see the chat.**: it is sealed while locked.
- **<tower> is asleep · last seen 40 min ago. New lines go when it wakes.** above the chat, **Waiting for your tower** under the field and your line, and a state line **as of 40 min ago**: no check-in for over 35 minutes.
- **Answer the request above** or **Needs approval on the tower** instead of the field: the agent waits on a permission prompt; nothing else goes to it until you answer.
- No field: typing is off for this phone; the bar says why, with **Turn On**. On a Codex session with an older Mac app, the bar says **Write to Codex sessions on the tower.**
- **Confirm on the tower** beside an automation: changed since you confirmed it; confirm again in its tab. **Off**: turned off there. **Not allowed**: the Mac has not allowed this phone to start sessions.

Not syncing? See [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md).

## Related

- [iPhone](iphone.md)
- [iPhone: Watchman](iphone-watchman.md)
- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)
- [Sessions](workbench/sessions.md)
- [iPhone: work alerts](iphone-alerts.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
