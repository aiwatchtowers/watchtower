# Session Speed Metrics Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The hub's and the phone's latency samples show the real delay of session actions, and the phone shows its confirm and wake timings in Settings → Diagnostics.

**Architecture:** The hub's recorder gets one stamp, `Handled`, per kind and per record, written or not; an action may name the record it is measured against and ask for a written handling. The phone records `confirm_ms` at three more points with the existing table and shows two more cards built from the existing queries.

**Tech Stack:** Go (`internal/hub/measure`, `slices`, `actions`), Swift (`WatchtowerMobile`, `WatchtowerKit`).

**Spec:** `docs/superpowers/specs/2026-12-31-session-speed-metrics-design.md` (approved, ask #3529). Mockup: `docs/design/mockups/session-speed-metrics/README.md` (approved, ask #3514).

## Global Constraints

- No new table, column, migration, record kind or protocol field. The `latency_samples.step` enum stays as it is.
- `handlers.NudgeTable`, `hub_contract_cases.json` (`action_effect_kinds`) and the phone's `ActionEffectKinds.table` do not change. What is nudged and published does not change.
- `SaveWait` stays 60 s; `maxWaiting` and `maxBuffered` stay.
- No test waits on real time: Go tests use the recorder's and the publisher's injected clocks, Swift tests a test clock.
- Guard tests and `docs/inventory` entries are not weakened (FEED-05, FEED-06, PROJ-16, DIAG-01 are adjacent). A task that would need it stops and reports.
- The repository is public: no live-install numbers, ids, names or local paths in any file. Files are in English.
- Files owned by other packages are not edited before their merge into `feature/session-speed`:
  `internal/hub/slices/sources/session_chat.go` and `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` (package B, session #652, holds a claim);
  `StartSessionSheet.swift`, `SessionStarter.swift`, `SessionStartModels.swift` (package A, session #651).
- A task runs only its own packages' tests and `make lint-diff` (Go) or `make lint-swift` (Swift). A failed command is not re-run without a change.
- Phone tests run on an iOS 26.4 simulator: `make mobile-test MOBILE_FILTER=<Class> MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'` (use a simulator the local Xcode has with OS 26.4).
- Commit messages end with `(#4099)`.

## Review Focus

1. **An action whose params hold no session id.** Expected: no action-level sample, never a match against the whole `session_chat` kind. Its `read_applied` sample stays. Test in Task 2 (`TestAppliedWithEmptyItemKeepsNoWait`).
2. **`session_input` while only a subagent's chat (`<session>-<agent>`) is open.** Expected: the input matches the session's own record `<session>` only; the subagent record's write closes nothing. Test in Task 2 (`TestSessionInputItemIsTheSessionRecord`) and Task 1 (`TestRecorder_OtherRecordDoesNotClose` has a `7-a1` case).
3. **Two lines sent quickly, both found in one feed record.** Expected: two samples, each from its own send time. Test in Task 4.
4. **A retry of the same start (`actionID`) after a slow first try.** Expected: the sample runs from the first tap. Test in Task 5. (The code differs, see the note under Task 5: a start resent from Not delivered gives no sample. The spec is the authority.)
5. **Wake samples exist but no action has a sample.** Expected: the page stays in its empty state, as the mockup says; no lone wake card. Test in Task 6.

## File Structure

| File | Change |
|---|---|
| `internal/hub/measure/measure.go` | `Handled` replaces `Saved` and `NudgeCycleDone`; `waiting` holds `item`, `needsWrite`; `Applied` takes them |
| `internal/hub/slices/publisher.go`, `batch.go` | `SaveLatency` = one method; kind stamp in `settle`, record stamp beside `OnSaved`; `NoteRead` |
| `internal/hub/actions/dispatcher.go`, `processor.go`, `order.go` | `KindOptions.Measure`, `Latency.Applied` arguments |
| `internal/hub/actions/handlers/deps.go`, new `measure_rules.go` | the two session rules |
| `internal/hub/wiring.go` / `runtime.go` | `OnRead` → `NoteRead` |
| new `WatchtowerMobile/Sources/Features/Settings/ConfirmInterval.swift` | the pure interval helper |
| new `WatchtowerMobile/Sources/App/Hubs/HubSession+Confirm.swift` | one confirm writer for the session points |
| `LatencyDiagnosticsModel.swift`, `DiagnosticsView.swift` | two more sections |
| docs | Task 7 |

---

### Task 1: Recorder `Handled` and the publisher's two stamps

Weight: hard
Depends on: none
Promises: P1, P2, P3, P9

**Files:**
- Modify: `internal/hub/measure/measure.go`, `internal/hub/measure/measure_test.go`
- Modify: `internal/hub/slices/publisher.go` (`SaveLatency` ~185, stamps ~1656-1691, `OnSaved` call sites ~1439 and ~1554, deferred call ~1113), `internal/hub/slices/batch.go` (~295, ~395, ~405, ~467), `internal/hub/slices/latency_test.go`
- Modify: fakes of `SaveLatency` in `publish_now_test.go`, `batch_test.go`, `batch_pause_test.go`, `pause_midcycle_test.go`
- Modify: `internal/hub/actions/processor.go` (`Latency` ~80), `order.go:406`, the fake `Latency` in `processor_test.go`
- Modify: `internal/hub/latency_wiring_test.go`, `interop_measure_test.go`

**Interfaces:**
- Produces:

```go
// measure
func (r *Recorder) Applied(transport, action string, readAt, appliedAt time.Time, kinds []string, item string, needsWrite bool)
func (r *Recorder) Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool)

// slices
type SaveLatency interface {
	Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool)
}

// actions
type Latency interface {
	Applied(transport, action string, readAt, appliedAt time.Time, kinds []string, item string, needsWrite bool)
	EventRead(transport string, arrivedAt, readAt time.Time)
}
```

In this task `order.go` passes `reg.opts.Nudges, "", false`.

Match rule of `Handled` against a waiting apply `w` (spec §4.1):
`w.transport == transport`, `kind ∈ w.kinds`, `w.item == item`, `doneAt − w.appliedAt ≤ SaveWait`, and
`readAt.After(w.appliedAt)` — or, when `w.needsWrite`, `wrote && readAt.After(w.readAt)`.
On a match: `nudge_saved = doneAt − w.appliedAt`; when `wrote`, also `applied_saved = doneAt − w.appliedAt` and
`read_saved = doneAt − w.readAt`; the apply is removed. The sample's `kind` column stays the action kind.

Publisher: the kind stamp (item `""`) is taken in `settle` with `p.clock()` at that moment, `wrote` = `pr.wrote`, the flag today's `stampSaved` is gated on (a save or a delete of a record of the kind; the
spec's "wrote a record" means this flag, so what counts as a write does not change), transport = the kind's first-write transport, else the current one (what
`handledStamp` does today). The record stamp is taken where `OnSaved` is called: `wrote = !unchanged`, read time
= `pr.readAt` (Task 3 adds `Item.ReadAt`). `stampSaved`, `handledStamp`, `stampCycleDone`, `handledKind`, the
`handled` list and the deferred call go away.

- [ ] **Step 1: Rewrite `measure_test.go` to the new calls and add the tests** (fake clock, no sleeps):

| Test | Asserts |
|---|---|
| `TestRecorder_UnchangedHandlingClosesTheWait` | apply at t0; `Handled(wrote=false)` read at t0+1s, done t0+2s → exactly one sample `nudge_saved` 2000 ms; no `applied_saved`, no `read_saved` |
| `TestRecorder_WrittenHandlingGivesAllThree` | `wrote=true` → `nudge_saved`, `applied_saved` = done−applied, `read_saved` = done−readAt(apply) |
| `TestRecorder_LaterWriteClosesNothing` | after the unchanged close, `Handled(wrote=true)` 30 s later adds no sample |
| `TestRecorder_ExpiredApplyGivesNoSample` | first handling at applied+61 s → no sample, the wait is gone |
| `TestRecorder_NewRecorderHasNoWaits` | apply on recorder A; a new recorder B on the same store gets a matching `Handled` → no sample |
| `TestRecorder_OtherRecordDoesNotClose` | apply with item `"7"`; `Handled` for items `"8"`, `"7-a1"` and `""` (read after the apply, written) → no sample; item `"7"` → samples |
| `TestRecorder_KindApplyIgnoresRecordStamps` | apply with item `""`; a record stamp `"7"` → no sample; the kind stamp → sample |
| `TestRecorder_NeedsWriteIgnoresUnchanged` | `needsWrite` apply; unchanged handling → no sample and the wait stays; then written handling whose read began after `readAt(apply)` but before `appliedAt` → all three samples |
| `TestRecorder_StaleReadDoesNotClose` | `Handled` with `readAt` before the apply (and zero) → no sample |
| the existing transport-switch and `maxWaiting` cases | moved to `Handled`, same expectations |

- [ ] **Step 2: Run** `go test ./internal/hub/measure` — expected: does not compile (`Handled` undefined).
- [ ] **Step 3: Implement the recorder change.**
- [ ] **Step 4: Run** `go test ./internal/hub/measure` — expected: PASS.
- [ ] **Step 5: Update `latency_test.go` and the fakes; add:**

| Test | Asserts |
|---|---|
| `TestCycleStampsEachKindAtItsOwnEnd` | two kinds in one cycle, the clock advances between them → the fake gets two kind stamps with different `doneAt`, each equal to the clock when that kind settled |
| `TestCycleStampsEachRecord` | a cycle with one changed and one unchanged record → record stamps `(id, wrote=true)` and `(id, wrote=false)` |
| `TestCycleFailedKindStampsNothing` | a kind whose publish fails, is kept or deferred → no kind stamp and no record stamp for it |
| `TestBatchStampsKindAndRecords` (`batch_test.go`) | the batched publish path (`batch.go` `settle` and its save) gives the same stamps as the cycle path: one kind stamp per settled kind at its own end, one record stamp per saved and per unchanged record, none for a failed kind |
| `TestCycleDeleteCountsAsWrite` | a cycle that only deletes a record of the kind → the kind stamp has `wrote=true`, as `stampSaved` fires today |

- [ ] **Step 6: Run** `go test ./internal/hub/slices -run 'Latency|Cycle'` — expected: FAIL to compile, then implement the publisher change, then PASS on `go test ./internal/hub/slices`.
- [ ] **Step 7: Change `actions.Latency`, `order.go` and its fake;** run `go test ./internal/hub/actions/...` — PASS.
- [ ] **Step 8: Add `TestFreshSliceGivesNoSlowSample` to `latency_wiring_test.go`** (table: `board_target_status` on the board slices and `tune_feed_request` on `tune_feed`): the slice is already published and unchanged; the action applies; one cycle runs; the clock moves 30 s; an unrelated change of the same kind is published. Read `store.LatencyStats` (the query `hub diagnostics` prints): one `nudge_saved` sample equal to the first cycle's handling time, no `read_saved` and no `applied_saved` row for the action. Update the existing wiring and interop tests to the new calls.
- [ ] **Step 9: Run** `go test ./internal/hub ./internal/hub/measure ./internal/hub/slices ./internal/hub/actions/...` and `make lint-diff` — PASS.
- [ ] **Step 10: Commit** `feat(hub): latency closes at the first handling, per kind and per record (#4099)`.

### Task 2: The measure rule for the session actions

Weight: mechanical
Depends on: Task 1
Promises: P6

**Files:**
- Modify: `internal/hub/actions/dispatcher.go` (`KindOptions` ~116), `order.go:404-406`, `processor_test.go`
- Create: `internal/hub/actions/handlers/measure_rules.go`, `measure_rules_test.go`
- Modify: `internal/hub/actions/handlers/deps.go` (`reg` ~354)

**Interfaces:**
- Consumes: `Latency.Applied(…, kinds []string, item string, needsWrite bool)` (Task 1).
- Produces:

```go
// actions
type Measure struct {
	Kinds      []string
	Item       func(params json.RawMessage) string // the record id
	NeedsWrite bool
}
// KindOptions gets: Measure *Measure (nil: the wait matches Nudges, the whole kind)

// handlers
var measureRules = map[string]*actions.Measure{ /* session_input, session_chat_request */ }
```

`order.go`: with a nil `Measure` it calls `Applied(…, reg.opts.Nudges, "", false)`. With a rule it computes
`item := rule.Item(params)`; when `rule.Item != nil` and `item == ""` it calls `Applied(…, nil, "", false)`: the recorder writes
`read_applied` and keeps no wait (`measure.go`: an empty kinds list returns after that sample), which is spec
§4.4's "matches nothing"; else `Applied(…, rule.Kinds, item, rule.NeedsWrite)`. The nudge still
takes `Nudges`.

Rules: `session_input` → kinds `{"session_chat"}`, item = decimal `session_id` of its params, `NeedsWrite: true`.
`session_chat_request` → kinds `{"session_chat"}`, item = `"<session>"`, or `"<session>-<agent>"` when its params
name an agent (the same id `chatKey.id()` builds in `session_chat.go`), `NeedsWrite: false`. Read the two params
structs the handlers already decode (`session_input.go`, `chat_request.go`) and use their field names. `reg` in
`deps.go` sets `Measure: measureRules[kind]`.

- [ ] **Step 1: Write the tests:**

| Test | Asserts |
|---|---|
| `TestAppliedPassesMeasureRule` (`processor_test.go`) | a kind registered with a rule → the fake gets the rule's kinds, the item and `needsWrite`; the nudge got `Nudges` |
| `TestAppliedWithEmptyItemKeepsNoWait` | a rule whose `Item` returns `""` → `Applied` called with no kinds; with a real recorder: one `read_applied` sample, and a later kind-level and record-level `session_chat` handling adds nothing; the action still applies and nudges |
| `TestAppliedWithoutRuleUsesNudges` | no rule → `Nudges`, `""`, `false` |
| `TestSessionInputItemIsTheSessionRecord` (`measure_rules_test.go`) | params for session 7 → `"7"`, `NeedsWrite`; malformed JSON, id 0 → `""` |
| `TestChatRequestItem` | session 7 → `"7"`; session 7 with agent `a1` → `"7-a1"`; malformed → `""`; `NeedsWrite` false |
| `TestMeasureRulesLeaveNudgeTableAlone` | `NudgeTable["session_input"]` is still `{terminal_session, session_timeline}`; every key of `measureRules` is a `NudgeTable` key |

- [ ] **Step 2: Run** `go test ./internal/hub/actions/...` — expected: does not compile.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/hub/actions/...` (includes `nudge_fixture_test.go`) and `make lint-diff` — PASS.
- [ ] **Step 5: Commit** `feat(hub): session actions are measured against their own feed record (#4099)`.

### Task 3: Read time per record, `NoteRead`, wiring of the feed hooks

Weight: hard
Depends on: Task 1, Task 2; **external:** package B's commit that adds `slices.Item.ReadAt`, fills it in `SessionChatSource.Items` and adds `SessionChatOptions.OnRead func(id string, readAt time.Time, changed bool)` Session #652 sends the hash once that commit passed its review. Take it with `git cherry-pick <hash>` into this branch (the spec's "waits for package B's commit"); if it does not apply cleanly, wait for B's merge into `feature/session-speed` and merge the umbrella instead. Never write these hooks here.

Package B may change the hooks after the picked commit. So: (1) before Task 3's own commit and again before the final merge, `git fetch` and merge `origin/feature/session-speed` into this branch if B has merged; (2) a conflict in a file of package B (`session_chat.go`, its tests, the `Item` struct in `publisher.go`) is resolved by taking the umbrella's side whole (`git checkout --theirs <file>` for B's own files; for `publisher.go` keep B's `Item` and this branch's stamps); (3) after such a merge run Step 0 and Step 4 again — a changed hook signature shows as a compile error in the wiring, which is then fixed here.
Promises: P4, P5, P6

**Files:**
- Modify: `internal/hub/slices/publisher.go` (the record stamp), `latency_test.go`
- Modify: `internal/hub/runtime.go` or `wiring.go` (where `SessionChatSource` options are built, ~`runtime.go:449-463`), `latency_wiring_test.go`
- Do not edit `session_chat.go` or `session_chat_test.go`.
- Create (only if Step 0 finds a test missing): `internal/hub/slices/sources/session_chat_readat_test.go`

**Interfaces:**
- Consumes: `Item.ReadAt time.Time` (zero = read in this `Items` call), `OnRead` (B).
- Produces: `func (p *Publisher) NoteRead(kind Kind, id string, readAt time.Time)` — calls
  `Latency.Handled(currentTransport, string(kind), id, readAt, p.clock(), false)`; safe to call from the feed
  runner's goroutine (it touches only the transport read the publisher already guards and the recorder's mutex).

The record stamp's read time becomes `it.ReadAt` when set, else `pr.readAt`. The wiring sets
`OnRead = func(id, readAt, changed) { if !changed { pub.NoteRead(slices.KindSessionChat, id, readAt) } }`.

- [ ] **Step 0: Check package B's hook tests.** The spec assigns two source tests to the hooks. After taking B's commit, find in `internal/hub/slices/sources/*_test.go` a test for each of: (a) `Item.ReadAt` is the start of the read whose payload `Items` returned — not a read in flight, not a read stored after `Items` returned; (b) `OnRead` is not called when the feed read fails; (c) a change of `ReadAt` alone causes no second save. For each one that is missing, write it in the new file `session_chat_readat_test.go` (same package, B's test helpers) under the names `TestItemsReadAtBelongsToItsPayload`, `TestOnReadNotCalledOnFailedRead`, `TestReadAtAloneDoesNotResave`, and tell session #652.
- [ ] **Step 1: Write the tests:**

| Test | Asserts |
|---|---|
| `TestCycleStaleRecordDoesNotCloseApply` (`latency_test.go`, real recorder, fake clock) | item with `ReadAt` before the apply → no sample; `ReadAt` after → sample; `ReadAt` unset → the cycle's read time is used |
| `TestNoteReadClosesUnchangedReRead` | apply for item `"7"` (not `needsWrite`); `NoteRead(KindSessionChat, "7", t)` with `t` after the apply → one `nudge_saved`; a second `NoteRead` → nothing more |
| `TestChatRequestOnFreshFeedClosesAtOnce` (`latency_wiring_test.go`) | a watched, already published feed; `session_chat_request` applies; the source re-reads unchanged → `nudge_saved` only, no cycle needed |
| `TestSessionInputClosesOnFeedWrite` | `session_input` applies; an unchanged re-read → no sample; the feed changes and a cycle saves it → `nudge_saved`, `applied_saved`, `read_saved` |
| `TestTwoOpenChatsCloseOnlyTheirOwn` | chats of sessions 7 and 8 watched; `session_input` for 7; session 8's feed is written → no sample; session 7's → samples |
| `TestSessionInputUnwatchedFeedGivesNoSavedSample` | no chat watched → after 60 s on the fake clock the wait is gone; only `read_applied` exists |

- [ ] **Step 2: Run** `go test ./internal/hub/slices ./internal/hub -run 'Stale|NoteRead|ChatRequest|SessionInput|TwoOpen'` — expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/hub ./internal/hub/slices ./internal/hub/slices/sources` and `make lint-diff`; once at the end `go test -race ./internal/hub/slices -run 'NoteRead|Latency'` — PASS.
- [ ] **Step 5: Commit** `feat(hub): a fresh session feed closes its latency wait at the re-read (#4099)`.

### Task 4: Phone — confirm for `session_input` and `session_chat_request`

Weight: hard
Depends on: Task 6; **external:** package B merged into `feature/session-speed` and its claim on `SessionChatViewModel.swift` released (take the claim `file:WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` and message #652 before the first edit).
Promises: P7

**Files:**
- Create: `WatchtowerMobile/Sources/App/Hubs/HubSession+Confirm.swift`
- Modify: `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` (init, `appeared()`, `show()`, `noteOutgoing`, `dropShownSent`)
- Modify: the two places that build the model — `SessionChatView.swift:29` (its `init`) and `WorkchatView.swift:60` (`chatModel` and its `init`)
- Modify: the callers of those views, which pass `env.store` and `env.chatRequests` today — `WorkchatView.swift:142`, `WorkbenchListView.swift:163`, `NowStackRoute.swift:73` (`SessionChatView`), `Watchman/SessionScreen.swift:60` (`WorkchatView`), and every test or preview that builds either view (`grep -rn 'SessionChatView(\|WorkchatView(' WatchtowerMobile`)
- Modify: `WatchtowerMobile/Sources/App/AppEnvironment.swift` (one accessor beside `chatRequests`, ~447)
- Test: `WatchtowerMobile/Tests/SessionChatConfirmWiringTests.swift`
- Test: `WatchtowerMobile/Tests/SessionChatConfirmTests.swift`

**Interfaces:**
- Consumes: `ConfirmInterval.ms(from:to:)` (Task 6); `ReplicaStore.recordConfirm(kind:ms:transport:at:)`.
- Produces: `static func HubSession.confirmWriter(store: ReplicaStore, route: HubRoute?) -> (ActionKind, Int) -> Void` — the transport rule and the log line of `HubSession+Overlays.swift:17-22`, for one sample. `HubSession+Confirm.swift` also gives `extension HubSession { var recordConfirm: (ActionKind, Int) -> Void }` — computed, `Self.confirmWriter(store: store, route: route)` with the session's **own** `route` (the value `makeWriters` gets), so `HubSession.swift` is not edited. `AppEnvironment` gets `var recordConfirm: (ActionKind, Int) -> Void { activeSession.recordConfirm }`, as `store` and `chatRequests` are today.
- The route never travels through a view: `SessionChatViewModel`, `SessionChatView.init` and `WorkchatView.init` each get a parameter `recordConfirm: @escaping (ActionKind, Int) -> Void` with **no default**, and the callers pass `env.recordConfirm` beside `env.store`. A missed place does not compile; tests that do not look at it pass `{ _, _ in }`. No view or model builds a writer from a route of its own, so a relay hub's sample cannot be written as iCloud by a forgotten argument.

Points (spec §5.1), all on the model's injected `clock`:
- **Open:** from `open.start` (set once in `appeared()`) to the first run of `show()` that leaves `chat != nil` — the kept copy or the tower's record, whichever is first. One sample per screen (a flag beside `open`).
- **Input:** `noteOutgoing` keeps the send time with the `SentLine`; `dropShownSent` records one sample per line it finds shown (`SentLine.isShown(in:)`), from that line's own time. A line dropped by the 90 s limit records nothing.
- Both go through `ConfirmInterval.ms`; nil → no call.

- [ ] **Step 1: Write `SessionChatConfirmTests`** (test clock, a recording closure):

| Test | Asserts |
|---|---|
| `testOpenWithKeptCopyRecordsAtTheCopy` | `appeared()` at 0, kept copy shown at 0.2 s → `(sessionChatRequest, 200)`; the record at 3 s adds nothing |
| `testOpenWithoutCopyRecordsAtTheFirstRecord` | record at 1.5 s → `(sessionChatRequest, 1500)` |
| `testOpenClosedBeforeContentRecordsNothing` | disappears before any content → no call |
| `testReturnFromSubagentIsNotASecondOpen` | `appeared()` twice → one sample |
| `testSentLineRecordsWhenShown` | send at 10 s, feed record with the line at 12.4 s → `(sessionInput, 2400)` |
| `testTwoLinesInOneRecordGiveTwoSamples` | sends at 10 s and 11 s, one record at 13 s holds both → 3000 and 2000 |
| `testLinePastSentLimitRecordsNothing` | line found at 95 s after the send, after the limit dropped it → no call |
| `testNewModelRecordsNothingForAnOldLine` | a fresh model (app killed) gets a record with a line it never sent → no call |
| `testClockSteppedBackRecordsNothing` | shown time before send time → no call |
| `testScreenClosedBeforeLineShownRecordsNothing` | send at 10 s, the screen disappears at 11 s, the record with the line arrives at 12 s → no call |
| `testSenderWithoutChatModelRecordsNothing` | a line sent through `SessionInputSender` with no chat model alive → the closure is never called |

- [ ] **Step 1b: Write `SessionChatConfirmWiringTests`:** `testRelaySessionWritesRelayRows` — a `HubSession` built on a relay route (the helper the existing relay session tests use): `session.recordConfirm(.sessionChatRequest, 300)` → one row in `session.store.confirmSamples(since:)` with transport relay; `testCloudKitSessionWritesICloudRows` — the same with no route → iCloud; `testEnvironmentUsesTheActiveSession` — an environment with a relay hub active: `env.recordConfirm(.sessionInput, 200)` lands in that hub's replica with transport relay, and nothing lands in the other hub's replica; `testNegativeIntervalWritesNoRow`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='SessionChatConfirmTests|SessionChatConfirmWiringTests' MOBILE_DEST=…OS=26.4` — expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='SessionChatConfirmTests|SessionChatConfirmWiringTests|SessionChatTimingTests|SessionChatWiringTests' …` and `make lint-swift` — PASS; `grep -rn 'confirmWriter(' WatchtowerMobile/Sources` shows one caller, `HubSession.recordConfirm`. In `SessionChatTimingTests`, `SessionChatWiringTests` and any other existing test that builds the model or either view, only the constructor call changes (it gains `recordConfirm: { _, _ in }`); their assertions stay as they are and must pass. A compile error in a test is fixed at the call, never by giving the parameter a default value.
- [ ] **Step 5: Commit** `feat(mobile): confirm timings for a session line and a chat open (#4099)`; release the claim.

### Task 5: Phone — confirm for `session_start`

Weight: mechanical
Depends on: Task 6, Task 4 (`HubSession.confirmWriter`); **external:** package A merged into `feature/session-speed` (`StartAttempt.tappedAt: Date?`, the auto-open point `openStarted(_:)` in `StartSessionSheet.swift`; before the first edit take the claim `file:WatchtowerMobile/Sources/Features/Workbench/StartSessionSheet.swift` and message #651; ask it for the final names).
Promises: P7

Note: the code differs from this task, and the spec (§5.1) is the authority. The open point is `SessionStarter.openedEarly`, which writes through the writer the starter is built with (the sheet takes no `recordConfirm`); a start resent from Not delivered gives no sample; the tests are those in `SessionStartConfirmTests`.

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Workbench/StartSessionSheet.swift` (`openStarted(_:)`, an init parameter `recordConfirm: @escaping (ActionKind, Int) -> Void` with no default)
- Modify: the one place in `Sources` that builds the sheet, `WatchtowerMobile/Sources/App/TabSheetHost.swift` — it passes `env.recordConfirm` (Task 4)
- Modify: the tests that build the sheet — `Tests/ScreenshotTourTests.swift`, `Tests/WatchmanStartSheetTests.swift`, `Tests/WatchmanStartShots.swift` — each passes `{ _, _ in }`; check the list with `grep -rln 'StartSessionSheet(' WatchtowerMobile` after package A's merge
- Test: `WatchtowerMobile/Tests/SessionStartConfirmTests.swift`

**Interfaces:**
- Consumes: `ConfirmInterval.ms(from:to:)`, `AppEnvironment.recordConfirm` (Task 4), `StartAttempt.tappedAt`.
- Produces: a pure `static func startConfirmMs(tappedAt: Date?, openedAt: Date) -> Int?` next to `openStarted(_:)` (it calls `ConfirmInterval.ms`), and one call in `openStarted(_:)`: `if let ms = … { recordConfirm(.sessionStart, ms) }`.

- [ ] **Step 1: Write the tests:**

| Test | Asserts |
|---|---|
| `testStartRecordsFromTapToOpen` | tap at 0, `openStarted` at 4.2 s → `(sessionStart, 4200)`, once |
| `testRetryKeepsTheFirstTap` | the same `actionID` retried at 3 s, opened at 6 s → 6000 |
| `testFailedStartRecordsNothing` | the start fails → no call |
| `testSheetClosedBeforeOpenRecordsNothing` | the sheet is dismissed at 2 s, the applied echo and the session record arrive at 4 s → `openStarted` does not run and there is no call |
| `testStartWritesAConfirmRow` | the sheet built with a relay `HubSession`'s `recordConfirm` → one `session_start` row with transport relay in that session's `confirmSamples(since:)` |
| `testRestoredAttemptWithoutTapTimeRecordsNothing` | `tappedAt == nil` → no call |
| `testClockSteppedBackRecordsNothing` | `openedAt` before `tappedAt` → no call |

- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=SessionStartConfirmTests …` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='SessionStartConfirmTests|WatchmanStartSheetTests|ScreenshotTourTests' …` plus package A's start tests class, and `make lint-swift` — PASS (`WatchmanStartShots` only has to compile: it builds with the test bundle).
- [ ] **Step 5: Commit** `feat(mobile): confirm timing for a session start (#4099)`; release the claim.

### Task 6: Phone — Diagnostics shows confirm and wake

Weight: hard
Depends on: none
Promises: P8

The spec lists `ConfirmInterval` under its T4. It is built here instead, because this task waits for no other
package; Tasks 4 and 5 then only use it.

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Settings/ConfirmInterval.swift`, `WatchtowerMobile/Tests/ConfirmIntervalTests.swift`
- Modify: `WatchtowerMobile/Sources/Features/Settings/LatencyDiagnosticsModel.swift` (model, `LatencyHubSource`, `LatencyDiagnosticsReader`), `DiagnosticsView.swift`
- Modify: `WatchtowerMobile/Sources/App/AppEnvironment.swift` (`latencySources()` ~434: the two new closures; this function only)
- Modify: `WatchtowerMobile/Tests/LatencyDiagnosticsModelTests.swift`, `ScreenshotTourTests.swift` (`captureDiagnostics`, new frame S37c), `SettingsWiringTests.swift`

**Interfaces:**
- Produces:

```swift
enum ConfirmInterval {
    /// nil for a missing start or a negative interval; else whole milliseconds, rounded.
    static func ms(from: Date?, to: Date) -> Int?
    static func ms(from: TimeInterval?, to: TimeInterval) -> Int?
}

// LatencyDiagnosticsModel
struct ConfirmRow: Equatable { let title: String; let count: String; let lines: [String] }
struct WakeRow: Equatable { let title: String; let count: String; let line: String }
static func confirmRows(_ samples: [ConfirmSample]) -> [ConfirmRow]
static func wakeRows(_ samples: [WakeSample]) -> [WakeRow]
// State.rows carries the three lists: .rows([Row], confirm: [ConfirmRow], wake: [WakeRow])
enum FooterPlace: Equatable { case answers, confirm, wake }
static func footerPlace(confirm: [ConfirmRow], wake: [WakeRow]) -> FooterPlace  // the last card that has rows

// LatencyHubSource gets two more closures, filled in latencySources() from the hub's store:
let confirm: @Sendable (Date) throws -> [ConfirmSample]   // store.confirmSamples(since:)
let wake: @Sendable (Date) throws -> [WakeSample]         // store.wakeSamples(since:)
```

Copy and order, exactly as the mockup README:
- Card header `Tap → shown on this iPhone · 7 days`. Rows, in this order, each only with samples:
  `Start a session` (`session_start`), `Send to a session` (`session_input`), `Open a session chat`
  (`session_chat_request`), `Board change` (the five board kinds — the `boardKinds` the phone's `ActionKind`
  already groups — merged), `Answer an ask` (`ask_answer`), `Run an automation` (`automation_run`). Any other kind
  is not shown. Count: `12 actions` / `1 action`. One line per transport with samples, Relay first:
  `Relay: p50 1.4 s · p90 3.2 s`, `iCloud: p50 … · p90 …`.
- Card header `Return to the app → data read · 7 days`. One row per transport with samples, Relay first; title
  `Relay` / `iCloud`; count `96 returns` / `1 return`; line `p50 0.6 s · p90 1.8 s`.
- Numbers through the existing `seconds` and `percentile`.
- The footer `Measured on this iPhone only. Nothing is sent anywhere.` moves under the last timing card shown.
- The two cards exist only in `.rows`; a card with no row is not drawn. `loading`, `empty`, `needsMacUpdate`,
  `failed` are unchanged. A throw of `confirmSamples(since:)` or `wakeSamples(since:)` gives `.failed`.
- Several hubs: the reader concatenates every hub's confirm samples and every hub's wake samples before building
  the rows, exactly as it merges `samples` today; one hub's failure fails the whole read.
- A build with no relay samples shows only `iCloud:` lines and rows; the word "Relay" does not appear.

- [ ] **Step 1: Write `ConfirmIntervalTests`:** nil start → nil; `to` before `from` → nil; 1.2344 s → 1234; 1.2346 s → 1235; equal times → 0.
- [ ] **Step 2: Extend `LatencyDiagnosticsModelTests`:** row order with all six groups; the five board kinds merge into one row with a summed count; an unknown kind is hidden; `1 action` / `1 return` singular; Relay line before iCloud; iCloud-only samples give no "Relay" text; p50/p90 of a known list; confirm and wake samples with no answer samples → state `.empty`; the reader maps a throwing confirm or wake query to `.failed`; two sources' confirm and wake samples are merged into one set of rows; `footerPlace` is `.answers` with no new rows, `.confirm` with confirm rows only, `.wake` when wake rows exist. In `SettingsWiringTests`: `latencySources()` of an environment whose hub replica holds one confirm and one wake row returns them through the new closures.
- [ ] **Step 3: Run** `make mobile-test MOBILE_FILTER='ConfirmIntervalTests|LatencyDiagnosticsModelTests' …` — FAIL.
- [ ] **Step 4: Implement the helper, the model and the reader** (the reader reads the same seven days it reads today; `init(fixed:)` takes the two new lists for the screenshot tour).
- [ ] **Step 5: Draw the two cards in `DiagnosticsView`** with `SettingsCard` and the existing row style; the footer goes where `footerPlace` says.
- [ ] **Step 6: Add frame S37c to `captureDiagnostics`** with invented samples (all six rows, both transports) and compare it by eye with `docs/design/mockups/session-speed-metrics/screen.png`.
- [ ] **Step 7: Run** `make mobile-test MOBILE_FILTER='ConfirmIntervalTests|LatencyDiagnosticsModelTests|SettingsWiringTests|ScreenshotTourTests' …` and `make lint-swift` — PASS.
- [ ] **Step 8: Commit** `feat(mobile): Diagnostics shows confirm and wake timings (#4099)`.

### Task 7: Docs and the guide

Weight: mechanical
Depends on: Task 1, Task 2, Task 3, Task 4, Task 5, Task 6

**Files:**
- Modify: `docs/features/live-link.md` (R7: the steps' meaning, `Handled`, the measure rule, the limits of spec §4.2 and §4.4), `go-hub.md`, `mobile-companion.md` (the three confirm points, the Diagnostics cards), `relay-client.md` (~455), `session-chat-feed.md` (~210: `Item.ReadAt`, `OnRead`), `docs/features/README.md` (the summaries of those notes)
- Modify: `docs/guide/features/iphone.md` (what Diagnostics shows), `docs/guide/reference/cli.md` (~151: what the `hub diagnostics` steps mean now; rows written before the upgrade age out in 7 days), `docs/guide/concepts/privacy.md` only if its text about on-phone timings names the fields

- [ ] **Step 1: Edit the notes and the guide** per `docs/guide/WRITING.md`; state only what the code does after Tasks 1–6.
- [ ] **Step 2: Run** `go test ./docs/guide` — PASS (8 KB cap per page).
- [ ] **Step 3: Commit** `docs: session speed metrics (#4099)`.

---

## Order and lanes

- Lane Go: Task 1 → Task 2 → Task 3 (Task 3 waits for package B in the umbrella).
- Lane phone: Task 6 at once, in its own worktree; Task 4 after package B's merge; Task 5 after package A's merge.
- Task 7 last.
- Before the merge into `feature/session-speed`: one review of the whole branch (Claude reviewers and the `codex-review` agent on the same range), then every job of `.github/workflows/*.yml` run locally once.

## Finish (the controller, after Task 7)

- [ ] Whole-branch review: Claude reviewers and the `codex-review` agent on the same range; fix rounds until both converge.
- [ ] Read `.github/workflows/*.yml`; run every job's command locally once (`make test`, `make test-swift`, `make lint-all`, `make mobile-test` on OS 26.4, `scripts/leak-check.sh`, the rest by their own commands).
- [ ] `git merge` the branch into `feature/session-speed` locally and push the umbrella. No GitHub PR, nothing into main.
- [ ] `finish_session` report says, in these words' meaning: what was merged and the merge commit; **each CI job that was not run locally, by name**; **the "done" check on the owner's install (no fresh-slice row above 10 s among rows newer than the upgrade) is still ahead — it needs a release with this package, and rows written before the upgrade stay for up to 7 days**.

## Spec coverage

| Promise | Task | Tests |
|---|---|---|
| P1, P2, P3 | 1 | `measure_test.go`, `latency_test.go` lists above |
| P4, P5 | 3 | `TestCycleStaleRecordDoesNotCloseApply`, `TestNoteReadClosesUnchangedReRead`, `TestChatRequestOnFreshFeedClosesAtOnce` |
| P6 | 1, 2, 3 | `TestRecorder_OtherRecordDoesNotClose`, `TestRecorder_NeedsWriteIgnoresUnchanged`, Task 2's tests, `TestSessionInputClosesOnFeedWrite`, `TestTwoOpenChatsCloseOnlyTheirOwn` |
| P7 | 4, 5 | `SessionChatConfirmTests`, `SessionStartConfirmTests`, `ConfirmIntervalTests` |
| P8 | 6 | `LatencyDiagnosticsModelTests`, S37c |
| P9 | 1 | `TestFreshSliceGivesNoSlowSample` |
