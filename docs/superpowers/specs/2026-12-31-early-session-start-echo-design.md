# Early `session_start` echo — design

**Board:** target #4097 (package A of umbrella #4084, branch `feature/session-speed-start` off `feature/session-speed`).

## Why

A session started from the phone feels slow. Three causes, all read from the code:

1. The hub's port always watches a launch for a fixed time before it answers (`sessionstart.DefaultLaunchWatch`,
   about 3 s of fixed wait, set in `sessionstart.newPort`).
2. Placement (host lease, placement lock, git status, worktree) and the launch run inside the `session_start`
   handler. A handler runs inside the processor's pass on the event lane, so every later phone action waits for it
   (until the handler's deadline turns the answer into `held`, `withLateOutcome`).
3. The phone's start sheet shows "Starting" until the `applied` echo **and** a live session record, and then needs a
   tap on "Open session" (`StartSessionSheet.progressButtons`).

The session's id exists much earlier: `newStart.insert` writes the row in one short transaction, before any of the
slow work. The CLI already uses this split (`sessionstart.Begin`, then a detached `Finish`).

## Goals

- G1. For a start from the phone, the `read_applied` sample of `session_start` is under 1 s in the median. That is
  the owner's acceptance number; it is read on the owner's install with package D's hub measurement after the merge,
  and it is not written into the repository. What the code guarantees, and tests check, is the structure behind it:
  before the answer the handler does only the request's checks, database reads, the agent binary lookup, one insert
  transaction and one sidecar transaction — no session-host call for a new session, no git command, no fixed wait.
- G2. Placement, launch and the launch watch of a new session run in the background and hold neither the event lane
  nor the processor's lock. The launch watch of a reopened session runs in the background too.
- G3. The phone opens the session by itself when the early echo and the session's record are there. No second tap.
- G4. A start that fails after the row exists is visible inside the open session and from the start sheet.
- G5. The Mac app, the CLI, Watchman starts and the orchestrator's starts behave exactly as today.

## Non-goals

- `watchman_start` stays on its held-then-late-echo path (`withStartedSession`). Its hand-over reads the live run
  right after the launch, so it needs the synchronous start.
- The `confirm_ms` measurement on the phone belongs to package D (#4099). This spec only names the place where the
  phone confirms a start (§Phone, "Confirmation point") and one field D asked for.
- No change to `DefaultLaunchWatch`, to `session_stop`, or to the session feed (package B, #4098).

## Anti-goals

- A phone that repeats the action must never get a second session.
- A failed launch must never be silent: no session that stays "Starting" for ever after a failure the hub saw.
- An older phone build must not see a worse start than today.
- No screen may invite a second start of a session that is still being started.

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

**A new request part.** `handlers.StartRequest` gains an optional `Early`, a pair of callbacks the handler supplies:

- `Started(sessionID) error` — called by the port at most once, synchronously, for a **new** session, after the row
  insert and before the goroutine starts. If it returns an error the port goes on synchronously, exactly as without
  `Early`, and calls nothing more.
- `Finished(sessionID, err)` — called by the port exactly once for every background piece of work it started (a new
  session's finish, a reopened session's watch), when that work has ended. Never called when nothing went to the
  background. A finish that could not say how the start ended passes an error wrapping `handlers.ErrStartNotSettled`
  (cut off, the host unreadable, the failure not written, a panic).

Only the `session_start` handler sets `Early`, and only when the phone asked for it (§Compatibility).
`watchman_start`, the orchestrator and the Watchman starts in `cmd/sync.go` never set it.

**`Port.Start` with `Early`, a new session.**

1. `begin` runs as today: every validation, the in-flight target guard (`beginTarget`), the row insert. Every refusal
   that happens here (not on board, start in progress, cleaning up, an agent binary that is not found, an unguarded
   agent for Watchman, a removed folder) is returned as today and becomes the same `failed` echo as today. No row
   exists for any of them. `begin` makes no session-host call.
2. With a row, the port calls `Started(id)`, then starts one goroutine that runs the same `newStart.finish` the
   synchronous path runs — the same `newStart` value, so the brief, images, title, directory and plan-first are the
   request's own. It does **not** go through `sessionstart.Finish`, which rebuilds a start from the row and carries
   none of them.
3. `Start` returns `{SessionID, State: starting}`. The handler answers `applied {session_id, stage: "starting"}` — the
   same result shape as today.

**`Port.Start` with `Early`, a reopened session (`open_existing`).** `reopen` keeps every check and the launch itself
in the call: its refusals (a run in an earlier host, a host without the row guard, an unknown agent kind) need the
host and stay `failed` echoes. Only its last step moves: once the host holds the launch (the point where `reopen`
already lets its lock go), the port answers and runs `watchLaunch` in the background, then `Finished`. It does not
call `Started`: the launch is already in the host, so there is nothing for a restart to recover, no marker is
written, and the row does not enter the registry of rows being started. A session that already runs is answered at
once, as today, with no background work and no callbacks. The fixed wait leaves the answer; the launch (one host
call) stays in it.

**The background work.**

- Its context is the port's own (cancelled by `Port.Close`), not the handler's, with a budget equal to the CLI's
  `finishBudget`. The handler's timeout and the phone going away do not stop it.
- The in-flight target guard is released when the finish ends, not when `Start` returns. A second start of the same
  target while the first is still placing is `ErrStartInProgress` → `conflict`, as today.
- The in-process registry of rows being started (`setStarting`, today used by placement) keeps the row from the
  insert until the finish ends. It gets one exported reader, `sessionstart.Starting(id)`.
- The launch watch (`DefaultLaunchWatch`) still runs, in the background. An exit 127 still writes the agent's
  "was not found" reason on the row (`recordFailure`), a run that never marks itself still writes
  `RunNotMarkedReason`.
- A failed finish calls `tellParentOfFailedStart` as the synchronous path does.
- **Every way out of the finish leaves the row either launched or with a reason.** `finish` already records a reason
  on most paths; one whose own context was cut while it waited for the host or the placement lock leaves it to the
  wrapper, since neither is at fault. The background wrapper adds the last line of defence: if `finish` returned an
  error other than `ErrAlreadyLaunched`, **and this finish did not put a run into the host**, it records "The start
  did not finish — start it again" with one guarded statement: only on a row that still has no agent state. So a row
  that already carries a reason keeps it, a row the Mac launched is not touched (that finish ended with
  `ErrAlreadyLaunched` or `ErrRowRunning`), a row whose run this finish launched is left to the watch and the run's
  hooks, and a row that is gone is skipped. The write needs no session-host call, so it works after `Close` has closed
  the host connections.
- **Parallel finishes.** Two early starts of different targets run their finishes at the same time on the port's one
  control connection. That is safe and already happens today (a start past the handler's deadline runs on while the
  next action is handled; Watchman's starts use the same port): `sessionhost.Client` runs one exchange at a time
  under its call lock, and a waiter honours its context. Placement of two starts in one workbench is serialized by
  the workbench's placement lock, and `startingBefore` keeps a later start out of an earlier one's worktree.

**`Port.Close`.** Today it closes the connections and waits for nothing. New: it first cancels the background
context, then waits for the background work for at most a short bound (the port's field; the default equals the
handlers' `stopRunningWait`), then closes the connections as today. A finish that outlives the bound loses its
connections, fails, and records its reason through the database-only write above. If the process exits first, the
restart recovery (F6) finds the row. `Close` therefore never hangs on a worktree being created.

**What the handler does around the answer.**

- `Started` writes the start marker (§Failure paths, F6) and remembers that this start's launch is still ahead.
- After `Start` returns: `NudgeSlices` and `NameSession`, as today.
- `BringForward` keeps today's rule — after the launch, when the phone asked for it. So: if `Started` was accepted
  (returned nil), the launch is still ahead and `BringForward` waits for `Finished(id, nil)`; a failed finish calls
  none. In every other applied case — `Started` never called (a reopened session, a session that already runs) or
  `Started` refused (the synchronous fallback) — the launch is in the host when `Start` returns, and the handler
  calls `BringForward` right after the answer, as today. The Mac is never told to bring forward a row that is still
  being placed, and no path loses the call.
- `Finished`: removes the marker if there is one (an unsettled finish keeps it, and the recovery pass settles it at
  once, see below), nudges the `terminal_session` slice (a watch that failed has
  written a reason the phone must see), and makes the deferred `BringForward` call above.
- Without `Early` the handler is unchanged.

**The record says a start is in flight.** The `terminal_session` slice publishes one new boolean, `starting`: true
while `sessionstart.Starting(id)` holds in the hub's process. The registry is the process's, so the flag is true for
every new session the hub's process is starting — an early start, and also a synchronous one (Watchman, an older
phone build) for the time it is placed and launched. That is the truth for those rows too, and the new phone shows
"Starting" for them instead of "Not running". It is false for a reopened session and for a row started by another
process (the CLI, the Mac): those look as they do today. The phone reads the flag; nothing on the Mac does.

**The record says why a launch failed.** The state of a session that is not live ignores what its hooks said
(`sessionstate.Resolve`, PROJ-11), so a failed launch would be published as `not_started` with no reason. The
`terminal_session` slice therefore publishes `failed` with `agent_error` when the row is not live and its failure is
still its last state (`agent_failed_at = agent_state_at`; a finish or a later hook moves `agent_state_at` on, a new
run clears the failure). An open ask or review still comes first. The rule is the slice's alone: the Mac, the
Watchman and every other reader of `Resolve` keep "not running", and `state_at` stays empty, so it raises no work
alert.

**The Mac during an early start.** The Mac sees a fresh row with no agent state, exactly as it sees a row whose CLI
detached finish is still running, and shows it the same way. If the owner launches that row from the Mac's window
before the finish does, the session host admits one run (`ErrRowRunning` for the other); the finish then ends with
`ErrAlreadyLaunched`, records nothing and leaves the Mac's run. The phone's edited brief and images are then not
typed in. That race and its result exist today for a CLI start; this change does not add a way into it, because
`BringForward` now comes after the finish.

### Compatibility

An older phone build reads "`applied`, the record is not live" as "the session ended" and offers "Start a new one".
With an early echo it would show that for the seconds the launch takes, and invite a double start. So the early
answer is opt-in:

- The phone sends `"early": true` in the `session_start` params.
- The hub sets `Early` only for `early: true`. Any other request runs the synchronous path, unchanged.
- An older hub ignores the unknown param (the handler reads named params only), answers after the launch and
  publishes no `starting` field; the new phone reads a missing field as false and behaves as today.

### Phone

**The record.** `TerminalSessionState` (WatchtowerKit) gains `starting: Bool`, false when the field is missing.

**A stale flag has a time limit.** A hub that goes away mid-start (the Mac sleeps, the link drops) leaves the phone
with the last record it got, `starting: true`, for as long as the hub is away. So the phone counts the flag only
while the record is fresh: `now − createdAt < StartStage.recordWait` (the existing constant; it equals the hub's
finish budget, so a hub that is alive has cleared the flag by then). Call that "starting, fresh". Past the limit
the start is unconfirmed, not ended: the phone cannot know whether it still runs, so the sheet and the card both
say "check it on the tower" and neither offers a new session. `createdAt` is the tower's clock and `now` the phone's; a skew between
them moves the limit by the skew and nothing else.

**Stage rules (`StartStage.of`).** For a new start that is applied, with a session id and a record that is not live:

| Record | Today | New |
| --- | --- | --- |
| `notStarted`, starting and fresh | `ended` | `starting(sessionID)` |
| `notStarted`, `starting` true, past the limit | `ended` | `unconfirmed(sessionID)` — today's "check it on the tower" notice and buttons |
| `notStarted`, `starting` false | `ended` | `ended` (unchanged) |
| `failed` | `ended` | `ended`, and the progress carries the record's `agentError` as its failure line |
| any other | `ended` | `ended` (unchanged) |

A record that is live is unchanged (`starting` while `notStarted`, else `open`). A resumed start is unchanged: an
applied echo with the old, stale record already reads `starting`, and a newer state of the record ends it.

**The sheet opens the session itself.** The sheet watches the progress of the start it sent. The first time that start
has an applied echo with a session id **and** the replica holds that session's record (live or not), the sheet marks
the start as opened, dismisses itself and calls `onOpenSession(id)`. The starter keeps an opened start until its
launch is over (the record is gone, live and neither running nor failed, running for 30 s, or ended without a failure,
or the session is closed), so a failed launch still shows on the target. An opened start without a target shows only
once it ended: until then the workbench's next start gets the form. It happens once per start and only in the sheet
that sent it: a sheet opened later on the same target shows the progress and the button, and does not jump. The button
stays for that case. The sheet's own look does not change.

Waiting for the record matters: a session screen with no record says "Session not found — it was removed on your
tower". The hub publishes the record in the same cycle as the echo (`NudgeSlices`), so the wait is one replica read.

**Confirmation point (for package D).** The auto-open is one private function of `StartSessionSheet`
(`openStarted(_:)`), called from one place. Package D stamps `confirm_ms` there. For it, `StartAttempt` gains
`tappedAt: Date`: the moment `start` was called, on the starter's clock (the clock of `appliedAt`), in memory only.
A resend of the same action keeps it.

**Inside the session (`WorkchatStateCard`).** The card component and its layouts are unchanged; both new states use
a layout the card already has.

```
┌──────────────────────────────────────────┐   the layout of today's "Needs approval" card:
│ Starting                                 │   a title and one line, no buttons
│ Your tower is setting the session up.    │
└──────────────────────────────────────────┘

┌──────────────────────────────────────────┐   today's "Not running" card with one line added
│ Not running                              │   above its own line
│ <the record's agent_error>               │
│ Its run ended on your tower. Start a new │
│ session on #416 to pick the work up.     │
│ [ New session ]                          │
└──────────────────────────────────────────┘
```

- Not live, `notStarted`, `starting` true, past the limit → the same layout (a title and one line, no buttons):
  "Starting" / "Your tower has not confirmed the start — check it on the tower." No "New session": the start may
  still be alive, and a second start without a target would give a second session.
- Not live, `notStarted`, starting and fresh → the first card. It reads the record only, so it is the same after the
  app is relaunched and on a second phone, and it offers no "New session" while the start is in flight.
- Not live, `failed`, a non-empty `agentError` → the second card. This holds for every such session, not only for
  one whose start just failed: `agent_error` is the reason of the row's present failed state (a launch failure
  writes it, a new run clears it), so the line is true whenever the card shows. It is the row's short reason (60 runes
  at most).
- Every other case is today's card.

**The sheet after a failed launch.** The target's start caption and the reopened sheet show the record's `agentError`
(from the `ended` stage above) with today's "Start a new one". The sheet shows that line together with "The session
ended" (two lines). "Dismiss" forgets the start and the sheet goes back to its form. Pressing "Open session", or
"Done" once the start is applied, before the failure arrives clears the start, and the reason is then only on the
session; after "Done" before the `applied` echo the echo brings the start back. A refusal from before the row is
unchanged: the `failed` row, its message, "Try again".

**New texts, all of them.** "Starting", "Your tower is setting the session up." and "Your tower has not confirmed
the start — check it on the tower." (the card); "The start did not
finish — start it again" and "The tower restarted before this session started" (reasons on the row; both fit the
60-rune limit of `agent_error`).

## Failure paths

Each row is a promise; §Promises ties it to a test.

| # | What happens | Result |
| --- | --- | --- |
| F1 | A refusal before the row (validation, in-flight start, agent binary not found, port closed) | `failed` echo with today's reason and message; no row. Unchanged. |
| F2 | Placement fails (host down, lock timeout, worktree not created) | The row leaves "Starting" with the reason in `agent_error`; `Finished` nudges the slice; the phone's session shows the reason, the sheet shows it with "Start a new one". |
| F3 | The agent exits 127 inside the launch watch (new or reopened session) | The row carries the agent's "was not found" reason; shown as F2. The echo stays `applied` — the contract change the owner allowed. |
| F4 | The run never marks itself | The row carries `RunNotMarkedReason`; shown as F2. |
| F5 | The hub stops in order while a finish runs (`Port.Close`) | The finish is cancelled; within the bound it records its reason; past the bound it records it without the host (when it had not launched: "The start did not finish — start it again", only on a row with no agent state), or F6 settles it at the next start. `Close` returns within the bound. |
| F6 | The hub process dies between the marker and the end of the finish, or the finish cannot say how it ended | Recovered at the next hub start (an unsettled finish: at once), see below. Before the echo was committed, the action answers `outcome_unknown` with the session id. |
| F7 | The hub process dies between the row insert and the marker's transaction | Two adjacent statements with no call between them. The action was claimed as begun, so the next hub start answers `outcome_unknown`, as today; the row stays in "Starting" without a reason. This is today's behaviour for the whole length of a start; it shrinks to this one gap and stays a known limit. |
| F8 | The phone sends the same action again (lost echo, retry of the outbox) | The ledger answers the stored `applied` echo; the handler does not run. Exactly one row, one launch. |
| F9 | A second, different start of the same target while the first is placing (another phone, the app relaunched) | `conflict` (`ErrStartInProgress`): the guard is held until the finish ends. The session's card says "Starting" and offers no new session. A start without a target has no such guard by design: it asks for one more session each time, as today. |
| F10 | The session is closed (deleted) while the finish runs | `finish` reads the row right before the launch (`NotDeletingSQL`): a row marked for deletion or gone is not launched. The finish then ends with an error without having launched, so the wrapper writes "The start did not finish — start it again" (only while the row has no agent state) on a marked row (so a row brought back by Undo is not left in "Starting") and skips a gone one. A delete after the launch stops the run through the existing delete path. A delete that lands between that read and the launch is the window the CLI's detached finish has today; it is not widened. |
| F12 | The hub goes away mid-start and does not come back soon (the Mac sleeps, the link drops) | The phone keeps the last record. "Starting" in the card and the sheet lasts at most `recordWait` from the session's creation; then the sheet says "check it on the tower" and the card says the same, with no "New session". When the hub is back, the record (or F6) says what happened. |
| F11 | The hub's handler deadline passes before `begin` returns (a slow database) | Today's path: `withLateOutcome` answers `held` and echoes the real outcome late. `Started` and `Finished` work the same; the marker lives in its own table, so the late echo's cleanup of `running_actions` does not touch it. |

**The start marker and the recovery of F6.** The marker is one row in a new table of the hub's sidecar,
`early_starts(session_id)`, added by one sidecar migration. It is separate from `running_actions` on purpose: that
table is keyed by the action and is already written for `session_start` by `withLateOutcome` at the deadline and
emptied by its late echo.

- `Started` writes the marker and, in the same sidecar transaction, leaves the session's id in the action's begun
  ledger record (`actions.KeepInterrupted`, as `withStartedSession` does). A process that dies after it and before
  the echo is committed then answers `outcome_unknown` **with** the session id, and the phone shows today's "your
  tower restarted" with the session to check.
- `Finished` removes the marker.
- Only a new session has a marker. A reopened session's background watch has none and needs none: its launch is
  already in the host, and the recovery never writes a row that has a run.
- `StartRunning` (every hub start, also a second hub in the same process) reads the markers. A marker whose session
  is in the process's registry (`sessionstart.Starting(id)`) belongs to a finish that is running: it is left alone.
  Any other marker belongs to a finish that is over or a process that is gone: the port is asked to fail the
  interrupted start. It lists the session host; a row with a **live** run there (or in an earlier host) is left alone.
  A row with no run gets "The tower restarted before this session started" (`TowerRestartedReason`). A row whose run
  already exited gets `RunNotMarkedReason` (an unmarked run of an agent that marks runs, or the not-marked exit code),
  else the agent's "was not found" reason (exit 127), else "The start did not finish — start it again"
  (`StartNotFinishedReason`). Every one of these writes is guarded by `agent_state IS NULL`. Then the marker is
  removed. A start that did launch before the process died keeps its state. If the host cannot be read or the write
  fails, the marker stays for the next start. An unsettled finish (`ErrStartNotSettled`) keeps its marker too, and
  the attached hub runs the same pass for it at once; a start that ended with no hub attached is settled by the next
  `StartRunning`.

## Writers of the session row, and who wins

| Writer | What it writes | Race with the background finish |
| --- | --- | --- |
| `newStart.insert` | The row | Runs first, in its own transaction, before the goroutine exists. |
| Background finish: `place` | Folder path, worktree, start notice | The only writer of placement for a new row; under the workbench's placement lock, as today. |
| Background finish: launch | Launch generation, run mark | The host refuses a second run of the row (`ErrRowRunning`); the finish then records nothing. |
| Background finish: failure writes (`markFailed`, `recordFailure`, the wrapper's fallback) | `agent_state`, `agent_failed_at`, `agent_error` | The watch's write is guarded by the launch generation (a row launched again since keeps its state); the wrapper's fallback writes only a row with no agent state that this finish did not launch. |
| Session-host hooks of the run | `agent_state` and its stamp | A hook of a run writes over a launch failure, as today ("a hook of a later run writes over it"). |
| The Mac app | Title, delete mark, a launch of the row from its own window | See "The Mac during an early start": the host admits one run; the loser records nothing. |
| `NameSession` (AI title) | Title | Independent column; last write wins, as today. |
| The restart recovery (F6) | The failure fields | Writes only a row with no agent state and no **live** run in the host (an exited run gets a reason). It never runs for a marker whose finish is alive in this process (the registry check), so it cannot write over a start that is still placing. |
| `session_close` from the phone | Delete mark, then the row | F10. |

Writers of the marker: `Started` (insert), `Finished` and the recovery (delete). A `Finished` that runs before the
recovery reads leaves nothing to recover; a recovery never sees a live finish's marker as dead, because the registry
entry is set at the row insert, before `Started`, and cleared after the finish, before `Finished`.

## Guard tests that read the touched code

| Test | Fails? | What happens to it |
| --- | --- | --- |
| `handlers.TestTheStartEchoCarriesTheSessionAndStage` | No (its params carry no `early`) | Kept. A twin asserts that `early: true` reaches the port with `Early` set and answers the same `applied {session_id, stage}`. The helper `wantStarts` compares requests without the two callbacks. |
| `handlers.TestAMissingAgentFailsWithTheAgentsReason` | No | The port's `AgentNotFoundError` from before the row is still a `failed` echo with the agent's reason and message. The exit-127 case moves to a port-level test (F3). |
| `handlers.TestThePortsStartRefusalsAreAnswered` | No | Refusals come before the row on both paths. A case with `early: true` is added. |
| `cmd.TestRunStartedGivesUpBeforeTheLaunchWatch` | No | `DefaultLaunchWatch` is not changed. |
| `StartSheetWiringTests` — `testTheStagesFollowTheMacsEchoes`, `testARecordThatArrivesNotLiveEndsANewStartOnly`, `testAStoppedSessionEndsTheStartAndTheSheetOffersANewOne`, the three "check on the tower" tests | No (their records are `stopped`, live, or absent, and carry no `starting`) | Kept unchanged. New cases cover the stage table. |
| `StartSheetWiringTests.testTheDefaultsGoOnTheWireWithoutABrief`, `testStartParamsCarryUploadIds`, `testAStartWithoutATargetSendsTheTaskAndFollowsTheEchoes` | Yes | They pin the wire params; `early: true` is added to the expected params. |
| `WorkchatStateCardTests` | No | New cases for the two new cards; existing ones unchanged. |
| `WorkbenchMirrorFixtureTests` (Kit), the `terminal_session` slice's tests in `internal/hub/slices/sources` | Yes, where they compare the whole record | `starting` is added to the expected record or fixture. |
| The hub sidecar's schema tests (`internal/hub/state`) | Yes, where they list tables | The new table is added. |
| `sessionstart` tests of `Start`, `Begin`, `Finish`, reopen and wake (`resume_test.go`), the spare-worktree guards (`TestSPARE…`), `TestWatchmanStartRefusesAnUnguardedAgent` | No | The synchronous `Start`, the wake path and the CLI's `Begin`/`Finish` are not changed. |
| `handlers` tests of `watchman_start`, `withStartedSession`, `withLateOutcome`, `StartRunning` | No | `StartRunning` gains the marker pass; `running_actions` handling is not touched. |
| `docs/inventory/workbench.md` PROJ-16 (start grant, edited brief) | No | The grant and brief checks run before the port is called, on both paths. |

No inventory entry is relaxed. The one contract that changes is the meaning of the `applied` echo for a request with
`early: true`: it says "the session exists" (new) or "the launch is in the host" (reopened), not "the launch was
watched".

## Promises → tasks → tests

Task numbers are the plan's; the plan keeps this table.

| Promise | Task | Test |
| --- | --- | --- |
| G1, G2: `Start` with `Early` returns after the row; the finish runs after it returns; no host call before the answer | T1 | `sessionstart`: the fake host records calls and blocks in `beforeHost`; `Start` has returned with the id, the host saw no call from the caller's goroutine, the finish is still blocked. No real time (seams and channels). |
| `Started` runs before the goroutine; its error falls back to the synchronous path | T1 | `sessionstart`: order of calls; a failing `Started` gives today's synchronous result. |
| The same `newStart` is finished (brief, images, title reach the launch) | T1 | `sessionstart`: an early start with a brief and images launches with them. |
| Reopen with `Early`: refusals in the call, answer after the launch, no `Started`, watch in the background then `Finished` once, a running session answered with no callbacks | T1 | `sessionstart` (`resume_test.go`): one case each. |
| F2, F3, F4: the reason lands on the row and `Finished` is called once | T1 | `sessionstart`: one case per failure (host down, exit 127 under the fake clock for new and reopened, never marked). |
| The wrapper's fallback and its guard | T1 | `sessionstart`: a finish error with no reason → "The start did not finish — start it again"; a row with a reason keeps it; a finish that launched and was then cancelled writes nothing; a gone row is skipped. |
| F5: `Close` cancels, waits at most the bound, then closes | T1 | `sessionstart`: (a) `Close` while the finish is blocked before placement → reason on the row, `Close` returned after the goroutine; (b) `Close` while blocked in the launch (`beforeHost`) with a finish that ignores the cancel → `Close` returns when the test's bound fires, the row gets "The start did not finish — start it again" once the finish is released. |
| Parallel finishes | T1 | `sessionstart`: two early starts of different targets with both finishes blocked, released in the opposite order; both rows launched. Run under `-race` once. |
| F9: the guard is held until the finish ends; `Starting(id)` follows it | T1 | `sessionstart`: a second start of the target during a blocked finish is `ErrStartInProgress`; after the finish it is admitted; `Starting` is true then false. |
| F10 | T1 | `sessionstart`: the row is marked for deletion while the finish waits for the placement lock → no launch, "The start did not finish — start it again"; a deleted row → no launch, no write. |
| Handler: `early: true` → `Early`; otherwise not; `watchman_start` never | T2 | `handlers`: the twin of `TestTheStartEchoCarriesTheSessionAndStage`; a request without `early`; `watchman_start`'s request. |
| F1 on the early path | T2 | `handlers`: `TestThePortsStartRefusalsAreAnswered` with `early: true`. |
| `BringForward` after the launch on every path | T2 | `handlers`: `Started` accepted → not called at the answer, called after `Finished(id, nil)`, not after `Finished(id, err)`; `Started` never called (reopen, already running) → called at the answer and not again from `Finished`; `Started` refused → called at the answer. |
| `Finished` nudges the slice | T2 | `handlers`: the nudge is recorded after `Finished`. |
| F8: a repeated action starts nothing | T2 | `hub/actions`: the same action processed twice; the port saw one `Start`, the second answer is the stored echo. |
| The handler no longer holds the pass; the `read_applied` sample excludes the finish | T2 | `hub/actions`: with a port whose finish is blocked, the start's `applied` sample is recorded and a following action of the same phone is applied. |
| F6: marker written with the ledger note, removed by `Finished`, recovered at start | T3 | `handlers`: marker and ledger id after `Started`; gone after `Finished`; `StartRunning` with a marker not in the registry → the port's fail call and no marker; with one in the registry → untouched (the same-process hub change); a failed write keeps the marker. `sessionstart`: the fail call writes a row with no run and no state, leaves a row with a run, and reports an unreadable host as an error. |
| F7, F11 | T3 | `handlers`: a begun `session_start` with a marker at start is `outcome_unknown` carrying the session id; a start past the deadline (`withLateOutcome`) keeps its marker until `Finished`. |
| The record's `starting` | T3 | `slices/sources`: true while the registry holds the row (an early start and a synchronous one), false after, false for a row not in the registry (another process, a reopened session). |
| Phone sends `early: true`; the Kit decodes `starting`, missing = false | T4 | `StartSheetWiringTests` wire-param tests; a Kit decoding test. |
| Stage table, F12 | T4 | `StartSheetWiringTests` with an injected `now`: `notStarted` + `starting`, fresh → `starting`; past `recordWait` → `unconfirmed`; `notStarted` without the flag → `ended`; `failed` → `ended` with the error. |
| G3: the sheet opens the session once, only for its own start, only with a record | T4 | `StartSheetWiringTests` (model level): the open decision is true once for the sending sheet, false with no record, false for a sheet opened later. |
| `tappedAt` | T4 | `StartSheetWiringTests`: it is the starter's clock at `start` and does not change on a resend. |
| G4, F12: the cards; no "New session" while `starting` is true, fresh or past the limit; the "check it on the tower" line past the limit | T5 | `WorkchatStateCardTests` with an injected `now`. |
| G5: Mac, CLI, Watchman, orchestrator unchanged | T1–T3 | New: the `handlers` test that `watchman_start` sets no `Early`, and a `sessionstart` test that `Start` without `Early` makes `Close` wait for nothing. Existing, run unchanged: `sessionstart`, `cmd` (`TestRunStarted…`, workbench session start/finish), `handlers` (`watchman_start`). |
| Docs | T6 | `docs/features/go-hub.md`, `mobile-companion.md` (Stages), `workbench.md`, the guide's page of the phone's session start; `go test ./docs/guide`. |

## Left to the builder

- The names of the port's new unexported parts and of the fail-interrupted call (a small optional interface on the
  port, like `LaunchForgetter`).
- The number of the sidecar migration.

## Decisions

- Packages A, B and D are done under one umbrella — ask #3509.
- The start echo's contract and the "agent not found" answer may change — ask #3509.
- No other guard test and no `docs/inventory` entry is weakened without the owner's answer — conversation (the task
  brief of #4097).
- The `confirm_ms` measurement of a start is package D's; this change does not add one — conversation (the task
  brief of #4097).
- The session opens without a second tap; a launch failure is visible in the open session and in the sheet —
  conversation (the task brief of #4097).
- Done means `read_applied` of `session_start` under 1 s in the median — conversation (the task brief of #4097).
- `applied` at the row instead of a held echo (approach A) — author's call, recorded with `record_decision`.
- The early answer is opt-in by a phone param, so an older phone build keeps today's start — author's call.
- `open_existing` answers once the launch is in the host, with the watch in the background; `watchman_start` stays
  synchronous — author's call.
- No mockup: the sheet's look does not change, and the two new card states use layouts the card already has; the
  texts are in this spec — author's call.
- F7 stays a known limit, narrowed to one gap — author's call.
- The `terminal_session` record gains the wire field `starting`, a new hub-to-phone contract — author's call.
- The start marker is its own sidecar table, `early_starts` — author's call.
- `BringForward` moves behind the background finish for a new early start and stays at the answer elsewhere —
  author's call.
- The phone counts `starting` for at most `recordWait` from the session's creation — author's call.
- The "Not running" card shows `agent_error` for every failed session that has one — author's call.
