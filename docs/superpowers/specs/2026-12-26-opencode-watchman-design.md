# Watchman for OpenCode sessions

**Target:** #3542 (group #3013, umbrella #2850). **Date:** 2026-12-26.
**Builds on:** [OpenCode harness design](2026-12-13-opencode-harness-design.md), [docs/features/watchman.md](../../features/watchman.md), contracts WATCHMAN-01, -04, -05 in [docs/inventory/watchman.md](../../inventory/watchman.md).
**Mockup:** none. No new screen: two existing text places get a new sentence (§3) and one button appears that Claude Code and Codex sessions already have.

## Problem

An OpenCode session cannot be handed to Watchman today (`Caps.Unguarded`). Two things are missing:

1. The guard reads only OpenCode's `shell` tool. In an armed session it would refuse every read, edit and MCP call as unreadable.
2. The guard runs inside a plugin that OpenCode loads. If the plugin does not load, nothing checks the calls. Today this is looked at only when the owner hands a session over, not when a session starts under a target that is already handed over.

**Goal:** an OpenCode session handed to Watchman reads, edits and calls MCP tools within the hard limits, and never works for long without the limits check unnoticed.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | OpenCode must work across Watchtower, not only in the workbench. | comment #1455 on #2850 |
| D2 | This work does not hold the umbrella PR. | conversation |
| D3 | The real `opencode` runs only isolated, signed out, with invented prompts and a free model or a local stub. | ask #3097 |

**Proposed here; approving this spec confirms them:**

| # | Proposal | Why |
|---|---|---|
| P1 | An armed session whose plugin stays silent is **stopped**, with the reason shown. The alternative is a warning while it goes on working. | Without the plugin no limit holds: a push to `main` would go through. A stopped session is restarted with one click. |
| P2 | `git branch -D x` in an armed session is refused and parked for the owner when the shared branches cannot be read. This is what WATCHMAN-01 says and what the guard does now. The later permission question gives no opinion, so it falls to the owner too. Nothing changes; a test pins it. | The S2 review saw a possible conflict in `deniedAnywhere`. That function is gone. |
| P3 | A guard hook that crashes or runs past 5 s lets the call run, as for Claude Code and Codex. | One rule for all agents. Changing it is a separate decision for all three. |
| P4 | OpenCode tools whose input was never captured stay refused in an armed session. The agent is told to use another tool. | Safe by default. Task 1 captures the common ones first. |

## 1. Reading every tool call

`opencode.Normalize` turns a call into the names the limits already know. The limits themselves do not learn OpenCode's words, except its settings files (below).

| OpenCode `tool.before` | Read as | Notes |
|---|---|---|
| `shell` | `Bash` | as today |
| `read {path}` | `Read {file_path}` | |
| `write {path, content}` | `Write {file_path, content}` | |
| `edit {path, oldString, newString}` | `Edit {file_path, old_string, new_string}` | |
| `glob`, `grep` `{pattern, path?}` | `Glob`, `Grep` | no `path` = the session's folder; accepted after Task 1 confirms the input |
| `webfetch {url}`, `websearch {query}` | `WebFetch`, `WebSearch` | no hard limit reads them today |
| `question {questions}` | the ask guard's question tool | §2 |
| `subagent {agent, description, prompt}` | `Task` | the child's own calls pass the same guard: one plugin serves every session of the process |
| `skill {id}` | `Skill` | after Task 1 |
| `<server>_<tool>`, `codemode: true` | `mcp__<server>__<tool>` | see below |
| `watchtower-workbench_<tool>`, `codemode: false` | `mcp__watchtower-workbench__<tool>` | our own server also works when the owner turned `execute` off |
| `execute {code}` | its own name, passes | see below |
| anything else | unread, refused while armed | P4 |

A relative `path` is resolved against the event's folder, never the hook process's. A missing, empty or non-string field, and a duplicate key, leave the call unread.

**Server and tool name.** OpenCode joins them with `_`, and both may contain `_`. The split is after the first part that names a tracker server (the list the limits already have), else at the first `_`. So `my_linear_save_issue` is a tracker write, as `mcp__my_linear__save_issue` is for Claude Code. Rows that match a tool by its ending (Slack, Jira, mail) do not depend on the split.

**`execute`.** Its code calls MCP tools, and each of them has its own `tool.before`, which is checked. Two things in the code may not be: `fetch(…)` can post anywhere, and `tools.opencode.*` / `tools.automation.*` act without asking (#3621). Code that names `fetch`, `tools.opencode`, `tools.automation`, or takes a member of `tools` by a computed name is sent back: "use `webfetch`, `shell` or the tool by name". Task 1 finds out whether OpenCode's own tools fire an inner `tool.before`; if they do, that call is what refuses them and the word check stays as a second line. The check reads words, not JavaScript: code written to hide a name gets past it, as a script file run by `shell` does today.

**The plugin** adds `codemode` to the payload it sends. A plugin of an older build sends none, so its MCP calls are refused while armed. That is the safe side.

**Standing grant.** `matchStandingGrant` learns OpenCode's settings: `opencode.json`, `opencode.jsonc` in any folder, and everything in `.opencode/` and in `opencode` under the user's config folder. A write there is the owner's, as `.claude/settings.json` is. This adds a refusal for Claude Code and Codex sessions that edit those files too. It strengthens WATCHMAN-01 and relaxes nothing.

**Permission question.** `permissionCall` stays as it is: a shell question with one command gets an opinion, everything else is asked of the owner. The guard has already seen the call by then.

## 2. The ask guard knows `question`

OpenCode sends hooks by launch row, as Codex does. The module maps `question` to the tool name the launch-row ask guard accepts (`codexAskGuardTool` becomes a name both modules share). Modes, presence and the reason text are unchanged: strict refuses it and points at `ask_owner`; soft lets it through when the owner is here; off never refuses.

The plugin already runs both hooks in parallel for each call. If either refuses, the call is refused, and the first reason is shown.

## 3. A silent plugin after the start

### The mark

The plugin's sign of life moves from `agent_cwd_at` to its own column, `terminal_sessions.hook_plugin_at` (migration 00266, `TEXT`, null = not heard in this run). `agent_cwd_at` goes back to one meaning: when the working folder was last heard.

| Writer of `hook_plugin_at` | When | Value |
|---|---|---|
| `StartHookPluginRun` | the run marks itself, before OpenCode starts | null |
| `RecordHookPluginHeartbeat` | the plugin's `hello` or any later state hook, only if null and not older than the run's start | the hook's time |
| `ClearTerminalAgentState` | a new conversation on the row | null |

Nobody else writes it. The writers of `agent_cwd_at` (`markAgentRunOn`, `SetTerminalAgentCwd`, state writes, clear) no longer touch the mark.

**Races.** A late hook of the last run is older than the new run's start and does not land. A second launch of a live row is refused by the session host before the run marks itself, so it clears nothing. Two hooks at once: the first wins, both mean "alive".

No backfill: OpenCode sessions have not shipped yet. A session of a development build must be restarted before it is handed over; the existing refusal says so.

### The watch

The session host already runs a watch per Codex session. It gets a second, small one for every session of a `HookPlugin` agent. The host lives as long as the run; the daemon may not.

- Every 2 s it reads the row: the mark, and whether the session is covered by an arming (its own or its target's). The query is the one that decides arming everywhere, `armedSessionsFrom`.
- Mark present: the watch ends for good.
- No mark, 20 s since the launch, and covered: the host stops this launch through the same path as the owner's Stop. Then it writes the reason.
- No mark, not covered: it keeps watching, because the session can become covered later (a hand-over, a new target for the session, a target moved under a handed-over one).
- The run ends: the watch ends.

The 20 s is a starting value. Task 1 measures the time from launch to `hello`; the grace becomes at least three times the slowest measurement, and not less than 20 s.

**What the owner sees.** One journal item of kind `guard` with the limit `unreadable`: "Stopped: OpenCode did not load Watchtower's plugin, so nothing checked its calls. Restart the session." And the session's watch issue `missing`, whose help text on the Mac says the same for an agent with a plugin. The item goes to Waiting for you, like any other park. Watchman does not restart the session itself: the same plugin would most likely fail again.

**A host of an older build** outlives an app update. It says in its hello which features it has. A Watchman start, or a launch under an arming, of a `HookPlugin` agent is refused when the host lacks `plugin_watch`: "Restart Watchtower's terminal host, then start the session." The owner's launch outside an arming goes on; handing that session over later still checks the mark.

**Accepted limit.** Between the launch and the stop an armed session without its plugin may run tools for up to the grace plus one tick (about 22 s), and longer while the database cannot be read. The first prompt is submitted at launch, so this window is real.

## 4. Handing over a target re-checks its sessions in the write

`watchman arm --target` checks the target's sessions before its write transaction. A session that starts in between is missed. `watchmanStillArmable` gets the same check for `target` rows, inside the transaction, over the sessions the new arming would cover. A silent one refuses the whole arm and names the session; nothing is written. `--all-running` arms only session rows and still skips a silent session.

**Races.** Transactions start `BEGIN IMMEDIATE`, so one is first:

| First | Second | Result |
|---|---|---|
| a run marks itself (mark cleared) | the arm | refused, the session is silent |
| the arm | a run marks itself | the watch sees "covered, no mark" and stops it if the plugin stays silent |
| the arm | the session is moved under the target | the same watch |
| the heartbeat | the arm | armed |

## 5. The Desktop's default

`AgentRow.unguarded` reads a missing field as `false`, so an older CLI's answer would show the hand-over button for an agent nothing guards. It becomes `true`, as the iPhone's Kit already has it. The CLI always sends the field, so nothing changes with a current one.

## 6. Lifting `Unguarded`

Last, after 1 to 5 are merged into the task branch: `Unguarded` leaves `opencode.Caps()`. The hand-over button, Watchman's starts, arming queries and the twin then treat OpenCode as Claude Code and Codex. The field stays in the registry for the next harness.

The iPhone app needs no change; it reads the capability from the Mac.

## Failure modes

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Normalize | unknown tool, bad or duplicate field, no folder for a relative path | unread: refused and journalled while armed, runs when not armed | `TestOpenCodeNormalizeTools`, `TestWatchmanGuard_OpenCodeUnread` |
| Normalize | plugin of an older build, no `codemode` | MCP calls refused while armed, except our own server's | `TestOpenCodeNormalizeTools/old_plugin` |
| Guard hook | crash, over 5 s, garbage | the call runs, one line in `plugin.log` (P3) | existing cases in `plugin_test.ts` |
| Guard hook | database closed or busy over 500 ms | the arm sidecar decides, now for OpenCode too | `TestWatchmanGuard_SidecarArmsOpenCode` (replaces the re-pinned one below) |
| Ask guard | database does not open | refused with the "away" text, as for Codex | `TestOpenCodeAskGuard` |
| Migration 00266 | fails part-way | one `ADD COLUMN`: goose rolls it back, the app says the update failed | schema and migration tests |
| Mark | hello lost, a later hook gets through | the later hook sets it | `TestHookPluginHeartbeat_AnyHook` |
| Mark | hello lost and no hook before the grace ends | an armed session is stopped although the plugin works; the owner restarts it | `TestPluginWatch_StopsSilentArmed` |
| Watch | host dies | its sessions die with it, nothing runs unchecked | existing host tests |
| Watch | host dies after the stop, before the reason is written | the session shows as stopped without the reason | `TestPluginWatch_StopBeforeReason` (the order is stop, then write) |
| Watch | database missing, locked or busy | retried every tick, logged once; no stop on a guess; the window grows (accepted limit) | `TestPluginWatch_DatabaseBusy` |
| Watch | the stop fails | tried again on the next tick; the reason is written once | `TestPluginWatch_StopRetries` |
| Watch | the session is relaunched while the watch decides | the stop names the launch number, so the new run is not touched | `TestPluginWatch_OtherLaunch` |
| Watch | taken back while the watch decides | coverage is read again right before the stop; after that the owner restarts it | `TestPluginWatch_TakenBack` |
| Watch | the Mac sleeps during the grace | the grace counts the host's running time, so waking up does not end it at once | `TestPluginWatch_Sleep` |
| Host | older build without the watch | an armed launch is refused with the reason | `TestStart_HostWithoutPluginWatch` |
| Arm | process dies before the commit | nothing written | existing arm tests |
| Arm | a session of the target restarted meanwhile | refused inside the transaction | `TestWatchmanArmTarget_SessionRestartedMeanwhile` |

## Guard and pinned tests touched

Contract guards:

| Test | Fails? | Change |
|---|---|---|
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed`, case `opencode` | no | extended with file, MCP and mail rows; no row removed |
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | no | none; a row for the watch: an unarmed silent session is not stopped |
| `TestWATCHMAN05_GuardInstalledOnlyByIntegrate` | no | none |
| HARNESS-03 baseline | no | ceilings do not go up |

Tests that pin today's "not yet" and turn over with §6. None carries a contract id:

`cmd/workbench_opencode_hooks_test.go` (`TestWatchmanGuard_SidecarArmsNoUnguardedKind` moves to a made-up unguarded kind, two more cases), `cmd/workbench_session_test.go`, `cmd/watchman_arming_test.go`, `cmd/orchestrator_tools_test.go`, `cmd/sync_watchman_test.go`, `internal/agentkind/kind_test.go`, `internal/watchmangoal/handover_test.go`, `internal/sessionstart/prepare_test.go`, `internal/db/watchman_arming_test.go`, `internal/watchmanact/starts_test.go`, `internal/watchmanact/stall_restart_test.go`. The refusal of an unguarded agent stays tested with a made-up kind, so it is not lost for the next harness.

Inventory: WATCHMAN-01 gets OpenCode's settings files and the stop of a silent session; WATCHMAN-04 gets the new actor (the host acts only on a covered session). Both only add. The changelog says "no guard relaxed".

## Promises, tasks, tests

| # | Task | Depends on | Promise | Test |
|---|---|---|---|---|
| 1 | Live capture with the stub provider: `glob`, `grep`, `skill`, the todo and patch tools a GPT model gets, `fetch` and `tools.opencode.*` inside `execute`, time from launch to `hello` | none | every mapped tool has a captured payload | captures in `testdata/l1live/`, read by `TestOpenCodeNormalizeTools` |
| 2 | Normalize, `codemode` in the plugin, name split, `execute` word check, settings files, `git branch -D` pin | 1 | an armed session reads, edits and calls MCP within the limits | `TestOpenCodeNormalizeTools`, `TestOpenCodeMCPName`, `TestOpenCodeExecuteCode`, `TestStandingGrant_OpenCode`, `TestWatchmanGuard_BranchDeleteUnknownShared`, `plugin_test.ts` |
| 3 | `question` and the ask guard | 2 | a `question` is refused by the mode's rules | `TestOpenCodeAskGuard` (strict, soft here/away, off) |
| 4 | Migration 00266, the mark's three writers, readers of the mark | none | the working folder never counts as the plugin's sign of life; a refused second launch clears nothing | `TestHookPluginMark_CwdIsNotAMark`, `TestHookPluginMark_LateHook`, `TestHookPluginMark_SecondLaunchRefused` |
| 5 | The host's watch, the reason, the host feature, Mac text | 1, 4 | a covered session with a silent plugin is stopped and the owner sees why, for all four ways in: started under an arming, started by Watchman, restarted, moved under one | `TestPluginWatch_*` (one case per way in), `TestStart_HostWithoutPluginWatch`, Swift `SessionStatePresentationTests` |
| 6 | Target re-check in the transaction | 4 | no target is handed over with a silent session under it | `TestWatchmanArmTarget_SessionRestartedMeanwhile` |
| 7 | Desktop default | none | a missing field shows no button | Swift `AgentRowTests` |
| 8 | Lift `Unguarded`, turn the pinned tests, docs, guide, inventory | 2 to 7 | OpenCode is handed over like the other agents | the pinned tests above; conformance; one live run of an armed session against the stub: read, edit, MCP pass, `git push origin main` refused |

Tasks 1, 4 and 7 can run in parallel, then 2, 5 and 6, then 3 and 8. Each task is reviewed by the prosecutor and codex; the full gate runs once, before the merge into the umbrella.

## Not checked, and limits

- Paid providers and a real GPT model through OpenCode: only the stub is used, so the tool list per model is what OpenCode offers for that model's name.
- Code in `execute` that hides a name, and files run by `shell`, are not read.
- A `question` or a hook answered after 5 s is let through (P3).
- A second OpenCode started by hand inside the session is a program of the `shell` tool: its command is checked, its own calls are not. Same as for Claude Code.

## Not in this work

Copilot under Watchman, permission answers from the phone for OpenCode, a fail-closed guard hook, Watchman restarting a session whose plugin did not load.
