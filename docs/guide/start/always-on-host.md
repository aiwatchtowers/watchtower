# Set up an always-on host on a Raspberry Pi

An always-on host works only over [Relay](../features/iphone-relay.md).

An always-on host is a second home for your workspace: a Raspberry Pi on a shelf that keeps the briefing, the Inbox and your automations going while your Mac is shut or away. This page sets one up from a terminal on the Pi and keeps it up to date.

## Why use it
<!-- learn: none -->

You close the laptop on Friday evening. The Pi keeps the workspace going with the accounts signed in on it, and your phone reads it. When the Mac comes back, the Pi hands back what it did.

## How it works
<!-- learn: none -->

The Pi runs the Watchtower daemon as a systemd user service, like a [headless host](../features/headless-host.md). It joins your Mac's workspace through the relay: everything the two hosts exchange is end-to-end encrypted, and the Pi listens on no port.

The Pi keeps its own sign-ins. Its AI runs use its own key or sign-in ([Give the always-on host an AI key](always-on-host-ai.md)), and its Google accounts and Quick Connections are signed in for it from the Mac ([Sign an account in on the always-on host](always-on-host-sign-in.md)). No token is copied from the Mac.

The Pi gets a copy of your workspace: the last 30 days of synced messages and events, your settings, your own automations and your Memory. Knowledge and workbench automations stay on the Mac.

The Pi's database is encrypted, but its key is a file, `dbkey.dev`, in the same folder, so whoever can read the Pi's disk can open it. Keep the Pi somewhere you trust, or encrypt its disk. To back up, [stop every writer](../troubleshooting/database-cannot-be-unlocked.md#stop-every-writer) and copy the whole workspace folder: it holds `dbkey.dev`, `dbkey.json` and the database's `-wal` file.

[On This Mac Only](../concepts/ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac) holds on the Pi too: it does not send the text of a ticked source to Claude or Codex either. Raw Slack messages and mail are still copied to the Pi; transcripts never are. If you want them on the Mac alone, [remove the Pi](#remove-it).

- **Update the Pi first.** [Update it](#update-it) before you turn the switch on: an older Watchtower ignores it.
- **Who does the work.** With Ollama and the model you chose on the Mac, the Pi does it itself. Without them the work waits until your Mac takes over, also if you chose **Send to Claude or Codex** on the Mac: the Pi never sends that text.
- **Change it on your Mac.** On the Pi, `watchtower ai local set` changes only the model server and whether the model runs on battery.
- **A late change.** One you make while the Mac is offline, or just before it sleeps, reaches the Pi when the Mac is back. Until then the Pi works by the old setting.

## Using it
<!-- learn: none -->

### Before you start

- A Raspberry Pi with 64-bit Raspberry Pi OS (bookworm or newer), with `libssl3`. A 32-bit system does not work.
- Your Mac with the Watchtower app and **Mobile sync** on. Linking moves a Mac on iCloud to Relay: iPhones linked over iCloud without Relay lose their connection until they subscribe. A phone linked over iCloud cannot read the Pi; one you link over Relay later can.
- Accounts the Pi can sync: Google accounts, Quick Connections and calendar feeds. Slack, Jira, Linear, Outlook, IMAP and CalDAV sync only on the Mac.
- Your iPhone with the Watchtower app and a Relay subscription, unless a phone is already linked to this Pi.

### Install and link it
<!-- learn
id: always-on-host-set-up
title: Keep going while the Mac is away
text: Link a Raspberry Pi as an always-on host: it runs the briefing, Inbox and automations while your Mac sleeps.
area: setup
level: power
kind: feature
since: 0.34.0
-->

1. Download the Linux build of the same Watchtower your Mac runs, with its `.sha256` file, from the Watchtower release of that version on GitHub (`watchtower-v<version>-linux-arm64.tar.gz`). With the GitHub CLI: `gh release download v<version> --repo aiwatchtowers/watchtower --pattern 'watchtower-*-linux-arm64.tar.gz*'`. Run `sha256sum -c watchtower-v<version>-linux-arm64.tar.gz.sha256` and stop if it does not print `OK`. Unpack it with `tar -xzf watchtower-v<version>-linux-arm64.tar.gz` and put `watchtower` on your `PATH`, for example `mkdir -p ~/.local/bin && install -m 0755 watchtower ~/.local/bin/`. If the shell then cannot find `watchtower`, log in again.
2. Install Claude Code or Codex on the Pi. Whether it signs in or uses an API key is the next page's business: [Give the always-on host an AI key](always-on-host-ai.md).
3. In a terminal on the Pi (not over `su` or `sudo -u`), run `watchtower aoh link`. It installs the service, pairs your phone and then prints a **Link code** to enter on the Mac. The code works until the time printed next to it; run `watchtower aoh link --no-pair` for a new one.
4. If it prints **Run `sudo loginctl enable-linger <user>` so Watchtower starts at boot and keeps running after you log out.**, run that command once. Watchtower never runs `sudo` itself.
5. Pair the phone: scan the QR code with the Watchtower app, check the phone shows the same four digits as **Confirm code 1234 on your phone? [y/N]** and type `y`. A Pi that already has a phone skips this with `watchtower aoh link --no-pair`.
6. On the Mac, open Settings → Mobile → **Always-on host**, click **Link a Host I Set Up…**, type the **Link code** and click **Continue**. In a terminal, `watchtower aoh accept` does the same.
7. Check that both show the same four digits. Click **Link** on the Mac and type `y` on the Pi at **Both hosts should show 1234. Same on both? [y/N]**. **Linked the always-on host** on the Mac means you are done.
8. The Pi ends with **Next: watchtower ai background allow**. Run that on the Pi and answer `y` at **Allow background AI? [y/N]**: background AI is your answer on each host, and the Mac's answer does not travel.
9. Sign your accounts in for the Pi from the Mac: [Sign an account in on the always-on host](always-on-host-sign-in.md). Until then the Pi has no account of its own to sync.

`aoh link`, `aoh accept` and `service install` are yours alone: a coding agent's shell is refused.

### On your phone

The Mac and the Pi show as one tower. Under its name a line says what the Pi is doing: **Always-on host is keeping things going**, catching up, away, or what it needs from you. The Inbox comes from whichever of the two is keeping the workspace now, so you do not switch.

While the Pi holds the work, Chats has no **New chat**: chats run on the Mac only. You can still read them.

A chat's or a workbench's proposal is the Mac's too. Approving, declining, retrying or dismissing one on the phone works while the Pi holds the work: the Mac runs it, as if you pressed it there. Approving a proposal that creates a track, reminder or idea waits until the Mac has taken work back from the Pi: nothing happens yet, so press it again then.

### Update it

Watchtower on the Pi does not update itself.

1. Download the version your Mac now runs the same way: `gh release download v<version> --repo aiwatchtowers/watchtower --pattern 'watchtower-*-linux-arm64.tar.gz*'`.
2. Run `sha256sum -c watchtower-v<version>-linux-arm64.tar.gz.sha256`. Stop if it does not print `OK`.
3. Unpack it and replace the binary in the same place: `install -m 0755 watchtower ~/.local/bin/`.
4. Run `watchtower service install`. It restarts the running service, so the new binary runs.
5. Run `watchtower version` to check the version.

### The update that clears the Inbox

One update [clears the old Inbox once](../troubleshooting/tab-is-empty.md#an-update-cleared-the-inbox-once). Only the Mac does it, while it holds the work, and then tells the Pi. **Leave the Mac open and online for the first few minutes after you update it.**

If the Mac sleeps before the Pi knows, the Pi goes on with the old Inbox, and a few old cards can come back later. They are ordinary cards: **Done** or **Dismiss** closes them for good.

In two rare cases a new Slack message gets no place in the Inbox. Both need a Pi that syncs Slack by itself. The message stays in Slack and in Watchtower's search.

- **It joined an old card.** While the Mac was away, the Pi added the message to a card the Mac had already deleted. The longer the Mac is away, the likelier this is.
- **It came just before the clearing.** The Pi stored it, then lost its connection before it listed the message or handed the work back, and the Mac cleared the Inbox without knowing of it.

If the Mac slept or the Pi was offline around the update, look through Slack once for that time.

### Remove it

1. In Settings → Mobile → **Always-on host**, click **Remove Always-on Host…**, then **Remove**; or run `watchtower aoh unlink` on the Mac. Watchtower first takes the work back from the Pi, then tells the relay the Pi is removed and changes the workspace key, so the Pi cannot read anything new. It shows each step; if the Pi is off, it waits until the Pi's lease runs out (at most 10 minutes). You can close the window or the terminal: Watchtower finishes in the background.
2. **Removed** means the Mac is done. If the Pi is on, it notices at its next check, unlinks its phones, signs its accounts out and erases its workspace keys. The data it already synced stays in its database, and an API key you stored stays too. To clear the Pi, run `watchtower service uninstall` on it, then delete `~/.local/share/watchtower` and the key file `set-key` printed, or erase the SD card.
3. If the Pi is lost or broken for good, click **It Is Gone for Good** on its **Removed** row after step 1, or run `watchtower aoh unlink --gone-for-good` on the Mac: its copy on the relay is deleted at once instead of after 30 days.
4. If `watchtower aoh status` or `watchtower hub status` on the Pi shows `removed_suspected` and it does not go away (the Pi was off while it was removed and the relay no longer knows it), run `watchtower aoh unlink` on the Pi to clean it up.

`aoh unlink` is yours alone: a coding agent's shell is refused.

## When it's empty or wrong
<!-- learn: none -->

- **`aoh accept` says "the hub is off; turn it on with: watchtower hub enable".** The Mac's hub is off. Run `watchtower hub enable` on the Mac and accept again.
- **"the hub is not on the relay, which the workspace link needs".** The workspace link goes only through the relay, and that host's hub is not on it. On the Mac, link its phone over Relay; on the Pi, run `watchtower aoh link` without `--no-pair` so it pairs a phone. Then start the link again.
- **"a workspace link is already running".** Another `aoh link` or `aoh accept` is still open. Finish or close it first.
- **"No workspace key for <phone>: it is linked over iCloud and needs the relay to read the always-on host".** The link worked, but that phone cannot read the Pi; the phones linked over Relay can. Follow the Pi from one of those.
- **"The keys are sent; waiting for the always-on host to confirm it holds them."** The Pi stopped before it confirmed. Run `watchtower aoh link --no-pair` on the Pi; if it prints a new code, accept that code on the Mac, and if it finishes without one, run `watchtower aoh accept --resume`.
- **"Watchtower needs a systemd user manager, and this shell cannot reach one."** Log in to the Pi through its console or SSH (not `su` or `sudo -u`), or run `sudo loginctl enable-linger <user>`, then run `watchtower aoh link` again.
- **"refused: the always-on host is writing now…".** You ran a sync, a digest, a briefing or an automation from the Mac's terminal while the Pi holds the work. Nothing was written. Try again once the Mac has taken the work back.
- **The Mac does not take the work back.** **Mobile sync** is off on the Mac, so the Pi keeps going on its own. Turn it on in Settings → Mobile, or remove the Pi.
- **The Pi waits because its clock is off.** Turn on time sync on it: `sudo timedatectl set-ntp true`.
- **You want to know what the Pi is doing.** Run `watchtower aoh status` on the Pi or the Mac; it works with the hub off. It prints who holds the work and the reasons the Pi is stuck, such as `llm_login_expired` or `account_unmapped`. With the hub off the status can be old: **As of** says when it was written.
- **The Pi's entry on the phone says "Removed from the workspace".** The Pi was unlinked from the Mac. The phone shows the Mac alone, and **Forget** takes the Pi's entry away.
- **The Inbox says "A press queued for <tower> wasn't applied — it no longer runs this Inbox. Press it again."** You pressed a card while the phone was offline, and by the time the press went out the other host had taken over the Inbox. Watchtower could not send the press on to it: that host did not have the card as you saw it, more than 10 minutes had passed since you pressed it, or the card there was still busy with another press. Usually nothing was changed, but if the app was closed while the press was going through, it may have run. Before you press again, check that the action did not run, as in the next entry. Then find the card in the Inbox now on screen and press it again.
- **A press on your phone changed nothing after the other host took over.** Watchtower sends such a press on by itself only when the Mac and the Pi both run a version that can tell it is the same press, so it happens once. Update both. Before you press again, check that the action did not run: an unchanged card does not show that. For **Run Now**, wait until the Mac has taken the work back from the Pi. Then, on your Mac, open the automation's card in **Automations** and look in **History**. If the Pi went offline or lost its connection, a missing entry there does not prove that the run never started. Check what the automation was meant to do before you press again.
- **Nothing new shows up while the Mac is away.** `watchtower ai background status` on the Pi does not say **Background AI: allowed**. Run `watchtower ai background allow` on the Pi and answer `y` (or add `--yes` without a terminal).
- **An Inbox card says "Check whether <automation>'s <action> went through".** A host stopped while an automation was sending a message or writing to Jira or Linear, and the host that took over cannot tell whether it landed. Watchtower never sends it again on its own. Check the channel or the issue, and send or file it yourself if it is missing. A Slack message is looked up first: if it landed, there is no card.

## Related

- [Give the always-on host an AI key](always-on-host-ai.md)
- [Sign an account in on the always-on host](always-on-host-sign-in.md)
- [Headless host](../features/headless-host.md)

For developers: [docs/features/always-on-hub.md](../../features/always-on-hub.md)
