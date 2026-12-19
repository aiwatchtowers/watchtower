# Headless host

Relay isn't in the current version of Watchtower for iPhone, and a headless host links a phone only over Relay.

A headless host runs your workbenches on a Linux box or on a Mac without the Watchtower app, and you drive them from your iPhone. It suits a small always-on machine with no screen, like a Raspberry Pi on a shelf.

## Why use it
<!-- learn: none -->

You start a Claude Code session on the Pi's workbench from your phone before you leave. The agent works while you are out; its asks, permission prompts and chat reach the phone, and you answer them there. Your laptop can stay shut.

## How it works
<!-- learn: none -->

The host runs the Watchtower daemon as a user service, which holds the workbenches and the link to your phone. Your sessions survive a daemon restart, such as an update.

The host reaches your phone only through the relay: outbound connections only, no listening port. Everything it sends is end-to-end encrypted, as on the Mac. There is no iCloud path, so only a phone with a Relay subscription can link it, and the host takes one of that subscription's relay slots.

A headless host does less than the Mac app:

- **No recordings.** It cannot transcribe, so your recordings stay on the phone.
- **No clipboard fallback.** A line the session cannot take right now fails with a message instead of going to a clipboard.
- **Only the workbenches.** Slack, Gmail, Jira and the other sources, digests and briefings are off. For those, set up an [always-on host](../start/always-on-host.md).
- **Unencrypted on Linux.** A Linux box's database is not encrypted: keep its disk to yourself.
- **Always away on Linux.** Work alerts always go to the phone. A Mac without the app sends them only while you are away from it.

## Using it
<!-- learn: none -->

### Set up a Linux box

You need a 64-bit Linux with glibc 2.35 or newer (Ubuntu 22.04+, Debian 12+, Raspberry Pi OS bookworm), `libssl3` and `git`.

1. Download `watchtower-<version>-linux-arm64.tar.gz` (or `-linux-amd64`) and its `.sha256` file from the release. Run `sha256sum -c watchtower-<version>-linux-arm64.tar.gz.sha256`, unpack it and put `watchtower` on your `PATH`, for example `install -m 0755 watchtower ~/.local/bin/`.
2. Install Claude Code or Codex and sign in. With no browser on the box, `claude` prints a URL: open it on another device and finish the login there.
3. Run `watchtower service install`. It creates the workspace with only the core features on, turns the hub on, starts the daemon as a systemd user service and ends with **Next: watchtower hub pair**.
4. If it prints **Run `sudo loginctl enable-linger <user>` so Watchtower starts at boot and keeps running after you log out.**, run that command once. Watchtower never runs `sudo` itself.
5. Only if you were told to use another relay: `watchtower config set hub.relay_origin <origin>`, then `systemctl --user restart watchtower.service`.
6. Make a workbench: `watchtower workbench create --folder ~/code/acme`, then `watchtower integrate claude-code` (or `codex`).
7. Run `watchtower ai background allow` to let Watchtower run AI on its own (digests, inbox, briefings). Until then background AI is paused; your sessions still run. `watchtower status` shows a **Background AI:** line.

### Link your phone

1. In a terminal on the host, run `watchtower hub pair`. It prints a QR code, a link and when the code expires.
2. Scan the code with the Watchtower app on your iPhone, or open the link on the phone.
3. The terminal shows **"<phone>" wants to link.** and **Confirm code 1234 on your phone? [y/N]**. Check the phone shows the same four digits and type `y`.
4. **Linked "<phone>".** means you are done. Any other answer refuses the link; **Ctrl-C** prints **Cancelled. Not linked.**
5. To let the phone type into sessions, start them or answer permission prompts, run `watchtower hub allow <device> typing`, `watchtower hub allow <device> start_sessions` or `watchtower hub allow <device> permissions`. `watchtower hub phones` lists the device ids; once the phone has its grant, it shows the command with its own id where it waits for one.

`hub pair`, `hub allow`, `hub unlink` and `service install` are yours alone: a coding agent's shell is refused, and `hub pair` needs a real terminal.

### On a Mac without the app

Download `Watchtower-CLI-<version>-arm64.zip` (Apple silicon only), unzip it, link `Watchtower CLI.app/Contents/MacOS/watchtower` onto your `PATH` and follow the same steps. `service install` writes a LaunchAgent instead of a systemd unit. The daemon starts only at login, so a Mac at the login window runs no hub. If the daemon stops because it can't unlock its database, fix the key and run `watchtower service install`.

A Mac set up before encryption stays unencrypted (the log says **The database is not encrypted yet.**) until you run `watchtower sync stop`, `watchtower db encrypt` and `watchtower service install`.

### Remove it

`watchtower hub unlink <device>` unlinks a phone. `watchtower service uninstall` removes the service and keeps your data and running sessions.

## When it's empty or wrong
<!-- learn: none -->

`watchtower hub status` prints the state, with the reason in parentheses when there is one.

- **The phone stops getting updates; `hub status` shows `paused (needs_relay)`.** No linked phone has an active Relay subscription. Renew it: the host resumes within 5 minutes. Meanwhile it publishes nothing and keeps its sessions and work; linking still works.
- **The terminal said Linked, but the phone shows nothing from the host; `hub status` shows `paused (not_vouched)` and `hub phones` shows the phone as `pending`.** The relay has not let the host in yet: your phone vouches for it right after you confirm the code. Keep the app open until it shows the host. If the phone showed an error, do what it says (update the app, renew Relay, or unlink a computer: an account holds three), then run `watchtower hub pair` again. The host checks again about once a minute.
- **The phone stopped getting updates; `hub status` shows `paused (vouch_revoked)`.** The host is in no phone's account any more: it was removed on the phone, or the subscription moved to another account. It publishes nothing but keeps its data and sessions. Run `watchtower hub pair` and link a phone again.
- **`hub status` shows `off (no_relay_origin)`.** This build names no relay. Run the line `hub status` prints under it: `watchtower config set hub.relay_origin <origin>`.
- **Nothing new shows up on its own (no digests, no inbox items); `watchtower status` says Background AI is paused.** A host without the app never asked you. Run `watchtower ai background allow` (add `--yes` without a terminal).
- **`hub status` shows `off (disabled)`.** The hub is off. Run `watchtower hub enable`, or `watchtower service install` again.
- **The `hub` commands say "Mobile on this Mac is run by the Watchtower app." (`desktop_host`).** This Mac has the Watchtower app, which links phones itself: use **Settings → Mobile** there. `service install` refuses on it too, with **This Mac has the Watchtower app, which runs the daemon itself.**
- **`hub status` shows `off (run_dir_unusable)`.** The session host cannot use its folder (`/run/user/<uid>`, else `~/.local/share/watchtower/.run`). Make it yours, writable by nobody else.
- **A session from the phone fails with "the session host is not running: no systemd user manager".** The daemon cannot reach your systemd user manager. Log in through a console or SSH (not `su` or `sudo -u`), or turn on linger as in setup step 4.
- **`service install` says Watchtower needs a systemd user manager.** Same cause, same fix; then run it again.
- **The terminal says "Widen this window to at least N columns to see the QR code."** Widen it and run `watchtower hub pair` again, or open the link on the phone.
- **"This code expired." or "This code was already used."** Run `watchtower hub pair` for a new code.
- **"The phone sent a new code."** The phone asked again, sometimes with the same digits. Compare the codes and answer again.

## Related

- [iPhone](iphone.md)
- [Workbench](workbench/README.md)
- [Command line](../reference/cli.md)
- [Privacy](../concepts/privacy.md#on-a-linux-host-or-a-mac-without-the-app)

For developers: [docs/features/go-hub.md](../../features/go-hub.md)
