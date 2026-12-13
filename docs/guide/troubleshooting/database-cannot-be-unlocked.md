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
since: next
-->

- **The key that opens it stays on the Mac that created it. Enter the recovery phrase you made on your old Mac.** with **Enter recovery phrase…**, **Start fresh** and **Quit**: the folder has a recovery file.
- The same title with **… this folder has no recovery file.**, **This folder's recovery file is damaged and can't be used.** or **This folder's recovery file belongs to a different Watchtower database.**, and **Start fresh**, **Check Again** and **Quit**.
- The same title with **The key on this Mac doesn't open this database, and a recovery phrase can't help.** and **Start fresh**, **Report a Problem…** and **Quit**.
- **Watchtower's database key is not available yet.** with **Try Again** and **Quit**.
- **Watchtower couldn't read its database key.**, sometimes with **OSStatus <n>**, and **Try Again**, **Report a Problem…** and **Quit**.
- **This database is locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own workspace.** with **Quit** only.
- In a terminal, a `watchtower` command stops with one of:
  - **Watchtower can't unlock its database on this Mac. Enter your recovery phrase or start fresh in Watchtower (watchtower db key recovery unlock / db start-fresh).**
  - **Watchtower's database key on this Mac doesn't open its database, and a recovery phrase can't help. Start fresh in Watchtower, or send a report with Report a Problem (watchtower db start-fresh).**
  - **Watchtower's database key is not available until you log in once after a restart.**
  - **This Watchtower build can't open encrypted databases. Use the installed app's watchtower command.**

## Why

Watchtower's database is encrypted with a key that stays in this Mac's Keychain and never travels. On a new Mac after Migration Assistant, after macOS was erased, or once the Keychain item is gone, the data is there but the key is not, and only a recovery phrase made on the old Mac brings it back. The other screens are not a lost key: **not available yet** means the Mac has not been unlocked since it started, **couldn't read** is a Keychain error, and **locked to the signed Watchtower app** means a development build met the installed app's database.

## Fix

1. **Enter recovery phrase…** is there (in a terminal, **can't unlock its database**: open Watchtower, or run `watchtower db key recovery unlock`): choose it, type the phrase (spaces, dashes and lowercase are fine), press **Unlock**, then **Continue**. Your accounts keep working; pair your iPhone again in **Settings → Mobile**.
2. **That phrase doesn't open this recovery file.**: check each group of four and try again. The text you typed stays in the field.
3. No recovery file, a damaged one, or another database's: if the old Mac still works, open Watchtower there, choose **Settings → System → Database** → **Prepare to move to a new Mac…** and create a phrase. Then move again with Migration Assistant, or copy the old Mac's `dbkey.recovery` from its workspace folder (`~/.local/share/watchtower/<workspace>/`) into the same folder here. Choose **Check Again**, then step 1.
4. **Not available yet** (in a terminal, **not available until you log in once after a restart**): log in to the Mac once after a restart, then **Try Again** or run the command again.
5. **Couldn't read its database key**: **Try Again**. If it stays, use **Report a Problem…**; the report names the key error without any of your data.
6. **Its key file (dbkey.json) is damaged** (in a terminal, or in the report): quit Watchtower, move `dbkey.json` out of the workspace folder (`~/.local/share/watchtower/<workspace>/`), and open Watchtower again. It then asks for your recovery phrase: step 1.
7. **The key on this Mac doesn't open this database**: a recovery phrase can't help here. Use **Report a Problem…** so the error is looked at, or choose **Start fresh** (step 9).
8. **Locked to the signed Watchtower app**: quit this build and open the installed Watchtower. **This Watchtower build can't open encrypted databases.**: run the installed app's `watchtower` (the one `install.sh` links, `/Applications/Watchtower.app/Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower`), not a build of your own.
9. No old Mac and no phrase: choose **Start fresh**, then **Start Fresh** in **Start fresh?**. **Cancel** is the default, so one Return never does it.

## What Start fresh keeps

Start fresh renames `watchtower.db`, `agentlog.db` and the key files in the workspace folder to `<name>.unreadable-<time>`, and each database's `-wal` and `-shm` files to `<name>.unreadable-<time>-wal` and `-shm`. Nothing is deleted: if the old Mac or the phrase turns up later, those files still open with them. Watchtower then starts empty and runs setup again; connect your accounts again. Files outside the database, such as meeting recordings and Memory's notes, stay where they are.

To bring a set-aside database back:

1. Quit Watchtower.
2. Move the current files out of the workspace folder: `watchtower.db` and `agentlog.db` with their `-wal` and `-shm` files, `dbkey.json`, `dbkey.recovery` and `dbkey.json.pending`. Leaving one behind mixes the new database's key with the old one's.
3. Rename every file that ends in that Start fresh's `.unreadable-<time>` back by dropping that ending, `dbkey.recovery.unreadable-<time>` included. A `-wal` or `-shm` file keeps its ending: `watchtower.db.unreadable-<time>-wal` becomes `watchtower.db-wal`. Rename each database with its `-wal` file: the newest changes live there.
4. Open Watchtower. On the Mac that made the database it opens; on another Mac, enter the recovery phrase.

Stop the background sync first if you run Start fresh from a terminal (`watchtower db start-fresh`): it refuses while the sync runs. It cannot see other `watchtower` commands that still have the old database open, so close them first.

## A Mac without the app: restart the background sync

On a Mac that runs Watchtower without the app, the background sync stops when it can't unlock the database, and stays stopped. Once the database opens again, start it with `launchctl kickstart gui/$(id -u)/com.watchtower.daemon`. `watchtower service install` does not restart it.

## How to check it worked

Home opens, and **Settings → System → Database** says **Encrypted · the key stays on this Mac**, with **Restored on this Mac on <date>** after an unlock. In a terminal, `watchtower db key status` shows **Keychain: available**.

## If it didn't

- **Check Again** keeps the same screen: the recovery file is still missing, damaged or from another database. Make a new phrase on the old Mac and copy its `dbkey.recovery` again.
- After an unlock, make a new phrase or forget it in **Settings → System → Database**: the old phrase still opens copies of the folder made before.
- Run `watchtower db key status` and read the **Keychain:** and **Recovery phrase:** lines, then [report a problem](README.md#report-a-problem).

## Related

- [Privacy: your database is locked to this Mac](../concepts/privacy.md#your-database-is-locked-to-this-mac)
- [Move Watchtower to a new Mac](../concepts/privacy.md#move-watchtower-to-a-new-mac)
- [Command line: database and its key](../reference/cli.md#database-and-its-key)
