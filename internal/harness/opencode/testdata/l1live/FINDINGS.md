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

## Tools and timing (Task 1 of the Watchman spec)

Spec: `docs/superpowers/specs/2026-12-26-opencode-watchman-design.md`. Line numbers below are lines of the spec at the time of the capture.

**How.** As above, with `stub` only, and more closed: `sandbox-exec` let `opencode` reach only 127.0.0.1 and write only in the scratch folder. The config, the environment and the launch command are made by the Go code of this branch (`PrepareSession`, `LaunchCommand`). Every permission is `allow`; `permission.evaluate` still fires. A small stand-in took the place of the `watchtower` program and answered nothing. A second, scratch plugin wrote the payloads. In the `D-` files `info`, `messageID`, diffs and most events are left out, `$HOME` is the scratch home, and `ses_child` is a subagent. Lines of `kind` `run`, `screen`, `note`, `env`, `offered` and `hooks received` are our notes, not payloads.

| Question | Result | Capture |
|---|---|---|
| 1 `glob`, `grep`, `skill`, `websearch`, todo | **Proved.** `glob {pattern, path?}`, `grep {pattern, path?}`, `skill {id}`, `websearch {query}`, all with `codemode: false`. Without `path` the field is absent. The schemas also have `hidden`, `limit` for `glob` and `include`, `literal`, `caseSensitive`, `limit` for `grep`. The todo tool is `todowrite {todos: [{content, status}]}`. It is off by default; it came only with `OPENCODE_FLAGS=todo` and `experimental.todo`. | `D-tools.jsonl` |
| 2 tools of a GPT model | **Proved: there is a patch tool.** `gpt-5` and `gpt-5-codex` get `patch` in place of `edit` and `write`. `gpt-4.1`, `gpt-oss-120b`, `claude-sonnet-5` and a neutral id get `edit` and `write`. Only these ids were tried. | `D-offered-tools.jsonl` |
| 2 `patch` payload | `patch {patchText}`, `codemode: false`. One call can add, update, move and delete several files. The paths are only in the text: `*** Add File:`, `*** Update File:`, `*** Move to:`, `*** Delete File:`. They may be relative, absolute or `~/…`. `permission.evaluate` has the action `edit`, and `resources` lists every file, both names of a move. | `D-patch.jsonl` |
| 2 a tool that is not offered | Forced `write` and `edit` under `gpt-5` fired `tool.before` with **`codemode: true`** and the plain name, then nothing ran. So `codemode: true` alone does not prove an MCP call. | `D-patch.jsonl`, last two lines |
| 3 `fetch` in `execute` | **No inner `tool.before`.** `permission.evaluate` does fire, with the action `webfetch`, the address, `metadata.method`, and the id of the `execute` call. The same for an alias (`const f = fetch`) and for a POST. `file://` is refused by OpenCode. | `D-execute.jsonl`, `D-execute-refused.jsonl` |
| 3 `tools.opencode.*`, `tools.automation.*` | **They fire an inner `tool.before`**, `codemode: true`, own id: `opencode_worktree_list`, `opencode_worktree_create`, `opencode_session_rename`, `opencode_session_move`, `automation_list`. No `permission.evaluate` was seen for them here, not even for `opencode_session_move`, which asked over ACP (A2); this move stayed inside the project. The other members were not called. | `D-execute.jsonl`, `D-execute-refused.jsonl`, `D-paths.jsonl` |
| 3 a throw in the inner `tool.before` | **Refuses the call:** no worktree, no MCP call. The script gets `Error: <text>`; it can catch it and go on to its next call, which has its own `tool.before`. | `D-execute-refused.jsonl` |
| 3 computed names | **Allowed, and they do not hide the call.** `tools['a-b']['echo-word']`, `tools[n][m]`, destructuring, `const t = tools` and `tools['open'+'code'][…]` all fire the inner `tool.before` with the true name. A server or tool name with `-` can be written only with brackets. | `D-execute.jsonl`, `D-execute-refused.jsonl` |
| 4 MCP names | **Proved:** `_` and `-` stay, `.` becomes `_`, in the server and in the tool: `my_linear_save_issue`, `a-b_echo-word`, `c_d_dot_name` (server `c.d`, tool `dot.name`). A server with `codemode: false` in the config is offered directly, with the same form of name and `codemode: false`. | `D-mcp-names.jsonl` |
| 5 paths | **They arrive as written:** relative, `../…`, `~/…` and absolute. OpenCode expands `~` for `read`, `write`, `edit`, `patch`, the `path` of `glob` and `grep`, and the `workdir` of `shell`; not in a `glob` pattern. `permission.evaluate` has the resolved form: relative inside the project; absolute outside it, with an extra `external_directory`. | `D-paths.jsonl`, `D-patch.jsonl` |
| 5 folder of a relative path | The session's current folder. A subagent has the folder of its parent. `tools.opencode.session.move({directory: 'sub'})` changes it: `aftermove.txt` was written in `sub`, and OpenCode set the plugin up again with `sub` as `ctx.location.directory`. A subagent that was already running stayed in the old folder; a later one ran in `sub`. | `D-paths.jsonl` |
| 6 time to `hello` | See the table below. | `D-timing.jsonl` |
| 6 the plugin fails to load | **The session goes on and runs tools with no hook,** for a syntax error and for a throw at the top level. The screen shows `Plugin failed: …`, OpenCode's log has `failed to load plugin`. No hook reached the stand-in, not even `hello`. Another plugin in the same config still loaded (seen in a run that is not in the capture). | `D-plugin-fails.jsonl` |
| 7 first prompt from the plugin | **Refuted for a new session.** Without a prompt argument the session does not exist until the owner types: `ctx.session.prompt` fails with `Session.NotFoundError`, also 6 s later. After `ctx.session.create({id, location})` the prompt runs a full turn with hooks, **but the screen stays on the empty home page** and shows neither the prompt nor the answer. When the session exists before the launch, the prompt runs and is shown. | `D-first-prompt.jsonl` |
| 7 events | No event has a field for the origin. With `-p`, `session.created` has `agent` and `model`, and `session.inbox.enqueued` has `files: []` and `agents: []`. A prompt from the plugin has none of these. A typed prompt looks like `-p` (row 9). | `D-first-prompt.jsonl` |
| 7 environment variable | **Proved:** the plugin reads it and deletes it from `process.env`; then the `shell` tool, the hook program and the MCP server do not see it. `workbench run-started`, which runs before `opencode`, does. **Not settled:** whether another process can still read the launch environment through `ps`. | `D-first-prompt.jsonl`, last two lines |
| 8 the hook program disappears | **The tools run.** After the program was renamed, `write`, `shell` and `read` ran unchecked. `plugin.log` has one line, `hook watchman-guard could not start: ENOENT …`, and nothing for the later calls: it writes each kind of failure once. | `D-hook-lost.jsonl` |
| 9 first prompt typed by the terminal host | **Proved, with the right moment.** New session, no prompt argument: one bracketed paste, 150 ms, one Return made the session under exactly the id Watchtower chose and ran a full turn with hooks. The screen showed the prompt and the answer. | `D-typed-prompt.jsonl` |
| 9 a paste right after `hello` | **Refuted as safe.** With a terminal that does not answer OpenCode's start-up queries, the prompt was lost in 12 of 12 runs (6 cold, 6 warm): nothing was sent and the input box stayed empty. See "When to type" below. | `D-typed-prompt.jsonl` |
| 9 long prompt | **Not cut.** 80 lines, and 96 lines with 6 KB, with tabs, emoji and Cyrillic, reached the model and the event whole. **But the end changes:** a paste of 3 lines or more, or a long single line (253 characters tried), shows as `[Pasted ~80 lines]` in the input box; when it is sent, spaces and line breaks at both ends are removed and one space is added at the end. The placeholder is only on the screen, never in the event or in the request. The prompt flag changes nothing. | `D-typed-prompt.jsonl` |
| 9 prompts with `/`, `!`, `@` | **Mostly plain text; two cases are not.** See "Special prompts" below. | `D-typed-prompt.jsonl` |
| 9 event of a typed prompt | **Same shape as `-p`:** `session.created` with `agent` and `model`, then `session.inbox.enqueued` with `text`, `files: []`, `agents: []`, `delivery: steer`. | `D-typed-prompt.jsonl`, first lines |
| 10 a refusal of `fetch` in `permission.evaluate` | **Proved: the request is not sent.** Both a throw and `effect = "deny"` stopped a GET, `const f = fetch`, a POST, and the `webfetch` tool; our listener got nothing, and got all five in the control run. The script gets `Error: <our text>` after a throw and `Permission denied: webfetch` after a deny, and can catch it. | `D-fetch-refused.jsonl` |

**Timing**, seconds from the start of the shell that runs the launch command. The prompt was given at launch in every run. `hello` and the first tool are the moments when the stand-in started for them.

| Runs | `hello` min / median / max | first `tool.before` min / median / max |
|---|---|---|
| 6 cold (new home, data and cache) | 0.73 / 0.77 / 1.08 | 1.78 / 1.82 / 2.08 |
| 6 warm | 0.40 / 0.42 / 0.43 | 1.43 / 1.47 / 1.52 |
| 3 cold, network not blocked | 0.86 / 0.90 / 1.01 | 1.72 / 1.75 / 1.82 |
| slow: CPU overloaded on purpose, 1 cold and 2 warm | 2.13 / 2.21 / 2.89 | 3.85, then none in 90 s, twice |
| an MCP server that never answers, 1 cold and 1 warm | 0.80, 0.44 | 2.90, 2.51 |

- `hello` came before the first tool in every run. The slowest was 2.89 s, and three times that is 8.7 s, so the grace stays 20 s (spec line 99).
- Limits of these numbers: a fast Mac with 16 cores, already busy with other work (load 27 to 44). "Cold" is an empty home, not a restart of the Mac. The stand-in starts faster than the real `watchtower`, which also opens the database, so the mark is set later than `hello` here.
- **Not settled:** in the two warm runs under overload (load about 250) the turn started, but no request reached the model in 90 s. It did not happen in six runs just after, at a load of 150 to 180. The cause was not found.

**When to type the first prompt.** Seconds from launch, lowest and highest. "Input box ready" is the first `ESC[?25h` (cursor shown) after `ESC[?1049h` (alternate screen).

| Terminal | Start | `ESC[?2004h` | `hello` | input box ready | pasted after `hello` | pasted after `hello` and ready |
|---|---|---|---|---|---|---|
| does not answer the queries | cold | 0.57–0.69 | 0.70–0.84 | 1.63–1.77 | 0 of 6 arrived | 6 of 6 |
| does not answer the queries | warm | 0.26–0.29 | 0.38–0.44 | 1.35–1.38 | 0 of 6 | 6 of 6 |
| answers at once | cold | 0.56–0.60 | 0.72–0.75 | 0.62–0.65 | 2 of 2 | 2 of 2 |
| answers at once | warm | 0.27–0.28 | 0.42–0.44 | 0.34–0.35 | 3 of 3 | 3 of 3 |
| answers 0.2 s or 0.6 s late | warm | 0.29–0.32 | 0.43–0.49 | 0.66–1.11 | 0 of 2 | 2 of 2 |

- At start OpenCode asks the terminal for its colours, version, cursor place and size, and draws the input box only after the answers, or after about 1 s without them. So the order of `hello` and the input box depends on who is attached. A paste before the box is dropped without a sign.
- `ESC[?2004h` comes before `hello` and before the box in every run. It is not a safe sign.
- **Safe sign: `hello` was received, the alternate screen is on, and the cursor is shown.** OpenCode hides the cursor before it turns the alternate screen on, so the three are first true together when the box is there. It held in all 19 runs of the table and in the later runs, where every paste reached the box.
- **Not settled:** the answers were made by our script, not by the app's terminal. A start-up dialog over the input box was not met.

**Special prompts.** The paste and the prompt flag gave the same result wherever both were tried.

- Plain text, sent as written: a first word `/acme` or `/new start …`, `/docs/notes.txt is …`, `!echo …` (no shell mode), `# …`, and `@file` in the middle or at the start. `@file` stays text: `files` is empty.
- **Return is taken by a popup** when a prompt that is not collapsed ends in an `@word` or is only a `/word`: `say hello @notes.txt`, `say hello @no-such-thing-zzz`, `/help`, `/zzz-no-such`. Nothing is sent, and no session is made. The prompt flag has the same fault, so today's launch can also stop there.
- **One space at the end cures it:** all of these pastes were then sent as plain text, with the space. With the flag it was tried for `say hello @notes.txt` and `/help`, and worked.
- **A real command runs.** `/goal finish …` and `/review …` ran as commands, and the event has the command's own long text, not what was typed. `/cd …` and `/btw …` sent nothing and made no session. A space in front makes a short prompt plain text, but not a collapsed one, because the space is removed; a word in front (`Task: /goal …`) works for both.

**Where this differs from the spec.**

- Lines 34 to 51 (the table): `patch` has no row, so an armed session with a GPT model could not change a file with OpenCode's own tools. It needs a reading of its own, because one call names several files. `todowrite` has no row either.
- Line 105: "The first prompt is submitted at launch" no longer holds if the host types it. The host must wait for the safe sign above, not for `hello` alone; add one space at the end of the text; and compare the text in the event without spaces and line breaks at both ends. A prompt that starts with a real command needs a rule of its own, because its event text is different.
- If no `session.inbox.enqueued` comes after the Return, the prompt was not sent. A second Return sent it in the one popup case tried.
- Line 48: `codemode: true` also comes with a tool that is not offered, such as `write`. The name must have a server part.
- Line 48 and 49: a server with `codemode: false` is offered directly, so a `<server>_<tool>` with `codemode: false` is not always our own server.
- Line 53: `~/…` arrives unexpanded and must be expanded, not joined to the folder.
- Line 55: `.` is replaced by `_`, so the servers `c.d` and `c_d` cannot be told apart.
- Line 57: OpenCode's own tools do fire an inner `tool.before`, so that call refuses them. A check for computed names is not needed to see a call, and it would also send back `tools["watchtower-workbench"][…]`, the usual way to write that name. `fetch` is the one call found with no inner `tool.before`; `permission.evaluate` sees it even under another name. A refusal there stops the request (row 10).
- `tools` in `execute` also has `browser`, `generate_image`, `generate_video` and `classify`, which the spec does not name. They were not called.

## Still open

- A built-in provider's key in the environment and a local Ollama under `opencode acp` with the private config.
- A paid provider: its real error answers (the ChatGPT plan limits among them), usage, cost and cache writes, and whether its tools are announced before the first runs.
- `OPENCODE_SESSION_ID` in a subagent's shell; `session.deleted`.
