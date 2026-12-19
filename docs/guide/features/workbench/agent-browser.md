# Agent browser

An agent in a workbench session, or in the main AI Chat, can open web pages in a browser inside Watchtower, on the sites you allow. You see the page in a panel beside the session or the chat, and you can take over at any moment.

## Why use it

Some work needs a website: read an internal page, fill a form, check what an API shows. The agent browser does this while you watch, only on the sites you grant, and it reads pages as text first, so a step costs few tokens.

## How it works
<!-- learn: none -->

Watchtower must be open: the browser lives in the app. If it is closed, the agent says "Open Watchtower and try again". Open the app and tell the agent to go on.

The browser is on by default. The agent asks for sites first: it names them and the reason. In a session this is an ask; in the main chat it is a card. You pick one of:

- **Allow, saved logins**: the logins the browser saved before.
- **Allow, cookies from Chrome** or **Allow, cookies from Firefox**: your sign-ins from that browser, for the granted sites only. Chrome makes macOS ask for Keychain access; that prompt is your consent.
- **Allow, no cookies**: a clean browser.

Dismiss the ask, or press **Deny** on the card, to refuse. To change the sites, write them in **Other**, one per line. A site covers its subdomains: `example.com` also grants `app.example.com`. On a shared host such as `github.io`, grant the site itself. Watchman never answers this for you.

The panel opens by itself the first time the agent opens a page, if there is room beside the terminal. If you close it, it stays closed; the chip "🌐 browser" in the session header (or the **Browser** tab next to **Asks** in the chat) brings it back. Plain `http://` pages open too, but a login or cookie on such a page travels unencrypted.

A page outside the granted sites does not load, even from your own click. The panel shows a blank page that names the site.

## Using it
<!-- learn
id: agent-browser-panel
title: Watch the agent's browser
text: When an agent asks for sites, allow them; a browser panel opens beside the session.
area: development
level: power
kind: feature
since: next
changed: The browser is now a panel inside Watchtower; no Node.js, Chrome or setup command.
replaces: [agent-browser]
-->

1. Ask the agent to do something on a website. It asks for the sites; allow them.
2. Watch the page in the panel. The line under it says what is going on: "The agent is using the browser".
3. To step in, click in the page or press **Take over**. The line turns to "You are using the browser · the agent waits". Press **Give back to agent** when done; after two idle minutes the agent gets it back by itself.
4. **Stop** closes the page and ends the agent's access at once. The next run asks again.

When a site needs a sign-in, the agent asks for it: "Sign in to example.com, then press Done". Sign in in the panel, then press **Done**; the browser saves that login for later runs. **Cancel** gives up. Both answer the agent's question. If the sign-in sends you to another site, or you type an address that is not granted, the panel offers **Allow <site> for sign-in** or **Not now**. Allow opens that site only for the sign-in.

To see what the agent did, run `watchtower browser log --session N` (or `--chat N`) with the number. It lists each call: time, site, bytes, whether it worked. It never shows page text.

The switches: **Agent browser** in the workbench's Settings, group **Agent**, and **Agent browser in chats** in Settings, Profile. Off closes the open browsers at once. Workbench sessions follow their workbench's switch, not the chats one.

## When it's empty or wrong

- **"Open Watchtower and try again".** The app is closed. Open it; the agent can run the step again.
- **"Watchtower closed during the call; the page is gone."** The app quit or you pressed **Stop**. Ask for the sites again.
- **The agent says the browser is off.** The switch is off. Turn it on in Settings.
- **The agent has no browser tools in an old folder.** Press **Resync** in the workbench header, once, in each folder that had the earlier Chrome browser.
- **"the agent browser works only in the main AI Chat and in workbench sessions".** Other chats, such as a target's chat, have no browser.
- **The agent waits.** You have the wheel, or a sign-in is open. Press **Give back to agent** or **Done**.
- **"The page did not open".** The panel names the reason. Open the address again, or **Stop** and ask anew.
- **"The page crashed twice in a minute, so the browser was closed."** Ask the agent to try again.
- **A site shows a login page after a cookie import.** Some sites refuse copied cookies. Sign in in the panel.
- **Every page fails behind a corporate proxy.** A proxy has not been tried with it.
- **Codex.** Codex chats have no browser. A Codex session may be blocked from reaching the app by its sandbox.

## Related

- [AI chat permissions](../ai-chat-permissions.md)
- [Asks](asks.md)
- [Sessions](sessions.md)
- [Workbench](README.md)

For developers: [docs/features/agent-browser.md](../../../features/agent-browser.md)
