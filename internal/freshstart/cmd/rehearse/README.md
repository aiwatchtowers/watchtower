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

It refuses: a process that is not in a sandbox, or in one that does not deny it the live data, the config, the folder around the copy and the network; the live data under any name (a link, another case, a parent folder); a folder with a symlink or a hard-linked file in it; a folder without `rehearsal.marker`; a shell with `WATCHTOWER_CONFIG_PATH` set; an unknown step.

## Check out (the agent)

A clean checkout of the reviewed commit, never a working tree. `<commit>` is its whole hash, here and below. From the repo's root:

```bash
git worktree add --detach "$HOME/watchtower-rehearsal/src" <commit>
```

An agent's own build is for the tests only and is never signed.

## Build and sign (the owner, in Terminal.app)

Build, right before signing. The line first checks that the checkout is at the commit and holds nothing else, ignored files included:

```bash
C=<commit>; D="${HOME:?}/watchtower-rehearsal/src"; B="${HOME:?}/watchtower-rehearsal/built"; S=internal/freshstart/cmd/rehearse; P="$B/Watchtower Rehearse.app/Contents"; [ "$(git -C "$D" rev-parse HEAD)" = "$C" ] && [ -z "$(git -C "$D" status --porcelain --ignored 2>&1)" ] && cd "$D" && rm -rf "$B" && mkdir -p "$P/MacOS" "$P/Resources" && cp "$S/Info.plist" "$P/" && cp "$S/run.sh" "$S/rehearse.sb" "$P/Resources/" && GOENV=off GOTOOLCHAIN=go1.27.5 GOFLAGS= GOWORK=off GOARCH=arm64 CGO_ENABLED=1 go build -buildvcs=true -trimpath -ldflags "-s -w" -o "$P/MacOS/watchtower-rehearse" "./$S" && echo BUILT
```

`GOTOOLCHAIN` is go1.27.5 and not the go1.26.9 of CI: 1.26.9 does not know a linked worktree and leaves the commit out of the binary, so `sign.sh` refuses it. The tests of the tool and of the clearing are run on both. `GOENV=off` leaves out what `go env -w` has kept: it could change what is compiled, and the stamp would not show it. `-buildvcs=true` stamps the commit, and whether the checkout was changed, into the binary; `sign.sh` refuses one without it. `-trimpath` does not hide the stamp, nor does a linked worktree with this version. No build tags: with `osusergo` the account's home would come from `$HOME`.

Sign. The line first compares the script with the commit, from outside it. To fill in: the commit and the path of the app's provisioning profile; a third argument of `sign.sh` names the signing identity when the Mac has more than one Developer ID Application.

```bash
C=<commit>; D="${HOME:?}/watchtower-rehearsal/src"; F=internal/freshstart/cmd/rehearse/sign.sh; cmp <(git -C "$D" show "$C:$F") "$D/$F" && bash "$D/$F" "$C" '<path of the provisioning profile>'
```

`sign.sh` works on a private copy and puts it in `tool` only with a good signature. It stops before it signs unless the bundle holds exactly the four expected files, `go version -m` says that the binary was built from that commit (`vcs.revision`) and from an unchanged checkout (`vcs.modified=false`), the other files are as in the commit, and the profile is the app's own. At the end it prints the team for the run line. The stamp catches a mistake, not a forged binary: that is why the owner builds.

**Its own identity.** The bundle id is `com.watchtower.rehearse` and the code-signing identifier `watchtower-rehearse`, so macOS never takes the tool for the app or its CLI. The database key does not depend on either: the Keychain group is what the entitlements say. `internal/dbkey` reads it from `com.apple.application-identifier` (`wt_dbkey_app_identifier` in `keychain_darwin.go`), and `scripts/build-app.sh` shows the same with the CLI helper: its bundle id is `com.watchtower.desktop.cli`, its identifier `watchtower` (block `app-codesign`), and it gets the app's group from `SIGNED_CLI_ENTITLEMENTS` alone (block `provision-profile-check`). `sign.sh` makes the same entitlements.

## Run

Make the marker only in a clone, never in `pristine`:

```bash
touch "$HOME/watchtower-rehearsal/warm/rehearsal.marker"
```

A step; the last words are the copy, the step and its arguments. `<TEAM>` is what `sign.sh` printed. The line runs `run.sh` only out of a bundle with the tool's identifier and the team's signature, which covers the script:

```bash
A="$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app"; codesign --verify --strict -R '=identifier "watchtower-rehearse" and anchor apple generic and certificate leaf[subject.OU] = "<TEAM>"' "$A" && bash "$A/Contents/Resources/run.sh" warm probe
```

`run.sh` is the only way to start the tool. Before the sandbox it resolves every path and stops on an empty or missing one, checks the signature, and compares the copy with every entry of the live data folder by device and inode, links followed: a workspace can be a link to a folder elsewhere, and the sandbox hides that list from the tool. Then it starts the tool under `rehearse.sb` with an empty environment.

A Keychain error under the sandbox is the end of the rehearsal: the profile is not widened.

**`owner-view` runs before `clear` and after it.** The clearing deletes the briefs, so the short brief can be seen only before, and the Older lists only after. Each call adds to the file.

**In the background band: not a part of this rehearsal.** The app starts its daemon at the ordinary priority. Only the LaunchAgent of `watchtower service install`, on a Mac without the app, has `ProcessType` `Background` (`internal/service/launchd.go`). For such a Mac `run.sh` takes `-b` before the copy's name and puts `taskpolicy -b` in front of `sandbox-exec`. Every step prints `in the background band: yes` or `no`: here it must say `no`.

**`detect` runs on a clone of its own**, made of a cleared copy, for it moves the watermark and can add items:

```bash
cp -c -R "$HOME/watchtower-rehearsal/warm" "$HOME/watchtower-rehearsal/detect"
```

Then the run line, ending in `run.sh" detect detect --back`.

A pass looks only at what was stored since the watermark, about half an hour before the last sync of the copied database. `--back` widens that by days, only on a cleared copy. For each source the step prints how many stored rows of the owner's lie in the window and how many new items came of them; a source without such rows says `nothing to look at`, which proves nothing about it. All seven detectors read the database alone, so all run without a sync. New items from Slack reactions are no failure of the clearing: a reaction has no storing time, so the product does not hold it back; they are counted on a line of their own. With `--back` any other new item fails the step. A second `--back` on the same copy is refused: each run has a fresh clone of a cleared copy.

## Remove

After the rehearsal and only after the owner's yes. Every line stops on an empty `HOME`, and every path is the rehearsal's own.

The tool, out of LaunchServices and off the disk:

```bash
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -u "${HOME:?}/watchtower-rehearsal/tool/Watchtower Rehearse.app"; rm -rf "${HOME:?}/watchtower-rehearsal/tool" "${HOME:?}/watchtower-rehearsal/built"
```

The copies. They hold everything the live database does, the sign-ins included; `count-<name>.json` and `owner-view.txt` lie in them:

```bash
rm -rf "${HOME:?}/watchtower-rehearsal/pristine" "${HOME:?}/watchtower-rehearsal/warm" "${HOME:?}/watchtower-rehearsal/cold" "${HOME:?}/watchtower-rehearsal/cold-journal" "${HOME:?}/watchtower-rehearsal/detect"
```

The checkout, from the repo's root, then the folder. `rmdir` fails when anything is left: look at it before deleting it.

```bash
git worktree remove "${HOME:?}/watchtower-rehearsal/src" && rmdir "${HOME:?}/watchtower-rehearsal"
```

## Test

```bash
go test -v ./internal/freshstart/cmd/rehearse
```

The tests make a plain database in a temporary folder. **A skipped `TestSandbox_*` is no pass:** it means that `sandbox-exec` did not run there, as inside another sandbox. They cannot show that the signed tool gets the key: `probe` on the first working copy does.
