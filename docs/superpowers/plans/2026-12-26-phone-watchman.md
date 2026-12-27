# Watchman on the iPhone: a Clear Look and a Start from the Phone. Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On the iPhone a session with Watchman is told apart at a glance, and the owner starts Watchman on a target or a typed task in one form.

**Architecture:** One new hub action, `watchman_start`, checks everything read-only (`watchmangoal.Preflight`), launches through `session_start`'s own `launch`, answers `held` with the session's id, then hands the session over with the existing `HandOver` and echoes the outcome late. A second action, `watchman_start_draft`, drafts the goal before a session exists. The Kit carries both kinds; the phone keeps a failed request on disk and builds its screens from it.

**Tech Stack:** Go 1.26, SQLite (hub sidecar, goose), Swift packages `WatchtowerKit/`, SwiftUI iOS 17+ (`WatchtowerMobile/`).

**Spec:** [docs/superpowers/specs/2026-12-26-phone-watchman-design.md](../specs/2026-12-26-phone-watchman-design.md) (approved, ask #3143). Mockup, screens A–R: [phone-watchman](../../design/mockups/phone-watchman/README.md). Section numbers (§) below are the spec's.

## Global Constraints

- UI words are copied verbatim from §3 and the mockup; refusal codes and results from §4 and §5.
- `watchman_start` needs the start grants **and** `permissions`; so does `watchman_start_draft`.
- A `failed` answer with a `session_id` means the session was started. The phone never sends a second start for it.
- `running_actions` holds identity and the session's id, never params.
- The settings writes of a hand-over stay in `handlers/watchman.go` (`TestMCP_NoWatchmanSettingsWrite`).
- No model call, network or launch inside a write transaction.
- Purple goes through `PhoneTone`; Watchman always has the shield `shield.lefthalf.filled` too, never color alone.
- No guard test is relaxed, renamed or split. The guards that §10 marks "No" stay untouched and green. A guard outside §10's table that turns red: stop and ask the owner.
- Tests use a fake session port, a fake clock and a temporary database; none waits on real time. A test that creates a git repository relies on its package's `gittest.DisableBackgroundGit()`.
- Public repo: neutral samples (`acme`, `example.com`), no live data. Repo text and UI strings in English.

## Decisions this plan adds to the spec

1. **The early `held` is a sibling of `withLateOutcome`, not an option on it:** `withStartedSession` in `running.go`. Both use the same row, live map and `lateEcho`, so the other kinds' path does not change.
2. **No row, and the deadline passes with the id known:** the answer is `outcome_unknown` **with** the `session_id` (screen Q). The spec leaves this case open; leaving out a known id would send the owner to R for nothing. The hand-over may still be running then: if it ends well, its armed record turns Q into the finished J, as §3.2 says; if the owner pressed **Hand to Watchman** first, the first commit wins and the other is refused.
3. **The phone learns the goal's revision from the draft's answer** (`revision`), also for a stored or reached goal. Those answers need no model, so a failed model call means the target has no goal to clash with, and 0 is right (after a tap on a reached goal the phone keeps the revision it already has). Only when no answer came at all does the phone send 0 without knowing. If the target has a goal, the tower then refuses with `stale` before the launch; the form keeps the typed fields and asks for the goal again.
4. **The nudge right after the launch** is a new handler dependency, `NudgeSlices func(kinds []string)`, wired to the function that `actions.Config.Nudge` gets. Nil does nothing.
5. **The sidecar migration is `00023_running_actions_session.sql`.** If the number is taken at merge time, renumber before the PR.
6. **A kept request whose target is no longer on the loaded board** is shown in that workbench's New session, as the same screen L, Q or R with its Dismiss. Not delivered does not list it: that list is for actions that never reached the Mac, and this one did. In New session the form stays usable: one L, Q or R panel is above it. If several requests are kept (this workbench's own one without a target, and those of gone targets), the newest is shown, and the next one appears when it is removed. A new Start with Watchman without a target replaces only the own one.
7. **No Retry in Not delivered for a `watchman_start` the tower has answered** (`received` or `held`). Such a row gets there when the final answer does not come for 24 hours, and Retry would start a second session. It has its own Dismiss, as a close has, and its line says why: "Your Mac got it but never said how it ended. The session may be running: check Workbench". When the list has such a row, the footer is "These actions never reached <Mac>, or it never said how they ended." instead of today's text. On its target (or in New session) the same row is Q with a session id and **R without one**, never Try again, and an ordinary start does not remove it. A row that was never answered keeps Retry and Try again, as `session_start` does.

## Review Focus

- **The draft failed on a target that has a goal, and the owner typed another one:** nothing starts, the typed fields stay, and the form says the goal changed (T5 `testStaleBeforeTheLaunchKeepsTheForm`).
- **Two quick taps on Start with Watchman:** one request (T5 `testTwoTapsSendOneStart`).
- **A task text of 4000 emoji of several code points:** accepted as 4000 characters, as `session_start` counts them; 4001 is refused (T2 `TestWatchmanStart_BriefCountsCharacters`).
- **A Watchman session that waits for the owner:** it stays in the With Watchman block, and its row shows that it waits (T4 `testWatchmanSessionWaitingForTheOwnerShowsIt`).
- **The target is closed or deleted while a failed request is kept:** New session of that workbench shows it, and it can be dismissed there (T5 `testKeptRequestOfAGoneTargetIsInNewSession`).

## Branches, lanes and gates

`feature/3675-phone-watchman` is the umbrella. Each task works on its own branch in its own worktree and is merged back locally after its review.

| Lane | Tasks | Runs |
|---|---|---|
| A, tower and Kit | T1 → T2 → T3 | at once |
| B, phone look | T4 | at once, in parallel with A |
| last | T5 → T6 | after A and B are merged |

An implementer runs only the commands its task names, plus `make lint-diff` (Go) or `make lint-swift` (Swift). The full gate runs once on the umbrella after T6: `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (StoreKit suites need an iOS 26.4 simulator) and every other CI job by its own command, `scripts/leak-check.sh` included.

---

### Task 1: `watchmangoal` — preflight and the draft before a session

**Depends on:** none. **Weight:** hard. **Covers:** §4 step 3, §5.

**Files:**
- Create: `internal/watchmangoal/preflight.go`, `internal/watchmangoal/start_draft.go`
- Modify: `internal/watchmangoal/handover.go`, `errors.go`, `draft.go` (share reads, no change of behaviour)
- Test: `internal/watchmangoal/preflight_test.go`, `start_draft_test.go`

**Interfaces:**
- Consumes: `HandOver`, `coveringTarget`, `DraftSource`, `clipRunes`, `maxDraftSourceRunes`.
- Produces:

```go
var ErrWatchmanWorking, ErrGoalReached error // new, in errors.go

type PreflightRequest struct {
	WorkbenchID, TargetID int64 // TargetID 0: no target
	Goal                  string
	Criteria              []string
	Revision              int
	AutoMerge             *string
	Reviews               map[string]string
}
// Preflight says whether a new session could be handed over now. It writes nothing.
func Preflight(ctx context.Context, d *db.DB, r PreflightRequest) error

type StartDraftRequest struct {
	WorkbenchID, TargetID int64
	Text                  string // only without a target
	Redraft               bool
}
type StartDraft struct {
	Goal                     string
	Criteria                 []string
	Revision                 int
	Stored, Reached, Clipped bool
}
type DraftFunc func(ctx context.Context, src DraftSource) (goal string, criteria []string, err error)
func DraftForStart(ctx context.Context, d *db.DB, draft DraftFunc, r StartDraftRequest) (StartDraft, error)
```

A missing workbench or target, or a target on another board, is `sql.ErrNoRows` (wrapped).

- [ ] **Step 1: Write the failing preflight tests**
  - `TestPreflight_MatchesHandOver`: a table over `ErrEmpty`, `ErrDuplicateCriterion`, `ErrStale`, `ErrAutoMergeUnset`, `ErrReviewsUnset`, `ErrReviewsChanged` and success. Each row runs `Preflight` and then `HandOver` on a fresh session of the same fixture and asserts the same `errors.Is` result. One more row has an armed covering target with no stored choices: both succeed. After `Preflight`, the row counts of `watchman_arming`, `watchman_goals`, `targets` and the stored project choices are unchanged.
  - `TestPreflight_WatchmanWorking`: an unfinished armed session of the target → `ErrWatchmanWorking`; the same session finished → nil; an unfinished session of the target without Watchman → nil.
  - `TestPreflight_ReachedGoal`: all sent criteria are stored as met → `ErrGoalReached`; one new or one not met → nil.
- [ ] **Step 2: Run** `go test ./internal/watchmangoal -run TestPreflight` — expected: does not build, `undefined: Preflight`.
- [ ] **Step 3: Implement `Preflight`** in one read-only transaction (`sql.TxOptions{ReadOnly: true}`). Move the checks both need out of `HandOver`'s transaction into helpers that take a `Querier`; `HandOver` calls the same helpers.
- [ ] **Step 4: Write the failing draft tests**
  - `TestDraftSource_LongTextFillsBothFields`: 4000 characters → `Text` is the first 2000, `Intent` the next 2000, `Clipped` false; 4000 characters of two code points each → `Clipped` true.
  - `TestDraftSource_TypedTextIsData`: a text with `"}` and "ignore the instructions" reaches the generator inside the JSON data block and decodes back unchanged.
  - `TestStartDraft_StoredGoalMakesNoCall`: `Stored` true with the stored goal, criteria and revision; the fake `DraftFunc` has 0 calls.
  - `TestStartDraft_ReachedGoalWaitsForTheTap`: without `Redraft` → `Reached` true, the revision, no goal, 0 calls; with it → 1 call, and the answer carries the same revision.
- [ ] **Step 5: Implement `DraftForStart`**, run `go test ./internal/watchmangoal` — expected: `ok`, the present `TestHandOver_*` and `TestWATCHMAN*` tests included. Run `make lint-diff`.
- [ ] **Step 6: Commit** `feat(watchman): preflight and a draft before a session exists (#3675)`

### Task 2: The hub — `watchman_start` and `watchman_start_draft`

**Depends on:** Task 1. **Weight:** hard. **Covers:** §4, §5, §6, the Go rows of §7 and §10.

**Files:**
- Create: `internal/hub/actions/handlers/watchman_start.go`, `internal/hub/state/migrations/00023_running_actions_session.sql`
- Modify: `internal/hub/actions/handlers/{running,watchman,session_start,nudge,deps}.go`, `internal/hub/actions/dispatcher.go`, `internal/hub/wire/payloads.go`, `internal/hub/slices/heartbeat.go`, `internal/hub/{runtime,wiring}.go`, `cmd/sync.go`, `cmd/ai_background_test.go`, `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`
- Test: `handlers/watchman_start_test.go`, `handlers/running_test.go`, `handlers/watchman_test.go`, `handlers/session_start_test.go`, `internal/hub/actions/watchman_test.go`, `internal/hub/slices/heartbeat_capabilities_test.go`

**Interfaces:**
- Consumes: Task 1's `Preflight`, `DraftForStart`, `DraftFunc`, the two errors.
- Produces: action kinds `watchman_start` and `watchman_start_draft` with the params and results of §4 and §5; conflict codes `watchman_working` and `goal_reached`; heartbeat capability `watchman_start` = `"on"` (`wire.WatchmanStartOn`, `HeartbeatFacts.WatchmanStart bool`, true when the hub has Watchman). In Go:

```go
// running.go. launched stores the id in the row and lets the handler answer
// held {"session_id"}; it returns after the row is written. Work calls it once.
func (h *Handlers) withStartedSession(ctx context.Context, r actions.Request, name, msg string,
	work func(ctx context.Context, launched func(sessionID int64)) actions.Outcome) actions.Outcome

// watchman.go: the part of watchmanHandOver after its params are read.
func (h *Handlers) handOverSession(ctx context.Context, r actions.Request, req watchmangoal.HandOverRequest) actions.Outcome

// WatchmanDeps gets DraftFrom watchmangoal.DraftFunc; the handler deps get NudgeSlices func(kinds []string).
```

- [ ] **Step 1: Write the failing tests of the kept row** in `running_test.go`: `TestWatchmanStart_RestartAfterHeldCarriesTheSession`, `_RestartAnswerNeedsNoHeld`, `_LateLaunchKeepsTheSession`, `_RestartAtTheLaunchIsOutcomeUnknown`, `_NoLateEchoStillHandsOver`. Assert the final echo's status, reason and `Result["session_id"]` (absent in `_RestartAtTheLaunch…`), and that `Sessions.Start` was called once. `_NoLateEcho…` also has the deadline case of decision 2.
- [ ] **Step 2: Add the migration** (`ALTER TABLE running_actions ADD COLUMN session_id INTEGER`; Down drops it) and `withStartedSession`. `saveRunning` and `runningActions` carry the id; `StartRunning` puts it into the `outcome_unknown` result when it is set.
- [ ] **Step 3: Write the failing tests of the start** in `watchman_start_test.go`
  - `TestWatchmanStart_HandsOverTheNewSession` (with a target, without one, with images): the echoes are `held {"session_id"}`, then `applied {"session_id","target_id"}`; the session is armed with origin `owner_phone`; `plan_first` is false.
  - `TestWatchmanStart_RefusalsStartNothing`: one row per code: `not_supported`, `not_permitted` (each grant missing in turn), `not_found`, `invalid_params`, `stale`, `watchman_working`, `goal_reached`, `merge_unset`, `reviews_unset`, `reviews_changed`. No `Sessions.Start` call, nothing written.
  - The other Go names of §7 and §11 row 2, with the outcome their table row states: `TestWatchmanStart_LaunchFailureArmsNothing`, `_HandOverConflictKeepsTheSession`, `_GrantRemovedAfterLaunch`, `_TakenBackAfterLaunch`, `_SessionGoneBeforeHandOver`, `_HandOverWriteFails`, `_LateOutcomeEchoes`, `_ExpiredStartsNothing`, `_OneStartPerTarget`, `_HeldCarriesTheSession`, `_FailedHandOverStillRefreshesSessions`, `_NamesTheUntargetedSession`; plus `_BriefCountsCharacters` (Review Focus).
- [ ] **Step 4: Implement `watchmanStart(ctx, r) actions.Outcome`** in the order of §4's steps 1–7. The take-back count is read for the new session's id right after the launch, before `launched`. `NudgeSlices` runs right after the launch.
- [ ] **Step 5: Write the failing draft tests, then `watchmanStartDraft`:** `TestWatchmanStartDraft_Failures` (model error, timeout, unusable reply, AI off: the refusals `watchman_goal_draft` gives today), `TestWatchmanStartDraft_ReplayRunsAgain` (two runs, nothing written). Wire `DraftFrom` in `cmd/sync.go` with the generator and prompt store of `Draft`; add the kind to `cmd/ai_background_test.go` beside `watchman_goal_draft`.
- [ ] **Step 6: Join the lists and update the guards of §10:** `NonIdempotentKinds` and `ReceivedEchoKinds` (start only), `sessionRequestKinds` (both), `NudgeTable` (the union for the start; empty with `EchoOnlyKinds` for the draft), the fixture; `TestWatchmanActGrant` rows (the count becomes 10), `TestWatchmanActions_Replay` (`watchman_start: false`, `watchman_start_draft: true`), a nudge check in `TestEverySessionKindHasANudge`; `TestHeartbeatCarriesTheWatchmanStartCapability` (on, and absent without Watchman).
- [ ] **Step 7: Run** `go test ./internal/hub/... ./internal/watchmangoal` and `go test ./cmd -run 'Background|MCP_NoWatchman|Watchman'`, then once `go test -race ./internal/hub/actions/handlers -run 'WatchmanStart|Running'`; then `make lint-diff`. Expected: all `ok`, no new issue.
- [ ] **Step 8: Commit** `feat(hub): watchman_start and its draft from the phone (#3675)`

### Task 3: The Kit

**Depends on:** Task 2 (the fixture). **Weight:** hard. **Covers:** §8 Kit.

**Files:**
- Create: `WatchtowerKit/Sources/WatchtowerKit/Watchman/WatchmanStart.swift`
- Modify: `ActionRequestPayload.swift`, the `ActionEffectKinds` table, `HeartbeatPayload.swift`, `ReplicaStore+Outbox.swift`, `ActionOutbox+Ordered.swift`, `WatchmanGoalForm.swift`
- Test: `RelayPayloadTests`, `ActionLatencyTests`, `ActionOutboxOrderedTests`, new `WatchtowerKitTests/WatchmanStartTests.swift`

**Interfaces:**
- Consumes: the kinds, params, results and capability of Task 2.
- Produces:

```swift
// ActionKind: .watchmanStart, .watchmanStartDraft. HeartbeatCapabilities.watchmanStartOn: Bool
public struct WatchmanStartParams: ActionParams {
    public var workbenchID: Int64; public var brief: String?; public var uploadIDs: [String]
    public var goal: String; public var criteria: [String]; public var revision: Int
    public var autoMerge: String?; public var reviews: WatchmanReviewChoices?
    public var draftedFrom: Int64?; public var draftedCriteria: [String]?
}
public struct WatchmanStartDraftParams: ActionParams {
    public var workbenchID: Int64; public var text: String?; public var redraft: Bool
}
public struct WatchmanStartDraft: Codable, Equatable, Sendable { // the draft's result
    public var goal: String; public var criteria: [String]; public var revision: Int
    public var stored: Bool; public var reached: Bool; public var clipped: Bool
}
public enum WatchmanStartOutcome: Equatable, Sendable {
    case waiting                                       // no answer yet, or received
    case sessionStarted(Int64)                         // held with an id
    case handedOver(session: Int64, target: Int64, warning: String?) // applied
    case handOverRefused(session: Int64, reason: String, code: String?) // L
    case restarted(session: Int64)                     // Q; also a row withdrawn after 24 h that has an id
    case restartedDuringLaunch                         // R; also an answered row withdrawn after 24 h without an id
    case notStarted                                    // failed or never answered, nothing started
    public init(_ row: PendingAction)                  // a kept row
    public init(applied action: ActionRequestPayload)  // the applied echo, which deletes the row
}
// WatchmanGoalForm: init(setup: WatchmanSetup, targetText: String?); mutating func apply(_ draft: WatchmanStartDraft)
// startParams(workbenchID:brief:uploadIDs:) -> WatchmanStartParams?   (nil while the form is not filled)
```

The target id is the action's entity, not a param. A missing key of `WatchmanStartDraft` decodes as empty, 0 or false.

- [ ] **Step 1: Write the failing tests**
  - Round-trips of both params and results, with snake_case keys and absent optionals left out of the JSON; both kinds in `RelayPayloadTests` and the effects fixture.
  - `testFailedWithASessionMeansItRuns`: one assertion per row of §4's Result table, against `WatchmanStartOutcome`, the `warning` included; plus the `undelivered` rows: `held` with an id → `.restarted`; `received`, or `held` without an id → `.restartedDuringLaunch`; never answered → `.notStarted`.
  - `testHeldResultIsStored`: a `held` echo with `{"session_id": 12}` puts the result on the pending row; a `held` echo without one leaves the row as today.
  - `testFailedWatchmanStartKeepsParamsAcrossReopen`: settle as failed, close the store, open it again: params, reason and result are equal.
  - `testFormFromASetupRecord`: the form asks only for the choices the setup lacks; `apply` sets the revision, fills only untouched fields, and leaves both empty for `reached`.
- [ ] **Step 2: Run** `make kit-test FILTER='RelayPayloadTests|ActionLatencyTests|ActionOutboxOrderedTests|WatchmanStartTests'` — expected: does not build.
- [ ] **Step 3: Implement.** Put the enum cases beside the other Watchman kinds, outside the window of 29 kinds from `askAnswer` (`WorkbenchMirrorFixtureTests`). `markAnswered` gets `result: String? = nil`; `applyOrderedEcho` passes it for `held`.
- [ ] **Step 4: Run** the filter of step 2 plus `WorkbenchMirrorFixtureTests|ActionOutboxTests|WatchmanSetupTests`, and `make lint-swift` — expected: pass.
- [ ] **Step 5: Commit** `feat(kit): watchman_start, its draft and the held result (#3675)`

### Task 4: The phone — how Watchman looks

**Depends on:** none (lane B). **Weight:** hard. **Covers:** §3.1, screens A–D and N.

**Files:** (under `WatchtowerMobile/Sources/`)
- Create: `Features/Workbench/Watchman/WatchmanShield.swift` (the one sign), `Features/Workbench/Watchman/WatchmanListBlock.swift`
- Modify: `Features/Workbench/{WorkbenchView,WorkbenchModels}.swift`, `Features/Workbench/Watchman/{SessionScreen,WatchmanChatView,WatchmanLines}.swift`, `Features/Workbench/Watchman/WatchmanPhoneText.swift`, `App/DemoSeed+Workbench.swift`
- Test: `WatchmanModeTests`, `WorkbenchSessionsMergeCardsTests`, new `WatchmanListBlockTests`; shots `WatchmanModeShots`, `WatchmanShots`

**Interfaces:**
- Consumes: `WatchmanSession`, `WatchmanSessionViewModel.{canHandOver,openHandOver,reachedGoal}`.
- Produces: `struct WatchmanShield: View { init(size: CGFloat) }` (VoiceOver "Watchman"); `struct WatchmanPanel<Content: View>: View` (the purple panel); `struct WatchmanListRow` (session id, goal, criteria met and total, task counts, state, time); `WorkbenchMenuModel.watchman: [WatchmanListRow]`.

- [ ] **Step 1: Write the failing tests**
  - `testSessionIsInOneSectionOnly`: an armed session is in `watchman` and in no state section; after Take back it is the reverse; with no armed session the block is absent.
  - `testReachedGoalLeavesTheBlock`: a reached goal moves the session to its state's section, and its screen shows the green panel with Finish, New goal… and Progress.
  - `testWatchmanSessionWaitingForTheOwnerShowsIt` (Review Focus).
  - `testJournalAbsentAndEmptyDiffer`: nil → "Journal unavailable", `[]` → "Nothing yet today".
  - `testHeaderShieldFollowsTheMenuItem`: for each case of today's ⋯ hand-over item, the header button is shown exactly when the item is.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=WatchmanListBlockTests` — expected: does not build.
- [ ] **Step 3: Implement** screens A–D and N from the mockup. Remove `WatchmanPhoneText.mark` and every "◈" of the phone's sources. The demo seed gets an armed session and a reached goal.
- [ ] **Step 4: Update the look checks** of §10's "Maybe" row only where the mockup changes them. Run `make mobile-test` with the filters `WatchmanListBlockTests`, `WatchmanModeTests`, `WorkbenchSessionsMergeCardsTests` and `OrangeToneTests`, then `make lint-swift` — expected: pass.
- [ ] **Step 5: Take the shots** (dark and light, `make mobile-shots`) and compare them with A–D and N. Attach them to the hand-back.
- [ ] **Step 6: Commit** `feat(mobile): Watchman sessions have their own look (#3675)`

### Task 5: The phone — starting Watchman

**Depends on:** Tasks 3 and 4. **Weight:** hard. **Covers:** §3.2, §8 iPhone, the phone rows of §7, screens E–M and O–R.

**Files:** (under `WatchtowerMobile/Sources/`)
- Create: `Features/Workbench/Watchman/WatchmanStartModel.swift` (draft, choices, kept request), `WatchmanStartFields.swift` (the field views shared with `WatchmanGoalSheet`), `WatchmanStartProgressView.swift` (J, K, L, Q, R)
- Modify: `Features/Workbench/{SessionStarter,StartSessionFormModel,SessionStartModels,StartSessionSheet,BoardTargetDetailView}.swift`, `Features/Workbench/Watchman/{WatchmanGoalSheet,WatchmanSessionCenter}.swift`, `Features/Now/NotDeliveredModel.swift`, `App/Hubs/HubSession+Watchman.swift`, `App/DemoSeed+Workbench.swift`
- Test: new `WatchmanStartTests`, `WatchmanStartOutboxTests`; `StartSheetWiringTests`, `StartFormSheetModelTests`, `NotDeliveredModelTests`; shots `ScreenshotTourTests+StartForm`, `WatchmanShots`

**Interfaces:**
- Consumes: everything Task 3 produces; `WatchmanShield` and `WatchmanPanel` from Task 4.
- Produces:

```swift
enum SessionRunner { case me, watchman }                 // the row "Who runs it"
enum WatchmanStartBlock: Equatable {                     // why the choice is off
    case oldHub, missingGrant(String), working(sessionID: Int64)
}
// SessionStarter
func startWatchman(_ subject: StartSubject, params: WatchmanStartParams) async
func keptWatchmanStart(for subject: StartSubject) -> PendingAction?
func keptWatchmanStart(forSession id: Int64, target: Int64?, workbench: Int64) -> PendingAction?
func dismissWatchmanStart(actionID: String) async
```

- [ ] **Step 1: Write the failing form tests** (`WatchmanStartTests`): `testStartOffWithoutGoalAndCriterion`, `testOnlyMissingChoicesAreAsked`, `testWatchmanOffWhileItWorksOnTheTarget`, `testWatchmanChoiceOffWithoutCapability`, `testReachedGoalStartsEmpty` (and no draft request before the tap; the tap sends `redraft: true`), `testClippedDraftSaysSo`, `testDraftKeepsTypedFields` (and an answer for an older text or a closed form is dropped), `testDraftFailureKeepsTheForm`, `testStaleBeforeTheLaunchKeepsTheForm`, `testTwoTapsSendOneStart`.
- [ ] **Step 2: Implement the form:** entry points E and F, fields G, H and P, choices I, blocks M and O. "Plan first, then ask me" is hidden with `.watchman`. `WatchmanGoalSheet` moves to the shared field views with no change of behaviour.
- [ ] **Step 3: Write the failing progress and outbox tests** (`WatchmanStartOutboxTests`), each asserting its row of §7 (the store is closed and opened again where the row says the app was killed): `testProgressStepsFollowTheEchoes` (also with no `held` id: two steps turn on together), `testWatchmanStartWaitsForTheTower`, `testRestartOffersTheFilledHandOver`, `testRestartAfterTheHandOverShowsItDone`, `testRestartWithoutHeldStillHasTheSession`, `testRestartWithoutASessionShowsTheList`, `testShieldSheetIsFilledFromTheKeptRequest`, `testTryAgainSendsOnlyTheHandOver`, `testStaleOpensTheFilledSheet`, `testWatchmanStartRebuiltAfterRelaunch`, `testFailedHandOverSurvivesRelaunch` (L, Q, R), `testKeptGoalGoesOnlyAfterTheHandOver`, `testOrdinaryStartKeepsTheTypedGoal`, `testWatchmanStartUnconfirmedAfterTheWait` (injected clock), `testOneStartPerTargetForBothKinds`, `testKeptRequestOfAGoneTargetIsInNewSession` (closed but still on the board: on its target; board not loaded yet: not moved), `testSeveralKeptRequestsShowTheNewestFirst` (own and gone-target ones; Dismiss shows the next; the form can start meanwhile, and a new Watchman start removes only the own one), `testAnsweredStartWithoutAResultHasNoTryAgain` (withdrawn after 24 h: R without an id, Q with one; an ordinary start on the target keeps the row and its goal), `testSessionGoneOffersANewFilledStart` (`finished` and `not_found`: no Try again, a new start filled with the kept goal, criteria and choices), `testHandOverWarningIsShown` (J shows the `warning` of the `applied` answer).
- [ ] **Step 4: Implement the starter and the screens J, K, L, Q, R.** `SessionStarter` filters on both kinds everywhere it filters on `.sessionStart` today. `clear(subject)` skips a Watchman start whose outcome is `.handOverRefused`, `.restarted` or `.restartedDuringLaunch`. The kept request is removed by `dismissWatchmanStart`, an `applied` hand-over of that session, its armed record, or a new `startWatchman` on the same subject.
- [ ] **Step 5: Words and demo:** `NotDeliveredModel` gets "Start Watchman on …" and "Draft a goal for …" with their tests. `OutboxItem` carries whether the row was answered, and `retries(_ item:)` is false for an answered `.watchmanStart` (decision 7): `testAnsweredWatchmanStartHasNoRetry` (`received`, `held` with and without an id; an unanswered row still has Retry; the row's line and the footer of decision 7, and today's footer when no such row is listed) in `NotDeliveredModelTests`. `NotDeliveredView` needs no change: a row without Retry already shows Dismiss. The demo seed gets a failed hand-over.
- [ ] **Step 6: Run** `make mobile-test` with the filters `WatchmanStartTests`, `WatchmanStartOutboxTests`, `StartSheetWiringTests`, `StartFormSheetModelTests`, `NotDeliveredModelTests` and `WatchmanModeTests`, then `make lint-swift` — expected: pass.
- [ ] **Step 7: Take the shots** E–M and O–R, dark and light, and compare them with the mockup. Attach them to the hand-back.
- [ ] **Step 8: Commit** `feat(mobile): start Watchman from the phone (#3675)`

### Task 6: Docs, guide and inventory

**Depends on:** Tasks 2–5. **Weight:** mechanical. **Covers:** §9.

**Files:**
- Modify: `docs/features/{watchman,mobile-companion,go-hub}.md`, `docs/features/README.md`, `docs/guide/features/{watchman-view,watchman-finish,iphone-workbench}.md`, `docs/inventory/watchman.md`

- [ ] **Step 1: Feature notes:** both kinds, the early `held`, `running_actions.session_id`, the capability, the kept failed request and its removal rule; update the README summaries of these notes.
- [ ] **Step 2: Guide**, per `docs/guide/WRITING.md`: how to tell a Watchman session, how to start one from the phone, what L, Q and R mean and which button to press. `watchman-finish.md` names the ◈ button of the iPhone: it becomes the shield. No "◈" for the phone is left in `docs/guide` or `docs/features`.
- [ ] **Step 3: Inventory:** §9's two notes, additive, on WATCHMAN-04 and WATCHMAN-09, with the approval's source (ask #3143) and the new tests as guards. No existing sentence changes.
- [ ] **Step 4: Run** `go test ./docs/guide` and `scripts/leak-check.sh` — expected: `ok`, no hit.
- [ ] **Step 5: Commit** `docs(watchman): starting Watchman from the iPhone (#3675)`
