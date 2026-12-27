# Behavior Inventory — Linear connector

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/linear/`,
> `internal/db/linear.go`, `internal/db/linear_accounts.go`,
> `internal/db/linear_users.go`, `internal/db/migrations/00119_linear_tables.sql`,
> `internal/db/migrations/00120_tracker_views.sql`, `cmd/linear.go`, or
> `phaseLinearSync` in `internal/daemon/daemon.go`, read this file first.
> Any proposed change that would break a guard test or remove a contract
> must be raised as a question before touching code.

**Module:** `internal/linear/` (OAuth, GraphQL client, syncer), `internal/db/linear*.go`, migrations 00119 (`linear_*` tables) and 00120 (`tracker_*` views), `cmd/linear.go`, `internal/daemon/daemon.go` (`phaseLinearSync`). Feature note: `docs/features/linear.md`. The Linear rung of OWNER-01 is documented in [owner-identity.md](owner-identity.md); not repeated here.
**Last full audit:** 2026-10-15

## LINEAR-01 — The watermark is honest

**Status:** Enforced

**Observable:** A team's incremental sync position advances only when every page of that team's issues and comments, and its planning (cycles and projects), was fetched and stored. A failed pass is retried from the same point, so no issue or comment is skipped.

**Mechanism:** `linear_sync_state` holds one watermark per `(account, team)`. The syncer queries issues and comments with `updatedAt gte since` (`gte`, not `gt`, so rows sharing the boundary timestamp are re-read, never lost; upserts are idempotent). The watermark is written only after the issue pass, the comment pass and the planning pass (cycles, projects) of the team all returned without error; a page error leaves the stored watermark untouched and records the error (`db` keeps the watermark when an error is stored). The new watermark is the maximum **issue** `updatedAt` seen; comments are queried with the same `since` but never raise it. A team pass that succeeds and sees nothing records the `since` it queried with as the watermark (so a quiet team does not re-scan the whole backfill window each cycle, and the value is never invented from the clock).

**Why locked:** Advancing the watermark past a failed page silently drops issues forever (the next pass starts after them); letting comment timestamps or the wall clock move it can skip issues that were updated between the query and the write.

**Test guards:**
- `internal/linear/syncer_test.go`: `TestLinear01_PageErrorHoldsWatermark`, `TestLinear01_CommentFailureHoldsWatermark`, `TestLinear01_PlanningFailureHoldsWatermark`, `TestLinear01_StatesLabelsFailureHoldsWatermark` (#694: a failed workflow-states or labels request fails the team and leaves its watermark unmoved), `TestLinear01_QuietTeamRecordsSinceAsWatermark`, `TestLinear01_CommentsDoNotRaiseWatermark`.
- `internal/db/linear_accounts_test.go`: `TestLinear01_ErrorKeepsWatermark`.

**Locked since:** 2026-10-15

## LINEAR-02 — The rotated token pair is saved before use, single-flight

**Status:** Enforced

**Observable:** After a token refresh the new access and refresh tokens are committed before any request uses them, and concurrent requests that hit an expired token trigger exactly one refresh. The user is never signed out of Linear by a lost or doubled rotation.

**Mechanism:** Linear rotates the refresh token on every refresh, so the old one is dead the moment the server answers. `Client` refreshes under a two-part single-flight guard: `Client.mu` serializes the goroutines of one process, and the per-account file lock (`linear_token_<accountID>.json.lock`, `TokenStore.Lock`) serializes processes (the daemon and a CLI command). Under both, the token is re-read before refreshing: an expired token that another holder already refreshed, or a 401 on an access token that is no longer the stored one, reuses the stored pair instead of spending the refresh token again. Token and revoke requests time out after 30 s, so a stalled endpoint never holds the lock indefinitely. The rotated pair is committed to the account's sign-in row (kind `linear_token` in `account_secrets`) before the retried request is sent; if the response omits a new refresh token the old one is kept. A second 401 after a refresh is `ErrAuthRevoked`; `invalid_grant` on refresh is revoked, a server error is not.

**Why locked:** A refresh that is not persisted before use, or two parallel refreshes that each burn the same refresh token, leave the account with a dead token pair and force a manual re-login.

**API keys (2026-10-18, #694):** a personal API key (`watchtower linear add|login --api-key`, key read from stdin) is stored as a token with `token_type: "api_key"` and sent as a bare `Authorization` value. It never expires, so the client never refreshes it and no refresh lock is taken; the rotation contract above applies to OAuth tokens only. A key that Linear rejects with 401 is `ErrAuthRevoked` (LINEAR-03).

**Test guards:**
- `internal/linear/client_test.go`: `TestLinear02_RefreshSavesRotatedPair`, `TestLinear02_ConcurrentRefreshSingleFlight` (one client, `Client.mu`), `TestLinear02_TwoClientsOneStoreSingleRefresh` (two clients on one saved token — the file lock; both the 401 and the expired-token paths).
- API key (#694): `internal/linear/client_test.go`: `TestLinear02_APIKeyNeverRefreshes`, `TestLinear02_APIKeySendsBareAuthorization`, `TestLinear02_APIKeyTokenRoundTrip`.

**Locked since:** 2026-10-15

## LINEAR-03 — Auth loss marks the account revoked; data is deleted only by an enabled purge

**Status:** Enforced

**Observable:** When Linear rejects the grant, the account shows status `revoked` (Re-login) and keeps all its synced data. Removing a workspace deletes the token and disables the account but keeps every `linear_*` row. When purge on revoked access is enabled (PURGE-01), a revoked account's data is deleted after the 72 h grace unless the owner logs in again or a pass confirms access again, and a removed workspace's rows, kept by the remove, are deleted only by an enabled lease purge 30 days after its last confirmed access. With the purge off, nothing is ever deleted. When Linear refuses the OAuth client itself on a refresh (`invalid_client`, `unauthorized_client`: the company changed its Linear app, or the account signed in through an app this install no longer knows), the account shows status `error` with code `invalid_client` (tied to a company) or `unknown_client` (on none) — **Re-login needed**, never `revoked`, so no revoked purge is scheduled; a row already `revoked` stays revoked — and keeps its data.

**Mechanism:** `phaseLinearSync` persists exactly one failure, `linear.ErrAuthRevoked`, via `SetLinearAccountAuthState(id, "revoked", msg)`; rate-limit and network errors are only logged, a cancelled context is checked first and leaves auth state untouched, and a nil error never writes a blanket "ok" (only a login clears the state). `linear remove` is a soft delete (status `removed`, the sign-in row and an old file deleted under the token lock, data rows kept); `linear add` for a workspace whose org belongs to a **removed** account revives that account (same id, data kept), a non-removed match is refused, any failure after the account row is created cleans that row up, and `linear login` refuses a login into a different workspace than the account's. The auth-state writer also keeps `revoked_at` (set on `revoked`, cleared on `ok`) and `access_ok_at` (migration 00148); after a nil pass error the daemon stamps `access_ok_at` with `MarkAccountAccessOK`, which never touches `status`, so a pass still never writes `status = ok`; an `access_ok_at` newer than `revoked_at` cancels a scheduled revoked purge (PURGE-01). A `purged` account accepts only the `ok` of a login, which re-enables it; `linear add` for a purged workspace is refused as already connected (Re-login is the way back).

**Why locked:** Deleting synced data on auth loss or removal without the owner's opt-in and notice destroys history the owner cannot re-fetch cheaply, and writing "ok" over a revoked state hides the Re-login prompt.

**Test guards:**
- `internal/daemon/linear_sync_test.go`: `TestLinear03_RevokedMarksAccount`, `TestLinear03_CancelledContextLeavesAuthState` (a cancelled context wins over a wrapped `ErrAuthRevoked`).
- `internal/db/linear_accounts_test.go`: `TestLinear03_AccountLifecycleSoftDelete` (also asserts the account's issue and comment rows survive remove).
- API key (#694): a 401 on an api-key account is `ErrAuthRevoked` and marks it `revoked` — `internal/linear/client_test.go` `TestLinear03_APIKey401IsAuthRevoked`. `linear remove` of a key account deletes the saved key and disables the account but revokes nothing at Linear (the owner revokes the key in Linear's settings): `cmd/linear_test.go` `TestLinear03_RemoveAPIKeySkipsRevoke`. `linear accounts` shows `auth` (`oauth`|`api_key`, empty with no saved token, `error` for an unreadable one): `cmd/linear_test.go` `TestLinear03_AccountsJSONAuth`.
- Rejected client (#1887): `internal/linear/client_rejected_test.go` `TestLinearRefresh_InvalidClientIsRejectedNotRevoked` (the refresher returns `oauthclient.ErrClientRejected`, not `ErrAuthRevoked`); `internal/daemon/linear_sync_test.go` `TestLinearRefresh_InvalidClientIsError` (the pass records `error` with the client code, never `revoked`).
- Purge (#601): `internal/daemon/account_purge_test.go`: `TestLinear03_PurgeOffKeepsData` (purge off: a revoked account schedules nothing and keeps its rows), `TestLinear03_PurgeScheduledCancelledByReconnect` (purge on: the revoked account is scheduled, a login before the due time cancels it and nothing is deleted), `TestPurge01_CleanPassAfterRevocationCancels` (linear: a clean pass after the revocation cancels the purge and nothing is deleted).

**Locked since:** 2026-10-15

## LINEAR-04 — Issues are keyed by UUID and keys move

**Status:** Enforced

**Observable:** An issue moved to another team (its `ENG-12` becomes `OPS-40`) stays one row with the new key; its comments and history in `tracker_comments`/`tracker_history` show the new key, with no duplicate under the old key. This holds when the issue moves to a team that is not selected for sync too: the row follows it there and keeps refreshing (amended 2026-10-16, ask #182).

**Mechanism:** `linear_issues` is keyed `(account_id, id)` with the Linear UUID; `key` (`identifier`) is a mutable column. The syncer upserts by UUID `(account_id, id)`, so a team move updates the existing row in place; `previousIdentifiers` is stored as `previous_keys` and is only used by `GetLinearIssueByKey` to find an issue by an old key. `linear_comments.issue_key` is stamped at comment sync, so `tracker_comments` derives the current key from `linear_issues` by `issue_id` (falling back to the stamped key), and `tracker_history` does the same. An issue moved out of every selected team matches no team filter, so each pass (once a selected team has a watermark) lists the issues changed outside the selected teams since the account's `moved_watermark` (`id` only; the cursor advances to the oldest selected team watermark only after a successful reconcile, so a failed one is retried from the same point), keeps the ids the account already stores (`KnownLinearIssueIDs`) and refetches those issues and their comments by id; unselected-team issues never stored are not fetched. Slack ids already resolved on the row are preserved across upserts; an assignee or creator change resets the matching Slack id.

**Why locked:** Keying by the human identifier forks one issue into two rows on every team move and orphans its comments and history.

**Test guards:**
- `internal/linear/syncer_test.go`: `TestLinear04_TeamMoveKeepsOneRow`, `TestLinear04_MoveToUnselectedTeamIsReconciled`.
- `internal/db/tracker_test.go`: `TestLinear04_TrackerCommentsFollowTeamMove`.

**Locked since:** 2026-10-15

## Changelog

- 2026-12-26 (sign-ins in the database #994, **owner approved in ask #3101**): LINEAR-02 says "committed before any request" where it said "on disk", and LINEAR-02 and LINEAR-03 name the sign-in row (`account_secrets`) and an old file where they named the token file. The lock keeps its name. The guards read through the store; no assertion relaxed.

- 2026-11-19 (company setup #1887, Task 30; documents behaviour merged with Tasks 7a/7b, strengthening only, no guard relaxed): LINEAR-03's Observable names the rejected-client path: a refresh Linear refuses for the OAuth client is status `error` with `invalid_client` (tied) or `unknown_client` (untied), never `revoked`, so PURGE-01 schedules no revoked purge for it. Guards listed: `TestLinearRefresh_InvalidClientIsRejectedNotRevoked`, `TestLinearRefresh_InvalidClientIsError`.

- 2026-10-21 (board #601 review fixes): strengthening, no guard relaxed. A Linear pass that comes back clean after a revocation stamps `access_ok_at` (as before) and that now cancels a scheduled revoked purge: a revoked account's data is deleted only while no access has been confirmed since the revocation. Guard added: `TestPurge01_CleanPassAfterRevocationCancels`.

- 2026-10-21 (board #601, ask #474; spec `docs/superpowers/specs/2026-10-21-revoke-purge-design.md`): LINEAR-03 amended with the owner's approval. Auth loss still marks the account revoked and a pass still never writes `ok`; with purge on revoked access enabled (PURGE-01, `docs/inventory/account-purge.md`) a revoked account's data is deleted after the 72 h grace unless the owner logs in again, and a removed workspace's data after an enabled lease purge 30 days after its last confirmed access. The off path keeps every row as before. Guards added: `TestLinear03_PurgeOffKeepsData`, `TestLinear03_PurgeScheduledCancelledByReconnect`; no guard relaxed.

- 2026-10-18 (Linear consumers, board #687): note only, **no LINEAR contract changed**. `phaseLinearSync` now runs `db.SyncLinearTargetStatuses` after a pass in which any account came back clean (phaseJiraSync's rule; `TestPhaseLinearSync_SyncsLinearTargets`); the auth-state handling (LINEAR-03) is untouched. The consumers read `tracker_*` only; the one exception is `db.LinearOwnComments`, which reads `linear_comments` through `idx_linear_comments_issue_author` because the view derives the Linear issue key (spec §10). Target status sync and Linear URL enrichment resolve a moved key through `previous_keys` (LINEAR-04).

- 2026-10-18 (Linear tools, board #694; spec `docs/superpowers/specs/2026-10-18-linear-automation-tools-design.md`): strengthening, no guard relaxed. LINEAR-02 records that a personal API key is never refreshed (the rotation contract is OAuth-only); LINEAR-03 covers a 401 on a key as revoked and records that removing a key account revokes nothing at Linear. Guards added: `TestLinear02_APIKeyNeverRefreshes`, `TestLinear02_APIKeySendsBareAuthorization`, `TestLinear02_APIKeyTokenRoundTrip`, `TestLinear03_APIKey401IsAuthRevoked`, `TestLinear03_RemoveAPIKeySkipsRevoke`, `TestLinear03_AccountsJSONAuth`. Migration 00142 adds `linear_workflow_states` and `linear_labels` (mirror for the write tools, refreshed per selected team each pass; workspace labels once per pass; a failure fails the team and leaves its watermark unmoved: `TestLinear01_StatesLabelsFailureHoldsWatermark`, mirror shape `TestSyncer_MirrorsStatesAndLabelsForSelectedTeams`, `TestSyncer_WorkspaceLabelsOncePerPass`); `Syncer.RefreshIssue` refetches one issue, stamps the Slack ids as a pass does and moves no cursor (`TestSyncer_RefreshIssueNoWatermark`, `TestSyncer_RefreshIssueStampsSlackIDs`). The watermark contract (LINEAR-01) is untouched.
