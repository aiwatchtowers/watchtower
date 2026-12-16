# Agent token report and daily history — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Analytics pane shows where the money goes (cost by category, cache re-writes, what Watchtower itself costs, two new money hints), and a new History screen shows day/week/month spend kept forever, with tuning markers and their effect.

**Architecture:** A pure spend walk in `internal/agentreport` attributes each API call's stored `cost_usd` to Work / Instructions / Tooling / Output / Not measured from facts already in agentlog.db (no parser change). The daemon rolls finished days into `agent_log_daily` (agentlog.db) and `llm_daily` (watchtower.db, before the 90-day prune). A read-only CLI verb `agents history` serves the History screen; `agents report --json` gains a `spend` block for the pane.

**Tech Stack:** Go 1.26 (`database/sql`, goose migrations, cobra), SwiftUI + Swift Charts (macOS 14), DesignKit.

**Spec:** `docs/superpowers/specs/2026-12-15-agent-token-report-design.md` (approved, ask #2693). Mockup: `docs/design/mockups/agent-token-report/`.

**Board:** target #3124. **Umbrella:** `feature/agent-token-report`, cut from `wt/3124` (spec + mockup commits). Each task runs in its own lane branch off the umbrella and is merged into it locally after its gate (no per-task PR). One PR umbrella → main at the end.

## Global Constraints

- The repo is public: every fixture, golden, `-update` output and design shot is synthetic (`acme`, `example.com`, invented sessions and costs). Nothing read off a live install.
- No parser change, no `ParserVersion` / `CodexParserVersion` bump (spec D14).
- The categories of a period always sum to its stored `cost_usd` (spec §1).
- New tables are never deleted from (AGENTLOG-08). Today is never written to a daily table.
- Only the daemon writes `agent_log_daily`, `agent_log_disk_snapshots`, `llm_daily`. The CLI and the Desktop only read.
- Write transactions hold no slow work: compute first, then one short tx per day.
- JSON keys are added, never renamed or removed.
- Hint ranking: `estimate_usd`, then `estimate_ms`, then `estimate_tokens` (D17).
- Watchtower's own AI = `llm_calls` with surface `watchtower` or `workbench`; it is global and never added to one workbench's numbers (D11, D12).
- Desktop views use the DesignKit and `docs/design/desktop-style-guide.md` (no hex/RGB colours, `kit_no_rgb_color`): `AgentAnalyticsPalette` gains `color(forCategory:)` with system colours that stand for the mockup's hues — work `.blue`, instructions `.orange`, tooling `.teal`, output `.yellow`, watchtower `.pink`, not measured `.gray`. Pickers are `KitSegmentedPicker`; empty, loading-failed and needs-update states are `FeatureEmptyState`.
- Inner loop per task: `go test ./internal/<pkg>` / `make test-swift FILTER=…` / `make lint-diff`, and for Swift `make lint-swift`. Full gate once per phase by the controller.
- Tests never wait on wall-clock; time comes from an injected `now`/`time.Location`.

## Review Focus

1. A session that crosses midnight: its calls split across two days by `ts`, its session count goes to the start day — `TestRollupDaily_SessionAcrossMidnight` (Task 4).
2. A call with `cost_usd = 0` (no price) or an unknown model in the rates table: the walk still assigns tokens and assigns $0 without dividing by zero — `TestSpend_ZeroCostCall` (Task 1).
3. A workbench with analytics on but zero events in the period: `spend` is all zeros with empty `cache_writes`, History returns empty buckets, the Desktop shows the empty state, no NaN shares — `TestSpend_EmptyPeriod` (Task 3), `TestAgentsHistory_EmptyWorkbench` (Task 6).
4. Subagent lanes interleaved with the main lane in one session: each lane keeps its own composition and its first call counts as `subagent_start` — `TestSpend_InterleavedLanes` (Task 1).
5. A marker whose after-window reaches into today: today's live sessions count in "after", and fewer than 5 sessions gives "too early" — `TestHistoryMarkers_AfterIncludesToday` (Task 6).

---

### Task 1: Spend walk (`internal/agentreport/spend.go`)

**Depends on:** none

**Files:**
- Create: `internal/agentreport/spend.go`, `internal/agentreport/spend_test.go`
- Modify: `internal/pricing/pricing.go` (add `Rates`), `internal/pricing/pricing_test.go`
- Modify: `internal/agentreport/context.go` (cost on `PartShare` and `GrowthRow`, Bash split)

**Interfaces:**
- Produces:
  - `pricing.Rates(model string) (r pricing.RateSet, known bool)`; `type RateSet struct{ Input, Output, CacheRead, CacheWrite5m, CacheWrite1h float64 }` in USD per token, for both the Anthropic and the OpenAI tables (OpenAI: `CacheWrite5m = CacheWrite1h = cacheWrite`, `CacheRead = cached`).
  - `type SpendCategories struct{ Work, Instructions, Tooling, Output, NotMeasured float64 }` with json keys `work, instructions, tooling, output, not_measured`.
  - `type CacheWriteRow struct{ Reason string; Writes int; Tokens int64; CostUSD float64 }` json `reason, writes, tokens, cost_usd`. Reasons in this order: `session_start, subagent_start, after_compaction, pause_1h, pause_5m, new_content, prefix_changed`.
  - `type SpendTags struct{ WTTools, WTBrief, BashRead, BashOther float64 }` (USD; not serialised directly).
  - `type DaySpend struct{ Categories SpendCategories; Tags SpendTags; CacheWrites []CacheWriteRow }`.
  - `func SpendBySession(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent, parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed) map[string]*DaySpend` — the same walk keyed by session uuid (Tasks 2 and 3 use it).
  - `func Spend(sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent, parts []agentlogdb.AgentContextPart, skills []agentlogdb.AgentSkillListed, bucket func(ts string) string) map[string]*DaySpend` — keyed by `bucket(call.ts)`; the pane passes `func(string) string { return "" }`, the rollup passes a local-day key.
  - Constants: `codeReadPrograms = []string{"cat","sed","head","tail","grep","rg","find","ls","wc","awk"}`, `newContentSlack = 0.05`, `pause5m = 5*time.Minute`, `pause1h = time.Hour`.
  - `PartShare.CostUSD float64 json:"cost_usd"`, `GrowthRow.CostUSD float64 json:"cost_usd"`, `GrowthRow.Split []GrowthSplit json:"split,omitempty"` with `GrowthSplit{Kind string json:"kind"; Tokens int64; CostUSD float64}` (`code_read`, `other`), set only on the `Bash` row.

**The walk** (per session, per lane, events in order; the algorithm the tests do not fully pin):

```
lane state: segs []seg{cat, tag, tokens}; prev api_call; compactedSince bool
first api_call of a lane:
  if no baseline parts for (session, lane) → segs = [{NotMeasured, ctx}]
  else parts → tokens with tokensPerByte(lane); order:
       Tooling: system, tools, mcp, deferred_tools, agents
       Instructions: instructions, skills, hooks(tag wt_brief), other
       skills part: the share of bytes of listed skills named "watchtower-*" tagged wt_brief
       remainder (ctx − sum) → {Work}
  reason = session_start (agent_id == "") or subagent_start
next api_call: Δ = ctx − ctx(prev)
  compactedSince → segs = baseline segs + {Work, post_tokens}; reason after_compaction
  Δ > 0 → reuse context.go's split of Δ (model/tools/owner/reminders) and append one seg per source:
          tool result → Work, tag wt_tools if name has prefix mcp__watchtower-workbench__ or mcp__watchtower_workbench__,
                        tag bash_read/bash_other for Bash by first word of Target in codeReadPrograms
          model, owner → Work; reminders → Instructions
  Δ < 0 (no compaction) → scale every seg by ctx/old
  reason if write>0: gap(ts−prev.ts) > 1h → pause_1h; > 5m → pause_5m;
         write ≤ Δ·(1+newContentSlack) → new_content; else new_content for Δ, prefix_changed for the excess
charge: walk segs from start: first cache_read tokens × CacheRead, next cw5m × CacheWrite5m, next cw1h × CacheWrite1h,
        rest × Input; output × Output → Output.  Unknown model (no RateSet) → the whole call's cost_usd goes to NotMeasured (no invented weights); its tokens still move the composition.
scale: every per-call category/tag amount × (call.cost_usd / sum of raw amounts); raw sum 0 → nothing added.
cache row: writes++, tokens += write tokens, cost_usd += scaled write cost of that reason.
```

The growth split must come from the same code `Context` uses: extract `attribute`'s split into `func splitGrowth(ls *laneState, delta, prevOut int64) []growthPart` (`growthPart{source string; tool *gapItem; tokens int64}`) and have both `contextAcc.attribute` and the walk call it. `TestContext_*` must stay green unchanged.

- [ ] **Step 1: Write the failing tests** in `spend_test.go` with hand-built events (no fixtures from a live DB):
  - `TestSpend_CategoriesSumToCost`: two sessions, mixed lanes; `|sum(categories) − sum(cost_usd)| < 1e-9`.
  - `TestSpend_PrefixCharging`: one lane, baseline tooling 1000 + instructions 1000 tokens, second call cache_read 2000 + input 500 of tool result; with `Rates` of a known model, Tooling and Instructions get read-price shares, Work the input-price share.
  - `TestSpend_CompactionResets`: after a `compaction` with `post_tokens=300`, the next call's write is `after_compaction` and Work holds 300 tokens of the composition.
  - `TestSpend_CacheWriteReasons`: one case per reason incl. `prefix_changed` excess (write 1500, Δ 1000 → 1000 new_content, 500 prefix_changed).
  - `TestSpend_BashSplit`: `Bash` targets `grep foo`, `go test ./x` → `BashRead` and `BashOther` both > 0, and `Context(...)`'s `Bash` growth row has `split` with `code_read` and `other`.
  - `TestSpend_WatchtowerTags`: a `mcp__watchtower-workbench__get_target` result → `WTTools > 0`; a `hooks` part and a listed skill `watchtower-flow` → `WTBrief > 0`.
  - `TestSpend_NoBaselineIsNotMeasured`, `TestSpend_Codex` (agent codex, no parts → first ctx in NotMeasured).
  - `TestSpend_ZeroCostCall`, `TestSpend_InterleavedLanes` (Review Focus 2, 4), `TestSpend_UnknownModelIsNotMeasured` (cost 1.0 on model `acme-x` → NotMeasured 1.0, composition still grows).
  - `TestPricing_RatesBothTables` in `pricing_test.go`: `claude-opus-5-5` and `gpt-6-sol` known; `Rates` agrees with `Cost` on a sample call.
  - `TestContext_PartAndGrowthCost`: `Context` rows carry `cost_usd` > 0 that sum (parts + growth) ≤ total cost.
- [ ] **Step 2:** `go test ./internal/agentreport ./internal/pricing -run 'Spend|Rates|PartAndGrowthCost'` → FAIL (undefined).
- [ ] **Step 3:** Implement `pricing.Rates`, `splitGrowth` (refactor), `Spend`, `SpendBySession`, the context costs and the Bash split. `Context`'s own walk changes only by the `splitGrowth` extraction; the costs are attached after it by `func attachContextCosts(c *ContextReport, d *DaySpend)`, which reads the walk's per-part and per-source amounts (unexported `partUSD`, `sourceUSD map[string]float64` on `DaySpend`). `BuildOverview` and `BuildSession` call it. The cost fields are what spec §3 adds; no existing field changes.
- [ ] **Step 4:** `go test ./internal/agentreport ./internal/pricing` → PASS (incl. every existing `TestContext_*`, `TestTimeModel_*`, AGENTLOG-06 guards). `make lint-diff` clean.
- [ ] **Step 5:** Commit `feat(agentreport): spend walk — cost by category and cache-write reason (#3124)`.

### Task 2: Hints C4, C5 and money-first ranking

**Depends on:** Task 1

**Files:** Modify `internal/agentreport/hints.go`, `internal/agentreport/i18n.go` (en + ru strings), `internal/agentreport/hints_test.go`; `internal/agentreport/build.go` (pass the spend to `Hints`).

**Interfaces:**
- Consumes: `DaySpend` and `SpendBySession` from Task 1 (`Tags.BashRead`, `CacheWrites`; per-session amounts for evidence).
- Produces: hint ids `C4`, `C5`; constants `BashReadUSDMin = 5.0`, `BashReadSaveShare = 0.5`, `RewriteUSDMin = 5.0` (USD per week).

- [ ] **Step 1: Failing tests:**
  - `TestHintsC4_BashReads`: a week with $20 of `bash_read` → C4 with `estimate_usd ≈ 10`, evidence = the top sessions (≤5), `kind: session`. $4 → no C4.
  - `TestHintsC5_Rewrites`: `pause_5m + pause_1h + after_compaction` write tokens × (write − read rate) ≥ $5/week → C5; evidence sessions with most of them.
  - `TestHints_RankMoneyFirst`: a $5 hint ranks above a 2 h time-only hint; two time-only hints keep time order.
  - Extend `TestHintsC_CiteEvidence` with C4 and C5 (AGENTLOG-07; do not relax its assertions).
  - Estimates scale to a week: period days from `since..now`, `usd × 7 / days`.
- [ ] **Step 2:** `go test ./internal/agentreport -run 'HintsC4|HintsC5|RankMoneyFirst|HintsC_CiteEvidence'` → FAIL.
- [ ] **Step 3:** Implement; change the sort in `Hints` to `cmp.Or(cmp.Compare(b.EstimateUSD, a.EstimateUSD), cmp.Compare(b.EstimateMS, a.EstimateMS), cmp.Compare(b.EstimateTokens, a.EstimateTokens))`. Add i18n strings `c4.finding/c4.action/c5.finding/c5.action` in both languages (`TestI18n_*` checks parity).
- [ ] **Step 4:** `go test ./internal/agentreport -run TestDesktopReportFixtures -update` (the hint order and C4/C5 can change the synthetic fixtures), then `go test ./internal/agentreport` → PASS; `make test-swift FILTER=AgentReportDecodingTests` → PASS. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(agentreport): hints for code read through Bash and cache re-writes, money-first ranking (#3124)`.

### Task 3: Report JSON `spend`, Watchtower card data, fixtures, Swift decoders

**Depends on:** Task 1, Task 2 (both touch `build.go` and the Desktop fixtures; run after Task 2 is merged into the umbrella)

**Files:**
- Modify: `internal/agentreport/build.go` (`Overview.Spend`), create `internal/agentreport/watchtower_cost.go` (+ `_test.go`)
- Modify: `internal/db/llm_calls.go` — add `func (db *DB) LLMOwnCost(ctx context.Context, since, until time.Time) (float64, error)` (surface IN ('watchtower','workbench'), cost = `COALESCE(NULLIF(reported_cost_usd,0), est_cost_usd, 0)`)
- Modify: `internal/agentlogdb/agent_report.go` — add `func (d *DB) AgentCostAll(since, until string) (float64, error)` (sum of `api_call` `cost_usd` over every project) Weekly share runs `SpendBySession` over 8 weeks of this workbench's events loaded once.
- Modify: `cmd/agents_test.go` (`TestAgentsReportJSON_PinnedKeys`), regenerate `WatchtowerDesktop/Tests/Core/Fixtures/agent-report-overview.json` / `agent-report-session.json`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/AgentReport.swift`, `WatchtowerDesktop/Tests/Core/AgentReportDecodingTests.swift`

**Interfaces:**
- Produces JSON (spec §3):
  ```
  spend: {categories:{work,instructions,tooling,output,not_measured},
          cache_writes:[{reason,writes,tokens,cost_usd}],
          watchtower:{tools_usd,brief_usd,share,weekly_share:[{week,share}],
                      own_ai:{usd,agents_all_usd,share}}}
  ```
  Go: `type SpendReport struct{ Categories SpendCategories; CacheWrites []CacheWriteRow; Watchtower WatchtowerCost }`, `Overview.Spend SpendReport json:"spend"`. `week` = Monday `YYYY-MM-DD` local.
- Swift: `AgentReport.Spend` and nested structs, every new property optional (`spend: Spend?`, `costUSD: Double?` on parts and growth rows, `split: [GrowthSplit]?`).

- [ ] **Step 1: Failing tests:**
  - Extend `TestAgentsReportJSON_PinnedKeys`: top-level list gains `spend`; pin `spend`, `spend.categories`, `spend.watchtower`, `spend.watchtower.own_ai` key lists exactly.
  - `TestSpend_OwnAIScope`: two workbenches in agentlog.db, llm_calls rows on `watchtower`, `workbench`, `chat` → `own_ai.usd` excludes chat; `own_ai.agents_all_usd` covers both workbenches; this workbench's `share` uses only its own tools+brief over its own cost.
  - `TestSpend_EmptyPeriod` (Review Focus 3): zeros, `cache_writes: []`, shares 0 not NaN.
  - `TestWatchtowerCost_WeeklyShare`: 8 entries, oldest first, Monday keys.
  - Swift `AgentReportDecodingTests`: decodes the regenerated fixture's `spend`; decodes a fixture without `spend` (older CLI) with `spend == nil`.
- [ ] **Step 2:** run `go test ./cmd -run TestAgentsReportJSON_PinnedKeys` and `go test ./internal/agentreport -run 'OwnAIScope|EmptyPeriod|WeeklyShare'` → FAIL.
- [ ] **Step 3:** Implement; `BuildOverview` loads the llm cost from `main` and the all-workbench agent cost from `al`.
- [ ] **Step 4:** `go test ./internal/agentreport -run TestDesktopReportFixtures -update` (synthetic testdata only), then `go test ./internal/agentreport ./internal/db ./internal/agentlogdb` and `go test ./cmd -run 'AgentsReport|AgentsStats'` → PASS; `make test-swift FILTER=AgentReportDecodingTests` → PASS; `make lint-diff`, `make lint-swift`.
- [ ] **Step 5:** Commit `feat(agents): spend block in agents report — categories, cache re-writes, Watchtower cost (#3124)`.

### Task 4: agentlog.db daily rollup and disk snapshots

**Depends on:** Task 1

Use the `add-migration` skill for the migration step (agentlog.db has its own migration dir; no schema.sql mirror there — check the skill's agentlog note).

**Files:**
- Create: `internal/agentlogdb/migrations/00004_daily_history.sql` (the spec §4 DDL verbatim, plus `-- +goose Down` dropping both tables)
- Create: `internal/agentlogdb/daily.go`, `daily_test.go`
- Create: `internal/agentreport/rollup.go`, `rollup_test.go`
- Modify: `internal/daemon/agent_analytics.go` (call the rollup), `internal/daemon/agent_analytics_test.go`
- Modify: `internal/agentlogdb/db_test.go` (`TestOpen_SchemaAndPerms` 3 → 4)
- Modify: `docs/inventory/` agent-analytics file — add AGENTLOG-08

**Interfaces:**
- `agentlogdb`:
  - `type DailyRow struct{ ProjectID int64; Day, Agent string; Sessions, Calls int; InputTokens, CacheReadTokens, CacheWriteTokens, OutputTokens int64; CostUSD, CostWork, CostInstructions, CostTooling, CostOutput, CostNotMeasured, CostWTTools, CostWTBrief float64; SigCalls int; SigCost float64 }`
  - `func (d *DB) DaySignatures(projectID int64, loc *time.Location, before string) (map[DayAgent]Signature, error)` — read-only tx; groups `api_call` events by local day (`ts` parsed in Go, not SQL, so the zone is the daemon's) and agent; `before` = today, exclusive.
  - `func (d *DB) StoredSignatures(projectID int64) (map[DayAgent]Signature, error)`
  - `func (d *DB) UpsertDaily(rows []DailyRow) error` — one `BEGIN IMMEDIATE` tx for one day's rows, `ON CONFLICT(project_id, day, agent) DO UPDATE`.
  - `func (d *DB) SnapshotDisk(projectID int64, day string, s DiskSnapshot) error` — `ON CONFLICT DO NOTHING`.
  - `func (d *DB) AgentDaySessions(projectID int64, from, to string) ([]AgentReportSession, error)` — sessions with at least one event in `[from, to)` (both bounds, unlike `AgentReportSessions`); the rollup loads only their events and keeps the calls of that day by `ts`.
  - `func (d *DB) DailyRows(projectIDs []int64, from, to string) ([]DailyRow, error)`, `func (d *DB) DailyProjects() ([]int64, error)`, `func (d *DB) DiskSnapshots(projectID int64) ([]DiskSnapshot, error)` (for Task 6).
  - `type DayAgent struct{ Day, Agent string }`, `type Signature struct{ Calls int; Cost float64 }` (cost compared with `math.Abs(a−b) < 1e-9`).
- `agentreport`:
  - `const RollupDaysPerPass = 14`
  - `func RollupDaily(ctx context.Context, al *agentlogdb.DB, projectID int64, folder string, now time.Time, loc *time.Location, budget time.Duration) (RollupResult, error)`; `RollupResult{DaysWritten int; Pending bool}`.
  - Steps: signatures → differing days sorted oldest first → for each (≤14, stop on budget or ctx): load the sessions touching the day (`AgentDaySessions(day start, next day start)` in the zone, plus their events), run `Spend` with a local-day bucket, keep only that day, build rows per agent, `UpsertDaily`. Then `SnapshotDisk(today, diskSizes(folder))`.
- `daemon`: in `phaseAgentAnalytics`, after each workbench's scan, call `RollupDaily` when `d.lastRollup[id]` is not today **or** the last result was `Pending`; store both in a `map[int64]rollupState` guarded like the other daemon fields. The rollup has its own budget, not the scan's leftover: `agentAnalyticsBudget` (30 s) splits into `scanBudget = 20 s` and `rollupBudget = 10 s`, each divided by the number of workbenches; a long scan never starves the rollup.

- [ ] **Step 1: Failing tests** (synthetic events written with the package's test helpers, injected `now` and `time.FixedZone`):
  - `TestOpen_SchemaAndPerms` expects 4 migrations.
  - `TestRollupDaily_CatchesUpMissedDays` (F1): events over 5 past days, no rows → 5 days written, categories sum to each day's cost.
  - `TestRollupDaily_FailureMidwayResumes` (F2): an `UpsertDaily` hook failing on the 3rd day → 2 days stored; the next pass writes the rest and nothing twice. Inject via an unexported `upsert func([]agentlogdb.DailyRow) error` field on a small `roller` struct that `RollupDaily` builds.
  - `TestRollupDaily_RepriceRewritesDay` (F3): change one stored event's `cost_usd` → that day rewritten, others untouched (`written_at` unchanged).
  - `TestRollupDaily_NeverWritesToday` (F5).
  - `TestRollupDaily_BackfillIsBounded` (F12): 40 days pending → 14 written, `Pending = true`; three passes finish it.
  - `TestRollupDaily_SessionAcrossMidnight` (Review Focus 1).
  - `TestAgentlog08_DailyRowsSurvive` (F6): disable analytics and delete the workbench row in watchtower.db, run a scan + rollup pass → daily and snapshot rows still there.
  - `TestAgentlog01_DailyRowsHoldNoText`: run the sentinel fixture of `TestParseClaude_StoresNoText` through scan + rollup; no sentinel in any column of the two new tables.
  - `TestPhaseAgentAnalytics_RollsUpOncePerDay`: two cycles on the same day → one rollup; a `Pending` result → rollup again next cycle.
  - `TestPhaseAgentAnalytics_RollupHasOwnBudget`: a fake scan that uses its whole budget → the rollup still runs with `rollupBudget / n`.
  - `TestAgentDaySessions_Window`: a session that started 3 days before `from` with one call inside the window is returned; one with no call inside is not.
- [ ] **Step 2:** `go test ./internal/agentlogdb ./internal/agentreport ./internal/daemon -run 'Rollup|Agentlog08|DailyRowsHoldNoText|SchemaAndPerms|RollsUpOncePerDay'` → FAIL.
- [ ] **Step 3:** Migration (add-migration skill), then `daily.go`, `rollup.go`, the daemon hook, AGENTLOG-08 in `docs/inventory/` (contract text = spec "Guard tests" section; guards `TestAgentlog08_DailyRowsSurvive`, `TestAgentlog08_PruneWaitsForRollup`).
- [ ] **Step 4:** `go test ./internal/agentlogdb ./internal/agentreport ./internal/daemon` → PASS, AGENTLOG-01..07 guards unchanged and green. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(agentlog): daily history rollup kept for good (AGENTLOG-08) (#3124)`.

### Task 5: `llm_daily` and the rollup before the ledger prune

**Depends on:** none

Use the `add-migration` skill.

**Files:**
- Create: `internal/db/migrations/00244_llm_daily.sql` (spec §4 DDL + Down)
- Modify: `internal/db/schema.sql`, `TestAllTablesExist`, regenerate goldens: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`
- Create: `internal/db/llm_daily.go`, `llm_daily_test.go`
- Modify: `internal/daemon/llm_ledger.go`, `internal/daemon/llm_ledger_test.go`

**Interfaces:**
- `func (db *DB) RollupLLMDaily(ctx context.Context, now time.Time, loc *time.Location) error` — reads `llm_calls` with `at ≥ local midnight of now−89d` and `< local midnight of today` (read-only tx), groups in Go by local day, surface, purpose-or-`process:<name>`; then one write tx of `INSERT … ON CONFLICT(day, surface, purpose) DO UPDATE` for every group. No DELETE (AGENTLOG-08); a group cannot vanish, since calls leave only by the prune, after their day is rolled.
- `type LLMDailyRow struct{ Day, Surface, Purpose string; Calls int; InputTokens, CacheReadTokens, CacheWriteTokens, OutputTokens int64; CostUSD float64 }`; `func (db *DB) LLMDaily(from, to string, surfaces []string) ([]LLMDailyRow, error)` (for Task 6).
- `phaseLLMLedger`: the rollup runs on its own day clock, not the prune's 24 h timer: after the spool import, when `d.llmRolledDay` (local `YYYY-MM-DD`) differs from today, call `RollupLLMDaily`; on success set `d.llmRolledDay = today`. The prune keeps its 24 h timer but runs only when `d.llmRolledDay == today` (the rollup succeeded today); otherwise it is skipped and `lastLLMPrune` is left as is. So yesterday lands in `llm_daily` on the first cycle after midnight. Daemon time zone = `time.Local`, injected via a `d.loc` field for tests.

- [ ] **Step 1: Failing tests:**
  - `TestRollupLLMDaily_Idempotent`: two runs → same rows; cost = reported when non-zero else estimate.
  - `TestRollupLLMDaily_NeverWritesToday`.
  - `TestPhaseLLMLedger_RollupFailureSkipsPrune` (F4): a closed/locked table makes the rollup fail → no row pruned, `lastLLMPrune` still zero.
  - `TestPhaseLLMLedger_RollsUpAfterMidnight`: the prune ran at 23:00; a cycle at 00:05 with an injected clock writes yesterday's row although the prune timer has not expired.
  - `TestAgentlog08_PruneWaitsForRollup`: a 95-day-old call and a 30-day-old call → after the phase the 30-day day row exists before its call could ever be pruned, and the prune deletes only the 95-day call.
  - `TestAllTablesExist` lists `llm_daily`.
- [ ] **Step 2:** `go test ./internal/db ./internal/daemon -run 'LLMDaily|RollupFailureSkipsPrune|PruneWaitsForRollup|AllTablesExist'` → FAIL.
- [ ] **Step 3:** Implement; regenerate goldens.
- [ ] **Step 4:** `go test ./internal/db ./internal/daemon` → PASS; LLMUSAGE-01 guards and `TestUsageLLM_JSONKeysPinned` (`go test ./cmd -run 'LLMUSAGE01|UsageLLM'`) green. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(llm-ledger): daily rollup kept for good, before the 90-day prune (#3124)`.

### Task 6: `watchtower agents history`

**Depends on:** Task 4, Task 5

**Files:**
- Create: `internal/agentreport/history.go`, `history_test.go`, `internal/agentreport/markers.go`, `markers_test.go`
- Modify: `cmd/agents.go` (new subcommand), `cmd/agents_test.go`
- Modify: `internal/db/coach*.go` if no reader exists — add `func (db *DB) CoachDecisions(workbenchID int64) ([]CoachDecision, error)` (status `accepted`/`rolled_back`, `workbench_id = ? OR workbench_id IS NULL`, ordered by `decided_at`)

**Interfaces:**
- `func BuildHistory(main *db.DB, al *agentlogdb.DB, workbenchID int64 /* 0 = all */, by string /* day|week|month */, agent string, now time.Time, loc *time.Location) (*History, error)`
- `History` JSON = spec §5: `by, agent, workbench (null for all), from, to, buckets[{start, sessions, cost{work,instructions,tooling,output,not_measured}, own_ai_usd (null for one workbench), cost_per_session}], totals{agents_usd, own_ai_usd, avg_per_bucket, work_share}, markers[{at, kind, label, before{sessions, median_cost}, after{sessions, median_cost}, effect_pct}]`.
- Bucket counts 30/26/12; weeks start Monday; months calendar months; all in `loc`.
- Finished days from `DailyRows` (+ `LLMDaily` with surfaces watchtower, workbench); today live: `Spend` over today's events + `LLMOwnCost(today)`.
- All scope: projects = `DailyProjects()` ∪ projects with events today (deleted and disabled included, D19).
- Markers (`markers.go`): `claude_md` / `rules` from consecutive `DiskSnapshots` differences (label `CLAUDE.md +N / −N lines`, `rules changed`); `skills` from consecutive main-lane listing sets of sessions (`AgentReportSkillListing`) (`skill X added` / `skill X removed`, one marker per changed session start, labels joined by ", ", cut to 80 chars); `coach` from `CoachDecisions` (title cut to 80, `global:` prefix when `workbench_id` NULL). All view: only global coach markers.
- Before/after: same agent filter; sessions started in `[at−7d, at)` and `[at, at+7d)` (after includes today live); median `cost_usd` per session; either side < 5 → `effect_pct: null`. Session cost per session: from `agent_log_events` (kept forever), not from daily rows.
- CLI: `agents history [--workbench N] --by day|week|month [--agent all|claude|codex] [--json]`; opens both DBs through `openAgentsDBs` like `agents report` (the Desktop's poll today): `Open` applies a pending migration, which is the same binary and the same migrations as the daemon that ships with it; the verb itself issues no write, and calls no `moveAgentLogRows`. Text output: one line per bucket.

- [ ] **Step 1: Failing tests:**
  - `TestAgentsHistoryJSON_PinnedKeys` (cmd): exact key lists of the top level, bucket, totals, marker.
  - `TestAgentsHistory_TodayLive`, `TestAgentsHistory_WeekMonthBuckets` (26 Monday starts, 12 month starts, zone-correct), `TestAgentsHistory_OneWorkbenchHasNoOwnAI`, `TestAgentsHistory_AllKeepsDisabledAndDeleted`, `TestAgentsHistory_EmptyWorkbench` (Review Focus 3), `TestAgentsHistory_ReadsCommittedDays` (F11: a concurrent `UpsertDaily` in another connection; the reader sees the old or the new row in full).
  - `TestHistoryMarkers_ClaudeMD`, `TestHistoryMarkers_Skills`, `TestHistoryMarkers_GlobalCoach`, `TestHistoryMarkers_TooEarly`, `TestHistoryMarkers_AfterIncludesToday` (Review Focus 5).
- [ ] **Step 2:** `go test ./internal/agentreport -run 'History'` and `go test ./cmd -run AgentsHistory` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/agentreport ./internal/db` and `go test ./cmd -run 'Agents'` → PASS; COACH01 guards (`go test ./internal/db ./internal/coach -run COACH01`) green. `make lint-diff`.
- [ ] **Step 5:** Commit `feat(agents): agents history — day/week/month spend with tuning markers (#3124)`.

### Task 7: Desktop pane additions

**Depends on:** Task 3 (and Task 2 for the hint strings, already in the JSON)

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Workbench/Analytics/AgentAnalyticsSpendView.swift` (donut + cache columns), `AgentAnalyticsWatchtowerCostView.swift`
- Modify: `AgentAnalyticsContextView.swift` (Tokens / Cost switch, Bash split rows), `AgentAnalyticsOverviewView.swift` (place cards per the mockup: Where the money goes and Cache written again after Context; What Watchtower itself costs after Trouble; History… button in the tiles row), `AgentAnalyticsPalette.swift` (watchtower magenta, not-measured grey)
- Tests: `WatchtowerDesktop/Tests/AgentAnalyticsSpendViewTests.swift`, extend `AgentAnalyticsPaneViewTests.swift`; design shots: `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+Statistics.swift` (+ `DesignShotCatalog.swift` entries) with synthetic `spend`

**Interfaces:**
- `AgentAnalyticsActions` gains `openHistory: () -> Void`.
- `AgentAnalyticsSpendView(spend: AgentReport.Spend, totalCost: Double)` hides itself when `spend == nil` in the overview (older CLI, F9).
- Donut: Swift Charts `SectorMark`, 180 pt, inner radius ratio 0.62, centre label total cost; "Not measured" sector only when > 0 (D15). Cache columns: `BarMark` per reason in the spec's order, `prefix_changed` only when > 0 (D18), tooltip "N writes · X tokens".
- Watchtower card: this workbench's part (tools + brief, share, 8-week sparkline `LineMark`), separate line "All of Watchtower: $X · Y % of all agents' spend" (D12).
- Context switch: `@State var unit: Unit = .tokens` (`.tokens`, `.cost`), every number of the block flips; Bash row disclosure shows "code read (cat, sed, grep, …)" and "tests, builds, git".

- [ ] **Step 1: Failing tests:** `AgentAnalyticsSpendViewTests`: hides Not measured at 0, shows it above 0; prefix_changed column hidden at 0; categories legend order Work, Output, Instructions, Tooling; `testZeroSpendShowsEmptyState` (all categories 0, `cache_writes: []`) → a `FeatureEmptyState`, no chart, and the Watchtower card's shares read "0 %" (no NaN). `AgentAnalyticsPaneViewTests`: no spend → none of the new cards; the switch flips a Bash row from tokens to $.
- [ ] **Step 2:** `make test-swift FILTER='AgentAnalyticsSpendViewTests|AgentAnalyticsPaneViewTests'` → FAIL.
- [ ] **Step 3:** Implement from the DesignKit; register shots `analytics-spend`, `analytics-watchtower-cost`, `analytics-context-cost`.
- [ ] **Step 4:** tests PASS; `make test-swift FILTER=DesignShotsTests`; `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare each shot with the mockup's screen 1; `make lint-swift`.
- [ ] **Step 5:** Commit `feat(desktop): where the money goes, cache re-writes and Watchtower cost on the Analytics pane (#3124)`.

### Task 8: Desktop History screen

**Depends on:** Task 6, Task 7 (the `openHistory` action)

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/AgentHistory.swift` (decoder), `WatchtowerDesktop/Sources/Services/AgentAnalyticsHistoryCenter.swift`, `WatchtowerDesktop/Sources/Views/Workbench/Analytics/AgentAnalyticsHistoryView.swift`
- Modify: the pane's navigation to push the History view on `openHistory`
- Tests: `WatchtowerDesktop/Tests/Core/AgentHistoryDecodingTests.swift` (synthetic fixture `Tests/Core/Fixtures/agent-history.json` produced by `go test ./internal/agentreport -run TestDesktopHistoryFixture -update` — add that generator test in this task, synthetic events only), `WatchtowerDesktop/Tests/AgentAnalyticsHistoryCenterTests.swift`, `WatchtowerDesktop/Tests/AgentAnalyticsHistoryViewTests.swift`; shots in `DesignShotFixtures+Statistics.swift`

**Interfaces:**
- `AgentAnalyticsHistoryCenter(runner: CLIRunnerProtocol)`: `show(scope: Scope /* .all | .workbench(Int64) */, by: By, agent: AgentAnalyticsCenter.Agent)`, `hide()`; reload on open, on a picker change and every 60 s while shown (reuse `AgentAnalyticsCenter`'s timer pattern); state `.loading | .loaded(AgentHistory) | .needsUpdate | .failed(String)`; `.needsUpdate` when the CLI refuses the `history` verb (same check style as `refusesAgentFlag`, matching "unknown command \"history\"").
- View: pickers (Day/Week/Month, agent, workbench — opens on All, D19), tiles, stacked `BarMark` by type with legend toggles (`@State var shown: Set<Kind>`; hidden types zeroed, scale and tiles follow), own-AI toggle disabled + "only for all workbenches" with one workbench, "Cost per session" `LineMark`, numbered marker `RuleMark`s on both charts, "Did the tuning help?" table (before / after / effect, "too early to tell"), "Kept for good" note.

- [ ] **Step 1: Failing tests:** decoding (with and without markers); view: `testEmptyHistoryShowsEmptyState` (every bucket zero, no markers) → `FeatureEmptyState`, tiles "$0", no NaN in the work share; center: verb refused → `.needsUpdate`, picker change triggers a reload with the right args (`agents history --by week --json` without `--workbench` for All); view: toggling Work off rescales the y-domain max to the sum of the shown types; own-AI toggle disabled with one workbench.
- [ ] **Step 2:** `make test-swift FILTER='AgentHistoryDecodingTests|AgentAnalyticsHistoryCenterTests|AgentAnalyticsHistoryViewTests'` → FAIL.
- [ ] **Step 3:** Implement; register shots `analytics-history-all`, `analytics-history-workbench`.
- [ ] **Step 4:** tests PASS; `make test-swift FILTER=DesignShotsTests`; `make desktop-shots` and compare with the mockup's screen 2; `make lint-swift`; `go test ./internal/agentreport -run TestDesktopHistoryFixture`.
- [ ] **Step 5:** Commit `feat(desktop): History screen — spend by day, week and month with tuning markers (#3124)`.

### Task 9: Docs

**Depends on:** Task 7, Task 8

**Files:** `docs/features/agent-analytics.md` (spend walk, new keys, C4/C5, money-first ranking sentence, history, AGENTLOG-08, v1 limits), `docs/features/llm-usage-ledger.md` (`llm_daily`, prune order), `docs/features/README.md` summary line, `docs/inventory/` changelog for AGENTLOG-08, the guide page for Statistics in `docs/guide/` (per `docs/guide/WRITING.md`).

- [ ] **Step 1:** Write the changes.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB cap).
- [ ] **Step 3:** Commit `docs: token report and daily history (#3124)`.

## Execution order and lanes

- Phase A: Task 1 ∥ Task 5.
- Phase B (after Task 1): Task 2 ∥ Task 4, then Task 3 (after Task 2).
- Phase C: Task 6 (after 4, 5) ∥ Task 7 (after 3).
- Phase D: Task 8, then Task 9.
- Controller gate after each phase: `make test`, `make lint-all`, and from Phase C `make test-swift`; final gate on the umbrella before its PR to main, plus `scripts/leak-check.sh`.
