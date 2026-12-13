# GitHub Copilot CLI as a harness module (`copilot`)

**Target:** #2855 (group #2850 "new harnesses"). **Date:** 2026-12-13.
**Builds on:** [harness modules design](2026-12-13-harness-modules-design.md) (core, facets, parity contract, ACP kit contract) and the [new-harnesses research](../research/2026-12-13-new-harnesses.md) (what `copilot` 1.0.125 offers). Nothing here overrides either; where this spec needs a shared piece it names the phase-0 workstream (W#) that delivers it.
**Checklist followed:** [adding a harness](../../features/adding-a-harness.md) — every item is mapped in "adding-a-harness.md coverage" below.
**Mockup:** [docs/design/mockups/harness-copilot/index.html](../../design/mockups/harness-copilot/index.html).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | New harnesses are OpenCode, agy, Copilot CLI and Pi; Qwen Code is out. | ask #2487 |
| D2 | Copilot's app-wide LLM roles go over ACP through the shared `internal/harness/acpkit`. Workbench sessions stay native: the live `copilot` TUI in the terminal plus a Go reader of its transcript. | ask #2489; harness-modules D5, D9 |
| D3 | The Claude/Codex user experience must not get worse. | ask #2489 |
| D4 | Copilot code lives only in `internal/harness/copilot`; nothing outside the module and the registry names it. | conversation (decisions #125, #126) |
| D5 | Harnesses must work beyond the workbench: Watchtower as a whole must be able to run on Copilot. | owner comment #1455 on #2850 |
| D6 | This spec treats the session agent, analytics, plan limits and the LLM transport as four separate decisions, follows adding-a-harness.md, and adds choosing the harness in Settings and in onboarding. | conversation (owner, 2026-12-13) |

**Proposed in this spec, confirmed by the owner in its review** (marked "(P#)" where used):

| # | Proposal |
|---|---|
| P1 | The four decisions ship in this order, each its own task group and each usable alone: session agent (A) → LLM transport (D) → analytics (B) → plan limits (C). A Copilot without D is a workbench-only agent; it is not offered in onboarding (see P5). |
| P2 | Copilot hooks are installed as one Watchtower-owned file `~/.copilot/hooks/watchtower.json` (user level), not in the folder: repo `.github/hooks` runs only in a trusted folder, and Watchtower does not edit the owner's trust list. Every hook command is a no-op (exit 0, no output) unless the process was launched by Watchtower (terminal-session env var present), so the owner's own `copilot` runs outside Watchtower are untouched. |
| P3 | Every Copilot hook command always exits 0; a deny is sent only as `{"permissionDecision":"deny"}` on stdout. Reason: Copilot denies the tool when a `preToolUse` hook *fails*, so a missing or broken `watchtower` binary must not block every tool call in the owner's Copilot. |
| P4 | Watchtower's Claude hooks that Copilot also runs (Copilot executes the `hooks` key of the folder's `.claude/settings.json`) become no-ops on a non-Claude session row: the legacy Claude hook resolves its row first and exits 0 when the row's kind is not `claude`. |
| P5 | Onboarding shows a harness tile only when that harness has both roles (session agent and LLM transport), because one tile writes both `workbench.default_agent` and `ai.provider` ("Chat, briefings and Workbench run on it"). Settings → Default Agent lists every harness with a session agent; Settings → Preferred provider lists every harness with an LLM role. No new control and no new config key. |
| P6 | Plan limits are read only through the CLI the owner installed (the same rule as PLANUSAGE-01/02): never a token, never Copilot's internal HTTP endpoint. If step 0 finds no CLI read-out of account-wide limits, the `PlanUsage` facet is not implemented, `Caps.Quota` stays false, and limits show only as typed rate-limit failures with their reset text. |
| P7 | Copilot is not a quota-fallback peer by default (harness-modules P2 applies unchanged). |
| P8 | Watchtower never reads `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN` values and never strips them from a child's environment. When a Copilot call fails as signed out and one of those variables is present (presence only), the message names the variable, because Copilot prefers it to the stored login and rejects classic tokens. |

## Context and prerequisites

Copilot is a new module on top of phase 0. Phase 0 today (umbrella `feature/harness-modules`): W1 core, W2 Codex module and W4 Ollama module are done; W3 (Claude module), W5 (generic hooks `--agent <id>`), W6 (lists/routing/policy from the registry), W7 (open CHECKs, `agentlogdb` 00004, unified plan-usage tables), W8 (`agents --json`, generated `agent_capabilities.json`), W9 (Swift data-driven), W10 (strict guard) and W11 (conformance) are not; W12 (ACP kit) does not exist yet and is built with OpenCode first (harness-modules: "OpenCode with W12 first, then agy, Copilot, Pi").

This spec assumes **W5–W9 and W11 are merged before A starts, and W12 before D starts**. It does not repeat their hand-written fallbacks (a `terminal_sessions` rebuild migration, Swift enum cases): building Copilot before them would add exactly the name branches W10 removes. What phase 0 does **not** make generic and Copilot still adds by hand is listed per task (providers row, caps row, transport constructor and wiring, diagnostics report name, tuning skill folders, transporttest rows).

## Step 0 — live capture (task C0, needs `copilot login`)

Everything the research marks unverified is captured on a signed-in `copilot` before the code that depends on it is written. **The owner signs in once with `copilot login`** (browser or device code; a Copilot seat and the org "Copilot CLI" policy are needed); C0 then runs with `COPILOT_HOME` pointed at a throw-away copy only where a capture must not touch the owner's sessions. Captures are reduced to schemas and synthetic samples before they enter the repo: no prompt text, ids, repository names, account names or usage numbers from the live account (public repo hygiene).

| # | Capture | Decides | Feeds |
|---|---|---|---|
| 0.1 | `session-state/<id>/events.jsonl` event types and fields for: user turn, assistant text, tool call/result, permission ask, subagent start/stop, compaction, error, turn end; plus partial-line behaviour while a turn is running | Feed reader shape, live status | A3 |
| 0.2 | Hook stdin for `sessionStart`, `userPromptSubmitted`, `preToolUse`, `postToolUse`, `agentStop`, `subagentStop`, `PermissionRequest`, `Notification`, `ErrorOccurred`; whether `agentStop` can block the stop (ask guard) | Hook mapping, ask-guard support | A2 |
| 0.3 | Whether hooks from the folder's `.claude/settings.json` (and `settings.local.json`) fire in Copilot, in a trusted and an untrusted folder, and which env vars they get | Size of the P4 risk | A2 |
| 0.4 | TUI keystrokes: newline in the composer, exact backspace, prompt-ready marker, what the screen shows when signed out | `ComposerNewline`, `ComposerExactBackspace`, prompt detection | A1 |
| 0.5 | Sign-in probe: `copilot sessions list --remote --json` exit code and stderr when signed out, signed in, offline | `AuthStatus` | A1 |
| 0.6 | ACP after `session/new`: `configOptions` (models, modes, `contextTier`), `usage_update` or `_meta` usage per turn, `session/request_permission` shape, quota error shape, `interactive` vs automation classification effect | Transport mapping, usage ledger, typed failures | D1 |
| 0.7 | `statusLine` command stdin JSON; `/usage` source; `--usage-output-file` shape | Whether `PlanUsage` can exist (P6) | C1 |
| 0.8 | Rate-limit messages in the TUI, in ACP errors and in `-p` | Failure classifier | D1 |

Output: synthetic fixtures under `internal/harness/copilot/testdata/capture-<version>/` plus a short `CAPTURE.md` (version, date, what was found, which proposals it changes). If a capture contradicts this spec, the affected task stops and the spec is amended through an ask before code.

## Facet by facet

| Facet | What Copilot gives | Module implementation | Decision |
|---|---|---|---|
| `Harness` / `Setup` | `copilot` binary (Homebrew `copilot-cli`, npm `@github/copilot`), `copilot login`, no status command | `Binary` from `agents.copilot.path` or `PATH`; `InstallRecipe` brew + npm lines; `LoginArgv ["login"]`; `AuthStatus` by the 0.5 probe (10 s timeout; exit 0 → SignedIn, auth exit → SignedOut, else AuthUnknown; stderr is classified, never stored) | A |
| `SessionAgent` | Live TUI, `--session-id <uuid>` (new or resume), `--resume`, `--model`, `--additional-mcp-config @file`, hooks with a Claude-shaped payload, `PermissionRequest`/`Notification` hooks | Launch argv, hook specs, `Normalize` (Copilot camelCase and Claude-named payloads both decode into `harness.Event`), not-found reason `copilot_not_found`, wire agent `copilot` | A |
| `Feed` | `~/.copilot/session-state/<id>/events.jsonl` (no published schema) | `TranscriptDir` = `$COPILOT_HOME/session-state` (default `~/.copilot`); reader tolerant of unknown events, golden per captured version | A |
| `WorkbenchSetup` | User hook dir `~/.copilot/hooks/`; per-run MCP flag | Writes/removes `~/.copilot/hooks/watchtower.json` (P2); per launch writes the MCP config file passed with `--additional-mcp-config` | A |
| `Coach` | Reads `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.claude/rules`; skills in `.claude/skills`, `~/.copilot/skills` | `InstructionFiles` returns `.github/copilot-instructions.md` and `AGENTS.md` (owner-editable targets for coach proposals); tuning skill folders `.github/skills`, `~/.copilot/skills` | A |
| `Analytics` | Same transcript | Importer from `events.jsonl` into `agentlogdb` (agent `copilot`) | B |
| `PlanUsage` | `/usage` in the TUI; statusLine JSON (unverified); per-run credits file | Only if 0.7 finds a CLI read-out (P6); else not implemented | C |
| `LLM` | `copilot --acp` (stdio), `initialize` verified, `session/new` refused when signed out | acpkit client; `ClassifyFailure` from the 0.8 messages; usage from 0.6 | D |
| `SlackLive` | No claude.ai/ChatGPT connectors | Not implemented; `Caps.AssistantConnectors=false` | — |

## Decision A — session agent

**Scope:** a workbench session can run on Copilot with the same board, asks, MCP tools, live status, workchat feed and phone chat as Claude/Codex; the only visible difference is the TUI inside the terminal (harness-modules D7).

**Launch.** `copilot --session-id <uuid> --additional-mcp-config @<runtime>/copilot-mcp-<session>.json [--model <id>]` in the session folder, with the terminal-session env var Watchtower sets for every kind. The app picks the uuid, so the transcript path is known up front (`StoresTranscriptPath=true`); restart and resume use `--resume <uuid>`. The brief goes in as the first prompt through the same send path as Claude (prompt detection from 0.4). Approval mode follows the session's setting through `--allow-tool`/`--deny-tool` rules; `--allow-all` is used only where Claude gets `--dangerously-skip-permissions` today.

**Hooks (P2, P3).** `~/.copilot/hooks/watchtower.json` lists, for each event 0.2 confirms, `"<watchtower> workbench hook --agent copilot --event <name> || true"` with `timeoutSec: 10`. The generic hook command (W5) resolves the row from the terminal-session env var; no env var → exit 0 with no output. Mapping: `sessionStart` → state starting; `userPromptSubmitted` → working; `preToolUse` → watchman guard (deny via JSON) and ask guard on owner-question tools; `PermissionRequest` → permission wait; `postToolUse`/`postToolUseFailure` → working; `agentStop` → idle (and the ask-guard stop check if 0.2 shows `agentStop` can block; otherwise the session caps declare `askGuardStop=false` and the parity row says so); `Notification` → attention; `sessionEnd` → ended; `ErrorOccurred` → error.

**Claude hooks in a Copilot session (P4).** Copilot runs the `hooks` key of the folder's `.claude/settings.json`, where Watchtower installs its Claude hooks. Without a fix, a Copilot session would fire Claude's session-state, ask-guard and watchman hooks with Claude field names and write Claude state into the Copilot row. Fix: the legacy Claude hook commands resolve their row before acting and exit 0 when the row's kind is not `claude` (one shared check in the hook entry, not per command). 0.3 measures how often this fires; the fix lands regardless.

**Workchat and phone.** The Feed reader turns `events.jsonl` into the same feed items Codex's rollout reader produces; the phone chat and `send_to_session` need nothing harness-specific beyond the adapter (W9 data-driven).

**Tasks.** C1 module skeleton and Setup; C2 session adapter, launch, MCP file, hook file, P4 check; C3 Feed reader; C4 registry rows, Coach, tuning folders, guard edits.

## Decision B — analytics

**Scope:** Copilot sessions appear in agent analytics, the coach and the session report like Codex sessions.

**Design.** An importer in the module reads `events.jsonl` (the C3 parser, not a second one) into `agentlogdb` under agent `copilot` (W7's `00004_agent_open` removes the closed CHECK). Rows are keyed by (session id, line offset); the read offset is committed in the same transaction as the rows. The caps row flips `analytics:true` in the same task, which makes `TestLLMTRANSPORT01_SessionHarnessComplete` require the session-analytics scenario.

**Task.** C5.

## Decision C — plan limits (Copilot AI credits / premium requests)

**Scope:** the plan-limit strip and the quota-aware routing see Copilot's limits, if the CLI exposes them.

**Design (P6).** Copilot bills in AI credits (legacy: premium requests × model multiplier); `/usage` shows Plan, Session and Weekly bars with resets, account-wide. Sources, in order of preference, decided by 0.7:
1. a documented or captured CLI read-out (statusLine JSON carrying quota, or an ACP `configOptions`/`_meta` quota field) — the poller runs it with a pinned argv in a neutral folder, keeps only parsed numbers and a reason code (child output never reaches the DB, logs or errors), and writes buckets `plan`, `session`, `weekly` (`UsageBucket{ID, Label, Used, Limit, ResetsAt}`) into W7's unified plan-usage tables under provider `copilot`, with the same schedule as Claude/Codex (first poll after 10 s, every 5 min, backoff 5→10→20→30 min) and lockfile `.plan-usage-copilot.lock`;
2. otherwise none: `PlanUsage` is not implemented, `Caps.Quota=false`, and D's classifier still types rate limits with their reset text, so routing and the chat show "rate limited until …".

Per-run credits (`totalNanoAiu`, premium-request cost) go to the LLM usage ledger from D whichever source wins — that is spend, not remaining quota.

**Task.** C6 (runs only after C0 settles 0.7; if the answer is "none", C6 is the classifier-only branch and records that in `CAPTURE.md`).

## Decision D — LLM transport

**Scope:** chat, briefings, digests and every other app-wide AI role can run on Copilot (D5).

**Design.** The module hands acpkit its command (`copilot --acp`), its auth choice (none: a signed-out `session/new` refusal is classified as `signed_out`), its usage hook (0.6) and its failure classifier (0.8). Per-call MCP servers go in `session/new` (stdio). The client declares `interactive:false` unless 0.6 shows automation clients are billed or limited differently, in which case the owner is asked before shipping. Model list and effort come from `configOptions` (0.6); the model picker in Settings uses the existing `ai.providers.copilot.models.light|strong` keys. Hand-written, because phase 0 does not make them generic: providers registry row (Kind `cli`, Subscription, ReportName/ReportOption), caps row (17 keys), transport constructor, `cmd/transport_wiring.go` wiring, diagnostics report name, transporttest rows and goldens. Policy allow-list and the Swift catalog come from W6/W9. Not a fallback peer (P7).

**Task.** C7.

## Choosing the harness in Settings and onboarding

Drawn from the real views (`OnboardingAgentSection.swift`, `SystemSettings+Workbench.swift`, `ProviderSettings.swift`) and their committed shots; see the mockup. No new control is added.

- **Onboarding, Goals step, "AI agent" section.** The tiles come from the registry rows with both roles (P5), in registry order, laid out in today's two-column grid style of the goal cards so a third tile fits. Status lines, the setup panel (install steps, "Check again", sign-in terminal, "Choose the executable…") and their copy come from the row's `setup`/`copy` data (W8/W9), so Copilot needs no Swift branch. The section's subtitle "Chat, briefings and Workbench run on it" and the save order (`workbench.default_agent`, then `ai.provider` last) stay. "Choose the executable…" writes `agents.copilot.path` (W9's key).
- **Settings → System → Workbench → Default Agent.** The menu lists every harness with a session agent (W9 replaces `AgentKind.allCases`); Copilot appears after C4.
- **Settings → System → AI → Preferred provider.** Already data-driven from `ai models --json`; Copilot appears after C7. No reserve section for Copilot by default (P7).
- **New session / Work on It menus.** `AgentChoicePresentation` lists harnesses from the registry with the row's not-installed hint (W9).

Copilot-specific work here is only C8: the two-column tile layout once there are more than two tiles, the "both roles" filter, the copy that today literally names "Claude Code or Codex CLI", and shot fixtures for the four mockup scenes (`DesignShotCatalog`, light and dark).

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Launch | `copilot` not found | Not-found card with reason `copilot_not_found` and the install recipe | `TestCopilotLaunchNotFound` (C2) |
| Launch | Signed out | TUI shows its login line; status probe reports SignedOut; onboarding/settings show "Installed · not signed in" | `TestCopilotAuthStatusProbe` with a fake binary per exit code (C1) |
| Launch | Classic `GITHUB_TOKEN` in env overrides login | Auth failure message names the variable (P8) | `TestCopilotSignedOutNamesTokenVar` (C7) |
| Session | Host closes (app quits) mid-turn | TUI keeps running in its terminal like Claude; hooks keep writing the row through the CLI; on relaunch the row is re-attached by session id | `TestCopilotSessionReattachBySessionID` (C2) |
| Session | Restart / resume | `--resume <uuid>`; the feed reader continues from its stored offset | `TestCopilotResumeArgv`, `TestCopilotFeedResumeOffset` (C2, C3) |
| Hook | `watchtower` binary missing or crashes | `|| true` + exit 0: Copilot allows the tool (P3); no row update | `TestCopilotHookCommandAlwaysExitsZero` (renders the hook file and runs it with a missing binary) (C2) |
| Hook | Not launched by Watchtower (no env var) | No-op, exit 0, no output | `TestCopilotHookNoopOutsideWatchtower` (C2) |
| Hook | DB write lock busy past the hook budget | Exit 0 allow; counted by lockmetrics; state catches up on the next event | `TestCopilotHookBusyAllows` (C2) |
| Hook | Claude hook from `.claude/settings.json` fires on a Copilot row | No-op (P4) | `TestClaudeHookNoopOnForeignRow` (C2) |
| Hook file | Write fails part-way | Temp file + rename; old file stays intact | `TestCopilotHookFileAtomicWrite` with injected rename failure (C2) |
| Hook file | Watchtower uninstalled | File stays but every command is `|| true`, so Copilot is unaffected; `workbench cleanup`/uninstall removes it | covered by `TestCopilotHookCommandAlwaysExitsZero` + `TestCopilotRemoveHookFile` (C2) |
| Feed | Last line partial while a turn runs | Reader stops at the last newline, re-reads from there | `TestCopilotFeedPartialLine` (C3) |
| Feed | Unknown event type (Copilot auto-updated) | Skipped, counted, version recorded; golden fails only on known types changing | `TestCopilotFeedUnknownEventSkipped` (C3) |
| Feed | Transcript missing | Empty feed with a reason, no crash | `TestCopilotFeedMissingFile` (C3) |
| Analytics | Crash part-way through an import | Rows and offset in one transaction; re-run imports nothing twice | `TestCopilotImportIdempotent` (C5) |
| Plan usage | Read-out fails or unparseable | Backoff, reason code stored, child output discarded | `TestCopilotPlanUsageBackoff`, `TestCopilotPlanUsageNoChildOutputStored` (C6) |
| LLM | Child dies mid-turn | acpkit `transport_crashed`; next call starts a new `session/new` | acpkit fake-agent scenario `crash` with the Copilot row (C7) |
| LLM | Host closes | Context cancel kills the process group | acpkit reaping test with the Copilot row (C7) |
| LLM | Rate limited | Typed quota failure with reset text | `TestCopilotClassifyRateLimit` over all 0.8 messages (C7) |
| Picker | Save fails after `workbench.default_agent` | Today's save-error banner; `ai.provider` not written (it is last) | existing `onboarding-agent-save-error` shot + `OnboardingGoalsModelTests` row for a copilot pick (C8) |

## Writers of the same data and who wins

| Data | Writers | Who wins |
|---|---|---|
| `terminal_sessions` row of a Copilot session | launcher (create), Copilot hook handler (state), Claude legacy hooks (must not) | Hook handler is the only state writer after create; Claude hooks no-op on the row (P4); hook events apply in arrival order like Claude's |
| `~/.copilot/hooks/watchtower.json` | WorkbenchSetup in the Desktop and in the CLI | Content is deterministic from the binary path; atomic rename, last writer wins with the same content. Other files in `~/.copilot/hooks/` are never touched |
| Per-launch MCP config file | launcher of that session only | One writer, file named by session id |
| `workbench.default_agent`, `ai.provider`, `agents.copilot.path` | onboarding save, Settings save bar, `watchtower config set` | Last write wins (today's ConfigService behaviour); onboarding writes `ai.provider` last |
| Copilot plan-usage rows | plan-usage poller under `.plan-usage-copilot.lock` | One writer at a time; a second process skips the round |
| `llm_calls` rows for Copilot | each transport call | Append-only, no race |
| `agentlogdb` Copilot rows | importer under the existing importer lock | Idempotent by (session id, offset) |
| `~/.copilot/session-state/**` | Copilot only | Watchtower reads, never writes |

## Guard tests touched

Grepped `docs/inventory/` and `Test<Module>NN_` for the files Copilot touches. Assumes phase 0 (W5–W11) is merged; rows marked "phase 0" are fixed there, not here.

| Guard | Breaks? | Fix |
|---|---|---|
| `transporttest/registry_test.go` `TestLLMTRANSPORT01_SessionHarnessComplete` | yes until C4 adds the copilot rows (provider, caps JSON + Kit copy + phone caps, adapter, suite row, goldens, devpack install of every HookSpec) | add the rows; no assertion change |
| `TestLLMTRANSPORT01_LLMHarnessComplete`, `providers/completeness_test.go` `CapsTableMatchesRegistry`, `providers/registry_test.go` `SubscriptionRowsComplete`, `transport/transport_test.go` `ConstructorsCoverRegistry`, `cmd/transport_wiring_test.go` `WiringCoversRegistry` | yes until C7 adds the LLM rows | add the rows (C7) |
| `transporttest/guard_test.go` LLMTRANSPORT-01 name scanner (`adapterDirs`, `transportNames`) | yes: `internal/harness/copilot` is scanned as a consumer | phase 0 sets `adapterDirs` to `internal/harness/*` (owner-approved in the harness-modules review); if not yet, C1 adds `internal/harness/copilot` — **owner approval**, per `docs/inventory/llm-transport.md` |
| `cmd/ai_models_test.go` `TestAIModels_JSONCarriesCapabilities` (`require.Len(parsed.Providers, 3)`, golden `ai_models_capabilities.json`) | yes in C7 | count from the registry instead of a literal (same assertion: every provider present) and `-update` the golden — **listed for owner review** |
| `diagnostics/lines_config_test.go:400` `TestDiagnostics_ProviderNamesPinned` | yes in C7 | add the pinned `copilot` report name and constant |
| `devpack/workbench_watchman_guard_test.go` `TestWATCHMAN05` (allowlist of files spelling `workbench watchman-guard`) | yes if the copilot hook file names the guard command | phase 0 generalises it to "any module's session file"; otherwise C2 adds `internal/harness/copilot/session.go` — same assertion |
| `tuning/tools_skills_test.go:558` `TestSkillKinds_EveryAgent` | yes in C4 | add copilot skill folders |
| `llmusage/leaves_test.go` `TestLLMUSAGE01_LeavesRecord` | yes for any unrecorded exec leaf (C1 auth probe, C6 read-out) | the probes are non-LLM exec leaves: add them to `knownNonLLMExec` with a reason; the ACP call records through acpkit |
| `daemon/bgai_spawn_test.go` `modelLeafImports` | silent gap | C7 adds `internal/harness/copilot` (does not fail without it, so it is an explicit step) |
| `hub/bgai_boundary_test.go` | no (bans `internal/harness/` generically) | — |
| `sessionagent/adapter_test.go` (:95, :153, :170, :186, :234) | yes until C4 rows exist | rows; no assertion change |
| Kit `AgentSessionCapabilitiesTests` (:29 `["claude","codex"]`, :70 knownValues) | phase 0 (W9) rewrites to decode the registry; if not, C4 | no relaxing: the set is compared to the generated table |
| Desktop `AgentKindRegistryTests`, `AgentSessionCapsTests`, `ProviderCatalogRegistryTests`, `AIProviderTests`, `LLMTransportGuardTests` | phase 0 (W9) | — |
| Kit `PermissionAllowRuleTests`, `ActionOutboxTests`, `GoHubInteropTests` (`*_not_found`) | no: phase 0 adds generic `agent_not_found{kind}`; `copilot_not_found` is a new accepted value | add a copilot case (extend, not relax) in C2 |
| `inventory/guard_test.go` | no for new tests; yes if a new inventory entry names a missing test | C9 adds Copilot twins of FEED-01, AGENTLOG-*, WATCHMAN05 references only once their tests exist |
| `TestHARNESS03_*` / `HarnessNameGuardTests` (W10) | no if the name stays inside the module | — |

## Parity contract (harness-modules D7)

Workbench: install/update/not-found — same (C1, C2) · sign-in status — probe instead of a status command (C1) · launch with brief — same · app-chosen id + resume — same (`--session-id`) · live status — same from hooks (C2) · workbench MCP per session — same (`--additional-mcp-config`) · ask guard stop hook — **same if 0.2 shows `agentStop` can block; otherwise not supported, recorded here after C0** · typing into the terminal — same after 0.4 · workchat feed + phone chat — same (C3) · subagent markers — same (`subagentStart/Stop`) · session model + picker — same (`--model`) · permission card / approval mode — same (`PermissionRequest`, allow/deny rules) · analytics, coach, session report — same after B (C5) · skills/instructions pack — same (C4) · multi-folder sessions and sub-sessions — same (`--add-dir` for extra folders).
LLM: model list + effort — from `configOptions` (C7) · streaming + tool events + MCP tools — acpkit · images — yes (`image:true`), PDFs — embedded context only · chat gate per tool call — acpkit permission gate · sandboxed read-folder — allow/deny path rules · isolated batch — `--disable-builtin-mcps`, no hooks file applies outside Watchtower launches, but `~/.copilot` MCP config still loads: **gap, recorded** · warm session, interrupt, mid-turn input — acpkit + `_session/steering` · usage ledger — credits per run (C7) · typed failures — C7 · plan limits with reset times — C (P6) · consent text and policy allow-list — W6 data + C7 row.

## adding-a-harness.md coverage

| Checklist item | Task |
|---|---|
| Session 1 agentkind registry | module view (W6), C4 |
| Session 2 module package, `harness.Register`, import in `all` | C1 |
| Session 3 caps row in `agent_capabilities.json`, Kit byte copy, `phone_caps.json`, `analytics:false` until B | C4 (generated by W8), flipped in C5 |
| Session 4 HookSpecs | C2 |
| Session 5 launch command, not-found reason/message, wire value | C2 |
| Session 6 `terminal_sessions.kind` CHECK | none: W7 opens it |
| Session 7 LLM provider of the same id | C7 (A alone registers the provider row without the LLM facet only if `TestLLMTRANSPORT01_SessionHarnessComplete` requires it; then the row carries `Caps.LLM` empty — decided in C4 against the test) |
| Session 8 transporttest session row + `-update` | C4 |
| Session 9 Swift AgentKind/adapter/knownValues/AgentSetup + tests | W9 makes them data; C8 only shot fixtures and copy |
| LLM 1 providers registry + Subscription | C7 |
| LLM 2 caps row | C7 |
| LLM 3 transport constructor + `cmd/transport_wiring.go` | C7 |
| LLM 4 failure classifier | C7 |
| LLM 5 policy + Swift twin `policy_cases.json` | W6 data + C7 fixture row |
| LLM 6 transporttest rows + golden | C7 |
| LLM 7 `ai models --json`, catalog, `-update` | C7 (Swift side data-driven by W9) |
| Completeness commands | each task's verify list |

## Promises → tasks → tests

| Promise | Task | Test |
|---|---|---|
| Unverified facts captured before code; spec amended on contradiction | C0 | `CAPTURE.md` + fixtures reviewed in C0's ask |
| Copilot installs, is found, and reports sign-in without a status command | C1 | `TestCopilotAuthStatusProbe`, `TestCopilotBinaryOverride` |
| Workbench session launches with the app's id, MCP and brief; resumes | C2 | `TestCopilotLaunchArgvGolden`, `TestCopilotResumeArgv`, transporttest session row |
| Hooks never block the owner's Copilot (P2, P3) | C2 | `TestCopilotHookCommandAlwaysExitsZero`, `TestCopilotHookNoopOutsideWatchtower` |
| Claude hooks do not corrupt Copilot rows (P4) | C2 | `TestClaudeHookNoopOnForeignRow` |
| Live status, permission wait, watchman guard | C2 | session suite scenarios on the copilot row |
| Workchat feed and phone chat | C3 | `TestCopilotFeedGolden`, partial-line/unknown-event/missing tests |
| Coach, skills, registry rows complete | C4 | `TestLLMTRANSPORT01_SessionHarnessComplete`, `TestSkillKinds_EveryAgent` |
| Analytics | C5 | `TestCopilotImportGolden`, `TestCopilotImportIdempotent`, session-analytics scenario |
| Plan limits through the CLI only, or explicitly none (P6) | C6 | `TestCopilotPlanUsageParse`, `TestCopilotPlanUsageNoChildOutputStored`, `TestCopilotPlanUsageBackoff` (or `TestCopilotQuotaCapsOff` if none) |
| Whole app runs on Copilot (D5) | C7 | `TestLLMTRANSPORT01_LLMHarnessComplete`, acpkit scenarios with the copilot row, `TestCopilotClassifyRateLimit` |
| Token env names a variable, never reads it (P8) | C7 | `TestCopilotSignedOutNamesTokenVar` |
| Claude/Codex unchanged (D3) | every task | existing claude/codex conformance rows and goldens unchanged; `TestFallbackDefaultPairOnly` (P7) |
| Picker in onboarding and Settings | C8 | `OnboardingAgentSection` shot fixtures (4 scenes × light/dark), `OnboardingGoalsModelTests` "LLM-less harness not offered", `make desktop-shots` |
| Docs | C9 | feature note `docs/features/copilot-harness.md` + README summary, `docs/guide` page update (`go test ./docs/guide`) |

Task dependencies: C0 first (needs the owner's `copilot login`); C1 → C2 → C3 → C4 (A); C5 after C3 (B); C6 after C0 (C); C7 after C1 and W12 (D); C8 after C4 (and shows Copilot in onboarding only after C7); C9 last. C5, C6 and C7 may run in parallel lanes.

## Left to the builder

- Exact hook event list (from 0.2) and the feed item mapping (from 0.1).
- Whether `contextTier` and reasoning effort map to Watchtower's light/strong models or stay Copilot-internal.
- File split inside `internal/harness/copilot` (mirror the Codex module's files).
