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
- **Lifetime.** The server takes the terminal session from `WATCHTOWER_TERMINAL_SESSION_ID` and the workbench from that session's row (`browserSession`). The id is trusted only when the server's working directory lies inside one of that workbench's live folders, or inside the place of one (`devpack.BrowserPlace`: a folder inside a linked worktree binds to the repository's main checkout, so any working directory in that repository matches: the main checkout, any of its linked worktrees, or a subdirectory of them), checked once at start. The home folder (`projects.folder_path`) stands in only when the workbench has no folder rows at all; rows that are all removed leave no session. Paths are compared exactly once symlinks are resolved: another letter case than the folder row is no session, even on a case-insensitive volume. A workspace switched after registration or a nested `claude` started in another workbench's checkout gets no session (two workspaces at one checkout: see v1 limits). No session, a session without a workbench, one whose workbench is gone or a working directory elsewhere leaves both 0, and the server still serves: every tool stays listed and refuses with "no terminal session for this folder…", `browser_close` included, before any requirement probe. It makes a held output dir `$TMPDIR/wt-browser-out-*` (`fsutil.HoldTempHome`), serves stdio, and on exit calls `Server.Close` (ends the grant, stops the browser, withdraws an open sign-in ask, clears result files) before it removes the dir and before the database closes. The SDK detaches a handler's context from `Run`'s and its `Close` waits for in-flight handlers, so each tool handler's context also ends with the serve context and when stdin stops for good. A reader under the SDK's own connection frames stdin itself and hands the SDK only valid JSON-RPC messages, one per line; EOF, a read error, bad JSON, a value that is no message, or a batch (refused for every protocol version) ends the calls and then the SDK's read loop. So a SIGTERM, the client closing stdin, or bad input during a blocked call still reaches `Server.Close`. The server ignores SIGPIPE, so a write to a stdout whose reader is gone returns an error instead of killing the process before that close. Its children (Node, Chrome, the requirements probe's login shell) inherit that ignored SIGPIPE.
- **Opt-in.** `watchtower browser enable --workbench N` registers the server in every live folder of the workbench (`claude mcp add --scope local watchtower-browser -- <bin> mcp --browser [--workspace W] [--config C]`, through `internal/devpack.RegisterBrowserMCP`). The entry names no workbench. `--workspace` is saved only when it differs from the config file's `active_workspace`, `--config` (absolute) whenever it is not the built-in `~/.config/watchtower/config.yaml`, a `WATCHTOWER_CONFIG_PATH` override included, so the server opens the database the CLI opened. A linked worktree registers in its main checkout (`devpack.BrowserPlace`; with a relative `CLAUDE_CONFIG_DIR` the CLI keys each folder by itself, and so does the place); folders that share a place get one registration, and that one entry serves every workbench whose sessions run there. Enable is idempotent: a present entry is removed, then added, so the last enable at a place wins (binary, workspace, config). `disable` removes `watchtower-browser` at the workbench's places and prints where; at a shared main checkout that turns the browser off for every workbench there. `status` reports per place: registered or not, plus the missing requirements (Node.js 20+, npx, Google Chrome). The uninstall path (`removeWorkbenchInstall`: folder remove, merge, stale reinstall) removes the entry at the folder's place only when no other live folder row of any workbench maps to the same place (one query over live `workbench_folders`, the same place resolver); a workbench delete runs that per folder while its rows are still live, then once more over all its folders with its own rows left out (`removeDeletedWorkbenchBrowser`). A folder gone from disk is skipped: a linked worktree's place cannot be read without it, and a leftover entry only refuses its tools. On a merge the folder rows move to the surviving workbench before the reinstall, so the entry stays and serves its sessions. Nothing is registered by default, and `InstallWorkbench` never registers it. `enable` is refused under an agent (AGENT-07 markers): the owner turns the browser on.
- **Audit.** `watchtower browser log --session N` prints the session's `browser_audit` rows: time, tool, host, bytes out, ok. No ids, no URLs, no page text.

## Tools

`browser_open(domains, reason)`, `browser_navigate`, `browser_read`, `browser_table`, `browser_find`, `browser_snapshot`, `browser_changes`, `browser_click`, `browser_type`, `browser_fill_form`, `browser_select`, `browser_press`, `browser_wait_for`, `browser_network` (xhr/fetch by default; `static` asks the child for the rest too, but images, fonts, CSS and analytics are always left out), `browser_dialog`, `browser_eval`, `browser_screenshot`, `browser_login(domain)`, `browser_close(save_logins)`. The serialized list stays under the 3k-token budget (`internal/agentbrowser` tools test). Large results go to a file in the output dir; the tool returns its path, size and the first 2 000 chars. Every text result is wrapped in a page-content marker (prompt injection, epic #551).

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

Claude Code only (Codex MCP config is a follow-up); no MDM key to forbid it; no Desktop screen for saved logins; no Safari import; not on the phone. A linked worktree's registration lives in its main checkout, shared by every worktree of that repository: `disable` from one workbench turns the browser off for that checkout. Two workspaces at one place: the last enable wins, and an uninstall in one workspace (folder remove, workbench delete) may remove the entry the other workspace uses, which counts only its own folder rows; re-run `browser enable` there. The session binding is by place: a workbench folder inside a linked worktree binds to the main checkout, so the session id is trusted from any working directory in that repository (the main checkout, every linked worktree, their subdirectories). The session id is not tied to a database: the terminal launch puts no workspace marker in the environment (Go `sessionstart`, Swift `TerminalLaunch`), so two workspaces sharing one checkout, each with a terminal session of the same numeric id whose workbench has a folder there, would trust each other's id. A folder removed after it is gone from disk leaves its entry. Sessions already running need a restart to see the tools. Imported cookies may be rejected by device-bound sessions or anti-bot checks; `browser_login` is the way out.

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
