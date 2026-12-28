# An account needs attention

A service in **Connections** shows a red dot, an account row has a **Re-login** button, or a row says it stopped syncing. One account failing never stops the others, so the rest of Watchtower keeps working on what it has.

## What you see

- A red dot on a service. It means at least one of its accounts has a problem. Hover the dot on an account row for the reason.
- A **Re-login** button (Slack, Google, Jira), or an orange dot for a revoked mail account.
- "Stopped syncing: this server uses no TLS …" on a mail account, or "… uses plain http …" on a CalDAV calendar.
- "Google Calendar for <name> can't sync" on the **Meetings** tab, with **Reconnect**.
- "Loading history paused — reconnect the account" in the menu bar.
- A red line saying the account's data will be deleted, or **Data deleted** on the row. This happens only with [revoked-access deletion](../concepts/revoked-access.md) on. A removed or deleted Slack workspace is not listed: its notice is on Home and in a notification.

## Why

The service revoked or expired the sign-in (a password change, an admin removing the app, a long idle period), or the server refused the connection. Watchtower keeps what it already synced and stops asking until you sign in again, unless [revoked-access deletion](../concepts/revoked-access.md) is on: then the data is deleted after a notice (72 hours unless your organization sets another).

## Fix

1. **Slack:** on the account row press **Re-login**, then approve in the browser. A healthy row shows **Reconnect**, which also grants new permissions such as sending messages. A row that shows **Move to Full** is on Watchtower's retired shared app and cannot sign in again there: connect it through your workspace's app ([Move off the shared Slack app](../features/slack-full.md#move-off-the-shared-slack-app)).
2. **Google and Jira:** press **Re-login** on the row and approve in the browser.
3. **Linear:** in **Connections** → **Linear**, press **Re-login** on the row. A browser workspace signs in again; an API-key workspace asks for a new key. `watchtower linear login --account N` does the same in a terminal.
4. **Email (IMAP, Outlook) and CalDAV or ICS:** these rows have no **Re-login** (an Outlook row that says "Re-login needed — …" is fixed by step 5 instead, without removing anything). Remove the account and add it again, using SSL or STARTTLS for mail and an https URL for CalDAV.
   **Known issue:** removing an Email or Calendar account deletes the mail or events synced from it, though the dialog says they are kept. Removing a Google account deletes them too, and its dialog says so. Before you remove one, make sure you can live without the old mail or events; adding the account again syncs recent mail and events from the server again, and older mail returns through [history backfill](../concepts/history-backfill.md). Slack and Jira keep their data. See [Known issues](known-issues.md).

5. **A row that says "Re-login needed — …"** (Slack, Google, Jira, Linear, Outlook): the app it signed in through changed or is unknown here. For "<company> changed its app", press **Re-login**. For "open the new link" or "open your company's link", press **Paste a company code** and paste your company's current code ([where to find it](../start/join-a-company.md)). For "Google refused your project's sign-in" (a Google account on your own project), press **Use my own Google project** and set the project up again. A Jira row "The API token stopped working" takes **Paste a new token**. The data stays in each case.

A row that says **Data deleted** (Google, Jira or Linear) is fixed the same way, with **Re-login**; the account then syncs again from scratch. A Slack workspace whose data was deleted leaves the list: connect it again — with **Add Slack Workspace**, or through your company's Watchtower app (in **Connections → Slack**, paste its connect link or code, or paste your company code) — and sign in as the same Slack user, and its row comes back. Signed in as another Slack user, it is added as a new account and the old data's deletion goes ahead (`watchtower accounts purges` shows what is scheduled). See [My data was deleted](../concepts/revoked-access.md#my-data-was-deleted).

## Slack is signed in to a different workspace

A Slack row says **Signed in to a different Slack workspace (…) — Re-login to …**, or **Re-login** stops with "sign in to "…", this account's Slack workspace (you chose "…"); to also connect the one you chose, use Add Slack Workspace (`watchtower slack add`)". An account keeps the workspace its messages came from, so Watchtower refuses a sign-in into another one and syncs nothing for that account until it is back.

1. Press **Re-login** on the row. If Slack's page shows another workspace, switch to the one the row names first, then approve.
2. To use the workspace you chose by mistake too, press **Add Slack Workspace** and sign in to it there; it becomes an account of its own.

After the fix, the next sync fetches the days the account missed, up to 30 days back. Days a sync already passed over can be fetched again in a terminal: `watchtower slack backfill --account 1 --from 2026-03-02 --to 2026-03-06`, with the account id from `watchtower slack accounts` (at most 31 days per run). With digests on, it writes digests for each channel's days that had no digest yet, and rebuilds the daily summary of those days. On a day that already has a digest for a channel, the fetched messages are saved and searchable but not digested. Messages newer than a channel's latest digest (for a channel never digested, newer than the first sync's look-back) are left to the regular digests. Mentions from those days, and from the days the account was stopped, show in digests, not in the Inbox; your other accounts' mentions keep reaching the Inbox meanwhile.

## A sign-in waits in the browser

A row, section or card says **Waiting for the … sign-in in your browser…** with **Cancel**. A row shows only **Cancel**; a section or card greys out or hides its other buttons. The sign-in waits for the browser page to come back to Watchtower, which never happens when the page shows an error (such as Google's "Access blocked") or you closed it.

1. Press **Cancel**. The sign-in stops at once, with no error, and its button comes back: **Re-login** or **Sign in again** on a row, **Grant Confluence access** in the Confluence section.
2. Press that button to try again.
3. If the browser shows the same error again, check which app the page names:
   - Google's "Access blocked: … has not passed verification" for Watchtower's own app means the app is still in Google's verification, and no company admin can change that. Try again later, or contact Watchtower support or the person who set Watchtower up for you.
   - For your company's own app, your company's admin has to add your account to it.

If you pressed **Cancel** just as the sign-in finished, the account may show as connected anyway: that sign-in went through.

## How to check

The dot turns green and the next sync cycle brings new data. The service dot stays red until every account under it is healthy.

## If it did not help

If it fails again at once, read the red error under the account list. A disabled Slack or Jira account (**Enabled** off) shows no problem and syncs nothing. Details on accounts are in [Sources and accounts](../concepts/sources-and-accounts.md).
