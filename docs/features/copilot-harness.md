# GitHub Copilot

GitHub Copilot CLI (`copilot`) is a harness module, `internal/harness/copilot`: an LLM provider (`ai.provider: copilot`) and a Workbench session agent (kind `copilot`), like Claude Code and Codex. Design: [2026-12-13-copilot-harness-design.md](../superpowers/specs/2026-12-13-copilot-harness-design.md). How to add another one: [adding-a-harness.md](adding-a-harness.md). User view: [copilot.md](../guide/features/workbench/copilot.md).

## What works

| Area | With Copilot |
|---|---|
| Background AI (digests, briefing, tracks, …) | yes, `NewGenerator`; default model `auto` for both tiers |
| Image descriptions for Knowledge search | yes (`caps.images`) |
| The chat, `ai query`, Inbox Tune | yes, with Watchtower's tools and images, and a folder through Watchtower's folder tools; no PDFs, web search, commands or file edits, claude.ai tools or Quick Connections |
| An automation's `agent()` | yes, `NewAgentClient`, always a background role |
| Workbench session | yes: start, resume, state, ask guard, titles, Workchat feed, analytics, Watchman's guard hook |
| Onboarding and Settings | yes: the third **AI agent** tile, install and sign-in panel, path field, **Default Agent**. It is never preselected over a ready Claude or Codex |
| Agent coach and tuning | yes: `.github/copilot-instructions.md`, `AGENTS.md`, Copilot's skill folders |
| Reserve provider, plan limits, **Connect with an agent**, Live Slack | no (`reserve_peer` empty, `quota` false, `connect` none) |
| Phone | the session, its state and its chat show; a line and **Finish** go in once a turn has ended (`phone_input`), never while Copilot works (`midturn_input`, `elicitation` false); no permission answer, no interrupt (`permission_wait`, `elicitation` false) |
| Agent bus | a message is typed into the terminal (`native_route` empty); a stopped session is never woken (`wake` false) |

What the module does not support is named, with the reason, in its `Caps().Unsupported`; the conformance suite fails when a named cell starts to pass.

## Key files

- `module.go`: `Info`, `Caps`, the provider row. `presentation.go`, `setup.go`, `resolve.go`, `authstatus.go`: texts, install recipes, the binary lookup, the sign-in probe.
- LLM side: `clients.go` (`llmclient.Builder`), `llm.go`, `private_home.go`, `isolation.go`, `tool_watch.go`, `failure.go`, `usage.go`, over the shared ACP client `internal/harness/acpkit`.
- Session side: `session.go` (the adapter), `launch.go` and `cli_launch.go` (`harness.CLILauncher`), `mcp_config.go`, `hooks_file.go` (`harness.UserHooks`), `home.go` (`harness.LaunchHomes`), `feed_events.go`, `feed_turn.go`, `analytics.go`, `coach.go`.
- Host side, neutral: `internal/sessionstart` (`planLaunch`, `forSession`, `resumes`), `cmd/workbench_hook_foreign.go`, `db.TerminalRanSQL`; on the Desktop `TerminalCenter.mode`, `AgentRow.perSessionLaunch`, `SessionStateTranscript`.

The binary is `agents.copilot.path` when that names a file (a file that cannot run counts as not found), else the first `copilot` on the wide search path, the login shell's `PATH` included. The sign-in probe is `copilot sessions list --remote --json` with a 10 s limit: exit 0 is signed in and anything else is **unknown**, never "signed out". Its output is thrown away.

## An LLM call

Every call, a chat turn included, is one new `copilot --acp` process. No Copilot session is resumed: the chat sends its own history.

- **Isolation.** The call gets a Copilot home of its own, `<workspace>/harness/copilot-home/<random>` (0700, held by a flock, removed at the end), so the owner's MCP servers, hooks and saved approvals stay out and no prompt stays on disk. When that home cannot be made, or would touch the owner's, the call fails with `isolation_unavailable`. See [files-outside-db.md](files-outside-db.md).
- **Tools.** Only our MCP server, under a random name (`watchtower_<hex>`), is available; built-in MCP servers, `shell` and `write` are off. A permission request is refused and the turn fails (`tool_refused`). A call whose MCP server never did the handshake fails (`tools_not_started`), so Copilot cannot answer without our tools unnoticed.
- **A folder** (`read_folder: folder_tools`). `SetReadFolder` gives the call one server, `watchtower mcp --read-folder`, instead of the ordinary one: the three folder tools and, with a database, Watchtower's read-only tools. Copilot does not run in the folder. Limits: [adding-a-harness.md](adding-a-harness.md), "Reading a folder". Tests: `internal/harness/copilot/folder_test.go`.
- **The folder's server must live to the end.** At the end of the turn, before Copilot is closed, the server must still live (`acpkit.ToolServerAlive`); otherwise the turn fails as `transport` ("Watchtower's tools did not start in Copilot", "Watchtower's tools stopped during the answer").
- **Turn cap** (`turn_cap: counted`, AUTO-08), for an `agent()` call only. A call that begins model response 13 fails as `budget` ("stopped after 12 model turns"): its prompt is cancelled, Copilot has 2 s to answer with its tokens, then its process group ends. Without that answer the ledger row is an estimate that leaves out the tool turns. A permission refused before the cap stays the reason of the failure.
- **How the turns are counted.** Copilot has no flag for a cap, so `acpkit.TurnLimit` counts. Copilot sends one `usage_update` before each model response, so several tools of one response are one turn. This matched its own event log in live turns of 1.0.126 and 1.0.129. A version that sends none is counted from the stream, with the limits of OpenCode's cap ([model-provider-registry.md](model-provider-registry.md)).
- **Tests of the cap:** `TestCopilotMaxTurns` with its `_KeepsTheTokens`, `_RefusalIsNoBudget` and `_CancelIsNoBudget`, `TestTurnLimit_Markers`, and the conformance suite's `turn-cap-*` cells.
- **An empty answer is an error**, and so is a crash (`transport_crashed`).
- **Interrupt** ends the process with its group (`kill_turn`); the next turn starts a new one.

## A session

`copilot --session-id <id>` or `--resume <id>`, with `--additional-mcp-config @<file>` and `--allow-tool watchtower-workbench`, in a login shell. The app chooses the id. `workbench launch-args --agent copilot --session <id> --row <n>` makes the flags right before each start and resume, for Go and the Desktop.

**The MCP file** is `<workspace>/harness/launch/copilot-mcp-<session id>.json`: the entry `watchtower-workbench`, which runs `watchtower mcp --workbench N --agent copilot`. It holds the row id and the recorded home, no token and no prompt. If it cannot be written, the start is refused. Cleanup removes the files of sessions that no row names.

**The hook file** is `<home>/hooks/watchtower.json`, one user-level file for all folders and workspaces. Each start checks it and writes it when it is missing or an older shape of ours; there is no per-folder setup and no trust step.

| Copilot hook | Runs |
|---|---|
| `sessionStart` | the brief |
| `userPromptSubmitted`, `PermissionRequest`, `Notification`, `postToolUse` | session state |
| `preToolUse` | Watchman's guard, answered with Copilot's own deny JSON |
| `agentStop` | the Stop checks (ask guard), session state and the transcript path |

- Each command ends with `|| true` and has a 10 s limit, so a broken Watchtower never blocks Copilot. Outside a Watchtower terminal the hooks do nothing.
- A file of that name Watchtower did not write is never changed: the start goes on, and its notice says "Watchtower's Copilot hooks are not installed, so the board will not follow this session: …".
- `integrate user-setup --agent copilot [--remove]` repairs or removes the file by hand.
- **Claude's hooks.** In a trusted folder Copilot also runs the Claude Code hooks of `.claude/settings.json`. The launch sets `WATCHTOWER_FOREIGN_HOOK_ROW` to its row id, and the Claude Code and Codex hook handlers do nothing for that row; otherwise each event would count twice.

**The folder.** Watchtower installs nothing in it for Copilot, which reads the folder's `.claude/skills`, `CLAUDE.md` and `AGENTS.md` itself.

**Interrupts** have no hook. The session host and the app's prober read the `abort` line of the event log and set the row to `waiting`. **The feed** reads `session-state/<id>/events.jsonl`, never writes it, and shows a notice for an unsupported format.

## The home and the recorded home

A launch decides Copilot's home once: `COPILOT_HOME` of the process (ignored inside a Watchtower session), else the login shell's (5 s limit), else `~/.copilot`. A chosen or recorded home is pinned with `COPILOT_HOME` in the launch.

The home goes into the session's MCP file as `WATCHTOWER_COPILOT_HOME`, only when it is certain. That is the **recorded home**: later launches, the feed, analytics, the title and Watchman's arming look there, also after the owner changes `COPILOT_HOME`. The name is our own because a child session would take `COPILOT_HOME` for the owner's choice.

One thing moves a session to another home: its events file is found there. The newly chosen home is looked in first, then the recorded one. Then, when the owner chose no home, come the login shell's home and `~/.copilot`. Found in none, the recorded one stays (`sessionHome`, `TestCopilotRecordRules`). The [plan](../superpowers/plans/2026-12-14-copilot-harness.md) has the full table of starts and resumes (Task C8).

A launch creates only an unpinned `~/.copilot`. Any other missing home stays missing, because it can be a disk that is not mounted.

## Start or resume

Copilot makes the folder `session-state/<id>` at startup, before any prompt. So the folder is no proof of a conversation; its `events.jsonl` is. The launch resumes unless `never_ran` is true, and that needs both:

1. the row knows no run of this conversation: no run's mark (`agent_turns.since`) and no stored transcript path (`db.TerminalRanSQL`);
2. no home that could be asked has the session's `events.jsonl`. A home that could not be read counts as "may have it".

| Row | Disk | Start |
|---|---|---|
| knows a run, or cannot be read | anything | `--resume` |
| knows no run | the events file is there, or a home could not be read | `--resume` |
| knows no run | nowhere | `--session-id`, a new conversation |

**Notices.** In the last case a notice, from the session's second launch on, says "Watchtower could not check for an earlier Copilot conversation of this session: …" when the expected home is missing, is a dead link or is not known.

Every launch removes all copies of this sentence and of the hooks one ("Watchtower's Copilot hooks are not installed …") from the start notice, then adds the ones that hold now. A sentence's head without its ending is kept as someone else's text, also before a whole sentence.

A resume that Copilot refuses ends with its own error, and the app offers **Start fresh**. Go decides in `sessionstart.resumes`, the Desktop in `TerminalCenter.mode`.

`sessionStart` comes with the first prompt and sets the mark. `agentStop` is the first hook with a transcript path, so the Stop hook stores it (`harness.StopTranscriptReporter`).

## A line from the phone or another session

A Copilot session started or resumed with no prompt holds every phone line and every message from another session until its first turn ends. That first prompt has to be typed on the Mac: nothing sent from outside can start it. A start with a prompt of its own (**Work on It**) needs no typing; lines go once that turn ends.

The hub (phone lines) and the daemon (messages) decide by the row's state (`sessionline.Gate`, PROJ-16, PROJ-23):

| The row | The line |
|---|---|
| started, no prompt yet (a resumed session too) | held, `agent_busy`: no hook reported in this run. Copilot refuses an Enter during its start-up and keeps the text, so nothing is typed |
| only the run mark | held, `agent_busy`: the mark comes with the first prompt, so a turn is starting |
| Working, also after an Esc that no hook reports | held, `agent_busy`, until the next hook |
| Needs approval | held, `needs_approval` |
| a turn ended | typed and submitted |

- A held line goes once, after the turn ends. The phone can cancel its line.
- A line or a message held by a live run expires after 24 h. For a message queued before that run, the 24 h count from the start of the run. A message to a stopped session waits for its next run up to 7 days (PROJ-23).
- If a turn or a dialog starts after the state was read, just before the paste or between the paste and the Return, the Return is withheld (`sessionline.MayReturn`) and the text stays in the prompt, never pasted again. The phone then says to press Return on the tower. A message settles as `typed_not_submitted`, and its sender is told that it was typed and not submitted.
- The mark and the Return rules go by `midturn_input`, so Claude and Codex are not touched.

**The chat field on the Mac and Watchman's lines** follow the same two rules in the app (`SessionControl.lineCheck` and `mayReturn`): the mark alone holds a line, and a turn or a dialog that starts before the Return leaves the text in the prompt, not reported as sent. The queued bubble says why a line waits:

- No turn yet (`LineHold.noTurnYet`): "Waiting: sends after a turn ends. Start one in the terminal". So the first prompt goes in the terminal, not in the chat field or from the phone.
- The session's start notice says that the hooks did not go in, so no hook will report (`LineHold.hooksMissing`, read from `terminal_sessions.start_notice`, so also after an app restart): "Cannot send: the agent's hooks are missing, so Watchtower cannot see when it is free. Type in the terminal". The line is never typed, and Cancel gives its text back.
- Later: the usual "Queued · sends when the agent stops".

The app keeps its held lines in memory only: they are lost when it restarts.

**An ask's answer and a review line** do not use this gate. They follow PROJ-12 (`askanswer`, `SessionLineDelivery.swift`), which submits into a working session too. Copilot takes such a line once and steers the current turn with it (one live run, Copilot 1.0.129, the line sent while a shell command ran):

- The line leaves the composer and shows as `[pending]`. `userPromptSubmitted` then fires for it inside the turn, `events.jsonl` has one `user.message` with `delivery: steering`, and one `agentStop` ends the turn. By our hook mapping the row stays Working throughout.
- A foreground shell command that is running moves to the background and goes on.
- The model may then answer only the new line: in the run it left out the answer the first prompt had asked for.

At Needs approval the line is held, as PROJ-12 says. A tool allowed by a flag or a rule fires `PermissionRequest` with no dialog too, so the row can show Needs approval until that tool ends, and an ask's answer waits that long.

**`midturn_input` is still false.** One run is thin evidence, and the mark and Return rules above guard a moment that was not observed. Their worst case is a line that waits, or text left visible in the prompt; neither rule drops a line. The value alone would not let a phone line into a working session: that needs `elicitation` too.

Not observed: a line sent during a text-only answer, during an MCP call or at the very end of a turn; a Return between `sessionStart` and the first `userPromptSubmitted`; a Return at a real permission dialog or an MCP form; Esc or Ctrl+C while the line is still pending.

## Usage

- **LLM calls** go into `llm_calls` with the tokens Copilot reports, or an estimate by length when it reports none. There is no price: the cost is empty.
- **Sessions** are imported from `events.jsonl` into `agentlog.db`. Copilot's own unit, `reported_nano_aiu`, is kept in nano-units per session and shown as **AI credits** (10^9 nano-units is one credit). It is never summed, never priced and never turned into USD.
- Tokens the log does not carry are said to be missing ("tokens not reported by Copilot"), not counted as zero.
- There is no reader of Copilot's plan limits.

## When something fails

| What fails | What happens |
|---|---|
| The CLI is missing | a session is refused with "GitHub Copilot CLI was not found. …"; a call fails as not installed |
| Not signed in | the call fails as `auth`. The text names a token variable (`COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`) when one is set, never its value |
| Allowance used up | `rate_limit` with no reset time; no switch to a reserve provider |
| Watchtower is killed during a call | the next Copilot call of the workspace removes the leftover home |
| Hooks do not go in | the session runs, the start notice says why, and the next start tries again |
| The login shell hangs or fails | nothing is pinned or recorded and `~/.copilot` is used |
| Two starts write the hook file | the file is published with a hard link, so another tool's file that appears meanwhile wins |
| Claude's and Copilot's hooks both fire | only the Copilot handlers write the row |
| A late Stop of an older conversation | writes nothing: a write needs the row to run that session id |

## Limits

- **Hooks that are in place but do not run** cannot be told from a session with no turn yet: the queued bubble keeps asking for a first turn.
- **A session whose hooks never ran** has no mark and no path. If its home is then gone, it starts anew with the same id, with the notice above, shown once and gone at the next clean launch. If the home was made again empty, it starts anew with no notice.
- **An interruption in the first turn** is not seen until the next hook: the watch has no transcript path yet. The row stays Working or Needs approval, and a line from the phone waits.
- **A mistyped `COPILOT_HOME`** is recorded and stays that session's home after the variable is fixed, until **Start fresh**, which the app offers only after a failed resume; else a new session is the way out.
- **A failed resume makes a folder.** `--resume` in a missing home makes Copilot create that home, which can get in the way of a disk that is not mounted.
- **The first session in a chosen home that does not exist yet** runs without hooks: Watchtower does not create the home, Copilot does, and the next start puts the hooks in.
- **A session stopped between its first `sessionStart` and its events file** has a mark and nothing to resume: Copilot's error, then **Start fresh**.
- **Permission state.** A call that the owner's own allow rules let through sends the same `PermissionRequest` as a real dialog, so the row says "Needs approval" until the tool ends. Calls to our own MCP server are left out.
- **Commits.** Watchman's history knows an agent's commit by Copilot's co-author trailer. With `include_coauthor` off, the commit is taken for the owner's.
- **Managed Macs.** The "Needs Claude, Codex, OpenCode or GitHub Copilot" texts list every provider with tools, so they can name one that the organization's policy blocks.
- No turn failure is read from a session, and there is no idle notice, live subagent view or context measurement.

## Checked live, and not

With Copilot CLI 1.0.129, in a session started by hand from Watchtower's launch flags: a start with `--session-id` and the MCP file, also over a folder left without `events.jsonl`; `--resume` after a real turn; the refusal of `--resume` with no events file; what a missing home gets; that `sessionStart` waits for the first prompt; the payloads of `sessionStart`, `agentStop` and the tool hooks; that `COPILOT_MCP_TOOL_CACHE=false` leaves no cache file; that AI units reach the report.

Not checked live:

- a line or **Finish** from the phone, or a message from another session, to a real Copilot session: only tests with a stand-in terminal cover it. Input while a turn runs was seen in the one run described above, not through Watchtower's own delivery;
- a session started from the Desktop app;
- a real permission dialog, Esc and the `Notification` hook through Watchtower (the module's recordings of a dialog and a notification come from an older CLI, 1.0.125, run by hand);
- the launch form with a first prompt (`--interactive`);
- the texts of a signed-out CLI and of a used-up allowance: the patterns in `failure.go` are not confirmed by a recording of a real one.
