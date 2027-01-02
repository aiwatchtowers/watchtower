# Model and provider registry

`internal/providers` is the one source of truth for the AI backends: which exist, what each transport can do, and which model serves each tier. Design: `docs/superpowers/specs/2026-08-18-model-provider-registry-design.md`. Related: [adding-a-harness.md](adding-a-harness.md), [provider-fallback.md](provider-fallback.md), [ai-pipelines.md](ai-pipelines.md).

Parts:

- [model-provider-registry-opencode.md](model-provider-registry-opencode.md): OpenCode as a provider, and how its owner-defined providers are copied.
- [model-provider-registry-agy.md](model-provider-registry-agy.md): Antigravity CLI as a provider.

## The rows

| Id | Kind | Light / strong default | Models come from |
|---|---|---|---|
| `claude` | cli | `haiku` / `opus` | CLI aliases, which follow new releases without a Watchtower release |
| `codex` | cli | `gpt-5.6-luna` / `gpt-5.6-sol` | the models codex-cli lists (`codex debug models`) |
| `ollama` | http | none | the live `GET /v1/models` of the server (Ollama, LM Studio, vLLM) |
| `opencode`, `agy`, `copilot` | cli | see each harness note | the harness module's own row (`caps.ModuleRows`) |

- `registry.go` holds the first three rows. A harness module declares its row itself; a new provider adds none here.
- A module's row stays out of `RoutingRevision` until the config names it (`RevisionWhenUsed`), otherwise each release that adds a provider would change every stored revision.
- **No model names are hardcoded in the Mac app.** Keep it that way: Swift reads `watchtower ai models --json`.

## Which model a tier gets

`providers.ResolveModelsFor(cfg, id)`, per tier: `ai.providers.<id>.models` when that provider has its own block, else `ai.models.light` / `ai.models.strong`, else the old `ai.model` (strong only), else the row's default.

- **Overrides without a provider block belong to the provider configured in the file** (`AIConfig.ConfiguredProvider`, taken at load, never changed by `--provider`). Any other provider gets its own defaults. Without this, a chat switched to Codex would receive a Claude model and fail every message.
- An `ai.model` equal to `config.DefaultAIModel` means "never chosen" and is ignored: old setups wrote it into every config.
- **Pins do not go stale** (`normalizePinnedModel`). A full Claude id (`claude-opus-4-6`) becomes its family alias. A retired Codex `gpt-5` to `gpt-5.5` model becomes the tier's default; the `gpt-5.6-*` pins stay.
- Ollama has no default: unset resolves to empty, and the screens ask the owner to pick. An unset light tier follows strong, so one model configures both.

## Which tier a call gets

- One table: `digest.TierForSource(source)` (`internal/digest/models.go`). An unlisted or untagged source is strong. `digest.channel` is strong and `digest.channel_batch` light: a known inconsistency, left as it is.
- A generator must read the tag with `digest.SourceFromContext`. A locally declared context-key type never matches, and tier routing silently dies (`TestGenerate_TierRoutingHearsDigestSource`).
- `TestTierForSource_EveryGenerateCallIsTagged` (`internal/digest/tier_scan_test.go`) parses every Go file of `internal/` and `cmd/`: each `Generate` call needs a literal source tag, and each strong tag a reason in `allowedStrongSources`. It also fails when it walks too few files, so a wrong root cannot pass.

## Capabilities

Each row carries `Caps` (`providers.Capabilities`, table in the leaf package `internal/providers/caps`, so that `config` can read it). **Consumers read the row, never a provider's name** (LLMTRANSPORT-01).

| Field | Values or meaning | Read by |
|---|---|---|
| `tools` | `none`, `watchtower`, `watchtower+quick_connections` | tool preflight, [quick-connections.md](quick-connections.md) |
| `tool_events`, `text_stream`, `usage`, `cost_reported` | what the stream reports | chat, usage ledger |
| `images`, `pdfs` | attachments | image calls, chat files (`chat.AttachmentCapsOf`) |
| `web_search` | the chat may search | the chat's prompt |
| `read_folder` | `none`; `tools` (Claude's own); `shell_sandbox` (Codex); `folder_tools` (Watchtower's, for module providers) | read-only review (`Caps.ReadsFolder`) |
| `turn_cap`, `interrupt`, `warm_session` | how a run is bounded, stopped, kept | automations, chat |
| `claude_ai_tools` (also written as `assistant_connectors`) | account connectors | [chat-claude-ai-tools.md](chat-claude-ai-tools.md) |
| `reserve_peer` | only seeds the default fallback pair; routing reads `ai.fallback.peers` | `providers.PairsFor`, `ReservePeer` |
| `quota` | reports plan limits | provider health, routing status |
| `connect` | `browser`, `words`, `none`: how the agent can guide a connection | Desktop `ConnectHarnessCatalog.offered`; a missing key reads as `none` |
| `chat_gate` | every tool call of a chat can be held for the owner | folder turns with chat tools |

- **Lookups:** `providers.CapsFor(id)` says whether the id exists. `providers.CapsOf(id)` reads `""` as the default provider and gives an unknown id the empty row.
- `providers.Satisfies(caps, profile)` answers a router's `CheckCapability`. The routed tool path and the automation `agent()` runner also need a CLI child (`providers.RunsChild`).
- Codex searches the web only in the chat session (`codex.Client.SetWebSearch`, cached index). Every other codex run sets it to `disabled`.
- **Dual path:** `ai models --json` carries the row as `capabilities`, and so does a `session_ready` that names its provider. The Desktop decoder is pinned by `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json`, which `TestAIModels_JSONCarriesCapabilities -update` writes.

## Policy

`providers.Allowed(id)` refuses a provider outside the organization's `AllowedAIProviders` (`""` reads as Claude). Every AI path asks it, long-lived clients on each call, and it comes before any capability check (POLICY-02, `TestPolicy_ForbiddenProviderNeverReachableByCapability`). A refusal never falls back to an allowed provider. See [mdm-policy.md](mdm-policy.md).

## How a call is bounded

`providers.InvocationProfile` names the boundary; it is never guessed from missing tool events.

- **`batch_text` and `image`:** no inherited MCP server, hook, shell, app or web tool, while the sign-in home and a custom provider transport stay. Only these two may be replayed (`ReplaySafe`).
- **`review_readonly`** stays outside fallback. **`tool_preflight`** allows a choice of provider only before the child starts. A tool turn or a recipe that has started is never replayed.
- Codex disables each merged MCP server one by one and fails closed on a config file it cannot read. Its feature overrides fit both the boolean and the object schema of codex.
- A CLI that refuses an isolation switch is a `capability` failure (`ProfileStartupFailure`). It is never repaired by dropping the switch.
- Ordinary agent clients and workbench terminals keep their own runtime.

## Failures

`providers.Failure` keeps a typed cause through wrappers: quota, rate limit, overload, auth, model, policy, context, budget, cancelled, timeout, transport, invalid output, capability, unknown. Only `subscription_quota` may lead to a fallback.

- **Claude** counts as out of quota only when the rejected-limit metadata comes with a failed final result. Warnings, paid overage and a successful result do not count. Batch calls use `stream-json --verbose` to see both.
- **Codex** is trusted only in its final CLI envelope, with a narrow fallback on the displayed text, because its event schema keeps only the message.
- Chat events keep the typed cause on the host only; the protocol's wire codes do not change.
- A reset time without a known time zone stays unknown. Scope is the whole installation; `Window` is information, not a model bucket.

### Codex turn errors

Codex reports a failed turn only in its JSON stdout and exits 1 with an empty stderr. `internal/harness/codex/model_errors.go` takes the reason from `turn.failed`, and from a top-level `error` line only when there is none: alone, such a line can be a retry notice.

- The server's envelope is unwrapped, and its type and status stay in the text, so that `digest` still recognises limits and outages.
- Three exact phrases become `*ModelUnavailableError`: "requires a newer version of Codex" (run `codex update` or pick another model), and two for a model that the account does not offer. Such an error never includes stderr, whose transport words would make it look like an outage. There is no automatic fallback.
- **Dual path:** Settings → Test Connection reads the same stdout in `ConnectionTest.codexTurnError` with the same words. Both sides are pinned by `internal/harness/codex/testdata/turn_failures.json` (`TestFailedTurn_SharedFixture`, `ConnectionTestTests`).

## Surfaces

- `watchtower ai models [--json]`: the registry, the resolved models and the live Ollama list. A server that does not answer gives an `error` text and exit 0.
- **Mac:** `AIModelCatalog` (WatchtowerCore) feeds Settings → System → AI: free-text Light and Strong fields with suggestions, the Ollama address, Test Connection.
- **Chat picker:** `ChatRoutingPill` on both devices. **Auto** (an empty model) means the resolved strong model. The Mac fills it from the catalog and `ai routing-status`; the iPhone from the chat list record (`chatengine.RoutingCatalog`), without the live Ollama list. Discuss chats pass no model and let the CLI resolve it.
