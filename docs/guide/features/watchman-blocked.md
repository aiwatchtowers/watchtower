# Stopped commands and blocked tasks

What Watchman settles alone in a session you handed to it, what still comes to you, and what to press when a task says it is blocked. Handing a session over is on [Watchman](watchman.md).

## Why use it
<!-- learn: none -->

A task that stands still should tell you one thing first: what do I do now? You answer with a button where you see the task, without a terminal and without writing to the agent, or you read that nothing is needed from you.

## How it works
<!-- learn: none -->

While Watchman has a session, a guard looks at each command before it runs. Ordinary work passes. A stopped command goes one of three ways:

- **Back to the agent.** The command is unclear or has a simpler form, so the agent is told how to do it another way. You are not asked.
- **To Watchman.** The guard cannot read the command, or a file outside the project is opened. Watchman lets it run once or refuses it, and you are not asked. The night in **Inbox → Watchman** lists these under **Decided**; they are no decisions, so they have no **OK**. A night with nothing else reads "3 commands". **Project setup** names them under **Checked by Watchman**.
- **To you.** The action is yours alone. The agent works on something else until you answer.

### What stays yours

- pushing to main, tags, releases, TestFlight, force pushes and deleting a branch on the server;
- merging a pull request, unless [Watchman merges](watchman-finish.md#who-merges) in this project;
- messages and comments other people see;
- deleting files outside the project;
- keys and passwords, files that change how your Mac works, and the agent's own permissions;
- the limits you added in **Project setup**.

These can't be undone, or other people see them, so no AI model decides them. Only your press allows one.

## Using it

### Answer a stopped command
<!-- learn
id: watchman-stopped-command
title: Allow a stopped command once
text: When a task under Watchman needs you, press **Allow** or **Don't allow…** on it, with no terminal.
area: development
level: power
kind: feature
since: 0.36.0
-->

Open the session's [Watchman view](watchman-view.md) or **Inbox → Watchman**. The task asks in plain words, for example "Send this work to the main branch?" When Watchtower can't say what the command does, it asks "Run this command?" and shows the command.

- **Allow**, then **Allow once**: the agent may do exactly this, one time, within 30 minutes. If it doesn't, the question comes back with "The agent did not use it in time."
- **Don't allow…**, then **Don't allow**: the command stays stopped. Write what the agent should do instead, or leave the field empty.

A yes to a push covers only the changes you were asked about. A yes to a merge covers the pull request as it is now: if new commits arrive, Watchtower asks again.

### Unblock a task
<!-- learn
id: watchman-unblock-task
title: Unblock a task with one button
text: A blocked task in the Watchman view says what it waits for and shows the button that moves it on.
area: development
level: power
kind: feature
since: 0.36.0
-->

The question and its buttons are in the task's detail in the [Watchman view](watchman-view.md). They are on the board too: click the card, and they stand under the title in the panel on the right. The board shows them for every blocked task, handed to Watchman or not.

In the Watchman view blocked tasks stand first under **In work**. A red **needs you** means it waits for you; **waiting** means you can leave it.

| The task says | What it means | What to press |
|---|---|---|
| A question about a command | The agent wants to do something that is yours | **Allow** or **Don't allow…** |
| The title of an ask | The agent asked you something | **Answer** opens it |
| Something Watchman left to you | Watchman could not decide it | **Decide** opens it |
| A step, such as "Sign in to the test account" | Only you can do this step | **Done** when you did it, or **Can't do it…** |
| "Waits for #31, …" | Another task has to finish first | Nothing: Watchtower tells you or the agent when it is finished |
| "Waits: …" | Something outside has to happen | Nothing until the time shown: then Watchman checks, or you are asked |
| "Is this still waiting?" | The time to check has passed and the agent did not say | **Go on**, or **Keep waiting** for 24 hours more |
| "Watchman asked the agent what it needs." | The agent did not say why it stopped | Nothing for now |
| "You answered. The agent goes on." | The agent has your answer and 30 minutes to go on | Nothing |
| "The agent cannot say what it needs. What should it do?" | It did not answer in 30 minutes | Write to it and press **Send** |
| "You put this task on hold." | You stopped it yourself | **Go on** |

Under Watchman, a task made from a plan step waits by itself for the steps its "Depends on" line names. It is freed when they finish, and nobody is told. If you unblock it sooner, Watchman holds it again only when that line changes.

After a press the task goes on and the agent is told in your name. If its session isn't running, you see "The agent reads it when its session runs." When Watchtower's background service is off, it says that instead.

**Details** shows why the task stands, since when, and the exact command. **Unblock anyway…** there lets the task go on without the step. It never allows a stopped command.

### Get told when a task needs you
<!-- learn: none -->

Your Mac shows one notification per block: the task and its question. A click opens the task. To get it on the iPhone too, switch **Task needs you** on in [Notifications](notifications.md); you answer on the Mac.

## When it's empty or wrong
<!-- learn: none -->

- **"The agent's session has ended. A new one will ask again."** Press **Start the agent again**.
- **"#31 is finished. Go on?"** The session isn't handed to Watchman, it has ended, or Watchman did not act within 10 minutes. Press **Go on**, or **Start the agent again**, which also ends the wait.
- **"#31, the task it waits for, is gone."** It was dismissed or deleted. Press **Ask the agent**, or **Unblock…**.
- **"The agent did not say what it needs."** The same, for a task without a reason. Press **Ask the agent**, or **Unblock…**.
- **"Reading the pull request…"** Watchtower is asking GitHub. **Allow** appears when it has the answer.
- **"Could not read pull request #12: …"** Press **Try again**, or **Don't allow…**.
- **"Pull request #12 is not read yet. Watchtower's background service may be off."** Press **Try again**: it reads the pull request without the service.
- **"Watchman cannot read this pull request…"** You can't allow this merge here. Merge it yourself, or press **Don't allow…**.
- **"Pull request #12 goes into main now. Merge it as it is now?"** Its target branch changed after your yes, so the yes no longer counts. Answer again.
- **"Could not read what this task waits for."** The board tries again every 10 seconds while the task is open.
- **"Could not do it: …"** Nothing was changed. Press **Try again**. If the button is **Start the agent again**, the task is free, but its agent did not start: press it once the cause is gone.
- **"Already settled."** It was answered before your press, for example in the other window.
- **The question changed as you pressed.** Something else holds the task now. Nothing was done; read it and press again.
- **"Watchman cannot check commands: …"** Watchman failed five times in a row, and the agent's unclear commands are refused meanwhile. The text says why, often the AI provider's limit.
- **"main is not protected on GitHub — an agent's gh pr merge cannot be stopped here"** at a hand-over. Click the cut line on the strip to read all of it. Protect main on GitHub, or press **Accept for this repository**: the check and the warning stop for that repository, and Watchman's own guard on this Mac still blocks an agent's merge. To be warned again, run `watchtower watchman accept-unprotected --repo PATH --undo` in a terminal.

**What the guard can't see:** what a script does once it runs, what another agent started from the session's shell does, and a command hidden on purpose. Protect main on GitHub as well.

## Related
<!-- learn: none -->

- [Watchman](watchman.md)
- [The session's Watchman view](watchman-view.md)
- [Watchman finishes the target](watchman-finish.md)
- [Asks](workbench/asks.md)

For developers: [docs/features/watchman.md](../../features/watchman.md)
