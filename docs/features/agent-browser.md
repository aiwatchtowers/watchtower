# Agent browser

A workbench Claude Code session can work in a real, isolated Chrome on the owner's behalf, with exactly the access the owner granted for that run, and pay as few tokens per step as possible. Board #2816; the design and its decisions are in [docs/superpowers/specs/2026-12-12-agent-browser-design.md](../superpowers/specs/2026-12-12-agent-browser-design.md), the plan in [docs/superpowers/plans/2026-12-12-agent-browser.md](../superpowers/plans/2026-12-12-agent-browser.md). Contracts: [docs/inventory/agent-browser.md](../inventory/agent-browser.md) (BROWSER-01..04).

## Shape

```
Claude Code session ──stdio──▶ watchtower mcp --browser   (cmd/mcp_browser.go)
                                 └ internal/agentbrowser.Server: grant, allowlist, curated tools,
                                   audit rows, output files, crash restart
                                 └──stdio──▶ npx @playwright/mcp@0.0.87 (pinned, own process group)
                                                └──CDP──▶ Google Chrome --headless --isolated
```

- **Server.** `watchtower mcp --browser` is its own MCP server, named `watchtower-browser`. It is not part of `watchtower mcp --workbench` and not in `internal/tools`' registry, so the workbench server's tool list and its guards are untouched. It accepts no `mcp` flag but the global `--db-path` (the root's `--workspace` and `--config` pass); any other, `--workbench` included, is refused before the database opens. Process role `mcp:browser` (`cmd/process_role.go`), surface `workbench` for lock metrics.
- **Lifetime.** The server takes the terminal session from `WATCHTOWER_TERMINAL_SESSION_ID` and the workbench from that session's row (`browserSession`). The id is trusted only when the server's working directory lies inside one of that workbench's live folders, or inside the place of one (`devpack.BrowserPlace`: a folder inside a linked worktree binds to the repository's main checkout, so any working directory in that repository matches: the main checkout, any of its linked worktrees, or a subdirectory of them), checked once at start. The home folder (`projects.folder_path`) stands in only when the workbench has no folder rows at all; rows that are all removed leave no session. Paths are compared exactly once symlinks are resolved: another letter case than the folder row is no session, even on a case-insensitive volume. A workspace switched after registration or a nested `claude` started in another workbench's checkout gets no session (two workspaces at one checkout: see v1 limits). No session, a session without a workbench, one whose workbench is gone or a working directory elsewhere leaves both 0, and the server still serves: every tool stays listed and refuses with "no terminal session for this folder…", `browser_close` included, before any requirement probe. It makes a held output dir `$TMPDIR/wt-browser-out-*` (`fsutil.HoldTempHome`), serves stdio, and on exit calls `Server.Close` (ends the grant, stops the browser, withdraws an open sign-in ask and a grant ask the owner has not answered in the same transaction that ends the grant, keeps an answered one, clears result files) before it removes the dir and before the database closes. The SDK detaches a handler's context from `Run`'s and its `Close` waits for in-flight handlers, so each tool handler's context also ends with the serve context and when stdin stops for good. A reader under the SDK's own connection frames stdin itself and hands the SDK only valid JSON-RPC messages, one per line; EOF, a read error, bad JSON, a value that is no message, or a batch (refused for every protocol version) ends the calls and then the SDK's read loop. So a SIGTERM, the client closing stdin, or bad input during a blocked call still reaches `Server.Close`. The server ignores SIGPIPE, so a write to a stdout whose reader is gone returns an error instead of killing the process before that close. Its children (Node, Chrome, the requirements probe's login shell) inherit that ignored SIGPIPE.
- **Opt-in.** `watchtower browser enable --workbench N` registers the server in every live folder of the workbench (`claude mcp add --scope local watchtower-browser -- <bin> mcp --browser [--workspace W] [--config C]`, through `internal/devpack.RegisterBrowserMCP`). The entry names no workbench. `--workspace` is saved only when it differs from the config file's `active_workspace`, `--config` (absolute) whenever it is not the built-in `~/.config/watchtower/config.yaml`, a `WATCHTOWER_CONFIG_PATH` override included, so the server opens the database the CLI opened. A linked worktree registers in its main checkout (`devpack.BrowserPlace`; with a relative `CLAUDE_CONFIG_DIR` the CLI keys each folder by itself, and so does the place); folders that share a place get one registration, and that one entry serves every workbench whose sessions run there. Enable is idempotent: a present entry is removed, then added, so the last enable at a place wins (binary, workspace, config). `disable` removes `watchtower-browser` at the workbench's places and prints where; at a shared main checkout that turns the browser off for every workbench there. `status` reports per place: registered or not, plus the missing requirements (Node.js 20+, npx, Google Chrome). The uninstall path (`removeWorkbenchInstall`: folder remove, merge, stale reinstall) removes the entry at the folder's place only when no other live folder row of any workbench maps to the same place (one query over live `workbench_folders`, the same place resolver); a workbench delete runs that per folder while its rows are still live, then once more over all its folders with its own rows left out (`removeDeletedWorkbenchBrowser`). A folder gone from disk is skipped: a linked worktree's place cannot be read without it, and a leftover entry only refuses its tools. On a merge the folder rows move to the surviving workbench before the reinstall, so the entry stays and serves its sessions. Nothing is registered by default, and `InstallWorkbench` never registers it. `enable` is refused under an agent (AGENT-07 markers): the owner turns the browser on.
- **Audit.** `watchtower browser log --session N` prints the session's `browser_audit` rows: time, tool, host, bytes out, ok. No ids, no URLs, no page text.

## Tools

`browser_open(domains, reason)`, `browser_navigate`, `browser_read`, `browser_table`, `browser_find`, `browser_snapshot`, `browser_changes`, `browser_click`, `browser_type`, `browser_fill_form`, `browser_select`, `browser_press`, `browser_wait_for`, `browser_network` (xhr/fetch plus failed requests by default; `static` asks the child for the rest too, but images, fonts, CSS, scripts and analytics are always left out; requests the grant blocked are only counted unless `static`), `browser_dialog`, `browser_eval`, `browser_screenshot`, `browser_login(domain)`, `browser_close(save_logins)`. The serialized list stays under the 3k-token budget (`internal/agentbrowser` tools test). Large results go to a file in the grant's own directory of the output dir (`grant-<ask id>`, removed with everything the child wrote there, downloads included, when the grant ends); the tool returns its path, size and the first 2 000 chars. Every text result is wrapped in a page-content marker (prompt injection, epic #551).

## Grant

`browser_open` checks the requirements first (a missing one is an error, no ask), then files an ordinary owner ask (kind question, origin `agent`) with its `browser_grants` row (migration 00230) in one transaction and returns "waits for the owner, ask #N". Options: *Allow, saved logins* / *Allow, cookies from Chrome* / *Allow, cookies from Firefox* / *Allow, no cookies*; refusing is dismissing the ask (asks carry at most four options); a domain list in Other replaces the requested one. The next `browser_open` reads the answer. A grant is honoured only by the server instance that filed it (BROWSER-01); only the owner's answer counts (BROWSER-04: the Watchman chat refuses, the twin parks, the reader rejects a Watchman-attributed answer). The sign-in window's ask is owner-only the same way: it is filed with a `browser_sign_ins` row (migration 00231), and `db.IsBrowserGrantAsk` matches either row.

## Allowlist

Registrable domain plus subdomains; IP addresses refused; default ports only. A shared-hosting suffix of the public suffix list's private section (`github.io`) is refused as a grant ("<host> is a shared-hosting suffix: grant the site's own subdomain"); grant `acme.github.io` instead. `--allowed-origins` is not a boundary, so the layer refuses a navigate outside the grant and checks every tab's URL after every tool. The tab list (`browser_tabs`) is the only URL source that runs no page JavaScript; an empty URL is off the grant, `about:blank` is allowed, and a tab whose title or URL holds `](` cannot be read safely and is refused (v1 limit). A tab list that cannot be shown complete (a line that is no tab, tabs out of order, a tab line or a `](` outside the list, an Open tabs section that disagrees: a page title with a line break) is unknown; in the Modal state and Page sections, which carry a dialog message and the page title, only a `](` line ending in `)` (the shape of a split tab line's tail) counts, so an open dialog leaves the list readable for `browser_dialog`: the current tab goes to `about:blank`, and a list still unreadable after that stops the browser. An off-grant tab goes to `about:blank` and the tool returns an error naming the host (BROWSER-02). Below the layer, each child's Chrome starts with `--host-resolver-rules` that resolve only the granted domains and their subdomains (`MAP * ~NOTFOUND, EXCLUDE <d>, EXCLUDE *.<d>`) and `--no-proxy-server` (a proxy resolves names itself, past the rules), passed through an `@playwright/mcp` `--config` file (a held 0600 `wt-browser-config-*` temp file, removed with the child): a page reaches no other host by name (a WebSocket, a beacon, a service worker). An IP literal skips name resolution; the layer refuses one only in a tab and a navigation. The grant's domains are fixed for its children (the headless browser, the sign-in window, the reload after Done); a second `browser_open` is refused while one runs. A crash recovery returns only to the last page the grant check passed (the layer hands it to the session), never to a URL a result named.

## Logins and cookies

`browser_logins` holds one row per registrable domain (storage state JSON) in the encrypted database. `browser_close(save_logins)` saves only a domain whose saved login the grant loaded (or a sign-in saved) and whose cookies the browser holds: a grant answered *Allow, no cookies* (or with Other alone) never overwrites a saved login, and a domain the browser holds nothing for keeps its row. The child gets the merged state through a 0600 `wt-browser-state-*` temp file, held while it runs, removed on stop, swept after a crash. Sign-in (`browser_login`) opens a visible window bound to its grant; Done saves the domain's row; a window the owner closed never overwrites a saved login, and Done after it keeps the saved one. Import from Chrome or Firefox runs only when the owner picked it, only from the owner's own profiles; the Keychain read asks only for `Chrome Safe Storage` (PLANUSAGE-01's one exemption). A failed import keeps the saved logins and goes on.

## The WebKit browser's request (`browser_request`, #3215)

The WebKit browser replaces the engine above; until that engine is removed both run side by side (`mcp --browser` is its own MCP server and has no tool of this name).

`browser_request(hosts, reason)` (`internal/tools/browser_request.go`, flow in `internal/agentbrowser/request.go`) files the owner's question and waits for the answer. It is a read tool: what it files is the question itself, so there is no proposal before it and no trust to grant. It is in the registry next to the workbench tools, always on the workbench surface, and on `main` and `target` only for a server started with `mcp --chat --chat-browser`, which `claudeSessionOptions` passes when the chat has its built-ins: a Codex chat has no shell for `watchtower browser`. The chat's mcp-config gives the watchtower server a 20 min tool timeout, longer than the card.

| Caller | Files | Waits | Nobody answered | Call stopped |
|---|---|---|---|---|
| workbench session | an owner ask | 2 min | "waits for the owner, ask #N"; the next call takes the ask over | the ask stays |
| Claude chat | a `browser_grant` card | 15 min (`chat.GateApprovalTimeout`) | the card is closed, "not answered within 15 minutes; ask again when needed" | the card is withdrawn |

- **Cards.** `browser_grant` and `browser_signin` (`watchtower browser login` in a chat) are `agent_actions` rows with args `{"hosts", "reason", "instance_key": "chat:N"}`. Only `internal/agentbrowser` files them (`Tool.OwnerCard`: no surface lists them, `Propose` refuses them, they can never be trusted). The owner answers with `watchtower actions approve <id> --patch '{"answer": <the asks.Answer JSON>}'`; an approve without an answer is refused and the row stays pending; Reject is the refusal. The same BROWSER-04 check runs on the reader's side: an answer not marked as the owner's is refused.
- **One open question per instance.** The ask or card and its `browser_grants` row are one transaction. A request that finds this instance's unanswered row waits on that one. A row whose answer is dead (declined, withdrawn, Watchman's) is ended first.
- **An older grant stays in force** until a newer one is answered. A refused newer one changes nothing; an allowed one replaces the older whole (highest id wins), so the agent lists every site it still needs. Go never ends a granted row: the Desktop ends the replaced one once the newer is installed.
- The workbench's switch is read at each call, so turning it on needs no new session.

| Race | Who wins |
|---|---|
| two requests of one instance | the first commit files; the other gets its row |
| the card's expiry or a stop, and the owner's answer | whoever settles the pending card first; an answer that was first counts |
| two readers of one answer | one writes the decision (`SetBrowserGrantDecision`) and installs; the other reads it |
| Watchtower closes or restarts during the wait | the call ends with the closed or restarted message; the Desktop's sweep ends the rows of the old instance |
| the chat's process is killed | the card and row stay; the next request takes them over |

## Writers and who wins

| Data | Writers | Race |
|---|---|---|
| `browser_logins` row | session save, sign-in, import (browser server) | last `updated_at` wins, single-row upsert |
| grant answer | the owner (Mac, phone) | Watchman paths refuse; a Watchman answer that lands anyway is rejected by the reader |
| `browser_grants` / `browser_sign_ins` row | the server instance that filed it | none |
| `browser_audit` | the browser server, append only | none |
| folder registration | `browser enable` / `disable`, the uninstall path | one entry per place; the last enable wins, any workbench's `disable` removes it |
| `wt-browser-out-*` dir | its server only | the sweep skips it while held |

## Failure modes of the wiring

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `mcp --browser` | `--workbench` or another `mcp` flag | refused in `mcpPreRun`, before the schema hook opens the DB | `cmd` `TestBrowserMCPFlags`, `TestBrowserMCPFlagsRefusedBeforeTheDatabase` |
| `mcp --browser` | the session's workbench is gone | serves; every tool refuses with the session text | `TestBrowserSessionDerivesTheWorkbench`, `TestBrowserMCPServeSessionOfAGoneWorkbenchRefuses` |
| `mcp --browser` | not inside a terminal session | serves; `browser_open` errors (no session to bind a grant to); stderr says why | `TestBrowserMCPServeWithoutASessionStillServes` |
| `mcp --browser` | SIGTERM / SIGINT | serve runs under `notifyShutdownContext`: the context ends, `Server.Close` runs, the dir goes | `TestBrowserMCPServeEndsOnShutdown` |
| `mcp --browser` | SIGTERM during a blocked call | the handler's context ends with the serve context, `Run` returns, `Server.Close` runs | `TestBrowserMCPServeShutdownWithABlockedCall` |
| `mcp --browser` | host closes stdio | `Server.Close`, dir removed, DB closed after | `TestBrowserMCPServeListsToolsAuditsAndCleansUp` |
| `mcp --browser` | server SIGKILLed | the child exits on stdin EOF; the unheld dir and state file are swept | `fsutil` `TestSweepStaleTemp_RemovesBrowserOutDirsUnlessHeld`, T2 child tests |
| a tool call | arguments not a JSON object | error result, nothing runs, no audit row | `TestBrowserMCPServeNonObjectArgumentsAreAnError` |
| `browser enable` | `claude` not on PATH | error naming the command to run by hand | `TestBrowserEnableClaudeMissingFails`, devpack `TestBrowserMCP_ClaudeMissingNamesTheManualCommand` |
| `browser enable` | one folder fails | others still registered, the error names the folder, exit non-zero, no "New agent sessions" or requirements lines | `TestBrowserEnablePartialFailure` |
| `browser enable` / `disable` | another workbench shares the place | enable re-registers the one entry; disable removes it for both | `TestBrowserSecondWorkbenchOnTheSameMainCheckout`, devpack `TestBrowserMCP_OneEntryPerPlaceForEveryWorkbench` |
| folder remove / workbench delete / merge | another live folder of any workbench maps to the place | left | `TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive`, `TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry`, `TestBrowserMergeKeepsTheEntry` |
| folder remove / workbench delete | the folder is gone from disk | skipped; a leftover entry only refuses its tools | — |
| `browser status` | Node, npx or Chrome missing | named, exit 0 | `TestBrowserStatusNamesMissingRequirements` |

The engine's own failure paths (child crash and restart, grant, redirect, sign-in, import, busy DB at save) are in the spec's "Failure paths" table, tested in T1–T5.

## v1 limits

Claude Code only (Codex MCP config is a follow-up); no MDM key to forbid it; no Desktop screen for saved logins; no Safari import; not on the phone. A linked worktree's registration lives in its main checkout, shared by every worktree of that repository: `disable` from one workbench turns the browser off for that checkout. Two workspaces at one place: the last enable wins, and an uninstall in one workspace (folder remove, workbench delete) may remove the entry the other workspace uses, which counts only its own folder rows; re-run `browser enable` there. The session binding is by place: a workbench folder inside a linked worktree binds to the main checkout, so the session id is trusted from any working directory in that repository (the main checkout, every linked worktree, their subdirectories). The session id is not tied to a database: the terminal launch puts no workspace marker in the environment (Go `sessionstart`, Swift `TerminalLaunch`), so two workspaces sharing one checkout, each with a terminal session of the same numeric id whose workbench has a folder there, would trust each other's id. A folder removed after it is gone from disk leaves its entry. Sessions already running need a restart to see the tools. Imported cookies may be rejected by device-bound sessions or anti-bot checks; `browser_login` is the way out. A site on a shared-hosting suffix (`github.io`, the public suffix list's private section) is granted by its own subdomain only. The host resolver rules cover names only: a request to an IP literal (a subresource or a WebSocket a page opens) skips them; the layer refuses an IP literal in a tab and a navigation only, and `--allowed-origins` routes the rest, which is not a boundary. Chrome runs with `--no-proxy-server`: a Mac that needs a proxy to reach the web cannot use the agent browser in v1. A Chrome `ProxySettings` policy set by device management overrides `--no-proxy-server`; on such a Mac the forced proxy resolves names past the rules (v1 limit).

## Smoke: tokens against the spike

Measured 2026-12-13 on the T6 build: a scratch database and workbench, the server driven as a stdio MCP client, a "no cookies" grant, headless Chrome. Tokens are the text the tool calls returned, summed per task, at chars/4 (the spike's rule); "file" is what the layer wrote to the output dir instead, read only if the agent opens it. Public pages: a Wikipedia article, a Wikipedia list with a large table, a public test web form, a public fake-REST site (a JSON request issued from the page), a public test login page.

| Task | Spike (Playwright MCP) | Agent browser |
|---|---|---|
| Tool schemas per session | ~5.5k | ~1.4k (19 tools, 5.7 KB) |
| Read an article | 52.5k (snapshot) | 0.7k: navigate outline 0.1k + `browser_read` 0.6k (2 000-char head; the article as Markdown, 40 KB ≈ 10k, in a file) |
| Table page | 149k (snapshot) / 51k (screenshot) | 0.7k: navigate 0.1k + `browser_table` 0.6k (head; the table as JSON, 20 KB ≈ 5k, in a file); `browser_snapshot` 0.6k (head; 82 KB ≈ 20k in a file) |
| Form | — | 0.3k: navigate, `browser_fill_form` (5 fields), submit click (diff), `browser_read` |
| Network JSON | — | 0.2k: navigate, `browser_eval` (page fetch), `browser_network` body filtered by URL (0.07k); the unfiltered request list 0.2k |
| Login | — | 0.3k on a public test login page (navigate, fill, submit click with the page diff); `browser_login` (owner sign-in window) not measured (needs owner sign-in) |

Resolver smoke, 2026-12-13, final review build, real Chrome 158 through `@playwright/mcp@0.0.87`, scratch database, "no cookies" grant on `example.org` (`example.com` resets on the test network): the `--config` route reaches Chrome, whose browser process carries `--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE example.org, EXCLUDE *.example.org` and `--no-proxy-server` (its network service gets the rules too); `browser_navigate` to `https://example.org/` reads the page.
- `browser_eval` `fetch('https://www.iana.org/')` fails (`TypeError: Failed to fetch`, `ERR_BLOCKED_BY_CLIENT`); the control `fetch('https://example.org/')` returns 200.
- A WebSocket to an off-grant echo server that the machine reaches outside the browser fails to open: the resolver rules stop what `--allowed-origins` does not route.
- `browser_network` lists the granted requests and one line "1 requests outside the grant blocked"; `static` lists the blocked request.
- After `browser_close` and `Server.Close`, no Chrome or Node process of the run is left.
