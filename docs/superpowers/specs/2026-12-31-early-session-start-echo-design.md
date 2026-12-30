# Early `session_start` echo — design

**Board:** target #4097 (package A of umbrella #4084, branch `feature/session-speed-start` off `feature/session-speed`).

## Why

A session started from the phone feels slow. Three causes, all read from the code:

1. The hub's port always watches a launch for a fixed time before it answers (`sessionstart.DefaultLaunchWatch`,
   about 3 s of fixed wait, set in `sessionstart.newPort`).
2. Placement (host lease, placement lock, git status, worktree) and the launch run inside the `session_start`
   handler. A handler runs inside the processor's pass on the event lane, so every later phone action waits for it.
3. The phone's start sheet shows "Starting" until the `applied` echo **and** a live session record, and then needs a
   tap on "Open session" (`StartSessionSheet.progressButtons`).

The session's id exists much earlier: `newStart.insert` writes the row in one short transaction, before any of the
slow work. The CLI already uses this split (`sessionstart.Begin`, then a detached `Finish`).

## Goals

- G1. For a new session started from the phone, the hub answers `applied {session_id, stage: "starting"}` right after
  the row is inserted. The `read_applied` sample of `session_start` no longer contains placement, launch or the
  launch watch.
- G2. Placement, launch and the launch watch run in the background and hold neither the event lane nor the
  processor's lock.
- G3. The phone opens the session by itself when the early echo and the session's record are there. No second tap.
- G4. A start that fails after the row exists is visible inside the open session and from the start sheet.
- G5. The Mac app, the CLI, Watchman starts and the orchestrator's starts behave exactly as today.

## Non-goals

- `open_existing` (reopen or resume of a stored session) stays synchronous. It has no row to insert, so there is
  nothing to answer early; it is a separate change.
- `watchman_start` stays on its held-then-late-echo path (`withStartedSession`). Its hand-over reads the live run
  right after the launch, so it needs the synchronous start.
- The `confirm_ms` measurement on the phone belongs to package D (#4099). This spec only names the place where the
  phone confirms a start (§Phone, "Confirmation point").
- No change to `DefaultLaunchWatch`, to `session_stop`, or to the session feed (package B, #4098).

## Anti-goals

- A phone that repeats the action must never get a second session.
- A failed launch must never be silent: no session that stays "Starting" for ever after a failure the hub saw.
- An older phone build must not see a worse start than today.

## Approaches

**A. `applied` at the row, the rest in the background (chosen).** The handler answers the final `applied` echo as
soon as the row exists. Everything after it reports through the session's row (`agent_error`, the run's state), which
the phone already receives as the `terminal_session` record. `read_applied` and the phone's confirmation both key on
the `applied` echo, so both drop. Cost: the echo no longer says whether the launch worked, so the phone must read the
failure from the record, and a hub that dies mid-start needs its own recovery (§Failure paths).

**B. `held {session_id}` early, a late `applied`/`failed` echo at the end** (the `watchman_start` machinery).
Restart recovery comes for free (`running_actions` → `outcome_unknown`). Rejected: a held outcome records no
`read_applied` sample by design, the final echo still waits for the launch watch, and the phone would have to treat a
held echo of this one kind as success. It moves the wait instead of removing it.

**C. Only shorten or drop the launch watch.** Rejected: placement still runs in the handler and still holds the lane,
and the second tap stays.

## Design

### Hub

**A new request flag.** `handlers.StartRequest` gains `Early bool`: "answer once the row exists". Only the
`session_start` handler sets it, and only when the phone asked for it (§Compatibility) and the mode is `new`.
`watchman_start`, the orchestrator and the Watchman starts in `cmd/sync.go` never set it.

**`Port.Start` with `Early`.**

1. `begin` runs as today: every validation, the in-flight target guard (`beginTarget`), the row insert. Every refusal
   that happens here (not on board, start in progress, cleaning up, an agent binary that is not found, an unguarded
   agent for Watchman, a removed folder) is returned as today and becomes the same `failed` echo as today. No row
   exists for any of them.
2. With a row, the port starts one goroutine that runs the same `newStart.finish` the synchronous path runs — the
   same `newStart` value, so the brief, images, title, directory and plan-first are the request's own. It does **not**
   go through `sessionstart.Finish`, which rebuilds a start from the row and carries none of them.
3. `Start` returns `{SessionID, State: starting}`. The handler answers `applied {session_id, stage: "starting"}` — the
   same result shape as today.

**The background finish.**

- Its context is the port's own (cancelled by `Port.Close`), not the handler's, with a budget equal to the CLI's
  `finishBudget`. The handler's timeout and the phone going away do not stop it.
- The in-flight target guard is released when the finish ends, not when `Start` returns. A second start of the same
  target while the first is still placing is `ErrStartInProgress` → `conflict`, as today.
- The launch watch (`DefaultLaunchWatch`) still runs, in the background. An exit 127 still writes the agent's
  "was not found" reason on the row (`recordFailure`), a run that never marks itself still writes
  `RunNotMarkedReason`.
- When the finish ends, with or without an error, the port tells the hub once (a `Deps` hook wired in `cmd`), and the
  hub nudges the `terminal_session` slice. The phone then sees "running" or the failure without waiting for a poll.
- A failed finish calls `tellParentOfFailedStart` as the synchronous path does.
- **Every way out of the finish leaves the row either launched or with a reason.** `finish` already records a reason
  on most paths. The background wrapper adds the last line of defence: if `finish` returned an error, the row still
  has no agent state and the host has no run of it, the wrapper records "The start did not finish — start it again"
  with the guarded write `SetSessionLaunchError` (only while the row is on the launch generation the start saw).
  `ErrAlreadyLaunched` is not a failure and records nothing.
- `Port.Close` cancels the running finishes and waits for them, so a hub that stops in order leaves no row in
  "Starting".

**What stays in the handler after the answer.** `NudgeSlices`, `BringForward` and `NameSession` run as today, right
after the outcome; they need only the session id.

### Compatibility

An older phone build reads "`applied`, the record is not live" as "the session ended" and offers "Start a new one".
With an early echo it would show that for the seconds the launch takes, and invite a double start. So the early
answer is opt-in:

- The phone sends `"early": true` in the `session_start` params.
- The hub answers early only for `early: true` **and** mode `new`. Any other request runs the synchronous path,
  unchanged.
- An older hub ignores the unknown param (the handler reads named params only) and answers after the launch, which
  the new phone handles as today.

### Phone

**Stage rules (`StartStage.of`).** One rule changes. For a new start that is applied, with a session id and a record
that is not live:

| Record's state kind | Today | New |
| --- | --- | --- |
| `notStarted`, within `recordWait` | `ended` | `starting(sessionID)` |
| `notStarted`, past `recordWait` | `ended` | `unconfirmed(sessionID)` ("check it on the tower") |
| `failed` | `ended` | `ended`, and the progress carries the record's `agentError` as its failure line |
| any other | `ended` | `ended` (unchanged) |

A record that is live is unchanged (`starting` while `notStarted`, else `open`).

**The sheet opens the session itself.** The sheet watches the progress of the start it sent. The first time that
start has an applied echo with a session id **and** the replica holds that session's record (live or not), the sheet
clears its hold on the start, dismisses itself and calls `onOpenSession(id)` — the three things the "Open session"
button does today. It happens once per start and only in the sheet that sent it: a sheet opened later on the same
target shows the progress and the button, and does not jump. The button stays for that case.

Waiting for the record matters: a session screen with no record says "Session not found — it was removed on your
tower". The hub publishes the record in the same cycle as the echo (`NudgeSlices`), so the wait is one replica read.

**Confirmation point (for package D).** The auto-open is one private function of `StartSessionSheet`
(`openStarted(_:)`), called from one place. Package D stamps `confirm_ms` there.

**Inside the session (`WorkchatStateCard`).** The card component is unchanged; two of its texts depend on the record:

- Not live, `notStarted`, and this run of the app holds an applied start attempt for this session that is still
  within `recordWait`: title "Starting <agent>", one detail line "Your tower is setting the session up.", no actions.
  Without such an attempt the card is today's "Not running".
- Not live, `failed`, with a non-empty `agentError`: today's "Not running" card, with the error as its first detail
  line, then today's line and the "new session" action.

**The sheet after a failed launch.** The target's start caption and the reopened sheet show the record's
`agentError` (from the `ended` stage above) with "Start a new one". A refusal from before the row is unchanged: the
`failed` row, its message, "Try again".

No new control and no layout change: the sheet loses one tap, the session card gets two texts. For that reason there
is no mockup (see Decisions).

## Failure paths

Each row is a promise; §Promises ties it to a test.

| # | What happens | Result |
| --- | --- | --- |
| F1 | A refusal before the row (validation, in-flight start, agent binary not found, port closed) | `failed` echo with today's reason and message; no row. Unchanged. |
| F2 | Placement fails (host down, lock timeout, worktree not created) | The row leaves "Starting" with the reason in `agent_error`; the slice is nudged; the phone's session shows the reason, the sheet shows it with "Start a new one". |
| F3 | The agent exits 127 inside the launch watch | The row carries the agent's "was not found" reason; shown as F2. The echo stays `applied` — this is the contract change the owner allowed. |
| F4 | The run never marks itself | The row carries `RunNotMarkedReason`; shown as F2. |
| F5 | The hub stops in order while a finish runs (`Port.Close`) | The finish is cancelled and waited for; the row carries a reason (its own, or "The start did not finish — start it again"). |
| F6 | The hub process dies between the early echo and the end of the finish | Recovered at the next hub start, see below. |
| F7 | The hub process dies between the row insert and the commit of the echo | The action was claimed as begun (a non-idempotent kind), so the next hub start answers `outcome_unknown`, as today for a hub that dies mid-start. The row may stay in "Starting" without a reason. This window exists today and is not widened; it is a known limit. |
| F8 | The phone sends the same action again (lost echo, retry of the outbox) | The ledger answers the stored `applied` echo; the handler does not run. Exactly one row, one launch. |
| F9 | The phone sends a second, different start of the same target while the first is placing | `conflict` (`ErrStartInProgress`): the guard is held until the finish ends. |
| F10 | The session is closed (deleted) from the phone or the Mac while the finish runs | `finish` reads the row right before the launch (`NotDeletingSQL`): a row that is gone or marked for deletion is not launched and gets no failure write. A delete after the launch stops the run through the existing delete path. A delete that lands between that read and the launch is the window the CLI's detached finish has today; it is not widened. |
| F11 | The phone opens the session, then the record never becomes live and no reason arrives | Past `recordWait` the card falls back to "Not running" and the start's progress says "check it on the tower", as today. |

**Recovery of F6.** Before it answers early, the handler keeps the action in the hub's sidecar table
`running_actions` with the session's id (the row shape that table already has); the background finish removes it when
it ends. At the next hub start `StartRunning` already reads the rows a stopped process left. For a kept
`session_start` row that names a session, it now also asks the port to fail that start: the guarded write records
"The tower restarted before the session started — start it again" **only if** the row was never launched and the
host has no run of it. A start that did launch before the process died keeps its state. The existing
`outcome_unknown` late echo for that row finds a final `applied` echo and writes nothing (`ErrNotDecided`), which
`lateEcho` already treats as settled; the row is then forgotten. The marker is written without the ledger's
"interrupted" note, because this action's echo is final.

## Writers of the session row, and who wins

| Writer | What it writes | Race with the background finish |
| --- | --- | --- |
| `newStart.insert` | The row | Runs first, in its own transaction, before the goroutine exists. |
| Background finish: `place` | Folder path, worktree, start notice | The only writer of placement for a new row; under the workbench's placement lock, as today. |
| Background finish: launch | Launch generation, run mark | The host refuses a second run of the row (`ErrRowRunning`); the finish then records nothing. |
| Background finish: failure writes (`markFailed`, `recordFailure`, the wrapper's fallback) | `agent_state`, `agent_failed_at`, `agent_error` | The watch's and the wrapper's writes are guarded by the launch generation: a row launched again since keeps its state. |
| Session-host hooks of the run | `agent_state` and its stamp | A hook of a run writes over a launch failure, as today ("a hook of a later run writes over it"). |
| The Mac app | Title, delete mark, a launch of the row from its own window | A launch from the Mac while the finish runs: the host admits one run; the loser gets `ErrAlreadyLaunched` / `ErrRowRunning` and records nothing. This race exists today between the CLI's detached finish and the Mac. |
| `NameSession` (AI title) | Title | Independent column; last write wins, as today. |
| The restart recovery (F6) | The failure fields | Guarded: only a row never launched and with no run. A finish cannot be running — its process is gone. |
| `session_close` from the phone | Delete mark, then the row | F10. |

## Guard tests that read the touched code

| Test | Fails? | What happens to it |
| --- | --- | --- |
| `handlers.TestTheStartEchoCarriesTheSessionAndStage` | Yes, if the test's phone params ask for `early` | Kept for the synchronous request as it is. A twin asserts that a request with `early: true` reaches the port with `Early: true` and answers the same `applied {session_id, stage}`. |
| `handlers.TestAMissingAgentFailsWithTheAgentsReason` | No | The port's `AgentNotFoundError` from before the row is still a `failed` echo with the agent's reason and message. The exit-127 case moves to a port-level test (F3). |
| `handlers.TestThePortsStartRefusalsAreAnswered` | No | Refusals come from `begin`, before the row, on both paths. A case with `early: true` is added. |
| `cmd.TestRunStartedGivesUpBeforeTheLaunchWatch` | No | `DefaultLaunchWatch` is not changed. |
| `StartSheetWiringTests` — `testTheStagesFollowTheMacsEchoes`, `testARecordThatArrivesNotLiveEndsANewStartOnly`, `testAStoppedSessionEndsTheStartAndTheSheetOffersANewOne`, the three "check on the tower" tests | No (their records are `stopped`, live, or absent) | Kept unchanged. New cases cover the `notStarted` and `failed` rows of the stage table. |
| `StartSheetWiringTests.testTheDefaultsGoOnTheWireWithoutABrief`, `testStartParamsCarryUploadIds`, `testAStartWithoutATargetSendsTheTaskAndFollowsTheEchoes` | Yes | They pin the wire params; `early: true` is added to the expected params. |
| `WorkchatStateCardTests` | No | New cases for the two new texts; existing ones unchanged. |
| `sessionstart` tests of `Start`, `Begin`, `Finish`, the spare-worktree guards (`TestSPARE…`), `TestWatchmanStartRefusesAnUnguardedAgent` | No | The synchronous `Start` and the CLI's `Begin`/`Finish` are not changed. |
| `handlers` tests of `watchman_start`, `withStartedSession`, `StartRunning` | No | `StartRunning` gains one branch for kept `session_start` rows; existing kinds keep their behaviour. A new test covers the branch. |
| `docs/inventory/workbench.md` PROJ-16 (start grant, edited brief) | No | The grant and brief checks run before the port is called, on both paths. |

No inventory entry is relaxed. The one contract that changes is the meaning of the `applied` echo for a request with
`early: true`: it says "the session exists", not "the launch was checked".

## Promises → tasks → tests

Task numbers are the plan's; the plan keeps this table.

| Promise | Task | Test |
| --- | --- | --- |
| G1, G2: `Start` with `Early` returns after the row; the finish runs after it returns | T1 | `sessionstart`: the port's host blocks in `beforeHost`; `Start` has returned with the id while the finish is still blocked. No real time (the existing seams, channels). |
| The same `newStart` is finished (brief, images, title reach the launch) | T1 | `sessionstart`: an early start with a brief and images launches with them. |
| F2, F3, F4: the reason lands on the row and the hub is told once | T1 | `sessionstart`: one case per failure (host down, exit 127 under the fake clock, never marked); each asserts `agent_error` and one call of the finished hook. |
| F5: `Close` cancels, waits, leaves a reason | T1 | `sessionstart`: `Close` while blocked in `beforeLaunch`; the row has a reason, `Close` returned after the goroutine. |
| F9: the guard is held until the finish ends | T1 | `sessionstart`: a second start of the target during a blocked finish is `ErrStartInProgress`; after the finish it is admitted. |
| F10: a deleted row is not launched | T1 | `sessionstart`: the row is marked for deletion while the finish waits for the placement lock; the fake host got no launch and the row got no failure write. |
| Handler: `early: true` + `new` → `Early`; anything else synchronous | T2 | `handlers`: the twin of `TestTheStartEchoCarriesTheSessionAndStage`; `open_existing` with `early: true` reaches the port without `Early`; `watchman_start` never sets it. |
| F1: refusals unchanged on the early path | T2 | `handlers`: `TestThePortsStartRefusalsAreAnswered` with `early: true`. |
| F8: a repeated action starts nothing | T2 | `hub/actions`: the same action processed twice; the port saw one `Start`, the second answer is the stored echo. |
| The handler no longer holds the pass | T2 | `hub/actions`: with a port whose finish is blocked, a following action of the same phone is applied. |
| F6: restart recovery | T3 | `handlers`: a kept `session_start` row of a stopped process → the port's fail-interrupted call with its session id, the row forgotten, no echo rewritten. `sessionstart`: the call fails a never-launched row and leaves a launched one. |
| F7: known limit | T3 | `handlers`: a begun, unanswered `session_start` at start is `outcome_unknown` (existing behaviour, pinned). |
| The slice is nudged when the finish ends | T3 | `cmd` wiring test or `handlers`: the finished hook nudges `terminal_session`. |
| Phone sends `early: true` | T4 | `StartSheetWiringTests`: the wire-param tests. |
| Stage table | T4 | `StartSheetWiringTests`: `notStarted` not live → `starting`; past `recordWait` → `unconfirmed`; `failed` → `ended` with the error. |
| G3: the sheet opens the session once, only for its own start, only with a record | T4 | `StartSheetWiringTests` (model level): the open decision is true once for the sending sheet, false with no record, false for a sheet opened later. |
| G4: the card's two texts; F11 fallback | T5 | `WorkchatStateCardTests`. |
| G5: Mac, CLI, Watchman, orchestrator unchanged | T1–T3 | The existing suites of `sessionstart`, `cmd` (`TestRunStarted…`, workbench session start/finish), `handlers` (`watchman_start`), run unchanged. |
| Docs | T6 | `docs/features/go-hub.md`, `mobile-companion.md` (Stages), `workbench.md`, `docs/guide` page of the phone's session start; `go test ./docs/guide`. |

## Left to the builder

- The exact shape of the port → hub "finish ended" hook and of the fail-interrupted call (a small optional interface
  on the port, like `LaunchForgetter`).
- Whether the `running_actions` marker is written by the handler or inside a helper next to `withStartedSession`.
- The exact wording of the two card texts and the two new failure sentences, within the guide's writing rules.

## Decisions

- Packages A, B and D are done under one umbrella; the manual relay/iCloud comparison is dropped — ask #3509.
- The start echo's contract and the "agent not found" answer may change — ask #3509.
- The session opens without a second tap; a launch failure is visible in the open session and in the sheet — conversation (the task brief of #4097).
- `applied` at the row instead of a held echo (approach A) — author's call, recorded with `record_decision`.
- The early answer is opt-in by a phone param, so an older phone build keeps today's start — author's call.
- `open_existing` and `watchman_start` stay synchronous — author's call.
- No mockup: no new control and no layout change, only two texts in an existing card and one tap removed — author's call.
- F7 stays a known limit — author's call.
