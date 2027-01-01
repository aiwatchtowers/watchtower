# Watchman — carrying a target to the end

For an armed target Watchman starts the next task's session, closes tasks other work already did, and ends with the umbrella in the default branch. Every automatic start goes through one claim. Part of [watchman.md](watchman.md). Merges and fix requests: [watchman-merge.md](watchman-merge.md). Restarts of a stalled session: [watchman-stall.md](watchman-stall.md).

Specs: `docs/superpowers/specs/2026-12-01-watchman-autofinish-design.md`, `docs/superpowers/specs/2026-12-02-watchman-autofinish-tails-design.md`, `docs/superpowers/specs/2026-12-08-watchman-held-handover-design.md`. Everything here acts only for an armed target (WATCHMAN-04). Code: `internal/watchmanact` (`drive.go`, `starts.go`, `relevance.go`), `internal/db/watchman_starts.go`.

## The drive

Once a pass, for each outermost armed target, it starts at most one session, on the first eligible leaf in board order, with the brief `Work on target #<leaf>`.

- **Eligible**: `todo`, not held, no open ask, no unfinished session bound to it (or to a group above it, below the armed target), no start claim in the last 10 min.
- A queued or deciding merge, a fix under way or a pending handover holds its own leaf only. The target's final merge into the default branch holds every start. A parked handover holds the drive until the owner marks it done, and so does a session stopped for a silent plugin or a lost guard ([watchman-arming.md](watchman-arming.md)).
- A leaf that names a plan task waits until its plan was checked with the same intent ([watchman-blocks.md](watchman-blocks.md), "Holds from the plan").
- A leaf passed over, or one whose start fails, holds only itself: the next pass takes the next leaf.

**When every leaf is done** (looked at every 10 min at most, as it reads GitHub)

- With an umbrella: its final `merge` item when the twin approved the umbrella at the head origin has; else an umbrella session, whose own finish, review and Approve give that approval.
- Newer work approved on the umbrella after a landed final item gets a new item. The old one stays as history (`ref_id` = minus its id, its PR and call mark kept), so its PR is never merged again.
- Once the umbrella landed (with no umbrella, the last leaf's merge), it writes `Target #N finished: <PRs>` into the journal, once.
- Three failed reads, or three failed places for the umbrella session, in a row park the drive with a card.

## The start path (`starts.go`)

Every automatic start (drive, fix, restart) makes one claim in `watchman_starts`. `cause` is `drive`, `fix` or `restart`; a check-in's start is a `drive`.

**Limits**

- At most 30 automatic starts a day per armed target (`MaxStartsPerDay`), counting its sub-targets but not those armed on their own. The armed target is the nearest armed ancestor (`db.WatchmanArmedAncestor`).
- At most `parallel_sessions` live sessions per armed target. The count is every unfinished agent session on or under it, armed or not, plus claims of the last 10 min not yet made; sub-sessions are left out. A replacement (a stall restart, a check-in's restart) asks no room.
- A nested armed target counts its own subtree, so it and its armed parent may each run sessions. A next task is bounded by the outermost armed target (`StartReq.DriveRoot`).
- The owner's own `start_project_session` from the goal's chat takes no claim and no daily cap, but its sessions count as live.
- A target whose ancestry loops has no armed ancestor and gets no automatic start.

**The claim**

- It counts in its own write transaction, so two processes never both take the last place. It reads the arming, the nearest armed ancestor (`WatchmanClaimMoved`) and the hold again, so a Take back starts nothing.
- A start holds an in-process lock on its leaf and its armed target through the launch. A retry comes after 10 min at least, 3 times.
- A reached cap is a **cap** card on the armed target, one a day; a failed start is a **start-failure** card. The cap is checked again before its card is written.
- A start that cannot be confirmed reads `a session may have started; Watchman could not confirm it`.
- A start that needs a worktree and cannot get one fails with that reason. It never falls back to the shared folder; the owner's own start does, with a notice.

**Who wins: the owner's session.** When its row is there before the claim, the claim refuses. A next task, a check-in's start and the umbrella session look once more as their row is written (`db.LinkWatchmanStartTx`), also at the groups between the target and the goal: a session that took the target after the claim wins, the claim goes with no try spent. A session bound to the target after Watchman's row is there runs beside it.

## An agent nothing guards

`TwinDeps.CheckAgent` asks before the claim on every pass, with `workbench.default_agent` read afresh. A refusal (`agent_unguarded`) is no failed start: it claims nothing and spends no cap. It is about the agent the start would run:

| Start | Agent asked about | When refused |
|---|---|---|
| a task, an umbrella session, a handover's next session | the default agent | stays owed with a card; starts on the pass after the owner sets another default agent |
| a fix | the item's own session's agent (`fixAgent`) | parks. When it would run the default agent, it waits with one card and is asked again every 10 min |
| a restart | the stalled session's agent | the session is not stopped |

**Cards of a refusal**

- One open card per request; its key (target, cause, item, both agents) is in the card's `delivery`. A crash that lost it is repaired by the next pass. It is never written twice, and not again after the owner closed it. A card for a second refused agent supersedes the first.
- The next start of the request that succeeds supersedes them all in its own transaction (`db.MarkWatchmanStartMade`), so a later refusal writes a new one. So does a new request cycle of the item: queued again for a new head or after an act of the owner, or a merge given back to Watchman.
- Every pass closes the cards of fixes that ended, were left to the owner or were taken back (`db.CloseEndedWatchmanFixCards`). One the owner marked done stays closed, also across a new hand-over, until the next start that succeeds or a new request cycle.
- A start taken back during the pass (`StartReq.Wanted`) is released before any refusal or cap is written.

**The 6 h deadline of a fix** does not end that wait while the card is open and the agent is refused. The first pass that finds it guarded closes the card and counts the 6 h from then (`db.RestartWatchmanFixDeadline`). Once the owner marked the card done, it counts from the first refusal.

**The agent changes between the check and the start**: `StartSession`'s own refusal wins, and its claim is deleted in the transaction that tells the owner (`db.ParkWatchmanRefusal`). A claim left by a crash reads as a failed start: the request waits 10 min once and one slot of the day is spent; a stall restart parks as unconfirmed.

## A handover's next session that is owed

It has no `watchman_starts` row; it stays owed on its item. An agent refusal spends no try (card cause `handover`), also across a daemon restart; other failures end it after 3 tries.

**Once refused, it ends unmade** with `Next session not started: <reason>` in one transaction (`db.EndWatchmanStartIfOver`) when:

- the owner marked its card done (the item is then also marked done and does not come back under Waiting for you);
- another agent session was created on the target itself since the handover was decided (not a failed launch, a shell, one being deleted or one on a sub-target);
- the target is done, dismissed, deleted or on another workbench.

The claim reads these again. It also refuses while another handover's start on the target is under way. Except for a card marked done, the item stays under Waiting for you with its reason.

An older live session on the target does not hold it back. A deleted handover ask ends it, refused before or not.

**The hand-over of a helper** ([watchman-sub-sessions.md](watchman-sub-sessions.md)) starts its next session only once no other session works on that target, so never beside the parent or another helper. Until then it stays owed with no try spent. It ends when the target is done or dismissed. The hand-over of a session whose row was deleted is held the same way, since nothing says any more that it was no helper.

A refused start is told only while it is still owed, so a late pass writes no card.

## Relevance: is a task still needed

An open task of an armed target is checked against what landed on main, so a task other work already did is closed, not started.

- `RelevancePass` is its own loop (a 60 s tick and a wake), under the background AI consent, with at most 10 checks a pass (`RelevancePerPass`). The start path, the handover start and the merge step only enqueue, so none of them holds a lock while a check runs.
- A check reads the task, its plan text, done siblings and the last 50 main log lines; the light tier (`watchman.relevance`) judges. It **closes only with a commit from that log**: Go checks the cited hashes.
- `done_already` closes the task as `done`, `obsolete` as `dismissed` (`CloseWatchmanLeafForRelevance`, one compare-and-set transaction, the system as writer), with the commits in a comment and a journal item. The owner and the agent always win over it.
- The merge gate reads the verdicts at a fresh main head. It goes on without one after 30 min of waiting, or at once when main cannot be fetched.
- **Undo** (`watchman.undo_relevance`, `db.UndoWatchmanRelevanceTx`) gives the status back as the owner's while the close still stands. It, or the owner's override, marks the task `owner_kept`: it is never checked again.

## Limits

- A finished target armed again cannot reach main again. A target without an umbrella whose last merge parked never counts as finished.
- The drive's read-failure card and its place-failure card are each written once per target ever: after the owner clears one, a later run of the same failures writes no new card.
- Relevance sees only the last 50 main log lines, so a task done by older work is not found.
- "Never beside the parent" holds only when a helper's hand-over names the inherited target itself. One about a sub-target of it looks at that sub-target alone.
- A live but idle session on the target holds a helper's next session with no time limit, and the owner is not told.
- On a target armed in its own right only a main session counts in the last look, so a sub-session bound there between the claim and the row runs beside the started one.
- A refusal card the owner judged leaves the decided count when it is superseded.
