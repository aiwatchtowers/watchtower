# Live captures for Watchtower's own configs (opencode v2.5.1, macOS arm64, 2026-12-26, #3621)

Read `../l0/FINDINGS.md` first; this file settles what it had left open.

**How.** Signed out, environment built from scratch (`env -i`), `HOME`, `XDG_*`, `TMPDIR` and `OPENCODE_CONFIG_DIR` in a scratch folder, checked with `debug paths` and `debug config` before the first call. An empty git repo with invented text. ACP runs use `opencode acp`; terminal runs use `opencode --standalone` under `/usr/bin/expect`. The configs are the ones Watchtower's Go code writes (`writeCallConfig`, `PrepareSession`), with a tiny stand-in for the `watchtower` binary (MCP server and hooks).

**Models.** `stub`: an OpenAI-compatible server on 127.0.0.1 that answers by script, so it calls a tool even when the tool is not offered. `free`: the default OpenCode Zen model. The free limit was reached on the first `free` run, so every capture is from `stub`, except the one free-limit line of `A7-errors.jsonl`.

**Redaction.** Session ids are zeros (`ses_child` is a child's), paths are `$SCRATCH`, project and tree hashes are named, long texts end with `[cut]`. In the `env` command one word got a trailing `_`, because the redaction test took it for a Slack id. Most repeated lines are left out.

## ACP: Watchtower's AI calls

| Point | Result | Capture |
|---|---|---|
| A1 `* deny` refuses every tool | **Proved.** No tool is offered. 17 forced calls (read, webfetch, shell, edit, write, MCP, glob, grep, skill, subagent, question, `execute` …) all fail with `No tool named "x" is currently available`: no file changed, the web listener got no request, the MCP server no call. With our own tools allowed, only these run. | `A1-deny-forced-calls.jsonl`, `A1-own-tools.jsonl` |
| A2 `* ask` asks for every tool | **Refuted.** read, webfetch, shell, edit, write, glob, grep, skill, subagent, websearch, question and MCP tools ask. OpenCode's own tools do not: `opencode_worktree_create` made a git worktree, `opencode_session_rename`, `automation_list`, `automation_delete`, and `execute` with plain code ran unasked. The gated config is now a deny with a list of asks: each listed tool asks once, all others are refused. | `A2-wildcard-ask-unasked.jsonl` (`execute` denied), `A2-wildcard-ask-execute.jsonl`, `A2-gated-config.jsonl` (the config now in use) |
| A3 name of an MCP tool | **Proved:** `name` and `title` are `watchtower_<tool>`, kind `other`, when `execute` is denied. When `execute` is offered, MCP tools are reached only through its code. | `A3-mcp-tool.jsonl` |
| A4 `agents.title.disabled` | **Proved:** two model requests without it (the second has the prompt's text), one with it. | `A4-A5-A7-stub-provider-log.jsonl` |
| A5 `session/delete` removes the prompt | **Partly refuted:** the rows are gone, but the text stays in `opencode.db-wal` until SQLite writes over it. | the same file |
| A6 several tools in one message | **Proved:** every `tool_call` is announced `pending` before the first runs; one `usage_update` ends the turn. Its cost counts over the session, the answer's `usage` is the turn's. Thought tokens are apart from output tokens. | `A6-several-tools-and-cost.jsonl`, `A6-cost-over-two-turns.jsonl` |
| A7 copied providers | **Proved:** `provider` and `providers`, `{env:}` and `{file:}`, `opencode.json` and `opencode.jsonc` reach the server with the right key. | `A4-A5-A7-stub-provider-log.jsonl` |
| A7 provider errors | 401 is code -32000 with empty data. The others are -32603 with the type in `data.errorName`. OpenCode retries a rate limit itself, 11 attempts in about 82 s, and says so in `session_info_update._meta["opencode/retry"]`. | `A7-errors.jsonl`, `A7-rate-limit-retry.jsonl` |
| A8 stderr on exit | Empty on every exit seen: stdin closed, killed, after errors. | none |

A permission request has `toolCall {toolCallId, name, title, kind, status, locations, rawInput}`, with a diff in `content` for an edit; `title` is the path, command or address. Options are `once`, `always` and `reject`. A `reject` ends the turn (`cancelled`). A subagent's request comes under the parent's session id with `_meta["opencode/child-session"]`. An allowed shell command can still read outside the work folder; the `read` tool cannot.

## Terminal session

| Point | Result | Capture |
|---|---|---|
| B9 shell environment | **Proved:** `OPENCODE_SESSION_ID` is the session's id. | `C-hook-payloads.jsonl`, seq 32 |
| B10 who sees the brief | The main agent, a subagent, and another conversation opened with `/new` in the same TUI. The title request does not have it. | `B10-who-sees-the-brief.jsonl` |
| B11 interrupt | `session.execution.interrupted {sessionID, reason:"user"}`, after `session.tool.failed` and `session.step.failed` (`error.type` `aborted`). A rejected permission ends the same way. In the export the idle message has `outcome:"interrupted"`, the answer `finish:"error"`, a failed or declined tool `state.status:"error"` with `error {type, message}`. A shell command with a non-zero exit is `completed`. | `B11-interrupted-events.jsonl`, `B11-export-interrupted.json` |
| B12 a failed turn | `session.execution.failed` has `error {type, message, status, response.body}`: `provider.auth` (401), `provider.quota` (429 `insufficient_quota`), `provider.rate-limit` (429, after `session.retry.scheduled` for attempts 2 to 11, `retryAfterMs`). The plugin runs the stop guard once; when the guard blocks, there is one new prompt, and the next stop has `stop_hook_active: true`. For the rate limit the terminal was closed before the new prompt. | `B12-execution-failed-events.jsonl` |

## Hook payloads for Watchman (#3542)

`C-hook-payloads.jsonl`, one turn: shell, read, write, edit, webfetch, an MCP tool that works and one that fails, a shell command with exit 3, a missing file, a question, a subagent with a read and a rejected shell. `kind` is `tool.before`, `tool.after`, `permission.evaluate` or `event`.

- `permission.evaluate` has `action` and `resources`: a write is the action `edit` with `metadata.files[{file, patch, …}]`; a shell command is split into one resource for each command of the pipe; a webfetch has the address; a subagent has its agent's name.
- An MCP call fires `tool.before` twice: for `execute`, then for `watchtower-workbench_echo_word` with `codemode: true` and an id of its own. Its `permission.evaluate` names the MCP tool, but `source.id` is that of the `execute` call.
- A child's hooks carry the child's `sessionID` and agent.

## Still open

- A built-in provider's key in the environment and a local Ollama under `opencode acp` with the private config.
- A paid provider: its real error answers, usage, cost and cache writes.
- `OPENCODE_SESSION_ID` in a subagent's shell; `session.deleted`.
