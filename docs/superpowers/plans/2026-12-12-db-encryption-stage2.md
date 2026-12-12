# Database encryption, Stage 2 — the key (board #603, target #1277)

Goal: new workspaces are created encrypted, with a random 32-byte key that is
wrapped by a Secure Enclave key and kept in the data protection Keychain,
readable without a prompt by the app and by the CLI, which now ships as a helper
bundle. Unsigned builds get a `dev` key file and never open a `mac` database.
Encrypted handles get a sized `cache_size`. `watchtower db shell` replaces
`sqlite3`. A transfer file moves a workspace to a new Mac, and a blocking screen
handles a lost key. Existing plaintext installs keep opening as plaintext: Stage 3
encrypts them, and this plan only leaves the seams it needs.

Spec: `docs/superpowers/specs/2026-10-21-db-encryption-design.md` §5 (all of
it), §7, §8, §10 (Stage 2 tests), §11. Approved by the owner on 2026-10-21 (ask
#483), Q1–Q4 = (a). Stage 1 as built: `docs/features/db-encryption.md`. The
Keychain gate (G2, G3 with the SE key, on our team's profile) runs in parallel;
this plan assumes it passes. "If the gate fails" is near the end.

## Global Constraints

- Inner loop only, per task: `go test ./internal/<pkg>` for the touched
  packages (plus any package a task names) and `make lint-diff` for Go. For Swift:
  `make test-swift FILTER=<Class>`, `make kit-test FILTER=<Class>` and
  `make lint-swift` (`lint-diff` never checks Swift). For scripts:
  `bash scripts/tests/<test>.sh`. No `-count=1` by reflex. The full gate
  runs once per phase and once in Task 18, by the controller.
- **No dev CLI on the live database, and no test key in the live Keychain
  group.** Every check runs on test fixtures, a `t.TempDir()` workspace, or a
  scratch workspace (`--workspace stage2-check-<n>`) on a signed scratch build
  (Task 17). A repo-built CLI has no entitlement and, after this plan, is
  refused on a `mac` database anyway.
- **Never delete `WatchtowerDesktop/.build`.** A new worktree copies main's
  `.build` with `cp -c` and removes only the path-bound `ModuleCache`.
- **Parallel lanes** per the table below, each in its own worktree and branch,
  merged by the controller into the umbrella `feature/1277-db-encryption-stage2`.
  At most three implementers at a time. Run `bash scripts/dev-health.sh`
  before each phase and stop dispatching on `HEALTH: overloaded`.
- **No team id in the repo.** Entitlements get the application identifier and
  team identifier from the provisioning profile at sign time, as
  `provision-profile-check` already does. Docs write `<TEAM>`.
- Public repo hygiene (CLAUDE.md): test keys and the ECIES fixture are
  generated test material, never a real key. No live-install data in fixtures,
  docs or commits. The `cache_size` measurement (Task 15) takes its numbers
  from a copy of an install: raw timings go to the board target, and only the
  verdict and the chosen sizes go into the repo.
- **The Keychain is never asked to prompt.** Every Go and Swift query sets
  `kSecUseDataProtectionKeychain = true` and
  `kSecUseAuthenticationUI = kSecUseAuthenticationUIFail`. There is no file-keychain
  code path. The entitlement is checked before any `SecItem*` call, so an
  unentitled build never reaches the Keychain at all (G5's lesson: an unentitled
  read returns `errSecItemNotFound`, which must never be read as key loss).
- **Every failure has a named exit.** `dbkey.ErrLocked`, `dbkey.ErrKeyMissing`,
  `dbkey.ErrNoEntitlement`, `dbkey.ErrSidecarCorrupt`, `dbkey.ErrKeychain`
  (wrapping `*dbkey.OSStatusError`), `dbkey.ErrUnsupported` and `db.ErrWrongKey`.
  They surface through `errors.Is` from every opener. A caller never maps an
  unknown error to "key missing": only `ErrKeyMissing` and `ErrWrongKey` offer
  **Start fresh**.
- Behavior inventory: read `docs/inventory/backup.md` (BACKUP-01: `cmd/db.go`,
  `cmd/workspace.go`, `cmd/sync.go`), `docs/inventory/diagnostics.md` (DIAG-01:
  `watchtower diagnostics` opens through `OpenExistingContext`),
  `docs/inventory/files.md` (FILES-02, planned: the sealed-file key is derived
  from this key) and `docs/inventory/account-purge.md` (§7 changes a doc line
  only). No guard test is weakened. DIAG-01's output does not change: a key
  error is one more open failure, classed as before. BACKUP-01 gains an entry
  point (Task 7). That is a stronger contract, but it is a contract edit, so it
  is listed under owner decisions and lands only with approval.
- Every pinned `--json` and `dblock.jsonl` key stays. New commands get new keys,
  listed below.
- Tests that spawn processes (the two-process key race, the hook fail-open
  table) kill and wait for their process group in `t.Cleanup`, on the failure
  path too. Packages that make git repositories already call
  `gittest.DisableBackgroundGit()`.
- Swift: read "Swift / Desktop conventions" in `docs/review/review-rules.md` and
  `docs/design/desktop-style-guide.md`. New screens use the DesignKit. Pure
  logic goes in `WatchtowerCore`/`Tests/Core`. Async work that must outlive a
  closed sheet (an export) lives in a center owned by `AppState`.
- Review checklist for every implementer: `docs/review/review-rules.md`
  §§ Go conventions and Swift / Desktop conventions, plus this section.
  Implementers self-review against it before hand-back.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **No goose migration.** The key lives in files and the Keychain.
  `transfer_meta`/`transfer_files` exist only inside a transfer file and are
  dropped from the imported copy. `schema.sql` does not change.

## Decisions fixed by this plan

1. **A file's header decides; the sidecar names the provider.** An existing file
   that starts with `SQLite format 3\0` opens as plaintext. Any other existing
   non-empty file is encrypted and needs `dbkey.json`, and with no sidecar the
   open fails `ErrKeyMissing`. An absent or zero-byte file is new. This refines
   spec §5.6's "no sidecar means plaintext" in two places where that rule breaks:
   - a new `agentlog.db` beside a plaintext `watchtower.db` (an existing install
     in Stage 2). It is created **plaintext**, so both files are encrypted
     together in Stage 3;
   - Stage 3's window where the key exists before the sidecar.
2. **A pending sidecar makes key creation crash-safe** (§5.2). Under the
   `dbkey.lock` flock: write `dbkey.json.pending` (key id and kind), create the
   SE key, wrap the DB key, add the wrapped item, then rename the pending file to
   `dbkey.json` (`Pending.Commit`). Every crash state is visible from the files.
   Stage 3 calls `Mint` before its swap and `Commit` after it. This replaces spec
   §6.3 row 3 ("key_id from the only `com.watchtower.dbkey` item"), which is
   ambiguous with several workspaces or a crashed create.
3. **Only Go creates keys.** Every path that creates a database goes through the
   CLI: `workspace init`, `db migrate`, `db transfer import`, and Stage 3's
   `db encrypt`. Swift's `DatabaseKeyStore` only reads. So the shared fixture is
   one-way: Go writes it, and both sides open it. Spec §10's "a blob made on one
   side opens on the other" holds in the direction production uses.
4. **The access group is the application identifier**, read at run time from
   the process's own `com.apple.application-identifier` entitlement
   (`SecTaskCopyValueForEntitlement`). It is never a constant. No entitlement →
   `ErrNoEntitlement`, and no `SecItem*` call is made.
5. **Key kinds by build** (Q1 (a)):
   - darwin with the entitlement → `mac`;
   - darwin without it → `dev` (`dbkey.dev`, 0600);
   - other platforms → no key: new files stay plaintext. **Owner decision O1**:
     the headless Linux host now ships, which spec §11 did not foresee.
6. **The CLI helper bundle:**
   - Path `Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`.
   - `CFBundleIdentifier` is `com.watchtower.desktop.cli`, and the bundle has
     `LSUIElement`.
   - It embeds the app's Developer ID profile, with entitlements
     `com.apple.application-identifier` + `com.apple.developer.team-identifier`
     (both from the profile) and
     `keychain-access-groups = [<application-identifier>]`.
   - It is signed with **`--identifier watchtower`**, so
     `ownerconfirm.CLIIdentifier` and its code requirement do not change.
   - `Contents/MacOS/watchtower` becomes a relative symlink into the helper, so
     existing `/usr/local/bin/watchtower` links from `install.sh` keep working.
     Checked by gate item G7.
   - The app's own signing copy gains the same `keychain-access-groups` entry,
     so both executables query one explicit group.
7. **`CLIBinaryStore`:**
   - It stores `bin/Watchtower CLI.app` (the whole bundle, swapped atomically)
     and a relative symlink `bin/watchtower → Watchtower CLI.app/Contents/MacOS/watchtower`.
     Hook and MCP command lines do not change.
   - Its size and SHA-256 check moves to a bundle digest, and its signature
     check moves to the bundle. `bin/watchtower-ocr` stays a file.
8. **The CLI-only Mac download becomes the helper bundle**:
   `Watchtower-CLI-<v>-arm64.zip` holds a stapled `Watchtower CLI.app`. A bare
   Mach-O cannot carry a profile, so a headless Mac would otherwise get only
   `dev` keys. Visible change V7, owner decision O2.
9. **Key errors per caller:**

   | Error | Daemon | MCP and one-off CLI | Hooks | Desktop |
   |---|---|---|---|---|
   | `ErrLocked` | waits 30 s and retries the open, logging once | exits 1 with a sentence | fail open | key screen, Try Again |
   | `ErrKeyMissing`, `ErrWrongKey` | exits 1 | exits 1 | fail open | key-loss screen |
   | `ErrNoEntitlement` | exits 1 | exits 1 | fail open | "locked to the signed app" screen, never Start fresh |
   | other (`ErrKeychain`, `ErrSidecarCorrupt`) | exits 1 | exits 1 | fail open | key screen, generic, Try Again |

   The key is cached for the process's life after its first read, so a running
   daemon never meets `ErrLocked` again.
10. **`cache_size` only on encrypted handles.** Plaintext handles keep today's
    default, because Stage 1 measured a larger cache as slower on plaintext full
    scans. Sizes as in spec §5.5. Task 15 decides whether they stay.
11. **Transfer:**
    - **Agents.** Export, import and `db start-fresh` are refused under the agent
      markers (`refuseUnderAgent`), like `db shell --write`. An export hands out
      the whole database with its passphrase (O4).
    - **`transfer_meta`** adds `workspace` (the import needs a workspace name on
      a Mac that has no config yet).
    - **`transfer_files`** is chunked:
      `(path TEXT, root TEXT, mode INTEGER, mtime TEXT, chunk INTEGER, data BLOB, PRIMARY KEY(root, path, chunk))`,
      16 MiB chunks, so neither side holds a large file in memory and no row
      reaches SQLite's 1 GB limit.
    - **Included** (O5):
      - the memory vault with its `.git`;
      - `skills/` and `automations/` (owner-written);
      - `chat_files/` and `project_files/` (chats and targets point at them by
        path);
      - the recordings that `meeting_transcripts` rows reference.
    - **Excluded:**
      - `config.yaml` and every token or credential file;
      - logs and `dblock.jsonl`;
      - `workchat-attachments/` (7-day transients);
      - the MobileHub sidecar;
      - `agentlog.db`.

## Lanes

| Lane | Tasks | Kind |
|---|---|---|
| A — key core (Go) | 1 → 2 | Go, cgo |
| B — openers (Go) | 3 → 4 | Go |
| C — commands (Go) | 5 (after 1, 2, 3) → 7 → 6 | Go |
| D — packaging | 8 and 10 in parallel; 9 (Swift) in parallel, merged together with 8 | shell, Go, Swift |
| E — Desktop | 11 (after 2) → 12 → 13 (also after 5) → 14 (also after 7) | Swift |
| — | 15 (after 4, 7), 16 (docs, after 5, 6, 7, 13, 14), 17 (manual, after 8, 9, 13, 14), 18 (gate) | controller and agents |

Phases (the controller runs the phase gate after each): **P1** = 1, 3, 8, 9,
10. **P2** = 2, 4, 5, 11. **P3** = 6, 7, 12, 13. **P4** = 14, 15, 16, 17. Then 18.

---

## Task 1: `internal/dbkey` — sidecar, kinds, creation under the lock

Depends on: none.

Files: `internal/dbkey/{dbkey.go,sidecar.go,store.go,dev.go,lock.go,errors.go}`
and tests. Pure Go plus `golang.org/x/sys/unix` flock. No cgo in this task: the
`mac` kind runs against a fake `Keychain`.

Interfaces (exact):

- `type Kind string`; `const KindMac Kind = "mac"`, `KindDev Kind = "dev"`.
- File names: `SidecarFile = "dbkey.json"`, `PendingFile = "dbkey.json.pending"`,
  `LockFile = "dbkey.lock"`, `DevKeyFile = "dbkey.dev"`. Other constants:
  `SidecarFormat = 1`, `KeyLen = 32`.
- Keychain names: `Service = "com.watchtower.dbkey"` (the wrapped item's
  service; account = key id) and `SETagPrefix = "com.watchtower.dbkey.se."`
  (application tag = prefix + key id).
- `type Sidecar struct { Format int "json:\"format\""; KeyID string "json:\"key_id\""; Kind Kind "json:\"kind\""; CreatedAt string "json:\"created_at\"" }`.
  `CreatedAt` is RFC 3339 UTC. `KeyID` is 32 lowercase hex characters, from 16
  random bytes.
- `func ReadSidecar(dir string) (Sidecar, error)`. A missing file wraps
  `fs.ErrNotExist`. Bad JSON, an unknown format, a bad key id or an unknown kind
  return `ErrSidecarCorrupt`.
- Errors: `var ErrLocked, ErrKeyMissing, ErrNoEntitlement, ErrSidecarCorrupt, ErrKeychain, ErrUnsupported, ErrCreateBusy error`;
  `type OSStatusError struct { Op string; Status int32 }`
  (`Unwrap() error` returns `ErrKeychain`).
- `type Keychain interface`:
  - `AccessGroup() (string, error)`
  - `CreateSEKey(group, tag string) error`
  - `DeleteSEKey(group, tag string) error`
  - `Wrap(group, tag string, plain []byte) ([]byte, error)`
  - `Unwrap(group, tag string, blob []byte) ([]byte, error)`
  - `AddWrapped(group, account string, blob []byte) error` (add only;
    `errSecDuplicateItem` is an error)
  - `GetWrapped(group, account string) ([]byte, error)`
  - `DeleteWrapped(group, account string) error`

  Implementations map `errSecInteractionNotAllowed` to `ErrLocked` and
  `errSecItemNotFound` to `ErrKeyMissing`. Any other status is an `*OSStatusError`.
- `type Store struct` (unexported fields: `kc Keychain`, `rand io.Reader`,
  `now func() time.Time`, `lockWait time.Duration` (10 s), a per-directory key
  cache). `func NewStore(kc Keychain) *Store`. `kc == nil` means a platform with
  no Keychain.
- `func (s *Store) Capability() (Kind, error)`. `KindMac` when
  `kc.AccessGroup()` succeeds; `KindDev` on `ErrNoEntitlement`; `"", ErrUnsupported`
  when `kc == nil`; any other error as is.
- `func (s *Store) Existing(dir string) ([]byte, error)` (satisfies
  `db.KeySource`). It reads the sidecar and returns a fresh copy of the cached
  key on every call:
  - absent → `ErrKeyMissing` ("encrypted database without dbkey.json");
  - `mac`: `AccessGroup` (else `ErrNoEntitlement`) → `GetWrapped` → `Unwrap` →
    `KeyLen` check;
  - `dev`: read `dbkey.dev` (0600, `KeyLen` bytes; missing → `ErrKeyMissing`;
    wrong size → `ErrSidecarCorrupt`).

  A failed unwrap of a present blob (SE key gone, or a blob from another SE)
  is `ErrKeyMissing`. Only a success is cached; an error is not.
- `func (s *Store) ForNew(dir string) ([]byte, error)` (satisfies
  `db.KeySource`). It takes the lock, re-reads the sidecar and returns its key
  when the sidecar is there. Otherwise it recovers a pending file (below) or runs
  `Mint` + `Commit`. With no Keychain platform it returns `nil, nil`
  (plaintext).
- `func (s *Store) Mint(dir string) (*Pending, error)` and
  `func (p *Pending) Key() []byte`, `func (p *Pending) Sidecar() Sidecar`,
  `func (p *Pending) Commit() error` (rename pending → sidecar, fsync the
  directory). This is the Stage 3 seam. `Mint` takes and releases the lock
  itself. `ForNew` calls an unexported `mintLocked`.
- `func (s *Store) Status(dir string) Status`, with
  `type Status struct { Kind string; KeyID string; CreatedAt string; Keychain string }`.
  - `Kind`: `mac`, `dev` or `none`.
  - `Keychain`: `ok`, `locked`, `missing`, `no_entitlement`, `unsupported`,
    `corrupt` or `error`.

  It never returns key bytes.

Behaviour:

- **Mint order (`mac`):**
  1. Write the pending file (0600, fsync).
  2. `CreateSEKey`.
  3. 32 random bytes from `rand`.
  4. `Wrap`.
  5. `AddWrapped`.
  6. Return the key in memory.
- **Mint order (`dev`):** write the pending file, then `dbkey.dev` (0600,
  tmp + rename + fsync).
- **Pending recovery under the lock** (no sidecar, pending present):
  - the pending key loads (`Existing` logic) → promote it with `Commit`;
  - it does not load and no encrypted file is in `dir` → delete the leftovers
    (`DeleteSEKey`/`DeleteWrapped`, ignoring `ErrKeyMissing`), remove the
    pending file and mint fresh;
  - it does not load and an encrypted file exists → `ErrKeyMissing` (never
    re-key while encrypted data exists).
- **Stale sidecar:** a sidecar whose key does not load while `dir` has no
  database file (`watchtower.db`, `agentlog.db`, or their `-wal`) is renamed to
  `dbkey.json.stale-<UTC stamp>`, and a fresh key is minted. With any database
  file present → `ErrKeyMissing`.
- **The lock:** blocking flock on `dir/dbkey.lock` (created 0600), polled up to
  `lockWait`; past it → `ErrCreateBusy`. `Existing` takes no lock.
- **Buffers:** zeroed after use. The cache holds one copy per directory.

Tests (`dbkey_test.go`, `store_test.go` on a `fakeKeychain` that records calls
and can fail any op with any error):

- `TestReadSidecar_RoundTripAndRejects` (bad JSON, format 2, short key id,
  kind `x`).
- `TestForNew_MacMintsOnceAndCaches`: items created, sidecar written, the
  pending file gone, and the second call makes no Keychain call.
- `TestForNew_DevWithoutEntitlement` (0600 modes checked).
- `TestForNew_NoKeychainPlaintext` (`nil, nil`).
- `TestForNew_TwoRacersOneKey`: two goroutines with separate `Store`s on one dir
  get equal keys, and one `CreateSEKey` call in total.
- `TestForNew_TwoProcessesOneKey`: re-exec through `TestMain` helper mode with
  the dev kind. Both processes print the key's SHA-256. The process group is
  reaped in `t.Cleanup`.
- `TestForNew_LockTimeout` → `ErrCreateBusy`.
- `TestRecover_CrashStates`, one sub-test per state:
  - pending only;
  - pending + SE key;
  - pending + SE key + wrapped (promoted);
  - pending + an encrypted `watchtower.db` with the key gone (`ErrKeyMissing`, nothing deleted);
  - `dev` pending + `dbkey.dev` (promoted);
  - `dev` pending with no key file.
- `TestForNew_StaleSidecarWithoutFiles` (set aside, re-minted) and
  `TestForNew_StaleSidecarWithDatabaseRefuses`.
- `TestExisting_Errors`, table:
  - no sidecar → `ErrKeyMissing`;
  - `mac` on a store whose `AccessGroup` fails → `ErrNoEntitlement`, and no
    other call is recorded;
  - `GetWrapped` `ErrLocked` → `ErrLocked`;
  - `GetWrapped` `ErrKeyMissing` → `ErrKeyMissing`;
  - `Unwrap` failure → `ErrKeyMissing`;
  - an `OSStatusError` → `errors.Is(err, ErrKeychain)`;
  - a 31-byte key → error;
  - a dev key file of the wrong size → `ErrSidecarCorrupt`.
- `TestExisting_ReturnsCopies` (mutating the result does not change the next
  one).
- `TestStatus_NeverCarriesKey` (reflection over `Status`: no `[]byte` field)
  and one case for each `Keychain` value.

Commands: `go test ./internal/dbkey`, `make lint-diff`.
Contracts: none yet. `db.KeySource` (Task 3) is satisfied by method set: name
and signature are fixed here and in Task 3.

## Task 2: `internal/dbkey` — the darwin Keychain and Secure Enclave backend

Depends on: Task 1.

Files:

- `internal/dbkey/keychain_darwin.go` (cgo, `-framework Security -framework CoreFoundation`);
- `internal/dbkey/keychain_other.go` (`!darwin`: `func SystemKeychain() Keychain`
  returns nil);
- `internal/dbkey/attrs.go`: pure Go, no build tag, so Linux CI tests it too;
- `internal/dbkey/testdata/ecies_fixture.json`.

Interfaces:

- `func SystemKeychain() Keychain`: the darwin implementation.
- `type attr struct { Key string; Value any }`, with `Key` a Security constant's
  name, such as `"kSecAttrAccessGroup"`. Pure builders:
  - `seKeyCreateAttrs(group, tag string) []attr`;
  - `seKeyQueryAttrs(group, tag string) []attr`;
  - `wrappedAddAttrs(group, account string) []attr` (the value is added in C);
  - `wrappedQueryAttrs(group, account string) []attr`.

  The C layer converts each name through one lookup table. An unknown name is a
  build-time test failure, not a runtime fallback.

What the attribute builders set:

- **SE key:**
  - `kSecAttrKeyType = kSecAttrKeyTypeECSECPrimeRandom`, `kSecAttrKeySizeInBits = 256`;
  - `kSecAttrTokenID = kSecAttrTokenIDSecureEnclave`;
  - private-key attributes: `kSecAttrIsPermanent = true`,
    `kSecAttrApplicationTag = tag` (bytes), `kSecAttrAccessGroup = group`;
  - access control `SecAccessControlCreateWithFlags(kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly, kSecAccessControlPrivateKeyUsage)`;
  - `kSecUseDataProtectionKeychain = true`.
- **Wrapped item:**
  - `kSecClassGenericPassword`, `kSecAttrService = Service`,
    `kSecAttrAccount = key id`, `kSecAttrAccessGroup = group`;
  - `kSecAttrAccessible = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`,
    `kSecAttrSynchronizable = false`;
  - `kSecUseDataProtectionKeychain = true`,
    `kSecUseAuthenticationUI = kSecUseAuthenticationUIFail`.
- **Wrap/Unwrap:** `SecKeyCopyPublicKey` + `SecKeyCreateEncryptedData`, and
  `SecKeyCreateDecryptedData`, with
  `kSecKeyAlgorithmECIESEncryptionCofactorVariableIVX963SHA256AESGCM`.
- **`AccessGroup`:** `SecTaskCreateFromSelf` +
  `SecTaskCopyValueForEntitlement("com.apple.application-identifier")`. It must
  be a non-empty string, and must also appear in `keychain-access-groups` when
  that entitlement exists. Otherwise `ErrNoEntitlement`.
- **Status codes:** `-25308` → `ErrLocked`, `-25300` → `ErrKeyMissing`, others
  → `*OSStatusError{Op, Status}`. The hub's `internal/hub/identity/keychain_darwin.go`
  is the cgo shape to copy (`kSecUseAuthenticationUIFail`, Go clears its buffers).
  That file does **not** set `kSecUseDataProtectionKeychain` and is not reused.

Tests:

- `TestAttrs_DataProtectionNoPromptNoSync` (pure, all platforms). Every builder
  carries:
  - `kSecUseDataProtectionKeychain = true`;
  - `kSecUseAuthenticationUI = Fail` on queries;
  - the access group;
  - `AfterFirstUnlockThisDeviceOnly`;
  - synchronizable false on the item.

  No builder names `kSecAttrAccessibleAlways`, a `kSecAttrAccess` (legacy ACL)
  or a keychain reference. This is the "no file-keychain fallback" assertion
  from spec §10.
- `TestAttrs_EveryNameKnownToC` (darwin): each `attr.Key` resolves in the C
  table.
- `TestSystemKeychain_UnsignedTestBinary` (darwin): `go test` binaries have no
  entitlement, so `AccessGroup` returns `ErrNoEntitlement` and the fake-free
  `Store.Capability()` is `KindDev`. This is spec §10's "refused `mac` DB on a
  build without the entitlement": `Store.Existing` on a `mac` sidecar gives
  `ErrNoEntitlement` with no `SecItem` call. Count the calls through a
  test-only hook on the C entry points.
- `TestECIESFixture` (darwin, with a software P-256 key and no Keychain):
  1. Import the fixture's private key with `SecKeyCreateWithData`.
  2. Unwrap the fixture blob and compare with `db_key_hex`.
  3. Wrap fresh with the public key and unwrap again.

  `-update` regenerates the fixture from random bytes:
  `{private_key_x963_hex, wrapped_hex, db_key_hex, sidecar}`. The test functions
  run the same wrap/unwrap C helpers the backend uses, with the key reference
  injected.
- `TestWrapBlobShape`: the blob length equals 65 (ephemeral point) + 32 + 16 (GCM tag).

Commands: `go test ./internal/dbkey` (macOS); `GOOS=linux go vet ./internal/dbkey`
(cross-vet; the Go Build (Linux) CI job builds it for real); `make lint-diff`.
Contracts: the fixture is the Go↔Swift contract (Task 11 reads it).

## Task 3: `internal/db` — keyed openers

Depends on: none. `db` defines the interface, and `dbkey` satisfies it by
method set.

Files: `internal/db/keying.go` (new), `internal/db/db.go`,
`internal/db/schema_upgrade.go`, `internal/agentlogdb/db.go`,
`internal/sqlcipher/wt_connector.go` (passphrase support), tests.

Interfaces (exact):

- `type FileState int`, with `FileAbsent`, `FilePlaintext`, `FileEncrypted`, and
  `func ClassifyFile(path string) (FileState, error)`:
  - a missing or zero-byte file → `FileAbsent`;
  - the first 16 bytes are `SQLite format 3\0` → `FilePlaintext`;
  - otherwise → `FileEncrypted`;
  - an unreadable file → an error.
- `type KeySource interface { Existing(dir string) ([]byte, error); ForNew(dir string) ([]byte, error) }`
  and `func SetKeySource(ks KeySource)` (process-wide, set once by `cmd`;
  `nil` = Stage 1 behaviour).
- `var ErrWrongKey = errors.New(...)`: a key was found, and the engine says
  `file is not a database` (`SQLITE_NOTADB`) on the first read.
- `type SidecarOption func(*sidecarOpts)` and `func Keyed() SidecarOption`.
  `OpenSidecar(path string, migrations fs.FS, opts ...SidecarOption)`. Only
  `agentlogdb.Open` passes `db.Keyed()`. `internal/hub/state` stays unkeyed
  (spec §11).
- `sqlcipher.Connector` gains `Passphrase func() ([]byte, error)`, keyed through
  `sqlite3_key_v2` with the passphrase bytes, so SQLCipher runs its PBKDF2.
  `Key` and `Passphrase` together are an error before open. Zeroed like `Key`.
  Task 7 uses it.
- `func (db *DB) Keyed() bool`: whether the handle opened with a key. Used by
  Task 4 and `db key status`.

Behaviour:

- **One resolver, `keyFor(dbPath string, create bool) (func() ([]byte, error), error)`.**
  - `:memory:` → none.
  - `ClassifyFile`:
    - plaintext → none;
    - encrypted → `Existing(dir)` as the connector's `Key`. No `KeySource` →
      `ErrKeyMissing`-style error `db.ErrNoKeySource` ("this build cannot open
      encrypted databases").
    - absent and `create` → `ForNew(dir)`. A `nil` key means create plaintext.
  - For a keyed sidecar, a new file beside a plaintext `watchtower.db` is
    plaintext (Decision 1).
  - `dir` is `filepath.Dir(dbPath)`.
- **Who creates:** `Open` and `OpenSidecar(…, Keyed())` create. `OpenExisting`,
  `OpenExistingRW`, `OpenExistingContext` and `RunSchemaUpgrade` never create and
  never call `ForNew`.
- **Errors:** the open error keeps `%w`, so `errors.Is(err, dbkey.ErrLocked)`
  holds through `Open`, `setupSchema`, the goose paths and `openExistingWith`.
  A keyed connection whose first statement fails `SQLITE_NOTADB` becomes
  `ErrWrongKey`.
- **Seeding:** `seedNewFileHook` (test template clones) runs before
  classification, so seeded test databases stay plaintext.

Tests (`internal/db/keying_test.go`, with a fake `KeySource` that counts calls):

- `TestClassifyFile`: absent, zero bytes, plaintext, an encrypted file (made with
  the fixed test key), unreadable (0000).
- `TestOpen_NewFileKeyedWhenSourceSet`: no `SQLite format 3` header; reopens;
  `ForNew` called once, then `Existing`.
- `TestOpen_NoSourceStaysPlaintext`: Stage 1 behaviour, and every existing test
  untouched.
- `TestOpen_PlaintextFileIgnoresSource` (no source call).
- `TestOpenExisting_EncryptedUsesExisting_NeverForNew`.
- `TestOpenExisting_KeyErrorsSurface`: `ErrLocked`, `ErrKeyMissing` and an
  `OSStatusError`-shaped error each survive `errors.Is` through `Open`,
  `OpenExisting`, `OpenExistingRW` and `OpenExistingContext`.
- `TestOpen_WrongKeyIsErrWrongKey`.
- `TestOpenSidecar_KeyedBesidePlaintextMainStaysPlaintext`,
  `TestOpenSidecar_KeyedBesideEncryptedMainIsKeyed`,
  `TestOpenSidecar_UnkeyedNeverAsksSource` (the hub's case).
- `TestCompact_EncryptedFile`: `db.Compact` on an encrypted file keeps rowids
  (the `TestCompact_PreservesRowids` shape) and stays encrypted.
- `TestRunSchemaUpgrade_EncryptedFile`.
- `TestConnector_PassphraseRoundTrip`, `TestConnector_KeyAndPassphraseRefused`
  (`internal/sqlcipher`).
- `TestOpen_PathWithQuestionMarkOpensThatFile` stays unchanged and green.

Commands: `go test ./internal/db/... ./internal/sqlcipher ./internal/agentlogdb ./internal/hub/state`,
`make lint-diff`.
Contracts: `db.KeySource` (Task 1 implements it); the `OpenSidecar` signature
(callers in `agentlogdb` and `hub/state`).

## Task 4: `cache_size` on encrypted handles

Depends on: Task 3.

Files: `internal/db/cache.go`, `internal/db/db.go` (`pragmaConnector`),
`cmd/sync.go`.

Interfaces:

- `type CacheBudget int`, with `CacheDefault` (no PRAGMA), `CacheCommand` (64 MiB)
  and `CacheDaemon` (`-min(max(db_bytes, 64 MiB), 512 MiB)` in KiB, computed
  from the file's size when the connection opens).
- `func (db *DB) SetCacheBudget(b CacheBudget)`: stored on the connector and
  re-applied by `pragmaConnector.Connect` on every new connection, like
  `SetBusyTimeout`.

Behaviour:

- `Open` sets `CacheCommand` when the handle is keyed. That covers `watchtower mcp`
  and one-off commands through `cmd/root.go`'s `db.Open`.
- `OpenExisting*` keep `CacheDefault` (hooks, point reads).
- The daemon calls `database.SetCacheBudget(db.CacheDaemon)` next to
  `KeepConnectionWarm()` in `runSyncDaemon`.
- Plaintext handles: every budget is a no-op (Decision 10).

Tests:

- `TestCacheBudget_KeyedCommandIs64MiB` (`PRAGMA cache_size` = -65536).
- `TestCacheBudget_PlaintextUnchanged`.
- `TestCacheBudget_DaemonClamps`: a small file gives -65536; a 600 MiB size
  (injected `statSize` seam, no real file) gives -524288; in between it is the
  size.
- `TestCacheBudget_SurvivesIdleClose` (drop the pool connection, then reopen).
- `TestCacheBudget_HooksDefault` (`OpenExisting` on a keyed file gives the
  engine default).

Commands: `go test ./internal/db/...`, `go test ./cmd -run 'TestSyncDaemon'`,
`make lint-diff`.
Contracts: none outside `db`.

## Task 5: `cmd` wiring — key source, errors per caller, `db key status`, `db start-fresh`

Depends on: Task 1, Task 2, Task 3.

Files: `cmd/root.go`, `cmd/dbkey_errors.go` (new), `cmd/db_key.go` (new),
`cmd/db_start_fresh.go` (new), `cmd/sync.go`, `cmd/workspace.go` (check only),
tests.

Behaviour:

- **Wiring.** At process start, `cmd` installs
  `db.SetKeySource(dbkey.NewStore(dbkey.SystemKeychain()))` (in the root's
  `PersistentPreRunE` path before any open, and in `lookupRunTrigger`'s path).
  `internal/*` tests never install it, so they stay plaintext.
- **Messages.** `cmd/dbkey_errors.go` holds `func explainKeyError(err error) (msg string, ok bool)`,
  one sentence per error, used by every command that opens the database:
  - `ErrLocked`: "Watchtower's database key is not available until you log in once after a restart."
  - `ErrKeyMissing`, `ErrWrongKey`: "Watchtower can't unlock its database on this Mac. Import a transfer file or start fresh in Watchtower (watchtower db transfer import / db start-fresh)."
  - `ErrNoEntitlement`: "This database is locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own workspace." (spec §5.4)
  - `ErrKeychain` and `ErrSidecarCorrupt`: the sentence plus the OSStatus.

  The commands exit 1. The root's error printer wraps through it.
- **Daemon** (`cmd/sync.go`, daemon branch, before `runSyncDaemon`): on
  `ErrLocked` the open is retried every 30 s (`daemonKeyRetry`, an injectable
  seam), with one log line, until the context ends. Any other key error exits 1
  with the sentence in `daemon.log`.
- **Hooks:** no code change. Every hook already fails open on an open error.
  `TestHooks_KeyUnavailableFailOpen` pins it: for each hook command line in
  `internal/devpack`'s hook specs (ask guard Stop/PreToolUse, session-state,
  brief, the watchman guard, permission wait), on a workspace whose fake key
  source returns `ErrLocked`, then `ErrKeyMissing`, then `ErrNoEntitlement`, the
  command exits as its contract says for an unopenable database. The exit code
  and output are compared with the same case on a missing database file. Runs
  in-process through the root command, with the key source swapped by a test
  seam.
- **`watchtower db key status [--json]`** (`cmd/db_key.go`): it only reads, and
  works under an agent. Text form:

  ```
  Database: encrypted, key bound to this Mac
  Key: 3f9c… created 2026-12-14
  Files: watchtower.db encrypted · agentlog.db encrypted
  Keychain: available
  ```

  Other first lines:
  - "encrypted, development key (not bound to this Mac)";
  - "not encrypted (created before encryption)";
  - "not encrypted (this platform has no keychain)".

  Other Keychain lines: "locked until you log in after a restart", "key
  missing — this Mac cannot unlock the database", "not available in this
  build", "error (OSStatus N)".

  `--json`: `{"kind":"mac|dev|none","key_id":"","created_at":"","files":{"watchtower.db":"encrypted|plaintext|absent","agentlog.db":"…"},"keychain":"ok|locked|missing|no_entitlement|unsupported|corrupt|error"}`.
  It shows the key id (first 4 hex characters only, in text) and never key
  bytes.
- **`watchtower db start-fresh [--json]`** (`cmd/db_start_fresh.go`):
  - Refused under an agent (`refuseUnderAgent("start fresh")`).
  - Refused unless the workspace database fails with `ErrKeyMissing` or
    `ErrWrongKey`, so a good, locked or wrong-build database is never set
    aside. Refused while the daemon pid is alive.
  - Renames `watchtower.db`, its `-wal`/`-shm`, `agentlog.db*` and `dbkey.json`
    to `<name>.unreadable-<UTC stamp>` in the same directory. Never deletes.
  - Final JSON line: `{"ok":true,"set_aside":["…"]}`, with names only, no
    paths.
- **`workspace init` and `db migrate`** create the key through `db.Open` (Task 3).
  BACKUP-01's three entry points are untouched. Verified by re-running the
  guards.

Tests:

- `TestRoot_InstallsKeySource`, `TestExplainKeyError_EachSentinel`.
- `TestSyncDaemon_LockedRetriesThenRuns` (fake source: locked twice, then OK;
  injected retry interval; one log line), `TestSyncDaemon_KeyMissingExits1`.
- `TestHooks_KeyUnavailableFailOpen` (above).
- `TestDBKeyStatus_TextAndJSON`, one case per state, with golden lines.
- `TestDBKeyStatus_NoKeyBytesInOutput`: the dev key's hex and base64 never appear.
- `TestStartFresh_SetsAsideOnKeyMissing`, `TestStartFresh_RefusesHealthyLockedOrWrongBuild`,
  `TestStartFresh_RefusedUnderAgent`, `TestStartFresh_RefusedWhileDaemonRuns`,
  `TestStartFresh_NeverDeletes`.
- `TestWorkspaceInit_NewWorkspaceEncryptedDev`: `go test` has no entitlement,
  so the file is `dev`-keyed, with sidecar kind `dev` and `dbkey.dev` 0600.
- `TestDBMigrate_NoWorkspaceCreatesNothing`: no key and no file on a fresh
  config.
- BACKUP-01 guards and DIAG-01's `TestDIAG01_NoNamesOrText` re-run unchanged.
  Add `TestDiagnostics_KeyErrorIsAnOpenFailure`: a key error reads as the
  existing partial or unreadable state, and no path or sentence leaks.

Commands: `go test ./cmd -run 'TestRoot_|TestExplainKeyError|TestSyncDaemon_|TestHooks_KeyUnavailable|TestDBKeyStatus|TestStartFresh|TestWorkspaceInit|TestDBMigrate|TestBackup01|TestDIAG01|TestDiagnostics_'`
(targeted: `go test ./cmd` is heavy), `go test ./internal/dbkey ./internal/db`,
`make lint-diff`.
Contracts: the `db key status --json` keys, the `db start-fresh --json` keys,
and the sentences (Task 13's Swift copy matches them).

## Task 6: `watchtower db shell`

Depends on: Task 3, Task 7 (transfer files under `--file`).

Files: `internal/dbshell/{split.go,dot.go,format.go}` (pure), `cmd/db_shell.go`.

Interface:
`watchtower db shell [--write] [--file PATH] [-c SQL] [--json|--tsv]`. With no
`-c`, it reads statements from stdin: interactively on a TTY (prompt `wt> `,
continuation `...> `), or as a script when stdin is a pipe or file.

Behaviour:

- **Opening:**
  - the workspace database: `db.OpenExisting` (`query_only`), or `OpenExistingRW`
    with `--write`;
  - `--file PATH`: `ClassifyFile`:
    - plaintext → open it;
    - encrypted with a `dbkey.json` beside it → open with that sidecar's key;
    - encrypted with no sidecar → treated as a transfer file: the passphrase is
      read on the TTY with no echo (`golang.org/x/term`), and with no TTY →
      refused: "a transfer file needs its passphrase on a terminal".
- **Statements** end with `;`. The splitter respects quotes, `--` and `/* */`
  comments, and `BEGIN…END` trigger bodies.
- **Dot-commands:** `.tables`, `.schema [table]`, `.mode table|tsv|json`,
  `.timer on|off`, `.quit` (and `.exit`). Anything else → "unknown command".
- **Output:**
  - `table`: aligned, with NULL shown as `NULL`;
  - `tsv`: tab-separated, escaped;
  - `json`: one array per statement.
  - BLOBs show as `x'…'` (first 32 bytes and a length).
- **Agents:** `--write` is refused under the agent markers
  (`refuseUnderAgent("write with db shell")`). Read-only use is allowed.
- **Exit codes:** an error in `-c` mode or script mode exits 1 after printing
  the SQLite error. Interactive mode keeps going.

Tests:

- `internal/dbshell`: `TestSplit_Statements` (quotes, comments, triggers, a
  trailing statement with no `;`), `TestDot_Commands`,
  `TestFormat_TableTSVJSON` (golden), `TestFormat_BlobAndNull`.
- `cmd`:
  - `TestDBShell_CommandJSON` (`-c` on an encrypted dev workspace);
  - `TestDBShell_ReadOnlyRefusesWrite` (a write without `--write` fails with
    `attempt to write a readonly database`);
  - `TestDBShell_WriteRefusedUnderAgent`, `TestDBShell_WriteAllowedPlainTerminal`;
  - `TestDBShell_FileWithSidecar`, `TestDBShell_FilePlaintext`;
  - `TestDBShell_TransferFileNeedsTTY`;
  - `TestDBShell_ScriptFromStdinExitCode`.

Commands: `go test ./internal/dbshell`, `go test ./cmd -run TestDBShell`,
`make lint-diff`.
Contracts: none.

## Task 7: transfer export and import

Depends on: Task 1, Task 3, Task 5.

Files: `internal/dbtransfer/{export.go,import.go,meta.go,files.go,inventory.go,passphrase.go,verify.go}`,
`internal/db/export.go` (`ExportEncrypted`, `VerifyCopy`: the Stage 3 seam),
`cmd/db_transfer.go`.

Interfaces:

- `func NewPassphrase(r io.Reader) string`: 24 RFC 4648 base32 characters in six
  groups of four, joined by `-` (120 bits). `func NormalizePassphrase(s string) (string, error)`
  drops spaces and dashes, uppercases, and must leave 24 valid characters. The
  normalized form is the SQLCipher passphrase.
- `type Meta struct { Format int; CLIVersion string; GooseVersion int64; Workspace string; MacName string; CreatedAt string }`.
  `transfer_meta(key TEXT PRIMARY KEY, value TEXT)` holds it.
- `type Root string` (`"ws"` workspace dir, `"as"` Application Support dir) and
  `type Entry struct { ID string; Root Root; Path string; Included bool; Why string }`.
  `var Inventory []Entry` covers every #604 item id G1–G13 and S1–S19.
  `Included()` filters it.
- `func Export(ctx context.Context, d *db.DB, dirs Dirs, out string, passphrase string, progress func(Progress)) (Result, error)`
  and
  `func Import(ctx context.Context, file string, passphrase string, target Target, opts ImportOptions) (ImportResult, error)`,
  with `ImportOptions{Replace bool}`.
- `func db.ExportEncrypted(ctx context.Context, src *sql.Conn, dstPath string, key []byte, passphrase []byte) error`:
  - `ATTACH ? AS dst KEY ?` (both bound, never formatted into SQL);
  - `SELECT sqlcipher_export('dst')`;
  - `user_version` copied;
  - `DETACH`.

  One of `key` (raw, as `x'…'`) or `passphrase`.
- `func db.VerifyCopy(ctx context.Context, src, dst *sql.Conn) error` (spec §6.2
  step 3): `cipher_integrity_check`, `quick_check`, the same goose max version,
  the same `sqlite_master` count, and the same `count(*)` on `messages`,
  `chat_messages`, `workbench_targets` and `memory_nodes` (whichever exist).
  Stage 3 reuses it as is.

Export behaviour (`watchtower db transfer export [--out PATH] [--json]`):

1. Refused under an agent.
2. Disk check: the free space on `out`'s volume must be at least DB bytes + WAL
   bytes + the included files' bytes + 10 %. Otherwise "not enough free space:
   need N, have M" and exit 1.
3. One dedicated, non-`query_only` connection on the workspace database runs a
   deferred `BEGIN`, which holds a WAL snapshot of main and takes no write
   lock. `ExportEncrypted` then writes into `<out>.partial` with the passphrase.
   `transfer_meta` and `transfer_files` are created in the attached database and
   filled: files are streamed in 16 MiB chunks; a missing file is skipped; a
   path that escapes its root after `EvalSymlinks` is skipped and counted.
   `COMMIT`, then rename `.partial` → `Watchtower-<YYYY-MM-DD>.wttransfer`.
4. SIGTERM or a context cancel → `sqlite3_interrupt`, `.partial` removed, exit 1.
5. Works on a plaintext workspace as well (most Stage 2 installs): the main
   database is opened without a key, and the attached transfer file is
   passphrase-keyed.
6. Text output: the path, the size, then the passphrase on its own line, with
   "Keep this passphrase: the file cannot be opened without it." `--json` final
   line: `{"ok":true,"file":"<name>","bytes":N,"passphrase":"XXXX-…"}`. The
   passphrase is never logged and never written to `watchtower.log`.

Import behaviour (`watchtower db transfer import FILE [--replace] [--passphrase-stdin] [--json]`):

1. Refused under an agent, and while the daemon pid is alive ("quit Watchtower
   first").
2. Target: the active workspace from config. With no config, the workspace named
   in `transfer_meta` is created, with the folder setup `workspace init` does,
   including `applyBackupExclusion` (O8).
3. A database exists and there is no `--replace` → refused ("a database already
   exists; use --replace to move it aside"). With `--replace`, the files
   `start-fresh` lists are renamed to `.before-import-<stamp>`. Never deleted.
4. Passphrase: `--passphrase-stdin` (one line, for the Desktop), else the TTY
   with no echo. Normalized. The first read failing `SQLITE_NOTADB` → "wrong
   passphrase" and exit 1.
5. Format and versions: `format` must be 1. A goose version newer than this
   binary's → "this transfer file comes from a newer Watchtower; update
   Watchtower first".
6. `dbkey.Store.ForNew(dir)` creates this Mac's key (spec §8 step 4). After
   `--replace` the old sidecar is aside, so this is a fresh key.
7. `ExportEncrypted` from the transfer file into `watchtower.db.importing` with
   the raw key, then `VerifyCopy`.
8. `DROP TABLE transfer_meta; DROP TABLE transfer_files;` in the copy, then
   `journal_mode=WAL`, fsync, rename to `watchtower.db`, and fsync the directory.
9. Files are written from `transfer_files`: the root is resolved, and a path
   that is absolute, has `..`, or resolves outside its root is refused (counted,
   never written). Modes are kept, masked to 0700/0600, and mtimes restored. An
   existing file is not overwritten unless `--replace`.
10. `db.Open` runs the migrations.
11. Final JSON line: `{"ok":true,"workspace":"…","files":N,"skipped":M,"migrated_to":V}`.
    The text ends with "Accounts need to be connected again. You can delete
    FILE now." Tokens are absent, so the existing reconnect state shows.
12. A failure in steps 6–8 removes `.importing`. With `--replace`, the
    set-aside files are left where they are, and the error names them.

Tests (`internal/dbtransfer`, using the dev key provider and `t.TempDir()`):

- `TestPassphrase_FormatAndNormalize` (format, entropy source used, typos with
  spaces or lowercase accepted, wrong length refused).
- `TestExportImport_RoundTrip`: the same rows in every table (by
  `sqlite_master` and counts), the same included files byte for byte with their
  modes, `transfer_*` tables absent from the imported database, and the imported
  file encrypted with this workspace's key.
- `TestExport_FromPlaintextWorkspace`.
- `TestExport_DaemonWritesDuringExport`: a concurrent writer commits during the
  export, and the export holds the snapshot from its start.
- `TestExport_DiskCheckRefuses` (injected `freeBytes`).
- `TestExport_InterruptRemovesPartial`.
- `TestImport_WrongPassphrase`, `TestImport_NewerSchemaRefused`,
  `TestImport_UnknownFormatRefused`.
- `TestImport_ReplaceKeepsOldDatabase` and `TestImport_ExistingWithoutReplaceRefused`.
- `TestImport_PathTraversalRefused`: `../x`, `/etc/x`, and a symlinked root
  escape.
- `TestImport_VerifyFailureLeavesNothing`: a seam corrupts the copy, so no
  rename happens and `.importing` is gone.
- `TestImport_CreatesWorkspaceWhenNoConfig`.
- `TestInventory_CoversFilesOutsideDB`: reads the item ids from the "What exists
  today" tables of `docs/superpowers/specs/2026-10-25-files-outside-db-design.md`
  and fails when one is missing from `Inventory` (the spec's guard against #604's
  inventory).
- `internal/db`: `TestExportEncrypted_RawKeyAndPassphrase`,
  `TestExportEncrypted_BoundParametersOnly` (a passphrase with `'` in it works),
  `TestVerifyCopy_DetectsMissingTable`.
- `cmd`: `TestDBTransfer_RefusedUnderAgent` (both verbs),
  `TestDBTransfer_ImportRefusedWhileDaemonRuns`,
  `TestDBTransfer_PassphraseNeverLogged` (log writer canary),
  `TestDBTransfer_JSONKeys`.

Commands: `go test ./internal/dbtransfer ./internal/db/...`,
`go test ./cmd -run 'TestDBTransfer|TestBackup01'`, `make lint-diff`.
Contracts: the `db transfer export/import --json` final-line keys (Task 14
decodes them), `--passphrase-stdin`, and `db.ExportEncrypted`/`db.VerifyCopy`
(Stage 3).

## Task 8: the CLI helper bundle in `build-app.sh`, the CLI zip and `install.sh`

Depends on: none. Merged together with Task 9: an app whose store expects a
bundle needs both.

Files:

- `scripts/build-app.sh` (new block `cli-helper`, plus the `app-codesign`,
  `provision-profile-check` and `cli-zip` blocks);
- `scripts/WatchtowerCLI-Info.plist.in` (new);
- `scripts/install.sh`;
- `scripts/tests/test-build-app-cli-helper.sh` (new), and updates to
  `test-build-app-cloud.sh` and `test-build-app-relay.sh`.

Behaviour:

- **Layout:** `Contents/Helpers/Watchtower CLI.app/Contents/{Info.plist,MacOS/watchtower,embedded.provisionprofile}`.
  - The Info.plist has `CFBundleIdentifier com.watchtower.desktop.cli`,
    `CFBundleExecutable watchtower`, `LSUIElement true`, and this build's
    version.
  - `Contents/MacOS/watchtower` is a relative symlink
    `../Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`.
  - `watchtower-ocr` stays in `Contents/MacOS`.
- **Entitlements:** `scripts/WatchtowerCLI.entitlements` holds only
  `keychain-access-groups` with a placeholder. `provision-profile-check` writes
  the signing copy: `com.apple.application-identifier`,
  `com.apple.developer.team-identifier`, and `keychain-access-groups = [<app id>]`
  from the profile. The check fails the build when the profile's
  `keychain-access-groups` does not cover `<app id>`. The app's signing copy
  gains the same `keychain-access-groups`.
- **Signing order** (inside out):
  1. the frameworks;
  2. the helper's executable;
  3. the helper bundle: `codesign --force --options runtime --timestamp --identifier watchtower --entitlements <cli copy> --sign <id>`;
  4. the bridge;
  5. the app.

  The ad-hoc branch signs the helper ad-hoc with **no** entitlements (amfid
  kills an ad-hoc binary with restricted entitlements), so it is a `dev` build.
- **CLI zip:** `ditto -c -k --keepParent "…/Helpers/Watchtower CLI.app"` into
  `Watchtower-CLI-<v>-arm64.zip`, on the signed, notarized branch, after
  `xcrun stapler staple` on the helper bundle. A bundle can be stapled, where a
  bare Mach-O could not.
- **`install.sh`:** `CLI_PATH` points at the helper's inner executable. An
  existing link to `Contents/MacOS/watchtower` keeps working through the
  compatibility symlink.

Tests (`scripts/tests/test-build-app-cli-helper.sh`, extracting the blocks
verbatim like the existing tests, with stubbed `codesign`/`ditto`/`PlistBuddy`):

- the layout and the symlink target;
- the Info.plist keys;
- the signing order, the `--identifier watchtower` argument, and entitlements
  passed only on the real-identity branch;
- the merged entitlements carry the profile's app id and no literal team id;
- a profile without the access group fails the check;
- the zip holds `Watchtower CLI.app`;
- `install.sh` links the helper path.

The existing cloud and relay script tests are updated for the new layout and
stay green.

Commands: `bash scripts/tests/test-build-app-cli-helper.sh`,
`bash scripts/tests/test-build-app-cloud.sh`, `bash scripts/tests/test-build-app-relay.sh`
(or `make test-scripts`).
Contracts: the bundle path (Tasks 9 and 10), `CLIIdentifier = "watchtower"`
(`internal/ownerconfirm`, unchanged), and the release asset name (unchanged).

## Task 9: `CLIBinaryStore` copies the bundle; `Constants` paths

Depends on: none (the layout is fixed by Decision 6). Merged together with Task 8.

Files: `WatchtowerDesktop/Sources/WatchtowerCore/Utilities/CLIBinaryStore.swift`,
`WatchtowerDesktop/Sources/WatchtowerCore/Utilities/Constants.swift`,
`WatchtowerDesktop/Sources/App/AppState.swift` (the `bundledCLIPath` call site),
tests in `Tests/Core`.

Interfaces:

- `Constants.bundledCLIBundlePath() -> String?`: `Contents/Helpers/Watchtower CLI.app`
  when the bundle exists.
- `Constants.bundledCLIPath()` returns its inner executable. `swift run`/`swift test`
  still return nil, so resolution falls through to PATH as today.
- `CLIBinaryStore.storeBundlePath` = `<bin>/Watchtower CLI.app`.
  `CLIBinaryStore.storeBinaryPath` stays `<bin>/watchtower`, now a symlink.
- `package nonisolated static func bundleDigest(_ bundle: String) -> String?`:
  the SHA-256 over sorted `(relative path, file SHA-256)` of every regular file,
  plus `(relative path, link target)` of every symlink inside.

Behaviour:

- **`sync`:**
  1. Compare the digests. When they differ, stop the daemon (as today).
  2. Copy the bundle to `<bin>/.Watchtower CLI.app.<uuid>.tmp`.
  3. Swap: `renamex_np(RENAME_SWAP)` when the old bundle exists, else
     `rename`. Remove the old copy.
  4. Write the symlink: a temporary link renamed over `bin/watchtower`. This
     also replaces today's regular file on the first run.

  A failure at any step leaves the previous store usable or empty, never half
  of a bundle. Then `resolvedInstalledPath()` returns nil, and resolution falls
  back to the bundle path.
- **`installedPath` / `resolvedInstalledPath`:**
  - the symlink must read exactly the expected relative target (`lstat` +
    `readlink`);
  - the digest must match the bundled one;
  - the signature check moves to the bundle (`SecStaticCodeCreateWithPath` on
    the bundle, `kSecCSCheckAllArchitectures | kSecCSStrictValidate`, the
    team-pinned requirement).

  The cached verdict keys on the on-disk identity of: the symlink (`lstat`),
  the inner executable, `Contents/_CodeSignature/CodeResources`, and
  `embedded.provisionprofile`.
- **`syncOCRHelper`:** unchanged (a file next to the symlink).

Tests (`Tests/Core/CLIBinaryStoreTests`, extended, on fixture bundles in a temp
dir):

- `testSyncCopiesBundleAndLinks`.
- `testSyncReplacesLegacyRegularFile`.
- `testSyncSwapIsAtomicOnFailure` (inject a copy failure after the tmp write:
  the old store stays intact).
- `testDigestChangesWithAnyFile`.
- `testInstalledPathRejectsRetargetedSymlink`.
- `testInstalledPathRejectsModifiedInnerFile` (the TOCTOU case).
- `testCacheMissesOnCodeResourcesChange`.
- `testNoBundledCLIIgnoresStore`.

Commands: `make test-swift FILTER='CLIBinaryStoreTests|ConstantsTests'`,
`make lint-swift`.
Contracts: the store path and the symlink (hooks and MCP command lines,
unchanged); `docs/features/tray-daemon-lifecycle.md` (Task 16).

## Task 10: Go lookups relative to the executable

Depends on: none.

Files: `internal/hub/desktop.go` (`findBridge`), `internal/extract/ocr.go`
(`resolveHelperPath`), tests.

Behaviour:

- **`findBridge`** takes the **outermost** `.app/` of the executable path: the
  first `".app/"` index, not `".app/Contents/MacOS/"`. A CLI at
  `…/Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`
  then finds its own app's bridge, before `/Applications`.
- **`resolveHelperPath`** adds one candidate: when the resolved executable sits
  in `…/X.app/Contents/Helpers/<helper>.app/Contents/MacOS/`, also try
  `…/X.app/Contents/MacOS/watchtower-ocr`.

Tests:

- `TestFindBridge_FromNestedHelper`, `TestFindBridge_FromStoreSymlinkFallsBack`;
- the existing `TestFindBridge*` stay green;
- `TestResolveHelperPath_FromNestedHelper`, `TestResolveHelperPath_StoreSymlink`.

Commands: `go test ./internal/hub -run TestFindBridge`,
`go test ./internal/extract -run TestResolveHelperPath`, `make lint-diff`.
Contracts: none.

## Task 11: `WatchtowerCore` — sidecar, classification, failures, the fixture

Depends on: Task 2 (the fixture file).

Files (`WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/`):

- `DatabaseKeySidecar.swift`;
- `DatabaseFileState.swift`;
- `DatabaseKeyFailure.swift`;
- `DatabaseKeyCrypto.swift`;
- `DatabaseKeyCopy.swift`;
- `DatabaseTransferAnswers.swift`.

Tests go in `Tests/Core`.

Interfaces:

- `package struct DatabaseKeySidecar: Codable, Equatable { format, keyID ("key_id"), kind: Kind (.mac/.dev), createdAt ("created_at") }`
  and `static func read(directory: URL) throws -> DatabaseKeySidecar?`. A
  missing file is nil; a corrupt one throws `.sidecarCorrupt`. The validation
  rules equal Go's `ReadSidecar`.
- `package enum DatabaseFileState { case absent, plaintext, encrypted }` and
  `static func classify(path: String) throws -> DatabaseFileState`: Go's
  `ClassifyFile` rule.
- `package enum DatabaseKeyFailure: Error, Equatable`:
  `.locked`, `.keyMissing`, `.wrongKey`, `.notThisBuild`, `.sidecarCorrupt`,
  `.keychain(status: Int32)`.
  - `var offersStartFresh: Bool`: true only for `.keyMissing` and `.wrongKey`.
  - `var offersRetry: Bool`: `.locked`, `.keychain` and `.sidecarCorrupt`.
- `package enum DatabaseKeyCrypto`:
  `static func unwrap(blob: Data, privateKey: SecKey) throws -> Data`, the same
  ECIES algorithm constant. It never touches the Keychain.
- `package enum DatabaseKeyCopy`: the screen titles, bodies and button labels
  (English), and the CLI sentences from Task 5 kept equal by a test.
- `package enum DatabaseCacheSize { static let desktopKiB = 65_536 }`.
- `package struct TransferExportAnswer: Decodable` (`ok`, `file`, `bytes`,
  `passphrase`), `package struct TransferImportAnswer: Decodable` (`ok`,
  `workspace`, `files`, `skipped`, `migrated_to`),
  `package enum TransferPassphrase { static func normalize(_:) -> String? }`.

Tests:

- `DatabaseKeyFixtureTests`: reads `internal/dbkey/testdata/ecies_fixture.json`
  from the repo (the `SQLCipherEngineTests` way of reading `internal/sqlcipher/VERSION`),
  imports the private key with `SecKeyCreateWithData`, unwraps, and compares;
  the fixture's sidecar decodes equal.
- `DatabaseKeySidecarTests`: the same accept and reject table as Go.
- `DatabaseFileStateTests`.
- `DatabaseKeyFailureTests`: `offersStartFresh` is false for `.notThisBuild`,
  `.locked`, `.keychain` and `.sidecarCorrupt`.
- `TransferPassphraseTests`, the same table as Go.
- `TransferAnswerDecodingTests`, from Go-produced golden JSON lines committed
  under `internal/dbtransfer/testdata/` by Task 7. When Task 7 is not merged yet,
  this test is added in Task 14.

Commands: `make test-swift FILTER='DatabaseKey|DatabaseFileState|TransferPassphrase|TransferAnswer'`,
`make lint-swift`.
Contracts: the Go↔Swift dual path (sidecar, classification, ECIES, the
passphrase rule).

## Task 12: Desktop `DatabaseKeyStore` and the keyed GRDB pool

Depends on: Task 11.

Files:

- `WatchtowerDesktop/Sources/Database/DatabaseKeyStore.swift` (new; app target,
  which already links `WatchtowerSync`);
- `WatchtowerDesktop/Sources/Database/DatabaseManager.swift`;
- `WatchtowerKit/Sources/WatchtowerSync/Secure/KeychainBackend.swift`
  (`error(for:)` made `public`);
- tests.

Interfaces:

- `protocol DatabaseKeychain: Sendable`: `accessGroup() throws -> String`,
  `wrapped(account:group:) throws -> Data?`,
  `seKey(tag:group:) throws -> SecKey?`.
- `struct SecItemDatabaseKeychain: DatabaseKeychain`:
  - `accessGroup` from `SecTaskCopyValueForEntitlement`;
  - `wrapped` through `SecItemKeychainBackend(service: "com.watchtower.dbkey").read(account:group:)`;
  - `seKey` through `SecItemCopyMatching` (`kSecClassKey`, the tag, the group,
    data protection, `kSecReturnRef`, `kSecUseAuthenticationUIFail`).
- `final class DatabaseKeyStore: Sendable`:
  - `init(keychain: DatabaseKeychain = SecItemDatabaseKeychain())`;
  - `func key(forDatabaseAt path: String) throws -> Data?`: nil for a plaintext
    file, else the key, or a thrown `DatabaseKeyFailure`;
  - `func status(forDatabaseAt path: String) -> DatabaseKeyStatus`, for the
    Settings line.

  It caches per directory, and it never creates.
- `DatabaseManager.init(path: String, keyStore: DatabaseKeyStore = .shared)`.
  When `key(forDatabaseAt:)` returns data, the **first** `prepareDatabase`
  closure, added before `DBLockInstrumentation.install`, runs
  `PRAGMA key = "x'<hex>'"`, then `PRAGMA cipher_compatibility = 4`, then
  `PRAGMA cache_size = -65536`. The hex string is built once and released when
  the pool is configured. A first-read `SQLITE_NOTADB` maps to `.wrongKey`.

Behaviour:

- Error mapping: an absent entitlement → `.notThisBuild`, with no `SecItem` call.
  Then `KeyStoreError.locked` → `.locked`, not found → `.keyMissing`, and any
  other status → `.keychain(status)`.
- A `dev` sidecar → `dbkey.dev`.

Tests (`Tests/DatabaseKeyStoreTests`, with a fake `DatabaseKeychain`):

- `testPlaintextNeedsNoKeychain`.
- `testMacReadsAndCaches`.
- `testNoEntitlementNeverQueries`.
- `testLockedNotFoundOtherMapping`.
- `testDevKeyFile`, `testEncryptedWithoutSidecarIsKeyMissing`.
- `testKeyedPoolOpensGoCreatedFile`: through `SQLCipherInteropTests`' Go helper,
  a new case `dev-workspace` writes a dev-keyed workspace with the app's schema
  floor tables, and `DatabaseManager(path:)` opens it and checks `cache_size`.
- `testWrongKeyIsWrongKey`.
- `testKeyPragmaRunsBeforeInstrumentation` (the instrumentation's first
  statement succeeds on a keyed file).
- Kit: `make kit-test FILTER=KeyStoreTests` stays green.

Commands: `make test-swift FILTER='DatabaseKeyStoreTests|SQLCipherInteropTests|DatabaseManagerTests'`,
`make kit-test FILTER=KeyStoreTests`, `make lint-swift`.
Contracts: Go↔Swift (the kind rules and errors). The phone is untouched (it
never keys).

## Task 13: Desktop launch — the key screen and Start fresh

Depends on: Task 12, Task 5.

Files:

- `WatchtowerDesktop/Sources/App/Navigation.swift`;
- `WatchtowerDesktop/Sources/App/DatabaseKeyView.swift` (new, beside
  `AmbiguousWorkspaceView.swift`);
- `WatchtowerDesktop/Sources/App/AppState+DatabaseLaunch.swift`;
- `WatchtowerDesktop/Sources/App/AppState.swift` (state);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseKeyScreenModel.swift`
  (new, pure);
- tests.

Behaviour:

- **Routing:** `Navigation.Screen` gains `.databaseKey`. `screen(isLoading:ambiguousWorkspaces:databaseKeyFailure:needsOnboarding:)`
  picks it after `.splash` and before `.ambiguousWorkspace` and `.onboarding`.
- **`handleLaunchDatabaseFailure`:** when the error is a `DatabaseKeyFailure`,
  it sets `appState.databaseKeyFailure` and **does not** run
  `reconcileOnboarding`. A lost key must never fall into onboarding, which would
  run `workspace init` over the old workspace. It does not call
  `restoreDaemonStoppedForCompaction()`'s start, and every daemon start path is
  a no-op while `databaseKeyFailure != nil`, including the tray's Sync Now and
  Pause.
- **`DatabaseKeyView`** (DesignKit, full window like `AmbiguousWorkspaceView`).
  Variants from `DatabaseKeyScreenModel`:
  - **`.keyMissing` / `.wrongKey`:** title "Watchtower can't unlock its
    database on this Mac." Body: "The key that opens it stays on the Mac that
    created it. If you moved to this Mac, import the transfer file you made on
    the old one." Buttons:
    - **Import a transfer file…** (Task 14's sheet with `replace: true`);
    - **Start fresh**, after a confirm alert: "Your current database is kept as
      an unreadable file and Watchtower starts empty. Accounts need to be
      connected again." It runs `watchtower db start-fresh --json`, clears the
      failure, and continues into onboarding;
    - **Quit**.
  - **`.notThisBuild`:** the spec §5.4 sentence, and **Quit** only.
  - **`.locked`:** "Watchtower's database key is not available yet." **Try
    Again** (re-runs `migrateCompactOpen`) and **Quit**.
  - **`.keychain` / `.sidecarCorrupt`:** "Watchtower couldn't read its database
    key." The OSStatus in secondary text, **Try Again**, **Report a Problem**
    and **Quit**.

Tests:

- `NavigationTests` (Core): `testKeyFailureWinsOverOnboardingAndAmbiguous`.
- `DatabaseKeyScreenModelTests` (Core): the buttons per variant, and no Start
  fresh outside `.keyMissing`/`.wrongKey`.
- `AppStateKeyLaunchTests`:
  - `testKeyFailureDoesNotReconcileOnboarding`;
  - `testKeyFailureBlocksDaemonStarts` (every start entry, through the
    `DaemonControl` fake);
  - `testStartFreshRunsCLIThenOnboarding` (fake CLI);
  - `testStartFreshFailureStaysOnScreen`;
  - `testTryAgainReopens`.
- `make desktop-shots DESKTOP_SHOTS=<scratch>` for the four variants, attached
  to the review.

Commands: `make test-swift FILTER='NavigationTests|DatabaseKeyScreenModelTests|AppStateKeyLaunchTests'`,
`make lint-swift`.
Contracts: the CLI's `db start-fresh --json` keys; the `DatabaseKeyCopy`
sentences against Task 5's (Task 11 test).

## Task 14: Desktop transfer — Move to another Mac, and Import

Depends on: Task 7, Task 11, Task 13.

Files:

- `WatchtowerDesktop/Sources/Services/DatabaseTransferCenter.swift` (new, owned
  by `AppState`);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseTransfer/{TransferExportModel,TransferImportModel,TransferCLI}.swift`
  (pure, `TransferCLI` protocol);
- `WatchtowerDesktop/Sources/Views/Settings/{SystemSettings.swift,DatabaseSettingsSection.swift,TransferExportSheet.swift}`;
- `WatchtowerDesktop/Sources/Views/Shared/TransferImportSheet.swift`;
- `WatchtowerDesktop/Sources/Views/Onboarding/OnboardingGoalsStepView.swift`.

Behaviour:

- **Settings → System → new "Database" section**, between Workspace and AI:
  - a status line from `DatabaseKeyStore.status`:
    - "Encrypted · the key stays on this Mac";
    - "Encrypted with a development key (not bound to this Mac)";
    - "Not encrypted yet";
  - **Move to another Mac…** opens `TransferExportSheet`:
    1. A short explanation: what moves (everything in the database, memory,
       recordings, attachments) and what does not (account sign-ins, phones,
       agent analytics, which is rebuilt).
    2. **Choose Location…** (`NSSavePanel`, default name
       `Watchtower-<date>.wttransfer`).
    3. A progress state.
    4. The passphrase, shown **once**, in monospace groups, with **Copy** and
       the line "Keep this passphrase: the file cannot be opened without it."
    5. **Done** clears the passphrase from memory. Errors show the CLI sentence.
  - The export runs in `DatabaseTransferCenter`, so closing Settings does not
    stop it. The sheet reopens on the running export.
- **Import sheet** (`TransferImportSheet`, shared): **Choose File…**
  (`NSOpenPanel`, `.wttransfer`), a passphrase `SecureField`, and **Import**.
  It runs `watchtower db transfer import FILE --passphrase-stdin --json` (with
  `--replace` from the key-loss screen), writing the passphrase to the child's
  stdin and never into argv. Then the app runs `migrateCompactOpen`, and
  `reconcileOnboarding` completes from the imported profile. The CLI's wrong
  passphrase sentence stays in the sheet with the field cleared. After
  success: "Imported. Connect your accounts again in Settings → Connections."
  and **Delete the transfer file** (to the Trash).
- **Onboarding Goals step:** a link button, "Moving from another Mac?
  Import…", shown only while no database exists.

Tests:

- `TransferExportModelTests` (Core): the states, the passphrase cleared on Done
  and on dismiss, a CLI error shown as is, and a cancel leaving nothing.
- `TransferImportModelTests` (Core):
  - the passphrase goes only to stdin (the fake `TransferCLI` records argv);
  - wrong passphrase → field cleared;
  - `--replace` only from the key screen;
  - success → reopen requested.
- `DatabaseTransferCenterTests`: `testExportSurvivesSheetClose`.
- `OnboardingGoalsImportLinkTests`: the link shows only with no database.
- `desktop-shots` of the export sheet's three states and the import sheet.

Commands: `make test-swift FILTER='TransferExportModelTests|TransferImportModelTests|DatabaseTransferCenterTests|OnboardingGoalsImportLinkTests'`,
`make lint-swift`.
Contracts: Task 7's JSON lines and `--passphrase-stdin`.

## Task 15: the `cache_size` measurement (spec §5.5)

Depends on: Task 4, Task 7.

Agent work, on a copy of an install. The copy is taken with `watchtower db shell`
or `sqlite3 .backup` of a **copy**, into the scratchpad. It is encrypted with
`db.ExportEncrypted` and a throwaway raw key through a test-only helper,
`internal/db/cmd/cachebench` (a `//go:build ignore` program, never built by
`build-app.sh`), which then runs the Stage 1 query set:

- inbox mentions `LIKE`, linkscan `LIKE`, channel stats `GROUP BY`;
- `messages_fts` top 50, KB search shape, 1000 point lookups;
- one full daemon-cycle-shaped scan.

Each runs on plaintext and on encrypted, at `CacheDefault`, `CacheCommand` and
`CacheDaemon`, with the Stage 1 note's method (first run, then the median of 6).

- **Bar:** the three hot scans encrypted at `CacheDaemon` within 1.2× of the
  modernc column in `docs/features/db-encryption.md`.
- **Output:** the raw table goes to target #1277 as a comment. The feature note
  records the verdict and the sizes kept. If the bar is missed, the follow-up
  target from spec §5.5 (incremental LIKE scans) is opened and the cache is not
  raised.
- The Desktop's inbox and search screens are checked by eye on a scratch build
  pointed at an encrypted copy (Task 17's scratch workspace).

Commands: `go run ./internal/db/cmd/cachebench -db <scratch copy>` (the program
prints a Markdown table).
Contracts: none. The sizes in Task 4 change only through a follow-up commit
if the data says so.

## Task 16: docs and guide

Depends on: Task 5, Task 6, Task 7, Task 13, Task 14.

- `docs/features/db-encryption.md`: a Stage 2 section, as built. It covers:
  - `internal/dbkey` (kinds, item names, the pending protocol and its crash
    table, the error map per caller);
  - `db.KeySource` and the header rule;
  - `cache_size`;
  - the helper bundle and the store;
  - `db shell`, `db key status`, `db start-fresh`, transfer;
  - the key-loss screen;
  - the Stage 3 seams (list below);
  - the gate results.

  Replace "No key yet" in the header.
- `docs/features/README.md`: the db-encryption summary line gains Stage 2's key
  types and CLI verbs.
- `docs/features/tray-daemon-lifecycle.md`: the `CLIBinaryStore` paragraph
  (bundle + symlink, the bundle digest and signature).
- `docs/features/onboarding-v2.md`: the import link on Goals.
- `docs/features/go-hub.md`: `findBridge` outermost `.app`, and the CLI-only
  Mac download is a bundle.
- `docs/features/revoke-purge.md` line 93 (#603): replace with spec §7 — no
  lease lock by withholding the key in v1, purge on lease expiry stays, and a
  cryptographic lease belongs with #608.
- `docs/features/files-outside-db.md`: Stage B's key source now exists
  (`dbkey.Store.Existing`, Swift `DatabaseKeyStore.key(forDatabaseAt:)`).
- `CLAUDE.md` § Database & Migrations: one sentence. "Inspect a database with
  `watchtower db shell` (read-only by default); `sqlite3` cannot read an
  encrypted file, and a repo-built CLI is refused on the installed app's
  database."
- `git grep -n 'sqlite3 -readonly\|sqlite3 ~'` outside `docs/superpowers`,
  `docs/review` and `docs/audit`: replace with `watchtower db shell`.
- **Guide** (per `docs/guide/WRITING.md`, a Learn card `since: next` for each new
  capability):
  - `docs/guide/concepts/privacy.md`:
    - new databases are encrypted, and the key stays on this Mac;
    - what a copy of the folder shows;
    - history before the switch is not scrubbed;
    - recovery is the transfer file only;
    - card "Move Watchtower to a new Mac".
  - `docs/guide/reference/cli.md`: `db key status`, `db shell`, `db transfer export|import`,
    `db start-fresh`.
  - `docs/guide/reference/settings.md`: System → Database, Move to another Mac.
  - `docs/guide/start/setup.md`: "Moving from another Mac? Import…" on the first
    screen.
  - `docs/guide/features/headless-host.md`: the Mac download is
    `Watchtower CLI.app`; link `Watchtower CLI.app/Contents/MacOS/watchtower`
    onto PATH; Linux databases stay unencrypted (per O1).
  - `docs/guide/troubleshooting/database-cannot-be-unlocked.md` (new): the three
    screens, what Start fresh keeps, and the transfer file. Added to
    `docs/guide/troubleshooting/README.md` and `docs/guide/README.md`.

Commands: `go test ./docs/guide/ ./internal/learn/`, `make lint-diff`, and a
manual read against `WRITING.md`.

## Task 17: manual checks on a signed scratch build

Depends on: Task 8, Task 9, Task 13, Task 14.

The owner or an agent with the owner watching for dialogs, on a Developer ID +
profile build (`make app-dev`, which signs with the DevID profile), always on
`--workspace stage2-check-<n>`, never on the live workspace. Results go into the
feature note's Stage 2 section (team id redacted).

- [ ] `codesign -dv` on the helper bundle: Identifier `watchtower`, the
  entitlements carry the app id and the group. `spctl -a -vv` on the app passes.
- [ ] `bin/watchtower --workspace stage2-check-1 workspace init` → a `mac`
  sidecar. The app opens that workspace with no dialog. This is G6: the CLI
  creates, the app reads.
- [ ] The hook path: a Claude Code hook stub runs `bin/watchtower workbench ask-guard`
  on the encrypted scratch workspace. No dialog; 6–10 ms more in the hook timing.
- [ ] Screen locked for 2 minutes, with the daemon running on the scratch
  workspace and a `launchctl asuser` job opening it every 10 s: no error (G2 in
  our shape).
- [ ] A repo-built `go build` CLI on the scratch workspace → the
  "locked to the signed app" sentence, exit 1, no dialog.
- [ ] `/usr/local/bin/watchtower` → `Contents/MacOS/watchtower` compatibility
  symlink: it runs and reads the key (G7).
- [ ] Transfer round trip into a second macOS user account (its Keychain has no
  key, so it is a new Mac):
  1. Copy the workspace folder without the transfer: the key-loss screen.
  2. Import the transfer file: the data is there, and accounts show reconnect.
  3. Start fresh in a third run: files set aside, nothing deleted.
- [ ] The CLI-only zip (`Watchtower CLI.app`, no app installed, in the second
  user account): `workspace init` creates a `mac` key, and `db key status` says
  bound to this Mac (G8).
- [ ] Cleanup: the scratch workspaces are deleted. Their Keychain items are
  left (harmless, no delete command in v1), and the left key ids are recorded
  on the board.

## Task 18: phase gate and umbrella gate

Depends on: every other task.

Controller:

- `make test`, `make test-swift` (with the Kit and interface), `make lint-all`
  (with `make gen-interface-check`; no tower API changed);
- `go test -race ./internal/dbkey ./internal/db/... ./internal/dbtransfer`;
- `go test ./cmd/...`;
- `make test-scripts`;
- `scripts/leak-check.sh` over the umbrella;
- `make mobile-test` (the Kit's `KeychainBackend` changed visibility only);
- every other `.github/workflows/*.yml` job by its own command. A job that
  cannot run locally is named in the report.

Then `local-review`, and `debate-review` on the umbrella before its PR into
main, with the owner's approval.

---

## Seams Stage 3 needs (left in place, not used here)

- `dbkey.Store.Mint` + `Pending.Commit`. Stage 3 mints before the swap and
  commits after it. Its crash table row "encrypted, no sidecar" becomes
  "encrypted + `dbkey.json.pending` whose key loads → Commit". Stage 3 runs with
  the daemon stopped, so a concurrent `ForNew` promoting that pending file early
  is harmless (the key is the same). The Stage 3 plan re-checks this.
- `db.ClassifyFile`: Stage 3's "due" check (a `SQLite format 3` header on either
  file).
- `db.ExportEncrypted(…, key, nil)` + `db.VerifyCopy`: Stage 3 §6.2 steps 2–3
  verbatim. Stage 3 adds the exclusive lock, `renameatx_np(RENAME_SWAP)` and the
  leftovers.
- `dbkey.Store.Capability()`: Stage 3's `skipped: no_keychain` for `dev` and
  unsupported builds.
- The new-`agentlog.db`-beside-plaintext rule (Decision 1): Stage 3 encrypts
  both files with one key.
- `Navigation.Screen.databaseKey` and `DatabaseKeyFailure`, reused by Stage 3's
  splash failures. `cache_size` budgets apply to any keyed handle, so encrypted
  installs get them with no further change.
- FILES-02 (#604 Stage B): `dbkey.Store.Existing(dir)` and Swift
  `DatabaseKeyStore.key(forDatabaseAt:)` return the raw key for its HKDF.

## If the gate fails

The fallbacks are spec §5.3's:

- **G1 or G4** (the helper cannot read the group, or an update loses access):
  a second App ID `com.watchtower.cli` with a shared group
  `<TEAM>.com.watchtower.shared`. Changes:
  - Task 8: a separate `WATCHTOWER_CLI_PROFILE`, with the shared group in both
    signing copies;
  - Tasks 2 and 12: `AccessGroup()` returns the shared group from
    `keychain-access-groups`, not the application id.

  If both fallbacks fail, the last resort (a key served over the daemon or
  session-host socket after an audit-token team check) needs a design and an
  ask before any code.
- **G2** (no read while the screen is locked): a running process is unaffected
  (the key is cached). Processes started while locked get `ErrLocked`. The fix
  is in the items' accessibility; if the SE key's `.privateKeyUsage` is the
  cause, use the G3 fallback below. Task 5's hook table already covers the
  fail-open.
- **G3 with the SE key** (an SE key made by one executable is unusable by the
  other, in either direction — G6 is the direction this plan uses): Q2 (b).
  Drop the SE wrap and store the raw key as the `ThisDeviceOnly` generic
  password. This needs the owner's re-approval of Q2. Changes:
  - Task 2: no SE ops, and the `Keychain` interface loses
    `CreateSEKey`/`Wrap`/`Unwrap`;
  - Tasks 1 and 12: the mac read path is one item;
  - Task 11: the fixture becomes item names and the sidecar only.
- **G5** (a prompt or a file-keychain item on an ad-hoc build): the
  entitlement pre-check (Decision 4) means no `SecItem` call happens on such a
  build. A G5 failure would only show up through some other code path, and is
  investigated before Task 5 merges.
- **G6, G7 or G8** (plan-specific checks, below):
  - G7 failing (notarization refuses the `Contents/MacOS/watchtower` symlink):
    drop the symlink. `install.sh` links the helper. Existing
    `/usr/local/bin/watchtower` links break, and the release notes say to
    re-run `install.sh` (O3).
  - G8 failing (the standalone bundle does not get the group): the CLI-only
    Mac download falls back to `dev` keys. That needs an owner decision before
    release.
  - The `--identifier watchtower` signature being refused: change
    `ownerconfirm.CLIIdentifier` to `com.watchtower.desktop.cli`
    (`internal/ownerconfirm`; its pinned requirement test changes, with no
    inventory entry).

**Gate items this plan adds** (they should run with G2/G3 if possible):

- **G6:** a key the **CLI** creates (SE key + wrapped item) is read by the
  **app**. The existing G3 only checks app → CLI, but here only Go creates keys.
- **G7:** a notarized app with `Contents/MacOS/watchtower` as a symlink into
  the helper passes `spctl`, and the symlink runs with the helper's
  entitlements.
- **G8:** the stapled `Watchtower CLI.app` from the CLI zip, on a Mac with no
  Watchtower.app, creates and reads a key with no prompt.

## Owner decisions / visible changes

Decisions needed before the matching task merges:

- **O1 (Task 1, 16).** Headless **Linux** hosts: new workspaces stay
  **plaintext** (recommended: a key file beside the database protects nothing),
  or a `dev` key. Spec §11 assumed no Linux binary.
- **O2 (Task 8, 16).** The CLI-only Mac download becomes a `Watchtower CLI.app`
  bundle (the only way a headless Mac gets a Mac-bound key). The headless guide
  changes.
- **O3 (Task 8).** `Contents/MacOS/watchtower` stays as a compatibility symlink
  (recommended), so `install.sh` links survive updates. If G7 fails, they break
  once.
- **O4 (Tasks 5, 7).** `db transfer export`, `db transfer import` and
  `db start-fresh` are refused under a coding agent, like `db shell --write`.
  Spec §5.7 names only `--write`.
- **O5 (Task 7).** Transfer contents beyond spec §5.8's list: `chat_files/` and
  `project_files/` are included; `config.yaml` (settings), `workchat-attachments/`
  and the MobileHub sidecar are not.
- **O6 (Task 16).** Spec §10 says to record the `cache_size` numbers in the plan,
  and the house rule keeps install-derived numbers out of the repo. The plan
  puts the raw numbers on the board and the verdict in the note.
- **O7 (Task 16).** Q3 (a)'s "tied to this Mac" notice is a Stage 3 item. New
  Stage 2 installs are encrypted from day one and get only the guide page and a
  Learn card, no notice. Should they get the notice now?
- **O8 (Task 7).** BACKUP-01: `db transfer import` creating a workspace applies
  the Time Machine exclusion. That adds a fourth entry point to the contract
  text, with a guard `TestBackup01_TransferImportApplies` (stronger, but a
  contract edit).

Visible changes:

- **V1.** New top-level screen **"Watchtower can't unlock its database on this
  Mac."**, in the main window where `AmbiguousWorkspaceView` shows. It has
  Import / Start fresh / Quit, plus the "locked to the signed app" (Quit only),
  "key not available yet" (Try Again) and "couldn't read its key" (Try Again,
  Report a Problem) variants.
- **V2.** **Start fresh** confirm alert. Files are renamed `.unreadable-<date>`,
  never deleted.
- **V3.** **Settings → System → Database** (new section in the existing System
  pane): the status line and **Move to another Mac…** with the export sheet
  (location, progress, the passphrase shown once with Copy).
- **V4.** **Onboarding → Goals** (first screen): "Moving from another Mac?
  Import…" and the import sheet (also opened from V1).
- **V5.** CLI: `db key status [--json]` (text above), `db shell`,
  `db transfer export|import`, `db start-fresh`. Key error sentences on every
  command.
- **V6.** A repo-built or ad-hoc CLI or app is refused on an installed app's
  database.
- **V7.** The release CLI zip contains `Watchtower CLI.app`.
- **V8.** New installs are encrypted. `sqlite3` no longer opens their database.
  Existing installs are unchanged until Stage 3.

## Docs that change

- `docs/features/`: `db-encryption.md`, `README.md`, `tray-daemon-lifecycle.md`,
  `onboarding-v2.md`, `go-hub.md`, `revoke-purge.md`, `files-outside-db.md`.
- `docs/guide/`: `concepts/privacy.md`, `reference/cli.md`,
  `reference/settings.md`, `start/setup.md`, `features/headless-host.md`,
  `troubleshooting/database-cannot-be-unlocked.md` (new),
  `troubleshooting/README.md`, `README.md`.
- `CLAUDE.md` (one sentence on `db shell`).
- `docs/inventory/backup.md` only if O8 is approved.
