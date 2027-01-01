# Agent analytics: spend and daily history

Where the money of a period went, what Watchtower itself costs, and the daily tables behind History. Start with [agent-analytics.md](agent-analytics.md). Spec: [token report](../superpowers/specs/2026-12-15-agent-token-report-design.md). Code: `internal/agentreport` (`spend.go`, `watchtower_cost.go`, `rollup.go`, `history.go`, `markers.go`), `internal/agentlogdb/daily.go`.

## The spend walk

It is pure and works from stored rows. The context block's costs, hints C4 and C5 and the daily tables all come from this one walk (`walkSpend`).

**Context as segments.** Calls of a lane are walked in order, and the context is a list of `(category, tokens)`:

- The first call turns the baseline parts into tokens with the lane's ratio. Tooling first (`system`, `tools`, `mcp`, `deferred_tools`, `agents`), then Instructions (`instructions`, `skills`, `hooks`, `other`); the rest is Work. Codex has no parts, so its first context is Not measured.
- Growth is split as in the [context block](agent-analytics-report.md#the-context-block). Tool results, the model's reply, kept thinking and owner turns are Work; `tool_lists` is Tooling; `instructions`, `hooks`, `notifications` and `reminders` are Instructions; `unmeasured` is Not measured.
- A subagent's late listing joins its baseline segments.
- After a compaction the context is the baseline plus one Work segment of `post_tokens`. Any other drop scales every segment.

**Charging a call.** The first `cache_read` tokens go at the read price, then the writes (1-hour before 5-minute, `writeOrder`), the rest at the input price, output as Output. The sums are scaled to the stored `cost_usd`, so the categories `work`, `instructions`, `tooling`, `output`, `not_measured` **always add up to the Cost tile**. A call that cost 0 assigns $0. A call of a model without a known price, or with a count or cost below zero, is Not measured whole.

**Tags inside the categories:**

- Watchtower's tools: results of the workbench's MCP tools.
- Watchtower's brief: the baseline `hooks` part and the listing of `watchtower-*` skills.
- Code read through the shell: results of `cat`, `sed`, `head`, `tail`, `grep`, `rg`, `find`, `ls`, `wc`, `awk`; other Bash apart.

**Reason of a cache write**, first match wins: `session_start`, `subagent_start`, `after_compaction`, `pause_1h` (a gap over 1 h), `pause_5m` (over 5 min), `new_content` (the write is at most the growth + 5%), else `prefix_changed` for the excess. One write can be split between the last two. Only Claude Code's writes get a pause reason (`pauseExpires`).

Tests: `TestSpend_CategoriesSumToCost`, `TestSpend_ZeroCostCall`, `TestSpend_InterleavedLanes`, `TestSpend_EmptyPeriod`.

## In the report

`spend` of `agents report --json`:

- `categories` and `cache_writes` (`reason`, `writes`, `tokens`, `cost_usd`).
- `watchtower`: `tools_usd`, `brief_usd`, their `share` of this workbench's spend, and `weekly_share` of the last 8 weeks.
- `own_ai`: Watchtower's own AI, `llm_calls` of surface `watchtower` or `workbench` ([ledger](llm-usage-ledger.md)). `llm_calls` has no workbench column, so it is global and never added to one workbench's numbers. Its share is `usd / (usd + agents_all_usd)` over every workbench with events. It starts at `since`: the period's start or the first day the ledger still keeps (`db.LLMPruneCutoff`, 89 days back), whichever is later.

On the Desktop these are the cards **Where the money goes** and **What Watchtower itself costs**. The **Tokens / Cost** switch of the Context block converts the baseline parts and growth rows; without a price it stays in tokens.

## Daily tables

| Table | Row | Writers |
|---|---|---|
| `agent_log_daily` (`agentlog.db`) | workbench, local day, agent: sessions, calls, tokens, cost, the five categories, Watchtower's tools and brief, a signature | the rollup (`UpsertDaily`), adoption (`moveDailyRows`) |
| `agent_log_disk_snapshots` (`agentlog.db`) | workbench and day: CLAUDE.md bytes and lines, rules bytes; the first write of the day stays | the rollup |
| `llm_daily` (`watchtower.db`) | day, surface, purpose (`process:<name>` when empty) | `db.RollupLLMDaily` |

A day is the daemon's local calendar day. A call belongs to the day of its `ts`, a session to the day it started. No code drops a row of these tables (AGENTLOG-08).

**The agents' rollup** (`agentreport.RollupDaily`) runs after the scan in `phaseAgentAnalytics`, once per workbench and local day, and again on later cycles while work is pending or the scan is behind.

- **Signature.** It compares each finished day with the stored row: call count, cost, token sums, sessions that started, and two more. `sig_parser` sums the parser version each call was read under (0 for a call past its file's `read_offset`), so a reparse that keeps the tokens but changes the sizes still rewrites the day. `sig_results` covers the tool results that feed the day's calls, so a result paired later rewrites it too.
- **Size.** Days that differ are recomputed, oldest first, at most 14 a pass (`RollupDaysPerPass`) and within the phase's budget, one short write transaction a day. The next cycle goes on. Today is never written.
- **Moved calls.** A stored day without calls left (a replay moved them) becomes a zero row, not deleted. Zero rows are written last, and only when every other day of the pass was written: until the new day is stored, the old row is where the calls count (`TestRollupDaily_MovedDayZeroedOnlyAfterItsNewDay`).
- **Failure.** A day that fails (a read, its write, or categories that do not sum to the day's cost) is skipped and named in the daemon log; later days and the disk snapshot still run; the next cycle tries it again (`TestRollupDaily_FailedDaySkippedAndRetried`).
- **Race of the two writers.** Each writes in one transaction, and `UpsertDaily` skips a workbench that owns no session any more, so the second to commit sees the first's result.
- **Adoption** moves a deleted workbench's daily rows, summed by day and agent, when it has no session left. Disk snapshots never move.

**The ledger's rollup** runs in `phaseLLMLedger` before the prune and recomputes every finished day in one transaction. When it fails the prune is skipped for the cycle (`TestAgentlog08_PruneWaitsForRollup`). The gate is per day, not per call: a call recorded after its day's rollup can be pruned without being counted ([ledger limits](llm-usage-ledger.md)).

## watchtower agents history

`watchtower agents history --by day|week|month [--workbench N] [--agent all|<agent kind>] [--json]`. It only reads. 30 days, 26 weeks (from Monday) or 12 months.

- Finished days come from the daily tables. Today is computed live from the events and `llm_calls` with the same walk.
- Without `--workbench` the numbers sum every workbench with daily rows, also with analytics off or deleted, and `own_ai_usd` is filled. With one it is `null`.
- Keys are pinned by `TestAgentsHistoryJSON_PinnedKeys`.

**Markers** show a change beside the cost: `claude_md` and `rules` (two snapshots in a row differ), `skills` (the listed names of two main-lane sessions in a row differ), `coach` (an accepted or rolled-back proposal; a global one is prefixed "global:").

- The effect compares the median cost per session in the 7 days before and after. Either side under 5 sessions (`markerMinSessions`) gives `null`, "too early". An after-window that reaches today counts today's live sessions (`TestHistoryMarkers_AfterIncludesToday`).
- Snapshot and skill markers need one workbench; All shows only global coach markers. `claude_md` and `rules` markers cannot be older than the first snapshot.

**Desktop.** **History…** opens `AgentAnalyticsHistoryView` over the overview; an open session detail wins. `AgentAnalyticsHistoryCenter` runs the command on show and on a picker change, then every 60 s, with the same rules as `AgentAnalyticsCenter`. While History is open the overview does not poll. A CLI without the `history` verb shows an empty state that asks to update.

## Limits

- **Adoption over several folders.** When different workbenches adopt the sessions of one deleted workbench, the last adopter also gets the days an earlier one took, and the earlier one rolls them again from its events. The last one's next pass zeroes the rows none of its calls back. A double count in All stays only for days before its oldest day with a call.
- A stored day before the workbench's oldest day with a call is never compared again. If a replay moved all its calls later, it keeps counting them.
- Events that arrive late for a day already rolled up are taken by the next local day's run.
- A failed day shows as $0 until a later pass writes it; History says so only in general.
- A workbench turned off during a day loses that day: today is never written, and a workbench that is off is not rolled up.
- The first owner prompt is charged to the baseline's categories, because the ratio is calibrated on that call. The context and skills blocks share the ratio, so the walk keeps it to stay in step.
- Skill markers do not know the lane: `agent_log_skill_listing` has no such column. They look back at most 180 days (`skillBaselineDays`).
- The CLAUDE.md marker is the net change of two snapshots, not each edit.
- The Cost switch leaves top sources and compactions in tokens. A mix of priced and unpriced calls can show "$0.00" rows.
- In History a bucket is "price unknown" only with sessions and $0 in all, so a partly unpriced range shows too little. The cost-per-session line breaks at buckets without priced sessions.
- History keeps polling under the workbench setup overlay.
