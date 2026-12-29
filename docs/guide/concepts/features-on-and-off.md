# Turning features on and off

Every background output has its own switch in **Settings → Features**, and a tab stays empty until its feature is on and its source is connected. This page covers the switches, what depends on what, and how to read the status line an empty tab shows.

## What the switches do
<!-- learn
id: features-switch-off
title: Switch off what you don't read
text: Turn a feature off in **Settings → Features** and it stops spending AI; what it already made stays.
area: setup
level: basics
kind: tip
since: 0.24.0
-->

Settings → Features lists each feature with a description, a cost badge (None, Light, Medium, Heavy) and a switch. The badge is a fixed estimate of how much AI the feature spends per cycle, not live usage. Targets and Assistant Chat are marked **Core**: they have no switch. Automations are not in the list: they are always there and spend nothing until you confirm a recipe (see [Automations](../features/automations.md)). Daily Briefing, Day Plan, Tracks, Ideas & Decisions and Reaction Commands are not in it either: their switch is **Turn On** / **Turn Off** on the **Morning brief**, **Track my threads**, **Idea finder** and **Reactions** cards in Automations → **Built in**, and Settings → Features shows "These now live in Automations → Built in" with **Open Automations** (see [Built-in automations](../features/automations-built-in.md)). [This Mac's load](../features/mac-load.md) uses no AI and is off by default; its switch is **Show this Mac's load** in **Settings → General**.

- **Off means no work, not no data.** An off feature makes no AI calls and writes nothing new. What it already produced stays and stays readable.
- **On resumes from now.** Turning a feature back on does not process the time it was off, so there is a gap. It is the same for a feature you never turned on before.
- **Changes apply on Save.** Flip switches, then press **Save** at the bottom. Watchtower applies them and restarts the background sync once.
- **Turning off asks about dependents.** If other enabled features read from this one, a dialog offers "Disable only …" or "Disable … and N dependents". Nothing else is switched off silently.

Setup picks the starting set from your goals; see [Set up Watchtower](../start/setup.md).

## Paused is not off: background AI
<!-- learn
id: features-background-ai-allow
title: Let AI work run on its own
text: Press **Allow background AI…** on Home and digests, briefings and AI automations run on their own again.
area: setup
level: basics
kind: tip
since: 0.29.0
action: nav:home
-->

Background AI is one switch above the feature switches: may Watchtower run AI that a timer, a sync or an event starts, rather than you? It stays paused until you allow it, in setup or later, unless your organization decides.

| | A feature that is off | Background AI paused |
|---|---|---|
| Covers | one feature | every AI feature, and automations that use AI on a schedule or event |
| Sync | that feature's work stops | Slack, mail, calendar and Jira keep syncing |
| What you start yourself | still runs | still runs: chats, Catch-Up, **Run now**, reaction commands |
| Empty tab says | **Off — Turn on** | **Paused — background AI is off**, with **Allow background AI…** |
| Turning it back on | resumes from now | the next sync works through what arrived while paused, within the usual windows; a missed automation time is not caught up |

**Allow background AI…** (Home, an empty tab, Automations) and the **Background AI** switch in **Settings → System → AI** open the same consent screen. Switching it off pauses at once; a call already running finishes. If your organization turned it off, tabs say **Off — your organization turned background AI off**, with no button.

## What feeds what

| Feature | Cost | Feeds into |
|---|---|---|
| Attention detection (no AI) | None | Briefing |
| Knowledge search | Medium (images) | |
| Confluence in search (no AI) | None | Knowledge search |
| Slack Digests | Heavy | Tracks, People Cards, Ideas, Briefing |
| Stream Digests (mail and Jira) | Medium | Ideas, Attention detection |
| Tracks | Heavy | Briefing, Memory |
| People Cards | Medium | Briefing, Day Plan |
| Ideas & Decisions | Medium | |
| Reaction Commands | Medium | |
| Memory (off by default) | Medium | Briefing, Day Plan |
| Daily Briefing | Light | Day Plan |
| Day Plan | Light | |
| Next Step Suggestions | Medium | |
| Subscription plan limits (no AI) | None | |
| Needs approval cards (no AI) | None | |

The Tracks, Ideas & Decisions, Reaction Commands, Daily Briefing and Day Plan rows are switched on their built-in cards. Turning **Track my threads** off also pauses your custom-track watches.

Tracks and People Cards read what Slack Digests writes, so they run only while Slack Digests is on too. With Slack Digests off, the empty **Track my threads** list, the People tab and their Home lines say **Needs Slack Digests** with a **Turn on Slack Digests** button, and onboarding's **Customize** screen shows **Needs Slack Digests** with a **Turn on Slack Digests** button under them. Memory has an **Advanced** section with switches for each source and each place memory is used.

## Why a tab is empty and what its status line means
<!-- learn
id: features-turn-on-from-tab
title: Turn a feature on from its tab
text: An empty tab that says **Off — Turn on** switches its feature on at once with **Turn on**, no Save needed.
area: setup
level: next
kind: tip
since: 0.24.0
-->

An empty tab shows an icon, a title ("No briefings yet"), one sentence on what will land there, a status line and at most one button. It is one of these, checked in this order:

| Status line | Means | What to do |
|---|---|---|
| **Off — Turn on** | The feature is off. | **Turn on** switches it on at once and restarts the sync once, without going through **Save**. |
| **Connect Slack to get this** (or "a calendar", "Jira", "Jira or mail", "a source") | The source it reads is not connected. | Connect it in **Connections**. |
| **Needs Slack Digests** (Tracks and People only) | The feature is on, but it runs only while Slack Digests is on, and Slack Digests is off. | **Turn on Slack Digests** switches Slack Digests on (heavy AI use). |
| **Paused — background AI is off** (AI features only) | Background AI is paused; see [Paused is not off](#paused-is-not-off-background-ai). | **Allow background AI…** opens the consent screen. |
| **Preparing now** | Its job is running; the sync's progress follows. | Wait. |
| **Didn't work yet — retries automatically** | Its last run failed; the first line of the reason follows. | Nothing: the next cycle retries. |
| **Starts after the first sync** | Slack is connected and its first sync has not finished. | Wait; a first sync usually takes 3 to 5 minutes. |
| **Waiting for history to load** (Memory only) | Memory has not run yet and a source is still loading its first month of history; Memory waits for it, at most a day. See [History backfill](history-backfill.md). | Wait. |
| A time: "Within ~15 min", "After this sync", "Today at 08:00", "Tomorrow at 08:00", "In about a day", "In about 6 h" | When it runs next. | Wait. |

Once the tab has content, the empty state goes away, even if a newer run is still going.

**Turn on** works one feature at a time. If another is still turning on you see "Another feature is turning on — try again in a moment". If the restart fails the feature stays on, the reason shows under the button, and the button becomes **Try again**.

Which source each feature waits for:

- Slack Digests, Tracks, People Cards and Ideas need Slack.
- Stream Digests need Jira or mail.
- Briefing, Day Plan, Memory and Attention detection accept any connected source.
- The meetings on the **Meetings** tab need a calendar.

The brief, the plan and the Inbox's messages also need Watchtower to know who you are. Until a source supplies your identity they show no time at all; see [Sources and accounts](sources-and-accounts.md#why-watchtower-needs-to-know-who-you-are).

The **Morning brief** card in Automations → **Built in** sets the hour of both the brief and the plan with **Time**. Before that hour the status reads "Today at 08:00" (your hour). On a brand-new install the first briefing and first day plan do not wait for it.

## After you connect a source

Watchtower may open "Turn on related features?" listing features the new source can feed that are still off. **Turn on** enables them and restarts the sync once; **Not now** leaves them.

## Related

- [How Watchtower works](how-watchtower-works.md): when each one runs.
- [AI providers, models and cost](ai-providers-and-cost.md)
- [Troubleshooting](../troubleshooting/README.md)

For developers: [docs/features/feature-manager.md](../../features/feature-manager.md), [docs/features/first-run.md](../../features/first-run.md)
