# Harness modules — one interface, one module per coding agent (core + phase 0)

**Target:** #2850 (group "new harnesses"). **Date:** 2026-12-13.
**Scope of this spec:** the `Harness` interface, its registry, the data contract to Swift, the strict name guard, the conformance suite, and phase 0 — moving Claude Code, Codex and Ollama into modules and removing every name branch from the rest of Go and Swift. The four new harnesses (OpenCode, Antigravity `agy`, GitHub Copilot CLI, Pi) each get their own spec on top of this one; this spec fixes only what they must deliver (the parity contract) and the shared ACP kit's contract.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Each new harness must work as a workbench session agent **and** as an LLM transport for the whole app. | owner comment #1455 on #2850 |
| D2 | New harnesses: OpenCode, Gemini via Antigravity (`agy`), GitHub Copilot CLI, Pi. Qwen Code is out. | ask #2487 |
| D3 | One Go interface `Harness`; each harness, Claude and Codex included, is a module implementing it. The program knows only the interface and capability flags, never a harness name. | conversation (decision #125) |
| D4 | The same holds for Go, not only Swift: a harness's code lives only in its own package; a guard test fails the build on a harness name or module import outside the module and the registry. | conversation (decision #126) |
| D5 | Modules talk to their CLI over ACP by default (OpenCode, agy, Copilot through one shared ACP kit); Claude, Codex and Pi keep their native protocols inside their modules. | ask #2489 |
| D6 | Gemini harness = `agy` (Antigravity CLI), not `gemini`. | ask #2489 |
| D7 | Claude/Codex user experience must not degrade; new harnesses look and behave in the app like Claude/Codex; the only visible difference is inside the workbench terminal. | ask #2489 (owner note) |
| D8 | Every track runs in its own workbench sub-session; the root session is the controller (polls every 30 min, owns the outcome). | conversation (decision #128) |
| D9 | The workchat (switching terminal ↔ workchat on the fly) stays "live TUI in the terminal + Go transcript reader"; ACP is not used for workbench sessions. | conversation |
| D10 | Swift depends on harnesses as little as possible; the implementation lives in Go. | conversation |

**Proposed in this spec, confirmed by the owner in its review** (author's calls that change behaviour; each is marked "(P#)" where it appears):

| # | Proposal |
|---|---|
| P1 | An unknown non-empty harness id is `ErrUnknown` ("unknown agent <id>"), no longer silently run on Claude (`providers.ByID` returns `registry[0]` today). The empty legacy value still maps to the configured default. |
| P2 | Quota fallback keeps today's pair: Claude ↔ Codex. A new harness becomes a fallback peer only when the owner adds it to the routing config by hand; the default config never routes Claude or Codex work to a new harness. |
| P3 | Read-compat shapes (old integrate-status fields, `claude_path`/`codex_path`, old hook commands, old wire keys) stay with no removal date; removing any of them is its own later target once no supported phone/Desktop build reads them. |

## Why

Adding Codex (#207) took 16 tasks, ~13.5k lines and weeks of fixes, because "claude" and "codex" are spread over the code base. Recon on `main` @ v0.31.0:

- **Go:** 157 non-test `"claude"`/`"codex"` literals; ~40 `agentkind.Claude/Codex` uses outside the core packages; 36 files import `internal/codex`, `internal/claude` or `internal/claudesession`; ~8.6k lines of one harness's code live inside other packages (`agentlog`, `sessionfeed`, `slacklive`, `devpack`, `coach`, `planusage`, `chat`, `providers`); ~20 hand-written lists of known names; 13 `readHookEvent(..., agentkind.X)` calls in `cmd`; two-field structs (`Finders{Claude,Codex}`, `Homes`, `sessionfeed.Dirs`, `Conversation.Codex bool`); 4 DB CHECKs naming harnesses; a Codex-only plan-usage table pair.
- **Swift:** ~677 lines in ~190 Desktop files name a harness, ~60 files branch on it; exhaustive enums `AgentKind`, `AIProvider`, `PlanUsageProvider`; Codex-shaped types (`CodexLaunchArgs`, `IntegrateStatus.Codex`); Claude's argv built in Swift; literal SQL `kind IN ('claude','codex')`.
- The existing guard (LLMTRANSPORT-01) only catches string comparisons; map keys, imports, struct fields, `EqualFold`/`HasPrefix` and named constants slip through, and it runs on a shrinking allowlist instead of zero.

Without phase 0, each new harness costs ~300–500 Swift lines in ~20 files and a similar Go spread — ×4.

## Goals

1. `internal/harness` defines the interface; each harness is `internal/harness/<id>` (`claude`, `codex`, `ollama`, later `opencode`, `agy`, `copilot`, `pi`).
2. Outside `internal/harness/<id>/` and the one registration file, no Go or Swift source names a harness or imports a module. Enforced by a zero-allowlist guard (Go and Swift).
3. Swift gets everything about harnesses as data from Go (`watchtower agents --json`, bundled fallback).
4. Claude, Codex and Ollama behave exactly as today (D7): the existing transport suite, session suite, golden tests and inventory guards stay green, with no assertion relaxed.
5. A conformance suite runs the same scenarios against every registered module; a new harness is "done" when it passes the suite and the parity checklist.
6. Adding a harness after phase 0 = a new package + one registration line + its fixtures. Zero lines in Swift (an icon is data), zero name branches anywhere else.

## Non-goals / anti-goals

- No behaviour change for the owner on Claude/Codex: no new prompts, no lost fallback, no changed plan-usage display, no changed workchat. A refactor that changes visible behaviour is a defect.
- No ACP for Claude/Codex (D5). No `claude-agent-acp`/`codex-acp` wrappers.
- No ACP for workbench sessions (D9).
- Not in this spec: the four new harnesses' implementation detail (their own specs), Hermes/runtime-B redesign (it stays the Ollama module's agent loop).
- Anti-goal: a generic layer that hides capability differences by faking them. A module that cannot do something declares it in its caps; the UI hides it the way it hides Codex's missing permission wait today, and the parity checklist makes the owner see every such gap before it ships.

## Architecture

### Package layout

```
internal/harness/            interface, facet types, registry, Lookup/All, conformance helpers
internal/harness/all/        the only file that imports every module (blank imports) — "the registry line"
internal/harness/claude/     Claude Code: today's internal/claude, internal/claudesession, ai/client.go's CLI part,
                             chat/claude_backend+translate+claudeai, sessionagent/claude.go, agentlog/claude*,
                             slacklive/claude, coach/claudesettings+claudemd, llmusage/claude, providers/claude_failure,
                             digest/generator.go's CLI part, devpack's Claude install, plan-usage reader
internal/harness/codex/      Codex: today's internal/codex, sessionagent/codex*, sessionfeed/codex*, sessionhost/codexwatch,
                             agentlog/codex, slacklive/codex, devpack/codex_install+codex_hooks, coach/codexrules,
                             planusage/codex_storage, terminal/codex_rollout, providers/codex_failure
internal/harness/ollama/     Ollama: internal/ollama + agentloop wiring (LLM facet only)
internal/harness/acpkit/     shared ACP client (not a harness; imported only by ACP-based modules)
```

Every package imports `internal/harness` (the interface). `internal/harness/all` is imported only by `main`, by `cmd` (its `--agent` flag help lists the registered agents and is built in `init`, so the modules must be registered when `cmd` initialises, its test binary included) and by test mains that need the real set. Shared non-harness helpers that today sit in `internal/ai`, `internal/chat`, `internal/digest` stay there (the generic `ai.Provider`, `chat.Backend`, `chat.NewTurnBackend`, `digest.Generator`); only their Claude-specific implementations move.

### The interface

`Harness` is small and mandatory; facets are optional interfaces a module implements when it has that role. Consumers ask the registry for a facet; they never branch on the id.

```go
package harness

type ID string // "claude", "codex", ...

type Harness interface {
    ID() ID
    Info() Info                 // label, display/product name, short tag, icon (SF Symbol) + tint token, docs URL, wire agent
    Caps() Caps                 // union of today's providers/caps.Capabilities and sessionagent caps, as one table
    Setup() Setup               // binary discovery, install/update recipe, login command, AuthStatus(ctx)
}

// Optional facets, discovered with As[T](h) / harness.With[T]():
type SessionAgent interface { ... }   // today's sessionagent.Adapter, minus the two-field structs (see below)
type Feed interface { ... }           // transcript → []sessionfeed.Entry, conversations, cursor; generic Turn type replaces CodexTurn
type LLM interface { ... }            // NewGenerator, NewQuerier, NewChatBackend, NewAgentClient, Models, ClassifyFailure
type PlanUsage interface { ... }      // Read(ctx) → generic buckets {id, label, used, limit, resets_at, layout hints}
type Analytics interface { ... }      // agentlog scanner for this harness's transcripts
type Coach interface { ... }          // instruction-file destinations (CLAUDE.md, AGENTS.md, …) and settings writers
type WorkbenchSetup interface { ... } // integrate/repair: hooks, skills, MCP entry, trust; Status() → one uniform part
type SlackLive interface { ... }      // prepare/binary/chat for Slack Live
```

Rules:

- **Per-module state, not two-field structs.** `Finders{Claude,Codex}` and `Homes{Claude,Codex}` become one `harness.Env` (config + overrides) passed to every facet; each module reads its own home/binary path from it (`agents.<id>.path`, `agents.<id>.home`). `sessionfeed.Dirs`, `Conversation.Codex bool`, `TranscriptModel(..., codex bool)` become `harness.ID` + the module's `Feed`.
- **Hooks are module-normalised.** Today each hook command is per-agent: the command itself hard-codes the kind (`readHookEvent(..., agentkind.Claude)` in `workbench_session_state`, `askguard`, `check`, `permission_wait`; `agentkind.Codex` in `hook_row`, the Codex half of `brief_session`). New hooks are written by `WorkbenchSetup` as `watchtower workbench hook --agent <id> <event>`; one `readHookEvent` takes the id from `--agent` and calls the module's `SessionAgent.Normalize`. **The old commands stay registered** (P3): each module declares its legacy command names in `SessionAgent.LegacyHookCommands()`, and `cmd` registers them as aliases that call the same generic handler with that module's id — the kind still comes from the command, exactly as today, so a repo whose hooks were never repaired keeps working with no guessing. The Codex-only command families (`workbench_session_state`, `workbench_check`, `workbench_askguard`, `hook_row`, `resync`, `session_probe`, `session_host_watch`) become generic over caps (`LaunchHooks`, `RolloutWatch`, and the existing `PermissionWait` and `StateEvents`).
- **Failures are typed by the module.** `providers.Failure` stays the generic type; `ClassifyFailure` lives in each module. Fallback (`provider-fallback.md`) reads only the typed result and `Caps.Quota`. `ReservePeer` (names "the other harness") becomes a lookup in the routing config's fallback list (`ai.fallback.peers`; absent, empty or `[claude, codex]` mean the default, with a byte-identical routing revision); the default config lists exactly Claude ↔ Codex, so behaviour is today's (P2). A harness enters the list only by the owner's edit, and only if it has the `LLM` facet and `Caps.Quota`.
- **Unknown ids never fall back to Claude (P1).** Today `providers.ByID` returns `registry[0]` (claude) for an unknown id. New rule: the empty legacy value maps to the configured default (still `claude` for old configs); an unknown non-empty id (a row written by a newer build, a removed module) is `harness.ErrUnknown` — shown as "unknown agent <id>", never silently run on Claude. This is a behaviour change only for corrupt/forward data, and it is tested.
- **Defaults.** `config/defaults.go` `DefaultAIProvider="claude"` and `default_agent=claude` stay as config defaults (data), resolved through the registry.

### The registry

- Each module has `func init() { harness.Register(New()) }`. `internal/harness/all` blank-imports every module; `main`, `cmd` and test mains that need the real set import `all`.
- `Register` panics on a duplicate id, an id not matching `^[a-z][a-z0-9-]{1,31}$`, or a module whose `Caps` promise a facet it does not implement (and vice versa). Panics are caught by a unit test before shipping.
- Order: registration order is the display order; `all` lists claude, codex, ollama first (today's order, D7).
- `agentkind` and `providers` registries become views over `harness` (kept as thin packages during the move so the existing completeness tests keep their entry points; deleted at the end of phase 0 or kept as views — plan decides by test churn).

### Data to Swift

One command, `watchtower agents --json` (schema versioned with `"v": 1`):

```json
{"v":1,"default_agent":"claude","default_provider":"claude",
 "harnesses":[{"id":"codex","label":"codex-cli","display_name":"Codex","product_name":"Codex CLI","tag":"Codex",
   "icon":"terminal","tint":"teal","docs_url":"…",
   "roles":{"session":true,"llm":true},
   "caps":{ /* full caps table, session + llm */ },
   "setup":{"found":true,"path":"/…","version":"…","install":{"brew_cask":null,"npm":"@openai/codex","native":null},
            "login":{"argv":["codex","login"]},"auth":{"state":"signed_in|signed_out|unknown","detail":"…"}},
   "session":{"input":{"submit":"\r","newline":"\n","settle_ms":120,"exact_draft":false},
              "transcript_lookup":"rollout","worktree_dir":".codex/worktrees","settings_dirs":[".codex"],
              "env_scrub":["CODEX_*"],"path_probe_dirs":["…"]},
   "plan_usage":{"has_usage":true,"title":"…","layout":"compact|grouped","notify":true},
   "copy":{"not_installed":"…","delete":"…","permission_prompt":"…","not_found_reason":"agent_not_found"}}]}
```

- **Launch as data, no new process per Claude start (D7):** each registry row carries a `launch` recipe — binary name, fixed args and placeholders (`{session_id}`, `{brief_file}`, `{model}`, `{resume_id}`, `{mcp_config}`) — filled by the module in Go when `agents --json` is built. Swift fills the placeholders and starts the binary itself, as it does for Claude today; the binary is found by Swift's existing path discovery (`path_probe_dirs` from the row). A module whose launch needs a per-start resolution declares `Caps.LaunchViaCLI` and Swift calls `workbench launch-args --agent <id>` for it — that is Codex today, unchanged. Claude keeps exactly today's launch path: no CLI call, and the recipe is also in the bundled JSON, so a broken or hung CLI cannot block a Claude start. The output of `launch-args` keeps its `{binary, path_prepend, args}` shape (`CodexLaunchArgs` → `AgentLaunchArgs` in Swift).
- **Integrate status:** `integrate status --json` gets `agents[]` — one uniform part per harness `{id, found, skill, mcp, group_prompt, state, trust_error, summary, notice, repair_argv}`. The old Claude top-level fields and `codex{}` keep being emitted, built by the two modules themselves (P3).
- **Plan usage:** `usage plans --json` returns provider-keyed buckets plus Go-computed menu-bar text; Swift stops naming plan tables.
- **Bundled fallback:** `agent_capabilities.json` is generated from the registry (`make gen-agents`, check in CI via `make gen-interface-check`-style diff) and bundled in the Kit; Swift uses it when the CLI cannot be run (first launch, missing binary). Mobile keeps reading it (and `phone_caps.json`) at run time.
- **Swift types become open:** `AgentKind`, `AIProvider`, `PlanUsageProvider` become string-backed structs (like the Kit's `OpenWireValue`) filled from the registry; static `.claude`/`.codex` constants stay **only in tests and in the generated fixture file** so ~99 test files compile unchanged. One `DataSessionAgent` replaces `ClaudeSessionAgent`/`CodexSessionAgent`. Capability-specific Swift code stays as code keyed by a cap or a data value, never by id, and carries neutral names — Swift has no module folders (D10), so nothing harness-named is left in Swift for the guard to excuse:
  - transcript readers and task-output files: keyed by the row's `transcript_lookup` value;
  - the claude.ai connector settings (`ClaudeAIConnectors*`, `ClaudeAIConnectorsSection`, `ChatEvent`/`ProviderCapabilities`/`ManagedPolicy` fields, 14 files today) become the generic "assistant connectors" feature behind `Caps.AssistantConnectors`: Go's Claude module reads and writes the connector file and serves the list as JSON (`chat connectors --json` / the chat socket event it already sends); Swift renders it with copy from the registry row. The old wire key in `ChatEvent`/policy JSON is decoded by a Go-side compat shim, so Swift sees only the neutral key;
  - coach destinations: see Database, migration 5.
- **Config:** `claude_path`/`codex_path` → `agents.<id>.path` (read-compat, P3: Load folds the old keys in memory and the new key wins when present, even as an explicit empty string; the old keys stay readable and are never removed). The copy into the file (`config.MigrateAgentPaths`, under the config writer lock) is called first by Task 10, together with the Desktop writing the new key; until then nothing writes the new key implicitly.

### Database

New migrations (latest on main is 00229), five in all:

1. **`terminal_sessions`** rebuild (one-transaction dance, `00150` pattern): drop the `kind IN ('claude','codex','shell')` CHECK and the `kind <> 'claude' OR claude_session_id IS NOT NULL` rule; rename `claude_session_id` → `agent_session_id`. Validation of `kind` moves to the writers (Go `db` layer and Swift query layer both validate against the registry; `shell` stays a built-in non-harness kind).
2. **`slack_live_status`** rebuild: drop `provider IN ('claude','codex')`.
3. **Plan usage:** new `plan_usage_status`/`plan_usage_samples` keyed by `provider`; copy `codex_plan_usage_*` rows in with `provider='codex'` and existing rows with `provider='claude'`; drop the Codex pair. (If the copy is large, the plan may split this into its own task; data volume is small — samples are capped.)
4. **agentlogdb** rebuild: drop `agent IN ('claude','codex')`.
5. **`coach_proposals`** rebuild: today's `destination` CHECK lists harness-named values (`claude_settings_allow`, `claude_md_user`, `claude_skill_user`, `codex_skill_user`, `codex_agents_md_user`, `codex_rules_allow`, `repo_claude_md`, `repo_agents_md`, `repo_claude_skill`, `repo_codex_skill`). They become neutral `(destination, harness)` pairs: `destination` ∈ {`session`, `procedure`, `chat`, `prompt_addition`, `pack_overlay`, `repo_workflow`, `instructions_user`, `instructions_repo`, `skill_user`, `skill_repo`, `settings_allow`, `rules_allow`} and a new nullable `harness` column (NULL for the non-harness destinations). The migration maps every old row (e.g. `claude_md_user` → `instructions_user`+`claude`, `repo_agents_md` → `instructions_repo`+`codex`). The Coach facet of each module says which destinations it supports and the file each one writes (`CLAUDE.md`, `AGENTS.md`, …). Same task changes every reader and writer: `internal/coach/signals.go`, every LLM-facing tool in `internal/tuning` (`tools_propose.go`, `tools_skills.go`: propose, `list_coach_proposals`, `list_skills`, `get_agent_instructions`, and any later one) — **the LLM-facing tool surface does not change**: one translator at the `internal/tuning` boundary maps today's values to the neutral pair on every input (schema enum, filters) and back on every output; the schema enums keep today's values (assembled from module fragments, byte-identical); the neutral pair lives only in the DB and in Go/Swift code below that boundary, the coach prompts in `internal/prompts/defaults.go` — **no prompt change, no version bump (D7)**: the LLM keeps seeing and answering today's destination values; the harness-named lines of the prompt move out of `defaults.go` into each module's Coach facet as fragments, and the assembled prompt is byte-identical to today's (`TestCoachPromptUnchanged` golden against the current text for Claude and Codex); the LLM's answer is mapped to the neutral pair in Go, the agentreport JSON, and Swift `CoachPresentation`/`AgentReport`/`AgentActionQueries` (label = registry copy + destination kind). Every proposal JSON (today's prompt keeps the old values) is mapped by the same table in Go before insert.

Mirror each into `internal/db/schema.sql`, `TestAllTablesExist`, the schema golden and the Swift test schema. Swift `GRDB` queries using `claude_session_id`, literal `kind IN (...)` and `kind = 'codex'` change in the same task.

## Failure modes (every new path)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Registry init | duplicate id / bad id / caps–facet mismatch | panic at init; never ships | `TestHARNESS01_RegisterRejects*` |
| Unknown id in a DB row or config | row from a newer build, removed module | `ErrUnknown`; UI shows "unknown agent <id>"; no Claude fallback; session row stays readable | `TestHARNESS02_UnknownIDNeverFallsBack` (Go), `AgentRegistryUnknownTests` (Swift) |
| `agents --json` | CLI missing, crash, timeout, bad JSON, `v` too new | Swift uses the bundled JSON, logs once, retries on next foreground; never an empty agent list | `AgentRegistryLoaderTests` (fail/timeout/bad-json/newer-v cases) |
| Bundled JSON stale vs CLI | app updated, CLI older (or reverse) | CLI wins when it answers; unknown fields ignored; missing fields fall back to bundled row | `AgentRegistryLoaderTests.mergeCases` |
| Claude launch from the recipe | `agents --json` failed or hung | Swift uses the recipe from the bundled JSON; launch never waits on the CLI | `TerminalLaunchTests.claudeStartsWithoutCLI`, `ClaudeLaunchArgvGoldenTests` (recipe-filled argv byte-equal to today's Swift-built argv) |
| `launch-args` for a `LaunchViaCLI` module (Codex) | CLI fails, exit 3 (not found) | unchanged from today: "not installed" card with install/login from data | `TerminalLaunchTests`, Go `TestLaunchArgs*` per module |
| Hook argv `--agent <id>` | old hook config (per-agent command, no `--agent`) in a repo not yet repaired | the old command is a registered alias that passes its module's id — same kind as today; `integrate` repair later rewrites the config | `TestHookLegacyCommandAliases` (every old command name resolves to its id and runs the generic handler; askguard stop and session-state through an old command produce today's output) |
| Hook argv `--agent <id>` | unknown id (module removed) | hook exits 0 with no effect and logs; never blocks the agent's turn | `TestHookUnknownAgent` |
| Migration rebuild (terminal_sessions, slack_live_status, plan usage, agentlogdb) | crash part-way, host closed | one `BEGIN IMMEDIATE … COMMIT` block; restart sees the old tables and re-runs | migration tests with an injected failure; `TestSchemaGolden` |
| Old Desktop/CLI reading the new DB | phone or older app talks to the hub; older Desktop on same DB | `claude_session_id` rename: Desktop and CLI ship in one bundle; the hub/phone never read that column (verified in plan task) — if any reader is found, keep a view column for one release | plan task "readers of claude_session_id" + `TestTerminalSessionsCompat` |
| Config key move `claude_path` → `agents.claude.path` | both keys present, conflicting | new key wins; old key is read only when new is absent | `TestConfigAgentPathMigration` |
| Integrate status shape | phone/old app expects Claude top-level + `codex{}` | both shapes keep being emitted, built by the modules (P3, no removal date) | `TestIntegrateStatusCompat` + golden |
| Coach destination rename (migration 5) | crash mid-rebuild; old prompt output with an old destination value; old row read by Swift | one-transaction rebuild; Go maps old values before insert and back on every LLM-facing read (tool filter and output); Swift reads only migrated rows (Desktop and CLI ship in one bundle) | migration failure-injection test, `TestCoachDestinationLegacyValues`, `TestCoachToolSurfaceUnchanged`, `CoachPresentationTests` over every (destination, harness) pair |

## Writers of the same data and who wins

| Data | Writers | Rule |
|---|---|---|
| `terminal_sessions.kind`, `agent_session_id` | Go `sessionstart` (workbench start, sub-sessions), Swift `TerminalCenter` (standalone terminals, resume), Go hook commands (session id from SessionStart) | Kind is written once at insert (insert-only, by whoever creates the row); `agent_session_id` is set by the hook (Go) and may be pre-minted by the launcher; last write wins only if the stored value is empty (`UPDATE … WHERE agent_session_id IS NULL OR agent_session_id = ''`) — same as today's `claude_session_id`. Both writers validate `kind` against the registry. |
| `agent_capabilities.json` | `make gen-agents` only (generated) | CI diff check; hand edits fail. |
| Agent registry in Swift | `agents --json` loader vs bundled JSON | CLI answer replaces the bundled snapshot atomically on the main actor; no partial merge per field except missing fields. |
| Plan usage rows | each module's `PlanUsage` poller (daemon), Swift never writes | one writer per `provider` key; the daemon's existing per-provider poll loop. |
| Hook config files (`.claude/settings*.json`, `~/.codex/hooks`, …) | the module's `WorkbenchSetup` (integrate/repair), the user, the harness CLI itself | unchanged from today: integrate merges its own entries and never removes foreign ones. |
| `config.yaml` `agents.<id>.*` | Until Task 10: CLI `config set agents.<id>.path` only (the Desktop writes only the legacy `claude_path`/`codex_path`; `config set` writes exactly the key it is given). From Task 10: Desktop settings and the migration of old keys too | existing config writer lock; new key wins over old whichever was written last, so until Task 10 a later legacy edit from the Desktop is ignored once the owner set the new key by hand. |

## The strict name guard (D4)

`TestHARNESS03_NamesStayInModules` (Go) and `HarnessNameGuardTests` (Swift):

- **Scans** every non-test source file outside `internal/harness/<id>/` (Go) and outside the generated fixture file (Swift).
- **Fails on:** a string literal equal to a registered id, label, wire agent or product name (case-insensitive); an identifier containing a registered id as a word (`codexHome`, `ClaudeFailure`); an import of `internal/harness/<id>` outside `internal/harness/all`; a struct field or map key named after an id.
- **Allowed without listing:** `internal/harness/<id>/**`, `internal/harness/all`, the generated Swift fixture, migration SQL files (history), `docs/`, test files.
- **No exception file.** The names that look unavoidable move into the modules instead:
  - the claude.ai connector feature: its code moves into the Claude module; the generic side sees only a neutral cap `assistant_connectors` and tool ids the module hands out;
  - old wire keys and shapes kept for compat (`claude_ai_*` cap key, integrate `codex{}`, `claude_not_found`): written and decoded only by module code, via the module's compat hooks;
  - stored coach destination values (`claude_md_user`, `repo_codex_skill`, …): renamed to neutral `(destination, harness)` pairs by migration 5 in W7 (migration SQL is history and outside the scan);
  - Swift harness-specific features (connectors, coach labels): neutral names and data from Go, see "Data to Swift";
  - user-visible copy: comes from registry data, never a literal.
- **Phase-0 ramp:** during phase 0 the guard runs with a baseline file that may only shrink (like LLMTRANSPORT-01 today); the last phase-0 task deletes the baseline file, and from then on the guard has zero allowlist and no exception file. A new harness is checked from its first commit.

LLMTRANSPORT-01 stays (its scenarios are the transport half of the conformance suite); its name scanner is superseded by HARNESS-03 and retired in the last phase-0 task **only after** HARNESS-03 covers a strict superset — see the guard section below; retiring it is an owner-approved change.

## Conformance suite

`internal/harness/conformance` runs, for every registered module and every facet it declares:

- the 24 LLM scenarios (batch/stream/chat) of today's `TestTransportSuite`, unchanged, plus typed-failure cells (quota, rate limit, overload, auth) per module;
- the 19 session scenarios (hooks normalisation, launch argv, not-found, composer, probe/watch);
- new feed scenarios: golden transcript → entries (owner/agent/subagent/event), truncated last line, unknown record, format-version mismatch → "unsupported format" entry;
- plan-usage: golden reader output → buckets;
- setup: install/login recipe present, `AuthStatus` on a fake home (signed in / out / unknown).

Every cell a module cannot pass must be declared `unsupported` in its caps with a reason; the suite fails on an undeclared gap. Claude/Codex/Ollama rows are byte-identical to today's goldens (D7).

## Parity contract for each new harness (D7)

Each harness spec must fill this checklist; every row that is not "same as Claude/Codex" is an owner decision recorded in that spec's Decisions, before its plan:

Workbench: install/update/not-found · sign-in status · launch with brief · app-chosen session id + resume · live status (working/idle/permission wait/error) · watchtower-workbench MCP per session · ask guard (stop hook) · typing into the terminal (send_to_session, prompt detection) · workchat feed + phone chat · subagent markers · session model + picker · permission card / approval mode · analytics, coach, session report · skills/instructions pack · multi-folder sessions and sub-sessions.
LLM: model list + effort · streaming text + tool events + MCP tools · images/PDFs · chat gate per tool call · sandboxed read-folder · isolated batch (no MCP/hooks) · warm session, interrupt, mid-turn input · usage ledger (tokens + cost) · typed failures for fallback · plan limits with reset times · consent text and policy allow-list.

Known gaps from recon (to be settled in each harness spec, listed here so they are not discovered late): no published transcript schema for agy, Copilot and OpenCode (golden-capture + version check); untyped quota errors for agy; no plan limits for OpenCode and Pi (provider-dependent); Copilot bills in AI credits, not USD; Pi has no approval system; agy always loads global `~/.gemini` hooks/MCP (isolated batch risk); Copilot has no sign-in status command.

## ACP kit contract (used by OpenCode, agy, Copilot)

`internal/harness/acpkit` wraps `github.com/coder/acp-go-sdk` (pinned exact version; pre-1.0):

- spawns the agent's ACP command (from the module), `initialize` (protocol v1, client fs/terminal declined), `authenticate` only by the module's choice, `session/new` with the per-call MCP servers (stdio; http only when advertised) and cwd;
- maps `session/update` (`agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `usage_update`) to `ai.StreamChunk`; `stopReason` to the generic result; JSON-RPC errors to a raw error the module's `ClassifyFailure` types;
- `session/request_permission` goes to the chat gate (same gate as Claude's per-tool-call gate); no gate configured → reject;
- usage: per-turn token counts come from a module hook reading `_meta` (agy `turnUsage`, OpenCode cost) — the kit never invents numbers; absent → `Caps.Usage=false` for that module;
- process lifecycle: one process per chat session (warm), killed with its process group on `Close`, on context cancel and on parent exit; a crashed agent ends the turn with a typed `transport_crashed` failure; restart is a new `session/new` (or `session/load` when the module says resume is shared).

Tests: a fake ACP agent binary (Go test helper) scripted per scenario; it runs under the conformance suite; process-group reaping in `t.Cleanup` per CLAUDE.md.

## Guard and inventory tests touched by phase 0

| Guard | Breaks? | Fix |
|---|---|---|
| `transporttest/guard_test.go` LLMTRANSPORT-01 (`adapterDirs` :28-37, `adapterFiles` :40-45, `llmtransport_allow.txt`) | yes — moved adapter paths fail `checkAdapterPaths` | **owner approval needed:** set `adapterDirs` to `internal/harness/*` (the same code moves, not a widening of what may name a harness); `NoTransportNamesOutsideAdapters`/`BaselineOnlyShrinks` keep their assertions and the baseline shrinks to zero during phase 0; `docs/inventory/llm-transport.md:12` path list updated in the same change. Retired in favour of HARNESS-03 only after HARNESS-03 proves a strict superset (its own self-test reproduces every LLMTRANSPORT-01 catch). |
| `TestLLMTRANSPORT01_SessionHarnessComplete`, `LLMHarnessComplete`, `CapsTableMatchesRegistry`, `ConstructorsCoverRegistry`, `WiringCoversRegistry`, `sessionagent/adapter_test.go:153`, `transporttest/caps_test.go:27`, `sessions_test.go:1136`, `matrix_test.go` | no, if `agentkind`/`providers` stay as views over `harness` and fixtures keep their paths | keep entry points; when `agent_capabilities.json` becomes generated, its path stays (`internal/sessionagent/`) or the tests read it through one constant — no assertion change |
| `llmusage/leaves_test.go:97,122` (pkg.Func exemptions) | yes — keys move | update keys to the new package paths in the moving task (same functions, same exemption) |
| `daemon/bgai_spawn_test.go:69` (pkg.Func exemptions) | yes | same as above |
| `hub/bgai_boundary_test.go:33` (import ban list) | silent gap | add `internal/harness/...` patterns in the first task; a self-test asserting the list covers every module dir |
| `devpack/workbench_watchman_guard_test.go:20` (allows only `sessionagent/claude.go`, `codex.go`) | yes | point at `internal/harness/claude/…`, `internal/harness/codex/…`; generalise to "any module's session file" with the same assertion |
| `cmd/sessionagent_entry_test.go:16` (pins package `sessionagent`) | yes if `Event` moves | `Event` moves to `harness`; the test pins `harness` instead (same assertion) |
| `agentlog/adapter_test.go:93` | no | — |
| `diagnostics/lines_config_test.go:400` | no (ReportName/ReportOption kept) | — |
| `inventory/guard_test.go:29` (every `path_test.go::TestName` in `docs/inventory` exists) | yes — ≥47 references to moving test files (agent-analytics, llm-transport, workbench, session-feed, plan-usage, chat, quick-connections, automations, watchman) | each moving task edits the inventory references in the same commit; test names unchanged |
| Swift `LLMTransportGuardTests` + `llmtransport_allow_swift.txt` | no (list shrinks) | widened by `HarnessNameGuardTests`; baseline shrinks to zero |
| Swift `AgentKindRegistryTests`, `AgentSessionCapsTests`, `SessionAgentTests`, `AgentInputProfileTests`, `TerminalSessionPolicyTests`, `ProviderCatalogRegistryTests` | yes — they compare Swift enums/adapters to Go files | rewritten as "decoded registry equals generated fixture" — same facts asserted (every Go kind/provider present with the same caps), new mechanism; listed for owner review |
| Kit `AgentSessionCapabilitiesTests`, `WorkbenchMirrorFixtureTests` (`phone_caps.json`) | no | — |
| Kit `PermissionAllowRuleTests`, `ActionOutboxTests`, `GoHubInteropTests` (`claude_not_found`) | yes if dirs/reasons become data | keep wire values (`claude_not_found`, `codex_not_found`) as accepted inputs; add generic `agent_not_found{kind}`; tests extended, not relaxed |

**Owner approval requested in this spec's review:** (1) LLMTRANSPORT-01 `adapterDirs` → `internal/harness/*` and the inventory path list; (2) the six Swift registry tests rewritten to decode-the-registry form; (3) LLMTRANSPORT-01's name scanner retired at the end of phase 0 in favour of HARNESS-03. Also P1–P3 from the Decisions section.

## Promises → tasks → tests

| Promise | Workstream (plan task) | Test |
|---|---|---|
| Interface + registry, panics on bad registration | W1 `internal/harness` core | `TestHARNESS01_*` |
| Unknown id never runs on Claude | W1 | `TestHARNESS02_UnknownIDNeverFallsBack` |
| Codex module (all Codex code in one package) | W2 | conformance (codex rows = old goldens), moved Codex tests green |
| Claude module | W3 | conformance (claude rows = old goldens), moved Claude tests green |
| Ollama module | W4 | conformance (ollama/runtime-b rows) |
| Hooks generic (`--agent <id>`, legacy commands as aliases) | W5 | `TestHookLegacyCommandAliases`, `TestHookUnknownAgent`, session suite |
| Lists, defaults, routing (fallback list = Claude ↔ Codex by default), policy from registry | W6 | HARNESS-03 baseline shrink; routing/policy tests unchanged; `TestFallbackDefaultPairOnly` (a registered third LLM harness is never picked without a config edit) |
| DB migrations (5, incl. coach destinations with every reader/writer) | W7 | migration failure-injection tests, `TestCoachDestinationLegacyValues`, `TestCoachPromptUnchanged`, `TestCoachToolSurfaceUnchanged` (goldens of every tool `internal/tuning` registers — schema and output — for Claude and Codex, before vs after the migration; filters by every old value return the migrated rows; a self-test fails if a registered tool is missing from the golden set), `CoachPresentationTests`, schema golden, Swift test schema |
| `agents --json` with launch recipes, `launch-args` for `LaunchViaCLI` modules, integrate `agents[]`, plan-usage generic JSON, generated `agent_capabilities.json` | W8 | goldens + compat tests listed in Failure modes |
| Swift data-driven (open types, `DataSessionAgent`, registry loader, launch from recipe, settings keys, assistant connectors from Go JSON) | W9 (Swift lane, depends on W8) | `AgentRegistryLoaderTests`, `ClaudeLaunchArgvGoldenTests`, `TerminalLaunchTests.claudeStartsWithoutCLI`, rewritten registry tests, `make test-swift` |
| Strict guard, baseline to zero | W10 (last) | `TestHARNESS03_*`, `HarnessNameGuardTests` with empty baseline |
| Conformance suite over all modules | W11 (alongside W2–W4) | the suite itself + "undeclared gap fails" self-test |
| ACP kit | W12 (first track after phase 0, own spec/plan section with OpenCode) | fake-ACP-agent scenarios |

Parallelism (D8, one sub-session per track): W1 first; then W2, W3, W4 and W11 in parallel lanes; W5–W7 after W2/W3; W8 after W5–W7; W9 (Swift) after W8; W10 last. After phase 0: one track per new harness (OpenCode with W12 first, then agy, Copilot, Pi), each starting with its own spec and live captures on a signed-in CLI.

## Left to the builder

- Exact facet method sets (start from today's `sessionagent.Adapter` 20 methods and `transportWiring` fields; keep signatures where they are generic).
- Whether `agentkind`/`providers` survive as views or are deleted at the end (decide by test churn; behaviour identical).
- File-by-file move order inside W2/W3 (keep each commit green).
- Swift copy templating details (strings come from `copy` in the registry row).
