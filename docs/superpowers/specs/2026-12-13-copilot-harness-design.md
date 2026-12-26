# GitHub Copilot CLI as a harness module (`copilot`)

**Target:** #2855 (group #2850 "new harnesses"). **Date:** 2026-12-13.
**Builds on:** [harness modules design](2026-12-13-harness-modules-design.md) (approved, ask #2497; "the parent spec") and its [phase-0 plan](../plans/2026-12-13-harness-modules-phase0.md) ("phase-0 Task N"); the [OpenCode harness spec](2026-12-13-opencode-harness-design.md) (#2852), which builds `internal/harness/acpkit` (its Tasks K1–K4) and the registry-driven onboarding grid and Settings path rule (its Task U1); facts from the [new-harnesses research](../research/2026-12-13-new-harnesses.md) (`copilot` 1.0.125). Nothing here overrides them.
**Checklist followed:** [adding a harness](../../features/adding-a-harness.md) — every item is mapped in "adding-a-harness.md coverage".
**Mockup:** [docs/design/mockups/harness-copilot/index.html](../../design/mockups/harness-copilot/index.html) (design review: ask #2541).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | New harnesses are OpenCode, agy, Copilot CLI and Pi. Qwen Code is **deferred, not cancelled**: no spec now; revisit on a new owner ask. | ask #2487; owner: "Qwen Code пока не делаем… отметь как отложенный" |
| D2 | Copilot's app-wide LLM roles go over ACP through the shared `internal/harness/acpkit`. Workbench sessions stay native: the live `copilot` TUI in the terminal plus a Go reader of its transcript. | ask #2489; parent spec D5, D9 |
| D3 | The Claude/Codex user experience must not get worse. | ask #2489 |
| D4 | Copilot code lives only in `internal/harness/copilot`; nothing outside the module and the registry names it. | decisions #125, #126 |
| D5 | Harnesses must work beyond the workbench: Watchtower as a whole must be able to run on Copilot. | owner comment #1455 on #2850 |
| D6 | This spec treats the session agent, analytics, plan limits and the LLM transport as four separate decisions, follows adding-a-harness.md, and adds choosing the harness in Settings and in onboarding. | conversation (owner, 2026-12-13) |

**Proposed in this spec, confirmed by the owner in its review** (marked "(P#)" where used):

| # | Proposal |
|---|---|
| P1 | Four decisions, four task groups, worked in one order: **A (session agent) → D (LLM transport) → B (analytics) → C (plan limits)**. A and D merge into the umbrella **together** (see "adding-a-harness.md coverage", item Session 7: the registry test demands a provider of the same id, and a provider row demands a constructor). B and C each merge alone afterwards; B may be built in a parallel lane once C3 is done, C once C0 and C1 are done. |
| P2 | Copilot hooks are installed as one Watchtower-owned file `~/.copilot/hooks/watchtower.json` (user level), not in the folder: repo `.github/hooks` runs only in a trusted folder, and Watchtower does not edit the owner's trust list. Every hook command is a no-op (exit 0, no output) unless the process was launched by Watchtower (terminal-session env var present), so the owner's own `copilot` runs outside Watchtower are untouched. |
| P3 | Every Copilot hook command always exits 0; a deny or a block is sent only as JSON on stdout. Reason: Copilot denies the tool when a `preToolUse` hook *fails*, so a missing or broken `watchtower` binary must not block every tool call in the owner's Copilot. |
| P4 | Watchtower's Claude hooks that Copilot also runs (Copilot executes the `hooks` key of the folder's `.claude/settings.json`) become no-ops **only on a row whose kind is known and is not `claude`**. No row (the owner's own Claude run), a `claude` row, a busy DB or a failed lookup → the hook runs exactly as today. See "Claude hooks in a Copilot session". |
| P5 | Onboarding shows a harness tile only when that harness has both roles (session agent and LLM transport), because one tile writes both `workbench.default_agent` and `ai.provider` ("Chat, briefings and Workbench run on it"). Settings → Default Agent lists every harness with a session agent; Settings → Preferred provider lists every harness with an LLM role. No new control and no new config key. |
| P6 | Plan limits are read only through the CLI the owner installed (the same rule as PLANUSAGE-01/02): never a token, never Copilot's internal HTTP endpoint. If step 0 finds no CLI read-out of account-wide limits, the `PlanUsage` facet is not implemented, `Caps.Quota` stays false, and limits show only as typed rate-limit failures with their reset text. |
| P7 | Copilot is not a quota-fallback peer by default (parent spec P2 unchanged). |
| P8 | Watchtower never reads `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN` values and never strips them from a child's environment. When a Copilot call fails as signed out and one of those variables is present (presence only), the message names the variable, because Copilot prefers it to the stored login and rejects classic tokens. |
| P9 | Isolated batch: background roles run `copilot --acp` with `COPILOT_HOME` set to a private Watchtower folder (`<workspace>/harness/copilot-home/`), so the owner's `~/.copilot` MCP servers, hooks and instructions do not load — **only if capture 0.6 proves the sign-in survives it** (Copilot keeps the token in the macOS keychain, keyed independently of `COPILOT_HOME`). If it does not, Copilot is offered for interactive roles only (chat, streaming): background roles refuse it with a typed `isolation_unavailable` failure, and Settings → AI → Background AI names Copilot "not available for background tasks". The "refuse" branch narrows D5, so the owner decides it in a new round of this spec before C7 merges. **Widened 2026-12-24 (capture 0.9):** the sign-in survives, and every LLM call, the chat's too, runs in a private home, a fresh one per call. |

## Phase-0 numbering

The parent spec names its workstreams W1–W12; the phase-0 plan numbers its tasks 1–11. This spec uses the plan's numbers. Mapping, once:

| Parent spec | Phase-0 plan / owner | State on the umbrella (862d661f1) |
|---|---|---|
| W1 core | Task 1 | merged |
| W2 Codex module | Task 2 | merged |
| W3 Claude module | Task 3 | merged |
| W4 Ollama module | Task 4 | merged |
| W11 conformance | Task 5 | not yet |
| W5 generic hooks (`workbench hook --agent <id> <event>`) | Task 6 | not yet |
| W6 lists, routing, policy | Task 7 | not yet |
| W7 migrations (open CHECKs, `agentlogdb` 00004, plan-usage tables) | Task 8 | not yet |
| W8 `agents --json`, generated caps | Task 9 | not yet |
| W9 Swift data-driven | Task 10 | not yet |
| W10 strict guard | Task 11 | not yet |
| W12 ACP kit | OpenCode spec K1–K4 | not yet |
| onboarding grid, Settings path rule | OpenCode spec U1 | not yet |

**Starting point.** This spec's implementation starts after phase-0 Tasks 5–11 and OpenCode's K1–K4 and U1 are merged into the umbrella; its plan's first step re-checks that. A missing piece blocks the plan and is never worked around inside the Copilot module (that would add exactly the name branches Task 11 removes). What phase 0 does **not** make generic and Copilot still adds by hand is listed per task (providers row, caps row, transport constructor and wiring, diagnostics report name, tuning skill folders, transporttest rows). Capture C0 can start at once: it touches no app code.

## Step 0 — live capture (task C0, needs `copilot login`)

Everything the research marks unverified is captured on a signed-in `copilot` before the code that depends on it is written. **The owner signs in once with `copilot login`** (browser or device code; a Copilot seat and the org "Copilot CLI" policy are needed); C0 files that as an ask with the full instruction inline and meanwhile does the items that need no sign-in (0.4 signed-out screen, 0.5 signed-out/offline). C0 runs with `COPILOT_HOME` pointed at a throw-away copy only where a capture must not touch the owner's sessions. Captures are reduced to schemas and synthetic samples before they enter the repo: no prompt text, ids, repository names, account names or usage numbers from the live account (public repo hygiene).

| # | Capture | Decides | Feeds |
|---|---|---|---|
| 0.1 | `session-state/<id>/events.jsonl` event types and fields for: user turn, assistant text, tool call/result, permission ask, subagent start/stop, compaction, error, turn end, tokens/credits per turn; partial-line behaviour while a turn is running | Feed reader shape, live status, what analytics can count | C3, C5 |
| 0.2 | Hook stdin for `sessionStart`, `userPromptSubmitted`, `preToolUse`, `postToolUse`, `agentStop`, `subagentStop`, `PermissionRequest`, `Notification`, `ErrorOccurred`; the stdout JSON that makes `agentStop` continue the turn (if any) and that makes `preToolUse` deny | Hook mapping, ask-guard and Watchman-guard support | C2 |
| 0.3 | Whether hooks from the folder's `.claude/settings.json` (and `settings.local.json`) fire in Copilot, in a trusted and an untrusted folder, and which env vars they get | How often P4 fires | C2 |
| 0.4 | TUI keystrokes: newline in the composer, exact backspace, prompt-ready marker, input while a turn runs, keys that answer the permission dialog, what the screen shows when signed out | `ComposerNewline`, `ComposerExactBackspace`, prompt detection, phone caps | C2 |
| 0.5 | Sign-in probe: `copilot sessions list --remote --json` exit code and stderr when signed out, signed in, offline, and its time to answer offline | `AuthStatus` | C1 |
| 0.6 | ACP after `session/new`: `configOptions` (models, modes, `contextTier`), `usage_update` or `_meta` usage per turn, `session/request_permission` shape, quota error shape, signed-out error shape, `interactive` vs automation effect; **and whether a private `COPILOT_HOME` keeps the sign-in** | Transport mapping, usage ledger, typed failures, P9 | C7 |
| 0.7 | `statusLine` command stdin JSON; `/usage` source; `--usage-output-file` shape | Whether `PlanUsage` can exist (P6) | C6 |
| 0.8 | Rate-limit messages in the TUI, in ACP errors and in `-p` | Failure classifier | C7 |

Output: synthetic fixtures under `internal/harness/copilot/testdata/capture-<version>/` plus a short `CAPTURE.md` (version, date, what was found, which proposals it changes), with `TestCopilotGoldensRedacted` (no ids, emails, paths, tokens). A capture that kills a promise (0.2 shows no `agentStop` block or no `preToolUse` deny, 0.6 shows no isolation) turns that row into a declared gap; one that changes a decision goes back to the owner as a new round of this spec before the affected task starts.

## Facet by facet

Phase-0's facets are thin today (`Feed` = `TranscriptDir`, `Analytics` = `AnalyticsRoots`, `Coach` = `InstructionFiles`, `WorkbenchSetup` = `HookConfigPaths`). The phase-0 plan allows a later task to extend a facet: **each Copilot task that needs a new method first adds it to the facet in `internal/harness/facets.go` additively (Claude/Codex implement it with today's behaviour, no assertion change) and adds the matching conformance cell in the same task**, so no facet grows without a cell. Methods expected: `Feed.ReadEntries(path, cursor)` (C3), `Analytics.Import(ctx, session, offset)` (C5), `Coach.SkillFolders()` (C4), `WorkbenchSetup.InstallUser(e Env)`/`RemoveUser(e Env)` (C2); exact signatures are the plan's.

| Facet | What Copilot gives | Module implementation | Decision |
|---|---|---|---|
| `Harness` / `Setup` | `copilot` binary (Homebrew `copilot-cli`, npm `@github/copilot`), `copilot login`, no status command | `Binary` from `agents.copilot.path` or `PATH`; `InstallRecipe` brew + npm lines; `LoginArgv ["login"]`; `AuthStatus` by the 0.5 probe (10 s timeout, process group killed; exit 0 → SignedIn, auth exit → SignedOut, timeout/offline/other → AuthUnknown; stderr is classified, never stored) | A |
| `SessionAgent` | Live TUI, `--session-id <uuid>` (new or resume), `--resume`, `--model`, `--additional-mcp-config @file`, hooks with a Claude-shaped payload, `PermissionRequest`/`Notification` hooks | Launch recipe, hook specs, `Normalize` (Copilot camelCase and Claude-named payloads both decode into `harness.Event`), not-found reason `copilot_not_found`, wire agent `copilot` | A |
| `Feed` | `~/.copilot/session-state/<id>/events.jsonl` (no published schema) | `TranscriptDir` = `$COPILOT_HOME/session-state` (default `~/.copilot`); reader tolerant of unknown events, golden per captured version | A |
| `WorkbenchSetup` | User hook dir `~/.copilot/hooks/`; per-run MCP flag | Writes/removes `~/.copilot/hooks/watchtower.json` (P2); per launch writes the MCP config file passed with `--additional-mcp-config` | A |
| `Coach` | Reads `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.claude/rules`; skills in `.claude/skills`, `~/.copilot/skills` | `InstructionFiles` returns `.github/copilot-instructions.md` and `AGENTS.md` (owner-editable targets for coach proposals); skill folders `.github/skills`, `~/.copilot/skills` | A |
| `Analytics` | Same transcript | Importer from `events.jsonl` into `agentlogdb` (agent `copilot`) | B |
| `PlanUsage` | `/usage` in the TUI; statusLine JSON (unverified); per-run credits file | Only if 0.7 finds a CLI read-out (P6); else not implemented | C |
| `LLM` | `copilot --acp` (stdio), `initialize` verified, `session/new` refused when signed out | acpkit client; `ClassifyFailure` from the 0.6/0.8 messages; usage from 0.6; P9 isolation | D |
| `SlackLive` | No claude.ai/ChatGPT connectors | Not implemented; `Caps.AssistantConnectors=false` | — |

## Decision A — session agent

**Scope:** a workbench session can run on Copilot with the same board, asks, MCP tools, live status, workchat feed and phone chat as Claude/Codex; the only visible difference is the TUI inside the terminal (parent spec D7).

**Launch.** `copilot --session-id <uuid> --additional-mcp-config @<runtime>/copilot-mcp-<session>.json [--model <id>]` in the session folder, with the terminal-session env var Watchtower sets for every kind. The app picks the uuid, so the transcript path is known up front (`app_session_id: true`, `StoresTranscriptPath=true`); restart and resume use `--resume <uuid>`. The brief goes in as the first prompt through the same send path as Claude (prompt detection from 0.4). Approval mode follows the session's setting through `--allow-tool`/`--deny-tool` rules; `--allow-all` is used only where Claude gets `--dangerously-skip-permissions` today.

**Hooks (P2, P3).** `~/.copilot/hooks/watchtower.json` lists, for each event 0.2 confirms, `"<watchtower> workbench hook --agent copilot <event> || true"` (phase-0 Task 6's positional form) with `timeoutSec: 10`. The generic hook command resolves the row from the terminal-session env var; no env var → exit 0 with no output. Mapping: `sessionStart` → state starting; `userPromptSubmitted` → working; `preToolUse` → Watchman guard (deny as `{"permissionDecision":"deny","permissionDecisionReason":…}` on stdout) and ask guard on owner-question tools; `PermissionRequest` → permission wait; `postToolUse`/`postToolUseFailure` → working; `agentStop` → idle, plus the ask-guard stop check; `subagentStart`/`subagentStop` → subagent markers; `Notification` → attention; `sessionEnd` → ended; `ErrorOccurred` → error.

**Ask-guard stop signal.** The stop check sends the turn back with the stdout JSON 0.2 finds for `agentStop` (expected shape `{"decision":"block","reason":"…"}`, Copilot's documented hook output); exit code is never the signal (P3). If 0.2 finds no such output, the module declares the conformance cell `askguard_stop` unsupported in `Caps.Unsupported` with the reason, the stop check only records (like the `soft` mode), and this spec's parity row reads "gap" — that reaches the owner as a new round before C2 merges.

**Claude hooks in a Copilot session (P4).** Copilot runs the `hooks` key of the folder's `.claude/settings.json`, where Watchtower installs its Claude hooks. Without a fix, a Copilot session would fire Claude's session-state, ask-guard and watchman hooks with Claude field names and write Claude state into the Copilot row. Fix, in the one shared entry of the legacy Claude hook commands (phase-0 Task 6's `LegacyHookCommands` path), before any command acts:

| Lookup result | Behaviour |
|---|---|
| no terminal-session env var, or no row for it (the owner's own Claude run, a non-workbench folder) | runs exactly as today |
| row with kind `claude` | runs exactly as today |
| row with a known kind other than `claude` (e.g. `copilot`) | exit 0, no output, no write |
| DB busy past the hook budget, or the lookup fails | runs exactly as today (fail toward today's behaviour, never toward silence on a Claude session) |

The check reads the row by the env var only; it adds no write and no wait beyond the lookup the hook already does. 0.3 measures how often the skip fires; the fix lands regardless. Tests: `TestClaudeHookNoRowRunsAsToday`, `TestClaudeHookClaudeRowRunsAsToday`, `TestClaudeHookLookupFailsRunsAsToday`, `TestClaudeHookNoopOnForeignRow` (C2). Guards that must stay green unchanged for a `claude` row and for no row: `TestHookLegacyCommandAliases` (phase-0 Task 6), PROJ-07 `TestProj07_*` (`cmd/workbench_check_test.go`), PROJ-13 `TestProj13_*` (`cmd/workbench_askguard_modes_test.go`, `workbench_escalate_test.go`), PROJ-11 `TestHookCwdTable` (`cmd/workbench_session_state_test.go`), and the Claude hook goldens.

**Workchat and phone.** The Feed reader turns `events.jsonl` into the same feed items Codex's rollout reader produces; the phone chat and `send_to_session` need nothing harness-specific beyond the adapter (phase-0 Task 10 data-driven).

**Phone caps for a Copilot session row** (`phone_caps.json` row, derived by `SessionCaps.Phone()` from the session caps):

| Phone flag | Session cap it comes from | Copilot value | Source |
|---|---|---|---|
| `input` | `phone_input` | true | typing into the TUI works like Claude's (0.4) |
| `input_while_working` | `phone_input && midturn_input && elicitation` | false | `elicitation` is false (Copilot reports no MCP elicitation form); `midturn_input` set from 0.4 but cannot make this true alone |
| `permission_answer` | `permission_wait` | true only if 0.2 shows `PermissionRequest` fires per prompt **and** 0.4 captures the dialog's answer keys; else false (as Codex) | 0.2 + 0.4 |
| `interrupt` | `permission_wait && elicitation` | false | `elicitation` false |

`PermissionWait` (status "waiting for approval") and `MidturnInput` (Desktop typing while working) are set from the same captures; neither is guessed.

**v1 limits (A).**
- Phone permission answers are off unless 0.2 + 0.4 both hold (table above); then they behave as Claude's.
- Ask guard stop: works only if 0.2 finds a block output for `agentStop`; otherwise declared unsupported, the guard records only, and the owner decides in a new round.
- Copilot sessions started outside Watchtower are not shown, not fed and not imported (P2 makes the hooks no-ops there).
- The phone's Interrupt and input while working stay off (`elicitation` false).

**Tasks.** C1 module skeleton and Setup; C2 session adapter, launch, MCP file, hook file, ask-guard signal, P4 check; C3 Feed reader; C4 registry rows, Coach, tuning folders, guard edits.

## Decision B — analytics

**Scope:** Copilot sessions Watchtower started (rows in `terminal_sessions` with kind `copilot`) appear in agent analytics, the coach and the session report like Codex sessions.

**Design.** An importer in the module takes session ids from `terminal_sessions` and reads each one's own `session-state/<id>/events.jsonl` (the C3 parser, not a second one) into `agentlogdb` under agent `copilot` (phase-0 Task 8's `00004_agent_open` removes the closed CHECK). It does not walk the whole `session-state` folder. Rows are keyed by (session id, line offset); the read offset is committed in the same transaction as the rows. The caps row flips `analytics:true` in the same task, which makes `TestLLMTRANSPORT01_SessionHarnessComplete` require the session-analytics scenario.

**v1 limits (B).**
- Only Watchtower-started sessions; the owner's own Copilot sessions in `~/.copilot/session-state` and the ACP conversations Watchtower's LLM roles create are not imported (the usage ledger already counts the latter; importing both would double every number).
- Tokens and credits: imported only if 0.1 shows them in `events.jsonl`; if absent, the rows carry none and the report says "tokens not reported by Copilot".

**Task.** C5.

## Decision C — plan limits (Copilot AI credits / premium requests)

**Scope:** the plan-limit strip and the quota-aware routing see Copilot's limits, if the CLI exposes them.

**Design (P6).** Copilot bills in AI credits (legacy: premium requests × model multiplier); `/usage` shows Plan, Session and Weekly bars with resets, account-wide. Sources, in order of preference, decided by 0.7:
1. a documented or captured CLI read-out (statusLine JSON carrying quota, or an ACP `configOptions`/`_meta` quota field) — the poller runs it with a pinned argv in a neutral folder, keeps only parsed numbers and a reason code (child output never reaches the DB, logs or errors), and writes buckets `copilot:plan`, `copilot:session`, `copilot:weekly` (`UsageBucket{ID, Label, Used, Limit, ResetsAt}`) into phase-0 Task 8's unified plan-usage tables under provider `copilot`, with the same schedule as Claude/Codex (first poll after 10 s, every 5 min, backoff 5→10→20→30 min) and lockfile `.plan-usage-copilot.lock`;
2. otherwise none: `PlanUsage` is not implemented, `Caps.Quota=false`, and D's classifier still types rate limits with their reset text, so routing and the chat show "rate limited until …".

Per-run credits (`totalNanoAiu`, premium-request cost) go to the LLM usage ledger from D whichever source wins — that is spend, not remaining quota.

**Task.** C6 (runs only after C0 settles 0.7; if the answer is "none", C6 is the classifier-only branch and records that in `CAPTURE.md`).

## Decision D — LLM transport

**Scope:** chat, briefings, digests and every other app-wide AI role can run on Copilot (D5).

**Design.** The module hands acpkit its command (`copilot --acp`), its auth choice (none: a signed-out `session/new` refusal is classified as `signed_out`), its usage hook (0.6), its failure classifier (0.6/0.8) and the private `COPILOT_HOME` of P9, a fresh one for every call of every role. Our MCP server goes in `session/new` (stdio) under a new `watchtower_<random>` name per launch, because a same-named server in a home would replace it and inherit its permission. Flags on every call: `--disable-builtin-mcps`, `--no-auto-update`, `--model` only for a model other than "auto", `--sync-session=off`, `--disallow-temp-dir` (no barrier to count on: `view` read files in the temp folder all the same; the tool list is what keeps files unread), `--deny-tool=shell`, `--deny-tool=write`, `--available-tools=<name>`; with our server also `--allow-tool=<name>`. The child gets a `TMPDIR` in the call's own folder, since Copilot leaves a copy of a sent image there; our server gets the original one back. So our tools run unasked and no built-in is there; our write tools only file a proposal for the owner's card (AGENT-01), as with Claude and Codex. Whatever still asks is refused, and since a refusal ends Copilot's turn, the call fails (`tool_refused`) instead of returning half an answer. The client declares `interactive:false` unless 0.6 shows automation clients are billed or limited differently, in which case the owner is asked before shipping. Model list and effort come from `configOptions` (0.6); the model picker in Settings uses the existing `ai.providers.copilot.models.light|strong` keys. Nothing is hand-written outside the module, because HARNESS-03 allows no new harness name there (corrected 2026-12-24; this section first listed hand-written rows): the module declares its provider row (Kind `cli`, Subscription, ReportName/ReportOption, which the diagnostics report reads) and its capabilities, and `make gen-agents` writes them to `internal/providers/caps/module_rows.json`, which the provider registry and the caps table embed; the module builds its own clients (`llmclient.Builder`), and the transport factory and `cmd/transport_wiring.go` take every module that does ([adding-a-harness.md](../../features/adding-a-harness.md)). The transporttest rows and goldens are test data and stay by hand. Policy allow-list and the Swift catalog come from phase-0 Tasks 7 and 10. Not a fallback peer (P7).

**v1 limits (D).**
- Every LLM call runs only under P9's private `COPILOT_HOME`; without one it is refused (`isolation_unavailable`), never run with the global `~/.copilot` config. The owner's Copilot settings therefore do not reach a call; a call never updates the CLI (`--no-auto-update`), whatever `autoUpdate` or `COPILOT_AUTO_UPDATE` say. Without the flag a call downloaded a 471 MB package. With it the installed version runs, also when the CLI's cache has a newer one.
- A call without tools is ended at a tool step's first status update or at the turn's end, not when Copilot announces the step (acpkit passes no `pending` step on). A step that stays pending ends with the call's deadline.
- With our server mounted, a call whose server never came up fails as an outage (`tools_not_started`), not charged to a queued item. Copilot answers without tools then, mostly without a word, so the server itself creates a file in the call's folder once Copilot finished the MCP handshake (`watchtower mcp --ready-file`), and the call looks for it at the turn's end. That Copilot's notice names our server as unknown ends the call at once. A server that dies after the handshake is not noticed.
- A call without tools passes an allowlist with one name that nothing has. Copilot then has an empty tool list (seen on 1.0.126 and 1.0.129); on a version that differs, such a call fails at its first tool step.
- Every call runs with `COPILOT_MCP_TOOL_CACHE=false`. Without it a chat turn left a new file of about 78 KB with our tool definitions in the CLI's own cache (`~/Library/Caches/copilot/mcp-tools`), because our server's name is new each time. Confirmed live with 1.0.129: with the variable no file appears. Session launches set it too.
- Each launch leaves `inuse.<pid>.hold` and `inuse.<pid>.lock` in the CLI's package folder. Whether the CLI prunes them is not established. A private cache is no remedy: the CLI would unpack 338 MB and start 3 to 4 s later on every call.
- `--model` was refused for all five names tried (capture 0.9), so both tiers stay "auto". A model name the owner types goes to the CLI as it is, and Copilot's refusal, with the name, is the error.
- Mid-turn input: `_session/steering` only if 0.6 shows it on `copilot --acp`; otherwise `Caps.LLM` declares mid-turn input unsupported and a chat line typed during a turn waits for the turn's end (today's behaviour for a provider without it).
- PDFs only as embedded context; no Slack Live.

**Task.** C7.

## Choosing the harness in Settings and onboarding

Drawn from the real views (`OnboardingAgentSection.swift`, `SystemSettings+Workbench.swift`, `ProviderSettings.swift`) and their committed shots; see the mockup. No new control is added.

- **Onboarding, Goals step, "AI agent" section.** The tiles come from the registry rows with both roles (P5), in registry order, in the two-column grid **built by OpenCode's U1** (this spec adds no layout). Status lines, the setup panel (install steps, "Check again", sign-in terminal, "Choose the executable…") and their copy come from the row's `setup`/`copy` data (phase-0 Tasks 9/10), so Copilot needs no Swift branch. The section's subtitle "Chat, briefings and Workbench run on it" and the save order (`workbench.default_agent`, then `ai.provider` last) stay. "Choose the executable…" writes `agents.copilot.path`. Preselection is unchanged: the configured agent, else the first ready in registry order, so an owner with Claude ready lands on Claude (D3).
- **Settings → System → AI → Preferred provider.** Already data-driven from `ai models --json`; Copilot appears after C7. The CLI path field ("Copilot CLI path") writes `agents.copilot.path` (phase-0 Task 10 made it per id). No Reserve section for Copilot by default (P7).
- **Settings → System → Workbench → Default Agent.** The menu lists every harness with a session agent (phase-0 Task 10 replaced `AgentKind.allCases`); Copilot appears once C4's rows exist. The path field below it follows the rule of OpenCode's/agy's U1: it shows only when Settings → AI shows no path field for the default agent, i.e. for a default agent other than the preferred provider; for Claude and Codex the result is today's.
- **New session / Work on It menus.** `AgentChoicePresentation` lists harnesses from the registry with the row's not-installed hint (phase-0 Task 10).

Copilot-specific work here is only C8: Copilot statuses in `OnboardingAgentShotFixtures`, shot scenes for the four mockup scenes (`DesignShotCatalog`, light and dark), and Copilot cases in the Swift tests below. Because A and D merge together (P1), Copilot always has both roles when it is registered; the "both roles" filter itself is OpenCode U1's and is tested there with a fake LLM-less row.

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Setup | `AuthStatus` probe times out or machine offline | 10 s timeout, process group killed → AuthUnknown; onboarding/settings show "Check failed" + Check again, never "signed in" by guess | `TestCopilotAuthStatusProbe` (fake binary: exit 0, auth exit, other exit, hang) (C1); `OnboardingAgentChoiceTests.copilotCheckFailed` (C8) |
| Launch | `copilot` not found | Not-found card with reason `copilot_not_found` and the install recipe; no row and no file created | `TestCopilotLaunchNotFound` (C2), `TestPerSessionAgentMissingLeavesNoRow` (C8) |
| Launch | `copilot` goes between the lookup and the launch, or a launch file cannot be written | The start is refused and the row carries the error; Restart makes the files again | `TestForSessionFailureIsRecorded`, `TestLaunchArgs_PerSessionAgentFailures` (C8) |
| Launch | The hook file cannot be written, or its name holds a file of the owner or another tool | That file stays as it is; the session starts without Watchtower's hooks and its start notice says so; the next launch that installs them takes only that sentence out | `TestForSessionForeignHookFileIsANotice`, `TestWithHookNotice` (C8) |
| Launch | The login shell prints other text, says nothing or hangs | Only the text between our marks is read; without it the hooks go to `~/.copilot` and nothing is pinned or recorded; a hang costs one timeout, before any lock, and a cancelled start ends it | `TestLoginShellHome_ProfileThatPrints`, `TestCopilotLoginHomeOfANoisyProfile`, `TestPlanLaunchHungLoginShell`, `TestPlanLaunchCancelled` (C8) |
| Launch | `COPILOT_HOME` changed since the session's last launch | The session goes back to the home its MCP file records, unless it was seen in the new one (the table in the plan's third-round notes) | `TestCopilotRecordRules` (C8) |
| Launch | The session's home, or a home the owner chose, is not there (a disk not mounted) | We never create it: the session starts without Watchtower's hooks, its start notice says so, and the record stays. A session whose row knows a run (the run's mark or a stored transcript path) is resumed, and Copilot says that it is lost. One without either starts anew, and from its second launch on the notice says that an earlier conversation could not be checked for. Not covered: a session whose hooks never ran | `TestCopilotRecordRules`, `TestCopilotRecordRulesWithTheRow`, `TestLaunchArgs_NeverRanAsksTheRow`, `TestLaunchArgs_PerSessionAgentWritesItsFiles` (C8) |
| Launch | One session starts another | The new one does not take the first one's `COPILOT_HOME` for the owner's choice | `TestCopilotPinStaysInItsSession`, `TestCopilotLoginHomeIsNotThisProcesss` (C8) |
| Launch | The Desktop ends a `launch-args` call that hangs on a login shell | SIGTERM ends it for every agent | `TestLaunchArgs_SIGTERMEndsAHungLookup` (C8) |
| Session | The record of its home is missing or broken | Readers look in this process's home, as before | `TestCopilotReadersFindTheSessionsHome`, `TestSessionProbe_CopilotLaunchHome` (C8) |
| Launch | The session host cannot be reached | The row stays with its error; its files stay with the row, and the next launch writes them again | `TestPerSessionAgentHostDown` (C8) |
| Launch | The watchtower binary was moved (an app update, a developer build) | The hook file names the CLI store's copy (`<app support>/bin/watchtower`), else the running binary; the session's MCP file names the binary that launches; every start and resume makes them right again | `TestStableCLIPath`, `TestSessionLaunchHostMCPEntry` (C8) |
| Launch | Signed out | TUI shows its login line; status probe reports SignedOut; onboarding/settings show "Installed · not signed in" | `TestCopilotAuthStatusProbe` (C1) |
| Launch | Classic `GITHUB_TOKEN` in env overrides login | Auth failure message names the variable (P8) | `TestCopilotSignedOutNamesTokenVar` (C7) |
| Launch | Per-launch MCP config write fails part-way | Temp file + rename; on failure the launch is refused with the error, no session started (never a session without its MCP); the temp file is removed | `TestCopilotMCPConfigAtomicWrite` with injected rename failure (C2) |
| Session | Deleted, or ended | Its `copilot-mcp-<session>.json` is removed with the row; a file whose session no row names, now or as an earlier conversation, is removed by `workbench cleanup --apply` and by the daemon's cleanup pass (which covers a row the Desktop deleted); if the rows cannot be read, nothing is removed | `TestCopilotMCPConfigRemovedOnDelete`, `TestCopilotMCPConfigOrphanCleanup` (C2), `TestCleanupCmd_LaunchFiles`, `TestLaunchFilesPass` (C8) |
| Session | Host closes (app quits) mid-turn | TUI keeps running in its terminal like Claude; hooks keep writing the row through the CLI; on relaunch the row is re-attached by session id | `TestCopilotSessionReattachBySessionID` (C2) |
| Session | Restart / resume | `--resume <uuid>` with the MCP file written again; the feed reader continues from its stored offset | `TestCopilotResumeArgv`, `TestCopilotFeedResumeOffset` (C2, C3), `TestPerSessionAgentStartsAndResumes` (C8) |
| Hook | `watchtower` binary missing or crashes | `|| true` + exit 0: Copilot allows the tool (P3); no row update | `TestCopilotHookCommandAlwaysExitsZero` (renders the hook file and runs it with a missing binary) (C2) |
| Hook | Not launched by Watchtower (no env var) | No-op, exit 0, no output | `TestCopilotHookNoopOutsideWatchtower` (C2) |
| Hook | DB write lock busy past the hook budget | Exit 0 allow; counted by lockmetrics; state catches up on the next event | `TestCopilotHookBusyAllows` (C2) |
| Hook | `agentStop` cannot block (0.2) | Ask guard records only; cell declared unsupported | `TestCopilotAskGuardStopSignal` (golden of the stdout JSON) or conformance `askguard_stop` declared (C2) |
| Hook | Claude hook from `.claude/settings.json` fires | Copilot row → no-op; no row / `claude` row / lookup fails → today's behaviour (P4) | `TestClaudeHookNoopOnForeignRow`, `TestClaudeHookNoRowRunsAsToday`, `TestClaudeHookClaudeRowRunsAsToday`, `TestClaudeHookLookupFailsRunsAsToday` (C2) |
| Hook file | Write fails part-way | Temp file + rename; old file stays intact | `TestCopilotHookFileAtomicWrite` with injected rename failure (C2) |
| Hook file | Watchtower uninstalled | File stays but every command is `|| true`, so Copilot is unaffected; `integrate remove` and `integrate user-setup --agent copilot --remove` take it out (the next Copilot start writes it again) | `TestCopilotHookCommandAlwaysExitsZero` + `TestCopilotRemoveHookFile` (C2), `TestIntegrateUserSetup` (C8) |
| Feed | Last line partial while a turn runs | Reader stops at the last newline, re-reads from there | `TestCopilotFeedPartialLine` (C3) |
| Feed | Unknown event type (Copilot auto-updated) | Skipped, counted, version recorded; golden fails only on known types changing | `TestCopilotFeedUnknownEventSkipped` (C3) |
| Feed | Transcript missing | Empty feed with a reason, no crash | `TestCopilotFeedMissingFile` (C3) |
| Analytics | Crash part-way through an import | Rows and offset in one transaction; re-run imports nothing twice | `TestCopilotImportIdempotent` (C5) |
| Plan usage | Read-out fails or unparseable | Backoff, reason code stored, child output discarded | `TestCopilotPlanUsageBackoff`, `TestCopilotPlanUsageNoChildOutputStored` (C6) |
| LLM | Child dies mid-turn | acpkit `transport_crashed`; next call starts a new `session/new` | acpkit fake-agent scenario `crash` with the Copilot row (C7) |
| LLM | Watchtower is killed mid-turn | The call's home, prompt included, stays until the next Copilot call in the workspace, which removes it | `TestCopilotSweepsAfterAKilledProcess` (C7) |
| Session | The first launch failed, or ended with no prompt; the owner reopens the row | No events file, no run's mark and no stored transcript path: it starts with `--session-id` again | `TestCopilotNeverRan`, `TestCopilotRecordRules`, `TestPerSessionAgentThatNeverRanStartsAnew` (C8) |
| Session | A session that ran is not in its home any more (home lost, or made again empty) | The run's mark (its first prompt) or the transcript path that Stop stored keeps `--resume`: Copilot's error and Start fresh, never a silent empty conversation. Not covered: a session whose hooks never ran | `TestLaunchArgs_NeverRanAsksTheRow`, `TestCopilotStopStoresTheTranscriptPath`, `TestPerSessionAgentTheRowsMarkResumes`, `TestPerSessionAgentThatNeverRanStartsAnew` (C8) |
| Session | Watchman is armed on a Copilot session whose hook file is missing or foreign | The arming warns and names `integrate user-setup` | `TestWatchmanArm_WarnsWhenTheUserHookFileIsNotOurs` (C8) |
| LLM | Host closes | Context cancel kills the process group | acpkit reaping test with the Copilot row (C7) |
| LLM | Signed out mid-run (token revoked, seat removed) | Typed `auth` failure, no browser opened from a background role; the chat shows "Sign in to Copilot CLI" (+ P8 variable name) | `TestCopilotClassifyFailure` auth golden (C7) |
| LLM | Rate limited | Typed quota failure with reset text | `TestCopilotClassifyRateLimit` over all 0.8 messages (C7) |
| LLM | Private `COPILOT_HOME` loses the sign-in or is rejected by a new version (P9) | The call fails typed `isolation_unavailable`; never retried with the global config; the background work is held as in an outage | `TestCopilotIsolatedHomeRequired` (C7) |
| LLM | The private folder resolves to, holds or lies in the owner's Copilot home | The call is refused before anything is created or swept | `TestCopilotRefusesAHomeOfTheOwner` (C7) |
| LLM | Copilot asks for a permission, or uses a tool in a call without tools | The request is refused; the call fails typed (`tool_refused`) with a text for the owner | `TestCopilotRefusedPermissionIsNoAnswer`, `TestCopilotToolInAToolFreeCallFailsIt` (C7) |
| LLM | The model name in Settings is not one Copilot has | Typed `model` failure that names the model | `TestCopilotUnknownModelIsNamed` (C7) |
| Picker | Save fails after `workbench.default_agent` | Today's save-error banner; `ai.provider` not written (it is last) | existing `onboarding-agent-save-error` shot + `OnboardingGoalsModelTests` row for a copilot pick (C8) |
| Picker | Settings save of Default Agent = Copilot while Copilot is signed out or its binary is gone | Saved as today (Settings does not gate on status, same as Claude/Codex); the next session launch shows the not-found card or the TUI's login line; the picker row shows the not-installed hint | `SystemSettingsWorkbenchTests.testDefaultAgentCopilotSavedWhenNotInstalled` (C8) |
| Older app meets a `copilot` row | Desktop or phone without the module | parent spec P1: "unknown agent copilot", never run on Claude | `TestHARNESS02_UnknownIDNeverFallsBack`, `AgentRegistryUnknownTests` (fixtures gain `copilot`) (C4) |

## Writers of the same data and who wins

| Data | Writers | Who wins |
|---|---|---|
| `terminal_sessions` row of a Copilot session | launcher (create), Copilot hook handler (state), Claude legacy hooks (must not) | Hook handler is the only state writer after create; Claude hooks no-op on the row (P4); hook events apply in arrival order like Claude's |
| `~/.copilot/hooks/watchtower.json` | every Copilot start and resume (Go's `sessionstart`; `workbench launch-args` for the Desktop), `integrate user-setup`; removed by `integrate remove` and `user-setup --remove` | Content is deterministic from the CLI path, and every writer names the CLI store's copy; an absent file is published with a hard link, so a file already there wins and is judged again; a rename replaces only a file that is ours. A removal during a start: the last one wins, and the next start writes the file again. Other files in `~/.copilot/hooks/` are never touched. A removal also visits each home the launch files of the workspace name |
| Per-session MCP config file, `<workspace>/harness/launch/copilot-mcp-<session>.json` | the launches of that session (Go's `sessionstart`, or `workbench launch-args` for the Desktop); `workbench cleanup --apply` and the daemon's pass (remove) | File named by session id. Two launches of one row write it whole for the same session: the last rename wins, and the host keeps one run. Removed only when no row names the session, nor its ledger of earlier conversations: the folder is listed before the rows are read, so a file made meanwhile is not in the list. The row must exist before the file is made. The file also records the session's Copilot home; a launch reads the old record before it writes, and of two launches at once the last rename's home is the one readers use |
| Private `COPILOT_HOME` of a call (P9) | the one Copilot process of the call; Watchtower, which only creates and removes the folder | One folder per call, under `<workspace>/harness/copilot-home/`; Watchtower never copies the owner's `~/.copilot` into it. The call holds a flock on it and removes it after its process group is gone; another call removes only a folder nobody holds, so a live call always wins |
| `workbench.default_agent`, `ai.provider`, `agents.copilot.path` | onboarding save, Settings save bar, `watchtower config set` | Last write wins under the config writer lock (today's ConfigService behaviour); onboarding writes `ai.provider` last |
| Copilot plan-usage rows | plan-usage poller under `.plan-usage-copilot.lock` | One writer at a time; a second process skips the round |
| `llm_calls` rows for Copilot | each transport call | Append-only, no race |
| `agentlogdb` Copilot rows | importer under the existing importer lock | Idempotent by (session id, offset) |
| `~/.copilot/session-state/**` | Copilot only | Watchtower reads, never writes |

## Guard tests touched

Grepped `docs/inventory/` and the tests that read the files Copilot touches, on the umbrella at 862d661f1. Phase-0 Tasks 5–11 make many lists data-driven; each row says what this spec's task does **if the list is still literal when the task starts**. No assertion is relaxed: every fix adds the `copilot` row or regenerates a golden; a guard that must change its meaning goes to the owner first.

**Required imports.** `_ "watchtower/internal/harness/copilot"` into `internal/harness/all/all.go` (after OpenCode and agy, in the parent spec's order), into every `register_test.go` that imports the codex module, and into `internal/transporttest/adapters_test.go` and `matrix_test.go` (C1).

| Guard (file) | Breaks with `copilot`? | Fix — task |
|---|---|---|
| `TestAll_RegistersInDisplayOrder` (`internal/harness/all/all_test.go`) | no | add `copilot` to `displayOrder` — C1 |
| `TestSessionAgent_CapsFixtureMatchesAdapters`, `_AdaptersMatchAgentKindRegistry`, `_PhoneCapsMatchKitFixture` (`sessionagent/adapter_test.go`) | yes until the rows exist | `copilot` row via `make gen-agents`, Kit copy, `phone_caps.json` row per the phone caps table — C4 |
| `TestSessionPublishesItsPhoneCaps` (`internal/hub/slices/sources/terminal_session_test.go`) | yes once `phone_caps.json` has the row | add a `copilot` session to its ids — C4 |
| `TestLLMTRANSPORT01_SessionHarnessComplete` (`transporttest/registry_test.go`) | yes: needs provider of the same id, caps, phone row, launch/not-found/wire, suite row + golden, hook install | C4 adds the session rows; the provider row comes in C7, so the test is red on the track branch until C7 and the track merges A+D together (P1) — C4, C7 |
| `TestLLMTRANSPORT01_LLMHarnessComplete`, `TestLLMTRANSPORT01_CapsTableMatchesRegistry`, `TestRegistry_SubscriptionRowsComplete`, `TestLLMTRANSPORT01_ConstructorsCoverRegistry`, `TestLLMTRANSPORT01_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors` | yes | provider row, caps, all four `Subscription` fields, constructors, cmd wiring — C7 |
| `TestCapabilities_TableMatchesSpec`, `_OneProviderSet`, `_JSONKeysPinned`, `TestCaps_ChatGateOnlyClaude`, `TestCaps_ConnectColumn` (`providers/capabilities_test.go`) + `config.KnownAIProvider` (`cmd/config.go`, `providers/policy.go`) | yes (want-maps per id) | `copilot` want-map rows (chat gate false, connect column per caps); `KnownAIProvider` from the registry or a `copilot` entry — C7 |
| `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters`, `_BaselineOnlyShrinks` (`transporttest/guard_test.go`) | only if module code compares names | `adapterDirs` is `internal/harness/*` since phase-0 Task 2 (owner-approved); retired in Task 11 — none |
| `TestTransportSuite_*` (`caps_test.go`, `sessions_test.go`, `matrix_test.go`) | yes after new rows | rows + `-update`; golden diff limited to `copilot` lines — C4, C7 |
| `TestAIModels_JSONShape`, `_JSONCarriesCapabilities` (`cmd/ai_models_test.go`, `require.Len(parsed.Providers, 3)`) | yes | count from the registry instead of a literal (same assertion: every provider present) and `-update` regenerates `ai_models_capabilities.json` — **listed for owner review** — C7 |
| `TestDiagnostics_ProviderNamesPinned` (`diagnostics/lines_config_test.go`), `TestDiagnostics_FormOptions` (`cmd/diagnostics_test.go`) + `.github/ISSUE_TEMPLATE/bug_report.yml` | yes | pinned `copilot` report name + constant, report option in the form and the template — C7 |
| `TestConfigSet_DefaultAgentIsValidated` (`cmd/config_test.go`), `TestMCPWorkbenchMode_AgentFlagLabelsComments` (`cmd/mcp_test.go`) | yes if the agent list text is literal | text from the registry (OpenCode's S1 makes it data; then none) — C4 |
| `TestPolicy02_SharedFixture` (`internal/policy/policy_test.go`) + Swift `ManagedPolicyTests` | when the fixture changes | `copilot` cases in `internal/policy/testdata/policy_cases.json` (allowed, forbidden by policy) — C7 |
| `TestPolicyKeys_JSONEqualsDocsFile` (`cmd/policy_keys_test.go`) | yes once the effect text names Copilot | `-update` regenerates `docs/mdm/keys.json` — C7 |
| `TestAIBackground_ConsentTextSharedGolden` (`cmd/ai_background_test.go`) + Swift `BackgroundAIConsentCopyTests`, `BackgroundAIConsentTests` | no | add a `copilot` case; with P9's refuse branch, its "not available for background tasks" line too — C7 |
| `TestBGAI02_HarnessModulesAreBanned`, `TestBGAI01_EveryDaemonSpawnSetsOrigin` (`daemon/bgai_spawn_test.go`), `modelLeafImports` | the poller's read-out is a daemon spawn | sets the origin like Codex's plan-usage read — C6; `internal/harness/copilot` in `modelLeafImports` if the list is literal — C7 |
| `TestLLMUSAGE01_LeavesRecord` (`llmusage/leaves_test.go`) | yes for non-LLM execs (`--version`, auth probe, plan read-out) | each in `knownNonLLMExec` with its reason — C1, C6; the ACP call records through acpkit |
| `hub/bgai_boundary_test.go` | no (bans `internal/harness/` generically) | — |
| PLANUSAGE-01 `TestPlanUsage01_*` (`claude/usage_test.go`, `planusage/browserkeychain_test.go`) | no (Claude names only) | Copilot analogue `TestCopilotPlanUsage_NoTokenRead` (static scan: no keychain read, no `*_TOKEN` value read, no HTTP to Copilot's API) — C6 |
| PLANUSAGE-02 `TestPlanUsage02_ChildOutputNeverPersisted` (`planusage/poller_test.go`) | no (Claude reader) | analogue `TestCopilotPlanUsageNoChildOutputStored` — C6 |
| PLANUSAGE-03 `PlanUsageNoticePolicyTests.testPlanUsage03_OneNoticePerWindow` | no (keys `<kind>\|<limit_key>\|<resets_at>`) | a case with a `copilot:weekly` bucket — C6 (only on the read-out branch) |
| PROJ-04 `TestProj04_*` (`devpack/workbench_state_hooks_test.go`, `skill_symlink_test.go`) | no (per-harness files; Copilot installs nothing in the folder) | analogue `TestProj04_CopilotHookFileKeepsOtherHookFiles` (other files in `~/.copilot/hooks/` untouched) — C2 |
| WATCHMAN-01 `TestWATCHMAN01_HardLimitsDeniedWhileArmed` (`cmd/workbench_watchman_guard_test.go`) | no | a Copilot case through `preToolUse` deny JSON if 0.2 proves it; else `TestWatchmanRefusesToArmCopilotWithoutDeny` — C2 |
| WATCHMAN-05 `TestWATCHMAN05` (`devpack/workbench_watchman_guard_test.go`) | yes if its installer allow-list is literal | add `internal/harness/copilot/hooks_file.go` (phase-0 makes it "any module's installer": then none) — C2 |
| PROJ-07 `TestProj07_*`, PROJ-13 `TestProj13_*`, PROJ-11 `TestHookCwdTable`, `TestHookLegacyCommandAliases`, Claude hook goldens | must stay unchanged for a `claude` row and for no row (P4) | no edit; Copilot payload cases added beside them through the generic handler; a `copilot` row in `TestHookCwdTable` if the table is per agent — C2 |
| FEED-01 `TestFeed01_ReaderLeavesTranscriptUntouched` family (`sessionfeed/feed_test.go`, `harness/codex/feed_rollout_test.go`) | no | analogue `TestFeed01_CopilotReaderLeavesTranscriptUntouched` — C3 |
| `TestCOACH01_*` (`coach/coach01_test.go`, `workbenchgit/publish_test.go`) | no with phase-0's neutral destinations | Copilot proposals use them; a Copilot case in `TestCOACH01_NothingAppliedWithoutAccept` — C4 |
| `TestSkillKinds_EveryAgent` (`tuning/tools_skills_test.go`) | yes | Copilot skill folders — C4 |
| `sessionagent/adapter_test.go` other cases | yes until C4 rows exist | rows; no assertion change — C4 |
| Kit `AgentSessionCapabilitiesTests`, Desktop `AgentKindRegistryTests`, `AgentSessionCapsTests`, `ProviderCatalogRegistryTests`, `AIProviderTests`, `LLMTransportGuardTests` | phase-0 Task 10 rewrites them to decode the registry; if a literal is left, C4/C7 | additions only — C4, C7 |
| Kit `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen` | yes (frozen wire list) | add wire `copilot` and `copilot_not_found` (additions only) — C4 |
| Kit `PermissionAllowRuleTests`, `ActionOutboxTests`, `GoHubInteropTests` (`*_not_found`) | no: phase-0 Task 9 adds generic `agent_not_found{kind}` | add a copilot case (extend, not relax) — C2 |
| `OnboardingAgentChoiceTests` (+ `OnboardingAgentProbesTests`, `OnboardingAgentPathConfigTests`, `OnboardingAgentCheckTests`) | after OpenCode U1 they take statuses from the registry | the helper gains a `copilot` status with default "not installed", so today's cases keep their meaning; Copilot cases: ready, signed out, not installed, check failed, Claude still preselected — C8 |
| `SystemSettingsWorkbenchPathTests` (new in OpenCode U1) | no, if U1's rule is the one above | Copilot case: default Copilot, preferred Claude → shown; default = preferred Copilot → hidden — C8 |
| `SystemSettingsWorkbenchTests` (new) | — | Default Agent lists Copilot (session agent); Preferred provider lists it only with the LLM row (a fake A-only row is listed in Default Agent and not in Preferred provider); `testDefaultAgentCopilotSavedWhenNotInstalled` — C8 |
| `testOnboardingAgentShotsRender` (`Tests/DesignShots/`) | no (blank check), but Copilot would show "Checking…" | fixtures get `copilot` statuses; the mockup's scenes — C8 |
| `inventory/guard_test.go` `TestInventoryGuardsResolveGo/Swift` | no for new tests; yes if a new inventory entry names a missing test | C9 adds Copilot references only once their tests exist |
| `TestHARNESS03_*` / `HarnessNameGuardTests` (phase-0 Task 11) | no if the name stays inside the module | — |

Inventory files whose entries point at the guards above, names unchanged: `harness.md`, `llm-transport.md`, `policy.md`, `background-ai.md`, `plan-usage.md`, `coach.md`, `watchman.md`, `session-feed.md`, `workbench.md`.

## Parity contract (parent spec D7)

Workbench: install/update/not-found — same (C1, C2) · sign-in status — probe instead of a status command (C1) · launch with brief — same · app-chosen id + resume — same (`--session-id`) · live status — same from hooks (C2) · workbench MCP per session — same (`--additional-mcp-config`) · ask guard stop hook — **same if 0.2 finds a block output for `agentStop`; otherwise declared gap, owner decides in a new round** · Watchman guard — same if 0.2 proves `preToolUse` deny, else Watchman refuses to arm a Copilot session · typing into the terminal — same after 0.4 · workchat feed + phone chat — same (C3) · phone permission answer — per the phone caps table · phone Interrupt / input while working — off (gap, like Codex) · subagent markers — same (`subagentStart/Stop`) · session model + picker — same (`--model`) · permission card / approval mode — same (`PermissionRequest`, allow/deny rules) · analytics, coach, session report — same after B (C5), Watchtower sessions only · skills/instructions pack — same (C4) · multi-folder sessions and sub-sessions — same (`--add-dir` for extra folders).
LLM: model list + effort — none over ACP; "auto" or a name the owner types, a launch flag (C7) · streaming + tool events + MCP tools — acpkit · images — yes, PDFs — embedded context only · chat gate per tool call — only our MCP server is allowed and its writes wait for the owner's card; any other request is refused (C7) · sandboxed read-folder — allow/deny path rules · isolated batch — P9 · warm session, interrupt — acpkit; mid-turn input — `_session/steering` if 0.6 shows it, else declared · usage ledger — credits per run (C7) · typed failures — C7 · plan limits with reset times — C (P6) · consent text and policy allow-list — phase-0 Task 7 data + C7 row.

## adding-a-harness.md coverage

| Checklist item | Task |
|---|---|
| Session 1 agentkind registry | module view (phase-0 Task 7), C4 |
| Session 2 module package, `harness.Register`, import in `all` | C1 |
| Session 3 caps row in `agent_capabilities.json`, Kit byte copy, `phone_caps.json`, `analytics:false` until B | C4 (generated by phase-0 Task 9's `make gen-agents`), flipped in C5 |
| Session 4 HookSpecs | C2 |
| Session 5 launch command, not-found reason/message, wire value | C2 |
| Session 6 `terminal_sessions.kind` CHECK | none: phase-0 Task 8 drops it; C1 checks the kind validator accepts `copilot` |
| Session 7 LLM provider of the same id | **C7, and A and D merge together.** `TestLLMTRANSPORT01_SessionHarnessComplete` requires `providers.IDs()` to contain every agent kind, and a provider row without a constructor fails `TestLLMTRANSPORT01_ConstructorsCoverRegistry`/`WiringCoversRegistry`; a provider row with empty `Caps.LLM` would be a stub the registry rejects (`TestHARNESS01_RegisterRejectsCapsFacetMismatch`). So C1–C4 live on the track branch with `SessionHarnessComplete` red until C7, and the track merges into the umbrella only when C1–C4 and C7 are all green |
| Session 8 transporttest session row + `-update` | C4 |
| Session 9 Swift AgentKind/adapter/knownValues/AgentSetup + tests | phase-0 Task 10 makes them data; C8 only fixtures, shots and test cases |
| LLM 1 providers registry + Subscription | C7 |
| LLM 2 caps row | C7 |
| LLM 3 transport constructor + `cmd/transport_wiring.go` | C7 |
| LLM 4 failure classifier | C7 |
| LLM 5 policy + Swift twin `policy_cases.json` | phase-0 Task 7 data + C7 fixture row |
| LLM 6 transporttest rows + golden | C7 |
| LLM 7 `ai models --json`, catalog, `-update` | C7 (Swift side data-driven by phase-0 Task 10) |
| Completeness commands | each task's verify list |

## Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| Unverified facts captured before code; spec amended on contradiction; captures redacted | C0 | `CAPTURE.md` + fixtures reviewed in C0's ask, `TestCopilotGoldensRedacted` |
| Copilot installs, is found, and reports sign-in without a status command | C1 | `TestCopilotAuthStatusProbe`, `TestCopilotBinaryOverride`, `TestAll_RegistersInDisplayOrder` |
| Workbench session launches with the app's id, MCP and brief; resumes; MCP file atomic and cleaned up | C2 | `TestCopilotLaunchArgvGolden`, `TestCopilotResumeArgv`, `TestCopilotMCPConfigAtomicWrite`, `TestCopilotMCPConfigRemovedOnDelete`, `TestCopilotMCPConfigOrphanCleanup`, transporttest session row |
| Hooks never block the owner's Copilot (P2, P3) | C2 | `TestCopilotHookCommandAlwaysExitsZero`, `TestCopilotHookNoopOutsideWatchtower`, `TestCopilotHookBusyAllows` |
| Ask-guard stop signal, or a declared gap | C2 | `TestCopilotAskGuardStopSignal` or conformance `askguard_stop` declared |
| Claude hooks do not corrupt Copilot rows, and behave as today otherwise (P4, D3) | C2 | `TestClaudeHookNoopOnForeignRow`, `TestClaudeHookNoRowRunsAsToday`, `TestClaudeHookClaudeRowRunsAsToday`, `TestClaudeHookLookupFailsRunsAsToday`; `TestHookLegacyCommandAliases`, PROJ-07/11/13 guards and Claude hook goldens unchanged |
| Live status, permission wait, Watchman guard | C2 | session suite scenarios on the copilot row, WATCHMAN-01 Copilot case or `TestWatchmanRefusesToArmCopilotWithoutDeny` |
| Workchat feed and phone chat | C3 | `TestCopilotFeedGolden`, partial-line/unknown-event/missing tests, `TestFeed01_CopilotReaderLeavesTranscriptUntouched` |
| Facets extended additively, each with its conformance cell | C2–C5 | conformance self-test `TestConformance_UndeclaredGapFails` + `TestConformance_copilot`; claude/codex rows unchanged |
| Coach, skills, registry rows, phone caps complete | C4 | `TestSkillKinds_EveryAgent`, `TestSessionAgent_PhoneCapsMatchKitFixture`, `TestSessionPublishesItsPhoneCaps`, `testOpenWireValuesAreFrozen` |
| Analytics of Watchtower sessions only | C5 | `TestCopilotImportGolden`, `TestCopilotImportIdempotent`, `TestCopilotImportSkipsForeignSessions`, session-analytics scenario |
| Plan limits through the CLI only, or explicitly none (P6) | C6 | `TestCopilotPlanUsageParse`, `TestCopilotPlanUsageNoChildOutputStored`, `TestCopilotPlanUsageBackoff`, `TestCopilotPlanUsage_NoTokenRead` (or `TestCopilotQuotaCapsOff` if none) |
| Whole app runs on Copilot (D5); session harness complete with the provider row | C7 | `TestLLMTRANSPORT01_LLMHarnessComplete`, `TestLLMTRANSPORT01_SessionHarnessComplete`, acpkit scenarios with the copilot row, `TestCopilotClassifyRateLimit`, `TestCopilotClassifyFailure` |
| Isolated batch or a typed refusal (P9) | C7 | `TestCopilotIsolatedHomeRequired`, `TestCopilotBackgroundUsesPrivateHome`, `TestCopilotEveryRoleGetsAFreshPrivateHome` |
| Token env names a variable, never reads it (P8) | C7 | `TestCopilotSignedOutNamesTokenVar` |
| Claude/Codex unchanged (D3) | every task | existing claude/codex conformance rows and goldens unchanged; `TestFallbackDefaultPairOnly` (P7) |
| Picker in onboarding and Settings | C8 | `OnboardingAgentChoiceTests` Copilot cases, `SystemSettingsWorkbenchPathTests` Copilot case, `SystemSettingsWorkbenchTests`, `OnboardingGoalsModelTests` copilot pick, `DesignShotsTests` scenes (4 × light/dark), `make desktop-shots` |
| Docs | C9 | feature note `docs/features/copilot-harness.md` + README summary, `docs/guide` page update (`go test ./docs/guide`), adding-a-harness lessons (user-level hook file, Claude hooks in a foreign harness) |

**Order and dependencies (one list).** C0 first (sign-in-free items at once). Then A: C1 → C2 → C3 → C4. Then D: C7 (needs C1, OpenCode K1–K4 and capture 0.6/0.8). **A + D merge into the umbrella together.** Then B: C5 (needs C3; may be built in a parallel lane after C3, merges after A+D). Then C: C6 (needs C0's 0.7 and C1; may run in a parallel lane, merges after A+D). C8 after C4, C7 and OpenCode U1. C9 last.

## Non-goals

- No Qwen Code (D1: deferred, revisit on a new owner ask); no ACP in workbench sessions (D2); no Slack Live; no import of Copilot sessions Watchtower did not start; no read of Copilot's token or HTTP usage endpoint (P6, P8); no Copilot as a default fallback peer (P7); no change to Claude, Codex, Ollama, OpenCode or agy rows, prompts, routing or UI (D3) beyond P4's no-op on a foreign row.

## Left to the builder

- Exact hook event list (from 0.2) and the feed item mapping (from 0.1).
- Whether `contextTier` and reasoning effort map to Watchtower's light/strong models or stay Copilot-internal.
- File split inside `internal/harness/copilot` (mirror the Codex module's files) and the exact signatures of the added facet methods.
