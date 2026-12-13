# Behavior Inventory — Agent browser

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/agentbrowser/`, `internal/db/browser.go`,
> the `browser_*` tables' migration, `cmd/browser.go`, `cmd/mcp_browser.go`,
> `internal/devpack/browser.go`, or the grant-ask refusals in `internal/orchestrator`
> and `internal/watchmanact`, read this file first. Any proposed change that would
> break a guard test or remove a contract must be raised as a question before touching code.

**Module:** `internal/agentbrowser/` + `internal/db/browser.go` + `internal/db/migrations/00230_agent_browser.sql` + `cmd/browser.go` + `cmd/mcp_browser.go` + `internal/devpack/browser.go` + the grant refusals in `internal/orchestrator/` (`answer_ask`) and `internal/watchmanact/` (`handle`)
**Last full audit:** 2026-12-13

Feature note: [docs/features/agent-browser.md](../features/agent-browser.md). Spec: `docs/superpowers/specs/2026-12-12-agent-browser-design.md`.

## BROWSER-01 — A grant lives only as long as the server instance that filed it

**Status:** Enforced

**Observable:** `browser_open` honours only the `browser_grants` row whose `server_instance` is this server process's random id. `browser_close`, the MCP server exiting (`Server.Close`) or the session ending marks the row ended and stops the browser. A restarted server or a new run files a new ask; an old answer never starts a browser.

**Why locked:** The owner grants access for one run (D5). A grant that outlives its server would let a later, unrelated run use it.

**Test guards:**
- `internal/agentbrowser/session_test.go::TestBROWSER01_GrantEndsWithTheBrowser`
- `internal/db/browser_test.go::TestBrowserGrants_PendingIsThisInstancesOpenRow`

**Locked since:** 2026-12-13

## BROWSER-02 — The browser stays inside the granted domains

**Status:** Enforced

**Observable:** A grant covers a registrable domain and its subdomains; an IP address is refused, only default ports pass. `browser_navigate` to a host outside the grant is refused before the child sees it. After every tool the URL of every tab is checked through the tab list (no page JavaScript); a tab off the grant, with an empty URL, or with a title or URL that cannot be read safely goes to `about:blank`, and the tool returns an error naming the host with an audit row `ok=0`.

**Why locked:** `--allowed-origins` of `@playwright/mcp` is not a security boundary and ignores redirects; this check is the boundary (D4).

**Test guards:**
- `internal/agentbrowser/session_test.go::TestBROWSER02_DomainAllowed`
- `internal/agentbrowser/session_test.go::TestBROWSER02_NavigateOutsideIsRefused`
- `internal/agentbrowser/session_test.go::TestBROWSER02_RedirectOutsideIsBlanked`

**Locked since:** 2026-12-13

## BROWSER-03 — One audit row per call, ids and sizes only

**Status:** Enforced

**Observable:** Every browser tool call writes one `browser_audit` row (one exception: a call whose arguments are not a JSON object is refused before dispatch and writes no row) (`session_id`, the grant's `ask_id`, `tool`, `host`, `bytes_out`, `ok`, `created_at`). No page text, no URL path or query string, no cookie lands in the row or in the server's logs. `watchtower browser log --session N` prints time, tool, host, bytes and ok, nothing else.

**Why locked:** The audit log is how the owner sees what an agent did inside the allowlist (the accepted risk of D4); the database and logs can travel in support bundles (FILES-01).

**Test guards:**
- `internal/agentbrowser/session_test.go::TestBROWSER03_OneAuditRowPerCallNoContent`
- `internal/agentbrowser/session_test.go::TestFILES01_AgentBrowser`
- `cmd/browser_test.go::TestBrowserLogPrintsAuditRowsOnly`
- `cmd/mcp_browser_test.go::TestBrowserMCPServeNonObjectArgumentsAreAnError` (the exception)

**Locked since:** 2026-12-13

## BROWSER-04 — Only the owner answers a grant

**Status:** Enforced

**Observable:** A grant ask (an ask with a `browser_grants` row, `db.IsBrowserGrantAsk`) is never answered by Watchman. The project's Watchman chat (`answer_ask`) refuses it with nothing written; the twin on an armed session parks it before any model call ("a browser grant is the owner's alone"). Both fail closed on a database error. The browser layer checks once more: an answer `orchestrator_answers` or the twin's journal attributes to Watchman is refused, the row ended, and the agent told to ask again.

**Why locked:** Access to the owner's sites and cookies is the owner's decision alone (D4, D5); the grant's only writer is the owner's answer.

**Test guards:**
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_WatchmanChatRefusesGrant`
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_TwinParksGrant`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_OwnerAnswersBeforeGrantPark`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_HandoverBesideTwinAnswerParks`
- `internal/agentbrowser/session_test.go::TestBROWSER04_ReaderRejectsWatchmanAnswer`

**Locked since:** 2026-12-13

## Changelog

- 2026-12-13: file created with 4 contracts (BROWSER-01..04), introduced by the agent browser (spec `docs/superpowers/specs/2026-12-12-agent-browser-design.md`, board #2816).
