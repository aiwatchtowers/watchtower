# Database encryption: existing installs

The one-time step that encrypts a plaintext `watchtower.db` and `agentlog.db`, with its crash states, the way back, and what the Desktop shows. Code: `internal/dbencrypt`, `cmd/db_encrypt.go`, `DatabaseEncryptionStep` in `WatchtowerCore`. Spec: `docs/superpowers/specs/2026-10-21-db-encryption-design.md` §6. Overview: [db-encryption.md](db-encryption.md).

## When it runs

- **Launch order** (`AppState.migrateCompactOpen`): `db migrate` → encrypt → compact → open → daemon. On Linux the daemon runs the step at its start; on a Mac without the app the owner runs `watchtower db encrypt` ([who does what](db-encryption.md#the-daemon-and-a-mac-without-the-app)).
- **Due** (`dbencrypt.CheckDir`, reads only): either file has a plaintext header, or a crashed run's state is on disk (a `.encrypting` file, a pending sidecar beside an encrypted `watchtower.db`, an unfinished restore).
- **Not due:** `gave_up` after 3 counted failures under one CLI version; `restored` while this version's restore marker stands.
- **The key**, once for both files (`dbkey.Store.ForEncryption`): the one `dbkey.json` names, else the pending key of a crashed run, else a new one. A lost key is replaced while no database is encrypted; any other key failure ends the run with nothing written. `Store.Existing` itself commits a pending key that loads beside an encrypted `watchtower.db`, so every opener heals that crash state.

### What stops it

| Code | When |
|---|---|
| `daemon_running` | a daemon runs; `--force` overrides |
| `busy` | another run holds `dbencrypt.lock` (not waited for) |
| `in_use` | another process has the file open: the WAL checkpoint and the switch to `journal_mode=DELETE` get 2 s. An abort after the switch sets WAL back |
| `disk` | less free than 2 × (database + WAL bytes) of the due files, or the copy filled the volume |
| `unsupported_fs` | no atomic swap of two names (`fsutil.SwapFiles`), probed before anything is written. There is no two-rename fallback |

## The run

`watchtower.db` first, then `agentlog.db` (`encrypt.go`, `retire.go`, `state.go`):

1. The source connection sets `locking_mode=EXCLUSIVE` and runs one empty write transaction, so it holds the lock until the retire. Not `BEGIN EXCLUSIVE`: SQLite refuses `ATTACH` inside a transaction.
2. `db.ExportEncrypted` writes `<file>.encrypting` (`ATTACH … KEY` with both values bound, `sqlcipher_export`, `user_version` copied).
3. `db.VerifyCopy` checks the copy: cipher and quick integrity, goose version, schema count, row counts of the big tables. The copy of `watchtower.db` gets its `db_maintenance` record. Then WAL mode, fsync, and the connection is **closed** before the swap, so no `.encrypting-wal` is left. A failure deletes the copy.
4. `fsutil.SwapFiles` exchanges the two names and the directory is fsynced. From here to the end of this file's retire a SIGTERM is held.
5. `Pending.Commit` (after `watchtower.db`'s swap), then `db.VerifyKey` opens the swapped-in file.
6. **The retire**, still under step 1's lock: the old plaintext, now at `<file>.encrypting`, gets its first page zeroed, is cut to one page and fsynced; then the lock goes and the file is unlinked. A process that opened the plaintext before the swap and waited for the lock reads `SQLITE_NOTADB` and never writes into a file about to go.

**Invariant:** a plaintext file is retired only after its encrypted copy has its name, the key is committed and the key opened the copy in this run.

## Crash states

`dbencrypt.Inspect` reads them from the files, under `dbencrypt.lock`. F is either database.

| Found | Action |
|---|---|
| F plaintext, `F.encrypting` not plaintext | delete the temp, run the steps; the key is resumed, never minted twice |
| F and `F.encrypting` both plaintext | refused, both databases held back: a run's copy is never plaintext, so a person put an older copy back and either may hold the newer data. The database opens; no failure is counted |
| `dbkey.json.pending`, plaintext `watchtower.db`, no temp | run the steps with the pending key |
| F encrypted, `F.encrypting` plaintext, the key opens F | the retire |
| the same, with **proof** that the key is gone | the rollback, below |
| the same, but the key fails to **load** | nothing written; the run ends with the key error and is due again |
| F encrypted, a temp that is not plaintext | delete the temp |
| encrypted `watchtower.db`, only a pending sidecar whose key loads | commit it |
| a plaintext `F.encrypting` with F missing or empty | refused, `orphan_temp`: it may be the only copy. Every open refuses too (`db.CheckOrphanTemp`) |

- **Proof the key is gone:** a loaded key fails with `ErrWrongKey`, or neither `dbkey.json` nor `dbkey.json.pending` exists, read again under `dbkey.lock`.
- **The rollback** takes an exclusive `fcntl` lock on the dead-man byte of F's `-shm` (held: `in_use`, nothing changed), proves the loss again, removes F's `-wal`, swaps back, deletes the encrypted file and drops a pending key that names it. The step is due again.
- **The Linux daemon's run never rolls back.** It leaves that database, its original and the key files as they are. For `watchtower.db` the daemon's open then stops with the key error; for `agentlog.db` it goes on without agent analytics.

## Restoring the unencrypted copy

`watchtower db encrypt --restore-plaintext [--json]`, Desktop **Restore Unencrypted Copy…** (`DatabaseRestoreCenter`). Refused under an agent's markers and while the daemon runs; it acts only in the swapped state.

1. Proves that the key fails **permanently** for each swapped F (`key_works` or `key_unavailable` otherwise), takes the `-shm` lock, checks the plaintext copy (`copy_damaged`).
2. Writes the marker `dbencrypt.restore` (`restoring`), swaps back and sets the encrypted file aside as `F.unreadable-<stamp>`. With no encrypted database left, the key sidecars are set aside too; the Keychain item stays.
3. The marker then says `restored` for this CLI version, so the step is not due again until the next one.

A `restoring` marker makes the next `--restore-plaintext` or `--if-due` finish the restore first.

## `watchtower db encrypt`

`db encrypt [--check | [--if-due] [--force]] [--json]`; `--check` takes neither of the other two. It skips the root's schema upgrade. `--check` writes nothing; `--if-due` runs only when due; `--force` runs beside a daemon and past the failure cap. Not refused under an agent (`TestDBEncrypt_NotRefusedUnderAgent`).

- **Exits:** 0 encrypted, `not_due`, `restored`; 1 any error, `orphan_temp`, two plaintext files, `restore_unfinished`, `gave_up`; 2 `disk`; 3 `daemon_running`; 4 `interrupted`; 5 `in_use`; 6 `busy`; 7 `unsupported_fs`.
- **`--check --json`:** `due`, `reason` (`plaintext`, `leftover` or empty), `files`, `db_bytes`, `wal_bytes`, `free_disk_bytes`, `needs_disk_bytes`, `disk_ok`, `skipped` (`gave_up`, `restored` or empty; older CLIs also say `no_keychain`), `failures`, `swapped`, `restore_offered`. A check that fails prints `{"encrypted":false,"error":"…"}`, exit 1.
- **A run with `--json`** prints `{"phase":"encrypt"}` before the first export, and the result as the **last** stdout line on every outcome: `encrypted`, `files`, `key_id`, `skipped`, `reason`, `error`, `bytes`, `duration_ms`, `failures`, `gave_up`, `plaintext_copies` (`name`, `bytes`).
- **`--restore-plaintext --json`:** `{"restored":true,"files":[…],"set_aside":[…]}` or `{"restored":false,"error":"<code>","message":"…"}`.
- **The failure cap** (`db.EncryptMaxFailures`, 3 per version, counted in `db_maintenance`): export and verification failures and any failure from the swap to the retire count. Busy, disk, in use, interrupted and a key that does not load do not, nor does a process killed for lack of memory. `--check` reads the counter immutably and as 0 beside a live WAL; the run reads it again before it takes the key (`recheckCapRW`).
- Goldens: `cmd/testdata/db_encrypt_answers/*.json`, decoded by `DatabaseEncryptionAnswerDecodingTests`.

## `watchtower db plaintext-copies`

`db plaintext-copies [--json]` lists, `--delete NAME…` deletes (`cmd/db_plaintext_copies.go`, `dbencrypt.FindCopies`/`DeleteCopies`).

- A copy is a regular file directly in the workspace folder with a plaintext SQLite header, other than the two databases, their companions and the `.encrypting` files. Only headers are read.
- `--delete` checks every name again and deletes all or none (`not_a_copy`), with their companions. It is refused under an agent's markers.
- `--json`: `{"copies":[…]}`, `{"ok":true,"deleted":[…]}` or `{"ok":false,"error":"<code>","message":"…"}`. Goldens: `cmd/testdata/plaintext_copies_answers/`.

## The Desktop

- **The step** (`DatabaseEncryptionStep`, `ProcessEncryptionCLI`): `--check` (30 s), then, when due and the disk suffices, `chat shutdown`, the daemon stop and `--if-due` with no timeout. Daemon starts are gated meanwhile (`databaseEncryptionInProgress`, [tray-daemon-lifecycle.md](tray-daemon-lifecycle.md)). The splash shows the size and the time. **Skip for now**, from 15 s, sends SIGTERM and 10 s later SIGKILL; the launch goes on plaintext and the step stays due. A quit ends the child the same way. A failure never fails the launch.
- **Notices** (`DatabaseEncryptionCopy`, the detail header's slot, once per launch): disk, in use, failed, gave up, no atomic swap. Everything else is only logged. Order in the slot (`LaunchDatabaseNotice.current`): the daemon banner hides it; then this notice, the done notice, compaction's.
- **The done notice** (`EncryptionDoneCenter`): after a run whose files include `watchtower.db`. The key id is kept in `UserDefaults` (`database.encryptionDone.keyID`), and the notice shows across launches while the sidecar names that key, until **Prepare to move to a new Mac…** or ✕. With plaintext copies it adds their names and **Delete N plaintext backups (<size>)…** behind a confirm. A command that gives no answer shows `DatabaseEncryptionCopy.commandFailedLine` and logs the details; a raw Go error is only logged, since it may carry a path.
- **The key screen.** An encrypted `watchtower.db` with only a pending sidecar, or beside a plaintext temp (`DatabaseKeyFailure.encryptionUnfinished`), is never key loss. **Try Again** re-runs the launch's database steps, which commit or retire. **Restore Unencrypted Copy…** shows only when the check said `restore_offered`; `key_works` then runs Try Again's path. The restore has no timeout: a quit kills it and the next launch resumes from the marker.

## Other processes during the step

- A daemon launchd starts meanwhile fails its open, and the launch's `ensureDaemonRunning` brings it back.
- An idle `watchtower mcp` server holds no handle; a busy one makes the step `in_use`. After the step it keys its next connection.
- Hooks wait their 500 ms or 1 s and fail open. One that opened before the swap meets the retired file and fails open too.
- Time Machine: the folder is excluded and the plaintext is zeroed before it is unlinked. Earlier backups, local snapshots and freed blocks keep what they held.
