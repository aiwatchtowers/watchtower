# Home

Home is the page Watchtower opens on. It shows what needs you now, how far a new install has got, and what you haven't set up yet.

## Why use it

After a meeting you want one answer: what is waiting for me? Home puts that beside your day.

## How it works

Home only reads what the app produced, about every 30 seconds, and the Inbox each minute. Two columns at 3 : 2 share their edges: **Waiting for you** over **Workbench** on the left, **Day** beside both on the right. Below sit **Not set up** across the width, **Learn Watchtower** left, **Watchman** over **Numbers** right, then a line of links. Below 900 points they stack.

### Switches you choose
<!-- learn: none -->

Three blocks have a switch in their header: **Waiting for you** (**New** / **Older**), **Day** (**Today** / **Tomorrow** / **Week**) and **Numbers** (**Today** / **Week**). This Mac remembers your pick.

### Waiting for you
<!-- learn
id: home-waiting-new-older
title: See what waits on you from Home
text: **Waiting for you** on Home lists what is new in the Inbox, a button on each row; **Older** holds what waited a week.
area: communication
level: basics
kind: feature
since: 0.30.3
action: nav:home
replaces: [home-waiting]
changed: Waiting for you splits into New and Older, at 7 days.
-->
<!-- learn
id: home-clear-stale-drafts
title: Clear stale drafts
text: Dismiss old assistant drafts from Home in one step: **Older**, then **Dismiss all older than 30 days**.
area: communication
level: basics
kind: feature
since: 0.30.3
action: nav:home
-->

**Waiting for you** holds the Inbox's waiting rows, split at 7 days. **New · N** shows up to five rows, newest first, each with one button:

- **Approve** on an approval the row can show (any other, a new automation included, reads **Review**);
- **Done** on a due reminder;
- **Reply** on a message you can answer, or the row's own **Done** or verdict;
- **Review** on anything else, which opens its card in the Inbox.

A Slack draft names who it goes to ("→ #release-acme"). **N more new ›** opens the Inbox on **All**, **Inbox ›** as you left it. Under the rows, "M older than 7 days are under **Older**."

**Older · M** lists what waited longer, oldest first, with **Review** only: read a weeks-old draft before you approve it. **N more in Inbox ›** opens the Inbox with its older rows unfolded. A failed read says "Couldn't read the Inbox." with **Retry**.

### Dismiss old proposals
<!-- learn: none -->

On **Older**, **Dismiss all older than 30 days** shows while a proposal has waited that long. It reads the Inbox afresh and asks "Dismiss K proposals older than 30 days?"; **Dismiss K** rejects exactly those and sends nothing. Reminders and messages stay.

It goes on if you leave; failures leave "Dismissed D of K. F couldn't be dismissed." with **Retry**.

### Day
<!-- learn
id: home-day
title: See your day on Home
text: **Day** on Home draws today's meetings on an hour timeline, with what is urgent and due; **Week** shows all seven days.
area: planning
level: basics
kind: feature
since: 0.30.3
action: nav:home
replaces: [home-daily-brief]
changed: Daily brief became Day, with a timeline and Today, Tomorrow and Week.
-->

**Today** and **Tomorrow** draw the day's meetings on an hour timeline. Overlapping meetings sit side by side in amber; a red line marks now. All-day events share one line above; a click opens the meeting in **Meetings**.

Under Today: **Urgent:** from today's brief, **Due today:**, **Overdue:**, the overlaps, and **Whole brief ›**, which opens the full brief in the [Inbox](inbox.md), marked read. Before the brief exists its time takes Urgent's place ("Brief at 8:00 AM", or "Next brief tomorrow at 8:00 AM" if [an update cleared](../troubleshooting/tab-is-empty.md#an-update-cleared-the-inbox-once) today's); while it is off, turn it on in Automations → **Built in**. Under Tomorrow: **Due tomorrow:** and the overlaps.

**Week** lists Monday to Sunday with each day's meetings, overlaps and span; click a day to open its timeline in place. A failed read says "Couldn't read today's plan." with **Retry**.

### Workbench
<!-- learn
id: home-workbench-summary
title: See your agents on Home
text: **Workbench** on Home lists sessions ready to check, each with **Check**, then one line per workbench.
area: development
level: basics
kind: feature
since: 0.30.3
action: nav:home
-->

The **Workbench** block sums up your agents: up to three sessions ready to check, each with **Check** for Branch review, then one line per workbench ("2 running · 1 failed · 4 asks · 3 questions, 1 review", the oldest ask's age amber after 7 days), which opens its **Waiting for you**.

The last row may show **Coach suggests**, a change to your agent setup: **Accept**, **Decline** or **Open in Analytics** ([Agent coach](agent-coach.md)).

### Not set up
<!-- learn
id: home-not-set-up
title: Start the rest of Watchtower from Home
text: **Not set up** on Home lists what you haven't used yet: **Try** starts a module, **Remove** puts it away.
area: setup
level: basics
kind: feature
since: next
action: nav:home
-->

**Not set up** offers the [modules](menu.md#modules-you-havent-set-up) you have never used, in two places; **N more** unfolds the rest until you leave Home. **Try** takes the module's next step, **Remove** puts it away. With no source connected, **Connect your sources** comes first. A module **Getting ready** already names isn't repeated here.

### Learn Watchtower
<!-- learn
id: home-learn-block
title: Learn a feature at a time
text: **Learn Watchtower** on Home shows three cards about what you haven't tried; **See all ›** lists every card.
area: setup
level: basics
kind: feature
since: 0.30.3
action: nav:home
replaces: [home-learn]
changed: Learn Watchtower is a block on Home again, not a link.
-->

The block shows three cards you haven't seen ("3 of 12 new to you"). A card's button is **Show me** when it leads to a screen, else its own action, such as **Read more**. **See all ›** lists every card, this version's first, with **Got it** and **Show again**; once every card is seen the block hides and **Learn Watchtower** joins the links line.

### Watchman
<!-- learn: none -->

**Watchman** shows last night ("Night: 4 decisions · 1 unsure") and "N merges wait for you". **Journal ›** opens the [journal](watchman.md#read-the-nights-journal). **Turn On** opens **Project Setup…** for your last workbench. Until you first use Watchman, it is a row under **Not set up** instead.

### Numbers
<!-- learn
id: home-numbers-week
title: See this week in numbers
text: Switch **Numbers** on Home to **Week** for messages, meetings, AI spend and targets, Monday to Sunday.
area: planning
level: next
kind: tip
since: 0.30.3
action: nav:home
-->

**Numbers** counts today, or this week, Monday to Sunday, on **Week**:

- **messages to me / sent**: Slack DMs and mentions from others, and your sent messages, in every workspace.
- **meetings**: count and hours; all-day, cancelled and declined events don't count.
- **AI spend**: Watchtower, automations, chats; opens Usage → Watchtower.
- **targets new / done**: workbench targets created and finished.
- **meetings recorded**: shown once there is one.

A zero shows 0; a number whose source is off is left out, one that couldn't be read shows "—".

### Links
<!-- learn: none -->

The line under the blocks has **Briefing**, **Day plan**, **Catch-Up** and **Digests**, each while its feature is on (Catch-Up also needs a source); a removed module has none. Hover one for its status: "ready 08:05", "2 of 5 done", or "new recap" until **I'm caught up**. **Briefing** opens today's **Morning brief** in the [Inbox](inbox.md), **Day plan** its plan.

### Data scheduled for deletion

When an account's data is scheduled for deletion ([Revoked access](../concepts/revoked-access.md)), a red banner at the top names it, with **Reconnect** until the deletion starts. Once after onboarding, a [recovery phrase card](../concepts/privacy.md#the-recovery-phrase-card-on-home) may show at the top too.

### The Getting ready zone

On a new install a **Getting ready** zone sits above the blocks, its header counting the ready ones ("6 of 11 ready"). Each feature on and not yet ready gets a status line, such as "Preparing now" or "Within ~15 min". Finished features share one **Ready** line; a name opens it. If the background sync has stopped for 30 seconds or more, unfinished features say "Watchtower isn't running"; the banner has **Start**.

While no account tells Watchtower who you are, the Inbox, Briefing and Day Plan lines say "Connect Slack, Google, Jira, Linear or an email account to get this", with **Open Connections**.

A source you haven't connected becomes a dashed row ("Connect Slack to get …", naming what it fills) with **Connect**, unless your company forbids every source behind it. A connected Jira with no board picked keeps **Choose Jira boards**, which opens **Connections** → **Jira** → **Boards**.

When every feature is ready or retrying on its own, the zone shrinks to "Everything's ready" for the rest of that launch. It folds three days after it first showed, whatever still waits.

## Using it

- Click **×** in the Getting ready header to hide it for good.
- If the tab you were on leaves the menu, you land on Home.

## When it's empty or wrong

- **No Getting ready zone.** Nothing is preparing or waiting for a source, three days passed, or you hid it.
- **A block is missing.** It has nothing to show: no sessions or asks for Workbench, every card seen for Learn Watchtower, every module used or removed for Not set up.
- **A link or number is missing.** Its tab is hidden, or its feature or source is off.
- **No meetings in Day.** Calendar isn't connected, or the events are all-day, cancelled or declined.
- **Older rows aren't in the Inbox list.** They fold under **Older than 7 days** at the end of **Waiting for you**, on **All**.
- **"Couldn't read … — see the log."** The local database couldn't be read; if it persists, check the app log.

A tab stays empty? See [A tab is empty](../troubleshooting/tab-is-empty.md).

## Related

[Workbench](workbench/README.md), [Catch Up](catch-up.md), [Briefings](briefings.md), [Day Plan](day-plan.md), [The menu on the left](menu.md).

For developers: [docs/features/first-run-home.md](../../features/first-run-home.md)
