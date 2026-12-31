# Inbox

The Inbox is where what waits on you lands, and where your automations put what they make. What needs you comes first; the selected card opens beside it.

## Why use it

**Waiting for you** lists the draft Jira issue your :ticket: reaction asked for, and a Slack ping: press **Approve** on one, **Reply…** on the other.

## How it works

### The list and the card
<!-- learn
id: inbox-list-card
title: See what waits first in the Inbox
text: The Inbox lists what waits on you first; click a row and its card opens beside the list with its buttons.
area: communication
level: basics
kind: feature
since: 0.29.12
action: nav:inbox
-->

The list has these groups, each with its count:

- **Waiting for you**: approvals, due reminders and the rows that wait on you (a message to answer, an idea to judge). The selected row shows its buttons in place. On **All** only, rows older than 7 days fold under **Older than 7 days** at the end.
- **Today**: today's cards, newest first; a dot marks an unread one.
- **Earlier**: everything older. It starts folded.
- **Folded by your rules** (on **All**): messages [your rules](inbox-tune.md#say-what-matters-to-you) fold, each with its rule. Starts closed; nothing in it notifies or counts as waiting. Click one to answer or close it.

The card pane's header has segments (**Card**, **Automation**; the brief adds **Today** and **History**) and **⋯**; its status bar holds the state and buttons.

### Folders and the menu
<!-- learn
id: inbox-folders
title: Sort the Inbox into folders
text: Press **New Folder…** in **Inbox ⌄**, then **Move to Folder** in an automation card's **⋯** to send its cards there.
area: communication
level: basics
kind: feature
since: 0.28.0
action: nav:inbox
replaces: [inbox-filters]
changed: The filters above the list are gone; folders you arrange replace them.
-->
Press **Inbox ⌄** above the list. **All** shows the root's cards plus whatever waits in shown folders. **Needs approval** and **Waiting for me** filter the list; your folders follow as a tree with counts. Your pick is remembered.

An automation's cards go to its folder, the root unless you moved it. **Move to Folder** moves the automation, so its earlier cards move too; a recipe can also name a folder for one card ([which folder a card goes to](automations-inbox-buttons.md#which-folder-a-card-goes-to)). Folders nest 3 deep, up to 100, titles up to 60 characters.

### What waits and what doesn't
<!-- learn: none -->

A folder shows what waits on you, or its unread cards in a quieter number. The sidebar badge, like the iPhone's, counts what has waited under 7 days in the folders you see; a hidden folder leaves it. An unread report never raises it.

The root also holds these entries:

- **Morning brief**: today's day or its placeholder, else the newest while it is unread or older days exist. Past days sit behind **History** on the card (30 days, **Older…** for more) and count nowhere.
- **Track my threads**: your [tracks](tracks.md), with **Stopped · N** at the end.
- **Idea finder**: [ideas and decisions](ideas-and-decisions.md); those to judge sit under **Waiting for you**.
- **Messages**: only before **Waiting for me** has run, or after it failed.
- **Thread brief**: a reaction's thread summary, for 24 hours. It never counts.

### Needs approval
<!-- learn
id: inbox-needs-approval-close
title: Approve what the assistant proposes
text: Proposed actions and due reminders wait in **Needs approval**; **Reject** also closes a failed one you won't retry.
area: communication
level: basics
kind: feature
since: 0.32.0
action: nav:inbox
replaces: [inbox-needs-approval]
changed: Reject closes a failed action; one unanswered for 7 days or bound for a gone Slack workspace closes itself.
-->

**Needs approval** holds every action waiting for you, whatever started it, and every reminder once due. It can't be moved, renamed, hidden or deleted. An approval card has **Approve**, **Reject** and **Edit…**; after a failure, **Retry** or **Reject** (**Dismiss** where retrying is unsafe). After 7 days, or once its Slack workspace is gone, it closes itself. A reminder has **Done** and **Snooze 1h**. A Confluence edit has no **Approve** in a row: open the card. **View full call** shows a chat's whole call. A proposed recipe has **Open Draft**: your save in the editor marks it done ([details](automations-safety.md)). Nothing outside Watchtower happens before you approve.

### Waiting for me
<!-- learn
id: inbox-waiting-for-me
title: See who waits on your answer
text: Pick **Waiting for me** in **Inbox ⌄** to list the mentions, DMs, replies, mail and issues you haven't answered.
area: communication
level: basics
kind: feature
since: 0.28.0
action: nav:inbox
replaces: [inbox-messages]
changed: The Messages filter became the Waiting for me list in the Inbox.
-->

**Attention detection** finds mentions, DMs, thread replies, Jira and Linear issues assigned to or mentioning you, and mail to you. The built-in **Waiting for me** lists them after every sync, newest first, up to 200, with each item's age, flagged past a day. An item leaves when you answer in the source or press **Done**, **Hide** or **Snooze**. Detection makes no AI calls.

### Reaction commands
<!-- learn
id: inbox-reactions
title: React with an emoji to act
text: React to a Slack message with :eyes:, :bulb: or :ticket: and a track, an idea or a draft issue comes back as a card.
area: communication
level: basics
kind: feature
since: 0.24.0
requires: source:slack
done_when: reaction.used
-->

<!-- learn
id: inbox-reaction-dictionary
title: Edit your reaction dictionary
text: Choose which emoji do what on the **Reactions** card in Automations → **Built in**.
area: communication
level: next
kind: tip
since: 0.24.0
action: nav:automations
-->

An emoji from your dictionary on a Slack message makes the built-in **Reactions** gather the thread and compose an action, checked each sync. Cheat sheet: **?** in the menu, then **Which reactions are commands?**

| Emoji | Does | Default |
|---|---|---|
| :eyes: | Starts a track on the topic | Asks first, in **Needs approval** |
| :bulb: | Captures the message as an idea | Applies at once |
| :alarm_clock: | A reminder, tomorrow 09:00 unless it names a time | Applies at once |
| :pushpin: | Summarises the thread (**Thread brief**) | Applies at once |
| :white_check_mark: | Turns the message into a target | Asks first |
| :ticket: | Drafts an issue in Jira or Linear | Always asks |

An issue goes to the tracker whose keys the channel mentions (`ENG-41` Linear, `ABC-9` Jira), else the one your dictionary names ([Reactions and tracks](automations-rules.md)). Earlier reactions are never acted on.

## Using it

### Select, press, move on
<!-- learn
id: inbox-keys
title: Work the Inbox from the keyboard
text: Press **↑**/**↓** to open the next card, **⌘↩** for its main button and **Space** to mark it read.
area: communication
level: next
kind: shortcut
since: 0.29.12
action: nav:inbox
-->

<!-- learn
id: inbox-snooze
title: Snooze a message until later
text: Press **Snooze** on a message card and pick **Tomorrow**, **In 3 days** or **Next week**; it stays away until then.
area: communication
level: next
kind: tip
since: 0.24.0
action: nav:inbox
-->

<!-- learn
id: inbox-hand-to-agent
title: Hand a message to an agent
text: Press **Hand to Agent…** on a message card to give the work to a Workbench agent.
area: communication
level: power
kind: feature
since: 0.24.0
action: nav:inbox
-->

Click a row, or step with **↑**/**↓**: the card opens and counts as read. **⌘↩** presses the main button, **Space** marks read ([shortcuts](../reference/keyboard-shortcuts.md)).

A message card has **Open in Slack** (or Mail, Jira, Linear), **Reply…**, **Done**, **Hide**, **Snooze** (**Tomorrow**, **In 3 days**, **Next week**), **Discuss in Chat** and **Hand to Agent…**. A track has **Done** and **⋯**, an idea its verdict buttons. A failed press shows the error and **Retry**. The list re-reads every 30 seconds.

The card's **⋯** (or a right-click on a row) has **Mark as Read**, **Move Automation to Folder** and **Done**.

### Reply to a message
<!-- learn
id: inbox-reply
title: Reply without leaving the Inbox
text: Press **Reply…** on a Waiting for me row, type the answer and **Propose Reply**; it is sent once you approve it.
area: communication
level: next
kind: feature
since: 0.28.0
action: nav:inbox
-->

1. Press **Reply…** on a Slack, Jira or Linear row (mail has none) and type your answer.
2. Press **Propose Reply** (⌘↩). Nothing is sent: the reply waits in **Needs approval**, where **Edit…** can still change it.
3. Approve it there. The row says **Reply waiting for approval** until then, and leaves once the next sync sees the reply.

### Arrange your folders

- **New Folder…** in **Inbox ⌄**, or a folder's **⋯**: **Rename…**, **Icon**, **New Folder Inside**, **Hide** / **Show**, **Delete…**. Delete never deletes content: it moves up to the parent.
- Drag a folder to reorder or nest it.
- **Show Hidden Folders** draws hidden ones dimmed; their cards still arrive.

### Manage an automation from its card

Its **⋯** has **Run Now**, **Schedule…**, **Turn Off** and more.

### Tune what lands here
<!-- learn: none -->

The first time, the Inbox asks **What matters to you at work?** and makes rules of your answer. The Tune icon in the card's header changes them, and opens a chat that proposes folder moves and recipe edits: [Tune the Inbox](inbox-tune.md).

### Teach it your preferences
<!-- learn
id: inbox-root-rules
title: Mute or boost a sender or channel
text: Open **Inbox ⌄** → **Learned Rules**; the brief and recaps follow your **Mutes** and **Boosts**.
area: communication
level: next
kind: tip
since: 0.28.0
action: nav:inbox
replaces: [inbox-learned-rules]
changed: Learned Rules moved to the Inbox menu.
-->

**Inbox ⌄** also opens **Learned Rules** (your **Inbox** rules, then **Mutes** and **Boosts** for a sender, channel, Jira label or trigger) and **Assistant Profile** (**Who you are**, **Communication style**) in the card pane.

## When it's empty or wrong

- **"Your Inbox is empty".** Nothing landed yet; **+** adds an automation.
- **"Nothing in Release yet".** No automation writes there; **Move to Folder** on a card.
- **"This card is gone".** Handled on another device or closed by its automation.
- **"Showing approvals in the standard card — …".** The built-in Needs approval is off, stopped, or its last run failed. **Turn On** or **Run History**.
- **"Couldn't refresh the Inbox: …".** The list stays; **Retry** or **Restart**.
- **A message you answered is still listed.** A Slack, Jira or Linear row leaves at the next sync after your answer; mail needs **Done**.
- **"Connect Slack, Google, Jira, Linear or an email account so Watchtower knows who you are".** Detection and the brief need one: **Open Connections**.
- **A reaction did nothing.** Check the emoji is in the dictionary and on, and Slack connected; then **Sync Now**.

- **The Inbox shows a question, not a list.** It isn't set up: [answer or skip it](inbox-tune.md#say-what-matters-to-you).

Still empty? See [A tab is empty](../troubleshooting/tab-is-empty.md).

## Related

[Catch Up](catch-up.md), [Home](home.md), [iPhone](iphone.md), [Automations](automations.md).

For developers: [docs/features/inbox-core.md](../../features/inbox-core.md), [inbox-folders.md](../../features/inbox-folders.md), [reaction-commands.md](../../features/reaction-commands.md), [attention-detection.md](../../features/attention-detection.md)
