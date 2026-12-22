# Stop and Clean Up Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Not fully cleaned session whose worktree is held by a live process gets a button that shows those processes, stops the confirmed ones and cleans up.

**Architecture:** `internal/sessioncleanup` lists the holders of a session's worktrees and decides which may be stopped; `Apply` signals the confirmed keys under its existing locks, then evaluates again and cleans as today. `watchtower workbench cleanup` exposes both. The Mac app runs the listing, shows a sheet and queues the usual background cleanup with the confirmed keys.

**Tech Stack:** Go 1.26 (`golang.org/x/sys/unix`), Cobra, SwiftUI (macOS 14), XCTest.

**Spec:** [docs/superpowers/specs/2026-12-22-stop-and-clean-up-design.md](../specs/2026-12-22-stop-and-clean-up-design.md) (approved in ask #2928). Mockup: [docs/design/mockups/stop-and-clean-up/](../../design/mockups/stop-and-clean-up/README.md).

## Global Constraints

- Signals: an executable named `sh`, `bash`, `zsh`, `fish`, `dash`, `ksh` or `tcsh` gets SIGTERM and SIGHUP at once; every other holder SIGTERM only. Nothing gets SIGKILL.
- One shared wait of 5 s for all signalled processes; the re-scan decides the outcome.
- Key: `process:<pid>:<start>` (today's `procKey`).
- Refusal codes: `session_unfinished`, `unknown_owner`, `other_workspace`, `other_user`, `unknown_folder`, `watchtower`, `worktree_kept`.
- Outcomes: `exited`, `survived`, `refused`, `failed`.
- Only the `--stop-process` flag sets `Request.StopProcesses`; `NoTerminate` wins over it. Automatic, sweep, phone, daemon and agent runs never stop a holder.
- Every failure is closed: a failed read ends the listing or the apply before any signal.
- No PROJ-18 guard test is weakened or renamed. Allowed edits to existing tests: the new parameter on `Terminate` fakes, and the comparisons of a mark whose type changed: `.notFullyCleaned(mark: "…")` becomes a check of the outcome's `text`, and `notFullyCleaned[id]` becomes `notFullyCleaned[id]?.text`. Every expected string stays, and no assertion is dropped. These pass unchanged: `TestProj18_LiveProcessKeepsTheWorktree`, `TestProj18_OnlyOrphansAreSignalled`, `TestProj18_AutoCleanupSignalsNoProcess`, `TestProj18_PlanWritesNothing`, `TestProj18_NoForceNoFetchAnywhere`, `TestProj18_CallerSession*`, the cleanup goldens, `reason_codes.json`, `outcome_groups.json`.
- Tests never wait on the wall clock and never reach the live session host or database. A test that starts a process kills its group and waits for it in `t.Cleanup`.
- Inner loop only: `go test ./internal/<pkg>`, `make lint-diff`, `make test-swift FILTER=…`, `make lint-swift`. The controller runs the full gate once at the end.
- Repository files are in English, with neutral samples (`acme`, session “T”). Self-review against `docs/review/review-rules.md` before hand-back.

**One change from the spec:** a nil `Deps.SessionOf` is an error in the listing and the stop, not "the real reads". The command passes the real ones. A test that forgets the field then fails instead of dialling the owner's session host.

## Review Focus

1. A holder that touches two worktrees of the plan (cwd in one, executable in the other), one of them kept by something refused: it must not be stopped, and must not appear twice. Task 1, `TestProj18_HolderOfTwoWorktrees`.
2. A parent-pid cycle, or a parent missing from the scan (it ended mid-scan): the walk ends and answers `unknown_owner`, never a hang and never "leftover". Task 1, `TestProj18_BrokenAncestryIsUnknown`.
3. Processes with odd names (spaces, non-ASCII, a login shell's `-zsh`): name and key survive the flag and JSON round trip, and the signal choice uses the executable. Tasks 2 and 3, `TestProj18_ShellGetsHangupOthersTerm`, `TestStopProcessKeyRoundTrip`.
4. A second press while the listing runs, or Cancel followed by a new press: one sheet, one listing, actions back on after Cancel. Task 5, `testSecondPressWhileListingDoesNothing`, `testCancelFreesTheRow`.
5. A refusal code or reason this app version does not know (a newer command): the sheet still opens, and the row reads "Will not stop: could not tell whose it is". Tasks 4 and 6, `testUnknownRefusalDecodes`, `testUnknownRefusalCopy`.

## Files

| File | Holds |
|---|---|
| `internal/sessionhost/runs.go` (new) | live runs of every host, all workspaces |
| `internal/sessioncleanup/procenv_darwin.go`, `procenv_other.go` (new) | the session variable of a process |
| `internal/sessioncleanup/holders.go` (new) | owners, refusals, rows |
| `internal/sessioncleanup/stop.go` (new) | the stop inside an apply |
| `cmd/workbench_cleanup_processes.go` (new) | listing output, flag checks |
| `WatchtowerDesktop/Sources/WatchtowerCore/Models/SessionHolders.swift` (new) | decoded listing |
| `WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionStopPresentation.swift` (new) | sheet and row copy |
| `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+StopAndCleanUp.swift` (new) | press, confirm, cancel |
| `WatchtowerDesktop/Sources/Views/Workbench/StopAndCleanUpSheet.swift` (new) | the sheet |

---

### Task 1: List the holders and whose they are

**Weight:** hard · **Depends on:** none

**Files:**
- Create: `internal/sessionhost/runs.go`, `internal/sessioncleanup/holders.go`, `internal/sessioncleanup/procenv_darwin.go`, `internal/sessioncleanup/procenv_other.go`
- Modify: `internal/sessioncleanup/deps.go` (`Deps`, `SessionActivity`), `internal/sessioncleanup/store.go` (`activityOf`), `internal/db/terminal_session_worktrees.go` (both activity reads)
- Test: `internal/sessionhost/runs_test.go`, `internal/sessioncleanup/holders_test.go`, `internal/sessioncleanup/procs_test.go`, `internal/db` test of the activity reads

**Interfaces:**
- Consumes: `OrphansIn`, `procKey`, `pathWithin`, `evaluationBuilders`, `builder.evaluate`, `worktreeCatch`.
- Produces:

```go
// internal/sessionhost
type HostRun struct { Pid int; Row int64; Scope string }
func LiveRuns(ctx context.Context, primary string) ([]HostRun, error)

// internal/sessioncleanup
type EnvSession struct {
	Hidden bool   // macOS returned no environment
	Value  string // WATCHTOWER_TERMINAL_SESSION_ID, "" = not set
}
type SessionReads struct {
	Scope string // this workspace
	Runs  func(ctx context.Context) ([]sessionhost.HostRun, error)
	Env   func(pid int) (EnvSession, error)
}
func ProcessEnvSession(pid int) (EnvSession, error)

type HolderProgram struct {
	Key  string `json:"key"`
	PID  int    `json:"pid"`
	Name string `json:"name"`
}
type Holder struct {
	Key           string          `json:"key"`
	PID           int             `json:"pid"`
	Name          string          `json:"name"`
	Worktree      string          `json:"worktree"`
	Folder        string          `json:"folder"`
	WorktreeStays string          `json:"worktree_stays"`
	SessionID     int64           `json:"session_id"`
	SessionTitle  string          `json:"session_title"`
	FinishedAt    string          `json:"finished_at"` // RFC 3339 UTC, "" = none
	Stoppable     bool            `json:"stoppable"`
	Leftover      bool            `json:"leftover"`
	Refusal       string          `json:"refusal"`
	KeptBy        string          `json:"kept_by,omitempty"`
	Programs      []HolderProgram `json:"programs"` // never null
}
type HolderList struct { Processes []Holder `json:"processes"` } // never null
func Holders(ctx context.Context, d Deps, r Request) (HolderList, error)

// for Task 2, same package
func holdersOf(ctx context.Context, d Deps, parts []*builder) (*holderSet, error)
// holderSet: list HolderList; stoppable map[string]Proc (rows and keyed programs);
// owner map[string]int64 (key -> session of this workspace, every scanned process)
```

  `Deps` gains `SessionOf *SessionReads`; `SessionActivity` and `db.TerminalSessionActivity` gain `FinishedAt`. A deleted session's row has `session_id` = its row and an empty `session_title`; "Not a Watchtower session" has `session_id` 0.

- [ ] **Step 1: Host runs.** Failing tests with fake hosts, as `legacy_test.go` has them: `TestLiveRunsListsEveryScope` (current and earlier host, two scopes, an exited run left out), `TestLiveRunsAbsentHostIsNoRuns`, `TestLiveRunsSilentHostFails`. Run `go test ./internal/sessionhost -run TestLiveRuns`: FAIL. Implement `LiveRuns` after `scopeLiveRows`, with `legacyList` for the earlier sockets. Run: PASS. Commit.
- [ ] **Step 2: Finish time.** Failing `internal/db` test: `ListTerminalSessionActivity` and `TerminalSessionActivityOf` return the stored `finished_at`, `""` when NULL. Add `COALESCE(finished_at, '')` to both reads and map it in `activityOf`. `go test ./internal/db -run Activity`: PASS. Commit.
- [ ] **Step 3: The variable of a process.** Failing tests in `procs_test.go`: a copy of the test binary started with the variable gives `Value` `"7"`; without it `""` and not hidden; a real `/bin/sleep` is `Hidden`; a pid that is gone is an error. The parser gets table cases for a truncated and an empty buffer (error). Implement with `unix.SysctlRaw("kern.procargs2", pid)`: argc, executable path, padding, argc arguments, then the environment; no environment = hidden. `procenv_other.go` returns an error. Run: PASS. Commit.
- [ ] **Step 4: Owner tests** in `holders_test.go`, with fake `Runs` and `Env`. `fixture.deps()` gets a `SessionOf` with no runs, every process readable and without the variable. Assert per test:
  - `TestProj18_HolderSessionFromHostRun`: a child of a host run gets that row, finished → stoppable with title and `finished_at`; run of this scope without a row → stoppable, id kept, no title.
  - `TestProj18_HolderSessionFromAncestors`: hidden zsh under a claude that has the variable → that session; under a readable parent without it, or under another user's `login` → `session_id` 0, stoppable.
  - `TestProj18_OtherWorkspacesSessionIsNotStoppable`: host run of another scope → `other_workspace`; environment only, row absent or of another workbench → `unknown_owner`.
  - `TestProj18_UnreadableHolderIsNotStoppable`: `Env` error, and a value that is not a number → `unknown_owner`.
  - `TestProj18_LeftoverIsOfferedAsUnknown`: hidden up to pid 1 → `stoppable`, `leftover`.
  - `TestProj18_BrokenAncestryIsUnknown`: parent missing from the scan; a pid cycle → `unknown_owner`.
  - `TestProj18_SilentSessionHostSignalsNothing`: `Runs` error, and nil `SessionOf` → `Holders` returns an error.
  - `TestHoldersWithoutASessionHost`: no runs, no error → the environment decides.
- [ ] **Step 5: Refusal tests.**
  - `TestProj18_HoldersThatAreNeverStopped` (table): unfinished session → `session_unfinished`; other uid → `other_user`; empty cwd → `unknown_folder`; executable in `Watchtower.app` and `Watchtower Beta.app`, a `watchtower` binary with no stoppable parent, an ancestor of the cleanup command → `watchtower`. A `watchtower` started by a stoppable claude is its program instead.
  - `TestProj18_NothingStoppableInAKeptWorktree`: beside a refused `claude` pid 5377 → `worktree_kept`, `kept_by` `claude (pid 5377)`; another worktree's holder stays stoppable; one unknown folder → nothing stoppable anywhere.
  - `TestProj18_SilentUnfinishedSessionStillGuardsItsWorktree` and `TestProj18_LeftoverBesideUnfinishedSessionIsNotStoppable`: an unfinished session with its agent folder in the worktree, last report 72 h ago → `worktree_kept`, `kept_by` `session “T”`; finished or delete-requested → stoppable.
  - `TestProj18_HolderOfTwoWorktrees`: one row; refused when either worktree is kept by something refused.
- [ ] **Step 6: Row tests.**
  - `TestHolderRowsGroupPrograms`: claude with node and watchtower in the worktree → one row, two keyed programs; a child outside → a program with key `""`; a child of another finished session → its own row; any descendant of an unfinished session → the row is `session_unfinished`. Rows are in pid order.
  - `TestHolderRowsNameTheNextCatch`: unpushed commits, a git operation, a nested repository and ignored files each give that reason code in `worktree_stays`; a clean one gives `""`; uncommitted changes (before W5) give no row at all.
- [ ] **Step 7:** Run `go test ./internal/sessioncleanup -run 'Holder|Proj18'`: the new tests FAIL.
- [ ] **Step 8: Implement `holders.go`.** `Holders` rejects a sweep, builds the parts with no observer, evaluates them, then calls `holdersOf`. Order inside `holdersOf`: collect blockers per worktree kept with `process_running` or `process_unknown`; resolve owners; own refusals; spread `worktree_kept` until nothing changes; group rows; run the catches after W5 except W6 for `worktree_stays`. An item kept with `check_failed` for a reason read from the scan, database or git makes it an error.
- [ ] **Step 9:** Run `go test ./internal/sessioncleanup ./internal/sessionhost ./internal/db` and `make lint-diff`: PASS, existing tests untouched. Commit `feat(cleanup): list the processes that hold a session's worktrees (#2999)`.

### Task 2: Stop the confirmed processes in an apply

**Weight:** hard · **Depends on:** Task 1

**Files:**
- Create: `internal/sessioncleanup/stop.go`, `internal/sessioncleanup/stop_test.go`
- Modify: `internal/sessioncleanup/deps.go` (`ProcessScanner`, `Deps`), `procs.go` (`Terminate`), `apply.go` (`Result`, `Apply`, `terminate`), `plan.go` (`Request`)
- Test: `stop_test.go`, `procs_test.go`; the `Terminate` fakes in `helpers_test.go`, `apply_test.go`, `unlock_test.go`, `cmd/workbench_cleanup_test.go`, `cmd/workbench_cleanup_golden_test.go`

**Interfaces:**
- Consumes: `holdersOf`, `holderSet`, `Deps.SessionOf` (Task 1).
- Produces:

```go
Terminate(p Proc, sigs ...syscall.Signal) error // ProcessScanner; orphans pass SIGTERM
// Request: StopProcesses []string
// Deps: sleep func(ctx context.Context, d time.Duration) error (tests; nil = a timer)
type StoppedProcess struct {
	Key     string `json:"key"`
	PID     int    `json:"pid"`
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Error   string `json:"error"`
}
// Result: Stopped []StoppedProcess `json:"stopped,omitempty"`
func stopConfirmed(ctx context.Context, d Deps, r Request) ([]StoppedProcess, Request, error)
```

  A key that is gone at the evaluation is reported `exited` with the pid from the key and an empty name.

- [ ] **Step 1: Signal tests.** `TestProj18_ShellGetsHangupOthersTerm`: every shell of the list by executable → SIGTERM, SIGHUP in that order; `node`, and a non-shell executable whose name is `-zsh` → SIGTERM only; a zsh whose name is `-zsh` → both. In `procs_test.go` against real processes: an interactive `/bin/zsh -i` on a pty and a `nohup` script both exit after `Terminate` with both signals. Orphan tests still see exactly one SIGTERM.
- [ ] **Step 2: Stop tests** in `stop_test.go`, on the fixture with a scripted scanner and a fake clock behind `Deps.Clock` and `sleep`:
  - `TestProj18_OnlyConfirmedHoldersAreSignalled`: two holders, one key → one signal; the other's worktree stays. `NoTerminate` with keys → no signal.
  - `TestProj18_ReusedPidIsNotSignalled`: same pid, new start → old key `exited`, no signal.
  - `TestProj18_GoneBeforeItsSignalIsExited`: `Terminate` errors, scan no longer has it → `exited`, empty error.
  - `TestProj18_FailedSignalDoesNotStopTheRest`: EPERM on the first → `failed` with the error text; the second → `exited` and its worktree is removed.
  - `TestProj18_ReopenedSessionsProcessIsRefused`: session unfinished at the apply → `refused`, no signal.
  - `TestProj18_HostGoneAfterListingRechecksOwner`: the run is no longer listed; the environment names the same finished session → stopped; hidden to pid 1 beside an unfinished session → `refused`.
  - `TestProj18_SurvivorKeepsOnlyItsWorktree`: three processes, one ignores its signal → `survived` after 5 s of fake time in total; its worktree stays with `process_running`, the others go.
  - `TestProj18_StopNeverRemovesUnsavedWork`: a file changed between the stop and the second evaluation → `uncommitted_changes`; unpushed commits → `unpushed_commits`; both worktrees stay.
  - `TestProj18_StoppedFinishedSessionIsNotLive`: the session is in `LiveSessions` and in `liveNow` → its worktree goes; with one of its processes still in the scan, or the session unfinished in the fresh read → it stays.
  - `TestProj18_FailedReadSignalsNothing` (table): scan, activity read, git, `Runs` → `Apply` errors, no signal, nothing removed.
  - `TestProj18_CancelledStopRemovesNothing`: context cancelled in the wait → error, worktrees and branches stay.
- [ ] **Step 3:** Run `go test ./internal/sessioncleanup -run Proj18`: the new tests FAIL.
- [ ] **Step 4: Implement `stopConfirmed`** and call it in `Apply` after `restoreScope`, before `evaluationBuilders`, when `StopProcesses` is not empty and `NoTerminate` is false. It evaluates on its own builders with no observer, so the event stream shows only the apply that follows. The wait polls every `orphanPollStep` up to `d.grace()`. It returns the request with the ended sessions removed from `LiveSessions` and from `liveNow` (wrapped when set); a failed second read of the hosts removes none. `Apply` puts the list in `Result.Stopped` on every return after the stop.
- [ ] **Step 5:** Run `go test ./internal/sessioncleanup`, `go test ./cmd -run Cleanup` and `make lint-diff`: PASS. The goldens are unchanged (`git diff --exit-code cmd/testdata internal/sessioncleanup/testdata`). Commit `feat(cleanup): stop the confirmed processes before the cleanup (#2999)`.

### Task 3: The command's flags

**Weight:** mechanical · **Depends on:** Task 2, Task 4 (the golden file)

**Files:**
- Create: `cmd/workbench_cleanup_processes.go`, `cmd/workbench_cleanup_processes_test.go`
- Modify: `cmd/workbench_cleanup.go` (`cleanupFlags`, `cleanupDeps`, help text, checks), `cmd/testmain_test.go` (stub)

**Interfaces:**
- Consumes: `sessioncleanup.Holders`, `HolderList`, `SessionReads`, `ProcessEnvSession`, `Request.StopProcesses`, `sessionhost.LiveRuns`, `sessionhost.Scope`.
- Produces: `--processes` (with `--json`), `--stop-process <key>` (repeatable, `StringArray`, so a key with a comma or a space stays whole); `var cleanupSessionReads = func() *sessioncleanup.SessionReads`, a seam next to `cleanupLegacyLive`.

- [ ] **Step 1: Failing tests.** First, `TestMain` replaces `cleanupSessionReads` beside its `cleanupLegacyLive` stub (no runs, every environment readable and without the variable), so no `cmd` test reaches a real host or reads a real process; tests that need an owner set their own and restore it.
  - `TestProj18_StopFlagsAreTheOwnersOnly` (table, exit 2 each): either flag with `WATCHTOWER_TERMINAL_SESSION_ID` set, the caller's own session included; with `--sweep`; with `--automatic`; `--stop-process` without `--apply`; with `--item`; `--processes` with `--apply`, with `--stream`, without `--json`, without `--session`; a key not of the form `process:<pid>:<start>`.
  - `TestProj18_ProcessListingSignalsNothing`: the listing runs with a holder and an orphan → no `Terminate` call, the read-only handle, no `cleanup_result`, the coach's scratch folders untouched.
  - `TestProj18_StoppedLegacyHostSessionIsNotLive`: `cleanupLegacyLive` returns the finished session, its process is confirmed and exits → its worktree is removed.
  - `TestSessionHoldersGolden`: a literal `HolderList` written with `writeJSON` equals `cmd/testdata/session_holders.golden.json` byte for byte.
  - `TestStopProcessKeyRoundTrip`: a key and a name with spaces and `é` go from the listing's JSON through the flag to `Request.StopProcesses` unchanged.
  - `TestCleanupResultHasNoStoppedWithoutTheFlag`: an apply without the flag prints no `stopped` key; with it, all five fields.
- [ ] **Step 2:** Run `go test ./cmd -run 'StopFlags|ProcessListing|StoppedLegacy|SessionHolders|StopProcessKey|NoStopped'`: FAIL.
- [ ] **Step 3: Implement.** `cleanupDeps` sets `SessionOf` from `cleanupSessionReads()`, whose real version has the scope of the configured database, `LiveRuns` on `DefaultSocket()` and `ProcessEnvSession`; a config error comes back from `Runs`. The listing calls `addLegacyLive` first, as an apply does. Both flags go into the command's `Long` text.
- [ ] **Step 4:** Run `go test ./cmd -run 'Cleanup|Proj18|Holders|StopProcess'` and `make lint-diff`: PASS, existing goldens unchanged. Commit `feat(cli): workbench cleanup lists and stops holding processes (#2999)`.

### Task 4: Swift reads the listing and the outcome

**Weight:** mechanical · **Depends on:** none

**Files:**
- Create: `cmd/testdata/session_holders.golden.json`, `WatchtowerDesktop/Sources/WatchtowerCore/Models/SessionHolders.swift`, `WatchtowerDesktop/Tests/Core/SessionHoldersDecodingTests.swift`
- Modify: `Sources/WatchtowerCore/Models/SessionCleanup.swift` (`SessionCleanupPlan`), `Sources/WatchtowerCore/Services/SessionAutoCleanupOutcome.swift`, and the users of the mark: `WorkbenchesViewModel.swift`, `+AutoCleanup.swift`, `+Report.swift`, `+Sessions.swift`, `WorkbenchSessionReportView.swift`, `WorkbenchSessionsPanel.swift`, `SessionsPanelFinishedGroup.swift`
- Test: `Tests/Core/SessionAutoCleanupOutcomeTests.swift`; compile fixes in `WorkbenchesViewModelAutoCleanupTests`, `WorkbenchSessionDeleteTests`, `DesignShotFixtures+AutoCleanup.swift`

**Interfaces:**
- Consumes: the JSON of the spec's "The command".
- Produces:

```swift
package struct SessionHolderList: Decodable, Equatable, Sendable { package let processes: [SessionHolder] }
package struct SessionHolder: Decodable, Equatable, Sendable, Identifiable {
    package struct Program: Decodable, Equatable, Sendable { package let key: String; package let pid: Int; package let name: String }
    package enum Refusal: Equatable, Sendable {
        case sessionUnfinished, unknownOwner, otherWorkspace, otherUser, unknownFolder, watchtower, worktreeKept
        case unknown(String)
    }
    // key, pid, name, worktree, folder: as in the JSON
    package let worktreeStays: SessionCleanupReason?
    package let sessionID: Int64; package let sessionTitle: String; package let finishedAt: Date?
    package let stoppable: Bool; package let leftover: Bool
    package let refusal: Refusal?; package let keptBy: String; package let programs: [Program]
    package var id: String { key }
    package var stopKeys: [String] // own key and keyed programs; empty when not stoppable
}
package struct StoppedProcess: Decodable, Equatable, Sendable { key, pid, name, outcome, error }
// SessionCleanupPlan: package var stopped: [StoppedProcess] = [] (absent = [])
package struct NotFullyCleanedMark: Equatable, Sendable { package let text: String; package let heldByProcess: Bool }
// SessionAutoCleanupOutcome: case notFullyCleaned(NotFullyCleanedMark)
package static func deleteFailedMark(_ error: String) -> NotFullyCleanedMark
package static let listingFailedMark: NotFullyCleanedMark
```

- [ ] **Step 1: The golden file**, in the indentation `writeJSON` uses (compare `cmd/testdata/worktree_cleanup.golden.json`), five rows: a finished `claude` with a keyed `node` and a program `make` with an empty key; a `zsh` leftover with `worktree_stays` `unpushed_commits`; a `claude` refused `session_unfinished`; a `node` refused `worktree_kept` with `kept_by` `claude (pid 5377)`; a process with session id 12 and an empty title. Paths under `/tmp/acme`.
- [ ] **Step 2: Failing tests.** `SessionHoldersDecodingTests`: every field of the golden rows; `stopKeys` is `[claude, node]` for the first and `[]` for a refused row; `testUnknownRefusalDecodes` → `.unknown("new_code")`; an empty list. `SessionAutoCleanupOutcomeTests` adds: `heldByProcess` true for `process_running` and `process_unknown`, false for `git_refused`, a run error and a failed delete; one `survived` → "Not fully cleaned: 1 worktree — zsh (pid 5410) did not stop."; three `survived` or `failed` → "Not fully cleaned: 1 worktree — zsh (pid 5410) and 2 more did not stop."; `refused` or `exited` only → today's text; `listingFailedMark` is "Not fully cleaned: could not list the processes", not held.
- [ ] **Step 3:** Run `make test-swift FILTER='SessionHoldersDecodingTests|SessionAutoCleanupOutcomeTests'`: FAIL.
- [ ] **Step 4: Implement.** The "did not stop" text applies only when a `couldNot` item is held by a process. Change the users of the mark to `.text`; no expected string in an existing test changes.
- [ ] **Step 5:** Run `make test-swift FILTER='SessionHolders|SessionAutoCleanup|WorkbenchesViewModelAutoCleanup|WorkbenchSessionDelete|SessionCleanupCenter'` and `make lint-swift`: PASS. Commit `feat(desktop): read the holding processes and the stop's outcome (#2999)`.

### Task 5: Press, confirm and queue

**Weight:** hard · **Depends on:** Task 4

**Files:**
- Create: `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+StopAndCleanUp.swift`, `WatchtowerDesktop/Tests/WorkbenchesViewModelStopAndCleanUpTests.swift`
- Modify: `WorkbenchesViewModel.swift`, `WorkbenchesViewModel+AutoCleanup.swift`, `Sources/Services/SessionCleanupCenter.swift`
- Test: also `Tests/SessionCleanupCenterBackgroundTests.swift`

**Interfaces:**
- Consumes: Task 4's types; `markedRowIsFree`, `enqueueAutoCleanup`, `cleanUpAgain`.
- Produces:

```swift
struct StopConfirmation: Identifiable, Equatable {
    let sessionID: Int64; let workbenchID: Int64; let title: String; let processes: [SessionHolder]
    var id: Int64 { sessionID }
    var stopKeys: [String] { processes.flatMap(\.stopKeys) }
}
// WorkbenchesViewModel
var stopConfirmation: StopConfirmation?
@ObservationIgnored var autoCleanupStopKeys: [Int64: [String]]
func stopAndCleanUp(_ id: Int64) async
func confirmStop(_ confirmation: StopConfirmation)
func cancelStop()
var cleaningAfterStop: Set<Int64> // rows whose running cleanup came from this button
// SessionCleanupCenter
func sessionHolders(sessionID: Int64, workbenchID: Int64) async throws -> SessionHolderList
func applyInBackground(sessionID: Int64, workbenchID: Int64, stopping keys: [String] = []) async -> BackgroundApply
var holdersTimeLimit: Duration // 60 s; waits through the existing backgroundSleep seam
```

- [ ] **Step 1: Failing center tests.** The listing runs through `streamCleanup`, not `runCleanupCommand`, so it can be stopped with a bound. `testListingTimeoutIsBounded`: at 60 s `stopWithin(backgroundStopGrace)` is called once (SIGTERM to the process group, SIGKILL 5 s later) and the listing throws at most grace + 1 s after that, even when the fake child never reports its exit. `testQuitStopsTheListingWithinTheGrace`: `stopBackgroundApplies()` does the same to a running listing and returns within grace + 1 s for a child that never exits; no listing starts after it, one still waiting for its environment included. The listing's arguments are `workbench cleanup --session=1 --processes --json` plus the live sessions without this one, and no terminal session variable in the environment. A non-zero exit throws with the command's message, and output that does not decode throws; `stopping: ["process:1:a b"]` adds `--stop-process=process:1:a b` and no `--item`; no keys → today's arguments exactly.
- [ ] **Step 2: Failing view model tests** in `WorkbenchesViewModelStopAndCleanUpTests`:
  - `testPressListsAndOpensTheSheet`: the row is in `autoCleanupBusy` during the listing and free with the sheet open; nothing queued.
  - `testEmptyListCleansUpAtOnce`: no sheet, queued without keys.
  - `testListingFailureMarksTheRow`: `listingFailedMark`, no sheet, nothing queued; same for a timeout.
  - `testSecondPressWhileListingDoesNothing`: one runner call. `testCancelFreesTheRow`: Cancel, then a new press opens a sheet again.
  - `testConfirmQueuesWithKeysOnce`: the apply gets the keys, `cleaningAgain` has the row; Clean Up Again afterwards runs without keys.
  - `testConfirmWithNothingToStopDoesNothing`: every row refused → nothing queued.
  - `testResumeWinsOverAnOpenSheet`, `testDeleteAnywayWinsOverAnOpenSheet`, `testHubDecisionWinsOverAnOpenSheet`: Confirm then does nothing, and the sheet closes when its row goes.
  - `testListingRefusesResumeCleanUpAgainAndDeleteAnyway`: while the listing runs the row is busy, so all three are refused, as PROJ-17 has it; the sheet then opens. `testHubDecisionDuringTheListingOpensNoSheet`: the row was closed or resumed elsewhere → no sheet, no mark, nothing queued.
  - `testTitleCountsSignalledProcesses`: `stopKeys.count` with a stoppable row of two keyed programs and one without a key, and a refused row → 3.
  - `testRunningCleanupKeepsTheStopButton`: after Confirm, and after an empty list, the row is in `cleaningAfterStop` until its cleanup ends or it leaves the queue; Clean Up Again never puts it there.
  - `testQuitDuringTheListingEndsIt`: the listing's command is stopped, no sheet and no mark, and a press after the quit began does nothing; `testQuitWithTheSheetOpenStopsNothing`; `testQuitDuringTheRunDropsTheKeys`; `testRelaunchQueuesWithoutKeys`: a new view model on the same database runs an ordinary cleanup.
  - `testCommandDyingAfterTheSignals`: the stream ends without `done` → the row reads the run's error, not held, and no key is left.
- [ ] **Step 3:** Run `make test-swift FILTER='StopAndCleanUp|SessionCleanupCenterBackground'`: FAIL.
- [ ] **Step 4: Implement.** `sessionHolders` joins the stream's lines and decodes them after exit 0. Its child is registered with no suspension after the spawn, in a dictionary of its own (so `isApplyingInBackground` stays about applies), and `stopBackgroundApplies()` stops both kinds. The bounded wait is the existing `awaitExitOnly`, with its timer on an injectable sleep for the tests. `autoCleanupStopKeys` is taken out when the row's apply starts and cleared wherever `autoCleanupTitles` is; `cleaningAfterStop` is cleared wherever `cleaningAgain` is. After the listing the view model checks again that the mark is still held before it opens the sheet or queues. Race guards stay as they are; the hub's decision wins.
- [ ] **Step 5:** Run `make test-swift FILTER='StopAndCleanUp|SessionCleanupCenter|WorkbenchesViewModelAutoCleanup|WorkbenchesViewModelShell|WorkbenchSessionDelete'` and `make lint-swift`: PASS, `testProj18_BackgroundApplyHasNoItemFilter` and `testProj18_FailedCleanupKeepsTheSessionRow` included. Commit `feat(desktop): stop the confirmed processes, then clean up (#2999)`.

### Task 6: The row's button and the sheet

**Weight:** mechanical · **Depends on:** Task 5

**Files:**
- Create: `Sources/WatchtowerCore/Services/SessionStopPresentation.swift`, `Sources/Views/Workbench/StopAndCleanUpSheet.swift`, `Tests/Core/SessionStopPresentationTests.swift` (under `WatchtowerDesktop/`)
- Modify: `Sources/Views/Workbench/SessionsPanelFinishedGroup.swift`, `SessionActionDialogs.swift` (presents the sheet from `vm.stopConfirmation`), `SessionAutoCleanupPresentation.swift`, `Tests/DesignShots/DesignShotFixtures+AutoCleanup.swift`

**Interfaces:**
- Consumes: `StopConfirmation`, `stopAndCleanUp`, `confirmStop`, `cancelStop`, `NotFullyCleanedMark.heldByProcess`.
- Produces: `package enum SessionStopPresentation` with `title(count: Int, session: String)`, `message(count: Int)`, `owner(_: SessionHolder, now: Date)`, `programs(_: SessionHolder) -> String?`, `stays(_: SessionHolder) -> String?`, `refusal(_: SessionHolder) -> String?`.

- [ ] **Step 1: Failing copy tests**, exact strings:
  - Title: "Stop 1 process and clean up “T”?", "Stop 6 processes and clean up “T”?", "Nothing to stop for “T”". Message: "It runs in its worktrees. Uncommitted and unpushed work stays.", "They run in its worktrees. Uncommitted and unpushed work stays.", "Its worktrees stay while these processes run."
  - Owner: "Session “T”, finished 8 days ago", "…, finished 1 day ago", "…, finished today", "Session “T”" (no finish time), "A deleted Watchtower session", "Not a Watchtower session", "Could not tell whose it is: it has no running parent".
  - Programs: "and 1 program it started: node", "and 2 programs it started: node, watchtower". Stays: "Its worktree will stay: unpushed commits" (`SessionCleanupPresentation.reasonText`).
  - Refusals: "Will not stop: session “T” is not finished", "… could not tell whose it is", "… it belongs to another Watchtower workspace", "… it runs as another user", "… could not see its folder", "… it is part of Watchtower", "… claude (pid 5377) keeps this worktree"; `testUnknownRefusalCopy` → "Will not stop: could not tell whose it is".
  - Button "Stop and Clean Up…" on the row, "Stop and Clean Up" in the sheet; the row's help "Show what runs in its worktrees, stop it, then clean up".
- [ ] **Step 2:** Run `make test-swift FILTER=SessionStopPresentationTests`: FAIL.
- [ ] **Step 3: Implement the copy, the row and the sheet.** `RowAction` gains `stopAndCleanUp`; inline, ⋯ and context menus show it instead of `cleanUpAgain` when the mark is held, or when the row is in `cleaningAfterStop` (the mark is cleared while the cleanup runs, and mockup state 4 shows the same button turned off). The sheet follows `SessionDeleteConfirmSheet` and the design kit: width 440, the leftover and stays lines in the warning colour, a folder relative to the workbench's worktrees ("unknown folder" when empty), scrolling past six rows, Escape cancels, the destructive button is off at zero keys and has no Return shortcut.
  State 4's shot is rendered from a row with no mark and `cleaningAfterStop` set.
- [ ] **Step 4: Design shots** `auto-cleanup-10` … `auto-cleanup-15` for the six mockup states, with the mockup's data. Run `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare each with `screen.png`, light and dark; the hand-back names every difference.
- [ ] **Step 5:** Run `make test-swift FILTER='SessionStopPresentation|SessionsPanelHeaderCopy|testAutoCleanupShotsRender|StopAndCleanUp'` and `make lint-swift`: PASS. Commit `feat(desktop): Stop and Clean Up button and sheet (#2999)`.

### Task 7: Contract, feature note and guide

**Weight:** mechanical · **Depends on:** Tasks 3 and 6

**Files:**
- Modify: `docs/inventory/workbench.md` (PROJ-18 and PROJ-17 entries, changelog), `docs/features/workbench.md`, `docs/features/README.md`, `docs/guide/features/workbench/worktrees-and-cleanup.md`

- [ ] **Step 1:** Amend PROJ-18 with the spec's "Contract and docs" wording and `ask #2922`, `ask #2928`, and list every new `TestProj18_*` name among its guards. Nothing else in the entry changes. In PROJ-17's list of actions that exclude each other on a Not fully cleaned row, add **Stop and Clean Up** (busy from the press to the end of the listing, free while the sheet is open, queued after Confirm) and its two guards from Task 5: `testListingRefusesResumeCleanUpAgainAndDeleteAnyway`, `testResumeWinsOverAnOpenSheet`.
- [ ] **Step 2:** The feature note gets the two flags, the owner table, the refusal codes, the live-session rule and the limits; its summary in `README.md` gets one sentence.
- [ ] **Step 3:** The guide tells the owner what the button does, what it never stops and what a leftover is, following `docs/guide/WRITING.md`. The page is at the 8192-byte limit: cut as much as you add, without dropping a fact.
- [ ] **Step 4:** Run `go test ./docs/guide` and `scripts/leak-check.sh origin/main..HEAD`: PASS. Commit `docs: Stop and Clean Up in the contract, note and guide (#2999)`.

---

## Lanes and the end

Lane A: 1 → 2 → 3. Lane B: 4 → 5 → 6, in its own worktree. Task 3 waits for the golden of Task 4, so lane B merges Task 4 first. Task 7 is last. Each task gets a Claude review and `codex-review` side by side.

At the end the controller runs the full gate once (`make test`, `make test-swift`, `make lint-all`, every other CI job), then opens one PR to `main`. If PR #1195 merged first, its changes to `deps.go`, the notes and the guide page are kept and the guide's size is checked again.
