# Database encryption: tools, recovery and key screens

The commands that read or repair an encrypted workspace, the recovery phrase, and what the Desktop shows when it cannot open the database. Overview: [db-encryption.md](db-encryption.md). Guide: [database cannot be unlocked](../guide/troubleshooting/database-cannot-be-unlocked.md).

## `watchtower db shell`

`cmd/db_shell.go`, `internal/dbshell`: `db shell [--write] [--file PATH] [-c SQL | < file.sql] [--json|--tsv]`. Statements end in `;`; dot-commands are `.tables`, `.schema [table]`, `.mode table|tsv|json`, `.timer on|off`, `.quit`/`.exit`. It skips the root's schema upgrade.

- **Read-only by default**, through `db.OpenReadOnly`: `mode=ro` (SQLite enforces it) plus `query_only`. A denylist over `query_only` alone can be bypassed (`PRAGMA rekey` ran), so keep `mode=ro`. `--write` opens through `OpenExistingRW`.
- **Refused in every mode** (`dbshell.Check`): the key pragmas (`key`, `rekey` and their hex and text forms, `kdf_iter`, `fast_kdf_iter`, anything starting `cipher`), `sqlcipher_export` and `ATTACH … KEY`. So no re-key and no unencrypted copy.
- **Refused read-only:** `ATTACH` and `VACUUM` (they create files even on a read-only handle), and assignments to `query_only`, `journal_mode` and `locking_mode`.
- `--file PATH` opens another Watchtower database: plaintext as it is, encrypted with the key its `dbkey.json` names. With no sidecar it is refused.
- A repo-built CLI has no entitlement, so it is refused on the installed app's database.

## `watchtower db key status`

Read-only, never prints key bytes, skips the schema upgrade. It prints the database line, the key id's first four characters and dates, each file's state, the Keychain's state, the recovery phrase's state, and the count of **other Watchtower keys** in this Mac's access group (marked set aside when a file here names them; nothing deletes them).

`--json`: `kind` (`mac|dev|none`), `key_id` (in full: a name, not a secret), `created_at`, `files`, `keychain` (`ok|locked|missing|no_entitlement|unsupported|corrupt|error`), `other_keys` (`key_id`, `set_aside`), `recovery` (`ready|absent|corrupt|unreadable|other_key`, the words of Swift's `RecoveryFileState`), `recovery_created_at`, `restored_at`.

## `watchtower db start-fresh`

Sets aside a database this Mac cannot unlock and lets Watchtower start empty.

- **Refusals, in order:** an AI agent's markers (`refused_under_agent`), a running daemon (`daemon_running`), then a database that does not need it: plaintext, absent or one that opens (`not_needed`). Any other key failure keeps its own code, an unfinished encryption is `encryption_unfinished`, anything else is `failed`. So a good, locked or wrong-build database is never set aside.
- **What it does**, under `dbkey.lock` and after the same check again: renames `agentlog.db` with its companions, the `dbkey.*` files, then `watchtower.db`'s `-wal`/`-shm` and **last** `watchtower.db` to `<name>.unreadable-<UTC stamp>`. It never overwrites and never deletes. A WAL keeps its pairing (`<main>.unreadable-<stamp>-wal`), so renaming the files back works.
- **Stopped part-way:** until the last rename the workspace still reads as needing Start fresh, so running it again finishes the job under the stopped run's stamp. `failed` lists what was set aside so far.
- `--json`: `{"ok":true,"set_aside":[…]}` or `{"ok":false,"error":"<code>","message":"…"}`.
- **Limit:** only the daemon is detected, through its pid file. Another process that opened the database before the key went missing keeps its handle on the renamed file.

## The recovery file and the phrase

- **Format** (`internal/dbkey/recovery.go`): `dbkey.recovery`, 0600 JSON, the key under AES-256-GCM with a PBKDF2-SHA256 key (600 000 iterations; a reader accepts 600 000 to 5 000 000 and refuses anything else as corrupt). The associated data binds every header field, so editing any of them fails the open.
- **Phrase** (`phrase.go`): 24 base32 characters (120 random bits) in six groups of four. Spaces, tabs, dashes and lowercase are accepted; anything else is `ErrNotAPhrase` before any derivation. It is never in argv, a log or an error, and Go zeroes its buffer. On the Mac's pasteboard it is marked concealed and kept to this Mac, and cleared after two minutes or on quit, only if the pasteboard still holds it.
- **Create** (`db key recovery create`; Desktop **Prepare to move to a new Mac…**): needs a `mac` key that loads and an encrypted database, else `not_needed` (a `dev` key moves with the folder). Creating again replaces the file, and the old phrase stops working with it.
- **Forget** (`db key recovery forget`; **Forget Recovery Phrase…**) deletes the file. Copies of the folder made earlier keep theirs.
- The file is tied to `key_id`, so one made before the encryption of an existing install stays valid.

### Unlock

`Store.Unlock`; `db key recovery unlock [--phrase-stdin] [--json]`; the key screen's **Enter recovery phrase…**. `Store.UnlockPrecheck` runs steps 1-5 without the lock first, so the file is checked before the phrase is asked for. Under the lock:

1. a `dev` key or a plaintext database: `not_needed`;
2. the entitlement, before any Keychain call;
3. a key that already loads is tried on `watchtower.db`: it opens it, "already unlocked"; it does not, `wrong_key` (a phrase cannot help);
4. the recovery file: `recovery_missing`, `recovery_corrupt`;
5. its `key_id` against the sidecar's: `other_key` (with no sidecar the file's id is used);
6. normalize the phrase, derive, open the seal: `not_a_phrase`, `wrong_phrase`. There is no lockout;
7. `db.VerifyKey` must open `watchtower.db` before anything is written: `other_key`, or `failed` for any other error;
8. delete items left under this key id, then create this Mac's two items for the **same** key;
9. rewrite `dbkey.json` with `restored_at` and read the key back. `dbkey.recovery` stays.

A crash before step 8 writes nothing. After it, a re-run deletes a lone Secure Enclave key and creates both items, or finds the key loading and answers "already unlocked" (`restored_at` is then not written). Two unlockers at once: the flock serializes them.

Error codes: `not_a_phrase`, `wrong_phrase`, `recovery_missing`, `recovery_corrupt`, `other_key`, `not_needed`, `busy`, `no_terminal`, `refused_under_agent`, `failed`, plus the key codes.

## Refused under an AI agent

`db shell --write`, `db key recovery create` (it prints a secret), `unlock` and `forget`, `db start-fresh`, `db encrypt --restore-plaintext` and `db plaintext-copies --delete` refuse under every marker of AGENT-07's `refuseUnderAgent` and write nothing. They are not Desktop-confirmed gestures: the marker refusal is the whole check. Tests: `TestDBShell_WriteRefusedUnderAgent`, `TestDBKeyRecovery_RefusedUnderAgent`, `TestStartFresh_RefusedUnderAgent`. Read-only `db shell`, `db key status` and `db encrypt` work under an agent.

## The Desktop's key screens

- **Where.** A key failure on the launch open or onboarding's open routes the main window to `Navigation.Screen.databaseKey`: `DatabaseKeyView` over the pure `DatabaseKeyScreenModel`, strings in `DatabaseKeyCopy`. Try Again and Check Again re-run the open that failed.
- **Variants** are `DatabaseKeyFailure` × `RecoveryFileState`, read each time the screen shows:

| Failure | Buttons (default first) |
|---|---|
| key missing, recovery file ready | **Enter recovery phrase…**, Choose recovery file…, Start fresh, Quit |
| key missing; no recovery file, a damaged one or another database's | **Choose recovery file…**, Start fresh, Check Again, Quit |
| wrong key, or a damaged database | **Report a Problem…**, Start fresh, Quit (Check Again would only loop) |
| locked | Try Again, Quit |
| not this build | Quit only |
| exposed key file, Keychain error, damaged sidecar | Try Again, Report a Problem…, Quit |
| an unfinished encryption | the same, never Start fresh; in the swapped state also **Restore Unencrypted Copy…** ([existing installs](db-encryption-existing-installs.md#the-desktop)) |

- A CLI code the sheet or Start fresh does not know stays on screen with its sentence.
- **Start fresh** confirms in an alert whose default is **Cancel**, runs `db start-fresh --json`, then onboarding from **Purpose** with no open database; the new key comes from onboarding's `workspace init`.
- **Enter recovery phrase…** pipes the phrase to `db key recovery unlock --phrase-stdin --json`. Its model lives in `AppState`, so a running unlock survives the sheet.
- **Save Recovery File… / Choose recovery file…** serve a move without Migration Assistant. Save writes the chosen place directly, because a temporary file beside it in Downloads would raise a privacy prompt. Choose checks the header and key id (`DatabaseRecoveryFile.install`), then renames the file into the workspace. A different usable file already there is kept as `dbkey.recovery.replaced-<uuid>` until **Continue** after an unlock, since the header cannot tell which file a phrase opens. A refused file changes nothing.
- **Settings → System → Database** (`DatabaseSettingsSection`, `DatabaseRecoveryCenter`, owned by `AppState` so a phrase on screen survives closing Settings): the status lines, and **Prepare to move…** and **Forget Recovery Phrase…** for a `mac` key only. A `mac` key that does not load adds the key screen's title and hides Prepare. A recovery command that cannot run shows `DatabaseKeyCopy.recoveryCLIFailed(reason:)`.
- **Home card** "Your Watchtower data is locked to this Mac. …": once after onboarding, for the `mac` key that onboarding minted (`RecoveryPhraseCardMemory.eligibleKeyID`), never restored, with no recovery file. A re-run of onboarding records only another key than the one it started on (`AppState.onboardingStartKeyID`). **Not Now** dismisses it for that key for good. An encrypted existing install gets the done notice instead.

## Moving to a new Mac

- **Migration Assistant carries the folder:** the encrypted database with its sign-ins, `dbkey.json`, `dbkey.recovery`, the remaining secret files and Memory. It does not carry the key, so the new Mac needs the recovery phrase.
- It also carries the hub's identity file and phone list ([go-hub.md](go-hub.md)). The Unlocked text and the guide tell the owner to pair the phone again, which is safe either way. Whether that is needed, and what happens when both Macs run the hub, has not been checked on two Macs.
- A Time Machine restore brings no Watchtower data. If Migration Assistant drops the backup exclusion, `db migrate` puts it back before it opens the database, so also while the key is missing ([time-machine-exclusion.md](time-machine-exclusion.md)).

## Fixtures

- `internal/dbkey/testdata/recovery_fixture.json` pins the header rules and the phrase normalization (Go writes it, Swift `DatabaseRecoveryFixtureTests` parse the header; Swift never derives or decrypts).
- `cmd/testdata/recovery_answers/*.json` pins every `--json` answer of the recovery commands (`RecoveryAnswerDecodingTests`); `cmd/testdata/dbkey/` the status answers.
