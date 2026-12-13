# Pi as a Watchtower harness

**Target:** #2998 (group #2850). **Builds on:** [2026-12-13-harness-modules-design](2026-12-13-harness-modules-design.md) (the core spec: interface, facets, registry, phase 0, parity contract). This spec never overrides that one; where it needs a phase-0 piece it names the workstream (W1–W12). **Facts:** [research 2026-12-13-new-harnesses](../research/2026-12-13-new-harnesses.md), Pi section, and the docs of the installed Pi 1.10.0 package. **Checklist:** [docs/features/adding-a-harness.md](../../features/adding-a-harness.md). **Design:** [docs/design/mockups/harness-pi/](../../design/mockups/harness-pi/README.md).

Pi (`pi`, npm package `@earendil-works/pi-coding-agent`) is a terminal coding agent that runs on many model providers. The owner signs in to one or more of them (`pi auth login <provider>`, or `/login` in the TUI). Watchtower drives it through Pi's own protocols, with no ACP: the TUI in the workbench terminal, `pi --mode rpc` (JSONL over stdin/stdout) for LLM calls, and a TypeScript extension that Watchtower passes with `-e`.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The new harnesses are OpenCode, agy, Copilot CLI and Pi. Qwen Code is out and Pi took its place. | ask #2487 |
| D2 | Pi stays on its native protocol (`pi --mode rpc`), not ACP. Workbench sessions stay native too: the live TUI in the terminal plus a Go transcript reader. | ask #2489; core spec D5, D9 |
| D3 | Claude and Codex UX must not get worse. | ask #2489; core spec D7 |
| D4 | All Pi code lives only in its module, `internal/harness/pi`. | conversation (decisions #125, #126); core spec D3, D4 |
| D5 | A harness works across all of Watchtower, not only in the workbench. | owner comment #1455 on #2850; core spec D1 |
| D6 | This spec treats the session agent, analytics, plan limits and the LLM transport as four separate decisions. It follows adding-a-harness.md and adds choosing the harness in Settings and in onboarding. | owner, 2026-12-13, brief of #2998 (conversation) |
| D7 | An unknown id never falls back. A new harness becomes a fallback peer only through the owner's config edit. Read-compat stays. | core spec P1–P3 (owner-confirmed in its review) |

**Proposed in this spec, confirmed by the owner in its review** (marked "(PI-P#)" where they appear):

| # | Proposal |
|---|---|
| PI-P1 | **Plan limits are out of scope.** Pi has no quota read-out (it reports usage and cost per message only), so `Caps.Quota=false` and the module has no `PlanUsage` facet. Settings shows no plan-limits block for Pi, the menu bar shows no Pi row, and Pi is never a fallback peer (core P2 already requires `Caps.Quota` for that). A quota error from Pi's provider is typed `QuotaExceeded` and shown; nothing switches. |
| PI-P2 | **Slack Live is out of scope for Pi.** Pi has no Slack connector, so the module has no `SlackLive` facet. On Pi, Slack runs Full or Off, never Live, the same as on Ollama today. |
| PI-P3 | **Workbench Pi sessions run without permission prompts,** as Pi itself does: Pi core has no approval system. `permission_wait=false`, the phone offers no permission answers for a Pi session (PROJ-21 refuses `not_supported`), and the session status never shows "waiting for permission" for Pi. Watchtower does not add its own approval layer to Pi's tools. |
| PI-P4 | **Watchtower installs nothing into `~/.pi`.** The workbench extension, the MCP server registration and the skill are passed per launch (`-e`, `pi.registerMcpServer`, `--skill`), so the owner's own `pi` runs stay untouched. `WorkbenchSetup.HookConfigPaths` is empty for Pi. |
| PI-P5 | **LLM chats keep their Pi session files in Watchtower's own folder** (`--session-dir <workspace>/harness/pi/chats`), not in `~/.pi/agent/sessions`. The owner's Pi history and agent analytics (AGENTLOG-04) see only workbench sessions. |
| PI-P6 | **The onboarding sign-in panel gets one new control for Pi,** a "Subscription" menu. `pi auth login` needs a provider, and the app cannot derive which plan the owner pays for. The list holds only Pi's sign-in subscriptions. API-key plans are set up in Pi itself. |
| PI-P7 | **Pin the minimum Pi version to 1.10.0** (the captured one) and guard the transcript format by its `version` field (3). An older Pi shows "Update Pi" in setup. A newer Pi runs, and a transcript of an unknown version becomes one "unsupported format" feed entry. |

## Pi's facets at a glance

| Facet (core spec) | What Pi gives | Module does | Decision |
|---|---|---|---|
| `SessionAgent` | TUI; `--session-id` (use or create); `@file` first message; extension events (`session_start`, `agent_start`, `agent_settled`, `agent_before_settle`, `ui_prompt_start/end`, `session_shutdown`); `pi.exec`, `pi.registerMcpServer`; `--skill` | Launch recipe, `-e` Watchtower extension that forwards events to `watchtower workbench hook --agent pi <event>`, MCP per session, ask guard on `agent_before_settle` | §A |
| `Feed` | JSONL v3 session file per session under `~/.pi/agent/sessions/--<cwd>--/<ts>_<id>.jsonl` | Go reader: messages → feed entries, version guard | §A |
| `WorkbenchSetup` | Nothing global is needed | `HookConfigPaths` empty; integrate status `agents[]` part checks binary, version, extension file (PI-P4) | §A |
| `Coach` | `AGENTS.md`/`CLAUDE.md` context files, `~/.pi/agent/APPEND_SYSTEM.md`, skills in `.agents/skills` | `InstructionFiles` lists them | §A |
| `Analytics` | Per-assistant-message `usage` (input, output, cacheRead, cacheWrite, cost.total), model, tool results with `isError`, timestamps | agentlog importer over workbench session files | §B |
| `PlanUsage` | None | absent (PI-P1) | §C |
| `LLM` | `pi --mode rpc`: `prompt` (with images), `steer`, `follow_up`, `abort`, `get_available_models`, `set_model`, events `message_update`/`message_end`(usage)/`tool_execution_*`/`agent_settled`, `extension_ui_request` | Native RPC client in the module: batch, warm chat, tools via MCP, chat gate | §D |
| `SlackLive` | None | absent (PI-P2) | §D |

## Step 0 — live capture (first task, before any code)

The research left these unverified. Each one decides a cap or a parser, so the first task captures them on a signed-in Pi and commits the redacted goldens under `internal/harness/pi/testdata/capture/`. Sign-in: run `pi`, type `/login`, pick a subscription (or run `pi auth login <provider>`). The captures need a real plan; the ChatGPT plan (`openai-codex`) is the cheapest the owner already has. Every golden is scrubbed of tokens, account ids, emails and local paths (public repo).

| # | Capture | Decides |
|---|---|---|
| C1 | RPC transcript of one `prompt` turn with text streaming and one MCP tool call (direct exposure) | stream mapping, tool events, `message_end` usage shape |
| C2 | `extension_ui_request`/`response` round trip from a `tool_call` gate (`ctx.ui.confirm`) over RPC | chat gate (§D) |
| C3 | `--no-mcp` together with `pi.registerMcpServer` from an `-e` extension; `--tools 'read,grep,find,ls,mcp__wt__*'` hides the owner's own `mcp.json` servers | isolation of chats and batch (§D) |
| C4 | Session file of a workbench run: header, user/assistant/toolResult entries, compaction, `--session-id` resume appending to the same file | feed and analytics parsers (§A, §B) |
| C5 | `agent_before_settle` requesting a continuation (ask guard); `agent_settled.aborted` after Esc | ask guard, interrupt signal |
| C6 | `pi --list-models` output signed in and signed out; `pi auth check --model <m> --json`; `pi --version` | `AuthStatus`, model list |
| C7 | Provider errors as they reach the stream: 429, plan limit reached, 401/expired login, 5xx overload | failure classifier |
| C8 | TUI composer keys: newline, submit, whether a line typed while working steers or queues | `ComposerNewline`, phone input |
| C9 | Two Pi processes refreshing the same OAuth login at once | writers of `auth.json` |
| C10 | `curl -fsSL https://pi.dev/install.sh | sh` install location and `pi update self` | `AgentSetup.nativeRoots`, update recipe |

If a capture shows a cap cannot be met, the module declares it `unsupported` in its caps, with a reason. The conformance suite accepts only declared gaps (core spec). The task's report lists every such change against this spec for the owner.

## A. Session agent (workbench)

**Launch.** The `launch` recipe (core spec, "Data to Swift"):

```
pi --session-id {session_id} -e {wt_pi_extension} --skill {workbench_skill} [--model {model}] @{brief_file}
```

- `{session_id}` is a UUID Watchtower picks (`app_session_id=true`). Resume is the same command without `@{brief_file}`, because `--session-id` reopens the cwd's existing session.
- `{wt_pi_extension}` is `<workspace>/harness/pi/watchtower-pi.ts`. Integrate writes it with an atomic rename and a version stamp in its header. The launch re-writes it when the stamp differs.
- The extension is the hook bridge. On `session_start`, `agent_start`, `agent_settled`, `ui_prompt_start`, `ui_prompt_end` and `session_shutdown` it calls `pi.exec("watchtower", ["workbench","hook","--agent","pi",<event>], {timeout: 1000})` and passes the event JSON through the env the existing hooks read. That is generic hook W5.
- On `session_start` it registers the watchtower-workbench MCP server with `pi.registerMcpServer("watchtower-workbench", …)` (direct exposure). The command and args come from env set at launch.
- On `agent_before_settle` it runs the ask guard, the same check as Claude's Stop hook. When the guard says "open ask not filed" it requests one continuation with the guard's message. It never requests a second one in the same settle, so PROJ-13 holds: it never traps a turn (C5).
- `Normalize` maps the bridge's events to `harness.Event`: `agent_start` → working, `agent_settled` → idle (`aborted` → interrupted), `session_shutdown` → ended.
- `ui_prompt_*` events are recorded as a prompt-detection hint for `send_to_session` (PROJ-12: never type into an open prompt). They are not a permission wait (PI-P3).
- Not found: `NotFoundReason` = generic `agent_not_found{kind:"pi"}` (W8), message "Pi is not installed. Install it from Settings → AI or onboarding."

**Caps (session row).** The capture may change these, see Step 0.

| Cap | Value | Why |
|---|---|---|
| `state_events` | true | extension events |
| `failure_signal` | `hook` | the bridge sends `agent_settled` with the error stop reason |
| `interrupt_signal` | true | `agent_settled.aborted` |
| `idle_signal` | true | `agent_settled` |
| `permission_wait` | false | PI-P3 |
| `midturn_input` | false until C8 | Pi queues or steers; it is held as with Codex if unclear |
| `phone_input` | true | lines held until idle (PROJ-16) |
| `elicitation` | false | — |
| `registry_probe` | false | — |
| `compressed_transcript` | false | — |
| `subagent_feed` | false | Pi core has no subagents |
| `analytics` | true once §B lands (false before) | — |
| `launch_hooks` | true | the extension is passed at launch |
| `background_tasks` | false | — |
| `app_session_id` | true | `--session-id` |
| `analytics_context` | false | the transcript holds no context-part breakdown |
| `claude_session_files` | false | — |

**Feed.** `TranscriptDir` = `~/.pi/agent/sessions/`. `LocateTranscript` finds `--<cwd encoded>--/*_<session-id>.jsonl`. The encoding rule is confirmed by C4. The reader is read-only (FEED-01) and keeps only dialog (FEED-02):
- `message` with role `user` → owner entry; `assistant` text → agent entry; `toolResult` → event entry with name and error flag, no output text.
- `model_change`, `thinking_level_change` and `compaction` → event entries.
- Unknown entry types are skipped. A truncated last line waits for the next read.
- A header `version` ≠ 3 → one "unsupported format" entry (PI-P7).
- The phone chat uses the same feed (FEED-05).

**WorkbenchSetup.** Nothing global is installed (PI-P4). Integrate status `agents[]` for `pi` reports `found`, `version` (≥1.10.0), `extension` (file present and stamp current) and `mcp: "per_session"`. `repair_argv` re-writes the extension. `HookConfigPaths` is empty, so Watchman's guard install (WATCHMAN-05) has nothing to install for Pi.

**Coach.** `InstructionFiles`: the repo's `AGENTS.md` (Pi also reads `CLAUDE.md`), the user-level `~/.pi/agent/APPEND_SYSTEM.md`, and skills in `.agents/skills/`. Coach destinations use the neutral `(destination, harness)` pairs from W7 (`agents_md_user`, `agents_md_repo`, `skill_repo` with harness `pi`). The coach prompt for Claude and Codex is unchanged (`TestCoachPromptUnchanged`).

**Swift.** No Swift code names Pi. `DataSessionAgent` (W9) reads the `pi` row: launch recipe, input profile, `transcript_lookup: "pi_jsonl"`, `settings_dirs: [".pi"]`, copy. `AgentSetup` for onboarding comes from the row's `setup`:
- product name: "Pi"
- install: `curl -fsSL https://pi.dev/install.sh | sh`
- sign-in: `auth login <provider>` (PI-P6)
- login help probe: `auth --help`
- path key: `agents.pi.path`
- native roots: from C10
- update: `pi update self`

**Tasks:** T0 (capture), T1 (module skeleton + Setup), T2 (session facet + extension), T3 (feed reader), T6 (Swift: onboarding subscription menu + shots). See the task table.

## B. Agent analytics

The agentlog importer reads the same workbench session files as the feed, and only files whose session id is a Watchtower workbench session (AGENTLOG-04). Chat sessions live elsewhere (PI-P5).

What it counts:
- one API call per assistant `message` entry, deduplicated by entry `id` (AGENTLOG-02)
- tokens (`input`, `output`, `cacheRead`, `cacheWrite`) and cost `usage.cost.total` (USD as Pi reports it)
- model `provider/model`
- tool calls from `toolResult` entries (`toolName`, `isError`)
- time from entry timestamps (AGENTLOG-06)

It reads no text (AGENTLOG-01) and never writes to the files (AGENTLOG-05). Metrics outlive the file (AGENTLOG-03). The importer cursor is (file, byte offset, last entry id), so a restart re-reads from the offset and the id dedupe makes it idempotent. `analytics_context=false`: the context panel shows the existing "not measured" caption. After the importer lands, the session row's `analytics` and the Kit's `phone_caps.json` row flip to true in the same task.

**Task:** T4.

## C. Plan limits

Out of scope (PI-P1). Pi gives no quota read-out. Its sign-in plans (ChatGPT, Copilot, Google AI Ultra, …) each have their own limits, which Pi does not expose. The module declares `Caps.Quota=false` and registers no `PlanUsage` facet.
- `usage plans --json` lists no Pi bucket.
- Settings hides the health block (`capabilities(for:).quota` is false).
- The menu bar has no Pi row.
- The fallback router never picks Pi (core P2 needs `Caps.Quota`).
- A provider's "limit reached" error is typed `QuotaExceeded` by the classifier (§D), shown on the chat or job like any typed failure, with no switch.

No task. A later spec may add plan limits per provider if Pi exposes them.

## D. LLM transport

**Registry row** (`internal/providers` via the module):
- `ID: "pi"`, `DisplayName: "Pi"`, `Kind: "cli"`
- `LiveModels: true`, with no default light or strong model: empty means Pi's own default, as Ollama's empty means "pick from the live list"
- `ReportName`/`ReportOption: "Pi"`
- `Subscription{AgentName: "Pi", Plan: "the plan you signed in to in Pi", Usage: "the plan or API key you set up in Pi and count toward its limits, the same as when you use Pi yourself", Limit: "Pi's"}`

**Caps row** (`internal/providers/caps`):

| Cap | Value | How |
|---|---|---|
| `tools` | watchtower + quick_connections | MCP per call through the extension's `registerMcpServer` (C3) |
| `tool_events` | true | `tool_execution_start/end` |
| `text_stream` | true | `message_update` deltas |
| `usage` / `cost_reported` | true / true | `message_end.usage` incl. `cost.total` |
| `images` | true | `prompt` with images |
| `pdfs` | false | not supported by Pi's prompt |
| `web_search` | false | — |
| `read_folder` | `tools` | `--tools read,grep,find,ls`, and the extension's `tool_call` gate blocks paths outside the folder (fails closed) |
| `turn_cap` | per request | the client stops after N `turn_end` |
| `interrupt` | true | `abort` |
| `warm_session` | true | one RPC process per chat |
| `claude_ai_tools`, `reserve_peer`, `quota` | false | PI-P1, PI-P2 |
| `connect` | `none` | — |
| `chat_gate` | true after C2 | `tool_call` → `ctx.ui.confirm` → `extension_ui_request` → the chat gate answers |

**Client** (`internal/harness/pi/rpc`): one Go type speaking strict LF-delimited JSONL. It never splits on U+2028/2029. It correlates `id`s and treats a response without an `id` as a parse error of the last command.
- **Batch:** one short-lived process `pi --mode rpc --no-session --no-extensions --no-skills --no-context-files --no-approve --no-tools --no-mcp [--model m]`. It sends `prompt` and collects text until `agent_settled`, takes usage from every `message_end`, then closes stdin. Pi exits on EOF; a second signal kills it.
- **Chat:** one warm process per chat: `pi --mode rpc --session-dir <workspace>/harness/pi/chats --session-id <chat id> --no-extensions -e <wt-chat-extension> --no-skills --no-context-files --no-approve --tools <allowlist> [--model m]`. The chat extension registers the Watchtower MCP server for this chat and holds the read-folder and chat gates. `--no-mcp` stays off only if C3 shows it would also drop `registerMcpServer`; then the `--tools` allowlist (`mcp__wt__*`) keeps the owner's own MCP servers out.
- **Mid-turn input:** `steer`. **Interrupt:** `abort`. **Restart:** a new process with the same `--session-id` resumes the chat's history.
- **Agent children** (`agent()` and automations): the batch shape plus the per-run MCP of the run's tools, through the chat extension.
- **Models:** `get_available_models` on a warm process, or `pi --list-models` for the catalog (`ai models --json`), parsed as `provider/model` rows.
- **Failure classifier** (`ClassifyFailure`): an assistant message with `stopReason: "error"` and its `errorMessage` maps to `providers.Failure`: 429 → `RateLimited`, plan limit text → `QuotaExceeded`, 401/expired → `AuthRequired`, 5xx/overloaded → `Overloaded`, process exit → `TransportCrashed`, anything else → `Transport`. The patterns come from C7. stderr is diagnostics only and stays on the error (FILES-01).

**Wiring and policy:**
- `transportWiring` gets a `pi` entry (chat backend, agent client; no `slackLive`) in the module's wiring after W6.
- `AllowedAIProviders` knows `pi`, in Go and the Swift twin (`policy_cases.json`).
- The consent fixture `consent_text.json` gets a Pi case (BGAI-03).
- The ledger records every leaf once with tokens and cost (LLMUSAGE-01).
- Diagnostics names: `internal/diagnostics/text.go` and the bug-form dropdown get "Pi" (`TestDiagnostics_ProviderNamesPinned`).
- Slack Live: none (PI-P2).
- Assistant connectors: none.

**Tasks:** T5a (RPC client + batch + classifier), T5b (warm chat + gates + MCP + agent children), T5c (registry/caps/policy/consent/diagnostics rows + goldens).

## Settings and onboarding

The mockup is in [docs/design/mockups/harness-pi/](../../design/mockups/harness-pi/README.md). After W9 the pickers list registry rows, so Pi appears in each of them without Pi-specific Swift:

- **Onboarding → AI agent:** a third tile. The status line, the default-pick order and Continue are unchanged: Continue writes `workbench.default_agent`, then `ai.provider`.
  - The signed-out panel adds the Subscription menu (PI-P6). The list is data in the module's setup row (`setup.login.choices: [{id:"openai-codex", label:"ChatGPT plan"}, …]`). Picking one sets the sign-in argv to `pi auth login <id>`. The command exits after sign-in, so the existing recheck closes the panel.
  - The none-installed caption becomes the registry's product names ("Watchtower needs Claude Code, Codex CLI or Pi on this Mac…"). This is a copy change, asserted in `OnboardingAgentChoiceTests`.
- **Settings → AI:** Pi is one item of "Preferred provider". The light and strong fields offer `pi --list-models`; empty means Pi's default. There is no Reserve section and no health block, and the path field writes `agents.pi.path` (W9 config keys).
- **Settings → Workbench → Default Agent:** Pi is one item.
- **Organization policy:** Pi off → tile "Turned off by your organization", menu item disabled. Nothing new.

**`AuthStatus`** runs `pi --list-models` (10 s timeout):
- at least one model → `signed_in`
- the "No models available" warning → `signed_out`
- binary missing → `not_installed`
- timeout or an unexpected shape → `unknown`

C6 confirms the shapes. Watchtower never reads `auth.json`; this is PLANUSAGE-01's rule applied to Pi.

## Failure modes (every new path)

| Path | Host closed (Watchtower quits) | Fails part-way | Restart | Test |
|---|---|---|---|---|
| Workbench TUI session | Hosted in the session host, keeps running and is adopted (PROJ-20) | Pi crashes → `session_shutdown` missing → the host sees the process exit and marks the row ended | `--session-id` resume appends to the same file | `TestPiSessionAdoptedAfterHostRestart`, `TestPiCrashMarksEnded` |
| Extension → hook bridge | `watchtower` missing: `pi.exec` fails within 1 s, event lost, Pi keeps running | A hook times out (1 s): the state is stale until the next event | Next event corrects the state; the stamp check re-writes a stale extension | `TestPiHookTimeoutDoesNotBlockPi` (fake `watchtower`), `TestPiExtensionStampRewrite` |
| MCP registration | — | The MCP server fails to start: the session runs without Watchtower tools; the bridge sends `mcp_failed`, integrate status shows it | Next launch registers again | `TestPiMCPFailureReported` |
| Ask guard (`agent_before_settle`) | — | The guard errors → no continuation (fail open, the PROJ-13 rule) | — | `TestPROJ13_PiGuardNeverTrapsATurn` |
| Feed reader | — | Truncated last line → waits; unknown version → one "unsupported format" entry | Reads from the start of the file | `TestPiFeedTruncatedLine`, `TestPiFeedUnsupportedVersion` |
| Analytics importer | Cursor in DB, write tx per file batch | Crash mid-file → the tx rolls back, the cursor is unchanged | Re-read from the cursor, deduplicated by entry id | `TestPiAnalyticsResumeIdempotent` |
| RPC batch | Process group killed on context cancel; stdin EOF ends Pi | Pi exits mid-turn → `TransportCrashed`; a parse error → `Transport` | Caller's existing retry | `TestPiBatchCrashTyped`, `TestPiBatchReapsProcessGroup` |
| RPC warm chat | Closed with its process group on `Close` and on parent exit | Crash mid-turn → the turn fails typed, the process is dropped | Next turn spawns with the same `--session-id` and history is kept | `TestPiChatRestartKeepsHistory` |
| Chat gate (`extension_ui_request`) | Process killed → pending gate answered "deny" | No answer within the gate timeout → deny (fails closed) | — | `TestPiChatGateFailsClosed` |
| Read-folder gate | — | Path check error → block | — | `TestPiReadFolderGateBlocksOutside` |
| Onboarding sign-in | Terminal child killed with the window | Stop mid-login → Watchtower writes nothing; Pi owns `auth.json` | Sign in again | `OnboardingAgentChoiceTests.testPiSubscriptionPicksLoginArgv`, existing stop tests |
| `AuthStatus` probe | — | Hangs → `unknown` after 10 s | Check again | `TestPiAuthStatusShapes` (fake `pi`) |

Every test that starts a fake `pi` or `watchtower` reaps its process group in `t.Cleanup` (CLAUDE.md).

## Writers of the same data and who wins

| Data | Writers | Race and winner |
|---|---|---|
| `~/.pi/agent/auth.json` | Pi only (login, token refresh); the owner's Pi and Watchtower's Pi children | Pi's own handling; C9 records it. Watchtower never writes or reads it |
| `~/.pi/agent/sessions/**` | Pi only | Watchtower reads only (FEED-01, AGENTLOG-05) |
| `<workspace>/harness/pi/chats/**` | the chat's Pi child; Watchtower deletes on chat delete or purge | Delete closes the child first, then removes the file; a late write lands in a removed dir and is lost (chat is gone) |
| `<workspace>/harness/pi/watchtower-pi.ts` | integrate and the launch stamp check | Atomic rename; both write the same bytes for one build, so last rename wins with no difference |
| `terminal_sessions` state columns | the Pi hook handler (Go), the session host | Same rules as Claude's hooks (PROJ-11): run-id check, the newer event wins |
| `config.yaml` `ai.provider`, `workbench.default_agent`, `agents.pi.path` | onboarding Continue, Settings | Existing last-write-wins via `config set`; unchanged |
| agentlog rows | the importer only | One importer per process lock (existing) |
| `llm_usage` ledger | the Pi client leaf | Once per leaf (LLMUSAGE-01) |

## Guard tests touched

Found by grep of `docs/inventory/` and `func Test[A-Z]+[0-9][0-9]_` over the files this spec touches.

| Guard | Breaks? | Fix |
|---|---|---|
| `TestHARNESS01_*`, `TestHARNESS02_*` (`internal/harness/registry_test.go`) | no | The Pi module's caps match its facets (`Quota` false, no `PlanUsage`); the module's own test asserts registration |
| HARNESS-03 (W10, not yet on this branch) | no, if Pi code stays in its package | — |
| `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters` / `BaselineOnlyShrinks` | no | Pi names appear only in `internal/harness/pi` (an adapter dir after phase 0); no baseline entry added |
| `TestLLMTRANSPORT01_SessionHarnessComplete`, `LLMHarnessComplete`, `CapsTableMatchesRegistry`, `ConstructorsCoverRegistry`, `WiringCoversRegistry` | yes, the moment `pi` is registered without its pieces | By design. T1 registers the module only together with the session row and transporttest row; T5c adds the LLM rows, constructor and wiring in one commit. No guard relaxed |
| `TestLLMUSAGE01_*` (`internal/providers/ledger_label_test.go`, `llmusage/leaves_test.go`) | yes if the Pi leaf does not record | T5a records through the shared ledger leaf; new case `TestLLMUSAGE01_PiLeafRecordsOnce` |
| `TestFILES01_*` | no | New `TestFILES01_PiStderrStaysOnTheError` (mirror of Codex's) |
| `TestBGAI02_HarnessModulesAreBanned` (`internal/hub/bgai_boundary_test.go`) | no | The prefix `internal/harness/` already covers `pi`; the hub does not import it |
| `TestBGAI03_SharedFixture` | yes, the new provider needs a case | Add the Pi case to `consent_text.json` and the Swift twin; no case removed |
| POLICY-02 (`policy_cases.json`) | yes, known providers grow | Add the `pi` cases to Go and Swift fixtures |
| `TestDiagnostics_ProviderNamesPinned` | yes | Add "Pi" to `internal/diagnostics/text.go` and `.github/ISSUE_TEMPLATE/bug_report.yml` |
| `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` | no | Pi installs nothing (PI-P4) |
| FEED-01..03, AGENTLOG-01..06 | no | New Pi tests under each id: `TestFEED01_PiReaderReadOnly`, `TestAGENTLOG01_PiNoText`, `TestAGENTLOG02_PiCountsOnce`, `TestAGENTLOG04_PiOnlyWorkbench` |
| PROJ-11/12/13/16/21 | no | Pi rows by caps; new `TestPROJ13_PiGuardNeverTrapsATurn`, `TestPROJ21_PiPermissionNotSupported` |
| `inventory/guard_test.go` (every referenced test exists) | no | New references added with the tests in the same commits |
| Swift `AgentKindRegistryTests`, `ProviderCatalogRegistryTests`, `AIProviderTests` | no after W9 (decode-the-registry form) | The generated fixture gains the `pi` row; before W9 they would fail, which is why T1 depends on W9 |
| Swift `OnboardingAgentChoiceTests` (tile copy, caption) | yes, the none-installed caption | Assertion updated to the registry-built caption (copy change shown in the mockup); new `testPiSubscriptionPicksLoginArgv` |
| Kit `AgentSessionCapabilitiesTests`, `phone_caps.json` | no | Pi row added (`analytics:false` until T4) |

## adding-a-harness.md coverage

| Checklist item | Where |
|---|---|
| Session 1: agentkind registry row | T1 (registry view over the module, W6) |
| Session 2: module package + import in `harness/all` | T1 |
| Session 3: capability row in `agent_capabilities.json` (generated, W8) + Kit copy + `phone_caps.json` | T2 |
| Session 4: signals (hooks via extension) | T2 |
| Session 5: start (launch recipe, not-found reason and message, wire value `pi`) | T2 |
| Session 6: `terminal_sessions.kind` CHECK | none after W7 (CHECK dropped, writers validate against the registry) |
| Session 7: provider of the same id | T5c |
| Session 8: transporttest session row + `-update` | T2 |
| Session 9: Swift `AgentKind` case, adapter, Kit known values, `AgentSetup`, `testEveryKindHasSetup` | none in Swift after W9 (data); `setup` row in T1, onboarding menu T6 |
| LLM 1: providers registry + `Subscription` | T5c |
| LLM 2: caps row | T5c |
| LLM 3: constructors + wiring | T5a, T5b |
| LLM 4: failure classifier, `chat.CodeForFailure` | T5a |
| LLM 5: policy `AllowedAIProviders` + Swift twin | T5c |
| LLM 6: transporttest rows + golden | T5c |
| LLM 7: `ai models --json`, `AIProvider`, `fallbackDisplayName`, registry tests | T5c (Go JSON); Swift by data after W9 |

## Parity checklist (core spec D7)

Workbench rows:

| Row | Pi | Decision |
|---|---|---|
| install/update/not-found | same | — |
| sign-in status | same states; the probe is `--list-models` | — |
| launch with brief | same (`@brief`) | — |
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
| isolated batch | same | — |
| warm/interrupt/mid-turn | same | — |
| usage ledger | tokens + cost | — |
| typed failures for fallback | typed; no fallback | PI-P1 |
| plan limits | **none** | PI-P1 |
| consent + policy | same | — |
| Slack Live | **none** | PI-P2 |

## Promises → tasks → tests

Phase 0 must land first: W5 (generic hooks), W6 (registry lists, policy, wiring), W7 (migrations, CHECK dropped), W8 (`agents --json`, generated caps), W9 (Swift data-driven), W11 (conformance). Today only W1, W2 and W4 are on `feature/harness-modules`. Each Pi task names its phase-0 dependency.

| Task | Promise | Depends on | Tests |
|---|---|---|---|
| T0 | Live captures C1–C10, redacted goldens | none (signed-in Pi) | goldens committed; the leak check passes |
| T1 | Module skeleton: `ID`, `Info`, `Setup` (binary, install, login argv with choices, `AuthStatus`, version ≥1.10.0) | T0, W6, W8, W9 | `TestPiAuthStatusShapes`, `TestPiVersionGate`, HARNESS-01 module test, conformance setup cells |
| T2 | Session facet: launch recipe, extension, hook bridge, MCP per session, ask guard, caps row, transporttest row | T1, W5, W7, W11 | conformance session scenarios (19), `TestPiHookTimeoutDoesNotBlockPi`, `TestPiExtensionStampRewrite`, `TestPiMCPFailureReported`, `TestPROJ13_PiGuardNeverTrapsATurn`, `TestPROJ21_PiPermissionNotSupported`, `TestPiSessionAdoptedAfterHostRestart`, `TestPiCrashMarksEnded`, `TestLLMTRANSPORT01_SessionHarnessComplete` |
| T3 | Feed reader | T0, T2 | conformance feed scenarios, `TestPiFeedTruncatedLine`, `TestPiFeedUnsupportedVersion`, `TestFEED01_PiReaderReadOnly` |
| T4 | Analytics importer; `analytics` cap + Kit row flip | T3 | `TestAGENTLOG01_PiNoText`, `TestAGENTLOG02_PiCountsOnce`, `TestAGENTLOG04_PiOnlyWorkbench`, `TestPiAnalyticsResumeIdempotent` |
| T5a | RPC client, batch, classifier, ledger | T1, W6 | 24 LLM scenarios (batch/stream), typed-failure cells, `TestPiBatchCrashTyped`, `TestPiBatchReapsProcessGroup`, `TestFILES01_PiStderrStaysOnTheError`, `TestLLMUSAGE01_PiLeafRecordsOnce` |
| T5b | Warm chat, steer/abort, chat gate, read-folder gate, MCP per chat, agent children | T5a | chat scenarios, `TestPiChatRestartKeepsHistory`, `TestPiChatGateFailsClosed`, `TestPiReadFolderGateBlocksOutside` |
| T5c | Registry, caps, policy, consent, diagnostics rows; `ai models --json` | T5a | `TestLLMTRANSPORT01_LLMHarnessComplete`, `CapsTableMatchesRegistry`, `ConstructorsCoverRegistry`, `WiringCoversRegistry`, `TestBGAI03_SharedFixture`, POLICY-02 cases, `TestDiagnostics_ProviderNamesPinned`, `TestAIModels_JSONCarriesCapabilities` |
| T6 | Swift: onboarding Subscription menu, registry caption, design shots | T1, W9 | `OnboardingAgentChoiceTests` (new and updated), `make desktop-shots` scenes added to the mockup folder, `make lint-swift` |
| T7 | Docs: feature note `docs/features/harness-pi.md`, README summary, user guide page for picking Pi | T2–T6 | `go test ./docs/guide` |

Parallel lanes once their dependencies are met: T3/T4 alongside T5a–T5c; T6 alongside T2.

## Left to the builder

- Exact extension source (TypeScript, one file per role: workbench bridge, chat gates) and how it receives its env.
- Whether the RPC client lives in `internal/harness/pi` or a sub-package `rpc`.
- The cursor table shape for the importer, if the existing agentlog cursor does not fit.
