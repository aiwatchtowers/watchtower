# Database encryption: the SQLCipher engine

Go and Swift both open the database through SQLCipher, pinned to the same version. Overview: [db-encryption.md](db-encryption.md).

## Go: `internal/sqlcipher`

- **A vendored fork of `mattn/go-sqlite3`**: its non-test files under upstream names and its `LICENSE`, with `sqlite3-binding.c`/`.h` and `sqlite3ext.h` replaced by the SQLCipher community amalgamation. The `database/sql` driver name stays `sqlite3`. Upstream's tests are not vendored; only our `wt_*_test.go` run.
- **`VERSION`** names the mattn, SQLCipher and SQLite versions, the sha256 of `sqlite3-binding.c` as committed, and one `patch <file>` line per patch of ours. `TestEngine_IsSQLCipher` checks the running engine against it, and the Desktop's engine test reads it.
- **The amalgamation** comes from `scripts/sqlcipher-amalgamation.sh <tag>`: it builds `sqlite3.c` from source, wraps it in mattn's guard, adds the `leak-check:allow` marker to one upstream line, applies `internal/sqlcipher/patches/*.patch` in name order (a patch that does not apply stops it) and rewrites `VERSION`. It never downloads a prebuilt binary, and its output is reproducible byte for byte.
- **Build flags** are in `wt_cgo.go`; `TestEngine_IsSQLCipher` checks them in `PRAGMA compile_options`. `SQLITE_TEMP_STORE=2` keeps temporary data in memory; `db compact` sets `temp_store = FILE` on its own connection ([db-compact.md](db-compact.md)).
- **Crypto:** CommonCrypto on macOS, OpenSSL (`-lcrypto`) on Linux.
- **No system `libsqlite3`, ever.** Two SQLite copies in one process break POSIX locks on the same file, so nothing links a system or Homebrew SQLite.
- **cgo only.** `wt_nocgo.go` stops a `CGO_ENABLED=0` build at compile time. There is no silent fallback to another engine.

### Behaviour we changed

Our code is in `wt_*.go`, or marked `// watchtower:` in the vendored files.

- **`Connector{Path, Params, Key}`** (`wt_connector.go`), used through `sql.OpenDB`. With a key it calls `sqlite3_key_v2` right after the open and before any PRAGMA or page read, then `PRAGMA cipher_compatibility = 4`. The key is raw (`sqlcipher.KeyLen`, 32 bytes, so no PBKDF2), never enters a DSN, and its buffers are zeroed after the call. A wrong or missing key on an encrypted file fails with `file is not a database`. A nil `Key` is mattn's open unchanged.
- **A read-only transaction stays deferred** (`sqlite3_sql.go`): `BeginTx` with `ReadOnly: true` issues plain `BEGIN` even under `_txlock=immediate`. Upstream ignores `TxOptions`, so every read would take the write lock (`TestEngine_ReadOnlyTxIsDeferred`, `TestTxLock_ReadOnlyTxDoesNotTakeWriteLock`).
- **A cancelled transaction keeps its connection** (`wt_session.go`): database/sql does that only for a driver that is a `SessionResetter` and a `Validator`. Without them an in-memory test database vanishes with its connection (`TestEngine_CancelledTxKeepsConnection`). A connection left inside a transaction is dropped (`TestEngine_ConnLeftInTxIsNotReused`).
- **Values on disk** (pinned by `TestDriverValueParity`): a `time.Time` argument binds as its `String()` text, and an empty BLOB scans as a nil `[]byte`. Existing files hold these forms, so do not change them. `Deserialize` marks the image `RESIZEABLE`, so a test clone can grow.
- **Patch 0001, VACUUM of a plaintext file with reserved bytes.** macOS's system SQLite writes 12 reserved bytes per page (header byte 20), and real installs carry them. Upstream's ATTACH then attaches a codec with no key, and VACUUM fails with `unable to open database`. The patch attaches one on reserved bytes only when the main database has a codec (`TestEngine_CompactPlaintextWithReservedBytes`). A keyed database's keyless ATTACH and `VACUUM INTO` still write encrypted copies (`TestEngine_KeyedCopiesStayEncrypted`).

## `internal/db` on this engine

- **DSN:** mattn's `_busy_timeout`, `_foreign_keys`, `_synchronous` and `_query_only`, plus `_txlock=immediate` and `mode=rw`.
- **Connectors:** `engineConnector(dsn)` builds the `sqlcipher.Connector`. `watchtower.db` handles go through `lockmetrics.Wrap`; sidecars (`OpenSidecar`) do not. `pragmaConnector` re-applies `SetBusyTimeout`/`SetReadOnly` on every new connection.
- **Errors:** `db.IsBusy`, `db.IsForeignKeyViolation` and the inbox's `isUniqueConflict` read `sqlcipher.Error`'s codes, not its text.
- **Lock metrics follow the engine's timing:** it steps a query's first row in `rows.Next`, not in `Query`, and reads the schema while it opens a connection. So a writing query is timed up to its first `Next`, and a busy error there or during the open is recorded. Details: [db-lock-metrics.md](db-lock-metrics.md).
- **Interrupted queries** leave their connection in the pool (`TestPragmasSurviveInterruptedQuery_Open` and its siblings drop it themselves).
- **Idle connections close after 30 s** (`idleCloseAfter`, for `Open` on a file, `OpenSidecar` and `OpenExisting*`). So an idle `watchtower mcp` server or a warm `ai session` holds no file handle and does not block `db compact` or the encryption step. `:memory:` handles and test clones never idle-close, since their data lives in the connection. The daemon opts out with `KeepConnectionWarm()`, to keep its page cache. Tests: `internal/db/idle_close_test.go`.

## Swift: the GRDB fork

- **Pin.** The Kit, the Desktop and the phone (`WatchtowerMobile/project.yml`) depend on `aiwatchtowers/GRDB.swift`, `exact: "7.11.1-sqlcipher.2"`: GRDB with its own SPM SQLCipher recipe, linked against `SQLCipher.swift` 4.19.0, plus `SQLITE_ENABLE_FTS5` and `SQLITE_HAS_CODEC`. SPM allows one GRDB identity in the graph, so all three change in one commit.
- **The fork's own patch.** SQLCipher is built without `SQLITE_ENABLE_API_ARMOR`, so a call on an already closed connection, which the system SQLite tolerates, would crash.
- **Framework embedding.** `SQLCipher.xcframework` is dynamic. The `embed-frameworks` block of `scripts/build-app.sh` copies every SwiftPM framework the binary loads through `@rpath` into the app's `Contents/Frameworks` folder, fails when one is missing and adds the rpath once. Frameworks are signed first, inside out. `scripts/tests/test-build-app-frameworks.sh` pins this. The phone embeds it through Xcode.
- **A keyed open:** `PRAGMA key`, `PRAGMA cipher_compatibility = 4` and the Desktop's `cache_size` in GRDB's `prepareDatabase` closure (`DatabaseManager.installKey`). The closure holds the key's hex text for the pool's life, because GRDB opens readers lazily.
- **The phone opens with no key.** It ships SQLCipher only because of the one-GRDB rule.
- **Engine tests.** `SQLCipherEngineTests` (Desktop `Tests/Core` and the Kit's `WatchtowerSyncTests`) assert the engine's versions, `ENABLE_FTS5` and `HAS_CODEC`, so GRDB never runs on the system library.

## The Go-Swift interop test

`WatchtowerDesktop/Tests/Core/SQLCipherInteropTests.swift` builds the test-only helper `internal/sqlcipher/cmd/interop` once per class (it never ships).

- `versions`: Go's `cipher_version` and `sqlite_version()` equal GRDB's; a mismatch fails every case.
- Keyed and plaintext round trips: Go writes a WAL file with an FTS pair like the app's, rebuilds the index and runs a `VACUUM`; GRDB's `DatabasePool` searches it with `bm25` and adds a table; Go reopens it, searches again and runs `integrity_check`. The keyed file has no plaintext header, and Go without the key gets `file is not a database`.
- Every helper process has a timeout and is killed and reaped in `tearDown`. With no Go toolchain the class skips, except under `WATCHTOWER_REQUIRE_GO=1` (the CI Swift jobs), where that is a failure.

## Upgrading the engine

Go and Swift move together.

1. `scripts/sqlcipher-amalgamation.sh v<new>`. A patch that no longer applies stops it and is rebased by hand. A new mattn tag means re-vendoring and re-applying the `// watchtower:` changes.
2. In the GRDB fork, rebase on the GRDB tag, bump `SQLCipher.swift` to the same version, tag `<grdb>-sqlcipher.<n>` (see the fork's README).
3. Move the pin in `WatchtowerKit/Package.swift`, `WatchtowerDesktop/Package.swift` and `WatchtowerMobile/project.yml` in one commit, resolve both packages, run `make mobile-gen`.
4. Update `pinnedCipherVersion`/`pinnedSQLiteVersion` in both `SQLCipherEngineTests`, and `THIRD_PARTY_NOTICES.md` (`scripts/tests/test-build-app-notices.sh` checks it against `VERSION`).
5. Run `go test ./internal/sqlcipher/... ./internal/db/...`, `make test-swift FILTER='SQLCipher'`, `make kit-test FILTER=SQLCipher` and `make test-scripts`.

**Patch 0001 is Go-only.** The Swift side links stock SQLCipher, so a keyless ATTACH or VACUUM of a plaintext file with reserved bytes succeeds in Go and fails in Swift. The Desktop never runs either. At each upgrade check both: does upstream still need the patch, and does the Desktop still never VACUUM or ATTACH.

## Build and CI

- The first build after a clean Go cache compiles the amalgamation (about 30 s).
- **Linux is a CI build** with OpenSSL: every Ubuntu job that compiles Go installs `libssl-dev`. CI runs the Go tests on Linux only, so they test the OpenSSL engine. The CommonCrypto engine that ships is built by the Swift Test job and fully tested only by `make test` on a Mac.
