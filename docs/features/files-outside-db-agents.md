# Files the agent CLIs leave outside the database

What Watchtower and the agent CLIs (OpenCode, Copilot, Antigravity) write for an AI call or a terminal session, who removes it, and what stays after a crash. The overview and the shared rules are in [files-outside-db.md](files-outside-db.md); how each agent works is in [opencode-harness.md](opencode-harness.md), [copilot-harness.md](copilot-harness.md) and [agy-harness.md](agy-harness.md).

"Not on disk" does not mean "nowhere": a CLI sends the prompt to its service.

## Terminal session folders

`<workspace>/sessions/<row>/` belongs to one terminal session row. All files are 0600, folders 0700.

- **`<agent>/`**: what an agent with a `harness.SessionPreparer` needs before it starts (the OpenCode config folder). Both launch paths write it under `prepare.lock`. The config copies the owner's own with our entries added, so it can hold provider keys: no error, log or terminal line may carry its content.
- **`opencode/workbench-brief.md`**: the workbench brief in clear text (names, owner's instructions, targets, board drift, openings of new comments, asks). It has **no text of a synced source**: the "Recent in workbench sources" section is left out and one line points at `search_knowledge`. Replaced by rename at every start and resume, kept when the row already runs. A brief that cannot be built is replaced by one line that says so.
- **`opencode/events.jsonl`**: the chat's event log, written by our OpenCode plugin up to 64 MiB, with prompts and answers in clear text. The session feed only reads it ([session-chat-feed.md](session-chat-feed.md)).
- **`tools-<agent>/<time>-<random>.json`**: a tool call's start or end that a hook could not write to the database; ids only, no payload. `<agent>` is the agent whose hook wrote it, and only the row's own agent's folder is read. The session host and the Desktop read it as "a call may be open"; so is a folder that cannot be listed. The next tool or turn write of the row, or the host that holds its Return, applies and deletes it; the process's exit deletes it. It lies beside the real database file when the configured path is a link (`internal/db/kept_tool_changes.go`, PROJ-12).
- **`feed-export.stamp`**: its time is when the last export of a subagent's chat ended or, while one runs, its latest end; empty or the word `failed`. Any process that reads the feed writes it, as a new file each time, under `feed-export.lock` beside it. A lost file only lets one export start early.

**Removal.** A Go delete of the row removes the folder right after its commit (`sessionstart.RemoveSessionDirs`). The Desktop deletes rows in Swift, so the daemon sweeps folders of deleted rows at its start and every 10 minutes (`SweepSessionDirs`). A folder a launch holds or a session runs in waits. An unreadable database or session host removes nothing. Kept tool changes beside a linked database are outside that sweep.

## OpenCode's AI calls

- **Config folder** `<workspace>/harness/opencode-llm/`, `opencode-llm-tools/` (Watchtower's own tools) or `opencode-llm-gated-<hash>/` (calls the owner approves). `opencode.writeCallConfig` is the only writer. It holds permission rules and switches off OpenCode's title agent.
- When the owner's global config defines providers, the folder name gets a hash of its content and the folder also has those definitions, keys only as `{env:…}` or `{file:…}`. The gated folder always has the hash, so an older version cannot write its rules over newer ones.
- The file is replaced by rename and only when it differs. All writers of one folder write the same bytes, so it does not matter who wins; a broken or linked file is replaced by the next call. Folders are never removed, because a running call may use one. The owner's `~/.config/opencode` is read, never written.
- **The prompt stays outside our reach.** OpenCode stores each session in its own `opencode.db`. After a background call, failed ones too, Watchtower asks it to delete the session (`session/delete`, at most 2 s; a failure never fails the call). Text may stay in the database's files until OpenCode writes over it, and we never touch that database. A session also stays when either process dies first, or when Watchtower kills OpenCode for a forbidden tool. Nothing sweeps those.
- **A chat keeps its session** while it can go on with it (`Client.KeepSession`) and deletes it when it closes or starts over.
- **Temp folders.** `opencode-call-*`, the empty folder a call runs in, goes with the call; after a crash it stays, and no sweep of ours takes it. A connection test (`ai test`) keeps its config and call folder in one held `wt-agent-call-*`, because it must run before a workspace exists.

## Copilot's AI calls

- **Home** `<workspace>/harness/copilot-home/<random>/` (0700), one per call in every role. Copilot writes the prompt and answer there as plain text and has no known option against it. The call removes the folder when it ends, answered, failed or cancelled, after its process group is gone.
- The call holds a flock on its folder. Each call first removes every home nobody holds. **Limit:** nothing else sweeps, so after a crash the prompt stays until the next Copilot call in this workspace; `watchtower db wipe-llm` does not touch it.
- Removal goes through an `os.Root` and follows no link. A link in the folder's place, or a private folder that is, holds or lies in the owner's Copilot home, refuses the call (`isolation_unavailable`). The owner's home is never cleaned.
- **Call folder** `wt-agent-call-*` in the temp folder is also Copilot's `TMPDIR`, because it leaves a 0644 copy of a sent image there. It goes with the call, or with the stale-temp sweep. An image call's is `media-call-*` under the media work root. `ai test` has its Copilot home there too.
- **Copilot's cache** `~/Library/Caches/copilot`: calls and sessions run with `COPILOT_MCP_TOOL_CACHE=false`, else each call would leave a file of tool definitions. Each launch still leaves two `inuse.<pid>` files there. We delete nothing in it. Do not give each call a cache of its own: the CLI would unpack 338 MB each time.
- `--sync-session=off` keeps calls out of the owner's session history on GitHub.

## Copilot terminal sessions

- **`<workspace>/harness/launch/copilot-mcp-<session id>.json`**: the session's MCP server entry: path of the binary, workbench id, row id, an automation's run id, and under `WATCHTOWER_COPILOT_HOME` the Copilot home the session started in (only when certain). No token, no prompt. The feed, analytics, the title and Watchman read the home from here.
- It is replaced by rename before each start and resume. `workbench cleanup --apply` and the daemon's pass remove files no row names (an earlier conversation of a row counts until the row is deleted) and temp files of ours older than an hour. If the rows cannot be read, they remove nothing.
- **`~/.copilot/hooks/watchtower.json`** (under `COPILOT_HOME` when the owner sets it): our hooks, one file for all workspaces. Each start writes it when it is missing or an older one of ours. A file we did not write is never changed. Outside a Watchtower session its commands do nothing.
- `integrate remove` and `integrate user-setup --agent copilot --remove` take it out, also from each home the launch files name; they fail when the launch files cannot be read. A launch creates no other home than `~/.copilot`: when another is missing, the hooks do not go in and the start notice says so.

## Antigravity's AI calls

- **Root** `~/.local/share/watchtower/.agy-home/<random>/` (0700), one per `agy acp` process, for all workspaces; `internal/harness/agy/private_root.go`. The prompts and answers are there while the process lives. The owner's `~/.gemini` is not used. `agy models`, `agy usage` and `agy login --status` send no prompt and run on the owner's root.
- It is under the data root, so Time Machine passes over it; the dot keeps it from being taken for a workspace.
- **Removed with the process.** When the agy of a kept chat exits by itself between two turns, its root stays until the next turn or the close. A failed removal is logged without file names and does not fail the answer.
- **After a crash** the next agy call removes every root nobody holds; no other sweep does, and `db wipe-llm` does not. A held root always wins over a sweep. With no `agy acp` of Watchtower running, the owner can delete the folder.
- **Watchtower writes two files** in it (0600), once, before agy starts; agy may rewrite them later in this root only. When one cannot be written, or something is already in its place, the call fails (`isolation_unavailable`).
  - The rules, `settings.json` in `gemini/data`: reads ask when our server is mounted (agy must read its tool descriptions and long results, and the guard allows only those), else reads are denied. Writes, commands and the URL actions are always denied.
  - The agent file `watchtower-text.md` in `gemini/config/agents`: it takes the web search away, which no permission rule covers. agy says nothing when it ignores this file; the tool guard then ends the run at the search.
- **Refusals.** When `~/.gemini`, links resolved, is, holds or lies in `.agy-home`, or a link, another user's folder or a volume without modes is in its place, the call fails before anything is changed. It is never repeated on the normal root.
- The empty folder agy runs in is `wt-agent-call-*`, or `media-call-*` for an image call.

## Antigravity's folder trust

`agy-trust.json` (0600, with `agy-trust.lock`) in Watchtower's Application Support folder lists the worktree paths we added to `trustedWorkspaces` in agy's own settings, each with the repository whose trust it copied; one for all workspaces.

- Before each start and resume the owner's trust of a repository is copied to the session's worktree. A folder whose repository the owner did not trust is never trusted.
- It is taken back at the next launch or cleanup pass when the worktree is gone while its repository is there, or when the owner no longer trusts the repository. Only recorded paths are removed.
- A failure (unreadable file, a lock held for 5 s) changes nothing and never stops a start: agy asks in its terminal. The log names the reason, no path.
