# Agent analytics: Codex, Copilot, OpenCode and Antigravity

How the sessions of the agents other than Claude Code are found and read. Start with [agent-analytics.md](agent-analytics.md). All four share one rule: a session counts only when a terminal row of the workbench has or had its conversation (AGENTLOG-04, through the ledger `terminal_session_agent_sessions`). Nothing walks an agent's home, and nothing is reached through a symlink.

| Agent | Seam | What is read |
|---|---|---|
| Codex | the session adapter's `Transcript`, parsed by `agentlog.ParseCodex` | the rollout file, zstd too |
| Copilot | `agentlog.SessionLogs` | `session-state/<id>/events.jsonl` in Copilot's home |
| Antigravity | `agentlog.SessionLogs` | the conversation's `transcript_full.jsonl` |
| OpenCode | `agentlog.AnalyticsPuller` | an export from its CLI; it keeps no file |

A module with `SessionLogs` or `AnalyticsPuller` is found through the harness registry; no shared code names the agent. `harness.AnalyticsReport` tells the report what an agent's import can measure: compactions, denials, whether a pause keeps the cache, the price id of a model, the wording of hints.

The Context and Skills blocks measure Claude Code only. These sources hold no baseline parts and no skill listing.

## Codex

- **Finding the rollout.** `db.WorkbenchCodexSessions` lists every conversation id the workbench's Codex tabs have had. The adapter's `ImportFile` takes the stored path when it is named `rollout-*-<id>.jsonl` and lies under `$CODEX_HOME/sessions` or `archived_sessions`; else it looks in the dated folders, then in the archive.
- **Checks.** Every folder below the root and the file are checked with `Lstat`. The rollout is read only when the cwd in its own `session_meta` is the workbench's (the longest folder wins). Not found: `codex_rollouts_missing`. Another cwd: `codex_outside_workbench`. An unreadable `session_meta` is a failed file.
- `internal/agentlog` has no discovery of its own and never opens a rollout itself (`TestAgentlog_CodexImportGoesThroughAdapterTranscript`, `TestAgentlog_NoInterimRolloutDiscovery`).
- **`CODEX_HOME`.** An absolute `$CODEX_HOME`, else `~/.codex`. The Desktop starts the daemon with the login shell's `CODEX_HOME` and takes nothing else from that environment (`DaemonManager.daemonEnvironment`), so the daemon looks where the owner's shell writes. `agents scan` from the Desktop has it through `CLIRunner`.
- **Reading.** A zstd rollout is unpacked in memory; the file is never written (AGENTLOG-05). Offsets are in the unpacked text, so compression does not change them. A read past 0 starts with the stored model and cwd (`agentlogdb.CodexResumeState`).

### Rows

- One `api_call` per `token_count`, from `last_token_usage`; the model is the last `turn_context` model. Fresh input = `input_tokens` − `cached_input_tokens` − `cache_write_input_tokens`. The cache write is stored as `cache_write_5m_tokens`; output includes reasoning. A negative fresh input is stored as 0 and counted in `codex_usage_mismatch`. A count without usage is an unknown record (`<codex-token-count>`).
- One `owner_turn` per owner message (the Watchtower brief is trigger `hook`) and per interrupted `turn_aborted` (trigger `interrupt`).
- One `tool` per call, paired with its output. Shell calls are stored as `Bash` with the verb, `apply_patch` as `Edit` with the first file, MCP calls under their name. A non-zero exit code is an `error` of class `exit_code`.

### Counted once

- Keys are made of content that a fork or resume repeats: for a call the lineage plus the last and total usage figures, never the time of the line; for a tool its call id; for an owner message its item id (legacy and abort lines: the line's time).
- The lineage is the id of the last `session_meta` before the first event. A fork shares it with its parent, an unrelated session does not.
- Only a session's own `session_meta` sets its folder, branch and start, and a read past 0 never moves the start back. So the parent stays the earlier session and keeps the repeated rows. A tool result fully pairs only a row that its own batch's sessions own (`batchOwners`): a re-stamped fork never changes the time of the parent's call. A result that only the fork has still fills the parent's pending row, without a duration.

### Sub-agents

- A rollout Watchtower reads names its sub-agents in `collab_agent_spawn_end`. Each becomes an `agent_log_subagents` link under the root session, at most 8 deep (`sessionfeed.MaxSubagentDepth`; deeper is `<codex-spawn-too-deep>`), and sets `spawned_agent_id` on the spawn call.
- `scanCodexChildren` then reads each linked child by its id. It reads at most the first 64 KB up to the first line, and goes on only when the child's `session_meta` is that thread and names the root or another linked child as parent.
- A child's calls and tools are stored under the root with `agent_id` = the child and the same content keys. It writes no owner turn and no session row, and counts in the root's workbench whatever its own cwd.
- A child not found yet counts as missing and is looked for again. Links found on the way are followed in the same pass. No other rollout is ever opened (`TestAgentlog04_CodexUnnamedRolloutNeverOpened`).

### Price

`pricing.CodexCost` uses OpenAI's standard, short-context rates by exact model id; the price page and the date are in a comment there. A cache write uses the published 30-minute rate where there is one, else the input rate. `agentlog.CostFor` picks the table by agent; an event without a session row is priced as Claude.

### Codex limits

- A sub-agent whose spawn line is missing is not read.
- A vanished rollout is not marked missing; `codex_rollouts_missing` counts it and its rows stay.
- The higher rate above 272K input tokens is not applied, so very long sessions are under-priced.
- If Codex re-stamps a forked copy, its legacy owner lines and interrupts count in both sessions. No recorded fork was there to check.
- Two forks of one parent whose answers have the same ten usage figures after the fork point share one row, owned by the earlier session.
- Only a non-zero exit code marks a failed call. Failed patches, sandbox or approval denials and MCP errors are stored as `ok`; compactions are not stored.
- Each scan searches the date folders once per row without a usable path, and opens again a rollout that is not the workbench's to read its cwd.

Tests: `TestScan_CodexReReadOnceUnderNewParserVersion`, `TestRepriceAgentLogEvents_PerAgent`, `TestAgentlog_CodexParentTotalsExcludeChildren`, `TestAgentlog_CodexKilledBetweenParentAndChild`, `TestAgentlog05_CodexReadOnly`, `TestCodexTranscript_ChildImportFileChecksParentAndSymlinks`, `testDaemonEnvCarriesLoginCodexHome`.

## Copilot

`internal/harness/copilot/analytics.go` and `analytics_locate.go`; the whole harness is in [copilot-harness.md](copilot-harness.md).

- **The file** is found by the session id in the Copilot home recorded for it, never by the stored path. The returned path has one spelling, because rows are keyed by it and a second spelling would read the log again from 0. A log found nowhere counts in `session_logs_missing`.
- **Rows.** An `owner_turn` per user message (the brief is trigger `hook`) and per abort; an `api_call` per usage record; a `tool` per call. Keys are the session and the line's offset, as the log only grows; a tool has its call id. A call denied by a permission rule stays `denied`, whatever completion follows it and in whichever slice.
- **Cost.** Copilot bills in its own units, so a call costs 0 with `cost_estimated`. The last reported total is kept as `reported_nano_aiu` on the session, in nano-units: absent is unknown, 0 is a reported 0. It is never turned into dollars (`TestAgentsReportJSON_ReportedAIUnits`).
- Compactions are not stored.

## OpenCode

OpenCode keeps its chats in its own database, which Watchtower never opens. `SessionsToImport` picks conversations, `Import` exports and maps one. Code: `internal/harness/opencode/analytics.go`, `analytics_export.go`; contract AGENTLOG-09; harness: [opencode-harness.md](opencode-harness.md).

- **Candidates.** Every conversation the workbench's rows have had (`db.WorkbenchAgentConversations`) whose settled time is newer than the cursor's `idle_at`. The settled time is the idle's `agent_state_at`; for a row that closed or crashed in a turn, its last state time once the session host says the program is gone; for a relaunched row, the start of the new run; for a replaced conversation, the last replacement.
- A row without any state is read once while it runs and again when its program is gone. A row at work is no candidate. When the session host does not answer within 10 s (`liveRowsTimeout`), every row counts as running and one failure is counted.
- **Import.** `opencode session export <id> --standalone`, with no transaction open. Then transactions of at most 1000 rows, each with the cursor at its last message; only the last one moves `idle_at`, so a crash goes on from the stored cursor.
- **Writers** are the daemon and `agents scan`. The compare-and-set on `revision` decides; the loser writes nothing more. `ApplyPulledBatch` writes every cursor column, `TouchAgentLogCursor` (a failed attempt) only `imported_at`, `waiting_at` and `revision`.
- The cursor is per workbench folder, so a workbench that does not own the conversation settles it only for itself.
- **The cursor stops** before an answer without an end, before a tool still running, and before a sub-agent whose rows are not stored. When its message is gone from the export (the owner undid it), the whole export is mapped again; keys make that harmless and stored rows stay.
- **Sub-agents** are conversations of their own, stored under the root down to depth 8 (deeper: unknown record `subagent-too-deep`). A child still at work when the parent goes idle holds the parent's cursor until the parent is idle again, its program ended, or 1 h passed (`childRetryEvery`). A hold by the budget or a failure does not wait. A child that names another parent is not stored here and not asked for again by this parent (cursor `<parent>/<child>`); its own cursor is untouched.
- **Budget.** Checked between exports. Each module gets one import per workbench and scan even when files used the budget up; in it one new sub-agent is read too, so each scan gets at least one level deeper. The least recently tried go first, so one that always fails does not hold up the rest. Among the sub-agents of one conversation, one found at work for this same idle goes last while its hour runs.
- **Failures.** A timeout, a bad export, an export that does not say where it ran, a sub-agent's without its parent or time, or a missing CLI counts in `failed_files`, and the conversation stays a candidate. "No such session" and a foreign folder settle it until a newer state.
- **No file row.** `source_path` is `opencode:<conversation>`; it counts as one stored transcript and is never marked missing.

### Cost of OpenCode

- `cost_usd` is OpenCode's own figure, stored as `PriceReported`; 0 for a local model is a known price. `output_tokens` = output + reasoning. That OpenCode counts the two apart comes from its ACP totals; no captured export had reasoning.
- The model is stored as `provider/model`. The spend walk needs a listed price only to weigh the parts of a call, never for the cost. `listedVendors` gives it for a vendor's own provider only: `anthropic/claude-…` and `openai/gpt-…`, by exact id. Clouds, gateways, subscriptions, local providers and unknown ids stay Not measured.
- A provider is known only by its name: an owner who points `anthropic` at a gateway still gets the vendor's ratios. They are the short-context ones.
- The name is read when the report is built, so old rows are split without a new import. Finished days in `agent_log_daily` keep their split, as their signature does not change.
- Hint H7 compares bare ids, so it stays silent for OpenCode sub-agents: it would price their tokens anew.
- A call reported as free or without a cost has nothing to split. A cost or count below zero is read as missing.

### OpenCode limits

- A failed model answer stores no `api_error`. The shapes of a failed tool and of an interrupted turn were never captured in an export; they are read after the events' shapes.
- The ledger keeps no visits. The tail of a conversation resumed inside one TUI and left for one seen before can be missed.
- A conversation replaced earlier is exported once more when its row gets another new one.
- When scans of two workbenches claim one new conversation at the same moment no row doubles, but a target may be relative to the other folder.
- When one conversation is open in two rows and the row of its last turn closes, a sub-agent at work is taken as over; its tail is stored after the parent's next idle.

## Antigravity

`internal/harness/agy/analytics.go`; harness: [agy-harness.md](agy-harness.md). Watchtower's own AI calls through agy have no terminal row and never count here; the usage ledger has them. The stored path is not followed: one that passed the checks would be the same file.

- **Rows.** An `owner_turn` for each prompt (told apart as the feed does), for a subagent's answer and for an interrupt; an `api_call` for each answer; a `tool` for each call. A compaction (a `CHECKPOINT` step) gives an `api_call` with the tokens of the summary and no model and, when done, a `compaction` with the size before it; the size after it and who asked are not in the step.
- **Keys** are the conversation and the step's `step_index`. A step without a whole number gives no row and counts as unknown. Two steps with one number are one row of a kind: the later trigger, target and result win, the first name and time stay, the tokens are of the answer that wrote more.
- **Pairing.** Results name no call, so the importer uses the feed's rule (`calls.match`). An answer and its results are one unit: the offset stays before the answer until every result is there or the next answer comes, and a slice is not cut inside it. What is known is stored meanwhile and updated by the next read.
- One thing waits: the interrupt that a canceled call means, because a later result may say the owner declined a call beside it.
- However a transcript is cut into reads, event and result rows end the same (`TestAgyAnalyticsEveryCutGivesTheSameRows`). The session row can differ in its start and its model.
- **Outcomes** are the captured ones only: ok, error, denied by the owner, denied by a hook, interrupted. A result that cannot be read leaves its call `pending`. After a line without a readable type the plain results are given to no call; an unreadable answer closes the calls before it (`calls.missed`).
- **Cost.** The price tables have no Gemini model: cost 0 with `cost_estimated`. A session without token counts says "tokens not reported by Antigravity" (`tokens_note`).
- **Stops.** Rows and offset are one transaction. A file that got shorter is read from the start: kept steps are the same rows, lost answers keep theirs (`TestAgyAnalyticsRewrittenShorter`).
- **Two writers** (daemon, `agents scan`) may read one slice; the first commit wins. While an answer waits for results the offset does not move, so both can store it: no row doubles, but `events_written` counts twice, and the one that read less and stores last puts older outcomes back until the next scan.

### Antigravity limits

- A subagent has its own conversation and `SessionLogs` cannot name a second file, so its tokens and tools are missing from the totals.
- Only `/compact` was captured; an automatic compaction is assumed to write the same step.
- The long-session hint (H6) ranks by cost, so it never shows for agy.
- The interrupt of a canceled call is never stored when neither the missing result nor a next answer comes. The same after a canceled `invoke_subagent`, which names no subagent.
- If agy numbered the steps anew, rows of different steps would overwrite each other. No path that rewrites the file was seen. A rewrite that lost only a result line would give the next result to the wrong call.
- agy stamps a step when it starts, so a long answer counts partly as waiting.
- A transcript replaced by another that is not shorter is not noticed (the same for every file importer).
- After a crash the lines of an open unit may count twice in the unknown-line counts.
