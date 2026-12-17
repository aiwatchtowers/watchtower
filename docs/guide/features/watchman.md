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

Watchman reads your own decisions in one workbench: asks you answered, your comments and verdicts in diff and spec reviews, permission prompts you allowed or denied, your own lines to agents (needs **Agent analytics**, which Start learning turns on), and your own commits (by the folder's git email) and merged pull requests there. Automations, dismissed asks and others' commits are left out. Secrets are blanked.

Each decision is filed under one of eight categories: design, scope, UX text, tests, code review, document review, permission and finish. Where a source does not say which, a light AI model labels it, so learning costs tokens; one it cannot place is not stored.

Once a week the daemon turns each category's recent decisions into a short list of rules and works out your sleep window: your usual quiet stretch from 20:00 to 12:00 over the last 28 days (seven active days needed).

Only real decisions are tested: a line that answers nothing, and anything Watchman never does alone (merging, releasing, messaging people), stay examples. Earlier decisions are sorted once first; meanwhile **Project setup** shows "Sorting earlier decisions: N left" and the backtest waits.

The backtest hides your 30 newest such decisions of a category, lets the stand-in decide each from older decisions only, and has a strong AI model grade each answer next to yours: the same, acceptable (a different path you could live with) or bad (you would have had to undo it), per question of an ask. Code review is measured on your review comments only. The stand-in may hand an item back only when it needs your hands (a token, a sign-in); a justified handoff counts as handed, an unjustified one counts as bad. Each category ends as one of three:

- **Strong**: at most 5 % of its decisions are bad, and none of the bad ones was taken while it was sure ("high" confidence).
- **Weak**: it was measured and missed that bar.
- **Not measured**: fewer than 30 decisions exist, or fewer than 20 are left to score after the handed ones.

The verdict is **go** when at least three categories are strong and one is permission, design or scope, otherwise **stop**. It does not gate this version: Watchman answers for handed-over sessions either way and marks every decision **Unsure**.

## Using it

1. Open the workbench's **…** menu and choose **Project Setup…**. Hand-over asks who approves and [who merges](watchman-finish.md#who-merges); the goal is in this screen too. **Learning** estimates the decisions and labelling's token cost.
2. Press **Start learning**. It runs in one go; the line reads "Learning… N of M".
3. When learning is done, press **Run backtest** (the daemon also reruns it weekly). It shows one line; `watchman backtest` in a terminal prints each category, the verdict and the cost.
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

In **Project setup**, under **Learned rules**, **Edit** opens a category's rules (one per line, at most 20); **Save** pins them against the weekly rebuild until **Unpin**. **Limits, all projects** lists the limits you added, with **Remove**; the built-in ones stay.

From a terminal, with `--workbench N`: `watchtower watchman learn` prints the estimate (`--start` begins), `watchman profile` shows what it learned (`profile set` sets the sleep window) and `watchman backtest` runs a backtest once learning is done (`--force` runs it earlier). `watchman limits list|add|remove` manages your limits (`limits add --kind command --pattern "terraform apply"`, or `--kind tool`; Watchman parks a match). From an AI agent's session, `learn --start`, `backtest`, `profile set|unpin`, `limits add|remove`, `settings set`, `instruct`, `merged`, `arm` (not `arm --check`) and `disarm` are refused.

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

**Watchman** on a session's strip hands that session over (a shield in a split); on a target's panel, every session under it, later ones too; **Hand all running sessions to Watchman** in the menu bar, all with a goal, merging and approvers chosen. Until you press **Take back**, Watchman answers their asks, spec reviews and Claude Code permission prompts (not reviews with questions) and reviews a session's changes before it may finish, at the Mac or away. The strip reads "Watchman · since 01:40" ("learning 42%" at first); with a goal, "Watchman · 2/5 · 6 h", and its own view replaces the terminal.

The sheet drafts the goal and **Done when** list; edit, drag or remove lines. **Hand over** needs the goal and one line, and asks [who approves](#who-approves) and who merges if the project never chose. An optional instruction works within its limits. **Goal and criteria…** and **Instruction…** in the armed button's menu edit them. On "Changed elsewhere", **Reload** shows the newer goal in place of your text.

A stopped agent is nudged after 3 minutes, three times at most, then waits for you or is [restarted once](watchman-finish.md).

**Take back** (**Undo** for 8 seconds) stops new decisions; one under way finishes. If its target is handed over too, only the direct one ends.

The first hand-over on a workbench starts its learning; the sheet shows the estimate. Questions asked until it finishes wait for it (the journal counts them) or for you; permission prompts come to you. It warns when main is not protected, the git guard cannot go into a repository, or a session's folder lacks Watchman's guard (Repair the workbench, restart the session). Pushing to main, tags, releases, TestFlight, force pushes, edits outside the folder, messages to people and your own limits stay yours: Watchman parks them and a guard blocks the agent. It merges approved work unless you [keep merging](watchman-finish.md#who-merges). Not caught: deletes or messages from a script, code the agent writes that runs later (hooks, tests), and commands hidden from the guard.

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

Per project, a design, spec or plan sent for review goes to you (it waits in your asks) or to Watchman. Set it in **Project setup → Who approves**, or on the first hand-over's sheet. A change counts from the next review; one waiting for you stays yours.

### Get progress reports
<!-- learn
id: watchman-progress-report
title: Get a progress report from Watchman
text: While a session is handed over, Watchman reports in its chat every two hours; change it under **Progress report**.
area: development
level: power
kind: feature
since: next
-->

While a session is handed to Watchman, it posts a short progress report in the session's Watchman view (Mac) and session screen (iPhone): what moved, what is stuck, what it did about it. The default is every two hours. Change or turn off the interval under **Progress report** in the project's Watchman settings (Mac or iPhone), or with `watchtower watchman settings set --workbench N --key checkin_every --value 4h` (N is the project's workbench id). A report only suggests: a change to the goal, instructions or an agent's line is a card you approve. It never acts on a session. If it needs you, it asks; your answer brings the next report sooner. When away, your phone gets one notification per report ([iPhone alerts](iphone-alerts.md)). Reports stop when the goal is reached or taken back.

### Read the night's journal
<!-- learn
id: watchman-night-journal
title: Read what Watchman decided overnight
text: Open **Inbox → Watchman** to see each night's decisions and what waits for you, merges first.
area: development
level: power
kind: feature
since: next
replaces: [watchman-tab-journal]
changed: The journal is back in the Inbox's **Watchman** entry.
-->

**Inbox → Watchman** lists each night. **WAITING FOR YOU** comes first, merge cards on top, one per open merge on any workbench; below sit parked items, with **Open session**, and failures. **Decided** lists what Watchman chose, why and how sure it was (**Unsure** in this version). The scope menu narrows it to one workbench. Home's **Journal ›** opens it, and a session's **Journal** opens it filtered to that session. Home's Watchman row also says "N merges wait for you".

### OK and Correct…
<!-- learn
id: watchman-night-feedback
title: Teach Watchman from its night
text: In **Inbox → Watchman**, press **OK** on a decision you agree with, or **Correct…** to say what you'd pick.
area: development
level: power
kind: feature
since: next
replaces: [watchman-tab-feedback]
changed: The buttons are back in the Inbox's **Watchman** entry.
-->

**OK** keeps a decision and teaches it to Watchman. **Correct…** asks what you would have decided and types it into the session, or, if it ended, starts a new one on its target (not handed to Watchman). If it can't send, you see "Not sent — …" with **Retry**. A correction from the iPhone goes on its own only into the original live session, and only while that phone may type; otherwise **Retry** is in the Mac's journal. On the iPhone, use them on the decision lines in a session's Watchman chat.

## When it's empty or wrong

- **Nothing in Inbox → Watchman**: no session was handed over yet.
- **Not measured** on a category: too few decisions yet.
- Finish looks thin: handover asks count as questions. An agent's commit without `Co-Authored-By` can count as yours.

## Related

- [Agent analytics](agent-analytics.md)
- [Agent coach](agent-coach.md)

For developers: docs/features/watchman.md
