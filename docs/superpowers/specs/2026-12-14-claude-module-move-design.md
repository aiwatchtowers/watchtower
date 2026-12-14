# Claude module — move the Claude code of chat, ai, digest and agentlog into `internal/harness/claude`

**Target:** #3000 (under #2967, group #2850). **Date:** 2026-12-14.
**Parent spec:** `docs/superpowers/specs/2026-12-13-harness-modules-design.md` (its Decisions D1–D10, P1–P3 and the phase-0 plan's Global Constraints apply here unchanged).
**Base:** umbrella `feature/harness-modules` @ `23ea8895f` (phase-0 Tasks 1–9 merged; Task 10 Swift runs in parallel, Task 11 strict guard comes after).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The Claude code left outside the module after Task 3 — `internal/chat` `claude_backend` + `claude_translate` + `claudeai`, `internal/ai/client.go` (the Claude CLI client), `internal/digest/generator.go` (the Claude generator), `internal/agentlog/claude.go` — moves into the module as its own phase task. | ask #2523 |
| D2 | Claude and Codex behave exactly as today for the owner; the move is no visible change. | ask #2489 (owner note), parent D7 |
| D3 | Harness code lives only in its own module; the program reaches it through the interface/registry, never by name. | decisions #125, #126 |
| D4 | Guard tests are not weakened; a guard changes only by a path/key update for a moved file (parent Global Constraints) or with the owner's approval through an ask. | ask #2489, parent Global Constraints, decision #129 |
| D5 | The HARNESS-03 baseline (`internal/harness/guard_baseline.txt`) only shrinks: no new line, no raised count. | parent spec "Phase-0 ramp", session brief from #424 |

No new owner decision is proposed here: every behaviour stays as it is, and the only guard edits are path/key updates for moved files and the `adapterDirs` entry decision #129 already approved.

## Why the move is not a plain `git mv`

Recon on the base commit:

- **Three import cycles.** After the move `internal/harness/claude` imports `internal/ai`, `internal/digest`, `internal/chat` and `internal/agentlog`. Two packages those already depend on import the module today:
  - `internal/logredact` (`Body` = `claude.DescribeOutput`), imported by `ai`, `digest`, `chat`;
  - `internal/chat/claudeai.go`, whose claude.ai mode switch `cmd` consults (`ClaudeAIAvailability`, `ClaudeAIMode`) and which imports the module for `claude.LoginOverride`: `cmd/ai_session_gate.go` does not import the module, so the switch cannot simply move (new baseline line) and `chat` cannot import the moved module (cycle);
  - `internal/devpack` (`claudeHookSpec` reads `claude.HookSpecs()`, `claude.New()`, `WorkbenchAgent = claude.ID`), reached through `chat → tools → devpack`.
- **No new import lines.** `internal/providers/transport/transport.go` (`digest.NewClaudeGenerator`, `ai.NewClient`) and `internal/repl/repl.go` (`ai.NewClient` fallback) do not import the module today; importing it would add a baseline line (D5). They must reach the Claude constructors through the registry. Of the `cmd` files only `cmd/transport_wiring.go` builds the moved objects, and it already imports the module (baseline line exists), so it calls them as `claude.X`. `cmd/ai_session_gate.go` and `cmd/chat_workdir.go` do not import the module and name only the backend's options type (`chat.ClaudeOptions`): that type stays in `chat` under a neutral name (see "Chat decoupling"), so neither file gains an import.
- **Chat is coupled both ways.** The warm Claude backend uses ~50 unexported names of `chat` (`errorEvent`, `decodeObject`, `answerControl`, `newGate`, `connectorCatalog`, …), and generic chat code names the backend: `gate.go` (16× `claudeProc`), `stream_gate.go`, `connectors.go` (`claudeBackend`, `claudeProc`), `session.go` and `failure_code.go` (`ClassifyClaudeError`).
- **agentlog's scanner calls `ParseClaude` directly** (`scan.go:478`), the same shape the Codex move solved with a host-declared seam (`agentlog.CodexRollouts` + `harness.Lookup`).

## Design

### Layout after the move

```
internal/harness/claude/
  client.go, client_streamjson.go, llmusage_record.go   ← internal/ai (Claude CLI client: Client, NewClient, args, stream-json, recordClaude)
  generator.go, generator_image.go, generator_usage.go  ← internal/digest (ClaudeGenerator, image path, its llmusage record)
  chat_backend.go, chat_translate.go, chat_claudeai.go, chat_connectors.go
                                                        ← internal/chat (warm backend, stream translator, claude.ai mode, connector catalog)
  analytics.go, analytics_tools.go                      ← internal/agentlog (transcript parser + tool pairing)
  (their tests move with them; file names are the builder's call)
```

What stays in the host packages is the generic side they already own: `ai.Provider`, `ai.StreamChunk`, `ai.ConfigureChild`, `ai.ExternalMCPServer` and the chat built-in tool lists whose names carry no harness word (`ChatBuiltinTools`, `SessionBuiltins`, …: they are used by files that do not import the module, and the guard does not flag them — moving them is Task 11's call); `digest.Generator`/`Usage`; `chat.Backend`, `chat.Event`, `chat.ProcessOptions` (today's `ClaudeOptions`), `chat.ClassifyErrorText` (today's `ClassifyClaudeError`), `chat.AccountToolsMode`/`AccountToolsAvailability` (a neutral options type and a dispatcher only; every claude.ai rule moves, see "Chat decoupling"), the permission gate, the control-protocol parser, attachments; `agentlog.ParseResult`/`ParseOptions` and the scanner.

### Cycle breaks (Task 1)

- **logredact:** `DescribeOutput` (and `classifyOutput`) is a generic "fingerprint unparseable CLI output" helper with no Claude knowledge; it moves into `logredact` as the canonical `logredact.Body`. The module and every caller use `logredact.Body`; `logredact` no longer imports the module. Output bytes identical (its tests move along).
- **devpack:** devpack declares a host seam, as agentlog does for Codex:

  ```go
  // WorkbenchHooks is the module devpack installs a workbench folder for: its hook table.
  type WorkbenchHooks interface {
      HookSpecs() []sessionagent.HookSpec
  }
  ```

  The choice of workbench agent is explicit, not "whoever implements the method": the Claude module's `init` calls `devpack.UseWorkbenchHooks(ID, hooks)` (the module may import devpack once devpack no longer imports it; no package devpack depends on imports the module). devpack keeps the one registration; a second call panics at `init` naming both ids, so another module lifting a `HookSpecs` method onto itself (Codex has one on its session adapter today) changes nothing. The table is built lazily (`sync.OnceValues`) on first use, because module `init` runs after devpack's package vars. The package-level spec vars (`sessionStartSpec`, `stopSpec`, `stateHookSpecs`, `askGuardSpec`, …) become fields of one lazily built table; `WorkbenchAgent` (a const today) becomes `WorkbenchAgent() harness.ID`. The generic event of a legacy line is read through `harness.SessionAgent.LegacyHookCommands()` of the registered id's module (`harness.Lookup`), as today. Install output (settings JSON, hook lines) is byte-identical: the existing devpack goldens and `TestHookLegacyCommandAliases` prove it. devpack's internal tests get the real module by an external test file (`package devpack_test`, blank import of `internal/harness/all`), which is legal where an internal import would cycle.

### Seams for the files that may not import the module (Tasks 3, 4)

`internal/providers/transport` stops keeping its own constructor table (today's `constructors` map: `claude`, `codex`, `ollama`, each a pair of functions in `transport.go`). It declares the pair as a host interface and finds it on the module registered under the provider id it builds for, for **every** provider — one construction path, no Claude-only branch:

```go
// Constructors is a module's LLM constructors; Options is today's transport.Options.
type Constructors interface {
    NewGenerator(o Options) digest.Generator
    NewQuerier(o Options) ai.Provider
}
```

Each of the three modules implements it with today's function bodies moved verbatim (`newClaudeGenerator`/`newClaudeQuerier` into `harness/claude`, the Codex pair into `harness/codex`, the Ollama pair into `harness/ollama`); `Options.models`/`model` are exported (`Models`, `Model`) so the bodies keep resolving tiers the same way. `For` replaces the map lookup with `harness.Lookup(id)` + `harness.As[Constructors]`; `CheckConstructors` checks the same thing against the registered modules, so a registry provider without a module that builds it is still the panic in `For` and the failure `CheckConstructors` reports today (`TestLLMTRANSPORT01_*`, `cmd/transport_wiring_test.go`). `transport.go` then imports neither `codex` nor `ollama` (both baseline import lines go). Its own tests see the modules through an external test file (`package transport_test`, blank import of `internal/harness/all`), which is legal where an internal import would cycle.

`repl` keeps today's fallback exactly: with no `deps.AIProvider` it still checks `providers.Allowed("claude")` and still builds **Claude** with the strong Claude model and `cfg.ClaudePath`, whatever `cfg.AI.Provider` says — only the call changes from `ai.NewClient(strong, dbPath, cfg.ClaudePath)` to `transport.For("claude").NewQuerier(transport.Options{Config: cfg, DBPath: dbPath})`, which builds the same client (the querier's model is the strong tier; the other options are zero, as the fallback sets none). The `"claude"` literals there are today's (baseline count unchanged or lower).

### Chat decoupling (Task 5)

- The permission gate stays generic in `chat` and stops naming the backend's process: it takes a narrow writer interface (`controlWriter`: write one control-response line, report closed) that the Claude process implements in the module. `stream_gate.go` the same.
- `connectors.go` (the claude.ai connector catalog over Claude's control protocol) is Claude's (parent spec: "the claude.ai connector feature: its code moves into the Claude module") and moves with the backend; the generic chat session reaches it only through an optional interface on `chat.Backend` it already type-asserts for other optional abilities.
- `ClassifyClaudeError` does not split: the whole function (session-lost, auth, rate-limit, provider-unavailable, catch-all internal; `containsAny`, `httpStatusRe`) is already the text classifier the generic session (`session.go`, `failure_code.go`) applies to any backend's error. It stays in `chat`, body unchanged, renamed `ClassifyErrorText`; the moved translator and backend call `chat.ClassifyErrorText`. No rule moves, no rule changes; its tests stay in `chat`.
- The unexported chat helpers the backend needs are exported under neutral names or the backend keeps its own copy when it is a few lines; the builder picks per helper, but no exported name may carry a harness word.
- `claudeai.go` moves whole into the module (`chat_claudeai.go`): `claudeAIOffUses`, the surface and login rules of `ClaudeAIAvailability`, `claudeAIEnv`, `envValue`, with their tests (only the policy reason constant stays in `chat` as `accountToolsPolicyOff`, same text, because the policy check stays first in the dispatcher). What `chat` keeps is neutral plumbing the host needs to call it without naming the module:

  ```go
  // AccountToolsMode is the options field that turns on a backend's account tools (today's ClaudeAIMode, fields unchanged).
  type AccountToolsMode struct { On, Connectors bool; Sandbox *ChildSandbox }

  // AccountTools is a module that decides whether a chat session may run with its account tools.
  type AccountTools interface {
      AccountToolsAvailability(env []string, surface string) (on bool, reason string)
  }

  // AccountToolsAvailability is today's ClaudeAIAvailability, same order of checks.
  func AccountToolsAvailability(env []string, provider, surface string) (on bool, reason string)
  ```

  `chat.AccountToolsAvailability` runs today's first two checks unchanged (organization policy `AllowClaudeAITools` → `claudeAIPolicyOff`; `providers.CapsOf(provider).AssistantConnectors` → "claude.ai tools need the Claude provider."), then asks the module registered under `provider` (`harness.Lookup` + `harness.As[AccountTools]`) for the rest. The Claude module's method holds today's remaining checks in today's order — main surface only ("claude.ai tools are available in the main chat only."), then `LoginOverride` ("claude.ai tools need a claude.ai login; this chat uses …") — with byte-identical reason strings, so the prompt and the Settings sidecar read the same text. A provider whose caps allow connectors but whose module is not registered or lacks the seam (a binary without `harness/all`; impossible in the shipped binaries) gets the mode **off**, fail-closed, with the caps reason text, never on. Renames are Go identifiers only (`ClaudeAIMode` → `AccountToolsMode`, `ClaudeAIAvailability` → `AccountToolsAvailability`, options field `ClaudeAI` → `AccountTools`); no config key (`ai.claude_ai.*`), CLI flag, JSON/sidecar field or user-visible string changes. `cmd/ai_session_gate.go` and `cmd/ai_session.go` call the neutral names, so their `ClaudeAI*` ident lines leave the baseline and no import is added; `claudeai.go`'s own baseline lines leave with the file. The availability cases of `claudeai_test.go` move with the rules and run against the module's method; `chat` gets one dispatcher test set (policy off, caps off, module missing, module answers) against a test registry.
- The backend's options type stays in `chat`, renamed `chat.ProcessOptions` (fields unchanged): `cmd/ai_session_gate.go` (`withClaudeAI`, `withChatBuiltins`) and `cmd/chat_workdir.go` (`withoutBuiltins`) build it without importing the module, and their `ClaudeOptions` ident lines drop out of the baseline. `cmd/transport_wiring.go` builds the backend as `claude.NewChatBackend(opts chat.ProcessOptions)`.

### agentlog (Task 2)

`agentlog` declares `ClaudeTranscripts` (`ParseAnalytics(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error)`) and `ErrNoClaudeModule`, mirroring `CodexRollouts`/`ErrNoCodexModule`; `scan.go` calls `parseClaude` through `harness.Lookup` of the transcript's agent id. The parser and tool pairing move to the module; rows written are byte-identical.

### Tests that need a registered module

A host package whose own (internal) tests reach a module through one of the seams above cannot import the module in those tests: that is the cycle the seam removes. Each such package gets one external test file, `modules_ext_test.go` (`package <pkg>_test`, `import _ "watchtower/internal/harness/all"`). It compiles into the same test binary, so the modules register before any test runs and the internal tests see them unchanged. The packages: `internal/devpack` (Task 1), `internal/agentlog` (Task 2, scanner tests over Claude transcripts), `internal/providers/transport` (Task 3), `internal/chat` (Task 5: the session/gate tests that build a backend). The fail-closed and panic tests of the seams use a test-only registry or reset hook, not the global one.

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| devpack table lookup | no module called `UseWorkbenchHooks` (a binary or test without `harness/all`) | panic naming the missing registration on first use — the same class as today's "the claude session adapter has no … hook" programming-error panic; never a silent empty install | `TestWorkbenchHooks_NoneRegisteredPanics` |
| devpack registration | a second module calls `UseWorkbenchHooks` | panic at `init` naming both ids | `TestWorkbenchHooks_SecondRegistrationPanics` |
| devpack lazy table | first use from two goroutines | `sync.OnceValues`: one build, both see the same table | `-race` run of the devpack suite |
| agentlog seam | Claude module not registered | `ErrNoClaudeModule`, returned for that file as a parse error is today: nothing stored, the file's offset unchanged, the next scan retries it | `TestScan_NoClaudeModuleLeavesCursor` |
| agentlog scan | host closed / killed mid-scan, restart | unchanged from today: `storeSlice` commits each slice's rows with its offset (and yields when another writer moved the offset); a restart re-reads from the last committed offset | existing `scan_test.go` cursor tests, moved paths only |
| transport seam | a registry provider whose module is not registered or does not implement `Constructors` (a binary without `harness/all`) | unchanged class: `For` panics "no constructors for provider <id>" and `CheckConstructors` reports it, as for a missing map row today; never another provider's transport | `TestTransport_ModuleWithoutConstructorsReported` (test registry) + existing `TestLLMTRANSPORT01_*` |
| transport seam | unknown id | unchanged: `providers.ByID` / P1 rules decide before the seam is asked | existing `TestHARNESS02_UnknownIDNeverFallsBack` |
| chat warm backend | Claude child dies mid-turn, host closes, chat restarted | unchanged (same code, new package): the turn ends with the typed failure, the next turn starts a new child; the gate answers deny on a closed writer | existing `claude_backend_test.go`/`gate_test.go` scenarios, moved; `TestGate_ClosedWriterDenies` stays in `chat` against the new interface |
| `chat` account-tools seam | caps allow connectors but no module implements `AccountTools` | mode off (fail-closed), the caps reason text | `TestAccountToolsAvailability_NoModuleIsOff` (test registry) |
| `repl` fallback | no `deps.AIProvider`, configured provider is Codex/Ollama | still Claude, as today | `TestREPL_FallbackStaysClaude` (config with `ai.provider: codex` → a Claude client with the strong Claude model) |
| `repl` fallback | Claude refused by policy | today's refusing provider, unchanged | existing policy test |

The move adds no process, no file, no table and no persisted state: no new crash-mid-write path exists beyond the ones above.

## Writers of the same data and who wins

| Data | Writers | Rule |
|---|---|---|
| `llm_usage` rows of Claude calls | the moved `recordClaude` (generator, client, chat translator) — the same functions, one per call | unchanged: each call records once in the process that made it; `TestLLMUSAGE*` leaves test keeps the exemption list exact |
| `agentlog` file/session rows | the scanner (one per process, under its existing lock), now calling the parser through the seam | unchanged: one writer; the parser does not write |
| workbench hook config files | devpack install/repair, the user, Claude Code | unchanged: devpack merges its own entries and never removes foreign ones |
| devpack's spec table | built once per process, read-only after | `sync.OnceValues`; no writer after the build |

## Guard and inventory tests touched

| Guard | Breaks? | Fix |
|---|---|---|
| `internal/harness/guard_test.go` HARNESS-03 + `guard_baseline.txt` | no — lines for moved files vanish | run `-harness03.shrink`; the lines of `internal/chat/{claude_backend,claude_translate}.go`, all of `internal/chat/claudeai.go`'s lines (the file leaves `chat`), `internal/ai/{client,client_streamjson,llmusage_record}.go`, `internal/digest/{generator,image,llmusage_record}.go`, `internal/agentlog/{claude,claude_tools}.go` (101 lines), `internal/logredact/logredact.go` (2), `internal/devpack/workbench_settings.go` (4) go away, plus `transport.go`'s `codex`/`ollama` import lines and the `ClaudeAI*` ident lines of `cmd/ai_session_gate.go`/`cmd/ai_session.go` (renamed to the neutral `AccountTools*`) and the `ClaudeOptions` ident lines of `cmd/ai_session_gate.go`/`cmd/chat_workdir.go`; counts in `chat/gate.go`, `stream_gate.go`, `connectors.go`, `session.go`, `failure_code.go`, `agentlog/scan.go`, `providers/transport/transport.go`, `repl/repl.go`, `cmd/transport_wiring.go` only drop. `TestHARNESS03_BaselineOnlyShrinks` proves no line is added. |
| `transporttest/guard_test.go` LLMTRANSPORT-01 `adapterDirs` / `adapterFiles` | yes — `adapterFiles` names `chat/claude_backend.go`, `chat/claude_translate.go`, which no longer exist | remove the two moved files from `adapterFiles` (path update for a moved file); add `internal/harness/claude` to `adapterDirs` (approved by decision #129: `adapterDirs` → `internal/harness/*`); `llmtransport_allow.txt` only shrinks |
| `llmusage/leaves_test.go` `knownNonLLMExec` key `chat.startClaudeProcess` | yes — key moves | key becomes `claude.startClaudeProcess` (same function, same exemption, parent spec rule) |
| `daemon/bgai_spawn_test.go` `modelLeafImports` | no — already lists `internal/harness/claude`, `ai`, `digest` | — |
| `hub/bgai_boundary_test.go` | no — already bans `internal/harness/...` | — |
| `inventory/guard_test.go` (every `path_test.go::TestName` in `docs/inventory` exists) | yes — references to moved tests: `agent-analytics.md` (`agentlog/claude_test.go`, `claude_tools_test.go`), `chat.md` (`chat/claude_backend_test.go`, `claude_translate_test.go`, `claudeai_test.go`), `quick-connections.md` (`ai/client_test.go`), `files.md` (`ai/files01_test.go`, `digest/generator_files01_test.go` if they move), `llm-transport.md` module list | each task edits the references to the tests it moves in the same commit; test names and bodies unchanged |
| FILES01 guards (`ai/files01_test.go`, `digest/generator_files01_test.go`) | moved with the code they guard | assertions unchanged; inventory path updated |
| `transporttest` suite (`adapters_test.go`, `matrix_test.go`, `matrix.golden`) | constructor names change | test files call `claude.NewClient`/`claude.NewGenerator` (tests may import modules); `matrix.golden` byte-identical |
| `cmd -run 'LLMTRANSPORT01\|Wiring\|SessionAgentEntry'` | no assertion change | must stay green after each task |
| devpack install goldens, `TestHookLegacyCommandAliases` | no | prove the lazy table writes byte-identical hooks |
| `docs/inventory/chat.md` entries on the Claude chat contracts (CHAT-05 sandbox, no setting sources, claude.ai tools off reasons) | no contract change | path references only |

## Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| logredact and devpack no longer import the module; hook install byte-identical | 1 | devpack goldens, `TestHookLegacyCommandAliases`, `TestWorkbenchHooks_NoneRegisteredPanics`, `TestWorkbenchHooks_SecondRegistrationPanics`, moved `DescribeOutput` tests |
| Claude transcript parser lives in the module; analytics rows unchanged | 2 | moved `claude_test.go`/`claude_tools_test.go` (inventory guards), `scan_test.go`, `TestScan_NoClaudeModuleLeavesCursor` |
| One construction path: transport builds every provider through its module's `Constructors`; Claude digest generator in the module | 3 | moved generator tests incl. FILES01 and llmusage, `transporttest` suite + `matrix.golden`, `TestTransport_ModuleWithoutConstructorsReported`, `TestLLMTRANSPORT01_*` |
| Claude CLI client in the module; the REPL fallback still runs Claude | 4 | moved `ai/client*_test.go`, `TestBuildMCPConfig_ZeroExternalUnchanged` (inventory), `TestREPL_FallbackStaysClaude`, `cmd -run 'LLMTRANSPORT01\|Wiring'` |
| Warm Claude chat backend, translator, the whole claude.ai mode (rules, reasons, child env) and connectors in the module; gate generic; `chat` keeps only the neutral `AccountToolsMode`/`AccountToolsAvailability` dispatcher and the error classifier, and no longer imports the module | 5 | `TestAccountToolsAvailability_NoModuleIsOff` and the dispatcher cases, moved availability cases (byte-identical reasons), `go list -deps ./internal/chat` without the module, `ClassifyErrorText` tests (today's `ClassifyClaudeError` cases, renamed only), moved chat tests (inventory-pinned ones by name), `TestGate_ClosedWriterDenies`, `cmd/chat_builtin_gate_test.go`, `cmd/chat_child_sandbox_test.go` |
| Baseline only shrinks, no guard weakened | every task | `TestHARNESS03_BaselineOnlyShrinks`, LLMTRANSPORT-01, `inventory` guard |
| No visible change | every task | the full gate before the merge into the umbrella: `make test`, `make test-swift`, `make lint-all`, leak check, every workflow job |

## Order

Task 1 first (both cycles); Task 2 (agentlog) is independent and may run in parallel with Task 1. Then 3 → 4 → 5 in order: 3 and 4 both touch `providers/transport`, and 5's backend uses names 4 moves. One branch (`wt/3000-claude-module`), one merge into the umbrella after the full gate.

## Left to the builder

- New file names inside the module and per-helper export-vs-copy in Task 5 (no harness word in any exported host name).
