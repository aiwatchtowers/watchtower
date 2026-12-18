# Agent browser in the session panel — design (board #3215)

Mockup: [panel.html](panel.html) (open it in a browser; six states, neutral example.com data).
Start page: [start.html](start.html) — what a session's browser shows before the agent opens anything (review of ask #2747).
Spike behind it: [docs/research/2026-12-18-webkit-agent-browser-spike.md](../../../research/2026-12-18-webkit-agent-browser-spike.md).

## Why

Today the workbench agent browser (#2816) is headless Chrome behind `@playwright/mcp`. The owner never sees it, it is off until enabled from a Terminal, and its 19 tools cost ≈1.4k tokens in every session that has it. The owner wants three things:

1. See the browser on the right while the agent works, inside Watchtower, where asks open, and be able to step in: click, type, sign in (asks #2741, #2742).
2. On by default, with an on/off switch.
3. The tools registered for every session at the lowest token cost.

One browser per session. The same browser works in the main chat too (review of ask #2747): a chat with tools gets its own browser, shown in a panel on the right of the chat, with the same grants and tools.

## Approaches

| | What | Verdict |
|---|---|---|
| A | Keep headless Chrome; only on-by-default and cheaper tools | no panel, no stepping in — misses the main ask |
| E | Chrome with a real window placed beside Watchtower | not inside the app; window focus fights |
| B | Chrome headless, panel shows a live picture (CDP screencast) and forwards clicks | works, but a picture you click into, Node + Chrome stay required, the domain gaps of v1 stay |
| **C** | **`WKWebView` inside Watchtower, driven by the session's `mcp --browser` through a Desktop socket; Playwright's injected script vendored for snapshots and element finding** | **picked** (asks #2742, #2743): native, you click the real page, nothing to install, later reusable on the iPhone |

Owner decisions: replace Chrome completely, no fallback; when Watchtower is not running the tools answer "open Watchtower" (ask #2743). The spike (#3216) found C sound: native input reaches pages as trusted, Playwright's script runs unchanged, and the page keeps working with Watchtower in the background.

## What the owner sees

**1 · The agent works.** The first time a session's agent opens a page, the session's right panel opens on a **Browser** tab, next to the **Asks** tab already there. Top to bottom: back / forward / reload, the address, a line with what is allowed ("Allowed: example.com · cookies: saved logins"), a status line "The agent is using the browser" with **Take over** and **Stop**, then the live page. A marker shows where the agent last clicked. The terminal shows the agent's calls as one short line each.

**2 · Take over.** **Take over** gives the page to you: the agent's next action waits ("the owner is using the browser") until you press **Give back to agent**. You click and type on the real page. A link outside the allowed domains stays blank, for you and for the agent.

**3 · Sign-in.** When the agent needs an account, it asks; the panel shows "Sign in to example.com, then press Done" with **Cancel** / **Done**. You sign in in the panel itself — the separate sign-in window of today is gone. A matching ask also lands in Asks (dot on the tab) so you see it from the phone too.

**4 · The switch.** Workbench settings get **Agent browser**, on by default. Off removes the tools from new sessions; running sessions change after a restart.

**5 · Watchtower closed.** The browser lives in the app, so a call while Watchtower is not running answers: "the agent browser runs inside the Watchtower app. Open Watchtower and try again."

**6 · Panel closed.** Closing the panel, minimising the window, ⌘H or switching to another app does not stop the agent: the page keeps running out of sight. The session's header chip shows "🌐 browser · app.example.com — open"; it reopens the panel on the same page.

**Start page.** Before the agent opens anything, the browser shows a short built-in page ([start.html](start.html)): what this browser is, that the agent only opens sites you allow, that clicking takes the wheel, that sign-in happens on the page, and a small practice box. It is bundled with the app, loads with no network and follows light/dark mode.

**Stop** ends the agent's browsing for this session: the page closes and the grant ends, as revoking does today.

## What the agent sees

Before any grant a session lists one tool, `browser_open(url, reason)` (≈100 tokens). Opening a page outside the grant files the grant ask; after Allow the rest appear (MCP `list_changed`, ask #2742):

- `browser_read(mode)` — one view per call: `outline` (headings and things to click, with refs), `aria` (Playwright's full snapshot), `text`, `tables`, `links`; paged, 4000 characters by default.
- `browser_act(ref, click | type | press | select, text?)` — answers with the address and title after the page settles.
- `browser_eval(js)` — targeted extraction, the cheapest read.
- `browser_screenshot()` — only when layout matters.
- `browser_login(host)` — the sign-in of state 3.

Six tools ≈600 tokens after a grant, against ≈1.4k today.

## Kept from today

Grants per session and domain, owner-only answers, the audit log and the cookie import (BROWSER-01..04). BROWSER-02 keeps its promise — nothing outside the grant loads — with a new mechanism: a navigation policy plus a content rule list in the web view instead of Chrome flags; its guard tests change, and the spec lists each.

## Who is at the wheel

Every agent command is carried out by Desktop, so Desktop keeps one flag per browser: the agent or the owner is at the wheel. The agent's clicks and keys are sent by Watchtower itself, so any other mouse or key event on the page is the owner's. While the owner is at the wheel, the agent's actions (`browser_act`, `browser_open`, `browser_login`) wait up to 60 s, then answer "the owner is using the browser, try again later"; reads and screenshots still work. How the owner takes the wheel (first click or only the button) is ask #2748.

## Left to the spec

The Desktop socket and its failure paths (app quits mid-call, the session ends, two sessions), how cookies from saved logins and Chrome/Firefox reach the web view's store, MCP or a CLI for the agent (ask #2748), how the main chat hosts a browser and its panel, cross-origin iframes, waiting after client-side navigation, a locked screen, a Space switch, display sleep, what happens to today's `watchtower browser` CLI verbs, and the docs and guide pages.
