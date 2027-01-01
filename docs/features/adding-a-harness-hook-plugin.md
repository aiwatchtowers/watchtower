# Agents with files per session or a hook plugin

The rules for a session agent that needs files of its own before it starts (`harness.SessionPreparer`: OpenCode, Antigravity) and for one whose hooks run in a plugin of ours (`Caps.HookPlugin`: OpenCode). The general checklist is [adding-a-harness.md](adding-a-harness.md).

## Files per session

- `sessionstart` and `workbench launch-args --row N` (the Desktop's starts) both call `PrepareSession` for a start and a resume, under the row's lock (`<workspace>/sessions/<row>/prepare.lock`). The entries it returns join the process's environment, never its command line.
- `harness.PerSessionLaunch` is false for a `SessionPreparer`: such an agent's flags are the same for every session (Go and the Desktop ask for them with `--row`), and what is its session's own comes from `PrepareSession`.
- A refused prepare starts nothing: the row keeps its id and gets the refusal as its `agent_error`.
- A Start fresh that the session host refused asks `launch-args` again after it took the row back, so the retry runs with files made for the id it launches (`testAStartFreshRetryAsksForItsLaunchArgsAgain`).
- A Go path that deletes a row removes its folder right after the delete commits (`sessionstart.RemoveSessionDirs`). The daemon sweeps the folders of deleted rows at its start and every 10 minutes (`sessionstart.SweepSessionDirs`), which covers the Desktop's deletes. A running session's folder is never removed.

## The hook plugin

`Caps.HookPlugin` goes with `LaunchHooks`. What follows from it:

- A stop hook that recorded nothing exits non-zero, never 2, so the plugin can retry. Every other agent's hook exits 0.
- Only such an agent may call `permission-evaluate`, whose silence means "ask the owner".
- Watchman takes a session only after a `session-state` hook of its plugin came in since the launch (`db.SilentHookPlugin`).

**The heartbeat** is `terminal_sessions.hook_plugin_at`, written once per run by the first state or stop hook that carries it, so a lost hello costs nothing. It counts only:

- with `harness.Event.ToolGuard`, the plugin's word that the hooks its guard needs are registered;
- in a run its session host watches (`sessionhost.RunWatched`; a host without `plugin_watch` sets no `WATCHTOWER_RUN_WATCHED`).

The state, and the folder the hello names, are recorded without either. A working folder heard (`agent_cwd_at`) is no heartbeat.

**Tool calls:**

- `Normalize` maps only the tools a capture shows. An unknown one sets `harness.Event.UnreadTool`, which an armed session is denied; `Event.UnreadHint` may tell the agent another way to do it.
- `Event.Files` lists the files of a call that changes several. Each is judged on its own, a deleted one also as an `rm` (of a `Bash` call: beside the command itself).
- `Event.UnreadRuns` names programs a shell command must not run while armed, because their files cannot be read out of it.
- A module that rebuilds `ToolInput` keeps the original in `Event.RawInput`. One whose MCP names do not show where the server's name ends sets `Event.FlatTool`.
- `Caps.Unguarded` stands beside `HookPlugin` until the tools an agent needs are mapped. Its refusal comes first, since a restart would not help. No shipped harness has both; the pair is tested with a made-up kind, `opencodetest.Unguarded` or, in Swift, `.bundled(unguarded:)`.

## The run mark

The state writes of such an agent order by time, so each run marks itself before its agent starts: `workbench run-started` (in `harness.LaunchExportsEnv`) calls `db.StartHookPluginRun`.

- It clears the state and the heartbeat. It refuses a row that is gone, being deleted, or on another conversation than `--session`. `--db` is the launcher's database, since the run's environment does not name its config. It waits at most 1.5 s for the database, below the launchers' watch.
- A plugin's hook stamped before the mark loses to it; a later one wins. The launcher writes only for a start that never ran.
- The launcher never marks the run. Of two launchers of one row the session host starts one, and the refused one leaves the live run's state and files usable, since the plugin file holds no session id (it is in the run's environment).
- A run that cannot mark itself says so and starts no agent: exit 119 (`harness.RunNotMarkedExit`).

**Was the start a success?** The mark on the row decides, never the exit code. `db.SessionRunMark` (`agent_turns.$.since`, the Desktop's `TerminalSessionQueries.runMark`) is read right before the launch and again after the host's answer about the run.

- A new mark: the agent started, and any later exit, 119 too, is its own.
- The run over, or gone from the host's list whoever forgot it, without a new mark: a failed start, whatever its code.
- A row that cannot be read is asked again until the run or the watch ends; then exit 119 alone says that no agent ran.
- Only a launch of the app's own can be answered as never reached. An attach that fails says nothing of its run. A launch whose answer was lost has run when the row has a new mark, and a Start fresh then undoes nothing.

**What each launcher does with a failed start:**

- Go's launchers watch for 3 s, answer an error and write `agent_error` "Watchtower could not record the session's launch", only while the row is still on that launch and its conversation (`db.SetSessionLaunchError`). A wake is failed.
- The Desktop applies the rule to the run of its pane (`SessionRunRecord`): the pane says so, a Start fresh gives the replaced conversation back, and the end is no failed resume. An automation's or a target's start, and a background reopen, wait up to 3 s for the mark, the pane's end or Go's answer on the row (`confirmStart`). A session closed or deleted meanwhile is not started ("This session was closed").
- A Start fresh whose launch started nothing is undone in one place (`WorkbenchesViewModel+StartFresh.swift`, where every writer of `launch_gen` is listed), unless a newer launch owns the row.
- A Desktop attach during Go's watch starts a newer launch of the row: Go still answers the error, but writes no `agent_error`.

The rule covers only an agent whose module prepares its sessions (`caps.prepares_session` of `agents --json`).

**Limits:**

- A run still going unmarked at the end of the watch (a slow login profile) is answered as running. If its mark then fails, the session is stopped, its pane ends with the reason, and the next open or wake starts it again.
- A changed mark means started whatever launch wrote it: the mark of a newer run may be taken for that of the run asked for, by Go and by the Desktop, and nothing is undone.
- A Desktop launch refused for another client's live run attaches that run and compares its mark with the one read at the open. A run that marked itself before the open is answered as running at the end of the watch, and its end, but for exit 119, as an ordinary one.
- An app that opens on a run it did not launch has no mark from before it: a marked row says nothing and its end is an ordinary exit.

Tests, Go: `TestALostLaunchLeavesTheLiveRunAsItIs`, `TestTheFirstHookOfARunIsKept`, `TestARunThatCannotMarkItselfStartsNoAgent`, `TestRunStartedMarksTheLaunchersDatabase`, `TestStartHookPluginRunMarksItsOwnRowOnly`, `TestAStartOverABusyDatabaseIsAFailedStart`, `TestAnOpenKeepsAHostedRunAndItsState`, `TestAnUnmarkedRunForgottenBeforeTheNextLookIsAFailedStart`, `TestAMarkedRunsOwnExitIsNoFailedStart`, `TestWatchLaunchAsksTheMark`, `TestAnUnreadableMarkIsAskedAgain`.

More Go tests: `TestTheMarkBeforeALaunchThatCannotBeRead`, `TestAFailedLaunchLeavesTheNewerOnesRowAlone`, `TestOpenCodeRelaunchStoresTheFirstState`, `TestOpenCodeLaunchErrorAndHooksOrderByTime`, `TestOpenCodeLateStateHookLoses`.

Tests, Swift: `testAStartFreshWhoseRunLeftNoMarkUndoes`, `testAStartIsConfirmedByTheRunsMark`, `testABackgroundReopenIsConfirmedByTheRunsMark`, `testALostStartFreshWhoseRunMarkedItselfUndoesNothing`, `testAFailedAttachIsNoFailedStart`, `testARunAttachedInsteadWaitsForItsMark`, `testASessionClosedDuringTheConfirmationIsNotStarted`.

## The session host watches such a run

`internal/sessionhost/pluginwatch.go`, host feature `plugin_watch`. Both launchers send the row and its database with the launch, and refuse a host without the feature, code `host_outdated`, before anything runs.

- Every 2 s the watch reads `db.PluginRunOf`. It stops a session covered by an arming whose plugin has not marked itself 20 s after the run's start, and one whose guard is lost: first the program, then the reason on the row (`agent_watch_issue = missing`) and an item in the journal.
- Its clocks count from the first look that sees this run's own `run-started`, told by being another start than the one the host read before the launch. So neither a setup command nor a clock set back matters.
- A mark counts only when this run marked itself (`PluginRun.MarkedIn`): until `run-started` ran, the row shows the run before.
- A session no arming covers is never stopped (WATCHMAN-04).
- A module whose plugin can report a lost guard implements `harness.GuardLossReporter`: the plugin writes a file in the session's folder, since a hook that fails cannot carry its own failure.
- The tooltip and the wire show such a session's stored `missing` as `silent` (`db.WatchIssueCode`, `SessionAgentStateRow.watchIssueCode`).

### The held first prompt

When the session is covered, its first prompt is no launch argument but `terminal_sessions.held_prompt`, stored before the launch (`launch-args` answers `hold_prompt: true`). A blank prompt is none.

- **Typed when.** The host types it once this run's plugin has marked itself and the screen is ready (alternate screen, no dialog). It re-reads the row right before the paste and right before the Return: a plugin that lost its events and a reported permission dialog each stop both. For 10 s after any other Return, the owner's or Watchtower's, it pastes nothing, since the report of those words drops the prompt.
- **Cleared when.** Only the plugin's report of a prompt clears it, so a restart in between sends it again.
- **Not sent.** One that could not be sent (60 s after the run's start untyped, 10 s after its Return) goes to the owner as a journal item with the whole text.
- **Other lines** wait until it is settled, 10 s after the Return at most. They never enter a session whose row was not read yet or was last seen covered and unmarked. Last seen marked or not covered, they wait 60 s when the database stops answering.
- **Refused launch.** One refused because the session already runs takes its text back (`db.TakeBackHeldPrompt`). The owner's lines in a first message go where the message goes.
- After **Take back** a silent session gets the prompt without the plugin, 20 s after the run's start.

The Desktop's launch follows the same rules. `HeldPromptLaunch` decides; `HeldPromptQueries` writes the column for a launch, its take-back and the undo of Start fresh; `internal/db/testdata/held_prompt_cases.json` pins the queries to Go.

- Start fresh clears the prompt with the rest of the old conversation (`TerminalSessionQueries.conversationResetColumns`), and a delete drops the row, both after `HeldPromptQueries.reopenLines`.
- Before it stores, the Desktop looks as Go does: the run mark, then the host's list. A row that runs is attached instead, and a list that fails refuses the launch.

Tests: `TestPluginWatch_*`, `TestDeliver_WaitsForHeldPrompt`, `TestLaunch_CoveredPromptWaits`, `TestLaunch_HeldPromptAfterRestart`, `TestLaunch_HeldPromptAndOwnerLines`, `TestLaunchArgs_HoldPrompt`, `TestStart_HostWithoutPluginWatch`, `TestHeldPrompt_SharedCases`; Swift `HeldPromptQueriesTests`, `SessionAgentTests`, `SessionHostHeldPromptTests`.

## A plugin that loses its events

Nothing can then tell an idle agent from one at a permission dialog, where a Return confirms. OpenCode's plugin gives up after five subscriptions in a row (about 4 s) and sends one last `session-state` hook, state `lost` (`harness.Event.StateLost`).

- `db.MarkHookPluginLost` stores `working` with `agent_watch_issue = unreadable`. On a hook-plugin kind that pair means "events lost" and nothing else: the column's CHECK has no other code that fits, and `SetAgentWatchIssue` and `ClearAgentWatchIssue` skip those kinds.
- Never compare the pair yourself. Ask `db.EventsLost` / `sessionstate.EventsLost` in Go, `SessionAgentStateRow.eventsLost` in Swift, or `MayShowDialog` where a check already asks for an approval prompt. The wire and the tooltip use their own code, `lost`.
- Every line of Watchtower's is held, before the paste and before the Return, and so is the Esc of Interrupt. The owner's own typing is untouched.
- An automation's `session()` wait ends as `not_watched`, and the row reads "Working · not watched" with its own reason: start the session again.
- The plugin reports no state after it, and only the next run clears it (`StartHookPluginRun`).

What happens on each path:

- Lost while idle, or before the first event: the row goes to the lost state all the same.
- Lost while working: the silent-child timers and a running stop guard are stopped, so none says "idle" later. One already past its kill writes an older stamp and loses.
- The report fails (a busy database, a hook that cannot start): it is sent again, 1 s to 60 s apart, until it is stored. Until then, and during the 4 s of retries, the row keeps its last state and a line can still go.
- The agent or its plugin is killed: the run is over, nothing is typed into it.
- The app or the hub starts again: the state is in the row, lines stay held.
- The session host starts again: the run is gone with it, and the next one clears the mark.

Tests: `plugin_test.ts` ("stream lost …", "the lost report fails …"), `TestOpenCodeLostStreamHoldsEveryLine`, `TestOpenCodeLostStreamHoldsThePhoneLine`, `TestStartHookPluginRunMarksItsOwnRowOnly`.
