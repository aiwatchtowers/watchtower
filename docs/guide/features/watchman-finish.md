# Watchman finishes the target
What Watchman does by itself on a session or target you handed to it, from an approved review to a finished target, and what it leaves to you. The basics are on [Watchman](watchman.md).

## Why use it
Handing a target over used to stop at the approved review: you still merged every pull request and started every next task. Now Watchman carries the work to the end and stops where only you can decide.

## How it works
### Merging an approved pull request
<!-- learn
id: watchman-merges
title: Let Watchman merge approved work
text: Hand a session or target to Watchman; after its approval and green checks it merges the pull request itself.
area: development
level: power
kind: feature
since: next
-->

After Watchman approves a session's review, it merges that session's pull request itself, but only when the branch is exactly what it reviewed, the checks are green and nobody pushed since. A commit pushed after the approval cancels that merge; the new head needs a fresh review, which Watchman does not start by itself. The agent never merges the pull request itself.

A task branch under an umbrella branch is still merged into the umbrella by the agent, locally, and the umbrella is pushed. Watchman only checks that it is there, and after 30 minutes asks the agent to do it. The umbrella goes into main only after Watchman approved its current head; if it did not, Watchman starts a session to review it.

### When it asks the agent to fix
A conflict, red checks or a branch missing from its umbrella is sent to the session as a fix request. Watchman waits up to 6 hours for the fix, asks at most 3 times per branch, and with no live session it starts a fix session when the target is handed over. If only the session was handed over and it has ended, the request waits for you. After the third request it keeps waiting for the agent; a further fix needed after that parks for you.

### Tasks main already covers
Watchman checks a task against what landed on main when a task moves to in progress under a handed-over target, when Watchman starts a session, after a merge and before merging (and once at startup). A session handed over alone checks no other tasks. This needs background AI and costs tokens: at most 10 checks per pass. It closes a task only when it can name a commit that did the work; the card shows the reason and **Undo**, which reopens the task. A task you reopened or closed yourself is never checked again.

If a task looks obsolete, or you put it back to todo or dismissed it after the review, its merge waits for you instead.

### Starting the next task
For the outermost handed target, Watchman starts the next open task when nothing runs on the target. It starts at most 10 sessions per target per day, one at a time, and retries a failed start after 10 minutes, three times. When the last task is merged, the journal says **Target #N finished**.

A stopped agent that does not react to 3 nudges is restarted once in the same worktree, with the recent conversation; if that fails it waits for you.

## Using it
1. Hand a session or target to Watchman. It reviews, merges and starts tasks as above; pushes to main, tags, releases and TestFlight stay yours.
2. Read **Inbox → Watchman**: merges, closed tasks (with **Undo**) and finished targets are cards of their own.
3. Press **Take back** at any time. If a handed-over target also covers the session, take that back too, or Watchman keeps merging and starting.

## When it's empty or wrong
- A pull request was not merged: the card under **WAITING FOR YOU** says why (closed pull request, red checks, no checks reported after 30 minutes, a pending check or a draft for 24 hours).
- A **Cap** card: 10 starts a day were used; a start failure card names the failure. Start the session yourself or wait a day.
- A pull request you merge by hand in the workbench's home repository is learned as yours; a local merge with no PR and one Watchman made are not.
- A finished target you hand over again does not go to main a second time.

## Related
- [Watchman](watchman.md)
- [Targets](targets.md)

For developers: docs/features/watchman.md
