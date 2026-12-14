# Task L0 findings (sign-in-free half)

All captures: `opencode v2.5.1` (`opencode --version` prints `opencode v2.5.1`), macOS arm64, 2026-12-14. Paths redacted to `$SCRATCH` / `$HOME`.
Captures were taken with an isolated `HOME` + `XDG_{CONFIG,DATA,STATE,CACHE}_HOME` and an isolated managed-service port (see "Isolation" below). No provider was signed in; the owner's OpenCode data was not touched.

## Cross-cutting discovery: v2 CLI talks to a shared background service

Nearly every v2 command (`auth list`, `models`, `mcp list`, `debug config`, `session ...`, the TUI, `run`) goes through a **managed background service** (`opencode serve --service`) on a fixed port (default 49374, `127.0.0.1`), auto-started by the first CLI call and long-lived. Consequences:
- The service is machine-wide, not per-HOME: a second HOME's CLI fails with `Error: Managed service port 49374 ... is already in use by another process` (exit 1, message on stderr, stdout empty) — `L0-7` file. Watchtower's `AuthStatus` therefore must pass `--standalone` or run against the owner's service knowingly; treat a non-zero exit as `unknown`.
- The service inherits the env of whoever started it. A per-session env (config dir, `WATCHTOWER_SESSION_ID`) only reaches plugins and MCP children if the session uses **`--standalone`** (private server per process), `opencode acp` (always a private `serve --stdio --port 0`), or the service was started with that env. TUI launch must therefore be `opencode --standalone -s <id> ...` for per-session config (L0-3), not the shared service.
- Isolation recipe used here: `opencode service set port 49377` under the isolated XDG dirs, `opencode service stop` at the end. `debug paths` accepts no `--standalone`; `debug *`, `mcp list`, `plugin *` do not take it either (they use the service).
- `opencode acp` leaves its child `opencode serve --stdio --port 0` alive for a moment after the parent is SIGKILLed (seen twice, it exited on its own later or needed an explicit kill); the kit must kill the child too (spec's `TestACPKitKillsGrandchild` holds).

## L0-7 auth list — settled for signed-out
- `opencode auth list --format json` signed out: stdout `[]\n`, exit 0. Plain `auth list`: `No authenticated integrations`, exit 0. Same with the owner's real HOME (empty `[]`; owner is also signed out).
- **Signed-in JSON shape is NOT captured** (needs sign-in). Note `auth export` prints secrets — never call it.
- Service-port conflict failure above.

## L0-11 install/update — settled
- `opencode upgrade [target] --method|-m curl|npm|pnpm|bun|yarn|vp|brew|winget`; no flag = auto-detect.
- Docs (opencode.ai/docs, "v2"): `curl -fsSL https://opencode.ai/v2/install | bash`; `brew install anomalyco/tap/opencode-v2`; `npm install -g @opencode/cli`. 
- **The installed binary came from homebrew-core formula `opencode` (2.5.1, `brew info`: stable 2.5.1, dep ripgrep, no cask).** The docs' tap formula is `anomalyco/tap/opencode-v2`. Both exist; the install recipe should offer the docs' tap or the core formula (`brew install opencode`) and the script above; `npm view opencode-ai version` = 1.19.6 (the v1 line) so `opencode-ai` is NOT v2: use `@opencode/cli` (not checked on the registry, from docs only).
- `opencode uninstall --dry-run/--force` exists (keeps data). Version string format: `opencode v2.5.1`.

## L0-10 models — settled
`opencode models` (`--standalone` ok): one `provider/model` per line, sorted, no header, no variants, exit 0. Signed out it lists free models: `opencode/*` ("OpenCode Zen" free tier) and a locally detected `ollama/*`. No `--format` flag.

## L0-14 skill dirs — settled (docs + log evidence)
Docs: global `~/.config/opencode/skills`, plus compat `~/.claude/skills`, `~/.agents/skills`; project `.opencode/skills` (searched up to the fs root), compat `.claude/skills`, `.agents/skills`; `skills` array in config adds dirs. Layout `<dir>/<name>/SKILL.md`. Observed: the server watches `<config dir>/skill`, `<config dir>/skills`, `<project>/.opencode/skill`, `<project>/.opencode/skills`; a project skill `.opencode/skills/projskill/SKILL.md` appeared as an ACP `available_commands_update` entry (`{"name":"projskill",...}`) — skills surface as slash commands. No `debug skill` subcommand (`debug` has: agents, config, heap-dump, paths).

## L0-3 per-run config env — settled for v2
- `OPENCODE_CONFIG_DIR=<dir>`: **works**. It replaces the global config dir (`~/.config/opencode`): `debug config` lists only `<dir>/opencode.json`, a global `opencode.json` is not merged; `<dir>/plugins/<name>/` auto-load; `<dir>/skills`; `service.json` is read from it too (copy one in, else the default port returns). Observed with `opencode run --standalone` and `opencode acp`.
- `OPENCODE_CONFIG` and `OPENCODE_CONFIG_CONTENT`: **no observable effect** on v2 (`mcp list` unchanged, standalone or not).
- Config schema on v2: `mcp.servers.<name> = {type:"local",command:[...]}` (NOT v1's top-level `mcp.<name>`); plugins key is `plugins` (array; local entries must be **directories**, a single-file path is skipped with `configured plugin path must be a directory`); permissions key `permissions` = array of `{action,resource,effect}`. The `enabled:false` key was dropped by the schema (`debug config` info lacks it).
- Plugin module must `export default` an object with `id` and `setup(ctx)` (or an effect) — a bare function fails: `Plugin must export a default definition with an id and an effect or setup function`. `ctx` keys seen: `app,location,options,agent,aisdk,command,credential,event,experimental,generate,model,provider,integration,mcp,permission,plugin,reference,rpc,skill,storage,tool,vcs,websearch,worktree,session,shell`. A plugin dropped under `<config dir>/plugins/<dir>/index.ts` or `<project>/.opencode/plugins/<dir>/index.ts` loaded with no config entry.
- A local MCP child **inherits the launching env** (child saw `WATCHTOWER_SESSION_ID` of the `run --standalone` / `acp` process; of the service starter when via the shared service). Plugin saw it too via `process.env`.
- Decision input for S2: per-session config + `--standalone` + `OPENCODE_CONFIG_DIR` works; the env-gated global fallback is not needed. Caveat: a config dir **replaces** the owner's global config (their providers/MCP/keybinds in `~/.config/opencode` are not seen) — unless the launcher copies/merges what it needs (auth lives in the data dir, `~/.local/share/opencode`, which is not moved). Needs the owner to confirm with a signed-in provider that credentials still resolve under `OPENCODE_CONFIG_DIR`.

## L0-4 flags — partial
- Root TUI flags: `--standalone`, `--server`, `--auto` (auto-approve unless denied), `--continue|-c`, `--session|-s <id>` ("continue, or create if it does not exist"), `--prompt|-p <text>`; `[<directory>]` positional. `mini` has `-s -p -m --agent --fork --replay`; `run` has `-s -m provider/model#variant --agent --format json --file --title --archived --fork --auto`.
- **`-s` id format: must start with `ses`** (`-s l0-test-1` -> `Error: Expected a string starting with "ses"  at ["sessionID"]`). `ses_abc`, `ses_l0test1` accepted and created (session created even though the model was unavailable). Real ids look like `ses_` + 26 chars. So Watchtower's pre-minted id must be `ses_<...>`.
- `--prompt` exists: brief delivery can use `-p` (not tested in a TUI).
- `session list [--max-count N] [--format table|json]` (per project/cwd; tab-separated table, json rows `{id,updated,created,projectId,directory}`), `session delete`, `session export`, `session import`. Resume of a closed session and the TUI itself: not exercised (needs a TTY).

## L0-5 session export — partial
`opencode session export [<id>] [--sanitize]` prints JSON `{info:{id,projectID,model:{id,providerID,variant},cost,tokens:{input,output,reasoning,cache:{read,write}},outcome,time:{created,updated,busy,idle},location:{directory}}, messages:[{id,time,type:"user",text,files}|{type:"idle",outcome,error:{type,message}}...]}` (capture `L0-5-...json`: a failed run, no assistant turns). Unknown id: `Session not found: <id>`, exit 0 (stdout/err mixed; not separated). Works with `--standalone` and via the service. Latency here ~3 s wall for a tiny session, mostly service/db spin-up (user CPU 0.4 s). No top-level `opencode export`. Schema of assistant/tool/subagent messages, 200-message latency, and export while a TUI runs: needs a signed-in (or free-model) session and the TUI — free `opencode/*` models work signed out (below), so a longer session is possible without sign-in; not done.

## L0-1 ACP — partial (L0-1 golden "signed out -> auth" cannot be produced)
- `initialize` (v1): `agentInfo {name:"OpenCode",version:"2.5.1"}`, `agentCapabilities {loadSession:true, mcpCapabilities {http:true,sse:false}, promptCapabilities {embeddedContext:true,image:true}, sessionCapabilities {additionalDirectories,close,delete,fork,list,resume}, _meta {"opencode/child-session-updates":true}}`, `_meta.steering.supported:true`, `authMethods [{id:"opencode-login",name:"Login with opencode",description:"Run \`opencode auth login\` in the terminal"}]`.
- `session/new {cwd,mcpServers:[]}` -> `{sessionId:"ses_...", configOptions:[model(select, category model, currentValue "opencode/muse-ember-1.1-free"), effort(category thought_level; minimal..max,default), mode(category mode; build, plan)]}`; no `modes`/`models` fields. Model option values are `provider/model`.
- **Signed out, `session/prompt` on the default model SUCCEEDS** (free Zen model): updates `available_commands_update`, `agent_message_chunk {messageId,content}`, `agent_thought_chunk`, `session_info_update {title}`, `usage_update {used,size,cost:{amount,currency}}`; result `{stopReason:"end_turn",usage{inputTokens,outputTokens,totalTokens,thoughtTokens,cachedReadTokens}}`. Cost is `0 USD` for free models. So the spec's "signed out -> `auth`" cell is not reproduced: a signed-out OpenCode has working free models. An auth/quota/rate-limit/overload error shape needs a paid provider (below).
- `session/set_config_option {sessionId,configId:"model",value}` with an unknown model -> JSON-RPC error `-32602 "Invalid params: model not found: nosuch/model"`, data `{providerId,modelId}`. The session keeps the old model; the next prompt still succeeds. The model list only holds usable models, so an unknown or unauthenticated paid model cannot even be selected signed out.

## L0-9 permission — partial, shape captured
Default policy allows everything (docs: base `* * allow`; a `shell` tool ran with no request). With `{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}` in the config dir, the agent sends request id 0 `session/request_permission {sessionId, toolCall{toolCallId,name:"shell",title,kind:"execute",status:"pending",locations,rawInput{command,workdir}}, options[{optionId:"once",kind:"allow_once"},{optionId:"always",kind:"allow_always"},{optionId:"reject",kind:"reject_once"}]}`; reply `{outcome:{outcome:"selected",optionId}}`; rejecting ends the prompt with `stopReason:"cancelled"`. Correction to the spec: "no match = ask" is only the documented fallback if rules replace the base policy; OpenCode's base policy allows everything, so a read-only folder needs explicit `deny` rules (not tested: `edit`/`external_directory` deny shape).

## L0-8 ACP isolation — partial, favourable
`opencode acp` with `OPENCODE_CONFIG_DIR=<dir>` loaded the dir's plugin (setup ran) and spawned its local MCP server with the launch env. `acp` always runs its own `serve --stdio --port 0`, so it is per-run isolated; global `~/.config/opencode` is replaced by the config dir. `--login` flag on `acp` runs auth login instead. Whether the owner's global MCP servers/plugins load by default: yes by doc/behaviour for a default config dir (global config was read in the `mcp list` test). Not exercised: `mcpServers` passed in `session/new` (all captures used `[]`).

## L0-2, L0-6, L0-12, L0-13 — not attempted (TTY / signed-in / plugin-runtime work)
Plugin runtime docs found (opencode.ai/docs/build/plugins/server): `ctx.event.subscribe({signal})` async iterable (no `server.connected`), `ctx.tool.hook("execute.before"|"execute.after", fn)`, `ctx.permission.hook("evaluate", fn)` (sets `event.effect` allow|ask|deny; an explicit configured `deny` is final and skips the hook), `ctx.permission.assert(...)` rejects with a `Tool.Error` the model sees, `ctx.session.prompt({sessionID,text})` sends a user prompt (promising for L0-13, not run). Event names `session.status/idle`, `permission.asked/replied` are not documented on that page.

## Needs the owner's sign-in (or a TTY)
- L0-7 signed-in `auth list --format json` shape: after `opencode auth login <provider>`, run `opencode auth list --format json` and save the output with ids/emails redacted.
- L0-1 auth/quota/rate-limit/overload error shapes: a paid provider with a bad key or exhausted quota via `opencode acp` (`session/set_config_option` to that provider's model, then `session/prompt`).
- L0-2/L0-13 (plugin events, `ctx.session.prompt` on `session.idle`), L0-4 TUI resume, L0-6 composer keys, L0-12 child sessions: need a real TTY run of `opencode --standalone -s ses_<id> -p "..."` with a model (a free `opencode/*` model suffices, no sign-in).
- L0-3 check that provider credentials still work under `OPENCODE_CONFIG_DIR`.
