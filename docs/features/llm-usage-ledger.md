# LLM usage ledger

Every model call made by a Watchtower Go process is one row in `llm_calls` (`watchtower.db`). A row says who asked (`purpose`), for whom (`surface`), which process, provider and model, the full token split, and the cost. Usage → **Watchtower**, Home's "AI spend" and `watchtower usage llm` read it. Contract: LLMUSAGE-01 in [docs/inventory/plan-usage.md](../inventory/plan-usage.md). Design: [LLM usage ledger](../superpowers/specs/2026-10-27-llm-usage-ledger-design.md).

Do not read spend from `pipeline_runs`: its token columns hold only uncached input of the call sites that opted in, and its cost is always 0. The run history and Progress screens therefore show no tokens, only a pointer to the Watchtower tab.

## Recording

`internal/llmusage` is a leaf package: it imports none of the packages that call it. `Record(ctx, Call)` fills the call id (16 random hex characters, unique), time, surface, purpose, process and automation ids, then hands the row to the writer of this process. Recording is best effort: it returns nothing and never changes the result of a call.

### Tags

- **Purpose:** `WithPurpose` (`digest.WithSource` is a wrapper over it). A call without one is stored with `purpose = ''` and shown as Untagged with its `process`. Probes (`ai test`, `ValidateModel`) use `probe`.
- **Surface:** the process role decides (`surfaceFor` in `cmd/process_role.go`): `chat` for `ai session`, `ai query` and `mcp --chat`; `workbench` for `mcp --workbench`, `workbench …`, `terminal …`, `browser` and the hooks; `watchtower` for everything else, which includes the daemon and the MCP server of an automation's `agent()`. `WithSurface` overrides it.
- **Automation:** `WithAutomation` is set once in `Env.MeteredModelCall`, which covers `llm()`, `agent()` and the built-in primitives. So every call of a run carries `automation_id` and `automation_run_id`.

### Tokens and cost

- `llmusage.Tokens` is the one usage shape on every transport: `Input` (fresh input only), `CacheRead`, `CacheWrite5m`, `CacheWrite1h`, `Output`, `ReportedCostUSD`, `Estimated`. `AllInput()` adds the cache. `llmusage.Call`, `ai.Usage`, `ai.TurnUsage` and `digest.Usage` embed it. A transport without a cache split fills `Input` whole.
- **The accessors differ, take care.** `InputTokens()` is fresh input on `ai.Usage` and `digest.Usage`, but every input token on `TurnUsage`, where it is a message's `tokens_in` (CHAT-01). `TotalAPITokens()` is every input token, without the output. The automation meter reads `Tokens.Input` (AUTO-08).
- `reported_cost_usd` is the provider's own number, for example the Claude CLI's `total_cost_usd` (an API price also on a subscription). `est_cost_usd` comes from the price table (`agentlog.Cost`) and is NULL for a model without a price. A reported cost of 0 counts as missing.
- A provider that reports no usage gets length / 4 tokens and `usage_estimated = 1`.

### Provider labels

One label per backend: `claude`, `codex`, `opencode`, `agy`, `copilot`, `ollama` (plain Ollama and runtime B, our own agent loop).

- For `opencode`, `agy` and `copilot`, a turn whose prompt was sent is a row, also when it broke half-way. OpenCode's private config turns its title agent off, because that second model call would show in no row.
- Old runtime B rows say `http`. They are not rewritten: `providers.LedgerLabel` reads them as `ollama`. A new reader of the provider must go through it until no stored row says `http`.

### Chats

- The warm Claude child reports `total_cost_usd` and `modelUsage` cumulatively for its whole life, while `usage` is per turn. `ClaudeTranslator` therefore records the cost as the difference from the previous result.
- The protocol-v2 `usage` event carries the split next to `tokens_in` (all input): `fresh_in`, `cache_read`, `cache_write`, `cost_usd` and `estimated`. All are additive: the Desktop's `ChatUsage` reads a missing one as zero, no cost, not estimated.
- Chat turns have no purpose, because the surface already says what they are. The exceptions are the embedded chats that pass `ai query --purpose`. `queryPurposes` in `cmd/ai.go` lists the accepted values; any other is a usage error (exit 2).
- `tuning.chat` names the rows of a chat that no longer exists. `LLMPurposeNames` still shows them as "Tuning chat", and `ai query` refuses the value.

### Who records

Only leaf implementations record. Wrappers (`PooledGenerator`, `timeoutGenerator`, `policyChecked*`) never do, so no call counts twice. The leaves are:

- the generators and clients of each provider in `internal/digest`, `internal/ai` and `internal/harness/*`;
- `internal/agentloop`, per model call, and `chat.ClaudeTranslator`, per result line;
- the probes, and the Slack Live probe's child (`internal/slacklive`, purpose `slack.live_probe`). That one records nothing when the connector never connected and no turn was asked.

## Who writes the table

- **The daemon** is the only regular writer. It inserts single rows with autocommit, never inside a caller's transaction.
- **Every other process** appends one JSON line to `<workspace>/llm_calls.spool.jsonl` (mode 0600; numbers, purpose, process and model, never prompt or answer text, FILES-01). A process that cannot resolve a workspace writes the **setup spool** in the data root.
- **Import.** `phaseLLMLedger`, at the start of each daemon cycle, imports the workspace spool and then the setup spool. It renames the file to `.importing` under `llmusage.LockSpool` (the writer takes the same lock, so no line is lost), runs `INSERT OR IGNORE` on `call_id` (a crash before the delete imports nothing twice), then deletes the file. The first daemon to rename the setup spool owns its lines. A line that breaks a CHECK is skipped.
- **Spool write fails** (disk full, permissions). The process inserts straight into the existing workspace database, without migrations and with a 2 s wait. This is the only exception to "the daemon writes the table". If that fails too, one line `llmusage: call not recorded (…)` goes to `watchtower.log` and stderr.
- `Execute` points every process at the setup spool before cobra runs, and `wireLLMUsage` in the root pre-run moves it to the workspace. A command with its own pre-run (hooks, `session-host`, `guide`) keeps the setup spool, so its calls are not lost.

## Daily history

`llm_calls` keeps 90 days. `llm_daily` keeps one row per local day, surface and purpose (`process:<name>` when untagged) for good: nothing deletes from it (AGENTLOG-08).

- On the first cycle of each local day, after the import, `db.RollupLLMDaily` computes every finished day still in `llm_calls` again, in one short transaction. Today is never written. A call with an unreadable time is skipped and counted in one log line.
- The prune runs once a day, **only after that day's rollup succeeded**; a failed rollup skips it and is tried again next cycle (`TestAgentlog08_PruneWaitsForRollup`).
- The prune cuts at the start of the local day 89 days back (`db.LLMPruneCutoff`), so the oldest day left is always whole. The upsert also never lowers a stored day (`WHERE excluded.calls >= llm_daily.calls`), while a call imported late still raises it. A midnight that a clock change skips or repeats is handled: the day starts at the transition, or at its first occurrence.
- History in agent analytics reads `llm_daily` for finished days and `llm_calls` for today, and sums the surfaces `watchtower` and `workbench` as "own AI". See [agent-analytics.md](agent-analytics.md).

## `watchtower usage llm [--since today|week|7d|30d] [--json]`

The report reads only: no migration and no import. It adds the spool lines not yet imported in memory and removes duplicates by `call_id`. A spool line with another surface than the three above, or with a time that cannot be parsed, is left out. `today` starts at local midnight, `week` on Monday 00:00 whatever the locale; the default is `7d`.

- **Read order.** `llmusage.ReadSpool` takes no lock: it reads the live spool first, then its `.importing` file, and the report reads the ledger in one read snapshot after both. So an import that runs at the same time can only show a call twice, which `call_id` removes, never hide it. Any other order would miss lines.
- **Missing data.** A missing database or `llm_calls` table leaves `ledger_since` `""` and adds no stored rows. The spool lines still count, and the workbench data is read when the database exists.

Each call is in exactly one section:

| Section | What it holds |
|---|---|
| `watchtower` | surface `watchtower`, built-in automations included |
| `own_automations` | every call with an automation id whose automation is not built in, a deleted automation included, on any surface. The spend of a workbench-scoped one shows here, not under workbenches |
| `chats` | surface `chat`, totals only, calls without a purpose included. Those do not add to `untagged_calls`: most chat turns have no purpose by design |
| `workbenches` | `sessions`: agent sessions from `agentlog.db`, always an estimate, only workbenches with agent analytics on (`analytics_off` names the others). `helpers`: ledger rows of surface `workbench` |

`page_total` is Watchtower, own automations and chats. Workbenches are not in it.

The JSON keys are pinned, see `usageLLMTotals` and its neighbours in `cmd/usage_llm.go`; the Desktop decodes them. `cost_usd` is null when no call had a cost, and `cost_is_estimate` and `cost_is_lower_bound` say how far to trust it.

## Desktop

- **Usage → Watchtower** (`LLMUsageViewModel`) runs the CLI on appear and every 60 s. The totals card is `page_total`, with a grey line naming each gap (estimated usage, no price, untagged). "≈" marks an estimate, "≥" a lower bound.
- Tokens is the same sum everywhere on the tab, input + cache read + cache write + output, so rows add up to their title.
- **Home → AI spend** shows the same `page_total` for the shown period, refreshed on appear and every 5 minutes. It shows "—" while loading and on failure, never $0. Swift does not add anything up itself.

## Limits

- A call lost on the spool and on the fallback is only a log line; the screens cannot count it.
- An interrupted Claude chat turn, or one whose child exits without a result line, has no usage and no row.
- A call imported late with an old time can be pruned before it is rolled up, and is then missing from `llm_daily`.
- `llm_daily` days are the daemon's local days. After a move to another time zone the days still in `llm_calls` are computed again and the old rows stay, so those calls count under both days.
- The guard below checks that code records, not that the process is wired to a writer.

## Adding a call, and the guard

- **A new call** through an existing leaf: tag the context with `digest.WithSource` or `llmusage.WithPurpose`, and add a display name to `LLMPurposeNames`.
- **A new leaf:** record from the place that holds the provider's numbers. **A new process start that runs no model:** list it in `knownNonLLMExec` with a reason.
- `TestLLMUSAGE01_LeavesRecord` (`internal/llmusage/leaves_test.go`) parses `cmd/` and `internal/`. Every process start, and every HTTP request in a package that names an LLM endpoint, must be in a function that records (directly or through a `record*` helper of the package), or be listed with a reason. A stale list entry fails too. `TestLLMUsageLeavesCatchesNewLeaf` tests the checker itself.
- **What the guard cannot see:** an HTTP leaf in a package with none of the `llmEndpoints` literals; `&exec.Cmd{…}` literals and starts through a function value; a second start added to a function that already records or is listed. It matches `record*` helpers by bare name and lists by package name.
