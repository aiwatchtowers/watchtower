# Database encryption (board #603)

Design: `docs/superpowers/specs/2026-10-21-db-encryption-design.md` (approved 2026-10-21, ask #483, Q1–Q4 = (a); Stage 2 questions O1–O9, ask #1227). Stage 3 (one-time encryption of existing installs, #1279): questions O11–O16 and refinements R1–R13 (spec §12.2, §13), ask #1282.

**New workspaces are encrypted, and an existing install is encrypted once, at the first launch of the app after the update ([Stage 3](#stage-3--existing-installs-as-built-board-1279)).** Stage 1 swapped the engine. Stage 2 adds the key: on macOS a new workspace's `watchtower.db` and `agentlog.db` are created encrypted with one per-workspace key bound to this Mac (a Secure Enclave key wraps it in the Keychain), or with a `dev` key file in an unsigned build. A file's header decides how it opens, for each new connection. Stage 3's launch step (`db encrypt`) exports a plaintext file to an encrypted copy, verifies it and swaps it in; a Mac without the app runs `watchtower db encrypt` by hand. Since #994 Linux and unsigned builds encrypt too, with a `dev` key file beside the database (on Linux the background sync encrypts an existing plaintext one at its start), and account sign-ins live sealed inside the database ([below](#sign-ins-in-the-database-994)). `sqlite3` cannot read an encrypted file: inspect one with `watchtower db shell` ([below](#watchtower-db-shell)). The phone and the hub sidecar stay unkeyed.

## Sign-ins in the database (#994)

Spec `docs/superpowers/specs/2026-12-25-tokens-in-db-design.md`. Account sign-ins left their `<kind>_<id>.json` files for the table `account_secrets` in `watchtower.db`.

- **What moved** (`internal/secretstore` kinds): `slack_token`, `google_token` (Calendar and Gmail share it), `google_credentials`, `jira_token`, `linear_token`, `imap_credentials`, `caldav_credentials`, `mcp_secret`, `jira_client`, `linear_client`, `outlook_client`. Stay files: AI provider keys `<provider>.key` (`internal/providers/apikey.go`), the chat connectors file (`internal/chat/connectors.go`), company bundles and the hub's files.
- **Sealing** (`internal/db/secrets.go`): AES-256-GCM under `HKDF-SHA256(database key, "watchtower/account-secrets/v1")`, kind and id bound as associated data; sealed on a plaintext database too. A read never creates a key, a write does (`ForNew`). Writes are full-synced.
- **One store.** Nothing writes a sign-in file; with no backend installed every call is an error. A value never reaches a log, an error text, argv or an unsealed column.
- **Errors.** `secretstore.ErrSignInAgain` (the saved value cannot be read: a lost or other key, a Mac folder's key where there is no Keychain) and `ErrUnavailable` (not now: a locked Keychain and the like; nothing changes).
- **Locks.** Each sign-in has a lock file under its old name plus `.lock`; a client record locks with the sign-in it serves. Refresh and removal hold it; a removal that cannot get it within a minute removes nothing (`cmd/signin_lock.go`).
- **The move** (`internal/secretstore/move.go`): at first use, and the daemon moves every old file at start (`MoveAll`, orphans too). The newer of file and row wins; the row is written and read back before the file is deleted; on any failure the file stays and its value is used (a newer row that cannot be read now is an error instead). A file an older running Watchtower writes later is imported. Old files are deleted, not overwritten.
- **A lost key loses the sign-ins** (Start fresh, Restore Unencrypted Copy, another Mac without the recovery phrase): sign in to each account again. With the phrase nothing is lost. A database restored from an older copy holds rotated tokens that no longer work.
- **Going back to an older version means signing in to each account again**: it looks for the files.
- **Moving to a new Mac** before the database is encrypted loses the sign-ins: a plaintext database has no recovery phrase. Let the encryption finish and make one.
- **Limits.** With a `dev` key (Linux, unsigned Mac) the key lies beside the database: the seal protects a copied database file, not a copied folder: a `dev`-key workspace copied whole opens elsewhere, sign-ins included (a `mac`-key one only on its Mac). It does not protect from a program running as the user. An existing Linux database stays readable, sign-ins apart, until the background sync encrypts it at its next start (or `watchtower db encrypt`). A backup of a Linux database needs `dbkey.dev` and `dbkey.json` with it.
- **Daemon.** It waits at start for a locked key, with a plaintext database too, because most accounts are wired once, at start.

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
- **Swift side of a keyed open** (Stage 2): `PRAGMA key = "x'<64 hex>'"`, then `PRAGMA cipher_compatibility = 4` and the Desktop's `cache_size`, in GRDB's `prepareDatabase` closure (`DatabaseManager.installKey`). The hex text is built once per pool and the closure holds it for the pool's life, because GRDB opens readers lazily: a second in-memory copy of the key the process already caches.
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
- **Linux is a CI-only build** with OpenSSL. Every Ubuntu job that compiles Go installs `libssl-dev` explicitly (Guide Check, Go Lint, Go Test, the race shards, Code Index full grammars, and the release Go gate and race shards). CI runs the Go tests on Linux only (`scripts/ci-runner/README.md`), so they test the OpenSSL engine; the CommonCrypto engine that ships is built by Swift Test (the CLI and the interop helper its interop tests run) and tested in full only by `make test` on a Mac.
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

Reads are 15–45 % faster, in line with the spike. With `PRAGMA cache_size = -65536` (64 MiB, Stage 2's planned value for one-off commands) the L full scans got slower on both engines (new engine: mentions 127 ms, linkscan 115 ms, channel stats 139 ms) because the 486 MB table does not fit and the larger cache only adds churn, while the S scans got faster (KB body LIKE 21 ms, KB aggregate 12.5 ms). Stage 2's §5.5 measurement on an encrypted copy kept the sizes ([`cache_size`](#cache_size) below).

## Stage 2 gate (G1–G5)

Spec §5.3: these run on a notarized throwaway probe (`spike/603-keychain-gate`, never merged) before any Stage 2 code. The owner's results go here.

The owner closed the check without running it on 2026-10-25 (ask #497, not a priority now). Stage 2 code stays parked until the gaps below are closed; whoever picks Stage 2 up runs them first.

**Contributor run, 2026-11-18, under another team's Developer ID.** The probe, signed with a Developer ID provisioning profile of a second team (own App ID, `keychain-access-groups = <TEAM>.*`), plus a probe command that adds, rewrites (`SecItemUpdate` after `errSecDuplicateItem`), reads and deletes a plain generic password with no Secure Enclave key — the shape of a stored token. G4 ran on notarized, stapled builds; the other rows ran on a build with the same signature and profile, not notarized. What it shows is macOS behaviour, not our team's profile.

| Check | What ran | Result |
|---|---|---|
| G1 | The helper CLI through the `bin/watchtower` symlink, from Terminal, from an agent's shell (a hook's parent) and from a temporary user launchd job | osstatus 0 every time, 1–18 ms, no dialog |
| G3, without the SE key | `Probe.app` writes the item and the helper CLI reads it; the CLI rewrites it and `Probe.app` reads it | the same SHA-256 on both sides, no dialog |
| G4 | 0.1.0 writes; a rebuilt, re-signed, re-notarized 0.1.1 (another version string in the binary) reads it, rewrites it, deletes it; the next read is -25300 | osstatus 0 for each, no dialog — the step the login-keychain check failed (`errSecInvalidOwnerEdit`, [go-hub-hosts.md](go-hub-hosts.md)) |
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

So G1–G6 pass under our team's profile, and Stage 2 code is unparked. G7 (notarization with a symlinked `Contents/MacOS/watchtower`), G8 (the standalone `Watchtower CLI.app`) and G9 (the recovery phrase after Migration Assistant) need Stage 2's real bundles and are manual checks. The probe and its Keychain items were removed afterwards.

G5, partial (an agent run of the probe's unsigned ad-hoc build, 2026-10-21): without the keychain-access-groups entitlement a write fails at once with `errSecMissingEntitlement` (-34018) and a read returns `errSecItemNotFound` (-25300) — the same code as a key that really is gone. No item was created and no dialog appeared. So Stage 2 checks the entitlement directly at launch and never treats a not-found read as key loss on its own.

## Stage 2 — the key (as built, board #1278)

Spec §5, §7, §8 (the header rule and the pending sidecar included). No goose migration: the key lives in files and the Keychain.

### `internal/dbkey`: kinds, items, files

- **Two kinds** (`dbkey.Kind`, the sidecar's `kind`), picked by `Store.Capability()` when a key is minted:
  - `mac`: darwin with the `com.apple.application-identifier` entitlement. The access group is that application identifier, read at run time from the process's own entitlement (`SecTaskCopyValueForEntitlement`), never a constant; no entitlement means no `SecItem*` call at all.
  - `dev`: darwin without it (`swift run`, `go run`, `go test`, an unsigned `make app-dev`, a Developer ID build without the profile), and every platform with no Keychain (Linux). The key is `<workspace>/dbkey.dev` (0600). Same encrypted code path, no Keychain.
  - Off darwin `dbkey.SystemKeychain()` is nil, so the kind is `dev` (#994, replacing O1 (a)). A `mac` sidecar copied there refuses with the §5.4 sentence beside an encrypted database, and is a lost key beside a plaintext one (`dbkey.ErrOtherPlatform`).
- **Keychain items** (`attrs.go`, `keychain_darwin.go`), both in the data protection keychain, `AfterFirstUnlockThisDeviceOnly`, never synchronizable:
  - the SE key: P-256, `kSecAttrTokenIDSecureEnclave`, tag `dbkey.SETagPrefix` + key id = `com.watchtower.dbkey.se.<key_id>`;
  - the wrapped key: a generic password, service `dbkey.Service` = `com.watchtower.dbkey`, account = key id, value = ECIES (`eciesEncryptionCofactorVariableIVX963SHA256AESGCM`) of the 32-byte key.
  - Every query sets `kSecUseDataProtectionKeychain` and `kSecUseAuthenticationUIFail`: the Keychain is never asked to prompt. There is no login-keychain code path.
- **Files in the workspace**: `dbkey.json` (the sidecar: `format` 1, `key_id` 32 hex, `kind`, `created_at`, optional `restored_at`; 0600, no secret), `dbkey.json.pending`, `dbkey.lock` (the flock), `dbkey.dev`, `dbkey.recovery`.
- **Reading `dbkey.dev`** (#994, D9; `readDevKey`, `internal/dbkey/dev.go`): opened with `O_NOFOLLOW|O_NONBLOCK`; a symlink, a socket, anything that is not a regular file, or any permission for group or others (`mode & 077`) is `dbkey.ErrKeyFileExposed` (code `key_file_exposed`). It is not key loss: nothing offers Start fresh. Swift's `DatabaseKeyStore` checks the same.
- **One key per workspace** for both files; the process caches each loaded key per directory for its life (`Store.Existing` hands out a fresh copy every call; the engine zeroes it after `sqlite3_key_v2`).
- **Named failures** (`errors.go`), surfaced through `errors.Is` by every opener: `ErrLocked` (`errSecInteractionNotAllowed`, before the first login after boot), `ErrKeyMissing` (no item, no SE key, a blob another Secure Enclave wrapped, or an encrypted file with no sidecar), `ErrNoEntitlement` (its text is the §5.4 sentence), `ErrSidecarCorrupt`, `ErrKeychain` (any other status; `*OSStatusError` unwraps to it), `ErrKeyFileExposed` (above), `ErrUnsupported`, `ErrCreateBusy` (the `dbkey.lock` wait, 10 s, ran out), plus `db.ErrWrongKey` (a key that loads but meets `SQLITE_NOTADB`) and `db.ErrNoKeySource` (an encrypted file in a process that installed no key source). An unknown error is never read as key loss: only `ErrUnwrapRejected` (wrapped in `ErrKeyMissing`) and `errSecItemNotFound` are. G5's lesson stands: an unentitled read returns `errSecItemNotFound`, which is why the entitlement is checked before any Keychain call.

### Creating a key: the pending sidecar

Only Go creates keys (`workspace init`, `db migrate`, any creating `db.Open`), under the `dbkey.lock` flock, re-reading after taking it, so two racing processes never mint two keys. `Store.ForNew` mints in this order: for `dev`, set a `dbkey.dev` that has no `dbkey.json` aside as `dbkey.dev.stale-<stamp>` (it may be the last copy of a key); write `dbkey.json.pending` (key id and kind); create the SE key, wrap and add the item (or, for `dev`, write the new file and read it back), then rename the pending file to `dbkey.json` (`Pending.Commit`, directory fsynced). `Store.Mint` + `Pending.Commit` are the same steps split for Stage 3. Every crash state is read from the workspace's files, never from a Keychain search (every workspace on the Mac has its own item in the group):

| Found under the lock, no `dbkey.json` | `ForNew` does |
|---|---|
| no pending file | mints |
| a torn pending file (does not parse; written before any item) | drops it, mints |
| a pending file whose key loads | promotes it (`Commit`) |
| a pending file whose key is gone, no encrypted database | deletes the leftover SE key and item, drops it, mints |
| a pending file whose key is gone, an encrypted database present | `ErrKeyMissing`; nothing deleted |
| a pending file, Keychain `ErrLocked` or `ErrNoEntitlement` | returns that error; nothing deleted, no mint (a `dev` key is never minted over a `mac` pending file) |

A `dbkey.json` whose key is missing or damaged, or a `mac` one on a platform with no Keychain, **with no encrypted database beside it** (a crashed onboarding, a deleted folder, a plaintext workspace brought to another machine) is set aside as `dbkey.json.stale-<UTC stamp>`, its `dbkey.recovery` and `dbkey.dev` with it, and a new key is minted; only the sign-ins sealed under the old key go with it. A `dbkey.json.pending` beside it is looked at before any file moves: a key that loads is used instead of a new one (its `dbkey.dev` stays), and one that cannot be read now fails the call with every file in place. Beside an encrypted `watchtower.db` or `agentlog.db` the answer is `ErrKeyMissing`, with no `dbkey.json` too: no process ever creates a new key while an encrypted database exists. Any other failure (locked, no entitlement, an exposed key file) leaves everything as it is, so a dev build never takes over a signed workspace.

### `db.KeySource` and the header rule

- `internal/dbfile` (leaf, no cgo) holds the one rule: `Classify` reads at most 16 bytes. `SQLite format 3\0` is plaintext; any other non-empty file is encrypted; a missing or zero-byte file is new. The header decides, the sidecar names the provider.
- `db.KeySource{Existing(dir), ForNew(dir)}`, installed once per process by `db.SetKeySource`. `cmd` installs `dbkey.Store` in `cobra.OnInitialize` (`wireKeySource`, before `wireAIConsent`), so commands whose own `PersistentPreRunE` replaces the root's (`db compact`, `diagnostics`, `mcp`, the hooks) get it too. `internal/*` tests never install one and stay plaintext.
- Openers: a plaintext file opens unkeyed; an encrypted file gets a connector `Key` func that asks `Existing` on every new connection (no source: `ErrNoKeySource`); an absent file asks `ForNew` only on a creating open. `OpenSidecar(path, migrations, db.Keyed())` keys `agentlog.db` by the same rule, except that a new `agentlog.db` beside a plaintext `watchtower.db` is created plaintext, so Stage 3 encrypts both together. `internal/hub/state` stays unkeyed. `db.VerifyKey(path, key)` opens a private read-only connection (the unlock's proof before writing anything); `(*DB).Keyed()` says whether a handle has a key.
- **Swift** (`WatchtowerCore/Database/Key/`): `DatabaseFileState` (the same header rule; like Go's `dbfile.Classify`, `classify` reads through a descriptor kept open per file for the app's life, because closing one would drop the pool's SQLite locks and let `db encrypt` take the file under it; `classifyTransient` reads the `.encrypting` temp and keeps nothing), `DatabaseKeySidecar`, `DatabaseKeyStore.key(forDatabaseAt:)` (nil for a plaintext file; for a `mac` sidecar the entitlement is checked first; `errSecMissingEntitlement` is `.notThisBuild`, any other unnamed status `.keychain`, an unwrapped key that is not 32 bytes `.keychain`, never `.keyMissing`), on its own pure query builders (data protection + UIFail; the Kit's backend is not used). The Desktop only reads keys; it never mints, wraps or writes an item.

### Who sees which failure

Each key failure has one sentence, the same for every command (`cmd/dbkey_errors.go`; `cmd/testdata/dbkey/key_error_sentences.json` pins them by sentinel name, and the Desktop's `DatabaseKeyCopySentenceTests` read that file). A key that is a file has its own sentence when `dbkey.dev` is gone (`dbkey.ErrKeyFileMissing`, an `ErrKeyMissing` with the same `key_missing` code): it has no recovery phrase to offer. Only `ErrKeyMissing`, `ErrWrongKey` and (Stage 3, O15) `db.ErrDatabaseDamaged` offer **Start fresh**; every other error leaves the database alone. Stage 3's unfinished encryption never does, whatever the key error ([below](#the-desktop-splash-notices-the-done-notice-and-the-key-screen)).

| Caller | Locked | Key missing / wrong key / damaged database | No entitlement, Keychain error, damaged sidecar, busy, no key source |
|---|---|---|---|
| Daemon (`sync --daemon`) | waits: retries the open (and a schema upgrade the root deferred) every 30 s, one log line, one more when the key comes, until stopped (a clean exit); `daemon.pid` is written before the wait; on a plaintext database it waits the same way for the key that seals the sign-ins (`account_secrets`, #994) | logs the sentence and a restart hint to `watchtower.log` (`daemonKeyStopHint`: on a Mac "run `watchtower service install`, or open the Watchtower app", O14), exits 0 (launchd stops relaunching) | no entitlement, no key source: as key missing; the others (an exposed key file among them) log the sentence and exit 1 |
| One-off commands, `watchtower mcp` | exit 1 with the sentence (`printFinalError`) | same | same |
| Hooks | fail open per their contracts; the workbench brief says "is unavailable: <sentence>" | same | same |
| `watchtower diagnostics` | `unknown (database unreadable: key (locked))` | `key (key_missing)` / `key (wrong_key)` / `key (damaged)` | `key (<code>)`: `no_entitlement`, `keychain`, `sidecar_corrupt`, `create_busy`, `no_key_source` (DIAG-01, ask #1256) |
| Desktop | key screen, "not available yet", **Try Again** | key screen with the recovery variants (below) | key screen: the §5.4 sentence with **Quit**, or "couldn't read its database key" with **Try Again** |

**An exposed key file** (`key_file_exposed`) has one sentence (`cmd/dbkey_errors.go`) that names `chmod 600` and, if that does not help, a disk that keeps no file permissions. The daemon exits 1, so systemd's `Restart=on-failure` starts it again and it works after the `chmod`; it does so beside a plaintext database too, and the encryption step stays out of it. The Desktop's key screen shows the sentence with **Try Again**, **Report a Problem…**, **Quit**.

**Refusals by file state, not by key** (#994). An orphan original (D10: `watchtower.db` or `agentlog.db` missing or empty beside a plaintext `<file>.encrypting`, `db.ErrOrphanTemp`): every open refuses to create a database and names both files, on Linux and on a Mac. For `watchtower.db` the daemon exits 1; for `agentlog.db` it goes on without agent analytics and logs the sentence, and an old `watchtower.db` stays unencrypted until `agentlog.db` is back (the encryption refuses both). Two plaintext files (D13) stop only the encryption; the database opens.

### `cache_size`

`db.CacheBudget` (`internal/db/cache.go`) applies only to a keyed handle; a plaintext handle keeps the engine's default whatever its budget.

| Connection | Budget |
|---|---|
| Daemon's warm connection (`SetCacheBudget(CacheDaemon)` in `runSyncDaemon`) | the file's size, clamped to 64–512 MiB, read when each connection opens |
| `watchtower mcp` and one-off commands (`Open`'s default for a keyed handle, `CacheCommand`) | 64 MiB |
| Hooks and point reads (`OpenExisting*`) | the engine default (2000 KiB) |
| Desktop GRDB writer and each reader (`prepareDatabase`, `DatabaseCacheSize.desktopKiB`) | 64 MiB |
| `agentlog.db` | the engine default (no budget) |

**Measurement (Task 16, spec §5.5).** `internal/db/cmd/cachebench` copies a database read-only, exports it encrypted through `db.ExportEncrypted` + `db.VerifyCopy`, and times the hot scans plaintext and encrypted at each budget. Run on a copy of an install, never the live file; the raw timings are on the board, not here. **Verdict: sizes kept.** The bar (the inbox-mentions, linkscan and channel-stats `LIKE`/`GROUP BY` scans within 1.2× of Stage 1's modernc numbers) is missed on the encrypted full scans at 64 MiB; per spec the cache is not raised further, and making those scans incremental is a follow-up (#1286).

**Re-measured after #1286 (2026-12-19).** The bar is judged on the shapes production runs, against the same build's plaintext copy at 64 MiB (`CacheCommand`), on a synthetic database the bench generates (`cachebench -synth`; two seeds) and its encrypted export:

- **Inbox mentions and linkscan** keep no new state: they already read only rows past a persisted watermark (the inbox watermark by stored time, the linkscan rowid cursor), so the bench times those incremental cycles (`mentions-cycle`, `linkscan-cycle`), not a whole-table `LIKE`. Tests pin that a run in steps equals one pass over the same final data, and pin today's limits: an edit that adds a mention or a Confluence link to a message already past the watermark is not picked up.
- **Channel stats** (Go `GetChannelStats`, Desktop `ChannelStatsQueries.fetchAll`) read no message text for the counts: the partial covering index `idx_messages_channel_user_live` on `messages(channel_id, user_id, ts) WHERE is_deleted = 0` (migration 00245) gives `COUNT(*)` and the latest time per channel and author, the latest time being the `ts_unix` expression over `ts` (an index holding the generated `ts_unix` cannot be covering). Mentions take `messages_fts MATCH 'text:"<raw id>"'` as a superset (unicode61 splits `<@ID>` and `<@ID|` into the token `ID`; SEARCHIDX-01 keys it by rowid) and apply the old `LIKE` tests to those candidates only. **Fallback:** the old `LIKE` over every live row when the search index cannot be trusted — `messagesSearchPending` (Go) / `MessagesSearchState.pending` (Swift, pinned to Go by shared cases: `fts_rebuild_pending` set or `messages_fts_legacy` still present), on the Desktop a database with no `messages_fts` table, or a raw owner id that is not one `[A-Za-z0-9]+` token. Same rows, same order as before; the Desktop's SQL lives in `internal/db/testdata/channel_stats_desktop*.sql`, which the bench runs and a Swift test pins byte for byte.

Verdict: the bar is met for all four shapes (inbox mentions cycle, linkscan cycle, Desktop `fetchAll`, Go `GetChannelStats`) on both seeds. The Desktop query has the thinnest margin, so the release check re-measures it on a copy of a real install (board #1286). If it misses there, the miss blocks the release, not the merged code, and the fallback, planned with the owner, is a per-`(channel_id, user_id)` aggregate table kept by triggers on `messages` plus a mention table: more write cost and a reset path.

### The CLI helper bundle and the store

- The CLI ships as `Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower` (`CFBundleIdentifier` `com.watchtower.desktop.cli`, `LSUIElement`, Info.plist from `scripts/WatchtowerCLI-Info.plist.in`). `Contents/MacOS/watchtower` in the app is a relative symlink into it, so old links and the Homebrew cask's `binary` keep working; `watchtower-ocr` stays in the app's `Contents/MacOS` and `internal/extract` finds it from the helper through the outer app.
- `scripts/build-app.sh` embeds the app's Developer ID profile in the helper too and signs it (identifier `watchtower`, hardened runtime) with `scripts/WatchtowerCLI.entitlements` merged at sign time: application identifier `<TEAM>.com.watchtower.desktop`, team identifier, `keychain-access-groups = [<TEAM>.com.watchtower.desktop]`. The team id never enters the repo. Without a profile the helper is signed with no entitlements and the build warns (that build makes `dev` keys); ad-hoc builds get none. `scripts/tests/test-build-app-cli-helper.sh` pins layout, order and the zip.
- The CLI-only Mac download `Watchtower-CLI-<v>-arm64.zip` holds a stapled `Watchtower CLI.app`; `scripts/install.sh` links `Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`.
- `CLIBinaryStore` copies the whole bundle to `~/Library/Application Support/Watchtower/bin/Watchtower CLI.app` and makes `bin/watchtower` a relative symlink to its executable, so hook and MCP command lines keep their path ([tray-daemon-lifecycle.md](tray-daemon-lifecycle.md)).
- `findBridge` (`internal/hub/desktop.go`) takes the outermost `.app` on the executable's path, so a CLI in the nested helper finds its own app's bridge ([go-hub-transports.md](go-hub-transports.md)).

### `watchtower db shell`

`sqlite3` cannot read an encrypted file, so the CLI has a small shell (`cmd/db_shell.go`, `internal/dbshell`): `db shell [--write] [--file PATH] [-c SQL | < file.sql] [--json|--tsv]`, statements ending in `;`, dot-commands `.tables`, `.schema [table]`, `.mode table|tsv|json`, `.timer on|off`, `.quit`/`.exit`. It skips the root's schema upgrade.

- **Read-only by default** through `db.OpenReadOnly`: a `file:` URI with `mode=ro` (SQLite enforces it) plus `query_only`. `--write` opens through `OpenExistingRW`.
- **Refused in every mode** (`dbshell.Check`): the key-family pragmas (`key`, `hexkey`, `textkey`, `rekey`, `hexrekey`, `textrekey`, `kdf_iter`, `fast_kdf_iter`, anything starting `cipher`), in either pragma form, `sqlcipher_export` and `ATTACH … KEY`: no re-key and no unencrypted copy. Read-only also refuses `ATTACH` and `VACUUM` (an attached file and a `VACUUM INTO` output are created even on a read-only handle), `query_only` and `journal_mode`/`locking_mode` assignments: those need `--write`. Task 6's review found a denylist over `query_only` alone bypassable (a read-only shell ran `PRAGMA rekey`), hence `mode=ro`.
- `--file PATH` opens another Watchtower database: plaintext as it is, encrypted with the key its `dbkey.json` names; an encrypted file with no sidecar is refused.
- `--write` is refused under an AI agent's markers (below). A repo-built CLI has no entitlement and is refused on the installed app's `mac` database anyway.

### `watchtower db key status`

Read-only, works under an agent, never prints key bytes, skips the schema upgrade. It prints the database line ("encrypted, key bound to this Mac", "encrypted, development key (not bound to this Mac)" (on Linux: "encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)"), "not encrypted, sign-ins are sealed" for a plaintext file with a key, "not encrypted", or what is wrong with `dbkey.json`), the key id's first four characters and creation date (plus "restored on this Mac <date> from a recovery phrase"), each file's state, the Keychain state (for an exposed key file, its sentence), the recovery phrase's state and the count of **other Watchtower keys** in this Mac's group: keys no sidecar here uses, marked set aside when a `dbkey.json.unreadable-*`, `.stale-*` or `dbkey.json.pending.unreadable-*` file here names them. v1 deletes none of them (no prune, spec §11): Start fresh keeps the old key on purpose, and the scratch keys of the Stage 2 manual checks stay too, their ids recorded on the board. `--json` keys: `kind` (`mac|dev|none`), `key_id` (in full: a name, not a secret), `created_at`, `files`, `keychain` (`ok|locked|missing|no_entitlement|unsupported|corrupt|error`), `other_keys` (`key_id`, `set_aside`), `recovery` (`ready|absent|corrupt|unreadable|other_key`, the words Swift's `RecoveryFileState` uses; `unreadable` is a file that exists but cannot be read, text "couldn't read the recovery file", pinned by `cmd/testdata/dbkey/status_recovery_unreadable.json`), `recovery_created_at`, `restored_at`.

### `watchtower db start-fresh`

Sets aside a database this Mac cannot unlock and lets Watchtower start empty (spec §8). Refusals, in order: an AI agent's markers (`refused_under_agent`), a running daemon (`daemon_running`), then a database that does not need it: plaintext, absent, or one that opens (`not_needed`), and any other key failure keeps its own code (`locked`, `no_entitlement`, `keychain`, `sidecar_corrupt`, `create_busy`, `no_key_source`, `key_file_exposed`); any other open failure, or a non-key error taking the lock, is `failed`. So a good, locked or wrong-build database is never set aside. Then, under `dbkey.lock` and after the same check again, it renames `agentlog.db` with its `-wal`/`-shm`, `dbkey.json`, `dbkey.json.pending`, `dbkey.recovery`, `dbkey.dev`, then `watchtower.db`'s `-wal`/`-shm` and `watchtower.db` **last** to `<name>.unreadable-<UTC stamp>` (a WAL or shared-memory file keeps SQLite's pairing with its main file: `<main>.unreadable-<stamp>-wal` and `-shm`, so the set-aside main file opens with its WAL, and renaming it back brings the WAL along), never over an existing file, never deleting. Until that last rename the workspace still reads as needing Start fresh, so a run stopped part-way is finished by running it again (`failed` lists what was set aside so far), under the stopped run's stamp: a stamp with set-aside files but no `watchtower.db.unreadable-<stamp>` is reused (the newest such, skipped when a file still in place would meet an existing name), so `watchtower.db` still lands beside its `-wal`/`-shm` and key files. `--json`: `{"ok":true,"set_aside":[…]}` or `{"ok":false,"error":"<code>","message":"…"}`.

**Known limit:** only the daemon is detected, through its pid file (an unconfirmed live pid reads as running). Another process that opened the database before the key went missing (an `mcp` server, a long command) is not detected and keeps its handle on the renamed file.

### The recovery file and the phrase

- **Format** (`internal/dbkey/recovery.go`, spec §5.8): `dbkey.recovery`, 0600 JSON `{"format":1,"key_id","kdf":"pbkdf2-sha256","iterations":600000,"salt"(32 bytes),"aead":"aes-256-gcm","nonce"(12),"ciphertext"(48),"created_at"}`. A reader accepts 600 000 to 5 000 000 iterations and refuses anything else as corrupt. The AEAD's associated data is `watchtower-dbkey-recovery`, `format`, `key_id`, `kdf`, `iterations`, `salt`, `aead`, `created_at` joined by `\n`, so editing any header field fails the open.
- **Phrase** (`phrase.go`): 24 characters of the RFC 4648 base32 alphabet (120 random bits), shown as six groups of four joined by `-`. Spaces, tabs and dashes are dropped and lowercase accepted; anything else is `ErrNotAPhrase` before any derivation. It is never in argv, a log or an error, Go zeroes its buffer, and on the Mac's pasteboard it is marked concealed (`org.nspasteboard.ConcealedType`), kept to this Mac (`.currentHostOnly`, no Universal Clipboard) and cleared after two minutes, or on quit, only if the pasteboard still holds it.
- **Create** (`Store.CreateRecovery`; `db key recovery create [--json]`; Desktop **Prepare to move to a new Mac…**): needs a `mac` key that loads and an encrypted database (a `dev` key is `not_needed`: it moves with the folder; a plaintext database too, although its key seals the sign-ins, so they do not move to another Mac). Under the lock: temp file, fsync, rename, directory fsync. Creating again replaces the file and the old phrase stops working with it. `--json`: `{"ok":true,"phrase":"…","created_at":"…","replaced":false}`.
- **Forget** (`Store.ForgetRecovery`; `db key recovery forget`; **Forget Recovery Phrase…**): deletes the file under the lock. Copies of the folder made earlier keep theirs and still open with the old phrase.
- **Unlock** (`Store.Unlock`; `db key recovery unlock [--phrase-stdin] [--json]`; the key screen's **Enter recovery phrase…**). `Store.UnlockPrecheck` runs steps 1–5 without the lock first, so the CLI checks the file before it asks for the phrase. Under the lock: (1) a `dev` key or plaintext database is `not_needed`; (2) the entitlement, before any Keychain call; (3) a key that already loads is verified against `watchtower.db`: it opens it, "already unlocked"; it does not, `wrong_key` (`dbkey.ErrLoadedKeyWrong`, a phrase cannot help: Start fresh or Report a Problem); (4) `ReadRecovery` (`recovery_missing`, `recovery_corrupt`); (5) its `key_id` against the sidecar's (`other_key`; no sidecar: the file's id is used and step 8 must pass); (6–7) normalize, PBKDF2, AES-GCM open (`not_a_phrase`, `wrong_phrase`; no lockout); (8) `db.VerifyKey` must open `watchtower.db` before anything is written (`ErrWrongKey` → `other_key`, any other failure `failed`, never "another database"); (9) delete any SE key or item left under this key id, then create this Mac's SE key and wrapped item for the **same** key; (10) rewrite `dbkey.json` with `restored_at` (temp file + rename) and read the key back through `Existing`. `dbkey.recovery` stays (O9 (a)).

| Crash during unlock leaves | A re-run |
|---|---|
| nothing written | runs normally |
| an SE key only | step 9 deletes it and creates both items |
| both items, the old sidecar | step 3 sees the key load: already unlocked (`restored_at` is not written) |
| a `dbkey.json.tmp` | removed by the next write |

Two unlockers at once: the flock serializes them and the second reports already unlocked.

- **The Go↔Swift fixtures.** `internal/dbkey/testdata/ecies_fixture.json` pins the item names (`service`, `se_tag_prefix`), the sidecar and an ECIES blob (`TestECIESFixture_*`; Swift `DatabaseKeyFixtureTests` opens it, the independent ECIES check). `internal/dbkey/testdata/recovery_fixture.json` pins the header rules and the phrase normalization (Go writes it; Swift `DatabaseRecoveryFixtureTests` parses it, header only: Swift never derives or decrypts). `cmd/testdata/recovery_answers/*.json` pins every `--json` answer of the recovery commands (`RecoveryAnswerDecodingTests`). Recovery error codes: `not_a_phrase`, `wrong_phrase`, `recovery_missing`, `recovery_corrupt`, `other_key`, `not_needed`, `busy`, `no_terminal`, `refused_under_agent`, `failed`, plus the key codes.

### Refused under an AI agent

`db shell --write`, `db key recovery create` (it prints a secret), `db key recovery unlock`, `db key recovery forget` (O4 (a)) and `db start-fresh` refuse under every agent marker of AGENT-07's `refuseUnderAgent` (`CLAUDECODE`, `CODEX_THREAD_ID`, `CODEX_SANDBOX`, `COPILOT_CLI`, `OPENCODE_SESSION_ID`, `WATCHTOWER_TERMINAL_SESSION_ID`, `WATCHTOWER_AUTOMATION_RUN_ID`), exit 1, nothing written: `TestDBShell_WriteRefusedUnderAgent`, `TestDBKeyRecovery_RefusedUnderAgent`, `TestStartFresh_RefusedUnderAgent`. They are not Desktop-confirmed gestures: the marker refusal is the whole check. Read-only `db shell` and `db key status` work under an agent.

### The Desktop's key screens

- **Where.** A key failure on the launch open or onboarding's open routes the main window to `Navigation.Screen.databaseKey` (where `AmbiguousWorkspaceView` shows), `DatabaseKeyView` over the pure `DatabaseKeyScreenModel`. Strings are spec §8.1's, in `DatabaseKeyCopy`. Try Again and Check Again re-run the open that failed.
- **Variants** (`DatabaseKeyFailure` × `RecoveryFileState`, read from the workspace each time the screen shows):
  - key missing, recovery file ready: **Enter recovery phrase…** (default), **Choose recovery file…**, **Start fresh**, **Quit**;
  - key missing with no recovery file, a damaged one or another database's: the matching body, **Choose recovery file…** (default), **Start fresh**, **Check Again**, **Quit**;
  - wrong key (a key loads but does not open the file; a phrase cannot help): its own body (`DatabaseKeyCopy.wrongKeyBody`, the CLI's `ErrWrongKey` sentence in other words), **Start fresh**, **Report a Problem…** (default; Check Again would only loop), **Quit**; `recovery unlock` answers `wrong_key` too (its step 3), and Swift's `RecoveryErrorCode` knows `wrong_key`, `sidecar_corrupt` and `key_file_exposed`;
  - locked: "Watchtower's database key is not available yet.", **Try Again**, **Quit**;
  - not this build: the §5.4 sentence as title, **Quit** only;
  - exposed key file (#994): the CLI's sentence as title, **Try Again**, **Report a Problem…**, **Quit**;
  - Keychain error or damaged sidecar: "Watchtower couldn't read its database key." (with "OSStatus <n>" when known), **Try Again**, **Report a Problem…**, **Quit**;
  - damaged database (Stage 3, O15): the key-loss title, `DatabaseKeyCopy.damagedBody` ("This database file is damaged and can't be opened. …"), **Start fresh**, **Report a Problem…** (default), **Quit**;
  - an unfinished Stage 3 encryption (R9): "couldn't read its database key" with no OSStatus line, **Try Again**, **Report a Problem…**, **Quit**, and in the swapped state **Restore Unencrypted Copy…** ([Stage 3](#the-desktop-splash-notices-the-done-notice-and-the-key-screen));
  - the unlock sheet and Start fresh keep an unlisted CLI code (and a launch failure) on screen with its sentence.
- **Start fresh** confirms in an alert whose default is **Cancel**, runs `db start-fresh --json`, then onboarding from **Purpose** with no open database; the new key comes from onboarding's `workspace init`.
- **Enter recovery phrase…** opens a sheet (monospace field with spellcheck, completion and AutoFill off; **Unlock** enabled once the input normalizes) that pipes the phrase to `db key recovery unlock --phrase-stdin --json`. Its model lives in `AppState`, so a running unlock survives the sheet; **Continue** reopens the database.
- **Save Recovery File… / Choose recovery file…** (board #1342): the file for a move without Migration Assistant. Save (under a new phrase, and in Settings while the file matches the key) copies the sealed `dbkey.recovery` to the place picked in the save panel, written in place because a temporary file beside it in Downloads would raise a privacy prompt. Choose takes a file of any name, checks its header and key id (`DatabaseRecoveryFile.install`), renames it into the workspace as `dbkey.recovery` (0600) and opens the phrase sheet; a different usable file already there is kept as `dbkey.recovery.replaced-<uuid>` until **Continue** after an unlock deletes it, since the header cannot tell which file a phrase opens; a refused file changes nothing. This is the one key file Swift writes, and it never opens the seal.
- **Settings → System → Database** (between Workspace and AI; `DatabaseSettingsSection`, `DatabaseRecoveryCenter`, owned by `AppState` so a phrase on screen survives closing Settings): the status lines from `DatabaseKeyStore.status` and the recovery file's header (`DatabaseRecoveryFile.inspect`); **Prepare to move to a new Mac…** and **Forget Recovery Phrase…** (alert default **Cancel**) for a `mac` key only. Stage 3 (O16 (a)): a `mac` key that does not load gets a third line, the key screen's title for its failure (`DatabaseSettingsModel.keyProblemLine`), Prepare stays hidden; a recovery file that exists but cannot be read is `RecoveryFileState.unreadable`, "Recovery phrase: couldn't read the recovery file" (Forget shown; the key screen shows the damaged variant); a recovery command that cannot run shows `DatabaseKeyCopy.recoveryCLIFailed(reason:)`, "Watchtower couldn't run its watchtower command: <reason>." in the Prepare sheet and the Forget error.
- **Home card** (O7 (b), ask #1230): "Your Watchtower data is locked to this Mac. …" at the top of Home, once after onboarding, on a new Stage 2 install only: the `mac` key onboarding minted (`RecoveryPhraseCardMemory.eligibleKeyID`, in UserDefaults `home.recoveryPhraseCard.*`), never restored, no recovery file. A re-run of onboarding from Settings remembers the key it starts on (`AppState.onboardingStartKeyID`) and its finish records only another key (`RecoveryPhraseCardMemory.record(_:startedWith:)`), so a key Stage 3 made never becomes eligible. **Create Recovery Phrase…** opens Settings → System → Database with the Prepare sheet open; **Not Now** dismisses it for that key for good; only a new key minted after Start fresh shows it again.

### Moving to a new Mac

Migration Assistant (Mac to Mac) carries the folder: ciphertext, `dbkey.json`, `dbkey.recovery`, the sign-ins inside the database, the remaining secret files, Memory. It does not carry the key. It also carries the hub's identity file (`~/.local/share/watchtower/.hub/identity.key`, [go-hub-hosts.md](go-hub-hosts.md)) and the hub sidecar with its phone list, so whether the phone must pair again after the move is G9's check; the Unlocked text and the guide tell the owner to pair again (spec §8.1), which is safe either way. A Time Machine restore brings no Watchtower data (#605). If Migration Assistant drops the backup exclusion attribute, `db migrate` re-applies it before it opens the database, so also while the key is missing ([time-machine-exclusion.md](time-machine-exclusion.md)). #601's lease is unchanged: no lock by withholding the key ([revoke-purge.md](revoke-purge.md)).

### Seams Stage 3 needs (left in place)

All of them are used by Stage 3 ([below](#stage-3--existing-installs-as-built-board-1279)).

- `dbkey.Store.Mint` + `Pending.Commit`: mint before the swap, commit after it; spec §6.3's row "encrypted, no sidecar" reads "encrypted + `dbkey.json.pending` whose key loads → `Commit`".
- `dbfile.Classify`: the "due" check (a `SQLite format 3` header on either file).
- `db.ExportEncrypted(ctx, conn, dst, key)` (`ATTACH ? AS dst KEY ?`, both bound, the key a raw `x'…'` blob never formatted into SQL; `sqlcipher_export`, `user_version` copied, `DETACH`) + `db.VerifyCopy` (`cipher_integrity_check`, `quick_check`, goose max version, `sqlite_master` count, `count(*)` of `messages`, `chat_messages`, `workbench_targets`, `memory_nodes`): spec §6.2 steps 2–3. The source holds `PRAGMA locking_mode=EXCLUSIVE` on the same `*sql.Conn`, not `BEGIN EXCLUSIVE`: SQLite refuses `ATTACH` inside a transaction (spec §6.2 step 1 says so now).
- `dbkey.Store.Capability()`: Stage 3 skipped `dev` and unsupported builds with `no_keychain` until #994; no run returns it now.
- The plaintext-`agentlog.db`-beside-plaintext-`watchtower.db` rule: Stage 3 encrypts both with one key.
- `Navigation.Screen.databaseKey` and `DatabaseKeyFailure` for Stage 3's failures; the `cache_size` budgets apply to any keyed handle.
- `dbkey.recovery` is keyed by `key_id`, and Stage 3 keeps the key, so a recovery file made before Stage 3 stays valid.
- FILES-02 (#604 Stage B): `dbkey.Store.Existing(dir)` and Swift `DatabaseKeyStore.key(forDatabaseAt:)` return the raw key for its HKDF ([files-outside-db.md](files-outside-db.md)).
- Done in Stage 3: an onboarding re-run no longer records a key it did not mint for the Home card (see the Home card above).

## Stage 2 manual checks

The checks are G7 (notarization and `spctl` with the symlinked `Contents/MacOS/watchtower`), G8 (the standalone `Watchtower CLI.app` from the CLI zip on a Mac without the app), G9 (the recovery phrase after Migration Assistant, Mac to Mac) and the by-eye checks of the new screens on a signed scratch build, in scratch workspaces only (`--workspace stage2-check-<n>`), never the live database. Their keys stay in the access group (no prune in v1); the key ids are on the board.

**G9 steps (open; needs two Macs, a second macOS account is only a dry run):**

1. Old Mac: three scratch workspaces, each with a recovery phrase; the first has a connected test account, and its phrase is made and then replaced. Note whether the data folder carries `com.apple.metadata:com_apple_backup_excludeItem` (`xattr -p`).
2. Migration Assistant, Mac to Mac, with the user account and the applications.
3. New Mac, first workspace, in the app: with `dbkey.recovery` moved away the key screen says there is no recovery file; put back, **Check Again** offers the phrase. The replaced phrase and a mistyped one are refused and the text stays; the right one opens the data, the daemon syncs the test account with the sign-in that travelled, and no system dialog shows. `db key status` says "restored on this Mac" in the CLI too, and the Home card stays hidden.
4. The exclusion attribute is there after the first launch; note whether Migration Assistant had dropped it.
5. Second workspace: `db key recovery unlock` in a terminal, then the app opens it. Third: **Start fresh** sets the databases, `dbkey.json` and `dbkey.recovery` aside as `.unreadable-<date>`, deletes nothing, and `db key status` lists the old key as "set aside here".

G8 needs a Mac that never had the app, so run it in a throwaway account on the new Mac before step 2. One more by-eye check: on an encrypted copy of a large database the Desktop's inbox and search screens feel no slower than on the plaintext one.

G9 also answers whether the phone keeps working after Migration Assistant (the hub identity moves with the data) and what happens when both Macs run the hub.

Results of the agent-side half (scratch workspaces, a dev-signed build):

- Signing and G7: `codesign` verifies, and the symlinked `Contents/MacOS/watchtower` resolves to the signed binary. `spctl` and stapling need a notarized build, so they are checked on the release build.
- G6, CLI side: `workspace init` creates a `mac` sidecar with no system dialog. A repo-built `go build` binary reports that the key is locked to the signed app, and its hooks fail open with no output.
- An agent run is refused (`refused_under_agent`). Create → reopen → list works with two keys in the access group. Nothing was rejected by AMFI.
- Hook cost: on a keyed database every process that opens it pays about 12–13 ms more at start. That is the Secure Enclave unwrap (~7 ms) plus two Keychain reads (~2 ms each). The spike above estimated 6–10 ms; the extra comes from the second Keychain read and the Secure Enclave round trip, and it was accepted as the cost of the Keychain design.

The owner's half (G2 with the screen locked, a second macOS account, the new screens by eye, key loss and the phrase, Start fresh, G8, G9) runs on the release build. Two checks join it from the final review: the status the Secure Enclave returns for a key wrapped on another Mac (expected `errSecParam`, -50, in the OSStatus domain), and that a copied recovery phrase does not reach Universal Clipboard (`.currentHostOnly`).

## Stage 3 — existing installs (as built, board #1279)

Spec §6 (with R1–R13), §8.1's Stage 3 additions, §9. The owner approved the revised spec with no comments (ask #1282): O11–O16 are (a). No goose migration: the failure counter lives in `db_maintenance` (`encrypt_failures`, `encrypt_failures_version`), the rest in files.

**Ordering (hard):** the launch step (the Desktop running `db encrypt` in `migrateCompactOpen`, and the done notice) reaches no release before #1286 (incremental scans and a channel-stats rewrite, ≤ 1.2× plaintext at the 64 MiB cache) is merged. Stage 2 and Stage 3 reach main in one umbrella PR (ask #1266), so that PR waits for #1286.

#1286 status (2026-12-19, [`cache_size`](#cache_size)): met on the synthetic bench; a re-measure on a copy of a real install is the release check before the launch step ships.

### Where it runs and when it is due

- **Launch order** (`AppState.migrateCompactOpen`): `db migrate` → **encrypt** → compact → open → daemon. `db migrate` re-applies the Time Machine exclusion right before the step (BACKUP-01). On Linux the daemon runs the step itself at start, before it opens the database (#994). A Mac without the app (O13 (a)) runs `watchtower db encrypt` by hand; its daemon logs one line at start while the step is due ([below](#the-daemon-and-a-mac-without-the-app)).
- **Due** (`dbencrypt.CheckDir`, reads only, no lock, no file created): `watchtower.db` or `agentlog.db` starts with `SQLite format 3\0`, or a crashed run's state is on disk (a `.encrypting` file, a pending sidecar beside an encrypted `watchtower.db`, an unfinished restore). A dev or unsigned build and Linux are due like a Mac (#994). Not due: `skipped: gave_up` after 3 counted failures under one CLI version (O12 (a)); `skipped: restored` while a restore marker of this version says the unencrypted copy was restored (R13).
- **Key origin (R1, §6.2 step 0)**, once for both files (`dbkey.Store.ForEncryption`): the key `dbkey.json` names; else the pending key of a crashed run; else a new one of this build's kind. A lost key is replaced while no database is encrypted; any other key failure ends the run, nothing written. A workspace with a sidecar of either kind encrypts a plaintext `agentlog.db` with that key and never mints a second one. `Pending.Commit` is idempotent, and `Store.Existing` itself promotes a pending key that loads beside an encrypted `watchtower.db`, so every opener heals that crash state. The Linux daemon's run (`Options.KeepLostKey`, `ForEncryptionKeepingKey`) never replaces a key that does not load and never rolls a swap back: the key error comes back and every file stays.
- **One run at a time (R7):** a non-blocking flock on `<workspace>/dbencrypt.lock` → `busy`.
- **Disk (R10):** 2 × (`db_bytes` + `wal_bytes`) of the due files must be free, else `disk`; a copy that fills the volume anyway is removed and the run ends `disk` too.
- **No atomic swap (R6):** `fsutil.SwapFiles` (`renameatx_np(RENAME_SWAP)` on darwin, `renameat2(RENAME_EXCHANGE)` on Linux) answering `ENOTSUP`/`EINVAL` is `fsutil.ErrSwapUnsupported` → `unsupported_fs`, probed before anything is written; no two-rename fallback.
- **Nobody else holds the file:** `wal_checkpoint(TRUNCATE)` and `journal_mode=DELETE` with a 2 s busy timeout, else `in_use`. Any abort after that switch sets `journal_mode=WAL` back (R11).
- **The daemon:** the CLI refuses while one runs (`daemon_running`, exit 3; `--force` overrides). The Desktop ends chat sessions (`watchtower chat shutdown`, bounded) and stops the daemon on the start queue first; daemon starts are gated while the step runs (`databaseEncryptionInProgress`, [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md)).

### The run, per file (`watchtower.db`, then `agentlog.db`)

`internal/dbencrypt` (`encrypt.go`, `retire.go`, `state.go`):

1. The source `*sql.Conn` sets `locking_mode=EXCLUSIVE` and runs one empty write transaction, so it holds SQLite's EXCLUSIVE lock until the retire.
2. `db.ExportEncrypted` into `<file>.encrypting` (`ATTACH … KEY`, `sqlcipher_export`, `user_version` copied).
3. `db.VerifyCopy` on the copy (`cipher_integrity_check`, `quick_check`, goose max version, `sqlite_master` count, row counts of the big tables). For `watchtower.db` the copy gets its `db_maintenance` record here (`last_compacted_version`, `compacted_at`, the failure counter removed), then `journal_mode=WAL`, fsync, and the verification connection is **closed** before the swap, so no `.encrypting-wal` is left (R4). A failure deletes the copy; no swap.
4. `fsutil.SwapFiles` exchanges the two names, the directory is fsynced. From the swap to the end of that file's retire a SIGTERM is held, then ends the run after that file (R5).
5. `Pending.Commit` (after `watchtower.db`'s swap), then `db.VerifyKey` opens the swapped-in file with the key `dbkey.json` names.
6. **The retire (R3):** still under step 1's lock, the plaintext now at `<file>.encrypting` gets its first page zeroed and is truncated to one page and fsynced; the source closes (releasing the lock), the file and its companions are unlinked, the directory fsynced. A process that opened the plaintext before the swap and waited for the lock then reads `SQLITE_NOTADB` and never writes into a file about to go.

**Invariant:** a plaintext file is retired only after its encrypted copy has its name, the key is committed and the key opened the copy in this run.

After the last file the plaintext copies beside the database are listed (`plaintext_copies`).

### Openers read the header per connection (R2)

`internal/db`'s connector classifies the file (`dbfile.Classify`, 16 bytes) on **every** new connection of `Open`, `OpenExisting*`, `OpenReadOnly` and a keyed `OpenSidecar`, not once per handle. A long-lived process that opened the file plaintext before the step (a `watchtower mcp` server, after its 30 s idle close) keys its next connection instead of failing with "file is not a database". A connection that classified just before the swap and meets `SQLITE_NOTADB` unkeyed classifies once more and retries once. The handle records the cache budget its opener asked for and applies it to each keyed connection; the first keyed connection of a handle that opened plaintext logs "The database is encrypted now; new connections use its key and the encrypted cache size." once per handle. `(*DB).Keyed()` is a latch: true once the handle or any of its connections opened keyed, never false again. Tests: `internal/db/keying_reclassify_test.go`.

### Crash states and the rollback (spec §6.3)

Read from the files under `dbencrypt.lock` (`dbencrypt.Inspect`), per file F:

| Found | Action |
|---|---|
| F plaintext + `F.encrypting` that is not plaintext | delete the temp and its `-wal`/`-shm`, run the steps; the key is resumed, never minted twice |
| F plaintext + plaintext `F.encrypting` (D13, #994) | refused before anything changes, both databases held back: the encrypted copy of a run is never plaintext, so a person put an older copy back and either file may hold the newer data. Both files stay, the database opens, no failure is counted |
| `dbkey.json.pending`, plaintext `watchtower.db`, no temp | run the steps with the pending key |
| F encrypted + plaintext `F.encrypting`, key loads and `VerifyKey(F)` passes | the retire |
| the same, and **positive proof** the key is gone (a loaded key fails `VerifyKey` with `ErrWrongKey`, or neither `dbkey.json` nor `dbkey.json.pending` exists, read again under `dbkey.lock`) | **rollback**, as the restore does it: the exclusive `fcntl` lock on the dead-man byte of F's `-shm` first (held → `in_use`, nothing changed), the proof again under it (immutable verify), then remove F's `-wal`, swap back, delete the encrypted file now at the temp with its companions (F's `-shm` stays), release; for `watchtower.db` drop a pending key that names it (`DropPending`); due again. The retire row takes no such lock |
| the same, but the key fails to **load** (any error) | nothing written; the run ends with the key error, due again next launch; the Desktop shows the R9 variant |
| F encrypted + a temp that is not plaintext (the zeroed file) | delete the temp and its companions |
| encrypted `watchtower.db`, only `dbkey.json.pending` whose key loads | `Pending.Commit` (every opener does the same) |
| a plaintext `.encrypting` with no database beside it (missing or empty) | refused, `orphan_temp`: it is the only copy, nothing touched. Every open refuses too (D10, `db.CheckOrphanTemp`), so no empty database is made beside it |

The rollback rows apply to the manual command and the Mac app's step, not to the Linux daemon's run (D11). When a database is swapped, its original is still there and the key is proven gone (neither `dbkey.json` nor `dbkey.json.pending` exists, or the loaded key does not open the file; the pending key is looked at only when `dbkey.json` is absent), that run stops there and leaves that database, its original and the key files as they are; a file repaired before it stays repaired. For `watchtower.db` the daemon's open then stops with the key error; for `agentlog.db` the daemon goes on without agent analytics.

### Restoring the unencrypted copy (R13, spec §6.3.1)

`watchtower db encrypt --restore-plaintext [--json]` (Desktop **Restore Unencrypted Copy…**, `DatabaseRestoreCenter`): refused under an agent's markers and while the daemon runs; acts only in the swapped state. Under the lock it proves the key fails **permanently** for each swapped F (`ErrKeyMissing`, `ErrWrongKey`, or no key file; a key that opens F → `key_works`, a transient failure → `key_unavailable`), takes an exclusive `fcntl` lock on the dead-man byte of F's `-shm` (held → `in_use`), runs `quick_check` on the plaintext temp (`copy_damaged`), writes the marker `<workspace>/dbencrypt.restore` (`restoring`), swaps back, renames the encrypted file with its `-wal`/`-shm` to `F.unreadable-<stamp>`, and, with no encrypted database left, sets `dbkey.json` and `dbkey.json.pending` aside as `.unreadable-<stamp>` (the Keychain item stays). The marker then says `restored` for this CLI version: the step is not due again until the next version (`skipped: restored`). A `restoring` marker makes the next `--restore-plaintext` or `--if-due` finish the restore first. `db start-fresh` refuses the swapped state with `encryption_unfinished`.

### `watchtower db encrypt`

`db encrypt [--check | --if-due] [--force] [--json]` and `db encrypt --restore-plaintext [--json]` (`cmd/db_encrypt.go`). It skips the root's schema upgrade and holds no handle on the database of its own. `--check` writes nothing and takes neither `--if-due` nor `--force`; `--if-due` runs only when the check says due; `--force` runs while the daemon runs and after the cap. Not refused under an agent (`TestDBEncrypt_NotRefusedUnderAgent`); `--restore-plaintext` is.

- **Exits**: 0 encrypted, `not_due`, `restored` (and `no_keychain`, which only older CLI answers carry); 1 any error (export, verify, swap, key errors, `orphan_temp`, two plaintext files (D13; `--check` fails the same way), `restore_unfinished`, `gave_up`); 2 `disk`; 3 `daemon_running`; 4 `interrupted`; 5 `in_use`; 6 `busy`; 7 `unsupported_fs`.
- **`--check --json`** (one line): `due`, `reason` (`plaintext`, `leftover` or empty), `files`, `db_bytes`, `wal_bytes`, `free_disk_bytes`, `needs_disk_bytes`, `disk_ok`, `skipped` (`gave_up`, `restored` or empty; `no_keychain` from older CLIs), `failures`, `swapped`, `restore_offered` (swapped and the key fails permanently for every swapped file, the same proof without the lock). A `--check` that fails (a workspace or state it cannot read) prints a result-shaped line instead, `{"encrypted":false,"error":"…"}`, exit 1 (golden `check_failed.json`).
- **A run with `--json`**: a `{"phase":"encrypt"}` line before the first export, then the result as the **last** stdout line on every outcome: `encrypted`, `files`, `key_id`, `skipped`, `reason`, `error` (the failure's sentence: a key error's §5.4 sentence, else the error), `bytes`, `duration_ms`, `failures`, `gave_up` (this run's failure reached the cap), `plaintext_copies` (`name`, `bytes`).
- **`--restore-plaintext --json`**: `{"restored":true,"files":[…],"set_aside":[…]}`, or `{"restored":false,"error":"<code>","message":"…"}` (with `files`/`set_aside` when a resumed restore set something aside before it stopped). Codes and exits: `not_needed`, `key_works`, `key_unavailable`, `copy_damaged`, `orphan_temp`, `restore_unfinished`, `refused_under_agent`, `failed` → 1; `daemon_running` → 3; `in_use` → 5; `busy` → 6.
- **The failure cap (O12 (a)):** an export or verification failure, and any failure from the swap to the retire, counts (`encrypt_failures` under `encrypt_failures_version` in `watchtower.db`'s `db_maintenance`); busy, disk, in use, interrupted and a key that fails to load before the export do not. The third failure under one version answers `gave_up: true`; after it the check says `skipped: gave_up` until the version changes. `--check` reads the counter on an immutable read-only connection (keyed with `Store.LoadPending`, which promotes nothing) and reads it as 0 beside a `-wal` with frames or a `-journal`; then the run reads it again read-write before it takes the key (`recheckCapRW`).
- Goldens: `cmd/testdata/db_encrypt_answers/*.json`, decoded by the Desktop's `DatabaseEncryptionAnswerDecodingTests`.

### `watchtower db plaintext-copies`

`db plaintext-copies [--json]` lists, `db plaintext-copies --delete NAME… [--json]` deletes (`cmd/db_plaintext_copies.go`, `dbencrypt.FindCopies`/`DeleteCopies`, R12, spec §9). A copy is a regular file directly in the workspace folder (no symlink, no subfolder) whose first 16 bytes are `SQLite format 3\0`, other than `watchtower.db`, `agentlog.db`, their `-wal`/`-shm`/`-journal` and the step's `.encrypting` files; headers only, SQLite never opens them. `--delete` checks every name again and deletes all or none ("<name> is not a plaintext copy of the database any more; nothing was deleted.", `not_a_copy`), with their companions, then fsyncs the directory; it is refused under an agent's markers. `--json`: `{"copies":[{"name","bytes"}]}`, `{"ok":true,"deleted":[…]}` or `{"ok":false,"error":"<code>","message":"…"}` (`not_a_copy`, `refused_under_agent`, `failed`), exit 1 on a refusal or failure. Goldens: `cmd/testdata/plaintext_copies_answers/`.

### The Desktop: splash, notices, the done notice and the key screen

- **The step** (`DatabaseEncryptionStep` in `WatchtowerCore`, `ProcessEncryptionCLI`): `db encrypt --check --json` (30 s timeout), then, when due and the disk suffices, `chat shutdown`, the daemon stop, and `db encrypt --if-due --json` with no timeout. The splash (`SplashProgress`) shows "Encrypting your database — <size>, <m:ss>" with "This happens once, after this update."; with 0 bytes to encrypt (a run that only finishes an earlier one) the size is left out. **Skip for now** from 15 s sends SIGTERM, SIGKILL 10 s later if the child ignored it; the launch continues plaintext and the step is due again. A quit sends the running child SIGTERM, then SIGKILL after the grace (`terminateLaunchDatabaseStepsForQuit`). A failure never fails the launch.
- **Notices** (`DatabaseEncryptionCopy`, the detail header's slot, once per launch until dismissed): disk ("… it needs <N> free, <M> available."), in use, failed, gave up (only from the run whose failure reached the cap), no atomic swap. Not due, `no_keychain`, `restored`, Skip, `daemon_running` and `busy` are only logged.
- **Precedence in the slot** (`LaunchDatabaseNotice.current`): the daemon banner hides it; then this launch's encryption notice, then the done notice, then compaction's notice.
- **The done notice** (`EncryptionDoneNotice`, `EncryptionDoneCenter` owned by `AppState`): after a run whose `files` include `watchtower.db` (interrupted or not; never for an `agentlog.db`-only run beside a Stage 2 database). The run's key id is stored in UserDefaults `database.encryptionDone.keyID`; the notice shows while the sidecar still names that key, across launches, until **Prepare to move to a new Mac…** (opens Settings → System → Database with the Prepare sheet) or ✕. With plaintext copies it adds "Older unencrypted copies of your database are still in its folder: <names>." and **Delete N plaintext backups (<size>)…** behind a confirm (Cancel default, Delete destructive) that runs `db plaintext-copies --delete --json` (`PlaintextCopiesCLI`); a refusal keeps the line with the CLI's sentence under it, and a command that gives none (not found, 60 s timeout, crash or exit with no answer line, a refusal with no `message`) shows `DatabaseEncryptionCopy.commandFailedLine`, "Watchtower couldn't run the database command. The details are in the log.", with the details logged only (ask #1303); a failed list (`EncryptionDoneCenter.listFailed`) always shows the same sentence, whether or not the CLI gave a `message` (that message, a raw Go error that may carry a path, is logged only), under the notice text and below the copies line when copies remain; a new delete clears it. A relaunch lists the copies again. New Stage 3 installs never get the Home card; the done notice is their prompt.
- **The key screen (R9).** An encrypted `watchtower.db` with only a pending sidecar, or one beside a plaintext `watchtower.db.encrypting` (`DatabaseKeyFailure.encryptionUnfinished(swapped:restoreOffered:)`), is never key loss: "Watchtower couldn't read its database key." with **Try Again** (re-runs the launch's database steps, whose `db encrypt` commits or retires), **Report a Problem…**, **Quit**, never Start fresh. In the swapped state, when the check reported `restore_offered`, **Restore Unencrypted Copy…** (plain; Try Again stays prominent) opens "Restore the unencrypted copy?" (**Restore**, **Cancel** default); working: "Restoring…" with the buttons disabled; done: the launch steps run again. `key_works` runs Try Again's path; any other refusal keeps the screen with the CLI's sentence under the buttons, or `DatabaseEncryptionCopy.commandFailedLine` when the CLI gave none (the details logged only, ask #1303). The restore has no timeout; a quit kills it and the next launch resumes from the marker.
- **Damaged database (O15):** see [Who sees which failure](#who-sees-which-failure) and the variants above. Swift mirrors Go's proof (`DatabaseManager.keyDoesNotOpen(path:key:)`): a size that is not a whole number of pages, or the same key opening the sibling read-only.

### A damaged database is not a wrong key (O15)

`db.ErrDatabaseDamaged` (`internal/db/keying.go`): a file a loaded key does not open (`SQLITE_NOTADB`) that cannot be the key's database — shorter than one page or a size that is not a whole number of pages — or whose sibling (`watchtower.db` ↔ `agentlog.db`) opens with the same key. A page-aligned file whose sibling is damaged too stays `ErrWrongKey`: a damaged sibling proves nothing. Code `damaged`, sentence "The database file is damaged and can't be opened.", `key (damaged)` in diagnostics (DIAG-01). `db start-fresh` accepts it; the daemon treats it as permanent (clean exit with the stop hint, no relaunch).

### The daemon and a Mac without the app

- **The Linux daemon runs the step** (#994; `encryptAtDaemonStart`, `cmd/sync_encrypt.go`, called from `openDaemonDatabase` before the open). It runs `dbencrypt.Run` with `KeepLostKey`. It logs a start line, then what was encrypted (for `watchtower.db` with the warning that a backup needs `dbkey.dev` and `dbkey.json`), or why it did not finish and what to do; a failure never stops the daemon by itself (the open that follows may). `in_use` is retried 12 times, 5 s apart. It stays out when nothing is due, beside an orphan original and beside an exposed key file (the open reports both). `gave_up` and a restored copy are only logged.
- **O13 (a), a Mac without the app:** `runSyncDaemon` logs "The database is not encrypted yet. Stop the background sync and run `watchtower db encrypt` to encrypt it." once at start when `dbencrypt.CheckDir` says due (`logEncryptionDue`; darwin only, a dev build included). Two plaintext files log their refusal instead. That daemon never runs the step.
- **O14 (a):** `watchtower service install` kickstarts a LaunchAgent that is loaded with the same plist but not running, in the domain it is loaded in (`gui/` or `user/`). The daemon's stop hint after a permanent key failure (`daemonKeyStopHint`) says "Once the database key is fixed, run `watchtower service install`, or open the Watchtower app." on a Mac; on Linux `systemctl --user restart watchtower.service`.

### Other processes during the step (spec §6.4)

- The daemon is stopped; one launchd starts meanwhile fails its open, and the launch's own `ensureDaemonRunning` brings it back.
- Chat sessions end first. An idle `watchtower mcp` server holds no handle; a busy one makes the step `in_use` ("Some Claude Code sessions started before this update keep the database open; restart them to finish encryption."); after the step it keys its next connection (R2).
- Hooks during the exclusive window wait their 500 ms / 1 s and fail open; one that opened before the swap meets the retired file and fails open the same way.
- A second `db encrypt` is `busy`; a manual `db compact` meets `in_use` or busy; `db start-fresh` and `db key recovery …` see a plaintext file as `not_needed`.
- The Desktop opens the database only after the step. Time Machine: the folder is excluded and the retired plaintext is zeroed before it is unlinked; earlier backups, local snapshots and freed blocks keep what they held.

### v1 limits

- No key-id prune: keys set aside by a restore, a rollback or Start fresh stay in the access group (§11).
- A killed restore has no timeout and resumes from its marker at the next launch.
- A read-only probe of a WAL sibling (the damaged-database proof) may leave empty `-wal`/`-shm` files beside it.
- Older versions of Watchtower cannot read the database once this version has encrypted it; problems are fixed forward, never by a downgrade. The release notes of the version that ships the launch step say so (the owner cuts releases).
- A process killed for lack of memory during the export records nothing, so it is not counted toward the 3 failures and the export starts again at each start.
- The `chmod 600` sentence of an exposed key file is also shown when a socket, a link or a folder stands in place of `dbkey.dev`, where `chmod` does not help.

### Release check

One run on a read-only copy of a real install and the manual checks moved to the release check of the build that carries the launch step (ask #1262). Results go to the board, never here; no live numbers, no team id. On scratch workspaces only (`--workspace stage3-check-<n>`):

- one `db encrypt` on a copy of a real install: time, bytes, the copy verifies, and the hot scans against #1286's bar;
- first launch on a plaintext workspace: the splash, the app opens with the data, `db key status` says bound to this Mac, no system dialog;
- the done notice with two `*.bak-*` copies: the copies line, the delete with Cancel as default, the notice kept until ✕, Prepare opens the Prepare sheet;
- Skip for now on a large database: the launch continues plaintext, the next launch encrypts;
- a busy MCP call during launch: the in-use notice; an idle MCP server keys its next call (R2);
- `kill -9` of the child at the phase line, then relaunch: encrypted, no leftovers;
- the swapped state built by hand with its key deleted: the R9 variant with Restore Unencrypted Copy…, Cancel does nothing, Restore opens the plaintext data and sets the encrypted file aside, the next launch does not encrypt, and `db start-fresh` before it refuses;
- a too-small disk image (the disk notice) and an exFAT one (the unsupported notice);
- a Stage 2 workspace with an old plaintext `agentlog.db`: only it is encrypted, no done notice, no Home card;
- `service install` restarting a stopped agent in `gui/` and, over SSH with no console login, `user/`;
- a Codex session on a workspace whose key fails: `request_user_input` runs with no stderr line (PROJ-13);
- the Stage 2 carry-overs: the Secure Enclave's real status for a key wrapped on another Mac, and `.currentHostOnly`.
