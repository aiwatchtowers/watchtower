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
   `idx_messages_channel_user_live ON messages(channel_id, user_id, ts) WHERE is_deleted = 0`.
   It holds `ts`, not `ts_unix`: `ts_unix` is a generated column, and SQLite treats a query that reads
   a generated column as reading every column, so an index containing it can never be covering; the
   query takes `MAX` of the generated column's expression over `ts` instead.
   The inner aggregate groups by `(channel_id, user_id)` on that index only (`COUNT(*)`,
   `MAX(<ts_unix expression over ts>)`), then joins `users` once per pair (not per message) and folds to one row per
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
   superset. Readiness is the existing check, not a new one: Go's `messagesSearchPending`
   (`internal/db/fts_rebuild.go`; pending = `db_maintenance.fts_rebuild_pending` set **or** a
   not-yet-dropped `messages_fts_legacy` table), which `compact.go` and the fill already use. The Desktop
   has no implementation of it today (it only decodes `fts_rebuild_pending` from `db compact --check`
   JSON in `WatchtowerCore/Services/DatabaseCompactionStep.swift`), so Task 5 adds its Swift port,
   pinned to Go by shared cases. The only extra condition, composed with it, is that the raw owner id
   is `[A-Za-z0-9]+` (else the token argument does not hold).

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
- **Never the live install.** Tests use `t.TempDir()` databases and fixtures. Task 6's deciding run is
  on a synthetic database the controller generates; an optional confirmation on a copy the owner makes
  is read-only and the bench works on its own copy.
  Raw timings go to board target #1286, never the repo; the repo gets the verdict only.
- **Migrations per CLAUDE.md "Database & Migrations"** (Task 3): goose SQL file, `schema.sql` mirror,
  golden snapshot and the generated Swift test schema regenerated with
  `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- **Behavior inventory.** Read `docs/inventory/search-indexes.md` (SEARCHIDX-01: the mention subquery
  relies on rowid keying; nothing writes the index differently), `docs/inventory/inbox-pulse.md`
  (INBOX-09, the stored-time watermark: unchanged), `docs/inventory/source-deletions.md` (SRCDEL:
  tombstones; unchanged). No guard test is weakened; new tests are supporting tests.
- **The Desktop query is the one that counts.** `ChannelStatsQueries.fetchAll` (with its `ds` and
  `pending` digest subqueries) is the hot path; its SQL text lives once, in
  `internal/db/testdata/channel_stats_desktop.sql` and `channel_stats_desktop_fallback.sql`, which a
  Swift golden test compares with the strings the app runs and the bench embeds — the app, the tests
  and the bench cannot drift apart.
- **Go ↔ Swift dual path.** `GetChannelStats` and `ChannelStatsQueries.fetchAll` stay twins, pinned
  by one shared fixture (Task 4 writes it, Task 5 reads it), and `messagesSearchPending` and its Swift
  port by shared cases, like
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
  TEST-ONLY doc): exports the production SQL the bench must run, and embeds (`//go:embed`) the two
  Desktop channel-stats files from `internal/db/testdata/` (created in Task 5; until then the bench
  skips those rows with "not built yet").
- `internal/db/benchgen_testing.go` (new, same style): the synthetic database generator. No generator
  exists today (the seeded fixtures in `channel_stats_test.go`/`inbox_ingest_test.go` are a few rows),
  so this is new.
- `internal/doclinks/linkscan/shapes_testing.go` (new, same style).

Interfaces:

- `db.PendingMentionsStoredSQLForBench`, `db.ChannelStatsSQLForBench(ftsPrefilter bool) string` — the
  very constants/builders production uses (no copies); `db.DesktopChannelStatsSQLForBench(ftsPrefilter
  bool) string` — the embedded Desktop files, bound with the Desktop's argument order.
- `type BenchParams struct { Seed int64; Accounts, Channels, Users, Messages int; BotShare,
  MentionRate, LinkRate, TombstoneShare, ThreadShare float64; LongTextShare float64 }` and
  `func GenerateBenchDB(ctx context.Context, path string, p BenchParams) (ownerRawID string, err error)`:
  creates a plaintext database at `path` on the current schema (the plaintext route `internal/*` tests
  use: no key source installed), then inserts seeded rows through the normal tables so the FTS and
  `kb_dirty` triggers fire as in sync: namespaced channels/users over the accounts, a bot share with
  `is_bot` and some `is_bot_override` both ways, text from a seeded word list with a long tail (a share
  of multi-KB messages so rows spill to overflow pages, as real ones do), both mention forms of the
  owner and of prefix-colliding ids, Confluence-shaped links on an `example.com`/`acme` host, threads,
  tombstones, `synced_at` stamps rising with insertion, channel digests for the `ds`/`pending`
  subqueries, and one enabled Confluence source plus a site host so linkscan runs. Defaults make the
  `messages` table several times the 64 MiB cache, the size class in which Stage 2 missed the bar; every
  size is a flag, nothing is copied from an install.
- `linkscan.SlackScanQueryForBench` — `slackScanQuery`.
- Bench flags: `-synth` (generate with `GenerateBenchDB` into the work directory instead of `-db`; the
  generator's flags `-seed`, `-messages`, … pass through), `-user <raw id>` (with `-synth` the
  generator's owner; with `-db` given on the command line only), `-new <n>` (default 2000: rows a
  steady-state cycle sees). The rest is unchanged: a plaintext copy and its encrypted export
  (`db.ExportEncrypted` + `db.VerifyCopy`) of the same data, measured by the same build.
- New rows, measured plaintext and encrypted at each budget like the rest:
  - `mentions-cycle`: `pendingMentionsStoredSQL` with the watermark set to the stored time of the
    `n`-th newest row (`idx_messages_synced_at` order);
  - `mentions-first`: the same at now − `DefaultLookbackDays` (a fresh install's first cycle);
  - `linkscan-cycle`: `slackScanQuery` from cursor `MAX(rowid) − n`, batches of 1000 until short;
  - `stats-desktop`: the Desktop `fetchAll` SQL exactly as the app runs it (prefilter form), `ds` and
    `pending` subqueries included; `stats-desktop-fallback`: its fallback form (informational);
  - `stats-go`: the rewritten `GetChannelStats` (Task 4's builder, prefilter on);
  - the Stage 1 rows stay, relabelled "reference (Stage 1 shape, not run in production)".
- The verdict column: encrypted ÷ plaintext of the same row at `CacheCommand`, `≤ 1.2` passes, for
  `mentions-cycle`, `linkscan-cycle`, `stats-desktop` and `stats-go` (Decision D2). The `modernc` map
  is kept as an informational column.

Tests:

- `TestScanShapesForBench_AreProductionSQL` (`internal/db`): the exported strings are identical to the
  ones `FindPendingMentions`/`GetChannelStats` execute (compared through the builders, not retyped).
- `TestSlackScanQueryForBench_IsProductionSQL` (`internal/doclinks/linkscan`).
- `TestGenerateBenchDB_Deterministic`: two small runs with one seed give identical row counts and
  `messages` checksums; a different seed differs.
- `TestGenerateBenchDB_Shape`: a small run has every feature the scans depend on — both mention forms,
  a colliding id, tombstones, bots with overrides, links, digests, `messages_fts` row count equals the
  live non-empty messages, no `fts_rebuild_pending`, `quick_check` ok — and the file is plaintext.
- Smoke: `go run ./internal/db/cmd/cachebench/main.go -synth -messages 5000 -new 10` exits 0 and prints
  every new row. Manual, once, at the end of the task; not a CI test.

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

Files: `internal/db/migrations/00245_messages_channel_user_live.sql` (the next free number at merge
time; first planned as 00234), `internal/db/schema.sql` (next to the other `messages` indexes, with a one-line comment: channel
stats reads it), the regenerated golden and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`.

Interfaces:

- Up: `CREATE INDEX IF NOT EXISTS idx_messages_channel_user_live ON messages(channel_id, user_id, ts) WHERE is_deleted = 0;`
  (`ts`, not the generated `ts_unix`: an index containing a generated column cannot be covering; see
  Design, channel stats part 1.)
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
- `func mentionPrefilterOK(q queryRower, rawID string) (bool, error)` — `rawIDIsToken(rawID) && !pending`,
  where `pending` comes from the existing `messagesSearchPending(q)` (no copy of its logic). A missing
  `messages_fts` is not a separate case: the migrations always create it.
- `func rawIDIsToken(rawID string) bool` — `[A-Za-z0-9]+`.
- The FTS term is built from the raw id only (never user text), quoted as an FTS5 string.

Tests:

- `TestGetChannelStats_RewriteEqualsReference`: a seeded random fixture (fixed seed: 30 channels over
  two accounts, users with `is_bot`, `is_bot_override` both ways, `user_id = ''`, tombstones, both
  mention forms, a prefix-colliding id, mentions in another account's channels, a channel with no
  messages, an edited message whose mention is removed, a healed tombstone) — `GetChannelStats` equals
  the old query (kept verbatim in the test file as `referenceChannelStatsSQL`) row for row, compared
  after sorting by channel id.
- `TestGetChannelStats_FallbackWhenFTSPending`: `fts_rebuild_pending = '1'` and `messages_fts` emptied —
  the fallback query runs (asserted through a query seam or the plan) and the counts equal the reference.
- `TestGetChannelStats_FallbackWhenLegacyTablePresent`: no pending key, but a `messages_fts_legacy`
  table exists (the fill not finished) and `messages_fts` holds only part of the rows — the fallback
  runs and the counts equal the reference.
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
`WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/MessagesSearchState.swift` (new, the port),
`WatchtowerDesktop/Tests/ChannelStatsTests.swift` (or a new `ChannelStatsRewriteTests.swift`),
`WatchtowerDesktop/Tests/Core/MessagesSearchStateTests.swift`,
`internal/db/testdata/channel_stats_desktop.sql`, `channel_stats_desktop_fallback.sql` (new, written by
the Swift golden test's update mode), `internal/db/testdata/messages_search_pending_cases.json` (new,
written by a Go test with `-update`), `internal/db/fts_rebuild_test.go`.

Interfaces:

- `static func fetchAll(_ db: Database, currentUserID: String) throws -> [ChannelStat]` — unchanged
  signature and columns; the `ms` subquery replaced as in Task 4; the `ds` and `pending` digest
  subqueries unchanged.
- `static let sqlPrefilter: String`, `static let sqlFallback: String` (internal, so the golden test can
  read them) — the two forms; `fetchAll` picks one.
- `enum MessagesSearchState { static func pending(_ db: Database) throws -> Bool }` in `WatchtowerCore`
  — the Swift port of `messagesSearchPending`: the `fts_rebuild_pending` key **or** a
  `messages_fts_legacy` table. The prefilter runs when `!pending && rawIDIsToken(raw)`.

Tests:

- `testFetchAllRewriteEqualsReference`: the Task 4 fixture shape seeded through GRDB; equals the old
  SQL (kept verbatim in the test) row for row.
- `testFetchAllMatchesGoFixture`: reads `internal/db/testdata/channel_stats_cases.json` and checks the
  expected rows (the dual-path pin).
- `testFetchAllFallsBackWhenFTSPending`, `testFetchAllFallsBackWhenLegacyTablePresent` (legacy table,
  partial index → fallback, counts equal the reference), `testFetchAllFallsBackForNonAlnumID`.
- `testFetchAllSQLMatchesSharedFiles`: `sqlPrefilter`/`sqlFallback` equal the two `.sql` files byte for
  byte (an env var rewrites the files, like the other goldens); fails on any drift between the app and
  what the bench measures.
- `TestDesktopChannelStatsSQL_RunsOnSchema` (Go, `internal/db`): the embedded files prepare on the
  current schema and their `ms` columns equal `GetChannelStats` on the Task 4 fixture.
- `TestMessagesSearchPendingCases` (Go, writes the cases: no key/no legacy, key, legacy, both) and
  `testMessagesSearchStateMatchesGoCases` (Swift, reads them).
- `testFetchAllUsesCoveringIndex`: `EXPLAIN QUERY PLAN` as in Task 4; the `pending` subquery is a
  `SEARCH` on `idx_messages_channel_ts_unix`, not a `SCAN`.
- Existing `ChannelStatsTests`, `ChannelStatsTests+StopSyncing`, `SidebarCountsViewModelTests` pass.

Commands: `make test-swift FILTER='ChannelStats|SidebarCountsViewModel|MessagesSearchState'`,
`go test ./internal/db -run 'DesktopChannelStats|MessagesSearchPending'`, `make lint-swift`,
`make lint-diff`.
Contracts: none.

## Task 6: re-measure on a synthetic encrypted database

Depends on: Task 1, Task 2, Task 4, Task 5. Controller only; needs nothing from the owner.

- **Deciding run:** `go run ./internal/db/cmd/cachebench/main.go -synth -seed 1286` with the default
  (large) sizes, on the branch build. The bench generates the plaintext database, takes its encrypted
  export of the same data, and times both with the same build at `CacheCommand` (64 MiB). Run it twice
  (seeds 1286 and 1287); both must pass.
- **Bar:** `mentions-cycle`, `linkscan-cycle`, `stats-desktop`, `stats-go` encrypted ÷ plaintext ≤ 1.2
  at `CacheCommand`. `CacheDaemon` and the reference rows are recorded, not gated.
- **Optional confirmation on a real copy:** if the owner offers a copy (made with the app quit), the
  same command with `-db <scratch copy> -user <raw id on the command line>`; read-only, the bench works
  on its own copies. If the owner defers it, the synthetic result decides, and "re-measure on a copy of
  a real install" goes on the board as a release check for the umbrella PR.
- **If that release check misses the bar after the umbrella is in main:** the miss blocks the release
  that would ship the Stage 3 launch step (spec, "Ordering constraint (hard): #1286"), not the code
  already merged. Nothing is reverted: main reaches users only through a release the owner cuts.
  #1286 reopens with the missed row; the D3 fallback (trigger-maintained aggregate) is planned with the
  owner and lands in main before that release. The release-check target says this in its intent, so
  whoever cuts the release sees it.
- The raw tables go to board target #1286 as a comment; the repo gets only pass/miss in Task 7.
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
  owner wants the Stage 1 full-scan shapes themselves under 1.2×): this plan cannot meet that, because
  a whole-table `LIKE` over text that does not fit the cache stays slower encrypted and §5.5 forbids
  raising `cache_size`. The plan stops after Task 5 and the owner picks one: allow a larger cache for
  those handles (a spec change), or drop the Stage 1 shapes from the bar (= accept D1). Tasks 3–5 stand
  either way.
- **D2. The 1.2× reference is the same build's plaintext copy at 64 MiB** (the target's wording), not
  Stage 1's modernc column (§5.5's wording). *If refused:* Task 6 compares the encrypted rows to the
  modernc column, which was taken on a real install, so the synthetic run cannot decide: the deciding
  run then needs the owner's real copy (Task 6's optional step becomes required), and a miss there
  leads to D3's contingency. The code tasks are unchanged.
- **D3. Channel stats: covering index plus a search-index prefilter, no maintained aggregate.**
  *If refused,* or if Task 6 misses the bar: a per-`(channel_id, user_id)` aggregate table kept by
  triggers on `messages` plus a mention table, with a migration that fills it — more write cost and a
  reset path; planned as a follow-up with the owner.
- **D4. One new index on `messages`** (`idx_messages_channel_user_live` on `(channel_id, user_id, ts)`
  over the live rows; `ts`, not the generated `ts_unix`, which would keep it from being covering): one more index entry per
  stored message, the file grows by a small fraction. *If refused:* the counts part keeps reading the
  table and channel stats will likely miss the bar; D3's contingency is then the only route.
- **D5. Today's edit limits are pinned, not fixed:** an edit that adds a mention or a Confluence link
  to a message already past the watermark is not picked up (as before). *If refused* (the owner wants
  them picked up): a separate target, since it changes what the inbox and doc links show.

## User-visible changes

None. Channel stats, recommendations, the sidebar badge, inbox items and doc links show the same values
in the same order; only how many pages the queries read changes.
