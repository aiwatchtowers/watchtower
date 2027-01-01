# Logins while an account's data is being deleted

A login must never write a sign-in or an `ok` for an account whose purge is running, and a purge must never delete a sign-in that a newer login saved. This note tells how the login paths and the purge of [revoke-purge.md](revoke-purge.md) exclude each other. The contract is PURGE-02 in [account-purge.md](../inventory/account-purge.md).

## Before the first write

The Desktop disables **Re-login** while the purge runs, and every CLI login path refuses with `refuseLoginDuringPurge` (`cmd/accounts.go`, over `db.LoginPurgeCheck`): "<source> account <id>: watchtower is deleting this account's data; log in again once it finishes (see 'watchtower accounts purges')". No sign-in or account column is written. The paths:

- Slack: `slack login`, `slack add` and the onboarding sign-in (`connectSlackAccount`), and the PKCE connect.
- Google: `google login`, `google add`, `gmail login`, `calendar login` (`googleLoginConsent`, before the consent).
- Jira: `jira login`, `jira add` (`connectJiraAccount`).
- Linear: `linear login` (`relinkLinearAccount`), and `linear add` that brings back a removed workspace (`reviveLinearAccount`).

The check returns the database clock it ran at (RFC 3339 UTC seconds, like `started_at`). The login's first check is its `checkedAt`.

## The `ok` write

`recordLoginOK` writes the `ok` through `db.SetAccountLoginOK(source, id, checkedAt)`; Google uses `db.SetGoogleAccountLoginOK`, which writes the address and services in the same statement. It is one `UPDATE` that requires no purge of the account `running`, nor `done` or `failed` with `started_at >= checkedAt`. A tie refuses. An empty `checkedAt` (a new row) asks only for none running.

SQLite orders it against `StartAccountPurge`:

- **The purge starts first:** the `ok` is refused, even when that purge has already finished. The login fails with the same message and writes no `ok`. `google add --client-id --json`, `company check google` and `company check atlassian` answer `rejected` / `purge_running`.
- **The `ok` is first:** the purge's own access check refuses to start.
- **A purge that started before the first check** does not refuse it: a Re-login after a purge revives the account.

## One hold of the token lock

Every login makes its network calls (identity, `/myself`, the viewer, the token check, Google's consent and address) before the lock, from the grant in memory. Then, in one hold, it checks again since its first check (`refuseLoginDuringPurgeSince`), saves the sign-in, writes the `ok`, and when refused deletes what it just saved (`lockedLogin`, Google's `lockedGoogleLogin`, Slack's `signInSlackAccount` and `writeSlackGrant`). So a stale login is refused before it saves, and a newer login's token is never touched.

- **Jira and Linear** write the owner in the same hold right after the `ok`, so a refused connect leaves the old owner.
- **Google's lock** is `calendar.TokenStore.Lock` (`google_token_<id>.json.lock`). The purge's delete, `google remove`, the logout and the legacy token migration take it too.
  - `google remove` and the logout change nothing without the lock, and revoke at Google only after it.
  - The legacy migration never moves a token onto an account the purge holds. It reads the accounts and the purge ledger in one snapshot (`db.PurgeSnapshot`), and a verify hold counts whatever the purge switch says.

## When the first check happens

- **Slack PKCE connect** (Re-login, a connect link or code, the company chain): the earlier of its preflight check and the moment its sign-in opened (`connectSince`, `slackconnect.Result.Opened`). So a purge that runs to its end while the consent is open refuses it. The preflight runs right before the flow begins and its clock travels on the flow (`slackconnect.Target.PurgeCheckedAt`). A link's confirm, and a start without an account, count from the opening only.
- **Google:** before the consent opens. It is the row's own check when the row is known then (`google login`, `gmail login`, `calendar login`, `google add` and `google add --client-id --account N`), else the clock at the opening (`google add --company`, `--client-id` without `--account`, `company check google`).

## Google rows that change during the consent

- The login requires the row to still exist; a `google remove` meanwhile refuses it (`account_gone`).
- A company's or own project's grant checks in the hold that it covers every service the row syncs (`grant_too_narrow`).
- Refused, it deletes only what it saved: the token, and the stored `google_credentials` client only when it wrote one (an account tied to a company or an own project). A legacy row keeps its stored client.
- A new row whose login does not land is rolled back in the hold while unused. The roll-back keeps a row that another login confirmed or gave a token, and one whose token it cannot check. Without the lock it removes only the row, no file (`rollbackNewGoogleRow`). A stop while a grant waits for the lock is the `cancelled` result line.

## What can be left behind

- What a refused login wrote to its row beside the `ok` stays: Jira's site, a Linear revive's company tie, a late Google refusal's stored client bundle and client tie.
- A login that dies after its files and before the `ok` leaves the account's status as it was: a scheduled purge still runs, or a later sync's `ok` proves access.
- Sync passes keep an unconditional `ok`, because the sync phases skip a held account. If one confirms access after the purge started anyway, the purge keeps the sign-ins and the account.

Accepted gaps:

- A row found only by the grant has no check of its own before the consent. A purge already running when the consent opened, and finished before the grant checks the row, does not refuse the grant: it counts as a Re-login after that purge.
- A logout revokes at Google after its lock hold, so a Re-login that completes in between can have its new grant killed. The next sync marks the account `revoked` and it asks for another Re-login.
