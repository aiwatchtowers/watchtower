# New harnesses — what the CLIs offer today (OpenCode, Antigravity `agy`, Copilot CLI, Pi)

**Target:** #2851 (group #2850). **Date:** 2026-12-13. **Feeds:** the per-harness specs on top of
[the harness-modules spec](../specs/2026-12-13-harness-modules-design.md) and the follow-up targets
#2852 (OpenCode), #2853 (Antigravity), #2855 (Copilot CLI) and the Pi track (Pi moved from #2856's
deferred list into scope, ask #2487). Qwen Code is out (ask #2487).

## Method and limits

- Versions examined: `opencode` 2.5.1, `agy` 1.5.30 (and `gemini` 0.73.0 for comparison), `copilot` 1.0.125, `pi` 1.10.0.
- Every fact comes from the vendor's current docs (URLs at the end, all read 2026-12-13) or from the installed
  binary (`--help`, `help <topic>`, bundled docs). Several of these CLIs shipped or were rewritten after the
  model's training data, so nothing here is from memory; what could not be checked is marked **unverified**.
- None of the CLIs is signed in. No prompt was sent. ACP `initialize` (which needs no account) was run against
  OpenCode and Copilot with a throw-away home directory; agy's `initialize` response was read from its own
  log of an earlier unauthenticated start. Everything that needs a signed-in turn — transcript line schemas,
  headless event payloads, quota error shapes, ACP `session/new` config options — is left to the live
  captures each harness spec starts with (spec, "After phase 0").
- Paths are written as the CLI documents them (`~/.config/...`); no live data was copied.

## Facets and the protocol rule

The facets are the spec's: `SessionAgent`, `Feed`, `LLM`, `PlanUsage`, `Analytics`, `Coach`, `WorkbenchSetup`,
`SlackLive`. Two decisions fix which protocol each one may use:

- **D9** — workbench sessions stay "live TUI in the terminal + Go transcript reader". ACP is never used for a
  workbench session. So `SessionAgent`, `Feed` and `WorkbenchSetup` are **always native** (launch argv, hooks or
  plugin, transcript files, config writers), whatever ACP offers.
- **D5 / ask #2489** — the app-wide LLM roles talk ACP through `internal/harness/acpkit` for OpenCode, agy and
  Copilot; Pi stays on its native protocol (`pi --mode rpc`).

Row → facet map used in the tables below:

| Row | Feeds facet |
|---|---|
| MCP client + config location | `WorkbenchSetup` (the watchtower-workbench MCP entry per session), `LLM` (per-call MCP tools), `SlackLive` |
| Hooks / events for status | `SessionAgent` (live status, ask guard, permission card) |
| Transcripts: where, format | `Feed` (workchat, phone chat), `Analytics` (agentlog importer, session report) |
| Resume by id / app-chosen id | `SessionAgent` (app-chosen session id + resume) |
| Headless JSON stream, ACP | `LLM` (batch, stream, chat, warm session, usage ledger, typed failures), `SlackLive` |
| Plan / quota limits | `PlanUsage`, `LLM` (typed quota failure for fallback) |
| Auth / login, status check | `Setup` (core, not a facet) |
| Model selection | `LLM` (model list + effort), `SessionAgent` (session model + picker) |
| Approval / permission modes | `SessionAgent` (permission card / approval mode), `LLM` (chat gate per tool call, isolated batch) |
| Instruction files, skills | `Coach`, `WorkbenchSetup` (skills/instructions pack) |

## Summary table

| | OpenCode 2.5.1 | Antigravity `agy` 1.5.30 | Copilot CLI 1.0.125 | Pi 1.10.0 |
|---|---|---|---|---|
| MCP client | yes: stdio (`local`), Streamable HTTP (`remote`), OAuth | yes: stdio, Streamable HTTP (`serverUrl`), OAuth; no SSE | yes: stdio, HTTP, SSE | yes, built in: stdio, Streamable HTTP; no SSE |
| MCP config | `~/.config/opencode/opencode.json(c)`, project `opencode.json(c)` / `.opencode/`; key `mcp.servers.<name>`; no per-run flag | `~/.gemini/config/mcp_config.json`, project `.agents/mcp_config.json`; no per-run flag | `~/.copilot/mcp-config.json`, project `.mcp.json` / `.github/mcp.json` (trusted folder); per run `--additional-mcp-config` | `~/.pi/agent/mcp.json`, project `.pi/mcp.json` (trust); `--no-mcp`; private root via `--agent-dir` |
| Status signals | no shell hooks; plugin events (`ctx.event.subscribe`) or the server's SSE `/api/event` (`session.status`, `session.idle`, `permission.asked`, `session.execution.failed`) | shell hooks in `hooks.json`: `SessionStart`, `Pre/PostToolUse`, `Pre/PostInvocation`, `Stop` (`fullyIdle`, `terminationReason`); **no approval-wait event** | shell hooks: `sessionStart/End`, `userPromptSubmitted`, `pre/postToolUse`, `agentStop`, `subagentStop`, plus Claude-style names incl. `PermissionRequest`, `Notification`, `ErrorOccurred` | no shell hooks; in-process extension events (`agent_start`, `agent_settled`, `tool_call`, …); same events on `--mode rpc` stdout |
| Transcripts | SQLite `~/.local/share/opencode/opencode.db` (internal schema, changed in v2); `opencode session export <id>` → JSON | `~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/transcript.jsonl` (path handed to hooks; schema undocumented) + SQLite conversation DBs | `~/.copilot/session-state/<id>/events.jsonl` (+ `session.db`, `workspace.yaml`); schema undocumented | `~/.pi/agent/sessions/--<cwd>--/<ts>_<id>.jsonl`, documented JSONL tree, format v3 |
| Resume / pick id | `-s <id>` continues **or creates** → app picks the id; `-c`, `--fork` | `-r/--conversation <id>`, `-c`; **app cannot pick the id** (read it from the `SessionStart` hook / stream `init`) | `--resume <id>`, `--continue`, `--session-id <uuid>` → app picks the id; `sessions list --json` | `--session-id <id>` (creates if absent) → app picks the id; `--session`, `-c`, `--fork` |
| Headless JSON | `opencode run --format json` (NDJSON; v2 event types undocumented); `opencode serve` HTTP API + OpenAPI | `-p --output-format json\|stream-json` (`init`, `step_update`, `result`), `--input-format stream-json` multi-turn | `-p --output-format json` (JSONL; event types undocumented) | `--mode json` (one-shot) and `--mode rpc` (long-lived, ~35 commands, documented types) |
| ACP | `opencode acp` — verified `initialize` | `agy acp` — verified `initialize` (from its log) | `copilot --acp` (stdio, or `--port`) — verified `initialize`; public preview | none first-party (third-party `pi-acp` wraps RPC); not used (native, ask #2489) |
| Plan / quota | no CLI; only OpenCode Go subscription has meters (`opencode.ai/inference/go/v1/usage`, experimental `/api/experimental/usage/limits`); per-provider limits none | `agy usage --json` (5-hour and weekly windows, reset times; schema undocumented; needs Google sign-in) | `/usage` in the TUI only; `--usage-output-file` per run (AI credits); no read API; quota errors are text | none; per-message `usage` + cost from price tables |
| Auth / status | `opencode auth login\|list [--format json]\|logout` | `agy login [--no-browser]`, **`agy login --status`** (exit 0/1, verified) | `copilot login [--with-token]`, env `COPILOT_GITHUB_TOKEN`/`GH_TOKEN`; **no status command** | `pi auth login\|check --provider X --json` (exit 0/1/2) |
| Models | `opencode models`; `-m provider/model#variant` (variant = effort) | `agy models` (needs login); `--model`, `--effort none..max` | `--model <id\|auto>`, `--reasoning-effort`; no list command | `--list-models`, `--model provider/id:thinking`, `--thinking` |
| Approvals | `permissions` rules allow/ask/deny; agents build/plan; `--auto` | `--mode accept-edits\|auto\|plan`, `--dangerously-skip-permissions`, `permissions.allow/ask/deny` | `--allow-tool`/`--deny-tool`, `--allow-all`=`--yolo`; `-p` denies what would prompt | **none in core** (runs every tool); an extension's `tool_call` hook can block and ask over RPC |
| Instructions | `AGENTS.md` + `instructions` config key | `GEMINI.md`, `AGENTS.md`; skills `.agents/skills` | `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`; skills `.claude/skills`, `.github/skills` | `AGENTS.md`, `CLAUDE.md`, `SYSTEM.md`/`APPEND_SYSTEM.md`; Agent Skills |
| License | MIT | not stated (closed binary) | proprietary (no standalone redistribution) | MIT |

## OpenCode (`opencode` 2.5.1)

OpenCode 2.x is a rewrite: new config shape, a v2 HTTP API, SQLite storage. Most third-party material online
describes v1 and does not match.

| Row | Finding | Facet | Source |
|---|---|---|---|
| MCP | `type:"local"` = stdio (`command[]`, `cwd`, `environment`); `type:"remote"` = Streamable HTTP (`url`, `headers`, `oauth`). Servers sit under `mcp.servers.<name>`. Global `~/.config/opencode/opencode.json(c)`, project `opencode.json(c)` or `.opencode/opencode.json(c)` (walks up), managed preferences domain `ai.opencode.managed`. CLI `opencode mcp add\|list\|auth\|logout`. **No per-invocation MCP flag or env in the v2 docs** (v1's `OPENCODE_CONFIG*` unverified for v2). Remote OAuth by default (PKCE, DCR). | WorkbenchSetup, LLM | [mcp-servers](https://opencode.ai/docs/mcp-servers/), [config](https://opencode.ai/docs/config/), `opencode mcp add --help` |
| Status | No shell-command hooks. (a) Plugins (`.opencode/plugins/`, `~/.config/opencode/plugins/`) get `ctx.event.subscribe` and hooks `permission.evaluate`, `tool.execute.before/after`. (b) The server's SSE `GET /api/event`: `session.status`, `session.idle`, `permission.asked/replied`, `session.execution.started/succeeded/failed/interrupted` — documented as lossy; durable `GET /api/experimental/session/{id}/log?follow=true`; `GET /api/session/active` for polling. The TUI runs against a shared background service (`opencode service`) by default. `session.status` payload **unverified**. | SessionAgent | [server](https://opencode.ai/docs/server/), [plugins (server)](https://opencode.ai/docs/build/plugins/server/) |
| Transcripts | SQLite `~/.local/share/opencode/opencode.db` (WAL; path from `opencode debug paths`, override `OPENCODE_DB`): `session_v2` (cost, token totals, `time_busy/time_idle`), `session_message` (JSON `data`), `session_part`, `event`. Internal and renamed in v2 → read through `opencode session export <id>` (JSON) or `GET /api/session/{id}/message`, not the tables. | Feed, Analytics | [cli](https://opencode.ai/docs/cli/), `opencode session export --help` |
| Resume / id | `opencode -s <id>` (TUI and `run`): "Session ID to continue, or to create if it does not exist" → the app can choose the id (accepted id format **unverified**; docs show `ses_…`). `-c`, `--fork`. | SessionAgent | `opencode --help`, `opencode run --help` |
| Headless | `opencode run --format json` → NDJSON; v2 event types are **not documented** (a third-party v1 sheet lists `step_start`, `text`, `tool_use`, `step_finish` with cost/tokens, `error`). `opencode serve` = v2 HTTP API with OpenAPI at `/docs/openapi.json`, Basic auth (`OPENCODE_PASSWORD`). `--standalone` avoids the shared service. | LLM | `opencode run --help`, [server](https://opencode.ai/docs/server/), [commands](https://opencode.ai/docs/cli/commands/) |
| ACP | `opencode acp` (stdio, protocol 1). **Verified `initialize`:** `loadSession:true`; `mcpCapabilities {http:true, sse:false}`; `promptCapabilities {image, embeddedContext}`; `sessionCapabilities {additionalDirectories, close, delete, fork, list, resume}`; `_meta {"opencode/child-session-updates":true, steering.supported}`; authMethod `opencode-login`. Docs add: model, effort (variant) and mode (primary agent) as config options; permissions allow once/always/reject; questions as forms; usage and cost updates; load replays history, resume/fork do not. `opencode acp` starts a child `opencode serve --stdio` — the kit must kill the whole process group. | LLM, SlackLive | `opencode acp` + `initialize` (2026-12-13), [acp](https://opencode.ai/docs/acp/), [ACP agents list](https://agentclientprotocol.com/get-started/agents) |
| Limits | Provider-agnostic, so no plan limits in general. Only the OpenCode Go subscription has meters: `GET https://opencode.ai/inference/go/v1/usage` (bearer API key) → `rolling` (5 h), `weekly`, `monthly` with `percent` and `resetsAt`; server route `GET /api/experimental/usage/limits` (experimental). `opencode stats` is local history only. | PlanUsage | [Go](https://opencode.ai/docs/console/go/), [server](https://opencode.ai/docs/server/) |
| Auth | `opencode auth login [provider]`, `auth list [--format json]` (non-interactive; prints "No authenticated integrations" when empty), `logout`, `switch`; credentials in the DB's `credential` table; provider env keys work. | Setup | `opencode auth --help` |
| Models | `opencode models`; `-m provider/model#variant` (variant = reasoning effort); root `model` config key. | LLM, SessionAgent | [models](https://opencode.ai/docs/models/) |
| Approvals | v2 `permissions` = ordered `{action, resource, effect}` rules (last match wins, no match = ask). Agents `build`, `plan`, `general`, `explore`. `--auto` approves all not explicitly denied. Pending requests answered via `POST /api/session/{id}/permission/{requestID}/reply`. Headless `run` without `--auto` **unverified**. | SessionAgent, LLM | [permissions](https://opencode.ai/docs/permissions/), [agents](https://opencode.ai/docs/agents/) |
| Other | `AGENTS.md` + `instructions` config key; skills, plugins, subagents as child sessions. MIT. The shared service's `service.json` holds a plaintext password. | Coach, WorkbenchSetup | [config](https://opencode.ai/docs/config/), [repo](https://github.com/anomalyco/opencode) |

## Antigravity `agy` 1.5.30 (and what is shared with Gemini CLI)

Since 2026-06-18 Gemini CLI no longer serves Google AI Pro/Ultra or free individual accounts; it stays on paid
Gemini API keys and enterprise licences. `agy` is a separate Go binary on the Antigravity 2.0 engine, **not** the
gemini-cli codebase: it shares the `~/.gemini` root, `GEMINI.md` and the Google sign-in concept, and differs in
almost every integration surface.

| Row | agy finding | Shared with `gemini`? | Facet | Source |
|---|---|---|---|---|
| MCP | stdio and Streamable HTTP (`serverUrl`/`url`); no SSE. `~/.gemini/config/mcp_config.json`, project `.agents/mcp_config.json` (adds to global, never replaces). `agy mcp add\|list\|enable\|disable`. **No per-run MCP flag and no "ignore global" flag**; `agy acp` has undocumented `--gemini-dir`/`--app-data-dir` (private root, **unverified**). OAuth PKCE (CIMD/DCR). | No (gemini: `mcpServers` in `settings.json`, `--allowed-mcp-server-names`) | WorkbenchSetup, LLM | [mcp](https://antigravity.google/docs/mcp), [gcli-migration](https://antigravity.google/docs/cli/gcli-migration), `agy acp --help` |
| Status | `hooks.json` (global `~/.gemini/config/`, project `.agents/`): `SessionStart`, `PreToolUse`, `PostToolUse`, `PreInvocation`, `PostInvocation`, `Stop`. Stdin JSON, camelCase: `conversationId`, `transcriptPath`, `cwd`, `hookEventName`; `Stop` carries `terminationReason` (`ERROR`, `USER_CANCELED`, …), `fullyIdle`, `error`. **No Notification / approval-wait / SessionEnd event.** Exit-code semantics undocumented. Global hooks load in TUI, headless and ACP alike. | No (gemini: settings.json `hooks`, snake_case, BeforeAgent/AfterAgent/Notification, exit 2 = block) | SessionAgent | [hooks (CLI)](https://antigravity.google/docs/hooks?tab=cli) |
| Transcripts | Data root `~/.gemini/antigravity-cli`; `brain/<conversationId>/.system_generated/logs/transcript.jsonl` (path given to every hook; line schema undocumented) and SQLite conversation DBs. No export command. | No (gemini: JSON files under `~/.gemini/tmp/<hash>/chats`) | Feed, Analytics | [conversations](https://antigravity.google/docs/cli/conversations), [hooks](https://antigravity.google/docs/hooks?tab=cli) |
| Resume / id | `-r`/`--conversation <id>` (or unique prefix), `--continue`; `agy conversations list`. **The caller cannot choose the id** — take it from `SessionStart`'s `conversationId` (or stream `init`). | No (gemini has `--session-id`) | SessionAgent | `agy --help`, [conversations](https://antigravity.google/docs/cli/conversations) |
| Headless | `-p` with `--output-format text\|json\|stream-json`; stream events `init`, `step_update` (`step_type`, `text_delta`, `tool_info`, `usage`), `result` (`status` SUCCESS/ERROR/CANCELED/…, `usage` tokens). `--input-format stream-json` = many turns in one process. Unapproved tools are soft-denied with exit 0. | Flags alike, shapes differ | LLM | [headless](https://antigravity.google/docs/cli/headless.md) |
| ACP | `agy acp` (protocol 1). **`initialize` (from agy's own log):** `loadSession`; `promptCapabilities {image, audio, embeddedContext}`; `sessionCapabilities {resume, close, load, list, additionalDirectories, fork}`; `mcpCapabilities {http}`; `_meta.antigravity {tier, systemPrompt.append, autoReview, turnUsage}`. Auth methods `oauth-personal`, `gemini-api-key`, `agent-platform`, `terminal-login`. Config options `model`, `thought_level`, `mode` (`session/set_mode`: default, accept-edits, auto, plan). Resume/fork do not replay history; `--process-per-session`, `--sandbox`. `turnUsage` payload **unverified**. | Partly (gemini `--acp`, different capabilities) | LLM, SlackLive | [acp (CLI)](https://antigravity.google/docs/cli/acp.md), [acp (IDE)](https://antigravity.google/docs/ide/extensions/acp/), `agy acp --help` |
| Limits | **`agy usage [--json]`** (same as `/usage`): one row per limit and model group, 5-hour and weekly windows, remaining, reset time; needs Google sign-in; not available on an API key. JSON schema and quota-error shape undocumented. Plans: Free, AI Plus, AI Pro (5-hour refresh), Ultra; free tier for individuals exists. | No (gemini `/stats`) | PlanUsage, LLM (typed quota) | [usage](https://antigravity.google/docs/cli/commands/usage), [plans](https://antigravity.google/docs/plans), [credits](https://antigravity.google/docs/cli/credits) |
| Auth | `agy login [--no-browser]`, **`agy login --status`** (exit 1 "not signed in" — verified), `agy logout`; tokens in the OS keyring; Gemini API key or Agent Platform (ADC) too. | Partly (same methods; gemini has no status command) | Setup | `agy login --help`, run 2026-12-13 |
| Models | `--model`, `agy models` (needs login), `--effort none..max`; unknown model in headless = hard error. | No (gemini `-m`, no effort) | LLM, SessionAgent | `agy --help` |
| Approvals | `--mode accept-edits\|auto\|plan` (default = request review); `auto` needs the sandbox and a personal account (not business/enterprise) and is the headless default where available — always pass `--mode`; `--dangerously-skip-permissions`; `permissions.allow\|ask\|deny` (`command(git)`, `mcp(srv/tool)`). | No (gemini `--approval-mode`, policy engine) | SessionAgent, LLM | [modes](https://antigravity.google/docs/cli/modes), [settings](https://antigravity.google/docs/settings/) |
| Other | `GEMINI.md`, `AGENTS.md`, `~/.gemini/GEMINI.md`; skills `.agents/skills`; plugins replace gemini extensions (`agy plugin import gemini`); subagents. Fast release cadence with behaviour changes in patch notes (1.5.30 changed the hook `decision` default). | Partly | Coach, WorkbenchSetup | [features](https://antigravity.google/docs/cli/features), `agy changelog` |

## GitHub Copilot CLI (`copilot` 1.0.125)

| Row | Finding | Facet | Source |
|---|---|---|---|
| MCP | stdio (`local`/`stdio`), `http`, `sse`; key `mcpServers`. User `~/.copilot/mcp-config.json` (`$COPILOT_HOME`), project `.mcp.json` / `.github/mcp.json` (trusted folder only). **Per run:** `--additional-mcp-config <json\|@file>`, `--disable-builtin-mcps`, `--disable-mcp-server <name>`. Built-in `github-mcp-server` (read-only by default). Org policy can block third-party MCP. | WorkbenchSetup, LLM | `copilot help mcp` |
| Status | Hooks in `~/.copilot/hooks/*.json`, repo `.github/hooks/*.json` (trusted) or a `hooks` key in settings (repo `.claude/settings.json` too). Events: `sessionStart`, `sessionEnd`, `userPromptSubmitted`, `preToolUse`, `postToolUse`, `agentStop`, `subagentStop`; Claude-style names also accepted (`PreToolUse`, `Stop`, `SubagentStart/Stop`, `PreCompact`, `ErrorOccurred`, **`PermissionRequest`**, **`Notification`**). Stdin JSON with `sessionId`, `cwd`, tool fields (Claude-named events get `session_id`/`tool_name`); `preToolUse` may answer `{"permissionDecision":"deny\|ask"}`; a failing `preToolUse` hook denies, a timeout allows. No dedicated idle hook (`agentStop` = turn end). | SessionAgent | `copilot help hooks` |
| Transcripts | `~/.copilot/session-state/<id>/events.jsonl` + `workspace.yaml`, `plan.md`, `session.db`, `checkpoints/`; `session-store.db` indexes sessions. No published schema. Export `/share file\|html\|gist`, `--share` in `-p`. | Feed, Analytics | `copilot help sessions` |
| Resume / id | `--resume [id\|prefix\|name]`, `--continue`, **`--session-id <uuid>`** (new session with that id, or resume it) → the app picks the id. `copilot sessions list --json` → `resumeId`, `cwd`, `repository`, `branch`. | SessionAgent | `copilot --help`, `copilot sessions list --json` (run 2026-12-13) |
| Headless | `-p`, `--output-format json` (JSONL; event types not documented for `-p`), `--stream`, `--silent`, `--usage-output-file`, `--attachment`. In `-p` anything that would prompt is **denied** unless allow flags are given. | LLM | [programmatic reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-programmatic-reference) |
| ACP | `copilot --acp` (stdio; `--port N` = loopback TCP); public preview. **Verified `initialize`:** `loadSession:true`; `mcpCapabilities {http, sse}`; `promptCapabilities {image:true, audio:false, embeddedContext:true}`; `sessionCapabilities {close, list}`; authMethod `copilot-login` (terminal auth); `_meta.steering.supported`. Opt-in foreground events `assistant.turn_start`, `assistant.idle`, `session.idle` via `_meta."github.com/copilot"`; non-first-party clients count as automation unless they declare `interactive:true`. Unauthenticated → `session/new` refused. Modes/models as `configOptions` after `session/new` (**unverified**). | LLM, SlackLive | `copilot help acp`, `copilot --acp` + `initialize` (2026-12-13, temp `COPILOT_HOME`), [acp-server](https://docs.github.com/en/copilot/reference/copilot-cli-reference/acp-server) |
| Limits | Billing in AI credits (or legacy premium requests). `/usage` (TUI) shows Plan, Session and Weekly bars with resets; `--usage-output-file` writes per-run `totalNanoAiu`, premium-request cost, per-model metrics; `--max-ai-credits` caps a session. **No documented read API for remaining quota.** Exhaustion/rate-limit messages are plain text ("You've hit your rate limit.", "Plan: 100% used, resets …"). | PlanUsage, LLM (typed quota) | `copilot help billing`, `copilot help limits` |
| Auth | `copilot login` (browser or device code, `--with-token`), tokens `COPILOT_GITHUB_TOKEN` > `GH_TOKEN` > `GITHUB_TOKEN` (fine-grained PAT with "Copilot Requests"; classic `ghp_` rejected); OS credential store. **No sign-in status command** (verified absent). Needs a Copilot seat and the org/enterprise "Copilot CLI" policy. | Setup | `copilot login --help`, `copilot help environment` |
| Models | `--model <id\|auto>`, `COPILOT_MODEL`, `--reasoning-effort none..max`; catalog depends on plan/org; no non-interactive list command. | LLM, SessionAgent | `copilot help config` |
| Approvals | `--allow-tool`/`--deny-tool` rules (`shell(git:*)`, `write`, `McpName(tool)`, `url(…)`), `--allow-all-tools/-paths/-urls`, `--allow-all` = `--yolo`; deny beats everything incl. yolo; org rules still apply; trusted folders. | SessionAgent, LLM | `copilot help permissions` |
| Other | Reads `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.claude/rules`; custom agents, skills (`.claude/skills`, `~/.copilot/skills`), subagents, plugins (Claude plugin manifests accepted). Proprietary licence: detect the owner's install, never bundle. | Coach, WorkbenchSetup | `copilot help config`, [LICENSE](https://raw.githubusercontent.com/github/copilot-cli/main/LICENSE.md) |

## Pi (`pi` 1.10.0)

The package is now `@earendil-works/pi-coding-agent` ([repo](https://github.com/earendil-works/pi), MIT). The
docs are read from the installed package (`<pi pkg>/docs/*.md`, the same files as the repo's
`packages/coding-agent/docs`); `pi --help` is declared authoritative for the installed version.

| Row | Finding | Facet | Source |
|---|---|---|---|
| MCP | **Built in** (the earlier "MCP only through an extension" is out of date): stdio and Streamable HTTP, no SSE. `~/.pi/agent/mcp.json`, project `.pi/mcp.json` (needs project trust). `pi mcp add\|list\|login`, `--no-mcp`. Default exposure `codemode` hides tools behind one script tool — use `direct` for per-tool events. A private root per run: `--agent-dir <dir>`. | WorkbenchSetup, LLM | `docs/mcp.md`, `pi --help`, `pi mcp --help` |
| Status | No shell hooks. Events (identical on `--mode json`/`rpc` stdout and to in-process extensions): `agent_start`, `agent_end` (not final), **`agent_settled`** (idle), `turn_*`, `message_*` (with `usage`), `tool_execution_start/end`, `auto_retry_*`, `compaction_*`, `extension_ui_request`. A live TUI session is observed only through an extension loaded with `-e` (TS) that forwards these events. | SessionAgent | `docs/json.md`, `docs/rpc.md`, `docs/extensions.md` |
| Transcripts | JSONL tree (`id`/`parentId`), header `{"type":"session","version":3,…}`, at `~/.pi/agent/sessions/--<cwd>--/<timestamp>_<id>.jsonl` (`--session-dir` overrides). Documented entry types (message with provider, model, usage+cost; model_change; compaction; …); old versions auto-migrate. Export `/export`, `pi --export`. | Feed, Analytics | `docs/session-format.md`, `docs/sessions.md` |
| Resume / id | **`--session-id <id>`** (use or create) → the app picks the id; the file name has a timestamp prefix, so find it by id or `get_state.sessionFile`. `--session <path\|id>`, `-c`, `--fork`. | SessionAgent | `pi --help`, `docs/sessions.md` |
| Native protocol | `--mode rpc`: long-lived, strict LF-delimited JSONL, optional `id` per command; commands include `prompt` (images, steer/followUp), `steer`, `follow_up`, `abort`, `get_state`, `get_messages`, `get_entries{since}`, `set_model`, `get_available_models`, `set_thinking_level`, `get_session_stats`, `compact`, `fork`, `switch_session`, `export_html` (~35 in all) plus `extension_ui_request/response`. `--mode json` is one-shot; `-p` prints final text. Types in `rpc-types.ts`; no stability promise. | LLM, SlackLive | `docs/rpc.md`, `docs/rpc-commands.md`, `docs/cli-integration.md` |
| ACP | No first-party ACP; third-party `pi-acp` adapters wrap RPC (search snippets only). Not needed: Pi stays native (ask #2489). | — | repo README, [zed.dev/acp/agent/pi](https://zed.dev/acp/agent/pi) |
| Limits | No plan or quota read-out; providers enforce subscription limits and Pi relays their message. Per-message `usage` with cost computed from price tables; `get_session_stats` gives tokens, cost, context use. | PlanUsage (none), Analytics | `docs/rpc-commands.md`, `docs/subscriptions.md` |
| Auth | `pi auth login <provider>`, **`pi auth check --provider X --json`** (exit 0 ready / 1 not ready / 2 invalid, no prompt); credentials `~/.pi/agent/auth.json`; subscription logins: ChatGPT/Codex, Copilot, Google AI Ultra (expires every 7 days), Kimi, Meta, xAI; Claude Pro/Max not in the list (Anthropic = API key/token). | Setup | `pi auth --help`, `docs/subscriptions.md` |
| Models | `--model provider/id[:thinking]`, `--list-models`, `--thinking off..max`; RPC `set_model`, `get_available_models`. | LLM, SessionAgent | `pi --help`, `docs/models.md` |
| Approvals | **None in core** — every tool runs unprompted, no sandbox. Tool lists (`--tools`, `--exclude-tools`, `--no-tools`) restrict; an extension's `tool_call` handler can block, and its `ctx.ui.confirm` becomes `extension_ui_request` over RPC — the only approval channel (example `examples/extensions/permission-gate.ts`). Project trust (`--approve`) gates project files, not tool calls; trust cannot prompt in rpc/json/print modes. | SessionAgent, LLM | `docs/security.md`, `docs/rpc-extension-ui.md`, `docs/extensions.md` |
| Other | `AGENTS.md`, `CLAUDE.md`, `SYSTEM.md`/`APPEND_SYSTEM.md`; Agent Skills; packages and TS extensions; no built-in subagents or plan mode (extension examples). Minor releases carry breaking changes; pin the version. | Coach, WorkbenchSetup | `docs/configuration.md`, `CHANGELOG.md` |

## Facets per harness

ACP = through `acpkit`; native = the module's own code against the CLI's files, hooks or protocol; partial = works
with a declared gap; not possible = the CLI exposes nothing to build it on (declared `unsupported` in caps).

| Facet | OpenCode | agy | Copilot | Pi |
|---|---|---|---|---|
| `SessionAgent` (live TUI, D9) | native: Watchtower-installed plugin forwards events to `watchtower workbench hook --agent opencode`; app-chosen id `-s` | native, **partial**: hooks give working/idle/error; **no permission-wait** (like Codex today); id captured from `SessionStart`, not chosen | native: hooks incl. `PermissionRequest`/`Notification`; `--session-id` | native: Watchtower extension (`-e`) forwards events and adds the approval gate; `--session-id` |
| `Feed` | native via `session export`/HTTP API (DB schema internal) | native over `transcript.jsonl` (schema by golden capture) | native over `events.jsonl` (schema by golden capture) | native over documented JSONL v3 |
| `LLM` | ACP (stdio + HTTP MCP, image, usage + cost, permissions, model/effort/mode) | ACP (image/audio, HTTP MCP, `turnUsage` in `_meta`, model/thought_level/mode); isolated batch **unproven** (global hooks/MCP always load) | ACP (stdio/HTTP/SSE MCP, image, steering); usage per turn **unverified**; preview | native RPC adapter (not the kit) |
| `PlanUsage` | partial: OpenCode Go meters only; other providers not possible | native: `agy usage --json` (Google sign-in only) | **not possible** as a read-out (TUI `/usage` only); per-run credits via `--usage-output-file` go to the usage ledger | not possible (per-message cost only) |
| `Analytics` | native (export / API; cost and tokens per session) | native (transcript + stream `usage`) | native (`events.jsonl`; credits, not USD) | native (JSONL with usage + cost) |
| `Coach` | native: `AGENTS.md` + `instructions` key | native: `GEMINI.md`/`AGENTS.md` | native: `AGENTS.md` / `.github/copilot-instructions.md` | native: `AGENTS.md`, `APPEND_SYSTEM.md` |
| `WorkbenchSetup` | native: project `opencode.jsonc` (MCP entry, plugin), skills | native: `.agents/mcp_config.json`, `.agents/hooks.json`, `.agents/skills` (global `~/.gemini/config` still loads) | native: user hooks + `--additional-mcp-config` per launch (avoids folder trust), skills | native: extension + `--agent-dir`/`.pi/mcp.json` (trust needs `--approve`) |
| `SlackLive` | ACP (MCP servers per `session/new`) | ACP (HTTP MCP advertised; stdio per spec **unverified**) | ACP | native RPC; MCP only through a private `--agent-dir` config |

## Tier verdicts

Tiers as #2856 defines them: **A** ≈ 40–50 % of Codex's cost, **B** ≈ 60–70 % (status without hooks, odd
transcripts, missing MCP). The estimates below assume phase 0 and the ACP kit (W12) are done; the kit itself is
its own 4–5 tasks, built once with OpenCode.

| Harness | Was | Verdict | Why |
|---|---|---|---|
| Copilot CLI | A | **A — confirmed, the cheapest** | Claude-shaped hooks including permission wait, app-chosen id, per-run MCP flag, verified ACP. Gaps: no sign-in status command, no quota read-out, undocumented transcript schema, ACP in preview. |
| OpenCode | A | **A — confirmed, upper end** | App-chosen id, rich verified ACP (usage + cost), documented permissions. Costs more than thought: no shell hooks (a plugin is needed for status), SQLite storage read through export/API, no per-run MCP flag, v2 rewrite makes older material useless. |
| agy | A | **A — confirmed, with three declared gaps** | Shell hooks, `agy usage --json`, `agy login --status`, verified ACP. Gaps: no permission-wait signal in the TUI, the session id cannot be chosen, isolated batch needs a private config root (unproven). Nothing is shared with the `gemini` adapter except the `~/.gemini` root and `GEMINI.md`. |
| Pi | B | **B — confirmed, cheaper than assumed** | MCP is now built in and the transcript format and RPC protocol are documented. Still B: status and approvals exist only through a Watchtower-written TS extension, no plan limits, a native LLM adapter outside the kit, breaking changes in minor releases. |

Refined estimates (tasks; the old numbers are #2852/#2853/#2855's "base 8–10, analytics +2–3, limits +2–3,
transport +4–6"):

| Harness | Base (session agent) | Analytics | Plan limits | LLM transport | Total |
|---|---|---|---|---|---|
| OpenCode | 9–11 (plugin, export-based feed) | +2 | +1 (Go meters only, optional) | +2–3 on the kit (+4–5 for the kit itself) | 14–17 (+ kit) |
| agy | 8–10 (hooks, captured id) | +2 | +2 (`agy usage --json` + quota typing from captures) | +3–4 on the kit (+1 isolation spike) | 15–18 |
| Copilot | 7–9 (Claude-shaped hooks) | +2 | +1 (per-run credits into the ledger; no read-out) | +2–3 on the kit | 12–15 |
| Pi | 9–11 (TS extension for status and approvals) | +1–2 | 0 (not possible) | +4–5 (native RPC) | 14–18 |

Order stays as the spec has it (OpenCode with the kit first), though Copilot is now the cheapest and could go
second.

## Corrections to the spec's "known gaps"

- "No published transcript schema for agy, Copilot and OpenCode" — holds. OpenCode is worse than assumed (SQLite,
  internal); its export command and HTTP API are the stable way in.
- "Untyped quota errors for agy" — holds, but agy has `agy usage --json` for limits; Copilot's quota errors are
  untyped text too.
- "No plan limits for OpenCode and Pi" — holds, except the OpenCode Go subscription, which has meters.
- "Copilot bills in AI credits" — holds; `--usage-output-file` gives credits per run.
- "Pi has no approval system" — holds; an extension gate over `extension_ui_request` is the way to add one.
- "agy always loads global `~/.gemini` hooks/MCP" — holds for hooks and MCP (`~/.gemini/config/`);
  `--gemini-dir`/`--app-data-dir` on `agy acp` may give a private root (needs a test).
- "Copilot has no sign-in status command" — holds; probe instead with ACP `session/new` (refused when signed out)
  or `copilot sessions list --remote` (exit 1 on auth failure, documented, not run).
- New: agy has no permission-wait signal for TUI sessions and does not let the app choose the session id.
- New: `opencode acp` spawns a child `opencode serve --stdio`; the kit's process-group kill covers it.

## Left for the live captures (signed-in CLI, each harness spec)

- OpenCode: `run --format json` v2 events; `session.status` payload; headless permission default without
  `--auto`; whether `OPENCODE_CONFIG*` env still works for per-run MCP.
- agy: `transcript.jsonl` lines; `turnUsage` shape; `agy usage --json` schema; quota error text; hook exit codes;
  whether `--gemini-dir` isolates hooks and MCP; stdio MCP in ACP `session/new`.
- Copilot: `events.jsonl` schema; `-p` JSON event types; ACP `configOptions`, usage per turn and permission
  requests; quota error shape.
- Pi: RPC transcript of one turn with an MCP tool; extension-gate round trip over `extension_ui_request`.

## Sources (all read 2026-12-13)

OpenCode: [docs](https://opencode.ai/docs/), [mcp-servers](https://opencode.ai/docs/mcp-servers/),
[acp](https://opencode.ai/docs/acp/), [cli](https://opencode.ai/docs/cli/),
[commands](https://opencode.ai/docs/cli/commands/), [web](https://opencode.ai/docs/cli/web/),
[config](https://opencode.ai/docs/config/), [permissions](https://opencode.ai/docs/permissions/),
[server](https://opencode.ai/docs/server/), [plugins](https://opencode.ai/docs/plugins/),
[plugins (server)](https://opencode.ai/docs/build/plugins/server/), [agents](https://opencode.ai/docs/agents/),
[models](https://opencode.ai/docs/models/), [Go](https://opencode.ai/docs/console/go/),
[repo](https://github.com/anomalyco/opencode), third-party v1 stream sheet
[littlebearapps](https://littlebearapps.com/help/untether/opencode-stream-json-cheatsheet/); local `opencode`
2.5.1 `--help` pages and `opencode acp` `initialize`.

Antigravity / Gemini CLI: [hooks](https://antigravity.google/docs/hooks?tab=cli),
[features](https://antigravity.google/docs/cli/features), [settings](https://antigravity.google/docs/settings/),
[plugins](https://antigravity.google/docs/cli/plugins), [mcp](https://antigravity.google/docs/mcp),
[gcli-migration](https://antigravity.google/docs/cli/gcli-migration), [modes](https://antigravity.google/docs/cli/modes),
[headless](https://antigravity.google/docs/cli/headless.md), [acp (CLI)](https://antigravity.google/docs/cli/acp.md),
[acp (IDE)](https://antigravity.google/docs/ide/extensions/acp/),
[usage](https://antigravity.google/docs/cli/commands/usage), [credits](https://antigravity.google/docs/cli/credits),
[plans](https://antigravity.google/docs/plans), [conversations](https://antigravity.google/docs/cli/conversations),
[reference](https://antigravity.google/docs/cli/reference),
[repo](https://github.com/google-antigravity/antigravity-cli),
[Gemini CLI → Antigravity CLI](https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/);
local `agy` 1.5.30 `--help` pages, `agy changelog`, `agy login --status`; `gemini` 0.73.0 `--help` and bundled docs.

Copilot CLI: [ACP server](https://docs.github.com/en/copilot/reference/copilot-cli-reference/acp-server),
[programmatic reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-programmatic-reference),
[licence](https://raw.githubusercontent.com/github/copilot-cli/main/LICENSE.md); local `copilot` 1.0.125
`--help` and `help {acp,hooks,mcp,sessions,billing,limits,permissions,environment,config,providers,agents,skills}`,
`copilot sessions list --json`, `copilot --acp` `initialize`.

Pi: [repo](https://github.com/earendil-works/pi); installed 1.10.0 package docs (`rpc.md`, `rpc-commands.md`,
`rpc-extension-ui.md`, `json.md`, `cli-integration.md`, `sessions.md`, `session-format.md`, `mcp.md`,
`security.md`, `subscriptions.md`, `extensions.md`, `models.md`, `configuration.md`), `README.md`, `CHANGELOG.md`,
`examples/extensions/permission-gate.ts`; `pi --help`, `pi mcp --help`, `pi auth --help`; ACP adapters from
search results only ([zed.dev/acp/agent/pi](https://zed.dev/acp/agent/pi), [npm pi-acp](https://www.npmjs.com/package/pi-acp)).

ACP: [agents list](https://agentclientprotocol.com/get-started/agents).
