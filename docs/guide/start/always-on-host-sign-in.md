# Sign an account in on the always-on host

Relay isn't in the current version of Watchtower for iPhone, and an always-on host works only over Relay.

Your always-on host keeps its own sign-ins: the Mac's tokens never travel to it. You sign a Google account, a Quick Connection or a calendar feed in for the host from your Mac, in the Mac's browser. Link the host first: [Set up an always-on host on a Raspberry Pi](always-on-host.md).

## Why use it
<!-- learn: none -->

Your work Google account feeds the briefing. Sign it in on the host once, and the host holds its own grant for it while the Mac is shut: you never copy a token by hand.

## How it works
<!-- learn: none -->

The host starts the sign-in and the Mac only opens the browser. Through the linked workspace, the Mac gets what the browser needs, and after you sign in it hands the browser's one-time code back. The host redeems the code itself and keeps the tokens; no token reaches the Mac, the phone or the relay.

A sign-in left open for 10 minutes expires.

For a Google account, the host checks that the browser signed in the same address as the one you picked on the Mac, and refuses any other. A Quick Connection has no such check: make sure the browser signs in the account you mean. Each host has its own grant: when the host loses its grant, the Mac keeps its own, and the other way round.

You can sign in on the host:

- **Google accounts** that sync Gmail or Calendar.
- **Quick Connections** over http that use OAuth.
- **Calendar feeds** (ICS), by their URL.

Slack, Jira, Linear, Outlook, IMAP and CalDAV accounts cannot be signed in on the host.

## Using it
<!-- learn: none -->

### Sign in from Settings
<!-- learn
id: always-on-host-sign-in
title: Sign accounts in on the always-on host
text: In **Settings → Mobile**, press **Sign In on the Host…** to give the host its own Google or Quick Connection.
area: setup
level: power
kind: feature
since: 0.34.0
action: hotkey:settings
-->

On the Mac, open Settings → Mobile → **Always-on host**. Under **Accounts on the host** or **Quick Connections on the host**, click **Sign In on the Host…** and finish in the browser. Calendar feeds are added only with the command below.

### See what the host has

On the Mac, run `watchtower aoh accounts`. It lists each of the Mac's accounts and Quick Connections with its id and its state on the host, such as `signed_in`, `revoked` or `none`. Lines marked **(only on the host)** are sign-ins the Mac does not have. The first line says when the host's list was written, **As of …**.

### Sign in a Google account

1. Find the account's id in `watchtower aoh accounts` (source `google`).
2. On the Mac, run `watchtower aoh signin --provider google --account <id>`.
3. The browser opens on Google's page. Sign in with that same account and allow access. With `--no-open`, open the URL printed under **Open this URL to sign the always-on host in:** yourself, in a browser on this same Mac: the browser returns to this Mac when you are done.
4. **Signed in on the always-on host: <account>.** means you are done.

### Sign in a Quick Connection

Run `watchtower aoh signin --connection <id>` with the connection's id from `watchtower aoh accounts` (source `mcp`), then sign in to the server in the browser that opens. **Signed in on the always-on host: <name>.** means you are done.

### Add a calendar feed

Run `watchtower aoh signin --ics --label "Team"` and paste the feed URL at the **Feed URL:** prompt (it is not shown as you paste), or pipe it in: `pbpaste | watchtower aoh signin --ics`. A feed has no browser step.

## When it's empty or wrong
<!-- learn: none -->

- **"this Mac has no always-on host linked (watchtower aoh accept)".** Link the host first: [Set up an always-on host on a Raspberry Pi](always-on-host.md).
- **"The always-on host has not published its list yet."** The host has not written its list since it was linked, or it is off. On the Pi, `watchtower service status` should show **running: yes**; then try again. The states read `unknown` meanwhile.
- **"the sign-in expired (10 minutes); run it again".** The browser stayed open too long. Run the same `aoh signin` again.
- **"the browser signed in another account than this one; sign in with the same account".** Sign out of the other account in the browser, or pick it in the account chooser, and run it again.
- **"the sign-in was cancelled in the browser"** or **"the provider refused the code; run the sign-in again".** Run the same `aoh signin` again.
- **"Google did not bind the token to the always-on host's key (dpop_unsupported); the account is not stored there".** Google did not give the host a token bound to it, so the host stored nothing. Run the sign-in again; if it fails the same way, that account works on the Mac only.
- **"the server does not let the always-on host register its own client (registration_unsupported)".** That Quick Connection's server cannot give the host its own sign-in. It stays on the Mac only.
- **"google account <id> syncs neither Calendar nor Gmail".** Turn on Gmail or Calendar for that account on the Mac first.
- **An Inbox card "<connection> is not signed in on the always-on host".** An automation ran on the host and could not reach that connection. On the Mac, **Sign In on the Always-on Host** on the card opens Settings → Mobile; click **Sign In on the Host…** next to the account or Quick Connection, then mark the card **Done**. On the iPhone the button is off: do it on the Mac. Each automation keeps one such card per connection, updated in place when it fails again. If the connection fails again after you mark it **Done**, the same card comes back unread.
- **"provider "<name>" is not signed in on the always-on host yet".** Only Google, Quick Connections and calendar feeds can be signed in on the host.
- **An account shows `revoked` in `aoh accounts`.** The host lost its grant. Run `aoh signin` for it again; the Mac's own sign-in is untouched.

## Related

- [Set up an always-on host on a Raspberry Pi](always-on-host.md)
- [Give the always-on host an AI key](always-on-host-ai.md)
- [Sources and accounts](../concepts/sources-and-accounts.md)

For developers: [docs/features/always-on-hub.md](../../features/always-on-hub.md)
