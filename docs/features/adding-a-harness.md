# Adding a harness

A harness is either an **LLM transport** (a provider Watchtower calls for
text, tools and chat: today claude, codex, ollama) or a **Workbench session
agent** (a coding agent a terminal session runs: today Claude Code and
Codex CLI). Each starts from one registry entry. The checklist below is
short on purpose: its executable form is the completeness tests, which
name the harness and exactly what it lacks (`harness X: …`), in both
directions — a registered harness missing a piece, and a row somewhere
that names no registered harness. Run them after each step:

```sh
go test ./internal/agentkind ./internal/sessionagent ./internal/providers/...
go test ./internal/transporttest -run 'TestLLMTRANSPORT01|TestTransportSuite'
go test ./cmd -run TestLLMTRANSPORT01
```

The contract behind them is LLMTRANSPORT-01
([docs/inventory/llm-transport.md](../inventory/llm-transport.md)): consumers
decide by capability, never by name, so a new harness needs no consumer
change beyond its capability row.

## A Workbench session agent

1. **Register the kind** in `internal/agentkind`'s `registry`: kind (the
   `terminal_sessions.kind` value), label (`agent_label` of its comments)
   and display name. `Parse`, `SQLKinds`, `Choices` and every refusal text
   follow.
2. **Write the adapter** (`sessionagent.Adapter`) and add it to
   `adapterList`. A kind with no adapter, or an adapter of no kind, panics
   at start with its name.
3. **Capabilities**: a row in `internal/sessionagent/agent_capabilities.json`
   (its `kinds` list and its `agents` row) copied byte for byte to
   `WatchtowerKit/Sources/WatchtowerKit/Resources/agent_capabilities.json`,
   and the phone half in `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`.
   Declare `analytics: false` until an importer reads its transcript.
4. **Signals**: hook specs (`HookSpecs`) that devpack installs, or a
   pull-only signal (`Watch`).
5. **Start**: a launch command, a not-found reason and message, and a wire
   value for the phone.
6. **Schema**: the kind in `terminal_sessions.kind`'s CHECK (a migration
   rebuilds the table; follow the `add-migration` skill).
7. **Provider**: an LLM provider of the same id (policy and
   `workbench.default_agent` treat agent kinds as providers).
8. **Contract suite**: a session row in `internal/transporttest` (`adapters`
   with `Session`, including `installed`), then
   `go test ./internal/transporttest -update`. Every session scenario
   resolves to pass, unsupported (asserted, never skipped) or an open gap.
9. **Native route** (optional; none means every line is pasted): set `Caps.NativeRoute` in the adapter (and its `native_route` in `agent_capabilities.json`, with the Kit copy) (`""`, `claude_socket` or `codex_appserver`; today's kinds are in `internal/sessionagent/caps.go`). A new kind of route adds a constant there, a `lineRoute` in `internal/sessionhost` (`Send(ctx, to, text) nativeResult` returning sent, not-sent or unknown, and `LateConfirmed() bool`) and its case in `routeFor` (`native.go`), which dials only a socket of the same user. The agent's address reaches the host through `RegisterRoute` with the run's `WATCHTOWER_RUN_TOKEN` and `WATCHTOWER_RUN_HOST_SOCKET`: from its SessionStart hook (`registerRoute` in `cmd/workbench_register_route.go`), or from a wrapper like `workbench codex-run` when the hook cannot know the address. The route's conversation must be the row's conversation, or the line pastes. The route's tests follow `route_claude_test.go`/`route_codex_test.go`: confirmation, refusal before any byte, an unconfirmed line (`unknown`), and the late confirmation. Spec and live checks: `docs/features/workbench.md`, "Native session delivery".
10. **Swift**: the Desktop's `AgentKind` case (in the registry's order) and
   its session adapter (`WatchtowerCore/SessionAgent/`, the one exhaustive
   switch in `AgentKind.session`), and the Kit's
   `TerminalSessionState.Agent.knownValues` (the `wire_agent`). Copy the
   fixture into the Kit's Resources. `AgentKindRegistryTests` (Desktop) and
   `AgentSessionCapabilitiesTests` (Kit) fail until the kind, its
   `display_name` and `wire_agent` match the fixture both ways. An older
   app that meets the new kind shows its sessions as not supported
   (`TerminalSession.Kind.unsupported`; the phone's `agentLabel`), never
   as Claude Code or a shell. The adapter also fills its `AgentSetup`
   (`SessionAgent.setup`: the onboarding tile's product name, install and
   sign-in commands, the login help probe, the config key for a picked
   executable, the installer's folders and the update per install kind),
   so onboarding's AI agent section offers the kind without naming it
   (LLMTRANSPORT-01); `AgentKindRegistryTests.testEveryKindHasSetup` fails
   until it is filled.

## An LLM transport

1. **Register the provider** in `internal/providers`' `registry`.
   A provider whose runs draw on the owner's own plan fills `Subscription`
   (agent name, plan, usage limits): the background-AI consent text
   (`watchtower ai background allow`) reads it; a model server leaves it nil.
2. **Capabilities**: its row in `internal/providers/caps`.
3. **Factory**: constructors in `internal/providers/transport`
   (`constructors`) and cmd's wiring in `cmd/transport_wiring.go`
   (`wirings`).
4. **Failures**: a classifier that types its failures
   (`providers.Failure` categories, each mapped by `chat.CodeForFailure`);
   the suite's `fail-*` cells prove it.
5. **Policy**: the organization policy's `AllowedAIProviders` knows the id
   (`internal/policy`, with its Swift twin over `policy_cases.json`).
6. **Contract suite**: suite rows (`adapters` in `internal/transporttest`)
   whose levels together cover every LLM scenario at batch, stream and
   chat, then `-update` the golden.
7. **Desktop**: `ai models --json` carries the row, so Settings' picker,
   the chat's menu and the display names follow; add the case to
   `AIProvider` and the name to `AIModelCatalog.fallbackDisplayName`
   (`ProviderCatalogRegistryTests` and `AIProviderTests` fail until
   they match the Go-written `ai_models_capabilities.json`, regenerated by
   `go test ./cmd -run TestAIModels_JSONCarriesCapabilities -update`).
