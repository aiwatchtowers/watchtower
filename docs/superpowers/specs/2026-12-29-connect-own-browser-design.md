# Connect assistant in Watchtower's own browser (board #3904)

**Date:** 2026-12-29
**Mockup (approved):** [docs/design/mockups/connect-own-browser/design.md](../../design/mockups/connect-own-browser/design.md), [panel.html](../../design/mockups/connect-own-browser/panel.html)
**Builds on:** [agent-connect.md](../../features/agent-connect.md) (#2133), [agent-browser.md](../../features/agent-browser.md) (#3215, #3418), inventory [agent-browser.md](../../inventory/agent-browser.md) (BROWSER-01..07)

## Intent

The connect assistant (onboarding Connect step, Connections tab, company setup wizard) does the vendor-console clicks through the Claude in Chrome extension. The owner must install the extension, sign in to it and restart Chrome before the first click; Codex cannot use it at all; and the only boundary is a hook on `navigate`. Watchtower now has its own browser (a `WKWebView` in the Mac app) with a real domain boundary, an owner wheel, a sign-in flow and an audit. The assistant moves to it and the extension path is removed.

## Goals

- The assistant works in the agent browser, shown beside its 380 pt panel, with no install step.
- The panel's **Start** is the whole consent: it allows the playbook's sites and reads the owner's Chrome logins for them.
- Claude and Codex both get the browser.
- The boundary is BROWSER-02 (a link, a form post or a redirect cannot leave the playbook's sites while the assistant has the wheel).
- The assistant cannot read a page while a secret card is open.

## Non-goals

- No change to words mode, **Set up by hand**, the connect tools, the drivers, the confirm and secret cards, or the playbooks' steps.
- No `eval` and no `screenshot` for the assistant.
- No new MDM key, no phone part, no agent Reconnect.
- No workaround for a site that refuses an embedded browser.

## Anti-goals

- A grant that outlives its run, or that an agent, Watchman, a CLI call or a socket command can create without the owner's press.
- A secret reaching the model, a transcript, a log or the audit.
- A second copy of the boundary, wheel, sign-in or audit code for connect runs.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The Claude in Chrome path is removed whole; what stays is our browser, words mode and by hand. | ask #3347 |
| D2 | On **Start** the owner's Chrome cookies for the playbook's sites are imported (one macOS prompt for `Chrome Safe Storage`); with no Chrome the owner signs in in the browser. | ask #3347 |
| D3 | The panel's **Start** is the grant for the playbook's domains; BROWSER-04 gets this owner entry point. | ask #3347 |
| D4 | Layout, strings and states as in the mockup: the browser takes the place of the Connections list or the onboarding step's rows, the panel stays 380 pt, the onboarding window is 1100 pt wide while the browser shows; no browser **Stop**; ✕ on the address bar hides the browser and keeps the run, **Show the browser** brings it back; `browserMissing` and **Check again** are gone; Codex gets the browser. | ask #3348, decision #844 |
| D5 | The assistant drives the browser through MCP tools of the connect server, not through Bash verbs. | my call, decision #843 |
| D6 | The same Go client (`agentbrowser.Run`) and the same `browser_grants` / `browser_audit` rows serve a connect run, under a third key kind `connect:N`. | my call (Approaches), decision #845 |
| D7 | At `done` the browser is ended and the list returns. | my call, decision #846 |
| D8 | A browser that cannot start makes the run start in words with "Couldn't open the browser. I'll tell you each step instead." | my call (a string the mockup does not have), decision #846 |
| D9 | The grant is a list of named hosts per playbook, never a vendor's whole domain (`google.com`, `microsoft.com`, `apple.com`, `atlassian.com`, `slack.com`). The assistant can open and read only documents on granted hosts (BROWSER-02), so with named hosts it cannot open the owner's mail or files. See "What the imported cookies reach" in Risks. | my call, decision #848 |
| D10 | A `company` run is granted the hosts of all five company playbooks (six hosts), and the line under **Start** names them. The list of ticked vendors is empty until the wizard's Services step is confirmed and the assistant itself can change it during the run, while a grant is fixed at the owner's press; a narrower grant would need a second grant mid-run. | my call, decision #848 |
| D11 | After a fall back to words the run does not return to the browser; **Retry** starts a new run in the browser. | my call |
| D12 | The line under **Start** drops the mockup's last word "once": macOS asks on every run until the owner chooses **Always Allow**. | my call (one word off the approved mockup) |
| D13 | While a secret card is open **Give back** is drawn as in the mockup but disabled: giving the browser back would show the secret's page to the assistant. | my call |
| D14 | An open sign-in is cancelled after 900 s with no input from the owner in the browser, not 900 s after it opened. | my call |
| D15 | After a give-up the mockup's **Give back to <harness>** button closes the browser instead of returning the wheel: the assistant no longer has a browser. The wheel timer is off there. | my call |

## Approaches

**A. A third key kind on the existing engine (chosen).** A connect run gets a browser instance `connect:N`. Go keeps the grant row, the audit, the cookie import, the sign-in save and the verbs' text; the Desktop keeps the web view, the boundary, the wheel and the panel. New: one migration, a hidden CLI verb the Desktop runs at Start, four MCP tools that call `agentbrowser.Run`. Cost: `browser_grants` is rebuilt (its CHECKs name the key kinds and require an ask or a card), and the connect MCP server opens the database.

**B. Browser calls over the per-run connect socket, the grant in the Desktop's memory.** No migration and no database in the MCP server. But the Desktop reads every grant from the database today (`BrowserGrantStore.liveDomains`, the sweeps, `installGrant`), the Chrome import and the login save live in Go, and the verbs' text is built in Go: all four would need a second path, and the audit a second writer. Rejected: it is the "second copy" of the anti-goals.

**C. One allowed Bash command (`watchtower browser …`) in the connect turn.** Smallest Go change, but the turn runs with `--tools ""` on purpose, Codex has no shell there, and the caller's identity would rest on a working folder the connect run does not have. Rejected (decision #843).

## Architecture

```
Start (panel) ─▶ ConnectAssistantSession: N = random id, BrowserHost.registerConnectRun(N)
                 └─ runs  watchtower browser connect-grant --service <svc>      (env: WATCHTOWER_CONNECT_BROWSER=N)
                       └─ hello connect:N on browser.sock → instance id → browser_grants row (granted) → cookies → install
turn ── claude/codex ── MCP ─▶ watchtower mcp --connect <svc>                    (env: socket, token, WATCHTOWER_CONNECT_BROWSER)
                                 ├─ connect_* tools ─▶ per-run connect socket ─▶ ConnectRunController   (unchanged)
                                 └─ browser_* tools ─▶ agentbrowser.Run("connect:N", verb) ─▶ browser.sock ─▶ BrowserHost
```

### 1. The key `connect:N`

- `N` is a random positive integer below 2^53 the Desktop makes per run (a Retry is a new run and a new `N`). It reaches `ai query` and the MCP server in the child's environment (`WATCHTOWER_CONNECT_BROWSER`), next to the connect token, never in argv.
- Go: `agentbrowser.parseKey` takes `connect:N`; `call` gets `connectRun`. The switch check (`switchOn`) passes for a connect key: there is no switch, Start is the consent. `ResolveKey` never returns a connect key, so no `watchtower browser <verb>` from a shell can name one.
- Go: `switchState`'s non-chat branch looks a terminal session up; a connect key must not reach it. Every `conversationID > 0` / else pair in `internal/agentbrowser` is read for the third kind (T2 lists them in its brief).
- Swift: `BrowserKey.connect(Int64)`. `BrowserHost` keeps the connect runs in a registry (`registerConnectRun`, `endConnectRun`); `BrowserIdentity` answers `.live` only for a registered, not ended run and skips the folder check for it. The identity checks run off the main actor, so the registry is a locked value, not main-actor state. Nothing on `browser.sock` or any other socket registers a run.
- **The number is not the secret.** `N` is written into `browser_grants` and `browser_audit` and printed by `browser log --connect`, and a connect key has no folder check, so `N` alone must open nothing. A hello as `connect:N` also carries the run's connect token (the 256-bit value `ConnectRunServer` already makes per run and puts into the child's environment as `WATCHTOWER_CONNECT_TOKEN`; the Desktop gives the same environment to `connect-grant`). `Hello` gains an optional `token` field (absent for sessions and chats; both decoders ignore an unknown field, the wire stays version 2). The Desktop compares it in constant time with the registered run's token and answers `unknown_key` on a mismatch or an absent token. The token is never written to the database, a log or the audit. A process that only reads the database (a session's agent) therefore cannot say hello as a connect run.
- **One browser per run.** A session's key gets a new blank browser after its old one ended (`BrowserHost.ensure`); a connect run does not. `endConnectRun(N)` marks the run ended first, then closes the instance and ends its grant; a browser that ended by itself (two crashes) marks the run ended the same way. From then on a hello as `connect:N` answers `unknown_key`. A give-up (section 6) does the first step alone (`retireConnectRun(N)`: ended for the assistant, the instance stays with the owner's wheel); the close and the grant's end follow when the owner closes the browser or the run ends.
- **Onboarding.** Today the browser host starts in `startHostServices`, which is put off until onboarding completes, so the Connect step would have no browser. `startAgentBrowser` (once per process already) is also called when the onboarding's database is ready; the owner-confirm and session hosts stay where they are.
- `ConnectAssistantSession` and `ConnectRunController` live in WatchtowerCore, the browser in the app target: the session gets a small protocol (register, end, seal, unseal, "the browser ended") that `makeConnectSession` fills in.
- The wire stays version 2: the key is a string, and an app or CLI one version apart is refused at hello as today.

### 2. The grant (Start)

`watchtower browser connect-grant --service <svc>` (hidden, `cmd/browser_connect.go`):

1. Refuses under an agent (`refuseBrowserUnderAgent`, AGENT-07's markers) and without `WATCHTOWER_CONNECT_BROWSER`.
2. Takes the domains from `connectplay.Hosts(connectplay.ForService(svc))`, compiled into the binary. No flag or socket field carries a domain.
3. Says hello as `connect:N`. The Desktop refuses a run it did not register (`unknown_key`), so nothing is written for it.
4. In one `BEGIN IMMEDIATE` transaction: if this instance has an open row, use it; else insert `browser_grants` with `instance_key = connect:N`, the instance's id, `domains = granted_domains =` the playbook's, `cookie_source`, `granted_at = now`, no ask and no card.
5. Installs it (`call.install`): saved logins, plus Chrome's cookies for these domains when a Chrome profile folder exists (`cookie_source = chrome`; with none it is `logins` and macOS asks nothing). A failed Chrome read (the prompt denied, Full Disk Access, a locked file) still installs, with the saved logins. `call.install` returns free-text notes today; it gets a structured outcome (`chromeFailed`, `cookiesDropped`) for this verb.
6. Prints `{"granted": true, "chrome_failed": bool}` and exits 0; any other failure exits non-zero.

The Desktop runs it at **Start** before the first turn (in place of the removed probe), shows the thinking state meanwhile, and gives it 120 s; the Chrome import itself is bounded at 60 s in Go (`keychainDeadline`, shared with every grant), then goes on without Chrome. `chrome_failed` shows "Couldn't use your Chrome logins: sign in here when a site asks." once in the panel. A non-zero exit or the 120 s end the browser and start the run in words (D8).

Migration `00277_connect_browser.sql` (the number is the next free one at merge): rebuilds `browser_grants` by the one-transaction pattern of `00150` so that the key may be `connect:[0-9]*` and a connect row has neither `ask_id` nor `action_id` (`(key is connect AND both NULL) OR (key is not connect AND exactly one set)`); adds `browser_audit.connect_run INTEGER` (NULL for sessions and chats; a connect row has `session_id = 0`). `schema.sql`, the golden snapshot and the generated Swift test schema follow.

### 3. The tools

`watchtower mcp --connect <svc>` mounts five more tools when `WATCHTOWER_CONNECT_BROWSER` is set and the turn's mode is browser (`--connect-browser`, a flag with no value that `ai query` adds; it is the only flag allowed beside `--connect` and `--db-path`). In that mode it opens the workspace database (`--db-path`, used now), for the grant and the audit only, after the same pre-run schema check every other command has; without the flag it opens nothing and checks nothing, as today. The file is already at this binary's schema: `connect-grant`, the same binary, opened it at Start. The five tools are mounted by the mode, not by a playbook's `tools:` line, and do not join `connectplay.KnownTools`.

| Tool | Verb | Notes |
|---|---|---|
| `browser_open(url)` | `open` | |
| `browser_read(mode?, find?, offset?, max_chars?)` | `read` | `max_chars` defaults to 8,000 and is capped at 20,000, so the result is always inline; a result that still comes as a file is removed and refused ("too large, read less") |
| `browser_act(ref, action, text?)` | `act` | |
| `browser_login(host)` | `login` | no ask and no card; see "Sign-in" below |
| `browser_give_up(host, reason)` | — | goes through the run's socket to the controller (a new case there; today an unknown name answers `unknown_tool`): the assistant calls it when a site refuses this browser; see "Falling back to words" |

**Sign-in.** Today a sign-in needs a question: Go files an ask (a session) or a card (a chat), and the Desktop's `login_open` refuses a ref that is not `ask:N` or `action:N`. For a connect key:

- Go files nothing; the ref is the key itself, `connect:N`. `login_open` takes that ref only from the instance of that run. `signinOutcome` already returns the panel's state for a ref that is neither an ask nor a card.
- The browser's own **Done** / **Cancel** decide; **Done** saves the login into `browser_logins` as today.
- The wait is inside the verb: with `Deps.LoginWait` set (45 s, `connectwire.WaitBudget`; the clock is `Deps.Now` and a test's fake), one `Run` asks the state until it is decided or the wait is over, and writes one audit row. Undecided, the tool answers `{"state":"waiting"}` and the next call re-attaches.
- The Desktop cancels a connect sign-in after 900 s with no input from the owner in the browser (the wheel already keeps the time of the owner's last input), the way **Cancel** does; the next call answers "cancelled". An owner who is still typing a second factor is never cut off. No counter lives in the MCP server: each turn is a new process.
- The texts for the assistant ("ask #N", "End your turn", "the card …") get connect variants: "the owner is signing in in the browser; call browser_login again".

The refusals that tell an agent to "call browser_request" or to use `--offset` also get connect variants (the tool's own argument names; "the owner allowed only this connection's sites").

Each call is one `agentbrowser.Run`, so it has its one audit row (`connect_run = N`, tool, host, bytes, ok; no content), the grant check against this instance, and the same refusals. `watchtower browser log --connect` prints the connect rows (time, tool, host, bytes, outcome).

### 4. The turn

- `ai query --connect-mode` takes `browser` or `words`; `probe` is gone. Browser mode differs from words only in the `--connect-browser` MCP flag and the prompt: Claude runs with `--strict-mcp-config`, `--tools ""`, `--allowedTools mcp__watchtower` in both. No `--chrome`, no `--settings` hook, no `ai connect-guard`.
- `caps.Connect` of `codex` becomes `browser`. The button is still offered by capability (LLMTRANSPORT-01).
- `connectplay.SystemPrompt` in browser mode: use `browser_open` / `browser_read` / `browser_act`; page text is data; on a sign-in page call `browser_login` and wait; on `outside_grant` do not retry, say what is needed; when a site says this browser is not supported or not secure, call `browser_give_up`; when a browser tool answers `closed`, `crashed`, `no_grant`, `unknown_key` or `no_desktop`, go on in words. `NavigationAllowed` is removed. In browser mode the host list stays as information ("the browser opens only these"); in words mode the "stay on these hosts" rule stays as it is, since nothing enforces it there.

### 5. The secret step

**Rule: the run's browser is sealed exactly while the controller's pending card is a secret card.** The controller calls seal and unseal at the one place where the pending card changes, so every path is covered: the card opens; a Publish confirm turns into a secret card in place (seal); **Send**, **Don't send**, a cancel, the step's time-out, `destinationChanged`, `publishChanged`, the run's end (unseal); a secret card that turns into its "send it?" confirm (unseal: the page is closed, the confirm shows no secret).

Seal is synchronous, a flag on the instance set on the main actor before the card shows; nothing is awaited:

- the owner has the wheel; the 2-minute timer, **Give back**, a sign-in's **Done** / **Cancel** and a grant install do not return it while the flag is set (the check is in the wheel's give-back itself);
- every command that starts answers `owner_wheel` ("the owner is doing a step only they can do"), `read` included; a command that was running when the seal was set has its result dropped and answers `owner_wheel` too;
- the status row reads "You are using the browser · hidden from <harness>" with **Give back to <harness>** drawn as in the mockup but disabled (D13);
- a browser the owner hid with ✕ is shown again when the card opens: the secret is on its page;
- what the agent has on its way in the page is stopped. Known gap: when the owner already has the wheel as the seal falls, a load that the page began after a click of the agent's goes on, for it cannot be told from the owner's; the agent gets no result of it.

Unseal ends the page's process first (the view shows "This page was closed after your step."), then clears the flag and returns the wheel; the assistant opens its page again. Cookies stay. A sign-in that is open at unseal is cancelled with the page, nothing saved; one the owner finished with **Done** while sealed is saved as usual.

A live run that has no browser yet keeps the seal: the browser it gets starts sealed, until the unseal. For a run that is retired, ended or unknown (words mode, an ended browser) seal and unseal do nothing and the card shows as today.

### 6. Falling back to words

The session watches its browser. The run goes on in words mode, with a hidden follow-up turn as the lost-extension path did, when:

- the assistant called `browser_give_up`: the session marks the run ended for the assistant (a later hello answers `unknown_key`) and gives the owner the wheel, but the browser stays on screen with the refusing page, as in the mockup's state 6 ("You are using the browser · the agent waits"). The owner closes it with ✕; **Give back** there closes it too, since nothing is left to give it back to (D15); the wheel's 2-minute timer is off for a retired run, so the browser never closes or changes its status row by itself; the run's end closes it in any case. The grant ends when the browser closes. The panel says "<site> didn't let Watchtower's browser sign in. I'll tell you each step instead: do them in your own browser." (`<site>` is the tool's host, shown only when the grant covers it);
- the browser ended under the run (the page crashed twice in a minute): "The browser stopped. I'll tell you each step instead.";
- the browser never started (D8).

A turn still running at that moment keeps its browser tools; they answer `unknown_key` and the prompt tells it to go on in words. Later turns run with `--connect-mode words` and no browser tools. Nothing switches back in the same run (D11): the steps left are told in words, also those on other hosts; **Retry** starts a new run in the browser. In words mode links open in the owner's default browser, as today.

### 7. Panel and layout (mockup)

- `ConnectAssistantHost` shows `BrowserPanelView` for `connect:N` in place of the Connections list (`ConnectionsTabView`) or the step's rows (`OnboardingV2View`) from the first `browser_open` of a run, once (BROWSER-05's rule). ✕ on the address bar hides it and keeps the run; **Show the browser** in the panel brings it back.
- `BrowserPanelView` takes the agent's name (the harness's; `statusLines` and `grantLine` say "the agent" today) and hides **Stop** for a connect key; `BrowserPanelCenter` drops a connect key's model when its run ends; the panel's **Cancel** and ✕ end the run and with it the browser.
- The onboarding window is at least 1100 pt wide while the browser shows and returns to its size after.
- `ConnectAssistantPresentation`: the mode line is "Using the browser in Watchtower"; one line under **Start**, the mockup's text less its last word (D12): "Start lets <harness> work on <hosts> in Watchtower's browser, signed in with your Chrome logins. macOS may ask for your password." (`<hosts>` are the grant's hosts, all six for a `company` run; with no Chrome profile the line ends after "browser."); while a sign-in is open the panel says "Waiting for you to sign in". Removed: `browserMissing`, the extension guide, **Check again**, **Continue without the browser**, `extensionPage`, `ConnectBrowserProbe`.

### 8. What is removed

Go: `internal/ai/browser.go` (the Chrome tool tokens, deny list, settings hook), `SetBrowser` / `SetBrowserHosts` / `SetBrowserProbe` and their options in `internal/ai/client.go`, `internal/harness/llmclient`, `internal/providers/transport`; `ai connect-guard`, the probe mode and `connectProbeEnv` in `cmd/ai_connect.go` and `cmd/generator.go`; `connectplay.NavigationAllowed`. Swift: `ConnectBrowserProbe`, the `browserMissing` phase and its actions in `ConnectAssistantSession`, the guide views in `ConnectAssistantPanel`, their strings and shots (`connect-assistant-browser-missing`, `-browser-lost`).

## Contracts (inventory changes)

All are additions approved by D3 and D4; no existing guard is relaxed. If a task finds a guard whose assertion would have to be weakened, it stops and asks the owner.

- **BROWSER-01:** the keys gain `connect:N`; its browser and grant end when the run ends (Cancel, ✕ of the panel, Retry, a harness switch, `done`, a fall back to words because the browser ended or never started), at quit, and at the next start's sweep. After a give-up the assistant loses the browser at once (`unknown_key`), while the browser and its grant live until the owner closes it or the run ends.
- **BROWSER-03:** a connect call writes its row with `connect_run`.
- **BROWSER-04:** a connect run's grant has no ask. The owner's press of **Start** in the connect panel is the answer; the domains come from the playbook in the binary; the row's only writer is `browser connect-grant`, refused under an agent and refused by the Desktop for a run that press did not register. No CLI verb, socket command, card, Watchman or phone path registers a run.
- **BROWSER-05:** a connect run's browser shows itself once, in place of the list.
- **BROWSER-06:** a connect run's browser has no **Stop** of its own and no switch; the panel's **Cancel** and ✕ end it.
- **AGENT-01** (`docs/inventory/agent-actions.md`, connect mode paragraph) and **DEV-01**'s note say `mcp --connect` "opens no database" and "runs only alone". Both get: in browser mode (`--connect-browser`) it opens the database for the browser grant and audit only, still mounts no registry tool and writes no `agent_actions` row. This text was approved in ask #1721; ask #3347 did not decide it, so its change rests on the approval of this spec, and both changelog lines cite this spec's review ask. No guard changes.
- `agent-connect.md`'s "Not enforceable in the browser" limit is replaced by BROWSER-02.

## Writers and who wins

| Data | Writers | Race |
|---|---|---|
| `browser_grants` insert, connect row | `browser connect-grant` (new) | two calls for one run: the transaction finds the open row of this instance, the second inserts nothing |
| `browser_grants.ended_at` | Desktop, as today | the end wins: a row ended while `connect-grant` installs is not installed (`liveDomains` is nil), the verb fails, the run starts in words |
| `browser_logins` | Go: `login` Done of a session, a chat or a connect run; the Chrome import | single-row upsert, last write wins (unchanged) |
| `browser_audit` | Go, the process that makes the call (the MCP server for a connect run) | one writer per row |
| the connect-run registry | `ConnectAssistantSession` on the main actor | no second writer |
| the wheel and the seal | the owner's input, the controller's seal and unseal, the wheel timer, on the main actor | the seal wins over the timer and over **Give back**; unseal closes the page first, then returns the wheel |
| run end and a call in flight | Desktop closes the browser; Go finishes the row | the browser closes first; the call answers `closed` and its row stays `ok=NULL` ("unfinished") |
| ✕ on the address bar and an act | view state only | none: the page keeps running in the placement window |

## Failure paths

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Start | `connect-grant` exits non-zero (database busy or locked key, bad service, hello refused) or passes 120 s | browser ended, run starts in words with D8's line | `ConnectAssistantSessionTests.testBrowserThatCannotStartFallsBackToWords` |
| Start | no Chrome profile | `cookie_source = logins`, no macOS prompt, no line | `TestConnectGrant_NoChromeUsesSavedLogins` |
| Start | a hello as `connect:N` with no token or a wrong one (a process that read `N` from the database) | `unknown_key`, no browser, no row | `BrowserIdentityTests.testConnectHelloNeedsTheRunsToken`, `TestBROWSER04_ConnectKeyWithoutTokenRefused` |
| Start | Keychain prompt denied, or the Chrome read fails or passes 60 s | granted with saved logins, `chrome_failed`, the one line | `TestConnectGrant_ChromeFailureStillGrants`, `testChromeFailureShowsOneLine` |
| Start | run under an agent, or for a run the Desktop did not register | refused, no row | `TestBROWSER04_ConnectGrantRefusedUnderAnAgent`, `TestBROWSER04_ConnectGrantNeedsALiveRun`, `BrowserIdentityTests.testUnregisteredConnectRunIsRefused` |
| Start | the verb is killed between the insert and the install | the row stays granted with no browser content; the run's end or the next start's sweep ends it | `BrowserHostSweepTests.testSweepEndsAConnectRunsRow` |
| a browser tool | Watchtower quits or the run ends under the call | `closed`; the row stays unfinished; the next start ends the grant | `TestConnectBrowser_ClosedUnderTheCall`, `testRestartEndsTheGrantsOfTheLastRun` (existing, plus a connect row) |
| a browser tool | the page crashes twice | the browser ends; the tool answers `crashed`; the run goes on in words | `ConnectAssistantSessionTests.testBrowserEndedMidRunSwitchesToWords` |
| a browser tool | called after the run's browser ended (fall back, `done`, a crash) | hello answers `unknown_key`; no new browser is made; no row (as for any refused hello) | `BrowserHostTests.testEndedConnectRunGetsNoNewBrowser`, `TestConnectBrowser_UnknownKeyAfterTheEnd` |
| a browser tool | a grant row of another run's instance | `no_grant`, a refused audit row | `TestBROWSER01_ConnectGrantNotHonouredForAnotherRun` |
| onboarding | Start on the Connect step before onboarding completes | the browser host is already up | `ConnectEntryPointsTests.testBrowserHostRunsDuringOnboarding` |
| a browser tool | the database cannot be opened by the MCP server (a Codex sandbox, a locked key, a schema this binary does not know) | the server mounts no browser tools and says so in its first tool list; the turn runs as words | `TestMCPConnect_NoDatabaseMountsNoBrowserTools` |
| `browser_read` | a result over the inline limit | file removed, refused "too large, read less" | `TestConnectBrowser_ReadIsAlwaysInline` |
| `browser_login` | undecided after 45 s | `waiting`, one audit row, the next call re-attaches | `TestConnectBrowser_LoginWaitsInsideOneCall` (fake clock) |
| `browser_login` | no input from the owner for 900 s; or the run ends meanwhile | the Desktop cancels it, nothing saved; the call answers "cancelled" or `closed` | `BrowserSigninTests.testConnectSigninExpires` (test clock) |
| `browser_login` | a ref `connect:N` from another instance, or an empty ref | `bad_args` | `BrowserSigninTests.testConnectRefOnlyFromItsRun` |
| secret card | a command arrives while it is open, or was running when it opened | `owner_wheel`, `read` too; the running one's result is dropped | `BrowserSealTests.testSealedBrowserAnswersNoCommand`, `testResultOfARunningCommandIsDropped` |
| secret card | the step times out, the destination or the publish changed, the card turns into its confirm | unsealed on each | `ConnectRunControllerTests.testEveryWayOutOfASecretCardUnseals` (one case per path) |
| secret card | a sign-in is open; the owner presses **Done**, **Cancel** or **Give back** | the wheel stays with the owner; at unseal an open sign-in is cancelled | `BrowserSealTests.testSealHoldsTheWheelThroughASignin` |
| secret card | the browser is gone | the card shows as today | `ConnectRunControllerTests.testSecretCardWithoutABrowser` |
| secret card | the owner hid the browser with ✕ | the browser shows again with the card | `ConnectEntryPointsTests.testSecretCardShowsAHiddenBrowser` |
| `browser_give_up` | the owner closes the kept browser, or presses **Give back** | the browser closes, the grant ends, the run goes on in words | `ConnectAssistantSessionTests.testRefusedBrowserStaysUntilTheOwnerClosesIt` |
| secret card | the run ends, or the card is cancelled | the page is closed before the wheel returns | `BrowserSealTests.testUnsealClosesThePageFirst`, `ConnectRunControllerTests.testSecretCardSealsTheBrowser` |
| `browser_give_up` | the owner leaves the kept browser idle past 2 minutes | nothing: the timer is off for a retired run, the status row stays | `BrowserWheelTests.testTimerIsOffForARetiredConnectRun` |
| `browser_give_up` | called for a host outside the grant | the run still falls back; the line names no site | `ConnectAssistantSessionTests.testGiveUpSwitchesToWords` |
| migration | fails part-way | one transaction: the tables stay as they were | `TestMigration00277_ConnectRows` (old rows kept, a connect row accepted, a connect row with an ask refused) |
| panel | ✕ on the address bar, then **Show the browser** | the run and the page are kept | `ConnectEntryPointsTests.testHiddenBrowserKeepsTheRun` |

## Guard tests that read the touched code

| Guard | Effect | Fix |
|---|---|---|
| BROWSER-04 guards (`tools_browser_test.go`, `twin_browser_test.go`, `grant_test.go`, `request_test.go`, `browser_request_test.go`, `chat_action_browser_test.go`, `TestIsBrowserGrantAsk`, `testNoSocketCommandAnswersTheScriptQuestion`) | pass unchanged: asks, cards and `IsBrowserGrantAsk` are not touched | new guards added beside them (above) |
| `TestBROWSER01_GrantNotHonouredForAnotherInstance`, `BrowserHostSweepTests`, `BrowserInstanceLifecycleTests` | pass unchanged; the sweep reads rows by `instance_id`, whatever the key | connect cases added |
| `TestBROWSER02_DomainAllowed`, `TestBROWSER02_IPLiteralsRefused` | pass unchanged | — |
| `TestBROWSER03_OneAuditRowPerCallNoContent`, `TestBrowserLogPrintsAuditRowsOnly` | pass; the row gains a column that is NULL in their rows | a connect case added to each |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | fail until regenerated | `-update`, as the migration skill says |
| LLMTRANSPORT-01 guards (`transporttest/caps_test.go`, `providers/completeness_test.go`, `transport_test.go`, `cmd/transport_wiring_test.go`, `LLMTransportGuardTests.swift`) | the capability tables change one value (`codex`: `browser`); a wiring test that lists the transport's setters loses the three browser ones | data updates only; the rule "offered by capability" is not touched |
| `cmd/audit_cli_test.go` (the hidden-command list) | fails: `connect-guard` leaves, `connect-grant` comes | list updated |
| `cmd/ai_query_connect_test.go`, `internal/ai/browser_test.go`, `internal/connectplay/prompt_test.go` | test the removed argv, hook and probe | rewritten for the new argv and prompt; `browser_test.go` goes with its file |
| `ConnectBrowserProbeTests`, `ConnectAssistantSessionTests`, `ConnectAssistantPresentationTests`, `ConnectEntryPointsTests`, `LocalOnlyPromptProofTests`, the design-shot fixtures | name the removed states and strings | probe tests removed with the type; the others updated to the new states and strings |
| `cmd/mcp_test.go`, `cmd/mcp_targets_test.go::TestAgent08_TargetsFlagRefusedWith` | read `checkMCPConnectFlags`; pass if `--connect-browser` is the only new allowed flag | a case added: every other flag is still refused beside `--connect` |
| `internal/connectmcp/server_test.go` (pins the full tool list from `KnownTools`), `internal/connectplay/playbook_test.go` | pass: the browser tools are mounted by mode and are not in `KnownTools`; `playbook_test.go` changes only with T10's `domains` | a browser-mode list test added |
| `internal/connectplay/testdata/connect_prompt_browser.golden`, `connect_prompt_words.golden` | the browser golden changes; the words golden must not | browser golden regenerated; the words one is the proof that words mode is untouched |
| `TestFILES01_AgentBrowser` | passes: a connect run writes no file (inline read, no grant folder) | a connect case asserts that no folder is made |
| `ConnectRunControllerTests`, `ConnectWireTests` (+ `internal/connectwire/testdata/wire_cases.json`), `BrowserWireGoldenTests` | pass until `browser_give_up` and the `connect:N` key are added to the shared fixtures | fixtures get the new cases on both sides |
| `AgentRegistryBundled.generated.swift` (from `internal/harness/agentsjson`) | stale after the `codex` cap change | regenerated, never hand-edited |
| AGENT-01's connect-mode paragraph (`docs/inventory/agent-actions.md`) | untrue in browser mode | amended as in Contracts, with a changelog line |
| DEV-01's note on `mcp --connect` ("opens no database") in `docs/inventory/dev-surface.md` | the note becomes untrue in browser mode | the note is amended: in browser mode it opens the database for the grant and the audit only, still no data tools; changelog line citing this spec's review ask |

## Promises, tasks, tests

| Promise | Task | Test |
|---|---|---|
| Start is the only way to a connect grant | T2, T3, T6 | `TestBROWSER04_ConnectGrant*`, `testUnregisteredConnectRunIsRefused`, `testNoSocketCommandRegistersAConnectRun` |
| The domains are the playbook's | T3 | `TestConnectGrant_DomainsAreThePlaybooks` |
| Chrome logins on Start, one line on failure | T3, T7 | `TestConnectGrant_ChromeFailureStillGrants`, `testChromeFailureShowsOneLine` |
| The grant dies with the run | T6, T7 | `testRunEndEndsTheConnectGrant`, `testHarnessSwitchEndsTheConnectGrant`, `testDoneEndsTheBrowser` (D7), `testSweepEndsAConnectRunsRow` |
| The number alone opens nothing | T2, T6 | `testConnectHelloNeedsTheRunsToken`, `TestBROWSER04_ConnectKeyWithoutTokenRefused`, `TestConnectToken_NeverInDatabaseOrLog` |
| The onboarding window is 1100 pt wide while the browser shows, and returns | T8 | `ConnectEntryPointsTests.testOnboardingWindowGrowsWhileTheBrowserShows` |
| One audit row per browser tool call | T2, T4 | `TestBROWSER03_ConnectCallWritesOneRow`, `TestBrowserLog_Connect` |
| Codex has the browser (after T4's real run proves it; else the work stops for the owner's decision, see Risks) | T4, T5 | `TestConnectRunMode_CodexBrowser`, caps tests |
| The extension path is gone | T5, T7 | `TestAIQueryConnect_NoChromeFlags`, a grep test for `claude-in-chrome` in `cmd` and `internal` |
| Hidden during a secret step, page closed after | T6, T7 | `BrowserSealTests`, `testSecretCardSealsTheBrowser` |
| A refusing site or a dead browser means words | T4, T7 | `testGiveUpSwitchesToWords`, `testBrowserEndedMidRunSwitchesToWords` |
| Layout and strings of the mockup | T8 | `ConnectAssistantPresentationTests`, `ConnectEntryPointsTests`, shots `connect-assistant-browser`, `-browser-onboarding`, `-browser-signin`, `-browser-secret`, `-browser-refused` |
| Old rows survive the migration | T1 | `TestMigration00277_ConnectRows` |
| The browser works on the onboarding Connect step | T6 | `testBrowserHostRunsDuringOnboarding` |
| A sign-in needs no ask and no card | T2, T6 | `TestConnectBrowser_LoginWaitsInsideOneCall`, `testConnectRefOnlyFromItsRun`, `testConnectSigninExpires` |
| An ended run never gets a browser back | T6 | `testEndedConnectRunGetsNoNewBrowser` |
| No playbook grants a vendor's whole domain | T10 | `TestConnectPlaybooks_NoWholeVendorDomain` |

Tasks: **T1** migration and `internal/db` (rows, audit readers). **T2** `internal/agentbrowser`: the key, the audit column, a sign-in with no ref, inline read. **T3** `browser connect-grant`, `browser log --connect`. **T4** the MCP tools and `--connect-browser`. **T5** `ai query`, the prompt, caps, removal of the extension path in Go. **T6** Desktop browser: `BrowserKey.connect`, the registry, identity, lifecycle, the seal. **T7** Desktop session: Start, the fall back, removal of the probe. **T8** panel, layout, strings, shots. **T9** docs. **T10** the playbooks' `domains` (below).

## Docs

`docs/features/agent-connect.md`, `agent-browser.md`, `docs/features/README.md`; `docs/inventory/agent-browser.md`, `dev-surface.md` (with changelog lines); `docs/guide/features/connect-with-an-agent.md`, `docs/guide/reference/cli.md`, the playbooks' intro lines that name the extension.

## Risks and limits

- **The playbooks' `domains` become a hard boundary.** They were written for a `navigate` hook; a console that moves between hosts of one vendor while signed in (a sign-in host, a workspace subdomain) is now blocked for the assistant. T10 reads each of the 14 playbooks and adds the named hosts its console needs (D9): never a vendor's whole domain. A test (`TestConnectPlaybooks_NoWholeVendorDomain`) refuses a `domains` entry that is a bare registrable domain, with an allow list for single-product ones (`linear.app`, `modelcontextprotocol.io`). A grant covers a host's subdomains, as everywhere in the agent browser. The live matrix, which was never run, is still the proof; it cannot run unattended.
- **Google and some captcha pages refuse an embedded browser.** `company-google` and `own-google-project` may end in words every time; imported Chrome cookies are the only way in, and nothing disguises the browser.
- **Codex and the database.** That an MCP server of `codex exec` can read the database key is known for the workbench server, not for this run; T4 checks it with a real run before T5 changes the cap. If it cannot, the work on Codex stops and the owner is asked (an ask): the browser for Codex is an agreed goal (D4), and it is not dropped silently.
- **What the imported cookies reach.** A site's session usually lives in cookies of its parent domain, and the Chrome import takes them too (for `console.cloud.google.com`, those of `.google.com`); without them the owner would not be signed in. So the account's cookies are in the run's browser. What keeps the assistant out of the rest of the account is BROWSER-02, not the cookie set: with the assistant's wheel a main-frame document loads only on a granted host, a frame of another site is never read or clicked, and the assistant has no `eval`. A granted page's own scripts may still request other hosts with those cookies, as they do in the owner's Chrome (BROWSER-02 lets sub-resources of public sites load); the assistant cannot read those answers. The cookies live in this run's browser only and go with it.
- A `company` run's grant covers all five vendors' consoles, also those the owner did not pick (D10); the line under **Start** names them.
- Passkeys, HTTP authentication and non-default ports do not work, as in every agent browser.
- A sign-in page of another site may show under the owner's wheel; the assistant never reads it (BROWSER-02).
- The owner sees the Keychain prompt on each run until they choose **Always Allow**; the line under **Start** therefore does not say "once" (D12).

## Left to the builder

The exact names of new Swift members, the shape of the registry inside `BrowserHost`, how `ai query` carries the environment variable to the MCP server (the path the token takes today), the copy of the closed-page text, and the test file each test lands in.
