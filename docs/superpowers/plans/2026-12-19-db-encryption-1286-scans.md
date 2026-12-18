# Database encryption — the hot scans within 1.2× of plaintext (board target #1286)

**Spec:** docs/superpowers/specs/2026-10-21-db-encryption-design.md (§5.5, and §6's "Ordering
constraint (hard): #1286"). Feature note: `docs/features/db-encryption.md` (`cache_size`). Measurement
tool: `internal/db/cmd/cachebench` (Stage 2 plan `docs/superpowers/plans/2026-12-12-db-encryption-stage2.md`,
Task 16).

Goal: on an encrypted database at the 64 MiB cache (`CacheCommand`: MCP, one-off CLI, the Desktop's
GRDB connections), the inbox-mentions scan, the linkscan scan and channel stats each run within 1.2× of
the same query on the plaintext copy. Stage 2's measurement missed the 1.2× bar on all three. Per §5.5
`cache_size` is not raised; the scans read less instead. Nothing the user sees changes.

## Recon (what the code does today)

| Scan | Where | Who runs it, how often | Reads today |
|---|---|---|---|
| Inbox mentions | `db.FindPendingMentions` (`internal/db/inbox.go`, `pendingMentionsStoredSQL`), called by `inbox.Pipeline.detectSlackTriggers` | daemon, every inbox cycle, per Slack account; `FindPendingMentionsPostedSince` for the `inbox backfill-mentions` window | **already incremental** (#1709): rows past the inbox watermark (`workspace.inbox_last_processed_ts`) by stored time through `idx_messages_synced_at`; the first run starts at now − `InitialLookbackDays`. Pinned by `TestInboxDetectors_ReadARangeNotTheTable` |
| linkscan | `linkscan.ScanSources` (`internal/doclinks/linkscan/scan.go`, `slackScanQuery`), from `daemon.scanDocLinks` | daemon, after each engine pass, `docLinkScanBudget` per call, only with an enabled Confluence source and a site host | **already incremental**: a `messages.rowid` cursor in `ext_link_state` (key `slack`), 1000-row batches; the first run backfills in budgeted batches; a cursor past `MAX(rowid)` (an older file restored) restarts at 0. Pinned by `TestScanSources_SlackCursor`, `TestScanSources_QueryPlansSeekIndexes` |
| Channel stats | Desktop `ChannelStatsQueries.fetchAll` (`WatchtowerDesktop/Sources/Database/Queries/ChannelStatsQueries.swift`); Go twin `db.GetChannelStats` (`internal/db/channel_stats.go`, no production caller, kept as the parity twin) | Desktop: the Statistics screen and **every sidebar-count refresh** (`SidebarCountsViewModel.fetch`, on any write to a tracked table) for the recommendations badge | **full scan**: a `GROUP BY channel_id` over every live message, a `users` join per row, and two `text LIKE` mention tests per row — every page of `messages`, text included |

So the cost Stage 2 measured for mentions and linkscan is the bench's Stage 1 shapes (a `LIKE` over the
whole table), which no production path runs any more. The real full scan left is channel stats, and it
is the hot one: the Desktop runs it on every sidebar refresh. Other mention `LIKE`s are windowed and out
of scope: `HomeNumbersQueries.messageCounts` (a `ts_unix` window), Jira/targets `LIKE`s (other tables).

## Design

**Mentions and linkscan: no new watermark.** Both already read only rows past a persisted watermark
(the inbox watermark by stored time; the linkscan rowid cursor). This plan (a) makes the bench measure
those production shapes, so the bar is judged on what runs, and (b) pins equivalence (incremental ==
one pass over the same final data) with tests that did not exist. Existing behaviour kept as is and
pinned, not changed: an edit that adds a mention to a message already past the inbox watermark does
not create an item (the watermark is first-stored time); an edit that adds a Confluence link to a
message already past the linkscan cursor does not link it (upserts keep the rowid, SEARCHIDX-01). A
tombstone (`docs/features/source-deletions.md`) blanks the text and sets `is_deleted`, so neither scan
sees it, before or after; a healed message is a normal row again. Rollback (Stage 3's restore of the
unencrypted copy) brings back that file's own watermarks, consistent with its rows; a linkscan cursor
past the restored file's `MAX(rowid)` restarts the backfill (today's rule).

**Channel stats: a narrower query, no maintained state.** Two parts, same output:

1. *Counts and times without the text.* A new partial covering index
   `idx_messages_channel_user_live ON messages(channel_id, user_id, ts_unix) WHERE is_deleted = 0`.
   The inner aggregate groups by `(channel_id, user_id)` on that index only (`COUNT(*)`,
   `MAX(ts_unix)`), then joins `users` once per pair (not per message) and folds to one row per
   channel: `total = SUM(n)`, `user_msgs = SUM(n) WHERE user_id = owner`, `bot_msgs = SUM(n) WHERE
   user_id = '' OR COALESCE(is_bot_override, is_bot) = 1`, `last_activity = MAX(last)`,
   `last_user_activity = MAX(last) WHERE user_id = owner`. Index pages are a small fraction of the
   table's and stay in the 64 MiB cache, so the encrypted run decrypts little after the first.
2. *Mentions through the search index.* `messages_fts` holds exactly the live, non-empty messages, keyed
   by rowid (SEARCHIDX-01), maintained by triggers on `text`/`is_deleted`. With `unicode61`, `<`, `@`,
   `|`, `>` are separators, so every message whose text holds `<@ID>` or `<@ID|` has the token `ID`.
   The mention subquery takes `messages_fts MATCH 'text:"<raw id>"'` as a superset, joins `messages` by
   rowid, and applies today's exact tests (`channel_id LIKE prefix || '%'`, the two `LIKE` patterns,
   `is_deleted = 0`), grouped by channel (`COUNT(*)`, `MAX(ts_unix)`). Same rows as today; only the
   candidates' text is read.
   **Fallback** to today's `LIKE`-over-every-row subquery when the search index cannot be trusted as a
   superset: `db_maintenance.fts_rebuild_pending` is set (the 00147 fill is copying), `messages_fts` is
   absent, or the raw owner id is not `[A-Za-z0-9]+`.

The two parts join `channels` as today (`channel_settings`, `watch_list`, and on the Desktop the
digests subqueries unchanged); `ORDER BY` unchanged. Why not a maintained aggregate table: it needs
triggers on every message write, owner-dependent columns that go stale when the owner or a
`users.is_bot_override` changes, a reset path, and a migration of data — more risk for the same
output. It stays the contingency if Task 6 misses the bar (Decision D3).

## Global Constraints

- **Results identical.** Every rewritten or newly measured query returns the same rows as the query it
  replaces on the same data; each task carries an equivalence test against the old SQL kept verbatim
  in its test file as the reference. No user-facing text, count or ordering changes; no guide page
  changes.
- **Inner loop only, per task** (CLAUDE.md "Agent-driven runs"): `go test ./internal/<pkg>` for the
  touched packages, `make test-swift FILTER=<Class>`, `make lint-diff`. The full gate runs once, in
  Task 7, by the controller.
- **Never the live install.** Tests use `t.TempDir()` databases and fixtures. Task 6 runs on a copy
  the owner makes with the app quit; the bench opens its `-db` read-only and works on its own copy.
  Raw timings go to board target #1286, never the repo; the repo gets the verdict only.
- **Migrations per CLAUDE.md "Database & Migrations"** (Task 3): goose SQL file, `schema.sql` mirror,
  golden snapshot and the generated Swift test schema regenerated with
  `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- **Behavior inventory.** Read `docs/inventory/search-indexes.md` (SEARCHIDX-01: the mention subquery
  relies on rowid keying; nothing writes the index differently), `docs/inventory/inbox-pulse.md`
  (INBOX-09, the stored-time watermark: unchanged), `docs/inventory/source-deletions.md` (SRCDEL:
  tombstones; unchanged). No guard test is weakened; new tests are supporting tests.
- **Go ↔ Swift dual path.** `GetChannelStats` and `ChannelStatsQueries.fetchAll` stay twins, pinned
  by one shared fixture (Task 4 writes it, Task 5 reads it), like
  `internal/db/testdata/channel_recommendation_cases.json`.
- **Hygiene.** Placeholder ids (`U0OWNER`, `1:U0OWNER`), `example.com`/`acme` hosts. The bench's
  `-user` flag takes a real id on the command line only; it is never written into the repo.

## Lanes

Tasks 1, 2 and 3 are independent (three lanes). Task 4 needs 3; Task 5 needs 3 and 4. Task 6 (measure)
needs 1, 2, 4, 5; Task 7 (docs and gate) needs 6.

## Task 1: the bench measures the production shapes

Depends on: none.

Files:

- `internal/db/cmd/cachebench/main.go` (`//go:build ignore`, run by file name).
- `internal/db/scanshapes_testing.go` (new, non-test file in the `rowidtables_testing.go` style,
  TEST-ONLY doc): exports the production SQL the bench must run.
- `internal/doclinks/linkscan/shapes_testing.go` (new, same style).

Interfaces:

- `db.PendingMentionsStoredSQLForBench`, `db.ChannelStatsSQLForBench(ftsPrefilter bool) string` — the
  very constants/builders production uses (no copies).
- `linkscan.SlackScanQueryForBench` — `slackScanQuery`.
- Bench flags: `-user <raw id>` (default a placeholder; a real id makes the FTS prefilter realistic),
  `-new <n>` (default 2000: rows a steady-state cycle sees).
- New rows, measured plaintext and encrypted at each budget like the rest:
  - `mentions-cycle`: `pendingMentionsStoredSQL` with the watermark set to the stored time of the
    `n`-th newest row (`idx_messages_synced_at` order);
  - `mentions-first`: the same at now − `DefaultLookbackDays` (a fresh install's first cycle);
  - `linkscan-cycle`: `slackScanQuery` from cursor `MAX(rowid) − n`, batches of 1000 until short;
  - `stats-new`: the rewritten channel stats (Task 4's builder, prefilter on);
  - the Stage 1 rows stay, relabelled "reference (Stage 1 shape, not run in production)".
- The verdict column: encrypted ÷ plaintext of the same row at `CacheCommand`, `≤ 1.2` passes, for
  `mentions-cycle`, `linkscan-cycle` and `stats-new` (Decision D2). The `modernc` map is kept as an
  informational column.

Tests:

- `TestScanShapesForBench_AreProductionSQL` (`internal/db`): the exported strings are identical to the
  ones `FindPendingMentions`/`GetChannelStats` execute (compared through the builders, not retyped).
- `TestSlackScanQueryForBench_IsProductionSQL` (`internal/doclinks/linkscan`).
- Smoke: a test-built fixture database (`openTestDB` + seed, written to a temp path) run through
  `go run ./internal/db/cmd/cachebench/main.go -db <tmp> -new 10` exits 0 and prints every new row.
  Manual, once, at the end of the task; not a CI test.

Commands: `go test ./internal/db -run ScanShapes`, `go test ./internal/doclinks/linkscan -run ForBench`,
`make lint-diff`.
Contracts: the bench's row ids (Task 6 reads them).

## Task 2: mentions and linkscan — equivalence and range pins

Depends on: none.

Files: `internal/db/inbox_ingest_test.go` (or a new `inbox_incremental_test.go`),
`internal/inbox/pipeline_test.go`, `internal/doclinks/linkscan/scan_test.go`. No production code
changes; a test that finds a difference stops the task and goes to the controller.

Interfaces: none new.

Tests:

- `TestInboxMentions_IncrementalEqualsOnePass` (`internal/inbox`): seed three batches of Slack
  messages with increasing `synced_at`, run the pipeline's Slack detection after each batch with the
  watermark advancing as `advanceWatermark` does; the set of `(channel_id, message_ts, trigger_type)`
  items equals one run from the lookback start over the final data. Batches include: both mention
  forms, a prefix-colliding id (`U0OWNER` vs `U0OWNERX`), another account's channel, the owner's own
  message, a message stored late with an old post time (INBOX-09), a tombstone before its first cycle
  (no item either way).
- `TestInboxMentions_TombstoneAfterDetectionKeepsItem`: unchanged behaviour, both runs agree.
- `TestInboxMentions_EditAddingMentionAfterWatermarkIsNotDetected`: pins today's behaviour (first-stored
  time), so a later change to it is deliberate.
- `TestScanSources_IncrementalEqualsBackfill` (`linkscan`): rows inserted between budget-limited calls
  (`scanOptions{batch: 3}`, a tiny budget) give the same `doc_links` set as one unlimited scan from
  empty cursors over the final data; includes a tombstoned message (no link) and a healed one (linked
  once restored, if restored before its rowid was passed — pinned either way as today).
- `TestScanSources_EditAfterCursorIsNotRelinked`: pins today's behaviour (rowid kept on upsert).
- `TestScanSources_CursorPastMaxRowidRestarts`: a cursor above `MAX(rowid)` (restored older file)
  backfills from 0 and ends with the same set.
- Extend `TestInboxDetectors_ReadARangeNotTheTable` with nothing (it already pins every detector);
  add `TestScanSources_SlackBatchIsARowidRange` if `TestScanSources_QueryPlansSeekIndexes` does not
  already assert `SEARCH messages USING INTEGER PRIMARY KEY (rowid>?)` (check first, do not duplicate).

Commands: `go test ./internal/db ./internal/inbox ./internal/doclinks/linkscan`, `make lint-diff`.
Contracts: none.

## Task 3: migration — the live-messages covering index

Depends on: none.

Files: `internal/db/migrations/00234_messages_channel_user_live.sql` (the next free number at merge
time), `internal/db/schema.sql` (next to the other `messages` indexes, with a one-line comment: channel
stats reads it), the regenerated golden and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`.

Interfaces:

- Up: `CREATE INDEX IF NOT EXISTS idx_messages_channel_user_live ON messages(channel_id, user_id, ts_unix) WHERE is_deleted = 0;`
- Down: `DROP INDEX IF EXISTS idx_messages_channel_user_live;`
- No table rebuild, no data change; `messages` rowids untouched (SEARCHIDX-01, `RowidTablesForTest`).

Tests:

- `TestMigration_ChannelUserLiveIndex`: after `Open`, the index exists with that column list and
  partial `WHERE`; goose down then up leaves the same schema.
- `TestSchemaGolden`, `TestDesktopTestSchema` pass after `-update`.
- `TestMessagesFTS_WriteCostDoesNotGrowWithIndex` and the SEARCHIDX tests still pass (an extra index
  must not change trigger behaviour).

Commands: `go test ./internal/db`, `make lint-diff`.
Contracts: the index name (Tasks 4, 5 pin plans on it).

## Task 4: Go `GetChannelStats` rewrite and the shared fixture

Depends on: Task 3.

Files: `internal/db/channel_stats.go`, `internal/db/channel_stats_test.go`,
`internal/db/testdata/channel_stats_cases.json` (new, written by `-update`).

Interfaces:

- `func (db *DB) GetChannelStats(currentUserID string) ([]ChannelStatRow, error)` — unchanged.
- `func channelStatsSQL(ftsPrefilter bool) string` — the query; the mention subquery is the FTS form or
  today's `LIKE` form.
- `func mentionPrefilterUsable(q Queryer, rawID string) (bool, error)` — false when the raw id is not
  `[A-Za-z0-9]+`, `messages_fts` is missing, or `db_maintenance` holds `fts_rebuild_pending`.
- The FTS term is built from the raw id only (never user text), quoted as an FTS5 string.

Tests:

- `TestGetChannelStats_RewriteEqualsReference`: a seeded random fixture (fixed seed: 30 channels over
  two accounts, users with `is_bot`, `is_bot_override` both ways, `user_id = ''`, tombstones, both
  mention forms, a prefix-colliding id, mentions in another account's channels, a channel with no
  messages, an edited message whose mention is removed, a healed tombstone) — `GetChannelStats` equals
  the old query (kept verbatim in the test file as `referenceChannelStatsSQL`) row for row, compared
  after sorting by channel id.
- `TestGetChannelStats_FallbackWhenFTSPending`: `fts_rebuild_pending = '1'` and `messages_fts` emptied —
  still equals the reference.
- `TestGetChannelStats_FallbackForNonAlnumID`.
- `TestGetChannelStats_BotOverrideTakesEffectAtOnce`: flip `users.is_bot_override`, next call reflects
  it (no cached state).
- `TestGetChannelStats_ReadsIndexNotTable`: `EXPLAIN QUERY PLAN` shows `USING COVERING INDEX
  idx_messages_channel_user_live` for the counts and `VIRTUAL TABLE INDEX` on `messages_fts` plus
  `SEARCH m USING INTEGER PRIMARY KEY` for mentions; no `SCAN m` over `messages`.
- `TestChannelStatsCases_Golden`: loads the fixture from `channel_stats_cases.json` (messages, users,
  channels, owner id) and checks the expected rows; `-update` writes it from the reference query.
- Existing `TestGetChannelStats*` and `TestComputeRecommendations*` pass unchanged.

Commands: `go test ./internal/db -run 'ChannelStats'`, `make lint-diff`.
Contracts: `channel_stats_cases.json` (Task 5).

## Task 5: Desktop `ChannelStatsQueries.fetchAll` rewrite

Depends on: Task 3, Task 4.

Files: `WatchtowerDesktop/Sources/Database/Queries/ChannelStatsQueries.swift`,
`WatchtowerDesktop/Tests/ChannelStatsTests.swift` (or a new `ChannelStatsRewriteTests.swift`).

Interfaces:

- `static func fetchAll(_ db: Database, currentUserID: String) throws -> [ChannelStat]` — unchanged
  signature and columns; the `ms` subquery replaced as in Task 4; the `ds` and `pending` digest
  subqueries unchanged.
- `private static func mentionPrefilterUsable(_ db: Database, rawUserID: String) throws -> Bool` — the
  same three conditions as Go.

Tests:

- `testFetchAllRewriteEqualsReference`: the Task 4 fixture shape seeded through GRDB; equals the old
  SQL (kept verbatim in the test) row for row.
- `testFetchAllMatchesGoFixture`: reads `internal/db/testdata/channel_stats_cases.json` and checks the
  expected rows (the dual-path pin).
- `testFetchAllFallsBackWhenFTSPending`, `testFetchAllFallsBackForNonAlnumID`.
- `testFetchAllUsesCoveringIndex`: `EXPLAIN QUERY PLAN` as in Task 4; the `pending` subquery is a
  `SEARCH` on `idx_messages_channel_ts_unix`, not a `SCAN`.
- Existing `ChannelStatsTests`, `ChannelStatsTests+StopSyncing`, `SidebarCountsViewModelTests` pass.

Commands: `make test-swift FILTER='ChannelStats|SidebarCountsViewModel'`, `make lint-swift`.
Contracts: none.

## Task 6: re-measure on an encrypted copy

Depends on: Task 1, Task 2, Task 4, Task 5. Controller; the owner makes the copy with the app quit.

- `go run ./internal/db/cmd/cachebench/main.go -db <scratch copy> -user <owner raw id>` on the branch
  build (copy made read-only, the bench works on its own copies; neither the live file nor the live
  workspace is opened).
- Bar: `mentions-cycle`, `linkscan-cycle`, `stats-new` encrypted ÷ plaintext ≤ 1.2 at `CacheCommand`.
  Also note `stats-new` at `CacheDaemon` and the Desktop's sidebar refresh by eye on Stage 2's signed
  scratch build with the encrypted copy (Stage 2 plan Task 18's scratch workspace route).
- The raw table goes to board target #1286 as a comment; the repo gets only pass/miss in Task 7.
- On a miss: stop, report the row; the contingency (D3) is planned with the owner, not improvised.

## Task 7: docs and the gate

Depends on: Task 6.

Files: `docs/features/db-encryption.md` (`cache_size`: the verdict, that mentions and linkscan are
judged on their incremental production shapes, the channel-stats rewrite and its fallback),
`docs/features/README.md` (summary line: the new index and #1286 met), the spec's §6 ordering
paragraph gets a dated note that #1286 is met (no rule changes), `docs/inventory/search-indexes.md`
changelog line (channel stats now reads `messages_fts`; SEARCHIDX-01 unchanged). No guide page: nothing
user-facing changes.

Gate (controller): `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`,
`scripts/leak-check.sh` over the branch, then merge into the umbrella per CLAUDE.md.

## Decisions

- **D1. Mentions and linkscan get no new watermark.** They already read only rows past a persisted
  watermark; the plan re-measures their production shapes and pins equivalence. *If refused* (the
  owner wants the Stage 1 full-scan shapes under 1.2×): not reachable without raising `cache_size`,
  which §5.5 forbids; the owner would have to choose between raising the cache and dropping those rows
  from the bar.
- **D2. The 1.2× reference is the same build's plaintext copy at 64 MiB** (the target's wording), not
  Stage 1's modernc column (§5.5's wording). *If refused:* the verdict compares to the modernc column;
  the rewrite still applies, but a pass is less likely and Task 6 may need the contingency.
- **D3. Channel stats: covering index plus a search-index prefilter, no maintained aggregate.**
  *If refused,* or if Task 6 misses the bar: a per-`(channel_id, user_id)` aggregate table kept by
  triggers on `messages` plus a mention table, with a migration that fills it — more write cost and a
  reset path; planned as a follow-up with the owner.
- **D4. One new index on `messages`** (`idx_messages_channel_user_live`): one more index entry per
  stored message, the file grows by a small fraction. *If refused:* the counts part keeps reading the
  table and channel stats will likely miss the bar; D3's contingency is then the only route.
- **D5. Today's edit limits are pinned, not fixed:** an edit that adds a mention or a Confluence link
  to a message already past the watermark is not picked up (as before). *If refused* (the owner wants
  them picked up): a separate target, since it changes what the inbox and doc links show.

## User-visible changes

None. Channel stats, recommendations, the sidebar badge, inbox items and doc links show the same values
in the same order; only how many pages the queries read changes.
