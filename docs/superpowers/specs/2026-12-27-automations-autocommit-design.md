# Automations commit themselves in In Git folders

**Target:** #3778. **Design:** approved in two rounds (asks #3240 and #3242), [design.md](../../design/mockups/automations-autocommit/design.md), [mockup](../../design/mockups/automations-autocommit/index.html).

## Problem

In a bench folder set to **In Git** the app writes `<folder>/.watchtower/automations/<slug>.md` and stops there. The file stays untracked until the owner notices it in `git status`. The owner chose git, so the app must finish the job: commit the recipe and push it to the default branch, with no action by the owner.

## Decisions

- D1. In an In Git folder the app commits the recipe at once, by itself. — conversation
- D2. No Commit or Push buttons and no work for the owner in the project; the app does everything, including the push to `main`. This overturns D4 of the 2026-12-03 spec ("the app never commits", ask #2073) for saves, edits, deletes and approvals; **Remove from Git…** keeps D4. — conversation
- D3. The behaviour, the card line, the banners, the list row, the Project Setup captions and the cases that notify. — ask #3240, extended by ask #3242
- D4. Leak Check runs through the repository's own pre-push hook; a repository without hooks gets no check. — this spec (session decision #740)
- D5. The queue is a database table, written in the same transaction as the owner's approval. The folder's In Git state stays read from git and is not stored. — this spec
- D6. Only the Desktop starts the push, through a CLI verb. The daemon never does: it must not reach the Keychain, the ssh agent or a privacy-protected folder. With the app closed, a push waits for its next launch, and the file stays untracked until then. — ask #3242
- D7. The push uses the owner's own git setup (hooks, credential helpers, ssh agent) with every prompt off, not `gh`: it must work for any host and behave as the owner's own `git push`. — this spec
- D8. The commit is built without a work tree and pushed from the bench folder, so the hook runs from the checkout the owner has. — this spec, from the experiments in §9
- D9. **Compare…** opens in the side panel and offers **Keep Mine** and **Take Main's**. — ask #3242
- D10. Choosing **In Git** in a folder that has confirmed recipes outside git asks first, with their names, then queues exactly those. Recipes left untracked before this feature ships are not pushed until the owner saves or confirms them, or makes that choice again. A recipe confirmed before this feature goes at once, with the text it has now, without a new Review and Confirm. — ask #3242, ask #3299
- D11. A failed sign-in, or a missing git identity, has its own banner with git's own words and **Try Again**, and one notification per folder. — ask #3242
- D12. A deleted recipe that is still on main stays in the list until it is settled. — ask #3242
- D13. The queue keeps the approved text itself, and that text is what gets pushed, never the file as it is at push time. The approval hash leaves out the name, the description, the button label and `pause_timeout_hours`, so a "still confirmed" file can hold text nobody approved. — this spec
- D14. If the folder's branch lacks the hook file that main has, the push runs from a temporary full checkout of main, so the check is not skipped. — this spec
- D15. A text edited outside the app gets a way to main: the existing confirmation banner and review. The banner after a hook refusal shows the check's findings, not its last line. — ask #3243
- D16. Confirming a text that is already committed on the folder's branch does not push it; saving it in the app does. This narrows the design of ask #3240, where a confirmation pushed from any branch. Otherwise checking a colleague's unfinished branch would put its recipe on main before its review. — this spec
- D17. The base is the folder's `HEAD` at the approval, stored in the row; the conflict check never uses the `HEAD` of the moment of the push. A recipe waits for minutes to hours (a hook, no network), and main merged into the branch meanwhile would make a colleague's newer version look like the one the owner's text is built on. — found in the final review

## 1. What gets pushed

"Main" below is the default branch `origin` reports (`git ls-remote --symref origin HEAD`), whatever its name; the UI shows the real name.

What goes out is the **approved text**: the bytes stored in the queue row when the owner approved them (D13). An edit made to the file afterwards, by hand or by an agent, never goes out with it; it needs its own save or confirmation in the app.

A row is pushed only when all of these hold at the moment of the push. "No file" counts as a text, so the same rules cover a deletion.

1. The folder is on the bench and its state is `git` (`ReadFolderAutomations`).
2. The approved text differs from main's. If it is equal, the row becomes `pushed` without a push, and §4 runs.
3. The owner saved, approved or deleted this text **in the app** (`saved_here`, §2), **or** the text differs from `HEAD`'s. So a text the owner wrote always goes to main, also when it is an older version already committed on the branch. A text that is committed on the folder's branch and that the owner only confirmed (`automations confirm`, to let it run) stays there: it reaches main with that branch, through its review. This holds also when the app has pushed the recipe before.
4. For a deletion, the file is gone from disk (§7).

If 1, 3 or 4 fails, the row becomes `idle`: nothing is pushed and no notification is sent. The row is not deleted, so what the app knows about main (`pushed_blob`, `pushed_commit`) is kept. The card then says where the text is (§6). An approved text therefore ends on main or in a state the owner sees.

Out of scope: personal recipes, built-in copies, folders without an `origin` remote (the file stays as today and the card shows no git line), recipes edited by hand and not confirmed in the app, and committing any other file.

## 2. The queue

New table `automation_pushes`, one row per recipe path:

| Column | Meaning |
|---|---|
| `path` TEXT PRIMARY KEY | absolute recipe path; no foreign key, because a deletion outlives its automation |
| `workbench_id` | the workbench, `ON DELETE CASCADE` |
| `op` | `write` or `delete` |
| `recipe_text` | `write`: the exact approved bytes. `delete`: the text that was deleted, for the list row and **Restore** |
| `state` | `pending`, `waiting_network`, `refused_hook`, `conflict`, `refused_remote`, `refused_setup`, `pushed`, `idle` (nothing to push, §1) |
| `saved_here` | 1 when the text came from a save, an approved `save_automation`, a deletion or the In Git question; 0 from a bare `automations confirm`. A confirm of the text the row already holds keeps the 1 |
| `generation` | +1 on every enqueue and every owner's choice (§6) |
| `pushed_blob` | the blob id this app last put on main, found there equal to the approved text, or the owner accepted in **Compare…**. `''` with a `pushed_commit` = main has no such file, for example after a pushed deletion |
| `pushed_commit` | the commit of main that `pushed_blob` was seen in; `''` = the app knows nothing about this path on main yet |
| `base_commit` | the commit the folder's `HEAD` named when the owner approved the text (D17). Every enqueue replaces it; `''` = unknown |
| `main_exact` | 1 after **Keep Mine**: the push may replace only `pushed_blob` (§3 rule 2). Every enqueue, **Take Main's**, **Restore** and a finished push clear it; a retry, a wait and a refusal keep it |
| `detail` | git's or the hook's last lines, at most 2000 characters |
| `attempts`, `next_attempt_at` | the retry schedule |
| `synced` | 0 until the folder was brought into step (§4) |
| `notified_at` | the notification for this state was sent |
| `queued_at`, `updated_at` | UTC |

`pushed` and `idle` rows are kept: the conflict check (§3) reads their `pushed_blob` and `pushed_commit`.

**Writers.**

| Writer | What it writes |
|---|---|
| `db.ConfirmAutomation` | enqueues `write` with the text for a workbench recipe, in the transaction of the confirmation. The caller says whether the text was saved in the app (`saved_here`). It now takes the content hash of the text the owner saw and refuses (`ErrHashMismatch`) when the row holds another one; `automations confirm` gets `--content-hash`, which the Desktop always passes; a hash that is not the one of the text in the owner's window is refused before the window opens. This covers the app's save, `confirm`, an approved `save_automation` (Mac, phone or hub) and an installed template once confirmed |
| `db.DeleteIdleAutomation` | enqueues `delete`, in the transaction that removes the row; for a workbench recipe `automations delete` first refuses a file whose text is not the indexed one, so Restore gives back the text that was deleted |
| `workbench folder automations --set git --push <path>…` | enqueues the named recipes that are confirmed and that git does not track (D10). Without `--push` it only prints them. A recipe that appeared after the question was asked is therefore not pushed. Nor is one whose `write` row holds another text: the current text was not approved in the app, and its card asks for the confirmation (§6). Nothing is queued unless the folder's state, read again after the change, is In Git |
| `automations push` (§3) | results, retry times, `synced`, `notified_at` |
| `automations push-resolve` (§6) | the owner's choice in **Compare…**, **Restore** |

**The base.** Each of the enqueuing writers reads the folder's `HEAD` with a local git call before its transaction, and before the check that the file still is the text the owner was shown, so a pull between the two fails that check or leaves the older base. A confirmation or deletion of a text the folder no longer holds, a folder without git or without a commit, and a read that fails all store `''`; none of them stops the owner's save. An owner's choice (§6) keeps the row's base: after **Keep Mine** only `pushed_blob` counts, and **Take Main's** and **Restore** queue nothing.

**Who wins a race.** An enqueue always wins: it sets `pending`, clears `detail`, `attempts`, `notified_at` and `main_exact`, keeps `pushed_blob` and raises `generation`. The pusher writes a result only `WHERE path = ? AND workbench_id = ? AND generation = ?` with the values it read (a workbench that was removed and added again has a new id), so a save made during a push is pushed next and never marked as pushed. If the older text did reach main, the pusher still records `pushed_blob`, without the generation condition; otherwise the newer save would look like a conflict with somebody else. An owner's choice is refused when `generation`, `state`, `pushed_blob` or `pushed_commit` changed; **Keep Mine** and **Take Main's** also carry the `generation` that the panel showed.

`ConfirmAutomation` cannot tell whether the folder is In Git (no git call inside a transaction), so it enqueues for every workbench recipe, and the pusher sets aside (`idle`) what §1 excludes.

## 3. The push

`watchtower automations push [--retry-now | --path <recipe>] --json` handles every row that is due and prints one result per row. It is refused under an agent's markers and confirmed through the Desktop like the other owner-only verbs (AGENT-07). One process per workspace at a time: a flock on `<workspace>/automation-push.lock`; a second caller exits at once with `busy: true`.

For each row, in `queued_at` order:

1. Check §1, again on every try after a race. Read `origin`'s default branch and fetch it: `git fetch --no-tags --no-recurse-submodules --no-auto-maintenance --refmap= origin +refs/heads/<main>:refs/remotes/origin/<main>`, holding the repository's worktree lock as `fetchBase` does (#2470).
2. **Conflict check.** The push goes on only when main's blob for the path is `pushed_blob` (with `pushed_commit` set; "no file" compares equal to `''`), or, when the owner's folder has already caught up with what this app pushed, the text the approved one is built on. Exactly: with `base_commit` as the base (D17), its blob or that of its merge base with main is accepted only if `pushed_commit` is empty or an ancestor of that merge base, and never after **Keep Mine** (`main_exact`): the owner chose over one version of main, and a newer one that the folder pulled meanwhile is not it. When `base_commit` is `''` or git no longer has it, there is no such text: the push goes on only when main has no file and the app never put one there. Anything else is `conflict`. So a colleague who reverts the app's push on main is a conflict too, not an old text to overwrite. Rows of one run share a fetched main; a conflict found on one that an earlier row fetched is written only after a fresh fetch says the same.
3. Build the commit with a private index file in the scratch folder: `read-tree <main sha>`, `hash-object -w --no-filters`, `update-index --cacheinfo` (or `--force-remove`), `write-tree`, `commit-tree -p <main sha>`. An existing file keeps its mode. The commands of steps 2 and 3 that read objects ignore the owner's `git replace` refs, which the server does not know. The author is the repository's identity. The message is `automations: add|update|delete <slug>`: the slug is already public as the file name, and nothing else of the recipe goes into it. The folder's index, work tree, branch and `HEAD` do not change.
4. `git push --porcelain --no-follow-tags --no-recurse-submodules --force-with-lease=refs/heads/<main>:<main sha> origin <commit>:refs/heads/<main>` from the bench folder, never forced. The lease makes git refuse unless main still is the commit step 3 built on. Without it, when main was reset to an earlier commit after the fetch (a leaked file taken off it), a plain push would be a fast-forward that brings the removed commits back. The lease alone would allow any rewrite, so the commit's only parent is first proven to be `<main sha>`: with both, every accepted push is a fast-forward by one commit. Directly before git starts, after the hook lookup and the checkout below, everything is read again, in this order: the comparison of step 2 against the same main; §1, git's answer about the folder included; `HEAD`; then, without git, whether the folder is on the bench and In Git, and the row's generation. When the comparison no longer says to push, or `HEAD` is not the commit it was made with, the row starts again from step 1, within the same 3 tries. A change made after its own read in this list, or while git and its hook run, is not seen. The pre-push hook runs there; commit hooks do not run, because `commit-tree` has none.
   **Missing hook (D14):** when `git rev-parse --git-path hooks/pre-push` names a place where the file is absent or not executable, its path is looked up in main's tree: as configured and with its links followed, against the folder's own and every registered work tree. If main has it, the push runs from a detached scratch worktree of main (full checkout, `LockWorktrees`, removed afterwards). If that checkout cannot be made, or it cannot be shown that main has no such hook, the row stays `pending`; it is never pushed without the hook. Backstop: when the lookup finds nothing, but the hook's place is in a work tree and main has a file named `pre-push` anywhere, that is an error naming the file. The same error when that place's folder is gone and the end of its path, from any folder on, may be a hook on main. git's own hooks folder (missing or not, whatever `core.hooksPath` says) and an existing folder outside every work tree still push; the latter goes through the backstop when git does not name the main checkout (a linked worktree of a `--separate-git-dir` repository). husky's generated `_/pre-push` is runnable but passes without the script one folder up: when only main has that script, that is an error too, not a push.
5. Write the result, then bring the folder into step (§4).

Each network call has the existing budget and each git process its own process group, killed on timeout. The push has a separate 5-minute limit, because a hook may run checks.

**New runner mode.** `gitbin.ExecOwnerPush` is `OwnerArgs` (hooks run, no fsmonitor) with the prompt-free environment of `ownerNetworkEnv`, keeping the owner's credential helpers and ssh. The ssh program is the one git itself would take: `GIT_SSH_COMMAND`, `core.sshCommand`, `GIT_SSH`, then `ssh`. The options that stop it from asking are added only when that program is OpenSSH, because another one may not know them. It is used only by step 1's network calls and step 4. `ExecOwnerNetwork` and the coach's `Publish` do not change.

**Trust.** The hook and the credential helpers are the ones the owner's own `git push` in that folder would run. An agent that can edit the folder's hook file can already have it run on the owner's next push; the change is that the app now runs it without the owner typing the command. No text from the recipe reaches a command line; the slug is already limited to the recipe file-name pattern.

**Reading the result.** Decided by exit code and porcelain ref lines (flag, tab, refs, tab), never by a hook's wording; the hook's own output on stdout is not a ref line:

| Result | State |
|---|---|
| exit 0 | `pushed` |
| ref line `[rejected]`, or `[remote rejected]` with a ref-lock reason | somebody pushed first: start again from step 1, up to 3 times in one run, then `pending` with the next retry time |
| any other `[remote rejected]` | `refused_remote` |
| exit 1 and no ref line (when git's last line says the connection broke: the two rows below) | `refused_hook`, `detail` = stderr without git's own `error:` and `hint:` lines at its end |
| step 1's network call hits its budget, or it or the push fails with a name-resolution, connection or timeout message, or the push's connection broke ("unexpected disconnect", "the remote end hung up unexpectedly"). Not when git printed an HTTP status ("RPC failed; HTTP 403"): that is an answer of the server, the row below | `waiting_network` |
| any other failure of step 1 or 4 (sign-in, permission, no identity, an HTTP status) | `pending` twice, then `refused_setup` with git's line |
| the push hits its 5-minute limit | `pending`; at the third time in a row `refused_hook` with "The repository's pre-push hook did not finish in 5 minutes." |

Git runs in the C locale, so the network messages are stable. What the server itself prints (`remote:` lines) is not read as a network message. An unknown message falls into the "any other failure" row: the owner hears about it instead of waiting forever.

**Retries.** 30 s, 2 min, 10 min, then every 30 min. `--retry-now` ignores the wait for `pending` and `waiting_network`. `refused_hook` and `conflict` are retried only after a new enqueue or a resolution. An `idle` deletion is retried only by **Try Again**. `refused_remote` and `refused_setup` are retried at app launch, on the next save in that folder and by **Try Again** (`--path`), silently if refused again.

## 4. Bringing the folder into step

After a successful push, and after a push that was not needed because main already held the text, for the bench folder the recipe is in. The folder's state is looked at again first: a folder that is no longer `git`, or has left the bench, gets nothing, and `synced` becomes 1.

"The pushed commit" is the one main had when it held the text (`pushed_commit`); after **Take Main's**, and after a **Restore** without a conflict, it is the main this Mac knows. The step fetches nothing itself; only in a partial clone may git fetch what is missing, for the merge as the owner's own pull does, and for a look into the history of main (item 3), which is read only when neither `HEAD` nor the file on disk settles the question.

A step that is tried later for a `pushed` row first looks for the pushed commit in this Mac's `origin/<main>`. If it is not there, or the ref is gone, the step ends and touches nothing: main may have been reset, and the step must not bring back what was taken back. A clone whose fetch setting leaves main out does not move `origin/<main>` when it pushes, looks the same and ends the same way; the owner's own pull brings the recipe. An error while reading is tried again. The step directly after the push does not ask.

For an `idle` row, left by **Restore**, a later try first compares the recipe in this Mac's `origin/<main>` with what the owner knows: the row's text, or `pushed_blob`. If main got another text meanwhile, or lost the recipe, the step ends and touches nothing: the folder must not go past the text **Restore** checked, or the next save would overwrite a version the owner never saw.

1. If a merge, rebase, cherry-pick, revert or bisect is in progress, the index is locked, or the recipe's index entry is unmerged (a conflicted `stash pop`), do nothing; `synced` stays 0 and a later run tries again, after 30 s and then every 2 min. This is asked again directly before the index is written.
2. If `HEAD` already contains the pushed commit, there is nothing to do, and the index is left alone: the folder may hold a newer text by now.
3. Put the pushed commit's version of the recipe, its blob and its mode, not the file as it is on disk, into the index for that one path (`update-index --cacheinfo`, or `--force-remove` for a deletion), unless the entry there is the owner's work. It is not when:
   - it is a file that the history of main has held at this path, not below it, up to the pushed commit (an earlier step staged it);
   - it is absent, and `HEAD` has no file there either, or the history of main deleted the path (an earlier step staged the removal). The owner's own `git rm --cached` of a recipe main never deleted stays;
   - it is `HEAD`'s, a commit of the owner's that main never held, and the file on disk is already main's version, as it is or as git would stage it (for a deletion: there is no file). So after **Take Main's**, or a save from the app over the owner's commit. A commit of the owner's with main's text and another mode is left as it is.

   Anything else is left alone, and the step counts as done.
4. If the folder is on main and `HEAD` is an ancestor of the pushed commit, run `git merge --ff-only <pushed commit>` through `OwnerArgs`, as the owner's own pull would; the branch is read again directly before it. It goes to the pushed commit, not to the newest `origin/main`: what a colleague pushed since is the owner's to pull. If git refuses because it would overwrite changes or an ignored file, or because the owner's `merge.verifySignatures` does not accept the commit, that is not an error: the staged file stays. A merge that broke for another reason (a full disk, an unreadable object, a lock) is tried again. git does not take back a merge that broke part-way: the files it already wrote stay on disk, while the index and `HEAD` do not move. A later try may then be refused over those files, which ends the step.

   Neither write, to the index or by the merge, starts after the run was stopped (the app quits), and neither is stopped with it once it began: a git killed half-way leaves its lock or half a checkout. The command ends when git does. Each write has the push's 5-minute limit, the merge together with the owner's `post-merge` hook. At the limit git is asked to end (SIGTERM, so that it removes its locks) and killed 5 s later if it has not; the step is tried again.
5. Set `synced = 1`.

On another branch the file stays staged, so the owner's next commit there may include it. The text is the same as on main, so it merges cleanly. Other checkouts of the repository are not touched; they get the recipe with their next pull.

## 5. When the Desktop runs it

`AutomationPushCenter`, owned by `AppState`, follows `AutomationSessionCenter`'s polling pattern: it reads the queue every 3 s and starts the verb when a row is due and no run is active. It passes `--retry-now` at launch and when the network comes back (`NWPathMonitor`). It never runs git and never writes the database. Quitting the app stops the child's process group. A write to the folder that git has begun still ends by itself (§4).

For an unhandled `refused_hook`, `conflict`, `refused_remote` or `refused_setup` row it emits one notification and the verb records `notified_at` (`--notified <path>`).

## 6. What the owner sees

As approved in asks #3240 and #3242, plus three things added in the spec review and shown in the updated mockup: the "Not on main yet" banner (D15) and the lines "committed here, not on main yet" (D16) and "main has a newer version". `automations git-status --json` gives the Desktop, per workbench recipe, the line and the banner to show, from the queue row and the folder's state.

| State | Card line | Banner | Button |
|---|---|---|---|
| `pending` | In Git · pushing to main… | | |
| `waiting_network` | In Git · will be pushed when the network is back | | |
| `refused_hook` | In Git · not on main | Not pushed to main | **Edit** |
| `conflict` | In Git · differs from main | Also changed on main | **Compare…** |
| `refused_remote` | In Git · not on main | \<folder\> does not accept pushes to main | **Project Setup…** |
| `refused_setup` | In Git · not on main | Could not push to main | **Try Again** |
| the file equals main's | In Git · on main | | |
| it equals `pushed_blob` or the merge base's text | In Git · main has a newer version; In Git · not on main for an `idle` row when main has no such file | | |
| it equals `HEAD`'s | In Git · committed here, not on main yet | | |
| anything else | In Git · not on main | Not on main yet | **Review…** |

The first matching row wins. The six queue states come first. The last four rows are for `pushed`, `idle` and no row at all: there the file itself decides, never the stored state, so an edit made after a push is noticed.

- "Equals main's" is read from the local `refs/remotes/origin/<main>`, with no network call.
- The `refused_setup` banner's text is git's last line plus "The recipe stays on this Mac." The `refused_remote` banner's text is that sentence alone, the `conflict` banner's "Your version runs on this Mac." For a deletion the last two say "You deleted it here." instead, and `refused_setup` shows git's last line alone.
- The `refused_hook` banner's text is "The repository's check said:" and up to three lines of `detail`: the lines that name the recipe's file, or, when none does, the last three lines. Leak Check prints its findings with the file and the line and ends with general advice, so the findings are what the owner sees. Each line is cut at 200 characters; the whole `detail` is in the banner's tooltip. Without output: "The repository's check refused it."
- **A text edited outside the app**, or an old recipe never put in git (D10). In the last row of the table the card shows today's confirmation banner and its button, titled "Not on main yet", with the text "This version is not on main. Confirm it to push it." The text is true for both cases: an old recipe may well have been saved in the app. **Review…** opens the editor on the unchanged bytes as today. Here its **Changed** box also lists the fields the approval hash leaves out (name, description, button label, `pause_timeout_hours`), and its confirm button is on although the hash is already confirmed. The button is also on for every write in `conflict` or `refused_hook`. Confirming queues the text. If the edit also changed the approval hash, the automation is stopped as today and there is still one banner, with today's title first: "Needs your confirmation", "It won't run until you confirm it. Then it goes to main." "Then it goes to main." is added only in this last row, where confirming does push. In every other row the banner keeps today's text without it: a text already on main or committed on the branch is not pushed by a confirmation (D16). A queue banner never replaces "Needs your confirmation"; it is shown below it. If the approval hash did not change, the automation keeps running; the list row and the notifications stay quiet.
- The list row changes its last line, in the warning tone, only in the banner cases: "Not on main: the repository's check refused it", "Also changed on main", "<folder> does not accept pushes to main", "Could not push to main". A failed run keeps priority on that line.
- **A deleted recipe** with a `delete` row in one of the four refused states, or `idle` while the folder is In Git, the file is gone and main still has the recipe, stays in the list, built from the row's `recipe_text`, with the last line "Deleted here, still on main". Its card has no Run Now or Edit, only the banner: `conflict` has **Compare…** (their text beside "Deleted"); `refused_hook` has "Deletion not pushed to main" with **Restore** and **Try Again**; `idle` has the same title, the text "This folder was Only on This Mac when you deleted it.", or "The deletion was not sent." when it stopped for another reason, and the same two buttons, and **Try Again** (`--path`) queues it again; the other two have the buttons of the table above. While the row is `pending` or `waiting_network` the recipe is simply gone. A notification opens this card.
- **Restore** (`automations push-resolve <path> --restore`) writes `recipe_text` back through `Indexer.WriteRecipe`, turned off and unconfirmed. It fetches main first, as step 1 of §3 does; without the network it changes nothing and says so. Then main's text decides:
  - It is the text the owner deleted, or `pushed_blob`: the owner knows it. The row becomes `idle` with `op` `write`, `saved_here = 0` and `synced = 0`, and the verb runs §4 with main's blob, so the file does not block a later pull.
  - Anything else: somebody changed it. The row becomes `conflict` with `op` `write` at once and the card shows **Compare…**; `notified_at` is set, because the owner is looking at it. §4 does **not** run. Staging main's text and moving `HEAD` to it would make a text the owner never saw look like the one the folder is built on, and the conflict check would let the next save overwrite it.

  In both cases `pushed_blob` and `pushed_commit` do not change. It refuses if a file with another text is already there.
- **Choosing In Git** shows "Push 2 recipes to main?" with the names when `--set git` would find some; **Cancel** leaves the folder's setting as it was. Without such recipes the switch works at once.
- Project Setup's In Git row says "Recipes are committed and pushed to main automatically." While rows wait it adds "1 recipe is waiting for the network. Watchtower will push it by itself." The "Recipes will show up in git status" warning stays only for untracked recipes that are not queued.
- **Compare…** opens the side panel (`PanelSplit`, not a sheet) with main's text and this Mac's approved text, in the existing diff view. **Keep Mine** runs `automations push-resolve <path> --keep mine --main-blob <id> --generation <n>`, both as `git-status --compare` gave them (an empty id = main has no such file): that blob and its commit become `pushed_blob` and `pushed_commit`, `main_exact` 1, and the row `pending`. If main moved again since the panel opened, the push finds a new conflict instead of overwriting it; if this Mac already fetched the newer main, the verb refuses, changes nothing, and the owner compares once more. The choice counts as saved here (`saved_here = 1`), so a text that is committed on a branch is pushed too. **Take Main's** (`--keep main`, with the same two flags) is refused in the same way when main or the row is no longer what the panel showed. It writes main's text through `Indexer.WriteRecipe`, or removes the file when main has none. It replaces only a file whose text is the row's or main's (a press after a crash); a file with any other text refuses it and nothing changes: the changes are reviewed in the app first, which makes a newer row, and **Compare…** then shows them. A link or a folder at the path refuses it too: the owner removes or renames it and compares again. The row becomes `pushed` with main's blob and commit and `synced = 0`, and the verb runs §4, so the file is staged and does not block a later pull. The automation then needs the owner's confirmation if its approval hash changed (AUTO-06). Both verbs are owner-only. When the owner had deleted the recipe, **Take Main's** brings it back with main's text, unconfirmed. Closing the panel changes nothing.
- `git-status`, `--compare` and the look at main before a choice never use the network, a partial clone's own fetches included. What such a clone does not have counts as main not known here for the card; the panel and the choices say that main's version is not on this Mac and which command gets it. The push that finds a conflict, and a **Restore** that ends in one, bring main's text while they are on the network, after the conflict is recorded.

**Notification.** One new kind, `automation.not_pushed`, category `automations`, title "Automation not pushed", Mac and phone capable like `automation.disabled`. The key is `automation.not_pushed:<path hash>:<state>:<generation>`, or per folder for `refused_remote` and `refused_setup`, so a retry that ends in the same state never repeats it and one that ends in another state is a new notice. When a save returns to an earlier state (hook, conflict, hook), only the Mac tells it again: the phone hears each key once. A click opens the recipe's card, the compare panel or Project Setup. The body names the recipe and the reason's kind, never the hook's output, which may quote the text it refused.

## 7. Failures

| Failure | Result | Test |
|---|---|---|
| The app dies after the file is written, before the confirmation | no row; the recipe is unconfirmed as today | T1 |
| It dies after the confirmation | the row was committed with it; pushed at the next launch | T1 |
| The pusher dies before the push | nothing in the folder or on main changed; the leftover index file is removed by the next run | T2 |
| It dies after the push, before the result is written | the next run finds main equal to the file, marks `pushed` and does §4 | T2 |
| It dies between staging and the fast-forward | `synced` is 0; the next run finishes | T3 |
| Delete: it dies after the row is gone, before the file is removed | the `delete` row finds the file present; after 1 minute it becomes `idle`, and the rescan indexes the file again, unconfirmed, as today | T1 |
| The network drops during the push | main has the commit or not; the next run compares and continues | T2 |
| Two folders or two apps push the same repository | main takes one, the other is `[rejected]` and starts again from the new main | T2 |
| The folder leaves the bench, is moved, or becomes Only on This Mac | the row becomes `idle` | T2 |
| The file is edited after the approval, while the push waits | the approved text goes out; the edit stays on this Mac as an ordinary local change | T2, T3 |
| The app dies in the middle of a push from the scratch checkout (D14) | the next run removes the leftover worktree by its marker name before its first fetch, which git refuses while a half-made one is registered, and pushes again | T2 |
| It dies during **Take Main's**, after the file is written | the card still shows the conflict; pressing again finds main's text in the file, writes it again and finishes the row | T4 |
| It dies during **Restore**, after the file is written | the file is back, so the list shows the recipe as an ordinary unconfirmed one; the stale `delete` row can only become `idle` (§1 rule 4), and the owner's confirmation or save replaces it | T4 |
| **Restore** is recorded while `git push` already sends the deletion | main loses the recipe all the same. The file is back; when the push ends the row becomes `conflict`, the owner is told, and **Compare…** → **Keep Mine** brings it back to main. A run that dies between the two leaves the row `idle`: nothing is deleted again, and the card says that it is not on main | T8 |
| It dies after the row is written, before the file is staged | `synced` is 0; the next run stages it | T3, T4 |
| The hook hangs | killed with its process group at 5 minutes | T2 |
| The owner saves during a push | the generation check keeps the new save pending | T1, T2 |

## 8. Work and tests

Tests use real git in temporary repositories with a bare `origin` (`gittest.DisableBackgroundGit()`), a fake clock and no waiting. Every subprocess is reaped in `t.Cleanup`.

| Task | Covers | Main tests |
|---|---|---|
| T1 Queue | §2: migration, both transactions, `--set git` | `TestConfirm_EnqueuesPushInOneTransaction`, `TestDeleteIdle_EnqueuesDelete`, `TestEnqueue_WinsOverARunningPush`, `TestConfirm_PersonalEnqueuesNothing`, `TestConfirm_SameTextKeepsSavedHere`, `TestEnqueue_StoresTheBase`, `TestShownPushBase`, `TestConfirm_RefusesAnotherContentHash` (only the description changed), `TestSetGit_QueuesOnlyNamedRecipes`, `TestSetGit_WithoutPushQueuesNothing` |
| T2 Push | §1, §3: runner mode, commit building, results, retries | one test per row of the result table and per §1 condition; `TestPush_LeavesFolderUntouched` (index, `HEAD`, branch, dirty and unpushed files), `TestPush_HookRunsInFolder`, `TestPush_MissingHookRunsFromMainCheckout`, `TestPush_MissingHookNeverSkipsCheck`, `TestPush_SendsApprovedTextNotLaterEdit`, `TestPush_BackToHeadTextAfterOwnPush`, `TestPush_BackToAbsentAfterOwnPush`, `TestPush_BackToTextCommittedOnBranch` (v2 pushed and committed, v3 pushed, v2 again), `TestPush_ConfirmedBranchTextIsNotSent` (never pushed; pushed before; main once equal to it), `TestPush_SavedBranchTextIsSent`, `TestPush_SaveBringsBackPushedDeletion` (the text is still committed on the branch), `TestPush_IdleKeepsPushedBlob`, `TestPush_SomebodyRevertedOursIsConflict`, `TestPush_HookDetailWithoutGitLines`, `TestPush_DeleteConflict`, `TestPush_MainMergedAfterTheSaveIsConflict`, `TestPush_MainMergedAfterTheDeletionIsConflict`, `TestPush_FolderFollowedAnotherPushAfterTheSaveIsConflict`, `TestPush_RebasedAfterTheSaveIsConflict`, `TestPush_UnknownBase`, `TestPush_BaseGoneAfterGCIsConflict`, `TestPush_OrdinarySavesStillPush`, `TestPush_NeverForces`, `TestPush_ResumesAfterCrash`, `TestPush_KillsHangingHook`, `TestAgent07_AutomationsPushRefusedUnderAgent` |
| T3 Step | §4 | on main; on a branch; with the owner's commits; with a dirty conflicting file; with foreign staged content; during a rebase; resume with `synced = 0`; a new and an existing recipe edited after the approval |
| T4 Status and resolve | §6: `git-status`, `push-resolve` | one test per state; `TestResolve_KeepMineAfterMainMovedConflictsAgain`, `TestResolve_KeepMineReplacesOnlyWhatWasCompared`, `TestResolve_AnOlderPanelRefuses`, `TestResolve_TakeMainKeepsAnEditMadeOutsideTheApp`, `TestResolve_SameFileNameInTwoFolders`, `TestResolve_TakeMainNeedsConfirmation`, `TestResolve_DeletedRecipe` (Keep Mine, Take Main's, Restore), `TestResolve_RestoreRefusesExistingFile`, `TestResolve_TakeMainThenPullPasses`, `TestResolve_RestoreThenPullPasses`, `TestResolve_RestoreAfterColleaguesEditIsConflict` (from `idle` and from `refused_hook`; folder on main and on a branch; `HEAD` and the index do not move; a save afterwards is still a conflict), `TestResolve_RestoreOfflineChangesNothing`, `TestGitStatus_EditedOutsideAsksForConfirmation` (no row, `pushed`, `idle`), `TestGitStatus_StoppedAutomationKeepsItsBanner` (every row of the table; "Then it goes to main." only in the last one), `TestGitStatus_IdleDeletionStaysInList` (deleted while Only on This Mac, then In Git), `TestGitStatus_MainMovedIsNotAnEdit`, `TestGitStatus_CommittedOnBranch`, `TestGitStatus_PartialCloneFetchesNothing`, `TestGitStatus_UnreadableRecipeHidesOnlyItself`, `TestGitStatus_HookFindingsNameTheFile`, `TestGitStatus_DeletedRecipeStaysUntilSettled`, `TestAgent07_PushResolveRefusedUnderAgent` |
| T5 Notification | §6 kind on both sides, routing | catalogue tests; one notice per generation; one per folder; the body carries no hook output |
| T6 Desktop center | §5 | start when due, one run at a time, network return, quit stops the child, launch retry |
| T7 Desktop UI | §6 card, banner, row, deleted recipe, compare panel, Project Setup and its question | presentation tests per state, design shots |
| T8 Documents | §10 | `go test ./docs/guide` |

## 9. Checked in throwaway repositories (git 2.54)

- A commit made with a private index and `commit-tree`, pushed from a dirty feature branch: main got only the recipe; the branch, the dirty file and an unpushed commit stayed as they were.
- The pre-push hook ran in the bench folder, and its refusal gave exit 1 with no ref line. A stale base gave `[rejected]`, a server refusal `[remote rejected]`, a missing remote exit 128.
- From a scratch worktree with no checkout, a relative `core.hooksPath` found no hook and the push went through **unchecked**. A full checkout per push would fix that but writes the whole repository each time. Hence D8.
- From a branch without the hook file the push went through unchecked. From a full scratch checkout of main the hook ran, and its refusal stopped the push. Hence D14.
- With main's newer text staged under an older file on disk (**Restore**), the fast-forward passed and the file on disk stayed as it was.
- With the approved text staged and the tracked file edited afterwards, the fast-forward passed and the edit stayed as a local change.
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
| `TestAuto06_*`, `TestAutomationIndex_ConfirmRefusesStaleHash`, `authoring/save_test.go` | assertions no, calls yes | `ConfirmAutomation` gets one more argument; what needs a confirmation does not change, and a refused confirmation enqueues nothing |
| `TestDeleteIdleAutomation*`, `cmd/automations_test.go`, `cmd/automations_templates_test.go` | no | one more row in a table they do not read |

No guard test is weakened. `docs/inventory/automations.md` gets a new contract, **AUTO-14**: the app pushes only the exact bytes the owner approved, never past a pre-push hook that main has, only that one file, never forced, and never overwrites somebody else's change on main.

Documents: `docs/features/automations.md` (and its stale "Agent Settings → Automations"), `docs/features/notifications.md`, `docs/features/README.md`, `docs/guide/features/workbench/folders.md`, `docs/guide/reference/cli.md`, and a note on D4 of the 2026-12-03 spec that D2 here replaces it.
