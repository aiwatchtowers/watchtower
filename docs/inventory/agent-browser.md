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

**Module:** `internal/agentbrowser/` + `internal/db/browser.go` + `internal/db/migrations/00230_agent_browser.sql` + `internal/db/migrations/00231_browser_sign_ins.sql` + `cmd/browser.go` + `cmd/mcp_browser.go` + `internal/devpack/browser.go` + the grant refusals in `internal/orchestrator/` (`answer_ask`) and `internal/watchmanact/` (`handle`)
**Last full audit:** 2026-12-13

Feature note: [docs/features/agent-browser.md](../features/agent-browser.md). Spec: `docs/superpowers/specs/2026-12-12-agent-browser-design.md`.

## BROWSER-01 — A grant lives only as long as the server instance that filed it

**Status:** Enforced

**Observable:** `browser_open` honours only the `browser_grants` row whose `server_instance` is this server process's random id. `browser_close`, the MCP server exiting (`Server.Close`) or the session ending marks the row ended and stops the browser. `Server.Close` withdraws a grant ask the owner has not answered yet, in the transaction that ends its grant (a failure leaves both as they were), and leaves an answered one (status and answer) as it is. A restarted server or a new run files a new ask; an old answer never starts a browser.

**Why locked:** The owner grants access for one run (D5). A grant that outlives its server would let a later, unrelated run use it.

**Test guards:**
- `internal/agentbrowser/session_test.go::TestBROWSER01_GrantEndsWithTheBrowser`
- `internal/agentbrowser/client_test.go::TestBROWSER01_GrantNotHonouredForAnotherInstance`
- `internal/db/browser_test.go::TestBrowserGrants_PendingIsThisInstancesOpenRow`

**Locked since:** 2026-12-13

## BROWSER-02 — The browser stays inside the granted domains

**Status:** Enforced

**Observable:** A grant covers a registrable domain and its subdomains; an IP address is refused, only default ports pass. `browser_navigate` to a host outside the grant (an IP literal included) is refused before the child sees it. After every tool the URL of every tab is checked through the tab list (no page JavaScript); a tab off the grant, with an empty URL, or with a title or URL that cannot be read safely goes to `about:blank`, and the tool returns an error naming the host with an audit row `ok=0`. A tab list that cannot be shown complete (a line that is no tab, tabs out of order, a tab line outside the list, an Open tabs section that disagrees) is unknown: the current tab goes to `about:blank`, and a list still unreadable after that stops the browser. Every child of a grant (the headless browser, the sign-in window, the reload after Done) starts with Chrome's `--host-resolver-rules` resolving only the granted domains and their subdomains, and `--no-proxy-server`; a grant never widens while a child runs. An IP literal skips the rules and is refused in a tab and a navigation only. A Mac that needs a proxy to reach the web cannot use the agent browser in v1. A `](` in a dialog message or the page title leaves a complete list readable unless the line is shaped like a split tab line's tail. A crash recovery returns only to a page the grant check passed.

**Why locked:** `--allowed-origins` of `@playwright/mcp` is not a security boundary and ignores redirects; this check is the boundary (D4).

**Test guards:**
- `internal/agentbrowser/allowlist_test.go::TestBROWSER02_DomainAllowed`
- `internal/agentbrowser/session_test.go::TestBROWSER02_NavigateOutsideIsRefused`
- `internal/agentbrowser/session_test.go::TestBROWSER02_RedirectOutsideIsBlanked`
- `internal/agentbrowser/tools_test.go::TestGrantCheckBlanksEveryOffGrantTab`
- `internal/agentbrowser/tools_test.go::TestTabURLsListPopups`
- `internal/agentbrowser/tools_test.go::TestBROWSER02_MultiLineTitleFailsClosed`
- `internal/agentbrowser/child_test.go::TestBROWSER02_ChildResolvesOnlyGrantedDomains`
- `internal/agentbrowser/session_test.go::TestBROWSER02_GrantChildrenResolveOnlyItsDomains`
- `internal/agentbrowser/allowlist_test.go::TestBROWSER02_IPLiteralsRefused`
- `internal/agentbrowser/child_test.go::TestBROWSER02_RecoveryNeverReturnsToAnUncheckedPage`
- `internal/agentbrowser/tools_test.go::TestBROWSER02_LayerVerifiesThePageRecoveryReturnsTo`
- `internal/agentbrowser/tools_test.go::TestBROWSER02_DialogTextKeepsTheTabListReadable`

**Locked since:** 2026-12-13

## BROWSER-03 — One audit row per call, ids and sizes only

**Status:** Enforced

**Observable:** Every browser tool call writes one `browser_audit` row (one exception: a call whose arguments are not a JSON object is refused before dispatch and writes no row) (`session_id`, the grant's `ask_id`, `tool`, `host`, `bytes_out`, `ok`, `created_at`). No page text, no URL path or query string, no cookie lands in the row or in the server's logs. `watchtower browser log --session N` prints time, tool, host, bytes and ok, nothing else.

**Why locked:** The audit log is how the owner sees what an agent did inside the allowlist (the accepted risk of D4); the database and logs can travel in support bundles (FILES-01).

**Test guards:**
- `internal/agentbrowser/audit_test.go::TestBROWSER03_OneAuditRowPerCallNoContent`
- `internal/agentbrowser/client_test.go::TestFILES01_AgentBrowser`
- `cmd/browser_test.go::TestBrowserLogPrintsAuditRowsOnly`
- `cmd/mcp_browser_test.go::TestBrowserMCPServeNonObjectArgumentsAreAnError` (the exception)

**Locked since:** 2026-12-13

## BROWSER-04 — Only the owner answers a grant

**Status:** Enforced

**Observable:** A grant ask (an ask with a `browser_grants` row) and a sign-in window's ask (`browser_login`, a `browser_sign_ins` row) — both matched by `db.IsBrowserGrantAsk` — are never answered by Watchman. The goal's Watchman chat (`answer_ask`) refuses it with nothing written; the twin on an armed session parks it before any model call ("a browser grant is the owner's alone"). Both fail closed on a database error. The browser layer checks once more: an answer `orchestrator_answers` or the twin's journal attributes to Watchman is refused, the row ended, and the agent told to ask again. A chat's grant or sign-in card (`agent_actions` tools `browser_grant`, `browser_signin`) takes an answer only with the owner's mark, which the owner's entry points add (`actions approve`, the Inbox's approve and the linked phone's `chat_action_answer`, `Registry.OwnerPatch`; the phone's answer is rebuilt from known fields, and one that carries a mark is refused; a mark already there, in any case of its key, is never overwritten, and two marks are refused): a patch without the mark or with another's is refused and the card stays pending, and a stored answer without it is refused by the browser layer the same way. No surface lists these card tools and no chat can propose one.

**Why locked:** Access to the owner's sites and cookies is the owner's decision alone (D4, D5); the grant's only writer is the owner's answer.

**Test guards:**
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_WatchmanChatRefusesGrant`
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_TwinParksGrant`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_OwnerAnswersBeforeGrantPark`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_HandoverBesideTwinAnswerParks`
- `internal/agentbrowser/session_test.go::TestBROWSER04_ReaderRejectsWatchmanAnswer`
- `internal/agentbrowser/grant_test.go::TestBROWSER04_VerbsRejectWatchmanAnswer`
- `internal/agentbrowser/request_test.go::TestBROWSER04_ChatCardWatchmanAnswerRejected`
- `internal/tools/browser_request_test.go::TestBROWSER04_UnmarkedCardAnswerRefused`
- `internal/tools/browser_request_test.go::TestBROWSER04_OddlyCasedMarkIsNotOverwritten`
- `internal/hub/actions/handlers/chat_action_browser_test.go::TestChatActionAnswer_GrantAnswerIsTheOwners`
- `internal/hub/actions/handlers/chat_action_browser_test.go::TestChatActionAnswer_RefusesABadBrowserAnswer`
- `internal/hub/actions/handlers/chat_action_browser_test.go::TestChatActionAnswer_OldPhoneApproveGrantsNothing`
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_WatchmanChatRefusesSignin`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_TwinParksSignin`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_SigninCheckErrorFailsClosed`
- `internal/db/browser_test.go::TestIsBrowserGrantAsk`

**Locked since:** 2026-12-13

## Changelog

- 2026-12-13: file created with 4 contracts (BROWSER-01..04), introduced by the agent browser (spec `docs/superpowers/specs/2026-12-12-agent-browser-design.md`, board #2816).
- 2026-12-13 (final review): BROWSER-01 Observable adds that `Server.Close` withdraws an unanswered grant ask and keeps an answered one; `TestBROWSER01_GrantEndsWithTheBrowser` gains the subtests "server exit with the grant ask unanswered" and the answered-and-kept check in "server exit with an answered grant not started" (F5).
- 2026-12-13 (final review): BROWSER-02 guard added `TestGrantCheckBlanksEveryOffGrantTab` — every off-grant tab, popups included, goes to about:blank (F10).
- 2026-12-13 (final review): BROWSER-02 guard added `TestTabURLsListPopups` — the tab list reports every tab, popups included (F10).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_MultiLineTitleFailsClosed` — a tab list that cannot be shown complete is unknown and fails closed (F4).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_ChildResolvesOnlyGrantedDomains` — the child's Chrome resolves only the granted domains (F3).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_GrantChildrenResolveOnlyItsDomains` — every child of a grant gets its domains, and the grant cannot widen mid-child (F3).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_IPLiteralsRefused` — an IP literal, which skips the resolver rules, is refused as a grant, in a navigation and in a tab (not as a subresource or WebSocket: v1 limit) (F3).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_RecoveryNeverReturnsToAnUncheckedPage` — nothing the child answers moves the crash recovery's page (F9).
- 2026-12-13 (final review): BROWSER-02 guard added `TestBROWSER02_LayerVerifiesThePageRecoveryReturnsTo` — only a page the grant check passed becomes the recovery's page (F9).
- 2026-12-13 (final review): BROWSER-04 Observable widened to the sign-in window's ask (migration 00231 `browser_sign_ins`) (F6).
- 2026-12-13 (final review): BROWSER-04 guard added `TestBROWSER04_WatchmanChatRefusesSignin` — the Watchman chat refuses a sign-in ask, and fails closed on a check error (F6).
- 2026-12-13 (final review): BROWSER-04 guard added `TestBROWSER04_TwinParksSignin` — the twin parks a sign-in ask before any model call (F6).
- 2026-12-13 (final review): BROWSER-04 guard added `TestBROWSER04_SigninCheckErrorFailsClosed` — a failed sign-in check never reaches the decider (F6).
- 2026-12-13 (final review): BROWSER-04 guard added `TestIsBrowserGrantAsk` — the owner-only check matches grant and sign-in asks and nothing else (F6).
- 2026-12-13 (final review adjudication): BROWSER-02 Observable adds `--no-proxy-server` (a proxy resolves names past the rules); `TestBROWSER02_ChildResolvesOnlyGrantedDomains` now asserts it (strengthened).
- 2026-12-13 (final review adjudication): BROWSER-02 guard added `TestBROWSER02_DialogTextKeepsTheTabListReadable` — a `](` in a dialog message or the page title keeps a complete list readable; a tab-tail-shaped line there still fails closed.
- 2026-12-13 (final review adjudication): BROWSER-01 `TestBROWSER01_GrantEndsWithTheBrowser` gains the subtest "server exit when withdrawing the ask fails" — the grant's end and the ask's withdraw are one transaction (strengthened); db `TestEndBrowserGrantWithdrawingAsk` covers the write.
- 2026-12-18 (WebKit engine, board #3215): the `watchtower browser` verbs read the same grants. `TestBROWSER02_DomainAllowed`, `TestBROWSER02_IPLiteralsRefused` (assertions kept, the Chrome engine's child included; the same refusal through `open` added), `TestBROWSER03_OneAuditRowPerCallNoContent` (one row per verb) and `TestFILES01_AgentBrowser` moved out of `session_test.go`; guards added `TestBROWSER01_GrantNotHonouredForAnotherInstance` and `TestBROWSER04_VerbsRejectWatchmanAnswer`.
- 2026-12-18 (#3215 T9, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md` §16): BROWSER-04 widened to the chat cards; guard added `TestBROWSER04_ChatCardWatchmanAnswerRejected`.
- 2026-12-18 (#3215 T9 review): BROWSER-04: a card answer without the owner's mark is refused at approve, the card stays pending; guard added `TestBROWSER04_UnmarkedCardAnswerRefused`.
- 2026-12-18 (#3215 T9 review, round 2): BROWSER-04: the mark's key counts in any case, as `encoding/json` reads it; guard added `TestBROWSER04_OddlyCasedMarkIsNotOverwritten`.
- 2026-12-18 (#3215 T9b): BROWSER-04: the owner's linked phone answers a `browser_grant` card through `chat_action_answer`, the third entry point that adds the mark; a `browser_signin` card can only be cancelled there. Guards added `TestChatActionAnswer_GrantAnswerIsTheOwners`, `TestChatActionAnswer_RefusesABadBrowserAnswer`, `TestChatActionAnswer_OldPhoneApproveGrantsNothing`. No guard relaxed or renamed.
