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
`db.WatchmanHeldHandoverOpenAsks(ctx, sessionID) (WatchmanHeldAsks, error)`, one statement that
counts the session's open asks (outside the spec review's author loop, as `sessionstate.Load`
does) and, among them, the held ones, so the held counts always belong to the open counts beside
them:

```sql
SELECT COUNT(*), SUM(a.kind = 'question'),
       SUM(<held>), SUM(a.kind = 'question' AND <held>)
FROM owner_asks a
WHERE a.session_id = ? AND a.status = 'open' AND NOT <in the spec review's author loop>
-- <held>: EXISTS (SELECT 1 FROM watchman_items i
--   WHERE i.ref_kind = 'ask' AND i.ref_id = a.id AND i.session_id = a.session_id
--     AND i.kind = 'handover' AND i.state IN ('queued','deciding')
--     AND i.error = <WatchmanHandoverHeld>)
```

The subtraction applies only to a row whose own counts match the query's. The same adjustment is
handed to `Answerer.SubmitLineNow` (its `adjust` parameter), so the re-reads before the paste and
before the Return resolve the session as the tick did.

`watchmanAskWaitsSQL` (`internal/db/watchman_items.go`) is the separate predicate for whether a held
handover's ask still waits for the finish: the ask `open`, or `answered`/`delivered` with a done
`answered` non-handover twin item of that ask. `watchmanNotHeld` and the restart's
`moveHeldHandoversTx` use it.

A session with no other open ask then resolves `stopped` when its hook says `waiting`. From there it
goes through the existing path: `WatchmanSessionItemsPending`, which still counts a finish review that
is queued or deciding, then `StallAfter`, then `StallPing`. The ping already says
"Done → finish_session". The agent calls it, the finish check passes (the review is parked or
approved), the handover is released, and the twin decides it.

Only the stall watch changes. The Desktop and `list_sessions` still show the session as waiting for
you, because the card is real.

**What the twin may do after the ping.** Passing the finish check releases the handover. It does not
approve the parked finish review. The twin then decides the handover ask with its usual options
(continue in a new session, park for the morning, accept as done). Nothing on that path merges:

- the merge step runs only after the twin's own Approve of the session's newest round
  (`roundStillApproved`, WATCHMAN-01);
- a parked round is not approved, so the PR stays open until the owner approves the parked review.

So the session-374 shape ends with the handover decided and the PR waiting for the owner's Approve.
It does not end with a merge.

**Test** (`twin_test.go`, session-374 end to end): a held handover with an open ask, a parked finish
review and a missed park line. The steps are: the stall ping, then `finish_session` passes, then the
handover is decided. The checks:
- no merge item is leased or run;
- `gh pr merge` is never called (fake);
- the parked review stays parked.

**Failure modes:**
- **The read fails:** log it once per failing streak (the session memo, like `hostFailing`) and go on
  as if no handover were held. The tick behaves exactly as before this change: the session reads as
  `waiting_for_you` and is not pinged. It is never silent to the owner, because the open handover ask
  is itself the owner's card under Waiting for you. A failing read only loses the extra ping, not the
  owner's sight of the session.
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
- If A has one too, nothing is lost. A's row becomes A's text, then a blank line, then
  `From workbench <B's name>:`, then B's text. Both parts are the owner's own words, labelled; he sees
  them in A's Goal field and can edit them. B's row is deleted.
- If that combined text is over the goal limit (2000 characters, the limit `SetWatchmanInstruction`
  and the Goal field enforce), the merge is refused before anything is written, with the error
  `goal_too_long`: "The Watchman goals of A and B together are longer than 2000 characters — shorten
  one of them, then merge". Nothing is truncated. The merge step writes the row directly
  (`UPDATE … SET text = ?, updated_at = <now>`) only after this check.

The `goal_too_long` check runs inside the merge transaction, before the first write. The
Desktop's merge offer shows the CLI's error like its other refusals (`sessions_running`).

`MergeReport` gains `GoalMerged string`: `moved`, `appended`, or empty when B had no goal.
`cmd/workbench merge` prints one line for it.

**Failure modes:**
- **The step fails:** the merge is all or nothing (`TestMergeIsAllOrNothing`).
- **Restart mid-merge:** nothing is written until COMMIT.

**Writers:**
- `watchman instruct --workbench`, `SetWatchmanInstruction`, and the Desktop Goal Save (Swift, GRDB
  upsert on the same row).
- `PruneWatchmanInstructions`.

**Who wins:**
- The merge transaction holds the write lock (`BEGIN IMMEDIATE`). A Save of B's goal that runs before
  it commits is merged.
- A Save that runs after the merge is refused instead of being lost:
  - the Desktop's upsert writes only `WHERE EXISTS (SELECT 1 FROM projects WHERE id = ?)`;
  - `watchman instruct --workbench` checks the same thing in its transaction;
  - a write of zero rows shows "This workbench was merged or deleted — the goal was not saved", and
    the draft text stays in the field so the owner can copy it.
- A Save of A's goal started from a draft opened before the merge does not overwrite the appended
  text. The Desktop's Save is a compare-and-set on the **text** it loaded, not on `updated_at`, which
  has whole-second precision and would miss a write in the same second as the load:
  - the row is written only `WHERE scope='workbench' AND ref_id=? AND text = <loaded text>`;
  - when it loaded no goal, the row is inserted only while there is still none
    (`INSERT … SELECT … WHERE NOT EXISTS`);
  - otherwise the Save writes nothing and shows "The goal changed since you opened it (a workbench
    merge or another save)", with a Reload button that loads the saved goal;
  - the typed text stays in the field.

  `watchman instruct` keeps last-writer-wins (an explicit CLI write).

  **The three writers of one goal row, and who wins:**
  - The Go merge (`moveWatchmanGoal`: re-key, or `UPDATE text, updated_at`) always changes the text
    when it touches A's row: appending always adds the label and B's text.
  - The Go CLI (`SetWatchmanInstruction`, last-writer-wins).
  - The Swift Save (compare-and-set on the loaded text).

  A Save loses to any write that changed the text after its load, whatever the clock says. A write
  that left the text equal changes nothing the draft would overwrite. All three take the write lock
  (`BEGIN IMMEDIATE` in Go, a GRDB write in Swift), so the compare and the write are one step.
- Both refusals show in a `WriteErrorBanner` above the field (style guide), as in the mockup
  `docs/design/mockups/watchman-goal/goal-section.html`, section "Save refused".
- The Desktop editor of B closes with B, since the bench is gone from the list.

**Tests (`internal/workbenchfolders/merge_test.go`):**
- B's goal moves to A when A has none.
- When both have one, A's row holds A's text, the `From workbench <B>:` label and B's text, with
  `GoalMerged == "appended"`, and B's row is gone.
- B moves into an A with no goal: `GoalMerged == "moved"`.
- The combined text is over 2000 characters: the merge is refused with `goal_too_long`, and nothing
  moves (targets, folders and both goals are as before).
- Neither has a goal: no row.
- Swift (`Tests/Core`): a Save for a deleted workbench writes nothing and returns the "merged or
  deleted" error.
- Swift: a Save whose loaded text is stale (the row's text was rewritten after the load, also within
  the same second) writes nothing and returns the "changed since you opened it" error. A Save whose
  loaded text is current writes. A Save that loaded no goal while one was inserted meanwhile writes
  nothing.
- Go: `watchman instruct --workbench` on a missing bench is refused.
- `TestMergeCoversEveryWorkbenchKeyedTable` stays green. `watchman_instructions` has no
  `workbench_id` column, so it is not in the table list; the step is named in a comment there.

### §3 The contract fact stays out of the categoriser and the precedent search

`watchman.Item` gains `Fact string`. `job.decide` sets `it.Fact = fact` and leaves `Situation` as the
plain situation, without the fact. The other places that read it:
- **`LiveDecide`:** labels `Situation` alone.
- **`watchman.Decide`:** searches precedents on `Situation` alone.
- **`buildDecideUser`:** writes `situation: Fact + "\n\n" + Situation` when `Fact != ""`. The model sees
  what it sees today, so the `watchman.decide` prompt is unchanged and no version bump is needed.
- **`Contract`:** stays as it is and is set together with `Fact`. Its readers in `LiveDecide` do not
  change.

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

## Docs and inventory

No inventory contract changes or weakens; every guard above keeps its assertions. One changelog line
goes to `docs/inventory/watchman.md`: additive, no guard relaxed. It says:
- the stall watch no longer reads a held handover's open ask as the owner's wait;
- a bench merge carries the project goal;
- WATCHMAN-01's merge gate is unchanged, and the session-374 test is a supporting guard.

The workbench.md merge paragraph (PROJ-24 area, "A merge moves the other bench's folders…") gains
"and its Watchman goal (moved, or appended under A's)".

`docs/features/watchman.md` is updated:
- the stall-watch section (held handover);
- the v1 limits line on a bench merge (precedents dedupe, cursors drop, the goal now moves);
- the Goal section (a merged bench's goal).

`docs/guide/features/watchman-finish.md` gains one sentence on the merge.

## Decisions

- **Fix #2727 now, in this session:** owner, ask #2217 ("Делай сейчас").
- **§1 pings the agent instead of releasing the held handover to the twin before `finish_session`:**
  agent. Releasing it would let the twin continue a session that has not passed its finish check. The
  ping uses the existing path and the existing text.
- **§2 a merge keeps both goals:** agent. B's goal is appended under A's with a `From workbench B:`
  label, and moved when A has none. Dropping it would lose the owner's text (round-1 review).
- **§2 a goal Save for a bench that no longer exists is refused with a message, not written and
  pruned:** agent.
- **§2 a merge whose goals together exceed 2000 characters is refused, never truncated:** agent.
- **§2 the Desktop Goal Save is compare-and-set on the loaded text, and the CLI stays
  last-writer-wins:** agent. A stale draft must not overwrite a merged goal, and `updated_at` has
  whole seconds (round-3 review).
- **§1 a failed held-handover read falls back to today's behaviour (no ping), logged once:** agent.
  The open ask is the owner's card, so nothing is silent.
- **§1 the session-374 path never merges:** agent. The merge step keeps needing the twin's own Approve
  (WATCHMAN-01). This is stated and tested.
- **§3 `Item.Contract` is kept and `Fact` is added beside it:** agent. No refactor beyond the target.
- **§4 a park that finds the author loop reopened releases the item and decides it again at the
  loop's end:** agent. This is the same as `lostRace` for an answer. A failed read still parks
  (fail closed).
- **§5(a) the twin's choice is matched case-insensitively when exactly one option folds equal to it,
  and stored in the option's spelling:** agent. Today the same choice fails every attempt and parks.
  Two fold-equal options stay a bad reply.
- **§3 the model input keeps its content, so there is no prompt version bump:** agent. For asks it is
  byte-identical. For `review_code` the fact moves from after the first line ("A coding session
  finished…") to the top of the situation (`ModelSituation` = Fact, a blank line, Situation): the same
  content, kept first so the clip can never drop it; the template is unchanged, so the version stays
  (ruled in the final review of #2727).
- **§5(b) reword the line instead of locking:** agent. The window cannot be closed across a terminal
  write.
- **One PR into main, through the umbrella branch `feature/2727-watchman-held-handover` with
  per-task lanes merged locally:** agent (the plan has four tasks, the owner's procedure on #2727). The owner's
  rule for merging a PR on green CI and converged review applies (`merge-own-prs`, owner procedure on
  #2727).
