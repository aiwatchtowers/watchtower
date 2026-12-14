# OpenCode harness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add OpenCode as the fourth harness module (`internal/harness/opencode`): a workbench session agent (live TUI + export-based feed) and an app-wide LLM transport over ACP through a new shared kit `internal/harness/acpkit`, with analytics, no plan limits, and OpenCode listed in Settings and onboarding.

**Architecture:** The module registers itself like `codex`/`claude`/`ollama` and implements the base, `SessionAgent`, `Feed`, `WorkbenchSetup`, `Coach`, `LLM` and `Analytics` facets; facets that phase 0 shipped thin get optional methods added additively (a module that does not implement them keeps today's file path). Live status, permission wait and the guards come from a per-session TypeScript plugin that forwards OpenCode events to `watchtower workbench hook --agent opencode <event>`. The LLM side speaks ACP through `acpkit`, which wraps `github.com/coder/acp-go-sdk`; Swift stays data-driven (zero lines that name OpenCode, except fixtures and frozen test lists).

**Tech Stack:** Go 1.26 (cgo SQLCipher), goose SQL migrations (main DB and `agentlog.db`), `github.com/coder/acp-go-sdk` (new, pinned exact), TypeScript plugin run by OpenCode's Bun (tested under `bun` in CI), SwiftUI/GRDB (WatchtowerDesktop, WatchtowerKit).

**Spec:** `docs/superpowers/specs/2026-12-13-opencode-harness-design.md` (target #2852; parent spec `docs/superpowers/specs/2026-12-13-harness-modules-design.md`, phase-0 plan `docs/superpowers/plans/2026-12-13-harness-modules-phase0.md`). Board target: #3013.

## Global Constraints

- **Phase 0 first.** No task from S1 on starts before phase-0 Tasks 3, 5–11 are merged into `feature/harness-modules` (today T10 #2977 and T11 #2978 are open). A list or branch phase 0 promised to make data that is still literal when a task starts blocks the plan; it is never worked around inside the OpenCode module (no migration, literal list or Swift branch done here in its place).
- **No change to Claude, Codex or Ollama** (spec D4, non-goals): their rows, prompts, routing, UI and goldens stay byte-identical; a golden diff outside `opencode` lines fails the task.
- **Harness code lives only in its module** (D5). Go: everything OpenCode-specific under `internal/harness/opencode` (and `acpkit` stays harness-neutral: no `opencode` string in it). Swift: zero lines that name OpenCode outside test fixtures and frozen lists.
- Registration: `_ "watchtower/internal/harness/opencode"` in `internal/harness/all/all.go` after `ollama`; `shownFirst` becomes `claude, codex, ollama, opencode`.
- Ids and names: harness id `opencode`, label `opencode`, display/product name `OpenCode`, tag `OpenCode`, wire agent `opencode`, docs `https://opencode.ai/docs/`, not-found reason `agent_not_found{kind:"opencode"}`, policy id `opencode`, consent row "OpenCode with the providers you signed in to".
- Caps: `Quota: false`, `AssistantConnectors: false`, no `SlackLive`/`PlanUsage` facet, `permission_answer: false` (P4), `analytics: false` until A1 flips it, `Usage` one of the `caps.go` values (`"none"`/`"totals"`/`"split"`) per L0-1, `CostReported` true only when L0-1 shows cost in `_meta`.
- Plan limits: none (D8). Fallback list stays exactly Claude ↔ Codex (P6).
- Feed source: `opencode session export <id>` JSON (P3), never OpenCode's internal SQLite; switch to `GET /api/session/{id}/message` only if L0-5 measures export p95 over 1 s, recorded in the spec before S4.
- Per-session files under `<workspace>/sessions/<row>/opencode/`: `opencode.json` and `plugins/watchtower.ts`, each temp-file-then-rename, plugin first, config last; nothing is written into the repo.
- Timeouts: `auth list` 5 s, `session export` 5 s, plugin's `watchman-guard` call 5 s, feed debounce 500 ms, plugin heartbeat for Watchman arming: a `session.status` within 60 s of launch.
- Pinned deps: `github.com/coder/acp-go-sdk` at an exact version (`go get …@vX.Y.Z`, no `latest`, no pseudo-version unless no tag exists — then the ledger records why); `oven-sh/setup-bun` pinned by commit SHA with a pinned bun version.
- Every live capture is redacted (no ids, emails, home paths, provider keys) and stamped with `opencode --version`; `TestOpenCodeGoldensRedacted` checks it.
- Tests that spawn processes (fake `opencode`, fake ACP agent, `bun`) kill their process group and wait in `t.Cleanup`, including on the timeout/cancel path; no wall-clock waits (contexts, fakes, test clocks).
- Inner loop per task: the touched packages' `go test`, `make lint-diff`; Swift tasks `make test-swift FILTER=…` + `make lint-swift`; Kit `make kit-test FILTER=…` when wire values change. Every task also runs the guard suites: `go test ./internal/harness/... ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`.
- Git flow: track branch `wt/harness-opencode` off `feature/harness-modules`. Each task runs in its own worktree on `wt/harness-opencode-<task>` off the track branch and merges into it locally (`git merge`) after its review. The track merges into the umbrella once, after the full gate (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every `.github/workflows/*.yml` job run locally). No GitHub PR per task, no CI wait.
- Docs and fixtures in English; no live-install data (public repo).

## Review Focus

1. **The owner's own global OpenCode config already has an MCP server named `watchtower-workbench`, or plugins of their own.** OpenCode merges global + per-run config; the session's entry must win for that name and the owner's plugins keep running — `TestOpenCodeSessionConfigOwnsWorkbenchMCPName` (S2).
2. **Two OpenCode sessions in the same repo folder at once.** Each session's plugin carries its own session id and row; hook calls of one never move the other's state — `TestOpenCodeTwoSessionsSameFolder` (S2).
3. **The app-minted session id does not fit what `-s` accepts** (e.g. OpenCode wants a `ses_` prefix). The minted id must satisfy L0-4's format or the start is refused with a reason, never launched with an id OpenCode silently replaces — `TestOpenCodeMintedIDAccepted` (S3).
4. **A long session (thousands of messages).** The feed reader decodes export as a stream and maps only messages after the cursor; memory and time grow with new messages, not with history — `TestOpenCodeFeedLargeExportMapsOnlyNew` (S4, relative scaling, no wall clock).
5. **Preferred provider = `opencode` while OpenCode is not installed.** Batch jobs and the chat fail typed `not_installed` (Settings → AI shows the install command), no retry loop, no fallback onto Claude/Codex unless the owner's fallback list says so — `TestOpenCodeLLMBinaryMissing` (L1).

## Tracks and dependencies

| Track | Tasks (in order) | Depends on |
|---|---|---|
| L0 | L0 live captures | none — the no-sign-in items start at once; the rest after the owner's `opencode auth login` |
| Session | S1 → S2 → S3 → S4 → S5 → S6 → S7 → A1 → A2 → Q1 | S1: phase 0 + L0-7, L0-11; then each task on the one before it and on the L0 items it names |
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

- [ ] **Step 1 (no sign-in):** capture L0-7 signed-out half, L0-11, L0-10, L0-14, and the sign-in-free parts of L0-3 (per-run config env), L0-4 (flags, `-s` format), L0-5 (export flags), L0-1/L0-9 (ACP `initialize`, `session/new`, a signed-out `session/prompt` → the `auth` error golden), L0-8 (does `acp` read a config/plugin dir). Run every probe with an isolated `HOME`/`XDG_*` under a scratch dir — the owner's `~/.config/opencode` and `~/.local/share/opencode` are never written.
- [ ] **Step 2 (owner sign-in):** one `ask_owner` (kind `question`, the full instruction inline: install check `opencode --version`, `opencode auth login`, pick any provider, confirm `opencode auth list` shows one entry). Meanwhile nothing waits on it.
- [ ] **Step 3 (signed in):** L0-1 (config options, `session/update` incl. `usage_update` and cost `_meta`, error shapes: quota/rate limit, overload, unknown model), L0-2 (plugin event payloads, lossless or not), L0-3 (MCP child inherits the launch env), L0-4 (brief delivery `--prompt` or typed, resume of a closed session), L0-5 (export schema; p50/p95 on a 200-message session; works while the TUI runs), L0-6 (composer submit/newline/backspace/input while working), L0-7 signed-in, L0-9 (`session/request_permission` shape, read-only folder rules), L0-12 (child-session ids in export), L0-13 (plugin can prompt its own session on `session.idle`), L0-2 bis (`tool.execute.before` can refuse a call by throwing).
- [ ] **Step 4: Write `TestOpenCodeGoldensRedacted`** — walks `testdata/` and fails on: `/Users/[^$]`, `/home/[a-z]`, an email pattern outside `example.com`, `sk-`/`ghp_`/`xox[bp]-` key prefixes, a Slack-id pattern; and on a capture file without a version stamp (`opencode v2.` line or `"opencode_version"` key).
- [ ] **Step 5:** update the spec's cells; for each capture that kills a promise, file a spec round (ask_owner review, `doc_type: spec`) before the affected task.
- [ ] **Step 6:** `go test ./internal/harness/opencode -run TestOpenCodeGoldensRedacted`, `scripts/leak-check.sh`; commit `test(opencode): L0 live captures`.

---

### Task S1: Module skeleton, registration, Setup

**Files:**
- Create: `internal/harness/opencode/module.go` (`ID`, `New`, `init` registering, `Info`, `Caps`), `setup.go` (`Binary`, `InstallRecipe`, `LoginArgv`, `AuthStatus`), `module_test.go`, `setup_test.go`, `testdata/fake-opencode/` (scripted fake binary, see Step 1)
- Modify: `internal/harness/all/all.go` (import + `shownFirst`), `internal/harness/all/all_test.go` (`displayOrder`); `agent_capabilities.json` + Kit copy (`make gen-agents`), `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`; `register_test.go` imports in agentlog, agentreport, coach, sessionagent, sessionfeed, sessionhost, sessionline, slacklive, tuning; `internal/transporttest/adapters_test.go`, `matrix_test.go`; `internal/hub/slices/sources/terminal_session_test.go` (`ids`); `internal/transporttest/guard_test.go` (`adapterDirs`, scanned names); `cmd/config_test.go`, `cmd/mcp_test.go` (text from the registry list); Kit frozen lists (`AgentSessionCapabilitiesTests`, `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen` — add `opencode`, keep old values); `internal/llmusage/leaves_test.go` `knownNonLLMExec` (version probe, `auth list`, login-shell PATH)

**Interfaces:**
- Produces: `opencode.ID harness.ID = "opencode"`; `opencode.New() harness.Harness`; `module.AuthStatus(ctx, e harness.Env) harness.AuthState`; fake binary helper `opencodetest.FakeBinary(t, script Script) (path string)` in `internal/harness/opencode/opencodetest` (scripted stdout/stderr/exit/hang per argv; reaped by process group) — reused by S3, S4, A1, L1.

**Depends on:** phase 0 merged; L0-7, L0-11. **Guards touched:** `TestAll_RegistersInDisplayOrder`, `TestSessionAgent_CapsFixtureMatchesAdapters`/`_AdaptersMatchAgentKindRegistry`/`_PhoneCapsMatchKitFixture`, `TestSessionPublishesItsPhoneCaps`, `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters`/`_BaselineOnlyShrinks`/`_CatchesANewNameCheck`, `TestConfigSet_DefaultAgentIsValidated`, `TestMCPWorkbenchMode_AgentFlagLabelsComments`, `TestLLMUSAGE01_LeavesRecord`, `TestGenAgentsUpToDate`, Kit capability/mirror tests, Swift `AgentKindRegistryTests`. `TestLLMTRANSPORT01_SessionHarnessComplete` turns red here and stays red on the track branch until A1 (expected; the track never merges red).
**Failure tests:** binary missing → `not_installed`; `auth list` hangs → 5 s context cancel → `unknown`, process group killed; non-zero exit → `unknown`; unknown JSON → `unknown` (never `signed_in` by guess). **Race:** config `agents.opencode.path` — existing config writer lock, last write wins.

- [ ] **Step 1: Re-check phase 0.** `git log feature/harness-modules` shows Tasks 3, 5–11 merged; `grep -rn '"codex"' WatchtowerDesktop/Sources | grep -v Generated` and the T11 guard report zero literal harness lists; `terminal_sessions.kind` and `agentlog` `agent` carry no CHECK. Any miss → stop, `blocked` with the missing task named.
- [ ] **Step 2: Write `TestOpenCodeAuthStatus`** (table over the fake binary): `{}`-equivalent "no integrations" output → `AuthSignedOut`; one integration → `AuthSignedIn`; two → `AuthSignedIn`; exit 1 → `AuthUnknown`; garbage → `AuthUnknown`; hang → `AuthUnknown` after the test's context is cancelled (no real 5 s wait: the test passes a pre-cancelled-after-start context through a fake clock-free cancel); binary absent → `AuthNotInstalled`. Assert the fake saw exactly `auth list --format json`, and that no credential field is read (the parser sees only the count). Write `TestOpenCodeModuleInfo` (every Global-Constraints name and cap value).
- [ ] **Step 3:** implement; `InstallRecipe` values from L0-11 (Homebrew, npm, script, `opencode upgrade`), `LoginArgv` `["auth","login"]`, `Binary`: `agents.opencode.path` when it names a file, else PATH, then the probe dirs.
- [ ] **Step 4:** registration line, `shownFirst`, every fixture/list above; `make gen-agents`; `go test ./internal/db -run TestKindValidator` style check that `validKind("opencode", id)` accepts with an id and refuses without one (AppSessionID).
- [ ] **Step 5:** run the guard suites + `make kit-test FILTER='AgentSessionCapabilitiesTests|WorkbenchMirrorFixtureTests'` + `make test-swift FILTER=AgentKindRegistryTests`; commit `feat(opencode): module skeleton and setup`.

---

### Task S2: Per-session plugin, config and hook normalisation

**Files:**
- Create: `internal/harness/opencode/plugin/watchtower.ts`, `plugin/plugin_test.ts`, `plugin.go` (`//go:embed plugin/watchtower.ts`, substitution, write), `prepare.go` (`PrepareSession`), `normalize.go`, `*_test.go`
- Modify: `internal/harness/facets.go` — add optional `type SessionPreparer interface { PrepareSession(ctx context.Context, s PrepareInput) (env []string, err error) }` with `PrepareInput{Workspace string; Row int64; SessionID string; Folder string; HookBinary string; MCPArgs []string; SkillDirs []string}`; `internal/sessionstart/launch.go` — call it through `harness.As[harness.SessionPreparer]` before the PTY starts, refuse the start on error; the Desktop start path: if `TerminalCenter` launches a PTY without Go `sessionstart`, the launch recipe gets `prepare: true` and the Desktop runs `watchtower workbench prepare-session --row N` (new CLI verb in `cmd/`, generic, no harness name) before the PTY
- Modify: `internal/devpack/workbench_watchman_guard_test.go` allow-list (+ `internal/harness/opencode/plugin.go`), `docs/inventory/watchman.md` WATCHMAN-05 text (spec-approved amendment); `internal/watchman` arm check (refuse without deny support or without a plugin heartbeat); `.github/workflows/ci.yml` `go-test` job: `oven-sh/setup-bun@<sha>` with a pinned bun version, `WATCHTOWER_REQUIRE_BUN=1`
- Fallback only (L0-3 says no per-run config env): `globalconfig.go` — merge own keys into `~/.config/opencode/opencode.json` under the config writer lock, gated by `WATCHTOWER_SESSION_ID` in the plugin

**Interfaces:**
- Consumes: S1 module; generic `workbench hook --agent <id> <event>` (phase-0 Task 6).
- Produces: `harness.SessionPreparer`; `module.Normalize(raw []byte) (harness.Event, error)`; plugin wire: one JSON object per hook call on stdin `{"event": "<opencode event>", "session_id": "...", "payload": {...}}`.

**Depends on:** S1; L0-2, L0-3, L0-13, L0-14. **Guards touched:** WATCHMAN-05 `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (allow-list only), WATCHMAN-01 (`opencode` case, or `TestWatchmanRefusesToArmOpenCodeWithoutDeny` if L0-2 says `tool.execute.before` cannot refuse), `TestHookUnknownAgent`, `TestLLMTRANSPORT01_SessionHarnessComplete` (devpack hook install part).
**Failure tests:**
- failure part-way: `TestOpenCodeSessionConfigAtomic` (write fails after the temp file → no `opencode.json`, start refused, no PTY), `TestOpenCodePluginInstalled` (bytes = embedded source with binary path and session id substituted; plugin written before config; failed plugin write refuses the start).
- host closed between plugin and config: a plugin with no config is left; `TestOpenCodePluginInstalled` case "orphan plugin" asserts a relaunch rewrites both and `TestOpenCodeSessionConfigCleanup` asserts the folder goes with the session's cleanup.
- restart: relaunch rewrites both files (temp + rename) with the same session id.
- plugin dead: `TestOpenCodeStaleWithoutPluginEvents` (no hook calls → status `unknown` after the stale window, driven by a test clock), `TestWatchmanRefusesToArmOpenCodeWithoutPlugin`.
- hook command fails: `plugin_test.ts` (binary missing → logs once per session, the turn is not blocked) run by `TestOpenCodePluginScript` (bun/node when present; `WATCHTOWER_REQUIRE_BUN=1` → fail instead of skip).
- lossy events: `TestOpenCodeNormalizeOutOfOrder` (idle before working, duplicate idle, permission.replied without asked).
- ask guard re-prompt fails: `TestOpenCodeAskGuardRepromptFails` (turn ends unguarded; decision logged with the session id).
- Review Focus: `TestOpenCodeSessionConfigOwnsWorkbenchMCPName`, `TestOpenCodeTwoSessionsSameFolder`.
- fallback only: `TestOpenCodeGlobalConfigMerge` (foreign keys kept; parse error → untouched, folder reported as needing repair).
**Race:** per-session files — the launcher is the single writer, OpenCode only reads; state on the row — last event wins by `agent_state_at` (hook writes), `agent_session_id` only when empty; fallback global file — integrate re-reads under the config writer lock and writes only its own keys, the owner's and OpenCode's keys win for everything else.

- [ ] **Step 1:** write the Go tests above and `plugin_test.ts` (a fake `watchtower` script records argv/stdin; events `session.status`, `session.idle`, `permission.asked`, `permission.replied`, `tool.execute.before` (deny on guard exit code 2 / JSON deny), `tool.execute.after`); run → FAIL.
- [ ] **Step 2:** implement the plugin: each event → `<hook binary> workbench hook --agent opencode <generic event>` with the JSON on stdin, mapping `session.status`→`session-state`, `permission.asked`→`permission-wait`, `permission.replied`→`session-state`, `tool.execute.before`→`watchman-guard` (5 s, throw on deny) and `ask-guard-pre-tool-use`, `tool.execute.after`→`outside-touch` + a feed signal, `session.idle`→`session-state` + `ask-guard-stop` (on block: send the reason back via the SDK client, L0-13) + `check`. Errors are swallowed, logged once per session.
- [ ] **Step 3:** implement `PrepareSession` (MCP entry named `watchtower-workbench` with the session's args, the plugin path, skill dirs; env from L0-3), `Normalize`, sessionstart call, Desktop `prepare` path, Watchman arm refusal (`watchman arm` and the Desktop toggle show "OpenCode can't enforce Watchman's limits" when applicable).
- [ ] **Step 4:** CI bun step; WATCHMAN-05 allow-list and inventory text.
- [ ] **Step 5:** `go test ./internal/harness/opencode ./internal/sessionstart ./internal/devpack ./internal/watchman ./cmd -run 'Hook|PrepareSession'` + guard suites; commit `feat(opencode): per-session plugin and hooks`.

---

### Task S3: Launch recipe and resume

**Files:** Modify `internal/harness/opencode/module.go` (launch recipe in the registry row: `opencode -s {session_id} [-m {model}]`, brief per L0-4, `prepare: true` when S2 added it), `session_test.go`; conformance fixtures `internal/harness/opencode/testdata/conformance/session/`.

**Interfaces:** Produces `module.LaunchRecipe() harness.LaunchRecipe`; `module.MintSessionID() string` (format from L0-4).

**Depends on:** S2; L0-4. **Guards touched:** `TestLLMTRANSPORT01_SessionHarnessComplete` (launch/not-found/wire part), conformance session cells. **Failure tests:** binary missing → conformance "not-found" (start refused, row not created); host closed mid-session → conformance "reattach" for `opencode` (the TUI keeps running in its PTY host; hook calls made while the app is closed still write through the CLI); restart → `TestOpenCodeResumeArgv` (`-s` with the same id, never a new id); Review Focus `TestOpenCodeMintedIDAccepted`. **Race:** `agent_session_id` pre-minted by the launcher, the hook writes it only when empty; `kind` insert-only.

- [ ] Step 1: `TestOpenCodeLaunchRecipe` (argv with and without model, `-m provider/model#variant` verbatim, brief delivered per L0-4: `--prompt <brief>` or a `type_after_ready` step), `TestOpenCodeResumeArgv`, `TestOpenCodeMintedIDAccepted`; run → FAIL.
- [ ] Step 2: implement; `agents --json` row regenerated (`make gen-agents`), Kit copy byte-equal.
- [ ] Step 3: conformance session cells (not-found, reattach) for `opencode`; guard suites; commit `feat(opencode): launch and resume`.

---

### Task S4: Feed reader over `session export`

**Files:**
- Modify: `internal/harness/facets.go` — add optional `type FeedReader interface { ReadConversation(ctx context.Context, sessionID string, cursor string) (entries []sessionfeed.Entry, next string, err error) }` (or the equivalent host-side type if `facets.go` must not import `sessionfeed` — then the interface lives in `internal/sessionfeed` as `PulledFeed`, found through the registry like `sessionfeed.Rollouts`); `internal/sessionfeed` — a module with the method is read on signal and on workchat open, a module without keeps today's file path
- Create: `internal/harness/opencode/feed.go`, `feed_test.go`, `testdata/conformance/feed/`
- Modify: `internal/harness/conformance/feed_cells.go` — a cell per new method; claude/codex/ollama rows resolved as today
- Modify: `internal/llmusage/leaves_test.go` (`session export` in `knownNonLLMExec`)

**Interfaces:** Consumes the plugin's `tool.execute.after` / `session.idle` signals (S2) → `sessionfeed` re-read. Produces `FeedReader` (or `sessionfeed.PulledFeed`), cursor = last message id.

**Depends on:** S3; L0-5, L0-12; P3 choice recorded in the spec. **Guards touched:** conformance feed cells (truncated, unknown record, format mismatch), FEED-01..05 untouched (codex-specific). **Failure tests:** export fails / 5 s timeout (fake binary hang + cancelled context) → last good entries kept + one "couldn't read OpenCode's transcript" entry; unknown schema → one "unsupported format" entry; host closed / restart → `TestOpenCodeFeedCursorResume` (cursor from the stored last message id; nothing duplicated, nothing skipped); two signals at once → `TestOpenCodeFeedSingleFlight`; subagents → child sessions become subagent markers (L0-12); Review Focus `TestOpenCodeFeedLargeExportMapsOnlyNew`. **Race:** feed cache per session — single flight, a signal during a run schedules exactly one more run, the newest export replaces the cache atomically.

- [ ] Step 1: tests above over the L0-5 golden export (redacted); run → FAIL.
- [ ] Step 2: facet method + host wiring (no behaviour change for claude/codex: their conformance rows byte-identical), then the reader: streaming `json.Decoder`, owner/agent/tool/subagent mapping, 500 ms debounce via an injected clock.
- [ ] Step 3: guard suites + `go test ./internal/sessionfeed ./internal/harness/conformance`; commit `feat(opencode): export-based feed`.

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
- Create: `internal/agentlogdb/migrations/00005_agent_log_cursors.sql` (`CREATE TABLE agent_log_cursors(agent TEXT NOT NULL, session_id TEXT NOT NULL, last_message_id TEXT NOT NULL, imported_at TEXT NOT NULL, PRIMARY KEY (agent, session_id))`; Down drops it), `internal/harness/opencode/analytics.go`, `analytics_test.go`
- Modify: `internal/harness/facets.go` — optional `type AnalyticsPuller interface { SessionsToImport(ctx context.Context, q SessionQuery) ([]ImportCandidate, error); Import(ctx context.Context, sessionID, cursor string) (rows []agentlog.Row, next string, err error) }` (types placed where the import graph allows; `facets.go` may hold neutral structs only); `internal/daemon/agent_analytics.go` (`phaseAgentAnalytics` asks each module with the method); capability row `analytics: true` (`make gen-agents`); `internal/agentlogdb` schema tests

**Depends on:** S7 (and S4's export mapping); L0-5. **Guards touched:** `TestLLMTRANSPORT01_SessionHarnessComplete` (turns green here), agentlogdb migration tests, AGENTLOG-01..06 untouched. **Failure tests:** crash between export and commit → `TestOpenCodeAnalyticsImportIdempotent` (rows + cursor in one transaction, rows keyed by (session, message id); re-run imports nothing twice); restart → candidates recomputed from `terminal_sessions` (`kind = 'opencode'`, `agent_state = 'idle'`, `agent_state_at` newer than the cursor) — `TestOpenCodeAnalyticsCursorAfterIdle`; export fails → the session stays a candidate, the phase continues with the next one; `TestOpenCodeAnalyticsGolden` over the redacted export. **Race:** `agent_log_cursors` and agentlog rows — the daemon's analytics phase is the only `agentlog.db` writer; same transaction.

- [ ] Step 1: tests → FAIL; Step 2: migration + facet + importer + daemon wiring + caps flip; Step 3: `go test ./internal/agentlogdb ./internal/daemon -run AgentAnalytics ./internal/harness/...`; commit `feat(opencode): analytics importer`.

---

### Task A2: Session report and coach signals

**Files:** Modify `internal/agentreport/build.go`, `cmd/agents.go`, `cmd/coach.go` (`--agent` validation and text from the registry), session report golden with an OpenCode session.

**Depends on:** A1. **Guards touched:** `cmd/agents_test.go`, `cmd/coach_test.go` (text from the registry list, no relaxed assertion). **Failure tests:** a session with no imported rows → report says "no data yet", not an error; unknown agent id → refused as today. **Race:** read-only over agentlog.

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
- Produces: `acpkit.Spec{Argv []string; Env []string; Dir string; MCPServers []MCPServer; Gate PermissionGate; Grace time.Duration}`; `acpkit.Start(ctx context.Context, s Spec) (*Conn, error)` (spawn in its own process group, `initialize` protocol 1 with client fs and terminal declined, `authenticate` only when `Spec.AuthMethod` is set); `(*Conn).NewSession(ctx, cwd string, mcp []MCPServer, opts map[string]string) (*Session, error)` (http MCP only when advertised); `(*Conn).Close() error` (process-group kill, waits).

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

**Files:** Create `internal/harness/opencode/llm.go` (ACP argv `opencode acp`, model/effort as `session/new` config options `provider/model#variant`, tiers from the owner's Settings fields, default = OpenCode's own configured model), `models.go` (`opencode models` parser, L0-10), `failure.go` (`ClassifyFailure` from the L0-1 goldens), `usage.go` (`_meta` → usage + cost), tests; isolation: no MCP servers, no gate; if L0-8 shows `acp` loads global MCP/plugins, start it with a private empty config through the S2 env, else declare the cell `unsupported` with the reason. Modify `internal/llmusage/leaves_test.go` (`opencode models`).

**Interfaces:** Consumes `acpkit.Start/NewSession/Prompt`. Produces the module's `LLM` facet: `ClassifyFailure(err error) providers.Failure`, `Models(ctx, e) ([]providers.Model, error)`, the transport constructor `NewTransport(cfg) (ai.Transport, error)` used by L2.

**Depends on:** K4; L0-1, L0-8, L0-9, L0-10. **Guards touched:** conformance LLM cells for `opencode`, `TestLLMUSAGE01_LeavesRecord`. **Failure tests:** `TestOpenCodeClassifyFailure` (captured goldens: `auth`, `quota`, `rate_limit`, overload, unknown model, crash → `transport_crashed`, unknown text → `unknown` with the raw message); conformance "signed out → auth"; `TestOpenCodeIsolatedBatchRefusesTools`; Review Focus `TestOpenCodeLLMBinaryMissing`; restart → one process per chat, a crashed one is replaced on the next call (K2). **Race:** usage ledger — one row per turn written by this path only.

- [ ] Steps: tests → FAIL; implement; `go test ./internal/harness/opencode ./internal/harness/conformance`; commit `feat(opencode): LLM transport over ACP`.

---

### Task L2: Provider registry, caps, wiring, policy, consent

**Files:** Modify `internal/providers` (registry row + `Subscription` four fields + consent copy), caps row, `internal/providers/transport` constructors, `cmd/transport_wiring.go`, `internal/config/ai_routing.go` (`KnownAIProvider`), `internal/diagnostics` (`ProviderOpenCode`), `.github/ISSUE_TEMPLATE/bug_report.yml`, `internal/policy/testdata/policy_cases.json` (allowed, denied, mixed), `internal/aiconsent/testdata/consent_text.json`, `docs/mdm/keys.json` (`-update`), `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json` (`-update`).

**Depends on:** L1. **Guards touched:** `TestLLMTRANSPORT01_LLMHarnessComplete`, `_CapsTableMatchesRegistry`, `_ConstructorsCoverRegistry`, `_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors`, `TestRegistry_SubscriptionRowsComplete`, `TestCapabilities_TableMatchesSpec`/`_OneProviderSet`, `TestCaps_ChatGateOnlyClaude` (per-row assertion, `opencode` true via K3), `TestCaps_ConnectColumn`, `TestDiagnostics_ProviderNamesPinned`, `TestDiagnostics_FormOptions`, `TestAIModels_JSONShape` (`Len 4`), `TestAIModels_JSONCarriesCapabilities`, `TestPolicy02_SharedFixture` + Swift `ManagedPolicyTests`, `TestPolicyKeys_JSONEqualsDocsFile`, `TestAIBackground_ConsentTextSharedGolden` + Swift `BackgroundAIConsentTests`, Swift `ProviderCatalogRegistryTests`, `AIProviderTests`, `ProviderCapabilitiesTests`. **Failure tests:** policy forbids `opencode` → the provider is not offered and a configured `ai.provider: opencode` falls to the policy's rule (shared fixture case); older app reading an `opencode` row → "unknown", never run on Claude (`TestHARNESS02_UnknownIDNeverFallsBack`, `AgentRegistryUnknownTests` fixtures gain the row). **Race:** `config.yaml` keys — config writer lock, last write wins.

- [ ] Steps: rows + `-update` runs; `git diff` of every regenerated golden touches only `opencode` lines; `go test ./internal/providers/... ./internal/policy ./internal/aiconsent ./internal/diagnostics ./cmd -run 'AIModels|Diagnostics|Wiring|PolicyKeys'` + `make test-swift FILTER='ManagedPolicyTests|BackgroundAIConsentTests|ProviderCatalogRegistryTests|AIProviderTests|ProviderCapabilitiesTests'`; commit `feat(opencode): provider row and policy`.

---

### Task L3: Transport-suite LLM rows

**Files:** Modify `internal/transporttest` LLM rows + golden.

**Depends on:** L2. **Guards touched:** `TestTransportSuite_LLMCapsMatchProviders`, `_EveryCellResolved`, `TestTransportSuite` golden (Claude/Codex/Ollama rows byte-identical). **Failure tests:** every declared LLM gap carries its reason (PDFs if L0-1 shows no embedded context; isolation if L0-8 forces `unsupported`). **Race:** n/a.

- [ ] Steps: rows; `go test ./internal/transporttest -update`; golden diff limited to `opencode` (same grep check as S7); commit.

---

### Task U1: Onboarding grid and Settings pickers

**Files:**
- Modify: `WatchtowerDesktop/Sources/…/OnboardingAgentSection.swift` (two-column grid at ≥ 3 tiles, same columns and spacing as the goal cards; `HStack` kept at 2), `OnboardingAgentChoice.swift` (initial statuses from the registry list; caption from the registry list), `SystemSettings+Workbench.swift` (path field rule)
- Create: `WatchtowerCore/…/WorkbenchPathField.swift` — `enum WorkbenchPathField { static func shows(defaultAgent: String, preferredProvider: String, isLocalServer: Bool) -> Bool }` (Claude: never; Codex: only under a local AI server; any other: when it is not the preferred provider)
- Tests: `SystemSettingsWorkbenchPathTests` (`testClaudeNeverShows`, `testCodexShowsOnlyUnderLocalServer`, `testOpenCodeShowsWhenNotPreferred`, `testOpenCodeHiddenWhenPreferred`, `testOpenCodeShowsUnderLocalServer`), `OnboardingAgentChoiceTests` (four agents, preselect Claude when ready, only-OpenCode ready, policy off, `opencodeCheckFailed`; helper gains an `opencode` status argument defaulting to "not installed"), same check in `OnboardingAgentProbesTests`, `OnboardingAgentPathConfigTests`, `OnboardingAgentCheckTests`; `OnboardingGoalsModelTests` case with `opencode` (second write fails → `ai.provider` unset, save-error scene); `DesignShotCatalog` scenes from the mockup list; `OnboardingAgentShotFixtures` `opencode` statuses; `LLMTransportGuardTests` scanned names + `opencode`

**Depends on:** S1, L2. **Guards touched:** the Swift tests above, `testOnboardingAgentShotsRender`, `LLMTransportGuardTests`. **Failure tests:** `AuthStatus` unknown → tile shows "Check failed" + Check again; Continue's second write fails → today's rule (`ai.provider` last, stays unset); app closed mid-onboarding → nothing written until Continue (existing behaviour, asserted for a 3-tile state). **Race:** `workbench.default_agent` / `ai.provider` — config writer lock, last write wins.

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
