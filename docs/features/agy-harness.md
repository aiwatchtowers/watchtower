# Antigravity CLI as a harness

Antigravity CLI (`agy`) is a harness module, `internal/harness/agy`: an LLM provider (`ai.provider: agy`) and a Workbench session agent (kind `agy`). Design: [2026-12-13-agy-harness-design.md](../superpowers/specs/2026-12-13-agy-harness-design.md). The captured facts it relies on are the spec's "Live capture" section and `internal/harness/agy/testdata/l0/` (agy 1.5.30; the terminal captures in `tui-1.6.4/` are 1.6.4). How to add another harness: [adding-a-harness.md](adding-a-harness.md).

## What works

| Area | With Antigravity CLI |
|---|---|
| Background AI (digests, briefing, tracks, …) | yes, `NewGenerator`; no default models, agy uses its own |
| Image descriptions for Knowledge search | yes (`caps.images`) |
| The chat, `ai query`, Inbox Tune | yes, with Watchtower's tools and images, and a folder through Watchtower's folder tools; no PDFs, web search, commands or file edits, claude.ai tools or Quick Connections |
| An automation's `agent()` | yes, `NewAgentClient`, always a background role |
| Workbench session | yes: start, resume, state, ask guard, Workchat feed, analytics |
| Onboarding and Settings | yes: an **AI agent** tile, install and sign-in, path field, **Default Agent** |
| Agent coach and tuning | yes: `AGENTS.md`, `~/.gemini/GEMINI.md`, `.agents/skills` |
| Plan limits | yes (`quota`), from `agy usage --json` |
| Reserve provider | not a default peer (`reserve_peer` empty); only when the owner lists `agy` in `ai.fallback.peers` by hand |
| **Connect with an agent**, Live Slack | no (`connect` none) |
| Watchman | no: `Unguarded`, see Limits |
| Phone | the session, its state and its chat show; a line and **Finish** go in once a turn has ended (`phone_input`), never while agy works (`midturn_input` false); no permission answer, no interrupt |
| Agent bus | a message is typed into the terminal (`native_route` empty); a stopped session is never woken (`wake` false) |

What the module does not support is named, with the reason, in its `Caps().Unsupported` (`conformance.go`).

## Key files

- `module.go`: `Info`, `Caps`, the provider row. `presentation.go`, `setup.go`, `authstatus.go`, `models.go`: texts, install recipes, the binary lookup, the sign-in probe, the model list.
- LLM side: `clients.go`, `llm.go`, `chat.go`, `private_root.go`, `isolation.go`, `tool_guard.go`, `child.go`, `failure.go`, `usage.go`, over `internal/harness/acpkit`.
- Session side: `session.go` (the adapter), `launch.go` (`harness.CLILauncher`), `trust.go`, `workbench_install.go`, `normalize.go`, `toolwindow.go`, `feed*.go`, `analytics.go`, `coach.go`, `plan_usage.go`.
- Host side, neutral: `internal/db/terminal_open_tools.go` (migration 00276), `internal/sessionhost/toolgate.go`, `internal/sessionstart/fresh.go`.

The binary is `agents.agy.path` when that names a file, else the first `agy` in `~/.local/bin`, `/opt/homebrew/bin`, `/usr/local/bin`, then `PATH`; no login shell is asked. The sign-in probe is `agy login --status` with a 5 s limit: exit 0 signed in, 1 signed out, anything else unknown. Its output is thrown away. The model list is `agy models` (20 s limit), which sends no prompt.

## An LLM call

Calls speak ACP (`agy acp`), one process per call. A chat keeps its process between turns, except for a chat that reads a folder. No `authenticate` request is sent.

- **A private root.** Every call (chat, background, the onboarding check) runs on a root of its own, `~/.local/share/watchtower/.agy-home/<random>` (0700, held by a flock), passed with `--gemini-dir`, `--app-data-dir` and `--agent watchtower-text`. So the owner's history, MCP servers and settings stay out. When the root cannot be made, the call fails as `capability`: it is never run on the owner's root, and no other provider takes its place.
- **How long the root lives.** Prompts and answers are on disk while it exists. It is removed when the client drops the process; a chat that keeps its process keeps its root across turns. When that process dies by itself, the root stays until the client drops the agent: the chat's next turn or its Close. A root left by a stopped or killed Watchtower, or by a failed removal, stays until the next agy call sweeps it. See [files-outside-db.md](files-outside-db.md).
- **Tools.** The root's settings deny writes, commands and URL reads, and the agent file removes web search. `tool_guard.go` then allows only Watchtower's own MCP tools, the resource list of our server, and reads of our tools' descriptions and long results. Any other tool call kills the process group and the turn fails. An agy that ignores the agent file has its `search_web` seen only once it runs. There is no `ChatGate`: agy lists resources without asking.
- **Modes.** A batch call runs in `plan`, a chat in `accept-edits`, never in `auto`. The model and `thought_level` are session options. The system prompt goes in front of the request. Images are the only attachment; anything else fails as `capability`.
- **A folder** (`read_folder: folder_tools`). `SetReadFolder` gives the call the folder tools of the `watchtower` server; agy runs in its own empty folder. A server with the database gets `--config` and `--workspace` (`acpkit.ConfigScope`); a file-only call gets `--folder-only` and neither. At the end of the turn it must still live (`acpkit.ToolServerAlive`), else the turn fails. Tests: `TestAgyFolder_Profile`, `TestAgyFolder_ToolsMustLiveToTheEnd`, `TestAgyFolder_GuardPassesOnlyOurTools`.
- **Turn cap** (`turn_cap: counted`, AUTO-08): an `agent()` call over its cap fails as `budget` ("stopped after %d model turns"), counted from agy's `usage_update` messages. Tests: `TestAgyMaxTurns`, `TestAgyMaxTurns_KeptSession`, `TestAgyMaxTurns_RefusalIsNoBudget`, `TestAgyMaxTurns_CancelIsNoBudget`.
- **An empty answer is an error** (`invalid_output`). The exception is a streamed chat turn with tool events: with no text it still succeeds.

## A session

`agy --mode accept-edits`, plus `-i <launch prompt>` on a start that has one and `-r <id>` on a resume. Every launch passes `--mode accept-edits`, because the default agent mode of 1.6.4 is `auto`. No `--model` and no `--effort` are passed. The launch command is the one OpenCode uses (`sessionagent.FlagLaunchCommand`), which adds one space after the prompt; agy 1.6.4 submits a prompt with and without it, one that ends in `@file` or is a lone `/word` included.

**Two files in the bench folder** (`workbench_install.go`): `.agents/hooks.json` and `.agents/mcp_config.json`. agy takes no per-run flag for hooks or MCP servers, and nothing user-level is installed.

- Our entry is merged in under the name `watchtower-workbench`; the owner's entries stay. A malformed file is left alone and nothing is written. A symlink that leaves the folder is refused. Skills go to `.agents/skills`, and the files the install created are listed in `.git/info/exclude`. A tracked file is not listed, nor one whose line would hide an untracked file with the owner's entries in another worktree.
- Each hook command starts with `[ -z "$WATCHTOWER_TERMINAL_SESSION_ID" ] ||` and ends with `|| true`: an `agy` started outside Watchtower does nothing with them.
- The MCP entry carries **no `--config`**. Hooks and server read `WATCHTOWER_CONFIG_PATH`, which the session's environment gives to the agent and all it starts (`Spec.WithConfigFile` in `internal/sessionstart/launch.go`; golden `mcp_stdio_child`), as Claude Code's do.
- **A new workbench** gets the files too: Desktop's create flow runs the `repair_argv` of every installed agent whose part is not set up (`setUpOtherPartsAfterCreate`), after the primary agent's install and Codex's step. A failure is kept under the agent's id and does not stop the others. The whole flow holds the folder's install lock (`isInstalling`), so Repair and Re-run Setup wait for it; after the app closed midway Re-run Setup finishes the folder.
- **Which agent runs the setup session.** The setup session takes the default agent only when its step did not fail and its part is `ready` (`AgentPart.canRunSetup`): `.agents/skills` is shared with Codex, so a skill there says nothing about either one's own step. A failed Codex step excludes Codex the same way.
- Removal takes only our entries, and leaves a folder whose MCP entry names another workbench.

| agy hook | Runs |
|---|---|
| `SessionStart`, `PreInvocation` | `workbench hook --agent agy` session state, then the workbench brief when this run has none yet; 10 s limit |
| `PreToolUse`, `PostToolUse`, `PostInvocation` | `workbench hook --agent agy` session state, 5 s limit; none decides on a tool call |
| `Stop` | the ask guard and session state, 30 s limit |

**The conversation id** is agy's own. It and the transcript path come from the root `SessionStart` and from every `PreInvocation`. `-r <id>` runs no `SessionStart`: the first hook of a resumed run is `PreInvocation`. An unknown id silently opens an empty conversation.

**The workbench brief** (`cmd/workbench_hook_brief.go`) is the text Claude Code gets from its SessionStart hook: the board, new comments, the folder list, the owner's session instructions. It is not the launch prompt (`-i`). The hook records the session state first, then prints `{"injectSteps":[{"systemMessage":{"systemMessage":"<text>"}}]}` (`harness.BriefInjector`, the module's `InjectBrief`); `{}` injects nothing. agy drops the whole output when it holds a key it does not know.

- **Once per run.** It comes at `SessionStart` of a new conversation, also one the owner starts inside the run, and at the first `PreInvocation` of a resumed run. A subagent's hook gets none, nor does an agy that is no row of Watchtower's.
- **The claim.** `PreInvocation` fires before every model call, so the row keeps which run and conversation have the brief (`agent_turns` `$.brief`, `internal/db/run_brief.go`). The run is a hash of `WATCHTOWER_RUN_TOKEN`, new for each process the host starts. The run mark `since` cannot tell: `-r` of the same conversation does not renew it. The brief is loaded first, then claimed in one UPDATE, then printed. Of two hooks at once one wins the UPDATE; the other prints `{}`.
- **The brief cannot be loaded:** the hook sends the "unavailable" line the other agents get.
- **The hook dies.** Before the claim: the conversation's next `PreInvocation` brings the brief. Between the claim and the print: the brief is lost for that run.
- **The debt.** `SessionStart` notes that a brief is owed (`agent_turns` `$.brief_owed`) in the same write that moves the row. A claim pays it, a new run drops it, and an old conversation opened in the picker has none. If that write itself fails, the next `PreInvocation` moves the row as the picker does, and the conversation has no brief until the next run.
- **Time.** The hook counts one deadline from its start: after 5 s the brief goes out with what is read, after 7 s as the "unavailable" line, both below agy's 10 s limit. The claim after it opens the database without migrating and waits at most 1 s for a lock at a time.
- **Restart,** also after a crash of the host, is a new run and gets a brief. Without a run token only `SessionStart` brings it.
- **In the chat** it is the brief entry, not a line of the owner's; what another hook injects is not shown (`feedmap.go`). Analytics counts neither as an owner turn.

**State.** `PreInvocation` with `invocationNum` 0 is the owner's prompt. `Stop` is idle, or failed when it names an error; with `fullyIdle` false the session stays working. Only the failure's type is kept, not its text. A subagent's events (`conversationId` not equal to `rootConversationId`) change only its tool calls. When `Stop` fires the transcript already holds the whole final answer; a turn ending in an error was not probed. `/compact` appends a `CHECKPOINT` step and `Stop` fires after it.

**Folder trust** (`trust.go`). agy asks once per exact path, so before a start the main folder's trust is copied to its worktree in `~/.gemini/antigravity-cli/settings.json` (`trustedWorkspaces`), with our own record in `agy-trust.json`. It never stops a start, and `CleanupFiles` takes copied entries back when the worktree or the main folder's trust is gone.

## The home and the recorded home

The home is `~/.gemini/antigravity-cli`. The feed reads the transcript at the path the hooks stored, when it is an absolute path to a regular file with the conversation id as one of its components (nothing checks that it is under the home), else the one the module locates in the home. Analytics finds the file by the conversation id and does not follow the stored path. Both only read it.

## Start or resume

A resume first looks at the stored transcript (`internal/sessionstart/fresh.go`). When there is no stored conversation or its file is gone, the session starts fresh and says so, since `-r` with an unknown id would open an empty conversation without a word. Tests: `TestAgyResumeMissingTranscriptStartsFresh`, `TestAgyResumeWithoutIDStartsFresh`, `TestAgyRunMovesToTheNewConversation`.

**Before the first hook** of a run nothing is submitted, and the row says "May be waiting in the terminal". agy can be waiting at its folder trust question or its first-run wizard, and reports neither. A resumed session holds lines the same way until the owner submits a prompt in it on the Mac. Tests: `TestAgyNothingSubmittedBeforeFirstHook`, `TestAgyResumedHoldsUntilFirstPrompt`, `TestAgyResumedHeldLineExpires`, `TestAgyResumedHoldSurvivesRestart`.

## A line from the phone or another session

agy reports no permission prompt. So an open tool call (`PreToolUse` with no `PostToolUse` yet, a subagent's too) **holds the Return**: the line is pasted and goes when no call is open. The open calls are in `terminal_sessions.agent_open_tools`.

- No `PostToolUse` comes for a denied, declined or interrupted call. A `PostToolUse` closes only its own step. That conversation's next `SessionStart`, `PreInvocation`, `PostInvocation` or `Stop` closes what is left. A dead subagent sends none, so its call closes only with the parent's `fullyIdle` `Stop` or the end of the program.
- Approving one of two parallel calls leaves the other's prompt open; declining one ends the turn.
- An interrupted or declined turn sends no hook. The session host reads it from the transcript.

Tests: `TestAgySubagentToolHoldsReturn`, `TestAgyParallelToolCalls`, `TestAgyToolWindowClosedByStop`, `TestAgyToolWindowClosedByInterrupt`, `TestAgyToolWindowClosedByExit`, `TestAgyToolWindowClosedByTheNextPrompt`, `TestProj12_AgyAnswerHeldWhileToolOpen`. The composer: CR submits, `0x0A` is a new line, backspace removes exactly (`TestAgyComposerProfile`).

## Usage

- **LLM ledger:** one `llm_calls` row per sent turn, also a failed or cancelled one, with agy's token counts; a turn without them is estimated, and one that agy could not run has zero tokens. agy reports no cost.
- **Plan limits:** `agy usage --json` on the owner's root, 10 s limit. See [claude-plan-limits.md](claude-plan-limits.md).
- **Session analytics:** from the transcript of the session's own row. Its limits are in [agent-analytics.md](agent-analytics.md).
- **Workchat feed:** limits in [session-chat-feed-pulled.md](session-chat-feed-pulled.md). A chat already open keeps its old text when a line far back is rewritten in place, until it is reopened (the cursor checks only the last 4 KB).

## When something fails

| What | Result |
|---|---|
| No `agy` | "Antigravity CLI was not found — install it or set agents.agy.path in Watchtower's config, then try again." |
| A call while signed out | "Sign in to Antigravity CLI: run agy login in a terminal" |
| An account with no plan | "This Google account has no Antigravity plan. Sign in with an account that has one, or pick another agent" (not captured, matched by wording only) |
| No private root | `capability` (`isolation_unavailable`); nothing runs |
| agy crashes | `transport_crashed` |
| A quota refusal | `quota`, with no reset time. Its sentences are not verified against a real exhausted account |
| A plan-limits read | a code only (`failed`, `format`, `timeout`, `cli_missing`); signed out reads as `failed` |
| A transcript the reader does not know | a notice in the chat ("This Antigravity writes a chat format Watchtower does not know") |

## Limits

- **No new brief after `/compact`** or after a move to another old conversation inside one run. `PrepareInput.Brief` is not used: the hook brings the brief.
- A folder set up before the brief existed has the old 5 s limit on two hooks until it is set up again; `integrate status` does not report that.
- **No Watchman.** A hook that crashes or times out fails open in agy, so Watchman neither takes nor starts an agy session (`TestWatchmanTakesNoAgySession`, `TestWatchmanStartsNoAgySession`).
- **No permission state** and no permission answer from the phone. No wake.
- A nested `agy -p` in the session's folder can move the row to its conversation (accepted in v1).
- **On This Mac Only:** agy never gets ticked data (`providers.TakesTicked`).
- Gemini CLI reads the same `~/.gemini/GEMINI.md`: a coach edit of it reaches both. `~/.gemini/config/skills` is read, not written, in v1. A repository's `GEMINI.md` is read, never written.
- Hooks are per folder: a folder set up before agy was installed needs integrating again.

## Checked against the real CLI, and not

The spec's "Live capture" section and `testdata/l0/` hold the captures.

- **1.5.30:** the ACP handshake and a turn with MCP tools, a stdio MCP server as a child, the signed-in and signed-out answers, `agy models`, `agy usage --json`, the transcript form.
- **1.6.4** (`tui-1.6.4/`): the hook payloads, the `Stop` continuation, folder trust, composer keys, transcripts of tool calls, interrupts and subagents, `/compact`, and text injected by a hook (in the spec, no fixture).

**Not captured:** a hook answering `ask`, a model error in `Stop`, a subagent's permission prompt, the end of a subagent, an exhausted quota, an account with no plan, automatic compaction.
