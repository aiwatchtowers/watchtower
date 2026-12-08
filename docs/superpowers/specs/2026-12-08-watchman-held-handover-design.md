# Watchman: no held handover stands still, and the #2705 tails

**Target:** #2727 (under #2705). **Follows:** `2026-12-08-watchman-reaches-the-goal-design.md` (PR #1202).

## Problem

PR #1202 made a held handover (a `finish_session` handover waiting for its finish check) stop muting
the stall watch. One case is still open. When the handover's ask is **open**, the session reads as
`waiting_for_you` (`sessionstate.resolveOwn`: `OpenAsks > 0`). Then `checkStall` returns before it ever
reaches `WatchmanSessionItemsPending`. If the agent missed the park line ("finish_session passes now")
from `tellReviewPark`, which is sent once (`DeliverLineOnce`), the session waits for the owner's card
and not for the twin. In a handed session the twin should answer that ask. It never gets the chance,
because the handover stays held until `finish_session` passes again.

The final review of #2705 left more tails on the same code:

2. A workbench merge (`workbenchfolders.Merge`) does not carry the project goal
   (`watchman_instructions`, `scope='workbench'`, `ref_id` = workbench id). B's goal is pruned once B's
   project row is gone (`PruneWatchmanInstructions`).
3. The contract fact line goes into the text the light-tier label call categorises
   (`LiveDecide` → `labeler.Label{Situation: it.Situation}`) and into the precedent search. The fact is
   prepended to `Situation` in `job.decide`.
4. `decideReviewDoc` checks the spec review's author loop before deciding. A park written after the
   decision does not check it again: a loop reopened in between leaves a parked card for a review the
   loop hides.
5. Three narrow codex residuals:
   - **(a)** an agent option `Owner` with the twin's reply `owner`: `parseDecision` refuses a choice that
     is not an exact option, so the item retries and then parks on the last attempt;
   - **(b)** `finish_session` can land between `TerminalSessionFinished` and `DeliverLineOnce`, so a
     finished session gets one stale "call finish_session" line;
   - **(c)** `\s+` in the `MentionsContract` patterns matches across the newline between two ask
     fields, so two separate fields can read as one contract phrase.
6. Test gaps:
   - a multi-question `Q1: owner` choice;
   - `finishParked` on the last attempt;
   - goals of several workbenches;
   - the Save button wiring of the Goal section.

## Design

### §1 A held handover's open ask is not the owner's wait (the stall watch)

`checkStall` reads the session row and subtracts the open asks that are the asks of the session's
**held** handover items before `sessionstate.Resolve`. The asks are counted by kind, so
`OpenQuestionAsks` drops with `OpenAsks`. This uses a new query,
`db.WatchmanHeldHandoverOpenAsks(sessionID) (all, questions int, err error)`:

```sql
SELECT a.kind FROM watchman_items i
JOIN owner_asks a ON i.ref_kind = 'ask' AND a.id = i.ref_id
WHERE i.session_id = ? AND i.kind = 'handover' AND i.state IN ('queued','deciding')
  AND i.error = <WatchmanHandoverHeld> AND a.status = 'open'
```

A session with no other open ask then resolves `stopped` when its hook says `waiting`. From there it
goes through the existing path: `WatchmanSessionItemsPending`, which still counts a finish review that
is queued or deciding, then `StallAfter`, then `StallPing`. The ping already says
"Done → finish_session". The agent calls it, the finish check passes (the review is parked or
approved), the handover is released, and the twin decides it.

Only the stall watch changes. The Desktop and `list_sessions` still show the session as waiting for
you, because the card is real.

**Failure modes:**
- **The read fails:** log it and return, as on any other read failure in the tick. The count is kept
  and nothing is pinged. Next tick retries.
- **The host closes mid-tick:** there is no write before the ping. The ping row is written by the
  existing code.
- **Restart:** the query is stateless.

**Writers of the same rows:**
- The twin's lease (`deciding`) and `SettleWatchmanHandoversTx` from `finish_session` (it releases or
  settles the handover).
- The owner answering the ask (`status` leaves `open`).
- `CloseStaleWatchmanHandovers`.

**Who wins a race:**
- If the handover is released or settled between this read and the ping, the ping is one extra line.
  `SubmitLineNow` re-reads the arming, and the agent's `finish_session` is idempotent.
- If the owner answers first, the ask leaves `open`. The next tick reads the session as having no open
  ask, so the result is the same.

**Tests (`internal/watchmanact/stall_test.go`):**
- The session-374 shape: a held handover with an open question ask, the finish review done/parked,
  and the hook `waiting` past `StallAfter`. It is pinged once.
- The same shape plus an unrelated open owner question ask: not pinged (`waiting_for_you`).
- The same shape with the finish review still queued: not pinged (pending).
- The read error: no ping, count kept.

**DB tests:** the query counts only held, open, own-session handovers. A released handover, an
answered ask, or another session's handover are not counted.

### §2 A workbench merge carries the project goal

`Merge(from=B, into=A)` gains a custom step, `moveWatchmanGoal`, in the same transaction:

- If A has no goal (`scope='workbench' AND ref_id=A`), B's row is re-keyed to A.
- If A has one, A's goal wins and B's row is deleted. The reason: A is the bench the owner keeps, and
  merging two texts silently could build a goal nobody wrote.

`MergeReport` gains `GoalDropped bool` when B's goal was dropped. `cmd/workbench merge` prints one line:
"B's Watchman goal was dropped: A keeps its own".

**Failure modes:**
- **The step fails:** the merge is all or nothing (`TestMergeIsAllOrNothing`).
- **Restart mid-merge:** nothing is written until COMMIT.

**Writers:**
- `watchman instruct --workbench`, `SetWatchmanInstruction`, and the Desktop Goal Save (Swift, GRDB
  upsert on the same row).
- `PruneWatchmanInstructions`.

**Who wins:**
- The merge transaction holds the write lock (`BEGIN IMMEDIATE`). A Save of B's goal that runs before
  it commits is merged. One that runs after it writes a row for a bench that no longer exists, and the
  next prune removes it.
- The Desktop editor of B closes with B, since the bench is gone from the list.

**Tests (`internal/workbenchfolders/merge_test.go`):**
- B's goal moves to A when A has none.
- A keeps its goal and B's goes when both have one, with `GoalDropped`.
- Neither has a goal: no row.
- `TestMergeCoversEveryWorkbenchKeyedTable` stays green. `watchman_instructions` has no
  `workbench_id` column, so it is not in the table list; the step is named in a comment there.

### §3 The contract fact stays out of the categoriser and the precedent search

`watchman.Item` gains `Fact string`. `job.decide` sets `it.Fact = fact` and leaves `Situation` as the
plain situation, without the fact. The other places that read it:
- **`LiveDecide`:** labels `Situation` alone.
- **`watchman.Decide`:** searches precedents on `Situation` alone.
- **`buildDecideUser`:** writes `situation: Fact + "\n\n" + Situation` when `Fact != ""`. The model sees
  what it sees today, so the `watchman.decide` prompt is unchanged and no version bump is needed.
- **`Contract`:** now derived as `Fact != ""`. The `Contract` field is dropped, and every reader uses
  `it.Fact != ""`.

The code-review path (`twin_review.go` `reviewSituation`) builds the fact into its situation and sets
the category itself, with no label call. It moves to `Fact` too, for one rule.

**Tests:**
- `LiveDecide` with a fake labeler records the labelled text: no fact line.
- `buildDecideUser` golden: the fact line is first in `situation`.
- The precedent search is called with the plain situation (a fake `SearchWatchmanPrecedents` seam, or
  a DB test that stores a precedent matching only the plain text).

### §4 A park re-checks the author loop

`job.park` for a `review_doc` item reads the spec review again right before the park's transaction. It
uses `GetSpecReview` with the same condition as `decideReviewDoc`: `queued`, `running` or
`Loop == "author"`. If the review is in that state, the item is released (`j.release()`, decided again
once the loop ends) and not parked. If the read fails, the park still goes, since parking is fail-closed.

The race between that read and the park's commit is the one `lostRace` already settles for an answer:
the owner card would be hidden by the loop and decided again on its end. That window is accepted.

**Tests (`twin_review_test.go`):** a decision that parks (the goal leaves contracts to the owner),
with the loop set to `author` between `Decide` and the park through a fake `Decide` hook. The item is
released, not parked.

### §5 The codex residuals

- **(a) `parseDecision`:** when the choice is not an exact option, it takes the single option equal to
  it under `strings.EqualFold` after `TrimSpace` and stores that option's spelling. Two fold-equal
  options are still a bad reply. For a multi-question choice (`Q1: x; Q2: y`) the same rule holds per
  answer, in `answerFromDecision`.
  **Tests:** `Owner` vs `owner` is accepted as `Owner`; `Yes`/`yes` options with reply `YES` are
  refused; a multi-question `Q1: owner` maps to `Owner`.
- **(b) `tellReviewPark`:** the `review_code` line becomes "finish_session passes now — call it unless
  you already did, with handover_ask_id for anything left." The race costs one harmless line. No lock
  is added, since the line is typed into a terminal and cannot be part of a DB transaction.
  **Test:** the text assertion is updated.
- **(c) `MentionsContract` and the contract patterns:** `\s+` becomes `[ \t]+`, so a phrase never spans
  a newline. `factText` already joins fields with `\n`.
  **Tests:** "behavior\ncontract" across two fields → false; "behavior contract" in one field → true.

### §6 Test gaps

- `decideQuestion` with two questions and choice `Q1: owner` on a contract ask → parked with
  `reasonGoalLeavesToOwner`.
- `finishParked` on the last attempt (`attempts == max`) still calls `tellReviewPark` and records the
  delivery.
- Several workbenches' goals: `WatchmanProjectInstruction` for a session in A never reads B's goal.
  This is a DB test with two benches and two goals.
- **Goal Save wiring (Swift):** `WatchmanGoalDraft` save calls the store with the workbench id it was
  opened for, even after the selection changes. The test lives in `Tests/Core` or the existing
  WatchmanCenter tests.

## Guard tests touched

| Guard test | Effect |
|---|---|
| `TestWATCHMAN01_TwinDecidesContractChange` (`twin_review_test.go`) | Reads the contract situation. With §3 the fact moves to `Fact`; the test's assertion on what the model sees stays true, since `buildDecideUser` still puts it first. If it reads `it.Situation` directly, the read is updated to the decide input. No assertion is weakened. |
| `TestWATCHMAN01_TwinNeverDecidesHardLimit`, `TestWATCHMAN01_MergeOnlyThroughGate` | Not touched (no hard-limit or merge-gate change). |
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | §1 runs inside `checkStall`, after the arming check; the ping still goes through `SubmitLineNow`'s re-read. Stays green. |
| `TestProj09_MergeMovesEveryTargetWithItsTree`, `TestSDEC02_MergeRekeysSessionDecisions` | §2 adds a step; targets and decisions are not touched. Stays green. |
| `TestProj11_SubSessionsWorkingWhileAChildIsLive` | `sessionstate` is not changed (§1 adjusts the row in `checkStall` only). Stays green. |

## Decisions

- **Fix #2727 now, in this session:** owner, ask #2217 ("Делай сейчас").
- **§1 pings the agent instead of releasing the held handover to the twin before `finish_session`:**
  agent. Releasing it would let the twin continue a session that has not passed its finish check. The
  ping uses the existing path and the existing text.
- **§2 A's goal wins on a merge, and B's is dropped with a line in the report:** agent. A merged text is
  a goal nobody wrote.
- **§3 the model input stays byte-identical, so there is no prompt version bump:** agent.
- **§5(b) reword the line instead of locking:** agent. The window cannot be closed across a terminal
  write.
- **One PR into main with no umbrella:** agent. One target and no plan tasks across lanes. The owner's
  rule for merging a PR on green CI and converged review applies (`merge-own-prs`, owner procedure on
  #2727).
