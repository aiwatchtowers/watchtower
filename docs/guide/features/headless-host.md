# Headless host

A headless host links a phone only over [Relay](iphone-relay.md).

It runs your workbenches on a Linux box or a Mac without the Watchtower app; you drive them from your iPhone. It suits a small screenless machine, like a Raspberry Pi.

## Why use it
<!-- learn: none -->

Start a Claude Code session on the Pi from your phone before you leave. Its asks, permission prompts and chat reach the phone.

## How it works
<!-- learn: none -->

The host runs the Watchtower daemon as a user service, which holds the workbenches and the link to your phone. Your sessions survive a daemon restart, such as an update.

The host reaches your phone only through the relay: outbound connections, no listening port, end-to-end encrypted. There is no iCloud path, so only a phone with a Relay subscription can link it, and the host takes one of its relay slots.

A headless host does less than the Mac app:

- **No recordings.** It cannot transcribe, so your recordings stay on the phone.
- **No clipboard fallback.** A line the session cannot take now fails with a message.
- **Only the workbenches.** Slack, Gmail, Jira and the other sources, digests and briefings are off. For those, set up an [always-on host](../start/always-on-host.md).
- **A key file on Linux.** Whoever reads the disk can [open the database](../concepts/privacy.md#on-a-linux-host-or-a-mac-without-the-app).
- **Always away on Linux.** Work alerts always go to the phone; a Mac sends them only while you are away.

## Using it
<!-- learn: none -->

### Set up a Linux box

You need a 64-bit Linux with glibc 2.35+ (Ubuntu 22.04+, Debian 12+, Raspberry Pi OS bookworm), `libssl3` and `git`. A folder copied from the Mac app needs each sign-in again; an encrypted one opens only on that Mac.

1. Download `watchtower-<version>-linux-arm64.tar.gz` (or `-linux-amd64`) and its `.sha256` file from the release. Check it with `sha256sum -c` on the `.sha256`, unpack it and put `watchtower` on your `PATH`, for example `install -m 0755 watchtower ~/.local/bin/`.
2. Install Claude Code or Codex and sign in. Without a browser, `claude` prints a URL: log in on another device.
3. Run `watchtower service install`. It creates the workspace with only the core features on, turns the hub on, starts the daemon as a systemd user service and ends with **Next: watchtower hub pair**.
4. If it prints **Run `sudo loginctl enable-linger <user>` so Watchtower starts at boot and keeps running after you log out.**, run that command once. Watchtower never runs `sudo` itself.
5. Only if you were told to use another relay: `watchtower config set hub.relay_origin <origin>`, then `systemctl --user restart watchtower.service`.
6. Make a workbench: `watchtower workbench create --folder ~/code/acme`, then `watchtower integrate claude-code` (or `codex`).
7. Run `watchtower ai background allow` to let Watchtower run AI on its own (digests, inbox, briefings). Until then it is paused (your sessions still run); see **Background AI:** in `watchtower status`.

### Link your phone

1. In a terminal on the host, run `watchtower hub pair`. It prints a QR code, a link and when the code expires.
2. Scan the code with the Watchtower app on your iPhone, or open the link on the phone.
3. The terminal shows **"<phone>" wants to link.** and **Confirm code 1234 on your phone? [y/N]**. Check the phone shows the same four digits and type `y`.
4. **Linked "<phone>".** means you are done. Any other answer refuses the link; **Ctrl-C** prints **Cancelled. Not linked.**
5. To let the phone type into sessions, start them or answer permission prompts, run `watchtower hub allow <device>` with `typing`, `start_sessions` or `permissions`. `watchtower hub phones` lists the device ids; a phone waiting for a grant shows the command with its id.

`hub pair`, `hub allow`, `hub unlink` and `service install` are yours alone: a coding agent's shell is refused, and `hub pair` needs a real terminal.

### On a Mac without the app

Download `Watchtower-CLI-<version>-arm64.zip` (Apple silicon only), unzip it, link `Watchtower CLI.app/Contents/MacOS/watchtower` onto your `PATH` and follow the same steps. `service install` writes a LaunchAgent instead of a systemd unit. The daemon starts only at login, so a Mac at the login window runs no hub. If it can't unlock its database, fix the key, then run `watchtower service install`.

### Encrypt an older database

An older Watchtower cannot open an encrypted database. First [stop the sync](../troubleshooting/database-cannot-be-unlocked.md#keys-on-a-linux-host) (Mac: `watchtower sync stop`) and copy `~/.local/share/watchtower/<workspace>/`. After updating, run `watchtower service install`.

The Linux background sync encrypts an older database at its next start and logs the files (**Encrypted watchtower.db and agentlog.db.**). If it fails, the database stays unencrypted; the log says why. [Back up the whole folder](../troubleshooting/database-cannot-be-unlocked.md#keys-on-a-linux-host) with the sync stopped.

A Mac without the app does not (the log says **The database is not encrypted yet.**): stop the sync, run `watchtower db encrypt`, then `watchtower service install`. A Linux host that never runs the sync needs `db encrypt` too.

### Remove it

`watchtower hub unlink <device>` unlinks a phone. `watchtower service uninstall` removes the service and keeps your data and running sessions.

## When it's empty or wrong
<!-- learn: none -->

`watchtower hub status` prints the state, with any reason in parentheses.

- **The phone stops getting updates; `hub status` shows `paused (needs_relay)`.** No linked phone has an active Relay subscription. Renew it: the host resumes within 5 minutes. Meanwhile it publishes nothing but keeps its work; linking works.
- **The terminal said Linked, but the phone shows nothing from the host; `hub status` shows `paused (not_vouched)` and `hub phones` shows the phone as `pending`.** Your phone vouches for the host right after you confirm the code. Keep the app open until it shows the host. If the phone showed an error, do what it says (update the app, renew Relay, or unlink a computer: an account holds three), then run `watchtower hub pair` again. The host checks again about once a minute.
- **The phone stopped getting updates; `hub status` shows `paused (vouch_revoked)`.** The host was removed on the phone, or the subscription moved to another account. It publishes nothing but keeps its data and sessions. Run `watchtower hub pair` and link a phone again.
- **`hub status` shows `off (no_relay_origin)`.** This build names no relay. Run the line `hub status` prints under it: `watchtower config set hub.relay_origin <origin>`.
- **Nothing new shows up on its own (no digests, no inbox items); `watchtower status` says Background AI is paused.** A host without the app never asked you. Run `watchtower ai background allow` (add `--yes` without a terminal).
- **`hub status` shows `off (disabled)`.** Run `watchtower hub enable`, or `watchtower service install` again.
- **The `hub` commands say "Mobile on this Mac is run by the Watchtower app." (`desktop_host`).** This Mac has the Watchtower app, which links phones itself: use **Settings → Mobile** there. `service install` refuses on it too, with **This Mac has the Watchtower app, which runs the daemon itself.**
- **`hub status` shows `off (run_dir_unusable)`.** Make `/run/user/<uid>` (else `~/.local/share/watchtower/.run`) yours, writable by nobody else.
- **A session from the phone fails with "the session host is not running: no systemd user manager", or `service install` says Watchtower needs one.** Log in through a console or SSH (not `su` or `sudo -u`), or turn on linger as in setup step 4; then try again.
- **The terminal says "Widen this window to at least N columns to see the QR code."** Widen it and rerun, or open the link on the phone.
- **"This code expired." or "This code was already used."** Run `watchtower hub pair` for a new code.
- **"The phone sent a new code."** The phone asked again, sometimes with the same digits. Compare the codes and answer again.

## Related

- [iPhone](iphone.md)
- [Workbench](workbench/README.md)
- [Command line](../reference/cli.md)

For developers: [docs/features/go-hub.md](../../features/go-hub.md)
