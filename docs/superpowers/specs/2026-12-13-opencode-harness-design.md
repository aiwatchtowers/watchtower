# OpenCode harness — `internal/harness/opencode`

**Target:** #2852 (group #2850). **Date:** 2026-12-13.
**Builds on:** [harness modules design](2026-12-13-harness-modules-design.md) (approved, ask #2497; "the parent spec" below) and its [phase-0 plan](../plans/2026-12-13-harness-modules-phase0.md); facts from [the harness research](../research/2026-12-13-new-harnesses.md) (OpenCode 2.5.1).
**Checklist followed:** [docs/features/adding-a-harness.md](../../features/adding-a-harness.md) — every item is mapped to a task in "adding-a-harness coverage".
**Mockup:** [docs/design/mockups/harness-opencode/](../../design/mockups/harness-opencode/README.md) — seven scenes drawn from today's views, real controls only; published at https://claude.ai/artifact/BEz2tuqxs62Le7GiH6g3Yx; filed as its own design ask #2549, approved before this spec.

**Scope.** OpenCode as a fourth module: a workbench session agent (live TUI + Go transcript reader) and an LLM transport for the whole app over ACP, built on the shared `internal/harness/acpkit` (parent spec W12, built here). Four separate decisions — session agent, analytics, plan limits, LLM transport — each with its own scope and tasks, plus choosing the harness in Settings and in onboarding. Nothing here changes Claude, Codex or Ollama.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The new harnesses are OpenCode, agy, Copilot CLI, Pi. Qwen Code is DEFERRED (not cancelled): no spec now; revisit on a new owner ask. | ask #2487; owner, conversation 2026-12-13 ("Qwen Code пока не делаем… отметь как отложенный") |
| D2 | ACP is the default protocol for OpenCode's app-wide LLM roles, through the shared `internal/harness/acpkit`. | ask #2489; parent spec D5 |
| D3 | Workbench sessions stay native: live TUI in the terminal + a Go transcript reader; no ACP for a workbench session. | ask #2489; parent spec D9 |
| D4 | The Claude/Codex user experience must not get worse. | ask #2489; parent spec D7 |
| D5 | Harness code lives only in its module, in Go and in Swift. | decisions #125, #126; parent spec D3, D4 |
| D6 | The harnesses must work not only in the workbench: Watchtower as a whole must be able to run on them. | owner, comment #1455 on #2850 (2026-12-13) |
| D7 | The spec describes the session agent, analytics, plan limits and the LLM transport as separate decisions, follows adding-a-harness.md, and adds choosing the harness in Settings and in onboarding. | owner, conversation 2026-12-13 (brief of this session) |
| D8 | Plan limits for OpenCode: none — every provider has its own. | owner, #2852 brief, conversation 2026-12-13 ("лимиты плана — нет (у каждого провайдера свои)") |

**Proposed here, confirmed by the owner in this spec's review** (marked "(P#)" where they appear):

| # | Proposal |
|---|---|
| P1 | No new Settings control. The two existing pickers — Settings → AI "Preferred provider" (the whole app's LLM) and Settings → System → Workbench "Default Agent" — list OpenCode once its registry row exists. Onboarding's AI agent tiles list it too and, as today, write both keys with one id. |
| P2 | Live status, permission wait and the ask guard come from a Watchtower plugin that OpenCode loads per session, forwarding events to `watchtower workbench hook --agent opencode <event>` (OpenCode has no shell hooks). |
| P3 | The workchat feed reads `opencode session export <id>` (JSON), re-read on the plugin's signals, never OpenCode's internal SQLite tables. If the live capture finds export too slow (p95 over 1 s), the reader switches to the shared service's `GET /api/session/{id}/message`; the choice is recorded in this spec before Task S4. |
| P4 | Phone permission answers for OpenCode sessions are off in v1 (`permission_answer: false`): the phone shows the wait, the owner answers in the terminal. Codex has the same gap today. |
| P5 | No Slack Live on OpenCode in v1: OpenCode has no first-party Slack connector (`AssistantConnectors: false`, no `SlackLive` facet). |
| P6 | OpenCode is never a fallback peer: it reports no quota (`Quota: false`), so the parent spec's P2 rule already keeps it out of the routing list. |
| P9–P15 | Changes forced by the live captures (2026-12-14): `--standalone` + `OPENCODE_CONFIG_DIR` with the owner's config carried in, no session model pick (declared gap), feed from a plugin-written event log instead of export, v2 event names, background-subagent idle, default-allow permissions, free models when signed out. Table in "L0 results". |

## Starting point and dependency

The umbrella `feature/harness-modules` holds phase-0 Tasks 1 (core), 2 (codex module), 4 (ollama module) and the research. **This spec's implementation starts after phase-0 Tasks 3, 5–11 are merged into the umbrella** (claude module, conformance suite, generic hooks, registry-driven lists, migrations that drop the harness CHECKs, `agents --json`, data-driven Swift, the strict name guard). Its plan's first step re-checks that; a missing phase-0 task blocks the plan, it is never worked around inside the OpenCode module (no migration, literal list or Swift branch done here in its place — the plan is blocked until the phase-0 task lands).

**Phase-0 facets are thin; the tasks extend them additively.** Phase 0 ships `harness.Feed` with only `TranscriptDir`, `harness.Analytics` with only `AnalyticsRoots` and `harness.Coach` with only `InstructionFiles` — enough for Claude and Codex, which read files. OpenCode needs pulled reads: `Feed.ReadConversation(ctx, sessionID, cursor)` (S4), `Analytics.SessionsToImport` + `Analytics.Import(ctx, sessionID, cursor)` (A1), and the skill destinations of `Coach` (S6). Each task first adds its methods to the facet interface as optional additions (a module that does not implement them keeps today's file path; Claude and Codex unchanged), and updates the conformance suite in the same task: a new cell per method, Claude/Codex/Ollama rows resolved as today, `opencode` asserted against its fixtures. The parent spec's goal 6 is the bar: OpenCode = a new package, one registration line and its fixtures; zero Swift lines that name it.

Live captures (Task L0) can run before phase 0 finishes: they touch no app code.

## What OpenCode gives, per facet

Facts from the research (OpenCode 2.5.1, docs read 2026-12-13); **unverified** items are settled by Task L0 before the task that needs them.

| Facet | What OpenCode offers | How the module implements it | Unverified → L0 item |
|---|---|---|---|
| Base: `Info` | — | id `opencode`, label `opencode`, display/product name "OpenCode", tag "OpenCode", icon from the registry row (data, D5), docs `https://opencode.ai/docs/`, wire agent `opencode` | — |
| Base: `Setup` | `opencode auth login [provider]`, `auth list [--format json]` (non-interactive; "No authenticated integrations" when empty), `logout`; binary via Homebrew, npm or the install script; `opencode upgrade` | `Binary`: `agents.opencode.path` when it names a file, else PATH and the probe dirs; `InstallRecipe` from L0-11; `LoginArgv` `["auth","login"]`; `AuthStatus`: `auth list --format json` → one or more integrations = signed in, none = signed out, failed/odd output = unknown; no binary = not installed. Only the count is read, never a credential | L0-7 (JSON shape), L0-11 (install/update commands) |
| `SessionAgent` | TUI; `-s <id>` "continue, or create if it does not exist" (app-chosen id); `-m provider/model#variant`; no shell hooks; plugins (`.opencode/plugins/`, `~/.config/opencode/plugins/`) with `ctx.event.subscribe`, hooks `permission.evaluate`, `tool.execute.before/after`; events `session.status`, `session.idle`, `permission.asked/replied`, `session.execution.*` | Launch recipe `opencode -s {session_id} [-m {model}]` + the per-session config env (WorkbenchSetup); the Watchtower plugin (P2) forwards events to `watchtower workbench hook --agent opencode <event>`; `Normalize` decodes the plugin's JSON into `harness.Event`; ask guard: on `session.idle` the plugin runs the generic stop handler and, on a block, sends the reason back into the session through the plugin's SDK client (OpenCode's equivalent of a blocking Stop hook) | L0-2 (event payloads, in-process delivery), L0-4 (id format, brief delivery, resume), L0-6 (composer keys), L0-13 (plugin can prompt its session) |
| `Feed` | sessions in SQLite `~/.local/share/opencode/opencode.db` (internal, renamed in v2); `opencode session export <id>` → JSON; `GET /api/session/{id}/message`; subagents are child sessions | `ReadConversation(id)` runs `session export`, maps messages and parts to `sessionfeed.Entry` (owner / agent / tool / subagent marker per child session), cursor = last message id; re-read on the plugin's `tool.execute.after` and `session.idle` signals, debounced 500 ms; an export whose schema the reader does not know becomes one "unsupported format" entry (conformance feed scenario) | L0-5 (export schema, latency, works while the TUI runs), L0-12 (child-session ids) |
| `WorkbenchSetup` | MCP `type:"local"` (stdio) / `"remote"`; config global `~/.config/opencode/opencode.json(c)`, project `opencode.json(c)` / `.opencode/`; no per-run MCP flag; v1's `OPENCODE_CONFIG` env unverified on v2; skills | Per session, the launcher (the module's `WorkbenchSetup.PrepareSession`, called by Go `sessionstart` before the PTY starts) writes two files into `<workspace>/sessions/<row>/opencode/`: `opencode.json` (the watchtower-workbench MCP entry with the session's args, the plugin path, the skill dirs) and `plugins/watchtower.ts` (the plugin's source, embedded in the Go module with `//go:embed plugin/watchtower.ts`, the hook command's absolute binary path and the session id substituted at write time). Both are written temp-file-then-rename; the plugin first, the config last, so a config never points at a missing plugin. Cleanup is the session folder's existing cleanup. It launches with them through the env OpenCode reads (L0-3). Nothing is written into the repo. If v2 has no per-run config env, fallback (recorded before Task S2): one global plugin and MCP entry under `~/.config/opencode/` that act only when `WATCHTOWER_SESSION_ID` is set in the launch env, merged into the owner's file the way integrate merges Claude's settings (own entries only, foreign ones kept) | L0-3 (per-run config env, MCP child env inheritance), L0-14 (skill dirs) |
| `Coach` | `AGENTS.md` + the `instructions` config key | `InstructionFiles` = `AGENTS.md`; destinations `instructions_repo`/`instructions_user` (`~/.config/opencode/AGENTS.md`) and `skill_repo`/`skill_user` per L0-14 | L0-14 |
| `LLM` | `opencode acp` (stdio, protocol 1), verified `initialize`: `loadSession`, MCP http (no sse), image + embedded context prompts, session close/delete/fork/list/resume, `_meta` steering and child-session updates; docs: model, effort (variant) and mode as config options, permission requests, usage and cost updates; `opencode acp` starts a child `opencode serve --stdio` | Over `acpkit` (decision "LLM transport" below) | L0-1 (session/new config options, update payloads, usage/cost, error shapes), L0-8 (isolation), L0-9 (permission requests) |
| `Analytics` | `session_v2` keeps cost, tokens, busy/idle time; export carries them per message | agentlog importer over export JSON (decision "Analytics") | L0-5 |
| `PlanUsage` | none in general; only the OpenCode Go subscription has meters | not implemented (decision "Plan limits") | — |
| `SlackLive` | no Slack connector | not implemented (P5) | — |

## Decision 1 — Session agent

**Scope.** OpenCode runs in a workbench terminal like Claude Code and Codex: installed/not found, sign-in status, launch with the brief and an app-chosen session id, resume, live status (working / idle / permission wait / error), the watchtower-workbench MCP per session, the ask guard, typing into the terminal (send_to_session, prompt detection), workchat feed and phone chat, subagent markers, session model and picker, coach and skills, multi-folder sessions and sub-sessions.

**Parity rows (parent spec "Parity contract", workbench half):**

| Row | OpenCode | Same as Claude/Codex? |
|---|---|---|
| install / update / not-found | `Setup` + not-found reason `agent_not_found{kind:"opencode"}` (generic, phase-0 Task 9) | same |
| sign-in status | `auth list --format json` | same |
| launch with brief | `-s {session_id}` + brief as the first prompt (L0-4: `--prompt` or typed after start) | same if `--prompt` exists, else the brief is typed into the composer after the TUI is ready, as Codex's mid-session input does |
| app-chosen id + resume | `-s <id>` creates or continues | same |
| live status | plugin events → `working`/`idle`/`failed` | same |
| permission wait | plugin `permission.asked` → wait; `permission.replied` → working | same (Claude); better than Codex |
| permission answer from the phone | off (P4) | gap, like Codex |
| Watchman guard (WATCHMAN-01) and the owner's hooks (PROJ-04 analogue) | the plugin's `tool.execute.before` runs `watchtower workbench watchman-guard --workbench N` (timeout 5 s) and throws on a deny, which OpenCode turns into a refused tool call; the plugin lives in the session folder, so the owner's own `.opencode/plugins/` and `opencode.json` are never edited (nothing written into the repo). If L0-2 shows `tool.execute.before` cannot refuse a call, Watchman refuses to arm an OpenCode session with the reason "OpenCode can't enforce Watchman's limits" (`watchman arm` and the Desktop toggle show it), and the row becomes a declared gap | same if L0-2 holds |
| MCP per session | per-session config (or the env-gated global fallback) | same |
| ask guard | plugin on `session.idle` → generic stop handler → re-prompt on block | same outcome; mechanism differs (L0-13) |
| typing into the terminal | composer keys from L0-6 in the registry row's `session.input` | same |
| workchat + phone chat | export reader | same; updates come at tool ends and turn end, not per token (Claude's feed also updates per transcript line, not per token) |
| subagent markers | child sessions | same |
| session model + picker | `-m provider/model#variant`; picker lists `opencode models` | same |
| approval mode | OpenCode's own `permissions` rules; no Watchtower flag in v1 (default: no match = ask) | same as Codex (its own config) |
| coach, skills | AGENTS.md, skill dirs | same |
| multi-folder / sub-sessions | the session's cwd + the brief's folder list; sub-sessions start like any session | same |

**Tasks:** S1 module skeleton and registration, S2 plugin + per-session config + hook normalisation, S3 launch recipe and resume, S4 feed reader, S5 input profile, S6 coach and skills, S7 session rows in the conformance and transport suites. Details in "Promises → tasks → tests".

## Decision 2 — Analytics

**Scope.** Agent analytics, the session report and the coach read OpenCode sessions Watchtower started (rows in `terminal_sessions` with kind `opencode`): model, tokens in/out/cache, cost in USD as OpenCode computes it, tool calls, busy/idle time. Sessions the owner ran outside Watchtower are not imported in v1 (Codex imports its whole rollout folder; OpenCode has no file per session to walk — a later target may add `opencode session list` when L0 shows it exists).

**How.** `Analytics` facet (methods added per "Phase-0 facets are thin"). **Runner:** the daemon's agent-analytics phase (`phaseAgentAnalytics`, `internal/daemon/agent_analytics.go`), the only writer of `agentlog.db`, asks each module with `SessionsToImport` for its candidates: `terminal_sessions` rows with kind `opencode` whose `agent_state` became `idle` (written by the plugin's `session.idle` hook) at an `agent_state_at` later than the session's cursor. **Cursor storage:** a table in `agentlog.db`, `agent_log_cursors(agent TEXT, session_id TEXT, last_message_id TEXT, imported_at TEXT, PRIMARY KEY (agent, session_id))`, added by an agentlogdb migration in A1 (a new table, no rebuild). For each candidate the importer runs `session export`, maps messages after `last_message_id` to agentlog rows (`agent = 'opencode'`, after phase-0 Task 8 dropped the CHECK), and writes the rows and the new cursor in one transaction; rows are keyed by (session id, message id), so a re-run after a crash between export and commit imports nothing twice. `analytics: true` in the capability row only when the importer lands (adding-a-harness item 3).

**Tasks:** A1 importer + capability flip, A2 session report and coach signals over the imported rows.

## Decision 3 — Plan limits

**Scope: none (D8).** OpenCode fronts 75+ providers; each enforces its own limits and OpenCode exposes none, except the OpenCode Go subscription's meters (experimental). The module implements no `PlanUsage` facet, its caps say `Quota: false`, the plan-usage card and the menu-bar line skip it the way they skip Ollama, and it never becomes a fallback peer (P6). A provider's own quota error reaching the chat is typed by `ClassifyFailure` (Decision 4) so the owner sees "limit reached" instead of a raw error. OpenCode Go meters are not in this spec; a later target may add them as a `PlanUsage` facet with no change here.

**Tasks:** Q1 — the conformance plan-usage cell for `opencode` asserted `unsupported` with its reason, and `TestFallbackDefaultPairOnly` extended with a registered `opencode`.

## Decision 4 — LLM transport (ACP)

**Scope.** OpenCode serves every app-wide LLM role Claude and Codex serve (D6): batch generation (digests, briefings, triage), streaming, the chat with tools and MCP, the ask guard's light-tier classifier, background AI — when the owner picks it as the preferred provider.

**The kit (parent spec W12), built here.** `internal/harness/acpkit` wraps `github.com/coder/acp-go-sdk` at a pinned exact version:
- K1 process and handshake: spawn the module's ACP argv in its own process group, `initialize` (protocol 1, client fs and terminal declined), `authenticate` only when the module asks, `session/new` with cwd and the call's MCP servers (stdio; http only when advertised), close on `Close`, context cancel and parent exit (process-group kill — `opencode acp` spawns `opencode serve --stdio`).
- K2 updates: `agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `usage_update` → `ai.StreamChunk`; `stopReason` → the generic result; JSON-RPC errors → a raw error the module types.
- K3 permissions: `session/request_permission` → the chat gate (the same per-tool-call gate Claude's chat uses); no gate configured → reject. Isolated batch runs with no gate, so every tool call is refused.
- K4 fake ACP agent: a Go test helper binary scripted per scenario (text, tools, permission, usage, crash, hang, bad JSON), reaped by process group in `t.Cleanup`; the conformance suite runs the kit through it.

**The OpenCode LLM facet (L1–L3):** `opencode acp` as the ACP argv; model and effort through `session/new` config options (`provider/model#variant`), light/strong tiers = the owner's Settings fields, default = OpenCode's own configured model (no tier map shipped: providers vary); `Models` = `opencode models` parsed (L0-10); usage and cost from `usage_update` (`_meta` read by the module, never invented by the kit — no usage → caps `Usage: "none"`; totals only → `"totals"`; fresh input, cache and output apart → `"split"` (the caps.go values); `CostReported` true only when L0-1 shows the cost in `_meta`); `ClassifyFailure` from captured error shapes (auth, quota/rate limit, overload, unknown model, crash → `transport_crashed`). Isolation for batch: no MCP servers in `session/new`, no gate (all tool calls refused); whether OpenCode still loads the owner's global MCP servers and plugins under `acp` is L0-8 — if it does, the module starts `opencode acp` with a private, empty config through the same env as Task S2, and if no such env exists the cell is declared `unsupported` with the reason (tool calls are still refused by K3).

**Parity rows (LLM half):**

| Row | OpenCode |
|---|---|
| model list + effort | `opencode models`; variant |
| streaming text + tool events + MCP tools | ACP updates; MCP stdio/http |
| images/PDFs | images yes (`promptCapabilities.image`); PDFs as embedded context if L0-1 shows it, else declared |
| chat gate per tool call | K3 |
| sandboxed read-folder | `session/new` cwd + permissions deny write (L0-9) |
| isolated batch | as above |
| warm session, interrupt, mid-turn input | one process per chat (warm); `session/cancel`; steering (`_meta.steering`) for mid-turn input |
| usage ledger | `usage_update` tokens + cost |
| typed failures | L0-1 captures |
| plan limits | none (Decision 3) |
| consent text and policy allow-list | `Subscription` row: "OpenCode with the providers you signed in to"; policy id `opencode` |

**Tasks:** K1–K4 kit, L1 facet, L2 provider registry, caps, constructors, cmd wiring, policy (Go + Swift `policy_cases.json`), consent row, `ai models --json` row, L3 transport-suite rows + golden.

## Choosing the harness in Settings and in onboarding

Read from the real views (`OnboardingAgentSection.swift`, `OnboardingAgentChoice.swift`, `ProviderSettings.swift`, `SystemSettings+Workbench.swift`) and the existing shots in `docs/design/mockups/onboarding-agent/`. No new control (P1).

- **Settings → AI, "Preferred provider"** (`ProviderSettings.preferredSection`): a `Picker` over `catalog.providerIDs` from `ai models --json`. OpenCode appears once Task L2 adds its row; the model fields' suggestions come from its `Models`; the path field writes `agents.opencode.path` (phase-0 Task 10 made it per-id). No Swift change.
- **Settings → System → Workbench, "Default Agent"** (`SystemSettings+Workbench.swift`): a `Picker` over the registry's session-capable rows (phase-0 Task 10 replaced `AgentKind.allCases`). OpenCode appears with Task S1. The path field below it shows today only for Codex under a local AI server. Task U1 keeps that rule for Claude and Codex exactly (Claude: never; Codex: only under a local AI server — no Claude/Codex UI change) and adds one for every other default agent: its path field shows when Settings → AI does not show it, i.e. the default agent is not the preferred provider. The same rule as the agy and Copilot specs. Tests `SystemSettingsWorkbenchPathTests` (the rule is a pure function in `WatchtowerCore`, `WorkbenchPathField.shows(defaultAgent:preferredProvider:isLocalServer:)`): `testClaudeNeverShows` (cloud and local server), `testCodexShowsOnlyUnderLocalServer` (today's two cases), `testOpenCodeShowsWhenNotPreferred` (default opencode, preferred claude), `testOpenCodeHiddenWhenPreferred` (default = preferred = opencode), `testOpenCodeShowsUnderLocalServer` (default opencode, preferred ollama).
- **Onboarding, AI agent section** (`OnboardingAgentSection`): one tile per harness that has both roles (session agent and LLM), from the registry. Today the tiles sit in one `HStack`; with three or more they wrap into a two-column grid, the same columns and spacing as the goal cards above them. Each tile keeps today's content: product name, status dot, status line ("Ready · signed in", "Installed · not signed in", "Not installed", "Turned off by your organization"). The setup panel under the picked tile takes OpenCode's install and sign-in commands from its `AgentSetup` row; the sign-in terminal runs `opencode auth login` (interactive provider choice inside the PTY). Preselection is unchanged: the configured agent, else the first ready in registry order (Claude, Codex, then OpenCode), so an owner with Claude ready still lands on Claude (D4). Continue writes `workbench.default_agent` and `ai.provider` with the picked id, as today.
- **Mockup (approved before this spec).** [docs/design/mockups/harness-opencode/](../../design/mockups/harness-opencode/README.md) draws seven scenes from today's views and copy, real controls only: `onboarding-three-claude-ready`, `onboarding-only-opencode-ready`, `onboarding-opencode-not-installed`, `onboarding-opencode-signed-out` (sign-in terminal), `onboarding-policy-opencode-off`, `settings-ai`, `settings-workbench`. It went to the owner as its own design ask #2549 (kind review) before this round. It is an HTML drawing because the registry-driven views do not exist before phase-0 Task 10; Task U1 registers the same scenes in `DesignShotCatalog`, renders them (light and dark, `make desktop-shots DESKTOP_SHOTS=docs/design/mockups/harness-opencode`) and replaces the drawing. The two-tile scenes of `docs/design/mockups/onboarding-agent/` are re-rendered and must match today's pixel for pixel (D4).

## Live capture — Task L0 (first step)

Needs a signed-in OpenCode: **the owner runs `opencode auth login` once** (any provider; the research found none signed in). The task files an ask with the full instruction inline and works on the items that need no sign-in meanwhile (L0-6, L0-7 signed-out half, L0-11). Every capture is redacted (no ids, emails, paths, provider keys — public repo) and committed as a golden under `internal/harness/opencode/testdata/` stamped with `opencode --version`; findings update this spec's "unverified" cells before the task that needs them.

| Item | Question | Unblocks |
|---|---|---|
| L0-1 | ACP `session/new` config options; `session/update` payloads incl. `usage_update` and cost `_meta`; error shapes for auth, quota/rate limit, overload, unknown model | L1, L2 |
| L0-2 | plugin event payloads (`session.status`, `session.idle`, `permission.asked/replied`, `tool.execute.*`); in-process delivery lossless or not | S2 |
| L0-3 | a per-run config env on v2 (`OPENCODE_CONFIG` or other); whether a local MCP server inherits the launch env | S2 (picks per-session config or the env-gated global fallback) |
| L0-4 | accepted `-s` id format; brief delivery (`--prompt` or typing); resume of a closed session | S3 |
| L0-5 | `session export` JSON schema; latency p50/p95 on a 200-message session; works while the TUI runs | S4 (P3 choice), A1 |
| L0-6 | TUI composer: submit, newline, backspace, behaviour of input while working | S5 |
| L0-7 | `auth list --format json` shape, signed in and out | S1 |
| L0-8 | does `opencode acp` load global MCP servers and plugins; can its config be replaced per run | L1 |
| L0-9 | ACP `session/request_permission` shape; permission rules for a read-only folder | K3, L1 |
| L0-10 | `opencode models` output format | L1 |
| L0-11 | install and update commands for Homebrew, npm, script; `opencode upgrade` | S1 |
| L0-12 | child-session ids and parent link in export | S4 |
| L0-13 | can a plugin send a prompt into its own TUI session on `session.idle` | S2 (ask guard) |
| L0-14 | skill dirs OpenCode reads (project and user) | S6, S2 |

A capture that kills a promise (e.g. L0-13 says no) turns that parity row into a declared gap; the change goes back to the owner as a new round of this spec before the affected task starts.

## L0 results (2026-12-14) — what changed

Captured on OpenCode v2.5.1 with no owner sign-in (isolated `HOME`/`XDG_*`, free `opencode/*` and a local Ollama model, a bogus API key for the signed-in shape); goldens and `FINDINGS.md` in `internal/harness/opencode/testdata/l0/`. **Where this section and an earlier cell of this spec disagree, this section wins**; the tasks are planned against it.

**Held as written:** `-s <id>` creates or continues and a relaunch resumes the same conversation (L0-4); `--prompt`/`-p` submits the brief at launch, no typing (L0-4); throwing in the plugin's `tool.execute.before` refuses the call and the model sees the message — the Watchman guard row holds (L0-2); a plugin's `ctx.session.prompt({sessionID, text})` on idle starts a new turn in the same TUI session — the ask guard row holds (L0-13); a local MCP child and the plugin inherit the launch env (L0-3); child sessions carry `parentID` and the parent's `subagent` tool names the child (L0-12); ACP `initialize`/`session/new` as listed, model/effort/mode as `configOptions`, `usage_update` carries `cost {amount, currency}` → `CostReported: true` (L0-1); `opencode models` = one `provider/model` per line (L0-10); skill dirs `.opencode/skills` (project, searched up to the root) and `~/.config/opencode/skills`, plus the `.claude/skills`/`.agents/skills` compat dirs, layout `<name>/SKILL.md` (L0-14).

**Changed — each needs the owner's approval in this round (P9–P15):**

| # | Finding | Change |
|---|---|---|
| P9 | v2 runs every CLI command through one machine-wide background service (`opencode serve --service`, port 49374) that keeps the env of whoever started it; a per-session env reaches plugins and MCP children only with `--standalone` (or `opencode acp`, always private). `OPENCODE_CONFIG_DIR` works and **replaces** the global config dir; `OPENCODE_CONFIG`/`OPENCODE_CONFIG_CONTENT` do nothing on v2. Credentials live in the data dir and still resolve under another config dir | Sessions launch `opencode --standalone -s {id} -p {brief}` with `OPENCODE_CONFIG_DIR=<workspace>/sessions/<row>/opencode/`. Because that dir replaces the owner's global config, the launcher builds the per-session `opencode.json` from the owner's `~/.config/opencode/opencode.json(c)` (read-only, copied as parsed) plus Watchtower's own keys (the `watchtower-workbench` MCP entry wins for that name; the plugin dir appended to `plugins`; the owner's global `plugins/` and `skills/` dirs referenced by absolute path), so the owner's MCP servers, plugins, skills, providers and permissions keep working. The owner's file is never written. The env-gated global fallback is dropped (not needed). v2 config schema: `mcp.servers.<name> = {type:"local", command:[…]}`, `plugins` = array of **directories**, `permissions` = array of `{action, resource, effect}` |
| P10 | The TUI has no `-m` flag and ignores the config's `model`: a session keeps its last model | **Declared gap:** Watchtower does not pick the model of an OpenCode session in v1; the session starts on OpenCode's own default/last model and the owner switches it in the TUI (`/model`). The session model picker hides for OpenCode (`session.model_picker: false` in the row). The LLM side is unaffected (ACP sets the model per session) |
| P11 | Export latency: an 11-message session, hot service p50 648 ms / p95 1664 ms, `--standalone` p50 2.0 s / p95 4.1 s — over P3's 1 s bar. The HTTP route needs a service the session's `--standalone` process does not share | P3 is replaced: **the feed reads a log the plugin writes.** The plugin appends every *durable* event of its session (events that carry `durable.seq`: `session.inbox.enqueued` (owner text), `session.text.ended` (full text), `session.tool.called`/`success`/`failed`, `session.step.*`, `session.execution.*`, `session.usage.updated`) as one JSON line to `<session dir>/opencode/events.jsonl`; the Go reader tails it like Claude's transcript, cursor = the last `durable.seq`. A gap in `seq` or a missing/unknown file → one `opencode session export --standalone <id>` re-read (timeout 15 s) as the fallback, and on workchat open. Analytics (A1) still imports from export (daemon, no latency need; timeout 30 s) |
| P12 | No `session.status`/`session.idle` events: busy = `session.execution.started`, idle = `session.execution.succeeded` / `session.execution.failed`; permission = `permission.asked` → `permission.replied`; the plugin hooks are `ctx.event.subscribe`, `ctx.tool.hook("execute.before"\|"execute.after")`, `ctx.permission.hook("evaluate")`; a plugin is `export default {id, setup(ctx)}` in its own directory | Every "`session.idle`"/"`session.status`" in this spec reads as these events. The Watchman heartbeat becomes "any plugin event within 60 s of launch" (the plugin sends a `hello` hook at setup). A1's candidate rule reads "`agent_state` became `idle` from `session.execution.succeeded`/`failed`" |
| P13 | A subagent runs in the background: the parent goes idle as soon as the `subagent` tool returns, then a `synthetic` `<background-result>` message starts another parent turn when the child ends | While a child of the session is running (a `subagent` tool call with no matching background result yet), the parent's idle is reported as `working`, and neither the ask guard nor the board check runs on that idle; they run on the idle after the last child's result |
| P14 | Default permission policy allows everything (no match = **allow**, not ask) | "Approval mode" row: OpenCode's own rules, default allow — stated as such in the row and the guide. The LLM side's sandboxed read-folder and isolated batch add explicit deny rules (`edit`, `write`, `shell` → deny) in their private config; K3 still rejects every request with no gate |
| P15 | Signed out, ACP prompts **succeed** on OpenCode's free `opencode/*` models (they hit `provider.free-limit`, 429, after a few calls). An invalid key gives JSON-RPC `-32000 "Authentication required…"` with `provider.auth` (401) underneath | "Preferred provider = opencode, no provider signed in" no longer fails `auth`: it runs on the free models and, at the limit, fails typed `quota` ("Free usage limit reached…" shown with "Sign in to OpenCode" and `opencode auth login`). `ClassifyFailure`: `-32000`/`provider.auth` → `auth`; `provider.free-limit`, `provider.quota`, `provider.go-limit`, `provider.budget-limit`, `provider.model-budget-limit` → `quota`; `provider.rate-limit` → `rate_limit`; `provider.timeout`/`provider.transport` → `overloaded`/`transport`; `-32602 model not found` → unknown model. `AuthStatus`: `auth list --format json` is an array of integrations (`[{id, name, connections:[…]}]`); non-empty = signed in, `[]` = signed out — but signed out is not "unusable" for OpenCode: the onboarding tile reads "Installed · free models only" instead of "Installed · not signed in" (copy from the row) |

**Ids and commands.** `-s` ids must start with `ses` (real ids: `ses_` + 26 characters); the launcher mints `ses_` + 26 random base62 characters. Install (L0-11): Homebrew formula `opencode` (homebrew-core) — the docs' `brew install anomalyco/tap/opencode-v2` and `curl -fsSL https://opencode.ai/v2/install | bash`, npm `@opencode/cli` (the `opencode-ai` npm package is the v1 line), update `opencode upgrade`. Composer (L0-6): Enter (`\r`) submits; newline `\n` (also `ESC CR`, CSI-u Shift/Ctrl+Enter); Backspace (`0x7f`) erases one character; text sent while the agent works is accepted as a steer message. ACP grandchild: `opencode acp`'s `serve --stdio` child outlives a killed parent — K1's process-group kill is required, not optional.

**Not captured (needs a paid provider; not blocking):** the real payloads of `provider.rate-limit`/`provider.quota` (typed from the documented `type` strings above; a paid capture refreshes the golden when the owner signs in), a real OAuth connection's `auth list` entry (the parser reads only the array length), and export latency at 200 messages (moot after P11).

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `AuthStatus` (`auth list --format json`) | binary missing; hangs; non-zero exit; unknown JSON | not installed; 5 s timeout → unknown, process group killed; unknown; unknown — never "signed in" by guess | `TestOpenCodeAuthStatus` (fake binary: each case, timeout via context with a fake clock-free cancel) |
| Launch (`-s {id}`) | binary missing | not-found card from data, start refused, row not created | conformance session "not-found" cell |
| Launch | host (Watchtower) closed mid-session | the TUI keeps running in its PTY host as for Claude; on reopen the session row reattaches; plugin hook calls made while the app was closed still write through the CLI (the hook command needs no app) | conformance session "reattach" cell for `opencode` |
| Launch | restart (resume) | `-s {same id}` continues the session; the feed cursor resumes from the stored last message id | `TestOpenCodeResumeArgv`, `TestOpenCodeFeedCursorResume` |
| Per-session config write | disk full / write fails part-way | written to a temp file and renamed; on failure the launch is refused with the error, never started without the MCP entry | `TestOpenCodeSessionConfigAtomic` |
| Per-session plugin write | embedded source written, binary path or session id substituted; write fails part-way; host closed between plugin and config | temp file + rename, plugin before config: a crash leaves either nothing, or a plugin with no config (ignored, removed by the session's cleanup), never a config pointing at a missing plugin; a failed write refuses the launch | `TestOpenCodePluginInstalled` (bytes = the embedded source with the substitutions, written before the config, a failed write refuses the launch, a relaunch rewrites it) |
| Plugin inside OpenCode | fails to load (syntax error after an OpenCode update, Bun API change) or throws/crashes mid-session | OpenCode runs without it: no events reach Watchtower, so the session's status goes stale under the existing stale-state rule (no `agent_state_at` update → "unknown", never "working" by guess), the feed still re-reads export on workchat open, the ask guard and Watchman guard are absent — Watchman, seeing no plugin heartbeat (`session.status` within 60 s of launch), refuses to arm the session with the reason | `TestOpenCodeStaleWithoutPluginEvents` (no hook calls → status unknown after the stale window), `TestWatchmanRefusesToArmOpenCodeWithoutPlugin` |
| Per-session config | session deleted | the folder goes with the session's cleanup (existing session-dir cleanup) | `TestOpenCodeSessionConfigCleanup` |
| Env-gated global fallback (if L0-3 needs it) | owner's `opencode.json` edited by the owner or OpenCode at the same time | integrate merges its own keys under the config writer lock, re-reads before write, keeps foreign keys; a parse error leaves the file untouched and reports the folder as needing repair | `TestOpenCodeGlobalConfigMerge` (foreign keys kept, parse error untouched) |
| Plugin → `workbench hook --agent opencode` | `watchtower` binary missing or fails | the plugin swallows the error and logs once per session; OpenCode's turn is never blocked; the status goes stale and the existing stale-state rule applies | `plugin_test.ts` run by `TestOpenCodePluginScript` (runs under `bun`, installed in CI by S2 — see Verification; absent locally → skipped with the reason, CI never skips it) + `TestHookUnknownAgent` |
| Plugin event loss (L0-2 says lossy) | a missed `session.idle` | status is re-derived from the next event; the feed re-reads export at the next signal and on workchat open | `TestOpenCodeNormalizeOutOfOrder` |
| Ask guard re-prompt | the plugin's prompt call fails | the turn ends as unguarded; the guard decision is logged with the session id (same as a Claude Stop hook timing out) | `TestOpenCodeAskGuardRepromptFails` |
| Feed export | process fails, times out (5 s), or JSON of an unknown schema | the feed keeps the last good entries, shows one "couldn't read OpenCode's transcript" entry; unknown schema → "unsupported format" entry | conformance feed cells (truncated, unknown record, format mismatch) |
| Feed export | two signals at once | debounced: one export in flight per session; a signal during it schedules one more run | `TestOpenCodeFeedSingleFlight` |
| Analytics import | crash part-way through a session | the importer writes one session's rows and its `agent_log_cursors` row in one transaction, rows keyed by (session, message id); a re-run skips imported messages | `TestOpenCodeAnalyticsImportIdempotent`, `TestOpenCodeAnalyticsCursorAfterIdle` (a session is a candidate only after a newer `session.idle`) |
| ACP process (kit) | crash mid-turn | the turn ends with `transport_crashed`; next call starts a new process and `session/new` | kit `TestACPKitCrashMidTurn` (fake agent) |
| ACP process (kit) | hang (no update, no exit) | the caller's context deadline cancels; `session/cancel`, then process-group kill after the kit's grace | `TestACPKitHangCancels` |
| ACP process (kit) | parent (Watchtower CLI or daemon) exits | the process group is killed with it (Setpgid + kill on exit path; orphan child `opencode serve --stdio` included) | `TestACPKitKillsGrandchild` |
| ACP | bad JSON-RPC / protocol version other than 1 | typed failure `transport` with the raw text; no retry loop | `TestACPKitBadProtocol` |
| ACP permission | request with no gate | rejected | `TestACPKitPermissionNoGateRejects` |
| OpenCode LLM | provider quota / rate limit text | typed `quota`/`rate_limit` from captured shapes; unknown text → `unknown` with the raw message | `TestOpenCodeClassifyFailure` (captured goldens) |
| OpenCode LLM | preferred provider = `opencode`, no provider signed in to OpenCode | `session/new` (or the first prompt) returns OpenCode's auth error; `ClassifyFailure` types it `auth`; the chat and the Settings → AI check show "Sign in to OpenCode" with the `opencode auth login` command, as Claude's signed-out state does; batch jobs fail typed, no retry loop | `TestOpenCodeClassifyFailure` case `auth` (captured L0-1 golden), conformance LLM cell "signed out → auth" |
| Onboarding | `AuthStatus` unknown for OpenCode | the tile shows "Check failed" + Check again, as for Claude today | `OnboardingAgentChoiceTests.opencodeCheckFailed` |
| Onboarding | Continue saves `default_agent` then `ai.provider`; second write fails | today's rule: `ai.provider` last, so it stays unset and the save-error scene shows | existing `OnboardingGoalsModelTests` + a case with `opencode` |
| Older app meets an `opencode` row | Desktop or phone without the module | parent spec P1: "unknown agent opencode", never run on Claude | parent `TestHARNESS02_UnknownIDNeverFallsBack`, `AgentRegistryUnknownTests` (row `opencode` added to their fixtures) |

## Writers of the same data and who wins

| Data | Writers | Rule |
|---|---|---|
| `terminal_sessions` row of an OpenCode session (`kind`, `agent_session_id`, state) | Go `sessionstart`, Swift `TerminalCenter`, the hook command run by the plugin | parent spec rule: kind insert-only; `agent_session_id` is pre-minted by the launcher (OpenCode takes it through `-s`), the hook writes only when empty; state writes are the existing last-event-wins by `agent_state_at` |
| Per-session `opencode.json` and `plugins/watchtower.ts` | the launcher only (written before start, read by OpenCode) | single writer; a relaunch rewrites both (temp + rename, plugin first); OpenCode never writes them (L0-3 confirms) |
| `agent_log_cursors` row of an OpenCode session | the daemon's agent-analytics phase only | single writer (the phase is the only `agentlog.db` writer); same transaction as the rows |
| Owner's `~/.config/opencode/opencode.json` (fallback path only) | integrate, the owner, OpenCode (`opencode mcp add`) | integrate writes its own keys under the config writer lock after re-reading; the owner's and OpenCode's keys win for everything else; a parse error stops integrate, never overwrites |
| `AGENTS.md` in a repo | the Codex module's coach, the OpenCode module's coach, the owner | one coach file writer per path (`internal/coach`), block-marked by proposal id: a proposal applied for Codex is not written a second time for OpenCode (same path, same marker); the owner's text outside the markers is never touched |
| Feed cache of a session | the export reader (one in flight per session) | single flight; newest export replaces the cache atomically |
| agentlog rows for `opencode` | the importer only | keyed by (session, message id); idempotent re-run |
| LLM usage ledger rows | the ACP path of the module | one row per turn, as for every provider |
| `config.yaml` `agents.opencode.*`, `ai.provider`, `workbench.default_agent` | Settings, onboarding, `config set` | existing config writer lock; last write wins |

## Guard and inventory tests touched

Found by grep over `docs/inventory/` and over the tests that read the files this spec touches (`Test<Module>NN_` guards and the plain completeness tests next to them), on the umbrella as of e152f6a08. "Today" is that tree. Phase-0 Tasks 7–11 make many of these lists data-driven; each row says what this spec's task does. A list phase 0 promised to make data that is still literal when the task starts blocks the plan (it is never patched here); test fixtures and frozen lists that stay literal by design (the rows below that add `opencode`) are edited by the named task. No guard's assertion is relaxed: every fix adds the `opencode` row or regenerates a golden, and a guard that must change its meaning goes to the owner first (CLAUDE.md, Behavior Inventory).

**Required imports.** `_ "watchtower/internal/harness/opencode"` goes into `internal/harness/all/all.go` (after `ollama`, so `Order` stays claude, codex, ollama, opencode), into every `register_test.go` that imports the codex module (agentlog, agentreport, coach, sessionagent, sessionfeed, sessionhost, sessionline, slacklive, tuning) and into `internal/transporttest/adapters_test.go` and `matrix_test.go` (Task S1). OpenCode enters the agent kinds through the registry view (`harness.SetView`), never the static agentkind table, so binaries without the module keep today's lists.

| Guard (file) | Breaks with `opencode`? | Fix — task |
|---|---|---|
| `TestAll_RegistersInDisplayOrder` (`internal/harness/all/all_test.go`) | no (unlisted ids may follow) | add `opencode` to `displayOrder` and the `Order` call — S1 |
| HARNESS-01/02 registry tests (`internal/harness/registry_test.go`), `TestViews_NoModuleKeepsTables` | no (fake registries; the view test skips with modules) | none |
| `TestAgentKind_SQLKindsMatchesParse`, `_RegistryDerivesEveryList`, `_UnsupportedNamesTheValue` (`internal/agentkind/kind_test.go`) | no — they read the static table, which OpenCode does not join | none |
| `TestSessionAgent_CapsFixtureMatchesAdapters`, `_AdaptersMatchAgentKindRegistry`, `_PhoneCapsMatchKitFixture` (`internal/sessionagent/adapter_test.go`) | yes | `opencode` row in `agent_capabilities.json` + byte-equal Kit copy (`make gen-agents` after phase-0 Task 9), row in `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`, import in `register_test.go` — S1 |
| `TestSessionPublishesItsPhoneCaps` (`internal/hub/slices/sources/terminal_session_test.go`) | yes, once `phone_caps.json` has the row | add an `opencode` session to its `ids` — S1 |
| `TestLLMTRANSPORT01_SessionHarnessComplete` (`internal/transporttest/registry_test.go`) | yes | everything it walks: label, same-id provider (L2), caps rows, phone row, `terminal_sessions.kind` CHECK (dropped by phase-0 Task 8; if it is not, the plan is blocked — no migration here), adapter launch/not-found/wire/signals (S2, S3), suite session row + golden (S7), analytics importer (A1), devpack hook install (S2) — the guard stays red on the track branch until A1, so A1 lands before the track merges |
| `TestLLMTRANSPORT01_LLMHarnessComplete` (same file) | yes (`policy.knownProviders` lacks `opencode`) | `knownProviders` + suite LLM rows + `-update` — L2, L3 |
| `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters`, `_BaselineOnlyShrinks`, `_CatchesANewNameCheck` (`internal/transporttest/guard_test.go`) | only if module code compares transport names | add `internal/harness/opencode` to `adapterDirs` and `opencode` to the scanned names; baseline only shrinks — S1 |
| `TestTransportSuite_LLMCapsMatchProviders` (`caps_test.go`), `_SessionCapsMatchAgentKind` (`sessions_test.go`), `_EveryCellResolved` (`matrix_test.go`) | yes after new rows | rows + `go test ./internal/transporttest -update`; golden diff limited to `opencode` lines — S7, L3 |
| `TestLLMTRANSPORT01_CapsTableMatchesRegistry` (`internal/providers/completeness_test.go`), `_ConstructorsCoverRegistry` (`internal/providers/transport/transport_test.go`) | yes | caps row, constructors entry — L2 |
| `TestRegistry_SubscriptionRowsComplete` (`internal/providers/registry_test.go`) | yes if half-filled | all four `Subscription` fields — L2 |
| `TestCapabilities_TableMatchesSpec`, `_OneProviderSet`, `TestCaps_ChatGateOnlyClaude`, `TestCaps_ConnectColumn` (`internal/providers/capabilities_test.go`) | yes (literal want maps; `config.KnownAIProvider` literal in `internal/config/ai_routing.go`) | add `opencode` to each want map (chat gate: true via K3 — the test's name is today's fact, its assertion stays per-row) and to `KnownAIProvider` — L2 |
| `TestLLMTRANSPORT01_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors` (`cmd/transport_wiring_test.go`) | yes | cmd wiring entry — L2 |
| `TestDiagnostics_ProviderNamesPinned` (`internal/diagnostics/lines_config_test.go`), `TestDiagnostics_FormOptions` (`cmd/diagnostics_test.go`) | yes | `ProviderOpenCode` name + report option, option in `.github/ISSUE_TEMPLATE/bug_report.yml` — L2 |
| `TestAIModels_JSONShape`, `TestAIModels_JSONCarriesCapabilities` (`cmd/ai_models_test.go`) | yes (`Len 3`, Swift fixture byte-equal) | `Len 4`, `-update` regenerates `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json` — L2 |
| `TestConfigSet_DefaultAgentIsValidated` (`cmd/config_test.go`), `TestMCPWorkbenchMode_AgentFlagLabelsComments` (`cmd/mcp_test.go`) | yes (`cmd` sees `opencode` through `harness/all`; text "claude or codex") | expected text from the registry list ("claude, codex or opencode") — S1 |
| `--agent` of `agents`/`coach` (`cmd/agents_test.go`, `cmd/coach_test.go`; literal in `cmd/agents.go`, `cmd/coach.go`, `internal/agentreport/build.go`) | no, but the product would refuse `--agent opencode` | validation and text from the registry — A2 |
| `TestSlackLiveProbe_RefusesAProviderWithoutAConnector` (`cmd/slack_live_test.go`), `TestLIVE01_StepNamesFixture` | no (no Slack Live, P5) | none |
| fallback text (`internal/config/ai_routing_test.go`) | no (fallback stays Claude↔Codex, P6) | none |
| `TestSession_Validation` (`internal/automations/sdk_session_test.go`), `TestAMissingAgentFailsWithTheAgentsReason` (`internal/hub/actions/handlers/session_start_test.go`) | no (static table) | none |
| `TestSkillKinds_EveryAgent` (`internal/tuning/tools_skills_test.go`) | yes (tuning imports the module in tests) | `skillKinds["opencode"]` — S6 |
| `TestPolicy02_SharedFixture` + Swift `ManagedPolicyTests` (`internal/policy/testdata/policy_cases.json`) | no until the fixture changes | add `opencode` cases (allowed, denied, mixed) to the shared fixture; both sides pass — L2 |
| `TestPolicyKeys_JSONEqualsDocsFile` (`cmd/policy_keys_test.go`) | yes once the `AllowedAIProviders` effect text names opencode | `-update` regenerates `docs/mdm/keys.json` — L2 |
| `TestBGAI02_HarnessModulesAreBanned`, `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall`, `TestBGAI01_EveryDaemonSpawnSetsOrigin` | no (the hub never imports a module; acpkit spawns happen in CLI processes with origin set) | none |
| `TestLLMUSAGE01_LeavesRecord` (`internal/llmusage/leaves_test.go`) | yes for non-LLM execs (version probe, `auth list`, `models`, `session export`, login-shell PATH) | each listed in `knownNonLLMExec` with its reason, as codex's are — S1, S4, L1; the ACP turn itself records usage (L1). The guard's HTTP check does not cover ACP; the conformance cell "usage recorded per turn" does |
| WATCHMAN-05 `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (`internal/devpack/workbench_watchman_guard_test.go`) | yes: `assertSubcommandOnlyIn` allows only `internal/sessionagent/claude.go`, `internal/harness/codex/session.go`, `internal/devpack/workbench_settings.go`, `cmd/process_role.go` to spell `workbench watchman-guard`, and the OpenCode module's Go file that builds the plugin's hook commands spells it | S2 adds `internal/harness/opencode/plugin.go` to the allow-list (if phase 0 made it "any module's session file", nothing); the assertion is unchanged. Why the contract holds: the guard is installed with the session's other hooks by the session's own launch files (the Codex launch-flag route), arming never writes it, removal goes with the session folder. The inventory text of WATCHMAN-05 gains "OpenCode sessions get it from the per-session plugin's `tool.execute.before`" — this spec's approval is that amendment's owner approval |
| WATCHMAN-01 `TestWATCHMAN01_HardLimitsDeniedWhileArmed` (`docs/inventory/watchman.md`) | no | an `opencode` case (plugin hook denies while armed) if L0-2 proves `tool.execute.before` can refuse; else `TestWatchmanRefusesToArmOpenCodeWithoutDeny` — S2; plus `TestWatchmanRefusesToArmOpenCodeWithoutPlugin` (failure modes) |
| `TestCOACH01_DestinationsAreNeverRepoFiles` (`internal/coach/coach01_test.go`) | no if the neutral destinations of phase-0 Task 8 are used; yes if new destination names | S6 uses the neutral pairs; never a new destination |
| `TestAIBackground_ConsentTextSharedGolden` + Swift `BackgroundAIConsentTests` (`internal/aiconsent/testdata/consent_text.json`) | no | add an `opencode` case to the shared golden — L2 |
| agentlog DB `agent IN ('claude','codex')` (`internal/agentlogdb/migrations/00003`) | no test, but `opencode` inserts fail | dropped by phase-0 Task 8; if it is not, the plan is blocked. A1's own migration only adds the new `agent_log_cursors` table |
| `TestInventoryGuardsResolveGo/Swift` (`internal/inventory/guard_test.go`) | no | new inventory refs must resolve — U2 |
| Swift `AgentKindRegistryTests` (4 tests, `WatchtowerDesktop/Tests/Core/`) | yes today (literal `AgentKind`); after phase-0 Task 10 they compare against the registry and stay green | `AgentSetup` from the row — S1; a literal left by Task 10 blocks the plan |
| Kit `AgentSessionCapabilitiesTests` (`testDecodesGoFixture` literal `["claude","codex"]`, `testPhoneCapsListExactlyTheCapabilityKinds`, `testTheRegistryListIsTheWireAgentsTheKitKnows`, `testEveryFixtureKeyIsDecoded`), `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen` (literal `["claude_code","codex_cli"]`), `testPhoneCapsOfEachBundledRowMatchTheSharedFixture` | yes | add `opencode` / wire value `opencode` to the frozen lists (an addition, the frozen old values stay); new keys only through the decoder — S1 |
| Swift `ProviderCatalogRegistryTests` (2), `AIProviderTests` (2), `ProviderCapabilitiesTests.testDecodesGoFixture` | yes today (literal ids, `fallbackDisplayName` switch, `AIProvider` enum); data after phase-0 Task 10 | none after Task 10 (a literal left by it blocks the plan); `ai_models_capabilities.json` regenerated — L2 |
| Swift `LLMTransportGuardTests` (3) | only if new Swift code compares provider names | U1 stays table-driven; add `opencode` to the scanned names — U1 |
| `OnboardingAgentChoiceTests` (`WatchtowerDesktop/Tests/Core/`) | **yes**: `OnboardingAgentChoice` iterates every agent and a missing status defaults to `.checking`, so with a third agent `isChecking` never clears and `noneInstalled` never holds (`testNoneInstalledDefaultsToClaude`, `testCaptions`, `testPolicyForbidsBoth`, the continue-hint tests) | U1: the model's initial statuses come from the registry list; the test helper gains an `opencode` status argument with default "not installed" so today's cases keep their meaning; caption "Claude Code or Codex CLI" becomes the registry's list. Same check for `OnboardingAgentProbesTests`, `OnboardingAgentPathConfigTests`, `OnboardingAgentCheckTests` |
| `testOnboardingAgentShotsRender` (`WatchtowerDesktop/Tests/DesignShots/`) | no (blank check only), but the OpenCode tile would show "Checking…" | `OnboardingAgentShotFixtures` get `opencode` statuses; new scenes per the mockup list — U1 |

Inventory files whose entries point at the guards above, names unchanged: `docs/inventory/harness.md` (HARNESS-01/02), `llm-transport.md` (LLMTRANSPORT-01), `policy.md` (POLICY-02), `background-ai.md` (BGAI-01..03), `plan-usage.md` (LLMUSAGE-01), `coach.md` (COACH-01). AGENTLOG-01..06 and FEED-01..05 are codex-specific and untouched; the OpenCode importer and reader get their own tests, not edits of those guards.

## adding-a-harness coverage

| adding-a-harness item | After phase 0 | This spec's task |
|---|---|---|
| Session 1 — register the kind | a registry row (agentkind is a view) | S1 |
| Session 2 — the harness module | `internal/harness/opencode`, its line in `internal/harness/all` after `ollama` | S1 |
| Session 3 — capabilities (`agent_capabilities.json`, Kit copy, `phone_caps.json`; `analytics: false` until the importer) | generated by `make gen-agents`; `phone_caps.json` by hand | S1 (rows), A1 (analytics flip) |
| Session 4 — signals (hook specs or pull) | the plugin + `workbench hook --agent opencode` | S2 |
| Session 5 — start (launch, not-found, wire value) | the launch recipe in `agents --json` | S3 |
| Session 6 — schema (`terminal_sessions.kind` CHECK) | CHECK dropped by phase-0 Task 8; writers validate against the registry | S1 checks the validation accepts `opencode`; no migration (CHECK still there = plan blocked) |
| Session 7 — provider of the same id | provider row | L2 |
| Session 8 — contract suite session row | conformance + transporttest | S7 |
| Session 9 — Swift (AgentKind, adapter, Kit wire values, `AgentSetup`) | data from the registry; `AgentSetup` from the row | S1 (row data), U1 (tiles layout) |
| LLM 1 — provider registry, `Subscription` | row + consent copy | L2 |
| LLM 2 — caps row | | L2 |
| LLM 3 — factory + cmd wiring | | L2 |
| LLM 4 — failures classifier | | L1 |
| LLM 5 — policy `AllowedAIProviders` + Swift twin | | L2 |
| LLM 6 — contract suite rows + golden | | L3 |
| LLM 7 — Desktop: `ai models --json`, `AIProvider`, `fallbackDisplayName` | data after phase-0 Task 10 | L2 (Go row), U1 (Swift check) |

If phase 0 leaves any of these as a code edit (not data) that phase 0 promised to make data, the plan is blocked until it does; literals phase 0 never promised to remove (the guard table's per-row fixes) are edited by the named task; the doc itself gets OpenCode's lessons (a plugin as the signal source, export-based feed) in Task U2.

## Promises → tasks → tests

Dependencies: L0 first (parts without sign-in can start at once). S1 needs phase 0. K1–K4 need S1 only for the module id. L1 needs K1–K4 and L0-1/8/9/10. U1 needs S1 and L2.

| Promise | Task | Test |
|---|---|---|
| Unverified facts settled before use; goldens redacted | L0 live captures | goldens + `TestOpenCodeGoldensRedacted` (leak patterns) |
| Module registered, row data, Setup (binary, install, login, auth) | S1 | `TestOpenCodeAuthStatus`, `TestAll_RegistersInDisplayOrder` (opencode after ollama), `TestGenAgentsUpToDate`, `AgentKindRegistryTests.testEveryKindHasSetup` |
| Plugin written per session + per-session config + hook normalisation; status, permission wait, ask guard, Watchman guard; bun in CI | S2 | `TestOpenCodeNormalize*`, `TestOpenCodePluginInstalled`, `TestOpenCodeSessionConfigAtomic`, `TestOpenCodeSessionConfigCleanup`, `TestOpenCodePluginScript` (CI with bun), `TestOpenCodeStaleWithoutPluginEvents`, `TestOpenCodeAskGuardRepromptFails`, WATCHMAN-01 `opencode` case or `TestWatchmanRefusesToArmOpenCodeWithoutDeny`, `TestWatchmanRefusesToArmOpenCodeWithoutPlugin`, `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (allow-list + `plugin.go`), (fallback) `TestOpenCodeGlobalConfigMerge` |
| Launch with brief, app-chosen id, resume, not-found | S3 | `TestOpenCodeLaunchRecipe`, `TestOpenCodeResumeArgv`, conformance not-found + reattach cells |
| Feed facet method + conformance cells; entries, subagents, cursor, single flight, unknown schema | S4 | conformance feed cells, `TestOpenCodeFeedSingleFlight`, `TestOpenCodeFeedCursorResume` |
| Typing into the terminal | S5 | conformance composer cells with the L0-6 profile |
| Coach and skills; one AGENTS.md block per proposal | S6 | `TestCoachSharedInstructionsFileOnce`, coach destination cells |
| Conformance + transport suite session rows | S7 | conformance self-test "undeclared gap fails", `go test ./internal/transporttest -update` golden diff limited to new `opencode` rows |
| Analytics facet methods + conformance cells, `agent_log_cursors` migration, import from the daemon phase after `session.idle`, idempotent, capability flip | A1 | `TestOpenCodeAnalyticsImportIdempotent`, `TestOpenCodeAnalyticsCursorAfterIdle`, `TestOpenCodeAnalyticsGolden`, conformance analytics cells |
| Session report and coach signals over OpenCode rows | A2 | session report golden with an OpenCode session |
| No plan limits; never a fallback peer | Q1 | conformance plan-usage cell `unsupported`, `TestFallbackDefaultPairOnly` with `opencode` registered |
| ACP kit: process, handshake, updates, permissions, reaping | K1–K4 | `TestACPKit*` (crash, hang, grandchild kill, bad protocol, no-gate reject), fake-agent conformance |
| OpenCode as LLM: models, stream, chat, usage (caps `Usage` string), typed failures incl. signed-out `auth`, isolated batch | L1 | conformance LLM cells for `opencode` (incl. "signed out → auth"), `TestOpenCodeClassifyFailure`, `TestOpenCodeIsolatedBatchRefusesTools` |
| Provider row, caps, wiring, policy, consent, `ai models --json` | L2 | `TestLLMTRANSPORT01_*` completeness, policy cases (Go + Swift), `TestAIModels_JSONCarriesCapabilities -update` diff = the new row |
| Transport suite golden | L3 | `TestTransportSuite` golden: Claude/Codex/Ollama rows byte-identical |
| Onboarding grid, Settings pickers, mockups, D4 pixel parity | U1 | `OnboardingAgentChoiceTests` (four agents, preselect Claude when ready, only-OpenCode, policy off, check failed), `DesignShotsTests` onboarding scenes, two-tile scenes pixel-equal, `SystemSettingsWorkbenchPathTests` |
| Docs: feature note, guide pages, adding-a-harness lessons | U2 | `go test ./docs/guide` (size cap), inventory guard |

## Verification

Per task the inner loop (`go test ./internal/harness/opencode ./internal/harness/acpkit`, the touched host packages, `make lint-diff`; Swift `make test-swift FILTER=…` + `make lint-swift` in U1). Every task also runs the guard suites the parent plan names (`./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`, `./internal/harness/...`). The plugin's TypeScript is tested by `TestOpenCodePluginScript`, which runs it under `bun` or `node` when present; CI installs neither today, so **Task S2 adds a `bun` setup step (`oven-sh/setup-bun`, pinned by commit SHA and a pinned bun version) to the `go-test` job of `.github/workflows/ci.yml`**, and sets `WATCHTOWER_REQUIRE_BUN=1` there so the test fails instead of skipping when bun is missing in CI. Locally the test skips with the reason when bun is absent. Full gate once before the track merges into the umbrella.

## Non-goals

- Qwen Code: DEFERRED (not cancelled) — no spec now, revisited on a new owner ask (D1).
- No ACP in workbench sessions (D3); no Slack Live (P5); no OpenCode Go meters (D8); no import of sessions Watchtower did not start; no change to Claude, Codex or Ollama rows, prompts, routing or UI.
- The agy, Copilot and Pi specs reuse `acpkit` (agy, Copilot) and this spec's onboarding grid; they change neither.
