# Agent Browser: Open Pages, Closed Agent — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. In this repo implementers are the `implementer` agent; each task runs only the checks it names; the full gate runs once, before the PR.

**Goal:** A page in the agent browser loads what it needs from any public site and the owner can sign in anywhere, while the agent stays inside its grant.

**Architecture:** One content rule list per grant blocks closed addresses only. `BrowserBoundary` decides every navigation by who holds the wheel, and closes a foreign page when the wheel returns. The outline, the acts and the screenshot keep the agent out of foreign frames; sign-in windows are child views over the page; `eval` waits for the owner's answer in the panel.

**Tech Stack:** Swift 5.10, WebKit (`WKWebView`, `WKContentRuleList`), SwiftUI, XCTest; Go 1.26 for the CLI side and the wire.

**Spec:** [docs/superpowers/specs/2026-12-21-agent-browser-open-page-boundary-design.md](../specs/2026-12-21-agent-browser-open-page-boundary-design.md) (approved, ask #2861)

## Global Constraints

- Branch `feature/agent-browser-open-page` from `origin/main`, after the cookies PR (#3419, #3420) is merged. One PR into `main`.
- **Guards:** only the guards listed in spec §11 may change, and only as that table says. Any other `testBROWSER…`/listed guard that fails means the code is wrong. If one cannot stay, stop and ask the owner.
- No new wire code, no migration, no new CLI verb. Every refusal of `eval` carries `notRun: true`.
- User-facing texts are copied from the spec word for word.
- Tests wait on events (`eventually`, `BrowserGate`) and a test clock, never on real time.
- Swift paths below are under `WatchtowerDesktop/`; `AB/` = `Sources/Services/AgentBrowser/`, `V/` = `Sources/Views/AgentBrowser/`, `T/` = `Tests/AgentBrowser/`.
- Checks of a Swift task: `make test-swift FILTER='<classes>'`, then `make lint-swift`. Of a Go task: `go test ./<pkg>`, then `make lint-diff`.
- Every test below is written first and seen to fail for the stated reason. A test that passes at once is wrong or is a kept guard; say which.
- Commit messages: `feat(agent-browser): …`, in English, with the attribution line.

## Review Focus

Inputs the spec implies and no test in its §13 covers, most likely first. Each has its test in the task named.

1. **A single-page site changes its address while the question is open** (`pushState`, `#hash`, another path of the same host): the question stays and Run once works. → T6 `testQuestionStaysOnASameHostChange`
2. **A sign-in window opens as `about:blank` and is then sent to its address by script:** a foreign address loads, a closed one does not. → T5 `testBlankPopupGoesOnlyToOpenAddresses`
3. **Going back after the wheel returned:** a script's `history.back()` under the agent's wheel does not reach a foreign page; the owner's Back takes the wheel and may. → T2 `testOnlyTheOwnersBackReachesAForeignPage`
4. **A granted site shown inside a foreign frame of the page** (clickjacking): it is not read and not acted on. → T3 `testGrantedFrameInsideAForeignOneIsNotRead`
5. **International names, a trailing dot, upper case, a sign-in part in the address** (`https://пример.рф/`, `https://Example.COM./`, `https://example.com@10.0.0.1/`): the rule list and the navigation check agree. → T1 `testRulesAndAddressAgree`

## Tasks and lanes

| Task | Depends on | Model | Lane |
|---|---|---|---|
| 1. Rules and public addresses | none | opus | A |
| 2. Navigation by the wheel, Allow removed | 1 | opus | A |
| 3. Foreign frames: outline, acts, dialogs, no `blocked` | 2 | opus | A |
| 4. Screenshot mask | 3 | opus | A |
| 5. Sign-in popup | 2 | opus | B |
| 6. `eval` question: engine and wire | 2 | opus | C |
| 7. Panel: popup, question, texts | 5, 6 | sonnet | A |
| 8. Docs, skill, inventory | 4, 7 | sonnet | A |
| 9. Review, gate, live check | 8 | controller | A |

Lanes B and C are own worktrees; the controller merges them into the feature branch before T7. Shared files: T3 and T6 both edit `BrowserCommands.swift`, `client.go` and their tests (T6 touches only `eval`); T3 and T5 both edit `BrowserBoundary.swift` (T3 only `note(...)` of dialogs, T5 only `createWebViewWith` and new code in `BrowserPopup.swift`); T5 and T6 both edit `BrowserInstance.swift` (each adds its property and its own line in `ended(_:)` of T2). At the merge the controller keeps both lines; `testEveryEndReachesPopupAndQuestion` (T7, first step) fails when one is lost. Between T1 and T3 the branch opens foreign frames before the agent's acts are kept out of them; nothing leaves the branch in that state.

---

### Task 1: Rules and public addresses

**Files:**
- Create: `AB/BrowserAddress.swift`, `T/BrowserAddressTests.swift`
- Modify: `AB/BrowserRules.swift` (`json`), `AB/BrowserBoundary.swift` (`allows`, for a frame inside the page only)
- Test: `T/BrowserBoundaryTests.swift`

**Interfaces:**
- Produces: `enum BrowserAddress { static func isPublic(_ url: URL) -> Bool }`. True for `http`, `https`, `ws`, `wss`, the default port, a host with a dot whose last label starts with a letter and which does not end in `localhost`, `local`, `internal`, `lan`, `home` or `home.arpa`. `BrowserRules.json(_:blockMedia:)` keeps its signature.

- [ ] **Step 1: Write `testRulesAndAddressAgree`.** A table of `(address, isPublic)`. For each row assert `BrowserAddress.isPublic`, and assert that a page under `BrowserRules.compile(…, [])` reaches (or does not reach) the address through the test proxy. A row that WebKit cannot send through the proxy (`ws`) is checked with the filters of `json` run by `NSRegularExpression`.

| Public | Closed |
|---|---|
| `https://example.net/`, `http://cdn.example.net/a?b=c`, `wss://live.example.net/` | `http://localhost/`, `http://a.localhost/`, `http://nas/` |
| `https://example.net:443/`, `http://example.net:80/` | `https://example.net:8443/`, `http://example.net:22/` |
| `https://Example.NET./`, `https://xn--e1afmkfd.xn--p1ai/`, `https://пример.рф/` | `http://127.0.0.1/`, `http://127.0.0.1./`, `http://0x7f.1/`, `http://2130706433/`, `http://[::1]/` |
| `https://user:pw@example.net/`, `https://10.0.0.1:80@example.net/` | `https://example.com@10.0.0.1/`, `http://printer.local/`, `http://wiki.corp.internal/`, `http://a.lan/`, `http://a.home/`, `http://a.home.arpa/` |
| `https://localhost.example.net/`, `https://internal.example.net/` | `ftp://example.net/`, `file:///etc/hosts` |

- [ ] **Step 2: Rewrite the guards as spec §11 says:** `testSubresourceOutsideBlocked` (script, style, image, `fetch` and WebSocket of a foreign host load; `localhost`, an IP and port 8443 are not contacted), `testFrameOutsideBlocked` (`cdn.example.net` frame loads, the outline does not hold its text; a frame of `http://127.0.0.1/` is not contacted), `testMediaPlaylistOutsideBlocked`, `testRuleListCompiledFromDatabaseNotSocket` (image on `wiki.corp.internal`: loads when the database grants it, not when only the socket names it), `testRulesAloneStopEveryPath` (each path of the old test, to a closed address). Add `testSubresourceRedirectToAClosedAddressBlocked` (F2): a public image answers 302 to `http://127.0.0.1/`, to `http://localhost/` and to port 8443; none is contacted. `testDelegateAloneStopsDocumentsOnly` moves to closed addresses: the delegate alone stops a closed document, not a closed image.
- [ ] **Step 3: Run** `make test-swift FILTER='BrowserAddressTests|BrowserBoundaryTests'`. Expected: the new test does not compile until `BrowserAddress` exists; the rewritten ones fail because public hosts are not contacted.
- [ ] **Step 4: Implement.** Order of the rules in `json`, each `ignore-previous-rules` unless said:
  1. `.*` block
  2. `^https?://([^/?#@]*@)?([^/?#@:]+\.)+[a-z][^/?#@:.]*\.?/`, and the same with `^wss?://`
  3. block, for each closed name: `^[a-z]+://([^/?#@]*@)?([^/?#@:]+\.)?<name>\.?[:/]`
  4. the granted domains, 5. `data:`, `blob:`, `about:`, 6. the media block, all as now

  WebKit's filter language has no `|` and no `{n}`. `allows` lets a frame inside the page go to a granted or public address, for any wheel.
- [ ] **Step 5: Run the same command.** Expected: PASS, with `testRulesRefuseADomainNoHostMatches` and `testSideDoorsAreClosed` unchanged.
- [ ] **Step 6: Commit** `feat(agent-browser): a page loads from any public site`.

### Task 2: Navigation by the wheel, Allow removed

**Files:**
- Modify: `AB/BrowserBoundary.swift`, `AB/BrowserInstance.swift`, `AB/BrowserWheel.swift`, `AB/BrowserSignin.swift`, `AB/BrowserCommands.swift` (callers of `load`), `AB/BrowserHost.swift`, `AB/BrowserGrantStore.swift` (delete `allowSignin`), `V/BrowserPanelModel.swift` and `V/BrowserPanelView.swift`, `V/BrowserPanelCenter.swift`, `V/BrowserChip.swift` (remove the prompt, add `closed`), `internal/db/schema.sql` (comments), `Sources/Resources/AgentBrowser/blocked.html`
- Create: `Sources/Resources/AgentBrowser/closed.html`
- Delete: `T/BrowserBoundaryAllowTests.swift`
- Test: `T/BrowserBoundary{,Signin,Close,Revival}Tests.swift`, `T/BrowserWheel{,Race}Tests.swift`, `T/BrowserPanelModelTests.swift`, `T/BrowserHost{Sweep,LateWrite}Tests.swift`, `T/BrowserInstanceLifecycleTests.swift`; the names removed here are also used in `T/BrowserBoundaryFixture.swift`, `T/BrowserCommand{Guard,Failure}Tests.swift` and `Tests/DesignShots/DesignShotFixtures+AgentBrowser.swift`

**Interfaces:**
- Consumes: `BrowserAddress.isPublic(_:)`.
- Produces, on `BrowserBoundary`:
  - `var ownerMayRoam: Bool` — the owner has the wheel or a sign-in is open
  - `func isForeign(_ url: URL?) -> Bool` — public and not granted
  - `func mayLoad(_ url: URL, inMainFrame: Bool) -> Bool` — the table of spec §3, and false for a foreign main page while `canCloseSites` is false
  - `var canCloseSites: Bool` — `canEndPage && !BrowserLockdown.keepsPages(…)`, the check `openSignin` makes today: this WebKit can end a page's process, and keeps no page for going back
  - `func load(_ url: URL) -> Int` (no `Starter`)
  - `func wheelReturned()` — steps 2 and 3 of spec §3.1, synchronous on the main actor
  - `var scriptRan: Bool` (was `isAgentTouched`), read by T7
- Produces, on `BrowserInstance`: `enum End { case closed, newGrant, crash, signinOpened, ownersTurnOver }` and `func ended(_ end: End)`, the one place every such path calls, before anything else it does. T2 moves nothing into it but the call to `wheelReturned()` for `ownersTurnOver`; T5 and T6 each add one line to it, so neither edits the paths themselves.

| `End` | Comes from | Foreign page (T2) | Popup (T5) | Question (T6) |
|---|---|---|---|---|
| `closed` | Stop, the switch, the window closing, a second crash | goes with the browser | closed | withdrawn |
| `newGrant` | a new grant | as `testReplacementTakesTheNewDomains` | closed | withdrawn |
| `crash` | the first crash, after which the page is reloaded | F6 | closed (F7) | **stays**: spec F11 names the second crash only |
| `signinOpened` | `login_open` | — | cannot be open | withdrawn |
| `ownersTurnOver` | the wheel's return with no open sign-in; the end of a sign-in | closed | closed | stays |

- `BrowserBoundaryApplying.apply(domains: [String]) async throws`; `prepare` unchanged.
- `BrowserWheel.isOnForeignPage: () -> Bool` (was `isOnSigninHost`).
- `BrowserPanelModel.State.closed(host: String)`; `signinPrompt`, `Offer`, `Asking`, `standingOffer`, `allow()`, `notNow()` gone.
- Removed: `Starter`, `openSignin`, `closeSignin`, `generation`, `opening`, `signinHosts`, `allowSignin`, `offeredURL`, `dropSigninOffer`, `openOffered`, `isOnSigninHost`.

- [ ] **Step 1: Write the new tests.** Foreign = `accounts.example.net`, granted = `allowed.example.com`.
  - `testOwnerClickOutsideBlocked` (rewritten), `testTypedForeignAddressOpensForTheOwner`, `testTypedClosedAddressIsBlocked`, `testOwnerCannotOpenAnIPLiteral`: the page shown, and `assertNotContacted` for each closed host. The blocked page holds "This browser opens public sites only: no addresses on this Mac or your network, no other ports."
  - `testOwnerRedirectToAClosedAddressBlocked` (F3).
  - `testAgentOpenOfAForeignHostRefusedDuringSignin`: code `outside_grant`, host not contacted.
  - `testForeignPageClosedWhenWheelReturns`: for Give back, Done, Cancel and the timer: the view shows "This page is closed. The agent works only on allowed.example.com, so accounts.example.net was closed when you gave the browser back.", and the next queued `read` returns nothing of the foreign page.
  - `testSigninEndsWithoutATouch`: the sign-in redirects by itself to the foreign host and the owner never touches the page, so the agent holds the wheel all the time. Done, Cancel, `login_state` with `clear`, and the answer "the cookies … are too large to save" each close the foreign page, one shown and one on its way. `clear` while the owner has the wheel closes nothing until Give back.
  - `testGiveBackStopsAForeignLoadOnItsWay` (F4) and `testLateForeignCommitIsRefused` (F5): hold the response with a `BrowserGate`, return the wheel, open the gate; the foreign page never commits.
  - `testNoForeignPageOpensWithoutTheWayToEndIt` (replaces `testNoSigninOpensWithoutTheWayToEndAPage`; same set-up, `endPage: NSSelectorFromString("_notThere")`; run a second time with the page cache on). A typed foreign address, a click, a redirect of a sign-in and Back each show the blocked page with "This macOS does not let Watchtower close pages of other sites, so this browser opens only the sites the agent works on.", and `assertNotContacted` for the host. Then Give back, Done and `forgetSignin` each return with no crash, and a granted page still opens for the owner and for the agent.
  - `testNothingForeignLoadsAfterDone` (also after a new take), `testTakeOverAfterASigninShowsNoForeignPage`.
  - `testCrashOnAForeignPageReloadsTheGrantedOne` (F6), `testNoAutoReturnOnAForeignPage` (test clock 121 s), `testRestartKeepsNothingOfASignin` (F14; replaces `testRestartKeepsNoSigninHost`).
  - `testTakeAfterAScriptKeepsThePage` (F18): typed text and the document survive the take. `testLoginOpenEndsThePageOfAScriptFirst`.
  - `testOnlyTheOwnersBackReachesAForeignPage` (Review Focus 3). The history is granted A, foreign F1, foreign F2, and the wheel returns on F2. (a) A stays in the history when the process ends, and the closed page itself is no entry, so the panel's Back opens F1: `BrowserPanelModel.back()` takes the wheel first, as today, and the owner may be there. (b) Give back on F1 closes it again; a granted page opened then, whose script calls `history.back()` under the agent's wheel, does not contact F1.
  - `testNothingWritesSigninDomains` (replaces `testSigninDomainsOnlyOnAGrantedLiveRow`): a full sign-in over a foreign host leaves `signin_domains` as it was and writes no `owner_allow` row.
- [ ] **Step 2: Remove or rewrite the old tests** by the table below. Record in the commit message any promise you find that the table misses.

| Old test | Its promise besides Allow | Kept in |
|---|---|---|
| `testNoSigninOpensWithoutTheWayToEndAPage` | nothing opens that cannot be closed again | new `testNoForeignPageOpensWithoutTheWayToEndIt` |
| `testSecondAllowWhileOpenKeepsTheRules`, `testRepeatedOpeningKeepsTheRules`, `testTwoAllowsResumedInReverseOrderKeepBoth`, `testAllowDuringTheFirstOpeningIsNotLost`, `testAllowAfterTheWheelReturnedOpensNothing`, `testOvertakenOpeningIsNoFailure`, `testAllowThatOpensClearsTheFailure`, `testFailedOpeningLeavesItClosed`, `testClosingOvertakesOpening` | none: there is no second list to swap | — |
| `testAllowOvertakenByANewGrantThrows`, `testReplacementOvertakesOpening`, `testAllowThatWaitsForANewGrantThrows` | a new grant wins over older work | kept guard `testReplacementTakesTheNewDomains`; extend it with a foreign load in flight |
| `testAllowOvertakenByACloseThrows`, `testCloseOvertakesOpening`, `testAllowThatWaitsItsTurnHearsOfTheClose` | a close wins over work in flight | new `testCloseStopsAForeignLoadOnItsWay` |
| `testClosingOvertakesAnAllowDuringTheFirstOpening`, `testSigninEndedDuringAnAllowKeepsTheHostClosed`, `testAllowWhoseTurnComesTooLateOpensNothing` | nothing foreign opens after the wheel is back | F4, F5, `testNothingForeignLoadsAfterDone` |
| `testAllowDuringARunningActWaitsForItsEnd`, `testAllowDuringALoginOpenFinishes` | the owner's move does not cut a running command | new `testOwnerNavigationDuringARunningActEndsItAsNow`: the act answers as it does today when the owner takes the wheel |
| `testOneGestureGivesOneOffer`, `testRedirectUnderWayGivesNoSecondOffer`, `testOwnerRedirectOffersAllow`, `testAgentRedirectNeverOffers`, `testScriptNavigationUnderOwnerWheelNeverOffers`, `testHostsThatCannotBeAllowedAreNotOffered`, `testUnknownRedirectOfTheAgentStaysTheAgents` | a redirect of the agent's load to a foreign host is refused | kept guard `testRedirectOutsideBlocked` |
| `testOfferFromAPopupKeepsItsAddress`, `testOwnerPopupOffersAllow` | the popup path | T5 |
| `testAllowInAChatNamesTheChat`, `testAllowAfterTheGrantEndedKeepsNothing`, `testAllowByACancelledCallerIsKept`, `testAllowIsKeptAndAudited`, `testFailedAuditKeepsNothing` | a database write that is gone | `testNothingWritesSigninDomains` |
| `testSigninPromptAllowAndNotNow`, `testReloadKeepsWhoSentTheOwner`, `testTakeOverOpensAnOfferOfNoSignin` | reload keeps the owner's page | new `testReloadOfAForeignPageStaysForTheOwner` |
| `testClosingStopsWhatIsOnItsWay`, `testSigninHostLoadsForTheOwnerWhileOpen`, `testApplyTakesOnlyTheDomainsInForce` | stay | rewritten to a foreign page / to `apply(domains:)` |

  `testNoRuleListStaysOnDisk` keeps its assertion with one list per grant. The set-up of `testOpenThatEndsOnASigninPageTellsNothingOfIt` and `testActThatEndsOnASigninPageTellsNothingOfIt` may move to a foreign host; their assertions stay. The BROWSER-07 guards of spec §11 are not repeated here; their fate is that table.
- [ ] **Step 3: Run** `make test-swift FILTER='BrowserBoundary.*|BrowserWheel.*|BrowserPanelModelTests|BrowserHost.*|BrowserInstanceLifecycleTests|BrowserCommand.*'`. Expected: the new tests fail; no kept guard does.
- [ ] **Step 4: Implement.** The three checks (action, response, commit) all call `mayLoad` and read the wheel at that moment. `wheelReturned()` runs through `ended(.ownersTurnOver)`, which has three callers, each synchronous on the main actor, before the queue is let go:
  - `ownerGaveBack()`, when no sign-in is open (as `closeSigninHosts()` now);
  - `endSignin(_:)`, after the state is set: with the owner's wheel through `wheel.giveBack()`, with the agent's wheel directly, because `giveBack()` then returns at once and calls nobody;
  - `forgetSignin()`, with the agent's wheel only, as now.

  **A WebKit without the private way to end a page.** `mayLoad` refuses the foreign main page before any request, so there is never one to close. Nothing else changes: granted pages and foreign frames load, and `login_open` on a granted host works as long as the sign-in stays on granted hosts. `endPage(of:)` itself also checks `canEndPage` and only stops the load where it is false, so no path can send a selector that is not there.

  `wheelReturned()` ends the process with the existing `endPage(of:)`, then shows `closed.html`; both page files put the host in as text. `lastAllowedURL` takes granted pages only. Back and Forward need no code of their own: `back()` calls `ownerPressed()` before `goBack()`, so `mayLoad` already sees the owner's wheel, and a script's move is judged by the wheel of that moment.
- [ ] **Step 5: Run the same command, then** `go test ./internal/db -run 'Schema|Browser'` for the changed comments. Expected: PASS. If the schema golden changed, regenerate it with the `-update` command of `CLAUDE.md`; only comments may differ.
  The panel shots `prompt`, `typed` and `blocked` of `DesignShotFixtures+AgentBrowser.swift` stand on the removed prompt: delete `prompt` and `typed`, and let `blocked` open a closed address. T7 adds the new states. `make desktop-shots` must run at the end of this task.
- [ ] **Step 6: Commit** `feat(agent-browser): the wheel decides where the browser may go`.

### Task 3: Foreign frames

**Files:**
- Modify: `AB/BrowserScripts.swift` (`world`), `Sources/Resources/AgentBrowser/BrowserOutline.js`, `AB/BrowserCommands.swift` (`done`, `focus`, `type`, `open`, `perform`; remove `withBlocked`, `blockedHosts`), `AB/BrowserPageReader.swift`, `AB/BrowserBoundary.swift` (`note`), `internal/agentbrowser/client.go` (remove `place.Blocked`, `maxBlockedHosts`, `blockedLine`)
- Delete: `T/BrowserCommandBlockedTests.swift`, `internal/browserwire/testdata/response_open_blocked.jsonl`
- Test: `T/BrowserCommand{,Guard,Open}Tests.swift`, `T/BrowserWireGoldenTests.swift`, `internal/agentbrowser/client_test.go`, `internal/browserwire/wire_test.go`

**Interfaces:**
- Consumes: `BrowserBoundary.isGranted(_:)`.
- Produces: the JS error `foreign`, from `place`, `focus` and a new export `__wt.keyTarget() -> "ok" | "foreign"`. `done(...)` maps it to `failed`, "that is a frame of another site", `notRun: true` when nothing was sent yet.
- Produces: `BrowserScripts.world` that sees closed shadow roots, and `BrowserPageReader.hasHiddenFrame() async -> Bool`, read by T4.

**Closed shadow roots.** A site can put its frame into a closed shadow root (Turnstile is said to), where an ordinary script finds nothing and says nothing. Checked with a probe on macOS 27: a content world made by `+[WKContentWorld _worldWithConfiguration:]` from a `_WKContentWorldConfiguration` with `allowAccessToClosedShadowRoots = true` sees such a root, its `iframe`, `object` and `embed`, `elementFromPoint` and `activeElement` inside it, also from a user script; an ordinary world sees none of it.
- `BrowserScripts.world` is made that way. The page cannot tell, and the page's own world is not changed.
- WebKit's own header marks both names as there from macOS 15.4, and WebKit 26.4 (the iOS simulator runtime) holds them. The app runs from macOS 14, so the fallback below is for macOS 14.0–15.3.
- **The same world serves `read` and `eval`, so on granted sites the agent also sees what a page keeps in a closed shadow root.** Accepted: the owner granted the site and sees that content on the screen, and a screenshot shows it to the agent today. A closed root is no protection from the browser's user. Nothing changes for foreign sites. Named in the feature note and in the question's guide text.
- Both names are private, so each is checked with `responds(to:)`. Where one is missing, the world is the ordinary one and the agent is kept out by a count: `hasHiddenFrame()` compares the child frames WebKit reports for the granted documents (`_frames:`) with the frame elements the script found in them (those with a `contentWindow`). More frames than elements, or no `_frames:`, means true. Then `read` adds the line `[a frame of another site is hidden on this page]`, and acts and `screenshot` are refused with `failed`, "this page hides a frame of another site: ask the owner to do this step", `notRun: true`. Where the world sees closed roots the count is not used.

- [ ] **Step 1: Write the tests.** The tests of closed roots never skip. CI runs them on macOS 26, the developer's Mac has 27; both must have the private world.
  - `testAgentWorldSeesClosedShadowRoots`: `BrowserScripts.world` is the private one and finds a frame in a closed root. Where the names are missing it **fails** with "this macOS has no world for closed shadow roots", so a macOS that drops them turns CI red and does not pass in silence to the fallback.
  - `testForeignFrameShownByHostOnly`: the outline has the line `[frame of another site: captcha.example.net]`, for a loaded frame and for a failed one, and no text of the frame.
  - `testGrantedFrameInsideAForeignOneIsNotRead` (Review Focus 4): the outline shows the outer host only; no ref of the inner frame exists.
  - `testClickIntoAForeignFrameRefused`: a ref on the frame element, and a granted button that a foreign frame covers. The frame's page records no event.
  - `testKeyIntoAForeignFrameRefused`: focus is in the foreign frame before the call; and it moves there after the second character of `abcd`: two characters arrive, the call fails, the frame records none.
  - `testFrameInAClosedShadowRootIsForeignToo`: a page with a foreign frame in a closed root, and one with such a root inside another. The outline has the host line; a click on the frame, on a granted button it covers, and a key while it has the focus are refused; the frame records nothing.
  - `testHiddenFrameClosesTheActs`: the same page with the ordinary world injected (a test seam of `BrowserScripts`): the outline has the "hidden" line, acts are refused with `notRun`, and the frame records nothing. A page with only visible frames is acted on as usual. Without `_frames:` acts are refused.
  - `testDialogOfAForeignFrameIsDropped` (was `testDialogOfASigninFrameIsDropped`).
  - Go `TestOpenIgnoresBlockedHosts`: a reply with `"blocked":["cdn.example.net"]` prints no `Blocked:` line.
- [ ] **Step 2: Carry over from `BrowserCommandBlockedTests`** what is not about the list, into `BrowserCommandOpenTests`: `testOpenIsRefusedWhenThePageLeavesTheGrantMeanwhile`, `testOpenEndsWhenTheBrowserClosesMeanwhile`, `testOpenWithLittleTimeLeftAnswersInTime`. The "meanwhile" is now the last check before the answer.
- [ ] **Step 3: Run** `make test-swift FILTER='BrowserCommand.*|BrowserWireGoldenTests'` and `go test ./internal/agentbrowser ./internal/browserwire`. Expected: the new tests fail on the old text `[blocked frame: …]` and on clicks that go through.
- [ ] **Step 4: Implement.** The walk over a document visits closed roots and takes `iframe`, `frame`, `object` and `embed` as frames. The hit test goes on through `shadowRoot.elementFromPoint` until the innermost element. `keyTarget` follows `activeElement` through shadow roots and granted frames; it runs before every key of `type` and before a lone key press.
- [ ] **Step 5: Run both commands again.** Expected: PASS. `grep -rn "blockedLine\|response_open_blocked\|__wt.sources" internal WatchtowerDesktop` prints nothing.
- [ ] **Step 6: Commit** `feat(agent-browser): the agent stays out of frames of other sites`.

### Task 4: Screenshot mask

**Files:**
- Create: `AB/BrowserScreenshotMask.swift`, `T/BrowserScreenshotMaskTests.swift`
- Modify: `AB/BrowserCommands.swift` (`screenshot`), `Sources/Resources/AgentBrowser/BrowserOutline.js` (export `closedFrames`)

**Interfaces:**
- Produces: `__wt.closedFrames() -> [[x, y, width, height]]` in viewport points: the visible part of every frame (`iframe`, `frame`, `object`, `embed`) whose `contentDocument` the main script cannot enter. The walk visits closed shadow roots (the world of T3) and goes into every frame it can enter, to any depth, and moves the inner rectangles by the position of the outer frame's content box. When a frame it can enter, or an ancestor of that frame, has a `transform`, `rotate`, `scale`, `zoom` or `perspective`, the outer frame is painted whole if it holds a closed one: no arithmetic on turned pages. `enum BrowserScreenshotMask { static func paint(_ image: NSImage, frames: [CGRect], viewport: CGSize) -> NSImage? }`; nil means the call fails.

- [ ] **Step 1: Write the tests.**
  - `testScreenshotPaintsForeignFramesGrey`: a page with a red foreign frame, a red granted frame of another origin and a red block of its own. Sampled pixels in both frames are grey, in the block red. Also with the page scrolled so that a frame is cut by the edge, and at a 2x scale: no red pixel within the frame's rectangle, its border included.
  - `testScreenshotPaintsAForeignFrameInsideAnOwnOne`: a red foreign frame inside a frame of the page's own site, which has a border and a padding and is scrolled; the same two levels deep; and in an outer frame with `transform: scale(.5)`. No red pixel is left, and the own content beside it stays, except in the scaled frame, which is grey whole.
  - `testScreenshotPaintsAFrameInAClosedShadowRoot`; and, with the ordinary world injected, `testScreenshotRefusedWhenAFrameIsHidden`: refused with the text of T3, no file left.
  - `testScreenshotRefusedWhenFramesMove` (F15): the frame moves between the two reads; the call fails with "the page changed while the picture was taken: take it again" and leaves no file.
- [ ] **Step 2: Run** `make test-swift FILTER='BrowserScreenshotMaskTests|BrowserCommandTests'`. Expected: FAIL, red pixels.
- [ ] **Step 3: Implement.** Refuse when `hasHiddenFrame()`. Read the rectangles, take the snapshot, read them again, compare, paint, then write. Grow each rectangle to whole pixels.
- [ ] **Step 4: Run again.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(agent-browser): frames of other sites are grey in a screenshot`.

### Task 5: Sign-in popup

**Files:**
- Create: `AB/BrowserPopup.swift`, `T/BrowserPopupTests.swift`, `T/Fixtures/popup.html`
- Modify: `AB/BrowserBoundary.swift` (`createWebViewWith`), `AB/BrowserInstance.swift`, `AB/BrowserWebView.swift`

**Interfaces:**
- Consumes: `ownerMayRoam`, `mayLoad(_:inMainFrame:)` (the popup is a main frame, so where `canCloseSites` is false a foreign popup shows the same blocked page), `ownerGestureAt`/`gestureWindow`, `wheelReturned()`.
- Produces: `@MainActor @Observable final class BrowserPopup { let view: WKWebView; var host: String? { get }; func close() }` and `BrowserInstance.popup: BrowserPopup?` (`private(set)`). `BrowserPopup` is the delegate of its own view and asks the same boundary for every decision.

- [ ] **Step 1: Write the tests.**
  - `testPopupReportsToItsOpener`: the owner's click opens a foreign window, which posts a message to `window.opener` and calls `window.close()`. The page gets the message, `popup` is nil, and the page's document is the same one.
  - `testPopupOnlyFromTheOwnersGesture`: no popup for a script without a click, for a click that the agent sends, for a click older than `gestureWindow` (test clock), and with the agent's wheel. A closed address gives none in any case.
  - `testBlankPopupGoesOnlyToOpenAddresses` (Review Focus 2).
  - `testReplacedPopupIsForgotten` (F8): a second window replaces the first; the first one's late `webViewDidClose` and `didFinish` change nothing. A window opened from the popup loads in the popup.
  - `testCrashClosesThePopup` (F7, the first crash too), `testStopClosesThePopup` (F9: Stop, the switch, a new grant, the window closing), `testNoAutoReturnWithAPopup`, and the popup closes before a foreign page does when the wheel returns.
  - `testCommandsNeverSeeThePopup`: during a sign-in `read` answers as it does today and holds no text of the popup; `screenshot` and `eval` answer `owner_wheel`.
  - `testPopupRefusesDownloadsUploadsAndCapture`.
- [ ] **Step 2: Run** `make test-swift FILTER='BrowserPopupTests|BrowserBoundaryTests'`. Expected: FAIL, `popup` is nil.
- [ ] **Step 3: Implement.** The view is made from the configuration WebKit passes in, with nothing added: the rule list and `BrowserLockdown` come with it, which `testBlankPopupGoesOnlyToOpenAddresses` proves. Every callback first checks that its view is the popup of now. `close()` removes the view and never ends the process. `BrowserInstance` answers `isOnForeignPage` with true while a popup is open. The popup's view is a `BrowserWebView`, so its input reaches `ownerPressed`.
- [ ] **Step 4: Run again.** Expected: PASS, with `testPopupNeverOpensWindow` and `testPopupOutsideRefused` unchanged.
- [ ] **Step 5: Commit** `feat(agent-browser): sign-in windows open over the page`.

### Task 6: The `eval` question, engine and wire

**Files:**
- Create: `AB/BrowserQuestion.swift`, `T/BrowserQuestionTests.swift`, `internal/browserwire/testdata/waits.json`
- Modify: `AB/BrowserCommands.swift` (`eval`), `AB/BrowserInstance.swift`, `AB/BrowserHost.swift`, `AB/BrowserWire.swift`, `internal/browserwire/wire.go`, `internal/agentbrowser/client.go` (`eval`), `T/BrowserTestSupport.swift` (a fixture that answers Run once)
- Test: `T/BrowserCommand{,Guard,Failure}Tests.swift`, `T/BrowserWheelRaceTests.swift`, `T/BrowserWireGoldenTests.swift`, `internal/browserwire/{wire,client}_test.go`, `internal/agentbrowser/client_test.go`

**Interfaces:**
- Produces:

```swift
@MainActor @Observable final class BrowserQuestion: Identifiable {
    enum Answer { case runOnce, doNotRun, withdrawn(BrowserWire.Failure) }
    static let scriptLimit = 10_000          // Unicode scalars
    let script: String, host: String, grantID: Int64
    func give(_ answer: Answer)              // the first one wins (OneAnswer)
    func answer() async -> Answer            // .withdrawn when the task is cancelled
}
// BrowserInstance
private(set) var question: BrowserQuestion?
func withdrawQuestion(_ why: BrowserWire.Failure)
// BrowserWire
static let evalWait: Duration = .seconds(90)
```

- Go: `const EvalWait = 90 * time.Second`; `callTimeout(CmdEval)` = `Budget` + `callSlack` + `EvalWait` = 110 s. `waits.json` = `{"eval_wait_seconds": 90}`, read by a Go test and by `BrowserWireGoldenTests`.

- [ ] **Step 1: Write the Swift tests** (test clock; the socket client of `BrowserWorkspace` where the call matters).
  - `testEvalRunsNothingBeforeTheAnswer`; `testEvalNoAnswerIsNo` (still open at 89 s, refused at 90 s); `testSecondEvalRefusedWhileAsked`; `read` answers while the question is open.
  - `testEvalRefusalCodes`: one row per line of the refusal table of spec §6, with code, text and `notRun`.
  - `testLongScriptRefused`: 10,000 scalars are asked, 10,001 are `bad_args` and no question opens; a script of combining marks is counted by scalars.
  - `testAllowedEvalTakesItsPlaceInTheQueue`: a `read` that came before Run once ends first.
  - `testQuestionWithdrawnWhenClientLeaves` (F10), `testQuestionWithdrawnByEachEnd` (F11: `closed` by Stop, the switch and a second crash; `newGrant`; `signinOpened`), `testQuestionStaysAfterTheFirstCrash` (the page is reloaded on its host and Run once runs on it), `testRunOnceOnAnotherPageRunsNothing` (F12), `testAllowedEvalRefusedUnderTheOwnersWheel` (F17), `testQuestionWithdrawnWhenThePageLeavesItsHost` (F20), `testQuestionStaysOnASameHostChange` (Review Focus 1: `pushState`, a hash and another path of the host; Run once then runs).
  - `testNoSocketCommandAnswersTheScriptQuestion`: with a question open, every command name of the wire and an unknown one leave it open.
- [ ] **Step 2: Write the Go tests.** `TestEvalClientWaitsForTheOwner` (`callTimeout` is 110 s for eval, unchanged for the others), `TestEvalAppQuitDuringQuestion` (F13: the socket closes; the CLI reports `closed` and the audit row ends as unknown), `TestRefusedEvalWritesOneFailedRow` (the spec's `testRefusedEvalWritesOneFailedRow`; it is in Go because the CLI writes the row: one row, `ok = 0`, no script text), `TestEvalRefusalIsNotPageText`.
- [ ] **Step 3: Run** `make test-swift FILTER='BrowserQuestionTests|BrowserCommand.*|BrowserWheelRaceTests|BrowserWireGoldenTests'` and `go test ./internal/browserwire ./internal/agentbrowser`. Expected: FAIL to compile, then fail on scripts that run unasked.
- [ ] **Step 4: Implement** in the order of spec §6. The question opens before the call joins the queue; the checks of step 4 of the spec run at its turn. `didCommit` of the main frame withdraws the question when the host differs. The client leaving cancels the call's task, which withdraws. In `client.go`, a `failed` answer with `NotRun` is Watchtower's own words and is not wrapped as page text; what a script threw still is.
- [ ] **Step 5: Give the fixture that answers Run once** to every older test that calls `eval`. Their assertions do not change. In `testCommandThatWaitsItsTurnDoesNotRunUnderANewGrant` the `eval` waits as an allowed one.
- [ ] **Step 6: Run both commands again.** Expected: PASS.
- [ ] **Step 7: Commit** `feat(agent-browser): eval runs only after the owner's Run once`.

### Task 7: The panel

**Files:**
- Create: `V/BrowserPopupView.swift`, `V/BrowserQuestionView.swift`, `T/BrowserQuestionViewTests.swift`
- Modify: `V/BrowserPanelView.swift`, `V/BrowserChip.swift`, `V/BrowserPanelModel.swift`, `Tests/DesignShots/DesignShotFixtures+AgentBrowser.swift` (its `shots` are already in `DesignShotCatalog`)
- Test: `T/BrowserPanelModelTests.swift`

**Interfaces:**
- Consumes: `BrowserInstance.popup`, `BrowserInstance.question`, `BrowserQuestion.give(_:)`, `BrowserBoundary.scriptRan`, `isForeign(_:)`.
- Produces: `BrowserPanelModel.canRunOnce: Bool`, `runOnce()`, `doNotRun()`, `closePopup()`, `statusLines: [String]`; `BrowserQuestionView.visible(_ script: String) -> String`; `BrowserChip.hasQuestion(_:) -> Bool`.

- [ ] **Step 1: Check the merge of lanes B and C first:** `testEveryEndReachesPopupAndQuestion` in `T/BrowserInstanceLifecycleTests.swift`. With a question open and, after a take-over, a popup too: Stop, a new grant and the window closing each end both; the first crash and Give back end the popup and leave the question; a second crash withdraws the question. It must pass before any panel code; then delete the popup's line of `ended(_:)` and the question's line in turn and see it fail. Then write the panel's tests.
  - `testGrantLine` (rewritten): "The agent works on: example.com" and " · cookies: …" as today.
  - `testForeignPageStatusLine`: "You are using the browser · hidden from the agent".
  - `testPanelWarnsOfAScriptUntilANewDocument` (F18): "An agent's script ran on this page · reload it before you type a password", only with the owner's wheel, after the foreign-page line, gone after a reload.
  - `testQuestionWarnsWhatAScriptCanSend`: "A script can send what is on this page to any site."
  - `testQuestionShowsHiddenCharacters`: U+202E becomes `\u{202E}`; also U+200B, U+0000 and U+FEFF; a newline and a tab stay as they are.
  - `testRunOnceWaitsForGiveBack` (F19): disabled with "Give the browser back to run this script"; Do not run works; active after Give back; the 90 seconds go on.
  - `testChipDotWhileAsked`: the dot shows and the panel stays closed.
- [ ] **Step 2: Run** `make test-swift FILTER='BrowserInstanceLifecycleTests|BrowserPanelModelTests|BrowserQuestionViewTests|BrowserSessionPanelTests|BrowserDrawerTests'`. Expected: FAIL.
- [ ] **Step 3: Implement** from the design kit (`Sources/DesignKit/`, `docs/design/desktop-style-guide.md`), to states 1–9 of the mockup (8: Run once waits for Give back; 9: the warning after a script).
- [ ] **Step 4: Run again.** Expected: PASS. Then `make desktop-shots DESKTOP_SHOTS=<dir in the scratchpad>` and compare each state with `docs/design/mockups/agent-browser-open-page/panel.html`, light and dark; fix every difference or name it in the report. Add states 2, 3, 4, 6, 8 and 9 to `AgentBrowserShotFixtures.shots` on sample data before that run; the task's reviewer gets the shots beside the mockup and `docs/design/desktop-style-guide.md`, so the comparison is not the author's alone. The PR text carries the light and dark shots.
- [ ] **Step 5: Commit** `feat(agent-browser): the panel shows the sign-in window and the script question`.

### Task 8: Docs, skill, inventory

**Files:**
- Modify: `docs/inventory/agent-browser.md`, `docs/features/agent-browser.md`, `docs/features/README.md`, `docs/guide/features/workbench/agent-browser.md`, `internal/devpack/workbenchskill/watchtower-browser/SKILL.md`, `cmd/browser.go` and `cmd/browser_verbs.go` (help text of `eval`)
- Add to git: the spec, this plan, `docs/design/mockups/agent-browser-open-page/`

**Interfaces:** none.

- [ ] **Step 1: Write the texts** of spec §12, item by item. Beside spec §12, for the closed shadow roots of T3:
  - Feature note and inventory: the private world, what `read` and `eval` see through it, the count and its refusals on macOS 14.0–15.3.
  - Feature note and inventory also name `canCloseSites`: without it the browser opens granted sites only.
  - Guide, for the owner: "On macOS 15.3 and older the agent cannot act on a page that hides a frame of another site, such as some captchas. It still reads the page and asks you to do that step: take over, do it, give the browser back."
  - Skill, for the agent: on "this page hides a frame of another site" do not send the click, key or screenshot again, for the answer stays the same on that page; `read` works; ask the owner to take over and do the step. `eval` help: "Run a script in the page. The owner is asked each time and has 90 seconds to answer."
- [ ] **Step 2: Compare names.** The guide and the skill both hold the words of the refusal of T3. Every test name in `docs/inventory/agent-browser.md` exists in the tree, and every guard of spec §11 has the fate its table gives. Do it with a `grep` loop and put its output in the report.
- [ ] **Step 3: Run** `go test ./docs/guide ./internal/devpack` and `go test ./cmd -run Browser`. Expected: PASS (the guide page stays under its 8 KB cap).
- [ ] **Step 4: Commit** `docs(agent-browser): open pages, sign-in windows and the script question`.

### Task 9: Review, gate and live check

- [ ] **Step 1: Whole-branch review** (Claude reviewer and `codex-review` on the same range), fix rounds until they converge.
- [ ] **Step 2: Full gate** on the reviewed branch, in parts that run side by side without overloading the machine: `make test-cover`, `make test-race`, `make test-swift`, `make lint-all`, the other jobs of `.github/workflows/*.yml`, `scripts/leak-check.sh`. A red part: find the cause, fix it, run that part again.
- [ ] **Step 3: Live check** of spec §14 with a debug build on its own empty database. Steps 1 and 2 of §14 are a gate; its step 3 is not. Added to its step 1: on the Turnstile page the outline names the widget's frame, a click on it is refused and a screenshot shows it grey. Write the results and the commit they were taken on into the PR text.
- [ ] **Step 4: Anything changed after step 2 or 3** is reviewed as its own range. The tests of its package run again, and the live check runs again whole when the change touches `AB/`, `V/` or `Sources/Resources/AgentBrowser/`. The commit in the PR text is then the new one.
- [ ] **Step 5: PR into `main`** with the shots of T7, green CI read job by job, merge. The PR's CI is the first run on macOS 26: `testAgentWorldSeesClosedShadowRoots` must be among the tests it ran, not only absent from the failures.
