# Briefings

A briefing is one morning read written for you: what needs your attention, what your day holds, what happened in your channels and how your people are doing. It opens on the **Morning brief** card in the [Inbox](inbox.md) with at most three things that are yours; the rest and today's plan are one press away.

## Why use it

You sit down at 09:00. Instead of opening Slack, mail and Jira in turn, you open **Morning brief**: a colleague waits for your answer, a ticket is due tomorrow, and you run a meeting at 11:00. Each has one button. **What else happened** holds yesterday's decision in a channel you don't follow and the rest of the day.

## How it works

One briefing is made per calendar day by **Morning brief**, a [built-in automation](automations-built-in.md) the background sync runs; the day plan is made right after it in the same run. It is generated at or after the Morning brief's **Time** (default **08:00**), not at that exact minute: if the Mac was asleep at 08:00, it comes on the first sync cycle after you wake it, unless an [always-on host](../start/always-on-host.md) made it meanwhile. Sync cycles run every 15 minutes by default.

| Condition | Why |
|---|---|
| **Morning brief** is on in Automations → **Built in** | Its **Turn On** / **Turn Off** is the switch for the briefing and the day plan |
| An account that tells Watchtower who you are | Slack account #1, else your first Google account, else the first Jira site with a known owner, else the first Linear workspace, else the address of your first email (IMAP or Outlook) account |
| Something to summarise | Channel digests or the daily rollup, tracks, your targets, attention items, Workbench activity or automation notes |
| Fewer than three failed attempts today | After three failures it gives up until tomorrow |

The very first briefing on a new install skips the hour and comes in the first cycle that has something to summarise. If there is nothing yet, nothing is stored and the next cycle tries again.

A briefing has up to five sections, plus today's calendar:

- **Needs you**: unanswered mentions, DMs and mail to you, updated tracks, overdue or blocked targets. Workbench activity (a blocked target, open asks, unread agent comments on targets still open) can appear here, labelled *Workbench*.
- **Your day**: your targets and tracks for today.
- **What happened**: notable events from recent channel digests. Notes your automations left for the briefing are folded in here, labelled with a gear and the automation's name.
- **Team pulse**: work signals from people cards, such as highlights and disagreements about the work.
- **Coaching**: communication and process tips.

Your Jira and Linear issues feed these sections when that tracker is switched on: issues assigned to you, open issues you reported, blocked, stale (in progress for more than 7 days) and overdue ones, and sprint or cycle progress. The **Jira Features** switches decide which of these the briefing reads, for both trackers.

Rules you teach through [Catch Up](catch-up.md) feedback are applied to the briefing too.

### The short brief

The card shows at most three lines, each with its reason and one button. They come from the brief and from what is due or waits for you now, so a line leaves when you finish the thing it names. A meeting you run is always the last line, until it starts.

| Button | Opens |
|---|---|
| **Reply** | The message, with its reply field |
| **Prepare** | The meeting's page with its preparation |
| **Open** | The message or thread in the Inbox, the target in Targets, the ticket in your browser, or the workbench's board |

A message, its ticket and the target made from it share one line.

With no lines it says "Nothing of yours is urgent today", or "Nothing is due today." and how many in your Inbox wait for you. It says neither when it cannot be sure, for example when Watchtower does not know who you are on a connected account.

**What else happened** opens and closes the full brief and plan. It opens by itself when something important is only there.

The iPhone shows the same lines. There **Open** on a target shows its details in place; you change the target on the Mac. A line whose message or thread isn't on the phone says **Open on the Mac**, and a meeting's line can stay a little past its start, until the Mac sends the next update.

### When a day card is read

Opening a day card marks its briefing read, the same mark **I'm caught up** in [Catch Up](catch-up.md) sets. The Inbox's root keeps one **Morning brief** entry: today's, or else the newest day; past days sit behind **History** on its card (30 days, **Older…** for more). Today's unread briefing adds one to the root's unread number, never to the sidebar badge.

## Using it

<!-- learn
id: briefings-read
title: Read your morning brief
text: Open the Inbox in the morning: **Morning brief** shows at most three things that are yours, each with one button.
area: planning
level: basics
kind: feature
since: 0.24.0
action: nav:briefings
-->

<!-- learn
id: briefings-make-task
title: Make a task from the brief
text: Press **Make a Task** on a brief item that suggests new work; the target is created and opens.
area: planning
level: next
kind: tip
since: 0.24.0
action: nav:briefings
-->

<!-- learn
id: briefings-time
title: Change when the brief arrives
text: Set **Time** under **When** on the **Morning brief** card in Automations → **Built in**.
area: planning
level: next
kind: tip
since: 0.24.0
action: nav:automations
-->

- In the Inbox, open the root's **Morning brief** entry for today, or **History** on its card for an earlier day. A briefing notification and Home's **Briefing** link open it too; Home's **Whole brief ›** opens it in full.
- Press a line's button to act on it. Press **What else happened** for the full brief and the day's plan.
- In the full brief, click an item to jump to its track, digest, target or person. Items that suggest new work show **Make a Task**, which creates the target and opens it. While the item's source is ticked in Settings → System → AI → **On This Mac Only**, the target names the sender and the channel but does not quote the message.
- The card's header has **Discuss in Chat**.
- Change the time with **Time** under **When** on the **Morning brief** card (Automations → **Built in**). To change what the briefing says, use **Edit in Chat** there; see [Built-in automations](automations-built-in.md).

## When it's empty or wrong

Before today's brief and plan exist, the card says "No brief for today yet." and "Generated once a day at or after 08:00" (your hour), then a status line; while an older brief exists, "Today's brief at or after 08:00".

- **Connect Slack, Google, Jira, Linear or an email account so Watchtower knows who you are.** There is no owner yet. Click **Open Connections** and connect one. A freshly connected Jira site or Linear workspace can show this for a moment while your identity is read; Home then says "Waiting for your Jira identity…" (or Linear).
- **Off — Turn on.** Click **Turn on**.
- **Connect a source to get this.** Connect any one source.
- **Preparing now.** The briefing is being written.
- **Starts after the first sync / Within ~15 min / After this sync / Today at 08:00 / Tomorrow at 08:00.** It is on its way; the line says when.
- **Didn't work yet — retries automatically.** The last attempt failed, with the reason in the line. After three failures it waits until tomorrow.
- **No briefing today though the hour passed.** The sync may not have run (the Mac was off or the daemon isn't running), or there was nothing to summarise. See [Day Plan](day-plan.md) for the same gate.
- **An update took today's brief away.** [It cleared the Inbox once](../troubleshooting/tab-is-empty.md#an-update-cleared-the-inbox-once), old briefs included. The next one comes tomorrow, or press **Make today's brief**.
- **Make it now.** Press **Make today's brief and plan** on today's card, or **Make today's brief** when the card has only a plan or Day Plan is off. A refusal shows in red on the card.
- **A meeting you run has no line.** Only your next one gets a line, and only if you invited somebody. A shared calendar's meeting has the calendar as organizer, not you.
- **A ticket's line has no button.** The ticket has no web page to open.
- **A ticket in the lines isn't yours.** The brief judged that it needs your attention; tickets added only because they are due are always yours.

No briefing today? See [No briefing or day plan today](../troubleshooting/no-briefing-or-day-plan.md).

## Related

[Inbox](inbox.md), [Day Plan](day-plan.md), [Built-in automations](automations-built-in.md), [Catch Up](catch-up.md), [Home](home.md).

For developers: [docs/features/built-in-automations.md](../../features/built-in-automations.md), [docs/features/strong-tier-cost-fixes.md](../../features/strong-tier-cost-fixes.md)
