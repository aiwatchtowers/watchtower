# Agent browser: pages, popup and scripts

What a page may load and where it may go, what the agent sees of it, the sign-in popup and the question before a script. The overview is [agent-browser.md](agent-browser.md); the contracts are [BROWSER-02, BROWSER-04 and BROWSER-07](../inventory/agent-browser.md). Spec: [open pages, closed agent](../superpowers/specs/2026-12-21-agent-browser-open-page-boundary-design.md).

The grant decides what the *agent* may open and touch. The content rules and the navigation delegate decide what a *page* may load. Both read the grant from the database, never from the socket.

Terms: *granted* (inside the grant's domains), *public* (the content rules let it load), *foreign* (public, not granted), *closed* (neither).

## What the page may load

`BrowserRules.json(domains:blockMedia:)` is the one source of the `WKContentRuleList`, compiled per grant. It fails closed: no grant goes in force when the list cannot be made. BROWSER-02 gives the list.

- WebKit writes every IPv4 spelling as four decimal labels and IPv6 in brackets before it matches, so "the last label starts with a letter" stops every IP address. It drops a default port, so "no port" means the default one.
- `BrowserAddress.isPublic(_:)` says the same for navigations; one table test (`BrowserAddressTests`) runs the same addresses through both.
- Media stays blocked before macOS 27.
- `BrowserLockdown` keeps workers, WebRTC, WebTransport, preconnect and the page cache off: those reach an address without passing the list.
- **Limit:** a public name that resolves to a private address (DNS rebinding) is not stopped; WebKit gives no hook between resolution and connection.

## Where a page may go

`BrowserBoundary.mayLoad` looks at the address, the wheel, an open sign-in (`ownerMayRoam`) and `canCloseSites`, never at who started the load. It runs at the navigation action, at the response and at the commit. The owner's gesture is asked for popups only.

| Load | The agent has the wheel | The owner has the wheel, or a sign-in is open |
|---|---|---|
| Main frame, granted | loads | loads |
| Main frame, foreign | blocked page, host not contacted; the call answers `outside_grant` | loads, if `canCloseSites` |
| Main frame, closed | blocked page | blocked page |
| Frame inside the page, granted or foreign | loads | loads |
| Frame inside the page, closed | blank | blank |
| New window | granted: loads in place; else refused | the sign-in popup |
| Download | refused | refused |

The agent's `open` is checked against the grant before anything loads, in every state of the wheel.

**`canCloseSites`**: a foreign main page may open for the owner only where it can be closed again, that is where WebKit's private `_killWebContentProcessAndResetState` exists and no page is kept for going back (`BrowserLockdown.keepsPages`). Without it only granted sites open.

### The wheel comes back

In this order, on the main actor, before the next queued command:

1. The popup closes.
2. If the page shown, or on its way, is granted, nothing more happens.
3. Otherwise the load is stopped, the page's process is ended and the view says that the page was closed and why.

- A foreign response or commit that arrives later is refused by the same checks, which now see the agent's wheel (`testGiveBackStopsAForeignLoadOnItsWay`, `testLateForeignCommitIsRefused`).
- A request that is not repeatable, such as a form's POST on its way, is never sent again (`testFormOnItsWayIsNotSentAgain`). A plain GET to a granted page goes on; if a foreign page was closed meanwhile, it is loaded again, once (`BrowserBoundary.wheelReturned`, `testPageOnItsWayDoesNotKeepTheOldOne`).

### A page a script ran in

`login_open` starts such a page anew (`testLoginOpenEndsThePageOfAScriptFirst`). A plain take of the wheel never does (`testTakeAfterAScriptKeepsThePage`), or the owner's first click and typed text would be lost.

So a timer of an allowed script lives on under the owner's wheel: it can move the page to another public site or read what the owner types. The owner saw the script whole and allowed it, the address line shows where the page is, and the status line warns "An agent's script ran on this page · reload it before you type a password" until a new document loads.

Cookies that other sites set during a sign-in stay in the in-memory store until the browser ends; the agent's cookies and the saved sign-ins still cover granted hosts only.

## What the agent sees

### Frames of other sites

- The outline prints `[frame of another site: captcha.example.net]`, a host only. `read` never returns its content.
- A click or key that would land in such a frame is refused ("that is a frame of another site"): a ref on the frame element, an element a foreign frame covers, keyboard focus inside one. Focus is checked before every key press, and each key of a text goes alone after its check, since the text may be a secret.
- The agent's script world (`BrowserScripts.world`) is a private one that also sees closed shadow roots, where a captcha may keep its frame. On a granted page `read` and `eval` therefore see what the page keeps in a closed root: accepted, since the owner granted the site.
- **Where the private world is missing (macOS 14.0 to 15.3)** a count finds a hidden frame (`BrowserPageReader.hasHiddenFrame`: WebKit's frames against the frame elements the script found). `read` then adds `[a frame of another site is hidden on this page]`, and acts and `screenshot` are refused with "this page hides a frame of another site: ask the owner to do this step". `testAgentWorldSeesClosedShadowRoots` fails where the private names are missing, so a macOS that drops them turns CI red.

### Pages that change, screenshots, dialogs

- The frame check before a key or click is made again right before the event, so a frame mounted meanwhile refuses the act.
- **A screenshot** reads the frames before and after the picture and refuses with "the page changed while the picture was taken: take it again" when they differ. Frames the script cannot enter, and granted frames of another origin, are hidden (inline `visibility: hidden`) meanwhile, painted grey (`BrowserScreenshotMask`) before the picture leaves the app, and shown again on every path; a failed restore is logged.
- **Dialogs.** The browser answers every dialog itself: an alert closes, `confirm` gets no, `prompt` gets nothing; the owner does not see it. A dialog of a foreign page or frame is never reported to the agent.
- **Accepted risk:** a page can fool the agent into typing what it knows into the page's own form.

## The sign-in popup

`createWebViewWith` returns a child `WKWebView` made from WebKit's configuration, so `window.opener` works. It opens only when the owner has the wheel or a sign-in is open, the owner's own click or key press is behind the request, and the address is `about:blank`, granted or foreign (`testPopupOnlyFromTheOwnersGesture`). Any other request gets `nil`; with the agent's wheel a granted address loads in place.

- It lies over the page in the panel with its own address line and **Close** (`BrowserPopupView`); no `NSWindow` opens. One at a time: a new one replaces the old.
- `window.close()`, **Close**, the wheel's return and the end of the browser remove it; the page under it stays.
- The same table, refusals (downloads, uploads, camera, microphone) and keyboard rules apply, and the covered page cannot take the keyboard by script. Input in it counts as the owner's for the wheel. No command reads, acts on or photographs it.
- It may share the page's web process, so it is closed by removing the view, never by ending the process. A crash closes it and goes through the page's crash path.

## The script question

`eval` asks the owner every time; `read` and `act` do not. The order of one call (`BrowserCommands`, `BrowserQuestion`, `instance.question`):

1. Refuse at once for no grant, a closed browser, a sign-in in progress, a page that is not granted, the owner's wheel, or a script over 10,000 characters.
2. A question already open: refuse.
3. Show it in the panel (`BrowserQuestionView`): the script whole, control and bidirectional characters written as `\u{202E}`, and "A script can send what is on this page to any site." The panel does not open by itself; the browser chip gets a dot.
4. **Run once** takes a place in the command queue. At its turn the grant and host must be the ones shown and the agent must have the wheel, or the call is refused (`testRunOnceOnAnotherPageRunsNothing`, `testAllowedEvalRefusedUnderTheOwnersWheel`). **Do not run**, or 90 seconds, refuses.

- The owner touching the page takes the wheel and the question stays; **Run once** is disabled until **Give back to agent**, and the 90 seconds go on.
- A main frame that commits a page of another host withdraws the question at once. So do Stop, the switch, a new grant, a second crash, a sign-in, the agent's process leaving and Watchtower quitting (`testQuestionWithdrawnByEachEnd`). The first answer wins: a click, the timer and a withdrawal resolve one value on the main actor.
- The question holds no place in the queue; another caller's `read` and `act` go on.
- Only the app draws and answers it: no CLI verb, socket command, chat card, Watchman or phone path can (`testNoSocketCommandAnswersTheScriptQuestion`, BROWSER-04).

| Refusal (all carry `not_run`) | Code | Text |
|---|---|---|
| Do not run, or no answer | `failed` | the owner did not allow this script |
| another question is open | `failed` | another script is waiting for the owner |
| the page is another one | `failed` | the page changed while the owner was asked |
| the owner has the wheel | `owner_wheel` | the owner is using the browser, try again later |
| over 10,000 characters | `bad_args` | the script is too long for the owner to read; the limit is 10,000 characters |

A refused `eval` ends its one audit row with `ok=0` and holds no script text (BROWSER-03).
