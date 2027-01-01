# Bulk-read limits and the audit log

Every read of company data through Watchtower's own tools is capped per response and per session, refused past the cap, and leaves one line without content in the macOS unified log.

Contracts: READ-01 and READ-02 in `docs/inventory/agent-actions.md`, AUTO-08 in `docs/inventory/automations.md`. Spec: `docs/superpowers/specs/2026-10-25-bulk-read-limits-design.md`.

## Which tools count

- `tools.Tool.CompanyData` marks the read tools that return synced source content or what was made from it: messages, email, calendar, Jira, Linear, knowledge, transcripts, digests, tracks, people cards, memory, ideas, briefings and so on.
- Every other read tool is in `unmarkedReadTools` (`internal/tools/company_data.go`) with a reason: the owner's own board, asks, reviews, recipes, listings of names only.
- `tools.UndecidedReadTools` is the guard. It runs over the package's list (`TestRead01_EveryReadToolDecided`) and over the registries cmd mounts (`TestRead01_BuildRegistryReadToolsDecided`), so a new read tool must be decided.
- The same guard asks each `CompanyData` tool what it does while the owner keeps Slack, Email or Meetings on this Mac (`Tool.RawText`, `internal/tools/rawtext.go`): `RawRefuse`, `RawFilter`, or `RawProcessed` with a reason in `processedReadTools`. The setting is read for every call (`keptRawSources`, `cmd/raw_sources.go`). `watchtower mcp` always applies it; `watchtower tools call` only under an AI agent's marker, so the owner's own terminal gets the text. The rules are in [local-only-raw-data.md](local-only-raw-data.md).

## The gate

`Registry.CallRead` sends a `CompanyData` tool through `callCompanyRead` (`internal/tools/readbudget.go`). An unmarked tool skips it and writes no line. In order:

1. `admitRead` reserves a call slot, or refuses a spent session with a `*ValidationError` around `ErrReadLimit`. `Execute` does not run; the line says `limit_reached`.
2. The schema check. A refusal still counts: failed calls spend the budget, so a loop of bad calls ends too.
3. `Execute`. An error is recorded as `error` and returned unchanged; a panic is recorded and raised again. A tool that checks its own size and returns `ErrResultTooLarge` is recorded as `too_large`.
4. Measure the marshalled result: rows are the length of a top-level array, or the sum of an object's top-level arrays, else 1 (`null` is 0).
5. Refuse with `ErrResultTooLarge` when the bytes pass `ResponseBytes`, or when the tool takes `limit` and its longest single array passes `ResponseRows` (the backstop behind the tools' own `listLimit` clamp).
6. Debit the rows, also of a refused result, and write the line.

The call cap is exact, because the slot is reserved first. The row cap is soft: parallel calls admitted under it may together pass it.

## Limits

`tools.DefaultReadLimits`: 300 calls and 5,000 rows a session, 200 rows (`MaxListLimit`) and 256 KiB (`tools.MaxReadResultBytes`, which `automations.MaxSDKResultBytes` refers to) a response. They hold on every install and surface, the main chat included.

No config key sets them, so an agent cannot raise its own budget. `Registry.SetReadLimits` is the seam for a managed policy; nothing outside tests calls it yet.

## Sessions

| Binding | Key |
| --- | --- |
| `AutomationRunID` set (a script's `tool()` or `mcp()`, the MCP server of an `agent()` child) | `run:<N>` |
| `ConversationID` set (`mcp --chat`, the in-process Ollama loop) | `conversation:<id>` |
| neither, inside a Desktop terminal session | `terminal:<WATCHTOWER_TERMINAL_SESSION_ID>` |
| neither | `pid:<pid>` |

- `internalmcp.WithReadSession` sets the process key in every `mcp` mode and in `tools call` (`mcpProcessSessionKey`).
- Counters live in memory, and nothing is written to the database, so a `query_only` handle serves the gate (DEV-01, AGENT-02).
- **The budget is per process, by the owner's decision.** An embedded chat starts one `ai query` a turn, so its budget is per turn. `watchtower tools call` is one process a call. A restarted MCP server starts fresh, and an `agent()` child has its own counter under its run's key. The audit log is the control that covers these.
- Each `draft_automation` builds a new registry for its dry run. `Registry.ShareReadBudget` and `DryRunOptions.ConversationID` make it spend the caller's budget, so drafts in one conversation share one.

## The audit log

`internal/auditlog` writes to subsystem `com.watchtower.audit`, category `read`, at the default level, as `%{public}s` (the line holds no content). Off darwin it does nothing. READ-02 has the keys and results of the line.

- `auditlog.SetProcess` records the process role (`daemon`, `mcp`, `cli:<path>` with `/` between words).
- `filters` has names of arguments only, never values. A name the schema does not declare shows as `_other`, since a key may itself be content.
- Strings are clipped and keep only `[A-Za-z0-9_.:/-]`, with at most 8 filter names, so a line stays inside the limit of a public argument.
- Read it with `log show --predicate 'subsystem == "com.watchtower.audit"'`. The system decides how long it stays.
- A package whose tests reach `CallRead` replaces the sink in its `TestMain` (`auditlog.SetSinkForTest`).

## Other reads with a line

- **An automation's `mcp()`**: `Registry.ReadExternal` admits the call in the run's budget (a refusal sends nothing) and records `mcp:<server>/<tool>` with bytes and no rows. A result past the byte cap is refused. In a script, `ErrResultTooLarge` arrives as `ResultTooLarge` and `ErrReadLimit` as `ValidationError` (AUTO-08).
- **CLI commands that print content** (`cliContentCommands`, `cmd/audit_cli.go`): one line and no cap, only when the command's Run started and the environment has `WATCHTOWER_TERMINAL_SESSION_ID` or `WATCHTOWER_AUTOMATION_RUN_ID` (the first wins). `cmd/audit_cli_test.go` makes every command decide; `tools call` is excluded because the gate already logs it.

## What is not capped

- The CLI under an agent is logged, not capped; `watchtower db shell` prints whatever SQL reads. The vault and the recordings are files that an agent's shell can open.
- Quick Connections in the chat and claude.ai connectors never pass through Go.
- Everything a model reads goes to its provider. The caps bound how much, not where.
- The ways out after a read (Slack send, publishing, files, the phone) are bounded only by what the session could read.
- A new session has a new budget.
