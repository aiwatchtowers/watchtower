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

After Watchman approves a session's review, it merges that session's pull request itself, but only when the branch is exactly what it reviewed, the checks are green and nobody pushed since. A pushed commit after the approval stops the merge and Watchman reviews again. The agent never merges the pull request itself.

A task branch under an umbrella branch is checked for being merged into the umbrella, with no pull request. The umbrella goes into main only after Watchman approved its current head; if it did not, Watchman starts a session to review it.

### When it asks the agent to fix
A conflict, red checks or a branch missing from its umbrella is sent to the session as a fix request. Watchman waits up to 6 hours for the fix, asks at most 3 times per branch, and with no live session it starts a fix session. After that it waits for you.

### Tasks main already covers
Every minute Watchman compares open tasks of a handed target with what landed on main (this needs background AI, and costs tokens: at most 10 checks per pass). It closes a task only when it can name a commit that did the work; the card shows the reason and **Undo**, which reopens the task. A task you reopened or closed yourself is never checked again.

If a task looks obsolete or you changed it after the review, its merge waits for you instead.

### Starting the next task
For the outermost handed target, Watchman starts the next open task when nothing runs on the target. It starts at most 10 sessions per target per day, one at a time, and retries a failed start after 10 minutes, three times. When the last task is merged, the journal says **Target #N finished**.

A stopped agent that does not react to 3 nudges is restarted once in the same worktree, with the recent conversation; if that fails it waits for you.

## Using it
1. Hand a session or target to Watchman and approve nothing yourself.
2. Read **Inbox → Watchman**: merges, closed tasks (with **Undo**) and finished targets are cards of their own.
3. Press **Take back** at any time. Nothing new starts, merges or closes after it.

## When it's empty or wrong
- A pull request was not merged: the card under **WAITING FOR YOU** says why (closed pull request, red or missing checks, a pending check or a draft for 24 hours).
- A **Cap** card: 10 starts a day were used; a start failure card names the failure. Start the session yourself or wait a day.
- A merge you do by hand is never learned by Watchman, and neither is one it made.
- A finished target you hand over again does not go to main a second time.

## Related
- [Watchman](watchman.md)
- [Targets](targets.md)

For developers: docs/features/watchman.md
