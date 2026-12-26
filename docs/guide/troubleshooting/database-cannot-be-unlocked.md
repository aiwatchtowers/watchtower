# Watchtower can't unlock its database

Watchtower opens on a screen titled **Watchtower can't unlock its database on this Mac.** instead of Home, or a `watchtower` command stops with a sentence about the database key.

## What you see
<!-- learn
id: troubleshooting-database-unlock
title: Unlock your data on a new Mac
text: After a move, choose **Enter recovery phrase…** and type the phrase you made on the old Mac.
area: setup
level: next
kind: tip
since: 0.35.0
-->

- **The key that opens it stays on the Mac that created it. Enter the recovery phrase you made on your old Mac.** with **Enter recovery phrase…**, **Choose recovery file…**, **Start fresh** and **Quit**: the folder has a recovery file.
- The same title with **… this folder has no recovery file.**, **This folder's recovery file is damaged and can't be used.** or **This folder's recovery file belongs to a different Watchtower database.**, and **Choose recovery file…**, **Start fresh**, **Check Again** and **Quit**.
- The same title with **The key on this Mac doesn't open this database, and a recovery phrase can't help.** and **Start fresh**, **Report a Problem…** and **Quit**.
- The same title with **This database file is damaged and can't be opened. Start fresh, or send a report with Report a Problem… so we can look into it.** and the same three buttons.
- **Watchtower's database key is not available yet.** with **Try Again** and **Quit**.
- **Watchtower couldn't read its database key.**, sometimes with **OSStatus <n>**, and **Try Again**, **Report a Problem…** and **Quit**. Right after an update it can also show **Restore Unencrypted Copy…**.
- **This database is locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own workspace.** with **Quit** only.
- In a terminal, a `watchtower` command stops with one of:
  - **Watchtower can't unlock its database on this Mac. Enter your recovery phrase or start fresh in Watchtower (watchtower db key recovery unlock / db start-fresh).**
  - **Watchtower can't unlock its database: its key file (dbkey.dev) is missing. Put the file back in the workspace folder, or start fresh (watchtower db start-fresh).**
  - **Watchtower's database key on this Mac doesn't open its database, and a recovery phrase can't help. Start fresh in Watchtower, or send a report with Report a Problem (watchtower db start-fresh).**
  - **Watchtower's database key is not available until you log in once after a restart.**
  - **This Watchtower build can't open encrypted databases. Use the installed app's watchtower command.**
  - **The database file is damaged and can't be opened.**
  - **Watchtower won't use its key file (dbkey.dev), because other users of this computer can read or replace it. …**
  - **Watchtower found watchtower.db.encrypting, an unencrypted copy of its database, but watchtower.db is missing or empty, so it changed nothing. …** The app shows this too.
  - from `watchtower db start-fresh`: **Encryption of this database did not finish and its unencrypted copy is still beside it. …**

## Why

Watchtower's database is encrypted with a key that stays in this Mac's Keychain and never travels. On a new Mac after Migration Assistant, after macOS was erased, or once the Keychain item is gone, the data is there but the key is not, and only a recovery phrase made on the old Mac brings it back. The other screens are not a lost key: **not available yet** means the Mac has not been unlocked since it started, **couldn't read** is a Keychain error, and **locked to the signed Watchtower app** means a development build met the installed app's database. Right after an update, **couldn't read** can also mean the one-time encryption stopped half-way: the unencrypted copy is still beside the database. **Damaged** means the file itself is broken, not the key.

## Fix

1. **Enter recovery phrase…** is there (in a terminal, **can't unlock its database**: open Watchtower, or run `watchtower db key recovery unlock`): choose it, type the phrase (spaces, dashes and lowercase are fine), press **Unlock**, then **Continue**. Your accounts keep working; pair your iPhone again in **Settings → Mobile**.
2. **That phrase doesn't open this recovery file.**: check each group of four and try again. The text you typed stays in the field.
3. No recovery file, a damaged one, or another database's: if the old Mac still works, open Watchtower there, choose **Settings → System → Database** → **Prepare to move to a new Mac…** and create a phrase. Under the phrase, choose **Save Recovery File…** (it is also in **Settings → System → Database**) and bring the file here, for example with AirDrop. Choose **Choose recovery file…**, pick it, and type the phrase: step 1. **This isn't a Watchtower recovery file, or it's damaged.** or **This recovery file belongs to a different Watchtower database.** means another file was picked; nothing was changed.
4. **Not available yet** (in a terminal, **not available until you log in once after a restart**): log in to the Mac once after a restart, then **Try Again** or run the command again.
5. **Couldn't read its database key**: **Try Again**. After an update, Try Again also finishes an encryption that stopped half-way. If it stays, use **Report a Problem…**; the report names the key error without any of your data.
6. **Its key file (dbkey.json) is damaged** (in a terminal, or in the report; on Linux see [Keys on a Linux host](#keys-on-a-linux-host) instead): quit Watchtower, [stop every writer](#stop-every-writer), move `dbkey.json` out of the workspace folder (`~/.local/share/watchtower/<workspace>/`), and open Watchtower again. It then asks for your recovery phrase: step 1.
7. **The key on this Mac doesn't open this database**: a recovery phrase can't help here. Use **Report a Problem…** so the error is looked at, or choose **Start fresh** (step 9).
8. **Locked to the signed Watchtower app**: quit this build and open the installed Watchtower. **This Watchtower build can't open encrypted databases.**: run the installed app's `watchtower` (the one `install.sh` links, `/Applications/Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`), not a build of your own.
9. No old Mac and no phrase: choose **Start fresh**, then **Start Fresh** in **Start fresh?**. **Cancel** is the default, so one Return never does it.
10. **Restore Unencrypted Copy…** is there: the encryption after an update stopped half-way and its key is gone for good, so Try Again can't finish it. Choose it, then **Restore** in **Restore the unencrypted copy?** (**Cancel** is the default). Watchtower opens your database as it was before encryption, keeps the encrypted file as `watchtower.db.unreadable-<time>`, and tries encryption again only after the next update. Sign in to each account again: the sign-ins were sealed with the lost key.
11. On a Mac without the app, [stop every writer](#stop-every-writer), then run `watchtower db encrypt --restore-plaintext`.
12. A sentence under the buttons after Restore: **Watchtower can't read its database key right now. Unlock this Mac and try again.** or **Another process still has the database open. Quit it and try again.**: do that, then Restore again. **The unencrypted copy is damaged and can't be restored.** or **Watchtower couldn't run the database command. The details are in the log.**: use **Report a Problem…**.
13. **This database file is damaged**: a recovery phrase can't help. Use **Report a Problem…**, or choose **Start fresh** (step 9), which sets the damaged file aside without deleting it.
14. **Its key file (dbkey.dev) is missing** (Linux, where the key is a file): [stop every writer](#stop-every-writer), then copy back into the workspace folder only the file that is missing (`dbkey.dev`, `dbkey.json` or both), from the machine or backup the folder came from. Do not write over a `dbkey` file that is there: if you must replace one, first move it out of the folder and keep it. Then [start the sync again](#stop-every-writer). There is no recovery phrase: without `dbkey.dev` nobody can open the database, and `watchtower db start-fresh` starts empty.
15. **Won't use its key file (dbkey.dev)**: `dbkey.dev` must be a regular file, not a symlink, a socket or a folder.
    - If it is a regular file, run `chmod 600` on it, then try again. The background sync service retries by itself.
    - If it is not, [stop every writer](#stop-every-writer), move it out of the folder and keep it.
    - If `dbkey.json` or `dbkey.dev` was made after this error first showed, or a `dbkey` file with `.stale-` in its name has appeared since, a new key is in use: change no `dbkey` file.
    - Otherwise move any `dbkey` file of the same name out of the folder and keep it, put the key file itself there, readable only by you, and [start the sync again](#stop-every-writer).
    - If the disk keeps no file permissions, move the workspace folder to one that does.
16. **Found watchtower.db.encrypting … watchtower.db is missing or empty**: the `.encrypting` file may be your only copy, so Watchtower makes no empty database, on Linux and Mac.
    1. [Stop every writer](#stop-every-writer).
    2. If you moved `watchtower.db`, put that same file back, with its `-wal` and `-shm` files if you moved them too. Never put an older copy there: Watchtower could then delete `watchtower.db.encrypting`.
    3. If you do not have that file, move `watchtower.db-wal` and `watchtower.db-shm` out of the folder if they are there, and keep them. Then rename `watchtower.db.encrypting` to `watchtower.db`.
    4. [Start the sync again](#stop-every-writer).

    The same goes for `agentlog.db`. Until it is back, the sync runs without agent analytics, and an old `watchtower.db` stays unencrypted.
17. **Watchtower found two unencrypted databases, watchtower.db and watchtower.db.encrypting, and cannot tell which one has your data, so it changed nothing.** You see this in the terminal or the log; on a Mac the app shows nothing. Watchtower keeps both files and encrypts nothing until you choose.
    1. [Stop every writer](#stop-every-writer).
    2. If `watchtower.db` has the right data, move `watchtower.db.encrypting` out of the folder.
    3. If `watchtower.db.encrypting` has it, move `watchtower.db`, `watchtower.db-wal` and `watchtower.db-shm` out together. Then rename `watchtower.db.encrypting` to `watchtower.db`.
    4. [Start the sync again](#stop-every-writer).

    The same goes for `agentlog.db`.

## Stop every writer
<!-- learn: none -->

Before a backup, and before you move or put back a `dbkey` or database file, stop the background sync, close your agent sessions and end other running `watchtower` commands. Otherwise a write, or a new key, can land between your steps.

When you move files out, put them in a new empty folder, never in the one that holds your backup or an old key: a file of the same name there would be replaced. If a file you moved out is back before you put the old one in its place, something is still running: stop it and start over.

Stop the background sync, and later start it again, like this:

- **Linux service:** `systemctl --user stop watchtower.service`, then `systemctl --user start watchtower.service`.
- **Mac without the app:** `watchtower service uninstall`, which removes the service and keeps your data, keys and sign-ins, then `watchtower service install`. If you installed it with `--config` or `--workspace`, give the same flags again.
- **Mac with the app:** quit the app and run `watchtower sync stop`, then open the app.
- **No service:** `watchtower sync stop`, then `watchtower sync --daemon --detach`.

With a service, `watchtower sync stop` is not enough. A service that keeps failing has no process between restarts, so the command says **No daemon is running.** and the service is started again.

## Keys on a Linux host
<!-- learn: none -->

On Linux the database key is the file `dbkey.dev`, and `dbkey.json` holds its id. Without `dbkey.dev` nobody can open an encrypted database, and with `dbkey.json` missing it does not open either.

Read an encrypted database with `watchtower db shell`, not `sqlite3`. `watchtower db key status` shows **Database: encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)**.

To back up, [stop every writer](#stop-every-writer), then copy the whole workspace folder (`~/.local/share/watchtower/<workspace>/`). It holds `dbkey.dev`, `dbkey.json` and the database's `-wal` file, which can hold your newest data.

### The key is lost before the database is encrypted

The background sync runs on the unencrypted database and logs why. The line starts with what is wrong with the key files, for example:

```
Watchtower's encryption did not finish: dbkey.dev is missing, and sign-ins may need the old key.
```

Then it says what to do. You have these ways:

- **Put the old key files back.** [Stop every writer](#stop-every-writer) first. If `dbkey.json` or `dbkey.dev` was made after this line was logged, or a `dbkey` file with `.stale-` in its name has appeared since, a new key is in use: change no `dbkey` file.

  A new key can appear without a new sign-in: an old sign-in file moved at the start, or a token refreshed in the background, makes one. So never write over a file: before you put an old `dbkey` file back, move any file of the same name out of the folder and keep it, even if the line says the file is missing.
- **Sign in to an account again, or run `watchtower db encrypt`** with [every writer stopped](#stop-every-writer). Watchtower then makes a new key, or finishes one it had started (`dbkey.json.pending`). It may rename old `dbkey` files to end in `.stale-<time>`. Sign in to your other accounts again.

While `watchtower.db` or `agentlog.db` is encrypted, only the old key files help. If the line says **agentlog.db is encrypted with another key, or is damaged.**, put no key file back: keep every `dbkey` file and move the `agentlog.db` files out as the line says, with [every writer stopped](#stop-every-writer).

## What Start fresh keeps

Start fresh renames `watchtower.db`, `agentlog.db` and the key files in the workspace folder to `<name>.unreadable-<time>`, and each database's `-wal` and `-shm` files to `<name>.unreadable-<time>-wal` and `-shm`. Nothing is deleted: if the old Mac or the phrase turns up later, those files still open with them. Watchtower then starts empty and runs setup again. Your sign-ins were inside the database, so connect your accounts and sign in to each again. Files outside the database, such as meeting recordings, Memory's notes, AI provider keys and chat connectors, stay where they are.

To bring a set-aside database back:

1. Quit Watchtower.
2. Move the current files out of the workspace folder: `watchtower.db` and `agentlog.db` with their `-wal` and `-shm` files, `dbkey.json`, `dbkey.dev`, `dbkey.recovery` and `dbkey.json.pending`. Leaving one behind mixes the new database's key with the old one's.
3. Rename every file that ends in that Start fresh's `.unreadable-<time>` back by dropping that ending, `dbkey.recovery.unreadable-<time>` included. A `-wal` or `-shm` file keeps its ending: `watchtower.db.unreadable-<time>-wal` becomes `watchtower.db-wal`. Rename each database with its `-wal` file: the newest changes live there.
4. Open Watchtower. On the Mac that made the database it opens; on another Mac, enter the recovery phrase.

Stop the background sync first if you run Start fresh from a terminal (`watchtower db start-fresh`): it refuses while the sync runs. It cannot see other `watchtower` commands that still have the old database open, so close them first.

## A Mac without the app: restart the background sync

On a Mac that runs Watchtower without the app, the background sync stops when it can't unlock the database, and stays stopped. Once the database opens again, start it with `watchtower service install`: it starts a stopped background sync again. Run it the same way after `watchtower db encrypt --restore-plaintext`.

## How to check it worked

Home opens, and **Settings → System → Database** says **Encrypted · the key stays on this Mac**, with **Restored on this Mac on <date>** after an unlock, or **Not encrypted yet.** after a restore of the unencrypted copy. In a terminal, `watchtower db key status` shows **Keychain: available**.

## If it didn't

- **Check Again** keeps the same screen: the recovery file is still missing, damaged or from another database. Save the recovery file on the old Mac again and pick it with **Choose recovery file…**.
- After an unlock, make a new phrase or forget it in **Settings → System → Database**: the old phrase still opens copies of the folder made before.
- Run `watchtower db key status` and read the **Keychain:** and **Recovery phrase:** lines, then [report a problem](README.md#report-a-problem).

## Related

- [Privacy: your database is locked to this Mac](../concepts/privacy.md#your-database-is-locked-to-this-mac)
- [Move Watchtower to a new Mac](../concepts/privacy.md#move-watchtower-to-a-new-mac)
- [Command line: database and its key](../reference/cli.md#database-and-its-key)
