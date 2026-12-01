# Watchman finishes the target — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A target handed to Watchman goes from armed to merged into main without the owner: Watchman merges after its own Approve and green CI, keeps the tasks current, starts the next session, and restarts a stalled agent once.

**Architecture:** Everything acts inside `internal/watchmanact` (WATCHMAN-06: `internal/watchman` stays non-acting), driven by the existing twin worker and daemon passes. New `watchman_items` kinds `merge`, `relevance`, `drive`; GitHub and git through the `TwinDeps.Run` seam only; one generic "start a session for a target" path with a daily cap, shared by the drive, fix requests and the stall restart. The agent's own `gh pr merge` keeps parking (WATCHMAN-01 table unchanged for the agent).

**Tech Stack:** Go 1.26, SQLite (goose), `gh`/`git` CLIs, SwiftUI (WatchtowerCore + Desktop journal).

**Spec:** `docs/superpowers/specs/2026-12-01-watchman-autofinish-design.md` (approved, ask #2002). Board: #2525.

## Global Constraints

- Acts only for an armed session or target (WATCHMAN-04); every new pass re-checks the arming in the same read that decides.
- `gh pr merge <n> --merge --match-head-commit <approved head>`; never `--admin`, never `--auto`.
- CI green = every check `COMPLETED` with conclusion `SUCCESS`/`SKIPPED`/`NEUTRAL` (a `StatusContext` with `state` `SUCCESS`); red = `FAILURE`/`CANCELLED`/`TIMED_OUT`/`ACTION_REQUIRED`/`ERROR`; anything else = pending. Never `gh pr checks --watch`.
- Timings: no-PR / not-in-umbrella defer 10 min × 3; draft defer 10 min; CI pending defer 5 min (no attempt spent); no checks at all → park after 30 min; fix wait 6 h; 3 fix requests per PR → park; 10 automatic starts per target per day (drive + fix + restart together); relevance ≤ 10 leaves per pass.
- Park copy (exact): `the PR was closed`, `CI never reported on the PR`, `the PR could not be opened`, `GitHub could not be reached`, `the owner changed the task after the review`, `the task looks obsolete: <reason>`, `the PR could not be fixed: <reason>`, `the target keeps restarting — last cause: <cause>`.
- Agent lines (exact): conflict `The PR conflicts with <base>. Merge <base> into the branch, resolve, push, finish the session; Watchman reviews and merges again.`; not in umbrella `The approved branch is not merged into <umbrella> yet. Run the gate, merge it into <umbrella> locally, push the umbrella, finish the session.`; fix brief suffix `Fix it on branch <branch>, push, then finish_session.`; relevance `Watchman: task #<id> is <done already|obsolete>: <reason> (<commits>). It is closed; take the next one.`; stall restart `The previous session stopped and did not continue after 3 pings; pick up from the branch's state.`
- Board writes by Watchman use `db.ActorSystem`; comments `Author: "agent"`, `AgentLabel: "Watchman"`.
- Tests never wait on wall-clock: the `TwinDeps.Clock` fake and a fake `Run`; subprocess-free.
- Workbench procedure for every task: own worktree, branch off `feature/watchman-autofinish`, local `git merge` into it after every `.github/workflows/*.yml` job passes locally (owner's target procedure). Inner loop per task: `go test ./internal/<pkg>`, `make lint-diff`, Swift `make test-swift FILTER=…` + `make lint-swift`.

## Review Focus

1. **Owner merges or closes the PR by hand while the merge item waits** — Watchman records `merged`/parks `the PR was closed`, never merges twice (Task 3: `TestMerge_OwnerMergedFirstIsMergedNoCall`).
2. **A required check that never starts** (a workflow skipped by path filters reports nothing) — treated as "no checks", parks after 30 min instead of looping forever (Task 2: `TestClassifyChecks_EmptyIsNone`, Task 3: `TestMerge_NoChecksParksAfter30m`).
3. **Daemon restarts between `gh pr merge` succeeding and the item finishing** — next lease reads `MERGED`, finishes `merged` (Task 3: `TestMerge_RestartAfterMergeFinishesMerged`).
4. **Owner disarms (Take back) mid-flow** — waiting_fix items, owed starts and relevance closes stop; nothing merges or starts (Task 4/5/7: `TestWATCHMAN04_NothingActsOnUnarmedSession` extended rows).
5. **A relevance verdict naming a commit hash not in the log** — treated `current`, the leaf stays open (Task 7: `TestRelevance_ClosesOnlyWithCommitEvidence`).

---

### Task 1: Migration 00214, schema mirrors, Go/Swift enums

**Depends on:** none.

**Files:**
- Create: `internal/db/migrations/00214_watchman_autofinish.sql` (copy `00212_watchman_stalls.sql`'s rebuild shape: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;`, one `StatementBegin` block `BEGIN IMMEDIATE; … COMMIT;`, sqlite_sequence carry, the 3 indexes; Down rebuilds with the old CHECKs after deleting rows of the new kinds/states/outcomes and dropping the new tables)
- Modify: `internal/db/schema.sql:4096-4149`, `internal/db/watchman_items.go` (`WatchmanItem`, `watchmanItemCols`, `scanWatchmanItem`), `internal/db/watchman_stalls.go` (`WatchmanStallRow.RestartedFrom int64`), `internal/db/db_test.go:165` (`TestAllTablesExist`), goldens via `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanItem.swift` (new fields decoded, doc comments list the new kinds/outcomes)
- Create: `internal/db/watchman_autofinish.go`, test `internal/db/watchman_autofinish_test.go`

**Schema (exact):**
- `watchman_items`: `kind` CHECK adds `'merge','relevance','drive'`; `ref_kind` adds `'target','start'`; `state` adds `'waiting_fix'`; `outcome` adds `'merged','deferred_to_end','overridden'`; new columns `approved_head TEXT NOT NULL DEFAULT ''`, `fix_reason TEXT NOT NULL DEFAULT ''`, `fix_head TEXT NOT NULL DEFAULT ''`, `fix_requests INTEGER NOT NULL DEFAULT 0`.
- `watchman_relevance(target_id INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE, main_head TEXT NOT NULL, verdict TEXT NOT NULL CHECK (verdict IN ('current','done_already','obsolete')), reason TEXT NOT NULL DEFAULT '', commits TEXT NOT NULL DEFAULT '', closed_status TEXT NOT NULL DEFAULT '', owner_kept INTEGER NOT NULL DEFAULT 0, checked_at TEXT NOT NULL)` — `owner_kept = 1` (set by the Desktop **Undo** and by override detection) means Watchman never closes that leaf again, whatever main does.
- The leaf-start cursor is a `watchman_cursors` row per workbench with `source = 'leaf_starts'` (the learning sources read only their own source names; assert it in `TestWATCHMAN03_SourcesAreOwnerOnly`'s fixture by adding such a row).
- `watchman_starts(id INTEGER PRIMARY KEY AUTOINCREMENT, target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE, cause TEXT NOT NULL CHECK (cause IN ('drive','fix','restart')), item_id INTEGER NOT NULL DEFAULT 0, session_id INTEGER NOT NULL DEFAULT 0, started_at TEXT NOT NULL, ok INTEGER NOT NULL DEFAULT 0)`, index on `(target_id, started_at)`.
- `watchman_stalls`: `restarted_from INTEGER NOT NULL DEFAULT 0` (ALTER ADD COLUMN inside the same block).

**Interfaces — Produces** (`internal/db/watchman_autofinish.go`):
- `QueueWatchmanMergeTx(tx *sql.Tx, it WatchmanItem) (id int64, inserted bool, err error)` — plain `INSERT … ON CONFLICT(ref_kind,ref_id,kind) DO NOTHING` (not `queueWatchmanItemOnce`: a `review_code` row on the same ref must not block it).
- `WaitFixWatchmanItem(id int64, lease time.Time, notBefore time.Time, reason, head string) (bool, error)` — `state='waiting_fix'`, `fix_reason`, `fix_head`, `fix_requests = fix_requests+1`, `attempts-1`; guarded like `DeferWatchmanItem`.
- `PutWatchmanRelevance(r WatchmanRelevance) error`, `WatchmanRelevanceFor(targetID int64) (*WatchmanRelevance, error)`; `type WatchmanRelevance struct{TargetID int64; MainHead, Verdict, Reason, Commits, ClosedStatus string; CheckedAt time.Time}`.
- `ClaimWatchmanStart(s WatchmanStart) (id int64, err error)`, `MarkWatchmanStartOK(id, sessionID int64) error`, `CountWatchmanStarts(targetID int64, since time.Time) (int, error)`; `type WatchmanStart struct{TargetID int64; Cause string; ItemID int64; StartedAt time.Time}`.
- `CloseTargetIfTx(tx *sql.Tx, id int64, wantStatus string, wantHistoryID int64, newStatus, column string) (bool, error)` — compare-and-set: re-reads `status` and the max `target_status_history.id`; `wantHistoryID == 0` skips the history check; writes through `setTargetColumnTx` when `column != ""` (board column title, e.g. `Complete`/`Done`), else `UpdateTargetStatusAsTx(..., ActorSystem)`.
- `WatchmanSessionLeaves(sessionID int64) ([]Target, error)` — the leaves the session worked: its bound target if it is a leaf, else the subtree leaves in `in_progress`/`in_review` whose `branch` equals the session's branch.
- `WatchmanOpenLeaves(targetID int64) ([]Target, error)` — leaves of the subtree (`ticketSubtreeCTE`) with `status='todo'`, no open `owner_asks` on them; ordered priority, id.
- `WatchmanLeafStartCursor(workbenchID int64) (int64, error)` / `SetWatchmanLeafStartCursor(workbenchID, historyID int64) error` (the `watchman_cursors` row; a missing row reads 0, so after any restart the check resumes where it stopped).
- `WatchmanLeafStarts(afterHistoryID int64) ([]LeafStart, error)` — `target_status_history` rows with `to_status='in_progress'`, `id > afterHistoryID`, whose target is a leaf under an armed target; `type LeafStart struct{HistoryID, LeafID, ArmedTargetID, WorkbenchID int64}`. `MaxTargetStatusHistoryID() (int64, error)`.
- Go outcome consts next to the existing ones: `OutcomeMerged = "merged"`, `OutcomeDeferredToEnd = "deferred_to_end"`, `OutcomeOverridden = "overridden"` (in `internal/watchmanact/twin_review.go` beside `OutcomeApproved`).

- [ ] **Step 1: Failing tests** in `watchman_autofinish_test.go`: `TestQueueWatchmanMerge_NotBlockedByReviewCode` (a `review_code` row on `('round',7)` exists → merge on `('round',7)` inserted; second call `inserted=false`); `TestCloseTargetIf_CAS` (status moved or history id moved → false, row untouched; match → true, history row actor `system`; with `column="Complete"` the card lands in that column); `TestWatchmanSessionLeaves`; `TestLeafStartCursor_Persists`; `TestWatchmanOpenLeaves_SkipsBlockedAskedAndParents`; `TestCountWatchmanStarts_Window`; `TestWaitFix_CountsRequests`. Add the two tables to `TestAllTablesExist`.
- [ ] **Step 2:** `go test ./internal/db -run 'Watchman|AllTablesExist'` → FAIL (no table/functions).
- [ ] **Step 3:** Migration + schema.sql + Go functions + struct fields; regenerate goldens and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` with `-update`; Swift model fields.
- [ ] **Step 4:** `go test ./internal/db` PASS; `make test-swift FILTER=WatchmanItem` PASS; `make lint-diff`, `make lint-swift` clean.
- [ ] **Step 5:** Commit `feat(watchman): migration 00214 — merge/relevance/drive items, starts, relevance`.

---

### Task 2: GitHub and git readers

**Depends on:** none.

**Files:** Create `internal/watchmanact/ghpr.go`, `internal/watchmanact/ghpr_test.go`.

**Interfaces — Produces:**
- `type RunFunc = func(ctx context.Context, dir, name string, args ...string) ([]byte, error)` (alias for `TwinDeps.Run`'s type).
- `type PRInfo struct{Number int; State string; IsDraft bool; BaseRef, HeadOID, Mergeable, URL string; Checks []Check}`; `type Check struct{Name, Status, Conclusion, URL string}` (a `StatusContext` maps `state` into `Conclusion`, `Status="COMPLETED"`).
- `ReadPR(ctx context.Context, run RunFunc, dir, branch string) (*PRInfo, error)` — `gh pr view <branch> --json number,state,isDraft,baseRefName,headRefOid,mergeable,url,statusCheckRollup`; "no pull requests found" → `nil, nil`.
- `type CIState int` with `CIGreen, CIPending, CIRed, CINone`; `ClassifyChecks(cs []Check) (CIState, []Check /*failed*/)`.
- `MergePR(ctx, run, dir string, number int, head string) error`; `CreatePR(ctx, run, dir, head, base string) (int, error)` (`gh pr create --head --base --fill`, number parsed from the printed URL); `ReadyPR(ctx, run, dir string, number int) error`.
- `FetchRef(ctx, run, dir, branch string) error` (`git fetch origin <branch>`); `IsAncestor(ctx, run, dir, commit, ref string) (bool, error)` (exit 1 → false, other errors → error); `DefaultBranch(ctx, run, dir string) (string, error)` (reuse `GHPRBase`'s `gh api repos/{owner}/{repo} --jq .default_branch`).

- [ ] **Step 1: Failing tests** with a fake `RunFunc` returning canned JSON: `TestReadPR_ParsesRollupBothShapes`, `TestReadPR_NoPRIsNil`, `TestClassifyChecks` (table: all success → green; one `IN_PROGRESS` → pending; one `FAILURE` + one pending → red, failed list = 1; `SKIPPED`+`NEUTRAL` → green), `TestClassifyChecks_EmptyIsNone`, `TestMergePR_Args` (asserts exactly `pr merge 12 --merge --match-head-commit abc`), `TestCreatePR_ParsesNumber`, `TestIsAncestor_ExitOneIsFalse`.
- [ ] **Step 2:** `go test ./internal/watchmanact -run 'ReadPR|ClassifyChecks|MergePR|CreatePR|IsAncestor'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS; `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): gh/git readers for the merge step`.

---

### Task 3: Approve queues a merge; the merge handler

**Depends on:** Task 1, Task 2.

**Files:**
- Modify: `internal/watchmanact/twin_review.go` (`approveRound` :480 — insert `db.QueueWatchmanMergeTx` between `ApproveReviewRoundTx` and `finishTx`, item `{Kind:"merge", RefKind:"round", RefID: round.ID, SessionID, TargetID, WorkbenchID, ApprovedHead: round.HeadSHA}`; delete `prBasePark`'s `MainMergeReason` return and the const; a round with empty `HeadSHA` keeps today's park with reason `the review round has no head — the owner merges it`)
- Modify: `internal/watchmanact/twin.go` (`twinKinds` + `eligible` add `merge`; dispatch `if it.Kind == "merge" { t.handleMerge(ctx, it); return }`; `fail` :411 parks `merge` at `MaxAttempts` with `GitHub could not be reached`; `CountDecidingWatchmanItems` call in `RunOnce` excludes kind `merge`: add `CountDecidingWatchmanItemsExcept(now, kinds ...string)` in `internal/db/watchman_items.go`)
- Modify: `internal/db/watchman_items.go` lease SQL: `state IN ('queued','waiting_fix')` with `not_before` respected for both
- Create: `internal/watchmanact/merge.go`, `internal/watchmanact/merge_test.go`
- Modify: `internal/watchmanact/twin_review_test.go:178-183` (the "base is the default branch" row now expects an Approve plus a queued merge item)

**Interfaces:**
- Consumes: Task 1 `QueueWatchmanMergeTx`, `WaitFixWatchmanItem`; Task 2 readers.
- Produces: `func (t *Twin) handleMerge(ctx context.Context, it db.WatchmanItem)`; `type mergeCase int` (`caseTaskUnderUmbrella`, `caseUmbrella`, `caseNoUmbrella`) and `func branchCase(sessionBranch, umbrella, def string) mergeCase`; `func (t *Twin) afterMerge(ctx context.Context, it db.WatchmanItem, into string /*"umbrella"|"main"*/)` — closes the session's leaves (`WatchmanSessionLeaves`) that are `in_progress`/`in_review` with `CloseTargetIfTx(leaf, <their status>, 0, "done", col)`, `col = "Complete"` when merged into the umbrella, `"Done"` when merged into main; on the umbrella's final merge every `Complete` leaf of the target moves to `Done` the same way; then `t.wake()` (Task 6 and 7 add their calls here); not called for `deferred_to_end`, which closes the umbrella session's own leaves the same way as `"umbrella"`; hook `t.stillWanted(ctx, it) (park string)` (returns "" until Task 7); fix-request entry `t.requestFix(ctx, j *job, reason, head string)` (until Task 5: delivers a line to a live session via `Answerer.DeliverLine`, else parks `the PR could not be fixed: <reason>`).

**Algorithm (`handleMerge`, in order; all reads via `t.d.Run` in the session's worktree, umbrella = `TicketBranchChain` nearest ancestor branch ≠ default):**
1. Arming and round: session still armed, round still the session's last → else finish `superseded`.
2. Fix wait (`it.FixHead != ""`): PR head ≠ `FixHead` → `superseded`; older than 6 h since the request or `FixRequests >= 3` → park `the PR could not be fixed: <FixReason>`; else defer 10 min.
3. `branchCase`: task under umbrella → fetch umbrella, `IsAncestor(approved, origin/<umbrella>)` → finish `merged` + `afterMerge(…, "umbrella")`; else defer 10 min while less than 30 min have passed since the item's `created_at` (the "×3" of the spec is measured as elapsed time, so restarts do not reset it), then `requestFix(notInUmbrellaLine)`. Umbrella → while `WatchmanOpenLeaves(target)` non-empty finish `deferred_to_end` + close the session leaves into `Complete`; else continue with the PR into the default branch. No umbrella → continue.
4. `ReadPR`; nil → defer 10 min until 30 min past `created_at`, then `CreatePR(branch, base)` (base = default; for the umbrella final item the umbrella's PR into default). A failed `CreatePR` or `ReadyPR` (step 5) goes through `j.requeue(now+10min, err)` — the attempt stays spent — and on the `MaxAttempts`-th attempt parks `the PR could not be opened` (a dedicated branch in `fail`, before the generic `GitHub could not be reached`).
5. `MERGED` → finish `merged` (rationale `merged by someone else` when Watchman did not call merge) + `afterMerge(…, "main")`; `CLOSED` → park `the PR was closed`; draft → umbrella final item: `ReadyPR`, else defer 10 min; `HeadOID != ApprovedHead` → `superseded`; `CONFLICTING` → `requestFix(conflictLine)`.
6. `ClassifyChecks`: pending → defer 5 min; none → defer, park `CI never reported on the PR` once 30 min past the item's `created_at`; red → `requestFix` naming failed checks + URLs.
7. `stillWanted` → park if non-empty.
8. `MergePR(number, ApprovedHead)`; error → park with GitHub's stderr first line; success → finish `merged` with `Choice = "PR #<n> into <base>"`, `Rationale` = merge commit (`gh pr view --json mergeCommit`), then `afterMerge(…, "main")`.

- [ ] **Step 1: Failing tests** in `merge_test.go` (fake `Run` scripted per command, fake Clock): `TestReviewApprove_QueuesMergeInSameTx` (approve tx rolled back by a forced `finishTx` error → no merge row), `TestTwin_ReviewCodeMainBaseApproves`, `TestMerge_GreenCIMergesWithMatchHead`, `TestMerge_PendingCIDefersNoAttempt`, `TestMerge_NoChecksParksAfter30m`, `TestMerge_RedCIRequestsFix`, `TestMerge_ConflictRequestsFix`, `TestMerge_HeadMovedSuperseded`, `TestMerge_OwnerMergedFirstIsMergedNoCall` (asserts no `pr merge` invocation), `TestMerge_ClosedParks`, `TestMerge_RestartAfterMergeFinishesMerged`, `TestMerge_GhFailureParksAfterThreeAttempts`, `TestMerge_TwoSessionsOneBranchMergesOnce`, `TestMerge_TaskBranchMergedIntoUmbrellaIsDone`, `TestMerge_TaskBranchNotInUmbrellaFixRequest`, `TestMerge_UmbrellaWaitsForLastLeaf`, `TestMerge_NoUmbrellaCreatesPRAfterDeferrals`, `TestMerge_CreateOrReadyFailsThreeTimesParks` (copy `the PR could not be opened`), `TestMerge_LeavesClosedAfterMerge` (umbrella → `Complete`, main → `Done`, a leaf the owner moved meanwhile untouched), `TestMerge_DoesNotCountAgainstMaxDeciding`; guard `TestWATCHMAN01_MergeOnlyThroughGate` (table: no Approve round, red CI, pending CI, moved head, unarmed session, protected change → `pr merge` never called).
- [ ] **Step 2:** `go test ./internal/watchmanact -run 'Merge|ReviewApprove|ReviewCodeMainBase|WATCHMAN01'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/watchmanact ./internal/db` PASS; also `go test ./cmd -run 'Watchman'` (guard tests stay green); `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): merge step — Watchman merges after its Approve and green CI`.

---

### Task 4: One start path for targets, with the daily cap

**Depends on:** Task 1.

**Files:** Create `internal/watchmanact/starts.go`, `internal/watchmanact/starts_test.go`; modify `internal/watchmanact/twin.go` (`TwinDeps.StopSession func(ctx context.Context, sessionID int64) error`; `TwinDeps.LiveForTarget func(ctx context.Context, targetID int64) (sessionID int64, ok bool, err error)` — a live armed session bound to the target), `internal/daemon/watchman_twin.go:38` (`SetWatchmanTwin(a, live, start, stop)`), `cmd/sync.go` `wireWatchmanTwin` (pass `port.Stop`; `LiveForTarget` from `db.WatchmanArmedSessions()` filtered by `TargetID` and `port.Live`).

**Interfaces — Produces:**
- `type StartReq struct{WorkbenchID, TargetID, ItemID int64; Cause string /*drive|fix|restart*/; Brief, CapCause, FailPark string; Replacing int64 /*session being replaced, restart only*/}` — `FailPark`, when set, is the park reason prefix for the requesting item on the third failed start (the fix request sets it; see step 4).
- **Cards (one item each, never insert-or-ignore on a shared key):** the cap card and the start-failure card are `drive` items with ref `('start', <watchman_starts.id>)` of the start that triggered them (`ref_kind` gains `'start'` in Task 1), so each is its own row. "Once per target per day" for the cap card is a query, not a key: `WatchmanCapParkSince(targetID int64, since time.Time) (bool, error)` (a `drive` item `parked` for the target with `category = 'cap'` and `created_at >= since`). The two cards are told apart by `category`: `'cap'` for the cap card, `'start_failed'` for the start-failure card; a start-failure card never suppresses a cap card. The "Target #N finished" entry alone uses ref `('target', T)` — once per target is what it means.
- `func (t *Twin) startForTarget(ctx context.Context, r StartReq) (started bool, err error)`:
  1. target still armed (`WatchmanStartArmed(0, targetID)`), else false;
  2. a live armed session on the target other than `r.Replacing` → false (one per target);
  3. `CountWatchmanStarts(target, now-24h) >= 10` → `t.parkCap(ctx, r)`: unless `WatchmanCapParkSince(target, now-24h)`, write the cap card (`category = 'cap'`) (above) done `parked` with `the target keeps restarting — last cause: <r.CapCause>`; in the same tx finish the requesting item (`r.ItemID`, if any) `superseded`; return false;
  4. Retry rule, the same for every cause (the handover's "up to 3 tries", one rule instead of one per caller): failed starts for the same `(target, cause, item_id)` are retried no sooner than 10 min after the previous one (`StartRetryAfter = 10 * time.Minute`), at most `MaxAttempts` (3) in total. The third failure produces exactly one card: with `r.FailPark` set and `r.ItemID != 0`, the requesting item itself is finished `parked` with `<FailPark> (the session did not start: <err>)` and no `drive` card; otherwise a start-failure card (above, `category = 'start_failed'`) done `parked` with the existing handover copy `starting the next session: <err>`, the requesting item (if any) finished `superseded` in the same tx. The daily cap is checked first, so a target at the cap gets the cap card and never a start-failure card for the same cause.
  5. `ClaimWatchmanStart` → `t.d.StartSession(ctx, wb, target, brief)` → `MarkWatchmanStartOK`; a failed start leaves `ok=0` and counts toward the cap and the retry rule.
- `const MaxStartsPerDay = 10`; `func (t *Twin) canStart(ctx context.Context, r StartReq) (ok bool, err error)` — steps 1–4 without starting (Task 8 calls it before stopping a session).

- [ ] **Step 1: Failing tests:** `TestStart_OneLivePerTarget`, `TestDrive_CapHitParksOnceWithCause` (11th start → one `drive` park row, second cap hit same day adds nothing, requesting item `superseded`), `TestStart_DisarmedTargetNoStart`, `TestStart_FailedStartRetriesAfter10mThenParks` (fail, retry before 10 min refused, 3rd failure → one card `starting the next session: …`), `TestStart_CapCheckedBeforeRetryPark`, `TestStart_FailParkParksRequestingItemOnly` (FailPark set → the merge item parked, no `drive` row), `TestStart_CapCardAfterStartFailureSameDay` (a start-failure card earlier today, then the cap is hit → the cap card is written and the requesting merge item is `superseded` by it), `TestStart_CardsAreSeparateRows` (a cap card yesterday, another today, and the later "Target finished" entry all present).
- [ ] **Step 2:** FAIL. **Step 3:** implement + plumbing. **Step 4:** `go test ./internal/watchmanact ./internal/daemon && go test ./cmd -run 'Watchman|Sync'` PASS; `make lint-diff`. **Step 5:** Commit `feat(watchman): one capped start path for targets`.

---

### Task 5: Fix requests start a fix session

**Depends on:** Task 3, Task 4.

**Files:** modify `internal/watchmanact/merge.go` (`requestFix`), `merge_test.go`.

`requestFix(ctx, j, reason, head)`: `WaitFixWatchmanItem(it.ID, lease, now+10min, reason, head)`; if `FixRequests` (after increment) > 3 → park `the PR could not be fixed: <reason>` instead. Delivery: live session (`TwinDeps.Live`) → `Answerer.DeliverLine(reason)`; else `startForTarget(StartReq{Cause:"fix", ItemID: it.ID, Brief: reason + " " + fixSuffix(branch), CapCause: reason, FailPark: "the PR could not be fixed: " + reason})` — Task 4's retry rule then gives the single card on the third failed start (the merge item parked `the PR could not be fixed: <reason> (the session did not start: <err>)`), and the cap gives the cap card with this item `superseded`; `requestFix` adds no park of its own for start failures.

- [ ] **Step 1: Failing tests:** `TestMerge_FixRequestStartsSessionWhenNoneLive`, `TestMerge_FixRequestDeliveredToLiveSession`, `TestMerge_FixNeverPushedParksAfter6h`, `TestMerge_ThirdFixRequestParks`, `TestMerge_FixStartFailsThreeTimesParks`.
- [ ] **Steps 2–4:** FAIL → implement → `go test ./internal/watchmanact` PASS, `make lint-diff`. **Step 5:** Commit `feat(watchman): fix requests start a fix session`.

---

### Task 6: Drive the target to the end

**Depends on:** Task 3, Task 4.

**Files:** create `internal/watchmanact/drive.go`, `drive_test.go`; modify `internal/daemon/watchman_twin.go` (`WatchmanTwin` interface + `phaseWatchmanTwin` call `Drive(ctx)` after `RunOnce`); `merge.go` (`afterMerge` → `t.wake()`).

`func (t *Twin) Drive(ctx context.Context)` — per armed target (`watchmanArmedTargets`): skip if a `merge` item for any of its sessions is queued/deciding/waiting_fix (spacing of failed starts is Task 4's retry rule, not a separate drive timer); open leaves (`WatchmanOpenLeaves`) non-empty and no live session → `startForTarget(StartReq{Cause:"drive", Brief: "Work on group #<T>", CapCause: "next task #<first leaf>"})`. No open leaves and no in-progress/in-review leaf: umbrella target → queue the final merge item (`kind merge`, ref `('target', T)`, `ApprovedHead` = `origin/<umbrella>` head after fetch) unless one exists; when that item finishes `merged`, or with no umbrella and the last leaf's merge `merged`, insert the `drive` item ref `('target', T)` done `answered` with `Choice = "Target #<T> finished: <PR list>"` (insert-or-ignore).

- [ ] **Step 1: Failing tests:** `TestDrive_StartsNextSessionAfterMerge`, `TestDrive_NoStartWhileASessionLives`, `TestDrive_NoStartWhileMergePending`, `TestDrive_UmbrellaFinalMergeQueuedAfterLastLeaf`, `TestMerge_UmbrellaFinalOpensAndReadiesPR`, `TestDrive_TargetFinishedJournals` (exactly once), `TestDrive_RestartSafe` (two `Drive` passes after a simulated restart start once).
- [ ] **Steps 2–4:** FAIL → implement → `go test ./internal/watchmanact ./internal/daemon` PASS, `make lint-diff`. **Step 5:** Commit `feat(watchman): drive an armed target to the end`.

---

### Task 7: Keeping the tasks current

**Depends on:** Task 1, Task 3 (the pre-merge hook), Task 4 (the start trigger).

**Files:** create `internal/watchmanact/relevance.go`, `relevance_test.go`, `internal/watchmanact/plantask.go` (+ test); new prompt `watchman.relevance` (light tier) following the `add-ai-prompt` skill (`internal/prompts/store.go`, `defaults.go`, both providers); `TwinDeps.Relevance func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error)` wired in `SetWatchmanTwin` (types in `internal/watchman/relevance.go` — data only, WATCHMAN-06); `merge.go` `stillWanted`.

**Interfaces — Produces:**
- `watchman.RelevanceInput{Title, Intent, PlanTask, Log string; DoneSiblings []string}`, `watchman.RelevanceVerdict{Verdict, Reason string; Commits []string}`.
- `planTaskPaths(planText string, task int) []string` — the backticked paths on `- Create:`/`- Modify:`/`- Test:` lines of `### Task <n>:`'s **Files** block (`:line` suffixes stripped); `planRef(intent string) (path string, task int, ok bool)` parses `<path> — Task <n>`.
- `func (t *Twin) SweepRelevance(ctx context.Context, targetID int64, folder string)` — fetch default (fail → return); ≤ 10 leaves per call whose `WatchmanRelevanceFor.MainHead` ≠ fetched head; `git log --oneline --since=<created_at> origin/<default> -- <paths>` (no paths → no pathspec, `-n 50`); empty → `current` without a model call; else `Relevance`; a verdict whose `Commits` are empty or not all in the log → `current`. Close via `CloseTargetIfTx(leaf, "todo", 0, done|dismissed)` + `AddWorkbenchCommentTx` (`Watchman: <reason> (<commits>)`) + a `relevance` item ref `('target', leaf)` done `answered`, `unsure` 1, `Choice` = previous status, in one tx; store `ClosedStatus`.
- `func (t *Twin) CheckLeafStarts(ctx context.Context)` — per workbench, the persisted cursor (`WatchmanLeafStartCursor`; a workbench with no row starts at the history id of its arming, so leaves started while the daemon was down are still checked after a restart); for each `WatchmanLeafStarts(cursor)` run the same check on that leaf, close with `CloseTargetIfTx(leaf, "in_progress", historyID, …)`, then `Answerer.DeliverLine(relevanceLine)` to the live session bound to the target.
- Override detection inside `SweepRelevance`: a leaf with `ClosedStatus != ""` whose current status differs from it → the `relevance` item's outcome set `overridden` (new `MarkWatchmanItemOverridden(id)`) and `owner_kept = 1`. A leaf with `owner_kept = 1` (an override, or the owner's **Undo**) is never checked or closed again, however main moves.
- `stillWanted` (Task 3 hook): bound leaves dismissed by the owner or back to `todo` since the round's `created_at` (history actor `owner`) → `the owner changed the task after the review`; `obsolete` verdict → `the task looks obsolete: <reason>`; `done_already` passes.
- Triggers: `SweepRelevance` from `startForTarget` (before the start), from the handover start `startNext` (`internal/watchmanact/twin_ask.go:426`, before `StartSession`, when the item's target is armed) and from `afterMerge`; `CheckLeafStarts` from `phaseWatchmanTwin`. A sweep error never blocks the start.

- [ ] **Step 1: Failing tests:** `TestRelevance_ClosesOnlyWithCommitEvidence`, `TestRelevance_LeafMovedMeanwhileUntouched`, `TestRelevance_FailureLeavesLeafOpen`, `TestRelevance_FetchesBeforeLog`, `TestRelevance_EmptyLogSkipsModel`, `TestRelevance_LeafStartedIsCheckedAndSessionTold`, `TestRelevance_StartCheckCASLosesToAgentMove`, `TestRelevance_AgentOverrideAfterCloseIsKept`, `TestRelevance_OwnerKeptNeverReclosedAfterMainMoves`, `TestRelevance_LeafStartedWhileDaemonDownIsChecked`, `TestRelevance_HandoverStartSweeps`, `TestRelevance_TenPerPass`, `TestMerge_ObsoleteOrDismissedTaskParks`, `TestPlanTaskPaths` (this plan's own Task 2 block as fixture text → `internal/watchmanact/ghpr.go`, `internal/watchmanact/ghpr_test.go`).
- [ ] **Steps 2–4:** FAIL → implement → `go test ./internal/watchmanact ./internal/watchman ./internal/prompts` PASS; `TestWATCHMAN06_NoActingImports` green; `make lint-diff`. **Step 5:** Commit `feat(watchman): keep an armed target's tasks current`.

---

### Task 8: Restart a stalled agent once

**Depends on:** Task 4.

**Files:** modify `internal/watchmanact/stall.go` (:251), `stall_test.go`, `internal/db/watchman_stalls.go`.

At `st.Pings >= StallMaxPings`, in this order:
1. The session's own row has `RestartedFrom != 0` (it is a restart), or `s.TargetID == 0` (armed without a target: nothing to restart on) → `parkStall(StallReason)` as today.
2. `canStart(StartReq{Cause:"restart", Replacing: s.SessionID, …})` false (target disarmed, cap reached, retries spent) → `parkStall(StallReason)`; the session is **not** stopped. A cap hit also writes Task 4's single cap card.
3. Only now `t.d.StopSession(ctx, s.SessionID)` (worktree kept: Stop does not remove worktrees — assert in test via the fake); a Stop error → `parkStall(StallReason + " (stopping it failed: <err>)")`.
4. `startForTarget(StartReq{Cause:"restart", Replacing: s.SessionID, Brief: restartBrief, CapCause: "stalled session #<id>"})`; `started == false` or an error after the stop → `parkStall("The agent stalled and the restart failed: <err>")` at once, so a stopped agent is never left without a card.

Then the new session's stall row is seeded with `RestartedFrom = s.SessionID` when it first appears (`UpsertWatchmanStall` keyed by the new id, looked up through `watchman_starts.session_id`). `restartBrief` = target `#<T>`, branch, worktree path, the last 20 lines of the session's feed (read through `TwinDeps.Feed func(ctx context.Context, sessionID int64, n int) ([]string, error)`, wired to the session chat feed reader per `docs/features/session-chat-feed.md`; an error → brief without the lines), then the exact restart line. `StallStuckReason` path unchanged.

- [ ] **Step 1: Failing tests:** `TestStall_RestartsOnceThenParks`, `TestStall_RestartKeepsWorktree`, `TestStall_RestartCountsAgainstCap`, `TestStall_UnarmedNoRestart`, `TestStall_NoTargetParksWithoutStop`, `TestStall_CannotStartParksWithoutStop`, `TestStall_StartFailsAfterStopParks`.
- [ ] **Steps 2–4:** FAIL → implement → `go test ./internal/watchmanact ./internal/db ./internal/daemon` PASS; `make lint-diff`. **Step 5:** Commit `feat(watchman): restart a stalled agent once`.

---

### Task 9: Merge asks go to the twin

**Depends on:** none.

**Files:** `internal/watchman/asklimit.go:24-33`, `asklimit_test.go`; `internal/watchmanact/twin.go` `sessionInstructions` (:492) / `LiveDecide` (:460); `labelParkReason` (twin.go ~505) and the label prompt it uses (bump its version in `internal/prompts/defaults.go`).

- Split row :24 into a push/rebase-only row (`push|pushing|rebase|rebasing` … `into|onto|to|on` … `main|master`); split row :26 the same way (`запуш|пушн|пуша|ребейз` only); delete rows :31, :32, :33.
- Append to the armed session's instructions block the exact fact: `Watchman merges this session's PR itself after its Approve and green CI; the agent does not merge.`
- Remove "a merge" from `labelParkReason` and the label prompt's park list (push/rebase onto main stay).
- Tests: rewrite merge rows in `TestAskParkedBy` (12, 20, 40, 46–54) as not-parked rows into a new `TestAskParkedBy_MergeWordsNoLongerPark`; keep 13–19, 21, 41, 42; add `TestTwin_ArmedContextSaysWatchmanMerges`; `go test ./internal/watchman ./internal/watchmanact ./internal/prompts`; `make lint-diff`. Commit `feat(watchman): merge asks are the twin's to answer`.

---

### Task 10: Skills, contract, docs

**Depends on:** Tasks 3–9 (describes their behaviour).

**Files:**
- `internal/devpack/testdata/watchtower-workbench-v23.md` = the current core (frozen first, before any edit); `v23CoreSHA256` next to `v22CoreSHA256` (`internal/devpack/methodology.go:36`); add v23 to `workbench_test.go:259-263`, `assertUpgradeLayout` (:304-313), `workbench_methodology_test.go:105-123` (and :131-136 if the shipped list should include it).
- Core skill → `x-watchtower-pack: v24`, flow → `v13`→`v14`, both in `internal/devpack/workbenchskill/…` and `.claude/skills/…`. Replace the rule sentence (core :112, flow :56) with exactly: `In a session handed to Watchman, do not merge the PR yourself: finish the session; Watchman merges it after its Approve and green CI, into the umbrella or main.` Update `TestWorkbenchFlowSkill_WatchmanMergeRule` (:133-136), `TestWorkbenchSkill_WatchmanMergeRule` (:929-934), the version pins (:37, :148-149) and the history comment (:143).
- `docs/inventory/watchman.md`: WATCHMAN-01 text per spec "WATCHMAN-01 amendment", guard list adds `TestWATCHMAN01_MergeOnlyThroughGate`, WATCHMAN-04 lists the new actors; changelog entry `2026-12-01 (autofinish, #2525, spec approved ask #2002, boundary ask #1998)`.
- `docs/features/watchman.md`: sections for merge step, fix requests, relevance, drive, stall restart; rewrite the v1-limit bullets at :212 and :217; `docs/features/README.md` summary line; the Watchman page in `docs/guide/` (find with `grep -rl Watchman docs/guide`) per `docs/guide/WRITING.md`, kept under the guide size cap (`go test ./docs/guide`).
- Verify: `go test ./internal/devpack ./docs/guide`; `make lint-diff`. Commit `docs(watchman): autofinish — skills v24/v14, WATCHMAN-01 amendment, feature note, guide`.

---

### Task 11: Desktop journal

**Depends on:** Task 1.

**Files:** `WatchtowerCore/Services/WatchmanJournalCopy.swift` (`kindName` :184 adds `merge` "Merge", `relevance` "Task check", `drive` "Target"; `outcome` :172 adds `merged` → `Merged <choice>`, `deferred_to_end` → "Waits for the last task", `overridden` → "Reopened after Watchman closed it"); `ViewModels/WatchmanJournalViewModel.swift` (a `relevance` decided card gets an **Undo** action); `Database/Queries/WatchmanFeedbackQueries.swift` new `undoRelevance(_ db: Database, itemID: Int64, now: Date) throws -> Bool` — one transaction: target `status` back to the item's `choice` (previous status) with `status_actor = 'owner'`, item `feedback = 'undo'`, `feedback_at`; `Database/Queries/WatchmanJournalQueries.swift` `waitingForLearningSQL` (:160) excludes `merge`, `relevance`, `drive` like `stall`; `Views/Inbox/WatchmanJournalView.swift` the Undo button on `WatchmanDecisionCard`. Remove the `merging to main is yours` fixtures (`Tests/Core/WatchmanJournalQueriesTests.swift:73,83`, `WatchmanJournalCopyTests.swift:86-87`, `Tests/DesignShots/WatchmanMockCopy.swift:43`, `WatchmanMockCopyTests.swift:15`, `DesignShotFixtures+Watchman.swift:178` — replace with `the PR was closed`).

- `undoRelevance` also sets `watchman_relevance.owner_kept = 1` for the leaf in the same transaction (Task 7 then never closes it again).
- Screens: register three `DesignShotCatalog` entries (`WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`, fixtures in `DesignShotFixtures+Watchman.swift`): a `merge` decided card (`Merged PR #12 into main`), a `relevance` card with **Undo**, and the `drive` cap park card; render with `make desktop-shots DESKTOP_SHOTS=<dir>` and commit the light/dark PNGs as the mockup under `docs/design/mockups/watchman-autofinish/` (no live-install data), linked from the spec's Desktop line.
- Tests: `WatchmanJournalCopyTests` rows for the new kinds/outcomes; `WatchmanFeedbackQueriesTests.testUndoRelevanceReopensTargetAsOwner` (status back, actor `owner`, `owner_kept = 1`); `make test-swift FILTER='WatchmanJournal|WatchmanFeedback|WatchmanMock'`; `make lint-swift`; look at the screen with `make desktop-shots DESKTOP_SHOTS=<dir>` per the style guide. Commit `feat(desktop): Watchman journal shows merges, task checks and Undo`.

---

## Phase gate

After Task 11 merges into `feature/watchman-autofinish`: full `make test`, `make test-swift`, `make lint-all`, every other `.github/workflows/*.yml` job locally (Leak Check `scripts/leak-check.sh`); then the umbrella PR into main (debate-review via `local-review` + codex).
