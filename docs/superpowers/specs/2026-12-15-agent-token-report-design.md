# Agent analytics — where the tokens go, and a History kept for good

Board: target #3124. Umbrella branch: `feature/agent-token-report`. Design (approved): [`docs/design/mockups/agent-token-report/`](../../design/mockups/agent-token-report/README.md), https://claude.ai/artifact/2mqSXDx92W2MDatGsGiYXT.

## Problem

The owner's tokens run out, and the Analytics pane does not say where the money goes. Today the pane shows:

- the cost total;
- the context in tokens, with the baseline parts and the growth sources;
- hints ranked mostly by time.

Three questions stay open:

1. Which kind of content is paid for: work, instructions, tooling or output?
2. Why the cache is written again.
3. How much Watchtower itself costs.

The pane has no history past 30 days. Claude Code deletes transcripts after about 30 days, and the LLM usage ledger keeps 90 days. The owner wants to tune the agents and see whether the tuning helped.

The owner's words (ask #2674): "у меня улетают токены … хочу разобраться на что и подтюнать. Кроме того в стате покажи скока вочтавер жрет чтоб быть честными".

## Decisions

| # | Decision | Source |
|---|----------|--------|
| D1 | Sources are Claude Code and Codex sessions. | ask #2674 |
| D2 | A fix is a text plus an estimate of the savings in $/week. | ask #2674 |
| D3 | History: the daemon writes once a day and keeps everything, with no retention. | ask #2674 |
| D4 | Both parts (the pane report and History) ship in one umbrella. | ask #2674 |
| D5 | Nothing on today's pane is removed or redone. The new parts extend the existing blocks ("Ничего не выкидываем — дополняем … Мы не переделываем, мы добавляем"). | conversation, design round of ask #2678 |
| D6 | Each new card uses its own chart form: a donut for the cost split and columns for the cache-write reasons. A Tokens / Cost switch replaces extra $ columns ("очень наляпано? Может разные типы диаграмм?"). | conversation, ask #2684 |
| D7 | No subagents-by-role card ("это убрать"). | artifact comment |
| D8 | The History chart's types switch on and off ("типы должен вкл/выкл"). | artifact comment |
| D9 | The plain History table is replaced by "Cost per session" and "Did the tuning help?" (options 3 and 4 offered on the artifact; owner: "покажи", then "годится"). | artifact comment, conversation |
| D10 | The design is approved: "годится, актуализируй ТЗ". | conversation (decision #220) |
| D11 | "Watchtower's own AI" means `llm_calls` rows with surface `watchtower` or `workbench`. The `workbench` surface includes hook calls (`hook:*`) and `terminal …` processes: they are Watchtower's work for the sessions. Surface `chat` is the owner's own AI chat, not overhead. | this spec (my default, needs the owner's yes) |
| D12 | `llm_calls` has no workbench column, so Watchtower's own AI cannot be split per workbench. It is never added to one workbench's numbers. The pane's Watchtower card shows the two per-workbench parts (tools, brief) with their share of this workbench's spend, and the own AI as a separate line "all of Watchtower: $X, Y % of all AI spend over every workbench". History's own-AI type exists only in the All workbenches view (§5); with one workbench picked its toggle is off and greyed with "only for all workbenches". This changes the approved mockup's card, which showed own AI as the third of three parts. | this spec (my default, needs the owner's yes) |
| D19 | History gets a workbench picker that the approved mockup does not have, because of D12. It opens on **All workbenches**, so the first view shows every type the mockup shows, own AI included; picking the current workbench narrows the agent numbers and greys the own-AI type. | this spec (my default, needs the owner's yes) |
| D13 | Before/after on a tuning marker compares the **median** cost per session of the same agent. The design's "sessions of a similar length" becomes "median", because the length match has no stable definition and the median already blunts outliers. | this spec (my default, needs the owner's yes) |
| D14 | The parsers are not changed. Every new number comes from facts already stored, so there is no `ParserVersion` bump and no reparse. | this spec |
| D15 | Codex has no measured baseline parts. Its first-call context goes to a fifth slice, "Not measured", which is not in the approved mockup and is drawn only when it is above zero, so a Claude-only workbench looks exactly like the mockup. | this spec (my default, needs the owner's yes) |
| D16 | Tuning markers include coach proposals that were `rolled_back`, not only `accepted`: a rollback is a tuning change too and its effect is worth the same before/after row. Global proposals (`workbench_id` NULL) mark every workbench. | this spec (my default, needs the owner's yes) |
| D17 | Hints are ranked money first: `estimate_usd`, then `estimate_ms`, then `estimate_tokens`. The owner's question is where the tokens go, and today's time-first order would put the money hints (C4, C5, H7) under every time hint, so they could never be "The main thing" the mockup shows. Time hints keep their order among themselves. | this spec (my default, needs the owner's yes) |
| D18 | The cache-write column "Prefix changed" is not in the mockup. It is drawn only when above zero; otherwise the card matches the mockup. | this spec |

## What the owner gets

### Pane (Statistics, today's `AgentAnalyticsOverviewView`)

| Part | What changes |
|------|--------------|
| Tiles | A "History…" button. |
| Context | A Tokens / Cost switch in the block header flips every number of the block. The Bash growth row expands into "code read (cat, sed, grep, …)" and "tests, builds, git". |
| Where the money goes | New card: a donut of Work / Output / Instructions / Tooling (plus "Not measured" when above zero). It sums to the Cost tile. |
| Cache written again | New card: columns by reason, with a tooltip giving the count of writes and the tokens. |
| What Watchtower itself costs | New card after Trouble (see below). |
| What else would save | The two new hints join the existing ranking. |

The Watchtower card shows:

- this workbench's part: workbench tools in sessions plus the brief, hooks and Watchtower skills, with its share of this workbench's spend;
- a line of that share over 8 weeks;
- a separate line for Watchtower's own AI calls, labelled "all of Watchtower", with its share of all AI spend over every workbench (D12). It is never added to this workbench's total.

### History screen

- **Pickers.** Day (30 buckets), Week (26) or Month (12), the agent picker, and a workbench picker (All workbenches or the current one; it opens on All, D19). Watchtower's own AI type is on only in All (D12).
- **Tiles.** Agents, Watchtower's own AI, the average per bucket and the work share.
- **Stacked columns.** Five types (Work, Instructions, Tooling, Output, Watchtower's own AI), each toggled from the legend. The scale, the tooltip and the tiles follow the shown types.
- **Cost per session.** A line.
- **Tuning markers.** They sit on both charts.
- **"Did the tuning help?"** A table with the median cost per session 7 days before and after each marker. The effect is given in %. With fewer than 5 sessions on either side, the row says "too early to tell".

## Design

### 1. Cost attribution (`internal/agentreport/spend.go`, pure)

The cost is attributed from stored rows only (D14). Per lane, the calls are walked in order, as `context.go` already does for growth. A composition of the context is kept as **ordered segments** `(category, tokens)`.

**First call of a lane**

- The baseline parts are converted to tokens with the lane's tokens-per-byte, in Claude Code's send order:
  - Tooling first: `system`, `tools`, `mcp`, `deferred_tools`, `agents`.
  - Then Instructions: `instructions`, `skills`, `hooks`, `other`.
- The remainder of the call's context is Work, which is the first owner message.
- In Codex the whole first context is Not measured (D15).

**Next calls**

- The growth Δ is split by the existing growth logic. Each source becomes a segment:
  - a tool result → Work;
  - `model` (the previous reply read back) → Work;
  - `owner` → Work;
  - `reminders` → Instructions.
  - Since #3171 (main sync): kept `thinking` → Work, `tool_lists` → Tooling, the other inserts (`instructions`, `hooks`, `notifications`, `reminders`) and `unmeasured` → Instructions; a subagent's late baseline joins its baseline segments at its part's category.
- Results of `mcp__watchtower-workbench__*` / `mcp__watchtower_workbench__*` tools are also tagged `wt_tools`.
- The baseline `hooks` part and the listing bytes of skills named `watchtower-*` are tagged `wt_brief`.
- A Bash result whose target program is in `codeReadPrograms` (`cat sed head tail grep rg find ls wc awk`) is tagged `bash_read`. Other Bash results are tagged `bash_other`.

**Drops (Δ ≤ 0)**

- After a compaction row, the composition becomes the baseline segments plus one Work segment of `post_tokens`.
- Any other drop scales every segment proportionally to the new size.

**Charging a call**

1. Walk the segments from the start.
2. The first `cache_read` tokens are priced at the read price.
3. The next `cache_write_5m` and `cache_write_1h` tokens are priced at their write prices.
4. The rest is priced at the input price.
5. Output tokens are priced as Output.
6. The per-category sums are scaled so that they add up to the stored `cost_usd`. This keeps estimated rows and price versions consistent: **the categories always sum to the Cost tile**.

**Cache-write reasons** (a call with a cache write). The rules apply in this order:

| Rule | Reason |
|------|--------|
| The first call of the main lane | `session_start` (label "Session start") |
| The first call of a subagent lane | `subagent_start` (label "Subagent start", as in the mockup) |
| A compaction row since the previous call | `after_compaction` |
| A gap over 1 h since the previous call | `pause_1h` |
| A gap over 5 min | `pause_5m` |
| The write is at most Δ + 5 % | `new_content` |
| The excess over Δ | `prefix_changed` |

Session start and subagent start stay separate columns, as in the mockup. `prefix_changed` is drawn only when it is above zero (D18). The cost of a reason is its tokens × the write price.

**Context cost.** The same walk gives every baseline part and every growth row a `cost_usd`, which the Tokens / Cost switch uses.

### 2. New hints (`internal/agentreport/hints.go`)

| Id | Fires when | Estimate | Evidence |
|----|------------|----------|----------|
| C4 | The cost of `bash_read` is ≥ `BashReadUSDMin` ($5 a week) | `bash_read` cost × `BashReadSaveShare` (0.5), scaled to a week | Sessions with the most `bash_read` |
| C5 | `pause_5m` + `pause_1h` + `after_compaction` writes cost ≥ `RewriteUSDMin` ($5 a week) | (write price − read price) × their tokens, scaled to a week | Sessions with the most of them |

- Both carry `estimate_usd` and cite at most 5 sessions (AGENTLOG-07).
- The ranking changes to money first (D17): `estimate_usd`, then `estimate_ms`, then `estimate_tokens`, still a stable sort. A new test `TestHints_RankMoneyFirst` pins it: a $5/week hint ranks above a 2-hour time hint, and two time-only hints keep their time order. `agent-analytics.md`'s ranking sentence is updated.
- Thresholds are named constants next to C1–C3.

### 3. Report JSON (`agents report --json`)

**A new top-level key `spend`:**

```json
"spend": {
  "categories": {"work":0,"instructions":0,"tooling":0,"output":0,"not_measured":0},
  "cache_writes": [{"reason":"new_content","writes":0,"tokens":0,"cost_usd":0}],
  "watchtower": {"tools_usd":0,"brief_usd":0,"share":0,
                 "weekly_share":[{"week":"2026-11-09","share":0}],
                 "own_ai": {"usd":0,"agents_all_usd":0,"share":0,"since":"2026-11-09"}}
}
```

**New fields inside existing blocks:**

- `context.baseline.parts[].cost_usd`
- `context.growth[].cost_usd`
- `context.growth[].split` (only on Bash): `[{"kind":"code_read","tokens":0,"cost_usd":0},{"kind":"other","tokens":0,"cost_usd":0}]`

**Where the numbers come from:**

- `share` = (`tools_usd` + `brief_usd`) / this workbench's agent cost for the period.
- `weekly_share` covers the last 8 weeks of the same share, from `agent_log_events`, which is kept forever.
- `own_ai.usd` reads `llm_calls` in watchtower.db for the period (at most 30 days, inside the ledger's retention: `llm_calls` keeps the days from local midnight of today − 89 days, `db.LLMPruneCutoff`). `own_ai.agents_all_usd` is the agent cost of every workbench with events in `agent_log_events` for the same period (analytics on or off, deleted included), and `own_ai.share` = usd / (usd + agents_all_usd).
- `own_ai.since`: the first local day the own-AI sums cover: the period's start, or today − 89 days (`db.LLMPruneCutoff`) when the period starts earlier.

Every key is added; none is renamed or removed.

### 4. Daily history storage

**agentlog.db migration `00005_daily_history.sql`:**

```sql
CREATE TABLE agent_log_daily (
  project_id INTEGER NOT NULL, day TEXT NOT NULL, agent TEXT NOT NULL CHECK (agent IN ('claude','codex')),
  sessions INTEGER NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  cost_usd REAL NOT NULL, cost_work REAL NOT NULL, cost_instructions REAL NOT NULL, cost_tooling REAL NOT NULL,
  cost_output REAL NOT NULL, cost_not_measured REAL NOT NULL, cost_wt_tools REAL NOT NULL, cost_wt_brief REAL NOT NULL,
  sig_calls INTEGER NOT NULL, sig_cost REAL NOT NULL,
  sig_input_tokens INTEGER NOT NULL, sig_cache_read_tokens INTEGER NOT NULL,
  sig_cache_write_tokens INTEGER NOT NULL, sig_output_tokens INTEGER NOT NULL, sig_sessions INTEGER NOT NULL,
  written_at TEXT NOT NULL,
  PRIMARY KEY (project_id, day, agent));
CREATE TABLE agent_log_disk_snapshots (
  project_id INTEGER NOT NULL, day TEXT NOT NULL,
  claude_md_bytes INTEGER NOT NULL, claude_md_lines INTEGER NOT NULL, rules_bytes INTEGER NOT NULL,
  PRIMARY KEY (project_id, day));
```

**watchtower.db migration `00244_llm_daily.sql`** (mirrored into `schema.sql`, `TestAllTablesExist` and the golden schemas):

```sql
CREATE TABLE llm_daily (
  day TEXT NOT NULL, surface TEXT NOT NULL, purpose TEXT NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL,
  output_tokens INTEGER NOT NULL, cost_usd REAL NOT NULL, written_at TEXT NOT NULL,
  PRIMARY KEY (day, surface, purpose));
```

`purpose` is the call's purpose, or `process:<name>` when that is empty, like the existing `llmUsageRows` key.

**Day.** A day is the daemon's local calendar day (`YYYY-MM-DD`). A call belongs to the day of its `ts`. A session belongs to the day it started.

**Agent rollup** (`agentlog.RollupDaily`, called at the end of `phaseAgentAnalytics`, once per local day per workbench, the first cycle after midnight):

1. In one read-only transaction, compute the signature `(count, sum(cost_usd))` of every finished day of the workbench's events, grouped by local day.
2. Days whose signature differs from the stored row are recomputed with the spend walk of §1. This covers days without a row, late scans, a reprice and a parser reparse. The walk loads every session that touches the day.
   - A pass recomputes at most `RollupDaysPerPass` (14) days, oldest first, and stops early when the phase's 30 s budget is spent. While differing days remain, the rollup runs again on the next sync cycle instead of waiting for the next day. So the first run after the upgrade backfills months of events over a few cycles, never in one long pass.
3. Each recomputed day is written with `INSERT … ON CONFLICT DO UPDATE`, **one day per write transaction**. No network or slow work runs inside the transaction.
4. Today is never written.

**Disk snapshot.** In the same daily pass: `INSERT … ON CONFLICT DO NOTHING` of today's CLAUDE.md and rules sizes, using the reader `Context` already uses (`DiskSizes`).

**Ledger rollup** (`db.RollupLLMDaily`, inside `phaseLLMLedger`):

- It runs **before** the prune, in the same daily slot.
- It recomputes every finished day in `[now − 89 d, yesterday]` from `llm_calls`, one write transaction for all of them (at most 89 days × a few dozen rows).
- If the rollup fails, the prune is skipped for that cycle. So a row is never pruned before its day is rolled up.

**Retention.** None. No code drops a row of the new tables. Analytics turned off, a workbench deleted, or a source vanished leaves the rows. When a workbench on the same folder adopts a deleted workbench's sessions, the deleted one's daily rows move with them (summed into the adopter's row of the same day, in the adoption's transaction), so All never counts a call twice. This is the new inventory entry AGENTLOG-08.

### 5. `watchtower agents history` (read-only CLI)

```
watchtower agents history [--workbench N] --by day|week|month [--agent all|claude|codex] --json
```

**Scope.** Without `--workbench` the agent numbers are summed over **every workbench that has rows** in `agent_log_daily` (and, for today, events in `agent_log_events`), whether its analytics is on, off or the workbench is deleted. So the kept history never shrinks after the fact (AGENTLOG-08), and `own_ai_usd` is filled. With `--workbench N` the agent numbers are that workbench's and `own_ai_usd` is null (D12). Markers of a disk snapshot or a skill listing need one workbench, so the All view shows only global coach markers.

**Buckets.**

- The bucket counts are 30, 26 or 12.
- Weeks start on Monday.
- Finished days come from `agent_log_daily` and `llm_daily`.
- Today is computed live from `agent_log_events` and `llm_calls` with the same walk.

**JSON keys:**

- `by`, `agent`, `workbench` (null in the All view), `from`, `to`
- `buckets[]`: `start`, `sessions`, `cost.{work,instructions,tooling,output,not_measured}`, `own_ai_usd`, `cost_per_session`
- `totals`: `agents_usd`, `own_ai_usd`, `avg_per_bucket`, `work_share`
- `markers[]`: `at`, `kind`, `label`, `before.{sessions,median_cost}`, `after.{sessions,median_cost}`, `effect_pct` (null when too early)

**Marker kinds and labels:**

| Kind | Source | Label |
|------|--------|-------|
| `claude_md` | Two consecutive disk snapshots differ in CLAUDE.md | "CLAUDE.md +N / −N lines" |
| `rules` | Two consecutive disk snapshots differ in the rules | "rules changed" |
| `skills` | The set of listed skill names differs between consecutive sessions of the main lane (`agent_log_skill_listing`, kept forever) | "skill X added" / "skill X removed" |
| `coach` | `coach_proposals` with status `accepted` or `rolled_back` (D16), for this workbench or global (`workbench_id` NULL), at `decided_at` | the proposal's title, cut to 80 characters; a global one is prefixed "global:" |

Markers older than the first snapshot of a workbench do not exist. This is a v1 limit.

The pinned keys go into `TestAgentsHistoryJSON_PinnedKeys`.

### 6. Desktop

The views are built from the DesignKit, following the style guide.

**Pane.**

- `AgentReport.swift` decodes the new keys. The fields are optional, so an older CLI still decodes.
- The new views live in `Analytics/`:
  - `AgentAnalyticsSpendView`: the donut and the cache columns, drawn with Swift Charts `SectorMark` and `BarMark`;
  - `AgentAnalyticsWatchtowerCostView`;
  - the switch and the Bash split inside `AgentAnalyticsContextView`.
- The palette is the validated dark set already in `AgentAnalyticsPalette`, extended with magenta for Watchtower.

**History.**

- `AgentAnalyticsHistoryView` is opened from the tiles button inside the pane's navigation.
- `AgentAnalyticsHistoryCenter` runs `agents history` through `CLIRunnerProtocol`: on open, on a picker change, and every 60 s while the screen is shown.
- The type toggles are view state only.
- If the CLI refuses the verb (an older binary), the screen shows "Update Watchtower to see the history". This reuses the `refusesAgentFlag` pattern.

## Test data

The repo is public. Every fixture, golden file, `-update` output and design shot of this work is synthetic: made-up sessions, `acme` / `example.com` names, invented costs. No number, session id, skill name or path read off a live install goes into the repo, including the fixtures that `TestDesktopReportFixtures -update` writes (they are generated from the synthetic `testdata` events, as today). The prototype's live results stay in the scratchpad.

## Failure modes

| # | What happens | Behaviour | Test |
|---|--------------|-----------|------|
| F1 | The daemon is off for N days | The next daily pass finds every missing day by signature and writes it | `TestRollupDaily_CatchesUpMissedDays` |
| F12 | The first pass after the upgrade finds months of days without a row | At most 14 days per pass, oldest first, inside the budget. The next cycles continue until no day differs. | `TestRollupDaily_BackfillIsBounded` |
| F2 | The daemon is killed in the middle of a rollup | Days already written are complete (one tx per day). The rest differ by signature and are written next pass. | `TestRollupDaily_FailureMidwayResumes` (injected write error after k days) |
| F3 | A reprice or a parser reparse changes old rows | The signature differs, so the day is rewritten | `TestRollupDaily_RepriceRewritesDay` |
| F4 | The ledger prune runs while the rollup failed | The prune is skipped that cycle, so no ledger day is lost | `TestPhaseLLMLedger_RollupFailureSkipsPrune` |
| F5 | A restart in the middle of the day | Today is never stored. History computes it live. | `TestRollupDaily_NeverWritesToday` |
| F6 | The workbench is deleted or analytics turned off | Rows stay (AGENTLOG-08). History of a deleted workbench is not shown, as today. | `TestAgentlog08_DailyRowsSurvive` |
| F7 | A late scan adds calls to a finished day | The signature differs, so the day is rewritten | covered by F1/F3 tests |
| F8 | The time zone changes | Days already written keep the old zone's boundaries. v1 limit, documented. | — |
| F9 | The Desktop runs with an older CLI | The pane: the new fields are nil, so no new cards are shown. History shows the update line. | `AgentReportDecodingTests` (missing keys), `AgentAnalyticsHistoryCenterTests` |
| F10 | The spend walk meets a lane with no baseline (old v1 rows) | Its first context is Not measured | `TestSpend_NoBaselineIsNotMeasured` |
| F11 | The History CLI opens agentlog.db during a daemon rollup | It reads in a read-only transaction and sees either the old or the new day row, never half of one | `TestAgentsHistory_ReadsCommittedDays` |

## Writers and races

| Data | Writers | Race and who wins |
|------|---------|-------------------|
| `agent_log_daily` | The daemon's `phaseAgentAnalytics` daily pass (`RollupDaily`), and `AdoptAgentLogSessions` inside `agentlog.Scan` (daemon and `agents scan`), which moves a deleted workbench's rows to the adopting one. CLI reads never write it. | There is a single daemon (daemon lock), so two rollups of one day cannot happen. A concurrent `agents scan` adds events after the rollup's read tx: the signature catches them next pass. An adoption that commits between a rollup's read and its write has its summed row overwritten by the rollup's: that row's stored signature then differs from the events', so the next pass recomputes the day from the adopted sessions. The last write of a day wins, and the next pass converges to the committed events. |
| `agent_log_disk_snapshots` | Only the daemon | `ON CONFLICT DO NOTHING`: the first snapshot of a day wins. A later CLAUDE.md edit that day shows the next day. |
| `llm_daily` | Only the daemon's `phaseLLMLedger` | Spool imports run in the same phase, before the rollup. Lines that land later are counted on the next pass while the day is still inside 89 days. |
| `agent_log_events`, `llm_calls` | Unchanged writers | The rollups only read them |

## Guard tests

| Guard | Fails? | Action |
|-------|--------|--------|
| AGENTLOG-01 `TestParseClaude_StoresNoText`, `TestAgentlog01_CodexNoTranscriptText`, `TestAGENTLOG01_LeadHoldsNoEventText` | No. No parser change. The new tables hold counts, sizes and costs only. Marker labels hold a skill name (an allowed listed name) and a coach proposal's title. The title is the coach's own text in watchtower.db, never transcript text. | Add `TestAgentlog01_DailyRowsHoldNoText` (sentinel fixture → no sentinel in the new tables). Keep the existing guards unchanged. |
| AGENTLOG-02 (`TestAgentlog02_*`) | No. Events are untouched. | — |
| AGENTLOG-03 | No | Extended by the new AGENTLOG-08 (daily rows survive), not relaxed |
| AGENTLOG-04 and -05 (`TestAgentlog04_*`, `TestAgentlog05_CodexReadOnly`) | No. No new file reads beyond `DiskSizes`, which already reads CLAUDE.md and rules. | — |
| AGENTLOG-06 (`TestAgentlog06_CodexTimeAddsUp`, `TestTimeModel_*`) | No. The time model is untouched. | — |
| AGENTLOG-07 (`TestHints_CiteEvidence`, `TestHintsC_CiteEvidence` and siblings) | They would fail if C4/C5 lacked evidence | C4/C5 are added to `TestHintsC_CiteEvidence`'s rule list (extended) |
| LLMUSAGE-01 (`TestLLMUSAGE01_*`) | No. No new LLM call. The rollup reads the ledger. | — |
| `TestOpen_SchemaAndPerms` (agentlogdb) | Yes: it counts 3 migrations | The count goes to 4 (follows the new migration, nothing relaxed) |
| `TestAgentsReportJSON_PinnedKeys` | Yes: `spend` is new | The top-level list gains `spend`. `spend`'s own keys are pinned in the same test. |
| `TestDesktopReportFixtures` | Yes: the fixtures change | Regenerate with `-update`. `AgentReportDecodingTests` gains the new keys. |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | Yes: `llm_daily` is new | Mirror and regenerate as the add-migration skill says |
| `TestUsageLLM_JSONKeysPinned` | No. `usage llm` is untouched. | — |
| `TestCOACH01_*` | No. `coach_proposals` is only read. | — |

The new inventory entry is **AGENTLOG-08 — Daily history is kept for good**:

- No code path drops a row of `agent_log_daily`, `agent_log_disk_snapshots` or `llm_daily`; the only move is the adoption move above (totals kept, snapshots never move).
- The ledger prune never runs ahead of the ledger rollup.
- Its guards are `TestAgentlog08_DailyRowsSurvive` and `TestAgentlog08_PruneWaitsForRollup`.

## Tasks (each promise → task → test)

| Task | Promise | Tests | Depends on |
|------|---------|-------|------------|
| T1 | §1 spend walk, categories, Watchtower tags, Bash split, cache-write reasons, context costs | `TestSpend_CategoriesSumToCost`, `TestSpend_PrefixCharging`, `TestSpend_CompactionResets`, `TestSpend_CacheWriteReasons`, `TestSpend_BashSplit`, `TestSpend_WatchtowerTags`, `TestSpend_NoBaselineIsNotMeasured`, `TestSpend_Codex` | none |
| T2 | §2 hints C4, C5, money-first ranking (D17) | `TestHintsC4_BashReads`, `TestHintsC5_Rewrites`, `TestHints_RankMoneyFirst`, the extended `TestHintsC_CiteEvidence` | T1 |
| T3 | §3 report keys, own-AI part, weekly share | `TestAgentsReportJSON_PinnedKeys` (extended), `TestSpend_OwnAIScope`, `TestDesktopReportFixtures` (regen) | T1 |
| T4 | §4 agentlog migration 00005, `RollupDaily`, bounded backfill, disk snapshot, AGENTLOG-08 | F1, F2, F3, F5, F6 and F12 tests, `TestAgentlog01_DailyRowsHoldNoText`, `TestOpen_SchemaAndPerms` | T1 |
| T5 | §4 watchtower.db migration 00244, `RollupLLMDaily` before the prune | F4 test, `TestAgentlog08_PruneWaitsForRollup`, `TestRollupLLMDaily_Idempotent`, schema goldens | none |
| T6 | §5 `agents history`, the All scope, markers (global coach included), before/after | `TestAgentsHistoryJSON_PinnedKeys`, `TestAgentsHistory_OneWorkbenchHasNoOwnAI`, `TestAgentsHistory_AllKeepsDisabledAndDeleted`, `TestHistoryMarkers_GlobalCoach`, `TestAgentsHistory_TodayLive`, `TestAgentsHistory_WeekMonthBuckets`, `TestHistoryMarkers_*`, `TestHistoryMarkers_TooEarly`, F11 test | T4, T5 |
| T7 | §6 pane: decoders, switch, Bash split, donut, cache columns, Watchtower card, History button | `AgentReportDecodingTests`, `AgentAnalyticsSpendViewTests`, `AgentAnalyticsPaneViewTests` (extended), the pane's new cards registered in `DesignShotsTests` with synthetic data and looked at through `make desktop-shots` | T3 |
| T8 | §6 History screen and center | `AgentAnalyticsHistoryCenterTests` (verb refused, picker reloads), `AgentAnalyticsHistoryViewTests` (toggles rescale, own AI greyed for one workbench), the History screen registered in `DesignShotsTests` with synthetic data and looked at through `make desktop-shots` | T6 |
| T9 | Docs: `agent-analytics.md`, `llm-usage-ledger.md`, the README summary, the inventory AGENTLOG-08 and changelog, the guide page | `go test ./docs/guide` | T7, T8 |

T4 and T5 can run in parallel lanes, and T2 and T3 can too.

## v1 limits

- Sizes are estimates: bytes are converted to tokens per lane, as today.
- Tuning markers start on the day this ships. Hand edits made before it have no snapshot.
- Watchtower's own AI is not split per workbench (D12).
- Days follow the time zone in effect when they were written (F8).
- Prices are API-equivalent, as on the rest of the pane.
