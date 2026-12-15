# Agent browser

A Claude Code session in a workbench can open web pages in its own Chrome, separate from yours, on the sites you allow for that run. You use this page to turn the browser on for a workbench, answer the agent's access request and see what it did.

## Why use it

Some work needs a website: read an internal page, fill a form, check what an API returns. The agent browser does this in the background, in parallel with your own browsing, and only on the domains you grant. It reads pages as text and tables first, so a step costs fewer tokens than a screenshot.

## How it works
<!-- learn: none -->

The browser is off until you turn it on for a workbench. Then each new Claude Code session in its folders gets the browser tools.

Every run starts with an ask: the agent names the domains and the reason. You pick one of:

- **Allow, saved logins**: the logins the browser saved before.
- **Allow, cookies from Chrome** or **Allow, cookies from Firefox**: your sign-ins from that browser, for the granted domains only. Chrome makes macOS ask for Keychain access; that prompt is your consent.
- **Allow, no cookies**: a clean browser. Your saved logins stay as they are.

Dismiss the ask to refuse. To change the domains, write them in **Other**, one per line. A domain covers its subdomains: `example.com` also grants `app.example.com`. On a shared host such as `github.io`, grant the site itself: `acme.github.io`.

The agent can open only the granted domains. A page that redirects elsewhere is left blank, and the agent gets an error naming the site. The access ends with the session or when the agent closes the browser; the next run asks again. Watchman never answers this ask for you.

When a site needs a sign-in, the agent can open a visible window and file an ask **Sign in to example.com in the window, then press Done**. Sign in there and answer **Done**; the browser saves that login for later runs. Watchman never answers this ask either.

## Using it
<!-- learn
id: agent-browser
title: Let an agent use a browser
text: Run `watchtower browser enable --workbench N`, then allow the sites in the agent's ask.
area: development
level: power
kind: feature
since: 0.32.0
-->

1. Install Node.js 20 or newer and Google Chrome.
2. Find the workbench's number with `watchtower workbench list`.
3. Run `watchtower browser enable --workbench N`. It registers the browser in each folder of the workbench and lists what is still missing.
4. Start a new session. Sessions that were already running need a restart.
5. Answer the agent's access ask when it comes.

To see what the agent did, run `watchtower browser log --session N` with the session's number. It lists each call: time, tool, site, bytes returned and whether it worked. It never shows page text.

To turn the browser off, run `watchtower browser disable --workbench N`. Removing a folder or deleting the workbench turns it off there too, unless another workbench still has a folder in the same repository.

Worktrees of one repository share one browser registration. Turning it on for one workbench turns it on for every workbench in that repository, and `disable` from any of them turns it off for all.

## When it's empty or wrong

- **The agent has no browser tools.** Run `watchtower browser status --workbench N`. A folder that says "not registered" needs `enable`. A session started before `enable` needs a restart.
- **"need Node.js 20 or newer" or "need Google Chrome".** Install what the error names; `status` lists every missing one.
- **`enable` refuses under an AI agent.** Only you turn the browser on: run the command from a plain Terminal, not from an agent session.
- **The browser went off for a workbench nobody disabled.** Another workbench in the same repository ran `disable`, or removed its folder in another workspace. Run `enable` again.
- **Every browser tool says "no terminal session for this folder".** The agent runs outside the workbench's folders, or in another workspace than the session's. Start the session from the workbench, in one of its folders.
- **`enable` says the `claude` command is missing.** It prints the command to run yourself in that folder.
- **The agent says it waits for an ask.** Answer the ask on the Mac or the phone.
- **A site shows a login page after a cookie import.** Some sites reject copied cookies. Let the agent open the sign-in window and sign in there.
- **"is a shared-hosting suffix".** The agent asked for a whole shared host such as `github.io`. Grant the site's own subdomain in **Other**.
- **Every page fails to load on a network that needs a proxy.** The agent browser never uses a proxy, so it cannot reach the web through one yet.
- **"Keychain access refused".** You refused the macOS prompt. The run goes on without Chrome cookies.

## Related

- [Asks](asks.md)
- [Sessions](sessions.md)
- [Workbench](README.md)

For developers: [docs/features/agent-browser.md](../../../features/agent-browser.md)
