# Task 10 report: phone turns and taps reach the orchestrator through the hub

**Status:** DONE_WITH_CONCERNS (the concerns are listed below; none blocks the task)

## Commits (on wt/2731-orchestrator, BASE 78635ebea)

- `5f3c6a67d fix(hub): no hot loop on a Linked error with a past-retry mark (#2731)`. This is Step 0, carried over from Task 9's review cap.
  - A Config.Linked error now backs off like any other failure.
  - The past-retry mark survives until a cycle actually tries the kind.
  - The mark also survives an epoch abort: `applied` is cleared for `rep.Unfinished` when `rep.Aborted`.
  - A deterministic test uses a fake Linked that errors N times and counts the cycles and waits. It runs on no real time and fails without the fix.
  - `TestPastRetryMarkSurvivesAnEpochAbortBeforeItsTurn` now allows at most one read per RetryFirst step.
- `a8019f125 feat(hub): phone turns and taps for the orchestrator (#2731)`.

## What changed

### `internal/hub/actions/handlers/tune.go`

- `tune_turn` takes either `conversation_id` or `context_type` + `context_id`. The context form is for `orchestrator` only.
  - Both forms, neither form, or another context type is refused with invalid_params.
- The context form checks the policy first. It then calls the tower's `chat.new` with `Context{orchestrator, id}`, using the RequestID `orchestrator-turn-<client_key>`. That call keeps one chat per workbench (`EnsureOrchestratorChatTx`).
  - A refusal from the tower becomes not_found with the tower's own sentence.
- The id form also checks the policy when the chat is an orchestrator chat.
- The `workbench_only` and `off` policies are refused with `orchestratorPolicyMsg`.
- `TuneTurn` gains `Grants` and `SentAt`; `SentAt` is the action's `CreatedAt`.
- `tuneTurnOwner` also reads `db.OrchestratorTurn`, so a resend answers the first turn, even after a Clear or a hub restart.

### `internal/hub/actions/handlers/watchman_act.go`

- Four rows are added:
  - `orchestrator.undo` and `orchestrator.confirm` need permissions and are not idempotent.
  - `orchestrator.clear` needs chat and is idempotent.
  - `orchestrator.now_refresh` needs chat and is not idempotent.
- Under any policy other than allowed, an `orchestrator.*` command is refused with the policy text and no Result.
- #2730's rows keep working under `workbench_only`.

### `nudge.go` and the Kit mirrors

- `watchman_act` and `tune_turn` nudge `orchestrator_feed`, `orchestrator_setup` and `orchestrator_chat`.
- The same change is mirrored in `ActionEffectKinds.swift` and `hub_contract_cases.json`.

### `internal/hub/tune_runner.go` and `wiring.go`

- The runner reads the device record as the child starts (`turnGrants`). The grants are:
  - typing;
  - start_sessions, which needs the owner's grant, the device's allow and typing, as session_start does;
  - permissions.
- An unlinked device, or one with nothing granted, gets `none`.
- If the device record cannot be read, `--turn-grants` is left out. The binding reads that as read-only.
- `TuneArgv` for an orchestrator turn always adds `--turn-origin phone` and `--turn-sent-at <RFC3339 UTC>`.
- `wiring.go` passes the state store as `Devices`.

### The stale-turn note: `internal/orchestrator/access.go` and `cmd/ai_query_compose.go`

- `StaleNote(sentAt)` tells the model that the turn only reads, and that the reply must end with "this was sent at HH:MM — say it again to act".
  - HH:MM is the Mac's local time.
  - If the send time cannot be read, the line has no time.
- `composeOrchestrator` appends the note when the turn is a phone turn and `TurnOrigin` answers stale.

## Tests

### New tests

- **Handlers** (`orchestrator_turn_test.go`):
  - `TestOrchestratorTurn_FirstUseCreatesOneChat`: two concurrent turns create one chat; the refusal cases are covered.
  - `TestOrchestratorTurn_ResendAnswersFirstTurn`
  - `TestOrchestratorTurn_ResendAfterHubRestart`
  - `TestOrchestratorTurn_ResendAfterClear`
  - `TestOrchestratorChat_ReachableByTurn`
  - `TestOrchestratorChatGrant_QueuedTurnRefused`
  - `TestOrchestratorPolicy_QueuedTurnRefused`
- **Handlers** (`orchestrator_act_test.go`). These use fake tower orchestrator commands, because the real ones are Task 8's.
  - `TestWatchmanAct_OrchestratorCommandGrants`
  - `TestWatchmanAct_OrchestratorRefusedUnderWorkbenchOnly`: mutation-checked, it fails without the refusal.
  - `TestWatchmanAct_StaleOrchestratorTapExpires`: one row per command, through the real processor.
  - `TestWatchmanAct_OrchestratorReplyHasNoResult`: checks both the echo and the stored `relay_processed` outcome.
- **Hub** (`orchestrator_runner_test.go`):
  - `TestOrchestratorRunner_HubTurnIsNeverMac`: covers every grant combination, an unlinked device, a read error, a nil reader, and a non-orchestrator context that gets no access flags.
- **orchestrator**:
  - `TestOrchestratorStaleNote_NamesTheSendTime`
- **cmd**:
  - `TestOrchestratorTurn_StaleQueuedTurnIsReadOnly`: runs at 11 minutes, 9 minutes and a future time, checks the note in the captured prompt, and checks the stored row's gate on `stop_session`.

### Changed tests

- `TestWatchmanAct_TableMatchesTheTower` gains an explicit check of the four orchestrator rows (rulings F6/F13). There is no `TestWatchmanAct_ClosedTable`.
- `TestTune*` are unedited.

### Runs

All green:
- `go test ./internal/hub/...`
- `go test ./internal/orchestrator ./internal/askanswer` (includes `TestWATCHMAN02`)
- `go test ./cmd -run 'Hub|Orchestrator|Watchman|MCP|LIVE01|LLMTRANSPORT|Tune'`
- `make kit-test FILTER='RelayPayloadTests|HubContract'`: 30 tests, 0 failures.
- `make lint-swift`: 0 violations.
- `make lint-diff`: 0 issues, after fixing one ineffassign in a test.

`make gen-interface-check` was not run, because no tower api type changed.

## Concerns

1. **The stale note and a Retry can disagree.** The note is decided from the compose-time flags. A Retry's MCP gate uses the original row's access, so a Retry of a stale phone turn issued fresh from the Mac would have no note but a read-only gate. The hub never sends a Retry for orchestrator turns, so this is a Mac-only edge.
2. **The runner's child events nudge only `tune_feed`.** They do not nudge the three orchestrator kinds. The action's own nudge covers the start, but a reply that ends later relies on the slices' own change detection.
3. **The tower's `chat.new` refusal always maps to not_found.** That covers both a bad workbench id and a workbench that is gone; the message is the tower's own sentence.
4. **The handler policy check is defence in depth.** The wiring builds no tune runner outside `MobileAllowed` anyway.

## Fix round 1

Inputs: `task-10-codex-1.md` (P1, 3×P2, P3) and the four Minor items in `task-10-review.md`. Every fix has a test, and each test was checked by reverting its fix (a scripted mutation per fix: all killed, none by a build failure).

| Item | Fix | Test (fails without the fix) |
|---|---|---|
| P1 | `TuneKindsTests` expects the three orchestrator kinds for `.tuneTurn` | `make kit-test FILTER=TuneKinds` |
| P2 (a) | `turnGrants` reads the device record again at spawn. A device no longer linked, or with Chat off, returns the new `handlers.ErrTuneNotAllowed`. `command()`/`Start` returns it before a slot is taken or a fork happens. `tuneTurn` maps it to `device_not_allowed` with the Chat allow step. An unreadable record still falls back to read-only (no `--turn-grants`). | `hub.TestOrchestratorRunner_RevokedChatIsRefusedAtSpawn`, `handlers.TestOrchestratorTurn_NotAllowedAtSpawn` |
| P2 (b) | `newOrchestratorChat` checks that the conversation the tower returned is still that workbench's console chat (`tuneChatFolder`, ids compared numerically). On a mismatch it answers `not_found` with "This workbench no longer exists." and starts no child. | `handlers.TestOrchestratorTurn_ResendAfterMergeMovedTheChat` (the first turn is refused busy, the chat is moved to another workbench, the key is resent) |
| P2 (c) | `composeOrchestrator` judges the access the turn row will hold. A new turn uses its flags. A Retry uses `chatstore.RetriedTurnAccess`, which follows `copyRetriedTurnTx`'s rule: the named reply's stored access, otherwise none. | `cmd.TestOrchestratorTurn_RetryOfAgedPhoneTurnIsStale` (a Mac Retry of a phone turn now 14 minutes old gets the note with the original send time and a read-only gate) |
| P3 + reviewer ⚠ | `tuneTurn` runs `orchestratorTurnRefused` before `tuneAction`/`chatGate`. It checks the context form, or reads the conversation's type for the id form. | `handlers.TestOrchestratorPolicy_WinsOverChatGate` (subtests: `ChatDeps` nil, and Tune runner nil; both forms; an Inbox Tune turn there still gets the hub's own refusal) |
| M1 | One clock. Compose reads `orchestratorTurnNow()` once (whole seconds). `beginQueryPersist` stores that reading as the row's `created_at` (`chatstore.WithClock`). The MCP gate judges the age at `created_at` (new `db.OrchestratorTurnRecordedAt`), not at `time.Now()`; an unreadable time means read-only. | `cmd.TestOrchestratorTurn_GateJudgesOnTheComposeClock`: a slow compose is simulated with the test-binary-only env `WATCHTOWER_TEST_ORCHESTRATOR_TURN_NOW` (TestMain), so the turn is 9 minutes old at compose and 12 minutes old now. The test asserts no note, `created_at` equal to the compose clock, and an open gate. |
| M2 | The shared `towerChatNew` serves both `newTuneChat` and `newOrchestratorChat`. tune_start keeps `write_failed` for refusals (`TestTune*` unchanged). The orchestrator path uses `refusalReason`. | The "bad workbench id" case in `TestOrchestratorTurn_FirstUseCreatesOneChat` now expects `not_supported` (it was `not_found`). |
| M3 | — | `TestOrchestratorRunner_HubTurnIsNeverMac` covers all 16 combinations of the four device bits against a computed expectation, plus read error and no reader. |
| M4 | — | `TestOrchestratorTurn_StaleQueuedTurnIsReadOnly` runs the real `ai query` child and then builds the gate with `checkedChatBinding` (helper `composeEnv.turnGate`). It covers 11 minutes (stale), 9 minutes, and a send time ahead of the clock. |

Report concern 1 (the note and a Retry disagreeing) is now closed by P2 (c) + M1. Concern 3 is closed by M2.

**Checks** (all on the round's tree):
- `go test ./internal/hub/...`
- `go test ./internal/orchestrator ./internal/askanswer ./internal/chatstore ./internal/db`
- `go test ./cmd -run 'Hub|Orchestrator|Watchman|MCP|LIVE01|LLMTRANSPORT|Tune'`
- `go test ./cmd -run 'Compose|AIQuery'`
- `make kit-test FILTER='RelayPayloadTests|HubContract|TuneKinds'`
- `make lint-swift`
- `make lint-diff`
- gofmt, go vet

Results are in the hand-back.

**Results:**
- Passed: hub, orchestrator, askanswer, chatstore, both cmd runs, Kit (incl. TuneKinds), lint-swift (0 violations), lint-diff (0 issues).
- **One guard fails, and the failure predates this round:** `internal/db TestLIVE01_ReaderList`. It fails identically at a8019f125, checked in a throwaway worktree. It names these chat-table readers as missing from `liveCheckedReaders`/`displayOnlyReaders`:
  - `hub/slices/sources/orchestrator.go:Read`
  - `orchestrator/commands.go:RegisterCommands`, `clear`, `confirm`
  - `orchestrator/feed.go:ChatOf`
  - `watchmangoal/goal.go:ClearTx`
  
  It also reports a stale `displayOnlyReadersAt` key. These all come from earlier tasks (4–9); nothing in this round adds a reader. The guard is untouched and is left to the controller: LIVE-01 needs a per-reader decision.

## Fix round 2

Inputs: `task-10-rereview-1.md` (Important + Minor) and `task-10-codex-2.md` (P2, 3×P3). BASE 9a32a141d; the LIVE-01 registry was left as the other agent fixed it. Each fix was checked by reverting it in a scripted mutation: every test failed without its fix, none by a build failure.

| Item | Fix | Test (fails without the fix) |
|---|---|---|
| Frozen Store clock (Important / codex P2) | The new `chatstore.WithOrchestratorTurnTime(at)` sets only the turn key's `created_at` (new turn and Retry copy). `beginQueryPersist` takes its options from `orchestratorStoreOptions()`, which no longer passes `WithClock`, so flushes, step durations and `updated_at` keep the real clock. | `cmd.TestOrchestratorTurn_StoreKeepsTheRealClock`: two deltas one `FlushInterval` apart are both on disk before the turn ends, and `created_at` equals the compose clock. |
| Unlinked told to turn Chat on (Minor) | `turnGrants` returns the new `handlers.ErrTuneUnlinked` for an unlinked device and `ErrTuneNotAllowed` for Chat off. `tuneTurn` answers `device_not_allowed` with `deviceUnlinkedMessage` ("…no longer linked to your tower — link it again to chat"). | `hub.TestOrchestratorRunner_RevokedChatIsRefusedAtSpawn` (per-case error), `handlers.TestOrchestratorTurn_UnlinkedAtSpawn` |
| Seconds truncation (codex P3) | The compose clock is no longer truncated. `orchestrator_turns.created_at` is stored as RFC 3339 with fractions (the pruning compare stays correct to within one second). | `cmd.TestOrchestratorTurn_StaleAtFullPrecision`: a turn 10 min 0.5 s old gets the note and a read-only gate. Reverting either the truncation or the storage format makes it fail. |
| Precheck outside the deadline (codex P3) | The new `tuneActionFirst` runs the policy precheck inside `withTimeout`/`await`, before `chatGate`. `tuneAction` delegates to it. | `handlers.TestOrchestratorPolicy_PrecheckInsideTheDeadline`: a policy read that panics is contained as `write_failed`, where before the fix it crashed the caller. |
| Silent timestamp failure (codex P3) | `checkedChatBinding` writes one line to `mcpStderr` for an unreadable or missing compose time and still mounts read-only. | `cmd.TestOrchestratorMCP_UnreadableComposeTimeReadsOnly` |

Checks: see the hand-back.
