# Slack Multi-Account

Watchtower syncs several Slack workspaces side by side. Each connected workspace is one row of `slack_accounts` with its own sign-in, sync cursor, status and owner identity. Every Slack id in the database carries its account's number.

Related notes:

- [slack-full.md](slack-full.md) (how an account is connected, workspace apps, token refresh, the retired shared app)
- [slack-live.md](slack-live.md) (the Claude/ChatGPT connector)
- [slack-adaptive-sync.md](slack-adaptive-sync.md) (pace and **Stop syncing**)
- [slack-multi-account-backfill.md](slack-multi-account-backfill.md) (`slack backfill`)
- [source-deletions.md](source-deletions.md), [revoke-purge.md](revoke-purge.md)

Contracts: [docs/inventory/slack-accounts.md](../inventory/slack-accounts.md), and INBOX-09 in [docs/inventory/inbox-pulse.md](../inventory/inbox-pulse.md). [Spec](../superpowers/specs/2026-07-31-slack-multi-account-design.md).

Not built on purpose: merging the same message or channel across accounts, sign-ins at the same time, a schedule per account.

## Data

- `slack_accounts`: `team_id`, `team_name`, `team_domain`, `label`, `current_user_id` (namespaced), `status`, `error`, `enabled`, `search_last_date` (the search cursor), `deletion_sweep_day`, `client_id`, `app_id`, `emoji_scope_missing`, `company_slug`.
- `workspace.id/name/domain` is a frozen snapshot of account #1. Nothing in production writes it any more.
- **Namespaced ids.** A Slack id in the database is `"<accountID>:<rawSlackID>"`: `channels.id`, `users.id`, `messages.channel_id`, `messages.user_id` and every table that copies them (digests, tracks, situations, feedback, channel settings, Jira links, memory provenance). Queries treat the whole string as an opaque key. Only a live Slack call and a renderer need the account. `slack.Namespace` and `slack.SplitAccountID` (`internal/slack/namespace.go`) are the only pack and unpack points.
- **Sign-ins** are `slack_token` records sealed in `account_secrets` (`internal/slack/token_store.go`, [db-encryption.md](db-encryption.md)). Every writer of a token holds the per-account token lock (`TestSlackTokenWriters_AllLocked`).

### Where ids stay bare

- `messages.text`: Slack's own markup (`<@U123>`) is source data. Compare against it with `slack.MentionPatterns` or `slack.MentionTag`.
- Text that a model wrote, for example `digest_topics.situations` and `key_messages`: models return raw ids although the prompt shows namespaced ones. Compare a stored id with model text in **both** forms.
- Markdown files of the memory vault that were written before the ids got a namespace. An entity alias kept in the bare form there misses the namespaced refs of `TrackSubjectRefs` (`internal/db/memory.go`), so the belief loses that subject.

## Sync

- `wireSlackSyncers` (`cmd/sync.go`) builds one `sync.Orchestrator` per enabled account. The orchestrator adds the namespace at each database write and strips it only for live Slack calls.
- A failed sign-in records only its own `status` and `error` (`SetSlackAccountAuthState`) and never blocks another account. No account at all is a clean no-op.
- Search starts from `search_last_date` with a 2-day overlap. A gap over 30 days is clamped by `searchWindow` and recorded by `recordSearchGap`.

### An account keeps its home team

Without this rule a sign-in to another team would overwrite the token, every search would find nothing and still move the cursor to today.

- **The home team** is `db.SlackAccountHomeTeam` (`internal/db/slack_home_team.go`): for account #1 the frozen `workspace` row when there is one, else the row's own `team_id`, which a sign-in cannot move. An empty home team accepts any team.
- **Sign-in:** `checkSlackLoginTeam` refuses another team before any write. It also refuses `slack add` of a team that another account holds.
- **A row that comes home:** `rewindMovedSlackAccount` first moves `search_last_date` back to the day of the newest stored message, when that day is earlier, before the row and the token are written. With no stored message, or with the newest one on the cursor's own day, it leaves the cursor and prints a warning to run `slack backfill`. If the move fails, the sign-in fails and the next one tries again.
- **Sync** refuses before any write when the row's team, the token's team (`Orchestrator.SetTokenTeam`) or `team.info` is not the home team. The error is `sync.TeamMismatchError`: its `Error()` holds ids only, for the log (FILES-01), and its `OwnerMessage()` goes to the row with `status = 'error'`. The history backfill of that account pauses, and `BackfillSearch` refuses as well.
- **The inbox watermark is not frozen** by such an account, as with a revoked one (INBOX-09): it fails every cycle until a Re-login, and that would stop detection for everybody else. The price: messages it syncs after the Re-login lie behind the watermark and are not detected. `watchtower inbox backfill-mentions` recovers the mentions.
- **Limits:** an account other than #1 whose row already names a wrong team keeps that team as home. Remove it and add the real one. An account #1 that was moved on purpose stays in `error`, because the `workspace` row wins. Messages of a wrong team already stored under the namespace stay, and their dates stop the rewind.

## Inbox and identity

- The four detectors (`FindPendingMentions`, `FindPendingDMs`, `FindThreadRepliesToUser`, `FindReactionRequests` in `internal/db/inbox.go`) take an account id and filter on its prefix. `detectSlackAccounts` (`internal/inbox/pipeline.go`) runs them for each enabled account with that account's own user id, and joins the errors.
- `autoResolveSlack` resolves an item when the owner replied. It reads the account from the item's `channel_id` and includes disabled accounts, whose items must stay resolvable.
- **Gap:** items of trigger type `reaction` never resolve by themselves. The switch lists `reaction_request`, a type no detector writes.
- Who the owner is across all sources: [owner-identity.md](owner-identity.md).

## Links

- On the Desktop every `slack://` link goes through `SlackLinkResolver`: the account's `team_id`, or `workspace.id` for a bare id, an unknown account or an empty team. `SlackDeepLink` strips the namespace for web links.
- Dual path: `internal/ai/slack_link.go` has the same fallback order and `internal/slack/permalink.go` the same link shapes.
- Links that the model writes itself: the main chat's prompt lists the team of every account (`blocks.LinkingRules`), so the model maps an `N:` id to its team. **Gap:** `watchtower ask` and the REPL (`internal/ai/prompt.go`), `TargetChatViewModel` and `TrackChatSurface` still put a single team id in the prompt.

## CLI

| Verb | What it does |
|---|---|
| `slack add [--label] [--no-open] [--app-return]` | signs in and adds a row. A removed or purged row of the same team and Slack user comes back with its id and data, and loses its company tie, because the build's app is not the company's |
| `slack login --account N` | Re-login of one account |
| `slack accounts [--json]` | the list. `--json` adds `builtin_app` and, per account, `client_id`, `shared_app`, `relogin` |
| `slack enable N`, `slack disable N` | a disabled account skips sync; its data stays searchable |
| `slack remove N` | revokes the token at Slack (`auth.revoke`, best effort, a failure only warns), deletes the sign-in, sets `status='removed'` and `enabled=0` |
| `slack backfill` | fetches days again, see [slack-multi-account-backfill.md](slack-multi-account-backfill.md) |

- `slack remove` keeps the row and cascades nothing (SLACK-01), unlike `google remove`: the row still names the workspace of old links. The data goes 72 hours after the next purge pass ([revoke-purge.md](revoke-purge.md)).
- `auth login` and `auth logout` are thin wrappers over account #1. Labels follow the rule in [google-multi-account.md](google-multi-account.md).

## The workspace directory

`active_workspace` names an isolated Watchtower profile, not a Slack workspace.

- `watchtower workspace init [--name default] [--json]` (`cmd/workspace.go`) creates the directory and the database without any Slack sign-in. Running it again keeps the existing one. With no active workspace and several databases on disk it refuses and names them, and creates nothing.
- **People cards** exist only for each account's owner and the people that owner interacted with directly in the window (`db.PeopleCardCandidates`, `InteractionPartners`).
- **A new install has no `workspaces.<name>` block in `config.yaml`.** Nothing on the sync path may require one: `validateSyncConfig` checks a legacy token only when it is there.
- **Empty `active_workspace`:** `config.Load` (`resolveActiveWorkspace`) takes the only directory that holds a database, before it binds `WATCHTOWER_SLACK_TOKEN`, and writes no repair. With several candidates it stays empty, because a guess could aim the daemon at another database than the one on screen.
- **Dual path:** Go's `workspaceDirsWithDatabase` and Swift's `Constants.singleWorkspaceWithDatabase` / `workspacesWithDatabase` apply the same rule, pinned on both sides. `DatabaseManager.resolveDBPath` opens an explicit workspace only, never another one's database. Several candidates show `AmbiguousWorkspaceView`.
- The CLI owns `active_workspace`. `ConfigService.save()` never writes the key.
- **`slackLoginWorkspace`** (`cmd/auth.go`): the first Slack login uses the existing workspace when it has no Slack account, or when account #1 is that team. Another team is refused with a pointer to `slack add`, so that two teams never mix under `1:`. With `--workspace`, a removed account #1 or an unmigrated legacy token, the login names a workspace after the team.
- **Legacy token:** `ensureLegacySlackAccount` (`cmd/slack_legacy.go`) moves a `slack_token` from `config.yaml` to account #1 and blanks it. It runs from the daemon's sync wiring, `slack add` and the `auth` verbs, and may run any number of times. Removing account #1 clears the config token too; if that fails, the account stays.
- Tests that expect "config required" need an isolated `HOME`, or the resolver finds the developer's own workspace. `cmd` sets one in `TestMain`, `internal/config` uses `t.Setenv`.

## The Slack app: manifest, scopes, rate limits

- **Manifest:** `internal/slackmanifest/slack-app-manifest.json` is the only copy (`TestSlackManifest_NoRootCopy`) and is embedded. It asks for 17 user scopes and no bot user. `auth.UserScopes` is read from it (`TestSlackManifest_ScopesAreTheRequestedOnes`).
- `slackmanifest.Description(connectBlock)` builds the long description and fails over Slack's 4,000 characters. `Manifest(connectBlock)` returns the filled JSON. The committed file carries `Description("")`, so an admin can paste it as it is.
- **`auth.LoginScopes`** (used by `slack login` and `slack add`) leaves out `emoji:read`: older apps do not declare it and Slack refuses an undeclared scope (`TestLoginScopes_OmitEmojiRead`).
- **Emoji sync without the scope:** a recorded grant (`Token.Scope`) decides alone. A token without a recorded grant is tried until its first `missing_scope`, which sets `emoji_scope_missing`; then it is skipped across restarts. `syncEmoji` is the flag's only writer and nobody clears it, because a Re-login records the grant (`TestSyncEmoji_MissingScopeSkipsUntilLogin`).
- **Client id:** `DefaultClientID` in `internal/auth` is set at build time from `WATCHTOWER_OAUTH_CLIENT_ID`; the same variable overrides it at run time. `scripts/build-app.sh` refuses a public release that sets it. The repository holds no company's app id and must not.
- **Retired shared app:** an account is on it when its `client_id` equals `auth.RetiredSharedClientID`. Go decides, the Desktop reads the flag. Connecting the same team through a workspace app re-binds the same row ([slack-full.md](slack-full.md)).
- **Rate limits:** a commercially distributed app outside the Marketplace gets Tier 1 on `conversations.history` and `conversations.replies`: 1 request a minute, at most 15 objects ([changelog](https://docs.slack.dev/changelog/2025/05/29/rate-limit-changes-for-non-marketplace-apps)). An internal app, created in the workspace and not distributed, keeps Tier 3. **Set up for my company** creates such an app.

## Desktop

- `SlackAccountsViewModel` and `SlackAccountQueries` drive the list in Connections → Slack.
- **One callback page:** every loopback sign-in (Slack, Jira, Google, Outlook, MCP connections) serves the page of `internal/oauthpage`. It never promises that the tab closes, because browsers refuse that for a tab no script opened. With `--app-return` the CLI brings the app back through `watchtower-auth://connected` when the flow returns, also after a failure, but not after a timeout or a cancel (`oauthpage.ReturnAfterLogin`).
- **Cancel of a waiting sign-in** is on the account row (`signInWait(forAccount:)`, `cancelConnect(accountID:)`) and on an agent card (`AppState.cardSlackSignInWait`, `cancelCardSlackSignIn`, outcome `SlackReconnectOutcome.cancelled`). It is silent and re-reads the accounts. A run whose CLI already exited 0 keeps its normal end. [Spec](../superpowers/specs/2026-11-21-sign-in-cancel-design.md).
- **FileVault line:** Connections → Slack and the Privacy settings warn when FileVault is off (`FileVaultStatus` reads `fdesetup status`). Only a definite "off" shows it.
