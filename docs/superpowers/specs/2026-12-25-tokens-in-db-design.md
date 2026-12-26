# Sign-ins move into the database — design

For #994. Board: group #3608.

## Problem

Every sign-in is a plain JSON file (mode 0600) next to the database: `slack_token_<id>.json`, `google_token_<id>.json`, `mcp_secret_<id>.json` and others. The database is encrypted on new Macs; these files are not. Whoever copies the folder gets working sign-ins.

## Goals

- Sign-ins live in the workspace database, sealed a second time inside it.
- One mechanism on macOS and Linux, whether or not the database file itself is encrypted.
- Existing sign-ins move over by themselves. An interrupted move loses none.
- As little new code as possible: the stores keep their names and methods, so most of their ~80 callers stay as they are. The exception is `Exists`: it now returns an error too, so a busy database never reads as "no sign-in", and its about 28 callers in `cmd` change.
- Linux databases are encrypted too: a new one from the start (#3620), an old one at the next daemon start (#3694).

## Non-goals

- AI provider keys (`<provider>.key`, `internal/providers/apikey.go`) and the chat connectors file (`internal/chat/connectors.go`): not account sign-ins. They stay files, and the guide says so.
- The always-on hub's own files (`<hub dir>/oauth/…`, `dpop_google.json`, its identity): they belong to a host, not to a workspace database.
- Protection from a program that already runs as the user. It can ask for the key as Watchtower does.
- Erasing the old files' blocks from the disk: the files are deleted, not overwritten.

## Decisions

- D1. Sign-ins go into the database, with a second layer of encryption on each value. — ask #3055
- D2. They go into the database even when the database file is not encrypted. — ask #3055
- D3. Two storage mechanisms are not supported. — ask #3055
- D4. Encrypting the database on Linux is part of this work. — ask #3055
- D5. Minimal code, and similar behaviour on every platform. — ask #3055
- D6. An existing Linux database is encrypted automatically, without `watchtower db encrypt`; the key stays in `dbkey.dev`. — ask #3109
- D7. After that step a copy of the database is useless without `dbkey.dev`, and Linux has no recovery phrase. The step still runs by itself, and the daemon's log, `db key status` and the guide say: keep `dbkey.dev` with the backup. — ask #3154
- D8. A Mac without the app keeps the manual command. — ask #3154
- D9. `db key status` on Linux no longer says "not bound to this Mac", and the permissions of `dbkey.dev` are checked when it is read. — conversation
- D10. A plaintext `<file>.encrypting` beside a missing or empty database is the only copy of the data. No empty database is created there, on Linux and on a Mac: every command and the daemon refuse, name the file, and wait for a person. — ask #3184
- D11. When the database is already swapped to the encrypted one and `dbkey.json` is gone, the automatic step changes nothing and the daemon stops with the missing-key error. The manual `watchtower db encrypt` still goes back to the plaintext original, as today. — ask #3184
- D12. A kill while the key is being made leaves only `dbkey.json.pending`. The step does not touch it: the database stays plaintext and usable, and the log names the ways out (A8). — ask #3184
- D13. A plaintext `<file>.encrypting` beside a plaintext `<file>` is never deleted, on Linux, on a Mac and in the manual command: the encryption is refused, both files stay, and the database opens as usual. — ask #3191

### Author's choices (the owner confirms in this review)

- A1. **A lost database key also loses the sign-ins.** After "Start fresh", after "Restore Unencrypted Copy" (offered only when the key is gone for good), or on another Mac without a recovery phrase, every account must be signed in again. Today the files survive all three. This follows from D1: a sign-in that opens without the key is not protected by it. **With a recovery phrase nothing is lost:** the phrase restores the same database key, so the rows open, and "Your accounts keep working" stays true.
- A2. **Going back to an older version means signing in again.** The old version looks for files that are gone. **On Linux a version without database encryption cannot open the database at all** after the automatic step, as on a Mac after its first launch, and no command makes the database plaintext again. The way back is a copy of the workspace folder made before the update. The user must read this before the update, so `headless-host.md` says it in a new paragraph "Before you update" (stop the sync, copy the folder, then update), and the text of PR #1334 has an "Upgrade note" paragraph for the release notes, which the owner confirms at the release. The success line in the log says it again.
- A3. On Linux, and in a Mac build without Keychain access, the key is a file beside the database (`dbkey.dev`, as today for such Mac builds). That protects a copied database file, not a copied folder. The guide says this in plain words.
- A4. A Mac build without Keychain access may now encrypt an existing database as well; today it is skipped with `no_keychain`. Such builds are development and unsigned ones. They use the same key file as Linux, so a separate rule for them would be extra code (D5).
- A5. An old file is still read until its move succeeds. This is the migration, not a second store: nothing writes a file any more.
- A6. The inventory contracts listed under "Contracts that change" get new wording. Their promises stay; only the place of storage changes.
- A7. **Moving to a new Mac before the database is encrypted loses the sign-ins.** Today the files travel with the folder. The app encrypts an existing database at its first launch, so this concerns only an install where that step was skipped or failed, or a Mac without the app. A recovery phrase cannot be made in that state (see "The recovery phrase"), and the guide says: let the encryption finish and make a phrase before you move. Making the phrase work for a plaintext database would need a second way to verify a key and a new screen.
- A8. **The automatic step never replaces a lost key.** A key existed here when `dbkey.json`, `dbkey.json.pending` or `dbkey.dev` is present, or `account_secrets` holds a row. If one did and it does not load now, the database stays plaintext and the log says why. A pending key of a crashed run that loads is used, as today. Without this rule the step would mint a new key, and a user who later puts the old `dbkey.dev` back would overwrite the only key of the whole database. A new sign-in makes a new key, as F10 says, and the next daemon start encrypts. The manual command still replaces a lost key: there a person asked for it. A replaced key file is never overwritten: whenever a new key is made while a `dbkey.dev` is there, also one without its `dbkey.json`, the old file is renamed to `dbkey.dev.stale-<time>` first, because an encrypted backup may need it. The cost: such a database stays readable until the user acts, so the log line at every start names the ways out: put the old key file back, sign in to an account again, or run `watchtower db encrypt`. A new key can be made after that line: by a new sign-in, by an old sign-in file that moves into the database, or by the next start once every key file is out of the folder. So the line first says: "Stop the background sync first. If dbkey.json or dbkey.dev was made after this line was logged, or a dbkey file with .stale- in its name has appeared since, a new key is in use: change no dbkey file." A new key can also be as old as the line. So the line then has whatever is there under the name of the old file moved out of the folder and kept, also when that file was missing: "Otherwise, move any dbkey.json that is there out of the folder and keep it, then put the old dbkey.json back in the workspace folder", the same for `dbkey.dev`, and "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then put the old key files back in the workspace folder" for both.
- A9. **A `dbkey.dev` that others can read is refused, not repaired.** The key may already be copied, so a silent `chmod` would hide it. The error names the file and the command `chmod 600`. The cost: a key file restored from a backup with mode 0644 keeps an encrypted database closed until the user runs that command. It is never a lost key: nothing is set aside and Start fresh is not offered.

## Approaches

1. **Keep the store types, change what is under them (chosen).** A small package holds "read / write / delete the value of (kind, account)", and `internal/db` supplies the implementation. Callers do not change.
2. **Give every store a `*db.DB`.** More explicit, but it changes ~80 call sites, and `internal/slack` and `internal/oauthclient` cannot do it: `internal/db` imports both, so it would be an import cycle.
3. **One Keychain item per sign-in.** macOS only, so Linux would need a second mechanism. D3 rules it out.

## What changes

### 1. The table

Next free migration number (00267 today), plain SQL:

```sql
CREATE TABLE account_secrets (
    kind       TEXT    NOT NULL,
    account_id INTEGER NOT NULL,
    sealed     BLOB    NOT NULL,
    updated_at TEXT    NOT NULL,  -- UTC, milliseconds
    PRIMARY KEY (kind, account_id)
);
```

No foreign key: accounts live in several tables, and a purge deletes sign-ins and rows in its own order. No CHECK on `kind`, so a new connector needs no table rebuild. In the always-on journal the table is class `Never`: it does not leave the Mac in the journal, a seed or a config record.

| kind | today's file |
|---|---|
| `slack_token` | `slack_token_<id>.json` |
| `google_token` (Calendar and Gmail share it) | `google_token_<id>.json` |
| `google_credentials` | `google_credentials_<id>.json` |
| `jira_token` (OAuth or API token) | `jira_token_<id>.json` |
| `linear_token` | `linear_token_<id>.json` |
| `imap_credentials`, `caldav_credentials` | `imap_credentials_<id>.json`, `caldav_credentials_<id>.json` |
| `mcp_secret` | `mcp_secret_<id>.json` |
| `jira_client`, `linear_client`, `outlook_client` | `<vendor>_client_<id>.json` |

The value is the same JSON the file held.

### 2. The seal

- AES-256-GCM from the Go standard library, as `internal/dbkey/recovery.go` uses. Format: one version byte (`1`), a random 12-byte nonce, the ciphertext with its tag.
- Key: HKDF-SHA256 of the workspace database key with info `watchtower/account-secrets/v1`. The database key itself never seals a value.
- Associated data: `watchtower/account-secrets/v1`, the kind and the account id, separated by zero bytes. A row copied to another account or kind does not open.
- The key comes from the installed `db.KeySource`. Reading uses `Existing` and never creates a key. Writing uses `ForNew`, which returns the existing key or creates it. `db encrypt` later uses that same key, so encrypting the database changes nothing here.

**Lost key beside a plaintext database.** Today `ForNew` refuses when the key is gone and any database file is present. The user could then never sign in again. It will refuse only when an *encrypted* database file is present (`encryptedPresent` already exists). Otherwise it sets the old key files aside, as it does today for an empty folder, and creates a new key. Two states count as gone: the key is missing (`ErrKeyMissing`), or `dbkey.json` or the key file is damaged (`ErrSidecarCorrupt`). These are the two that `replaceStale` already handles for an empty folder. In both, reading a sign-in says "sign in again", and the next sign-in works. A locked Keychain, a missing entitlement or a file that cannot be read changes nothing: the key may still be good. `db encrypt` follows the same rule. Without it, a folder brought to a new Mac before encryption would have a `dbkey.json` whose key is not there, and the encryption step would fail at every launch.

**What Watchtower says about encryption.** A workspace can now have a key while its database is plaintext. `watchtower db key status` takes its "Database" line from the kind of the key, so it would say "encrypted" about a readable file. It will take the line from the state of `watchtower.db`, which it already reads: a plaintext file is "not encrypted", whatever key lies beside it, with "sign-ins are sealed" added when there is a key. The Mac's Settings line already goes by the file (`DatabaseKeyStore.status(forDatabaseAt:)` returns `.plaintext` before it looks at the key); a test will pin that.

**The recovery phrase.** It restores the database key itself, so it restores the sign-ins of an encrypted database with no new code. One rule changes: beside a plaintext database `CreateRecovery` would make a phrase that `Unlock` later refuses. `CreateRecovery` will refuse while `watchtower.db` is plaintext, with "encrypt the database first".

### 3. The code

- `internal/secretstore` (new, imports only `fsutil`): `Item{Dir, Kind, AccountID, File}` with `Load`, `Save`, `Delete`, `Exists`, `Lock`, `CheckWritable`, and `SetBackend`. With no backend installed every call is an error; it never falls back to a file.
- `internal/db/secrets.go` (new): the backend, installed in `cmd/root.go` beside `db.SetKeySource`. Each call opens the existing database, does one statement or one short transaction, and closes it. No handle is cached, so none goes stale when `db encrypt` replaces the file. Writes use `PRAGMA synchronous = FULL` and `PRAGMA fullfsync = ON`, so a saved token survives a power cut.
- The stores in `slack`, `calendar`, `gmail`, `jira`, `linear`, `imap`, `caldav`, `externalmcp` and `oauthclient` keep their constructors and other methods and call an `Item`. `Path()` goes away; its few users change.
- `Lock` keeps today's lock file, `<old file name>.lock`. An older process that is still running therefore excludes a new one.
- A store must not save inside a database write transaction: it would wait on itself. No direct caller does so today, and the doc comment forbids it.

### 4. Moving the old files

`Load` first looks for the old file. If there is one:

1. Try the account's lock without waiting. If it is busy (often this same process holds it), return the newer of file and row, and change nothing.
2. In one transaction, write the sealed row, unless the row is newer than the file.
3. Read the row back, open the seal, and compare it with what was written.
4. Delete the file and sync the folder.

`Save` writes the row and then deletes the old file. `Delete` removes both. `Exists` is true for either.

The daemon runs the same step for every account at start, so accounts nobody reads move too. A CLI-only install moves each sign-in at its first use.

**Which is newer** is the file's modification time against the row's `updated_at`. A file newer than its row was written by an older Watchtower still running; it wins. A file older than its row was left by a crash before step 4; the row wins and the file is deleted.

**Older one-account files** (`google_token.json`, `gmail_token.json`, `jira_token.json`): `cmd/google_legacy.go` and `cmd/jira_legacy.go` rename them to the account's file today. They will save the content into the account's row and then delete the file, with the same conditions as today (an existing account token wins; a file held by a purge stays). The Slack token in `config.yaml` already goes through `Save`.

### 5. Refresh tokens that work once

Some services give a new refresh token on each refresh, and the old one stops working. If the new one cannot be saved, the account is signed out. So before a refresh that saves its result (Slack, Jira, Linear, Outlook, MCP servers) the code calls `CheckWritable`, which writes the current value back to its row. That proves the key, the database lock and the disk. If it fails, no refresh is sent and the old token stays good. If the save after the refresh fails, it is tried once more, as Slack does today.

Outlook (`outlookAuthenticator` in `cmd/sync.go`) today reads, refreshes and saves without a lock, and only logs a failed save. It will hold the account lock over all three steps, and `watchtower outlook` will hold it for its save. A refresh that started before a new sign-in then cannot overwrite it. If both saves fail, the log line stays, as today.

**Every removal takes the account lock.** Today the purge and the removal of a Linear account do. The removal of a Jira, Outlook or MCP account does not, so a refresh in flight can save its token after the delete, and a working token stays behind for an account that is gone. Every command that deletes a sign-in (`remove`, `logout`, the always-on config and unlink steps) will hold the lock while it deletes. A refresh that waited for the lock reads again, finds nothing and saves nothing. If the lock is not free within a minute, the removal fails with an error and deletes nothing, as for Linear today.

### 6. Desktop

`JiraQueries.isConnected()` looks for `jira_token*.json` in every workspace folder. It will take the open database and ask: is there a `jira_accounts` row whose status is not `removed` or `purged`? Its five callers pass the database. Swift never opens a sealed value.

`internal/company/discover.go` reads `google_credentials_<id>.json` and `<vendor>_client_<id>.json` directly; it will use the stores.

### 7. Linux encryption (#3620)

- `dbkey.Store` without a Keychain reports kind `dev` instead of "unsupported", and `ForNew` creates a key file. A new Linux database is then encrypted from the start.
- `dbencrypt` accepts kind `dev`, so `watchtower db encrypt` works on an existing Linux database. It stays for a user who does not want to wait for a daemon start, and for a Linux host where no daemon runs: there only the command encrypts an old database, and the guide says so next to it.

**The automatic step (#3694, D6).** On Linux only, `sync --daemon` runs the step in its own process: after it has published its pid file and finished a deferred schema upgrade, and before it opens the database. At that moment the daemon itself has no handle on the file. The step is `dbencrypt.CheckDir`, then `dbencrypt.Run` without `Force`, so the disk check, the in-use check and the limit of 3 failures per version stay in force. A new option of `Run` carries rule A8, and it is checked under the key lock. It does not go through the command's "is the daemon running" check, which would see the daemon's own pid. There is no setting to turn it off (D6 asks for no manual step; a setting would leave databases open unnoticed). A script that reads the file with `sqlite3` stops working; `watchtower db shell` replaces it, and `headless-host.md` says so.

- Success: one log line says that the database is encrypted, that a backup needs `dbkey.dev` and `dbkey.json` together with `watchtower.db`, that without them the database cannot be opened, and that versions without database encryption cannot open it. If older unencrypted copies lie in the folder (`watchtower.db.bak-…`, `PlaintextCopies` of the run's result), a second line names them and gives `watchtower db plaintext-copies --delete <name>`, as the manual command does. Nothing deletes them by itself.
- Partly done: the step encrypts two files one after the other, `watchtower.db` and then `agentlog.db`, and a failure at the second does not undo the first. So the log follows the files and not only the last error. Whenever `watchtower.db` became encrypted during this start, in any of the tries, the success line with the warning about `dbkey.dev` is logged at once, also when `agentlog.db` then fails, the daemon is stopped or a later try finds nothing more to do. The line about the failure names each file that is still unencrypted, and calls the database unencrypted only when `watchtower.db` is. If an earlier start already encrypted `watchtower.db`, only `agentlog.db` is named. The next start goes on with the file that is left, with the same key.
- Every other result except a stop: one log line with the reason and with what happens next, and the daemon goes on with the database as it is. For a passing reason (disk space, another run) the line says that the next start tries again. After the third failure under one version it says that the next version tries again, and that to try now the user stops the background sync (`watchtower sync stop`, or the service) and then runs `watchtower db encrypt --force`. For a lost key (A8) it names the ways out from A8 and does not promise another try. A key error in the daemon's normal open that follows is handled as today. An exposed key file is the exception: the step does nothing and logs nothing, and the daemon does not go on (see "Reading `dbkey.dev`").
- File in use: the step tries again every 5 seconds for up to 1 minute, because an agent session often holds the file only for a moment. The first refusal is logged, so the wait is explained. These tries do not count toward the failure limit. If the file is still in use after that, the daemon goes on with the files as they are, and the log line names the files that are still unencrypted and says what to do: close the other Watchtower processes (agent sessions, `watchtower` commands) and restart the background sync. There is no later try in the same run: the daemon itself then has the file open. A process that never lets go of a file therefore keeps that file plaintext, and the line comes back at every start.
- A stop signal during the step, also while it waits for the file, ends the daemon cleanly. A stop during the swap waits until the swap is finished, as in the command.
- The daemon's start line "not encrypted yet, stop the background sync and run `watchtower db encrypt`" stays on a Mac. On Linux `logEncryptionDue` logs nothing: the step has already logged its result, and a second general line could contradict it.
- While the step runs the host is not reachable from the phone. The log has a line at the start of the step, so a long wait is explained.

**An orphan original (D10).** During the swap the plaintext original lies at `<file>.encrypting`. If the database itself then disappears, that file is the only copy. Today the next open creates an empty encrypted database beside it, and the run after that takes the original for a leftover and deletes it. So the function in `internal/db` that decides how a file opens (`keyForFrom`) refuses to create a database, `watchtower.db` or `agentlog.db`, while a plaintext `<file>.encrypting` lies beside the missing or empty file. The error is the one that `dbencrypt.Inspect` already gives (`ErrOrphanTemp`), with one definition. Its sentence names both files and says: stop Watchtower, then put that same file back, with its `-wal` and `-shm` if they were moved, not an older copy; or, if there is none, first move a leftover `-wal` and `-shm` of the database out of the folder, then rename the `.encrypting` file to the database's name. (A leftover encrypted `-wal` must not pair with the plaintext original.) Nothing is changed by itself. The daemon logs it and ends with an error, so systemd starts it again and it works once the file is there. The Mac app must not create a database in that place either. For `agentlog.db` only the file is protected: it is not created and its original is not deleted, but the daemon and the app go on without agent analytics, as they do today when that file cannot be opened, and the daemon logs the sentence once at its start.

**Two plaintext files (D13).** A run's own copy is always encrypted, so a plaintext `<file>.encrypting` beside a plaintext `<file>` is not left by a crash: a person put an older copy back. Before D13 the next run deleted the `.encrypting` file, which may hold the newer data. Now the run refuses before it changes anything and counts no failure. The sentence names both files and says: keep the file with the right data under the database's name and move the other out of the folder. An older encrypted copy that the current key opens cannot be told from the right file; only the D10 sentence warns about it.

**A swapped database without `dbkey.json` (D11).** `Run` with the option of A8 returns the missing-key error and leaves every file as it is, because the encrypted file may hold rows written after the swap. The daemon's normal open then reports the missing key as today. When `dbkey.json` is back, the next start opens the database and retires the leftover original.

**Reading `dbkey.dev` (D9).** `readDevKey` opens the file without following a symlink and refuses anything that is not a regular file or that gives any permission to group or others (`mode & 077`). The new error is `dbkey.ErrKeyFileExposed`, code `key_file_exposed`, with one sentence: "Watchtower won't use its key file (dbkey.dev), because other users of this computer can read or replace it. Run chmod 600 on the file in the workspace folder, then try again. If that does not help, the disk keeps no file permissions: move the workspace folder to one that does." The daemon logs the sentence and ends with an error, so systemd starts it again and it works after the `chmod`. It does so beside a plaintext database too: accounts are connected once, at the start, so a daemon that went on would stay without its accounts after the `chmod` until somebody restarts it. The Mac app reads the same file in builds without Keychain access; its Swift reader makes the same check and shows the same sentence (D5).

A disk that keeps no permissions (FAT, some network mounts) always fails this check. So a new key file is read back through the same check before anything uses it. If that fails, the new key files are removed and the caller gets the error: a new database or sign-in is not created, and an existing database stays plaintext and usable. A database that is already encrypted with a `dbkey.dev` on such a disk (a Mac build without Keychain access, or a folder moved there) stops opening after the update. Nothing is changed or lost: the last sentence of the error says to move the folder.

**`db key status` (D7, D9).** An encrypted database with kind `dev` shows, on Linux, "encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)". On a Mac the text stays "encrypted, development key (not bound to this Mac)".

## Who writes the data, and who wins

| Writer | When | Race |
|---|---|---|
| Sign-in commands (`slack`, `google`, `jira`, `linear`, `imap`, `caldav`, `outlook`, `connections`) | the user signs in | under the account lock where the command takes it today; the last sign-in wins |
| Refresh (`internal/slackauth`, `internal/jira`, `internal/linear`, Outlook in `cmd/sync.go`, MCP servers in `generator.go`) | token is due | under the account lock; the one who waited reads again and uses the fresh token |
| Always-on sign-in (`cmd/aoh_oauth_host.go`), connection import (`cmd/connections_import.go`) | link, import | as sign-in commands |
| The move of old files | first read, daemon start | only with the account lock; the newer of file and row wins |
| Remove, sign-out, purge | the user or the purge | under the account lock, outside any database transaction (PURGE-02 for the purge); the removal wins over a refresh in flight |
| The automatic step on Linux (whole database file) | daemon start, before the daemon opens the database | it needs the file to itself. If another process has it open, the other process wins; the step tries for up to 1 minute and is then skipped. A process that opens the file during the step waits or gets "busy"; it never writes into the old file after the swap. A manual `db encrypt` is refused while the daemon runs; with `--force` that check is off, but the daemon has the file open, so the run ends as `in_use` and changes nothing; two runs at once are ordered by the encryption lock, and the second is skipped as `busy` |
| An older Watchtower still running after an update | its own refresh | writes a file under the same lock; the next read imports it |

An older process that finds its file gone treats that account as signed out until it restarts. The token itself is safe in the database.

## Failure modes and tests

| Failure | What happens | Test |
|---|---|---|
| Crash before the row is committed | the file is untouched; the next read moves it | F1 |
| Crash after the commit, before the file is deleted | the row wins; the next read deletes the file | F2 |
| Read-back does not match | the file stays and its value is used; logged without the value | F3 |
| Database busy, disk full or key unavailable during the move | the file stays; tried again at the next read. Its value is used, except when the database has a newer row that cannot be read now, or cannot say how old its row is: then the read fails with "not available now" and the account waits, because the file may hold a replaced token, and using that can sign the account out | F4 |
| Old process writes a file after the move | the newer file wins and is imported | F5 |
| Two processes move the same file | one holds the lock; the other returns the value; one row, no file | F6 |
| The same process holds the lock and reads | no self-deadlock; the value is returned | F7 |
| Refresh result cannot be saved | found before the refresh; no request is sent | F8 |
| Keychain locked | an error that says so; the account is not marked as signed out | F9 |
| Key lost, or `dbkey.json` damaged, database plaintext | reading says "sign in again"; a new sign-in sets the old key files aside, creates a new key and works. A locked Keychain in the same place changes no file | F10 |
| Key lost, database encrypted | the database does not open, as today; Start fresh, then sign in again | F11, plus the existing Start fresh tests |
| Row damaged or moved to another account | the seal does not open; "sign in again"; the next sign-in replaces the row | F12 |
| `db encrypt` stops half-way and is finished later, or succeeds | the rows open with the same key | F13 |
| `db encrypt --restore-plaintext` ("Restore Unencrypted Copy") | it runs only when the key is gone for good, and it sets `dbkey.json` aside. The database opens; every account says "sign in again"; a new sign-in creates a new key and works (A1) | F18 |
| Encrypted folder on a new Mac, unlocked with the phrase | the same key is back; every sign-in opens | F14 |
| Plaintext folder on a new Mac (A7) | "sign in again" for each account; `db encrypt` creates a new key and succeeds; `CreateRecovery` refuses while the database is plaintext | F15 |
| Daemon starts with old files of every kind, one of them unreadable | all others move; the bad one stays and is logged; a second start changes nothing | F16 |
| Outlook refresh overlaps a new Outlook sign-in | the lock orders them; the new sign-in stays | F17 |
| An account is removed while its refresh is in flight (Jira, Outlook, MCP) | the lock orders them; no row and no file is left | F19 |
| A key beside a plaintext database | `db key status` and the Mac's Settings both say "not encrypted" | F20 |
| Linux, plaintext database, daemon starts | it is encrypted before the daemon opens it; every row and sign-in is there; the log names `dbkey.dev` | F21 |
| The same on a Mac, with or without a key file | nothing is encrypted; today's line is logged | F22 |
| The step is skipped (file in use, disk, file system, failure limit) or fails | one line with the reason and what happens next; the daemon runs on the plaintext database; the next start tries again, except after the third failure under one version | F23 |
| The file is in use at the start and free within 1 minute | the step waits, then encrypts; no failure is counted | F33 |
| `watchtower.db` is encrypted, then `agentlog.db` is in use or fails, or the daemon is stopped or killed between them | the warning about `dbkey.dev` is logged once; the failure line names only `agentlog.db`; both files open; the next start encrypts `agentlog.db` with the same key. After a kill between the swap and the log line the warning is not repeated; `db key status` and the guide carry it | F34 |
| Stop signal during the step or its wait | clean exit; the database opens at the next start, plaintext or encrypted | F24 |
| Killed or power lost during the step, at each stage | the next start repairs or repeats it; no row is lost. A kill while the key is being made is the exception: F26 applies (D12) | F25, plus the existing crash tests of `dbencrypt` |
| A key existed here and does not load (A8) | the step does not run; no key file changes; the log names the ways out and promises no new try; after a new sign-in the next start encrypts | F26 |
| Older unencrypted copies lie beside the database | the step leaves them; the log names them and the command that deletes them | F31 |
| An encrypted database whose `dbkey.dev` lies on a disk without permissions | refused; the sentence says to move the folder; after the move and `chmod 600` it opens | F32 |
| `dbkey.dev` readable by group or others, a symlink or not a regular file | refused with the new sentence; nothing is set aside; after `chmod 600` it opens | F27 (Go), F28 (Swift) |
| The disk keeps no permissions | the new key files are removed; an existing database stays plaintext and usable | F29 |
| The same file beside a plaintext database, daemon starts | the daemon logs the sentence and ends with an error; the service starts it again, and after `chmod 600` every account is connected without another restart | F35 |
| A new key is made while a `dbkey.dev` without its `dbkey.json` lies there | the old file is kept as `dbkey.dev.stale-<time>`; put back, it is the same key | F36 |
| `watchtower.db` or `agentlog.db` is missing or empty and its plaintext original lies at `<file>.encrypting` (D10), Linux and Mac | the open is refused and names both files; no file is created, changed or deleted, also after several starts; after the rename every row is there. For `watchtower.db` the daemon stops; for `agentlog.db` it goes on without agent analytics and logs the sentence | F37 (Go), F39 (the Mac app) |
| `<file>` and `<file>.encrypting` are both plaintext (D13), Linux, Mac and the manual command | the encryption is refused with a sentence that names both; both files stay as they are, also after several starts; the database opens; no failure is counted | F40 |
| The database is swapped, its original is still there, and `dbkey.json` is gone (D11) | the automatic step changes no file and the daemon stops with the missing-key error; after `dbkey.json` is back every row opens, also one written after the swap; the manual command still goes back | F38 |
| `dbkey.dev` lost after the step | the whole database is lost unless a backup has the file; the guide, the log and `db key status` say so before that | F21, F30 (status text), Guide Check |
| The daemon is killed at every start during the step (for example out of memory) | the failure limit does not count a kill, so each start repeats the step; the plaintext database stays intact | documented, no test |
| Database restored from an older copy | tokens from then come back; a rotated one no longer works, so the user signs in again | documented, no test |
| The computer's clock went back during the move | the older of file and row may win; at worst one new sign-in | documented, no test |

## Privacy

- A value never goes to a log, an error text or a command line. Test P1 puts a marker into every kind, breaks each step in turn, and searches the errors and logs for it.
- `watchtower db shell` can show the rows, but only sealed. The schema that goes into AI prompts names the table and holds no values.
- Test P2 saves a marker as every kind, then searches the database file, its `-wal` and the workspace folder. The marker must appear nowhere, also with a plaintext database.

## Contracts that change (owner approval through this review)

| Contract | New wording | Guard tests |
|---|---|---|
| SLACK-01 | "token file" becomes "sign-in row, and an old file if present" | `TestSlack01_RemoveIsNonDestructive` **fails**: it expects every table's row count unchanged. It will expect `account_secrets` to lose exactly the removed account's row, and all other tables to stay unchanged |
| LINEAR-02, LINEAR-03 | "on disk before any request" becomes "committed before any request"; the lock name stays | `TestLinear02_*` fail where they read the file; they read through the store instead |
| QC-01 | "only `external_connections` and its secret row" | if its guard compares tables, `account_secrets` joins `external_connections` as an allowed one |
| QC-03 | "never a table column" becomes "never readable in a column: only sealed in `account_secrets`". Still never in `external_connections`, argv or logs | `TestSecretStore_RoundTrip` (file mode) becomes a sealed-row check; `TestConnections_AddHTTPWithoutSecretStdinCreatesNoSecretFile` checks for no row and no file; `TestMCPConfigDelivery_SecretGoesToFileNotArgv` stays |
| QC-04 | unchanged meaning: saved before use | the read path changes, the assertions stay |
| PURGE-02 | "sign-in files" becomes "sign-in rows and old files"; the one lock hold and "outside any transaction" stay | `TestPurge02_EveryAccountTableCovered` gains the table |
| SLACKFULL-02 | unchanged | `TestAppSetup_SecretNeverStored` stays as it is |
| BACKUP-01 | the behaviour is unchanged. "Why locked" says a backup would hold "sign-in files"; it becomes "sign-ins (sealed in the database; readable where the key file lies beside it)" | `TestBackup01_*` stay as they are |
| POLICY-03 | unchanged: a forbidden sign-in is kept, not deleted. `policy.md` names `google_credentials_<id>.json` and "token file" only in dated changelog entries; those are history and stay | its guards in `cmd/jira_apitoken_test.go` and the Google policy tests check that the sign-in is kept; where they look for the file, they look for the row |
| FEAT-03 (`features.md`) | "an enabled account whose token file is missing" becomes "whose sign-in is missing"; the enable still fails and the feature stays off | the hook's guards in `internal/features` and `cmd` keep their assertions; where a fixture writes a token file, it saves through the store |

Tests that pin a plaintext Linux database change with #3620: `internal/db/keying_offdarwin_test.go`, `internal/dbkey/store_test.go`, `internal/dbencrypt/check_test.go`, `internal/dbencrypt/encrypt_test.go`, `cmd/db_encrypt_test.go`. For #3694 these guards change: the `TestDBKeyStatus_TextAndJSON` case and the one in `cmd/db_secrets_test.go` that pin "development key (not bound to this Mac)" take the platform as an argument and gain the Linux text; `TestLogEncryptionDueForADevKey` takes the platform and gains the Linux case, which logs nothing; the golden `key_error_sentences.json` gains `ErrKeyFileExposed`, and `DatabaseKeyCopySentenceTests` reads it. `TestRunSyncDaemon_CallsLogEncryptionDue` stays as it is: `runSyncDaemon` still makes that call once and never runs the step itself. `TestEncryptExitCodes_Golden` and the tests that call `openDaemonDatabase` keep their assertions. `docs/features/db-encryption.md` says under O13 (a) that the daemon never runs the step; that becomes true for a Mac only. No inventory contract names it.

`TestAllTablesExist`, the schema golden and the generated Swift test schema gain the table.

Dozens of test files name a token file or use a store. A small test backend, in memory and keyed by folder, serves the packages that have no database. Tests of the move, the seal and the locks use the real one.

## Tasks

| Task | Content | Tests | Depends on |
|---|---|---|---|
| T1 (#3616) | table, seal, `internal/secretstore`, backend, new-key rule | F10, F12, fixed seal vector, key rule | none |
| T2 (#3617) | stores, the move, legacy files, `CheckWritable`, daemon step, remove (now under the lock) and purge, contracts and their guards | F1–F9, F16, F17, F19, P1, P2 | T1 |
| T3 (#3618) | `JiraQueries.isConnected` from the database | `JiraQueriesTests`: connected, removed, none, old file alone; F20 (Settings) | none |
| T4 (#3620) | Linux encryption, the key rule in `db encrypt`, `CreateRecovery` on a plaintext database, the `db key status` line | new Linux database is encrypted; `db encrypt` on an old one; `--check` and the daemon log say it is due; F11, F13, F14, F15, F18, F20 (CLI) | T1 |
| T6 (#3694) | the automatic step on Linux, the permission check in Go and Swift, the status text; its guide pages (`headless-host.md`, `always-on-host.md`, `privacy.md`, `database-cannot-be-unlocked.md`) and feature notes; the full gate again | F21–F40, Guide Check | T1–T5 |
| T5 (#3619) | guide (`privacy.md` with the move to a new Mac, `database-cannot-be-unlocked.md`: after Restore Unencrypted Copy, sign in to each account again, `headless-host.md`, `quick-connections.md`), privacy policy, feature notes, full gate, PR | Guide Check | T1–T4 |

T2 also measures one read on a scratch database. The target is under 10 ms; if it is higher, the backend keeps one open handle per process and reopens it when the file changes.
