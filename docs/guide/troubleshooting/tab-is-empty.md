# A tab is empty

A tab, or a list in the Inbox, shows "No briefings yet", "No tracks yet" or a similar title plus a status line, and stays that way. This page tells you which switch and source it waits for, and what to do when the status line does not clear.

## What you see

An icon, a title, one sentence on what will land there, a **status line** and at most one button. The status line names the first thing missing. A tab you have never used shows **Try** and **Remove** instead. What each line means is in [Turning features on and off](../concepts/features-on-and-off.md#why-a-tab-is-empty-and-what-its-status-line-means).

## Why

A tab shows what a background job wrote. It stays empty until its feature is on, its source is connected, and the job has run once. These are the tabs and Inbox lists whose status line follows a feature:

| Tab or Inbox list | Feature (**Settings → Features**, or its **Built in** card) | Needs |
|---|---|---|
| Catch Up, Digests | Slack Digests | Slack |
| Inbox → Track my threads; People | Tracks (Track my threads), People Cards, plus Slack Digests | Slack |
| Inbox → Idea finder | Ideas & Decisions | Slack |
| Inbox → Morning brief | Daily Briefing (the plan follows Day Plan) | Any source, and Watchtower knows who you are |
| Inbox root, Messages | Attention detection | Any source, and Watchtower knows who you are |
| Memory | Memory (off by default) | Any source |
| Meetings | none | A calendar, or a recording |
| Statistics | none | Slack (the tab also shows with only mail connected, but stays empty) |

Targets, Workbench, Automations, Needs approval and your own Inbox folders have no status line: they stay empty until you add something.

## Fix

1. If the tab shows **Try**, press it: it takes the first missing step, and stays while another one is left. See [Modules you haven't set up](../features/menu.md#modules-you-havent-set-up).
2. Otherwise read the status line.
   - **Off — Turn on:** press **Turn on**.
   - **Connect Slack to get this** (or a calendar, Jira, a source): connect it in **Connections**.
   - **Choose Jira boards to get this:** Jira is connected but no board is picked. Press **Choose Jira boards**; it opens **Connections** → **Jira** on **Boards**, where you switch boards on.
   - **Needs Slack Digests** (Tracks, People): press **Turn on Slack Digests**; Tracks and People Cards run only with it.
   - **Watchtower isn't running:** the background sync has been stopped for at least 30 seconds, so nothing new arrives. Press **Start** on the banner at the top of the window; it says "Starting Watchtower…" until the sync is up, which can take up to a minute after an update. If you stopped it on purpose, **Dismiss** hides the banner until the next time it stops. If it does not start, the banner says why, with **Retry** and **Open Logs**; see [Sync is stuck or slow](sync-stuck-or-slow.md).
   - **Waiting for history to load** (Memory): a source is loading its first month; before its first run, Memory waits for it at most a day.
   - **Starts after the first sync**, **Preparing now**, a time ("Within ~15 min", "Today at 08:00"): wait. A first sync takes 3 to 5 minutes.
3. **Didn't work yet — retries automatically:** the reason follows the dot (·). If it names the Claude or Codex tool, go to [The Claude or Codex tool is not found or not signed in](ai-tool-not-found-or-not-signed-in.md). The next sync cycle retries on its own.
4. No status line, or it says a time that passed: check that Watchtower is running. See [Sync is stuck or slow](sync-stuck-or-slow.md).
5. A source is connected and the feature is on, but the tab is still "No … yet": the job found nothing to write. Digests need a channel with new messages; People needs a colleague with at least 3 messages in 7 days. The feature page lists each rule.

## How to check

The tab fills after the next cycle, or the status line changes to a time.

## If it did not help

Open the tab's feature page ([Catch Up](../features/catch-up.md), [Inbox](../features/inbox.md), [Digests](../features/digests.md)) for its own rules. A missing brief or plan has [its own page](no-briefing-or-day-plan.md).
