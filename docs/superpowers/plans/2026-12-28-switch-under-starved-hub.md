# Transport Switch and Phone Liveness Under a Starved Hub — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** A transport switch, the heartbeat stamp and the phone's follow-up of a switch no longer wait on a starved daemon or a silent CloudKit.

**Architecture:** The publisher's pause cancels the running cycle. The heartbeat is published first with a bounded accounts read. Board reads take a context. The phone polls the relay mailbox on its own timer while a switch is pending. The switcher refuses a person's switch to a CloudKit whose polls keep failing.

**Tech Stack:** Go (`internal/hub`, `internal/db`, `internal/sessionreport`), Swift (`WatchtowerMobile`, the CloudKit bridge in `WatchtowerDesktop`). No migration, no wire change, no tower interface change.

**Spec:** [docs/superpowers/specs/2026-12-28-switch-under-starved-hub-design.md](../specs/2026-12-28-switch-under-starved-hub-design.md) (approved, ask #3312)

Umbrella branch: `feature/switch-starved-hub`. Each lane works in its own worktree on a branch off the umbrella and is merged into it locally.

## Global Constraints

- No wire change: `transport_switch_rejected` with reason `unavailable` already exists (`wire.SwitchUnavailable`). No new `hub status` key.
- No test waits on real time: Go tests use the package's fake clock or `testing/synctest`; phone tests use the test clock. No `sleep` or polling loops in Bash.
- A test that spawns a process reaps its process group in `t.Cleanup`.
- No existing guard test is relaxed or renamed. The spec's "Guard tests" section names the tests that read the touched code; if one fails in a way the spec does not name, stop and tell the controller.
- Task scope checks only: `go test ./internal/<pkg>` for the touched packages, `make lint-diff`; Swift tasks `make mobile-test MOBILE_FILTER=<TestClass>` (simulator OS 26.4) or `make test-swift FILTER=<TestClass>`, plus `make lint-swift`. The full gate is the controller's.
- A failed command is not re-run without a change: find the cause first.
- Public repo: neutral samples only (`acme`, `example.com`); no live ids, names, paths or numbers from a live install. Never run a repo-built CLI on the live database.
- Each task updates the feature note it changes (`docs/features/go-hub.md`, `relay-client.md`, `mobile-companion.md`) and, when a summarised contract changes, `docs/features/README.md`.
- Commits end with the `Co-Authored-By` line the controller gives.

## Lanes

| Lane | Tasks | Files |
|---|---|---|
| A | 1 → 3 → 7 | `internal/hub/slices` |
| B | 4 | `internal/db`, `internal/sessionreport`, `internal/hub/slices/sources` |
| C | 5 | `WatchtowerMobile` |
| D | 2 → 6 (after Task 1 is merged) | `internal/hub/switcher` |
| E | 8 | the CloudKit bridge |

---

### Task 1: A pause cancels the running publish cycle

Target: #3863. Weight: hard. Depends on: none.

**Files:** `internal/hub/slices/publisher.go`; `internal/hub/slices/pause_midcycle_test.go` (exists, untracked in the controller's worktree: the controller hands it over).

- [ ] Run `go test ./internal/hub/slices -run TestPauseForEndsTheRunningCycleAfterItsCurrentKind`: it fails (3 kinds read, want 1).
- [ ] Add to the same file, each seen red before the code changes:
  - T2 `TestPauseForCancelsASaveThatNeverAnswers`: a transport whose `Save` blocks until its context ends; `PauseFor` returns; `slice_state` has no hash for the record.
  - T3 `TestResumeAfterACancelledCycleRunsOneFullDiff`: pause during a read, `ResumeFor`, then exactly one full diff reads every kind.
  - T4 `TestRecordOfACancelledSaveIsSavedByTheNextFullDiff`.
- [ ] `Cycle` derives `cctx, cancel := context.WithCancel(ctx)`, stores `cancel` in a new field under `p.mu` after it holds `cycleMu`, and clears it on return. Everything inside the cycle uses `cctx`.
- [ ] `PauseFor` reads that field under `p.mu` after setting the hold and calls it (nil: no cycle running), then waits on `cycleMu` as today.
- [ ] `Cycle` reads `p.paused` before each kind. Paused, or `cctx` ended while the caller's `ctx` has not: end as today's paused cycle — `rep.Aborted = true`, the rest in `rep.Unfinished`, **nil error**, no `rep.Stop`, no `rep.Errors` entry, no `noteKindOutcome`/`noteFill` failure for the interrupted kind, `notePublished` as for an aborted cycle. The caller's `ctx` ending keeps today's path.
- [ ] Check `Run`: an aborted cycle adds no backoff and calls no `OnError` (add an assertion to T3).
- [ ] `go test ./internal/hub/slices`, `go test -race ./internal/hub/slices -run 'Pause|Resume'` once, `make lint-diff`.
- [ ] Update the pause paragraph of `docs/features/go-hub.md`. Commit.

### Task 2: A switch with a cycle in progress finishes within the old-side timeout

Target: #3863. Weight: mechanical. Depends on: Task 1.

**Files:** `internal/hub/switcher/switcher_test.go` (or a new `switch_midcycle_test.go` beside it).

- [ ] T15: a real `slices.Publisher` whose source blocks until its context ends is in a cycle; `Request` toward the other transport, then `Step`; assert the switch completes without the fake clock passing `OldSideTimeout` more than once, and the publisher is resumed afterwards.
- [ ] Open point of the spec: in the same rig assert that the publisher's full diff after the switch runs to its end on the new transport (the `rotation republish: complete` path). If it does not, do not fix it: report it to the controller with the failing assertion.
- [ ] `go test ./internal/hub/switcher`, `make lint-diff`. Commit.

### Task 3: The heartbeat is published first with a bounded accounts read

Target: #3865. Weight: hard. Depends on: Task 1 (same file).

**Files:** `internal/hub/slices/kinds.go` (`publishOrder`), `internal/hub/slices/heartbeat.go`, `first_load.go` (`fillOrder` keeps its order), `heartbeat_first_test.go`.

- [ ] T5 `TestHeartbeatStampsWhenTheAccountsReadHangs` (red first): `Accounts` blocks until its context ends; the item is stamped with the last accounts once the 5 s deadline of the fake clock passes.
- [ ] T6 `TestABlockedLaterKindDoesNotDelayTheHeartbeat` (red first): the `target` source blocks; the heartbeat record is already saved.
- [ ] Move `KindHeartbeat` to the head of `publishOrder` (not into `UrgentKinds`; `fillOrder` unchanged unless a test shows the heartbeat behind a blocked kind there too — then report).
- [ ] `heartbeatSource.Items` reads the accounts under `context.WithTimeout(ctx, heartbeatAccountsTimeout)` (5 s, a named constant); a deadline takes the existing read-error path (keep the last accounts, stamp). The caller's context ending still stops the read without a stamp (`heartbeat_stop_test.go` stays green).
- [ ] Tests that pin the heartbeat's place in the order (`publisher_twins_test.go`, `publish_now_test.go`, `internal/hub/runtime_test.go`, `internal/hub/away_watch_test.go`) get the new place and nothing else.
- [ ] `go test ./internal/hub/slices ./internal/hub`, `make lint-diff`. Note in `go-hub.md`. Commit.

### Task 4: Timed-out board reads leave the connection queue

Target: #3865. Weight: hard. Depends on: none.

**Files:** `internal/db/workbench_board.go` and the files of `SessionLinkedTargets`, `GetWorkbench`; `internal/sessionreport/scope.go`, `summary.go`; `internal/hub/slices/sources/session_report.go`, `git_refresher.go`, `runner.go`; their tests.

- [ ] T7 `TestTimedOutReportReadLeavesNoWaiter` (red first): a database handle with its one connection held; the report read times out; `db.Stats().WaitCount` shows no waiter left after the timeout.
- [ ] T8 `TestNoSecondRunWhileAnAbandonedOneLives` (red first): a function that ignores its context; the runner keeps the stored value and starts no second run for the same key until the first returns; one log line.
- [ ] Add context variants of the reads on these paths (`…Context` SQL calls); the existing no-context functions call them with `context.Background()` so other callers do not change.
- [ ] `sessionreport` passes its context down to them.
- [ ] `bounded` callers track an in-flight abandoned run per key (session or workbench) and skip while it lives.
- [ ] Extra packages (a shared type changes): `go test ./internal/db ./internal/sessionreport ./internal/hub/slices/sources ./cmd -run 'Workbench|SessionReport'`, `make lint-diff`. Commit.

### Task 5: The phone reads the relay mailbox while a switch is pending

Target: #3864. Weight: hard. Depends on: none.

**Files:** `WatchtowerMobile/Sources/App/Hubs/HubSession.swift`, `AppRoot.swift` (`wire`), `RelayUpgrade.swift`, `TransportRequest.swift`; `WatchtowerMobile/Tests/RelayUpgradeWiringTests.swift`, `TransportRequestWiringTests.swift`.

- [ ] T9 (red first): upgrade at `.requested`, session active, every CloudKit fetch throws, the relay mailbox holds `transport_switched` toward the relay; after one timer period of the test clock the route is the relay.
- [ ] T10 (red first): the same with a CloudKit fetch that never returns.
- [ ] T11: the session leaves the foreground → the timer is stopped and no relay read happens; back in the foreground → it runs again.
- [ ] Add a pending-switch timer to the session: while the session is active and a relay upgrade is `.requested` or a transport request is pending, every 30 s call `relayUpgrader?.resumeAfterFetch()` and `transportRequester?.resumeAfterFetch()`. It starts on `setActive(true)` and when a request is filed, and stops on `setActive(false)` or when nothing is pending. The clock is the session's injected one.
- [ ] No change to `performFetch`, to background fetches or to pushes.
- [ ] `make mobile-test MOBILE_FILTER='RelayUpgradeWiringTests|TransportRequestWiringTests|FetchCadenceWiringTests'` (OS 26.4), `make lint-swift`. Note in `relay-client.md`. Commit.

### Task 6: A person's switch to a silent CloudKit is refused

Target: #3866. Weight: hard. Depends on: Task 2 (same test file).

**Files:** `internal/hub/switcher/switcher.go` (`PollOther`), `asks.go` (`requestToCloudKit`), `internal/hub/actions/processor.go` (`PassReport.Reach`), `silent_test.go`.

- [ ] T12 (red first): three failed `PollOther` passes on CloudKit, then a person's `Request` toward CloudKit returns `*actions.SwitchRejected{Reason: wire.SwitchUnavailable}`; a request with the entitlement reason is still queued; one good pass, and a person's request is accepted.
- [ ] T13: a new `Switcher` over the same store (a restart) accepts the first request.
- [ ] `PollOther` counts consecutive failed passes per transport under `s.mu` (`silentAfter = 3`); a good pass and the commit of a switch reset the count. Only an unavailable transport, the old-side timeout and a hold for an unusable iCloud account count; a pass CloudKit answered clears the count even if it ends with a record error, and a pass that read nothing leaves it alone.
- [ ] `Request` refuses a person's request toward a silent CloudKit inside `requestToCloudKit` (it needs the switch record: a hub already heading to CloudKit is not refused), unless the request was read on CloudKit. Requests toward the relay are not changed (the relay has its own link check).
- [ ] `go test ./internal/hub/switcher ./internal/hub/actions`, `make lint-diff`. Note in `go-hub.md`; check the user guide page on switching the phone's connection and add one sentence if it describes the refusal reasons. Commit.

### Task 7: A save refused `unavailable` for every record stops the cycle

Target: #3866. Weight: mechanical. Depends on: Task 3 (same file).

**Files:** `internal/hub/slices/publisher.go` (`saveChanged`, `deleteGone`, `saveSignals`), `publisher_test.go`, `cloudkit_test.go`; `BridgeTransport.swift` (error class mapping) and `CloudKitBridgeCloudTests.swift`.

- [ ] T14 (red first): the fake transport refuses every record of a save with `transport.ErrUnavailable`; the cycle stops at that kind with a cycle-wide error, later kinds are unfinished, and `Run` backs off.
- [ ] In `saveChanged`, when `len(outs) > 0` and every outcome is `Refused` with `ErrUnavailable`, return an error wrapping `transport.ErrUnavailable` (the existing `cycleWide` path). A partly refused save keeps today's per-record path. `deleteGone` and `saveSignals` follow the same rule, and the error and the cycle's log line name the first record refused.
- [ ] The bridge answers `bad_request`, not `unavailable`, in one record's own result, for `assetFileNotFound`, `assetFileModified`, `assetNotAvailable` and a save reply that is no record of the hub's, so a record refused for good is skipped and does not stop every cycle. A whole call keeps the old mapping, `serverRejectedRequest` and `incompatibleVersion` stay `unavailable`.
- [ ] `go test ./internal/hub/slices`, `make lint-diff`. Commit.

### Task 8: The bridge logs the CloudKit error it maps to `unavailable`

Target: #3866. Weight: mechanical. Depends on: none.

**Files:** the bridge's `BridgeTransport.swift` (error class mapping) and its test under `WatchtowerDesktop/Tests/CloudBridge/`.

- [ ] Where a `CKError` falls to the default `unavailable` class, log its numeric code and domain (no record name, no zone name, no account data) once per call.
- [ ] A unit test on the mapping function: an unlisted code still maps to `unavailable` (the log is not asserted).
- [ ] `make test-swift FILTER=<the bridge test class>`, `make lint-swift`. Commit.

---

## Gate

After the last lane is merged into the umbrella the controller runs every job of `.github/workflows/*.yml` locally (`make test`, `go test ./cmd/... -timeout 20m`, `make test-swift`, `make lint-all`, `make mobile-test`, `scripts/leak-check.sh`, and the rest by their own commands), then a review of the umbrella diff (Claude review with `codex-review` beside it), then one PR into `main`.
