# Database encryption, Stage 3 — one-time encryption of existing installs (board #603, target #1279)

**Spec:** `docs/superpowers/specs/2026-10-21-db-encryption-design.md` §6 (all of it, with the
2026-12-14 Stage 3 revision: §6.1–6.6), §8.1 (the Stage 3 note and additions), §9, §10 (Stage 3),
§12.2 (O11–O16), §13 (R1–R13). Approved: the spec and O1–O10 (ask #483, ask #1227); **the Stage 3
revision with O11–O16 decided as recommended, (a), and R1–R13 accepted (ask #1282, no comments).** No
task waits on an owner answer; the plan builds the (a) branch of every question. Stage 2 as built:
`docs/features/db-encryption.md` ("Seams Stage 3 needs"). Mockups:
`docs/design/mockups/db-encryption-stage3/index.html` (on this branch).

Goal: an existing plaintext install is encrypted once, at a Desktop launch, with the Mac-bound key of
Stage 2: `watchtower.db`, then `agentlog.db`, through `sqlcipher_export`, verified, swapped in
atomically and crash-safe at every step, with a swap back when the key is lost mid-way. Plaintext
copies beside the database are listed and can be deleted. The six items parked during Stage 2 are
folded in or dropped with a reason (below).

## Global Constraints

- **Hard ordering: #1286 before the launch step ships (spec §6, §13).** Stage 2's measurement missed
  the `cache_size` bar (inbox-mentions and linkscan about 1.4×, channel stats about 2.9× slower at
  64 MiB). The Stage 3 launch step — Task 9's wiring of `db encrypt` into `migrateCompactOpen` and
  Task 10's done notice — ships in **no release** before board target #1286 (incremental scans plus a
  channel-stats rewrite; done = ≤ 1.2× plaintext at 64 MiB) is merged into main. The Go engine and
  commands (Tasks 1–7) and the Desktop core (Task 8) may merge earlier; the branch that carries Tasks
  9–10 merges into main only after #1286, and the controller checks this before the PR. #1286 has its
  own plan; this plan does not plan it.
  **Consequence, stated plainly:** Stage 2 and Stage 3 reach main in **one** umbrella PR
  (`feature/1275-db-encryption` into main; the owner chose one PR for both, "Сначала этап 3", ask
  #1266). So that umbrella PR waits for #1286, and Stage 2 (encrypted new installs) waits with it.
  This is accepted as a consequence; there is no feature flag to ship one stage without the other.

- **Inner loop only, per task.** Go: `go test ./internal/<pkg>` for the touched packages (plus any a
  task names) and `make lint-diff`. Swift: `make test-swift FILTER=<Class>` (a regex alternation works),
  `make lint-swift`. Scripts: `bash scripts/tests/<test>.sh`. No `-count=1` by reflex, no unfiltered
  `swift test`, no `go test ./...` inside a task. The full gate runs once per phase and once in Task 17,
  by the controller (CLAUDE.md "Agent-driven runs").
- **Never the live install.** Every check runs on `t.TempDir()` workspaces, fixtures, or a scratch
  workspace (`--workspace stage3-check-<n>`) on a signed scratch build (Task 16). Nothing touches
  `~/Library/Application Support/Watchtower`, the live database or any `.env` file. Task 13's run on a
  copy of a real install copies the file read-only first and works on the copy only; its numbers go to
  the board, never the repo (O6 (a), public repo hygiene).
- **Plaintext tests stay plaintext.** `internal/*` tests install no key source; a test that needs a
  key builds a `dbkey.Store` on `internal/dbkey/dbkeytest` and a fixed test key. `cmd` tests use
  `withTestKeyStore(t, store)` and never `t.Parallel()` with it (Stage 2 Global Constraints).
- **Linux.** Every Go test passes on Linux too. The swap has a Linux implementation
  (`renameat2(RENAME_EXCHANGE)`), so the engine's tests run there; only `Capability()`-driven behaviour
  (`no_keychain`) differs, and the Linux CI step pins it (Task 15).
- **The Keychain is never asked to prompt** (Stage 2's rule stands): Stage 3 calls only
  `dbkey.Store` methods, never a `SecItem*` of its own.
- **Only Go writes key files and the database files** (O10 (a)). The Desktop runs the CLI for the
  step, the copies list and the delete; it reads the sidecar and the files' headers only.
- **Every failure has a named exit and a test** (spec §6.6). A caller never maps an unknown error to
  key loss; only `ErrKeyMissing`/`ErrWrongKey` (and O15's `damaged`, if approved) lead to Start fresh,
  and Stage 3's unfinished-sidecar state never does (R9).
- **Behavior inventory.** Read `docs/inventory/backup.md` (BACKUP-01: no new entry point — `db migrate`
  applies the exclusion right before the step), `docs/inventory/diagnostics.md` (DIAG-01: unchanged;
  O15's `damaged` would add one `key (<code>)` value in the existing shape, and that task re-reads the
  entry), `docs/inventory/workbench.md` (PROJ-13: Task 7 adds a supporting guard; the text already
  says "nothing on stdout or stderr") and `docs/inventory/search-indexes.md` (SEARCHIDX-01: the export
  copies the FTS tables as they are; `VerifyCopy` and the rowid test cover it). No guard test is
  weakened, renamed or split. A task that finds it must change one stops and the controller asks the
  owner.
- **Pinned JSON stays.** `db compact`, `db key status`, `db start-fresh` and the recovery commands keep
  every key. New commands get new keys, pinned by goldens under `cmd/testdata/` that the Swift side
  decodes (the Stage 2 `recovery_answers` pattern).
- **Processes.** Tests that spawn processes (the two-process lock race, the "opened before the swap"
  holder, CLI stubs) kill and wait for their process group in `t.Cleanup` / `tearDown`, on the failure
  path too. Packages that create git repositories already call `gittest.DisableBackgroundGit()`.
- **Swift.** Read "Swift / Desktop conventions" in `docs/review/review-rules.md` and
  `docs/design/desktop-style-guide.md`. Pure logic in `WatchtowerCore`/`Tests/Core`; views from the
  DesignKit; state that must outlive a view (the done notice, a running delete) in a center owned by
  `AppState`. Each new state gets its DesignShot (mockup §7) and the implementer looks at it before
  hand-back.
- **Review checklist** for every implementer: `docs/review/review-rules.md` §§ Go conventions and
  Swift / Desktop conventions, plus this section; self-review before hand-back.
- **No goose migration.** `db_maintenance` is key/value (new keys `encrypt_failures`,
  `encrypt_failures_version`); `schema.sql` does not change.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never delete
  `WatchtowerDesktop/.build`; a new worktree copies main's with `cp -c`.

## Screens, mockups and shots

Every Stage 3 screen and state, its section in
`docs/design/mockups/db-encryption-stage3/index.html` (this branch), its DesignShot (registered in
`WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`, light and dark), the task that builds it
and the one prominent button (desktop style guide: at most one `.kitPrimary` action per screen; in a
confirm, Cancel is the default). The implementer renders each shot with `make desktop-shots` and
compares it with its mockup section before hand-back.

| State | Mockup § | DesignShot | Task | Prominent |
|---|---|---|---|---|
| Splash, encrypting (< 15 s) | 1a | `launch-encrypting` | 9 | — (no button) |
| Splash with Skip for now | 1b | `launch-encrypting-skip` | 9 | Skip for now (the only button) |
| Notice: disk | 2a | `encrypt-notice-disk` | 9 | — (dismiss only) |
| Notice: in use | 2b | `encrypt-notice-in-use` | 9 | — |
| Notice: failed | 2c | `encrypt-notice-failed` | 9 | — |
| Notice: gave up | 2d | `encrypt-notice-gave-up` | 9 | — |
| Notice: no atomic swap | 2e | `encrypt-notice-unsupported-fs` | 9 | — |
| Done notice | 3a | `encrypt-done` | 10 | Prepare to move to a new Mac… |
| Done notice with plaintext copies | 3b | `encrypt-done-copies` | 10 | Prepare to move to a new Mac… (Delete N plaintext backups… plain) |
| Delete confirm | 3c | `encrypt-done-copies-confirm` | 10 | Cancel (default); Delete destructive |
| Delete refused | 3d | `encrypt-done-copies-refused` | 10 | Prepare to move to a new Mac… |
| Key screen, unfinished sidecar | 4 | `key-screen-unfinished-sidecar` | 9 | Try Again |
| Swapped, transient key failure | 4b-0 | `key-screen-swapped-transient` | 9 | Try Again |
| Swapped, permanent key failure | 4b-1 | `key-screen-swapped-restore` | 9 | Try Again (Restore Unencrypted Copy… plain) |
| Restore confirm | 4b-2 | `key-screen-restore-confirm` | 9 | Cancel (default) |
| Restoring | 4b-3 | `key-screen-restoring` | 9 | — (all disabled) |
| Restore refused: copy damaged | 4b-4 | `key-screen-restore-damaged` | 9 | Try Again |
| Restore refused: key unavailable (and `in_use`) | 4b-5 | `key-screen-restore-key-unavailable` | 9 | Try Again |
| Key screen, damaged database | 5 | `key-screen-damaged` | 12 | Report a Problem… |
| Settings, key does not load | 6a | `settings-database-key-unreadable` | 11 | — (Prepare hidden) |
| Settings, recovery file unreadable | 6b | `settings-database-recovery-unreadable` | 11 | none prominent (Settings rows, as Stage 2) |
| Prepare sheet, command cannot run | 6c | `prepare-sheet-cli-error` | 11 | Close |

## Decisions fixed by this plan

These are the spec's R1–R13 (§13), written here as the tasks use them; all accepted by the owner with
the spec (ask #1282).

1. **The key comes from the workspace's files (R1).** `dbkey.json` → `Store.Existing`; else
   `dbkey.json.pending` → `Store.Resume` (new); else `Store.Mint`, only when `Capability()` is `mac`
   (R8). `Pending.Commit` is idempotent. `Store.Existing` itself promotes a pending key that loads when
   an encrypted `watchtower.db` has no sidecar: the Stage 2 plan's "a concurrent `ForNew` promoting the
   pending file early is harmless" re-check, made true for every opener.
2. **Openers re-read the header per connection (R2).** `internal/db`'s connector classifies the file
   on every `Connect`, so a pool opened plaintext keys its connections once the file is encrypted;
   `SQLITE_NOTADB` on an unkeyed connection re-classifies and retries once.
3. **The retire (R3).** After the swap, `Commit`, and `db.VerifyKey`, the source connection (still
   holding SQLite's EXCLUSIVE lock on the old inode, now named `<file>.encrypting`) zeroes page 1 and
   truncates to one page, fsyncs, closes, then the file is unlinked. After a crash between swap and retire,
   the step swaps back only on positive proof (a loaded key fails `VerifyKey`, or no sidecar and no
   pending file); any key-load error leaves the files and retries next launch.
4. **The copy carries its record, and its WAL is gone before the swap (R4).**
5. **SIGTERM is held from the swap to the end of that file (R5).**
6. **No atomic swap → `unsupported_fs` (R6).** `fsutil.SwapFiles` returns `fsutil.ErrSwapUnsupported`.
7. **One run at a time (R7):** flock `<workspace>/dbencrypt.lock`, non-blocking → `busy`.
8. **Disk rule over the due files (R10); `journal_mode=WAL` restored after an abort (R11).**
9. **The plaintext-copies rule (R12)** (spec §9).
10a. **The way back (R13, spec §6.3.1).** In the swapped state, once the key is proven to fail for
    good (missing, wrong, or no key file; under the lock, right before the swap-back, with no connection
    holding F), the owner can restore the unencrypted copy (`db encrypt --restore-plaintext`, Desktop **Restore Unencrypted Copy…**): quick_check, a
    `dbencrypt.restore` marker, swap back, the encrypted file and (with no encrypted file left) the
    sidecar set aside as `.unreadable-<stamp>`, never deleted; not retried under this CLI version
    (`skipped: restored`). `db start-fresh` refuses the swapped state (`encryption_unfinished`). The
    Desktop shows the R9 variant there whatever the key error.
10. **Exit codes of `db encrypt`:** 0 encrypted / `not_due` / `no_keychain`; 1 any error (export,
    verify, swap, key errors, `gave_up`); 2 `disk`; 3 `daemon_running`; 4 `interrupted`; 5 `in_use`;
    6 `busy`; 7 `unsupported_fs`. With `--json` the result is the last stdout line on every outcome.

## Parked Stage 2 items (brief items 1–6)

Each was checked against the code on `feature/1279-stage3` (base `21f829e73`).

1. **Home card records a key it did not mint on an onboarding re-run** — real:
   `RecoveryPhraseCardMemory.record` takes any `mac` sidecar whose id differs from the stored one, so
   a re-run of onboarding on a Stage 3-encrypted install makes the Stage 3 key eligible and shows the
   card (`AppState+RecoveryPhraseCard.swift` `recordRecoveryPhraseCardKey`). → Task 11 (no spec text
   changes; §8.1 already says "a `mac` sidecar made at onboarding").
2. **A new `watchtower.db` beside an old plaintext `agentlog.db` leaves `agentlog.db` plaintext** —
   real: `sidecarKeyFor` keys only a new `agentlog.db`; an existing plaintext one opens plaintext
   forever. → Task 4: the step is due on it and encrypts it with the existing sidecar's key (R8).
3. **Final-review minors m6–m12:**
   - m6 (start-fresh `--json` golden) — real: `cmd/testdata/recovery_answers/` pins the recovery
     commands, nothing pins `db start-fresh --json`, which the Desktop decodes
     (`DatabaseStartFreshResult`). → Task 7 (Go goldens) + Task 11 (Swift decode test).
   - m7 (`SQLITE_NOTADB` vs a corrupt file) — real: `wrongKeyError` maps every `SQLITE_NOTADB` on a
     keyed connection to `ErrWrongKey`, and `dbfile.Classify` calls any non-SQLite non-empty file
     encrypted, so a damaged file reads as a wrong key. → O15, Task 12.
   - m8–m10 — real: Settings → Database shows "Encrypted · the key stays on this Mac" and silently
     hides Prepare when a `mac` key does not load (`DatabaseSettingsModel`); a recovery command that
     cannot run shows the system's raw text (`DatabaseRecoveryCenter.create`/`startForget`,
     `.launch(error.localizedDescription)`); a recovery file that exists but cannot be read is
     `.corrupt`, "damaged — make a new one" (`DatabaseRecoveryFile.inspect`). → O16, Task 11.
   - m11 (the access group recorded in the sidecar) — **dropped**: v1 has one group (G1 passed; the
     shared-group fallback was never needed), so no state today is mis-reported for want of it, and
     adding a field changes the sidecar format both sides pin. It comes back with a second group.
   - m12 (test gaps) — the final review's list is not in the repo; the gaps it named alongside m6–m10
     are covered by those items' tests here. Nothing else is itemised (report: unresolved detail).
   - Nits S9–S15 — skipped, as the brief says; none was met while planning.
4. **Codex `PreToolUse` prints "ask guard skipped: …" on stderr on a key failure** —
   real: `runCodexAskGuardHook` passes `stderr` into `readCodexHook` → `codexHookRow`. PROJ-13 already
   says the `PreToolUse` guard "prints nothing on stdout or stderr" on such a failure and that "the
   never-traps rules above hold unchanged" for Codex, so matching Claude is compliance, not a contract
   change: Task 7, plus a supporting guard and an inventory changelog line (§13 row).
5. **The daemon's stop hint hardcodes `launchctl kickstart gui/<uid>/…`** — real (`daemonKeyStopHint`,
   `cmd/sync.go`), while `internal/service/launchd.go` bootstraps into `user/<uid>` with no console
   login. → O14, Task 7.
6. **`service install` does nothing for a loaded but stopped agent** — real (`installLaunchd`: "Loaded
   with this plist already: nothing to do"). → O14 (a), Task 7.

## Lanes and phases

| Lane | Tasks | Kind |
|---|---|---|
| A — key and openers (Go) | 1, 2 | Go |
| B — engine (Go) | 3 → 4 → 4b; 5 (after 3) | Go |
| C — commands (Go) | 6 (after 1, 4, 4b, 5); 7 | Go |
| D — Desktop | 8 (after 6) → 9 → 10; 11 (after 7); 12 (after 2, 9; O15) | Swift, Go |
| — | 13 (after 6), 14 docs (after 6–12, 16), 15 CI (after 3–6), 16 manual (after 9, 10, 11), 17 gate | controller and agents |

Dependencies:

- Task 1: none. Task 2: none. Task 3: none. Task 7: none.
- Task 4: Depends on: Task 1, Task 2, Task 3. Task 4b: Depends on: Task 4. Task 5: Depends on: Task 3.
- Task 6: Depends on: Task 1, Task 4, Task 4b, Task 5.
- Task 8: Depends on: Task 6 (the goldens). Task 9: Depends on: Task 8. Task 10: Depends on: Task 9.
- Task 11: Depends on: Task 7 (the start-fresh goldens).
- Task 12: Depends on: Task 2, Task 9.
- Task 13: Depends on: Task 6. Task 15: Depends on: Task 3, Task 4, Task 5, Task 6.
- Task 16: Depends on: Task 9, Task 10, Task 11, Task 12.
- Task 14: Depends on: Task 6 to Task 13, Task 16. Task 17: every other task.

Phases (at most three implementers at a time; `bash scripts/dev-health.sh` before each phase, stop on
`HEALTH: overloaded`; each lane in its own worktree and branch, merged by the controller into
`feature/1279-stage3`):

- **P1** = 1, 2, 3 in parallel; then 7 and 5.
- **P2** = 4 → 4b → 6; 15 once 6 is merged. 13 after 6 (controller, owner present for the copy).
- **P3** = 8 → 9 → 10; 11 beside them; 12 after 9.
- **P4** = 16 (manual), then 14 (docs), then 17.

---

## Task 1: `internal/dbkey` — resume a pending key, idempotent commit, openers heal the sidecar

Depends on: none.

Files: `internal/dbkey/store.go`, `internal/dbkey/store_test.go` (or a new
`internal/dbkey/stage3_test.go`), `internal/dbkey/export_test.go` if a seam is needed.

Interfaces:

- `func (s *Store) Resume(dir string) (*Pending, error)` — under `dbkey.lock`:
  - a `dbkey.json` exists → `fs.ErrExist` (the caller uses `Existing`);
  - no pending file → `fs.ErrNotExist` (the caller mints);
  - a torn pending file → dropped (as `recoverOrMint` does), then `fs.ErrNotExist`;
  - a pending key that loads → `*Pending` for it, **not** committed;
  - a pending key that is gone (`ErrKeyMissing`) and no encrypted database → leftovers deleted and the
    pending file removed (`dropPending`), then `fs.ErrNotExist`;
  - gone, with an encrypted database → `ErrKeyMissing`; any other error (`ErrLocked`,
    `ErrNoEntitlement`, `ErrKeychain`) as is, nothing deleted.
- `func (p *Pending) Commit() error` — unchanged on the normal path; when the pending file is absent
  and `dbkey.json` names `p`'s key id it returns nil (another process promoted it); absent with any
  other sidecar → an error naming both ids.
- `func (s *Store) DropPending(dir string, keyID string) error` — the rollback's clear (Task 4): under
  the lock, when `dbkey.json.pending` names `keyID` and no `dbkey.json` exists, deletes its SE key and
  item (ignoring `ErrKeyMissing`) and the pending file; refuses while an encrypted `watchtower.db` or
  `agentlog.db` exists (the same guard as `dropPending`).
- `Store.Existing(dir)` — new branch: no `dbkey.json`, a `dbkey.json.pending` present, and
  `dbfile.Classify(dir/watchtower.db)` is `Encrypted` → take the lock, re-read, load the pending key,
  `Commit`, return it. Any failure keeps today's `ErrKeyMissing` wording, wrapping the cause. The doc
  comment's "takes no lock and never creates anything" becomes "takes the lock only to finish a
  pending sidecar beside an encrypted database".

Tests (package `dbkey_test`, on `dbkeytest.FakeKeychain`; all run on Linux):

- `TestResume_States`, one sub-test each → expected:
  - sidecar present → `fs.ErrExist`, no Keychain call;
  - nothing → `fs.ErrNotExist`, nothing written;
  - torn pending → `fs.ErrNotExist`, the pending file gone;
  - pending whose key loads → the same key bytes as minted, pending file still there, `dbkey.json` absent;
  - pending, key gone, plaintext `watchtower.db` → `fs.ErrNotExist`, SE key and item deleted, pending gone;
  - pending, key gone, encrypted `watchtower.db` → `ErrKeyMissing`, nothing deleted;
  - pending, `GetWrapped` `ErrLocked` → `ErrLocked`, nothing deleted;
  - pending `mac` on `dbkeytest.NoEntitlement()` → `ErrNoEntitlement`, no `dev` key minted.
- `TestCommit_IdempotentWhenPromoted`: Mint, promote through `ForNew`, then `Commit` → nil, sidecar unchanged.
- `TestCommit_OtherSidecarIsAnError`: Mint, replace `dbkey.json` with another id → error naming both ids.
- `TestExisting_PromotesPendingBesideEncryptedDB`: Mint (no commit), an encrypted-header
  `watchtower.db` → key returned, `dbkey.json` now present, pending gone.
- `TestExisting_PendingBesidePlaintextStaysMissing`: same with a plaintext `watchtower.db` →
  `ErrKeyMissing`, pending untouched (Stage 3 is mid-run there).
- `TestExisting_PendingKeyGoneStaysMissing`: pending whose key was `Wipe`d, encrypted file →
  `ErrKeyMissing`, nothing deleted.
- `TestDropPending_RefusesBesideEncryptedFile` and `TestDropPending_ClearsLeftovers`.
- `TestResume_TwoRacersOneKey`: two goroutines with separate stores `Resume` the same pending → equal
  keys, no `CreateSEKey` call.

Commands: `go test ./internal/dbkey/...`, `make lint-diff`.
Contracts: `Resume`, `DropPending` and `Commit`'s idempotence are used by Task 4.

## Task 2: `internal/db` — the header decides per connection (R2)

Depends on: none.

Files: `internal/db/keying.go`, `internal/db/db.go` (the openers' connector construction),
`internal/db/keying_test.go` (or `internal/db/keying_reclassify_test.go`).

Interfaces:

- `func headerConnector(c *sqlcipher.Connector, path string, create bool) driver.Connector` (unexported):
  on each `Connect` it runs `dbfile.Classify(path)`; `Plaintext` (or `Absent` without create) → the
  unkeyed base; `Encrypted` → `Key` from the current key source's `Existing(dir)` (`ErrNoKeySource`
  without one), through `keyedConnector`. An unkeyed connection that fails with `SQLITE_NOTADB`
  classifies again and, if the file is now `Encrypted`, retries once keyed.
- `Open`, `OpenExisting*`, `OpenReadOnly` and `OpenSidecar(…, Keyed())` build their pools on it.
  `keyFor`'s open-time decision stays for what it decides at open (the creating `ForNew` call, the
  `ErrNoKeySource` refusal).
- **The cache budget follows the connection (plan review of ask #1286, spec §6.4).** The cheap fix
  rather than a warning only: `SetCacheBudget` records the budget on every file handle, plaintext ones
  included (today it returns early when `!db.keyed`); `pragmaConnector.Connect` applies the cache pragma
  only to a connection `headerConnector` opened **keyed** (the conn it returns carries `keyed bool`,
  read through a small `keyedConn` interface); a plaintext connection runs no cache pragma, exactly as
  today (Stage 2's "plaintext keeps today's sizes" holds). The cache decision is made **per
  connection** from that connection's own `keyed` flag, never from `(*DB).Keyed()`.
- **`(*DB).Keyed()` becomes a monotonic latch (plan review of ask #1288):** "the handle opened its
  file keyed, or one of its connections has opened keyed since; once true it stays true". The field
  `db.keyed bool` becomes an `atomic.Bool` on the connector (set at open by `pingKeyed` /
  `openExistingWith` as today, and by `headerConnector` on the first keyed `Connect`; never cleared),
  because it is now written from connection goroutines. Its first false→true flip by a `Connect`
  (`CompareAndSwap`) is what logs, once per handle, through `slog` (the logger every process already
  routes): "The database is encrypted now; new connections use its key and the encrypted cache size."
  with the path and the budget. It never depends on which connection opened last.
- **Every user of the flag today** (`rg -n '\.Keyed\(\)'` and the `keyed` field, on base `21f829e73`),
  and why the latch is safe for each:
  - `internal/db/cache.go` `SetCacheBudget` — reads `db.keyed` to skip a plaintext handle. Task 2
    removes that early return (the budget is recorded on every handle; the pragma is chosen per
    connection), so the cache no longer reads the flag at all: nothing can depend on connection order.
  - `internal/db/keying.go` `pingKeyed` and `internal/db/db.go` `openExistingWith` — they **set** the
    flag at open; unchanged except that they set the latch.
  - `internal/sqlcipher/cmd/interop/main.go` (the Go↔Swift interop helper) — reports `keyed` right
    after `db.Open` and closes the handle; a fresh handle, so the latch equals today's answer.
  - Tests only, asserting right after an open: `cmd/sync_key_test.go`, `cmd/db_key_recovery_test.go`,
    `cmd/sync_cache_test.go`, `cmd/key_openers_test.go`, `cmd/keystore_test_helpers_test.go`,
    `internal/db/keying_test.go`, `internal/db/keying_workspace_test.go`, `internal/db/cache_test.go`
    — same answer as today on a fresh handle.
  - The only case where the latch and the file disagree is a handle whose file Stage 3's restore
    (Task 4b) turns plaintext again: `Keyed()` stays true while new connections open plaintext. No
    production code decides anything from `Keyed()` after open, and the cache pragma follows the
    connection, so the stale `true` is harmless; the doc comment says so.
  - `db.Keyed()` the **`SidecarOption`** (`internal/agentlogdb/db.go`) is a different symbol (it asks
    `OpenSidecar` to key the file) and does not change.
- `:memory:` and the test clones are untouched.

Tests:

- `TestOpen_KeysNewConnectionsAfterEncryption`: open a plaintext file with `Open` on a test key source,
  close its idle connection (`SetConnMaxIdleTime` seam or `db.SetMaxIdleConns(0)`), replace the file
  with an encrypted export of it (`ExportEncrypted` + rename), query again → succeeds and returns the
  same rows.
- `TestOpenExisting_KeysNewConnectionsAfterEncryption`: the same through `OpenExisting` (the hooks' and
  `watchtower mcp`'s opener).
- `TestOpenSidecar_KeysNewConnectionsAfterEncryption`: the same for a keyed `agentlog.db`.
- `TestHeaderConnector_NotADBRetriesOnce`: a Classify seam returns plaintext, the file is encrypted →
  one retry keyed, success; a file that is neither → the original `SQLITE_NOTADB`, no loop.
- `TestHeaderConnector_NoKeySourceStillRefuses`: encrypted file, no source → `ErrNoKeySource`.
- `TestHeaderConnector_PlaintextStaysUnkeyed`: no key-source call is made for a plaintext file
  (a counting fake source).
- `TestCacheBudget_AppliedToKeyedConnectionsOfAPlaintextHandle`: `Open` a plaintext file (budget
  `CacheCommand` recorded), encrypt it underneath, force a new connection → `PRAGMA cache_size` on it
  reads `-65536`; a second plaintext handle on another plaintext file still reads the engine default
  (`-2000`); a `CacheDaemon` handle gets the size-based budget.
- `TestCacheBudget_PlaintextConnectionsUnchanged`: on a plaintext handle no connection runs a cache
  pragma (a counting seam), the existing `cache_test.go` expectations unchanged.
- `TestKeyed_LatchIsMonotonic`: a plaintext-opened handle reads `Keyed() == false`; the file is
  encrypted underneath and a new connection opens keyed → `true`; the file is swapped back to plaintext
  (a restore) and another connection opens plaintext → still `true`; a handle opened keyed is `true`
  from the start. Run with `-race` (the latch is written from `Connect`).
- `TestSetCacheBudget_DoesNotReadKeyed`: the budget set on a plaintext handle is recorded and the next
  keyed connection gets it whatever the order of keyed and plaintext connections before it (a seam
  alternates the file's state between connections).
- `TestHeaderConnector_LogsOncePerHandleWhenEncrypted`: a captured `slog` handler; two new keyed
  connections of one plaintext-opened handle → exactly one line, naming the path; a handle opened
  keyed → no line.
- The existing `TestKeyedConnector_WrongKeyFailsAtConnect`, `cache_test.go` and the off-darwin tests
  pass unchanged.

Commands: `go test ./internal/db -run 'Keyed|Keying|Header|OffDarwin|OpenExisting|OpenSidecar|Cache'`, then
`go test ./internal/db`, `go test ./cmd -run 'Key|Cache'` (the `cmd` tests that assert `Keyed()`), once
`go test -race ./internal/db -run 'Keyed|Header|Cache'`, `make lint-diff`.
Contracts: every opener; Task 4's "process that opened before the swap" test relies on it.

## Task 3: the atomic swap and the crash-state reader

Depends on: none.

Files:

- `internal/fsutil/swap.go` (doc, `ErrSwapUnsupported`), `swap_darwin.go`
  (`unix.RenameatxNp(…, unix.RENAME_SWAP)`), `swap_linux.go` (`unix.Renameat2(…, unix.RENAME_EXCHANGE)`),
  `swap_other.go` (`ErrSwapUnsupported`), `swap_test.go`.
- `internal/dbencrypt/state.go` (new package), `state_test.go`.

Interfaces:

- `func SwapFiles(a, b string) error` — atomic exchange of two names in one directory, then `fsync` of
  the directory. `ENOTSUP`/`EINVAL`/`ENOSYS` wrap `ErrSwapUnsupported`.
- `package dbencrypt`:
  - `const SuffixEncrypting = ".encrypting"`, `const LockFile = "dbencrypt.lock"`;
    `var Files = []string{"watchtower.db", "agentlog.db"}`.
  - `type FileState struct { Name string; Main dbfile.State; Temp dbfile.State; TempPlain bool }`.
  - `type Action int` with `ActionNone`, `ActionEncrypt` (plaintext, no temp), `ActionCleanThenEncrypt`
    (plaintext + temp), `ActionRetire` (encrypted + plaintext temp), `ActionCleanTemp` (encrypted + a
    temp that is not plaintext).
  - `func Inspect(dir string) ([]FileState, error)` and `func (f FileState) Action() Action` — reads
    headers only (`dbfile.Classify`), never opens SQLite. `Main == Absent` → `ActionNone` (a missing
    `agentlog.db` is not due; a missing `watchtower.db` is not due either — a fresh install).
  - `func Due(states []FileState, pendingSidecar bool) bool`.
  - `const RestoreMarker = "dbencrypt.restore"`; `type Restore struct { State, Version, Stamp string }`
    (`State` `restoring`|`restored`); `func ReadRestore(dir string) (*Restore, error)` (absent → nil;
    a torn file → an error naming it, never "absent"). `Inspect` reports it, and with a `restoring`
    marker `Action()` returns `ActionFinishRestore` for a file whose temp is encrypted beside a
    plaintext main (the encrypted copy is set aside by Task 4b, never cleaned as a leftover).

Tests:

- `TestSwapFiles_Exchanges` (contents swapped, both names exist throughout: a goroutine stat-ing both
  names in a loop never sees one missing), `TestSwapFiles_MissingSide` (error, nothing renamed),
  `TestSwapFiles_UnsupportedIsNamed` (a seam forcing `ENOTSUP` → `errors.Is(err, ErrSwapUnsupported)`).
- `TestInspect_Actions`, a table over every pair of (main, temp) states for both files → the action
  above; a zero-byte temp is `ActionCleanTemp` beside an encrypted main and `ActionCleanThenEncrypt`
  beside a plaintext one; a retired temp (one zeroed page) is `ActionCleanTemp`.
- `TestInspect_RestoringMarkerNeverCleans`: a `restoring` marker, plaintext main, encrypted temp →
  `ActionFinishRestore`, not `ActionCleanThenEncrypt`; `TestReadRestore_TornIsAnError`.
- `TestDue`: nothing due on an all-encrypted workspace with no temp and no pending; due with a pending
  sidecar beside an encrypted `watchtower.db` (spec §6.3's last row).

Commands: `go test ./internal/fsutil ./internal/dbencrypt`, `make lint-diff`.
Contracts: `SwapFiles` (Task 4), `Inspect`/`Action` (Tasks 4, 6).

## Task 4: `internal/dbencrypt` — the run

Depends on: Task 1, Task 2, Task 3. The failure cap is O12 (a), decided (ask #1282).

Files: `internal/dbencrypt/{encrypt.go,check.go,retire.go,record.go}` and tests;
`internal/db/compact.go` (export the maintenance helpers the copy needs: below).

Interfaces:

- `type Options struct { Store *dbkey.Store; Version string; Force bool; Phase func(string) }`
  (`Phase` gets `"encrypt"` before the first export; nil in tests that do not care).
- `type Check struct { Due bool; Reason string; Files []string; DBBytes, WALBytes, FreeDiskBytes,
  NeedsDiskBytes int64; DiskOK bool; Skipped string; Failures int; Swapped bool }` with JSON tags `due`, `reason`
  (`plaintext`, `leftover`, `""`), `files`, `db_bytes`, `wal_bytes`, `free_disk_bytes`,
  `needs_disk_bytes`, `disk_ok`, `skipped` (`no_keychain`, `gave_up`, `restored`), `failures`,
  `swapped`.
- `func CheckDir(dir string, opts Options) (Check, error)` — reads only (headers, sizes, `statfs`,
  `Capability()`, the failure keys through `db.OpenExisting` read-only on `watchtower.db`).
- `type Result struct { Encrypted bool; Files []string; KeyID string; Skipped, Reason, Error string;
  Bytes int64; DurationMS int64; Failures int; GaveUp bool; PlaintextCopies []Copy }`, JSON `encrypted`,
  `files`, `key_id`, `skipped`, `reason`, `error`, `bytes`, `duration_ms`, `failures`, `gave_up`,
  `plaintext_copies` (Task 5's `Copy`).
- `func Run(ctx context.Context, dir string, opts Options) (Result, error)`; sentinel errors
  `ErrBusy`, `ErrInUse`, `ErrDisk`, `ErrInterrupted`, `ErrUnsupportedFS`, `ErrNoKeychain`,
  `ErrGaveUp` (the command maps them to exits and `skipped`).
- In `internal/db`: `func WriteCopyRecord(ctx context.Context, c *sql.Conn) error` (writes
  `last_compacted_version` = the copy's max applied goose version and `compacted_at`, deletes
  `encrypt_failures*`, in one transaction; a copy without `db_maintenance` is an error) and
  `func CountEncryptFailure(d *DB, version string) (int, error)` / `EncryptGaveUp(q, version)`
  (the `countFailure`/`gaveUp` pair with the `encrypt_failures`/`encrypt_failures_version` keys, cap
  3). Seams for tests (package vars, no `t.Parallel` in their tests): `exportHook`, `afterSwapHook`,
  `beforeRetireHook`, `inUseBusy` (2 s), `swapFiles = fsutil.SwapFiles`.

Behaviour (spec §6.1–6.4):

1. `flock` `dir/dbencrypt.lock` non-blocking → `ErrBusy`.
2. `Inspect`; clean-ups first (`ActionCleanThenEncrypt`: remove `F.encrypting`, `-wal`, `-shm`;
   `ActionCleanTemp` likewise after the key is known to open `F`; `ActionRetire`: below).
3. Not due → `Result{Skipped: "not_due"}`. Gave up (O12) → `ErrGaveUp` unless `Force`.
   Swap probe: two empty files `dbencrypt.probe-a`/`-b` in `dir` are swapped and removed;
   `ErrSwapUnsupported` → `ErrUnsupportedFS` before any key or copy exists (spec §6.1: nothing written).
4. The key (spec §6.2 step 0): `Existing` / `Resume` / `Mint` (`Mint` only when `Capability()` is
   `KindMac`; else `ErrNoKeychain`, nothing written). The `*Pending` is kept for step 5.
5. Disk: `2 × Σ(db+wal)` over due files → `ErrDisk`.
6. Per due file, `watchtower.db` first:
   - one `*sql.Conn` from `db.OpenExistingRW(path, inUseBusy)` (plaintext: header) with
     `PRAGMA temp_store=FILE`; `wal_checkpoint(TRUNCATE)`; `journal_mode=DELETE` (busy/locked or a
     result other than `delete` → `ErrInUse`); `locking_mode=EXCLUSIVE`; `BEGIN IMMEDIATE; COMMIT`;
   - `db.ExportEncrypted(ctx, conn, F.encrypting, key)`; an `SQLITE_FULL` → `ErrDisk`;
   - open the copy keyed on its own connection (`sqlcipher.Connector`, `NoCheckpointOnClose` false),
     `db.VerifyCopy(ctx, conn, copyConn)`; for `watchtower.db` `db.WriteCopyRecord(copyConn)`;
     `journal_mode=WAL`; close the copy's pool; `fsync` the copy; assert no `F.encrypting-wal`/`-shm`;
   - **from here SIGTERM is held** (`ctx` is replaced by `context.WithoutCancel`, the cancel is
     remembered);
   - `swapFiles(F, F.encrypting)` (`ErrSwapUnsupported` before anything else for the first file →
     `ErrUnsupportedFS`; the copy is removed);
   - `watchtower.db`: `pending.Commit()` when minted or resumed; `db.VerifyKey(F, key)`;
   - retire: on the source conn's file (now at `F.encrypting`): `os.OpenFile` it, write one page of
     zeros at offset 0, truncate to the page size, `fsync`; close the source conn (releases the
     lock); `os.Remove(F.encrypting)`; `fsync` the directory;
   - a remembered SIGTERM ends the run here with `ErrInterrupted` (this file done).
7. After the last file: `Result.PlaintextCopies = FindCopies(dir)` (Task 5), `KeyID`, `Files`.

Abort rules: any error before the swap removes `F.encrypting` (and its `-wal`/`-shm`), sets
`journal_mode=WAL` back on the source when it was switched (a failure to do so is logged, the original
error returned), releases the lock and closes. Counted toward the cap (O12 (a)): errors from export,
verification, `WriteCopyRecord`, the swap (other than unsupported) and the retire; **not** counted:
busy, in use, disk, interrupted, unsupported, any `dbkey` error.

**Precedence (spec §6.2 step 0, §6.3):** step 0's key rules apply only when no file is in the
swapped state (F encrypted beside a plaintext `F.encrypting`); once one is, the refined §6.3 table
decides and step 0 is not consulted for that file.

`ActionRetire` on a re-run (spec §6.3, the swapped rows): the key (sidecar, else pending via
`Resume` + `Commit`); `db.VerifyKey(F, key)` passes → retire `F.encrypting`: it is opened as a
SQLite file with `locking_mode=EXCLUSIVE` and an empty write transaction (waiting up to `inUseBusy`,
so a process that was waiting on the crashed run's lock finishes or fails first), then zeroed,
truncated, closed and removed as in step 6. Known limit (feature note): a process that waited on the
crashed run's lock, then wrote into the old file and itself crashed mid-transaction would leave a hot
`watchtower.db-journal` beside the new file; three crashes in a row inside milliseconds, not handled
beyond this note. **Rollback only on positive proof:** a key
that loads and fails `db.VerifyKey(F, key)` with `db.ErrWrongKey`, or neither `dbkey.json` nor
`dbkey.json.pending` in `dir` → `swapFiles(F, F.encrypting)` back, remove the now encrypted
`F.encrypting`, for `watchtower.db` `Store.DropPending(dir, id)` when a pending file names the key;
then the run continues as a fresh one (the file is due). **Any key-load error** — `ErrKeyMissing`,
`ErrLocked`, `ErrKeychain`, `ErrNoEntitlement`, an unknown `OSStatus` — is not proof (the real Secure
Enclave status for a lost key is unverified, Decision 15): the files stay exactly as found, nothing is
written (no counter either), the run returns that error, and the next launch retries. `VerifyKey`
failing with anything other than `ErrWrongKey` (an I/O error) is treated the same way.

Tests (`internal/dbencrypt`, plaintext fixtures built by `db.Open` with no key source; a `dbkeytest`
store; every one runs on Linux):

- `TestRun_EncryptsBothFiles`: a migrated `watchtower.db` with rows in `messages`, `chat_messages`,
  `workbench_targets`, `memory_nodes`, and an `agentlog.db` → both encrypted (headers), `dbkey.json`
  present, no `*.encrypting*`, no pending, the data reads back keyed, `db_maintenance` has
  `last_compacted_version` = max goose version, `Result.Files` both, `KeyID` = sidecar's.
- `TestRun_PreservesRowids`: the `TestCompact_PreservesRowids` shape over `db.RowidTablesForTest`
  (export a list from `internal/db` if it is unexported) → every `(rowid, pk)` unchanged after the run.
- `TestRun_KeyOrigin`, table → expected:
  - no sidecar, `mac` capability → minted, committed after the swap (a `afterSwapHook` sees
    `dbkey.json.pending` and no `dbkey.json` at that moment);
  - existing `mac` sidecar + plaintext `agentlog.db` + encrypted `watchtower.db` → only
    `agentlog.db` exported, no `Mint`/`CreateSEKey` call (parked item 2);
  - existing `dev` sidecar + plaintext `agentlog.db` → encrypted with the dev key (R8);
  - no sidecar, dev capability (`dbkeytest.NoEntitlement()`) → `ErrNoKeychain`, the directory unchanged
    byte for byte;
  - `NewStore(nil)` (Linux, unsupported) → `ErrNoKeychain`, unchanged;
  - a sidecar whose key is missing → that `ErrKeyMissing`, nothing written.
- `TestRun_CrashStates`: for each stop point (`exportHook` after the export, after verify, `afterSwapHook`,
  before `Commit`, `beforeRetireHook` after zeroing, after unlink) the hook panics/returns an error
  that simulates a crash (the test then closes everything as a dead process would), then a second
  `Run` → expected: both files encrypted with the **first** key id (never a second mint: the fake
  counts one `CreateSEKey`), no leftovers, data intact.
- `TestRun_SwappedStateTable`, one sub-test per row of the refined §6.3 table after a swap (a crash at
  `afterSwapHook`: `watchtower.db` encrypted, `.encrypting` plaintext), each asserting the whole
  directory (names, headers, bytes of the plaintext) after the second `Run`:
  - key loads, `VerifyKey` passes → retired, committed, done;
  - key loads but is another key (the fake returns a different 32-byte key) → `ErrWrongKey` proof →
    rollback: `watchtower.db` plaintext with all rows, `.encrypting` gone, the pending file dropped,
    then a new key minted once and the file encrypted;
  - no `dbkey.json` and no pending file (both removed by the test) → rollback, then minted and encrypted;
  - `FakeKeychain.Wipe()` (`ErrKeyMissing` from the load) → **no rollback**: `ErrKeyMissing` returned,
    the directory byte-identical, no `CreateSEKey`, no counter;
  - `GetWrapped` fails `ErrLocked` → the same: nothing changed, `ErrLocked`;
  - an `*OSStatusError{-50}` (`ErrKeychain`) and an unknown status → the same, nothing changed;
  - `NoEntitlement()` store → the same, `ErrNoEntitlement`;
  - `VerifyKey` fails with an I/O error (seam) → nothing changed;
  - the same rows for `agentlog.db` (its sidecar from an earlier run) → the same outcomes, `watchtower.db`
    untouched.
- `TestRun_NeverRetiresWithoutVerifiedKey`: a counting seam on the retire; across every row of
  `TestRun_SwappedStateTable` and a `VerifyKey` seam that fails with each error class, the retire runs
  only in the row where the loaded key verifies against the swapped file, and the plaintext at
  `F.encrypting` is byte-identical after every other row.
- `TestRun_Step0BeforeSwap`, one sub-test per step 0 case with no swapped file: sidecar key fails to
  load → that error, nothing written; pending resumed; nothing → minted; and a workspace with a
  swapped file **and** a failing sidecar key → the table's row (no step 0 error path, no mint).
- `TestRun_RetireWithSidecarCommittedEarly`: another store's `Existing` promotes the pending file
  between swap and `Commit` (in `afterSwapHook`) → `Commit` is a no-op, the run completes.
- `TestRun_InUse`: a second connection (another process: the test re-execs itself through `TestMain`
  helper mode holding an open read transaction; the process group reaped in `t.Cleanup`) → `ErrInUse`
  within ~2 s, the file unchanged (bytes and `journal_mode` WAL), no `.encrypting`.
- `TestRun_OpenedBeforeTheSwap`: a helper process opens `watchtower.db` plaintext with `db.OpenExisting`
  (1 s busy) after the exclusive lock is held (signalled through `exportHook`) and tries an `INSERT`;
  after the run → the helper exited with an error (`file is not a database`), and the directory has
  no `watchtower.db-journal`, and `watchtower.db-wal`/`-shm` are only the new file's (opening the new
  file keyed passes `quick_check`).
- `TestRun_NoEncryptingWALLeft`: after the run (and after a crash at `afterSwapHook`) no
  `*.encrypting-wal`/`-shm` exists.
- `TestRun_Disk`: `db.SetFreeDiskBytesForTest` below the need → `ErrDisk`, nothing written; an export
  failing with `SQLITE_FULL` (seam) → `ErrDisk`, copy removed, `journal_mode` back to WAL.
- `TestRun_VerifyFailureNoSwap`: `exportHook` corrupts the copy (overwrites a page) → error, no swap,
  copy removed, source WAL restored, `encrypt_failures` = 1 under the version.
- `TestRun_FailureCapGivesUp` (O12 (a)): three failures under one version → `CheckDir` says
  `skipped: gave_up`, `Run` → `ErrGaveUp`; a new version → due again; `Force` runs anyway.
- `TestRun_NotCountedFailures`: busy, in use, disk, interrupted, unsupported, `ErrLocked` → the counter
  unchanged.
- `TestRun_InterruptDuringExport`: cancel `ctx` from `exportHook` → `ErrInterrupted`, nothing swapped,
  copy removed, WAL restored.
- `TestRun_InterruptAfterSwapIsHeld`: cancel in `afterSwapHook` → `watchtower.db` finished (retired,
  committed), `agentlog.db` untouched and still due, `ErrInterrupted`.
- `TestRun_Busy`: a second `Run` while the first holds the lock (hook) → `ErrBusy`, nothing written.
- `TestRun_UnsupportedFS`: `swapFiles` seam → `ErrSwapUnsupported` at the probe → `ErrUnsupportedFS`,
  no Keychain call, no pending file, no copy, the source untouched (still WAL), counter unchanged; and
  the same error at the real swap (a seam that passes the probe) → copy removed, WAL restored, a minted
  key's pending file dropped through `DropPending`.
- `TestRun_LockedAtMintThenRetry`: `CreateSEKey` fails `ErrLocked` → `ErrLocked`, a pending file left,
  nothing else; the Keychain unlocks → the next `Run` clears that pending key (`Resume`), mints once,
  encrypts.
- `TestRun_SourceWALRestoredAfterAbort`: after any abort above the source reports `journal_mode=wal`.
- `TestCheckDir_Fields`: due/reason/files/bytes/disk for plaintext, leftover, all-encrypted,
  `no_keychain`, `gave_up`, `restored` (a `restored` marker of this version → not due; of another
  version → due); reads only (the directory's mtime and files unchanged).
- `TestCheckDir_SwappedState`: the check reports `swapped: true` (JSON `swapped`) when some F is
  encrypted beside a plaintext `F.encrypting`; the Desktop reads it for the Restore button.

Commands: `go test ./internal/dbencrypt ./internal/db -run 'Encrypt|CopyRecord|Compact'`,
`make lint-diff`. Once at the end: `go test -race ./internal/dbencrypt`.
Contracts: `Check`/`Result` JSON (Task 6 pins it), the sentinels (Task 6), the cap keys.

## Task 4b: `internal/dbencrypt` — restore the unencrypted copy (R13, spec §6.3.1)

Depends on: Task 4. (R13 and O11 (a), decided, ask #1282.)

Files: `internal/dbencrypt/restore.go`, `restore_test.go`.

Interfaces:

- `func RestorePlaintext(ctx context.Context, dir string, opts Options) (RestoreResult, error)`;
  `type RestoreResult struct { Restored bool; Files, SetAside []string }` (JSON `restored`, `files`,
  `set_aside`); sentinels `ErrNotNeeded`, `ErrCopyDamaged`, `ErrKeyWorks`, `ErrKeyUnavailable` (and
  `ErrBusy`, `ErrInUse` from Task 4).
- `func RestoreOffered(dir string, store *dbkey.Store) (bool, error)` — the proof of spec §6.3.1
  step 2 without the lock (swapped state and a permanent key failure); `CheckDir` sets
  `Check.RestoreOffered` (JSON `restore_offered`) from it.
- `func classifyRestoreKey(err error) restoreKey` (unexported): `keyWorks` (nil), `permanent`
  (`ErrKeyMissing`, `db.ErrWrongKey`, no sidecar and no pending), `transient` (every other error,
  unknown ones included).
- `lockSHMDeadMan(path string) (unlock func(), err error)`: a non-blocking exclusive `fcntl` lock on
  the dead-man byte of `<F>-shm` (absent `-shm` → no connection → nothing to lock, success); held
  → `ErrInUse`.
- `Run` calls the same resume path first when a `restoring` marker exists (spec §6.3.1: `--if-due`
  finishes a restore before anything else), and `CheckDir` reports `skipped: restored` for a
  `restored` marker of this version.

Behaviour: spec §6.3.1 steps 1–8, per swapped file, `watchtower.db` first. Step 2 (the key proof and
the `-shm` lock) runs under `dbencrypt.lock` immediately before step 5's swap-back of the same file,
and the lock is held until that swap is done. `quick_check` on a
read-only plaintext connection to `F.encrypting` (no key); the marker written (temp, fsync, rename,
directory fsync) before the first swap; `.unreadable-<stamp>` names from `dbkey.SetAsideStampLayout`,
`-wal`/`-shm` paired as `db start-fresh` pairs them (`setAsideName`, exported from `cmd` into
`internal/dbencrypt` or duplicated with a shared test); never over an existing name (error, nothing
more renamed); the sidecar and pending file set aside only when no encrypted `watchtower.db`/
`agentlog.db` is left. The daemon and agent refusals are the command's (Task 6).

Tests (all on Linux):

- `TestRestore_SwappedWatchtowerDB`: after a crash at `afterSwapHook` and `FakeKeychain.Wipe()` →
  `watchtower.db` plaintext with all rows, `watchtower.db.unreadable-<stamp>` encrypted (same bytes as
  before), `dbkey.json`/pending set aside, marker `restored` with this version; `CheckDir` →
  `skipped: restored`; a new version → due again and a new key is minted (one `CreateSEKey`).
- `TestRestore_AgentlogBesideStage2DB`: only `agentlog.db` swapped, `watchtower.db` encrypted with a
  working sidecar → `agentlog.db` restored, the sidecar **kept**.
- `TestRestore_KeyWorksRefused`: the sidecar's key loads and opens F → `ErrKeyWorks`, nothing changed
  (no marker, F still encrypted, `F.encrypting` still plaintext).
- `TestRestore_WriterLoadedKeyBetweenSwapAndRestore`: crash at `afterSwapHook`; a second store loads
  the key (the Keychain is intact) and writes a row into F through `db.OpenExistingRW`; then
  `RestorePlaintext` → `ErrKeyWorks`, the row still in F, nothing set aside.
- `TestRestore_CachedKeyHolderRefused`: the key is wiped after a helper process (re-exec, process group
  reaped in `t.Cleanup`) opened F with the cached key and keeps its connection → `ErrInUse`, nothing
  changed; the helper exits → the restore proceeds (frames in F's `-wal` end up beside
  `F.unreadable-<stamp>` as its `-wal`).
- `TestRestore_PermanentFailures`, table → restore allowed: `ErrKeyMissing` (`Wipe`), `ErrWrongKey`
  (the fake returns another key), no sidecar and no pending.
- `TestRestore_TransientFailuresRefused`, table → `ErrKeyUnavailable`, nothing changed: `ErrLocked`,
  `ErrKeychain` (`OSStatusError{-50}`), an unknown status, `ErrNoEntitlement`, `ErrCreateBusy`.
- `TestRestoreOffered_MatchesTheProof`: true only in the swapped state with a permanent failure; false
  when the key works, on a transient failure, and outside the swapped state.
- `TestRestore_NotNeeded`: no swapped file → `ErrNotNeeded`, nothing written (no marker).
- `TestRestore_CopyDamaged`: the plaintext at `F.encrypting` corrupted (a page overwritten) →
  `ErrCopyDamaged`, nothing changed, no marker.
- `TestRestore_Busy`: another run holds `dbencrypt.lock` → `ErrBusy`, nothing changed.
- `TestRestore_CrashResumes`: a seam crashes after the marker, after the swap, after the set-aside of
  the encrypted file, after the sidecar set-aside; then both `RestorePlaintext` and `Run` (`--if-due`)
  finish it → the same final state as `TestRestore_SwappedWatchtowerDB`, the encrypted file never
  deleted, a second call → `ErrNotNeeded` (idempotent).
- `TestRestore_NeverOverwritesSetAsideName`: an existing `watchtower.db.unreadable-<stamp>` → error,
  nothing renamed after it, a re-run with a later stamp finishes.
- `TestRestore_TornMarkerStops`: a torn marker → an error naming it, nothing changed.

Commands: `go test ./internal/dbencrypt -run 'Restore|Inspect|CheckDir'`, `make lint-diff`.

## Task 5: plaintext copies — find and delete (R12)

Depends on: Task 3.

Files: `internal/dbencrypt/copies.go`, `copies_test.go`.

Interfaces:

- `type Copy struct { Name string "json:\"name\""; Bytes int64 "json:\"bytes\"" }` (`Bytes` includes the
  copy's `-wal`/`-shm`/`-journal`).
- `func FindCopies(dir string) ([]Copy, error)` — spec §9's rule, sorted by name.
- `func DeleteCopies(dir string, names []string) error` — every name re-checked first; any name that is
  not a copy → `ErrNotACopy` (wrapping the name) and nothing deleted; then each file and its
  `-wal`/`-shm`/`-journal` removed, the directory fsynced. A path separator or `..` in a name is
  `ErrNotACopy`.

Tests:

- `TestFindCopies_Rule`, files → expected listed or not: `watchtower.db.bak-1` (plaintext) listed;
  `watchtower.db`, `agentlog.db`, `watchtower.db-wal`, `watchtower.db.encrypting` not; an encrypted
  `watchtower.db.unreadable-<stamp>` not; a plaintext `notes.sqlite` listed (header-based); a symlink to
  a plaintext db not; a plaintext db in a subfolder (`.hub/hubstate.db`) not; a text file not.
- `TestFindCopies_SizeIncludesCompanions`.
- `TestDeleteCopies_AllOrNothing`: two names, one turned into a non-SQLite file after listing →
  `ErrNotACopy`, both files still there.
- `TestDeleteCopies_RemovesCompanions` and `TestDeleteCopies_RefusesPathTricks` (`../x.db`, `a/b`).

Commands: `go test ./internal/dbencrypt -run Copies`, `make lint-diff`.

## Task 6: `cmd` — `watchtower db encrypt` and `watchtower db plaintext-copies`

Depends on: Task 1, Task 4, Task 5. **O11** (the copies command's existence and its agent refusal),
**O12** (the `gave_up` exit), **O13** (a) (the daemon log line).

Files: `cmd/db_encrypt.go`, `cmd/db_encrypt_test.go`, `cmd/db_plaintext_copies.go`,
`cmd/db_plaintext_copies_test.go`, `cmd/testdata/db_encrypt_answers/*.json` (new goldens),
`cmd/sync.go` (O13 (a): one log line at start while due), `cmd/dbkey_errors.go` only if a new code is
needed (none expected).

Interfaces:

- `watchtower db encrypt [--check | --if-due] [--force] [--json]`; its own no-op
  `PersistentPreRunE` (as `db compact`: no schema-format upgrade, no config write); shutdown context
  from `notifyShutdownContext` before the check; daemon rule `daemonRunningForCompact` (exit 3,
  `--force` overrides); flag misuse exit 1. `--check` never writes. Exits and `skipped` per Decision 10.
  Human output: one sentence per outcome ("Encrypted watchtower.db and agentlog.db.", "Nothing to
  encrypt.", the skip's sentence, the key error's sentence from `classifyKeyError`).
- `--json` phase line `{"phase":"encrypt"}` before the first export (only with `--json`); the result
  is the last line on every outcome.
- `watchtower db encrypt --restore-plaintext [--json]` (exclusive with `--check`/`--if-due`/`--force`;
  misuse exit 1): `refuseUnderAgent` first, then the daemon rule (exit 3), then
  `dbencrypt.RestorePlaintext`. `--json` line: `{"restored":true,"files":[…],"set_aside":[…]}` or
  `{"restored":false,"error":"not_needed"|"key_works"|"key_unavailable"|"copy_damaged"|"in_use"|"busy"|
  "daemon_running"|"refused_under_agent"|"failed","message":"…"}`; exits 0, 1 (`not_needed`,
  `key_works`, `key_unavailable`, `copy_damaged`, `refused_under_agent`, `failed`), 3, 5, 6. The
  `key_works`, `key_unavailable` and `in_use` sentences are spec §6.3.1's. Messages: spec §6.5's `copy_damaged` sentence; `not_needed`: "Nothing to restore: no
  encryption is waiting to finish."; the others as for `db encrypt`.
- `db start-fresh` (`cmd/db_start_fresh.go`): before its other checks after the agent and daemon
  refusals, `dbencrypt.Inspect` finding a swapped file → code `encryption_unfinished`, spec §6.5's
  sentence, exit 1, nothing renamed (also under the lock, after the same check again).
- `watchtower db plaintext-copies [--delete NAME…] [--json]`: list `{"copies":[{"name","bytes"}]}`;
  delete `{"ok":true,"deleted":[…]}` or `{"ok":false,"error":"not_a_copy"|"refused_under_agent"|
  "failed","message":"…"}`, exit 1 on any refusal. `--delete` goes through `refuseUnderAgent`.
  `ErrNotACopy`'s message is spec §9's sentence.
- O13 (a), decided: `runSyncDaemon` logs "The database is not encrypted yet. Stop the background sync
  and run `watchtower db encrypt` to encrypt it." once at start when `dbencrypt.CheckDir` is due and the
  store's capability is `mac` (no log on Linux/dev).

Tests:

- `TestDBEncrypt_ExitCodes`, table over the sentinels → exit code and `skipped` (Decision 10), the
  JSON line last even with a stray line printed before it.
- `TestDBEncrypt_WireKeys`: every key of `--check` and of the result, against the goldens.
- `TestDBEncrypt_Goldens`: `cmd/testdata/db_encrypt_answers/{check_due,check_not_due,check_no_keychain,
  check_gave_up,encrypted,encrypted_with_copies,not_due,no_keychain,disk,daemon_running,interrupted,
  in_use,busy,unsupported_fs,failed,gave_up,key_missing,locked}.json` are what the command prints (an
  `-update` flag rewrites them).
- `TestDBEncrypt_CheckWritesNothing` (the directory tree and the config byte-identical).
- `TestDBEncrypt_RefusedWhileDaemonRuns` (exit 3, nothing written) and `ForceOverrides`.
- `TestDBEncrypt_InterruptExit4` (SIGTERM through the shutdown context seam).
- `TestDBEncrypt_PhaseLineOnlyWithJSON`.
- `TestDBEncrypt_NotRefusedUnderAgent`: under `CLAUDECODE=1` the run works (it deletes nothing).
- `TestDBEncryptRestore_Goldens`: `cmd/testdata/db_encrypt_answers/{restored,restore_not_needed,
  restore_copy_damaged,restore_busy,restore_daemon_running,restore_refused_under_agent,restore_key_works,
  restore_key_unavailable,restore_in_use}.json`; the `--check` goldens gain `restore_offered`
  (`check_swapped_restore_offered`, `check_swapped_key_unavailable`).
- `TestDBEncryptRestore_RefusedUnderAgent` (each `refuseUnderAgent` marker; nothing changed, no marker
  file), `TestDBEncryptRestore_RefusedWhileDaemonRuns`, `TestDBEncryptRestore_FlagMisuse`.
- `TestStartFresh_RefusesSwappedState`: an encrypted `watchtower.db` beside a plaintext
  `watchtower.db.encrypting`, key missing → `encryption_unfinished`, the sentence names
  `watchtower db encrypt --restore-plaintext`, nothing renamed; golden
  `cmd/testdata/start_fresh_answers/encryption_unfinished.json` (Task 7's directory).
- `TestDBPlaintextCopies_ListAndDelete`, `TestDBPlaintextCopies_DeleteRefusedUnderAgent` (each marker of
  `refuseUnderAgent`; nothing deleted), `TestDBPlaintextCopies_NotACopySentence`.
- `TestRunSyncDaemon_LogsWhenEncryptionDue` (O13 (a)): one line, once; none when not due, none for a
  `dev`/unsupported store.

Commands: `go test ./cmd -run 'TestDBEncrypt|TestDBPlaintextCopies|TestRunSyncDaemon_LogsWhenEncryption'`,
`make lint-diff`.
Contracts: the goldens (Swift decodes them in Task 8), the exit table.

## Task 7: Go parked items — Codex silence, `service install`, the stop hint, start-fresh goldens

Depends on: none. (O14 (a), decided, ask #1282.)

Files: `cmd/workbench_askguard.go` (`runCodexAskGuardHook`), `cmd/workbench_codex_hooks_test.go`,
`internal/service/launchd.go`, `internal/service/launchd_test.go`, `cmd/sync.go`
(`daemonKeyStopHint`), `cmd/sync_test.go` (or the hint's existing test file),
`cmd/testdata/start_fresh_answers/*.json` (new), `cmd/db_start_fresh_test.go`.

Interfaces / behaviour:

- **Codex `PreToolUse` (parked item 4):** `runCodexAskGuardHook` passes `io.Discard` as the stderr of
  `readCodexHook` and of every failure before the denial, so a missing/locked/unreadable database, a
  bad row or unreadable input print nothing on stdout **or** stderr, as PROJ-13 says. The Stop path
  (`--stop`) is unchanged (its stderr lines are not covered by the `PreToolUse` rule and are pinned by
  `TestCodexCombinedStopKeepsDriftBlockWhenClassifierFails`).
- **O14 (a):** `installLaunchd`, when the agent is loaded with the same plist and not running
  (`launchdLoadedIn` → `running == false`), runs `launchctl kickstart <domain>/<label>` in the domain it
  is loaded in; a kickstart failure is returned. `daemonKeyStopHint(goos)` on darwin becomes "The
  background sync stays stopped. Once the database key is fixed, run `watchtower service install`, or
  open the Watchtower app." (no uid).
- **Start-fresh goldens (m6):** `cmd/testdata/start_fresh_answers/{set_aside,refused_under_agent,
  daemon_running,not_needed,locked,no_entitlement,keychain,sidecar_corrupt,create_busy,no_key_source,
  failed}.json`, written by the command's tests (`-update`), each the `--json` line of that outcome.

Tests:

- `TestProj13_CodexPreToolUseSilentOnFailure` (new supporting PROJ-13 guard, `cmd/workbench_codex_hooks_test.go`):
  a codex row whose database is missing, locked (`dbkey.ErrLocked` through a test key store), or
  unreadable, and unreadable hook input → stdout and stderr both empty, exit 0. Every existing
  `TestProj13_*` passes unchanged.
- `TestInstallLaunchd_KickstartsLoadedStoppedAgent` (O14 (a)): fake `Run` records
  `kickstart user/<uid>/<label>` when loaded in `user/`, `gui/…` when in `gui/`; nothing when running;
  `TestInstallLaunchd_KickstartFailureReturned`.
- `TestDaemonKeyStopHint` updated to the new sentence; the Linux sentence unchanged.
- `TestStartFresh_Goldens`: each outcome's line equals its golden.

Commands: `go test ./cmd -run 'TestProj13_Codex|TestCodex|TestDaemonKeyStopHint|TestStartFresh'`,
`go test ./internal/service`, `make lint-diff`.
Contracts: PROJ-13 (a supporting guard, no text change: inventory changelog line in Task 14); the
start-fresh goldens (Task 11).

## Task 8: `WatchtowerCore` — the encryption step

Depends on: Task 6 (the goldens). **O11**, **O12** (the strings).

Files:

- `WatchtowerDesktop/Sources/WatchtowerCore/Services/DatabaseEncryptionStep.swift` (new);
- `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/DatabaseEncryptionCopy.swift` (new: spec §6.5
  strings);
- `WatchtowerDesktop/Tests/Core/DatabaseEncryptionStepTests.swift`,
  `WatchtowerDesktop/Tests/Core/DatabaseEncryptionAnswerDecodingTests.swift` (reads
  `cmd/testdata/db_encrypt_answers/*.json` from the repo root, as `RecoveryAnswerDecodingTests` does).

Interfaces:

- `package struct EncryptionCheck: Decodable, Equatable, Sendable` and
  `package struct EncryptionRunOutput: Decodable, Equatable, Sendable` (the Task 4 keys; unknown keys
  ignored; `plaintext_copies` decoded into `[PlaintextCopy]` with `name`, `bytes`).
- `package protocol EncryptionCLI: Sendable { func check() async throws -> EncryptionCheck;
  func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild;
  func chatShutdown() async }` — the child type and `decodeLastJSONLine` are compaction's.
- `@MainActor package final class DatabaseEncryptionStep` with
  `enum Phase { idle, checking, encrypting(bytes: Int64), finished }`, `notice: String?`,
  `done: EncryptionDone?` (`keyID`, `copies`), `stoppedDaemon`, `canSkip` (≥ 15 s), `skip()`,
  `terminateForQuit()`, `run(resolveDBPath:)`, and the same injected `stopDaemon`, `serializeDaemonStop`,
  `sleep`, `log` as `DatabaseCompactionStep`. One run per instance.
- `DatabaseEncryptionCopy`: `progressLine(bytes:elapsedSeconds:)` ("Encrypting your database — <size>,
  <m:ss>"), `subtitle`, `diskNotice(needs:available:)`, `inUseNotice`, `failedNotice`, `gaveUpNotice`,
  `unsupportedNotice`, `doneText`, `prepareButton` (= `DatabaseKeyCopy.prepareButton`), `copiesLine(names:)`,
  `deleteCopiesButton(count:bytes:)`, `deleteConfirmTitle(count:)`, `deleteConfirmMessage`,
  `deleteButton`. Sizes through `ByteCountFormatter` `.file`, as compaction's.

Behaviour:

- `run`: no database path → return. `--check` (30 s timeout; spawn failure, timeout, bad exit or
  undecodable line → logged, launch continues). Not due / `no_keychain` / `gave_up` (the gave-up notice
  once, O12 (a)) → return. `disk_ok` false → the disk notice, return. Else `chatShutdown`, the
  serialized daemon stop (`stoppedDaemon = true`), start the child (no timeout), phase `encrypting`
  with the check's bytes, tick every second, Skip from 15 s → SIGTERM, SIGKILL more than 10 s later.
- Exit handling (exit, `skipped`) → state: (0, —) with `encrypted` and `files` containing
  `watchtower.db` → `done`; (0, not_due/no_keychain) → nothing; (1, —) with `gave_up` → gave-up notice,
  else failed notice; (2, disk) → disk notice; (3, daemon_running), (4, interrupted), (6, busy) →
  logged; (5, in_use) → in-use notice; (7, unsupported_fs) → unsupported notice; a signal → logged
  "killed by signal N"; any other combination → logged with stderr. Never throws, never fails the
  launch.

Tests (`DatabaseEncryptionStepTests`, a fake CLI and clock):

- one test per exit row above → the expected notice text or `done` or nothing;
- `testNotDueSkipsEverything` (no chat shutdown, no daemon stop);
- `testDiskShortDoesNotStopDaemon`;
- `testSkipAppearsAt15sAndSendsSIGTERM`, `testSIGKILLTenSecondsAfterIgnoredSkip`;
- `testQuitDuringCheckCancels`, `testQuitDuringRunTerminatesChild` (SIGTERM, SIGKILL after
  `quitGrace`), `testSecondRunIsNoOp`;
- `testCheckFailureLogsAndContinues` (timeout, bad JSON, spawn failure);
- `testDoneOnlyWhenWatchtowerDBEncrypted` (an `agentlog.db`-only run → no `done`);
- `DatabaseEncryptionAnswerDecodingTests`: every golden decodes; unknown keys ignored;
- `DatabaseEncryptionCopyTests`: each string equals spec §6.5's, sizes formatted.

Commands: `make test-swift FILTER='DatabaseEncryptionStepTests|DatabaseEncryptionAnswerDecodingTests|DatabaseEncryptionCopyTests'`,
`make lint-swift`.

## Task 9: Desktop — the launch wiring, splash, notices, quit, and the unfinished sidecar

Depends on: Task 8. **O11**, R9.

Files: `WatchtowerDesktop/Sources/App/AppState+DatabaseLaunch.swift`, `AppState.swift` (the step and
`databaseEncryptionInProgress`), `Navigation.swift` (`SplashView`, the notice slot),
`TrayAppDelegate.swift` (quit hook), `Sources/App/AppState+DatabaseKey.swift` (Try Again),
`Sources/WatchtowerCore/Database/Key/DatabaseKeyStore.swift` and `DatabaseKeyFailure.swift` (R9),
`Sources/Services/ProcessEncryptionCLI.swift` (new, the `ProcessCompactionCLI` pattern), tests
(`DatabaseEncryptionLaunchTests.swift`, `ProcessEncryptionCLITests.swift`, `Tests/Core/DatabaseKeyStoreTests`
extension), `Tests/DesignShots/DesignShotFixtures+DatabaseEncryption.swift` and catalog entries.

Interfaces:

- `AppState.databaseEncryption: DatabaseEncryptionStep`, replaced by a fresh instance when
  `migrateCompactOpen` starts and the previous one has finished (its unanswered notice is carried over),
  so Try Again runs the step again.
- `migrateCompactOpen`: migrate → `databaseEncryption.run` → `databaseCompaction.run` → open.
- `daemonStartBlocked` also while `databaseEncryptionInProgress`; `restoreDaemonStoppedForCompaction`
  also when `databaseEncryption.stoppedDaemon`.
- `terminateDatabaseCompactionForQuit` also terminates the encryption step (renamed
  `terminateLaunchDatabaseStepsForQuit`; the tray's call site updated).
- `SplashView` shows the encryption line and subtitle while `databaseEncryption.phase` is
  `.encrypting`, Skip from `canSkip`; otherwise compaction's as today.
- The notice slot: daemon banner, else `databaseEncryption.notice`, else (Task 10) the done notice,
  else compaction's notice; dismissing the encryption notice reveals the next.
- `DatabaseKeyFailure.encryptionUnfinished` (offers Start fresh: no; retryable: yes), thrown by
  `DatabaseKeyStore.key(forDatabaseAt:)` for an encrypted file with no `dbkey.json` and a
  `dbkey.json.pending`, and for an encrypted file beside a plaintext `<file>.encrypting` whatever the
  key does (spec §6.3: a load error there is never proof, so Start fresh is never offered); `DatabaseKeyScreenModel` shows the "couldn't read its database key" variant
  with no OSStatus line. `DatabaseKeyStore.status` reports it as a failure too. The case carries
  `swapped: Bool` (a plaintext `<file>.encrypting` beside its encrypted file, read by
  `DatabaseFileState`) and `restoreOffered: Bool` (the launch's `--check` reported `restore_offered`);
  only with `restoreOffered` does the variant add **Restore Unencrypted Copy…** next to Try Again.
- `DatabaseRestoreCenter` (owned by `AppState`, so a running restore survives the screen): the confirm
  (title, message, **Restore**, **Cancel** default: spec §6.5), then
  `watchtower db encrypt --restore-plaintext --json` in a task it owns; working state "Restoring…" with
  the buttons disabled; success → `retryDatabaseKeyOpen()` (the launch's steps run again; the check
  says `restored`, so no new encryption); `key_works` → `retryDatabaseKeyOpen()` as Try Again does
  (the normal path finishes the encryption; the button is gone once the check no longer offers it); any
  other refusal or failure → the CLI's sentence under the buttons, the screen kept. `RestoreAnswer` decodes Task 6's goldens.
- `DatabaseStartFreshResult` gains `encryptionUnfinished` (code `encryption_unfinished`); the key
  screen never offers Start fresh in that state anyway, but a result carrying it shows its sentence.

Tests:

- `DatabaseEncryptionLaunchTests`:
  - `testOrderMigrateEncryptCompactOpen` (a recording fake: migrate, encrypt check, encrypt run,
    compaction check, open);
  - `testDaemonStartsBlockedWhileEncrypting` (`ensureDaemonRunning`, `restartOnChain`, Sync Now);
  - `testDaemonRestoredAfterFailedOpenWhenEncryptionStoppedIt`;
  - `testQuitDuringEncryptionStopsChildAndNoDaemonStarts`;
  - `testTryAgainRerunsEncryptionStep` (the key screen with `.encryptionUnfinished`, Try Again → a new
    step instance runs `db encrypt --if-due` before the open);
  - `testNoticePrecedence` (banner hides both; encryption notice over compaction's; dismiss reveals
    compaction's).
- `DatabaseKeyStoreTests.testPendingSidecarBesideEncryptedFileIsUnfinished` and
  `testSwappedPlaintextBesideIsUnfinishedEvenWhenKeyMissing`, `testNoSidecarNoPendingIsKeyMissing`
  (unchanged behaviour); `DatabaseKeyScreenModelTests.testUnfinishedNeverOffersStartFresh`.
- `DatabaseKeyScreenModelTests.testOneProminentButton`: in every R9 variant Try Again is the only
  prominent action and Restore Unencrypted Copy… is plain; `EncryptionDoneNoticeTests` checks the same
  for Prepare over Delete.
- `DatabaseRestoreCenterTests` (fake CLI): Restore shown only when `swapped` and the check reported
  `restore_offered` (hidden for a swapped state with a transient failure); `key_works` re-runs the
  launch steps and the button is gone afterwards; `key_unavailable` and `in_use` keep the screen with
  their sentence; the confirm's default is
  Cancel; success re-runs the launch's database steps once; `copy_damaged`, `busy`, `daemon_running`,
  `refused_under_agent` and a launch failure each keep the screen with their sentence; a restore still
  running when the screen re-renders keeps its state; `testRestoreAnswerGoldensDecode`.
- `DatabaseKeyScreenModelTests.testSwappedStateAlwaysUnfinished`: in the swapped state the variant is
  R9 with Restore for every key error (`keyMissing`, `locked`, `keychain`, `notThisBuild`, `wrongKey`),
  never key loss, never Start fresh.
- `ProcessEncryptionCLITests`: `/bin/sh` stubs for each exit, stderr captured, the phase line read as
  it arrives, process groups reaped in `tearDown`.
- DesignShots: `launch-encrypting`, `launch-encrypting-skip`, `encrypt-notice-disk`, `-in-use`,
  `-failed`, `-gave-up`, `-unsupported-fs`, `key-screen-unfinished-sidecar`,
  `key-screen-swapped-transient`, `key-screen-swapped-restore`, `key-screen-restore-confirm`,
  `key-screen-restoring`, `key-screen-restore-damaged`, `key-screen-restore-key-unavailable` (mockup §4b, §7), looked at against the mockup before hand-back.

Commands: `make test-swift FILTER='DatabaseEncryptionLaunchTests|ProcessEncryptionCLITests|DatabaseKeyStoreTests|DatabaseKeyScreenModelTests|DatabaseCompactionLaunchTests|DaemonLaunchSequenceTests'`,
`make desktop-shots DESKTOP_SHOTS=<scratch>`, `make lint-swift`.

## Task 10: Desktop — the done notice and the plaintext backups

Depends on: Task 9. **O11.**

Files: `WatchtowerDesktop/Sources/WatchtowerCore/Services/EncryptionDoneNotice.swift` (new, pure),
`WatchtowerDesktop/Sources/Services/EncryptionDoneCenter.swift` (new, owned by `AppState`),
`Navigation.swift` (the view, on the `HostRestartNotice` shape), `AppState+RecoveryPhraseCard.swift`
(reuse `openDatabaseSettings(prepare:)`), tests, DesignShots.

Interfaces:

- `package struct EncryptionDoneNotice: Equatable { let text: String; let copiesLine: String?;
  let deleteButton: String?; let deleteError: String? }` with
  `static func make(pendingKeyID: String?, sidecar: DatabaseKeySidecar?, copies: [PlaintextCopy],
  deleteError: String?) -> Self?` — shown when a pending key id is stored and equals the current
  sidecar's.
- O11 (a), decided: the notice is kept across launches until Prepare or ✕ (it supersedes Q3's one-time
  notice, spec §13).
- `@MainActor final class EncryptionDoneCenter` (`init(defaults:cli:)`): UserDefaults
  `database.encryptionDone.keyID` (String; a wrong type reads as nil); `record(_ done: EncryptionDone)`
  from the step's `done`; `refreshCopies()` runs `db plaintext-copies --json`; `prepare()` →
  `AppState.openDatabaseSettings(prepare: true)` and clears the key; `dismiss()` clears it;
  `deleteCopies()` runs `db plaintext-copies --delete <names> --json` in a task the center owns
  (survives the notice closing), then refreshes; a refusal or failure keeps the line with the CLI's
  sentence (`deleteError`).

Tests:

- `EncryptionDoneNoticeTests`: shown for the stored key; hidden for another key id or none; the copies
  line and button only with copies; button text "Delete 2 plaintext backups (<size>)…"; the error line.
- `EncryptionDoneCenterTests` (suite-scoped defaults, fake CLI): persists across a new center instance
  (a relaunch); Prepare routes to `.system` with the prepare flag and clears; ✕ clears; delete success
  removes the line and keeps the notice; delete refused (`not_a_copy`, `refused_under_agent`) keeps the
  line with the sentence; a delete still running when the notice is dismissed finishes and is logged.
- `testDeleteConfirmDefaultIsCancel` (the view's alert: Cancel is the default and Delete is
  destructive), in the view model test or a DesignShot assertion.
- DesignShots: `encrypt-done`, `encrypt-done-copies`, `encrypt-done-copies-confirm`,
  `encrypt-done-copies-refused`.

Commands: `make test-swift FILTER='EncryptionDoneNoticeTests|EncryptionDoneCenterTests'`,
`make desktop-shots DESKTOP_SHOTS=<scratch>`, `make lint-swift`.

## Task 11: Desktop parked items — the Home card key, start-fresh decoding, m8–m10

Depends on: Task 7 (start-fresh goldens). (O16 (a), decided, ask #1282.) The Go half of m10
(`recovery: "unreadable"` in `db key status --json` and its golden) is in this task too.

Files: `Sources/WatchtowerCore/Services/RecoveryPhraseHomeCard.swift`,
`Sources/App/AppState+RecoveryPhraseCard.swift` and the onboarding start/finish in `AppState.swift`,
`Tests/Core/RecoveryPhraseHomeCardTests.swift`, `Tests/AppStateRecoveryCardTests.swift`,
`Tests/Core/StartFreshAnswerDecodingTests.swift` (new); for O16:
`DatabaseRecovery/DatabaseSettingsModel.swift`, `DatabaseKeyCopy.swift`,
`Database/Key/DatabaseRecoveryFile.swift` (`RecoveryFileState.unreadable`),
`Services/DatabaseRecoveryCenter.swift`, `internal/dbkey/recovery.go` / `Status` (the `unreadable`
value), `cmd/db_key.go` and its golden.

Behaviour:

- **Home card (parked item 1):** `AppState` remembers the sidecar's key id when onboarding starts
  (`onboardingStartKeyID`, nil with no sidecar); `recordRecoveryPhraseCardKey` records only when the
  finished sidecar's id differs from it. `RecoveryPhraseCardMemory.record(_:startedWith:)`.
- **Start-fresh decoding (m6):** `DatabaseStartFreshResult` decodes every golden of Task 7.
- **O16 (a):** m8 — `DatabaseSettingsModel` gains `keyProblemLine: String?` = the key screen's title for
  `status.failure` (mac only); m9 — `RecoveryCLIError.launch` messages built as
  `DatabaseKeyCopy.recoveryCLIFailed(reason:)` = "Watchtower couldn't run its watchtower command: <reason>."
  (not-found keeps its existing sentence); m10 — `inspect` maps a read error other than
  "no such file" to `.unreadable` ("Recovery phrase: couldn't read the recovery file"; Forget shown);
  the key screen treats `.unreadable` as the damaged variant; Go `Status.Recovery` reports
  `unreadable` for the same case.

Tests:

- `RecoveryPhraseHomeCardTests.testRerunOnSameKeyRecordsNothing`,
  `testFinishWithKeyMintedDuringOnboardingRecords`, `testRerunAfterStage3KeyNeverEligible`;
  `AppStateRecoveryCardTests.testOnboardingRerunOnStage3InstallShowsNoCard`; the existing Stage 2
  card tests unchanged (`testStartFreshThenOnboardingShowsCardForNewKey` still passes: the start id is
  nil after Start fresh).
- `StartFreshAnswerDecodingTests`: each golden decodes to its case, `encryption_unfinished` included.
- O16 (a): `DatabaseSettingsModelTests.testKeyProblemLineForEachFailure`,
  `DatabaseRecoveryFileTests.testUnreadableIsNotCorrupt` (a 0000-mode file), 
  `DatabaseRecoveryCenterTests.testLaunchFailureSentenceWrapsReason`; Go
  `TestStatus_RecoveryUnreadable`, `TestDBKeyStatus_JSONRecoveryUnreadable` (golden), and
  `DatabaseRecoveryFixtureTests` unchanged.
- DesignShots (O16 (a)): `settings-database-key-unreadable`, `settings-database-recovery-unreadable`,
  `prepare-sheet-cli-error`.

Commands: `make test-swift FILTER='RecoveryPhraseHomeCardTests|AppStateRecoveryCardTests|StartFreshAnswerDecodingTests|DatabaseSettingsModelTests|DatabaseRecoveryFileTests|DatabaseRecoveryCenterTests'`,
`go test ./internal/dbkey/... ./cmd -run 'TestStatus_Recovery|TestDBKeyStatus'`, `make lint-swift`,
`make lint-diff`.

## Task 12: a damaged database is not a wrong key (m7, O15)

Depends on: Task 2, Task 9. (O15 (a), decided, ask #1282.)

Files: `internal/db/keying.go` (`ErrDatabaseDamaged`), `cmd/dbkey_errors.go` (code `damaged`, its
sentence), `cmd/testdata/dbkey/key_error_sentences.json` (one more entry), `cmd/diagnostics.go` only
through the existing classification (re-read DIAG-01 first: one more `key (<code>)` value in the
existing shape), `DatabaseKeyFailure.swift` (`.damaged`), `DatabaseKeyCopy.swift`,
`DatabaseKeyScreenModel.swift`, tests, DesignShot `key-screen-damaged`.

Interfaces / behaviour:

- `wrongKeyError(path, err)`: on `SQLITE_NOTADB` with a key, the file is `ErrDatabaseDamaged` when its
  size is under one page (4096) or not a multiple of the page size, or when the same key opens the
  sibling encrypted file (`agentlog.db` for `watchtower.db` and back, through `VerifyKey`); otherwise
  `ErrWrongKey` as today. `ErrDatabaseDamaged` never reads as key loss (`errors.Is(…, ErrWrongKey)` is
  false).
- Swift mirrors the size rule (it cannot open the sibling without the key; when the Go launch steps
  ran first, `db migrate`'s error is what the Desktop shows anyway).

Tests: `TestWrongKeyError_DamagedBySize`, `TestWrongKeyError_DamagedBySiblingKey`,
`TestWrongKeyError_RealWrongKeyStays`; `TestKeyErrorSentences_Golden` with the new entry;
`TestDiag01_*` unchanged plus `TestDiagnostics_KeyDamagedCode`;
`DatabaseKeyScreenModelTests.testDamagedVariantButtons` (Start fresh, Report a Problem… default, Quit),
`DatabaseKeyCopySentenceTests` (reads the golden).

Commands: `go test ./internal/db -run WrongKey`, `go test ./cmd -run 'KeyError|Diag'`,
`make test-swift FILTER='DatabaseKeyScreenModelTests|DatabaseKeyCopySentenceTests'`, `make lint-diff`,
`make lint-swift`.

## Task 13: one run on a copy of a real install (spec §10)

Depends on: Task 6. Controller, with the owner present to make the copy; never the live file.

- **Tool:** `internal/dbencrypt/cmd/encryptcopy` (new, test tooling like Stage 2's
  `internal/db/cmd/cachebench`): it takes a folder holding a **copy** of `watchtower.db` and
  `agentlog.db`, refuses a path under the live data root or one whose files are not plaintext, builds
  a `dbkey.Store` on `dbkeytest.FakeKeychain` (an in-memory key: nothing enters the Keychain and no
  `mac` sidecar is written outside the copy), and runs `dbencrypt.CheckDir` + `dbencrypt.Run` on it,
  printing timings. A repo-built `watchtower` cannot do this: without the entitlement its capability is
  `dev`, and the step reports `no_keychain`.
- The owner copies the workspace files with the app quit (`ditto` into a scratch folder, plus a second
  untouched copy). The controller runs the tool, then compares on both copies: the row counts of the big
  tables (the tool opens the encrypted copy with its in-memory key), `quick_check`, the max goose version,
  and `db.CheckCompaction` says not due.
- Repeat with a SIGTERM during the export and a re-run, and with a SIGKILL right after the phase line
  and a re-run: the same result, no leftovers.
- Tests for the tool: `TestEncryptCopy_RefusesLiveDataRoot`, `TestEncryptCopy_RefusesEncryptedInput`.
- Raw timings and sizes go to the board target #1279 as a comment; only the verdict ("seconds", "no
  data difference") goes to the feature note in Task 14. Both copies are removed afterwards.

## Task 14: docs, guide, inventory

Depends on: Task 6 to Task 13, Task 16.

- `docs/features/db-encryption.md`: a **Stage 3** section as built — the step, the key origin, the
  per-connection header rule, the retire and the rollback, the crash table, the exits and JSON keys,
  `db plaintext-copies`, the done notice, the failure cap, the races (§6.4), Task 13's verdict, Task
  16's results; the header's "existing installs stay plaintext until Stage 3" becomes the Stage 3 state;
  the "Seams Stage 3 needs" list is marked used.
- `docs/features/db-compact.md`: the launch order (migrate → encrypt → compact → open → daemon); the
  shared notice slot and its precedence.
- `docs/features/tray-daemon-lifecycle.md`: the daemon hint (O14) and the start gate during the step.
- `docs/features/README.md`: the db-encryption summary line gains `db encrypt`, `db plaintext-copies`.
- `CLAUDE.md`: nothing (the Stage 2 sentence on `db shell` stands).
- Guide (`docs/guide/WRITING.md`; a Learn card `since: next` for the done notice):
  - `docs/guide/concepts/privacy.md`: existing databases are encrypted once after this update; what
    the splash means; plaintext backups and how to delete them; history not scrubbed;
  - `docs/guide/reference/cli.md`: `db encrypt`, `db plaintext-copies`;
  - `docs/guide/features/headless-host.md`: O13's answer; O14's command (replacing the
    `launchctl kickstart gui/$(id -u)/…` line);
  - `docs/guide/troubleshooting/database-cannot-be-unlocked.md`: the unfinished-sidecar Try Again; the
    swapped state's Restore Unencrypted Copy… and `watchtower db encrypt --restore-plaintext` for a Mac
    without the app; the
    damaged variant; the `service install` restart;
  - `docs/guide/reference/settings.md`: O16's lines.
- `docs/inventory/workbench.md` changelog: PROJ-13 — supporting guard
  `TestProj13_CodexPreToolUseSilentOnFailure`, text unchanged, nothing relaxed.
- `docs/inventory/diagnostics.md` changelog (O15 (a): one more code in DIAG-01's existing shape; the task
  re-reads the entry and asks if it reads as a contract change).
- Release notes: the line "Older versions of Watchtower cannot read the database once this version has
  encrypted it" (spec §6.3) is handed to the owner on the board (the owner cuts releases).

Commands: `go test ./docs/guide/ ./internal/learn/`, `make lint-diff`, a read against `WRITING.md`.

## Task 15: CI

Depends on: Task 3, Task 4, Task 5, Task 6.

- `.github/workflows/ci.yml`: the Linux job's "database key off darwin" step also runs
  `go test ./internal/fsutil ./internal/dbencrypt -run 'TestSwapFiles|TestInspect|TestDue|TestRun_|TestCheckDir|TestFindCopies|TestDeleteCopies'`
  and `go test ./internal/dbencrypt -run TestRun_KeyOrigin/unsupported` (the `no_keychain` path on
  Linux).
- The Swift job's path filters: add `internal/dbencrypt/**` to the interop list only if the interop
  helper links it (it does not today: leave it out and say so), and confirm `cmd/testdata/**` already
  covers `db_encrypt_answers/` and `start_fresh_answers/`.
- `scripts/tests/test-ci-path-filters.sh` (if present; else the Stage 2 equivalent): a mutant for the
  new testdata directory.
- `make test-scripts` green.

Commands: `make test-scripts`, `bash scripts/tests/<the filter test>.sh`.

## Task 16: manual checks on a signed scratch build

Depends on: Task 9, Task 10, Task 11, Task 12.

**These join the release check (Decision 15, owner, ask #1262):** like Stage 2's owner half (G2 locked,
the second account, the screens by eye, key loss and the phrase, Start fresh, G8, G9), Stage 3's manual
checks run on the release build that carries the launch step (after #1286, Global Constraints). The same
release check also runs the two Stage 2 final-review items: the status the Secure Enclave really returns
for a key wrapped on another Mac (expected `errSecParam`, -50, OSStatus domain; if it differs, Task 4's
rollback rule is unaffected — any load error leaves the files — but the key screen mapping is fixed
forward) and `.currentHostOnly` keeping a copied phrase off Universal Clipboard. The agent-side items
below may run earlier on a signed scratch build.

The owner, or an agent with the owner watching for dialogs, on a Developer ID + profile build
(`make app-dev`), always on `--workspace stage3-check-<n>`, never the live workspace. A plaintext
scratch workspace is made with a repo-built CLI (no key source → plaintext) or copied from a fixture;
the signed build then encrypts it. Results go into the feature note (team id redacted); scratch key
ids go to the board (no prune in v1).

- [ ] Launch on `stage3-check-1` (plaintext, some synthetic rows): the splash shows "Encrypting your
  database — …"; the app opens with the data; `db key status` says bound to this Mac; no dialog.
- [ ] The done notice shows; with two plaintext `*.bak-*` copies placed beside it, the copies line and
  the delete button; the confirm's default is Cancel; Delete removes both; a relaunch shows the notice
  until ✕; Prepare to move… opens the Prepare sheet.
- [ ] Skip for now during a large synthetic database (several GB): the launch continues plaintext; the
  next launch encrypts.
- [ ] A Claude Code session with an active `watchtower mcp` call during launch: the in-use notice; after
  restarting the session, the next launch encrypts.
- [ ] An idle MCP server from before the launch: after encryption its next tool call works (R2).
- [ ] Kill the CLI child (`kill -9`) at the phase line, relaunch: encrypted, no leftovers.
- [ ] The swapped state on `stage3-check-3`, built by hand with the app quit: the workspace's
  plaintext `watchtower.db` renamed to `watchtower.db.encrypting`, and an encrypted `watchtower.db`
  (with its `dbkey.json`) copied in from another scratch workspace whose Keychain item was then deleted
  (no debug seam in the build), launch → the R9 variant with Restore
  Unencrypted Copy…; Cancel does nothing; Restore → the app opens on the plaintext data, the encrypted
  file is `watchtower.db.unreadable-<stamp>`, the next launch does not encrypt; `db start-fresh` before
  the restore refuses with `encryption_unfinished`.
- [ ] Disk: a scratch workspace whose folder is a symlink onto a small disk image (`hdiutil create
  -size …`, APFS) that cannot hold the copy → the disk notice; onto an exFAT image → the unsupported
  notice.
- [ ] A Stage 2 workspace (`stage3-check-2`, made by `workspace init`) with an old plaintext
  `agentlog.db` copied in: only `agentlog.db` is encrypted, no done notice, no Home card change.
- [ ] Onboarding re-run on the Stage 3-encrypted `stage3-check-1`: no Home card.
- [ ] `service install` (O14 (a)), on a CLI-only scratch install: a key failure stops the daemon; `watchtower service install`
  starts it again (both `gui/` and, over SSH with no console login, `user/`).
- [ ] A Codex session on a workspace whose key is locked/missing: `request_user_input` runs with no
  stderr line.
- [ ] Cleanup as in Stage 2 Task 18 (key ids recorded, folders removed, Keychain items stay).

## Task 17: phase gate and umbrella gate

Depends on: every other task.

Controller, per CLAUDE.md:

- `make test`, `make test-swift` (with the Kit and the interface), `make lint-all` (with
  `make gen-interface-check`; no tower API changes);
- `go test -race ./internal/dbencrypt ./internal/dbkey ./internal/db/...`;
- `go test ./cmd/...`; `make test-scripts`;
- `scripts/leak-check.sh origin/main..HEAD`;
- `make mobile-test` only if a phone or Kit file changed (none planned);
- the Linux job's Stage 3 step (Task 15) runs on CI's linux/arm64 job only (cgo SQLCipher does not
  cross-compile): named in the report as not run locally; `GOOS=linux go vet ./internal/fsutil
  ./internal/dbencrypt` locally;
- every other `.github/workflows/*.yml` job by its own command; one that cannot run locally is named.

- #1286 merged into main before the PR that carries Tasks 9–10 (Global Constraints); otherwise that PR
  waits.

Then `local-review`, and `debate-review` on the branch before its PR into main, with the owner's
approval.

---

## Owner decisions / visible changes

**Decided (ask #1282, the spec approved with no comments):** O11–O16 as recommended, (a), and R1–R13
accepted. Earlier: Decision 15 (ask #1262), one umbrella PR for both stages (ask #1266).

- **O11 (a) (Tasks 6, 8, 9, 10).** The Stage 3 splash, notices, done notice (kept across launches until
  Prepare or ✕, superseding Q3's one-time notice), the delete of plaintext backups,
  `db plaintext-copies` (refused under an agent with `--delete`), and the key screen's **Restore
  Unencrypted Copy…** with its confirm.
- **O12 (a) (Tasks 4, 6, 8).** Failure cap 3 per CLI version.
- **O13 (a) (Task 6).** CLI-only Macs: manual `db encrypt` plus a daemon log line.
- **O14 (a) (Task 7).** `service install` kickstarts a loaded but stopped agent; the hint names it.
- **O15 (a) (Task 12).** A damaged database gets its own key-screen body and CLI code.
- **O16 (a) (Task 11).** Wording on three rare failures (m8–m10), with `recovery: "unreadable"` in
  `db key status --json`.
- **R1–R13** (Decisions fixed by this plan), including R2's per-process effect, its cache budget
  follow-up (plan review of ask #1286) and the positive-proof rollback.
- **Ordering:** #1286 before the launch step reaches a release, so the umbrella PR waits for #1286
  (Global Constraints).

Not an owner decision (compliance with an approved contract): the Codex `PreToolUse` silence (parked
item 4) matches PROJ-13's text; the Home card fix (parked item 1) matches §8.1's text.

Visible changes:

- **V1.** A one-time splash at the first launch after the update on a plaintext install: "Encrypting
  your database — <size>, <m:ss>", Skip for now from 15 s.
- **V2.** Five notices when the step cannot finish (§6.5).
- **V3.** The done notice, with **Prepare to move to a new Mac…** and, with plaintext copies,
  **Delete N plaintext backups (<size>)…** and its confirm.
- **V4.** The key screen's "couldn't read its database key" variant also after an unfinished sidecar
  (Try Again repairs it).
- **V4b.** In the swapped state: **Restore Unencrypted Copy…** on the key screen, and `db start-fresh`
  refuses with `encryption_unfinished`.
- **V5.** CLI: `db encrypt [--check|--if-due] [--force] [--json]`, `db encrypt --restore-plaintext`, `db plaintext-copies [--delete …]
  [--json]`.
- **V6.** A daemon log line on a CLI-only Mac while encryption is due.
- **V7.** `service install` restarts a stopped agent; the daemon's stop hint says so.
- **V8.** The damaged-database body. **V9.** Three rare-failure lines.
- **V10.** Codex sessions: no "ask guard skipped" stderr line from `request_user_input`'s guard.
- **V11.** Older versions cannot read an encrypted database (release notes).

## Docs that change

- `docs/features/`: `db-encryption.md`, `db-compact.md`, `tray-daemon-lifecycle.md`, `README.md`.
- `docs/guide/`: `concepts/privacy.md`, `reference/cli.md`, `reference/settings.md`,
  `features/headless-host.md`, `troubleshooting/database-cannot-be-unlocked.md`, a Learn card.
- `docs/inventory/`: `workbench.md` changelog (PROJ-13 supporting guard); `diagnostics.md` changelog
  (the `damaged` code).
- `docs/superpowers/specs/2026-10-21-db-encryption-design.md`: already revised by this plan (§6, §8.1,
  §9, §10, §12.2, §13); ask #1282's approval is recorded in §13.

## Self-review against spec §6 (done while writing)

| Spec requirement | Task / test |
|---|---|
| §6.1 launch order, `--check`/`--if-due`, splash, Skip 15 s | 8, 9 (`testOrderMigrateEncryptCompactOpen`, `testSkipAppearsAt15sAndSendsSIGTERM`) |
| §6.1 due rule, `no_keychain`, R8 | 3 (`TestDue`), 4 (`TestRun_KeyOrigin`, `TestCheckDir_Fields`) |
| §6.1 daemon stops first, CLI refuses while it runs | 6 (`TestDBEncrypt_RefusedWhileDaemonRuns`), 9 (`testDaemonStartsBlockedWhileEncrypting`) |
| §6.1 disk 2× | 4 (`TestRun_Disk`), 8 (disk notice) |
| §6.1 in use | 4 (`TestRun_InUse`), 8 |
| §6.1 SIGTERM | 4 (`TestRun_InterruptDuringExport`, `TestRun_InterruptAfterSwapIsHeld`), 6 (`TestDBEncrypt_InterruptExit4`) |
| §6.1 R6 unsupported, R7 busy | 4 (`TestRun_UnsupportedFS`, `TestRun_Busy`) |
| §6.2 steps 0–6 | 4 (`TestRun_EncryptsBothFiles`, `TestRun_NoEncryptingWALLeft`, `TestRun_OpenedBeforeTheSwap`), 1, 3 |
| §6.3 every row, rollback on positive proof only, step 0 vs table precedence | 4 (`TestRun_CrashStates`, `TestRun_SwappedStateTable`, `TestRun_Step0BeforeSwap`, `TestRun_RetireWithSidecarCommittedEarly`), 1 (`TestExisting_PromotesPendingBesideEncryptedDB`) |
| §6 ordering: #1286 before the launch step ships | Global Constraints; Task 17 (the controller checks #1286 is merged before the PR that carries Tasks 9–10) |
| §6.3.1 restore, every exit, crash mid-restore | 4b (`TestRestore_*`), 6 (`TestDBEncryptRestore_*`, `TestStartFresh_RefusesSwappedState`), 9 (`DatabaseRestoreCenterTests`) |
| retire only with a verified key | 4 (`TestRun_NeverRetiresWithoutVerifiedKey`) |
| §6.4 races | 2 (MCP pools), 4 (`InUse`, `OpenedBeforeTheSwap`, `Busy`), 9 (daemon gate) |
| §6.5 UI text | 8 (`DatabaseEncryptionCopyTests`), 9, 10, mockups |
| §6.6 failure exits | 4, 6, 8 (one test per row) |
| §9 plaintext copies (Q4 (a)) | 5, 6, 10 |
| §10 rowids preserved, one run on a real copy | 4 (`TestRun_PreservesRowids`), 13 |
| §10 process-spawning tests reap | 4 (`InUse`, `OpenedBeforeTheSwap`), 9 (`ProcessEncryptionCLITests`) |
| Rollback by downgrade: fixed forward, release notes | 14 |
