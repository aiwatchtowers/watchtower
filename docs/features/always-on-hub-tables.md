# Always-on hub: tables, classes and migrations

Which tables of the workspace database travel between the two hosts, which columns and rows of them may ship, and how a row is matched on the other host. Overview: [always-on-hub.md](always-on-hub.md). Contract: [AOH-03](../inventory/always-on-hub.md) (nothing private or from a workbench is journalled).

The class of every table is code: `internal/aoh/journal/tables.go` (`Spec(table)`), with the golden list in `internal/aoh/journal/testdata/classes.golden`.

## Migrations: a goose run of its own

`internal/db/aoh_migrations.go` applies `internal/db/aoh_migrations/` after main's run on every `db.Open` and records the versions in `aoh_goose_db_version`. Main's run keeps `goose_db_version`, so a main migration can never take an always-on hub number.

| Version | Adds |
|---|---|
| 1 `00001_aoh_journal.sql` | `handback_log`, `handback_applying`, `handback_applied`, `handback_account_map`, `handback_row_order` |
| 2 `aoh_run_columns.go` | `host` and `origin_id` on `pipeline_runs` and `automation_runs`, `host` on `llm_calls` |
| 3 `00003_aoh_ship.sql` | `handback_ship_state`, `handback_batches`, `handback_batch_rows`, `handback_skipped` |
| 4 `aoh_host_origin.go` | `host` and `origin_id` on `targets`, `automation_outputs`, `pipeline_steps` |
| 5 `00005_aoh_apply_skipped.sql` | `handback_apply_skipped`, `handback_ship_saving`, `handback_ship_replace`, `handback_account_stall`, `handback_batch_directory`, `handback_account_seen`, `handback_host_secret` |
| 6 `00006_aoh_owner_actions.sql` | `owner_actions`, `handback_action_outbox` |
| 7 `00007_aoh_purge_relay.sql` | `handback_purge_generation`, `handback_purge_pending`, `handback_map_rekey`, `handback_purge_relay`, `handback_purge_peer` |
| 8 `00008_aoh_watermarks.sql` | `handback_watermarks` |
| 9 `aoh_action_origin.go` | `host` and `origin_id` on `agent_actions` |
| 10 `00010_aoh_owner_presses.sql` | `owner_presses` |

- **SQL versions only create new tables.** They name no table that an earlier version makes, because the drift repair replays a whole file when a table is missing (`TestAOHJournalTablesRepairable`). Column versions are tolerant Go migrations: they add a column only when it is absent.
- **A main migration must not rebuild a table that the always-on hub altered**, because the rebuild would drop its columns. `TestAOHAlteredTablesNotRebuiltUpstream` fails when one does.
- **The drift repair does not add a lost index.** It replays a file only for a missing table. Without `idx_handback_log_key` the key lookups use the `shipped_seq` index: slower, but correct.

What the journal's own tables hold:

- `handback_ship_state`: per baseline, the highest seq ever reserved and the highest shipped. It is separate from the log rows, so a seq is never used again.
- `handback_batches`: the header of a packed seq (epoch, host, `tags` fixed at pack time, `shipped`). `handback_batch_rows`: its rows as encoded, with their account and log ids. A resend ships exactly these.
- `handback_skipped`: changes that never ship or that wait, counted once each: `oversize`, `fenced_void` (once per key and cut-off), `unresolved_delete_dropped`, `unresolved_account`.
- `handback_apply_skipped`: peer rows that Apply did not write (reasons `row_error`, `orphan`, `task21`).
- `handback_watermarks`: per projection key, the `safe` watermarks and `voided_at` (see [the journal](always-on-hub-journal.md)).

The account purge covers every one of these tables that carries an account.

## Classes

| Class | Meaning |
|---|---|
| `Journal` | The lease holder writes the rows and it alone ships them. |
| `JournalOwner` | The holder inserts. The owner's state (read, done, dismissed) is edited on either host and merged by relay order. |
| `HostScoped` | Each host's own ledger (`pipeline_runs`, `llm_calls` and their children), keyed by `(host, origin_id)` or `call_id`. |
| `Config` | The primary's settings, published in the config record. |
| `HostLocal` | Stays on its host: account grants, meters, caches, the Desktop's `module_state`, the journal's own tables. |
| `Never` | Private or workbench data (AOH-03). The `Deny` prefixes win over everything. |

- `automation_runs` and its children use `(host, origin_id)` keys but are `Journal`: see [automations](always-on-hub-effects.md).
- `llm_daily` is `HostLocal` on purpose. Each host rolls up its own `llm_calls`, imported calls of the peer included; shipping the rollup would count them twice.
- Account rows and the workspace row stay on each host. Only their watermarks travel, as projections (below).

## What a table spec says

A shipped table lists the columns that ship (`Columns`) and those that never do (`Denied`). Together they cover the table exactly, generated columns included, so a new column fails `TestAOHColumnAllowListCoversSchema` until someone decides it. `messages.ts_unix` is denied because the receiver computes its own.

### `NaturalKey`: the same row on both hosts

The key is the primary key, except:

- `automations`: `@automation_key` (`builtin_id` when set, else scope and slug).
- `automation_run_steps`: run and `seq`. `media_items`: parent key, kind, locator.
- Tables in which both hosts insert without the lease: `(host, origin_id)`. Each host keys its own rows by id and the peer's by that pair. These are `targets`, `automation_outputs`, `pipeline_steps` and `agent_actions`.

`agent_actions` needs the pair because the Mac's chat and workbench proposals never ship but take ids from the same sequence. With a plain id, an action of the holder could carry an id that the Mac already used and Apply would skip it (`TestAOHActionIDsNeverCollide`).

### `Where`: which rows may ship

The predicate holds in the seed and for each later change:

- Personal recipes only, with their runs, outputs, state, grants and routes.
- Targets, their history and links without workbench targets.
- Media only from Slack, Gmail and IMAP parents; idea mentions without chat.
- Agent actions without chat or workbench proposals and without those of a workbench recipe's run or output.
- Recaps without private recordings (`db.RecapNotPrivate`), and no notes of an event that has a private recording, because a note carries only `event_id`.
- `llm_calls` of `surface = 'watchtower'`, not of a workbench recipe and not with a chat or workbench purpose that the daemon and CLI record on that surface (`chat.title`, `prompts.tune`, `coach.propose`, `instructions.suggest`, every `watchman.*`).

### `Remap`: host-local ids

Each shipped column that holds a host-local id names the rule by which the receiver translates it. A parent that the receiver does not hold becomes NULL.

- A table name: through that table's natural key (automations, automation and pipeline runs, targets, actions).
- `@calendar_id`: CalDAV and ICS ids embed the local calendar account.
- `@media_parent`: parent key and scope are computed again from the translated parent.
- `@agent_action_context` (`agent_actions.context_id`): a run id, `<output id>:<index>:<hash>` or an Inbox item id, by `context_type`. The action waits for its run or output.
- `@action_source` (`targets.source_id` = `action:<id>`, a task made by an approved `create_target`): it lands as `action:0` when the action itself never ships.
- `@inbox_rule_ids` (`inbox_rules.senders` and `channels`): a JSON array whose every element is mapped like `@inbox_source_key`. A mail address passes. An element of an account gone here leaves the array, and a rule whose named array is left empty is dropped, because an empty array means "any".
- `inbox_fresh_seen.ref` is a calendar event id (`@calendar_id`) only when `kind` is `event` (`RemapIf`).

Two gotchas of `@action_source`. A duplicate pair that main migration 181 renamed (`action:<id>:dup<n>`) keeps its `:dup<n>` tag, so it stays two values of `idx_targets_action_source` (`TestAOHActionSourceDuplicatePairShips`). `personal_targets:<proposal_id>:<i>` of `create_personal_targets` is not an action source and ships as plain text (`TestAOHPersonalItemSourceIsPlainText`).

### `Fill`, `Scrub`, `OneWay`, seed bounds

- `Fill`: what the receiver writes into a denied column: `''`, `NULL` or `@recipe_path` (the local recipe file). Each denied NOT NULL column without a default needs one; each denied reference fills NULL (`meeting_recaps.transcript_id`, the workbench columns of `targets`, `automation_run_steps.session_id`).
- `Scrub`: strips the part of a shipped JSON column that never ships. `briefings.attention` loses entries of source type project and automation; `briefings.what_happened` loses items without a `digest_id`. All automation entries go, because nothing stored tells a workbench recipe's entry from another. `day_plans`, `catchup_recaps` and `digests` need no rule: they take no workbench, chat or ask input.
- `OneWay`: rows ship from the primary only (`meeting_recaps`, `meeting_notes`).
- `Raw30d` bounds the first seed to 30 days. `SeedKeep` keeps the older rows that the seed still needs: open `jira_issues` and `linear_issues`.

### `AccountRef`: whose row it is

The account of a row decides its tag, its translation and its purge.

- An id column with its `Source`, or `ByKind` when another column names the kind (`media_items`, by `parent_kind`). `ZeroIsNone` says that 0 names no account: an `inbox_fresh_seen` row of a calendar that names no account, always `('google', 0)`, ships under the no-account tag.
- `NamespacedColumns`: one Slack id `<slack account>:<raw id>`, in Jira and Linear assignee columns too.
- `NamespacedEmbedded`: such ids inside JSON or in a prefixed key (`tracks.channel_ids`, `user_profile.reports`, `inbox_learned_rules.scope_key`, `reminders.message_ref`). An entry may name a JSON path, as `team_pulse:$[*].user_id` of briefings. `inbox_items` declares `mentions:$[*].sender` and `unlisted_messages:$[*].sender`: the owner's rules name a person by the namespaced id and are matched against these lists, so without the mapping they would not match on the other host (`TestAOH_InboxMessageSendersAreRemapped`).
- `Rules`: columns whose account depends on the row. `@inbox_source_key` reads `inbox_items.channel_id` and `sender_user_id` by `trigger_type`; `@agent_action_context` reads a reaction's `<namespaced channel>@<ts>`; `@agent_action_args` reads the account ids inside `args_json`; `@learned_rule_scope` and `@calendar_account` read the scope of a learned rule and the calendar behind an event.

`automation_run_steps.ask_id` ships but is always NULL. Only a workbench recipe may declare `ask:owner`, and workbench runs are never journalled, so the ask stays on the primary and `owner_asks` stays `Never` (`TestAOHAutomationAsksStayWithTheirRecipe`).

## Projections: sync watermarks

`Projections` carry the watermarks of account rows and of the workspace row (Inbox, compose, ideas digest and digest fast-forward). Their keys do not depend on the host:

- Slack: team and the owner's user id, without the local `<account>:` prefix.
- Google: email. IMAP: provider, server, port, user and folder, as stored.
- Jira: cloud and user. Linear: organisation and user.

Rules:

- The seed logs one row for each account and one for the workspace. After it the `aoh_projection_<table>` triggers log a row whenever a watermark moves. They are silent inside an Apply (`TestAOHProjectionTriggersLogWatermarkChanges`).
- Projection rows are fenced like the holder's rows (`TestAOHFencedHostShipsNoWatermark`).
- `ProjectCursors` keeps the larger value and never applies an empty one, so a local rewind (`wipe-llm`, the reset after a purge) stays local.
- Memory watermarks, `ideas_chat_floor`, sign-in health and token expiry stay on the host (`keepLocal`, each with its reason in code).
- `TestAOHCursorProjectionCoversEveryWatermark` fails on a watermark-like column that is neither projected nor in `keepLocal`.

A watermark never ships ahead of the rows that it covers: see "Watermarks ship last" in [the journal](always-on-hub-journal.md).

## Tests

`internal/aoh/journal/tables_test.go`: `TestAOH03_NothingPrivateOrWorkbenchJournalled`, `TestAOH03_RowFiltersKeepPrivateRowsBack`, `TestAOHColumnAllowListCoversSchema`, `TestAOHRemapCoversHostLocalIDs`, `TestAOHNamespacedSlackIDsDeclared`, `TestAOHClassTableMatchesPlan`. `internal/db/aoh_migrations_test.go` covers the run itself. A new table or column needs a class before these pass.
