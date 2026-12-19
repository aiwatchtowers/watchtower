# Agent browser

A workbench session or the main AI Chat can work in a real browser on the owner's behalf, with exactly the access the owner granted, and pay few tokens per step. The browser is a `WKWebView` inside the Watchtower Mac app, shown in a panel beside the session or the chat. Board #3215; design: [docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md](../superpowers/specs/2026-12-18-webkit-agent-browser-design.md) (with "Amended during implementation" notes), plan: [docs/superpowers/plans/2026-12-18-webkit-agent-browser.md](../superpowers/plans/2026-12-18-webkit-agent-browser.md). Contracts: [docs/inventory/agent-browser.md](../inventory/agent-browser.md) (BROWSER-01..07). The first engine (Chrome through Playwright, board #2816) is gone.

## Shape

```
agent ── Bash ──▶ watchtower browser <verb>   (cmd/browser_verbs.go, internal/browserwire client)
                    └─ JSON lines over <workspace db dir>/browser.sock (0600)
                         └─▶ Watchtower.app: BrowserHost ─ one BrowserInstance per session:N / chat:N
                                              └ WKWebView, content rules, navigation delegate, panel
```

- **Parts.** Go owns the grant rows, the audit and the verbs' text; Desktop owns the web view, the domain boundary, the wheel and the panel. The Desktop never takes the domains from the socket: it reads `granted_domains` for its instance from the database. The Go side opens the socket only for a verb; with Watchtower closed there is no browser (exit 3).
- **Socket.** `internal/browserwire` (JSON lines, protocol `v=1`, at most 1 MiB a line): a hello, then one request and one response. Error codes: `no_desktop bad_hello unknown_key off no_grant outside_grant owner_wheel timeout crashed closed bad_args failed`. Exit codes: 0 ok, 2 a refusal the agent can fix (`no_grant`, `outside_grant`, `owner_wheel`), 3 Watchtower is not running, 1 anything else.
- **Verbs** (`cmd/browser_verbs.go`): `open <url>`, `read [--mode outline|aria|text|tables|links] [--find] [--offset] [--max-chars]`, `act <ref> click|type|press|select [text]`, `eval <js>`, `screenshot`, `login <host>`. Every verb adds `page dialog: <kind> "<text>"` lines when a dialog was handled. The owner's verbs: `enable|disable --workbench N | --chats` (refused under an agent, AGENT-07), `status [--workbench N]` (the switch, whether Watchtower runs, the live grants) and `log --session N | --chat N` (an unfinished call prints "unfinished"). Large results go to `<workspace db dir>/browser/grant-<id>` (0700); Desktop and Go make it, and Desktop removes it when the grant ends (`BrowserGrantFolders`).
- **Timeouts.** Hello 5 s. `open` has a 30 s budget, `act`, `read`, `eval`, `screenshot` 15 s; the client waits the budget plus 5 s. `open`, `act` and `login` first wait up to 60 s for the wheel (`WheelWait`). A Codex tool timeout is not set by our install (Codex's own default applies); a cut wait loses nothing, the agent runs the verb again.
- **Messages.** No Watchtower: "The agent browser runs inside the Watchtower app. Open Watchtower and try again." Watchtower closing mid-call: "Watchtower closed during the call; the page is gone." A Codex sandbox that blocks the socket: "the Codex sandbox blocked the connection to Watchtower".

## Who may use it

`agentbrowser.Identity` resolves the key before dialing, and Desktop checks it again on hello (the session row is live, or the conversation exists with no context type, and the switch is on):

- a workbench session: `WATCHTOWER_TERMINAL_SESSION_ID`, trusted only when the cwd lies inside a live folder of that session's workbench (terminal and chat mode alike). The key is `session:N`.
- the main chat: `WATCHTOWER_CHAT_CONVERSATION_ID` (set in `claudeEnv`), trusted only when the cwd is that chat's own folder (`chatdir.Place`: its own `chat-work/<id>` folder, or its workbench's) and the conversation has no context type (`agentbrowser.BigChat`, `ChatKey`). A chat with a context type is refused: "the agent browser works only in the main AI Chat and in workbench sessions, not in this chat". The key is `chat:N`.
- `ResolveKey` tries the session first, then the chat: the session wins whenever its id passes the folder check (the cwd lies in a live folder of its workbench, or in a linked worktree whose checkout is that folder's own), also for a chat that runs in the workbench's own folder. The chat key is used only when the session id is missing or fails that check (`TestBrowserSession_SessionBeforeChat`). It is a precedence with a folder check, not a refusal.
- neither: "run this from a Watchtower workbench session or the main AI Chat".

This keeps an agent off another session's browser by mistake. A hostile process of the same macOS user can read other processes' environment; no token is added, as every `watchtower` command has the same limit.

The switches: `projects.agent_browser` per workbench (default on, migration 00246; the workbench header's ⋯ menu, **Project Setup…**, group **Agent**, row **Agent browser**) and `agent_browser_settings.chats` for the chats (Settings, Profile, row **Agent browser in chats**). Off closes this workbench's open browsers and the verbs answer `off`; it needs no new session.

## The request (`browser_request`)

`browser_request(hosts, reason)` (`internal/tools/browser_request.go`, flow in `internal/agentbrowser/request.go`) files the owner's question and waits for the answer. It is a read tool: what it files is the question itself, so there is no proposal before it and no trust to grant. It is in the registry next to the workbench tools, always on the workbench surface, and of the chats on the big one only: surface `main` and a conversation with no context type (`agentbrowser.BigChat`), not the target chat and not the chats embedded elsewhere. A chat's server has it only when started with `mcp --chat --chat-browser` for such a chat; `claudeSessionOptions` passes the flag when the chat has its built-ins: a Codex chat has no shell for `watchtower browser`, so it has no browser. The tool checks the binding and the stored conversation again at each call. The chat's mcp-config gives the watchtower server a 20 min tool timeout, longer than the card.

| Caller | Files | Waits | Nobody answered | Call stopped |
|---|---|---|---|---|
| workbench session | an owner ask | 2 min | "waits for the owner, ask #N"; the next call takes the ask over | the ask stays |
| Claude's big chat | a `browser_grant` card | 15 min (`chat.GateApprovalTimeout`) | the card is closed, "not answered within 15 minutes; ask again when needed" | the card is withdrawn |

- **Cards.** `browser_grant` and `browser_signin` (`watchtower browser login` in a chat) are `agent_actions` rows with args `{"hosts", "reason", "instance_key": "chat:N"}`. Only `internal/agentbrowser` files them (`Tool.OwnerCard`: no surface lists them, `Propose` refuses them, they can never be trusted). The owner answers with `watchtower actions approve <id> --patch '{"answer": <the asks.Answer JSON>}'`; an approve without an answer is refused and the row stays pending; Reject is the refusal. The stored answer names who gave it (`answered_by`), and the mark is not optional: the owner's entry points (`actions approve`, the Inbox's socket approve, the linked phone's `chat_action_answer`) add `owner` through `Registry.OwnerPatch`, and a patch that reaches the registry without it is refused with the card still pending. The same BROWSER-04 check runs on the reader's side.
- **The cards on the Mac and the phone** are one view (`ChatUI` `AgentActionCard+Browser.swift` over `ChatWire.BrowserCardProposal`). The grant card shows every site (never clipped: Allow covers them all), the agent's reason as plain text (clipped behind **Show all** when long), an editor that grows with its list, says that a site includes its subdomains and, while open, stands in place of the sites asked for, a line that the cookie options come on top of the saved logins, the four options and **Deny**. The sign-in card on the Mac has **Done**, **Cancel** and, where the screen gives the card an open-panel closure (`ChatApprovalServices.openBrowserPanel`), **Open the panel**; with no closure there is no such button.

  | Screen | Grant | Sign-in |
  |---|---|---|
  | Mac chat and standalone cards | options, sites, Deny | Open the panel (with a closure), Done, Cancel |
  | iPhone chat | options, sites, Deny | Cancel, "Sign in on your Mac" |
  | iPhone Inbox | Deny, and where to allow | Cancel |

  The phone's option travels as `answer` in `chat_action_answer` (the shape of the Mac's patch). The hub takes it for `browser_grant` only, builds a fresh patch from known fields (`agentbrowser.PhoneGrantAnswer`: 8 KiB at most, one known option, no mark) and adds the owner's mark itself. An approve with no answer (an older phone) is refused and the card stays pending; an older hub ignores `answer` and refuses the same way, so a new phone shows that line and keeps the options.
- **Who settles a card.** The Mac (`actions approve|reject`), the Inbox (`inbox.act`), the phone (`chat_action_answer`) and the waiting call (withdrawn, timed out, replaced by a newer sign-in) each move the row only from `pending`: the first wins, and the others are told the card is settled. A card its own call closed shows its reason and no buttons.
- **One open question per instance.** The ask or card and its `browser_grants` row are one transaction. A request that finds this instance's unanswered row waits on that one. When that question does not cover the requested sites, the answer says which sites it is for. A row whose answer is dead (declined, withdrawn, Watchman's) is ended first. Only a session of the server's own workbench may ask.
- **An older grant stays in force** until a newer one is answered. A refused newer one changes nothing; an allowed one replaces the older whole (highest id wins), so the agent lists every site it still needs. While an allowed one is being installed, a verb that names no site (`read`, `act`, `eval`, `screenshot`) answers that the browser is still being set up, so it never runs on the older grant's pages. Go never ends a granted row: the Desktop ends the replaced one once the newer is installed.
- The workbench's switch is read at each call, so turning it on needs no new session.
- **Watchtower closed or restarted, or the owner's Stop,** is noticed while the question waits, not only at the answer: the call asks every 10 s with `status`, which opens no browser, then ends with a message that says so and ends the question nobody can use any more (an answer that was already given stays). With no browser for the key the wire cannot tell a Stop from a restart, so one message names both. A signature check that did not finish says nothing about the Desktop and is repeated at the next check; no check lasts past the question's deadline.
- **The agent's process ends the wait.** `mcp.Server.ServeStdio` cancels the calls that wait for the owner (`tools.Tool.WaitsForOwner`, only `browser_request` today) when its stdin ends and on SIGTERM or SIGINT: a chat's card is withdrawn, a session's ask stays. Every other call runs to its end when stdin ends, so a write in flight still lands and is recorded; after a signal it has 5 s for that, then its context ends and the server leaves 2 s later at most. Only SIGKILL skips this.

| Race | Who wins |
|---|---|
| two requests of one instance | the first commit files; the other gets its row |
| the card's expiry or a stop, and the owner's answer | whoever settles the pending card first; an answer that was first counts |
| two calls waiting on one card | the newer call takes the card over (its row's `created_at` moves forward, which marks the owner); only its owner may expire or withdraw it, the older one just stops waiting |
| two readers of one answer | one writes the decision (`SetBrowserGrantDecision`) and installs; the other reads it |
| Watchtower closes or restarts during the wait | the call or the Desktop's sweep ends the unanswered row, whichever is first; the agent hears the closed or restarted message either way |
| the chat's process is killed (SIGKILL) | the card and row stay; the next request takes them over |

## Grant, boundary and wheel

- **Grant** (`browser_grants`, migration 00245). One row per instance and request: `ask_id` (workbench) or `action_id` (chat card), `instance_key`, `instance_id` (the Desktop instance's UUID), `domains`, `granted_domains`, `cookie_source`, `signin_domains`, `granted_at`, `ended_at`. A grant lives only as long as the Desktop instance it was filed for (BROWSER-01): Desktop ends it on **Stop**, when the session or the chat is gone, when the page crashes twice in a minute, when the switch goes off, and at its start for every row whose `instance_id` is no live instance. The Go reader may end only a never-granted row whose answer is dead (`granted_at='' AND ended_at IS NULL`). An older grant stays in force until a newer one is answered; an allowed newer one replaces it whole.
- **Answer options.** *Allow, saved logins* / *Allow, cookies from Chrome* / *Allow, cookies from Firefox* / *Allow, no cookies* (`cookie_source`); Other replaces the hosts. Logins are kept in `browser_logins` (one row per registrable domain, storage state); the import runs only when the owner picked it, only from the owner's own profiles; the Keychain read asks only for `Chrome Safe Storage` (PLANUSAGE-01's one exemption). Cookies are loaded into the instance's non-persistent `WKHTTPCookieStore`; there is no profile folder.
- **Boundary** (BROWSER-02). A `WKContentRuleList` per grant blocks everything, then `ignore-previous-rules` with a `url-filter` for each granted host (media rules need macOS 27+), and the navigation delegate cancels every main-frame and subframe navigation, and redirect, off the grant; a main frame shows the blocked page naming the host. Popups never open a window, downloads are refused, other schemes than `https`, `http`, `about:blank` and the start page are cancelled. IP literals and public suffixes are never granted. A verb that ends outside the grant answers `outside_grant` and says nothing of the page. Plain http pages are allowed (`NSAllowsArbitraryLoadsInWebContent`, set in `scripts/build-app.sh`; it covers every web view of the app), so a login or cookie on an http page travels unencrypted.
- **Wheel.** `agent` or `owner` per instance. The owner's click or key in the page takes it; **Take over** does too; **Give back to agent** or 2 minutes without owner input returns it (not while a sign-in is open or the page is on a sign-in host). While the owner has it, `open`, `act` and `login` wait, then answer `owner_wheel`.
- **Sign-in.** `login <host>` opens a sign-in for a host the grant covers (it may follow a server redirect to an already allowed sign-in host). The owner signs in in the panel, then **Done** or **Cancel**; both give the wheel back and also answer the sign-in's ask or card, the first answer wins. **Done** saves nothing by itself: the agent's next `login <host>` call finds the sign-in done and writes the login (`signin.go` `saveSignin`, into `browser_logins`); a first `login` while the sign-in is open only reports that it waits. A host the page sends the sign-in to, or an address the owner types, outside the grant is offered once per gesture: "<from> sends the sign-in to <host>, which this browser is not allowed to open." or "<host> is not among the sites this browser may open.", with **Allow <host> for sign-in** / **Not now**. Allow writes the host into `signin_domains` (an audit row `owner_allow`), opens it only after the running command ends, never overrides a later move of the owner, and loads it only while the owner has the wheel or a sign-in is open. While sign-in hosts are in force `eval` and `screenshot` answer `owner_wheel`, `read` works only on a granted main page, and an open sign-in holds back `open` and `act`. A command that waited and finds another grant does nothing and answers `failed`: "the owner's new grant set the browser up anew before this command ran, so it did nothing; run it again" (`BrowserCommands.swift` `checkGrant`). While a sign-in is open the panel has no **Stop** and no **Take over** (`BrowserPanelView` status `.signin`: **Open the sign-in page again**, **Cancel**, **Done**); the owner ends the sign-in with **Cancel** or **Done**.

## Panel and placement

- **Code.** Services in `WatchtowerDesktop/Sources/Services/AgentBrowser/` (`BrowserHost`, `BrowserInstance`, `BrowserBoundary`, `BrowserWheel`, `BrowserSignin`, `BrowserPlacement`, `BrowserSocketServer`), views in `Sources/Views/AgentBrowser/`, the start page in `Sources/Resources/AgentBrowser/start.html`, the workbench switch in `Views/Workbench/ProjectSetupBrowserSection.swift`.
- **Model.** `BrowserPanelModel` per instance, held by `BrowserPanelCenter` (`AgentBrowserHome.panels`); `BrowserPageFacts` carries what the web view shows (url, title, loading, failure, the last act's marker). The panel has the address field, Back/Forward/Reload, the grant line, the status row ("The agent is using the browser", "You are using the browser · the agent waits", "Sign in to <host>, then press Done"), **Take over** / **Give back to agent**, **Stop** and the page. A session shows it as a panel beside the terminal, and its drawer then has two tabs, **Browser** and **Asks** (`BrowserDrawerTabs`). The chat's inspector has **Artifact**, **Sources** and **Browser** tabs, shown as tabs only when more than one is open (`ChatInspectorContent`); the chat toolbar carries the chip (`ChatView`).
- **Opens by itself** once per browser. For a session only where there is room beside the terminal (the rule of a new ask); in a chat it opens in front of the conversation; `login` does not open it. An ask and the browser never push each other out. The chip ("🌐 browser", "🌐 sign-in") shows while there is a page or an open sign-in and opens the panel. **Stop** closes the page, ends the grant and shows the start page.
- **Placement** (`BrowserPlacement`). The page stays in the panel while its window is really visible (shown, not minimised, the app not hidden, not fully covered), an inactive app included. Otherwise it sits in a transparent helper window on screen behind the others (alpha 0, ignores the mouse, never hidden), with WebKit's occlusion detection switched off through a guarded private switch (`_setWindowOcclusionDetectionEnabled:`). If the switch is missing, hidden pages sleep.

## Writers and who wins

| Data | Writers | Race |
|---|---|---|
| `browser_grants` insert | Go `browser_request`, one transaction with the ask or card | two requests at once: the second gets the first's ask |
| `granted_domains`, `cookie_source`, `granted_at` | Go, the first reader of the answer | guarded `UPDATE … WHERE granted_at='' AND ended_at IS NULL`; the loser re-reads |
| `signin_domains` | Desktop only, the owner's Allow | only on a granted live row; Stop and Allow run on the main actor in order |
| `ended_at` | Desktop for a granted row; Go only for a never-granted row whose answer is dead | the guard makes an ended row never become granted: the end wins |
| `browser_logins` | Go (`login` Done, save) | last write wins, single-row upsert |
| `browser_audit` | Go CLI inserts a row (`ok=NULL`) and updates `ok` and `bytes_out` when the call ends; the Desktop inserts `owner_allow` rows (`BrowserGrantStore.allowSignin`) | different rows; one writer per row |
| `browser_sign_ins` | Go (`InsertBrowserSigninTx`, with the sign-in's ask; a chat card writes none) | one row per ask, once |
| `agent_actions` card (`browser_grant`, `browser_signin`) | Go files it; the owner, the waiting call and the sweep settle it; when a grant ends the Desktop fails the cards still pending (`BrowserGrantStore.end`: "withdrawn: the browser grant ended before it was answered") | the first move from `pending` wins |
| `owner_asks` row | Go files it, and withdraws a sign-in's ask; the owner answers; Done and Cancel in the panel answer a sign-in's ask; when a grant ends the Desktop withdraws the asks still open (`BrowserGrantStore.end`) | the first answer wins |
| `projects.agent_browser`, `agent_browser_settings` | `browser enable|disable`, the Settings switch | last write wins; Desktop re-reads after its write |
| skill files, allow line | devpack install and **Re-run Setup** (`workbench resync`; one press covers every folder of the workbench) | the digest rules; an edited copy is never overwritten |

## Install

The skill `watchtower-browser` (`devpack.BrowserSkillName`) and the allow line `Bash('<abs bin>' browser:*)` (`InstallBrowserPermission`) are written with the workbench install in each folder; the chats get the skill from `internal/skills/shipped/`. A chat's gate lets one plain browser verb line run without a card (`connectorpolicy` `browserCall`): the running binary, no secret in it, one of `open`, `read`, `act`, `eval`, `screenshot` or `login`; a word after the verb may be one pair of single quotes, and flags are only `--json --mode --find --offset --max-chars`. The chat step shows the command as the model wrote it; the shell is given the running binary's path. A line with a binary path that holds an apostrophe gets a card. `UnregisterBrowserMCP` removes the old `watchtower-browser` MCP entry, only if it is ours (a local-scope entry with an absolute `watchtower` binary and the args `mcp --browser…`); a folder or workbench removal and **Re-run Setup** call it, and a failure there is a warning, not a failed resync. A foreign entry of that name is left alone, silently.

## Failure paths

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| any verb | Watchtower is not running | exit 3 with the message above | `TestBrowserVerbs_ExitCodes` |
| any verb | no identity | refused before a socket call | `TestBrowserVerbs_NoIdentity` |
| any verb | bad arguments found by the verb's checks (`call.check`) | exit 1, `bad_args`, a refused audit row (`ok=0`); an unknown verb, a bad key and what cobra's own argument count catches (`open` with no address) write none | `TestBrowserVerbs_BadArgs` (cmd: exit code; `internal/agentbrowser`: one row per call of a known verb) |
| any verb | the Codex sandbox blocks the socket (and the database cannot be opened) | exit 3 with the sandbox message; the same refusal without it is exit 1 | `TestBrowserVerbs_SandboxBlocksTheDatabase` |
| a verb | the process stops, or the browser closes under the call | the row stays `ok=NULL`; `log` prints "unfinished" | `TestBrowserLogPrintsUnfinished`, `TestBrowserAudit_UnfinishedRow` |
| a verb | the audit row cannot be written | the call does not run | `TestBrowserAudit_NoRowNoCall` |
| `log` | unknown session | succeeds and prints "no browser calls recorded for session N"; only a missing `--session`/`--chat` is an error | `TestBrowserLogUnknownSession` |
| `enable` / `disable` | under an agent | refused | `TestBrowserEnableRefusedUnderAnAgent`, `TestBrowserDisableRefusedUnderAnAgent` |
| folder remove, workbench delete | an old `watchtower-browser` entry | removed if ours | `TestWorkbenchRemoveTakesTheOldBrowserMCPEntry` |
| Re-run Setup (`workbench resync`) | an old entry | removed; a failure still installs | `TestResync_RemovesOldBrowserMCPEntry`, `TestResync_OldBrowserMCPEntryFailureStillInstalls` |
| Watchtower closed, restarted, Stop | the instance is gone | the sweep ends the rows; the agent's call or `browser_request` hears it | `BrowserHostSweepTests`, `BrowserInstanceLifecycleTests`, `TestBROWSER01_GrantNotHonouredForAnotherInstance` |

Every call of a known verb has one `browser_audit` row, no content. A call refused before its grant is used (bad arguments, the switch off, no Desktop, no grant) gets one row written at once with `ok=0` (`auditRefusal`). Any other call gets its row with `ok=NULL` before the browser is asked (a call whose row cannot be written does not run), finished when the call ends. The Desktop adds `owner_allow` rows of its own. Failures without a row: a command line that cannot be parsed, a caller that is no session or chat with the browser, a start that failed, a database that cannot be opened or written, a failed read of the caller's session or chat, a process killed before its row. An unfinished row stays `ok=NULL`.

## v1 limits

- Watchtower must be open: no Desktop, no browser.
- A corporate proxy is untried.
- A page that sleeps (WebKit's occlusion switch missing, so a covered window counts as hidden) loses animation frames; timers and input go on and every command still ends in its time (`BrowserWebView.stopsWhenCovered`, `testSleepingPageAnswersEveryCommand`).
- The owner's own navigation during a running `act` can shape its answer.
- The engine uses private WebKit API (the occlusion switch; `_killWebContentProcessAndResetState`, without which no sign-in opens) and was tried only on macOS 27.
- A write in a chat has only 2 s after SIGTERM (`chat.stopProc`).
- The owner's Stop and a restarted Watchtower look the same to Go, so one message names both.
- An old `mcp --browser` process still alive across the update keeps its Chrome until its session ends (by reading the code, not verified).
- A folder that had the old browser keeps the old MCP entry, and gets the skill and the allow line, only on a manual **Re-run Setup** (the header's ⋯ menu; `workbench resync`), once per workbench: it covers all its folders.
- The suggested command in an answer (`run it as: …`) does not carry `--workspace` or `--config`.
- Codex chats have no browser. A Codex workbench session has the CLI, but its sandbox may block the socket.
- Not on the phone. No Safari import. No MDM key forbids it.
