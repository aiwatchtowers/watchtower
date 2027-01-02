# Watchman — reviews the twin does

The twin reviews two things in a handed session: a spec or plan that the agent files for review (`review_doc`), and the session's diff at its finish (`review_code`). Part of [watchman.md](watchman.md); the worker is in [watchman-twin.md](watchman-twin.md), the merge after an Approve in [watchman-merge.md](watchman-merge.md). Contracts WATCHMAN-01, 02, 04, 09 in [docs/inventory/watchman.md](../inventory/watchman.md), PROJ-14 in [docs/inventory/workbench.md](../inventory/workbench.md).

Specs: `docs/superpowers/specs/2026-12-08-watchman-reaches-the-goal-design.md` §§1, 3; `docs/superpowers/specs/2026-12-10-watchman-checkpoints-design.md` §3.

## Document reviews

1. **Questions first.** A verdict-optional review (`asks.VerdictOptional`: it has questions, and its `doc_type` is not design, spec or plan) parks with `the decision's context is in a document the twin does not read`. A design, spec or plan review with questions parks with `the review's questions are the owner's`, because the twin writes only a verdict. While the spec review is busy the item is released every 30 s (`ReleaseBackoff`) and parks when the author loop ends.
2. **The spec review must be done.** While it is `queued` or `running`, or its author loop is open, the item waits 1 min and gets its attempt back (`DeferWatchmanItem`).
3. **Never decided unreviewed.** `ask_owner` commits the ask before it queues the review, so a spec or plan may have no `spec_reviews` row. It waits 2 min after filing (`reviewQueueGrace`), then parks with `the document's review was never queued — the owner reviews it`. The park's transaction reads `spec_reviews` again; a review queued meanwhile puts the item back. A design has no reviewer and is decided.
4. **Does the owner approve this type?** See the next section.
5. The model gets the findings (`specreview.MarkableFindings`) and returns `approve` or `changes` with `marks` (`key`, `state` ok/comment/not_useful, `body`). Go drops unknown keys and states. The verdict and its marks (`specreview.AnswerMarks`) are written in the answer's own transaction. An answer that loses to a reopened author loop is released; it is not `owner_first`.

### Reviews the project leaves to the owner

WATCHMAN-09, `twin_review_owner.go`. The setting of the document's type (`review_design`, `review_spec`, `review_plan`) is read through `db.WatchmanEffectiveSettings`. An empty `doc_type` is taken from the path (`specreview.ClassifyDoc`); `other` has no setting.

- `me` parks the item with `the owner approves designs on this project` (specs, plans), with no model call. The ask stays open and the session is told.
- The setting is read again after the label call, and once more in the answer's transaction (`reviewIsOwnersError`). A switch during the model call parks the item; the decision is kept in the journal.
- On a project still learning such a review is leased and parked all the same (`Twin.ownersReview`). One switched back to `watchman` between the lease and the decision waits, its attempt given back.
- An ask or setting the lease filter cannot read leaves the item queued. Later a failed read is a failed attempt.
- A parked review stays the owner's when the project switches back.

## Diff reviews

`finish_session` queues the item, keyed `('session', S)` before any sent round, then `('round', <last sent>)`.

- The place comes from `LiveReviewPlace` over `tools.SnapshotReviewSession`, the same snapshot the finish gate reads, so both agree on the tree and on an empty diff. No changes: the item is dropped.
- The twin reuses an open round without comments (its own from before a restart, or the owner's untouched one) or creates one. An open round with the owner's comments parks; the owner commenting while the twin decides makes the item wait.
- The model reads the summary, the goal's criteria not met yet, the reviewer's cached overview and the diff stat.
- Before the decision and again before an Approve, the review reads what the owner wrote in every session whose work the branch carries, and can be left to the owner for it: "Before a merge" in [watchman-owner-lines.md](watchman-owner-lines.md). The Approve's transaction stores what was read.
- **`changes`** writes one design comment (no path) with the rationale, and sends the round and finishes the item in one transaction. The `review send` line goes into the session.
- **`approve`** approves the round and queues its merge item in one transaction (`ApproveReviewRoundTx`, `QueueWatchmanMergeTx`), so a crash leaves both or neither. A pull request into the default branch is approved like any other: the merge step gates it.
- A helper that works on its parent's branch queues no merge while the parent works. The mark keeps the merge owed until the parent lands the branch or goes (`releaseHelperMerges`).

### What parks an Approve

| Reason | When |
|---|---|
| `the diff is too large to check for protected changes — the owner reviews it` | a cut diff, a binary file, or a file whose changes are not shown (`-diff`) |
| `the PR base could not be read — the owner decides the merge target` | `gh` failed or gave no default branch within 30 s. No pull request yet is not a park |
| `the review round has no head — the owner merges it` | nothing to merge against |
| `the reviewed tree has uncommitted changes — the owner merges it` | the head is not what was reviewed |

After 3 rounds asking for changes without an Approve (`MaxTwinRounds`) the next review parks. A handoff to the owner parks with `the twin says this review needs the owner`.

### When the diff moves

The place is read again after the decision and before every send, Approve or park, and the round again in the transaction. New commits, a Refresh, a repoint or a branch switch put the item back for 1 min. The attempt is given back and the move is counted in `moves`, apart from `attempts`. The 3rd move parks with `the changes kept moving while Watchman reviewed — the owner reviews them`. Every put-back adds the attempt's cost to `cost_usd`. The finish refusal tells the agent that commits made during the review restart it.

### When the owner acts first

A review whose ref is no longer the session's last sent round, or whose round the owner sent or approved, closes `owner_first`. His round is then the last one, so the finish gate keys a new review. The twin never leaves a done, unparked review on the gate's current key, so it never causes the gate's "ended without an approval" refusal.

## Contracts and guard tests

A change to a behavior contract or a guard test is the twin's to decide (WATCHMAN-01). Go, never the model, detects it (`protected.go`) and adds a fact line to the item:

`This change edits a behavior contract or a guard test: <why>. CLAUDE.md asks to keep guard tests strong; approve only what serves the goal.`

**What is detected**

- **A diff** (`ProtectedChange`): a path under `docs/inventory/`, or a hunk (header, added, removed or context line) that declares `func Test<Module>NN_…` or `func test<Module>NN_…`. Also any edit of a changed test file (`*_test.go`, `*Tests.swift`, `Tests/**/*.swift`) that declares a guard test at the round's tree or base, or that cannot be read (`GuardEdit`).
- **A document** (`ProtectedDoc`, the whole snapshot): a `docs/inventory` path, a guard-test name, or a line naming a contract id or a family wildcard (`REVIEW-0x`). Ids count in any case; their prefixes come from the inventory's `## <ID> —` headings; `PROJ-12/21` is two ids.
- **The exception** for a document line: it names exactly one id, is a single clause, and says there is no change (`unchanged`, `no change`, `does not change`, `untouched`, `stays as is`, …). `singleClause` lists the punctuation and words that break a clause.
- **An ask**: `ProtectedDoc` over its raw fields, one per line (title, summary, changes, questions, option labels and descriptions, focus). Then `watchman.MentionsContract` (the inventory or guard tests in words). When the session's folder or inventory cannot be read, only `MentionsContract` runs.
- The inventory read is that of the review ask's own folder (`doc_folder_id`, the home folder when it has none). One that cannot be read, or has files but no ids, gives `This change may edit a behavior contract (inventory unreadable)…`, never a park. An ask never gets this line.

**What the line does**

- It leads the situation the model reads (`Item.Fact`), so clipping never drops it. The label call and the precedent search never see it.
- The item gets one more choice, `owner` (`withOwner`): a review has `approve`/`changes`/`owner`, a single-question ask its options plus `owner`, a free-text ask the exact reply `owner`. A handover keeps its options.
- The model picks `owner` only when the project's, target's or session's instruction keeps such changes for the owner. `LiveDecide` never decides such an item (`Item.Contract`) without reading those instructions: a failed read fails the attempt.
- `owner`, trimmed and in any case, parks with `the goal leaves this to the owner` before any mapping. An agent's own option labelled `owner` collides with it and parks too.
- A PR the twin approved merges on green CI even when it edits a contract.

## A park is told

A parked `review_code` or `review_doc` item puts one line into its session (`tellReviewPark`), whatever the reason:

- code: `Watchman: the review of your changes waits for the owner (<reason>). finish_session passes now — …`. The finish gate passes a parked review.
- document: `Watchman: the review of ask #N waits for the owner (<reason>). Keep working on what does not depend on it.` The ask stays open.

`Answerer.DeliverLineOnce` applies the PROJ-12 gates, but a line the session cannot take now is dropped, not typed later when it is stale. The result goes to the item's `delivery`. A lost line is logged and never tried again; the stall watch is the backstop ([watchman-stall.md](watchman-stall.md)). A session that already called `finish_session` is told nothing. An ask's park needs no line: its answer reaches the agent.

The park loses to the owner and tells nothing when, in its own transaction (`parkStillOwnTx`, on every park path), the ask is no longer open or the review's key is no longer the last sent round.

## Writers

- `review_rounds`, `review_comments`: the owner (Desktop, `workbench review send|approve`) and the twin (`SendReviewRoundTx`, `ApproveReviewRoundTx`, with the item's finish in one transaction). The round's open-state guard decides who wins.
- `spec_review_marks`: the Desktop for an answer at the Mac; the twin only inside its winning answer transaction.

## Limits

- Precedents learned from reviews with questions before those were marked as parked keep an unparked `review_doc` mapping. Nothing relearns them, so the backtest may score them until they leave its newest-30 window.

## Code and tests

`internal/watchmanact/twin_review.go`, `twin_review_owner.go`, `protected.go`, `twin_ask.go`. `TestBacktestSkipsAVerdictOptionalReview`, `TestTwinReleasesASpecReviewWithQuestionsWhileItsLoopRuns`; the rest are in the inventory.
