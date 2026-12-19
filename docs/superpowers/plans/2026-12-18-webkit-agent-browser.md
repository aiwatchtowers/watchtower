# Agent browser on WebKit — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Implementers are the `implementer` agent; each task runs only its own inner loop (CLAUDE.md "Agent-driven runs"); the full gate runs once per phase and before the umbrella PR.

**Goal:** Replace the headless-Chrome agent browser (#2816) with a WebKit view inside Watchtower Desktop that the owner watches and steps into from a panel on the right of a workbench session or a chat, driven by agents through `watchtower browser …`.

**Architecture:** Desktop hosts one `WKWebView` per session or chat (`BrowserHost`, socket `browser.sock`). The Go CLI resolves which session or chat calls, talks to Desktop over JSON lines, writes grants and audit rows. `browser_request` (workbench MCP and chat tools) files the owner's grant; Desktop enforces it with a navigation delegate and a content rule list compiled from the database.

**Tech Stack:** Go 1.26 (`internal/browserwire`, `internal/agentbrowser`, `cmd/browser*.go`, goose SQL migrations), Swift 5.10 mode / SwiftUI / WebKit (`WatchtowerDesktop/Sources/Services/AgentBrowser/`, `Views/AgentBrowser/`), WatchtowerKit + iPhone for the two chat cards, Playwright `playwright-core` 1.66 injected script (Apache-2.0, vendored).

**Spec:** [docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md](../specs/2026-12-18-webkit-agent-browser-design.md) (approved, ask #2754). Design: [docs/design/mockups/webkit-agent-browser/design.md](../../design/mockups/webkit-agent-browser/design.md), mockups `panel.html` (states 1–11) and `start.html`. Spike: [docs/research/2026-12-18-webkit-agent-browser-spike.md](../../research/2026-12-18-webkit-agent-browser-spike.md) and `spikes/webkit-browser/Sources/main.swift` (read it before T3–T6: it holds the working input, settle and off-screen code).

## Global Constraints

- macOS 14+, Swift 5.10 language mode; no new SwiftPM dependency. Go: no new module dependency.
- Socket: `<workspace db dir>/browser.sock`, mode 0600, JSON lines, 1 MiB per line, protocol `v = 1`.
- Timeouts (spec §3): hello 5 s; `open` 30 s, `act` 15 s, `read`/`eval`/`screenshot` 15 s; client deadline = call budget + 5 s, plus the 60 s wheel wait for `open`/`act`/`login_open`. Settle (§6.3): navigation done, URL change, or 500 ms DOM quiet, capped at 10 s; URL change waited up to 2 s.
- Wheel (§8): agent `open`/`act`/`login` wait up to 60 s for the wheel; auto-return after 2 min without owner input, never while a sign-in is open or the main frame is on a sign-in host. Owner-initiated = typed address, or owner mouse-down/key-down within 1 s.
- Chat grant card waits up to 15 min (`GateApprovalTimeout`); workbench `browser_request` waits up to 2 min.
- CLI exit codes: 0 ok, 2 fixable refusal (`no_grant`, `outside_grant`, `owner_wheel`), 3 Watchtower not running, 1 other.
- Error codes (exact strings): `no_desktop bad_hello unknown_key off no_grant outside_grant owner_wheel timeout crashed closed bad_args failed`.
- Exact copy: F1 "The agent browser runs inside the Watchtower app. Open Watchtower and try again."; F2 "Watchtower closed during the call; the page is gone."; F10 "the browser restarted; call browser_request again"; F12 "the Codex sandbox blocked the connection to Watchtower"; F21 "not answered within 15 minutes; ask again when needed"; §4 "run this from a Watchtower session or chat"; wheel "the owner is using the browser, try again later".
- Migrations `00246_browser_grants_v2.sql` and `00247_projects_agent_browser.sql` — if upstream took these numbers before T1 lands, use the next free pair and change every mention in this plan's later tasks' commits only (the spec's numbers are names, not contracts).
- Text from a page is always wrapped by `wrapPage` (kept). Audit stores host only, never paths or page text.
- Guard tests: only the changes listed in spec §16 (owner-approved with the spec, ask #2754). Any other guard test that fails → stop and ask the owner.
- Public repo: example.com / example.net hosts in tests and fixtures; `scripts/leak-check.sh` before each commit.
- Desktop UI from the design kit (`WatchtowerDesktop/Sources/DesignKit/`), read `docs/design/desktop-style-guide.md` first.

## Review Focus

1. **Host spelling** — `Example.COM.`, uppercase, trailing dot, punycode (`xn--…`) must match the grant exactly as the lowercase host does, in both Go (`DomainAllowed`) and Swift (delegate + rule list). Tests: T4 `testHostSpellingMatchesGrant` (Swift), T8 `TestDomainAllowed_HostSpelling` (Go).
2. **JS dialogs** — `alert`, `confirm`, `prompt`, `beforeunload` on a page must never hang `act`/`open`: the UI delegate dismisses them and the answer says "page dialog: <text>". Test: T5 `testDialogDoesNotHangAct`.
3. **Pages that never go quiet** (tickers, animations, long-polling) — settle stops at 10 s and `act` answers inside its 15 s budget. Test: T5 `testSettleCappedOnBusyPage`.
4. **Unserialisable eval** — `eval window` / circular objects / a thrown error answers `failed` with the JS message, never crashes Desktop or hangs. Test: T5 `testEvalUnserialisableValue`.
5. **Session folder paths with spaces/Unicode, CLI run from a subfolder** — identity still resolves; a sibling folder with the same prefix (`/w/app` vs `/w/app2`) does not. Test: T8 `TestBrowserSession_CwdSpacesSubdirAndPrefix`.

## Lanes

| Task | Depends on |
|---|---|
| T1 migrations + db | none |
| T2 `internal/browserwire` | none |
| T3 Desktop host | T1, T2 |
| T4 boundary | T3 |
| T5 commands | T3 |
| T6 wheel + placement | T4 |
| T7 Desktop UI | T5, T6 |
| T8 CLI verbs, identity, audit | T1, T2 |
| T9 `browser_request` | T8 |
| T9b chat cards Mac + iPhone | T9 |
| T10 chat env + gate | T8 |
| T11 skill + allow line + resync | T8 |
| T12 remove Chrome engine | T9, T10, T11 |
| T13 docs + guide | T7, T12 |
| T14 owner check | T13 |

Go lane (T1→T2→T8→T9/T10/T11→T12) and Swift lane (T3→T4/T5→T6→T7) run in parallel worktrees after T1 and T2 merge.

---

### Task 1: Grants v2 and the switch column

**Files:**
- Create: `internal/db/migrations/00246_browser_grants_v2.sql`, `internal/db/migrations/00247_projects_agent_browser.sql` (also creates `agent_browser_settings`, the chat switch)
- Modify: `internal/db/browser.go` (`BrowserGrant`, queries), `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist` stays green), golden + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (regenerated)
- Test: `internal/db/browser_test.go`

**Interfaces:**
- Produces (Go, `internal/db`):
  - `type BrowserGrant struct { ID, AskID, ActionID int64; InstanceKey, InstanceID string; Domains, GrantedDomains, SigninDomains []string; CookieSource string; CreatedAt, GrantedAt string; EndedAt sql.NullString }` (`AskID`/`ActionID` 0 = NULL; an open grant has `ended_at IS NULL`, as today's queries do)
  - `func (db *DB) InsertBrowserGrantTx(tx *sql.Tx, g BrowserGrant) (int64, error)`
  - `func (db *DB) PendingBrowserGrant(ctx, instanceKey, instanceID string) (BrowserGrant, bool, error)` — newest row of this instance with `ended_at IS NULL`
  - `func (db *DB) SetBrowserGrantDecision(ctx, id int64, granted []string, cookieSource string, at time.Time) (bool, error)` — guarded `WHERE id=? AND granted_at='' AND ended_at IS NULL` (spec §15); false = lost the race
  - `func (db *DB) EndBrowserGrant(ctx, id int64, at time.Time) error` (by grant id now), `EndBrowserGrantWithdrawingAsk(workbenchID, askID int64, at)` kept, `func (db *DB) EndBrowserGrantWithdrawingAction(actionID int64, at time.Time) error`
  - `func (db *DB) AgentBrowserEnabled(ctx, workbenchID int64) (bool, error)`, `func (db *DB) SetAgentBrowser(ctx, workbenchID int64, on bool) error`
  - Chat switch (S6, "Agent browser in chats"): table `agent_browser_settings (id INTEGER PRIMARY KEY CHECK (id = 1), chats INTEGER NOT NULL DEFAULT 1 CHECK (chats IN (0,1)))`; no row = on. `func (db *DB) AgentBrowserInChats(ctx) (bool, error)`, `func (db *DB) SetAgentBrowserInChats(ctx, on bool) error` (upsert). Writer: the CLI only (`watchtower browser enable|disable --chats`, T8), called by the Desktop toggle (T7); readers: Go at every verb and `browser_request`, Desktop host on hello and through a GRDB observation (T3). Last write wins; both writers are the owner's own toggles.
  - `func (db *DB) ChatSwitchFor(ctx, conversationID int64) (bool, error)` — bound chat → its workbench's `agent_browser`; unbound → `AgentBrowserInChats`.
  - `BrowserAudit` gains `ConversationID int64` and `OK *bool`.
- Swift reads the same columns through the regenerated schema (T3).

- [ ] **Step 1: Write failing tests** in `internal/db/browser_test.go`:
  - `TestBrowserGrantsV2_ExactlyOneOfAskOrAction` — insert with both set and with neither → error (CHECK); with one → ok.
  - `TestBrowserGrantsV2_UpgradeEndsOldRows` — apply migrations up to 00245, insert a v1 row (`server_instance='x'`, `session_id=7`), migrate → row has `instance_key='session:7'`, `instance_id='x'`, `ended_at<>''`, `ask_id` kept.
  - `TestBrowserGrants_FirstReaderWins` — two `SetBrowserGrantDecision` on one row → exactly one returns true; after `EndBrowserGrant` a set returns false (end wins, spec §15).
  - `TestBrowserGrants_PendingIsThisInstancesOpenRow` — guard (BROWSER-01): only the column/args rename, every assertion kept.
  - `TestProjectsAgentBrowser_DefaultOnForExisting` — a project row created before 00247 reads `AgentBrowserEnabled == true`; `SetAgentBrowser(false)` then reads false.
  - `TestAgentBrowserInChats_DefaultOnAndToggle` — empty table → true; `SetAgentBrowserInChats(false)` → false; twice → one row.
  - `TestChatSwitchFor_BoundFollowsWorkbenchOnly` — bound chat with chat switch off and workbench on → true; unbound chat → chat switch.
  - `TestBrowserAudit_ConversationAndUnfinished` — insert with `OK=nil`, `ConversationID=5`; read back nil and 5.
- [ ] **Step 2:** `go test ./internal/db -run 'BrowserGrant|ProjectsAgentBrowser|BrowserAudit'` → FAIL (no columns).
- [ ] **Step 3:** Write the two migrations. 00246 is a table rebuild: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;`, one `StatementBegin` block `BEGIN IMMEDIATE; CREATE TABLE browser_grants_new … ; INSERT … SELECT …; DROP; RENAME; indexes; ALTER TABLE browser_audit ADD COLUMN conversation_id INTEGER; COMMIT;`, `PRAGMA foreign_keys = ON;` (follow `00150_builtin_automations.sql` and the `add-migration` skill). CHECK `(ask_id IS NULL) <> (action_id IS NULL)`; `cookie_source CHECK IN ('','logins','chrome','firefox','none')`. Index `(instance_key, ended_at)`. 00247: `ALTER TABLE projects ADD COLUMN agent_browser INTEGER NOT NULL DEFAULT 1 CHECK (agent_browser IN (0,1))`. Mirror into `schema.sql`; update the Go queries.
- [ ] **Step 4:** `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db` → PASS.
- [ ] **Step 5:** Commit `feat(db): browser grants v2 and projects.agent_browser (#3215)`.

### Task 2: `internal/browserwire` — wire types and client

**Files:**
- Create: `internal/browserwire/wire.go`, `client.go`, `errors.go`, `wire_test.go`, `client_test.go`, `testdata/*.jsonl` (golden lines shared with Swift)
- Reuse: `internal/ownerconfirm/signature.go` (`VerifyDesktopPeer`), `connectwire` line limits

**Interfaces:**
- Produces:
  - `const Version = 1`, `const MaxLine = 1 << 20`
  - `func SocketPath(dbPath string) string` → `filepath.Join(filepath.Dir(dbPath), "browser.sock")`
  - `func GrantDir(dbPath string, grantID int64) string` → `<db dir>/browser/grant-<id>` (mode 0700): big results and screenshots; Desktop writes and removes it, Go only reads paths from responses
  - `type Hello struct { V int "json:v"; Key, Cwd string; PID int }`, `type HelloReply struct { OK bool; Error *Error }`
  - `type Request struct { ID int64; Cmd string; Args json.RawMessage }`, `type Response struct { ID int64; Result json.RawMessage; Error *Error }`
  - `type Error struct { Code, Message string }` implementing `error`; codes as consts `CodeNoDesktop = "no_desktop"` … `CodeFailed = "failed"` (list in Global Constraints)
  - Commands (consts, exact): `ensure`, `install_grant`, `open`, `read`, `act`, `eval`, `screenshot`, `login_open`, `login_state`, `cookies`, `status`
  - `func Dial(ctx context.Context, sock string, h Hello) (*Client, error)` — verifies the peer is the signed Watchtower app, sends hello; dial failure → `*Error{CodeNoDesktop}`; `EPERM` → message F12
  - `func (c *Client) Call(ctx context.Context, cmd string, args, out any) error` — deadline = `Budget(cmd) + 5s`, plus `WheelWait` (60 s) for `open`/`act`/`login_open`; EOF mid-call → `*Error{CodeClosed, F2 copy}`
  - `func Budget(cmd string) time.Duration` (`open` 30 s, others 15 s)
  - `var verifyPeer = ownerconfirm.VerifyDesktopPeer` (test seam)

- [ ] **Step 1: Failing tests:**
  - `TestBrowserWire_GoldenLines` — marshal each fixture struct, compare byte-for-byte with `testdata/<name>.jsonl` (hello, hello_reply_error, request_open, response_ok, response_error). Swift decodes the same files in T3.
  - `TestBrowserWire_DialNoSocketIsNoDesktop` — `Dial` to a missing path → `errors.As(*Error)` with `Code == "no_desktop"` and message = F1 copy.
  - `TestBrowserWire_EOFMidCall` — fake server reads hello + request, closes → `Code == "closed"`, message F2 copy.
  - `TestBrowserWire_DialEPERMNamesCodexSandbox` — inject a dialer returning `syscall.EPERM` → message contains F12 copy.
  - `TestBrowserWire_LineOverLimitRefused` — server sends a 1 MiB+1 line → `Code == "failed"`, connection closed.
  - `TestBrowserWire_PeerNotWatchtowerRefused` — `verifyPeer` returns an error → `Dial` fails with `no_desktop` and the request is never written.
  - `TestBrowserWire_DeadlineIsBudgetPlus5s` — `Budget("open") == 30*time.Second`, `Budget("act") == 15*time.Second`.
- [ ] **Step 2:** `go test ./internal/browserwire` → FAIL.
- [ ] **Step 3:** Implement. Fake server in tests skips peer verification through `verifyPeer`.
- [ ] **Step 4:** `go test ./internal/browserwire` → PASS; `make lint-diff`.
- [ ] **Step 5:** Commit `feat(browserwire): socket protocol and client (#3215)`.

### Task 3: Desktop `BrowserHost` — socket, instances, sweep, crash

**Files:**
- Create in `WatchtowerDesktop/Sources/Services/AgentBrowser/`: `BrowserSocketServer.swift` (listener on the pattern of `OwnerConfirmIO`), `BrowserWire.swift` (Codable twins of T2), `BrowserHost.swift`, `BrowserInstance.swift`, `BrowserGrantStore.swift` (GRDB reads/writes of `browser_grants`, `ended_at` and `signin_domains` only)
- Modify: `WatchtowerDesktop/Sources/App/AppState+OwnerConfirm.swift` (`startHostServices` starts the host; `willTerminate` stops it)
- Test: `WatchtowerDesktop/Tests/AgentBrowser/BrowserHostTests.swift`, `BrowserHostSweepTests.swift`, `BrowserInstanceLifecycleTests.swift`, `BrowserWireGoldenTests.swift`

**Interfaces:**
- Consumes: T2 golden files (`internal/browserwire/testdata`), T1 columns.
- Produces:
  - `@MainActor final class BrowserHost { init(dbPath: String, store: BrowserGrantStore, clock: () -> Date); func start() throws; func stop(); func instance(for key: BrowserKey) -> BrowserInstance?; var instancesChanged: AsyncStream<Void> }`
  - `enum BrowserKey: Hashable { case session(Int64), chat(Int64) }` with `init?(wire: String)` / `wire: String`
  - `@MainActor final class BrowserInstance { let key: BrowserKey; let id: UUID; let webView: WKWebView; private(set) var grant: LiveGrant?; func enqueue<T>(_ op: @escaping @MainActor () async throws -> T) async throws -> T }` — one queue per instance (§6.4)
  - `protocol BrowserCommandHandler { func handle(_ req: BrowserWire.Request, on: BrowserInstance) async -> BrowserWire.Response }` — T5 provides the real one; T3 ships `ensure`, `install_grant`, `status`
  - `BrowserGrantStore`: `func liveDomains(grantID: Int64, instanceID: String) throws -> [String]?`, `func endGrant(id: Int64, at: Date) throws`, `func sweep(liveInstanceIDs: Set<String>, at: Date) throws -> [Int64]`, `func setSigninDomains(grantID: Int64, _ hosts: [String]) throws`
- Hello check: key known (session row live / conversation exists), switch on (`ChatSwitchFor` rule from T1: a session → its workbench's `agent_browser`; a chat → bound workbench's column, else `agent_browser_settings.chats`), read from the database; Desktop observes both and closes instances when one goes off (S2), cwd rule repeated (same rule as Go `browserSession`).

- [ ] **Step 1: Failing tests:**
  - `BrowserWireGoldenTests.testDecodesGoFixtures` — every `internal/browserwire/testdata/*.jsonl` decodes and re-encodes to the same bytes.
  - `BrowserHostTests.testStaleSocketReplaced` (F13) — a leftover file with no listener → `start()` succeeds, mode is 0600.
  - `testSecondServerRefused` (F9) — second host on the same path → `start()` throws `.alreadyServed`, first keeps serving.
  - `testHelloUnknownKey` (F19) — hello `session:999` → reply `{ok:false, error.code:"unknown_key"}`, `instance(for:) == nil`.
  - `testPeerOtherUidRefused` — injected peer uid ≠ owner → connection closed before hello is read.
  - `testHelloRefusedWhenChatSwitchOff` — unbound chat, `agent_browser_settings.chats = 0` → `off`; bound chat follows its workbench only.
  - `testInstallGrantInstallsCookiesOfGrantedHostsOnly` — `install_grant` cookies for `allowed.example.com` and `other.example.net` → the instance's `WKHTTPCookieStore` holds only the first.
  - `testGrantEndRemovesItsFolder` (F17) — `GrantDir` with a file; grant ended (Stop, sweep) → folder gone.
  - `testCallsOfOneInstanceRunInOrder` (F8) — two enqueued ops, first slower → completion order 1, 2.
  - `testClientGoneMidCall` (F5) — client closes after the request → the op still completes, no crash, no reply written.
  - `BrowserInstanceLifecycleTests.testSessionEndEndsGrant` (F3) — session row closed → instance closed, `ended_at` set, a pending ask withdrawn (`status` of the ask = withdrawn).
  - `testCrashOnceReloads` / `testCrashTwiceEnds` (F4) — simulate `webViewWebContentProcessDidTerminate`: once → reloads the last allowed URL; twice within 60 s → instance closed, grant ended, the in-flight call answers `crashed`.
  - `BrowserHostSweepTests.testSweepEndsRowsOfDeadInstances` (F2, F10, BROWSER-01 Swift half) — rows with an unknown `instance_id` get `ended_at` at `start()`; a live instance's row is untouched.
- [ ] **Step 2:** `make test-swift FILTER='BrowserHost|BrowserInstanceLifecycle|BrowserWireGolden'` → FAIL.
- [ ] **Step 3:** Implement. Each instance: `WKWebsiteDataStore.nonPersistent()`, start page loaded from the bundle (T7 adds the HTML; T3 loads `about:blank` until then). `install_grant` reads domains through `BrowserGrantStore.liveDomains` (never from args) and hands them to T4's `BrowserBoundary` (protocol stub here with T4's exact signature: `func apply(domains: [String], signin: [String], signinOpen: Bool) async throws`).
- [ ] **Step 4:** Same filter → PASS.
- [ ] **Step 5:** Commit `feat(desktop): browser host, socket and instances (#3215)`.

### Task 4: Domain boundary (BROWSER-02)

**Files:**
- Create: `Services/AgentBrowser/BrowserBoundary.swift` (rule list compile + navigation/UI delegate), `BrowserDomain.swift` (Swift twin of `grantDomain`/`DomainAllowed`), `Resources/AgentBrowser/blocked.html`
- Test: `WatchtowerDesktop/Tests/AgentBrowser/BrowserBoundaryTests.swift`. Two named hosts without DNS: the test instance's data store gets `proxyConfigurations` (macOS 14) pointing at a local `NWListener` HTTP proxy that serves fixtures for `allowed.example.com` and `other.example.net` and logs every request it sees (IP literals cannot be granted, so loopback addresses are no substitute).

**Interfaces:**
- Consumes: T3 `BrowserInstance`, `BrowserGrantStore`.
- Produces:
  - `@MainActor final class BrowserBoundary: NSObject, WKNavigationDelegate, WKUIDelegate { init(instance: BrowserInstance); func apply(domains: [String], signin: [String], signinOpen: Bool) async throws; var onOwnerOffGrant: ((_ from: String, _ host: String) -> Void)?; func allowSignin(host: String) throws }`
  - `enum BrowserDomain { static func normalized(_ host: String) -> String?; static func allowed(_ host: String, in domains: [String]) -> Bool }` — refuses IP literals and public suffixes as Go does
  - `var ownerGestureAt: Date?` set by T6's input tracking; `isOwnerInitiated(_ action: WKNavigationAction, now: Date) -> Bool` (typed address or gesture ≤ 1 s)

- [ ] **Step 1: Failing tests** (spec §16 BROWSER-02 replacements + F18 + F20 + Review Focus 1):
  - `testNavigateOutsideRefused`, `testRedirectOutsideBlocked`, `testJSLocationOutsideBlocked`, `testMetaRefreshOutsideBlocked`, `testOwnerClickOutsideBlocked` — main frame ends on `blocked.html` naming the host; no request reached the other host (server log).
  - `testSubresourceOutsideBlocked` — `<img>`, `<script>`, `fetch`, `WebSocket` to the other host → none reach the server.
  - `testRuleListCompiledFromDatabaseNotSocket` — `install_grant` args carry `domains:["other.example.net"]`, DB row says `allowed.example.com` → `other.example.net` still blocked.
  - `testPopupNeverOpensWindow`, `testPopupOutsideRefused` — `window.open` allowed URL loads in the same view; outside → refused; window count unchanged.
  - `testHostSpellingMatchesGrant` — `ALLOWED.EXAMPLE.COM.`, `Allowed.Example.Com` load; `xn--` form of an allowed IDN loads.
  - `testOwnerRedirectOffersAllow`, `testAgentRedirectNeverOffers`, `testScriptNavigationUnderOwnerWheelNeverOffers`, `testAllowRefusesIPLiteral`, `testSigninHostClosedWhenWheelReturns`, `testAgentOpenOfSigninHostRefused` (F20, §7.2): `onOwnerOffGrant` fires only for the owner-initiated case; `allowSignin` writes `signin_domains` and an `owner_allow` audit row; after `apply(signinOpen:false)` with wheel = agent the page is `blocked.html`.
  - `testDownloadRefused`, `testNonHTTPSchemeRefused` (`file:`, `data:` main frame).
- [ ] **Step 2:** `make test-swift FILTER=BrowserBoundary` → FAIL.
- [ ] **Step 3:** Implement per spec §7.1: rule list JSON = `[{trigger:{url-filter:".*"},action:{type:"block"}}] + [{trigger:{url-filter:".*", if-domain:["*d"]},action:{type:"ignore-previous-rules"}} per domain]`, compiled with `WKContentRuleListStore` under identifier `grant-<id>[-signin]`, installed before the first navigation. Reuse `SandboxedHTMLView`'s lockdown (WebRTC, DNS prefetch). The `owner_allow` audit row is written by Desktop through `BrowserGrantStore` (only Desktop write to `browser_audit`).
- [ ] **Step 4:** Same filter → PASS.
- [ ] **Step 5:** Commit `feat(desktop): browser domain boundary on WebKit (#3215)`.

### Task 5: Commands — read, act, eval, screenshot, settle, cookies

**Files:**
- Create: `Services/AgentBrowser/BrowserCommands.swift` (the `BrowserCommandHandler`), `BrowserSettle.swift`, `BrowserInput.swift` (native events straight to the view), `BrowserOutline.js` (the spike's outline, refs `oN`), `Resources/AgentBrowser/injectedScript.js` (vendored), `Resources/AgentBrowser/NOTICE-playwright`
- Modify: root `NOTICE` (Playwright entry)
- Test: `WatchtowerDesktop/Tests/AgentBrowser/BrowserCommandTests.swift` against local HTML fixtures in `Tests/AgentBrowser/Fixtures/` (form, table, link list, busy ticker, dialog page, SPA pushState page)

**Interfaces:**
- Consumes: T3 instance/queue, T4 boundary.
- Produces (wire args/results, JSON):
  - `open {url}` → `{url, title}`; refuses off-grant with `outside_grant` before loading
  - `read {mode: outline|aria|text|tables|links, find?, offset?, max_chars?=4000}` → `{text, total_chars, next_offset?}`; frames of other origins as `[blocked frame: host]`
  - `act {ref, action: click|type|press|select, text?}` → `{url, title, changed: Bool, point: {x,y}}`; stale ref → `bad_args` "ref gone, read again"
  - `eval {js}` → `{json}`; `screenshot {}` → `{path}` (Desktop writes `GrantDir/shot-<n>.png`, spec §6.2); any result whose response line would pass `MaxLine` is written to `GrantDir/result-<n>.txt` and answered `{path, total_chars}`; the Go side prints the head inline and the path (F17)
  - `cookies {host}` → `[{name,value,domain,path,expires,httpOnly,secure,sameSite}]`
  - `var injecting: Bool` on the instance (main actor), true only while `BrowserInput` sends events
  - Inject: document-start `WKUserScript` in content world `.world(name: "agent")`, `forMainFrameOnly: false`, guarded to granted origins.
- Vendoring: extract `injectedScriptSource` from `playwright-core@1.66.0` (the step the spike did under ask #2746), commit the decoded file with its version and SHA-256 in a header comment.

- [ ] **Step 1: Failing tests:**
  - `testOutlineHasRefsAndIsShort` — login fixture outline ≤ 120 tokens (chars/4), contains `o1`… refs for the two inputs and the button.
  - `testAriaUsesPlaywrightRefs` — `read aria` contains `[ref=e` and the button's name.
  - `testActClickTypeSubmitsForm` — `act o2 type "x"`, `act o3 click` → fixture's result text appears in the next `read text`.
  - `testActWorksWhileAppInactive` — with another `NSRunningApplication` frontmost (skip under `WindowServerTestGate` if none), click still lands (spike result).
  - `testStaleRefAfterNavigation` → `bad_args`, message "ref gone, read again".
  - `testSPAUrlChangeIsSettled` — pushState 1.5 s after click → `changed == true`, URL new.
  - `testSettleCappedOnBusyPage` (Review Focus 3) — ticker fixture → `act` returns in < 12 s.
  - `testDialogDoesNotHangAct` (Review Focus 2) — `alert`/`confirm`/`beforeunload` fixture → answer contains "page dialog:" within budget.
  - `testEvalUnserialisableValue` (Review Focus 4) — `eval "window"` and `eval "throw new Error('boom')"` → `failed` with the message; host still serves the next call.
  - `testEvalRunsInAgentWorld` — page's own `window.__x = 1`; `eval "typeof window.__x"` → `"undefined"`; page cannot read the agent world's globals.
  - `testReadPagingAndFind` — `max_chars 100` returns `next_offset`; `find` returns the matching block.
  - `testCrossOriginFrameMarked` — iframe from the other host → `[blocked frame: other.example.net]`.
  - `testScreenshotWritesFileNotLine` — 4K-size page → response line < 1 KiB, file exists, PNG header.
  - `testLargeResultGoesToGrantFolder` — `eval` returning a 2 MiB string → `{path, total_chars}`, file holds the whole text.
  - `testCookiesForHost` — set-cookie on allowed host → `cookies` returns it, nothing for another host.
- [ ] **Step 2:** `make test-swift FILTER=BrowserCommand` → FAIL.
- [ ] **Step 3:** Implement from the spike (`spikes/webkit-browser/Sources/main.swift`: settle with `navDone` counter fix, direct `mouseDown/Up` and `keyDown/Up` on the view, outline JS).
- [ ] **Step 4:** Same filter → PASS.
- [ ] **Step 5:** Commit `feat(desktop): browser commands on the vendored Playwright script (#3215)`.

### Task 6: The wheel and window placement

**Files:**
- Create: `Services/AgentBrowser/BrowserWheel.swift`, `BrowserPlacement.swift` (off-screen helper `NSWindow`), `BrowserWebView.swift` (`WKWebView` subclass that reports owner `mouseDown`/`keyDown` when `injecting == false`)
- Test: `WatchtowerDesktop/Tests/AgentBrowser/BrowserWheelTests.swift`, `BrowserPlacementTests.swift`

**Interfaces:**
- Consumes: T3 instance, T4 `ownerGestureAt` + `apply(signinOpen:)`, T5 `injecting`.
- Produces:
  - `@MainActor @Observable final class BrowserWheel { enum Holder { case agent, owner }; private(set) var holder: Holder; var signinOpen: Bool; func ownerInput(at: Date); func takeOver(); func giveBack(); func waitForAgent(timeout: Duration) async -> Bool; init(clock: any Clock<Duration>) }`
  - `@MainActor final class BrowserPlacement { static let shared; func attach(_ view: WKWebView, to container: NSView?) }` — `nil` container → helper window at origin (−20000, −20000), `canHide = false`, excluded from window list, no shadow; one window for all
  - T5's `open`/`act`/`login_open` call `wheel.waitForAgent(timeout: .seconds(60))`; false → `owner_wheel`.

- [ ] **Step 1: Failing tests** (test clock, no sleeps):
  - `testOwnerClickTakesWheel`, `testAgentInputDoesNotTakeWheel` (`injecting == true`).
  - `testAgentActWaitsThenOwnerWheel` — owner holds → `act` answers `owner_wheel` after 60 s of test clock; `read` answers at once.
  - `testWaitingActDroppedWhenClientLeaves` — owner holds, `act` waits, the client disconnects, the wheel returns → the action never runs.
  - `testAutoReturnAfterTwoMinutes` — no owner input for 120 s → holder agent.
  - `testNoAutoReturnOnSigninHost`, `testNoAutoReturnWhileSigninOpen`, `testTimerRestartsBackOnGrantedHost` (F6).
  - `testGiveBackClosesSigninHost` — on a sign-in host, `giveBack()` → page is `blocked.html`.
  - `testRunningActionFinishesWhenOwnerClicks` — owner click during an `act` → that act completes, next waits.
  - `BrowserPlacementTests.testMoveKeepsSameViewNoReload` — attach to panel, then `nil`, then panel → same object, `navigationCount` unchanged.
  - `testHiddenViewStillRunsAndTakesInput` — attached to helper, window minimised or app hidden (skip without WindowServer) → `act` still lands, rAF ticks.
- [ ] **Step 2:** `make test-swift FILTER='BrowserWheel|BrowserPlacement'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same filter → PASS.
- [ ] **Step 5:** Commit `feat(desktop): browser wheel and off-screen placement (#3215)`.

### Task 7: Desktop UI — panel, chip, start page, switches, chat inspector

**Files:**
- Create in `WatchtowerDesktop/Sources/Views/AgentBrowser/`: `BrowserPanelModel.swift`, `BrowserPanelView.swift` (address, grant line, status/wheel line, Stop, back/forward/reload, last-click marker overlay, SSO Allow prompt), `BrowserChip.swift`; `Resources/AgentBrowser/start.html` (from `docs/design/mockups/webkit-agent-browser/start.html`, no network, light/dark)
- Modify: `Views/Workbench/Asks/OwnerAskDrawer.swift` (tab **Browser** next to **Asks**), session header (chip), `Views/Chat/ChatInspectorContent.swift` + `WatchtowerCore/Services/Chat/ChatInspectorPolicy.swift` (`case browser`), `Views/Workbench/ProjectSetupScreen.swift` (Toggle **Agent browser**, new `ProjectSetupBrowserSection.swift` on the pattern of `ProjectSetupWorktreesSection`), chat settings (Toggle **Agent browser in chats**: reads `agent_browser_settings.chats` from T1, writes through `watchtower browser enable|disable --chats --json`, same seq/re-read pattern; turning it off closes the unbound chats' instances)
- Test: `WatchtowerDesktop/Tests/AgentBrowser/BrowserPanelModelTests.swift`, `ProjectSetupBrowserSectionTests.swift`, `ChatInspectorBrowserTests.swift`; `make desktop-shots`

**Interfaces:**
- Consumes: T3 `BrowserHost.instancesChanged`, T5 last `act` point, T6 wheel/placement, T4 `onOwnerOffGrant`/`allowSignin`.
- Produces: `BrowserPanelModel(key:host:)` with `@Published`-style observable `state: .start | .page(url, title) | .blocked(host) | .signinPrompt(from, host)`, `wheel`, `grantLine`, `func stop()`, `func back()/forward()/reload()`, `var autoOpened: Bool`.
- The CLI toggle write: `watchtower browser enable|disable --workbench N --json` (T8) with a seq counter and re-read on error, as `ProjectSetupWorktreesSection` does. Turning off: host closes that workbench's instances and ends their grants (S2).

- [ ] **Step 1: Failing tests:**
  - `testPanelOpensOnceOnFirstOpen` — first successful `open` → drawer selects Browser; owner closes; second `open` → stays closed, chip visible.
  - `testStopEndsGrantAndShowsStart` — `stop()` → grant `ended_at` set, state `.start`.
  - `testBackForwardReloadTakeWheel`.
  - `testLastClickMarkerClearedOnNavigation`.
  - `testSigninPromptAllowAndNotNow` — Allow → `allowSignin` called; Not now → blocked page.
  - `testSwitchOffClosesInstances` (F11 Swift half) — `agent_browser = 0` observed → instances of that workbench closed, grants ended.
  - `testChatSwitchOnlyForUnboundChats` (S6) — chat bound to workbench follows the workbench column even when the chat setting is off.
  - `ChatInspectorBrowserTests.testInspectorSwitchesToBrowserOnFirstOpen`.
  - `ProjectSetupBrowserSectionTests.testToggleWritesThroughCLIAndRereadsOnError`.
- [ ] **Step 2:** `make test-swift FILTER='BrowserPanel|ProjectSetupBrowser|ChatInspectorBrowser'` → FAIL.
- [ ] **Step 3:** Implement with design-kit components; copy and layout from `panel.html` states 1–11.
- [ ] **Step 4:** Same filter → PASS; register the panel states (start, page, wheel, blocked page with `blocked.html`, sign-in prompt, chat inspector, both switches) in `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`, run `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare with mockup states 1–8 and 11 (attach the shots to the task's done comment).
- [ ] **Step 5:** Commit `feat(desktop): browser panel, chip, start page and switches (#3215)`.

### Task 8: CLI verbs, identity, audit

**Files:**
- Create: `cmd/browser_verbs.go` (`open read act eval screenshot login`), `internal/agentbrowser/identity.go` (moved `browserSession` + chat rule), `internal/agentbrowser/client.go` (grant read → cookie state → `install_grant`, verb calls, output limits), `internal/agentbrowser/audit.go` (rewritten: insert `ok=NULL` before, update after)
- Modify: `cmd/browser.go` (`enable`/`disable`/`status`/`log` kept; `enable|disable --chats` writes the chat switch (T1); `status` loses requirement checks; `log` prints "unfinished"; `--chat N`), `cmd/process_role.go` (`browser <verb>` → `cli:browser`)
- Test: `cmd/browser_verbs_test.go`, `internal/agentbrowser/identity_test.go`, `client_test.go`, `audit_test.go`

**Interfaces:**
- Consumes: T1 db, T2 client.
- Produces:
  - `func ResolveKey(ctx, d *db.DB, getenv func(string) string, cwd string) (key string, workbenchID int64, err error)` — `session:N` from `WATCHTOWER_TERMINAL_SESSION_ID` + cwd inside a live folder of its workbench; `chat:N` from `WATCHTOWER_CHAT_CONVERSATION_ID` + cwd == `ChatCwd`; else error with §4 copy
  - `func Run(ctx, deps Deps, key, verb string, args VerbArgs) (Result, error)`; `type Deps struct { DB *db.DB; Dial func(ctx, sock string, h browserwire.Hello) (*browserwire.Client, error); OutputDir string; Now func() time.Time }`
  - `func ExitCode(err error) int` (0/1/2/3 per Global Constraints)
  - Grant reader: `readGrant` kept (BROWSER-04 check kept), first reader calls `SetBrowserGrantDecision`, builds `grantState` (kept), sends `install_grant {grant_id, cookies}`.
  - `login <host>`: files the sign-in ask (workbench; the chat `browser_signin` card is added by T9 behind `type SigninFiler func(ctx, key, host string) (string, error)`, which T8 defines and T9 fills for chat keys; until then a chat key answers `failed` "sign-in in a chat comes with browser_request"), sends `login_open`; next call reads `login_state`; on Done fetches `cookies {host}` and upserts `browser_logins` (source `signin`).

- [ ] **Step 1: Failing tests** (fake Desktop server from `browserwire` tests):
  - `TestBrowserCLI_NoDesktopSaysOpenWatchtower` (F1) — exit 3, F1 copy.
  - `TestBrowserCLI_OffRefuses` (F11) — `agent_browser = 0` → code `off`, exit 1, message names the switch; no dial attempted.
  - `TestBrowserCLI_SweptGrant` (F10) — grant row ended by Desktop → `no_grant` with F10 copy, exit 2.
  - `TestBrowserRequest_PendingReturnsSameAsk` belongs to T9; here `TestBrowserCLI_PendingNamesAsk` (F7) — pending row → `no_grant` naming ask #N.
  - `TestBrowserSession_CwdSpacesSubdirAndPrefix` (Review Focus 5), plus the three moved tests `TestBrowserSessionDerivesTheWorkbench`, `…BoundToTheServersFolder`, `…FolderRowsAndCase` (unchanged assertions).
  - `TestBROWSER01_GrantNotHonouredForAnotherInstance` (guard, Go half per §16) — a granted row of instance A; the verb runs against instance B of the same key → `no_grant`, the row of A is not used or changed.
  - `TestDomainAllowed_HostSpelling` (Review Focus 1) — `Example.COM.`, `example.com`, punycode of an allowed IDN → allowed; `example.com.evil.net` → not.
  - `TestBrowserCLI_ChatSwitchOff` — unbound chat with `agent_browser_settings.chats = 0` → code `off`, no dial; bound chat follows its workbench.
  - `TestBrowserSession_ChatCwdOnly` — chat env with another folder → refused.
  - `TestBROWSER03_OneAuditRowPerCallNoContent` (guard, rewritten per §16) — one row per verb, host only, plus `TestBrowserAudit_UnfinishedRow` (F5): process killed after insert → `ok IS NULL`, `log` prints "unfinished".
  - `TestBrowserLogPrintsAuditRowsOnly` (kept) gains the "unfinished" line.
  - `TestBrowserLogin_CancelledSavesNothing` (F14), `TestBrowserGrant_ImportFailureStillGrants` (F15), kept output tests (F17), `TestFILES01_AgentBrowser` kept.
  - `TestBrowserVerbs_BadArgs` — unknown mode/action → exit 1, code `bad_args` (replaces `TestBrowserMCPServeNonObjectArgumentsAreAnError`).
  - `TestProcessRole` / `TestSurfaceFor` — `browser open` → `cli:browser`.
- [ ] **Step 2:** `go test ./internal/agentbrowser ./cmd -run 'Browser|PROJ02|ProcessRole|SurfaceFor|FILES01'` → FAIL.
- [ ] **Step 3:** Implement. Old MCP server code stays compiled until T12. Move the tests that outlive the Chrome engine out of `internal/agentbrowser/session_test.go` into the kept files' tests, assertions unchanged except the call into the new API: `TestBROWSER02_DomainAllowed`, `TestGrantDomainSharedHostingSuffix`, `TestBROWSER02_IPLiteralsRefused` → `allowlist_test.go`; `TestBROWSER04_ReaderRejectsWatchmanAnswer`, `TestParseGrantAnswer` → `grant_test.go`; `TestFILES01_AgentBrowser` → `client_test.go`; `TestSavedLoginsMergeNewestWins`, `TestMergeAndCutState` → `storagestate_test.go`. `TestBROWSER01_GrantEndsWithTheBrowser` and `TestBROWSER03_…` are replaced as listed above (spec §16); every other test in `session_test.go` tests the Chrome child and goes with T12.
- [ ] **Step 4:** Same command → PASS; `make lint-diff`.
- [ ] **Step 5:** Commit `feat(cli): watchtower browser verbs over the Desktop socket (#3215)`.

### Task 9: `browser_request` — workbench ask and chat card, waits

**Files:**
- Create: `internal/tools/browser_request.go`, `internal/agentbrowser/request.go` (filing + waiting), `internal/agentbrowser/request_test.go`, `internal/tools/browser_request_test.go`
- Modify: `internal/agentbrowser/client.go` (fill T8's `SigninFiler` for `chat:` keys with the `browser_signin` card), `internal/tools/workbenches.go` (`workbenchTools` lists it always), `cmd/actions_registry.go` (`buildToolRegistry`: listed for Claude chats on `main`/`target` surfaces only), `internal/chat/actions_contract.go` (one line under the main write tools), chat Claude config tool timeout ≥ 15 min for this tool, `internal/workbenchfolders/merge.go` (`ChatPinnedTools` + `browser_request`)

**Interfaces:**
- Consumes: T1, T2 (`ensure`), T8 `ResolveKey`/grant reader.
- Produces:
  - Tool `browser_request {hosts: [string], reason: string}` → text answer: `allowed: <domains>` | `waits for the owner, ask #N` | `off` | F1 copy | F21 copy | `refused`
  - Card tools (agent_actions `tool` values, exact): `browser_grant`, `browser_signin`; `args_json` = `{"hosts":[…],"reason":"…","instance_key":"chat:N"}`
  - `func Request(ctx, deps RequestDeps, key string, hosts []string, reason string) (string, error)` with `RequestDeps{DB, Dial, Now, Clock, WorkbenchWait: 2*time.Minute, ChatWait: chat.GateApprovalTimeout}`
  - One transaction under `BEGIN IMMEDIATE`: pending row of this instance → return it; else insert the ask (`asks.KindQuestion`, `OriginAgent`, today's four options via `grantAsk`) or the card, and the grant row.

- [ ] **Step 1: Failing tests:**
  - `TestBrowserRequest_NoDesktop` (F1).
  - `TestBrowserRequest_PendingReturnsSameAsk` (F7) — two concurrent calls → one ask, both return its number.
  - `TestBrowserRequest_WorkbenchWaitThenPending` (F22) — no answer in 2 min (fake clock) → "waits for the owner, ask #N"; answer later → next verb reads the grant.
  - `TestBrowserRequest_ChatCardExpires` (F21) — 15 min → card expired, row ended, F21 copy.
  - `TestBrowserRequest_ChatStopWithdraws` (F21) — context cancelled → card withdrawn, row ended.
  - `TestBrowserRequest_SwitchOnWorksWithoutRestart` (F23) — off → `off`; flip on → same server instance files the ask.
  - `TestBrowserRequest_CoveredGrantReturnsAllowed` — live grant covering hosts → `allowed:` at once, no new ask.
  - `TestBROWSER04_ChatCardWatchmanAnswerRejected` — card answered with Watchman attribution → reader rejects (BROWSER-04 list stays green).
  - `TestBrowserRequestListedForClaudeChatsOnly` — Codex chat registry has no `browser_request`.
- [ ] **Step 2:** `go test ./internal/agentbrowser ./internal/tools ./cmd -run 'BrowserRequest|BROWSER04|ChatPinned'` → FAIL.
- [ ] **Step 3:** Implement; the wait ends early on session/chat stop and on the grant ending.
- [ ] **Step 4:** Same → PASS, plus `go test ./internal/orchestrator ./internal/watchmanact -run Browser` (BROWSER-04 guards unchanged).
- [ ] **Step 5:** Commit `feat(tools): browser_request with workbench ask and chat card (#3215)`.

### Task 9b: Chat cards `browser_grant` / `browser_signin` on the Mac and the iPhone

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Actions/MacAgentActionCard.swift` (two kinds), the iPhone chat card renderer under `WatchtowerMobile/Sources/Features/Chats/` (find the `builtin_tool_call` branch in `RelayChatClient.swift` and its card view), `internal/chat/actions_contract_pin_test.go` and its Swift twin
- Test: `WatchtowerDesktop/Tests/AgentActionCardBrowserTests.swift`, iPhone `BrowserCardTests` (`make mobile-test MOBILE_FILTER=BrowserCard`)

**Interfaces:**
- Consumes: T9 tool names and `args_json`.
- Produces: grant card with the four options of today's ask (hosts + reason shown, Other = edit list); sign-in card: Mac = Open panel / Cancel; iPhone = Cancel only with "Sign in on your Mac" (mockup states 9–10).

- [ ] **Step 1: Failing tests:** `testGrantCardShowsHostsReasonAndFourOptions`, `testSigninCardMacOffersPanel`, iPhone `testSigninCardPhoneCancelOnly`, `testGrantCardAnswerWritesAnswer`; contract pin test includes both tool names.
- [ ] **Step 2:** `make test-swift FILTER=AgentActionCardBrowser`; `make mobile-test MOBILE_FILTER=BrowserCard`; `go test ./internal/chat -run ActionsContractPin` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS; register both Mac cards in `DesignShotCatalog.swift` and run `make desktop-shots`, run `make mobile-shots` for the iPhone cards; compare with mockup states 9–10 and attach the shots to the done comment.
- [ ] **Step 5:** Commit `feat(chat): browser grant and sign-in cards on Mac and iPhone (#3215)`.

### Task 10: Chat env and the gate exception

**Files:**
- Modify: `internal/chat/claude_backend.go` (`claudeEnv` sets `WATCHTOWER_CHAT_CONVERSATION_ID`), `internal/chat/connectorpolicy/builtin.go` (`decideBash` branch before the rules)
- Test: `internal/chat/claude_backend_test.go`, `internal/chat/connectorpolicy/builtin_review_test.go`, `builtin_compound_test.go`

**Interfaces:**
- Produces: `func browserVerbLine(line string, self string) bool` in `connectorpolicy` — true only for `shellread.Simple` lines, no wrapper/env prefix/redirect/compound, program `watchtower` or `self` (`os.Executable` with links resolved), words `browser` + one of `open read act eval screenshot login`.

- [ ] **Step 1: Failing tests:**
  - `TestClaudeEnv_ChatConversationID` — env contains `WATCHTOWER_CHAT_CONVERSATION_ID=<id>`.
  - `TestReview_R2_WatchtowerNeverRuled` (guard, extended per §9.2 with owner approval) — new rows: `watchtower browser read`, `'<abs bin>' browser act o3 click` → allowed without a card; every existing row unchanged (other verbs card, no Allow always).
  - `builtin_compound_test.go`: `watchtower browser read; rm -rf x`, `watchtower browser read | tee f`, `FOO=1 watchtower browser read`, `env watchtower browser read`, `watchtower browser read > f`, `watchtower browser enable` → card.
- [ ] **Step 2:** `go test ./internal/chat/... -run 'ClaudeEnv|R2|Compound'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS.
- [ ] **Step 5:** Commit `feat(chat): browser verbs pass the gate, chat id in env (#3215)`.

### Task 11: Skill, allow line, resync

**Files:**
- Create: `internal/devpack/workbenchskill/watchtower-browser/SKILL.md`, `internal/skills/shipped/watchtower-browser/SKILL.md` (same bytes; a test pins equality), `internal/devpack/browser_permission.go` (allow line, pattern of `workbench_cleanup_permission.go`)
- Modify: devpack install/remove/resync (third skill beside `watchtower-workbench` and `watchtower-flow`, Codex copy into `.agents/skills/`, exclude lines), resync calls `UnregisterBrowserMCP` once
- Test: install tests listed in spec §16 "Skill install", `cmd/browser_test.go` PROJ-02 tests (changed per §16 with owner approval)

**Interfaces:**
- Produces: `func browserAllowRule(bin string) string` → `Bash('<bin>' browser:*)`; skill frontmatter `name: watchtower-browser`, description ≤ 50 tokens: "Use when a task needs a web page the session cannot fetch otherwise: open, read and act in the agent browser inside Watchtower through `watchtower browser …`, after the owner grants hosts with browser_request."
- Skill body sections (from design "Skill"): when to use vs fetch/connector; flow `browser_request` → `open` → `read --mode outline` → `act <ref>` → `read`; modes and their cost; waiting while the owner drives or signs in; every error code and what to do; never: passwords in commands, hosts without a grant, screenshots instead of text; Codex chats have no browser.

- [ ] **Step 1: Failing tests:**
  - `TestInstallProjectInstallsSkillHookExcludeAndMCP`, `TestProj02_RemoveProjectLeavesNothingInstalled`, `…LeavesGitStatusClean`, `TestInstallCodex_SkillBytesEqualClaudeCopy`, `TestRemoveCodex_RemovesSkillExcludeAndNeverTrust`, `TestShippedCoreDigestsAreTheFixtures` — extended for the third skill and the allow line; existing assertions kept.
  - `TestPROJ02_UninstallKeepsTheBrowserEntryWhileAPlaceIsLive`, `TestPROJ02_WorkbenchDeleteRemovesTheBrowserEntry`, `TestBrowserMergeKeepsTheEntry` — "entry" = skill + allow line (owner-approved change).
  - `TestBrowserSkill_ShippedEqualsWorkbenchCopy`.
  - `TestResync_RemovesOldBrowserMCPEntry`.
  - `TestBrowserAllowRule_EditedSettingsKept` — a user-edited `settings.local.json` keeps its other rules; our rule added once.
- [ ] **Step 2:** `go test ./internal/devpack ./internal/skills ./cmd -run 'Install|Proj02|PROJ02|Codex|Shipped|BrowserSkill|Resync|BrowserAllow|BrowserMerge'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS.
- [ ] **Step 5:** Commit `feat(devpack): watchtower-browser skill and allow line (#3215)`.

### Task 12: Remove the Chrome engine

**Files:**
- Delete: `internal/agentbrowser/{child,proc,exit_darwin,exit_linux,state,requirements,snapshot,tools,login,session}.go` and their tests — `session_test.go` only after T8 moved the kept guard tests out (check: `grep -n 'func TestBROWSER0\|TestFILES01' internal/agentbrowser/session_test.go` prints only `TestBROWSER01_GrantEndsWithTheBrowser` and `TestBROWSER03_…`, both replaced in T8), `main_test.go`'s stub child, `cmd/mcp_browser.go` + `cmd/mcp_browser_test.go` (after T8 moved its three tests), `internal/devpack/browser.go` + `browser_test.go` except the resync test
- Modify: `internal/fsutil/private_temp_test.go` (drop `wt-browser-state-*`/`config` prefixes), `internal/llmusage/leaves_test.go` entries and the `stdioTransport` comment, every Node/npx/Chrome requirement text (`grep -rn "playwright/mcp\|npx\|Chrome for Testing" internal cmd WatchtowerDesktop/Sources`)

- [ ] **Step 1:** Delete; `go build ./...` → fix references only by removal (no behaviour moves here).
- [ ] **Step 2:** `go test ./internal/agentbrowser ./internal/devpack ./internal/fsutil ./internal/llmusage ./cmd -run 'Browser|LLMUSAGE01|PrivateTemp|ProcessRole'` → PASS; `TestLLMUSAGE01_LeavesRecord` green.
- [ ] **Step 3:** `grep -rn "mcp --browser\|RegisterBrowserMCP\|@playwright/mcp" internal cmd WatchtowerDesktop/Sources` → only the resync's `UnregisterBrowserMCP` remains.
- [ ] **Step 4:** Commit `refactor(agentbrowser): remove the Chrome engine (#3215)`.

### Task 13: Docs and guide

**Files:**
- Modify: `docs/features/agent-browser.md` (rewrite: engine, socket, verbs, wheel, limits from spec §1), `docs/features/README.md` summary, `docs/inventory/agent-browser.md` (BROWSER-01 wording, BROWSER-02 mechanism and new test list, BROWSER-03 `ok=NULL`), `docs/inventory/{workbench,dev-surface,files,plan-usage}.md` mentions (incl. `workbench.md:297`), `docs/features/files-outside-db.md`, `docs/guide/features/workbench/agent-browser.md` (per `docs/guide/WRITING.md`: no install steps; panel, wheel, sign-in, switch; learn card `since` bumped), one line in the chat guide page

- [ ] **Step 1:** Write the docs.
- [ ] **Step 2:** `go test ./docs/guide/...` → PASS (`guide_test.go`, `cards_test.go`).
- [ ] **Step 3:** Commit `docs(agent-browser): WebKit engine, panel and verbs (#3215)`.

### Task 14: Owner check

- [ ] **Step 1:** Build the app from the branch (`make app`). No `check` ask (the owner's standing rule): the controller runs each item itself in the built app (computer-use for the panel, a scripted agent session for the verbs) and writes the result per item into the umbrella's review ask, where the owner tries the same list in the diff review round. Items: F16 (locked screen, Space switch, display sleep — the agent's `read` and `act` keep working), the panel on a real GitHub page (open, read, click, owner takes and gives back the wheel), SSO sign-in on a site the owner uses (Allow prompt, 2FA longer than 2 min keeps the wheel), switch off/on in a running session, a chat browser with the grant card answered from the iPhone.
- [ ] **Step 2:** Fix what fails (a fix is a new commit on the owning task's files with its test) and rerun that item; the owner's own findings come back as review rounds.
- [ ] **Step 3:** Full gate once on the umbrella: `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `scripts/leak-check.sh`, then the PR.
