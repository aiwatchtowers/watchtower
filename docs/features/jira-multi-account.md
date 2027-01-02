# Jira Multi-Account

Watchtower can connect several Atlassian sites. Each site is one row of `jira_accounts`, with its own sign-in, status, sync state and memory watermark. A site signs in with OAuth (through a company's Atlassian app or a development build's own) or with the person's own Atlassian API token. The design is in [2026-08-02-jira-multi-account-design.md](../superpowers/specs/2026-08-02-jira-multi-account-design.md); how a person connects Jira is in the [guide](../guide/README.md).

## Accounts and keys

- `jira_accounts` holds `cloud_id`, `site_url`, `site_name`, `label`, `status`, `error`, `enabled`, `auth_kind` (`oauth` or `api_token`), `company_slug`, `last_pdr_at` and the memory watermark `memory_jira_last_extracted_ts`.
- **Site-scoped tables use a composite key, not a prefixed id.** Issue keys such as `PROJ-123` are visible to users and live in regexes, prompts, `targets.source_id`, memory `jira:` references and MCP arguments. A prefix would break all of them.
- Scoped by `account_id` (foreign key, `ON DELETE CASCADE`): boards, sprints, issues, issue links, comments, the changelog, custom fields, the board field map, releases and `jira_sync_state`. Two sites with the same project key therefore keep separate sync watermarks.
- **Not scoped, on purpose:** `jira_user_map` (Atlassian account ids are unique everywhere) and `jira_slack_links` (a key found in text does not say its site).
- **A bare key is ambiguous.** Readers that take only a key return the row of an arbitrary site when two sites share the key. Writers and board or sprint readers take an account id.
- `owner_account_id`, `owner_email` and `owner_display_name` come from `GET /rest/api/3/myself` (`jira.Client.GetMyself`) and feed the Jira step of [owner-identity.md](owner-identity.md). `recordJiraOwner` fills them at connect and never fails the connect; `maybeRecordJiraOwner` fills them once per daemon start when they are missing.
- Labels are set automatically at connect and renamed in Settings: see [google-multi-account.md](google-multi-account.md).

## Sign-in storage and the old single-site install

- The sign-in is `jira_token`, sealed in `account_secrets` (`jira.NewTokenStore(dir, accountID)`). `Load` returns an error when nothing is stored; callers that only want to know use `Exists`.
- `ensureLegacyJiraAccount` (`cmd/jira_legacy.go`) turns an install from before accounts into account 1: it copies the site from `config.yaml`, moves `jira_token.json` into the store and deletes the file. The daemon wiring, `jira add`, `login`, `logout`, `status` and `sync` call it.
- **Its guard is the file, not the row.** A migration seeds row 1 only when synced data exists, so a token-only install has no row and a synced one has a row without a `cloud_id`. The file covers both, and the step can be repeated safely.
- Removing the first account also deletes `jira_token.json`. Otherwise the old sign-in would come back.
- After that the `jira.cloud_id` and `jira.site_url` config keys are frozen. Only the legacy import and the Desktop's fallback (below) read them.

## Sync and account status

`wireJiraSyncers` (`cmd/sync.go`) builds one `jira.Syncer` per enabled account, each with its own board analyzer and field discovery. `phaseJiraSync` (`internal/daemon`) runs them in turn. `jira.enabled` is the switch for the whole phase. One broken account never blocks the others: `SyncJiraTargetStatuses` runs as soon as one account's pass was clean.

Who writes `status`:

| Writer | Value | When |
|---|---|---|
| A successful connect or Re-login | `ok` | It just proved access |
| The daemon wiring (`buildAtlassianClients`) | `error` | No token or site, no usable OAuth client, or a damaged API token; only over `ok` |
| `phaseJiraSync` | `revoked` | Only for `jira.ErrAuthRevoked` |
| `recordJiraClientRejected` | `error` | `jira.ErrClientRejected`: Atlassian refused the app, not the person |
| The API-token client, at the 401 | `error`, code `api_token_dead` | `jira.ErrAPITokenDead`, whichever consumer hit it |
| `jira remove`, a purge | `removed`, `purged` | See below and [revoke-purge.md](revoke-purge.md) |

- **A clean sync never writes `ok`.** `Syncer.Sync` swallows ordinary failures of single projects and returns nil, so nil does not prove a healthy account. Writing `ok` would hide the Re-login button of a half-broken site. Google's Gmail and Calendar syncers do write `ok`, because their sync fails outright on an access problem.
- **Every other sync error goes only to the log.** Nothing but a re-login could clear it from the row. A cancelled context (shutdown, sleep) is not recorded either, and the pass is tried again in the next cycle.
- `jira.ErrAuthRevoked` (`internal/jira/auth_revoked.go`) means `invalid_grant` at the token endpoint, a 403 `unauthorized_client` that names the refresh token, or a 401 that survives a successful refresh. It stops that account's pass.
- A pass that reached Atlassian stamps `access_ok_at`, except after a revoked grant or a dead API token.
- **A damaged sign-in:** an API-token account becomes `error` when the daemon starts and is not synced. An OAuth account is not marked; each sync logs that the sign-in cannot be read, until `jira login --account N`.
- Comments and issues deleted in Jira: [source-deletions.md](source-deletions.md).

## CLI

- `jira add` connects a new site. `jira login [--account N]` signs in again and prefers the account's current site. `jira accounts`, `enable`, `disable` and `remove` manage the rows.
- **`jira remove` keeps the synced data.** It deletes the sign-in and the account's OAuth client record and sets `status='removed'`, all under the account's token lock. If something cannot be deleted, the account stays. `jira logout` removes the first account in the same way.
- Commands for one account (`boards`, `sync`, `fields`, board analyze and override) take `--account`. Without it they use the single enabled account.
- `enable`, `disable` and `--account` refuse a removed row: its token is gone, so connect the site again with `jira add`.
- On a re-login, `selectJiraSite` fails when the grant does not contain the account's stored `cloud_id`. It never points the row at another site.
- A login is refused while the account's purge runs.

## Choosing the site

- The Desktop sheet runs `jira add --app-return --app-site-picker` with stdin held open. When the grant covers several sites, `pickJiraSiteForApp` prints one line, `[jira-sites] {"sites":[{"url","name"}]}`, and reads the chosen URL from one stdin line. In a terminal there is a numbered prompt, or `--site`.
- **Dual path:** the marker is `jiraSitesMarker` in Go and `JiraSitePrompt` in `WatchtowerCore`.
- An empty answer, closed stdin, a read error, a URL outside the grant, or 5 minutes without an answer (`jiraSitePickTimeout`) fails the connect. It never picks a site silently.
- `jira add` chooses the site (`chooseJiraSite`) **before** it creates the row, so a failed choice leaves no row and no token. `jira login` rolls back a row it created (`rollbackNewJiraAccount`).

### Cancel in the Desktop

- **Cancel** on the site list closes stdin (`declineSiteChoice`) and is not reported as an error. The sheet hides **Close** while it connects.
- A sheet that goes away while connecting (`abandonConnect`) declines an open list and ends the flow. After **Continue** it does not: the answered connect finishes and applies the restart policy itself.
- A cancelled flow never writes the view model's state again, so a reopened sheet starts clean. If its CLI had already succeeded (`AuthFlowEnd.cancelledAfterConnecting`), the list is refreshed and the restart policy applied.
- A row's **Re-login** has the same Cancel (`signInAccountID`, `cancelConnect`). It re-reads the accounts and never restarts the daemon, and its late exit never resets a newer run. Rules for all sources: [2026-11-21-sign-in-cancel-design.md](../superpowers/specs/2026-11-21-sign-in-cancel-design.md).

## API-token accounts

`jira add --api-token-stdin --email E --site S` connects a site with an Atlassian API token; `jira login --account N --api-token-stdin` replaces the token. Design: [2026-11-17-company-setup-design.md](../superpowers/specs/2026-11-17-company-setup-design.md), section 4b.

- **The token comes on stdin only.** `jira add` and `jira login` refuse positional arguments without printing them (`noArgsQuiet`). The token is never logged and never part of an error.
- **Checks before anything is stored:** `jira.ValidateAPITokenSite` accepts only an https `<name>.atlassian.net` origin, because a custom domain could name any site and would receive the credential. `jira.TenantInfo` reads the `cloudId`; on a re-login it must be the account's own, or the token is not sent. `jira.ProbeAPIToken` then tries the site (classic token) and the gateway (scoped token) and records which one answered.
- `jira.APITokenBaseURL` is the only place that picks the base URL for a token kind. That choice has not been confirmed against every kind of real token.
- The client sends Basic auth, reads the stored token at every request (so a new token works at once in a running daemon) and never refreshes.
- **A 401 is `jira.ErrAPITokenDead`**, unless the answer names a scope or the stored token changed during the request. The status is never `revoked`, so no 72-hour purge starts; only the 30-day lease applies. A missing scope found while connecting is `*jira.ScopeError`, which names the scope.
- **Policy `AllowAtlassianAPIToken=false`** (POLICY-03) refuses the connect, every request (`jira.ErrAPITokenForbidden`) and the daemon wiring. The purge then holds the lease, so the row and the data stay.
- **Closed people:** a token account cannot use Atlassian's report endpoint, so `atlassianpdr.LookupReporter` asks `user/bulk`. Only an explicit `"active": false` on an anonymised "Former user" profile counts as closed. A 403, an error, a missing id or a deactivated person with a name erases nothing.

## OAuth clients

- `resolveJiraOAuthConfigForAccount` looks in this order: the company bundle, the account's stored client, the environment, the baked client. `jira add --company <slug>` uses `resolveJiraOAuthConfigForCompany` before the row exists. There is no resolver without an account or a company; do not add one.
- A refused client gives `jira.ClientRejectedCode`: `invalid_client` for a company account, `unknown_client` for any other. Never `revoked`.
- **Public releases carry no Atlassian client** (`scripts/build-app.sh` refuses to build one with it). Accounts that used the shared app need a Re-login; `jira accounts --json` marks them `shared_atlassian`.
- Company logins also ask for `report:personal-data` and try again without it when the app refuses. The rest is in [company-setup.md](company-setup.md).

### A development build with your own Atlassian app

- Create an OAuth 2.0 (3LO) app with the callback `http://localhost:18511/callback` and the scopes of `OAuthScopes` in `internal/jira/scopes.go`. Add `ConfluenceWriteScopes` only for page editing.
- Put `WATCHTOWER_JIRA_CLIENT_ID` and `WATCHTOWER_JIRA_CLIENT_SECRET` into the development build profile. Until sharing is on under Distribution, only the app's owner can sign in.
- The sign-in listens on 127.0.0.1 at port 18511, then 18512 to 18520, then a random port (`listenLocal`). Atlassian accepts only the callback that the app names, so a busy 18511 shows up as a callback mismatch.

## Writes to Jira: no second copy

- `create_jira_issue` and `add_jira_comment` pin a UUID `effect_key` when they are proposed and send it as the `watchtower.effect` property (`internal/jira/effect.go`). A Retry, and the hub's settle of a stranded row, find the landed write by that property ([always-on-hub-effects.md](always-on-hub-effects.md#settling-a-stranded-effect)).
- `transition_jira_issue` pins the destination status id, the transition id and the issue's current status id. The values are always overwritten at propose time. Execute sends only that transition, and only while it still leads to the pinned status; otherwise it asks for a new proposal.
- A Retry that may follow a landed attempt reads the issue first and reports `reused` when it is already there. If the issue already had that status when proposed, neither the settle nor the Retry can tell whether the write landed.

## Memory

`runJiraIngest` reads each enabled account from its own watermark. `jira:<KEY>` references and `jiraissue:<KEY>` aliases carry no account, so two sites that share a key share one vault node, and each run rewrites it with the other site's issue. See `docs/inventory/memory.md`.

## Desktop

- Settings → Jira uses `JiraAccountQueries` and `JiraAccountsViewModel`. `JiraAccountQueries.fetchAll` leaves out removed accounts.
- `JiraQueries.isConnected` is true while a row is neither `removed` nor `purged`. The Desktop never looks at tokens.
- `JiraConfigHelper.readSiteURL()` builds browse links from the **first enabled account**, with `config.yaml` as the fallback. An issue of a second site gets a wrong link; links per issue are not built.
- Board actions are scoped end to end: `JiraQueries.fetchBoard(_:accountID:id:)`, `--account` on every CLI call, and one `jira boards --account <id>` per enabled account on refresh.

## Limits

No choice between two sites that share an issue key, no browse link per issue, no sync schedule per account. One OAuth sign-in at a time, because Atlassian accepts only the callback on port 18511.
