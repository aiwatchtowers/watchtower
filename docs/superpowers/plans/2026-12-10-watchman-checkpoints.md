# Who approves the design, the spec and the plan: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Per project the owner chooses who approves designs, specs and plans (Me or Watchman); Watchman never answers a review the owner kept, and no new hand-over goes through before the owner chose.

**Architecture:** Three keys join #2730's key/value store `watchman_project_settings`. The hand-over checks and stores them in its own transaction (`internal/watchmangoal`), the twin reads them before any model call and again in the transaction that stores the answer (`internal/watchmanact`). The document order is a gate in `ask_owner` (`internal/tools`). The Mac reads them through the CLI, the phone through the hub's records.

**Tech Stack:** Go 1.26 (SQLCipher, cobra), SwiftUI macOS 14 (GRDB, DesignKit), WatchtowerKit + WatchtowerMobile (iOS 17).

**Spec:** `docs/superpowers/specs/2026-12-10-watchman-checkpoints-design.md` (approved, ask #2347). Mockups: `docs/design/mockups/watchman-checkpoints/` (approved, ask #2342), live https://claude.ai/artifact/VsbMttUMJBEXgZ12KzzTLe.

**Branches:** umbrella `feature/watchman-v2` (local). Each task has its own worktree and branch `wt/2732-t12a` … `wt/2732-t14` off the umbrella and is merged into it locally after its review and the local CI. "Task 3, 5, 7, 9, 10, 11" below are tasks of `docs/superpowers/plans/2026-12-09-watchman-mode.md`.

**Order:** 12a after Tasks 3, 5, 7, 9; 12b after 12a; 12c after Task 5 and independent of 12a and 12b (a parallel lane); 13 after 12a; 14 after 10, 12a and #2731's Project setup page with its record. Task 11 (docs) stays last; its text now names this feature's part of `docs/features/watchman.md`. The spec's "Task 12" is 12a + 12b + 12c.

## Global Constraints

- Keys `review_design`, `review_spec`, `review_plan`; values `me`, `watchman`, strictest first. A missing row reads `watchman`, an unlisted stored value `me`. No migration.
- `auto_merge` keeps every rule it has: its default, pre-fill, hint and merge of workbenches.
- Errors, word for word: `ErrReviewsUnset` "Choose who approves the design, the spec and the plan first"; `ErrReviewsChanged` "Who approves was set elsewhere. Check it, then hand over again". Phone codes `reviews_unset`, `reviews_changed` on `conflict`.
- Hints, word for word: "Now: Watchman approves all three, as before." / "Pre-filled from your last project." / "All three are yours until you change them."
- Other copy comes from §4 and §5 of the spec, word for word.
- A refused hand-over or save writes nothing. No model call, network or git inside a write transaction.
- No tool of a workbench session or a chat may write the keys; `TestMCP_NoWatchmanSettingsWrite` is made stricter, never weaker. #2731 adds its own tool behind its own approved change.
- Every new SQL over `terminal_sessions`, `targets` or `projects` filters rows that are being deleted: `NotDeletingSQL` in Go, `delete_requested_at IS NULL` written out in each Swift SQL literal (both have guards).
- Tests never wait on wall-clock. A test that proves a race drives it through a seam or a hook, not through timing.
- Task scope runs only the commands in the task. The full local CI runs once per task before its merge into the umbrella.
- Desktop screens from DesignKit only; Swift tasks run `make lint-swift` (`lint-diff` is Go-only).

## Review Focus

1. **Only some of the three are stored** (one was changed in Project setup, the others never): the sheet asks only for the missing rows, the hand-over stores only those and leaves the stored one. Tests: 12a `TestHandOver_StoresOnlyMissingReviews`, 13 `testReviewRowsOnlyUnset`.
2. **An old app or phone that knows nothing of `reviews`** hands over a project that has not chosen: a clear refusal and nothing written; on a project that has chosen it works as before. Test: 12a `TestHandOver_WithoutReviews` (both cases; also the orchestrator's origin).
3. **The setting goes back to default (`--inherit`) after the sheet was read and before the hand-over**: the key is missing again, so the hand-over needs it in the request. A sheet that showed the read-only line sends no `reviews`, gets `ErrReviewsUnset`, reads again and shows the rows with the typed goal kept. Tests: 12a `TestHandOver_WithoutReviews`, 13 `testReviewRowsUnsetMeanwhile`.
4. **A review filed before this change, with an empty `doc_type`**: its type comes from the path, for the twin and for the gate. Tests: 12b `TestReviewDoc_LegacyTypeFromPath`, 12c case "legacy row" of `TestAskOwner_DocAfterEarlier`.
5. **A revision of a document whose ask is still open** (`previous_ask_id`): the gate must not count the ask that this very filing supersedes. Test: 12c case "revision supersedes itself" of `TestAskOwner_EarlierDocBesideLater`.

---

### Task 12a: The settings, the save, the hand-over check, the phone's record

**Depends on:** Tasks 3, 5, 7, 9 in the umbrella.

**Files:**
- Modify: `internal/db/watchman_project_settings.go` (keys, default, pre-fill, `StoreWatchmanReviews`, `MissingWatchmanReviews`), `internal/watchmanact/settings_commands.go`, `internal/tower/api/watchman.go` (then `make gen-interface` and the goldens)
- Modify: `cmd/watchman_settings.go` (`--set`, `--if-unset` per key, `get --json`), `cmd/watchman_arming.go` (check beside `watchmanNeedGoals`), `cmd/watchman_goal.go` (hand-over file `reviews`)
- Modify: `internal/watchmangoal/handover.go`, `errors.go`; `internal/workbenchfolders/merge.go` (`stricterWatchmanSettings`)
- Modify: `internal/hub/slices/sources/watchman_session.go`, `internal/hub/actions/handlers/watchman.go`
- Modify: `cmd/mcp_test.go` (guard patterns), `docs/inventory/watchman.md` (WATCHMAN-09, its hand-over half), `docs/features/go-hub.md` (the record and the codes)
- Test: the `_test.go` beside each; fixtures of every test that arms something new store the three keys or send `reviews`

**Interfaces — Produces:**
```go
package db
// WatchmanReviewKeys maps the document type to its key: design, spec, plan.
var WatchmanReviewKeys = map[string]string{"design": "review_design", "spec": "review_spec", "plan": "review_plan"}
// WatchmanSettings gains:
//   ReviewPreFill     map[string]string // by key
//   ReviewPreFillHint string            // "" when all three are stored
//   ReviewLastSaved   map[string]string // by key; no entry = no project saved one
var ErrReviewsUnset, ErrReviewsChanged error // texts: Global Constraints; watchmangoal re-exports them
// given is by key. Stores what is missing and given; refuses as §2 of the spec says.
func StoreWatchmanReviews(tx *sql.Tx, workbenchID int64, given map[string]string, now time.Time) error
// The keys without a stored row, in the order design, spec, plan.
func MissingWatchmanReviews(q Querier, workbenchID int64) ([]string, error)

package watchmangoal
// HandOverRequest gains Reviews map[string]string, by document type: {"design": "me", …}.
// Validate refuses another type or value.

package watchmanact
func SaveProjectSetup(d *db.DB, workbenchID int64, settings map[string]string, goal *string, now time.Time) (prev map[string]string, err error)

package api
// WatchmanSettingsSetRequest gains Settings map[string]string `json:"settings,omitempty"`; "" for a key = back to the default, as Value.
```
JSON:
```
hand-over file, phone action   "reviews": {"design":"me","spec":"me","plan":"watchman"}        (optional, any subset)
settings get --json            "sources" + "last_saved": the three keys; "reviews": {design,spec,plan};
                               "review_pre_fill": {design,spec,plan,hint}
settings set --json            {"stored":["review_spec"], "kept":{"review_plan":"me"}}          (new flag; kept only with --if-unset)
watchman_session record        "reviews": {"design":{"value","source","pre_fill"},"spec":…,"plan":…}, "reviews_hint": "…"
arm --all-running              refuses with ErrReviewsUnset + "; sessions of projects without a choice: 12, 14", as it does for
                               sessions without a goal; the app leaves them out itself and passes the rest with --only (Task 7)
arm --check                    never refuses for a missing choice, as it does not for a missing goal: the sheet that asks opens after it
```

- [ ] **Step 1: Failing tests, store.** `TestWatchmanReviews_DefaultAndUnlisted`: no row → `{watchman, default}`; stored `sometimes` → `{me, project}`. `TestWatchmanReviews_PreFill`, one case per rule: own value wins over everything; armed and unset → `watchman` + hint 2 although another project saved `me`; another project's newest save per key (design from project B, plan from project C) + hint 3; nothing anywhere → `me` + hint 4; rule 3 for one key and rule 4 for another → hint 3; all stored → hint "". Run `go test ./internal/db -run WatchmanReviews`: FAIL.
- [ ] **Step 2: Implement the store.** `WatchmanEffectiveSettings` fills the new fields from one query over the three keys, ordered `updated_at DESC, rowid DESC` as for `auto_merge`. Rerun: PASS.
- [ ] **Step 3: Failing tests, save.** `TestSaveProjectSetup_SeveralKeysAtomic`: three keys + `auto_merge` + goal land together; with one unlisted value, and with a trigger that fails the goal's write, no row changes. `TestSettingsSet_RefusesKeyTwice`: `key` = `review_spec` and `settings["review_spec"]` → `unsupported`, nothing written; `key` = `auto_merge` beside `settings` with the three is fine. `TestWatchmanSettingsSet_IfUnsetPerKey`: `--set review_design=me --set review_spec=me --if-unset` with the spec already `watchman` stores only the design, prints both outcomes, and `--json` gives `stored` and `kept`; `--set` with a bad form (`review_spec`, `=me`, the same key twice) is refused before any write; `--if-unset` with `--goal` stays refused. Extend the pinned JSON of `cmd/watchman_settings_test.go` with the new keys, the old ones unchanged.
- [ ] **Step 4: Implement the save.** `key`/`value` is folded into the map at the entry of `settingsSet` and the CLI; below it only the map exists. `--if-unset` reads and writes all keys in one transaction. Run `make gen-interface`, then `go test ./internal/watchmanact -run 'Settings|ProjectSetup'`, `go test ./internal/tower/...`, `go test ./cmd -run 'WatchmanSettings'`: PASS.
- [ ] **Step 5: Failing tests, hand-over** (`internal/watchmangoal`).
  - `TestHandOver_StoresOnlyMissingReviews`: design stored `me`, request gives design `me`, spec `me`, plan `watchman` → two new rows, the design's `updated_at` unchanged.
  - `TestHandOver_WithoutReviews`: one key missing and no `Reviews` → `ErrReviewsUnset`, with `Origin` `owner_ui`, `owner_phone`, `cli` and `orchestrator`; no goal, criterion, instruction, `auto_merge`, target or arming row is written. All three stored and no `Reviews` → armed.
  - `TestHandOver_ReviewsChanged`: stored `me`, given `watchman` → `ErrReviewsChanged`, the same rows unwritten.
  - `TestHandOver_ReviewsAtomicOnFailure`: a trigger on `watchman_arming` fails the arming, which comes after the store (`Deps.InWrite` runs first in the transaction, so it cannot show this) → no review row stays.
  - `TestHandOver_RefusedReviewsLeaveWatchmanOff`: the first hand-over of a workbench where Watchman and its analytics are off, refused with each of the two errors → both stay off. The turn-on is already written in the hand-over's own transaction (`plan.WriteTx`); this pins that the refusal rolls it back.
  - `TestUndoTakeBack_WithoutReviews`; `TestHandOver_ArmedSessionWithoutReviews` (goal edit of an armed session, also with `only_armed`): both pass with no key stored, and store none.
- [ ] **Step 6: Implement the hand-over check.** In `HandOver`'s transaction, right before `db.ArmWatchmanSetTx`, only when the session was not armed. `handover.go` maps document types to keys through `db.WatchmanReviewKeys`.
- [ ] **Step 7: Failing test of every path**, `TestWATCHMAN09_NoHandOverBeforeTheOwnerChose` in `cmd`: `arm --session` with a file, `arm --target`, `arm --all-running` (refused with the sessions named and nothing armed; with `--only` naming just the sessions of projects that chose, those are armed). `arm --check` on a project without a choice succeeds for all three scopes and writes nothing: the Mac opens its sheet only after a successful check (`WatchmanCenter`, the call with `--check`). A missing goal is reported before a missing choice. A key removed between the check and the transaction (through the seam) still refuses. The phone's path is in Step 9.
- [ ] **Step 8: Implement** beside `watchmanNeedGoals`, where it runs today: before anything is written and again in the transaction that also turns Watchman on; not under `--check`.
- [ ] **Step 9: Failing tests, hub.** `TestHubWatchmanHandOver_Reviews`: sent and stored; missing → `conflict` + `reviews_unset`; different → `conflict` + `reviews_changed`; without the `permissions` grant → `not_permitted`; nothing written in the last three. `TestWatchmanAct_ReviewKeysNeedPermissions`: `watchman.settings_set` from a device without `permissions` is refused and writes nothing for each of the three keys, alone through `key`, alone and together through `settings`, with `me` and with `watchman`, also on a project with no rows; with the grant each is stored. The grant belongs to the command, not to a loosening, and stays so. `TestWatchmanSessionSlice_Reviews`: the shape above for an unset, a partly set and a set project; settings are still read once per workbench. Implement; update `go-hub.md`.
- [ ] **Step 10: Failing tests, merge of workbenches.** `TestMerge_StricterReviews`: `me` beats `watchman` from either side. `TestMerge_LoneWatchmanReviewIsDropped`: only the merged-in bench stores `watchman` → no row after the merge; only it stores `me` → the row moves; a lone `auto_merge` moves as today. Implement in `stricterWatchmanSettings`: delete the merged-in bench's lone `watchman` review rows before the dedupe, and correct its comment, which says a lone key is never looser.
- [ ] **Step 11: Guard and contract.** `TestMCP_NoWatchmanSettingsWrite`: `StoreWatchmanReviews` joins the writers' pattern, `review_(design|spec|plan)` the tools' pattern. WATCHMAN-09 goes into `docs/inventory/watchman.md` with the spec's text; its guards so far, all named in the entry: `TestWATCHMAN09_NoHandOverBeforeTheOwnerChose` (CLI and Mac), `TestHubWatchmanHandOver_Reviews` (phone), `TestHandOver_WithoutReviews` (every origin, the orchestrator's too). `TestWatchmanAct_ReviewKeysNeedPermissions` is named there as the guard of the phone's writes.
- [ ] **Step 12: Run** `go test ./internal/db -run 'Watchman|NotDeleting|LIVE01'`, `go test ./internal/watchmangoal ./internal/watchmanact ./internal/watchman ./internal/workbenchfolders ./internal/hub/... ./internal/tower/...`, `go test ./cmd -run 'Watchman|WATCHMAN|MCP'`, `make gen-interface-check`, `make lint-diff`: PASS. The Swift and Kit goldens that changed with `make gen-interface`: `make interface-test`.
- [ ] **Step 13: Commit.**

### Task 12b: Watchman leaves the owner's reviews alone

**Depends on:** Task 12a.

**Files:**
- Create: `internal/watchmanact/twin_review_owner.go`, `twin_review_owner_test.go`
- Modify: `internal/watchmanact/twin.go` (`RunOnce`'s `eligible`, `finishTx`/`answer`), `twin_review.go` (`decideReviewDoc`), `docs/inventory/watchman.md` (WATCHMAN-09's guards)

**Interfaces:**
- Consumes: `db.WatchmanReviewKeys`, `db.WatchmanEffectiveSettings(q, workbenchID)`.
- Produces:
```go
// reviewIsOwners: does the project leave this review to the owner? docType is the
// stored doc_type, or ClassifyDoc of the path when it is empty; `other` never is.
func reviewIsOwners(q db.Querier, workbenchID int64, docType, docPath string) (owners bool, kind specreview.DocType, err error)
var errReviewIsOwners error // from the answer's transaction: rolled back, then parked
```
Until Task 12c is merged `design` is a plain string here, not `specreview.Design`; whichever of the two lands second switches it to the constant.

- [ ] **Step 1: Failing tests.** Each counts the model's calls.
  - `TestWATCHMAN09_OwnersReviewIsParked` (design, spec, plan): parked with "the owner approves designs on this project" (specs, plans); 0 model calls; the ask is still open; the session got "Watchman: the review of ask #N waits for the owner (…)" once. A second round of the three with an instruction "approve specs, designs and plans yourself" and a learned rule that says the same gives the same result.
  - `TestReviewDoc_OtherAndUnsetAreWatchmans`: `other` on a project with three `me`, and a spec on a project with no rows → decided by the model.
  - `TestReviewDoc_LegacyTypeFromPath`: empty `doc_type`, path `docs/superpowers/specs/x-design.md`, `review_spec` = `me` → parked.
  - `TestReviewDoc_OwnersReviewWaitsForTheLoop`: a running reviewer or an open author loop → deferred, no park; after it ends → parked.
  - `TestReviewDoc_SettingsUnread`: a failing read → the item is retried; after the last attempt parked; 0 model calls.
  - `TestWATCHMAN09_SwitchDuringTheDecision`: the fake model stores `me` while it answers → no answer stored, the ask open, parked with the reason above, no line "answered" typed.
  - `TestReviewDoc_LeasedAgainReadsTheSetting`: the context ends during the model call, `me` is stored, the lease runs out on the test clock → parked, no second model call.
  - `TestReviewDoc_ParkedStaysTheOwners`: parked, then `watchman` is stored → the item stays parked; the next review is decided.
  - `TestReviewDoc_OwnersReviewWhileLearning`, four cases: `me` → leased, parked, session told; `watchman` → stays queued; unreadable ask or setting → stays queued, no attempt spent; `me` at the lease and `watchman` at the decision → back to the queue with its attempt returned, 0 model calls.
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run 'WATCHMAN09|ReviewDoc'`: FAIL.
- [ ] **Step 3: Implement the decision.** In `decideReviewDoc` after `reviewBusy` and before `reviewFindings`: owner's → `j.park`; not the owner's and the project still learning → `j.deferItem()`, unless the owner closed the ask himself (`ownerClosed`, as today); read error → `j.fail`. The cost and the decision of the model are kept in the journal as for any other park after a decision.
- [ ] **Step 4: Implement the re-read in the answer's transaction**, only for `review_doc`: `errReviewIsOwners` from `Also`, handled in `answer` beside `errKindChanged` with a park. An error of that re-read is a failed attempt (`j.fail`), never an answer.
- [ ] **Step 5: Implement the lease filter.** `eligible` gets one more way through while learning: a `review_doc` item whose review is the owner's. It is read only when the project is learning, so a pass on other projects costs nothing more.
- [ ] **Step 6: Run** `go test ./internal/watchmanact ./internal/daemon -run 'Twin|Review|WATCHMAN|Learning'`, then the whole `go test ./internal/watchmanact`, `make lint-diff`: PASS. Add the two guards to WATCHMAN-09.
- [ ] **Step 7: Commit.**

### Task 12c: `doc_type: design` and the order of documents

**Depends on:** Task 5. Independent of 12a and 12b.

**Files:**
- Create: `internal/db/owner_ask_docs.go`, `internal/tools/workbench_doc_order.go` with tests; `internal/devpack/testdata/watchtower-workbench-v26.md`, a copy of the core skill's present text (the flow skill keeps no such copies)
- Modify: `internal/asks/asks.go` (:129-137), `internal/specreview/result.go`, `internal/tools/workbench_asks.go` (schema text, the Scope call, the insert's transaction), `internal/tools/workbench_spec_review.go` (`planAfterSpec` goes), `internal/db/owner_asks.go` (`OpenSpecAskOfSession` goes; comment :42), `internal/db/schema.sql` (comment only; then the golden: `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema' -update`)
- Modify: both skills under `internal/devpack/workbenchskill/`, versions v27 and v16, and their tests; `docs/features/spec-review.md` (paragraph "Show Now and plan order")
- Test: `WatchtowerDesktop/Tests/…/SpecReviewViewTests` gets a `design` case; `OwnerAsk.swift:210` comment

**Interfaces — Produces:**
```go
package specreview
const Design DocType = "design" // never inferred from a path, never gets the independent reviewer

package db
type SessionDocAsk struct{ ID, PreviousAskID int64; DocType, DocPath, Status, Answer string }
// The session's review asks, oldest first; q is the db or the insert's tx.
func SessionDocAsks(q Querier, sessionID int64) ([]SessionDocAsk, error)

package tools
// docAfterEarlier refuses a document out of order (spec §4). superseding is the ask
// this filing replaces (previous_ask_id; 0 = none): it does not count as open.
func docAfterEarlier(q db.Querier, sessionID int64, docType specreview.DocType, superseding int64) error
```
The rule over `SessionDocAsks`: group the asks into documents (the same `doc_path`, or linked by `previous_ask_id`, transitively); drop the withdrawn ones; the newest one left decides. It holds when its status is `open`, or when its answer's verdict is `changes`. An approval and a dismissal (no verdict) do not hold. A row with an empty `doc_type` is typed by `ClassifyDoc`. An answer that cannot be decoded is an error, not a pass.

- [ ] **Step 1: Failing tests, type.** `TestAsk_DesignReview` (`internal/asks`): `design` is accepted for a review, the error for another value is "doc_type: must be design, spec, plan or other". `TestAskOwner_DesignHasNoReviewer`: no `spec_review` in the result, no review row, no loop; `review_replies` on it are refused as for `other`. A path `x-design.md` without a type stays a spec.
- [ ] **Step 2: Implement the type.**
- [ ] **Step 3: Failing tests, gate.** `TestAskOwner_DocAfterEarlier`, a table; each held case pins the whole message of §4:
  - spec after an open design, plan after an open design, plan after an open spec (today's text), each also after "changes";
  - passes: approved, approved with comments, dismissed, dismissed after a sent-back round, the earlier one withdrawn, another session's, filed as `other`, a caller without a session;
  - holds: a withdrawn round after a sent-back one; the same path filed again without `previous_ask_id` and sent back; an approved design file beside a second design file that is open; a session not handed to Watchman; a legacy row.
  - an answer by Watchman counts as the owner's (both verdicts).

  `TestAskOwner_EarlierDocBesideLater`: design beside an open spec, design beside an open plan, spec beside an open plan → refused with the text "… is still in review — withdraw it, file the design, and file the spec again after the design is approved"; passes once the later one is withdrawn or answered; "revision supersedes itself": the next round of an open spec with `previous_ask_id` passes. `TestAskOwner_PlanWaitsForTheSpec` stays unchanged and green.
- [ ] **Step 4: Implement the gate** at Scope, where `planAfterSpec` is called today.
- [ ] **Step 5: Failing test** `TestFileAsk_GateInTransaction`: with the Scope check passed, a design lands through a second handle before the spec's insert → the spec is refused with the same message, no ask row stays, and its `previous_ask_id` is still open (the supersede is rolled back).
- [ ] **Step 6: Implement the second check** in the transaction of `fileAsk`, before `InsertOwnerAsk`, with `superseding` = `previous_ask_id`. The refusal leaves the transaction as a `ValidationError`.
- [ ] **Step 7: Skills.** Both name `design` ("a mockup or a layout to approve before the spec: a Markdown file that links it") and the order: design, spec, plan; the next one only after an approval. New versions: core v27 with its line in the version comment and the v26 copy in both fixture lists of the tests, flow v16; the literal in `workbench_flow_skill_test.go:118` becomes `doc_type: design | spec | plan | other`. `spec-review.md` describes the gate in place of the plan order.
- [ ] **Step 8: Run** `go test ./internal/asks ./internal/specreview ./internal/tools ./internal/devpack`, `go test ./internal/db -run 'OwnerAsk|Schema|SessionDocAsks|DesktopTestSchema'`, `go test ./cmd -run 'MCP|SpecReview|Ask'`, `make test-swift FILTER='SpecReviewViewTests'`, `make lint-diff`, `make lint-swift`: PASS.
- [ ] **Step 9: Commit.**

### Task 13: Mac screens and the guide

**Depends on:** Tasks 7, 12a.

**Files:**
- Modify (WatchtowerCore): `Models/WatchmanProjectSettings.swift`, `Database/Queries/WatchmanProjectSettingsQueries.swift`, `Services/WatchmanArmSheetModel.swift`, `WatchmanArmingCopy.swift`, `WatchmanProjectSetupModel.swift`, `WatchmanSetupCopy.swift`
- Modify (app): `Services/WatchmanCenter.swift`, `Views/Workbench/WatchmanArmSheet.swift`, `Views/Workbench/WatchmanGoalFields.swift` (beside `WatchmanMergingRow`), `Views/Watchman/WatchmanProjectSetupCard.swift`, `WatchmanProjectSettingsSection.swift`
- Create: `WatchtowerDesktop/Sources/Views/Watchman/WatchmanReviewRows.swift` (the three rows, used by the sheet, the card and Project setup)
- Test: `WatchmanArmSheetTests`, `WatchmanProjectSetupModelTests`, `WatchmanProjectSetupCardTests`, `WatchmanSetupCopyTests`, `WatchmanArmingCopyTests`, shot fixtures
- Docs: `docs/guide/features/watchman.md` (8192 bytes at most)

**Interfaces:**
- Consumes: `settings get --json`, `settings set --set … --if-unset --json`, the hand-over file's `reviews`, `arm --all-running --only` (Task 12a).
- Produces:
```swift
package enum WatchmanReviewer: String, CaseIterable, Hashable, Sendable { case me, watchman }
package enum WatchmanReviewDoc: String, CaseIterable, Hashable, Sendable { case design, spec, plan } // key "review_" + rawValue
// WatchmanSetupCopy
package static func approvalsLine(_ choice: [WatchmanReviewDoc: WatchmanReviewer]) -> String
```
`approvalsLine`: all Me → "Approvals on this project: design, spec and plan are yours."; all Watchman → "Approvals on this project: Watchman approves designs, specs and plans."; otherwise "Approvals on this project: <yours> is/are yours; Watchman approves <the rest in the plural>.", e.g. "design and spec are yours; Watchman approves plans".

- [ ] **Step 1: Failing tests, copy and model.** `testApprovalsLine` with all eight sentences written out; the tray line for 1 and for 2 sessions (§5).
- [ ] **Step 2: Failing tests, sheet** (`WatchmanArmSheetTests`; the fake CLI implements `captureModel`):
  - `testReviewRowsFirstHandOver`: three rows with the pre-fill and the hint; Hand over sends all three in `reviews`.
  - `testReviewRowsOnlyUnset`: only the missing rows are shown and sent.
  - `testReviewRowsLaterShowOneLine`: the line and "Project settings ›", no `reviews` sent.
  - `testReviewRowsUnreadBlocksHandOver`: the error with Retry, Hand over disabled; Retry reads again and shows the rows.
  - `testReviewRowsSetElsewhere`: the CLI refuses with `ErrReviewsChanged` → the error line with Reload; Reload shows the new state and keeps the typed goal, criteria and instruction.
  - `testReviewRowsUnsetMeanwhile`: `ErrReviewsUnset` after the read-only line → Reload shows the rows, the typed text stays.
  - `testGoalEditOfArmedSessionAsksNoReviews`: "Goal and criteria…" of an armed session shows no rows and sends none.
  - `testTargetRetryAfterReviews`: `settings set` succeeded and `arm --target` failed → Retry runs only the arm; a `kept` value other than the pick stops before the arm with "Who approves was set elsewhere. Check it, then hand over again."
  - `testTrayLeavesOutUnchosenProjects`: the line, the count, one that lacks both counted as without a goal, nothing left → no Hand over button; a project that chose merging but not the approvals is left out too.
- [ ] **Step 3: Implement** the model, the center and the sheet. The target panel sends `auto_merge` and the missing reviews in one `settings set`.
- [ ] **Step 4: Failing tests, setup.** `testCardSavesReviews`: one `settings set` call with the three `--set`, the merge choice and the goal; a failed call keeps what was typed. `testCardFollowsTheMergeRule`: a project with a merge choice and no reviews shows no card. `testRowSavesOneKey`: a control in Project setup sends only its own key; a failed save puts the stored value back and shows the error. Implement.
- [ ] **Step 5: Guide.** `docs/guide/features/watchman.md`: what the choice does, where it is, that a change counts from the next review. `go test ./docs/guide`: PASS.
- [ ] **Step 6: Run** `make test-swift FILTER='WatchmanArmSheetTests|WatchmanArmingTests|WatchmanArmingCopyTests|WatchmanProjectSetup|WatchmanSetupCopyTests|DesignGalleryCatalogTests|SwiftDeletingRowsGuardTests|DesignShotsTests'`, `make lint-swift`; `make desktop-shots DESKTOP_SHOTS=<dir>` and compare each state with the mockup's sections.
- [ ] **Step 7: Commit.**

### Task 14: iPhone

**Depends on:** Tasks 10, 12a; the setup card and the rows also on #2731's Project setup page and its record `orchestrator_setup-<workbench id>`.

**Files:**
- Modify (Kit): `Models/WatchmanSetup.swift`, `Models/WatchmanSettingsModel.swift`, the `watchman_session` decoding and `WatchmanSessionViewModel` of Task 10
- Modify (phone): `Features/Workbench/WatchmanSettingsView.swift`, `WatchmanSetupCardView.swift`, the hand-over sheet of Task 10
- Create: `WatchtowerKit/Tests/WatchtowerKitTests/WatchmanSetupTests.swift`; `WatchtowerMobile/Sources/Features/Workbench/WatchmanReviewRows.swift` (`make mobile-gen`)
- Docs: the iPhone part of the guide page

**Interfaces:**
- Consumes: the records and codes of Task 12a; `watchman.settings_set` with `settings`.
- Produces: `WatchmanSetup.reviews: WatchmanReviews?` (nil = the Mac does not send them), each `{value, isProjectValue, preFill}`, and `hint`; the same type for the `watchman_session` record.

- [ ] **Step 1: Failing tests, decoding.** `WatchmanSetupTests.testDecodesReviews`, `testRecordWithoutReviews` (decodes, `reviews == nil`), `testUnknownValueReadsAsMe`.
- [ ] **Step 2: Failing tests, models.** `WatchmanSettingsModelTests`: the card saves the three, the merge choice and the goal in one action; a row saves its own key; without `reviews` in the record no rows and no keys in any write; a refused or unanswered save puts the stored value back. `WatchmanSessionViewModelTests`: rows on the first hand-over, only the unset ones, the one line later; `reviews_unset` and `reviews_changed` show their sentence, read the record again and keep the typed goal; without the `permissions` grant the refusal is shown; a hand-over that waits for the Mac keeps its choices. `testHandOverWithoutReviewsInTheRecord`: a Mac that sends no `reviews` in the session's record is an older one that does not ask for them, so the sheet shows neither rows nor the line, Hand over stays available and sends no `reviews`; if the Mac was updated meanwhile, it answers `reviews_unset`, and the sheet shows the sentence, keeps the typed text and shows the rows once the new record arrives (until then Hand over stays disabled).
- [ ] **Step 3: Implement** the Kit, then the views. The eight sentences of `approvalsLine` are the Mac's: `testApprovalsLine` in the Kit writes them out again.
- [ ] **Step 4: Run** `make kit-test FILTER='WatchmanSetupTests|WatchmanSettingsModelTests|WatchmanSessionViewModelTests'`, `make mobile-test MOBILE_FILTER='WatchmanSettingsCenterTests|WatchmanSheetTests'` on an iOS 26.4 simulator, `make lint-swift`; `make mobile-shots` against the mockup.
- [ ] **Step 5: Commit.**

---

## Gate

Before each task's merge into the umbrella: every job of `.github/workflows/*.yml` that runs locally, once; with phone changes also `make mobile-test`. Once 12a, 12b and 12c are in, session #2731 is told: its work that needs the keys starts then. The umbrella goes into main only with 12a–14, Task 7 and #2731's four parts (spec §5).
