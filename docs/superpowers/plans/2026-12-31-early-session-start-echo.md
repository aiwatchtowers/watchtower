# Early `session_start` echo — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan
> task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The hub answers a phone's `session_start` as soon as the session row exists, finishes the start in the
background, and the phone opens the session by itself.

**Architecture:** `handlers.StartRequest` gains an optional `Early` pair of callbacks. With it, the session port
answers after the row insert (new session) or after the launch (reopened session) and runs the rest in a goroutine
it owns; the handler writes a sidecar marker for restart recovery and defers `BringForward`. The `terminal_session`
record publishes `starting`; the phone's start stage, sheet and session card read it.

**Tech stack:** Go (`internal/sessionstart`, `internal/hub/actions/handlers`, `internal/hub/state`,
`internal/hub/slices/sources`), Swift (`WatchtowerKit`, `WatchtowerMobile`).

**Spec:** `docs/superpowers/specs/2026-12-31-early-session-start-echo-design.md` — read it before any task. Its
failure table (F1–F12), writers table and guard-test table are part of every task's requirements.

## Global constraints

- Only a request with the param `"early": true` takes the early path. `watchman_start`, the orchestrator, Watchman
  starts and the CLI's `Begin`/`Finish` are not changed.
- Exact texts: card title `Starting`; card lines `Your tower is setting the session up.` and
  `Your tower has not confirmed the start — check it on the tower.`; row reasons
  `The start did not finish — start it again` and `The tower restarted before this session started`.
- No guard test is relaxed and no `docs/inventory` entry is changed. The spec's guard-test table lists the only
  expected edits (three wire-param tests gain `early: true`; whole-record fixtures gain `starting`; the sidecar's
  table list gains `early_starts`). Anything else that goes red: stop and report.
- Tests never wait on real time: seams, channels, the package's fake clock, an injected `now`.
- A test that starts a process reaps it; a test that makes a git repository relies on the package's `TestMain`.
- The repository is public: no ids, names, paths or figures from a live install in code, tests or docs.
- New SQL for the sidecar is a migration in `internal/hub/state/migrations`; the main database's schema is not
  changed.
- Write transactions stay short: no host call and no git inside one.
- Task-scope checks only (the commands each task names, plus `make lint-diff` for Go and `make lint-swift` for
  Swift). The full gate runs once, in Task 7, by the session that runs this plan.
- Phone tests run on an iOS 26.4 simulator (`MOBILE_DEST` with `OS=26.4`).

## Review focus

1. A finish that returns after `Port.Close` gave up waiting: it must not touch a closed connection in a way that
   panics, and must still write its fallback reason (T1, the `Close` case (b)).
2. A finish that ends after its hub stopped or was replaced in the process: nothing is written through the stopped
   hub; the hub attached then (or the next one) removes the marker and tells the phone (T3).
3. A phone that sends `early: true` together with `mode: open_existing` for a target with no stored session: the
   port starts a new session on the new-session early path (T1).
4. A record with `starting: true` whose `createdAt` is in the phone's future (the tower's clock is ahead): it counts
   as fresh, so "Starting" lasts longer than the limit by the difference of the clocks. This is this plan's choice
   (the spec says only that a clock difference moves the limit); the other choice, "past the limit", would hide a
   start that is in fact running (T4, T5).
5. Two early starts without a target, sent one after the other: two sessions, both launched, neither finish blocks
   the other's answer (T2, the `hub/actions` test with two actions).

## Files

| File | Change |
| --- | --- |
| `internal/hub/actions/handlers/port.go` | `EarlyStart`, `StartRequest.Early`, `InterruptedStartFailer` |
| `internal/sessionstart/early.go` (new) | the background runner, `Starting`, the fallback write, `FailInterruptedStart` |
| `internal/sessionstart/port.go` | background context, bounded `Close`, `Start` passes the runner |
| `internal/sessionstart/start.go` | `Start` branches on `Early`; `reopen` answers before the watch |
| `internal/db/terminal_sessions.go` | `SetSessionStartFailure` |
| `internal/hub/actions/handlers/session_start.go` | reads `early`, builds `Early`, defers `BringForward` |
| `internal/hub/actions/handlers/early_starts.go` (new) | marker store and the recovery pass |
| `internal/hub/actions/handlers/running.go` | `StartRunning` calls the recovery pass |
| `internal/hub/state/migrations/00025_early_starts.sql` (new) | the marker table |
| `internal/hub/slices/sources/terminal_session.go`, `internal/hub/wiring.go` | `starting` on the record |
| `WatchtowerKit/Sources/WatchtowerKit/Models/TerminalSessionState.swift` | `starting` |
| `WatchtowerMobile/Sources/Features/Workbench/SessionStarter.swift`, `SessionStartModels.swift`, `StartSessionSheet.swift` | the param, `tappedAt`, stages, auto-open |
| `WatchtowerMobile/Sources/Features/Workbench/WorkchatStateCard.swift` | three card states |
| `docs/features/go-hub.md`, `mobile-companion.md`, `workbench.md`, `docs/features/README.md`, the guide page | the new contract |

---

### Task 1: The port finishes an early start in the background

**Weight:** hard
**Depends on:** none

**Files:**
- Modify: `internal/hub/actions/handlers/port.go`, `internal/sessionstart/port.go`, `internal/sessionstart/start.go`,
  `internal/db/terminal_sessions.go`
- Create: `internal/sessionstart/early.go`, `internal/sessionstart/early_test.go`
- Test: `internal/sessionstart/early_test.go`, `internal/sessionstart/resume_test.go`, `internal/db` test next to
  `SetSessionLaunchError`'s

**Interfaces — produces:**

```go
// handlers/port.go
type EarlyStart struct {
    Started  func(sessionID int64) error      // new session only; before the goroutine
    Finished func(sessionID int64, err error) // once per background piece of work
}
// StartRequest gains: Early *EarlyStart

// sessionstart
const StartNotFinishedReason = "The start did not finish — start it again"
const TowerRestartedReason   = "The tower restarted before this session started"
func Starting(id int64) bool                                   // reads inFlight.rows
func (p *Port) FailInterruptedStart(ctx context.Context, sessionID int64) error

// db
// SetSessionStartFailure writes the launch-failure fields (as setLaunchError does) only on a row whose agent
// state is still unset, as the insert leaves it. wrote is false for a row with a state or a missing row.
func (d *DB) SetSessionStartFailure(ctx context.Context, sessionID int64, reason string, at time.Time) (wrote bool, err error)
```

`StartResult.State` of an early answer is the state the handler already maps to stage `starting` (`sessionstart.StateStarting`).

**Behaviour (spec §Hub):**

- `Port` gains a background context cancelled by `Close`, a wait group, and a close bound: a field
  `closeBound func() <-chan struct{}` (default: a timer of the handlers' `stopRunningWait` length). `Close` =
  set closed, cancel, wait for the group or the bound, then today's closes. Without background work `Close` waits
  for nothing.
- New session with `Early`: `begin`; if no row, return as today. Call `Early.Started(id)`; on error run today's
  synchronous `finish` and return its result, calling nothing more. Otherwise start the goroutine and return
  `{id, starting}`. The goroutine: `finish` on the port's background context with the CLI's `finishBudget`; on
  error `tellParentOfFailedStart`; then the fallback; then `done()` (target guard and registry); then
  `Early.Finished(id, err)`.
- Fallback: when `finish` returned an error other than `ErrAlreadyLaunched`/`ErrRowRunning` and this finish did not
  put a run into the host, call `SetSessionStartFailure(id, StartNotFinishedReason, now)` on a context that is not
  the cancelled one. `finish` must report whether it launched (a field on `newStart` set at the launch).
- Reopen with `Early`: `reopen` unchanged up to the point where the host holds the launch; then return the result
  and run `watchLaunch` (with its existing failure recording) in the goroutine, then `Early.Finished`. No
  `Started`, no registry entry. A session that already runs: today's answer, no goroutine, no callbacks.
- `FailInterruptedStart`: list the host; a row with a run → nil, nothing written; host unreadable → the error;
  otherwise `SetSessionStartFailure(id, TowerRestartedReason, now)` → nil.

- [ ] **Step 1: `db` test and `SetSessionStartFailure`.** Cases: a fresh row → wrote, fields as `setLaunchError`
  writes them; a row with a reason → not wrote, reason kept; a row with a running state → not wrote; a missing
  row → not wrote, nil error. Run `go test ./internal/db -run SetSessionStartFailure`, red then green.
- [ ] **Step 2: failing tests in `early_test.go`** (use the package's existing fake host, `beforeHost`,
  `beforeLaunch` and fake clock; block with channels):
  - `TestAnEarlyStartAnswersBeforeTheFinish`: the finish blocks in `beforeHost`; `Start` has returned
    `{id, starting}`; the fake host has seen no call; `Started` was called once before the goroutine ran;
    `Starting(id)` is true; after release the row is launched with the request's brief and images, `Finished(id,
    nil)` was called once, `Starting(id)` is false.
  - `TestARefusedStartedFallsBackToTheSynchronousStart`: `Started` returns an error → today's result, `Finished`
    never called.
  - `TestAnEarlyStartWritesItsFailureOnTheRow`: sub-cases host down, exit 127 under the fake clock (the agent's
    not-found reason), run never marked (`RunNotMarkedReason`); each: reason on the row, `Finished(id, err)` once.
  - `TestTheFallbackReason`: a finish error that recorded nothing → `StartNotFinishedReason`; a row that already
    has a reason keeps it; a finish that launched and was then cancelled writes nothing; a deleted row is skipped.
  - `TestCloseWaitsForAnEarlyFinish`: (a) blocked before placement → after `Close` the row has a reason and the
    goroutine has ended; (b) blocked in `beforeHost` ignoring the cancel → `Close` returns when the test fires
    `closeBound`; once released, the row gets `StartNotFinishedReason` and nothing panics.
  - `TestCloseWithoutEarlyWorkWaitsForNothing`: `closeBound` is never read.
  - `TestTwoEarlyFinishesRunSideBySide`: two targets, both finishes blocked, released in the opposite order, both
    launched.
  - `TestASecondStartOfTheTargetWaitsForTheFinish`: during a blocked finish → `ErrStartInProgress`; after it →
    admitted.
  - `TestADeletedRowIsNotLaunched`: the row is marked for deletion while the finish waits for the placement lock →
    no launch, `StartNotFinishedReason`; the row is gone → no launch, no write.
  - `TestAnEarlyOpenExistingWithNoSessionStartsANewOne` (review focus 3): `OpenExisting` with `Early` for a target
    that has no session → `Started` called once, the answer is `{id, starting}`, the finish launches it.
  - `TestFailInterruptedStart`: no run and no state → `TowerRestartedReason`; a run in the host → untouched; host
    unreadable → error.
  - In `resume_test.go`, `TestAnEarlyReopen…`: a refusal comes back from the call; a launch answers before the
    watch, `Started` is never called, `Finished` once after the watch; an exit 127 in the watch lands on the row;
    an already running session answers with no callbacks.
- [ ] **Step 3: run** `go test ./internal/sessionstart -run 'Early|Fallback|CloseW|TwoEarly|SecondStart|DeletedRow|FailInterrupted'`
  — red.
- [ ] **Step 4: implement** as described above.
- [ ] **Step 5: run** `go test ./internal/sessionstart ./internal/db ./internal/hub/actions/handlers` — green (the
  whole packages: the synchronous path's tests are the guard). Then once
  `go test -race ./internal/sessionstart -run 'Early|TwoEarly|CloseW'`.
- [ ] **Step 6:** `make lint-diff`; commit `feat(sessionstart): finish an early start in the background (#4097)`.

---

### Task 2: The handler asks for an early start

**Weight:** hard
**Depends on:** Task 1

**Files:**
- Modify: `internal/hub/actions/handlers/session_start.go`
- Test: `internal/hub/actions/handlers/session_start_test.go`, the processor's tests in `internal/hub/actions`

**Interfaces — consumes:** `handlers.EarlyStart`, `StartRequest.Early` (Task 1).
**Produces:**

```go
func (h *Handlers) earlyStarted(r actions.Request, sessionID int64) error // a no-op here; Task 3: marker + ledger note

type earlyForward struct{ workbench int64 }
// earlyHooks are the attached hub's. StartRunning sets them (and, in Task 3, the sidecar handle used for
// markers, a field of its own: `earlySt`) as its first statement after startEchoes(), under Running's lock,
// before the `Store == nil || LateEcho == nil` return, so a hub without late echoes has them too. StopRunning
// clears both in the same locked block where it sets s.echo = nil. earlyFinished reads them under the lock and
// calls them after unlocking.
type earlyHooks struct {
    nudge        func()                     // NudgeSlices for terminal_session
    bringForward func(workbench, id int64)  // nil on a host without a window
}
func (s *Running) earlyFinished(sessionID int64, forward *earlyForward)
```

**Behaviour (spec §"What the handler does around the answer", §Compatibility):**

- Read the optional bool param `early`. Only when it is true, set `StartRequest.Early` — for both modes.
- `Started` = `earlyStarted`, and on nil it records "the launch is still ahead" for this request.
- `Finished` never uses the `Handlers` that took the request: that hub may be stopped by then. It calls
  `h.d.Running.earlyFinished(id, forward)`, where `forward` is `&earlyForward{workbenchID}` when the launch was
  ahead, `err == nil` and `bring_forward` was true, else nil. `Running` is the process-wide value that already
  carries late echoes from one hub to the next. In this task `earlyFinished` runs the attached hub's hooks: nudge
  the `terminal_session` slice, then `BringForward` when `forward` is set; with no hub attached it does nothing.
  Task 3 adds the marker to it.
- After an applied answer: `BringForward` at once, as today, unless the launch is still ahead.
- The test helper `wantStarts` compares requests with `Early` cleared; a separate assertion checks it is set or
  nil.

- [ ] **Step 1: failing tests** in `session_start_test.go`:
  - `TestAnEarlyStartEchoCarriesTheSessionAndStage` — the twin of `TestTheStartEchoCarriesTheSessionAndStage` with
    `early: true`: the port got `Early != nil`, the echo is the same `applied {session_id, stage}`.
  - `TestAStartWithoutEarlyStaysSynchronous` — no param and `early: false`: `Early == nil`.
  - `TestWatchmanStartNeverAsksForAnEarlyStart`.
  - `TestThePortsStartRefusalsAreAnswered` gains an `early: true` case per refusal.
  - `TestBringForwardFollowsTheLaunch` — the fake port drives the callbacks: `Started` accepted → not called at
    the answer, called after `Finished(id, nil)`, not after `Finished(id, err)`; `Started` never called → called
    at the answer, not again after `Finished`; `Started` refused → called at the answer; `bring_forward: false` →
    never.
  - `TestAFinishedEarlyStartNudgesTheSessions`.
  - `TestAFinishAfterTheHubStoppedTouchesNothing`: `StopRunning`, then `Finished` → no nudge, no `BringForward`,
    no write through the stopped hub's dependencies.
  - `TestAFinishAfterAHubChangeGoesThroughTheNewHub`: a second `Handlers` on the same `Running` calls
    `StartRunning`; `Finished` of a start the first one took → the second hub's nudge and `BringForward`.
- [ ] **Step 2: failing tests** in `internal/hub/actions` (with the processor and a fake port whose finish blocks):
  - `TestAnEarlyStartDoesNotHoldTheNextAction`: the start's `applied` latency sample is recorded and a following
    action of the same phone is applied while the finish is blocked.
  - `TestARepeatedEarlyStartStartsNothing`: the same action twice → one `Start`, the second answer is the stored
    echo.
  - `TestTwoUntargetedEarlyStartsBothAnswer` (review focus 5).
- [ ] **Step 3: run** `go test ./internal/hub/actions/... -run 'Early|BringForward|Refusals|Repeated|Untargeted'` —
  red.
- [ ] **Step 4: implement.**
- [ ] **Step 5: run** `go test ./internal/hub/actions/...` — green.
- [ ] **Step 6:** `make lint-diff`; commit `feat(hub): session_start answers at the row for an early request (#4097)`.

---

### Task 3: The start marker, the restart recovery and `starting` on the record

**Weight:** hard
**Depends on:** Task 2

**Files:**
- Create: `internal/hub/state/migrations/00025_early_starts.sql`,
  `internal/hub/actions/handlers/early_starts.go`, `internal/hub/actions/handlers/early_starts_test.go`
- Modify: `internal/hub/actions/handlers/port.go`, `running.go`, `session_start.go` (`earlyStarted`),
  `internal/hub/slices/sources/terminal_session.go`, `internal/hub/wiring.go`, the sidecar's schema tests
- Test: `early_starts_test.go`, the slice's test file, `internal/hub/state` tests

**Interfaces — consumes:** `sessionstart.Starting`, `(*Port).FailInterruptedStart` (Task 1); `earlyStarted`, `Running.earlyFinished`, `earlyHooks` (Task 2).
**Produces:**

```go
// handlers/port.go — optional, like LaunchForgetter
type InterruptedStartFailer interface {
    FailInterruptedStart(ctx context.Context, sessionID int64) error
}
// handlers Deps gains: Starting func(sessionID int64) bool   // nil = nothing is starting
// slice source gains the same injected func; the record gains
//   Starting bool `json:"starting"`
```

```sql
CREATE TABLE early_starts (session_id INTEGER PRIMARY KEY, started_at INTEGER NOT NULL);
```

**Behaviour (spec §"The start marker and the recovery of F6", §"The record says a start is in flight"):**

- `earlyStarted`: one sidecar transaction — insert the marker and `actions.KeepInterrupted(tx, r, {"session_id"})`,
  as `withStartedSession` does. Its error is returned (the port then falls back to the synchronous start).
- `Running.earlyFinished` also deletes the marker, through the attached hub's sidecar (the `st` that
  `StartRunning` sets), before the nudge; a missing marker is not an error. With no hub attached it deletes nothing:
  the marker waits for the next `StartRunning`, whose pass finds the session out of the registry and settles it
  (the port's fail call writes nothing on a row that has a run or a state), so the phone still learns the result.
  A `forward` of such a start is not lost: `Running` keeps it in memory (`owed map[int64]*earlyForward`, also
  with a nil value for a finish that owes only the marker and the nudge), and the next `StartRunning` pays it
  first: marker removed, nudge, `BringForward` through the new hub. Only the end of the process drops it, and a
  process that died has no finish to follow (F6: the recovery pass settles the row).
- `StartRunning` starts the marker pass right after `startEchoes()`, before its early returns (the pass needs only
  the sidecar and the port), in one goroutine, so the hub's start never waits for the session host. The pass runs
  under a context that `StopRunning` cancels (in its locked block; `Running` keeps the cancel func) and that is
  bounded by `actions.LateEchoWriteTimeout` for the whole pass — the bound this package already gives one
  background write of a starting hub; past it the marker waits for the next hub start. `StopRunning` does not
  wait for the pass: after the cancel the pass writes nothing more through that hub (it checks the context
  before each delete), as a late echo past the bound does today. It uses `earlySt`, read once under the lock. For each marker:
  skip it when `Deps.Starting(id)`; otherwise, when the port is an `InterruptedStartFailer`, call it and delete the
  marker on nil; on error (the bound included) keep the marker and log once. A port that is not one: leave the
  markers. After a pass that removed a marker, nudge the `terminal_session` slice once.
- The slice sets `Starting` from its injected func; `wiring.go` passes `sessionstart.Starting` to both. The slice
  must not import `sessionstart` if that makes an import cycle — that is why it is injected.

- [ ] **Step 1: migration and the sidecar's schema tests** (add the table to the lists they keep). Run
  `go test ./internal/hub/state/...` — green.
- [ ] **Step 2: failing tests** in `early_starts_test.go`:
  - `TestAnEarlyStartLeavesAMarkerAndTheSessionInTheLedger`: after `Started` the marker exists and the begun
    ledger record carries `session_id`; after `Finished` the marker is gone.
  - `TestAFailedMarkerWriteRefusesTheEarlyStart`: the sidecar write fails → `Started` returns the error.
  - `TestStartRunningFailsAnInterruptedEarlyStart`: a marker not in the registry → the port's fail call, no
    marker; one in the registry → untouched and no call (a hub change in the process); a failing call keeps the
    marker; a port without the interface keeps it.
  - `TestAnInterruptedEarlyStartAnswersOutcomeUnknownWithTheSession`: a begun `session_start` with a marker at
    start → `outcome_unknown` carrying `session_id` (F7's neighbour).
  - `TestALateStartKeepsItsMarkerUntilFinished`: past the handler's deadline (`withLateOutcome`), the late echo's
    cleanup of `running_actions` leaves the marker; `Finished` removes it (F11).
  - `TestFinishedAfterTheRecoveryIsNotAnError`: the pass removed the marker, then `Finished` → no error, one
    nudge.
  - `TestAFinishWithNoHubLeavesTheMarkerForTheNextStart` (review focus 2): `StopRunning`, `Finished`, then
    `StartRunning` → the marker is gone without a call to the port, one nudge and the owed `BringForward` on the
    new hub; the same with `forward` nil → no `BringForward`.
  - `TestTheMarkerPassDoesNotHoldTheHubsStart`: the port's fail call blocks on a channel → `StartRunning` has
    returned; the pass also runs when `LateEcho` is nil and when the running actions cannot be read;
    `StopRunning` cancels the blocked call's context and the marker stays.
- [ ] **Step 3: failing test** in the slice's tests: `starting` is true while the injected func says so (for a row
  of any start), false after, false with a nil func; update whole-record expectations.
- [ ] **Step 4: run** the named tests — red. **Implement.** Run
  `go test ./internal/hub/... ./internal/sessionstart` — green.
- [ ] **Step 5:** if a golden or generated file lists the slice's record fields (search for `agent_error` under
  `internal/` and `WatchtowerKit/Tests`), regenerate or edit it and say which in the report.
- [ ] **Step 6:** `make lint-diff`; commit `feat(hub): recover an interrupted early start; publish starting (#4097)`.

---

### Task 4: The phone sends `early`, reads `starting`, and opens the session itself

**Weight:** hard
**Depends on:** none (the wire names are fixed by this plan: param `early`, record field `starting`)

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/TerminalSessionState.swift`,
  `WatchtowerMobile/Sources/Features/Workbench/SessionStarter.swift`, `SessionStartModels.swift`,
  `StartSessionSheet.swift`, the demo seed and test builders that construct `TerminalSessionState`
- Test: `WatchtowerKit/Tests/WatchtowerKitTests/WorkbenchMirrorFixtureTests.swift` (and its fixture),
  `WatchtowerMobile/Tests/StartSheetWiringTests.swift`

**Interfaces — produces:**

```swift
// TerminalSessionState
public let starting: Bool                       // decoded with default false when the key is missing
public func startingIsFresh(now: Date, within limit: TimeInterval) -> Bool
//   starting && now.timeIntervalSince(createdAt) < limit
// Callers pass StartStage.recordWait, which stays where and what it is (180). The Kit gets no constant.

// StartAttempt
let tappedAt: Date     // the starter's clock when start(…) was called; a resend keeps it

// StartSessionSheet
private func openStarted(_ sessionID: Int64)   // the one place the sheet opens a session by itself
```

**Behaviour (spec §Phone):**

- Every `session_start` the phone sends carries `"early": true`.
- `StartStage.of`, new start, applied, a session id, a record that is not live:
  `notStarted` and `startingIsFresh(now:within:)` with `recordWait` → `.starting(sessionID)`; `notStarted`, `starting` true, not fresh →
  `.unconfirmed(sessionID)`; `failed` → `.ended(sessionID)` and the progress's failure line is the record's
  `agentError` when it is not empty; anything else → today's result. A live record and a resumed start: unchanged.
- The sheet already recomputes its model every 30 s (its `TimelineView`), so a stage that depends on `now` moves to
  `unconfirmed` within 30 s of the limit with no new record; no new timer.
- The sheet: the first time the start **it sent** is applied with a session id and the replica holds that session's
  record, call `openStarted` — release the sheet's hold on the start, dismiss, `onOpenSession(id)`: the same three
  things the "Open session" button does. Once per start. A sheet opened later for the same target does not jump.
  Put the decision in a pure function next to the stage rules so it is tested without a view:
  `static func shouldOpen(sentHere: Bool, alreadyOpened: Bool, attempt: StartAttempt?, hasRecord: Bool) -> Bool`.
- Do not change `HubSession.swift` or the outbox.

- [ ] **Step 1: Kit.** Failing test: a record without the key decodes `starting == false`; with `true` decodes
  true; `startingIsFresh` is true just under the limit, false at it, true for a `createdAt` in the future (review
  focus 4). Add `starting` to the mirror fixture's expectation. Implement.
  Run `make kit-test FILTER='WorkbenchMirrorFixtureTests|TerminalSessionState'`.
- [ ] **Step 2: failing tests** in `StartSheetWiringTests`:
  - the three wire-param tests (`testTheDefaultsGoOnTheWireWithoutABrief`, `testStartParamsCarryUploadIds`,
    `testAStartWithoutATargetSendsTheTaskAndFollowsTheEchoes`) expect `early: true`;
  - `testAStartingRecordKeepsTheStartGoing`, `testAStaleStartingRecordAsksToCheckTheTower`,
    `testANotStartedRecordWithoutTheFlagStillEndsTheStart`, `testAFailedRecordEndsTheStartWithItsReason` — all
    with an injected `now`;
  - `testTheSheetOpensItsOwnStartOnce`: `shouldOpen` is true for the sending sheet with an applied attempt and a
    record; false with no record; false once opened; false for a sheet that did not send it;
  - `testTheTapTimeSurvivesAResend`: `tappedAt` equals the starter's clock at `start` and is the same after a
    resend of the same action.
  Every existing test of the file stays as it is.
- [ ] **Step 3: implement.**
- [ ] **Step 4: run** `make mobile-test MOBILE_FILTER=StartSheetWiringTests` (simulator OS 26.4) and
  `make kit-test FILTER=WorkbenchMirrorFixtureTests` — green. Build the Desktop target's use of the Kit type if
  it constructs `TerminalSessionState` anywhere (`grep -rn "TerminalSessionState(" WatchtowerDesktop`): fix the
  call sites, run `make test-swift FILTER=<the touched test class>` only if one changed.
- [ ] **Step 5:** `make lint-swift`; commit `feat(mobile): early session start, the sheet opens the session (#4097)`.

---

### Task 5: The session card says "Starting" and shows why a start failed

**Weight:** mechanical
**Depends on:** Task 4

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Workbench/WorkchatStateCard.swift`, its caller if
  `now` must be passed in, the screenshot tour's seed if it pins this card
- Test: `WorkchatStateCardTests`

**Interfaces — consumes:** `TerminalSessionState.starting`, `startingIsFresh(now:within:)` (Task 4),
`StartStage.recordWait`.

**Behaviour (spec §"Inside the session"):** `WorkchatStateCard.init?` takes `now: Date`. For a record that is not
live:

- `notStarted`, `startingIsFresh(now:within:)` with `recordWait` → title `Starting`, line `Your tower is setting the session up.`, no action;
- `notStarted`, `starting` true, not fresh → title `Starting`, line
  `Your tower has not confirmed the start — check it on the tower.`, no action;
- `failed` with a non-empty `agentError` → today's "Not running" card with `agentError` as a line above its own
  line, the "New session" action kept;
- everything else: today's card. No new layout: use the title-and-one-line layout the "Needs approval" card uses.

The card must change at the limit with no new record (F12 is the case where the hub is gone). `WorkchatModel.init`
already takes `now`: pass it on to the card. `WorkchatView` builds the model with `.now` only when something else
redraws it, so add `static func WorkchatStateCard.flipsAt(_ session: TerminalSessionState) -> Date?` —
`createdAt + recordWait` for a record that is not live, `notStarted` and `starting`, else nil — and wrap the place
where `WorkchatView` builds the model in `TimelineView(.explicit([flipsAt].compactMap { $0 }))`, the pattern the
view already uses for the Mac-away banner (`env.macAwayAt`). The view then redraws once, at the limit.

- [ ] **Step 1: failing tests** in `WorkchatStateCardTests`: one per bullet (the two "Starting" cards have no
  action; the failed card has both lines in order and the action); `notStarted` without the flag is today's card;
  a `failed` record with an empty `agentError` is today's card; `flipsAt` is `createdAt + 180 s` for a
  starting record and nil for a live one, a failed one and one without the flag; the same record gives the
  first card one second before `flipsAt` and the second card at it.
- [ ] **Step 2: run** `make mobile-test MOBILE_FILTER=WorkchatStateCardTests` — red. **Implement.** Run it again
  together with `SessionDetailWiringTests|ContinueWaitsTests` — green.
- [ ] **Step 3:** `make lint-swift`; commit `feat(mobile): the session card shows a start in flight and its failure (#4097)`.

---

### Task 6: Documents

**Weight:** mechanical
**Depends on:** Tasks 3 and 5

**Files:** `docs/features/go-hub.md` (the `session_start` contract and the CLI's agent-not-found note),
`docs/features/mobile-companion.md` (Stages), `docs/features/workbench.md` (the start's background finish and the
`starting` flag), `docs/features/README.md` (the summaries that name the start echo), the comment above the stage
rules in `SessionStartModels.swift`, and the guide page that describes starting a session from the phone
(`docs/guide/`, following `docs/guide/WRITING.md`).

- [ ] **Step 1:** rewrite the passages that say the echo answers after the launch watch or that the sheet needs
  "Open session": the early param, what `applied` means with it, `starting` on the record, the marker table and
  the recovery, the 180 s limit on the phone, the three card states. English, no live-install data.
- [ ] **Step 2:** run `go test ./docs/guide` — green. Commit `docs: early session start (#4097)`.

---

### Task 7: Review, the CI jobs, the merge into the umbrella

**Weight:** hard
**Depends on:** Tasks 1–6

Run by the session that runs this plan (sub-session #651 of the workbench), not by an implementer. No GitHub PR,
no merge into `main`.

- [ ] **Step 1: review of the whole branch** (`origin/feature/session-speed..HEAD`): Claude reviewers and the
  `codex-review` agent in parallel on the same range. Fix rounds go to an `implementer`; repeat until both have
  no finding left. If codex is unavailable, say so in the report.
- [ ] **Step 2: `git fetch`, then merge `origin/feature/session-speed` into the branch** (the neighbours' packages
  may have landed) and resolve conflicts here. Note the umbrella's commit that was merged.
- [ ] **Step 3: run every job of `.github/workflows/ci.yml` by its own command**, each once, in the background,
  to a log file with its exit code. Read the workflow file for the exact lines before running; the list below is
  the map of jobs, and the report names each as run or not run.

  | Job | Local command |
  | --- | --- |
  | `guide-check` | its `go test ./docs/guide/ ./internal/kb/ …` line |
  | `deck-plugin` | `make deck-test` |
  | `go-lint` | `make lint` (the pinned golangci-lint v2.11.4) |
  | `leak-check` | `bash scripts/leak-check.sh origin/feature/session-speed..HEAD` |
  | `go-test` | `go build ./...`, `make gen-interface-check`, `make test-scripts`, `make test-cover SHARD=1/3`, `2/3`, `3/3` (the job's own command, with its coverage floors and profiles), `make hub-smoke` |
  | `go-coverage` | `./scripts/coverage-gate.sh --merge <dir>` over the three shards' profiles, laid out as the job's download step does |
  | `go-test-race` | `make test-race SHARD=1/3`, `2/3`, `3/3` |
  | `codeindex-changes` | a path filter only (`internal/codeindex`, `internal/codewalk`, `go.mod`, `go.sum`, `Makefile`, `ci.yml`); this plan touches none, so `codeindex-full` is skipped in CI too. If the merge of Step 2 brought such a change in, run `make test-codeindex-full` |
  | `swift-lint` | `make lint-all` and each `swift test` line of the job (the lint guard scripts `scripts/kit-lint-guard.sh`, `scripts/tests/test-ci-path-filters.sh` included) |
  | `swift-test` | `make test-swift`, `make test-swift-strict-pool`, `scripts/fetch-monaco.sh && make editor-bridge-check` |
  | `swift-ui-test` | the job's `swift test --filter '…'` line through `make test-swift FILTER='…'` with the same class list |
  | `mobile-app` | `make mobile-build`, `make mobile-test` on an iOS 26.4 simulator |
  | `go-build-linux`, `go-linux-arm64`, `linux-build.yml` | need Linux: **not run**, named so in the report. The arm64 job's Go packages (`internal/hub/...`, `internal/sessionstart/...` and the rest) are covered on macOS by `go-test` |
  | `gate`, `prune-spm-cache`, `release.yml`, `rerun-unacquired.yml` | CI housekeeping, nothing to run |

  A red job is fixed, then only its failing test is run again.
- [ ] **Step 4: merge by a fast-forward push only.** `git fetch`; if `origin/feature/session-speed` is still the
  commit noted in Step 2, this branch contains the umbrella: `git push origin HEAD:feature/session-speed` (git
  refuses anything but a fast-forward), then message #650 to pull its worktree. If the umbrella moved, do not
  merge in the parent's worktree: go back to Step 2, and run Step 3 again for the jobs whose inputs the new
  commits or the conflict resolution touch (Go changes → the Go jobs; Swift changes → the Swift and phone jobs;
  both → all). No `git merge` outside this worktree.
- [ ] **Step 5:** the board (sub-targets and #4097 done), a message to #653 with the merge commit, the cleanup
  command, `finish_session` with: what was merged, the commit, what was not run.

---

## Promises → tasks → tests

The spec's table, with this plan's task numbers (T*n* = Task *n*) and the rows this plan adds.

| Promise | Task | Test |
| --- | --- | --- |
| G1, G2: `Start` with `Early` returns after the row; the finish runs after it returns; no host call before the answer | T1 | `sessionstart`: the fake host records calls and blocks in `beforeHost`; `Start` has returned with the id, the host saw no call from the caller's goroutine, the finish is still blocked. No real time (seams and channels). |
| `Started` runs before the goroutine; its error falls back to the synchronous path | T1 | `sessionstart`: order of calls; a failing `Started` gives today's synchronous result. |
| The same `newStart` is finished (brief, images, title reach the launch) | T1 | `sessionstart`: an early start with a brief and images launches with them. |
| Reopen with `Early`: refusals in the call, answer after the launch, no `Started`, watch in the background then `Finished` once, a running session answered with no callbacks | T1 | `sessionstart` (`resume_test.go`): one case each. |
| F2, F3, F4: the reason lands on the row and `Finished` is called once | T1 | `sessionstart`: one case per failure (host down, exit 127 under the fake clock for new and reopened, never marked). |
| The wrapper's fallback and its guard | T1 | `sessionstart`: a finish error with no reason → the fallback text; a row with a reason keeps it; a finish that launched and was then cancelled writes nothing; a gone row is skipped. |
| F5: `Close` cancels, waits at most the bound, then closes | T1 | `sessionstart`: (a) `Close` while the finish is blocked before placement → reason on the row, `Close` returned after the goroutine; (b) `Close` while blocked in the launch (`beforeHost`) with a finish that ignores the cancel → `Close` returns when the test's bound fires, the row gets the fallback once the finish is released. |
| Parallel finishes | T1 | `sessionstart`: two early starts of different targets with both finishes blocked, released in the opposite order; both rows launched. Run under `-race` once. |
| F9: the guard is held until the finish ends; `Starting(id)` follows it | T1 | `sessionstart`: a second start of the target during a blocked finish is `ErrStartInProgress`; after the finish it is admitted; `Starting` is true then false. |
| F10 | T1 | `sessionstart`: the row is marked for deletion while the finish waits for the placement lock → no launch, the fallback reason; a deleted row → no launch, no write. |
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
| A finish that ends after its hub stopped or changed; its `BringForward` is paid by the next hub (this plan's addition) | T2, T3 | `handlers`: `TestAFinishAfterTheHubStoppedTouchesNothing`, `TestAFinishAfterAHubChangeGoesThroughTheNewHub`, `TestAFinishWithNoHubLeavesTheMarkerForTheNextStart`. |
| The marker pass never holds the hub's start (this plan's addition) | T3 | `handlers`: `TestTheMarkerPassDoesNotHoldTheHubsStart`. |
| The card changes at the limit with no new record (F12) | T5 | `WorkchatStateCardTests`: `flipsAt` and the card one second before it and at it. |
| `open_existing` with no session takes the new-session early path | T1 | `sessionstart`: `TestAnEarlyOpenExistingWithNoSessionStartsANewOne`. |
| Review, CI jobs, merge into the umbrella | T7 | The commands of Task 7. |

## Lanes

Tasks 1 → 2 → 3 are one Go lane in this worktree. Task 4 → 5 is a Swift lane in its own worktree, on a branch off
`feature/session-speed-start`, merged back by the controller. Task 6 runs after both lanes, in this worktree; Task 7 after it.
