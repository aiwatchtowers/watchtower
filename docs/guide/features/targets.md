# Targets

Targets are your own to-do list inside Watchtower: things you must do, follow up on or keep an eye on, each with a due date, an owner and a suggested next step. You write them, or you turn something Watchtower found (a track, a digest topic, a briefing item, an idea, a meeting note) into one.

Targets that belong to a Workbench board live on that board, not in this tab.

## Why use it

Slack and mail make promises easy and tracking them hard. A target keeps the promise next to the context that produced it, and the assistant can break it down, find the Jira tickets and transcripts behind it, and say what to do next. The **Today** section answers "what do I do now?" without a planning session.

## How it works
<!-- learn
id: targets-make-a-task
title: Turn anything into a target
text: Press **Make a Task** on a track, briefing item, idea or Inbox card; the target keeps a link to its source.
replaces: [targets-from-anything]
changed: The button is now called **Make a Task**.
area: tasks
level: next
kind: tip
since: 0.28.4
action: nav:targets
-->
<!-- learn
id: targets-reaction
title: Make a target with a ✅ reaction
text: React ✅ to a Slack message and it becomes a target linked to that message.
area: tasks
level: next
kind: tip
since: 0.24.0
requires: feature:reaction-commands
-->
<!-- learn
id: targets-next-step
title: Get a suggested next step
text: Open targets get a **NEXT STEP** card after each sync; its refresh button writes a fresh one.
area: tasks
level: next
kind: feature
since: 0.24.0
action: nav:targets
requires: feature:next-step
-->

**Every target starts from something you did.** That is the **New Target** composer, **Make a Task** on a track, an idea or a briefing item, **Create task** on a digest, **Target** on a recording's action item, a request to the chat, `watchtower remind`, or a ✅ reaction on a Slack message (Reaction Commands, on by default; depending on trust it may arrive as a proposal to approve). Each keeps a link back to its source.

**Creation never needs the AI.** **Create** saves the target exactly as written: the first line is the title, the rest is the **Intent**, and no due date is set. A first line longer than 120 characters is cut at a word for the title and kept whole at the top of the Intent. **Brainstorm** saves the target the same way first, then sends your text to its chat; if the AI is down, the target still exists and your text stays in the chat with the reason and **Retry**. **Retry**, or **Brainstorm** pressed again with the same text, sends it again in the same chat.

**A target splits into sub-targets.** Open it and tell its **Assistant** "break this down": the steps appear under it at once. To add a step yourself, press **Add sub-target** under **Dependencies** on the target's **Details** tab.

**The assistant works only on your instruction.** In a discussion it proposes changes as cards you **Approve** or **Reject**. On a direct instruction ("break this down", "set the deadline to Friday") it applies edits to this target and its new sub-targets at once.

**A brainstorm only proposes.** In a chat started with **Brainstorm** the assistant asks up to three questions, then proposes the target's text, and every change waits for your **Approve**, even with a tool you trust. It ends when you approve the text of this target or press **End Brainstorm** above the input. After the approved text the assistant waits for your next message; from then on the chat works as any other.

If you edit the Intent after a text was proposed, approving it changes nothing and the card says **The Intent changed after this text was proposed**. Ask for the text again.

A change to any other target on its line (sub-targets at any depth, parents) always waits for your **Approve**. It never touches siblings or unrelated targets, and never acts between your messages.

**The next step is refreshed by the daemon.** After each sync cycle the daemon writes a **NEXT STEP** card for every To Do, In Progress or Blocked target that has none, or whose text changed since the last one. It handles up to 100 targets per cycle and gives each 3 tries a day, so a target whose reply keeps failing stops until you edit it or tomorrow arrives.

**Dates are watched.** A snoozed target returns to To Do when its date passes. A target whose due date arrives is surfaced once as an attention item, so it shows in Catch Up's **For you** and the briefing's **Needs Attention**. Both happen in the daemon cycle, so they need the daemon running.

## Using it
<!-- learn
id: targets-new-create
title: Write a target in your own words
text: Press **⌘N** in **Targets**, write it, then **Enter** to save it as written or **⌘Enter** to brainstorm it.
replaces: [targets-new]
changed: **Enter** now only creates the target; the assistant starts with **Brainstorm** (**⌘Enter**).
area: tasks
level: basics
kind: shortcut
since: next
action: hotkey:new-target
-->
<!-- learn
id: targets-today
title: Start your day from Today
text: **Today** in **Targets** lists what is overdue, due today or high priority: what to do now.
area: tasks
level: basics
kind: feature
since: 0.24.0
action: nav:targets
-->
<!-- learn
id: targets-split
title: Split notes into several targets
text: Paste meeting notes or a ticket list into **New Target** and use **Split into several…** to review the proposals.
replaces: [targets-extract]
changed: The button is now called **Split into several…**.
area: tasks
level: next
kind: feature
since: next
action: nav:targets
-->
<!-- learn
id: targets-assistant
title: Let the assistant break it down
text: Open a target's **Assistant** and ask it to break the work down; changes to other targets wait for **Approve**.
area: tasks
level: next
kind: feature
since: 0.24.0
action: nav:targets
-->
<!-- learn
id: targets-snooze
title: Snooze a target
text: Right-click a target and choose **Snooze**: it comes back to To Do tomorrow, in 3 days or in a week.
area: tasks
level: next
kind: tip
since: 0.24.0
action: nav:targets
-->
<!-- learn
id: targets-move-to
title: File a target under another
text: Right-click a target and choose **Move to…** to put it under another one, or **Move to Top Level** to take it out.
area: tasks
level: next
kind: tip
since: 0.35.1
action: nav:targets
-->

1. Press **⌘N** in the Targets tab (or the **+** in the toolbar). Write the target in your own words.
2. Press **Enter** (**Create**) to save it as written; in Targets it opens on the right, on **Details**. Press **⌘Enter** (**Brainstorm**) to save it and open its chat. **Shift+Enter** adds a line.
3. To split a pasted blob (meeting notes, a ticket list) into several targets, use **Split into several…** and review the proposals first.
4. To think an open target through later, press **Brainstorm** beside **Intent** on its **Details**. It saves the Intent you are typing and sends the title and the Intent to a chat. A target that already has a conversation gets a new chat tab named **Brainstorm**.
5. Open a target. **Watch** holds custom tracks watching this goal ([Tracks](tracks.md)), **Links** can propose connections to other targets (**Suggest links**), and **Assistant** is the chat, with several chats per target.
6. Right-click a row for **Mark Done**, **Dismiss**, **Snooze** (**Tomorrow**, **In 3 days**, **In a week**) and **Delete…**.
7. To file a target under another one, right-click it and choose **Move to…**. Search, select the new parent and press **Return** or double-click it; **Show closed** also offers done and dismissed targets. **Move to Top Level** takes a sub-target out of its parent. Both parents' progress updates at once.

**Today** shows active targets that are overdue, due today, or high priority. **All Targets** holds the rest. The sidebar badge shows the overdue count in red when there are overdue targets, otherwise the active count.

Before the assistant runs a command, edits a file, reads outside the target's folder or fetches a page, its chat shows a card (**Run a command**, **Edit a file**) with the whole call, **Deny**, **Allow always “…”** and **Allow**. **Allow always** saves a rule in **Settings → Profile → Allowed without asking**. A command that chains several commands or touches credentials offers **Allow** and **Deny**, never **Allow always**; an unanswered card expires after 15 minutes. The same card appears in idea, track, meeting, review and **Not clear?** chats.

On a **NEXT STEP** card, the refresh button regenerates it on demand. After you edit the target or chat about it, a **Context changed since this step** strip appears with **Refresh step**. A target with no step shows **Suggest a next step** and **Generate**.

## When it's empty or wrong

- **"No targets yet"** is normal on a new install: targets appear when you, a button or a ✅ reaction creates one. Use **New target** or **Make a Task** on a track.
- **No next step on a target.** Only To Do, In Progress and Blocked targets get one. The daemon must be running, **Next Step Suggestions** must be on in Settings → Features (it is by default), and a target that failed 3 times today waits until tomorrow. **Generate** works at any time.
- **A card from the assistant didn't change anything.** Cards apply only after **Approve**. A proposal aimed outside the target's own line fails with an explanation instead of writing elsewhere.
- **A snoozed target hasn't come back.** It returns on the first daemon cycle after its date.
- **A move says "Couldn't move it".** The daemon makes the move, so it must be running; the banner over the list says why. A target never goes under itself or one of its own sub-targets.

## Related

[Tracks](tracks.md), [Digests](digests.md), the Workbench board for targets an agent works.

For developers: [docs/features/target-brief-chat.md](../../features/target-brief-chat.md)
