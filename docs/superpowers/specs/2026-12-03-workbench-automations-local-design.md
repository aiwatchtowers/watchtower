# Workbench folder setting: automations in git or only on this Mac

**Target:** #2596. **Status:** draft for review.

## Problem

A workbench recipe lives in `<folder>/.watchtower/automations/*.md` (`automations.WorkbenchDir`) and today is committed with the repository. In the public watchtower repository that is four files (`github-triage`, `linear-triage`, `todo-refill`, `release`) whose text anyone can read. The owner wants to choose, per workbench folder, whether those recipes go into git or stay on this Mac.

## Decisions

- D1. A per-folder setting "Automations: In Git / Only on This Mac"; default In Git (today's behaviour). — ask #2073
- D2. Only on This Mac adds `.watchtower/automations/` to Watchtower's managed block of `.git/info/exclude` (`devpack.EnsureGitExclude`); In Git removes that line (`devpack.RemoveGitExclude`). Nothing is written into the repository. — ask #2073
- D3. Recipes stay in `<folder>/.watchtower/automations/`; the indexer, the scheduler rescans and the buttons are unchanged. — ask #2073
- D4. An exclude does not hide tracked files: the app lists the tracked recipes and offers `git rm --cached` as a separate step the owner confirms; the app never commits. — ask #2073
- D5. The toggle sits in the workbench folder's settings on the Desktop (design kit); the Go side is a CLI command the Desktop calls, like the other folder verbs. — ask #2073
- D6. After the feature ships, the watchtower folder is switched to Only on This Mac and its four recipes are untracked, in a follow-up PR; nightwatch is handled through an ask first (§7). — session brief from #342
- D7. The setting is not stored in the database: the exclude file is the only truth (prefer simple designs; nothing to drift). — this spec, open to review

## 1. The state and where it lives

There is no new column. The state of a folder is read from git each time:

| State | Meaning | Toggle |
|---|---|---|
| `git` | no ignore rule covers `.watchtower/automations/` | on In Git, enabled |
| `local` | our managed block holds the folder's anchored line | on Only on This Mac, enabled |
| `ignored_elsewhere` | git ignores the directory, but through a rule that is not ours (the owner's own `info/exclude` line, a `.gitignore`, a global excludes file) | shows Only on This Mac, disabled, caption names the source (`git check-ignore -v`) |
| `not_git` | the folder is not inside a git work tree | hidden; caption "Not a git repository" |

The anchored line is `loc.anchor(".watchtower/automations/")` — for a folder that is the work tree's top it is `/.watchtower/automations/`, for a subfolder `/<rel>/.watchtower/automations/` (the existing anchoring, glob characters escaped).

`ignored_elsewhere` is detected with `git check-ignore -v --no-index -- .watchtower/automations/` run in the folder through `gitbin.ReadArgsIn`; when it reports a match whose source is not our block's line, the state is `ignored_elsewhere`. Our line is found by parsing the exclude file (`readExclude`, `doc.block`), not by git output.

### Linked worktrees and the shared exclude file

`info/exclude` lives in the repository's common git dir, so every checkout of the repository on this Mac (the main checkout and each linked worktree) reads the same file. An anchored pattern matches against each checkout's own top, so:

- the setting applies to the whole repository on this Mac, not to one checkout;
- two bench folders that are checkouts of the same repository (on one bench or on two) always show the same state, and flipping one flips the other;
- the sheet says so under the toggle: "Applies to every checkout of this repository on this Mac."

A bench folder that is a subfolder of a repository gets its own anchored line, so two subfolders of one repository are independent. That is the existing `locateGitExclude` behaviour; nothing new.

### Leaving the bench

`workbench folder remove`, `integrate remove` and workbench delete leave the line in place. Dropping it would make the recipes show up as untracked in `git status` the next time the owner runs `git add .`, which is the leak this feature prevents. The recipe files already stay on delete (PROJ changelog, `docs/inventory/workbench.md`); their ignore rule stays with them. The owner removes it by hand or by putting the folder back and choosing In Git. The guide says this.

## 2. Go: the command

New verb under `workbench folder` (`cmd/workbench_folder_automations.go`), the single writer of the line besides the owner's own editor:

```
watchtower workbench folder automations --workbench <id> --folder <id|name|path> [--set git|local] [--untrack] --json
```

- No `--set`/`--untrack`: read-only, prints the state.
- `--set local`: `EnsureGitExclude(folder, [".watchtower/automations/"])`. `--set git`: `RemoveGitExclude` of the same line. Refused with `ignored_elsewhere` or `not_git` (usage error, nothing written).
- `--untrack`: runs `git rm --cached -r --quiet -- .watchtower/automations/` in the folder; refused unless the state is `local` or `ignored_elsewhere` (untracking while In Git would show the files as untracked and invite re-adding). It stages the removal only; no commit.
- Writes are refused under an AI agent (`checkFolderWriter`), like the other folder verbs. The read is allowed.

JSON (`folderAutomationsJSON`), the contract the Desktop decodes:

```json
{
  "folder_id": 3,
  "state": "git | local | ignored_elsewhere | not_git",
  "ignored_by": ".gitignore:12:.watchtower/",
  "shared_checkouts": true,
  "tracked": [".watchtower/automations/release.md"],
  "staged_removal": [".watchtower/automations/release.md"]
}
```

- `tracked`: `git ls-files -- .watchtower/automations/` in the folder (paths relative to the folder). Empty for `not_git`.
- `staged_removal`: paths deleted in the index but still present on disk (`git diff --cached --name-only --diff-filter=D -- .watchtower/automations/`), so the sheet can say "Removal staged — commit it yourself" after `--untrack` and after a relaunch.
- `shared_checkouts`: the repository has more than one worktree (`git worktree list --porcelain` count > 1), so the shared-file caption is shown only when it matters.
- `ignored_by`: only for `ignored_elsewhere`, `check-ignore -v`'s `source:line:pattern`.

devpack gets two small exported helpers next to `EnsureGitExclude`: `AutomationsExcludeLine = ".watchtower/automations/"` and `HasOwnGitExclude(dir, line) (bool, error)` (our block holds the anchored line). The git calls (check-ignore, ls-files, diff, rm, worktree list) live in `internal/workbenchgit` (`automations.go`), which already owns folder-level git reads.

### A lock around the exclude file

Today two code paths write `<common>/info/exclude` without a lock: devpack's `EnsureGitExclude`/`RemoveGitExclude` (read, then atomic rename) and `workbenchgit.ensureExcludeLine` (O_APPEND of the session-worktree and include-staging lines, on every session worktree creation). An append that lands between devpack's read and its rename is lost. This verb lets the owner trigger a devpack write at any moment, which makes that race likelier, so all three take one lock: a new `gitdir.LockExclude(ctx, commonDir)` = `fsutil.LockFile(<common>/info/watchtower-exclude.lock)` around the read and the write (both packages already depend on `internal/gitdir`). The lock file is ours (git never reads it), sits inside `.git` (never in `git status`) and is left in place, as `LockFile` documents.

## 3. Writers of the same data, and who wins

| Data | Writers | Race outcome |
|---|---|---|
| Our block in `<common>/info/exclude` | this verb; `InstallWorkbench`, codex install/remove, methodology sync (their own lines); `integrate remove` | serialized by the new lock; each writer re-reads under it, so no line is lost; last writer's intent for its own line wins |
| Lines outside the block, ours | `workbenchgit.ensureExcludeLine` (session worktrees, include staging) | serialized with the block writers by the same lock; before it, a devpack rename could drop a just-appended line |
| Lines outside the block, not ours | the owner (editor), other tools | never written by us (`writeExclude` keeps them verbatim); an owner edit racing our atomic rename may lose the owner's edit — the same as today, accepted (an editor writing the file between our read and rename) |
| The index (`git rm --cached`) | this verb; the owner's git; agents' git in the folder | git's own `index.lock`: the loser fails with "index.lock exists"; our verb reports the error, nothing half-staged |
| Recipe files | owner, authoring save, agents | untouched by this feature |

## 4. Failures

| Failure | Result | Test |
|---|---|---|
| Process dies between read and atomic rename of `info/exclude` | file is old or new, never partial (`atomicWriteFile`); lock released by the kernel | existing atomic-write tests and `fsutil.LockFile`'s own release-on-exit test; new `TestGitExclude_ConcurrentWritersKeepAllLines` (goroutines running `EnsureGitExclude` of different lines and `ensureExcludeLine` at once; every line present) |
| `git` binary missing | `--set` still works (pure file); `ignored_elsewhere` detection, `tracked`, `--untrack` fail with an error the sheet shows; the toggle stays usable | `TestFolderAutomations_NoGitBinaryStillToggles` (fake locator) |
| `index.lock` held during `--untrack` | error returned, state unchanged, sheet shows it and keeps the button | `TestFolderAutomations_UntrackIndexLocked` |
| Folder gone (moved/deleted) | `not_found` like the other folder verbs | `TestFolderAutomations_MissingFolder` |
| Folder not a git repo | `not_git`; `--set`/`--untrack` refused | `TestFolderAutomations_NotGit` |
| App relaunched after `--untrack`, before the owner commits | `staged_removal` lists the paths; sheet shows the commit hint again | `TestFolderAutomations_ReportsStagedRemoval` |
| Owner commits, then switches back to In Git | the files are untracked and no longer ignored → show in `git status` as untracked; sheet's In Git caption warns "Recipes will show up in git status" | Swift `FolderSettingsViewModelTests` caption test |

## 5. Desktop

- `FilesRootRow`'s context menu gets **Folder Settings…** (above Divider). It opens a sheet `FolderSettingsSheet` (design kit: `SettingsRows`, `KitSegmentedPicker`, kit buttons; style guide rules), the first per-folder settings surface — today it holds only the automations section.
- Section "Automations": a segmented picker In Git / Only on This Mac, a caption per state (§1), the shared-checkout caption when `shared_checkouts`.
- When `tracked` is non-empty and the state is `local` or `ignored_elsewhere`: "These recipes are still in git:" + the list + **Remove from Git…** → a confirmation dialog ("Watchtower stages their removal with `git rm --cached`. The files stay on this Mac. Commit the change yourself.") → `--untrack`.
- When `staged_removal` is non-empty: "Removal staged. Commit it yourself to finish." No commit button.
- `WorkbenchCLI+Folders.swift`: `folderAutomations(workbenchID:folderID:set:untrack:)` decoding `FolderAutomations`. `FolderSettingsViewModel` (`@MainActor`, loads on appear, re-reads after each write; errors shown inline).
- Not git: the section shows the caption, no picker.

## 6. Docs

- `docs/guide/features/workbench/folders.md` (6.8 KB, room): new `### Keep automations out of git` with a Learn card (`since: next`, `area: workbench`). `docs/guide/features/automations.md` is at 8157/8192 bytes; it gets one short pointer link and a trimmed sentence elsewhere to stay under the cap.
- `docs/features/automations.md` "Workbench automations": one paragraph on the setting. `docs/features/workbench.md`: the new verb under folders. `docs/features/README.md` summary line updated.
- `docs/inventory/workbench.md`: a new contract PROJ-NN "a bench folder's automations exclude line survives remove/delete" with its guard test.

## 7. The watchtower repository and nightwatch (follow-up, after the feature merges)

The watchtower folder: set it to Only on This Mac and untrack the four recipes in a follow-up PR into main (`git rm --cached`, one commit "chore: keep workbench recipes out of git"). The main checkout's working tree is left alone (its `release.md` is deleted locally by someone else; the untrack commit is made in a worktree).

nightwatch (`~/IdeaProjects/nightwatch`, private, merges from watchtower upstream) tracks the same four files, and its `release.md` is the live Release button with an uncommitted owner edit. When nightwatch next merges an upstream that deletes them, git deletes every recipe nightwatch did not change since the merge base, and `release.md` becomes a modify/delete conflict (or the merge refuses while the edit is uncommitted).

Handling, decided by the owner through an ask **before** the watchtower untrack PR merges:
- **A (recommended):** in nightwatch, the owner commits the `release.md` edit, the app switches nightwatch's folder to Only on This Mac, and nightwatch commits its own `git rm --cached` of the four recipes. The later upstream merge then sees "deleted on both sides" and leaves the files on disk, ignored.
- **B:** keep them tracked in nightwatch (private repo, git as backup): merge upstream with `--no-commit`, `git checkout HEAD -- .watchtower/automations`, then commit.

Nothing in nightwatch is committed, discarded or overwritten by this session without the owner's answer.

## 8. Guard tests touched

Grep of tests reading the touched functions (`EnsureGitExclude`, `RemoveGitExclude`, `readExclude`, `writeExclude`, `FilesRootRow`, `WorkbenchCLI+Folders`):

| Test | Fails? | Why / fix |
|---|---|---|
| `TestEnsureGitExclude*`, `TestRemoveGitExcludeRemovesOnlyTheGivenLines` (`internal/devpack/workbench_settings_test.go`) | no | signatures and file format unchanged; the lock file sits in `info/`, not in `exclude` |
| `TestEnsureGitExcludeInALinkedWorktreeUsesTheCommonDir` | no | lock is taken in the common dir too |
| `TestInstallProjectInstallsSkillHookExcludeAndMCP`, codex install/remove, `workbench_legacy_test.go`, `TestSPARE06_*` | no | they assert exclude contents only; a test that lists `info/` would see `watchtower-exclude.lock` — none does (checked) |
| `TestProj02_RemoveLegacyFolderLeavesNothingInstalled` | no | it checks `git status --porcelain` and the exclude text; the lock file is inside `.git`, invisible to status |
| `internal/workbenchgit` worktree/spare/include tests (`ensureExcludeLine` callers) | no | same lines appended; the lock only serializes |
| `TestProj04_ResyncKeepsAnEditedLegacySkill` | no | exclude content unchanged |
| Swift `WorkbenchDeleteSummaryTests` | no | copy unchanged |
| `docs/guide` `TestFeaturePagesUnder8KB` | must stay green | §6 trimming |

## 9. Plan shape

One umbrella `feature/2596-automations-local`:
1. Go: devpack lock + helpers, `workbenchgit` reads, the verb, tests (§2–4).
2. Desktop: sheet, view model, CLI call, tests (§5). Depends on the JSON contract only, so it runs in parallel with Task 1.
3. Docs (§6).
4. Follow-up PR (§7) after the umbrella merges and the nightwatch ask is answered.
