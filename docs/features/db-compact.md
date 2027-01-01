# Database compaction and the search index fill at launch

SQLite never gives space back to the disk by itself: `auto_vacuum` is off, and a migration that shrinks rows in place leaves the file as large as before without even showing free pages. So at launch, between `db migrate` and opening its database, the app compacts the file with `VACUUM` when that is due, and finishes a pending rebuild of the message search index. It is not part of a migration, because the app ends `db migrate` after 30 s.

Specs: `docs/superpowers/specs/2026-10-18-db-compact-design.md` (compaction), `docs/superpowers/specs/2026-10-20-fts-rowid-design.md` (search index).

Go owns every rule (when, whether, how): `internal/db/compact.go`, `internal/db/fts_rebuild.go`, `cmd/db_compact.go`. The app runs the CLI and shows its state: `DatabaseCompactionStep` (WatchtowerCore), `AppState+DatabaseLaunch.swift`. There is no compaction while the app runs, on a schedule, in the daemon, or of `agentlog.db`.

## When it is due (`db compact --check`)

`db.CheckCompaction` only reads. It opens with `db.OpenExisting` (5 s busy timeout), so it never creates, migrates or writes. First match wins:

1. No `watchtower.db`: not due.
2. Migrations pending: not due, `schema_pending`.
3. Search index fill pending: due, `fts_rebuild`. It comes before the failure cap of compaction, so failed compactions never hold the fill back. After 3 failed launch fills under this CLI version the rules below apply instead, without rule 5; when none is due the reason is `fts_rebuild_gave_up`.
4. 3 failed compactions in a row under this CLI version: not due, `gave_up`.
5. A migration listed in `compactAfterMigrations` is applied and newer than `last_compacted_version`: due, `migration:<v>`.
6. Free pages take over 256 MiB **and** over a quarter of the file: due, `freelist`.

**A new migration that rewrites or deletes most of a big table adds its version to `compactAfterMigrations`**, so the next launch compacts once.

## Running it (`db compact`)

`watchtower db compact [--check | --if-due] [--force] [--json]`

- `--if-due` runs the check first and does nothing when not due. Without a flag the command compacts without the due check (`reason: "manual"`); a failing check does not stop it, and the daemon and disk rules still apply. The app always runs `--check`, then `--if-due`. `--check` with another flag is exit 1.
- **Daemon rule.** Refused while the daemon runs (`daemon.FindConfirmedProcess`, as `sync stop`). A live pid whose identity cannot be confirmed counts as running; a missing, stale or unreadable pid file does not, so a broken file never blocks every launch. `--force` overrides.
- **Disk rule.** Free space on the database's volume must be at least twice its size, checked before the database is opened. `--force` overrides. A temporary folder on another volume is not counted; a `VACUUM` that then runs out of space is an ordinary failure and loses nothing.
- **Open** with `db.OpenExistingRW` and a 30 s busy timeout, never `db.Open`: compaction must not finish a migration the app's 30 s limit cut short.
- **Run:** checkpoint, `VACUUM`, checkpoint, on one connection that first sets `PRAGMA temp_store = FILE`. The engine is built to keep temporary data in memory ([db-encryption.md](db-encryption.md)), and without this pragma the copy, as large as the file, would be in RAM (`TestCompact_VacuumRunsWithTempStoreFile`).
- `VACUUM` is atomic: SIGTERM, a crash or a power loss leaves the old content. A last checkpoint that is still busy sets `checkpoint_busy: true`; the file shrinks at a later checkpoint.
- **SIGTERM** ends the run as `interrupted` and records nothing. It takes effect while the copy is built, not during the copy back, so a skip may take a few seconds. An interrupt that races the commit can report `interrupted` for a compacted file; the next launch runs again at little cost.
- **Busy is not a failure.** Giving up on another process's lock is exit 1 and is not counted in the failure cap.

| Exit | `skipped` | Meaning |
|---|---|---|
| 0 | none or `not_due` | compacted, or nothing due |
| 1 | none | any other error, `error` says which |
| 2 | `disk` | not enough free disk |
| 3 | `daemon_running` | the daemon runs |
| 4 | `interrupted` | SIGTERM; the database is unchanged |
| 5 | `schema_pending` | run `watchtower db migrate` |

### JSON

The result is the **last** stdout line on every outcome, errors included (`CompactCheck`, `CompactResult`; `TestDBCompact_WireKeys` pins the keys). What the names do not say:

- `fts_rebuilt: true` means the fill is complete, also when another process completed it.
- A fill that is skipped or fails ends the run with its `skipped` or error and `reason: "fts_rebuild"`.
- A failed `--check` prints the run shape: `{"compacted":false,"error":"…"}`.
- `{"phase":"fts_rebuild"}` and `{"phase":"compact"}` lines come before the result; the app's `CompactionPhaseScanner` reads them and skips any other line.
- `db compact` has its own empty `PersistentPreRunE`, so the root command's config upgrade does not run and `--check` writes nothing at all.

## State: table `db_maintenance`

Key and value as text. Compaction keeps `last_compacted_version` and `compacted_at`, written in one transaction on success (never while a fill is pending, so no compaction is recorded over a half-built index), and `compact_failures` with `compact_failures_version`. The fill keeps `fts_rebuild_pending`, `fts_rebuild_cursor_messages`, and `fts_rebuild_failures` with `fts_rebuild_failures_version`. The encryption step keeps its counters there too.

**Failure caps.** Each counter belongs to a CLI version: a new app release starts it again at 1, a success removes it. So a lasting failure cannot cost time at every launch. A fill error is never counted as a compaction failure.

## The Desktop launch step (D5 of the spec)

Order (`AppState.migrateCompactOpen`): `db migrate`, the encryption step ([db-encryption.md](db-encryption.md)), the compaction step, opening the database, the daemon. A file the encryption step has just written counts as compacted. Try Again on the key screen runs a new encryption step; compaction runs once per launch. **The step never fails the launch.**

1. No database yet (a fresh install): silent. Any other path error is logged.
2. `--check` with a 30 s limit. A failure is logged and the launch goes on.
3. Due but short of disk: a notice with the sizes, and the launch goes on.
4. Due: stop the daemon through the daemon-start queue, so a start already running ends first; then `--if-due` with **no** time limit. The splash shows the phase, size and time. From 15 s **Skip for now** sends SIGTERM, then SIGKILL after 10 s (safe, `VACUUM` is atomic).
5. An exit code is taken as its meaning only when the line's `skipped` agrees; anything else is logged with stderr. Three failures show a notice that it will try again after the next update.

The notice shows once per launch in the main window, not in the tray. It shares one slot (`LaunchDatabaseNotice.current`): the daemon banner, then the encryption notices, then this one.

**Daemon starts are blocked** from before `db migrate` until the database is open (`AppState.daemonStartBlocked`). Every new path that starts or restarts the daemon must ask it, both when queued and when it runs. A refused restart sets `deferredRestartDuringLaunch`. After a good open, the launch's own start uses the current config. When the database does not open on a finished install, `restoreDaemonStoppedForCompaction` brings the daemon back: as a restart when one was refused, else as a start.

**Quit during the steps.** `terminateLaunchDatabaseStepsForQuit` runs before the daemon is stopped: every child gets SIGTERM, then SIGKILL after 3 s, and no later step or daemon start runs.

**Other processes.** MCP servers and session hooks that are still alive wait up to their busy timeout and may lose a write; the state hooks write the current state again on their next event. An idle database handle closes its connection after 30 s and blocks nothing. A CLI command the owner runs then may fail as busy. All accepted.

## Search index fill

`messages_fts` is keyed by the message's rowid (SEARCHIDX-01, [search-indexes.md](../inventory/search-indexes.md)). Migration 00147 created it empty, because filling it does not fit in 30 s, and renamed the old index to `messages_fts_legacy`. Until the fill ends, search misses older messages; the triggers index new and edited ones. Pending means `fts_rebuild_pending` is set **or** the legacy table exists (`TestMessagesSearchPending_States`). A database with no messages to index skips the fill.

`db.RebuildMessagesSearch`:

- **The legacy index goes first**, and the new one reuses its pages, so the file does not grow (`TestRebuildMessagesSearch_FileDoesNotGrow`) and 64 MiB of free disk is enough. Do not turn the order around: a rule based on the index size would leave a nearly full Mac without a fill forever. Nothing reads the legacy index.
- `--force` also overrides the 64 MiB rule.
- **A chunk** is one short write transaction: up to 5000 rows past the cursor, or 4 MiB of text. Rows the triggers already indexed are passed over; the cursor moves in the same transaction. Each chunk reads the pending state again, so a fill another process finished ends cleanly.
- 100 ms between chunks lets other writers in.
- A cancelled call rolls back one chunk; the next call resumes at the cursor.
- The end deletes the pending key, the cursor and the failure counter in one transaction.

**Two callers**

- **The launch step** (daemon stopped): drops the legacy table in one go, fills to the end, checks again, then compacts if due. The splash says "Updating search index" until the `compact` phase line. Skip leaves a partial fill.
- **The daemon** (`phaseMessagesSearchRebuild`, `internal/daemon/search_rebuild.go`): every sync cycle, at most 30 s, no AI, whatever the failure caps say. It passes `DrainLegacy`, which deletes the legacy tables in small parts first: one `DROP` of a large index would hold the write lock longer than a hook may wait. Too little disk is logged once, and again only after there was room.

During a drain `PRAGMA integrity_check` reports `malformed inverted index for FTS5 table main.messages_fts_legacy`. This is expected, not corruption; the table is dropped right after.

## Rowids must survive

`messages` and some other tables have no `INTEGER PRIMARY KEY`, and SQLite allows `VACUUM` to renumber such rowids, while saved cursors depend on them (`internal/doclinks/linkscan`, memory, the knowledge index, the search index). Our engine keeps them, and `TestCompact_PreservesRowids` pins it. **A new table with a rowid cursor must be added to `RowidTablesForTest`.** If the guard fails after an engine upgrade, do not relax it: keep the old engine, or make `Compact` reset those cursors.

## Tests

- Go: `go test ./internal/db -run 'TestCompact|TestCheckCompaction|TestRebuildMessagesSearch|TestMessagesSearchPending'`, `go test ./cmd -run 'TestDBCompact|TestDBMigrate'` (`TestDBMigrate_NeverCompacts` keeps `db migrate` inside its 30 s), `go test ./internal/daemon -run 'TestPhaseMessagesSearchRebuild|TestDaemon_RunSync_RebuildsSearchIndex'`.
- These tests change package-level variables (the disk reading, limits, chunk sizes, hooks), so they never use `t.Parallel`.
- Swift: `make test-swift FILTER='DatabaseCompactionStep|DatabaseCompactionLaunch|ProcessCompactionCLI|DaemonLaunchSequence'`.
