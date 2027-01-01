# Watchman

Watchman learns how you decide in a workbench and tests on your past decisions how often a stand-in would choose as you did. It answers only for sessions you hand it, until you take them back.

## Why use it

A session stops whenever it needs you; Watchman can answer instead.

## How it works
<!-- learn
id: watchman-setup-learning
title: See how well a stand-in would decide
text: Press **Start learning** in **Project setup…**, in a workbench's **…** menu, to test it on your choices.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-learning]
changed: Learning moved from Settings to the workbench's own **Project setup**.
-->

Watchman reads your decisions in one workbench: answered asks, your comments and verdicts in diff and spec reviews, permission prompts you answered, your lines to agents (needs [Agent analytics](agent-analytics.md); Start learning turns it on), your commits (by the folder's git email) and merged pull requests. Automations, dismissed asks and others' commits are left out; secrets blanked.

Decisions fall into eight categories: design, scope, UX text, tests, code review, document review, permission and finish. A light AI model labels the rest, costing tokens; one it cannot place is dropped.

Weekly, the daemon makes rules per category from recent decisions and finds your sleep window: your usual quiet stretch between 20:00 and 12:00 over 28 days (seven active days needed).

Lines that answer nothing and things Watchman never does alone (merging, releasing, messages) stay untested examples. Earlier decisions are sorted first; meanwhile **Project setup** reads "Sorting earlier decisions: N left" and the backtest waits.

The backtest hides a category's 30 newest such decisions, lets the stand-in decide each from older ones only, and has a strong AI model grade each against yours: the same, acceptable (another path you could live with) or bad (you'd have to undo it), per question of an ask. Code review counts your review comments only. The stand-in may hand an item back only for your hands (a token, a sign-in); otherwise that counts as bad. Category verdicts:

- **Strong**: at most 5 % bad decisions, none taken while it was sure ("high" confidence).
- **Weak**: measured, but missed it.
- **Not measured**: fewer than 30 decisions, or fewer than 20 left to score after the handed ones.

**go** needs three strong categories, one of permission, design or scope; else **stop**. It gates nothing yet; all decisions read **Unsure**.

## Using it

1. In the workbench's **…** menu choose **Project Setup…**. It has the goal, approvers and [who merges](watchman-finish.md#who-merges). **Learning** estimates the decisions and labelling's token cost.
2. Press **Start learning**. It runs in one go: "Learning… N of M".
3. Press **Run backtest**, or let the daemon run it, then weekly.
4. A failed run shows an error and **Retry**.

### Edit what it learned and its limits
<!-- learn
id: watchman-setup-editing
title: Edit Watchman's rules and limits
text: In a workbench's **Project setup**, press **Edit** on a category under Learned rules, or **Remove** on your limit.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-settings-editing]
changed: Rules and limits moved from Settings to the workbench's own **Project setup**.
-->

In **Project setup**, under **Learned rules**, **Edit** opens a category's rules (max 20); **Save** pins them against the weekly rebuild until **Unpin**. **Limits, all projects** lists the limits you added, with **Remove**; built-in ones stay.

In a terminal, with `--workbench N`: `watchtower watchman learn` estimates (`--start` begins), `profile` shows what it learned (`profile set` sets the sleep window), `backtest` prints verdicts and cost (`--force` before learning ends), and `limits list|add|remove` manages your limits (`limits add --kind command --pattern "terraform apply"`, or `--kind tool`; a match waits for you). From an agent's session, `learn --start`, `backtest`, `profile set|unpin`, `limits add|remove`, `settings set`, `instruct`, `merged`, `accept-unprotected`, `guard allow|deny|retry`, `block`, `arm` (not `arm --check`) and `disarm` are refused.

### Hand a session to Watchman
<!-- learn
id: watchman-hand-over-goal
title: Hand a session over with a goal
text: Press **Watchman** on a session's strip and check the drafted goal and **Done when**; it works until they are met.
area: development
level: power
kind: feature
since: 0.31.0
replaces: [watchman-hand-over-instruction, watchman-hand-over]
changed: A hand-over now takes a goal and a **Done when** list, and Watchman's own view replaces the terminal.
-->
<!-- learn
id: watchman-accept-unprotected
title: Accept a main branch without protection
text: Press **Accept for this repository** on Watchman's warning and hand-overs stop checking that repository on GitHub.
area: development
level: power
kind: tip
since: 0.37.1
-->

**Watchman** on a session's strip hands it over (a shield in a split), on a target's panel every session under it, later ones too, and **Hand all running sessions to Watchman** in the menu bar, all with a goal, merging and approvers chosen. Until **Take back**, Watchman answers their asks, spec reviews and Claude Code permission prompts (not reviews with questions) and reviews a session's changes before it may finish, at the Mac or away. The strip reads "Watchman · since 01:40" ("learning 42%" at first); with a goal, the [Watchman view](watchman-view.md) replaces the terminal.

The sheet drafts the goal and **Done when** list; edit, drag or remove lines. **Hand over** needs a goal and a line, and asks [who approves](#who-approves) and who merges if never chosen. An optional instruction works within its limits. The armed button's menu edits them (**Goal and criteria…**, **Instruction…**). **Reload** replaces your text with a goal changed elsewhere.

The chat shows **Handed over**; a running session is told the goal and asked what is left. Targets it then creates go under it; a session with no target also brings the open top-level ones it set a status on, unless one holds a goal or others' work; **Take back** leaves them there. It logs commands, task statuses and sessions finished, failed or waiting; **now** shows its latest action.

A stopped agent is nudged after 3 min, at most 3 times, then waits for you or is [restarted once](watchman-finish.md).

**Sessions at once** (**Project Setup…**, Mac and iPhone; 1–6, default 3) caps a goal's sessions (sub-sessions aside) when Watchman starts one; a change applies to the next start and stops none.

**Take back** (**Undo** for 8 s) stops new decisions; one under way finishes. If its target is handed over too, only the direct one ends. [Sub-sessions](watchman-view.md#sub-sessions) go with it.

The first hand-over starts the workbench's learning (estimated on the sheet). Until it ends, questions wait for it or for you; permission prompts come to you. It warns when main is unprotected on GitHub (**Accept for this repository** ends that), a git guard is missing or a folder lacks Watchman's guard (Repair, restart the session). Pushing to main, releases, messages to people and your own limits stay yours: a guard stops the agent and you press **Allow** or **Don't allow…**.

### Who approves
<!-- learn
id: watchman-who-approves
title: Choose who approves the documents
text: In a workbench's **Project setup**, set **Who approves** to Me or Watchman for the design, the spec and the plan.
area: development
level: power
kind: feature
since: 0.31.0
-->

Per project, a design, spec or plan review goes to you (your asks) or Watchman: **Project setup → Who approves**, or the first hand-over's sheet. A change counts from the next review; a waiting one stays yours.

### Get progress reports
<!-- learn
id: watchman-report-half-hour
title: Get a progress report from Watchman
text: Get a **Progress report** about 5 minutes after you hand over a new goal, then every 30 minutes if something changed.
area: development
level: power
kind: feature
since: 0.37.2
replaces: [watchman-first-report]
changed: By default, reports now come every 30 minutes when something changed, not every two hours.
-->

A handed-over session's Watchman view (iPhone: session screen) reports what moved, what is stuck and what Watchman did. With reports on, the first comes 5 min after a goal's hand-over (later sessions keep its schedule), or sooner when the session stops. In a goal's first report Watchman may rewrite the goal and **Done when**, showing old and new; ask in the chat to restore. It nudges, restarts, starts tasks too. Then every 30 min if something changed; set 15 min to 6 h, or off, under **Progress report** in **Project Setup…** or `watchtower watchman settings set --workbench N --key checkin_every --value 4h`. A later change to the goal or instruction is a card you approve. If it needs you, it asks; your answer speeds the next. Away, your phone alerts you ([iPhone alerts](iphone-alerts.md)). They stop at a reached goal or Take back.

### Read the night's journal
<!-- learn
id: watchman-night-journal
title: Read what Watchman decided overnight
text: Open **Inbox → Watchman** to see each night's decisions and what waits for you, merges first.
area: development
level: power
kind: feature
since: 0.33.0
replaces: [watchman-tab-journal]
changed: The journal is back in the Inbox's **Watchman** entry.
-->

**Inbox → Watchman** lists nights. **WAITING FOR YOU** comes first, merge cards on top, one per open merge on any workbench; below sit stopped commands, parked items, with **Open session**, and failures. **Decided** lists what Watchman chose, why and how sure, then the commands it checked. The scope menu picks one workbench. Home's **Journal ›** opens it, a session's **Journal** filtered to it. Home's Watchman row says "N merges wait for you".

### OK and Correct…
<!-- learn
id: watchman-night-feedback
title: Teach Watchman from its night
text: In **Inbox → Watchman**, press **OK** on a decision you agree with, or **Correct…** to say what you'd pick.
area: development
level: power
kind: feature
since: 0.33.0
replaces: [watchman-tab-feedback]
changed: The buttons are back in the Inbox's **Watchman** entry.
-->

**OK** keeps and teaches it. **Correct…** asks what you would have decided and types it into the session; an ended one gets a new session on its target (not handed over). "Not sent — …" has **Retry**. Unconfirmed, it may have been sent: check the terminal. On the iPhone both are on decision lines in a session's [Watchman chat](watchman-view.md).

## When it's empty or wrong

- **Nothing in Inbox → Watchman**: no session handed over yet.
- Finish looks thin: handover asks count as questions. An agent's commit without `Co-Authored-By` can count as yours.

## Related

- [Stopped commands and blocked tasks](watchman-blocked.md)
- [Agent coach](agent-coach.md)

For developers: docs/features/watchman.md
