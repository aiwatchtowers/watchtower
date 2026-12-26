# Behavior Inventory — On This Mac Only (LOCAL)

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from the owner.
>
> AI assistant: before you add an AI call, a read tool, a command that prints
> synced text, or a path that hands text to a model, read this file. A new one
> of these is not finished until it is classified (LOCAL-02).

**Module:** `internal/localonly/` (the guard), `internal/digest/local_calls.go` (the table of AI calls), `internal/ollama/local.go` (is it on this Mac), `internal/config/local_only_*.go` (setting and marker), `internal/daemon/local_outage.go` and `internal/db/ai_local_outage.go` (how long the model has been missing, what was sent), `internal/tools/rawtext.go` and `internal/tools/company_data.go` (read tools), `internal/kb/hidden.go` (search), `internal/chat/local_turns.go` (chat history), `cmd/local_only*.go`, `cmd/ai_local*.go`, `cmd/raw_sources.go`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/LocalOnly*.swift`. Feature note: [docs/features/local-only-raw-data.md](../features/local-only-raw-data.md). Specs: `docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md`, `docs/superpowers/specs/2026-12-25-local-llm-setup-design.md` (exception 7).

"Ticked source" below means Slack, Email or Meetings chosen in On This Mac Only while its switch is on. "Raw text" is what the source delivered: Slack messages, mail subjects and bodies, transcripts. Who sent a message or a mail (a name or an address) is not raw text: chats, agents and tasks may show it. Summaries, digests, ideas, tracks and recaps made from it are not raw text, also when they quote it.

## LOCAL-01 — Raw text of a ticked source never goes to a cloud model

**Status:** Enforced, with the exceptions below

**Observable:** While a source is ticked, no AI call Watchtower makes on its own, no chat turn, no read tool of a chat or an agent and no command run by an agent hands that source's raw text to a model that is not on this Mac. The call runs on the local model, or it waits, or the text is left out and the reader is told so. There is no silent fallback: a model that runs in the cloud, too small a context, battery power, an organization policy or settings that cannot be read never send the call to Claude or Codex, and a missing server or model does so only under exception 7. The setting is read before each call, tool call and turn, so a tick holds from the next one on. Settings that cannot be read, or that were lost after the switch was on, count as every source ticked.

**Mechanism:**

- *Calls.* Every factory built on `routedGenerator` returns `localonly.Wrap`; the ask guard, the coach and Watchman call the cloud directly, and their calls hold nothing raw (`TestLocalCalls_UnguardedCallersSendNothingRaw`). The guard reads the setting, looks the call's tag up in the table and sends it to the local model when its row names a ticked source (or when the caller says so with `digest.WithRawSources` / `digest.WithCarriedSources`). A call whose row is empty but which carries ticked text is refused (`CloudOnly`). A prompt shortened for the local model never goes to the cloud (`localonly.WithShortened`).
- *On this Mac.* Two checks before each try: the server's address is a loopback address, and Ollama does not mark the model as one it runs in the cloud. The request uses no proxy, follows no redirect and is dropped unless the peer it connected to is on this Mac.
- *Lost settings.* `config.yaml.local-only` marks that the switch was on ([files-outside-db.md](../features/files-outside-db.md)). Only a written "off" removes it.
- *Sending by choice (exception 7).* The daemon alone counts how long the model has been missing (`OutageWatch`, `ai_local_outage`). The guard sends only while that count is open for the same server and model, and right before a provider gets the text `cloudSend.check` reads the setting, the count and the provider again and writes the entry to `ai_local_sent`. Without the entry nothing is sent.
- *Chats and agents.* Raw read tools refuse or filter (`tools.RawText`), Knowledge search leaves out documents with ticked text (`kb` hidden sources), Slack Live and the claude.ai Slack and mail connectors are off, and answers of a local model are left out of what a cloud model is sent.

**Exceptions, all told to the owner in the guide's privacy page:**

1. Summaries and everything else already made from the raw text, their quotes included.
2. What was sent before the source was ticked, and a turn, call or session that was already running then.
3. What the owner types, pastes or presses for, what an automation of the owner writes into an idea, a track, a target, a reminder or an ask, numbers, dates and yes/no values a recipe keeps in its state, and a target that already holds message text.
4. Quick Connections and an automation's own `mcp()` and `shell()` arguments: they go to the server or command the owner gave them to.
5. An agent that works around the rules: one that clears its environment markers, names another config file or opens the database itself. The rules keep text out of the ordinary paths; they are not a sandbox.
6. An always-on host with an older build, which ignores the setting, and a change that has not reached the host yet: one made while the Mac is offline, or just before it sleeps.
7. The owner's choice to send. If the owner set "When the local model is unavailable" to **Send to Claude or Codex**, and the local server or the model has been missing for 30 minutes without a break, a call Watchtower makes itself (background work, a pressed button, an automation's `llm()`) goes to Claude or Codex with its raw text. Missing means that nothing listens at the address or that the server itself says it does not have the model. The default is to wait. Each such call is recorded before it is sent (time, kind of work, sources, provider, no text) and shown to the owner. Chats, agents, their tools, images and the always-on host have no such exception, and an organization can forbid it.

**The owner's always-on host** counts as the owner's own computer, not as an exception: raw Slack messages and mail are copied to it (transcripts never are), and the setting goes with them in the `config` record. There the work of a ticked source runs on that host's own local model, or waits.

**Why locked:** The owner ticks a source because its text may not leave this Mac. One path that quietly falls back to the cloud breaks that promise, and nobody would see it happen.

**Test guards:**

- Guard: `internal/localonly/select_test.go`: `TestGuard_StaysLocal`, `TestGuard_SettingIsReadForEveryCall`, `TestGuard_UnreadableSettingMeansNoCall`, `TestGuard_ShortenedTextNeverGoesToTheCloud`, `TestGuard_CarriedText`, `TestGuard_SelectorHandsOutGuardedGenerators`; `internal/localonly/generator_test.go`: `TestLocal_NotReadyWaits`, `TestLocal_EveryTryIsCheckedFirst`, `TestLocal_NoSchemaNoCall`, `TestGuard_AsksTheSendCheckRightBeforeEachSend`; `cmd/local_only_test.go`: `TestLocalOnlyGenerator_EveryFactoryIsGuarded`, `TestLocalOnlyMedia_HidesTickedImages`. `internal/digest/local_calls_unguarded_test.go`: `TestLocalCalls_UnguardedCallersSendNothingRaw`.
- On this Mac: `internal/ollama/local_test.go`: `TestCheckLocal_EachCloudMarkAloneIsNotThisMac`, `TestCheckOnThisMac_DoesNotFollowRedirects`; `internal/ollama/loopback_test.go`: `TestLocalRequests_NeverUseAProxy`, `TestLocalRequests_SendNothingToAPeerElsewhere`.
- Lost settings: `cmd/local_only_connectors_test.go`: `TestCurrentLocalOnly_UnreadableMeansEverySource`; `cmd/local_only_marker_test.go`: `TestLocalOnlyMarker_SurvivesARestart`, `TestAILocalSet_OnlyAWrittenOffRemovesTheMarker`; Swift `LocalOnlyMarkerTests`.
- Tools and search: `internal/tools/rawtext_test.go`: `TestRaw_EveryToolHidesTickedSources`, `TestRaw_SettingIsReadPerCall`; `internal/kb/hidden_test.go`: `TestHidden_SearchLeavesOutRawDocuments`; `cmd/raw_sources_test.go`: `TestInProcessLoops_ReadRawTextOnlyOnThisMac`, `TestMCPProcess_TickHoldsForTheNextCall`; `internal/agentloop/local_test.go`: `TestRawInput_GoesOnlyToAModelOnThisMac`.
- Chats: `cmd/local_only_connectors_test.go`: `TestLocalOnly_SessionHidesTickedConnectors`, `TestLocalOnly_SlackLiveOff`, `TestLocalOnlyBackend_RebuildsOnAChangedTick`, `TestLocalOnly_AskAndREPLRefuse`; `cmd/local_only_history_test.go`: `TestLocalOnly_ComposedTurnLeavesOutLocalTurns`; Swift `EmbeddedChatLocalTurnsTests`, `InboxCardLocalOnlyTests`, `InboxAgentButtonLocalOnlyTests`, `OutcomesLocalOnlyTests`, `MeetingChatSurfaceTests.testLocalOnlyMeetingsSendTheRecapInsteadOfTheTranscript`, `IdeaChatSurfaceTests.testLocalOnlyDropsTheQuotesOfTickedSources`, `TrackChatSurfaceTests.testLocalOnlySlackDropsTheHintToReadMessages`.
- Commands and automations: `cmd/local_only_guard_test.go`: `TestLocalOnly_PrintingCommandsUnderAgent`, `TestLocalOnly_ShellStepGetsNoRawText`; `cmd/raw_sources_agent_test.go`: `TestAutomationAgent_KeptSourceReachesNoCloudModel`, `TestAutomationAgent_RefusedAfterAPrimitiveReadKeptText`.
- What a recipe keeps, and a watch's instruction: `TestState_LaterRunKnowsWhereAValueCameFrom`, `TestState_ValueWithoutANote`, `TestState_ScriptNeverSeesTheNote`, `TestSession_RefusedAfterStateGaveKeptText`, `TestAuto08_ResumedRunRemembersWhatStateGave`, `TestRaw_WatchInstruction`, `TestRecipeRawSources`, `TestRecipeRawSources_TextKeptInState`, `TestLocalOnlyProof_WatchInstructionStaysOnThisMac`, `TestLocalOnlyProof_WatchInstructionAfterThePermissionIsGone`, `TestLocalOnlyProof_OwnWatchInstructionStaysReadable`, `TestLocalOnlyProof_RunErrorUnderAgent`.
- Always-on host: `internal/aoh/config/local_only_test.go`: `TestAOHConfigCarriesLocalOnly`, `TestAOHConfigDamagedLocalOnlyHoldsTheHostAndNothingElse`; `internal/aoh/simtest/local_only_test.go` and `local_only_mail_test.go`: every `TestAOHLocalOnly_*`; `cmd/ai_local_aoh_test.go`: `TestAILocalSet_OnTheAlwaysOnHostIsRefused`.
- Sending by choice: `internal/localonly/send_test.go`: `TestSend_OnlyWhenOpen`, `TestSend_MissingUnderTheLock`, `TestSend_NeverFor`, `TestSend_LastCheckDecides`, `TestSend_EntryBeforeText`, `TestSend_NoProviderNoted`, `TestSend_OnlyTheGuardGetsPastCheckLeaving`, `TestSend_WithoutTheLastCheckNothingLeaves`, `TestSend_TickedInTheQueueIsSentWithAnEntry`, `TestSend_CallEndsDuringTheLastCheck`, `TestSend_PlannedButBack`, `TestSend_WaitAsksNothingNew`; `internal/localonly/send_process_test.go`: `TestSendProcess_OneAtATime`, `TestSendProcess_KilledAfterTheEntry`; `internal/localonly/missing_test.go`: `TestWaiting_MissingOnlyBeforeSending`; `cmd/local_only_sending_test.go`: `TestLocalOnlySending_EveryFactory`, `TestLocalOnlySending_EntryHoldsTheOutagesOwnText`, `TestLocalOnlySending_OneOffLeafNeedsTheGuardsCheck`, `TestLocalOnlySending_WithoutTheTablesItWaits`, `TestLocalOnlySending_ProviderOfTheCommand`, `TestSend_ButtonWhileSyncIsPaused`.
- The 30 minutes: `internal/localonly/outage_test.go`: `TestOutage_OpensAfter30Minutes`, `TestOutage_OpensOnlyForItsServerAndModel`, `TestWatch_RestartsTheCount`, `TestWatch_OnlyMissingCounts`, `TestWatch_ConditionsEnd`, `TestWatch_DaemonStartClears`, `TestWatch_RowCannotBeWritten`, `TestSendingAllowed_Provider`, `TestSendingAllowed_ProvidersForbidden`; `cmd/ai_local_test.go`: `TestAILocalSet_WhenUnavailable`, `TestAILocalSet_WhenUnavailableUnderPolicy`; `cmd/local_outage_daemon_test.go`: `TestOutageHostWaits`, `TestAILocalSet_BeginsTheCountAnew`, `TestWireLocalOutage_ClearsAnOldCount`.
- End to end: a marker in every ticked source, and nothing handed to a cloud model holds it; the same run with the source unticked finds it. With sending open (`TestLocalOnlyProof_Sending*`) the marker reaches a cloud model only in calls that have an entry, and never through chats, tools, commands or an always-on host. Go: every `TestLocalOnlyProof_*` in `cmd/local_only_proof*_test.go` (`go test ./cmd -run LocalOnlyProof`); Swift: `LocalOnlyPromptProofTests`.

**Locked since:** 2026-12-24

## LOCAL-02 — Every AI call, read tool and printing command is classified

**Status:** Enforced

**Observable:** Nothing that can carry raw text exists without a written decision. A new AI call without a row in the table, a row without its sources or a reason for having none, a read tool without a raw-text mark, a Knowledge source without an origin, an automation primitive without its raw sources, or a command without a decision fails a test. At run time an unknown or untagged call counts as carrying all three sources.

**Mechanism:** `localCalls` in `internal/digest/local_calls.go` (sources or `Why`, reply shape, attempt limit); `RawText` on each `CompanyData` tool (READ-01 in [agent-actions.md](agent-actions.md)); the raw-origin list in `internal/kb/hidden.go`; the decided list of commands in `cmd/local_only_guard_test.go` and, for those that print nothing taken from synced data (`ai local models`, `pull` and `sent` among them), `cmd/testdata/local_only_silent_commands.txt`.

**Why locked:** LOCAL-01 holds only for the paths somebody thought about. This contract makes the build ask the question for each new one.

**Test guards:** `internal/digest/tier_scan_test.go`: `TestTierForSource_EveryGenerateCallIsTagged`; `internal/digest/local_calls_test.go`: `TestLocalCalls_EveryGenerateTagHasARow`, `TestLocalCalls_EmptySetHasAReason`, `TestLocalCalls_PinnedRows`, `TestLocalCalls_RawRowHasReplyAndLimit`, `TestRawSourcesFor_UntaggedSeesEverything`; `internal/digest/local_calls_unguarded_test.go`: `TestLocalCalls_UnguardedCallersSendNothingRaw`; `internal/localonly/select_test.go`: `TestSources_ConfigAndTableAgree`; `cmd/local_schemas_test.go`: `TestLocalReplySchemas_EverySchemaTagHasOne`; `internal/tools/company_data_test.go`: `TestRead01_EveryReadToolDecided`; `internal/tools/rawtext_test.go`: `TestRead01_RawMarkRequired`; `cmd/actions_registry_test.go`: `TestRead01_BuildRegistryReadToolsDecided`; `internal/kb/hidden_test.go`: `TestRawOrigin_EverySourceIsClassified`; `internal/automations/builtin/registry_test.go`: `TestBuiltin_EveryPrimitiveDeclaresRawSources`; `cmd/local_only_guard_test.go`: `TestLocalOnly_EveryCommandDecided`, `TestLocalOnly_EveryGuardedCommandHasACase`; `cmd/local_wait_test.go`: `TestLocalOnly_EveryModelCommandHasAnAnswer`.

**Locked since:** 2026-12-24

## Changelog

- 2026-12-25 (board #1370, asks #1382, #1388 and #1477): LOCAL-01 amended with exception 7, the owner's choice to send while the local model is missing; the default stays Wait, and no guard was relaxed. LOCAL-02: the commands `ai local models`, `pull` and `sent` decided. POLICY-01, POLICY-02 and LLMUSAGE-01 extended; see their files.
- 2026-12-26 (**owner approved in ask #1477**), before the feature shipped: LOCAL-01 — who sent a message or a mail is not raw text; exception 3 names what an automation writes and the numbers, dates and yes/no values it keeps; guards added for a recipe's state and a watch's instruction. `TestLocal_NotReadyWaits`: two rows wait for a reason of their own, both still wait.
- 2026-12-24: LOCAL-01 and LOCAL-02 written with the feature. Contracts of other modules amended or extended by it: MEM-04, IDEA-01, REACT-03, MEETPRIV-05, READ-01; see their files.
