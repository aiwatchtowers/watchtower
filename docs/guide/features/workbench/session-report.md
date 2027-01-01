# Session report and analytics

Watchtower reads what each agent session did: the target it works on, its tasks and pull requests, and what it cost. This page is for anyone running several sessions who wants their progress without opening each terminal.

## Why use it

Three agents ran overnight. The progress line under each session name, the **Report** view and the **Analytics** view tell you which one finished, which opened a pull request and which spent the most.

## How it works

### The session report
<!-- learn
id: session-report-merged-share
title: Count tasks already merged
text: The progress line counts tasks whose branch is already merged above them apart, such as "3/32 · 25 merged".
area: development
level: next
kind: tip
since: 0.27.0
action: nav:projects
-->

Under the caption, Watchtower shows a progress line once it has read the report: for example "#314 · 14/15 · PR #147 open" for the target the session works on, its done tasks and its pull requests. The line refreshes every 15 seconds while the Workbench tab is on screen. If a refresh fails, the last line stays with "· stale" at the end.

When tasks are not done yet but git already finds their branch in the branch of the task above them (the epic's feature branch, say), the line counts them apart: "#942 · 3/32 · 25 merged". Done still means done on the board. Watchtower checks this with local git only, so a new merge shows within about a minute, and a task stays merged after its branch is cleaned up. A task on the same branch as the nearest task above it that has one, or with no branch, is never counted as merged. The bar under the line shows the merged share in a lighter colour after the done share. If git could not check it this time (a base branch it can't find, say), the line reads "25 merged (unchecked)", or "merged not checked" when nothing was counted yet.

The count covers the session target picked with **Session Target** in the session's right-click menu. With no target, it covers what the session touched, leaving out targets another session has taken over since. The agent can finish only once its target is closed, so changing the target changes that check too.

Pull request details need the GitHub CLI (`gh`). Without it, only whether a branch is merged is known.

## Using it

### Choose what a session counts
<!-- learn
id: session-report-target
title: Choose a session's target
text: Right-click a session and choose **Session Target** to set which target its progress counts.
area: development
level: next
kind: feature
since: 0.26.4
action: nav:projects
-->

Right-click an agent session and choose **Session Target**, then a target from the board. Choose **None — Count What It Touched** to count the session's own work instead. The choice also sets which target must be closed before the agent can finish; see [the session report](#the-session-report).

### Read the Report view
<!-- learn
id: session-report-view
title: See what a session got done
text: Press **Report** on a session's strip for its open asks, tasks, pull requests and the agent's last word.
area: development
level: next
kind: feature
since: 0.24.0
action: nav:projects
-->

The **Report** button on a session's strip shows the report of one agent session next to its terminal:

- **On you**: the session's open asks, each with **Open**.
- **Now**: tasks in progress, in review or blocked.
- **Pull requests**: each one's state and size, or "no PR yet" or "not checked".
- **Done**: one line per phase, with its merged share when there is one ("3/8 · 5 merged").
- **Agent's last word**: the summary the agent wrote when it finished. It becomes **Previous summary** once you send a new prompt.

While the session is **Ready to check**, **Review Branch** next to its analytics line opens its [Branch review](diff-review.md).

It refreshes every 30 seconds while on screen, and when the session's state changes. With nothing to show it says "Pick a session".

### See what a session decided
<!-- learn
id: session-report-decisions
title: See what a session decided
text: Click **Decisions** on the sessions panel to see what the agents chose and who settled it.
area: development
level: next
kind: feature
since: 0.30.0
action: nav:projects
-->

When the agent picks something you did not spell out (a trade-off, a deferral, a scope cut), it can record it: one line, why, and what happens if it is wrong. The list is what the agent reports, not a complete log; a choice it did not record is not there. Once a session has recorded one, its Report shows **Decisions: 3 — agent 2** above **On you**; click it for the session's list. A target's panel lists its own decisions, and the **Decisions** button on the sessions panel opens every decision of the workbench, with a session picker.

Each row says who decided. **You** means the agent cited an ask you answered, or words you typed in the session's terminal, shown next to the decision. That shows the evidence came from you, not that you approved this exact wording, so read it. **Watchman** means an ask your twin answered. **Agent** means the agent alone. Use **All**, **With you**, **Watchman** and **Agent itself** to filter. Press **Discuss** on a row to talk it through with the assistant; that chat only talks and proposes no actions.

A decision is never edited. Deleting a session keeps its decisions (they show "session removed"); deleting the workbench removes them. An agent that can write files on your machine could fake the "You" label, so treat it as evidence, not proof.

### Read the Analytics view

The **Analytics** icon in the title row shows where this folder's Claude Code, Codex, OpenCode, Antigravity and Copilot sessions spent their time and money:

- Pick **1 day**, **7 days** or **30 days**, and **All**, **Claude Code**, **Codex**, **OpenCode**, **Antigravity** or **Copilot** when more than one agent has sessions. The first time, press **Turn On**: it returns at once, and the daemon loads the history in the background. Until it is done, **Loading history — N files so far** sits above the numbers loaded so far.
- **How it's going**, **Proposed edits** and **Accepted edits** come first: the [agent coach](../agent-coach.md)'s numbers and suggested edits. **Tune** opens a [tuning session](../tuning-session.md) beside the pane.
- **The main thing** card names the one change that would save the most, with a button that does it. **Context**, **Skills** and **Trouble** show what loads before the first message, which skills never ran and which calls failed. See [Agent analytics](../agent-analytics.md#what-the-analytics-view-shows).
- **What else would save** lists the other hints, each with its own button. The **Time** section, collapsed, holds the time bar, tasks, sessions and commands.
- Click a session to see its timeline: one lane for the main agent and one per subagent.

## When it's empty or wrong

- **"Pick a session" in the Report view.** No agent session is selected, or it is a plain shell, or it was deleted.
- **"· stale" at the end of the progress line.** The last refresh failed; the line updates again on the next one.
- **A merged task isn't counted as merged.** The task needs its own branch on the board, and the nearest task above it that has a branch a different one. A branch cut from the feature branch with no commits of its own isn't merged yet.
- **Pull requests show no details.** Install the GitHub CLI (`gh`); without it only whether a branch is merged is known.

## Related

- [Sessions](sessions.md)
- [Agent analytics](../agent-analytics.md)

For developers: [docs/features/workbench-session-report.md](../../../features/workbench-session-report.md)
