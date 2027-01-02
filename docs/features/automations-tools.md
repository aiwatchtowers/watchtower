# Automations: tools, writes, mcp() and agent()

What a script can reach outside the sandbox: registry reads and writes through `tool()`, proposals through `output.target` and `output.slack`, external MCP servers through `mcp()`, an agent loop through `agent()`, and what "On This Mac Only" does to all of them. Part of [automations.md](automations.md). Contracts AUTO-01, 02, 03, 07, 08, 11, 12 ([inventory](../inventory/automations.md)), AGENT-01/02/03/07, QC-02.

Every path uses one registry: `buildAutomationRegistry(cfg, db)` (`cmd/automations_registry.go`) = `buildToolRegistry` plus the three memory tools.

## `tool(name, args, opts?)`

- The manifest is checked first (`AllowTool`, matching rules in [automations.md](automations.md#permission-manifest)), then the call goes to the registry with the binding `{Surface: "automation", ContextType: "automation_run", ContextID: <run id>, …}` (`(*Env).Binding()`).
- A registry `ValidationError` becomes a JS `ValidationError`, any other error a `ToolError`.
- `ClampListLimit` gives a read tool with a `limit` 50 by default and at most 200.

### Reads

- Tools that exist only for automations: `list_emails`, `get_email`, `list_inbox`, `list_calendar_events`, `list_meeting_recaps`, `get_meeting_recap`, `list_meeting_notes`, `list_day_plans`, `get_day_plan`, `list_reminders`, `list_jira_sprints`, `list_jira_releases`, `list_linear_cycles` (`internal/tools/emails.go`, `automation_reads.go`, `linear_read.go`). They are **not** in `tools.ReadTools()`, so the dev-mode MCP server never mounts them (DEV-01).
- Other reads offered here: the surface-less ones (Jira, Linear, targets, tracks, ideas, digests, people, transcripts, messages, knowledge), `memory_recall`/`memory_open`/`memory_map` and `get_writing_style`. Automation reads write nothing: `memory_open` skips its access bump here and recall gets no shadow handle.
- **Local store only.** `get_confluence_page` is a live read, so it is not offered.
- `list_emails`/`get_email` read `gmail_messages` and `imap_messages`. `account` is a label, an address, or a `gmail:<id>`/`imap:<id>` reference when those are ambiguous. A Google account without Gmail enabled is refused. A body is clipped to 32 KiB with `truncated`.
- Paging older mail: `since` is inclusive, `before` exclusive, both RFC 3339 with one-second precision. To lose nothing at a second split over pages, pass the oldest date + 1 s and skip the ids already seen, as `new-mail-summary` does (`TestListEmails_BeforePagesOlder`).
- `get_day_plan` and `list_day_plans` read the owner's plans only (`db.ResolveOwner`).

### Writes

Fifteen write tools name the `automation` surface, pinned by `automationWriteSurfaces` (`cmd/actions_registry_test.go`): local `create_target`, `create_idea`, `create_track`, `remind_me`; external the five Jira and five Linear writes and `send_slack_message`.

- Every write is one `agent_actions` row with `context_type = 'automation_run'` and the run id. That context is refused off the `automation` surface, and an automation binding never takes DirectApply.
- A dry run records the arguments and returns `{status: "dry_run"}` without reaching the registry.
- Otherwise `Registry.Propose`, with the reason "⚙ <automation name> · run #<id>" when the arguments have none. The script gets `{status: "applied", id, result}`, `"rejected"`, `"failed"` with `error`, or `"proposed"` (pending or approved). The step records `action_id` and `auto`.
- A receipt left `executing` is a `ToolError` "its outcome was not recorded", **never** `proposed`. The lease holder settles the row, or the owner's `actions apply --force` does.
- The only option is `{wait: true}`: the run waits for the owner's decision ([Waiting](automations-runs.md#waiting)).
- **Workbench recipes:** `Registry.automationWorkbench` resolves the workbench from the run at propose, approve and every apply, and checks that it is alive and allowed by the tool's `Scope`. A binding that names another workbench is refused; a row whose run is gone fails closed (`tools.ErrAutomationRunGone`).

### Outputs through the registry

- `output.target(args)` and `output.slack(args)` propose `create_target` and `send_slack_message` on the same path: same reason, grants and trust.
- `output.target` needs only `outputs: [target]`. `output.slack` needs `outputs: [slack]` **and** `slack:write@<account>` (or `@*`, or `tool:send_slack_message`) (`AllowOutputTool`). `outputs` never admits a plain `tool()` write.

## Trust and auto grants

`Registry.resolveAutomationTrust`, first match wins (AUTO-03):

1. an AlwaysAsk tool asks;
2. a call from inside `agent()` (`Binding.AutomationAgent`) asks;
3. an active auto grant executes, external tools included;
4. an external tool asks;
5. otherwise `tool_trust(tool, 'automation')`, ask when absent.

- An execute whose `Ready` refuses the arguments is recorded pending.
- `actions trust <tool> execute` without `--surface` does not touch `automation`. That level needs `--surface automation` or the **Automations** checkbox in Settings → Assistant tools (local tools only).
- **Auto grant** (`automation_tool_grants`, `internal/db/automation_grants.go`): "this automation may call this tool without asking". It is active only while its `grant_hash` equals the automation's `approval_hash` and the run's `recipe_hash`. An edit switches it off; going back to the exact text switches it on again.
- `automations auto <id|slug> <tool> on --hash <sha>` is the owner's only. It refuses a hash that is not the current one, a recipe that does not parse, an unknown or AlwaysAsk tool, and a tool the manifest does not admit for writing (`Manifest.AdmitsWrite`; `outputs: [slack]` alone does not admit `send_slack_message`). `off` is open to anyone.

## Notes for the morning briefing

- `output.briefing` notes feed the `=== FROM YOUR AUTOMATIONS ===` block of the daily briefing prompt (`internal/briefing/automations.go`). The prompt treats them as data, folds them into What Happened, and moves one to Needs Attention only when its text says the user is needed today.
- Each note is one header line and a body indented four spaces. Every kind of line break is handled, so a body cannot fake a header.
- Window: from the previous briefing minus 10 min (a note in that margin can appear twice), at most 7 days back. The block is capped at 4 KiB, newest first, "+N more" for the rest.
- **Limit:** in the briefing card an `automation` attention item shows the raw type with a question mark and has no link (`BriefingSectionsView`, `BriefingLink`).

## `mcp(server, tool, args)`

Code: `internal/automations/sdk_mcp.go`, `cmd/automations_backends.go`, `internal/externalmcp/call.go`.

- Needs `mcp:<server>/<tool-glob>`. Calls the enabled Quick Connection named exactly `server`, and only a tool the connection's cached listing allows (`externalmcp.ResolveTools`, QC-02). It never goes through the registry.
- It never lists a connection. One that was never listed is `NotAvailable` until a chat lists it or `connections tools <id> --refresh` runs. The error message and the step keep the cause.
- Credentials are resolved after the tool check and travel in the child's environment or a bearer header, never in argv or the script. A call is bounded to 30 s, a result to 256 KiB.
- **Dry run of a saved recipe:** real, reads only. **Draft dry run** (`Env.InMemoryDraft`): after the manifest check the first call ends the draft with `stopped` and calls nothing. A chat-written draft could otherwise send synced text to that server as arguments.

## `agent()`

`agent(instruction, {tools?, budget?, tier?})` returns `{text, actions}`; `actions` are the proposals the loop made. Code: `internal/automations/sdk_agent.go`, `agent_gate.go`, `agent_toolset.go`, `cmd/automations_backends.go`, `internal/agentloop`.

- Needs `agent:run` and an `llm:` tier. `wait` is refused.
- **Tools:** the manifest's tool grants intersected with the run's surface (`TestAgent_ToolSetIsIntersection`). No Quick Connection tool is ever in it; a dry run drops every write.
- **Every write is a proposal**, even under an auto grant. Each call passes `automations.GateAgentCall`; a result over 256 KiB is refused.
- **At most 12 model turns** on every transport (parallel tool calls of one response are one turn). The response past the cap fails the call with a budget error, never a success text.
- **Budget:** the call gets the smaller of `opts.budget` and what the run has left, and meters against both. Its own share spent is a catchable `BudgetExceeded`; the run's budget or deadline interrupts the run.
- Inner tool calls are summarised in the one `agent` step (AUTO-11).

### Which runner

- A provider whose transport is a CLI (`providers.RunsChild`) runs a headless child bound to `watchtower mcp --chat --surface automation --automation-run N --automation-tools a,b,c`.
- An HTTP provider runs the in-process loop (`internal/agentloop`) over the same tool set. A known provider without a transport fails with its own message (`unwiredAgentRunner`).
- The server command carries `--config` and `--workspace` of this process: the child's environment drops `WATCHTOWER_CONFIG_PATH`, and the server must open the same workspace as the run.

### The `--surface automation` server

- Starts only when `WATCHTOWER_AUTOMATION_RUN_ID` equals `--automation-run`, that run is `running`, and `WATCHTOWER_TERMINAL_SESSION_ID` is not set: an agent in a terminal session that copies the run's marker is turned away.
- Mounts the effective set plus `get_action` (the run's own rows only), checks the manifest on each call, and refuses calls once the run ended.
- `--workbench` together with an automation flag is refused.
- **Limit:** markers do not stop a process of the same user that forges them. It still gets only this server, whose writes are proposals.
- **Ready file:** the server creates `--automation-ready-file` just before it serves. A child that exits without it fails `agent()` with a `ToolError` "the watchtower tools never connected": a loop without its tools must not pass as a success.

### The child process

- **Environment allowlist** (`automationAgentPassthrough`): PATH, HOME, LANG, USER, the run marker, and when set the proxy variables, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `SSL_CERT_DIR`, `TMPDIR`. No API key or token.
- It runs in its own process group. A cancel or deadline kills the group within `ai.GroupKillGrace` (1 s), shorter than `AbandonGrace`, so a killed agent does not disable the automation as a runaway. The reap stops the kill timer, so nothing signals a reused group id.
- A CLI child's tokens are known only at its exit, so one call can overshoot its share. It then throws `BudgetExceeded` and the reply is lost. A failed child debits an estimate of the instruction.

### codex

- Runs in a temporary `CODEX_HOME` (0700, removed after the run). Its `config.toml` declares only the watchtower server, with web search off; `auth.json` is linked. So the owner's own MCP servers and search never reach the loop. After a SIGKILL the folder stays until the next start's sweep.
- The server's tools are pre-approved there (`default_tools_approval_mode = "approve"`), because codex cancels an MCP call that needs approval under `approval_policy=never`; the real decision is Watchtower's.
- The marker is passed through `env_vars`: codex starts MCP servers with a filtered environment.
- codex has no turn limit, so the runner counts responses in the run's rollout records and kills the group when response 13 appears (`internal/harness/codex/turncap.go`). When the rollout cannot be read or changed shape, the event stream is counted instead and that is logged once.
- **Limit:** a codex login in the keyring, or custom `model_providers`/profiles, gives a `ToolError`.

## On This Mac Only

With a source ticked in `ai.local_only` ([local-only-raw-data.md](local-only-raw-data.md)) the script still runs here, so its own reads return that source's text and `llm()` works on it with the local model. From the first such read on, the run sends nothing to a cloud model:

- `agent()` is refused before it starts, unless its model is confirmed to run on this Mac; `session()` is refused always; a built-in primitive passes the sources to the model guard (`digest.WithCarriedSources`). The refusal names the step that read the source and the two ways out (`tools.KeptAfterRead`).
- The one exception is an `llm()` call the guard sends to a cloud model when the owner allowed that for a missing local model.
- **What counts as a read** is decided from the run's journal by one rule, `rawReads`, so an error, an empty answer and a resumed run count too. A tool marks every source its call can return (`Tool.RawSourcesOf`), whatever this answer held. A read that hid the text marks nothing.
- An `agent()` that read raw text itself marks the run, on any model and whatever is ticked now, because its reply may quote it and the source may be ticked later.
- A `session()` can wait for the app for days, so its step carries the reads (`raw_reads`) and `AutomationSessionCenter` checks them again right before the launch. A setting it cannot read refuses; a step without reads counts as having read every source.
- Step names, permissions and run errors can be the script's own words, so an agent sees them only when they are registered names or the engine's own (`KnownStepName`, `runErrorText`).

### Text kept in `state`

Code: `internal/automations/raw_state.go`.

- `state.set` notes what the run had read so far, ticked or not, under the engine's key `$raw_sources` of `state_json`. Scripts neither see nor set that key, and it does not count toward 64 KiB. A later run that gets the value counts as having read those sources.
- `state.get` and `state.all` put the sources in their step, so a resumed run has them. History, `automations steps` and the editor chat show the value alone (`ShownStepResult`, Swift `AutomationRunStep.shownResult`). `state.all` adds up the notes of all keys: a key can be a subject or a sender.
- A value that cannot hold text (null, boolean, number, empty string, a number or date as a string) marks nothing, so a cursor never stops a run.
- A value **without a note** counts as every source the recipe may read now or could read in any earlier run (`pastRawSources`: one `recipe_snapshot` per `recipe_hash`). No earlier run, or a snapshot that cannot be read, means every source. The way out is to set the value without reading it first, or to delete the automation in Watchtower and make it again.
- **So a job that prunes `automation_runs` must keep one run per recipe hash.**

### Known limits

- A run does not know what an earlier run left on a card, nor what `mcp()` or `shell()` returned; and the script can send text it read to them as arguments.
- A number, a date or a yes/no read out of a message passes as a cursor does.
- An older build on the always-on host does not know `$raw_sources`: its scripts can see and set it, and a value it rewrites keeps the old note.
- A target, an idea, a track, a reminder and an ask are read as stored, so what a script writes there is open to any agent on the board.
- A `session()` with `wait: "none"` that already runs is not stopped by a later read.

## Tests

`cmd/automations_agent_test.go`, `cmd/mcp_automation_test.go`, `cmd/automations_backends_test.go`, `cmd/actions_registry_test.go`; `internal/automations/sdk_agent_test.go`, `sdk_mcp_test.go`, `agent_toolset_test.go`, `agent_gate_test.go`; `internal/agentloop/loop_test.go`, `internal/externalmcp/call_test.go`, `internal/ai/client_child_test.go`.

Named guards: `TestAgentMCPServer_RefusesWithoutMatchingMarkerOrRunningRun`, `TestAgentMCPServer_RefusedInsideATerminalSession`, `TestAgentMCPServer_ReadyFileOnlyOnAcceptedStart`, `TestAgent_CLIServerNeverStartedIsToolError`, `TestMCP_WorkbenchWithAutomationFlagsRefused`, `TestMCP_MainAndTargetUnchanged`.
