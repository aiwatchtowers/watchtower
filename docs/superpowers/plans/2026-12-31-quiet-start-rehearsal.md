# Quiet start: the rehearsal on a copy (Task 20, Step 2)

Extends Step 2 of Task 20 in [the quiet start plan](2026-12-27-quiet-start.md) and the seven steps "To T20b" of [the fresh start plan](2026-12-31-fresh-start.md). Results go to the board, never here: this repository is public. The PR says only "within the limit" or "not within the limit".

## What the code says

- **The app has no "copy the database" command.** The one way that is consistent while the app runs is `VACUUM INTO` through the installed `watchtower db shell --write`. It is refused under an agent, so the owner runs it, in Terminal.app (a Watchtower terminal and `!` in a session carry the agent's markers).
- **`VACUUM INTO` keeps the encryption and the key** (`internal/sqlcipher/wt_engine_test.go`). The copy opens with the key its `dbkey.json` names, so that file is copied with it. It holds no secret: the key stays in the Keychain.
- **An ordinary repo build cannot open the copy.** The key is bound to the signed app's access group; a binary without the entitlement gets "locked to the signed app". A small signed tool is needed.
- **The full daemon and the app must not run on the copy.** The copy holds working sign-ins: a refreshed token would sign the owner's live accounts out. The daemon also delivers agent messages, wakes stopped sessions and cleans up worktrees by the paths in the database, and those paths are real. `--no-sync` stops the sync cycle only.
- **Counting rows warms the disk cache.** Everything that reads the copy, the "before" counts included, is done before the restart.
- **The app's daemon runs at the ordinary priority.** The app starts it with `sync --daemon --detach` (`DaemonManager.swift`), so a clearing measured in a terminal is comparable. Only `watchtower service install`, on a Mac without the app, makes a LaunchAgent with `ProcessType` `Background` (`internal/service/launchd.go`). That is not this Mac, so no run is made at that priority.
- **The copy is not laid out as the live file.** `VACUUM INTO` writes it without gaps; the live file is compacted at launch only when a rule says so. So the live clearing can be slower than the measured one. The stop at 3000 ms against the limit of 4000 is the margin for that.

## The tool

`internal/freshstart/cmd/rehearse`, on a branch of its own (`feature/quiet-start-t20b-rehearsal`), never in the PR. Its README holds every command: build, sign, run, remove. One step per call: `probe`, `migrate`, `count`, `journal-on`, `clear`, `detect`, `owner-view`.

- It refuses to run outside a sandbox, on the live data under any name (compared by file identity), on a folder with a symlink or a hard-linked file, and without a `rehearsal.marker` file beside the database.
- `clear` runs what `cmd/sync.go` runs, by the same functions, and never `Daemon.Run`: no sync, no hub, no agents, no cleanup. Its `RESULT` line is the clearing's own transaction; the re-match is timed apart.
- `detect` is one pass of the detectors with a model that always refuses. `--back 7` first moves the watermark of a cleared copy back a week: without it a pass sees only the last half hour before the copy's last sync, and a zero proves nothing. A source with nothing in the window says so.
- `owner-view` writes the short brief and the Older lists to a file in the copy's folder, for the owner only; the agent does not read it. It runs before `clear` (the clearing deletes the briefs) and after it (Older appears only then).
- Everything else it prints is table names, counts, durations and hashes.
- Built from a clean checkout of one reviewed commit that holds the merge of #1507 and the fixes of the final review. **The owner signs it** in Terminal.app; the signing script stops unless the binary names that commit. The signature means that it could technically open the live database with this Mac's key, so it is deleted after the rehearsal. A changed commit is reviewed again before it is signed.
- It is started only through its `run.sh`, which puts it in a sandbox: no network, no other programs, nothing of the live data root or `~/.config/watchtower`, writes only in the rehearsal folder. If the sandbox keeps it from the key, the profile is not widened: stop and tell #276.
- `run.sh` lists the names in the live data root to compare them with the copy. If the session's guard refuses that to the agent, the agent does not go around it: the owner runs the same commands in Terminal.app.

## Steps

`R` is `~/watchtower-rehearsal`.

### 0. Before anything is copied

1. The tool passes its own test on a synthetic database: all steps and every refusal, no `TestSandbox_*` skipped.
2. Free disk: at least 3 × the database's size + 10 GB. The owner's copy command gets this check in front of it and stops when there is less; the agent does not look into the data folder.
3. One line to the owner: what is copied (the whole Watchtower database, messages and sign-ins included, encrypted), from where, to `R`, and that it is deleted after their yes.

### 1. The tool and the copy (the owner, in Terminal.app)

Each block is pasted as it is; `<…>` is filled in by the agent before the owner gets it. The app may stay open; no recording is running.

**The code.** From the repo's folder. The owner makes the checkout, so nothing between the review and the signature is the agent's:

```bash
git fetch origin && git worktree add --detach "${HOME:?}/watchtower-rehearsal/src" <commit>
```

**Build and sign:** the two lines of the tool's README, the build line with `GOENV=off` put before `GOFLAGS=`: settings kept by `go env -w` could change what is compiled, and the stamp would not show it. Only the line `SIGNED: <commit>` counts as a signature.

**The copy.** It asks the installed app where the database is, stops when there is less room than 3 × its size + 10 GB, and writes nothing to the live database:

```bash
(
  set -eu; umask 077
  W="$HOME/Library/Application Support/Watchtower/bin/watchtower"; P="$HOME/watchtower-rehearsal/pristine"
  L="$("$W" db shell --tsv -c "SELECT file FROM pragma_database_list WHERE name = 'main';" | tail -1)"
  [ -f "$L" ] || { echo "STOP: no database at the path the app gave"; exit 1; }
  [ ! -e "$P" ] || { echo "STOP: there is a copy already"; exit 1; }
  NEED=$(( $(stat -f %z "$L") * 3 / 1048576 + 10240 )); FREE=$(df -m "$HOME" | awk 'NR==2 {print $4}')
  [ "$FREE" -ge "$NEED" ] || { echo "STOP: $NEED MB needed, $FREE MB free"; exit 1; }
  mkdir -p "$P"; tmutil addexclusion "$HOME/watchtower-rehearsal"
  "$W" db shell --write -c "VACUUM INTO '$P/watchtower.db';"
  cp "$(dirname "$L")/dbkey.json" "$P/"
  echo COPIED
)
```

The installed version must be a release that never ran an umbrella build. Anything but `COPIED`: `pristine` is deleted before another try, with the owner's yes.

### 2. The working copies, warm (the agent)

```bash
cp -c -R R/pristine R/warm
cp -c -R R/pristine R/cold
cp -c -R R/pristine R/cold-journal
```

Each clone gets a `rehearsal.marker`; `pristine` never does and is never opened, so a run can be repeated.

1. `probe` on `warm`. A key error: stop, nothing else is tried.
2. On `warm`: `migrate`, `owner-view`, `count`, `clear`, `count`, `clear` again, `count`, `owner-view`. Then a clone of it, `detect`: `detect --back 7`, `count`.
3. All checks below pass on `warm`, and its `hold_ms` is under 3000. If not: stop here, before the owner is asked to restart.
4. On `cold`: `migrate`, `count`. On `cold-journal`: `migrate`, `journal-on`, `count`. None is cleared.

### 3. An empty disk cache (the owner; the way is theirs to choose, ask #1739)

- **`sudo purge` in Terminal.app first:** sessions stay. The proof that the cache was emptied goes into the result: the time of the first read of a control file (a clone of `pristine`) before and after.
- **A restart** when the proof is missing or the cold time is from 2000 to 2999 ms. It ends every terminal and session, so before it everything is committed and pushed, #276 is told, and the exact commands of step 4 are on the board.

### 4. Cold

Right after the purge or the login, before anything else reads the copies:

1. `clear` on `cold`, then on `cold-journal`. The cache is kept per file, so each clone is cold on its own and one purge or restart serves both.
2. Then `count` on both, a second `clear`, `count`.

### 5. After

Results to the board and to #276. Ask the owner before deleting `R` and the signed tool.

## What is measured, and what is a failure

| Check | Failure |
|---|---|
| `hold_ms` of the clearing in the copy's `dblock.jsonl` (`WATCHTOWER_DBLOCK_THRESHOLD_MS=0`), for `warm`, `cold`, `cold-journal` | 3000 or more in any: stop, tell #276 and the owner, make the work under the lock smaller |
| The same, from 2000 to 2999 | no failure, but the margin is discussed before the PR: the live file is laid out worse than the copy. All three are written down. From 2000 on, the owner also decides whether the old mail and events are remembered in portions before the last transaction |
| The log line | anything but "fresh start: the old Inbox was cleared" |
| `migrate` | any error, or longer than the 30 s after which the app stops it |
| Rows per table, before and after | a table outside the list of `TestInbox11_DeletesOnlyTheList` differs (`cold-journal`: the journal's own tables too) |
| Emptied: items, situation signals, briefs, routes, owner folders, cards of kind `inbox` | not 0 |
| Kept: open approvals, targets, chats, automations, messages, tracks, ideas, day plans, reports, the `inbox_setup.draft` row | a count or a hash differs (day plans lose only `briefing_id`, track events gain only `source_permalink`) |
| `inbox_fresh_seen` | not one row per stored mail, event, issue and comment, one per brief of yesterday, today and tomorrow, and the marker with `T` |
| A second `clear` | any count or `T` changes |
| `detect --back 7` with no sync | any new item for something stored before, except from Slack reactions: a reaction has no storing time, so the product does not hold it back; they are counted apart. A source with nothing in the window is written down as not checked |
| `module_state` | a module with output is not set up |

## The way back

- The live database, app and daemon are not touched at any step, so there is nothing to undo there.
- A failed or doubtful run: delete that working copy, clone `pristine` again, repeat. A repeat of the cold measurement needs another purge or restart.
- The database changed its shape after the copy was made (a release was installed): make the copy again.
- After the release there is no way back: the clearing cannot be undone. A clearing that takes longer than 4 s undoes itself and is tried again at each start of the daemon.

## Not covered by the copy

- **Screens.** They are looked at in an unsigned dev build on a fresh workspace with sample data, and on the simulator. On real data the owner reads `owner-view`. Running the app itself on the copy would need the sign-ins and workbench rows removed from it and the owner's app closed: not planned.
- "Tomorrow's brief is due at its hour": the clock is not moved; `TestDaemon_NoSecondBriefAfterTheClearing` covers it.
- A real always-on pair: `cold-journal` measures the triggers on the Mac, not the transfer.
