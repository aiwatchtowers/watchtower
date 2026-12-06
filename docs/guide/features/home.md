# Home

Home is the page Watchtower opens on. It shows what needs you right now and, on a new install, how far the setup has got.

## Why use it

After a meeting you want one answer: what is waiting for me? Home puts what waits on you beside today's plan, then your agents, Watchman and the day's numbers.

## How it works

Home only reads what the app produced, about every 30 seconds. Row one holds **Waiting for you** and **Daily brief** across the whole width; row two holds the **Workbench**, **Watchman** and **Today in numbers** tiles, all one height. Under them runs one quiet line of links ending in **Learn Watchtower**. Below 900 points of width everything stacks in the same order.

### Waiting for you
<!-- learn
id: home-waiting
title: See what waits on you from Home
text: **Waiting for you** on Home shows what the Inbox holds for you, with a button on each row; **N more ›** opens the Inbox.
area: communication
level: basics
kind: feature
since: 0.29.12
action: nav:home
replaces: [home-feed, home-feed-more]
changed: Home's feed became Waiting for you, the Inbox's own waiting list.
-->
<!-- learn
id: home-clear-stale-drafts
title: Clear stale drafts
text: Dismiss old assistant drafts from Home in one step: **Older**, then **Dismiss all older than 30 days**.
area: communication
level: basics
kind: feature
since: next
action: nav:home
-->

**Waiting for you** is the Inbox's waiting group, the same rows the Inbox badge counts, and its number sits in the header. It shows up to five rows, each with one button:

- **Approve** on an approval the row can show (any other, a new automation included, reads **Review**);
- **Done** on a due reminder;
- **Reply** on a message you can answer, or the row's own **Done** or verdict;
- **Review** on anything else, which opens its card in the Inbox.

**N more ›** and **Inbox ›** open the Inbox. With nothing waiting you see "All clear — nothing waits for you."; if the read failed, "Couldn't read the Inbox." with **Retry**, never "All clear". Meetings and targets are not here: they belong to the brief.

### Daily brief
<!-- learn
id: home-daily-brief
title: Read today's brief on Home
text: **Daily brief** on Home lists today's meetings, urgent items and targets due; **Whole brief ›** opens the rest.
area: planning
level: basics
kind: feature
since: 0.29.12
action: nav:home
-->

Today's brief shows its meetings with their times, **Urgent:** items, then **Due today:** and **Overdue:** targets. **Whole brief ›** opens it in the [Inbox](inbox.md) and marks it read. Before the brief exists you see when it comes ("Brief at 8:00 AM", or why it is off or not ready), then the meeting in progress, today's later meetings, the targets due and the next day with meetings, read straight from the calendar and targets. A failed read says "Couldn't read today's plan." with **Retry**, never an empty day. All-day, cancelled and declined events are left out.

### Workbench

The **Workbench** zone lists, per workbench, the agent sessions that need a look and their questions to you; **Open →** opens the Workbench tab. Finished and idle sessions are left out. Then open questions and review requests, oldest first. Click a session for its terminal (and Branch review when ready to check), a question for its session.

The last row may show **Coach suggests**, a change to your agent setup: **Accept**, **Decline** or **Open in Analytics** ([Agent coach](agent-coach.md)).

### Watchman
<!-- learn: none -->

The **Watchman** tile shows last night's journal line and **Journal ›**, which opens it in the Inbox ([Watchman](watchman.md)). With Watchman off it says what Watchman does and offers **Turn On**; with a quiet night it says "Nothing to decide last night."

### Links
<!-- learn: none -->

The line under the tiles has up to four shortcuts, each shown while its tab (for the briefing and plan, the Inbox) is in the menu: **Briefing**, **Day plan**, **Catch-Up** and **Digests**. Hover one for its status: "ready 08:05", "2 of 5 done", or "new recap" while a finished recap waits for **I'm caught up**. **Briefing** and **Day plan** open today's **Your day** card in the [Inbox](inbox.md).

### Today in numbers

**Today in numbers** counts the current day:

- **messages to me / sent**: Slack DMs and mentions from others, and your sent messages, in every workspace.
- **meetings**: count and hours; all-day, cancelled and declined events don't count.
- **AI spend today**: Watchtower, automations, chats; opens Usage → Watchtower.
- **Claude 5 h · week**: your Claude plan limits used.
- **workbench targets new / done**: created and finished today.
- **meetings recorded**: recordings made today.

**AI spend** always shows; a number whose source is off is left out, one that couldn't be read shows "—".

### Learn Watchtower
<!-- learn
id: home-learn
title: Learn a feature at a time
text: **Learn Watchtower**, the last link under Home's tiles, lists every feature card; **Got it** marks one seen.
area: setup
level: basics
kind: feature
since: 0.25.0
action: nav:home
-->

The last link opens the full list of cards about what Watchtower can do: this version's new ones first (marked **NEW IN** and the version), then your setup areas. Each has **Got it** and one main button (**Read more**, or the card's own action). **Got it** or using the feature marks it seen; **Show again** brings it back.

### Data scheduled for deletion

When an account's data is scheduled for deletion ([Revoked access](../concepts/revoked-access.md)), a red banner at the top names it, with **Reconnect** until the deletion starts.

### The Getting ready zone

On a new install a **Getting ready** zone sits above the rows, its header counting the ready ones ("6 of 11 ready"). Each feature on and not yet ready gets a status line, such as "Preparing now" or "Within ~15 min". Finished features share one **Ready** line; a name opens it. If the background sync has stopped for 30 seconds or more, unfinished features say "Watchtower isn't running"; the banner has **Start**.

While no account tells Watchtower who you are, the Inbox, Briefing and Day Plan lines say "Connect Slack, Google, Jira, Linear or an email account to get this" instead of a time, with **Open Connections**. A Jira site or Linear workspace that has not reported who you are yet shows "Waiting for your Jira identity…" (or Linear) instead.

A source you haven't connected becomes one dashed row ("Connect Jira to get Workload, Blockers, Project Map and Releases") with a **Connect** button. A row goes only when your company forbids every source behind it. A connected Jira with no board picked keeps **Choose Jira boards**, which opens **Connections** → **Jira** → **Boards**.

When every feature is ready or retrying on its own, the zone shrinks to "Everything's ready" for the rest of that launch. It folds three days after it first showed, whatever still waits. An install that was already ready never sees it.

## Using it

- Click **×** in the Getting ready header to hide it for good.
- If the tab you were on is turned off or loses its source, you land on Home.

### The menu on the left

The menu lists Home, Inbox, Targets, Workbench, Automations and Calendar, then three collapsible sections:

- **FOCUS**: Catch Up (briefings, plans, tracks and ideas live in the Inbox's root).
- **EXECUTION**: Project Map, Releases, Blockers, Workload.
- **INSIGHTS**: Digests, People, Memory, Statistics.

Chats and the TOOLS (Connections, with a badge for services that need you, Usage, MCP Server) sit at the bottom. FOCUS starts open, the others folded; your folds are remembered.

- **⌘B** folds the menu into an icon rail and back; there each section is one icon with its tabs.
- Right-click a tab for **Hide**; it moves to the section's **HIDDEN** list, where **Show** brings it back.
- Until Slack, mail and Jira are connected, a quiet **+ Connect …** line at the bottom names what is missing, unless your company forbids it, and opens **Connections**. **×** hides it for good.
- Badges show what waits: the Inbox's waiting count, a recap.

Home ends with "Stuck? Press **⌘/** to ask, or open the User Guide."; **⌘/** opens the [assistant over this tab](ai-chat.md).

## When it's empty or wrong

- **No Getting ready zone.** It shows only while something is preparing or waiting for a source, and is gone after three days or once you hid it.
- **A tab is missing from the menu.** Turn its feature on in Settings → Features and connect its source, or look under **HIDDEN**.
- **A link or number is missing.** Its tab is hidden, or its feature or source is off.
- **No meetings in Daily brief.** Calendar isn't connected, or the events are all-day, cancelled or declined.
- **No Learn Watchtower link.** The cards couldn't be read; the next launch tries again.
- **"Couldn't read … — see the log."** A tile or the links couldn't read the local database. If it persists, check the app log.

A tab stays empty? See [A tab is empty](../troubleshooting/tab-is-empty.md).

## Related

[Workbench](workbench/README.md), [Catch Up](catch-up.md), [Briefings](briefings.md), [Inbox](inbox.md), [Day Plan](day-plan.md).

For developers: [docs/features/first-run.md](../../features/first-run.md)
