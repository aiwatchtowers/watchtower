# Agent browser in Watchtower (WebKit) — spec

**Board:** #3215 (spike #3216). **Design (approved, ask #2750):** [docs/design/mockups/webkit-agent-browser/design.md](../../design/mockups/webkit-agent-browser/design.md), mockups [panel.html](../../design/mockups/webkit-agent-browser/panel.html) and [start.html](../../design/mockups/webkit-agent-browser/start.html). **Spike:** [docs/research/2026-12-18-webkit-agent-browser-spike.md](../../research/2026-12-18-webkit-agent-browser-spike.md). **Replaces the engine of:** [2026-12-12-agent-browser-design.md](2026-12-12-agent-browser-design.md) (#2816) and [docs/features/agent-browser.md](../../features/agent-browser.md).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The owner sees the agent's browser on the right of the session, where asks open, and can step in (click, type, sign in) | ask #2741 |
| D2 | The browser is a WebKit view inside Watchtower, not Chrome; before a grant the agent pays for one tool only | ask #2742 |
| D3 | Chrome is replaced completely, no fallback engine. When Watchtower is not running, commands answer "open Watchtower". Why WebKit: native, the owner can step in, later the iPhone | ask #2743 |
| D4 | Spike first (done, #3216: option C holds) | ask #2744, ask #2745 |
| D5 | Playwright's injected script is vendored for snapshots and element finding | ask #2746 |
| D6 | The owner takes the wheel with the first click or key on the page; it goes back by **Give back to agent** or after 2 minutes without the owner's input | ask #2748 |
| D7 | The agent drives the browser through the CLI (`watchtower browser …`), not MCP tools; MCP keeps only the grant ask (`browser_request`). In the chat, Bash is allowed for these commands | ask #2748 |
| D8 | A built-in start page explains the browser before the agent opens anything | ask #2747 review, design |
| D9 | The main chat gets the same browser, in a panel on the right of the chat | ask #2747 review, design |
| D10 | A shipped skill `watchtower-browser` teaches any agent how to use it | conversation, design (ask #2750) |
| D11 | On by default, with an on/off switch per workbench; one browser per session | conversation, design (ask #2750) |
| D12 | The first time the agent opens a page, the panel opens by itself on a **Browser** tab next to **Asks**; it has back / forward / reload, the address, the grant line, the status line, and a marker where the agent last clicked | design (ask #2750) |
| D13 | `browser_request` returns when the owner answers. Spec bound: in a chat it waits up to 15 minutes (the chat card limit, §9.1); in a workbench session up to 2 minutes, then it returns "waits for the owner, ask #N" and the answer reaches the session as the usual answered-ask line | design (ask #2750) |
| D14 | ask #2742's "only one tool before a grant" is superseded by D7: no browser tool is in context at all (CLI), and `browser_request` is the one MCP tool, always listed | ask #2748 |
| D15 | The design said "running sessions change after a restart" for the switch; the spec makes it stronger: the switch acts at once on running sessions too (§11) | design (ask #2750), §11 |
| D16 | In the big chat a browser verb with an argument in single quotes runs without a card, whatever printable text the quotes hold, except as §9.2 says | ask #2758 |
| D17 | Of the chats only the big one has the browser: surface `main` and a conversation with no context type. The target chat and the chats embedded elsewhere (idea, track, meeting, ask explain, reviewer, …) do not; a workbench session does, in its chat mode too. In a workbench session `browser_request` writes no `agent_actions` row: the ask and its grant are the record | ask #2763 |

Calls this spec makes and the review should check (not yet owner decisions): S1 a chat grant is a card in the chat, not a workbench ask (§9); S2 turning the switch off closes running browsers at once (§11); S3 the R2 exception for the browser verbs in the chat gate (§9.2); S4 the identity model (§4); S5 Codex chats get no browser (§9.3); S6 a chat-wide switch for chats outside a workbench, a chat in a workbench follows that workbench's switch (§11); S7 the owner's own clicks and typing in the panel are not audited, only the agent's commands and the hosts the owner allows from the panel (§10); S8 the owner may allow a sign-in host from the panel, open only while the owner drives, never to the agent (§7.2). S4 also changes what I said in the conversation (a secret token per session): §4 says why there is none.

## 1. Scope

In: the Desktop-hosted browser (one per workbench session and one per main-chat conversation), the socket between the CLI and Desktop, the CLI verbs, `browser_request` in the workbench MCP server and in the chat tools, the grant in workbench and chat, the owner's wheel, the panel in the session drawer and in the chat inspector, the start page, the switch, the skill, removal of the Chrome engine.

Out (v1 limits, written into the feature note):
- No browser when Watchtower (Desktop) is not running: the always-on host and the Pi get none (D3).
- No iPhone browser yet (D3 says "later").
- Codex chats get none (S5); Codex workbench sessions get it, but a Codex sandbox that forbids sockets blocks the CLI (§12, F12).
- Network log: none (WebKit gives no request list to a client; the agent reads the page).
- The system proxy applies (WebKit follows macOS proxy settings); a PAC or proxy may see the hosts.
- Cross-origin iframes are read only when their origin is in the grant (§7.3).

## 2. Parts and who owns what

```
agent's Bash ── watchtower browser <verb> ──► Go CLI ──(browser.sock)──► Desktop BrowserHost ──► WKWebView (per session/chat)
agent's MCP  ── browser_request ──► Go (workbench MCP / chat tools) ──► owner ask (workbench) or chat card (chat)
owner ──────── panel (drawer tab / chat inspector) ──────────────────────► same WKWebView
```

| Part | Where | Owns |
|---|---|---|
| `BrowserHost` | Desktop (`WatchtowerDesktop/Sources/Services/AgentBrowser/`) | the socket, one `BrowserInstance` per key, the web views, domain enforcement, the wheel, window placement, ending grants |
| `BrowserInstance` | Desktop | a `WKWebView` with its own non-persistent data store, the `agent` content world with the vendored script, the command queue |
| `internal/browserwire` | Go | the wire types and the client (dial, hello, call, errors); golden fixtures shared with Swift tests |
| `internal/agentbrowser` | Go, reworked | session resolution, grant filing and reading, cookie import, output limits and page marker, audit |
| `cmd/browser*.go` | Go | verbs `open read act eval screenshot login` (new) and `enable disable status log` (kept) |
| `browser_request` | Go, workbench MCP tools and chat tools | files the grant ask or card |
| skill `watchtower-browser` | `internal/devpack/workbenchskill/` + chat shipped skills | how an agent uses the browser |

The instance key is `session:<terminal_sessions.id>` or `chat:<conversation id>`. One instance per key (D11).

## 3. The socket

- Path `<workspace db dir>/browser.sock`, mode 0600, directory as for `owner-confirm.sock`. Started at app launch with `startHostServices`, stopped on `willTerminate`. A stale file is replaced; a live server already holding it means a second Desktop for the workspace: the second one runs no browser and logs it (F9).
- Peer check: `getpeereid` uid equals the owner's, else the connection closes. The CLI checks the other side as `ownerconfirm` does: the peer's audit token is the signed Watchtower app (`internal/ownerconfirm/signature.go`, reused), else it refuses with "not the Watchtower app".
- Framing: JSON lines as `connectwire` (1 MiB per line; results larger than that are written by Desktop to the grant folder and the line carries the path). First line `hello {v, key, cwd, pid}`; reply `{ok}` or `{ok:false, error}`. Then `request {id, cmd, args}` / `response {id, result | error {code, message}}`. Several connections at once (one per CLI run); calls of one instance run one at a time in order (§6.4).
- Error codes: `no_desktop` (client side, dial failed), `bad_hello`, `unknown_key`, `off`, `no_grant`, `outside_grant`, `owner_wheel`, `timeout`, `crashed`, `closed`, `bad_args`, `failed`. An error of a command that was dropped before it ran carries `not_run: true`, so the audit can tell it from one with an unknown outcome.
- Timeouts: hello 5 s; per call `open` 30 s, `act` 15 s (action plus settle), `read`/`eval`/`screenshot` 15 s, client deadline = call budget + 5 s, plus the 60 s wheel wait (§8) for `open`, `act` and `login`. If the client disconnects while its call waits for the wheel, the Desktop drops the call and never runs it late.

## 4. Who is calling (identity)

The CLI resolves its key before dialing:
- workbench session: `WATCHTOWER_TERMINAL_SESSION_ID`, trusted only when the cwd is inside a live folder of that session's workbench (today's `browserSession` rule, kept with its tests).
- chat: new env `WATCHTOWER_CHAT_CONVERSATION_ID`, set in `claudeEnv` (`internal/chat/claude_backend.go`) from the `ai session --conversation` argument; trusted only when the cwd is that chat's `ChatCwd` (its own `chat-work/<id>` folder) and the conversation has no context type (D17). A chat with one, bound to a workbench or not, is refused ("the agent browser works only in the main AI Chat and in workbench sessions, not in this chat"). A chat that runs without this variable is nobody to the CLI and gets the refusal of the next line.
- neither: refused ("run this from a Watchtower workbench session or the main AI Chat").

Desktop re-checks the key on hello: the session row exists and is live (or the conversation exists and has no context type, D17), and the switch is on: the workbench's for a session, **Agent browser in chats** for a chat (§11). The hello's `cwd` is checked again on the Desktop side with the same rule.

Threat model (S4): this stops an agent from using another session's browser by mistake and keeps every page inside its own grant. It does not stop a hostile process of the same macOS user: such a process can read other processes' environment and could also drive the owner's own browsers. The same holds for every `watchtower` command today. No token is added, because a token in the environment would be readable the same way.

> **Amended during implementation (#3215, Task 13):** `ResolveKey` takes the terminal session first and the chat second. A session id counts only when the cwd lies in a live folder of that session's workbench, or when both, mapped by `BrowserPlace` from a linked worktree to its main checkout, do (the cwd in a worktree of the folder's checkout, or the folder itself a worktree); with a relative `CLAUDE_CONFIG_DIR` nothing is mapped; a chat id counts only when the cwd is that chat's own folder (or its workbench's). So the session wins whenever its id passes that folder check, also for a chat that runs in the workbench's own folder; the chat key is used only when the session id is missing or fails the check. A chat with a context type has no browser. The browser works in workbench sessions (terminal and chat mode) and in the main chat only.

## 5. Grants (BROWSER-01, BROWSER-04)

### 5.1 Data

Migration `00246_browser_grants_v2.sql` rebuilds `browser_grants` (one transaction, per the CLAUDE.md rebuild rule):

| column | meaning |
|---|---|
| `id` INTEGER PK | grant id (folder `grant-<id>` for big results) |
| `ask_id` INTEGER NULL → `owner_asks(id)` ON DELETE CASCADE | workbench grant |
| `action_id` INTEGER NULL → `agent_actions(id)` ON DELETE CASCADE | chat grant (card) |
| `instance_key` TEXT | `session:N` / `chat:N` |
| `instance_id` TEXT | the Desktop instance's UUID (replaces `server_instance`) |
| `domains` TEXT | requested |
| `granted_domains` TEXT DEFAULT '' | what the owner allowed (Other replaces), set once |
| `signin_domains` TEXT DEFAULT '' | sign-in hosts the owner allowed from the panel (§7.2); loaded only while the owner has the wheel or a sign-in is open |
| `cookie_source` TEXT DEFAULT '' CHECK IN ('', 'logins','chrome','firefox','none') | set once with `granted_domains` |
| `created_at`, `granted_at`, `ended_at` | |

CHECK: exactly one of `ask_id`, `action_id`. Old rows are copied with `ask_id` kept, `instance_key = 'session:'||session_id`, `instance_id = server_instance`, `ended_at` set (no live instance survives the upgrade). Migration `00247_projects_agent_browser.sql`: `projects.agent_browser INTEGER NOT NULL DEFAULT 1 CHECK IN (0,1)` (D11: on for existing workbenches too). `browser_logins`, `browser_audit`, `browser_sign_ins` stay. Mirror into `schema.sql`, `TestAllTablesExist`, golden and the Swift test schema.

### 5.2 Flow

1. `browser_request(hosts, reason)` (MCP). Go asks Desktop over the socket for the instance (`ensure` creates it and returns `instance_id`; Desktop not running → "open Watchtower", D3). If the instance has a live answered grant covering the hosts: returns "allowed". If it has a pending one: returns its ask/card number. Else files the ask (workbench, `asks.KindQuestion`, `OriginAgent`, the four options of today) or the chat card `browser_grant` (§9.1) and the row, in one transaction. Then it waits for the answer (D13): in a chat up to 15 minutes, the call returning the grant result; in a workbench session up to 2 minutes, then "waits for the owner, ask #N" and the session gets the answered line as for any ask. A wait ends early on the session or chat stopping, and on the grant ending.
2. Any verb (or the next `browser_request`) reads the grant: `readGrant` (kept, BROWSER-04 reader check kept) parses the answer; the first reader writes `granted_domains`, `cookie_source`, `granted_at` with `WHERE id=? AND ended_at IS NULL AND granted_at=''` (one writer wins, others re-read). Then it builds the cookie state (`grantState`: saved logins and/or Chrome/Firefox import, kept) and sends `install_grant {grant_id, cookies}` to Desktop.
3. Desktop reads `granted_domains` for its instance **from the database** (it never takes domains from the socket), compiles the rule list (§7), installs cookies into the instance's `WKHTTPCookieStore`, and marks the grant live.
4. A grant ends (`ended_at`), written only by Desktop: **Stop**, the session ends (terminal session row closed) or the chat is deleted, the instance crashes twice (F4), the switch goes off (§11), and at Desktop start for every row whose `instance_id` is not a live instance (sweep). An unanswered ask/card of an ended grant is withdrawn (today's `EndBrowserGrantWithdrawingAsk`), and with it the open ask/card of its sign-in.

BROWSER-01 is restated: **a grant lives only as long as the Desktop browser instance it was filed for.** BROWSER-04 is unchanged and now also covers the chat card (§9.1).

## 6. Verbs

All verbs print plain text (or `--json`), exit 0 on success, 2 on a refusal the agent can fix (`no_grant`, `outside_grant`, `owner_wheel`), 3 when Watchtower is not running, 1 otherwise. Every text from a page is wrapped in the page marker (`wrapPage`, kept). Results over the inline limit go to `grant-<id>/` with the head inline (kept). One audit row per call (§10).

| Verb | Does | Answers |
|---|---|---|
| `open <url>` | navigates the instance; refuses a host outside the grant before loading | address, title |
| `read [--mode outline\|aria\|text\|tables\|links] [--find T] [--offset N] [--max-chars 4000]` | one view of the page; `outline` default (own outline, refs `oN`); `aria` = Playwright's `ariaSnapshot(mode:'ai')` (refs `eN`) | the view, paged |
| `act <ref> click\|type\|press\|select [TEXT]` | resolves the ref, scrolls into view, hit-checks, sends native input to the web view; waits for settle (§6.3) | address, title, "page changed" or not |
| `eval <js>` | runs in the `agent` content world (the page cannot see or change it); result JSON-encoded | the value |
| `screenshot` | `takeSnapshot` of the visible page to `grant-<id>/shot-<n>.png` | the path |
| `login <host>` | files the sign-in ask (workbench) or card (chat); the owner signs in in the panel; the second call reports done/pending/cancelled; on Done Go asks Desktop for the host's cookies and saves them (`browser_logins`, source `signin`) | status |
| `enable`, `disable --workbench N` | flip `projects.agent_browser` (refused under an agent, kept) | |
| `status [--workbench N]` | the switch, Desktop running, live instances and grants (no Node/Chrome checks any more) | |
| `log --session N` / `--chat N` | the audit rows | |

> **Amended after the live run (#3215, Task 14):** `open`, and an `act` that opened a new page, also name the hosts outside the grant that the page's own styles and scripts come from (`Blocked: styles or scripts from <hosts> are outside the grant`, inside the page marker, at most 5 and "N more"); nothing more is let through.

### 6.1 Reading
The vendored script is `playwright-core` 1.66's injected script (Apache-2.0, NOTICE kept), shipped as a Desktop resource, loaded by a document-start user script into the `agent` world for every frame of a granted origin, constructed as in the spike. `outline` is the spike's own outline (52 tokens on a login page vs 309 for aria). Refs are valid until the next navigation; a stale ref answers "ref gone, read again".

### 6.2 Acting
Native events go straight to the web view (`mouseDown/Up`, `keyDown/Up` on the view, never `window.sendEvent`: the spike showed window delivery fails when another app is active). While Desktop sends them it sets `injecting = true` on the main actor so the wheel (§8) knows they are the agent's.

### 6.3 Settle
After an action: wait for a navigation to finish, or the URL to change, or 500 ms of DOM quiet (MutationObserver in the agent world), capped at 10 s; client-side navigation (GitHub) changes the URL up to 2 s later with no load event (spike).

### 6.4 Order
Calls of one instance run one at a time, in arrival order (an agent running two Bash calls at once gets them in order). Calls of different instances run in parallel.

## 7. The domain boundary (BROWSER-02)

Promise kept: **nothing outside the granted domains loads in the agent's browser** — for the agent and for the owner's clicks alike. Granted = the registrable domain and its subdomains, IP literals and public suffixes refused (`grantDomain`, `DomainAllowed`, kept).

### 7.1 Mechanism (replaces Chrome flags)
1. `decidePolicyFor navigationAction`: every main-frame and subframe navigation whose host is not granted is cancelled; a main frame shows the built-in "blocked" page naming the host. Schemes other than `https`, `http`, `about:blank` and our start page are cancelled.
2. `WKContentRuleList` compiled per grant: block every resource, then `ignore-previous-rules` for `if-domain` each granted domain (`*domain`). Covers scripts, images, XHR/fetch, WebSockets, media. Recompiled when the grant changes; installed before the first navigation of a grant.
3. Redirects: `decidePolicyFor` sees server redirects; a redirect off the grant is cancelled (main frame → blocked page).
4. Popups (`createWebViewWith`): never a new window; an allowed URL loads in the same view, others are refused.
5. Downloads refused; file pickers open nothing; `window.open` as 4.
6. The lockdown of `SandboxedHTMLView` reused: WebRTC off, DNS prefetch and link preconnect off.
7. No instance has a page before a grant except the start page and the blocked page (bundled, no network).

> **Amended during implementation (#3215, Task 13):** rule 2 is not `if-domain`. The list blocks everything, then `ignore-previous-rules` with a `url-filter` for each granted host. Media rules need macOS 27 or later. Plain http pages are allowed (`NSAllowsArbitraryLoadsInWebContent` in the app's Info.plist), so logins and cookies on an http page travel unencrypted.

### 7.2 Owner navigation
The address bar and owner clicks go through the same delegate. A host outside the grant is blocked for the owner too, with one exception for sign-in (S8): when the off-grant navigation was started by the owner, the panel shows "<page host> sends the sign-in to <host>, which this browser is not allowed to open" with **Allow <host> for sign-in** / **Not now** (mockup state 7). Started by the owner means: the owner typed the address, or the navigation (or a server redirect of it) follows an owner mouse-down or key-down on the page within 1 s, recorded by Desktop's own event handling (`injecting == false`). A navigation the page starts by itself (script, timer, meta refresh), even while the owner has the wheel, is only blocked, never offered, so a page cannot make the panel ask for an arbitrary host.

A host allowed this way is a **sign-in host**, not part of the agent's grant: Desktop keeps it in `signin_domains` on the grant row (only on a row with `granted_at` set and `ended_at` empty) and writes an audit row `tool = owner_allow` with the host. Sign-in hosts load only while the owner has the wheel or a sign-in is open: the rule list includes them only then, and the navigation delegate refuses them for the agent's commands. When the wheel goes back to the agent, the rule list drops them, and a page still on a sign-in host is replaced by the blocked page. So the agent never browses the identity provider with the owner's cookies; it keeps only what the sign-in produced on the granted site. The agent's own navigations are never offered this way; it asks with `browser_request`. IP literals and public suffixes cannot be allowed this way either.

> **Amended during implementation (#3215, Task 13):** one sign-in offer per gesture. `login_open` may follow a server redirect to an already allowed sign-in host; a server redirect of that one load to a host not allowed is offered to the owner as a typed address is, and nothing of it loads before Allow. Allow opens the host only after the running command ends, never overrides a later move of the owner, and loads only while the owner has the wheel or a sign-in is open. A typed address outside the sites is also offered, with "<host> is not among the sites this browser may open.". IP literals and public suffixes are never offered. While a sign-in is open, `read` shows "(filled)" for every filled text field.

### 7.3 Frames
A cross-origin iframe of a granted origin is read through its `WKFrameInfo` (collected from `decidePolicyFor` navigation actions); a frame of another origin is blocked by 1–2 and appears in `read` as "[blocked frame: host]".

## 8. The wheel (D6)

- Desktop keeps `wheel: agent | owner` per instance (main actor).
- Any mouse-down or key-down that reaches the web view while `injecting == false` is the owner's: the wheel goes to the owner, the status line shows "You have the wheel" and **Give back to agent**. **Take over** sets it too.
- While the owner has it: `open`, `act`, `login` wait up to 60 s for the wheel, then answer `owner_wheel` ("the owner is using the browser, try again later"); `read`, `eval`, `screenshot` run.
- It goes back on **Give back to agent**, or after 2 minutes with no owner input, or on Stop (which ends everything). The 2-minute return does not run while a sign-in is open or the main frame is on a sign-in host (§7.2): a 2FA prompt on the phone or a password search can take longer without a click in the panel. The timer starts again when the page is back on a granted host and no sign-in is open. Only **Give back to agent** or Stop hands the wheel back from a sign-in host, and then the page is blocked as §7.2 says.
- The marker of the agent's last click (D12) is drawn by the panel over the page at the point `act` used, and cleared on the next navigation; it is not in the page.
- Back / forward / reload in the panel are owner input: they take the wheel and go through the same navigation delegate.
- The owner clicking while an agent action is running: the running action finishes; the next waits.

> **Amended during implementation (#3215, Task 13):** while sign-in hosts are in force, `eval` and `screenshot` answer `owner_wheel`, and `read` works only on a granted main page. Done and Cancel of a sign-in give the wheel back. An open sign-in holds back `open` and `act`. A command that waited and finds another grant does nothing and answers `failed`: "the owner's new grant set the browser up anew before this command ran, so it did nothing; run it again".

## 9. The main chat (D9)

### 9.1 Grant as a chat card (S1)
"A chat" here and in the rest of the spec is the big chat only: surface `main`, no context type (D17, ask #2763). Any other chat is not offered `browser_request`, and its `watchtower browser` calls are refused before any socket call or row.

`owner_asks` needs a workbench, and an unbound chat has none, so in a chat `browser_request` makes an `agent_actions` card `browser_grant` with the same four options and the hosts and reason (mockup state 9). The call waits for the answer up to 15 minutes (D13), as a gated Bash call waits for its card (`GateApprovalTimeout`), so the chat goes on by itself when the owner answers; the tool's timeout in the chat's Claude config is raised to cover it. At 15 minutes the card expires, the row is ended, and the call answers "not answered within 15 minutes; ask again when needed". The chat stopping or the agent process exiting ends the wait and withdraws the card. The owner answers in the chat on the Mac or the iPhone: both render the two new card kinds (T9b). On the iPhone the sign-in card offers Cancel only, saying "Sign in on your Mac" (mockup state 10). `browser_grants.action_id` points at it. Sign-in in a chat is a `browser_signin` card. Watchman never answers these (it has no chat-card answering path); a test pins that an answer attributed to Watchman is rejected by the reader, as in BROWSER-04.

### 9.2 Bash without a card (D7, S3)
`decideBash` gets one branch before the rules: the line is allowed when it is exactly one simple command (`shellread.Simple`, the `unplainChars` belt, no wrapper, no env prefix, no compound, no redirect) whose program is `watchtower` or the absolute path of the running binary (`os.Executable`, compared after resolving links) and whose first two words are `browser` and one of `open read act eval screenshot login`. Everything else keeps today's decision, and every other `watchtower` verb keeps its card with no Allow always (R2). Rationale: these verbs only act inside a grant the owner gave and cannot answer cards. `TestReview_R2_WatchtowerNeverRuled` is extended, not weakened: it gains the browser verbs as allowed and keeps every existing assertion (owner approval needed, §15). An argument after the verb may be one whole word in single quotes holding any printable text, shell characters and non-ASCII letters included (D16): neither zsh nor bash reads anything inside them. A line break, a tab or other control character, an invisible or right-to-left character (an emoji built with a joiner or a variation selector holds one), quotes glued to other text, an open quote, or those characters bare or in double quotes still get the card; so do a bare `^`, a second bare `=` in one word and a bare `=` after nothing but empty double quotes, which zsh may expand, and the flag and secret checks read what the quotes hold.

### 9.3 Providers (S5)
Claude chats only. Codex chats run with `shell_tool` disabled, so they have no Bash; the skill says so and `browser_request` is not listed for them.

### 9.4 Panel
The chat inspector (`ChatInspectorContent`) gets a third mode, **Browser**, next to Artifact and Sources; it opens by itself on the chat's first `open` and shows the same panel as the session (address, grant line, status/wheel, Stop, page).

## 10. Audit (BROWSER-03)

One `browser_audit` row per verb call, written by the CLI (the only writer): inserted before the call with `ok = NULL`, updated with `ok` and `bytes_out` after. A CLI killed mid-call, a browser closed under the call and an answer that did not come in time leave `ok = NULL`; `log` prints it as "unfinished". Columns unchanged except a nullable `conversation_id` (in 00246); host only, no paths or page text (kept). The owner's own clicks and typing in the panel are not audited (S7): the audit records what the agent did. A host the owner allows from the panel (§7.2) is audited (`tool = owner_allow`, Desktop writes that row).

## 11. The switch (D11, S2)

- `projects.agent_browser`, default on. Workbench settings (`ProjectSetupScreen`) get a Toggle **Agent browser** written through the CLI (`browser enable|disable --workbench N --json`), as `ProjectSetupWorktreesSection` does (seq counter, re-read on error).
- Off: the CLI refuses every verb and `browser_request` with `off`; Desktop observes the column and closes that workbench's instances, ending their grants; the skill and allow line stay installed (they do nothing while off). On again: works at once, no restart.
- Chats (S6): a chat bound to a workbench follows that workbench's switch, nothing else. (Since D17 such a chat has a context type and so no browser; the rule stays in the code and no chat reaches it.) Chats outside any workbench follow one workspace setting **Agent browser in chats** (chat settings, default on, mockup state 11); off → the same refusals and closing for those chat keys. So one switch decides for any chat, never two.

## 12. Install (D7, D10)

- `InstallWorkbench` installs the skill `watchtower-browser` beside `watchtower-workbench` and `watchtower-flow` (same digest/ownership rules, PROJ-04), into `.claude/skills/` and, for Codex, `.agents/skills/`; adds its exclude lines.
- It writes the allow line `Bash('<abs bin>' browser:*)` into `.claude/settings.local.json` `permissions.allow`, the pattern of `workbench_cleanup_permission.go`.
- `browser_request` is a tool of the workbench MCP server (`mcp --workbench`), always listed (tool lists are built when a session starts, so a listing that depended on the switch could not follow it at once); when the switch is off it answers `off`. No separate MCP server. Resync removes the old `watchtower-browser` MCP entry (`UnregisterBrowserMCP`, then the code goes).
- Chats: the skill ships in `internal/skills/shipped/` and appears in AVAILABLE SKILLS; `load_skill` serves it.
- Codex workbench sessions run the CLI under the owner's Codex config; when its sandbox blocks the socket the CLI says "the Codex sandbox blocked the connection to Watchtower" (F12).

## 13. Window placement

- The web view lives in the panel when the panel is on screen.
- Otherwise (panel closed, pane hidden, window minimised, ⌘H, app inactive) it is moved to a helper `NSWindow` ordered in off screen (origin −20000, `canHide = false`, not in the window list, no shadow). The spike measured rAF 60/s and working direct input there, including under ⌘H.
- Moving keeps the same `WKWebView` (no reload). One helper window for all hidden instances.
- The session header chip "🌐 browser · host — open" shows while an instance has a page and its panel is closed; it opens the panel.
- The panel opens by itself (D12) on the instance's first successful `open`, once per instance; after the owner closes it, it stays closed and the chip shows instead. In a chat the inspector switches to **Browser** the same way.

> **Amended during implementation (#3215, Task 13):** the page stays in the panel while its window is really visible (shown, not minimised, the app not hidden, not fully covered), an inactive app included. Otherwise it sits in a transparent helper window that is on screen behind the others, with WebKit's occlusion detection switched off through a guarded private switch; if the switch is missing, hidden pages sleep. The "off screen" claim of the spike does not hold. The panel opens by itself once per browser. For a session only where there is room beside the terminal (the rule of a new ask); in a chat it opens in front of the conversation. An ask and the browser never push each other out. `login_open` does not open the panel. The chip shows while there is a page or an open sign-in. Done and Cancel in the panel also answer the sign-in's ask or card; the first answer wins. Audio and video do not load at all below macOS 27 (a block rule for media): there it is not known that WebKit checks a playlist's segments against the rules (`BrowserRules.mediaIsChecked`). While a sign-in is open the panel has no **Stop** and no **Take over**; **Cancel** and **Done** end it. The status text is the mockup's: "The agent is using the browser", "You are using the browser · the agent waits", "Sign in to <host>, then press Done".

## 14. Failure paths

| # | Case | What happens | Test |
|---|---|---|---|
| F1 | Watchtower not running | dial fails → "the agent browser runs inside the Watchtower app. Open Watchtower and try again." exit 3; `browser_request` the same | Go: `TestBrowserCLI_NoDesktopSaysOpenWatchtower`, `TestBrowserRequest_NoDesktop` |
| F2 | Watchtower quits mid-call | socket EOF → "Watchtower closed during the call; the page is gone"; audit row stays `ok=NULL`; at next launch the sweep ends the grant | Go: `TestBrowserWire_EOFMidCall`; Swift: `BrowserHostSweepTests` |
| F3 | Session ends / chat deleted | Desktop closes the instance and ends its grant, withdraws a pending ask/card | Swift: `BrowserInstanceLifecycleTests.testSessionEndEndsGrant` |
| F4 | Web content process crashes | reload the last allowed URL once; a second crash within 60 s closes the instance, ends the grant; the call answers `crashed` | Swift: `testCrashOnceReloads`, `testCrashTwiceEnds` |
| F5 | CLI killed mid-call | Desktop finishes the action, drops the reply; row `ok=NULL` | Go: `TestBrowserAudit_UnfinishedRow`; Swift: `testClientGoneMidCall` |
| F6 | Owner has the wheel | agent actions wait 60 s then `owner_wheel`; reads run; no 2-minute return while on a sign-in host or a sign-in is open | Swift: `BrowserWheelTests` (3 cases + `testNoAutoReturnOnSigninHost`, `testNoAutoReturnWhileSigninOpen`, `testTimerRestartsBackOnGrantedHost`) |
| F7 | No grant / pending | verbs answer `no_grant` with the ask/card number if pending; `browser_request` while pending returns the same ask | Go: `TestBrowserRequest_PendingReturnsSameAsk` |
| F8 | Two calls at once | run in order per instance | Swift: `testCallsOfOneInstanceRunInOrder` |
| F9 | Second Desktop on the same workspace | socket held → the second runs no browser, logs it | Swift: `testSecondServerRefused` |
| F10 | Desktop restarts while a session lives | new instance; old grant swept; the agent's next verb answers `no_grant` ("the browser restarted; call browser_request again") | Swift sweep test + Go `TestBrowserCLI_SweptGrant` |
| F11 | Switch off while browsing | refusals at once, instances closed, grants ended | Go: `TestBrowserCLI_OffRefuses`; Swift: `testSwitchOffClosesInstances` |
| F12 | Codex sandbox blocks the socket | dial error EPERM → the Codex message | Go: `TestBrowserWire_DialEPERMNamesCodexSandbox` |
| F13 | Stale socket file | replaced at start | Swift: `testStaleSocketReplaced` |
| F14 | Sign-in cancelled / export fails | `login` reports cancelled / "nothing saved: <reason>"; no `browser_logins` write | Go: `TestBrowserLogin_CancelledSavesNothing` |
| F15 | Cookie import fails (Keychain refused) | grant starts without those cookies; the verb's answer says so | Go: kept `importCookies` tests + `TestBrowserGrant_ImportFailureStillGrants` |
| F16 | Locked screen, Space switch, display sleep | page keeps running in the helper window | owner check ask in the plan's last task (cannot be unit-tested) |
| F17 | Result too large | head inline, rest in `grant-<id>/`; folder removed when the grant ends (Desktop) and by the existing temp sweep | Go: kept output tests |
| F18 | Page tries to navigate off grant (JS, meta refresh, redirect, popup) | cancelled, blocked page | Swift: `BrowserBoundaryTests` (one per case, against a local test server with two host names) |
| F19 | Hello from an unknown or dead session / wrong cwd | `unknown_key`, nothing created | Swift: `testHelloUnknownKey`; Go: kept `TestBrowserSession*` |
| F20 | Sign-in redirects to an off-grant IdP | owner-driven, or the server's redirect of the sign-in's own first load: the panel offers Allow (§7.2); any other load of the agent: blocked page | Swift: `BrowserCommandGuardTests.testLoginSentToAnotherHostIsBlockedAndOffered`, `BrowserPanelModelTests.testSigninSentToANewHostIsOffered`, `BrowserBoundaryTests.testOwnerRedirectOffersAllow`, `testAgentRedirectNeverOffers`, `testScriptNavigationUnderOwnerWheelNeverOffers`, `testAllowRefusesIPLiteral`, `testSigninHostClosedWhenWheelReturns`, `testAgentOpenOfSigninHostRefused` |
| F21 | Chat card not answered in 15 minutes / chat stopped while waiting | card expires or is withdrawn, grant row ended, the call answers so | Go: `TestBrowserRequest_ChatCardExpires`, `TestBrowserRequest_ChatStopWithdraws` |
| F22 | Workbench answer after the 2-minute wait | the session gets the answered line; the next verb reads the grant | Go: `TestBrowserRequest_WorkbenchWaitThenPending` |
| F23 | Switch turned on while a session runs | `browser_request` (always listed) works at once | Go: `TestBrowserRequest_SwitchOnWorksWithoutRestart` |

## 15. Writers and races

| Data | Writers | Race and who wins |
|---|---|---|
| `browser_grants` insert | Go `browser_request` (one tx with the ask/card) | two `browser_request` at once for one instance: the tx checks for a pending row first under `BEGIN IMMEDIATE`; the second gets the first's ask |
| `granted_domains`/`cookie_source`/`granted_at` | Go, first reader of the answer | guarded `UPDATE … WHERE granted_at='' AND ended_at IS NULL`; the loser re-reads |
| `signin_domains` | Desktop only, owner's Allow in the panel (§7.2) | only on a granted, live row; the Go first-reader update cannot run on it (its guard needs `granted_at=''`); Stop vs Allow: both on the main actor, in order |
| `ended_at` | Desktop only | end vs grant-set: the guard above makes an ended row never become granted; end wins |
| owner answer | owner (Desktop, phone) | existing ask/card rules |
| a sign-in's ask or card, open → settled | the owner's answer, Done/Cancel in the panel, Go (`login`: replaced or failed sign-in), Desktop with the grant's end, migration 00246 | each moves it only from open/pending: the first wins; an answer already given stays |
| `browser_audit` | Go CLI only | none (own rows) |
| `browser_logins` | Go CLI only (`login` Done) | two sign-ins for one host: last Done wins (upsert), as today |
| `projects.agent_browser` | CLI `enable/disable` (Desktop toggle calls it) | last write wins; Desktop re-reads after its write |
| web view state | Desktop, one queue per instance | owner input vs agent: §8 |
| skill files, allow line | devpack install/resync | existing digest rules; an edited copy is never overwritten |

> **Amended during implementation (#3215, Task 13):** `ended_at` is not Desktop-only. Desktop ends every granted row. The Go reader may end one row itself: a never-granted row (`granted_at=''`) whose answer is dead, with the guard `granted_at='' AND ended_at IS NULL`. The same holds for §5.2 step 4.

## 16. Guard tests (grepped) and their fate

**BROWSER-01**
- `session_test.go::TestBROWSER01_GrantEndsWithTheBrowser` — fails (no server instance). Rewritten against Desktop-owned ending: Go half (`TestBROWSER01_GrantNotHonouredForAnotherInstance`) + Swift half (`BrowserHostSweepTests`, F3). Same promise, new owner of the end.
- `db/browser_test.go::TestBrowserGrants_PendingIsThisInstancesOpenRow` — fails on the column rename; renamed column only, assertions kept.

**BROWSER-02** (mechanism changes; every test replaced by a WebKit test of the same promise, listed for the owner's approval)
- `TestBROWSER02_DomainAllowed`, `TestBROWSER02_IPLiteralsRefused` — kept as is (engine-free).
- `TestBROWSER02_NavigateOutsideIsRefused`, `_RedirectOutsideIsBlanked` → `BrowserBoundaryTests.testNavigateOutsideRefused`, `testRedirectOutsideBlocked`.
- `_GrantChildrenResolveOnlyItsDomains`, `child_test.go::TestBROWSER02_ChildResolvesOnlyGrantedDomains` (Chrome resolver flags) → `testSubresourceOutsideBlocked` (rule list), `testRuleListCompiledFromDatabaseNotSocket`.
- `tools_test.go::TestGrantCheckBlanksEveryOffGrantTab`, `TestTabURLsListPopups` → `testPopupNeverOpensWindow`, `testPopupOutsideRefused`.
- `TestBROWSER02_MultiLineTitleFailsClosed`, `_LayerVerifiesThePageRecoveryReturnsTo`, `_DialogTextKeepsTheTabListReadable`, `child_test.go::_RecoveryNeverReturnsToAnUncheckedPage` (Playwright tab-list text and child recovery) → removed with the code they test; recovery is covered by `testCrashOnceReloads` (reloads only an allowed URL).
- New: `testOwnerClickOutsideBlocked`, `testJSLocationOutsideBlocked`, `testMetaRefreshOutsideBlocked`.

**BROWSER-03**
- `TestBROWSER03_OneAuditRowPerCallNoContent` — fails (MCP call path); rewritten for verbs, same assertions plus the `ok=NULL` row.
- `TestFILES01_AgentBrowser` — kept (output folder unchanged).
- `cmd/browser_test.go::TestBrowserLogPrintsAuditRowsOnly` — kept; gains "unfinished".
- `cmd/mcp_browser_test.go::TestBrowserMCPServeNonObjectArgumentsAreAnError` — removed with `mcp --browser`; the verb parser's bad-args test replaces it.

**BROWSER-04** — all kept: `orchestrator/tools_browser_test.go` (3), `watchmanact/twin_browser_test.go` (6), `TestBROWSER04_ReaderRejectsWatchmanAnswer`, `TestIsBrowserGrantAsk` (they use db rows only). New: `TestBROWSER04_ChatCardWatchmanAnswerRejected`.

**Others**
- `cmd/mcp_browser_test.go` (15 tests): removed with `mcp --browser`, except `TestBrowserSessionDerivesTheWorkbench`, `…BoundToTheServersFolder`, `…FolderRowsAndCase`, which move to the CLI's session resolution unchanged.
- `cmd/browser_test.go`: `TestBrowserStatusNamesMissingRequirements` removed (no requirements); `TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive`, `TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry`, `TestBrowserMergeKeepsTheEntry` (also `docs/inventory/workbench.md:297`) change: the "entry" is the skill + allow line instead of the MCP entry; same promise (uninstall leaves nothing, merge keeps it). Owner approval needed (PROJ-02 guard).
- `internal/devpack/browser_test.go` (12): removed with `RegisterBrowserMCP`; one kept for the resync that unregisters old entries.
- `cmd/process_role_test.go::TestProcessRole`, `TestSurfaceFor`: the `mcp --browser` row is removed; `browser <verb>` gets role `cli:browser`.
- `internal/fsutil/private_temp_test.go`: the `wt-browser-state-*`/`config` prefixes go; the cookie-copy prefix stays.
- `planusage/browserkeychain_test.go`, `nocredentials_test.go`: kept, `keychain.go` stays where it is.
- `llmusage/leaves_test.go::TestLLMUSAGE01_LeavesRecord`: fails on the stale `systemRequirements`/`runCommand` entries; entries removed, the comment on `stdioTransport` updated.
- `internal/chat/connectorpolicy/builtin_review_test.go::TestReview_R2_WatchtowerNeverRuled`: extended (§9.2), every old assertion kept. Owner approval needed.
- `builtin_compound_test.go`: new cases that a compound line with a browser verb still gets the card.
- `builtin_browser_quotes_test.go` (new, D16): allowed and refused lines, secrets inside quotes; every allowed line goes to real `/bin/zsh` and `/bin/bash` and must give the words the gate read, start nothing else and make no file (`TestBashRules_CompoundBrowserVerbShellsAgree`, `FuzzBrowserWordsMatchShells`).
- Skill install: `TestInstallProjectInstallsSkillHookExcludeAndMCP`, `TestProj02_RemoveProjectLeavesNothingInstalled`, `…LeavesGitStatusClean`, `TestInstallCodex_SkillBytesEqualClaudeCopy`, `TestRemoveCodex_RemovesSkillExcludeAndNeverTrust`, `TestShippedCoreDigestsAreTheFixtures`: extended for the third skill; assertions kept.
- Docs: `docs/guide/guide_test.go`, `cards_test.go` validate the rewritten guide page.

> **Amended during implementation (#3215, Task 13):** the two LIVE-01 guard entries `BrowserIdentity.swift` and `BrowserHost.swift` are in `LiveSlack01GuardTests.displayOnly` (`BrowserIdentity.swift` reads a chat's type and binding by id to decide whether it may have a browser, `BrowserHost.swift` only watches the table for a deleted chat; neither reads message text, `LiveSlack01GuardTests.swift` lists them with that reason).

## 17. Removed

`internal/agentbrowser/{child,proc,exit_darwin,exit_linux,state,requirements,snapshot,tools,login}.go` and their tests, `main_test.go`'s stub child, `cmd/mcp_browser.go`, `htmlx.go` with its test and fixtures (the page is read by the injected script now), `internal/devpack/browser.go` (after the resync step), the Node/npx/Chrome requirement text everywhere. `storagestate.go`, `grant.go`, `allowlist.go`, `audit.go`, `output.go`, cookie import and `keychain.go` stay.

## 18. Docs

`docs/features/agent-browser.md` rewritten (engine, socket, verbs, limits), `docs/features/README.md` summary, `docs/inventory/agent-browser.md` (BROWSER-01 wording, BROWSER-02 mechanism and test list), `docs/inventory/{workbench,dev-surface,files,plan-usage}.md` mentions, `docs/features/files-outside-db.md`, guide page `docs/guide/features/workbench/agent-browser.md` (no install steps; the panel, the wheel, the switch; learn card `since` bumped) and a chat guide line. `NOTICE` for the vendored script.

## 19. Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| Grants data and switch column | T1 migrations + db | `TestAllTablesExist`, `TestBrowserGrants_*`, golden, Swift schema |
| Wire and client, "open Watchtower" | T2 `internal/browserwire` | F1, F2, F12, golden fixtures |
| Socket, instances, sweep, crash | T3 Desktop host | F2–F5, F8, F9, F13, F19 |
| Boundary (BROWSER-02) | T4 Desktop boundary | §16 BROWSER-02 list, F18 |
| Read/act/eval/screenshot/settle/cookies | T5 Desktop commands | `BrowserCommandTests` against a local page |
| Wheel, window placement | T6 | F6, `BrowserPlacementTests` (moves keep the view), F16 owner check |
| Panel (auto-open, back/forward/reload, last-click marker, SSO Allow prompt, blocked page), chip, start page, toggles, chat inspector | T7 Desktop UI | view-model tests incl. `testPanelOpensOnceOnFirstOpen`, F20, `make desktop-shots` against mockup states 1–11 |
| CLI verbs, identity, audit | T8 Go agentbrowser + `cmd/browser*` | F7, F10, F11, F14, F15, F17, BROWSER-03 |
| `browser_request` workbench + chat card, waits (D13), BROWSER-04 | T9 Go | F7, F21–F23, BROWSER-04 list |
| Chat cards `browser_grant` / `browser_signin` on the Mac and the iPhone (the chat actions contract, both sides) | T9b Swift Desktop + Kit + iPhone | contract pin test (`actions_contract_pin_test.go` and its Swift twin), card view tests, `make mobile-test` filter |
| Chat env and gate exception | T10 | R2 test, compound tests, `TestClaudeEnv_ChatConversationID`, `TestBashRules_CompoundBrowserVerb*` |
| Skill + allow line + resync | T11 devpack | install tests in §16 |
| Removal of Chrome engine | T12 | the removed tests gone, `TestLLMUSAGE01_LeavesRecord` |
| Docs and guide | T13 | guide tests |
| Owner checks (lock, Space, sleep; real sites) | T14 check ask | — |
