# GitHub Copilot CLI harness (`copilot`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `internal/harness/copilot` so a workbench session can run on the live `copilot` TUI and every app-wide LLM role can run on `copilot --acp`, with analytics, plan limits (if the CLI exposes them) and the Settings/onboarding pickers, without changing Claude/Codex behaviour.

**Architecture:** One module package `internal/harness/copilot` registered through `internal/harness/all` (after `opencode` and `agy`). Session side: native TUI + a user-level hook file `~/.copilot/hooks/watchtower.json` calling the generic `workbench hook --agent copilot <event>` + a Go reader of `session-state/<id>/events.jsonl`. LLM side: the shared `internal/harness/acpkit` (OpenCode K1–K4) with Copilot's argv, failure classifier, usage hook and the private `COPILOT_HOME` for background roles. Swift is data-driven since phase-0 Task 10; Copilot adds only fixtures, shots and test cases.

**Tech Stack:** Go 1.26 (cgo SQLCipher), acpkit over `github.com/coder/acp-go-sdk`, SwiftUI/GRDB (WatchtowerDesktop, WatchtowerKit).

**Spec:** `docs/superpowers/specs/2026-12-13-copilot-harness-design.md` (target #2855; implementation target #3035). Parent: `docs/superpowers/specs/2026-12-13-harness-modules-design.md` and its plan `docs/superpowers/plans/2026-12-13-harness-modules-phase0.md` ("phase-0 Task N"). Kit and pickers: `docs/superpowers/specs/2026-12-13-opencode-harness-design.md` (K1–K4, U1, S1).

## Global Constraints

- Claude/Codex UX does not get worse (spec D3): every existing claude/codex/ollama/opencode row, golden and inventory guard stays green with **no assertion relaxed**. A guard that must change meaning → stop, ask the owner (only `TestAIModels_JSONShape`'s literal count is pre-listed for owner review, spec "Guard tests touched").
- Copilot code lives only in `internal/harness/copilot`; nothing outside the module and the registry names it (spec D4; `TestHARNESS03_NamesStayInModules` at zero allowlist after phase-0 Task 11). Fixtures, goldens and test tables are the only other places the string `copilot` appears.
- Harness id `copilot`; wire agent `copilot`; not-found reason `copilot_not_found`; config key `agents.copilot.path`; model keys `ai.providers.copilot.models.light|strong`; private home `<workspace>/harness/copilot-home/`; plan-usage lockfile `.plan-usage-copilot.lock`; buckets `copilot:plan`, `copilot:session`, `copilot:weekly`.
- Hooks: every command line is `"<watchtower> workbench hook --agent copilot <event> || true"`, `timeoutSec: 10`, exit 0 always; deny/block only as stdout JSON (P3). No `WATCHTOWER_TERMINAL_SESSION_ID` in the env (the terminal-session env var Watchtower sets today; use its existing constant) → exit 0, no output (P2).
- Never read `COPILOT_GITHUB_TOKEN`/`GH_TOKEN`/`GITHUB_TOKEN` values, never strip them; presence only (P8). Never read Copilot's keychain item or call its HTTP API (P6).
- Copilot is not a fallback peer by default (P7); `ai.fallback.peers` default stays `[claude, codex]`.
- Public repo hygiene: captures reduced to schemas + synthetic samples; no prompt text, ids, repo names, account names, usage numbers, local paths. `TestCopilotGoldensRedacted` scans every file under `internal/harness/copilot/testdata/`.
- Inner loop per task: `go test ./internal/harness/copilot` + the touched host packages, `make lint-diff`; Swift only in C8 (`make test-swift FILTER=…`, `make lint-swift`). Never Swift in a Go-only task and vice versa.
- Expected reds on the track branch (no skip, no relaxation): `TestLLMTRANSPORT01_SessionHarnessComplete` until C7; `TestSkillKinds_EveryAgent` (`internal/tuning`) from C2, where Copilot first declares the session facet, until C4 adds its `skillKinds` row; Kit `AgentSessionCapabilitiesTests` until C8.
- Guard suites every Go task also runs: `go test ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./internal/harness/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry|HARNESS'`; Kit `make kit-test FILTER='AgentSessionCapabilities|WorkbenchMirrorFixture|GoHubInterop|PermissionAllowRule|ActionOutbox'` when wire values or `agent_capabilities.json` change.
- Tests that spawn processes (fake `copilot` binary, fake ACP agent) kill their process group and wait in `t.Cleanup`, including on the timeout path. No wall-clock waits: timeouts are injected (`probeTimeout` var) and driven by a hanging fake that the test cancels.
- No dev CLI on the live DB; C0 captures use a throw-away `COPILOT_HOME` copy wherever a capture would touch the owner's sessions.
- Full gate (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every `.github/workflows/*.yml` job) once before each merge into `feature/harness-modules`; merges are local `git merge`, no PR per task.

## Review Focus

1. **The owner runs Claude Code in a workbench folder while a Copilot session runs in the same folder** — Claude hooks from `.claude/settings.json` fire for both; the Claude session must behave exactly as today and the Copilot row must not get Claude state. Pinned by `TestClaudeHookTwoSessionsOneFolder` (C2): two rows (kinds `claude`, `copilot`), same folder, one Claude hook payload per env var → only the claude row changes.
2. **The owner's own `copilot` in a plain terminal after Watchtower installed the hook file** — nothing visible: no output, no delay beyond process start, no tool denied, even when the `watchtower` binary path in the file is stale (app moved/updated). Pinned by `TestCopilotHookStaleBinaryPathAllows` (C2): hook file rendered with a path that does not exist, run each event's command through `sh -c` with Copilot's stdin → exit 0, empty stdout.
3. **Copilot auto-updates between sessions and changes `events.jsonl`** — the feed shows what it can, never a blank or crashing workchat, and the version change is visible. Pinned by `TestCopilotFeedNewerVersionKeepsKnownItems` (C3): a fixture mixing known events with renamed fields and a new `version` → known items rendered, unknown counted, `UnsupportedFormat` entry once.
4. **Two Watchtower processes (Desktop + CLI `workbench repair`) install the hook file at the same time** — the file ends complete and valid JSON, never interleaved. Pinned by `TestCopilotHookFileConcurrentInstall` (C2): 8 goroutines call `InstallUser` against one temp home → file parses, equals the golden.
5. **A background role runs on Copilot while the owner is signed in only through `GH_TOKEN` (classic PAT)** — the failure says which variable to fix, never "sign in" alone, and never retries with the global `~/.copilot`. Pinned by `TestCopilotBackgroundClassicTokenNamesVar` (C7): fake ACP agent returns the captured classic-token refusal under the private home with `GH_TOKEN` present → `auth` failure, message names `GH_TOKEN`, exactly one spawn.

## Starting gate and lanes

**Prerequisites (checked by C1 Step 0, not worked around):** on `origin/feature/harness-modules`: phase-0 Tasks 5–11 merged (conformance suite `conformance.Run`, generic hooks `workbench hook --agent`, registry lists/policy, migrations incl. `agentlogdb` 00004 and plan-usage `provider` column, `agents --json` + `make gen-agents`, Swift data-driven, HARNESS-03 at zero) and OpenCode K1–K4 (`internal/harness/acpkit`) + U1 (onboarding grid, Settings path rule) + S1 (registry-driven agent list text). Missing → C1 is blocked, the controller (#424) is told; nothing is stubbed inside the Copilot module.

**Branches.** Track branch `wt/harness-copilot` off the umbrella. Each task on its own worktree/branch off `wt/harness-copilot`, merged back locally. The track merges into the umbrella **twice**: A+D together (C1–C4 + C7), then B (C5) and C (C6) each alone; C8 and C9 merge last (P1).

| Task | Title | Depends on | Lane |
|---|---|---|---|
| C0 | Live capture | none (sign-in-free items at once) | own, starts now |
| C1 | Module skeleton + Setup | prerequisites; C0 0.5 | A |
| C2 | Session adapter, launch, MCP file, hook file, P4 | C1; C0 0.2/0.3/0.4 | A |
| C3 | Feed reader | C1; C0 0.1 | A (may run beside C2) |
| C4 | Registry rows, Coach, tuning, guards | C2, C3 | A |
| C7 | LLM transport | C1; K1–K4; C0 0.6/0.8 | D (parallel to C2–C4) |
| C5 | Analytics importer | C3; merges after A+D | B (parallel after C3) |
| C6 | Plan limits | C0 0.7, C1; merges after A+D | C (parallel after C1) |
| C8 | Swift fixtures, shots, tests | C4, C7, OpenCode U1 | own |
| C9 | Docs, inventory, adding-a-harness lessons | all | own |

## Writers of the same data and who wins

Each task's tests pin its rows (spec "Writers of the same data").

| Data | Writers | Winner | Task / test |
|---|---|---|---|
| `terminal_sessions` row (kind `copilot`) | launcher (create), generic hook handler (state), Claude legacy hooks, feed `abort` (idle only) | hook handler only after create; Claude hooks no-op on a known non-claude row; events apply in arrival order; a feed `abort` sets `idle` only when the row is `working` or `approval` (`Caps.PullEndsApproval`: interrupts pulled, failures not — Esc in the permission dialog fires no hook, so without it the row stays `approval`) and its last state change is older than the abort's timestamp — hook vs pull, the newer `at` wins; the host watch and the app's probe both pull, through one guarded write (`recordCodexPull`: one UPDATE that admits a stored `working` or `approval`, `db.AgentOrder.OrFromApproval`, so a hook racing the watch's snapshot leaves no window; a host watch that gave up on an approval row re-arms on a change of state, agent_state_at or stored transcript path, or when the transcript differs from what the failed attempt stat'ed — the stamp is taken before the not-watched write, and its permission bits and inode change time count, so a chmod back after a permission give-up re-arms on every OS (perm bits where ctime is coarse or absent); not covered: a parent-folder permission flip, which leaves the file's ctime unchanged, holds until the state changes), so a second read of the same abort writes nothing. Codex keeps `approval` to `checkFailedApproval` | C2 `TestClaudeHookNoopOnForeignRow`, `TestClaudeHookTwoSessionsOneFolder`, `TestCopilotAbortClearsApproval` (incl. older abort loses), `TestSessionProbe_CopilotAbortEndsApproval`, sessionhost `TestCopilotWatch_ApprovalRowReadsTheAbort`; C3 `TestCopilotStatusIdleAfterAbort`, `TestCopilotAbortOlderThanHookLoses` |
| `~/.copilot/hooks/watchtower.json` | `InstallUser(e, cliPath)` from every Copilot launch (`sessionstart`, `workbench launch-args` for the Desktop) and `integrate user-setup`, with the CLI-store path (the running binary only when there is no store copy); a foreign tool or the owner writing the same name | deterministic content for one CLI path; equal bytes are not written; an absent file is published with a hard link (an existing one wins), ours is replaced by a rename; a file whose content is not Watchtower's (every command `… workbench hook --agent copilot <hook> \|\| true`) is never overwritten or removed — install and remove report a collision; a foreign write between the check and the rename is overwritten (one-rename window, accepted); other files untouched | C2 `TestCopilotHookFileConcurrentInstall`, `TestCopilotHookFileForeignFileUntouched`, `TestProj04_CopilotHookFileKeepsOtherHookFiles` |
| `<runtime>/copilot-mcp-<session>.json` | that session's launches; `workbench cleanup --apply` + the daemon's pass | written whole, last rename wins; remove only when no row names the session | C2 `TestCopilotMCPConfigOrphanCleanup` (live row's file kept) |
| private `COPILOT_HOME` | the one ACP call it was made for (every role, since 2026-12-24) | a fresh folder per call (0700), never seeded from `~/.copilot`; the call holds a flock on it and removes it at the end; another call removes only a folder nobody holds | C7 `TestCopilotEveryRoleGetsAFreshPrivateHome`, `TestCopilotSweepsAfterAKilledProcess` |
| `workbench.default_agent`, `ai.provider`, `agents.copilot.path` | onboarding, Settings, `config set` | config writer lock, last write wins; onboarding writes `ai.provider` last | C8 `OnboardingGoalsModelTests` copilot pick |
| plan-usage rows (provider `copilot`) | poller under `.plan-usage-copilot.lock` | one at a time; second process skips the round | C6 `TestCopilotPlanUsageLockSkips` |
| `agentlogdb` rows (agent `copilot`) | importer under the existing importer lock | idempotent by (session id, offset); rows+offset in one tx | C5 `TestCopilotImportIdempotent`, `TestCopilotImportConcurrent` |
| `llm_calls` | each ACP call | append-only | C7 (acpkit) |
| `~/.copilot/session-state/**` | Copilot only | Watchtower read-only | C3 `TestFeed01_CopilotReaderLeavesTranscriptUntouched` |

---

### Task C0: Live capture

**Depends on:** none. Items 0.4 (signed-out screen) and 0.5 (signed-out/offline probe) start at once; the rest after the owner's `copilot login` (one ask with the full instruction inline).

**Files:**
- Create: `internal/harness/copilot/testdata/capture-1.0.125/` (`events/*.jsonl`, `hooks/<event>.stdin.json`, `hooks/<event>.stdout.json`, `acp/*.json`, `statusline.json`, `ratelimit/*.txt`, `probe/*.txt`), `internal/harness/copilot/testdata/capture-1.0.125/CAPTURE.md`
- Create: `internal/harness/copilot/redaction_test.go` (package `copilot`, the only Go file this task adds; the module package itself starts in C1 — this test file compiles alone with a `doc.go`)
- Create: `internal/harness/copilot/doc.go` (package comment only)
- Scratch (not committed): capture scripts under the session scratchpad; a throw-away `COPILOT_HOME` copy.

- [ ] **Step 1: Sign-in-free captures.** With an empty temp `COPILOT_HOME`: 0.5 — run `copilot sessions list --remote --json` signed out and with network off (`networksetup` not touched: use `HTTPS_PROXY=http://127.0.0.1:9` for "offline"); record exit code, stderr class, time to answer. 0.4 — the signed-out TUI first screen text (shape only).
- [ ] **Step 2: File the sign-in ask** (`ask_owner kind=check` is forbidden by owner rule — use `kind=question` with one option "done"): full instruction inline — `copilot login` in Terminal, browser/device code, needs a Copilot seat + org "Copilot CLI" policy; nothing else touched.
- [ ] **Step 3: Signed-in captures 0.1–0.3, 0.6–0.8** in a scratch git folder (no real repo), synthetic prompts only. 0.2/0.3: a temp hook file logging stdin to scratch, in a trusted and an untrusted folder, plus a `.claude/settings.json` hook to see whether it fires and its env. 0.2 also: does `{"decision":"block","reason":…}` on `agentStop` stdout continue the turn; does `{"permissionDecision":"deny",…}` on `preToolUse` deny. 0.4: newline key, backspace exactness, prompt-ready marker, typing during a turn, permission-dialog answer keys. 0.6: a tiny ACP client run (`copilot --acp`) — `configOptions`, `usage_update`/`_meta`, `session/request_permission`, quota/signed-out errors, `interactive` effect, **and a second run with a fresh private `COPILOT_HOME`: signed in or not**. 0.7: `statusLine` stdin JSON, `--usage-output-file` shape. 0.8: rate-limit text from TUI, ACP, `-p` (only if hit naturally; otherwise record "not observed").
- [ ] **Step 4: Reduce to synthetic fixtures**: keep keys and types, replace every value with a neutral sample (`"session-0001"`, `"example"`, `0`), keep the version string.
- [ ] **Step 5: Write `TestCopilotGoldensRedacted`**: walks `testdata/`, fails on UUID-shaped values other than the fixed synthetic set, emails, `/Users/`, `ghp_`/`gho_`/`github_pat_` prefixes, any non-zero `nanoAiu`/credit numbers.
- [ ] **Step 6: `CAPTURE.md`**: version, date, one line per row 0.1–0.8 (found / not found), and which proposal it changes (P4 frequency, P6 branch, P9 branch, `askguard_stop` supported or gap, Watchman deny, phone `permission_answer`). A row that kills a promise or changes a decision → new spec round (ask `doc_type=spec`, previous ask of the spec) before the affected task starts.
- [ ] **Step 7:** `go test ./internal/harness/copilot -run Redacted` PASS; commit `test(copilot): capture 1.0.125 fixtures (#3035)`.

**Failure paths:** owner never answers the sign-in ask → C1 (0.5 done) still starts; C2/C3/C7 wait. A capture item that cannot be produced is recorded "not observed" and its consumer takes the declared-gap branch.

---

### Task C1: Module skeleton and Setup

**Depends on:** prerequisites gate; C0 Step 1 (0.5).

**Files:**
- Create: `internal/harness/copilot/module.go`, `setup.go`, `authstatus.go`, `presentation.go`, `module_test.go`, `authstatus_test.go`, `copilottest/fakebin.go` (fake `copilot` builder used by C1/C2/C6)
- Modify: `internal/harness/all/all.go` (+ `all_test.go` `displayOrder`), every `register_test.go` importing the codex module, `internal/transporttest/adapters_test.go`, `matrix_test.go`, `internal/llmusage/leaves_test.go` (`knownNonLLMExec` rows for `--version` and the auth probe)

**Interfaces:**
- Produces: `copilot.ID harness.ID = "copilot"`; `Module` implementing `harness.Harness` + `Setup` (`Binary(e harness.Env) (string, error)` from `agents.copilot.path` else `PATH`; `InstallRecipe()` brew `copilot-cli` + npm `@github/copilot`; `LoginArgv() []string{"login"}`; `AuthStatus(ctx, e) harness.AuthState`); `homeDir(e) string` = `$COPILOT_HOME` else `~/.copilot` (used by C2/C3/C5); `var probeTimeout = 10 * time.Second`.
- Caps: session facets only (`SessionAgent`, `Feed`, `WorkbenchSetup`, `Coach`) are declared in C2–C4; C1 registers with Setup only and `Caps.Unsupported` for every cell not yet built, each with reason `"not built yet: Task C<n>"` — removed by the task that builds it.

- [ ] **Step 0: Prerequisites check.** `git log origin/feature/harness-modules` shows phase-0 Tasks 5–11 and OpenCode K1–K4/U1/S1 merges; `internal/harness/acpkit`, `internal/harness/conformance`, `cmd/workbench_hook.go`, `internal/agentlogdb/migrations/00004_agent_open.sql` exist; `internal/harness/guard_baseline.txt` is gone. Any missing → stop, tell #424.
- [ ] **Step 1: Failing tests:** `TestCopilotAuthStatusProbe` table over the fake binary (exit 0 → SignedIn; any non-zero exit → AuthUnknown — C0 0.5 could not produce a signed-out answer, so no exit maps to SignedOut until a capture shows one; hang → AuthUnknown after the injected timeout, process group gone — assert with `syscall.Kill(-pgid, 0)` = ESRCH); stderr never appears in the returned state or logs. `TestCopilotBinaryOverride` (`agents.copilot.path` wins over PATH; missing file → not-found error). `TestAll_RegistersInDisplayOrder` with `copilot` after `agy`. `TestCopilotKindAccepted` (`db.RegisterKindValidator` from `harness/all` accepts `copilot`).
- [ ] **Step 2:** run → FAIL. **Step 3:** implement. **Step 4:** `go test ./internal/harness/copilot ./internal/harness/all ./internal/llmusage` + guard suites PASS (expected red, recorded in the commit message: `TestLLMTRANSPORT01_SessionHarnessComplete` only once C2/C4 declare the session agent — it stays green here because no session facet is declared yet).
- [ ] **Step 5:** commit `feat(copilot): module skeleton, setup and sign-in probe (#3035)`.

**Failure tests:** host closes mid-probe → ctx cancel kills the group (`TestCopilotAuthStatusProbeCancel`); offline → AuthUnknown, never SignedIn; restart → probe is stateless (nothing cached on disk).

---

### Task C2: Session adapter, launch, MCP file, hook file, P4

**Depends on:** C1; C0 0.2, 0.3, 0.4.

**Files:**
- Create: `internal/harness/copilot/session.go` (SessionAgent + Normalize), `launch.go`, `mcp_config.go`, `hooks_file.go`, `conformance.go`, tests `session_test.go`, `launch_test.go`, `mcp_config_test.go`, `hooks_file_test.go`, goldens `testdata/launch_argv.golden.json`, `testdata/hooks_file.golden.json`, `testdata/askguard_stop.golden.json`
- Modify: `internal/harness/facets.go` (`WorkbenchSetup` gains `InstallUser(e Env) error`, `RemoveUser(e Env) error`; claude/codex/ollama/opencode implement as no-op returning nil — no assertion change) + conformance cell `workbench_user_install` in `internal/harness/conformance/setup_cells.go`
- Modify: the shared legacy Claude hook entry (phase-0 Task 6's `LegacyHookCommands` dispatch in `cmd/workbench_hook.go`) — the P4 foreign-row check; `cmd/workbench_cleanup*.go` (orphan MCP files via the module's `CleanupFiles(runtimeDir string, liveIDs map[string]bool) []string` method on the `WorkbenchSetup` facet, generic name)
- Tests in host: `cmd/workbench_hook_foreign_test.go`

**Interfaces:**
- Consumes: `harness.LegacyHook`, `Hook*` constants, `workbench hook --agent <id> <event>`; `copilottest.FakeBin`.
- Produces: `LaunchRecipe(s harness.LaunchSpec) []string` → `copilot --session-id <uuid> --additional-mcp-config @<runtime>/copilot-mcp-<session>.json [--model <id>] [--allow-tool …|--deny-tool …|--allow-all]`; resume → `--resume <uuid>`; `writeMCPConfig(runtimeDir, sessionID string, cfg []byte) (path string, err error)` (temp+rename); `renderHookFile(binary string) []byte` (deterministic, events from CAPTURE.md 0.2); `copilotEventMap` Copilot event → generic `Hook*` (sessionStart→`session-state`+`brief`, userPromptSubmitted→`session-state`, preToolUse→`watchman-guard`,`ask-guard-pre-tool-use`, PermissionRequest→`permission-wait`, postToolUse/postToolUseFailure→`session-state`,`outside-touch`, agentStop→`session-state`,`ask-guard-stop`,`check`, subagentStart/Stop, Notification, sessionEnd, ErrorOccurred→`session-state`); `Caps.Unsupported["askguard_stop"]` set iff 0.2 found no block output.

- [ ] **Step 1: Failing tests (module):** `TestCopilotLaunchArgvGolden` (new/model/approval modes), `TestCopilotResumeArgv`, `TestCopilotLaunchNotFound` (reason `copilot_not_found`, no row created), `TestCopilotNormalizeGolden` (every 0.2 stdin fixture → `harness.Event`; Claude-named payload too), `TestCopilotMCPConfigAtomicWrite` (injected rename failure → error, temp removed, no old file clobbered), `TestCopilotMCPConfigRemovedOnDelete`, `TestCopilotMCPConfigOrphanCleanup` (live id kept, dead removed), `TestCopilotHookFileAtomicWrite`, `TestCopilotHookFileConcurrentInstall`, `TestCopilotRemoveHookFile`, `TestProj04_CopilotHookFileKeepsOtherHookFiles`, `TestCopilotHookCommandAlwaysExitsZero` (renders the file, runs each command with a missing binary → exit 0, empty stdout), `TestCopilotHookStaleBinaryPathAllows`, `TestCopilotAskGuardStopSignal` (golden of stdout JSON `{"decision":"block","reason":…}`; C0 0.2 proved it continues the turn and the next `agentStop` carries `stop_hook_active: true`, so the guard blocks only when it is false).
- [ ] **Step 2: Failing tests (host, P4):** in `cmd/workbench_hook_foreign_test.go`: `TestClaudeHookNoRowRunsAsToday`, `TestClaudeHookClaudeRowRunsAsToday`, `TestClaudeHookLookupFailsRunsAsToday` (DB opened with an injected lookup error and with a busy lock past budget), `TestClaudeHookNoopOnForeignRow` (copilot row → exit 0, no output, row unchanged byte for byte), `TestClaudeHookTwoSessionsOneFolder`. `TestCopilotHookNoopOutsideWatchtower` (no env var), `TestCopilotHookBusyAllows` (write lock held → exit 0 allow, lockmetrics event recorded), `TestCopilotSessionReattachBySessionID` (row survives a fake "app quit": new handler instance finds it by `agent_session_id`). WATCHMAN-01 copilot case through `preToolUse` deny JSON (C0 0.2 proved deny). Kit `PermissionAllowRuleTests`/`ActionOutboxTests`/`GoHubInteropTests` gain a `copilot_not_found` case (add only).
- [ ] **Step 3:** FAIL → implement. P4 check: read the row by the env var only, before any command acts; `kind != "" && kind != "claude" && harness.Lookup(kind) ok` → return 0 silently; any error → today's path.
- [ ] **Step 4:** `go test ./internal/harness/... ./cmd -run 'Hook|Workbench|Proj07|Proj11|Proj13|Watchman|Copilot'` + guard suites PASS. Unchanged and green, verified by name: `TestHookLegacyCommandAliases`, `TestProj07_*`, `TestProj13_*`, `TestHookCwdTable`, Claude hook goldens, `TestWATCHMAN05` (adds `internal/harness/copilot/hooks_file.go` only if its allow-list is still literal). `make kit-test FILTER='PermissionAllowRule|ActionOutbox|GoHubInterop'`.
- [ ] **Step 5:** commit `feat(copilot): session agent, launch, hook file and Claude-hook foreign-row no-op (#3035)`.

**Failure tests:** host closed mid-turn → `TestCopilotSessionReattachBySessionID`; mid-write failure → atomic MCP/hook file tests; restart → `TestCopilotResumeArgv`; binary gone → `TestCopilotHookCommandAlwaysExitsZero`. **Race winner:** hook handler is the only state writer; Claude hooks lose on a copilot row (Writers table).

**As built (review round 1), deviations from the plan above:**
- **Hook map.** Only events whose 1.0.125 payload is captured are in the file (`Normalize` reads the event from the payload's shape): sessionStart→`brief` (it records the start, as Codex's), userPromptSubmitted/PermissionRequest/Notification/postToolUse→`session-state`, preToolUse→`watchman-guard` only (Copilot's own ask tool is not captured, so no `ask-guard-pre-tool-use`), agentStop→`ask-guard-stop` only (the launch-hook Stop runs the turn end, the ask guard and the drift check in one, so no separate `session-state`/`check`). PermissionRequest records `approval` through `session-state`, not `permission-wait` (Copilot's dialog stays in the TUI). Notification: permission_prompt → approval, idle_prompt → waiting, any other type records nothing. Absent: postToolUseFailure, subagentStart/subagentStop, errorOccurred (not captured) and sessionEnd (captured, but session-state has no state for it; the session host's exit ends the row). No `outside-touch` yet.
- **P4 marker.** Not a DB read: copilot's launch script sets `WATCHTOWER_FOREIGN_HOOK_ROW="$WATCHTOWER_TERMINAL_SESSION_ID"`; a Claude legacy hook is a no-op only when that marker is non-empty and equals the terminal row env var. With no marker (the owner's own Claude, or `COPILOT_CLI` alone) Claude hooks run exactly as today. Tests: `TestHookUnderForeignAgent`, `TestClaudeHookNoRowRunsAsToday`.
- **Esc.** A postToolUse is an interrupt when `resultType` is `rejected`, or not `success` and its text says "aborted by user". The postToolUse after an Esc in the permission dialog is unverified by capture (CAPTURE.md follow-ups); the feed's `abort` (C3) is the captured signal.
- **Launch gate.** Copilot is registered but not launchable until C8: `agentkind.ParseLaunchable`/`LaunchableNames` refuse it in `config set workbench.default_agent`, `mcp --agent`, `sessionstart` (start, finish, reopen), the automations resolver and manifest, Watchman starts, the workbench `start_session` tool (a copilot parent starts its child with the default agent) and a phone start through the Go hub. A pending default agent is refused with its reason, never run or shown as Claude Code; the phone's workbench record names it as itself. `agents --json` carries the reason as `launch_pending`, and the Desktop offers no agent that has one. The registry, agents JSON, feed and hook handling know the kind.
- **Watch.** `RolloutWatch()` is true for `interrupt_signal: pull` too, so the copilot abort puller is polled; `TestProj11_WatchKindsArePulledKinds` and db `testWatchKinds` list `copilot` (a list extension for a new kind).
- **Cleanup wiring** (`cmd/workbench_cleanup*.go` calling `CleanupFiles`) moves to C8 with the other launch callers; C2 ships the module methods and their tests only.

---

### Task C3: Feed reader

**Depends on:** C1; C0 0.1. May run in a parallel lane beside C2 (disjoint files except `facets.go` — C3 rebases on C2 for that file).

**Files:**
- Create: `internal/harness/copilot/feed_events.go`, `feed_events_test.go`, `testdata/feed/*.jsonl` + `feed.golden.json`
- Modify: `internal/harness/facets.go` (`Feed` gains `ReadEntries(path string, cursor int64) (entries []FeedEntry, next int64, err error)`; codex/claude implement with today's readers, no assertion change) + conformance `feed_cells.go` cell `feed_read_entries`

**Interfaces:**
- Produces: `parseEvents(r io.Reader, cursor int64) ([]FeedEntry, int64, ParseStats)` — reused by C5 (`ParseStats{Unknown int; Version string}`); `TranscriptDir(e)` = `homeDir(e)/session-state`.

- [ ] **Step 1: Failing tests:** `TestCopilotStatusIdleAfterAbort` (a cancelled turn fires no hook — C0 0.4; the reader's `abort` entry moves a `working` row to `idle` through the generic hook handler's state path, not a direct row write), `TestCopilotAbortOlderThanHookLoses` (a hook state change newer than the abort keeps its state), `TestCopilotFeedGolden` (C0 0.1 fixtures → same item kinds Codex's rollout reader produces), `TestCopilotFeedPartialLine` (stops at last newline; next call from the returned cursor yields the rest once), `TestCopilotFeedUnknownEventSkipped`, `TestCopilotFeedNewerVersionKeepsKnownItems`, `TestCopilotFeedMissingFile` (empty, reason, no error panic), `TestCopilotFeedResumeOffset` (restart = new reader from stored cursor, no duplicates), `TestFeed01_CopilotReaderLeavesTranscriptUntouched` (mtime + bytes unchanged).
- [ ] **Step 2–4:** FAIL → implement → `go test ./internal/harness/... ./internal/sessionfeed` PASS.
- [ ] **Step 5:** commit `feat(copilot): events.jsonl feed reader (#3035)`.

---

### Task C4: Registry rows, Coach, tuning, guard edits

**Depends on:** C2, C3.

**Files:**
- Modify: `internal/sessionagent/agent_capabilities.json` + Kit copy via `make gen-agents`; `WatchtowerKit/…/phone_caps.json` row (`input:true, input_while_working:false, permission_answer:<0.2+0.4>, interrupt:false`); `internal/hub/slices/sources/terminal_session_test.go` ids; `internal/transporttest` session row + `-update`; Kit `WorkbenchMirrorFixtureTests` wire list (+`copilot`, `copilot_not_found`); `internal/harness/copilot/coach.go`; `internal/harness/facets.go` (`Coach` gains `SkillFolders() []string`, claude/codex today's values) + conformance cell; `internal/tuning` skill-kind table if literal; `cmd/config_test.go`/`cmd/mcp_test.go` texts only if not registry-driven after S1; Desktop/Kit `AgentRegistryUnknownTests` fixtures gain `copilot`.

**Interfaces:**
- Produces: `InstructionFiles()` = `.github/copilot-instructions.md`, `AGENTS.md`; `SkillFolders()` = `.github/skills`, `~/.copilot/skills`; caps row `analytics:false` (flipped in C5), `elicitation:false`, `midturn_input`/`permission_wait` from C0.

- [ ] **Step 1: Failing tests:** `TestSkillKinds_EveryAgent`, `TestSessionAgent_CapsFixtureMatchesAdapters`/`_AdaptersMatchAgentKindRegistry`/`_PhoneCapsMatchKitFixture`, `TestSessionPublishesItsPhoneCaps`, `TestCOACH01_NothingAppliedWithoutAccept` copilot case, `TestHARNESS02_UnknownIDNeverFallsBack` with a `copilot` row read by a build without the module (nomodule), `testOpenWireValuesAreFrozen` additions.
- AGENT-07's `agentEnvMarkers` needs a copilot marker (`COPILOT_CLI`, the env Copilot sets in the commands it runs), added with its guard case.
- [ ] **Step 2–4:** FAIL → rows/regen → PASS. `TestLLMTRANSPORT01_SessionHarnessComplete` is **expected red** on the track branch until C7 (P1) — recorded in the commit message; no skip, no relaxation.
- [ ] **Step 5:** commit `feat(copilot): registry rows, coach and skills (#3035)`.

**As built:**
- The caps rows, the Kit `phone_caps.json` row, `TestSessionPublishesItsPhoneCaps`, `agents_v1.golden.json` and the `terminal_session_test.go` ids came with C2.
- **`phone_input`** was left false in C2 against the spec's phone table and this task's file list; C9's follow-up turned it on. Two rules of `sessionline` came with it, both by `midturn_input`, so Claude and Codex are unchanged. The run mark alone does not make a row idle for an agent without mid-turn input: Copilot's mark comes with the first prompt, and a held line would go into the starting turn. The Return of a phone line, or of a message from another session, is withheld when a turn began after the paste (`MayReturn`); the text stays typed. A phone line to a real Copilot session was not tried live.
- **Input while a turn runs** was captured once after C9 (2026-12-25, Copilot 1.0.129, row 0.4 of `CAPTURE.md`): the line steers the turn and is taken once. So ask answers and review lines keep PROJ-12's delivery with no code change. `midturn_input` stays false and the two rules stay: it is one run, and the moment between `sessionStart` and the first `userPromptSubmitted` was not observed.
- `harness.Coach.SkillFolders(getenv)`: getenv is the environment the agent's home is read from (nil reads none; `harness.AbsEnv` keeps an absolute value only). The coach passes `Env.Getenv` / `Applier.Getenv` (the CLI and the tuning `Deps.CoachEnv` set `os.Getenv`; tests inject their own), so no facet reads the process environment by itself. A relative entry is in the workbench folder (the first relative one is what `skill_repo` edits), a `~/` entry is under the home, an absolute entry is used as is. Claude gives `.claude/skills`, `~/.claude/skills`. Codex gives `.agents/skills`, `~/.agents/skills` and the Codex home's `skills`. Copilot gives `.github/skills` and `$COPILOT_HOME/skills` when that is absolute, else `~/.copilot/skills`. The conformance cells `coach/instruction-files`, `coach/skill-folders` and `coach/destinations` check every Coach module.
- Copilot's coach destinations use generic names, `<class>:copilot` (`harness.CoachDestinationName`): `skill_user`, `skill_repo` and `instructions_repo`. The DB codec already stores them, so there is no migration. Swift's `destinationName` fallback shows them, so there is no Swift change. `TestCoachDestinationsFixture` skips the generic pairs and still pins the legacy ones.
- `internal/coach/module_dest.go` serves every module destination from the module's facet. Chat, Accept, Rollback, the budget, the repo PR and the judge dispatch on the destination class, so the claude and codex names keep their old paths.
  - The coach never creates `.github`. A missing folder is refused with "… not found: its folder does not exist in the workbench folder" (`IsMissing` is true). An Accept after the folder went away fails, and the proposal stays open.
  - On the pull-request route the same holds against the fetched base: a module destination sends `ParentMustExist`, `workbenchgit.Publish` refuses with `ErrParentMissing` when the file's folder is not a tree in the base commit (nothing pushed, no pull request), and the Accept fails with "<rel> not found: its folder does not exist on the default branch" (`IsMissing`), the proposal open. Both base lookups run with `--literal-pathspecs`, so a folder named like pathspec magic (":!x") is itself. Claude and Codex files never set it.
  - A module home skill folder that cannot be looked in (no permission, an I/O error) refuses the read and the Accept (`errSkillFolderUnreadable`, a sentence with no path, FILES-01), never "not found".
  - The weekly pass never proposes to a module destination from scratch, but the judge files a weekly cut of an accepted `skill_user:<module>` edit with a `no_effect` verdict, like a built-in user skill; only the owner's Accept writes it.
  - A skill proposal is not bound to the resolved folder: Accept and Rollback re-resolve `$COPILOT_HOME`, as the Codex `skill_user` path re-resolves `$CODEX_HOME`, and only the text check guards a home that moved.
  - Writers of a skill or instruction file are the owner (or the agent) and the coach Accept or Rollback. Accept compares the file with the proposal's base text and writes only on a match, otherwise the proposal is superseded. Rollback refuses a file that changed since the Accept. The last writer wins, and the coach never overwrites a text it did not see.
  - A user skill found in two of the agent's folders is refused ("the agent sees this skill in two folders — remove one copy first").
- `internal/tuning`: `skillKinds()` is built from `coach.ModuleSkillKinds()`. `list_skills`, `get_skill` and `get_agent_instructions` cover the copilot home skills, the workbench skills and `.github/copilot-instructions.md`. The tool texts changed, and `coach_tool_surface.golden.json` was regenerated; the change only adds text.
- AGENT-07: `COPILOT_CLI` is in `agentEnvMarkers`, and its guard asserts it. This also covers the session, folder, browser and overview checks that share the list. The inventory text is left to C9.
- HARNESS-02 nomodule: `TestNoModule_CopilotIsNotRegistered` checks that Lookup and Resolve (also through a default agent of copilot) give `ErrUnknown`. `TestNoModule_StoredCopilotCoachRowIsRefused` reads a stored `skill_user`/copilot row without the module: it lists as `skill_user:copilot`, no destination has that name, and ReadText and Accept refuse it with nothing written.
- Left to C7: the `internal/transporttest` session row. `TestLLMTRANSPORT01_SessionHarnessComplete` stays red until then.
- Left to C8 (Swift):
  - The Kit `testOpenWireValuesAreFrozen` / `TerminalSessionState.Agent.knownValues` additions (`copilot`, `copilot_not_found`).
  - The `AgentRegistryUnknownTests` fixtures. No test with this name exists today; C8 picks the registry tests that do.
  - Desktop labels for the `<class>:copilot` destination names.
  - Swift `CoachProposal.repoRelativePath` / `CoachCenter.verdictLine` do not know the copilot repository destinations: after a Desktop restart or a CLI Accept the card shows an Accept-time deadline instead of "waiting for commit".
  - `internal/coach/testdata/repo_rel_paths.json` has no copilot rows; C8 adds them together with the Swift half, which would turn red alone.

---

### Task C7: LLM transport (merges with C1–C4 as A+D)

**Depends on:** C1; OpenCode K1–K4 (`acpkit`); C0 0.6, 0.8. Parallel lane to C2–C4.

**Files:**
- Create: `internal/harness/copilot/llm.go`, `failure.go`, `usage.go`, `isolation.go`, tests + `testdata/acp/*`, `testdata/failures/*`
- Modify (hand-written per spec D): `internal/providers` registry row (Kind `cli`, Subscription fields ×4, ReportName/ReportOption), caps row (17 keys), transport constructor, `cmd/transport_wiring.go`, diagnostics report name + `.github/ISSUE_TEMPLATE/bug_report.yml`, transporttest rows + goldens, `config.KnownAIProvider` if literal, `internal/policy/testdata/policy_cases.json`, `docs/mdm/keys.json` (`-update`), `cmd/ai_background_test.go` consent case, `daemon` `modelLeafImports` if literal, `cmd/ai_models_test.go` (count from registry — **owner review listed in spec**), `ai_models_capabilities.json` (`-update`).

**Interfaces:**
- Consumes: acpkit's client constructor and `Module` hooks (argv, auth choice, usage hook, failure classifier, env) as K1–K4 define them — the implementer reads `internal/harness/acpkit` and uses its names; nothing new added to acpkit except, if missing, an `Env func(role) []string` hook (added generically, with an OpenCode no-op).
- Produces: argv `copilot --acp --disable-builtin-mcps --no-auto-update [--model <id>]` plus the tool flags of spec D, `--model` only when it is not "auto" (C0 0.6: `configOptions` has `mode` and `allow_all` only, no model option, so the model is a launch flag); `ClassifyFailure(err) providers.Failure` (auth, quota/rate limit with reset text, overload, unknown model, `isolation_unavailable`, crash → `transport_crashed`); `newCallHome(e, env)` makes a fresh `COPILOT_HOME=<workspace>/harness/copilot-home/<random>/` (0700) for each call of every role and removes it after the call; `childEnv(ctx, base) []string` is the environment around it; `tokenVarHint(env []string) string` (names the first present of `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`; value never read).
- P9 branch from CAPTURE.md: **keeps sign-in (C0 0.6 proved it on 1.0.125)** → background uses the private home; `TestCopilotIsolatedHomeRequired` stays as the failure path for a later CLI that loses it. **Loses it** → background roles refuse with `isolation_unavailable`, consent copy "not available for background tasks", and C7 does not merge until the owner approves the new spec round.

- [ ] **Step 1: Failing tests:** `TestCopilotClassifyFailure` (auth golden), `TestCopilotClassifyRateLimit` (every 0.8 message), `TestCopilotSignedOutNamesTokenVar`, `TestCopilotBackgroundClassicTokenNamesVar`, `TestCopilotIsolatedHomeRequired` (private home rejected → typed failure, exactly one spawn, never `~/.copilot`), `TestCopilotBackgroundUsesPrivateHome` (env of the spawned fake carries the private path; owner's home untouched), `TestCopilotEveryRoleGetsAFreshPrivateHome` (since 2026-12-24 the chat has a private home too), acpkit scenarios with the copilot row: `crash` (child dies mid-turn → `transport_crashed`, next call new `session/new`), `hang` + ctx cancel (host closes → process group gone), `usage` (the prompt result's `usage{inputTokens, outputTokens, thoughtTokens, cachedReadTokens, cachedWriteTokens}` → `llm_calls` tokens; ACP carries no credits — C0 0.6 — so cost stays empty); `TestLLMTRANSPORT01_LLMHarnessComplete`, `_SessionHarnessComplete` (now green), `_CapsTableMatchesRegistry`, `_ConstructorsCoverRegistry`, `_WiringCoversRegistry`, `TestRegistry_SubscriptionRowsComplete`, `TestCapabilities_*` want-map rows, `TestDiagnostics_ProviderNamesPinned`, `TestDiagnostics_FormOptions`, `TestPolicy02_SharedFixture`, `TestPolicyKeys_JSONEqualsDocsFile`, `TestAIBackground_ConsentTextSharedGolden`, `TestFallbackDefaultPairOnly` (copilot registered → never picked by default).
- [ ] **Step 2–4:** FAIL → implement → `go test ./internal/harness/... ./internal/providers/... ./internal/transporttest/... ./internal/policy ./internal/diagnostics ./internal/llmusage ./internal/daemon ./cmd -run 'LLMTRANSPORT01|Wiring|Diagnostics|AIModels|AIBackground|PolicyKeys|ConfigSet'` PASS.
- [ ] **Step 5:** commit `feat(copilot): LLM transport over acpkit (#3035)`.
- [ ] **Step 6 (A+D merge):** controller merges C2, C3, C4, C7 into `wt/harness-copilot`, runs the full gate, merges into the umbrella, Swift `ProviderCatalogRegistryTests`/`AIProviderTests`/`LLMTransportGuardTests` additions run here (`make test-swift FILTER=…`) since the Swift catalog now sees the row.

---

### Task C5: Analytics importer

**Depends on:** C3; merges after A+D.

**Files:** Create `internal/harness/copilot/analytics.go`, `analytics_test.go`; modify `internal/harness/facets.go` (`Analytics` gains `Import(ctx context.Context, db *agentlogdb.DB, s SessionRef, offset int64) (next int64, err error)` — the exact parameter types follow the host's existing Codex importer seam; claude/codex keep today's path), conformance cell `analytics_import`; caps row `analytics:true` (+ `make gen-agents`).

- [ ] **Step 1: Failing tests:** `TestCopilotImportGolden` (C3 parser, agent `copilot`), `TestCopilotImportIdempotent` (injected failure after rows, before commit → no rows, offset unchanged; re-run imports each line once), `TestCopilotImportConcurrent` (two importers under the lock → no duplicates), `TestCopilotImportSkipsForeignSessions` (session-state dir with an id not in `terminal_sessions` → untouched), tokens absent → rows without tokens + report text "tokens not reported by Copilot"; `TestLLMTRANSPORT01_SessionHarnessComplete` session-analytics scenario.
- [ ] **Step 2–4:** FAIL → implement → `go test ./internal/harness/... ./internal/agentlog/... ./internal/agentreport ./internal/transporttest/...` PASS.
- [ ] **Step 5:** commit; controller runs the full gate and merges B alone.

**As built:**
- `facets.go` is not changed: `harness` cannot import `agentlog`/`agentlogdb` (cycle). The seam is `agentlog.SessionLogs` (`SessionLogFile`, `ParseSessionLog`, `SessionLogParserVersion`), found with `harness.As` the way `CodexRollouts` is, and used only for a module whose `Caps().Session.Analytics` is true. The importer is `agentlog.Scan`'s existing `scanCodexFile` loop (`scanSessionLog`): slices of `batchRows` stored by `ApplyAgentLogBatch`, rows and offset in one tx under the offset compare-and-set. That CAS is "the existing importer lock"; there is no file lock. Claude and Codex keep their paths.
- Sessions come from the workbench's `terminal_sessions` rows of the module's kind (`db.WorkbenchAgentSessions`), never from listing `~/.copilot/session-state`; a row without a log counts in `Result.SessionLogsMissing`. Keys: turns and API calls `<kind>:copilot:<sid>@<offset>`, tools `tool:copilot:<sid>:<callId>` (so a result pairs with its call). Parser version 3. Costs stay 0 and estimated (`CostFor` has no Copilot price table), so `RepriceAgentLogEvents` leaves them.
- The conformance cell is `analytics/import` (suite naming), on `testdata/conformance/analytics/events.jsonl`; it also checks that a cut last line is not consumed. Its golden (`rows.golden.json`) carries no offsets or price versions, and the fixture's usage figures are 0 or 1 (`TestCopilotGoldensRedacted`); `TestCopilotAnalyticsTokenColumns` pins each usage figure's column with distinct values.
- `agentreport.SessionRow.TokensNote` = "tokens not reported by <DisplayName>" when a session has API calls and all their tokens are zero.
- Failure modes: host closed mid-scan → the last committed slice stays, the next scan resumes at its offset; failure mid-slice → tx rolls back, offset unchanged (`TestCopilotImportIdempotent`); half-written last line → not consumed (same test, conformance cell); concurrent scans → CAS, loser stops (`TestCopilotImportConcurrent`); unreadable log → the file fails naming the session, not the path, retried next scan (`TestCopilotImportUnreadableLog`); foreign session folders never read (`TestCopilotImportSkipsForeignSessions`).
- Review round 1:
  - A denial survives: the completion result carries `AgentToolResult.KeepDenied`, so a stored `denied` outcome is not overwritten, whether the pair is split across slices or scans (`TestCopilotImportDenialAcrossSlices`). Claude and Codex never set it.
  - `scanSessionLog` seeks the file per slice (shared `readSlices` loop with the Claude and Codex paths); a slice past offset 0 gets the stored `home_cwd` as `ParseOptions.SessionCWD`, so a relative tool path resolves against the session cwd, then AGENTLOG-01's folder boundary applies (`TestCopilotImportRelativePathsUseSessionCWD`, `TestSessionLogs_SlicesSeekAndSeedCWD`). The conformance cell also checks that MaxRows 1 slices equal one read.
  - Strict log lookup (AGENTLOG-04's rule): the stored path is used only when it lies under `~/.copilot/session-state` (raw or resolved) as `<sid>/events.jsonl` with no symlink on the way (`TestCopilotSessionLogStrictLocate`). A lookup error fails the session as `locating copilot session <sid>`, apart from a missing log (`TestCopilotImportLookupErrorFailsSession`). The feed keeps its looser `LocateEvents`: it reads the live tail of a session the owner is watching and stores nothing.
  - `session.usage_checkpoint`'s `totalNanoAiu` is stored as the latest cumulative figure in native units, `agent_log_sessions.reported_nano_aiu` (agentlog migration 00005), never summed or priced (`TestCopilotImportNanoAIU`).
  - The text `agents report` prints the tokens note once per distinct note.
  - The final tool's duration adds no session time; Codex has the same gap (`TestCopilotImportFinalToolAddsNoSessionTime`).
- Review round 2:
  - One canonical path: the lookup returns `<resolved session-state>/<sid>/events.jsonl` only, checked with no symlink below the root; the terminal row's stored path is never followed (under the rule it could only be that file, in the raw or resolved spelling), so a stored path of another depth or folder is not read and a home behind a symlink is keyed once (`TestCopilotSessionLogStrictLocate`, `TestCopilotImportOneCanonicalPath`).
  - The cwd goes from slice to slice in memory (`ParseResult.SessionCWD`, as Codex's `CodexCWD`); only a resumed scan's first slice reads the stored `home_cwd`, and a failed read fails the session as "reading the ledger of" with the offset unchanged (`TestSessionLogs_CWDCarriedInMemory`, `TestSessionLogs_StoredCWDReadFails`).
  - Only the log's first `session.start` sets the cwd and branch, in the read as in the stored row (`TestCopilotImportFirstStartCWDWins`).
  - The `analytics/import` slicing check carries the cwd between slices; the fixture's session starts in `/conformance/internal` and has a relative `view` path, so a cwd lost after slice 1 fails the cell.
  - `COPILOT_HOME`: no Go-side environment passthrough lists `CODEX_HOME` for every agent (each use is Codex's own child environment), so nothing changes in Go; the Desktop half goes to C8.
- Review round 3: the first `session.start` that names a cwd sets cwd and branch, judged by a known cwd (this read's or the seeded one), not by the read offset, so a slice boundary just before the start changes nothing (`TestCopilotParseSliceBeforeFirstStart`).
- Known limits: whether Copilot's `inputTokens` include the cached part is unknown; a Copilot build that writes no `usage_record` has no API calls and so no tokens note. If a log's first committed slice holds no `session.start` (Copilot writes it as line 1, so this needs a malformed log), the stored `home_cwd` stays empty — the shared upsert never fills it on conflict — and a later resumed scan resolves relative paths against the workbench folder.
- Left over: the `--agent` error text in `cmd/agents.go` and `agentreport.ErrUnknownAgent` still says "claude or codex" (C9); AGENTLOG inventory text (C9, owner approval); `TestLLMTRANSPORT01_SessionHarnessComplete` stays red for copilot until C7.

---

### Task C6: Plan limits

**Depends on:** C0 0.7, C1; merges after A+D.

**C0 result: Branch B.** 0.7 found no account-wide read-out (statusLine and `--usage-output-file` carry session totals only, `/usage` is TUI-only, ACP has no quota field). Branch A stays below for a later CLI version only.

**Branch A — CLI read-out exists:** create `internal/harness/copilot/plan_usage.go` (+ tests): pinned argv in a neutral temp folder, parse to `[]harness.UsageBucket{copilot:plan|session|weekly}`, child output never stored; poller schedule shared (10 s, 5 min, backoff 5→10→20→30), lockfile `.plan-usage-copilot.lock`; daemon spawn sets origin. Tests: `TestCopilotPlanUsageParse`, `TestCopilotPlanUsageNoChildOutputStored`, `TestCopilotPlanUsageBackoff` (fake clock), `TestCopilotPlanUsageLockSkips`, `TestCopilotPlanUsage_NoTokenRead` (static scan of the module: no keychain call, no `*_TOKEN` value read, no `net/http` to GitHub), `TestBGAI01_EveryDaemonSpawnSetsOrigin`, `knownNonLLMExec` row; Swift `PlanUsageNoticePolicyTests` `copilot:weekly` case (run in C8's Swift pass).
**Branch B — none:** no `PlanUsage` facet, `Caps.Quota=false`; `TestCopilotQuotaCapsOff`; conformance plan-usage cell declared unsupported with reason; `CAPTURE.md` records it.

**As built (Branch B):** no production code changes; the module already had no `PlanUsage` facet and `Caps.Quota` false. The suite runs the `planusage/buckets` cell only for a module with the `PlanUsage` facet, and a `Caps.Unsupported` entry that names a cell the suite does not run for the module fails it ("names no cell of the suite"). So the gap shows as no planusage line in copilot's `cells.golden`, with nothing declared in `Caps.Unsupported`, and `TestCopilotQuotaCapsOff` pins it: no `PlanUsage` and no `ReplayPlanUsage`, `Caps.Quota`/`Caps.LLM.Quota` false, no `planusage/buckets` declaration, a zero `Presentation().PlanUsage` row, and no copilot source in `planusage.HasSource`/`Sources`. `usage plans --provider` reads the fixed claude/codex source list in `internal/planusage/sources.go`; the daemon's pollers are a separate claude/codex literal in `cmd/plan_usage_daemon.go`, held to that source list by `TestPlanProviders_OnlySubscriptionSources` (review round 1). The registry-driven readers (`planMenuCopy`, `agentsjson`, `providers.CapsFor`, the fallback) gate on `PlanUsage.HasUsage` or `Caps.Quota`, so copilot is left out. No new path, so there are no failure modes or writers to name: copilot writes no plan-usage rows. CAPTURE.md 0.7 already records the result.

- [ ] **Step 1–4:** tests → FAIL → implement → `go test ./internal/harness/... ./internal/planusage ./internal/daemon ./internal/llmusage` PASS. Failure paths: read-out hangs (ctx cancel kills group), unparseable (reason code, backoff), host closes mid-poll (lock released by fd close; next process takes it).
- [ ] **Step 5:** commit; full gate; merge C alone.

---

### Task C8: Swift fixtures, shots, tests

**Depends on:** C4, C7, OpenCode U1.

**Files:** `WatchtowerDesktop/Tests/…/OnboardingAgentShotFixtures` (+`copilot` statuses), `DesignShotCatalog` (4 mockup scenes × light/dark), `OnboardingAgentChoiceTests` (ready, signed out, not installed, check failed `copilotCheckFailed`, Claude still preselected), `SystemSettingsWorkbenchPathTests` (default Copilot + preferred Claude → path shown; both Copilot → hidden), `SystemSettingsWorkbenchTests` (Default Agent lists Copilot; fake A-only row listed in Default Agent, not Preferred provider; `testDefaultAgentCopilotSavedWhenNotInstalled`), `OnboardingGoalsModelTests` copilot pick (save fails after `default_agent` → `ai.provider` not written), `PlanUsageNoticePolicyTests` (branch A only). No production Swift edit; one needed → stop, it means Task 10/U1 left a literal (tell #424).

**Launch (carried from C2's review):** C8 makes copilot launchable end to end, then removes `copilot.Module.LaunchPending` (the gate C2 added; every `ParseLaunchable` caller then accepts copilot). Before that it must: route copilot's launch through its own `LaunchRecipe` instead of `sessionstart.codexArgs` (today `LaunchHooks: true` sends every launch-hook kind to the Codex argv); call `writeMCPConfig` from the launcher and pass its path; call `InstallUser(e, <stable CLI-store path>)` / `RemoveUser` from the Desktop and the CLI install paths; wire `cmd/workbench_cleanup*.go` to `CleanupFiles`; let `providers.Allowed` accept it. Swift parity: the Kit's `AgentSessionCapabilities.rolloutWatch`, `SessionBackgroundProber` and `TerminalCenter.watchSpec` count `interrupt_signal == "pull"` as a watch, as Go's `RolloutWatch()` does since C2; the Kit `AgentSessionCapabilitiesTests` stay red until then.

**Carried from C5's review:** the Swift agent report decodes and shows `tokens_note` (the CLI text report prints it since C5), and shows a Copilot session's `reported_nano_aiu` in native units, never as USD. Forward `COPILOT_HOME` like `CODEX_HOME` in `DaemonManager.daemonEnvironment` (and the login-shell probe that reads `CODEX_HOME` in `Constants.swift`), with a test: a daemon started from the Dock otherwise misses a login-shell `COPILOT_HOME`.

**Also carried from C2's review (round 3):**
- Swift `SessionBackgroundProber` schedules `approval` rows too for kinds whose caps say `PullEndsApproval` (interrupt_signal pull, failure_signal not pull: Esc in Copilot's permission dialog fires no hook), as Go's probe does since C2; Codex's scheduling stays as it is. Test it in the scheduler's tests (an approval copilot row is probed, an approval codex row is not).
- `cmd/workbench_worktree.go` `installIntegrationParts` installs Codex's trust step for every kind with `Caps().LaunchHooks`, and Copilot has it: when the gate flips, route the worktree integration by kind (Copilot needs no Codex trust; its hooks are the user-level file and the launch flags), and fix the `--agent` help text ("empty installs both") to name what an empty value installs.

**As built (the Go half of C8):**
- **Flags per session.** `CLILauncher.CLILaunchArgs` takes a `harness.SessionLaunch`; `harness.PerSessionLaunch(h)` (launched via the CLI and an app-chosen session id) picks the agents that use it. `sessionstart` finds the binary before any row (`planLaunch`) and makes the flags after the row exists, right before each start, finish and resume (`forSession`). Codex keeps the shared flags of `launch-args` (`sharedLaunchArgs`) and its argv.
- **The Desktop's call** is `workbench launch-args --agent <id> --workbench <n> --session <uuid> --row <n> [--automation-run <id>] [--origin owner|background] --json`, after the row is written, before each start and resume. Its JSON gains `notice` (hooks not installed), `env` and `never_ran` (see the fix round below).
- **Hook file.** Each Copilot start writes it, so there is no install step to forget; `integrate user-setup --agent <id> [--remove]` repairs or removes it by hand, and `integrate remove` takes it out.
- **Cleanup.** `workbench cleanup --apply` (the whole one, not a sweep, not single items, not from an agent's session) and the daemon's cleanup pass.
- **`providers.Allowed`** already took Copilot from its provider row (C7); `TestProviderPolicy_CopilotFollowsThePolicy` pins the managed policy.
- **Worktrees.** Codex's step runs for codex and for no named agent (`codex.FoundFor`, `codex.InstallFilesFor`).
- **The launch gate** stays as a mechanism (`harness.LaunchPending`), tested with a fake agent (`harnesstest.RegisterLaunchPending`).
- **Not captured live:** the MCP file's shape and whether Copilot passes its environment to the server; so the row id is written into the file.

**As built (the fix round of C8's Go half, 2026-12-25):**
- **Hook notice.** Each per-session launch takes Watchtower's own hook sentence out of `start_notice` and adds it again only while the hooks are not in; every other line stays. `launch-args` never writes the row: the Desktop does the same with `notice`.
- **Hook file.** Equal bytes are not written again. An absent file is published with a hard link, so a file that appears meanwhile wins and is judged again; a rename goes only over a file read as ours. Left open: a foreign write between that last read and the rename. A file system without hard links gives the notice, never an overwrite.
- **A later shape of the file.** Whoever changes what `InstallUser` writes adds the old shape to `earlierHookFiles`: a file is ours when it equals a shape Watchtower has shipped, for whatever CLI path it names. `TestCopilotHookFileEveryShippedShapeIsOurs` fails until that is done.
- **`harness.UserHooks`** says whether the user-level hooks are really in place (ours, current, and the CLI they name is there). Watchman's arming warning and the ask guard ask it; an agent with no such file is judged as before.
- **`COPILOT_HOME`.** The launch decides the home once (the process's variable, else the login shell's, else `~/.copilot`), puts the hooks there and, when a variable named it, gives the session the same value (`env`). If the login shell gives no answer, nothing is pinned and the hooks go to `~/.copilot`.
- **Resume.** `never_ran` makes a start use `--session-id` in place of `--resume`; the rules are below. The row's word comes first: a row with a run's mark or a stored transcript path is never `never_ran`. Copilot then says itself that it has no such session, and no conversation is replaced by an empty one.
- **MCP entry** names the binary that launches, with `--config`/`--workspace` when they are not the defaults; the hook file keeps the CLI store's copy.
- **Origin.** `launch-args --automation-run` and `--origin` put the same variables in the MCP file as a Go start. The run's own record decides; a run that cannot be read is background whatever the flag says, and never admitted.
- **Cleanup** works on the folder of the database it opened, and also takes temp files of ours older than one hour.

**As built (the second fix round of C8's Go half, 2026-12-25):**
- **Login shell.** The value is printed between two marks and only that is read; an output without the marks is no answer. A profile's banner is never a home.
- **One lookup a launch.** `planLaunch` finds the binary and the home at the same time, before the placement and reopen locks and with the caller's context (`harness.LaunchHomes`, `Env.LaunchHome`). The flags, the hook file and `never_ran` use that one home. A login shell that hangs costs one timeout; a cancelled start ends it.
- **The session's home is recorded** in its MCP file (`COPILOT_HOME` in the server entry), only when it is certain. The feed, analytics, the title, the probe and Watchman's arming look there first. A later launch goes back to it when `COPILOT_HOME` has changed, unless the session is in the new home. No migration. Limits: a session launched before this change has no record until its next launch; after a new conversation inside Copilot cleanup may remove the record, and the stored transcript path is what still finds the feed.
- **Notice.** The hook sentence survives a launch that then fails, and stands before the setup command's line. A row marked for deletion is not written.
- **Hook folder.** `InstallUser` and `RemoveUser` remove temp files of ours older than one hour.
- **Copilot as an agent elsewhere.** Watchman's history takes a commit with Copilot's co-author address as an agent's; cleanup never ends the CLI of a registered harness; `workbench check --agent copilot` says where Copilot's hooks are.

**As built (the third fix round of C8's Go half, 2026-12-25). The recorded home:**

Each launch writes the session's home into its MCP file (`WATCHTOWER_COPILOT_HOME` in the server entry): that is the record, R. P is the home this launch would choose: the process's `COPILOT_HOME`, else the login shell's, else `~/.copilot`. P is certain when the variable is set or the login shell answered. This table replaces what the second round says about the record; `TestCopilotRecordRules` has a case for each row.

Rewritten in the fourth round from what Copilot 1.0.129 does. **The only trace of a session is its `session-state/<id>/events.jsonl`.** Copilot makes the folder at startup, before any prompt, and leaves it there without that file.

| The events file is | Home used | Pinned (`COPILOT_HOME` in the launch) | Record after | `never_ran` |
|---|---|---|---|---|
| in P (P certain) | P | only when the owner chose it | P | false |
| in R, else in the login shell's home, else in `~/.copilot` | that home | yes, unless it is an uncertain P with no R | that home, unless it is an uncertain P with no R | false |
| nowhere, and there is an R | R | yes | R | true |
| nowhere, no R | P | only when the owner chose it | P when certain, else none | true |
| not known: a home could not be read (no permission, or something else in the file's place) | R, else P | as above | as above | false |

- **The row comes first (fifth round).** The table is what the disk says. `never_ran` is true only when the disk says so **and** the row knows no run of that conversation: no run's mark (`agent_turns.since`) and no stored transcript path. One definition, `db.TerminalRanSQL`, which the agent bus reads too:

| The row, for this session id | The disk (table above) | `never_ran` | Start | Notice |
|---|---|---|---|---|
| has a run's mark or a stored path | anything | false | `--resume` | no |
| cannot be read, is gone, or holds another id | anything | false | `--resume` | no |
| no mark, no path | the events file is there, or a home could not be read | false | `--resume` | no |
| no mark, no path | seen nowhere, and the home it should be in (R, else P) is there | true | `--session-id` | no |
| no mark, no path | seen nowhere, and that home is missing, or it or its `session-state` is a link to something that is not there, or there is no R and the login shell gave no answer | true | `--session-id` | from the second launch on: Watchtower could not check for an earlier conversation, why (with the folder), and that a new one starts |

- **What starts.** `never_ran` false: `--resume`; when the home lost the session, Copilot prints its error and exits 1, and the Desktop offers Start fresh. `never_ran` true: `--session-id`. Go decides this in `sessionstart.resumes`, the Desktop in `TerminalCenter.mode`; the Desktop's own look at the stored path now adds nothing.
- **The second launch** is known by the session's launch file: every launch writes it before Copilot starts. A launch file that was removed makes the next launch a first one, with no notice. Two calls of `launch-args` with no start in between count as two launches.
- **The mark.** `sessionStart`, which comes with the first prompt, writes it (`MarkTerminalAgentRun`), so an open with no prompt leaves none. A turn, an approval and a change of the session id inside Copilot keep it. Start fresh clears it with the path, and its undo puts both back. `ClearTerminalAgentState` clears it too, but only Claude's SessionStart in a folder without the state hooks calls it: a Copilot run without hooks calls nothing of ours, so the mark of an earlier run stays.
- **The stored path.** `sessionStart` has no transcript path, `agentStop` has, so the Stop hook stores it (`harness.StopTranscriptReporter`; Codex's Stop does not). Writers of `agent_transcript_path`: SessionStart (Codex), Stop (Copilot), and a change of the session id, which clears it. Each write needs the row to run that session id, so a late Stop of an older conversation writes nothing. The write waits at most one second for the database lock, because the Stop checks follow it inside Copilot's 10 s. A failed write is one line on stderr, and the next Stop repeats it.
- **A record is no sign of a run**, and neither is a missing home: launch-args makes the record before Copilot starts. Two calls with no start in between give the same answer.
- **Limit: a session whose hooks never ran** (another tool's file has the hook file's name, or the hooks did not go in) has no mark and no path. If its home is then gone or made again empty, it starts as a new, empty conversation with the same id. The notice says so when the home is missing, is a dead link or is not known; a home made again empty looks like one where the session never ran, and there is no notice.
- **Limit: a mistyped `COPILOT_HOME`** is recorded for each session launched with it, and stays that session's home after the variable is fixed. Start fresh is the way out: the new conversation has no record and takes the fixed variable.
- **Limit: a failed resume makes a folder.** `--resume` in a missing home makes Copilot create that home (`config.json`, a lock, logs). When the home belongs on a disk that is not mounted, the new folder can be in the way of the mount.
- **Limit: a session stopped between its first `sessionStart` and its events file** has a mark and nothing to resume: Copilot's error, and Start fresh.
- **Who makes a home.** A launch creates only an unpinned `~/.copilot`, and only when the login shell answered. Any other missing home (a disk not mounted, a folder removed, a path typed wrong) is left missing: the hooks do not go in and the start notice says so. Copilot makes a new home itself, and the next start puts the hooks in. `integrate user-setup`, which the owner runs, may create the home.
- **An id with no record of its own** (a new conversation inside Copilot, Start fresh) takes the home of any other launch file whose home has the session; its next launch writes its own record. Cleanup keeps the launch files of every id in a row's ledger until the row is deleted. The feed looks for each conversation of a row in that conversation's own home. Limits: a session whose home no launch file names is looked for where the reader's own process would look; a session launched before the record existed has none until its next launch.
- **The pin does not travel.** Our MCP server gets the record under our own name, never `COPILOT_HOME`. A process inside a Watchtower session (`WATCHTOWER_TERMINAL_SESSION_ID` is set) does not take its own `COPILOT_HOME` for the owner's choice, and the login shell is asked without the variable in its environment. Limit: a home set only in the environment of the app (`launchctl setenv`) is not seen by a session that another session starts.

**The rest of the third round:**
- `workbench launch-args` catches SIGTERM and SIGINT only for an agent whose launch honours the context. For the others the signal ends the process, as before.
- `integrate user-setup --remove` and `integrate remove` also take our hook file out of each home that the workspace's launch files name. A home that is not mounted then keeps its file; the hook in it is silent outside a Watchtower session.
- Watchman's arming finds the home once for all sessions. A session deleted meanwhile is skipped. SIGTERM or Ctrl-C during that lookup ends the command and the login shell, and nothing is armed (fourth round).
- `agents report --json` has `reported_nano_aiu` on a session's row: the AI units Copilot reports, in nano-units. It is absent when unknown, a 0 is kept, and it is never turned into dollars.
- `integrate status --json` has a row in `agents[]` for every session agent of the registry, so none can be forgotten: the agents set up in the folder bring their own, any other one is ready when its CLI is found (`found`, `state`), with the folder's `.claude` copy as `skill` and `group_prompt` (Copilot reads it too) and an empty `repair_argv`. The Desktop reads `found` of `copilot` in New session, Work on It and Hand to session. The user-level hook file never changes `found` or `state`: a start writes a missing or old one, and another tool's file there is a `notice` (`harness.ErrHooksForeign`). One login shell limit covers the lookups; no sign-in is probed.
- The refusals of the Inbox's Tune chat and of the narrow chats name the providers from the registry (`providers.ChildNames`).

**As built (the fourth fix round of C8's Go half, 2026-12-25):**
- The table of the recorded home above is new, with its rule for `never_ran` and the path stored from Stop.
- **Our own tools ask nothing.** Copilot sends `permissionRequest` for each call, also one that `--allow-tool` lets through with no dialog. One for a tool of our own server (`watchtower-workbench/<tool>`) is no event. Limit: any other call allowed without a dialog (the owner's own allow rules) has the same payload as a real dialog, so the row says "approval" until the tool ends. A real dialog also sends the `permission_prompt` notification.
- **Tool cache.** Each session launch sets `COPILOT_MCP_TOOL_CACHE=false`, as each LLM call does.
- `integrate status --json` ends with an error and prints no JSON when a signal comes during the agents' lookup.
- `integrate user-setup --remove` fails, after it cleaned the home in use, when the folder of launch files cannot be read. A `--workspace` that is no valid name is refused before it becomes a path.
- An install makes the hook folder once, at its start. A home that goes after that is not made again: the hooks do not go in.
- The feed reads the folder of launch files at most once for all conversations of a row.
- `ai query --help`, the `--read-folder` refusal and the connect refusal name the providers from the registry (`providers.Names`). Copilot is not named in the two refusals: its row has no file tools and guides no connection.
- **The host's abort watch works from the second turn on.** The session host's watch follows only a row with a stored path, so before this change it followed no Copilot row. In the first turn nobody sees an abort: the watch has no path yet, and the app's background probe leaves out the rows that the host watches. The row then stays Working or Needs approval until the next hook.

**As built (the fifth fix round of C8's Go half, 2026-12-25):**
- `never_ran` asks the row first; the rules, the notice and the new limits are with the table above. `launch-args` reads the row of `--row` and `--session` and creates no database. Its JSON has no new field.
- The Stop's transcript write has the hooks' short wait for the lock, and the Stop checks after it get the handle's own wait back.

**Live facts of Copilot CLI 1.0.129 (2026-12-25, a session started by hand from our launch flags):**
- `--session-id <id>` starts with the session's MCP file, and works on a folder that an earlier start left without `events.jsonl`. `--resume <id>` after a real turn works. `--resume <id>` with no events file prints "No session, task, or name matched" and exits 1; in a new home it leaves only `config.json`, a lock and logs, no `session-state`.
- A new session in a missing home makes the home, `session-state` included.
- `sessionStart` comes only with the first prompt: until then the row has no state.
- `sessionStart` is `{sessionId, timestamp, cwd, source, initialPrompt}`; `agentStop` adds `transcriptPath` and `stopReason`.
- `permissionRequest` names an MCP tool `<server>/<tool>`, `preToolUse` and `postToolUse` name it `<server>-<tool>`. `permissionSuggestions` is empty with and without a dialog.
- Without `COPILOT_MCP_TOOL_CACHE=false` each session id leaves a file of about 64 KB in the CLI's `mcp-tools` cache; with it none appears.
- The AI units of a session (`reported_nano_aiu`) are not zero and reach the report JSON.

- [ ] **Step 1:** `make desktop-shots DESKTOP_SHOTS=<scratch>/before` on the track head. **Step 2:** tests → FAIL → fixtures → `make test-swift FILTER='OnboardingAgent|SystemSettingsWorkbench|OnboardingGoalsModel|DesignShots|PlanUsageNotice'` PASS, `make lint-swift`. **Step 3:** shots `after`: Claude/Codex scenes pixel-equal to `before`; Copilot scenes match the mockup. **Step 4:** commit.

---

### Task C9: Docs and inventory

**Depends on:** all.

**Files:** `docs/features/copilot-harness.md` + summary in `docs/features/README.md` + line in `CLAUDE.md` Feature Notes; `docs/guide` page (agents/harness choice) per `docs/guide/WRITING.md`; `docs/features/adding-a-harness.md` lessons (user-level hook file; Claude hooks firing in a foreign harness → P4); inventory entries for new guards in `harness.md`, `session-feed.md`, `workbench.md`, `plan-usage.md` (only for tests that exist).

- [ ] **Step 1:** write; `go test ./docs/guide ./internal/inventory` PASS (`TestInventoryGuardsResolveGo/Swift`). **Step 2:** commit; final full gate; merge into the umbrella.

## Promises → tasks (spec coverage)

Every row of the spec's "Promises → tasks → tests" and "Failure modes" table maps to C0–C9 above with the same test names; added by this plan: `TestClaudeHookTwoSessionsOneFolder`, `TestCopilotHookStaleBinaryPathAllows`, `TestCopilotFeedNewerVersionKeepsKnownItems`, `TestCopilotHookFileConcurrentInstall`, `TestCopilotBackgroundClassicTokenNamesVar` (Review Focus), `TestCopilotAuthStatusProbeCancel`, `TestCopilotKindAccepted`, `TestCopilotEveryRoleGetsAFreshPrivateHome`, `TestCopilotPlanUsageLockSkips`, `TestCopilotImportConcurrent`.
