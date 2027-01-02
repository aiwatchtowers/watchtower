# Watchman — sub-sessions of a handed session

A sub-session (helper) that a handed session starts is covered by its parent's hand-over: Watchman answers for it too, and one Take back releases the whole chain. Part of [watchman.md](watchman.md); the arming rows are in [watchman-arming.md](watchman-arming.md), the merges in [watchman-merge.md](watchman-merge.md). A sub-session keeps its own terminal and Workchat ([watchman-view.md](watchman-view.md)); what the owner writes there counts ([watchman-owner-lines.md](watchman-owner-lines.md)).

Spec: `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §4.3a.

## Who is covered

- **A helper takes the parent's target.** `start_session` from a session on or under an armed target, without `target_id`, binds the sub-session to that target and marks it inherited (`target_inherited = 1`). `db.BindArmedChildren` does the same once for a live sub-session without a target. A helper with an inherited target has no leaves of its own: finishing and merging them is the parent's. It leaves nothing on the board.
- **In its own right.** A live agent session has its own arming row, or an armed target stands over its own target.
- **Covered.** That holds, or its parent (`parent_session_id`) is covered and both are in one workbench, at any depth. Nothing is stored: every read walks down from the sessions covered in their own right (`coveredCTE` in `internal/db/watchman_arming.go`; one SQL statement with `UNION`, so a loop of parents ends).
- The walk passes through a finished parent. It stops at another workbench, a shell, an agent kind without a guard and a session being deleted.
- **Which row decides**: its own, then the oldest armed target over its own target, then the row that covers its parent. `armed_at`, `armed_by` and the instructions come from that row; the sub-session's own instruction goes after them.
- **The covering session** (`WatchmanSessionArming.SessionID`) is the nearest one above that is covered in its own right. The texts name it, because Take back works there.

## Two reads, two kinds of authority

| | Reads | What it covers |
|---|---|---|
| For the session: follows the parent | `WatchmanSessionArmed`, `WatchmanItemCovered` | asks, reviews, permission requests, the lease, the guard hook, `pre-push`, the plugin watch, the held first prompt, the Stop guard, the finish gate, the brief line, instructions, stall pings, lines, the keep-awake; a check-in's `message_session`, `watchman_agent_line`, `answer_ask` |
| On a branch, a target or a session's life: needs its own right | `WatchmanSessionOwnArmed`, `WatchmanItemArmed`, `WatchmanStartArmed` | merges, automatic starts and restarts, relevance and closing, binding to the parent's target, the counts of a goal and of the start caps; a check-in's `restart_session`, `stop_session`, `close_session` |

So for a session covered only through its parent:

- An **Approve** queues no merge: the parent takes the branch. With the parent gone, the owner gets one card (`internal/db/watchman_left_branch.go`).
- A handover ask is parked for the owner before any model call.
- After the stall pings the item is parked, not restarted.
- A check-in lists it under its covering session as "through its parent: message and answer only".

**Permission requests** are decided by the same rules and limits, on the sub-session's own folders. It gets no right to its parent's worktree. A helper meets its main session's checks: the hard limits, the third finish gate, the Stop guard, and no start of an agent nothing checks.

**The start.** `sessionstart` writes the sidecar and puts the git hooks in the folder of a covered session before the agent is launched (`guardCovered` → `watchmanact.GuardFolder`, at most 15 s). A failure is logged and the start goes on: the guard hook reads the database, and the next upkeep repairs the rest.

## Take back and Undo

- **One Take back releases the chain.** Take back of a session or target, `watchman disarm --session|--target` and a reached goal also remove, in the same transaction, the own rows of the sessions that were replaced (`internal/db/watchman_replaced.go`), and with them their sub-sessions.
- Two links are walked together: `watchman_starts.replaces_session_id` (a stall restart, and the claim of a check-in's restart) and `watchman_arming.replaced_by_session_id` (a check-in's restart). Only `HandOverCheckinRestart` writes the second, on the copy the old session keeps and on the rows of the sessions that one had replaced.
- That copy is kept, by the restart and by the prune, while a live sub-session or an approved branch whose note names the old session needs it (`heldThroughMarkSQL`, one text for both).
- The answer names them: `released` in `disarm --json`, "Released with it: session 12" in the CLI, on the Mac and in the phone's `warning`.
- **Undo is the mirror.** `watchman_takebacks.replaced` (a JSON array of `session_id`, `armed_by`, `replaced_by_session_id`; written only by `SaveWatchmanTakebackTx`) holds the removed rows, and the session's own link as an entry that names itself. Undo puts back those that still have a reason by the prune's rule, with their links. One handed over again meanwhile stays as it is. It answers `restored`: "Back with Watchman too: session 12".
- **Take back of the sub-session alone is refused** (`watchmangoal.CoveredError{Session}`, hub code `through_target`): the text names the covering session. One with its own row too loses that row and stays covered, and the answer says so.

## Writers and races

`watchman_arming` is inserted by the hand-over, Undo, an instruction that arms and `arm` (an existing row stays); deleted by Take back, `disarm`, a reached goal and the upkeep's prune; moved by `HandOverCheckinRestart`. SQLite orders the transactions and the last commit wins.

- **A sub-session started, or its ask queued, around a Take back**: not covered after the commit. The lease checks again, so the queued item is not taken up.
- **A check-in's restart against Take back of the old session**: Take back first leaves no row to move and nobody covered. Restart first gives the new session the hand-over, and one Take back of it releases all.
- **Undo against a newer Take back**: refused as stale. Undo and the prune use one rule, so neither undoes the other.
- **The prune against a starting sub-session**: the row there first keeps its parent's; a parent pruned first leaves the sub-session with the owner.
- **The sidecar** has one writer, `RefreshSidecar` (called by the CLI, the hub, the upkeep and a covered start), under a file lock from the read to the rename. `pre-push` reads only the sidecar, so after a Take back it may refuse until the file is written again.
- `terminal_sessions.parent_session_id` is written once, by `CreateTerminalSessionTx`. Only the foreign key changes it, to NULL, when the parent's row is deleted, which releases the sub-session.
- `target_id` may change. Moved outside the handed-over work, a sub-session stays covered through its parent, without the merge: the Approve reads the right in its own transaction.

## An approved branch that waits for the parent

It is a note on the sub-session's review item ("the merge waits for session #10 held by session #3 on target #5 …").

**Writers of the note**

- The start of a review (`NoteHeldReview`) writes it without a branch. So an Approve still knows whose the branch was when the parent went while the twin decided. A deleted parent then gives the card, a Take back does not.
- The Approve (`approveRound`) puts it with the branch.
- The twin's pass (`releaseHelperMerges`) renews it, queues the merge once the sub-session has its own right, or ends it with the one card (`ParkLeftBranch`) when no live parent or replacement is left.
- A Take back (`ReleaseHeldMergesTx`) removes the hold.

The card and the end of the note are one transaction. The pass reads the note, not the cover, so a parent deleted from the list still gives the card, also after a crash. A parent's merge, the sub-session's own hand-over and a Take back each win over the card.

**The prune** keeps the row a note names and only reads the note, so a running review never loses it. The note of a review being decided counts only while its lease runs (`helperMergeHoldsSQL`): if Watchman died in the middle and the sub-session finished, nobody takes that review again.

**A review that ends after its lease** (the Mac slept) and finds the row gone:

- It approves nothing when the prune may have dropped the row: the round stays open.
- The prune cannot have dropped it while the handed session is still at work, or finished with the reviewed sub-session live directly under it and covered through it all that time. Then the row went by a Take back or a reached goal, and the approval stands (`coverDropped`, WATCHMAN-04).
- When another decider took the item after the lease, its answer counts and the late one is rolled back.

`ListWatchmanArming` leaves out the row of every session that is deleted or being deleted, so no list, status or keep-awake counts it. An armed target deleted together with the parent reads as a Take back: no card.

## Limits

- **A late approval can leave a branch unmerged with no card.** `coverDropped` reads the sessions as they are at the approval, and the upkeep pruned by what they were then. Past the lease, the upkeep can drop the row of a parent that is finished or being deleted at that moment, when nothing else keeps it. If by the approval that parent is listed and unfinished again, or finished with the sub-session its live direct child, the missing row reads as a Take back that did not happen. The round is approved with no cover named.
- Such a branch can still be merged by the session directly above, if it is listed, unfinished and merges it itself, or by Watchman when the sub-session, its target or a target above is handed over (`QueueLeftHelperMerge`).
- A sub-session cannot be released alone; take the parent back.
- A finished parent is taken back on the Mac only: the menu of its Watchman button, or `watchtower watchman disarm --session N` (the target's panel when a target covers it). The iPhone does not show finished sessions. A parent Watchman restarted has no such limit.
- Undo refuses a finished session. Take back of a target, `disarm --all` and a reached goal have no Undo.
- `HandOver` and its guard-hook warnings check the session handed over, not the plugins or git hooks of sub-sessions already running. Only the warning is missing: the guard hook reads the database, so it protects them at once.
- A parent deleted together with the armed target that covered it leaves no trace of the hand-over, so a branch approved before that gets no card.
