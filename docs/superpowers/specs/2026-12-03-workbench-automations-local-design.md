# Workbench folder setting: automations in git or only on this Mac

**Target:** #2596. **Status:** approved (ask #2091).

## Problem

A workbench recipe lives in `<folder>/.watchtower/automations/*.md` (`automations.WorkbenchDir`) and today is committed with the repository. In the public watchtower repository that is four files (`github-triage`, `linear-triage`, `todo-refill`, `release`) whose text anyone can read. The owner wants to choose, per workbench folder, whether those recipes go into git or stay on this Mac.

## Decisions

- D1. A per-folder setting "Automations: In Git / Only on This Mac"; default In Git (today's behaviour). — ask #2073
- D2. Only on This Mac adds `.watchtower/automations/` to Watchtower's managed block of `.git/info/exclude` (`devpack.EnsureGitExclude`); In Git removes that line (`devpack.RemoveGitExclude`). Nothing is written into the repository. — ask #2073
- D3. Recipes stay in `<folder>/.watchtower/automations/`; the indexer, the scheduler rescans and the buttons are unchanged. — ask #2073
- D4. An exclude does not hide tracked files: the app lists the tracked recipes and offers `git rm --cached` as a separate step the owner confirms; the app never commits. — ask #2073 (for saves, edits, deletes and approvals, "the app never commits" is replaced by D2 of `2026-12-27-automations-autocommit-design.md`)
- D5. The toggle sits in the workbench folder's settings on the Desktop (design kit); the Go side is a CLI command the Desktop calls, like the other folder verbs. — ask #2073
- D6. After the feature ships, the watchtower folder is switched to Only on This Mac and its four recipes are untracked, in a follow-up PR; a downstream private checkout that merges from this repository is handled through an ask first (§7). — session brief from #342
- D7. The setting is not stored in the database: the exclude file is the only truth. `info/exclude` is per repository whatever the database says, so a stored per-folder value could only mirror it and drift (two bench folders of one repository, an owner's hand edit); a folder that is not a git repository has nothing to ignore, so it needs no setting. — this spec (prefer simple designs)
- D8. The section lives on the existing Agent Settings page screen (one row per bench folder), not in a new sheet: the style guide allows a sheet only for a short blocking flow, and the screen already holds the folder's other settings. — this spec, after spec review round 1
- D9. The exclude line stays when a folder leaves the bench (§1 "Leaving the bench"). — this spec
- D10. On a multi-folder workbench the setting stays per folder, one row per repository — this is D1's "per-folder setting" (ask #2073), not a new choice. Marking the main folder's row as where new recipes are saved is this spec's addition (answers the owner's question in conversation on three repositories). — ask #2073 + this spec
- D11. The Automations section's shots go to the owner as a review ask before the umbrella merges. — ask #2086

## 1. The state and where it lives

There is no new column. The state of a folder is read from git each time:

| State | Meaning | Toggle |
|---|---|---|
| `git` | no ignore rule covers `.watchtower/automations/` | on In Git, enabled |
| `local` | our managed block holds the folder's anchored line and git ignores the directory | on Only on This Mac, enabled |
| `overridden` | our block holds the line, but a negation (`!…`) with higher precedence un-ignores the directory | on Only on This Mac, enabled; caption names the negation and says recipes still go to git; `--untrack` refused |
| `ignored_elsewhere` | our line is absent and git ignores the directory through a rule that is not ours (the owner's own `info/exclude` line, a `.gitignore`, a global excludes file) | shows Only on This Mac, disabled, caption names the source (`git check-ignore -v`) |
| `not_git` | the folder is not inside a git work tree | hidden; caption "Not a git repository" |

The anchored line is `loc.anchor(".watchtower/automations/")` — for a folder that is the work tree's top it is `/.watchtower/automations/`, for a subfolder `/<rel>/.watchtower/automations/` (the existing anchoring, glob characters escaped).

Two inputs decide the state: whether our block holds the line (parsed from the exclude file, `readExclude`/`doc.block`, never from git output), and git's verdict from `git check-ignore -v --non-matching --no-index -- .watchtower/automations/` run in the folder through `gitbin.ReadArgsIn`. That command prints the one pattern that decides the path (git's precedence: per-directory `.gitignore` over `info/exclude` over `core.excludesFile`; later lines over earlier), including a `!` negation, so a second rule matching too never confuses the result:

| Our line | Deciding pattern | State |
|---|---|---|
| present | any ignoring pattern (ours or another — e.g. a `.gitignore` line that also matches) | `local` (an extra rule is harmless; switching to In Git removes ours, and the next read shows `ignored_elsewhere`) |
| present | a negation `!…` | `overridden` |
| present | none | `overridden` (cannot happen with a correct anchor; reported, not hidden) |
| absent | an ignoring pattern | `ignored_elsewhere`, `ignored_by` = `source:line:pattern` |
| absent | a negation or none | `git` |

Git details found in implementation: the directory is probed both as `.watchtower/automations/` and `.watchtower/automations` (through `--stdin -z`): with the trailing slash git gives the ignore verdict even when the directory is absent but never prints a deciding negation; without it, git names the negation only when the directory exists. So for `overridden` with the directory absent, `ignored_by` may be empty (the row then says "another rule"). Then every existing recipe file is probed too: a per-file negation inside an ignored directory (`.watchtower/automations/*` + `!.watchtower/automations/release.md`) makes the directory count as not ignored (`overridden` with our line, else `git`), so `--untrack` is refused and nothing leaks into `git add .`.

The probe is the directory itself. A rule that ignores only some files inside it (`.watchtower/automations/*.md` in a `.gitignore`) does not decide the directory and reads as `git`; the `tracked` list still shows what is in git. Out of scope.

### Several folders on one workbench

A multi-folder workbench has one recipe directory per live bench folder: the indexer, the scheduler and the CLI read `<folder>/.watchtower/automations/` of every live folder (`cmd/automations.go` `benchRecipeDirs`, `internal/automations/scheduler.go`), each recipe labelled with its folder's name (`indexer.go` `workbenchFolderSpace`). A new recipe made in the app (`save_automation`, **New Automation…**) is saved into the workbench's main folder (`authoring/save.go`, `wb.Folder`); a recipe lands in another folder only when someone puts the file there. So the setting is per folder, one row each, and the main folder's row decides where new recipes from the app go. Nothing about which folder holds a recipe changes. Test: `TestFolderAutomations_PerFolderOnAMultiFolderBench` (three repositories on one bench; `--set local` on one leaves the other two `git`).

### Linked worktrees and the shared exclude file

`info/exclude` lives in the repository's common git dir, so every checkout of the repository on this Mac (the main checkout and each linked worktree) reads the same file. An anchored pattern matches against each checkout's own top, so:

- the setting applies to the whole repository on this Mac, not to one checkout;
- two bench folders that are checkouts of the same repository (on one bench or on two) always show the same state, and flipping one flips the other;
- the row always says so under the picker: "Applies to every checkout of this repository on this Mac, session worktrees included." It is shown unconditionally: session worktrees are linked worktrees of the folder's repository, so "more than one checkout" is true almost always and would not tell the owner anything.

### Session worktrees

A session worktree (`git worktree add` under the folder, `internal/workbenchgit`) checks out committed files only. Under Only on This Mac the recipes are not committed, so:

- A session worktree has no `.watchtower/automations/`. The live recipes are the bench folder's copies, which is what the indexer, the scheduler and the buttons already read ("only the workbench's main folder counts, not a worktree's copy", `docs/features/automations.md` Rescans). In-app authoring (`save_automation`, `automations save`) writes the bench folder's file, so it is unaffected.
- An agent in a session worktree that edits a recipe by hand edits the bench folder's file by its absolute path (the guide and the `create-automation` skill say so).
- A recipe file an agent creates inside its session worktree is ignored there (the exclude matches every checkout's top). It is not indexed — the same as today for a worktree copy before merge — and it does not leak into a commit. The session cleanup keeps a worktree with ignored work (`internal/sessioncleanup/ignored.go`, PROJ-18), so the file is not deleted silently; the cleanup report lists the worktree as kept.
- We do not copy recipes into session worktrees (`.worktreeinclude` lives in the repository, and a copy would be a second, diverging recipe). Not in scope.

Test: `TestFolderAutomations_SessionWorktreeSeesNoRecipesAndKeepsAnIgnoredOne` (internal/workbenchgit + sessioncleanup: a worktree made after `--set local` has no recipe dir; a recipe written there reads as ignored and makes the cleanup keep the worktree).

A bench folder that is a subfolder of a repository gets its own anchored line, so two subfolders of one repository are independent. That is the existing `locateGitExclude` behaviour; nothing new.

### Leaving the bench

`workbench folder remove`, `integrate remove` and workbench delete leave the line in place (D9). Dropping it would make the recipes show up as untracked in `git status` the next time the owner runs `git add .`, which is the leak this feature prevents. The recipe files already stay on delete (`docs/inventory/workbench.md`); their ignore rule stays with them. It is one line inside the block marked as Watchtower's, so it is easy to find; the owner removes it by putting the folder back on a bench and choosing In Git, or by deleting the line in an editor. The guide says both. A later re-install of the workbench in that folder (`InstallWorkbench`) keeps the line: it rewrites only its own lines.

## 2. Go: the command

New verb under `workbench folder` (`cmd/workbench_folder_automations.go`), the single writer of the line besides the owner's own editor:

```
watchtower workbench folder automations --workbench <id> --folder <id|name|path> [--set git|local] [--untrack] --json
```

- No `--set`/`--untrack`: read-only, prints the state.
- `--set local`: `EnsureGitExclude(folder, [".watchtower/automations/"])`. `--set git`: `RemoveGitExclude` of the same line. Refused with `ignored_elsewhere` or `not_git` (usage error, nothing written). Allowed from `overridden` both ways (the owner may drop our now-useless line).
- `--untrack`: runs `git rm --cached -r --quiet -- .watchtower/automations/` in the folder; refused unless the state is `local` or `ignored_elsewhere` (untracking while the directory is not ignored — `git` or `overridden` — would show the files as untracked and invite re-adding). It stages the removal only; no commit.
- Writes are refused under an AI agent (`checkFolderWriter`) with a usage error (non-zero exit, no JSON envelope), like the other folder writes. The read is allowed.

JSON (`folderAutomationsJSON`), the contract the Desktop decodes:

```json
{
  "folder_id": 3,
  "state": "git | local | overridden | ignored_elsewhere | not_git",
  "ignored_by": ".gitignore:12:.watchtower/",
  "tracked": [".watchtower/automations/release.md"],
  "staged_removal": [".watchtower/automations/release.md"],
  "untracked": [],
  "warning": ""
}
```

- `tracked`: `git ls-files -- .watchtower/automations/` in the folder (paths relative to the folder). Empty for `not_git`.
- `staged_removal`: paths deleted in the index but still present on disk (`git diff --cached --name-only --diff-filter=D -- .watchtower/automations/`), so the row can say "Removal staged — commit it yourself" after `--untrack` and after a relaunch.
- `untracked` (added in the plan): `git ls-files --others --exclude-standard -- .watchtower/automations/` — recipes `git status` would show as new; the In Git warning "Recipes will show up in git status" is shown when the state is `git` and this is non-empty, so it survives a commit and a relaunch.
- `warning` (added in the plan, omitempty): a git read that failed while the state is still known (git missing); the row shows it, the picker stays usable.
- Refusals are `{ok:false, error_code, error}` like the other folder verbs; codes `not_found`, `folder_removed`, `not_git`, `ignored_elsewhere`, `not_ignored` (`--untrack` while `git`/`overridden`), `git_missing` (`--untrack` without a git binary), `not_applied` (`--set local` wrote nothing: the owner's own copy of the line sits outside Watchtower's block), `bad_args` (a `--set` value other than git/local).
- `state`: one of the five values of §1. The Swift `FolderAutomationsState` decodes an unknown value as `.unknown` (row shows "Unknown state — update Watchtower", picker disabled) instead of failing the whole response; tested by `FolderAutomationsDecodingTests` with every value plus an unknown one, and the Go side by `TestFolderAutomations_JSONStates`.
- `ignored_by`: for `ignored_elsewhere` and `overridden`, `check-ignore -v`'s `source:line:pattern` of the deciding pattern.

devpack gets two small exported helpers next to `EnsureGitExclude`: `AutomationsExcludeLine = ".watchtower/automations/"` and `HasOwnGitExclude(dir, line) (bool, error)` (our block holds the anchored line). The git calls (check-ignore, ls-files, diff, rm) live in `internal/workbenchgit` (`automations.go`), which already owns folder-level git reads.

### A lock around the exclude file

Today two code paths write `<common>/info/exclude` without a lock: devpack's `EnsureGitExclude`/`RemoveGitExclude` (read, then atomic rename) and `workbenchgit.ensureExcludeLine` (O_APPEND of the session-worktree and include-staging lines, on every session worktree creation). An append that lands between devpack's read and its rename is lost. This verb lets the owner trigger a devpack write at any moment, which makes that race likelier, so all three take one lock: a new `gitdir.LockExclude(ctx, commonDir)` = `fsutil.LockFile(<common>/info/watchtower-exclude.lock)` around the read and the write (both packages already depend on `internal/gitdir`). The lock file is ours (git never reads it), sits inside `.git` (never in `git status`) and is left in place, as `LockFile` documents.

Scope cost: session worktree creation (`ensureExcludeLine`, on every start) now takes this lock. It is held only for one local read and one small write of `info/exclude` — no git process, no network inside it — so the wait is microseconds except behind another exclude writer. The lock is taken with the caller's context; a cancelled start returns its context error as today. Without it the new verb would turn a rare existing race into an owner-triggerable one (a session start at the moment the owner flips the picker loses its worktree's exclude line), so the lock is part of this feature, not a separate fix. Test: `TestGitExclude_ConcurrentWritersKeepAllLines` (§4).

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
| `git` binary missing | `--set` still works (pure file); `ignored_elsewhere` detection, `tracked`, `--untrack` fail with an error the row shows; the toggle stays usable | `TestFolderAutomations_NoGitBinaryStillToggles` (fake locator) |
| `index.lock` held during `--untrack` | error returned, state unchanged, the row shows it and keeps the button | `TestFolderAutomations_UntrackIndexLocked` |
| Folder gone (moved/deleted) | `not_found` like the other folder verbs | `TestFolderAutomations_MissingFolder` |
| Folder not a git repo | `not_git`; `--set`/`--untrack` refused | `TestFolderAutomations_NotGit` |
| A `.gitignore` negation un-ignores the dir while our line is set | `overridden`, `--untrack` refused, `--set git` removes our line | `TestFolderAutomations_NegationOverridesOurLine` |
| Our line and a `.gitignore` rule both ignore the dir | `local`; `--set git` → `ignored_elsewhere` with `ignored_by` | `TestFolderAutomations_OurLineAndGitignoreBoth` |
| Session worktree made under Only on This Mac | no recipe dir there; an ignored recipe written there keeps the worktree in cleanup | `TestFolderAutomations_SessionWorktreeSeesNoRecipesAndKeepsAnIgnoredOne` |
| Folder leaves the bench | exclude line stays | `TestProjNN_FolderRemoveKeepsAutomationsExclude` (§6 inventory) |
| App relaunched after `--untrack`, before the owner commits | `staged_removal` lists the paths; the row shows the commit hint again | `TestFolderAutomations_ReportsStagedRemoval` |
| Owner commits, then switches back to In Git | the files are untracked and no longer ignored → show in `git status` as untracked; the row's In Git caption warns "Recipes will show up in git status" | Swift `FolderAutomationsViewModelTests` caption test |

## 5. Desktop

Mockup: [`docs/design/mockups/2596-automations-local/`](../../design/mockups/2596-automations-local/README.md).

- The **Agent Settings** page screen (`AgentSettingsScreen`, header menu **Agent Settings…**) gets a `SettingsSection(title: "Automations")` below "Folder rules", with one `SettingRow` per live bench folder of the workbench (`vm.benchFolders[project.id]`, main folder first). No new window or sheet (D8). The main folder's row carries the caption "New automations are saved here" (§1 "Several folders on one workbench"). The screen's subtitle gains "…and where its automations live".
- Each row: the folder name, a `KitSegmentedPicker` In Git / Only on This Mac, the state caption (§1), the shared-checkout caption (always, for git folders). Not a git repository: the caption only, no picker.
- When `tracked` is non-empty and the state is `local` or `ignored_elsewhere`: "These recipes are still in git:" + the list + **Remove from Git…** (kit secondary button) → a confirmation dialog — the short blocking flow a sheet/dialog is for ("Watchtower stages their removal with `git rm --cached`. The files stay in this folder; another checkout that pulls the commit loses its copies, so copy them somewhere outside that checkout first. Commit the change yourself.") → `--untrack`.
- When `staged_removal` is non-empty: "Removal staged. Commit it yourself to finish." No commit button.
- `WorkbenchCLI+Folders.swift`: `folderAutomations(workbenchID:folderID:set:untrack:)` decoding `FolderAutomations`. `FolderAutomationsViewModel` (`@MainActor`, loads every folder's state when the screen appears, re-reads a folder after each write; errors shown inline on that row).
- Shots: `AgentSettingsShotFixtures.screen()` gains the section on fixture folders (`acme-app` local with two tracked recipes, `acme-docs` git, `notes` not git) in `DesignShotCatalog`; `make desktop-shots` light/dark are looked at and attached to the PR. Before the umbrella merges, the shots go to the owner as a review ask (`kind: review`, the PNGs plus the mockup), as the style guide asks of a new screen — the owner asked for that in ask #2086.

## 6. Docs

- `docs/guide/features/workbench/folders.md` (7.3 KB with cards, room): new `### Keep automations out of git` (where the switch is, one row per folder and new recipes going to the main folder, what it writes, linked worktrees, session worktrees, the line left behind when a folder leaves the bench, how to drop it) with a Learn card (`since: next`, `area: automations` — `workbench` is not in the Learn vocabulary).
- `docs/guide/features/automations-recipes.md:81` says a workbench recipe lives in `.watchtower/automations/` "so it travels with the repository" — rewritten to "…so it travels with the repository, unless the folder keeps automations on this Mac ([Folders](../../guide/features/workbench/folders.md#keep-automations-out-of-git))", trimming elsewhere on that page if `TestFeaturePagesUnder8KB` (size without Learn cards) needs it. `docs/guide/features/automations.md` names no repository behaviour and is not touched.
- `docs/features/automations.md` "Workbench automations": one paragraph on the setting. `docs/features/workbench.md`: the new verb under folders. `docs/features/README.md` summary line updated.
- `docs/inventory/workbench.md`: a new contract PROJ-NN "a bench folder's automations exclude line survives remove/delete" with its guard test.

## 7. The watchtower repository and downstream checkouts (follow-up, after the feature merges)

The watchtower folder: set it to Only on This Mac and untrack the four recipes in a follow-up PR into main (`git rm --cached`, one commit "chore: keep workbench recipes out of git"). The untrack commit is made in a worktree; no checkout's working tree is touched by it.

A downstream private checkout that merges from this repository tracks the same four files and may have changed some of them. When it next merges an upstream that deletes them, git deletes every recipe it did not change since the merge base, and a recipe it did change becomes a modify/delete conflict.

Handling, decided by the owner through an ask **before** the watchtower untrack PR merges:
- **A (recommended):** in the downstream checkout, commit any recipe edits, switch its folder to Only on This Mac, and commit its own `git rm --cached` of the four recipes. The later upstream merge then sees "deleted on both sides" and leaves the files on disk, ignored.
- **B:** keep them tracked downstream (git as backup): merge upstream with `--no-commit`, `git checkout HEAD -- .watchtower/automations`, then commit.

Nothing in a downstream checkout is committed, discarded or overwritten by this session without the owner's answer.

## 8. Guard tests touched

Grep of tests reading the touched functions (`EnsureGitExclude`, `RemoveGitExclude`, `readExclude`, `writeExclude`, `AgentSettingsScreen`, `WorkbenchCLI+Folders`, `sessioncleanup` ignored work):

| Test | Fails? | Why / fix |
|---|---|---|
| `TestEnsureGitExclude*`, `TestRemoveGitExcludeRemovesOnlyTheGivenLines` (`internal/devpack/workbench_settings_test.go`) | compile, then pass | `EnsureGitExclude`/`RemoveGitExclude` gain a ctx (plan Task 1), so their test calls add `t.Context()`; assertions and the file format unchanged; the lock file sits in `info/`, not in `exclude` |
| `TestEnsureGitExcludeInALinkedWorktreeUsesTheCommonDir` | no | lock is taken in the common dir too |
| `TestInstallProjectInstallsSkillHookExcludeAndMCP`, codex install/remove, `workbench_legacy_test.go`, `TestSPARE06_*` | no | they assert exclude contents only; a test that lists `info/` would see `watchtower-exclude.lock` — none does (checked) |
| `TestProj02_RemoveLegacyFolderLeavesNothingInstalled` | no | it checks `git status --porcelain` and the exclude text; the lock file is inside `.git`, invisible to status |
| `internal/workbenchgit` worktree/spare/include tests (`ensureExcludeLine` callers) | no | same lines appended; the lock only serializes |
| `TestProj04_ResyncKeepsAnEditedLegacySkill` | no | exclude content unchanged |
| Swift `WorkbenchDeleteSummaryTests` | no | copy unchanged |
| Swift `AgentSettings*` tests, `DesignShotCatalog` agent-settings shot | shot changes on purpose | fixture gains the section; the shot is regenerated and looked at |
| `internal/sessioncleanup` ignored-work tests | no | behaviour unchanged; the new test only uses it |
| `docs/guide` `TestFeaturePagesUnder8KB` | must stay green | §6 trimming |

## 9. Plan shape

One umbrella `feature/2596-automations-local`:
1. Go: devpack lock + helpers, `workbenchgit` reads, the verb, tests (§2–4).
2. Desktop: Agent Settings section, view model, CLI call, shots, tests (§5). Depends on the JSON contract only, so it runs in parallel with Task 1.
3. Docs (§6).
4. Follow-up PR (§7) after the umbrella merges and the downstream-checkout ask is answered.
