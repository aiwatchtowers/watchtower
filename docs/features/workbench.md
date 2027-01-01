# Workbench

A workbench is one or more folders with a board of targets, sources, asks to the owner, and agent sessions that work in the folders. The agent runs in a terminal, sees the board through an MCP server and gets a brief at the start. This note is the overview; each part has its own note below. Use: [guide](../guide/features/workbench/README.md). Contracts: PROJ-NN in [docs/inventory/workbench.md](../inventory/workbench.md), DEV-06 in [docs/inventory/dev-surface.md](../inventory/dev-surface.md).

## Parts

| Read | For |
|---|---|
| [workbench-board.md](workbench-board.md) | targets, columns, statuses, groups, archive, images |
| [workbench-drift.md](workbench-drift.md) | the check that the board matches the work |
| [workbench-asks.md](workbench-asks.md) | asks to the owner, delivery of answers, the ask guard |
| [workbench-session-state.md](workbench-session-state.md) | hooks, working/waiting states, `/clear` |
| [workbench-session-report.md](workbench-session-report.md) | Work on It, the report, PR states, finish |
| [workbench-sessions-panel.md](workbench-sessions-panel.md) | the sessions list, delete with Undo, plain terminals, drawers |
| [workbench-desktop.md](workbench-desktop.md) | the page, layout, menus, Open Folder…, the terminal view |
| [workbench-session-host.md](workbench-session-host.md) | the process that keeps terminals alive across app updates |
| [workbench-native-delivery.md](workbench-native-delivery.md) | how a line reaches an agent without typing |
| [workbench-worktrees.md](workbench-worktrees.md) | a session in its own git worktree |
| [workbench-spare-worktree.md](workbench-spare-worktree.md) | the worktree made ahead for a fast start |
| [workbench-cleanup.md](workbench-cleanup.md) | what a session's cleanup removes and refuses, and a session's delete |
| [workbench-cleanup-auto.md](workbench-cleanup-auto.md) | the hourly cleanup and its settings |
| [workbench-folders.md](workbench-folders.md) | several folders, sub-sessions, messages, merge |
| [workbench-git.md](workbench-git.md) | branches, fetch, switch |
| [workbench-code-viewer.md](workbench-code-viewer.md) | the Files editor |
| [workbench-methodology.md](workbench-methodology.md) | preset, checks, skills, hook commands |
| [workbench-codex.md](workbench-codex.md) | Codex as the session agent |
| [workbench-phone.md](workbench-phone.md) | lines and permission answers from the iPhone |

Other notes: [agent-bus.md](agent-bus.md) (directory, channels, claims, wakes), [session-chat-feed.md](session-chat-feed.md) (Workchat), [diff-reviewer.md](diff-reviewer.md), [spec-review.md](spec-review.md), [session-decisions.md](session-decisions.md), [watchman.md](watchman.md), [code-navigation.md](code-navigation.md), [agent-instructions.md](agent-instructions.md), [adding-a-harness.md](adding-a-harness.md) (other agents).

## Data

- `projects` (the workbench), its folders, `project_sources`, `project_comments` (roots `open`, `resolved` or `outdated`, and replies), `owner_asks`, `terminal_sessions`. Its board is ordinary `targets` rows with `project_id` set.
- **PROJ-01: a board target never reaches a reader that is not a board.** `TargetFilter.WorkbenchID` 0 means "no board targets" and is the default; direct SQL filters `project_id IS NULL`, in Go and in Swift. A new reader of `targets` must do the same.
- **PROJ-02: a delete leaves nothing.** `workbench delete` first removes the spare, the sessions' worktrees and the installed files, then all rows in one transaction. A failed folder removal is reported and the delete still goes through.
- **PROJ-03:** no workbench tool writes the owner's folder. The Desktop writes there only through the Files view (the owner's edits, create, rename, move, Trash) and when the owner saves or installs an automation recipe.
- A standalone terminal has `project_id` NULL, no MCP server and no hook, and writes nothing to the workbench tables.
- Spec: [board](../superpowers/specs/2026-09-29-project-board-poc-design.md).

## Install

- `watchtower integrate claude-code --workbench N` puts in the folder, locally and never committed: the skills, the hooks and one cleanup allow rule in `.claude/settings.local.json`, the local MCP registration, and lines in `.git/info/exclude`. `integrate remove --workbench N` takes out exactly those.
- **PROJ-04: the owner's content is never overwritten.** An edited skill is kept. A settings file that cannot be parsed is left as it is and reported. A link that leaves the folder is refused on install and on remove, and nothing is written. A merge sorts the file's keys but keeps every value byte for byte.
- `watchtower workbench resync <id>` (**Re-run Setup**, **Repair install**) repeats the install and the folder's search index. It only adds: it never changes targets, comments, asks or sources, and prints suggestions instead. Each step runs even when the other failed. `--json` exits 0 once the workbench is found, and its `*_ok` fields say what failed. Re-run Setup and Repair share one busy guard per workbench.
- An agent suggests Re-run Setup to the owner; it does not install again from inside its own session.

## The agent's side

- `watchtower mcp --workbench N` (**DEV-06**) writes only workbench N's rows, at once and with an `agent_actions` audit row. It never applies an external tool directly. Plain `watchtower mcp` stays read-only (DEV-01).
- The SessionStart hook prints the brief (`cmd/workbench_brief.go`): at most 4,000 characters plus the slot for the owner's instructions, and it always exits 0. Groups with work in progress come first, then blocked ones, so a cut never drops active work.
- The commands are in `watchtower workbench --help`.

## Sources and search

- In a workbench session `search_knowledge` **boosts** the workbench's Slack channels, Jira projects and Confluence spaces (`tools.WorkbenchKnowledgeScope`); people and link sources do not affect the search. A second query runs inside that scope and is merged, so nothing outside is dropped. `workbench_scope` `only` filters, `off` ignores the sources. The argument is refused from a caller with no workbench or chat project, and so are `only` with no usable source and `only` with a `sources` filter that names none of slack, jira and confluence. A source that matches nothing is named in `scope_note`.
- The brief ends with "Recent in workbench sources" (14 days) only when targets and comments were not cut. Titles there are marked as data, not instructions. While a source is kept on this Mac, a note stands in its place ([local-only-raw-data.md](local-only-raw-data.md)).
- **Folder files (PROJ-08).** Every `.md`, `.markdown` and `.txt` file that git does not ignore is indexed as source `project_doc`, at most 2,000 newest files per folder and 2 MiB per file (`internal/workbenchdocs`, `internal/kb/source_workbench.go`). Only callers tied to that workbench can find them: its sessions, a chat bound to it, its automations.
- A failed `git` listing keeps the old entries; it is never read as "no files". The split into chunks runs before the write transaction.
- **The daemon never reads a folder in a protected place** (`fsutil.PrivacyProtected`: Documents, Desktop, Downloads, cloud storage, `/Volumes`), because macOS would show a privacy prompt. There, an edited file becomes searchable only after Re-run Setup, `kb reindex`, or a review ask that names it.
- General search: [knowledge-search.md](knowledge-search.md).

## Briefing and automations

- The daily briefing has a `=== WORKBENCHES ===` block (`internal/briefing/workbenches.go`) with work in progress, blocked, done, open asks and unread agent comments. Activity there alone is enough for a briefing. A stored prompt with another number of `%s` falls back to the default.
- Recipes in `.watchtower/automations/` are the workbench's automations: [automations.md](automations.md), "Workbench automations". A session that a recipe opens is an ordinary session marked with `WATCHTOWER_AUTOMATION_RUN_ID`. An automation's ask wakes its run and is never delivered to a terminal.

## What is still named "project"

The feature was first called Projects. Storage and wire names stay so on purpose:

- tables `projects`, `project_*`; columns `project_id`; the values `custom_label='project'`, `surface` and `context_type` `'project'`, the source `project_doc`, the briefing's `source_type` `project`;
- `<workspace>/project_files/<id>/`, the UserDefaults keys `projects.*`, the sidebar value `projects`, the exclude block markers, every `--json` key, and the test names `TestProjNN_…`.

The AI Chat's projects (`chat_projects`) and Jira projects are other things.

**A folder set up before the rename** no longer works. `watchtower project …` and `mcp --project N` (`cmd/project_tombstone.go`) only say that the setup is out of date. They read no database; the `project` commands always exit 0, so a hook never traps a turn, and print on stdout only for `brief`, because a Stop hook's stdout may be read as JSON. Repair or resync installs the new setup and takes the old one away, but keeps an edited old skill and only counts old permission rules. The old MCP entry goes only after the new one is registered. `tools.CanonicalToolName` maps old tool names in stored actions. Spec: [rename](../superpowers/specs/2026-10-02-workbench-rename-design.md).

## Limits

- Transcripts are read from `~/.claude` only. An owner whose shell sets `CLAUDE_CONFIG_DIR` gets no resume (a relaunch offers Start fresh) and no AI session titles. Go (`defaultTerminalClaudeDir`) and Swift (`ClaudeTranscript`) hold the same rule.
- A standalone terminal has no hook, so after `/clear` a relaunch resumes the conversation it was first started with.
- An agent started by hand in another terminal app has the brief and the board but no state, no report and no finish; its asks are answered through the next brief.
- There is no overview of sessions across workbenches, and no report for standalone terminals.
