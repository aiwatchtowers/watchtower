# Behavior Inventory — Agent analytics

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/agentlog/`, `internal/agentreport/`, `internal/agentlogdb/`,
> `cmd/agents.go` or the daemon's `phaseAgentAnalytics`, read this file first.
> Any proposed change that would break a guard test or remove a contract must be
> raised as a question before touching code.

**Module:** `internal/agentlog/` + `internal/agentreport/` + `internal/agentlogdb/` (the `<workspace>/agentlog.db` file: its opener, migrations, queries and the one-time move from `watchtower.db`) + `internal/db/agent_report.go` (`AgentReportTargets`) + `internal/db/migration_00125.go` + `internal/db/migrations/00116_agent_analytics.sql` (the emptied `watchtower.db` tables, kept until a later release) + `cmd/agents.go` + `internal/daemon/daemon.go` (`phaseAgentAnalytics`) + `internal/daemon/agent_analytics.go`
**Last full audit:** 2026-10-16

## AGENTLOG-01 — No transcript text

**Status:** Enforced

**Observable:** No owner prompt, agent reply, tool input or output, file content or command argument beyond the documented target is stored. A tool target is a path relative to the workbench folder (`<outside>` otherwise) or a shell program name plus, for `git`, `gh`, `go`, `make`, `npm`, `swift`, its first argument. The shell program is that of the line's first real command (`cd`, env assignments and `timeout`/`env`/`time`/`nice` skipped); `bash`/`sh`/`zsh` with a script store `bash <script base name>` and nothing else of the line. A workbench MCP call stores only `#<board target id>`, an Agent/Task call only its `subagent_type`. Context inserts are stored as a fixed class name with a byte count, the kept-thinking mark as 0/1. A fixture full of sentinel strings, once scanned, leaves no sentinel in any column.

**Why locked:** The transcripts hold the owner's prompts, code and secrets; the analytics tables must be safe to back up, sync and show without carrying any of it.

**Test guards:**
- `internal/agentlog/claude_test.go::TestParseClaude_StoresNoText`
- `internal/agentlog/codex_test.go::TestAgentlog01_CodexNoTranscriptText`
- `internal/harness/agy/analytics_test.go::TestAgentlog01_AgyStoresNoText`
- `internal/agentlog/claude_tools_test.go::TestParseClaude_ToolPairingOutcomesAndTargets`
- `internal/agentlog/claude_tools_test.go::TestShellTarget_ContentSafe`
- `internal/agentlog/claude_tools_test.go::TestParseClaude_RejectDecisionMarksDenied`
- `internal/agentlog/claude_tools_test.go::TestShellTarget_FirstRealCommand`
- `internal/agentlog/claude_tools_test.go::TestToolUses_AgentCallTargetAndBackground`
- `internal/agentlog/claude_tools_test.go::TestToolResults_AgentIDAndAsync`
- `internal/agentlog/claude_tools_test.go::TestToolTarget_WorkbenchTargetID`

**History note (#709, parser v3):** the new stored shapes are counts and enum classes only: `result_bytes` (the result's length, or Bash's `persistedOutputSize`), `thinking_tokens`, compaction `pre_tokens`/`post_tokens` and `trigger` (`auto`/`manual`), the `error_class` enum (`exit_code`, `not_found`, `timeout`, `edit_no_match`, `edit_multi_match`, `stale_read`, `too_large`, `input_invalid`, `no_such_tool`, `unknown_agent`, `isolation_block`, `sleep_blocked`, `agent_limit`, `other` — derived from the result text in memory, the text dropped), the denial kind of a denied call (`automode-blocked`, `automode-unavailable`, `permission-rule`, `user-rejected`; any other value stored as `other`), an API error's HTTP status as digits, owner-interrupt turns (`trigger='interrupt'`, no text), `agent_log_context_parts` (fixed part names `instructions`, `skills`, `agents`, `mcp`, `deferred_tools`, `hooks`, `other`, `system`, `tools` with byte counts) and `agent_log_skill_listing` (skill names from the session's skill listing with byte counts). `TestParseClaude_StoresNoText`'s fixture now also carries SENTINEL strings in attachment `rendered` content, `api-request-shape` system/tools, compaction and compact-summary text, tool output, an API error and an interrupt turn; none reaches a column or the new tables.

**History note (#298):** `#<id>` board targets and `bash <script base name>` are stored shapes added in parser v2; the SENTINEL fixtures of the Agent and workbench cases assert no prompt, description or reason text reaches a column.

**Locked since:** 2026-10-15

## AGENTLOG-02 — Each API call counts once

**Status:** Enforced

**Observable:** Streaming duplicates, resumed and forked copies, and subagent replays never double tokens or cost, whatever the scan order. The key is `message.id:requestId`; the later record wins for the token columns, and a replayed record belongs to the session with the earliest `started_at` (tie: the smaller uuid). Concurrent scans count each call once.

**Why locked:** Summing every transcript line overcounts output 2-3x, and fork and subagent copies double it again; the numbers would be silently wrong.

**Test guards:**
- `internal/agentlog/claude_test.go::TestParseClaude_StreamingChunksFoldIntoOneCall`
- `internal/agentlogdb/agent_log_test.go::TestApplyAgentLogBatch_ReplayOwnedByEarliestSession`
- `internal/agentlogdb/agent_log_test.go::TestApplyAgentLogBatch_SubagentReplaySkipped`
- `internal/agentlog/scan_test.go::TestScan_ForkReplayCountsOnceInEitherOrder`
- `internal/agentlog/scan_test.go::TestScan_SubagentReplayOfParentSkipped`
- `internal/agentlog/scan_test.go::TestScan_ConcurrentWritersCountOnce`
- `internal/agentlog/scan_test.go::TestScan_ConcurrentScansBothSucceed`
- `internal/agentlog/claude_test.go::TestParseClaude_UUIDLessRecordsKeepDistinctKeys`
- `internal/agentlog/codex_test.go::TestAgentlog02_CodexForkedRolloutCountsOnce`
- `internal/agentlog/codex_test.go::TestAgentlog02_CodexRestampedForkCountsOnceAndKeepsTiming`
- `internal/agentlog/codex_test.go::TestAgentlog02_CodexResultOnlyInForkFillsPendingRow`
- `internal/agentlog/codex_test.go::TestParseCodex_TokenCountPerResponse`
- `internal/agentlog/codex_subagent_test.go::TestAgentlog_CodexKilledBetweenParentAndChild`

**Codex note (ask #507, decision D):** for a codex rollout the key is a content key a fork or resume replays unchanged: `api_call:codex:<lineage>/<the response's usage figures>/<the session's running totals>` (never the line's time; a repeated report of one response stores one row; the lineage, the id of the last `session_meta` before the rollout's first content line, is shared by a parent and its forks and keeps unrelated sessions with identical figures apart), `owner_turn:codex:<item id>` and `tool:codex:<call id>`. Only the session's own `session_meta` sets its start, so the parent stays the earlier session and keeps the replayed rows. A replayed row moves to the earlier session together with its time and source line, and a tool result fully pairs (with its duration) only a row a session of its own batch owns, so a copy re-stamped when written never times the owner's call; a result only the copy carries still fills a row left pending, without a duration (this holds for Claude rows too). A Codex sub-agent's rows use the same content keys under its root's session, so a child that replays its parent's history counts once.

**Robustness note:** a record without a uuid keys on `<src path>:<byte offset>` instead, so distinct records never collapse into one row; a read-type record without a `sessionId` stores nothing and is counted as `<no-session>`.

**Locked since:** 2026-10-15

## AGENTLOG-03 — Metrics outlive their source

**Status:** Enforced

**Observable:** A deleted transcript, a parser version bump, a scan that stops on its budget or a workbench delete never removes rows. A vanished file gets `missing_at` and its rows stay; a parser bump rereads only the files still present; a shrunk file is reparsed without duplicates. Disabling analytics deletes nothing.

**Why locked:** Claude Code deletes transcripts after about 30 days; the rows are then the only record of that history.

**Test guards:**
- `internal/agentlog/scan_test.go::TestScan_DeletedFileKeepsRowsAndParserBumpRereadsPresentOnly`
- `internal/agentlog/scan_test.go::TestScan_ShrunkFileReparsedWithoutDuplicates`
- `internal/agentlog/scan_test.go::TestScan_BudgetStopDoesNotMarkUnreadFilesMissing`
- `internal/agentlogdb/agent_log_test.go::TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted`
- `internal/agentlogdb/move_test.go::TestMoveFromMain_CopiesAllRows`
- `internal/agentlogdb/move_test.go::TestMoveFromMain_InterruptedMidCopyResumes`
- `internal/agentlogdb/move_test.go::TestMoveFromMain_InterruptedBeforeDeleteResumes`
- `internal/agentlogdb/move_test.go::TestMoveFromMain_TwoMoversOneCopy`
- `internal/agentlog/scan_test.go::TestScan_RefusesBeforeMove`
- `cmd/agents_test.go::TestAgentsDisable_KeepsRows`
- `internal/agentlog/scan_test.go::TestScan_SessionlessRecordDoesNotStopOtherFiles`
- `internal/agentlog/scan_test.go::TestScan_FailedBatchSkipsFileAndContinues`

**Robustness note:** one bad record or one file whose batch fails to store never stops the scan: the file is counted in `failed_files`, keeps the offset of its last committed slice and is retried from there next scan, and every other file is still read. Since #571 a read is stored in short slices (each with its own offset compare-and-set), so a budget stop or a failure keeps the earlier slices' rows and progress; nothing is removed or counted twice.

**Robustness note (#849):** the rows live in `agentlog.db` next to `watchtower.db`. On the first start of the version that introduced it (and on `agents enable`/`scan`) the rows already in `watchtower.db` are copied once into `agentlog.db` — sessions whose transcript is gone included — and only then deleted from `watchtower.db`; an interrupted move resumes without duplicates, and a scan refuses to run until the move has finished (scanning into an empty `agentlog.db` would reparse every transcript from offset 0). A workbench delete removes nothing in `agentlog.db`; a workbench created later on the same folder adopts the rows. Deleting `agentlog.db` by hand is not covered: it is recreated empty and the rows of transcripts already deleted are lost.

**Locked since:** 2026-10-15

## AGENTLOG-04 — Only the workbench's transcripts are read

**Status:** Enforced

**Observable:** Only directories under `~/.claude/projects` whose name equals the slug of the workbench folder (or of one of its worktree roots) or starts with that slug plus `-` are opened, and never through a symlink. A session belongs to the workbench containing its home cwd; for nested workbench folders the longest wins. Any other project's transcripts are never opened.

Besides `~/.claude/projects`, rollouts under `$CODEX_HOME/sessions` (and `$CODEX_HOME/archived_sessions`) are read (ask #507, decision D), only for a codex `terminal_sessions` row of the workbench (any conversation id the row has had, from `terminal_session_agent_sessions`): its stored `agent_transcript_path` (named `rollout-*-<session id>.jsonl`, under one of those roots), or `$CODEX_HOME/sessions/<y>/<m>/<d>/rollout-*-<session id>.jsonl`, or `$CODEX_HOME/archived_sessions/rollout-*-<session id>.jsonl`, and only when the rollout's own `session_meta` cwd is the workbench folder or one of its worktree roots, longest folder wins — never through a symlink (the file and every folder below the sessions root). A rollout with no row, or another workbench's row, is never opened. Storing them needed `agentlog.db` migration 00003 (`agent IN ('claude','codex')` on `agent_log_files` and `agent_log_sessions`, guarded at version 3 by `internal/agentlogdb/codex_test.go::TestMigration00003_UpgradeKeepsRowsAndCascade`); migration 00006 drops that CHECK (the tables name no harness), so which agents' transcripts are read is decided in Go only, by the rules above (`TestMigration00006_AgentOpenKeepsRowsAndCascade`). AGENTLOG-01/02/05/06 hold unchanged for codex; a codex model without a price shows tokens and "no price", as the ledger does.

A Codex sub-agent's rollout is also read when, and only when, a rollout Watchtower already reads names it in a spawn event (`collab_agent_spawn_end.new_thread_id`) and its own `session_meta` names that rollout's thread, or another sub-agent of the same session linked the same way, as its parent: it is looked for under the same `sessions`/`archived_sessions` roots, by that thread id only, never through a symlink, and only its first line is read before that check. It is stored under its root's session and counts in the root's workbench whatever its own cwd. No other Codex rollout is opened.

**Copilot (amended 2026-12-25, owner approved in ask #3052, board #3035):** a Copilot session's log, `<Copilot home>/session-state/<session id>/events.jsonl`, is read only for a `copilot` `terminal_sessions` row of the workbench, by a conversation id that row has or had: one session's own file at a time, never a walk of the home and never through a symlink below `session-state`. The analytics do not follow the stored path. A log with no row, or with another workbench's or another agent's row, is never opened.

**Antigravity (amended 2026-12-28, owner approved in ask #3277, board #3033):** an agy conversation's transcript, `<agy home>/brain/<conversation id>/.system_generated/logs/transcript_full.jsonl`, is read only for an `agy` `terminal_sessions` row of the workbench, by a conversation id that row has or had: one conversation's own file at a time, never a walk of the home and never through a symlink below `brain`. The analytics do not follow the stored path. A conversation with no row (an ACP chat or a background call of Watchtower), or with another workbench's or another agent's row, is never opened.

**Why locked:** The same directory holds every project the owner ever ran; reading an unrelated one would leak it into this workbench's analytics.

**Test guards:**
- `internal/agentlog/discover_test.go::TestCandidateDirs_PrefixOnlyAndNoSymlinks`
- `internal/agentlog/scan_test.go::TestScan_UnrelatedProjectNeverOpened`
- `internal/agentlog/scan_test.go::TestScan_NestedWorkbenchesLongestWins`
- `internal/agentlog/discover_test.go::TestListTranscripts_SymlinkedSubagentsDirSkipped`
- `internal/agentlog/codex_test.go::TestAgentlog04_CodexOnlyWorkbenchRolloutsRead`
- `internal/agentlog/codex_test.go::TestAgentlog04_CodexRowWithForeignCwdNotRead`
- `internal/agentlog/codex_test.go::TestAgentlog04_CodexSymlinkSkipped`
- `internal/agentlog/codex_test.go::TestAgentlog04_CodexLongestFolderWins`
- `internal/agentlog/codex_test.go::TestAgentlog04_CodexStoredPathInSymlinkedFolderSkipped`
- `internal/agentlog/codex_subagent_test.go::TestAgentlog04_CodexUnnamedRolloutNeverOpened`
- `internal/harness/copilot/analytics_test.go::TestCopilotImportSkipsForeignSessions`
- `internal/harness/copilot/analytics_paths_test.go::TestCopilotSessionLogStrictLocate`
- `internal/harness/copilot/analytics_paths_test.go::TestCopilotSessionLogRecordedHomeStrict` (the search for the home too)
- `internal/harness/agy/analytics_test.go::TestAgyAnalyticsLogFile`
- `internal/harness/agy/analytics_test.go::TestAgyAnalyticsSkipsACPConversations`

**Locked since:** 2026-10-15

## AGENTLOG-05 — Read-only on the agent's files

**Status:** Enforced by review

**Observable:** The core never writes, moves or deletes anything under `~/.claude` or `$CODEX_HOME` (a compressed rollout is decompressed in memory only, through `internal/rollout`). There is no write call on transcript paths under `internal/agentlog`; reviewers check that `os.OpenFile`, `os.Create` and `os.Remove` usage stays absent there.

**Copilot (amended 2026-12-25, owner approved in ask #3052, board #3035):** the same holds for the Copilot home: the analytics only read `events.jsonl`. Watchtower's own hook file there is written by the session launch and `integrate user-setup`, not by the analytics (PROJ-27).

**Antigravity (amended 2026-12-28, owner approved in ask #3277, board #3033):** the same holds for agy's home: the analytics only read `transcript_full.jsonl`, and write, move and delete nothing there.

**Why locked:** The transcripts are the agent's own state; modifying them could corrupt a resumable session.

**Test guards:**
- `internal/agentlog/codex_test.go::TestAgentlog05_CodexReadOnly` (codex: plain and compressed rollouts, every file's mode, mtime and hash under `CODEX_HOME` unchanged, nothing added; extended, not relaxed, to cover sub-agent rollouts too: a parent, a child and a grandchild)
- `internal/harness/copilot/analytics_test.go::TestAgentlog05_CopilotReadOnly` (every entry of the Copilot home unchanged after a first scan and after one of the grown log, nothing added)
- `internal/harness/agy/analytics_test.go::TestAgentlog05_AgyReadOnly` (the same for agy's home)

**Locked since:** 2026-10-15

## AGENTLOG-06 — Time adds up

**Status:** Enforced

**Observable:** A session's time categories (model, each tool class, background, owner, away) sum exactly to its wall time, first to last main-agent event; no stretch is counted twice (overlapping tool calls count once); active time is wall time minus away. "Waiting for you" never contains time before a `notification` turn: a wait closed by a notification is background work, a wait covered by a running background subagent is background even when the owner writes before the notification arrives, and a gap closed by a hook record is model; only the owner's own turn (or a v1 row's empty trigger) makes owner or away time.

**Why locked:** The pane's whole answer to "where did the time go" is these shares; a stretch counted twice or filed under the owner would blame the wrong party without any visible error.

**Test guards:**
- `internal/agentreport/timemodel_test.go::TestTimeModel_EveryCategorySumsToWall`
- `internal/agentreport/timemodel_test.go::TestTimeModel_WaitClosedByTrigger`
- `internal/agentreport/codex_test.go::TestAgentlog06_CodexTimeAddsUp`

**Locked since:** 2026-10-16

## AGENTLOG-07 — Hints cite evidence

**Status:** Enforced

**Observable:** Every hint of the report carries at least one evidence item (`session`, `target`, `command` or `skill`) that resolves to a stored session, board target, command verb or a skill name from the period's listing, and an estimate in time or money; a hint without an estimate is not shown.

**Why locked:** Advice without evidence cannot be checked or acted on and teaches the owner to ignore the list.

**Test guards:**
- `internal/agentreport/hints_test.go::TestHints_CiteEvidence`

**Locked since:** 2026-10-16

## AGENTLOG-08 — Daily history is kept for good

**Status:** Enforced

**Observable:** No code path drops a row of `agent_log_daily`, `agent_log_disk_snapshots` or `llm_daily`. The ledger prune never runs ahead of the ledger rollup. Turning analytics off or deleting a workbench leaves its daily rows and disk snapshots; another workbench's pass neither deletes nor rewrites them. The one move: when a workbench on the same folder adopts a deleted workbench's sessions (`AdoptAgentLogSessions`) and the deleted one has no session left, its daily rows move to the adopting workbench in the same transaction, summed into a row of the same day and agent, so the call totals over all workbenches stay the same and no call is counted twice. Disk snapshots never move. The daily rows hold counts, tokens and costs only (AGENTLOG-01 applies to them).

**Why locked:** The History tab and the long-range report read only these rows once the raw events are gone; a row lost is a day of spend lost for good.

**Test guards:**
- `internal/agentlog/daily_history_test.go::TestAgentlog08_DailyRowsSurvive`
- `internal/daemon/llm_ledger_test.go::TestAgentlog08_PruneWaitsForRollup`
- `internal/agentlog/daily_history_test.go::TestAgentlog01_DailyRowsHoldNoText` (AGENTLOG-01 over the daily tables)

**Locked since:** 2026-12-16

## AGENTLOG-09 — OpenCode conversations are pulled once, without content

**Status:** Enforced

**Observable:** OpenCode keeps no transcript file, so a scan runs `opencode session export` for the conversations of the workbench's own OpenCode rows, and only for one that is idle, ended or replaced since it was last read; nothing else of OpenCode is opened.
- **Once.** A conversation's rows and its `agent_log_cursors` row are written in one transaction, a long conversation in slices cut between messages that each do so, and the cursor moves by compare-and-set on its revision, which every write raises: of two scans the loser writes nothing more. Rows are keyed by conversation and message or call id, so an export read again (a crash, a message the owner undid) adds no row. The cursor never passes an unfinished message or a sub-agent whose rows are not stored. `idle_at` is the state time the choice was made on, so an idle that comes during the export is read next.
- **Content-free.** AGENTLOG-01 holds for these rows: no text, title, tool input or output, or error message is stored; a target is a path relative to the workbench folder, `<outside>`, or a shell verb.
- **Ownership.** The folder the export names must belong to the workbench by the longest-folder rule of AGENTLOG-04; otherwise nothing is stored. The exception is a conversation already stored: it stays with the workbench folder it was matched to, whatever folder a later export names. The cursor is per workbench folder, so the answer of one that does not own the conversation never settles it for the owner.
- **History stays.** A message or conversation that OpenCode no longer has keeps its stored rows (AGENTLOG-03).
- **Failures.** A failed export leaves the conversation to be read again, after the others, and never stops the scan. "No such session" and a foreign folder are answers: they are not asked again until the row's state is newer. An export that does not name its folder is a failure, not an answer. A sub-agent below the depth limit is counted, not read.
- **Cost.** The cost is the one OpenCode reports; no price table replaces it.

**Why locked:** The export holds the owner's prompts and code, runs a program for each read, and can fail half-way; a slip here leaks text, counts spend twice or loses it without a trace.

**Test guards:**
- `internal/harness/opencode/analytics_test.go::TestAGENTLOG09_OpenCodeStoresNoContent`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsImportIdempotent`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsCursorAfterIdle`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsLostRaceWritesNothing`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsRunningChildIsReadLater`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsOwnership`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsUndoneCursorKeepsRows`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsFailedExportStaysCandidate`
- `internal/harness/opencode/analytics_test.go::TestOpenCodeAnalyticsCostAndTokens`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsNestedSubagentsProgress`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsMissingInfoIsNoAnswer`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsForeignAnswerLeavesTheOwner`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsLostRaceToPartialImport`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsSlicesResume`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsTooDeepSubagentIsCounted`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsFailingSubagentStarvesNone`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsForeignParent`
- `internal/harness/opencode/analytics_progress_test.go::TestOpenCodeAnalyticsNewestRowDecides`
- `internal/agentlogdb/cursors_test.go::TestApplyPulledBatch_LoserWritesNothing`
- `internal/agentlogdb/cursors_test.go::TestApplyPulledBatch_RevisionIsWhatIsCompared`
- `internal/agentlogdb/cursors_test.go::TestReportedCostSurvivesReprice`

**Locked since:** 2026-12-25

## Changelog

- 2027-01-01 (contract text check, #4178; owner approval: pending ask (#4178)): **AGENTLOG-04** migration number and guard name corrected (00004 → 00006, renumbered under ask #2577); no guard relaxed.
- 2026-12-25 (Copilot, board #3035, **owner approved in ask #3052**): AGENTLOG-04 and AGENTLOG-05 name Copilot's session logs; `TestAgentlog05_CopilotReadOnly` added. No guard relaxed or renamed.
- 2026-10-15 (board #297): file created, AGENTLOG-01..05.
- 2026-10-15 (board #297, final review): guards added — `TestParseClaude_UUIDLessRecordsKeepDistinctKeys` (02), `TestScan_SessionlessRecordDoesNotStopOtherFiles` and `TestScan_FailedBatchSkipsFileAndContinues` (03), `TestListTranscripts_SymlinkedSubagentsDirSkipped` (04); robustness notes on 02/03. Nothing relaxed.
- 2026-10-16 (board #298): AGENTLOG-06 (time adds up) and AGENTLOG-07 (hints cite evidence) added; AGENTLOG-01 gains the parser v2 shapes (`#<id>` board targets, `bash <script>`, first-real-command shell verb) and the guards `TestShellTarget_FirstRealCommand`, `TestToolUses_AgentCallTargetAndBackground`, `TestToolResults_AgentIDAndAsync`, `TestToolTarget_WorkbenchTargetID`; AGENTLOG-06 also guarded by `TestTimeModel_WaitClosedByTrigger` (a notification closes background work, a hook record is model). Nothing relaxed.
- 2026-10-17 (board #571): AGENTLOG-03 robustness note — a read is stored in slices; a stop or failure keeps the earlier slices' progress. New tests `TestScan_LongTranscriptCommittedInSlicesAndResumes`, `TestScan_SlashSkillInLaterSliceOfIncrementalRead`, `TestRepriceAgentLogEvents_SlicesAndPartialFailure`. Nothing relaxed.
- 2026-10-18 (board #667, ask #361): migration 00125 moved from `00125_agent_analytics_history.sql` to the Go migration `internal/db/migration_00125.go` under the same version — it adds `spawned_agent_id`/`background` only when absent (a present column must match the definition, else the open fails with a clear error); same DDL, schema unchanged. 00124 is `CREATE TABLE IF NOT EXISTS` so the drift repair replays it. No guard changed.
- 2026-10-18 (board #849, ask #350): the analytics tables move from `watchtower.db` to `agentlog.db` (`internal/agentlogdb`); module line updated, the DB-layer guards (`TestApplyAgentLogBatch_*`, `TestAgentLog_SurvivesWorkbenchDeleteAndIsAdopted`) move under their names to `internal/agentlogdb/agent_log_test.go`. AGENTLOG-03 gains the robustness note on the one-time move and the guards `TestMoveFromMain_CopiesAllRows`, `TestMoveFromMain_InterruptedMidCopyResumes`, `TestMoveFromMain_InterruptedBeforeDeleteResumes`, `TestMoveFromMain_TwoMoversOneCopy`, `TestScan_RefusesBeforeMove`. The emptied `agent_log_*` tables stay in `watchtower.db` and leave `schema.sql`; dropping them is a follow-up for a later release. Nothing relaxed.
- 2026-10-19 (board #709): parser v3 — AGENTLOG-01 lists the new stored shapes (byte and token counts, error/denial class enums, API status, interrupt trigger, context part names, listed skill names) and the extended `TestParseClaude_StoresNoText` sentinel fixture. `TestParseClaude_ToolPairingOutcomesAndTargets` now also asserts the denial class (`denied/user-rejected` where it asserted `denied/`) — stricter, not relaxed. Task 1's migration 00002 (agentlog.db v2 facts) edited `TestMoveFromMain_CopiesAllRows` to compare the explicit 00001 columns instead of `SELECT *` (watchtower.db's tables predate the new columns), and `TestScan_AfterMoveFullyReadFilesStayUnchanged` now copies watchtower.db's own column list for the same reason; both still assert every row is copied. Nothing relaxed.
- 2026-10-19 (board #709, Task 5): an owner interrupt (`owner_turn` with trigger `interrupt`) now ends the model's turn, so the gap until the owner's next prompt is a wait (owner, then away) instead of model time; new test `TestTimeModel_InterruptEndsTurn`. AGENTLOG-06 guards unchanged and green. The context hints C1–C3 cite `session` and `command` evidence only (AGENTLOG-07 kinds), checked by `TestHintsC_CiteEvidence`; `TestHints_CiteEvidence` unchanged. Nothing relaxed.
- 2026-10-19 (board #709, Task 6): AGENTLOG-07 gains evidence kind `skill` (Ref = a skill name from the period's listing, cited by S1); the guard `TestHints_CiteEvidence` gains a `skill` case resolving the Ref against the input's skills block, and the sibling `TestHintsS_CiteEvidence` checks S1. Nothing relaxed.
- 2026-10-19 (board #709, Task 7): the trouble hints T1–T3 cite `session` and `command` evidence only (AGENTLOG-07 kinds), checked by `TestHintsT_CiteEvidence`; `TestHints_CiteEvidence` and `allRulesInput` unchanged. Nothing relaxed.
- 2026-10-28 (board #1120, Plan 2 Task 2): `context`, `skills` and `trouble` gain a `lead` sentence; it holds counts, baseline part names, error classes and tool names only, never event text or targets, guarded by `TestAGENTLOG01_LeadHoldsNoEventText`. Nothing relaxed.
- 2026-11-06 (board #980; plan approved in ask #519): AGENTLOG-04's codex discovery moves unchanged from `agentlog.CodexTranscripts` onto the session adapter (`sessionagent` codex `Transcript.ImportFile`/`Open`); the importer reads rollouts only through it. New guards `TestAgentlog_CodexImportGoesThroughAdapterTranscript` and `TestAgentlog_NoInterimRolloutDiscovery`; the contract suite's `session-analytics` cells (S9) pass for both agents. Every `TestAgentlog0*_Codex…` guard runs unchanged. Nothing relaxed.
- 2026-11-06 (ask #507 decision D, ask #514): codex rollouts are imported. AGENTLOG-04 amended to also read `$CODEX_HOME/sessions` for the workbench's codex rows only (stored path or the dated glob, own `session_meta` cwd in the workbench, longest folder wins, no symlinks), with the guards `TestAgentlog04_CodexOnlyWorkbenchRolloutsRead`, `TestAgentlog04_CodexRowWithForeignCwdNotRead`, `TestAgentlog04_CodexSymlinkSkipped`, `TestAgentlog04_CodexLongestFolderWins`, `TestAgentlog04_CodexStoredPathInSymlinkedFolderSkipped`; AGENTLOG-05's Observable covers `$CODEX_HOME` and gains its first guard `TestAgentlog05_CodexReadOnly`; AGENTLOG-01/02/06 gain `TestAgentlog01_CodexNoTranscriptText`, `TestAgentlog02_CodexForkedRolloutCountsOnce` + `TestAgentlog02_CodexRestampedForkCountsOnceAndKeepsTiming` + `TestAgentlog02_CodexResultOnlyInForkFillsPendingRow` + `TestParseCodex_TokenCountPerResponse` and `TestAgentlog06_CodexTimeAddsUp`. `agentlog.db` migration 00003 widens the `agent` CHECK to `('claude','codex')`; `TestOpen_SchemaAndPerms` now counts three migrations. Nothing relaxed.
- 2026-11-07 (codex-parity final review, item 10): the codex api_call key gains the rollout's lineage (`api_call:codex:<lineage>/…`), so unrelated sessions with identical usage figures no longer share a row while a fork's replay still does; new guards `TestAgentlog02_CodexIdenticalFiguresAcrossSessions` and `TestAgentlog02_CodexForkReplayAfterResumedRead`. Every existing guard runs unchanged. Nothing relaxed.
- 2026-11-10 (board #1517, ask #1132): Codex sub-agents are read through the parent's spawn link — AGENTLOG-04 sentence and guard added, AGENTLOG-02 note and guard, AGENTLOG-05 guard extended to sub-agent rollouts. Main's row-driven AGENTLOG-04 text and every existing guard unchanged. Nothing relaxed.
- 2026-12-14 (harness modules phase 0 Task 8, board #2975; **owner approved in ask #2577**): `agentlog.db` migration 00006 (renumbered from 00004 at the main sync: main shipped 00004_context_inserts and 00005) drops the `agent IN ('claude','codex')` CHECK (spec 2026-12-13-harness-modules-design, Database §4). `TestMigration00003_UpgradeKeepsRowsAndCascade` is pinned at version 3 (opens the file with 00001–00003 only) and still asserts that 00003 refuses any other agent; `TestOpen_SchemaAndPerms` counts six migrations. AGENTLOG-04's reading rules are unchanged: they never relied on the CHECK. New guards `TestMigration00006_AgentOpenKeepsRowsAndCascade`, `TestMigration00006_FailsWhole`, `TestMigration00006_Down`.
- 2026-12-16 (board #3124, Task 4): agentlog.db migration 00005 (renumbered from 00004 at the main sync: #3171 shipped 00004_context_inserts) adds `agent_log_daily` and `agent_log_disk_snapshots`, written only by the daemon's `phaseAgentAnalytics` (`agentreport.RollupDaily`); `TestOpen_SchemaAndPerms` now counts five migrations. AGENTLOG-08 (daily history kept for good) added with guards `TestAgentlog08_DailyRowsSurvive` and `TestAgentlog08_PruneWaitsForRollup`; AGENTLOG-01 gains `TestAgentlog01_DailyRowsHoldNoText`, which reuses the `TestParseClaude_StoresNoText` sentinel transcript: the fixture moved verbatim into the helper `storesNoTextFixture`, the guard's assertions are untouched. Nothing relaxed.
- 2026-12-17 (board #3124, Task 4 review round 1): AGENTLOG-08 wording changed from "no code path deletes" to "no code path drops a row": adopting a deleted workbench's sessions moves its daily rows to the adopting workbench (summed, same transaction), because keeping them under the old id counted the adopted calls twice in All. Totals are kept; snapshots never move. `TestAgentlog08_DailyRowsSurvive` now checks the rows are kept as written past another workbench's pass and moved, counted once, on adoption. Owner approved (ask #2709).
- 2026-12-16 (board #3124, token report Task 2): hints C4 (code read through Bash) and C5 (cache re-writes after pauses and compactions) cite `session` evidence only and are added to `TestHintsC_CiteEvidence`'s rule list (extended: `contextRulesInput` gains a priced session whose spend walk fires both). The hint ranking turns money first (spec D17), so `TestHints_CiteEvidence`'s rank check now reads `estimate_usd`, then `estimate_ms` — the same pairwise check with the two keys in the new order, no weaker. Nothing relaxed.
- 2026-12-17 (board #3171, research #3169): parser v5 — AGENTLOG-01's stored shapes gain `agent_log_events.thinking_kept` (0/1 from the `api-request` context-management edit) and `inserts` (JSON of insert class names → byte counts; the class names are a fixed enum, never text), an image result's `result_bytes` estimate from its pixel size, and `agent_log_files.carry` (session uuid → keep flag and class → bytes waiting for the next call, committed with `read_offset`); `TestParseClaude_StoresNoText` gains sentinels in attachments, queued commands, meta texts and the `api-request` edit, and asserts the second call's `inserts` are non-empty — stricter. The growth remainder is renamed `unmeasured`; `reminders` now means measured other inserts. `TestMigration00003_UpgradeKeepsRowsAndCascade` now writes its v2 fixture with raw SQL (the batch writer knows v4 columns), every assertion unchanged; `TestOpen_SchemaAndPerms` counts four migrations; `TestScan_CodexReReadOnceUnderNewParserVersion` stamps Claude files with `ParserVersion` instead of a literal 4. Nothing relaxed.
- 2026-12-17 (board #3124, final review): the daily rollup rewrites a stored day and agent of the same workbench whose calls all moved to another day (a replay re-stamping them) as a zero row with a zero signature; the row is kept, never dropped, so AGENTLOG-08 holds as worded. Only days from the workbench's oldest day with a call on are reconciled (an older row may be the only record left), and the zero rows are written only after every other day of the pass was written, so the calls are never missing from History while their new day is unstored. Another workbench's rows are not touched. The signature gains `sig_parser` and `sig_results` (migration 00005, unshipped, edited in place). Guards `TestAgentlog08_*` unchanged; new tests `TestRollupDaily_MovedCallsZeroTheirOldDay`, `TestRollupDaily_MovedDayZeroedOnlyAfterItsNewDay`, `TestRollupDaily_KeepsDaysBeforeTheOldestCall`. Nothing relaxed.
- 2026-12-21 (board #3436, native session delivery Task 8): Claude parser v6 (`CodexParserVersion` stays 5) — a `user` record with a peer origin (a line another session or the session's own subagent sent) is stored as an `owner_turn` with trigger `notification` plus one notifications insert, not as the owner's turn, so the idle gap it closes is no longer model time (AGENTLOG-06); a queued peer attachment stays an insert only. Files read by an older build are reparsed once and the same key now says `notification` (`TestScan_ReparseTurnsAPeerRecordFromOwnerToNotification`, `TestTimeModel_PeerWakeOfAnIdleSessionIsNotModelTime`). `TestAgentlogPeerPromptIsNotTheOwners` (this task's own test) now expects the two peer user records as notification turns. Every inventory guard runs unchanged. Nothing relaxed.
- 2026-12-25 (board #3399, OpenCode harness Task A1): AGENTLOG-09 added (OpenCode conversations pulled through `session export`). agentlog.db migration 00008 adds `agent_log_cursors` (written as 00007, renumbered when the branch met Copilot's 00007 `reported_nano_aiu`); `TestOpen_SchemaAndPerms` counts eight migrations, and the three `TestMigration00006_*` tests open their file at version 6, where 00006 is the newest, with every assertion unchanged. AGENTLOG-01..08 and their guards are not edited. Review round 1 (same branch, before the first merge): the cursor is per workbench folder and compared by `revision`, long conversations are stored in slices, and AGENTLOG-09 names the ownership exception. Round 2: guards for the order of sub-agents, one named by a conversation that did not start it, and a conversation in two rows. Nothing relaxed.
- 2026-12-28 (Antigravity, board #3033, Task A1): guards for agy session transcripts added to AGENTLOG-04 (`TestAgyAnalyticsLogFile`, `TestAgyAnalyticsSkipsACPConversations`) and AGENTLOG-05 (`TestAgentlog05_AgyReadOnly`). The text of both is amended with one Antigravity paragraph each (owner approved in ask #3277), and AGENTLOG-01's list gets `TestAgentlog01_AgyStoresNoText`. No older sentence and no older guard is edited.
