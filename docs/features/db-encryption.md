# Database encryption (board #603)

Design: `docs/superpowers/specs/2026-10-21-db-encryption-design.md` (approved 2026-10-21, ask #483, Q1–Q4 = (a)). Plan for Stage 1: `docs/superpowers/plans/2026-10-21-db-encryption-stage1.md`. Stage 2 (the key) and Stage 3 (one-time encryption of existing installs) have their own plans.

**No key yet: every file is plaintext.** Stage 1 only swaps the engine; Stage 2 (the key) is planned, its Keychain gate passed on 2026-12-12. Every Go process and every Swift app now opens SQLite through one SQLCipher-capable engine, and nothing on disk changes: `watchtower.db`, `agentlog.db` and every sidecar still start with `SQLite format 3`, and the system `sqlite3` still opens them.

## Stage 1 — engine

### Go: `internal/sqlcipher`

- **What it is.** A vendored fork of `mattn/go-sqlite3` **v1.14.52** (its non-test files with upstream names, its `LICENSE`, no `libsqlite3` build-tag files), with `sqlite3-binding.c`/`.h` and `sqlite3ext.h` replaced by the **SQLCipher v4.19.0 community amalgamation (SQLite 3.53.4)**. Import path `watchtower/internal/sqlcipher`; the registered driver name stays `sqlite3`. `modernc.org/sqlite` is gone from `go.mod`.
- **`VERSION`** holds `mattn/go-sqlite3 v1.14.52`, `sqlcipher v4.19.0`, `sqlite 3.53.4`, `sqlite3-binding.c sha256 <hex>` (the file as committed, patches included) and one `patch <file>` line per Watchtower patch. `TestEngine_IsSQLCipher` checks the running engine against it, and both Swift engine tests read it.
- **Amalgamation.** `scripts/sqlcipher-amalgamation.sh <tag>` clones `sqlcipher/sqlcipher` at the tag, builds `sqlite3.c` from source (`make sqlite3.c`, macOS's `tclsh`), wraps the files in mattn's `#ifndef USE_LIBSQLITE3` guard, adds the `leak-check:allow` marker to one upstream credit line, applies `internal/sqlcipher/patches/*.patch` in name order (a patch that does not apply stops the script), and rewrites `VERSION`. Regenerating v4.19.0 yields the committed files byte for byte. It never downloads a prebuilt binary.
- **Build flags** (`wt_cgo.go`): `SQLITE_HAS_CODEC`, `SQLITE_TEMP_STORE=2`, `SQLITE_ENABLE_FTS5`, `SQLITE_ENABLE_DBSTAT_VTAB`, `SQLITE_ENABLE_MATH_FUNCTIONS`, `SQLITE_ENABLE_STAT4`, `SQLITE_LIKE_DOESNT_MATCH_BLOBS`, `SQLITE_EXTRA_INIT=sqlcipher_extra_init`, `SQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown`, on top of mattn's own. `TestEngine_IsSQLCipher` checks them in `PRAGMA compile_options`, and `TestEngine_ModerncSQLParity` runs `ceil()` and a BLOB `LIKE`. `db compact` sets `temp_store = FILE` on its VACUUM connection ([db-compact.md](db-compact.md)).
- **Intentional differences from modernc's build.** modernc also compiled `GEOPOLY`, `SESSION`, `PREUPDATE_HOOK`, `RBU`, `SNAPSHOT`, `SOUNDEX`, `OFFSET_SQL_FUNC`, `COLUMN_METADATA`, `DBPAGE_VTAB`, `MEMORY_MANAGEMENT`, `UNLOCK_NOTIFY`, zlib and `DEFAULT_MEMSTATUS=0`. Nothing in the app uses them, so they stay out (mattn's tag files can add some). JSON is built into SQLite 3.53 either way, and RTREE comes from mattn's flags. Darwin uses CommonCrypto (`SQLCIPHER_CRYPTO_CC`, `-framework Security -framework CoreFoundation`). Linux uses OpenSSL (`SQLCIPHER_CRYPTO_OPENSSL`, `-lcrypto`).
- **No system `libsqlite3`, ever.** Two SQLite copies in one process break POSIX locks on the same file, so nothing links a system or Homebrew SQLite.
- **cgo only.** `wt_nocgo.go` stops a `CGO_ENABLED=0` build at compile time on the undefined `watchtower_needs_cgo_for_sqlcipher`. There is no silent fallback to another engine.
- **Upstream mattn tests are not vendored.** Only our `wt_*_test.go` files run.

**The three forked behaviours** (in `wt_*.go`, or marked `// watchtower:` in the vendored files):

1. **`Connector{Path, Params, Key func() ([]byte, error)}`** (`wt_connector.go`), used through `sql.OpenDB`. With a key, `open` calls `sqlite3_key_v2(db, "main", "x'<64 hex>'")` right after `sqlite3_open_v2` and before any PRAGMA or page read, then `PRAGMA cipher_compatibility = 4`. The key is raw (`sqlcipher.KeyLen` = 32 bytes, so SQLCipher runs no PBKDF2). It never enters a DSN string, and every buffer that held it is zeroed after the call. A wrong key or no key on an encrypted file fails with `file is not a database`. `Key == nil` (all of Stage 1) is mattn's open unchanged.
2. **A ReadOnly transaction stays deferred** (`sqlite3_sql.go`). `BeginTx` with `ReadOnly: true` issues plain `BEGIN` even under `_txlock=immediate`. Upstream ignores `TxOptions`, which would make every read transaction take the write lock (`TestEngine_ReadOnlyTxIsDeferred`, `TestTxLock_ReadOnlyTxDoesNotTakeWriteLock`).
3. **The cgo stop** above.

**Value patches** (`// watchtower:`), so what lands on disk is what modernc wrote, which `TestDriverValueParity` pins with every literal unchanged:

- a `time.Time` argument binds as its `String()` text, not mattn's own layout;
- an empty BLOB scans as a nil `[]byte`;
- `Deserialize` marks the image `RESIZEABLE`, so a test clone loaded from a snapshot can grow (`init_test_template.go` clones through `Serialize`/`Deserialize("main")`).

### `internal/db` and lock metrics

- **DSN.** modernc's `_pragma=busy_timeout(N)/foreign_keys/synchronous/query_only` became mattn's `_busy_timeout`, `_foreign_keys`, `_synchronous` and `_query_only`. `_txlock=immediate` and `mode=rw` stay. `TestOpen_PathWithQuestionMarkOpensThatFile` holds against mattn's split.
- **Connector shape.** `engineConnector(dsn)` builds a `sqlcipher.Connector` (no key). `watchtower.db` handles go through `lockmetrics.Wrap(base, dsn)`. Sidecars (`OpenSidecar`) are opened unwrapped. `pragmaConnector` still re-applies `SetBusyTimeout`/`SetReadOnly` on every new connection.
- **Errors.** `db.IsBusy`, `db.IsForeignKeyViolation` and the inbox's `isUniqueConflict` read `sqlcipher.Error`'s `Code`/`ExtendedCode`. SQLite's own message (`database is locked`) replaces modernc's `SQLITE_BUSY` suffix.
- **Lock metrics follow mattn's timing.** The engine steps a query's first row in `rows.Next`, not in `Query`, and reads the schema while it opens a connection. So the wrapper times a writing query up to its first `Next` and records a busy error there, and a busy error during the open is recorded as well. A connection or rows that lacks an interface the wrapper forwards fails the open, checked at compile time, instead of going unmeasured. A DSN with no busy timeout reports the engine's 5 s default. The stack-site filter skips `watchtower/internal/sqlcipher` frames. The pinned `Event` keys did not change. See [db-lock-metrics.md](db-lock-metrics.md).
- **Interrupted queries.** The engine keeps an interrupted connection in the pool where modernc's was replaced, so `TestPragmasSurviveInterruptedQuery` drops the pool's connection itself.
- **Cancelled transactions keep the connection.** database/sql keeps a connection whose transaction a cancelled context rolled back only when the driver is a `SessionResetter` and a `Validator`. modernc's was, mattn's is not, so the fork adds both (`wt_session.go`) and the lock metrics forward them. Without them an in-memory test database vanished with its connection. `TestEngine_CancelledTxKeepsConnection` pins it.

### Idle connections close after 30 s

`Open` (file paths), `OpenSidecar` and `OpenExisting*` set `SetConnMaxIdleTime(idleCloseAfter)` = 30 s. An idle `watchtower mcp` server, a warm `ai session` or any later long-lived process then holds no file handle, without a per-command list. `db compact` and the Stage 3 encryption step stop fighting them (compaction's D6 shrinks, see [db-compact.md](db-compact.md)). `pragmaConnector` brings the handle's pragmas back on the fresh connection. `:memory:` handles and the test clones never idle-close, because their data lives in the connection. **The daemon opts out**: `runSyncDaemon` (`cmd/sync.go`) calls `(*DB).KeepConnectionWarm()` on its `watchtower.db` handle, so its one connection keeps the page cache that Stage 2 sizes. Tests: `internal/db/idle_close_test.go`.

### VACUUM on a plaintext file

A plaintext file with **no reserved bytes per page** VACUUMs on the vendored engine: `TestEngine_VacuumPlaintext` (`internal/db/compact_engine_test.go`) pins it, and `TestCompact_PreservesRowids` holds.

**Patched (ask #494): a plaintext file with reserved bytes VACUUMs.** Found at the Stage 1 gate (2026-10-21): macOS's system SQLite writes 12 reserved bytes per page (header byte 20), and the files of real installs carry them. VACUUM attaches its temporary database without a key, and SQLCipher's ATTACH, given no key, attaches a codec whenever the main database has reserved bytes; with no key that codec attach fails, so `VACUUM` returns `unable to open database` (this is the spike's footnote). `db compact` on such an install fails and counts the failure, where modernc compacted the same copy in 557 ms. Our patch `internal/sqlcipher/patches/0001-attach-codec-on-reserve-only-when-main-has-codec.patch` changes that one condition in the amalgamation's ATTACH: the codec is attached on reserved bytes only when the main database has a codec (an encrypted main database keeps upstream behaviour: `TestEngine_KeyedCopiesStayEncrypted` pins that a keyed database's keyless ATTACH and `VACUUM INTO` write encrypted copies). `TestEngine_CompactPlaintextWithReservedBytes` pins it: a 12-reserved-byte plaintext file compacts with its rows intact, and the test fails on the unpatched amalgamation.

### Swift: the GRDB fork

- **Pin.** The Kit, the Desktop and the phone (`WatchtowerMobile/project.yml`) depend on `https://github.com/aiwatchtowers/GRDB.swift`, `exact: "7.11.1-sqlcipher.2"`: GRDB 7.11.1 with GRDB's own SPM SQLCipher recipe, linked against `SQLCipher.swift` pinned to exactly **4.19.0**, plus `SQLITE_ENABLE_FTS5` and `SQLITE_HAS_CODEC`. SPM allows one GRDB identity in the graph, so all three always change in one commit, and both `Package.resolved` files carry `SQLCipher.swift`.
- **Why `.2`.** SQLCipher is built without `SQLITE_ENABLE_API_ARMOR`, so a call on an already closed connection, which the system SQLite tolerates, crashed. Tag `.2` carries the fork's patch for it.
- **Framework embedding.** `SQLCipher.xcframework` is **dynamic**. `scripts/build-app.sh`'s `embed-frameworks` block copies every SwiftPM framework the binary loads through `@rpath` into `Contents/Frameworks/`, fails when one is missing, and adds the `@executable_path/../Frameworks` rpath once (`install_name_tool`, since a dependency cannot add linker flags). `app-codesign` signs the frameworks first, inside out: hardened runtime with our identity, or ad-hoc. `scripts/tests/test-build-app-frameworks.sh` pins the copy, the rpath and the signing order. The phone embeds it through Xcode.
- **Swift side of a keyed open** (Stage 2): `PRAGMA key = "x'<64 hex>'"`, then `PRAGMA cipher_compatibility = 4`, in `prepareDatabase`.
- **The phone never encrypts.** Its replica is E2E-sealed under iOS Data Protection. It ships SQLCipher only because of the one-GRDB rule, and opens with no key (spec §4.3).
- **Engine tests.** `SQLCipherEngineTests` (Desktop `Tests/Core`, and the Kit's `WatchtowerSyncTests` for the replica pool) assert `cipher_version` 4.19.0, `sqlite_version()` 3.53.4, `ENABLE_FTS5` and `HAS_CODEC`, so GRDB never runs on the system `libsqlite3`. The Desktop one also compares with `internal/sqlcipher/VERSION`.

### The Go↔Swift interop test

`WatchtowerDesktop/Tests/Core/SQLCipherInteropTests.swift` builds `internal/sqlcipher/cmd/interop` once per class. The helper is test-only, and `build-app.sh` builds only the repo root, so it never ships. It runs three cases:

- `versions`: Go's `cipher_version` and `sqlite_version()` equal GRDB's. A mismatch fails every case, and its message names both sides.
- Keyed (the fixed test key `x'00…01'`) and plaintext round trips:
  1. Go writes a WAL file: a `kb_chunks` + `kb_fts` pair shaped like the app's, 2 000 rows, an FTS `rebuild`, 200 transactions × 50 rows and a `VACUUM`.
  2. GRDB's `DatabasePool` runs `kb_fts MATCH … ORDER BY bm25(kb_fts)` and creates and fills a table.
  3. Go reopens the file, finds the table, gets FTS hits back and an `ok` from `integrity_check`.

  The keyed file has no plaintext header, and Go without the key gets `file is not a database`.

Every helper process has a timeout and is killed and reaped in `tearDown`. With no Go toolchain the class skips locally. The CI Swift Test steps (`ci.yml`, `release.yml`) set `WATCHTOWER_REQUIRE_GO=1`, which turns that skip into a failure.

### Upgrading the engine (lockstep)

Go and Swift move together, and the interop test is the gate:

**Patch 0001 is Go-only.** The Swift side links stock SQLCipher 4.19.0 without it, so the engines differ on a keyless ATTACH or VACUUM of a plaintext file with reserved bytes (Go succeeds, Swift fails `unable to open database`). The Desktop never VACUUMs or ATTACHes, so it does not matter today. An engine upgrade re-checks this: does upstream still need the patch, and does the Desktop still never VACUUM or ATTACH.

1. `scripts/sqlcipher-amalgamation.sh v<new>`. This regenerates the amalgamation and `VERSION`; a patch in `internal/sqlcipher/patches/` that no longer applies stops it and is rebased by hand. A new mattn tag means re-vendoring and re-applying the `// watchtower:` patches.
2. In the GRDB fork, rebase on the GRDB tag, bump `SQLCipher.swift` to the same SQLCipher version, and tag `<grdb>-sqlcipher.<n>` (see the fork's README).
3. Move the pin in `WatchtowerKit/Package.swift`, `WatchtowerDesktop/Package.swift` and `WatchtowerMobile/project.yml` in one commit, resolve both packages, and run `make mobile-gen`.
4. Update `pinnedCipherVersion`/`pinnedSQLiteVersion` in both `SQLCipherEngineTests`, and the versions in `THIRD_PARTY_NOTICES.md` (`scripts/tests/test-build-app-notices.sh` checks them against `VERSION`).
5. Run `go test ./internal/sqlcipher/... ./internal/db/...`, `make test-swift FILTER='SQLCipher'`, `make kit-test FILTER=SQLCipher` and `make test-scripts`.

### Build, CI and release

- **Local.** The first `go test` or build after a clean cache compiles the amalgamation (~30 s). After that the Go build cache keeps it, so never pass `-count=1` by reflex. `CGO_ENABLED=0` no longer builds.
- **Linux is a CI-only build** with OpenSSL. Every Ubuntu job that compiles Go installs `libssl-dev` explicitly (Guide Check, Go Lint, Go Test, the race shards, Code Index full grammars, and the release Go gate and race shards). While the owner's Mac serves CI (`scripts/ci-runner/README.md`), those jobs run on macOS instead and build the CommonCrypto engine that ships; the OpenSSL build is then checked by **Go Build (Linux)** (`go build` + `go vet`, always on ubuntu) and tested only by the release workflow.
- **`.goreleaser.yaml` is deleted.** It built `CGO_ENABLED=0` binaries, nothing called it, and its Homebrew tap does not exist. There is no Linux or Intel release binary.
- **Notices.** `THIRD_PARTY_NOTICES.md` § SQLite engine lists the mattn fork, the SQLCipher amalgamation, `SQLCipher.swift` and the GRDB fork, with the Zetetic licence text. `scripts/tests/test-build-app-notices.sh` checks that `VERSION`'s tags appear there.

### Stage 1 timings (copy of an install, 2026-10-21)

Copies of two installs on an Apple-silicon Mac, warm OS cache: S, 110 MB (current schema, no Slack messages, KB tables), and L, 546 MB (an older schema, 145k messages). modernc.org/sqlite v1.49.1 against the branch engine (plaintext, no key). A hook open is a fresh process: open, Ping, the goose scan and two hook-sized reads (26 runs, the first apart, then the median). Each query runs 7 times on one connection: the first run, then the median of the rest.

| Measurement | DB | modernc | new engine |
|---|---|---|---|
| Hook open, first / median | S | 24.3 / 3.9 ms | 6.2 / 3.4 ms |
| `messages_fts` MATCH top 50, warm | L | 0.41 ms | 0.24 ms |
| Inbox mentions `LIKE` scan, warm | L | 106 ms | 87 ms |
| linkscan `LIKE` scan, warm | L | 98 ms | 80 ms |
| Channel stats `GROUP BY`, warm | L | 147 ms | 110 ms |
| 1000 rowid point lookups, warm | L | 5.4 ms | 4.2 ms |
| KB search shape (`kb_fts` + 2 joins, bm25, snippet), first / warm | S | 47.4 / 2.9 ms | 4.7 / 1.7 ms |
| KB body `LIKE` scan, warm | S | 34 ms | 27 ms |
| KB aggregate by source, warm | S | 31 ms | 19 ms |
| `db compact --check --json`, whole command | S | 26.6 ms | 22.3 ms |
| `kb search`, whole command | S | 27.6 ms | 24.3 ms |
| `db compact --force` | S | 557 ms | failed before the reserved-bytes patch (above) |

Reads are 15–45 % faster, in line with the spike. With `PRAGMA cache_size = -65536` (64 MiB, Stage 2's planned value for one-off commands) the L full scans got slower on both engines (new engine: mentions 127 ms, linkscan 115 ms, channel stats 139 ms) because the 486 MB table does not fit and the larger cache only adds churn, while the S scans got faster (KB body LIKE 21 ms, KB aggregate 12.5 ms). Stage 2's §5.5 measurement on an encrypted copy decides the sizes.

## Stage 2 gate (G1–G5)

Spec §5.3: these run on a notarized throwaway probe (`spike/603-keychain-gate`, never merged) before any Stage 2 code. The owner's results go here.

The owner closed the check without running it on 2026-10-25 (ask #497, not a priority now). Stage 2 code stays parked until the gaps below are closed; whoever picks Stage 2 up runs them first.

**Contributor run, 2026-11-18, under another team's Developer ID.** The probe, signed with a Developer ID provisioning profile of a second team (own App ID, `keychain-access-groups = <TEAM>.*`), plus a probe command that adds, rewrites (`SecItemUpdate` after `errSecDuplicateItem`), reads and deletes a plain generic password with no Secure Enclave key — the shape of a stored token. G4 ran on notarized, stapled builds; the other rows ran on a build with the same signature and profile, not notarized. What it shows is macOS behaviour, not our team's profile.

| Check | What ran | Result |
|---|---|---|
| G1 | The helper CLI through the `bin/watchtower` symlink, from Terminal, from an agent's shell (a hook's parent) and from a temporary user launchd job | osstatus 0 every time, 1–18 ms, no dialog |
| G3, without the SE key | `Probe.app` writes the item and the helper CLI reads it; the CLI rewrites it and `Probe.app` reads it | the same SHA-256 on both sides, no dialog |
| G4 | 0.1.0 writes; a rebuilt, re-signed, re-notarized 0.1.1 (another version string in the binary) reads it, rewrites it, deletes it; the next read is -25300 | osstatus 0 for each, no dialog — the step the login-keychain check failed (`errSecInvalidOwnerEdit`, [go-hub.md](go-hub.md)) |
| G5 | Unsigned ad-hoc build: add, read, delete | -34018, -25300, -34018; nothing created in the login keychain |
| — | The same binary signed by the same team with no entitlements, as the CLI is signed today | -25300: the signature alone gives no access, the access group does |

Open after that run: **G2** (a read while the screen is locked), **G3 with the SE key** (the app's SE key used by the CLI), and the same run on our team's profile. All three closed by the owner team run below.

**Owner team run, 2026-12-12, under our team's Developer ID.** The spike probe, built by `probe/make-bundles.sh --sign developer-id --notarize` with our Developer ID provisioning profile for `<TEAM>.com.watchtower.desktop` (entitlements: that application identifier, the team id, `keychain-access-groups = <TEAM>.com.watchtower.desktop`). Both bundles (`Probe.app` as `com.watchtower.desktop`, its helper `Watchtower CLI.app` as `com.watchtower.desktop.cli`) were notarized and stapled; `spctl` reported "Notarized Developer ID". This run uses the Secure Enclave path: the app creates the SE key and stores the DB key wrapped by it, and the CLI unwraps it. No row had `prompt_suspected` (no Security call took 10 s or more) and no dialog appeared.

| Check | What ran | Result |
|---|---|---|
| G3, part 1 | `Probe.app` (started with `open`): `se-create`, then `wrap` | osstatus 0 for both (54 ms, 16 ms); `se-create`'s first lookup was -25300, as expected on a clean keychain |
| G1 + G3, part 2 | The helper CLI through the installed `bin/watchtower` symlink, `get` five times from an agent's shell (a hook's parent), then once through `launchctl asuser` | osstatus 0 each time, 11–20 ms; the SHA-256 matched `wrap`'s every time (steps: wrapped item read, SE key read, decrypt) |
| G4 | Rebuilt as 0.1.1, re-signed, re-notarized and stapled (the CDHash of both bundles changed); `get` from the installed helper and from `Probe.app` | osstatus 0 for both (41 ms, 20 ms), the same SHA-256. A `wrap` from 0.1.1 returned -25299 (`errSecDuplicateItem`): the new signature finds the old item. This probe has no update command, so the rewrite was not run; the owner's cleanup (delete) runs from the 0.1.1 helper |
| G5 | Unsigned ad-hoc build in a separate directory, never installed, run after the signed items existed: `get`, `wrap`, `wrap --add-only`, `se-create`, `get` | -25300, -25300 (no SE key visible), -34018, -34018, -25300, each in 25 ms or less, no dialog; nothing in the login keychain (`security find-generic-password` exit 44) |
| G2 | The helper CLI's detached `loop` (`get` every 5 s) while the owner locked the screen with ⌃⌘Q for about three minutes | 34 reads with `console_locked: true`, osstatus 0 each, the same SHA-256, at most 63 ms; no dialog after unlocking |
| G6 | Reverse of G3: after `cleanup`, the helper CLI runs `se-create` and `wrap`; `Probe.app` runs `get` three times | osstatus 0 each, the app's SHA-256 equals the CLI's, about 20 ms; no dialog |

So G1–G6 pass under our team's profile, and Stage 2 code is unparked. G7 (notarization with a symlinked `Contents/MacOS/watchtower`), G8 (the standalone `Watchtower CLI.app`) and G9 (the recovery phrase after Migration Assistant) need Stage 2's real bundles and are manual checks in the Stage 2 plan. The probe and its Keychain items were removed afterwards.

G5, partial (an agent run of the probe's unsigned ad-hoc build, 2026-10-21): without the keychain-access-groups entitlement a write fails at once with `errSecMissingEntitlement` (-34018) and a read returns `errSecItemNotFound` (-25300) — the same code as a key that really is gone. No item was created and no dialog appeared. So Stage 2 checks the entitlement directly at launch and never treats a not-found read as key loss on its own.
