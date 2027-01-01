# OpenCode as a harness

OpenCode 2 (`opencode`) is an LLM provider and a Workbench session agent (kind `opencode`). This note covers the calls and lists the module's files and gaps. Sessions are in [opencode-harness-session.md](opencode-harness-session.md).

- Spec: [opencode-harness-design](../superpowers/specs/2026-12-13-opencode-harness-design.md). User view: [OpenCode](../guide/features/workbench/opencode.md). The general rules: [adding-a-harness.md](adding-a-harness.md).
- Known facts about OpenCode come from captures of version 2.5.1 in `internal/harness/opencode/testdata/l0` and `l1live`, each with a `FINDINGS.md`. Most were made with a stub provider, so the shapes are OpenCode's own and the model's words are not.

## What works

| Area | With OpenCode |
|---|---|
| Watchtower's own AI calls | text and images, tools over MCP, reading a folder, token usage and reported cost |
| Not in calls | PDF, web search, Quick Connections, an approval gate for OpenCode's own tools, reserve provider, plan limits |
| Workbench sessions | the brief as a file, state, board, asks, comments, resume, Workchat, AI title, analytics, coach and tuning, Watchman |
| Not in sessions | permission answers and Interrupt from the phone, idle notices |

Every gap is declared with its reason in `conformance.go` (`unsupported`).

## Where the code is

| Path in `internal/harness/opencode/` | What |
|---|---|
| `module.go` | registration, capabilities, provider row |
| `setup.go`, `models.go`, `presentation.go` | binary (v1 counts as not installed), sign-in check, install and update lines, typing profile |
| `llm.go`, `chat.go`, `clients.go`, `usage.go`, `failure.go`, `gate.go` | the calls |
| `isolation.go`, `providercopy.go`, `providers.go` | the private config folder of a call |
| `session.go`, `prepare.go`, `ownerconfig.go`, `permissions.go` | a session's launch and config folder |
| `plugin.go`, `plugin/watchtower/index.ts`, `normalize.go` | the plugin and its events |
| `feed.go`, `feedlog.go`, `feedexport.go`, `feedmap.go`, `feedmerge.go`, `feedhold.go`, `feedkid.go` | the Workchat feed |
| `analytics.go`, `analytics_export.go`, `coach.go` | analytics import, instruction and skill folders |

`internal/harness/acpkit` holds the ACP process and session, shared with Copilot.

## A call

- One process per call: `opencode acp`, one session, one prompt, then the process group is killed.
- A chat (`Client`) keeps its process and session between turns. A restart, a lost process, a failed or interrupted turn, or a change of tools, environment or provider definitions starts a new session without memory. The chat so far is then sent ahead of the message, cut to 24,000 characters with the oldest dropped (`TestOpenCodeChatReplay`). A one-shot call cannot be resumed.
- **A folder** (`SetReadFolder`): the call gets one MCP server, `watchtower mcp --read-folder`. OpenCode's own file tools stay closed and it does not run in the folder. The call has a process of its own, also in a chat. Before OpenCode is closed the server must still live (`acpkit.ToolServerAlive`), else the turn fails as `transport`. Limits: [adding-a-harness.md](adding-a-harness.md), "Reading a folder".

## The private config folder

- A call never runs on the owner's config. `OPENCODE_CONFIG_DIR` points at a folder under `<workspace>/harness/`:
  - `opencode-llm`: no tools.
  - `opencode-llm-tools`: only `watchtower_*`.
  - `opencode-llm-gated`: a list of tools, each of which asks. No caller uses it (`Client.SetGate`).
- The gated folder always has a hash of its content as a suffix, and the others have one when providers are copied. So an older Watchtower that still runs cannot write its rules over newer ones (`TestOpenCodeGatedFolderIsNamedByItsRules`).
- The folder replaces OpenCode's global config folder. The sign-in is in OpenCode's data folder and is kept. The call runs in a new empty 0700 folder, so no project config is read.
- When the folder cannot be made the call fails (`ErrIsolationUnavailable`). **It never falls back to the owner's config.**
- On the first sign of a tool outside the set OpenCode is killed and the call fails as Capability, with no replay or reroute. That tool may already have run once.
- A connection test keeps the same files in a temporary `wt-agent-call-*` folder, so it works before there is a workspace.
- **A wildcard `ask` does not ask for everything.** OpenCode runs its own tools (`opencode_*`, `automation_*`, `execute` with plain code) without a question under it. So a gated call denies all and asks for a list (`gatedActions`, `TestOpenCodeL1GateRules`).

### What is copied from the owner's config

- Only the provider definitions of the global `opencode.json` and `opencode.jsonc` (`provider` and `providers`; for one id in both sections of a file only `providers` counts). No tools, MCP servers, plugins, agents or default model.
- Each key must be `{env:NAME}` or `{file:path}`. A literal key, anything that could be one, or a variable that is not set refuses that whole provider. The refusal is returned when a call asks for that provider, and is added to other sign-in and model errors.
- A file that cannot be read or parsed fails every call (Capability), with line and column for invalid JSON.
- Tests: `internal/harness/opencode/providers_test.go`.

## Sign-in and model

- Signed out is a typed `auth` failure before the prompt (`TestOpenCodeLLMSignedOutRefusesAuth`). It reads `opencode auth list`, then `models`, where any provider other than `opencode/` counts as signed in.
- The free `opencode/*` models answer without a sign-in. So a session that reports one the owner did not choose fails as `auth`, and a model other than the one asked for fails before anything is sent (`TestOpenCodeLLMModelRefusals`).
- A model is `provider/model#variant`; the variant sets the effort option.

## Failures, usage, quota

- `failure.go` types a failure as auth, quota, rate limit, overload, transport, model or unknown. Error text is redacted.
- A process that exits non-zero or is killed is `transport_crashed`, whatever it wrote. An exit with status 0 takes the category that its **last** stderr line names. With none there it is InvalidOutput after the prompt was sent and a crash before it (`ErrCleanExit`, `TestOpenCodeLLMCleanExit`). No captured exit wrote to stderr, so the stderr rules have no real example.
- **OpenCode retries a rate limit itself** before it answers: 11 attempts in 82 s with a 1 s `retry-after`. Our shorter limits end first, so a rate limit reads as a `timeout` in the connection test, the 60 s calls of `cmd/targets_ai.go` and the ask guard's check (20 s, `cmd/workbench_askguard_stop.go`: the turn then passes unchecked).
- `recordTurn` writes the one `llm_calls` row of every turn whose prompt was sent, failed ones too. It is the only writer of an OpenCode row (`TestOpenCodeLLMUSAGE01_EachTurnRecordsOnce`, `TestOpenCodeLLMUSAGE01_NoRowForAPromptNotSent`). Cost is the difference of the session's running total.
- A spent limit has no plan window or numbers (`Caps.Quota=false`). `retryAfterMs` becomes the failure's reset time, which nothing uses yet. Nothing switches to a reserve because of it, and OpenCode is never the reserve (`TestOpenCodeHasNoPlanLimits`, `TestOpenCodeNeverTakesOverClaudeQuota`).
- `AllowedAIProviders` and background AI consent apply by provider id (`TestOpenCodeBackground_NoConsentStartsNothing`).
- An automation's `agent()` child gets `XDG_DATA_HOME`, where the sign-in is, and never a provider key (`TestOpenCodeAgentClient_Environment`).
- A finished call asks OpenCode to delete its session, on best effort. The text can stay in OpenCode's database files until OpenCode writes over it, and after a crash of Watchtower the prompt stays there. We never checkpoint, vacuum or edit that database.
- Call folders are written by any process with temp and rename; the hash fixes their content.

## Limits

- An automation's turn limit is counted from the steps that ACP shows. All tools of one message count as one turn only when OpenCode announces them before the first runs; announced one by one, each counts and the run can stop early.
- A subagent of a gated call works on after the parent's turn and asks then too. `acpkit` refuses a request while no turn runs.
- Not checked with a live OpenCode: sign-in with a paid provider, its usage, cost and cache writes, a provider key in the environment, a local Ollama in a call, the bracketed paste into the composer.

## Guards

LLMTRANSPORT-01 and the session scenarios (`TestConformance_opencode`), HARNESS-03 (`TestHARNESS03_NamesStayInModules`), AGENTLOG-09 (`TestAGENTLOG09_OpenCodeStoresNoContent`), AGENT-07 (`TestAgent07_CLIApproveRefusedUnderAgent`), COACH-01 (`TestCOACH01_HarnessDestinationsArePinned`), WATCHMAN-01 and WATCHMAN-04 (`TestOpenCodeWatchmanGuardHook`, `TestWatchmanGuard_SidecarArmsOpenCode`, `TestWatchmanTakesOpenCode`, `TestWatchmanRefusesToArmOpenCodeWithoutPlugin`).
