# Transport switch and phone liveness under a starved hub

Board: group #3861 (tasks #3862–#3866). Feature notes: `docs/features/go-hub.md`,
`docs/features/relay-client.md`, `docs/features/mobile-companion.md`.

## Problem

On an overloaded Mac the daemon starved for about half an hour. The phone showed
"lost the tower". The owner switched the phone to iCloud and back to Relay. Each
switch took about six minutes, and after the second one the phone stayed "lost"
for about half an hour more.

The owner's decision (ask #3308): the machine load is not touched. The hub and
the phone must behave well when the daemon is starved.

## What was found

Each finding is marked **verified** (read in code or reproduced by a test) or
**inferred** (fits the hub log; no phone log exists).

1. **A switch waits for the whole running publish cycle (verified, red test).**
   `Switcher.carryOut` first calls `Publisher.PauseFor`, which waits on
   `cycleMu`. `Publisher.Cycle` reads the pause only at its start. A cycle
   already running goes through every kind. The red test
   `TestPauseForEndsTheRunningCycleAfterItsCurrentKind`
   (`internal/hub/slices/pause_midcycle_test.go`) shows it: a pause asked for
   during the first kind still reads all three.
   - Toward CloudKit the cycle spent its time in source reads that each ran to
     their own 20–30 s timeout, one after another.
   - Back toward the relay the cycle was a republish onto a CloudKit that
     refused every record with `unavailable`. A per-record refusal is not a
     cycle-wide failure (`cycleWide`), so the cycle went through every kind,
     with single saves of up to two minutes.
2. **The heartbeat depends on the main database and on the cycle order
   (verified).** `heartbeatSource.Items` reads the accounts from the main
   database with no deadline of its own. The heartbeat is not an urgent kind:
   in a full diff it is read after most other kinds. One slow kind before it,
   or a hung accounts read, delays the stamp. The phone calls the Mac lost
   when the stamp is older than 35 minutes.
3. **Timed-out reads pile up in the one-connection pool (verified in code,
   their share of the queue inferred).** `bounded()` abandons a function that
   ignores its context. The board reads behind the session report
   (`GetWorkbenchBoard`, `SessionLinkedTargets`, `loadOwners`) take no
   context, so a timed-out run keeps waiting for the connection while the next
   run starts. The pool metric showed about 13 waiters on average.
4. **A phone waiting for its switch reads the relay mailbox only after a
   successful CloudKit fetch (verified in code; that it happened inferred).**
   `HubSession.performFetch` returns `.failed` on a CloudKit error before
   `onFetched`, and `onFetched` is the only periodic caller of
   `RelayUpgrader.resumeAfterFetch` and `TransportRequester.resumeAfterFetch`.
   A failing or hung CloudKit fetch therefore stops the phone from seeing the
   `transport_switched` notice on the relay. Nothing bounds this wait.
5. **The hub accepts a switch to a transport that does not answer
   (verified).** `PollOther` had failed against CloudKit for 28 minutes; the
   failures are only logged. `Switcher.Request` checks only that the target
   transport exists.

## Goals

- G1. A pause of the publisher (a switch, the iCloud gate, a CloudKit reset,
  staged assets, admission) returns within one cancellable operation, not
  after the whole cycle.
- G2. The heartbeat stamp does not wait for other kinds or for a slow main
  database.
- G3. A timed-out session report or git read leaves the connection queue.
- G4. A phone waiting for a switch reads the relay mailbox on its own cadence
  while the app is active, whatever the CloudKit fetch does.
- G5. A person's request to switch to a CloudKit that has stopped answering
  is refused with the existing `unavailable` reason.

Not goals: lowering the machine load; a second main-database connection;
changing the 35-minute stale limit on the phone; a new status field.

## Design

### 1. Publisher pause ends the running cycle (G1, #3863)

- A cycle has two contexts, both children of the caller's: one for reads
  (sources, counts) and one for writes (the transport's save and delete).
  Their cancel functions are stored under `p.mu` for the length of the cycle.
- `PauseFor` sets the hold (as today), then cancels the running cycle's
  read context, then waits on `cycleMu` (as today). If the cycle has not
  ended after `pauseWriteGrace` (10 s, on an injectable timer of its own), it cancels
  the write context too.
- `Cycle` reads the pause before each kind. When paused, or when its own
  context was cancelled by a pause, it ends as a paused cycle does today:
  `Aborted`, the kinds not finished in `Unfinished`, **no error**, no backoff,
  no `OnError`, no failed-kind outcome for the cut itself. What the interrupted kind
  already did is still accounted: a recorded save gets its latency stamp, and
  a record refused before the cut marks the kind stuck. The caller's own context ending keeps today's behaviour
  (an error).
- A read in progress returns at once when it heeds its context (`bounded`
  returns on cancel and abandons the function). A save or delete in progress
  runs to its answer and is recorded in `slice_state` as today; the cycle
  then ends before its next request. Only one that has not answered within
  the grace is cancelled. Its outcome is then unknown and nothing is recorded
  in `slice_state`, exactly as when the daemon stops during a save; the full
  diff after `Resume` saves the record again (saves are unconditional and
  record names are fixed by kind and id).
- Known limit of a write cancelled after the grace (the same as a daemon
  stop during a write, and as rare): a new record whose save landed and whose
  item then leaves its source stays in the zone; a record whose delete landed
  and whose item then returns unchanged stays absent until its payload
  changes; the CloudKit bridge has no cancel, so it may still finish the
  request after `PauseFor` returned.
- A real transport error that arrives together with the pause keeps its
  error and its backoff: only an error caused by the pause's cancellation is
  swallowed.
- A relay request cancelled this way leaves the socket open
  (`client/ws.go` returns `ctx.Err()`), and a CloudKit request leaves the
  bridge connection open (`roundTrip`), so the switch's notices still go out.

Residual: a source call that ignores its context and is not under `bounded`
still holds `PauseFor` until it returns. Section 3 removes the known ones.

Failure cases:

| Case | Behaviour | Test |
|---|---|---|
| Pause during a read | the other kinds are not read; `PauseFor` returns | T1 (the red test) |
| Pause during a save that answers within the grace | the save is recorded; the cycle ends before its next request; `PauseFor` returns | T2a |
| Pause during a save that never answers | after the grace the save's context ends; `PauseFor` returns; nothing recorded | T2 |
| Pause during a delete | as for a save: recorded when it answers within the grace, cancelled after it | T2b |
| A kind really failed before the pause | its error is returned and it is backed off; the kinds the pause cut off are not | T3a |
| Pause, then `Resume` after the cancelled cycle ended | the next cycle runs with a fresh context; one full diff, no backoff on the cut-off kinds | T3 |
| Daemon stops during a paused cycle | as today: `Run` returns `ctx.Err()` | existing stop tests |
| Daemon restarts after a cancelled save | the record is saved again by the first full diff | T4 |

Writers of the same data and who wins:

- `slice_state` hashes: only the publisher's cycle, under `cycleMu`. A
  cancelled save writes none. No second writer.
- The hold set (`holds`, `paused`): `PauseFor`/`ResumeFor` of the switcher,
  the admission gate, the iCloud gate, the CloudKit reset and staged assets,
  all under `p.mu`. A hold wins over a resume of another reason (unchanged).
- The cycle's cancel function: written by `Cycle` at start and end, read by
  `PauseFor`, both under `p.mu`. A `PauseFor` that finds none (no cycle
  running) cancels nothing.
- The switch record and the epoch: only the switcher (`stepMu`), unchanged.

### 2. Heartbeat stamp does not wait (G2, #3865)

- The heartbeat is the first kind of `publishOrder` (it stays out of
  `UrgentKinds`; its 15-minute interval is unchanged).
- `heartbeatSource.Items` reads the accounts under a 5 s deadline. On a
  timeout it keeps the last accounts and stamps, as it does today on a read
  error.

Failure cases: accounts read hangs → stamp with the last accounts (T5); a
later kind blocks → the heartbeat is already saved (T6); restart → the first
cycle stamps first.

Writers: the heartbeat record is written only by the publisher; the copier
(`heartbeat_copier.go`) copies a saved stamp and never writes its own.

### 3. Timed-out reads leave the connection queue (G3, #3865)

- The board reads used by the session report, the report summary and the git
  refresher take a context (`GetWorkbenchBoard`, `SessionLinkedTargets`,
  `loadOwners`, `GetWorkbench` on these paths) and use the `…Context` SQL
  calls, so a deadline ends the wait for the pooled connection.
- A runner does not start a new run for a session or workbench while an
  abandoned run for the same one has not returned: it keeps the stored value
  and logs once.

Failure cases: the only connection is held past the timeout → the run returns
`errRunTimedOut` and no waiter is left (T7); a function that ignores its
context → no second run starts for the same key (T8).

Writers: none new; these are reads. The stored report values keep their one
writer (the runner).

### 4. Phone reads the relay while it waits for a switch (G4, #3864)

- While a relay upgrade is at `.requested` or a transport request is pending,
  and the session is active, the session runs `resumeAfterFetch` of both on a
  30 s timer of its own. A tick is not dropped by the 30 s limit inside them
  (so the relay is read every 30 s, not every 30–60 s), joins a pass already
  in flight instead of queueing another, and does no I/O once the session has
  left the foreground. A registry read error at a tick skips that tick; only
  a successful read that shows nothing pending stops the timer.
- The route move does not wait without bound for the old session's fetches.
  When the row's route already differs from the old session's,
  `performRouteMove` waits for them up to `routeMoveFetchGrace` (10 s, on the
  session's injected sleep), then stops the old CloudKit transport
  (`cancelOperations`), and then still waits for the fetches to end before it
  unwires the session and closes its databases. It never goes on while an old
  fetch can still write into the replica.
- The timer starts when the session becomes active or a request is filed, and
  stops when the session leaves the foreground or nothing is pending.
- Nothing changes in the background: no new wake-ups, no new network use.

Failure cases: every CloudKit fetch throws → the relay mailbox is still read
and the route moves (T9); a CloudKit fetch never returns → the row moves at
the tick and the live session moves once the grace ends and the old transport
is stopped (T10); a fetch that ignores the stop → the session still waits for
it, as before this change (known limit, named in `relay-client.md`); the app
leaves the foreground → the timer stops, the next foreground starts it (T11);
the app is killed → launch resumes the upgrade as today.

Writers of the phone's link row: `TransportFollower`, `RelayUpgrader` and
`TransportRequester`, all on the main actor through `writeLinkOnRow`; the
timer adds a caller, not a writer. The row's step decides which write is
valid, as today.

The cause of the half-hour wait is inferred; this closes the gap found in
code. If it was not the cause, the fix is still correct and the next incident
has one cause fewer.

### 5. A switch to a silent CloudKit is refused (G5, #3866)

- The switcher counts consecutive failed `PollOther` passes per transport, in
  memory. Three in a row (with no answered pass between; a pass that changes
  nothing is skipped) make the transport *silent* (within seconds when the
  switcher's loop is kicked or backing off, about a minute otherwise); one good
  pass clears it.
- Only what speaks about the transport counts as a failure: a mailbox read
  that failed as unavailable, a pass that used up the old-side timeout, and a
  pass held because the Mac's iCloud account cannot be used. Any other
  pass whose mailbox read was answered clears the count, even if it ended with
  an error of its own (one phone's record, a held-back hello). A pass that read
  nothing (the hub's own store failing first, a hold for a CloudKit reset) and
  a pass cut off by the host closing neither count nor clear.
- A request read on CloudKit itself is not refused: CloudKit answered.
- A person's request toward a silent CloudKit is answered
  `transport_switch_rejected` with reason `unavailable` (an existing wire
  reason the phone already shows). A switch for an expired entitlement is
  still carried out: the hub has no other transport to offer.
- A save, a delete or a save of alert signals in which every record is refused
  with `unavailable` is a cycle-wide failure: the cycle stops and backs off
  instead of trying every kind. Its log line names the first record refused.
- So one record refused for good must not read as a silent CloudKit. In one
  record's own result the asset codes (`assetFileNotFound`,
  `assetFileModified`, `assetNotAvailable`) and a save reply that is no record
  of the hub's are `bad_request`: that record is skipped and the later kinds
  go. A whole call (and a change page) that fails with such a code stays
  `unavailable`. `serverRejectedRequest` (often a server failure of the whole
  request) and `incompatibleVersion` (true of every record) are `unavailable`
  everywhere.
- The bridge logs the CloudKit error code it maps to `unavailable`, and the
  codes of the records it refuses with `bad_request` this way.

Failure cases: daemon restart → the count starts at zero, so the first request
is accepted as today (T12 covers the refusal, T13 the restart); CloudKit
recovers → one good pass and the next request is accepted (T12); request and
poll at the same moment → the count is read under the switcher's lock, the
request sees the count before or after the pass, both are valid.

Writers: the count has two writers, `PollOther` and the commit of a switch
(which clears the count of the transport the hub moved to), and one reader
(`Request`), all under `s.mu`. A pass that ends after the hub moved to the
transport it polled does not write.

## Tests

| Id | Promise | Where | Task |
|---|---|---|---|
| T1 | pause during a read ends the cycle | `internal/hub/slices/pause_midcycle_test.go` | #3863 |
| T2 | pause during a hung save returns | same file | #3863 |
| T3 | resume after a cancelled cycle runs one full diff | same file | #3863 |
| T4 | a record whose save was cancelled is saved by the next full diff | same file | #3863 |
| T5 | hung accounts read still stamps | `internal/hub/slices/heartbeat_first_test.go` | #3865 |
| T6 | a blocked later kind does not delay the heartbeat | `internal/hub/slices/heartbeat_first_test.go` | #3865 |
| T7 | a timed-out report read leaves no waiter | `internal/hub/slices/sources/abandoned_run_test.go` | #3865 |
| T8 | no second run while an abandoned one lives | `internal/hub/slices/sources/abandoned_run_test.go` | #3865 |
| T9 | failing CloudKit fetch, relay notice still followed | `WatchtowerMobile/Tests/RelayUpgradeWiringTests.swift` | #3864 |
| T10 | hung CloudKit fetch, same | same file | #3864 |
| T11 | the timer stops in the background | `WatchtowerMobile/Tests/TransportRequestWiringTests.swift` | #3864 |
| T12 | silent CloudKit refuses a person, accepts after a good pass, entitlement switch still goes; a signed-out iCloud is refused too | `internal/hub/switcher/silent_test.go`, `internal/hub/nopayer_wiring_test.go` | #3866 |
| T13 | after a restart the first request is accepted | same file | #3866 |
| T14 | a save refused `unavailable` for every record stops the cycle | `internal/hub/slices/publisher_test.go` | #3866 |
| T15 | a switch with a cycle in progress finishes within the old-side timeout | `internal/hub/switcher/switcher_test.go` | #3863 |

No test waits on wall-clock time: Go tests use the fake clock and
`testing/synctest`, the phone tests a test clock.

## Guard tests

`docs/inventory/` has no entry for `internal/hub`, the switcher or the phone's
hub code, so no `Test<Module>NN_` guard covers these files. Tests that read
the touched code and what happens to them:

- `internal/hub/slices/pause_test.go`, `first_load_test.go` (take `cycleMu`
  directly, call `PauseFor`): stay green; the pause contract only gets
  stronger.
- `internal/hub/slices/publisher_twins_test.go`, `publish_now_test.go`,
  `internal/hub/runtime_test.go`, `internal/hub/away_watch_test.go`,
  `sources/timeline_test.go`, `sources/session_chat_test.go` (read
  `publishOrder`/`UrgentKinds`): a test that pins the heartbeat's place in the
  order fails and gets the new place; nothing else in it changes.
- `internal/hub/slices/heartbeat_test.go`, `heartbeat_stop_test.go`: stay
  green; the stop test's accounts read that ignores its context is the case
  T5 extends.
- `internal/hub/heartbeat_copy_runtime_test.go`,
  `internal/hub/actions/pause_test.go`, `passevent_test.go`: about the
  processor's `PauseFor`, not the publisher's; untouched.
- `internal/hub/desktop_facts_test.go`, `cmd/hub_test.go`,
  `cmd/hub_status_relay_test.go`: the status keys do not change; green.
- `WatchtowerMobile/Tests/FetchCadenceWiringTests.swift`,
  `MultiHubEnvironmentTests.swift`, `MacMovedWiringTests.swift`,
  `MacTransportWiringTests.swift`: the fetch path itself does not change;
  green. `KitGoHubInteropTests+Switch.swift` stays green (no wire change).
- The tower interface (`make gen-interface-check`) is not touched.

## Open points

- After the last switch the log had no `rotation republish: complete` line.
  The plan's first task of #3863 checks whether the republish after a switch
  finishes; if it does not, that is a new target, not part of this spec.
- The CloudKit error behind `unavailable` is unknown until the bridge logs it
  (section 5).

## Decisions

- Do not reduce the machine load; fix the hub and the phone — ask #3308.
- Work the whole plan, #3862–#3866, a spec before code — ask #3308.
- No phone logs; the phone part rests on code and hub data — ask #3308.
- A pause cancels reads at once and lets a save or delete in progress
  finish for up to 10 s before it cancels it. This replaces "a pause cancels
  a save at once" (settled by the spec review, ask #3312): the Task 1 code
  review showed that every pause would then reach the unknown-outcome window
  (an orphan record, a missing record, a bridge still writing after the
  pause returned), which before was reachable only at a daemon stop. The
  grace is the fallback that decision named — conversation (Task 1 review).
- A person's switch to a silent CloudKit is refused (`unavailable`), not
  carried out with a warning — proposed here, settled by this review.
- No new `hub status` field for a silent transport — proposed here, settled
  by this review.
