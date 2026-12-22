# Agent browser

An agent in a workbench session, or in the main AI Chat, can open web pages in a browser inside Watchtower, on the sites you allow. You see the page in a panel beside the session or the chat, and you can take over at any moment.

## Why use it

Some work needs a website: read an internal page, fill a form, check what an API shows. The agent browser does this while you watch, only on the sites you grant, and it reads pages as text first, so a step costs few tokens.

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

To refuse, dismiss the ask, or press **Deny** on the card. To change the sites, write your own list in **Other** on the ask, separated by commas or spaces. On the card, press **Edit sites** and change the list there. A site covers its subdomains: `example.com` also grants `app.example.com`. A shared hosting name such as `github.io` cannot be granted; grant the site's own subdomain. Watchman never answers this for you.

The panel opens by itself the first time the agent opens a page. In a session that happens only if there is room beside the terminal; in a chat it opens in front of the conversation, or behind its tab while you edit an artifact there. If you close it, it stays closed. The chip "🌐 browser" brings it back: it sits in the session header, or in the chat's toolbar. In a session the panel's drawer has two tabs, **Browser** and **Asks**. A chat's panel always has the tabs **Artifacts** and **Sources**; **Browser** joins them once the chat has a browser. While the assistant works in its browser, the line over the main chat's message box says what it does and on which site, such as **example.com · reading the page**. Plain `http://` pages open too, but a login or cookie on such a page travels unencrypted. Audio and video do not load below macOS 27.

A page outside the granted sites does not load, even from your own click. The panel shows a page headed "Blocked:" with the site's name, and says this browser opens only the sites you allowed.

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

When a site needs a sign-in, the agent asks for it, and the panel says "Sign in to example.com, then press Done". During a sign-in the panel has no **Take over** and no **Stop**: sign in in the panel, then press **Done**, or press **Cancel** to give up. The small arrow button in the status row (its tip reads "Open <site> again") loads the sign-in page anew. **Done** and **Cancel** both answer the agent's question. **Done** only tells the assistant you are through: it saves the login for later runs when it carries on with its sign-in step, so tell it to go on if it waits. While a sign-in is open, the agent cannot see what the page's text fields hold. If the sign-in sends you to another site, or you type an address that is not granted, the panel offers **Allow <site> for sign-in** or **Not now**. Allow opens that site only for the sign-in.

To see what the agent did, ask it to show its browser log. The agent runs `watchtower browser log --session N` (a terminal session) or `--chat N` (a chat) with its own number; the command needs one of the two. In the main chat the assistant first shows an approval card for this command. It lists each call: time, site, bytes, whether it worked. A call that ended without a known result reads "unfinished". It never shows page text.

The switches: in the workbench's header, the ⋯ menu, **Project Setup…**, group **Agent**, row **Agent browser**; and in Settings, **Profile**, the row **Agent browser in chats**. Off closes the open browsers at once. Workbench sessions follow their workbench's switch, not the chats one.

## When it's empty or wrong

- **"Open Watchtower and try again".** The app is closed. Open it; the agent can run the step again.
- **"Watchtower closed during the call; the page is gone."** The app quit during the call. Open it and ask again. After **Stop** the agent hears "the owner stopped the browser" instead.
- **The agent says "the agent browser is off".** The switch is off. Turn it on: for a session in the workbench header's ⋯ menu, **Project Setup…**, group **Agent**; for the main chat in Settings, **Profile**.
- **A folder set up with version 0.34 or older: the agent has no browser skill or command, or each new session shows a failed `watchtower-browser` server.** The folder still has the old browser's setup. Press **Re-run Setup** in the header ⋯ menu, once per workbench. One press covers all the workbench's folders. If the old server cannot be removed, the result says so.
- **"the agent browser works only in the main AI Chat and in workbench sessions".** Other chats, such as a target's chat, have no browser.
- **A page looks bare, with no styles or pictures.** It loads them from another site you have not allowed. The agent hears which sites its styles and scripts come from and can ask for them. When you allow new sites, the browser starts blank and the agent opens the page again.
- **The agent waits.** You have the wheel, or a sign-in is open. Press **Give back to agent** or **Done**.
- **"The page did not open: …".** The panel names the reason. Open the address again, or **Stop** and ask anew.
- **The panel says "The page crashed twice in a minute, so the browser was closed."** The grant ended with it. The agent has to ask for the sites again.
- **Cookies were not imported.** The agent names the reason. If macOS blocked it, turn on Watchtower in System Settings → Privacy & Security → Full Disk Access, then grant again.
- **A site shows a login page after a cookie import.** The cookies may be from another Chrome profile: open the right one in Chrome, then grant again. Some sites refuse copied cookies: sign in in the panel.
- **A passkey does not work.** Pick another way to sign in, or sign in in Chrome and grant with its cookies.
- **A site says the browser is not supported, or refuses the sign-in.** Some sites turn away browsers built into an app. Watchtower does not work around that. Use your own browser for such a site.
- **A site wants a name and password in a browser window of its own (HTTP login).** The panel cannot show that window, so the site answers that you are not authorized.
- **A site on another port does not open.** Only the usual web ports work, so an address such as `example.com:8443` is blocked.
- **A question from the page gets the answer "no".** When a page asks you to confirm or type something in a pop-up box, the browser says no at once, also while you are using it.
- **Every page fails behind a corporate proxy.** A proxy has not been tried with it.
- **Codex.** Codex chats have no browser. A Codex session may be blocked from reaching the app by its sandbox.

## Related

- [AI chat permissions](../ai-chat-permissions.md)
- [Asks](asks.md)
- [Sessions](sessions.md)
- [Workbench](README.md)

For developers: [docs/features/agent-browser.md](../../../features/agent-browser.md)
