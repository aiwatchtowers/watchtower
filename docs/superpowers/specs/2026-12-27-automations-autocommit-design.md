# Automations commit themselves in In Git folders

**Target:** #3778. **Design:** approved (ask #3240), [design.md](../../design/mockups/automations-autocommit/design.md), [mockup](../../design/mockups/automations-autocommit/index.html).

## Problem

In a bench folder set to **In Git** the app writes `<folder>/.watchtower/automations/<slug>.md` and stops there. The file stays untracked until the owner notices it in `git status`. The owner chose git, so the app must finish the job: commit the recipe and push it to the default branch, with no action by the owner.

## Decisions

- D1. In an In Git folder the app commits the recipe at once, by itself. — conversation
- D2. No Commit or Push buttons and no work for the owner in the project; the app does everything, including the push to `main`. This overturns D4 of the 2026-12-03 spec ("the app never commits", ask #2073) for saves, edits, deletes and approvals; **Remove from Git…** keeps D4. — conversation
- D3. The behaviour, the card line, the banners, the list row, the Project Setup captions and the three cases that notify. — ask #3240
- D4. Leak Check runs through the repository's own pre-push hook; a repository without hooks gets no check. — this spec (session decision #740)
- D5. The queue is a database table, written in the same transaction as the owner's approval. The folder's In Git state stays read from git and is not stored. — this spec
- D6. Only the Desktop starts the push, through a CLI verb. The daemon never does: it must not reach the Keychain, the ssh agent or a privacy-protected folder. With the app closed, a push waits for its next launch. — this spec
- D7. The push uses the owner's own git setup (hooks, credential helpers, ssh agent) with every prompt off, not `gh`: it must work for any host and behave as the owner's own `git push`. — this spec
- D8. The commit is built without a work tree and pushed from the bench folder, so the hook runs from the checkout the owner has. — this spec, from the experiments in §9
- D9. **Compare…** offers **Keep Mine** and **Take Main's**. The mockup shows only the button that opens it; without a choice there the owner would have no way out. — this spec
- D10. Choosing **In Git** queues the confirmed recipes of that folder that are not in git yet. Recipes left untracked before this feature ships are not pushed until the owner saves or confirms them, or makes that choice again. — this spec
- D11. A failed sign-in, or a missing git identity, is handled as D3's third case (one notification per folder), with git's own words. Retrying cannot fix either. — this spec

## 1. What gets pushed

"Main" below is the default branch `origin` reports (`git ls-remote --symref origin HEAD`), whatever its name; the UI shows the real name.

A recipe is pushed only when all of these hold at the moment of the push:

1. the folder is on the bench and its state is `git` (`ReadFolderAutomations`);
2. the file's bytes are the indexed `recipe_text`, and `confirmed_hash = approval_hash`: the owner approved exactly this text;
3. the text differs from `HEAD`'s. A recipe already committed on the folder's branch reaches main with that branch, so confirming a colleague's recipe never pushes it;
4. the text differs from main's.

If 1, 3 or 4 fails, the queue row is dropped silently. If 2 fails, the row waits for the next confirmation, which refreshes it.

A deletion is pushed when the file is gone from disk and main still has it.

Out of scope: personal recipes, built-in copies, folders without an `origin` remote (the file stays as today and the card shows no git line), recipes edited by hand and not confirmed in the app, and committing any other file.

## 2. The queue

New table `automation_pushes`, one row per recipe path:

| Column | Meaning |
|---|---|
| `path` TEXT PRIMARY KEY | absolute recipe path; no foreign key, because a deletion outlives its automation |
| `workbench_id` | the workbench, `ON DELETE CASCADE` |
| `op` | `write` or `delete` |
| `state` | `pending`, `waiting_network`, `refused_hook`, `conflict`, `refused_remote`, `pushed` |
| `generation` | +1 on every enqueue |
| `pushed_blob` | the blob id this app last put on main, or the one the owner accepted in **Compare…**; `''` = none |
| `detail` | git's or the hook's last lines, at most 2000 characters |
| `attempts`, `next_attempt_at` | the retry schedule |
| `synced` | 0 until the folder was brought into step (§4) |
| `notified_at` | the notification for this state was sent |
| `queued_at`, `updated_at` | UTC |

**Writers.**

| Writer | What it writes |
|---|---|
| `db.ConfirmAutomation` | enqueues `write` for a workbench recipe, in the transaction of the confirmation. This covers the app's save, `confirm`, an approved `save_automation` (Mac, phone or hub) and an installed template once confirmed |
| `db.DeleteIdleAutomation` | enqueues `delete`, in the transaction that removes the row |
| `workbench folder automations --set git` | enqueues the confirmed recipes git does not track (D10) |
| `automations push` (§3) | results, retry times, `synced`, `notified_at` |
| `automations push-resolve` (§6) | the owner's choice in **Compare…** |

**Who wins a race.** An enqueue always wins: it sets `pending`, clears `detail`, `attempts` and `notified_at`, keeps `pushed_blob` and raises `generation`. The pusher writes a result only `WHERE path = ? AND generation = <the one it read>`, so a save made during a push is pushed next and never marked as pushed. If the older text did reach main, the pusher still records `pushed_blob`, without the generation condition; otherwise the newer save would look like a conflict with somebody else.

`ConfirmAutomation` cannot tell whether the folder is In Git (no git call inside a transaction), so it enqueues for every workbench recipe, and the pusher drops what §1 excludes.

## 3. The push

`watchtower automations push [--retry-now] --json` handles every row that is due and prints one result per row. It is refused under an agent's markers and confirmed through the Desktop like the other owner-only verbs (AGENT-07). One process per workspace at a time: a flock on `<workspace>/automation-push.lock`; a second caller exits at once with `busy: true`.

For each row, in `queued_at` order:

1. Check §1. Read `origin`'s default branch and fetch it: `git fetch --no-tags --no-recurse-submodules --no-auto-maintenance origin +refs/heads/<main>:refs/remotes/origin/<main>`, holding the repository's worktree lock as `fetchBase` does (#2470).
2. **Conflict check.** Main's blob for the path must be one the owner's text was built on: the merge base's of `HEAD` and main, `HEAD`'s, or `pushed_blob`. "No file" counts as a blob value. Anything else is `conflict`.
3. Build the commit with a private index file in the scratch folder: `read-tree <main sha>`, `hash-object -w --no-filters`, `update-index --cacheinfo` (or `--force-remove`), `write-tree`, `commit-tree -p <main sha>`. An existing file keeps its mode. The author is the repository's identity. The message is `automations: add|update|delete <slug>`: the slug is already public as the file name, and nothing else of the recipe goes into it. The folder's index, work tree, branch and `HEAD` do not change.
4. `git push --porcelain --no-follow-tags --no-recurse-submodules origin <commit>:refs/heads/<main>` from the bench folder, never forced. The pre-push hook runs there; commit hooks do not run, because `commit-tree` has none.
5. Write the result, then bring the folder into step (§4).

Each network call has the existing budget and each git process its own process group, killed on timeout. The push has a separate 5-minute limit, because a hook may run checks.

**New runner mode.** `gitbin.ExecOwnerPush` is `OwnerArgs` (hooks run, no fsmonitor) with the prompt-free environment of `ownerNetworkEnv`, keeping the owner's credential helpers. It is used only by step 1's network calls and step 4. `ExecOwnerNetwork` and the coach's `Publish` do not change.

**Trust.** The hook and the credential helpers are the ones the owner's own `git push` in that folder would run. An agent that can edit the folder's hook file can already have it run on the owner's next push; the change is that the app now runs it without the owner typing the command. No text from the recipe reaches a command line; the slug is already limited to the recipe file-name pattern.

**Reading the result.** Decided by exit code and porcelain output, never by a hook's wording:

| Result | State |
|---|---|
| exit 0 | `pushed` |
| ref line `[rejected]`, or `[remote rejected]` with a ref-lock reason | somebody pushed first: start again from step 1, up to 3 times in one run, then `pending` with the next retry time |
| any other `[remote rejected]` | `refused_remote` |
| exit 1 and no ref line | `refused_hook`, `detail` = the last lines of stderr |
| step 1's network call fails with a name-resolution, connection or timeout message, or hits its budget | `waiting_network` |
| any other failure of step 1 or 4 (sign-in, permission, no identity) | `pending` twice, then `refused_remote` with git's line |
| the push hits its 5-minute limit | `pending`; at the third time in a row `refused_hook` with "The repository's pre-push hook did not finish in 5 minutes." |

Git runs in the C locale, so the network messages are stable. An unknown message falls into the "any other failure" row: the owner hears about it instead of waiting forever.

**Retries.** 30 s, 2 min, 10 min, then every 30 min. `--retry-now` ignores the wait for `pending` and `waiting_network`. `refused_hook` and `conflict` are retried only after a new enqueue or a resolution. `refused_remote` is retried at app launch and on the next save in that folder, silently if it is refused again.

## 4. Bringing the folder into step

After a successful push, for the bench folder the recipe is in:

1. If a merge, rebase, cherry-pick or revert is in progress, or the index is locked, do nothing; `synced` stays 0 and the next run tries again.
2. Put the pushed blob into the index for that one path (`update-index --cacheinfo`, or `--force-remove` for a deletion), only when the index entry is absent, `HEAD`'s, or one this app pushed. Something else the owner staged there is left alone.
3. If the folder is on main and `HEAD` is an ancestor of the new main, run `git merge --ff-only <new main>` through `OwnerArgs`, as the owner's own pull would. If git refuses because it would overwrite changes, that is not an error: the staged file stays.
4. Set `synced = 1`.

On another branch the file stays staged, so the owner's next commit there may include it. The text is the same as on main, so it merges cleanly. Other checkouts of the repository are not touched; they get the recipe with their next pull.

## 5. When the Desktop runs it

`AutomationPushCenter`, owned by `AppState`, follows `AutomationSessionCenter`'s polling pattern: it reads the queue every 3 s and starts the verb when a row is due and no run is active. It passes `--retry-now` at launch and when the network comes back (`NWPathMonitor`). It never runs git and never writes the database. Quitting the app stops the child's process group.

For an unhandled `refused_hook`, `conflict` or `refused_remote` row it emits one notification and the verb records `notified_at` (`--notified <path>`).

## 6. What the owner sees

As approved in ask #3240. `automations git-status --json` gives the Desktop, per workbench recipe, the line and the banner to show, from the queue row and the folder's state.

| State | Card line | Banner | Button |
|---|---|---|---|
| `pushed`, or the file equals main's | In Git · on main | | |
| `pending` | In Git · pushing to main… | | |
| `waiting_network` | In Git · will be pushed when the network is back | | |
| `refused_hook` | In Git · not on main | Not pushed to main | **Edit** |
| `conflict` | In Git · differs from main | Also changed on main | **Compare…** |
| `refused_remote` | In Git · not on main | \<folder\> does not accept pushes to main | **Project Setup…** |
| no row and the file differs from main's | In Git · not on main | | |

- "Equals main's" is read from the local `refs/remotes/origin/<main>`, with no network call.
- For a failed sign-in or a missing identity the `refused_remote` banner's title is "Could not push to main"; its text is git's line plus "The recipe stays on this Mac."
- The list row changes its last line, in the warning tone, only in the three banner cases. A failed run keeps priority on that line.
- A deleted recipe has no card. Its `refused_hook` or `conflict` notification opens the Automations tab, and its Project Setup row says "The deletion of `<slug>` is not on main".
- Project Setup's In Git row says "Recipes are committed and pushed to main automatically." While rows wait it adds "1 recipe is waiting for the network. Watchtower will push it by itself." The "Recipes will show up in git status" warning stays only for untracked recipes that are not queued.
- **Compare…** opens a sheet with main's text and this Mac's, in the existing diff view. **Keep Mine** runs `automations push-resolve <path> --keep mine --main-blob <id>`: that blob becomes `pushed_blob` and the row `pending`. If main moved again since the sheet opened, the push finds a new conflict instead of overwriting it. **Take Main's** (`--keep main`) writes main's text through `Indexer.WriteRecipe`, or removes the file when main has none, and drops the row. The automation then needs the owner's confirmation if its approval hash changed (AUTO-06). Both verbs are owner-only. Closing the sheet changes nothing.

**Notification.** One new kind, `automation.not_pushed`, category `automations`, title "Automation not pushed", Mac and phone capable like `automation.disabled`. The key is `automation.not_pushed:<path hash>:<generation>`, or per folder for `refused_remote`, so a retry never repeats it. A click opens the recipe, the compare sheet or Project Setup. The body names the recipe and the reason's kind, never the hook's output, which may quote the text it refused.

## 7. Failures

| Failure | Result | Test |
|---|---|---|
| The app dies after the file is written, before the confirmation | no row; the recipe is unconfirmed as today | T1 |
| It dies after the confirmation | the row was committed with it; pushed at the next launch | T1 |
| The pusher dies before the push | nothing in the folder or on main changed; the leftover index file is removed by the next run | T2 |
| It dies after the push, before the result is written | the next run finds main equal to the file, marks `pushed` and does §4 | T2 |
| It dies between staging and the fast-forward | `synced` is 0; the next run finishes | T3 |
| Delete: it dies after the row is gone, before the file is removed | the `delete` row finds the file present; after 1 minute it is dropped, and the rescan indexes the file again, unconfirmed, as today | T1 |
| The network drops during the push | main has the commit or not; the next run compares and continues | T2 |
| Two folders or two apps push the same repository | main takes one, the other is `[rejected]` and starts again from the new main | T2 |
| The folder leaves the bench, is moved, or becomes Only on This Mac | the row is dropped | T2 |
| The hook hangs | killed with its process group at 5 minutes | T2 |
| The owner saves during a push | the generation check keeps the new save pending | T1, T2 |

## 8. Work and tests

Tests use real git in temporary repositories with a bare `origin` (`gittest.DisableBackgroundGit()`), a fake clock and no waiting. Every subprocess is reaped in `t.Cleanup`.

| Task | Covers | Main tests |
|---|---|---|
| T1 Queue | §2: migration, both transactions, `--set git` | `TestConfirm_EnqueuesPushInOneTransaction`, `TestDeleteIdle_EnqueuesDelete`, `TestEnqueue_WinsOverARunningPush`, `TestConfirm_PersonalEnqueuesNothing`, `TestSetGit_QueuesConfirmedUntracked` |
| T2 Push | §1, §3: runner mode, commit building, results, retries | one test per row of the result table and per §1 condition; `TestPush_LeavesFolderUntouched` (index, `HEAD`, branch, dirty and unpushed files), `TestPush_HookRunsInFolder`, `TestPush_NeverForces`, `TestPush_ResumesAfterCrash`, `TestPush_KillsHangingHook`, `TestAgent07_AutomationsPushRefusedUnderAgent` |
| T3 Step | §4 | on main; on a branch; with the owner's commits; with a dirty conflicting file; with foreign staged content; during a rebase; resume with `synced = 0` |
| T4 Status and resolve | §6: `git-status`, `push-resolve` | one test per state; `TestResolve_KeepMineAfterMainMovedConflictsAgain`, `TestResolve_TakeMainNeedsConfirmation`, `TestAgent07_PushResolveRefusedUnderAgent` |
| T5 Notification | §6 kind on both sides, routing | catalogue tests; one notice per generation; one per folder; the body carries no hook output |
| T6 Desktop center | §5 | start when due, one run at a time, network return, quit stops the child, launch retry |
| T7 Desktop UI | §6 card, banner, row, sheet, Project Setup | presentation tests per state, design shots |
| T8 Documents | §10 | `go test ./docs/guide` |

## 9. Checked in throwaway repositories (git 2.54)

- A commit made with a private index and `commit-tree`, pushed from a dirty feature branch: main got only the recipe; the branch, the dirty file and an unpushed commit stayed as they were.
- The pre-push hook ran in the bench folder, and its refusal gave exit 1 with no ref line. A stale base gave `[rejected]`, a server refusal `[remote rejected]`, a missing remote exit 128.
- From a scratch worktree with no checkout, a relative `core.hooksPath` found no hook and the push went through **unchecked**. A full checkout per push would fix that but writes the whole repository each time. Hence D8.
- If the folder's branch does not have the hook file, no hook runs, as with the owner's own push from that branch.
- An identical recipe that is untracked or unstaged blocks both a fast-forward and a switch to main; staged, it blocks neither.

## 10. Guard tests and documents

| Test | Breaks? | What changes |
|---|---|---|
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | yes | add the table, regenerate |
| `internal/aoh/journal/tables_test.go` (tables sent to the always-on host) | yes, until the table has a class | `internal/aoh/journal/tables.go` lists it as `HostLocal`: the queue belongs to one Mac's checkout and is never sent |
| `TestCatalog_Table`, `commands_test.go:145`, `testdata/catalog.json`, `NotificationRuleTests.swift:68` | yes | 23 kinds become 24; no assertion is relaxed |
| `FolderAutomationsViewModelTests` (`testCaptionsPerState`, `testInGitWithUntrackedRecipesWarns`) | yes | the new captions; the warning test gets a queued and a not-queued case |
| `AutomationListSectionsTests` | no | the row line gains a case and keeps the old ones |
| `internal/workbenchgit/publish_test.go` (coach commits carry `--no-verify`), `TestExecOwnerNetwork_*` | no | neither path changes |
| `TestProj25_FolderRemoveKeepsAutomationsExclude`, `TestFolderAutomations_*`, `internal/workbenchgit/automations_test.go` | no | the exclude logic does not change |
| `TestAuto06_*`, `TestAutomationIndex_ConfirmRefusesStaleHash`, `authoring/save_test.go` | no | the confirmation rule does not change; a refused confirmation enqueues nothing |
| `TestDeleteIdleAutomation*`, `cmd/automations_test.go`, `cmd/automations_templates_test.go` | no | one more row in a table they do not read |

No guard test is weakened. `docs/inventory/automations.md` gets a new contract, **AUTO-14**: the app pushes only a text the owner approved, only that one file, never forced, and never overwrites somebody else's change on main.

Documents: `docs/features/automations.md` (and its stale "Agent Settings → Automations"), `docs/features/notifications.md`, `docs/features/README.md`, `docs/guide/features/workbench/folders.md`, `docs/guide/reference/cli.md`, and a note on D4 of the 2026-12-03 spec that D2 here replaces it.
