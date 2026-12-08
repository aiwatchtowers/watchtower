# Plan: no held handover stands still, and the #2705 tails

**Spec:** `docs/superpowers/specs/2026-12-08-watchman-held-handover-design.md` (approved, ask #2222)
**Target:** #2727. **Umbrella branch:** `feature/2727-watchman-held-handover` (off main). This replaces the spec's
"one PR into main with no umbrella": the plan has four tasks in parallel lanes, and the owner's
procedure on #2727 runs such work through an umbrella. There is still exactly one PR into main. Each
task gets
its own worktree and branch off the umbrella. It is merged into the umbrella locally after its gate,
with no PR per task. There is one PR from the umbrella into main.

## Global constraints

- The spec is binding. Every exact text and value is copied from it verbatim, including line texts,
  error texts, `goal_too_long`, `GoalMerged` values and the 2000-rune limit
  (`db.WatchmanInstructionMaxRunes`).
- No guard test is weakened. These guards must stay green: `TestWATCHMAN01_*`, `TestWATCHMAN04_*`,
  `TestProj09_*`, `TestSDEC02_*`, `TestProj11_*`, `TestMergeCoversEveryWorkbenchKeyedTable`,
  `TestMergeIsAllOrNothing`.
- No prompt text changes. `watchman.decide` stays at v8, and the bytes of the model input stay
  identical (spec §3).
- Tests never wait on wall-clock time. They use the fake clock, fakes and synctest.
- The inner loop runs only the touched package (`go test ./internal/<pkg>`,
  `make test-swift FILTER=…`, `make lint-diff`; Swift also needs `make lint-swift`). Each task's brief
  names its guard suites.
- Every new path has its failure-mode test as the spec names it.

## Task 1 — The stall watch sees through a held handover (spec §1)

**Depends on:** none.

**Files:**
- `internal/db/watchman_stalls.go` (new `WatchmanHeldHandoverOpenAsks`) and its test;
- `internal/watchmanact/stall.go` (subtract before `sessionstate.Resolve`, plus a memo flag for the
  logged-once read failure);
- `internal/watchmanact/stall_test.go`;
- `internal/watchmanact/twin_test.go` (the session-374 end-to-end test: ping → `finish_session`
  passes → handover decided, no merge item leased, no `gh pr merge`, the parked review stays parked).

**Tests (spec §1):**
- pinged once;
- not pinged beside an unrelated open owner question;
- not pinged while the finish review is queued;
- a read error falls back to today's behaviour, no ping, logged once per streak;
- DB: only held, open, own-session handovers are counted.

**Guards to run:** `go test ./internal/watchmanact ./internal/db ./internal/sessionstate`.

## Task 2 — A workbench merge carries the goal; Goal Save is compare-and-set (spec §2)

**Depends on:** none (runs in parallel with Task 1).

**Files:**
- `internal/workbenchfolders/merge.go`: the `moveWatchmanGoal` custom step. It moves, or appends under
  the label ``From workbench <B's name>:``. The `goal_too_long` check comes before the first write.
  The step sets `updated_at` and adds `MergeReport.GoalMerged`.
- `internal/workbenchfolders/merge_test.go`.
- `cmd/workbench_merge.go`: prints the `GoalMerged` line and maps `goal_too_long`.
- `cmd/watchman_instruct.go` and `internal/db/watchman_instructions.go`: `--workbench` on a missing
  bench is refused inside the transaction.
- Swift:
  - the Goal Save in `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/WatchmanInstructionQueries.swift`
    does a compare-and-set on the loaded text, inserts only while there is no row, and writes only
    for an existing project;
  - `WatchmanCenter` / `WatchmanGoalDraft` surface the two errors in a `WriteErrorBanner` above the field, as in the mockup
    `docs/design/mockups/watchman-goal/goal-section.html` (section "Save refused"): "goal changed
    since you opened it" with a Reload button, "merged or deleted" with no Reload (there is nothing to
    load). Both keep the typed text;
    - tests in `Tests/Core`;
  - `WorkbenchCLI+Folders.swift`: `WorkbenchRefusalCode` gains `case goalTooLong = "goal_too_long"`,
    and `WorkbenchCLIFolderTests.swift` pins the list with the new case (an addition, no assertion
    relaxed); the merge offer shows it like `sessions_running`;
  - the Save wiring: the draft saves to the workbench id it was opened for, even after the selection
    changes (spec §6), tested here.
- `internal/workbenchfolders/merge_test.go`: `TestMergeCoversEveryWorkbenchKeyedTable`'s list gets a
  comment naming `moveWatchmanGoal` (`watchman_instructions` is keyed by `scope`/`ref_id`, not
  `workbench_id`).
- `internal/db/watchman_instructions_test.go`: goals of several workbenches (spec §6). A session in A
  never reads B's goal. This lives here so only Task 2 touches this file.

**Tests (spec §2):**
- Go: moved, appended (exact text), neither has a goal, `goal_too_long` moves nothing, the CLI refuses
  a missing bench, several benches' goals.
- Swift: a deleted bench writes nothing; a stale loaded text (same second) writes nothing; the current
  text writes; an insert raced by another insert writes nothing; the Save wiring keeps its workbench id;
  `goal_too_long` parses to `.goalTooLong`.
- A desktop shot of the Goal section with the banner (`make desktop-shots`).

**Guards to run:**
- `go test ./internal/workbenchfolders ./internal/db ./cmd -run 'Merge|Watchman|Instruct'`;
- `make test-swift FILTER='WatchmanInstruction|WatchmanGoal|WatchmanCenter|WorkbenchCLIFolder'`;
- `make lint-swift`.

## Task 3 — The twin tails: fact out of the categoriser, park re-checks the loop, codex residuals, test gaps (spec §3–§6)

**Depends on:** Task 1 for its merge into the umbrella (both touch `internal/watchmanact`, and
`twin_test.go` is shared). It may start in parallel.

**Files:**
- `internal/watchman/decide.go`:
  - `Item.Fact`, kept beside `Contract`;
  - `buildDecideUser` prepends the fact, so the bytes are identical;
  - the precedent search uses the plain situation;
  - `parseDecision` folds the case (exactly one match, stored in the option's spelling).
- `internal/watchmanact/twin.go`: `LiveDecide` labels the plain situation.
- `internal/watchmanact/twin_ask.go`:
  - `decide` sets `Fact`;
  - `answerFromDecision` folds the case per answer, via `answer_map.go`.
- `internal/watchmanact/twin_review.go`:
  - `reviewSituation` moves to `Fact`;
  - a `review_doc` park re-reads the spec review and releases the item when its loop is reopened;
  - the new `tellReviewPark` line text.
- `internal/watchmanact/protected.go`: `\s+` → `[ \t]+` in the contract patterns.
- Tests: `internal/watchman/decide_test.go` and `internal/watchmanact/*_test.go`.
- No Swift and no `internal/db` files: the several-benches goal test and the Save wiring test are
  Task 2's.

**Tests (spec §3–§6):**
- the labelled text has no fact;
- the `buildDecideUser` golden has the fact first;
- the precedent search sees the plain text;
- a reopened loop releases the item and does not park it;
- `Owner`/`owner` is accepted; `Yes`/`yes` + `YES` is refused; multi-question `Q1: owner` →
  `Owner`, parked with `reasonGoalLeavesToOwner`;
- `finishParked` on the last attempt tells and records;
- "behavior\ncontract" across two fields → false; "behavior contract" in one field → true;
- the new line text;
- several benches' goals.

**Guards to run:**
- `go test ./internal/watchman ./internal/watchmanact`;
- `TestWATCHMAN01_TwinDecidesContractChange` must stay green with no assertion weakened.

## Task 4 — Docs and inventory (spec "Docs and inventory")

**Depends on:** Tasks 1–3 (it describes what landed).

**Files:**
- `docs/inventory/watchman.md`: a changelog line, additive, no guard relaxed, naming the session-374
  test as supporting.
- `docs/inventory/workbench.md`: the merge paragraph gains the goal.
- `docs/features/watchman.md`: the stall watch, the v1 limits on a bench merge, the Goal section.
- `docs/features/README.md`: the summary, if it names the merge or stall behaviour.
- `docs/guide/features/watchman-finish.md`: one sentence (8 KB cap, `go test ./docs/guide`).

**Guards to run:** `go test ./docs/guide`.

## Gate

After every task is merged, the gate runs on the umbrella: every job in `.github/workflows/*.yml`
run locally (`make test`, `make test-swift`, `make lint-all`, `scripts/leak-check.sh`,
`go test ./docs/guide`, and the rest). Then the final debate review, then one PR into main, merged on
green CI and converged review.
