# Agent analytics

Turn analytics on for a workbench and see every agent session run in its folder: tokens, cost, tools, skills, errors, denials, interruptions, where the time and money went, and what to change. Watchtower reads the agents' own transcripts, writes normalized rows without text into its own file `agentlog.db`, and answers from those rows.

This page covers the import core: data, writers, move, dedupe, price, commands and contracts. The parts:

- [Claude Code transcripts](agent-analytics-claude.md): discovery, the parser, its stored facts, reparse.
- [Codex, Copilot, OpenCode and Antigravity](agent-analytics-agents.md): how each is found and read, and its limits.
- [The report and the pane](agent-analytics-report.md): time model, tasks, the Context, Skills and Trouble blocks, `agents report`, the Desktop pane.
- [Hints](agent-analytics-hints.md): rules, thresholds, ranking, wording per agent.
- [Spend and daily history](agent-analytics-spend.md): where the money goes, daily tables, `agents history`.

The coach that proposes edits from these numbers is in [agent-coach.md](agent-coach.md). Specs: [ingest core](../superpowers/specs/2026-10-15-agent-analytics-core-design.md), [report](../superpowers/specs/2026-10-16-agent-analytics-history-design.md), [own database](../superpowers/specs/2026-10-18-agentlog-db-design.md).

## Where the code is

| Part | Place |
|---|---|
| Scan, Claude and Codex parsers, seams for the other agents | `internal/agentlog` |
| Tables, migrations, queries, the move | `internal/agentlogdb` |
| Importers of one agent | `internal/harness/<agent>/analytics*.go` |
| Time model, blocks, hints, spend, history | `internal/agentreport` |
| Prices | `internal/pricing` (`internal/agentlog/pricing.go` forwards to it) |
| Transcript file helpers shared with the session feed | `internal/agentfiles` |
| Daemon phase, CLI | `internal/daemon/agent_analytics.go`, `cmd/agents.go` |
| Pane | `WatchtowerDesktop/Sources/Views/Workbench/Analytics/`, `AgentAnalyticsCenter`, `AgentAnalyticsHistoryCenter` |

## Tables

The rows live in `<workspace>/agentlog.db`, beside `watchtower.db`. The reason: a bulk import must not share the one write lock of `watchtower.db` with sync, the Desktop and the agent hooks; a full import once held it for minutes at a time. Only the switch, `projects.agent_analytics` (0/1), is in `watchtower.db`, as a workbench setting.

- **Opener.** `internal/agentlogdb` owns the file: one connection, WAL, `synchronous=NORMAL`, foreign keys on, `busy_timeout=5000`, `BEGIN IMMEDIATE`, mode 0600, the workspace's database key. Its migrations are its own (`goose_db_version` inside the file, a `.migrate.lock` next to it). It does not use the lock-metrics driver, so `watchtower db lockstats` shows no analytics site.
- `internal/db` keeps only the `watchtower.db` reads that analytics needs (workbenches, worktrees, terminal sessions, `AgentReportTargets`) and the switch.

| Table | Holds |
|---|---|
| `agent_log_files` | per transcript: size, mtime, `read_offset` (end of the last complete line), `parser_version`, `carry`, `missing_at` |
| `agent_log_sessions` | per session: `agent`, `project_id`, `folder_path`, `home_cwd`, `terminal_session_id`, `source_path`, branch, last model, start and end, `reported_cost_usd`, `reported_nano_aiu` |
| `agent_log_events` | one typed stream: `api_call`, `owner_turn`, `tool`, `skill`, `compaction`, `api_error`, `pr_link`, each with a unique `key`, tokens, cost, sizes and `src_path` + `src_offset` into the transcript |
| `agent_log_context_parts` | per session and lane (`agent_id`): bytes of each part the lane's first API call carried |
| `agent_log_skill_listing` | per session and skill: bytes in the listing |
| `agent_log_subagents` | per session and `agent_id`: `agent_type`, `depth`, `finished` |
| `agent_log_cursors` | per agent, conversation and workbench folder: how far a pulled conversation is read ([OpenCode](agent-analytics-agents.md#opencode)) |
| `agent_log_import` | per workbench: `complete`, `files_stored`, `updated_at` of the last scan |
| `agent_log_daily`, `agent_log_disk_snapshots` | daily history, kept for good ([spend](agent-analytics-spend.md#daily-tables)) |
| `agent_log_meta` | `moved_from_main`: when the one-time move finished |

`agent_log_session_totals` is a view that sums the events. Its `owner_turns` leaves out the triggers `notification`, `hook` and `interrupt`; interrupts are in `owner_interrupts`.

Rules of the columns:

- `project_id` and `terminal_session_id` have no foreign key: those tables are in another file. `projects.id` is never reused. Each scan starts with adoption: rows of the folder whose `project_id` is NULL or no live workbench go to this workbench.
- `terminal_session_id` is resolved from `watchtower.db` before each slice is written and kept once set, so it can name a deleted session. Nothing reads it today.
- `NULL` in `result_bytes`, `pre_tokens` or `post_tokens` means "not measured", never zero.
- The tables take any agent's rows (no CHECK on `agent`). Which transcripts are read is decided in Go (AGENTLOG-04).

## The one-time move

`agentlogdb.MoveFromMain` copies the rows an old release kept in `watchtower.db` into `agentlog.db`, once, and then deletes them there.

- It runs in the daemon before it starts, in the analytics phase of every cycle while it is not done, and in `agents enable` and `agents scan`.
- Files, then sessions, then events; 5,000 rows a transaction, `ON CONFLICT DO NOTHING`. The marker is set with the last chunk. Any other constraint failure stops the move before the marker, with nothing deleted. The delete goes in slices of 5,000 rows, one short write each.
- A flock on `agentlog.db.move.lock` keeps two movers apart; the second waits up to 2 minutes and then fails. An interrupted move goes on without duplicates.
- Until the marker is set a scan refuses (`agentlogdb.ErrNotMoved`): scanning into an empty file table would reparse every transcript from 0. `agents report` and `agents stats` never move; they answer from `agentlog.db` as it is.
- A new install finds empty tables and only sets the marker.
- Rows that an older binary writes into `watchtower.db` after the marker are deleted by a later move, not copied. A scan brings them back while the transcript exists.

**The empty tables stay in `watchtower.db`.** An older binary on the same data still declares them and would log a drift error on each open without them. They are not in `schema.sql`, `TestAllTablesExist` or the AI prompt's schema; the golden snapshot and the Swift test schema still list them, as dumps of a migrated file. `CheckSchemaDrift` neither reports nor recreates them (`TestCheckSchemaDrift_ToleratesLeftoverAgentLogTables`).

## Dedupe and ownership

- **Keys.** An `api_call` is `<message id>:<request id>` (the session uuid in place of a missing request id); a later record wins for tokens, because streaming repeats the call with a growing output count. Others: `tool:<tool use id>`, `skill:<record uuid>:<n>`, `<kind>:<record uuid>`. A record without a uuid uses `<path>:<byte offset>`. Reading a file again adds no row.
- **Replays.** A record repeated by a resume or a fork belongs to the session with the earliest `started_at` (tie: the smaller uuid). A later scan that finds an earlier owner moves the row, so the order of scans does not matter.
- A subagent call whose message id is in the parent under another request id is a replay and is skipped.
- **Outcomes:** `ok`, `error`, `denied`, `interrupted`; a tool call without its result stays `pending` until a later scan pairs it.

## Scanning

`agentlog.Scan` adopts rows, reads each candidate transcript, imports the pulled conversations, marks vanished files and reprices old rows. The daemon and `agents scan` can run it at the same time: an offset compare-and-set decides, and keys make a second write harmless.

- **Incremental.** A file with the same size and mtime is skipped; else it is read from `read_offset`. It is read from 0 when it got shorter or its `parser_version` is not the current one of its agent.
- **Slices.** At most 1000 rows (`batchRows`) a transaction, parsed before the transaction opens, each with its own offset. The reason: session hooks wait for a write lock only 0.5 to 1 s. Repeats and results across a slice pair in the database as across two scans.
- **Budget.** Checked between slices. A stop mid-file keeps the slices, stores `size` = the offset and an empty `mtime`, so the file never looks unchanged, and goes on next scan. Until then the session shows in part. A stop never marks unread files missing.
- **Failures.** One file that fails counts in `failed_files`, keeps the offset of its last slice and is retried next scan; the others are read. Only setup errors fail a scan.
- A slice without timestamps never blanks a stored `started_at`. A vanished file gets `missing_at`; its rows stay (AGENTLOG-03).
- **Import progress.** Each scan ends by writing `agent_log_import`, also after a budget stop. `complete` is 1 when it got through its list; a file that always fails does not hold it at 0. `files_stored` counts the workbench's main transcripts. No total is shown: the candidate folders also hold other folders' transcripts, and ownership is known only when a file is read.

## Price

- Anthropic prices are keyed by exact model id with explicit aliases, never by prefix. A 5-minute cache write costs 1.25x input, a 1-hour one 2x; cache read, long-input tier and fast speed are per model. Codex has its own table ([agents](agent-analytics-agents.md#price)).
- A model, tier or speed the table does not know costs 0 with `cost_estimated = 1`.
- Any change of a table bumps `pricing.Version`. The next scan reprices old rows from stored tokens, 1000 a transaction; no transcript is needed. A cost the agent itself reported (`agentlogdb.PriceReported`) is never touched.
- `reported_cost_usd` is Claude Code's own total, kept to check ours; `agents stats` prints both. The Desktop has no price table.

## Running it

- `watchtower agents enable --workbench N` sets the switch, runs the move, asks the daemon for a cycle and returns without scanning. `--json`: `workbench_id`, `enabled`, `import`, `daemon_nudged` (false when no daemon runs or the signal failed; the text then says to start it).
- `agents disable` clears the switch. Nothing is deleted.
- `agents scan [--json]` scans now and reprices; it refuses when analytics is off. Its counters make drift of a format visible: `unknown_records` (by type, with `<invalid>`, `<no-session>`, `<codex-no-call-id>`), `failed_files`, `codex_rollouts_missing`, `codex_outside_workbench`, `codex_usage_mismatch`, `session_logs_missing`.
- `agents stats --json` prints totals with pinned keys (`TestAgentsStatsJSON_PinnedKeys`). `agents report` is in [the report](agent-analytics-report.md#watchtower-agents-report), `agents history` in [spend](agent-analytics-spend.md#watchtower-agents-history).
- The daemon logs the first failure of a scan. For a Codex rollout that is the step, the session id and the error class, never the path (FILES-01); a Claude transcript's store error names its file.

**The daemon phase** (`phaseAgentAnalytics`) is the routine importer. It does nothing when no workbench has the switch on.

- A cycle has 20 s for scans and 10 s for daily rollups, each divided by the number of enabled workbenches. Budgets are checked between pieces of work, and one pulled conversation per module is imported even when the budget is spent, so a cycle can take longer.
- When `agentlog.db` cannot be opened the phase is off for this daemon run (logged once). It never falls back to `watchtower.db`.
- A failed move skips the cycle and is tried again in the next one (logged once per run).

## Limits

- Claude Code is read only under `~/.claude`: no `CLAUDE_CONFIG_DIR`.
- Import works by scanning, not by hooks: the Stop hook does not fire on an interrupt, so a sweep is needed anyway.
- No transcript format is documented; the parsers skip what they do not know and count it.
- Losing `agentlog.db` loses the rows of deleted transcripts. Scans bring back only what still exists, and Claude Code deletes a transcript after about 30 days.
- The split of tool time into run time and the wait for a permission prompt would need hooks; transcripts do not have it.

## Contracts

AGENTLOG-01..09 in [the inventory](../inventory/agent-analytics.md): no transcript text; each API call counts once; metrics outlive their source; only the workbench's transcripts are read; read-only on the agent's files; time adds up; hints cite evidence; daily history is kept for good; OpenCode conversations are pulled once, without content.

- **PROJ-02 exception.** Deleting a workbench does not touch `agentlog.db`. The rows stay with their `folder_path`, and a workbench created later on the same folder adopts them on its first scan (`TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted`).
- **FEAT-03 exception.** Enabling loads the folder's history in the background. The switch is a workbench column, not a registry entry; it makes no AI call and reads only local files. The phase is in FEAT-01's list, gated by that column (`TestPhaseAgentAnalytics_InertWithoutEnabledWorkbench`).
