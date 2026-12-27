# Agent browser

An agent in a workbench session, or in the main AI Chat, can open web pages in a browser inside Watchtower, on the sites you allow. You see the page in a panel beside the session or the chat, and you can take over at any moment.

## Why use it

Some work needs a website: read an internal page, fill a form, check what an API shows. The agent browser does this while you watch, only on the sites you grant, reading pages as text first.

## How it works
<!-- learn
id: agent-browser-in-chat
title: Let the chat use a website
text: Ask the main chat to do something on a website; allow the site on its card and watch the **Browser** panel.
area: assistant
level: next
kind: feature
since: 0.35.0
action: nav:chat
-->

Watchtower must be open: the browser lives in the app. If it is closed, the agent says "Open Watchtower and try again". Open the app and tell the agent to go on.

The browser is on by default. The agent asks for sites first: it names them and the reason. In a session this is an ask; in the main chat it is a card. You pick one of:

- **Allow, saved logins** (on the chat card: **Allow, with my saved logins**): the logins the browser saved before.
- **Allow, cookies from Chrome** or **Allow, cookies from Firefox**: your sign-ins from that browser, on top of the saved logins, for the granted sites only. From Chrome they come from the profile you used last. Chrome makes macOS ask for Keychain access; that prompt is your consent.
- **Allow, no cookies**: a clean browser.

To refuse, dismiss the ask, or press **Deny** on the card. To change the sites, write your own list in **Other** on the ask (commas or spaces), or press **Edit sites** on the card. A site covers its subdomains: `example.com` also grants `app.example.com`. A shared hosting name such as `github.io` cannot be granted; grant the site's own subdomain. Watchman never answers this for you.

The panel opens by itself the first time the agent opens a page: in a session only if there is room beside the terminal (with two panes, over the other one, unless you are typing there), in a chat in front of the conversation (behind its tab while you edit an artifact). If you close it, it stays closed; the chip "🌐 browser" brings it back. A session's drawer has the tabs **Browser** and **Asks**; a chat's panel adds **Browser** to **Artifacts** and **Sources**. The line over the main chat's message box says what the assistant does, such as **example.com · reading the page**. Plain `http://` pages open too, but a login or cookie on such a page travels unencrypted. Audio and video do not load below macOS 27.

The agent opens, reads and acts only on the sites you granted. The page may load scripts, styles, images and frames from any public site, so sign-in pages and captchas draw. Addresses written as a number, other ports and downloads stay closed.

The agent neither reads nor touches a frame of another site: it shows as `[frame of another site: captcha.example.net]`, and a screenshot paints it grey.

On macOS 15.3 and older the agent cannot act on a page that hides a frame of another site, such as some captchas. It still reads the page and asks you to do that step: take over, do it, give the browser back.

## Using it
<!-- learn
id: agent-browser-panel
title: Watch the agent's browser
text: When an agent asks for sites, allow them; a browser panel opens beside the session.
area: development
level: power
kind: feature
since: 0.35.0
changed: The browser is now a panel inside Watchtower; no Node.js, Chrome or setup command.
replaces: [agent-browser]
-->

1. Ask the agent to do something on a website. It asks for the sites; allow them.
2. Watch the page in the panel. The line under it says what is going on: "The agent is using the browser".
3. To step in, click in the page or press **Take over**. The line turns to "You are using the browser · the agent waits". Press **Give back to agent** when done; after two minutes without your input the agent gets it back by itself.
4. **Stop** closes the page and ends the agent's access at once. The next run asks again.

When a site needs a sign-in, the agent asks for it, and the panel says "Sign in to example.com, then press Done". During a sign-in the panel has no **Take over** and no **Stop**: sign in in the panel, then press **Done**, or press **Cancel** to give up. **Done** and **Cancel** both answer the agent's question. **Done** only tells the assistant you are through: it saves the login for later runs when it carries on with its sign-in step, so tell it to go on if it waits. While a sign-in is open, the agent cannot see what the page's text fields hold.

After **Take over**, or in a sign-in, you may go to any public site. On a site the agent may not use, the status line reads "You are using the browser · hidden from the agent".

A button such as "Sign in with Google" opens a **sign-in window** over the page, with its own address line and **Close**; only your own click opens one. **Give back to agent**, **Done** or **Cancel** closes it, and closes a page on a site the agent may not use: "This page is closed. The agent works only on example.com, so accounts.example.net was closed when you gave the browser back."

To run a script (`eval`) the agent must ask: the panel shows **Let the agent run this script on example.com?** with the script whole, and the browser chip gets a dot. A script can send what is on the page to any site.

**Run once** runs it; **Do not run**, or 90 seconds without an answer, means no. After you took over, **Run once** waits for **Give back to agent**. After a script ran the panel warns "An agent's script ran on this page · reload it before you type a password" until a new page loads.

To see what the agent did, ask it to show its browser log (`watchtower browser log --session N` or `--chat N`; in the main chat an approval card comes first). It lists each call, never page text.

The switches: in the workbench's header, the ⋯ menu, **Project Setup…**, group **Agent**, row **Agent browser**; and in Settings, **Profile**, the row **Agent browser in chats**. Off closes the open browsers at once. Sessions follow their workbench's switch.

## When it's empty or wrong

- **"Open Watchtower and try again".** The app is closed. Open it; the agent can run the step again.
- **"Watchtower closed during the call; the page is gone."** The app quit during the call. Open it and ask again.
- **The agent says "the agent browser is off".** The switch is off. Turn it on: for a session in the workbench header's ⋯ menu, **Project Setup…**, group **Agent**; for the main chat in Settings, **Profile**.
- **A folder set up with version 0.34 or older: no browser skill, or a failed `watchtower-browser` server in each new session.** Press **Re-run Setup** in the header ⋯ menu, once per workbench; it covers all its folders.
- **"the agent browser works only in the main AI Chat and in workbench sessions".** Other chats, such as a target's chat, and Codex chats have no browser.
- **The agent waits.** You took over, or a sign-in is open. Press **Give back to agent** or **Done**. After 2 minutes without your input the browser goes back by itself, except in a sign-in, with a sign-in window open, or on a site the agent may not use.
- **"The page did not open: …".** Open the address again, or **Stop** and ask anew.
- **The panel says "The page crashed twice in a minute, so the browser was closed."** The grant ended with it. The agent has to ask for the sites again.
- **Cookies were not imported.** The agent names the reason. If macOS blocked it, turn on Watchtower in System Settings → Privacy & Security → Full Disk Access, then grant again.
- **A site shows a login page after a cookie import.** The cookies may be from another Chrome profile: open the right one, then grant again.
- **A passkey does not work.** Pick another way to sign in, or grant with Chrome's cookies.
- **A site says the browser is not supported, or refuses the sign-in.** Some sites, Google among them, turn away browsers built into an app, and a captcha may take the browser for a robot. Watchtower does not work around that. Use your own browser, or import cookies from Chrome.
- **A question from the page gets the answer "no".** When a page asks you to confirm or type something in a pop-up box, the browser says no at once, also while you are using it. A sign-in that asks that way fails.
- **A page can fool the agent** into typing what it knows into the page's own form. Grant only sites you trust.

## Related

- [AI chat permissions](../ai-chat-permissions.md)
- [Asks](asks.md)
- [Sessions](sessions.md)
- [Workbench](README.md)

For developers: [docs/features/agent-browser.md](../../../features/agent-browser.md)
