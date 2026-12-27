# Watchman

Watchman learns how you decide in a workbench and tests, on your own past decisions, how often a stand-in would have chosen what you chose. It answers only for the sessions you hand it, until you take them back.

## Why use it

A session stops whenever it needs you: an ask, a permission prompt, a review. Before anything answers for you, Watchman checks the idea against your own record.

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

Watchman reads your own decisions in one workbench: answered asks, your comments and verdicts in diff and spec reviews, permission prompts you allowed or denied, your lines to agents (needs **Agent analytics**; Start learning turns it on), your commits (by the folder's git email) and merged pull requests. Automations, dismissed asks and others' commits are left out. Secrets are blanked.

Each decision falls into one of eight categories: design, scope, UX text, tests, code review, document review, permission and finish. A light AI model labels the rest, so learning costs tokens; a decision it cannot place is dropped.

Weekly, the daemon turns each category's recent decisions into a few rules and finds your sleep window: your usual quiet stretch between 20:00 and 12:00 over 28 days (seven active days needed).

Only real decisions are tested: a line that answers nothing, and anything Watchman never does alone (merging, releasing, messaging people), stay examples. Earlier decisions are sorted once first; meanwhile **Project setup** reads "Sorting earlier decisions: N left" and the backtest waits.

The backtest hides a category's 30 newest such decisions, lets the stand-in decide each from older ones only, and has a strong AI model grade each answer against yours: the same, acceptable (a different path you could live with) or bad (you would have had to undo it), per question of an ask. Code review counts your review comments only. The stand-in may hand an item back only when it needs your hands (a token, a sign-in); an unjustified handoff counts as bad. Each category ends as one of three:

- **Strong**: at most 5 % of its decisions are bad, and none of them was taken while it was sure ("high" confidence).
- **Weak**: measured, and missed that bar.
- **Not measured**: fewer than 30 decisions, or fewer than 20 left to score after the handed ones.

The verdict is **go** when at least three categories are strong and one is permission, design or scope, otherwise **stop**. It gates nothing yet: Watchman answers for handed-over sessions either way and marks every decision **Unsure**.

## Using it

1. Open the workbench's **…** menu and choose **Project Setup…**. It holds the goal, who approves and [who merges](watchman-finish.md#who-merges). **Learning** estimates the decisions and labelling's token cost.
2. Press **Start learning**. It runs in one go; the line reads "Learning… N of M".
3. When learning is done, press **Run backtest** (the daemon reruns it weekly). It shows one line.
4. A run that fails shows its error with **Retry**.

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

In **Project setup**, under **Learned rules**, **Edit** opens a category's rules (one per line, at most 20); **Save** pins them against the weekly rebuild until **Unpin**. **Limits, all projects** lists the limits you added, with **Remove**; built-in ones stay.

From a terminal, with `--workbench N` (the project's workbench id): `watchtower watchman learn` estimates (`--start` begins), `profile` shows what it learned (`profile set` sets the sleep window), `backtest` runs once learning is done (`--force` earlier) and prints each category, the verdict and the cost, and `limits list|add|remove` manages your limits (`limits add --kind command --pattern "terraform apply"`, or `--kind tool`; a match waits for you). From an AI agent's session, `learn --start`, `backtest`, `profile set|unpin`, `limits add|remove`, `settings set`, `instruct`, `merged`, `guard allow|deny|retry`, `block`, `arm` (not `arm --check`) and `disarm` are refused.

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

**Watchman** on a session's strip hands it over (a shield in a split); on a target's panel, every session under it, later ones too; **Hand all running sessions to Watchman** in the menu bar, all with a goal, merging and approvers chosen. Until **Take back**, Watchman answers their asks, spec reviews and Claude Code permission prompts (not reviews with questions) and reviews a session's changes before it may finish, at the Mac or away. The strip reads "Watchman · since 01:40" ("learning 42%" at first); with a goal, the [Watchman view](watchman-view.md) replaces the terminal.

The sheet drafts the goal and **Done when** list; edit, drag or remove lines. **Hand over** needs the goal and one line, and asks [who approves](#who-approves) and who merges if the project never chose. An optional instruction works within its limits. **Goal and criteria…** and **Instruction…** in the armed button's menu edit them. On "Changed elsewhere", **Reload** shows the newer goal instead of your text.

A stopped agent is nudged after 3 minutes, at most three times, then waits for you or is [restarted once](watchman-finish.md).

**Take back** (**Undo** for 8 seconds) stops new decisions; one under way finishes. If its target is handed over too, only the direct one ends.

The first hand-over on a workbench starts its learning (the sheet shows the estimate). Until it finishes, questions wait for it (the journal counts them) or for you; permission prompts come to you. It warns when main is unprotected, the git guard cannot enter a repository, or a session's folder lacks Watchman's guard (Repair the workbench, restart the session). Pushing to main, releases, messages to people and your own limits stay yours: a guard stops the agent and you press **Allow** or **Don't allow…**. The full list: [Stopped commands and blocked tasks](watchman-blocked.md).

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

Per project, a design, spec or plan sent for review goes to you (in your asks) or to Watchman: **Project setup → Who approves**, or the first hand-over's sheet. A change counts from the next review; one waiting for you stays yours.

### Get progress reports
<!-- learn
id: watchman-progress-report
title: Get a progress report from Watchman
text: While a session is handed over, Watchman reports in its chat every two hours; change it under **Progress report**.
area: development
level: power
kind: feature
since: 0.33.0
-->

A handed-over session gets a progress report in its Watchman view (Mac) and session screen (iPhone): what moved, what is stuck, what Watchman did about it. It comes every two hours; change or turn it off under **Progress report** in **Project Setup…** (Mac or iPhone), or with `watchtower watchman settings set --workbench N --key checkin_every --value 4h`. A report never acts on a session: a change to the goal, instructions or an agent's line is a card you approve. If it needs you, it asks; your answer brings the next report sooner. When away, your phone gets one notification per report ([iPhone alerts](iphone-alerts.md)). Reports stop when the goal is reached or taken back.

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

**Inbox → Watchman** lists each night. **WAITING FOR YOU** comes first, merge cards on top, one per open merge on any workbench; below sit stopped commands, parked items, with **Open session**, and failures. **Decided** lists what Watchman chose, why and how sure, then the commands it checked. The scope menu narrows it to one workbench. Home's **Journal ›** opens it; a session's **Journal** opens it filtered to that session. Home's Watchman row also says "N merges wait for you".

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

**OK** keeps a decision and teaches it to Watchman. **Correct…** asks what you would have decided and types it into the session, or, if it ended, starts one on its target (not handed over). If it can't send: "Not sent — …" with **Retry**. If the session did not confirm it, it may have been sent: look at its terminal; there is no Retry. On the iPhone they sit on the decision lines of a session's Watchman chat; how a phone's correction reaches the session is in [Watchman view](watchman-view.md).

## When it's empty or wrong

- **Nothing in Inbox → Watchman**: no session was handed over yet.
- Finish looks thin: handover asks count as questions. An agent's commit without `Co-Authored-By` can count as yours.

## Related

- [Stopped commands and blocked tasks](watchman-blocked.md)
- [Agent analytics](agent-analytics.md)
- [Agent coach](agent-coach.md)

For developers: docs/features/watchman.md
