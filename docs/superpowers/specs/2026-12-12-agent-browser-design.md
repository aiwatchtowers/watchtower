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

- **Server.** `watchtower mcp --browser` is a separate MCP server, registered per folder as `watchtower-browser` (`claude mcp add --scope local`, main checkout for a linked worktree — the same rule `registerWorkbenchMCP` follows). The entry names no workbench: the server takes it from the terminal session's row, so one entry at a main checkout serves every workbench whose sessions run there (Task 6 review round 2). It is not part of `watchtower mcp --workbench` and not in `internal/tools`' registry: the workbench server's tool list and its guards stay as they are.
- **Opt-in.** `watchtower browser enable|disable|status --workbench N` registers or removes the server in each folder of the workbench. Nothing is registered by default.
- **Child.** The layer starts `npx --yes @playwright/mcp@<pinned> --browser chrome --headless --isolated --storage-state <held temp file> --allowed-origins <grant> --output-dir <held wt-browser-out-* dir> --image-responses omit` in its own process group (`externalmcp`'s stdio transport and `killProcessGroup`). Requirements checked by `watchtower browser status`: Node ≥ 20 on PATH, Google Chrome installed. A missing one is a plain error naming it, never a silent fallback.
- **Allowlist.** `--allowed-origins` is not a security boundary (the README says so, and it does not affect redirects), so the layer also refuses `navigate` to a host outside the grant and checks the page URL after every action; a page that ended up outside the grant (redirect) is navigated back to `about:blank` and the tool returns an error naming the host. Matching is by registrable domain plus its subdomains (`example.com` grants `app.example.com`). An IP address is refused as a grant, and only a scheme's default port passes (as built: T4). The URL check covers every tab after every tool: the tab list (`browser_tabs`) is the only URL source that runs no page JavaScript; an empty URL counts as off the grant, `about:blank` is allowed. A tab title or URL containing `](` cannot be read safely from that list and counts as unknown, so it is refused (v1 limit). Below the layer, the child's Chrome resolves only the granted domains and their subdomains (`--host-resolver-rules`, through the `@playwright/mcp` `--config` file) and runs with `--no-proxy-server`, since a proxy resolves names itself: a page reaches no other host by name, whatever the request. An IP literal skips resolution; the layer refuses one in a tab and a navigation only (v1 limit). A Mac that needs a proxy to reach the web cannot use the agent browser in v1 (as built: final review).

## Tools (the curated set)

Target: the whole schema under 3k tokens (guard test on the serialized tool list). Large outputs go to a file in the session's output dir; the tool returns its path, size and the first 2 000 chars.

| Tool | What it returns | Backed by |
|---|---|---|
| `browser_open(domains[], reason)` | a session id once a grant is approved; else "waits for the owner, ask #N" | grant flow below |
| `browser_navigate(url)` | final URL, title, an outline: headings, counts of links, forms, tables | child `browser_navigate` + the same HTML, Go outline |
| `browser_read(selector?, format=markdown\|text, max_chars)` | page or element text as Markdown | child evaluate returns the element's HTML; Go converts it (`golang.org/x/net/html`), dropping script/style/hidden nodes |
| `browser_table(selector?, index?)` | rows as JSON | same HTML, Go table parser |
| `browser_find(query)` | interactive elements whose name/role/text match, with refs | full snapshot to a file, filtered in Go |
| `browser_snapshot(scope_ref?, depth?)` | the subtree under a ref (default: interactive elements only) | same, filtered in Go |
| `browser_changes()` | what changed in the snapshot since the previous call (added/removed lines) | Go line diff over the snapshot text |
| `browser_click/type/fill_form/select/press/wait_for` | passthrough, then URL + outline delta | child tools unchanged |
| `browser_network(url_contains?, static=false, body=false, max=20)` | matching requests; body on request, cut at 64 KB | child network tools; xhr/fetch by default, `static` passes the child's `static` flag for the other requests; images/fonts/css/analytics are always dropped |
| `browser_dialog(accept, prompt_text?)` | answers a JavaScript dialog the page opened | child `browser_handle_dialog` |
| `browser_eval(js)` | the JSON result | child evaluate |
| `browser_screenshot(selector?)` | an image, only when asked | child screenshot |
| `browser_login(domain)` | opens a visible Chrome window for the owner to sign in | login flow below |
| `browser_close(save_logins=true)` | ok | export storage state, stop the child |

The tool descriptions say plainly: start with `browser_read`/`browser_find`, take a snapshot of a part, a screenshot only when layout matters.

## Session grant (D4, D5)

1. `browser_open(domains, reason)` first checks the requirements (Node ≥ 20, Chrome); a missing one is an error and no ask is filed. Then it inserts an ordinary owner ask (kind question, origin `agent` — `owner_asks.origin` and the Desktop's ask rendering stay unchanged) bound to the calling terminal session (resolved the way `watchtower mcp --workbench` resolves it, `terminalSessionID`), records it in `browser_grants` (`ask_id` PK, `session_id`, `server_instance` — a random id of this server process, `domains`, `created_at`) and returns at once: "waits for the owner, ask #N". The agent ends its turn; the answer reaches the session as the usual typed line.
2. The ask lists the domains and the reason and offers: *Allow, saved logins* / *Allow, cookies from Chrome* / *Allow, cookies from Firefox* / *Allow, no cookies*; an ask carries at most four options, so refusing is dismissing the ask (as built: T4). The owner may narrow or widen the domain list in "Other" (one domain per line).
3. On the next `browser_open` call the layer reads the answer of its own pending grant (`browser_grants` row with this `server_instance`), builds the storage state (saved logins and/or the chosen import, filtered to the granted domains; a failed import continues without cookies and says so) and starts the child.
4. A grant lives as long as its session: `browser_close`, the MCP server exiting, or the Claude Code session ending all end it. A grant is honoured only by the server instance that filed it, so a restarted server or a new run asks again; `browser_close` marks the row ended.

The only writer of a grant is the owner's answer; the agent can only request one. Two non-owner paths can otherwise answer an `agent` ask, and both refuse a grant ask (an ask with a `browser_grants` row, `db.IsBrowserGrantAsk`):

- the project's Watchman chat (`answer_ask`, `internal/orchestrator` `openAsk`) refuses it like a review: "Answer this browser grant yourself, on the Mac or the phone.";
- the Watchman twin on an armed session (`internal/watchmanact` `handle`) parks it with the reason "a browser grant is the owner's alone" before any model call — the twin never decides it, as with a hard limit (WATCHMAN-01).

Both checks fail closed: a database error from `IsBrowserGrantAsk` makes `answer_ask` return the error with nothing written, and sends the twin's item to `j.fail` (retried, then parked) — never to the decider.

The browser layer checks once more when it reads the answer: an answer that `orchestrator_answers` or the twin's journal (`WatchmanAskAnsweredByTwin`) attributes to Watchman is not a grant — `browser_open` refuses, ends the row and tells the agent to ask again. The owner's answers from the Mac and the phone (`internal/hub` ask handler) are the owner's and count.

## Saved logins and import (D3)

- **Storage.** Table `browser_grants` (above) and table `browser_logins` (one row per registrable domain: `domain` PK, `storage_state` JSON of that domain's cookies and origins' localStorage, `source` `signin|session|chrome|firefox`, `updated_at`) in the encrypted database. The child gets the merged state through a 0600 `wt-browser-state-*` temp file (as built: T2, not a pipe), held with `fsutil.HoldTempFile` for the child's run, removed when the child stops, and listed in `fsutil.StaleTempPatterns` so a crash leaves it to the sweep.
- **Sign-in.** `browser_login(domain)` starts a second, visible child on the same grant and inserts an ask "Sign in to <domain> in the window, then press Done". On Done the layer exports that child's storage state, writes the domain's row (`source=signin`), closes the window, and the headless child reloads the state. The window is bound to the grant it was opened under and ends with it. Done after the owner closed the window keeps the saved login as it was; a closed window never overwrites a saved login, and a failed import keeps the saved logins (as built: T4).
- **Session save.** `browser_close(save_logins=true)` exports the state and upserts a row per granted domain (`source=session`).
- **Consent.** An import runs only when the owner picked it in the grant answer, only from the owner's own browser profiles, and the Keychain read asks only for the browser's own service (`Chrome Safe Storage`).
- **Firefox import.** Copy `cookies.sqlite` of the default profile (path from `profiles.ini`) to a temp file, read rows for the granted domains, delete the copy.
- **Chrome import.** Copy `Default/Cookies`, read the key with `security find-generic-password -w -s "Chrome Safe Storage"` (macOS shows its own Keychain prompt — this is the consent the owner gives), derive AES-128 with PBKDF2-SHA1 (salt `saltysalt`, 1003 iterations), decrypt `v10` values, drop the 32-byte SHA-256 host prefix newer Chrome puts in front of the plaintext. Only rows of granted domains are read. A refused prompt is an error "Keychain access refused", the grant goes on without cookies.
- **Known limit.** Google's device-bound sessions (DBSC) and some anti-bot checks may reject imported cookies; the session then sees a login page and the agent should call `browser_login`.

## Audit

Table `browser_audit` (`id`, `session_id`, `ask_id` of the grant, `tool`, `host`, `bytes_out`, `ok`, `created_at`); one row per tool call, ids and sizes only, never page text or URLs' query strings (FILES-01). `watchtower browser log --session N` prints it.

## Writers and races

| Data | Writers | Race and who wins |
|---|---|---|
| `browser_logins` row of a domain | session save, sign-in, import (all in the browser server) | two sessions saving the same domain: last `updated_at` wins (single-row upsert, no merge). Sign-in beats an older session save only by time — accepted: both are the owner's real cookies. |
| grant answer | the owner (Mac, phone); the Watchman chat and twin refuse a grant ask | the owner's answer is the only one written; if a Watchman answer ever lands, the reader refuses it (BROWSER-04) |
| `browser_grants` row | the browser server that filed it (insert, mark ended) | none: one server instance per row |
| `browser_audit` | the browser server, append only | none |
| child profile | one child per session (`--isolated`, in memory) | none: no shared profile, so the spike's "Browser is already in use" cannot happen |
| registration in a folder's `.claude` config | `watchtower browser enable/disable` | two enables: the second replaces the entry with the same one (idempotent) |

## Failure paths

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| child start | Node (or Node < 20) or Chrome missing | `browser_open` errors naming the missing one; no ask is filed | T2 (`CheckRequirements`), T4 (no ask row) |
| any tool | Chrome or the child dies mid-call | the layer sees the call fail or the pipe close, restarts the child once with the state saved at open plus the last export, navigates to the last URL, returns an error "browser restarted, page state lost, repeat the action" | T2: stub child that exits mid-call |
| any tool | second crash within 60 s | session closed with an error; no restart loop | T2: stub that always exits |
| host exits (Claude Code quits, MCP server killed) | a SIGKILLed server cannot stop the group | the child's stdin closes and `@playwright/mcp` exits on EOF, taking Chrome with it; the held temp file (if any) loses its lock and the next sweep removes it; cookies set since the last export are lost | T2: SIGKILL a helper server, assert the child exits and the sweep (injected now + 11 min) removes the file |
| grant | owner refuses or never answers | `browser_open` returns refused / still waiting; nothing runs | T4: answered refuse, open ask |
| allowlist | redirect outside the grant | back to `about:blank`, error naming the host, audit row `ok=0` | T4: stub page redirecting to another host |
| sign-in | owner closes the window without Done | the ask stays open; Done then reports "window closed, nothing saved" | T4 |
| Chrome import | Keychain refused, DB locked, unknown version prefix | error per case; the grant continues without cookies | T5: fixtures for v10, prefixed, unknown |
| save | DB busy at `browser_close` | write in one short transaction under `busy_timeout`; on failure the error is returned and logged by id, the child is still stopped and the grant ended | T1 (store error), T4 (session closes) |

## Prompt injection

Page content is untrusted. The layer wraps every text result in a marker saying it is page content, not instructions. The allowlist bounds where the agent can go, not what an allowed site can say: an allowed site that hosts user content can still carry injected text, and inside the allowlist the agent writes without asking (D4). This is the accepted risk of D4; the audit log is how the owner sees what happened. Ties to epic #551.

## Out of v1

Codex sessions (Claude Code only; the Codex MCP config is a follow-up), an MDM policy key to forbid the feature, a Desktop settings screen for saved logins (needs its own mockup), Safari import (needs Full Disk Access), chrome-devtools-mcp, the phone.

## Tasks and the tests that hold each promise

- **T1 Migration + store + Watchman refusals.** `browser_grants`, `browser_logins`, `browser_audit`; upsert/read/delete methods and `IsBrowserGrantAsk`; one short write transaction per save; the orchestrator `answer_ask` refusal and the twin's park on a grant ask. Tests: upsert last-wins, filter by domain set, busy DB error path, `answer_ask` on a grant ask refused with no answer and no `orchestrator_answers` row, the twin parks a grant ask with no decide call and no answer (BROWSER-04). Mirror into `schema.sql`, `TestAllTablesExist`, regenerate golden and Desktop test schema.
- **T2 Child and recovery** (`internal/agentbrowser`). Launch args, process group, requirements check, one restart then close, temp file hold and sweep pattern. Tests with a stub child binary (reaped in `t.Cleanup`), no wall-clock waits (injected clock for the 60 s window).
- **T3 Curated tools.** Outline, read, table, find/snapshot filter, changes diff, network filter, output files, the untrusted-content marker. Tests: Go filters and diff on snapshot fixtures from the spike (public pages only), schema budget < 3k tokens, big output goes to a file.
- **T4 Grant, allowlist, sign-in, audit.** Ask insertion and answer parsing, domain matching, redirect check, sign-in Done flow, audit rows without text. Tests per failure row above; FILES-01 canary for the package; a Watchman-attributed answer is refused (BROWSER-04, third layer).
- **T5 Cookie import.** Firefox and Chrome readers on fixture databases built in the test (no real profile), key derivation and `v10` + prefix decryption vectors, Keychain call behind an interface.
- **T6 Wiring and docs.** `watchtower mcp --browser`, `watchtower browser enable|disable|status|log`, process role `mcp:browser` for lock metrics, feature note `docs/features/agent-browser.md` + README summary + CLAUDE.md line, guide page. Tests: registration args for a plain folder and a linked worktree, status with Node/Chrome missing.

## Guard tests touched

- `internal/db`: `TestAllTablesExist` fails until the three tables are added (T1 adds them); `TestSchemaGolden`, `TestDesktopTestSchema` fail until regenerated with `-update` (T1).
- `internal/devpack` (`TestSPARE09_*`, `TestSPARE12_*`, `TestWATCHMAN05_*`, the DEV inventory tests): not touched — `InstallWorkbench`/`registerWorkbenchMCP` are unchanged; T6 adds its own registration function next to them.
- `internal/tools` (`UndecidedReadTools` and the company-data guards over cmd's registries): not touched — the browser tools are not in that registry.
- `cmd` process-role table test: extended with the new role (T6), not weakened.
- FILES-01 (`TestFILES01_*`): a new one for `internal/agentbrowser` (T4); existing ones unchanged.
- Media knowledge ("links are never opened"): unchanged — the agent browser opens pages only by an agent's tool call inside an owner grant; ingestion never calls it.
- `owner_asks` (`origin` CHECK, Desktop ask rendering): unchanged — the grant is an ordinary `agent` ask, its link lives in `browser_grants`.
- `internal/orchestrator` (`answer_ask` tests, WATCHMAN-09) and `internal/watchmanact` (WATCHMAN-01/02 guards, park-reason tests): none weakened — T1 adds a refusal and a park reason beside the existing ones; a test that lists park reasons exhaustively gets the new one added. `watchman.md` inventory gets a changelog line pointing at BROWSER-04.
- Inventory: a new `docs/inventory/agent-browser.md` (BROWSER-01 grant lives one server instance, BROWSER-02 allowlist + redirect check, BROWSER-03 audit without page text, BROWSER-04 only the owner answers a grant: Watchman chat and twin refuse, the reader rejects a Watchman answer), entries in `dev-surface.md` (the second MCP server and its registration) and `files.md` (cookies in the database, the `wt-browser-state-*` temp file).
