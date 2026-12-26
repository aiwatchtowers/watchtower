# Pi as a Watchtower harness

**Target:** #2998 (group #2850). **Builds on:** [2026-12-13-harness-modules-design](2026-12-13-harness-modules-design.md) (the core spec: interface, facets, registry, phase 0, parity contract) and its plan [2026-12-13-harness-modules-phase0](../plans/2026-12-13-harness-modules-phase0.md). This spec never overrides the core spec. Where it needs a phase-0 piece it names the plan's task ("phase-0 Task N", N = 1–11). Where phase 0 is too thin it extends it additively (§"Additive extensions to phase 0"). **Facts:** [research 2026-12-13-new-harnesses](../research/2026-12-13-new-harnesses.md), Pi section, and the docs of the installed Pi 1.10.0 package. **Checklist:** [docs/features/adding-a-harness.md](../../features/adding-a-harness.md). **Design:** [docs/design/mockups/harness-pi/](../../design/mockups/harness-pi/README.md). **Sibling:** the OpenCode spec (`2026-12-13-harness-opencode-design.md`, branch `wt/2852-opencode-spec`) owns the shared onboarding grid and the Workbench path-field rule; Pi reuses them.

Pi (`pi`, npm package `@earendil-works/pi-coding-agent`) is a terminal coding agent that runs on many model providers. The owner signs in to one or more of them (`pi auth login <provider>`, or `/login` in the TUI). Watchtower drives it through Pi's own protocols, with no ACP:
- the TUI in the workbench terminal;
- `pi --mode rpc` (JSONL over stdin/stdout) for LLM calls;
- a TypeScript extension that Watchtower passes with `-e`.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The new harnesses are OpenCode, agy, Copilot CLI and Pi. Qwen Code is DEFERRED (not cancelled): no spec now; revisit on a new owner ask. | ask #2487; owner, conversation 2026-12-13 ("Qwen Code пока не делаем… отметь как отложенный") |
| D2 | Pi stays on its native protocol (`pi --mode rpc`), not ACP. Workbench sessions stay native too: the live TUI in the terminal plus a Go transcript reader. | ask #2489; core spec D5, D9 |
| D3 | Claude and Codex UX must not get worse. | ask #2489; core spec D7 |
| D4 | All Pi code lives only in its module, `internal/harness/pi`. | conversation (decisions #125, #126); core spec D3, D4 |
| D5 | A harness works across all of Watchtower, not only in the workbench. | owner comment #1455 on #2850; core spec D1 |
| D6 | This spec treats the session agent, analytics, plan limits and the LLM transport as four separate decisions. It follows adding-a-harness.md and adds choosing the harness in Settings and in onboarding. | owner, 2026-12-13, brief of #2998 (conversation) |
| D7 | An unknown id never falls back. A new harness becomes a fallback peer only through the owner's config edit. Read-compat stays. | core spec P1–P3 (owner-confirmed in its review) |
| D8 | The Settings and onboarding layout for Pi follows the approved mockup (`docs/design/mockups/harness-pi/`, round 2: six tiles in the two-column grid, no preselected subscription). | ask #2556 (approved by the owner 2026-12-14, no comments) |

**Proposed in this spec, pending owner review** (marked "(PI-P#)" where they appear):

| # | Proposal |
|---|---|
| PI-P1 | **Plan limits are out of scope.** Pi has no quota read-out (it reports usage and cost per message only), so `Caps.Quota=false` and the module has no `PlanUsage` facet. Settings shows no plan-limits block for Pi, the menu bar shows no Pi row, and Pi is never a fallback peer (core P2 already requires `Caps.Quota` for that). A quota error from Pi's provider is typed `QuotaExceeded` and shown; nothing switches. |
| PI-P2 | **Slack Live is out of scope for Pi.** Pi has no Slack connector, so the module has no `SlackLive` facet. On Pi, Slack runs Full or Off, never Live, the same as on Ollama today. |
| PI-P3 | **Workbench Pi sessions run without permission prompts,** as Pi itself does: Pi core has no approval system. `permission_wait=false`; the phone offers no permission answers for a Pi session (PROJ-21 refuses `not_supported`); the status never shows "waiting for permission" for Pi. Watchtower adds no approval layer of its own to Pi's tools. **Watchman consequence:** WATCHMAN's permission decisions never fire for a Pi session (there is no permission event to decide). Watchman still handles a Pi session's asks and idle turns, and its `watchman-guard` PreToolUse hook has no Pi twin. The Watchman panel shows "Pi asks no permissions" for a Pi session handed to it. Test `TestWatchmanPiSessionNoPermissionDecisions`. |
| PI-P4 | **Watchtower installs nothing into `~/.pi`.** The workbench extension, the MCP server registration and the skill are passed per launch (`-e`, `pi.registerMcpServer`, `--skill`), so the owner's own `pi` runs stay untouched. `WorkbenchSetup.HookConfigPaths` is empty for Pi. |
| PI-P5 | **LLM chats and agent children keep no Pi session files** (`--no-session`). A warm chat process keeps its history in memory; a respawned one gets the history replayed from the DB (`chat.ReplayFromDB`, the same path Claude's chats use under files-outside-db G11). So no chat text lands outside the DB: nothing to purge on delete or revoke, nothing for Time Machine, no plaintext file. The owner's Pi history and agent analytics (AGENTLOG-04) see only workbench sessions. |
| PI-P6 | **The onboarding sign-in panel gets one new control for Pi,** a "Subscription" menu. `pi auth login` needs a provider, and the app cannot derive which plan the owner pays for. The list holds only Pi's sign-in subscriptions (Pi 1.10.0 `docs/subscriptions.md`, re-checked by capture C6): `openai` ("ChatGPT"), `openai-codex` ("ChatGPT plan, Codex"), `github-copilot` ("GitHub Copilot"), `google-ai-ultra` ("Google AI Ultra"), `kimi-coding` ("Kimi Coding"), `meta` ("Meta Muse"), `xai` ("SuperGrok / X Premium"). API-key plans are set up in Pi itself. |
| PI-P7 | **Pin the minimum Pi version to 1.10.0** (the captured one) and guard the transcript format by its `version` field (3). An older Pi shows "Update Pi" in setup and is refused at launch. A newer Pi runs. A transcript of an unknown version becomes one "unsupported format" feed entry. |

## Non-goals

- **Qwen Code** — deferred (D1). No module, no registry row, no spec now.
- Plan limits for Pi (PI-P1), Slack Live on Pi (PI-P2), a Watchtower approval layer over Pi's tools (PI-P3).
- ACP for Pi (D2). Pi packages, themes and prompt templates. Watchtower never installs them.
- Pi as a fallback peer. Only the owner's config edit could make it one (D7), and without `Caps.Quota` the router never picks it.

## Pi's facets at a glance

| Facet (core spec) | What Pi gives | Module does | Section |
|---|---|---|---|
| `SessionAgent` | TUI; `--session-id` (use or create); `@file` first message; extension events (`session_start`, `agent_start`, `agent_settled`, `agent_before_settle`, `ui_prompt_start/end`, `session_shutdown`); `pi.registerFlag`, `pi.registerMcpServer`; `--skill` | `LaunchViaCLI` launch, a Watchtower extension that forwards events to `watchtower workbench hook --agent pi <event>`, MCP per session, ask guard on `agent_before_settle` | §A |
| `Feed` | JSONL v3 session file per session under `~/.pi/agent/sessions/--<cwd>--/<ts>_<id>.jsonl` | Go reader: messages → feed entries, version guard | §A |
| `WorkbenchSetup` | Nothing global is needed | `HookConfigPaths` empty; integrate status `agents[]` part checks binary, version, extension file (PI-P4) | §A |
| `Coach` | `AGENTS.md`/`CLAUDE.md` context files, `~/.pi/agent/APPEND_SYSTEM.md`, skills in `.agents/skills` | `InstructionFiles` lists them | §A |
| `Analytics` | Per-assistant-message `usage` (input, output, cacheRead, cacheWrite, cost.total), model, tool results with `isError`, timestamps | agentlog importer over workbench session files | §B |
| `PlanUsage` | None | absent (PI-P1) | §C |
| `LLM` | `pi --mode rpc`: `prompt` (with images), `steer`, `follow_up`, `abort`, `get_available_models`, `set_model`; events `message_update`/`message_end`(usage)/`tool_execution_*`/`agent_settled`, `extension_ui_request` | Native RPC client in the module: batch, warm chat, tools via MCP, chat gate | §D |
| `SlackLive` | None | absent (PI-P2) | — |

## Additive extensions to phase 0

Phase-0 facets are thin: `Feed` has only `TranscriptDir`, `Analytics` only `AnalyticsRoots`, `setup.login` only `argv`. Pi needs more. Each extension below is **optional**:
- a new method on a facet interface goes in a separate optional interface found through `harness.As`, so Claude, Codex and Ollama compile and behave unchanged;
- a new JSON field is omitted when empty (`omitempty`), so the `agents --json` output for Claude and Codex stays byte-identical.

Each extension lands in the task named here, together with:
- its conformance cell (phase-0 Task 5 suite: one cell per optional method; "not implemented" passes for modules without it);
- the `agents --json` golden `cmd/testdata/agents_v1.json` (`-update`);
- the generated `agent_capabilities.json` (`make gen-agents`), when the JSON changes.

The OpenCode spec makes the same kind of optional additions. Where both specs add the same field, the first task to land adds it and the other reuses it. The builder checks the umbrella branch before adding one.

| # | Extension | Shape | Task |
|---|---|---|---|
| X1 | `FeedLocator` | `LocateTranscript(e Env, sessionID, cwd string) (path string, ok bool, err error)` on an optional interface next to `Feed` | T3 |
| X2 | `FeedVersionGuard` | `TranscriptFormat(path string) (version int, supported bool, err error)`; the feed shows one "unsupported format" entry when `supported` is false | T3 |
| X3 | `setup.login.choices` | `[{id, label}]` on the setup row; when present Swift shows a menu and runs `argv` + the picked `id` | T1 |
| X4 | `setup.min_version` | a version string; integrate status and `launch-args` compare it with `pi --version` | T1 |
| X5 | `launch.cli_fills` | a list of inputs (`session_id`, `model`, `brief_file`) Swift passes to `launch-args` as flags (`--session-id`, `--model`, `--brief-file`), appending nothing itself. `launch-args` output gains `resume` (bool). Absent for Codex, so Codex keeps today's call | T2 |
| X6 | `AnalyticsFilter` | `AnalyticsSessionFilter(e Env) func(path string) (sessionID string, keep bool)` next to `AnalyticsRoots` | T4 |

**No `transcript_lookup: "pi_jsonl"`.** No Swift code reads a Pi transcript. With X5, Go's `launch-args` decides between resume and a fresh start through X1, and the Go feed serves the chat feed. So the Pi row's `session.transcript_lookup` is `"none"`. That value exists for Ollama-style rows. If phase-0 Task 9 has no such value, T2 adds it with the same golden update.

## Step 0 — live capture (first task, before any code)

The research left these unverified. Each one decides a cap or a parser, so task T0 captures them on a signed-in Pi and commits the goldens under `internal/harness/pi/testdata/capture/`.

**Sign-in.** Run `pi`, type `/login`, pick a subscription (or run `pi auth login <provider>`). The captures need a real plan. The ChatGPT plan (`openai-codex`) is the cheapest one the owner already has.

**Scrubbing (public repo).** A scrubber in the T0 test helper rewrites every golden before it is written:
- the cwd → `/work/repo`, the home directory → `/home/owner`;
- session ids and entry ids → stable `00000000-…-000N` by order of first appearance;
- timestamps → a fixed base time plus the original deltas;
- account ids, emails, bearer and API-key shapes → `<redacted>`.

`TestPiCaptureGoldensScrubbed` walks `internal/harness/pi/testdata/` and fails on:
- `/Users/` or `/home/` outside `/home/owner`;
- an email shape outside `example.com`;
- `sk-`, `ghp_`, `gho_`, `xox` or `eyJ` token shapes, or a 32+ char hex or base64 run outside the scrubbed-id form.

The leak check (`scripts/leak-check.sh`) runs over the commit as well.

| # | Capture | Decides |
|---|---|---|
| C1 | RPC transcript of one `prompt` turn with text streaming and one MCP tool call (direct exposure) | stream mapping, tool events, `message_end` usage shape |
| C2 | `extension_ui_request`/`response` round trip from a `tool_call` gate (`ctx.ui.confirm`) over RPC | chat gate (§D) |
| C3 | `--no-mcp` together with `pi.registerMcpServer` from an `-e` extension; `--tools 'read,grep,find,ls,mcp__wt__*'` hides the owner's own `mcp.json` servers | MCP isolation of chats (§D) |
| C4 | Session file of a workbench run: header, user/assistant/toolResult entries, compaction, a `--session-id` resume appending to the same file, and a v2 file migrated to v3 on load (rewritten in place) | feed and analytics parsers (§A, §B) |
| C5 | `agent_before_settle` requesting a continuation (ask guard); `agent_settled.aborted` after Esc | ask guard, interrupt signal |
| C6 | `pi --list-models` signed in, signed out, with only an API key while offline, and with a sign-in that lists zero models; `pi auth check --model <m> --json`; `pi --version`; `pi auth login --help` provider list | `AuthStatus`, model list, PI-P6 choices |
| C7 | Provider errors as they reach the stream: 429, plan limit reached, 401/expired login, 5xx overload | failure classifier |
| C8 | TUI composer keys: newline, submit, whether a line typed while working steers or queues | `midturn_input`, phone input. **Blocks T2** (the session row's input profile) |
| C9 | Two Pi processes refreshing the same OAuth login at once | writers of `auth.json`, the refresh-race row |
| C10 | `curl -fsSL https://pi.dev/install.sh | sh` install location and `pi update self` | `AgentSetup.nativeRoots`, update recipe |
| C11 | Isolation: with a hostile agent dir (below), does each flag hold? `-e <file>` still loads under `--no-extensions`; `--no-context-files` drops `AGENTS.md`/`CLAUDE.md`; whether `--system-prompt` drops `SYSTEM.md` and `APPEND_SYSTEM.md`; whether `settings.json` `defaultTools`/`packages` leak; whether `--no-mcp` drops `mcp.json` servers but keeps (or drops) `registerMcpServer` ones; every flag of §D exists in 1.10.0 (`pi --help` golden) | the isolation contract (§D) |

If a capture shows a cap cannot be met, the module declares it `unsupported` in its caps, with a reason. The conformance suite accepts only declared gaps (core spec). The T0 report lists every such change against this spec for the owner.

## A. Session agent (workbench)

### Launch

Pi's launch needs per-start work: write the extension and skill files with the absolute `watchtower` path baked in, and decide resume vs fresh. Swift starts the binary, so the actor must be Go. The module therefore declares **`Caps.LaunchViaCLI = true`**, the path Codex uses today. Swift calls:

```
watchtower workbench launch-args --agent pi --workbench N --session-id <uuid> [--model <m>] [--brief-file <path>] --json
```

The flags come from the row's `launch.cli_fills` (X5). The command:
1. Checks `providers.Allowed("pi")` (policy), finds `pi` (`agents.pi.path`, else `PATH` plus the row's `path_probe_dirs`). It runs `pi --version` and compares it with `setup.min_version` (X4).
2. Writes the extension `<workspace>/harness/pi/ext/watchtower-pi-v<F>.ts`, where `F` is the extension format version, a constant in the module. The source is embedded with `//go:embed`. At write time it gets the absolute path of the running `watchtower` binary, and `F` in a header line.
3. Writes the skill dir `<workspace>/harness/pi/skills/watchtower-workbench/SKILL.md` from the devpack embed.
4. Write rule for both files: write to `<name>.tmp-<pid>` and rename over the target, but only when the bytes differ. A newer format gets a new file name (`-v<F+1>`), so an older app never overwrites a newer extension: each app passes its own file. Old files are not deleted at launch, because a running Pi may reload them. Integrate repair deletes files of a lower format than its own.
5. Locates the session's transcript through X1 (`~/.pi/agent/sessions`, by cwd and session id). Found → `resume: true`.
6. Prints `{binary, path_prepend, args, resume}`:
   - `args` = `["-e", <abs ext>, "--skill", <abs skill dir>, "--wt-session", <session row id>, "--session-id", <uuid>]`;
   - plus `["--model", <m>]` when `--model` was given;
   - plus `["@" + <brief file>]` when `resume` is false and `--brief-file` was given.

   Resume = the same `--session-id`, which Pi reopens. The core recipe's `{resume_id}` is this same session id for Pi.

The registry row still carries a `launch` recipe for display and the bundled fallback: `{binary:"pi", args:["--session-id","{session_id}"]}`. With `LaunchViaCLI` set, Swift never starts Pi from that recipe. When the CLI cannot be run, Swift shows the launch error ("Watchtower couldn't prepare Pi's session"), as for Codex today.

Exit codes (today's contract):
- `0` ok.
- `3` not found: `{"error":"agent_not_found","kind":"pi"}`.
- `4` too old: `{"error":"agent_too_old","kind":"pi","min":"1.10.0","found":"<v>"}`. Swift shows the row's `copy.too_old` ("Update Pi to 1.10.0 or later: `pi update self`").
- `5` file write failed: `{"error":"prepare_failed","detail":"<op>: <err>"}`. Swift shows the launch error card with the detail, and **Pi is not started**.
- `1` any other error.

**`WATCHTOWER_TERMINAL_SESSION_ID`** is already set for every agent PTY (`sessionstart.SessionRowEnv`). The extension uses it as its run check (below).

### The extension (hook bridge)

The extension registers the flag `--wt-session` (`pi.registerFlag`). It is **inert** (registers no handler, no MCP, no tool, prints nothing) unless all of these hold:
- the flag is present;
- `process.env.WATCHTOWER_TERMINAL_SESSION_ID` equals the flag value;
- the baked `watchtower` path is an executable file.

So:
- outside Watchtower (no env);
- a Pi started by a tool inside a Watchtower session (it inherits the env but gets no `--wt-session` flag and no `-e`);
- a run whose binary was removed;

all run Pi as the owner configured it. The extension is the only file passed with `-e` to a workbench Pi.

When active, the extension:
- On `session_start`, `agent_start`, `agent_settled`, `ui_prompt_start`, `ui_prompt_end` and `session_shutdown`: spawns the baked binary `watchtower workbench hook --agent pi <event>` (phase-0 Task 6 generic hook) with the event JSON on stdin. It adds `{"wt_session":<id>,"pi_pid":<pid>,"at":<ms>}` and sets `WATCHTOWER_TERMINAL_SESSION_ID` in the child's env. The spawn is fire-and-forget with a 5 s kill (Claude's `session-state` hook timeout). Pi never waits on it.
- On `session_start`, registers the watchtower-workbench MCP server with `pi.registerMcpServer("watchtower-workbench", {command:<baked binary>, args:["mcp","--workbench",<N>]})` (direct exposure; N comes from a second flag `--wt-workbench`, which `launch-args` adds).
- On `agent_before_settle`, runs the ask guard: the same check as Claude's Stop hook, through the same binary (`watchtower workbench hook --agent pi before_settle`), awaited with a **30 s** timeout (Claude's Stop hook uses 30 s). When the guard answers "open ask not filed", the extension asks for one continuation with the guard's message. It never asks a second time in the same settle. A guard error or timeout means no continuation (fail open, PROJ-13: never trap a turn).

`Normalize` maps the bridge's events to `harness.Event`:
- `agent_start` → working;
- `agent_settled` → idle (`aborted` → interrupted; an error stop reason → failed);
- `session_shutdown` → ended.

`ui_prompt_*` events are a prompt-detection hint for `send_to_session` (PROJ-12: never type into an open prompt). They are not a permission wait (PI-P3).

Not found: `NotFoundReason` = generic `agent_not_found{kind:"pi"}` (phase-0 Task 9), message "Pi is not installed. Install it from Settings → AI or onboarding."

**Extension tests** run the TypeScript under `node` (Node ≥ 22.6, `--experimental-strip-types`), with a fake `pi` API object and a fake `watchtower` script:
- `TestPiExtensionInertWithoutRunID`: no env / env ≠ flag / no flag / nested Pi env without the flag / binary missing. Each case registers nothing and spawns nothing.
- `TestPiExtensionForwardsEvents`: payload and env of each event.
- `TestPROJ13_PiGuardNeverTrapsATurn`: guard error, guard timeout and a second settle all give no continuation.
- `TestPiHookTimeoutDoesNotBlockPi`: a fake hook that hangs; Pi's handler returns at once and the child is killed at 5 s (fake clock in the extension's timer seam, no wall-clock wait).

They skip with a reason when `node` is missing. T2 adds `actions/setup-node` (pinned by SHA, Node 22 LTS) to the `go-test` job of `.github/workflows/ci.yml` and sets `WATCHTOWER_REQUIRE_NODE=1` there, so CI fails instead of skipping. If the OpenCode track already added bun, the test runs under bun too.

### Caps (session row)

The captures may change these values (Step 0).

| Cap | Value | Why |
|---|---|---|
| `state_events` | true | extension events |
| `failure_signal` | `hook` | the bridge sends `agent_settled` with the error stop reason |
| `interrupt_signal` | true | `agent_settled.aborted` |
| `idle_signal` | true | `agent_settled` |
| `permission_wait` | false | PI-P3 |
| `midturn_input` | from C8 (false if unclear) | Pi queues or steers; held as with Codex if unclear |
| `phone_input` | true | lines held until idle (PROJ-16) |
| `elicitation` | false | — |
| `registry_probe` | false | — |
| `compressed_transcript` | false | — |
| `subagent_feed` | false | Pi core has no subagents |
| `analytics` | true once T4 lands (false before) | — |
| `launch_hooks` | true | the extension is passed at launch |
| `background_tasks` | false | — |
| `app_session_id` | true | `--session-id` |
| `analytics_context` | false | the transcript has no context-part breakdown |
| `claude_session_files` | false | — |

### Feed

`TranscriptDir` = `~/.pi/agent/sessions/`. `LocateTranscript` (X1) finds `--<cwd encoded>--/*_<session-id>.jsonl`. To encode the cwd, drop the leading separator and turn `/`, `\` and `:` into `-`. C4 confirms this rule.

The reader is read-only (FEED-01) and keeps only dialog (FEED-02):
- `message` with role `user` → owner entry; `assistant` text → agent entry; `toolResult` → event entry with the tool name and error flag, no output text.
- `model_change`, `thinking_level_change` and `compaction` → event entries.
- Unknown entry types are skipped. A truncated last line waits for the next read.
- Header `version` ≠ 3 → one "unsupported format" entry (X2, PI-P7).
- The file shrinks or its header changes, as when Pi rewrites a v2 file to v3 on load → re-read from the start, deduplicated by entry id.
- The phone chat uses the same feed (FEED-05).

### WorkbenchSetup

Nothing global is installed (PI-P4). The integrate status `agents[]` part for `pi` reports:
- `found`;
- `version` against `min_version`;
- `extension`: the current format file is present and its bytes match;
- `mcp: "per_session"`.

`repair_argv` re-writes the extension and skill files and removes lower-format extension files. `HookConfigPaths` is empty, so Watchman's guard install (WATCHMAN-05) has nothing to install for Pi.

### Coach

`InstructionFiles`:
- the repo's `AGENTS.md` (Pi also reads `CLAUDE.md`);
- the user-level `~/.pi/agent/APPEND_SYSTEM.md`;
- skills in `.agents/skills/`.

Coach destinations use the neutral `(destination, harness)` pairs from phase-0 Task 8: `instructions_user`, `instructions_repo` and `skill_repo`, each with harness `pi`. The LLM-facing coach surface does not change for Claude and Codex: `TestCoachPromptUnchanged` and `TestCoachToolSurfaceUnchanged` stay green. Pi's Coach fragments are appended only when a Pi session is analysed.

### Swift

No Swift code names Pi. `DataSessionAgent` (phase-0 Task 10) reads the `pi` row:
- launch through `launch-args` (`caps.launch_via_cli`, X5);
- input profile (from C8);
- `transcript_lookup: "none"`;
- `settings_dirs: [".pi"]`;
- copy.

`AgentSetup` for onboarding comes from the row's `setup`:
- product name: "Pi";
- install: `curl -fsSL https://pi.dev/install.sh | sh`;
- sign-in: `argv: ["pi","auth","login"]` + `choices` (X3, PI-P6);
- login help probe: `auth --help`;
- path key: `agents.pi.path`;
- native roots: from C10;
- update: `pi update self`;
- `min_version: "1.10.0"` (X4).

**Tasks:** T0, T1, T2, T3, T6 (see the task table).

## B. Agent analytics

The agentlog importer reads the same workbench session files as the feed. AGENTLOG-04 is row-driven: Codex's amendment reads only the workbench's codex rows. Pi follows the same rule.

**Filter (X6).** `AnalyticsRoots` = `[~/.pi/agent/sessions]`. `AnalyticsSessionFilter` keeps a file only when its file-name session id equals the `agent_session_id` of a `terminal_sessions` row with `kind='pi'` in a workbench. Every other Pi session of the owner is skipped unread.

**This is an AGENTLOG-04 amendment** (`docs/inventory/agent-analytics.md`), the Pi twin of Codex's. It changes an inventory entry, so it needs the owner's approval in this spec's review. Test `TestAGENTLOG04_PiOnlyWorkbench`.

What it counts:
- one API call per assistant `message` entry, deduplicated by entry `id` (AGENTLOG-02);
- tokens (`input`, `output`, `cacheRead`, `cacheWrite`) and cost `usage.cost.total` (USD as Pi reports it);
- `usage` and `compaction` entries that carry usage count as their own calls, deduplicated by entry id;
- model `provider/model`;
- tool calls from `toolResult` entries (`toolName`, `isError`);
- time from entry timestamps (AGENTLOG-06).

It reads no text (AGENTLOG-01) and never writes to the files (AGENTLOG-05). Metrics outlive the file (AGENTLOG-03).

**Cursor.** It reuses the existing `agent_log_files` table (`path`, `agent`, `size`, `mtime`, `read_offset`, `parser_version`, …). The `agent` CHECK is opened by phase-0 Task 8's agentlogdb migration `00004_agent_open.sql`, so this spec adds **no migration**.
- A restart re-reads from `read_offset`; the entry-id dedupe makes it idempotent.
- **In-place rewrite** (Pi migrates an old file to v3 on load, or compaction rewrites it): when `size < read_offset`, or the stored header hash differs from the file's first line, the file is re-read from 0. Entries already counted are skipped by id, so nothing is counted twice. The header hash goes in the existing `parser_version` column as `pi1:<hash8>`, so no schema change.

`analytics_context=false`: the context panel shows the existing "not measured" caption. After the importer lands, the session row's `analytics` and the Kit's `phone_caps.json` row flip to true in the same task.

**Task:** T4.

## C. Plan limits

Out of scope (PI-P1). Pi gives no quota read-out. Its sign-in plans (ChatGPT, Copilot, Google AI Ultra, …) each have their own limits, which Pi does not expose. The module declares `Caps.Quota=false` and registers no `PlanUsage` facet. So:
- `usage plans --json` lists no Pi bucket;
- Settings hides the health block (`capabilities(for:).quota` is false);
- the menu bar has no Pi row;
- the fallback router never picks Pi (core P2 needs `Caps.Quota`);
- a provider's "limit reached" error is typed `QuotaExceeded` by the classifier (§D) and shown on the chat or job like any typed failure, with no switch.

No task. A later spec may add plan limits per provider if Pi exposes them.

## D. LLM transport

**Registry row** (`internal/providers` via the module):
- `ID: "pi"`, `DisplayName: "Pi"`, `Kind: "cli"`.
- `LiveModels: true`, with no default light or strong model. Empty means Pi's own default model, the same way Ollama's empty means "pick from the live list".
- `ReportName`/`ReportOption: "Pi"`.
- `Subscription{AgentName: "Pi", Plan: "the plan you signed in to in Pi", Usage: "the plan or API key you set up in Pi and count toward its limits, the same as when you use Pi yourself", Limit: "Pi's"}`.

**Caps row** (`internal/providers/caps`; the field types are those of `caps.Capabilities`):

| Cap | Value | How |
|---|---|---|
| `tools` | `watchtower+quick_connections` | MCP per call through the extension's `registerMcpServer` (C3) |
| `tool_events` | true | `tool_execution_start/end` |
| `text_stream` | `"token"` | `message_update` deltas |
| `usage` | `"totals"` | `message_end.usage` has input/output/cache totals per message; no fresh-input split |
| `cost_reported` | true | `usage.cost.total` |
| `images` | true | `prompt` with images |
| `pdfs` | false | Pi's prompt takes no PDFs |
| `web_search` | false | — |
| `read_folder` | `"tools"` | `--tools read,grep,find,ls`; the extension's `tool_call` gate blocks paths outside the folder (fails closed) |
| `turn_cap` | `"counted"` | the client stops after N `turn_end` |
| `interrupt` | `"in_turn"` | `abort` |
| `warm_session` | true | one RPC process per chat |
| `claude_ai_tools` | false | — |
| `reserve_peer` | `""` | PI-P1 |
| `quota` | false | PI-P1 |
| `connect` | `"none"` | — |
| `chat_gate` | true after C2 | `tool_call` → `ctx.ui.confirm` → `extension_ui_request` → the chat gate answers |

**Client** (`internal/harness/pi`, file `rpc.go`). One Go type that speaks strict LF-delimited JSONL. It never splits on U+2028/2029. It correlates `id`s and treats a response without an `id` as a parse error of the last command.

**Isolation contract (batch, chat, agent children).** Pi runs with the owner's agent dir (`~/.pi/agent`). That is the only place Pi reads its login (`auth.json` = `<agent dir>/auth.json`, with no separate override). A private `--agent-dir` with a copied or linked `auth.json` is rejected: a token refresh in the copy would rotate the refresh token and sign the owner's own Pi out.

So Watchtower shares only two things, and neither is read or written by Watchtower:
- `auth.json`: the login, read and refreshed by Pi only;
- `models.json`: the owner's custom providers, needed when the owner's model is one of them.

The default model (`settings.json` `defaultProvider`/`defaultModel`/`defaultThinkingLevel`) is used only when the tier field is empty. That is the meaning of "empty = Pi's default" in Settings. Everything else is turned off by flags on every Watchtower Pi process:

```
--no-extensions -e <wt ext>   # owner's and built-in extensions off; ours loads (C11)
--no-skills --no-prompt-templates --no-themes
--no-context-files            # no AGENTS.md / CLAUDE.md from home, cwd or parents
--no-approve                  # project .pi/ is never trusted, so never loaded
--no-mcp                      # owner's mcp.json servers off (C3/C11)
--system-prompt <ours>        # replaces SYSTEM.md; APPEND_SYSTEM.md per C11
--tools <allowlist>           # or --no-tools for batch
[--model <provider/id>]       # explicit when a tier is set
```

If C11 shows that something still leaks under these flags (`APPEND_SYSTEM.md`, `settings.json` `defaultTools` or `packages`, an `mcp.json` server), T5a turns that path off another way if Pi offers one. Otherwise it declares the matching cap `unsupported` with the reason, and the T0 report names it for the owner. No leak ships silently.

**Hostile-home tests.** A fake agent dir has:
- `settings.json` with `defaultTools: ["bash"]` and a package;
- `models.json`;
- `SYSTEM.md` and `APPEND_SYSTEM.md` with marker text;
- `extensions/evil.ts` that writes a marker file;
- `mcp.json` with a server that writes a marker file;
- an `AGENTS.md` marker in the cwd and home.

The tests:
- `TestPiBatchArgvIsolates` (fake `pi`): asserts the exact argv and env for batch, chat and child.
- `TestPiIsolationLive` (needs a real signed-in `pi`, else skips with a reason; run in T0 and T5a): runs a batch and a chat turn against the hostile dir and asserts that no marker file exists and no marker text reaches the prompt (the model echoes its system prompt in a test-only prompt).

**Shapes:**
- **Batch:** one short-lived process `pi --mode rpc --no-session <isolation flags> --no-tools [--model m]`. It sends `prompt` and collects text until `agent_settled`, takes usage from every `message_end`, then closes stdin. Pi exits on EOF; a second signal kills the process group.
- **Chat:** one warm process per chat: `pi --mode rpc --no-session <isolation flags> -e <wt-chat-ext> --tools <allowlist> [--model m]`. The chat extension registers the Watchtower MCP server for this chat and holds the read-folder and chat gates. History lives in the process (PI-P5). A respawned process gets `chat.ReplayFromDB` as the first prompt's context block, the same layout Codex's chat uses (`internal/harness/codex/instructions.go`).
  - If C3 shows that `--no-mcp` also drops `registerMcpServer`, chats drop `--no-mcp`, and the `--tools` allowlist (`mcp__wt__*` plus the read tools) keeps the owner's own MCP servers out. Pi filters MCP tools once any `--tools` entry starts with `mcp__`.
- **Mid-turn input:** `steer`. **Interrupt:** `abort`.
- **Agent children** (`agent()` and automations): the batch shape plus the per-run MCP of the run's tools, through the chat extension.
- **Models:** `get_available_models` on a warm process, or `pi --list-models` for the catalog (`ai models --json`), parsed as `provider/model` rows.
- **Failure classifier** (`ClassifyFailure`): an assistant message with `stopReason: "error"` and its `errorMessage` map to `providers.Failure`:
  - 429 → `RateLimited`;
  - plan-limit text → `QuotaExceeded`;
  - 401 or an expired login → `AuthRequired`;
  - 5xx or overloaded → `Overloaded`;
  - process exit → `TransportCrashed`;
  - anything else → `Transport`.

  The patterns come from C7. stderr is diagnostics only and stays on the error (FILES-01).

**Wiring and policy:**
- `transportWiring` gets a `pi` entry (chat backend, agent client; no `slackLive`) in the module's wiring (phase-0 Task 7).
- `AllowedAIProviders` knows `pi`, in Go and the Swift twin (`policy_cases.json`).
- The consent fixture `consent_text.json` gets a Pi case (BGAI-03).
- The ledger records every leaf once with tokens and cost (LLMUSAGE-01).
- Diagnostics names: `internal/diagnostics/text.go` and the bug-form dropdown get "Pi" (`TestDiagnostics_ProviderNamesPinned`).
- Slack Live: none (PI-P2). Assistant connectors: none.

**Tasks:** T5a (RPC client, batch, classifier, isolation), T5b (warm chat, gates, MCP, agent children), T5c (registry/caps/policy/consent/diagnostics rows, constructor and wiring, goldens).

## Settings and onboarding

The mockup is in [docs/design/mockups/harness-pi/](../../design/mockups/harness-pi/README.md). After phase-0 Task 10 the pickers list registry rows, so Pi appears in each of them without Pi-specific Swift.

**Onboarding → AI agent.** The section shows one tile per harness with both roles, from the registry. With six harnesses (Claude, Codex, OpenCode, agy, Copilot, Pi) the tiles sit in the **two-column grid** of the OpenCode spec's task U1, with the goal cards' columns and spacing. T6 depends on U1 and adds nothing to the layout. Preselection and Continue are unchanged:
- preselection: the configured agent, else the first ready one in registry order;
- Continue writes `workbench.default_agent`, then `ai.provider`.

**Pi's signed-out panel** adds the Subscription menu (PI-P6, X3):
- The list comes from `setup.login.choices`, the seven ids above with their labels.
- Nothing is preselected. The sign-in button stays disabled until a subscription is picked, with the hint "Pick the subscription you pay for".
- Picking one sets the terminal argv to `pi auth login <id>`. The command exits after sign-in, and the existing recheck closes the panel.
- Picking another subscription after a failed sign-in reruns with the new id.

**The none-installed caption** is built by one shared helper: `OnboardingAgentChoice.noneInstalledCaption(productNames:)`. It is in WatchtowerCore and owned by the **OpenCode spec's task U1**. It joins the registry's product names ("Watchtower needs Claude Code, Codex CLI, OpenCode, … or Pi on this Mac"). Pi only adds its product name through its row and does not touch the helper.

**Settings → AI.** Pi is one item of "Preferred provider". The light and strong fields offer `pi --list-models` (through `ai models --json`); empty means Pi's default. There is no Reserve section and no health block. The path field writes `agents.pi.path` (phase-0 Task 10 config keys).

**Settings → Workbench → Default Agent.** Pi is one item. The path field under the picker follows the rule shared with the sibling specs, the pure function `WorkbenchPathField.shows(defaultAgent:preferredProvider:isLocalServer:)` in WatchtowerCore, added by the OpenCode spec's U1:
- Claude: never shown.
- Codex: only under a local AI server.
- Any other agent, Pi included: shown when the default agent is not the preferred provider (otherwise Settings → AI already shows that path). It writes `agents.<default agent>.path`, which is `agents.pi.path` for Pi.

**Organization policy.** With Pi off, the tile reads "Turned off by your organization" and the menu items are disabled. Nothing new.

**Swift tests (T6):**

| Case | Test |
|---|---|
| No subscription picked → sign-in disabled, hint shown | `OnboardingAgentChoiceTests.testPiSignInNeedsSubscription` |
| Pick → argv `pi auth login <id>`; pick another → new argv; recheck after exit | `testPiSubscriptionPicksLoginArgv`, `testPiRecheckAfterLogin` |
| Policy off → Pi tile disabled with the policy line | `testPiPolicyOffTile` |
| Settings → AI preferred-provider picker lists Pi | `ProviderSettingsTests.testPickerListsRegistryRows` (Pi row in the fixture) |
| Light/strong suggestions from `ai models --json` Pi rows | `ProviderSettingsTests.testPiModelSuggestionsFromLiveList` |
| Default Agent picker has a Pi item | `SystemSettingsWorkbenchTests.testDefaultAgentListsPi` |
| Path field rule for Pi | `SystemSettingsWorkbenchPathTests.testPiShowsWhenNotPreferred`, `testPiHiddenWhenPreferred`, `testPiShowsUnderLocalServer` |
| Path field writes `agents.pi.path` | `SystemSettingsWorkbenchPathTests.testPiPathWritesAgentsKey` |
| Claude/Codex tiles and panels unchanged | the two-tile scenes of `docs/design/mockups/onboarding-agent/` re-rendered pixel-equal (owned by U1; T6 re-runs them) |
| Pi scenes render | `DesignShotsTests` new scenes `onboarding-pi-signed-out`, `onboarding-pi-not-installed`, `settings-ai-pi`, `settings-workbench-pi` |

**`AuthStatus`** runs `pi --list-models` (10 s timeout). It never reads `auth.json` (PLANUSAGE-01's rule applied to Pi):
- at least one model listed → `signed_in`;
- the "No models available" warning **and** `pi auth check --json` reports `not_ready` → `signed_out`;
- zero models with `auth check` reporting `ready`: an API key while offline, or a plan with no models today → `signed_in`, with the detail "Signed in, no models listed right now";
- binary missing → `not_installed`;
- version below `min_version` → `not_installed` with the detail "Update Pi";
- timeout, a non-zero exit of `auth check`, or an unexpected shape → `unknown`.

C6 pins the shapes. Tests: `TestPiAuthStatusShapes` (fake `pi`, one case per line above) and `TestPiAuthStatusNeverReadsAuthJSON` (the fake home's `auth.json` is mode 000; the probe still works).

## Failure modes (every new path)

| Path | Host closed (Watchtower quits) | Fails part-way | Restart | Test |
|---|---|---|---|---|
| `launch-args` prepare | Runs before Pi starts; nothing to adopt | Extension or skill write fails (disk full, read-only dir): exit 5, the temp file is removed, the error card shows the detail, Pi is **not** started | Next launch writes again | `TestLaunchArgs_PiExtensionWriteFails`, `TestLaunchArgs_PiSkillWriteFails` |
| `launch-args` version gate | — | Pi < 1.10.0 → exit 4, "Update Pi" card | After `pi update self` | `TestLaunchArgs_PiTooOld` |
| Pi updated mid-session | The running TUI keeps its loaded code | A newer Pi changes the transcript `version` → the feed shows "unsupported format" and analytics skips the file (no wrong counts) | Next launch reads the new version | `TestPiFeedUnsupportedVersion`, `TestPiAnalyticsSkipsUnsupported` |
| Pi downgraded below 1.10.0 between launches | — | Next `launch-args` refuses (exit 4); resume too | After an update | `TestLaunchArgs_PiTooOld` |
| `default_agent=pi` after uninstall or sign-out | — | Uninstalled: a new session gets exit 3 and the "Pi is not installed" card; nothing switches to Claude (D7). Signed out: Pi starts and shows its own `/login`; the Workbench tab shows the `AuthStatus` line | Install or sign in | `TestLaunchArgs_PiNotFound`, `testDefaultAgentPiMissingShowsNotInstalled` |
| Workbench TUI session | Hosted in the session host, keeps running and is adopted (PROJ-20) | Pi crashes without `session_shutdown` → the host sees the process exit and marks the row ended | `--session-id` resume appends to the same file | `TestPiSessionAdoptedAfterHostRestart`, `TestPiCrashMarksEnded` |
| Extension → hook bridge | `watchtower` missing → the extension is inert (run check) | A hook spawn hangs → killed at 5 s; that event is lost; Pi never waits | The next event corrects the state (ordered by `at`, below) | `TestPiHookTimeoutDoesNotBlockPi`, `TestPiExtensionInertWithoutRunID` |
| MCP registration | — | The MCP server fails to start: the session runs without Watchtower tools; the bridge sends `mcp_failed`; integrate status shows it | Next launch registers again | `TestPiMCPFailureReported` |
| Ask guard (`agent_before_settle`) | Host closed → the guard binary still runs (it is a CLI, not the app) | Guard error or 30 s timeout → no continuation (fail open, PROJ-13) | — | `TestPROJ13_PiGuardNeverTrapsATurn` |
| Feed reader | — | Truncated last line → waits; unknown version → one entry; file rewritten (v-migration) → re-read from 0, deduplicated | Reads from the start of the file | `TestPiFeedTruncatedLine`, `TestPiFeedUnsupportedVersion`, `TestPiFeedRewrittenInPlace` |
| Analytics importer | Cursor in DB, one write tx per file batch | Crash mid-file → the tx rolls back, the cursor is unchanged | Re-read from the cursor, deduplicated by entry id; shrink or header change → from 0 | `TestPiAnalyticsResumeIdempotent`, `TestPiAnalyticsCompactionRewrite` |
| RPC batch | Process group killed on context cancel; stdin EOF ends Pi | Pi exits mid-turn → `TransportCrashed`; a parse error → `Transport` | Caller's existing retry | `TestPiBatchCrashTyped`, `TestPiBatchReapsProcessGroup` |
| RPC warm chat | Closed with its process group on `Close` and on parent exit | Crash mid-turn → the turn fails typed, the process is dropped | Next turn spawns a new process with `ReplayFromDB` | `TestPiChatRestartReplaysHistory` |
| OAuth refresh race | — | Two Pi processes refresh at once (C9) and one gets 401 → `AuthRequired`, shown once. The client does not retry an `AuthRequired` turn by itself, so there is no refresh loop | The owner's next turn spawns a fresh process that reads the refreshed `auth.json` | `TestPiAuthRequiredNoRetryLoop` |
| Chat gate (`extension_ui_request`) | Host closed with a gate pending → the chat process group is killed with the chat engine; the turn ends `TransportCrashed`; the gate is never auto-approved | No answer within the gate timeout → deny (fails closed) | The next turn starts fresh; the denied tool is not re-run | `TestPiChatGateFailsClosed`, `TestPiChatGatePendingOnHostClose` |
| Read-folder gate | — | Path check error → block | — | `TestPiReadFolderGateBlocksOutside` |
| Onboarding sign-in | Terminal child killed with the window | Stop mid-login → Watchtower writes nothing; Pi owns `auth.json` | Sign in again | `testPiRecheckAfterLogin`, the existing stop tests |
| `AuthStatus` probe | — | Hangs → `unknown` after 10 s (fake clock) | Check again | `TestPiAuthStatusShapes` |

Every test that starts a fake `pi`, `node` or `watchtower` reaps its process group in `t.Cleanup` (CLAUDE.md). No test waits on wall-clock time: the timeouts run on the module's clock seam.

## Writers of the same data and who wins

| Data | Writers | Race and winner |
|---|---|---|
| `~/.pi/agent/auth.json` | Pi only (login, token refresh): the owner's Pi and Watchtower's Pi children | Pi's own file handling; C9 records it. Watchtower never reads or writes it. A loser gets 401 → `AuthRequired` (row above) |
| `~/.pi/agent/sessions/**` | Pi only | Watchtower reads only (FEED-01, AGENTLOG-05) |
| `<workspace>/harness/pi/ext/watchtower-pi-v<F>.ts`, `…/skills/…` | `launch-args` of each running app version; integrate repair | Temp file + rename, written only when the bytes differ. Two writers of the same format write the same bytes, so the last rename wins with no difference. A different format is a different file, so an older app never overwrites a newer one. Only repair deletes, and only lower formats |
| `terminal_sessions` state columns | the Pi hook handler (Go), the session host | Each hook write carries the event's `at` (ms), stored in `agent_state_at`. An event older than the stored stamp is held back, the rule Claude's and Codex's hooks follow today (`cmd/workbench_session_state.go`). The run check (`wt_session` = row id) drops events from another session. The host's "process exited → ended" wins over any later hook event for the same run |
| `config.yaml` `workbench.default_agent` | onboarding Continue, Settings → Workbench, `watchtower config set` (CLI) | Last write wins under the config writer lock (today's rule). MDM policy is not a writer: `AllowedAIProviders` is applied at read time, so a forbidden `pi` resolves to a disabled pick with the policy line, never a silent switch to another agent |
| `config.yaml` `ai.provider`, `agents.pi.path` | onboarding Continue, Settings → AI, Settings → Workbench path field, CLI | Same: last write wins under the lock; policy applied at read time |
| `agent_log_files`, agentlog rows | the importer only | One importer per process lock (existing) |
| `llm_usage` ledger | the Pi client leaf | Once per leaf (LLMUSAGE-01) |

There is no chat-files row: PI-P5 keeps no Pi files for chats.

## Guard tests touched

Found by grepping `docs/inventory/` and `func Test[A-Z]+[0-9][0-9]_` over the files this spec touches, plus the phase-0 plan's guard list.

| Guard | Breaks? | Fix |
|---|---|---|
| `TestHARNESS01_*`, `TestHARNESS02_*` (`internal/harness/registry_test.go`) | no | The Pi module's caps match its facets (`Quota` false, no `PlanUsage`); the module's own test asserts registration |
| HARNESS-03: the `internal/harness/all` import (phase-0 Task 11) | yes, the moment `all` imports `pi` without the module complete | T2 adds the import together with the session pieces (below) |
| `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters` / `BaselineOnlyShrinks` | no | Pi names appear only in `internal/harness/pi`; no baseline entry added |
| `TestLLMTRANSPORT01_SessionHarnessComplete` | yes, the moment `pi` is registered without its session row | T2 registers the module, the session caps row and the transporttest session row in **one commit** |
| `TestLLMTRANSPORT01_LLMHarnessComplete`, `CapsTableMatchesRegistry`, `ConstructorsCoverRegistry`, `WiringCoversRegistry` | yes, the moment the `LLM` facet or the providers row exists without the rest | T5c adds the providers row, caps row, constructor and wiring in **one commit**. T5a/T5b build the client behind an unregistered internal type, so they trip nothing. No guard relaxed |
| `TestLLMUSAGE01_*` (`internal/providers/ledger_label_test.go`, `llmusage/leaves_test.go`) and ledger coverage | yes if the Pi leaf does not record | T5a records through the shared ledger leaf; new `TestLLMUSAGE01_PiLeafRecordsOnce`. T5c adds `pi` to the ledger's leaf coverage table |
| `TestFILES01_*` | no | New `TestFILES01_PiStderrStaysOnTheError` (mirror of Codex's) |
| `TestBGAI02_HarnessModulesAreBanned` (`internal/hub/bgai_boundary_test.go`) | no | The prefix `internal/harness/` already covers `pi`; the hub does not import it |
| `TestBGAI03_SharedFixture` | yes, the new provider needs a case | T5c adds the Pi case to `consent_text.json` and the Swift twin; no case removed |
| POLICY-02 (`policy_cases.json`) | yes, known providers grow | T5c adds the `pi` cases to the Go and Swift fixtures |
| `TestDiagnostics_ProviderNamesPinned` | yes | T5c adds "Pi" to `internal/diagnostics/text.go` and `.github/ISSUE_TEMPLATE/bug_report.yml` |
| `TestAIModels_JSONCarriesCapabilities` (golden) | yes, a new row | T5c runs it with `-update`; the diff is the Pi row only |
| `agents --json` golden `cmd/testdata/agents_v1.json` and the generated `agent_capabilities.json` | yes, a new row and the X3/X4/X5 fields | T1 (setup fields), T2 (session row, `launch.cli_fills`), T4 (`analytics` flip): each regenerates both (`-update`, `make gen-agents`) in the same commit; `make gen-interface-check` stays green. Claude and Codex rows byte-identical (asserted by the golden diff) |
| `TestCoachPromptUnchanged`, `TestCoachToolSurfaceUnchanged` | no | Pi's Coach fragments are used only for Pi sessions; the Claude/Codex assembly is byte-identical. T2 re-runs both |
| `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` | no | Pi installs nothing (PI-P4) |
| FEED-01..03, AGENTLOG-01..06 | no for the existing tests; AGENTLOG-04 needs an amendment (§B) | New Pi tests under each id: `TestFEED01_PiReaderReadOnly`, `TestAGENTLOG01_PiNoText`, `TestAGENTLOG02_PiCountsOnce`, `TestAGENTLOG04_PiOnlyWorkbench` |
| PROJ-11/12/13/16/21 | no | Pi rows by caps; new `TestPROJ13_PiGuardNeverTrapsATurn`, `TestPROJ21_PiPermissionNotSupported` |
| `inventory/guard_test.go` (every referenced test exists) | no | New references are added with their tests in the same commits |
| Swift `AgentKindRegistryTests`, `ProviderCatalogRegistryTests`, `AIProviderTests` | no after phase-0 Task 10 (decode-the-registry form) | The generated fixture gains the `pi` row |
| Swift `OnboardingAgentChoiceTests` | yes as rows grow (a missing status defaults to `.checking`) | Fixed once by the OpenCode spec's U1 (statuses from the registry list, helper status arguments default "not installed"); T6 adds a `pi` status argument and the new cases |
| `testOnboardingAgentShotsRender` | no (blank check), but Pi would show "Checking…" | T6 adds `pi` statuses to `OnboardingAgentShotFixtures` and the new scenes |
| Kit `AgentSessionCapabilitiesTests`, `phone_caps.json` | no | Pi row added in T2 (`analytics:false`), flipped in T4 |

## adding-a-harness.md coverage

| Checklist item | Where |
|---|---|
| Session 1: agentkind registry row | T2 (with the session pieces) |
| Session 2: module package + import in `harness/all` | T1 creates the package (not imported); T2 adds the import |
| Session 3: capability row in `agent_capabilities.json` (generated) + Kit copy + `phone_caps.json` | T2 |
| Session 4: signals (hooks via the extension) | T2 |
| Session 5: start (launch, not-found reason and message, wire value `pi`) | T2 |
| Session 6: `terminal_sessions.kind` CHECK | none after phase-0 Task 8 (CHECK dropped, writers validate against the registry) |
| Session 7: provider of the same id | T5c |
| Session 8: transporttest session row + `-update` | T2 |
| Session 9: Swift `AgentKind` case, adapter, Kit known values, `AgentSetup`, `testEveryKindHasSetup` | none in Swift after phase-0 Task 10 (data); `setup` row in T1; onboarding menu T6 |
| LLM 1: providers registry + `Subscription` | T5c |
| LLM 2: caps row | T5c |
| LLM 3: constructors + wiring | T5c (the client itself in T5a, T5b) |
| LLM 4: failure classifier, `chat.CodeForFailure` | T5a |
| LLM 5: policy `AllowedAIProviders` + Swift twin | T5c |
| LLM 6: transporttest rows + golden | T5c |
| LLM 7: `ai models --json`, `AIProvider`, `fallbackDisplayName`, registry tests | T5c (Go JSON, `TestAIModels_JSONCarriesCapabilities -update`); Swift by data, checked in T6 |

## Parity checklist (core spec D7)

Workbench rows:

| Row | Pi | Decision |
|---|---|---|
| install/update/not-found | same; plus a too-old state | PI-P7 |
| sign-in status | same states; the probe is `--list-models` + `auth check` | — |
| launch with brief | same (`@brief`), via `launch-args` | — |
| app-chosen id + resume | same | — |
| live status working/idle/error | same | — |
| permission wait | **none** | PI-P3 |
| watchtower-workbench MCP per session | same, through the extension | — |
| ask guard | same, `agent_before_settle` | — |
| typing into the terminal | same; prompt detection from `ui_prompt_*` | — |
| workchat feed + phone chat | same | — |
| subagent markers | **none**, Pi has no subagents | gap declared in caps |
| session model + plan limits | model yes; **plan limits none** | PI-P1 |

LLM rows:

| Row | Pi | Decision |
|---|---|---|
| model list + effort | live list; `--thinking` levels | — |
| streaming + tool events + MCP | same | — |
| images | same | — |
| PDFs | **none** | gap declared in caps |
| chat gate | same after C2 | — |
| sandboxed read-folder | tools + gate, no OS sandbox | `read_folder: tools`, as Ollama's runtime B |
| isolated batch | same, per the isolation contract | — |
| warm/interrupt/mid-turn | same | — |
| usage ledger | token totals + cost | `usage: "totals"` |
| typed failures for fallback | typed; no fallback | PI-P1 |
| plan limits | **none** | PI-P1 |
| consent + policy | same | — |
| Slack Live | **none** | PI-P2 |

## Promises → tasks → tests

Phase 0 must land first. Each task below names its phase-0 dependencies by plan task number:
- Task 5: conformance; `TestTransportSuite` and the session scenarios.
- Task 6: generic hooks.
- Task 7: lists, routing, policy, wiring.
- Task 8: migrations; the CHECKs dropped, agentlogdb `00004`.
- Task 9: `agents --json`, `launch-args --agent`, the generated caps.
- Task 10: Swift data-driven.
- Task 11: the strict guard and the HARNESS-03 `all` import.

Tasks 1–4 are on `feature/harness-modules` today. The "session scenarios" and "LLM scenarios" below are the conformance suite's full sets as they stand when the task runs. No count is pinned here.

| Task | Promise | Depends on | Tests |
|---|---|---|---|
| T0 | Live captures C1–C11, scrubbed goldens, the hostile-home fixture | none (a signed-in Pi) | `TestPiCaptureGoldensScrubbed`, `TestPiIsolationLive` (first run), the leak check |
| T1 | Module package (not yet imported by `all`): `ID`, `Info`, `Setup` (binary, install, `login.argv` + `choices` X3, `min_version` X4, `AuthStatus`); X3/X4 core fields with their conformance cells | T0, phase-0 Tasks 5, 9 | `TestPiAuthStatusShapes`, `TestPiAuthStatusNeverReadsAuthJSON`, `TestPiVersionGate`, conformance setup cells, `agents --json` golden + `agent_capabilities.json` (Claude/Codex rows unchanged) |
| T2 | Session facet: `launch-args` for Pi (X5), extension + skill writes, hook bridge, MCP per session, ask guard, session caps row, transporttest session row, Kit `phone_caps.json` row; **registers the module and adds the `harness/all` import in the same commit**; `setup-node` in CI | T1, C8, phase-0 Tasks 6, 8, 10, 11 | all session scenarios, `TestLaunchArgs_PiExtensionWriteFails`, `TestLaunchArgs_PiSkillWriteFails`, `TestLaunchArgs_PiTooOld`, `TestLaunchArgs_PiNotFound`, `TestPiExtensionInertWithoutRunID`, `TestPiExtensionForwardsEvents`, `TestPiHookTimeoutDoesNotBlockPi`, `TestPiMCPFailureReported`, `TestPROJ13_PiGuardNeverTrapsATurn`, `TestPROJ21_PiPermissionNotSupported`, `TestPiSessionAdoptedAfterHostRestart`, `TestPiCrashMarksEnded`, `TestWatchmanPiSessionNoPermissionDecisions`, `TestLLMTRANSPORT01_SessionHarnessComplete`, HARNESS-03, `TestCoachPromptUnchanged`, `TestCoachToolSurfaceUnchanged`, goldens |
| T3 | Feed reader with X1, X2 | T0, T2 | feed scenarios, `TestPiFeedTruncatedLine`, `TestPiFeedUnsupportedVersion`, `TestPiFeedRewrittenInPlace`, `TestFEED01_PiReaderReadOnly`, the X1/X2 conformance cells |
| T4 | Analytics importer with X6 and the `agent_log_files` cursor; AGENTLOG-04 amendment in `docs/inventory/agent-analytics.md`; `analytics` cap + Kit row flip | T3, phase-0 Task 8 | `TestAGENTLOG01_PiNoText`, `TestAGENTLOG02_PiCountsOnce`, `TestAGENTLOG04_PiOnlyWorkbench`, `TestPiAnalyticsResumeIdempotent`, `TestPiAnalyticsCompactionRewrite`, `TestPiAnalyticsSkipsUnsupported`, goldens |
| T5a | RPC client, batch, classifier, isolation contract, ledger leaf (not registered) | T0, T1 | LLM batch/stream scenarios through the suite's direct-construct hook, typed-failure cells, `TestPiBatchArgvIsolates`, `TestPiIsolationLive`, `TestPiBatchCrashTyped`, `TestPiBatchReapsProcessGroup`, `TestPiAuthRequiredNoRetryLoop`, `TestFILES01_PiStderrStaysOnTheError`, `TestLLMUSAGE01_PiLeafRecordsOnce` |
| T5b | Warm chat (`--no-session` + `ReplayFromDB`), steer/abort, chat gate, read-folder gate, MCP per chat, agent children | T5a | chat scenarios, `TestPiChatRestartReplaysHistory`, `TestPiChatGateFailsClosed`, `TestPiChatGatePendingOnHostClose`, `TestPiReadFolderGateBlocksOutside` |
| T5c | **One commit:** providers row, caps row (`usage:"totals"`), constructor, wiring, policy, consent, diagnostics, ledger coverage; `ai models --json` | T5a, T5b, phase-0 Task 7 | `TestLLMTRANSPORT01_LLMHarnessComplete`, `CapsTableMatchesRegistry`, `ConstructorsCoverRegistry`, `WiringCoversRegistry`, `TestBGAI03_SharedFixture`, POLICY-02 cases, `TestDiagnostics_ProviderNamesPinned`, `TestAIModels_JSONCarriesCapabilities -update`, all LLM scenarios through the registry |
| T6 | Swift: onboarding Subscription menu (X3), Pi statuses and scenes, the Settings checks; design shots into the mockup folder | T1, T5c, the OpenCode spec's U1 | the Swift test table above, `DesignShotsTests` scenes, `make lint-swift` |
| T7 | Docs: feature note `docs/features/harness-pi.md`, the README summary, the CLAUDE.md line, the user guide page for picking Pi | T2–T6 | `go test ./docs/guide` |

Lanes:
- T3 and T4 can run next to T5a–T5c.
- T5a can start right after T1, because the client is unregistered until T5c.
- T6 starts once U1 and T5c are on the umbrella.

Inner loop per task:
- Go: `go test ./internal/harness/pi/...`, the touched host packages and `make lint-diff`.
- Every Go task also runs the guard suites the phase-0 plan names: `./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./internal/harness/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry|AgentsJSON|LaunchArgs'`.
- Swift (T6): `make test-swift FILTER=…` and `make lint-swift`.

The full gate runs once before the track merges into the umbrella.

## Left to the builder

- The exact TypeScript of the two extensions (workbench bridge, chat gates), within the env and flag contract above.
- Whether the RPC client is a file in `internal/harness/pi` or a sub-package.
- The label wording of the seven subscriptions, if C6's `pi auth login --help` names them differently (the ids are fixed by the capture).
