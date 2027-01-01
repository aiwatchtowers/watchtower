# Automations

Recipes the owner approves and the daemon runs on a schedule, on an event or on demand. A recipe is one Markdown file: a strict YAML header (trigger, permissions, outputs, budget) and one synchronous JavaScript block. The script runs in a goja sandbox whose only world is the automation SDK. Automations are always on; an install without recipes spends nothing, and a recipe runs only after the owner confirmed its text.

Spec: `docs/superpowers/specs/2026-10-14-automations-design.md`. Contracts AUTO-01..14: [inventory](../inventory/automations.md); owner gestures AGENT-07: [inventory](../inventory/agent-actions.md). User guide: [Automations](../guide/features/automations.md).

## Which note to open

| Note | Covers |
|---|---|
| This one | recipe files, hashes, confirmation, the permission manifest, tables, the CLI |
| [automations-sandbox.md](automations-sandbox.md) | the goja runtime, its hardening, `llm`, `state`, `output`, `log`, caps, dry run |
| [automations-runs.md](automations-runs.md) | the scheduler, the executor, how a run ends and waits, resume after a restart, budgets, two hosts |
| [automations-tools.md](automations-tools.md) | `tool()`, writes and auto grants, `mcp()`, `agent()`, On This Mac Only |
| [automations-events.md](automations-events.md) | event triggers and their `where` filters |
| [automations-workbench.md](automations-workbench.md) | recipes of a workbench, `shell()`, `ask()`, `session()`, recipes in Git and their push to main |
| [automations-authoring.md](automations-authoring.md) | `draft_automation`, `save_automation`, the editor chat's tools, the draft cache |
| [automations-desktop.md](automations-desktop.md) | the Automations tab, the editor panel, quick run, the start form |
| [automations-inbox.md](automations-inbox.md) | output cards in the Inbox, their buttons and Reply |
| [automations-templates.md](automations-templates.md) | the shipped templates and how one is installed |
| [built-in-automations.md](built-in-automations.md) | the recipes the app ships, and custom tracks' watch recipes |
| [inbox-card-blocks.md](inbox-card-blocks.md) | cards with a layout and living cards |
| [slack-live.md](slack-live.md) | `slack:live`: the owner's own Slack connector inside `agent()` |

## Recipe files

- **Personal:** `<workspace dir>/automations/*.md` (`automations.PersonalDir`), never under a folder macOS protects. **Workbench:** `<workbench folder>/.watchtower/automations/*.md` (`automations.WorkbenchDir`).
- The file name without `.md` is the **slug** (`^[a-z0-9][a-z0-9-]{0,63}$`). Any other name is skipped and `rescan` reports it. A slug that another path already holds in the scope, a removed row included, is skipped with a message naming that automation. In a workbench with several folders the second holder gets a prefixed slug instead ([automations-workbench.md](automations-workbench.md)).
- **Symlinks and special files are never read.** The folder is listed with `lstat`; only a regular `*.md` is a recipe. A symlink, FIFO, socket or device is skipped with a reason and never opened. A recipe replaced by a symlink is marked removed.
- A file is read as `Lstat`, `open(O_NOFOLLOW|O_NONBLOCK)`, `fstat` (still regular, same inode). `automations.ReadRecipeFile` is the same read for the CLI. The folder path itself is resolved first (`automations.CanonicalDir`), so a symlinked workspace dir still works.

### Shape

- Header keys: `name` (1–80 characters), `summary`, `trigger`, `missed`, `concurrency`, `artifacts`, `permissions`, `outputs`, `budget`, `pause_timeout_hours`, `inputs`, `instruction_origin`. An unknown key is an error. `workbench:` and `budget.usd` are refused with their own messages: the folder decides the workbench, and budgets are in tokens.
- `trigger` is exactly one of:
  - `schedule`: a strict 5-field cron, no `@` names, no `TZ=`;
  - `button {label, confirm}`: the label is 1–24 characters;
  - `event {type, where}`;
  - `manual: true` (`false` is an error);
  - `sync`: built-ins, and `sync: custom_tracks` for a track's watch recipe.
- `missed` is `run_once` or `skip`. `concurrency` is 1–4 (default 1). `outputs` are `inbox`, `briefing`, `report`, `target`, `slack`.
- `budget` is `tokens` 1000–2000000 (default 50000) and `minutes` 1–60 (default 5). `pause_timeout_hours` is 1–168 (default 72).
- `artifacts: living` needs `outputs: [inbox]` and concurrency 1. `inputs` is the start form ([automations-desktop.md](automations-desktop.md#start-form)). `instruction_origin: unknown` is written only by Start Watching ([built-in-automations.md](built-in-automations.md)).
- `slack:live` allows a schedule of at most once an hour (`LiveSlackMinInterval`) and no `trigger.sync`.
- Exactly one non-empty fenced block tagged `js` or `javascript`. Text outside it is the description.
- A file is at most 256 KiB (`MaxRecipeBytes`) and valid UTF-8. CRLF, lone CR and a BOM are normalised, so they do not change `approval_hash`.
- A parse error (`ParseError{Line, Msg}`) is stored on the row as `parse_error`, and the recipe does not run.

## Hashes and confirmation

- **`content_hash`**: sha256 of the file's bytes. It finds changes and binds "the text I was shown".
- **`approval_hash`**: sha256 of canonical JSON (`approvalCanonical`, `internal/automations/hash.go`), what the owner confirms. Keys in this order: permissions, outputs, scope, script, trigger, missed, budget, concurrency; then `artifacts` when living, `inputs` when not empty and `instruction_origin` when set. No whitespace, no HTML escaping. A change of the canonical form makes every owner recipe wait for a new confirmation (`TestApprovalHash_GoldenCanonicalBytes`).
- **Not hashed**, so an edit keeps the confirmation: name, description, summary, a button's label, the pause timeout. A button's `confirm` is hashed.
- The scope is `personal`, `workbench:<id>` or `builtin:<id>`, so a file copied to another workbench needs its own confirmation.
- **Runnable** = parsed, not removed, enabled, and `confirmed_hash` equals `approval_hash` and is not empty (`db.Automation.Runnable`).
- **`db.ConfirmAutomation` is the only writer of an owner recipe's `confirmed_hash`.** It takes the `approval_hash` and `content_hash` pair the owner saw and refuses any other with `ErrHashMismatch`. For a workbench recipe it queues the push to main in the same transaction.

## Index

- `Indexer.RescanPersonal` and `RescanFolder` (`internal/automations/indexer.go`) parse every recipe and upsert `automations` by `path`, with the text in `recipe_text`. **The executor runs that stored text, never the file.**
- A rescan never confirms or enables: an insert leaves `confirmed_hash` and `enabled` unset, an update does not touch them. A file that is gone sets `removed_at`. A missing folder is an empty one.
- `Indexer.Changed(dir)` compares an `lstat` fingerprint (names, types, sizes, times). A recipe whose time is within 2 s of now (`racyWindow`) also adds its content hash: Linux, where the always-on hub runs, stamps times from a coarse clock, and a same-size edit in one tick would not be seen.
- The fingerprint also holds `db.AutomationScopeGeneration`, so a CLI delete that frees a slug makes the next tick rescan.

## Permission manifest

The run may do only what `permissions` lists (AUTO-01). Code: `internal/automations/manifest.go`, `capabilities.go`, `capability_scopes.go`, `capability_scopes_linear.go`.

| Entry | Meaning |
|---|---|
| `slack`, `gmail`, `calendar`, `jira`, `confluence`, `linear` `:read@<scope>` or `:write@<scope>` | a scope is required: an account's label or address, a project, space or team key, or `*` |
| `slack:live` | the owner's Slack connector in `agent()`, no scope |
| `targets`, `tracks`, `ideas`, `digests`, `people`, `transcripts` `:read` or `:write` | no scope |
| `meetings:read`, `dayplan:read` | no scope |
| `llm:light`, `llm:strong` | strong includes light |
| `agent:run` | `agent()` |
| `inbox:reply` | the recipe's cards take a Reply; needs `outputs: [inbox]` |
| `ask:owner`, `session:start[@<agent>]`, `shell:"<exact command>"` | workbench recipes only; a parse error in a personal one |
| `tool:<name>` | one tool, at any scope |
| `mcp:<server>/<glob>` | tools of an MCP server |
| `builtin:<primitive>` | built-ins only |
| `track:scan` | personal only, with `trigger: {sync: custom_tracks}` |

- Entries are normalised (case, duplicates, order) before hashing. A scope with whitespace is refused.
- **No `knowledge`, `inbox:read` or `memory` capability, on purpose:** those tools read across every source, so each is allowed by name only. `tool:`-only are `search_knowledge`, `get_knowledge_document`, `get_task_context`, `list_inbox`, the `memory_*` tools and `get_writing_style`. The parse error of `knowledge:read` names the entries to use.

### How a call is matched

- `ToolCapabilities` maps a tool to its capability, verb and scope. A call passes with `tool:<name>`, or when its capability and verb cover **every** scope unit of the call. A unit matches by case-insensitive equality or a `path.Match` glob, on any of its values (an account's label or its address).
- A call without the scope argument is covered only by `@*`. A scope key in another case (`PROJECT`) counts as a scope that could not be read (`PermissionDenied`), because the tools decode arguments case-insensitively and could read another project than the one checked (`decodeScopeArgs`).
- The tool must also be offered on the `automation` surface. A scope lookup that fails is `PermissionDenied`, never a pass.
- `Covers(old, new)` lists what `new` allows and `old` does not: the "new permissions" shown to the owner.
- `ClampListLimit` sets a list tool's `limit` to 50 when absent and at most 200.

### Scopes that surprise

- `list_messages`, `list_upcoming_events`, `list_jira_projects` and `list_linear_teams` have no scope argument: only `@*` or `tool:<name>` allows them.
- A Jira project grant also covers issues of other projects that a tool returns as links of that project's issues.
- `get_jira_time_in_status` is scoped by `project`, else by its `issue_keys` prefixes. `list_jira_sprints` is scoped by `project`, else by the project of its board.
- Linear issue tools are scoped by the issue's **current** team.
- `list_calendar_events` without an account needs `calendar:read@*`. `send_slack_message` is scoped by the account it resolves to.
- `digests:read` also covers `get_today_briefing`; `people:read` covers `find_experts`; `targets` covers reminders.

## Data and writers

| Table | Holds | Writers |
|---|---|---|
| `automations` | index, confirmation, enabled, schedule point | the indexer; the CLI and `save_automation`; the scheduler; the executor (disable) |
| `automation_runs`, `automation_run_steps` | runs and their journal | the scheduler, event bus and CLI queue; the executor and a CLI dry run execute |
| `automation_run_replay` | finished SDK calls of a live run, for resume | the executor |
| `automation_state`, `automation_outputs` | the script's state and its output | the executor, in the commit of a succeeded run; system cards also at a run's other ends; the card's read, done and dismissed state through `inbox.act` |
| `automation_tool_grants` | auto grants | `automations auto` only |
| `automation_draft_cache` | drafts of the editor chat | `draft_automation` |
| `automation_pushes` | recipes waiting for main | confirmation and delete; `automations push` |

- A slug is unique per scope and workbench over the owner's rows; a built-in keeps its own id.
- A queued run absorbs a second request of the same trigger for the same automation (a partial unique index), except a Reply and a run with start-form input. One event run per automation and sync cycle is unique too.
- Run status: `queued`, `running`, `waiting`, `succeeded`, `failed`, `budget_exceeded`, `timed_out`, `cancelled`, `expired`. What each end does: [automations-runs.md](automations-runs.md#how-a-run-ends).

## CLI

`watchtower automations <verb>`. Almost every verb takes `--json`; arrays are `[]`, never `null`, and keys may be added but not renamed or dropped (the Mac app decodes them).

| Verb | Notes |
|---|---|
| `list`, `show`, `runs`, `steps`, `outputs` | read only. `show` takes a slug first, then an id. It carries `widening`, `changes`, `grants`, `auto_tools` and `llm_auto_writes` (writes that run without a card in a recipe that also calls a model) |
| `validate <file>` | writes nothing. `-` reads stdin with `--slug`; `--against <id>` compares with a saved automation. With `--json` a parse error is `ok: false`, exit 0 |
| `rescan` | indexes the personal folder; with `--workbench` also every live folder of that workbench |
| `run <id>` | **queues only** (AUTO-09) and wakes the daemon; without a daemon the run starts when it does, exit 0. `--rerun-of`, `--input`, and `--since` for a watch recipe |
| `dry-run <id>`, `dry-run --file` | runs in the CLI process on a `dry_run` row; the file must be in a recipe folder. The hash its check saw is pinned: a recipe changed before the claim cancels the run (`ErrRecipeChanged`) |
| `preview --stdin` | dry-runs unsaved text and writes no row |
| `save --file` | atomic write into a recipe folder, rescan, then confirm with `--confirm-hash`. `--expect-content-hash` refuses when the file changed (`""` = must not exist) |
| `confirm --hash` | `--content-hash` refuses a text other than the one reviewed |
| `enable`, `disable`, `cancel` | `enable` restarts the schedule from now |
| `delete` | refused while a run is active (`ErrAutomationActive`). Removes the file only when it is a regular file in its own recipe folder; refused when the file holds a text the index has not read. With `--content-hash` the automation is deleted only while it still holds the text the owner saw; the check is in the deletion itself |
| `auto <id> <tool> on --hash`, `off` | auto grants ([automations-tools.md](automations-tools.md#trust-and-auto-grants)) |
| `reset`, `upgrade-builtins` | built-ins ([built-in-automations.md](built-in-automations.md)) |
| `reply` | presses a card's button or sends a Reply |
| `templates`, `install-template` | [automations-templates.md](automations-templates.md) |
| `push`, `push-resolve`, `git-status` | [automations-workbench.md](automations-workbench.md#committing-and-pushing-recipes) |
| `session-launched`, `session-ended` | the Mac app reports a `session()` |
| `wake` | wakes the daemon; changes nothing |

### Who may run what

- **Owner only:** `confirm`, `save --confirm-hash`, `enable`, `delete`, `reset`, `auto … on`, `reply`, `preview`, `push`, `push-resolve`, `session-launched`, `session-ended`, and a dry run of an unconfirmed recipe. They are refused when an AI agent's environment marker is set (`aiconsent.AgentEnvMarkers`, mirrored by Swift `Constants.agentEnvMarkers`).
- Without a marker they also need the owner's Confirm in the running Mac app, which shows the recipe. The app's own calls pass at once; without the app they are refused (AGENT-07).
- **Open to agents:** `disable`, `cancel`, `rescan`, `run` of a confirmed recipe and a plain `save`. They only reduce activity, or run what the owner confirmed. A plain `save` that changes a hashed field stops the recipe until the owner confirms it.
- Deleting a recipe file by hand is not guarded; the next rescan marks the row removed.

## Dual paths

- **Hashes exist only in Go.** The Mac app passes back the `approval_hash` and `content_hash` that `show` or `validate` returned for the bytes it showed.
- `Automation.isRunnable` (Swift) equals `db.Automation.Runnable` (Go).
- The header the edit form writes (Swift `RecipeFrontmatter.render`) is parsed by Go `ParseRecipe`; shared fixture `internal/automations/testdata/recipes/swift_written.md`, `TestRecipe_ParsesSwiftWrittenFrontmatter`.
- The Mac app reads the tables through `AutomationQueries` and writes recipes, grants and runs only through the CLI.
- The marker list: Go `aiconsent.AgentEnvMarkers`, Swift `Constants.agentEnvMarkers` (`ConstantsAgentMarkersTests`).

## Limits

- The index keeps the confirmed hash, not the confirmed permissions. So `widening` of `show --json` lists **every** permission of an unconfirmed recipe. `validate --against`, `draft_automation` and `show`'s `changes` compare with the confirmed text (`automations.ConfirmedRecipe`), found in the stored run snapshots or an applied `save_automation`; when it is in neither, everything counts as new.
- Environment markers do not stop a process of the same user that removes or forges them. The Confirm window of the Mac app is the second check.
- A CLI killed in a dry run leaves a `running` row until the daemon ends it, 1 minute after its deadline.
- `save --path`, `dry-run --file` and `delete` match a path to a workbench by its stored, resolved spelling, so that no other workbench's folder is touched (macOS would ask for access). A folder reached through a symlink must be named by the stored spelling.

## Where the code is

- `internal/automations`: parser, hashes, manifest, indexer, sandbox, SDK, scheduler, executor. Numbers are in `limits.go`. Subpackages: `authoring` (chat tools), `blocks` (card layout), `builtin`, `gitpush`, `templates`, `watch`.
- `internal/db/automations.go`, `automation_runs.go`, `automation_grants.go`: the store.
- `cmd/automations.go` (flags and verbs) and its `cmd/automations_*.go` siblings; `cmd/automations_daemon.go` wires the daemon.
- Mac app: [automations-desktop.md](automations-desktop.md).

## Tests

- Parser, hashes, manifest and index: `recipe_test.go`, `manifest_test.go`, `manifest_scope_test.go`, `capabilities_test.go`, `indexer_test.go`, `indexer_racy_test.go` in `internal/automations`.
- CLI: `TestAutomationsCLI_*` in `cmd`; `TestAutomationsCLI_ShowJSONKeys` and its siblings pin the JSON keys, `TestAutomationsCLI_EnableDeleteRefusedUnderAgentMarkers` the owner gestures.
