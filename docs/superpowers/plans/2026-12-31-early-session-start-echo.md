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
  Swift). The full gate is the controller's, once, before the merge.
- Phone tests run on an iOS 26.4 simulator (`MOBILE_DEST` with `OS=26.4`).

## Review focus

1. A finish that returns after `Port.Close` gave up waiting: it must not touch a closed connection in a way that
   panics, and must still write its fallback reason (T1, the `Close` case (b)).
2. `Finished` called for a session whose marker was already removed by the recovery (a hub change in the process
   races with the end of a finish): deleting a missing marker is not an error (T3).
3. A phone that sends `early: true` together with `mode: open_existing` for a target with no stored session: it is a
   new session and takes the new-session early path (T2).
4. A record with `starting: true` whose `createdAt` is in the phone's future (clock skew): it counts as fresh, not
   as past the limit (T4, T5).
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
| `internal/hub/state/migrations/00024_early_starts.sql` (new) | the marker table |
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
**Produces:** two hooks on `Handlers` that Task 3 fills, both no-ops here:

```go
func (h *Handlers) earlyStarted(r actions.Request, sessionID int64) error // Task 3: marker + ledger note
func (h *Handlers) earlyFinished(sessionID int64)                         // Task 3: forget the marker
```

**Behaviour (spec §"What the handler does around the answer", §Compatibility):**

- Read the optional bool param `early`. Only when it is true, set `StartRequest.Early` — for both modes.
- `Started` = `earlyStarted`, and on nil it records "the launch is still ahead" for this request.
- `Finished` = `earlyFinished`, then `NudgeSlices` for the `terminal_session` slice, then — when the launch was
  ahead, `err == nil` and `bring_forward` was true — `BringForward(workbenchID, id)`.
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
  - `TestAnEarlyReopenOfATargetWithNoSessionIsANewStart` (review focus 3).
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
- Create: `internal/hub/state/migrations/00024_early_starts.sql`,
  `internal/hub/actions/handlers/early_starts.go`, `internal/hub/actions/handlers/early_starts_test.go`
- Modify: `internal/hub/actions/handlers/port.go`, `running.go`, `session_start.go` (the two hooks),
  `internal/hub/slices/sources/terminal_session.go`, `internal/hub/wiring.go`, the sidecar's schema tests
- Test: `early_starts_test.go`, the slice's test file, `internal/hub/state` tests

**Interfaces — consumes:** `sessionstart.Starting`, `(*Port).FailInterruptedStart` (Task 1); the two hooks (Task 2).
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
- `earlyFinished`: delete the marker; a missing one is not an error.
- `StartRunning` gains a pass over the markers, after its existing work: skip a marker when `Deps.Starting(id)`;
  otherwise, when the port is an `InterruptedStartFailer`, call it and delete the marker on nil; on error keep the
  marker and log once. A port that is not one: leave the markers.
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
  - `TestFinishedAfterTheRecoveryIsNotAnError` (review focus 2).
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
public func startingIsFresh(now: Date) -> Bool  // starting && now.timeIntervalSince(createdAt) < 180
// (180 is StartStage.recordWait; the Kit keeps its own constant `startingLimit: TimeInterval = 180`,
//  and StartStage.recordWait is defined from it)

// StartAttempt
let tappedAt: Date     // the starter's clock when start(…) was called; a resend keeps it

// StartSessionSheet
private func openStarted(_ sessionID: Int64)   // the one place the sheet opens a session by itself
```

**Behaviour (spec §Phone):**

- Every `session_start` the phone sends carries `"early": true`.
- `StartStage.of`, new start, applied, a session id, a record that is not live:
  `notStarted` and `startingIsFresh(now)` → `.starting(sessionID)`; `notStarted`, `starting` true, not fresh →
  `.unconfirmed(sessionID)`; `failed` → `.ended(sessionID)` and the progress's failure line is the record's
  `agentError` when it is not empty; anything else → today's result. A live record and a resumed start: unchanged.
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

**Interfaces — consumes:** `TerminalSessionState.starting`, `startingIsFresh(now:)` (Task 4).

**Behaviour (spec §"Inside the session"):** `WorkchatStateCard.init?` takes `now: Date`. For a record that is not
live:

- `notStarted`, `startingIsFresh(now)` → title `Starting`, line `Your tower is setting the session up.`, no action;
- `notStarted`, `starting` true, not fresh → title `Starting`, line
  `Your tower has not confirmed the start — check it on the tower.`, no action;
- `failed` with a non-empty `agentError` → today's "Not running" card with `agentError` as a line above its own
  line, the "New session" action kept;
- everything else: today's card. No new layout: use the title-and-one-line layout the "Needs approval" card uses.

- [ ] **Step 1: failing tests** in `WorkchatStateCardTests`: one per bullet (the two "Starting" cards have no
  action; the failed card has both lines in order and the action); `notStarted` without the flag is today's card;
  a `failed` record with an empty `agentError` is today's card.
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

## Promises → tasks → tests

The spec's table holds; its task numbers are this plan's. F12 and the stale-flag card are Tasks 4 and 5.

## Lanes

Tasks 1 → 2 → 3 are one Go lane in this worktree. Task 4 → 5 is a Swift lane in its own worktree, on a branch off
`feature/session-speed-start`, merged back by the controller. Task 6 runs last, in this worktree.
