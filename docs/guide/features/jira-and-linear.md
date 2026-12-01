# Jira and Linear

Watchtower copies the Jira boards you pick onto your Mac and turns them into four overview tabs: **Project Map**, **Releases**, **Blockers** and **Workload**. It is for anyone who wants to see what is stuck, late or overloaded without opening Jira. Linear workspaces connect in **Connections** too, and their issues show in **Blockers** and the weekly digest's progress next to Jira's.

## Why use it

Jira shows one board at a time. Here the same data is read across every connected site: which epics slip, which release is at risk, which issues have sat in progress for a week, and who carries too much. The same issues also feed the briefing, the inbox and the assistant's answers.

## How it works
<!-- learn
id: jira-blockers
title: See what is blocked or stale
text: Open **Blockers** for Jira and Linear issues that are blocked or sat in progress for over 7 days.
area: tasks
level: basics
kind: feature
since: 0.24.0
action: nav:blockers
requires: source:jira
-->
<!-- learn
id: jira-workload
title: Spot who carries too much
text: **Workload** marks each person **Overload**, **Watch** or **Low** from their late, blocked and open issues.
area: tasks
level: next
kind: feature
since: 0.24.0
action: nav:workload
requires: source:jira
-->
<!-- learn
id: jira-releases
title: Check which releases are at risk
text: **Releases** marks an unreleased fix version **At Risk** when too much is blocked or time runs short.
area: tasks
level: next
kind: feature
since: 0.24.0
action: nav:releases
requires: source:jira
-->
<!-- learn
id: jira-project-map
title: See which epics slip
text: **Project Map** rates each epic **On Track**, **At Risk** or **Behind** from its velocity and due date.
area: tasks
level: next
kind: feature
since: 0.24.0
action: nav:projectMap
requires: source:jira
-->

The background sync pulls issues from the boards you selected every 15 minutes (`jira.sync_interval_mins`), one pass per connected Jira site. Nothing is written back to Jira from the tabs. The four tabs read the local copy, so they show what the last sync saw.

- **Blockers** lists Jira and Linear issues of two kinds. *Blocked* means a Jira status name contains "block", or a Linear issue is blocked by another one that is not done; done issues never count. *Stale* means it is in progress and its status category has not changed for more than 7 days.
- A **weekly digest** of a Jira or Linear install shows **Epic & Project Progress** (Jira epics and Linear projects with 3 or more issues) and **Active Sprints & Cycles**.
- **Workload** has one row per Jira assignee matched to a Slack user, by email first and then by a close name match, even when they have nothing open.
- **Workload** signals: **Overload** when someone has more than 2 late issues, more than 3 blocked or more than 15 open. **Watch** above 0 late, above 1 blocked or above 10 open. **Low** when they have nothing open (the command-line dashboard also requires fewer than 5 Slack messages).
- **Releases** shows fix versions that are not released and not archived, with an **At Risk** badge when more than 30% of the issues are blocked, or less than 7 days remain and under 80% is done.
- **Project Map** gives each epic a status of **On Track**, **At Risk** or **Behind**, from its velocity over recent weeks against its due date.

The **Jira Features** switches (role preset plus one switch per signal) decide which Jira signals show up in the briefing, people cards, the command-line dashboards and badges, and the "without Jira" check in digests. They do not hide the tabs, and they do not limit what the chat assistant can look up.

### Linear

Linear workspaces connect in **Connections** → **Linear**; their issues show in **Blockers** and the weekly digest next to Jira's, and the assistant can read and change them. See [Linear](linear.md).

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
text: People missing from **Workload**? Expand **User Mapping** in **Connections → Jira → People** and press **Resolve**.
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
text: In **Connections → Jira → Sync**, under **Jira Features**, pick a role to choose which Jira signals the briefing and people cards show.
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
4. Open **Workload**. If people are missing, expand **User Mapping** in **Connections** → **Jira** → **People** and press **Resolve**, or use **Assign Slack user** on an unmatched row.
5. A board's row opens its profile in place; **Boards** at the top goes back. **Re-analyze** rebuilds the profile (workflow stages, estimation field) after the board's setup changed.
6. To change which Jira signals the briefing and people cards include, open **Jira Features** on **Sync** and pick a role, or flip single switches. **Reset to Role Defaults** undoes your changes.

An issue or epic key on any tab opens in Jira.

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

- **A tab says Jira isn't connected.** The tab says "Connect Jira to get this". Press **Connect Jira**; it opens **Connections** → **Jira**.
- **A tab says "Choose Jira boards to get this".** Jira is connected but no board is picked, so nothing syncs. Press **Choose Jira boards**; it opens **Connections** → **Jira** → **Boards**.
- **A tab says "No blockers yet", "No workload yet" or similar.** Jira is connected but no data has arrived. Check that a board is switched on in **Connections** → **Jira** and wait for a sync.
- **Workload is empty though Jira has issues.** No Jira user is matched to a Slack user. Connect Slack, then press **Resolve** in **User Mapping**.
- **A comment or issue deleted in Jira is still shown.** A comment disappears the next time that issue is synced; an issue within about a day.
- **A Jira site row shows a Re-login button.** Atlassian revoked the grant, so that site stops syncing until you press **Re-login** in **Connections** → **Jira**.
- **"Watchtower's shared Atlassian app is retired".** Sign the site in again through your company's app (**Set up for my company** if nobody has) or with an API token.
- **"Re-login needed — your company changed its app; open the new link".** Your company replaced or rotated its Atlassian app. Paste the new code or open the new link.
- **"Re-login to finish the setup".** The sign-in lacks the permission that erases people who closed their Atlassian account. Press **Re-login**.
- **Blockers misses an issue you call blocked.** A Jira issue is listed as blocked only when its status name contains "block"; a flag or label is not read. A Linear issue needs an open "blocked by" relation. Links only build the chain shown under a listed issue.

Site needs **Re-login**? See [An account needs attention](../troubleshooting/account-needs-attention.md).

## Related

- [Linear](linear.md): connecting Linear workspaces and what reads them.
- [Search and knowledge](search-and-knowledge.md): Jira issues and comments are searchable by the assistant.

For developers: [docs/features/jira-multi-account.md](../../features/jira-multi-account.md), [docs/features/jira-changelog.md](../../features/jira-changelog.md), [docs/features/linear.md](../../features/linear.md)
