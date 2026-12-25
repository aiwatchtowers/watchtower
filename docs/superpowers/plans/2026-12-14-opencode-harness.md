# OpenCode harness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add OpenCode as the fourth harness module (`internal/harness/opencode`): a workbench session agent (live TUI + a feed from the plugin's event log `events.jsonl`, export only as fallback — P11) and an app-wide LLM transport over ACP through a new shared kit `internal/harness/acpkit`, with analytics, no plan limits, and OpenCode listed in Settings and onboarding.

**Architecture:** The module registers itself like `codex`/`claude`/`ollama` and implements the base, `SessionAgent`, `Feed`, `WorkbenchSetup`, `Coach`, `LLM` and `Analytics` facets; facets that phase 0 shipped thin get optional methods added additively (a module that does not implement them keeps today's file path). Live status, permission wait and the guards come from a per-session TypeScript plugin that forwards OpenCode events to `watchtower workbench hook --agent opencode <event>`. The LLM side speaks ACP through `acpkit`, which wraps `github.com/coder/acp-go-sdk`; Swift stays data-driven (zero lines that name OpenCode, except fixtures and frozen test lists).

**Tech Stack:** Go 1.26 (cgo SQLCipher), goose SQL migrations (main DB and `agentlog.db`), `github.com/coder/acp-go-sdk` (new, pinned exact), TypeScript plugin run by OpenCode's Bun (tested under `bun` in CI), SwiftUI/GRDB (WatchtowerDesktop, WatchtowerKit).

**Spec:** `docs/superpowers/specs/2026-12-13-opencode-harness-design.md` (target #2852; parent spec `docs/superpowers/specs/2026-12-13-harness-modules-design.md`, phase-0 plan `docs/superpowers/plans/2026-12-13-harness-modules-phase0.md`). Board target: #3013. Spec approved in ask #2637 (rounds #2627 → #2633 → #2635 → #2637).

## Global Constraints

- **Phase 0 first.** No task from S1 on starts before phase-0 Tasks 3, 5–11 are merged into `feature/harness-modules` (today T10 #2977 and T11 #2978 are open). A list or branch phase 0 promised to make data that is still literal when a task starts blocks the plan; it is never worked around inside the OpenCode module (no migration, literal list or Swift branch done here in its place).
- **No change to Claude, Codex or Ollama** (spec D4, non-goals): their rows, prompts, routing, UI and goldens stay byte-identical; a golden diff outside `opencode` lines fails the task.
- **Harness code lives only in its module** (D5). Go: everything OpenCode-specific under `internal/harness/opencode` (and `acpkit` stays harness-neutral: no `opencode` string in it). Swift: zero lines that name OpenCode outside test fixtures and frozen lists.
- Registration: `_ "watchtower/internal/harness/opencode"` in `internal/harness/all/all.go` after `ollama`; `shownFirst` becomes `claude, codex, ollama, opencode`.
- Ids and names: harness id `opencode`, label `opencode`, display/product name `OpenCode`, tag `OpenCode`, wire agent `opencode`, docs `https://opencode.ai/docs/`, not-found reason `agent_not_found{kind:"opencode"}`, policy id `opencode`, consent row "OpenCode with the providers you signed in to".
- Caps: `Quota: false`, `AssistantConnectors: false`, no `SlackLive`/`PlanUsage` facet, `permission_answer: false` (P4), `analytics: false` until A1 flips it, `Usage` one of the `caps.go` values (`"none"`/`"totals"`/`"split"`) per L0-1, `CostReported` true only when L0-1 shows cost in `_meta`.
- Plan limits: none (D8). Fallback list stays exactly Claude ↔ Codex (P6).
- **L0 results win over earlier spec cells** (spec "L0 results (2026-12-14)", P9–P15): launch `opencode --standalone -s {id} -p {brief}` with `OPENCODE_CONFIG_DIR=<workspace>/sessions/<row>/opencode/`; no `-m` (P10 declared gap: the launch passes no model; there is no launch picker to hide); v2 config schema `mcp.servers.<name>`, `plugins` = directories, `permissions` = `[{action, resource, effect}]`; plugin = `export default {id, setup(ctx)}`; events `session.execution.started|succeeded|failed`, `permission.asked|replied` (no `session.idle`/`session.status`); minted ids `ses_` + 26 base62 characters.
- Feed source (P11): the plugin's durable-event log `<session dir>/opencode/events.jsonl`, cursor = `durable.seq`; fallback and workchat-open re-read: `opencode session export --standalone <id>`. Never OpenCode's internal SQLite.
- Per-session files under `<workspace>/sessions/<row>/opencode/`: `opencode.json` (the owner's global config carried in, plus Watchtower's keys — P9) and `plugins/watchtower/index.ts`, each temp-file-then-rename, plugin first, config last; the plugin writes `events.jsonl` there. Nothing is written into the repo or into the owner's `~/.config/opencode`.
- Timeouts: `auth list` 5 s, `models` 5 s, plugin's `permission-evaluate` call 5 s, feed fallback export and analytics export 15 s (one reader), plugin's `watchman-guard` call 5 s, feed debounce 500 ms, plugin heartbeat for Watchman arming: any plugin hook (the `hello` sent at setup) within 60 s of launch.
- Pinned deps: `github.com/coder/acp-go-sdk` at an exact version (`go get …@vX.Y.Z`, no `latest`, no pseudo-version unless no tag exists — then the ledger records why); `oven-sh/setup-bun` pinned by commit SHA with a pinned bun version.
- Every live capture is redacted (no ids, emails, home paths, provider keys) and stamped with `opencode --version`; `TestOpenCodeGoldensRedacted` checks it.
- Tests that spawn processes (fake `opencode`, fake ACP agent, `bun`) kill their process group and wait in `t.Cleanup`, including on the timeout/cancel path; no wall-clock waits (contexts, fakes, test clocks).
- Inner loop per task: the touched packages' `go test`, `make lint-diff`; Swift tasks `make test-swift FILTER=…` + `make lint-swift`; Kit `make kit-test FILTER=…` when wire values change. Every task also runs the guard suites: `go test ./internal/harness/... ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`.
- Git flow: track branch `wt/harness-opencode` off `feature/harness-modules`. Each task runs in its own worktree on `wt/harness-opencode-<task>` off the track branch and merges into it locally (`git merge`) after its review. Every task review is a Claude reviewer **and** the `codex-review` agent on the same diff, run in parallel, findings triaged together (codex unavailable → said in the ledger, the Claude review goes on). The track merges into the umbrella once, after the full gate (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every `.github/workflows/*.yml` job run locally). No GitHub PR per task, no CI wait.
- Docs and fixtures in English; no live-install data (public repo).

## Review Focus

1. **The owner's own global OpenCode config (MCP servers, plugins, skills, providers, permissions, possibly a server already named `watchtower-workbench`, possibly JSONC with comments, possibly unparseable).** `OPENCODE_CONFIG_DIR` replaces it, so the launcher must carry it in: the owner's keys kept, Watchtower's MCP entry wins for its name, the owner's file never written; an unparseable owner file → the session starts with Watchtower's keys only and the terminal shows one line naming the file — `TestOpenCodeSessionConfigCarriesOwnerConfig` (S2).
2. **Two OpenCode sessions in the same repo folder at once.** Each session has its own config dir, plugin, event log and `ses_` id; hook calls of one never move the other's state — `TestOpenCodeTwoSessionsSameFolder` (S2).
3. **A background subagent still running when the parent goes idle (P13).** The row stays `working`, the ask guard and the board check wait for the idle after the last child result — `TestOpenCodeIdleWithRunningChildStaysWorking` (S2, plugin + `Normalize`).
4. **A long session (thousands of events).** The feed reader seeks to the cursor's byte offset and maps only new lines; the export fallback is a stream decode — `TestOpenCodeFeedLargeLogMapsOnlyNew` (S4, relative scaling, no wall clock).
5. **Preferred provider = `opencode` while OpenCode is not installed.** Batch jobs and the chat fail typed `not_installed` (Settings → AI shows the install command), no retry loop, no fallback onto Claude/Codex unless the owner's fallback list says so — `TestOpenCodeLLMBinaryMissing` (L1).

## Tracks and dependencies

| Track | Tasks (in order) | Depends on |
|---|---|---|
| L0 | L0 live captures | none — done 2026-12-14 without sign-in (spec "L0 results"); the paid-provider refresh is optional |
| Session | S1 → S2 → S3 → S4 → S5 → S6 → S7 → A1 → A2 | S1: phase 0 + L0-7, L0-11; then each task on the one before it and on the L0 items it names |
| Plan limits | Q1 | S1 only; runs any time after S1, in either lane |
| Kit / LLM | K1 → K2 → K3 → K4 → L1 → L2 → L3 | K1: S1 (module id only); L1: K1–K4 + L0-1, L0-8, L0-9, L0-10 |
| UI / docs | U1 → U2 | U1: S1 + L2; U2: every other task |

The Session and Kit/LLM tracks run as parallel lanes after S1 (disjoint packages except `cmd/` wiring, `internal/harness/all` and the conformance suite — the lane that merges second rebases those files). A capture that kills a promise (spec "Live capture") stops the affected task and goes back to the owner as a new spec round.

Every task below lists: **Depends on**, **Guards touched** (from the spec's "Guard and inventory tests touched"; no assertion is relaxed — rows are added or goldens regenerated), **Failure tests** (host closed, failure part-way, restart), **Race** (writers of the same data and who wins, from the spec's "Writers" table).

---

### Task L0: Live captures

**Files:**
- Create: `internal/harness/opencode/testdata/l0/*` (redacted captures, `FINDINGS.md`), `internal/harness/opencode/goldens_redacted_test.go` (package `opencode`, no other Go code yet)
- Modify: `docs/superpowers/specs/2026-12-13-opencode-harness-design.md` — the "Unverified → L0 item" cells and, where a choice is open (P3 export vs HTTP; per-run config env vs env-gated global fallback), the recorded choice

**Depends on:** none. **Guards touched:** none (leak check over the captures). **Failure tests:** n/a (no app code). **Race:** n/a.

- [x] **Step 1 (no sign-in):** capture L0-7 signed-out half, L0-11, L0-10, L0-14, and the sign-in-free parts of L0-3 (per-run config env), L0-4 (flags, `-s` format), L0-5 (export flags), L0-1/L0-9 (ACP `initialize`, `session/new`, a signed-out `session/prompt` → the `auth` error golden), L0-8 (does `acp` read a config/plugin dir). Run every probe with an isolated `HOME`/`XDG_*` under a scratch dir — the owner's `~/.config/opencode` and `~/.local/share/opencode` are never written.
- [x] **Step 2 (owner sign-in):** not needed — L0-1/L0-7 signed-in shapes came from a bogus API key, every TTY/plugin item from a free/local model (decision recorded on #3013). A paid-provider refresh (real `provider.rate-limit`/`provider.quota` payloads) is one optional `ask_owner` later; nothing waits on it.
- [x] **Step 3 (done without sign-in, see `FINDINGS.md`):** L0-1 (config options, `session/update` incl. `usage_update` and cost `_meta`, error shapes: quota/rate limit, overload, unknown model), L0-2 (plugin event payloads, lossless or not), L0-3 (MCP child inherits the launch env), L0-4 (brief delivery `--prompt` or typed, resume of a closed session), L0-5 (export schema; p50/p95 on a 200-message session; works while the TUI runs), L0-6 (composer submit/newline/backspace/input while working), L0-7 signed-in, L0-9 (`session/request_permission` shape, read-only folder rules), L0-12 (child-session ids in export), L0-13 (plugin can prompt its own session on `session.idle`), L0-2 bis (`tool.execute.before` can refuse a call by throwing).
- [x] **Step 4: Write `TestOpenCodeGoldensRedacted`** — walks `testdata/` and fails on: `/Users/[^$]`, `/home/[a-z]`, an email pattern outside `example.com`, `sk-`/`ghp_`/`xox[bp]-` key prefixes, a Slack-id pattern; and on a `testdata/l0/` without a `VERSION` file holding an `opencode v2.` line (one stamp for the capture set, not one per file).
- [x] **Step 5:** spec section "L0 results (2026-12-14)" (P9–P15) written; for each capture that kills a promise, file a spec round (ask_owner review, `doc_type: spec`) before the affected task.
- [x] **Step 6:** `go test ./internal/harness/opencode -run TestOpenCodeGoldensRedacted`, `scripts/leak-check.sh`; commit `test(opencode): L0 live captures`.

---

### Task S1: Module skeleton, registration, Setup

**Files:**
- Create: `internal/harness/opencode/module.go` (`ID`, `New`, `init` registering, `Info`, `Caps`), `setup.go` (`Binary`, `InstallRecipe`, `LoginArgv`, `AuthStatus`), `module_test.go`, `setup_test.go`, `testdata/fake-opencode/` (scripted fake binary, see Step 1)
- Modify: `internal/harness/all/all.go` (import + `shownFirst`), `internal/harness/all/all_test.go` (`displayOrder`); `agent_capabilities.json` + Kit copy (`make gen-agents`), `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`; `register_test.go` imports in agentlog, agentreport, coach, sessionagent, sessionfeed, sessionhost, sessionline, slacklive, tuning; `internal/transporttest/adapters_test.go`, `matrix_test.go`; `internal/hub/slices/sources/terminal_session_test.go` (`ids`); `internal/transporttest/guard_test.go` (`adapterDirs`, scanned names); `cmd/config_test.go`, `cmd/mcp_test.go` (text from the registry list); Kit frozen lists (`AgentSessionCapabilitiesTests`, `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen` — add `opencode`, keep old values); `internal/llmusage/leaves_test.go` `knownNonLLMExec` (version probe, `auth list`, `models` — `AuthStatus` reads it when the list is empty —, login-shell PATH)

**Interfaces:**
- Produces: `opencode.ID harness.ID = "opencode"`; `opencode.New() harness.Harness`; `module.AuthStatus(ctx, e harness.Env) harness.AuthState`; fake binary helper `opencodetest.FakeBinary(t, script Script) (path string)` in `internal/harness/opencode/opencodetest` (scripted stdout/stderr/exit/hang per argv; reaped by process group) — reused by S3, S4, A1, L1.

**Depends on:** phase 0 merged; L0-7, L0-11. **Guards touched:** `TestAll_RegistersInDisplayOrder`, `TestSessionAgent_CapsFixtureMatchesAdapters`/`_AdaptersMatchAgentKindRegistry`/`_PhoneCapsMatchKitFixture`, `TestSessionPublishesItsPhoneCaps`, `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters`/`_BaselineOnlyShrinks`/`_CatchesANewNameCheck`, `TestConfigSet_DefaultAgentIsValidated`, `TestMCPWorkbenchMode_AgentFlagLabelsComments`, `TestLLMUSAGE01_LeavesRecord`, `TestGenAgentsUpToDate`, Kit capability/mirror tests, Swift `AgentKindRegistryTests`. `TestLLMTRANSPORT01_SessionHarnessComplete` turns red here and stays red on the track branch until A1 (expected; the track never merges red). **Telling the expected red from a new break:** at S1 the controller records the test's failure lines (one per missing facet method of `opencode`) in the ledger as the expected set; every later task in either lane runs the guard suites with `-skip TestLLMTRANSPORT01_SessionHarnessComplete` and then that test alone, and compares its failure lines to the recorded set — the set may only shrink (S4, A1 remove lines); a line not in the set, a failure of any other guard, or the test failing for a harness other than `opencode` is a new break and blocks the task.
**Failure tests:** binary missing → `not_installed`; `auth list` hangs → 5 s context cancel → `unknown`, process group killed; non-zero exit → `unknown`; unknown JSON → `unknown` (never `signed_in` by guess). **Race:** config `agents.opencode.path` — existing config writer lock, last write wins.

- [ ] **Step 1: Re-check phase 0.** `git log feature/harness-modules` shows Tasks 3, 5–11 merged; `grep -rn '"codex"' WatchtowerDesktop/Sources | grep -v Generated` and the T11 guard report zero literal harness lists; `terminal_sessions.kind` and `agentlog` `agent` carry no CHECK. Any miss → stop, `blocked` with the missing task named.
- [ ] **Step 2: Write `TestOpenCodeAuthStatus`** (table over the fake binary): `[]` → `AuthSignedOut` (golden `L0-7-auth-list-signed-out.txt`); one integration (golden `L0-7-auth-list-bogus-key.json`) → `AuthSignedIn`; two → `AuthSignedIn`; exit 1 → `AuthUnknown`; garbage → `AuthUnknown`; hang → `AuthUnknown` after the test's context is cancelled (no real 5 s wait: the test passes a pre-cancelled-after-start context through a fake clock-free cancel); binary absent → `AuthNotInstalled`; `[]` + `models` listing `anthropic/…` (env key) → `AuthSignedIn`; `[]` + `ollama/…` → `AuthSignedIn`; `[]` + only `opencode/*` → `AuthSignedOut`; `[]` + `models` hang → `AuthUnknown`. Assert the fake saw exactly `auth list --format json --standalone` (P9: never the shared service), and that no credential field is read (the parser sees only the count). Write `TestOpenCodeModuleInfo` (every Global-Constraints name and cap value).
- [ ] **Step 3:** implement; `InstallRecipe` values from the spec's L0 results (Homebrew formula `opencode` from homebrew-core = v2: `brew install opencode`, `curl -fsSL https://opencode.ai/v2/install | bash`, npm `@opencode/cli`, update `opencode upgrade`; the tap and the `opencode-ai` npm package are v1 and not offered); `--version` below `opencode v2.` → not-found reason "OpenCode 2 is needed — run `opencode upgrade`" (`TestOpenCodeSetupRefusesV1`); signed out keeps the approved "Installed · not signed in" (P15), `LoginArgv` `["auth","login"]`, `Binary`: `agents.opencode.path` when it names a file, else PATH, then the probe dirs.
- [ ] **Step 4:** registration line, `shownFirst`, every fixture/list above; `make gen-agents`; `go test ./internal/db -run TestKindValidator` style check that `validKind("opencode", id)` accepts with an id and refuses without one (AppSessionID).
- [ ] **Step 5:** run the guard suites + `make kit-test FILTER='AgentSessionCapabilitiesTests|WorkbenchMirrorFixtureTests'` + `make test-swift FILTER=AgentKindRegistryTests`; commit `feat(opencode): module skeleton and setup`.

---

### Task S2: Per-session plugin, config and hook normalisation

**Files:**
- Create: `internal/harness/opencode/plugin/watchtower/index.ts` (`export default {id: "watchtower", setup(ctx)}`), `plugin/plugin_test.ts`, `plugin.go` (`//go:embed plugin/watchtower/index.ts`, substitution, write), `ownerconfig.go` (P9: symlink every entry of the owner's `~/.config/opencode/` except `opencode.json(c)`; parse the owner's `opencode.json(c)` read-only, JSONC tolerated, merge Watchtower's keys, write `0600`; default `ask` for `shell`/`edit`/`write` when the owner has no `permissions` — P14), `prepare.go` (`PrepareSession`), `normalize.go`, `*_test.go`
- Modify: `internal/harness/facets.go` — add optional `type SessionPreparer interface { PrepareSession(ctx context.Context, s PrepareInput) (env []string, err error) }` with `PrepareInput{Workspace string; Row int64; SessionID string; Folder string; HookBinary string; MCPArgs []string; SkillDirs []string}`; `internal/sessionstart/launch.go` — call it through `harness.As[harness.SessionPreparer]` before the PTY starts, refuse the start on error; the Desktop relaunch path (no new verb): new sessions and resumes already start in Go `sessionstart` (the call above); the one Swift path that starts a PTY itself, `TerminalCenter.launch` on a row restore, already asks the existing `workbench launch-args` verb for every `launch_via_cli` agent before it spawns. So `cmd/workbench_launch_args.go` gains an optional `--row N` flag and, for a module with `SessionPreparer`, calls `PrepareSession` and returns its env in a new `env` field of the JSON (`omitempty`: Codex's output byte-identical, `TestLaunchArgs_codex` unchanged); the Swift launch-args decoder (`TerminalLaunch.swift`) reads `env` into the PTY's environment; the OpenCode row sets `launch_via_cli: true`. A prepare failure makes launch-args exit 1 with `{"error":"prepare_failed"}` → the pane shows today's "couldn't launch" notice and spawns nothing (existing behaviour, pinned by `TerminalCenterStartDecisionTests.testOtherLaunchArgsFailureSaysSo` and `testACloseWhileWaitingStartsNothing`; S2 adds `testLaunchArgsEnvReachesThePTY` there and `TestLaunchArgs_PrepareFailureExits1`, `TestLaunchArgs_PrepareEnvForRow` in `cmd/workbench_launch_args_test.go`; `TestLaunchArgs_EveryLaunchViaCLIModuleHasLauncher` covers the new row). Writers of the session dir: `sessionstart` and `launch-args` both call the same `PrepareSession`, which writes each of its own files (`opencode.json`, `plugins/watchtower/index.ts`, the symlinks) through a temp file + rename inside the existing session dir — never the dir as a whole — and never touches `events.jsonl` (the plugin's only; last rename wins per file, same content for the same row)
- Modify: `internal/devpack/workbench_watchman_guard_test.go` allow-list (+ `internal/harness/opencode/plugin.go`), `docs/inventory/watchman.md` WATCHMAN-05 text (spec-approved amendment); `internal/watchman` arm check (refuse without deny support or without a plugin heartbeat); `.github/workflows/ci.yml` `go-test` job: `oven-sh/setup-bun@<sha>` with a pinned bun version, `WATCHTOWER_REQUIRE_BUN=1`

**Interfaces:**
- Consumes: S1 module; generic `workbench hook --agent <id> <event>` (phase-0 Task 6).
- Produces: `harness.SessionPreparer`; `module.Normalize(raw []byte) (harness.Event, error)`; plugin wire: one JSON object per hook call on stdin `{"event": "<opencode event>", "session_id": "...", "payload": {...}}`; the event log `<session dir>/opencode/events.jsonl` (one durable event per line, as received from `ctx.event.subscribe`) read by S4.

**Depends on:** S1; spec round with P9–P15 approved. **Guards touched:** WATCHMAN-05 `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (allow-list only), WATCHMAN-01 (`opencode` case — L0-2 showed a throw in `execute.before` refuses the call), `TestHookUnknownAgent`, `TestLLMTRANSPORT01_SessionHarnessComplete` (devpack hook install part).
**Failure tests:**
- failure part-way: `TestOpenCodeSessionConfigAtomic` (write fails after the temp file → no `opencode.json`, start refused, no PTY), `TestOpenCodePluginInstalled` (bytes = embedded source with binary path and session id substituted; plugin written before config; failed plugin write refuses the start).
- host closed between plugin and config: a plugin with no config is left; `TestOpenCodePluginInstalled` case "orphan plugin" asserts a relaunch rewrites both and `TestOpenCodeSessionConfigCleanup` asserts the folder goes with the session's cleanup.
- restart: relaunch rewrites both files (temp + rename, file by file) with the same session id; `events.jsonl` is left as it is — `TestOpenCodePrepareKeepsEventLog` (a session dir with a 3-line log: after `PrepareSession` the log is byte-identical, and the S4 cursor `{offset, seq}` stored before resume still points at a line, so the feed reads on without an export re-read).
- plugin dead: as for Claude Code and Codex there is no stale window: a plugin that dies in the middle of a turn leaves `working` until the run ends. A relaunch does not trust the old state: `TestOpenCodeRelaunchDoesNotTrustTheOldState`, `TestOpenCodeRelaunchStoresTheFirstState`; arming: `TestWatchmanRefusesToArmOpenCodeWithoutPlugin`.
- hook command fails: `plugin_test.ts` (binary missing → logs once per session, the turn is not blocked) run by `TestOpenCodePluginScript` (bun/node when present; `WATCHTOWER_REQUIRE_BUN=1` → fail instead of skip).
- lossy events: `TestOpenCodeNormalizeOutOfOrder` (`execution.succeeded` before `execution.started`, duplicate `execution.succeeded`, `permission.replied` without `permission.asked`); P13 `TestOpenCodeIdleWithRunningChildStaysWorking`.
- event log write fails (disk full, dir gone): `plugin_test.ts` case "log write fails" — the hook calls still go out, the failure is logged once, S4 sees the `seq` gap; "cap reached" — at 64 MiB one `{"truncated":true}` line, then no more appends.
- background child dies without a result (P13): `plugin_test.ts` "child failed" (child's own `execution.failed` releases it), "child silent 10 min" (fake timers), "child with an open tool call silent 30 min stays running", "child asks permission → parent row shows the wait, reply → working" — the parent's idle then runs the guards.
- Watchman-armed session (P14): `TestOpenCodePermissionEvaluateArmed` (CheckLimits strict pass → allow; hard-limit hit → deny with the reason + a parked Watchman item), `TestOpenCodePermissionEvaluateUnarmed` (no opinion → config `ask`; arming read error → no opinion), `TestWATCHMAN04_NothingActsOnUnarmedSession` new row "no permission-evaluate opinion" (never armed; armed then disarmed) + the WATCHMAN-04 actor line in `docs/inventory/watchman.md`, `plugin_test.ts` "evaluate hook times out → ask"; guard touched: WATCHMAN hard-limit table tests stay untouched (the handler calls `watchman.CheckLimits`, it adds no row).
- owner config: `TestOpenCodeSessionConfigSymlinksOwnerDirs` (owner dir missing → no links, start goes on), `TestOpenCodeSessionConfigDefaultAsk` (no owner `permissions` → ask for `shell`/`edit`/`write`; owner rules → untouched).
- ask guard re-prompt fails: `TestOpenCodeAskGuardRepromptFails` (turn ends unguarded; decision logged with the session id).
- Review Focus: `TestOpenCodeSessionConfigCarriesOwnerConfig` (owner's `mcp.servers`, `plugins`, `skills`, `permissions`, providers kept; owner's server named `watchtower-workbench` replaced by ours; JSONC comments parsed; unparseable owner file → our keys only + one terminal line; the owner's file bytes unchanged; the copy is mode `0600`), `TestOpenCodeTwoSessionsSameFolder`.
**Race:** per-session files — the launcher is the single writer of the config and plugin (`sessionstart` or `launch-args`, both through the one `PrepareSession`; temp + rename per file, the last rename wins with the same content), the plugin the single writer of `events.jsonl` (append only; `PrepareSession` never writes, truncates or moves it), OpenCode only reads; state on the row — last event wins by `agent_state_at` (hook writes), `agent_session_id` only when empty; the owner's global config — read once per launch, never written (the symlinked entries stay the owner's and OpenCode's to write); an owner edit made during a session applies on the next launch (stated in the guide); `events.jsonl` — the plugin is its only writer (append), S4 only reads.

- [ ] **Step 1:** write the Go tests above and `plugin_test.ts` (a fake `watchtower` script records argv/stdin; events from the `L0-2-plugin-events.jsonl` golden: `session.execution.started|succeeded|failed`, `permission.asked`, `permission.replied`, `session.tool.called` with a `subagent` tool, the `synthetic` background result; hooks `tool.execute.before` (throw on guard exit code 2 / JSON deny), `tool.execute.after`; the `hello` call at setup); run → FAIL.
- [ ] **Step 2:** implement the plugin: each event → `<hook binary> workbench hook --agent opencode <generic event>` with the JSON on stdin, mapping setup → `session-state` (`hello`, the Watchman heartbeat), `session.execution.started`→`session-state` working, `permission.asked`→`session-state` approval, `permission.replied`→`session-state`, `tool.execute.before`→`watchman-guard` (5 s, throw on deny) and `ask-guard-pre-tool-use`, `session.execution.succeeded|failed` with no running child (P13) →`ask-guard-stop` (on block: `ctx.session.prompt({sessionID, text: reason})`, L0-13); with a running child → `session-state` working only. Every durable event (`durable.seq` present) of its own session is appended to `events.jsonl`. Errors are swallowed, logged once per session.
  - **Implementation amendment 2026-12-21:** no `permission-wait` process (the wait is a state, P4 keeps the answer channel off); no `outside-touch` (declared v1 gap, as Codex); no separate `check` (`ask-guard-stop` runs the drift check too, `cmd/workbench_codex_stop.go`). The Go stop handler writes the row's waiting state once the stop passes; the plugin sends `session-state` idle only after an interrupted or deleted turn (no guard runs), when `ask-guard-stop` did not complete (not started, stopped at its limit, a non-zero exit other than 2), and when the re-prompt after a block fails: never after a block, unless the re-prompt fails and no new turn or permission wait has started meanwhile.
- [ ] **Step 3:** implement `PrepareSession` (`opencode.json` = owner's config + `mcp.servers.watchtower-workbench = {type:"local", command:[…]}` + `plugins` += the plugin dir + `skills` += the owner's global skill dir and Watchtower's; env `OPENCODE_CONFIG_DIR=<session dir>/opencode`, `WATCHTOWER_SESSION_ID`), `Normalize`, sessionstart call, `launch-args` env path, Watchman arm refusal (`watchman arm` and the Desktop toggle show "OpenCode can't enforce Watchman's limits" when applicable). *As landed (2026-12-21):* `skills` += the start folder's `.claude/skills` and `.agents/skills` when present (Watchtower's `<workspace>/skills` holds flat files OpenCode cannot load); the env reaches the CLI as `WATCHTOWER_LAUNCH_EXPORTS`, evaluated after the login profile on both launch paths.
- [ ] **Step 4:** CI bun step; WATCHMAN-05 allow-list and inventory text.
- [ ] **Step 5:** `go test ./internal/harness/opencode ./internal/sessionstart ./internal/devpack ./internal/watchman ./cmd -run 'Hook|PrepareSession|LaunchArgs'` + `make test-swift FILTER='TerminalCenterStartDecisionTests|TerminalLaunchCodexTests|WorkbenchCLITests'` + `make lint-swift` + guard suites; commit `feat(opencode): per-session plugin and hooks`.

---

### Task S3: Launch recipe and resume

**Files:** Modify `internal/harness/opencode/module.go` (launch recipe in the registry row: `opencode --standalone -s {session_id} -p {brief}` (no model flag: P10, `session.model_picker: false`), `launch_via_cli: true`), `session_test.go`; conformance fixtures `internal/harness/opencode/testdata/conformance/session/`.

**Interfaces:** Produces `module.LaunchRecipe() harness.LaunchRecipe`; `module.MintSessionID() string` — `ses_` + 26 random base62 characters.

**Depends on:** S2. **Guards touched:** `TestLLMTRANSPORT01_SessionHarnessComplete` (launch/not-found/wire part), conformance session cells (with S7). **Failure tests:** binary missing → not-found (start refused, row not created), in S3 `TestStartWithoutOpenCodeMakesNothing` (`internal/sessionstart`); host closed mid-session → reattach, in S3 `TestOpenCodeReopenKeepsTheLiveRun` (`internal/sessionstart`) and `TestAnOpenKeepsAHostedRunAndItsState` (`cmd`) (the TUI keeps running in its PTY host and a later open finds that run; the state in between is written by the hook command run with the launcher's config, not from the run's own environment, where a hook reads the default config: #3558); restart → `TestOpenCodeResumeArgv` (`-s` with the same id, never a new id); `TestOpenCodeMintedIDAccepted` (`^ses_[0-9A-Za-z]{26}$`, 1000 mints unique). **Race:** `agent_session_id` pre-minted by the launcher, the hook writes it only when empty; `kind` insert-only.

- [ ] Step 1: `TestOpenCodeLaunchRecipe` (argv exactly `--standalone -s ses_… -p <brief>`; no model argument ever; brief with newlines and quotes passed as one argv element), `TestOpenCodeResumeArgv`, `TestOpenCodeMintedIDAccepted`; run → FAIL.
- [ ] Step 2: implement; `agents --json` row regenerated (`make gen-agents`), Kit copy byte-equal.
- [ ] Step 3: not-found and reattach as `internal/sessionstart` tests (the conformance session row and its cells come with S7); guard suites; commit `feat(opencode): launch and resume`.

---

### Task S4: Feed reader over the plugin's event log

**Files:**
- Modify: `internal/harness/facets.go` — add optional `type FeedReader interface { ReadConversation(ctx context.Context, sessionID string, cursor string) (entries []sessionfeed.Entry, next string, err error) }` (or the equivalent host-side type if `facets.go` must not import `sessionfeed` — then the interface lives in `internal/sessionfeed` as `PulledFeed`, found through the registry like `sessionfeed.Rollouts`); `internal/sessionfeed` — a module with the method is read on signal and on workchat open, a module without keeps today's file path
- Create: `internal/harness/opencode/feed.go` (tail `events.jsonl` from a byte offset; `durable.seq` cursor; export fallback), `feed_test.go`, `testdata/conformance/feed/`
- Modify: `internal/harness/conformance/feed_cells.go` — a cell per new method (`ReadConversation`: first read, cursor resume by `{offset, seq}`, partial line, seq gap → re-read); claude/codex/ollama rows resolved as today
- Modify: `internal/llmusage/leaves_test.go` (`session export` in `knownNonLLMExec`)

**Interfaces:** Consumes `events.jsonl` (S2; watched like Claude's transcript file). Produces `FeedReader` (or `sessionfeed.PulledFeed`), cursor = `{offset, seq}` of the last mapped line.

**Depends on:** S3; P11 approved. **Guards touched:** conformance feed cells (truncated, unknown record, format mismatch), FEED-01..05 untouched (codex-specific). **Failure tests:** `TestOpenCodeFeedPartialLine` half-written last line (host closed mid-append) → not mapped until complete; `TestOpenCodeFeedLogTruncatedMarker` → the session switches to export; `TestOpenCodeSessionModelFromLog` (`SessionModel` = the last `session.step.started.model`); `TestOpenCodeFeedSeqGapRereads`: `seq` gap, log missing or truncated below the cursor → one export re-read (`session export --standalone`, 15 s; fake binary) that rebuilds the feed; export fails / hangs (cancelled context) → last good entries kept + one "couldn't read OpenCode's transcript" entry; unknown schema → one "unsupported format" entry; host closed / restart → `TestOpenCodeFeedCursorResume` (cursor from the stored `{offset, seq}`: the reader seeks to `offset`, checks the line there carries `seq`, maps only later lines; nothing duplicated, nothing skipped; case "resume after PrepareSession" runs S2's prepare over the same dir first and asserts no export call; a stored offset past the file end or a `seq` mismatch → one export re-read); two signals at once → `TestOpenCodeFeedSingleFlight`; subagents → child sessions become subagent markers (L0-12); Review Focus `TestOpenCodeFeedLargeLogMapsOnlyNew`. **Race:** `events.jsonl` — the plugin appends, the reader only reads (partial line tolerated); feed cache per session — single flight, a signal during a run schedules exactly one more run, an export rebuild replaces the cache atomically and wins over a tail run started before it.

- [ ] Step 1: tests above over a log built from `L0-2-plugin-events.jsonl` and the L0-5 export goldens (redacted); run → FAIL.
- [ ] Step 2: facet method + host wiring (no behaviour change for claude/codex: their conformance rows byte-identical), then the reader: `session.inbox.enqueued` → owner, `session.text.ended` → agent, `session.tool.called`/`success`/`failed` → tool, `subagent` tool → subagent marker, `synthetic` → system line; the export fallback a streaming `json.Decoder` with the same mapping; 500 ms debounce via an injected clock.
- [ ] Step 3: guard suites + `go test ./internal/sessionfeed ./internal/harness/conformance`; commit `feat(opencode): event-log feed`.

---

### Task S5: Typing into the terminal

**Files:** Modify `internal/harness/opencode/module.go` (`ComposerNewline`, `ComposerExactBackspace`, registry row `session.input` profile from L0-6), conformance composer fixtures.

**Depends on:** S4; L0-6. **Guards touched:** conformance composer cells, `send_to_session` prompt-detection tests in `internal/sessionline` for the `opencode` row. **Failure tests:** input while working (L0-6 behaviour: queued or refused → conformance cell asserts the declared one); restart mid-typing → the composer profile is data, nothing persisted. **Race:** n/a (no shared data).

- [ ] Step 1: conformance composer cells for `opencode` with the L0-6 profile → FAIL; Step 2: implement; Step 3: `go test ./internal/sessionline ./internal/harness/...`; commit `feat(opencode): composer profile`.

---

### Task S6: Coach and skills

**Files:**
- Modify: `internal/harness/facets.go` — optional `type SkillDirs interface { SkillDirs(e Env, folder string) (repo, user string) }` (spec: "the skill destinations of Coach"); `internal/harness/opencode/coach.go` (`InstructionFiles` = `AGENTS.md`; `CoachDestinations` with the neutral pairs `instructions_repo`, `instructions_user` = `~/.config/opencode/AGENTS.md`, `skill_repo`, `skill_user` per L0-14); `internal/tuning/tools_skills.go` `skillKinds["opencode"]`

**Depends on:** S5; L0-14. **Guards touched:** `TestCOACH01_DestinationsAreNeverRepoFiles` (neutral destinations only, never a new name), `TestSkillKinds_EveryAgent`, `TestCoachToolSurfaceUnchanged`. **Failure tests:** coach write fails part-way → the coach writer's existing atomic write (test asserts the file is either old or new); same proposal applied for Codex then OpenCode → `TestCoachSharedInstructionsFileOnce` (one block per proposal id in a shared `AGENTS.md`). **Race:** `AGENTS.md` — one coach writer per path, block-marked by proposal id; the owner's text outside the markers is never touched.

- [ ] Step 1: tests → FAIL; Step 2: implement; Step 3: `go test ./internal/coach ./internal/tuning ./internal/harness/...`; commit `feat(opencode): coach and skills`.

---

### Task S7: Session rows in the conformance and transport suites

**Files:** Modify `internal/transporttest` session rows + golden, `internal/harness/conformance` `opencode` fixtures dir.

**Depends on:** S6. **Guards touched:** `TestTransportSuite_SessionCapsMatchAgentKind`, `_EveryCellResolved`, conformance self-test "undeclared gap fails". **Failure tests:** every declared gap (P4 phone permission answer, ask guard mechanism) carries its reason; an undeclared one fails the self-test. **Race:** n/a.

- [ ] Step 1: add rows; `go test ./internal/transporttest -update`; Step 2: `git diff` of the golden touches only `opencode` lines (script check in the step: `git diff -U0 -- internal/transporttest/testdata | grep '^[-+]' | grep -v opencode` prints nothing); commit `test(opencode): session suite rows`.

---

### Task A1: Analytics importer

**Files:**
- Create: `internal/agentlogdb/migrations/00008_agent_log_cursors.sql` (`CREATE TABLE agent_log_cursors(agent TEXT NOT NULL, session_id TEXT NOT NULL, folder_path TEXT NOT NULL, last_message_id TEXT NOT NULL, imported_at TEXT NOT NULL, idle_at TEXT NOT NULL, waiting_at TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY (agent, session_id, folder_path))`; Down drops it), `internal/harness/opencode/analytics.go`, `analytics_test.go`
- Modify: `internal/agentlog/puller.go` — optional `type AnalyticsPuller interface { SessionsToImport(rows, cursors, now, live) []ImportCandidate; Import(ctx, ImportRequest) (*ImportResult, error) }` (not in `facets.go`: its types would make an import cycle); `internal/agentlog/scan.go` (`Scan` asks each module with the methods, so the daemon phase and `watchtower agents scan` share it; both only pass the environment and the live rows); capability row `analytics: true` (`make gen-agents`); `internal/agentlogdb` schema tests; `internal/harness/conformance/analytics_cells.go` — a cell per new method: `SessionsToImport` (idle newer than the cursor → candidate; not idle or older → not), `Import` (golden rows, cursor advances, a re-run with the returned cursor imports nothing, export failure → error and the cursor unchanged); claude/codex/ollama (no method) resolve as "file path, unchanged" — the cells run for every module with the method, so a later harness inherits them

**Depends on:** S7 (and S4's export mapping); L0-5. **Guards touched:** `TestLLMTRANSPORT01_SessionHarnessComplete` (turns green here), the new conformance analytics cells, agentlogdb migration tests, AGENTLOG-01..06 untouched. **Failure tests:** crash between export and commit → `TestOpenCodeAnalyticsImportIdempotent` (rows + cursor in one transaction, rows keyed by (session, message id); re-run imports nothing twice); restart → candidates recomputed from `terminal_sessions` and the agent session ledger (`kind = 'opencode'`; idle, closed, crashed, relaunched or replaced later than the cursor's `idle_at`) — `TestOpenCodeAnalyticsCursorAfterIdle`; export fails → the session stays a candidate, the phase continues with the next one; `TestOpenCodeAnalyticsGolden` over the redacted export. **Race:** `agent_log_cursors` and agentlog rows — the daemon's analytics phase and the manual `watchtower agents scan`; a compare-and-set of the cursor's `revision` in the rows' transaction, the loser writes nothing.

- [ ] Step 1: tests → FAIL; Step 2: migration + facet + importer + daemon wiring + caps flip; Step 3: `go test ./internal/agentlogdb ./internal/daemon -run AgentAnalytics ./internal/harness/...`; commit `feat(opencode): analytics importer`.

---

### Task A2: Session report and coach signals

**Files:** Modify `internal/agentreport/build.go`, `cmd/agents.go`, `cmd/coach.go` (`--agent` validation and text from the registry), session report golden with an OpenCode session.

**Depends on:** A1. **Guards touched:** `cmd/agents_test.go`, `cmd/coach_test.go` (text from the registry list, no relaxed assertion). **Failure tests:** a session with no imported rows → report says "no imported data", not an error; unknown agent id → refused as today. **Race:** read-only over agentlog.

- [ ] Step 1: golden + `--agent opencode` tests → FAIL; Step 2: implement; Step 3: `go test ./internal/agentreport ./cmd -run 'Agents|Coach'`; commit.

---

### Task Q1: No plan limits, never a fallback peer

**Files:** Modify conformance plan-usage fixtures for `opencode` (`unsupported` + reason), `internal/harness/fallback_test.go` (`TestFallbackDefaultPairOnly` with `opencode` registered).

**Depends on:** S1 (may run any time after it). **Guards touched:** `TestFallbackDefaultPairOnly`, conformance plan-usage cell. **Failure tests:** quota exhaustion on Claude with OpenCode registered and signed in → fallback still Codex only. **Race:** n/a.

- [ ] Step 1: tests → FAIL (or already PASS with the row missing → add the row); Step 2: fixtures; commit `test(opencode): no plan limits, no fallback peer`.

---

### Task K1: `acpkit` process and handshake

**Files:** Create `internal/harness/acpkit/process.go`, `session.go`, `process_test.go`; `go.mod`/`go.sum` (`github.com/coder/acp-go-sdk` exact pin); `internal/hub/bgai_boundary_test.go` already bans `internal/harness/...` (verify `acpkit` is covered).

**Interfaces:**
- Produces: `acpkit.Spec{Argv []string; Env []string; Dir string; MCPServers []MCPServer; Gate PermissionGate; Grace time.Duration}`; `acpkit.Start(ctx context.Context, s Spec) (*Conn, error)` (spawn in its own process group, `initialize` protocol 1 with client fs and terminal declined, `authenticate` never called: sign-in is the module's `AuthStatus` pre-check before `Start` (P15), so `Spec` has no auth field); `(*Conn).NewSession(ctx, cwd string, mcp []MCPServer, opts map[string]string) (*Session, error)` (http MCP only when advertised); `(*Conn).Close() error` (process-group kill, waits).

**Depends on:** S1 (module id only). **Guards touched:** `TestBGAI02_HarnessModulesAreBanned`, `TestBGAI01_EveryDaemonSpawnSetsOrigin`. **Failure tests:** parent exits → `TestACPKitKillsGrandchild` (fake agent spawns a child; after `Close`/context cancel both are gone; the exit path kills the group); protocol other than 1 or bad JSON-RPC → `TestACPKitBadProtocol` (typed `transport` with the raw text, no retry); spawn fails → error, no zombie. **Race:** one `Conn` per process; a `Conn` is not shared across chats.

- [ ] Steps: tests (against K4's fake agent — K1 starts the fake as a minimal test-binary helper mode `ACPKIT_FAKE_AGENT=<scenario>` that K4 grows) → FAIL; implement; `go test ./internal/harness/acpkit -race`; commit `feat(acpkit): process and handshake`.

---

### Task K2: `acpkit` updates → stream

**Files:** Create `internal/harness/acpkit/updates.go`, `updates_test.go`.

**Interfaces:** Produces `(*Session).Prompt(ctx, blocks []ContentBlock, out chan<- ai.StreamChunk) (Result, error)` mapping `agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `usage_update` → `ai.StreamChunk`; `Result{StopReason string; Meta json.RawMessage}`; JSON-RPC errors returned raw as `*acpkit.RPCError{Code int; Message string; Data json.RawMessage}` for the module to type. `usage_update`'s `_meta` is passed through untouched (the kit never invents usage).

**Depends on:** K1. **Failure tests:** crash mid-turn → `TestACPKitCrashMidTurn` (turn ends `transport_crashed`; next call starts a new process + `session/new`); hang → `TestACPKitHangCancels` (caller's deadline → `session/cancel`, then process-group kill after `Grace`; test drives cancel, no wall clock); unknown update kind → ignored and counted, not fatal. **Race:** one prompt in flight per session; a second `Prompt` while one runs returns `ErrBusy` (mid-turn input goes through steering, L1).

- [ ] Steps: tests → FAIL; implement; `go test ./internal/harness/acpkit -race`; commit.

---

### Task K3: `acpkit` permissions

**Files:** Create `internal/harness/acpkit/permissions.go`, `permissions_test.go`.

**Interfaces:** Consumes the chat's per-tool-call gate (the same one Claude's chat uses): `type PermissionGate interface { Decide(ctx, req PermissionRequest) (allow bool, err error) }`. `session/request_permission` → gate; no gate → reject; gate error or ctx cancel → reject.

**Depends on:** K2; L0-9. **Failure tests:** `TestACPKitPermissionNoGateRejects`; gate times out → reject; host (chat) closed while a request is pending → reject + session cancelled. **Race:** one pending request per tool call id; a duplicate id is answered once.

- [ ] Steps: tests → FAIL; implement; commit.

---

### Task K4: Fake ACP agent and kit conformance

**Files:** Create `internal/harness/acpkit/acpkittest/fakeagent.go` (`func Main(scenario string)`; scenarios: text, tools, permission, usage, crash, hang, bad JSON, grandchild), `acpkittest/run.go` (`func Command(t *testing.T, scenario string) []string` — re-executes the test binary in helper mode; reaped by process group in `t.Cleanup`); conformance LLM cells run the kit through it.

**Depends on:** K3. **Failure tests:** each scenario has its cell; the helper's own self-test asserts no process survives the test (`pgrep` of the helper's group is empty in `t.Cleanup`). **Race:** n/a.

- [ ] Steps: move K1–K3's inline helper into `acpkittest`; add cells; `go test ./internal/harness/acpkit/... ./internal/harness/conformance -race`; commit `test(acpkit): fake ACP agent`.

---

### Task L1: OpenCode LLM facet

**Files:** Create `internal/harness/opencode/llm.go` (ACP argv `opencode acp`, model/effort as `session/new` config options `provider/model#variant`, tiers from the owner's Settings fields, default = OpenCode's own configured model), `models.go` (`opencode models` parser, L0-10), `failure.go` (`ClassifyFailure` per P15's mapping, over the L0-1 goldens), `usage.go` (`_meta` → usage + cost), tests; isolation: no MCP servers, no gate; `opencode acp` loads the global config dir (L0-8), so it starts with `OPENCODE_CONFIG_DIR` = a private dir whose `opencode.json` denies every action on every resource (P14 as amended; an ungated chat with Watchtower's MCP server allows `watchtower_*` behind that), turns the title agent off and has no MCP/plugins (since #3624 also the providers of the owner's global config, without keys); a tool used all the same kills the process group and fails the call typed `capability`; the process group is killed on close (the `serve --stdio` grandchild outlives its parent). Modify `internal/llmusage/leaves_test.go` (`opencode models`).

**Interfaces:** Consumes `acpkit.Start/NewSession/Prompt`. Produces the module's `LLM` facet: `ClassifyFailure(err error) providers.Failure`, `Models(ctx, e) ([]providers.Model, error)`, the transport constructor `NewTransport(cfg) (ai.Transport, error)` used by L2.

**Depends on:** K4; P14/P15 approved. **Guards touched:** conformance LLM cells for `opencode`, `TestLLMUSAGE01_LeavesRecord`. **Failure tests:** `TestOpenCodeClassifyFailure` (goldens: `-32000`/`provider.auth` → `auth`, `provider.free-limit` → `quota`, unknown model `-32602` → unknown model; documented types `provider.quota|go-limit|budget-limit|model-budget-limit` → `quota`, `provider.rate-limit` → `rate_limit`, `provider.timeout`/`provider.transport` → overload/transport; crash → `transport_crashed`, unknown text → `unknown` with the raw message); `TestOpenCodeLLMSignedOutRefusesAuth` (P15: `AuthStatus` `[]` at the first call → typed `auth`, the fake never sees `acp`), conformance "signed out → auth" and "bad key → auth"; `TestOpenCodeIsolatedBatchRefusesTools`; Review Focus `TestOpenCodeLLMBinaryMissing`; restart → one process per chat, a crashed one is replaced on the next call (K2). **Race:** usage ledger — one row per turn written by this path only.

- [ ] Steps: tests → FAIL; implement; `go test ./internal/harness/opencode ./internal/harness/conformance`; commit `feat(opencode): LLM transport over ACP`.

---

### Task L2: Provider registry, caps, wiring, policy, consent

**Files:** Modify `internal/providers` (registry row + `Subscription` four fields + consent copy), caps row, `internal/providers/transport` constructors, `cmd/transport_wiring.go`, `internal/config/ai_routing.go` (`KnownAIProvider`), `internal/diagnostics` (`ProviderOpenCode`), `.github/ISSUE_TEMPLATE/bug_report.yml`, `internal/policy/testdata/policy_cases.json` (allowed, denied, mixed), `internal/aiconsent/testdata/consent_text.json`, `docs/mdm/keys.json` (`-update`), `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json` (`-update`).

**As built.** The provider row, the capability row, the factory and cmd's wiring come from the module (`harness.ProviderRow`, `llmclient.Builder`, generated `module_rows.json`): HARNESS-03 forbids hand-written rows and a `ProviderOpenCode` constant.

**From L1's review.** (1) The edit's diff/content reaches the approval gate in `acpkit.PermissionRequest.ToolCall`, and `opencode.Approval` leaves it out, because neither `chat.BuiltinCall` nor `ai.StreamGate` has a field for it: when the gate is wired, give the card one, or show the owner that the change itself is not shown. (2) `Client.SetChildEnv` does not reach `AuthStatus`: the sign-in is checked in the process's own environment, so the wiring must not pass a child environment with other provider keys.

**Depends on:** L1. **Guards touched:** `TestLLMTRANSPORT01_LLMHarnessComplete`, `_CapsTableMatchesRegistry`, `_ConstructorsCoverRegistry`, `_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors`, `TestRegistry_SubscriptionRowsComplete`, `TestCapabilities_TableMatchesSpec`/`_OneProviderSet`, `TestCaps_ChatGateOnlyClaude` (`opencode` false in L2: no capture proves the wildcard `ask`, and the gate's caller is not wired), `TestCaps_ConnectColumn`, `TestDiagnostics_ProviderNamesPinned`, `TestDiagnostics_FormOptions`, `TestAIModels_JSONShape` (`Len 4`), `TestAIModels_JSONCarriesCapabilities`, `TestPolicy02_SharedFixture` + Swift `ManagedPolicyTests`, `TestPolicyKeys_JSONEqualsDocsFile`, `TestAIBackground_ConsentTextSharedGolden` + Swift `BackgroundAIConsentTests`, Swift `ProviderCatalogRegistryTests`, `AIProviderTests`, `ProviderCapabilitiesTests`. **Failure tests:** policy forbids `opencode` → the provider is not offered and a configured `ai.provider: opencode` falls to the policy's rule (shared fixture case); older app reading an `opencode` row → "unknown", never run on Claude (`TestHARNESS02_UnknownIDNeverFallsBack`, `AgentRegistryUnknownTests` fixtures gain the row). **Race:** `config.yaml` keys — config writer lock, last write wins.

- [ ] Steps: rows + `-update` runs; `git diff` of every regenerated golden touches only `opencode` lines; `go test ./internal/providers/... ./internal/policy ./internal/aiconsent ./internal/diagnostics ./cmd -run 'AIModels|Diagnostics|Wiring|PolicyKeys'` + `make test-swift FILTER='ManagedPolicyTests|BackgroundAIConsentTests|ProviderCatalogRegistryTests|AIProviderTests|ProviderCapabilitiesTests'`; commit `feat(opencode): provider row and policy`.

---

### Task L3: Transport-suite LLM rows

**Files:** Modify `internal/transporttest` LLM rows + golden. The turn cap is `counted` since L2 (by message id and by the announcement of a tool), so the `turn-cap-*` cells must pass, not be declared. Remaining limit: tools of one message announced one by one, each behind the return of the last, count as a turn each (stopped early); a tool that never returned leaves later turns without a message id uncounted; the open capture "one message with several tools" (#3621) settles whether OpenCode does that.

**Depends on:** L2. **Guards touched:** `TestTransportSuite_LLMCapsMatchProviders`, `_EveryCellResolved`, `TestTransportSuite` golden (Claude/Codex/Ollama rows byte-identical). **Failure tests:** every declared LLM gap carries its reason (PDFs if L0-1 shows no embedded context; isolation if L0-8 forces `unsupported`). **Race:** n/a.

- [ ] Steps: rows; `go test ./internal/transporttest -update`; golden diff limited to `opencode` (same grep check as S7); commit.

---

### Task U1: Onboarding grid and Settings pickers

**Files:**
- Modify: `WatchtowerDesktop/Sources/…/OnboardingAgentSection.swift` (two-column grid at ≥ 3 tiles, same columns and spacing as the goal cards; `HStack` kept at 2), `OnboardingAgentChoice.swift` (initial statuses from the registry list; caption from the registry list), `SystemSettings+Workbench.swift` (path field rule)
- Create: `WatchtowerCore/…/WorkbenchPathField.swift` — `enum WorkbenchPathField { static func shows(defaultAgent: String, preferredProvider: String, isLocalServer: Bool) -> Bool }` (Claude: never; Codex: only under a local AI server; any other: when it is not the preferred provider)
- Tests: `SystemSettingsWorkbenchPathTests` (`testClaudeNeverShows`, `testCodexShowsOnlyUnderLocalServer`, `testOpenCodeShowsWhenNotPreferred`, `testOpenCodeHiddenWhenPreferred`, `testOpenCodeShowsUnderLocalServer`), `OnboardingAgentChoiceTests` (four agents, preselect Claude when ready, only-OpenCode ready, `testOpenCodeSignedOutIsNotReady` — OpenCode installed and signed out (P15): the tile reads "Installed · not signed in", it is selected when it is the only installed agent, as for Claude, and Continue stays locked with the same sign-in hint as a signed-out Claude (P15 amendment, #3405) —, policy off, `testOpenCodeFailedTestIsCheckFailed`; helper gains an `opencode` status argument defaulting to "not installed"), same check in `OnboardingAgentProbesTests`, `OnboardingAgentPathConfigTests`, `OnboardingAgentCheckTests`; `OnboardingGoalsModelTests` case with `opencode` (second write fails → `ai.provider` unset, save-error scene); `DesignShotCatalog` scenes from the mockup list, including the signed-out scene ("Installed · not signed in", selected as the only installed agent, Continue locked) the approved mockup draws; `OnboardingAgentShotFixtures` `opencode` statuses; `LLMTransportGuardTests` scanned names + `opencode`

**Depends on:** S1, L2. **Guards touched:** the Swift tests above, `testOnboardingAgentShotsRender`, `LLMTransportGuardTests`. **Failure tests:** `AuthStatus` unknown → the connection test goes on and OpenCode's own answer decides: an answer → ready, a typed `auth` → "Installed · not signed in", any other failure → "Check failed" + Check again (`TestOpenCodeUnknownSignInIsNotRemembered`, `TestOpenCodeConnectionTestLeavesNothing`, `testOpenCodeFailedTestIsCheckFailed`); no workspace yet → the test runs in a throw-away folder (`TestAITestOpenCodeBeforeAWorkspace`); Continue's second write fails → today's rule (`ai.provider` last, stays unset); app closed mid-onboarding → nothing written until Continue (existing behaviour, asserted for a 3-tile state). **Race:** `workbench.default_agent` / `ai.provider` — config writer lock, last write wins.

- [ ] Step 1: tests → FAIL; Step 2: implement (no Swift line names OpenCode); Step 3: `make desktop-shots DESKTOP_SHOTS=docs/design/mockups/harness-opencode` (light + dark) replaces the HTML drawing; the two-tile scenes of `docs/design/mockups/onboarding-agent/` re-rendered and pixel-equal (D4); Step 4: `make test-swift FILTER='SystemSettingsWorkbenchPathTests|OnboardingAgent|OnboardingGoalsModelTests|DesignShots|LLMTransportGuardTests'` + `make lint-swift`; commit `feat(desktop): agent tiles grid and path rule`.

---

### Task U2: Docs

**Files:** Create `docs/features/opencode-harness.md` (+ line in `CLAUDE.md` Feature Notes, summary in `docs/features/README.md`); modify `docs/features/adding-a-harness.md` (lessons: a plugin as the signal source, export-based feed, pulled facet methods), `docs/guide/` pages for choosing the agent (per `docs/guide/WRITING.md`), `docs/inventory/` refs added in S2 (WATCHMAN-05).

**Depends on:** every other task. **Guards touched:** `go test ./docs/guide` (size cap), `TestInventoryGuardsResolveGo/Swift`. **Failure tests:** n/a. **Race:** n/a.

- [ ] Steps: write; `go test ./docs/guide ./internal/inventory`; commit `docs(opencode): feature note and guide`.

---

## Track gate (before merging `wt/harness-opencode` into `feature/harness-modules`)

- [ ] `TestLLMTRANSPORT01_SessionHarnessComplete` and `_LLMHarnessComplete` green.
- [ ] Full gate: `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (Kit wire values changed), `scripts/leak-check.sh`, and every job in `.github/workflows/*.yml` run locally by its own command (the new bun step included); a job that cannot run locally is named in the report.
- [ ] Review: Claude reviewer + `codex-review` on the track diff; findings triaged; then `git merge` into the umbrella locally and push the umbrella.
