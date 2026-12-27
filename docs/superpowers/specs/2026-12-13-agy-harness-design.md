# Antigravity CLI (`agy`) harness — `internal/harness/agy`

**Target:** #2853 (group #2850). **Date:** 2026-12-13.
**Builds on:** [harness modules design](2026-12-13-harness-modules-design.md) (approved, ask #2497; "the parent spec" below) and its [phase-0 plan](../plans/2026-12-13-harness-modules-phase0.md); the [OpenCode harness spec](2026-12-13-opencode-harness-design.md) (#2852), which builds `internal/harness/acpkit` and the registry-driven onboarding grid this spec reuses; facts from [the harness research](../research/2026-12-13-new-harnesses.md) (agy 1.5.30).
**Checklist followed:** [docs/features/adding-a-harness.md](../../features/adding-a-harness.md) — every item is mapped to a task in "adding-a-harness coverage".
**Mockup:** [docs/design/mockups/harness-agy/](../../design/mockups/harness-agy/README.md) — eight scenes drawn from today's views, real controls only. Scenes 1–5 approved in ask #2547; scene 6 (`onboarding-agy-no-background`) and scene 7 (`onboarding-agy-no-plan`) in ask #2629. Scene 8 (`session-start-prompts`, the row text of P10) is new and is approved with this spec.

**Scope.** Google Antigravity CLI (`agy`) as a module: a workbench session agent (live TUI + Go transcript reader) and an LLM transport for the whole app over ACP through `acpkit`, plus agy's plan limits and analytics. Four separate decisions — session agent, analytics, plan limits, LLM transport — each with its own scope and tasks, plus choosing the harness in Settings and in onboarding. Nothing here changes Claude, Codex, Ollama or OpenCode.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The new harnesses are OpenCode, agy, Copilot CLI and Pi. | ask #2487 |
| D2 | Qwen Code is **deferred, not cancelled**: no spec now; it is revisited on a new owner ask. | ask #2487; owner, conversation 2026-12-13 |
| D3 | Gemini = `agy` (Antigravity CLI), not the `gemini` CLI. | ask #2489; parent spec D6 |
| D4 | ACP is the default protocol for agy's app-wide LLM roles, through the shared `internal/harness/acpkit`. | ask #2489; parent spec D5 |
| D5 | Workbench sessions stay native: live TUI in the terminal + a Go transcript reader; no ACP for a workbench session. | ask #2489; parent spec D9 |
| D6 | The Claude/Codex user experience must not get worse. | ask #2489; parent spec D7 |
| D7 | Harness code lives only in its module, in Go and in Swift. | decisions #125, #126; parent spec D3, D4 |
| D8 | The harnesses must work not only in the workbench: Watchtower as a whole must be able to run on them. | owner, comment #1455 on #2850 |
| D9 | The spec describes the session agent, analytics, plan limits and the LLM transport as separate decisions, follows adding-a-harness.md, and adds choosing the harness in Settings and in onboarding. | owner, conversation 2026-12-13 (brief of this session) |
| D10 | A session in a git worktree of a folder the owner already trusts in agy starts without agy's trust question: Watchtower copies the main folder's trust to the worktree and takes it back when the worktree is gone. A folder whose main folder is not trusted still gets agy's own question. | ask #3225 |
| D11 | A session runs on the model agy itself is set to. Choosing a session's model and effort at launch is separate work for every agent (target #3775): no agent gets either from Watchtower today. | ask #3233 |
| D11 | The shared folder tools for background roles (target #3712) are built first; agy follows on top of them. | ask #3180 |
| D12 | A sign-in that was lost once in the live runs does not block offering agy: a lost sign-in takes the signed-out path. | ask #3166; decision #638 |

**Proposed here, confirmed by the owner in this spec's review** (marked "(P#)" where they appear):

| # | Proposal |
|---|---|
| P1 | No new Settings control. Settings → AI "Preferred provider" and Settings → Workbench "Default Agent" list agy once its registry rows exist; onboarding's AI agent tiles list it in the OpenCode spec's grid. Two existing controls change their content only: the CLI path field in Settings → AI writes `agents.agy.path` (phase-0 Task 10), and the Workbench path field keeps today's behaviour exactly for a Claude or Codex default agent, and for any other default agent shows when Settings → AI shows no path field for it (Task U1; the same rule as the OpenCode spec's U1). |
| P2 | Permission wait (research gap 1): agy reports no permission prompt. Watchtower treats every open tool call (`PreToolUse` seen, its `PostToolUse` not yet) as a possible prompt: an ask answer or a phone line is pasted but its Return is held until every open tool call closes, the way a Claude `needsApproval` holds it today. The tool calls of a subagent count too, also after the parent's `Stop` with `fullyIdle: false`: its permission prompt shows in the same terminal. The status shows "working", never a guessed "waiting for approval". Phone permission answers are off (`permission_wait: false`, as Codex). |
| P3 | Session id (gap 2): agy picks it. The id comes from the `SessionStart` hook's `conversationId` (`app_session_id: false`, as Codex); resume is `agy -r <id>` once it is stored. **Changed by the 1.6.4 capture:** `SessionStart` comes with the first prompt of a new conversation, not at program start, and not at all after `-r`. So the first `PreInvocation` of a run marks the run as `SessionStart` does, and both carry the id; the last conversation seen in the row's terminal is the stored one (the switch rule that `/clear` uses today). An event whose `conversationId` differs from its `rootConversationId` belongs to a subagent: it never changes the row's id, transcript or state, but its tool calls hold the Return (P2). |
| P4 | Isolated batch (gap 3): background roles run `agy acp` under a private config root so the owner's global hooks and MCP servers do not load — `--gemini-dir`/`--app-data-dir` if L0-8 proves them, else `HOME` set to a private folder if L0-8 proves agy's keychain sign-in survives it. If neither holds, agy is offered for interactive roles only (chat, streaming): background roles are refused typed `unsupported`, background AI stays paused (never a silent fallback to another provider), and Settings → AI → Background AI shows the reason (failure-mode row "ACP isolation not proven"); the owner decides in a new round of this spec before Task L1 merges (it narrows D8). **Settled by L0-8 and decision #607:** the two flags work, and every LLM call of ours, the chat too, runs on a private root, one for each agy process; none runs on the owner's normal root. |
| P5 | The workbench launch always passes `--mode accept-edits` (agy's default changed in 1.5.30; `auto` needs the sandbox and a personal account). The owner's own `permissions.allow/ask/deny` still apply. |
| P6 | agy is not a default fallback peer (parent spec P2: the default pair stays Claude ↔ Codex). With `Caps.Quota` true (Decision 3) the owner may add it to `ai.fallback` by hand. |
| P7 | No Slack Live on agy in v1: agy has no first-party Slack connector (`AssistantConnectors: false`, no `SlackLive` facet). |
| P8 | Coach writes `AGENTS.md` (shared with Codex and OpenCode, one block per proposal) and `~/.gemini/GEMINI.md` for the user level; a repo `GEMINI.md` is read for context, never written. |
| P9 | Watchman takes no agy session in v1 and starts none (`Caps.Unguarded: true`, as OpenCode today; the refusal is "Watchman cannot take this agent's sessions yet"). Reason: an agy hook that crashes, times out or prints bad JSON fails open, and agy has no fail-closed setting, so a denied command could run with nobody watching. A failed Claude or Codex guard has the same nature, but there it is a known, accepted path; a new agent does not get it unasked. A later target may lift it with a guard that is proven closed on failure. Changed in round 2: the first draft offered the hand-over. |
| P10 | Until the run's first hook the row says "May be waiting in the terminal" instead of "Running" (short form "Check terminal"). Three things can stop agy before any hook: its folder trust question, its first-run setup, and a session started without a prompt. agy tells us about none of them, so the text does not name one. It is data, not an agy line in Swift: the session capability `start_prompts`, false for every other harness, whose text stays as it is. Mockup: scene 8. |
| P11 | **A resumed session holds lines until its first prompt on the Mac.** `agy -r <id>` reports no hook until somebody submits a prompt in it. Until then Watchtower cannot tell the conversation from a trust question or a sign-in picker, where a Return would pick an answer, so ask answers, phone lines and `send_to_session` lines wait. The owner's first prompt in the terminal frees them. The phone cannot free them. Accepted for v1: a safe wait, not a lost line. Rejected: submitting blindly (the trust question's default is "Yes"), and passing a waiting line as agy's first prompt on resume (the shared launcher refuses a resume with a prompt, for every agent; a line that comes later would still wait). |

**Gemini CLI, for comparison only.** Google's `gemini` CLI stopped serving AI Pro/Ultra and free individual accounts on 2026-06-18; agy replaces it for them. The two share only the `~/.gemini` root and the `GEMINI.md` file name: `gemini` keeps MCP in `settings.json` `mcpServers`, has snake_case hook fields and an app-chosen `--session-id`; agy keeps MCP in `mcp_config.json`, camelCase hook fields and picks its own id. No code is shared and no `gemini` module is planned.

## Starting point and dependency

The umbrella `feature/harness-modules` holds phase-0 Tasks 1, 2, 4 and the research. **This spec's implementation starts after phase-0 Tasks 3, 5–11 and the OpenCode track's `acpkit` (K1–K4) and onboarding grid (U1) are merged into the umbrella.** Its plan's first step re-checks that; a missing piece blocks the plan and is never worked around inside the agy module. The bar is the parent spec's goal 6: agy = a new package, one registration line and its fixtures; zero Swift lines that name it.

Live captures (Task L0) can start at once: they touch no app code.

## What agy gives, per facet

Facts from the research (agy 1.5.30); **unverified** cells are settled by Task L0 before the task that needs them.

| Facet | What agy offers | How the module implements it | Unverified → L0 |
|---|---|---|---|
| Base: `Info` | — | id `agy`, label `agy`, display name "Antigravity", product name "Antigravity CLI", docs URL of Google's agy page, wire agent `agy` | — |
| Base: `Setup` | `agy login [--no-browser]`, `agy login --status` (exit 0 signed in / 1 signed out, verified), `agy logout`; credentials in the macOS keychain; closed binary, license not stated | `Binary`: `agents.agy.path` when it names a file, else PATH and the probe dirs; `InstallRecipe` from L0-11; `LoginArgv` `["login"]`; `AuthStatus`: `login --status` exit 0 → signed in, 1 → signed out, other exit / timeout → unknown; no binary → not installed. Watchtower never reads the keychain item | L0-11 (install/update commands) |
| `SessionAgent` | TUI; `-r/--conversation <id>`, `-c`; `--model`, `--effort none..max`, `--mode`; hooks in `hooks.json` (global `~/.gemini/config/`, project `.agents/`): `SessionStart`, `PreInvocation`, `PostInvocation`, `PreToolUse`, `PostToolUse`, `Stop` (`terminationReason`, `fullyIdle`, `error`); camelCase stdin (`conversationId`, `transcriptPath`, `cwd`, `hookEventName`); no permission event | Launch recipe: fixed `agy --mode accept-edits` (P5) plus `-r <id>` on a resume, through the shared `workbench launch-args` path (`CLILauncher`), which drops the session flag when the id is empty; no model is passed (D11); the brief is delivered per L0-4; hooks call `watchtower workbench hook --agent agy <event>`; `Normalize` maps `SessionStart` and `PreInvocation` → run mark + `agent_session_id` + transcript path, `PreInvocation`/`PreToolUse` → working (a tool call open on `PreToolUse`, a subagent's too), `PostToolUse` → that tool call closed, `Stop` → idle / failed from its fields, still working while `fullyIdle` is false (agy goes on by itself; the ask guard waits for the last `Stop`); an interrupted or declined turn sends no hook, so `Watch` returns a `sessionagent.Puller` that reads it from the transcript (as Codex and Copilot); P2 holds; ask guard via `Stop`; no Watchman guard (P9) | L0-2 (payloads, exit codes, `decision` semantics), L0-4 (brief delivery, resume, update notice), L0-5 (Stop can continue the turn), L0-6 (composer keys) |
| `Feed` | `~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/transcript_full.jsonl` (undocumented schema; the shorter `transcript.jsonl` and SQLite DBs beside it) | `ReadConversation`: tail the JSONL from the stored `transcriptPath` (P3), which every hook of 1.6.4 gives as `transcript_full.jsonl`; the reader takes the path as given and accepts tool arguments as an object (full file) or as strings (short file), map lines to `sessionfeed.Entry`, cursor = byte offset + last line hash; read-only (FEED-01); never the SQLite DBs; an unknown record becomes one "unsupported format" entry | L0-3 (schema, subagent markers, flush timing) |
| `WorkbenchSetup` | MCP `~/.gemini/config/mcp_config.json` and project `.agents/mcp_config.json` (stdio, Streamable HTTP, no SSE, no per-run flag); skills in `.agents/skills` | integrate merges Watchtower's own entries into the folder's `.agents/hooks.json` and `.agents/mcp_config.json` (own entries keyed by command suffix, foreign entries kept — PROJ-04), installs the watchtower-workbench skill into `.agents/skills`, adds the `.git/info/exclude` lines for files it created; nothing global | L0-2 (project files load without a trust prompt), L0-7 (MCP child env inheritance) |
| `Coach` | `GEMINI.md`, `AGENTS.md`, `~/.gemini/GEMINI.md` | `InstructionFiles` = `AGENTS.md`, `GEMINI.md` (read); writes per P8 | — |
| `LLM` | `agy acp` (protocol 1): `loadSession`; prompts image/audio/embedded context; sessions resume/close/load/list/additionalDirectories/fork; MCP http; `_meta.antigravity` tier, `systemPrompt.append`, `autoReview`, `turnUsage`; auth methods oauth-personal, gemini-api-key, agent-platform, terminal-login; config options model / thought_level / mode; `--process-per-session`, `--sandbox` | Over `acpkit` (Decision 4) | L0-1, L0-8, L0-9, L0-10 |
| `PlanUsage` | `agy usage --json`: the buckets the account's tier reports with reset times; Google sign-in only, not on an API key | Decision 3 | L0-12, L0-13 |
| `Analytics` | transcript JSONL per conversation; per-turn `turnUsage` in ACP | Decision 2 | L0-3 |
| `SlackLive` | none | not implemented (P7) | — |

## Decision 1 — Session agent

**Facets grow first.** Phase-0 facets are thin: `Feed` has only `TranscriptDir`, `Analytics` only `AnalyticsRoots`, `Coach` only `InstructionFiles`. The reader, importer and coach writer this spec relies on do not exist as facet methods. S4, A1 and S6 each first extend `harness.Feed` / `harness.Analytics` / `harness.Coach` additively (Claude and Codex modules implement the new methods over their existing code, no behaviour change) and update the conformance suite in the same task; the parent spec's D7 rule (no harness code outside its module) is what they serve.

**Scope.** agy runs in a workbench terminal like Claude Code and Codex: installed / not found, sign-in status, launch with the brief, resume, live status (working / idle / error), the watchtower-workbench MCP and skill per folder, the ask guard, typing into the terminal (send_to_session, ask answers, phone lines), workchat feed and phone chat, coach, multi-folder sessions and sub-sessions. Not in v1: the Watchman hand-over (P9), and choosing the session's model at launch (D11).

**Parity rows (parent spec "Parity contract", workbench half):**

| Row | agy | Same as Claude/Codex? |
|---|---|---|
| install / update / not-found | `Setup` + not-found reason `agent_not_found{kind:"agy"}` | same |
| sign-in status | `login --status` | same |
| launch with brief | `-i <text>`; agy holds it until its own start prompts are answered | same |
| folder trust | agy asks once per exact path, so for every new worktree; Watchtower copies the main folder's trust (D10) | same outcome: no question in a new worktree of a trusted repository |
| app-chosen id + resume | agy's id from the first `SessionStart` or `PreInvocation` (P3); `-r <id>` | same as Codex |
| live status | hooks → working / idle / failed; interrupted (Esc, a declined command) from the transcript, by the session host's turn-end watch | same as Codex and Copilot |
| start prompts | before the run's first hook nothing is submitted and the row says "May be waiting in the terminal" (P10) | the hold is the shared rule; the text is agy's only |
| permission wait | not reported; open tool calls, a subagent's too, hold the Return (P2) | **gap** (owner decision P2); Codex reports `approval`, agy cannot |
| permission answer from the phone | off | gap, like Codex |
| MCP per session | per folder (`.agents/mcp_config.json`), session args through the launch env | same outcome; Claude/Codex pass it per launch |
| ask guard | `Stop` hook sends the turn back (`decision: continue`, captured live) | same |
| Watchman (WATCHMAN-01) | none: `Unguarded` (P9). `PreToolUse` deny works (captured live), but a hook that crashes or times out fails open | **gap** (owner decision P9), like OpenCode today |
| typing into the terminal | composer keys from L0-6 in the row's `session.input` | same |
| workchat + phone chat | transcript tail reader | same |
| subagent markers | per L0-3; absent → declared | same if present |
| session model at launch | agy's own setting; `--model`, `--effort` exist and are not passed (D11) | same: no agent gets one from Watchtower |
| approval mode | `--mode accept-edits` (P5) | Claude/Codex use their own config |
| coach, skills | P8; `.agents/skills` | same |
| multi-folder / sub-sessions | cwd + the brief's folder list | same |

**v1 limits.** No permission-wait state and no phone permission answers (P2); an interrupted turn shows a moment later than with a hook, when the host reads the transcript; hooks per folder, so a folder integrated before agy was installed needs integrate again; no ACP in sessions (D5); a session in a folder that is no worktree of a trusted folder waits behind agy's trust question, and the first agy start on a Mac waits in agy's first-run setup: the Mac's row then says "May be waiting in the terminal" but not which one it is (P10), and the phone shows its usual text; a session resumed without a prompt takes no ask answer, phone line or message until the owner submits a prompt in it on the Mac (P11); **no Watchman at all on agy**: it neither takes nor starts an agy session, so agy work left overnight waits for the owner (P9); trust taken back from a main folder reaches its worktrees at the next agy launch or cleanup, not at once.

**Tasks:** S1 module skeleton, registration, Setup; S2 hooks + per-folder install + `Normalize`, P2 open tool calls, ask guard, the Watchman refusal (P9); S3 launch recipe, resume, folder trust (D10) and the start-prompt text (P10); S4 feed reader; S5 input profile; S6 coach and skills; S7 conformance and transport-suite session rows.

## Decision 2 — Analytics

**Scope.** Agent analytics, the session report and the coach read agy sessions Watchtower started (rows in `terminal_sessions` with kind `agy`): model, tokens (if the transcript carries them, L0-3), tool calls, turn times. Conversations run outside Watchtower are not imported in v1, and neither are the ACP conversations Watchtower's own LLM roles create — the usage ledger already counts those (counting them twice would double every number).

**How.** `Analytics` facet: the importer takes session ids from `terminal_sessions`, reads each transcript from its stored path from the last imported offset, writes agentlog rows (`agent = 'agy'`) keyed by (session, line offset) in one transaction per session. Tokens absent in the transcript → the rows carry none and the report says "tokens not reported by Antigravity". `analytics: true` in the capability row only when the importer lands.

**v1 limits.** Only sessions Watchtower started; no cost (agy reports none); tokens only if the transcript carries them (L0-3); no back-import of agy sessions run before the module landed.

**Tasks:** A1 importer + capability flip; A2 session report and coach signals over agy rows.

## Decision 3 — Plan limits

**Scope.** agy's 5-hour and weekly windows show in the existing plan-usage card and menu-bar line beside Claude's and Codex's, with the same notices (PLANUSAGE-03), when the owner is signed in with a Google account. On an API key `agy usage` has no plan: the card says so, no row is written. In general, an account without a paid plan can work, so a missing plan alone is no failure.

**How.** `PlanUsage` facet: `ReadPlanUsage` runs `agy usage --json` (timeout 10 s, process group killed on timeout) and maps windows to `UsageBucket{ID: "agy:<window>", Label, Used, Limit, ResetsAt}`. The daemon's poller (phase-0 Task 8's generic `plan_usage_status`/`plan_usage_samples` keyed by provider) is the only writer for `provider = 'agy'`. Like PLANUSAGE-01/02 for Claude: Watchtower never reads agy's keychain item or calls Google's usage endpoint, and only parsed numbers and a fixed reason code are stored — the child's stderr and unknown fields never reach the DB or logs. `ClassifyFailure` types agy's quota error with its reset time from captured shapes (L0-13); with both, `Caps.Quota = true` and Settings → AI shows "Saved provider limits" for agy (mockup scene 4). agy stays out of the default fallback pair (P6).

**v1 limits.** Google sign-in only (no plan on an API key); the two windows `agy usage --json` reports, nothing per model; polled, not pushed; agy is never a default fallback peer (P6).

**Tasks:** Q1 reader + parser + the quota branch of `ClassifyFailure` with its goldens; Q2 conformance plan-usage cells, card/menu-bar rows (data after phase-0 Task 9), `Caps.Quota` flip.

## Decision 4 — LLM transport (ACP)

**Scope.** agy serves every app-wide LLM role Claude and Codex serve (D8): batch generation (digests, briefings, triage), streaming, the chat with tools and MCP, the ask guard's light-tier classifier, background AI — when the owner picks it as the preferred provider (on the private root of P4, every role).

**How.** Over the OpenCode track's `acpkit` (K1 process + handshake, K2 updates, K3 permissions to the chat gate / reject without a gate, K4 fake agent). The agy facet (L1):
- argv `agy acp` on the private config root of P4 for every LLM call, chat and background (decision #607), a fresh root for each agy process, removed when its process group is gone; a root that cannot be made or that agy refuses fails the call typed, never repeated on the normal root; one process per chat session (the kit's rule), process-group kill;
- no `authenticate` call when `AuthStatus` says signed in; signed out → typed `auth` failure with "Sign in to Antigravity CLI" (never a browser opened from a background role);
- model, effort and mode through `session/new` config options (`model`, `thought_level`, `mode`); light/strong tiers default to agy's own defaults, owner overrides in Settings; `mode = plan` for batch calls, `accept-edits` for the chat and for a call that reads a folder. Its permission requests go to K3's gate, which answers by itself in v1: yes to `call_mcp_tool` for Watchtower's own server and to a `read_file` of the description of one of its tools; any other tool, server or file ends the run. The owner is not asked per call, because agy reads a tool's description unasked first;
- `Models` = `agy models` parsed (L0-10);
- usage from `_meta.antigravity.turnUsage` read by the module (L0-1); absent → `Caps.LLM.Usage = "none"`;
- `ClassifyFailure` from captured error shapes: auth, rate limit, unknown model, crash → `transport_crashed` (L1). The quota branch and its goldens (with reset) belong to Q1 alone (Decision 3); L1 types an unrecognised quota error as unknown until Q1 lands.

**Parity rows (LLM half):**

| Row | agy |
|---|---|
| model list + effort | `agy models`; `thought_level` |
| streaming text + tool events + MCP tools | ACP updates; MCP stdio (L0-9) and http |
| images / PDFs | images yes; PDFs as embedded context if L0-1 shows it, else declared |
| chat gate per tool call | K3, own server only; no owner card in v1 (`ChatGate` off) |
| sandboxed read-folder | L2 step 1b, decided in ask #3180: the folder is read through Watchtower's own `folder_list`, `folder_search` and `folder_read` (`read_folder: folder_tools`, LLMTRANSPORT-02), not through agy's `mode = plan` or `--sandbox`. Our server decides what may be read; agy runs in its own empty folder, and the tool guard refuses its own reads of the folder's files as in every call |
| isolated batch | P4 |
| warm session, interrupt, mid-turn input | one process per chat; `session/cancel`; mid-turn input declared unsupported unless L0-1 finds it |
| usage ledger | `turnUsage` tokens; cost not reported |
| typed failures | L0-1/L0-13 captures |
| plan limits | Decision 3 |
| consent text and policy allow-list | `Subscription` row "Antigravity CLI with your Google account"; policy id `agy` |

**v1 limits.** Every LLM call only with P4's isolation; after a killed Watchtower the root of its call, prompts included, stays until the next agy call sweeps it; a kept chat whose agy exits between turns keeps its root until its next turn or its Close, because the kit gives no signal for that exit; no owner card per tool call in the chat; no mid-turn input unless L0-1 finds it; no cost in the usage ledger; PDFs only if L0-1 shows embedded context takes them; no Slack Live (P7).

**Tasks:** L1 facet; L2 provider registry row, caps, constructors, cmd wiring, policy (Go + Swift `policy_cases.json`), consent row, `ai models --json` row; L3 transport-suite rows + golden.

## Choosing the harness in Settings and in onboarding

Read from the real views (`OnboardingAgentSection.swift`, `OnboardingAgentChoice.swift`, `ProviderSettings.swift`, `SystemSettings+Workbench.swift`); drawn in the [mockup](../../design/mockups/harness-agy/README.md). No new control (P1).

- **Onboarding, AI agent section.** One tile per harness with both a session and an LLM role, in registry order (Claude, Codex, OpenCode, agy, …), in the OpenCode track's grid. agy's tile: "Antigravity CLI", status dot, today's status lines. The not-installed panel is today's (title "Install Antigravity CLI", steps "Install it in Terminal:" + the module's install command and "Sign in:" + `agy login`, Check again, Other ways to install, Choose the executable…, the auto-check footer). The signed-out panel runs `agy login` in today's sign-in terminal with Stop. The none-installed caption's product list ("Claude Code or Codex CLI") is built from the registry's tiles. Preselection is unchanged: the configured agent, else the first ready in registry order, so an owner with Claude ready lands on Claude (D6). Continue writes `workbench.default_agent` and `ai.provider` = `agy`. Two agy-only states, both from the module's reason and not from a literal in Swift: **no background** (scene 6: the private root is not proven on this Mac) adds the line "Background tasks need another provider" to the ready tile, Continue stays enabled; **no plan** (scene 7: the check refuses the Google account) is today's failed-check state with the module's reason, Continue disabled with today's hint, no sign-in button; picking another ready agent enables Continue.
- **Settings → AI, Preferred provider.** The catalog picker lists "Antigravity" once L2 lands; the model fields' suggestions come from `agy models`; "Antigravity CLI path" writes `agents.agy.path`; Check/Test connection as today; no Reserve section (P6); "Saved provider limits" once `Caps.Quota` (Decision 3).
- **Settings → Workbench, Default Agent.** The registry's session rows; the path field rule of P1 (Task U1). Claude and Codex defaults behave exactly as today (D6); only a default agent other than Claude or Codex gets the new rule.
- **Shots.** Task U1 registers the mockup's scenes in `DesignShotCatalog` and renders them (`make desktop-shots`) into `docs/design/mockups/harness-agy/`, replacing the HTML drawing; the OpenCode track's two-tile pixel-parity check stays green.

## Live capture — Task L0 (first step)

**Needs a signed-in agy: the owner runs `agy login` once with a Google account** (the research machine had agy installed but not signed in; `agy models`, `agy usage --json` and every ACP turn need it). The task files an ask with the full instruction inline and meanwhile does the items that need no sign-in (L0-6, L0-11, the signed-out half of L0-2/L0-4). Every capture is redacted (no ids, emails, paths, tokens, no name of the account's plan — public repo) and committed as a golden under `internal/harness/agy/testdata/` stamped with `agy --version`; findings update this spec's unverified cells before the task that needs them.

| Item | Question | Unblocks |
|---|---|---|
| L0-1 | ACP `session/new` config options; `session/update` payloads incl. `_meta.antigravity.turnUsage`; error shapes (auth, quota, rate limit, unknown model); PDFs; `--sandbox` scope; mid-turn input | L1, L2 |
| L0-2 | hook stdin per event; exit codes; `decision` semantics after 1.5.30 (can `PreToolUse` deny?); project `.agents/hooks.json` loads without a trust prompt | S2 |
| L0-3 | transcript schema, tokens per turn, subagent lines, flush timing (per line or per turn) | S4, A1 |
| L0-4 | initial prompt for the TUI; resume of a closed conversation with `-r`; update notice on start and whether a Return can take it | S3 |
| L0-5 | can a `Stop` hook send the turn back (continue with a reason) | S2 (ask guard) |
| L0-6 | TUI composer: submit, newline, backspace, input while working | S5 |
| L0-7 | does a stdio MCP server started from `.agents/mcp_config.json` inherit the TUI's env | S2 |
| L0-8 | does `--gemini-dir`/`--app-data-dir` (or `HOME` override) give `agy acp` an empty config root while the keychain sign-in still works | L1 (P4) |
| L0-9 | stdio MCP servers passed in ACP `session/new` | L1 |
| L0-10 | `agy models` output format | L1, U1 |
| L0-11 | install and update commands (Google's install page) | S1 |
| L0-12 | `agy usage --json` schema, signed in; output on an API key | Q1 |
| L0-13 | quota-exhausted error text and reset field, TUI and ACP | Q1, L1 |

**Signed-out results (2026-12-14, agy 1.5.30; goldens in `internal/harness/agy/testdata/l0/`).**
- L0-11: install `curl -fsSL https://antigravity.google/cli/install.sh | bash` → `~/.local/bin/agy` (arm64 Mach-O); update `agy update` (a background updater also runs; `agy install` only sets PATH). Settled.
- L0-4 (half): no positional prompt; `-i/--prompt-interactive <text>` starts the TUI with a first prompt (S3 uses it for the brief), `-p` is headless; `-r/--resume <id>`, `-c`; `--effort none|low|medium|high|xhigh|max`; `--mode accept-edits|auto|plan`. Signed out the TUI shows only a login picker: no update notice, no trust dialog. Resume and the update notice signed in: open.
- L0-2/L0-5 (docs + changelog, not run live): hooks from `.agents/hooks.json` and `~/.gemini/config/hooks.json`; camelCase stdin (`conversationId`, `transcriptPath`, `cwd`, `hookEventName`, `toolCall`, `terminationReason`, `fullyIdle`, `continuationActive`); a decision needs exit 0 + JSON on stdout, any non-zero exit / timeout / bad JSON fails open; `PreToolUse` `{"decision":"deny"}` exists; `Stop` `{"decision":"continue","reason":…}` exists, guarded by `continuationActive`. Live payloads and project-hook trust: open.
- L0-8 (half): only `agy acp` takes `--gemini-dir`, `--app-data-dir`, `--cli_dir_name`; they must be relative and resolve under `$HOME` (absolute → "must not be absolute"), so P4's private roots are folders under `$HOME`. Keychain sign-in under it: open.
- L0-1 (half): `initialize` → protocol 1, `loadSession`, sessions resume/close/load/list/additionalDirectories/fork, prompts image/audio/embeddedContext, `mcpCapabilities` **http only**, auth methods oauth-personal / gemini-api-key / agent-platform; `session/new` signed out → JSON-RPC `-32000 "Authentication required"` (the `auth` golden). The http-only MCP flag puts the stdio half of L0-9 at risk: if stdio servers in `session/new` are refused signed in too, the chat's stdio MCP servers on agy become a declared gap and go to the owner before L1.
- L0-10/L0-12 (half): `agy models` and `agy usage --json` signed out → plain-text "Please sign in…", exit 1, no JSON even with `--json` (Q1 maps it to `failed`, never parses it).
**Signed-in results (2026-12-14, agy 1.5.30, signed in with Google; goldens in the same folder).**
- L0-1: `session/new` returns `models` (four `gemini-4-hydrogen-{low,medium,high,xhigh}` ids, current `-high`), `modes` (`default`, `accept-edits`, `auto`, `plan`) and `configOptions` `model` (one value `gemini-4-hydrogen`), `thought_level` (`low|medium|high|xhigh`), `mode`; the reply reports the account's tier in `_meta.antigravity.tier` (`{name, id, upgradeUri}`). A turn streams `session_info_update` (title), `usage_update` with cumulative `_meta.antigravity.turnUsage{inputTokens, outputTokens, cachedReadTokens, cachedWriteTokens, thoughtTokens, totalTokens}`, `tool_call`/`tool_call_update` (`kind` read/execute, `rawInput`, `rawOutput`), `agent_message_chunk`; the `session/prompt` result carries `stopReason` and the same `usage`. Tools in the default mode ask through `session/request_permission` (string request id, options `allow`/`allow_once`, `deny`/`reject_once`). Unknown model on `session/set_config_option` or `session/set_model` → `-32602 "Unknown model ID: <id>"` (L1 maps it to `Model`). Goldens `acp_session_new_signed_in`, `acp_prompt_mcp_turn`, `acp_unknown_model`.
- L0-9: a **stdio** MCP server in `session/new.mcpServers` works although `initialize` advertises only `mcpCapabilities.http`: the child is spawned with the given env, discovered (`server/discover`, `initialize` protocol 2025-11-25) and its tool called as `call_mcp_tool`. agy caches the server's tool schemas under `~/.gemini/antigravity-cli/mcp/<server>/`. The stdio risk in Decision 4 is retired.
- L0-7: the MCP child inherits agy's whole environment plus the entries of `env`; its cwd is the session cwd (golden `mcp_stdio_child`).
- L0-8: `agy acp --gemini-dir <relative> --app-data-dir <relative>` keeps the sign-in (credentials are not in the data dir) and writes config and conversations under `$HOME/<relative>/`; a throwaway `HOME` loses it (`login --status` exit 1). P4's isolated background therefore uses the two relative flags, never a `HOME` override.
- L0-3: the transcript is `~/.gemini/antigravity-cli/brain/<conversationId>/.system_generated/logs/transcript.jsonl` (plus `transcript_full.jsonl` with tool args as objects instead of strings and untruncated content; the hooks of 1.6.4 name this one, and Watchtower reads the one the hook names; and `chunks/…/00000000.jsonl`), one JSON object per step: `step_index`, `source` (`USER_EXPLICIT`/`MODEL`), `type` (`USER_INPUT`, `PLANNER_RESPONSE`, `GENERIC`), `status`, `created_at`, and on `PLANNER_RESPONSE` `model`, `input_tokens` (without cache), `cache_read_tokens`, `output_tokens`, `tool_calls[{name,args}]`, `content`. No thought tokens in the transcript (ACP has them). Written by ACP sessions too. Golden `transcript.golden.jsonl`.
- L0-10: `agy models` → `<id>\t<display name>` lines on stdout, "Fetching available models..." on stderr, exit 0.
- L0-12: `agy usage --json` → `{status, response, command:{name:"usage", data:{description, groups:[{name, description, buckets:[{id, name, window, remaining_fraction, reset_time}]}]}}}`; the buckets depend on the account, so the parser requires no particular window. **The buckets in `usage_json_signed_in.golden.json` and `usage_signed_in.txt` (their number, names, fractions and reset times) are synthetic**; only the structure and the other wording are agy's. `agy login --status` signed in → `Signed in as <email> (Google OAuth).`, exit 0.
- L0-14: a Google account refused for lacking a plan was not met; the no-plan path stays only for the API key (Q1 `no_plan`) and as a defensive mapping of a session/new refusal (L1 `Capability`), with no golden. Q1's `TestAgyPlanUsage_NoPlanAccount` is the declared gap; mockup scene 7 shows a defensive state.
- L0-4 (TUI, signed in): the first TUI start of an install shows a first-run wizard (color scheme, …; `cache/onboarding.json` `onboardingComplete:false`) before any composer, `--settings` does not skip it, and the `-i` brief waits behind it. When it is finished the file says `onboardingComplete: true` and it does not come again. Watchtower does not finish it for the owner and does not read or write the marker: the first session shows it in its terminal, the row says "May be waiting in the terminal" (P10), and the brief goes on after it (S3).
- **Terminal capture, agy 1.6.4, signed in (2026-12-27, ask #3224; goldens in `testdata/l0/tui-1.6.4/`):**
  - L0-2, format: `.agents/hooks.json` is `{"<name>": {"SessionStart": [handler], …, "PreToolUse": [{"matcher": "*", "hooks": [handler]}]}}`, a handler is `{"type": "command", "command", "timeout"}` with seconds; it runs in the folder that holds `hooks.json` and inherits agy's environment. Every event has `conversationId`, `rootConversationId`, `transcriptPath`, `cwd`, `workspacePaths`, `modelName`, `lastUserInput`.
  - Folder trust: agy keeps it in `~/.gemini/antigravity-cli/settings.json`, key `trustedWorkspaces`, a list of exact paths with links resolved. A worktree inside a trusted folder and one beside it are both asked about; "No, exit" ends agy. No flag skips only this question.
  - L0-2, subagents: a subagent sends its own `SessionStart`, `PreInvocation` and tool events with its own `conversationId` and the parent's `rootConversationId`. The parent's `Stop` comes with `fullyIdle: false` while the subagent runs, and agy then goes on by itself with a new `PreInvocation`.
  - L0-2, failed command: `PostToolUse` comes as for a success, with `error` empty; the exit code is only in the transcript.
  - L0-2, order: a plain turn is `SessionStart` (first prompt of a new conversation only) → `PreInvocation` → `PostInvocation` → `Stop`; the invocation pair repeats for each model call. After `-r` there is no `SessionStart`.
  - L0-2, decisions: `PreToolUse` `deny` blocks the call and no `PostToolUse` follows; a hook that exits 2 fails open.
  - L0-2, interrupts: after Esc (in an answer or in a tool) and after "No, cancel" on agy's permission prompt no hook came in the 10 s or more we watched. The transcript records it: a `CANCELED` step, or an `ERROR` step with "user denied permission". `created_at` is the start of the step, in whole seconds.
  - L0-5: `Stop` `{"decision":"continue","reason":…}` starts another model call in the same turn; the next `Stop` has `continuationActive: true`.
  - L0-4: `-r <id>` restores the conversation; an unknown id opens an empty new one without an error. The `-i` brief waits for agy's own start prompts. No update notice was met: the brief is an argument, so a notice could not take its Return.
  - L0-6: `\r` submits; Ctrl-J, Esc + `\r` and a bracketed paste keep newlines; `0x7f` deletes one character; Ctrl-U clears one line at a time; one Ctrl-C does not clear, two quit. A line sent while agy works is queued and runs as its own turn.
  - L0-13 stays a declared gap: a limit is not exhausted on purpose. Until a live capture Q1/L1 classify by the wording found in the 1.5.30 binary and changelog: `RESOURCE_EXHAUSTED`, `429`, "You have exhausted your quota on this model.", "5-hour usage limit reached" (the windows differ by tier, so the parser keeps any `window`).

**Agy's own tools (was the open item "agy reads files by itself"): bounded since L2 step 1a, as far as the runs below show.** agy can finish a tool before it reports it: in the capture `acp_prompt_mcp_turn` it read a tool's description unasked, and the first message about that read already had its result. The tool guard ends such a run but does not prevent the step; what was read or searched for can have gone to Google by then. So Watchtower writes two files into the private root of each `agy acp`, once and before its start:
- `<data folder>/settings.json` (https://antigravity.google/docs/cli/permissions). A call that mounts our MCP server gets `ask: ["read_file(*)"]`: agy asks before each read, and `Decide` lets only the descriptions of our own tools through, and since 2026-12-27 their stored results (a result over about 9 KB, which agy keeps in a file of the root; `model-provider-registry.md`). Any other call (batch, image, a chat without tools) has `read_file(*)` in `deny`. Both deny `write_file(*)`, `command(*)`, `read_url(*)` and `execute_url(*)`. Deny wins over Ask, so with the server neither `read_file` nor `mcp` is in `deny`.
- `<gemini folder>/config/agents/watchtower-text.md`, chosen with `--agent watchtower-text`: the agent has `excludeDefaultComponents: false` and `tools: [read_file]` with our server, `true` and `[]` without. It takes the web search away, which no permission rule covers.
- The tool guard stays the last line. It ends the run at any tool but `call_mcp_tool` of our server, a read of one of its descriptions or stored results, and `list_resources` with exactly `{"ServerName":"watchtower"}` (the reads and the list are hidden from the reader). `read_resource` was not captured, so it ends the run. **Limit:** a step of one of these three tools that comes between two turns is checked by name only, because `acpkit` gives its `Tools` hook nothing else and drops the step; one for another server or file does not end the run there.
- **First live runs of 2026-12-26 (agy 1.5.30, `agy acp`, three processes at once, each on a private root, no rule in effect).** What they showed:
  - `--app-data-dir` resolves under the folder of `--gemini-dir`, not under `$HOME`: with `--gemini-dir R/gemini --app-data-dir R/data` the data folder is `$HOME/R/gemini/R/data`. It is still inside the private root. The descriptions are at `<data folder>/mcp/watchtower/<tool>.json`, and `settings.json` belongs in the same data folder.
  - With no rule in effect, agy read a file **outside** the call's folder as well as one inside it, in the modes `accept-edits` and `plan`, with no permission request. The documented default ("Ask" outside the workspace) did not apply over ACP. `run_command` and `call_mcp_tool` did ask, and a denied command did not run.
  - `read_file` was sent with the key `Path` only, `call_mcp_tool` with `Arguments`, `ServerName`, `ToolName`.
  - They did not answer whether the rules hold: the first run had `settings.json` in the wrong folder, and the second was refused with `Authentication required` before any prompt.
- **Later live runs of 2026-12-26 (agy 1.5.30, signed in).** What they showed:
  - `settings.json` in `<private root>/gemini/data` is read, with `--app-data-dir data`.
  - The ask rule (server mounted, `accept-edits`): a `read_file` inside the call's folder and one outside arrive as `session/request_permission`. Denied, the call fails and no contents come back; the turn can then end `end_turn` with an empty text (golden `acp_ask_rule_denied_read`).
  - The deny rule (`plan`): agy refuses the read by itself, inside and outside, without contents (`acp_deny_rule_read`). With `write_file(*)` and `command(*)` denied no file appeared and the command did not run.
  - **No rule covers `search_web`**: it ran without a request with every documented action denied (`acp_deny_rules_search_web`), and with `toolPermission: "strict"`.
  - With the agent file and no server, `manage_task` is the only tool left; asked to search, the model said it has no such tool. With the server the tools are `read_file`, `call_mcp_tool`, `list_resources`, `read_resource` and `manage_task`; the model reads a description first and sends the right parameters (`acp_agent_file_mcp_turn`). With `excludeDefaultComponents: true` and the server it did not know our tools or guessed parameter names.
  - A tool name in the agent file that agy does not know: every turn ends `end_turn`, without a usage, with the text "⚠ failed to construct executor: …" (`acp_executor_failure`). Watchtower makes it a `Capability` failure.
  - An agent that agy does not find: agy says nothing and runs its default agent, `search_web` included. Nothing in `initialize` or `session/new` tells which agent runs.
  - `list_resources` for our server completed without a permission request (`acp_list_resources`).
  - agy can be silent for long: a one-line turn took 161 s once, and 4 s when repeated.
  - The final files of a call, exactly as Watchtower writes them. With the server: agy asked for the read of the tool's description, the tool got the right parameters, and a read outside the folder was asked for, our client denied it, and it returned nothing. Without the server the model made no tool call at all, also when asked for a file in the folder, so `deny read_file(*)` was not reached there: that rule was seen to refuse reads only in the earlier deny runs (`acp_deny_rule_read`), without this agent file. Asked for a web page, a shell command and a search (and, with the server, a file write), the model made no call and refused or said that it has no such tool. The sign-in was intact after both.
- **Not known.** `read_url(*)` and `execute_url(*)` were never seen to stop a call, because the agent had no such tool to call. A later agy could ignore the agent file without a word; then only the guard is left, and it sees a search when it has started.
- **The sign-in was lost once during these runs; it does not block offering agy (ask #3166).** After the first run (three processes at once, each ended with SIGKILL to its group; one never answered its first prompt and was killed after 60-75 s) `agy login --status` said "not signed in". The cause was not found. The owner's reading is an old sign-in that had expired; a parallel refresh or a kill during one was not ruled out. No remedy is built for it: a lost sign-in takes the signed-out path (typed `auth`, "Sign in to Antigravity CLI", no browser opened).
  - Later runs the same day did not reproduce the loss: `login --status` stayed 0 after three parallel processes ended by closing stdin, after one SIGKILL in a turn, and after two rounds of three parallel SIGKILLs in a turn. These are few runs, and the token was probably not due for a refresh in them. They do not show that kills or parallel processes are safe. If the loss comes back, the first things to try are one agy process at a time across Watchtower and a soft stop before the kill.

A capture that kills a promise (L0-2 says no deny, L0-5 says no continue, L0-8 says no isolation) turns that row into a declared gap and goes back to the owner as a new round of this spec before the affected task starts.

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `AuthStatus` (`login --status`) | binary missing; hangs; exit other than 0/1 | not installed; 5 s timeout → unknown, process group killed; unknown — never "signed in" by guess | `TestAgyAuthStatus` (fake binary per case, cancel through context) |
| Launch | binary missing | not-found card from data; no row created | conformance "not-found" cell |
| Launch | Watchtower closed mid-session | the TUI keeps running in its session host; hooks write through the CLI (no app needed); on reopen the row reattaches | conformance "reattach" cell for `agy` |
| Launch | restart (resume) | `-r {resume_id}` (filled from the stored `agent_session_id`); the feed resumes from the stored offset; no id stored yet (no prompt sent) → a fresh start, the row says so | `TestAgyResumeArgv`, `TestAgyResumeWithoutIDStartsFresh`, `TestAgyFeedCursorResume`, `TestLaunchRecipe_EmptyOptionalPairDropped` |
| Hook command | the owner runs `agy` in a bench folder outside Watchtower (the folder's `.agents/hooks.json` fires for every run) | the hook is a no-op — exit 0, no output, no write — unless `WATCHTOWER_TERMINAL_SESSION_ID` is set in its env | `TestAgyHookNoopOutsideWatchtower` |
| Hook command | `watchtower` binary missing or fails | agy's hook fails; with L0-2's exit codes the turn is never blocked (non-blocking exit used); status goes stale, the existing stale-state rule applies | `TestAgyHookExitNeverBlocks` (golden of the installed command), `TestHookUnknownAgent` |
| Launch | the stored conversation is gone: agy opens an empty new one for an unknown `-r` id, without an error | the stored transcript is checked before the launch; missing → no `-r`, a fresh start, the row says so; removed between the check and the start → the first `PreInvocation` brings the new id and the row moves to it | `TestAgyResumeMissingTranscriptStartsFresh`, `TestAgyRunMovesToTheNewConversation` |
| Launch | agy shows its first-run setup or its trust question: no hook yet | the brief is agy's argument and waits; no ask answer, phone line or `send_to_session` line is submitted before the run's first hook (the shared gate: the Go paths hold the whole line, the Mac's own path at most pastes it and withholds the Return); the row says "May be waiting in the terminal" (P10); the first hook replaces the text and frees the held lines | `TestAgyNothingSubmittedBeforeFirstHook`, Swift `testNoReturnBeforeFirstHook`, `testStartPromptsCaption` |
| Launch | a session is resumed with `-r` and nobody submits a prompt: agy runs, no hook comes (P11) | every line waits, and the row says "May be waiting in the terminal"; the Mac's own path at most pastes and withholds the Return. The first prompt submitted in the terminal brings `PreInvocation`, which frees the lines. A state left by the earlier run does not count as a hook of this one. If the prompt never comes, today's limits apply: a message fails `expired` after `delivery.HeldLifetime` (24 h) and its sender is told, a phone line expires after the hub's `heldLineLifetime`, an ask's answer stays stored and `get_ask` returns it. A Watchtower restart in between changes nothing: no line is sent | `TestAgyResumedHoldsUntilFirstPrompt`, `TestAgyResumedHeldLineExpires`, `TestAgyResumedHoldSurvivesRestart`, Swift `testNoReturnAfterResumeWithoutPrompt` |
| Launch | the owner leaves the setup or the question unanswered, answers "No, exit", or Watchtower restarts meanwhile | nothing is lost or sent: the row keeps the text while the process lives, an exit makes it "Not running", a reopened Watchtower reads the same row and the same live process | `TestAgyStartPromptsSurviveRestart`, `testStartPromptsEndWithTheProcess` |
| Folder trust | the main folder is not trusted, the folder is no git worktree, or its link to the repository does not hold in both directions (a copied folder, a planted `.git` file) | nothing is written; agy asks and the brief waits behind the question | `TestAgyTrustOnlyFromATrustedMain`, `TestAgyTrustForgedWorktreeLink` |
| Folder trust | `settings.json` is missing, not a JSON object, has a `trustedWorkspaces` that is no list of strings, or cannot be written | nothing is written, the launch goes on, agy asks | `TestAgyTrustUnreadableSettings` |
| Folder trust | Watchtower dies between its record and `settings.json` | the record is written first, so an entry of ours is never without a record; a record without an entry is dropped by the next cleanup, or the entry is written by the next launch | `TestAgyTrustCrashBetweenWrites` |
| Folder trust | the worktree is removed while nothing of Watchtower runs | the next agy launch or the next `CleanupFiles` run removes the entry; an entry the owner made is in no record and stays; a folder whose main folder is gone too (a disk not mounted) stays | `TestAgyTrustRemovedWithItsWorktree`, `TestAgyTrustKeepsOwnerEntry`, `TestAgyTrustKeepsUnmounted` |
| Folder trust | the owner takes the trust of the main folder back | the entries Watchtower copied from it go at the next agy launch or `CleanupFiles` run, also while the worktree still exists; agy asks there again. Until that run the worktree stays trusted. Kept on purpose: agy reads the list when it starts, so the check before each launch from Watchtower comes in time for that launch; only an agy the owner starts by hand in that worktree before then sees the old entry, and a watcher on agy's file for that case is not worth its cost | `TestAgyTrustRevokedWithMain` |
| Folder trust | two workspaces, or two launches at once, change the list | one lock and one record for the whole Mac user, because agy's file is one per user; a lock not free in 5 s → nothing is written, agy asks | `TestAgyTrustTwoWorkspaces` |
| Hook events | the owner presses Esc or declines a command: no `PostToolUse`, `PostInvocation` or `Stop` comes | the puller finds the transcript's last step `CANCELED`, or `ERROR` with "user denied permission", and no later step of a new turn → `Interrupt`: idle, the open tool calls of the main conversation closed (a running subagent's stay open), a held Return goes by today's PROJ-12 rules. Its time is the file's modification time, not the step's `created_at` (that is the step's start, older than its `PreToolUse`); any later hook wins | `TestAgyLastTurnInterrupted` (answer, tool, declined, next turn started), `TestAgyInterruptNewerThanItsToolHook`, `TestAgyToolWindowClosedByInterrupt` |
| Hook events | the transcript is unreadable, or agy changes the words of a refusal | the row carries the watch issue as Codex's does; the state stays "working" until the next prompt, `Stop` or exit | `TestAgyLastTurnUnreadable`, `TestAgyLastTurnUnknownErrorIsNoInterrupt` |
| Hook events | a subagent's hooks arrive (`conversationId` ≠ `rootConversationId`) | the row's id, transcript and state do not change; its tool calls open and close under its own conversation id and hold a Return like the parent's | `TestAgyNormalizeSubagentKeepsTheRow`, `TestAgySubagentToolHoldsReturn` |
| Hook events | a subagent waits on a permission prompt, the parent already sent `Stop` with `fullyIdle: false`, or the parent goes on with its own events | the Return stays held: the parent's events close only the parent's calls. No live capture has such a prompt, so the rule rests on the subagent's open `PreToolUse`, which was captured | `TestAgySubagentPromptAfterParentStop`, `TestAgyParentEventKeepsSubagentCall` |
| Hook events | a subagent dies with a tool call open | the Return stays held (the text is in the composer, the owner can press Return); a `Stop` with `fullyIdle: true` or the process exit closes all | `TestAgyFullyIdleStopClosesAll`, `TestAgyToolWindowClosedByExit` |
| Hook events | two tool calls at once in one conversation, one ends | the other still holds: calls are kept by conversation and `stepIdx` | `TestAgyParallelToolCalls` |
| Watchman | the owner, an armed target or Watchman itself picks an agy session | refused with today's words (`ErrUnguarded`, `agent_unguarded`); nothing is armed, no session starts, an armed target does not cover it | `TestWatchmanTakesNoAgySession` |
| Hook events | the parent's `Stop` says `fullyIdle: false` and the subagent then dies or is cancelled, so no later event comes | the row stays "working"; the puller's `Interrupt`, the next prompt or the process exit ends it | `TestAgyStopNotFullyIdleStaysWorking` |
| Hook events | no hook ever arrives (hooks disabled by the owner, agy change) | the row keeps no `agent_session_id`: the feed shows "Waiting for Antigravity…" (no transcript path), status stays "starting" until the existing stale-state rule, analytics imports nothing for it, a restart starts fresh; integrate's status names the missing hook | `TestAgyNoSessionStartFeedWaits`, `TestAgyNoSessionStartResumeFresh`, `TestAgyAnalyticsSkipsRowWithoutID` |
| Hook events | `PostToolUse` lost (agy killed mid-tool, a denied call) | the call closes on the next `PreInvocation`, `PostInvocation`, `Stop` or `SessionStart` of the same conversation, or on the process exit seen by the host; a held Return then goes or is dropped by today's PROJ-12 rules | `TestAgyToolWindowClosedByStop`, `TestAgyToolWindowClosedByExit` |
| P2 hold | answer arrives while a tool call is open | pasted, Return held; sent when no call is open if the gates still pass; the owner typing meanwhile cancels the Return (today's rule) | `TestProj12_AgyAnswerHeldWhileToolOpen` (Go `sessionhost`), Swift twin in `TerminalCenterSubmitTests` |
| Per-folder install | `.agents/hooks.json` or `mcp_config.json` malformed | integrate writes nothing and reports the folder as needing repair; never overwrites | `TestInstallAgy_MalformedFileUntouched` |
| Per-folder install | file tracked in git with the owner's entries | merged (own entries only), foreign entries kept, no exclude line for a tracked file; the diff is shown in the integrate report | `TestProj04_AgyInstallKeepsOwnerHooks` |
| Per-folder install | write fails part-way | temp file + rename per file; hooks file written last, so MCP without hooks is never live without status | `TestInstallAgy_Atomic` |
| Feed | transcript missing, truncated or unknown schema | last good entries kept; one "couldn't read Antigravity's transcript" entry; unknown record → "unsupported format" | conformance feed cells |
| Analytics import | crash part-way | one transaction per session keyed by (session, offset); a re-run skips imported lines | `TestAgyAnalyticsImportIdempotent` |
| Plan usage | `agy usage` hangs, fails, unknown JSON, API-key account | 10 s timeout, group kill; status row gets a fixed reason code (`timeout`, `failed`, `format`, `no_plan`), no child text | `TestAgyPlanUsage_ReasonCodesOnly` (PLANUSAGE-02 analogue), `TestAgyPlanUsage_NoKeychainRead` (static scan, PLANUSAGE-01 analogue) |
| ACP process | crash, hang, parent exit, bad protocol, permission without gate | the kit's behaviour (OpenCode spec): `transport_crashed`; cancel then group kill; group killed with the parent; typed `transport`; rejected | kit `TestACPKit*` + conformance LLM cells for `agy` |
| ACP chat | Watchtower restarts or the `agy acp` process dies between turns | the next turn starts a fresh `session/new` and sends the conversation from Watchtower's chat store as context (the kit's rule); `session/load` of the stored ACP session id is used instead only if L0-1 proves it works across processes | `TestAgyChatResumeAfterRestart` (fake agent killed between turns) |
| ACP | signed out mid-run | typed `auth`, no browser opened, the chat shows "Sign in to Antigravity CLI" | `TestAgyClassifyFailure` (auth golden) |
| ACP isolation not proven (P4 fallback) | `ai.provider = agy` (from onboarding Continue or Settings) and a background role runs | the call is refused typed `unsupported` ("Antigravity can't run background tasks on this Mac"); background AI stays paused with that reason in Settings → AI → Background AI and does **not** fall back to another provider (consent is per provider); chat and streaming are refused the same way ("Antigravity can't run on this Mac", decision #607); onboarding's agy tile says "Background tasks need another provider" | `TestAgyBackgroundRoleRefusedWithoutIsolation`, `TestBackgroundAI_NoSilentFallbackForAgy`, Swift `BackgroundAISettingsTests.testAgyUnavailableReason` |
| ACP private root | the settings or the agent file cannot be written: disk full, a file or a link in its place, its folder gone | refused typed (`isolation_unavailable`), the root is removed, no process starts | `TestAgyIsolatedRootRequired` |
| ACP private root | a chat's process died and the next turn starts another | the new root gets both files before the start | `TestAgyChatResumeAfterRestart`, `TestAgyReadRules` |
| ACP agent file | agy ignores it, without a word, and its default agent searches the web | the guard kills the process group at the first step of the search; the turn fails (`Capability`) without an answer; the query can be out by then | `TestAgyIgnoresTheAgentAndSearches`, `TestAgyLiveTurnsRefused` |
| ACP agent file | agy cannot build the agent and sends "⚠ failed to construct executor: …" as the answer | known by that start of the turn together with the missing usage: `Capability`, the text is shown to no reader, the usage row has no tokens, a chat's next turn has a new process; the same words with a usage, or with more than 4 KB of text, are an answer | `TestAgyExecutorFailureIsNoAnswer`, `TestAgyAnswerThatLooksLikeAnExecutorFailure`, `TestAgyOpeningIsBounded` |
| ACP read | a denied read ends the turn with `end_turn` and no text | the guard's refusal is the failure (`Capability`); after a read it allowed, an empty answer is `InvalidOutput`; never an empty success | `TestAgyLiveTurnsRefused`, `TestAgyAllowedReadWithoutAnAnswer` |
| ACP private root | the call ends in any way: success, failure, cancel, kill | the root of its process is removed after the process group is gone; a removal that fails is logged and does not fail the answer, the next call's sweep takes the root | `TestAgyRootIsRemoved`, `TestAgyFailedRemoval` |
| ACP private root | Watchtower is killed in a call; two calls at once | the kernel drops the hold with the process and the next call removes the root; a held root is never swept, so each process keeps its own | `TestAgySweepsAfterAKilledHost`, `TestAgyChatKeepsItsRoot`, `TestAgyPrivateRoot` |
| ACP private root | the owner's `~/.gemini`, links resolved, is the folder of our private roots, lies in it or contains it | refused typed (`isolation_unavailable`) before a mode is changed or anything is swept; no process starts, the owner's files stay | `TestAgyPrivateRoot`, `TestAgyIsolatedRootRequired` |
| ACP isolation | private root rejected by a new agy version, chat or background | the call fails typed `transport` with the reason; never silently run with the global config | `TestAgyIsolatedRootRequired` |
| Onboarding Continue | the config write fails (disk, lock timeout) | `workbench.default_agent` and `ai.provider` are written in one config write (one lock, one rename): on failure neither changes, the error shows under Continue, Continue stays enabled; if today's path writes them separately U1 makes it one | `OnboardingAgentChoiceTests.testContinueWritesBothKeysOrNeither` |
| Onboarding | `AuthStatus` unknown | "Check failed" + Check again, as today | `OnboardingAgentChoiceTests.agyCheckFailed` |
| Older app meets an `agy` row | Desktop or phone without the module | parent spec P1: "unknown agent agy", never run on Claude | `TestHARNESS02_UnknownIDNeverFallsBack`, `AgentRegistryUnknownTests` (fixtures gain `agy`) |

## Writers of the same data and who wins

| Data | Writers | Rule |
|---|---|---|
| `terminal_sessions` row (`kind`, `agent_session_id`, state) | Go `sessionstart`, Swift `TerminalCenter`, the hook command | parent spec: kind insert-only; `agent_session_id` written by the hook command from `SessionStart` or `PreInvocation` (agy picks it, P3): the first fills it, another root conversation in the same terminal replaces it (`TestAgyRunMovesToTheNewConversation`); state last-event-wins by `agent_state_at` |
| Open tool calls of a run (`terminal_sessions.agent_open_tools`: conversation → `stepIdx` → open time) | the hook command, for the main conversation and each subagent (`PreToolUse` adds its call; `PostToolUse` removes it; `PreInvocation`, `PostInvocation`, `Stop`, `SessionStart` remove that conversation's calls; `Stop` with `fullyIdle: true` removes all), the session host (an `Interrupt` removes the main conversation's calls, the process exit removes all) | each write reads and changes the map in one write transaction, so hooks of two conversations at once lose nothing (`TestAgyOpenToolsConcurrentWriters`); a removal of many takes only calls opened before its event; a call opened before the current process started does not count; an unreadable map holds the Return |
| Folder `.agents/hooks.json`, `.agents/mcp_config.json` | integrate, the owner, agy (if it edits them) | no lock covers these files (the config writer lock guards `config.yaml` only): integrate re-reads the file, writes only its own entries to a temp file and renames it over; before the rename it compares size + mtime with its read and, if they changed, re-reads and merges once more, then gives up with "folder changed while integrating"; foreign entries always kept; a parse error stops it |
| `.agents/skills/watchtower-workbench` | integrate | single writer; bytes equal the Claude copy |
| `~/.gemini/antigravity-cli/settings.json`, key `trustedWorkspaces` | agy (its trust question and settings), the owner, Watchtower (launch and cleanup, only the paths in its own record) | Watchtower's own writers, of every workspace, take turns by one lock file, `agy-trust.lock` in Watchtower's per-user support folder (`config.AppSupportDir`). agy knows no such lock: Watchtower reads, changes only the list, keeps every other key's bytes, compares the file again right before the rename, merges once more if it changed and then gives up (agy asks). A write of agy's between that comparison and the rename is lost, and one that agy makes from an older read can drop our entry (agy asks again) |
| `agy-trust.json` in the same per-user folder (the paths Watchtower added, each with its main folder; one record for all workspaces) | launch and cleanup of Watchtower, any workspace | the same lock; unreadable = no entry is removed and none is added |
| `AGENTS.md` in a repo | the Codex, OpenCode and agy coaches, the owner | one coach writer per path (`internal/coach`), block-marked by proposal id: a proposal applied for one harness is not written again for another; the owner's text outside the markers is never touched |
| `~/.gemini/GEMINI.md` | agy coach (user level), the owner | same block-marker rule |
| agentlog rows for `agy` | the importer only | keyed by (session, offset); idempotent |
| `plan_usage_*` rows with `provider = 'agy'` | the daemon poller only | one writer per provider (parent spec) |
| `settings.json` and `config/agents/watchtower-text.md` in the private root of one `agy acp` | Watchtower, each once, before the start; agy may rewrite them later | each is made new (`O_EXCL`, 0600, through the held root), so a file or link in its place fails the call; Watchtower never writes them again; what agy changes stays in its own root and goes with it |
| LLM usage ledger rows | the agy ACP path | one row per turn |
| `config.yaml` `agents.agy.*`, `ai.provider`, `workbench.default_agent` | Settings, onboarding, `config set` | config writer lock; last write wins |

## Guard and inventory tests touched

Found by grep over `docs/inventory/` and the tests that read the files this spec touches, on the umbrella at e152f6a08. Phase-0 Tasks 7–11 make many lists data-driven; each row says what this spec's task does **if the list is still literal when the task starts**. No assertion is relaxed: every fix adds the `agy` row or regenerates a golden; a guard that must change its meaning goes to the owner first.

**Required imports.** `_ "watchtower/internal/harness/agy"` into `internal/harness/all/all.go` (after `opencode`), into every `register_test.go` that imports the codex module, and into `internal/transporttest/adapters_test.go` and `matrix_test.go` (S1).

| Guard (file) | Breaks with `agy`? | Fix — task |
|---|---|---|
| `TestAll_RegistersInDisplayOrder` (`internal/harness/all/all_test.go`) | no | add `agy` after `opencode` to `displayOrder` — S1 |
| HARNESS-01/02 (`internal/harness/registry_test.go`) | no (fake registries) | none |
| `TestSessionAgent_CapsFixtureMatchesAdapters`, `_AdaptersMatchAgentKindRegistry`, `_PhoneCapsMatchKitFixture` (`internal/sessionagent/adapter_test.go`) | yes | `agy` row via `make gen-agents`, Kit copy, `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json` row — S1 |
| `TestSessionPublishesItsPhoneCaps` (`internal/hub/slices/sources/terminal_session_test.go`) | yes once `phone_caps.json` has the row | add an `agy` session to its ids — S1 |
| `TestLLMTRANSPORT01_SessionHarnessComplete`, `_LLMHarnessComplete` (`internal/transporttest/registry_test.go`) | yes | everything they walk: label, provider row (L2), caps, phone row, kind validation (phase-0 Task 8), launch/not-found/wire/signals (S2, S3), suite rows + golden (S7, L3), importer (A1), hook install (S2); red on the track branch until A1, so A1 lands before the track merges |
| `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters`, `_BaselineOnlyShrinks` (`internal/transporttest/guard_test.go`) | only if module code compares names | `internal/harness/agy` in `adapterDirs`; baseline only shrinks — S1 |
| `TestTransportSuite_*` (`caps_test.go`, `sessions_test.go`, `matrix_test.go`) | yes after new rows | rows + `-update`; golden diff limited to `agy` lines — S7, L3 |
| `TestLLMTRANSPORT01_CapsTableMatchesRegistry`, `_ConstructorsCoverRegistry`, `TestRegistry_SubscriptionRowsComplete`, `TestCapabilities_*`, `TestCaps_*` (`internal/providers/…`) | yes | caps row, constructors, all four `Subscription` fields, want-map rows, `config.KnownAIProvider` — L2 |
| `TestLLMTRANSPORT01_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors` (`cmd/transport_wiring_test.go`) | yes | cmd wiring — L2 |
| `TestDiagnostics_ProviderNamesPinned`, `TestDiagnostics_FormOptions` | yes | provider name + report option + `.github/ISSUE_TEMPLATE/bug_report.yml` — L2 |
| `TestAIModels_JSONShape`, `_JSONCarriesCapabilities` (`cmd/ai_models_test.go`) | yes (row count, Swift fixture byte-equal) | count +1, `-update` regenerates `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json` — L2 |
| `TestConfigSet_DefaultAgentIsValidated`, `TestMCPWorkbenchMode_AgentFlagLabelsComments` | yes (agent list text) | text from the registry — S1 (OpenCode's S1 already makes it data; then none) |
| `TestPolicy02_SharedFixture` + Swift `ManagedPolicyTests` | when the fixture changes | `agy` cases in `internal/policy/testdata/policy_cases.json` — L2 |
| `TestPolicyKeys_JSONEqualsDocsFile` | yes once the effect text names agy | `-update` regenerates `docs/mdm/keys.json` — L2 |
| `TestAIBackground_ConsentTextSharedGolden` + Swift `BackgroundAIConsentTests` | no | add an `agy` case; with P4's "not available" branch, its line too — L2 |
| `TestBGAI02_HarnessModulesAreBanned`, `TestBGAI01_EveryDaemonSpawnSetsOrigin` (`internal/daemon/bgai_spawn_test.go`) | the poller's `agy usage` spawn is a daemon spawn | it sets the origin like Codex's plan-usage read — Q1; no list edit if phase-0 made the list module-wide |
| `TestLLMUSAGE01_LeavesRecord` (`internal/llmusage/leaves_test.go`) | yes for non-LLM execs (`--version`, `login --status`, `models`, `usage --json`) | each in `knownNonLLMExec` with its reason — S1, Q1, L1 |
| PLANUSAGE-01 `TestPlanUsage01_NoClaudeCredentialReader` | no (Claude names only) | agy gets its own scan `TestAgyPlanUsage_NoKeychainRead` — Q1 |
| PLANUSAGE-02 `TestPlanUsage02_ChildOutputNeverPersisted` | no (Claude reader) | agy analogue `TestAgyPlanUsage_ReasonCodesOnly` — Q1 |
| PLANUSAGE-03 `PlanUsageNoticePolicyTests.testPlanUsage03_OneNoticePerWindow` | no (keys are `<kind>\|<limit_key>\|<resets_at>`; agy keys are `agy:<window>`) | a case with an agy bucket — Q2 |
| PROJ-04 `TestProj04_AskGuardReplacesOurEditedPromptAndKeepsOwnerHooks`, `TestInstallCodex_SkillBytesEqualClaudeCopy`, `TestProj04_SkillDirectoryLinkOutsideTheFolderIsRefused` | no (per-harness files) | agy analogues `TestProj04_AgyInstallKeepsOwnerHooks`, `TestInstallAgy_SkillBytesEqualClaudeCopy` — S2 |
| WATCHMAN-05 `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` (`internal/devpack/workbench_watchman_guard_test.go`) | yes if its allow-list of installer files is literal | add `internal/harness/agy/workbench_install.go` (phase-0 made it "any module's installer": then none) — S2. agy's installer writes no Watchman guard (P9) |
| WATCHMAN-01 `TestWATCHMAN01_HardLimitsDeniedWhileArmed` | no: agy is never armed (P9) | none; the refusal gets its own `TestWatchmanTakesNoAgySession` beside the OpenCode case (`internal/watchmangoal/handover_test.go`, `internal/watchmanact/unguarded_test.go`) — S2 |
| Swift `SessionStatePresentationTests` (the "Running" text) | no: the text changes only with `start_prompts` | cases with the capability on, and one that every other harness keeps "Running" — S3 |
| PROJ-07 / PROJ-13 Stop-hook and ask-guard tests (`cmd/workbench_check_test.go`, `cmd/workbench_askguard_modes_test.go`) | no (Claude/Codex payloads) | agy payload cases through the generic handler — S2 |
| PROJ-11 `TestHookCwdTable` (`cmd/workbench_session_state_test.go`) | yes if the table is literal per agent | an `agy` row (camelCase `cwd`) — S2 |
| PROJ-12 `TerminalCenterSubmitTests` (Codex cases), `internal/sessionhost/deliver_test.go` | no | P2 cases added beside Codex's (`TestProj12_AgyAnswerHeldWhileToolOpen` and Swift twin); the PROJ-12 inventory entry gets an "agy" paragraph like Codex's 2026-10-12 one, **owner approval through this spec (P2)** — S2 |
| PROJ-21 `TestIntegrateWorkbenchStatusJSON_PermissionWaitKey`, `TestInstallWorkbenchInstallsThePermissionWaitHook` | no | none: agy installs no permission-wait hook (P2) |
| FEED-01 `TestFeed01_ReaderLeavesTranscriptUntouched` family; FEED-03 `TestSessionFeedJSON_PinnedKeys` | no | `TestFeed01_AgyReaderLeavesTranscriptUntouched`, an agy case in `TestSessionFeed_*` — S4 |
| `TestSkillKinds_EveryAgent` (`internal/tuning/tools_skills_test.go`) | yes | `skillKinds["agy"]` — S6 |
| `TestCOACH01_DestinationsAreNeverRepoFiles` | no with phase-0's neutral destinations | S6 uses them |
| agentlog DB `agent IN ('claude','codex')` (`internal/agentlogdb/migrations/00003`) | `agy` inserts fail if phase-0 Task 8 did not drop it | phase-0 Task 8 drops it (`00004_agent_open.sql`); if not, A1 is blocked, not worked around |
| `slack_live_status.provider IN ('claude','codex')` (`00188_slack_live.sql`) | no (no Slack Live, P7) | none |
| `TestInventoryGuardsResolveGo/Swift` (`internal/inventory/guard_test.go`) | no | new inventory refs resolve — U2 |
| Swift `AgentKindRegistryTests`, Kit `AgentSessionCapabilitiesTests`, `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen` | yes where lists are literal | add `agy` / wire `agy` to frozen lists (additions only) — S1 |
| Swift `ProviderCatalogRegistryTests`, `AIProviderTests`, `ProviderCapabilitiesTests` | literal ids before phase-0 Task 10 | add rows only where Task 10 left a literal — L2 |
| `OnboardingAgentChoiceTests` (+ `…ProbesTests`, `…PathConfigTests`, `…CheckTests`) | after OpenCode's U1 they take statuses from the registry | the helper gains an `agy` status with default "not installed", so today's cases keep their meaning — U1 |
| `SystemSettingsWorkbenchPathTests` (OpenCode U1) | no: P1 is the same rule as OpenCode's U1 | agy cases added: `testAgyDefaultClaudePreferredShowsField`, `testAgyDefaultAgyPreferredHidesField`; today's cases unchanged: `testCodexUnderLocalServerShowsField`, `testClaudeUnderLocalServerHidesField`, `testCodexPreferredHidesField` — U1 |
| `testOnboardingAgentShotsRender` (`WatchtowerDesktop/Tests/DesignShots/`) | no (blank check), but agy would show "Checking…" | fixtures get `agy` statuses; the mockup's scenes — U1 |

Inventory files whose entries point at the guards above, names unchanged: `harness.md`, `llm-transport.md`, `policy.md`, `background-ai.md`, `plan-usage.md`, `coach.md`, `watchman.md`, `session-feed.md`, `workbench.md` (PROJ-12 gains its agy paragraph, approved via P2). AGENTLOG and the Codex FEED guards are untouched; agy's reader and importer get their own tests.

## adding-a-harness coverage

| adding-a-harness item | After phase 0 | Task |
|---|---|---|
| Session 1 — register the kind | registry row | S1 |
| Session 2 — the harness module | `internal/harness/agy`, line in `all` after `opencode` | S1 |
| Session 3 — capabilities (`agent_capabilities.json`, Kit copy, `phone_caps.json`; `analytics: false` until the importer) | `make gen-agents`; `phone_caps.json` by hand; the new key `start_prompts` is written in every row, false for the others (`TestSessionAgent_CapsFixtureMatchesAdapters` demands every key) | S1, S3 (`start_prompts`), A1 (flip) |
| Session 4 — signals (hook specs or pull) | hook specs: `workbench hook --agent agy <event>` in `.agents/hooks.json` | S2 |
| Session 5 — start (launch, not-found, wire value) | launch recipe in `agents --json` | S3 |
| Session 6 — schema (`terminal_sessions.kind` CHECK) | dropped by phase-0 Task 8; S1 checks the validator accepts `agy` | S1, no migration |
| Session 7 — provider of the same id | provider row | L2 |
| Session 8 — contract suite session row | conformance + transporttest | S7 |
| Session 9 — Swift (AgentKind, adapter, Kit wire values, `AgentSetup`) | data from the registry | S1 (row data), U1 |
| LLM 1 — provider registry, `Subscription` | row + consent copy | L2 |
| LLM 2 — caps row | | L2 |
| LLM 3 — factory + cmd wiring | | L2 |
| LLM 4 — failure classifier | | L1 (all but quota), Q1 (quota branch) |
| LLM 5 — policy + Swift twin | | L2 |
| LLM 6 — contract suite rows + golden | | L3 |
| LLM 7 — Desktop `ai models --json`, `AIProvider`, `fallbackDisplayName` | data after phase-0 Task 10 | L2, U1 |

If phase 0 leaves any of these as a code edit, the task does it; Task U2 adds agy's lessons to adding-a-harness.md (a harness that picks its own id and reports no permission prompt; project-file hooks instead of launch flags).

## Promises → tasks → tests

Dependencies: L0 first (sign-in-free items at once). S1 needs phase 0. L1 needs the OpenCode track's K1–K4 and L0-1/8/9/10. Q1 needs L0-12/13 and phase-0 Task 8. U1 needs S1, L2 and the OpenCode track's U1.

| Promise | Task | Test |
|---|---|---|
| Unverified facts settled before use; goldens redacted | L0 | goldens + `TestAgyGoldensRedacted` |
| Module registered; Setup (binary, install, login, auth status) | S1 | `TestAgyAuthStatus`, `TestAll_RegistersInDisplayOrder`, `TestGenAgentsUpToDate`, `AgentKindRegistryTests.testEveryKindHasSetup` |
| Hooks, per-folder install, `Normalize`, P2 open tool calls with the subagents' ones, ask guard | S2 | `TestAgyNormalize*`, `TestAgyToolWindowClosedBy*`, `TestProj12_AgyAnswerHeldWhileToolOpen` (+ Swift twin), `TestProj04_AgyInstallKeepsOwnerHooks`, `TestInstallAgy_*`, `TestAgyHookExitNeverBlocks`, `TestAgyHookNoopOutsideWatchtower`, `TestAgyNoSessionStartFeedWaits`, `TestAgyNoSessionStartResumeFresh`, `TestAgyLastTurn*`, `TestAgyInterruptNewerThanItsToolHook`, `TestAgyRunMovesToTheNewConversation`, `TestAgyNormalizeSubagentKeepsTheRow`, `TestAgySubagentToolHoldsReturn`, `TestAgySubagentPromptAfterParentStop`, `TestAgyParentEventKeepsSubagentCall`, `TestAgyParallelToolCalls`, `TestAgyFullyIdleStopClosesAll`, `TestAgyOpenToolsConcurrentWriters`, `TestAgyStopNotFullyIdleStaysWorking` |
| Watchman neither takes nor starts an agy session (P9) | S2 | `TestWatchmanTakesNoAgySession` |
| Nothing is submitted before the run's first hook; the row says so (P10): first-run setup, trust question | S3 | `TestAgyNothingSubmittedBeforeFirstHook`, `TestAgyStartPromptsSurviveRestart`, Swift `testNoReturnBeforeFirstHook`, `testStartPromptsCaption`, `testStartPromptsEndWithTheProcess` |
| Folder trust copied from the main folder, taken back with the worktree or with the main folder's trust (D10) | S3 | `TestAgyTrustCopied`, `TestAgyTrustOnlyFromATrustedMain`, `TestAgyTrustForgedWorktreeLink`, `TestAgyTrustUnreadableSettings`, `TestAgyTrustCrashBetweenWrites`, `TestAgyTrustSettingsChangedMeanwhile`, `TestAgyTrustRemovedWithItsWorktree`, `TestAgyTrustKeepsOwnerEntry`, `TestAgyTrustKeepsUnmounted`, `TestAgyTrustRevokedWithMain`, `TestAgyTrustTwoWorkspaces` |
| A session resumed without a prompt holds every line until its first prompt, and loses none silently (P11) | S3 | `TestAgyResumedHoldsUntilFirstPrompt`, `TestAgyResumedHeldLineExpires`, `TestAgyResumedHoldSurvivesRestart`, Swift `testNoReturnAfterResumeWithoutPrompt` |
| Launch, resume, not-found, `--mode` | S3 | `TestAgyLaunchRecipe`, `TestAgyResumeArgv`, `TestAgyResumeWithoutIDStartsFresh`, `TestAgyResumeMissingTranscriptStartsFresh`, conformance not-found + reattach, `TestLaunchRecipe_EmptyOptionalPairDropped` (+ Swift launcher twin) |
| Feed: entries, cursor, read-only, unknown schema | S4 | conformance feed cells, `TestAgyFeedCursorResume`, `TestFeed01_AgyReaderLeavesTranscriptUntouched` |
| Typing into the terminal | S5 | conformance composer cells with the L0-6 profile |
| Coach and skills (P8) | S6 | `TestCoachSharedInstructionsFileOnce` with agy, `TestSkillKinds_EveryAgent` |
| Conformance + transport-suite session rows | S7 | conformance self-test, `go test ./internal/transporttest -update` diff = `agy` rows |
| Analytics import of Watchtower sessions only, idempotent | A1 | `TestAgyAnalyticsImportIdempotent`, `TestAgyAnalyticsSkipsACPConversations`, `TestAgyAnalyticsSkipsRowWithoutID`, `TestAgyAnalyticsGolden` |
| Session report and coach over agy rows | A2 | session report golden with an agy session |
| Plan windows, reason codes only, no keychain read, typed quota with reset | Q1 | `TestAgyPlanUsage*`, `TestAgyClassifyFailure` (quota goldens) |
| Card, menu bar, notices, `Caps.Quota` flip, not a default peer | Q2 | conformance plan-usage cells, `testPlanUsage03` agy case, `TestFallbackDefaultPairOnly` with `agy` |
| agy as LLM: models, stream, chat, usage, typed failures, isolated batch (P4) | L1 | conformance LLM cells for `agy`, `TestAgyClassifyFailure`, `TestAgyIsolatedRootRequired`, `TestAgyBatchModeIsPlan`, `TestAgyChatResumeAfterRestart`, `TestAgyBackgroundRoleRefusedWithoutIsolation` |
| Provider row, caps, wiring, policy, consent, `ai models --json` | L2 | `TestLLMTRANSPORT01_*`, policy cases (Go + Swift), `TestAIModels_JSONCarriesCapabilities -update` diff = the new row, `TestBackgroundAI_NoSilentFallbackForAgy`, `BackgroundAISettingsTests.testAgyUnavailableReason` |
| Transport suite golden | L3 | Claude/Codex/Ollama/OpenCode rows byte-identical |
| Onboarding tile and panels, Settings pickers, path-field rule, shots | U1 | `OnboardingAgentChoiceTests` (agy ready, signed out, not installed, check failed; no background `testAgyTileSaysBackgroundNeedsAnotherProvider`; no plan `testAgyNoPlanAccountBlocksContinue`; Claude still preselected; `testContinueWritesBothKeysOrNeither`), `OnboardingGoalsModelTests` agy row, `ProviderSettingsTests.agyPathWritesAgentsKey`, `ProviderSettingsTests.pickerListsAgy`, `ProviderSettingsTests.savedLimitsShownForAgyWithQuota`, `SystemSettingsWorkbenchPathTests` agy cases, `DesignShotsTests` scenes |
| Docs: feature note, guide pages, adding-a-harness lessons, PROJ-12 agy paragraph | U2 | `go test ./docs/guide`, inventory guard |

## Verification

Per task the inner loop: `go test ./internal/harness/agy` and the touched host packages, `make lint-diff`; Swift `make test-swift FILTER=…` + `make lint-swift` in U1. Every task also runs the guard suites the parent plan names (`./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./internal/harness/...`, `./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`). Tests that start a fake `agy` reap its process group in `t.Cleanup`. Full gate once before the track merges into the umbrella.

## Non-goals

- No ACP in workbench sessions (D5); no Slack Live (P7); no import of conversations Watchtower did not start; no `gemini` CLI module; Qwen Code is deferred, not cancelled (D2); no change to Claude, Codex, Ollama or OpenCode rows, prompts, routing or UI.
