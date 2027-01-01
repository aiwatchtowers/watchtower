# Developer surface: MCP tools and skill pack

What a developer's own coding agent gets from Watchtower: two read tools built for code work, `get_task_context` and `find_experts`, and a small pack of skills that teach the agent when to call them. Nothing here calls an AI model. The server itself is in [mcp-server.md](mcp-server.md). Contracts DEV-01..05 are in `docs/inventory/dev-surface.md`: read-only forever, no AI in the data layer, evidence not verdicts, the installer never clobbers, pull only.

## The tools

They are registry entries in `internal/tools`.

**`get_task_context`** (`taskcontext.go`) takes one Jira or Linear key. It looks in Jira first, then in Linear, by the current or a previous key. It returns the issue, its comments, the linked Slack threads as full conversations (`issue_slack_links`, resolved to the thread and deduplicated), meetings that mention the key, decisions from the ideas registry, Confluence pages (Jira issues only) and the people involved.

- Caps: 30 comments, 8 threads, 25 replies a thread, 5 meetings, 15 ideas.
- Decisions come from an exact lookup, `idea_mentions` with `source` `jira` or `linear` and `ref` equal to the key, not from a text search.
- A section with nothing in it is absent, not empty. A section that failed to load is absent too and adds a line to `notes`, so one broken source does not fail the call.
- A source ticked On This Mac Only stays out: its threads and meeting text are hidden and `notes` says so ([local-only-raw-data.md](local-only-raw-data.md)).

**`find_experts`** (`experts.go`) answers "who do I ask" for a `topic`, an `issue_key` or a list of `emails`. It returns ranked people with countable evidence (kind, detail, count, last seen, reference) and the weights behind the order, never a bare verdict (DEV-03).

- Weights: message 1.0, thread 1.5, Jira 2.0, Linear 2.0, code 2.5. Evidence loses half its weight in 45 days.
- It scans at most 200 messages and returns 10 people by default.
- The people card adds decision role, communication guide and communication style. Emails that match nobody come back in `unmatched_emails`.

**`get_person` and `list_people`** (`people_read.go`) return `personOutput`: the people card without `AvgMessageLength`, `ActiveHoursJSON`, `VolumeChangePct` and `RedFlags`. The struct has no json tags on purpose: the Go field names are the contract for the chat's person source, gallery templates, recipes and MCP clients (`TestGetPerson_KeysAreTodaysMinusDropped`). A person whose card the owner stopped answers "no card for <id>: the owner stopped it".

`list_transcripts` takes an optional `query`: a keyword search over `transcripts_fts` (`db.SearchTranscripts` in `internal/db/search.go`).

## The skill pack

Three skills are embedded in the binary from `internal/devpack/skills/`: `watchtower-task-context`, `watchtower-who-to-ask`, `watchtower-why-decision`. Each one is a trigger, a sequence of tool calls and a rule for showing the result. They hold no facts. `watchtower-who-to-ask` may name only people fields that `personOutput` still has (`TestDevpackSkills_NoDroppedPeopleFields`).

The installer (`internal/devpack/install.go`) never overwrites an edited skill (DEV-04):

- The digest of what it wrote is kept in a `.watchtower-shipped` sidecar. A file equal to its digest may be upgraded; a file that differs is the owner's edit and is reported as `drifted`.
- A file without the `x-watchtower-pack` mark in its frontmatter is `foreign` and is never touched.
- The owner's approved overlay lines ([tuning-session.md](tuning-session.md)) are rendered into the file before the digest is taken, so an overlay is not drift. When the overlays cannot be read, the installer writes only missing skills and leaves the present ones alone: otherwise it would strip the overlay.
- If a run died between the file and the sidecar, the next run sees the right bytes and rewrites the sidecar.

## Installing it

`watchtower integrate claude-code` (`cmd/integrate.go`) installs the pack and registers two MCP servers in Claude Code: `watchtower` (plain read-only) and `watchtower-targets` (`mcp --targets`, proposals for personal targets, AGENT-08). The list of servers is in `internal/harness/claude/user_mcp.go`, behind the harness's `UserMCP` facet. Without the `claude` CLI it prints the commands to run by hand.

- Flags: `--scope user|project`, `--path DIR`, and one of `--skills-only` or `--mcp-only`.
- The MCP registration is global to Claude Code, so a run with a custom skills folder does not touch it.
- `integrate status` shows each skill's state and the resolved binary.
- `integrate remove` deletes only marked files and unregisters both servers.

`--workbench N` on these commands, and `integrate codex --workbench N`, set up a workbench folder instead: see [workbench.md](workbench.md). The steps for a user are in the [guide](../guide/features/claude-code-integration.md).
