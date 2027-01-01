# Behavior Inventory — Claude plan limits

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/planusage/`, `internal/harness/claude/usage*.go`, `internal/db/plan_usage.go`,
> `cmd/usage_plan.go`, `cmd/plan_usage_daemon.go` or the Desktop `PlanUsage*` files,
> read this file first. Any proposed change that would break a guard test or remove
> a contract must be raised as a question before touching code.

**Module:** `internal/llmusage/` (LLMUSAGE-01) + `internal/planusage/` + `internal/harness/claude/usage*.go` + `internal/harness/claude/auth_status.go` + `internal/db/plan_usage.go` + `cmd/usage_plan.go` + `cmd/plan_usage_daemon.go` + Desktop `PlanUsage*`
**Last full audit:** 2026-10-15

## PLANUSAGE-01 — Watchtower never reads, refreshes or writes Claude credentials

**Status:** Enforced

**Observable:** Plan limits come only from the installed `claude` command's `get_usage` answer; no source reads the Claude Code Keychain item or credentials file, and no Watchtower code calls Anthropic's usage endpoint. The reader starts `claude` with a pinned argv in a neutral folder and writes only the one `get_usage` control request.

The credential guard is the static scan `TestPlanUsage01_NoClaudeCredentialReader`: no non-test Go file of the module and no Swift file of a `*/Sources` tree names a Claude credential store, the token header or the usage endpoint. The one exception is `find-generic-password` in `internal/agentbrowser/keychain.go` only (the agent browser's cookie import for a WebKit grant reads a browser's Safe Storage key); `TestPlanUsage01_BrowserKeychainServicesOnly` pins that file to `security` reads whose `-s` service is a string literal from a fixed allowlist of browser Safe Storage names (no variable, format, concatenation or spread) and to naming no Claude marker. `TestPlanUsage01_ReaderArgvAndHome` guards the reader's argv, working folder, stdin and that it starts nothing besides `claude`; its decoys cannot see a read made from Go code.

**Why locked:** Claude Code's terms forbid collecting or intermediating Claude credentials.

**Test guards:**
- `internal/planusage/nocredentials_test.go::TestPlanUsage01_NoClaudeCredentialReader` (credentials: static scan)
- `internal/planusage/browserkeychain_test.go::TestPlanUsage01_BrowserKeychainServicesOnly` (the scan's one exemption reads only literal browser Safe Storage services)
- `internal/harness/claude/usage_test.go::TestPlanUsage01_ReaderArgvAndHome` (argv, working folder, HOME, stdin)

**Locked since:** 2026-10-15 (rewritten 2026-11-18)

## PLANUSAGE-02 — The usage child's output never reaches the DB, logs or errors

**Status:** Enforced

**Observable:** Only parsed numbers, the plan name and a fixed reason code are stored. The `claude` child's stderr, its unknown answer fields, malformed lines and error text are not written to any table (`plan_usage_status.last_error` holds `Claude usage: <code>`), not logged and not in any returned error.

**Why locked:** The database and logs can end up in support bundles and other tools; the child's output may carry account details that do not belong there.

**Test guards:**
- `internal/planusage/poller_test.go::TestPlanUsage02_ChildOutputNeverPersisted`

**Locked since:** 2026-10-15 (rewritten 2026-11-18)

## PLANUSAGE-03 — At most one notification per kind per (limit, window)

**Status:** Enforced

**Observable:** The Desktop posts a `will` notice (projection `will_hit`) and a `p90` notice (percent at or above 90) at most once each per `(limit_key, resets_at)`. The dedupe key is `<kind>|<limit_key>|<resets_at ISO>`, with `resets_at` rounded to the nearest minute; a new window gives a new key. A limit whose `resets_at` is already past never notifies (the row holds the old window until the next poll). Keys are stored in `planUsage.sentNotices` and pruned a minute after their (rounded) reset.

**Why locked:** The status row refreshes every few minutes; without the key, a limit sitting above 90 % would notify on every refresh.

**Test guards:**
- `WatchtowerDesktop/Tests/Core/PlanUsageNoticePolicyTests.swift::PlanUsageNoticePolicyTests.testPlanUsage03_OneNoticePerWindow`

**Locked since:** 2026-10-15

## LLMUSAGE-01 — Every LLM leaf records exactly once

**Status:** Enforced

**Observable:** Every model call made by a Watchtower Go process produces exactly one `llm_calls` row (or one spool line the daemon imports once), recorded by the leaf implementation that holds the provider's numbers; wrappers add none. Every process start and every HTTP request in an LLM-endpoint package sits in a function that records into `internal/llmusage`, or is listed with a reason as not a model call. A failed ledger write never changes the call's result. One provider label per backend: `claude`, `codex`, `ollama` (plain Ollama and runtime B), `opencode`, `agy`, `copilot`. `http` is retired: runtime B wrote it until 2026-11-06, those rows stay as they are, and a reader that takes the provider maps a stored `http` to `ollama` through `providers.LedgerLabel` (today the `usage llm` spool reader; the report has no provider column).

**Why locked:** The Usage screen and Home's AI spend are only trustworthy if a new feature cannot bypass the ledger by forgetting to opt in; an unrecorded leaf is a silent undercount.

**Test guards:**
- `internal/llmusage/leaves_test.go::TestLLMUSAGE01_LeavesRecord`
- `internal/llmusage/leaves_test.go::TestLLMUsageLeavesCatchesNewLeaf` (the checker itself)
- `internal/agentloop/agentloop_llmusage_test.go::TestLLMUSAGE01_AgentloopRecordsOllamaLabel`, `internal/providers/ledger_label_test.go::TestLLMUSAGE01_LedgerLabelHTTPReadsAsOllama`, `cmd/usage_llm_test.go::TestLLMUSAGE01_UsageLLMSpoolHTTPReadsAsOllama` (provider labels, N3)
- `internal/llmusage/tokens_test.go::TestLLMUSAGE01_CallTokenKeysStayFlat` (the embedded token block keeps the spool line's keys)
- per-leaf tests in `internal/digest`, `internal/harness/codex`, `internal/harness/ollama`, `internal/harness/opencode` (`TestOpenCodeLLMUSAGE01_EachTurnRecordsOnce`: every turn whose prompt was sent, failed ones too), `internal/ai`, `internal/agentloop` and `internal/chat` (one fake response with known usage gives one row with the right split)

**Locked since:** 2026-10-28

## PLANUSAGE-04 — Copilot's units are stored as reported and never as money

**Status:** Enforced

**Observable:** a Copilot session's AI units are kept in nano-units exactly as its log's latest running total says, and its reported USD cost stays empty. The `copilot` module offers no plan-usage reader, so no plan limit is shown or guessed for it.

**Why locked:** a price or a limit Watchtower made up would look like the owner's bill or allowance.

**Test guards:**
- `internal/harness/copilot/analytics_paths_test.go::TestCopilotImportNanoAIU`
- `internal/harness/copilot/quota_test.go::TestCopilotQuotaCapsOff`

**Locked since:** 2026-12-25

## Changelog

- 2027-01-01 (contract text check, #4178; owner approval: pending ask (#4178)): **LLMUSAGE-01** the label list gains `agy` and `copilot` (one ledger row per turn: `TestAgyUsageLedgerOneRowPerTurn`, `TestCopilotUsageGoesToTheLedger`); no guard relaxed.
- 2026-12-27 (Antigravity plan limits, #3033): no entry changed and no guard relaxed. `agy` is polled as a module source (`planusage.ModuleSources`, `internal/harness/agy/plan_usage.go`): numbers and a fixed reason code only, never its sign-in (`TestAgyPlanUsage_*`). `failed` and `format` join the public codes (`TestPlanUsageCodes_SwiftPublicSetMatches`). PLANUSAGE-03: the row does not notify (`plan_usage.notify` off); `testPlanUsage03_OneNoticePerWindow` gains an `agy:5h` bucket, so the key holds for a namespaced limit too, and an agy status at 95 % that gives no notice.
- 2026-12-25 (local model setup, #1369): LLMUSAGE-01 unchanged, no guard relaxed. `knownNonLLMHTTP` adds `ollama.Pull` (the model download: nothing is generated).
- 2026-12-24 (On This Mac Only): LLMUSAGE-01 strengthened, no guard relaxed. The leaf scan counts a use of `ollama.Do` in any package as an HTTP leaf, like `(*http.Client).Do`, so a caller that does not record fails (`TestLLMUsageLeavesCatchesNewLeaf`, fixtures `testdata/leaves/ollama` and `testdata/leaves/elsewhere`). `knownNonLLMHTTP` adds `ollama.Do` (the transport; its callers are scanned) and `ollama.nativeAPI.call` (model checks and the load request, which has no prompt, so nothing is generated; the body is pinned in `internal/harness/ollama/local_test.go`).
- 2026-12-25 (Copilot documentation, #3084): PLANUSAGE-04 added; its guards exist since the Copilot analytics reader. No other entry changed.
- 2026-12-24 (Copilot LLM transport, #3035): LLMUSAGE-01 unchanged — `knownNonLLMExec` adds `acpkit.(*Conn).spawn` (the shared ACP kit starts a module's agent and runs no turn; the module records: `copilot.recordCall`, one row per call, `TestCopilotEveryCallIsInTheLedger`) and `acpkittest.spawnGrandchild` (the tests' fake agent). No guard relaxed.
- 2026-12-14: the always-on host (AOH Task 26) runs a second claude child within PLANUSAGE-01: `claude.AuthRoute` runs `claude auth status --json` to read whether the CLI is on a plan, a key or signed out, for the host's `llm_route`; Watchtower still reads no credential file or keychain item and makes no request of its own. LLMUSAGE-01: `knownNonLLMExec` adds `claude.AuthRoute` (no model call). No guard relaxed.
- 2026-12-13: PLANUSAGE-01 static scan exempts `find-generic-password` in `internal/agentbrowser/keychain.go` only (agent browser Chrome cookie import reads the browser's Safe Storage key; owner approved in ask #2441); new guard `TestPlanUsage01_BrowserKeychainServicesOnly` pins that file to literal browser Safe Storage services; Claude markers unchanged. LLMUSAGE-01 unchanged: `knownNonLLMExec` adds `agentbrowser.runCommand` (`security` reading that key, no model call).
- 2026-12-02 (instant session start, #2544): LLMUSAGE-01 unchanged — `knownNonLLMExec` adds `cmd.workbenchSpareSpawn` (the detached `workbench worktree spare` prep: git and the workbench install, no model call); no guard relaxed.
- 2026-12-02 (#2427, inbox redesign Task 20c, ask #1997): LLMUSAGE-01 unchanged, extended: `knownNonLLMExec` adds `hub.(*tuneRunner).command`, the hub spawning the daemon's own `ai query --persist --compose inbox_tuning` child for a phone Tune turn; that child records its model call itself, so the hub records nothing (no double count). No guard relaxed.
- 2026-11-18: PLANUSAGE-01 and PLANUSAGE-02 rewritten (plan limits without the token, spec `docs/superpowers/specs/2026-11-17-plan-limits-without-token-design.md`, approved in ask #1448): the token reader and its guards `TestPlanUsage01_ExpiredTokenMakesNoRequest` / `TestPlanUsage02_TokenNeverPersisted` are deleted with the code; new guards are strictly stronger. LLMUSAGE-01 unchanged: `knownNonLLMExec` swaps `planusage.DefaultCredentialSource` for `claude.usageProcess` and adds `claude.loginShellPATHUntil` (the usage reader's bounded login-shell PATH lookup, no model call); no guard relaxed.
- 2026-11-06: **LLMUSAGE-01 amended** (transport independence task A3, N3 signed off in ask #514) — provider values: runtime B over Ollama records `ollama`, `http` is retired and read as `ollama` through `providers.LedgerLabel`; no migration, no row rewritten. The token split moved into `llmusage.Tokens`, embedded in `Call` with the same flat keys. No guard relaxed; guards added: `TestLLMUSAGE01_AgentloopRecordsOllamaLabel`, `TestLLMUSAGE01_LedgerLabelHTTPReadsAsOllama`, `TestLLMUSAGE01_UsageLLMSpoolHTTPReadsAsOllama`, `TestLLMUSAGE01_CallTokenKeysStayFlat`.
- 2026-10-28: LLMUSAGE-01 added by the LLM usage ledger (spec `docs/superpowers/specs/2026-10-27-llm-usage-ledger-design.md`, note `docs/features/llm-usage-ledger.md`); the file also covers `internal/llmusage/`.
- 2026-10-15: PLANUSAGE-03 wording — the key's reset time is rounded to the minute, past windows never notify; same contract.
- 2026-10-15: file created with 3 contracts (PLANUSAGE-01..03), introduced by the Claude plan limits feature (spec `docs/superpowers/specs/2026-10-15-claude-plan-limits-design.md`).
- 2026-12-19 (agent browser on WebKit, #3215 T13): no contract change — the Chrome engine is gone, but the cookie import stays: `internal/agentbrowser/keychain.go` is still the one exempt file and still reads only the literal `Chrome Safe Storage` service; `TestPlanUsage01_BrowserKeychainServicesOnly` is unchanged. LLMUSAGE-01's `knownNonLLMExec` keeps `agentbrowser.runCommand`.
