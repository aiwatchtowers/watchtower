# Linear connector

Watchtower copies the issues of the Linear teams the owner selects into the database, next to Jira's, and the assistant can change them after an Approve. This note covers the connector: sign-in, sync, tables, tools, CLI and limits. What reads the data is in [linear-consumers.md](linear-consumers.md).

Specs: [integration](../superpowers/specs/2026-10-15-linear-integration-design.md), [tools](../superpowers/specs/2026-10-18-linear-automation-tools-design.md). Contracts: LINEAR-01..04 in [`docs/inventory/linear.md`](../inventory/linear.md), OWNER-01 in [`owner-identity.md`](../inventory/owner-identity.md). User guide: [Linear](../guide/features/linear.md).

The path of the data: `internal/linear/` → `linear_*` tables → `tracker_*` views over Jira and Linear → consumers. Connectors write the normalized columns (`status_category`, `state_changed_at`), so the views stay plain projections. Consumers read the views where one exists.

## Sign-in

### OAuth

- Authorization-code flow with PKCE, no client secret. The client id comes from `WATCHTOWER_LINEAR_CLIENT_ID`, else `linear.DefaultLinearClientID` (build-time `-X`, Makefile `LINEAR_ID`). With neither, `add` and `login` fail before a browser opens. A release build needs `LINEAR_ID` or `WATCHTOWER_LINEAR_CLIENT_ID` in its environment.
- The loopback listener tries the fixed ports 18531 to 18535. The Linear OAuth app must register `http://localhost:18531/callback` to `http://localhost:18535/callback`.
- Tokens rotate: every refresh returns a new refresh token. It is saved before use, and only one goroutine or process refreshes at a time (LINEAR-02). Token and revoke calls time out after 30 s.
- The token is the account's `linear_token` sign-in, sealed in `account_secrets` ([db-encryption.md](db-encryption.md)).

### API key

- `watchtower linear add --api-key` and `login --api-key` read the key from stdin; an empty key is refused.
- The stored token carries `token_type: "api_key"`. The client sends it as a bare `Authorization` value (no `Bearer`) and never refreshes it, so it takes no refresh lock. A 401 is `ErrAuthRevoked`: the account goes `revoked` (LINEAR-03).
- `remove` deletes the stored key and disables the account but revokes nothing at Linear: the owner revokes the key in Linear's settings.
- `linear accounts` shows `auth`: `oauth`, `api_key`, empty with no stored token, or `error` for an unreadable one.

### Company client

`linear_accounts.company_slug` ties a workspace to a company bundle ([company-setup.md](company-setup.md)). `linear add --company <slug>` signs in with the bundle's client id (`resolveLinearOAuthConfigForCompany`). The client is recorded per account as the `linear_client` sign-in (`internal/oauthclient`), and a refresh resolves it per account: bundle, then stored client, then environment, then the built-in id.

- A refresh that Linear refuses for the client itself is `oauthclient.ErrClientRejected`. The account gets status `error` with `invalid_client` (tied to a company) or `unknown_client` (not tied), never `revoked` (LINEAR-03).
- The Desktop groups workspaces by company, then **API keys** (`AccountGroup.Kind.apiKeys`: a key signs in through no app, whatever slug its row carries), then **Watchtower's Linear app**.

### Terms and admin need

From Linear's public documents; a sign-in as a member who is not an admin was not tried.

- **Our shared app may stay.** There is no separate developer or distributor agreement, and nothing on data reporting, local storage, deletion on revoke, AI processing or app review. The [OAuth page](https://linear.app/developers/oauth-2-0-authentication) asks only for technical duties: check `state`, refresh early, handle auth failures. The [terms](https://linear.app/terms) (§2.3) let Linear limit, suspend or end API access at any time.
- **Rate limit** of an OAuth app: 5,000 requests and 2,000,000 complexity points an hour per user, then 429 with `Retry-After` ([rate limiting](https://linear.app/developers/rate-limiting)).
- **Admin.** Creating an OAuth app takes an admin of the workspace that creates it, so a company's own client needs one and our shared app does not. A paid workspace can turn on [third-party app approvals](https://linear.app/docs/third-party-application-approvals): a member's sign-in then waits for an admin (`CompanyVendorGuide.adminNeeds`). Whether apps authorised before that switch keep working is not documented.

## Sync

`phaseLinearSync` runs every `linear.sync_interval_mins` (default 15) when `linear.enabled`, one syncer per account, with errors isolated per account. `ErrAuthRevoked` marks the account `revoked` (LINEAR-03). `wireLinearSyncers` builds the syncers once at daemon start, so an added, disabled or removed account is picked up at the daemon's next start.

- **Watermark:** one per team in `linear_sync_state`. Issues and comments are queried with `updatedAt gte since` (LINEAR-01). It is the largest issue `updatedAt` only; a quiet successful pass records the `since` it queried with.
- **First pass:** every open issue plus the issues updated within `linear.backfill_days` (default 90).
- **Pages:** issues 25 (with nested labels 20, relations 20, history 50), comments 50, teams 50, users 100, cycles and projects 50. The client waits when fewer than 5 requests or 20000 complexity points remain, and refuses a wait over 10 minutes (`ErrRateLimited`).
- **`state_changed_at`** means the same as Jira's `status_category_changed_at`: the newest history entry that moved the issue to another status category. In Progress → In Review does not count (both are `started`). Without such an entry it is the current category's timestamp (`startedAt`, `completedAt` or `canceledAt`).
- **Issues moved to an unselected team** are found by id for the whole account in each pass: an id-only query over issues changed outside the selected teams since `linear_accounts.moved_watermark`, then a full refetch (issues and comments) of the ids already stored. The watermark moves only after a successful reconcile. Issues of unselected teams that were never stored are not fetched; issues of a team the owner deselects keep refreshing for the same reason.
- **Archived or trashed issues** are stored with `is_deleted = 1`. Issues are keyed by UUID; keys move (LINEAR-04).
- **Users** are fetched in each pass and mapped to Slack by email only (`db.ResolveLinearUsersByEmail`; manual mappings are untouched). Slack ids are filled in on the issues' assignee and creator (`db.BackfillLinearSlackIDs`); comments keep their Linear author id. Comment mentions come from the body's `suggestion_userMentions` nodes (`attrs.id`).

### States and labels for the write tools

`linear_workflow_states` and `linear_labels` mirror each selected team's workflow states and labels. Every pass refreshes them per selected team; the first team that syncs also fetches the workspace labels, once per pass. A failure fails that team and leaves its watermark unmoved (`TestLinear01_StatesLabelsFailureHoldsWatermark`).

`Syncer.RefreshIssue` refetches one issue and its comments by id, stamps the Slack ids and moves no cursor. The write tools call it after a successful write; its failure is not fatal. Tests: `TestSyncer_MirrorsStatesAndLabelsForSelectedTeams`, `TestSyncer_WorkspaceLabelsOncePerPass`, `TestSyncer_RefreshIssueNoWatermark`, `TestSyncer_RefreshIssueStampsSlackIDs`.

## Tables and views

- **Tables:** `linear_accounts`, `linear_teams` (the selection), `linear_sync_state`, `linear_issues`, `linear_comments`, `linear_issue_history` (state and assignee changes), `linear_cycles`, `linear_projects`, `linear_relations`, `linear_user_map`, `linear_workflow_states`, `linear_labels`.
- **`tracker_issues`:** one row per issue of either tracker, with the normalized status, people, priority, dates and container. `internal/db/schema.sql` has the exact columns. `TestTrackerIssues_OwnerOpenQueryUsesIndexes` pins the shape of the owner's open-issues query.
- **`tracker_comments`, `tracker_history`:** the Linear branch shows the issue's current key, so comments and history follow a team move.
- **`tracker_iterations`** (sprints and cycles with a derived state), **`tracker_people`**, **`tracker_accounts`** (enabled, not removed accounts only).

## Tools

**Reads** (`internal/tools/linear_read.go`, from the database): `list_linear_teams` (with states and labels), `list_linear_issues` (team, state, state_type, assignee `me`, email or id, created_after, limit; newest first; no account gives an empty list), `get_linear_issue` (with comments; an earlier key resolves), `get_linear_status_history` (at most 20 keys), `list_linear_cycles` (automation surface only, like `list_jira_sprints`).

**Writes** (`internal/tools/linear_write.go`) are `External`: propose, approve, apply (AGENT-03). Surfaces are main, target and automation; `create_linear_issue` also serves reactions.

- `create_linear_issue`: team, title, description, labels, priority, assignee, state.
- `add_linear_comment`, `transition_linear_issue` (state or state_type), `assign_linear_issue` (`me`, email, display name or `none`).
- `update_linear_issue`: title, priority, `labels_add` and `labels_remove`, due_date, whole-number estimate.

Rules of the writes:

- Normalize pins the account, issue, team, state, assignee and label ids at propose time. It resolves from the mirror first and does one live refetch on a miss. An unknown label is refused, never created.
- `create_linear_issue` pins a client UUID (`issue_uuid`) and `add_linear_comment` one (`comment_uuid`, sent as the comment's `id`). A Retry, and the always-on hub when it settles a stranded row, looks the issue or comment up instead of making a second one.
- An auth error at apply marks the account `revoked`.

**Automations** use the capability `linear:read|write@<TEAM>|*` (AUTO-01). Issue tools are scoped by the issue's current team; a list call without `team` is the absent scope. The Desktop has the chat catalog entries, the summary lines of approval cards and the automation card's "Linear" source.

## CLI

`watchtower linear add [--label] [--api-key] [--company] | login | accounts [--json] | enable|disable|remove <id> | teams [--json] | teams select|deselect <TEAM-KEY>... | sync | status`. `--account` picks a workspace; the OAuth commands also take `--no-open` and `--app-return`.

- `add` revives a removed account of the same org, refuses one that is not removed, and cleans up on any failure. `login` refuses a different workspace.
- Both identify the new token's workspace with an in-memory request (`linear.FetchViewerWithToken`: nothing stored, no refresh); `login` saves the token only after the workspace matches. Both refresh the stored workspace name and URL key.
- `enable`, `disable` and `remove` take the id as an argument; an `--account` that names another id is refused.
- `remove` revokes (best effort) and deletes the token under the account's token lock, so a daemon refresh in flight cannot write it back.
- `sync` prints a line per account and exits non-zero when any account failed, as `jira sync` does.

## Limits

- Permanently deleted Linear issues are not detected, only archived and trashed ones.
- Nested history is capped at 50 per issue per pass (the default order is not confirmed), labels and relations at 20.
- The mention node name `suggestion_userMentions` (`attrs.id`) is not confirmed against live data.
- Slack mapping is by email only.
- The write tools cannot create labels, move an issue between teams, delete issues, set a fractional estimate, or touch cycles, projects or relations. They act through the mirror, so a team that is not selected for sync has no states to choose from.
- An API key is per person and has no scopes: its owner's workspace permissions apply.
- The CLI has no `linear rename`, so the Desktop has none.
