# Agent browser — a thin token-economic layer over Playwright MCP

**Board:** #2816 (feature), #2817 (spike, done), #2818 (this spec)
**Status:** draft for owner review

## Why

A workbench agent should be able to work in a real browser on the owner's behalf, isolated from the owner's own Chrome, and pay as few tokens as possible per step. Claude in Chrome drives the owner's live browser and needs the owner's attention; Watchtower's agent should run in the background, in parallel, with exactly the access the owner granted for that run.

## What the spike measured (#2817)

Off-the-shelf servers (`@playwright/mcp` 0.0.87, `chrome-devtools-mcp` 1.16.0) passed all five tasks (read, form, table, network JSON, login). Numbers are estimates (chars/4, images w·h/750):

- Tool schemas cost ~5.5k tokens per session (Playwright, 25 tools) and ~8.9k (chrome-devtools, 37 tools).
- On a large page the accessibility snapshot costs more than a screenshot (table page: 149k vs 51k); a targeted JS extraction costs 10–1000× less than either (table: 0.2k, article: 6.3k vs 52.5k).
- Response bodies of network requests are available in both.
- A persistent headless profile loses session cookies on close; `--isolated --storage-state <file>` restores a login.
- A killed Chrome makes the next call fail after 9 ms; the call after that relaunches Chrome on `about:blank` (tab state lost).
- Two servers on one profile: the first wins, the second gets "Browser is already in use".
- Neither server imports cookies from another browser.

Conclusion: the engine and CDP are solved; what is missing is (1) a per-run session with owner-granted access and cookies, (2) tools that steer the agent to the cheap path, (3) recovery after a crash.

## Decisions

- D1. Spike on off-the-shelf tools before any spec — ask #2364.
- D2. Engine: Chromium over CDP, a separate profile per session (no WKWebView, no attaching to the owner's Chrome) — ask #2364.
- D3. Cookies: sign-in inside our window, plus import from Chrome/Firefox with explicit consent — ask #2364.
- D4. Inside the domain allowlist the agent acts without asking (writes included); outside it, nothing — ask #2364.
- D5. Every launch is a new browser session; the owner sets its access (domains, cookie source) at launch — ask #2364 (owner's note).
- D6. A thin layer over `@playwright/mcp`, not an own Go CDP layer — ask #2369.
- D7. No new Desktop screen in v1: the grant and the sign-in go through owner asks, which already render on the Mac and the phone — this spec (keeps v1 without a mockup round; a settings screen is a later phase with its own mockup).

## Shape

```
Claude Code session ──stdio──▶ watchtower mcp --browser  (Go, our layer)
                                  │  grant check, allowlist, curated tools,
                                  │  audit rows, output files, crash restart
                                  └──stdio──▶ @playwright/mcp (pinned, child)
                                                 └──CDP──▶ Google Chrome, --isolated
```

- **Server.** `watchtower mcp --browser --workbench N` is a separate MCP server, registered per folder as `watchtower-browser` (`claude mcp add --scope local`, main checkout for a linked worktree — the same rule `registerWorkbenchMCP` follows). It is not part of `watchtower mcp --workbench` and not in `internal/tools`' registry: the workbench server's tool list and its guards stay as they are.
- **Opt-in.** `watchtower browser enable|disable|status --workbench N` registers or removes the server in each folder of the workbench. Nothing is registered by default.
- **Child.** The layer starts `npx --yes @playwright/mcp@<pinned> --browser chrome --headless --isolated --storage-state <fd or temp> --allowed-origins <grant> --output-dir <session dir> --image-responses omit` in its own process group (`externalmcp`'s stdio transport and `killProcessGroup`). Requirements checked by `watchtower browser status`: Node ≥ 20 on PATH, Google Chrome installed. A missing one is a plain error naming it, never a silent fallback.
- **Allowlist.** `--allowed-origins` is not a security boundary (the README says so, and it does not affect redirects), so the layer also refuses `navigate` to a host outside the grant and checks the page URL after every action; a page that ended up outside the grant (redirect) is navigated back to `about:blank` and the tool returns an error naming the host. Matching is by registrable domain plus its subdomains (`example.com` grants `app.example.com`).

## Tools (the curated set)

Target: the whole schema under 3k tokens (guard test on the serialized tool list). Large outputs go to a file in the session's output dir; the tool returns its path, size and the first 2 000 chars.

| Tool | What it returns | Backed by |
|---|---|---|
| `browser_open(domains[], reason)` | a session id once a grant is approved; else "waits for the owner, ask #N" | grant flow below |
| `browser_navigate(url)` | final URL, title, an outline: headings, counts of links, forms, tables | child `browser_navigate` + JS outline |
| `browser_read(selector?, format=markdown\|text, max_chars)` | page or element text as Markdown | child evaluate (JS extraction) |
| `browser_table(selector?, index?)` | rows as JSON | child evaluate |
| `browser_find(query)` | interactive elements whose name/role/text match, with refs | full snapshot to a file, filtered in Go |
| `browser_snapshot(scope_ref?, depth?)` | the subtree under a ref (default: interactive elements only) | same, filtered in Go |
| `browser_changes()` | what changed in the snapshot since the previous call (added/removed lines) | Go line diff over the snapshot text |
| `browser_click/type/fill_form/select/press/wait_for` | passthrough, then URL + outline delta | child tools unchanged |
| `browser_network(url_contains?, types=xhr,fetch, body=false, max=20)` | matching requests; body on request, cut at 64 KB | child network tools; images/fonts/css/analytics dropped |
| `browser_eval(js)` | the JSON result | child evaluate |
| `browser_screenshot(selector?)` | an image, only when asked | child screenshot |
| `browser_login(domain)` | opens a visible Chrome window for the owner to sign in | login flow below |
| `browser_close(save_logins=true)` | ok | export storage state, stop the child |

The tool descriptions say plainly: start with `browser_read`/`browser_find`, take a snapshot of a part, a screenshot only when layout matters.

## Session grant (D4, D5)

1. `browser_open(domains, reason)` inserts an owner ask (kind question, origin `browser_grant`, bound to the calling session) and returns at once: "waits for the owner, ask #N". The agent ends its turn; the answer reaches the session as the usual typed line.
2. The ask lists the domains and the reason and offers: *Allow, saved logins* / *Allow, cookies from Chrome* / *Allow, cookies from Firefox* / *Allow, no cookies* / *Refuse*. The owner may narrow or widen the domain list in "Other" (one domain per line).
3. On the next `browser_open` call with the same domains the layer reads the answer (`get_ask` path), builds the storage state (saved logins and/or an import, filtered to the granted domains) and starts the child.
4. A grant lives as long as its session: `browser_close`, the MCP server exiting, or the Claude Code session ending all end it. A new run asks again.

The only writer of a grant is the owner's answer; the agent can only request one.

## Saved logins and import (D3)

- **Storage.** Table `browser_logins` (one row per registrable domain: `domain` PK, `storage_state` JSON of that domain's cookies and origins' localStorage, `source` `signin|session|chrome|firefox`, `updated_at`) in the encrypted database. The child gets the merged state through an inherited pipe (`/dev/fd/N`); if `@playwright/mcp` refuses a pipe, a 0600 `wt-browser-state-*` temp file held with `fsutil.HoldTempFile` for the child's run and added to `fsutil.StaleTempPatterns`.
- **Sign-in.** `browser_login(domain)` starts a second, visible child on the same grant and inserts an ask "Sign in to <domain> in the window, then press Done". On Done the layer exports that child's storage state, writes the domain's row (`source=signin`), closes the window, and the headless child reloads the state.
- **Session save.** `browser_close(save_logins=true)` exports the state and upserts a row per granted domain (`source=session`).
- **Firefox import.** Copy `cookies.sqlite` of the default profile (path from `profiles.ini`) to a temp file, read rows for the granted domains, delete the copy.
- **Chrome import.** Copy `Default/Cookies`, read the key with `security find-generic-password -w -s "Chrome Safe Storage"` (macOS shows its own Keychain prompt — this is the consent the owner gives), derive AES-128 with PBKDF2-SHA1 (salt `saltysalt`, 1003 iterations), decrypt `v10` values, drop the 32-byte SHA-256 host prefix newer Chrome puts in front of the plaintext. Only rows of granted domains are read. A refused prompt is an error "Keychain access refused", the grant goes on without cookies.
- **Known limit.** Google's device-bound sessions (DBSC) and some anti-bot checks may reject imported cookies; the session then sees a login page and the agent should call `browser_login`.

## Audit

Table `browser_audit` (`id`, `session_id`, `ask_id` of the grant, `tool`, `host`, `bytes_out`, `ok`, `created_at`); one row per tool call, ids and sizes only, never page text or URLs' query strings (FILES-01). `watchtower browser log --session N` prints it.

## Writers and races

| Data | Writers | Race and who wins |
|---|---|---|
| `browser_logins` row of a domain | session save, sign-in, import (all in the browser server) | two sessions saving the same domain: last `updated_at` wins (single-row upsert, no merge). Sign-in beats an older session save only by time — accepted: both are the owner's real cookies. |
| grant | the owner's answer only | none: the server reads, never writes it |
| `browser_audit` | the browser server, append only | none |
| child profile | one child per session (`--isolated`, in memory) | none: no shared profile, so the spike's "Browser is already in use" cannot happen |
| registration in a folder's `.claude` config | `watchtower browser enable/disable` | two enables: the second replaces the entry with the same one (idempotent) |

## Failure paths

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| child start | Node or Chrome missing | `browser_open` errors naming the missing one; no ask is filed | T2: fake PATH without node |
| any tool | Chrome or the child dies mid-call | the layer sees the call fail or the pipe close, restarts the child once with the state saved at open plus the last export, navigates to the last URL, returns an error "browser restarted, page state lost, repeat the action" | T2: stub child that exits mid-call |
| any tool | second crash within 60 s | session closed with an error; no restart loop | T2: stub that always exits |
| host exits (Claude Code quits, MCP server killed) | process group stopped | child gone with it; the temp state file (if any) is released and swept; cookies set since the last export are lost | T2: kill the server, assert no child, no file after sweep |
| grant | owner refuses or never answers | `browser_open` returns refused / still waiting; nothing runs | T4: answered refuse, open ask |
| allowlist | redirect outside the grant | back to `about:blank`, error naming the host, audit row `ok=0` | T4: stub page redirecting to another host |
| sign-in | owner closes the window without Done | the ask stays open; Done then reports "window closed, nothing saved" | T4 |
| Chrome import | Keychain refused, DB locked, unknown version prefix | error per case; the grant continues without cookies | T5: fixtures for v10, prefixed, unknown |
| save | DB busy at `browser_close` | write in one short transaction under `busy_timeout`; on failure the error is returned and logged by id, the session still closes | T1 |

## Prompt injection

Page content is untrusted. The layer wraps every text result in a marker saying it is page content, not instructions. The allowlist bounds where the agent can go, not what an allowed site can say: an allowed site that hosts user content can still carry injected text, and inside the allowlist the agent writes without asking (D4). This is the accepted risk of D4; the audit log is how the owner sees what happened. Ties to epic #551.

## Out of v1

Codex sessions (Claude Code only; the Codex MCP config is a follow-up), an MDM policy key to forbid the feature, a Desktop settings screen for saved logins (needs its own mockup), Safari import (needs Full Disk Access), chrome-devtools-mcp, the phone.

## Tasks and the tests that hold each promise

- **T1 Migration + store.** `browser_logins`, `browser_audit`; upsert/read/delete methods; one short write transaction per save. Tests: upsert last-wins, filter by domain set, busy DB error path. Mirror into `schema.sql`, `TestAllTablesExist`, regenerate golden and Desktop test schema.
- **T2 Child and recovery** (`internal/agentbrowser`). Launch args, process group, requirements check, one restart then close, temp file hold and sweep pattern. Tests with a stub child binary (reaped in `t.Cleanup`), no wall-clock waits (injected clock for the 60 s window).
- **T3 Curated tools.** Outline, read, table, find/snapshot filter, changes diff, network filter, output files, the untrusted-content marker. Tests: Go filters and diff on snapshot fixtures from the spike (public pages only), schema budget < 3k tokens, big output goes to a file.
- **T4 Grant, allowlist, sign-in, audit.** Ask insertion and answer parsing, domain matching, redirect check, sign-in Done flow, audit rows without text. Tests per failure row above; FILES-01 canary for the package.
- **T5 Cookie import.** Firefox and Chrome readers on fixture databases built in the test (no real profile), key derivation and `v10` + prefix decryption vectors, Keychain call behind an interface.
- **T6 Wiring and docs.** `watchtower mcp --browser`, `watchtower browser enable|disable|status|log`, process role `mcp:browser` for lock metrics, feature note `docs/features/agent-browser.md` + README summary + CLAUDE.md line, guide page. Tests: registration args for a plain folder and a linked worktree, status with Node/Chrome missing.

## Guard tests touched

- `internal/db`: `TestAllTablesExist` fails until the two tables are added (T1 adds them); `TestSchemaGolden`, `TestDesktopTestSchema` fail until regenerated with `-update` (T1).
- `internal/devpack` (`TestSPARE09_*`, `TestSPARE12_*`, `TestWATCHMAN05_*`, the DEV inventory tests): not touched — `InstallWorkbench`/`registerWorkbenchMCP` are unchanged; T6 adds its own registration function next to them.
- `internal/tools` (`UndecidedReadTools` and the company-data guards over cmd's registries): not touched — the browser tools are not in that registry.
- `cmd` process-role table test: extended with the new role (T6), not weakened.
- FILES-01 (`TestFILES01_*`): a new one for `internal/agentbrowser` (T4); existing ones unchanged.
- Media knowledge ("links are never opened"): unchanged — the agent browser opens pages only by an agent's tool call inside an owner grant; ingestion never calls it.
