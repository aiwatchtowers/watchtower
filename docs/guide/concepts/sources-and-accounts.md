# Sources and accounts

A source is an account Watchtower reads from. You connect them in **Connections**, under TOOLS in the sidebar, and almost every feature is only as full as the sources behind it. You can connect several accounts of the same kind.

## The Connections tab

**Connections** opens on a card per source: its status dot, how many accounts it has and one line, such as the account that needs you or what connecting it brings. **Quick Connections** sits apart under **TOOLS FOR AI**. Click a card to open that service, with the list of services beside it and **All Connections** to go back; **Connect…** at the top opens the service you pick. With Claude or Codex installed, a card with no account also offers **Connect with Claude** (or Codex), and the assistant sets the source up with you: see [Connect with an agent](../features/connect-with-an-agent.md).

A service that needs you gets a banner on top with **Reconnect**, which opens the service, and the **Connections** row in the sidebar shows how many services need you. An account you switched off does not count, nor a source your company blocks. **Settings → Connections** only has an **Open Connections** button that brings you here.

## What each source gives

| Source | Where | What Watchtower takes | What reads it |
|---|---|---|---|
| **Slack** | Connections → Slack | Messages, mentions and threads of the workspaces you connect, plus your own reactions | Digests, Tracks, People, Catch Up, Attention detection, Reaction Commands |
| **Google** | Connections → Google | Calendar events and the Gmail inbox, switched separately per account | Meetings, meeting prep, Day Plan, Briefings, Attention detection, Stream Digests, Ideas, Knowledge search |
| **Email** | Connections → Email | New mail from an IMAP or Outlook mailbox | Knowledge search, Catch Up, Attention detection |
| **Calendar** | Connections → Calendar | A CalDAV account or an ICS feed | Meetings, meeting prep, Day Plan |
| **Jira** | Connections → Jira | Issues, boards, sprints, releases and comments of a Jira Cloud site; Confluence spaces you pick under the site on its **Accounts** page; boards on its **Boards** page | Targets, Briefings, Digests, Knowledge search, Ideas |
| **Linear** | Connections → Linear | Issues, cycles and projects of the teams you select ([Linear](../features/linear.md)) | Attention detection, Briefings, Day Plan, Stream Digests, Ideas, Knowledge search, weekly digest progress, the main chat; identifies you as the owner |
| **Quick Connections** | Connections → Quick Connections | Nothing is synced. The assistant can call an external tool server (MCP) you add, only when you ask in chat | The main chat. See [Quick Connections](../features/quick-connections.md) |

Slack syncs in **Full**, through your workspace's own Watchtower app: one person sets it up, colleagues connect from its About page in Slack ([Slack Full](../features/slack-full.md)). Slack is read-only. The assistant sends a Slack message only after you approve it, and Slack may ask you to reconnect once to grant that permission. Why Watchtower asks for each Slack permission:

- **History and channel lists** of public and private channels, DMs and group DMs, and **search**: to keep the local copy on your Mac.
- **Open a DM and post a message**: only when you press Approve.
- **People's names and emails**: to match them with your calendar, Jira and Linear.
- **Files**: to describe images you were sent. **Your reactions**: for reaction commands.
- **The workspace's name and custom emoji**: to show them. A sign-in granted before the emoji permission existed keeps syncing without emoji until you **Re-login**.

## Live Slack through your Claude or ChatGPT account
<!-- learn
id: sources-live-slack
title: Ask about Slack beyond the synced copy
text: With the Slack connector on in your Claude or ChatGPT account, **Chats** can read what Watchtower has not synced.
area: assistant
level: next
kind: feature
since: 0.28.3
-->

If your Claude or ChatGPT account has its Slack connector turned on, the assistant in **Chats** can use it for what Watchtower has not synced: a channel outside your synced scope, a channel you set to **Stop syncing** in [Statistics](../features/statistics.md), a date older than the history, a first sync that is still running. The assistant looks in Watchtower's own data first and says which part of an answer came from Live. Watchtower checks the connector with one real read when you open **Connections → Slack** (unless it checked in the last 10 minutes) and at a chat's first Slack lookup once the last check is a day old; `watchtower slack live probe` runs the check now. Live is not on the iPhone.

**What is not kept.** A Live answer stays in that chat and nowhere else. A conversation that used Live feeds no ideas, memory, coach, target next steps or Knowledge, and **Add to Knowledge** is disabled on its artifacts. A `remember:` line is saved only when it is your own words.

**When it is off.** While **Slack** is ticked in [On This Mac Only](ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac), Live Slack is off: it would send messages to Claude or ChatGPT.

**Automations.** An automation can read through the connector when its recipe asks for **Live Slack** (`slack:live`), but at most once an hour: a tighter schedule is refused, and a run that comes sooner ends cancelled with "Live Slack: at most once an hour". Its Slack writes are still proposals you approve, and its outputs stay in the Inbox but do not appear in the briefing.

**Codex.** A Codex chat reads through the connector only with a ChatGPT login, and read-only. With Live alone and no connected Slack account, it cannot send a Slack message; connect Slack to send.

## Several accounts of one kind
<!-- learn
id: sources-second-account
title: Connect a second workspace
text: Add another Slack workspace, Google account or Jira site in **Connections**; each syncs on its own.
area: setup
level: next
kind: feature
since: 0.24.0
-->
<!-- learn
id: sources-pause-account
title: Pause an account, keep its data
text: Turn off a Slack or Jira account's **Enabled** switch to stop syncing it without removing anything.
area: setup
level: next
kind: tip
since: 0.24.0
-->

Each account syncs on its own. One account failing never stops the others, and its row shows the problem while the rest keep working.

Slack and Jira rows have an **Enabled** switch that stops syncing an account without removing it. Turning it back on syncs new messages again, but a month of history that was still loading does not resume. Names are made automatically (team name, site name, mail domain) and **Rename…** changes one.

A red dot on a service means at least one of its accounts has a problem. An expired or revoked sign-in is the usual cause.

A source your company's profile forbids is listed as **Blocked by your organization**: its accounts stop syncing and keep their data, and nothing new can be connected.

Use **Reconnect Slack** or **Re-login** on the row (**Move to Full** on an account of the retiring shared Slack app). Your data stays and syncing resumes. More in [Troubleshooting](../troubleshooting/README.md).

## Whose app an account signs in through
<!-- learn: none -->

Every account signs in through an app: your company's, from its [company setup](../start/company-setup.md); your own (your own Google project, an Atlassian API token, a Linear API key); or one of Watchtower's shared apps. Each service's page in **Connections** groups its accounts that way, company by company.

- **Google:** Watchtower's shared app connects Calendar only (**Connect Google Calendar**). Gmail needs your company's Google project or your own (**Use my own Google project**). A Gmail account already on the shared app keeps syncing until Google stops its sign-in; until then the Google page says "Gmail is leaving Watchtower's shared Google app".
- **Jira and Confluence:** Watchtower's shared Atlassian app is retired, with no grace period. Its sites show "Watchtower's shared Atlassian app is retired" and sign in again through your company's Atlassian app or with an API token ([Jira and Linear](../features/jira-and-linear.md)). Their data stays meanwhile.
- **Linear and Outlook:** Watchtower's own apps still connect them; a company setup can bring the company's own instead.
- **Slack:** through your workspace's own app ([Slack Full](../features/slack-full.md)).

A row that says "Re-login needed — open your company's link" signed in through an app this Watchtower no longer knows. Paste your company's code or open its link; your data stays meanwhile.

## What removing an account does

It depends on the source. **Remove** always stops syncing and deletes the sign-in from your Mac.

- **Slack and Jira:** the data already synced stays until the deletion below: messages, digests, issues, boards.
- **Google, Email and Calendar:** the mail and calendar events synced from that account are deleted from the local database (a Google account keeps events tied to a recording or recap). Digests, briefings and other AI results built from them stay.

With **Delete an account's data when its access ends** turned on (it is off by default), a removed Slack workspace's data is deleted after a notice (72 hours unless your organization sets another) counted from Watchtower's next pass after the remove, and a removed Jira or Linear account's once it has not been reached for 30 days, after the same notice. A revoked account goes the same way. See [Revoked access deletes an account's data](revoked-access.md).

**Known issue:** the confirmation dialog for Email and Calendar says synced data is kept, but it is deleted (Google's dialog says it is deleted). If you need the mail or events, do not remove the account; use its **Enabled** switch where there is one, or remove it only after you have what you need. Slack and Jira do keep their data.

## Why Watchtower needs to know who you are

Briefings, Day Plan and Inbox are about you, so they need your identity before they run. Watchtower takes it from the first source that can supply it, in this order: Slack account #1 (if you remove it, another workspace does not take over), the first Google account, the first enabled Jira site, the first enabled Linear account, the first email (IMAP or Outlook) account's address. Other accounts then add details such as your email or Jira id.

With none connected, Briefings, Day Plan and Inbox say "Connect Slack, Google, Jira, Linear or an email account so Watchtower knows who you are", Home's cards for them name the same accounts, and those three never run. A calendar alone does not identify you. Connecting any one fixes it. A freshly connected Jira site can show this message for a moment, until Jira reports who you are.

## Related

- [Set up Watchtower](../start/setup.md)
- [Set up Watchtower for your company](../start/company-setup.md)
- [Connect with an agent](../features/connect-with-an-agent.md): let Claude or Codex set a source up with you.
- [History backfill](history-backfill.md): what happens to a source's older data after you connect it.
- [Privacy](privacy.md)

For developers: [docs/features/slack-multi-account.md](../../features/slack-multi-account.md), [google-multi-account.md](../../features/google-multi-account.md), [jira-multi-account.md](../../features/jira-multi-account.md), [owner-identity.md](../../features/owner-identity.md)
