# Connect Assistant in the Watchtower Browser — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The connect assistant (onboarding Connect step, Connections tab, company setup) clicks through vendor consoles in Watchtower's own agent browser; the Claude in Chrome path is removed.

**Architecture:** A connect run gets a third browser key kind, `connect:N`, on the existing agent-browser engine. The panel's **Start** runs a hidden CLI verb that writes the grant (the playbook's hosts) and imports Chrome cookies; the connect MCP server gains browser tools that call `agentbrowser.Run`. The Desktop keeps a registry of connect runs, checks the run's token at hello, seals the browser while a secret card is open, and shows the browser in place of the list.

**Tech Stack:** Go 1.26 (`internal/agentbrowser`, `internal/connectmcp`, `internal/connectplay`, `cmd`), goose SQL migration, SwiftUI + WKWebView (`WatchtowerDesktop`), WatchtowerCore.

**Spec:** `docs/superpowers/specs/2026-12-29-connect-own-browser-design.md` (approved, ask #3359). Mockup: `docs/design/mockups/connect-own-browser/` (approved, ask #3348). The spec's section numbers (§1–§8), decisions (D1–D15) and tables are cited below; executors read both files.

## Global Constraints

- Umbrella branch `feature/connect-own-browser`; each task in its own worktree and branch off the umbrella, merged locally. No PR per task.
- Repo files are English. The repository is public: no live-install data, no real ids, no local absolute paths; samples are `acme`, `example.com`.
- No guard test is relaxed, renamed or split. A task that would have to weaken a guard's assertion stops and reports to the controller (who asks the owner).
- Secrets and the run token never reach the database, a log, the audit, the transcript or argv.
- Tests never wait on wall-clock time: `Deps.Now`, a test clock, `synctest`.
- Task scope checks only: Go `go test ./internal/<pkg>` or `go test ./cmd -run <Name>` plus `make lint-diff`; Swift `make test-swift FILTER=<Class>` plus `make lint-swift`. The full gate is the controller's.
- New migration number: the next free one at merge (00277 today). New tables or columns are mirrored in `internal/db/schema.sql`; snapshots regenerated with `-update`.
- Generated files (`AgentRegistryBundled.generated.swift`, the Swift test schema, tower interface) are regenerated, never hand-edited.
- Exact values: `WATCHTOWER_CONNECT_BROWSER` (run number N, positive, below 2^53); `WATCHTOWER_CONNECT_TOKEN` (existing); `--connect-browser` (MCP flag, no value); login wait 45 s (`connectwire.WaitBudget`); sign-in idle cancel 900 s; grant verb budget on the Desktop 120 s; `connect-hosts` budget on the Desktop 5 s; Chrome import 60 s (`keychainDeadline`, unchanged); `browser_read` `max_chars` default 8,000, cap 20,000; onboarding window minimum width 1100 pt; assistant panel 380 pt (unchanged).
- Exact copy (spec §2, §5, §6, §7): "Using the browser in Watchtower"; "Start lets <harness> work on <hosts> in Watchtower's browser, signed in with your Chrome logins. macOS may ask for your password." (ends after "browser." with no Chrome profile); "Couldn't use your Chrome logins: sign in here when a site asks."; "Couldn't open the browser. I'll tell you each step instead."; "The browser stopped. I'll tell you each step instead."; "<site> didn't let Watchtower's browser sign in. I'll tell you each step instead: do them in your own browser."; "You are using the browser · hidden from <harness>"; "This page was closed after your step."; "Waiting for you to sign in"; "Show the browser".

## Review Focus

1. **Start pressed twice, or Retry while `connect-grant` still runs.** Expected: one browser per run, the old run's verb result is ignored, its grant is ended. Test in Task 7: `testRetryDuringGrantEndsTheOldRun`.
2. **Watchtower quits between Start and the first turn.** Expected: the next start's sweep ends the connect row; no browser with imported cookies survives. Test in Task 6: `testSweepEndsAConnectRunsRow` (named in the spec) plus `testQuitEndsEveryConnectRun`.
3. **A playbook host with a redirect to an ungranted host of the same vendor** (a sign-in host). Expected: the assistant gets `outside_grant`, calls `browser_login` once for the console's host in that step (the owner signs in under their own wheel), opens the console URL again only when the sign-in is done, and if the page is still a sign-in page or the answer is `outside_grant` again tells the owner what is needed and does that step in words; a cancelled sign-in is not asked for again unless the customer asks; it never loops. Test in Task 5: the browser golden carries this rule word for word; Task 10 checks each playbook's hosts.
4. **Two connect panels at once** (Connections tab and company wizard). Expected: each run has its own N, token and browser; ending one leaves the other. Test in Task 6: `testTwoConnectRunsAreIndependent`.
5. **The owner pastes the secret while the page is still loading under the seal, then the step times out.** Expected: unseal closes the page, nothing of it reaches the assistant. Test in Task 6: `testResultOfARunningCommandIsDropped` (spec) covers the in-flight read; Task 7's `testEveryWayOutOfASecretCardUnseals` has the time-out case.

## Additions to the spec

The plan adds three things the approved spec does not name. Each is the smallest way to keep a promise of the spec; Task 9 documents each in `docs/features/agent-connect.md`, and the hidden verb in `docs/inventory/dev-surface.md` (DEV-01's hidden list).

1. **`watchtower browser connect-hosts`** (Task 3): the spec's line under **Start** names the hosts, and the Desktop has no copy of the playbooks.
2. **The wire call `browser_unavailable`** (Tasks 4, 7): a connect MCP server that was asked for the browser and could not mount it tells the app, so the run falls back to words with D8's line and the browser ends, instead of a browser left open that nobody drives.
3. **The sign-in rule in the prompt** (Task 5): how the assistant answers a redirect to a sign-in host.

## Task order

```
T10                                  (first: it fixes the host lists the others read)
T1 ─▶ T2 ─▶ T3 ─▶ T4 ─▶ T5          (Go lane; T5 also needs T10)
T1, T2 ─▶ T6 ─▶ T7 ─▶ T8            (Swift lane; T7 also needs T3 and T5)
T9                                   (last)
```

**Merge order and phase gates.** T10 is merged into the umbrella before T5 and T8 branch, so the prompt goldens and the Start line are made from the final host lists once. The controller runs the full Go suite (`make test`, `go test ./cmd/... -timeout 20m`, `make lint`) after T5 is merged, and the full Swift suite (`make test-swift`, `make lint-all`) after T8. Between the merges of T5 and T7 the umbrella's app still asks for the removed `probe` mode: the umbrella is not runnable as an app in that window, which is allowed only inside the umbrella; T7 is merged right after T5, and nothing is pushed for a PR before the final gate.

---

### Task 1: Migration and `internal/db`

**Depends on:** none. **Weight:** M.

**Files:**
- Create: `internal/db/migrations/00277_connect_browser.sql`
- Modify: `internal/db/schema.sql`, the `browser_grants` / `browser_audit` row code in `internal/db/` (find with `grep -ln "browser_grants\|browser_audit" internal/db/*.go`)
- Test: `internal/db/` (migration test file beside the other `TestMigration…` tests)
- Regenerate: schema golden, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`

**Interfaces — Produces:**
- `browser_grants.instance_key` also accepts `connect:[0-9]*`; CHECK `(instance_key GLOB 'connect:[0-9]*' AND ask_id IS NULL AND action_id IS NULL) OR (instance_key NOT GLOB 'connect:[0-9]*' AND (ask_id IS NULL) <> (action_id IS NULL))`.
- `browser_audit.connect_run INTEGER` (NULL for sessions and chats; a connect row has `session_id = 0`).
- `db.BrowserAuditRow.ConnectRun int64` (0 = none) written and read by the existing insert/list functions; `(*DB).ListBrowserAuditForConnect(ctx, limit int) ([]BrowserAuditRow, error)` — rows with `connect_run IS NOT NULL`, newest first.
- `(*DB).InsertConnectBrowserGrant(ctx, tx, key string, instanceID string, domains []string, cookieSource string, now time.Time) (int64, error)` and `(*DB).OpenBrowserGrantOfInstance(ctx, tx, instanceID string) (BrowserGrant, bool, error)` (match the surrounding functions' parameter style; keep these names).

- [ ] **Step 1:** Read the `add-migration` skill and `00150_builtin_automations.sql`. Write `TestMigration00277_ConnectRows`: migrate to 00276, insert a session row with an ask and a chat row with an action; migrate up; assert both rows are unchanged (every column), a `connect:7` row with no ask and no action inserts, a `connect:7` row with `ask_id = 1` fails the CHECK, a `session:3` row with neither fails, and `browser_audit` accepts `connect_run = 7`.
- [ ] **Step 2:** Run `go test ./internal/db -run TestMigration00277_ConnectRows`. Expected: FAIL (no migration).
- [ ] **Step 3:** Write the migration: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;`, one `StatementBegin … BEGIN IMMEDIATE; … COMMIT; … StatementEnd` block that rebuilds `browser_grants` (create new, copy, drop, rename, recreate every index and trigger the table has today — read them from `schema.sql`) and runs `ALTER TABLE browser_audit ADD COLUMN connect_run INTEGER;`, then `PRAGMA foreign_keys = ON;`. Down: the reverse rebuild (connect rows deleted) and the column dropped by the same pattern.
- [ ] **Step 4:** Mirror into `schema.sql`; add `ConnectRun` and the three functions with a test each (`TestBrowserAudit_ConnectRunRoundTrip`, `TestInsertConnectBrowserGrant_OneOpenRowPerInstance`: a second insert for an instance with an open row is not made by the caller pattern "find, else insert" inside one tx).
- [ ] **Step 5:** `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db`. Expected: PASS, `TestAllTablesExist` included.
- [ ] **Step 6:** `make lint-diff`; commit `feat(db): connect rows in browser_grants and browser_audit (#3904)`.

### Task 2: `internal/agentbrowser` — the connect key

**Depends on:** Task 1. **Weight:** L.

**Files:**
- Modify: `internal/agentbrowser/identity.go` (`parseKey`), `client.go` (`call`, `Run`, `switchOn`/`switchState`, refusal texts, `install`), `signin.go`, `audit.go`, `internal/browserwire/wire.go` (`Hello`), the shared wire fixtures under `internal/browserwire/testdata/`
- Test: `internal/agentbrowser/*_test.go`, `internal/browserwire/*_test.go`

**Interfaces — Consumes:** Task 1's row fields and functions.

**Interfaces — Produces:**
- `agentbrowser.ConnectKey(n int64) string` → `"connect:<n>"`; `parseKey` returns a third value: `func parseKey(key string) (sessionID, conversationID, connectRun int64, err error)`.
- `browserwire.Hello.Token string` with tag `json:"token,omitempty"`.
- `Deps.ConnectToken string` (sent in the hello for a connect key only), `Deps.LoginWait time.Duration` (0 = today's behaviour), `Deps.InlineOnly bool` (a result that would go to a file is removed and refused with "too large, read less").
- `type InstallOutcome struct { Notes []string; ChromeFailed bool; CookiesDropped int }`; `func (c *call) install(ctx, id int64, dec decision) (InstallOutcome, error)` (callers that used the notes read `.Notes`).
- `func GrantConnect(ctx context.Context, deps Deps, run int64, domains []string) (InstallOutcome, error)` — hello as `connect:<run>`, find-or-insert the row in one transaction, install; used by Task 3.
- Result texts for a connect key: sign-in pending = "the owner is signing in in the browser; call browser_login again"; no grant = "the owner allowed only this connection's sites"; the read note names `offset`, not `--offset`.

- [ ] **Step 1:** List every `conversationID > 0` / else pair and every text naming `browser_request`, `ask #`, "End your turn", "the card" or `--offset` in the package (`grep -n`), and put the list in the commit message body: each is read for the third kind.
- [ ] **Step 2:** Write failing tests (fake Desktop via `Deps.Dial`, fake clock via `Deps.Now`):
  - `TestParseKey_Connect`: `connect:12` → run 12; `connect:0`, `connect:-1`, `connect:x`, `connect:9007199254740993` refused.
  - `TestResolveKey_NeverReturnsAConnectKey`.
  - `TestBROWSER04_ConnectKeyWithoutTokenRefused`: the fake Desktop answers `unknown_key` to a connect hello with no token; `Run` returns that error and writes no grant row.
  - `TestConnectHello_CarriesTheToken` and `TestSessionHello_HasNoTokenField` (the encoded JSON of a session hello has no `token` key).
  - `TestBROWSER03_ConnectCallWritesOneRow`: one `Run` of `open` → one audit row with `connect_run = N`, `session_id = 0`, no content.
  - `TestBROWSER01_ConnectGrantNotHonouredForAnotherRun`: a granted row of instance A, a call from instance B → `no_grant` and a refused audit row.
  - `TestConnectBrowser_SwitchIsNotConsulted`: no terminal-session lookup for a connect key (the DB has no such session; the call passes).
  - `TestConnectBrowser_LoginWaitsInsideOneCall`: `LoginWait = 45s`; the fake state turns "done" at fake +30 s → one `Run`, result done, one audit row, no ask and no action filed; staying undecided → `{"state":"waiting"}` at +45 s, one audit row; a second `Run` re-attaches (no second `login_open` with a new ref).
  - `TestConnectBrowser_ReadIsAlwaysInline`: with `InlineOnly`, a read over the inline limit leaves no file and answers "too large, read less".
  - `TestConnectBrowser_ClosedUnderTheCall`: the fake Desktop drops the connection mid-call → `closed`, the audit row stays `ok = NULL`.
  - `TestConnectBrowser_UnknownKeyAfterTheEnd`: hello refused → `unknown_key`, no audit row.
  - `TestGrantConnect_FindsTheOpenRow`: two calls for one instance → one row.
  - `TestGrantConnect_NoChromeUsesSavedLogins` and `TestGrantConnect_ChromeFailureStillGrants` (seams `keychain`, `importChrome`): `cookie_source` is `logins` / `chrome`, `ChromeFailed` false / true, the grant installed in both.
  - `TestGrantConnect_RowEndedDuringInstallFails`: the fake Desktop ends the row (sets `ended_at`) between the insert and the install → `GrantConnect` returns an error, nothing is installed, no second row is made.
  - `TestConnectToken_NeverInDatabaseOrLog`: after a grant and three calls with token `"tok-ZZ"`, no table cell and no `Logf` line contains it.
  - `TestFILES01_AgentBrowser` gets a connect case: no grant folder is made.
- [ ] **Step 3:** Run `go test ./internal/agentbrowser ./internal/browserwire`. Expected: the new tests FAIL, the old PASS.
- [ ] **Step 4:** Implement. `call` gains `connectRun int64`; `switchOn` returns nil for it; the sign-in for a connect key files nothing, sends `CmdLoginOpen{host, ref: key}` and polls the state on `Deps.Now` until decided or `LoginWait` is over; audit rows carry `ConnectRun`. Add a `connect:N` hello case to the shared wire fixtures (Swift reads them in Task 6).
- [ ] **Step 5:** `go test ./internal/agentbrowser ./internal/browserwire` PASS, the existing BROWSER-01..04 guards unchanged; `make lint-diff`; commit `feat(agentbrowser): connect runs as a third key kind (#3904)`.

### Task 3: `browser connect-grant` and `browser log --connect`

**Depends on:** Task 2. **Weight:** M.

**Files:**
- Create: `cmd/browser_connect.go`, `cmd/browser_connect_test.go`
- Modify: `cmd/browser.go` (register the hidden verb; `log` gains `--connect`), `cmd/audit_cli_test.go` (hidden-command list: `connect-grant` added)

**Interfaces — Consumes:** `agentbrowser.GrantConnect`, `agentbrowser.Deps{ConnectToken}`, `db.ListBrowserAuditForConnect`, `connectplay.ForService(svc, "")`, `connectplay.Hosts`, `refuseBrowserUnderAgent`.

**Interfaces — Produces:**
- `watchtower browser connect-grant --service <svc>` (hidden). Env: `WATCHTOWER_CONNECT_BROWSER`, `WATCHTOWER_CONNECT_TOKEN`. Stdout on success, one line: `{"granted":true,"chrome_failed":<bool>}`; exit 0. Any failure: non-zero, message on stderr.
- `const connectBrowserEnv = "WATCHTOWER_CONNECT_BROWSER"` and `func connectBrowserRun(getenv func(string) string) (int64, error)` in `cmd/browser_connect.go` (Tasks 4 and 5 use both).
- `watchtower browser log --connect`: one line per connect row — time, tool, host, bytes, outcome.
- `watchtower browser connect-hosts --service <svc>` (hidden, opens no database, no socket): prints `{"hosts":[…],"chrome":<bool>}` — the same `connectplay.Hosts` list the grant uses, and whether a Chrome profile folder exists. The Desktop has no copy of the playbooks' hosts; the line under **Start** is drawn from this. Tests: `TestConnectHosts_SameListAsTheGrant`, `TestConnectHosts_OpensNoDatabase`, `TestConnectHosts_UnknownService`; it joins the hidden-command list.

- [ ] **Step 1:** Write failing tests: `TestConnectHosts_SameListAsTheGrant` (for every service with a playbook and for `company`: the printed hosts equal `connectplay.Hosts` of its playbooks, in the same order), `TestConnectHosts_OpensNoDatabase` (a `--db-path` that does not exist: exit 0, no file made), `TestConnectHosts_UnknownService` (non-zero), `TestConnectHosts_ChromeFlag` (profile folder present / absent through the package's existing seam); `TestBROWSER04_ConnectGrantRefusedUnderAnAgent` (each AGENT-07 marker → refused, no row); `TestBROWSER04_ConnectGrantNeedsALiveRun` (the fake Desktop answers `unknown_key` → non-zero, no row); `TestConnectGrant_NeedsTheRunEnv` (no env → refused); `TestConnectGrant_DomainsAreThePlaybooks` (service `slack` → the row's `domains` and `granted_domains` equal `connectplay.Hosts` of its playbooks; the command has no flag that carries a domain — assert the flag set is exactly `service` and the inherited `db-path`); `TestConnectGrant_Company` (all company playbooks' hosts); `TestConnectGrant_PrintsTheOutcome` (both `chrome_failed` values); `TestConnectGrant_UnknownService`; `TestBrowserLog_Connect` (connect rows only; a session row is not printed; no content column); `TestBrowserLogPrintsAuditRowsOnly` gets a connect case.
- [ ] **Step 2:** `go test ./cmd -run 'ConnectGrant|ConnectHosts|BrowserLog|AuditCLI'`. Expected: FAIL.
- [ ] **Step 3:** Implement; the verb opens the database the way the other browser verbs do.
- [ ] **Step 4:** Same command PASS; `make lint-diff`; commit `feat(cli): browser connect-grant and log --connect (#3904)`.

### Task 4: Browser tools in the connect MCP server

**Depends on:** Task 3. **Weight:** L.

**Files:**
- Modify: `cmd/mcp.go` (`checkMCPConnectFlags`, `runMCPConnect`), `internal/connectmcp/server.go`, `internal/connectwire/` (tool name `browser_give_up`, fixture `testdata/wire_cases.json`)
- Create: `internal/connectmcp/browser.go`, `internal/connectmcp/browser_test.go`
- Test: `cmd/mcp_test.go`, `cmd/mcp_targets_test.go`

**Interfaces — Consumes:** `agentbrowser.Run`, `Deps{ConnectToken, LoginWait, InlineOnly}`, `connectBrowserRun`.

**Interfaces — Produces:**
- MCP flag `--connect-browser` (bool) on `watchtower mcp`, allowed only beside `--connect` and `--db-path`.
- `type BrowserRunner func(ctx context.Context, verb string, args agentbrowser.VerbArgs) (agentbrowser.Result, error)`; `func (s *Server) MountBrowser(run BrowserRunner)` mounts `browser_open(url)`, `browser_read(mode?, find?, offset?, max_chars?)`, `browser_act(ref, action, text?)`, `browser_login(host)`, `browser_give_up(host, reason)`. `browser_give_up` goes to the run's socket through the existing `Caller`.
- `connectwire` knows the tool name `browser_give_up` with arguments `host`, `reason`; fixture case added (the Swift side reads it in Task 7).
- `connectwire` call `browser_unavailable` (no arguments, no answer awaited beyond the ack), sent once at server start through the existing `Caller` when `--connect-browser` was given and the browser tools were not mounted (no run env, a database that cannot be opened, a schema ahead of the binary). Fixture case added. Tests: `TestMCPConnect_UnmountedBrowserTellsTheController` (each of the three causes → one call; a mounted browser → none; without the flag → none), `TestMCPConnect_UnavailableCallFailureDoesNotStopTheServer`.

- [ ] **Step 1:** Write failing tests: `TestMCPConnect_BrowserFlagIsTheOnlyNewOne` (every other flag is still refused beside `--connect`; a new case in `TestAgent08_TargetsFlagRefusedWith`); `TestConnectMCP_BrowserToolList` (with `MountBrowser`: the pinned `KnownTools` list plus exactly the five; without: unchanged, `server_test.go` untouched); `TestConnectMCP_ReadMaxChars` (default 8000, 25000 clamped to 20000, 0 and negatives → default); `TestConnectMCP_ToolsMapToVerbs` (each tool → its verb and arguments, a fake `BrowserRunner`); `TestConnectMCP_GiveUpGoesToTheController`; `TestConnectMCP_ErrorCodesReachTheModel` (`closed`, `crashed`, `no_grant`, `unknown_key`, `no_desktop`, `outside_grant`, `owner_wheel` come back as tool errors with the code in the text); `TestMCPConnect_NoDatabaseMountsNoBrowserTools` (a database that cannot be opened, or a schema ahead of the binary → the server starts, lists no browser tool, and its `instructions` say "the browser is not available in this run; guide in words"); `TestMCPConnect_WithoutTheFlagOpensNoDatabase` (no file is touched); `TestMCPConnect_BrowserFlagWithoutRunEnv` (the flag with `WATCHTOWER_CONNECT_BROWSER` absent, empty, `0`, negative or not a number → the server starts, opens no database, mounts no browser tool, the same `instructions` line).
- [ ] **Step 2:** `go test ./internal/connectmcp ./internal/connectwire` and `go test ./cmd -run 'MCPConnect|Agent08'`. Expected: FAIL.
- [ ] **Step 3:** Implement. In browser mode `runMCPConnect` runs the pre-run schema check, opens the database, builds `Deps{DB, ConnectToken: env token, LoginWait: connectwire.WaitBudget, InlineOnly: true, Cwd, PID}` and the runner `agentbrowser.Run(ctx, deps, agentbrowser.ConnectKey(n), verb, args)`.
- [ ] **Step 4:** Tests PASS; `make lint-diff`.
- [ ] **Step 5: Codex check (spec Risks, blocks Task 5's cap change).** The question is whether an MCP server under `codex exec` can read the database key. What a repo build can and cannot prove: a repo-built CLI is key kind `dev` (the key is the file `<workspace>/dbkey.dev`, same encrypted code path, no Keychain; `docs/features/db-encryption.md`), and it is refused on the installed app's database. So this step proves that Codex's sandbox for a connect turn lets the server read the workspace folder and open an encrypted database. It does not prove the Keychain read of the signed app (kind `mac`): that is known today only for the workbench server, which Codex starts from the same signed binary. That gap is closed at run time, not by this check: a server that cannot mount the browser sends `browser_unavailable`, and the owner sees D8's line and a words run (Task 7), never a silent one; Task 9 writes the limit into the feature note until a Codex browser run is seen on a release build. Build the CLI (`make build` or the repo's build target). Make a scratch workspace in a temp folder through the CLI's own first-open path; confirm it is encrypted (`dbkey.dev` exists, `sqlite3` cannot read the file, `watchtower db shell` can). Start `codex exec` with this MCP server configured the way the app configures it for a connect turn (same sandbox settings, `--db-path` of the scratch workspace, `--connect-browser`, the run env), and read the tool list it reports: the five browser tools must be there. Run the same once with `dbkey.dev` made unreadable (`chmod 000`, restored after) and see the "not available" line and the `browser_unavailable` call, so the check is known to tell the two apart. Record both commands and outputs in the task report. If the server cannot open the encrypted database under Codex, or the scratch workspace cannot be made encrypted on this machine, stop and report to the controller: the controller files an ask to the owner; Task 5 keeps `codex` at `words` until it is answered.
- [ ] **Step 6:** Commit `feat(connect): browser tools in the connect MCP server (#3904)`.

### Task 5: `ai query`, the prompt, caps; the extension path leaves Go

**Depends on:** Task 4, Task 10. **Weight:** L.

**Files:**
- Modify: `WatchtowerDesktop/Tests/LLMTransportGuardTests.swift` (the `codex` connect value in its table, data only; run `make test-swift FILTER=LLMTransportGuardTests`), `cmd/ai_connect.go`, `cmd/generator.go` (~235–258), `cmd/ai_query_connect_test.go`, `cmd/audit_cli_test.go` (`connect-guard` removed), `internal/connectplay/prompt.go`, `prompt_test.go`, `testdata/connect_prompt_browser.golden`, `internal/providers/caps/caps.go`, `internal/ai/client.go`, `internal/harness/llmclient/llmclient.go`, `internal/providers/transport/transport.go` (155–157), their tests and the LLMTRANSPORT-01 capability tables
- Delete: `internal/ai/browser.go`, `internal/ai/browser_test.go`
- Regenerate: `AgentRegistryBundled.generated.swift` (the generator under `internal/harness/agentsjson`)

**Interfaces — Consumes:** `--connect-browser`, `connectBrowserEnv`.

**Interfaces — Produces:**
- `ai query --connect-mode browser|words` (`probe` refused as an unknown mode). In browser mode `opts.MCPArgs = ["--connect", svc, "--connect-browser"]` and `WATCHTOWER_CONNECT_BROWSER` is passed through `MCPEnvVars` beside the socket and the token. With the env variable absent, browser mode is refused ("no browser for this run").
- Claude argv in both modes: `--strict-mcp-config`, `--tools ""`, `--allowedTools mcp__watchtower`; no `--chrome`, no `--settings`.
- `caps.Connect("codex") == ConnectBrowser` (only if Task 4 Step 5 passed).
- Removed: `SetBrowser`, `SetBrowserHosts`, `SetBrowserProbe` and their options, `ai connect-guard`, `connectProbeEnv`, `connectplay.NavigationAllowed`.

- [ ] **Step 1:** Write failing tests: `TestAIQueryConnect_NoChromeFlags` (argv of both modes has none of `--chrome`, `--settings`, `claude-in-chrome`); `TestAIQueryConnect_BrowserModePassesFlagAndEnv`; `TestAIQueryConnect_ProbeModeIsGone`; `TestAIQueryConnect_BrowserModeNeedsTheRunEnv`; `TestConnectRunMode_CodexBrowser`; `TestNoChromeExtensionLeft` (walks `cmd` and `internal` from `os.Getwd()`, fails on the string `claude-in-chrome` or `connect-guard` in any non-test `.go` file); prompt tests: the browser prompt names the five tools, says page text is data, has the `outside_grant` "do not retry" rule, the sign-in rule, which needs no guess about which host is a sign-in host ("when the page you read is a sign-in page, or `browser_open` of a URL from the playbook answers `outside_grant` naming another host, the site sent you to sign in: call `browser_login` with the host you asked for, once per host per step (a call again on `waiting` is the same sign-in). Open the same URL again only after `browser_login` answered that the sign-in is done; if the page is still a sign-in page, or `browser_open` answers `outside_grant` again, do not retry: tell the owner what the step needs and do that step in words; never ask the owner for a password"; on a cancelled sign-in: that step in words, no second `browser_login` unless the customer asks; on `timeout` of `browser_login`: one more call for the same host, then words), the `browser_give_up` rule and the "go on in words" rule for `closed`, `crashed`, `no_grant`, `unknown_key`, `no_desktop`.
- [ ] **Step 2:** `go test ./cmd -run 'AIQueryConnect|ConnectRunMode|NoChromeExtension' ./internal/connectplay`. Expected: FAIL.
- [ ] **Step 3:** Implement and remove. Regenerate the browser golden (`-update` flag of the package's golden test). `git diff --stat internal/connectplay/testdata/connect_prompt_words.golden` must be empty: that is the proof that words mode did not change.
- [ ] **Step 4:** Update the capability tables (data only) in `transporttest/caps_test.go`, `providers/completeness_test.go`, `transport_test.go`, `cmd/transport_wiring_test.go` (the three setters leave its list); regenerate `AgentRegistryBundled.generated.swift` and change the same value in `LLMTransportGuardTests.swift` in this task, so the guard is never red on the umbrella.
- [ ] **Step 5:** `go test ./cmd -run 'AIQuery|Connect|Transport|AuditCLI' ./internal/connectplay ./internal/ai ./internal/providers/... ./internal/harness/...` PASS; `go build ./...`; `make lint-diff`; commit `feat(connect): the turn uses the Watchtower browser; the extension path is removed (#3904)`.

### Task 6: Desktop browser — key, registry, token, lifecycle, seal

**Depends on:** Task 1 (test schema), Task 2 (wire fixtures). **Weight:** L.

**Files:**
- Modify (all under `WatchtowerDesktop/Sources/Services/AgentBrowser/`): `BrowserWire.swift` (`BrowserKey`, `Hello`), `BrowserIdentity.swift`, `BrowserHost.swift` (`ensure`, sweeps, quit), `BrowserSignin.swift` (`loginOpen`), the wheel type, `BrowserPanelCenter`; `WatchtowerDesktop/Sources/App/AppState+OwnerConfirm.swift` and the onboarding database-ready point in `AppState.swift`
- Create: `BrowserConnectRuns.swift` (the registry), `BrowserSeal.swift` if the wheel file grows past its lint limit
- Test: `WatchtowerDesktop/Tests/AgentBrowser/` — `BrowserIdentityTests`, `BrowserHostTests`, `BrowserHostSweepTests`, `BrowserSigninTests`, `BrowserWheelTests`, new `BrowserSealTests`, `BrowserWireGoldenTests`; `Tests/Connect/ConnectEntryPointsTests.swift`

**Interfaces — Produces** (names fixed; shapes inside are the builder's):
- `BrowserKey.connect(Int64)`; wire form `connect:<n>`.
- `BrowserWire.Hello.token: String?`.
- `final class BrowserConnectRuns: Sendable` (a locked value): `register(_ run: Int64, token: String)`, `retire(_ run: Int64)`, `end(_ run: Int64)`, `standing(of run: Int64, token: String?) -> Bool` (constant-time compare; false for unknown, retired, ended, absent or wrong token).
- On `BrowserHost` (main actor): `registerConnectRun(_ run: Int64, token: String)`, `retireConnectRun(_ run: Int64)`, `endConnectRun(_ run: Int64)`, `sealConnectRun(_ run: Int64)`, `unsealConnectRun(_ run: Int64)`, `var onConnectRunEnded: ((Int64) -> Void)?` (the browser ended by itself, or the owner closed a retired one), `func connectRunHasBrowser(_ run: Int64) -> Bool`.
- The 900 s idle cancel of a connect sign-in reads the wheel's last-owner-input time through an injected clock.

- [ ] **Step 1:** Write failing tests:
  - `BrowserIdentityTests`: `testUnregisteredConnectRunIsRefused`, `testConnectHelloNeedsTheRunsToken` (absent, wrong, right), `testConnectRunSkipsTheFolderCheck`, `testRetiredConnectRunIsRefused`.
  - `BrowserHostTests`: `testEndedConnectRunGetsNoNewBrowser`, `testRunEndEndsTheConnectGrant` (the row's `ended_at` set, the instance closed), `testTwoConnectRunsAreIndependent`, `testQuitEndsEveryConnectRun`, `testNoSocketCommandRegistersAConnectRun` (every command of the wire's command list sent for an unregistered `connect:N` leaves the registry empty), `testCrashedConnectBrowserReportsTheEnd` (two crashes → `onConnectRunEnded`, registry ended).
  - `BrowserHostSweepTests.testSweepEndsAConnectRunsRow`; `testRestartEndsTheGrantsOfTheLastRun` gains a connect row.
  - `BrowserSigninTests`: `testConnectRefOnlyFromItsRun` (ref `connect:N` from instance N accepted; from another instance, or empty → `bad_args`), `testConnectSigninExpires` (test clock: cancelled 900 s after the last owner input, not after opening; input at +800 s moves it), `testSessionRefRulesUnchanged`.
  - `BrowserSealTests`: `testSealedBrowserAnswersNoCommand` (`open`, `read`, `act` → `owner_wheel`), `testResultOfARunningCommandIsDropped`, `testSealHoldsTheWheelThroughASignin` (Done, Cancel, Give back, the timer, a grant install), `testUnsealClosesThePageFirst` (order: page process ended, text "This page was closed after your step.", flag cleared, wheel returned; cookies kept), `testSealIsKeptForTheBrowserOfALiveRun` (sealed before it has a browser: the browser it gets starts sealed), `testUnsealClearsAKeptSeal`, `testSealOfARunThatIsNotLiveDoesNothing` (retired, ended, unknown), `testUnsealCancelsAnOpenSignin` (the sign-in ends as cancelled, no `browser_logins` row), `testSigninDoneWhileSealedIsSaved`.
  - `BrowserWheelTests`: `testTimerIsOffForARetiredConnectRun`, `testGiveBackClosesARetiredConnectRunsBrowser` (D15; the grant ends, `onConnectRunEnded` fires).
  - `BrowserWireGoldenTests`: the `connect:N` hello fixture with a token round-trips; a session hello encodes no `token`.
  - `ConnectEntryPointsTests.testBrowserHostRunsDuringOnboarding` (the host is started when the onboarding database is ready; `startAgentBrowser` still runs once per process).
- [ ] **Step 2:** `make test-swift FILTER='BrowserIdentityTests|BrowserHostTests|BrowserHostSweepTests|BrowserSigninTests|BrowserSealTests|BrowserWheelTests|BrowserWireGoldenTests|ConnectEntryPointsTests'` to a log file. Expected: the new tests FAIL to compile or fail.
- [ ] **Step 3:** Implement. Every `switch` on `BrowserKey` gets the `.connect` case explicitly (no `default`). `ensure` never makes a second browser for a connect run. `BrowserGrantStore` is key-kind independent already: do not fork it.
- [ ] **Step 4:** The same filter PASS, plus `BrowserBoundaryTests|BrowserInstanceLifecycleTests` (guards, unchanged); `make lint-swift`; commit `feat(desktop): connect runs in the agent browser host (#3904)`.

### Task 7: Desktop session — Start, seal wiring, fall back; the probe leaves

**Depends on:** Task 3, Task 5, Task 6. **Weight:** L.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Connect/ConnectAssistantSession.swift`, `ConnectRunController.swift`, `ConnectRunServer.swift` (expose the run's token to the session), `ConnectAssistantCenter.swift`, `WatchtowerDesktop/Sources/App/AppState+ConnectAssistant.swift` (`makeConnectSession`)
- Delete: `ConnectBrowserProbe.swift`, `Tests/Core/ConnectBrowserProbeTests.swift`
- Test: `Tests/Core/ConnectAssistantSessionTests.swift`, `ConnectRunControllerTests.swift`, `ConnectWireTests.swift`, `Tests/LocalOnlyPromptProofTests.swift`

**Interfaces — Consumes:** Task 6's `BrowserHost` members; the CLI contract of Task 3; `--connect-mode browser|words` and the env variable of Task 5; the `browser_give_up` wire case of Task 4.

**Interfaces — Produces** (WatchtowerCore, filled in by `makeConnectSession`):

```swift
public protocol ConnectBrowserRuns: AnyObject, Sendable {
    @MainActor func register(run: Int64, token: String)
    @MainActor func retire(run: Int64)
    @MainActor func end(run: Int64)
    @MainActor func seal(run: Int64)
    @MainActor func unseal(run: Int64)
    @MainActor func onEnded(run: Int64, _ handler: @escaping @MainActor () -> Void)
    /// Runs `watchtower browser connect-grant`; throws on a non-zero exit or after 120 s.
    func grant(run: Int64, token: String, service: String) async throws -> ConnectGrantOutcome
}
public struct ConnectGrantOutcome: Equatable, Sendable { public let chromeFailed: Bool }
```

- `ConnectAssistantSession.Phase` is `idle, starting, running` (`browserMissing` gone); new published state `browser: BrowserUse` with cases `none`, `live(run: Int64)`, `refused(run: Int64, site: String?)`; `notice: String?` for the one-line texts.
- `ConnectBrowserRuns` also has `func hosts(service: String) async throws -> ConnectStartInfo` (`struct ConnectStartInfo { let hosts: [String]; let chrome: Bool }`, from `browser connect-hosts`); the session publishes it as `startInfo` (below).
- `ConnectRunController` gains `onSecretCardChanged: ((Bool) -> Void)?`, called synchronously at the one place the pending card is set, and handles the tool `browser_give_up(host, reason)` by calling `onBrowserGiveUp: ((String) -> Void)?`, and the call `browser_unavailable` by calling `onBrowserUnavailable: (() -> Void)?`.
- Session state `startInfo: StartInfo` with cases `notNeeded`, `loading`, `ready(hosts: [String], chrome: Bool)`, `failed`. It applies only to a harness whose connect capability is `browser`. For a `words` harness and for a run with no assistant browser (Ollama is never offered; by hand) it is `notNeeded` from the start: `connect-hosts` is never run, **Start** is enabled at once and words mode is exactly as today. The `connect-hosts` call has a budget of 5 s on the session's injected clock (the Desktop ends the process, then `failed`), so `loading` always ends. **Start** is disabled while `loading` (the call is local and opens nothing; the panel shows the Start line's place empty, no spinner text). On `failed` **Start** is enabled and pressing it asks `connect-hosts` once more: an answer shows the line and waits for a second press (consent is never given without the line); a second failure starts the run in words with D8's line — `connect-hosts` and `connect-grant` are the same binary reading the same playbooks, so the grant could not be made either.

- [ ] **Step 1:** Write failing tests (a fake `ConnectBrowserRuns`, the existing fake turn runner):
  - Session: `testStartRegistersGrantsThenRunsTheFirstTurnInBrowserMode` (order: register, grant, turn with mode `browser` and the env variable; no probe); `testBrowserThatCannotStartFallsBackToWords` (grant throws, and the 120 s case → `end(run:)`, notice "Couldn't open the browser. I'll tell you each step instead.", first turn in `words`); `testChromeFailureShowsOneLine` (once per run); `testGiveUpSwitchesToWords` (retire, not end; notice names the site only when the grant covers the host; the next turn is `words`; a hidden follow-up turn is sent); `testRefusedBrowserStaysUntilTheOwnerClosesIt`; `testBrowserEndedMidRunSwitchesToWords` ("The browser stopped. I'll tell you each step instead."); `testDoneEndsTheBrowser`; `testHarnessSwitchEndsTheConnectGrant`; `testCancelAndCloseEndTheBrowser`; `testRetryIsANewRunWithANewNumberAndBrowser`; `testRetryDuringGrantEndsTheOldRun` (the old grant's late result is ignored); `testNoSwitchBackToTheBrowserInTheSameRun`; `testOllamaAndWordsHarnessNeverRegisterABrowser`.
  - Controller: `testSecretCardSealsTheBrowser`; `testEveryWayOutOfASecretCardUnseals` (cases: Send, Don't send, cancel, the step's time-out, `destinationChanged`, `publishChanged`, the run's end, the card turning into its confirm; and the Publish confirm that turns into a secret card seals); `testSecretCardWithoutABrowser`; `testGiveUpToolReachesTheSession`; `ConnectWireTests` reads the new fixture case.
  - Session: `testStartLineHostsComeFromTheCLI` (`connect-hosts` is asked when the panel opens; `startInfo` goes `loading` → `ready`); `testStartIsDisabledUntilTheHostsAnswer`; `testWordsHarnessNeverAsksForHosts` (`startInfo` is `notNeeded`, **Start** enabled at once, `hosts(service:)` never called, the first turn is `words`); `testHostsCallTimesOut` (test clock: `failed` at 5 s, the process ended, **Start** enabled); `testFailedHostsAreAskedAgainOnStart` (the second answer shows the line and no run starts until the next press); `testHostsFailingTwiceStartsInWords` (D8's line, no register, no grant); `testBrowserUnavailableFromTheServerFallsBackToWords` (`end(run:)`, D8's line, the next turn is `words`, once per run).
- [ ] **Step 2:** `make test-swift FILTER='ConnectAssistantSessionTests|ConnectRunControllerTests|ConnectWireTests|LocalOnlyPromptProofTests'` to a log. Expected: FAIL.
- [ ] **Step 3:** Implement; remove `guideInWords`'s extension branches, `checkBrowser`, `continueWithoutBrowser`, `browserChecked`, `recheckBeforeFirstTurn`, `recheckDuringRun`, `browserFound` and the probe. N is `Int64.random(in: 1..<(1 << 53))`. `makeConnectSession` builds the `ConnectBrowserRuns` adapter over `BrowserHost` and the CLI runner the app already uses for hidden verbs (env: `WATCHTOWER_CONNECT_BROWSER`, `WATCHTOWER_CONNECT_TOKEN`; never argv).
- [ ] **Step 4:** The filter PASS; `make lint-swift`; commit `feat(desktop): the connect session drives the Watchtower browser (#3904)`.

### Task 8: Panel, layout, strings, shots

**Depends on:** Task 7. **Weight:** M.

**Files:**
- Modify: `ConnectAssistantPanel` and `ConnectAssistantPresentation` (find with `grep -rln "ConnectAssistantPresentation" WatchtowerDesktop/Sources`), `ConnectAssistantHost` (in `OnboardingV2View.swift:24-26` and `ConnectionsTabView.swift:20-22`), `BrowserPanelView`, `BrowserPanelModel` (`statusLines`, `grantLine`), `BrowserPanelCenter`, the string catalog
- Test: `Tests/Core/ConnectAssistantPresentationTests.swift`, `Tests/Connect/ConnectEntryPointsTests.swift`, `Tests/DesignShots/DesignShotFixtures+ConnectAssistant.swift`

**Interfaces — Consumes:** `ConnectAssistantSession.browser`, `.notice`; Task 6's `connectRunHasBrowser`.

**Interfaces — Produces:** `BrowserPanelView(key:agentName:showsStop:)` (defaults keep today's call sites: "the agent", true); `ConnectAssistantHost` state `browserShown: Bool`.

- [ ] **Step 1:** Read `docs/design/desktop-style-guide.md` and the mockup's seven states. Write failing tests: presentation — the mode line, the Start line for one host, two hosts, a six-host list (the `company` run's size in the spec; the real list comes from `connect-hosts`, never a literal in Swift), and with no Chrome profile (ends after "browser."), "Waiting for you to sign in", the sealed status row with the harness name and a disabled Give back, no string of the removed guide (`Check again`, `Continue without the browser`, the extension page); entry points — `testBrowserTakesTheListsPlaceOnFirstOpen` (once per run), `testHiddenBrowserKeepsTheRun` (✕, then **Show the browser**), `testSecretCardShowsAHiddenBrowser`, `testOnboardingWindowGrowsWhileTheBrowserShows` (minimum width 1100 while shown, the former size after), `testConnectBrowserHasNoStop`, `testPanelModelIsDroppedWhenTheRunEnds`, `testPanelNamesTheHarness` ("Claude", "Codex", never "the agent").
- [ ] **Step 2:** `make test-swift FILTER='ConnectAssistantPresentationTests|ConnectEntryPointsTests'` to a log. Expected: FAIL.
- [ ] **Step 3:** Implement from the design kit; remove the `connect-assistant-browser-missing` and `-browser-lost` fixtures; add `connect-assistant-start` (state 1, with the Start line), `connect-assistant-browser`, `-browser-onboarding`, `-browser-signin`, `-browser-secret`, `-browser-refused` (states 2–6). The words-mode and by-hand fixtures stay as they are (state 7).
- [ ] **Step 4:** The filter PASS; `make lint-swift`; `make desktop-shots DESKTOP_SHOTS=<scratch dir>`. Open `docs/design/mockups/connect-own-browser/panel.html` and compare each of the six new shots with its state (1–6), and the words-mode shot with its copy from the umbrella's base (state 7: no pixel of it may change). Hand the shot files and a list of differences to the controller. The controller attaches the six shots to the umbrella PR, as the style guide requires, and publishes them for the owner with a link in the PR ask.
- [ ] **Step 5:** Commit `feat(desktop): the connect panel shows the Watchtower browser (#3904)`.

### Task 9: Docs and inventory

**Depends on:** Tasks 5, 8, 10. **Weight:** S.

**Files:** `docs/features/agent-connect.md`, `docs/features/agent-browser.md`, `docs/features/README.md`; `docs/inventory/agent-browser.md` (BROWSER-01, 03, 04, 05, 06 text and guard lists, changelog), `docs/inventory/agent-actions.md` (AGENT-01 connect paragraph, changelog), `docs/inventory/dev-surface.md` (DEV-01 note, changelog); `docs/guide/features/connect-with-an-agent.md`, `docs/guide/reference/cli.md`; the intro lines of `docs/guide/connect/*.md` that name the extension.

- [ ] **Step 1:** Rewrite each to the spec's Contracts section, word for word where the spec gives the text. Add the plan's three "Additions to the spec" (`browser connect-hosts` in the feature note, the CLI reference's hidden-verb policy as the other hidden verbs follow it, and DEV-01's list; `browser_unavailable`; the sign-in rule), and under the feature note's limits: the Codex browser was checked with a `dev` key only, and the steps left in words by Task 10. Changelog lines cite the spec and ask #3359 (AGENT-01, DEV-01) and asks #3347, #3348 (BROWSER-04, BROWSER-05). List every new guard test under its contract. Follow `docs/guide/WRITING.md`.
- [ ] **Step 2:** `go test ./docs/guide` (the 8 KB cap) and `go test ./internal/connectplay` (the playbooks parse). Expected: PASS.
- [ ] **Step 3:** `grep -rn "Claude in Chrome\|claude-in-chrome\|Check again" docs/features docs/guide docs/inventory` — only history and changelog lines remain. Commit `docs(connect): the assistant uses the Watchtower browser (#3904)`.

### Task 10: The playbooks' `domains`

**Depends on:** none; merged first (see "Merge order"). **Weight:** M.

**Files:** `docs/guide/connect/*.md` (14 playbooks, the `domains` line of each fenced `connect` block), `internal/connectplay/playbook_test.go`

- [ ] **Step 1:** Write `TestConnectPlaybooks_NoWholeVendorDomain`: every `domains` entry has at least three labels, or is in the allow list `linear.app`, `modelcontextprotocol.io`; no entry is `google.com`, `microsoft.com`, `apple.com`, `atlassian.com`, `slack.com`. Run `go test ./internal/connectplay -run NoWholeVendorDomain`. Expected: PASS today: it is a pin that keeps this and later edits inside D9, not the proof of the edits. Also write `TestConnectPlaybooks_EveryStepHostIsGranted`: every `https://` host a playbook's steps name is covered by its `domains` (a subdomain of an entry counts), or is on a per-playbook list `signInHosts` in the test with a comment. Expected: FAIL for each playbook whose steps name an uncovered host; that list is the work of Step 2.
- [ ] **Step 2:** For each playbook, read its steps and list every host a step names or its console moves to while signed in (a workspace subdomain, a second console host). Add named hosts only. **Sign-in hosts are not granted** (`accounts.google.com`, `login.microsoftonline.com`, `id.atlassian.com` and the like): a granted host is one the assistant reads and types in, and the spec promises it never sees the owner's sign-in (§3 Sign-in, "The assistant does not see what you type"); the spec names a sign-in host as an example of what is blocked, and the answer to that block is `browser_login` (the rule Task 5 puts in the prompt), under the owner's wheel, where any public page loads. Put a table "playbook → hosts before → hosts after → why" in the task report. A host you cannot confirm from the vendor's own documentation is left out and listed as open; an open host is never granted by an agent's call: the assistant reads a granted host under the owner's Chrome cookies, so the controller files one ask to the owner with the list (host, playbook, the step that needs it) before Task 5 branches. Hosts the owner allows are added; the rest, and all of them while the ask is open, stay out and their steps go in words; Task 9 lists what stayed in words under the feature note's limits.
- [ ] **Step 2a:** If the `company` playbooks end with more than six hosts, stop and report: the line under **Start** was agreed with six (D10), and the controller asks the owner.
- [ ] **Step 3:** `go test ./internal/connectplay ./docs/guide` PASS (the words golden changes only by the host list; say so in the report). Commit `docs(connect): named hosts for each playbook (#3904)`.

---

## Gate (controller, once, before the umbrella PR)

`make test`, `make test-swift`, `make lint-all`, `go test ./cmd/... -timeout 20m`, `scripts/leak-check.sh`, and every other job of `.github/workflows/*.yml` by its own command. A job that cannot run locally is named in the PR.
