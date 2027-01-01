# How Watchtower works

Watchtower is an IAE, an *Integrated Agent Environment*: communication, knowledge and work in one environment. The [welcome tour](../features/welcome-tour.md) shows how the parts fit.

Watchtower copies your work into a database on your Mac, then a background sync turns it into summaries, plans and an inbox. Most of what you see is not made when you open a tab. It is prepared on a schedule, which is why a new tab can be empty.

## The three layers

1. **Sources** are the accounts you connect: Slack, Google, mail, calendars, Jira, Linear, Confluence. See [Sources and accounts](sources-and-accounts.md).
2. **A local database** holds a copy of what the sources return, on your Mac (and on an [always-on host](../start/always-on-host.md), if you link one). The app and the command-line tool both read it.
3. **Pipelines** are AI and mechanical jobs that read the database and write results back: digests, tracks, briefings and so on. Tabs show those results.

The AI runs through the Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot command-line tool (or a local server); see [AI providers, models and cost](ai-providers-and-cost.md).

## What one sync cycle does
<!-- learn
id: how-poll-interval
title: Sync more or less often
text: The daemon syncs every 15 minutes; change it with **Poll Interval** in **Settings → System → Sync**.
area: setup
level: power
kind: tip
since: 0.24.0
-->

A small background program, the daemon, runs a cycle every 15 minutes (**Settings → System → Sync → Poll Interval**). A cycle also starts when the daemon starts, about 15 seconds after the Mac wakes from sleep, and when you press **Sync Now** in the menu bar. During Power Nap, when the Mac wakes briefly in sleep without turning the screen on, no cycle and no scheduled automation starts; they run once the Mac fully wakes, about 15 seconds after the network is back, while **Sync Now** still runs at once. A cycle the Mac fell asleep in while fetching stops on wake and is replaced by that fresh one, so the digests never run on data the sleep kept from syncing. A cycle already building digests finishes them first. The daemon keeps running when you close the window and stops when you quit the app.

```mermaid
flowchart LR
  A[Slack sync] --> B[Reaction commands]
  B --> C[Calendar, mail, Jira, Linear, Confluence]
  C --> D[Digests]
  D --> E[Tracks and rollups]
  D --> F[People cards]
  E --> G[Attention detection]
  F --> G
  G --> H[Stream digests and ideas]
  H --> I[Memory and next steps]
  I --> J[Briefing and day plan]
  J --> K[History backfill]
```

Each step runs only if its feature is on and its source is connected. A step that has nothing to do writes nothing, which is why some tabs stay quiet. If the Slack sync fails, the later steps still run on the data already stored.

## What runs when

Times are local. "Every cycle" means every 15 minutes by default.

| Output | When | Needs |
|---|---|---|
| Slack messages | Every cycle by default. Each account backs off, up to once an hour, while Slack is rate-limiting it or its messages are few, and returns to every cycle when they pick up. A lagging account fetches your mentions first. **Sync Now** always syncs every account | Slack workspace connected and enabled |
| Reaction commands | Every cycle, right after the Slack sync; the [Reactions](../features/automations-rules.md) built-in composes each | Slack; Reactions on (on by default) |
| Calendar events, mail | Every cycle | An account connected; calendar and Gmail sync on (on by default) |
| Jira issues | Every cycle, at most every 15 minutes (own interval) | A Jira site connected |
| Linear issues | Every cycle, at most every 15 minutes (own interval) | A Linear workspace connected in **Connections** → **Linear** |
| Confluence pages | Every cycle | A space picked; Confluence in search on |
| Channel digests | Every cycle, for channels with new messages | Slack Digests on |
| Daily rollup | Every cycle, once there are new digests (at least two channels); gives up after 3 failed tries a day | Slack Digests on |
| Tracks | Every cycle with new digests ([Track my threads](../features/tracks.md)); custom-track watches every cycle | Track my threads and Slack Digests on |
| People cards | At most once every 24 hours | People Cards and Slack Digests on |
| Attention detection (no AI) | Every cycle | Attention detection on; Watchtower knows who you are |
| Stream digests (mail, Jira and Linear) | Every 6 hours | Stream Digests on; mail, Jira or Linear connected |
| Ideas & Decisions | Every 6 hours (**Every** on the Idea finder card, 1 to 24) | Idea finder on |
| Memory | Every cycle; waits while history backfill runs | Memory on (off by default) |
| Next-step suggestions | Every cycle, for targets with none or a stale one | Next Step Suggestions on |
| Briefing, then day plan | Once a day, at or after 08:00 (**Time** on the [Morning brief](../features/automations-built-in.md) card), in one run; the plan's conflicts are re-checked every cycle after | Morning brief on; Watchtower knows who you are |
| History backfill | After everything else, while a new source is loading | A newly connected source |
| Image descriptions | Every cycle, before the search index, up to 2 minutes | Knowledge search on; images need Claude, Codex, OpenCode, Antigravity or GitHub Copilot |
| Search index | Every cycle, in slices of up to 60 seconds | Knowledge search on (on by default) |
| Agent analytics | Every cycle | A Workbench with agent analytics enabled |
| Snoozed items coming back | Every cycle | Nothing |
| Meeting-audio cleanup | Every cycle | Recordings older than 30 days lose their audio; transcripts stay |
| Subscription plan limits | Own poller, every 5 minutes | Claude Code, Codex or Antigravity signed in; Subscription plan limits on |
| [This Mac's load](../features/mac-load.md) (no AI) | One sample a minute | **Show this Mac's load** on (off by default) |
| Automations | Own scheduler, per recipe | A confirmed, enabled recipe |

Two exceptions to the daily hour: on a brand-new install the first briefing and the first day plan are made in the first cycle that can make them, without waiting for 08:00. And if a daily job fails three times in one day it waits until tomorrow.

Catch Up, the chat, meeting notes and Workbench sessions are not scheduled. They run when you ask.

## Why the app says "Optimizing database" at launch
<!-- learn
id: how-skip-optimizing
title: Skip database optimizing for now
text: If **Optimizing database** runs long at launch, press **Skip for now**; it tries again at the next launch.
area: setup
level: power
kind: tip
since: 0.24.0
-->

Some updates free a lot of space inside the database file, and the file only shrinks when Watchtower rewrites it. The first launch after such an update does that before the app opens: the splash shows **Optimizing database —** with the file's size and the time so far, and **This happens rarely, usually after an update.** The background sync waits until it ends.

From 15 seconds on, **Skip for now** stops it; nothing is lost, and it tries again at the next launch. Quitting the app stops it the same way.

If the disk is short, the app opens normally and says **Watchtower could not optimize its database**, with the free space it needs (twice the file's size) and what is available. Free that much space and relaunch.

Some updates also rebuild the search index of your Slack messages. Then the splash first shows **Updating search index —** with the time so far, and moves on to **Optimizing database** when the index is done. **Skip for now** works the same: the rebuild continues where it stopped at the next launch, or in the background while Watchtower syncs.

Until the rebuild finishes, search may miss older Slack messages; nothing is lost, and new messages are searchable right away. The rebuild removes the old index first and writes the new one into the space it frees, so it needs only 64 MiB free; with less, the app says **Watchtower could not update its search index**, with the free space it needs and what is available. If the rebuild fails three times at launch, the app stops trying it there and the background sync finishes it.

After three failed tries it waits for the next update and says so. You can also run it yourself with `watchtower db compact` ([Command line](../reference/cli.md)).

## Related

- [Turning features on and off](features-on-and-off.md): the switches behind this table.
- [Why a tab is empty](features-on-and-off.md#why-a-tab-is-empty-and-what-its-status-line-means)
- [Troubleshooting](../troubleshooting/README.md)

For developers: [docs/features/tray-daemon-lifecycle.md](../../features/tray-daemon-lifecycle.md), [docs/features/first-run.md](../../features/first-run.md), [docs/features/db-compact.md](../../features/db-compact.md)
