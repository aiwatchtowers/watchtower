# Behavior Inventory — Harness modules

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: before changing how a harness module registers, is looked
> up or is resolved from a stored id, read this file first. Any proposed
> change that would break a guard test must be raised as a question before
> touching code.

**Module:** `internal/harness/` (the core: interface, facets, registry) and every module under it. Spec: `docs/superpowers/specs/2026-12-13-harness-modules-design.md`.
**Last full audit:** 2026-12-13

## HARNESS-01 — A bad module fails at registration, never in use

**Status:** Enforced

**Observable:** `harness.Register` panics — so the binary fails at start and the module's own unit test fails — when the id is already registered, when the id is outside `^[a-z][a-z0-9-]{1,31}$` or reserved (`shell`, the plain terminal kind), or when the module's `Caps` and its facets disagree: `Caps.LLM` set without the `LLM` facet or the facet with a zero row, `Caps.Session` set without the `SessionAgent` facet or the facet with a zero row, `Caps.Quota` without `LLM`, `Caps.LaunchViaCLI` without `SessionAgent`, `Caps.Quota` unequal to `Caps.LLM.Quota`. `All` and `With[T]` list modules in registration order (the display order). Only tests register a module for a while: `harness.RegisterTemporary` is named by no non-test file outside `internal/harness/harnesstest`.

**Why locked:** A consumer reads the caps and then asks for the facet; a cap without its facet would be a silent no-op or a nil call deep in a session, and a duplicate id would make one harness shadow another.

**Test guards:**
- `internal/harness/registry_test.go::TestHARNESS01_RegisterRejectsDuplicate`
- `internal/harness/registry_test.go::TestHARNESS01_RegisterRejectsBadID`
- `internal/harness/registry_test.go::TestHARNESS01_RegisterRejectsCapsFacetMismatch`
- `internal/harness/registry_test.go::TestHARNESS01_AllKeepsOrder`
- `internal/harness/registry_test.go::TestHARNESS01_WithAndAsFindFacets`
- `internal/harness/guard_test.go::TestHARNESS01_RegisterTemporaryOnlyFromHarnesstest`

## HARNESS-02 — An unknown id never falls back to another harness

**Status:** Enforced

**Observable:** `harness.Lookup` and `harness.Resolve` return `ErrUnknown` (its message names the id) for any non-empty id no module of this build registers — a row written by a newer build or a removed module is shown as "unknown agent <id>" and never run on Claude or the first module. Only the empty legacy id resolves: to the config's `workbench.default_agent`, or to `claude` for a config that names none. A provider id the config accepts (a registered LLM module) that this build has no transport for is refused with `transport.ErrUnwired` by every dispatch — transport, chat and agent wiring, `ai session`, `ai query`, the generator, automations' `agent()` runner, spec review — never run on Claude or in the in-process loop.

**Why locked:** Running a session or an LLM call on a harness the owner did not pick spends the wrong subscription and writes into the wrong agent's home (spec P1).

**Test guards:**
- `internal/harness/registry_test.go::TestHARNESS02_UnknownIDNeverFallsBack`
- `internal/harness/registry_test.go::TestHARNESS02_EmptyIDWithoutConfiguredDefault`
- `internal/providers/transport/unwired_test.go::TestHARNESS02_TransportRefusesUnwiredModule`
- `cmd/unwired_provider_test.go::TestHARNESS02_UnwiredProviderRefusedByEveryDispatch`
- `internal/automations/launch_gate_test.go::TestHARNESS02_SessionUnknownDefaultRefused`

**Locked since:** 2026-12-13

## HARNESS-03 — A harness's name stays in its module

**Status:** Enforced (Go and Swift, phase-0 baselines)

**Observable:** No non-test Go file of the whole repository (hidden directories, `testdata`, `vendor`, `DerivedData`, `node_modules` and nested Go modules aside) outside `internal/harness/<id>/` and `internal/harness/all` names a registered harness beyond what `internal/harness/guard_baseline.txt` lists: a string literal equal (any case) to a registered id, label, display, product or wire name; an identifier that is a registered id or has one as one of its words (`agent2`, `codexHome`, `ClaudeFailure`, `agentkind.Codex`, a struct field or map key); an import of a module package or of a package inside one. The baseline only shrinks: a site over its count and an entry with fewer hits than listed both fail, and the sum of its counts must equal `baselineCeiling`, a constant that may only be lowered, so an added line or a raised count fails even when the hits match; and against the baseline at the merge base with a base branch, an entry the base lacks or a count above the base's fails, so a swap at the same total does too. `$WATCHTOWER_HARNESS_GUARD_BASE`, when set, is the only base tried; otherwise `feature/harness-modules`, `origin/feature/harness-modules` and `origin/main` are tried in order and the first whose merge base differs from HEAD and holds the baseline file wins (skipped, with each ref's reason logged, when git is missing or no ref qualifies). The last phase-0 task deletes the baseline, and the guard then allows nothing.

**Swift half:** `HarnessNameGuardTests` scans every non-test Swift source of `WatchtowerDesktop/Sources`, `WatchtowerKit/Sources`, `WatchtowerChat/Sources`, `WatchtowerChatText/Sources`, `WatchtowerInterface/Sources` and the iPhone app (`WatchtowerMobile/Sources`, `NotifyContent`, `NotifyService`), the generated files `generatedFiles` lists by path aside (`AgentRegistryBundled.generated.swift` and the three `WatchtowerInterface/…/Generated/` files, each pinned to its generator's header line), comments and regex literals (`#/…/#`) skipped, for the same two forms: a string literal whose value (escapes decoded, a multi-line literal's indentation and line continuations applied; for an interpolated literal, each fixed part between interpolations, as Go's `"codex" + x`) equals (any case) a registered id, label, tag, display, product or wire name, and an identifier with a registered id as a run of its words (`.claude`, `codexHome`, `claudePath`). The names come from the generated fixture `Tests/Support/AgentFixtures.generated.swift` (`make gen-agents`), never a list of the test's own. It flags everything `LLMTransportGuardTests` flags (`testHARNESS03CoversLLMTRANSPORT01`). Its baseline `WatchtowerDesktop/Tests/Core/Fixtures/harness_allow_swift.txt` (`<file> | <kind> <name> | <count>`, no line numbers) follows the Go rules: a site over its count fails, an entry with fewer hits than listed fails, and the sum of its counts must equal `baselineCeiling`, which may only be lowered; against the baseline at the merge base with a base branch (the same refs and `$WATCHTOWER_HARNESS_GUARD_BASE` as Go), an entry the base lacks or a count above the base's fails, and the comparison is skipped with each ref's reason when git is missing or no merge base other than HEAD holds the file (the case until the file first reaches a base branch). `llmtransport_allow_swift.txt` and `LLMTransportGuardTests` stay unchanged until the last phase-0 task retires the old scanner.

**Why locked:** A name outside its module is a branch the next harness silently misses (spec D4); the old LLMTRANSPORT-01 scanner caught only comparisons.

**Test guards:**
- `internal/harness/guard_test.go::TestHARNESS03_NamesStayInModules`
- `internal/harness/guard_test.go::TestHARNESS03_BaselineOnlyShrinks`
- `internal/harness/guard_test.go::TestHARNESS03_CatchesNewForms`
- `internal/harness/guard_test.go::TestHARNESS03_BaselineNoWiderThanBase`
- `internal/harness/guard_test.go::TestHARNESS03_GuardBase`
- `internal/harness/guard_test.go::TestHARNESS03_CompareWithBase`
- `internal/harness/guard_test.go::TestHARNESS03_ScansDocsGuide`
- `WatchtowerDesktop/Tests/Core/HarnessNameGuardTests.swift::testHARNESS03NamesStayInModules`, `::testHARNESS03BaselineOnlyShrinks`, `::testHARNESS03CoversLLMTRANSPORT01`, `::testHARNESS03BaselineNoWiderThanBase`, `::testHARNESS03CatchesEveryForm`, `::testHARNESS03CatchesEveryLLMTRANSPORTForm`, `::testHARNESS03NeutralSourceHasNoHit`, `::testHARNESS03LiteralsCompareByValue`, `::testHARNESS03InterpolatedSegments`, `::testHARNESS03RegexLiteralsSkipped`, `::testHARNESS03LineCommentEndsAtCRLF`, `::testHARNESS03CompareWithBase`, `::testHARNESS03GuardBase`, `::testHARNESS03GeneratedFilesListed` — the Swift half.

**Locked since:** 2026-12-14

## HARNESS-04 — A Copilot LLM call runs apart from the owner's Copilot and answers only with our tools

**Status:** Enforced

**Observable:** every LLM call of the `copilot` provider, for every role, gets a new private Copilot home of its own and leaves no prompt in it once the call ends (when Watchtower itself is killed during a call, the leftover home goes at the workspace's next Copilot call); when that home cannot be made, or resolves to the owner's, the call fails and never falls back to the owner's home. No call allows all tools. A refused permission request, and an MCP server of ours that did not start, fail the call instead of giving its text as the answer.

**Why locked:** the owner's own MCP servers, hooks and saved approvals would otherwise act inside background AI, prompts would stay on disk, and an answer made without our tools would look like a grounded one.

**Test guards:**
- `internal/harness/copilot/private_home_test.go::TestCopilotEveryRoleGetsAFreshPrivateHome`
- `internal/harness/copilot/private_home_test.go::TestCopilotNoPromptIsLeftInThePrivateHome`
- `internal/harness/copilot/private_home_test.go::TestCopilotRefusesAHomeOfTheOwner`
- `internal/harness/copilot/llm_test.go::TestCopilotIsolatedHomeRequired`
- `internal/harness/copilot/llm_test.go::TestCopilotSessionTurnsAllowAllOff`
- `internal/harness/copilot/tool_watch_test.go::TestCopilotRefusedPermissionIsNoAnswer`
- `internal/harness/copilot/tool_watch_test.go::TestCopilotToolsThatDidNotStartFailTheCall`

**Locked since:** 2026-12-25

## Changelog

- 2026-12-13 — HARNESS-01, HARNESS-02 created with the harness core (plan 2026-12-13-harness-modules-phase0, Task 1).
- 2026-12-14 — HARNESS-03 created with its phase-0 baseline (plan 2026-12-13-harness-modules-phase0, Task 7).
- 2026-12-14 — HARNESS-03 tightened in Task 7's review round: whole-repo walk, imports of packages inside a module, `baselineCeiling` (2139).
- 2026-12-14 — HARNESS-03 in Task 7's second review round: merge-base comparison (`TestHARNESS03_BaselineNoWiderThanBase`), whole-identifier id match, `docs` (Go packages such as `docs/guide`) scanned, `baselineCeiling` 2139 → 2141 for the two `internal/config/agent_paths.go` literals restored with the plain `legacyAgentPathKeys` map.
- 2026-12-14 — Task 7's third review round: HARNESS-01 gains `TestHARNESS01_RegisterTemporaryOnlyFromHarnesstest`; HARNESS-03's merge-base comparison resolves its base branch (`WATCHTOWER_HARNESS_GUARD_BASE`, `feature/harness-modules`, `origin/main`) and skips when the merge base is HEAD.
- 2026-12-14 — Task 7's fourth review round: HARNESS-03's automatic base resolution tries every ref until one has a merge base other than HEAD holding the baseline (`TestHARNESS03_GuardBase` pins it on fake git lookups).
- 2026-12-14 — HARNESS-02 extended in Task 7's second review round: a known but unwired provider id is refused by every dispatch (`TestHARNESS02_TransportRefusesUnwiredModule`, `TestHARNESS02_UnwiredProviderRefusedByEveryDispatch`).
- 2026-12-20 — HARNESS-03 gains its Swift half, `HarnessNameGuardTests`, with the phase-0 baseline `harness_allow_swift.txt` (187 lines, `baselineCeiling` 409) (plan 2026-12-13-harness-modules-phase0, Task 10). `LLMTransportGuardTests` keeps its assertions, names and baseline; only two of its helpers lose `private` so the new guard can compare against them.
- 2026-12-21 — HARNESS-03's Swift half in Task 10's review round: merge-base comparison (`testHARNESS03BaselineNoWiderThanBase`, Go's base refs), literals compared by value (escapes, multi-line indentation, line continuations), each fixed part of an interpolated literal checked, `#/…/#` regex literals skipped, a line comment ends at "\r\n" and "\r", the generated-file exemption an explicit list pinned to generator headers, a byte-level lexer (the repository scan from ~105 s to a few seconds); the baseline is unchanged (187 lines, `baselineCeiling` 409).
- 2026-12-24 — HARNESS-03's baselines raised once, on merging main (4405d9d7f1) into the umbrella, by owner decision (ask #3002): only the sites main's own code brought in, at their exact counts. Go: `baselineCeiling` 2055 → 2098 (45 hits added in `internal/agentlog/claude.go` and `internal/chat/{asked_by,claude_backend,claude_forward,claude_helpers,claude_translate}.go`, 2 lowered in `cmd/integrate.go`). Swift: 381 → 389 (`WatchtowerDesktop/Sources/Services/AgentBrowser/BrowserIdentity.swift`). `TestHARNESS03_BaselineNoWiderThanBase` and `testHARNESS03BaselineNoWiderThanBase` stay red for these sites on this one merge. Target #3536 moves this code into the modules before the umbrella's PR into main and brings the ceilings back.
- 2026-12-24 — HARNESS-02 strengthened (#3578): an automation's `session()` refuses an unknown non-empty `workbench.default_agent` by its id instead of running Claude Code (`TestHARNESS02_SessionUnknownDefaultRefused`); only an empty setting is Claude's.
- 2026-12-25 — HARNESS-04 added with the Copilot module's documentation (#3084); its guards exist since the LLM transport (#3035). No other entry changed.
- 2026-12-25 — HARNESS-03's baselines lowered below their level before the raise of 2026-12-24 (#3536): Go `baselineCeiling` 2057 → 2009, Swift 387 → 379. The Swift part is a rename only (`BrowserIdentity.agentConfigDir`): the file still reads `CLAUDE_CONFIG_DIR`, no code moved. The Claude CLI's helper lines are read in `internal/harness/claude/helper_lines.go`; the chat's helper books (`internal/chat/helpers.go`), the refused-flag restart and the analytics lanes no longer name a harness.
