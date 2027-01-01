# Agent analytics: the report and the pane

How stored rows become times, tasks and the Context, Skills and Trouble blocks, what `watchtower agents report` prints, and how the Desktop pane shows it. Start with [agent-analytics.md](agent-analytics.md). Spec: [history and report](../superpowers/specs/2026-10-16-agent-analytics-history-design.md).

`internal/agentreport` is pure: the caller loads the rows. Go owns every rule and hands JSON to the Desktop; no rule is repeated in Swift. The report never opens a transcript.

## Time model

- **Walk.** The main agent's events (`agent_id = ''`) in `(ts, src_path, src_offset)` order. Each gap between two events belongs to exactly one category, so the categories add up to the wall time: `model`, `tool` (by class), `background`, `owner`, `away`. `active = wall - away`.
- **Tool classes** (`ToolClass`): `build_test`, `git` (`git`, `gh`), `read_search`, `edit`, `mcp`, `subagents_fg` (an Agent, Task or `spawn_agent` call that is not in the background), `other`. A background launch is `other`: its duration is only the launch. While tool calls overlap, the gap goes to the open one that started first.
- **Turn end.** A turn ends on an `api_call`, an `api_error` or an interrupt. After an interrupt the gap to the next prompt is the owner's, not the model's (`TestTimeModel_InterruptEndsTurn`).
- **Wait.** It runs from the turn end, across `compaction`, `pr_link` and `skill`, to the next `owner_turn` whose trigger is not `hook` (a hook answers at once, so the gap before it is `model`).
  - The part covered by a background span is `background`.
  - The rest is `background` too when a `notification` turn closes the wait: the agent was working. Else it is `owner` for the first 30 minutes of the wait (`AwayAfter`) and `away` after.
  - So "waiting for you" never holds time before a notification.
- A tool still pending when an `owner_turn` comes does not swallow the wait: its run time is unknown, and too much tool time is the worse error.
- **Subagents** (`SessionSubagents`). A span is a subagent's first to last `ts`; background and type come from the call that spawned it (none found: foreground). Fields: `count`, `foreground`, `background`, `peak`, `busy_ms` (sum), `union_ms`, `avg_parallel` (busy / union), `blocked_ms` (main agent inside foreground calls), `serial` (foreground spans that overlap no other). Inside a subagent there are no waits; time without a tool is model time.
- **Old-format sessions** have a source file read under a parser version below 2. They keep tokens and cost in the totals, are left out of the time model, subagents, commands and hints, and carry `old_format`.

## Tasks

`Tasks` reads `target_status_history` of each board target. Only touched targets are listed (agent time, cost or a session naming them), costliest first, at most 50 (`TasksMax`); `tasks_more` counts the rest, and hints still judge all.

- Calendar time runs from the first `in_progress` to the last close (`done` or `dismissed`; an open target to now), split into `in_progress`, `in_review`, `blocked`, `todo`.
- A target's sessions are those that called a workbench tool naming it (`#<id>`) or a sub-target.
- Agent time and cost are the session's inside the target's `in_progress` and `in_review` windows. With no window, or with all calls outside them, it is the span from the session's first to last call naming the target.
- A stretch with several targets open in one session is split equally, and the rows are `shared`. Only leaves accumulate; a group sums its leaves. A call that names a group only adds the session to its list.
- Cost counts every lane, time only the main one.

## Cost, models, commands

- Cost is the stored `cost_usd`; `cost_estimated_calls` counts the calls with an unknown price.
- `models` sums by model: main and subagent cost, tokens, cache read share (cache read / all input).
- `commands` sums tool calls by verb with class, runs, errors, total and average time. A pending call is a run without a time.

## The Context block

Built by `agentreport.Context` from the measured sessions: every source file at parser version 3 or above. `facts_sessions` counts them out of `sessions`. Older rows are not measured, never zero.

- **Baseline.** `baseline` is the main agent's lanes, `subagent_baseline` the others'. A lane's baseline is the context of its first API call (input, cache read, both cache writes). `tokens` is the median over the lanes, `parts` its split by part name, largest first.
- **Tokens per byte.** A lane's own ratio is its baseline tokens / its parts' bytes. A lane without a stored call or without parts uses 2.6 bytes a token (`defaultBytesPerToken`). So figures per source are estimates, not the provider's count.
- **Growth.** Per lane, between two calls the context grew by Δ. Δ ≤ 0 (a compaction, a clear) is skipped. Δ is explained in this order:
  1. On a subagent's second call the late listings (`agents`, `deferred_tools`, `mcp`, `skills`) move to that lane's baseline, at most Δ: a subagent gets them only after its first call. Never for the main agent, where a listing after the start is growth (`TestContext_LateBaselineCappedByGrowth`, `TestContext_MainLaneHasNoLateBaseline`).
  2. The previous call's output without its thinking: `model`.
  3. The previous thinking, when `thinking_kept`: `thinking`.
  4. Tool results and the stored `inserts`, by bytes × the lane's ratio; in proportion when they explain all of the rest, else each its own size.
  5. What is left is `owner` when an owner turn came in between, else `unmeasured`.
- **Insert classes as sources:** `instructions`, `hooks`, `notifications` and `owner` keep their names; `agents`, `mcp`, `deferred_tools` and `skills` are `tool_lists`; `other` is `reminders`. A tool is named by itself.
- `unmeasured` covers `tool_reference` results, tool results never written to the transcript, and rows stored before the parser kept inserts.
- **`top_sources`**: the 10 tool + target pairs with the most growth.
- **`repeated_reads`**: files read 3 or more times in one session with no edit of them in between, top 10 by tokens. A read after an edit starts a new run. `<outside>` (any file outside the workbench folder) is never one. `reads` and `session_uuid` are of the worst run, `tokens` of every such run.
- **`compactions`**: count, median size before and after where measured, sessions.
- **`disk`**: bytes and lines of `<folder>/CLAUDE.md` and bytes of the regular files in `.claude/rules`, read when the report runs; 0 when missing. CLAUDE.md is opened only when `os.Stat` says regular file (a symlink is followed, a FIFO or device never opened), and lines are counted over the first 1 MB (`claudeMDReadCap`).

## The Skills block

Built by `agentreport.Skills` from the measured sessions. A skill is used when the period has a `Skill` call (`proactive`), a slash command (`slash`), a read of its `SKILL.md` (`read`) or an API call made under it.

- A used name that is not listed counts for the one listed name whose part after the last `:` equals it, because a file read gives the bare folder name and a plugin skill is listed as `<plugin>:<name>`. With none or several it stays bare.
- `listed`, `used` (listed skills with a row, so `used` ≤ `listed`), `listing_tokens` (median per session of the whole listing), `rows` (`name`, `invocations`, `by_trigger`, `cost_usd`, `sessions`; may hold unlisted skills), `never_used` (`name`, `listing_tokens`), largest first.

## The Trouble block

Built by `agentreport.Trouble` from the measured sessions.

- **`classes`**: failed tool calls by `error_class`, with the tool that failed most and the top 5 sessions.
- **`denials`**: denied calls by kind, tool and target, top 10. `user-rejected` ones are rejections instead.
- **`interrupts`, `rejections`, `interrupt_sessions`** (top 10). The work an interrupt stopped runs from the lane's last owner turn to the interrupt. A rejection stops the work up to the end of the rejected call, and the turn goes on from there.
- **`unfinished_subagents`**: the meta file says `finished: false` and the session ended over an hour ago (`UnfinishedAfter`). A meta without the flag, which is most of them, is unknown and never counted.
- **`rate_limited`**: API errors with status 429.

**`lead`.** Context, Skills and Trouble each carry one plain sentence in `digest.language` (`lead.go`), made only from counts, part names, error classes and tool names. It is `""` when the block has no data.

## watchtower agents report

`watchtower agents report --workbench N [--days D | --since YYYY-MM-DD] [--agent all|<agent kind>] [--session <uuid>] [--json]`. `--days` is 7 by default, 0 is all; it excludes `--since` (UTC).

- **It only reads.** It never runs the move, never writes `watchtower.db` and never answers from it. When `agentlog.db` cannot be opened it fails.
- **Keys** are pinned by `TestAgentsReportJSON_PinnedKeys`; the Go structs in `internal/agentreport` are the list. Keys are only added. An empty or disabled workbench gives empty arrays, never `null`.
- **`import.state`**: `waiting_for_move` (no move marker, so no scan runs), `not_started`, `loading` (the last scan stopped before the end of its list) or `done`. `updated_at` is absent in the first two.
- **`--agent`.** A value that is not a registered agent is refused before any read (`agentreport.ErrUnknownAgent`; every usage text takes the list from `agentreport.AgentChoices`). `agent` is the filter, `agents` the agents with sessions in the filtered period, `agent_filter` is present only when two or more agents have sessions without a filter. `context.agents` and `skills.agents` name the agents that carry those facts.
- **`--session`** returns the session with its time, subagents, hints, commands and lanes (the main agent first, then one per subagent; empty for an old-format session). A session the workbench ran but without stored rows gives `no_data: true`, for any agent. Any other uuid is "not found" (`ErrSessionNotFound`). It computes the blocks only for its hints and does not return them.
- **A session row** may carry `tokens_note` ("tokens not reported by …") when its calls have no token counts, and `reported_nano_aiu`, Copilot's own unit.
- The MCP tools `get_agent_report`, `list_agent_sessions` and `get_agent_session` pass the same rows on.
- **Speed.** Nothing is precomputed. `TestBuildOverview_Performance` keeps the overview linear: 5 times the events may cost at most 15 times the process CPU time, and the full 150k-event fixture stays under 10 s of it. It is skipped under `-short` and the race detector.

## The Analytics pane

`WorkspacePane.analytics`, next to Board and Files, for the whole workbench (`AgentAnalyticsPaneView`). `AgentAnalyticsCenter` on `AppState` runs the overview on show and on a change of period (1, 7 or 30 days), then every 60 s while the Workbench tab is on screen. One run per key plus one queued rerun; a failed run keeps the last good value, marked stale. A session detail loads on open and is not polled.

- **Off**: an empty state with **Turn On** (`agents enable`, then a reload). **Loading**: "Loading history" with the number of files while `import.state` is not `done`; what is loaded already shows.
- **Order**: the [coach's](agent-coach.md) sections, then **Statistics**: tiles (Cost, Sessions, Active, Cache hit, Subagents) with **History…**, the main thing (the first hint), Context, Where the money goes, Skills, Trouble, What Watchtower itself costs, What else would save, and a folded Time section with tasks, sessions and commands.
- **Header**: the agent and period pickers, and **Tune** ([tuning session](tuning-session.md)).
- **Agent picker**: All, then every registered agent, shown when the report has `agent_filter` or a filter is set. It drives `agents report --agent` and the coach's `coach status --agent`. A CLI that refuses the flag resets the filter to All. Its tooltip names the agents whose sessions count only when started from a workbench terminal (`AgentKind.countsTerminalSessionsOnly`).
- **Not measured**: a block with `facts_sessions` 0 says "Not measured yet for older sessions", never zero. Old-format sessions are counted in their own line. Context and Skills name the agents they do not measure.
- **Period label** comes from the report's own `since` and `until`, never from the picker; while they differ a loading note shows, so numbers never sit under a wrong period.
- **Fix buttons** (`AgentHintFixAction.make`, pure): Copy Allow Rules (a JSON array fragment), Open Session, Open Waiting for You, Open `<path>` in the Files pane. An unknown kind shows no button.
- **No sum of savings**: hints can cite the same time or money (H1 and H5, H6 and H7).
- The pane skips a report equal to the one on screen, so the poll does not redraw it. Its hooks sit on a stable `ZStack`, so a move between the overview and a session neither hides the center nor reruns the overview.
- The session report of a workbench session shows "Agent time 27m · $12.50 · Analytics" from the loaded overview, and nothing for a missing or old-format row.
- **Go and Swift.** `WatchtowerCore/Models/AgentReport.swift` decodes the Go structs. The fixtures `Tests/Core/Fixtures/agent-report-*.json` are written by the Go builders at a fixed time; rewrite them with `go test ./internal/agentreport -run TestDesktopReportFixtures -update`.

## Limits

- Tool time includes the wait for the owner's answer to a permission prompt. The pane says so; hint H2 flags where it likely matters.
- Parallelism is per session: several sessions in one folder and the load of the Mac are not measured.
- The transcript must still exist for an old session to become measured, so measured history starts about 30 days before the parser that added the facts.
