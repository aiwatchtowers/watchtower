# Go hub: where it runs

Part of [go-hub.md](go-hub.md). The hosts the hub runs on, how it starts on each, where its keys live, how a Mac from the Swift hub is adopted, and what Linux does differently. Guide: [headless-host.md](../guide/features/headless-host.md).

## Which host, which mode

`hub.Resolve` is the daemon's only way to a hub. It runs once per daemon start.

| Host | When | Mode |
|---|---|---|
| Test workspace | `WATCHTOWER_HUB_DIR` is set ([go-hub.md](go-hub.md), "Test workspace") | `test` |
| Desktop host | a Mac with `Watchtower.app` (bundle id `com.watchtower.desktop`) in `/Applications` or `~/Applications`, or with `MobileHub/` in the app support folder | `live`, both transports |
| Headless host | Linux, or a Mac with only the CLI | `live`, relay only |

- The live dir is `<data root>/.hub` (0700, files 0600; `hub.DefaultDir`).
- **Detection is existence checks only, once at start.** An app in another place, or installed but never run, is not seen. An app installed later neither stops nor hands over a running hub, and a CLI-only Mac's `.hub` is not migrated: its phones link again.
- The daemon logs `hub: started (…)` or `hub: off (<reason>)`.
- **Relay origin**: `WATCHTOWER_RELAY_ORIGIN`, else config `hub.relay_origin`, else the build's `hub.DefaultRelayOrigin`. `https://host[:port]`, or `http://` for loopback. A release build with none refuses to build.

## A desktop host

- **Never two hubs.** `Run` holds the hub off, with no hub lock and no sidecar, until the Swift hub's state is adopted (`hub_meta.adopted_at`) or the Mac had none and the owner turned Mobile on. It stays off while a v1 session host answers or the `MobileSync` policy is off, and checks again each cycle. A `MobileHub/` that appears later is logged and never read, imported or deleted.
- It runs CloudKit when the build has the bridge, and the relay when an origin is set.
- **Desktop never opens `hubstate.db`.** Every Desktop read is `hub … --json` or the control socket. Guard: `WatchtowerDesktop/Tests/Core/DesktopNeverOpensTheSidecarTests.swift` refuses any string literal under `WatchtowerDesktop/Sources` that names `hubstate.db` or `MobileHub`.

### Adoption of a Swift hub

`hub adopt` is driven by the Desktop's `HubAdoptionDriver`: it reads the state through `--status --json`, hands the settings over on stdin (`--settings-stdin`), then the keys in a separate call (`--keys-stdin`), deletes its Keychain items, and confirms (`--confirm-deleted`).

- Go derives the Swift directory itself and leaves `MobileHub/` empty but for `MOVED`. A phone recording that was mid-transcription becomes one `failed` job with class `hub_moved`.
- Until `--confirm-deleted` the Swift identity stays in the Desktop's Keychain items, which Reset All Data does not remove.
- **Set up Mobile again** (`--set-aside`, after `no_keys`) moves the Swift files into `MobileHub/set-aside-<UTC time>/`: kept, never imported or deleted.
- When the Swift hub's state was never handed over, nothing wipes what it published, `MobileSync` `off` included: those records stay in iCloud until the owner deletes them.

### What the Desktop tells the hub

- **`desktop_heartbeat`** (`hub desktop heartbeat`, macOS only). The first one turns phone recordings on by default (`desktop_seen_at`). Its answer carries `phone_contact_at`, the Desktop's keep-awake input.
- **`desktop_view`**: `hidden`, the session ids in the Desktop's PROJ-17 Undo batch (not published, not alerted, never reopened), and `display_over`, the background counts the Desktop shows over. At most 10 000 ids each; a longer list is refused (`too_many_ids`). In memory only, ignored while the heartbeat is older than 90 s. The heartbeat's answer carries `view_needed` while the hub holds no current view.
- **`recording_claim`, `recording_progress`** and the rest of the recording queue: [go-hub-actions.md](go-hub-actions.md), "Phone recordings on the Mac".

### What the hub tells the Desktop

`desktop_watch` is a stream: the current status first, then events.

- `status`, `recording_queued`, `pair` (never a URL or a code), `switched`.
- `typing_request`: a linked phone newly asks to type, once per request. The Desktop posts the PROJ-16 notice while the app is in the background.
- `bring_forward`: an applied phone start asked for it. `devices_changed`: a link, an unlink or a grant changed.
- A headless host has no Desktop, so these reach nobody.
- **The owner-write notice.** The Desktop announces a target's done only when the newest `target_status_history` row is not `owner` (`WorkbenchOwnerNoticePolicy`). A rollup row written in the same statement takes the child change's actor. An unclaimed `watchtower targets done N` is recorded as `owner` too, so it is not announced.

## The hub's keys

- **Identity store.** `identity.ForDesktopHost` picks it once and records it in `hub_meta.identity_store` (`keychain` or `file`); later starts follow the record.
- **Released builds use the file**, `<hub dir>/identity.key` (0600), as a headless host does: `scripts/build-app.sh` and the `Makefile` pass `identity.KeychainBuildFlag=false` (pinned by `scripts/tests/test-build-app-relay.sh`).
- **Staged copy.** An adoption stages the identity first (`identity.staged.key`); `PromoteStaged` is one rename. A missing or malformed staged file is nothing staged (`identity.ErrNothingStaged`), and the live one is not touched.
- The keyring (epochs and the per-phone keys) is wiped from memory when the hub stops.

### Keychain check

Why not the Keychain: `scripts/hub-keychain-check.sh` builds two signed `watchtower` binaries of different versions and runs the hidden `hub keychain-probe write|read|delete`. On a real Mac the newer build reads the older one's item without a prompt, but cannot delete it (`errSecInvalidOwnerEdit`, -25244), because it is not the item's owner. So a hand-over, an unlink-all or a reset by an updated build could not remove old keys. The script runs from a plain Terminal and refuses under an agent marker.

`KeychainStore` stays in the code: one generic-password item (service `com.watchtower.hub`), a second staged one, every query set to fail instead of prompting.

## A headless host

- It starts only after `hub enable`. Off reasons: `disabled`, `policy_off`, `no_relay_origin`, `run_dir_unusable`.
- **Relay only**: codes and grants name `relay` alone, no shares and no bridge, and a `transport_switch` is rejected. With no paying phone it pauses ([go-hub-transports.md](go-hub-transports.md), "Who pays").
- It has no transcriber, so `capabilities.recordings` is `off`.
- Every hub and service write is an owner verb: refused under an agent marker and confirmed by the terminal (AGENT-07).

### `watchtower service install|uninstall|status`

- **Linux**: the systemd user unit `watchtower.service` (`ExecStart=<exe> sync --daemon`, restart on failure, `UMask=0077`, only `PATH` in its environment). **Mac**: the LaunchAgent `com.watchtower.daemon`, output to `/dev/null`. Goldens: `internal/service/testdata`.
- Install refuses an agent marker and a desktop host, needs a working systemd user manager on Linux, creates a headless workspace, runs `hub enable`, and writes the unit only when it differs. It hints at linger and never runs `sudo`.
- `workspace init --headless` turns off every non-core feature with a `ConfigKey` in a config it creates.
- A CLI-only Mac runs the daemon only after a GUI login.

### The session host under systemd

On Linux `sessionhost.Ensure` starts the host as the transient unit `watchtower-session-host` (`systemd-run --user --collect`), never a detached child, so a daemon restart does not take it down (PROJ-20). A failure is `ErrNoUserManager` with a class (`no_user_bus`, `not_found`, `exit_<code>`), and `session start` says so. On macOS the host is a detached child and the LaunchAgent sets `AbandonProcessGroup`.

### Builds

- `.github/workflows/linux-build.yml` builds natively on `ubuntu-22.04` and its arm twin, glibc 2.35 and `libcrypto.so.3` at least (`scripts/check-glibc.sh`), into `watchtower-<v>-linux-<arch>.tar.gz`.
- `build-app.sh` adds `Watchtower-CLI-<v>-arm64.zip` with the stapled helper bundle `Watchtower CLI.app`: the CLI needs its embedded profile for the Keychain access group, so the owner links the binary inside the bundle onto `PATH`.

## Linux behaviour

| Piece | macOS | Linux |
|---|---|---|
| Session host socket (`sessionhost.DefaultSocket`) | the per-user `confstr(_CS_DARWIN_USER_TEMP_DIR)` folder, never TMPDIR (Swift twin `SessionHostPaths.hostSocketPath`, pinned by `testdata/paths.json`); an earlier host's socket is asked too, see [workbench-session-host.md](workbench-session-host.md) "Earlier hosts" | `/run/user/<uid>` when it is a real folder of the uid with mode 0700, else `<data root>/.run` (created 0700 and checked through one `O_NOFOLLOW` descriptor; anything wrong is `run_dir_unusable`). From the uid alone: no `XDG_RUNTIME_DIR`, never `/tmp` |
| `config.AppSupportDir` | `~/Library/Application Support/Watchtower` | `<data root>/.support` |
| Peer check of the control socket (`platform/peer_*.go`) | `LOCAL_PEERCRED` | `SO_PEERCRED`; a failed read closes the connection (`TestControlSocketClosesWhenPeerCredentialsFail`) |
| `internal/policy` | MDM managed preferences | no reader, so no restriction (POLICY-01) |
| `internal/backupexclude` | Time Machine exclusion | no-op |
| `internal/auditlog` | unified-log line too | none (READ-02) |
| `internal/ownerconfirm` | the Desktop confirms owner gestures | no Desktop: refused (AGENT-07) |
| `internal/sessioncleanup` birth time | the worktree admin dir's | unknown, so a worktree not owned by record is kept |
| `internal/workbenchgit` `.worktreeinclude` | `clonefile` | plain copy |
| `internal/hub/platform` | owner-away signal from the console, keep-awake | always away, no keep-awake |
| `internal/chat` sandbox | `sandbox-exec` | refused, so claude.ai mode stays off |
| `internal/daemon` process identity | `kern.proc.pid` start time | `ps -o lstart=` under `LC_ALL=C` |
| A phone line the session cannot take | copied to the clipboard while the Desktop heartbeat is fresh, `failed` / `cannot_type` | no clipboard, `cannot_type` |
| `internal/sqlcipher` | CommonCrypto | OpenSSL `libcrypto`; the database has a key file beside it ([db-encryption.md](db-encryption.md)) |
