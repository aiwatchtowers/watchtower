# Database encryption

`watchtower.db` and `agentlog.db` are encrypted with SQLCipher under one key per workspace. On a signed Mac build the key is bound to the Mac: a Secure Enclave key wraps it in the Keychain. On Linux and in unsigned builds the key is a file beside the database. New workspaces are created encrypted; an older plaintext install is encrypted once, at launch. Account sign-ins are sealed inside the database.

Design: `docs/superpowers/specs/2026-10-21-db-encryption-design.md`. Guide: [database cannot be unlocked](../guide/troubleshooting/database-cannot-be-unlocked.md), [privacy](../guide/concepts/privacy.md).

| Part | Covers |
|---|---|
| [db-encryption-engine.md](db-encryption-engine.md) | `internal/sqlcipher`, the GRDB fork, the interop test, upgrading the engine, build and CI |
| [db-encryption-keys.md](db-encryption-keys.md) | the key's kinds and files, how a key is created, `db.KeySource`, the failures and who shows which, `cache_size`, the CLI helper bundle |
| [db-encryption-recovery.md](db-encryption-recovery.md) | `db shell`, `db key status`, `db start-fresh`, the recovery file and phrase, the Desktop's key screens, moving to a new Mac |
| [db-encryption-existing-installs.md](db-encryption-existing-installs.md) | `db encrypt`: the one-time encryption, crash states, rollback and restore, `db plaintext-copies`, its notices |

## Rules that hold everywhere

- **The header decides how a file opens**, for each new connection, not a setting. `dbfile.Classify` reads 16 bytes: `SQLite format 3\0` is plaintext, any other non-empty file is encrypted, a missing or empty file is new. `dbkey.json` only names the key's provider.
- **No process creates a new key while an encrypted database exists.** A lost key is never replaced beside an encrypted file.
- **Only Go creates, wraps or writes keys.** The Desktop reads them. The one key file Swift writes is a chosen recovery file, `dbkey.recovery`.
- **An unknown error is never read as key loss.** Only key loss, a wrong key and a damaged database file offer Start fresh (a damaged `dbkey.json` does not), and Start fresh renames files, it deletes nothing.
- **A plaintext file is retired only** after its encrypted copy has its name, the key is committed and the key opened the copy in this run.
- **Key bytes** never enter a DSN, argv, a log or an error text.
- `sqlite3` cannot read an encrypted file: use `watchtower db shell`.
- Not encrypted: the phone's replica (sealed by the E2E pairing, under iOS Data Protection) and the hub's sidecar database (`internal/hub/state`).

## Files in the workspace

| File | What |
|---|---|
| `watchtower.db`, `agentlog.db` | both under the same key |
| `dbkey.json` | the sidecar: `format`, `key_id` (32 hex), `kind`, `created_at`, optional `restored_at`; no secret |
| `dbkey.json.pending` | the same for a key not yet committed |
| `dbkey.dev` | the key itself, for the kind `dev` only |
| `dbkey.recovery` | the key sealed under the recovery phrase |
| `dbkey.lock`, `dbencrypt.lock` | flocks: creating or changing a key, the encryption step |
| `<file>.encrypting` | the encrypted copy being made, and after the swap the old plaintext |
| `dbencrypt.restore` | the marker of a restored unencrypted copy |
| `*.stale-<stamp>`, `*.unreadable-<stamp>` | files set aside, never deleted |

<a id="sign-ins-in-the-database-994"></a>
## Sign-ins in the database

Account sign-ins are rows of the table `account_secrets` in `watchtower.db`. Spec: `docs/superpowers/specs/2026-12-25-tokens-in-db-design.md`.

- **Kinds** (`internal/secretstore`): `slack_token`, `google_token` (Calendar and Gmail share it), `google_credentials`, `jira_token`, `linear_token`, `imap_credentials`, `caldav_credentials`, `mcp_secret`, `jira_client`, `linear_client`, `outlook_client`.
- **Still files:** AI provider keys `<provider>.key` (`internal/providers/apikey.go`), the chat connectors file (`internal/chat/connectors.go`), company bundles and the hub's files ([files-outside-db.md](files-outside-db.md)).
- **Sealing** (`internal/db/secrets.go`): AES-256-GCM under `HKDF-SHA256(database key, "watchtower/account-secrets/v1")`, with kind and id as associated data. Values are sealed on a plaintext database too. A read never creates a key, a write does (`ForNew`). Writes are full-synced.
- **One store.** Nothing writes a sign-in file; with no backend installed every call is an error. A value never reaches a log, an error text, argv or an unsealed column.
- **Errors.** `secretstore.ErrSignInAgain`: the saved value cannot be read (a lost or other key). `ErrUnavailable`: not now (a locked Keychain); nothing changes.
- **Locks.** Each sign-in has a lock file under its old file name plus `.lock`; a client record locks with the sign-in it serves. Refresh and removal hold it. A removal that cannot get it within a minute removes nothing (`cmd/signin_lock.go`).
- **Importing old files** (`internal/secretstore/move.go`): at first use, and the daemon imports every `<kind>_<id>.json` at start (`MoveAll`, orphans too). The newer of file and row wins; the row is written and read back before the file is deleted (not overwritten). On any failure the file stays and its value is used, except that a newer row that cannot be read now is an error. A file an older running Watchtower writes later is imported too.

### What loses the sign-ins

- A lost key: Start fresh, Restore Unencrypted Copy, or another Mac without the recovery phrase. Sign in to each account again. With the phrase nothing is lost.
- A move to a new Mac before the database is encrypted: a plaintext database has no recovery phrase.
- A database restored from an older copy holds rotated tokens that no longer work.
- An older Watchtower version looks for the files, so going back means signing in again.

<a id="stage-3--existing-installs-as-built-board-1279"></a>
## Existing installs

At launch the Desktop runs `db migrate`, the one-time encryption, compaction, then opens the database and starts the daemon. The step, its crash states and its notices are in [db-encryption-existing-installs.md](db-encryption-existing-installs.md).

## The daemon and a Mac without the app

- **A locked Keychain** (before the first login after a restart): `sync --daemon` writes `daemon.pid`, then retries the open every 30 s with one log line, until the key comes or it is stopped. It waits with a plaintext database too, because that key seals the sign-ins and most accounts are wired once, at start.
- **A permanent key failure**: the daemon logs the sentence and a restart hint (`daemonKeyStopHint`) and exits 0, so launchd stops relaunching it. Other failures exit 1 ([who sees which failure](db-encryption-keys.md#who-sees-which-failure)).
- **The Linux daemon runs the encryption** at start, before it opens the database (`encryptAtDaemonStart`, `cmd/sync_encrypt.go`). It logs what it encrypted, with a warning that a backup needs `dbkey.dev` and `dbkey.json`, or why it did not finish. A failure never stops the daemon by itself. `in_use` is retried 12 times, 5 s apart. It never replaces a key that does not load, never makes a new key when the key files are gone and the database holds sign-ins (`refuseLostSignIns`, `ErrKeyMissing`), and never rolls a swap back (`Options.KeepLostKey`).
- **A Mac without the app**: the daemon never runs the step. While it is due it logs once at start "The database is not encrypted yet. Stop the background sync and run `watchtower db encrypt` to encrypt it." (`logEncryptionDue`).
- **`watchtower service install`** kickstarts a LaunchAgent that is loaded with the same plist but not running, in the domain it is loaded in (`gui/` or `user/`).

## Upgrading the engine

Go and Swift move to a new SQLCipher together, and the interop test is the gate. The steps are in [db-encryption-engine.md](db-encryption-engine.md#upgrading-the-engine).

## Limits

- **With a `dev` key the key lies beside the database.** It protects a copied database file, not a copied folder: a workspace copied whole opens elsewhere, sign-ins included. A backup of a Linux database needs `dbkey.dev` and `dbkey.json` with it.
- Nothing here protects from a program running as the user.
- Keys are never pruned: those set aside by a restore, a rollback or Start fresh stay in the Keychain access group.
- An older Watchtower cannot read a database once it is encrypted. Problems are fixed forward, never by a downgrade.
- The `chmod 600` sentence of an exposed key file is also shown when a socket, a link or a folder stands in place of `dbkey.dev`, where `chmod` does not help.
