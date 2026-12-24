# Copilot CLI capture 1.0.125

Captured 2026-12-14 for task C0 of `docs/superpowers/plans/2026-12-14-copilot-harness.md`. The CLI was 1.0.125
for every capture except the TUI runs and `statusline.json`. Those ran on 1.0.126, which the CLI downloaded and
applied on its own during the capture (`autoUpdate` defaults to true; `--no-auto-update` or `COPILOT_AUTO_UPDATE=false`
opts a launch out).

The capture setup:

- A throw-away `COPILOT_HOME` and a scratch git folder.
- Synthetic prompts only.
- `GH_TOKEN` and `GITHUB_TOKEN` were removed from the environment.

Every fixture was reduced from the raw capture:

- Keys and types are kept.
- Ids are replaced with `00000000-0000-4000-8000-<n>`.
- Strings become `example`.
- Numbers become 0, except JSON-RPC ids, `protocolVersion` and `session.start`'s `data.version` (the events format, `1`).
- The values of enum-like keys (`type`, `kind`, `stopReason`, …) are kept, and so are version strings.

`TestCopilotGoldensRedacted` (`../../redaction_test.go`) enforces this.

## Findings, row by row

| # | Found | Fixtures | Effect on the spec |
|---|---|---|---|
| 0.1 | `events.jsonl`: every line is `{type, data, id, parentId, timestamp}`. Types seen: `session.start` (`data.copilotVersion`), `session.model_change`, `session.auto_mode_resolved`, `session.info`, `instruction.update`, `user.message`, `system.message`, `assistant.turn_start`, `session.tool_baseline`, `session.usage_record`, `assistant.message` (`content`, `model`, `outputTokens`, `toolRequests`), `assistant.turn_end`, `session.usage_checkpoint` (`totalNanoAiu`, `totalPremiumRequests`), `tool.execution_start`, `permission.requested`, `permission.completed`, `tool.execution_complete`, `abort`. `session.start` carries the events format in `data.version`: `1` (kept in the fixture; C3 reads format 1). Observed in the raw capture, not fixtured: the hook-file runs also wrote `hook.start`, `hook.end`, `session.context_changed` and `session.shutdown`, and after an `abort` Copilot still wrote `permission.completed`, `assistant.turn_end`, `session.usage_checkpoint` and `session.shutdown`. Subagent, compaction and error events were not observed. | `events/acp-session.jsonl` | C3 and C5 as planned. Credits per session come from `session.usage_checkpoint` (nano-AIU, not USD). |
| 0.2 | Every hook named in the spec fires on a user-level hook file. camelCase events get `sessionId`, `timestamp` (an int), `cwd`, `toolName`, `toolArgs` and `toolCallId`. `agentStop` gets `transcriptPath`, `stopReason` and `stop_hook_active`. `PermissionRequest` gets `hookName`, `toolInput` and `permissionSuggestions`. `Notification` gets `title` "Permission needed", `notification_type` `permission_prompt` and `message`. **`agentStop` stdout `{"decision":"block","reason":…}` continues the turn**; the second `agentStop` arrives with `stop_hook_active: true` (`hooks/agentStop.blocked-again.stdin.json`). **`preToolUse` stdout `{"permissionDecision":"deny",…}` denies the tool.** | `hooks/*.stdin.json`, `hooks/*.stdout.json` | Ask guard and Watchman deny are supported, not gaps. |
| 0.3 | The `hooks` key of the folder's `.claude/settings.json` fires **only in a trusted folder**. In an untrusted folder the CLI prints a warning and skips repository hooks. The Claude-named events get Claude field names (`session_id`, `tool_name` "Bash", `tool_input`, `tool_use_id`, `transcript_path`, a string `timestamp`). Hook processes inherit the parent environment, plus `COPILOT_CLI`, `COPILOT_HOME`, `COPILOT_HOOK_DIR`, `COPILOT_PROJECT_DIR` and others. | `hooks/*.claude-settings.stdin.json` | P4 fires only in folders the owner trusted. P4 stays as specified. |
| 0.4 | The prompt is sent with Enter (`\r`) once start-up finishes. An Enter sent earlier is refused ("Managed account policy is still loading…"), and the text stays in the composer. Backspace (`0x7f`) removes exactly one character. Ctrl-C once interrupts; a second Ctrl-C exits. Esc in the permission dialog cancels the tool ("Operation aborted by user"). The TUI reports its state in OSC 7501: `idle`, `working`, `blocked` with `kind=permission` while it waits on an approval, and `done`. **A turn cancelled with Esc fires no `agentStop`.** Not observed: the composer newline key, input while a turn runs, and the signed-out screen (the keychain sign-in survives an empty `COPILOT_HOME`). | `tui/osc-7501.txt`, `tui/permission-dialog.txt` | C2: live status needs an idle signal besides `agentStop` (see the follow-ups). `ComposerNewline` stays undeclared until captured. |
| 0.5 | `sessions list --remote --json` exits 0 with `{"sessions":[]}` in about 7 s, even with an empty `COPILOT_HOME`. Offline (a dead proxy), it exits 1 after about 5 s with `failed to list remote sessions: proxied request failed…`. A signed-out state could not be produced without signing the owner out. A malformed `COPILOT_GITHUB_TOKEN` did not make the probe or a `-p` run fail. | `probe/*` | C1's `AuthStatus`: exit 0 means signed in, and an offline error class means unknown. Signed-out text was not observed, so C1 treats any other non-zero exit as `unknown`, not as `signed_out`. |
| 0.6 | `initialize`: `protocolVersion` 1; `loadSession`; MCP `http`/`sse`; prompt `image` and `embeddedContext`, no `audio`; session `close`/`list`; `authMethods` `copilot-login` with `_meta.terminal-auth`; `_meta.steering.supported` true. `session/new`: `configOptions` are `mode` (agent, plan, autopilot) and `allow_all` (off, auto, on), **with no model option**. The prompt result is `{stopReason, usage{inputTokens, outputTokens, totalTokens, thoughtTokens, cachedReadTokens, cachedWriteTokens}}`. `usage_update` carries only `used`/`size` of the context window; ACP carries no credits. `session/request_permission` offers `allow_once`, `allow_always` and `reject_once`; a reject fails the tool. **A fresh private `COPILOT_HOME` keeps the sign-in: `session/new` and full turns succeed.** Not observed: quota and signed-out errors. **Unverified:** whether ACP (automation) turns are billed or rate-limited differently from interactive ones; this capture proves sign-in only, so C7 must not read it as billing evidence. | `acp/*.json` | P9 takes its "isolated batch" branch, and D5 holds. C7 sets the model with the `--model` launch flag, not a config option. The usage ledger gets tokens per turn from the prompt result; credits come only from `--usage-output-file`. |
| 0.7 | `statusLine` (in `settings.json`, not `config.json`) gets `session_id`, `transcript_path`, `model`, `cost` (premium requests, durations, lines), `context_window` and `ai_used.total_nano_aiu`: **session totals only, no account quota or reset time**. `/usage` has no CLI read-out. `--usage-output-file` writes per-run totals: `totalNanoAiu`, `totalPremiumRequestCost`, `tokenDetails`, and `modelMetrics` per model. | `statusline.json`, `usage-output.json` | **P6: there is no account-wide read-out, so `PlanUsage` is not implemented and `Caps.Quota` stays false.** C6 shrinks to the declared gap. Per-run credits go to the usage ledger (C7). |
| 0.8 | Not observed: no rate limit was hit. | — | The C7 classifier keeps the spec's text patterns, marked unverified. |
| 0.9 | A second run, against a throw-away `COPILOT_HOME` and a small test MCP server (named `server` in the fixtures). Copilot asks before **every** MCP call; the request has only `toolCallId`, `title`, `kind`, `status` and `rawInput`, and the MCP server chooses that `title`. A reject ends the whole turn: the tool step fails, a chunk without `messageId` says "Info: Operation cancelled by user", and the turn still ends with `end_turn`. With `--allow-tool=<server> --available-tools=<server>` the server's tools run unasked and every built-in is gone; the match is exact, not by prefix. A name in the allowlist that nothing has gives a chunk "Info: Unknown tool name in the tool allowlist: …". A server of the same name in the home's `mcp-config.json` replaces the one from `session/new` and inherits the permission. The built-ins `view` (inside the cwd), `sql` and `session_store_sql` never ask. The home's MCP servers start at `session/new` and its hooks get every prompt; no flag turns all of them off. Prompt and answer are also in `<COPILOT_HOME>/session-store.db` and its `-wal`. A fresh home signs itself in. `--model` was refused for all five names tried (JSON-RPC -32603, `… Model "example" is not available.`); without the flag and with Auto it works. **Not established:** that an allowlist of only unknown names leaves no tool at all; that a prompt works with `--disallow-temp-dir` and a cwd under the temp folder (`session/new` does). | `permission/*.jsonl` (first line: the flags), `../failures/messages.txt` (the model text) | Decision D: every call has a home of its own, a server name nobody can know ahead, and the flags above; the gate refuses what still asks, and the call then fails. |

## Follow-ups for the plan

- C2: a turn cancelled with Esc or Ctrl-C ends with an `abort` event in `events.jsonl` and an OSC 7501 `idle`, and with no
  `agentStop`. The session state must not stay `working`. Test: `TestCopilotStatusIdleAfterAbort` (the feed's `abort`
  event moves the row to idle).
- C2: OSC 7501 `blocked:kind=permission` is a second permission-wait signal beside the `PermissionRequest` and
  `Notification` hooks. The hooks stay the source; the OSC signal is not used in v1.
- C2, unverified: the hook file key `PermissionRequest` (capital P, unlike the other camelCase keys) while the payload's
  `hookName` is `permissionRequest`. Which key spellings Copilot fires the hook for was not checked; the hook file
  lists `PermissionRequest` only.
- C2, unverified: the `postToolUse` after an Esc in the permission dialog was not captured. The session-state reader
  treats `resultType` `rejected`, or a non-success result whose text says "aborted by user", as the cancel; the feed's
  `abort` stays the captured signal.
- C1/C2: the CLI updates itself between launches. The feed's tolerance of unknown events covers this; the launch does
  not pass `--no-auto-update`, because that is the owner's setting.
