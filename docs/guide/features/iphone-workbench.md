# iPhone: the workchat

On the Watchtower iPhone app, a Workbench session opens as its chat: what you and the agent said, the prompts and asks waiting on you, and a field to write to the session. It needs a linked phone (see [iPhone](iphone.md)).

## Why use it

Follow an agent away from your desk, add a line, answer its question.

## How it works

The phone gets no terminal output. The Mac sends the session's dialog only while the screen is open and five minutes after, refreshing it every few seconds while the agent works. You see your lines, the agent's text and Watchtower's notes, no tool calls; the newest 300 entries, with **N earlier messages — open on the tower** above them.

The phone keeps the last 20 chats, up to 7 days, encrypted on the phone only. A kept chat shows at once with **as of 12 min ago** under it; the fresh one replaces it. A long chat shows its newest 40 messages first.

A Claude Code session takes your line while it works and reads it at its next step. A Codex session takes your line when idle: while it works, the Mac holds the line until Codex stops. If the Mac refuses a line, the line shows the Mac's reason. Writing needs **Type into sessions from this phone** and the Mac's **Allow…**; see [Let the phone do more](iphone.md#let-the-phone-do-more).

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

The old Now screen is the top of **Inbox**. Tab roots have no large title: the top row is the status chip plus its actions: **All ▾** and **Tune** on Inbox, New chat on Chats. It starts with your tower: **MacBook Pro · online**, or **asleep · last seen 40 min ago** once its heartbeat is over 35 minutes old. Then:

- **Waiting for you**, newest first, while something waits: asks, permission prompts, failed runs you can **Continue**. Suggested answers are one-tap chips; if many or long, **Answer…** opens the ask. Once answered, it shows **Sending answer…**, **Answer waiting to send**, **Answer not delivered** with **Retry**, or why the tower refused it, with **Retry** when trying again can help, else **Dismiss**. Past 20: **N more on your tower**.
- **Working**: sessions whose agent works, with a timer (**as of 40 min ago** while the Mac is asleep).
- **Ended**: sessions that stopped, finished or failed in the last 24 hours. A session with an open ask shows as that ask. **Clear** hides them all on this phone; **Seen** (hold a row) hides one.
- **Next meeting**, with **Record** from 10 minutes before it starts to 10 minutes after. **Apps** shows it too if it is today. The Mac's Inbox follows **Ended**, with its own **Waiting for you**.

The **Inbox** tab's badge counts asks, permission prompts and failed runs to continue on the tower on screen, plus the Inbox's waiting rows. The app icon counts only the first part, over all your towers.

A workbench opens on its sessions, split as on **Inbox** (checks count as waiting), then **N older** folded. **N closed** at the end holds answered asks. The board's counts show on **Board**; a group there counts its sub-targets as **0/2 · 1 archived**: done of those on the board, then archived, and **N more on the tower** for any the phone lacks.

### Follow a session
<!-- learn
id: iphone-workchat-reopen
title: Reopen a recent chat at once
text: The phone keeps your latest chats; one reopens at once with **as of** under it and is replaced when the tower answers.
area: iphone
level: next
kind: tip
since: 0.30.3
-->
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

Tap a session in **Inbox** or a workbench. The top shows the workbench, the title and one state line: a timer like **Working · 3:14** while the agent works, an age like **Needs approval · 1m** while it waits on you. **Brief** opens what the session was told at start. The agents button (**✓ N** once all finish) opens **Working** and **Done · N**; a row opens its read-only chat.

Under it, once the turn is over, a card says what's next: a finished session's summary, PR and **Report**; after an error, **Continue** and **New session** on its target; a session no longer running, **New session**. The phone can't restart a session.

### Answer what waits at the bottom

A permission prompt and the session's open asks sit at the end of the chat. **Allow once** and **Deny** answer the prompt (see [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)). A question with suggested answers takes one tap; other asks have **Open** for the full form.

The full form has **Open session** (the chat that asked) and **Task #N** (its board target), each only when the phone has it. If you had that chat open lately, the agent's last message shows above the question.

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

Type into **Message the session…** and send. Your line shows under it:

- **Queued · the agent reads it at its next step**: a Claude Code session took it while working.
- **Sent**: the agent was idle and got it at once.
- **Queued · sends when the agent stops**: the Mac holds it until the session can take it, with **Cancel**.
- **Typed into the session — press Return on the tower**: text was already typed there.

### Stop, finish or see the report

The **⋯** menu has **Stop**, **Finish** (the agent wraps up), **Interrupt**, **Report and timeline** and **Open board target**. **Stop** and **Interrupt** need **Type into sessions** and the Mac's **Allow…**. Codex takes no **Interrupt** from the phone. Tasks merged into their parent's branch count apart: "1 / 3 targets · 1 merged".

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

The **Board** opens on **Waiting for me** (an ask or permission prompt on the target or its session), else **Sessions running**, else **All**. **High**, **Blocked**, **Done** and **Archive** sit beside them. Search by title, `#number` or branch covers the whole board, archive too. Lanes follow the Mac's columns. Under **All**, groups and the **Backlog** and **Done** lanes start folded (remembered).

Your board changes show at once; until your tower confirms they read **Sending…**, or **Waiting for your tower** while it is asleep; a refused one goes back with **Your tower could not make this change**.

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

A workbench with automations has an **Automations** tab beside **Sessions** and **Board**. **Run** starts one on the Mac now, as **Run now** does there; a recipe that asks first asks on the phone. Each row shows its last run, or **Running**. Your run reads **Sending…**, then **Received by your tower**. Confirm, edit or switch recipes on the Mac; results land in its **Inbox**. Running needs the same allow as starting sessions (see [Let the phone do more](iphone.md#let-the-phone-do-more)).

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

While a session runs and the phone was in touch in the last 24 hours, the Mac does not sleep on its own. Turn this off under Settings → **Mobile** → **Keep this Mac awake for the iPhone**.

## When it's empty or wrong

- **Asking your tower…** then **Your tower has not sent this chat yet. Is it awake?**: it is asleep or offline; the chat appears once it answers.
- **as of 12 min ago** under the chat, after a minute **Is it awake?**: the phone's kept copy; the tower has not answered.
- **Unlock this iPhone to see the chat.**: it is sealed while the phone is locked.
- **<tower> is asleep · last seen 40 min ago. New lines go when it wakes.** above the chat, **Waiting for your tower** under the field and your line, and a state line that reads **as of 40 min ago**: no check-in for over 35 minutes.
- **Answer the request above** or **Needs approval on the tower** instead of the field: the agent waits on a permission prompt, and nothing else goes to it until that is answered.
- No field: typing is off for this phone; the bar says why, with **Turn On**. On a Codex session with a Mac that has not been updated, the bar says **Write to Codex sessions on the tower.**
- **Confirm on the tower** beside an automation: it changed since you confirmed it; confirm it in its tab. **Off**: turned off there. **Not allowed**: the Mac has not allowed this phone to start sessions. A refused run shows why in red; **Dismiss** clears it.

Not syncing? See [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md).

## Related

- [iPhone](iphone.md)
- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)
- [Sessions](workbench/sessions.md)
- [iPhone: work alerts](iphone-alerts.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
