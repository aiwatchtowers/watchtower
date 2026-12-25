# Adding a harness

A harness is either an **LLM transport** (a provider Watchtower calls for
text, tools and chat: today claude, codex, ollama, opencode) or a **Workbench session
agent** (a coding agent a terminal session runs: today Claude Code,
Codex CLI and OpenCode). Each starts from one registry entry. The checklist below is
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
   An agent whose hooks run in a plugin of ours, loaded into each session,
   sets `Caps.HookPlugin` (with `LaunchHooks`). Three things follow: a stop
   hook that recorded nothing exits non-zero, never 2, so the plugin can
   retry (every other agent's hook exits 0 as before); only such an agent
   may call `permission-evaluate`, whose silence means "ask the owner"; and
   Watchman takes a session only after a `session-state` hook of its plugin
   came in since the launch (`db.SilentHookPlugin`). That heartbeat counts
   only with `harness.Event.ToolGuard`, the plugin's word that its hook
   before a tool is registered; the state is recorded without it too. The
   heartbeat is written once per run. Its `Normalize` maps only the tools a
   capture shows; an unknown one sets `harness.Event.UnreadTool`, which an
   armed session is denied. `Caps.Unguarded` stands beside `HookPlugin` until
   the tools an agent needs are mapped, and its refusal comes first, since a
   restart would not help. OpenCode is there today: only its `shell` tool is
   mapped (#3542). The state writes of such an agent order by time: the
   run marks itself before its agent starts (`workbench run-started` in
   `harness.LaunchExportsEnv`, `db.StartHookPluginRun`, which clears the
   state and refuses a row that is gone, being deleted or on another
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
6. **Schema**: nothing. Since migration 00255 `terminal_sessions.kind`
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
   servers for the user), `CoachFolders` (a `Coach` whose files are plain
   `AGENTS.md` and `skills/<name>/SKILL.md` in its own folders: name them, and
   the coach's and the tuning session's destinations need no code of their
   own; the Desktop's labels and the pinned set of
   `TestCOACH01_HarnessDestinationsArePinned` do), and `Analytics.AnalyticsReport` (the report's
   per-agent advice text and cache rule).
11. **Swift**: the Desktop's `AgentKind` case (in the registry's order) and
   its session adapter (`WatchtowerCore/SessionAgent/`, the one exhaustive
   switch in `AgentKind.session`), and the Kit's
   `TerminalSessionState.Agent.knownValues` (the `wire_agent`). Copy the
   fixture into the Kit's Resources. `AgentKindRegistryTests` (Desktop) and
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
3. **Factory**: the module implements `llmclient.Builder`
   (`internal/harness/llmclient`): `NewGenerator`, `NewQuerier` (also behind
   the chat's turns) and `NewAgentClient` (an automation's `agent()`, always a
   background role), each from the neutral `llmclient.Options`. The factory
   (`transport.constructors`) and cmd's wiring (`wirings`, through
   `moduleWiring`) take every registered builder. Two transports for one id
   panic at start; a module without a builder stays `ErrUnwired`.
   `internal/harness/opencode/clients.go` is the example.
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
whole, cut mid-line, an unknown record; `feed/format-version` is a gap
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
`setup`, session profile, launch recipe, plan-usage row, copy and `tool_classes`
(tool name → neutral class). The bare `agents` command skips the root's schema check
and opens no database. `setup` is `{found, path, version, install {brew_cask, npm,
native}, login {argv}, auth {state, detail}}`: `install` comes from `Setup.InstallRecipe`
(null for a way the module does not offer), `login.argv` is `Setup.LoginArgv` as the
module declares it, command name first, with no binary lookup; `version` and
`auth.detail` are null (nothing probes them yet). `found`, `path` and `auth` are the
live document's only: one `Setup.Binary` and one `AuthStatus` per module, all modules asked
concurrently (so both read the `Env` only and are safe to call from several goroutines).
`AuthStatus` may start the module's CLI; `--skip-auth` leaves out that sign-in question
(`auth`), the rest of the document unchanged. The lookup `Setup.Binary` may still ask a
CLI its `--version` (OpenCode does, to skip v1), so `--skip-auth` is not "starts no CLI". The Desktop loads the registry with `--skip-auth`
(`AgentRegistryLoader`): it reads no sign-in state from here. The same
document without them is bundled as `agent_capabilities.json`
(`make gen-agents`; `TestGenAgentsUpToDate` and `make gen-interface-check` fail on a
stale copy).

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

A harness with its own plan usage (a third plan-usage module) also touches two places
phase 0 leaves fixed:

- `watchtower usage plans --provider` (`cmd/usage_plans.go`): its help names Claude and
  Codex only; the new id goes into the help and its tests.
- The compact layout reads the window keys `session`/`weekly_all` (`internal/planusage/menubar.go`,
  the Desktop's compact panel); a module with other windows brings namespaced keys and
  their readers.
