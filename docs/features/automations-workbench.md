# Workbench automations

A workbench automation is a recipe at `.watchtower/automations/<slug>.md` in any folder of the workbench; the app saves new ones in the main folder. It may use three calls that a personal one may not: `shell()`, `session()` and `ask()`. Overview: [automations.md](automations.md).

Specs: `docs/superpowers/specs/2026-10-14-automations-design.md` §6.1, §13, §15 and `docs/superpowers/specs/2026-12-27-automations-autocommit-design.md`. Contracts: AUTO-09, AUTO-12, AUTO-13, AUTO-14 ([inventory](../inventory/automations.md)); PROJ-02, PROJ-03, PROJ-11, PROJ-12, PROJ-13, PROJ-25 ([inventory](../inventory/workbench.md)).

## Indexing

- The daemon's scheduler rescans every workbench whose folder is not privacy-protected (`fsutil.PrivacyProtected`). It **never stats a protected folder**, because that would raise a macOS permission prompt (`TestScheduler_NeverStatsProtectedWorkbench`).
- A recipe path that goes through a symlink (the folder, an ancestor, `.watchtower` or `automations`) is skipped after `lstat` only (`fsutil.NoSymlinkComponents`), since it could lead into a protected folder (`TestScheduler_NeverFollowsALinkIntoAProtectedFolder`, `TestScheduler_NeverFollowsAnAncestorLink`).
- The Desktop indexes the rest: each workbench page that opens runs `automations rescan --workbench N`, and so does a change under `.watchtower/automations/` of the main folder (one rescan once the changes settle for a second, one at a time per workbench). Nothing runs before a features load succeeded; the request is remembered. Tests: `WorkbenchAutomationRescanTests`.
- `approval_hash` carries the workbench id, so a confirmation does not move to another workbench. A recipe that arrives with `git pull` is indexed unconfirmed (`TestRescan_WorkbenchRecipeNeedsConfirmation`).

## `shell(cmd)`

- Checks, in order: a workbench run, the organization's policy (`policy.ShellAllowed`, for a dry run too), the manifest, dry run, the folder. The command must be **byte-equal** to a `shell:` entry. A dry run returns `{status: "dry_run"}` and starts nothing.
- It runs `/bin/sh -c` in the workbench folder, in its own process group, which is killed on the deadline or a cancel. The environment is only PATH, HOME, LANG, USER, `WATCHTOWER_AUTOMATION_RUN_ID` and the run's AI-origin marker (`aiconsent.ChildEnv`). PATH is the daemon's resolved one (`claude.RichPATH`): launchd's own PATH has no Homebrew `gh` or `make`.
- A protected folder, a path with a symlink and a missing folder each give `NotAvailable`. The symlink is refused before any stat or process (`TestShell_RefusedWhenTheFolderPathHasALink`).
- The result is `{exit_code, stdout, stderr, truncated?}`. A non-zero exit is a result, not an error. Each stream keeps its last 256 KiB, and the result is cut to fit 256 KiB, never refused.
- **Confirming a `shell:` recipe approves the command text, not the files it runs.** The editor shows a warning (`AutomationCardPresentation.shellWarning`); there is no content hash on purpose.

## `session({prompt, agent?, title?, wait?})`

- The step waits for the app, then for the session. The run resumes when the session finished, failed, was deleted or stopped. `wait: "none"` returns `{session_id}` once it is attached. `prompt`, `agent` and `title` together must fit the 4096-byte step args; the title is at most 80 characters.
- The Desktop reports through `automations session-launched --step N --session M` and `session-ended --step N --status stopped|launch_failed`. Both are refused under the agent markers (AGENT-07), since only the Desktop may report, and both wake the daemon. A failed launch throws `NotAvailable`.
- **`not_watched`:** when the Mac cannot watch the session (its codex rollout is `missing`, `permission`, `compressed` or `unreadable`, or a hook plugin is `lost` or `silent`), the wait ends at once with `{session_id, status: "not_watched", summary: "", reason}`, read after deleted, finished and failed. The step is `ok` and one `log` step names the reason. The session keeps running, except with `silent`, when the host stopped it.
- **Every recipe that waits must treat `not_watched` as "outcome unknown", never as success.** The release templates report the reason; `pr-review-rounds` leaves the pull request for the next round.
- "Stopped" means that the process ended.

### Launch center

`AutomationSessionCenter` (owned by `AppState`) polls every 3 s, once a features load succeeded.

- Each pending step is launched once, `.background`, through `WorkbenchesViewModel.startAutomationSession`, then attached. A row of the run that no step names (the app quit between creating and attaching it) is **adopted** instead of launching a second session (`testCrashBetweenCreateAndAttachAdoptsTheRow`).
- A launch that throws is reported `launch_failed`, and again until the report goes through. Its row loses the run marker, so a later poll does not adopt it (`testDisownedRowLaunchesWithoutTheRunMarker`). A launch that `stop()` cancelled is not a failure: the next `start()` takes it.
- A request whose run read a source that is now kept on this Mac is reported `launch_failed` and starts nothing.
- `attached: false` (the run was cancelled or expired) leaves the session alone.
- A process that ends while its step waits is reported `stopped`; `start()` does this for the ones that ended while the app was closed.
- Every agent launch of such a session, each Resume too, carries `WATCHTOWER_AUTOMATION_RUN_ID`.

Tests: `AutomationSessionCenterTests`, `BackgroundStartTests`, `TerminalLaunchAutomationMarkerTests`.

## `ask({kind, title, summary?, questions?, checklist?})`

- `check` or `question` only: a review needs a document and a session.
- The ask is stored on the workbench with no session and with the run's id. The run waits for it and marks it delivered itself. No session reader sees it (`TestAutomationAsks_InvisibleToSessionReaders`). A cancel or the pause timeout withdraws it; deleting the automation or the workbench deletes it (`TestProj02_DeleteRemovesAutomationRows`). A dry run files nothing.
- In the Mac app, Waiting for you names it "⚙ <automation> · run #N". The answer is saved and then wakes the automations loop; when the wake fails, the daemon's next tick resumes the run. It is **never typed or queued into a terminal** (`testAutomationAskIsNeverDeliveredToATerminal`). Closed ones have their own folded line.

## Writes

`Registry.automationWorkbench` resolves the run's workbench at Propose, Approve and every Apply, so a run writes only to its own workbench. A run context whose id does not parse fails closed with `ErrAutomationRunGone` (`TestWorkbenchAutomation_UnparsableRunContextFailsClosed`).

## Header menu

One ⚡ menu (`WorkbenchAutomationsMenu`, `WorkbenchAutomationButtonsModel`) lists every `trigger.button` recipe in slug order. A click only queues a run (`testAuto09_HeaderButtonOnlyQueues`), after the start form or the `confirm: true` question. An active run spins and its click opens the run. A disabled, broken or unconfirmed recipe opens its card.

A run step links to its session or its ask; a link only shows the session, it never starts it.

## In git, or only on this Mac

Each bench folder chooses whether its recipes go to git (PROJ-25). There is no column: `workbenchgit.ReadFolderAutomations` reads the state from git each time (`git`, `local`, `overridden`, `ignored_elsewhere`, `not_git`). The line that keeps them local is in the common git folder's `info/exclude`, so it covers every checkout of the repository on this Mac and survives the folder leaving the workbench.

The app saves new recipes in the main folder, so that folder's choice decides. The CLI verb is `workbench folder automations` ([workbench.md](workbench.md)); the Mac app shows one row per folder in **Project Setup…** (`FolderAutomationsViewModel`). Spec: `docs/superpowers/specs/2026-12-03-workbench-automations-local-design.md`.

## Committing and pushing recipes

Contract AUTO-14. A recipe of a workbench folder that is **In Git** is committed and pushed to the repository's main branch by the app. A push sends the recipe file only; the folder's branch and its other changes are not sent. Not every save or confirmation ends in a commit: `automations save` without `--confirm-hash` queues nothing, a text that was only confirmed and is committed on the folder's branch is left to that branch, and a text main already has adds no commit. A push needs the app running: while it is closed, the queue waits.

**The queue** is `automation_pushes` (migration 00275), one row per recipe path: `op` `write|delete`, the text to send, `state` (`pending`, `waiting_network`, `refused_hook`, `conflict`, `refused_remote`, `refused_setup`, `pushed`, `idle`), a `generation` that counts saves, what was last pushed, whether the folder followed (`synced`) and the retry and notice times.

**Writers and who wins.**

| Writer | What it writes |
|---|---|
| `db.ConfirmAutomation` (every confirmation: `confirm`, `save --confirm-hash`, `save_automation`, Start Watching, custom tracks, the built-ins' upgrade) | for a workbench recipe only, a `write` row, in the confirmation's transaction |
| `db.DeleteIdleAutomation` (`delete`) | for a workbench recipe only, a `delete` row, in the deletion's transaction |
| `db.EnqueueAutomationPushes` (`workbench folder automations --set git --push`) | a `write` row for a confirmed recipe; a row that already holds another text to write is skipped |
| `automations push` | the result, the pushed blob and commit, `synced`, the notice mark |
| `automations push-resolve` | the owner's choice |
| a workbench folder merge (`internal/workbenchfolders/merge.go`) | moves the rows' `workbench_id` to the workbench that stays |

A new save always wins: it replaces the row, sets `pending` and raises `generation`. A push that was running for the older save drops its result (it still records what it sent, so the next push knows main holds it). `push-resolve` is refused when the row is no longer what the panel showed. `automations push` runs one at a time per workspace (`<workspace>/automation-push.lock`; a second run answers `busy`). The daemon never writes the queue and never imports the pusher (`TestDaemonNeverImportsGitpush`).

**One push**, oldest row first (`internal/automations/gitpush`, `internal/workbenchgit/recipepush.go`):

1. The folder is still a bench folder at the same path and In Git, else `idle`. A deletion waits up to 1 minute for its file to go.
2. Fetch main, the default branch of `origin`, with the ssh program git itself would use (`gitbin.ExecOwnerPush`). No `origin` → `idle`.
3. Compare. Main already has the text → `pushed`. A text that was only confirmed, not saved in the app, and is committed on the folder's branch → `idle`: it reaches main with that branch. Main has a text that the app did not send and the approved one is not built on → `conflict`. The base is the commit the folder's `HEAD` named at the approval (`base_commit`, `internal/automations/push_base.go`), not the `HEAD` of now: main merged into the branch while the recipe waited is not something the owner saw. An unknown base (`''`) lets only a recipe main does not have through.
4. Build one commit on main with a private index (`automations: add|update|delete <slug>`); the folder's index, files and branch do not change.
5. Read everything again, then `git push --force-with-lease=<main>:<the compared commit>` of a commit whose only parent is that commit. If somebody pushed first, start again from step 2, up to 3 times.
6. Bring the folder into step: stage main's version of the recipe unless the index entry is the owner's work, and fast-forward only when the folder is on main. Never during a merge, rebase, cherry-pick, revert or bisect. A step that cannot run now is tried after 30 s, then every 2 min.

**Results.** Retries of `pending` and `waiting_network` are after 30 s, 2 min, 10 min, then every 30 min. `refused_hook` and `conflict` wait for a new save or a choice. `refused_remote` and `refused_setup` are tried again at app launch and when the network returns (both run `push --retry-now`), on the next save in that folder and by **Try Again**. A failure the pusher does not recognise is `pending` twice, then `refused_setup` with git's line.

The Desktop runs the push (`AutomationPushCenter`: polls the queue every 3 s, retries at launch and when the network returns, never runs git or writes the database) and sends the `automation.not_pushed` notice: one per recipe save and state, and one per folder when the server or the setup refused.

**What the card shows** comes from `automations git-status`, which reads the queue row and the folder and uses no network. **Compare…** shows main's text beside this Mac's approved one; **Keep Mine** and **Take Main's** (`push-resolve`) work only while both are what was shown, main being the one this Mac last fetched (the push after **Keep Mine** stops as a conflict again only if this recipe changed on main once more; other new commits there do not stop it), and **Restore** brings a deleted recipe back, turned off and unconfirmed.

**Name of main** when there is no network: the server's name at the last fetch, else `origin/HEAD`, else `origin/main`, else `origin/master`. The fetched names are in `<workspace>/automation-push/main-branches.json`, written by `automations push` only, under its lock, by atomic replace; a missing or broken file counts as empty.

**Crash and restart.** The row is committed with the confirmation, so a push survives a restart. A run that dies before the push changed nothing; one that dies after it finds main equal to the text and marks `pushed`; one that dies before the folder step leaves `synced = 0` and finishes it next time. A killed run's scratch index and checkout of main are removed by the next push of the same repository, before its first fetch, not by any other run.

**Hooks.**

- The `pre-push` hook of the folder runs, and is never skipped or passed with `--no-verify`. Commit hooks do not run (the commit is made with `commit-tree`).
- A hook that is missing or cannot run in the folder, while main has it, is run from a detached scratch checkout of main. When that checkout cannot be made, or it cannot be shown that main has no such hook, nothing is pushed.
- The push, hook included, has a 5-minute limit: `pending`. It becomes `refused_hook` when a timeout is the third failure in a row that left the row `pending`; the two before it may be of any kind that does that.
- Each write of the folder step has the same 5-minute limit, the merge together with the owner's `post-merge` hook.
- When the app quits it gives the child 10 s. A folder write that has begun is not stopped, and after that nothing enforces its limit: a `post-merge` hook that never ends keeps running.
- Known rare cases where main's hook can still be missed, both in a linked worktree of a `--separate-git-dir` repository whose `core.hooksPath` is an absolute path into the main checkout: the separate git folder is itself named `.git`, or the path leads to a husky stub (`_/pre-push`) whose script the main checkout does not have. In other such worktrees, when git finds no hook there that it can run and main has a file named `pre-push`, nothing is pushed.
- Any hooks folder named `_` is treated as husky's: when main has a `pre-push` script one folder up and the folder does not, nothing is pushed.
- A push limit that ends a fast-forward half-way can leave half-written files, and a stale `.lock` file keeps the folder step waiting until it is removed.

**Known limit: a recipe confirmed but never queued.** Such a recipe has no stored approved text. When the owner answers **Push and Switch** to the In Git question, the text the index holds now is queued. An edit made since the confirmation of only the name, the description, a button's label or `pause_timeout_hours` (fields the approval hash leaves out) therefore goes with it.

## Limits

- A daemon killed with `SIGKILL` during a `shell()` leaves that command running.
- The change watcher of a workbench folder runs only after the FILES tree or the Files pane showed it. A protected folder's recipe edited outside the app is seen on the next page open.
- The launch center works only while the app runs: a request made while it is closed waits, at most for the run's pause timeout.

## Where the code is

`internal/automations/sdk_shell.go`, `sdk_session.go`, `sdk_ask.go` and `shell_runner.go`; `internal/automations/gitpush/`; `internal/workbenchgit/automations.go` and `recipepush.go`; `internal/db/automation_pushes.go`; `cmd/automations_session.go`, `cmd/automations_push.go`, `cmd/automations_push_resolve.go`, `cmd/automations_git_status.go`, `cmd/workbench_folder_automations.go`. In the Mac app: `WatchtowerDesktop/Sources/Services/AutomationSessionCenter.swift`, `WatchtowerDesktop/Sources/ViewModels/WorkbenchesViewModel+Automations.swift`. End-to-end tests of the shipped recipes: `internal/automations/workbench_e2e_test.go`.
