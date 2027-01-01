# Agent browser: failure paths and limits

What each failure does, the test that holds it, and what the browser cannot do. The overview is [agent-browser.md](agent-browser.md); limits of what a page may load or show are in [agent-browser-page.md](agent-browser-page.md).

## Failure paths

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| any verb | Watchtower is not running | exit 3: "The agent browser runs inside the Watchtower app. Open Watchtower and try again." | `TestBrowserVerbs_ExitCodes` |
| any verb | no identity | refused before a socket call | `TestBrowserVerbs_NoIdentity` |
| any verb | bad arguments found by the verb's checks (`call.check`) | exit 1, `bad_args`, a refused audit row (`ok=0`); an unknown verb, a bad key and what cobra's own argument count catches (`open` with no address) write none | `TestBrowserVerbs_BadArgs` (cmd: exit code; `internal/agentbrowser`: one row per call of a known verb) |
| any verb | the Codex sandbox blocks the socket (and the database cannot be opened) | exit 3 with the sandbox message; the same refusal without it is exit 1 | `TestBrowserVerbs_SandboxBlocksTheDatabase` |
| any verb | the database is encrypted and its key cannot be had (locked Keychain after a restart, missing key) | exit 1 with the key sentence every command shows ([db-encryption.md](db-encryption.md)), `--json` too; the browser is not asked | `TestBrowserVerbs_KeyErrorShowsTheSentence`, `TestBrowserVerbs_OldSchemaFormat` (the root's schema pre-run opens the database first) |
| any verb | another process holds the database (the app encrypts or migrates it at its launch) | the verb waits out the lock's time, then: Watchtower's socket does not answer: exit 3, not running; it answers: exit 1, "the database is busy", try again; no path in either, `--json` too | `TestBrowserVerbs_LockedDatabase`, `TestBrowserVerbs_OldSchemaFormat` |
| a verb | the process stops, the browser closes under the call, or no answer comes in time | the row stays `ok=NULL`; `log` prints "unfinished" | `TestBrowserLogPrintsUnfinished`, `TestBrowserAudit_UnfinishedRow`, `TestBrowserAudit_TimeoutHasNoOutcome` |
| a verb | it waited too long behind earlier commands and never ran | `timeout` with `not_run`; `ok=0` | `TestBrowserAudit_TimeoutHasNoOutcome`, `testCallThatWaitsTooLongNeverRuns` |
| an open sign-in | Stop, the switch, the session or chat gone, Watchtower restarted | its ask is withdrawn, or its card closed, in the transaction that ends the grant; a failed write leaves both and is tried again; an answer already given stays | `BrowserHostSweepTests` |
| a verb | the audit row cannot be written | the call does not run | `TestBrowserAudit_NoRowNoCall` |
| `open`, `act` | the page goes on to another address, and WebKit is slow to start it (another site gets its own process) or drops it unsaid | the page before is not taken as at rest until the new one starts, for the 10 s at most that a command waits for a page to rest (less when its own time is short); one still not started then is answered with the page before. Limit: a move to another page of the same host whose address has a "#" is not waited for this way, so the page before may be the answer there | `testOpenWaitsForARedirectThatIsSlowToStart`, `testActWaitsForAPageThatIsSlowToStart`, `testOpenWhoseRedirectNeverStartsAnswersWithItsPage` |
| `open`, `act` | the command's time is nearly up at the last check before the answer | the answer is still given in time | `testOpenWithLittleTimeLeftAnswersInTime` |
| `open`, `act` | the page leaves the grant, crashes or closes at the last check before the answer | the error it gives a moment earlier (`outside_grant`, `crashed`, `closed`) | `testOpenIsRefusedWhenThePageLeavesTheGrantMeanwhile`, `testActIsRefusedWhenThePageLeavesTheGrantMeanwhile`, `testOpenEndsWhenTheBrowserClosesMeanwhile` |
| `act` | it acted, then the page is blocked, opens a refused window or ends on a sign-in page | `outside_grant`, and the message starts "the action is done; ", so the agent does not submit a form twice; an `act` that never acted does not say so | `testClickFollowsALink`, `testActWhoseWindowIsRefusedSaysItActed`, `testActThatEndsOnASigninPageTellsNothingOfIt` |
| `act` | the page crashes after input went out, also when that is the second crash in a minute, which closes the browser | `crashed`, and the message starts with what the page was heard to have (`BrowserActed`): "the action is done" (a choice made, every character typed), "at least N of M characters were typed", else (every click and single key) "the action may have been done, look at the page before you repeat it" | `testActWhosePageCrashesSaysItActed`, `testActWhosePageCrashesUnheardSaysItMayHaveActed`, `testActUnderTheSecondCrashSaysItMayHaveActed`, `testTypingCutOffByACrashSaysHowFarItCame` |
| `eval` | the owner refuses, does not answer, or the question is withdrawn | refused with `notRun`; the audit row ends `ok=0` | `TestRefusedEvalWritesOneFailedRow` (Go), `testEvalNoAnswerIsNo`, `testQuestionWithdrawnByEachEnd` |
| a popup | the page's process dies, the page replaces the popup, Stop or the switch | the popup closes; its late callbacks do nothing | `BrowserPopupTests` |
| `screenshot` | a frame moves, or a hostile page unhides a hidden one, while the picture is taken | refused: "the page changed while the picture was taken: take it again" | `BrowserScreenshotMaskTests`, `BrowserCommandFrameTests` |
| the app or the command line is older than the other | a wire version other than 2 | refused at hello (`bad_hello`): every verb fails until both are the same build; the app copies its CLI at each launch | `TestBrowserWire_VersionOfTheEvalQuestion`, `TestBrowserWire_HelloRefusalIsTheError` |
| `log` | unknown session | succeeds and prints "no browser calls recorded for session N"; only a missing `--session`/`--chat` is an error | `TestBrowserLogUnknownSession` |
| `enable` / `disable` | under an agent | refused | `TestBrowserEnableRefusedUnderAnAgent`, `TestBrowserDisableRefusedUnderAnAgent` |
| folder remove, workbench delete | an old `watchtower-browser` entry | removed if ours | `TestWorkbenchRemoveTakesTheOldBrowserMCPEntry` |
| Re-run Setup (`workbench resync`) | an old entry | removed; a failure still installs and is named in the result | `TestResync_RemovesOldBrowserMCPEntry`, `TestResync_OldBrowserMCPEntryFailureStillInstalls`, `TestResync_OldBrowserMCPEntryInTheJSON`, `WorkbenchesViewModelResyncTests.testOldBrowserLines` |
| Watchtower closed, restarted, Stop | the instance is gone | the sweep ends the rows; the agent's call or `browser_request` hears it | `BrowserHostSweepTests`, `BrowserInstanceLifecycleTests`, `TestBROWSER01_GrantNotHonouredForAnotherInstance` |

## Limits

- Watchtower must be open: no Desktop, no browser.
- A corporate proxy is untried.
- A page that sleeps (WebKit's occlusion switch missing, so a covered window counts as hidden) loses animation frames; timers and input go on and every command still ends in its time (`BrowserWebView.stopsWhenCovered`, `testSleepingPageAnswersEveryCommand`).
- The owner's own navigation during a running `act` can shape its answer.
- The engine uses private WebKit API (the occlusion switch; `_killWebContentProcessAndResetState`, without which no foreign site opens for the owner) and was tried only on macOS 27.
- A write in a chat has only 2 s after SIGTERM (`chat.stopProc`).
- The owner's Stop and a restarted Watchtower look the same to Go, so one message names both.
- A folder that had the old browser keeps the old MCP entry, and gets the skill and the allow line, only on a manual **Re-run Setup** (the header's ⋯ menu; `workbench resync`), once per workbench: it covers all its folders. Until then a folder where the old browser was on shows a failed `watchtower-browser` server in each new session.
- The suggested command in an answer (`run it as: …`) does not carry `--workspace` or `--config`.
- Codex chats have no browser. A Codex workbench session has the CLI, but its sandbox may block the socket. The same sandbox keeps the command line from the database key (no Keychain service, no Secure Enclave), as it does every `watchtower` command that opens an encrypted database; the sandbox message covers both. The chats' own file sandbox blocks neither.
- The browser host and `browser.sock` start after the launch's migrate, encrypt, compact and open steps ([db-encryption.md](db-encryption.md)); until then a verb answers that Watchtower is not running. While a step holds the file the verb waits for the lock first: about 10 s for the encryption, 2 minutes at most for a migration. `enable`, `disable`, `status` and `log` print SQLite's own "database is locked" then.
- The app sees a switch flipped by the command line at its next look, every 2 s while a browser is open (`BrowserHost.Timing.busy`): turned off and on again within that time, the browser and its grant live on. The verbs are refused while it is off.
- Not on the phone. No Safari import. No MDM key forbids it.
- The browser names itself as Safari does (`BrowserLockdown.userAgentSuffix`), for page compatibility only. A site that refuses embedded browsers stays refused; nothing works around it.
- No HTTP authentication (basic, digest): nothing answers the challenge, so the site shows its 401 page.
- Passkeys and security keys do not work: WebKit offers them to an app only for its own associated domains, or with the restricted entitlement `com.apple.developer.web-browser.public-key-credential`, which Apple grants to web browsers on request and the app does not have.
- A script's `window.open` with the agent's wheel to a host outside the grant is refused before the app is asked, so `act` answers a success that does not name it; a refused `target=_blank` link is told as `outside_grant`.
- Only the default ports (80 for http, 443 for https); `example.com:8443` is blocked, for the page's own requests too.
- A frame loads `http(s)` pages of any public site and `about:blank`; `data:`, `blob:` and `about:srcdoc` frames stay empty.
- A foreign frame on a granted page may load signed in, as in any browser, since sign-in cookies of other sites stay in the in-memory store until the browser ends; the agent cannot read its content.
- The release of a key goes where the keyboard is when it ends. A key whose press the granted element took, and whose press made the page move the keyboard into a frame of another site, has its release reach that frame: one `keyup`, with no default action. A last key counts as typed; for any other key the typing is refused right after its release.
- A page's `confirm` is always answered no and its `prompt` gets no text, also while the owner has the wheel, so a sign-in that asks that way takes the "no" branch; `beforeunload` never holds a page.
- While a sign-in is open, `read` cannot tell a widget that draws typed digits in plain elements from other text, so such digits show; so do values a page copies into labels, titles or link addresses.
- Google and some captcha providers refuse an embedded browser or judge it a robot. Watchtower does not disguise it; imported Chrome cookies are the way in.
- A page can unhide a hidden frame during a picture (the screenshot then refuses), and the back-forward cache can keep one hidden: it is restored exactly.
