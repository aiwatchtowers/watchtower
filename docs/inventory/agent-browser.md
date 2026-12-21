# Behavior Inventory — Agent browser

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/agentbrowser/`, `internal/browserwire/`,
> `internal/db/browser.go`, the `browser_*` tables' migrations, `cmd/browser.go`,
> `cmd/browser_verbs.go`, `internal/tools/browser_request.go`, `internal/devpack/browser.go`,
> the Desktop's `WatchtowerDesktop/Sources/Services/AgentBrowser/`, or the grant-ask
> refusals in `internal/orchestrator` and `internal/watchmanact`, read this file first. Any proposed change that would
> break a guard test or remove a contract must be raised as a question before touching code.

**Module:** `WatchtowerDesktop/Sources/Services/AgentBrowser/` (the browser: a WebKit view in the Desktop, its grants' end and its boundary) + `internal/agentbrowser/` (the verbs, the grant reader, the audit) + `internal/browserwire/` (the socket between them) + `internal/db/browser.go` + `internal/db/migrations/00230_agent_browser.sql` + `internal/db/migrations/00231_browser_sign_ins.sql` + `internal/db/migrations/00246_browser_grants_v2.sql` + `internal/db/migrations/00247_projects_agent_browser.sql` + `cmd/browser.go` + `cmd/browser_verbs.go` + `internal/tools/browser_request.go` + `internal/devpack/browser.go` + the grant refusals in `internal/orchestrator/` (`answer_ask`) and `internal/watchmanact/` (`handle`)
**Last full audit:** 2026-12-13

Feature note: [docs/features/agent-browser.md](../features/agent-browser.md). Spec: `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md` (the engine, the grants' end, the verbs), on top of `docs/superpowers/specs/2026-12-12-agent-browser-design.md`.

## BROWSER-01 — A grant lives only as long as the browser instance it was filed for

**Status:** Enforced

**Observable:** The Desktop keeps one browser per session or chat (`session:N`, `chat:N`), and every browser it opens has a random id of its own. A `watchtower browser` verb honours only the `browser_grants` row whose `instance_id` is the id of the caller's current browser. The Desktop ends the row and closes the browser when the owner presses Stop, the session ends, the chat is deleted, the agent browser is switched off, or the page crashes twice within a minute; a newer grant put in force ends the older rows of the same browser. Watchtower closing stops every browser, and the next start ends every row left open, since no browser of theirs lives. The browser closes first: an end the database refused is tried again, and a closed browser loads nothing meanwhile. Ending a row withdraws a grant ask the owner has not answered yet (in a chat: closes its card) in the same transaction (a failure leaves both as they were), and leaves an answered one (status and answer) as it is. The open question of the browser's sign-in goes the same way, in the same transaction, unless a newer live browser of the same session or chat asked it. An end is final: an answer written after it grants nothing. The CLI ends only a row that was never granted. A new browser needs a new ask; an old answer never starts a browser.

**Why locked:** The owner grants access for one run (D5). A grant that outlives its browser would let a later, unrelated run use it.

**Test guards:**
- `internal/agentbrowser/client_test.go::TestBROWSER01_GrantNotHonouredForAnotherInstance`
- `internal/db/browser_test.go::TestBrowserGrants_PendingIsThisInstancesOpenRow`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testSweepEndsRowsOfDeadInstances`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testRestartEndsTheGrantsOfTheLastRun`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testFailedEndIsTriedAgain`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndAndWithdrawalAreOneTransaction`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testSecondEndChangesNothing`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndOfABrowserWithdrawsTheQuestionOfItsSignin`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndOfAChatsBrowserWithdrawsTheCardOfItsSignin`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndLeavesTheQuestionOfANewerBrowser`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndAndTheQuestionOfTheSigninAreOneTransaction`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testEndWinsOverTheAnswer`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testSessionEndEndsGrant`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testDeletedChatEndsGrant`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testSwitchOffClosesInstances`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testCrashTwiceEnds`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostReplaceTests.swift::testReplacementEndsTheOldGrant`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryGrantTests.swift::testNothingLoadsAfterTheEnd`

**Locked since:** 2026-12-13

## BROWSER-02 — The browser stays inside the granted domains

**Status:** Enforced

**Observable:** A grant covers a registrable domain and its subdomains; an IP address is refused, only default ports pass. `watchtower browser open` with a host outside the grant (an IP literal included) is refused before the Desktop is asked to load it. In the browser two layers hold the same line, whoever starts the request: the agent, the page or the owner.

- **Content rules** (a `WKContentRuleList` per grant) block every request and let back in only `http(s)` and `ws(s)` addresses of the granted domains and their subdomains on the default ports, plus `data:`, `blob:` and `about:`, which contact nobody. They stop subresources, fetch, WebSocket, workers, frames, forms and redirects before a connection is made, an IP literal included. Before macOS 27, where WebKit is not known to check a playlist's segments, media does not load at all.
- **The navigation delegate** refuses every document outside the grant: an address, a server redirect, a script's `location`, a meta refresh, a click, the owner's included, a form, a frame, and every scheme but `http(s)` and `about:blank`. For an address outside the grant in the main frame, the built-in blocked page, which names the host as plain text, takes the page's place. A download, or an answer WebKit cannot show as a page, is refused on a granted host too; nothing is saved and the old page stays. An address the app itself opens is judged before WebKit gets it. A popup never opens a window: an allowed address opens in the same view, any other is refused and the page stays.

A verb that ends on an address outside the grant returns an error (`outside_grant`) naming the host (on an open sign-in page: that the page is the owner's), with an audit row `ok=0`.

The Desktop takes the domains from the grant's row in the database, never from the socket. Nothing loads before a grant is in force or after its end, and rules that cannot be made or compiled fail closed: no grant goes in force. The domains of a grant in force never widen; more hosts need a newer grant. Service and shared workers, WebTransport, WebRTC and link preconnect, which could pass the rules, are off. A reload after a crash opens only the last page inside the grant, under the same two layers.

One exception, the owner's alone: a host the owner allowed for signing in (never an IP literal or a public suffix) loads while a sign-in is open, and never for the agent's own navigations. It is not part of the grant, and closing the sign-in ends its page and blocks it again.

**Why locked:** The agent acts with the owner's logins; outside the grant a page could lead it, and what it has read, anywhere. The engine has no allowlist of its own, so these two layers are the boundary (D4). The delegate sees no subresource, and the rules alone show no blocked page, so both stay.

**Test guards:**
- `internal/agentbrowser/allowlist_test.go::TestBROWSER02_DomainAllowed`
- `internal/agentbrowser/allowlist_test.go::TestBROWSER02_IPLiteralsRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testNavigateOutsideRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testOtherPortRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testRedirectOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testJSLocationOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testMetaRefreshOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testOwnerClickOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testFormPostOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testFrameOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testNonHTTPSchemeRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testBlockedPageShowsTheHostAsText`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testSubresourceOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testMediaPlaylistOutsideBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testRulesRefuseADomainNoHostMatches`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testRuleListCompiledFromDatabaseNotSocket`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testPopupNeverOpensWindow`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testPopupOutsideRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testDownloadRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testRulesAloneStopEveryPath`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift::testSideDoorsAreClosed`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryGrantTests.swift::testNothingLoadsBeforeAGrant`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryGrantTests.swift::testFailedFirstInstallLeavesTheBrowserClosed`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryGrantTests.swift::testReplacementTakesTheNewDomains`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryGrantTests.swift::testCrashReloadsInsideTheBoundary`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testCrashOnceReloads`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testAllowRefusesIPLiteral`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testAgentOpenOfSigninHostRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testSigninHostClosedWhenWheelReturns`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandTests.swift::testOpenRefusesARedirectToAnotherHost`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandTests.swift::testClickFollowsALink`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testActThatEndsOnASigninPageTellsNothingOfIt`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testOpenThatEndsOnASigninPageTellsNothingOfIt`

**Locked since:** 2026-12-13

## BROWSER-03 — One audit row per call, ids and sizes only

**Status:** Enforced

**Observable:** Every `watchtower browser` verb call (`open`, `read`, `act`, `eval`, `screenshot`, `login`) of a session or chat that has the browser writes one `browser_audit` row (`session_id` or `conversation_id`, `ask_id`, `tool`, `host`, `bytes_out`, `ok`, `created_at`). `ask_id` is the ask of a session's grant, once the call found one; a chat's row has none, since its grant points to its card (`browser_grants.action_id`). A refused call has its row too, bad arguments included (`ok=0`). These leave no row, and no command of theirs reaches the page:

- a command line that cannot be parsed: an unknown verb or flag, a flag value of the wrong type (`read --offset abc`), a wrong number of arguments;
- a caller that is no session or chat with the browser;
- a start that failed: the config or the working folder cannot be read, or the caller's session or chat cannot be read (a failed read);
- a database that cannot be opened or written. A refusal whose row cannot be written still stands; the failed write is logged, without content;
- a call whose process was killed before its row was written.

The row of a call that reaches a grant is written with `ok=NULL` before the browser is asked, and a call whose row cannot be written does not run; `ok` and `bytes_out` follow once, when the call ends. The row stays at `ok=NULL` when the call has no known outcome: its process was stopped or the call cancelled; no answer came in time (a command that waited too long behind others and never ran is a refusal, `ok=0`); the browser was closed under it (the owner's Stop, the end of the session or chat, Watchtower quitting or gone); or the outcome could not be written. The log prints such a row as "unfinished", never as done. A browser closed under the call because the agent browser was switched off, or because the page crashed twice, is a refusal with its own code: `ok=0`.

A host the owner allows for signing in gets a row of its own (`tool` `owner_allow`, no `ask_id`, written by the Desktop in the transaction that keeps the host). No page text, no URL path or query string, no script, no typed text and no cookie lands in the row or in the logs. `watchtower browser log --session N` (or `--chat N`) prints time, tool, host, bytes and ok, failed or unfinished, nothing else.

**Why locked:** The audit log is how the owner sees what an agent did inside the allowlist (the accepted risk of D4); the database and logs can travel in support bundles (FILES-01).

**Test guards:**
- `internal/agentbrowser/audit_test.go::TestBROWSER03_OneAuditRowPerCallNoContent`
- `internal/agentbrowser/client_test.go::TestFILES01_AgentBrowser`
- `cmd/browser_test.go::TestBrowserLogPrintsAuditRowsOnly`
- `internal/agentbrowser/audit_test.go::TestBrowserAudit_UnfinishedRow`
- `internal/agentbrowser/audit_test.go::TestBrowserAudit_NoRowNoCall`
- `internal/agentbrowser/audit_test.go::TestBrowserAudit_TimeoutHasNoOutcome`
- `cmd/browser_test.go::TestBrowserLogPrintsUnfinished`
- `internal/agentbrowser/client_test.go::TestBrowserVerbs_BadArgs` (one row per call of a known verb; the exception)
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testAllowIsKeptAndAudited`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testFailedAuditKeepsNothing`

**Locked since:** 2026-12-13

## BROWSER-04 — Only the owner answers a grant

**Status:** Enforced

**Observable:** A grant ask (an ask with a `browser_grants` row) and a sign-in window's ask (`watchtower browser login`: a `browser_sign_ins` row in a session, a `browser_signin` card in the main chat) — both matched by `db.IsBrowserGrantAsk` — are never answered by Watchman. The goal's Watchman chat (`answer_ask`) refuses it with nothing written; the twin on an armed session parks it before any model call ("a browser grant is the owner's alone"). Both fail closed on a database error. The browser layer checks once more: an answer `orchestrator_answers` or the twin's journal attributes to Watchman is refused, the row ended, and the agent told to ask again. A chat's grant or sign-in card (`agent_actions` tools `browser_grant`, `browser_signin`) takes an answer only with the owner's mark, which the owner's entry points add (`actions approve`, the Inbox's approve and the linked phone's `chat_action_answer`, `Registry.OwnerPatch`; the phone's answer is rebuilt from known fields, and one that carries a mark is refused; a mark already there, in any case of its key, is never overwritten, and two marks are refused): a patch without the mark or with another's is refused and the card stays pending, and a stored answer without it is refused by the browser layer the same way. No surface lists these card tools and no chat can propose one.

**Why locked:** Access to the owner's sites and cookies is the owner's decision alone (D4, D5); the grant's only writer is the owner's answer.

**Test guards:**
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_WatchmanChatRefusesGrant`
- `internal/orchestrator/tools_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_TwinParksGrant`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_CheckErrorFailsClosed`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_OwnerAnswersBeforeGrantPark`
- `internal/watchmanact/twin_browser_test.go::TestBROWSER04_HandoverBesideTwinAnswerParks`
- `internal/agentbrowser/grant_test.go::TestBROWSER04_ReaderRejectsWatchmanAnswer`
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

## BROWSER-05 — The browser opens by itself once, and never pushes an ask out

**Status:** Enforced

**Observable:** The browser panel opens by itself once per browser, on the first page the agent opens. In a session only where there is room beside the terminal (the rule of a new ask): a narrow pane, a session seen late or one that is off screen gets the chip alone. In a chat it opens in front of the conversation, but behind an artifact edit the owner has open there: the panel stays on the editor and gets the **Browser** tab. After the owner closes it, it stays closed, and the next browser (after a Stop) opens it again. A new ask does not take the page away from the owner, and the browser does not cover an open ask. `login` does not open the panel.

**Why locked:** The owner decides what is on the screen. A panel that returned after a close, or covered a question the agent is waiting on, would take the owner's place or hide what blocks the agent.

**Test guards:**
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testPanelOpensOnceOnFirstOpen`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testNextBrowserOpensThePanelAgain`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testOpensBesideASessionWithRoom`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testNarrowPaneOnlyShowsTheChip`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testDoesNotOpenForASessionSeenLate`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testDoesNotOpenForASessionOffScreen`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testNewAskStaysBehindTheBrowser`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testFirstPageStaysBehindAnOpenAsk`
- `WatchtowerDesktop/Tests/AgentBrowser/ChatInspectorBrowserTests.swift::testTheFirstPageOpensBehindAnOpenEdit`

**Locked since:** 2026-12-19

## BROWSER-06 — Stop and the switch end the browser

**Status:** Enforced

**Observable:** **Stop** in the panel closes the page, ends the grant (`ended_at`, written by the Desktop, and the unanswered ask or card of that grant is withdrawn with it) and shows the start page. Turning the switch off (the workbench's or **Agent browser in chats**) closes the browsers it covers, and the verbs answer that the agent browser is off. While a sign-in is open the panel offers neither **Stop** nor **Take over**; the owner ends the sign-in with **Cancel** or **Done** (see below).

**Why locked:** The owner must be able to take the access back at once (D5, D11); an end that left the grant alive would let the agent's next verb reach the page again.

**Test guards:**
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testStopEndsGrantAndShowsStart`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testSwitchOffClosesInstances`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testSwitchOffClosesInstances`

**Locked since:** 2026-12-19

**Sign-in answers (part of this contract):** **Done** and **Cancel** of a sign-in give the wheel back and also answer the sign-in's ask or card; the first answer wins. Guards: `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testDoneAndCancelAnswerTheAsk`, `WatchtowerDesktop/Tests/AgentBrowser/ChatInspectorBrowserTests.swift::testDoneAndCancelAnswerTheCard`.

## BROWSER-07 — Allow for sign-in never overrides the owner

**Status:** Enforced

**Observable:** **Allow <host> for sign-in** (offered for a sign-in the owner's own step sends to another host, for an address the owner typed, and for the server's redirect of the page an open sign-in starts with; never for a script, the page itself, a subframe or any other load of the agent) opens the host only after the running command ends, and never takes the owner back from a link they followed meanwhile, a link to another part of the same page included; it loads only while the owner has the wheel or a sign-in is open, and nothing once the agent has the wheel, after the sign-in ends by Done, by Cancel or by being withdrawn (also when the owner takes over again), after Stop or on an ended grant (which tells the owner why).

**Why locked:** A sign-in host is outside the grant. The owner's own move is the only thing that may open it, so a late Allow must not become a navigation the owner did not ask for.

**Test guards:**
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowDoesNotTakeTheOwnerBackFromALink`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowDoesNotTakeTheOwnerBack`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowDoesNotTakeTheOwnerBackFromAPartOfThePage`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testSigninSentToANewHostIsOffered`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testLoginSentToAnotherHostIsBlockedAndOffered`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testPageOfALoginOffersNothing`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowGoesOnAfterThePageStartsAnew`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowLoadsNothingOnceTheAgentHasTheWheel`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowLoadsNothingAfterDone`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowLoadsNothingAfterDoneAndTakeOver`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testTakeOverAfterASigninOpensNothingOfItsOffer`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testStopDuringAllowAllowsNothing`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testAllowOnAnEndedGrantTellsWhy`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testTypedAddressOutsideTheGrantIsOffered`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testTypedAddressThatCannotBeAllowedIsBlocked`

**Locked since:** 2026-12-19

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
- 2026-12-19 (#3215 T12, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md` §16): the Chrome engine is gone; header, BROWSER-01, BROWSER-02 and BROWSER-03 say how the WebKit engine keeps the same promises. Removed guards and what holds their promise now. BROWSER-01: `TestBROWSER01_GrantEndsWithTheBrowser` → `TestBROWSER01_GrantNotHonouredForAnotherInstance`, `testSweepEndsRowsOfDeadInstances`, `testRestartEndsTheGrantsOfTheLastRun`, `testSessionEndEndsGrant`, `testFailedEndIsTriedAgain` (Stop), `testEndAndWithdrawalAreOneTransaction`, `testSecondEndChangesNothing`. BROWSER-02: `TestBROWSER02_NavigateOutsideIsRefused` → `testNavigateOutsideRefused`; `TestBROWSER02_RedirectOutsideIsBlanked` → `testRedirectOutsideBlocked`; `TestBROWSER02_ChildResolvesOnlyGrantedDomains` and `TestBROWSER02_GrantChildrenResolveOnlyItsDomains` → `testSubresourceOutsideBlocked`, `testRuleListCompiledFromDatabaseNotSocket`, `testReplacementTakesTheNewDomains`; `TestGrantCheckBlanksEveryOffGrantTab` and `TestTabURLsListPopups` → `testPopupNeverOpensWindow`, `testPopupOutsideRefused`; `TestBROWSER02_RecoveryNeverReturnsToAnUncheckedPage` and `TestBROWSER02_LayerVerifiesThePageRecoveryReturnsTo` → `testCrashOnceReloads`, `testCrashReloadsInsideTheBoundary`; `TestBROWSER02_MultiLineTitleFailsClosed` and `TestBROWSER02_DialogTextKeepsTheTabListReadable` went with the tab-list text they read: one view has no such list, the boundary reads no page text, and what stays of "fails closed" is `testFailedFirstInstallLeavesTheBrowserClosed`. BROWSER-03: `TestBrowserMCPServeNonObjectArgumentsAreAnError` → `TestBrowserVerbs_BadArgs` (there is no JSON call left; bad arguments now write a row). BROWSER-04: `TestBROWSER04_ReaderRejectsWatchmanAnswer` moved from `session_test.go` to `grant_test.go`, and is the former `TestBROWSER04_VerbsRejectWatchmanAnswer` under the older name, assertions kept. The other Swift guards and `TestBrowserAudit_UnfinishedRow`, `TestBrowserAudit_NoRowNoCall`, `TestBrowserLogPrintsUnfinished` are additions.
- 2026-12-19 (#3215 T12 review): BROWSER-03 lists every call that leaves no row, tells an unfinished row from a failed one, and says which rows have an `ask_id`; BROWSER-02 names the refused download. Guards added `testMediaPlaylistOutsideBlocked`, `testRulesRefuseADomainNoHostMatches`, `testDownloadRefused`. No promise changed.
- 2026-12-19 (#3215 T13, spec `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md` §16): no contract weakened, no guard removed or renamed. BROWSER-02 guards added for "a verb that ends outside the grant answers `outside_grant`": `testOpenRefusesARedirectToAnotherHost`, `testClickFollowsALink`, `testActThatEndsOnASigninPageTellsNothingOfIt`, `testOpenThatEndsOnASigninPageTellsNothingOfIt`. BROWSER-03's no-row list adds a failed read of the caller's session or chat. BROWSER-04's description no longer names the removed `browser_login` tool. New contracts, guards that existed already: BROWSER-05 (the panel opens by itself once, an ask is never pushed out), BROWSER-06 (Stop, the switch and Done/Cancel), BROWSER-07 (Allow for sign-in never overrides the owner).
- 2026-12-19 (#3215 final fix wave): BROWSER-01: a browser's end also withdraws the open question of its sign-in. BROWSER-03: a call with no answer in time has an unknown outcome, so its row stays `ok=NULL` (was `ok=0`); one that never ran stays `ok=0`. BROWSER-07: the server's redirect of the page a sign-in starts with is offered to the owner (the owner's agent browser ruling for a first sign-in through another host); nothing loads before Allow. `testLoginSentToAnotherHostIsBlockedAndNotOffered`, which was no guard here, became `testLoginSentToAnotherHostIsBlockedAndOffered`. Guards added, none removed or relaxed.
- 2026-12-20 (#3215 T14): BROWSER-07's text names all three ends of a sign-in its guard covers (Done, Cancel, withdrawn); no code change. BROWSER-07 widened: the offer of a sign-in ends with it, also when the owner takes over again after Done. Guards added `testAllowLoadsNothingAfterDoneAndTakeOver`, `testTakeOverAfterASigninOpensNothingOfItsOffer`.
- 2026-12-20 (a chat's card says which helper asked, board #3301): extension only — **no guard relaxed or renamed, no assertion weakened**. The name is on the card's `reason` and decides nothing: who may ask, what a card's answer is and who may give it are unchanged, and the args keep the agent's own reason (`TestBrowserRequest_CardNamesTheHelper`).
- 2026-12-20: BROWSER-05 Observable narrowed for the chat: behind an open artifact edit the browser opens behind, with its tab (board #3301; approved by the owner, ask #2808). Guard added `testTheFirstPageOpensBehindAnOpenEdit`; no guard changed.
