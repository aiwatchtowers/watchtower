# Automations commit themselves (In Git folders)

Mockup: `docs/design/mockups/automations-autocommit/index.html` (published: https://claude.ai/artifact/XcuJYXqthnM7qgdKYF48BM). Target #3778.

The app does everything. There are no buttons, and nothing to look at in Project Setup.

## What happens

1. The owner saves, edits, deletes or approves a recipe in a folder set to **In Git**. A recipe an agent wrote counts from the owner's approval.
2. The app takes the newest `origin/main`, commits that one file on top of it in a temporary place and pushes it to `main`. It does not matter which branch the folder is on or what is unfinished there.
3. The app then brings the folder in step, so the file does not hang as untracked and does not block a later pull. On `main` with no commits of the owner's own waiting, it moves the folder forward to the new `main`. Otherwise it only stages that one file, with the same text as on `main`.

If the folder has other changes that git would have to overwrite, step 3 stops at staging. The owner's changes are never touched.

## On the automation itself

The card gets one new line under the schedule, only for recipes in an **In Git** folder:

| State | Line |
|---|---|
| Pushed | In Git · on main |
| Just saved | In Git · pushing to main… |
| No network | In Git · will be pushed when the network is back |
| Refused by a hook, or `main` refuses direct pushes | In Git · not on main |
| Changed by somebody else on `main` | In Git · differs from main |

When only the owner can decide, the card also shows a banner like today's "Needs your confirmation", with one button: **Edit** (a hook refused it), **Compare…** (changed on `main`) or **Project Setup…** (direct pushes refused). The row in the list on the left changes its last line in those three cases only. Personal automations and **Only on This Mac** folders show none of this.

## When something fails

| What happened | What the app does |
|---|---|
| No network | Tries again by itself, also after a restart |
| Somebody pushed at the same moment | Takes the new `origin/main` and tries again |
| A git hook refused it (in this repository: Leak Check) | One notification that opens the recipe |
| Somebody else changed the same recipe on `main` | One notification that opens both versions; nothing is overwritten |
| `main` refuses direct pushes | One notification per folder; the recipe stays on this Mac |

The recipe works on this Mac in every case.

## Added after the first approval (ask #3240)

The spec review found cases the first round had no screen for. They are under **Added after the first approval** in the mockup.

- **Compare…** opens in the side panel, main's text beside this Mac's. **Keep Mine** puts the owner's text on `main`. **Take Main's** replaces the recipe on this Mac. Closing the panel changes nothing.
- **A deleted recipe that is still on `main`** stays in the list as "Deleted here, still on main" until it is settled. If somebody else changed it, the button is **Compare…**. If a hook refused the deletion, the buttons are **Restore** (puts the recipe back, turned off) and **Try Again**.
- **git could not sign in, or does not know the author's name:** the banner "Could not push to main" with git's own line and **Try Again**; one notification per folder.
- **Switching a folder to In Git** asks first, but only when it already has approved recipes that are not in git: "Push 2 recipes to main?", with their names.
- **Words when a hook refuses.** The app does not know the check's name or the line it objects to. The banner shows up to three lines of its output, first those that name the recipe's file (Leak Check prints the file, the line and the kind of finding there); the list row and the notification say "the repository's check refused it". This replaces the first round's "Leak Check found an email address on line 12".
- **A recipe edited outside the app** is not pushed by itself. The card shows today's confirmation banner and button with "Not on main yet"; confirming pushes it.
- **If the outside edit stopped the automation,** the title stays "Needs your confirmation" and the text says that it goes to main afterwards.
- **Two quiet lines, no banner:** "committed here, not on main yet" for a recipe that is only confirmed and already committed on the branch, and "main has a newer version" when the folder is behind main.
- **With the app closed** nothing is pushed. The recipe goes out the next time the app opens.
- **A branch without the repository's hook file:** the app runs the hook from a temporary checkout of `main`, so the check is not skipped. No screen.

## Unchanged

**Only on This Mac** and **Remove from Git…** work as they do today. Leak Check runs through the repository's own pre-push hook; a repository that has no hook gets no check.

## Checked in throwaway repositories (git 2.54)

With an identical recipe already on `origin/main`, an untracked local copy blocks both a fast-forward and a switch to `main`. The same copy, staged, blocks neither.
