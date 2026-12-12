# Phone session close — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The iPhone can close any workbench session. Closing stops the agent, runs the session cleanup and deletes the row. When work is kept, the row stays and the phone shows the reasons.

**Architecture:** A new relay action `session_close` is handled in the Go hub. The hub stops the agent, marks `delete_requested_at` with a unique stamp and runs `sessioncleanup` under the CLI's repository lock. When the cleanup is clean, it deletes the row (conditional on its stamp) and tells the Desktop `session_closed`. Otherwise it clears its mark and returns the kept items. The Kit carries the kind, params and result. The phone adds the menu items, the confirmation and the result rows.

**Tech Stack:** Go 1.26 (hub, sessioncleanup, SQLCipher DB), Swift (WatchtowerDesktop/WatchtowerCore, WatchtowerKit, WatchtowerMobile SwiftUI).

**Spec:** `docs/superpowers/specs/2026-12-12-phone-session-close-design.md` (approved, ask #2372, which also approves the PROJ-17/PROJ-18 amendments of its §8).

**Branches:** umbrella `feature/phone-session-close`. Each task runs in its own worktree on `feature/phone-session-close-task-N`, branched off the umbrella. The controller merges it into the umbrella locally after the full CI set passes there.

## Global Constraints

- Kind string: `session_close`. Event string: `session_closed` (fields `workbench_id`, `session_id`). Result keys: `outcome` (`closed` | `kept`), `summary`, `kept[]` of `{kind, name, reason, detail}`.
- Grant: `device.TypingAllowed`, the same as Stop (spec D2).
- Stop wait bound: 15 s on the hub `Clock`, polled every 250 ms. Lock wait: 5 min on `sessioncleanup.LockPath(cfg.DBPath(), repo)`. Cleanup bound: 10 min `context.WithTimeout` around the apply.
- Mark stamp: `time.Now().UTC().Format(time.RFC3339Nano)`. The hub's clear and DELETE are both `WHERE id=? AND delete_requested_at=?` with that stamp.
- Copy, exact:
  - "Close Session…", "Close this session?", "The agent is working. Stop it and close this session?", "Stop and Close", "Close Session".
  - "Its worktree and branch are removed only if it has no unsaved changes and its commits are merged or pushed."
  - "Close · Sending…", "Close · Waiting for your tower…", "Close · Closing on your tower…".
  - "Session closed", "Not closed: work was kept".
  - "The session stays. Commit or push the work, then close it again, or clean it up on your tower."
  - "The agent did not stop. Nothing was closed.", "This session is already closing.", "That session no longer exists."
  - "Could not clean up: <error>. Nothing was removed."
  - "This session is being closed from your iPhone.", "This session was closed."
  - "The tower stopped during the close. Check the session on your tower."
- No real wall-clock waits in tests: a fake `Clock` and a fake port. Tests that create git repositories call `gittest.DisableBackgroundGit()` in `TestMain`.
- Public repo: no live ids, names, paths or emails in tests and fixtures.
- Never weaken a guard test. Allowlist additions carry a reason line.

## Review Focus

1. **A close during a Mac Resume.** The row must never be deleted under a live run: a live re-check before the DELETE, and a stamp-conditional DELETE. Test `TestSessionClose_RunAppearsDuringCleanup` and `TestSessionClose_MarkReplacedIsKept` in Task 1.
2. **A Desktop delete racing a phone close.** Nobody runs the DELETE twice, and the Desktop drops its queue entry when its mark wrote zero rows. Tests `TestSessionClose_DesktopMarkedFirst` (Task 1) and `testCommitSkipsARowMarkedElsewhere` (Task 2).
3. **A hub stop between mark and decide.** The row stays hidden but is recovered by the Desktop re-queue on hub reconnect. Test `testHubReconnectRequeuesMarkedRows` (Task 2).
4. **An older tower without the kind.** The dispatcher answers `unsupported`, and the phone shows "Update Watchtower on your tower to close sessions from here." as a `FailedNotice`. There is no capability mechanism, so the item is not hidden; this deviates from the spec's §7 and is recorded as a decision. Test `testCloseUnsupportedShowsUpdateHint` (Task 4).
5. **A reason code with no group.** Unknown codes count as `couldNot`, and the shared fixture fails both Go and Swift when a new code lacks a group. Tests `TestCloseOutcomeGroupsCoverEveryReasonCode` (Task 1) and `testOutcomeGroupsFixtureMatchesSwift` (Task 2).

---

### Task 1: Go — `session_close` in the hub

**Depends on:** none. **Board:** #2828.

**Files:**
- Create:
  - `internal/hub/actions/handlers/session_close.go`
  - `internal/hub/actions/handlers/session_close_test.go`
  - `internal/sessioncleanup/close.go`
  - `internal/sessioncleanup/close_test.go`
  - `internal/sessioncleanup/testdata/outcome_groups.json`
- Modify:
  - `internal/db/terminal_sessions.go`: three helpers.
  - `internal/db/deleting_rows_guard_test.go`: allowlist.
  - `internal/hub/actions/dispatcher.go`: kind lists.
  - `internal/hub/actions/handlers/nudge.go`
  - `internal/hub/actions/handlers/deps.go`: the `Deps` field, `Handlers.closing`, registration.
  - `internal/hub/hub.go`: `Options.SessionClose`.
  - `internal/hub/wiring.go`: deps and the `session_closed` event.
  - `internal/hub/control.go`: `EventSessionClosed = "session_closed"`.
  - `cmd/sync.go`: `o.SessionClose`.
  - `cmd/workbench_cleanup_auto.go`: `liveRows` moves to `sessioncleanup.LiveRows`.
  - `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`: `action_effect_kinds` gets `session_close`. Go's `TestNudgeTableMatchesTheSharedFixture` reads it.
  - Kind-list tests: `handlers/automation_test.go:218-225`, `handlers/session_start_test.go:691`.

**Interfaces:**
- Produces (DB):
  - `func (db *DB) MarkTerminalDeleteRequested(ctx context.Context, id int64, stamp string) (bool, error)` (true = marked).
  - `func (db *DB) ClearTerminalDeleteRequested(ctx context.Context, id int64, stamp string) error`.
  - `func (db *DB) DeleteMarkedTerminalSession(ctx context.Context, id int64, stamp string) (bool, error)`.
- Produces (sessioncleanup):
  - `func ApplyClose(ctx context.Context, d Deps, r Request, liveNow func(context.Context) ([]int64, error)) (Result, error)`: sets `r.liveNow`, `RequireEnded=false`, no item filter, terminate on.
  - `func LiveRows(runs map[int64]time.Time, err error) (map[int64]bool, error)`.
  - `type CloseGroup string` with values `"kept_on_purpose" | "not_ours" | "could_not"`.
  - `func GroupOf(reason string) CloseGroup` (unknown → `could_not`).
  - `func CloseOutcome(res Result) (clean bool, kept []KeptItem)`.
  - `type KeptItem struct{ Kind, Name, Reason, Detail string }`.
- Produces (handlers):
  - `type CloseRequest struct{ WorkbenchID, SessionID int64; Live []int64; LiveNow func(context.Context) ([]int64, error) }`.
  - `Deps.SessionClose func(ctx context.Context, r CloseRequest) (sessioncleanup.Result, error)`.
  - `Deps.SessionClosed func(workbenchID, sessionID int64)` (nil = none).
- Produces (Desktop fixture): `outcome_groups.json` as `{"<reason>": "<group>", …}` covering every code in `testdata/reason_codes.json`. Task 2 reads it from Swift.

- [ ] **Step 1: Write the failing DB tests** in `internal/db/terminal_sessions_test.go`:
  - `TestMarkTerminalDeleteRequested_OnlyWhenUnmarked`: the first call gives true; a second with another stamp gives false; the column holds the first stamp.
  - `TestClearTerminalDeleteRequested_OnlyItsOwnStamp`: clear with another stamp leaves the mark.
  - `TestDeleteMarkedTerminalSession_OnlyItsOwnStamp`: false and the row stays when the stamp differs; true and the row is gone when it matches.
- [ ] **Step 2: Run** `go test ./internal/db -run 'TestMarkTerminal|TestClearTerminal|TestDeleteMarkedTerminal'`. Expect a FAIL (undefined).
- [ ] **Step 3: Implement the three helpers** with the SQL from the spec §4.3 steps 5–7. Add each name to the `lookupByID` allowlist in `deleting_rows_guard_test.go` with the reason "acts on the row it marked (phone close, PROJ-17 amendment, ask #2372)".
- [ ] **Step 4: Run** `go test ./internal/db`. Expect a PASS, `TestProj17_DeletingRowsLeaveEveryList` included.
- [ ] **Step 5: Write the failing sessioncleanup tests** in `close_test.go`:
  - `TestCloseOutcomeGroupsCoverEveryReasonCode`: every code in `reason_codes.json` has a group in `outcome_groups.json`, and `GroupOf` returns it.
  - `TestGroupOfUnknownIsCouldNot`.
  - `TestCloseOutcome_CleanWhenOnlyNotOurs`.
  - `TestCloseOutcome_KeptListsKeptOnPurposeAndCouldNot`: `notOurs` items are left out of `kept`.
  - `TestApplyClose_RechecksLiveRuns`: a `liveNow` that reports the session live at the re-check keeps its worktree as `process_running` or `session_in_it`.
  - `TestLiveRows_*`: move the existing `liveRows` tests from `cmd`.
- [ ] **Step 6: Run** `go test ./internal/sessioncleanup -run 'TestCloseOutcome|TestGroupOf|TestApplyClose|TestLiveRows'`. Expect a FAIL.
- [ ] **Step 7: Implement `close.go`** and the fixture. The groups are copied verbatim from `SessionAutoCleanupOutcome` (Swift, `WatchtowerCore`), reading each code there. Move `liveRows` to `LiveRows` and make `cmd/workbench_cleanup_auto.go` call it.
- [ ] **Step 8: Run** `go test ./internal/sessioncleanup ./cmd -run 'Cleanup|LiveRows'`. Expect a PASS.
- [ ] **Step 9: Write the failing handler tests** in `session_close_test.go`, with a fake `SessionPort`, a fake clock, a temp DB and a fake `SessionClose`. Each test asserts the outcome status, reason, message and the row's final state:
  - `TestSessionClose_NoGrantRefused` gives `device_not_allowed`, and the row is unmarked.
  - `TestSessionClose_MarkedRowNotFound`.
  - `TestSessionClose_DesktopMarkedFirst`: the row is marked before the call. Expect `not_found`, `SessionClose` not called, and the mark unchanged.
  - `TestSessionClose_SecondCloseRefused`: the second call runs while the first blocks inside `SessionClose`. Expect a conflict with "This session is already closing."
  - `TestSessionClose_LiveSessionStoppedThenClosed`: `StopLaunch` is called with the observed run, and `Live` returns exited on the next poll. Expect `closed`, the row gone, and `SessionClosed` called with (workbench, session).
  - `TestSessionClose_AgentDoesNotStop`: the fake clock is advanced past 15 s. Expect a conflict with "The agent did not stop. Nothing was closed." and the row unmarked.
  - `TestSessionClose_KeptClearsTheMark`: `SessionClose` returns `uncommitted_changes`. Expect applied with `outcome: "kept"`, a `kept[0].reason`, the row unmarked and no event.
  - `TestSessionClose_LockTimeoutClearsTheMark`: `SessionClose` returns an error. Expect "Could not clean up: …. Nothing was removed." and the row unmarked.
  - `TestSessionClose_GitRefusedIsKept`.
  - `TestSessionClose_RunAppearsDuringCleanup`: `Live` reports a run after the apply. Expect `kept` with `process_running`, the row present and unmarked.
  - `TestSessionClose_MarkReplacedIsKept`: `SessionClose` overwrites the mark while it runs. Expect `kept` with `session_in_it`, and the row present.
  - `TestSessionClose_ClosedNotifiesTheDesktop`: also covers nil `SessionClosed`.
  - `TestSessionClose_LateOutcomeEchoes`: the pattern of `late_echo_test.go`.
  - `TestSessionClose_ReplayAfterStopIsOutcomeUnknown`: the dispatcher-level claim test pattern.
  - `deleting_row_test.go`: add a `session_close` case.
- [ ] **Step 10: Run** `go test ./internal/hub/actions/handlers -run TestSessionClose`. Expect a FAIL.
- [ ] **Step 11: Implement `sessionClose`** in `session_close.go`, following spec §4.3 steps 1–9.
  - Register it in `deps.go` only when `Deps.SessionClose != nil`.
  - Add `session_close` to `NonIdempotentKinds`, `ReceivedEchoKinds` and `sessionRequestKinds`; add `"session_close": sessionSlices` to `NudgeTable`.
  - Update the shared fixture and the two kind-list tests.
  - The `closing map[int64]bool` lives under `Handlers.mu`, removed in a `defer`.
- [ ] **Step 12: Wire it up.**
  - `hub.Options.SessionClose`: the `wiring.go` deps carry it through, and `deps.SessionClosed` notifies the Desktop with `EventSessionClosed`, mirroring `BringForward` at `wiring.go:340`.
  - In `cmd/sync.go`, set `o.SessionClose` to a closure that:
    - builds `sessioncleanup.Request{WorkbenchID, SessionID, LiveSessions}`;
    - sets the `Lock` to `fsutil.LockFile` on `LockPath`, with a 5-minute context;
    - wraps the call in a 10-minute `context.WithTimeout`;
    - calls `sessioncleanup.ApplyClose(ctx, cleanupDeps(database), req, liveNow)`, where `liveNow` comes from `port.Runs` through `LiveRows`.
  - If `fsutil` has no waiting lock, use the one `cmd/workbench_cleanup.go` uses for the CLI.
- [ ] **Step 13: Run**:
  - `go test ./internal/hub/... ./internal/db ./internal/sessioncleanup`
  - `go test ./cmd -run 'Cleanup|Hub|Sync'`
  - `make lint-diff`

  Expect a PASS, and no new lint issues.
- [ ] **Step 14: Commit** `feat(hub): session_close — close a session from the phone with its cleanup (#2828)`.

### Task 2: Desktop — drop a row closed elsewhere, refuse Resume while closing

**Depends on:** Task 1 (the event name and `outcome_groups.json`). **Board:** #2829.

**Files:**
- Modify:
  - `WatchtowerDesktop/Sources/WatchtowerCore/Services/HubControlClient.swift`: `case sessionClosed(workbenchID: Int64, sessionID: Int64)`, decoded from `"session_closed"`.
  - `WatchtowerDesktop/Sources/Services/HubCenter.swift`: route it, and call the re-queue on reconnect after a drop.
  - `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+AutoCleanup.swift`: `dropClosedElsewhere`, a reusable re-queue, and the Resume checks.
  - `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+PendingDeletes.swift`: skip zero-count marks.
  - `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/TerminalSessionQueries.swift`: `markDeleteRequested` returns the ids it marked.
  - `TargetStartError`: `.closingElsewhere`, `.closedElsewhere`.
- Test:
  - `WatchtowerDesktop/Tests/Core/SessionCloseOutcomeGroupsTests.swift`
  - `WatchtowerDesktop/Tests/WorkbenchesViewModelAutoCleanupTests.swift` (new cases)
  - `Tests/Core/HubControlClientTests` (decode case)

**Interfaces:**
- Consumes: event `session_closed {workbench_id, session_id}`; `internal/sessioncleanup/testdata/outcome_groups.json`.
- Produces:
  - `func dropClosedElsewhere(_ id: Int64)` on `WorkbenchesViewModel`.
  - `func requeueDeletingRows() async`: the body of `requeueDeletingRowsAtLaunch` without the once-per-launch guard. The launch caller keeps its guard.
  - `package static func markDeleteRequested(_ db: Database, ids: [Int64], at: Date) throws -> Set<Int64>`.

- [ ] **Step 1: Write the failing tests**:
  - `testOutcomeGroupsFixtureMatchesSwift`: every entry of `outcome_groups.json` maps to the same group in `SessionAutoCleanupOutcome`. The path is found from the test file's directory by walking up to the repo root, like other fixture readers.
  - `testSessionClosedEventDecodes`.
  - `testSessionClosedEventDropsTheRow`: the row is gone from the panel rows, and no cleanup is queued.
  - `testResumeRefusesARowClosingFromThePhone`: the DB row has `delete_requested_at` set by the test; the row is not in `notFullyCleaned` or the queue. Expect `TargetStartError.closingElsewhere` and the mark unchanged.
  - `testResumeOfAGoneRowSaysClosedElsewhere`.
  - `testCommitSkipsARowMarkedElsewhere`: the row is pre-marked, then the Undo window ends. Expect no cleanup queued, the row dropped, and a notice "Being closed from your iPhone".
  - `testHubReconnectRequeuesMarkedRows`: a marked non-live row the VM does not know is queued once after a reconnect; a row already queued is not queued twice.
- [ ] **Step 2: Run** `make test-swift FILTER='SessionCloseOutcomeGroupsTests|WorkbenchesViewModelAutoCleanupTests|HubControlClientTests'`. Expect a FAIL.
- [ ] **Step 3: Implement** spec §5.3.
  - The fresh read in Resume is a by-id read of `delete_requested_at`: add it to `SwiftDeletingRowsGuardTests`'s by-id allowlist with a reason.
  - Existing callers of `markDeleteRequested` use the returned set to skip unmarked ids.
- [ ] **Step 4: Run** `make test-swift FILTER='WorkbenchesViewModel|WorkbenchSessionDelete|SessionDeletePolicy|SwiftDeletingRowsGuard|SessionCloseOutcomeGroups|HubControlClient'` and `make lint-swift`. Expect a PASS, with the testProj17_/testProj18_ guards unchanged.
- [ ] **Step 5: Commit** `feat(desktop): drop a session the phone closed; refuse Resume while it closes (#2829)`.

### Task 3: Kit — kind, params, result

**Depends on:** none (it shares `hub_contract_cases.json` with Task 1; whichever merges second takes both lines). **Board:** #2830.

**Files:**
- Modify:
  - `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionRequestPayload.swift`: `case sessionClose = "session_close"`, placed last in the workbench group.
  - `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionEffectKinds.swift`
  - `WatchtowerKit/Sources/.../WorkbenchActionParams.swift`: `struct SessionCloseParams: Codable, Equatable {}`.
  - `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`
- Create:
  - `WatchtowerKit/Sources/WatchtowerKit/Workbench/SessionCloseResult.swift`
  - `WatchtowerKit/Sources/WatchtowerKit/Workbench/CleanupReasonText.swift`
- Test:
  - `RelayPayloadTests.testAllActionKindsAreStable`
  - `WorkbenchMirrorFixtureTests.testWorkbenchActionKindsAreFrozen`: the window grows to `suffix(29)`, with a comment naming `session_close`.
  - `WorkbenchActionParamsTests`
  - new `SessionCloseResultTests`

**Interfaces:**
- Produces:
  - `struct SessionCloseResult: Equatable { enum Outcome { case closed, kept }; let outcome: Outcome; let summary: String; let kept: [KeptItem] }`.
  - `struct KeptItem: Equatable { let kind, name, reason, detail: String }`.
  - `static func decode(_ result: [String: JSONValue]?) -> SessionCloseResult?`: a missing or unknown `outcome` decodes as `.kept`, and a nil result gives nil.
  - `enum CleanupReasonText { static func words(_ reason: String) -> String }`: e.g. `uncommitted_changes` → "uncommitted changes", `unpushed_commits` → "not pushed", `process_running` → "a process is still running", unknown → "could not be removed".

- [ ] **Step 1: Write the failing tests**:
  - `testSessionCloseKindIsStable` (inside `testAllActionKindsAreStable`).
  - `testSessionCloseParamsEncodeEmpty`.
  - `testDecodesClosed`, `testDecodesKeptWithItems`, `testUnknownOutcomeIsKept`.
  - `testEveryReasonCodeHasWords`: reads `internal/sessioncleanup/testdata/reason_codes.json` through the repo-root fixture path used by other Kit fixture tests. Every code maps to a non-fallback string.
- [ ] **Step 2: Run** `make kit-test FILTER='RelayPayloadTests|WorkbenchMirrorFixtureTests|WorkbenchActionParamsTests|SessionCloseResultTests'`. Expect a FAIL.
- [ ] **Step 3: Implement** the types above.
- [ ] **Step 4: Run** the same command. Expect a PASS. Then run `make lint-swift`.
- [ ] **Step 5: Commit** `feat(kit): session_close kind, params and result (#2830)`.

### Task 4: iPhone — Close Session in the menu and the list, result rows

**Depends on:** Task 3. **Board:** #2831.

**Files:**
- Modify:
  - `WatchtowerMobile/Sources/Features/Workbench/SessionActionsModel.swift`: `canClose`.
  - `WorkchatModel.swift`: menu item `.close`, placed last with a divider.
  - `WorkchatView.swift`:
    - a confirmation dialog;
    - a `CloseRowView` beside `StopRowView`;
    - a `KeptNotice`;
    - popping back on closed.
  - `SessionStarter.swift`: `close(sessionID:)`, `closeRows`, and `receiveApplied` routing.
  - `SessionStartModels.swift`: copy in `SessionStartText`.
  - `WorkbenchView.swift`: `SessionCard` rows get `.contextMenu` with Close Session….
  - The demo seed: one closed and one kept example.
- Test:
  - `WatchtowerMobile/Tests/.../SessionCloseWiringTests.swift`
  - `WorkchatWiringTests`: the menu list gains `.close`.

**Interfaces:**
- Consumes: `ActionRequestPayload.Kind.sessionClose`, `SessionCloseParams`, `SessionCloseResult.decode`, `CleanupReasonText.words`.
- Produces: `func close(sessionID: Int64)` on `SessionStarter`; `SessionStartText.closeConfirmLive`, `.closeConfirm`, `.closeDetail`, `.closeKeptTitle`, `.closeKeptBody`, `.closeUnsupported`.

- [ ] **Step 1: Write the failing tests** in `SessionCloseWiringTests`:
  - `testCloseHiddenWithoutTypingGrant`.
  - `testCloseShownForLiveAndEndedSessions`.
  - `testLiveConfirmationAsksToStopAndClose`: the copy is exact.
  - `testCloseSendsSessionCloseWithEmptyParams`.
  - `testClosedOutcomePopsAndToasts`.
  - `testKeptOutcomeShowsKeptNoticeWithReasons`: e.g. "Worktree login-crash: uncommitted changes".
  - `testFailedOutcomeShowsFailedNotice`.
  - `testCloseUnsupportedShowsUpdateHint`: reason `unsupported` gives "Update Watchtower on your tower to close sessions from here."
  - `testCloseExpiredShowsFailure`.
  - `testListContextMenuOffersClose`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=SessionCloseWiringTests` (with `OS=26.4` in `MOBILE_DEST`; see the StoreKit note). Expect a FAIL.
- [ ] **Step 3: Implement** the spec's §2 screens per the approved mockup (`docs/design/mockups/phone-session-close/index.html`, screens 1–6). The kept card is an orange-tinted card with Dismiss.
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='SessionCloseWiringTests|WorkchatWiringTests|StartSheetWiringTests|SessionInputWiringTests|PermissionAnswerWiringTests|PermissionCardTests'` and `make lint-swift`. Expect a PASS. Take screenshots with `make mobile-shots` and look at the menu, the confirmation, the kept card and the context menu.
- [ ] **Step 5: Commit** `feat(mobile): close a session from the phone (#2831)`.

### Task 5: Docs and inventory

**Depends on:** Tasks 1–4. **Board:** #2832.

**Files:**
- Modify:
  - `docs/inventory/workbench.md`: amendments for PROJ-17 and PROJ-18, dated 2026-12-12, "owner approved in ask #2372", following spec §8.
  - `docs/features/mobile-companion.md`: a phone section on session close.
  - `docs/features/workbench.md`: delete paths gain the hub close.
  - `docs/features/README.md`: the summary of both notes, naming `session_close`, `session_closed` and `sessioncleanup.ApplyClose`.
  - `docs/guide/<phone sessions page>`: a short "Close a session" paragraph per `docs/guide/WRITING.md`.

- [ ] **Step 1: Write the doc changes.**
- [ ] **Step 2: Run** `go test ./docs/guide`. Expect a PASS (8 KB cap).
- [ ] **Step 3: Commit** `docs: phone session close — notes, guide, PROJ-17/18 amendments (#2832)`.

## Execution

- Lanes: Task 1 and Task 3 run in parallel. Task 2 starts after Task 1, and Task 4 after Task 3; those two run in parallel. Task 5 comes last.
- Each lane passes the inner loop above. Before merging into the umbrella, the controller runs the full CI set in the lane's worktree:
  - `make test`, `make test-swift`, `make lint-all`;
  - `make mobile-test` for Task 4;
  - `scripts/leak-check.sh`.
- After Task 5 it runs once more on the umbrella, then the umbrella PR goes to main.
