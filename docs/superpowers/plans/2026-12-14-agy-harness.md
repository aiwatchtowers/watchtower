# Antigravity CLI (`agy`) harness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Google's Antigravity CLI (`agy`) as a harness module — a workbench session agent (live TUI + Go transcript reader), agy analytics, agy plan limits and an app-wide LLM transport over ACP — with zero Swift lines that name it.

**Architecture:** One package `internal/harness/agy` implementing the phase-0 facets (`Setup`, `SessionAgent`, `Feed`, `WorkbenchSetup`, `Coach`, `Analytics`, `PlanUsage`, `LLM`), one registration line in `internal/harness/all`, its fixtures and goldens. The LLM facet rides the OpenCode track's `internal/harness/acpkit`; onboarding and Settings show agy through the OpenCode track's registry-driven grid. Facets that are too thin today (`Feed`, `Analytics`, `Coach`) grow additively in the task that first needs the method, with Claude and Codex implementing it over their existing code.

**Tech Stack:** Go 1.26 (module `watchtower`), `database/sql` over SQLCipher, ACP via `acpkit` (`github.com/coder/acp-go-sdk`, pinned by the OpenCode track), SwiftUI/`WatchtowerCore` for U1 tests only.

**Spec:** [docs/superpowers/specs/2026-12-13-agy-harness-design.md](../specs/2026-12-13-agy-harness-design.md) (target #2853, implementation target #3033). Parent: [harness modules design](../specs/2026-12-13-harness-modules-design.md) and its [phase-0 plan](2026-12-13-harness-modules-phase0.md). Sibling: [OpenCode harness design](../specs/2026-12-13-opencode-harness-design.md) (track #3013: `acpkit` K1–K4, onboarding grid U1).

## Global Constraints

- Harness code lives only in `internal/harness/agy` (Go) — no Swift line names `agy` (spec D7, parent goal 6). A generic host change made for agy is module-neutral and covers Claude/Codex unchanged.
- Claude/Codex/Ollama/OpenCode behaviour, rows, prompts, routing and UI unchanged (D6); every golden diff is limited to `agy` lines.
- Workbench sessions are native TUI + transcript reader; no ACP in a session (D5).
- ID `agy`, label `agy`, display name `Antigravity`, product name `Antigravity CLI`, wire agent `agy`, policy id `agy`, provider row id `agy`, registration after `opencode` in `internal/harness/all`.
- Launch always passes `--mode accept-edits` (P5). Session id comes from `SessionStart.conversationId`; resume `agy -r <id>` (P3).
- No permission-wait state; open tool call holds a pasted Return (P2), a subagent's call too. `permission_wait: false`.
- Watchman takes and starts no agy session (`Caps.Unguarded: true`, P9). Before the run's first hook nothing is submitted, and the row says "May be waiting in the terminal" (`start_prompts`, P10).
- Every LLM call, chat and background, only under a private config root of its own process (P4, decision #607), removed after the process; otherwise refused typed `unsupported`, background AI paused, never a silent fallback.
- Not a default fallback peer (P6); no Slack Live (P7); coach writes `AGENTS.md` blocks and `~/.gemini/GEMINI.md`, never a repo `GEMINI.md` (P8).
- Never read agy's keychain item or call Google's usage endpoint; store only parsed numbers + fixed reason codes (`timeout`, `failed`, `format`, `no_plan`).
- Goldens are redacted (no ids, emails, home paths, tokens, no name of the account's plan) and stamped with `agy --version`; this repository is public.
- Inner loop only for touched packages; every task also runs the guard suites: `go test ./internal/transporttest/... ./internal/providers/... ./internal/inventory/... ./internal/harness/...` and `go test ./cmd -run 'LLMTRANSPORT01|Wiring|SessionAgentEntry'`. Full gate once before the track merges into `feature/harness-modules`.
- Every review runs `codex-review` on the same diff next to the Claude reviewer — each task's review in the SDD lanes and the track gate's branch review alike; findings of both are triaged together.
- Tests that start a fake `agy` (a script in `t.TempDir()`, or the K4 fake ACP agent) kill its process group and wait for it in `t.Cleanup`, on timeout paths too. No wall-clock waits: fake clocks / context cancellation.
- One new migration only: S2's main-DB column `terminal_sessions.agent_open_tools` (module-neutral; the next free number above main's highest when S2 starts, and again when the track merges). Phase 0 and the OpenCode track branch from the same umbrella and may take the same number: the branch that merges into the umbrella later renumbers its file to the umbrella's next free number before the merge (rename the file, rerun `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db/` on the merged tree — goose panics on a duplicate version, so a missed renumber fails there, never silently). Lanes inside this track take no other number. Everything else rides on phase-0 Task 8 (the `kind` and `agent` CHECKs dropped). If Task 8's `00004_agent_open.sql` or the `terminal_sessions.kind` drop is missing when a task starts, the task is blocked, not worked around. Analytics adds no agentlog migration: A1 writes through today's `ApplyAgentLogBatch` (file `read_offset` compare-and-set + events upserted by their `key`).

## Review Focus

1. **The owner runs `agy` by hand in an integrated bench folder** — the folder's `.agents/hooks.json` fires; the hook must be a silent no-op (exit 0, no write) when `WATCHTOWER_TERMINAL_SESSION_ID` is unset. Pinned by `TestAgyHookNoopOutsideWatchtower` (S2).
2. **agy auto-updates and changes its transcript schema or hook payload** — unknown lines must degrade to one "unsupported format" entry and an unknown hook event to a no-op, never a crash or a wrong state. Pinned by `TestAgyFeedUnknownRecord` (S4) and `TestAgyNormalizeUnknownEvent` (S2).
3. **The owner edits `.agents/hooks.json` while integrate runs** — integrate must re-read and merge once, then give up with "folder changed while integrating", never drop the owner's entries. Pinned by `TestInstallAgy_ConcurrentEditMergedOnce` (S2).
4. **Signed out between `AuthStatus` and a background ACP call** — typed `auth`, no browser, no retry storm. Pinned by `TestAgyClassifyFailure/auth` and `TestAgyNoBrowserFromBackground` (L1).
5. **Onboarding with Claude ready and agy also ready** — Claude stays preselected (D6). Pinned by `OnboardingAgentChoiceTests.testClaudePreselectedWithAgyReady` (U1).

## Dependencies and order

| Task | Depends on | Lane |
|---|---|---|
| L0 live captures | none (sign-in-free items now; signed-in items after ask #2616) | — |
| S1 skeleton, registration, Setup | phase-0 T3, T5, T6, T7, T8, T9, T10 (#2977), T11 (#2978); L0-11 | A |
| S2 hooks, install, Normalize, P2, guards | S1; L0-2, L0-5, L0-7 | A |
| S3 launch recipe + resume | S1; L0-4 (OpenCode S3 if it already added `LaunchRecipe.Optional`) | B (parallel to S2) |
| S4 feed reader | S1, S2 (stored transcript path); L0-3 | A |
| S5 input profile | S1; L0-6 | B |
| S6 coach + skills | S1, S2 (skill install) | B |
| S7 conformance + suite session rows | S2–S6 | A |
| A1 analytics importer | S2, S4; L0-3; phase-0 T8 (`00004_agent_open`) | A |
| A2 session report + coach signals | A1 | A |
| Q1 plan-usage reader + quota classifier | S1; phase-0 T8; L0-12, L0-13 | C |
| L1 LLM facet over acpkit | S1, Q1 (owns `failure.go`); OpenCode K1, K2, K3, K4 (#3013); L0-1, L0-8, L0-9, L0-10, L0-14 | C |
| L2 provider row, caps, wiring, policy, consent | L1 | C |
| L3 transport-suite LLM rows + golden | L2 | C |
| Q2 card, menu bar, `Caps.Quota` flip | Q1, L2; phase-0 T9 | C |
| U1 onboarding / Settings / shots | S1, L1 (no-plan reason), L2, Q2; OpenCode U1 | Swift |
| U2 docs, guide, inventory | all above | — |

Merge order into the umbrella: the track merges as one branch `wt/harness-agy` after U2 and the full gate (`TestLLMTRANSPORT01_*Complete` are red until A1 + L3, so no partial merge). Lanes A/B/C run in their own worktrees branched from `wt/harness-agy` and merge back locally.

---

### Task L0: Live captures and spec facts

**Depends on:** none. Signed-in items wait for ask #2616 (owner runs `agy login`).

**Files:**
- Create: `internal/harness/agy/testdata/l0/*` (redacted goldens, `VERSION`), `internal/harness/agy/testdata_redaction_test.go` (package `agy_test`, build-only file until S1 creates the package — it lands with S1 if the package does not exist yet)
- Modify: `docs/superpowers/specs/2026-12-13-agy-harness-design.md` (unverified cells → facts; a killed promise → new spec round)

- [ ] **Step 1: Sign-in-free captures** (L0-11, L0-6, signed-out halves of L0-1/2/4/8/10/12): `agy --help` and every subcommand's help, install/update source, TUI start signed out (tmux, throwaway `HOME`), `agy acp` `initialize` + signed-out `session/new` error, `agy models` / `agy usage --json` signed out. Never touch the owner's `~/.gemini`.
- [ ] **Step 2: Signed-in captures** after ask #2616: L0-1 (ACP config options, `session/update`, `_meta.antigravity.turnUsage`, auth/quota/rate-limit/unknown-model errors, PDFs, `--sandbox`, mid-turn input), L0-2 (hook stdin per event, exit codes, `PreToolUse` deny, project hooks trust), L0-3 (`transcript_full.jsonl` and `transcript.jsonl` schema, tokens, subagent lines, flush timing), L0-4 (prompt arg, `-r` on a closed conversation, update notice), L0-5 (`Stop` continue), L0-7 (MCP child env), L0-8 (`--gemini-dir`/`--app-data-dir`/`HOME` private root keeps the keychain sign-in), L0-9 (stdio MCP in `session/new`), L0-10 (`agy models`), L0-12 (`agy usage --json` signed in), L0-13 (quota error TUI + ACP), L0-14 (a Google account with no paid plan — Gemini CLI's free tier for individuals closed on 2026-06-18: what `login --status`, `agy models`, `agy usage --json` and a first ACP turn say; if no such account is at hand, the row is a declared gap and U1 shows the generic failed-check reason). All in a scratch project; the owner's global config untouched.
- [ ] **Step 3: Redaction test** `TestAgyGoldensRedacted`: walks `testdata/`, fails on `/Users/<not "user">/`, an email address, a UUID other than the zero UUID, a string matching `ya29\.|AIza|eyJ` (OAuth/API-key/JWT shapes), and the name of the account's plan (beside the email, or in agy's quota header). Run `go test ./internal/harness/agy -run TestAgyGoldensRedacted` → PASS.
- [ ] **Step 4: Spec update.** Each unverified cell becomes the captured fact with its golden path. If L0-2 says no deny, L0-5 no continue or L0-8 no isolation, mark the row a declared gap and file a new spec round (`ask_owner kind=review doc_type=spec`) before the affected task starts (S2 for L0-2/5, L1 for L0-8).
- [ ] **Step 5: Commit** `test(agy): L0 live captures, redacted goldens (#3033)`.

---

### Task S1: Module skeleton, registration, Setup

**Depends on:** phase-0 T3, T5–T11 merged into the umbrella (T10 #2977, T11 #2978 still open on 2026-12-14); L0-11.

**Files:**
- Create: `internal/harness/agy/module.go`, `setup.go`, `setup_test.go`, `module_test.go`
- Modify: `internal/harness/all/all.go` (import + `shownFirst`/display order after `opencode`), `internal/harness/all/all_test.go` (`displayOrder`), every `register_test.go` that imports the codex module, `internal/transporttest/adapters_test.go`, `internal/transporttest/matrix_test.go`, `internal/transporttest/guard_test.go` (`adapterDirs`), `internal/llmusage/leaves_test.go` (`knownNonLLMExec`: `--version`, `login --status`), generated `agent_capabilities.json` + Kit copy (`make gen-agents`), `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`, `internal/hub/slices/sources/terminal_session_test.go`, Swift frozen lists only where phase-0 T10 left a literal (`AgentKindRegistryTests`, Kit `AgentSessionCapabilitiesTests`, `WorkbenchMirrorFixtureTests.testOpenWireValuesAreFrozen`, `AgentRegistryUnknownTests` fixtures)

**Interfaces:**
- Consumes: `harness.Register`, `harness.Harness`, `harness.Setup`, `harness.Env`, `harness.Install`, `harness.AuthState`.
- Produces: `package agy`; `const ID harness.ID = "agy"`; `type module struct{}` registered in `init()`; `func (module) Setup() harness.Setup` returning `setup{}` with `Binary(e harness.Env) (path, bare string)` (config `agents.agy.path` when it names a file, else PATH and the probe dirs, bare `agy`), `InstallRecipe() harness.Install` (L0-11 commands), `LoginArgv() []string` = `["login"]`, `AuthStatus(ctx, e) harness.AuthState`; `Caps()` with `Analytics: false`, `Quota: false`, `PermissionWait: false`, `AppSessionID: false`, `AssistantConnectors: false`; `Info()` per Global Constraints; `const authStatusTimeout = 5 * time.Second`.

- [ ] **Step 1: Failing tests.** `TestAgyAuthStatus` table over a fake `agy` script in `t.TempDir()`: exit 0 → `AuthSignedIn`; exit 1 → `AuthSignedOut`; exit 2 → `AuthUnknown`; script that blocks forever + cancelled context → `AuthUnknown` within the test's fake deadline and its process group gone (`syscall.Kill(-pgid, 0)` returns `ESRCH`); no binary → `AuthNotInstalled`. `TestAgyBinaryPrefersConfigPath`: `agents.agy.path` naming a file wins over PATH; naming a directory falls back to PATH. `TestAll_RegistersInDisplayOrder` with `agy` after `opencode`.
- [ ] **Step 2:** `go test ./internal/harness/agy ./internal/harness/all` → FAIL (package missing).
- [ ] **Step 3: Implement** the module and Setup; `AuthStatus` runs `login --status` in its own process group (`Setpgid`), kills the group on context end, never parses stdout beyond the exit code. Add the import to `all.go`.
- [ ] **Step 4: Registry-driven fixtures.** `make gen-agents`; add the `agy` row to `phone_caps.json` by hand; add an `agy` session id to `TestSessionPublishesItsPhoneCaps`; add `agy` to the frozen Swift lists where literal (additions only). `TestConfigSet_DefaultAgentIsValidated` / `TestMCPWorkbenchMode_AgentFlagLabelsComments` get their text from the registry (no edit if OpenCode S1 already made it data).
- [ ] **Step 5: Guards:** `go test ./internal/harness/... ./internal/sessionagent/... ./internal/transporttest/... ./internal/llmusage/... ./internal/hub/slices/sources/...`, `go test ./cmd -run 'SessionAgentEntry|ConfigSet_DefaultAgent|MCPWorkbenchMode'`, `make kit-test FILTER='AgentSessionCapabilitiesTests|WorkbenchMirrorFixtureTests'`, `make test-swift FILTER='AgentKindRegistryTests|AgentRegistryUnknownTests'`. Expected: all PASS except `TestLLMTRANSPORT01_SessionHarnessComplete`/`_LLMHarnessComplete`, which stay red on this branch until A1/L3 (record the failing cells; no cell other than agy's may fail). `TestHARNESS02_UnknownIDNeverFallsBack` stays green.
- [ ] **Step 6: Commit** `feat(agy): module skeleton, registration, Setup (#3033)`.

**Failure tests:** binary missing (not installed), `login --status` hang (group kill, unknown), exit other than 0/1 (unknown). **Restart:** no state. **Writers:** none.

---

### Task S2: Hooks, per-folder install, Normalize, open tool calls (P2), ask guard, no Watchman (P9)

**Depends on:** S1; L0-2, L0-5, L0-7 (a declared gap from L0-2/L0-5 goes to the owner first).

**Files:**
- Create: `internal/harness/agy/normalize.go`, `normalize_test.go`, `workbench_install.go`, `workbench_install_test.go`, `toolwindow.go`, `toolwindow_test.go`
- Create: `internal/db/migrations/<next free>_terminal_open_tools.sql` (`ALTER TABLE terminal_sessions ADD COLUMN agent_open_tools TEXT;` Down drops it), mirrored in `internal/db/schema.sql` with a column comment, snapshot + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` regenerated (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`)
- Modify: `internal/db/terminal_sessions.go` (`ApplyToolChange(id int64, c ToolChange, at time.Time) error`: read, change and write the map in one write transaction; `OpenTools(row, since time.Time) (open bool)`), `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/TerminalSessionQueries.swift` + the `TerminalSession` model (`agentOpenTools: String?`), `cmd/workbench_check_test.go`, `cmd/workbench_askguard_modes_test.go` (agy payload cases), `cmd/workbench_session_state_test.go` (`TestHookCwdTable` agy row if literal), `internal/sessionhost/deliver.go` + `deliver_test.go` (generic "a tool call is open" gate, module-neutral), `WatchtowerDesktop/Sources/…/TerminalCenter+Submit.swift` twin + `TerminalCenterSubmitTests`, `internal/devpack/workbench_watchman_guard_test.go` (allow-list only if literal), `internal/harness/agy/module.go` (`Unguarded: true`), `internal/watchmangoal/handover_test.go` and `internal/watchmanact/unguarded_test.go` (agy cases), `docs/inventory/workbench.md` (PROJ-12 agy paragraph — approved through spec P2)

**Interfaces:**
- Consumes: `harness.SessionAgent`, `harness.Event`, `harness.HookEvents()`, `harness.WorkbenchSetup`.
- Produces: `func (module) Normalize(raw []byte) (harness.Event, error)` mapping `SessionStart` → `Event{Kind: EventRunMark, AgentSessionID: conversationId, TranscriptPath: transcriptPath}`, `PreInvocation` → the same run mark, id and path, plus working (after `-r` it is the first event of the run), `PreToolUse` → working + `ToolOpen`, `PostToolUse` → `ToolClose`, `PreInvocation`, `PostInvocation`, `SessionStart` and `Stop` → `ToolCloseConversation`, `Stop` with `fullyIdle: true` → `ToolCloseAll`, `Stop` → idle / failed from `terminationReason`, `fullyIdle`, `error`; an event with `conversationId` ≠ `rootConversationId` (a subagent) → `EventIgnored` for id, path and state, but with its `Tools` change (its own `Stop` closes its own conversation only, whatever `fullyIdle` says); unknown `hookEventName` → `Event{Kind: EventIgnored}`, nil error. `func (module) HookConfigPaths(folder string) []string` = `.agents/hooks.json`, `.agents/mcp_config.json`. `func InstallWorkbench(folder string, e harness.Env) (Report, error)`. A generic `Tools *ToolChange` on `harness.Event` (nil = the event says nothing about it; the host applies it for every `Kind`, `EventIgnored` too): `type ToolChange struct{ Op ToolOp; Conversation, Step string }`, `ToolOp` = `ToolOpen | ToolClose | ToolCloseConversation | ToolCloseAll`, `Step` = `stepIdx`. A new column `terminal_sessions.agent_open_tools TEXT`: JSON `{"<conversationId>": {"<stepIdx>": "<open time>"}}`, times in the `agent_state_at` format, NULL = nothing open. The session host sends `ToolCloseAll` on the process exit and `ToolCloseConversation` for the row's own conversation on an `Interrupt`. Readers count a call only when it was opened after the current process started; a map that does not parse counts as open (the Return is held) and is replaced by the next `ToolCloseAll`. `func NewPuller() sessionagent.Puller` (`internal/harness/agy/feed_turn.go`, the pattern of `internal/harness/copilot/feed_turn.go`): `LastTurn` reports `Aborted` when the last step is `CANCELED`, or `ERROR` with "user denied permission"; `At` = the file's modification time (a step's `created_at` is its start, older than its `PreToolUse` hook). `Stop` with `fullyIdle: false` → working: agy goes on by itself when its subagent reports. Read by `sessionhost` (Go) and `TerminalSessionQueries` (Swift, `WatchtowerCore`); the phone does not read it. Claude's `needsApproval` path is untouched.

- [ ] **Step 1: Failing tests (Go):**
  - `TestAgyNormalize` per event from the L0-2 goldens; `TestAgyNormalizeUnknownEvent` → `EventIgnored`, nil; empty input → `io.EOF`; non-object → error.
  - `TestAgyHookNoopOutsideWatchtower`: `watchtower workbench hook --agent agy session-state` with stdin a `SessionStart` golden and no `WATCHTOWER_TERMINAL_SESSION_ID` → exit 0, empty stdout, zero DB rows changed.
  - `TestAgyHookExitNeverBlocks`: golden of the installed command line uses agy's non-blocking exit (L0-2) and the command fails open when `watchtower` is missing.
  - `TestAgyToolWindowClosedByStop`, `TestAgyToolWindowClosedByExit` (session host sees process exit → flag cleared), `TestAgyToolWindowNotInheritedByNextRun` (a call opened before the process start does not count), `TestOpenTools_OlderCloseKeepsNewerCall` (`internal/db`: a `ToolCloseConversation` stamped before a call was opened keeps that call), `TestOpenTools_UnreadableHolds`, `TestMigrationOpenTools_UpDown` (goose up/down on a copy of the previous schema; existing rows read NULL).
  - `TestProj12_AgyAnswerHeldWhileToolOpen` (`internal/sessionhost`): answer pasted, Return held while open, sent on close if gates still pass, dropped if the owner typed meanwhile.
  - `TestInstallAgy_MalformedFileUntouched` (bytes identical, report "needs repair"), `TestProj04_AgyInstallKeepsOwnerHooks` (tracked file: own entries merged, foreign kept, no exclude line), `TestInstallAgy_CreatedFilesExcluded` (files integrate created and git does not track → one line each in the file `git rev-parse --git-path info/exclude` names, so a linked worktree writes the common one; second run adds no duplicate; a folder outside git → no exclude, no error; exclude write fails → files kept, report says "couldn't hide the files from git"), `TestInstallAgy_Atomic` (fault-inject the rename of the second file: MCP file written, hooks file absent → status reports "hooks missing"; hooks file is always written last), `TestInstallAgy_ConcurrentEditMergedOnce` (file changes between read and rename once → merged; changes twice → error "folder changed while integrating", file holds the owner's last bytes), `TestInstallAgy_SkillBytesEqualClaudeCopy`, `TestInstallAgy_Idempotent` (second run → no diff).
  - `TestAgyNoSessionStartFeedWaits`, `TestAgyNoSessionStartResumeFresh` (row without `agent_session_id`).
  - From the `tui-1.6.4` goldens: `TestAgyLastTurnInterrupted` (answer, tool, declined; a new turn after the cancel → not aborted), `TestAgyInterruptNewerThanItsToolHook`, `TestAgyLastTurnUnreadable`, `TestAgyLastTurnUnknownErrorIsNoInterrupt`, `TestAgyToolWindowClosedByInterrupt`, `TestAgyNormalizeSubagentKeepsTheRow` (`hooks_subagent_turn`: id, path and state unchanged), `TestAgySubagentToolHoldsReturn`, `TestAgySubagentPromptAfterParentStop` (parent `Stop` `fullyIdle: false`, then the subagent's `PreToolUse` without its `PostToolUse` → held), `TestAgyParentEventKeepsSubagentCall`, `TestAgyParallelToolCalls`, `TestAgyFullyIdleStopClosesAll`, `TestAgyOpenToolsConcurrentWriters` (two conversations' hooks at once → both changes kept), `TestAgyStopNotFullyIdleStaysWorking`, `TestAgyRunMovesToTheNewConversation` (a `PreInvocation` with another root id moves the row).
  - Ask guard: an agy `Stop` payload case in `workbench_askguard_modes_test.go` (`decision: continue`, captured). Watchman (P9): `TestWatchmanTakesNoAgySession`: arming the session is refused with `ErrUnguarded`, a start by Watchman with `agent_unguarded`, an armed target does not cover it; no hook of ours answers `PreToolUse` with a decision.
- [ ] **Step 2: Swift twin failing tests** `TerminalCenterSubmitTests.testAnswerHeldWhileToolOpen` (fixture row with `agent_open_tools` set, once for the row's conversation and once for another one; no `agy` name in Sources), `TerminalSessionQueriesTests.testOpenToolsRead` (NULL, set, opened before the run, unreadable).
- [ ] **Step 3: Implement.** Install: read → parse (stop on error) → merge own entries keyed by command suffix `workbench hook --agent agy` / the MCP entry name → write temp + rename; compare size+mtime before rename, re-merge once, else error. MCP file first, hooks file last. Hook command gated on `WATCHTOWER_TERMINAL_SESSION_ID`.
- [ ] **Step 4:** `go test ./internal/harness/agy ./internal/sessionhost ./internal/devpack ./internal/workbench/... ./internal/db/`, `go test ./cmd -run 'Workbench|AskGuard|HookCwd|Watchman'`, `make test-swift FILTER='TerminalCenterSubmitTests|TerminalSessionQueriesTests'`, `make kit-test FILTER=WorkbenchMirrorFixtureTests` (the Kit's `TerminalSessionState` decoder must ignore the new column), `make lint-swift` → PASS.
- [ ] **Step 5: Commit** `feat(agy): hooks, per-folder install, open tool calls hold the Return (#3033)`.

**Failure tests:** host closes mid-session (hooks write through the CLI; covered by S7 reattach cell), install fails part-way (`_Atomic`), restart (`_NoSessionStartResumeFresh`), `PostToolUse` lost (`_ClosedByStop/Exit`). **Writers and race winner:** `agent_session_id` — hook only: the first `SessionStart` or `PreInvocation` fills it, another root conversation in the same terminal replaces it (`TestAgyRunMovesToTheNewConversation`); state — last event by `agent_state_at` wins; `agent_open_tools` — the hooks of the main conversation and of each subagent, and the session host (process exit, `Interrupt`); every write changes the map inside one write transaction, and a close of many removes only calls opened before its event. A late `PreToolUse` that lands after the exit clear adds its call again, so the readers count it only while the session's agent process is alive (`sessionhost` knows; Swift delivers only into a terminal whose agent process it has running, so a dead session is never held) and a later run does not count a call opened before its start — `TestToolOpen_LateSetAfterExitIgnored` (exit clear, then a `PreToolUse` set → delivery not held, the row reads not-held after reopen); Swift only reads it; `.git/info/exclude` — integrate only, appends a line only when it is absent (two integrates at once may both append: the duplicate line is harmless and the next run does not add a third); folder files — integrate vs owner vs agy: owner's foreign entries always win, integrate gives up after one re-merge.

---

### Task S3: Launch recipe, resume, folder trust, start prompts

**Depends on:** S1; L0-4. If OpenCode's S3 already added `LaunchRecipe.Optional`, reuse it and skip Step 3's struct change.

**Files:**
- Create: `internal/harness/agy/launch.go`, `launch_test.go`, `trust.go`, `trust_test.go`
- Modify: `internal/harness/facets.go` (`PrepareInput.Folder`, `PrepareInput.MainFolder`) and `internal/sessionstart/prepare.go` (fills both; `MainFolder` from `devpack.MainCheckout`, "" when not a linked worktree)
- Modify: `internal/harness/harness.go` (`LaunchRecipe.Optional [][]string`), `cmd/agents_json.go` (emit `optional`), `internal/harness/harness_test.go` / `launch_recipe_test.go`, Swift launcher (`WatchtowerCore/…/AgentLauncher.swift`) + its test, `internal/tower/api` type if the recipe crosses it (then `make gen-interface`)
- Modify (P10): `internal/harness/sessioncaps.go` (`StartPrompts bool` `json:"start_prompts,omitempty"`: the agent can stop at a prompt of its own before its first hook), `make gen-agents` + Kit copy, `WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionStatePresentation.swift` (`caption` and `shortCaption` of `.running`) + `SessionStatePresentationTests`

**Interfaces:**
- Produces: `LaunchRecipe{Binary: "agy", Args: ["--mode","accept-edits"]}` plus `-r <id>` on a resume, through `workbench launch-args`; no `--model` (spec D11, ask #3233) plus the brief through `-i <text>` (L0-4: `--prompt-interactive`, no positional prompt; the launcher reads `{brief_file}` into the argument; the stored transcript is checked before `-r`: agy opens an empty conversation for an unknown id without an error); an empty id drops the session flag.

- Produces: `(Module).PrepareSession` (facet `harness.SessionPreparer`): folder trust only, returns no env and never an error of its own: a launch does not fail for it. In `trust.go`: `func copyTrust(ctx context.Context, settings, record, folder, mainFolder string) error` and `func pruneTrust(ctx context.Context, settings, record string) ([]string, error)`; `CleanupFiles` calls `pruneTrust`, and `PrepareSession` calls it before `copyTrust`. `record` = `<config.AppSupportDir()>/agy-trust.json`, one for all workspaces because agy's file is one per user, `[{"path","main"}]`, 0600, lock file `agy-trust.lock` beside it, wait at most 5 s, then nothing is written. The caller passes the folder in, so a test never uses the real one.
- Start prompts (P10): agy's row has `StartPrompts: true`. A live row with no hook in this run (`.running`) then reads "May be waiting in the terminal", short "Check terminal"; without the capability it stays "Running". Holding lines before the first hook is today's shared gate (`sessionline.GateWith`, `sessionline.Vouch`, Swift `hasHookState`): S3 adds agy's tests and no new gate; agy's launch must write no run mark of its own, the first hook does.
- Rules (spec D10): both paths are compared and written with links resolved; `copyTrust` writes only when `mainFolder` is in `trustedWorkspaces` and `folder` is not; the record is written before `settings.json`; every other key keeps its bytes (`json.RawMessage`, key order kept); the file is read again right before the rename, one more merge on a change, then give up; a linked `settings.json` is written at its target, with its mode kept. `pruneTrust` removes a recorded path when the path does not exist and its main folder does, or when its main folder is no longer in `trustedWorkspaces` (the owner took the trust back); it never touches a path that is not in the record.
- Tests use a temporary HOME; no test and no subagent touches the real `~/.gemini`.

- [ ] **Step 1: Failing tests:** `TestAgyTrustCopied` (one entry added, other keys byte-equal, a second launch changes nothing), `TestAgyTrustOnlyFromATrustedMain`, `TestAgyTrustForgedWorktreeLink` (a `.git` file naming a trusted repository that does not name it back → nothing), `TestAgyTrustUnreadableSettings` (missing, broken, list of numbers, read-only folder), `TestAgyTrustCrashBetweenWrites`, `TestAgyTrustSettingsChangedMeanwhile` (changed once → merged; twice → given up, the other writer's bytes stay), `TestAgyTrustRemovedWithItsWorktree`, `TestAgyTrustKeepsOwnerEntry`, `TestAgyTrustKeepsUnmounted`, `TestAgyTrustRevokedWithMain` (the main folder leaves the list, the worktree still exists → our entry goes, the owner's own entries stay), `TestAgyTrustTwoWorkspaces` (two databases, one settings file, both launches at once → both entries and both records are there; a held lock → nothing written); `TestAgyNothingSubmittedBeforeFirstHook` (`internal/sessionline`, an agy row live without a hook, and one with a state of an earlier run: the line is held, no Return; the first hook frees it), `TestAgyStartPromptsSurviveRestart` (the same row read by a new host), the resume without a prompt (P11): `TestAgyResumedHoldsUntilFirstPrompt` (`internal/sessionline`: a row with a stored id and an idle state older than this run's start → an ask answer, a phone line and a `send_to_session` line are held; the first `PreInvocation` of this run and its `Stop` free them), `TestAgyResumedHeldLineExpires` (`internal/sessionmsg/delivery`: no prompt for `HeldLifetime` → the message fails `expired`, the sender gets the notice, nothing was typed), `TestAgyResumedHoldSurvivesRestart` (`internal/sessionmsg/delivery`: a new deliverer over the same row and run types nothing), Swift `testNoReturnAfterResumeWithoutPrompt` (`TerminalCenterSubmitTests`), Swift `testNoReturnBeforeFirstHook` (`TerminalCenterSubmitTests`), `testStartPromptsCaption` and `testStartPromptsEndWithTheProcess` (`SessionStatePresentationTests`; without the capability "Running"); `TestAgyLaunchRecipe` (golden of `agents --json` agy entry), `TestAgyResumeArgv` (stored id → `-r <id>`), `TestAgyResumeWithoutIDStartsFresh` (empty id → no `-r`, row note "started fresh"), `TestAgyResumeMissingTranscriptStartsFresh` (id stored, transcript gone → the same), `TestLaunchRecipe_EmptyOptionalPairDropped` (generic; Claude/Codex recipes byte-identical in `agents --json` golden), Swift `AgentLauncherTests.testEmptyOptionalPairDropped`.
- [ ] **Step 2:** run → FAIL.
- [ ] **Step 3: Implement** the additive field, the JSON key `optional` (omitted when empty, so existing goldens do not change), the Swift fill.
- [ ] **Step 4:** `go test ./internal/harness/... ./cmd -run 'AgentsJSON|SessionAgentEntry'`, `make gen-interface-check`, `go test ./internal/sessionline ./internal/sessionstart ./internal/sessionmsg/delivery`, `make test-swift FILTER='AgentLauncherTests|SessionStatePresentationTests|TerminalCenterSubmitTests'`, `make kit-test FILTER=AgentSessionCapabilitiesTests`, `make lint-swift` → PASS.
- [ ] **Step 5: Commit** `feat(agy): launch recipe with optional pairs, resume, folder trust (#3033)`.

**Failure tests:** binary missing (S7 not-found cell), restart (`_ResumeArgv`, `_WithoutIDStartsFresh`), the stored conversation gone (`_MissingTranscriptStartsFresh`), folder trust (the `TestAgyTrust*` tests), the first-run setup or the trust question left open (`_NothingSubmittedBeforeFirstHook`, `_StartPromptsSurviveRestart`), a resume nobody prompts (`_ResumedHoldsUntilFirstPrompt`, `_ResumedHeldLineExpires`, `_ResumedHoldSurvivesRestart`). **Writers:** `trustedWorkspaces` in agy's `settings.json` (agy, the owner, Watchtower) and `agy-trust.json` (Watchtower): the spec's writers table says who wins.

---

### Task S4: Feed reader

**Depends on:** S1, S2 (stored `transcriptPath`); L0-3.

**Files:**
- Create: `internal/harness/agy/feed.go`, `feed_test.go`, `testdata/feed/*.jsonl`
- Modify: `internal/harness/facets.go` (`Feed` gains `ReadConversation(ctx, e Env, ref TranscriptRef, cursor FeedCursor) ([]sessionfeed.Entry, FeedCursor, error)` — or the signature phase-0 already set; Claude/Codex implement it over their existing readers, no behaviour change), `internal/harness/conformance/feed_cells.go`, `internal/sessionfeed/*_test.go` (agy case)

**Interfaces:**
- Produces: `type FeedCursor struct{ Offset int64; LastLineHash string }`; `TranscriptRef` holds the hook's `transcriptPath` as given (`…/transcript_full.jsonl` on 1.6.4: tool `args` are objects, content is not cut; the shorter `transcript.jsonl` has them as strings, and the reader takes both); reader tails JSONL from `Offset`, verifies the line before `Offset` hashes to `LastLineHash` (mismatch → file replaced/truncated → restart from 0 and drop duplicates by entry id).

- [ ] **Step 1: Failing tests:** `TestAgyFeedEntries` (golden map), `TestAgyFeedCursorResume`, `TestAgyFeedTruncatedKeepsLastGood` (one "couldn't read Antigravity's transcript" entry), `TestAgyFeedUnknownRecord` (one "unsupported format" entry, later lines still read), `TestAgyFeedBothTranscriptForms` (args as an object and as strings → the same entry), `TestAgyFeedPartialLastLine` (no newline → not consumed, cursor stays), `TestFeed01_AgyReaderLeavesTranscriptUntouched` (mtime + bytes unchanged, file opened read-only), agy case in `TestSessionFeed_*` (FEED-03 keys pinned).
- [ ] **Step 2–4:** fail → implement → `go test ./internal/harness/... ./internal/sessionfeed/...` PASS.
- [ ] **Step 5: Commit** `feat(agy): transcript feed reader (#3033)`.

**Failure tests:** host closes mid-read (cursor stored only after the entries are written — reread is idempotent by entry id), partial line, truncation/replacement, restart (`_CursorResume`). **Writers:** reader is read-only (FEED-01); the cursor's single writer is the feed host.

---

### Task S5: Input profile

**Depends on:** S1; L0-6.

**Files:** Modify `internal/harness/agy/module.go` (`ComposerNewline`, `ComposerExactBackspace`, the `session.input` row data), `internal/harness/conformance/session_cells.go` if a cell needs the profile; Test `internal/harness/agy/input_test.go`.

- [ ] **Step 1:** `TestAgyComposerProfile` asserting the L0-6 bytes (submit, newline, backspace exactness, input-while-working rule) and the conformance composer cells for `agy`.
- [ ] **Step 2–4:** fail → implement → `go test ./internal/harness/...` PASS.
- [ ] **Step 5: Commit** `feat(agy): composer input profile (#3033)`.

**Failure tests:** input while working (L0-6 says queued vs dropped → cell asserts it); host closes mid-type (the submit byte is always written last, so a cut write leaves text in the composer and submits nothing — `TestAgyComposerSubmitLast`); a write fails part-way (`TestAgyComposerPartialWriteNoSubmit`: the deliverer's error stops before submit, the next delivery clears the line first with the profile's clear sequence); restart: none (stateless). **Writers:** the composer's single writer is the session host's deliverer (unchanged); owner keystrokes vs a delivery are already ordered by the deliverer's typed-meanwhile check (PROJ-12).

---

### Task S6: Coach and skills

**Depends on:** S1, S2.

**Files:**
- Modify: `internal/harness/facets.go` (`Coach` gains the writer seam the coach needs, if phase-0 left only `InstructionFiles`/`CoachDestinations`; Claude/Codex over their existing code), `internal/harness/agy/coach.go` + `coach_test.go`, `internal/tuning/tools_skills.go` (`skillKinds["agy"]` if literal) + `tools_skills_test.go`, `internal/coach/*_test.go`

**Interfaces:** `InstructionFiles()` = `AGENTS.md`, `GEMINI.md`; `CoachDestinations()` = `instructions_user` → `gemini_md_user` (`~/.gemini/GEMINI.md`), `instructions_repo` → `repo_agents_md`, `skill_repo` → `.agents/skills`.

- [ ] **Step 1:** `TestCoachSharedInstructionsFileOnce` with agy (proposal applied for Codex is not written again for agy in the same `AGENTS.md`; owner text outside markers untouched), `TestAgyCoachNeverWritesRepoGeminiMD`, `TestSkillKinds_EveryAgent`, `TestCOACH01_DestinationsAreNeverRepoFiles` green.
- [ ] **Step 2–4:** fail → implement → `go test ./internal/coach/... ./internal/tuning/... ./internal/harness/...` PASS.
- [ ] **Step 5: Commit** `feat(agy): coach destinations and skills (#3033)`.

**Failure tests:** write fails part-way (the coach's existing temp+rename; `TestAgyCoachWriteAtomic`), restart (re-apply is a no-op by proposal id). **Writers and race winner:** `AGENTS.md` — one coach writer per path in `internal/coach` (Codex/OpenCode/agy coaches serialize through it; first applied proposal id wins, later ones skip); owner text always wins outside markers.

---

### Task S7: Conformance and transport-suite session rows

**Depends on:** S2, S3, S4, S5, S6.

**Files:** Modify `internal/harness/agy/conformance.go` (module's conformance fixtures), `internal/transporttest/sessions_test.go`, `caps_test.go`, `matrix_test.go`, the suite golden.

- [ ] **Step 1:** add the agy session rows; run `go test ./internal/transporttest -run TestTransportSuite -update`; golden diff = `agy` lines only (`git diff --stat` + manual check).
- [ ] **Step 2:** conformance cells green for `agy`: not-found, reattach (host closed mid-session → row reattaches on reopen), launch, wire value, signals, feed cells.
- [ ] **Step 3:** guard suites PASS; `TestLLMTRANSPORT01_SessionHarnessComplete` lists only the importer (A1) missing.
- [ ] **Step 4: Commit** `test(agy): conformance and transport-suite session rows (#3033)`.

**Failure tests:** host closed mid-session (reattach cell), the fake `agy` crashes right after launch (crash cell: row shows the exit, no resume loop), the binary vanishes between sessions (not-found cell), restart (the resume cell over S3's argv). **Writers and race winner:** the suite golden `internal/transporttest/testdata/*` — written only by `-update`; the OpenCode track writes the same file, so whichever track merges into the umbrella second regenerates it on the merged tree and checks the diff holds only its own rows.

---

### Task A1: Analytics importer + capability flip

**Depends on:** S2, S4; L0-3; phase-0 T8 (`internal/agentlogdb/migrations/00004_agent_open.sql`).

**Files:**
- Create: `internal/harness/agy/analytics.go`, `analytics_test.go`, `testdata/analytics/*`
- Modify: `internal/harness/facets.go` (`Analytics` gains `Import(ctx, e Env, db Importer) (ImportStats, error)` or phase-0's signature; Claude/Codex adapters over today's scanner), `internal/agentlog/…` host call, `Caps.Analytics = true`, `make gen-agents`, phone caps row

**Interfaces:** importer reads `terminal_sessions` rows with `kind='agy'` and a non-empty `agent_session_id` + stored transcript path (the `transcript_full.jsonl` the hook named; the importer never switches to the file beside it, whose offsets differ); writes through `agentlogdb.(*DB).ApplyAgentLogBatch(AgentLogBatch)`: `File{Path: transcript, Agent: "agy", ReadOffset: new end}`, `ExpectOffset` = the stored `read_offset` (-1 for a new file), sessions keyed by `session_uuid` = agy's `conversationId`, events keyed by `key = "agy:" + conversationId + ":" + <byte offset of the line>`; slices sized like `agentlog.batchRows`. No agentlog migration.

- [ ] **Step 1: Failing tests:** `TestAgyAnalyticsGolden`, `TestAgyAnalyticsImportIdempotent` (crash injected after N rows: the batch transaction rolled back, `read_offset` unchanged; re-run imports every event exactly once by `key`), `TestAgyAnalyticsSkipsRowWithoutID`, `TestAgyAnalyticsSkipsACPConversations` (ACP conversations are not in `terminal_sessions`), `TestAgyAnalyticsNoTokensSaysSo` (report string "tokens not reported by Antigravity" when L0-3 shows none).
- [ ] **Step 2–4:** fail → implement → `go test ./internal/harness/... ./internal/agentlog/... ./internal/agentlogdb/...`, guard `TestLLMTRANSPORT01_SessionHarnessComplete` → PASS.
- [ ] **Step 5: Commit** `feat(agy): analytics importer (#3033)`.

**Failure tests:** crash part-way (rollback + idempotent re-run), host restart (offset resume), transcript rotated (hash check from S4 cursor). **Writers and race winner:** agentlog `agy` rows — importer only; two importer runs at once (daemon + `agentlog import` CLI) race on the file's `read_offset` compare-and-set inside `ApplyAgentLogBatch` — the first commit wins, the second gets `applied=false`, writes nothing and rereads the offset next pass (`TestAgyAnalyticsConcurrentImporters`: two importers on one file → every `key` once, `read_offset` = file end).

---

### Task A2: Session report and coach signals

**Depends on:** A1.

**Files:** Modify the session report and coach signal tests (`internal/agentlog/report_test.go`, `internal/coach/signals_test.go`) with an agy session; no module code unless a host path is still Claude/Codex-only (then module-neutral).

- [ ] **Step 1:** session report golden with an agy session (model, tool calls, turn times; tokens or the "not reported" line); coach signals read agy rows.
- [ ] **Step 2–4:** fail → fix any literal agent filter → PASS.
- [ ] **Step 5: Commit** `feat(agy): session report and coach signals over agy rows (#3033)`.

**Failure tests:** an agy session with a stored file but zero events (killed before its first turn) → the report shows the session with "no activity recorded", no crash (`TestAgentlogReport_AgyEmptySession`); an import cut part-way never shows half a slice (batches are atomic — `TestAgentlogReport_AgyReadsCommittedOnly`); restart: the report reads stored rows only, no state of its own. **Writers:** none new — the report and the coach signals only read agentlog rows; A1's importer is their single writer.

---

### Task Q1: Plan-usage reader, parser, quota classifier

**Depends on:** S1; phase-0 T8 (generic `plan_usage_status`/`plan_usage_samples` keyed by provider); L0-12, L0-13.

**Files:** Create `internal/harness/agy/plan_usage.go`, `plan_usage_test.go`, `failure.go` + `failure_test.go` (this task creates the file and `func (module) ClassifyFailure(err error) providers.Failure` with the quota branch and an `unknown` default; L1 adds the other branches to the same function), `testdata/usage/*.json`, `testdata/failures/quota_*.txt`; Modify `internal/daemon/bgai_spawn*.go` only if the origin list is literal, `internal/llmusage/leaves_test.go` (`usage --json`).

**Interfaces:** `func (module) ReadPlanUsage(ctx context.Context, e harness.Env) ([]harness.UsageBucket, error)`; buckets `ID: "agy:5h"`, `"agy:weekly"` (window names from L0-12), `Label`, `Used`, `Limit`, `ResetsAt`; errors are `*PlanUsageError{Code string}` with `Code ∈ {timeout, failed, format, no_plan}`; `const planUsageTimeout = 10 * time.Second`.

**Left out of Q1:** `no_plan`, because no capture identifies an account without plan limits (L0-14, API key).

- [ ] **Step 1: Failing tests:** `TestAgyPlanUsageParse` (signed-in golden), `TestAgyPlanUsage_ReasonCodesOnly` (fake binary hang → `timeout` + group killed; exit 3 with secret-looking stderr → `failed`, stderr absent from the error and logs; unknown JSON → `format`; API-key golden → `no_plan`), `TestAgyPlanUsage_NoPlanAccount` (the L0-14 golden of `agy usage --json` for a signed-in Google account with no plan → `no_plan`, not `failed`/`format`; if L0-14 could not be captured, the row is a declared gap: this test is skipped with that reason and the card shows today's "couldn't refresh" for such an account), `TestAgyPlanUsage_NoKeychainRead` (static scan of the package: no `security`, `Keychain`, `SecItem`, no Google usage host), `TestAgyClassifyFailure/quota` (TUI and ACP goldens → `providers.Failure{Kind: Quota, ResetsAt: …}`), `TestBGAI01_EveryDaemonSpawnSetsOrigin` green.
- [ ] **Step 2–4:** fail → implement (group kill on timeout) → `go test ./internal/harness/agy ./internal/daemon/... ./internal/llmusage/...` PASS.
- [ ] **Step 5: Commit** `feat(agy): plan-usage reader and quota classification (#3033)`.

**Failure tests:** hang/kill, child crash, unknown format, host restart (stateless; the poller's next tick). **Writers and race winner:** `plan_usage_*` rows with `provider='agy'` — the daemon poller only; a manual "refresh" goes through the same poller (one writer per provider, parent spec); two daemons cannot run (daemon lock).

---

### Task L1: LLM facet over acpkit

**Depends on:** S1; OpenCode track K1, K2, K3, K4 (#3013) merged into the umbrella; L0-1, L0-8, L0-9, L0-10. If L0-8 disproved isolation, the owner's new spec round on P4 is answered before this task merges.

**Files:** Create `internal/harness/agy/llm.go`, `llm_test.go`, `models.go`, `models_test.go`, `isolation.go`, `isolation_test.go`, `testdata/acp/*`; Modify `internal/harness/agy/failure.go` + `failure_test.go` (Q1 created them: add auth, no-plan account, rate limit, unknown model, crash); Modify `internal/llmusage/leaves_test.go` (`models`).

**Interfaces:**
- Consumes: acpkit's process/handshake (K1), update mapping (K2), permission gate (K3), fake agent (K4) — exact names from the OpenCode plan's Interfaces blocks.
- Quota needs the model: `ClassifyFailure(err)` has no model argument, so the transport calls Q1's `classifyFailure(err, <requested model>)` when a turn fails and returns the typed `*providers.Failure`, which the facet passes on unchanged. `TestAgyQuotaFailureNamesModel` checks through the transport that the model's quota sentence gives scope `model` with that model as `Bucket`.
- Produces: argv `agy acp` (+ the P4 private-root flags for every LLM call, chat too: decision #607); `func Models(ctx, e) ([]string, error)` parsing `agy models`; `ClassifyFailure` gains auth, no-plan account (L0-14 golden → `providers.Capability`, not `Auth`: the owner is signed in and a new sign-in does not help; reason "This Google account has no Antigravity plan. Sign in with an account that has one, or pick another agent." — `ai test --json` reports `error_code: capability`), rate limit, unknown model, crash → `transport_crashed`; usage from `_meta.antigravity.turnUsage` (absent → `Caps.LLM.Usage = "none"`); `session/new` config options `model`, `thought_level`, `mode` (`plan` for batch, `accept-edits` for chat and for the read-folder client of L2 step 1b); `func newPrivateRoot(env []string) (*privateRoot, error)`, a fresh root for each agy process, held while it lives, removed after it, swept after a crash.

- [ ] **Step 1: Failing tests (fake ACP agent K4):** conformance LLM cells for `agy`, `TestAgyClassifyFailure` (auth, no-plan account → `Capability` and never `Auth`, rate limit, unknown model, crash goldens; the `quota` case from Q1 stays green), `TestAgyNoBrowserFromBackground` (signed out → typed `auth` "Sign in to Antigravity CLI", no `authenticate` call that opens a browser), `TestAgyBatchModeIsPlan`, `TestAgyIsolatedRootRequired` (private root rejected → typed `transport`, never retried with the global config), `TestAgyChatResumeAfterRestart` (fake agent killed between turns → next turn `session/new` + conversation context from the chat store; `session/load` only if L0-1 proved cross-process), `TestAgyBackgroundRoleRefusedWithoutIsolation` (when P4 is not proven: `unsupported` with the reason), `TestAgyRootIsRemoved`, `TestAgySweepsAfterAKilledHost`, `TestAgyFailedRemoval`, `TestAgyModelsParse`.
- [ ] **Step 2:** moved to L2: `TestBackgroundAI_NoSilentFallbackForAgy` and the Swift test `BackgroundAISettingsTests.testAgyUnavailableReason` need L2's provider row.
- [ ] **Step 3–4:** fail → implement → `go test ./internal/harness/... ./internal/llmusage/...` PASS. Red from L1 until L2: `AIProviderTests.testTheEnumIsTheCatalogsIds` (the registry has the LLM row, the provider fixture not yet).
- [ ] **Step 5: Commit** `feat(agy): LLM transport over ACP (#3033)`.

**Failure tests:** ACP crash/hang/parent exit/bad protocol (kit cells for `agy`), host restart between chat turns (`_ChatResumeAfterRestart`), signed out mid-run, isolation rejected. **Writers and race winner:** usage ledger rows — the agy ACP path, one row per turn (a turn cancelled mid-stream writes the partial usage it got, once — `TestAgyUsageLedgerOneRowPerTurn`); chat store — the chat engine (single writer, unchanged).

---

### Task L2: Provider row, caps, wiring, policy, consent, `ai models --json`

**Depends on:** L1.

**Files:** Modify `internal/providers/registry.go` (row + all four `Subscription` fields: "Antigravity CLI with your Google account"), `internal/providers/capabilities.go` (caps row), constructors, `internal/config/ai_routing.go` (`KnownAIProvider` if literal), `cmd/transport_wiring.go`, diagnostics provider names + `.github/ISSUE_TEMPLATE/bug_report.yml` option, `internal/policy/testdata/policy_cases.json` (agy cases), `docs/mdm/keys.json` (`-update`), background-AI consent golden (agy case + P4 "not available" line), `WatchtowerDesktop/Tests/Core/Fixtures/ai_models_capabilities.json` (`-update`); Swift rows only where phase-0 T10 left a literal.

- [ ] **Step 1:** add the rows; failing first: `TestLLMTRANSPORT01_CapsTableMatchesRegistry`, `_ConstructorsCoverRegistry`, `TestRegistry_SubscriptionRowsComplete`, `TestCapabilities_*`, `TestCaps_*`, `TestLLMTRANSPORT01_WiringCoversRegistry`, `TestTransportWiring_EveryRegistryIDHasConstructors`, `TestDiagnostics_ProviderNamesPinned`, `TestDiagnostics_FormOptions`, `TestAIModels_JSONShape` (count +1), `TestPolicy02_SharedFixture`, `TestPolicyKeys_JSONEqualsDocsFile`, `TestAIBackground_ConsentTextSharedGolden`; `TestFallbackDefaultPairOnly` with `agy` registered (default pair stays Claude ↔ Codex, P6).
  Also moved here from L1: `TestBackgroundAI_NoSilentFallbackForAgy` (the host of background AI: provider stays `agy`, background paused) and the Swift test `BackgroundAISettingsTests.testAgyUnavailableReason` (reason string from data; no `agy` in Sources).
- [x] **Step 1a: agy's own tools are bounded** (spec, "Agy's own tools"; live runs of 2026-12-26 with agy 1.5.30). Watchtower writes `settings.json` and the agent file `watchtower-text.md` into each private root before the start and passes `--agent`; either one that cannot be written fails the call typed with no process started. Checked live: `settings.json` is read from the private root; an ask rule arrives as `session/request_permission`; a denied read returns no contents, inside the call's folder and outside; `write_file` and `command` obey a deny; `search_web` obeys no rule, and the agent file removes it; the descriptions' path; the keys of `read_file`, `call_mcp_tool` and `list_resources`. Redacted captures are goldens. An agy that ignores the agent file, and the executor failure sent as an answer, are failures.
- [x] **Step 1a, the sign-in lost once in the first live runs:** not reproduced (parallel processes, stdin closed, SIGKILL in a turn), cause not found. The owner decided that it does not hold agy back (ask #3166); a lost sign-in takes the signed-out path.
- [x] **Step 1a: live turns with the final files**, with the server and without (2026-12-26, agy 1.5.30; results in the spec). Limits: `read_url(*)` and `execute_url(*)` were never seen to stop a call, because the agent had no such tool to call; without the server the model called no tool, so `deny read_file(*)` was not reached with the agent file, and was seen to refuse reads only in the earlier runs without it.
- [x] **Step 1b: the read-folder client** (parity row "sandboxed read-folder", moved here from L1). Decision of ask #3180: reads go through Watchtower's own folder tools (`watchtower mcp --read-folder`), not through agy's `mode = plan` or `--sandbox`. agy starts in its own empty folder, step 1a's rules and tool guard are unchanged, and a turn whose tools did not live to its end fails as `transport`. Built as Task T9 of `docs/superpowers/plans/2026-12-26-harness-read-folder-tools.md`; `TestAgyFolder_*`, the suite's `agy/stream read-folder`.
- [ ] **Step 2:** `-update` the goldens; every diff = agy lines only. `AIProviderTests.testTheEnumIsTheCatalogsIds`, red since L1, is green again with `ai_models_capabilities.json`.
- [ ] **Step 3:** `go test ./internal/providers/... ./internal/policy/... ./internal/config/... ./internal/aibackground/...`, `go test ./cmd -run 'LLMTRANSPORT01|Wiring|Diagnostics|AIModels'`, `make test-swift FILTER='ManagedPolicyTests|BackgroundAIConsentTests|BackgroundAISettingsTests|ProviderCatalogRegistryTests|AIProviderTests|ProviderCapabilitiesTests'` PASS.
- [ ] **Step 4: Commit** `feat(agy): provider registry row, caps, wiring, policy, consent (#3033)`.

**Failure tests:** agy registered but the binary missing → `ai models --json` lists agy with its not-installed status and no models, no error for the other providers (`TestAIModels_AgyNotInstalled`); `agy models` hangs or fails → the row carries the failure reason, the call returns within the module's timeout (`TestAIModels_AgyModelsFailIsolated`); a config naming `ai.provider: agy` read by a build without the module → today's unknown-provider path (`TestHARNESS02_UnknownIDNeverFallsBack` stays green); restart: stateless. **Writers:** `config.yaml` keys — Settings, onboarding, `config set` under the config writer lock, last write wins (unchanged); goldens — `-update` only, the OpenCode track regenerates on the merged tree as in S7.

---

### Task L3: Transport-suite LLM rows + golden

**Depends on:** L2.

- [ ] **Step 1:** agy LLM rows in `internal/transporttest`; `go test ./internal/transporttest -update`; Claude/Codex/Ollama/OpenCode rows byte-identical (diff check).
- [ ] **Step 2:** `TestLLMTRANSPORT01_LLMHarnessComplete` and `_SessionHarnessComplete` green.
- [ ] **Step 3: Commit** `test(agy): transport-suite LLM rows (#3033)`.

**Failure tests:** the rows run the K4 fake agent's crash, hang, parent-exit and bad-protocol cells for agy; restart: the chat-resume cell. **Writers and race winner:** the suite golden — `-update` only; the track merged second into the umbrella regenerates it on the merged tree (as in S7).

---

### Task Q2: Plan-usage card, menu bar, `Caps.Quota` flip

**Depends on:** Q1, L2; phase-0 T9 (plan-usage data to Swift).

**Files:** Modify `internal/harness/agy/module.go` (`Caps.Quota = true`), `make gen-agents`, conformance plan-usage cells, `PlanUsageNoticePolicyTests` (agy bucket case), `internal/providers/fallback_test.go` (`TestFallbackDefaultPairOnly` with agy).

**Codes first:** add `failed` and `format` to `internal/planusage/codes.go` and to the Swift public set; until then the poller would store both as `network`.

**Declared gap (no Q2 work):** no reader produces `no_plan` (see Q1), so `testAgyAPIKeySaysNoPlan` and `TestAgyPlanUsage_NoPlanWritesNoSample` wait for a capture of such an account; until then it shows the "couldn't refresh" line.

- [ ] **Step 1:** failing: conformance plan-usage cells for `agy`; `testPlanUsage03_OneNoticePerWindow` with an `agy:5h` bucket; `PlanUsagePresentationTests.testAgyBucketsInCard` (card rows "Antigravity · 5-hour" and "· weekly" from the bucket data, after Claude's and Codex's, registry order); `PlanUsagePresentationTests.testAgyMenuBarLine` (menu-bar line includes the agy window with the highest use); `PlanUsagePresentationTests.testAgyAPIKeySaysNoPlan` (status `no_plan` → the card's agy row reads "No plan limits for this sign-in" — true for an API key and for a Google account with no plan (L0-14), so one code, one line — no bars, and `TestAgyPlanUsage_NoPlanWritesNoSample` in Go: no sample row written); Settings "Saved provider limits" visible for a provider with `Caps.Quota` (data-driven; `ProviderSettingsTests.savedLimitsShownForAgyWithQuota` may land in U1).
- [ ] **Step 2–3:** flip → PASS; `go test ./internal/harness/agy`, `make test-swift FILTER='PlanUsageNoticePolicyTests|PlanUsagePresentationTests'`.
- [ ] **Step 4: Commit** `feat(agy): plan limits in the card and menu bar (#3033)`.

**Failure tests:** `timeout`/`failed`/`format` status → the card keeps the last sample with today's "couldn't refresh" line (`PlanUsagePresentationTests.testAgyStaleSampleKept`); `no_plan` (above); host restart → the card reads stored rows, the poller's next tick refreshes. **Writers:** the card and the menu bar only read; `plan_usage_*` rows have one writer (Q1's poller); `agent_capabilities.json` — `make gen-agents` only.

---

### Task U1: Onboarding tile, Settings pickers, path-field rule, shots

**Depends on:** S1, L1 (no-plan reason), L2, Q2; OpenCode track U1 (registry-driven grid, `WorkbenchPathField.shows`); mockup scenes 6–7 (`docs/design/mockups/harness-agy/index.html`, `onboarding-agy-no-background`, `onboarding-agy-no-plan`) are approved (ask #2629).

**Files:** Modify Swift tests only where they hold literal statuses (`OnboardingAgentChoiceTests` + `…ProbesTests`, `…PathConfigTests`, `…CheckTests`, `OnboardingGoalsModelTests`, `ProviderSettingsTests`, `SystemSettingsWorkbenchPathTests`), `OnboardingAgentShotFixtures`, `DesignShotCatalog` (the eight scenes of `docs/design/mockups/harness-agy/index.html`; scene 8 `session-start-prompts` is the session row and the header chip with P10's texts: scene 6 `onboarding-agy-no-background` — the tile's optional muted line from the provider row's unavailable reason, Continue enabled; scene 7 `onboarding-agy-no-plan` — today's failed-check state, `OnboardingAgentChoice.failureMessage` gains the `capability` code whose words are the module's reason, Continue disabled with today's hint), `docs/design/mockups/harness-agy/` (rendered PNGs land next to `index.html`, which stays as the approved drawing of asks #2629 and the spec's design round; README links both). Continue's config write stays as today for every agent (no change to the shared onboarding save).

- [ ] **Step 1: Failing tests:** `OnboardingAgentChoiceTests`: agy ready / signed out / not installed / check failed (`agyCheckFailed`), `testClaudePreselectedWithAgyReady`, `testAgyTileSaysBackgroundNeedsAnotherProvider` (P4 not proven → the tile's line, from the provider row's unavailable reason, not a literal), `testAgyNoPlanAccountBlocksContinue` (the check returns the L1 no-plan reason → reason shown under the tile, Continue disabled while agy is picked, picking Claude or Codex enables it), `testContinueSaveFailureWithAgy` (injected write failure with agy picked → today's "Couldn’t save the AI agent." line, Continue enabled again); `OnboardingGoalsModelTests` agy row; `ProviderSettingsTests.agyPathWritesAgentsKey`, `.pickerListsAgy`, `.savedLimitsShownForAgyWithQuota`; `SystemSettingsWorkbenchPathTests.testAgyDefaultClaudePreferredShowsField`, `.testAgyDefaultAgyPreferredHidesField` (today's Codex/Claude cases unchanged); `DesignShotsTests` scenes.
- [ ] **Step 2–3:** implement (data only; no `agy` literal in Sources — `rg -n '"agy"' WatchtowerDesktop/Sources` returns nothing) → `make test-swift FILTER='Onboarding|ProviderSettingsTests|SystemSettingsWorkbenchPathTests|DesignShotsTests'`, `make lint-swift` PASS; `make desktop-shots DESKTOP_SHOTS=docs/design/mockups/harness-agy`; OpenCode's two-tile pixel-parity check green.
- [ ] **Step 4: Commit** `feat(agy): onboarding and Settings from the registry, shots (#3033)`.

**Failure tests:** config write fails (`_SaveFailureWithAgy`, today's save path), `AuthStatus` unknown (`agyCheckFailed`), account with no plan (`_NoPlanAccountBlocksContinue`), the app quits mid-sign-in (`agy login` runs in the panel's terminal; reopening onboarding re-runs `AuthStatus` — `testAgySignInInterruptedRechecks`). **Writers:** `ai.provider` (and `workbench.default_agent` where today's Continue writes it) — today's onboarding save under the config writer lock, unchanged; a concurrent `config set` wins if it commits later (last write wins).

---

### Task U2: Docs, guide, inventory

**Depends on:** every task above.

**Files:** Create `docs/features/harness-agy.md` (+ line in `CLAUDE.md` feature list and `docs/features/README.md` summary); Modify `docs/guide/` pages for choosing an agent / AI provider (per `docs/guide/WRITING.md`), `docs/features/adding-a-harness.md` (lessons: harness picks its own id; no permission event → open-tool-call hold; project-file hooks), `docs/inventory/workbench.md` (PROJ-12 agy paragraph if S2 did not), inventory refs for new guards.

- [ ] **Step 1:** write; `go test ./docs/guide ./internal/inventory/...` PASS (guide 8 KB cap).
- [ ] **Step 2: Commit** `docs(agy): feature note, guide, adding-a-harness lessons (#3033)`.

**Failure tests:** a guide page over the 8 KB cap or a broken link fails `go test ./docs/guide`; an inventory entry naming a missing test fails `go test ./internal/inventory/...`. No runtime path. **Writers and race winner:** `CLAUDE.md`'s feature list, `docs/features/README.md`, `docs/features/adding-a-harness.md` and the guide's provider page are also edited by the OpenCode track — the track merged into the umbrella second resolves the conflict keeping both tracks' lines.

---

### Task S8: The workbench brief, and Setup for every installed agent

**Depends on:** S2, S3, S4, U2. Found after U2: two parity rows were marked "same" but not met.

- [x] **A (Go).** `harness.BriefInjector`, `cmd/workbench_hook_brief.go`, `db.ClaimRunBrief`: the workbench brief reaches an agy session once per run, at `SessionStart` or at a resumed run's first `PreInvocation`; the feed shows it as the brief entry. Tests `TestAgyBrief*`, `TestClaimRunBrief`. Commit `feat(agy): the workbench brief reaches an agy session (#3033)`.
- [x] **B (Swift).** The create flow runs the `repair_argv` of every installed agent whose part is not set up, and the setup session takes the default agent only when its part is ready. Tests `testSetup*` in `WorkbenchesViewModelTests`. Commit `feat(desktop): a new workbench sets up every installed agent (#3033)`.

**Failure tests:** the spec's "Workbench brief" rows; for B a failed step, a part still broken, an unread status. **Writers of `agent_turns`:** the hooks, the hosts' turn records and the Desktop's start-fresh; SQLite's write lock orders them and the claim is one guarded UPDATE.

---

## Track gate and merge

- [ ] Full gate on `wt/harness-agy`: `make test`, `make test-swift`, `make lint-all`, every job of `.github/workflows/*.yml` by its local command (Leak Check: `scripts/leak-check.sh`); a job that cannot run locally is named in the report.
- [ ] Review: Claude reviewer + `codex-review` on the branch diff vs `origin/feature/harness-modules`; findings triaged together.
- [ ] `git merge` into `feature/harness-modules` locally, push the umbrella; no GitHub PR for the track.
