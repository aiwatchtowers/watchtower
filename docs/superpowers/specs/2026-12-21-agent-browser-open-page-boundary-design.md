# Agent browser: open pages, closed agent — spec

**Board:** #3418. **Design:** [docs/design/mockups/agent-browser-open-page/design.md](../../design/mockups/agent-browser-open-page/design.md) (states 1–7 in `panel.html`).
**Changes:** [2026-12-18-webkit-agent-browser-design.md](2026-12-18-webkit-agent-browser-design.md) §6, §7, §8. Everything that document says and this one does not name stays.

## Decisions

- **D1** The page loads scripts, styles, images, requests and frames from any public site. — conversation ("давай" to the proposal that followed "идея блокировать все в современном интернете порочна"), ask #2858.
- **D2** The agent opens, reads and acts on granted sites only. It neither reads nor touches a frame of another site. — conversation, ask #2858.
- **D3** The owner, with the wheel or in an open sign-in, goes to any public site without a prompt. When the wheel returns to the agent on another site, that page is closed. — conversation, ask #2858.
- **D4** Localhost, IP addresses, non-standard ports and downloads stay closed, for the page's own requests too. — conversation, ask #2858.
- **D5** `eval` asks the owner every time; `read` and `act` do not ask. — conversation, ask #2858.
- **D6** Accepted risk: a page can fool the agent into typing what it knows into the page's own form. — conversation, ask #2858.
- **D7** `Allow <host> for sign-in` goes away; sign-in windows open over the page from the owner's click. — ask #2858.
- **D8** The `eval` question: in the panel, Run once / Do not run, 90 seconds without an answer means no, not from the iPhone. — ask #2858.
- **D9** No passkeys. — ask #2856.

The author's own choices, open to the owner's correction, are marked **(author)** where they appear.

## 1. Scope

In: what a page may load, where each party may navigate, the sign-in popup, the `eval` question, the screenshot of foreign frames, the end of Allow.

Out: passkeys; Chrome cookie import (#3419, #3420, own PR); the grant flow (BROWSER-01, BROWSER-04) and the socket's identity check, which do not change.

Terms. **Granted**: a host inside the grant's domains (`BrowserGrant.isGranted`). **Public**: §2. **Foreign**: public and not granted. **Closed**: neither public nor granted.

## 2. What the page may load

`BrowserRules.json(domains:blockMedia:)` stays the one source of the content rule list, compiled per grant from the database, failing closed as now. The list becomes:

1. Block everything.
2. Let back `http`, `https`, `ws`, `wss` addresses that carry no port and whose host has at least one dot and a last label starting with a letter. WebKit writes every IPv4 spelling (`0x7f.1`, `2130706433`) as four decimal labels and IPv6 in brackets before it matches, so no IP address passes; a single label (`localhost`, `nas`) does not pass either. WebKit drops a default port from the address, so "no port" means "the default port".
3. Block again `localhost`, `local`, `internal`, `lan`, `home` and `home.arpa` as a last label or labels.
4. Let back each granted domain and its subdomains, as today. An intranet name such as `wiki.corp.internal` works when granted.
5. `data:`, `blob:`, `about:` as today. Media stays blocked before macOS 27, as today (`mediaIsChecked`).

`BrowserAddress.isPublic(_ url:)` (new, pure Swift) says the same for navigations. One table test runs the same addresses through both and requires the same answer.

`BrowserLockdown` keeps every switch (workers, WebRTC, WebTransport, preconnect, page cache): these can reach an address without passing the rule list.

**Limit, documented:** a public name that resolves to a private address (DNS rebinding, a company name on an internal address) is not stopped. WebKit gives no hook between resolution and connection.

## 3. Where a page may go

`BrowserBoundary.allows` decides by **who has the wheel**, not by who started the load. `Starter` goes away.

| Load | The agent has the wheel | The owner has the wheel, or a sign-in is open |
|---|---|---|
| Main frame, granted | loads | loads |
| Main frame, foreign | blocked page, host not contacted; the call answers `outside_grant` | loads |
| Main frame, closed | blocked page | blocked page: "This browser opens public sites only: no addresses on this Mac or your network, no other ports." |
| Frame inside the page, granted or foreign | loads | loads |
| Frame inside the page, closed | blank | blank |
| New window | granted: loads in the same view; else refused | popup (§5) |
| Download | refused | refused |

The agent's `open` is checked against the grant before it loads anything, in every state of the wheel.

The check runs at the navigation action, again at the response, and at the commit. All three read the wheel at that moment.

`openSignin`'s second rule list, `closeSignin`'s swap, `generation`, `opening` and `allowSignin` go away: there is one list per grant.

**A page the agent ran a script in (author).** Today such a page is started anew before a sign-in opens (`endTouchedPage`), and a plain take of the wheel does that only when sign-in hosts were allowed before. From now on:

- `login_open` still starts it anew. That call loads a page of its own, so the owner loses nothing.
- A plain take never does: the owner's first click and typed text would be lost.
- What this leaves: a timer of an allowed script lives on while the owner has the wheel. It can move the page to another public site or read what the owner types into that page. The owner saw the script whole and allowed it (§6), and the address line shows where the page is. While the owner has the wheel and the document a script ran in is still shown, the panel's status line warns: "An agent's script ran on this page · reload it before you type a password". A reload or any other new document ends the script's timers (the page cache is off, §2) and removes the line. The guide says the same.

### 3.1 The wheel comes back

The wheel returns by **Give back to agent**, by **Done** or **Cancel** of a sign-in, or by the two-minute timer. In this order, on the main actor, before the next queued command starts:

1. The popup, if any, is closed.
2. If the main page shown, or the one on its way, is granted: nothing more.
3. Otherwise the load is stopped, the page's process is ended, and the view shows "This page is closed. The agent works only on example.com, so accounts.example.net was closed when you gave the browser back."

The timer does not run while a foreign page or a popup is shown. `BrowserWheel.mayReturn` asks `isOnForeignPage` in place of `isOnSigninHost`.

A foreign response or commit that arrives after step 3 is refused by the checks of §3, which now see the agent's wheel.

Cookies that other sites set during a sign-in stay in the browser's in-memory store until the browser ends. The agent's `cookies` and the saved sign-ins still cover granted hosts only. As in any browser, a foreign frame on a granted page may therefore load signed in; §4 keeps the agent out of its content. Clearing these cookies at Done would break sites that renew their session through a hidden frame of the sign-in host **(author)**.

## 4. What the agent sees

- **Outline.** A foreign frame prints as `[frame of another site: captcha.example.net]`, whether or not it loaded. `BrowserOutline.js` still leaves at once in a non-granted document, so `__wt` does not exist there; `frames` holds granted frames only.
- **Acts.** A click or a key press that would land in a foreign frame is refused with `failed`, "that is a frame of another site". This covers a ref on the frame element, an element that a foreign frame covers (the hit test finds the frame), and keyboard focus that sits inside one. Focus is checked before every key press: when the granted document's `activeElement`, followed through granted frames, is a foreign frame, the key is refused.
- **Dialogs.** A dialog of a foreign page or frame is never reported to the agent. The browser answers every dialog by itself, as today: an alert closes, `confirm` gets no, `prompt` gets nothing. The owner does not see it. **Limit, documented in the guide:** a sign-in that asks through `confirm` or `prompt` takes the "no" branch. Showing dialogs to the owner is not in this work.
- **Screenshots (author).** Each frame that the main document's script cannot enter is painted grey before the image leaves the app. The rectangles are read before and after the snapshot; if they differ, the call fails with "the page changed while the picture was taken: take it again". Granted frames of another origin are grey as well, because the main document cannot tell whose content a frame shows after it navigated; `read` covers them.
- **`blocked` goes away (author).** `open` and `act` no longer list hosts whose scripts did not load. The field leaves the Swift reply, the Go client, `__wt.sources`, the wire fixture and the skill text. A CLI and an app of other versions do not meet: wire version 2 refuses the other's hello (`bad_hello`), so neither reads the other's replies.

## 5. The sign-in popup

`createWebViewWith` returns a child `WKWebView` made from the configuration WebKit passes in, so `window.opener` works, when all of these hold: the owner has the wheel or a sign-in is open, the owner's own click or key press is behind the request, and the address is `about:blank`, granted or foreign. Any other request gets `nil`; with the agent's wheel a granted address loads in place, as today.

- It lies over the page in the panel with its own address line and **Close**. No `NSWindow` opens.
- One at a time: a new one replaces the old. A new-window request from the popup loads in the popup.
- `window.close()` and **Close** remove it. The page under it stays.
- The same navigation table applies to it, and the same refusals: downloads, uploads, camera and microphone.
- Input in it counts as the owner's input for the wheel.
- No command reads, acts on, or photographs it. Commands wait for the wheel or, in a sign-in, answer as they do now.
- It may share the page's web process. So it is closed by removing the view, never by ending the process; a crash of that process closes the popup and goes through the page's crash path.

## 6. `eval` asks

Order of one call:

1. Refuse at once, as now, for no grant, a closed browser, a sign-in in progress, or a page that is not granted. New: refuse with `owner_wheel` while the owner has the wheel. The script runs only with the agent's wheel, so what it starts is judged by the agent's column of §3. A script over 10,000 characters is `bad_args` **(author)**: the owner could not read it.
2. If a question is already open in this browser: refuse, "another script is waiting for the owner".
3. Show the question in the panel. The script is shown whole, in a scrolling monospaced field, with control and bidirectional characters written out (`\u{202E}`). Under it stands the approved warning: "A script can send what is on this page to any site." The panel does not open by itself; the browser chip gets a dot.
4. **Run once**: take a place in the command queue. When its turn comes, the grant and the host shown must be the ones in the question, and the agent must have the wheel; otherwise refuse. **Run once** itself does not move the wheel.

**The owner touches the page while the question is open.** That takes the wheel, as always, and the question stays. **Run once** is then disabled, with "Give the browser back to run this script" beside it; **Do not run** still works. **Give back to agent** makes the button active again. The 90 seconds go on meanwhile. When the main frame commits a page of another host, the question is withdrawn at once as "the page changed": the button never looks alive when it cannot work. The refusal at the turn covers only a take that falls between the click and the turn (F17).
5. **Do not run**, or 90 seconds: refuse, "the owner did not allow this script".

The question holds no place in the queue: `read` and `act` of another caller go on while it is open.

| Refusal | Code | Text |
|---|---|---|
| Do not run, or no answer | `failed` | the owner did not allow this script |
| another question is open | `failed` | another script is waiting for the owner |
| the page is another one | `failed` | the page changed while the owner was asked |
| the owner has the wheel, before or after the question | `owner_wheel` | the owner is using the browser, try again later |
| a sign-in opened | `owner_wheel` | as now |
| the grant ended or was replaced | `no_grant` | as now |
| Stop, the switch, a second crash | `closed`, `off`, `crashed` | as now |
| over 10,000 characters | `bad_args` | the script is too long for the owner to read; the limit is 10,000 characters |

No new wire code. Every refusal carries `notRun: true`. The audit row is the call's one row, `ok = 0`, with no script text (BROWSER-03).

`browserwire.EvalWait` = 90 s, in Go and in Swift, checked by the shared wire fixture. The client's limit for `eval` becomes 90 + 15 + 5 = 110 s, under the 120 s default of a harness's shell tool.

The app draws and answers the question. No CLI verb, socket command, chat card, Watchman or phone path can answer it. In the main chat the question sits in the same panel; the chat's own gate (`builtin_browser.go`) does not change.

The first answer wins: a click, the timer and a withdrawal all resolve one value on the main actor, and later ones do nothing.

## 7. The panel

- The grant line reads "The agent works on: example.com" and keeps " · cookies: …".
- The script warning of §3 is a status line, not a new state; it comes after the foreign-page line when both hold.
- On a foreign page the status line reads "You are using the browser · hidden from the agent".
- States `signinPrompt`, `Offer`, `Asking`, `standingOffer`, `allow()`, `notNow()` go away. New states: `closed(host)`, the popup and the question.
- An address the owner types: granted or foreign loads, closed shows the blocked page. Typing takes the wheel, as now.

## 8. Data

No migration. `browser_grants.signin_domains` and old `owner_allow` audit rows stay; nothing writes them any more **(author)**. Removing a column needs a table rebuild for no gain. Go keeps reading the column. `BrowserGrantStore.allowSignin` is deleted. The comments in `schema.sql` say the column is no longer written.

## 9. Failure paths

| # | Failure | What happens | Test |
|---|---|---|---|
| F1 | The rule list does not compile | nothing loads; the grant fails to install, as now | `testFailedFirstInstallLeavesTheBrowserClosed` (kept) |
| F2 | A public address redirects to localhost, an IP or a port, for a subresource | the redirect target is not contacted | `testSubresourceRedirectToAClosedAddressBlocked` |
| F3 | The same for the main frame with the owner's wheel | blocked page | `testOwnerRedirectToAClosedAddressBlocked` |
| F4 | The wheel returns while a foreign page is loading | the load stops, "This page is closed" | `testGiveBackStopsAForeignLoadOnItsWay` |
| F5 | A foreign page commits after the return | refused at response or commit; never shown | `testLateForeignCommitIsRefused` |
| F6 | The page's process dies on a foreign page, owner's wheel | reloads the last granted page once, as now; never the foreign one | `testCrashOnAForeignPageReloadsTheGrantedOne` |
| F7 | The process dies with a popup open | the popup closes, then F6 | `testCrashClosesThePopup` |
| F8 | The page closes or replaces its popup | the old view is removed; its late callbacks do nothing | `testReplacedPopupIsForgotten` |
| F9 | Stop, the switch, a new grant or the window closing while a popup is open | the popup closes with the browser | `testStopClosesThePopup` |
| F10 | The agent's process exits, or its CLI times out, while the question is open | the question is withdrawn; a later click runs nothing | `testQuestionWithdrawnWhenClientLeaves` |
| F11 | Stop, the switch, a new grant, a second crash or a sign-in while the question is open | withdrawn, the call answers with the reason | `testQuestionWithdrawnByEachEnd` |
| F12 | The page goes to another host between Run once and the turn | refused, not run | `testRunOnceOnAnotherPageRunsNothing` |
| F13 | The app quits while the question is open | the socket closes; the CLI reports `closed`; the audit row ends as unknown, as for any running call | `TestEvalAppQuitDuringQuestion` (Go) |
| F14 | The app restarts | nothing of the question, the popup or foreign cookies survives: all are in memory | `testRestartKeepsNothingOfASignin` |
| F15 | A frame moves while the picture is taken | the call fails and says to take it again | `testScreenshotRefusedWhenFramesMove` |
| F16 | An old CLI (wire version 1) calls `eval`, or any verb, on a new app | refused at hello (`bad_hello`): no question, no script | `testBadHellos`, `TestBrowserWire_VersionOfTheEvalQuestion` |
| F17 | The owner takes the wheel between Run once and the turn | `owner_wheel`, not run | `testAllowedEvalRefusedUnderTheOwnersWheel` |
| F18 | The owner takes the wheel after a script ran | the page stays, the click and typed text too; the panel warns | `testTakeAfterAScriptKeepsThePage`, `testPanelWarnsOfAScriptUntilANewDocument` |
| F19 | The owner takes the wheel while the question is open | Run once is disabled with the reason until Give back | `testRunOnceWaitsForGiveBack` |
| F20 | The page goes to another host while the question is open | the question is withdrawn at once | `testQuestionWithdrawnWhenThePageLeavesItsHost` |

## 10. Writers and races

| Data | Writers | Who wins |
|---|---|---|
| Who has the wheel | the owner's input, Give back, sign-in end, the timer | main actor, in order of arrival; the owner's input always takes it |
| The page shown | the agent's `open`/`act`, the owner's navigation, the page's script, wheel return, crash reload | the wheel at the moment of each check (§3); wheel return beats a load in flight (F4, F5) |
| The popup | the page under the owner's gesture, `window.close()`, Close, wheel return, the end of the browser | the end of the browser, then wheel return, then the newest popup |
| The question's answer | the owner, the timer, withdrawal | the first; one resolved value |
| The queue place of an allowed `eval` | commands of the session | order of arrival after **Run once**; `testAllowedEvalTakesItsPlaceInTheQueue` |
| `browser_grants` | the CLI (request, answer), the app (end) | unchanged; an end always wins; one writer fewer (`allowSignin`) |
| `browser_audit` | the CLI, one row per call | unchanged; the app no longer writes `owner_allow` |
| The cookie store | the page, foreign frames, the import, the sign-in | WebKit, last write per cookie; the import stays limited to granted hosts |

## 11. Guard tests and their fate

Grepped in `docs/inventory/agent-browser.md`, `Tests/AgentBrowser`, `internal/agentbrowser`, `internal/browserwire`, `cmd`. In the conversation the owner agreed to weaken BROWSER-02 only. The changes to BROWSER-07 and the two BROWSER-03 guards are asked for here for the first time: **approving this spec is the consent to this exact list**, and no guard is touched before it. Any guard not named here must pass unchanged.

**BROWSER-02, stay green unchanged:** `TestBROWSER02_DomainAllowed`, `TestBROWSER02_IPLiteralsRefused`, testNavigateOutsideRefused, testOtherPortRefused, testRedirectOutsideBlocked, testJSLocationOutsideBlocked, testMetaRefreshOutsideBlocked, testFormPostOutsideBlocked, testNonHTTPSchemeRefused, testBlockedPageShowsTheHostAsText, testRulesRefuseADomainNoHostMatches, testPopupNeverOpensWindow, testPopupOutsideRefused, testDownloadRefused, testSideDoorsAreClosed, testNothingLoadsBeforeAGrant, testFailedFirstInstallLeavesTheBrowserClosed, testReplacementTakesTheNewDomains, testCrashOnceReloads, testOpenRefusesARedirectToAnotherHost, testClickFollowsALink, testActThatEndsOnASigninPageTellsNothingOfIt, testOpenThatEndsOnASigninPageTellsNothingOfIt. All of them run with the agent's wheel. The last two may need their set-up moved from an allowed sign-in host to a foreign one; their assertions stay.

**BROWSER-02, fail and are rewritten:**

| Guard | Fails because | Becomes |
|---|---|---|
| testOwnerClickOutsideBlocked | it takes a click for enough | the same click with the agent's wheel is blocked; with the owner's wheel it opens |
| testFrameOutsideBlocked | foreign frames load | a foreign frame loads and the agent does not see into it; a closed one is not contacted |
| testSubresourceOutsideBlocked | foreign subresources load | public ones load; localhost, IP and other ports are not contacted |
| testMediaPlaylistOutsideBlocked | a foreign playlist entry loads on macOS 27 | the entry points at a closed address and is not contacted |
| testRuleListCompiledFromDatabaseNotSocket | its image part | the navigation part stays; the image part uses an intranet name that only the grant opens |
| testRulesAloneStopEveryPath | rules alone let foreign documents in | rules alone stop every path to a closed address |
| testCrashReloadsInsideTheBoundary | its image is of a public site, which loads | the image comes from a closed address instead of a public one, every assertion kept (owner's answer, ask #2867) |
| testAllowRefusesIPLiteral | Allow is gone | testOwnerCannotOpenAnIPLiteral |
| testAgentOpenOfSigninHostRefused | sign-in hosts are gone | testAgentOpenOfAForeignHostRefusedDuringSignin |
| testSigninHostClosedWhenWheelReturns | the same | testForeignPageClosedWhenWheelReturns |

**BROWSER-03:** testAllowIsKeptAndAudited and testFailedAuditKeepsNothing test a write that no longer exists: removed. The contract's sentence about the `owner_allow` row goes too, with a line in the change log. The rule "one row per call" does not change; `testRefusedEvalWritesOneFailedRow` is added.

**BROWSER-07** ("Allow for sign-in never overrides the owner") loses its subject. It becomes **"Nothing the owner did not choose happens on their page"**: an answer or a click that comes late starts nothing. Its 15 guards:

| Guard | Fate |
|---|---|
| testAllowDoesNotTakeTheOwnerBackFromALink, testAllowDoesNotTakeTheOwnerBack, testAllowDoesNotTakeTheOwnerBackFromAPartOfThePage, testSigninSentToANewHostIsOffered, testAllowGoesOnAfterThePageStartsAnew, testStopDuringAllowAllowsNothing, testAllowOnAnEndedGrantTellsWhy, testLoginSentToAnotherHostIsBlockedAndOffered, testPageOfALoginOffersNothing | removed: no Allow |
| testAllowLoadsNothingOnceTheAgentHasTheWheel | testLateForeignCommitIsRefused |
| testAllowLoadsNothingAfterDone, testAllowLoadsNothingAfterDoneAndTakeOver | testNothingForeignLoadsAfterDone, also after a new take |
| testTakeOverAfterASigninOpensNothingOfItsOffer | testTakeOverAfterASigninShowsNoForeignPage |
| testTypedAddressOutsideTheGrantIsOffered | testTypedForeignAddressOpensForTheOwner |
| testTypedAddressThatCannotBeAllowedIsBlocked | testTypedClosedAddressIsBlocked |

New guards of BROWSER-07: testQuestionWithdrawnByEachEnd, testRunOnceOnAnotherPageRunsNothing, testGiveBackStopsAForeignLoadOnItsWay, testPopupOnlyFromTheOwnersGesture.

**BROWSER-01, 04, 05, 06** stay. BROWSER-04 gains testNoSocketCommandAnswersTheScriptQuestion.

**Not guards, but affected.** Removed with Allow: `BrowserBoundaryAllowTests` (all), `BrowserCommandBlockedTests` (all), the Allow tests of `BrowserWheelRaceTests`, `BrowserPanelModelTests` and `BrowserBoundarySigninTests`, `testSigninDomainsOnlyOnAGrantedLiveRow` (becomes a check that nothing writes the column), the late `signin_domains` write in `BrowserHostLateWriteTests`. Rewritten from "sign-in host" to "foreign page": `BrowserBoundaryCloseTests`, `BrowserBoundaryRevivalTests`, the host tests of `BrowserWheelTests`, testDialogOfASigninFrameIsDropped, testGrantLine, testTakeEndsThePageOfAScriptFirst (becomes testLoginOpenEndsThePageOfAScriptFirst, next to testTakeAfterAScriptKeepsThePage), testCommandThatWaitsItsTurnDoesNotRunUnderANewGrant (its `eval` waits as an allowed one; the assertion stays), testDelegateAloneStopsDocumentsOnly, testNoRuleListStaysOnDisk. Every test that calls `eval` gets a fixture that answers **Run once**; their assertions stay. The plan checks each removed test for a promise other than Allow and keeps that promise in a rewritten one. Go: the `blocked` cases of `client_test.go`, `wire_test.go` and its fixture `response_open_blocked.jsonl` are removed.

## 12. Docs

- `docs/inventory/agent-browser.md`: BROWSER-02, BROWSER-03 (no `owner_allow` row) and BROWSER-07 texts, guard lists, change log.
- `docs/features/agent-browser.md` and its summary in `docs/features/README.md`.
- `docs/guide/features/workbench/agent-browser.md`: what loads, sign-in windows, the script question, the limits of §2, §4 (dialogs) and D6, a page a script ran in (§3), and that a sign-in provider may refuse an embedded browser (§14).
- `watchtower-browser` skill (source in `internal/devpack/`): no `Blocked:` line; `eval` asks the owner and can take 90 seconds, so prefer `read`; `eval` answers `owner_wheel` at once while the owner has the wheel, not only during a sign-in, so do not retry it in a loop; frames of other sites; grey parts of a screenshot.

## 13. Promises → tasks → tests

| Promise | Task | Tests |
|---|---|---|
| A page loads what it needs from public sites (D1) | T1 rules and `BrowserAddress` | testSubresourceOutsideBlocked and testFrameOutsideBlocked (rewritten), testRulesAndAddressAgree |
| Local addresses, IPs, ports stay closed to everyone (D4) | T1 | testRulesAloneStopEveryPath (rewritten), testRulesAndAddressAgree, F2, F3 |
| An intranet site works once granted | T1 | testRuleListCompiledFromDatabaseNotSocket (rewritten) |
| The owner goes anywhere public, without prompts (D3, D7) | T2 navigation by wheel, Allow removed | F18, testLoginOpenEndsThePageOfAScriptFirst, testOwnerClickOutsideBlocked (rewritten), testTypedForeignAddressOpensForTheOwner |
| The agent never leaves the grant (D2) | T2 | the unchanged guards of §11, testAgentOpenOfAForeignHostRefusedDuringSignin |
| A foreign page closes when the wheel returns (D3) | T2 | F4, F5, F6, testForeignPageClosedWhenWheelReturns, testNoAutoReturnOnAForeignPage, testRestartKeepsNothingOfASignin (F14) |
| The agent cannot read or touch a foreign frame (D2) | T3 outline, acts, dialogs, `blocked` removed | testForeignFrameShownByHostOnly, testClickIntoAForeignFrameRefused, testKeyIntoAForeignFrameRefused, testDialogOfAForeignFrameIsDropped |
| A foreign frame is not in a screenshot (D2) | T4 screenshot mask | testScreenshotPaintsForeignFramesGrey, F15 |
| Sign-in windows work (D7) | T5 popup | testPopupReportsToItsOpener, testPopupOnlyFromTheOwnersGesture, testNoAutoReturnWithAPopup, testCommandsNeverSeeThePopup, F7, F8, F9 |
| `eval` runs only after the owner's yes (D5, D8) | T6 question in engine and wire | testEvalRunsNothingBeforeTheAnswer, testEvalNoAnswerIsNo, testSecondEvalRefusedWhileAsked, `TestEvalClientWaitsForTheOwner` (Go), testRefusedEvalWritesOneFailedRow, testAllowedEvalTakesItsPlaceInTheQueue, testNoSocketCommandAnswersTheScriptQuestion, testEvalRefusalCodes, F10–F13, F17, F20 |
| The owner sees the whole script (D8) | T7 panel | testQuestionWarnsWhatAScriptCanSend, testQuestionShowsHiddenCharacters, testLongScriptRefused, testChipDotWhileAsked, F19 |
| The panel says what the agent works on | T7 | testGrantLine (rewritten), testForeignPageStatusLine, testPanelWarnsOfAScriptUntilANewDocument, `make desktop-shots` against the mockup |
| Nothing writes sign-in hosts any more | T2 | testNothingWritesSigninDomains |
| The docs, skill and inventory match | T8 | `go test ./docs/guide ./internal/devpack`, the inventory check |
| Real captchas and "Sign in with Google" are not stopped by our boundary | T9 live check | §14 |

Order: T1 → T2 → (T3, T5, T6 in parallel) → T4 after T3, T7 after T5 and T6 → T8 → T9. The work goes to `main` as one PR: T1 alone would open pages before the agent is kept out of foreign frames.

Tests wait on events and a test clock, never on real time.

## 14. Live check before the PR (T9)

Fixture pages prove the rules, not the real web. The author runs a debug build with its own empty database, never the installed app's data, and records the result in the PR:

1. The public demo pages of reCAPTCHA, hCaptcha and Turnstile draw their widget.
2. The Cloudflare sign-in page draws whole, and "Sign in with Google" opens Google's page in the popup or in the view.
3. Google's page takes an e-mail address without an "unsupported browser" refusal. No real account is used, so the check stops there and the PR says so.

**Not promised:** Google's policy forbids sign-in from embedded web views and may refuse at any step, whatever we load; a captcha may also judge the browser a robot. Our boundary cannot fix that, and this work does not disguise the browser as another one. **Steps 1 and 2 are a gate.** If a widget does not draw or the Cloudflare page is not whole, no PR is opened: the author finds the cause first. A cause in our rules, navigation or popup is fixed, with a fixture test that reproduces it, and the check runs again. A cause outside our code (the provider rejects the browser, or a switch of `BrowserLockdown` would have to go) goes to the owner as an ask, and the PR waits for the answer.

**Step 3 is not a gate.** If step 3 ends in a refusal, the owner hears it with the result, and imported Chrome cookies (#3419) stay the way in.
