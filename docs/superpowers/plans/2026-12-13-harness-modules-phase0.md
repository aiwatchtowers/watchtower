# Harness modules — phase 0 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move Claude Code, Codex and Ollama into modules behind one `harness.Harness` interface and remove every harness-name branch from the rest of Go and Swift, with no visible behaviour change.

**Architecture:** `internal/harness` holds the interface, facets and registry; each harness is `internal/harness/<id>` and registers itself; `internal/harness/all` is the only importer of modules. Swift reads harness rows as data from `watchtower agents --json` (bundled fallback). A strict name guard (Go + Swift) ends at zero allowlist.

**Tech Stack:** Go 1.26 (cgo SQLCipher), goose SQL migrations, SwiftUI/GRDB (WatchtowerDesktop, WatchtowerKit).

**Spec:** `docs/superpowers/specs/2026-12-13-harness-modules-design.md` (approved, ask #2497; decision #129).

**Not in this plan:** spec W12 (ACP kit) and the four new harnesses — each comes with its own spec after phase 0 (OpenCode first, with the kit).

## Global Constraints

- No visible behaviour change on Claude/Codex/Ollama (spec D7): existing transport/session suites, goldens and inventory guards stay green with **no assertion relaxed**. A guard that breaks only because a file moved gets its path/key updated in the same commit; anything else → stop and ask the owner.
- Owner-approved guard changes (decision #129), and only these: LLMTRANSPORT-01 `adapterDirs` → `internal/harness/*` plus `docs/inventory/llm-transport.md` path list; the six Swift registry tests rewritten to decode-the-registry form; LLMTRANSPORT-01's name scanner retired in Task 11 after HARNESS-03 proves a strict superset.
- Approved proposals: P1 unknown non-empty id → `harness.ErrUnknown`, empty → configured default; P2 fallback list defaults to exactly Claude ↔ Codex; P3 every compat shape (integrate-status old fields, `claude_path`/`codex_path`, old hook commands, old wire keys, coach tool values) stays with no removal date.
- Harness id pattern: `^[a-z][a-z0-9-]{1,31}$`. Registration order in `internal/harness/all`: `claude`, `codex`, `ollama`.
- Coach prompt and every `internal/tuning` LLM-facing tool stay byte-identical (no prompt version bump).
- Migrations: SQL goose files only, next free number after `00229`; rebuilds follow `00150_builtin_automations.sql` (one `BEGIN IMMEDIATE … COMMIT` block); mirror into `schema.sql`, `TestAllTablesExist`, schema golden, Swift test schema (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`).
- Inner loop per task: `go test ./internal/<pkg>` of touched packages, `make lint-diff`, Swift `make test-swift FILTER=…` + `make lint-swift`. Full gate (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`, every `.github/workflows` job) once before each merge into the umbrella.
- Each task brief names the guard suites it must also run: `go test ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`, `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema|TestAllTablesExist'` when schema is touched, Kit `make kit-test` when wire values are touched.
- Tests that spawn processes reap their process group in `t.Cleanup`; no wall-clock waits.
- Public repo hygiene: no live ids, emails or local absolute paths in fixtures/goldens.

## Review Focus

1. A workbench repo whose hooks were installed by the previous release (old per-agent commands): askguard stop, session state and permission wait must behave exactly as before — `TestHookLegacyCommandAliases` (Task 6).
2. A DB row or config naming an id no module registers (newer build, removed module): readable, shown as unknown, never run on Claude — `TestHARNESS02_UnknownIDNeverFallsBack` (Task 1), `AgentRegistryUnknownTests` (Task 10).
3. Claude start when the CLI is missing, hangs or prints bad JSON: Claude still launches from the bundled recipe with today's argv — `TerminalLaunchTests.claudeStartsWithoutCLI`, `ClaudeLaunchArgvGoldenTests` (Task 10).
4. Quota exhaustion with a third LLM-capable harness registered: fallback still picks only Claude ↔ Codex — `TestFallbackDefaultPairOnly` (Task 7).
5. Old coach proposals and an LLM answering with old destination values after migration 5: rows readable, tools show old values, filters still match — `TestCoachDestinationLegacyValues`, `TestCoachToolSurfaceUnchanged` (Task 8).

## Tracks (one workbench sub-session each, decision #128)

Umbrella branch `feature/harness-modules` off `main`; each task on its own branch/worktree off the umbrella, merged locally into the umbrella after its gate. The root session controls, polls every 30 min.

| Track | Tasks | Depends on |
|---|---|---|
| A core | 1 | none |
| B codex | 2 | 1 |
| C claude | 3 | 1 |
| D ollama, then conformance | 4, then 5 | 4: 1; 5: 2, 3, 4 merged (Task 5 is done when the claude, codex and ollama rows all pass) |
| E glue | 6, 7, 8, 9 (in order) | 2, 3, 4 (runs alongside 5) |
| F swift | 10 | 9 |
| G guard | 11 | 5, 10 |

B, C and D's Task 4 run in parallel; D's Task 5 starts once B and C are merged. Tasks 2 and 3 touch disjoint packages except `cmd/transport_wiring.go` and `internal/providers`: Track C rebases on B's merge for those two files (merge order B then C).

---

### Task 1: `internal/harness` core — interface, facets, registry

**Files:**
- Create: `internal/harness/harness.go`, `facets.go`, `registry.go`, `env.go`, `errors.go`, `registry_test.go`
- Create: `internal/harness/all/all.go` (empty import list for now; modules add their line)
- Modify: `internal/agentkind/kind.go`, `internal/providers/registry.go` — keep public API, back them by `harness` views where a module is registered (in this task: no modules yet, so views fall back to their current tables; Tasks 2–4 switch them)
- Modify: `internal/hub/bgai_boundary_test.go:33` — add `internal/harness/...` to the import ban list + self-test that the list covers every dir under `internal/harness/`
- Move: `sessionagent.Event` → `harness.Event` (type alias left in `sessionagent` until Task 3 deletes it); `cmd/sessionagent_entry_test.go:16` pins package `harness` instead of `sessionagent` (same assertion)
- Create: `docs/inventory/harness.md` (HARNESS-01/02 entries), line in `docs/inventory/README.md`

**Interfaces:**
- Produces (exact):
```go
package harness
type ID string
var ErrUnknown = errors.New("harness: unknown id")
type Info struct{ Label, DisplayName, ProductName, Tag, Icon, Tint, DocsURL, WireAgent string }
type Caps struct{ Session sessionagent.Caps; LLM caps.Capabilities; LaunchViaCLI, AssistantConnectors, Quota bool } // wraps today's two tables
type Env struct{ Config *config.Config; Overrides map[ID]Override } // Override{Binary func() (string, error); Home func() string}
type Setup interface{ Binary(Env) (path, bare string); InstallRecipe() Install; LoginArgv() []string; AuthStatus(ctx context.Context, e Env) AuthState }
type Harness interface{ ID() ID; Info() Info; Caps() Caps; Setup() Setup }
func Register(h Harness)                 // panics: dup id, bad id, caps/facet mismatch
func Lookup(id ID) (Harness, error)      // ErrUnknown for unregistered non-empty id
func Resolve(id ID, cfg *config.Config) (Harness, error) // "" → cfg default (claude for old configs), else Lookup
func All() []Harness                     // registration order
func As[T any](h Harness) (T, bool)
func With[T any]() []Harness             // modules implementing facet T, in order
```
  Facet interfaces `SessionAgent`, `Feed`, `LLM`, `PlanUsage`, `Analytics`, `Coach`, `WorkbenchSetup`, `SlackLive` are declared here with method sets taken from today's `sessionagent.Adapter` (minus `Kind`, `Caps`, `WireAgent`, `Binary`, `Home` which move to the base; `Finders`/`Homes` args replaced by `Env`), `transportWiring` fields (`NewChatBackend`, `NewAgentClient`, `QueryChatGate`, `ReadFolderSandbox`, plus `NewGenerator`, `NewQuerier`, `Models`, `ClassifyFailure(err error) providers.Failure`), `slackLiveWiring` fields, and the plan-usage/agentlog/coach readers. Add a facet's method only when a later task needs it; Tasks 2–4 may extend a facet (Interfaces block of that task says so).

- [ ] Step 1: tests `TestHARNESS01_RegisterRejectsDuplicate`, `…RejectsBadID` (ids `""`, `"Claude"`, `"a"`, 33 chars), `…RejectsCapsFacetMismatch` (Caps.LLM non-zero without `LLM` facet, and reverse), `TestHARNESS01_AllKeepsOrder`, `TestHARNESS02_UnknownIDNeverFallsBack` (`Lookup("nope")` → `ErrUnknown`; `Resolve("", cfg)` → cfg default; `Resolve("nope", cfg)` → `ErrUnknown`) — use a test-only registry instance (`newRegistry()`), not the global one.
- [ ] Step 2: run `go test ./internal/harness` → FAIL (undefined).
- [ ] Step 3: implement the files above.
- [ ] Step 4: `go test ./internal/harness ./internal/hub ./internal/agentkind ./internal/providers` → PASS; `make lint-diff` clean.
- [ ] Step 5: commit `feat(harness): interface, facets and registry (#2850)`.

### Task 2: Codex module

**Files:**
- Create: `internal/harness/codex/` — move in `internal/codex/*`, `sessionagent/codex*.go`, `sessionfeed/codex*.go`, `sessionhost/codexwatch*.go`, `agentlog/codex*.go`, `slacklive/codex*.go`, `devpack/codex_install*.go`, `devpack/codex_hooks*.go`, `coach/codexrules*.go`, `planusage/codex_storage*.go`, `terminal/codex_rollout*.go`, `providers/codex_failure*.go` (tests move with their files)
- Modify: `internal/harness/all/all.go` (+ `_ "watchtower/internal/harness/codex"`)
- Modify: every importer of the moved code → go through `harness.Lookup`/`With[T]`/`As[T]`
- Modify: `internal/transporttest/guard_test.go:28-45` `adapterDirs`/`adapterFiles` → `internal/harness/*` (owner-approved), `docs/inventory/llm-transport.md:12`
- Modify: `internal/llmusage/leaves_test.go:97,122`, `internal/daemon/bgai_spawn_test.go:69`, `internal/devpack/workbench_watchman_guard_test.go:20` — keys/paths to the moved functions, same assertions
- Modify: `docs/inventory/*.md` references to moved Codex test files (the `inventory/guard_test.go` check lists every broken one)

**Interfaces:**
- Consumes: Task 1's `harness` API.
- Produces: `codex.New() harness.Harness` implementing `SessionAgent`, `Feed`, `LLM`, `PlanUsage`, `Analytics`, `Coach`, `WorkbenchSetup`, `SlackLive`; `Caps.LaunchViaCLI = true`, `Caps.Quota = true`. Generic `sessionfeed.Turn` replaces `CodexTurn` (field set unchanged).

- [ ] Step 1: move files package by package with `git mv`, fix imports; after each package: `go build ./... && go test ./internal/harness/codex/... <importers>` green before the next.
- [ ] Step 2: switch `agentkind`/`providers` views to the registered module for `codex`; `sessionagent.Finders.Codex`/`Homes.Codex` replaced by `harness.Env` overrides (Claude half stays until Task 3).
- [ ] Step 3: guard suites from Global Constraints + `go test ./internal/inventory` → PASS with no assertion change (diff of `*_test.go` assertions reviewed).
- [ ] Step 4: commit per package moved; final `refactor(harness): codex module (#2850)`.

### Task 3: Claude module

Same shape as Task 2 for Claude: `internal/claude/*`, `internal/claudesession/*`, `ai/client.go` CLI half, `chat/claude_backend*.go`, `chat/translate*.go`, `chat/claudeai*.go`, `sessionagent/claude.go`, `agentlog/claude*.go`, `slacklive/claude*.go`, `coach/claudesettings*.go`, `coach/claudemd*.go`, `llmusage/claude*.go`, `providers/claude_failure*.go`, `digest/generator.go` CLI half, devpack Claude install, Claude plan-usage reader → `internal/harness/claude/`.

**Interfaces:**
- Produces: `claude.New()` with all facets; `Caps.LaunchViaCLI = false`, `Caps.AssistantConnectors = true`, `Caps.Quota = true`; `SessionAgent.LaunchRecipe() harness.LaunchRecipe` where `type LaunchRecipe struct{ Binary string; Args []string }` with placeholders `{session_id}`, `{brief_file}`, `{model}`, `{resume_id}`, `{mcp_config}` (filled into today's Swift-built argv order — Task 10's golden pins it). `chat.Backend`, `ai.Provider`, `digest.Generator` interfaces stay in their packages.
- After this task `sessionagent.Finders`/`Homes` and `sessionfeed.Dirs` are deleted; `Conversation.Codex bool` → `Conversation.Harness harness.ID`.

- [ ] Steps as Task 2 (move, views, guards, commits). Merge after Track B for `cmd/transport_wiring.go` and `internal/providers`.

### Task 4: Ollama module

`internal/ollama` + its `transportWiring` entry → `internal/harness/ollama/` (LLM facet only; `agentloop` stays generic and is called by the module). Produces `ollama.New()`; no session facet.

- [ ] Move, register, `go test ./internal/harness/ollama ./internal/agentloop ./internal/transporttest/...` green, commit `refactor(harness): ollama module (#2850)`.

### Task 5: Conformance suite

**Files:** Create `internal/harness/conformance/` (`suite.go`, `llm_cells.go`, `session_cells.go`, `feed_cells.go`, `planusage_cells.go`, `setup_cells.go`, `conformance_test.go`, `failure_cells.go`). `TestTransportSuite` (LLMTRANSPORT-01) and the 19 session scenarios **stay where they are, unchanged**; the suite calls their scenario tables (export the table/runner from `internal/transporttest` if needed — no assertion or test-name change) and adds the new cells around them.

**Interfaces:**
- Produces: `conformance.Run(t *testing.T, h harness.Harness, fx Fixtures)`; `type Fixtures struct{ Dir string }` (goldens under `internal/harness/<id>/testdata/conformance/`); a module declares an unsupported cell via `Caps.Unsupported map[string]string` (cell id → reason).

- [ ] Step 1: self-test `TestConformance_UndeclaredGapFails` (fake module missing a facet cell without declaring it → suite reports failure).
- [ ] Step 2: per-module tests `TestConformance_<id>` call `Run` for every `harness.All()`; claude/codex/ollama rows must match today's goldens byte for byte.
- [ ] Step 3: feed cells: truncated last line, unknown record, format-version mismatch → "unsupported format" entry.
- [ ] Step 3a: typed-failure cells for every module with the `LLM` facet: recorded quota, rate-limit, overload and auth errors (fixtures from today's `providers/*_failure_test.go` cases, moved with the modules) → `ClassifyFailure` returns the same `providers.Failure` kind as today; a cell the module cannot produce (Ollama has no quota) is declared in `Caps.Unsupported`. Test names `TestConformance_<id>/failure/<kind>`.
- [ ] Step 4: commit `test(harness): conformance suite (#2850)`.

### Task 6: Generic hooks

**Files:** `cmd/workbench_hook_input.go`, `cmd/workbench_brief_session.go`, `workbench_askguard*.go`, `workbench_check.go`, `workbench_permission_wait.go`, `workbench_session_state.go`, `workbench_hook_row.go`, `workbench_watchman_guard.go`, `resync`, `session_probe`, `session_host_watch` commands; new `cmd/workbench_hook.go`.

**Interfaces:**
- Produces: `watchtower workbench hook --agent <id> <event>`; `SessionAgent.LegacyHookCommands() []LegacyHook` with `type LegacyHook struct{ Command string; Event string }`; `readHookEvent(ctx, stdin, limit, h harness.Harness)`. Codex-only families gated by caps `LaunchHooks`, `RolloutWatch` (added to `harness.Caps.Session`) and the existing `PermissionWait` and `StateEvents`.
- `WorkbenchSetup` writes the new argv on install/repair.

- [ ] Step 1: tests `TestHookLegacyCommandAliases` (every old command name resolves to its module id; askguard stop and session-state through an old command produce today's golden output), `TestHookUnknownAgent` (exit 0, no effect, one log line), `TestHookNewArgv`.
- [ ] Step 2–4: fail → implement → `go test ./cmd -run 'Hook|Workbench'` + session suite pass.
- [ ] Step 5: commit `refactor(cmd): generic workbench hooks (#2850)`.

### Task 7: Lists, defaults, routing, policy from the registry

**Files:** every hand-written known-name list in Go (recon: ~20 sites; `rg -n '"claude"|"codex"' --type go -g '!**/harness/**' -g '!*_test.go'` drives it), `internal/providers/fallback*.go` (`ReservePeer`), `config/defaults.go`, routing config (`fallback` list), policy allow-list.

**Interfaces:**
- Produces: routing config key `ai.fallback.peers: [claude, codex]` default; `ReservePeer(cur harness.ID, cfg) (harness.Harness, bool)` reads that list, skipping entries without `LLM` facet or `Caps.Quota`.
- Creates the HARNESS-03 baseline file `internal/harness/guard_baseline.txt` (may only shrink) and the Go half of the guard test `TestHARNESS03_NamesStayInModules` running in baseline mode.

- [ ] Step 1: `TestFallbackDefaultPairOnly` (register a fake third LLM harness with Quota; default config never picks it; adding it to `ai.fallback` does), `TestConfigAgentPathMigration` (`claude_path` → `agents.claude.path`; both present → new wins; the first-read migration writes through the existing config writer lock that Desktop settings and `config set` use; two concurrent writers on one file lose nothing).
- [ ] Step 2: replace lists; baseline shrinks; `go test` of touched packages + routing/policy tests unchanged.
- [ ] Step 3: commit `refactor: harness lists and routing from registry (#2850)`.

### Task 8: Migrations

**Files:** `internal/db/migrations/0023N_*.sql` ×4 (terminal_sessions, slack_live_status, plan_usage unify, coach_proposals) and `internal/agentlogdb/migrations/00004_agent_open.sql` (agentlogdb has its own goose dir and numbering — next is `00004`; no `schema.sql`/golden/Swift-schema mirror, its `db_test.go` covers it), `internal/db/schema.sql`, Go writers/readers of the renamed columns, `internal/coach/*`, `internal/tuning/tools_propose.go`, `tools_skills.go`, `internal/prompts/defaults.go` (harness lines move to module Coach fragments, text unchanged), Swift `GRDB` queries for `claude_session_id`, `kind IN (…)`, `kind = 'codex'`, plan-usage tables, `CoachPresentation`, `AgentReport`, `AgentActionQueries`; Swift test schema.

**Interfaces:**
- Produces: `terminal_sessions.agent_session_id`; `plan_usage_status`/`plan_usage_samples` with `provider` column; `coach_proposals(destination, harness)` with the neutral set from the spec (Database §5) and `coach.LegacyDestination(old string) (dest, harness string, ok bool)` + reverse `coach.LegacyName(dest, harness string) string` used at the `internal/tuning` boundary.
- Kind validation once the CHECK is gone: `db.RegisterKindValidator(func(kind, agentSessionID string) error)` in `internal/db/terminal_sessions.go`, called by `createTerminalSession` (nil validator → the write is refused with `ErrKindValidatorMissing`, so a binary or test without `internal/harness/all` cannot write an unregistered kind); `internal/harness/all` installs one backed by `harness.Lookup` (+ `shell`), which also refuses an empty session id for a module whose `Caps().Session.AppSessionID` is set (00231's claude-row CHECK, now by capability; `TestValidKind_AppSessionIDByCapability`); `internal/db` tests that create sessions install a test validator in their `TestMain` (they cannot import `all`: cycle). Every other package whose tests call `CreateTerminalSession` blank-imports `internal/harness/all` in its `TestMain` file, whose `init` installs the real validator: `internal/watchman/main_test.go`, `internal/workbenchfolders/testmain_test.go`, `cmd/testmain_test.go` (cmd's `main.go` imports it anyway), and a new `internal/sessionstart/testmain_test.go`; the task's checks run those four packages' tests. Test `TestCreateTerminalSessionWithoutValidatorRefused`. Swift `TerminalCenter` validates through `AgentRegistry` in Task 10. Tests `TestCreateTerminalSessionRejectsUnknownKind` here, `TerminalCenterKindValidationTests` in Task 10.
- Before writing migration 1: grep every reader of `claude_session_id` (Go, Swift, Kit, hub); if the hub or phone reads it, keep a compat view column (spec Failure modes) — record what was found in the task's commit message.

- [ ] Step 1: tests: per migration a failure-injection test (fail after copy, before rename → old tables intact, re-run succeeds); `TestTerminalSessionsCompat`; `TestCoachDestinationLegacyValues` (every old value maps and back); `TestCoachPromptUnchanged` (assembled prompt byte-equal to a golden taken from today's text, Claude and Codex); `TestCoachToolSurfaceUnchanged` (golden schema+output of every tool `internal/tuning` registers, before/after migration; filter by each old value returns migrated rows; self-test fails on a registered tool missing from the set).
- [ ] Step 2: write migrations + schema mirror + goldens update; Go readers/writers; Swift queries + `CoachPresentationTests`.
- [ ] Step 3: `go test ./internal/db ./internal/coach ./internal/tuning ./internal/planusage ./internal/agentlog/...`; `make test-swift FILTER='Coach|TerminalSession|PlanUsage'`.
- [ ] Step 4: commit per migration.

### Task 9: Data to Swift (Go side)

**Files:** new `cmd/agents.go` (`watchtower agents --json`), `cmd/integrate*.go` (`agents[]` + old fields built by modules), `cmd/usage*.go` (`usage plans --json` generic buckets + menu-bar text), `cmd/chat*` (`chat connectors --json` from the module with `AssistantConnectors`), Makefile `gen-agents` target writing `internal/sessionagent/agent_capabilities.json` (path unchanged) + check wired into `gen-interface-check`.

**Interfaces:**
- Produces: JSON schema `v:1` exactly as in the spec's "Data to Swift" block, plus `launch` (`{binary, args}` recipe with placeholders) per row; `launch-args --agent <id>` only for `LaunchViaCLI` modules (exit 3 = not found, unchanged).
- Connector key shim: chat socket events and policy JSON that carry the `claude_ai_*` key today are emitted by Go with the neutral `assistant_connectors` key **and** the old key (P3); Swift (Task 10) reads only the neutral one. Tests `TestChatEventConnectorKeys`, `TestPolicyJSONConnectorKeys` (both keys, same value).
- Connector tool calls: `internal/tools/claude_ai_connector_call.go` moves into the Claude module, which registers the tool in the `internal/tools` registry with a neutral class `tools.ToolClassConnectorCall`. The stored tool name `claude_ai_connector_call` (`agent_actions`, approvals, phone/hub feeds) is data and **stays unchanged** — no migration; phone and hub keep reading it. Every reader that compares the literal today (`internal/db/approvals.go`, `db/agent_actions.go`, `inboxfeed/approvaltext.go`, `chat/gate.go`, `cmd/ai_session_gate.go`, `cmd/actions.go`, policy) asks `tools.ClassOf(name) == tools.ToolClassConnectorCall` instead; action JSON gains `tool_class`, and Swift (`AgentActionQueries`, `MacAgentActionCard`, `ChatEvent`) keys on it.
  - Phone-shared packages read the name too: `WatchtowerChat` (`ChatWire/Actions/ConnectorCallProposal.swift` `tool`, `ChatUI/Parts/Approval/AgentActionCard+Connector.swift`) and `WatchtowerInterface` (`Inbox/InboxListEntry.swift` `connectorCallTool`, `contentMustBeSeen`). Go adds `tool_class` to every wire that carries the tool name: chat socket approval events, the `internal/tower/api` inbox/approval types (`make gen-interface` regenerates the Swift types) and the hub feed (`internal/hub` approval entries). These Swift packages key on `tool_class`.
  - Older tower or hub without `tool_class`: the fallback is data, not Swift. Each module's entry in `agents --json` and in the bundled `agent_capabilities.json` carries `tool_classes` (Claude: `{"claude_ai_connector_call": "connector_call"}`). The bundled file stays **where it is today**, `WatchtowerKit/Sources/WatchtowerKit/Resources/agent_capabilities.json` (the one Swift copy, generated and diff-checked per the spec; `AgentSessionCapabilitiesTests` unchanged). No package gains a dependency: `InboxListEntry` (Interface) and `ConnectorCallProposal` (ChatWire, which imports none of our packages) each expose `static func setConnectorCallToolNames(_: Set<String>)`. Only the top of each package graph calls them, since only it links all three (Kit cannot: WatchtowerChat depends on Kit, so Kit → ChatWire would be a cycle):
    - **Phone:** a new `WatchtowerMobile/Sources/App/ConnectorToolNamesBootstrap.swift` in the app target (links WatchtowerKit, WatchtowerInterface, ChatWire) reads `tool_classes` from the Kit's bundled `AgentSessionCapabilities` data and sets both, synchronously, first thing in the app's `init`, before any inbox or chat decode. This is the path that matters: a new phone may talk to an old tower or hub.
    - **Mac:** WatchtowerCore (links WatchtowerInterface and ChatWire, not Kit) sets both in `AgentRegistryLoader` (Task 10) whenever it loads the registry, from `agents --json` or its fallback. The Mac's tower is the Go binary shipped in the same app bundle, so its wire always carries `tool_class`; until the loader runs, the fail-closed rule below covers the gap.
    - A later CLI registry only adds names. Fail closed: until names are set, or when the bundled file fails to decode or has no `connector_call` entry while a harness has `caps.assistant_connectors`, every approval without `tool_class` is `contentMustBeSeen`.
  - Tests: `AgentSessionCapabilitiesToolClassesTests` (Kit: bundled file maps `claude_ai_connector_call` → `connector_call`), `ConnectorToolNamesBootstrapTests` (`WatchtowerMobile`: both sets filled after the app's init path), `AgentRegistryLoaderSetsToolNamesTests` (Desktop, Tests/Core), `InboxListEntryMustSeeWithoutToolClassTests` (names unset, undecodable bundle, bundle without `tool_classes` → must-see), `ConnectorCallProposalTests` (with and without `tool_class`, names set and unset), `TestHubApprovalCarriesToolClass`, `TestToolClassConnectorCall`; `inboxfeed` goldens unchanged. Guard scope stays exactly the spec's (decision #129): no generated Swift file; the JSON is a resource. An old tower with a new phone renders the connector card as today. The task's checks add `make interface-test`, `make kit-test`, the WatchtowerChat package tests and `make mobile-test`.
- Goldens: `cmd/testdata/agents_v1.golden.json`, `integrate_status_compat.golden.json`, `usage_plans.golden.json`.

- [ ] Step 1: tests `TestAgentsJSONGolden`, `TestIntegrateStatusCompat`, `TestUsagePlansJSON`, `TestGenAgentsUpToDate`, `TestLaunchArgs_<id>`.
- [ ] Step 2: implement; Kit `make kit-test FILTER='AgentSessionCapabilities|WorkbenchMirrorFixture|GoHubInterop|PermissionAllowRule|ActionOutbox'` (wire values `claude_not_found`/`codex_not_found` still accepted; generic `agent_not_found` added).
- [ ] Step 3: commit `feat(cmd): agents --json and generic status JSON (#2850)`.

### Task 10: Swift data-driven

**Files:** `WatchtowerCore/Models/AgentKind*.swift`, `AIProvider*`, `PlanUsageProvider*` (string-backed structs; static `.claude`/`.codex` only in tests + generated fixture `Tests/Support/AgentFixtures.generated.swift`), `SessionAgent/*` (`DataSessionAgent` replaces `ClaudeSessionAgent`/`CodexSessionAgent`), new `AgentRegistryLoader.swift`, `TerminalLaunch*` (launch from recipe; `launch-args` only when `caps.launch_via_cli`), `CodexLaunchArgs` → `AgentLaunchArgs`, `IntegrateStatus` (`agents[]`), plan-usage views, assistant connectors (`ClaudeAIConnectors*` → `AssistantConnectors*`, data from `chat connectors --json`), settings keys `agents.<id>.path` (Task 10 owns the first call of `config.MigrateAgentPaths`, from the daemon start, in the same change that makes the Desktop write the new key; Task 7 only folds the keys in memory); widen Swift guard `HarnessNameGuardTests` with baseline `llmtransport_allow_swift.txt` → `harness_allow_swift.txt` (may only shrink).

**Interfaces:**
- Consumes: Task 9 JSON (`v:1`).
- Produces: `AgentRegistry.shared.rows: [AgentRow]`, `AgentRow.kind: AgentKind`.

- [ ] Step 1: tests `AgentRegistryLoaderTests` (fail/timeout/bad-json/newer-v → bundled; merge cases), `AgentRegistryUnknownTests`, `TerminalLaunchTests.claudeStartsWithoutCLI`, `ClaudeLaunchArgvGoldenTests` (recipe argv byte-equal to today's Swift-built argv for new/resume/model/brief cases); rewrite the six owner-approved registry tests to "decoded registry == generated fixture".
- [ ] Step 1a: visual parity — before any Swift edit, `make desktop-shots DESKTOP_SHOTS=<scratch>/before` on the umbrella head; after the task, the same into `<scratch>/after`. Every screen showing harness data (agent picker, workbench session header and terminal tab, settings agents/paths, plan usage card and menu-bar text, assistant connectors section, coach proposals, agent action cards) must match pixel for pixel except where the task intends a change. The one new UI string, "unknown agent <id>", sits in the existing agent label slot with the existing secondary style; add an unknown-row fixture to the shots and attach that shot to the owner's umbrella review ask. Add `TerminalCenterKindValidationTests` here.
- [ ] Step 2: implement; `make test-swift FILTER='AgentRegistry|TerminalCenterKindValidation|TerminalLaunch|ClaudeLaunchArgv|SessionAgent|AgentKindRegistry|AgentSessionCaps|AgentInputProfile|TerminalSessionPolicy|ProviderCatalogRegistry|Coach|PlanUsage|AssistantConnectors'`, `make lint-swift`.
- [ ] Step 2a: AI settings save validation (`ConfigService.validateAISelection`) follows the effective `ai.fallback.peers` list (Task 7: a custom list never fails Go's Load, diagnostics show "reserve invalid", the router runs the preferred provider alone). A stale reserve — outside the list, or with no `reserve_peer` in `ai models --json` — does not block unrelated saves, and Settings offers a way to clear it. Test: `ConfigServiceStaleReserveTests`.
- [ ] Step 3: commit per area.

### Task 11: Strict guard to zero

**Files:** `internal/harness/guard_test.go` (`TestHARNESS03_NamesStayInModules`, `TestHARNESS03_CatchesEveryLLMTRANSPORTCase`, `TestHARNESS03_CatchesNewForms`), delete `internal/harness/guard_baseline.txt` and `harness_allow_swift.txt`; retire LLMTRANSPORT-01's name scanner (`NoTransportNamesOutsideAdapters`, `BaselineOnlyShrinks`, `CatchesANewNameCheck`, `llmtransport_allow*.txt`) — owner-approved; update `docs/inventory/llm-transport.md` and `harness.md`.

- [ ] Step 1: `TestHARNESS03_CatchesEveryLLMTRANSPORTCase` replays LLMTRANSPORT-01's self-test fixtures through HARNESS-03 (all caught); `CatchesNewForms`: map key, import, struct field, `EqualFold`/`HasPrefix`, named constant, identifier word (`codexHome`).
- [ ] Step 2: drive remaining baseline entries to zero (move code into modules or neutral names); delete baselines. By then stored data values (the tool name `claude_ai_connector_call`, legacy coach values, wire reason strings) are read and written only by module code or through registry lookups (Tasks 8–9), so no literal is left outside modules; migration SQL and testdata are outside the scan.
- [ ] Step 3: full gate (Global Constraints), then the umbrella PR into `main` (`debate-review` + codex-review on the umbrella diff).
- [ ] Step 4: commit `test(harness): strict name guard, zero allowlist (#2850)`.
