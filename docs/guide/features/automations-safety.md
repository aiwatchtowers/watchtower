# Automations: confirmation, budgets and writes
What stops an automation from doing more than you approved. This page covers the fingerprint you confirm, the per-run budget, how writes reach you and auto grants. The basics are on [Automations](automations.md).

## Why use it
An automation runs unattended, so the limits matter more than the script. Knowing them tells you what a confirmation really approves.

## How it works
### Why you must confirm a recipe
<!-- learn
id: safety-confirm
title: Know what a confirmation covers
text: Press **Review…** on a card to see what you confirm; any later change to it stops the recipe until you confirm again.
area: automations
level: next
kind: tip
since: 0.24.0
action: nav:automations
-->

A recipe never runs until you confirm it. Watchtower fingerprints everything that decides what a recipe can do: schedule, missed-slot policy, permissions, outputs, budget, runs at a time and the script.

If any of these changes, the fingerprint changes and the recipe stops until you confirm again. Renaming it or editing its description does not count.

A file pulled in from outside (say with `git pull`) also shows **Needs your confirmation** and waits.

When the assistant proposes saving a recipe, its card in **Needs approval** has **Open Draft**: the recipe opens in the editor, where you can change it before you save. Your save marks the proposal done. If the recipe changed after the proposal, the save is refused with "The recipe changed since this proposal. Decline it and ask the assistant for a new one." and nothing is written.

A recipe that runs a shell command (`shell:`) is confirmed by the command text only. The scripts or Makefile the command runs are not part of the fingerprint: if they change later, for example when the repository is updated or an agent edits them, the command still runs unattended without asking again. Confirm such a recipe only if you trust that folder's contents; the draft column says so.

If your company's profile forbids shell commands or a recipe's Quick Connection, the recipe cannot be saved or confirmed, its card shows **Blocked by your organization's policy**, and the call throws a **PolicyError**.

### Budgets
<!-- learn
id: safety-read-budget
title: Read big data in pieces
text: A run gets 300 reads or 5,000 rows; past that a read throws a **ValidationError** the script can catch.
area: automations
level: power
kind: tip
since: 0.25.0
action: nav:automations
-->

Every run has its own limits in tokens and minutes, never dollars: 50,000 tokens and 5 minutes by default, at most 2,000,000 tokens and 60 minutes. A run that crosses either limit stops. A model call counts its fresh input and its output. Input the provider reads from or writes to its prompt cache does not count, so on Claude most of a long prompt is not counted, and on Codex everything it did not read from its cache is. There is no daily cap across runs. At most two runs execute at the same time.

With a [reserve provider](../concepts/ai-providers-and-cost.md#a-reserve-provider-for-quota-limits) on, an `llm()` call that hits your plan's limit tries the reserve, and every attempt, the failed one included, counts against the run's tokens and minutes. A call whose usage the provider did not report counts an estimate. An `agent()` step picks a provider that is not at its limit before it starts; a limit reached after it starts ends that step, keeping its proposals.

A run also has one read budget for your synced data, shared by its `tool()` reads and `mcp()` calls: 300 reads or 5,000 rows. Past it a read throws a **ValidationError** the script can catch, and the run goes on. One read over 256 KB throws **ResultTooLarge**. An `agent()` step counts on its own.

### What a run can write

Reads are free within the recipe's permissions. Writes (a Jira comment, a Slack message, a new target) are proposals. They wait for your approval in the Inbox's **Needs approval**, labelled with the automation and run number.

A run waiting on you pauses and resumes after you decide. After its pause timeout (72 hours by default) it ends as expired.

### Recipes that read a source kept on this Mac
<!-- learn: none -->

While Slack, Email or Meetings is ticked under **On This Mac Only**, a recipe still reads it, and its `llm()` calls run on your local model. After that read, or after an `agent()` step on your local model that read it, the run sends nothing to a cloud model, except `llm()` calls if you [allowed that](../concepts/ai-providers-and-cost.md#when-the-local-model-is-unavailable): `agent()` works only with a model on this Mac, and `session()` and the `plan.compose()` step fail with "Slack is kept on this Mac…". The message names the step that read the source. Put the failing step before the read or in a recipe of its own, use `llm()` instead, or untick the source. A session that waits for the app is checked once more when it starts.

Text a recipe saves with `state.set` keeps its source. When a later run gets it back with `state.get` or `state.all`, that counts as reading the source, so the same steps fail. Dates, times, numbers and yes/no values don't count with `state.get`; with `state.all` they do, since it lists their names too. A value saved before this rule counts as any source the recipe may read or could read in an earlier run, until the recipe saves it again.

If a watch you changed in the chat may read a ticked source, or could before you changed it, chats and agents that open its track don't see the watch instruction, since it may quote that text. The same goes for a track whose watch was deleted, while any source is ticked. If you press **Start Watching** on it again, chats and agents don't see the new recipe's text either, and neither does the chat that edits it; the recipe says `instruction_origin: unknown`. You still see the instruction on the track, and the scan still uses it.

**When the local model is away**, a run whose `llm()` step needs it, and is not sent to Claude or Codex, fails and is not repeated on its own, a scheduled one included. That holds on your Mac and on an [always-on host](../start/always-on-host.md). Start the model, then press **Rerun** in the automation's **History**.

On This Mac Only covers models only. What a recipe passes to `mcp()` or `shell()` goes to that server or command, so check those steps before you confirm the recipe.

### Auto grants
<!-- learn
id: safety-auto-grants
title: Let one write skip approval
text: Tick a tool under the **Auto** caption in **Form** and that automation applies that write without asking.
area: automations
level: power
kind: tip
since: 0.24.0
action: nav:automations
-->

You can let one automation apply one kind of write without asking, with that tool's checkbox under the "Auto" caption in **Form**. A grant is tied to the recipe's fingerprint: edit the recipe and the grant pauses (**Auto paused**).

The draft column then lists each tool with a "Keep auto for ..." box, unchecked. Tools marked **Always asks** never go automatic.

### Other people's text is data

When a recipe passes mail, messages or tickets to `llm()` as `input`, Watchtower marks that text as written by other people, and the model is told never to follow instructions inside it. Pass such text as `input`, not inside the prompt itself, so it gets this marking.

The marking lowers the risk but does not remove it. If such a recipe also has auto on, or paused, for a tool that writes outside Watchtower (a Slack message, a Jira comment), a warning appears next to the Auto checkboxes in **Form**, next to the "Keep auto for ..." boxes in the draft column: text the model writes from other people's messages could go out without asking you.

## Using it
- To confirm: open the card, press **Review…**, read the column (**Show recipe** has the script), then **Confirm** or **Confirm and Turn On**. Saving also confirms, and only what the column listed.
- To allow an automatic write: tick the tool under the "Auto" caption in **Form**.
- To see what a run is waiting on: open **Needs approval** in the Inbox.

## When it's empty or wrong
- **Needs your confirmation.** The fingerprint changed or the file came from outside. Open **Review…**.
- **Auto paused.** You edited the recipe. Tick "Keep auto for ..." in the draft column when you save, or use the **Auto** caption in **Form**.
- **Ended on budget or time.** Raise the budget in **Form** (this needs confirming again) or shorten the work.
- **Expired.** The run waited longer than its pause timeout for your decision.

## Related
- [Automations](automations.md)
- [Recipes and templates](automations-recipes.md)
