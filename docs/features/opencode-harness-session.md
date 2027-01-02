# OpenCode in a workbench session

How Watchtower starts an OpenCode session, what its plugin reports, what the guards read, and what happens when a part fails. The module and the LLM calls are in [opencode-harness.md](opencode-harness.md).

## Launch

- `workbench launch-args` gives the binary, `--standalone` and the names of the flags. `sessionstart` or the app runs `opencode --standalone -s <id>` in a login shell, with `-p <prompt>` on a new session only.
- The app chooses the id (`ses_` and 26 characters). `-s` continues it or creates it, so there is no start/resume split. No model is passed: the TUI has no flag and keeps the session's last one.
- `--standalone` keeps the session's environment away from OpenCode's machine-wide background service.
- One space is added after the prompt: a short prompt that is only a `/word` or ends in an `@word` opens a list, and the list takes the Return (`TestOpenCodeLaunchRecipe`).
- In a session that Watchman covers the prompt is no argument. The session host types it once the plugin has marked itself ([adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md), "The session host watches such a run").

## The session folder

- `PrepareSession` writes `<workspace>/sessions/<row>/opencode/` under `prepare.lock` and points `OPENCODE_CONFIG_DIR` at it. It holds links to the entries of the owner's config folder, his settings merged into the config, the `watchtower-workbench` MCP server, the skill folders and our plugin.
- The owner's folder is never written (`TestOpenCodeSessionConfigNeverWritesThroughALink`).
- The merged config (0600) keeps the owner's provider settings as they are, a literal key included. The key-free rule is for calls only.
- An owner file that cannot be read gives a notice in the terminal and the session starts without it, unlike a call, which fails.

## The workbench brief

- OpenCode has no SessionStart hook. Each start and resume writes the brief, with the owner's session instructions, to `workbench-brief.md` (0600) and names it last in the config's `instructions`. A launch that finds the session running leaves the file as it is.
- It is a snapshot, and its first line names the workbench tools for the current state. It holds no text synced from Slack, Jira or Confluence and points to `search_knowledge` for it.
- The slow parts (git, channel counts, folder lookups) share a 2 s budget and are cut when it runs out.
- `instructions` apply to the whole OpenCode process: subagents and other conversations opened in the same TUI see the brief too.

## The plugin

- It is the only signal source; there are no shell hooks. It runs `watchtower workbench hook --agent opencode <hook>` for turn state, the tool guards, permission requests and the stop guard, and appends the session's durable events to `events.jsonl` (at most 64 MiB). A hook that hangs or fails decides nothing.
- The run marks itself (`workbench run-started`, else exit 119), and state writes order by time ([adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md), "The hook plugin").
- A background subagent keeps the session working while it runs (`TestOpenCodeIdleWithRunningChildStaysWorking`).
- **Events lost:** when the event stream is gone for good the row reads **Working · not watched**, and every line, Return and Esc of Watchtower's is held until a new run (`TestOpenCodeLostStreamHoldsEveryLine`, `TestOpenCodeLostStreamHoldsThePhoneLine`). A plugin that did not load leaves the run with no state.
- **Typing:** Return submits, a line feed breaks the line, backspace is exact. Lines wait until idle: `MidturnInput` without `Elicitation`, because no capture proves that every form reaches the plugin.

## Permissions

- OpenCode allows what no rule matches. With no `permissions`, `permission` or `tools` key in any owner file, Watchtower adds `ask` for `shell`, `edit` and `write`. The same questions go in front of the owner's rules when some of those are in a form OpenCode does not read, with a notice. No valid owner rule is changed or overridden (`TestOpenCodeDefaultAskNeverOverridesOwnerRules`).
- The prompt is answered in the terminal. `permission-evaluate` answers only for an armed session.

## The ask guard

- OpenCode asks the owner with its `question` tool. Normalize reads it as `harness.LaunchRowAskTool`, the name that the launch-row ask guard denies, so the workbench's ask guard mode applies (PROJ-13). The name is enough, whatever the input holds.
- In an armed session the owner counts as away, so strict and soft both refuse. With the mode off, or when the hook cannot read its row or the database, the question opens in the terminal (`TestOpenCodeAskGuard`, `TestOpenCodeQuestionOfAnArmedSession`).

## Forms

- A form is OpenCode's own dialog: the `question` tool, a tool that asks for a key, an MCP elicitation, a plugin. It waits for the owner in this terminal. The plugin counts it like an open permission request and the row reads **Needs approval**: Watchtower's lines are held, there is no card, and Watchman neither answers it nor counts the session as stalled.
- `form.replied` and `form.cancelled` close it. A subagent's form counts for its parent. A hook gets ids only, never the form's texts or the answer.
- An MCP form names the session `global`, so its asker is not known. Only its own reply or cancel, or the end of the session, closes it.
- **A reply lost with the event stream:** the wait ends with the asker's turn or its next one; for an MCP form, with the session's own turn. A subagent's MCP form that is still open is then no longer counted, and a stop guard of a turn that had already ended never runs. A form opened in the gap is not seen.
- A new run starts without the wait (`TestOpenCodeRelaunchDropsAnOpenForm`). The other cases are in `plugin_test.ts`.

## What the guard reads

`Normalize` gives a call the name and the fields that the hard limits know.

| OpenCode | Read as |
|---|---|
| `shell` | `Bash` |
| `read`, `write`, `edit` | `Read`, `Write`, `Edit` with an absolute `file_path` |
| `glob`, `grep` | `Glob`, `Grep`; no `path` is the session's folder |
| `patch` | `Edit`, every file of its text in `Event.Files`, both names of a move; a deleted file and the old name of a move are also judged as an `rm` |
| `webfetch`, `websearch`, `skill`, `todowrite`, `subagent`, `execute` | `WebFetch`, `WebSearch`, `Skill`, `TodoWrite`, `Task`, `execute` |
| `question` | `request_user_input`, the ask guard's tool; no hard limit names it |
| `<server>_<tool>` with `codemode: true` | `mcp__<server>__<tool>`, split after the first part that names a tracker (`harness.TrackerServer`), else at the first `_` |
| `watchtower-workbench_<tool>` | our own server, with or without `codemode` |

- **Everything else is unread, and an armed session has it refused:**
  - another tool, and OpenCode's own tools inside `execute` (`opencode_*`, `automation_*`, `browser_*`);
  - a missing, repeated or non-string field;
  - a path with a control character or outer spaces, or in another place of the `machines` flag (`local:/x`, `gpu:~/x`);
  - an unknown `***` line of a patch (the refusal says to write such a context line as a `-` and a `+` line);
  - an MCP call without `codemode`, from a plugin of an older build.
- For one of OpenCode's own tools that reads well (`Event.OwnTool`) the owner's item says that the tool is not allowed, not that it could not be read.
- A relative path is joined to the event's folder and `~/` to the user's home.
- `Event.RawInput` keeps the input as OpenCode sent it. A one-time pass is for all of it and its folder, and the owner and Watchman are shown all of it with secrets cut out (the owner's card shows the first 4000 characters and says how many are left).
- For `shell` the pass is for the command and the folder it starts in. The owner is shown the command, Watchman the folder too; `timeout` and `background` are neither shown nor part of the pass.
- `Event.FlatTool` keeps OpenCode's own tool name, which an owner's limit may name too.
- **Inside `execute`** the code is not read; each call it makes is checked. A `fetch` there fires only OpenCode's permission check, so the plugin's `evaluate` sends it to the guard as `execute.fetch {url, method}`, whatever OpenCode's own answer is. A `GET` is a `WebFetch`; any other method is refused while armed, and the request is not sent. When the guard hook fails or runs past 5 s, the request goes out, as any tool call does.

## A failed turn

- The session's own `session.execution.failed` counts as Claude Code's `StopFailure`: the row waits, marked failed, with the error's type name (`provider.free-limit` is stored as `free_limit`). The provider's message and response reach neither the row nor a hook's log; `events.jsonl` (0600) holds the whole event.
- The stop guard runs first and sends a turn back at most once, so a hard failure is written when the turn after the re-prompt fails too (`TestOpenCodeFailedTurnIsSentBackOnce`).
- A subagent's failure and an interrupted turn mark nothing (`TestOpenCodeFailedTurnIsAFailure`). The next started turn clears the failure. If that start is lost, the old failure stays until the next start arrives.

## Workchat, title, analytics, coach

- **Workchat** reads `events.jsonl`. When the log has a gap, was truncated or fell behind, it runs `opencode session export` (15 s and 128 MiB limits, at most once a minute, no `WATCHTOWER_` variables, so no second plugin writes). The reader writes neither log nor export and keeps its cache in memory. A failure shows **Couldn't read OpenCode's transcript** and is retried. Watchtower never opens OpenCode's database.
- **AI title** (`watchtower terminal title`) reads the owner's words from the same log (`eventLog.OwnerText`), never from an export: only prompts typed in the TUI in the row's current conversation. A prompt that holds one of Watchtower's or another agent's lines is left out whole (`sessionfeed.TypedByOthers`).
  - The first prompt of a session that another session or an automation started is left out (`Row.Briefed`), even when that conversation got no brief; then the title waits for the owner's second prompt. This is deliberate: an agent's words never name a session as the owner's. Once the parent is deleted, the brief counts.
  - No log, no owner text, or a log over 80 MiB gives no title and no error. The Desktop asks every 2 minutes once the plugin reported a turn (`TerminalCenter.mayHaveOwnerText`), and after 5 empty answers pauses until the owner comes back or the app restarts. A title that the owner set always wins.
- **Analytics:** a conversation is exported once it is idle, ended or replaced, never inside a transaction, and stored without content (AGENTLOG-09). The daemon and `agents scan` can both import; the row is compared by revision and a lost race writes nothing (`TestOpenCodeAnalyticsLostRaceWritesNothing`). An MCP tool runs inside `execute`, so analytics name `execute`, not the tool.
- **Coach and tuning:** instructions are `AGENTS.md`, skills `.opencode/skills` and `<config>/skills`; destinations `instructions_user|repo:opencode` and `skill_user|repo:opencode` (COACH-01). Accept writes the owner's folder, never a session's.

## When something fails

| Case | What happens |
|---|---|
| App crashes, updates or quits with the sessions kept | the session host keeps the agent running and the app attaches again |
| Session host closes, the Mac restarts, or **Stop Sessions and Quit** | the agent stops; the next open runs `-s <id>` again |
| Crash between prepare and launch, or half-way through writing files | the next prepare writes them again (temp and rename, the main config file last) |
| Run cannot mark itself (no database, busy too long) | exit 119, no agent; the launcher writes `agent_error` |
| Two launches of one row | the host refuses the second; `prepare.lock` orders the file writes |
| Plugin loses the event stream or cannot report it | **Working · not watched**, lines held; the report is retried until stored |
| Covered session, plugin silent for 20 s or its guard lost | the session host stops the agent, then stores `agent_watch_issue = missing` and a journal item (`TestPluginWatch_StopsSilentArmed`, `TestPluginWatch_GuardLost`) |
| Host or app closes with the first prompt held | it stays on the row and the next start sends it (`TestLaunch_HeldPromptAfterRestart`) |
| The Desktop starts a covered session and the host is older, the prompt cannot be stored, or another run began | nothing starts; a stored prompt stays on the row, a Start fresh is undone, and a row that already runs is attached (`SessionHostHeldPromptTests`) |
| A turn fails and the stop hook records nothing, or its re-prompt fails | the plugin's own `idle` carries the failure (`TestOpenCodeLateFailureLoses`) |
| Session host closes between a failed turn and its write | the failure is lost; the row keeps its last state until the run ends or a relaunch |
| Analytics import crashes part-way | stored slices keep their cursor; the rest is read next time |

## Who writes what

- **Session folder:** `PrepareSession` under its lock. `events.jsonl` and `plugin.log`: the plugin only.
- **Session state:** the plugin's hooks and the launcher, by time. A lost mark is cleared only by a new run.
- **A failure** (`agent_failed_at`): the same hooks; the one that started later wins. The next turn and a relaunch clear it, and a hook of an old run is refused.

## Limits

- Watchman takes a session only once its plugin reported, and denies a tool that the module does not know. Its other limits are in [watchman.md](watchman.md).
- No idle notice, no state call after a tool, no hooks in subagents, no permission answer or Interrupt from the phone.
- The brief is not refreshed while a session runs. A conversation switched inside the TUI is not followed, and work in repositories outside the workbench is not reported.
- **Undo** in the TUI has no handling in the feed. No transcript file is stored for a session.
