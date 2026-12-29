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

**Module:** `cmd/browser_connect.go` + `internal/agentbrowser/connect.go` + `internal/db/migrations/00277_connect_browser.sql` (the connect run's browser) + `WatchtowerDesktop/Sources/Services/AgentBrowser/` (the browser: a WebKit view in the Desktop, its grants' end and its boundary) + `internal/agentbrowser/` (the verbs, the grant reader, the audit) + `internal/browserwire/` (the socket between them) + `internal/db/browser.go` + `internal/db/migrations/00230_agent_browser.sql` + `internal/db/migrations/00231_browser_sign_ins.sql` + `internal/db/migrations/00246_browser_grants_v2.sql` + `internal/db/migrations/00247_projects_agent_browser.sql` + `cmd/browser.go` + `cmd/browser_verbs.go` + `internal/tools/browser_request.go` + `internal/devpack/browser.go` + the grant refusals in `internal/orchestrator/` (`answer_ask`) and `internal/watchmanact/` (`handle`)
**Last full audit:** 2026-12-13 (BROWSER-02, 03, 04 and 07 revised 2026-12-22; BROWSER-02 guard added 2026-12-23)

Feature note: [docs/features/agent-browser.md](../features/agent-browser.md). Spec: `docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md` (the engine, the grants' end, the verbs), on top of `docs/superpowers/specs/2026-12-12-agent-browser-design.md`; open pages and the script question: `docs/superpowers/specs/2026-12-21-agent-browser-open-page-boundary-design.md`.

## BROWSER-01 — A grant lives only as long as the browser instance it was filed for

**Status:** Enforced

**Observable:** The Desktop keeps one browser per session or chat (`session:N`, `chat:N`), and every browser it opens has a random id of its own. A `watchtower browser` verb honours only the `browser_grants` row whose `instance_id` is the id of the caller's current browser. The Desktop ends the row and closes the browser when the owner presses Stop, the session ends, the chat is deleted, the agent browser is switched off, or the page crashes twice within a minute; a newer grant put in force ends the older rows of the same browser. Watchtower closing stops every browser, and the next start ends every row left open, since no browser of theirs lives. The browser closes first: an end the database refused is tried again, and a closed browser loads nothing meanwhile. Ending a row withdraws a grant ask the owner has not answered yet (in a chat: closes its card) in the same transaction (a failure leaves both as they were), and leaves an answered one (status and answer) as it is. The open question of the browser's sign-in goes the same way, in the same transaction, unless a newer live browser of the same session or chat asked it. An end is final: an answer written after it grants nothing. The CLI ends only a row that was never granted. A new browser needs a new ask; an old answer never starts a browser. The keys gain `connect:N` (a connect run's browser): its browser and grant end when the run ends (**Cancel**, ✕ of the panel, **Retry**, a harness switch, `done`, a fall back to words because the browser ended or never started), at quit, and at the next start's sweep. After a give-up the assistant loses the browser at once (`unknown_key`), while the browser and its grant live until the owner closes it or the run ends.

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
- `internal/agentbrowser/connect_test.go::TestBROWSER01_ConnectGrantNotHonouredForAnotherRun`
- `internal/agentbrowser/connect_test.go::TestConnectBrowser_UnknownKeyAfterTheEnd`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testEndedConnectRunGetsNoNewBrowser`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testRunEndEndsTheConnectGrant`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testRefusedEndOfAConnectGrantIsMadeUpFor`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testTwoConnectRunsAreIndependent`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testQuitEndsEveryConnectRun`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostSweepTests.swift::testSweepEndsAConnectRunsRow`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testBrowserThatCannotStartFallsBackToWords`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testDoneEndsTheBrowser`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testDoneAfterAGiveUpEndsTheBrowserToo`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testCancelAndCloseEndTheBrowser`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testAppQuitEndsTheBrowser`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testHarnessSwitchEndsTheConnectGrant`

**Locked since:** 2026-12-13

## BROWSER-02 — The agent stays inside the granted domains, and no page reaches an address on this Mac or the local network by number

**Status:** Enforced

**Observable:** A grant covers a registrable domain and its subdomains; an IP address is refused, only default ports pass. `watchtower browser open` with a host outside the grant (an IP literal included) is refused before the Desktop is asked to load it, whoever has the wheel. The Desktop keeps two rules, and three layers hold them.

- **What a page may load** (a `WKContentRuleList` per grant): every request is blocked, then `http(s)` and `ws(s)` addresses with no port and a dotted host whose last label starts with a letter are let back (no IP address, no single label, no other port), then `localhost`, `local`, `internal`, `lan`, `home` and `home.arpa` are blocked again, then each granted domain and its subdomains are let back (so a granted `wiki.example.internal` loads), plus `data:`, `blob:` and `about:`. Sub-resources of any public site load. The rules and `isPublic` read the host name, not where it resolves: a number, a single-label name and a port other than the default never load, and a reserved label (`localhost`, `local`, `internal`, `lan`, `home`, `home.arpa`) is blocked unless the grant covers it. `BrowserAddress.isPublic` is the Swift mirror, pinned to the rules by one table test. `BrowserLockdown` keeps its switches. Before macOS 27, where WebKit is not known to check a playlist's segments, media does not load at all (`testMediaPlaylistOutsideBlocked`). Service and shared workers, WebTransport, WebRTC and link preconnect, which could pass the rules, are off (`BrowserLockdown`, `testSideDoorsAreClosed`). Limit: a public name that resolves to a private address (DNS rebinding) is not stopped, so "no address on this Mac or network" holds for names and numbers, not for where a name points.
- **Where a page may go** (`BrowserBoundary.mayLoad`, at action, response and commit): decided by the address, the wheel, an open sign-in and `canCloseSites`, never by who started the load. Every scheme but `http(s)` and `about:blank` is refused (`testNonHTTPSchemeRefused`). An address the app itself opens is judged before WebKit gets it. A download, or an answer WebKit cannot show as a page, is refused on a granted host too. With the agent's wheel, a main-frame document loads only inside the grant. With the owner's wheel, or while a sign-in is open, any public document loads, and a closed address gets the blocked page; where a foreign page cannot be closed (`canCloseSites` false) only granted sites open. The agent's own `open` is always checked against the grant. When the wheel returns (Give back, Done, Cancel, the 2-minute timer) the sign-in popup closes and a foreign page is ended with the text "This page is closed. The agent works only on <host>, so <foreign host> was closed when you gave the browser back."; a foreign load on its way is stopped and a late commit is refused. When the wheel returns, a request that is not repeatable, such as a form's POST on its way, is not sent again and no other request takes its place (`testFormOnItsWayIsNotSentAgain`, a POST). A plain request (a GET without a body: a typed or opened address, a link, a GET form) to a granted page on its way takes one of two branches (`BrowserBoundary.wheelReturned`): with no foreign page shown or on its way nothing is done and the load goes on; when a foreign page was closed and the granted page on its way is that plain request, it is loaded again, once (`testPageOnItsWayDoesNotKeepTheOldOne`, which counts the two GETs: asked, and loaded again).
- **What the agent touches:** a frame of another site prints as `[frame of another site: host]` and never returns its content; a click or key into it is refused ("that is a frame of another site"); a dialog of a foreign frame is never shown (confirm no, prompt nothing); a screenshot paints frames the script cannot enter grey and refuses when the frames change while it is taken. The agent's script world sees closed shadow roots (WebKit from macOS 15.4); on macOS 14.0 to 15.3 a count of WebKit's frames against the frame elements finds a hidden frame and refuses acts and screenshots ("this page hides a frame of another site: ask the owner to do this step", `notRun`).
- **The sign-in popup** is a child view in the panel, opened only by the owner's own gesture with the owner's wheel or an open sign-in, for `about:blank`, granted or foreign addresses, never for the agent; one at a time; closed by removing the view.

The old second rule list for an allowed sign-in host, the Allow, and the `Blocked:` line are gone.

A verb that ends on an address outside the grant returns an error (`outside_grant`) naming the host (on an open sign-in page: that the page is the owner's), with an audit row `ok=0`.

The Desktop takes the domains from the grant's row in the database, never from the socket. Nothing loads before a grant is in force or after its end, and rules that cannot be made or compiled fail closed: no grant goes in force. The domains of a grant in force never widen; more hosts need a newer grant. A reload after a crash opens only the last page inside the grant (`testCrashOnceReloads`, `testCrashReloadsInsideTheBoundary`). Downloads, camera, microphone, uploads and passkeys are refused.

**Why locked:** The agent acts with the owner's logins; outside the grant it could be led, and what it has read, anywhere, and a page that reaches this Mac or the network can attack it. The engine has no allowlist of its own, so these layers are the boundary. The owner may look at any public page; the agent never follows.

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
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testOwnerCannotOpenAnIPLiteral`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testAgentOpenOfAForeignHostRefusedDuringSignin`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testForeignPageClosedWhenWheelReturns`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandTests.swift::testOpenRefusesARedirectToAnotherHost`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandTests.swift::testClickFollowsALink`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testActThatEndsOnASigninPageTellsNothingOfIt`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testOpenThatEndsOnASigninPageTellsNothingOfIt`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testOpenWhosePageRedirectsWhileALookWaitsTellsNothingOfIt`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserAddressTests.swift::testRulesAndAddressAgree`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserAddressTests.swift::testNothingReachesThisMac`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testOwnerRedirectToAClosedAddressBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testForeignPageLoadsForTheOwnerDuringASignin`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testNoForeignPageOpensWithoutTheWayToEndIt`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryCloseTests.swift::testFormOnItsWayIsNotSentAgain`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryRevivalTests.swift::testGoingBackToAForeignPageIsBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testAgentWorldSeesClosedShadowRoots`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testClickIntoAForeignFrameRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testKeyIntoAForeignFrameRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testHiddenFrameClosesTheActs`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testFrameInAClosedShadowRootIsForeignToo`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandFrameTests.swift::testForeignFrameShownByHostOnly`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandGuardTests.swift::testDialogOfAForeignFrameIsDropped`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserScreenshotMaskTests.swift::testScreenshotPaintsForeignFramesGrey`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserScreenshotMaskTests.swift::testScreenshotRefusedWhenFramesMove`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPopupTests.swift::testPopupRefusesDownloadsUploadsAndCapture`

**Locked since:** 2026-12-13

## BROWSER-03 — One audit row per call, ids and sizes only

**Status:** Enforced

**Observable:** Every `watchtower browser` verb call (`open`, `read`, `act`, `eval`, `screenshot`, `login`) of a session or chat that has the browser writes one `browser_audit` row (`session_id` or `conversation_id`, `ask_id`, `tool`, `host`, `bytes_out`, `ok`, `created_at`). `ask_id` is the ask of a session's grant, once the call found one; a chat's row has none, since its grant points to its card (`browser_grants.action_id`). A refused call has its row too, bad arguments included (`ok=0`). A connect call writes its row with `connect_run` (and `session_id = 0`). For a connect run there is also no row before an accepted hello and none for a call refused by the tool's argument schema, and `ok` stays NULL for a login command that was cut. `watchtower browser log --connect` prints the newest 1000 connect rows. These leave no row, and no command of theirs reaches the page:

- a command line that cannot be parsed: an unknown verb or flag, a flag value of the wrong type (`read --offset abc`), a wrong number of arguments;
- a caller that is no session or chat with the browser;
- a start that failed: the config or the working folder cannot be read, or the caller's session or chat cannot be read (a failed read);
- a database that cannot be opened or written. A refusal whose row cannot be written still stands; the failed write is logged, without content;
- a call whose process was killed before its row was written.

The row of a call that reaches a grant is written with `ok=NULL` before the browser is asked, and a call whose row cannot be written does not run; `ok` and `bytes_out` follow once, when the call ends. The row stays at `ok=NULL` when the call has no known outcome: its process was stopped or the call cancelled; no answer came in time (a command that waited too long behind others and never ran is a refusal, `ok=0`); the browser was closed under it (the owner's Stop, the end of the session or chat, Watchtower quitting or gone); or the outcome could not be written. The log prints such a row as "unfinished", never as done. A browser closed under the call because the agent browser was switched off, or because the page crashed twice, is a refusal with its own code: `ok=0`.

A timeout or a closed browser leaves the row open (`ok=NULL`) unless the answer carries `notRun`, which says the call never ran; then the row ends `ok=0` (`outcomeUnknown` in `audit.go`). The one exception that matters: a script the owner refused (**Do not run**, 90 seconds without an answer, a withdrawn question) carries `notRun`, so its one row ends `ok=0` although no input reached the page (decision #416); `TestRefusedEvalWritesOneFailedRow` and `TestEvalClosedRefusalEndsTheRow` hold it. No page text, no URL path or query string, no script, no typed text and no cookie lands in the row or in the logs. `watchtower browser log --session N` (or `--chat N`) prints time, tool, host, bytes and ok, failed or unfinished, nothing else.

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
- `internal/agentbrowser/client_test.go::TestRefusedEvalWritesOneFailedRow`
- `internal/agentbrowser/client_test.go::TestEvalClosedRefusalEndsTheRow`
- `internal/agentbrowser/connect_test.go::TestBROWSER03_ConnectCallWritesOneRow`
- `internal/agentbrowser/connect_test.go::TestBROWSER03_ConnectRowNeedsAnAcceptedHello`
- `cmd/browser_connect_test.go::TestBrowserLog_Connect`

**Locked since:** 2026-12-13

## BROWSER-04 — Only the owner answers a grant

**Status:** Enforced

**Observable:** A grant ask (an ask with a `browser_grants` row) and a sign-in window's ask (`watchtower browser login`: a `browser_sign_ins` row in a session, a `browser_signin` card in the main chat) — both matched by `db.IsBrowserGrantAsk` — are never answered by Watchman. The goal's Watchman chat (`answer_ask`) refuses it with nothing written; the twin on an armed session parks it before any model call ("a browser grant is the owner's alone"). Both fail closed on a database error. The browser layer checks once more: an answer `orchestrator_answers` or the twin's journal attributes to Watchman is refused, the row ended, and the agent told to ask again. A chat's grant or sign-in card (`agent_actions` tools `browser_grant`, `browser_signin`) takes an answer only with the owner's mark, which the owner's entry points add (`actions approve`, the Inbox's approve and the linked phone's `chat_action_answer`, `Registry.OwnerPatch`; the phone's answer is rebuilt from known fields, and one that carries a mark is refused; a mark already there, in any case of its key, is never overwritten, and two marks are refused): a patch without the mark or with another's is refused and the card stays pending, and a stored answer without it is refused by the browser layer the same way. No surface lists these card tools and no chat can propose one.

The same holds for the question "Let the agent run this script on <host>?" of an `eval`: only the Desktop panel answers it (`instance.question`); no socket command, card, Watchman or phone path can.

A connect run's grant has no ask. The owner's press of **Start** in the connect panel is the answer; the domains come from the playbook in the binary; the row's only writer is `browser connect-grant`, refused under an agent and refused by the Desktop for a run that press did not register. No CLI verb, socket command, card, Watchman or phone path registers a run. A hello as `connect:N` needs the run's token.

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

- `WatchtowerDesktop/Tests/AgentBrowser/BrowserQuestionTests.swift::testNoSocketCommandAnswersTheScriptQuestion` (the eval question is answered only in the panel)
- `cmd/browser_connect_test.go::TestBROWSER04_ConnectGrantRefusedUnderAnAgent`
- `cmd/browser_connect_test.go::TestBROWSER04_ConnectGrantNeedsALiveRun`
- `internal/agentbrowser/connect_test.go::TestBROWSER04_ConnectKeyWithoutTokenRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserIdentityTests.swift::testUnregisteredConnectRunIsRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserIdentityTests.swift::testConnectHelloNeedsTheRunsToken`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift::testNoSocketCommandRegistersAConnectRun`

**Locked since:** 2026-12-13

## BROWSER-05 — The browser opens by itself once, and never pushes an ask out

**Status:** Enforced

**Observable:** The browser panel opens by itself once per browser, on the first page the agent opens. In a session only where there is room beside the terminal (the rule of a new ask): a narrow pane, a session seen late or one that is off screen gets the chip alone. With two panes on screen the drawer takes the other pane's place, so the room is the page's, and the browser stays with its chip while the owner is typing in the pane it would cover (a text field, an editor or a terminal there has the keyboard; SwiftUI's own focus on a list or a card is not typing) or another session's drawer is there. In a chat it opens in front of the conversation, but behind an artifact edit the owner has open there: the panel stays on the editor and gets the **Browser** tab. After the owner closes it, it stays closed, and the next browser (after a Stop) opens it again. A new ask does not take the page away from the owner, and the browser does not cover an open ask. `login` does not open the panel. A connect run's browser shows itself once, in place of the list (on the Connections tab the list, in onboarding the step). After the owner hides it, it stays hidden until **Show the browser**, or until a secret card opens, which shows it again. ✕ hides a live browser only; on one the assistant gave up (kept for the owner) ✕ closes it, also while a secret card is open. **Show the browser** is offered for any browser the run still holds, one that never opened a page included.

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
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testDoesNotOpenOverThePaneWithTheKeyboard`
- `WatchtowerDesktop/Tests/AgentBrowser/ChatInspectorBrowserTests.swift::testTheFirstPageOpensBehindAnOpenEdit`
- `WatchtowerDesktop/Tests/Connect/ConnectEntryPointsTests+Browser.swift::testBrowserTakesTheListsPlaceOnFirstOpen`
- `WatchtowerDesktop/Tests/Connect/ConnectEntryPointsTests+Browser.swift::testBothWindowsShowTheBrowser`
- `WatchtowerDesktop/Tests/Connect/ConnectEntryPointsTests+Browser.swift::testSecretCardShowsAHiddenBrowser`

**Locked since:** 2026-12-19

## BROWSER-06 — Stop and the switch end the browser

**Status:** Enforced

**Observable:** **Stop** in the panel closes the page, ends the grant (`ended_at`, written by the Desktop, and the unanswered ask or card of that grant is withdrawn with it) and shows the start page. Turning the switch off (the workbench's or **Agent browser in chats**) closes the browsers it covers, and the verbs answer that the agent browser is off. While a sign-in is open the panel offers neither **Stop** nor **Take over**; the owner ends the sign-in with **Cancel** or **Done** (see below). A connect run's browser has no **Stop** of its own and no switch; the panel's **Cancel** and ✕ end it.

**Why locked:** The owner must be able to take the access back at once (D5, D11); an end that left the grant alive would let the agent's next verb reach the page again.

**Test guards:**
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testStopEndsGrantAndShowsStart`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserInstanceLifecycleTests.swift::testSwitchOffClosesInstances`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testSwitchOffClosesInstances`
- `WatchtowerDesktop/Tests/Connect/ConnectEntryPointsTests+Browser.swift::testConnectBrowserHasNoStop`
- `WatchtowerDesktop/Tests/Core/ConnectAssistantSessionTests+Browser.swift::testCancelAndCloseEndTheBrowser`

**Locked since:** 2026-12-19

**Sign-in answers (part of this contract):** **Done** and **Cancel** of a sign-in give the wheel back and also answer the sign-in's ask or card; the first answer wins. Guards: `WatchtowerDesktop/Tests/AgentBrowser/BrowserSessionPanelTests.swift::testDoneAndCancelAnswerTheAsk`, `WatchtowerDesktop/Tests/AgentBrowser/ChatInspectorBrowserTests.swift::testDoneAndCancelAnswerTheCard`.

## BROWSER-07 — Nothing the owner did not choose happens on their page

**Status:** Enforced

**Observable:** The agent never takes the owner's page anywhere and never runs anything on it unasked. A foreign page opens only from the owner's own move (a typed address, a click, a redirect of their own step) with the owner's wheel or an open sign-in; a late foreign load or commit is refused once the agent has the wheel, and nothing foreign loads after Done, or after Take over following a sign-in. Giving the wheel back ends a foreign load on its way. A script runs only after **Run once**, once, for the host it was shown for (`checkApproved` compares the host, not the page), with the agent at the wheel; the question is withdrawn by every end (Stop, the switch, a new grant, a second crash, a sign-in, the page leaving its host, the agent leaving, quitting); the sign-in popup opens only from the owner's gesture.

**Why locked:** A page outside the grant is the owner's. Only the owner's own move may open it, and what the agent runs on a page the owner uses must be the owner's explicit choice.

**Test guards:**
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testLateForeignCommitIsRefused`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testNothingForeignLoadsAfterDone`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testTakeOverAfterASigninShowsNoForeignPage`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundarySigninTests.swift::testGiveBackStopsAForeignLoadOnItsWay`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testTypedForeignAddressOpensForTheOwner`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift::testTypedClosedAddressIsBlocked`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserQuestionTests.swift::testQuestionWithdrawnByEachEnd`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserQuestionTests.swift::testRunOnceOnAnotherPageRunsNothing`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserQuestionTests.swift::testEvalRunsNothingBeforeTheAnswer`
- `WatchtowerDesktop/Tests/AgentBrowser/BrowserPopupTests.swift::testPopupOnlyFromTheOwnersGesture`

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
- 2026-12-22 (open pages, closed agent, board #3418, spec `docs/superpowers/specs/2026-12-21-agent-browser-open-page-boundary-design.md` §11, owner-approved through asks #2858 and #2867): BROWSER-02 and BROWSER-07 rewritten and BROWSER-03 and BROWSER-04 widened. The page loads from any public site; the agent stays inside the grant; the owner may go anywhere public; Allow for sign-in is gone. Renamed: `testAllowRefusesIPLiteral` → `testOwnerCannotOpenAnIPLiteral`, `testAgentOpenOfSigninHostRefused` → `testAgentOpenOfAForeignHostRefusedDuringSignin`, `testSigninHostClosedWhenWheelReturns` → `testForeignPageClosedWhenWheelReturns` (same promise, the host is now any foreign one). Removed with the Allow they tested: BROWSER-03 `testAllowIsKeptAndAudited`, `testFailedAuditKeepsNothing` (and the `owner_allow` rows); BROWSER-07 `testAllowDoesNotTakeTheOwnerBackFromALink`, `testAllowDoesNotTakeTheOwnerBack`, `testAllowDoesNotTakeTheOwnerBackFromAPartOfThePage`, `testSigninSentToANewHostIsOffered`, `testAllowGoesOnAfterThePageStartsAnew`, `testStopDuringAllowAllowsNothing`, `testAllowOnAnEndedGrantTellsWhy`, `testLoginSentToAnotherHostIsBlockedAndOffered`, `testPageOfALoginOffersNothing`. Replaced: `testAllowLoadsNothingOnceTheAgentHasTheWheel` → `testLateForeignCommitIsRefused`; `testAllowLoadsNothingAfterDone` and `testAllowLoadsNothingAfterDoneAndTakeOver` → `testNothingForeignLoadsAfterDone`; `testTakeOverAfterASigninOpensNothingOfItsOffer` → `testTakeOverAfterASigninShowsNoForeignPage`; `testTypedAddressOutsideTheGrantIsOffered` → `testTypedForeignAddressOpensForTheOwner`; `testTypedAddressThatCannotBeAllowedIsBlocked` → `testTypedClosedAddressIsBlocked`. Added: the address, frame, screenshot, popup and question guards listed in BROWSER-02 and BROWSER-07, and `testNoSocketCommandAnswersTheScriptQuestion` (BROWSER-04).
- 2026-12-22 (same change): BROWSER-03 exception: an eval the owner refused ends its row `ok=0` though no input reached the page (decision #416); guards added `TestRefusedEvalWritesOneFailedRow`, `TestEvalClosedRefusalEndsTheRow`. BROWSER-04 widened to the eval question (`instance.question`).
- 2026-12-27 (board #1435, spec `docs/superpowers/specs/2026-12-27-ask-replaces-side-pane-design.md`, owner-approved): BROWSER-05 widened to a split: the drawer takes the other pane's place, and the browser never opens by itself over the pane the owner is typing in. Guard added `testDoesNotOpenOverThePaneWithTheKeyboard`; no guard changed.
- 2026-12-29 (connect assistant on the own browser, #3904, spec `docs/superpowers/specs/2026-12-29-connect-own-browser-design.md`, approved in asks #3347 and #3348): BROWSER-01 gains the `connect:N` keys and their end; BROWSER-03 rows carry `connect_run`; BROWSER-04 gains the connect grant, which has no ask (the owner's **Start** is the answer; only `browser connect-grant` writes the row); BROWSER-05 and BROWSER-06 say how a connect run's browser shows and ends. Guards added as listed above; none changed or removed.
