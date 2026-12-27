# Automations commit themselves (In Git folders)

Mockup: `docs/design/mockups/automations-autocommit/index.html` (published: https://claude.ai/artifact/XcuJYXqthnM7qgdKYF48BM). Target #3778.

The app does everything. There are no buttons, and nothing to look at in Project Setup.

## What happens

1. The owner saves, edits, deletes or approves a recipe in a folder set to **In Git**. A recipe an agent wrote counts from the owner's approval.
2. The app takes the newest `origin/main`, commits that one file on top of it in a temporary place and pushes it to `main`. It does not matter which branch the folder is on or what is unfinished there.
3. The app then brings the folder in step, so the file does not hang as untracked and does not block a later pull. On `main` with no commits of the owner's own waiting, it moves the folder forward to the new `main`. Otherwise it only stages that one file, with the same text as on `main`.

If the folder has other changes that git would have to overwrite, step 3 stops at staging. The owner's changes are never touched.

## When something fails

| What happened | What the app does |
|---|---|
| No network | Tries again by itself, also after a restart |
| Somebody pushed at the same moment | Takes the new `origin/main` and tries again |
| A git hook refused it (in this repository: Leak Check) | One notification that opens the recipe |
| Somebody else changed the same recipe on `main` | One notification that opens both versions; nothing is overwritten |
| `main` refuses direct pushes | One notification per folder; the recipe stays on this Mac |

The recipe works on this Mac in every case.

## Unchanged

**Only on This Mac** and **Remove from Git…** work as they do today. Leak Check runs through the repository's own pre-push hook; a repository without hooks gets no check.

## Checked in throwaway repositories (git 2.54)

With an identical recipe already on `origin/main`, an untracked local copy blocks both a fast-forward and a switch to `main`. The same copy, staged, blocks neither.
