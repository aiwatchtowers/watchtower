# Owner identity

Watchtower belongs to one person. Everything that needs "the owner" (day plan, briefing, inbox, tracks, profile) asks one resolver, so an install with only Google, Jira, Linear or a mailbox works like a Slack one. Contracts: [owner-identity inventory](../inventory/owner-identity.md) (OWNER-01 one owner, one ladder; OWNER-02 no silent skip). Design: `docs/superpowers/specs/2026-09-25-no-slack-owner-identity-design.md`.

## The ladder

`(*DB) ResolveOwner() (Owner, error)` in `internal/db/owner.go`. First match wins:

| Rung | Row | `Owner.ID` |
|---|---|---|
| Slack | `slack_accounts` with `id = 1` and a `current_user_id` | that id, unchanged |
| Google | first `google_accounts` row with an email | `google:<lower-cased email>` |
| Jira | first **enabled** `jira_accounts` row with `owner_account_id` | `jira:<id>` |
| Linear | first **enabled** `linear_accounts` row with `owner_user_id` | `linear:<id>` |
| Email | first `email_accounts` row (IMAP or Outlook) whose address has an `@` after its first character | `email:<lower-cased address>` |

- "First" is by row id. A `removed` or `purged` account never counts (Google and email have no `removed` status). A bare IMAP login such as `jdoe` names no one. A CalDAV account alone yields no owner.
- The email rung stays last, so that no existing owner id changes.
- **Enrichment does not depend on the winning rung.** `SlackUserID`, `Email`, `JiraAccountID`, `DisplayName` and `LinearUserIDs` come from whichever connected source has them: a Slack owner still gets a `JiraAccountID`. `jira_user_map` is the last resort for `JiraAccountID`. `LinearUserIDs` lists the owner's id on every enabled Linear account.
- `RequireOwner()` is `ResolveOwner` plus `db.ErrNoOwner` when unknown. Every command the user starts uses it.

## Rows keyed by the owner

- `user_profile` is a singleton. Its key column is still called `slack_user_id`, but it holds `Owner.ID` of any shape. `GetOwnerProfile` reads the exact key, else the most recently updated row; `UpsertOwnerProfile` re-keys that fallback row to the current id in the same transaction. So a rung switch (Google first, Slack later) keeps one profile.
- `(*DB) AdoptOwnerRows(ownerID)` (`internal/db/profile.go`) moves the profile, briefings and day plans written under another id. A date the current owner already has keeps its row (`UPDATE OR IGNORE`). It reads first and opens a write transaction only when something would move.
- `briefing.RunForDate`, `dayplan.Pipeline.Run` and the daemon's `dayPlanOwner` call it **before** they look for today's row; without that, a rung switch would generate a second briefing or plan for the day.
- Onboarding may write a profile before any owner exists. It parks the row under `"pending:owner"` (`ProfileQueries.pendingOwnerKey`, Swift only), because onboarding must never dead-end. The first owner adopts the row on either side, since the fallback is "most recently updated", not the literal key.

## No owner

- CLI commands and the MCP tool `get_today_briefing` fail with `db.ErrNoOwner`. `briefing.RunForDate` returns that error, never `(0, nil)`, which means "nothing to summarize".
- The daemon skips the phase as benign: no attempt-budget charge and one log line per phase per UTC day (`logNoOwnerOnce`, `internal/daemon/owner.go`; the memo is in memory, so a restart may print the line again).
- The inbox pipeline gates on `Owner.Known()`, not on a Slack id. Jira mention detection and auto-resolve match every Atlassian id the owner maps to, not only the first.
- The Desktop shows `NoOwnerEmptyState` (with **Open Connections**) in the Inbox's empty list and in the Inbox's day pane, and hides Generate, Regenerate and Reset. Home's Getting ready cards for Inbox, Briefing and Day Plan read `.needsSource(.ownerIdentity)`. They stay cards, not Connect rows, so that the zone stays open.
- `.ownerIdentityPending` ("Waiting for your Jira identity…") shows while an enabled, healthy Jira or Linear account has not reported its owner id (`OwnerQueries.pendingIdentitySource`).
- `AppState.owner` is re-read on database open, on every reload of an account list, and when the Inbox appears.

## Limits

- A new Jira account can show the no-owner state for a while: `owner_account_id` is filled at connect, best effort. If `/myself` failed then, it stays empty until the next daemon start fills it (`cmd/jira_owner.go`, from `wireJiraSyncers`).

## Dual path

`OwnerQueries.resolve(_:)` (`WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/OwnerQueries.swift`) copies the SQL, the ladder and the enrichment order of `internal/db/owner.go`; `ProfileQueries.fetchOwnerProfile` and `upsertOwnerProfile` copy the profile rules. Change both sides together. No other code may read the owner from `slack_accounts`: source scans on both sides fail on it (guard list in the inventory).
