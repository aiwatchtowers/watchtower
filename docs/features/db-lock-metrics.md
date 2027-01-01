# SQLite write-lock metrics

Every Watchtower process writes one shared SQLite file: the daemon, `watchtower mcp`, the workbench hooks, one-off CLI commands and the Mac app. When one of them holds the write lock too long, another fails with `SQLITE_BUSY`. This feature records slow write transactions and every busy error in one log, and `watchtower db lockstats` summarises it. It only measures: it adds no retry and changes no timeout.

Related: [no synchronous writes on the Desktop main thread](db-lock-metrics-desktop-writes.md).

## How it works

- **Busy timeouts differ per caller**: 5 s by default and on the Desktop, 1 s for session-record hooks, 500 ms for the ask guard, 30 s for owner writes. So one long hold breaks some callers and not others.
- **One log for every process**: one JSON object per line in `<workspace>/dblock.jsonl`, next to the database file. Go writes through `internal/db/lockmetrics`, the Desktop through `WatchtowerDesktop/Sources/WatchtowerCore/Database/DBLockMetrics.swift`. An in-memory database has no sink.
- **On by default, threshold 200 ms.** A `tx` or `exec` event is written only when its wait or its hold reaches the threshold. Every busy or locked error is written, whatever the threshold.
- **`WATCHTOWER_DBLOCK_THRESHOLD_MS`** overrides the threshold. Each process reads it once, the same way in Go and Swift: unset or empty is 200; an integer of 0 or more is that many ms (`0` records every write transaction); `off` in any case records nothing and takes no WAL sample; anything else is 200 and, in Go, a warning.
- **The sink is best effort.** `Record` never returns an error and never panics. A process logs the first sink failure and drops the later ones, so metrics can never break a database write. The Swift sink writes on its own serial queue, off the caller's thread.
- **Live numbers never go into the repository.**

## Event format

`Event` in `internal/db/lockmetrics/lockmetrics.go` is the contract; its JSON keys are shared with the Swift writer and the `db lockstats` reader — do not rename them. Zero values are omitted on both sides.

| Key | Meaning |
|---|---|
| `ts` | When the event was recorded (after COMMIT/ROLLBACK for a `tx`, when the error returned for a `busy`). UTC with exactly three fractional digits, `2026-10-15T10:00:00.123Z` — a strict fractional-seconds parser rejects Go's default encoding of a zero fraction, so both writers pin the layout. |
| `pid` | Writer's process id. |
| `proc` | Process role (below). |
| `kind` | `tx`, `exec`, `busy`, `pool_wait`, `wal`. |
| `wait_ms` | `tx`: time to take the write lock (the BEGIN IMMEDIATE, or a deferred Desktop transaction's whole first write statement, busy wait included). `busy`: how long the failing call waited before it returned the error — Go: the BEGIN, statement, COMMIT or ROLLBACK that failed; Desktop: the busy callback's measured wait. `pool_wait`: database/sql connection-pool wait since the previous sample. Never on an `exec`. |
| `hold_ms` | `tx`: a true hold — BEGIN done → COMMIT/ROLLBACK done (a deferred Desktop transaction: its first write done → COMMIT/ROLLBACK done). `exec`: **not a pure hold** — the autocommit statement's whole duration, which is its wait for the write lock and its hold together; the driver cannot split them, so an `exec` that queued 900 ms behind another writer shows `hold_ms` ≈ 900. `db lockstats` therefore reports `exec` apart and never names it a holder. |
| `site` | Who wrote. Go: the first stack frame outside the runtime, `database/sql`, the engine (`internal/sqlcipher`) and the wrapper, `watchtower/` cut (`internal/sync.(*Syncer).saveMessages`); a generic helper is followed by its caller (`internal/db.(*DB).WithTx <- internal/x.F`; the generic helpers are listed in `genericHelpers`: three `withTx` helpers and the pool connection's open). Desktop: `desktop:<table>` — the first table the transaction wrote — or `desktop:?`. |
| `err` | `busy`: `SQLITE_BUSY` / `SQLITE_LOCKED`, with the extended name when it differs (`SQLITE_BUSY_SNAPSHOT`). `wal`: a stat or checkpoint error. |
| `busy_timeout_ms` | `busy`: the connection's busy timeout at the time — Go tracks the DSN's `_busy_timeout=N` (a DSN without one reports the engine's 5000 ms default) and every later `PRAGMA busy_timeout=N`. |
| `wal_bytes` | `wal`: size of the `-wal` file (absent = 0 or none yet). |
| `checkpoint` | `wal`: `busy=N log=N ckpt=N`, the three columns of `PRAGMA wal_checkpoint(PASSIVE)`. |

### Process roles (`proc`)

Go sets the role once at start: `cmd/root.go` calls `roleFor` (`cmd/process_role.go`) before `Execute`, because the hook subcommands replace the root's `PersistentPreRunE`.

- `daemon` — `sync --daemon`; `mcp`; `desktop` — the Mac app.
- `hook:<subcommand>` — the hook commands in `hookCommands` (`workbench brief`, `check`, `ask-guard`, `session-state`, `watchman-guard`, `outside-touch`, `permission-wait`). A new hook subcommand belongs in that map.
- The generic `workbench hook <event>` is named after the event's own command. Its event is read as cobra reads positional arguments, flag values skipped. Both ask guard events are `hook:ask-guard`.
- `cli:browser` — every `watchtower browser …` command; `cli:<command path>` — everything else (`cli:sync`, `cli:workbench cleanup`); `cli` — the bare root.

## How Go measures

- **A wrapping connector.** `internal/db` opens every handle (`Open`, `OpenExisting`, `OpenExistingRW`, the schema upgrade) through `lockmetrics.Wrap(base, dsn)` (`internal/db/lockmetrics/driver.go`), around the engine's `sqlcipher.Connector`. Every DSN, pragma, error and transaction mode passes through unchanged. Sidecar files (`OpenSidecar`, `agentlog.db`) are not wrapped.
- **Pragmas survive a new connection.** database/sql opens a fresh connection when it drops a bad one or closes an idle one (30 s, see [db-encryption.md](db-encryption.md)). A pragma run once with `Exec` would be lost there. So `Open`'s pragmas ride in its DSN (`openDSN`), and `pragmaConnector` (`internal/db/db.go`) re-runs what `SetBusyTimeout` and `SetReadOnly` set on every new connection (`TestPragmasSurviveInterruptedQuery`). The schema upgrade's handle keeps its timeout in its own DSN.
- **`tx`**: a `BeginTx` that is not ReadOnly is the wait; BEGIN to COMMIT or ROLLBACK is the hold. The stack is captured as PCs at BEGIN and turned into names only when an event is written.
- **`exec`**: an autocommit `Exec`, or a `Query` that writes (`UPDATE … RETURNING`). Such a query is timed up to its first `rows.Next`, where SQLite does the write. Its transaction stays open until `rows.Close`, which is not timed.
- **`busy`**: any `SQLITE_BUSY` or `SQLITE_LOCKED` from BeginTx, Exec, Query (the first `rows.Next` included), Commit, Rollback or the connection's open, which reads the schema. It is read from `sqlcipher.Error`'s `Code` and `ExtendedCode`.
- **Read-only handles.** A connection whose DSN sets `query_only` (`OpenExisting`) never takes the write lock: only its busy errors are recorded. Dev-mode MCP opens through `Open` and calls `SetReadOnly()`, which the wrapper does not track. That is harmless: a write `Begin` on that handle is refused.
- **The sink points at a directory only after an open works**: after `Open`'s pragmas but before its migrations, so a slow migration is recorded; after the Ping of `OpenExisting*` and of the schema upgrade. A failed open never moves the process's sink.
- **No silent gap.** A connection or rows without one of the driver interfaces the wrapper forwards fails the open. The forwarded interfaces are checked at compile time.
- **Samples per sync cycle, daemon only.** `Daemon.sampleLockStats` calls `(*DB).SampleLockStats` (`internal/db/lockstats.go`), unless the context is cancelled. It writes a `pool_wait` event when database/sql's `WaitDuration` grew by 1 ms or more, and a `wal` event with the `-wal` size and a `PRAGMA wal_checkpoint(PASSIVE)`, which never blocks a writer. Writers of one Go process queue on the pool (`SetMaxOpenConns(1)`), not on SQLite: that is latency, never a busy.

## How the Desktop measures

- **The writer connection only.** `DBLockInstrumentation.install` (called in `DatabaseManager.swift`) gives GRDB's writer a **busy callback in place of `PRAGMA busy_timeout`**. It sleeps on SQLite's own default schedule (`SQLiteBusyWait`) within the same 5000 ms and records a `busy` with the measured wait when it gives up. It is in place from the connection's start, so the writer's own setup pragmas wait for a busy lock too. Readers keep the plain pragma and are not measured.
- **Transactions are traced.** `WriteTransactionTracker` times each statement from its start event to its profile event on its own clock (`DBLockClock`, which tests inject). It skips a trigger body's start event (`-- name`). A statement whose start event was taken by a nested one falls back to SQLite's own profile duration.
- **Immediate or exclusive BEGIN**: its duration is the wait, and the hold runs to COMMIT or ROLLBACK.
- **Deferred BEGIN** (GRDB runs one on the writer for every `ValueObservation` start and `isolated(readOnly:)`): measured from its first write statement. That statement's duration is the wait, and the hold starts when it ends, so no millisecond counts twice. A deferred transaction that never writes records nothing. `ROLLBACK TO` keeps the transaction open.
- **The busy callback sleeps on the calling thread**, so a synchronous write from the main actor freezes the app for up to 5 s. See [db-lock-metrics-desktop-writes.md](db-lock-metrics-desktop-writes.md).

## The log file: a Go-Swift dual path

The write protocol is spelled out in the `internal/db/lockmetrics` package doc, and `DBLockMetrics.swift` follows it. **Both writers must change together**: a key, the `ts` layout, the cap, the file names or the rotation rule changed on one side only corrupts or loses the other side's lines.

- One line = one JSON object + `\n`, written with a single `write()` on a file opened `O_APPEND|O_CREAT|O_WRONLY`, mode 0600, so concurrent processes never interleave.
- A writer keeps the file open, stats the path before each write and re-opens when the path is gone or names another inode (another process rotated it).
- Past 10 MB (`MaxFileBytes`) a writer takes a **non-blocking** exclusive `flock` on the sidecar `dblock.jsonl.lock` (0600, same directory, never deleted). Holding it, it re-stats the path and renames it to `dblock.jsonl.1` (replacing the previous generation) only if the path is still the inode it saw over the cap and still over the cap. A writer that cannot get the lock skips rotation and just appends. The re-check under the lock keeps a second rotator from moving a fresh, small file over the generation the first just rotated. So at most ~20 MB of history survives.

## What is not measured

Known gaps:

- A prepared statement's `Exec` outside a transaction (Go) — the repo prepares only inside transactions, which the `tx` event covers.
- A busy error from a `rows.Next` after the first one (a WAL read step) — only a query's first step is seen.
- A Go autocommit statement starting with `WITH` is treated as a read (a CTE almost always is), so a `WITH … INSERT` outside a transaction is not timed; its busy error still is.
- Desktop autocommit writes (a write outside a transaction) — the tracker only sees transactions. Their busy errors are still recorded by the busy callback.
- A Desktop `WITH … INSERT` is not recognised as a write: in an immediate transaction the site falls back to `desktop:?`; in a deferred transaction it never starts the hold, so no line.
- A Desktop `busy` always names `desktop:?`: the busy callback does not know the statement.
- Desktop readers, a Go `query_only` connection's and ReadOnly transactions' timings, and holds under the threshold — so a `busy` with no recorded holder means no *slow* holder was logged, not that nobody held the lock.
- `pool_wait` and `wal` come from the daemon only.
- A busy error during a Go process's first open, before its sink is configured (`Open`'s pragmas, `OpenExisting*`'s Ping).
- A Desktop busy returned without the busy callback (`SQLITE_BUSY_SNAPSHOT` on a deferred read-then-write upgrade fails at once) is never recorded.
- How an `exec`'s duration splits into wait and hold.
- Time `Open` spends waiting on `<db>.migrate.lock` (the cross-process flock around pending migrations) — a file lock, not SQLite's; a wait past 2 minutes fails with `db.ErrMigrationInProgress`.

## `watchtower db lockstats`

`watchtower db lockstats [--since 24h] [--json]` (`cmd/db_lockstats.go`, `internal/lockstats`) reads `dblock.jsonl.1` then `dblock.jsonl` of the active workspace and summarises the events with `ts` in `[now − since, now]` (`--since` must be positive; default 24 h). With neither file it prints `no lock events recorded yet (<path>)` and exits 0. A line that is not a JSON object, has no `ts` or names an unknown kind is counted as malformed and skipped (a writer may be mid-append; a future writer may add kinds). Events are re-sorted by `ts`, since two files and several processes are not globally ordered.

`--json` keys are pinned by `TestReport_JSONKeysPinned` — add, never rename:

- `window` — `from`, `to`, `since_seconds`, `events` (inside the window), `files` (the files read).
- `malformed` — skipped lines.
- `sites[]` — slow `tx` per site across processes, by total hold: `site`, `count`, `total_hold_ms`, `max_hold_ms`, `max_wait_ms`, `over_1s`, `over_5s`. Only `tx` events: an `exec`'s duration is not a pure hold. A missing site is `(unknown)`.
- `exec_sites[]` — slow autocommit writes (`exec`) per site, by total duration: `site`, `count`, `total_ms`, `max_ms` — wait+hold combined, never summed with `sites[]`.
- `busy[]` — busy errors per process role and site: `proc`, `site`, `count`, `busy_timeouts_ms` (distinct, ascending), `errs` (distinct, ascending).
- `busy_holders[]` — each busy error (`ts`, `pid`, `proc`, `site`, `err`, `wait_ms`, `busy_timeout_ms`) with what other pids did during its wait:
  - `holders[]` — slow `tx` only: `ts` (when the hold ended), `pid`, `proc`, `kind`, `site`, `hold_ms`.
  - `execs[]` — slow autocommit writes: `ts`, `pid`, `proc`, `site`, `ms` (wait and hold together, so possibly waiters themselves).
  - Overlap: a hold ran `[ts − hold_ms, ts]`; a busy waited `[ts − wait_ms, ts]`, or `[ts − busy_timeout_ms, ts]` when it recorded no `wait_ms`.
- `wal` — `samples`, `min_bytes`, `median_bytes`, `max_bytes`, `checkpoints`, `checkpoint_busy` (busy ≠ 0), `checkpoint_incomplete` (ckpt < log), `checkpoint_unparsed`, `last_checkpoint`.
- `pool_wait[]` — per role: `proc`, `count`, `total_wait_ms`, `max_wait_ms`.
- `procs[]` — per role: `proc`, `last_ts` (its newest event in the files read, whatever `--since`), `events` (inside the window).

The text form prints the same sections as tables, capped at 15 sites per site table and the latest 20 busy errors (`--json` has every row). Nested keys are pinned too.

**Reading the report.**
- *Slow write transactions* answers "who holds the lock": only transactions, whose hold is a true hold. A high `total_hold_ms` is the site that costs everyone the most; `over_1s` is the count that can fail a session-record hook (1 s budget) by itself, `over_5s` the count that can fail a default-budget caller. A high `max_wait_ms` with a short hold means the site queues behind someone else.
- *Slow autocommit writes* are a separate question: each duration is wait+hold, so a slow `exec` either held the lock that long or spent most of it queued behind a holder. Check *Who held the lock* around the same time before treating one as a culprit; an `exec` site that is slow only while a slow transaction runs is a waiter.
- *Busy errors* answers "who fails": a `hook:*` row next to `busy_timeouts_ms` of 1000 or 500 is a hook losing to its short budget; `SQLITE_BUSY_SNAPSHOT` means a deferred read-then-write transaction lost the upgrade (it should be `BEGIN IMMEDIATE`, see CLAUDE.md "Database & Migrations").
- *Who held the lock* pairs each failure with the transactions that held the lock during its wait. A busy that failed fast (`SQLITE_BUSY_SNAPSHOT`) names only what overlapped that instant. Overlapping autocommit writes are listed as "exec … wait+hold (may be a waiter)": evidence, not a culprit.
- "no recorded holder" means the holder was under the threshold, the Desktop wrote outside a transaction, or it took one of the unmeasured paths above. Lower `WATCHTOWER_DBLOCK_THRESHOLD_MS` in the processes involved to see more.
- *WAL size* growing with many `incomplete` checkpoints means a long reader or writer keeps the WAL from being reset; `busy` checkpoints mean one ran into a held lock.
- *Pool waits* are in-process queueing on the single connection: latency, never `SQLITE_BUSY`.
- *Last event per process* tells a quiet system from a dead sink: a role whose newest line is days old (or missing) either did not run, runs with `WATCHTOWER_DBLOCK_THRESHOLD_MS=off`, or cannot write the sink — "no Desktop rows" proves nothing about the Desktop's holds until its `last_ts` is recent. The daemon writes a `wal` line every cycle, so its `last_ts` should be minutes old.

