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

**2 · Take over.** Your first click or key on the page gives it to you (**Take over** does the same): the agent's next action waits ("the owner is using the browser") until you press **Give back to agent** or 2 minutes pass with no input from you. You click and type on the real page. A link outside the allowed domains stays blank, for you and for the agent.

**3 · Sign-in.** When the agent needs an account, it asks; the panel shows "Sign in to example.com, then press Done" with **Cancel** / **Done**. You sign in in the panel itself — the separate sign-in window of today is gone. A matching ask also lands in Asks (dot on the tab) so you see it from the phone too.

**4 · The switch.** Workbench settings get **Agent browser**, on by default. Off removes the tools from new sessions; running sessions change after a restart.

**5 · Watchtower closed.** The browser lives in the app, so a call while Watchtower is not running answers: "the agent browser runs inside the Watchtower app. Open Watchtower and try again."

**6 · Panel closed.** Closing the panel, minimising the window, ⌘H or switching to another app does not stop the agent: the page keeps running out of sight. The session's header chip shows "🌐 browser · app.example.com — open"; it reopens the panel on the same page.

**Start page.** Before the agent opens anything, the browser shows a short built-in page ([start.html](start.html)): what this browser is, that the agent only opens sites you allow, that clicking takes the wheel, that sign-in happens on the page, and a small practice box. It is bundled with the app, loads with no network and follows light/dark mode.

**Stop** ends the agent's browsing for this session: the page closes and the grant ends, as revoking does today.

## What the agent sees

The agent drives the browser through the CLI, not through MCP tools (ask #2748): its Bash runs `watchtower browser …`, so the tools cost nothing in context. MCP keeps one tool only, the grant ask: `browser_request(hosts, reason)` files the ask "let the agent open these sites" and returns when the owner answers.

- `watchtower browser open <url>` — answers with the address and title.
- `watchtower browser read [--mode outline|aria|text|tables|links] [--find TEXT] [--offset N] [--max-chars 4000]` — one view per call; `outline` (headings and things to click, with refs) by default.
- `watchtower browser act <ref> click|type|press|select [TEXT]` — answers with the address and title after the page settles.
- `watchtower browser eval <js>` — targeted extraction, the cheapest read.
- `watchtower browser screenshot` — writes a PNG and prints its path; only when layout matters.
- `watchtower browser login <host>` — the sign-in of state 3.

The agent learns them from a skill, `watchtower-browser`, that it loads when a task needs the web: only its one-line description sits in context (≈50 tokens), the body loads on demand. The skill is written for any agent, not only Claude Code: when to use the browser and when a plain fetch or a connector is enough, the order of work (`browser_request` → `open` → `read --mode outline` → `act` by ref → `read` again), which read mode to pick and what it costs, how to wait for the owner (the wheel, sign-in), the errors and what each means, and what never to do (no passwords in commands, no sites outside the grant, no screenshots for text). It ships with the app the way the workbench skills do — `.claude/skills/` for Claude Code, `.agents/skills/` for Codex — and in chats through the same skill set; one embedded copy, so every harness reads the same text. `watchtower browser --help` stays the short reference. A command for a host outside the grant fails with "not allowed: call browser_request first". The CLI finds its session the way the workbench tools do, from the session's environment; a command run outside a session, or by another session, is refused.

**In the main chat** Bash is open for these commands: a chat allows `watchtower browser …` without the per-call Allow card (ask #2748). Other Bash commands keep their card.

## Kept from today

Grants per session and domain, owner-only answers, the audit log and the cookie import (BROWSER-01..04). BROWSER-02 keeps its promise — nothing outside the grant loads — with a new mechanism: a navigation policy plus a content rule list in the web view instead of Chrome flags; its guard tests change, and the spec lists each.

## Who is at the wheel

Every agent command is carried out by Desktop, so Desktop keeps one flag per browser: the agent or the owner is at the wheel. The agent's clicks and keys are sent by Watchtower itself, so any other mouse or key event on the page is the owner's. While the owner is at the wheel, the agent's actions (`open`, `act`, `login`) wait up to 60 s, then answer "the owner is using the browser, try again later"; reads and screenshots still work. The owner takes the wheel with the first click or key on the page (ask #2748); the status line turns into "You have the wheel" with **Give back to agent**. The wheel goes back by that button, or by itself after 2 minutes with no input from the owner.

## Left to the spec

The Desktop socket and its failure paths (app quits mid-call, the session ends, two sessions), how cookies from saved logins and Chrome/Firefox reach the web view's store, what happens to today's MCP browser tools and `mcp --browser`, how the main chat hosts a browser and its panel, cross-origin iframes, waiting after client-side navigation, a locked screen, a Space switch, display sleep, how today's `watchtower browser enable|disable|status|log` verbs sit beside the new ones, and the docs and guide pages.
