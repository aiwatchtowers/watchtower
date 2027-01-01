# Google accounts

Watchtower connects any number of Google accounts. Each account has its own sign-in, services (Calendar, Gmail), status and watermarks, and one broken account never stops another. This note also holds the one rule for account labels of every source. Design: `docs/superpowers/specs/2026-07-30-google-multi-account-design.md`. Guide: [Your company's Google](../guide/connect/company-google.md).

## Data

One `google_accounts` row per account: `email`, `label`, `client_id`, `company_slug`, `calendar_enabled`, `gmail_enabled`, `status`/`error`, `gmail_last_internal_date` (sync watermark), `memory_gmail_last_extracted_ts` (memory watermark), `deletions_checked_at` (the daily deleted-mail check, [source-deletions.md](source-deletions.md)).

- `gmail_messages` is keyed by `(account_id, id)`. `calendar_calendars.account_id` is NULL for CalDAV and ICS rows. `calendar_events.ical_uid` is stored but nothing removes cross-account duplicates with it.
- The token (`google_token`, shared by Calendar and Gmail) and an account's own OAuth client (`google_credentials`) are sealed in `account_secrets` ([db-encryption.md](db-encryption.md)). `client_id` is copied to the row for display; the client secret exists only in the sealed value.
- **Every write or delete of a sign-in, and every row write that must pair with it, holds the account's token lock** (`lockGoogleToken`): login, purge, `google remove`, logout and the legacy move. A caller that cannot take the lock changes nothing.

## CLI

- `google add [--calendar --gmail] [--label L] [--company <slug>] [--client-id X --client-secret-stdin [--account N] [--json]] [--no-open] [--app-return]`
- `google login --account <id>` signs in again; `google accounts [--json]` lists; `google rename <id> <name>`; `google remove <id>`.
- `google login`, `gmail login` and `calendar login` without an account work on the first account.

A sign-in turns on the global `calendar.enabled` / `gmail.enabled` switch of every service the consent granted (`recordGoogleConnection`). This includes a re-login after the owner had turned the switch off. An ungranted service keeps its switch, and a failed switch write is only a warning. The Desktop's `ConfigService.save()` writes a switch only when that instance changed it, so a stale Settings window cannot turn it back off.

A login lands in one token-lock hold (`lockedGoogleLogin`): the row still exists, no purge holds it, the identity fits, then the save, then `ok`. A new row whose login fails is rolled back; an existing one keeps its status.

## Sync

`wireGoogleSyncers` (`cmd/sync.go`) builds one `calendar.Syncer` and one `gmail.Syncer` per account with the service on, when the global switch is on too.

- An account's failure is written to its own `status`/`error` only. A missing or unreadable sign-in flips only an `ok` row to `error`; a store that is not available now (a locked Keychain) leaves the row as it is.
- The client and the refresh token are read together at wiring and kept for the daemon's life. A re-login reaches the daemon at its next wiring; the Desktop restarts it.
- **Calendar:** stale cleanup is scoped by `account_id`, so an account cannot delete another's calendars. `FetchCalendars` reads every page with `showHidden=true`. A calendar hidden in Google starts unselected. `is_selected` is written only on first sight, so the owner's choice always wins.
- **Gmail:** a message that fails to load or store holds the watermark below it, is logged, and the sync still returns nil. One server error never marks the account as broken; the next sync tries again.
- **Inbox:** the detector's `channel_id` is `gmail:<accountID>:<threadID>`. A message counts as the owner's own when its sender is the address of *its* account. The detection cursor is shared by all accounts (INBOX-09 in [inbox-pulse.md](../inventory/inbox-pulse.md)).
- **Memory:** each account is read against its own watermark. The `mail:<message_id>` resolver and the `gmailthread:<thread_id>` alias do not name an account ([memory inventory](../inventory/memory.md)).

## Removal and logout

`google remove` works under the token lock: old one-account files (first account only), token, own client, Gmail data that has no foreign key, then the row with its cascades (`removeGoogleAccount`).

- Anything that cannot be deleted is an error and the row stays; the next run deletes the rest. A busy lock, or a sign-in that cannot be read now, changes nothing, because the grant could not be revoked. A damaged token does not stop the removal.
- The remote revoke runs after the lock is released. Its failure is a warning.
- `gmail logout` and `calendar logout` turn off one service of the first account. Turning off the last one deletes the sign-in before the flags.

## Installs from before several accounts

`ensureLegacyGoogleAccount` (`cmd/google_legacy.go`) moves `google_token.json` / `gmail_token.json` into the first account's sign-in, deletes the files and fills `email`. It is idempotent and keyed on the missing token, not on the row: a migration may have made the row already. Daemon wiring, the login aliases and `google add` call it.

## Which Google app an account uses

`resolveGoogleOAuthConfigForAccount` takes the first of: the account's company bundle, its stored `google_credentials`, the environment, the built-in client.

- **Shared app.** The public build's built-in client asks for the Calendar scopes only (`googleScopesFor`); Gmail needs a company or own project. An existing shared Gmail grant syncs until Google refuses it (`shared_gmail` in `google accounts --json`, and a banner in the app).
- **Company app.** `google add --company <slug>`, the company chain or `company check google` ties the account to a bundle ([company-setup.md](company-setup.md)).
- **A refused client** (`invalid_client`, `unauthorized_client`, `deleted_client`, or a company app that is not the one the grant came from) is `error` with `invalid_client`/`unknown_client`, never `revoked`: `revoked` would schedule a purge. `googleClientCheck` runs before every pass, so that a pass on the old pair cannot write `ok`.

### Own Google project

An own project is an account tied to a `personal` bundle, or an untied one with stored `google_credentials` (`company.IsOwnProject`). `google add --client-id X --client-secret-stdin` signs in first and then stores the client as a `personal` bundle (`company.SavePersonal`), named after the Gmail address, else "My Google project". The same client reuses its bundle; a taken name gets " (2)". A cancelled sign-in stores nothing.

**Which row gets the grant:**

1. `--account N`: row N. Refused when N has another address on record (`other_login`) or another row holds the grant's address (`account_exists`). A row with no address takes any login that no other row holds.
2. Else the row with the grant's address is tied again.
3. Else, when the grant has an address and covers Calendar, a row with Calendar on and no address that is the same login (`googleGrantCalendarRow`). It asks Google for the primary calendar's id through that row's own client and token. It never uses the `calendar_calendars` table: that keeps the first account that synced a calendar, while `is_primary` follows the last one. A row that cannot answer is skipped with a warning, and an own-project row that the policy stops is not asked. A cancelled command ends the lookup before anything is written.
4. Else a new row. A grant without Gmail has no address.

A grant that covers fewer services than the row syncs is refused (`grant_too_narrow`), and so is a row under a purge (`purge_running`).

**`--json`** ends with one line: `ok` (`account_id`, `email`, `slug`, `not_granted`), `rejected`, `network` or `cancelled`. A classified failure exits 0 with nothing stored. One exception: a purge that starts after the row's check refuses the `ok` write, and then the saved bundle and the tie stay, while the sign-in goes.

**Policy `AllowOwnGoogleProject = false`** refuses the add before the secret is read, `--company` of a personal slug, a re-login and a CLI sync. The daemon does not wire the account, and skips one already wired (`Daemon.SetAccountSyncAllowed`). The row and its data stay. An account stopped at daemon start stays stopped until the next start, even if it becomes allowed. When the company list cannot be read, the account is not wired either and its row shows the error; only a sign-in store that is not available now leaves the row as it is (POLICY-03 in [policy.md](../inventory/policy.md)).

`company.OwnProjectWeeklyRelogin` and the Desktop's `OwnGoogleProjectModel.weeklyReloginShipped` must stay equal. Both are false: whether Google ends an unverified project's sign-in every week is not checked yet.

## Desktop

- Connections shows the accounts grouped by company, own project, shared app and others (`CompanyConnectionsPresentation.groups`). `own_project` comes from `google accounts --json`; an unreadable company directory fails the listing instead of reporting a row as not own.
- **Add Google Account** uses the built-in client. On the public build its Gmail toggle is off and disabled, and the Email sheet's **Connect Gmail** opens the Google detail instead.
- **Use my own Google project** (`OwnGoogleProjectPage`, `OwnGoogleProjectModel`) runs the `google add` form above; the secret goes by stdin only. Opened from a row it passes `--account`. Under the policy lock the rows are marked as stopped, without **Re-login**, and the page closes. A shared-app Gmail row that must sign in again offers this page (or **Paste a company code**), because the shared app would refuse the re-login.
- **Waiting sign-in** (`docs/superpowers/specs/2026-11-21-sign-in-cancel-design.md`): `GoogleAccountsViewModel` records where a sign-in waits (`.account(id)` or `.section`), and that place shows `SignInWaitLine` with **Cancel**. One Google sign-in runs at a time. Cancel ends the CLI silently and never restarts the daemon. A run that had already exited 0 ends normally. A cancelled run's late exit never resets a newer attempt (`authProcess === process`).

## Account labels, all sources

The app never asks for a label when connecting. `internal/db/account_labels.go` is the one rule; `--label` stays for scripts.

| Source | Label |
|---|---|
| Slack | team name, else team domain |
| Jira | host without `.atlassian.net`, else site name |
| Google, Outlook, IMAP | mail domain; the whole address on a public mail domain; the server host when the login is no address |
| CalDAV | server host, else the username |
| ICS | the feed's `X-WR-CALNAME`, else its host. The feed URL is secret and never goes into a label. |

- Two accounts of one table with the same label get " 2", " 3" (`UniqueAccountLabel`, case ignored, removed Slack and Jira rows not counted).
- It is filled right after the identity is saved, in its own transaction; a failure is logged and never undoes the connect. It is written only while `label = ''`, so a later team rename keeps the old label. `FillEmptyAccountLabels` fills older accounts at daemon start.
- **Rename:** `watchtower <slack|jira|google|imap|outlook|caldav> rename <id> <name>` (`db.RenameAccount`). An empty name and a removed account are refused. The Desktop's **Rename…** passes `-- <id> <name>`, so that a leading "-" is not read as a flag. No daemon restart is needed.

## Limits

No removal of duplicate events across accounts, no two sign-ins at once, no sync schedule per account.
