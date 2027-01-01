# Agent analytics: Claude Code transcripts

How Claude Code's transcripts are found and turned into rows. Start with [agent-analytics.md](agent-analytics.md) for the tables, slices and keys. Code: `internal/agentlog` (`discover.go`, `claude.go`, `claude_tools.go`, `claude_carry.go`, `lanes.go`).

## Finding the files

- Claude Code writes `~/.claude/projects/<slug>/<session id>.jsonl`; a subagent writes `agent-*.jsonl` in the session's own `subagents` folder. The slug is the cwd with every non-alphanumeric character replaced by `-`. That loses information, so it is only a prefilter.
- For a workbench folder the candidates are the folders named by its slug or starting with the slug and `-` (subfolders, worktrees under `.claude/worktrees/`). The same rule holds for each other worktree root: git's live list (5 s limit) plus every root a session of the workbench recorded (`db.WorkbenchSessionWorktrees`), so the history of a removed worktree is still read.
- Symlinks are skipped, a linked `subagents` folder too.
- **Whose session.** The home is the cwd of the session's first record that has one. It belongs to the workbench whose folder or worktree root contains it, compared after `EvalSymlinks`; the longest folder wins. A later `cd` does not move it.

## What is read

- Per call: ids, `usage` with its cache split, speed and service tier, model, cwd, the attributed skill, thinking tokens. `<synthetic>` records carry no usage.
- Tool calls and results in pairs, interrupted results, line counts of a patch, compaction markers and sizes, API errors, `pr-link`, the `cost-state` total.
- For the baseline: the sizes in `api-request-shape`, the rendered length of attachments. For a subagent: `agentType`, `spawnDepth` and `finished` of its `agent-<id>.meta.json`, nothing else of it.
- Overlong lines are skipped and counted. Unknown record types are counted. A record of a read type without a session id counts as `<no-session>` and stores nothing.

Text is classified in memory and dropped (AGENTLOG-01; `TestParseClaude_StoresNoText`).

## Rows

- **Shell verb** (`ShellTarget`): the first real command of the line. It splits on `&&`, `||`, `;` and newline, cuts at the first `|`, and skips `cd`, `export`, `source` and the like, env assignments and `env`, `time`, `nice`, `timeout <n>`. It keeps the program, plus the first argument for `git`, `gh`, `go`, `make`, `npm`, `swift`. A script run by a shell is `bash <base name>`. A name that fails the safe-name check stores nothing.
- **Owner turn trigger** (`TurnTrigger`): `interrupt` for "[Request interrupted by user"; `notification` for `<task-notification>` and `<agent-message`; `hook` for `<system-reminder>` and "Stop hook feedback:"; else `owner`. A `user` record with a peer origin (another session, or the session's own subagent) is `notification`, whatever its text, so the idle time before it is not model time (`TestTimeModel_PeerWakeOfAnIdleSessionIsNotModelTime`).
- **Agent and Task calls.** `target` is the subagent type, `background` comes from `run_in_background`, `spawned_agent_id` from the result. A synchronous result is the last word: it sets `background` to 0.
- **Workbench tools.** Calls of `update_target`, `add_comment`, `ask_owner`, `get_target`, `list_comments` and `finish_session` store `target` = `#<id>`; `create_targets` stores the first parent id. The server name is read with a hyphen or an underscore. This is the link from a conversation to a board target that the task view uses.
- **Slash skills** are matched with the session's skill listings. An incremental read looks for listings before its offset only when a slash command of an unknown name needs them, at most once a read.
- **Result size.** `result_bytes` is the size of the result's text. An image counts Anthropic's token estimate from its pixel size (long side scaled to 1568, `w·h/750`, at most 1600 tokens) × 2.6 bytes, read from the image header only; an unreadable header counts nothing. A result with only a `tool_reference` stores `NULL`.
- **Error class** (`errorClass`). A Bash failure is `exit_code` whatever its output says. Else the specific ones first: `isolation_block`, `input_invalid`, `no_such_tool`, `unknown_agent`, `too_large`, `edit_no_match`, `edit_multi_match`, `stale_read`, `sleep_blocked`, `agent_limit`; then `not_found`, `timeout`, `other`.
- **Denied calls** store the kind: `automode-blocked`, `automode-unavailable`, `permission-rule`, `user-rejected`, else `other`.

## Baseline parts

Until a lane's first API call, its records add up to what that call carried: `system`, `tools`, `instructions`, `skills`, `agents`, `mcp`, `deferred_tools`, `hooks`, `other`, in bytes.

- A read from 0 tracks every lane. A read from a later offset asks the store once per lane (`ParseOptions.LaneBaseline`): a lane with a stored call adds nothing, one without goes on from its stored bytes.
- A lane before its first call stores the bytes so far, and the row grows by `MAX`. So a live transcript scanned in its first turn keeps its baseline.
- Each listed skill gets the listing's bytes divided by the number of names.
- A subagent's `depth` 0 means unknown; `finished` is `NULL` when the meta file does not say.

## What entered the context between two calls

These two columns let the report name what a growth of the context was.

- **`thinking_kept`**: the request before the call asked to keep every thinking block (`clear_thinking_*` with `keep: "all"`), so the previous thinking is still in context. No request record: 0.
- **`inserts`**: JSON of class to bytes, for all that came into the lane since the last call other than tool results; `''` is none or not measured. Classes: `instructions`, `skills`, `agents`, `mcp`, `deferred_tools`, `hooks`, `notifications`, `owner` (a queued prompt of the owner), `other`.
  - A lane's first call stores none: all before it is baseline. The owner's own turns are not inserts.
  - A notification or hook turn is both an `owner_turn` and an insert. `textClass` knows more notification prefixes than `TurnTrigger`, so some texts are an owner turn of trigger `owner` and a notification insert.
- **`carry`** (`agent_log_files`): what a read leaves for the next one when a call's request or inserts came before the end of the read and its answer after it. It is written with the offset in one compare-and-set and seeds the next read (`ParseOptions.Carry`). It also holds the lane's last call key, so a streaming copy of that call does not take the inserts that wait for the next one. A read from 0 ignores it; one that does not parse counts as `carry` in the unknown records.

Only the scanner writes these columns. Races and repeats:

- `thinking_kept` = `MAX(old, new)`.
- `inserts`: a row that passes to an earlier session takes that session's value, an empty one too. The same session replaces it only with a non-empty value. Any other session never touches it, so a fork cannot fill or overwrite the original's gap.
- Of two scanners on one file, the loser of the offset compare-and-set writes nothing, its carry included. A crash keeps the slices and their carry.
- A streaming copy that lands in the next read counts as a new call there and takes what was pending since the first copy, normally nothing.

Tests: `TestParseClaude_InsertsBetweenCalls`, `TestParseClaude_InsertsInIncrementalRead`, `TestParseClaude_Carry`, `TestScan_CarryAcrossReadsAndSlices`, `TestApplyAgentLogBatch_ForkReplayKeepsInserts`, `TestApplyAgentLogBatch_InsertsFollowTheOwner`, `TestApplyAgentLogBatch_CarryCommitsWithOffset`, `TestResultSize_Images`.

More tests: `TestParseClaude_ThinkingKeptFromRequest`, `TestParseClaude_IncrementalBaselineLaneStoresNoInserts`, `TestParseClaude_OwnerTriggerNotificationIsInsert`, `TestApplyAgentLogBatch_InsertsAndThinkingKept`, `TestEncodeDecodeInserts`, `TestMigration00004_OldRowsReadAsUnmeasured`.

## Changing the parser

- Bump `ParserVersion` (now 6; Codex has its own `CodexParserVersion`, and each other importer its own). `parserVersionFor` picks it. The next scan reads every present file of that agent once from 0.
- The upsert refreshes old rows: a non-empty `target` or `trigger` replaces the stored one, `background` takes the larger value.
- The report has two floors. Below version 2 a session is **old-format** (no time model). From version 3 (`agentReportFactsParserVersion`) a session has the facts behind Context, Skills and Trouble, once every one of its files is at 3 or above. Rows of a transcript deleted before the re-read keep what they have and show as not measured.
- A new importer starts at 3 or above for the same reason.

The old tables in `watchtower.db` were last changed by migration 00125, a Go migration because some files already had its columns; see "Database & Migrations" in `CLAUDE.md`.

## Limits

- A `Read` with offset or limit is stored as a read of the file, so paging through a big file looks like repeated reads (hint C3).
- About a fifth of the growth once filed under reminders has no cheap explanation and shows as `unmeasured`.
