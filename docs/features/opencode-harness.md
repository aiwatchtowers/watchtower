# OpenCode as a harness (2026-12-25)

OpenCode 2 (`opencode`) is both an LLM provider and a Workbench session agent
(kind `opencode`). Spec
[2026-12-13-opencode-harness-design.md](../superpowers/specs/2026-12-13-opencode-harness-design.md),
plan [2026-12-14-opencode-harness.md](../superpowers/plans/2026-12-14-opencode-harness.md).
Everything here was captured on OpenCode 2.5.1 with no provider signed in
(`internal/harness/opencode/testdata/l0/FINDINGS.md`) and tested with stubs.

## What works

| Area | With OpenCode |
|---|---|
| Watchtower's own AI calls | text and images, tools over MCP, token usage and reported cost |
| Not in calls | PDF, web search, Quick Connections, an approval gate for OpenCode's own tools (Watchtower's write proposals still wait for approval), reserve provider, plan limits |
| Workbench sessions | the workbench brief as a file, state, board, asks, comments, resume, Workchat, AI title, analytics, coach and tuning, Watchman |
| Not in sessions | permission answers and Interrupt from the phone, idle notices |

## Key files

| Path | What |
|---|---|
| `internal/harness/opencode/module.go` | registration, capabilities, provider row |
| `setup.go`, `models.go`, `presentation.go` | binary (v1 counts as not installed), sign-in check, install and update lines, typing profile |
| `llm.go`, `chat.go`, `clients.go`, `usage.go`, `failure.go` | the calls |
| `isolation.go`, `providercopy.go`, `providers.go` | the private config folder of a call |
| `session.go`, `prepare.go`, `ownerconfig.go`, `permissions.go` | a session's launch and config folder |
| `plugin.go`, `plugin/watchtower/index.ts`, `normalize.go` | the plugin and its events |
| `feed.go`, `feedlog.go`, `feedexport.go`, `feedmap.go`, `feedhold.go` | the Workchat feed |
| `analytics.go`, `analytics_export.go`, `coach.go` | analytics ingest, instruction and skill folders |
| `conformance.go` | the declared gaps (`unsupported`) |
| `internal/harness/acpkit` | the ACP process and session, shared with Copilot |

## An LLM call

One process per call: `opencode acp`, one session, one prompt, the process
group killed afterwards. A chat (`Client`) keeps its process and session
between turns of one Watchtower process. A restart, a lost process, or a
change of tools, environment or provider definitions starts a new session
with no memory, and so does a failed or interrupted turn; the chat so far is
sent ahead of the message, the transcript cut to 24,000 characters (the
oldest dropped), earlier text files under their own limit
(`TestOpenCodeChatReplay`). A one-shot call cannot be resumed.

**A folder** (`read_folder: folder_tools`, 2026-12-26). `SetReadFolder` gives
the call one MCP server, `watchtower mcp --read-folder`: the three folder tools
and, with a database, Watchtower's read-only tools. OpenCode's own file tools
stay closed and it does not run in the folder. The call has a process of its
own, also in a chat that keeps one, and uses no gate. At the end of the turn,
before OpenCode is closed, the server must still live
(`acpkit.ToolServerAlive`); otherwise the turn fails as `transport`. Limits:
[adding-a-harness.md](adding-a-harness.md), "Reading a folder". Tests:
`internal/harness/opencode/folder_test.go`.

**The private folder.** A call never runs on the owner's config.
`OPENCODE_CONFIG_DIR` points at `<workspace>/harness/opencode-llm` (no tools),
`opencode-llm-tools` (only `watchtower_*`) or `opencode-llm-gated` (a list of
tools, each of which asks, and nothing else; no caller wires it today). The
gated folder always, and the others when providers are copied, have a hash of
their content as a suffix, so an older version of Watchtower that still runs
cannot write its rules over newer ones (`TestOpenCodeGatedFolderIsNamedByItsRules`).
OpenCode is killed and the call fails on the first sign of a tool outside the
set, but that tool may already have run once. A connection test keeps the same
files in a throw-away `wt-agent-call-*` temp folder, removed when it ends, so it
works before there is a workspace.
The folder replaces OpenCode's global config folder; the sign-in lives in
OpenCode's data folder and is kept. The call runs in a new empty 0700 folder,
so no project config is read. When the private folder cannot be made, the call
fails (`ErrIsolationUnavailable`), never falling back to the owner's.

**What is copied from the owner's config:** the provider definitions of the
global `opencode.json` and `opencode.jsonc` (sections `provider` and
`providers`; OpenCode joins them: of one id in both sections of one file only
`providers` counts), and only with each key as
`{env:NAME}` or `{file:path}`. A literal key, or anything else that could be
one, refuses that whole provider, as does a variable that is not set. The refusal is returned when the call asks
for that provider (category Model, or Auth for a missing variable or key
file) and is appended to other sign-in and model errors. A file that cannot be
read or parsed fails every call (Capability), naming line and column for invalid JSON. Nothing
else of the owner's is used: no tools, MCP servers, plugins, agents or default
model. Tests: `TestOpenCodeProviders_*`.

**Sign-in and model.** Signed out is a typed `auth` failure before the prompt
(`TestOpenCodeLLMSignedOutRefusesAuth`): `opencode auth list` is read, then
`models`, where any provider other than `opencode/` counts as signed in. The
free `opencode/*` models answer without a sign-in, so a session that reports
one the owner did not choose fails as `auth`, and a model other than the one
asked for fails before anything is sent (`TestOpenCodeLLMModelRefusals`). A
model is `provider/model#variant`; the variant sets the effort option.

**Failures.** `failure.go` types them: auth, quota, rate limit, overload,
transport, model, else unknown. A tool outside the call's list is Capability
and is not replayed or rerouted. A process that exits non-zero or is killed is
`transport_crashed`, whatever it wrote. An exit with status 0 takes the category
its **last** stderr line names; with none there it is InvalidOutput after the
prompt was sent and a crash before it (`ErrCleanExit`,
`TestOpenCodeLLMCleanExit`, `TestOpenCodeOtherExitsStayCrashes`). OpenCode
wrote nothing to stderr in any captured exit (none is of a crash), so the stderr rules have no real
example. Error text is redacted.

**Usage.** `recordTurn` writes the one `llm_calls` row of every turn whose
prompt was sent, failed ones too; it is the only writer of an OpenCode row
(`TestOpenCodeLLMUSAGE01_EachTurnRecordsOnce`,
`TestOpenCodeLLMUSAGE01_NoRowForAPromptNotSent`). Cost is the difference of
the session's running total (captured, `l1live` A6).

**Quota.** `Caps.Quota=false`: a spent limit has no plan window or numbers. When
the answer says how long it lasts (`retryAfterMs`), that is the failure's reset
time (`TestOpenCodeQuotaResetTime`); no quota wait is stored for OpenCode, so
nothing uses it yet and no screen shows it (`TestOpenCodeQuotaResetAndTheBackoff`).
Nothing switches to a reserve because of a spent limit, and OpenCode is never
the reserve (`TestOpenCodeHasNoPlanLimits`, `TestOpenCodeNeverTakesOverClaudeQuota`).

**Policy and consent.** `AllowedAIProviders` and background AI consent apply
by provider id (`TestOpenCodeBackground_NoConsentStartsNothing`). An
automation's `agent()` child gets `XDG_DATA_HOME` (where the sign-in is), never
a provider key (`TestOpenCodeAgentClient_Environment`).

## A session

`workbench launch-args` gives the binary, `--standalone` and the names of the
session and prompt flags; `sessionstart` or the app makes of them a login shell
command that execs `opencode --standalone -s <id>`, with `-p <prompt>` on a new
session only. The command adds one space after the prompt: a short prompt that is
only a `/word` or ends in an `@word` opens a list, and the list takes the Return
(`TestOpenCodeLaunchRecipe`). In a session Watchman covers the prompt is no argument: the
session host types it once the plugin has marked itself
([adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md), "The session host watches such a
run"). The
app chooses the id (`ses_` and 26 characters); `-s` continues it or creates it,
so there is no start/resume split. No model is passed: the TUI has no flag and
keeps the session's last one. `--standalone` keeps the session's environment
away from OpenCode's machine-wide background service.

**The session folder.** `PrepareSession` writes
`<workspace>/sessions/<row>/opencode/` under `prepare.lock` and points
`OPENCODE_CONFIG_DIR` at it: links to the entries of the owner's config folder,
his settings merged into the config, the `watchtower-workbench` MCP server,
the skill folders and our plugin. The merged config (0600) keeps the owner's
provider settings as they are, a literal key included: the key-free rule above
is for calls only. The owner's folder is never written
(`TestOpenCodeSessionConfigNeverWritesThroughALink`). An owner file that cannot
be read gives a notice and the session starts without it, unlike a call, which
fails. Launch notices are printed in the terminal only.

**The ask guard.** OpenCode asks the owner with its `question` tool. The
module's Normalize reads it as `harness.LaunchRowAskTool`, the name the
launch-row ask guard denies (Codex's `request_user_input`), so the workbench's
ask guard mode applies to it (PROJ-13): strict refuses it and names
`ask_owner`, soft lets it through while the owner is in this session, off never
refuses. The plugin turns the denial into the tool's error. The name is enough,
whatever the input holds. When the hook cannot read its row or the database, the
tool runs, as for Codex. In an armed session the owner counts as away, so strict
and soft both refuse; with the mode off, or an unreadable database, the question
opens there and waits for the owner, and the row reads **Needs approval** (see
"Forms"). `TestOpenCodeAskGuard`, `TestOpenCodeQuestionOfAnArmedSession`.

**Permissions.** OpenCode allows what no rule matches. With no `permissions`,
`permission` or `tools` key in any owner file, Watchtower adds `ask` for
`shell`, `edit` and `write`. The same questions go in front of the owner's rules
when some of those are not in a form OpenCode reads, with a notice. No valid
owner rule is changed or overridden
(`TestOpenCodeDefaultAskNeverOverridesOwnerRules`). The prompt is answered in
the terminal. `permission-evaluate` answers only for an armed session.

**The plugin is the signal source.** There are no shell hooks. The plugin runs
`watchtower workbench hook --agent opencode <hook>` for turn state, the tool
guards, permission requests and the stop guard, and appends the session's
durable events to `events.jsonl`. A hook that hangs or fails decides nothing.
The run marks itself (`workbench run-started`, else exit 119) and state writes
order by time; see [adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md), "plugin of
ours". A background subagent keeps the session working while it runs
(`TestOpenCodeIdleWithRunningChildStaysWorking`).

**Forms.** OpenCode's own dialog is a form: the `question` tool, a tool that asks
for a key or a search provider, an MCP server's elicitation, a plugin. Whatever
its kind, it waits for the owner in this terminal, so the plugin counts an open
one like an open permission request, and the row reads **Needs approval**, as
for a dialog of Claude Code (`elicitation_dialog`): lines, Return and Esc of
Watchtower's are held, there is no card, and Watchman neither answers it nor
counts the session as stalled. `form.replied` and `form.cancelled` close it; the
row leaves the state after the last open form or permission. A subagent's form
counts for its parent. An MCP form names the session `global`, so its asker, this
session or a subagent, is not known: the end of no turn closes it, only its own
reply or cancel, or the end of the session. A form after a passed stop guard
brings the row back to waiting; the old turn is not judged again. A hook gets
the form's and the session's ids, never its texts or the answer. If the reply goes by while the event stream is down, the wait ends
with the asker's turn or its next one. For an MCP form open at such a break it is
the session's own turn, as the plugin API of 2.5.1 cannot list `global` forms: a
subagent's form that is in truth still open is then no longer counted. A form
opened in the gap is not seen, and the row does not change. If the turn had
already ended when the reply was lost, that turn's stop guard never runs. A form
with the session's own id opened outside a turn is dropped when a turn starts
(not shown to happen in 2.5.1). A new run starts
without the wait (`TestOpenCodeRelaunchDropsAnOpenForm`). The other cases are in
`plugin_test.ts`. `Elicitation` stays off: no capture proves that every form
reaches the plugin.

**What the guard reads.** `Normalize` gives a call the name and the fields the
hard limits know. The payloads are the captures in `testdata/l1live/`.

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

Everything else is unread, and an armed session has it refused: another tool,
OpenCode's own tools inside `execute` (`opencode_*`, `automation_*`, `browser_*`), a missing,
repeated or non-string field, a path with a control character or outer spaces,
a path in another place of the `machines` flag (`local:/x`, `gpu:~/x`),
a `***` line of a patch that is not known (a context line that starts so: the
refusal says to write it as a `-` and a `+` line), and an MCP call from a plugin of an
older build, which sends no `codemode`. For one of OpenCode's own tools that reads well
(`Event.OwnTool`) the owner's item says that the tool is not allowed, not that it could
not be read. A relative path is joined to the event's
folder and `~/` to the user's home. The input as OpenCode sent it stays in
`Event.RawInput`: a one-time pass is for all of it and its folder, and the owner
and Watchman are shown all of it, with secrets cut out (the owner's card shows the
first 4000 characters and says how many are left). For `shell` the pass is
for the command and the folder it starts in; the owner is shown the command,
Watchman the folder too, and `timeout` and `background` are neither shown nor
part of the pass. `Event.FlatTool` keeps OpenCode's own name of the tool, which an
owner's limit may name too (`question`, `webfetch`).

The code of an `execute` call is not read; each call it makes is checked. A
`fetch` in it fires no hook before a tool, only OpenCode's permission check, so
the plugin's `evaluate` sends it to the guard as `execute.fetch {url, method}`
whatever OpenCode's own answer is. A `GET` is a `WebFetch`; any other method is
refused while armed. The refusal is thrown and the request is not sent. When
the guard hook fails or runs past 5 s the request goes out, as any tool call
does. The plugin knows the `execute` call by its id; set up again in the middle
of one (`session.move`), it knows the question by its `method`.

**A failed turn.** The session's own `session.execution.failed` is Claude
Code's `StopFailure`: the row waits, marked failed, with the error's type name
as the reason (`provider.free-limit` is stored as `free_limit`); the provider's
message and response reach neither the row nor a hook's log (the session's own
`events.jsonl`, mode 0600, holds the whole event, as it holds every other). The stop guard runs first, as on any end,
and sends a turn back at most once, so a hard failure is written when the turn
after the re-prompt fails too (`TestOpenCodeFailedTurnIsSentBackOnce`). A
subagent's failure and an interrupted turn mark nothing
(`TestOpenCodeFailedTurnIsAFailure`). The next started turn clears the failure.
When that start is lost, the turn's end keeps the old failure, as for Claude
Code (a plain `waiting` never clears one), until the next start arrives.

**Events lost.** When the event stream is gone for good the plugin reports
`lost`: the row reads **Working · not watched**, and every line, Return and Esc
of Watchtower's is held until a new run (`TestOpenCodeLostStreamHoldsEveryLine`,
`TestOpenCodeLostStreamHoldsThePhoneLine`). A plugin that did not load leaves
the run with no state.

**Typing.** Return submits, a line feed breaks the line, backspace is exact.
Lines wait until idle: `MidturnInput` without `Elicitation`. The bracketed
paste is assumed; the capture sent raw bytes.

**The workbench brief.** OpenCode has no SessionStart hook. Each start and
resume writes the brief, with the owner's session instructions, to
`workbench-brief.md` (0600) in the session's config folder and names it last in
the config's `instructions`, after the owner's entries. It is a snapshot: its
first line names the workbench tools for the current state. It holds no text
synced from Slack, Jira or Confluence and points to `search_knowledge` for it.
A launch that finds the session running leaves the file as it is. The slow parts
(git, channel counts, folder lookups) share a 2 s budget and are cut when it runs
out; the folder rules are those of the folder the session was placed in.
Captured live (`l1live` B10).

**Workchat.** The feed reads `events.jsonl`, which the plugin stops writing at
64 MiB. When the log has a gap, was truncated or fell behind, it runs
`opencode session export` (15 s and 128 MiB limits, at most once a minute, no
`WATCHTOWER_` variables, so no second plugin writes). The reader writes
neither log nor export and keeps its cache in memory. A failure shows
**Couldn't read OpenCode's transcript** and is retried. Watchtower never opens
OpenCode's database.

**AI title.** `watchtower terminal title` reads the owner's words from the same
log with the feed's own mapping (`eventLog.OwnerText`): only prompts typed in the
TUI, in the row's current conversation. Texts sent through the API, Watchtower's
own lines, subagent chats, tool output and attached files are left out. A prompt
that holds one of Watchtower's or another agent's lines anywhere is left out
whole (`sessionfeed.TypedByOthers`): such a line is pasted beside the owner's
draft. A launch prompt (`-p`) is logged like a typed one, so the first prompt of
a session that another session or an automation started is left out
(`Row.Briefed`); once that parent session or run is deleted its row no longer
says so, and the brief counts. The rule goes by the row, not by what was sent:
when such a session's current conversation got no brief (after Start fresh, a
start without one, a brief that never arrived), the owner's own first prompt is
left out instead, and the title waits for the second. That is the safe side, as
in SDEC-01: an agent's words never name a session as the owner's. The readers of
the other agents do neither check.
It never runs an export. With no log, no owner text yet, an unreadable log or one over
80 MiB there is no title and no error shown. The Desktop asks once the plugin
reported a turn (`TerminalCenter.mayHaveOwnerText`), as for the other agents:
every 2 minutes, and after 5 empty answers in a row not until the owner comes
back to the session or the app restarts. A title the
owner set wins at any moment, and an AI title is written once.

**Analytics.** A conversation is exported once it is idle, ended or replaced,
never inside a transaction, and stored without content (AGENTLOG-09). Cost is
the one OpenCode reports. The daemon and `agents scan` can both import: the row
is compared by revision and a lost race writes nothing
(`TestOpenCodeAnalyticsLostRaceWritesNothing`).

**Coach and tuning.** Instructions are `AGENTS.md`, skills `.opencode/skills`
and `<config>/skills`; destinations `instructions_user|repo:opencode` and
`skill_user|repo:opencode` (COACH-01). Accept writes the owner's folder, never
a session's.

## When something fails

| Case | What happens |
|---|---|
| App crashes, updates or quits with the sessions kept | the session host keeps the agent running and the app attaches to it again |
| Session host closes, the Mac restarts, or **Stop Sessions and Quit** | the agent stops; the next open runs `-s <id>` again |
| Crash between prepare and launch, or half-way through writing files | the next prepare writes them again (temp and rename; the main config file last) |
| Run cannot mark itself (no database, busy too long) | exit 119, no agent; the launcher writes `agent_error` |
| Two launches of one row | the host refuses the second; `prepare.lock` orders the file writes; the plugin file holds no session id |
| Plugin loses the event stream or cannot report it | **Working · not watched**, lines held; the report is retried until stored |
| Covered session, plugin silent for 20 s or its guard lost | the session host stops the agent, then stores `agent_watch_issue = missing` and a journal item (`TestPluginWatch_StopsSilentArmed`, `TestPluginWatch_GuardLost`) |
| A form's reply is lost with the event stream | **Needs approval** until the asker's turn (for an MCP form, the session's own) ends or its next one starts |
| Host closes with a form open | the next run starts without the wait |
| Host or app closes with the first prompt held | it stays on the row and the next start sends it (`TestLaunch_HeldPromptAfterRestart`) |
| The Desktop starts a covered session and the host is older, the prompt cannot be stored, or another run began | nothing starts; a stored prompt stays on the row, a Start fresh is undone, and a row that already runs is attached (Swift `SessionHostHeldPromptTests`) |
| A turn fails and the stop hook records nothing, or its re-prompt fails | the plugin's own `idle` carries the failure (`TestOpenCodeLateFailureLoses`) |
| Session host closes between a failed turn and its write | the failure is lost; the row keeps its last state until the run ends or a relaunch |
| Watchtower dies during a call | the prompt stays in OpenCode's database |
| A finished call | asks OpenCode to delete its session, on best effort; after a normal delete too the text can stay in OpenCode's database files until OpenCode writes over it. We never checkpoint, vacuum or edit that database |
| Restart of Watchtower during a chat | a new OpenCode session, the chat so far sent ahead |
| App or host closes between the first prompt and its title | the log is still there; once the resumed session has reported a turn, the 2-minute poll asks again (5 empty answers pause it until the owner comes back to the session) |
| Analytics import crashes part-way | stored slices keep their cursor; the rest is read next time |

**Writers of shared data.** Session folder: `PrepareSession` under its lock;
`events.jsonl` and `plugin.log`: the plugin only (prepare never touches them).
Call folders: any process, temp and rename, content fixed by the hash. Session
state: the plugin's hooks and the launcher, by time; a lost mark is cleared only
by a new run. A failure (`agent_failed_at`) is written by the same hooks: the one
that started later wins, the next turn and a relaunch clear it, and a hook of an
old run is refused. `llm_calls`: `recordTurn`. Analytics rows: daemon or
`agents scan`, by revision.

## Guards

LLMTRANSPORT-01 and the session scenarios (`TestConformance_opencode`,
`Caps.Unsupported`), HARNESS-03 (`TestHARNESS03_NamesStayInModules`),
AGENTLOG-09 (`TestAGENTLOG09_OpenCodeStoresNoContent`), AGENT-07
(`OPENCODE_SESSION_ID`, `TestAgent07_CLIApproveRefusedUnderAgent`), COACH-01
(`TestCOACH01_HarnessDestinationsArePinned`), WATCHMAN-01/-04
(`TestOpenCodeWatchmanGuardHook`, `TestWatchmanGuard_SidecarArmsOpenCode`,
`TestWatchmanTakesOpenCode`, `TestWatchmanRefusesToArmOpenCodeWithoutPlugin`), PROJ-12/16/23 (the lost-events
tests above).

## Known limits

The declared cells are in `conformance.go`.

- **Calls:** no PDF, web search or Quick Connections; a folder is read only
  through Watchtower's folder tools, without write tools beside it; a spent
  limit is typed, but has no plan numbers; no chat approval gate is wired. An
  automation's turn limit is counted from the steps ACP shows. All tools of one
  message count as one turn as long as OpenCode announces them before the first
  runs, which was seen with a stub provider only; announced one by one, each
  counts as a turn and the run can stop early.
- **A subagent of a gated call** (not wired today) asks for each tool too, but
  works on in the background and asks after the parent's turn too (captured,
  `l1live` A2). `acpkit` refuses a request while no turn runs (read in its code,
  not run against OpenCode).
- **Watchman** takes a session only once its plugin reported, and denies a tool
  the module does not know ("What the guard reads"). Its other limits are in
  [watchman.md](watchman.md).
- **State:** no idle notice; no state call after a tool; subagents have no hooks.
- **Phone:** no permission answer and no Interrupt.
- **The brief** is not refreshed while a session runs, and `instructions` apply to
  the whole OpenCode process: subagents and other conversations opened in the
  same TUI see it too (captured, `l1live` B10). A conversation switched inside the TUI is
  not followed. Work in repositories outside the workbench is not reported.
- **Undo** in the TUI has no handling in the feed.
- **No transcript file** is stored for a session; the feed and the AI title read
  the event log.

## Checked against a live OpenCode (#3621)

Captures of 2.5.1 are in `internal/harness/opencode/testdata/l0` and `l1live`,
each with a `FINDINGS.md`. Most of `l1live` was made with a stub provider on
127.0.0.1, so the shapes are OpenCode's own and the model's words are not.

- **A wildcard `ask` does not ask for everything.** OpenCode runs its own tools
  (`opencode_*`, `automation_*`, `execute` with plain code) without a question
  under it; one of them made a git worktree. A gated call therefore denies all
  and asks for a list (`gatedActions`, `TestOpenCodeL1GateRules`).
- **A rate limit is retried by OpenCode itself** before it answers with an error:
  11 attempts in 82 s, measured with a stub that sent a 1 s `retry-after`. Our
  shorter limits end first, so a rate limit reads as a `timeout` there: for
  example the connection test (45 s, `cmd/ai.go`), the 60 s calls in
  `cmd/targets_ai.go` and the ask guard's check (20 s,
  `cmd/workbench_askguard_stop.go`: the turn then passes unchecked).
- **A tool of an MCP server in a session** runs inside OpenCode's `execute` tool:
  the export and so the analytics name `execute`, not the tool.

Not checked: sign-in with a paid provider, its usage, cost and cache writes, a
provider key in the environment, a local Ollama in a call, the bracketed paste
into the composer.
