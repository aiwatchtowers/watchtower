# Revoked access wipes the account's data

When a company revokes the owner's Slack, Google, Jira or Linear access, or an install has not reached a source for 30 days, and the purge is on, the account's synced data is deleted after a notice (72 hours, or the organization's `PurgeGraceHours`) unless the owner reconnects first. **It is off by default on purpose:** unlinking an old company Slack app while swapping it for a new one looks the same as losing access and would schedule the whole workspace's history for deletion. It is on only when the owner turns it on or the organization's policy forces it.

- Spec: `docs/superpowers/specs/2026-10-21-revoke-purge-design.md`. It says the purge is on by default; the default is off.
- Contracts: PURGE-01 and PURGE-02 in [account-purge.md](../inventory/account-purge.md), with their full list of guard tests; LINEAR-03 in [linear.md](../inventory/linear.md); SLACK-01 (a removed account keeps its data on the remove itself).
- User guide: [revoked-access.md](../guide/concepts/revoked-access.md).
- How a login and a running purge exclude each other: [revoke-purge-logins.md](revoke-purge-logins.md).
- Two hosts of one workspace: [always-on-hub-accounts.md](always-on-hub-accounts.md), "Purge across hosts".

## Data

- `access_ok_at` and `revoked_at` (TEXT, `''` = unset, fixed-width RFC 3339 UTC, so SQL compares them as text) on `slack_accounts`, `google_accounts`, `jira_accounts`, `linear_accounts`. Migration 00148 stamped `access_ok_at` with its own time on every row, so an upgrade never starts a clock in the past.
- `account_purges`: `source`, `account_id`, `reason` (`revoked` or `lease`), `scheduled_at`, `due_at`, `state` (`scheduled`, `running`, `done`, `cancelled`, `failed`), `started_at`, `finished_at`, `rows_deleted`, `error`, `failures`. One open (scheduled or running) row per account (`idx_account_purges_open`). `failures` counts chunk failures since the last chunk that deleted rows. `failed` is terminal. No foreign key: there are four parent tables, and the account row is never deleted.
- `purged` is a `status` value of the account (no CHECK on any of the four columns).

## Access facts and their writers

- **`revoked_at`** is kept by the `Set*AccountAuthState` writers themselves (`internal/db/account_access.go`): `revoked` sets it when empty and restamps it when `access_ok_at` is newer (a new revocation after confirmed access); `ok` clears it; `error` keeps it. Every sync phase and login path is covered with no extra call.
- **`access_ok_at`** is set by the same writers on `ok`. Slack and Google write `ok` after a clean sync. Jira and Linear passes never write `ok` (LINEAR-03), so the daemon calls `db.MarkAccountAccessOK(source, id)`, which touches `access_ok_at` only.
  - Linear: after a nil `Sync` error (every pass starts with a viewer query).
  - Jira: whenever `ReachedSource()` is true (a project's issue search came back), whatever the pass returned after, except `ErrAuthRevoked` and `ErrAPITokenDead`.
  - A clean Confluence sync stamps its Jira account too, unless the account is held: one Atlassian grant covers both, and an account used only for Confluence makes no Jira request.
  - On a linked host, the other host's access moves it forward too (`db.ApplyPeerAccessStamp`).
- **A local change that makes no authenticated call proves no access.** `google disconnect <service>` (`gmail logout`, `calendar logout`) clears a plain `error` with `ClearGoogleAccountError` (status `error` and no `revoked_at` only) and never writes `ok`.
- **A `purged` row refuses every auth-state write except `ok`** (`authStateWhereSQL`). That `ok` (a Re-login) enables Slack, Jira and Linear rows again and starts the account over as a first sync. `MarkAccountAccessOK` leaves a purged row alone.
- In the owner ladder (OWNER-01) and the sidebar a purged account counts as removed: no rung takes it, and a source whose only accounts are purged hides its tab.
- **A dead Atlassian API token** (401) puts its Jira account in `error` / `api_token_dead`, never `revoked`: no revoked purge is scheduled, only the 30-day lease can purge it.

## The switch

`purge.Enabled(cfg)` returns the effective value and its origin, strongest first: the organization's forced `PurgeRevokedData` managed preference (`policySwitch`), the config key `privacy.purge_revoked_data` (`*bool`, absent = the default), off with origin `default`. `purge.AccountRules` turns the switch into a rule per account:

| Switch | Live account | Removed account | Revoked account |
|---|---|---|---|
| off | `RuleNone`: nothing scheduled, scheduled rows cancelled | none | none |
| on | `RuleFull`: the 30-day lease | Slack: zero lease (due the grace after the first pass after the remove); others: the 30-day removed lease | the grace |
| on, the policy stops the account | `RuleRevokedAndRemoved` (lease held) | `RuleNone` (lease held) | the grace |

The policy stops an account when its source is forbidden (POLICY-03), or when it is an Atlassian API-token account and `AllowAtlassianAPIToken = false` (`daemon.AccountSyncAllowed`; `ListPurgeAccounts` reads `jira_accounts.auth_kind` into `PurgeAccount.AuthKind`). Such an account is not synced, so its lease must not run.

Go and the Desktop read one fixture of the default, `internal/purge/testdata/default_cases.json` (`TestPurge01_DefaultSharedFixture` runs the cases without a CLI status; those with `status_enabled` are the Desktop's alone). The daemon reads config only at startup, so the Desktop restarts it after a Save that changed the switch.

### The grace

- `purge.Grace` (72 h) is the standard notice. The managed preference `PurgeGraceHours` (an integer 0 to 720) replaces it, whatever turned the purge on (`purge.EffectiveGrace`, read once per pass). There is no config key or flag for it. A wrong type or a value out of range leaves 72 h.
- A changed grace applies to rows scheduled after the change. A scheduled row keeps its `due_at` (`TestPurge01_GraceChangeKeepsScheduledRows`).
- **Grace 0** makes a row due at once, but it is deleted only after the next sync cycle, if that sync did not prove access. `purge.NoNotice` marks a scheduled row due less than 30 minutes after its `scheduled_at` (a margin for the two clocks that stamp them). `phaseAccountPurge`, before the syncs, never runs such a row; `phaseAccountPurgeLeases`, after them, runs it only when `purge.SyncedSince` says it was scheduled before this cycle's syncs started. Both tests use database times, so the rule holds across restarts.

## Scheduling

`purge.Plan(accounts, open, rules, now)` reads the account rows and the open ledger rows only. `purge.Apply` and `purge.ApplyIf` write its decision, join write errors and go on past a bad row. Two passes a cycle use the same rules (`Daemon.purgeRules`):

1. `phaseAccountPurge` runs first: cancels, revoked schedules, then the due purges. It schedules no lease row.
2. `phaseAccountPurgeLeases` runs after `phaseExternalSync`, with leases. A Mac back from a long absence thus first lets the syncs prove access, and gets no false notice. Its due rows run in the next cycle (except Grace 0, above).

On a linked host without the writer lease, lease rows of live accounts also wait for the holder's access stamps (`internal/daemon/aoh_gate.go`).

- **`RuleNone`:** every scheduled row of the account is cancelled and nothing is scheduled. A running row finishes.
- **Every due date is at least the grace after the pass that schedules it.** So the notice always shows for the full time, also when the purge is turned on for an account revoked long ago.
- **Revoked:** due `now + grace` at the first pass that sees it. Cancelled when the account is no longer revoked or in error, or when `access_ok_at` is newer than `revoked_at` (a clean Jira or Linear pass). An empty or unreadable `access_ok_at` is no proof. A due row runs only while the account is still `revoked`; `error` waits, and the Desktop says it is on hold.
- **Lease, live accounts** (disabled ones included): when every live account of a source has an `access_ok_at` and the newest is older than 30 days minus 72 h, each is scheduled, due at the 30-day mark or `now + grace`, whichever is later. An empty `access_ok_at` is no evidence, so that source is never lease-scheduled.
- **The 72 h schedule-ahead window is fixed, never the managed grace.** A long `PurgeGraceHours` would else give notices to an account that syncs daily (`TestPurge01_LiveLeaseWindowIgnoresTheManagedGrace`). `jira accounts --json` uses the same window (`jiraPurgeLeases`, `purge.LeaseDue`, field `purge_lease_at`).
- **Lease, removed accounts:** one whose own `access_ok_at` is older than 30 days is due `now + grace`. Removed accounts are not part of their source's live set.
- **Removed Slack account, zero lease:** the remove itself is the evidence, so the first pass after it schedules the row. `removeSlackAccount` first cancels the account's scheduled rows (`CancelScheduledAccountPurges`, `TestSlackRemove_CancelsThePurgeBeforeTheRevoke`), under the token lock, before its network calls and before it marks the row removed. So a lease row from when the workspace was live never runs at its old date. When a later step of the remove fails, the next pass schedules it again with a new grace.
- **Added back:** a zero-lease row scheduled before the account's latest `access_ok_at` is cancelled, and the next pass gives a fresh notice; `StartAccountPurge` refuses it too (`TestPlan_ReaddAndRemoveAgainReschedules`).
- A lease row is cancelled when its account's deadline moves past the row's `due_at`, and runs only once the deadline has passed.

The daemon then keeps `purgeHold`: the sync phases, the reaction poll (`reactioncmd.Pipeline.SetAccountSkip`), the history backfill and the Confluence access stamp skip accounts that are purged or being purged, so a syncer wired at startup never refills one. `Run` refreshes it before the startup calendar sync too. A failed read keeps the previous set.

## Running a purge

**Start.** The plan is a snapshot, so `purge.Run` re-plans that one account against the current rows, then `StartAccountPurge(id, cutoff, requireRemoved)` starts the row with one conditional `UPDATE` that checks the account again. An access proof written in between therefore wins. A row that no longer qualifies returns `purge.ErrNoLongerDue` and nothing is deleted (`TestRun_AccessBetweenReplanAndStart`, `TestStartAccountPurge_AccountMustStillQualify`).

- A revoked row needs the account still `revoked` with no `access_ok_at` newer than its `revoked_at`.
- A lease row needs a non-purged account with no `access_ok_at` newer than the cutoff in its lease scope: its own for a removed account, every live account of the source otherwise.
- `purge.Cutoff` gives `now − Lease`; for a removed Slack account it gives `now` and requires the account to be still `removed`.

**Delete.** `(*db.DB).PurgeSteps(source, id)` is an ordered list of idempotent statements, dependents before the rows their predicates read.

- It reads the ids the knowledge steps need first, outside any write transaction. Every `kb_documents`, `kb_dirty` and `doc_links` delete is a primary-key range, never a scan inside `BEGIN IMMEDIATE` (`TestPurge02_KnowledgeStepsUseKeyRanges`).
- `RunPurgeStep` deletes at most 500 rows (`ChunkRows`) per transaction and repeats until it affects nothing. `AddPurgeRows` counts them and resets `failures`.
- A cycle spends at most 5 minutes (`purgeCycleBudget`). An unfinished purge stays `running` and resumes from the top of its re-read list in the next cycle, also after a restart.
- The stream digest and Confluence space steps delete a parent only while none of its knowledge rows is left (`delParent`), so a resumed purge never loses the ids it still needs (`TestPurgeRun_ParentKeptWhileKnowledgeLeftAcrossCycles`).

**Chunk failure.** It is recorded in `error` and retried in the next cycle. The third in a row (`purge.MaxChunkFailures`) ends the row `failed`: the account is untouched, its hold is released, the Desktop shows the error and notifies once. A revoked or still-stale account is then scheduled again, with a new notice.

**Verify.** After the last step `(*db.DB).PurgeLeft` runs the count form of every step in one read-only transaction. A shutdown or a spent budget is a pause; a failed count is a failed chunk. Rows left end the row `failed` at once with `error = "left: <table>=<n>, …"`.

- A verify failure holds a **revoked or removed** account (`purge.VerifyHeld`): it is never scheduled again, because a leftover the steps cannot delete would bring a new notice every 72 h, and with the purge on the syncs skip it. Only a Re-login or adding the account back releases it.
- A live account is never held: it keeps syncing and its lease schedules it again.

**Finish.** Sign-ins are deleted after the verify, outside any transaction, under the source's token lock; waiting for the lock through a shutdown is a pause. The purge makes no remote revoke call. `FinishAccountPurge` then requires the row to be `running` (else `db.ErrPurgeNotRunning`), marks it `done`, resets the sync clocks and marks the account `purged`, in one transaction.

**Access that returns during the run** (`PurgeAccessReturned`, read once the purge holds the token lock): the sign-ins are kept, `FinishAccountPurge` keeps the account with its clocks reset, and the row closes `done` with a note in `error`.

**Ties keep data.** Access stamped in the second a zero-lease row was scheduled cancels it; in the second a verify failed it releases the hold (`TestPurge_SameSecondTiesKeepData`).

### What each source deletes

The code is `internal/db/account_purge_steps.go`. All sources also delete the account's inbox items with the situations whose every signal is such an item, feedback on deleted items and situations, `history_backfill`, the local model's state in `ai_local_state` where its items name the account, its knowledge documents with their `kb_dirty` marks and `doc_links`, and its image descriptions (`media_items`). Linear has none of `history_backfill` and `media_items`; its only `ai_local_state` rows are those of its stream digests (`ideas.consolidate`).

- **Slack** (namespace `<id>:`): messages, reactions, files; learned rules scoped to its channels and senders; the account's channel digests with their documents and feedback (cross-channel digests have `channel_id ''` and stay); tracks whose every channel is the account's; user analyses, people cards and exclusions, `user_interactions`; feedback on the deleted digests, decisions, tracks and analyses; `issue_slack_links`, reaction commands and events, reminders; `sync_state`, watch list, channel settings, user checkpoints, users, channels; the daily and considered receipts of the history backfill.
- **Google:** `gmail_messages` with their extraction receipts (`ideas_extraction_windows`); learned rules in its Gmail scope; `meeting_prep_cache` of its events; calendar events and emptied calendars (events a transcript or recap references are kept and their calendars detached); Gmail stream digests.
- **Jira:** every `jira_*` table with `account_id`; its extraction receipts; the account's Confluence `ext_comments`, `ext_documents` and `ext_sources`; Jira stream digests. An inbox item goes only when its key is the account's issue and no other account's.
- **Linear:** every `linear_*` table with `account_id`; Linear stream digests; inbox items as for Jira.
- **On a linked host** (`aohPurgeSteps`): the account's journal, packed, skipped and watermark rows and its map row. Its entries in packed directories (`handback_batch_directory`) are marked `gone`, with no key. A journal row that still shipped would bring the data back on the peer. The missing map row makes the runner delete the relay's copies.
- The account row stays with `status = 'purged'`, `error` cleared, disabled (Google: both service flags 0) and its sync watermarks reset (`purgedAccountSQL`), so a Re-login is a first sync.

**Kept on purpose.** A new table with an account column must get a step or an entry in `purgeKeptTables` (`TestPurge02_EveryAccountTableCovered`). Kept tables include `imap_messages` (IMAP is not a purge source), `account_purges`, `jira_user_map`, `linear_user_map` and `account_secrets` (the runner deletes sign-ins through their stores, under the account lock, not in a step). AI text that mixes sources is kept: briefings, Catch-Up recaps, ideas and decisions, memory, chats, automation outputs, transcripts, and digests and tracks that span several accounts.

The owner's Inbox rules and what the Inbox's one-time clearing remembered go too: [revoke-purge-inbox.md](revoke-purge-inbox.md).

## Slack remove

`slack remove` and `auth logout` revoke the account's token at Slack (`auth.revoke`, best effort, 10 s) before the sign-in is deleted. That ends the user's authorization of the app everywhere, so another Mac with the same sign-in sees a revoked token and deletes its own copy after its own notice, if its purge is on. A failed revoke never blocks the remove; it prints "Slack did not confirm the token was revoked; it may stay valid until a workspace admin removes the app". The policy text for the site is `docs/legal/2026-11-17-privacy-policy-slack-changes.md`.

## CLI

`watchtower accounts purges [--json]` lists the ledger, newest first, every state. The text starts with `Purge on revoked access: on (your setting)` or `off (default)`. `--json` (pinned by `TestAccountsPurgesJSONKeys`):

```json
{"enabled": true, "enabled_by": "policy|setting|default", "grace_hours": 72, "lease_days": 30,
 "purges": [{"id", "source", "account_id", "account_label", "reason", "state", "scheduled_at", "due_at",
             "started_at", "finished_at", "rows_deleted", "error"}]}
```

`grace_hours` is the effective notice. Times are RFC 3339 UTC, `""` when unset. `purges` is `[]`, never `null`. `account_label` is `""` when the account row is gone. There is no command to purge sooner or to export first.

## Desktop

The Desktop never decides the switch itself: it reads `enabled` and `enabled_by` from the CLI and writes only the config key (**Settings → System → Privacy**; absent stays absent until the owner toggles).

- **`AccountPurgeQueries`** reads the ledger joined to the account with Go's label rule. **`AccountPurgeNoticePolicy`** holds every line of text, and the notices, once per row and state (`"<id>:scheduled"`, `"<id>:done"`, `"<id>:failed"`).
- **`AccountPurgeStatus`** is the switch as shown: `shownValue(policy:setting:status:)` falls back to off, so Privacy shows off before the CLI answers, and there is no caption until then because the origin is not known. It also words the remove dialogs: Slack's says the data goes after the notice, the others "about 30 days after the account was last reached". With nothing known, the dialog says what happens either way. Every Remove or Disconnect button reads the CLI status first (`refreshAccountPurgeStatus`).
- **`AccountPurgeCenter`** polls the ledger every 30 s, because the daemon writes it from another process and GRDB observation never fires. Notifications go through `NotificationService.sendAccountPurgeNotice`, deduped in `UserDefaults` and held back while notifications are paused.
- **`AccountPurgeLine`** is the red line under each account in Connections: the open row, else purged, else a recent failed row. A purged account shows **Data deleted**. **Re-login** is disabled with its reason while the purge runs (`reloginBlockedReason`).
- **`AccountPurgeBanner`** on Home has **Reconnect** on scheduled rows only: a running purge cannot be stopped.
- **Hidden rows:** a removed or purged Slack row and a removed Linear row are not listed in Connections, so their notice is the Home banner and the notification only.
- **Connecting a hidden Slack workspace again** brings its row back and cancels a scheduled purge, only for the same Slack user; another user gets a new row (`slackConnectRow`, `addSlackAccount`). `linear add` binds a removed row again. For a purged workspace it says it is already connected and points to Re-login.

## Limits

- **No lease lock by withholding the database key.** Any binary in Watchtower's access group can read the key, so that would only be our own code refusing to open, and one key covers the whole database.
- IMAP and CalDAV accounts have no revocation signal and are not purged.
