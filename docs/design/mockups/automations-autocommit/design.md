# Automations commit themselves (In Git folders)

Mockup: `docs/design/mockups/automations-autocommit/index.html` (published: https://claude.ai/artifact/XcuJYXqthnM7qgdKYF48BM). Target #3778.

Today a recipe saved in a folder set to **In Git** is only written to disk. It stays untracked until somebody commits it, and an untracked copy blocks a later `git pull` that brings the same file.

## What the user sees

Project Setup → Workflow → Automations. The picker does not change. An **In Git** row gains status lines and at most one button:

| State | The row says | Button |
|---|---|---|
| Everything is in git | Recipes saved in the app are committed and pushed to main. | none |
| A recipe was added outside the app | Not committed: the file | **Commit and Push** |
| Another branch, a merge or a rebase | Not committed, and why | none |
| Origin moved ahead, or no network | Not pushed, and why | **Push** |
| A git hook refused it | The hook's name and its last lines | **Push** |
| Other unpushed commits are waiting | Not pushed, and why | none |

## Rules behind it

- Saving, editing or deleting a recipe in the app commits only that file. Other changes and staged work stay as they are.
- The app pushes at once only on the default branch and only when no other commits wait to be pushed. It never pulls, rebases or force-pushes.
- The repository's own git hooks run on the commit and on the push. In this repository the pre-push hook is Leak Check. A repository without hooks gets no check.
- A failed commit or push never undoes the save: the recipe works on this Mac.
- **Only on This Mac** and **Remove from Git…** work as they do today.

## Limit

The status shows in Project Setup only. The recipe editor does not report a failed commit or push.
