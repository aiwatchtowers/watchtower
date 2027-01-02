# The harness registry outside Go

How a harness module reaches the Desktop, the phone, the plan-usage page and the conformance suite without code that names it. The checklist is [adding-a-harness.md](adding-a-harness.md).

## The registry on the Swift side

`watchtower agents --json` (`internal/harness/agentsjson`, `cmd/agents_registry.go`; spec `docs/superpowers/specs/2026-12-13-harness-modules-design.md`, "Data to Swift") prints one document `{v, default_agent, default_provider, primary_agent, primary_provider, harnesses[]}` built from the registered modules only.

- `default_agent`/`default_provider` are the owner's configured defaults (`workbench.default_agent`, `ai.provider`). An unknown configured id stays as written and is refused where it would start.
- `primary_agent`/`primary_provider` are the registry's first session agent and first LLM provider, whatever is configured (`AgentKind.primary`, `AgentRegistry.primaryProvider`).
- Each row: names, roles, caps, `setup`, session profile, `launch_pending`, launch recipe, plan-usage row, copy and `tool_classes` (tool name → neutral class).
- `launch_pending` is the reason of `harness.LaunchPending`, `""` for an agent that can start. The Desktop's choice lists offer only `AgentKind.launchable`; a configured default that is pending is refused with the reason, never run as another agent.
- The bare `agents` command skips the root's schema check and opens no database.

**Generated copies.** `make gen-agents` writes the same document without this machine's state: `agent_capabilities.json` (twice), `AgentRegistryBundled.generated.swift`, `AgentFixtures.generated.swift`, `SignInCommands.generated.swift` in `WatchtowerChatText` (the command the chat's "not signed in" error names: `harness.SignInCommand`, the module's `LoginArgv`) and `module_rows.json`. `TestGenAgentsUpToDate` and `make gen-interface-check` fail on a stale one.

**Swift names no agent.** `AgentKind` is a registry id, and `DataSessionAgent` reads everything off the row: the setup tile (`AgentSetup`: product name, install and sign-in commands, login help probe, config key for a picked executable, installer's folders, update per install kind), the launch, the lookup. `AgentKindRegistryTests` (Desktop) and `AgentSessionCapabilitiesTests` (Kit) pin the rows to Go. An older app that meets a new kind shows its sessions as not supported (`TerminalSession.Kind.unsupported`; the phone's `agentLabel`), never as Claude Code or a shell.

**Launch through the CLI.** An agent with `launch_via_cli` gets its arguments from `workbench launch-args` before each start and resume (`AgentRow.perSessionLaunch`). Three sentences in `start_notice` are a Go/Swift pair (`withHookNotice`, `HookNotice.swift`): its hooks did not go in; an earlier conversation could not be checked for; the session started fresh, having none to resume. Every launch removes all copies of them, then adds its own; a sentence's head without its ending is kept as someone else's text. Both sides run `internal/sessionstart/testdata/start_notice.json`.

### Setup and its time limits

`setup` is `{found, path, version, install {brew_cask, npm, native}, login {argv}, auth {state, detail}}`. `AgentKindRegistryTests.testEveryKindHasSetup` fails until a new agent fills its setup.

- `install` comes from `Setup.InstallRecipe` (null for a way the module does not offer); `login.argv` is `Setup.LoginArgv` as declared, command name first, with no binary lookup. `version` and `auth.detail` are null: nothing probes them.
- `found`, `path` and `auth` are in the live document only: every module's `Setup.Binary` first, all at once, then one `AuthStatus` each, at once too. So both read the `Env` only and are safe to call from several goroutines.
- The sign-in probes share one 10 s budget (`authBudget`), which the lookups spend nothing of. A probe past it reads `unknown` and the other rows stay.
- The `agents` command alone caps the login shells of its lookups, through `Env.LoginShell`. A module whose lookup runs one passes that limit to `harness.LoginShellPATH` or `LoginShellWhich`, which kill the shell with its process group after `harness.LoginShellTimeout` (5 s) or when the command's context ends. It then reads as a failed lookup, and the module keeps no answer of a limited lookup.
- Without a limit (the daemon, every start) Claude Code's and Codex's lookups wait for the shell however slow the profile is; Copilot's and OpenCode's have the 5 s everywhere.
- The login shells of one document's lookups take at most `lookupLimit` (30 s: five, one after another; OpenCode's `--version` calls come on top, see the constant's comment). A module that adds a login shell raises it, and the Desktop's `AgentRegistryLoader.timeout` (45 s) stays above both sums.
- `--skip-auth` leaves out the sign-in question, the rest unchanged. It is not "starts no CLI": OpenCode's lookup still asks `--version`, to skip v1. The Desktop loads the registry with it and reads no sign-in state from here.

### Tool classes

Tool classes replace tool-name checks.

- The Inbox approval wire (`api.Approval.tool_class`) always carries the class (`""` for none). Only an older tower omits it; the reader then falls back to the bundled `tool_classes` and fails closed (a must-see row with no Retry). The chat feed's `FeedAction.tool_class` is omitted for a tool with no class.
- The stored SQL that singles out connector calls (`db.AwaitingOwnerClause`, the stale sweep, the approvals queries) reads the names `internal/harness/all` registers into `db.RegisterConnectorCallTools` at init. With nothing registered a connector row is an ordinary row.
- `ai session`'s gate stores the tool of the one module whose caps carry `AssistantConnectors` (`harness.AssistantConnectorCallTool`).
- JSON rows that carry `claude_ai_tools` also carry the neutral `assistant_connectors` with the same value (`caps.Capabilities`, `chatengine.RoutingProvider`); the old key stays for older readers.

## Plan usage

A harness with its own plan usage needs no host change (`agy` is the example):

- The module implements `harness.PlanUsage`, sets `Caps.Quota` (and `Caps.LLM.Quota`) and fills `plan_usage` in its presentation: title, messages, layout `grouped`, storage `legacy`, `optional` when most owners do not have its CLI. `planusage.ModuleSources` then gives it a poller, a `usage plans` source and a lock file; the `--provider` help comes from the same list.
- Buckets carry namespaced keys (`agy:5h`) and the window's length (`UsageBucket.Window`). The compact layout reads the keys `session`/`weekly_all`, so it stays Claude's.
- A failure is an `OperationError` with a code from `internal/planusage/codes.go`. A new code goes there and into `PlansOperationError.codes` in Swift (`TestPlanUsageCodes_SwiftPublicSetMatches`).
- `plan_usage.notify` stays off: only one row may notify (PLANUSAGE-03).

## The conformance row

Every module is also a row of the conformance suite (`internal/harness/conformance`): the same cells for every module, for each facet it implements.

- **Transport half** (`llm/<level>/…`, `session/…`): the contract suite's own result, read from its `matrix.golden`, not run again, because claude, codex and ollama build no clients of their own (`llmclient.Builder`). A module whose suite rows carry other names lists them in `testdata/conformance/transport_rows`; a row belongs to one module only.
- **Failures** (`failure/<kind>`): typed failures from recorded output, through the module's `ReplayFailure`.
- **Session feed** (`feed/…`): a recorded transcript whole, cut mid-line, and with an unknown record. In `feed/silent-turn` the last answer is made blank, or one of the module's `SilentReplies`, and leaves no entry. `feed/format-version` is a gap that every module whose transcript `internal/sessionfeed` parses declares, since that feed has no format version. A module that reads its chats itself (`sessionfeed.PulledFeed`) must pass it on `feed/newer-format.jsonl`, and has `feed/cursor-resume` and `feed/seq-gap` too, the lost record fetched from a CLI that prints `feed/export.json`.
- **Plan usage** (`planusage/buckets`): through `ReplayPlanUsage`. A module without the `PlanUsage` facet has no such cell, but may declare it with the reason it has no plan limits (OpenCode does).
- **Analytics import**, the **coach's** destination tables and **setup** (`setup/…`) have cells of their own (`analytics_cells.go`, `pulled_analytics_cells.go`, `coach_cells.go`, `setup_cells.go`).

A cell either passes or is named in `Caps.Unsupported` with a reason. An undeclared gap, a declared cell that passes and an unknown name all fail.

1. Add `func TestConformance_<id>(t *testing.T) { runModule(t) }` to `internal/harness/conformance/conformance_test.go` (`TestConformance_EveryModuleHasARow` fails until you do).
2. Record the fixtures under `internal/harness/<id>/testdata/conformance/`.
3. Declare what it cannot pass in `Caps.Unsupported`, then `go test ./internal/harness/conformance -update` and review the `cells.golden` diff.
