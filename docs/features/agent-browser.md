# Agent browser

A workbench Claude Code session can work in a real, isolated Chrome on the owner's behalf, with exactly the access the owner granted for that run, and pay as few tokens per step as possible. Board #2816; the design and its decisions are in [docs/superpowers/specs/2026-12-12-agent-browser-design.md](../superpowers/specs/2026-12-12-agent-browser-design.md), the plan in [docs/superpowers/plans/2026-12-12-agent-browser.md](../superpowers/plans/2026-12-12-agent-browser.md). Contracts: [docs/inventory/agent-browser.md](../inventory/agent-browser.md) (BROWSER-01..04).

## Shape

```
Claude Code session ──stdio──▶ watchtower mcp --browser --workbench N   (cmd/mcp_browser.go)
                                 └ internal/agentbrowser.Server: grant, allowlist, curated tools,
                                   audit rows, output files, crash restart
                                 └──stdio──▶ npx @playwright/mcp@0.0.87 (pinned, own process group)
                                                └──CDP──▶ Google Chrome --headless --isolated
```

- **Server.** `watchtower mcp --browser --workbench N` is its own MCP server, named `watchtower-browser`. It is not part of `watchtower mcp --workbench` and not in `internal/tools`' registry, so the workbench server's tool list and its guards are untouched. It accepts only `--workbench` (and the global `--db-path`); any other `mcp` flag is refused before the database opens. Process role `mcp:browser` (`cmd/process_role.go`), surface `workbench` for lock metrics.
- **Lifetime.** The server reads the calling terminal session (`terminalSessionID`, the same lookup `mcp --workbench` uses), makes a held output dir `$TMPDIR/wt-browser-out-*` (`fsutil.HoldTempHome`), serves stdio, and on exit calls `Server.Close` (ends the grant, stops the browser, withdraws an open sign-in ask, clears result files) before it removes the dir and before the database closes.
- **Opt-in.** `watchtower browser enable --workbench N` registers the server in every live folder of the workbench (`claude mcp add --scope local watchtower-browser -- <bin> mcp --browser --workbench N`, through `internal/devpack.RegisterBrowserMCP`). A linked worktree registers in its main checkout, the rule `registerWorkbenchMCP` follows; folders that share a main checkout get one registration. Enable is idempotent (remove-if-present, then add). `disable` removes only `watchtower-browser`. `status` names each folder's state and the missing requirements (Node.js 20+, npx, Google Chrome). Nothing is registered by default, and `InstallWorkbench` never registers it. `enable` is refused under an agent (AGENT-07 markers): the owner turns the browser on.
- **Audit.** `watchtower browser log --session N` prints the session's `browser_audit` rows: time, tool, host, bytes out, ok. No ids, no URLs, no page text.

## Tools

`browser_open(domains, reason)`, `browser_navigate`, `browser_read`, `browser_table`, `browser_find`, `browser_snapshot`, `browser_changes`, `browser_click`, `browser_type`, `browser_fill_form`, `browser_select`, `browser_press`, `browser_wait_for`, `browser_network` (`static` keeps images/fonts/css), `browser_dialog`, `browser_eval`, `browser_screenshot`, `browser_login(domain)`, `browser_close(save_logins)`. The serialized list stays under the 3k-token budget (`internal/agentbrowser` tools test). Large results go to a file in the output dir; the tool returns its path, size and the first 2 000 chars. Every text result is wrapped in a page-content marker (prompt injection, epic #551).

## Grant

`browser_open` checks the requirements first (a missing one is an error, no ask), then files an ordinary owner ask (kind question, origin `agent`) with its `browser_grants` row (migration 00230) in one transaction and returns "waits for the owner, ask #N". Options: *Allow, saved logins* / *Allow, cookies from Chrome* / *Allow, cookies from Firefox* / *Allow, no cookies*; refusing is dismissing the ask (asks carry at most four options); a domain list in Other replaces the requested one. The next `browser_open` reads the answer. A grant is honoured only by the server instance that filed it (BROWSER-01); only the owner's answer counts (BROWSER-04: the Watchman chat refuses, the twin parks, the reader rejects a Watchman-attributed answer).

## Allowlist

Registrable domain plus subdomains; IP addresses refused; default ports only. `--allowed-origins` is not a boundary, so the layer refuses a navigate outside the grant and checks every tab's URL after every tool. The tab list (`browser_tabs`) is the only URL source that runs no page JavaScript; an empty URL is off the grant, `about:blank` is allowed, and a tab whose title or URL holds `](` cannot be read safely and is refused (v1 limit). An off-grant tab goes to `about:blank` and the tool returns an error naming the host (BROWSER-02).

## Logins and cookies

`browser_logins` holds one row per registrable domain (storage state JSON) in the encrypted database. The child gets the merged state through a 0600 `wt-browser-state-*` temp file, held while it runs, removed on stop, swept after a crash. Sign-in (`browser_login`) opens a visible window bound to its grant; Done saves the domain's row; a window the owner closed never overwrites a saved login, and Done after it keeps the saved one. Import from Chrome or Firefox runs only when the owner picked it, only from the owner's own profiles; the Keychain read asks only for `Chrome Safe Storage` (PLANUSAGE-01's one exemption). A failed import keeps the saved logins and goes on.

## Writers and who wins

| Data | Writers | Race |
|---|---|---|
| `browser_logins` row | session save, sign-in, import (browser server) | last `updated_at` wins, single-row upsert |
| grant answer | the owner (Mac, phone) | Watchman paths refuse; a Watchman answer that lands anyway is rejected by the reader |
| `browser_grants` row | the server instance that filed it | none |
| `browser_audit` | the browser server, append only | none |
| folder registration | `browser enable` / `disable` | two enables leave one identical entry |
| `wt-browser-out-*` dir | its server only | the sweep skips it while held |

## Failure modes of the wiring

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `mcp --browser` | no `--workbench`, or another `mcp` flag | refused before the DB opens | `cmd` `TestBrowserMCPFlags` |
| `mcp --browser` | unknown workbench | error, no output dir made | `TestBrowserMCPServeRefusesAMissingWorkbench` |
| `mcp --browser` | not inside a terminal session | serves; `browser_open` errors (no session to bind a grant to) | `TestBrowserMCPServeWithoutASessionStillServes` |
| `mcp --browser` | host closes stdio | `Server.Close`, dir removed, DB closed after | `TestBrowserMCPServeListsToolsAuditsAndCleansUp` |
| `mcp --browser` | server SIGKILLed | the child exits on stdin EOF; the unheld dir and state file are swept | `fsutil` `TestSweepStaleTemp_RemovesBrowserOutDirsUnlessHeld`, T2 child tests |
| a tool call | arguments not a JSON object | error result, nothing runs, no audit row | `TestBrowserMCPServeNonObjectArgumentsAreAnError` |
| `browser enable` | `claude` not on PATH | error naming the command to run by hand | `TestBrowserEnableClaudeMissingFails`, devpack `TestBrowserMCP_ClaudeMissingNamesTheManualCommand` |
| `browser enable` | one folder fails | others still registered, the error names the folder, exit non-zero | joined errors in `runBrowserEnable` |
| `browser status` | Node, npx or Chrome missing | named, exit 0 | `TestBrowserStatusNamesMissingRequirements` |

The engine's own failure paths (child crash and restart, grant, redirect, sign-in, import, busy DB at save) are in the spec's "Failure paths" table, tested in T1–T5.

## v1 limits

Claude Code only (Codex MCP config is a follow-up); no MDM key to forbid it; no Desktop screen for saved logins; no Safari import; not on the phone. A linked worktree's registration lives in its main checkout, shared by every worktree of that repository. Sessions already running need a restart to see the tools. Imported cookies may be rejected by device-bound sessions or anti-bot checks; `browser_login` is the way out.

## Smoke: tokens against the spike

<!-- TODO(controller): fill from the manual smoke (plan Task 6 step 4). -->

| Task | Spike (Playwright MCP) | Agent browser |
|---|---|---|
| Tool schemas per session | ~5.5k | TODO |
| Read an article | 52.5k (snapshot) | TODO |
| Table page | 149k (snapshot) / 51k (screenshot) | TODO |
| Form | — | TODO |
| Network JSON | — | TODO |
| Login | — | TODO |
