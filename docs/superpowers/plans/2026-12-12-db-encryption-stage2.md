# Database encryption, Stage 2 — the key (board #603, target #1277)

Goal: new workspaces are created encrypted, with a random 32-byte key that is
wrapped by a Secure Enclave key and kept in the data protection Keychain,
readable without a prompt by the app and by the CLI, which now ships as a helper
bundle. Unsigned builds get a `dev` key file and never open a `mac` database.
Encrypted handles get a sized `cache_size`. `watchtower db shell` replaces
`sqlite3`. A recovery phrase, made only when the owner asks, lets a new Mac
unlock the database that Migration Assistant carried over, and a blocking screen
handles a lost key. Existing plaintext installs keep opening as plaintext: Stage 3
encrypts them, and this plan only leaves the seams it needs.

Spec: `docs/superpowers/specs/2026-10-21-db-encryption-design.md` §5 (all of
it), §7, §8, §10 (Stage 2 tests), §11. Approved by the owner on 2026-10-21 (ask
#483), Q1–Q4 = (a); §5.8 and §8 revised 2026-12-12 (board #1277: Migration
Assistant plus a recovery phrase instead of a transfer file). Stage 1 as built:
`docs/features/db-encryption.md`. The Keychain gate (G2, G3 with the SE key, on our team's profile) runs in parallel;
this plan assumes it passes. "If the gate fails" is near the end.

## Global Constraints

- Inner loop only, per task: `go test ./internal/<pkg>` for the touched
  packages (plus any package a task names) and `make lint-diff` for Go. For Swift:
  `make test-swift FILTER=<Class>`, `make kit-test FILTER=<Class>` and
  `make lint-swift` (`lint-diff` never checks Swift). For scripts:
  `bash scripts/tests/<test>.sh`. No `-count=1` by reflex. The full gate
  runs once per phase and once in Task 19, by the controller.
- **No dev CLI on the live database, and no test key in the live Keychain
  group.** Every check runs on test fixtures, a `t.TempDir()` workspace, or a
  scratch workspace (`--workspace stage2-check-<n>`) on a signed scratch build
  (Task 18). A repo-built CLI has no entitlement and, after this plan, is
  refused on a `mac` database anyway. Task 18's signed scratch build shares the
  installed app's access group, so its scratch keys land in that group and stay
  there (no delete or prune in v1, spec §11): Task 18 records their key ids on
  the board, and `db key status` lists them under other keys.
- **Never delete `WatchtowerDesktop/.build`.** A new worktree copies main's
  `.build` with `cp -c` and removes only the path-bound `ModuleCache`.
- **Parallel lanes** per the table below, each in its own worktree and branch,
  merged by the controller into the Stage 2 branch `feature/1278-stage2-key` (itself under the umbrella `feature/1275-db-encryption`).
  At most three implementers at a time. Run `bash scripts/dev-health.sh`
  before each phase and stop dispatching on `HEALTH: overloaded`.
- **No team id in the repo.** Entitlements get the application identifier and
  team identifier from the provisioning profile at sign time, as
  `provision-profile-check` already does. Docs write `<TEAM>`.
- Public repo hygiene (CLAUDE.md): test keys and the ECIES fixture are
  generated test material, never a real key. No live-install data in fixtures,
  docs or commits. The `cache_size` measurement (Task 16) takes its numbers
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
  (an `*dbkey.OSStatusError` unwraps to it), `dbkey.ErrUnsupported`,
  `dbkey.ErrCreateBusy` (the `dbkey.lock` wait ran out), `db.ErrWrongKey` and
  `db.ErrNoKeySource` (an encrypted file met by a process that installed no key
  source: a `cmd` path that skipped the wiring, or a tool built on `internal/db`
  alone).
  They surface through `errors.Is` from every opener. A caller never maps an
  unknown error to "key missing": only `ErrKeyMissing` and `ErrWrongKey` offer
  **Start fresh**.
- Behavior inventory: read `docs/inventory/backup.md` (BACKUP-01: `cmd/db.go`,
  `cmd/workspace.go`, `cmd/sync.go`), `docs/inventory/diagnostics.md` (DIAG-01:
  `watchtower diagnostics` opens through `OpenExistingContext`),
  `docs/inventory/files.md` (FILES-02, planned: the sealed-file key is derived
  from this key) and `docs/inventory/account-purge.md` (§7 changes a doc line
  only). No guard test is weakened. DIAG-01's output does not change: a key
  error is one more open failure, classed as before. BACKUP-01 does not change:
  on a new Mac, `db migrate` applies the exclusion before it opens the database,
  so a Migration Assistant copy gets its attribute back on the first launch
  even while the key is missing.
- Every pinned `--json` and `dblock.jsonl` key stays. New commands get new keys,
  listed below.
- Tests that spawn processes (the two-process key race, the hook fail-open
  table) kill and wait for their process group in `t.Cleanup`, on the failure
  path too. Packages that make git repositories already call
  `gittest.DisableBackgroundGit()`.
- **Where Go tests run.** CI's Go Test shards run on the owner's Mac when its
  runners are online and on `ubuntu-24.04` otherwise (fork PRs, API errors);
  the race pass always runs on `ubuntu-24.04`. So every Go test passes on
  Linux too: only a genuinely darwin fact (cgo Keychain, the unsigned test
  binary) sits in a `_darwin_test.go` file or carries `//go:build darwin`.
  Tests never reach the real Keychain for a key kind: they build a
  `dbkey.Store` on `internal/dbkey/dbkeytest` (Task 1).
- **`cmd` tests and keys.** `cmd/testmain_test.go` calls
  `db.InitTestFileTemplate()`, which seeds every new file with a **plaintext**
  template before classification. A `cmd` test that needs a new encrypted
  workspace calls `db.LeaveTestFileUnseeded(<dir>/watchtower.db)` (and the
  same for `agentlog.db`) before the open, or builds the encrypted file
  explicitly with the fixed test key. It installs its store through
  `withTestKeyStore(t, store)` (Task 5: swaps the process-wide key source,
  restores it in `t.Cleanup`), never directly, and such a test does not call
  `t.Parallel()`.
- Swift: read "Swift / Desktop conventions" in `docs/review/review-rules.md` and
  `docs/design/desktop-style-guide.md`. New screens use the DesignKit. Pure
  logic goes in `WatchtowerCore`/`Tests/Core`. Async work that must outlive a
  closed sheet (a recovery phrase being made and not yet shown) lives in a center
  owned by `AppState`.
- Review checklist for every implementer: `docs/review/review-rules.md`
  §§ Go conventions and Swift / Desktop conventions, plus this section.
  Implementers self-review against it before hand-back.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **No goose migration.** The key lives in files and the Keychain, the
  recovery file is a JSON file in the workspace. `schema.sql` does not change.
- **The phrase is a secret.** It is never in argv, a log, `watchtower.log`,
  `daemon.log`, a crash report or an error message. Go holds it in a `[]byte`
  that is zeroed after use; the Desktop holds it in the center until **Done**.

## Decisions fixed by this plan

1. **A file's header decides; the sidecar names the provider.** An existing file
   that starts with `SQLite format 3\0` opens as plaintext. Any other existing
   non-empty file is encrypted and needs `dbkey.json`, and with no sidecar the
   open fails `ErrKeyMissing`. An absent or zero-byte file is new. This refines
   spec §5.6's first wording, "no sidecar means plaintext", in two places where
   that rule breaks (spec §5.6 now states the header rule; §13 records it as a
   plan refinement shown to the owner in the plan review, ask #1228):
   - a new `agentlog.db` beside a plaintext `watchtower.db` (an existing install
     in Stage 2). It is created **plaintext**, so both files are encrypted
     together in Stage 3;
   - Stage 3's window where the key exists before the sidecar.
2. **A pending sidecar makes key creation crash-safe** (§5.2). Under the
   `dbkey.lock` flock: write `dbkey.json.pending` (key id and kind), create the
   SE key, wrap the DB key, add the wrapped item, then rename the pending file to
   `dbkey.json` (`Pending.Commit`). Every crash state is visible from the files.
   Stage 3 calls `Mint` before its swap and `Commit` after it. This replaces spec
   §6.3 row 3's first wording ("key_id from the only `com.watchtower.dbkey`
   item"), which is ambiguous with several workspaces or a crashed create. Spec
   §6.3 row 3 now reads "promote the pending sidecar" and binds Stage 3's plan to
   it; §13 records it as a plan refinement (ask #1228).
3. **Only Go creates keys.** Every path that creates a database goes through the
   CLI: `workspace init`, `db migrate`, and Stage 3's `db encrypt`; and only Go
   writes Keychain items, including `db key recovery unlock`, which installs an
   existing key on a new Mac. Swift's `DatabaseKeyStore` only reads, and the
   Desktop reads only the recovery file's header (Task 14). So the shared fixture is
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
     Test: `TestOpen_NewWorkspacePlaintextOffDarwin` (Task 3; CI's Go
     (linux/arm64) job only) — a new workspace's `watchtower.db` and
     `agentlog.db` start with `SQLite format 3` and no `dbkey.json` is written;
     a copied `mac` sidecar is refused (spec §5.6).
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
   | `db.ErrNoKeySource` | exits 1 | exits 1 | fail open | not reachable (the Desktop opens through GRDB, never through Go); a CLI answer `no_key_source` shows its sentence |
   | `dbkey.ErrCreateBusy` (only where a key is created or changed: `workspace init`, `db migrate`, recovery verbs) | exits 1 | exits 1 with Task 7's `busy` sentence | fail open | never from GRDB (Swift never creates); onboarding's `workspace init` failure shows the CLI's sentence as today's CLI-error text, and its Continue retries |

   `db.ErrNoKeySource` is a wiring bug, not a key state: it never offers Start
   fresh and never reads as `ErrKeyMissing`. Its sentence: "This Watchtower
   build can't open encrypted databases. Use the installed app's watchtower
   command." (`errors.Is(err, db.ErrNoKeySource)`; it does not wrap
   `ErrKeyMissing`).

   The key is cached for the process's life after its first read, so a running
   daemon never meets `ErrLocked` again.
10. **`cache_size` only on encrypted handles.** Plaintext handles keep today's
    default, because Stage 1 measured a larger cache as slower on plaintext full
    scans. Sizes as in spec §5.5. Task 16 decides whether they stay.
11. **The recovery file** (spec §5.8, owner decision on board #1277):
    - **Absent by default.** Only `db key recovery create` (Desktop: Settings →
      System → Database → **Prepare to move to a new Mac…**) writes it. Nothing
      at onboarding.
    - **Format 1** as spec §5.8: JSON, PBKDF2-HMAC-SHA256 (600 000 iterations,
      32-byte salt), AES-256-GCM (12-byte nonce), the header as associated data,
      `key_id` checked against the sidecar before the phrase is read (the CLI
      runs `UnlockPrecheck` before it prompts, Task 7). Readers
      accept 600 000–5 000 000 iterations.
    - **`mac` kind only.** `dev` (the key file moves with the folder) and
      plaintext workspaces are refused with `ErrRecoveryNotNeeded`.
    - **Every write under `dbkey.lock`**: create, forget and unlock serialize
      with each other and with key creation.
    - **Kept after unlock** (O9). The success text suggests a new phrase or
      Forget once the move is done.
    - **Set aside, never orphaned.** `db start-fresh` and the stale-sidecar
      path rename `dbkey.recovery` along with `dbkey.json`, so a set-aside
      database keeps its own recovery file. `db start-fresh` also renames a
      `dbkey.dev`, so a set-aside `dev` database keeps its key file.
    - **Agents.** `db key recovery create` (prints a secret), `unlock`,
      `forget` and `db start-fresh` are refused under the agent markers
      (`refuseUnderAgent`), like `db shell --write` (O4).
    - **Only Go unwraps.** Swift parses the header to pick the key-loss
      screen's variant; every action runs the CLI. The shared fixture pins
      the header rules and phrase normalization on both sides.

## Lanes

| Lane | Tasks | Kind |
|---|---|---|
| A — key core (Go) | 1 → 2 | Go, cgo |
| B — openers (Go) | 3 (after 1) → 4 | Go |
| C — commands (Go) | 5 (after 1, 2, 3, 4) → 7; 6 (after 1, 3, 5) | Go |
| D — packaging | 8 and 10 in parallel; 9 (Swift) in parallel, merged together with 8 | shell, Go, Swift |
| E — Desktop | 11 (after 2) → 12 → 13 (also after 5) → 14 (also after 7) → 15 → 15b | Swift |
| — | 16 (after 3, 4), 18 (manual, after 8, 9, 13, 14, 15, 15b, 16), 17 (docs, after 5, 6, 7, 8, 9, 10, 13, 14, 15, 15b, 16, 18), 19 (gate) | controller and agents |

Phases (the controller runs the phase gate after each; at most three
implementers at a time; "after N" means after N is merged into the umbrella):

- **P1** = 1, 8, 9, 10 in parallel, then 3 once 1 is merged (Task 3 needs
  `internal/dbfile` and the real `Store` from Task 1). 8 and 9 merge together.
- **P2** = 2 and 4 in parallel; then 5 and 11, both started only after 2 is
  merged (on darwin `SystemKeychain` comes from Task 2), and 5 also after 4
  (both edit `cmd/sync.go`).
- **P3** = 6, 7, 12, 16; then 13 (after 12).
- **P4** = 14 → 15 → 15b (lane E's order); then 18 (manual, includes the
  by-eye `cache_size` check moved from 16); then 17 last (it records 16's
  verdict and 18's gate results). Then 19.

---

## Task 1: `internal/dbkey` — sidecar, kinds, creation under the lock

Depends on: none.

Files: `internal/dbkey/{dbkey.go,sidecar.go,store.go,dev.go,lock.go,errors.go}`,
`internal/dbkey/keychain_other.go` (`!darwin`: `func SystemKeychain() Keychain`
returns nil; here rather than in Task 2 so Task 3's off-darwin test can wire the
real store before Task 2 lands) and tests. Pure Go plus `golang.org/x/sys/unix`
flock. No cgo in this task: the `mac` kind runs against a fake `Keychain`.
Also:

- `internal/dbfile/dbfile.go` (new leaf package, pure Go, no cgo, imports only
  the standard library): the one header rule, used by `dbkey` (here), `db`
  (Task 3), `db shell` (Task 6) and Stage 3. `dbkey` cannot import
  `internal/db` (cgo SQLCipher), so the rule lives below both.
- `internal/dbkey/dbkeytest/fake.go` (new, exported, imported by `dbkey`'s
  external tests and by `cmd` tests in Tasks 5–7).
- `internal/dbkey/export_test.go` (package `dbkey`): the test seams
  (`SetLockWait`, `SetRand`, `SetNow` on a `*Store`), so the `dbkey` tests are
  package `dbkey_test` and use `dbkeytest` without an import cycle.

Interfaces (exact):

- `internal/dbfile`: `type State int`, with `Absent`, `Plaintext`, `Encrypted`,
  and `func Classify(path string) (State, error)`:
  - a missing or zero-byte file → `Absent`;
  - the first 16 bytes are `SQLite format 3\0` → `Plaintext`;
  - otherwise (a non-empty file, including one shorter than 16 bytes) →
    `Encrypted`;
  - an unreadable file → an error.
- `internal/dbkey/dbkeytest`: `type FakeKeychain struct` implementing
  `dbkey.Keychain` in memory, with `func NewFakeKeychain(group string) *FakeKeychain`,
  `func (f *FakeKeychain) FailNext(op string, err error)` (op is the method
  name; the error is returned once), `func (f *FakeKeychain) Fail(op string, err error)`
  (every call), `func (f *FakeKeychain) Calls() []string`,
  `func (f *FakeKeychain) Wipe()` (drops every SE key and item: a new Mac) and
  `func NoEntitlement() dbkey.Keychain` (a Keychain whose `AccessGroup`
  returns `ErrNoEntitlement` and whose other methods fail the test: the `dev`
  kind on any platform). Wrap/Unwrap are a reversible test transform keyed by
  the SE tag (no crypto), so a wrapped blob opens only with its own SE key.
  Task 7 adds a file-backed mode for its two-process test.

- `type Kind string`; `const KindMac Kind = "mac"`, `KindDev Kind = "dev"`.
- File names: `SidecarFile = "dbkey.json"`, `PendingFile = "dbkey.json.pending"`,
  `LockFile = "dbkey.lock"`, `DevKeyFile = "dbkey.dev"`,
  `RecoveryFile = "dbkey.recovery"` (written by Task 7; named here because the
  stale-sidecar path sets it aside). Other constants:
  `SidecarFormat = 1`, `KeyLen = 32`.
- Keychain names: `Service = "com.watchtower.dbkey"` (the wrapped item's
  service; account = key id) and `SETagPrefix = "com.watchtower.dbkey.se."`
  (application tag = prefix + key id).
- `type Sidecar struct { Format int "json:\"format\""; KeyID string "json:\"key_id\""; Kind Kind "json:\"kind\""; CreatedAt string "json:\"created_at\""; RestoredAt string "json:\"restored_at,omitempty\"" }`.
  `CreatedAt` and `RestoredAt` are RFC 3339 UTC; `RestoredAt` is set only by a
  recovery-phrase unlock (Task 7), and a present but malformed value is
  `ErrSidecarCorrupt`. `KeyID` is 32 lowercase hex characters, from 16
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
  - `ListWrapped(group string) ([]string, error)`: the accounts (key ids) of
    every `Service` item in the group, attributes only, never the data. Used
    only by `Status` (no prune in v1, spec §11).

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
    `KeyLen` check. With `kc == nil` (a platform with no Keychain, e.g. a `mac`
    workspace copied onto Linux) → `ErrNoEntitlement`, the spec §5.4 sentence
    (spec §5.6);
  - `dev`: read `dbkey.dev` (0600, `KeyLen` bytes; missing → `ErrKeyMissing`;
    wrong size → `ErrSidecarCorrupt`).

  A failed unwrap of a present blob (SE key gone, or a blob from another SE)
  is `ErrKeyMissing`. Only a success is cached; an error is not.
- `func (s *Store) ForNew(dir string) ([]byte, error)` (satisfies
  `db.KeySource`). With no Keychain platform (`kc == nil`) it returns
  `nil, nil` (plaintext) **first**, before taking the lock, so nothing at all
  is written in `dir` (spec §5.6). Otherwise it takes the lock, re-reads the
  sidecar and returns its key when the sidecar is there; else it recovers a
  pending file (below) or runs `Mint` + `Commit`.
- `func (s *Store) Mint(dir string) (*Pending, error)` and
  `func (p *Pending) Key() []byte`, `func (p *Pending) Sidecar() Sidecar`,
  `func (p *Pending) Commit() error` (rename pending → sidecar, fsync the
  directory). This is the Stage 3 seam. `Mint` takes and releases the lock
  itself. `ForNew` calls an unexported `mintLocked`.
- `func (s *Store) Status(dir string) Status`, with
  `type Status struct { Kind string; KeyID string; CreatedAt string; Keychain string; OtherKeys []OtherKey }`
  and `type OtherKey struct { KeyID string; SetAside bool }`.
  - `Kind`: `mac`, `dev` or `none`.
  - `Keychain`: `ok`, `locked`, `missing`, `no_entitlement`, `unsupported`,
    `corrupt` or `error`.
  - `OtherKeys` (spec §11, no prune in v1): every key id `ListWrapped` returns
    that is not this workspace's `dbkey.json` (or `dbkey.json.pending`) key id,
    sorted. `SetAside` is true when a `dbkey.json.unreadable-*` or
    `dbkey.json.stale-*` file in `dir` names it (Start fresh keeps that key on
    purpose: the set-aside files may come back). Other workspaces' keys
    (scratch ones included) show with `SetAside` false. Empty without an
    entitlement or when `ListWrapped` fails (the failure does not change
    `Keychain`).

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
  - it fails with `ErrKeyMissing` and no encrypted file
    (`dbfile.Classify` = `Encrypted`) is in `dir` → delete the leftovers
    (`DeleteSEKey`/`DeleteWrapped`, ignoring `ErrKeyMissing`), remove the
    pending file and mint fresh;
  - it fails with `ErrKeyMissing` and an encrypted file exists →
    `ErrKeyMissing` (never re-key while encrypted data exists);
  - any other error (`ErrLocked`, `ErrNoEntitlement`, `ErrKeychain`, …) is
    returned as is: nothing is deleted or minted (spec §5.2, no automatic
    re-key; §5.4, an unentitled build never touches a `mac` workspace).
- **Stale sidecar:** a sidecar whose key fails with `ErrKeyMissing` or
  `ErrSidecarCorrupt` while `dir` has no database file (`watchtower.db`,
  `agentlog.db`, or their `-wal`; any non-absent `dbfile.Classify` state
  counts) is renamed to `dbkey.json.stale-<UTC stamp>`, a `dbkey.recovery`
  beside it is renamed to `dbkey.recovery.stale-<same stamp>`, and a fresh key
  is minted. With any database file present → `ErrKeyMissing`. Any other
  error is returned as is and nothing is renamed.
- **The lock:** blocking flock on `dir/dbkey.lock` (created 0600), polled up to
  `lockWait`; past it → `ErrCreateBusy`. `Existing` takes no lock.
- **Buffers:** zeroed after use. The cache holds one copy per directory.

Tests (`dbkey_test.go`, `store_test.go`, package `dbkey_test`, on
`dbkeytest.FakeKeychain`, which records calls and can fail any op with any
error; every one of them runs on Linux too):

- `TestClassify` (`internal/dbfile`): absent, zero bytes, plaintext, a
  10-byte non-SQLite file, an encrypted file's first page (a fixed byte
  string in the test, no cgo), unreadable (0000).
- `TestFakeKeychain_WrapNeedsItsOwnSEKey` (`dbkeytest`): a blob wrapped under
  one tag does not unwrap under another, and not after `Wipe`.
- `TestReadSidecar_RoundTripAndRejects` (bad JSON, format 2, short key id,
  kind `x`, a malformed `restored_at`; a sidecar without `restored_at` and one
  with it both round-trip).
- `TestForNew_MacMintsOnceAndCaches`: items created, sidecar written, the
  pending file gone, and the second call makes no Keychain call.
- `TestForNew_DevWithoutEntitlement` (0600 modes checked).
- `TestForNew_NoKeychainPlaintext` (`nil, nil`, and `dir` is still empty:
  no `dbkey.lock`, sidecar, pending or key file).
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
  - `dev` pending with no key file;
  - `locked`: pending + `GetWrapped` failing `ErrLocked` → `ErrLocked`,
    nothing deleted, the pending file kept, no mint;
  - `no_entitlement`: a `mac` pending on a store built on
    `dbkeytest.NoEntitlement()` → `ErrNoEntitlement`, nothing deleted, no
    `dev` key minted.
- `TestForNew_StaleSidecarWithoutFiles` (set aside with its recovery file,
  re-minted),
  `TestForNew_StaleSidecarWithDatabaseRefuses` and
  `TestForNew_StaleSidecarOtherErrorsLeaveIt` (`ErrLocked`,
  `ErrNoEntitlement`, an `OSStatusError`: returned as is, nothing renamed).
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
- `TestStatus_OtherKeys`: the fake holds items for this sidecar's key, a key
  named by a `dbkey.json.unreadable-<stamp>` in `dir`, and a key no file names
  → `OtherKeys` = the last two, sorted, `SetAside` true only for the second; no
  `GetWrapped` or `Unwrap` call is made for them; `ListWrapped` failing leaves
  `OtherKeys` empty and `Keychain` `ok`.
- `TestExisting_MacSidecarWithoutKeychain`: `NewStore(nil)` on a `mac` sidecar
  → `ErrNoEntitlement`.

Commands: `go test ./internal/dbfile ./internal/dbkey/...`, `make lint-diff`.
Contracts: `internal/dbfile` (Tasks 3, 6, Stage 3) and `dbkeytest` (Tasks 5,
7). `db.KeySource` (Task 3) is satisfied by method set: name and signature are
fixed here and in Task 3.

## Task 2: `internal/dbkey` — the darwin Keychain and Secure Enclave backend

Depends on: Task 1.

Files:

- `internal/dbkey/keychain_darwin.go` (cgo, `-framework Security -framework CoreFoundation`);
- `internal/dbkey/attrs.go`: pure Go, no build tag, so Linux CI tests it too;
- `internal/dbkey/testdata/ecies_fixture.json`.

Interfaces:

- `func SystemKeychain() Keychain`: the darwin implementation.
- `type attr struct { Key string; Value any }`, with `Key` a Security constant's
  name, such as `"kSecAttrAccessGroup"`. Pure builders:
  - `seKeyCreateAttrs(group, tag string) []attr`;
  - `seKeyQueryAttrs(group, tag string) []attr`;
  - `wrappedAddAttrs(group, account string) []attr` (the value is added in C);
  - `wrappedQueryAttrs(group, account string) []attr`;
  - `wrappedListAttrs(group string) []attr` (`kSecMatchLimitAll`,
    `kSecReturnAttributes`, never `kSecReturnData`).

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
- **`ListWrapped`:** `SecItemCopyMatching` with `wrappedListAttrs`, reading only
  `kSecAttrAccount` from each returned dictionary; `errSecItemNotFound` → an
  empty list.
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
  or a keychain reference, and `wrappedListAttrs` never asks for data. This is the "no file-keychain fallback" assertion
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
  `{service, se_tag_prefix, private_key_x963_hex, wrapped_hex, db_key_hex, sidecar}`
  (`service` and `se_tag_prefix` are the item names, spec §10's "fixture test
  on item names"). The test functions
  run the same wrap/unwrap C helpers the backend uses, with the key reference
  injected.
- `TestWrapBlobShape`: the blob length equals 65 (ephemeral point) + 32 + 16 (GCM tag).
- `TestECIESFixture_ItemNames` (pure, all platforms): the fixture's `service`
  equals `Service` and `se_tag_prefix` equals `SETagPrefix`.

Commands: `go test ./internal/dbkey` (macOS); `GOOS=linux go vet ./internal/dbkey`
(cross-vet; the Go Build (Linux) CI job builds it for real); `make lint-diff`.
Contracts: the fixture is the Go↔Swift contract (Task 11 reads it).

## Task 3: `internal/db` — keyed openers

Depends on: Task 1 (`internal/dbfile`, and the real `dbkey.Store` for the
off-darwin test). `db` defines the `KeySource` interface, and `dbkey`
satisfies it by method set; `db` imports only `internal/dbfile`, never
`internal/dbkey` (its tests may).

Files: `internal/db/keying.go` (new), `internal/db/export.go` (new, the Stage 3
seam), `internal/db/db.go`, `internal/db/schema_upgrade.go`,
`internal/agentlogdb/db.go`, `internal/db/keying_offdarwin_test.go` (new,
`//go:build !darwin`, package `db_test`), `.github/workflows/ci.yml` (the
`go-linux-arm64` job's test step), tests.

Interfaces (exact):

- The header rule is `dbfile.Classify` (Task 1); `db` has no copy of it.
- `type KeySource interface { Existing(dir string) ([]byte, error); ForNew(dir string) ([]byte, error) }`
  and `func SetKeySource(ks KeySource) (previous KeySource)` (process-wide, set
  by `cmd`; `nil` = Stage 1 behaviour; the returned previous source lets a test
  helper restore it).
- `var ErrWrongKey = errors.New(...)`: a key was found, and the engine says
  `file is not a database` (`SQLITE_NOTADB`) on the first read.
- `var ErrNoKeySource = errors.New(...)`: an encrypted file met with no key
  source installed. It wraps no other sentinel (Decision 9).
- `type SidecarOption func(*sidecarOpts)` and `func Keyed() SidecarOption`.
  `OpenSidecar(path string, migrations fs.FS, opts ...SidecarOption)`. Only
  `agentlogdb.Open` passes `db.Keyed()`. `internal/hub/state` stays unkeyed
  (spec §11).
- `func VerifyKey(path string, key []byte) error`: opens `path` read-only with
  `key` on a private connection, reads `sqlite_master`, closes. `SQLITE_NOTADB`
  → `ErrWrongKey`. Task 7's unlock uses it before writing anything.
- **The Stage 3 seam** (spec §6.2 steps 2–3; Task 16 uses it now, Stage 3 later):
  - `func ExportEncrypted(ctx context.Context, src *sql.Conn, dstPath string, key []byte) error`:
    `ATTACH ? AS dst KEY ?` (both bound, the key as a raw `x'…'` blob, never
    formatted into SQL), `SELECT sqlcipher_export('dst')`, `user_version`
    copied, `DETACH`;
  - `func VerifyCopy(ctx context.Context, src, dst *sql.Conn) error`:
    `cipher_integrity_check`, `quick_check`, the same goose max version, the
    same `sqlite_master` count, and the same `count(*)` on `messages`,
    `chat_messages`, `workbench_targets` and `memory_nodes` (whichever exist).
- `func (db *DB) Keyed() bool`: whether the handle opened with a key. Used by
  Task 4 and `db key status`.

Behaviour:

- **One resolver, `keyFor(dbPath string, create bool) (func() ([]byte, error), error)`.**
  - `:memory:` → none.
  - `dbfile.Classify`:
    - plaintext → none;
    - encrypted → `Existing(dir)` as the connector's `Key`. No `KeySource` →
      `db.ErrNoKeySource` ("this build cannot open encrypted databases"), its
      own sentinel: it does not wrap `ErrKeyMissing`, so no caller offers
      Start fresh for it (Decision 9).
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
  classification, so seeded test databases stay plaintext. A test that needs
  a new keyed file calls `LeaveTestFileUnseeded(path)` first (Global
  Constraints, "`cmd` tests and keys").

Tests (`internal/db/keying_test.go`, with a fake `KeySource` that counts calls):

- `TestClassify_EncryptedSQLCipherFile` (`internal/db`, cgo): a real file
  encrypted with the fixed test key classifies `dbfile.Encrypted`.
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
- `TestOpenExisting_EncryptedWithoutSourceIsErrNoKeySource`: with no key source
  installed, `Open`, `OpenExisting`, `OpenExistingRW`, `OpenExistingContext`
  and `OpenSidecar(…, Keyed())` on an encrypted file return an error with
  `errors.Is(err, ErrNoKeySource)`, and `errors.Unwrap` of the sentinel chain
  reaches no other sentinel (it is not a key-missing state); the file is
  untouched.
- `TestOpenSidecar_KeyedBesidePlaintextMainStaysPlaintext`,
  `TestOpenSidecar_KeyedBesideEncryptedMainIsKeyed`,
  `TestOpenSidecar_UnkeyedNeverAsksSource` (the hub's case).
- `TestCompact_EncryptedFile`: `db.Compact` on an encrypted file keeps rowids
  (the `TestCompact_PreservesRowids` shape) and stays encrypted.
- `TestRunSchemaUpgrade_EncryptedFile`.
- `TestVerifyKey_RightWrongPlaintext` (right key → nil; another key →
  `ErrWrongKey`; a plaintext file with a key → `ErrWrongKey`; nothing is
  written to the file, compared by mtime and size).
- `TestExportEncrypted_RoundTrip` (plaintext and keyed source → keyed copy with
  the same rows and `user_version`), `TestExportEncrypted_BoundParametersOnly`
  (a key containing `'` bytes works), `TestVerifyCopy_DetectsMissingTable`,
  `TestVerifyCopy_DetectsCountMismatch`.
- `TestOpen_PathWithQuestionMarkOpensThatFile` stays unchanged and green.
- `TestOpen_NewWorkspacePlaintextNilKeyFromSource` (all platforms): a source
  whose `ForNew` returns `nil, nil` → `watchtower.db` and `agentlog.db` start
  with `SQLite format 3`, `Existing` is never called, and nothing but the two
  database files (and their `-wal`/`-shm`) is written in the directory.
- `TestOpen_NewWorkspacePlaintextOffDarwin` (`keying_offdarwin_test.go`,
  `!darwin`; Decision 5, O1, spec §5.6): with
  `db.SetKeySource(dbkey.NewStore(dbkey.SystemKeychain()))`, `db.Open` of a new
  workspace and `agentlogdb.Open` beside it make two files that start with
  `SQLite format 3`, and no `dbkey.json`, `dbkey.json.pending`, `dbkey.dev` or
  `dbkey.lock` appears; then an encrypted `watchtower.db` (made with the fixed
  test key) with a copied `mac` sidecar fails `OpenExisting` with
  `errors.Is(err, dbkey.ErrNoEntitlement)`.

  Where it runs: CI's **Go (linux/arm64)** job (`go-linux-arm64`, always
  `ubuntu-24.04-arm`) is the one job guaranteed to run it. This task adds a
  step to that job:
  `go test ./internal/dbfile ./internal/db ./internal/dbkey/... -run 'OffDarwin|TestClassify|TestAttrs_|TestECIESFixture_ItemNames|TestReadSidecar|TestForNew_NoKeychain|TestExisting_MacSidecarWithoutKeychain'`.
  The Go Test shards run it too whenever they fall back to `ubuntu-24.04`,
  and the race pass always does, but neither is guaranteed to be on Linux for
  a given PR. **Go Build (Linux)** only builds and vets. The cgo SQLCipher
  build cannot cross-compile, so it does not run on the dev Mac either.
  Locally the task runs `GOOS=linux go vet ./internal/dbfile ./internal/dbkey/...`
  and the all-platform twin above; the gate names the Linux job as CI-only
  (Task 19).

Commands: `go test ./internal/db/... ./internal/agentlogdb ./internal/hub/state`,
`GOOS=linux go vet ./internal/dbfile ./internal/dbkey/...`, `make lint-diff`.
Contracts: `db.KeySource` (Task 1 implements it); the `OpenSidecar` signature
(callers in `agentlogdb` and `hub/state`); `db.VerifyKey` (Task 7);
`db.ExportEncrypted`/`db.VerifyCopy` (Task 16, Stage 3).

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
  `SetBusyTimeout`. `func (db *DB) CacheBudget() CacheBudget` reads it back
  (for the daemon test).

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
- `TestSyncDaemon_SetsDaemonCacheBudget` (`cmd`, through the harness the
  existing `TestSyncDaemon_*` tests use): after `runSyncDaemon`'s setup the
  handle's `CacheBudget()` is `db.CacheDaemon` (spec §5.5's daemon row).

Commands: `go test ./internal/db/...`, `go test ./cmd -run 'TestSyncDaemon'`,
`make lint-diff`.
Contracts: none outside `db`. Task 5 also edits `cmd/sync.go` and starts after
this task is merged.

## Task 5: `cmd` wiring — key source, errors per caller, `db key status`, `db start-fresh`

Depends on: Task 1, Task 2, Task 3, Task 4 (both edit `cmd/sync.go`; this task
starts after Task 4 is merged).

Files: `cmd/root.go`, `cmd/dbkey_errors.go` (new), `cmd/db_key.go` (new),
`cmd/db_start_fresh.go` (new), `cmd/sync.go`, `cmd/workspace.go` (check only),
`cmd/keystore_test_helpers_test.go` (new: `withTestKeyStore`),
`cmd/testdata/key_error_sentences.json` (new), tests.

Behaviour:

- **Wiring.** `cmd` installs the key source in `cobra.OnInitialize`, next to
  `wireAIConsent` (`cmd/root.go`'s `init`), through one function
  `wireKeySource()` that calls `db.SetKeySource(keyStore())`, where
  `var keyStore = func() *dbkey.Store` returns one process-wide
  `dbkey.NewStore(dbkey.SystemKeychain())`. `OnInitialize` runs for every
  command, including the ones whose own `PersistentPreRunE` replaces the
  root's (`db compact`, `diagnostics`, `ai*`, `code`, `guide`, `policy`,
  `extract-pdf`, `mcp`, `session-host`, …), and before `lookupRunTrigger`'s
  first open. `db key status` reads `keyStore().Status`. `internal/*` tests
  never install it, so they stay plaintext.
- **Test seam.** `withTestKeyStore(t *testing.T, s *dbkey.Store)` replaces
  `keyStore`, calls `db.SetKeySource(s)` and restores both in `t.Cleanup`
  (also on failure). `withTestKeyStore(t, nil)` means "no key source". Tests
  using it never call `t.Parallel()`. A `dev` store is
  `dbkey.NewStore(dbkeytest.NoEntitlement())`; a `mac` store is
  `dbkey.NewStore(dbkeytest.NewFakeKeychain("test.group"))`. No `cmd` test
  depends on the real Keychain, so every one passes on Linux.
- **Messages.** `cmd/dbkey_errors.go` holds `func explainKeyError(err error) (msg string, ok bool)`,
  one sentence per error, used by every command that opens the database. The
  sentences are also written, keyed by the sentinel's name, to
  `cmd/testdata/key_error_sentences.json`
  (`{"ErrLocked":"…","ErrKeyMissing":"…",…}`, `<n>` standing for the
  status), which a Go test pins and Task 13's Swift test reads:
  - `ErrLocked`: "Watchtower's database key is not available until you log in once after a restart."
  - `ErrKeyMissing`, `ErrWrongKey`: "Watchtower can't unlock its database on this Mac. Enter your recovery phrase or start fresh in Watchtower (watchtower db key recovery unlock / db start-fresh)."
  - `ErrNoEntitlement`: "This database is locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own workspace." (spec §5.4)
  - `ErrKeychain`: "Watchtower couldn't read its database key. (OSStatus <n>)" (§8.1's title, plus the status).
  - `ErrSidecarCorrupt`: "Watchtower couldn't read its database key. Its key file (dbkey.json) is damaged."
  - `ErrCreateBusy`: "Another Watchtower process is changing the database key. Try again in a moment."
  - `db.ErrNoKeySource` (key `ErrNoKeySource`): "This Watchtower build can't open encrypted databases. Use the installed app's watchtower command." (Decision 9).

  The commands exit 1. The root's error printer wraps through it.
- **Daemon** (`cmd/sync.go`, daemon branch, before `runSyncDaemon`): on
  `ErrLocked` the open is retried every 30 s (`daemonKeyRetry`, an injectable
  seam), with one log line, until the context ends. Any other key error,
  `db.ErrNoKeySource` included, exits 1 with the sentence in `daemon.log` and
  is never retried.
- **Hooks:** no code change. Every hook already fails open on an open error.
  `TestHooks_KeyUnavailableFailOpen` pins it: for each hook command line in
  `internal/devpack`'s hook specs (ask guard Stop/PreToolUse, session-state,
  brief, the watchman guard, permission wait), on a workspace whose fake key
  source returns `ErrLocked`, then `ErrKeyMissing`, then `ErrNoEntitlement`, and
  then with **no** key source installed on an encrypted file
  (`db.ErrNoKeySource`), the command exits as its contract says for an
  unopenable database. The exit code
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

  Other Keychain lines, one per `Status.Keychain` value: `locked` "locked
  until you log in after a restart", `missing` "key missing — this Mac cannot
  unlock the database", `no_entitlement` "not available in this build",
  `unsupported` "not available on this platform", `corrupt` "damaged key file
  (dbkey.json)", `error` "error (OSStatus N)".

  **Other keys** (spec §11, no prune in v1), one more line when
  `Status.OtherKeys` is not empty: "Other Watchtower keys in this Mac's
  Keychain: 3 (1 from a database set aside here). Watchtower doesn't delete
  them." No line when there are none. There is no delete or prune verb.

  `--json`: `{"kind":"mac|dev|none","key_id":"","created_at":"","files":{"watchtower.db":"encrypted|plaintext|absent","agentlog.db":"…"},"keychain":"ok|locked|missing|no_entitlement|unsupported|corrupt|error","other_keys":[{"key_id":"…","set_aside":true}]}`
  (`other_keys` always present, `[]` when none; the key ids are full here,
  they are names, not secrets).
  It shows the key id (first 4 hex characters only, in text) and never key
  bytes.
- **`watchtower db start-fresh [--json]`** (`cmd/db_start_fresh.go`):
  - Refused under an agent (`refuseUnderAgent("start fresh")`).
  - Refused unless the workspace database fails with `ErrKeyMissing` or
    `ErrWrongKey`, so a good, locked or wrong-build database is never set
    aside. Refused while the daemon pid is alive.
  - Renames `watchtower.db`, its `-wal`/`-shm`, `agentlog.db*`, `dbkey.json`,
    and `dbkey.recovery` and `dbkey.dev` (when present) to
    `<name>.unreadable-<UTC stamp>` in the same directory, so the set-aside
    database keeps the recovery file or `dev` key file that opens it. Never
    deletes.
  - Final JSON line: `{"ok":true,"set_aside":["…"]}`, with names only, no
    paths. A refusal exits 1, and with `--json` its final line is Task 7's
    shape `{"ok":false,"error":"<code>","message":"<sentence>"}`:
    - `not_needed`: the database opens (or is plaintext): "This database opens on this Mac. Start fresh is only for a database this Mac can't unlock.";
    - `locked`, `no_entitlement`, `keychain`, `no_key_source`: the open failed
      with that error; the Task 5 sentence;
    - `daemon_running`: "Watchtower's background sync is running. Stop it (watchtower sync stop) and try again.";
    - `refused_under_agent`: the `refuseUnderAgent` sentence.
- **`workspace init` and `db migrate`** create the key through `db.Open` (Task 3).
  BACKUP-01's three entry points are untouched. Verified by re-running the
  guards.

Tests (every one builds its workspace per Global Constraints "`cmd` tests and
keys": unseeded or explicitly encrypted files, a store through
`withTestKeyStore`):

- `TestRoot_InstallsKeySource` (the source is installed for a root command
  and for a command with its own no-op `PersistentPreRunE`),
  `TestExplainKeyError_EachSentinel` (with `db.ErrNoKeySource`: its own
  sentence, and not the key-missing one; every sentence equals its entry in
  `cmd/testdata/key_error_sentences.json`).
- `TestDBCompact_OpensEncryptedDevWorkspace` and
  `TestDiagnostics_OpensEncryptedDevWorkspace`: both commands (which replace
  the root's `PersistentPreRunE`) open an encrypted `dev` workspace through
  the key source installed by `OnInitialize`.
- `TestSyncDaemon_LockedRetriesThenRuns` (fake source: locked twice, then OK;
  injected retry interval; one log line), `TestSyncDaemon_KeyMissingExits1`,
  `TestSyncDaemon_NoKeySourceExits1` (no retry).
- `TestMCP_KeyErrorsExit1`: `watchtower mcp` on a workspace whose source returns
  `ErrLocked`, `ErrKeyMissing`, and with no source on an encrypted file
  (`db.ErrNoKeySource`) exits 1 with the matching sentence on stderr and
  nothing on stdout (the MCP stream stays clean).
- `TestStartFresh_RefusesNoKeySource`: an encrypted workspace with no source
  installed is never set aside.
- `TestHooks_KeyUnavailableFailOpen` (above).
- `TestDBKeyStatus_TextAndJSON`, one case per state, with golden lines.
- `TestDBKeyStatus_NoKeyBytesInOutput`: the dev key's hex and base64 never appear.
- `TestDBKeyStatus_OtherKeys`: a `mac` store on a `dbkeytest.FakeKeychain`
  holding two other keys (one named by a `dbkey.json.unreadable-<stamp>`) →
  the text line with "2 (1 from a database set aside here)" and the JSON
  `other_keys` array; none → no line and `"other_keys":[]`.
- `TestStartFresh_SetsAsideOnKeyMissing`, `TestStartFresh_RefusesHealthyLockedOrWrongBuild`
  (codes `not_needed`, `locked`, `no_entitlement`),
  `TestStartFresh_RefusedUnderAgent`, `TestStartFresh_RefusedWhileDaemonRuns`
  (`daemon_running`), `TestStartFresh_NeverDeletes`,
  `TestStartFresh_SetsAsideRecoveryFile`, `TestStartFresh_SetsAsideDevKeyFile`,
  `TestStartFresh_JSONErrorLine` (every refusal's `--json` line decodes with
  `ok:false`, its code and its sentence).
- `TestWorkspaceInit_NewWorkspaceEncryptedDev`: with the `dev` store
  (`dbkeytest.NoEntitlement()`) and unseeded files, the new file is
  `dev`-keyed, with sidecar kind `dev` and `dbkey.dev` 0600. Runs on Linux too.
- `TestDBMigrate_NoWorkspaceCreatesNothing`: no key and no file on a fresh
  config.
- BACKUP-01 guards and DIAG-01's `TestDIAG01_NoNamesOrText` re-run unchanged.
  Add `TestDiagnostics_KeyErrorIsAnOpenFailure`: a key error reads as the
  existing partial or unreadable state, and no path or sentence leaks.

Commands: `go test ./cmd -run 'TestRoot_|TestExplainKeyError|TestSyncDaemon_|TestHooks_KeyUnavailable|TestMCP_KeyErrors|TestDBKeyStatus|TestStartFresh|TestWorkspaceInit|TestDBMigrate|TestBackup01|TestDIAG01|TestDiagnostics_|TestDBCompact_'`
(targeted: `go test ./cmd` is heavy), `go test ./internal/dbkey/... ./internal/db`, `make lint-diff`.
Contracts: the `db key status --json` keys (`other_keys` included; Task 7 adds
`recovery`, `recovery_created_at` and `restored_at`), the `db start-fresh --json`
lines (success and error), `cmd/testdata/key_error_sentences.json` (Task 13's
Swift test reads it), and `withTestKeyStore` (Tasks 6, 7).

## Task 6: `watchtower db shell`

Depends on: Task 1, Task 3, Task 5 (`dev` keys, the key wiring and
`withTestKeyStore`, the sentences).

Files: `internal/dbshell/{split.go,dot.go,format.go}` (pure), `cmd/db_shell.go`.

Interface:
`watchtower db shell [--write] [--file PATH] [-c SQL] [--json|--tsv]`. With no
`-c`, it reads statements from stdin: interactively on a TTY (prompt `wt> `,
continuation `...> `), or as a script when stdin is a pipe or file.

Behaviour:

- **Opening:**
  - the workspace database: `db.OpenExisting` (`query_only`), or `OpenExistingRW`
    with `--write`;
  - `--file PATH`: `dbfile.Classify`:
    - plaintext → open it;
    - encrypted with a `dbkey.json` beside it → open with that sidecar's key;
    - encrypted with no sidecar → refused: "this file is encrypted and has no
      dbkey.json beside it". A copy from another Mac opens only after
      `db key recovery unlock` in its workspace.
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
  - `TestDBShell_CommandJSON` (`-c` on an encrypted `dev` workspace: the
    `dev` store through `withTestKeyStore`, files left unseeded);
  - `TestDBShell_ReadOnlyRefusesWrite` (a write without `--write` fails with
    `attempt to write a readonly database`);
  - `TestDBShell_WriteRefusedUnderAgent`, `TestDBShell_WriteAllowedPlainTerminal`;
  - `TestDBShell_FileWithSidecar`, `TestDBShell_FilePlaintext`;
  - `TestDBShell_FileEncryptedWithoutSidecarRefused`;
  - `TestDBShell_ScriptFromStdinExitCode`.

Commands: `go test ./internal/dbshell`, `go test ./cmd -run TestDBShell`,
`make lint-diff`.
Contracts: none.

## Task 7: the recovery file — `internal/dbkey` and `db key recovery`

Depends on: Task 1, Task 3, Task 5.

Files: `internal/dbkey/{recovery.go,phrase.go,recovery_test.go,phrase_test.go}`,
`internal/dbkey/dbkeytest/fake.go` (the file-backed mode),
`internal/dbkey/testdata/recovery_fixture.json`, `cmd/db_key_recovery.go`,
`cmd/db_key.go` (the status lines), `cmd/testdata/recovery_answers/*.json`
(golden JSON lines Task 14 decodes), tests.

Interfaces (exact):

- Constants: `RecoveryFormat = 1`, `RecoveryKDF = "pbkdf2-sha256"`,
  `RecoveryIterations = 600_000`, `RecoveryMinIterations = 600_000`,
  `RecoveryMaxIterations = 5_000_000`, `RecoveryAEAD = "aes-256-gcm"`,
  `RecoverySaltLen = 32`, `RecoveryNonceLen = 12`, `RecoveryAADPrefix = "watchtower-dbkey-recovery"`.
- `func NewPhrase(r io.Reader) ([]byte, error)`: 24 RFC 4648 base32 characters
  (15 random bytes), formatted as six groups of four joined by `-`.
- `func NormalizePhrase(in []byte) ([]byte, error)`: drops spaces, tabs and
  `-`, uppercases, and must leave exactly 24 characters of `A–Z2–7`;
  otherwise `ErrNotAPhrase`. It never echoes the input in the error.
- `type RecoveryHeader struct { Format int; KeyID string; KDF string; Iterations int; Salt []byte; AEAD string; Nonce []byte; CreatedAt string }`
  and the on-disk JSON of spec §5.8 (`salt`, `nonce`, `ciphertext` standard
  base64). `func ReadRecovery(dir string) (RecoveryHeader, error)`: a missing
  file → `ErrRecoveryMissing`; bad JSON, `format` ≠ 1, an unknown `kdf` or
  `aead`, iterations outside the bounds, wrong salt, nonce or ciphertext
  lengths (32, 12, 48), a bad `key_id` or `created_at` → `ErrRecoveryCorrupt`.
  It never decrypts.
- `func recoveryAAD(h RecoveryHeader) []byte`: the prefix, `format`, `key_id`,
  `kdf`, `iterations`, base64 `salt`, `aead`, `created_at`, joined by `\n`.
- New errors: `ErrNotAPhrase`, `ErrRecoveryPhrase` (the AEAD open failed),
  `ErrRecoveryMissing`, `ErrRecoveryCorrupt`, `ErrRecoveryOtherKey`,
  `ErrRecoveryNotNeeded`.
- `func (s *Store) CreateRecovery(dir string) (RecoveryCreated, error)`, with
  `type RecoveryCreated struct { Phrase []byte; CreatedAt string; Replaced bool }`.
  Needs `Existing(dir)` to succeed on a `mac` sidecar (`dev` or no sidecar on a
  plaintext file → `ErrRecoveryNotNeeded`; key errors as is). Under the lock:
  new phrase, new salt and nonce, seal, write `dbkey.recovery.tmp` (0600),
  fsync, rename over `dbkey.recovery`, fsync the directory.
- `func (s *Store) ForgetRecovery(dir string) (removed bool, err error)`: under
  the lock, remove the file and fsync the directory; absent → `false, nil`.
- `func (s *Store) Unlock(dir string, phrase []byte, verify func(key []byte) error) (UnlockResult, error)`,
  with `type UnlockResult struct { AlreadyUnlocked bool; SidecarWritten bool }`.
  `cmd` passes `func(k []byte) error { return db.VerifyKey(<dir>/watchtower.db, k) }`.
- `func (s *Store) UnlockPrecheck(dir string) (UnlockResult, error)`: steps
  1–5 below, read-only and without the lock, so the CLI learns about a
  missing, damaged or foreign recovery file (and "not needed", "already
  unlocked") **before** it asks for the phrase (spec §5.8: "`key_id` …
  checked before the phrase is asked for"). `Unlock` runs every step again
  under the lock.
- `Status` gains `Recovery string` (`ready`, `absent`, `corrupt`,
  `other_key`: the same words as the fixture's `want` and Swift's
  `RecoveryFileState`), `RecoveryCreatedAt string` and `RestoredAt string`
  (copied from the sidecar), from `ReadRecovery` plus the `key_id` check.
  Never the phrase or the ciphertext.

Unlock behaviour (spec §5.8), under the `dbkey.lock` flock (`lockWait`, then
`ErrCreateBusy`):

1. A sidecar of kind `dev`, or a plaintext `watchtower.db` →
   `ErrRecoveryNotNeeded` (files only, so an unsigned CLI on a `dev`
   workspace hears "not needed", not "locked to the signed app").
2. `AccessGroup()` fails → `ErrNoEntitlement`, with no other Keychain call.
3. `Existing(dir)` succeeds → `{AlreadyUnlocked: true}`; nothing is read or
   written.
4. `ReadRecovery` (→ `ErrRecoveryMissing`, `ErrRecoveryCorrupt`).
5. The sidecar exists and its `key_id` differs → `ErrRecoveryOtherKey`. No
   sidecar → the recovery file's `key_id` is used, and step 8 must pass.
6. `NormalizePhrase` (→ `ErrNotAPhrase`).
7. PBKDF2, AES-GCM open with the AAD. Failure → `ErrRecoveryPhrase`.
8. `verify(key)` fails → `ErrRecoveryOtherKey` ("the recovery file does not
   open this database"). Nothing has been written yet.
9. `DeleteSEKey`/`DeleteWrapped` for this `key_id`, ignoring `ErrKeyMissing`
   (a crashed earlier attempt), then `CreateSEKey`, `Wrap`, `AddWrapped`. An
   error here deletes what this attempt made and returns the error
   (`ErrLocked` stays `ErrLocked`).
10. Write the sidecar (`format`, `key_id`, `kind: mac`, the old `created_at` or
    now when it was missing, `restored_at` = now) by temp file + rename +
    fsync. Clear the cache and re-read through `Existing` as the last check.
11. `dbkey.recovery` is left in place. Buffers (phrase, derived key, DB key)
    are zeroed.

Crash states, each recognisable and repaired by re-running unlock: nothing
made; an SE key only (step 9 deletes it); both items but the old sidecar (step
3 sees the key load: already unlocked, the cosmetic `restored_at` is not
written); a `dbkey.json.tmp` left over (removed on the next write).

CLI (`cmd/db_key_recovery.go`), under `watchtower db key recovery`:

- `create [--json]`. Text: the phrase on its own line, then "Anyone with this
  phrase and a copy of your Watchtower folder can read your data. On the new
  Mac, after Migration Assistant, open Watchtower and enter this phrase." and,
  when replaced, "Your previous recovery phrase no longer works with this
  file." `--json` final line:
  `{"ok":true,"phrase":"ABCD-…","created_at":"…","replaced":false}`.
- `forget [--json]`: `{"ok":true,"removed":true}`.
- `unlock [--phrase-stdin] [--json]`: first `UnlockPrecheck`; an error exits
  with its code and the phrase is never read, and `AlreadyUnlocked` answers
  at once. Only then the phrase: from one stdin line with `--phrase-stdin`,
  else from the TTY with no echo (`golang.org/x/term`), else refused ("enter
  the phrase on a terminal, or pass --phrase-stdin"). There is no flag that
  takes the phrase. `{"ok":true,"already_unlocked":false}`. The
  text ends with "Unlocked. Your accounts keep working; pair your iPhone again.
  Your recovery phrase still works with copies of this folder: once you've
  moved, make a new one or forget it."
- Errors (all three verbs) exit 1 with one sentence; with `--json` the final
  line is `{"ok":false,"error":"<code>","message":"<sentence>"}`. Codes and
  sentences:
  - `not_a_phrase`: "A recovery phrase is 24 letters and digits 2–7, in six groups of four."
  - `wrong_phrase`: "That phrase doesn't open this recovery file. Check it and try again."
  - `recovery_missing`: "This folder has no recovery file. Make one on your old Mac (Settings → System → Database → Prepare to move to a new Mac…) and move again, or start fresh."
  - `recovery_corrupt`: "The recovery file is damaged and can't be used."
  - `other_key`: "The recovery file belongs to a different Watchtower database."
  - `not_needed`: "This database doesn't need a recovery phrase: it uses a development key that moves with the folder." / "…: it isn't encrypted, so Migration Assistant carries it as it is."
  - `key_missing`, `locked`, `no_entitlement`, `keychain`, `no_key_source`:
    Task 5's sentences;
  - `busy`: "Another Watchtower process is changing the database key. Try again in a moment."
  - `refused_under_agent`: the existing `refuseUnderAgent` sentence.
- All three verbs are refused under the agent markers (O4). The phrase never
  reaches a logger: the commands write only to stdout, and the error path
  carries codes, not input.
- `db key status` gains one line: "Recovery phrase: set up 2026-12-14" / "not
  set up" / "damaged" / "belongs to another database", plus "restored on this
  Mac 2026-12-15 from a recovery phrase" when `restored_at` is set. `--json`
  gains `"recovery"`, `"recovery_created_at"` and `"restored_at"`.

Tests (`internal/dbkey`, package `dbkey_test`, on `dbkeytest.FakeKeychain`
from Task 1, which gains a file-backed mode for the two-process test:
`func NewFileFakeKeychain(path, group string) *FakeKeychain`, its state in one
JSON file guarded by the caller's lock):

- `TestPhrase_FormatAndNormalize`: format and length, the reader used,
  lowercase and spaces accepted, `0`, `1`, `8`, `9`, 23 and 25 characters →
  `ErrNotAPhrase`, the error text never contains the input.
- `TestRecoveryFixture` (`-update` regenerates from random bytes):
  `{phrase, db_key_hex, sidecar, file, cases:[{name, file, sidecar_key_id, want}]}`.
  Go opens `file` with `phrase` to `db_key_hex`; every case gives its `want`
  (`ready`, `corrupt`, `other_key`). Task 14 reads the same file.
- `TestReadRecovery_Rejects`, table: bad JSON, format 2, kdf `scrypt`, aead
  `chacha`, iterations 599 999 and 5 000 001, salt 31 bytes, nonce 16 bytes,
  ciphertext 47 bytes, key id `xyz`, a bad `created_at` → `ErrRecoveryCorrupt`.
- `TestRecovery_HeaderIsBound`: changing `salt`, `iterations` (within bounds),
  `created_at`, `nonce` or one ciphertext byte → `ErrRecoveryPhrase`;
  changing `key_id` → `ErrRecoveryOtherKey` before any derivation.
- `TestCreateRecovery_RequiresMacKey`: `dev` and plaintext →
  `ErrRecoveryNotNeeded`; key missing → `ErrKeyMissing`; no file written.
- `TestCreateRecovery_ReplaceRetiresOldPhrase`: a second create returns
  `Replaced`, a new salt, and the first phrase now fails with
  `ErrRecoveryPhrase`.
- `TestCreateRecovery_NoSecretOnDisk`: the file's bytes contain neither the DB
  key (hex, base64, raw) nor the phrase; mode 0600.
- `TestCreateRecovery_CrashBeforeRenameKeepsOld` (a seam fails the rename: the
  old file is byte-for-byte unchanged, the temp file is gone).
- `TestForgetRecovery_PresentAndAbsent`.
- `TestUnlock_Success`: from a Keychain with no items, one `CreateSEKey` and one
  `AddWrapped` under the sidecar's `key_id`; the sidecar has `restored_at`;
  `dbkey.recovery` is still there; `Existing` returns the original key;
  `verify` was called once with it.
- `TestUnlock_WrongPhrase`, `TestUnlock_NotAPhrase`, `TestUnlock_NoRecoveryFile`,
  `TestUnlock_CorruptFile`, `TestUnlock_OtherKeyID`, `TestUnlock_VerifyFails`:
  each returns its error, and the fake records no Keychain write and the files
  are unchanged.
- `TestUnlock_FileCheckedBeforePhrase`: a missing, corrupt or other-key
  recovery file with a malformed phrase returns the file's error, not
  `ErrNotAPhrase`.
- `TestUnlockPrecheck_StepsOneToFive`: each of steps 1–5's outcomes, no lock
  file is created, no Keychain call beyond `AccessGroup` and `Existing`'s
  reads.
- `TestUnlock_AlreadyUnlocked` (no write, the recovery file not even read).
- `TestUnlock_NotNeededForDevAndPlaintext` (also on a store built on
  `dbkeytest.NoEntitlement()`: still `ErrRecoveryNotNeeded`, not
  `ErrNoEntitlement`).
- `TestUnlock_NoEntitlementMakesNoCall`.
- `TestUnlock_SidecarMissing`: the sidecar is written from the recovery file's
  `key_id` only after `verify` passes; with `verify` failing, nothing is written.
- `TestUnlock_CrashStates`, one sub-test each: an SE key left over (deleted,
  then recreated); both items left over (already unlocked); `CreateSEKey`
  failing `ErrLocked` (returns `ErrLocked`, nothing left behind); `AddWrapped`
  failing (the SE key just made is deleted).
- `TestUnlock_TwoRacersOneInstall`: two `Store`s on one dir, one
  `CreateSEKey` in total, the other result `AlreadyUnlocked`.
- `TestUnlock_TwoProcesses`: re-exec through `TestMain` helper mode with the
  file-backed fake; one install; process group reaped in `t.Cleanup`.
- `TestUnlock_LockBusy` → `ErrCreateBusy`.
- `TestUnlock_ZeroesBuffers` (the phrase slice passed in is zeroed on return,
  on success and on error).
- `TestStatus_Recovery`: one case per `Recovery` value (`ready`, `absent`,
  `corrupt`, `other_key`); `RestoredAt` copied from a sidecar that has it and
  empty without; no phrase or ciphertext in any field.

Tests (`cmd`):

- `TestDBKeyRecovery_RefusedUnderAgent` (create, unlock, forget).
- `TestDBKeyRecovery_UnlockReadsStdinOnly`: `--phrase-stdin` works; no TTY and
  no flag → refused; the command has no flag that takes a phrase (checked on
  the cobra flag set).
- `TestDBKeyRecovery_ChecksFileBeforePrompt`: with no recovery file (and with
  a damaged one, and one for another key) `unlock --phrase-stdin` exits with
  `recovery_missing` / `recovery_corrupt` / `other_key` and reads nothing from
  stdin (a recording reader).
- `TestDBKeyRecovery_PhraseNeverLogged`: a log-writer canary over create and
  unlock (success and wrong phrase); the phrase appears only on create's stdout.
- `TestDBKeyRecovery_JSONGoldens`: every success line and every error code
  matches `cmd/testdata/recovery_answers/*.json`.
- `TestDBKeyRecovery_UnlockEndToEnd`: a `t.TempDir()` workspace (files left
  unseeded) with a `mac` store on a `dbkeytest.FakeKeychain` through
  `withTestKeyStore`, `workspace init` makes the encrypted `watchtower.db`,
  create, `Wipe` the fake Keychain, a fresh store on the same fake, unlock,
  then `db.Open` reads the rows.
- `TestDBKeyStatus_RecoveryLines`.

Commands: `go test ./internal/dbkey ./internal/db`,
`go test ./cmd -run 'TestDBKeyRecovery|TestDBKeyStatus|TestStartFresh'`,
`make lint-diff`.
Contracts: the recovery file format and `internal/dbkey/testdata/recovery_fixture.json`
(Task 14), the `db key recovery … --json` lines and error codes (Tasks 14, 15),
`--phrase-stdin`, and the new `db key status --json` keys.

## Task 8: the CLI helper bundle in `build-app.sh`, the CLI zip and `install.sh`

Depends on: none. Merged together with Task 9: an app whose store expects a
bundle needs both.

Files:

- `scripts/build-app.sh` (new block `cli-helper`, plus the `app-codesign`,
  `provision-profile-check` and `cli-zip` blocks);
- `scripts/WatchtowerCLI-Info.plist.in` (new);
- `scripts/WatchtowerCLI.entitlements` (new);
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
tests in `Tests/CLIBinaryStoreTests.swift` and
`Tests/Core/ConstantsBundledCLITests.swift`.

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

Tests (`WatchtowerDesktop/Tests/CLIBinaryStoreTests.swift`, app test target,
extended, on fixture bundles in a temp dir):

- `testSyncCopiesBundleAndLinks`.
- `testSyncReplacesLegacyRegularFile`.
- `testSyncSwapIsAtomicOnFailure` (inject a copy failure after the tmp write:
  the old store stays intact).
- `testDigestChangesWithAnyFile`.
- `testInstalledPathRejectsRetargetedSymlink`.
- `testInstalledPathRejectsModifiedInnerFile` (the TOCTOU case).
- `testCacheMissesOnCodeResourcesChange`.
- `testNoBundledCLIIgnoresStore`.
- `ConstantsBundledCLITests` (new, `Tests/Core/ConstantsBundledCLITests.swift`,
  beside the existing `Constants*Tests`): `bundledCLIBundlePath()` is the
  helper bundle when it exists and nil when not; `bundledCLIPath()` is its
  inner executable; both nil under `swift test`.

Commands: `make test-swift FILTER='CLIBinaryStoreTests|ConstantsBundledCLITests'`,
`make lint-swift`.
Contracts: the store path and the symlink (hooks and MCP command lines,
unchanged); `docs/features/tray-daemon-lifecycle.md` (Task 17).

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
- `DatabaseKeyCopy.swift`.

Tests go in `Tests/Core`.

Interfaces:

- `package struct DatabaseKeySidecar: Codable, Equatable { format, keyID ("key_id"), kind: Kind (.mac/.dev), createdAt ("created_at"), restoredAt ("restored_at", optional) }`
  and `static func read(directory: URL) throws -> DatabaseKeySidecar?`. A
  missing file is nil; a corrupt one throws `.sidecarCorrupt`. The validation
  rules equal Go's `ReadSidecar`.
- `package enum DatabaseFileState { case absent, plaintext, encrypted }` and
  `static func classify(path: String) throws -> DatabaseFileState`: Go's
  `dbfile.Classify` rule.
- `package enum DatabaseKeyFailure: Error, Equatable`:
  `.locked`, `.keyMissing`, `.wrongKey`, `.notThisBuild`, `.sidecarCorrupt`,
  `.keychain(status: Int32)`.
  - `var offersStartFresh: Bool`: true only for `.keyMissing` and `.wrongKey`.
  - `var offersRetry: Bool`: `.locked`, `.keychain` and `.sidecarCorrupt`.
- `package enum DatabaseKeyCrypto`:
  `static func unwrap(blob: Data, privateKey: SecKey) throws -> Data`, the same
  ECIES algorithm constant. It never touches the Keychain.
- `package enum DatabaseKeyCopy`: the screen titles, bodies and button labels
  (English), copied from spec §8.1 (canonical: where this plan's wording
  differs, §8.1 wins). The check against the CLI's sentences is Task 13's
  (it depends on Task 5; this task does not).
- `package enum DatabaseCacheSize { static let desktopKiB = 65_536 }`.
- `package enum DatabaseKeyNames { static let service = "com.watchtower.dbkey"; static let seTagPrefix = "com.watchtower.dbkey.se." }`:
  the only place Swift spells the Keychain names.

Tests:

- `DatabaseKeyFixtureTests`: reads `internal/dbkey/testdata/ecies_fixture.json`
  from the repo (the `SQLCipherEngineTests` way of reading `internal/sqlcipher/VERSION`),
  imports the private key with `SecKeyCreateWithData`, unwraps, and compares;
  the fixture's sidecar decodes equal; the fixture's `service` and
  `se_tag_prefix` equal `DatabaseKeyNames`.
- `DatabaseKeySidecarTests`: the same accept and reject table as Go.
- `DatabaseFileStateTests`.
- `DatabaseKeyFailureTests`: all six cases for both properties —
  `offersStartFresh` true for `.keyMissing` and `.wrongKey` and false for
  `.notThisBuild`, `.locked`, `.keychain` and `.sidecarCorrupt`; `offersRetry`
  true for `.locked`, `.keychain` and `.sidecarCorrupt` and false for
  `.keyMissing`, `.wrongKey` and `.notThisBuild`.

Commands: `make test-swift FILTER='DatabaseKey|DatabaseFileState'`,
`make lint-swift`.
Contracts: the Go↔Swift dual path (sidecar, classification, ECIES). The
recovery file's Swift side is Task 14.

## Task 12: Desktop `DatabaseKeyStore` and the keyed GRDB pool

Depends on: Task 11.

Files:

- `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/DatabaseKeyStore.swift`
  (new; WatchtowerCore, as spec §5.1 says: it needs only Security.framework,
  which Core already imports, and not the Kit);
- `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/DatabaseKeyStatus.swift`
  (new);
- `WatchtowerDesktop/Sources/Database/DatabaseManager.swift`;
- `internal/sqlcipher/cmd/interop/main.go` (a new `dev-workspace` verb: it
  installs a `dev` store on `dbkeytest.NoEntitlement()` and runs `db.Open`
  on a new path, so the file carries the app's schema floor tables);
- `WatchtowerDesktop/Tests/Support/GoInteropHelper.swift` (new: the Go helper
  build-and-run launcher moved out of `Tests/Core/SQLCipherInteropTests.swift`,
  where it is private today, so both test targets can reach it;
  `SQLCipherInteropTests` uses it unchanged in behaviour);
- tests.

The Kit (`WatchtowerKit/…/KeychainBackend.swift`) is **not** changed: its
`read` query sets no `kSecUseAuthenticationUI = Fail`, so the Desktop builds
its own queries (Global Constraint: the Keychain is never asked to prompt).

Interfaces:

- `package protocol DatabaseKeychain: Sendable`: `accessGroup() throws -> String`,
  `wrapped(account:group:) throws -> Data?`,
  `seKey(tag:group:) throws -> SecKey?`.
- `package struct SecItemDatabaseKeychain: DatabaseKeychain`:
  - `accessGroup` from `SecTaskCopyValueForEntitlement` (Task 2's rule);
  - `wrapped` and `seKey` through `SecItemCopyMatching` with the dictionaries
    of two pure builders, `static func wrappedQuery(account:group:) -> [String: Any]`
    (`kSecClassGenericPassword`, `kSecAttrService = DatabaseKeyNames.service`,
    the account, the group, `kSecReturnData`, `kSecMatchLimitOne`) and
    `static func seKeyQuery(tag:group:) -> [String: Any]` (`kSecClassKey`,
    `kSecAttrApplicationTag = DatabaseKeyNames.seTagPrefix + key id` as bytes,
    the group, `kSecReturnRef`). Both always carry
    `kSecUseDataProtectionKeychain = true` and
    `kSecUseAuthenticationUI = kSecUseAuthenticationUIFail`.
- `package struct DatabaseKeyStatus: Equatable, Sendable` (for Task 15's
  `DatabaseSettingsModel`): `kind: Kind` (`.mac`, `.dev`, `.plaintext`),
  `failure: DatabaseKeyFailure?` (nil when the key loaded or none is needed),
  `createdAt: String?`, `restoredAt: String?` (from the sidecar). It never
  carries key bytes.
- `package final class DatabaseKeyStore: Sendable`:
  - `package static let shared = DatabaseKeyStore()`;
  - `package init(keychain: DatabaseKeychain = SecItemDatabaseKeychain())`;
  - `package func key(forDatabaseAt path: String) throws -> Data?`: nil for a
    plaintext file, else the key, or a thrown `DatabaseKeyFailure`;
  - `package func status(forDatabaseAt path: String) -> DatabaseKeyStatus`, for
    the Settings line.

  It caches per directory, and it never creates.
- `DatabaseManager.init(path: String, keyStore: DatabaseKeyStore = .shared)`.
  When `key(forDatabaseAt:)` returns data, the **first** `prepareDatabase`
  closure, added before `DBLockInstrumentation.install`, runs
  `PRAGMA key = "x'<hex>'"`, then `PRAGMA cipher_compatibility = 4`, then
  `PRAGMA cache_size = -65536`. The hex string is built once and released when
  the pool is configured. A first-read `SQLITE_NOTADB` maps to `.wrongKey`.

Behaviour:

- **The entitlement check is for `mac` sidecars only.** A `dev` sidecar reads
  `dbkey.dev` on any build, so `swift run` opens its own dev workspace
  (spec §5.4). A `mac` sidecar with no entitlement → `.notThisBuild`, with no
  `SecItem` call.
- Status mapping of the queries: `errSecInteractionNotAllowed` → `.locked`;
  `errSecItemNotFound` (item or SE key) or a failed unwrap → `.keyMissing`;
  `errSecMissingEntitlement` → `.notThisBuild`; any other status →
  `.keychain(status)`. A corrupt `dbkey.json` → `.sidecarCorrupt`.

Tests:

- `DatabaseKeyStoreTests` (Core, with a fake `DatabaseKeychain`):
  - `testPlaintextNeedsNoKeychain`;
  - `testMacReadsAndCaches`;
  - `testNoEntitlementNeverQueries`;
  - `testLockedNotFoundOtherMapping` (including `errSecMissingEntitlement` →
    `.notThisBuild`);
  - `testDevKeyFile`, `testDevKeyFileWithoutEntitlement` (a `dev` workspace
    opens with `accessGroup` throwing, and no query is made),
    `testEncryptedWithoutSidecarIsKeyMissing`;
  - `testStatusPerKind` (`mac` loaded, `mac` failing, `dev`, plaintext;
    `restoredAt` copied).
- `DatabaseKeychainQueryTests` (Core, pure, spec §10's "asserted on the query
  dictionary"): both builders carry data protection, UIFail, the group and
  `DatabaseKeyNames`; the wrapped query asks for data, the SE key query for a
  reference only; neither names a legacy ACL or a keychain reference.
- `DatabaseManagerKeyedTests` (app test target `Tests/`):
  - `testKeyedPoolOpensGoCreatedFile`: through `GoInteropHelper`, the
    `dev-workspace` verb writes a dev-keyed workspace, and
    `DatabaseManager(path:)` opens it and checks `cache_size`;
  - `testWrongKeyIsWrongKey`;
  - `testKeyPragmaRunsBeforeInstrumentation` (the instrumentation's first
    statement succeeds on a keyed file).

Commands: `make test-swift FILTER='DatabaseKeyStoreTests|DatabaseKeychainQueryTests|DatabaseManagerKeyedTests|SQLCipherInteropTests|DatabaseManagerTests'`,
`go test ./internal/sqlcipher/...`, `make lint-swift`, `make lint-diff`.
Contracts: Go↔Swift (the kind rules and errors, the item names through
`DatabaseKeyNames`). The Kit and the phone are untouched (the phone never
keys).

## Task 13: Desktop launch — the key screen and Start fresh

Strings, default buttons and layout: spec §8.1 (canonical; it wins over any wording below). Mockups: `docs/superpowers/specs/2026-12-12-db-encryption-mockups.html`.

Depends on: Task 12, Task 5.

Files:

- `WatchtowerDesktop/Sources/App/Navigation.swift`;
- `WatchtowerDesktop/Sources/App/DatabaseKeyView.swift` (new, beside
  `AmbiguousWorkspaceView.swift`);
- `WatchtowerDesktop/Sources/App/AppState+DatabaseLaunch.swift`
  (`handleLaunchDatabaseFailure` and `openDatabaseForOnboarding`);
- `WatchtowerDesktop/Sources/App/AppState.swift` (state, and the onboarding
  step's two `openDatabaseForOnboarding` call sites);
- `WatchtowerDesktop/Sources/Views/Onboarding/OnboardingConnectStepView.swift`
  (its `openDatabase()` retry);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseKeyScreenModel.swift`
  (new, pure);
- `WatchtowerDesktop/Tests/NavigationTests.swift` (new, app test target:
  `Navigation` lives in the App target);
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
- **Onboarding's open path** (`openDatabaseForOnboarding`, run by Goals'
  Continue before the Connect step, by onboarding's finish, and by the Connect
  step's own retry). Today it maps every failure to
  `error.localizedDescription`, which the step shows as "Could not open the
  database: …", and on success it calls `startDaemonIfDown`. A new workspace's
  database is created by `workspace init` (Go), so the first Swift open can
  meet a key error here (a locked Keychain, a build without the entitlement, a
  `dbkey.json` copied into the folder). It changes as follows:
  - It returns `OnboardingDatabaseOpenFailure?`, with cases
    `.message(String)` (today's text) and `.key(DatabaseKeyFailure)`.
    Concurrent calls still share one open.
  - On a `DatabaseKeyFailure` it sets `appState.databaseKeyFailure`, so the
    routing above shows the key screen in place of onboarding. It returns
    `.key(…)` and never reaches `wireOnboardingDatabase` or
    `startDaemonIfDown`.
  - The callers stop on any failure. For `.key` they set no
    `onboardingStepError` and no `databaseError`, so no raw text shows, and the
    finish's `markOnboardingDone` returns false. The onboarding step stays
    where it was under the key screen. AppState records where the failure came
    from (`launch` or `onboarding`): Try Again and Check Again re-run that same
    open (`migrateCompactOpen`, or `openDatabaseForOnboarding`, whose success
    starts the daemon as today). Start fresh restarts onboarding from its
    first step (below).
  - Every other error keeps today's text.
- **Start fresh → onboarding** (spec §8: Start fresh "runs onboarding"). From
  either source, after `db start-fresh` succeeds, AppState drops the
  `databaseManager` (nil), clears `databaseKeyFailure`, calls
  `onboarding.goTo(.purpose)` (persisted, so a finished install's `.complete`
  no longer keeps it out), then `reconcileOnboarding(dbPool: nil)`, which sets
  `needsOnboarding`. Goals' Continue then runs `workspace init`, which mints
  the new key. On failure (the CLI's `{"ok":false,…}` line, Task 5) the key
  screen stays, with the line's `message` under the buttons; nothing changes
  in AppState.
- **`DatabaseKeyView`** (DesignKit, full window like `AmbiguousWorkspaceView`).
  Variants from `DatabaseKeyScreenModel`:
  - **`.keyMissing` / `.wrongKey`:** title "Watchtower can't unlock its
    database on this Mac." This task builds the variant without a usable
    recovery file (spec §8). Body: "The key that opens it stays on the Mac
    that created it, and this folder has no recovery file. If your old Mac
    still works, open Watchtower there, choose Settings → System → Database →
    Prepare to move to a new Mac…, then move again or copy its dbkey.recovery
    into this workspace folder and choose Check Again. Otherwise, start
    fresh." Task 14 adds the recovery variants and **Enter recovery phrase…**.
    Buttons (§8.1: **Check Again** is the default):
    - **Start fresh**, after the §8.1 **Start fresh confirm** alert: title
      "Start fresh?", message "Your current database is kept as an unreadable
      file and Watchtower starts empty. Accounts need to be connected again.",
      **Start Fresh** (destructive) and **Cancel** (default), so one Enter never
      sets the database aside. It runs `watchtower db start-fresh --json`,
      clears the failure, and continues into onboarding;
    - **Check Again** (re-runs `migrateCompactOpen`, so a copied-in recovery
      file or a returned key is picked up);
    - **Quit**.
  - **`.notThisBuild`:** the spec §5.4 sentence in place of the title, and
    **Quit** only (default).
  - **`.locked`:** title "Watchtower's database key is not available yet."
    **Try Again** (default; re-runs `migrateCompactOpen`) and **Quit**.
  - **`.keychain` / `.sidecarCorrupt`:** title "Watchtower couldn't read its
    database key." Secondary text "OSStatus <n>" for `.keychain` only
    (`.sidecarCorrupt` has no status, so no secondary line), **Try Again**
    (default), **Report a Problem…** (the app's existing item) and **Quit**.
  - The app icon sits above the title, as on `AmbiguousWorkspaceView` (§8.1).

Tests:

- `NavigationTests` (app target): `testKeyFailureWinsOverOnboardingAndAmbiguous`.
- `DatabaseKeyScreenModelTests` (Core): the buttons per variant, and no Start
  fresh outside `.keyMissing`/`.wrongKey`; the default button per variant as
  in §8.1, and the Start fresh confirm's default is Cancel; `.keychain` shows
  its OSStatus line and `.sidecarCorrupt` shows none.
- `DatabaseKeyCopySentenceTests` (Core): reads
  `cmd/testdata/key_error_sentences.json` from the repo (the
  `SQLCipherEngineTests` way); the `.notThisBuild` text equals
  `ErrNoEntitlement`'s sentence, and the `.keyMissing`/`.wrongKey` and
  `.keychain` titles equal the first sentence of `ErrKeyMissing`'s and
  `ErrKeychain`'s. (`.locked`'s §8.1 title is deliberately shorter than the
  CLI's sentence and is not compared.)
- `AppStateKeyLaunchTests`:
  - `testKeyFailureDoesNotReconcileOnboarding`;
  - `testKeyFailureBlocksDaemonStarts` (every start entry, through the
    `DaemonControl` fake);
  - `testStartFreshRunsCLIThenOnboarding` (fake CLI; launch source on an
    install whose onboarding was `.complete`: afterwards `needsOnboarding` is
    true, the step is `.purpose`, `databaseManager` is nil and the screen is
    onboarding);
  - `testStartFreshFromOnboardingRestartsAtPurpose`;
  - `testStartFreshFailureStaysOnScreen` (the CLI's error line decoded, its
    `message` shown, onboarding state unchanged);
  - `testTryAgainReopens`, `testCheckAgainReopens`.
- `AppStateOnboardingKeyFailureTests` (fake `openDatabase` throwing each
  `DatabaseKeyFailure`, `DaemonControl` fake):
  - `testGoalsContinueKeyFailureShowsKeyScreen`: `databaseKeyFailure` is set,
    `onboardingStepError` stays nil, the step does not advance, and no daemon
    start is recorded;
  - `testFinishKeyFailureDoesNotMarkDoneOrStartDaemon`: the finish's open
    fails with `.locked`; onboarding is not marked done, and the finish's
    daemon start is a no-op;
  - `testConnectRetryKeyFailureShowsNoRawText`: the Connect step's
    `databaseError` stays nil;
  - `testOtherOpenErrorKeepsMessage`: a non-key error still reads "Could not
    open the database: …" and sets no `databaseKeyFailure`;
  - `testKeyFailureThenTryAgainResumesOnboarding`: after Try Again succeeds,
    the screen is onboarding again at the same step and the daemon starts once.
- `make desktop-shots DESKTOP_SHOTS=<scratch>` for the four variants, attached
  to the review.

Commands: `make test-swift FILTER='NavigationTests|DatabaseKeyScreenModelTests|DatabaseKeyCopySentenceTests|AppStateKeyLaunchTests|AppStateOnboardingKeyFailureTests'`,
`make lint-swift`.
Contracts: the CLI's `db start-fresh --json` lines (success and error); the
`DatabaseKeyCopy` sentences against `cmd/testdata/key_error_sentences.json`
(Task 5).

## Task 14: Desktop — the recovery file reader and Enter recovery phrase

Strings, default buttons and layout: spec §8.1 (canonical; it wins over any wording below). Mockups: `docs/superpowers/specs/2026-12-12-db-encryption-mockups.html`.

Depends on: Task 7, Task 11, Task 13.

Files:

- `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/DatabaseRecoveryFile.swift`
  (new, pure: the header reader and `RecoveryPhrase`);
- `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/RecoveryAnswers.swift`
  (new: the CLI's JSON lines);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseRecovery/{RecoveryCLI,RecoveryUnlockModel}.swift`
  (new, pure; `RecoveryCLI` is the protocol the models call);
- `WatchtowerDesktop/Sources/Services/RecoveryCLIRunner.swift` (new: runs the
  CLI, writes stdin, reads the final JSON line);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseKeyScreenModel.swift`
  and `WatchtowerDesktop/Sources/App/DatabaseKeyView.swift` (from Task 13);
- `WatchtowerDesktop/Sources/App/RecoveryUnlockSheet.swift` (new);
- tests in `Tests/Core` and `Tests`.

Interfaces:

- `package enum RecoveryFileState: Equatable { case absent, ready(createdAt: String), corrupt, otherKey }`.
- `package enum DatabaseRecoveryFile { static func inspect(directory: URL, sidecarKeyID: String?) -> RecoveryFileState }`:
  Go's `ReadRecovery` rules (Task 7), then the `key_id` check. It never derives
  or decrypts (Decision 11). An unreadable file is `.corrupt`.
- `package enum RecoveryPhrase { static func normalize(_ s: String) -> String?; static func grouped(_ s: String) -> String }`:
  Go's `NormalizePhrase` rule; `grouped` formats a normalized phrase as six
  groups of four.
- `package struct RecoveryCreateAnswer: Decodable` (`ok`, `phrase`,
  `created_at`, `replaced`), `RecoveryUnlockAnswer` (`ok`,
  `already_unlocked`), `RecoveryForgetAnswer` (`ok`, `removed`),
  `RecoveryErrorAnswer` (`ok`, `error: RecoveryErrorCode`, `message`), and
  `package enum RecoveryErrorCode: String, Decodable` with Task 7's codes plus
  `.unknown` for any other string.
- `package protocol RecoveryCLI: Sendable`:
  `create() async throws -> RecoveryCreateAnswer`,
  `forget() async throws -> RecoveryForgetAnswer`,
  `unlock(phrase: String) async throws -> RecoveryUnlockAnswer`. Errors are
  `RecoveryCLIError.answer(RecoveryErrorAnswer)` or `.launch(String)`.
  `RecoveryCLIRunner` runs `watchtower db key recovery <verb> --json`, and for
  `unlock` adds `--phrase-stdin` and writes the phrase plus a newline to the
  child's stdin, then closes it. The phrase is never in argv or the
  environment, and never logged.
- `DatabaseKeyScreenModel` gains the input `recovery: RecoveryFileState`
  (read once per screen appearance and on Check Again).

Behaviour:

- **Key-loss variants** (spec §8), for `.keyMissing` only (`.wrongKey` keeps
  Task 13's variant: a key that loads but does not open the file is not
  helped by the phrase):
  - `.ready`: body "The key that opens it stays on the Mac that created it.
    Enter the recovery phrase you made on your old Mac." Buttons: **Enter
    recovery phrase…** (default), **Start fresh**, **Quit**.
  - `.absent`: Task 13's variant as is.
  - `.corrupt`: body "This folder's recovery file is damaged and can't be
    used. If your old Mac still works, make a new recovery phrase there and
    move again. Otherwise, start fresh." **Start fresh**, **Check Again**
    (default, §8.1), **Quit**.
  - `.otherKey`: body "This folder's recovery file belongs to a different
    Watchtower database. If your old Mac still works, make a new recovery
    phrase there and move again. Otherwise, start fresh." Same buttons.
- **`RecoveryUnlockSheet`** (DesignKit sheet over the key-loss screen), states
  from `RecoveryUnlockModel`:
  1. **Entry:** "Enter your recovery phrase", a monospace text field that
     shows the input grouped as it is typed, the hint "24 letters and digits,
     in six groups of four", **Unlock** (enabled only when
     `RecoveryPhrase.normalize` succeeds) and **Cancel**.
  2. **Working:** a spinner, "Unlocking…" (the derivation takes about a
     second), the field disabled, Cancel and Unlock hidden (§8.1).
  3. **Error:** the CLI's sentence under the field. The field keeps its text,
     so a typo can be fixed; Unlock again. `wrong_phrase` and `not_a_phrase`
     stay in the sheet; `recovery_corrupt`, `other_key` and
     `recovery_missing` close the sheet and re-read the screen's variant;
     every other code (`locked`, `keychain`, `busy`, `no_key_source`,
     `key_missing`, `no_entitlement`, `not_needed`, `refused_under_agent`,
     `.unknown`) and `.launch` stay in the sheet with the sentence: that is
     the default for any code not listed above.
  4. **Done:** title "Unlocked", body "Your accounts keep working. Pair your
     iPhone again in Settings → Mobile. Your recovery phrase still works with
     copies of this folder: once you've moved, make a new one or forget it in
     Settings → System → Database." **Continue** clears the failure and runs
     `migrateCompactOpen`; the app opens normally. `already_unlocked` goes
     straight to Done.
  - The model clears the phrase on Done, on Cancel and on dismissal.
- Nothing here writes a file or a Keychain item from Swift (Decision 3).

Tests:

- `DatabaseRecoveryFixtureTests` (Core): reads
  `internal/dbkey/testdata/recovery_fixture.json` from the repo (the way
  `DatabaseKeyFixtureTests` reads its fixture); the good file inspects
  `.ready` with the fixture's `created_at`, and each case gives Go's `want`.
- `RecoveryPhraseTests` (Core): the same accept and reject table as Go's
  `TestPhrase_FormatAndNormalize`, and `grouped`.
- `RecoveryAnswerDecodingTests` (Core): every golden in
  `cmd/testdata/recovery_answers/`; an unknown code decodes to `.unknown`.
- `DatabaseKeyScreenModelTests` (Core, extended): buttons and body per
  `RecoveryFileState`; Enter recovery phrase only with `.ready` and
  `.keyMissing`, never with `.wrongKey`.
- `RecoveryUnlockModelTests` (Core, with a fake `RecoveryCLI`):
  - Unlock disabled until the phrase normalizes;
  - the phrase reaches the fake only through `unlock(phrase:)`;
  - `wrong_phrase` keeps the text and shows the sentence;
  - `other_key` asks the screen to re-read;
  - every code outside the three re-read ones (each of Task 7's codes, and
    `.unknown`) stays in the sheet with its sentence;
  - success and `already_unlocked` reach Done; Continue requests the reopen;
  - Cancel, dismissal and Done clear the phrase.
- `RecoveryCLIRunnerTests` (with a stub executable that records its argv and
  stdin): `--phrase-stdin` in argv, the phrase only on stdin, the final JSON
  line parsed, a non-zero exit with an error line decoded. The stub's process
  group is reaped in teardown.
- `desktop-shots` of the three new screen variants and the four sheet states.

Commands: `make test-swift FILTER='DatabaseRecoveryFixtureTests|RecoveryPhraseTests|RecoveryAnswerDecodingTests|DatabaseKeyScreenModelTests|RecoveryUnlockModelTests|RecoveryCLIRunnerTests'`,
`make lint-swift`.
Contracts: Task 7's fixture, JSON lines, error codes and `--phrase-stdin`.

## Task 15: Desktop — Settings → System → Database and Prepare to move

Strings, default buttons and layout: spec §8.1 (canonical; it wins over any wording below). Mockups: `docs/superpowers/specs/2026-12-12-db-encryption-mockups.html`.

Depends on: Task 7, Task 12, Task 14.

Files:

- `WatchtowerDesktop/Sources/Services/DatabaseRecoveryCenter.swift` (new,
  owned by `AppState`);
- `WatchtowerDesktop/Sources/App/AppState.swift` (the center's property and
  its construction);
- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseRecovery/{PrepareMoveModel,DatabaseSettingsModel}.swift`
  (new, pure);
- `WatchtowerDesktop/Sources/Views/Settings/{SystemSettings.swift,DatabaseSettingsSection.swift,PrepareMoveSheet.swift}`;
- tests.

Interfaces:

- `@MainActor final class DatabaseRecoveryCenter: ObservableObject`, with
  `init(cli: RecoveryCLI, pasteboard: ConcealedPasteboard, sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) })`,
  `@Published private(set) var state: PrepareMoveModel.State`,
  `func create()`, `func acknowledge()` (Done), `func forget() async throws`,
  `func copyPhrase()`. The center owns the two-minute clear: `copyPhrase`
  writes, remembers the returned change count, awaits `sleep(.seconds(120))`,
  then clears only if `pasteboard.changeCount` still equals it.
- `package protocol ConcealedPasteboard`: `func write(_ s: String) -> Int`
  (returns the change count after the write), `var changeCount: Int { get }`,
  `func clear()`. The app's implementation only writes
  `NSPasteboard.general` with the `org.nspasteboard.ConcealedType` marker (so
  clipboard managers skip it), reads `changeCount` and clears: no timer.
- `package struct DatabaseSettingsModel` built from `DatabaseKeyStatus`
  (Task 12, WatchtowerCore) and `RecoveryFileState` (Task 14): `statusLine`,
  `recoveryLine`, `showsPrepare`, `showsForget`.

Behaviour:

- **Settings → System → new "Database" section**, between Workspace and AI;
  the label lines on the left, the buttons on the right of the section (§8.1):
  - **Status line:** "Encrypted · the key stays on this Mac" /
    "Encrypted with a development key (not bound to this Mac)" / "Not
    encrypted yet".
  - Dates in the system's medium date style ("Dec 14, 2026", §8.1).
  - **Recovery line** (`mac` only): "Recovery phrase: not set up" / "set up on
    <date>" / "damaged — make a new one" / "belongs to another database —
    make a new one"; plus "Restored on this Mac on <date>" when the sidecar has
    `restored_at`.
  - **Prepare to move to a new Mac…** (`mac` with the key loaded): opens
    `PrepareMoveSheet`. Hidden for `dev` and plaintext, where the status line
    adds "Migration Assistant carries it as it is."
  - **Forget Recovery Phrase…** (`mac` only, and only when a recovery file is
    present): the §8.1 **Forget confirm** alert, title "Forget the recovery
    phrase?", message "The recovery file is deleted from this Mac. Copies of
    your Watchtower folder made earlier still open with the old phrase.",
    **Forget** (destructive) and **Cancel** (default). Runs `forget`; an error
    shows the CLI sentence in the alert.
- **`PrepareMoveSheet`** (DesignKit), title "Prepare to move to a new Mac" in
  every state, states from `PrepareMoveModel`:
  1. **Intro:** "Prepare to move to a new Mac". Text: "Use Migration
     Assistant to move from this Mac to the new one: it carries your
     Watchtower data and your account sign-ins. Your database stays locked to
     this Mac until you enter a recovery phrase on the new one. Keep the phrase
     somewhere safe even if you're not moving: it also opens a copy of your
     folder if this Mac stops working. Move Mac to Mac: Time Machine backups
     don't include Watchtower's data. Your iPhone needs to be paired again
     after the move." Then the warning "Anyone with this phrase and a copy of
     your Watchtower folder can read your data." With a recovery file present,
     also "This replaces your current recovery phrase; the old one stops
     working with this Mac's file." Buttons: **Create Recovery Phrase** (or
     **Replace Recovery Phrase**) and **Cancel**.
  2. **Working:** a spinner and no buttons; the sheet cannot be dismissed.
  3. **Phrase:** shown **once** in six monospace groups, **Copy** (concealed,
     cleared after two minutes; its label reads "Copied" for two seconds), and "Write it down or save it in your
     password manager. Watchtower can't show it again." **Done** (the only
     way out) calls `acknowledge()`, which drops the phrase.
  4. **Error:** the CLI sentence and **Close**.
- **The center keeps the phrase until Done.** Closing Settings, or the window,
  while the phrase is showing keeps it in the center, and reopening the sheet
  shows it again. Quitting the app drops it: the file then exists with a
  phrase nobody saw, and the recovery line still says "set up", so the sheet
  always offers Replace.
- Creating never runs under the agent markers (the Desktop does not set them).

Tests:

- `DatabaseSettingsModelTests` (Core): the lines and buttons for `mac`
  (each `RecoveryFileState`, with and without `restored_at`), `dev`,
  plaintext, and a key error (no Prepare).
- `PrepareMoveModelTests` (Core): Intro → Working → Phrase → Done; Replace
  wording when present; a CLI error shown as is; the phrase is gone after
  Done.
- `DatabaseRecoveryCenterTests` (fake CLI and pasteboard):
  - `testPhraseSurvivesSheetClose`;
  - `testDoneDropsPhrase`;
  - `testCopyIsConcealedAndClearedIfUnchanged` (an injected `sleep` that
    returns at once and records 120 s; a fake pasteboard: cleared when the
    count is unchanged, and not cleared when the owner copied something else
    meanwhile; no real wait);
  - `testForgetErrorSurfaces`.
- `desktop-shots` of the section (`mac` with and without a phrase, `dev`,
  plaintext), the four sheet states and the Forget alert.

Commands: `make test-swift FILTER='DatabaseSettingsModelTests|PrepareMoveModelTests|DatabaseRecoveryCenterTests'`,
`make lint-swift`.
Contracts: Task 7's `create`/`forget` JSON lines; `DatabaseKeyStore.status`
(Task 12).

## Task 15b: Desktop — the recovery phrase Home card (O7 (b))

Strings, default buttons and layout: spec §8.1 "Home card" (canonical; it wins over any wording below). Mockups: `docs/superpowers/specs/2026-12-12-db-encryption-mockups.html`.

Depends on: Task 11 (the sidecar reader), Task 14 (`RecoveryFileState`), Task 15
(the Database section and `PrepareMoveSheet`).

Files:

- `WatchtowerDesktop/Sources/WatchtowerCore/Services/RecoveryPhraseHomeCard.swift`
  (new, pure: the show rule);
- `WatchtowerDesktop/Sources/Services/RecoveryPhraseCardStore.swift` (new: the
  per-install memory, on the `GettingReadyStore` pattern in `HomeCenter.swift`);
- `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (the card and its
  slot);
- `WatchtowerDesktop/Sources/App/AppState.swift` (the route to Settings) and
  the onboarding finish (`OnboardingCompletion.finish`'s caller in
  `AppState.swift`: it records the eligible key);
- `WatchtowerDesktop/Sources/Views/Settings/DatabaseSettingsSection.swift`
  (from Task 15: opens the Prepare sheet on request);
- `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+DatabaseKey.swift`
  (new or extended) and its `DesignShotCatalog` entry;
- tests.

Interfaces:

- `package struct RecoveryPhraseHomeCard: Equatable, Sendable` with
  `static func make(sidecar: DatabaseKeySidecar?, recovery: RecoveryFileState, onboardingDone: Bool, memory: RecoveryPhraseCardMemory) -> RecoveryPhraseHomeCard?`.
- `package struct RecoveryPhraseCardMemory: Equatable { var eligibleKeyID: String?; var dismissed: Bool }`.
- `@MainActor final class RecoveryPhraseCardStore` (`init(defaults: UserDefaults = .standard)`,
  `var memory`), backed by the UserDefaults keys
  `home.recoveryPhraseCard.eligibleKeyID` (String) and
  `home.recoveryPhraseCard.dismissed` (Bool). A missing key, or a value of
  another type, reads as nil/false, as `GettingReadyStore` does.
- `AppState.openDatabaseSettings(prepare: Bool)`: sets `settingsTab = .system`,
  sets `databaseSettingsPrepareRequested = prepare`, and calls
  `openSettingsWindow?()` (the `performEmptyStateAction(.openSettings)`
  pattern). `DatabaseSettingsSection` reads the flag on appear and on change,
  opens `PrepareMoveSheet` when Prepare is offered, and clears the flag.

Behaviour:

- **A new Stage 2 install** is one whose current `dbkey.json` was minted for the
  workspace that onboarding set up. Whenever onboarding finishes (a first run,
  a re-run, or the onboarding that follows Start fresh), the app reads the
  sidecar. If it is `mac` and its `key_id` differs from the stored
  `eligibleKeyID` (or none is stored), the app stores the new `key_id` and
  clears `dismissed`: the memory belongs to one key. The same key again (a
  re-run on the same workspace) changes nothing, so a dismissed card stays
  dismissed. So after Start fresh, whose onboarding mints a new key, the card
  shows again; that owner has just lost data for want of a phrase.
  Existing plaintext installs have no sidecar, so they never qualify; Stage 3
  installs get their key outside onboarding, so they never qualify either.
- **Shown** when all of these hold:
  - onboarding is done;
  - the sidecar is `mac` and its `key_id` equals `eligibleKeyID`;
  - the sidecar has no `restored_at` (a restored install already has a phrase);
  - `RecoveryFileState` is `.absent`;
  - `dismissed` is false.

  Otherwise nil. `dev` and plaintext workspaces never show it.
- **Where:** at the top of Home, above the first zone. In `HomeView`'s top stack
  it goes after the account-purge banner and the background-AI card, and before
  Getting ready (the first zone). It is a DesignKit card, like
  `HomeBackgroundAICardView`.
- **Text and buttons** (§8.1): "Your Watchtower data is locked to this Mac.
  Create a recovery phrase so you can move it to a new Mac." The buttons are
  **Create Recovery Phrase…** and **Not Now**.
  - **Create Recovery Phrase…** sets `dismissed` (the card shows once) and calls
    `openDatabaseSettings(prepare: true)`.
  - **Not Now** sets `dismissed`. The card never shows again for this key,
    even if the recovery file is later forgotten. Only a new key minted by
    the onboarding after Start fresh shows it once more (above; spec §8.1 and
    O7 as amended after plan review round 3, ask #1230).
- Home re-reads the inputs when Home appears and after the Prepare sheet's
  Done. Making a phrase also hides the card through `.ready`.

Tests:

- `RecoveryPhraseHomeCardTests` (Core), one case per condition:
  - shown for a `mac` eligible key with no file;
  - hidden with a file `.ready`, `.corrupt` or `.otherKey`;
  - hidden with `restored_at` set;
  - hidden for `dev`, for plaintext (no sidecar) and for a key id other than
    `eligibleKeyID` (a Stage 3-style key);
  - hidden with no `eligibleKeyID`;
  - hidden before onboarding is done;
  - hidden once `dismissed`.
- `RecoveryPhraseCardStoreTests` (on a suite-scoped `UserDefaults`):
  - Not Now persists across a new store instance;
  - a wrong-typed value reads as nil/false;
  - the same `key_id` again leaves `eligibleKeyID` and `dismissed` as they are;
  - a different `key_id` replaces `eligibleKeyID` and clears `dismissed`.
- `AppStateRecoveryCardTests`:
  - `testOnboardingFinishRecordsEligibleMacKey` (and not for `dev`; a re-run on
    the same key keeps a dismissed card dismissed);
  - `testStartFreshThenOnboardingShowsCardForNewKey`: a dismissed card for key A,
    Start fresh, onboarding mints key B with no recovery file → the card shows.
  - `testCreateRoutesToSystemDatabaseWithPrepare`: `settingsTab == .system`,
    the prepare flag is set, `openSettingsWindow` is called once, and
    `dismissed` is set;
  - `testNotNowDismissesForThisKey` (a relaunch, a re-run of onboarding on
    the same key and a forgotten recovery file all keep it hidden).
- `DatabaseSettingsSectionTests` (or the section's model test from Task 15):
  the prepare request opens the sheet once and clears the flag. A request on a
  `dev` or plaintext workspace clears the flag and opens nothing.
- `desktop-shots`: a `DesignShot` for Home with the card (fixed sample data),
  registered in `Tests/DesignShots/DesignShotCatalog.swift`.

Commands: `make test-swift FILTER='RecoveryPhraseHomeCardTests|RecoveryPhraseCardStoreTests|AppStateRecoveryCardTests|DatabaseSettingsSectionTests'`,
`make desktop-shots DESKTOP_SHOTS=<scratch>`, `make lint-swift`.
Contracts: none outside the app. The UserDefaults keys are new and per install.

## Task 16: the `cache_size` measurement (spec §5.5)

Depends on: Task 3, Task 4.

Agent work, on a copy of an install. The owner's install is plaintext in
Stage 2: first copy its `watchtower.db` (with `-wal`) into the scratchpad,
then take the bench copy with `sqlite3 <copy> ".backup <bench copy>"` (`db
shell` has no `.backup`). It is encrypted with
`db.ExportEncrypted` (Task 3) and a throwaway raw key through a test-only helper,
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
- The by-eye check of the Desktop's inbox and search screens on an encrypted
  copy needs Task 18's signed scratch build, so it is a Task 18 item.

Commands: `go run ./internal/db/cmd/cachebench/main.go -db <scratch copy>`
(naming the file runs it despite `//go:build ignore`; `go run` on the package
path fails with "build constraints exclude all Go files"). The program prints
a Markdown table.
Contracts: none. The sizes in Task 4 change only through a follow-up commit
if the data says so.

## Task 17: docs and guide

Depends on: Task 5, Task 6, Task 7, Task 8, Task 9, Task 10, Task 13, Task 14,
Task 15, Task 15b, Task 16 (the `cache_size` verdict), Task 18 (the gate
results). It runs last, after Task 18.

- `docs/features/db-encryption.md`: a Stage 2 section, as built. It covers:
  - `internal/dbkey` (kinds, item names, the pending protocol and its crash
    table, the error map per caller);
  - `db.KeySource` and the header rule;
  - `cache_size`;
  - the helper bundle and the store;
  - `db shell`, `db key status`, `db start-fresh`;
  - the recovery file: format, the phrase, create / forget / unlock and the
    unlock crash table, the Go↔Swift fixture;
  - the key-loss screen and its recovery variants;
  - the Stage 3 seams (list below);
  - the gate results.

  Replace "No key yet" in the header.
- `docs/features/README.md`: the db-encryption summary line gains Stage 2's key
  types and CLI verbs.
- `docs/features/tray-daemon-lifecycle.md`: the `CLIBinaryStore` paragraph
  (bundle + symlink, the bundle digest and signature).
- `docs/features/time-machine-exclusion.md`: one line under Entry points.
  Migration Assistant may drop the attribute; the first launch on the new Mac
  re-applies it, because `db migrate` applies it before opening the database
  (so also while the key is missing). And under "Not covered": a Time Machine
  backup holds no Watchtower data, so a move has to be Mac to Mac.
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
    - recovery is the owner's recovery phrase only, made when asked; what a
      copy with the phrase exposes;
    - card "Move Watchtower to a new Mac": Prepare to move on the old Mac,
      Migration Assistant Mac to Mac (not from Time Machine), enter the phrase,
      pair the iPhone again, then make a new phrase or forget it.
  - `docs/guide/reference/cli.md`: `db key status`, `db shell`,
    `db key recovery create|forget|unlock`, `db start-fresh`.
  - `docs/guide/reference/settings.md`: System → Database (the status and
    recovery lines, Prepare to move to a new Mac…, Forget Recovery Phrase…).
  - `docs/guide/features/home.md`: the one-time recovery phrase card (when it
    shows, Create Recovery Phrase…, Not Now).
  - `docs/guide/reference/cli.md` also names the `db key status` line for
    other keys, and that v1 has no command that deletes them.
  - `docs/guide/features/headless-host.md`: the Mac download is
    `Watchtower CLI.app`; link `Watchtower CLI.app/Contents/MacOS/watchtower`
    onto PATH; Linux databases stay unencrypted (per O1).
  - `docs/guide/troubleshooting/database-cannot-be-unlocked.md` (new): the
    screens and their variants, entering the recovery phrase, what to do with
    no recovery file (make one on the old Mac, move again or copy
    `dbkey.recovery`, Check Again), and what Start fresh keeps. Added to
    `docs/guide/troubleshooting/README.md` and `docs/guide/README.md`.

Commands: `go test ./docs/guide/ ./internal/learn/`, `make lint-diff`, and a
manual read against `WRITING.md`.

## Task 18: manual checks on a signed scratch build

Depends on: Task 8, Task 9, Task 13, Task 14, Task 15, Task 15b, Task 16.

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
- [ ] **Dry run of the phrase unlock (optional, earlier, not G9).** In a second
  macOS user account on the same Mac, with a scratch workspace and its config
  copied there with `ditto`. That Keychain has no key, so the key-loss screen,
  the wrong and right phrase, and `db key status` can be tried before a second
  Mac is at hand. This does **not** count as G9: it skips Migration
  Assistant's handling of the exclusion attribute and of the token files. Its
  workspaces are cleaned up in that account too.
- [ ] **G9, Mac to Mac through Migration Assistant** (spec §5.3). G9 needs a
  second Mac. Without one, G9 stays open and blocks the umbrella PR until the
  owner decides.
  1. **On the old Mac**, make three scratch workspaces with the scratch build:
     - `stage2-check-9`, with a test account connected (its tokens are what
       must travel). Prepare to move to a new Mac… makes phrase P1, then
       Replace Recovery Phrase makes P2: the sheet shows each once, Copy works,
       and `db key status` says "Recovery phrase: set up".
     - `stage2-check-10`, with phrase P3.
     - `stage2-check-11`, with phrase P4.

     Record whether the data root carries
     `com.apple.metadata:com_apple_backup_excludeItem` (`xattr -p`).
  2. **Migration Assistant**, from the old Mac to the new one, with the user
     account and the applications.
  3. **On the new Mac, `stage2-check-9`, the app path:**
     - Move `dbkey.recovery` out of the folder. The key screen shows the
       "no recovery file" body, with Start fresh, Check Again (default) and
       Quit.
     - Put the file back and choose Check Again: the "ready" variant, with
       Enter recovery phrase… as the default.
     - P1 (retired by Replace) gives the wrong-phrase sentence. P2 with one
       wrong character gives the sentence, and the text is kept.
     - P2 reaches Done. The app opens with the data, and the daemon syncs the
       test account with the tokens Migration Assistant carried. No dialog
       shows at any step. `db key status` says "restored on this Mac", and
       the Home card does not show.
  4. `bin/watchtower --workspace stage2-check-9 db key status` from the CLI
     reads the key (the app and the CLI both read what unlock made).
  5. The data root has the Time Machine exclusion attribute again after the
     first launch (`xattr -p com.apple.metadata:com_apple_backup_excludeItem`).
     Record whether Migration Assistant had dropped it.
  6. `stage2-check-10`: `watchtower db key recovery unlock` in a terminal (TTY,
     no echo) with P3 unlocks it, then the app opens it with no dialog.
  7. `stage2-check-11`: Start fresh. `watchtower.db*`, `agentlog.db*`,
     `dbkey.json` and `dbkey.recovery` are set aside as
     `.unreadable-<date>`, and nothing is deleted. `db key status` then lists
     the old key under other keys, as "set aside here".
- [ ] The CLI-only zip (`Watchtower CLI.app`) on a Mac with no Watchtower.app
  installed. A second account on the dev Mac does not count, because it still
  sees `/Applications`. Use a throwaway account on the new Mac before Migration
  Assistant, and clean it up like the rest. There, `workspace init` creates a
  `mac` key, and `db key status` says bound to this Mac (G8).
- [ ] Under a coding agent, `db key recovery create` and `unlock` and
  `db start-fresh` refuse with the agent sentence.
- [ ] `cache_size` by eye (moved from Task 16): a scratch workspace holding
  Task 16's encrypted bench copy (`--workspace stage2-check-cache`); the
  Desktop's inbox and search screens feel no slower than on the plaintext
  copy. Noted in the Task 18 report.
- [ ] Home card (Task 15b) on `stage2-check-1`, after onboarding: it shows
  above Getting ready. Create Recovery Phrase… opens Settings → System →
  Database with the Prepare sheet. On a second fresh scratch workspace, Not Now
  hides it, and it stays hidden after a relaunch.
- [ ] **Cleanup.** On the old Mac, the new Mac and the dry-run account, record
  the key id of every `stage2-check-<n>` (its `dbkey.json` and any set-aside
  sidecar) in the Task 18 report on the board, then stop its daemon and remove
  the folder. The Keychain items stay (no delete or prune in v1, spec §11);
  `db key status` lists them under "Other Watchtower keys…".

## Task 19: phase gate and umbrella gate

Depends on: every other task.

Controller:

- `make test`, `make test-swift` (with the Kit and interface), `make lint-all`
  (with `make gen-interface-check`; no tower API changed);
- `go test -race ./internal/dbkey ./internal/db/...`;
- `go test ./cmd/...`;
- `make test-scripts`;
- `scripts/leak-check.sh` over the umbrella;
- `make mobile-test` only if a phone or Kit file changed (this plan changes
  none: the Desktop builds its own Keychain queries, Task 12);
- Linux: `GOOS=linux go vet ./internal/dbfile ./internal/dbkey/...` locally.
  The Linux tests themselves (`TestOpen_NewWorkspacePlaintextOffDarwin` and
  the `dbfile`/`dbkey` cases in the `go-linux-arm64` job's step, Task 3) are
  guaranteed to run only on CI's Go (linux/arm64) job (the Go Test shards
  reach Linux only on their fallback runner, the race pass only on schedule
  or dispatch). The cgo SQLCipher build cannot cross-compile. The report
  names this job as not run locally. It runs on the umbrella's PR into main,
  and the PR is not merged until it is green;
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
- `dbfile.Classify`: Stage 3's "due" check (a `SQLite format 3` header on either
  file).
- `db.ExportEncrypted(…, key)` + `db.VerifyCopy` (Task 3): Stage 3 §6.2 steps
  2–3 verbatim. Stage 3 adds the exclusive lock, `renameatx_np(RENAME_SWAP)` and the
  leftovers.
- `dbkey.Store.Capability()`: Stage 3's `skipped: no_keychain` for `dev` and
  unsupported builds.
- The new-`agentlog.db`-beside-plaintext rule (Decision 1): Stage 3 encrypts
  both files with one key.
- `Navigation.Screen.databaseKey` and `DatabaseKeyFailure`, reused by Stage 3's
  splash failures. `cache_size` budgets apply to any keyed handle, so encrypted
  installs get them with no further change.
- `dbkey.recovery` is keyed by `key_id`, and Stage 3 keeps the key (it mints
  once and encrypts both files with it), so a recovery file made before
  Stage 3 on a Stage 2 install stays valid. A plaintext install has no
  recovery file to carry over.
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
- **G6, G7, G8 or G9** (plan-specific checks, below):
  - G7 failing (notarization refuses the `Contents/MacOS/watchtower` symlink):
    drop the symlink. `install.sh` links the helper. Existing
    `/usr/local/bin/watchtower` links break, and the release notes say to
    re-run `install.sh` (O3).
  - G8 failing (the standalone bundle does not get the group): the CLI-only
    Mac download falls back to `dev` keys. That needs an owner decision before
    release.
  - G9 failing: it uses only the operations G6 checks, so a failure is a bug
    in Tasks 7 or 14, fixed before the umbrella PR. No fallback design.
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
- **G9:** on a second Mac after Migration Assistant, Mac to Mac (a second macOS
  user is only a dry run, not G9),
  the recovery phrase unlocks the copied database, and the app and the CLI read
  the key unlock made with no prompt. Manual, in Task 18.

All four are also in spec §5.3's gate list.

## Owner decisions / visible changes

Decided 2026-12-12, ask #1227: each as recommended (spec §12.1, §13):

- **O1 (Task 1, 17).** Headless **Linux** hosts: new workspaces stay
  **plaintext** (a key file beside the database protects nothing). Spec §11
  assumed no Linux binary.
- **O2 (Task 8, 17).** The CLI-only Mac download becomes a `Watchtower CLI.app`
  bundle (the only way a headless Mac gets a Mac-bound key). The headless guide
  changes.
- **O3 (Task 8).** `Contents/MacOS/watchtower` stays as a compatibility
  symlink, so `install.sh` links survive updates. If G7 fails, they break once.
- **O6 (Task 17).** The raw `cache_size` numbers go on the board and only the
  verdict and sizes into the feature note (spec §10 said "in the plan"; the
  house rule keeps install-derived numbers out of the repo).
- **O10 (Tasks 7, 11, 12, 14).** Only Go writes the Keychain; the Desktop runs
  the CLI to unlock (recommended, spec §12.1).
- **O7 (Tasks 15b, 17).** Recommended (b): new installs get, besides the guide
  page, a Learn card and the Settings status line "Recovery phrase: not set up", a
  one-time Home card after onboarding: "Your Watchtower data is locked to this
  Mac. Create a recovery phrase so you can move it to a new Mac." with
  **Create Recovery Phrase…** and **Not Now** (dismissed once, never shown
  again for that key; a new key after Start fresh shows it once more, ask
  #1230). Task 15b builds it and tests show/dismiss/never-again. The Stage 3
  notice stays, reworded for the recovery phrase (spec §12 Q3).

Withdrawn with the transfer file: **O5** (transfer contents) and **O8**
(BACKUP-01 entry point for `db transfer import`). BACKUP-01 does not change.

Also decided, same ask:

- **O4 (Tasks 5, 7).** Refused under a coding agent, like `db shell --write`:
  `db key recovery create` (prints a secret), `db key recovery unlock` and
  `db start-fresh` (owner decision), and also `db key recovery forget`
  (recommended: an agent silently deleting the owner's only way to a new Mac
  is destructive). Spec §5.7 now lists all four.
- **O9 (Task 7).** `dbkey.recovery` is **kept** after a successful unlock
  (recommended): the phrase keeps working with older copies of the folder
  anyway, so deleting the file would remove the insurance without retiring
  the phrase. The success text suggests making a new phrase or forgetting it
  once the move is done.

Visible changes:

- **V1.** New top-level screen **"Watchtower can't unlock its database on this
  Mac."**, in the main window where `AmbiguousWorkspaceView` shows. Variants:
  - key missing, recovery file ready: **Enter recovery phrase…**, Start fresh,
    Quit;
  - key missing, no recovery file / a damaged one / one from another
    database: text saying which and how to make one on the old Mac, Start
    fresh, Check Again, Quit;
  - wrong key: Start fresh, Check Again, Quit;
  - "locked to the signed app": Quit only;
  - "key not available yet": Try Again, Quit;
  - "couldn't read its key": Try Again, Report a Problem…, Quit.
- **V2.** **Start fresh** confirm alert. Files (with `dbkey.recovery`) are
  renamed `.unreadable-<date>`, never deleted.
- **V3.** **Settings → System → Database** (new section in the existing System
  pane, between Workspace and AI): the status line, the recovery line
  ("not set up", "set up on <date>", "damaged", "belongs to another
  database", "restored on this Mac on <date>"), **Prepare to move to a new
  Mac…** and **Forget Recovery Phrase…** (with its confirm alert). The
  Prepare sheet: intro (Migration Assistant, the phone re-pairs, not from Time
  Machine, the insurance use, the warning, Replace wording), working, the
  phrase shown once with Copy, error.
- **V4.** **Enter recovery phrase** sheet over V1: the phrase field, working,
  the error sentence with the text kept, and Done ("Unlocked. Your accounts
  keep working. Pair your iPhone again …"). Onboarding does not change: no
  import link, no phrase at setup.
- **V5.** CLI: `db key status [--json]` (with the recovery line), `db shell`,
  `db key recovery create|forget|unlock`, `db start-fresh`. Key error
  sentences on every command.
- **V6.** A repo-built or ad-hoc CLI or app is refused on an installed app's
  database.
- **V7.** The release CLI zip contains `Watchtower CLI.app`.
- **V8.** New installs are encrypted. `sqlite3` no longer opens their database.
  Existing installs are unchanged until Stage 3.
- **V9.** After a move, the iPhone pairs again (the hub's keys stay on the old
  Mac); accounts keep working.
- **V10.** A one-time Home card on a new Stage 2 install (O7 (b), §8.1): "Your
  Watchtower data is locked to this Mac. Create a recovery phrase so you can
  move it to a new Mac." **Create Recovery Phrase…** (opens Settings → System
  → Database with the Prepare sheet) and **Not Now** (never again for this
  key; after Start fresh the new key shows it once more).
- **V11.** `db key status` lists other Watchtower keys in this Mac's Keychain
  (count, and how many belong to a database set aside here). v1 has no command
  that deletes them (spec §11).

## Docs that change

- `docs/features/`: `db-encryption.md`, `README.md`, `tray-daemon-lifecycle.md`,
  `go-hub.md`, `revoke-purge.md`, `files-outside-db.md`,
  `time-machine-exclusion.md` (one line each under Entry points and Not
  covered).
- `docs/guide/`: `concepts/privacy.md`, `reference/cli.md`,
  `reference/settings.md`, `features/headless-host.md`, `features/home.md`,
  `troubleshooting/database-cannot-be-unlocked.md` (new),
  `troubleshooting/README.md`, `README.md`.
- `CLAUDE.md` (one sentence on `db shell`).
- `docs/inventory/`: no change (BACKUP-01 stays as is).
