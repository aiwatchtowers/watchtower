# Live captures for Watchtower's own configs (opencode v2.5.1, macOS arm64, 2026-12-26, #3621)

Read `../l0/FINDINGS.md` first; this file settles what it had left open.

**How.** Signed out, environment built from scratch (`env -i`), `HOME`, `XDG_*`, `TMPDIR` and `OPENCODE_CONFIG_DIR` in a scratch folder, checked with `debug paths` and `debug config` before the first call. An empty git repo with invented text. ACP runs use `opencode acp`; terminal runs use `opencode --standalone` under `/usr/bin/expect`. The configs are the ones Watchtower's Go code writes (`writeCallConfig`, `PrepareSession`), with a tiny stand-in for the `watchtower` binary (MCP server and hooks).

**Models.** `stub`: an OpenAI-compatible server on 127.0.0.1 that answers by script, so it calls a tool even when the tool is not offered. `free`: the default OpenCode Zen model. The free limit was reached on the first `free` run, so every capture is from `stub`, except the one free-limit line of `A7-errors.jsonl`. `stub` is one provider package (`@ai-sdk/openai-compatible`): how OpenCode reads another provider's stream is not shown.

**Redaction.** Session ids are zeros (`ses_child` or `ses_other1` is a child's), paths are `$SCRATCH`, project and tree hashes are named, long texts end with `[cut]`. In the `env` command one word got a trailing `_`, because the redaction test took it for a Slack id. Most repeated lines are left out.

## ACP: Watchtower's AI calls

| Point | Result | Capture |
|---|---|---|
| A1 `* deny` refuses every tool | **Proved.** No tool is offered. 17 forced calls (read, webfetch, shell, edit, write, MCP, glob, grep, skill, subagent, question, `execute` …) all fail with `No tool named "x" is currently available`: no file changed, the web listener got no request, the MCP server no call. With our own tools allowed, only these run. | `A1-deny-forced-calls.jsonl`, `A1-own-tools.jsonl` |
| A2 `* ask` asks for every tool | **Refuted.** read, webfetch, shell, edit, write, glob, grep, skill, subagent, websearch, question and MCP tools ask. OpenCode's own tools do not: `opencode_worktree_create` made a git worktree, and `opencode_session_rename`, `automation_list`, `automation_delete` and `execute` with plain code ran unasked. One of them does ask: `opencode_session_move`. The gated config is now a deny with a list of asks: each listed tool asks once, all others are refused. | `A2-wildcard-ask-unasked.jsonl` (`execute` denied), `A2-wildcard-ask-execute.jsonl`, `A2-gated-config.jsonl` (the config now in use) |
| A2 a subagent under the gated config | **It asks.** `explore`, forced to call shell, read, glob, grep and webfetch, asked before each. Request and updates have the parent's `sessionId`, the call id `<child>:<call>` and `_meta["opencode/child-session"] {id, parentID, depth, title}`, so the two match by session and call id. The subagent works in the background: the parent's turn ended first, and the later calls still asked, but had no `tool_call` or update. | `A2-gated-child.jsonl` |
| A3 name of an MCP tool | **Proved:** `name` and `title` are `watchtower_<tool>`, kind `other`, when `execute` is denied. When `execute` is offered, MCP tools are reached only through its code. | `A3-mcp-tool.jsonl` |
| A4 `agents.title.disabled` | **Proved:** two model requests without it (the second has the prompt's text), one with it. | `A4-A5-A7-stub-provider-log.jsonl` |
| A5 `session/delete` removes the prompt | **Partly refuted:** the session's rows are gone from every table that had them, but the text was still in `opencode.db-wal`, where it stays until OpenCode's SQLite writes over it. | rows: `A5-rows-after-delete.jsonl`; text: `A4-A5-A7-stub-provider-log.jsonl` |
| A6 several tools in one message | **Proved with `stub` only:** every `tool_call` is announced `pending` before the first runs, also when the message is streamed slowly (4 s between two tools: the first waited for the end of the message). One `usage_update` ends the turn. Its cost counts over the session, the answer's `usage` is the turn's. Thought tokens are apart from output tokens. | `A6-several-tools-and-cost.jsonl`, `A6-slow-message.jsonl`, `A6-cost-over-two-turns.jsonl` |
| A7 copied providers | **Proved:** `provider` and `providers`, `{env:}` and `{file:}`, `opencode.json` and `opencode.jsonc` each reach the server with the right key. | `A7-providers-by-form.jsonl`, first three lines |
| A7 one provider id in both forms | In one file only the models of `providers` are offered: one that only `provider` has is `model not found`. Whether anything else of the `provider` entry is used was not tried. A `providers` entry of the same id in `opencode.jsonc` is joined to it: the models of both work, and the key of `opencode.jsonc` is used for both. | `A7-providers-by-form.jsonl`, the `stub-both` lines |
| A7 provider errors | 401 is code -32000 with empty data. The others are -32603 with the type in `data.errorName`, and `data.retryAfterMs` when the provider said when to try again. OpenCode retries a rate limit itself and says so in `session_info_update._meta["opencode/retry"]`: 11 attempts in about 82 s with `stub`, which sent `retry-after: 1`; another value gives another time. | `A7-errors.jsonl`, `A7-rate-limit-retry.jsonl` |
| A8 stderr on exit | Empty, exit code 0, when stdin was closed after a turn that was done, failed, cancelled or rejected. Not captured: a crash or a kill. | `A8-stderr-on-exit.jsonl` |

A permission request has `toolCall {toolCallId, name, title, kind, status, locations, rawInput}`, with a diff in `content` for an edit; `title` is the path, command or address. Options are `once`, `always` and `reject`. A `reject` ends the main agent's turn: the tool is `failed`, `stopReason` is `cancelled`, no further model request (`A2-reject-ends-turn.jsonl`). In a subagent it cancels the subagent only: the parent's turn ends with `end_turn` and the parent is told `state="cancelled"` (`A2-gated-child-reject.jsonl`). An allowed shell command can still read outside the work folder; the `read` tool cannot.

## Terminal session

| Point | Result | Capture |
|---|---|---|
| B9 shell environment | **Proved:** `OPENCODE_SESSION_ID` is the session's id. | `C-hook-payloads.jsonl`, seq 32 |
| B10 who sees the brief | The main agent, a subagent, and another conversation opened with `/new` in the same TUI. The title request does not have it. | `B10-who-sees-the-brief.jsonl` |
| B11 interrupt | `session.execution.interrupted {sessionID, reason:"user"}`, after `session.tool.failed` and `session.step.failed` (`error.type` `aborted`). A rejected permission ends with the same three events (`B11-rejected-events.jsonl`). In the export the idle message has `outcome:"interrupted"`, the answer `finish:"error"`, a failed or declined tool `state.status:"error"` with `error {type, message}`. A shell command with a non-zero exit is `completed`. | `B11-interrupted-events.jsonl`, `B11-rejected-events.jsonl`, `B11-export-interrupted.json` |
| B12 a failed turn | `session.execution.failed` has `error {type, message, status, response.body}`: `provider.auth` (401), `provider.quota` (429 `insufficient_quota`), `provider.rate-limit` (429, after `session.retry.scheduled` for attempts 2 to 11, `retryAfterMs`). The plugin runs the stop guard once; when the guard blocks, there is one new prompt, and the next stop has `stop_hook_active: true`. For the rate limit the terminal was closed before the new prompt. | `B12-execution-failed-events.jsonl` |

## Hook payloads for Watchman (#3542)

`C-hook-payloads.jsonl`, one turn: shell, read, write, edit, webfetch, an MCP tool that works and one that fails, a shell command with exit 3, a missing file, a question, a subagent with a read and a rejected shell. `kind` is `tool.before`, `tool.after`, `permission.evaluate` or `event`.

- `permission.evaluate` has `action` and `resources`: a write is the action `edit` with `metadata.files[{file, patch, …}]`; a shell command is split into one resource for each command of the pipe; a webfetch has the address; a subagent has its agent's name.
- An MCP call fires `tool.before` twice: for `execute`, then for `watchtower-workbench_echo_word` with `codemode: true` and an id of its own. Its `permission.evaluate` names the MCP tool, but `source.id` is that of the `execute` call.
- A child's hooks carry the child's `sessionID` and agent.

## Still open

- A built-in provider's key in the environment and a local Ollama under `opencode acp` with the private config.
- A paid provider: its real error answers (the ChatGPT plan limits among them), usage, cost and cache writes, and whether its tools are announced before the first runs.
- `OPENCODE_SESSION_ID` in a subagent's shell; `session.deleted`.
