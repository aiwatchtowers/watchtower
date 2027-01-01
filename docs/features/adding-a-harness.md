# Adding a harness

A harness is either an **LLM transport** (a provider Watchtower calls for
text, tools and chat: today claude, codex, ollama, opencode, agy, copilot) or a **Workbench session
agent** (a coding agent a terminal session runs: today Claude Code,
Codex CLI, OpenCode and GitHub Copilot CLI). Each starts from one registry entry. The checklist below is
short on purpose: its executable form is the completeness tests, which
name the harness and exactly what it lacks (`harness X: …`), in both
directions — a registered harness missing a piece, and a row somewhere
that names no registered harness. Run them after each step:

```sh
go test ./internal/agentkind ./internal/sessionagent ./internal/providers/...
go test ./internal/transporttest -run 'TestLLMTRANSPORT01|TestTransportSuite'
go test ./cmd -run TestLLMTRANSPORT01
```

The contract behind them is LLMTRANSPORT-01
([docs/inventory/llm-transport.md](../inventory/llm-transport.md)): consumers
decide by capability, never by name, so a new harness needs no consumer
change beyond its capability row.

## A Workbench session agent

1. **Register the kind** in `internal/agentkind`'s `registry`: kind (the
   `terminal_sessions.kind` value), label (`agent_label` of its comments)
   and display name. `Parse`, `SQLKinds`, `Choices` and every refusal text
   follow.
2. **Write the harness module**: a package `internal/harness/<id>` that
   registers itself (`harness.Register` in its `init`) and holds all the
   agent's code — the adapter (`sessionagent.Adapter`, returned from the
   module's `SessionAdapter()`), its transcript reader, its install and
   hooks — as `internal/harness/codex` does. Import it in
   `internal/harness/all`; Go registers modules in dependency order, so
   `all` sets the display order with `harness.Order` (a module it does not
   name follows the named ones). Host packages never import a module: they reach
   it through the registry (`harness.Lookup`, `harness.As`) with an
   interface of their own, and a host test that needs it adds a
   `register_test.go` with the module's blank import. A kind with no
   adapter, or an adapter of no kind, fails `sessionagent.Check` at start
   with its name.
3. **Capabilities**: a row in `internal/sessionagent/agent_capabilities.json`
   (its `kinds` list and its `agents` row) copied byte for byte to
   `WatchtowerKit/Sources/WatchtowerKit/Resources/agent_capabilities.json`,
   and the phone half in `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json`.
   Declare `analytics: false` until an importer reads its transcript.
4. **Signals**: hook specs (`HookSpecs`) that devpack installs, or a
   pull-only signal (`Watch`). A hook runs the generic
   `watchtower workbench hook --agent <id> <event> [--workbench N]`
   (`cmd/workbench_hook.go`; events are `harness.HookEvents()`, a launch-hook
   agent (`LaunchHooks`) finds its row through the terminal env var and takes
   no `--workbench`). An unknown id, event or flag is one stderr line and
   exit 0. `SessionAgent.LegacyHookCommands()` lists every older per-verb
   line the module's installs still run (`workbench session-state
   --workbench {workbench_id}`, `workbench ask-guard --agent codex --stop`,
   …) with its event: those commands stay as aliases and find their module
   only there, so a new module declares none and an old line never changes
   module. The installs (devpack, Codex launch flags) still write the
   per-verb lines; switching them to the generic argv waits on the owner
   (guard WATCHMAN-05, the Desktop's install check and the Codex trust
   hashes read the exact lines).
   **Typing into its terminal** is data of the module, never a check of its
   name: `ComposerNewline`, `ComposerExactBackspace` and the `session.input`
   row (`sessionhost.ProfileFor`, the Desktop's `AgentInputProfile`), with
   its cases in `internal/sessionhost/testdata/draft_cases.json`, which Go
   and Swift both run. Every line Watchtower types (an ask's answer, a phone
   or Workchat line, `send_to_session`, bus and finish lines) goes through
   the one host delivery: a bracketed paste, a pause, a Return. Over the
   owner's draft it adds no Return, and a queued line is held with nothing
   written. `MidturnInput` says that the agent takes a line while it works;
   Watchtower sends one then only with `Elicitation` too (every form that
   can open mid-turn raises a state), else the line waits for idle. OpenCode
   has the first and not the second, as Codex. For OpenCode the paste is
   assumed: the capture (L0-6) sent raw typed bytes, where CR submits and LF
   breaks the line, and no bracketed paste. The tests prove the bytes the
   host writes, not what OpenCode does with them.
5. **Start**: a launch command, a not-found reason and message, and a wire
   value for the phone.
   An agent whose session id is not a UUID declares its format
   (`SessionProfile.SessionID`, a prefix and a count of characters): every
   check (`harness.ValidSessionID`) and every new id, Go and Swift, follow
   it. An agent that needs files of its own before it starts implements
   `harness.SessionPreparer`: `sessionstart` and `workbench launch-args
   --row N` (the Desktop's starts) both call it for a start and a resume,
   under the row's lock (`<workspace>/sessions/<row>/prepare.lock`), and the
   entries it returns join the process's environment, never its command
   line. The Desktop's Start fresh that the session host refused asks
   `launch-args` again after it took the row back, so the retry runs with
   files made for the id it launches
   (`testAStartFreshRetryAsksForItsLaunchArgsAgain`). A refused prepare starts nothing: the row keeps its id and gets
   the refusal as its `agent_error`. A Go path that deletes a row removes
   its folder right after the delete commits
   (`sessionstart.RemoveSessionDirs`); the daemon sweeps the folders of
   deleted rows at its start and every 10 minutes
   (`sessionstart.SweepSessionDirs`), which covers the Desktop's deletes. A
   running session's folder is never removed. Until its hooks map tool
   calls for the guard, the module sets `Caps.Unguarded`: Watchman takes
   none of its sessions and refuses to start one (`agent_unguarded`). The
   agent the start would run is asked on every pass, before anything is
   claimed: a refusal is no failed start, and writes one card per (target,
   cause, item, agent) or parks the requesting item. A request that runs the
   default agent (a drive, an umbrella session, a handover's next session)
   starts on the pass after the owner sets another default agent, unless
   its reason ended meanwhile. A fix or a stall restart runs its own
   session's agent: another default does not start it, and it stays parked
   for the owner. A fix with no such agent (the session's kind is not
   known, its row is gone, or an umbrella's final merge item) runs the
   default one: it waits with one card and starts after the switch
   (`docs/features/watchman.md`, "One start path").
   An agent whose flags name a file of the one session
   (its id is the app's choice, `AppSessionID`) also sets `LaunchViaCLI` and
   implements `harness.CLILauncher`: `sessionstart` and `workbench
   launch-args --session --row` then make its flags right before each start
   and resume (`harness.PerSessionLaunch`), and call the module's
   `WorkbenchSetup.InstallUser` for hooks that live in the agent's user
   folder. `RemoveUser` is `integrate remove`'s, `CleanupFiles` is
   `workbench cleanup`'s and the daemon's. Such a module also implements
   `harness.UserHooks`, which answers whether those hooks are really in
   place (Watchman's arming and the ask guard ask it), and keeps every
   shape of the file it ever shipped recognisable as its own. When the
   agent's home can differ from this process's, the launch puts it in
   `LaunchArgs.Env`; `NeverRan` makes a reopen start the session instead of
   resuming one the agent never created. It stays false when the row knows
   a run (`SessionLaunch.Ran`), whatever the agent's folders hold;
   `Unchecked` gives the reason for a notice when they could not be asked.
   If finding that home may run a login
   shell, implement `harness.LaunchHomes`: the caller resolves it once,
   before its locks and with its own context, and hands it on as
   `Env.LaunchHome`; nothing after that may ask again. A reader gets the
   session and the launch folder (`Env.Session`, `Env.LaunchDir`) and looks
   in the home that launch recorded. The rules of such a record: keep it
   under a name of your own, since a child session would take the agent's
   own variable for the owner's choice; a lookup with no answer changes
   nothing; a home that is not there is not created; a record is no sign
   that the session ran, only what the agent itself writes in a turn is. An
   agent whose transcript path comes with Stop, not SessionStart, says so
   (`harness.StopTranscriptReporter`): the stored path is what keeps a
   session whose home was lost on resume. An agent that signs commits states its
   trailer's address (`harness.CommitCoAuthor`), one that keeps notes of its
   own in the owner's home says which files they are (`harness.OwnNotes`:
   Watchman's limits then do not take them for system files), and its command name
   (`Setup.LoginArgv` or the launch recipe) keeps cleanup from ending its
   processes. Until the launch is built the
   module implements `harness.LaunchPending` and every start refuses it;
   its row of `integrate status` is then never `ready` (`not_set_up` with its
   CLI there, the reason as the summary, no `repair_argv`).
   `internal/harness/copilot/cli_launch.go` is the example.
   `harness.PerSessionLaunch` is false for a `SessionPreparer`: such an
   agent's flags are the same for every session (Go and the Desktop ask for
   them with `--row`), and what is its session's own comes from
   `PrepareSession`.
   An agent whose hooks run in a plugin of ours, loaded into each session,
   sets `Caps.HookPlugin` (with `LaunchHooks`). Three things follow: a stop
   hook that recorded nothing exits non-zero, never 2, so the plugin can
   retry (every other agent's hook exits 0 as before); only such an agent
   may call `permission-evaluate`, whose silence means "ask the owner"; and
   Watchman takes a session only after a `session-state` hook of its plugin
   came in since the launch (`db.SilentHookPlugin`). That heartbeat counts
   only with `harness.Event.ToolGuard`, the plugin's word that the
   hooks its guard needs are registered, and only in a run its session host
   watches (`sessionhost.RunWatched`; a host without `plugin_watch` sets no
   `WATCHTOWER_RUN_WATCHED`); the state, and the folder the hello names, are recorded without either. The
   heartbeat is `terminal_sessions.hook_plugin_at` (migration 00271), written
   once per run by the first state or stop hook that carries it, so a lost
   hello costs nothing; a working folder heard (`agent_cwd_at`) is no
   heartbeat. Its `Normalize` maps only the tools a
   capture shows; an unknown one sets `harness.Event.UnreadTool`, which an
   armed session is denied. `Caps.Unguarded` stands beside `HookPlugin` until
   the tools an agent needs are mapped, and its refusal comes first, since a
   restart would not help. No shipped harness sets it now (OpenCode did until
   #3542); the refusals are tested with a made-up kind,
   `opencodetest.Unguarded` or, in Swift, `.bundled(unguarded:)`. `Event.UnreadHint`
   may tell the agent another way to do an unread call; `Event.Files` lists
   the files of a call that changes several, each judged on its own, a deleted
   one also as an `rm` (of a `Bash` call: beside the command itself), and
   `Event.UnreadRuns` names programs a shell command must not run while armed,
   because their files cannot be read out of it. A module that rebuilds `ToolInput` keeps the original in
   `Event.RawInput`, and one whose MCP names do not show where the server's ends
   sets `Event.FlatTool`. The state writes of such an agent order by time: the
   run marks itself before its agent starts (`workbench run-started` in
   `harness.LaunchExportsEnv`, `db.StartHookPluginRun`, which clears the
   state and the heartbeat and refuses a row that is gone, being deleted or on another
   conversation than `--session`; `--db` is the launcher's database, since
   the run's environment does not name its config) and the launcher writes
   only for a start that never ran; a plugin's hook stamped before
   either loses to it, a later one wins. The launcher never marks the run:
   of two launchers of one row the session host starts one, and the refused
   one leaves the live run's state and files usable, since the plugin file
   holds no session id (it is in the run's environment). A run that cannot
   mark itself says so and starts no agent, exit 119
   (`harness.RunNotMarkedExit`). A start is confirmed by the mark on the
   row, never by the code: `db.SessionRunMark` (`agent_turns.$.since`, the
   Desktop's `TerminalSessionQueries.runMark`) is read right before the
   launch and again after the host's answer about the run. A new mark: the
   agent started, and any later exit, 119 too, is its own. The run over, or
   gone from the host's list whoever forgot it, without a new mark: a failed
   start, whatever its code. The Go launchers' watch (3 s) then answers an
   error and writes `agent_error` "Watchtower could not record the session's
   launch" on the row, only while the row is still on that launch and its
   conversation (`db.SetSessionLaunchError`); a wake is failed. The Desktop
   applies the rule to the run of its pane (`SessionRunRecord`): the pane
   says so, a Start fresh gives the replaced conversation back, the end is no
   failed resume. An automation's or a target's start, and a background
   reopen, wait up to 3 s for the mark, the pane's end or Go's answer on the
   row (`confirmStart`). A row that cannot be read is asked again until the
   run or the watch ends; then
   exit 119 alone says that no agent ran. Only a launch of the app's own can
   be answered as never reached: an attach that fails says nothing of its
   run, and a launch whose answer was lost has run when the row has a new
   mark (a Start fresh then undoes nothing). A session closed or deleted
   while its start is confirmed is not started ("This session was closed").
   The mark waits at most 1.5 s for the
   database, below the watch.
   A Desktop attach during Go's watch starts a newer launch of the row: Go
   still answers the error, but writes no `agent_error`.
   Limits: a run still going unmarked at the end of the watch (a slow login
   profile) is answered as running; if its mark then fails, the session is
   stopped, its pane ends with the reason, and the next open or wake starts
   it again. A changed mark means started whatever launch wrote it: the mark
   of a newer run may be taken for that of the run asked for, by Go and by
   the Desktop, and nothing is undone. A Desktop launch refused for another
   client's live run attaches that run and compares its mark with the one
   read at the open: a run that marked itself before the open is answered as
   running at the end of the watch, and its end, but for exit 119, as an
   ordinary one. An app that opens on
   a run it did not launch has no mark from before it: a marked row says
   nothing and its end is an ordinary exit. The rule covers only an agent
   whose module prepares its sessions (`harness.SessionPreparer`,
   `caps.prepares_session` of `agents --json`), which is also what makes the
   Desktop's Start fresh retry ask `launch-args` again
   (`TestALostLaunchLeavesTheLiveRunAsItIs`, `TestTheFirstHookOfARunIsKept`,
   `TestARunThatCannotMarkItselfStartsNoAgent`,
   `TestRunStartedMarksTheLaunchersDatabase`,
   `TestStartHookPluginRunMarksItsOwnRowOnly`,
   `TestAStartOverABusyDatabaseIsAFailedStart`, `TestAnOpenKeepsAHostedRunAndItsState`,
   `TestAnUnmarkedRunForgottenBeforeTheNextLookIsAFailedStart`,
   `TestAMarkedRunsOwnExitIsNoFailedStart`, `TestWatchLaunchAsksTheMark`,
   `TestAnUnreadableMarkIsAskedAgain`, `TestTheMarkBeforeALaunchThatCannotBeRead`,
   `TestAFailedLaunchLeavesTheNewerOnesRowAlone`,
   `testAStartFreshWhoseRunLeftNoMarkUndoes`,
   `testAStartIsConfirmedByTheRunsMark`,
   `testABackgroundReopenIsConfirmedByTheRunsMark`,
   `testALostStartFreshWhoseRunMarkedItselfUndoesNothing`,
   `testAFailedAttachIsNoFailedStart`, `testARunAttachedInsteadWaitsForItsMark`,
   `testASessionClosedDuringTheConfirmationIsNotStarted`,
   `TestOpenCodeRelaunchStoresTheFirstState`,
   `TestOpenCodeLaunchErrorAndHooksOrderByTime`; among the hooks
   `TestOpenCodeLateStateHookLoses`).
   **The session host watches such a run** (`internal/sessionhost/pluginwatch.go`,
   host feature `plugin_watch`; both launchers send the row and its database
   with the launch, and refuse a host without the feature, code
   `host_outdated`, before anything runs). Every 2 s it reads
   `db.PluginRunOf`. A session covered by an arming whose plugin has not marked
   itself 20 s after the run's start is stopped, and so is one whose guard is
   lost (the watch's clocks count from the first look that sees this run's own
   `run-started`, told by being another start than the one the host read before
   the launch, so neither a setup command nor a clock set back matters):
   first the program, then the reason on the row (`agent_watch_issue =
   missing`) and an item in the journal. A mark counts only when this run
   marked itself (`PluginRun.MarkedIn`): until `run-started` ran, the row
   shows the run before. A session no arming covers is never stopped
   (WATCHMAN-04). A module whose plugin can report a lost guard implements
   `harness.GuardLossReporter`: the plugin writes a file in the session's
   folder, since a hook that fails cannot carry its own failure.
   **Its first prompt is held** when the session is covered: it is no launch
   argument but `terminal_sessions.held_prompt`, stored before the launch
   (`launch-args` answers `hold_prompt: true`). The host types it once this
   run's plugin has marked itself and the screen is ready (alternate screen,
   no dialog), and re-reads the row right before the paste and right before the
   Return: a plugin that lost its events and a reported permission dialog
   each stop both. For 10 s after any other Return,
   the owner's or Watchtower's, it pastes nothing, since the report of their words drops the
   prompt. Only the plugin's
   report of a prompt clears it, so a restart in between sends it again. One
   that could not be sent (60 s after the run's start untyped, 10 s after its Return)
   goes to the owner as a journal item with the whole text. Other lines wait
   until it is settled, 10 s after the Return at most, and never enter a session
   whose row was not read yet or was last seen covered and unmarked; last seen
   marked or not covered, they wait 60 s when the database stops answering. A launch refused because
   the session already runs takes its text back (`db.TakeBackHeldPrompt`), and
   the owner's lines in a first message go where the message goes. After **Take back** a silent session gets it without
   the plugin, 20 s after the run's start. The Desktop's launch follows the
   same rules: `HeldPromptLaunch` decides, and `HeldPromptQueries` writes the
   column for a launch, its take-back and the undo of Start fresh. Start fresh
   clears it with the rest of the old conversation
   (`TerminalSessionQueries.conversationResetColumns`), and a delete drops the
   row, both after `HeldPromptQueries.reopenLines`. A Start fresh whose
   launch started nothing is undone in one place
   (`WorkbenchesViewModel.undoUnstartedFresh`), unless a newer launch owns the
   row. Before it stores, the Desktop looks as Go does: the run mark, then the
   host's list; a row that runs is attached instead, and a list that fails
   refuses the launch. A blank prompt is none.
   `internal/db/testdata/held_prompt_cases.json` pins the queries to Go. The
   tooltip and the wire show such a session's stored `missing` as `silent`
   (`db.WatchIssueCode`, `SessionAgentStateRow.watchIssueCode`).
   Tests: `TestPluginWatch_*`, `TestDeliver_WaitsForHeldPrompt`,
   `TestLaunch_CoveredPromptWaits`, `TestLaunch_HeldPromptAfterRestart`,
   `TestLaunchArgs_HoldPrompt`, `TestStart_HostWithoutPluginWatch`,
   `TestLaunch_HeldPromptAndOwnerLines`, `TestHeldPrompt_SharedCases`, Swift
   `HeldPromptQueriesTests`, `SessionAgentTests`, `SessionHostHeldPromptTests`.
   **A plugin that loses its events** says so. Nothing can then tell an idle
   agent from one at a permission dialog, where a Return confirms. OpenCode's
   plugin gives up after five subscriptions in a row (about 4 s) and sends
   one last `session-state` hook, state `lost` (`harness.Event.StateLost`):
   `db.MarkHookPluginLost` stores `working` with `agent_watch_issue =
   unreadable`. On a hook-plugin kind that pair means "events lost" and
   nothing else (`unreadable` is the stored code because the column's CHECK
   has no other that fits; `SetAgentWatchIssue` and `ClearAgentWatchIssue`
   skip those kinds). Never compare the pair yourself: ask `db.EventsLost` /
   `sessionstate.EventsLost` in Go, `SessionAgentStateRow.eventsLost` in
   Swift, or `MayShowDialog` where a check already asks for an approval
   prompt. The wire and the tooltip use their own code, `lost`. Every line of
   Watchtower's is held, before the paste and before the Return, and so is
   the Esc of Interrupt; an automation's `session()` wait ends as
   `not_watched`, and the row reads "Working · not watched" with its own
   reason: start the session again. The owner's own
   typing is untouched. The plugin reports no state after it, and only the
   next run clears it (`StartHookPluginRun`); the paths:
   - lost while idle, or before the first event: the row goes to the lost
     state all the same;
   - lost while working: the silent-child timers and a running stop guard are
     stopped, so none says "idle" later; one already past its kill writes an
     older stamp and loses;
   - the report fails (a busy database, a hook that cannot start): it is sent
     again, 1 s to 60 s apart, until it is stored. Until then, and during the
     4 s of retries, the row keeps its last state and a line can still go;
   - the agent or its plugin is killed: the run is over, nothing is typed into
     it;
   - the app or the hub starts again: the state is in the row, lines stay
     held; the session host starts again: the run is gone with it, and the
     next one clears the mark.
   Tests: `plugin_test.ts` ("stream lost …", "the lost report fails …"),
   `TestOpenCodeLostStreamHoldsEveryLine`,
   `TestOpenCodeLostStreamHoldsThePhoneLine`,
   `TestStartHookPluginRunMarksItsOwnRowOnly`.
6. **Schema**: nothing. Since migration 00262 `terminal_sessions.kind`
   names no agent; the kind validator that `internal/harness/all` installs
   (`db.ValidateKind`) admits every registered module with a session and
   refuses the rest, so no migration is written for a new harness.
7. **Provider**: an LLM provider of the same id (policy and
   `workbench.default_agent` treat agent kinds as providers).
8. **Contract suite**: a session row in `internal/transporttest` (`adapters`
   with `Session`, including `installed`), then
   `go test ./internal/transporttest -update`. Every session scenario
   resolves to pass, unsupported (asserted, never skipped) or an open gap.
9. **Native route** (optional; none means every line is pasted): set `Caps.NativeRoute` in the adapter (and its `native_route` in `agent_capabilities.json`, with the Kit copy) (`""`, `claude_socket` or `codex_appserver`; today's kinds are in `internal/sessionagent/caps.go`). A new kind of route adds a constant there, and the module implements the `harness.NativeLines` facet: `LineAddressComplete` and `NewLineRoute`, whose `harness.LineRoute` has `Send(ctx, to, text)` returning sent, not-sent or unknown, and `LateConfirmed() bool` (`internal/harness/lineroute.go`; `Register` refuses a module with one of the two alone). The host finds the module by the kind (`routeFor` in `internal/sessionhost/native.go`) and hands it a `Dial` that opens only a socket of the same user. The agent's address reaches the host through `RegisterRoute` with the run's `WATCHTOWER_RUN_TOKEN` and `WATCHTOWER_RUN_HOST_SOCKET`: from its SessionStart hook (`registerRoute` in `cmd/workbench_register_route.go`), or from a wrapper like `workbench codex-run` when the hook cannot know the address. The route's conversation must be the row's conversation, or the line pastes. The route's tests follow the two modules' `line_route_test.go`: confirmation, refusal before any byte, an unconfirmed line (`unknown`), and the late confirmation. Spec and live checks: `docs/features/workbench.md`, "Native session delivery".
10. **Smaller facets** (`internal/harness/`; implement one only when the
   agent has the thing): `Account` (the API key variable and how to read a
   sign-in without a run), `ScreenRelay` (its screen starts behind
   `workbench <verb>`; hooks ask `Active`), `GatedChild` (the PATH of a chat
   child the permission gate answers for; required with `Caps.LLM.ChatGate`), `UserMCP` (its CLI registers MCP
   servers for the user), `SilentReplier` (its transcript holds a fixed text
   where the agent ended a turn with nothing to say: name the text, and the
   feed shows no such answer; look for one in real transcripts of a session
   that a background task woke), `CoachFolders` (a `Coach` whose files are plain
   `AGENTS.md` and `skills/<name>/SKILL.md` in its own folders: name them (and,
   with `CoachUserFile`, an owner's file that is not `AGENTS.md`), and
   the coach's and the tuning session's destinations need no code of their
   own; the Desktop's labels and the pinned set of
   `TestCOACH01_HarnessDestinationsArePinned` do), and `Analytics.AnalyticsReport` (`TextVariant`,
   the suffix of the report's texts that name the agent's own files and tools:
   add a wording only for a setting that exists, the neutral `.any` one covers
   the rest; `CountsCompactions` and `CountsDenials`, on only when the import
   stores those events, else the agent stays out of their rates; the cache rule
   and, when its calls are not stored under the ids of `internal/pricing`,
   `ListPriceModel`). `TestAnalyticsReport_MeasuredEvents` pins the flags.
11. **Swift**: the Desktop's `AgentKind` case (in the registry's order) and
   its session adapter (`WatchtowerCore/SessionAgent/`, the one exhaustive
   switch in `AgentKind.session`). Copy the fixture into the Kit's
   Resources: `TerminalSessionState.Agent.knownValues` reads its
   `wire_agent` values from there. An agent with `launch_via_cli` needs no
   Swift launch code: the Desktop calls `workbench launch-args` before each
   start and resume (`AgentRow.perSessionLaunch`), and its three sentences in
   `start_notice` (its hooks did not go in; an earlier conversation could not
   be checked for; the session started fresh, having none to resume) are a
   Go/Swift pair (`withHookNotice`, `HookNotice.swift`).
   Every launch removes all copies of them, then adds its own; a sentence's
   head without its ending is kept as someone else's text. Both sides run one
   table, `internal/sessionstart/testdata/start_notice.json`.
   `AgentKindRegistryTests` (Desktop) and
   `AgentSessionCapabilitiesTests` (Kit) fail until the kind, its
   `display_name` and `wire_agent` match the fixture both ways. An older
   app that meets the new kind shows its sessions as not supported
   (`TerminalSession.Kind.unsupported`; the phone's `agentLabel`), never
   as Claude Code or a shell. The adapter also fills its `AgentSetup`
   (`SessionAgent.setup`: the onboarding tile's product name, install and
   sign-in commands, the login help probe, the config key for a picked
   executable, the installer's folders and the update per install kind),
   so onboarding's AI agent section offers the kind without naming it
   (LLMTRANSPORT-01); `AgentKindRegistryTests.testEveryKindHasSetup` fails
   until it is filled. `session.transcript_lookup` names the lookup the
   Desktop has for the agent's conversations; `"none"` means "not known",
   never "no conversation": after a session host restart such a row is
   relaunched with its valid stored id (`TerminalCenter.hasConversation`,
   `testAnAgentWithoutATranscriptLookupIsRelaunched`).
   `"stored_path"` (`harness.LookupStoredPath`) is for an agent that mints
   its own id and whose transcript path comes from a hook: the row's stored
   path is all there is to look at, on both sides. With no path, or nothing
   at it, a relaunch or a wake forgets the id and starts fresh with the third
   sentence above (`conversationToResume`, `rowToLaunch`), said only once the
   run is up and only while the row is still at that launch's `launch_gen`.
   When another launch or a hook changed the row meanwhile, nothing is
   forgotten or said: another conversation on the row (or the same one with
   its transcript at another path) is resumed, and otherwise this launch
   starts nothing and leaves the row to the newer one (`ErrRelaunched`,
   `openedElsewhere`), whose own start may still fail. The conversation found
   gone is never resumed. On the Desktop an open of a row whose open or launch
   is already under way there only focuses it, with no new `launch_gen`
   (`TerminalCenter.takeOpen`). An open
   that only adopts the run also moves `launch_gen`; if it comes before the
   sentence is written, the sentence is lost. A path that
   could not be looked at counts as there. With no id the launch leaves the session
   flag out (`sessionagent.FlagLaunchCommand`, `DataSessionAgent.flagScript`).
   An agent that may ask in its terminal before its first hook (sign-in,
   folder trust) sets `SessionCaps.StartPrompts`: the Desktop says "May be
   waiting in the terminal" instead of "Running" until the run's first hook;
   lines are held until then for every agent anyway. The AI title of such
   a row is asked for once its hooks reported a turn
   (`TerminalCenter.mayHaveOwnerText`); the module's `Transcript(row).OwnerText`
   gives the owner's words, from `Row.Dir` (`harness.SessionDir`) when the
   agent's chat is kept in Watchtower's own folder of the row.

## An LLM transport

A new LLM harness writes nothing by hand in `internal/providers`,
`internal/providers/transport` or `cmd/transport_wiring.go`: HARNESS-03 keeps
its name out of them. (The rows of `claude`, `codex` and `ollama` there are
older than the mechanism below.)

1. **Provider row**: the module implements `harness.ProviderRow` (display
   name, kind, default models, report names, subscription). `make gen-agents`
   writes the rows of all such modules, each with the module's id and its
   `Caps().LLM`, into `internal/providers/caps/module_rows.json`. The provider
   registry and the capability table embed that file, because they sit below
   the modules and must know every provider in a binary that links none. A
   stale file fails `TestGenAgentsUpToDate` and `make gen-interface-check`; a
   broken row, or a second row for an id, stops the program at start. In a
   merge conflict take either side whole and run `make gen-agents` again.
   Generated rows come after the older ones and have `RevisionWhenUsed`.
   A provider whose runs draw on the owner's own plan fills `Subscription`
   (agent name, plan, usage limits): the background-AI consent text
   (`watchtower ai background allow`) reads it; a model server leaves it nil.
2. **Capabilities**: `Caps().LLM` as a literal in the module, never read back
   from `internal/providers/caps` (its table is generated from it).
   `ReadFolder` stays `caps.ReadFolderNone` until the steps of "Reading a
   folder" below are done.
3. **Factory**: the module implements `llmclient.Builder`
   (`internal/harness/llmclient`): `NewGenerator`, `NewQuerier` (also behind
   the chat's turns) and `NewAgentClient` (an automation's `agent()`, always a
   background role), each from the neutral `llmclient.Options`. The factory
   (`transport.constructors`) and cmd's wiring (`wirings`, through
   `moduleWiring`) take every registered builder. Two transports for one id
   panic at start; a module without a builder stays `ErrUnwired`.
   `internal/harness/copilot/clients.go`, `internal/harness/opencode/clients.go`
   and `internal/harness/agy/clients.go` are the examples. An LLM call must
   not take in the owner's own MCP servers, hooks or saved approvals of that
   CLI, nor leave its prompt on disk: Copilot gives every call a home of
   its own and removes it (`private_home.go`). A permission request gets a
   refusal, and a refused turn is an error, never an empty or half answer.
   Our MCP server may run unasked, since its write tools only file a proposal
   for the owner's card (AGENT-01). A CLI can answer without our tools when
   that server did not start: `watchtower mcp --ready-file <path>` creates the
   file at the MCP handshake, and Copilot fails a call without it
   (`tools_not_started`). What a CLI
   keeps in a cache of its own counts too: Copilot's tool cache is turned off
   (`childEnv`, [files-outside-db.md](files-outside-db.md)).
   `Options.ConnectionTest` marks `ai test`, which runs before a workspace
   exists.
4. **Failures**: a classifier that types its failures
   (`providers.Failure` categories, each mapped by `chat.CodeForFailure`);
   the suite's `fail-*` cells prove it.
5. **Policy**: the organization policy's `AllowedAIProviders` knows the id
   (`internal/policy`, with its Swift twin over `policy_cases.json`).
6. **Contract suite**: suite rows (`adapters` in `internal/transporttest`)
   whose levels together cover every LLM scenario at batch, stream and
   chat, then `-update` the golden.
7. **Desktop**: `ai models --json` carries the row, so Settings' picker,
   the chat's menu and the display names follow. `AIProvider` has no case
   to add: its values are the registry's `roles.llm` rows
   (`AgentRegistry.llmRows`, from `agents --json`), and the tests' named
   constants (`AIProvider.<id>`, `AgentFixtures.llmProviders`) come from
   the generated `AgentFixtures.generated.swift` (`make gen-agents`). Add
   the name to `AIModelCatalog.fallbackDisplayName`
   (`ProviderCatalogRegistryTests` and `AIProviderTests` fail until
   they match the Go-written `ai_models_capabilities.json`, regenerated by
   `go test ./cmd -run TestAIModels_JSONCarriesCapabilities -update`).

### Reading a folder

Code questions, "Not clear?", the decision's Discuss, the Branch reviewer, the
spec review and its Discuss threads need a provider that reads a folder.
`Caps().LLM.ReadFolder` says how:

| Value | Who | How |
|---|---|---|
| `tools` | Claude | the CLI's own Read, Grep, Glob, LS, cwd = the folder |
| `shell_sandbox` | Codex | its shell under a read-only sandbox |
| `folder_tools` | OpenCode, Antigravity, GitHub Copilot | Watchtower's own `folder_list`, `folder_search`, `folder_read`; the CLI's file and shell tools closed |
| `none` | Ollama | reads no folder |

A new CLI harness takes `folder_tools`, so that what may be read is decided by
our code and not by that CLI's rules (LLMTRANSPORT-02).

**The server.** One `watchtower mcp` per folder turn, with one of two command
lines and `--ready-file <path>`. Any other flag of `mcp` itself is refused by
name (`checkMCPFolderFlags`, `cmd/mcp_folder.go`); the global flags (`--config`,
`--workspace`, `--provider`, `--verbose`) are not checked and mount no tool:

- `mcp --read-folder <folder> --db-path <db>`: the folder tools and Watchtower's
  read-only tools. No write tool, no proposal, no Quick Connection.
- `mcp --read-folder <folder> --folder-only`: the folder tools alone, with no
  config and no database (the spec reviewer, and any call with `NoMCP` or
  without a database).

**To switch it on:**

1. `NewQuerier` and `NewAgentClient` honour `Options.ReadFolder` and `NoMCP`;
   `MaxTurns` is `NewAgentClient`'s alone. The modules pass the
   folder on with their client's `SetReadFolder`. A folder call then has exactly
   one MCP server entry, one of the two above (`acpkit.ToolServerArgs`); it leaves the caller's extra server flags (`SetMCPArgs`) out,
   uses no gate and no kept session, and does not start the CLI in the folder,
   so the folder's own config and instructions are not loaded.
2. The CLI's own file, shell and web tools stay closed, as in every call.
3. Pass `--ready-file` to the server. It creates the file at the MCP handshake
   and holds a lock on it while it serves. At the end of the turn, **before**
   the agent is closed (closing it ends the server too), call
   `acpkit.ToolServerAlive(readyFile)`. `ErrToolsNotStarted`, `ErrToolsStopped`
   and a check that failed each make the turn a `transport` failure, never an
   answer; `acpkit.ToolsLost(err, "<product name>")` is its text for the owner. The first failure of the turn stays its reason. The check sees that
   moment only: a server that died and was started again passes.
4. Set `ReadFolder: caps.ReadFolderFolderTools` and run `make gen-agents`, then
   regenerate `ai_models_capabilities.json` (item 7 above). The Desktop, the
   router and `ai query --read-folder` read the capability, so they need no
   change.
5. The suite's cell `llm/stream/read-folder` must pass; a harness without the
   capability lists it in its conformance row as unsupported, with the reason.
6. Write the module's `folder_test.go` after those of `internal/harness/opencode/`,
   `internal/harness/copilot/` and `internal/harness/agy/`: the one server entry with and without a
   database, tools that never started or died on the way
   (`TestOpencodeFolder_ToolsMustLiveToTheEnd`,
   `TestCopilotFolder_ToolsMustLiveToTheEnd`,
   `TestAgyFolder_ToolsMustLiveToTheEnd`), the first failure, the call's
   profile. `TestSpecReviewModuleClient` checks the spec reviewer's options.
7. **The live tests.** Add `folderlive_test.go` with two tests. Both start the
   real CLI and are skipped unless the variable names the harness:
   `WATCHTOWER_LIVE_FOLDER=<id> go test ./internal/harness/<id> -run TestFolderLive -v -count=1 -timeout 45m`.
   - `TestFolderLive_ServerLifetime` over `acpkittest.NewFolderLive`: does the
     CLI keep an MCP server until its process ends? Step 3 rests on that.
     Copilot's and agy's run on the owner's account, OpenCode's signed out against a local
     stub model.
   - `TestFolderLive_Turn` over `acpkittest.FolderTurns`, whole turns through
     the module's client on a throw-away repository, on the owner's account. A
     call of any tool but the three fails every turn. `files`: the answer has all
     four marker words spread over one page of the full 16 KB, so a cut in the
     middle shows too; an ignored file and a link leading out are refused, and
     their text is in no tool result the client got and not in the answer; a call
     too many fails it. `short`: a turn without a tool call. `long`: several
     calls and a long answer, the server alive at its end. `cancelled`: a cancel
     is reported as one, and neither the CLI nor the server is left.

   Keep `ReadFolderNone` until both have passed:

   | Outcome | What follows |
   |---|---|
   | Both pass | Switch the harness on (step 4) |
   | The CLI ends the server before the turn is over | Step 3 would fail good turns: stop the wiring and change the check first |
   | The CLI cuts the 16 KB result | Lower `foldertools.MaxResultBytes` to what arrives whole on every CLI, then run again |
   | The text of a forbidden file comes back | No merge until the cause is fixed |
   | The CLI is not signed in, or the run cannot be done | The code may merge with `none`; the task stays open |

**In the chats.** A folder turn on a provider without `chat_gate` has no write
tools and no Quick Connections (`ChatSurfaceSpec.turnToolMode` on the Desktop,
`folderDropsChatTools` in `cmd/generator.go` for a routed turn). "Not clear?",
the Branch reviewer and the spec review's Discuss lose their proposals this way
on OpenCode, Antigravity and Copilot, as on Codex; the read-only Watchtower tools stay.

**What the tools show** (`internal/foldertools` over `codewalk.StrictFiles`):
text files of at most 5 MB. In a repository the names are git's: tracked, or
untracked and not ignored. Elsewhere they are the folder's own. Left out are the
build and tool names of `codewalk`'s `hiddenNames` (`.git`, `node_modules`,
`.build`, `DerivedData`, `.idea`, …), also when tracked; links, though
`folder_read` follows one to a listed file; and the account's credential files
(`chatsandbox`'s list: `~/.ssh`, `~/.aws`, …) with the sign-ins of other coding
agents (`chatsandbox.AgentSignIns`, for these tools only: the sign-in files in
`~/.claude`, `~/.codex`, `~/.copilot` and `~/.gemini`, whose skills and
instructions stay readable, and all of OpenCode's data folder). A new harness that
keeps a sign-in in a file adds it there. Other dotfiles show: a `.env` that
git does not ignore is readable. One result holds at most 16 KB, because
Copilot CLI writes a tool result over 20 KiB to a file and shows the model only a
preview; `folder_read` cuts a line at 2,000 characters.

**Known limits:**

- **Nested repositories.** Files of a submodule or a nested repository are
  neither listed nor readable, also when the opened folder is itself in no
  repository: in a folder of repositories only the loose files show.
- **Letter case.** Names are compared byte for byte with git's. When the opened
  folder is below the repository's root and its letter case on disk differs from
  the one git recorded (`src` on disk, `Src` in git), its tracked files are
  missing and only new ones show. Opened at the root, the same files are listed
  under git's spelling, and only that spelling is read
  (`TestStrict_FolderInAnotherLetterCase`).
- **Swap and restore.** One swap and restore of a file, or of the whole folder,
  within one call is not seen. It takes write access to the folder or its
  parent. For a replaced folder the text can then come from an ignored file of
  the opened folder, never from outside it.
- **Credentials reached by links.** A credential file that lies in the folder
  because a secret folder links to it (`~/.aws/credentials` as a link into a
  dotfiles repository) is found and not shown. It is not recognised when the
  link is more than one level inside the secret folder; when the link spells the
  name in another Unicode normalisation; or when the target is in a folder macOS
  protects (`~/Documents`) and the opened folder is not inside that one. So with
  `~/Documents` itself or the home folder opened, such a target is not
  recognised, and neither is one at the end of a chain of links that passes
  through another folder of `~/Documents` than the opened one. Links are not
  followed there because that would raise a macOS privacy prompt.
- **Moved agent folders.** `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`,
  `GEMINI_CLI_HOME`, `OPENCODE_CONFIG_DIR` and the `XDG_*` folders are followed
  only when the server's environment has the variable, so a harness adds
  `chatsandbox.MovedAgentFolders` to the server's entry. Watchtower started from the Dock does not have one that is set only
  in the login shell. A key written into another file of an agent
  (`opencode.json`, `config.toml`) is not recognised.

## Lessons from Copilot

What the third session agent taught ([copilot-harness.md](copilot-harness.md)). Check
each point against a live CLI before the module is designed.

- **A user-level hook file is shared.** It fires in every session of that CLI,
  ours or not: outside a Watchtower terminal each hook must do nothing, and a
  hook that fails must let the agent go on (`|| true` and a time limit). Own
  one file by name, replace only the shapes we shipped (keep the list,
  `earlierHookFiles`), and leave any other content alone with
  `harness.ErrHooksForeign`. Publish it with a hard link, not a rename: a
  file that another tool made meanwhile then wins.
- **A foreign harness can fire Claude's hooks.** Copilot also runs the hooks of a
  trusted folder's `.claude/settings.json`, so each event came twice. The
  module says so (`RunsForeignHooks`); the launch puts its row id in
  `WATCHTOWER_FOREIGN_HOOK_ROW`, and the other modules' handlers do nothing for
  that row. The CLI's own variable (`COPILOT_CLI`) is no such marker: a
  Claude Code session started from inside Copilot inherits it.
- **A session folder is no proof of a session.** Copilot makes it at startup,
  before any prompt, and then refuses to resume it. Find the file that only a
  real turn writes (`events.jsonl`).
- **Our own run mark decides resume.** The mark a hook leaves on the row
  (`agent_turns.since`, or a stored transcript path) comes before anything on
  disk: a home can be moved, not mounted or unreadable. The disk only
  answers for a row with no mark, and "could not read" is not "never ran".
- **The CLI has caches of its own.** Copilot keeps the tool lists of MCP servers
  on disk; session launches turn that off as LLM calls do
  (`COPILOT_MCP_TOOL_CACHE=false`). List the CLI's home before and after a run.
- **The app does not see the owner's shell variables.** A home set in a shell
  profile is known only to a login shell. Ask it once per launch, with a time
  limit, and print the value between two marks, since a profile can print
  too. No answer pins nothing. Inside one of our own sessions the
  variable is our pin, not the owner's choice, so ignore it there.

## The conformance row

Every harness module (`internal/harness/<id>`) is also a row of the
conformance suite (`internal/harness/conformance`): the same cells for
every module, for each facet it implements. The transport half is the
contract suite's own result, read from its `matrix.golden` (`llm/<level>/…`,
`session/…`; a module whose suite rows carry other names lists them in
`testdata/conformance/transport_rows`; a row belongs to one module only).
Phase 0 reads that result rather than re-running the scenarios through the
module, because three of the modules build no clients of their own
(`llmclient.Builder`); the transport suite pins the golden. Around it the suite runs typed
failures from recorded output (`failure/<kind>`, through the module's
`ReplayFailure`), the session feed on a recorded transcript (`feed/…`:
whole, cut mid-line, an unknown record, and `feed/silent-turn`: the last
answer made blank, or one of the module's `SilentReplies`, leaves no entry;
`feed/format-version` is a gap
every module whose transcript `internal/sessionfeed` parses declares, since
that feed has no transcript format version and an "unsupported format"
entry would be a visible change outside phase 0; a module that reads its
chats itself, `sessionfeed.PulledFeed`, must pass it on
`feed/newer-format.jsonl`, and has `feed/cursor-resume` and `feed/seq-gap`
too, the lost record fetched from a CLI that prints `feed/export.json`), recorded plan usage
(`planusage/buckets`, through `ReplayPlanUsage`) and setup (`setup/…`).
A cell either passes or is named in `Caps.Unsupported` with a reason; an
undeclared gap, a declared cell that passes and an unknown name all fail.
A module without the `PlanUsage` facet has no plan-usage cell, but may declare
`planusage/buckets` with the reason it has no plan limits (OpenCode does).

1. Add `func TestConformance_<id>(t *testing.T) { runModule(t) }` to
   `internal/harness/conformance/conformance_test.go`
   (`TestConformance_EveryModuleHasARow` fails until you do).
2. Record the fixtures under `internal/harness/<id>/testdata/conformance/`.
3. Declare what it cannot pass in `Caps.Unsupported`, then
   `go test ./internal/harness/conformance -update` and review the
   `cells.golden` diff.

## The registry on the Swift side

`watchtower agents --json` (`internal/harness/agentsjson`, `cmd/agents_registry.go`;
spec "Data to Swift") prints one document `{v, default_agent, default_provider,
primary_agent, primary_provider, harnesses[]}` built from the registered modules only.
`default_agent`/`default_provider` are the owner's configured defaults (`workbench.default_agent`,
`ai.provider`; an unknown configured id stays as written, refused where it would start);
`primary_agent`/`primary_provider` are the registry's first session agent and first LLM
provider, whatever is configured — what the Desktop reads where it once named Claude Code
(`AgentKind.primary`, `AgentRegistry.primaryProvider`). Each row: descriptive row, roles, caps,
`setup`, session profile, `launch_pending`, launch recipe, plan-usage row, copy and `tool_classes`
(tool name → neutral class). The bare `agents` command skips the root's schema check
and opens no database. `setup` is `{found, path, version, install {brew_cask, npm,
native}, login {argv}, auth {state, detail}}`: `install` comes from `Setup.InstallRecipe`
(null for a way the module does not offer), `login.argv` is `Setup.LoginArgv` as the
module declares it, command name first, with no binary lookup; `version` and
`auth.detail` are null (nothing probes them yet). `found`, `path` and `auth` are the
live document's only: every module's `Setup.Binary` first, all of them at once, then one
`AuthStatus` each, at once too (so both read the `Env` only and are safe to call from several
goroutines), under
one shared 10 s budget (`authBudget`), which the lookups spend nothing of: a probe past it
reads `unknown` and the other rows stay. The `agents` command alone caps the login shells of
its lookups, through `Env.LoginShell`: a module whose lookup runs one passes that limit to
`harness.LoginShellPATH` or `LoginShellWhich`, which kill the shell with its process group after
`harness.LoginShellTimeout` (5 s) or when the command's context ends; it then reads as a failed
lookup, and the module keeps no answer of a limited lookup. Without a limit (the daemon, every
start) Claude Code's and Codex's lookups wait for the shell however slow the profile is;
Copilot's and OpenCode's have the 5 s everywhere. The login shells of one document's lookups take at most
`lookupLimit` (30 s: five, one after another; the lookups run at once, and OpenCode's `--version`
calls come on top, see the constant's comment); a module that adds a login shell raises it, and the Desktop's
`AgentRegistryLoader.timeout` (45 s) stays above both sums.
`AuthStatus` may start the module's CLI; `--skip-auth` leaves out that sign-in question
(`auth`), the rest of the document unchanged. The lookup `Setup.Binary` may still ask a
CLI its `--version` (OpenCode does, to skip v1), so `--skip-auth` is not "starts no CLI". The
Desktop loads the registry with `--skip-auth` (`AgentRegistryLoader`): it reads no sign-in
state from here. `launch_pending` is the reason of
`harness.LaunchPending`, `""` for an agent that can start: the Desktop's choice lists offer
only `AgentKind.launchable`, and a configured default that is pending is refused with the
reason, never run as another agent. The same
document without them is bundled as `agent_capabilities.json`
(`make gen-agents`; `TestGenAgentsUpToDate` and `make gen-interface-check` fail on a
stale copy). The same command writes `SignInCommands.generated.swift` in
`WatchtowerChatText`: the command the chat's "not signed in" error names
(`harness.SignInCommand`, the module's `LoginArgv`).

Tool classes replace tool-name checks. The Inbox approval wire (`api.Approval.tool_class`)
always carries the class (`""` for none); only an older tower omits it, and the reader
then falls back to the bundled `tool_classes` and fails closed (a must-see row with no
Retry). The chat feed's `FeedAction.tool_class` is omitted for a tool with no class.
The stored SQL that singles out connector calls (`db.AwaitingOwnerClause`, the stale
sweep, the approvals queries) reads the names `internal/harness/all` registers into
`db.RegisterConnectorCallTools` at init; with nothing registered a connector row is an
ordinary row. `ai session`'s gate stores the tool of the one module whose caps carry
`AssistantConnectors` (`harness.AssistantConnectorCallTool`). JSON rows that carried
`claude_ai_tools` also carry the neutral `assistant_connectors` with the same value
(`caps.Capabilities`, `chatengine.RoutingProvider`); the old key stays for older readers.

A harness with its own plan usage needs no host change (`agy` is the example):

- The module implements `harness.PlanUsage`, sets `Caps.Quota` (and `Caps.LLM.Quota`) and
  fills `plan_usage` in its presentation: title, messages, layout `grouped`, storage
  `legacy`, `optional` when most owners do not have its CLI.
  `planusage.ModuleSources` then gives it a poller, a `usage plans` source and a lock file;
  the `--provider` help comes from the same list.
- Buckets carry namespaced keys (`agy:5h`) and the window's length (`UsageBucket.Window`).
  The compact layout reads the keys `session`/`weekly_all`, so it stays Claude's.
- A failure is an `OperationError` with a code from `internal/planusage/codes.go`. A new code
  goes there and into `PlansOperationError.codes` in Swift
  (`TestPlanUsageCodes_SwiftPublicSetMatches`).
- `plan_usage.notify` stays off: only one row may notify (PLANUSAGE-03).

## Lessons from OpenCode

- **A plugin as the signal source** works for an agent with no shell hooks, but
  it can lose events, fail to load or be replaced by an update. It needs a
  "lost" state that holds every line, a mark of the run that does not depend on
  the plugin, and a capture for each tool name before the guard may trust it
  (`Caps.HookPlugin`, `Caps.Unguarded`, item 5 above).
- **A feed from an event log** (`sessionfeed.PulledFeed`) for an agent with no
  transcript file: the log is append only with a sequence number, a gap or a
  cut falls back to the agent's export, and the reader writes neither.
- **Pulled facet methods** (`agentlog.AnalyticsPuller`, `PulledFeed`,
  `sessionfeed.Dropper`): the host asks the module for data instead of reading
  files. The module bounds each pull in time and size, opens no transaction and
  writes nothing. For analytics the host (`agentlog.Scan`) stores each
  returned batch in its own short transaction, which compares that cursor's
  revision (`ApplyPulledBatch`).
- **A session without hooks that can add text** gets the board brief and the
  owner's session instructions only through its `SessionPreparer`: write
  `PrepareInput.Brief` to a file its own config names, as OpenCode does. When a
  hook can add text, implement `harness.BriefInjector`, as Antigravity does.

See [opencode-harness.md](opencode-harness.md).

## Lessons from Antigravity

See [agy-harness.md](agy-harness.md).

- **The harness may pick the conversation id.** Take it, with the transcript
  path, from the hooks, and move the row when it changes. Check what resume
  does with an unknown id: agy silently opens an empty conversation, so look
  for the stored transcript first and start fresh when it is gone. A resumed
  run may send no start hook at all.
- **Check each parity row with a test that names it.** The rows "launch with
  brief" and "the brief's folder list" were marked "same" while no hook gave the
  brief to agy: `-i` carries the launch prompt, which is another text.
- **No permission event means an open-tool-call hold.** A prompt no hook
  reports can be on screen while any tool call is open, so keep the Return of a
  typed line until none is (`terminal_sessions.agent_open_tools`), a
  subagent's calls too. Then decide what closes a call that sends no end event
  (denied, declined, interrupted, the process gone).
- **Hooks in a project file** fire for every run of the CLI in that folder. Each
  command does nothing without `WATCHTOWER_TERMINAL_SESSION_ID` and never fails
  the agent. Merge our entry beside the owner's, leave a malformed file alone,
  and remove only what we wrote.
- **Model calls may need a private root,** also when the CLI has no
  switch per call for MCP servers and history. When it cannot be made, refuse
  the call (`capability`): never use the owner's root or another provider.
- **On This Mac Only.** Keep the harness out of `config.DefaultFallbackPeers`,
  so ticked data never goes to it (`providers.TakesTicked`). Each Watchtower
  server the module starts must judge by the same config file: pass `--config`
  and `--workspace` on (`acpkit.ConfigScope`; a file-only server runs with
  `--folder-only` and needs neither), or let the server inherit
  `WATCHTOWER_CONFIG_PATH` from the session.
