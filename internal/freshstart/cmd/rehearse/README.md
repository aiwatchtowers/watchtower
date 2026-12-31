# rehearse

Runs the one-time clearing of the Inbox on a **copy** of a Watchtower database. It is a tool of one rehearsal: it is not in the PR, not in the app, and it is deleted after the rehearsal. What is rehearsed, in which order and what counts as a failure is in the rehearsal plan (`docs/superpowers/plans/2026-12-31-quiet-start-rehearsal.md` on the umbrella's branch).

The tool is started with `run.sh` only, one step per call. Exit code 0: the step did what it is for. 1: it failed. 2: it was refused and no database was opened.

| Step | What it does |
|---|---|
| `probe` | Opens the copy read-only, counts the schema's objects, prints the schema version |
| `migrate` | Opens the copy as the product does, timed; the version before and after |
| `count` | Rows and a hash of every table, and the facts of the plan's checks. `--save <name>` keeps the result, `--diff <name>` compares with a kept one |
| `journal-on` | Installs the triggers of a Mac linked to an always-on host |
| `clear` | What the start of the daemon does: the clearing, then the re-match. The line `RESULT` is the clearing's own transaction: its `hold_ms` is the number for the plan's limit |
| `detect` | One pass of the Inbox detectors with no sync and no model. `--back [days]` (7) first moves the watermark of the copy back |
| `owner-view` | Adds the short brief and the Older lists to `owner-view.txt`, for the owner only |

It refuses: a process that is not in a sandbox; the live data under any name (a link, another case, a parent folder); a folder with a symlink or a hard-linked file in it; a folder without `rehearsal.marker`; a shell with `WATCHTOWER_CONFIG_PATH` set; an unknown step.

## Build (the agent)

From a clean checkout of the reviewed commit, never from a working tree. `<commit>` is its whole hash. From the repo's root:

```bash
git worktree add --detach "$HOME/watchtower-rehearsal/src" <commit>
```

```bash
cd "$HOME/watchtower-rehearsal/src" && B="$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app/Contents" && S=internal/freshstart/cmd/rehearse && mkdir -p "$B/MacOS" "$B/Resources" && cp "$S/Info.plist" "$B/" && cp "$S/run.sh" "$S/rehearse.sb" "$B/Resources/" && GOARCH=arm64 CGO_ENABLED=1 go build -buildvcs=true -trimpath -ldflags "-s -w" -o "$B/MacOS/watchtower-rehearse" "./$S"
```

`-buildvcs=true` stamps the commit, and whether the checkout was changed, into the binary, or the build fails. `-trimpath` and a linked worktree do not hide the stamp. No build tags: with `osusergo` the account's home would come from `$HOME`.

## Sign (the owner, in Terminal.app)

The two values to fill in: the reviewed commit and the path of the app's provisioning profile. A third argument names the signing identity when the Mac has more than one Developer ID Application.

```bash
bash "$HOME/watchtower-rehearsal/src/internal/freshstart/cmd/rehearse/sign.sh" <commit> '<path of the provisioning profile>'
```

`sign.sh` stops before it signs unless `go version -m` says that the binary was built from that commit (`vcs.revision`) and from an unchanged checkout (`vcs.modified=false`), and unless every other file of the bundle, and the script itself, is as in the commit. The stamp is written by whoever builds: it catches a mistake, not a forged binary. To rule that out too, the owner runs the build command.

**Its own identity.** The bundle id is `com.watchtower.rehearse` and the code-signing identifier `watchtower-rehearse`, so macOS never takes the tool for the app or its CLI. The database key does not depend on either: the Keychain group is what the entitlements say. `internal/dbkey` reads it from `com.apple.application-identifier` (`wt_dbkey_app_identifier` in `keychain_darwin.go`), and `scripts/build-app.sh` shows the same with the CLI helper: its bundle id is `com.watchtower.desktop.cli`, its identifier `watchtower` (block `app-codesign`), and it gets the app's group from `SIGNED_CLI_ENTITLEMENTS` alone (block `provision-profile-check`). `sign.sh` makes the same entitlements.

## Run

Make the marker only in a clone, never in `pristine`:

```bash
touch "$HOME/watchtower-rehearsal/warm/rehearsal.marker"
```

A step; the last words are the copy, the step and its arguments:

```bash
bash "$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app/Contents/Resources/run.sh" warm probe
```

`run.sh` is the only way to start the tool. Before the sandbox it resolves every path and stops on an empty or missing one, checks the signature, and compares the copy with every entry of the live data folder by device and inode, links followed: a workspace can be a link to a folder elsewhere, and the sandbox hides that list from the tool. Then it starts the tool under `rehearse.sb` with an empty environment.

A Keychain error under the sandbox is the end of the rehearsal: the profile is not widened.

**`owner-view` runs before `clear` and after it.** The clearing deletes the briefs, so the short brief can be seen only before, and the Older lists only after. Each call adds to the file.

**In the daemon's priority.** The daemon's LaunchAgent has `ProcessType` `Background` (`internal/service/launchd.go`): macOS throttles its disk and CPU, so the clearing holds the lock longer there than in a terminal. One more cold run of `clear`, on a cold clone of its own, goes with `-b`, which puts `taskpolicy -b` in front of `sandbox-exec`. It is the nearest a command comes to launchd's setting. Every step prints `in the background band: yes` or `no`: that line belongs to the result.

```bash
bash "$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app/Contents/Resources/run.sh" -b cold-background clear
```

**`detect` runs on a clone of its own**, made of a cleared copy, for it moves the watermark and can add items:

```bash
cp -c -R "$HOME/watchtower-rehearsal/warm" "$HOME/watchtower-rehearsal/detect"
```

```bash
bash "$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app/Contents/Resources/run.sh" detect detect --back
```

A pass looks only at what was stored since the watermark, about half an hour before the last sync of the copied database. `--back` widens that by days, only on a cleared copy. For each source the step prints how many stored rows of the owner's lie in the window and how many new items came of them; a source without such rows says `nothing to look at`, which proves nothing about it. All seven detectors read the database alone, so all run without a sync. New items from Slack reactions are no failure of the clearing: a reaction has no storing time, so the product does not hold it back; they are counted on a line of their own.

## Remove

After the rehearsal, with the owner's yes. The first line takes the tool out of LaunchServices and deletes it; both paths are the tool's own:

```bash
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -u "$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app"; rm -rf "$HOME/watchtower-rehearsal/tool"
```

```bash
git worktree remove "$HOME/watchtower-rehearsal/src"
```

`count-<name>.json` and `owner-view.txt` lie in the working copies and are deleted with them.

## Test

```bash
go test -v ./internal/freshstart/cmd/rehearse
```

The tests make a plain database in a temporary folder. **A skipped `TestSandbox_*` is no pass:** it means that `sandbox-exec` did not run there, as inside another sandbox. They cannot show that the signed tool gets the key: `probe` on the first working copy does.
