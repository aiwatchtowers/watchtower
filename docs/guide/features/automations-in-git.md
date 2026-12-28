# Automations in git

A workbench automation of an **In Git** folder is committed and pushed to the repository's main branch by Watchtower, so your team gets it with their next pull. This page is for reading what a card says about that and settling a push that did not go through.

## Why use it

Without it, a recipe you saved stays on your Mac until you commit it. With it, the recipe reaches main, and your own branch and unfinished work are left out of the commit.

## How it works

<!-- learn
id: automations-in-git-pushed
title: Recipes reach main by themselves
text: Save or confirm a workbench automation in an In Git folder, and Watchtower commits its recipe and pushes it.
area: automations
level: power
kind: feature
since: next
action: nav:automations
-->

Saving, confirming or deleting a workbench automation queues its recipe. Watchtower builds one commit on top of the newest main of `origin` with that one file, holding the text you approved, and pushes it. Personal automations and folders set to **Only on This Mac** are never pushed.

The repository's `pre-push` check runs and is never skipped. Watchtower never forces a push and never overwrites a change somebody else made on main unless you choose **Keep Mine**. A push waits while the app is closed, and without network it goes when the network is back.

When you set a folder to **In Git** in **Project Setup…** and it holds recipes that are not in git, Watchtower asks **Push 2 recipes to main?** (with their number and names). **Push and Switch** queues them; **Cancel** leaves the folder as it was.

## Using it

The line under the schedule on the automation's card says where the recipe is.

Here **main** stands for the name of your repository's main branch.

| Line | Meaning |
|---|---|
| **In Git · on main** | Main has the same text. |
| **In Git · pushing to main…** | The push is queued or running. |
| **In Git · will be pushed when the network is back** | Nothing to do. |
| **In Git · main has a newer version** | Somebody changed it on main; pull when you like. |
| **In Git · committed here, not on main yet** | It is in your own commit; push your branch. |
| **In Git · not on main**, **In Git · differs from main** | A banner on the card says why. |

The banners and their buttons:

- **Not on main yet**: the file was changed outside the app. **Review…** opens it; confirming it pushes it.
- **Not pushed to main**: the repository's check refused it. **Edit** the recipe and save.
- **Also changed on main**: **Compare…** shows **On main** and **On this Mac** side by side. Choose **Keep Mine** or **Take Main's**; a choice made on an old view is refused, and **Load Again** shows the new one.
- **acme does not accept pushes to main** (your folder's name): open **Project Setup…** and choose **Only on This Mac**, or allow the push on the server.
- **Could not push to main**: fix what git's line says, then **Try Again**.

A deleted automation whose removal did not reach main stays in the list as **Deleted here, still on main**. **Restore** brings it back turned off; **Try Again** sends the removal again. If Watchtower cannot push and only you can decide, you get the notice **Automation not pushed**, and clicking it opens the right place.

## When it's empty or wrong

- **No line on the card.** The automation is personal, or the folder is **Only on This Mac**.
- **The push waits.** Keep Watchtower open and check the network.
- **"This folder was Only on This Mac when you deleted it."** Press **Try Again** to remove it from main, or **Restore**.

## Related

- [Automations](automations.md), [Folders and sub-sessions](workbench/folders.md#keep-automations-out-of-git), [Confirmation, budgets and writes](automations-safety.md)

For developers: [docs/features/automations.md](../../features/automations.md)
