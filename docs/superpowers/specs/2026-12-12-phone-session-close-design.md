# Close a workbench session from the iPhone — design

**Board:** feature #2826 (under #2), tasks #2827–#2832
**Mockup:** [`docs/design/mockups/phone-session-close/index.html`](../../design/mockups/phone-session-close/index.html)
**Touches:** `internal/hub/actions/handlers`, `internal/hub`, `internal/sessioncleanup`, `cmd` (hub wiring), WatchtowerDesktop (hub events, Resume refusal), WatchtowerKit (action kind, params, result), WatchtowerMobile (menu, list, feed rows), docs.

## 1. Goal

From the iPhone the owner can close any workbench session. Closing does three things:

1. It stops the agent if it runs.
2. It runs the same session cleanup as a Desktop delete: the session's worktree, its branch and leftover processes, under every PROJ-18 catch.
3. It removes the session's row.

Nothing unsaved is ever lost. When the cleanup keeps something, the session stays on both devices as an ordinary finished session. The phone lists what was kept and why, and the rest is finished on the Mac.

Out of scope:

- An Undo window on the phone. The confirmation dialog replaces it.
- Closing several sessions at once.
- A phone version of the Mac's Clean Up screen.

## Decisions

- D1. Plan approved; the spec comes first. Source: ask #2367.
- D2. The phone needs the same grant as Stop: `device.TypingAllowed`. Source: ask #2367.
- D3. When the cleanup cannot remove everything, the phone shows the reasons and the row stays. The rest is finished on the Mac. Source: ask #2367.
- D4. A live session can be closed after the confirmation "The agent is working. Stop it and close this session?". Source: ask #2367.
- D5. The screens are those of the mockup (screens 1–6). Source: ask #2371.

## 2. User flow (mockup screens 1–6)

- **Entry points.**
  - The session screen's ⋯ menu (`WorkchatModel.menu`) gets a **Close Session…** item. It is destructive and sits last, after a divider.
  - A long press on a session row in the workbench's session list (`SessionCard` rows) opens a context menu with the same item.
  - Both show only while the phone may type into sessions (D2), for any session state.
- **Confirmation.**
  - Live session: "The agent is working. Stop it and close this session?" with the button **Stop and Close**.
  - Otherwise: "Close this session?" with the button **Close Session**.
  - Both carry the second line "Its worktree and branch are removed only if it has no unsaved changes and its commits are merged or pushed."
- **Progress.** The feed shows a row like Stop's today. It reads `Close · Sending…`, or `Waiting for your tower…` while the tower is away. Once the tower has the request (received echo) it reads `Close · Closing on your tower…`. After 30 s the result is late but still comes (the `held` path of `withLateOutcome`).
- **Closed.**
  - From the session screen, the phone pops back to the workbench.
  - A toast shows "Session closed" and the cleanup's one-line summary.
  - The row leaves the list at the slice nudge (§5.1).
- **Kept.**
  - The feed shows a card "Not closed: work was kept", with one line per kept item: kind, name and the reason in plain words.
  - Below it: "The session stays. Commit or push the work, then close it again, or clean it up on your tower." and a Dismiss button.
  - A close started from the list opens the session to show the card.
- **Failed.** A `FailedNotice` (red line + Dismiss) carries the hub's message. Nothing changed on the tower. The cases are not allowed, not found, agent did not stop, cleanup could not run, and outcome unknown.

## 3. The action `session_close`

New relay action kind `session_close`.

- **Entity:** the session id. **Params:** `{}` (`SessionCloseParams`, empty, like `SessionStopParams`).
- **Kind lists it joins:**
  - `NonIdempotentKinds`: claimed before the handler runs, so a hub that stops mid-close answers `outcome_unknown` instead of closing twice.
  - `ReceivedEchoKinds`: the phone's "Closing on your tower…".
  - `sessionRequestKinds`: the session request max age.
  - `NudgeTable`: `"session_close": sessionSlices`.
- **Result** of an applied outcome:

```json
{ "outcome": "closed" | "kept",
  "summary": "<sessioncleanup Result.Summary>",
  "kept": [ { "kind": "worktree|branch|process|…", "name": "…", "reason": "<reason code>", "detail": "…" } ] }
```

`kept` holds every plan item that was not removed:

- `keptOnPurpose` and `couldNot` items, using the same grouping as `SessionAutoCleanupOutcome` (§4.4).
- `notOurs` items are left out. They were never the session's to remove, and the Desktop's outcome ignores them too.
- The phone maps each reason code to its words through a Kit table pinned to `internal/sessioncleanup/testdata/reason_codes.json`.

**Refusals** use `failed(reason, message)`, with no result. In each case nothing on the tower changed, except `outcome_unknown` (§6):

| Case | Reason | Message |
|---|---|---|
| No typing grant | `device_not_allowed` | as Stop |
| Row missing, or already marked deleting | `not_found` | "That session no longer exists." |
| Tower with no session host and the row is live | `session_not_running` | as Stop |
| The agent did not exit within 15 s of the stop | `conflict` | "The agent did not stop. Nothing was closed." |
| The row is live and the close carries no `stop: true` (the owner confirmed a finished session; fix wave, codex P1-2) | `conflict` | "The agent started working again. Nothing was closed." Nothing is stopped. |
| Another close of this row is running in this hub | `conflict` | "This session is already closing." |
| The cleanup could not run (lock wait over 5 min, DB error, apply error) | `failed` | "Could not clean up: <error>. Nothing was removed." The mark is cleared (§4.3 step 6). |

## 4. Hub handler

### 4.1 Wiring

- `handlers.Deps` gets `SessionClose func(ctx, CloseRequest) (CloseResult, error)`. `nil` means `session_close` is not registered, so the phone gets the dispatcher's `unsupported` and hides the item (Kit capability check, §7).
- `hub.Options.SessionClose` is set in `cmd/sync.go` next to `o.SessionTitle`. It wraps `sessioncleanup.Apply` with:
  - `cleanupDeps(database)`, the CLI's deps;
  - a `Lock` that waits up to 5 min on `sessioncleanup.LockPath(cfg.DBPath(), repo)`, the same file and wait as the CLI;
  - the Desktop's request shape: `--apply`, no item filter, terminate on, `RequireEnded: false`.
- `sessioncleanup` exports one entry point, `ApplyClose(ctx, d, r, liveNow)`. It sets the unexported `Request.liveNow`, so every re-check re-reads the host's live runs, as the quiet automatic apply does. `liveNow` is `port.Runs`, converted exactly like `liveRows` in `cmd/workbench_cleanup_auto.go`; that function moves to `sessioncleanup` so both callers share it.

### 4.2 Why the hub, not the Desktop

The Desktop does not watch the DB (`WorkbenchesViewModel.swift:11`), and the phone talks to the hub. Running the close in the hub works when the Desktop app is not open. It reuses the Go cleanup the Desktop already runs, through the same package, rules, lock and reasons.

### 4.3 Steps

All of these run inside `withLateOutcome(ctx, r, "session_close", …)`.

1. **Grant.** `device.TypingAllowed`, else `device_not_allowed`.
2. **Row.** `boardSession(entity)`, which filters `NotDeletingSQL`. A marked or missing row gives `not_found`.
3. **One close per row.** An in-memory set in `Handlers` (`closing map[int64]bool` under a mutex). A second close of the same row while one runs gives the conflict refusal. The set is in memory only: a hub restart empties it, and the mark (step 5) is the durable guard.
4. **Stop.** The params carry `stop` (`SessionCloseParams(stop:)`): true when the confirmation the owner tapped was the live one. If `Sessions.Live(id)` shows a run that has not exited and `stop` is not true, refuse (conflict, "The agent started working again. Nothing was closed."), nothing stopped; the phone's next tap shows the live confirmation. Otherwise call `StopLaunch(id, run)`. `ErrRunChanged` means a fresh read: if gone, go on; if relaunched, stop that run once more, then give up with the conflict refusal. Then wait until `Live` reports no run or `Exited`. The wait is bounded at 15 s on the hub's `Clock` from the stop's start, the session host's own exit wait inside `StopLaunch` included (its `ErrStopNoExit` is the same refusal; fix wave, codex P2-8); production polls every 250 ms. `StopLaunch` gets all of it but the last second (`closeStopVerify`; half of what is left when less than 2 s remain, so a launch replaced near the end still gets its stop, `closeStopShare`); a `StopLaunch` that runs out of its share (its context, or the host client's socket deadline `os.ErrDeadlineExceeded`) is followed by one `Live` in that second, and an exited or gone run goes on (the production stop's final forget can eat the deadline after the agent exited). That run is then forgotten on the session host (`LaunchForgetter.ForgetLaunch`, best-effort under its own 2 s `closeForgetTimeout`, outside the 15 s; an error is logged and changes nothing), because an exited record left there keeps the host from going idle and handing over. The re-read after `ErrRunChanged` also gets only what is left of the budget; a host that does not answer in it is the same refusal. Past the bound: "The agent did not stop" and nothing is marked. A hostless port (`Hostless`) with a non-live row skips this step.
5. **Mark.** `db.MarkTerminalDeleteRequested(id, stamp)` runs `UPDATE terminal_sessions SET delete_requested_at=? WHERE id=? AND delete_requested_at IS NULL`. `stamp` is RFC 3339 with nanoseconds, so it is unique per close. Zero rows changed gives `not_found`: a Desktop delete won (§5.2). This is the first Go writer of the column (PROJ-17 amendment, §8). From now on the row is hidden from every list on both devices, and Start/Resume refuse it (§5.3).
6. **Clean up.** `ApplyClose` with `LiveSessions` from `port.Runs` plus `liveNow`.
   - A workbench folder that is in no git repository, with no placed or recorded worktree, has nothing to clean: `ApplyClose` answers clean with no items, with or without a git binary (fix wave, codex P2-6). The folder's links are resolved first, and only a `.git` lookup that answers "does not exist", in the folder and every parent, counts as no repository; any other lookup error, a folder that is missing, removed or cannot be resolved, falls through to the plan, which fails closed as before.
   - An error (lock timeout, plan failure, the apply's own failure) first re-reads the row (`TerminalDeleteRequestedAt`): a row the Desktop's recovery of marked rows deleted meanwhile gives `closed` (fix wave, codex P1-1). Otherwise it runs `ClearTerminalDeleteRequested(id, stamp)`: `UPDATE … SET delete_requested_at=NULL WHERE id=? AND delete_requested_at=?`. Then the cleanup-failed refusal.
   - An interrupted apply is rolled back by the cleanup's own pending file (#2402), as today.
7. **Decide.** Use `closeOutcome(result)`, a Go twin of `SessionAutoCleanupOutcome.evaluate`, pinned to the same reason groups by a shared fixture (§9).
   - **No "could not" items, and no kept-on-purpose items:** first re-check `Live(id)`. A run that appeared since step 6 is treated as kept, with reason `process_running`. If the row is still not live, run `DeleteMarkedTerminalSession(id, stamp)`: `DELETE FROM terminal_sessions WHERE id=? AND delete_requested_at=?`. One row deleted gives `closed`. Zero rows: the row is read again. Gone (the Desktop's recovery deleted it first) gives `closed`; unmarked (a Mac Resume took the mark back, §5.3) gives `kept` with the item "this session", reason `reopened`; another writer's mark gives `kept`, reason `session_in_it`. A DELETE that fails gives `kept`, reason `delete_failed`. `reopened` and `delete_failed` are hub-only codes the phone's `CleanupReasonText` names (fix wave, review M1/M2).
   - **Otherwise:** `ClearTerminalDeleteRequested(id, stamp)` gives `kept`. The row is an ordinary finished session again on both devices (D3).

   This differs from the Desktop on purpose. The Desktop keeps a not-fully-cleaned row marked in its own "Not fully cleaned" section. The phone has no such section, and D3 says the row stays.
8. **Tell the Desktop.** On `closed`, send `ControlAnswer{Event: "session_closed", WorkbenchID, SessionID}`, the same channel as `bring_forward` (`hub/wiring.go:340`). Nothing is sent on `kept`: the Desktop's in-memory row is already right.
9. **Answer** with `applied(result)`. Remove the row from `closing` in a `defer`, so every step and every panic path removes it.

### 4.4 Outcome twin

`closeOutcome` uses the reason groups listed in `SessionAutoCleanupOutcome`:

- **keptOnPurpose:** `uncommitted_changes`, `ignored_files`, `unpushed_commits`, `operation_in_progress`, `locked`, `contains_worktree`, `default_branch_unknown`.
- **notOurs:** `not_this_session`, `existed_before_session`, `created_unknown`, `main_folder`, `workbench_folder`, `claude_home`, `default_branch`, `checked_out`, and the rest of the Swift list.
- **couldNot:** every other code, unknown ones included.

The fixture `internal/sessioncleanup/testdata/outcome_groups.json` lists every code of `reason_codes.json` with its group. A Go test and a Swift Core test both read it, so the twins cannot drift. Adding a reason code without a group fails both.

## 5. Writers, races and who wins

### 5.1 Data and its writers

**`terminal_sessions.delete_requested_at`** has these writers:

- Desktop `markDeleteRequested` (conditional `IS NULL`), at the end of the Undo window.
- Desktop `clearDeleteRequested` (`IS NOT NULL`), on Resume of a Not fully cleaned row.
- **New:** hub mark (conditional `IS NULL`) and hub clear (conditional `= stamp`).

**The `terminal_sessions` row's DELETE** has these writers:

- Desktop `startSessionDeletes` (by id).
- Go `sessionstart` (a failed start's own row).
- **New:** the hub (conditional `= stamp`).

**Worktrees and branches** are written by every cleanup caller: the CLI from the Desktop, the daemon pass, and the new hub close. They are serialised by the per-repository flock (`LockPath`).

**The phone's session list** comes from the `terminal_session` slice, which filters `NotDeletingSQL`. The `session_close` nudge refreshes it right after the outcome, so the row goes at once and does not wait for the 30 s tick. While the close runs, the row is marked and so already hidden; on `kept` it comes back at the nudge.

### 5.2 Races

| Race | Winner | Why / test |
|---|---|---|
| Phone close vs Desktop delete of the same row | Whoever marks first. Both marks are `WHERE delete_requested_at IS NULL`. | The loser of a hub-side race gets `not_found`. A Desktop that loses still queues its cleanup: its own mark wrote zero rows, but its in-memory flow does not read the count. Its run waits on the flock, re-plans, and finds the row gone (hub `closed`) or the work kept. **Change in Task 3:** `markDeleteRequested` returns the count, and a zero-count row is dropped from the Desktop's queue with "Being closed from your iPhone". Tests: `TestSessionClose_DesktopMarkedFirst` (Go), `testCommitSkipsARowMarkedElsewhere` (Swift). |
| Phone close vs a Desktop list load already in flight | The next reload. | A load that read its rows before the hub's mark and lands after `session_closed` shows the closed row again (v1 limit, fix wave codex P2-7). Every list query filters marked rows, every action on the row re-reads it (Resume answers "This session was closed."), and the next reload drops it. |
| Phone close vs a second phone close (two phones, or a replay) | The first one. | A replay is answered from the claim (non-idempotent). A second action on the same row gets the in-memory conflict, or `not_found` once marked. Test: `TestSessionClose_SecondCloseRefused`. |
| Phone close vs Mac Resume of the same row | The mark, once written. | Resume (`clearDeleteRequestForResume`) re-reads the row's `delete_requested_at` fresh. A set mark the Desktop did not write gets "This session is being closed from your iPhone". Before the mark there is no conflict: the hub's step 6 sees the live run as `process_running` / `session_in_it`, so `kept`, and the mark is cleared. A Resume that read no mark just before step 5 and launches after step 7's live re-check is the remaining window. The hub's DELETE is conditional, but Resume does not clear the mark (it read none), so the DELETE goes through. The Desktop's launch then finds the row gone and fails with "This session was closed" (Task 3: Resume re-reads the row after its launch-free checks). Nothing unsaved is lost: the cleanup removed only clean work. Tests: `testResumeRefusesARowClosingFromThePhone`, `TestSessionClose_RunAppearsDuringCleanup`. |
| Phone close vs daemon cleanup pass | Serialised by the flock. | The daemon only tries the lock and skips a busy repository. Its candidates (`EndedSessionsForCleanup`) exclude marked rows. Test: existing auto tests plus `TestSessionClose_WaitsForTheRepositoryLock`. |
| Phone close vs Desktop Clean Up screen apply | Serialised by the flock. | The Clean Up screen lists only unmarked rows. A screen opened before the mark applies after the hub, re-plans, and finds the items gone. |
| Phone close vs phone/MCP Start or `open_existing` of the row | The mark. | `boardSession`/`open_existing` filter `NotDeletingSQL` (PROJ-17), so they get `not_found` / a new session. Covered by `TestProj17_DeletingRowsLeaveEveryList`. |

### 5.3 Desktop changes (Task 3)

- `HubControlClient` decodes the event `session_closed{workbench_id, session_id}`. `HubCenter` routes it to `WorkbenchesViewModel.dropClosedElsewhere(id)`. That removes the row from memory (panel, switchers, ⌘1…⌘9, status) and closes a terminal view showing it, with no cleanup and no notice. A hidden window gets it at the next `reload`.
- Resume refuses a row whose `delete_requested_at` is set in a fresh DB read, unless the row is one of the Desktop's own cleanup's (`notFullyCleaned`, `closedForCleanup`, the running auto cleanup; `ownsDeletingRow`). A row in the Desktop's Undo window wrote no mark, so a mark on it is the hub's and refuses too, and a row whose delete write is in flight gets `.cleaningUp` (fix wave, codex P2-4). The error is `TargetStartError.closingElsewhere` with the text "This session is being closed from your iPhone."
- Start fresh re-reads the mark inside its write and refuses a marked row with the same text, nothing launched or reset (fix wave, codex P2-5; `testStartFreshRefusesARowThePhoneMarked`).
- After Resume's checks, a fresh read that finds no row gives "This session was closed."
- `markDeleteRequested` returns the number of rows changed (§5.2, row 1).
- On the hub control connection coming back after a drop (a hub restart), the Desktop runs its launch re-queue again: `requeueDeletingRowsAtLaunch`'s body, without the once-per-launch guard; rows already queued are skipped. That recovers a hub that stopped between mark and decide (§6). A row the requeue cleans is deleted by the Desktop as today, under the same rules.

## 6. Failures (per new path)

| Path | Failure | What happens | Test |
|---|---|---|---|
| Phone → hub | Tower away | The action waits in the relay queue: `Waiting for your tower…`. The request max age is the session request age; when it expires the phone gets `expired` as for Stop. | Kit: `testCloseExpiredShowsFailure` |
| Hub, step 4 (stop) | Agent ignores the stop | Bounded 15 s wait on the hub Clock → conflict; nothing marked. | `TestSessionClose_AgentDoesNotStop` (fake port, fake clock) |
| Hub, steps 5–7 | Hub process stops after the mark, before the decision | The claim answers `outcome_unknown` on the next connect. The phone shows "The tower stopped during the close. Check the session on your tower." The mark stays, so the row is hidden. Recovery: the Desktop re-queue on hub reconnect, or at the next app launch. That is the Desktop delete path with its own Not fully cleaned outcome. The cleanup's pending file undoes a half-done removal (#2402). | `TestSessionClose_ReplayAfterStopIsOutcomeUnknown` (dispatcher with claim store); Swift `testHubReconnectRequeuesMarkedRows` |
| Hub, step 6 | Repository lock held over 5 min | Error → mark cleared → "Could not clean up". The row is visible again. | `TestSessionClose_LockTimeoutClearsTheMark` |
| Hub, step 6 | Apply fails part-way (git refused) | Item `couldNot` → `kept` with that reason; the mark is cleared. | `TestSessionClose_GitRefusedIsKept` |
| Hub, step 7 | A run appears after the apply | Live re-check → `kept` (`process_running`); no DELETE. | `TestSessionClose_RunAppearsDuringCleanup` |
| Hub, step 7 | Mark changed under us | DELETE zero rows → re-read: another writer's mark → `kept` (`session_in_it`); mark cleared → `kept` (`reopened`); row gone → `closed`. | `TestSessionClose_MarkReplacedIsKept`, `TestSessionClose_MarkClearedIsReopened`, `TestSessionClose_RowDeletedElsewhereIsClosed` |
| Hub, step 8 | Desktop not connected | The event is dropped. The Desktop's next `reload` (launch, workbench switch) reads the DB without the row. | `TestSessionClose_ClosedNotifiesTheDesktop` (sink records the event; nil sink is fine) |
| Hub → phone | Outcome after 30 s | `held`, then the late echo carries the final outcome (`withLateOutcome`). | `TestSessionClose_LateOutcomeEchoes` |
| Phone | App killed while waiting | The outcome lands in the outbox on the next launch, as for every action; the feed row resolves then. | covered by existing outbox tests; Kit `testCloseOutcomeAfterRelaunch` |

## 7. Kit and iPhone

**Kit (Task 4):**

- `ActionRequestPayload.Kind.sessionClose = "session_close"`, `SessionCloseParams` (empty).
- `ActionEffectKinds` entry and the fixture section `action_effect_kinds`.
- `SessionCloseResult` decoding (`outcome`, `summary`, `kept[]`), with unknown outcome values treated as `kept`.
- The reason-code words table and the outcome group fixture reader.

**iPhone (Task 5):**

- `SessionActionsModel.canClose = typing && !closing`, for any state.
- `SessionStarter.close(sessionID:)` puts a `closeRows` entry next to `stopRows`.
- `receiveApplied` sorts by `result.outcome`:
  - `closed`: pop to the workbench and show a toast.
  - `kept`: a `KeptNotice` card.
  - `failed`: a `FailedNotice`.
- Confirmation copy (§2) is chosen by `SessionActionsModel.live`.
- The list's context menu is on `SessionCard` rows.
- The item is hidden when the hub does not support the kind, detected by the dispatcher's `unsupported` on an older tower. The capability check follows the existing pattern for new kinds.
- The demo seed shows one `closed` and one `kept` example for screenshots.

## 8. Behaviour inventory changes (owner approval asked in this review)

- **PROJ-17 amendment.**
  - The hub becomes a second writer of `delete_requested_at` (mark `IS NULL`, clear and DELETE conditional on its own stamp).
  - A phone close has a confirmation instead of the Undo window.
  - A marked row's lists stay hidden on both devices as today.
  - A not-fully-cleaned phone close clears its mark, unlike a Desktop delete, which keeps the row in Not fully cleaned (D3).
  - The Desktop drops a row the hub deleted (`session_closed`) and refuses Resume of a row the phone is closing.
- **PROJ-18 amendment.** "Every Desktop delete applies the session cleanup" becomes "every delete, from the Desktop or the iPhone, applies the session cleanup". The hub's apply uses the same request (no item filter, terminate on), the same lock file with the CLI's 5-minute wait, and the same outcome groups (shared fixture). The 10-minute watchdog is the Desktop's around its CLI child. The hub has no child, so its apply runs under the hub action's context. Since it does not end at 30 s (`withLateOutcome`), the hub adds its own 10-minute `context.WithTimeout` around step 6.

## 9. Guard tests that read the touched code

| Guard | Fails? | Fix |
|---|---|---|
| `internal/db/deleting_rows_guard_test.go` `TestProj17_DeletingRowsLeaveEveryList` + `lookupByID` allowlist | Yes: the new by-id reads/writes (`MarkTerminalDeleteRequested`, `ClearTerminalDeleteRequested`, `DeleteMarkedTerminalSession`) touch `terminal_sessions` without `NotDeletingSQL`. | Add them to the allowlist with a reason ("acts on the row it marked"). Owner approval is part of the PROJ-17 amendment. |
| `handlers/nudge_fixture_test.go` `TestNudgeTableMatchesTheSharedFixture` | Yes: the new kind. | Add `session_close` to the shared fixture `hub_contract_cases.json`. |
| `handlers/automation_test.go:218-225`, `session_start_test.go:691` (kind lists) | Yes. | Add the kind. |
| Kit `RelayPayloadTests.testAllActionKindsAreStable` | Yes. | Add the case. |
| Kit `WorkbenchMirrorFixtureTests.testWorkbenchActionKindsAreFrozen` (`allCases.dropLast(15).suffix(28)`) | Yes: a new enum case shifts the window. | Put the new case at the end of the workbench group so the window grows by one: `suffix(29)`, with a comment. |
| Kit `WorkbenchActionParams` tests (`SessionStopParams` :1056) | No. | Add `SessionCloseParams` next to it. |
| `sessioncleanup` `TestProj18_*`, `cmd/workbench_cleanup_test.go` | No: `Apply` is unchanged. `liveRows` moves package, and its test moves with it. | none |
| `handlers/deleting_row_test.go` | No: `boardSession` is unchanged. | Add a case: close of a marked row gives `not_found`. |
| Swift `SwiftDeletingRowsGuardTests` | Maybe: the new fresh read in Resume reads `delete_requested_at` on purpose. | It is a by-id read; add it to that guard's by-id allowlist with a reason. |
| Swift `WorkbenchesViewModelPendingDeleteTests`, `WorkbenchSessionDeleteTests` (testProj17_/testProj18_), `WorkbenchesViewModelAutoCleanupTests`, `Core/SessionDeletePolicyTests` | No, if `markDeleteRequested`'s new count is ignored by existing callers. Task 3 checks this. | none expected; new tests added beside them |
| Phone `StartSheetWiringTests.testStopSendsSessionStopForALiveSessionOnly`, `WorkchatWiringTests:271`, `SessionInputWiringTests:89`, `PermissionAnswerWiringTests:175`, `PermissionCardTests ~281` | `WorkchatWiringTests` may pin the menu's items. | Add Close Session to the expected list. The others are unchanged. |
| `sessionstart/start_test.go:440`, `hub/session_port_test.go:81`, `session_start_test.go:650` | No. | none |

## 10. Tasks (each promise above maps here)

1. **Spec + mockup** (#2827): this file and the mockup.
2. **Go hub** (#2828):
   - §3 kind and lists; §4 handler, wiring and `ApplyClose`; the `liveRows` move; the outcome twin with its fixture; DB helpers.
   - §6 Go tests; the §9 Go guard fixes.
   - `TestSessionClose_*` as named above, all with a fake port, a fake clock and a temp DB plus a git repository fixture. The package's `TestMain` calls `gittest.DisableBackgroundGit()`.
3. **Desktop** (#2829): §5.3, with Swift Core tests: the outcome group fixture reader, `testResumeRefusesARowClosingFromThePhone`, `testCommitSkipsARowMarkedElsewhere`, `testHubReconnectRequeuesMarkedRows`, `testSessionClosedEventDropsTheRow`.
4. **Kit** (#2830): §7 Kit part, fixtures, §9 Kit guards.
5. **iPhone** (#2831): §2 UI and §7 phone part; wiring tests for the menu and the context menu (grant shown/hidden, live vs not-live copy), result routing (closed / kept / failed); demo seed and screenshots.
6. **Docs** (#2832):
   - `docs/features/mobile-companion.md`, `workbench.md`, and the feature README summary.
   - The guide page for the phone's session screen.
   - The inventory amendments for PROJ-17 and PROJ-18 once approved.

Dependencies: 2 and 4 depend on nothing (they share the fixture in `hub_contract_cases.json`; 4 takes 2's version at merge). 3 depends on 2 (the event name and the outcome fixture). 5 depends on 4. 6 depends on 2–5.
