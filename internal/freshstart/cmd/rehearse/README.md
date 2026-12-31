# rehearse

Runs the one-time clearing of the Inbox on a **copy** of a Watchtower database. It is a tool of one rehearsal: it is not in the PR, not in the app, and it is deleted after the rehearsal. What is rehearsed, in which order and what counts as a failure is in the rehearsal plan (`docs/superpowers/plans/2026-12-31-quiet-start-rehearsal.md` on the umbrella's branch).

`rehearse <folder> <step>`, one step per call. Exit code 0: the step did what it is for. 1: it failed. 2: it was refused and no database was opened.

| Step | What it does |
|---|---|
| `probe` | Opens the copy read-only, counts the schema's objects, prints the schema version |
| `migrate` | Opens the copy as the product does, timed; the version before and after |
| `count` | Rows and a hash of every table, and the facts of the plan's checks. `--save <name>` keeps the result, `--diff <name>` compares with a kept one |
| `journal-on` | Installs the triggers of a Mac linked to an always-on host |
| `clear` | What the start of the daemon does: the clearing, then the re-match. Times, and the write locks from `dblock.jsonl` |
| `detect` | One pass of the Inbox detectors with no sync and no model; new items by source |
| `owner-view` | Adds the short brief and the Older lists to `owner-view.txt`, for the owner only |

It refuses the live data under any name (a link, another case, a parent folder), a folder with a symlink or a hard-linked file in it, a folder without `rehearsal.marker`, a shell with `WATCHTOWER_CONFIG_PATH` set, and an unknown step.

**`owner-view` is called twice:** the clearing deletes the briefs, so the short brief can be seen only before `clear`, and the Older lists only after it. Each call adds to the file.

**What `detect` can show.** All seven detectors read the database alone, so all run. Each looks only at what was stored since the Inbox watermark, about half an hour before the last sync of the copied database; the step prints how far back that is. Older rows are not looked at.

## Build (the agent, from the repo's root)

```bash
B="$HOME/watchtower-rehearsal/tool/Watchtower Rehearse.app/Contents" && mkdir -p "$B/MacOS" && GOARCH=arm64 CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o "$B/MacOS/watchtower" ./internal/freshstart/cmd/rehearse && sed 's/@VERSION@/0.0.0/' scripts/WatchtowerCLI-Info.plist.in > "$B/Info.plist" && cp scripts/WatchtowerCLI.entitlements internal/freshstart/cmd/rehearse/rehearse.sb "$HOME/watchtower-rehearsal/tool/"
```

The binary keeps the CLI helper's name, for its `Info.plist` names it.

## Sign (the owner, in Terminal.app)

As `scripts/build-app.sh` signs the CLI helper: the app's profile in the bundle, the application id, the team id and the one Keychain group. Two values to fill in: the path of the app's provisioning profile, and the signing identity when the Mac has more than one Developer ID Application. The signed tool can technically open the live database, so it is deleted after the rehearsal.

```bash
P='<path of the provisioning profile>'; I='Developer ID Application'; T="$HOME/watchtower-rehearsal/tool"; A="$T/Watchtower Rehearse.app"; E="$T/WatchtowerCLI.entitlements"; X=/usr/libexec/PlistBuddy; security cms -D -i "$P" > "$T/profile.plist" && ID=$($X -c 'Print :Entitlements:com.apple.application-identifier' "$T/profile.plist") && TEAM=$($X -c 'Print :Entitlements:com.apple.developer.team-identifier' "$T/profile.plist") && $X -c "Add :com.apple.application-identifier string $ID" -c "Add :com.apple.developer.team-identifier string $TEAM" -c 'Delete :keychain-access-groups' -c 'Add :keychain-access-groups array' -c "Add :keychain-access-groups:0 string $ID" -c Save "$E" && cp "$P" "$A/Contents/embedded.provisionprofile" && codesign --force --options runtime --timestamp=none --sign "$I" "$A/Contents/MacOS/watchtower" && codesign --force --options runtime --timestamp=none --identifier watchtower --entitlements "$E" --sign "$I" "$A" && codesign --verify --strict "$A" && echo SIGNED
```

A second run needs the build again: the entitlements are filled in once.

## Run

Mark a working copy once, never `pristine`:

```bash
touch "$HOME/watchtower-rehearsal/warm/rehearsal.marker"
```

A step, always through the sandbox and with an empty environment. `C` is the working copy; the step and its arguments are the last words:

```bash
C=warm; R="$(realpath "$HOME/watchtower-rehearsal")"; A="$R/tool/Watchtower Rehearse.app"; env -i HOME="$R/$C" TMPDIR="$R/$C" /usr/bin/sandbox-exec -D TOOL="$A/Contents/MacOS/watchtower" -D BUNDLE="$A" -D FOLDER="$R/$C" -D LIVE_ROOT="$(realpath "$HOME/.local/share/watchtower")" -D CONFIG_DIR="$(realpath "$HOME/.config/watchtower")" -f "$R/tool/rehearse.sb" "$A/Contents/MacOS/watchtower" "$R/$C" probe
```

A Keychain error under the sandbox is the end of the rehearsal: the profile is not widened.

## Test

```bash
go test ./internal/freshstart/cmd/rehearse
```

The tests make a plain database in a temporary folder. They cannot show that the signed tool gets the key: `probe` on the first working copy does.
