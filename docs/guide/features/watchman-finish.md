# Watchman finishes the target
What Watchman does by itself on a session or target you handed to it, from an approved review to a finished target, and what it leaves to you. The basics are on [Watchman](watchman.md).

## Why use it
<!-- learn: none -->
Handing a target over used to stop at the approved review: you still merged every pull request and started every next task. Now Watchman carries the work to the end and stops where only you can decide.

## How it works
<!-- learn: none -->
### The goal you give it
<!-- learn
id: watchman-setup-goal
title: Give Watchman a goal per workbench
text: Write the **Goal** in **Project setup…**, in a workbench's **…** menu; sessions you hand it follow it.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-project-goal]
changed: The goal moved from Settings to the workbench's own **Project setup**.
-->

The **Goal** in **Project setup…** (the workbench's **…** menu) says what Watchman works toward in every session you hand it in that workbench, such as "finish the ticket: green CI, merged PR". A target's or a session's instruction refines it. **Edit** opens it and **Save** keeps it ("Saved 08:52"); an empty goal clears it. If the goal changed since you opened it, **Reload** shows the saved one in place of your text; if the workbench was merged or deleted, your text stays only until the page refreshes, so copy it first. A failed save shows why and keeps your text. Merging two workbenches keeps both goals; if the joined text (with a "From workbench <name>:" line) passes 2000 characters, the merge is refused until you shorten one. Watchman reads at most 2000 characters of a goal, and a goal over 64 KiB is not saved. From a terminal: `watchtower watchman instruct --workbench N --text-file F`.

### Who merges
<!-- learn
id: watchman-who-merges
title: Choose who merges finished work
text: In a workbench's **Project setup**, set **Who merges**: you, Watchman for tasks only, or Watchman for everything.
area: development
level: power
kind: feature
since: 0.31.0
-->

Each workbench has its own choice. Hand-over asks for it the first time; later, change **Who merges** in **Project Setup…**, in the workbench's **…** menu.

- **I merge everything**: Watchman does not merge and asks the agent not to.
- **Watchman merges tasks, I merge into main**: tasks go into their umbrella branch without you; the pull request into main is yours.
- **Watchman merges everything**: the default for a workbench where you never chose.

One goal can have a stricter rule, never a wider one: `watchtower watchman goal merge-cap --target N --mode umbrella` (or `off`; `project` follows the workbench again). Asked in the goal's chat, Watchman can only make it stricter.

When a merge is yours, Watchman still reviews and asks for fixes, then shows a card when ready, atop **Waiting for you** in **Inbox → Watchman** (iPhone: atop **Sessions**). Merge it (and push, for a task's branch) and Watchman notices, or press **I merged it** to have it look now. If it cannot find a task's work in the umbrella (say, a squash with resolved conflicts), **Settle anyway** closes the task on your word. A pull request has no **Settle anyway**: GitHub says whether it is merged.

On the iPhone, **Project Setup…** in the title's workbench menu reads **Me**, **Tasks: Watchman** or **All: Watchman**; saving needs your Mac on, and with no answer in 10 minutes the old value returns.

### Merging an approved pull request
<!-- learn
id: watchman-merges
title: Let Watchman merge approved work
text: Hand a session or target to Watchman; after its approval and green checks it merges the pull request itself.
area: development
level: power
kind: feature
since: 0.29.11
-->

When merging is Watchman's, it merges a session's pull request after approving its review, but only when the branch is exactly what it reviewed, the checks are green and nobody pushed since. A commit pushed after the approval cancels that merge; the new head needs a fresh review, which Watchman does not start by itself. If the agent has not opened a pull request 30 minutes after the approval, Watchman opens it. When the agent runs the merge itself, Watchman lets it through only with **Watchman merges everything**, green checks and no conflicts.

Unless you merge everything yourself, a task branch under an umbrella branch is merged into the umbrella by the agent, locally, and the umbrella is pushed. Watchman only checks that it is there (a squash or rebase counts), and after 30 minutes asks the agent to do it. The umbrella goes into main only once every task is done (until then its card reads **Waits for the last task**) and only on a head Watchman approved; otherwise Watchman starts a session that brings the umbrella up to date, then reviews it.

### When it asks the agent to fix
<!-- learn: none -->
A conflict, red checks or (unless you merge everything yourself) a branch missing from its umbrella is sent to the session as a fix request. Watchman waits up to 6 hours for the fix, then parks it for you; it asks at most 3 times per branch, and with no live session it starts a fix session when the target is handed over. If only the session was handed over and it has ended, the request waits for you. After the third request it keeps waiting for the agent; a further fix needed after that parks for you.

### Tasks main already covers
<!-- learn
id: watchman-undo-in-journal
title: Undo a task Watchman closed
text: Watchman closes a task main already covers; **Undo** in the **Inbox → Watchman** journal reopens it.
area: development
level: power
kind: tip
since: 0.33.0
replaces: [watchman-undo-closed-task]
changed: **Undo** moved from the workbench's **Watchman** tab back to the Inbox's journal.
-->
Watchman checks a task against what landed on main when it moves to in progress under a handed-over target, when Watchman starts a session, around a merge and once at startup. A session handed over alone checks no other tasks. This needs background AI and costs tokens: at most 10 checks per pass. It closes a task only when it can name a commit that did the work; its line in **Inbox → Watchman** shows the reason and **Undo**, which restores the earlier status unless the task changed since. A task you reopened or undid is never checked again.

If a task looks obsolete, or you put it back to todo or dismissed it after the review, its merge waits for you instead.

### Starting the next task
<!-- learn
id: watchman-drives-target
title: Let Watchman start the next task
text: Hand a whole target to Watchman and it starts the next open task when nothing runs, until the target is finished.
area: development
level: power
kind: feature
since: 0.29.11
-->
For the outermost handed target, Watchman starts the next open task when nothing runs on the target. It starts at most 10 sessions per handed target in any 24 hours, fix sessions and restarts included, counting its sub-targets (a sub-target you handed over on its own has its own 10). Only one session runs at a time under a handed target, but a sub-target handed over on its own starts its session even while one runs under its parent; a failed start is retried after 10 minutes, three tries in all. When the last task is merged, the journal shows a **Target finished** card.

Under a handed-over target, a stopped agent that does not react to 3 nudges is restarted once in the same worktree, with the recent conversation; if that fails or the replacement stalls, it waits for you. "Does not react": still stopped 3 minutes after the third nudge, no new ask or commit. Any agent waits for you when a nudge sits unsent 9 minutes; a nudge held by your draft is retried. One stopped after its handover question is nudged too; a restart takes it over.

## Using it
<!-- learn: none -->
1. Hand a session or target to Watchman. From the menu bar, sessions without a goal or in a project with no merge choice are skipped and counted: hand those over from their own strip. It reviews, merges and starts tasks; pushes to main, tags, releases, TestFlight and force pushes stay yours ([full list](watchman.md)). Changes to behavior contracts and guard tests are Watchman's to decide; to keep them, say so in the workbench's **Goal** or a session's or target's instruction.
2. Read **Inbox → Watchman**: merges, closed tasks and finished targets.
3. Press **Take back** at any time. If a handed-over target also covers the session, take that back too, or Watchman keeps working on it.
4. On the iPhone, **Hand to Watchman** (session **⋯**) asks for a goal and **Done when** lines; **⋯** in the Watchman chat then has **Take back** and the rest. See [iPhone: Watchman](iphone-watchman.md).

## When it's empty or wrong
<!-- learn: none -->
- A pull request was not merged: the card under **WAITING FOR YOU** says why (closed pull request, red checks, a wrong base branch, no checks reported after 30 minutes, a pending check or a draft for 24 hours, "GitHub refused the merge", "GitHub could not be reached").
- "no such local branch": the task's branch was deleted before its work reached the umbrella. Restoring it does not restart the merge: merge the work into the umbrella, push it, then press **Mark done** on the card. That only clears the card, so also move the task to done on the board if it is still open.
- A **Target** card that says "the target keeps restarting" (`cap`): 10 starts in 24 hours; a `start_failed` card names the failure. Start it yourself, or do what the card says.
- A pull request you merge by hand in the workbench's home repository is learned as yours; a local merge with no PR and one Watchman made are not.
- A finished target you hand over again does not go to main a second time.
- iPhone "Can't hand over here: your Mac didn't say who merges": update Watchtower on the Mac or hand over there.

## Related
<!-- learn: none -->
- [Watchman](watchman.md)
- [Targets](targets.md)

For developers: docs/features/watchman.md
