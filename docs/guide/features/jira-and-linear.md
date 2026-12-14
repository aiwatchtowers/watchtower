# Jira and Linear

Watchtower copies the Jira boards you pick onto your Mac and reads them into the briefing, the weekly digest, your tracks and targets, and the assistant's answers. It is for anyone who wants their issues in the same place as their messages and meetings, without opening Jira. Linear issues feed the same places; see [Linear](linear.md).

## Why use it

Jira shows one board at a time and knows nothing about your Slack threads. Here the same issues are read across every connected site and next to your conversations: your briefing lists what is assigned to you and what waits on you, the weekly digest shows how epics and sprints move, and the assistant can look an issue up while you chat.

## How it works

The background sync pulls issues from the boards you selected every 15 minutes (`jira.sync_interval_mins`), one pass per connected Jira site. Watchtower reads the local copy, so it shows what the last sync saw, and nothing is written back to Jira on its own. Each issue keeps every filled custom field under its Jira name, so the assistant can read them.

- The **briefing** lists issues assigned to you, issues that wait on your input, the active sprint's progress, and your stale and overdue issues.
- A **weekly digest** of a Jira or Linear install shows **Epic & Project Progress** (Jira epics and Linear projects with 3 or more issues) and **Active Sprints & Cycles**.
- Tracks and digests link the Jira keys their conversations mention, and a target or task carries the context of its linked issue.
- The assistant and automations can list issues, sprints and releases and read an issue's status history.

The **Jira Features** switches (role preset plus one switch per signal) decide which Jira signals show up in the briefing, the digests and track badges. They do not limit what the chat assistant can look up.

### Linear

Linear workspaces connect in **Connections** → **Linear**; the assistant can read and change their issues. See [Linear](linear.md).

## Using it
<!-- learn
id: jira-connect
title: Connect Jira
text: Press **Connect with <company>'s Atlassian app** in **Connections → Jira**, approve in the browser, then tick boards.
area: tasks
level: basics
kind: feature
since: 0.24.0
action: connect:jira
done_when: jira.connected
-->
<!-- learn
id: jira-boards
title: Change which boards sync
text: In **Connections → Jira → Boards**, press **Refresh Boards** and flip a board's switch to start or stop syncing it.
area: tasks
level: next
kind: tip
since: 0.24.0
action: nav:connections
requires: source:jira
-->
<!-- learn
id: jira-user-mapping
title: Match Jira people to Slack
text: Expand **User Mapping** in **Connections → Jira → People** and press **Resolve** to link Jira users to Slack people.
area: tasks
level: power
kind: tip
since: 0.24.0
action: nav:connections
requires: source:jira
-->
<!-- learn
id: jira-features
title: Pick Jira signals for your role
text: In **Connections → Jira → Sync**, pick a role under **Jira Features** to choose the signals briefings show.
area: tasks
level: power
kind: tip
since: 0.24.0
action: nav:connections
requires: source:jira
-->

1. Open **Connections** → **Jira**, press **Connect with <company>'s Atlassian app** and approve in the browser. The button appears once your [company's link or code](../start/company-setup.md) is connected; without one, press **Paste a company code** or connect with an API token (below). Watchtower's own Atlassian app is retired; **Set up for my company** makes yours. In Setup's Jira sheet you type nothing: if your account reaches several sites, pick one under **Choose a Site** and press **Continue**. Until you press **Continue**, **Cancel** stops the connect and nothing is added; after it, the site is added even if the sheet closes. Add a second site the same way. **Also connect Confluence** (ticked by default) makes the same sign-in cover Confluence for [knowledge search](search-and-knowledge.md); untick it for Jira only. If Atlassian refuses Confluence, a second sign-in tab connects Jira alone and the next step says so. If Atlassian shows an error page instead, press **Cancel**: the box unticks itself, so **Connect** again signs in to Jira only.
2. After the approval the sheet turns into **Choose Boards**: tick the boards to sync and press **Done**. Only ticked boards sync. With Confluence, a line names the spaces it picked. To change them later, open **Connections** → **Jira** → **Boards**, press **Refresh Boards** (**Fetch Boards** when the list is empty) and flip a board's switch. Search matches name or key; **Selected** keeps what was ticked when the list opened or a filter changed.
3. Wait for the first sync. **Last sync** and **Issues synced** in **Connections** → **Jira** → **Sync** show progress.
4. To link Jira users to Slack people, expand **User Mapping** in **Connections** → **Jira** → **People** and press **Resolve**, or use **Assign Slack user** on an unmatched row.
5. A board's row opens its profile in place; **Boards** at the top goes back. **Re-analyze** rebuilds the profile (workflow stages, estimation field) after the board's setup changed.
6. To change which Jira signals the briefing and people cards include, open **Jira Features** on **Sync** and pick a role, or flip single switches. **Reset to Role Defaults** undoes your changes.

### Connect with an API token
<!-- learn
id: jira-api-token
title: Connect Jira with an API token
text: No company Atlassian app yet? Press **Connect with an API token** in **Connections → Jira** and paste your own token.
area: tasks
level: next
kind: feature
since: 0.29.0
action: nav:connections
-->

For when your company has no Atlassian app, or you prefer a token. Press **Connect with an API token**, then **Open Atlassian's token page** and create a token with scopes (**Copy scopes** copies them). Fill in **Site**, **Atlassian email** and **API token** and press **Connect**. Watchtower checks the token with the site before storing it, and keeps it only on your Mac. A token without Confluence access connects Jira alone.

When a token expires or is revoked, its row says "The API token stopped working (expired or revoked) — paste a new one": press **Paste a new token**. The data stays; only the 30-day rule of [revoked access](../concepts/revoked-access.md) can still delete it, and while it applies the row names that day. If your organization does not allow API tokens, the button is gone and token sites stop syncing, keeping their data.

## When it's empty or wrong

- **The briefing shows none of your Jira issues.** Check that a board is on in **Connections** → **Jira** → **Boards** and that **Last sync** on **Sync** has run. Then check that **My Issues in Briefing** is on under **Jira Features**.
- **A comment or issue deleted in Jira is still shown.** A comment goes when that issue next syncs; an issue within about a day.
- **A Jira site row shows a Re-login button.** Atlassian revoked the grant, so that site stops syncing until you press **Re-login** in **Connections** → **Jira**.
- **"Watchtower's shared Atlassian app is retired".** Sign the site in again through your company's app (**Set up for my company** if nobody has) or with an API token.
- **"Re-login needed — your company changed its app; open the new link".** Your company replaced or rotated its Atlassian app. Paste the new code or open the new link.
- **"Re-login to finish the setup".** The sign-in lacks the permission that erases people who closed their Atlassian account. Press **Re-login**.

Site needs **Re-login**? See [An account needs attention](../troubleshooting/account-needs-attention.md).

## Related

- [Linear](linear.md): connecting Linear workspaces and what reads them.
- [Search and knowledge](search-and-knowledge.md): Jira issues and comments are searchable by the assistant.

For developers: [docs/features/jira-multi-account.md](../../features/jira-multi-account.md), [docs/features/jira-changelog.md](../../features/jira-changelog.md), [docs/features/linear.md](../../features/linear.md)
