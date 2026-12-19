# Database encryption with a key bound to this Mac — design (board #603)

Date: 2026-10-21. Status: **approved by the owner on 2026-10-21 (ask #483), with option (a) for Q1–Q4** (§12); no code yet.
**Revised 2026-12-12 (owner decision, board #1277; revision approved, ask #1227, O1–O10 as recommended):** moving to a new Mac works through Migration Assistant
plus a recovery phrase (§5.8, §8); the transfer export/import file is dropped.
**Stage 3 revision 2026-12-14 (board #1279; approved by the owner, ask #1282):** §6 refined and extended (§6.4–6.6), §8.1 and §9
gain Stage 3 notes, questions O11–O16 (§12.2, each decided as recommended), refinements R1–R13 (§13). Depends on the spike #602
(`docs/superpowers/specs/2026-10-21-sqlcipher-spike.md` on `spike/602-sqlcipher`); the owner chose its
option **A — SQLCipher in stages**. Closes the Slack "strong encryption" requirement and the CASA item on
data at rest. #604 owns the plaintext files around the database; #601 owns revoke/lease purge.

## 1. Goal and threat model

`watchtower.db` and `agentlog.db` become SQLCipher files. Their key is random, wrapped by a Secure Enclave
key, and kept in the data protection Keychain as `AfterFirstUnlockThisDeviceOnly`, readable only by
Watchtower binaries signed by our team.

- **Covered.** A copy of the file — a USB stick, Time Machine, iCloud Drive/Dropbox sync of the folder,
  Migration Assistant to a new Mac, a support bundle, an agent running `cat`/`cp`/`sqlite3` on the file —
  is ciphertext. A wrong or missing key fails with `file is not a database`; nothing is readable. The
  one exception is chosen by the owner: a copy together with the owner's recovery phrase (§5.8), if
  one was made.
- **Not covered.** A process that can run our signed CLI as the owner can still read the data through
  it (`watchtower … --json`, `watchtower db shell`). That was true before and stays true: SQLCipher
  protects the file, not the owner's account. FileVault still covers a powered-off disk.
- **History.** Plaintext pages that exist before the switch (Time Machine, APFS snapshots, freed SSD
  blocks, old `.bak` copies) are not scrubbed. The guide says so.

## 2. Lessons carried in

- **#567 (board target: tokens into the Keychain instead of 0600 files, backlog).** Its risk note: a
  move to the Keychain can bring Keychain access prompts after every binary update, so the design must
  avoid them from the start. The same lesson as #51 (TCC grants keyed to an ad-hoc cdhash):
  **never use a file-based (legacy) Keychain ACL.** Its trusted-app list pins a binary and prompts again
  when the binary changes, and an ad-hoc build gets a new cdhash on every build. Access in this design
  depends only on an **access group entitlement under our team ID**, which stays the same across
  updates. The code always sets `kSecUseDataProtectionKeychain` and never falls back to the file
  keychain: that fallback would quietly create exactly the item that prompts.
- **The spike.** Hooks pay about 6.5 ms more (6 ms for the key, 0.3 ms for the open) against
  500 ms / 1 s budgets. Full scans run 4–5× slower at the default 2 MiB cache, and a sized
  `cache_size` removes that. The export takes under 2 s for 0.5 GB and needs 2× the disk.
- **Mobile E2E.** The hub's keys are already data protection items, `AfterFirstUnlockThisDeviceOnly`,
  never synchronizable (`SecItemKeychainBackend`, `KeychainHubKeyStore`). We reuse that backend and its
  error mapping (`errSecInteractionNotAllowed` → `locked`, never read as "absent").

## 3. Stages

Each stage can ship on its own and leaves a working product.

| Stage | Ships | User-visible |
|---|---|---|
| **1. Engine swap** | cgo SQLCipher-capable driver in Go, GRDB fork in Desktop/Kit/phone. No key: every file stays plaintext. Idle MCP connections close. | Nothing. Reads are 20–45 % faster. |
| **2. The key** | `internal/dbkey` + Swift twin, signing of the CLI as a helper bundle, `cache_size`, **new** workspaces created encrypted, `watchtower db shell`, the recovery phrase, key-loss screen. | New installs are encrypted. Settings → System → Database → Prepare to move to a new Mac. |
| **3. One-time encryption** | Launch step that encrypts existing `watchtower.db` + `agentlog.db` in place (`sqlcipher_export`), crash-safe, with the 2× disk check. Plaintext leftovers listed. | A one-time "Encrypting your database…" splash (seconds). |
| **4. Around the DB** | Handled by #604 (logs, credential JSONs, memory vault, drafts, MobileHub sidecar). #603 only hands over the list in §9. | — |

Stage 2 includes the recovery phrase because a new install encrypted in Stage 2 would otherwise lose its
local data on a move to a new Mac.

## 4. Stage 1 — engine swap

### 4.1 Go driver

- **`internal/sqlcipher`**: a vendored fork of `mattn/go-sqlite3` (pinned tag, BSD/MIT notices kept).
  Its `sqlite3-binding.c/.h` are replaced by the SQLCipher **4.x community amalgamation**, pinned to the
  same version as SQLCipher.swift (4.19.0 at the time of the spike). Nothing links a system or Homebrew
  `libsqlite3`, because two SQLite copies in one process break POSIX locks on the same file.
- **cgo flags:** `SQLITE_HAS_CODEC`, `SQLITE_TEMP_STORE=2`, `SQLITE_ENABLE_FTS5`,
  `SQLITE_EXTRA_INIT=sqlcipher_extra_init`, `SQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown`, plus the
  options mattn sets today.
  - darwin: `SQLCIPHER_CRYPTO_CC` (CommonCrypto), `-framework Security -framework CoreFoundation`.
  - linux (tests and CI only): `SQLCIPHER_CRYPTO_OPENSSL`, `-lcrypto`.
- **Key API:** the fork exposes `sqlcipher.Connector{Path, Params, Key func() ([]byte, error)}`. It calls
  `sqlite3_key_v2(db, "main", "x'<64 hex>'")` right after `sqlite3_open_v2` and before mattn's own
  PRAGMAs. The raw-key form means no PBKDF2. The key never goes into a DSN string, which `sql.DB` keeps in
  memory for the pool's lifetime. `Key == nil` opens a plaintext file (all of Stage 1). The key bytes are
  zeroed after the call.
- **Pinned cipher settings:** each keyed open also runs `PRAGMA cipher_compatibility = 4` (Go and
  Swift), so a later SQLCipher default change cannot split the two sides.
- **What `internal/db` changes:**
  - **DSN.** `_pragma=busy_timeout/foreign_keys/synchronous/query_only` become mattn's
    `_busy_timeout`, `_foreign_keys`, `_synchronous`, `_query_only`; `_txlock=immediate` and `mode=rw`
    stay. `sqliteDSN`'s `?`-in-path rule is re-tested against mattn's split.
  - **Errors.** `*sqlite.Error` / `modernc.org/sqlite/lib` codes in `db.go` (FK check), `busy.go` and
    `lockmetrics/driver.go` move to `sqlite3.Error.ExtendedCode`. The lock-metrics stack-site filter swaps
    the modernc frame prefix for `watchtower/internal/sqlcipher`. The wrapper moves from wrapping a
    `driver.Driver` to wrapping a `driver.Connector`; its pinned `Event` keys stay the same.
  - **Value types.** modernc and mattn differ on `time.Time` binding/scanning (mattn parses declared
    `DATETIME`/`TIMESTAMP` columns and writes its own layout) and on `[]byte` vs `string` for TEXT. A
    parity test (`TestDriverValueParity`) pins what lands on disk for time, text, blob, bool and NULL,
    so Swift readers see the same strings as before. Any `time.Time` passed as an argument is found and
    formatted explicitly.
  - **Imports.** 3 production files and 13 test files. `modernc.org/sqlite` leaves `go.mod`.
- **Idle connections close** (`SetConnMaxIdleTime(30s)` on `watchtower mcp` and other long-lived
  non-daemon processes). An idle MCP server then holds no file handle, so the Stage 3 step and
  `db compact` stop fighting MCP servers (compaction's accepted D6 effects shrink). Shipping this in
  Stage 1 lets sessions that survive updates pick it up before Stage 3.
- **Notices.** The SQLCipher community licence goes into `THIRD_PARTY_NOTICES.md`.

### 4.2 Build, CI, release

- **`scripts/build-app.sh`:** the CLI is already `CGO_ENABLED=1` (arm64, `codegrammars`). The change is
  the C sources; the output is still static C plus system frameworks. Notarization does not change.
- **`.goreleaser.yaml`** builds `CGO_ENABLED=0` for darwin+linux × amd64/arm64. No workflow, Makefile
  target or `/release` step invokes it. **It is deleted.** There is no Linux or Intel release binary any
  more: the CLI is the Mac app's companion, and its key lives in the Mac Keychain. *Superseded since:* the Go
  hub (phase 2) ships a native Linux CLI tarball for headless hub hosts, built on Linux runners against
  OpenSSL (`scripts/build-linux.sh`, `.github/workflows/linux-build.yml`); goreleaser stays deleted. Its
  databases follow O1 (§5.6). The `brews` tap entry
  goes with it (confirm the tap is unused before deleting).
- **Ubuntu CI jobs** (Go Test, race shards, lint, code index) build the same fork against OpenSSL
  (`libssl-dev` is on the runner image; an explicit `apt-get install` keeps that from breaking quietly).
  CI therefore tests the shipped engine and never a modernc build tag. The amalgamation compiles once
  (about 30 s) and is then cached by the Go build cache, which CI already restores.
- **`go test` locally:** the first build pays the same ~30 s; after that it is cached. No `-count=1`.

### 4.3 Swift: GRDB fork, and the Kit and phone

- **`aiwatchtowers/GRDB.swift`, branch `sqlcipher-7.x`:** GRDB 7.x with GRDB's own SPM SQLCipher recipe
  (the `GRDBSQLite` system-library target replaced by a dependency on `SQLCipher.swift`, pinned exactly),
  plus `SQLITE_ENABLE_FTS5` and `SQLITE_HAS_CODEC` defines. Upgrades: rebase on a GRDB tag, bump
  SQLCipher.swift in lockstep with the Go amalgamation, run the interop test.
- **One GRDB in the graph.** Desktop depends on WatchtowerKit, so SPM resolves one GRDB. The Kit, the
  Desktop and `WatchtowerMobile/project.yml` all point at the fork.
- **The phone does not encrypt its databases (decision).** Its replica holds E2E-sealed records
  (ciphertext replica, mobile E2E spec) under iOS Data Protection file classes in the app group, and
  `pending_actions` are sealed at enqueue. A key would add nothing there and would add an iOS Keychain
  dependency to every phone open. The phone ships SQLCipher only because SPM allows one GRDB in the
  graph, and opens its files with no key, which behaves exactly like SQLite. Expected cost: a few MB of
  binary. The same applies to the Mac hub's own `hubstate.db` / `transport.db` (sealed keys, envelopes);
  §9 lists them for #604.
- **Interop test (macOS CI job, Swift Test):** Go writes a keyed WAL file (FTS rebuild, write burst,
  VACUUM). GRDB opens it in a `DatabasePool` and runs a `kb_fts MATCH … bm25`, then writes. Go reopens
  it and reads the write. The test is repeated plaintext, and it fails on any `cipher_version` or
  `sqlite_version` mismatch between the two sides.

## 5. Stage 2 — the key

### 5.1 Key material

- **DB key:** 32 random bytes (`SecRandomCopyBytes`), one per workspace, used for both `watchtower.db`
  and `agentlog.db` (SQLCipher salts each file).
- **SE key:** a P-256 Secure Enclave key, `kSecClassKey`, `kSecAttrTokenIDSecureEnclave`, permanent,
  `kSecAttrApplicationTag = com.watchtower.dbkey.se.<key_id>`. Access control
  `AfterFirstUnlockThisDeviceOnly` + `.privateKeyUsage`: no user presence, usable while the screen is
  locked.
- **Wrapped DB key:** a generic password, service `com.watchtower.dbkey`, account `<key_id>`,
  value = `SecKeyCreateEncryptedData(SE pub, eciesEncryptionCofactorVariableIVX963SHA256AESGCM, DB key)`,
  `AfterFirstUnlockThisDeviceOnly`, never synchronizable.
- **Both items** sit in the data protection keychain, in one access group (§5.3).
- **Why `SecKey` and not CryptoKit:** Go needs the same operation from C, so both sides call the same
  Security.framework C API. Go (cgo, `internal/dbkey`) and Swift (`DatabaseKeyStore` in WatchtowerCore,
  on its own `SecItem` queries, which always set data protection and `kSecUseAuthenticationUIFail`; the
  Kit's `SecItemKeychainBackend` does not set UIFail and is not used) are a dual path. Item names, the algorithm and the sidecar format
  are pinned by a shared fixture test.
- **Sidecar `<workspace>/dbkey.json`** (0600, no secret): `{"format":1,"key_id":"…","kind":"mac"|"dev",
  "created_at":"…"}`, plus an optional `"restored_at"` written when a recovery phrase unlocked the
  database on this Mac (§5.8). It lets an opener tell "encrypted, key missing" from "wrong key" and
  "plaintext", and lets Desktop show the right screen. A plaintext database has no sidecar (and starts
  with the `SQLite format 3` header); the header, not the sidecar, decides whether a file is plaintext
  (§5.6), and the sidecar names the provider.
- **Recovery file `<workspace>/dbkey.recovery`** (0600, optional, absent by default): the same DB key,
  encrypted under a key derived from a recovery phrase the owner holds (§5.8).
- **Read path** (each new connection; the result is cached for the process's life): stat the
  sidecar → `SecItemCopyMatching` (wrapped key) → `SecItemCopyMatching` (SE key ref) →
  `SecKeyCreateDecryptedData` → `sqlite3_key_v2`. About 6 ms in total; the daemon pays it once. On the
  Desktop the `PRAGMA key = "x'<hex>'"` text is built once per pool and held by GRDB's `prepareDatabase`
  closure for the pool's life, because GRDB opens readers lazily: a second in-memory copy of the key the
  process already caches, not a new exposure (Stage 2 Task 12).

### 5.2 Who creates the key

The first Watchtower process that needs an encrypted database that does not exist creates it, under the
flock `<workspace>/dbkey.lock`, and re-reads after taking the lock so two racing processes never mint two
keys. In practice that is `db.Open` on a fresh workspace (onboarding's `workspace init`) or the Stage 3
step. **No process ever creates a new key while an encrypted database with a sidecar exists**: that is
the key-loss path (§8), never an automatic re-key. Unlocking with a recovery phrase (§5.8) does not create
a new DB key either: it wraps the same key under a new SE key on this Mac, under the same lock.

### 5.3 Access without prompts: app, CLI, daemon, MCP, hooks

Every opener is one of two executables: `Watchtower.app` (the Desktop and its GRDB) and the `watchtower`
CLI (daemon, MCP servers, hooks, session host, one-off commands). The session host never opens the
database and needs no key.

- **Data protection keychain access needs a provisioning profile.** It needs a
  `com.apple.application-identifier` entitlement, which a provisioning profile has to authorize. A bare
  Mach-O cannot embed a profile, so **the CLI becomes a helper bundle:**
  `Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`. It embeds the same
  Developer ID profile as the app and carries entitlements `com.apple.application-identifier =
  <TEAM>.com.watchtower.desktop` and `keychain-access-groups = [<TEAM>.com.watchtower.desktop]`, merged
  at sign time the way `app-codesign` already merges them for the app. The team id is never written in
  the repo.
- **One group, already owned.** The app's default group, `<TEAM>.com.watchtower.desktop`, already holds
  the hub's E2E keys. No new App ID, profile or capability is needed. The CLI reading the hub's group is
  within the same trust domain.
- **`CLIBinaryStore`** copies the whole helper bundle to
  `~/Library/Application Support/Watchtower/bin/Watchtower CLI.app`, and makes `bin/watchtower` a
  symlink to the inner executable. Hook and MCP command lines therefore do not change. Its SHA-256 and
  team-ID checks move to the bundle.
- **Updates.** The access check is the entitlement plus the team signature, so an update needs nothing
  and prompts for nothing. This is the #567 rule.
- **Locked screen.** Both items are `AfterFirstUnlock`: readable from the first login after boot until
  shutdown, including while the screen is locked.
  `errSecInteractionNotAllowed` (before the first unlock) maps to `dbkey.ErrLocked`. Callers then react
  as follows:
  - the daemon skips the cycle and retries;
  - hooks fail the way their contracts already say for an unopenable database (fail-open guards);
  - the Desktop does not run before login anyway.
- **Gate before Stage 2 code (prototype on a notarized build).** Each check has a fallback if it fails:
  - **G1.** The helper-bundle CLI reads the group through the symlink, with no prompt.
    Fallback: a second App ID `com.watchtower.cli` with a shared group `<TEAM>.com.watchtower.shared`.
  - **G2.** It also reads the group from a `setsid`-detached process while the screen is locked.
  - **G3.** The SE key created by the app is used by the CLI.
  - **G4.** A re-signed update keeps access with no prompt.
  - **G5.** An ad-hoc build gets `errSecMissingEntitlement`, with no prompt and no file-keychain item.
  - **G6.** A key the CLI creates (SE key + wrapped item) is read by the app with no prompt. Only Go
    creates keys, so this is the direction production uses (G3 checks the other one). Fallback: Q2 (b),
    no SE wrap, with the owner's re-approval.
  - **G7.** Notarization and `spctl` accept the app with `Contents/MacOS/watchtower` as a relative
    symlink into the CLI helper bundle, and the symlink runs with the helper's entitlements. Fallback:
    drop the symlink; existing `/usr/local/bin/watchtower` links break once and `install.sh` is re-run.
  - **G8.** The standalone `Watchtower CLI.app` from the CLI-only zip, on a Mac with no Watchtower.app
    installed, creates and reads a key with no prompt. Fallback: the CLI-only Mac download gets `dev`
    keys, which needs an owner decision before release.
  - **G9.** On a second Mac after Migration Assistant (Mac to Mac; a second macOS user account on one
    Mac is only an earlier dry run of the phrase unlock, not G9, because it skips Migration Assistant's
    handling of the exclusion attribute and of the token files), the recovery phrase unlocks the copied
    database, and the app and the CLI then read the new key with no prompt. G9 uses
    only the operations G6 already checks, so it has no platform fallback: a failure is a bug, fixed
    before release. It runs as a manual check on the signed scratch build.
  - **Last resort if G1/G4 fail outright:** the daemon or session host serves the key over its socket
    to callers whose audit token passes a team-ID code check. It is not designed further unless needed.

### 5.4 Unsigned dev builds

Dev builds (`make app-dev`, `swift run`, `go run`, `go test`, a Developer ID build without the profile)
have no access group. They get the **`dev` key kind**:

- The key is a random 32-byte file `<workspace>/dbkey.dev` (0600). There is no SE wrap and no Keychain.
  The sidecar says `"kind":"dev"`.
- The same code paths run (encrypted file, raw key, `cache_size`), so dev builds exercise encryption.
- **A build without the entitlement never opens a `mac` database.** It fails with: "This database is
  locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own
  workspace." This also enforces the existing "no dev CLI on the live DB" rule.
- A signed build opens a `dev` database as it is. `db key status` reports it as "dev key, not bound to
  this Mac". It is never re-keyed automatically, because dev workspaces flip between builds. (Q1)
- **Tests:** `go test` and Swift tests stay mostly plaintext. A small set opens keyed files with a fixed
  test key through the same Connector, plus the dev provider. The phone and the Kit tests are unchanged.

### 5.5 `cache_size` (the 4–5× full-scan penalty)

Encrypted pages served from the OS cache are decrypted again on every read, about 1 ms per MB. Pages in
SQLite's own cache cost the same as plaintext. The cache is allocated lazily, so a large limit costs only
the pages actually touched.

| Connection | `PRAGMA cache_size` |
|---|---|
| Daemon (`sync --daemon`, one-connection pool) | `-min(max(db_bytes, 64 MiB), 512 MiB)` in KiB, set at open |
| `watchtower mcp`, one-off CLI commands | 64 MiB |
| Hooks (`OpenExisting`, point reads) | default 2 MiB (unchanged) |
| Desktop GRDB writer and each reader (`prepareDatabase`) | 64 MiB |

Stage 2 measures the result on a copy of a real install, with one full daemon cycle and the Desktop's
inbox/search screens. The bar is the inbox-mentions, linkscan and channel-stats scans within 1.2× of
today's modernc numbers. If the bar is missed, the hot LIKE scans become incremental (only rows newer
than the last run) as a follow-up, and the cache is not raised further. Plaintext databases in Stage 2
keep today's sizes.

### 5.6 New workspaces are encrypted

From Stage 2, `db.Open` on a path that does not exist creates the key (§5.2) and an encrypted file, and
so does `OpenSidecar` for `agentlog.db`. Existing plaintext files keep opening as plaintext until Stage 3.
The opener decides per file, and **the file's header decides, the sidecar names the provider**:

- an existing file that starts with `SQLite format 3\0` opens as plaintext, whether or not a sidecar is
  there;
- any other existing non-empty file is encrypted and needs `dbkey.json`, whose `kind` picks the provider;
  with no sidecar the open fails `ErrKeyMissing`;
- an absent or zero-byte file is new: it gets the workspace's key, except a new `agentlog.db` beside a
  plaintext `watchtower.db`, which is created plaintext.

"No sidecar means plaintext" (this section's first wording) breaks in two places, which is why the
header decides (plan refinement, Stage 2 plan Decision 1):

- **a new `agentlog.db` beside a plaintext `watchtower.db`** (an existing install meeting Stage 2): with
  the sidecar rule it would mint a key and an encrypted `agentlog.db` next to a plaintext main file.
  Created plaintext instead, both files are encrypted together, with one key, in Stage 3;
- **Stage 3's window where the key exists before the sidecar**: the encrypted file has taken its name but
  `dbkey.json` is not written yet. The sidecar rule would read that file as plaintext and fail
  confusingly; the header rule sees it is encrypted and the pending sidecar (§6.3) finishes the step.

**Linux (O1 (a), ask #1227).** `internal/dbkey` has no provider off darwin, so on Linux
`db.Open` and `OpenSidecar` create plaintext files and never write a sidecar; an encrypted file with a
`mac` sidecar copied onto Linux is refused with the §5.4 sentence. Tested by a `!darwin` test that a new
workspace is plaintext with no `dbkey.json`, run on the Linux CI job. *If (b):* the `dev` provider is used
on Linux as on an unsigned darwin build.

### 5.7 `watchtower db shell`

`sqlite3` cannot read the file any more, so the CLI gets a small shell. It is not a full `sqlite3`
clone.

- `watchtower db shell [--write] [--file PATH] [-c SQL | < file.sql] [--json|--tsv]`. It opens the
  workspace database with its key, read-only unless `--write` is given: a `file:` URI with `mode=ro`
  (`db.OpenReadOnly`; SQLite enforces it on the main database) plus `query_only`. In every mode the
  key-family pragmas (`key`, `hexkey`, `textkey`, `rekey`, `cipher_*`), `sqlcipher_export` and
  `ATTACH … KEY` are refused; `ATTACH` and `VACUUM` need `--write`, since an attached file and a
  `VACUUM INTO` output are created even on a read-only handle (Stage 2 Task 6 review: a statement
  denylist over `query_only` alone proved bypassable).
- **Interactive mode:** statements end with `;` and print as an aligned table. Dot-commands: `.tables`,
  `.schema [table]`, `.mode table|tsv|json`, `.timer on|off`, `.quit`.
- **`--file`** opens another Watchtower database. The kind is read from the sidecar next to it; an
  encrypted file with no sidecar is refused. This covers debugging on a DB copy made on this Mac.
- **Under an agent:** read-only use works (agents debug with it, as they use `sqlite3 -readonly` today).
  `--write` is refused when the automation/agent markers are set, the same rule as `approve` refused
  under an agent. The same refusal covers `db key recovery create` (it prints a secret),
  `db key recovery unlock` and `db start-fresh` (§5.8, §8). `db key recovery forget` is refused too
  (O4 (a), ask #1227).
- **Docs move from `sqlite3 -readonly` to `watchtower db shell`:** CLAUDE.md, `.claude/skills`, the
  dev notes, and `docs/guide` where it mentions the file.

### 5.8 Move to a new Mac: Migration Assistant and a recovery phrase

A `ThisDeviceOnly` key does not travel, by design. **Migration Assistant** (Mac to Mac, over the network
or a cable) carries the whole workspace folder: the ciphertext, `dbkey.json`, the 0600 token files and
the memory vault, recordings and drafts. It does not carry the key. A **recovery phrase** the owner
holds carries the key across.

**What moves and what does not:**

- Data: everything, through Migration Assistant. `agentlog.db` moves too (same key).
- Accounts keep working: their tokens are 0600 files in the folder, not Keychain items, so they arrive
  with it. Nothing is synced again.
- The phone does **not** stay paired: the hub's E2E keys are `ThisDeviceOnly` Keychain items, so the
  phone pairs again with the new Mac.
- **Not from a Time Machine backup.** Watchtower's data folders are excluded from Time Machine (#605), so
  restoring or migrating from a Time Machine backup brings no Watchtower data. The guide says to move
  Mac to Mac.
- Migration Assistant may drop the Time Machine exclusion attribute. It comes back on the first launch:
  the Desktop runs `watchtower db migrate` at every launch, and that applies the exclusion **before** it
  opens the database, so it runs even when the key is missing (`docs/features/time-machine-exclusion.md`).
  The daemon start applies it again. No new code.

**The recovery file `<workspace>/dbkey.recovery`** (0600, JSON, no plaintext secret):

```
{"format":1,"key_id":"<32 hex>","kdf":"pbkdf2-sha256","iterations":600000,
 "salt":"<base64, 32 bytes>","aead":"aes-256-gcm","nonce":"<base64, 12 bytes>",
 "ciphertext":"<base64, 48 bytes>","created_at":"<RFC 3339 UTC>"}
```

- **Phrase:** 24 characters of the RFC 4648 base32 alphabet (`A–Z`, `2–7`), 120 random bits, shown as six
  groups of four joined by `-`. Input is normalized: spaces and dashes dropped, lowercase accepted. Any
  other character or a different length is "not a recovery phrase", reported before any derivation.
- **KDF:** PBKDF2-HMAC-SHA256 over the 24 normalized ASCII characters, the file's random 32-byte salt,
  600 000 iterations, 32-byte output. 120 bits of entropy make guessing pointless whatever the KDF; the
  iterations are defence in depth. A reader accepts 600 000 to 5 000 000 iterations and refuses anything
  else as corrupt (no downgrade, no denial of service through a huge count). PBKDF2 is in Go's standard
  library and in CommonCrypto, so the format stays readable on both sides.
- **AEAD:** AES-256-GCM, a random 12-byte nonce, plaintext = the 32-byte DB key (ciphertext 32 + 16-byte
  tag). Each file has a fresh salt, so a key is never reused with a second nonce.
- **Binding:** the associated data is the header, `watchtower-dbkey-recovery`, `format`, `key_id`, `kdf`,
  `iterations`, `salt`, `aead` and `created_at` joined by `\n` in that order. Editing any header field
  makes the open fail. `key_id` must equal the sidecar's, checked before the phrase is asked for, so a
  recovery file copied from another workspace is reported as "belongs to a different database". After
  decrypting, the key must also open `watchtower.db` before anything is written.
- **One writer, one reader of the secret:** only Go creates, unwraps and installs (the same rule as key
  creation, §5.2). Swift reads the header only, to choose the right screen; the Desktop runs the CLI for
  every action. A shared fixture (Go writes it, both sides parse it) pins the header rules and the phrase
  normalization.

**Create — "Prepare to move to a new Mac…" (the main path) and insurance (optional):**

- The file does **not** exist by default, and onboarding never asks for a phrase.
- Desktop: Settings → System → **Database** → **Prepare to move to a new Mac…**. CLI:
  `watchtower db key recovery create [--json]`.
- It needs a `mac` key that loads on this Mac. A `dev` workspace is refused (its key file already moves
  with the folder), and so is a plaintext one (Migration Assistant carries it as is).
- It generates the phrase, writes `dbkey.recovery` (temp file, fsync, rename, fsync the folder, under the
  `dbkey.lock` flock) and shows the phrase **once**, with **Copy**. The text explains: "Migration
  Assistant will carry your data. On the new Mac, open Watchtower and enter this phrase." The same text
  says it also helps if this Mac stops working and the folder is recovered from another copy.
- The same action at any other time is the insurance use (b1): same button, same command.
- **Creating again replaces** the file: new salt, new phrase, and the old phrase stops working.
- **Forget Recovery Phrase…** (Desktop button with a confirm alert; `watchtower db key recovery forget`)
  deletes `dbkey.recovery`. Copies of the folder made earlier still hold the old file and still open with
  the old phrase; the alert says so.

**Unlock on the new Mac** (the database fails with `ErrKeyMissing` and `dbkey.recovery` is present):

- Desktop: the key-loss screen's first action is **Enter recovery phrase…** (§8). CLI:
  `watchtower db key recovery unlock [--phrase-stdin] [--json]`. The phrase is read from stdin (one line,
  for the Desktop) or from the TTY with no echo, never from argv. With neither, the command refuses.
- Steps, under the `dbkey.lock` flock:
  1. If the key already loads (another process unlocked first), report "already unlocked" and stop.
  2. Parse `dbkey.recovery` and check `key_id` against the sidecar.
  3. Normalize the phrase, derive, decrypt.
  4. Check that the key opens `watchtower.db`.
  5. Delete any SE key or wrapped item left under this `key_id` by a crashed earlier attempt, then create
     this Mac's SE key and wrapped item for the **same** DB key.
  6. Rewrite `dbkey.json` with `restored_at` (temp file and rename). If the sidecar was missing, it is
     written from the recovery file's `key_id`, which step 4 proved.
- `dbkey.recovery` is **kept** (O9 (a), ask #1227): the phrase still works with older copies of the folder anyway, so
  deleting the file would remove the insurance without retiring the phrase. The success text suggests
  making a new phrase or forgetting it once the move is done.
- **Failure exits** (each with a sentence, and a test):
  - wrong phrase (or a damaged file that still parses): "That phrase doesn't open this recovery file. Check it and try again."
    Nothing is written; the owner can try again. There is no lockout: at 120 bits an online guessing
    rate is irrelevant;
  - not a phrase (bad characters or length): reported before any derivation;
  - recovery file damaged (unparseable, wrong sizes, unknown format or KDF, iterations out of range):
    "The recovery file is damaged and can't be used." Start fresh, Check Again or Quit (§8.1);
  - recovery file from another workspace or key: "The recovery file belongs to a different Watchtower
    database." Start fresh, Check Again or Quit (§8.1);
  - the key opens nothing: reported the same way as another key, nothing written;
  - crash mid-unlock: every state is visible from the Keychain and the files, and a re-run repairs it
    (step 5 removes a half-made SE key; with both items present the key already loads);
  - two processes unlocking at once: the flock serializes them, and the second reports "already
    unlocked";
  - no `dbkey.recovery`: the screen offers Start fresh, Check Again and Quit (§8.1), and explains how to
    make a phrase on the old Mac and move again (§8).

**Security.** A copy of the folder without the phrase is ciphertext. A copy **with** the phrase is
readable, which is the same exposure the transfer file had. The phrase is generated by Watchtower, held
only by the owner, never written by Watchtower anywhere but the screen and `--json` stdout, and never
logged. On the clipboard it is marked concealed and cleared after two minutes if still there. Agents
cannot create, unlock or forget (§5.7).

## 6. Stage 3 — one-time encryption of existing installs

**Stage 3 revision (2026-12-14, board #1279, plan `docs/superpowers/plans/2026-12-14-db-encryption-stage3.md`):**
the plan's pre-flight read this section against the Stage 2 code. It keeps every rule of the approved
text and refines it where the code showed a gap: where the key comes from on a re-run (§6.2 step 0),
openers that re-read the header for each new connection (§6.4), the retire of the swapped-out
plaintext under the step's lock (§6.2 step 6), a swap back after a crash, only on positive proof that the key does not open the file
(§6.3), one run at a time, a disk without an atomic swap, the plaintext-copies rule (§9), the UI text
(§6.5) and the failure exits (§6.6). The refinements are listed in §13 as R1–R13 and the new owner
questions in §12.2 as O11–O16. **The owner approved the revision with no comments (ask #1282):** R1–R13
are accepted and O11–O16 are decided as recommended, (a). Where a refinement and the first wording
above it differ, the refinement is the rule.

**Ordering constraint (hard): #1286 lands before Stage 3 encrypts existing installs.** Stage 2's
`cache_size` measurement (§5.5, feature note) missed the bar: at the 64 MiB cache the inbox-mentions and
linkscan `LIKE` scans run about 1.4× and channel stats about 2.9× slower encrypted than plaintext. Stage 2
only encrypts new installs; Stage 3 would bring that cost to every existing one. So the Stage 3 launch
step (the Desktop wiring that runs `db encrypt` at launch) ships in no release before board target #1286
(incremental scans and a channel-stats rewrite; done = each of those scans within 1.2× of plaintext at
64 MiB) is merged. The Go engine and the CLI may merge earlier; nothing runs them at launch until then.
**Consequence:** Stage 2 and Stage 3 reach main in one umbrella PR (`feature/1275-db-encryption`; the
owner chose one PR for both, "Сначала этап 3", ask #1266), so that PR waits for #1286, and Stage 2's
new-install encryption waits with it. There is no feature flag. #1286 has its own plan.

*2026-12-19:* #1286 is merged into the umbrella (plan `docs/superpowers/plans/2026-12-19-db-encryption-1286-scans.md`;
mentions and linkscan judged on their incremental production shapes, channel stats rewritten on a
covering index plus a search-index prefilter). No rule above changes. Its re-measurement against the
bar (feature note, `cache_size`):
<!-- 1286-VERDICT -->

### 6.1 Where it runs

The step goes into the Desktop launch sequence, next to compaction:
**migrate → encrypt → compact → open → daemon**. It is `watchtower db encrypt --check --json`, then
`watchtower db encrypt --if-due --json`, with the same exit-code and JSON-last-line conventions as
`db compact` and the same splash with **Skip for now** at 15 s (SIGKILL 10 s after a Skip the child
ignored, as compaction does).

- **Due when:** `watchtower.db` or `agentlog.db` starts with `SQLite format 3\0`, or a crash leftover
  exists (§6.3). It is never due on a dev-kind or an unsigned build (G5 → the step reports
  `skipped: no_keychain`). *Refined (R8):* "dev-kind" is read from the workspace's files: with no
  `dbkey.json`, a new key is minted only when `dbkey.Store.Capability()` is `mac`; a dev or unsigned
  build and Linux (O1 (a)) report `no_keychain` and write nothing. A workspace that already has a
  sidecar (a new `watchtower.db` beside an old plaintext `agentlog.db`) encrypts the plaintext file
  with that sidecar's key, `mac` or `dev`, and never mints a second key. After three failed runs under
  one CLI version the step is not due until the version changes (`gave_up`, O12), and after a restore
  of the unencrypted copy (§6.3.1) it is not due under that version either (`restored`, R13).
- **Before the step** the Desktop ends chat sessions (`watchtower chat shutdown`, bounded) and stops
  the daemon (bounded stop on the daemon-start queue, the `databaseCompactionInProgress`-style start
  gate). The Desktop has not opened the database yet. The CLI itself refuses with exit 3
  (`daemon_running`) while a daemon runs, as `db compact` does; `--force` overrides.
- **One run at a time (R7).** The step holds a non-blocking flock on `<workspace>/dbencrypt.lock` for its
  whole run. A second `db encrypt` (a manual one during the launch's) reports `skipped: busy` and writes
  nothing.
- **Disk:** at least 2 × (`db_bytes` + `wal_bytes`) must be free on the volume (compaction's
  `freeDiskBytes`), summed over the files that are due (R10). If not, the step is skipped with a notice,
  as compaction's D3 does, and stays due. A copy that still fails with `SQLITE_FULL` is removed, and the
  run ends `skipped: disk` as well.
- **No other process may hold the file.** `PRAGMA wal_checkpoint(TRUNCATE)`, then
  `PRAGMA journal_mode=DELETE`, with a 2 s busy timeout. Leaving WAL needs exclusive access and fails
  while any other connection is open anywhere. On failure the step is skipped with `skipped: in_use` and
  a notice: "Some Claude Code sessions started before this update keep the database open; restart them
  to finish encryption." Thanks to Stage 1's idle close, current MCP servers hold no handle while idle.
  Any abort after the switch sets `journal_mode=WAL` back on the plaintext file before the step ends
  (R11).
- **SIGTERM** interrupts the export and the verification (`sqlite3_interrupt`). The temp file is
  removed, and the step stays due. *Refined (R5):* from the swap (§6.2 step 4) to the end of that
  file's retire (step 6) a SIGTERM is held, not acted on: those steps take milliseconds and every state
  in between is in §6.3, but an interrupted half is a crash state a running process can avoid. The
  held signal ends the run right after that file; the next file is not started.
- **A disk without an atomic swap (R6).** `renameatx_np(RENAME_SWAP)` failing with `ENOTSUP` or
  `EINVAL` (a volume that is not APFS or HFS+) skips the step with `skipped: unsupported_fs` and a
  notice; nothing is written. There is no two-rename fallback: between the two renames there would be
  no `watchtower.db`, and a creating open in another process would make an empty one.
- **A Mac without the app** (the CLI-only `Watchtower CLI.app`): O13.

### 6.2 Steps (per file: `watchtower.db`, then `agentlog.db`)

0. *(R1)* **The key**, once for both files, from the workspace's files alone. **Step 0 governs only a
   workspace with no swapped file** (no file F encrypted beside a plaintext `F.encrypting`). Once a
   swap has happened, the refined §6.3 table governs and step 0 is not consulted: the table, not this
   step, decides what a key that fails to load means there.
   - a `dbkey.json` → its key (`Store.Existing`); a key that fails to load ends the run with that key
     error and writes nothing (no automatic re-key, §5.2);
   - no `dbkey.json`, a `dbkey.json.pending` → `Store.Resume`: a pending key that loads is used as it
     is (a crashed earlier run minted it); one that is gone, with no encrypted database, is cleared and
     minted again, as `Store.ForNew` already does;
   - neither → `Store.Mint` (`mac` only, §6.1).
   With a `dbkey.json` the kind does not matter (R8): an existing **`dev`** sidecar beside a plaintext
   `agentlog.db` encrypts `agentlog.db` with that `dev` key, as a `mac` sidecar does with its key; no
   second key is ever minted for it.
1. Hold `PRAGMA locking_mode=EXCLUSIVE` on the source connection (one `*sql.Conn`, not `BEGIN EXCLUSIVE`:
   SQLite refuses the `ATTACH` of step 2 inside a transaction, Stage 2 Task 3). *Refined:* after the
   checkpoint and the switch to `journal_mode=DELETE` (§6.1), the connection sets the locking mode and
   runs one empty write transaction, so it holds SQLite's EXCLUSIVE lock until step 6 releases it:
   from then on no other process reads or writes the file. A hook arriving in the next ~2 s waits its
   500 ms / 1 s and fails open; that is accepted, as in compaction.
2. `ATTACH 'watchtower.db.encrypting' KEY x'…'` → `sqlcipher_export('enc')` → `user_version` copied →
   `DETACH` (`db.ExportEncrypted`).
3. Open the new file with the key and verify: `PRAGMA cipher_integrity_check`, `PRAGMA quick_check`,
   the same goose max version, the same `sqlite_master` count, and the same `count(*)` on a few big
   tables (`db.VerifyCopy`). Then set `journal_mode=WAL` and `fsync`. *Refined (R4):* for
   `watchtower.db` the copy also gets its `db_maintenance` record here (`last_compacted_version`,
   `compacted_at`, the encryption failure counter removed), so the swap carries it and nothing is
   written after the swap; and the verification connection is **closed** before the swap, which
   checkpoints the copy's WAL and removes `watchtower.db.encrypting-wal`/`-shm` (a WAL named after the
   temp file would otherwise stay behind, unpaired). A verification failure deletes the copy; there is
   no swap.
4. `renameatx_np(RENAME_SWAP)` swaps the two names atomically, then `fsync` the directory.
5. Write `dbkey.json` (only after the swap of `watchtower.db`; the key itself already exists:
   `Pending.Commit`, a no-op when `dbkey.json` already names this key) and delete the swapped-out
   plaintext file and its `-wal`/`-shm`. Record `last_compacted_version` in `db_maintenance`: the export
   is a fresh copy, so compaction is not due straight after (*refined:* written in step 3).
   *Refined (R3):* before anything is deleted, `db.VerifyKey` opens the swapped-in file with the key
   `dbkey.json` now names.
6. *(R3)* **Retire the plaintext**, still under step 1's lock (that connection now points at the file
   renamed `<file>.encrypting`): overwrite its first page with zeros and truncate it to one page,
   `fsync`, close the source connection (which releases the lock), unlink `<file>.encrypting` and
   `fsync` the directory. A process that opened the plaintext before the swap and was waiting for the
   lock now reads a file that is not a database and fails (`SQLITE_NOTADB`); it never writes into a
   file about to be deleted, and it never creates a `-wal`/`-shm`/`-journal` under the live name that
   would pair with the new file. An empty file would not do: SQLite treats it as a new database and
   would switch it to WAL.

The plaintext copies beside the database (§9) are listed after the last file.

### 6.3 Crash safety and rollback

Every state is recognisable from the files alone. The step runs again from the state it finds:

| Found | Meaning | Action |
|---|---|---|
| `watchtower.db` plaintext + `.encrypting` | crashed before the swap | delete `.encrypting`, redo |
| `watchtower.db` encrypted + `.encrypting` plaintext | crashed after the swap | delete the plaintext, write the sidecar if missing |
| `watchtower.db` encrypted, no `dbkey.json`, `dbkey.json.pending` whose key loads | crashed before the sidecar | promote the pending sidecar (`Pending.Commit`: rename to `dbkey.json`) |

Row 3 uses the **pending sidecar** of the Stage 2 key code (plan refinement, Stage 2 plan Decision 2):
the key is minted under the `dbkey.lock` flock by first writing `dbkey.json.pending` (key id and kind),
then creating the SE key and the wrapped item, and only then renaming the pending file to `dbkey.json`.
The first wording, "key_id from the only `com.watchtower.dbkey` item", is ambiguous: every workspace on
the Mac (scratch ones, set-aside ones) has its own item in the same group, and a crashed create can leave
one more. The pending file names the key, so the state is read from the workspace's files alone. Stage 3's
plan must use it: `dbkey.Store.Mint` before the swap, `Pending.Commit` after it, never a Keychain search.

*Refined (Stage 3 plan, R1–R3).* The same table, per file F (`watchtower.db` or `agentlog.db`), read
under `dbencrypt.lock` before the steps run, with what the code found missing:

| Found | Meaning | Action |
|---|---|---|
| F plaintext + `F.encrypting` (any content), with its `-wal`/`-shm` | crashed before the swap | delete them, then the steps; the key is resumed (§6.2 step 0), never minted twice |
| `dbkey.json.pending`, `watchtower.db` plaintext, no `.encrypting` | crashed between the mint and the export | the steps, resuming the pending key |
| F encrypted + `F.encrypting` plaintext | crashed after the swap, before the retire | the key loads (from `dbkey.json`, or the pending key, then `Commit`) and `db.VerifyKey(F)` passes → the retire (step 6) |
| F encrypted + `F.encrypting` plaintext, and **positive proof** that the key does not open F: a key loads and `db.VerifyKey(F, key)` fails with `ErrWrongKey`, or neither `dbkey.json` nor `dbkey.json.pending` exists | the key that encrypted F is gone | **rollback:** swap back, delete the encrypted file now at `F.encrypting`; for `watchtower.db`, clear a pending key that names that file's key (only through `DropPending`). The plaintext is as it was and the step is due again |
| the same, but the key fails to **load** with any error (`ErrKeyMissing`, `ErrLocked`, `ErrKeychain`, `ErrNoEntitlement`, an unknown OSStatus) | not proven: the Secure Enclave's status for a lost key is not verified on real hardware (Decision 15), so a load failure may be misread | **nothing changes and nothing is written**; the run ends with the key error and the step is due again at the next launch. The plaintext stays at `F.encrypting` (it is never retired without a verified key). Whatever the key error, the Desktop shows the R9 variant (§6.5: "couldn't read its database key", **Try Again** and **Restore Unencrypted Copy…**), never the key-loss screen and never Start fresh; the owner's way back is the restore (§6.3.1) |
| F encrypted + `F.encrypting` that is not plaintext (the retired, zeroed file, or a copy) | crashed during the retire | delete `F.encrypting` and its `-wal`/`-shm` |
| `watchtower.db` encrypted, no `dbkey.json`, `dbkey.json.pending` whose key loads | crashed before the sidecar | `Pending.Commit`; **every opener does the same** (`Store.Existing` promotes it under `dbkey.lock`), so this state never reaches the key screen or stops the daemon |

#### 6.3.1 Restoring the unencrypted copy (R13, O11)

A swap whose key never loads would otherwise leave the app on Try Again for good, with the data safe in
`F.encrypting`. The owner's way back is `watchtower db encrypt --restore-plaintext [--json]` (the
Desktop runs it from **Restore Unencrypted Copy…**; a Mac without the app runs it directly). It is
refused under an AI agent's markers (`refuseUnderAgent`), and while a daemon runs. It acts only in
the swapped state (some F encrypted beside a plaintext `F.encrypting`); otherwise `not_needed`.

1. Take `dbencrypt.lock` (held by another run → `busy`).
2. **Prove the key still fails (spec review of ask #1281).** For each swapped F, load the key that
   names F (`dbkey.json`, else the pending key) and `db.VerifyKey(F, key)`:
   - the key opens F → refuse with `key_works`, exit 1, nothing changed: "This database opens with its
     key, so there is nothing to restore. Watchtower finishes the encryption at its next launch." The
     Desktop then re-runs its check and goes the normal way, with no Restore button;
   - a **permanent** failure — `ErrKeyMissing`, `ErrWrongKey`, or neither `dbkey.json` nor
     `dbkey.json.pending` — allows the restore;
   - a **transient** one — `ErrLocked`, `ErrKeychain`, `ErrNoEntitlement`, `ErrCreateBusy`, an unknown
     OSStatus — refuses with `key_unavailable`, exit 1, nothing changed: "Watchtower can't read its
     database key right now. Unlock this Mac and try again."
   Then no connection may hold F: an exclusive `fcntl` lock on the dead-man byte of F's `-shm` (the
   byte every SQLite WAL connection holds a shared lock on while it is open) is taken without waiting
   (held → `in_use`, exit 5, nothing changed: "Another process still has the database open. Quit it
   and try again.") and kept until the swap-back is done. Frames already in F's `-wal` are set aside
   with F (step 6): without the key nobody can read them, and they are kept, not deleted.
3. `PRAGMA quick_check` on each plaintext `F.encrypting`, read-only; anything but `ok` →
   `copy_damaged`, nothing changed.
4. Write the marker `<workspace>/dbencrypt.restore` (`{"state":"restoring","version":…,"stamp":…}`,
   temp file, fsync, rename).
5. Swap F and `F.encrypting` back (`SwapFiles`), fsync the directory; release the `-shm` lock.
6. Rename the encrypted file now at `F.encrypting`, with its `-wal`/`-shm`, to
   `F.unreadable-<stamp>` (`-wal`/`-shm` paired as Start fresh pairs them); never deleted.
7. When no encrypted `watchtower.db` or `agentlog.db` is left, set `dbkey.json` and
   `dbkey.json.pending` aside as `<name>.unreadable-<stamp>` (the Keychain item stays: no prune, §11);
   with an encrypted file left (an `agentlog.db` restore beside a Stage 2 `watchtower.db`), the sidecar
   stays.
8. Rewrite the marker with `"state":"restored"`. While its `version` is this CLI version the step is not
   due (`skipped: restored`, no notice), so the next launch does not encrypt again with no key it can
   read; a new version tries again, with a fresh key.

A crash at any point is resumed from the files and the marker (`Inspect`): a `restoring` marker makes
`--restore-plaintext` and `--if-due` both finish the restore before anything else — steps 2–3 again
while the swap is not done, steps 6–8 after it — and never read the encrypted file at `F.encrypting` as a
leftover to delete. The exits: 0 `restored`; 1 `not_needed`, `key_works`, `key_unavailable`,
`copy_damaged`, `orphan_temp` (a plaintext `.encrypting` with no database beside it: the only copy, nothing
touched), `restore_unfinished`, `refused_under_agent`, `failed`; 3 `daemon_running`; 5 `in_use`; 6 `busy`.

**Why no write is lost.** Restoring sets F aside, so a write into F after the swap would be lost with
it. Writing F needs its key: SQLCipher refuses every page without it. Step 2 runs under
`dbencrypt.lock`, immediately before the swap-back, and allows the restore only when the key is proven
gone for good (missing, wrong, or no key file at all), so no process that starts now can open F; the
daemon is refused before the step; and the `-shm` lock, held from step 2 through the swap-back, proves
that no process that loaded the key earlier and cached it (keys are cached per process) still has F
open, so none can write between the proof and the swap-back. A transient failure is refused
because the key may load a moment later. The `--check` of the launch reports `restore_offered: true`
only after the same proof (without the lock), and the Desktop shows the button only then; the command
proves it again under the lock.

**Precedence.** Before any swap, §6.2 step 0 decides where the key comes from and a load failure ends
the run with nothing written. After a swap (a file F encrypted beside a plaintext `F.encrypting`), this
table decides, and the only undo is the rollback row, taken on positive proof alone: a key error is
never read as "the key is gone".

**The invariant:** a plaintext file is retired only after its encrypted copy has taken its name, the
key is committed in `dbkey.json`, and that key has opened the copy in this run. So no state loses data:
until then the plaintext is either under its own name or one swap away from it.

The plaintext original exists until the verified encrypted file has taken its name, so no state loses
data.

- **Rollback:** a binary from before Stage 2 cannot open an encrypted file. Problems in Stage 3 are fixed
  forward, never by a downgrade. *Corrected (Stage 3 docs):* a Stage 1 binary carries the SQLCipher
  engine but no key code, so it cannot open an encrypted file either; older versions of Watchtower
  cannot read the database once Stage 3 has encrypted it. The release notes of the Stage 3
  version say that older versions cannot read the database. *Refined:* within a run, "rollback" also
  names the swap back of the table above, the only case where the step undoes a swap.

### 6.4 Other processes during the step (R2, R3)

- **The daemon** is stopped first; the CLI refuses while one runs (§6.1). A daemon launchd starts
  during the step fails its open and is restarted by the launch's own `ensureDaemonRunning`.
- **Chat sessions** end first (`chat shutdown`), as before a compaction.
- **`watchtower mcp` servers.** An idle one holds no handle (Stage 1's idle close); a busy one makes
  the step `in_use`. *Refined (R2):* an opener decides plaintext or encrypted by the header **for each
  new connection**, not once per handle, so an MCP server that opened the file plaintext before the
  step keys its next connection after it, instead of failing every tool call with "file is not a
  database" until it is restarted. A connection that classified the file just before the swap and
  opened it just after fails with `SQLITE_NOTADB` and is retried once with the header read again.
  **The cache budget follows the connection (plan review, ask #1286):** a handle records the budget its
  opener asked for (`CacheCommand` for `watchtower mcp` and one-off commands, `CacheDaemon` for the
  daemon) even when it opened the file plaintext, and applies it to each connection that opens
  **keyed**; a plaintext connection keeps the engine's default as before (§5.5). So a long-lived MCP
  server that started before the step gets the 64 MiB encrypted budget on its next connection instead
  of scanning the encrypted file with the 2 MiB default. The first keyed connection of a handle that
  opened plaintext logs one line through the process's existing logger, once per handle: "The database
  is encrypted now; new connections use its key and the encrypted cache size."
  Whether a handle is keyed (`(*DB).Keyed()`) is a latch: true once the handle opened its file keyed or
  any of its connections has since, and never false again; nothing chooses a mode or a cache from it
  after the open (plan review of ask #1288).
- **Hooks** during the exclusive window wait and fail open (accepted, as in compaction). One that
  opened the file before the swap and waited meets the retired file (step 6) and fails open the same
  way.
- **Another `db encrypt`:** `skipped: busy`. A manual `db compact` at the same moment meets `in_use`
  or a busy error; the launch's own compaction runs after the step. `db start-fresh` and
  `db key recovery …` see a plaintext file as `not_needed`; in the window between the swap and the
  sidecar they reach the pending key through `Store.Existing` like every opener.
- **The Desktop** opens the database only after the step.
- **Time Machine and other backups.** `db migrate` re-applies the Time Machine exclusion right before
  the step (BACKUP-01), and `.encrypting` lives in the same excluded folder; the retired plaintext is
  zeroed before it is unlinked. Earlier backups, local APFS snapshots and freed blocks keep what they
  held (§1 "History").

### 6.5 UI text (canonical for Stage 3, O11)

Mockups of every state below, of the O15 damaged variant and of the O16 lines, with the host screens and
the shot plan: [docs/design/mockups/db-encryption-stage3/index.html](../../design/mockups/db-encryption-stage3/index.html).

- **Splash** (the launch splash, as compaction's): "Encrypting your database — <size>, <m:ss>" with
  "This happens once, after this update." under it; **Skip for now** from 15 s. With no size to report
  (a resumed run, whose check says 0 bytes) the line is "Encrypting your database — <m:ss>" (ask #1303).
- **Notices** (the main window's detail header, where compaction's notice shows; non-blocking, shown
  once per launch until dismissed):
  - disk: "Watchtower could not encrypt its database: it needs <N> free, <M> available."
  - in use: "Some Claude Code sessions started before this update keep the database open; restart them
    to finish encryption." (§6.1)
  - failed: "Watchtower could not encrypt its database. It will try again at the next launch."
  - gave up (O12): "Watchtower could not encrypt its database after 3 attempts. It will try again
    after the next update."
  - no atomic swap: "Watchtower could not encrypt its database: the disk it is on can't swap files
    safely."
  - Not due, `no_keychain`, Skip (interrupted), `daemon_running` and `busy` show nothing; they are
    logged.
- **Done notice** (Q3 (a), Q4 (a)): in the same slot, after a run that encrypted `watchtower.db` (not
  one that only encrypted `agentlog.db` beside a Stage 2 database), once per key, kept across launches
  until the owner answers it. "Your database is now encrypted, and its key stays on this Mac. Before you replace
  this Mac, prepare to move to the new one." **Prepare to move to a new Mac…** (opens Settings → System
  → Database with the Prepare sheet open, as the Home card's Create does, and ends the notice) and a
  close button (ends the notice).
  - With plaintext copies (§9), a second line: "Older unencrypted copies of your database are still in
    its folder: <names>." and **Delete N plaintext backups (<size>)…**, which asks first: title
    "Delete N plaintext backups?", message "They hold your Watchtower data without encryption. They
    are deleted from this Mac for good."; **Delete** (destructive) and **Cancel** (default). Done, the
    copies line goes and the rest of the notice stays. A refusal or failure keeps the line and shows
    the CLI's sentence under it. When the CLI gives no sentence (not found, the 60 s timeout, a crash
    or a non-zero exit with no answer line, a refusal with no `message`), the line under it is
    "Watchtower couldn't run the database command. The details are in the log."; the exit code,
    stderr or error go to the log only (ask #1303). A list of the copies that fails always shows the
    same sentence, under the notice text and below the copies line when copies remain (§9).
- **One prominent button** (desktop style guide): in the done notice **Prepare to move to a new Mac…**
  is the prominent button and **Delete N plaintext backups (<size>)…** a plain one; on the R9 variant
  **Try Again** is prominent and **Restore Unencrypted Copy…** plain; in each confirm **Cancel** is the
  default.
- **Precedence in the slot:** the daemon banner, then a Stage 3 notice, then compaction's notice
  (shown once the Stage 3 one is dismissed).
- **The key screen after a crash (R9).** An encrypted `watchtower.db` with no `dbkey.json` but a
  `dbkey.json.pending` (the sidecar commit did not happen), or an encrypted `watchtower.db` beside a
  plaintext `watchtower.db.encrypting` (a swap not yet retired, §6.3), is never key loss: the Desktop, which never
  writes key files, shows the "couldn't read its database key" variant (**Try Again**,
  **Report a Problem…**, **Quit**; no OSStatus line), never Start fresh, and **Try Again** runs the
  launch's database steps again, whose `db migrate` and `db encrypt` commit the pending key.
  In the swapped state, and only when the launch's check reports `restore_offered` (the key fails
  permanently, §6.3.1 step 2), the variant also offers **Restore Unencrypted Copy…** next to Try Again;
  with a transient key failure it offers Try Again alone. Its confirm: title "Restore the unencrypted copy?", message "Watchtower goes back to your
  database as it was before encryption. The encrypted copy is kept as an unreadable file, and
  encryption is not tried again until the next update."; **Restore** and **Cancel** (default). Working:
  a spinner and "Restoring…", the buttons disabled. Done: the launch's database steps run again and the
  app opens. `key_works`: the screen runs the launch's database steps again (Try Again's path), which
  finish the encryption. A refusal or failure keeps the screen with the CLI's sentence under the buttons
  (`copy_damaged`: "The unencrypted copy is damaged and can't be restored. Send a report with Report a
  Problem… so we can look into it."). When the CLI gives no sentence (it could not start, crashed or
  exited with no answer line, or refused with no `message`), the line under the buttons is "Watchtower
  couldn't run the database command. The details are in the log."; the exit code, stderr or error go
  to the log only, and the buttons and Restore again work as after any refusal (ask #1303).
- **Start fresh is refused in the swapped state** (any caller, the CLI included): `db start-fresh`
  answers `encryption_unfinished`, "Encryption of this database did not finish and its unencrypted copy
  is still beside it. Run `watchtower db encrypt --restore-plaintext` to go back to it, or open the
  Watchtower app.", exit 1, nothing renamed.
- New Stage 3 installs do not get the Home card (§8.1): their key was not minted by onboarding. The
  done notice is their one-time prompt.

### 6.6 Failure exits

Each has its test in the plan (Tasks 4–6, 8–10).

| Failure | CLI exit, `skipped` | State after | Desktop |
|---|---|---|---|
| a call fails during export or verification | 1, — (`error`; counted toward O12's cap) | the copy removed, `journal_mode=WAL` back, due | failed notice |
| the export or a check hangs | Skip at 15 s → SIGTERM → 4 `interrupted`; SIGKILL 10 s later | as a crash before the swap (§6.3 row 1), cleaned by the next run | nothing; the launch continues plaintext |
| crash or SIGKILL at any step | — | a §6.3 state | the next launch's step repairs it; an unfinished sidecar shows "couldn't read" with Try Again (§6.5) |
| two processes (daemon, hooks, MCP, CLI, a second `db encrypt`) | 3 `daemon_running` / 5 `in_use` / 6 `busy` | nothing written | in use: notice; the others: logged |
| a retry after any of these | — | §6.3 | — |
| a full disk | 2 `disk` (before or during the export) | nothing written / the copy removed | disk notice |
| a locked Keychain (before the first login) | 1, `error` with the key sentence (`locked`; not counted) | nothing written; a pending file from `Mint` is resumed or cleared next time | — (the Desktop does not run before login) |
| a Keychain error at mint (`OSStatus`) | 1, `error` (not counted) | the pending file stays, resumed or cleared next time | failed notice |
| no atomic swap on this disk | 7 `unsupported_fs` | nothing written | notice |
| a Time Machine or backup window | — | the folder is excluded (§6.4) | — |
| SIGTERM after the swap | held to the end of that file, then 4 `interrupted` | that file done, the next one due | — |
| the key never loads after a swap | the run's key error each launch | swapped state kept, nothing written | R9 variant with Restore Unencrypted Copy… |
| restore: copy fails `quick_check` / lock busy / daemon running / under an agent / crash mid-restore | 1 `copy_damaged` / 6 `busy` / 3 `daemon_running` / 1 `refused_under_agent` / resumed from the marker | nothing changed / nothing changed / nothing changed / nothing changed / §6.3.1 | the sentence under the buttons; a crash: the next launch finishes it |
| restore: the key opens F now / the key fails transiently / F still open in another process (`-shm` lock) | 1 `key_works` / 1 `key_unavailable` / 5 `in_use` | nothing changed | `key_works`: the launch steps run again; the others: the sentence under the buttons |

## 7. Interaction with #601 (revoke purge, lease)

#601's "Later" note says that with #603 the lease could lock by withholding the key. This design does not
do that in v1:

- **It would be policy, not cryptography.** Any binary in our access group can read the key. "Withholding"
  would only mean our own code refusing to open the database, and our own code can already refuse
  without a key change.
- **It is too coarse.** One key covers the whole database, while a lease is per source account. Locking
  everything because one corp account's lease ran out would also lock owner data (boards, memory).
- **So #601 keeps purge on lease expiry.** A real cryptographic lease (a key share released by a corp
  service) belongs with #608's corporate policy, if it is ever needed. #601's "Later" line should be
  updated to say this.

## 8. Key loss and recovery

**When the key is lost:**

- a new Mac, after Migration Assistant or a copy of the folder;
- an erase or reinstall of macOS;
- the owner deleting the item in Keychain Access;
- a Secure Enclave reset.

A login password change does not lose it.

**What happens then:**

- The opener finds an encrypted file and a `kind: "mac"` sidecar, but no item or no SE key. It returns
  `dbkey.ErrKeyMissing`, which is distinct from `ErrLocked` and from a wrong key.
- The Desktop shows one blocking screen, "Watchtower can't unlock its database on this Mac.", in the main
  window where the ambiguous-workspace screen shows today. What it offers depends on `dbkey.recovery`:
  - **recovery file present and matching the sidecar's `key_id`:** **Enter recovery phrase…** first
    (§5.8), then **Start fresh** and **Quit**. Body: "The key that opens it stays on the Mac that
    created it. Enter the recovery phrase you made on your old Mac.";
  - **no recovery file:** **Start fresh**, **Check Again** and **Quit**. Body: "The key that opens it stays on the Mac that created it, and this folder has no
    recovery file. If your old Mac still works, open Watchtower there, choose Settings → System →
    Database → Prepare to move to a new Mac…, then move again or copy its `dbkey.recovery` into this
    workspace folder and choose Check Again. Otherwise, start fresh.";
  - **recovery file damaged, or from another database:** the same buttons as with no file, with a body
    naming which of the two it is.
- **Start fresh** (after a confirm alert) renames `watchtower.db`, its `-wal`/`-shm`, `agentlog.db*`,
  `dbkey.json` and `dbkey.recovery` to `<name>.unreadable-<date>`, a `-wal`/`-shm` file to
  `<main>.unreadable-<date>-wal`/`-shm` so it stays paired with its main file (never deleted, so the
  set-aside database can still be opened later with its key or phrase) and runs onboarding.
- The daemon and the CLI fail with the same message and exit non-zero. Hooks fail open.
- **Recovery is the owner-held phrase only, and only when the owner made one.** There is no escrow, no
  iCloud Keychain and no file Watchtower writes on its own. Why a user-held phrase is acceptable and
  nothing automatic is:
  - the phrase is a second factor the owner holds outside the computer. A copy of the folder (a USB
    stick, a cloud-synced folder, a support bundle, an agent's `cp`) is still ciphertext without it,
    which is the promise of §1;
  - it exists only when the owner asks for it, is shown once, and can be replaced or forgotten;
  - anything automatic would break that promise: an iCloud Keychain item recovers the key for anyone who
    gets into the Apple account, on any Mac, with no act of the owner; an unprotected key file in the
    folder travels with every copy and makes encryption decorative; escrow to a Watchtower service adds a
    party that can read the data.
- Whether Watchtower should make backups on its own is Q3 (answered (a): manual only).

**Mockups** of every screen in §5.8 and §8 (the key screen variants, Start fresh, Enter recovery phrase,
Settings → System → Database, Prepare to move, Forget): [2026-12-12-db-encryption-mockups.html](2026-12-12-db-encryption-mockups.html);
shots of the host screens: [assets/2026-12-12-db-encryption/](assets/2026-12-12-db-encryption/). Settings → System has
no shot: rendering it reads the live install, so the mockup draws its existing sections dimmed.

### 8.1 UI text and layout (canonical)

This list is the source for every string and layout choice of the new screens. The plan's tasks and the
mockups follow it; where they differ, this list wins. Dates use the system's medium date style
("Dec 14, 2026").

- **Key screen** (main window, where `AmbiguousWorkspaceView` shows today; the app icon above the title
  as there). Title: "Watchtower can't unlock its database on this Mac." Default button per variant:
  recovery file ready → **Enter recovery phrase…**; no file, damaged, other database → **Check Again**;
  wrong key → **Report a Problem…**; locked to the signed app → **Quit**; key not available yet and
  couldn't read its key → **Try Again**.
  - No recovery file, body: "The key that opens it stays on the Mac that created it, and this folder has
    no recovery file. If your old Mac still works, open Watchtower there, choose Settings → System →
    Database → Prepare to move to a new Mac…, then move again or copy its `dbkey.recovery` into this
    workspace folder and choose Check Again. Otherwise, start fresh."
  - Damaged: "This folder's recovery file is damaged and can't be used. If your old Mac still works, make
    a new recovery phrase there and move again. Otherwise, start fresh." Other database: the same with
    "belongs to a different Watchtower database" in place of "is damaged and can't be used".
  - Wrong key (a key loads but does not open the file), body: "The key on this Mac doesn't open this
    database, and a recovery phrase can't help. Start fresh, or send a report with Report a Problem… so
    we can look into it." **Start fresh**, **Report a Problem…**, **Quit**.
  - Locked to the signed app, the title is replaced by the §5.4 sentence; **Quit** only.
  - Key not available yet, title: "Watchtower's database key is not available yet." **Try Again**, **Quit**.
  - Couldn't read its key, title: "Watchtower couldn't read its database key."; secondary text
    "OSStatus <n>"; **Try Again**, **Report a Problem…** (the app's existing item), **Quit**.
- **Start fresh confirm** (alert over the key screen). Title "Start fresh?"; message "Your current
  database is kept as an unreadable file and Watchtower starts empty. Accounts need to be connected
  again."; **Start Fresh** (destructive) and **Cancel** (default), as in the Forget confirm: one Enter never sets the database aside.
- **Enter recovery phrase sheet.** Title "Enter your recovery phrase"; a monospace field, hint "24
  letters and digits, in six groups of four"; **Cancel**, **Unlock** (disabled until the input normalizes
  to a phrase). Working: a spinner and "Unlocking…", the field disabled, Cancel and Unlock hidden. Wrong
  phrase: "That phrase doesn't open this recovery file. Check it and try again." under the field, the
  text kept. Done, title "Unlocked": "Your accounts keep working. Pair your iPhone again in Settings →
  Mobile. Your recovery phrase still works with copies of this folder: once you've moved, make a new one
  or forget it in Settings → System → Database." **Continue**.
- **Settings → System → Database** (a new section between Workspace and AI). Rows, each a label line:
  "Encrypted · the key stays on this Mac" (or "Encrypted with a development key (not bound to this Mac).
  Migration Assistant carries it as it is." / "Not encrypted yet. Migration Assistant carries it as it
  is."); for a `mac` key a second line "Recovery phrase: not set up" / "Recovery phrase: set up on
  <date>" / "Recovery phrase: damaged — make a new one" / "Recovery phrase: belongs to another database —
  make a new one"; after an unlock "Restored on this Mac on <date>". Buttons on the right of the section,
  `mac` key only: **Forget Recovery Phrase…** (only with a recovery file) and **Prepare to move to a new
  Mac…**.
- **Forget confirm** (alert). Title "Forget the recovery phrase?"; message "The recovery file is deleted
  from this Mac. Copies of your Watchtower folder made earlier still open with the old phrase.";
  **Forget** (destructive) and **Cancel** (default).
- **Prepare sheet.** Title "Prepare to move to a new Mac" in every state. Intro: "Use Migration Assistant to move from this Mac to the new one: it carries your Watchtower data and your account sign-ins. Your database stays locked to this Mac until you enter a recovery phrase on the new one. Keep the phrase somewhere safe even if you're not moving: it also opens a copy of your folder if this Mac stops working. Move Mac to Mac: Time Machine backups don't include Watchtower's data. Your iPhone needs to be paired again after the move." and, in secondary text, "Anyone with this phrase and a copy of your Watchtower folder can read your data.", plus "This replaces your current recovery phrase; the old one stops working with this
  Mac's file." when a file exists; **Cancel** and **Create Recovery Phrase** / **Replace Recovery
  Phrase**. Working: a spinner, no buttons. Phrase: the phrase in six monospace groups, "Write it down or
  save it in your password manager. Watchtower can't show it again.", **Copy** (its label reads
  "Copied" for two seconds) and **Done**. Error: the CLI's sentence and **Close**.
- **Home card** (O7 (b)): at the top of Home, above the first zone, once after onboarding, on a new
  Stage 2 install only (a `mac` sidecar made at onboarding, never restored, and no recovery file).
  Text "Your Watchtower data is locked to this Mac. Create a recovery phrase so you can move it to a new
  Mac."; **Create Recovery Phrase…** opens Settings → System → Database with the Prepare sheet open;
  **Not Now** dismisses it for this key: it never returns for the same key, and only a new key minted by
  the onboarding after Start fresh shows it once more (plan review round 3, ask #1230).
  *Stage 3 note:* "made at onboarding" means minted while that onboarding ran: the key id onboarding
  started with is remembered, and a finish on the same key records nothing, so a re-run of onboarding
  on an install that Stage 3 encrypted never makes its key eligible (a Stage 2 deferral, fixed in the
  Stage 3 plan; no text changes).

**Stage 3 additions (O15 (a), O16 (a), ask #1282).** The strings for the two decided questions; drawn in [docs/design/mockups/db-encryption-stage3/index.html](../../design/mockups/db-encryption-stage3/index.html)
(sections 5 and 6):

- **Damaged database** (O15). A file that a loading key does not open, and that cannot be a SQLCipher
  database (shorter than one page, or a size that is not a whole number of pages), or whose sibling
  file opens with the same key, is reported as damaged, not as a wrong key. Key screen: the title as
  for key loss, body "This database file is damaged and can't be opened. Start fresh, or send a report
  with Report a Problem… so we can look into it."; **Start fresh**, **Report a Problem…** (default),
  **Quit**. CLI sentence: "The database file is damaged and can't be opened." (code `damaged`).
- **Settings → System → Database, a `mac` key that does not load** (O16, m8): a third line under the
  two, the key screen's title for that failure ("Watchtower's database key is not available yet." /
  "Watchtower couldn't read its database key." / …); Prepare stays hidden, as now.
- **The recovery commands cannot run** (O16, m9): the Prepare sheet's error state and the Forget error
  show "Watchtower couldn't run its watchtower command: <the system's reason>." instead of the
  system's text alone.
- **A recovery file that exists but cannot be read** (O16, m10: permissions, an I/O error) is no
  longer "damaged": "Recovery phrase: couldn't read the recovery file", and `db key status --json`
  reports `recovery: "unreadable"` (Swift's `RecoveryFileState.unreadable`). The key screen treats it
  as the damaged variant, whose advice (make a new phrase on the old Mac) still holds.

## 9. Plaintext copies around the database (list only — #604 decides)

Owned by #603 (handled in Stage 3):

- **`watchtower.db.bak-*` and other plaintext SQLite copies beside the database.** No code here writes
  them, but installs have them (one held 586 MB). The step finds them by the `SQLite format 3` header
  and does not delete them silently (Q4).
  *Refined (Stage 3 plan, R12):* a plaintext copy is a regular file directly in the workspace folder
  (no symlink, no subfolder: the hub's `.hub/` files are not looked at) whose first 16 bytes are
  `SQLite format 3\0`, other than `watchtower.db`, `agentlog.db`, their `-wal`/`-shm`/`-journal` and the
  step's own `.encrypting` files. `watchtower db plaintext-copies [--json]` lists them;
  `watchtower db plaintext-copies --delete <name>… [--json]` deletes the named ones with their
  `-wal`/`-shm`/`-journal`, after checking each again (still a plaintext copy by this rule; if any
  named file is not one, nothing is deleted: "<name> is not a plaintext copy of the database any more;
  nothing was deleted."). `--delete` is refused under an AI agent's markers, as `db start-fresh` is (§5.7).
  The done notice (§6.5) offers the delete. When `db plaintext-copies` gives no sentence of its own
  (not found, timed out after 60 s, crashed or exited non-zero with no answer line, refused with no
  `message`), the notice shows "Watchtower couldn't run the database command. The details are in the
  log." and logs the details (ask #1303); a delete's own `message` still shows as is. A failed list (at
  a relaunch, or after a delete) always shows that fixed sentence, whether or not the CLI gave a
  `message`: the list's `message` is a raw Go error that may carry a path, so it goes to the log only,
  with the other details. The sentence shows under the notice text, below the copies line when copies
  remain; a new delete clears it. A list that runs and finds no copies shows nothing, as before.
- **The step's own leftovers** (`.encrypting`, the swapped-out plaintext, `-wal`/`-shm`), handled by
  §6.3.
- **`agentlog.db`**, encrypted with the same key in Stage 3. The emptied legacy 00116 tables sit inside
  `watchtower.db` and are therefore encrypted.

For #604 (not designed here):

- `daemon.log`, `watchtower.log`, `sessions.log`, `session-host.log`, `dblock.jsonl`;
- per-account credential and token JSON files;
- the memory vault and automation drafts (`automation-drafts/`);
- recordings and transcript files outside the database;
- the MobileHub sidecar (`hubstate.db`, `transport.db`, `SliceAssets/`);
- the `dbkey.dev` file of dev workspaces;
- `dbkey.recovery` holds the key only encrypted under the owner's phrase (§5.8); it is not a plaintext
  copy.

Outside our control, said in the guide: Time Machine, APFS local snapshots, freed SSD blocks, and copies
the owner made.

## 10. Test strategy

- **Stage 1 (Go):**
  - the whole existing suite on the new engine, on Linux CI (OpenSSL) and macOS locally;
  - `TestDriverValueParity` (§4.1);
  - lockmetrics `busy`/`tx` event tests with mattn error codes;
  - the `?`-in-path DSN test;
  - FTS5, JSON1 and `bm25` smoke tests;
  - a VACUUM of a plaintext file through SQLCipher, the spike's footnote 1, as a regression test,
    investigated before Stage 1 ships.
- **Stage 1 (Swift):** the whole Desktop and Kit suites on the fork, the Go↔Swift interop test (§4.3)
  in the macOS CI job, and `make mobile-test`.
- **Stage 2:**
  - `internal/dbkey` with a fake Security backend: create under the lock (two racing creators → one
    key), read, `ErrLocked`, `ErrKeyMissing`, no file-keychain fallback (asserted on the query
    dictionary, as `SecItemKeychainBackend.addAttributes` is tested);
  - a Go↔Swift fixture test on item names, the sidecar and ECIES (a blob made on one side opens on the
    other with an in-memory SE stand-in);
  - the dev provider; a refused `mac` DB on a build without the entitlement;
  - `db shell` (`-c`, `--json`, refused `--write` under an agent);
  - the recovery file: create → unlock in a workspace whose Keychain has no key → the same key and the
    data opens; a wrong phrase, not a phrase, a damaged file, a file from another `key_id`, a key that
    opens nothing, a crash mid-unlock, two unlockers at once, and replace (the old phrase stops working);
    the Go↔Swift recovery fixture (header rules and phrase normalization);
  - the phrase on the pasteboard: written with the concealed type (`org.nspasteboard.ConcealedType`)
    and kept to this Mac (`prepareForNewContents(with: .currentHostOnly)`, so Universal Clipboard never
    carries it), cleared after two minutes only if the pasteboard still holds it (its `changeCount` is unchanged), and
    left alone if the owner copied something else meanwhile — tested with an injected pasteboard and
    clock, no real wait;
  - the `cache_size` measurement (§5.5): raw numbers on the board, the verdict in the feature note (O6);
  - manual G1–G9 checks on a notarized build, kept in the feature note. *Moved to the release check
    (Decision 15, owner, ask #1262):* the owner's half of the Stage 2 manual checks (G2 with the screen
    locked, the second macOS account, the new screens by eye, key loss and the phrase, Start fresh, G8,
    G9) runs on the release build, not before the merge. The release check also covers two items from
    the Stage 2 final review: the status the Secure Enclave really returns for a key wrapped on another
    Mac (expected `errSecParam`, -50, in the OSStatus domain) and that a copied recovery phrase stays off
    Universal Clipboard (`.currentHostOnly`). Stage 3's own manual checks join the same release check.
- **Stage 3:**
  - `db encrypt` table tests for each crash state in §6.3, done with seams that stop between steps;
  - the disk rule, `in_use` (a second connection open → skipped, nothing written), SIGTERM;
  - the verification failure path (a corrupted export → no swap);
  - rowids preserved (the `TestCompact_PreservesRowids` shape);
  - one run on a copy of a real install (never on the live file).
  - *Added by the Stage 3 plan:* every row of the refined §6.3 table (rollback included) and every row of
    §6.6; the key's origin (sidecar, resumed pending key, new `mac` key; `no_keychain` for dev, unsigned
    and Linux); `Store.Existing` promoting a pending key; an MCP-style pool that opened the file
    plaintext keying its next connection after the swap; a process that opened the plaintext before the
    swap meeting the retired file (`SQLITE_NOTADB`, no `-wal`/`-journal` created under the live name);
    no `.encrypting-wal` left after the swap; `journal_mode=WAL` restored after an abort; a SIGTERM
    after the swap held to the end of that file; `busy`, `unsupported_fs`, the failure cap; the
    plaintext-copies rule and its delete (refused under an agent); the Desktop step (splash, notices,
    Skip, quit, Try Again after an unfinished sidecar) with stub CLIs.
- **Tests that spawn processes** (the in_use probe holder, hooks during the exclusive window) reap their
  process group, per CLAUDE.md.

## 11. Simplification cuts

- **One key per workspace**, shared by both database files: no per-file keys or derivation.
- **No rotation in v1.** The SE wrap could rotate the wrapping key without rewriting data, but nothing
  asks for it; `PRAGMA rekey` stays unused.
- **No escrow and no iCloud.** The owner-held recovery phrase, made only when the owner asks, is the
  only way out (§8).
- **No transfer or export file.** Migration Assistant moves the folder; the phrase moves the key.
- **No plaintext export or `db decrypt`.** Support uses `db shell`, and downgrades are fixed forward.
- **No database split.** Session state stays in `watchtower.db`; the spike showed hooks are fine.
- **The phone and the hub sidecar stay unkeyed**; they already hold sealed data.
- **No Intel release binary, and no keyed Linux databases.** goreleaser is deleted rather than ported to
  cgo cross-builds; the native Linux CLI of the Go hub keeps plaintext databases (O1 (a)).
- **No full `sqlite3` clone**: about six dot-commands.
- **No lease lock** (§7).
- **No key broker or socket** unless gate G1/G4 fails.
- **Encryption doubles as compaction** on the day it runs.
- **No Keychain prune in v1:** items of set-aside databases stay; `db key status` lists items whose
  key_id matches no sidecar in this workspace. Start fresh keeps the old key on purpose, so a set-aside
  `.unreadable` database can still be opened if its files come back. Keys of scratch workspaces from the
  Stage 2 manual checks stay too; their key ids are recorded on the board.

## 12. Open questions for the owner

**Q1. Dev builds (unsigned / no profile).**

- (a) A `dev` key file in the workspace (0600, no SE), the same encrypted code path, and dev builds
  refused on a `mac` database.
- (b) Dev builds keep plaintext databases.
- (c) Dev builds must be signed with the profile.

**Recommendation: (a).** It tests the real path and keeps dev builds off the live database.

**Q2. Keep the Secure Enclave wrap?** A `ThisDeviceOnly` data protection item is already protected by
class keys held in the Secure Enclave on Apple silicon. The extra SE key adds about 4.5 ms per open and
a second Keychain object.

- (a) Keep it, as #603 says: a stolen copy of the Keychain database is useless off this SE.
- (b) Cut it: the plain `ThisDeviceOnly` item only.

**Recommendation: (a).** It is cheap and is what CASA reviewers expect to read.

**Q3. Automatic backups, given there is no recovery key.**

- (a) Manual only: the transfer file, made when the owner asks.
- (b) A weekly transfer backup to a folder the owner picks, under a passphrase shown once at setup.
- (c) None, and the guide warns.

**Recommendation: (a) in v1, with a one-time notice after Stage 3**: "Your database is now tied to this
Mac. Make a transfer file before you replace it." (b) can come later if asked.

*Revised 2026-12-12 (board #1277):* the transfer file is replaced by the recovery phrase (§5.8), so (a)
now reads "manual only: a recovery phrase, made when the owner asks", and the Stage 3 notice says
"Prepare to move to a new Mac before you replace it." New Stage 2 installs get the one-time Home card
(O7 (b), ask #1227).

**Q4. Old plaintext `.bak` copies found beside the database.**

- (a) The encryption notice lists them, with **Delete N plaintext backups (size)**.
- (b) Delete them automatically during the step.
- (c) Leave them alone, and only say so in the guide.

**Recommendation: (a).** They hold everything the encryption protects, but they are the owner's files.

### 12.1 Stage 2 questions (open, ask #1221)

Q1–Q4 above were answered on 2026-10-21. The questions below came up while planning Stage 2 and the
recovery-phrase revision. **Decided 2026-12-12 (ask #1227): each as recommended.** The alternatives stay
below for the record.

**O1. Headless Linux hosts** (the spec assumed no Linux binary; one ships now).
- (a) New Linux workspaces stay plaintext; the guide says FileVault-like disk encryption is the owner's.
- (b) A `dev` key file beside the database.

**Recommendation: (a).** A key file beside the file protects nothing. *If (b):* Task 1 of the plan adds
the Linux provider; nothing else changes.

**O2. The CLI-only Mac download becomes a `Watchtower CLI.app` bundle.** A bare Mach-O cannot carry a
provisioning profile, so it has no Keychain access and no Mac-bound key.
- (a) Ship the bundle; the headless guide changes. G8 checks it.
- (b) Keep the bare binary; a headless Mac without the app stays plaintext (like O1 (a)).

**Recommendation: (a).** *If (b):* G8 is dropped and headless Macs are listed as not covered in §1.

**O3. `Contents/MacOS/watchtower` stays as a compatibility symlink** into the helper bundle.
- (a) Keep it, so `install.sh` links and existing hook command lines survive the update. G7 checks it.
- (b) Drop it; those links break once and are re-made on the next launch.

**Recommendation: (a).** *If G7 fails:* (b) is forced.

**O4. `db key recovery forget` under a coding agent.**
- (a) Refused, like `create`, `unlock` and `start-fresh`.
- (b) Allowed.

**Recommendation: (a).** An agent could silently delete the only way onto a new Mac. *If (b):* one
line in §5.7 and one test change.

**O6. Where the `cache_size` measurement goes.** §10 originally said "recorded in the plan"; the house
rule keeps numbers read off an install out of the repo.
- (a) Raw numbers on the board; the verdict (bar met or not, sizes chosen) in the feature note.
- (b) Numbers in the repo, rounded and anonymised.

**Recommendation: (a).**

**O7. Do new Stage 2 installs learn about the recovery phrase?** Without one, a lost or replaced Mac
means the local-only data (boards, asks, chats, automations, transcripts, memory) is gone.
- (a) Only the guide page, a Learn card, and the Settings → System → Database status line
  ("Recovery phrase: not set up").
- (b) (a) plus a one-time card on Home after onboarding: "Your Watchtower data is locked to this Mac.
  Create a recovery phrase so you can move it to a new Mac." with **Create Recovery Phrase…** and
  **Not Now**. Dismissed once, never shown again (for that key: a new key after Start fresh shows it
  once more, as approved in the plan review, ask #1230).
- (c) A phrase step inside onboarding.

**Recommendation: (b).** It answers "can customers lose data" without adding an onboarding step.
*If (a):* the card and its test are dropped. *If (c):* onboarding gets a step and the mockups change.

**O9. Keep `dbkey.recovery` after a successful unlock on the new Mac?**
- (a) Keep it; the success text suggests making a new phrase or forgetting the old one.
- (b) Delete it after unlock.

**Recommendation: (a).** The phrase still opens any older copy of the folder, so deleting the file
removes the insurance without retiring the phrase. *If (b):* a new step after step 6 of the unlock flow (§5.8) deletes
the file and the success text changes.

**O10. Who writes the Keychain.**
- (a) Only Go: the CLI creates, unlocks and forgets keys under `dbkey.lock`; the Desktop runs the CLI for
  them and only reads keys (and the recovery file's header).
- (b) Both sides write, each under the same flock.

**Recommendation: (a).** One writer means one lock discipline and one fixture direction (Go makes, Swift
reads), which G6 checked. *If (b):* the Swift side gets the create/unlock code and the fixture runs both
ways; Tasks 11, 12 and 14 grow.

### 12.2 Stage 3 questions (decided, ask #1282)

These came up while planning Stage 3 (board #1279). **Decided 2026-12-14 (ask #1282, the spec approved
with no comments): each as recommended, (a).** The alternatives and refusal notes stay below for the
record; the plan builds (a) only.

**O11. The Stage 3 screens and text (§6.5).** Q3 (a) and Q4 (a) decided that a notice follows the
encryption and lists the plaintext backups with a delete button; §6.5 is the first concrete text and
placement: the splash line, five failure notices, the done notice with **Prepare to move to a new
Mac…** and **Delete N plaintext backups (<size>)…** behind a confirm, the slot precedence, the done
notice kept across launches until answered, and the CLI `db plaintext-copies` that the delete runs
(refused under an agent), and the R9 key-screen variant's **Restore Unencrypted Copy…** button with
its confirm, backed by `db encrypt --restore-plaintext` (§6.3.1). **This changes Q3 (a)'s "one-time notice":** Q3 meant a notice shown once;
§6.5 keeps the done notice across launches until the owner presses Prepare to move… or closes it, so a
launch the owner did not look at does not lose it.
- (a) As in §6.5 and the mockups
  ([docs/design/mockups/db-encryption-stage3/index.html](../../design/mockups/db-encryption-stage3/index.html)).
- (b) Other text or placement, given by the owner.

**Recommendation: (a).** It reuses the compaction splash and notice slot the owner already knows, and
the Prepare route the Home card already uses. *If (b):* the Desktop tasks (8–10) wait for the new text;
the Go engine and commands ship unchanged. *If the owner refuses only the "kept across launches" part:*
the done notice follows Q3 as decided: it shows once, on the launch that encrypted, and is gone after
that launch whether or not it was answered (no UserDefaults key). *If the owner refuses the Restore
button:* `watchtower db encrypt --restore-plaintext` stays as the only way back (the guide's
troubleshooting page names it, and `db start-fresh`'s refusal sentence too); the key screen keeps Try
Again only.

**O12. A failure cap for the step.** A run that fails (an export or verification error) costs a few
seconds at every launch until the next update fixes the cause.
- (a) As compaction: after 3 failures under one CLI version the step is not due (`gave_up`) and the
  gave-up notice shows once; a new version tries again. Busy, disk, in use, interrupted and Keychain
  failures are not counted.
- (b) No cap: every launch tries again and shows the failed notice.

**Recommendation: (a).** *If (b):* the counter and the gave-up notice are dropped from Tasks 4, 6 and
8; nothing else changes.

**O13. Macs that run Watchtower without the app** (the CLI-only `Watchtower CLI.app`, O2). The step is
a Desktop launch step, so such a Mac stays plaintext.
- (a) The owner runs `watchtower db encrypt` once (the guide's headless page says when and how); the
  daemon logs one line at its start while the step is due: "The database is not encrypted yet. Stop
  the background sync and run `watchtower db encrypt` to encrypt it."
- (b) The daemon runs the step itself at its start, before it opens the database, with the same rules.

**Recommendation: (a).** Few installs, an owner at a terminal anyway, and no surprise exclusive window
on a host that serves a phone. *If (b):* Task 7 adds the step to `runSyncDaemon`'s start (the daemon
holds no handle yet), with a test that a due workspace is encrypted before the first cycle.

**O14. `watchtower service install` starts a loaded but stopped agent.** After a permanent key failure
the daemon exits cleanly and launchd leaves its agent loaded and stopped; `service install` does
nothing for it today, so the daemon's hint names `launchctl kickstart gui/<uid>/…`, which is wrong on
a Mac with no console login (the agent sits in `user/<uid>`).
- (a) `service install` kickstarts the agent in the domain it is loaded in when it is loaded but not
  running; the hint and the guide then say "run `watchtower service install`, or open the Watchtower
  app".
- (b) `service install` unchanged; the hint names the domain the agent is really loaded in.

**Recommendation: (a).** One command that always works. *If (b):* Task 7 only fixes the hint's domain.

**O15. A damaged database is not a wrong key** (Stage 2 final review m7). Today a damaged file that a
loading key cannot open reads as "The key on this Mac doesn't open this database…".
- (a) A `damaged` code and key-screen body (§8.1 Stage 3 additions), told apart by the file's size
  (not a whole number of pages) or by the same key opening `agentlog.db`.
- (b) Keep the wrong-key text for both.

**Recommendation: (a)** — the same buttons, a truthful sentence for support. *If (b):* Task 12 is
dropped.

**O16. Wording on three rare failures** (Stage 2 final review m8–m10): Settings → Database with a key
that does not load, the recovery commands failing to run, and a recovery file that exists but cannot
be read (§8.1 Stage 3 additions; m10 adds the `unreadable` value to `db key status --json`'s
`recovery`).
- (a) As in §8.1's Stage 3 additions.
- (b) Leave them.

**Recommendation: (a).** *If (b):* Task 11's m8–m10 part is dropped.

## 13. Decisions

| Decision | Source |
|---|---|
| SQLCipher in stages (option A of the spike #602) | owner, spike review |
| Q1 (a) dev key file; Q2 (a) keep the SE wrap; Q3 (a) manual only; Q4 (a) list `.bak` copies in the Stage 3 notice | owner, ask #483 (2026-10-21) |
| Stage 2 gate G1–G6 passed under the owner's team profile (G2 run by the owner with the screen locked) | gate run 2026-12-12, `docs/features/db-encryption.md` |
| Moving to a new Mac: Migration Assistant plus a recovery phrase (b2: made on demand in Settings, b1: any time as insurance); the transfer export/import file is dropped | owner, in the session of 2026-12-12 (board #1277, decision recorded on the board) |
| Only Go writes the Keychain; the Desktop unlocks by running the CLI and reads only the recovery file's header | owner, ask #1227 (O10 (a)) |
| O1 (a), O2 (a), O3 (a), O4 (a), O6 (a), O7 (b), O9 (a), O10 (a) | owner, ask #1227 |
| §5.6: the file's header decides plaintext vs encrypted, the sidecar names the provider (a new `agentlog.db` beside a plaintext `watchtower.db` stays plaintext) | plan refinement (Stage 2 plan Decision 1), shown to the owner in the plan review (ask #1228) |
| §6.3 row 3: a pending sidecar `dbkey.json.pending` makes key creation crash-safe; Stage 3 mints before its swap and commits after it | plan refinement (Stage 2 plan Decision 2), shown to the owner in the plan review (ask #1228) |
| G9 runs Mac to Mac through Migration Assistant; a second macOS user is only an earlier dry run of the phrase unlock | plan refinement (Stage 2 plan Task 18), shown to the owner in the plan review (ask #1228) |
| The Home card's dismissal belongs to one key: after Start fresh the new key shows it once more (§8.1, O7) | plan review round 3, approved by the owner (ask #1230); spec text aligned in the pre-flight scan |
| §5.8's key-loss failure bullets offer Check Again as §8.1 does; Swift reads the Keychain through its own no-prompt queries, not the Kit's backend (§5.1) | pre-flight scan of the Stage 2 plan (consistency fixes, no behaviour change) |
| R1: Stage 3 takes its key from the workspace's files (an existing sidecar, a pending key resumed after a crash, else a new `mac` key); `Pending.Commit` is a no-op when `dbkey.json` already names the key; `Store.Existing` promotes a pending key that loads beside an encrypted `watchtower.db` (§6.2 step 0, §6.3) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R2: every Go opener (`Open`, `OpenExisting*`, `OpenReadOnly`, keyed `OpenSidecar`) reads the file's header for each new connection, not once per handle (§6.4). **What changes per process:** the daemon (one warm connection, `KeepConnectionWarm`) reads it once per reconnect, so in practice once per start; hooks and one-off CLI commands open one or two connections, so one more read each; `watchtower mcp` and other long-lived processes read it each time an idle-closed connection reopens, and after Stage 3 their next connection is keyed instead of failing. On a plaintext file nothing else changes; on an encrypted one the key source is asked as before. **Cost:** one read of the first 16 bytes (`dbfile.Classify`, at most about 100 bytes with the open and close) per new connection, beside the connection's own open; no lock, no Keychain call for a plaintext file. A connection that classified just before the swap and fails `SQLITE_NOTADB` is retried once. The cache budget an opener asked for is applied to each keyed connection, so such a process also gets the encrypted cache size, with one log line per handle (§6.4, plan review of ask #1286) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R3: the swapped-out plaintext is retired under the step's lock (first page zeroed, then unlinked) only after the sidecar is committed and the key opened the copy; a crash after the swap swaps back only on positive proof that the key does not open the file (§6.2 steps 5–6, §6.3) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R4: the copy gets its `db_maintenance` record before the swap, and its verification connection is closed before the swap (no `.encrypting-wal` left) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R5: a SIGTERM from the swap to the end of that file's retire is held, then ends the run | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R6: a volume without an atomic swap is `skipped: unsupported_fs` with a notice, never a two-rename fallback | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R7: one run at a time under `dbencrypt.lock` (`skipped: busy`) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R8: "never due on a dev-kind build" is read from the files: no mint unless `Capability()` is `mac`; a workspace with a sidecar (`mac` or `dev`) encrypts a plaintext `agentlog.db` with that key | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R9: an encrypted `watchtower.db` with only a pending sidecar shows the key screen's "couldn't read its database key" variant with Try Again (which re-runs the launch's database steps), never Start fresh (§6.5) | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R10: the disk rule sums the files that are due; R11: `journal_mode=WAL` is set back after an abort | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282) |
| R12: the plaintext-copies rule and `db plaintext-copies` (§9), refused under an agent with `--delete` | plan refinement (Stage 3 plan), approved by the owner with the spec (ask #1282), decided together with O11 |
| The Codex `PreToolUse` ask guard prints nothing on stderr on a failure before its denial, as PROJ-13 already says for every agent (Stage 2 parked item); a supporting guard test is added, no contract text changes | Stage 3 plan; PROJ-13's text already requires it (owner-approved, ask #189); approved by the owner with the spec (ask #1282) |
| Decision 15: the owner's half of the Stage 2 manual checks (G2 locked, second account, screens by eye, key loss and the phrase, Start fresh, G8, G9) runs on the release build; the release check also covers the real Secure Enclave status for a key wrapped on another Mac (expected `errSecParam`, -50, OSStatus domain) and `.currentHostOnly`; Stage 3's manual checks join it (§10) | owner, ask #1262 («Забей на релизе проверим») |
| Ordering: Stage 3's launch step ships in no release before #1286 (incremental scans, channel-stats rewrite; ≤ 1.2× plaintext at 64 MiB) is merged (§6) | Stage 2 measurement (feature note: bar missed, 1.4× / 2.9×), raised in the spec review of ask #1277; recorded as a constraint, approved by the owner with the spec (ask #1282) |
| After a swap, the rollback happens only on positive proof (a loaded key fails `VerifyKey`, or no sidecar and no pending file); any key-load error leaves the files and retries at the next launch; step 0 governs before a swap, the §6.3 table after it (§6.2, §6.3) | spec review of ask #1277 (round 1), part of R3, approved by the owner with the spec (ask #1282) |
| R13: in the swapped state the owner can restore the unencrypted copy (`db encrypt --restore-plaintext`, refused under an agent and while the daemon runs, refused unless the key is proven to fail permanently under the lock right before the swap-back — `key_works`, `key_unavailable` — and no connection holds F (spec review of ask #1281); the encrypted file and the new key's sidecar set aside, never deleted; not retried until the next CLI version; crash-safe through a marker) and Start fresh is refused there (`encryption_unfinished`); the Desktop shows the R9 variant whatever the key error (§6.3, §6.3.1, §6.5) | spec review of ask #1278 (round 2), approved by the owner with the spec (ask #1282); the button is part of O11 |
| O11–O16 (§12.2) | owner, ask #1282: each as recommended, (a) |
| Q3 (a)'s one-time notice after Stage 3 is superseded by O11 (a): the done notice is kept across launches until the owner presses Prepare to move… or ✕ (§6.5) | owner, ask #1282 (O11 (a)) |
| §6.5 splash with no size to report (a resumed run, 0 bytes): "Encrypting your database — <m:ss>" | owner, ask #1303 |
| §6.5, §9: a restore or a plaintext-copies delete that gives no sentence of its own (not found, timeout, crash, non-zero exit with no answer line, a refusal with no `message`) shows one fixed sentence, "Watchtower couldn't run the database command. The details are in the log."; the details go to the log only; the restore's or the delete's CLI `message` still shows as is. A failed plaintext-copies list always shows the fixed sentence; its `message`, if any, goes to the log only (a raw Go error that may carry a path) | owner, ask #1303 |
| Ordering consequence: the umbrella `feature/1275-db-encryption` PR into main carries Stage 2 and Stage 3 together (the owner chose one PR for both, "Сначала этап 3", ask #1266), so with the #1286 ordering it waits for #1286 to merge; no feature flag | owner, ask #1266; plan review of ask #1286 |
