# Claude module move — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Claude code still outside `internal/harness/claude` (chat backend, CLI client, digest generator, transcript parser) moves into the module with no visible change.

**Architecture:** Break the two import cycles first (logredact owns the output fingerprint; the Claude module registers its workbench hooks with devpack explicitly), then move each Claude piece behind a host-declared seam (`agentlog.ClaudeTranscripts`, `transport.Constructors` for every provider, `chat.LoginEnv`, chat `controlWriter` + optional connector interface) so no new file imports the module by name.

**Tech Stack:** Go 1.26, `internal/harness` registry (`harness.All`, `harness.Lookup`, `harness.As`), goose-free (no schema change).

**Spec:** `docs/superpowers/specs/2026-12-14-claude-module-move-design.md`
**Target:** #3000. **Branch:** `wt/3000-claude-module` (off `feature/harness-modules`), one merge into the umbrella after the full gate.

## Review Focus

1. **Workbench install after the devpack seam** — a fresh workbench folder and a repaired one get byte-identical hook settings; a legacy hook line is still recognised. Pinned by the devpack goldens + `TestHookLegacyCommandAliases` (Task 1) and a `-race` devpack run for the lazy table.
2. **A binary or test without `harness/all`** — devpack panics naming the missing registration, never installs an empty hook set; a second registration (e.g. Codex lifting `HookSpecs`) panics at init; agentlog returns `ErrNoClaudeModule` and leaves the cursor. Pinned by `TestWorkbenchHooks_NoneRegisteredPanics`, `TestWorkbenchHooks_SecondRegistrationPanics` (Task 1), `TestScan_NoClaudeModuleLeavesCursor` (Task 2).
3. **Provider switch Claude ↔ Codex ↔ Ollama** — transport still builds each provider's generator/querier; a registry provider without a module that builds it is today's `For` panic / `CheckConstructors` failure, never another provider; the REPL with no AIProvider still runs Claude whatever provider is configured. Pinned by `matrix.golden` byte-identical, `TestTransport_ModuleWithoutConstructorsReported`, `TestLLMTRANSPORT01_*`, `TestREPL_FallbackStaysClaude` (Task 3).
4. **Permission prompt while the Claude child dies** — the gate answers deny on a closed writer, the turn ends with the same typed failure. Pinned by `TestGate_ClosedWriterDenies` and the moved backend scenarios (Task 4).
5. **Raw error text from any chat backend; claude.ai mode without a login seam** — `ClassifyErrorText` (today's `ClassifyClaudeError`, body unchanged) gives the same failure codes; claude.ai mode is off (fail-closed) when no module implements `LoginEnv`. Pinned by the renamed classifier tests and `TestClaudeAIAvailability_NoLoginSeamIsOff` (Task 4).

## Interfaces between tasks

- Task 1 produces `logredact.Body(output []byte) string`, `devpack.WorkbenchHooks` (`HookSpecs() []sessionagent.HookSpec`), `devpack.UseWorkbenchHooks(id harness.ID, h WorkbenchHooks)`, `devpack.WorkbenchAgent() harness.ID`. Tasks 3–4 call `logredact.Body` where moved code called `DescribeOutput`.
- Task 2 produces `agentlog.ClaudeTranscripts` (`ParseAnalytics(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error)`) and `agentlog.ErrNoClaudeModule`.
- Task 3 produces `transport.Constructors` (`NewGenerator(o Options) digest.Generator`, `NewQuerier(o Options) ai.Provider`), exported `Options.Models`/`Model`, the three modules' implementations (bodies moved verbatim from `transport.go`), `claude.Client`, `claude.NewClient` (today's signature) and the Claude generator; Task 4's backend uses them.
- Task 4 produces `chat.ProcessOptions` (today's `ClaudeOptions`, stays in chat), `chat.ClassifyErrorText`, `chat.LoginEnv` (`LoginOverride(env []string) (kind string, ok bool)`), `claude.NewChatBackend(opts chat.ProcessOptions) chat.Backend`, the chat-side `controlWriter` interface and the optional connector interface on `chat.Backend`.

## Global constraints (every task)

- The phase-0 plan's Global Constraints apply (`docs/superpowers/plans/2026-12-13-harness-modules-phase0.md`).
- Moves only: no behaviour change, no assertion change in any test. Tests move with their files; a test body changes only in its package qualifier/import and constructor name.
- `internal/harness/guard_baseline.txt` only shrinks: after each task run `go test ./internal/harness -run HARNESS03 -harness03.shrink` and commit the shrunk file; a task that would need a new line or a raised count stops and reports.
- No new import of `watchtower/internal/harness/claude` from a non-test file that does not import it today (that is a new baseline line). Test files may import modules.
- No exported host name may carry a harness word (`claude`, `codex`, …).
- Inventory references to moved tests are edited in the same commit as the move (`go test ./internal/inventory` green).
- Swift is out of scope (T10 runs elsewhere).
- Inner loop per task: `go test` on every touched package, plus the guard suites
  `go test ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./internal/harness/... ./internal/llmusage/...`, `go test ./internal/daemon -run BGAI` and `go test ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`, then `make lint-diff`. `go build ./...` and `go vet ./...` must stay green after every commit.
- Each task is reviewed by `review-prosecutor` and `codex-review` in parallel on the task's diff.

## Task 1: break the logredact and devpack cycles

**Depends on:** none.

**Files:**
- Modify `internal/logredact/logredact.go`: own `Body(output []byte) string` (today's `claude.DescribeOutput` body + `classifyOutput`); drop the module import.
- Modify `internal/harness/claude/output.go`: delete `DescribeOutput`/`classifyOutput`; module callers use `logredact.Body`. Move `output_test.go` cases to `internal/logredact`.
- Modify `internal/ai/client.go`, `internal/digest/generator.go` (and any other `claude.DescribeOutput` caller): call `logredact.Body` (their existing logredact import, or the import they already have).
- Modify `internal/devpack/workbench_settings.go`: declare `WorkbenchHooks` and `UseWorkbenchHooks(id harness.ID, h WorkbenchHooks)` (spec "Cycle breaks"; a second call panics naming both ids); one lazily built hook table (`sync.OnceValues`) from the registered hooks, legacy lines read through `harness.Lookup(id)`'s `SessionAgent`; the package vars become table fields read through one accessor; `WorkbenchAgent` → `WorkbenchAgent() harness.ID`; drop the module import.
- Modify `internal/devpack/workbench.go`, `cleanup_judge.go`, `workbench_part.go`, `cmd/integrate_workbench_test.go`: use the accessor / `WorkbenchAgent()`.
- Modify `internal/harness/claude/module.go`: `init` calls `devpack.UseWorkbenchHooks(ID, …)` with today's `HookSpecs`.
- Create `internal/devpack/modules_ext_test.go` (`package devpack_test`, blank-import `internal/harness/all`) so the internal devpack tests see a registered module; if internal tests need the module before `TestMain`, add a `TestMain` in the external file.
- Tests: `TestWorkbenchHooks_NoneRegisteredPanics`, `TestWorkbenchHooks_SecondRegistrationPanics` (reset hook for tests); devpack goldens and `TestHookLegacyCommandAliases` unchanged.

- [ ] Step 1: write the two panic tests → FAIL.
- [ ] Step 2: move `DescribeOutput`; `go test ./internal/logredact ./internal/harness/claude ./internal/ai ./internal/digest`.
- [ ] Step 3: devpack seam + lazy table; `go test ./internal/devpack/... ./cmd -run 'Workbench|Integrate'` and `go test -race ./internal/devpack`.
- [ ] Step 4: `go list -deps ./internal/logredact ./internal/devpack | grep harness/claude` prints nothing.
- [ ] Step 5: baseline shrink (logredact 2 lines, devpack 4 lines gone); guard suites; commit `refactor(harness): logredact and devpack stop importing the claude module (#3000)`.

## Task 2: agentlog Claude parser into the module

**Depends on:** none (may run beside Task 1).

**Files:**
- Move `internal/agentlog/claude.go`, `claude_tools.go` and their tests into `internal/harness/claude/` (file names: `analytics.go`, `analytics_tools.go`, tests alongside). Generic helpers they use stay in agentlog and are exported only if needed, with neutral names.
- Modify `internal/agentlog/scan.go`: `ClaudeTranscripts` seam + `ErrNoClaudeModule` beside `CodexRollouts`/`ErrNoCodexModule` in `rollout_dialect.go` (or a sibling file); the call at today's `scan.go:478` goes through `harness.Lookup` of the transcript's agent id.
- Module: implement `ParseAnalytics` on the harness value.
- `internal/agentlog/register_test.go` (`package agentlog_test`) already blank-imports `internal/harness/claude` and `codex` for the whole test binary: it is this package's external module file (spec "Tests that need a registered module"); keep it, no new file.
- Modify `docs/inventory/agent-analytics.md` (moved test paths).
- Tests: `TestScan_NoClaudeModuleLeavesCursor`; moved parser tests unchanged.

- [ ] Step 1: failing seam test; Step 2: move + seam; Step 3: `go test ./internal/agentlog/... ./internal/harness/claude/... ./internal/inventory`; Step 4: shrink + guards; commit `refactor(harness): claude transcript parser moves into the module (#3000)`.

## Task 3: Claude digest generator and CLI client into the module, one construction path in transport

**Depends on:** Task 1.

Spec Tasks 3 and 4 run here as one task: `internal/ai`'s and `internal/digest`'s Claude files import the module today, and the module's constructors need `ai` and `digest`, so moving only one half leaves a `claude ↔ ai` (or `claude ↔ digest`) cycle and no intermediate commit builds. `transport.go`'s constructor map, `repl`'s `ai.NewClient` call and `cmd/transport_wiring.go` name both halves, so they change in the same commit. The task is still a pure move; its commit is large, and the reviewers read it file by file against the list below.

**Files:**
- Move `internal/digest/generator.go`, `image.go`, `llmusage_record.go` (the Claude parts; anything generic stays in digest) with `generator*_test.go`, `image*_test.go`, `generator_llmusage_test.go`, `generator_files01_test.go` into the module (`generator.go`, `generator_image.go`, `generator_usage.go`).
- Move the Claude part of `internal/ai/client.go`, `client_streamjson.go`, `llmusage_record.go`, `browser.go`'s `*Client` methods, with `client*_test.go` (incl. `TestBuildMCPConfig_ZeroExternalUnchanged`, pinned by `docs/inventory/quick-connections.md`), `read_folder_test.go`, `browser_test.go`, `files01_test.go`, the Client parts of `builtin_tools_test.go`, into the module (`client.go`, `client_streamjson.go`, `client_usage.go`, …). Generic types stay in ai (spec "Layout").
- Modify `internal/providers/transport/transport.go`: `Constructors` interface (spec); the `constructors` map goes; `For`/`CheckConstructors` look the pair up on the registered module; `Options.models`/`model` exported. Move the three constructor pairs verbatim: Claude's into `harness/claude` (building `claude.NewClient`/the moved generator), Codex's into `harness/codex`, Ollama's into `harness/ollama`. Create `internal/providers/transport/modules_ext_test.go` (`package transport_test`, blank import of `internal/harness/all`).
- Modify `internal/repl/repl.go`: the fallback keeps `providers.Allowed("claude")` and Claude; only `ai.NewClient(strong, dbPath, cfg.ClaudePath)` becomes `transport.For("claude").NewQuerier(transport.Options{Config: cfg, DBPath: dbPath})`. Create `internal/repl/modules_ext_test.go` (`package repl_test`, blank import of `internal/harness/all`): without it `transport.For("claude")` panics in repl's tests once `ai` no longer pulls the module in. Test `TestREPL_FallbackStaysClaude` (config `ai.provider: codex`, no AIProvider → a Claude client with the strong Claude model).
- The other importers of `transport` (`go list` today: `cmd`, `internal/daemon`, `internal/transporttest`) already register the modules in their tests (`cmd/testmain_test.go`, `internal/daemon/daemon_test.go`, `internal/transporttest/registry_test.go` import `harness/all` or the modules); the task re-checks with `go list -f '{{.ImportPath}} {{.Imports}} {{.TestImports}}' ./... | grep providers/transport` and adds a `modules_ext_test.go` to any new one.
- Modify `cmd/transport_wiring.go` (`ai.NewClient` → `claude.NewClient`, `q.(*ai.Client)` → `*claude.Client`, `digest.NewClaudeGenerator` → the module's), and any `cmd` file that already imports the module and names the client; `cmd/generator.go` goes through transport (it does not import the module).
- Modify test callers: `internal/digest/{fallback,pipeline_extra,image_capable}_test.go`, `internal/transporttest/{adapters,matrix}_test.go`, `internal/automations/*_test.go`, `cmd/chat_builtin_gate_test.go`, `cmd/chat_child_sandbox_test.go`, `internal/ai/*_test.go` leftovers, `internal/slacklive/step_names_test.go` — use the module (tests may import it) or a fake.
- Modify `internal/transporttest/guard_test.go`: add `internal/harness/claude` to `adapterDirs` (decision #129); `docs/inventory/llm-transport.md`, `docs/inventory/files.md`, `docs/inventory/quick-connections.md`, `docs/inventory/README.md`.
- Tests: `TestTransport_ModuleWithoutConstructorsReported`, `TestREPL_FallbackStaysClaude`, `TestBuildMCPConfig_ZeroExternalUnchanged` (moved, unchanged); `TestLLMTRANSPORT01_*`, `cmd/transport_wiring_test.go`, `matrix.golden` byte-identical.

- [ ] Step 1: write `TestTransport_ModuleWithoutConstructorsReported` and `TestREPL_FallbackStaysClaude` → FAIL (undefined).
- [ ] Step 2: move digest and ai Claude files, transport seam, repl, cmd wiring, test callers in one working-tree change; `go build ./... && go vet ./...`.
- [ ] Step 3: `go list -deps ./internal/ai ./internal/digest ./internal/providers/transport ./internal/repl | grep harness/claude` prints nothing.
- [ ] Step 4: `go test ./internal/ai/... ./internal/digest/... ./internal/harness/... ./internal/repl/... ./internal/providers/... ./internal/transporttest/... ./internal/automations/... ./internal/slacklive/... ./internal/daemon/... ./internal/inventory` + `go test ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry|ChatBuiltin|ChildSandbox'`.
- [ ] Step 5: shrink + guards; commit `refactor(harness): claude generator and CLI client move into the module, transport builds every provider through its module (#3000)`.

## Task 4: Claude chat backend, translator, claude.ai mode and connectors into the module

**Depends on:** Task 3.

**Files:**
- Modify `internal/chat/gate.go`, `stream_gate.go`: the gate writes through `controlWriter` (spec "Chat decoupling") instead of `*claudeProc`; `TestGate_ClosedWriterDenies` in chat.
- Modify `internal/chat/claude_translate.go` → rename `ClassifyClaudeError` to `ClassifyErrorText` (body unchanged, stays in chat in a file of its own, its tests renamed only); `session.go`, `failure_code.go` callers renamed.
- Rename `chat.ClaudeOptions` → `chat.ProcessOptions` (fields unchanged; stays in chat); `cmd/ai_session_gate.go`, `cmd/chat_workdir.go` follow.
- Split `internal/chat/claudeai.go`: `ClaudeAIMode`, `ClaudeAIAvailability`, `claudeAIOffUses`, `claudeAIPolicyOff`, `envValue` stay in chat (names unchanged); `ClaudeAIAvailability` calls the login check through a new `chat.LoginEnv` seam looked up on the provider's module (missing → off, `TestClaudeAIAvailability_NoLoginSeamIsOff`); the Claude module implements `LoginEnv`; `claudeAIEnv` and its test cases (with their own `envValue` copy) move to the module (`chat_claudeai_env.go`); `go list -deps ./internal/chat` must not list the module.
- Move `internal/chat/claude_backend.go`, `claude_translate.go`, `connectors.go` and their tests (`claude_*_test.go`, `claudeai_test.go`, `connectors_test.go`, `claude_ai_live_test.go`, the Claude parts of `gate_test.go`, `prompt_test.go`, `fake_claude_test.go`, `usage_event_test.go`, `controlproto_test.go`) into the module (`chat_backend.go`, `chat_translate.go`, `chat_connectors.go`).
- Export, with neutral names, the chat helpers the backend needs (or copy a helper of a few lines); `chat.NewClaudeBackend` → `claude.NewChatBackend(opts chat.ProcessOptions)`.
- The generic session reaches the connector catalog through an optional interface on `chat.Backend`.
- Create `internal/chat/modules_ext_test.go` (`package chat_test`, blank import of `internal/harness/all`): the staying `ClaudeAIAvailability` cases and session/gate tests see the module.
- Modify `cmd/transport_wiring.go`, `internal/transporttest/guard_test.go` (`adapterFiles` drops the two moved files), `internal/llmusage/leaves_test.go` (`chat.startClaudeProcess` → `claude.startClaudeProcess`), `docs/inventory/chat.md`.

- [ ] Step 1: gate writer interface + `TestGate_ClosedWriterDenies` while the backend is still in chat; `go test ./internal/chat/...`; commit.
- [ ] Step 2: classifier and options renames; `go test ./internal/chat/... ./cmd -run 'Chat|Session'`; commit.
- [ ] Step 3: move backend/translator/claudeai/connectors; `go test ./internal/chat/... ./internal/harness/claude/... ./internal/llmusage/... ./internal/transporttest/... ./internal/inventory` + `go test ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry|ChatBuiltin|ChildSandbox'`.
- [ ] Step 4: shrink + guards; commit `refactor(harness): claude chat backend moves into the module (#3000)`.

## Task 5: full gate and merge

**Depends on:** Tasks 1–4.

(Spec Task numbers: spec 3+4 = plan 3, spec 5 = plan 4.)

- [ ] `make test`, `make lint-all` (if golangci refuses because another session runs it in parallel: `bash scripts/lint-go.sh --allow-parallel-runners ./...`, as the owner's brief allows), `bash scripts/leak-check.sh`, `go test ./cmd/... -timeout 30m`, the other `.github/workflows/*.yml` jobs run locally. `make test-swift` runs once although no Swift changed (gate rule); a job that cannot run locally is named.
- [ ] `docs/features/adding-a-harness.md` and its `docs/features/README.md` summary: update only the lines that name a moved Claude path or type (CLAUDE.md: a change that overturns a summarised contract updates the summary); `grep -n 'chat/claude_backend\|ai/client.go\|digest/generator.go\|agentlog/claude' docs/features/` decides — nothing to edit if it finds nothing.
- [ ] Merge into `feature/harness-modules` in the umbrella worktree (`git pull --ff-only`, `git merge --no-ff`, push).
