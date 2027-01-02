# Workbench: branches, fetch and safe git reads

What the owner sees of git in a workbench: the branch switcher, its fetch and remote-only branches, and the rule that reading a folder's git state runs no program the folder names. Overview: [workbench.md](workbench.md). Contract: PROJ-10 in [the inventory](../inventory/workbench.md). For users: [Branches](../guide/features/workbench/branches.md). The Diff view and Branch review are in [diff-reviewer.md](diff-reviewer.md).

## Where git runs

- Git lives in Go. Every branch read and write is `watchtower workbench git status|branches|switch|create|fetch|checkout --workbench N [--folder F] [--json]` (`cmd/workbench_git.go`, `internal/workbenchgit`). Budgets: 5 s for a read, 60 s for a write, 20 s + 5 s for a fetch.
- The one Desktop git reader of a workbench folder is the FILES tree's marks (`CodeFilesCenter.refreshGit` → `GitStatusSnapshot.read`, see [workbench-code-viewer.md](workbench-code-viewer.md)). With FILES open, one change under `.git` starts both readers.
- The command exits non-zero only when the workbench or its folder does not resolve. Every git outcome, a refusal included, is an exit-0 JSON envelope (`SwitchResult` and its siblings name the keys; `WorkbenchGit.swift` in `WatchtowerCore` decodes them with defaults for missing keys).
- A git failure inside a repository keeps `git: true` with `status_ok: false`: never a tree that looks clean.

## Finding git

- `internal/gitbin` finds git without starting a process, once per process: on macOS `$DEVELOPER_DIR`, the `xcode_select_link` target, the Command Line Tools, Xcode.app, then Homebrew.
- It never uses a PATH lookup on macOS and never returns `/usr/bin/git`, nor a candidate symlinked to it. That file is Apple's shim, and it opens the developer-tools install dialog.
- `gitbin.InsideRepository` looks for a `.git` entry in the folder or a parent before any call, so a plain folder starts no git.
- With no git there is no branch button and no dialog. `workbench check` uses the same lookup and notes that its branch checks were skipped.
- The Desktop's `MemoryVaultGit.gitPath` also avoids the shim, but it starts `xcode-select -p` and has no repository pre-check.

## Reads run nothing from the folder

The folder's `.git/config` is the agent's to write, and git runs programs named there by itself.

- Every git call from Go in the folder runs with the inherited repository variables dropped (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE` and the like), no optional locks, no terminal prompt, `GIT_EDITOR=true` and `LC_ALL=C`.
- A background read passes `core.fsmonitor=false`, `core.hooksPath=/dev/null` and `log.showSignature=false` (`gitbin.ReadArgs`).
- A read that touches file content also blanks each filter driver (`clean`, `smudge`, `process`) and git-lfs extension key that is set outside the global and system scopes, listed fresh for each call (`gitbin.ReadArgsIn`; in Swift `MemoryVaultGit.readArgs(git:folder:)`). Global and system settings are the owner's and stay.
- So in a repository set up with `git lfs install --local`, an lfs file whose stat changed can show as modified.
- A key that `-c` cannot override (it holds a `=`), or a listing that fails, fails the read (`gitbin.ErrFilterGuard`). `workbench check` names it once in its notes.
- A submodule has its own config, which that listing never sees. Status, the drift check's diffs and the FILES marks therefore pass `--ignore-submodules=all`: changes inside a submodule are not marked. Diffs add `--no-ext-diff --no-textconv`.
- Only what the owner confirmed (switch, create, checkout, stash, and the cleanup's writes) keeps the repository's hooks and filters, as a terminal would (`gitbin.OwnerArgs`). Those calls still turn `core.fsmonitor` off.

## Switching a branch

`Switch` (`internal/workbenchgit/switch.go`) checks in a fixed order and returns before any write at the first stop:

1. git is there, the folder is in a repository, the status is readable;
2. an exact local branch name matches (a name that looks like an option never does);
3. the branch is not the current one (`already`) and not checked out in another worktree;
4. no merge, rebase, cherry-pick, revert or bisect is in progress, and there are no unmerged paths;
5. the owner's confirmations: a dirty tree without `--stash`, or `--agent-running` without `--confirm-agent`, returns `needs_confirmation` and writes nothing.

Then:

- A dirty tree goes into a stash with untracked files, under the message `watchtower: switching from <current> to <branch> [<nonce>]`. The entry is found again by that exact message, also after a push that failed, and never by the stack's tip: another worktree or session may own the tip.
- The switch runs with `--no-guess --no-overwrite-ignore`, so an ignored file the target tracks is never replaced.
- After a failed switch HEAD decides. HEAD on the new branch (a post-checkout hook failed) is `switched` with a `warning`, and the stash stays. Otherwise the stash is applied back by its sha.
- The entry is never popped or dropped, and no force, discard, reset or clean is ever run (`TestProj10_NeverForcesOrDiscards`).
- After a switch that succeeded the stash is not applied again: the owner applies it by its sha.

`Create` validates the name, refuses an existing branch and runs `switch -c`. It asks nothing about a dirty tree or an agent, because no file changes.

## Fetch and remote-only branches

- `workbench git fetch` runs `git fetch --prune` on `origin`, with no submodules, no auto-maintenance and `--upload-pack` on the command line: a `-c` value does not outrank the repository's own `uploadpack`. No `origin` URL gives `no_remote` and no fetch.
- It never asks anything. Credential helpers are cleared, so the Keychain and `gh` are not read; ssh runs in batch mode with a 10 s connect timeout; there is no askpass and no proxy command; a stalled HTTP transfer gives up after 10 s.
- Only network transports are allowed. A path origin is refused, because it could read a folder macOS guards under Watchtower's name.
- Results of that: a custom `core.sshCommand` is not used (`~/.ssh/config` is), and an https origin whose login lives only in a helper cannot be fetched from Watchtower.
- The fetch runs in its own process group, and the whole group is killed at the deadline or when the app quits (`gitbin.ExecFetch`).
- `--unattended`, the popover's automatic fetch, also keeps ssh away from the agent, the Keychain, jump hosts and proxy commands, so an agent that asks for each use is never triggered. The refresh button's fetch may use the ssh agent.
- `branches` lists `remote_only`: refs of `origin` that no local branch is named after or tracks. A failure there (`remote_only_error`) never fails the local list.
- `checkout --branch B` takes only a name from that list. It then shares the switch's guards, stash and restore, and creates B with direct tracking of `origin/B`.

## In the app

- The switcher is `WorkbenchBranchPopover`. It opens from the folder chip of the session strip that sets the page's code root (`WorkbenchFolderChip`), or from the branch crumb in the title row when no strip is on screen (`WorkbenchBranchCrumb`). All text is pure, in `WorkbenchBranchPresentation`.
- State is keyed by root (the workbench folder, a bench folder or the worktree shown, `GitRootKey`) on the view model that `AppState` owns (`WorkbenchesViewModel+Git.swift`), so a switch in flight or a pending confirmation survives navigation.
- **Edits first.** Before every `switch` and `checkout`, a confirmed resend included, the code viewer's edits under that work tree are saved (`CodeFilesCenter.saveEdits(root:workTree:)`), so git's dirty check sees them. A buffer that cannot be saved, or an editor page that does not answer within 2 s, holds the switch and sends nothing. `create` skips this.
- **Confirmation.** The first call carries no confirmation flag. The app stores `needs_confirmation` as `pendingBranchConfirmation` and resends exactly the flags the dialog named. A value it does not know reads as "update Watchtower" and is never sent back. The question is dropped once the folder is on that branch or has left the branch it was asked from.
- **The agent fact** is the only thing the Desktop adds (`TerminalCenter.hasLiveAgentSession`): a live agent row of this workbench whose place is that work tree or is not known, or any other row whose folder is inside it. It is read again on every resend, so a session started in between is asked about. The refusal itself lives in Go.
- **Refresh.** The status is read when the page appears, on app activation, after each write, on `GitRefsWatcher` (FSEvents on the git directories, never git itself; it ignores objects, logs and lock files) and every 15 s while the tab is on screen, because an edit touches no ref. Per root at most one read runs, with one queued.
- A failed read keeps the last good status, marked stale on the button. A failed branch list stays on screen, disabled.
- **Automatic fetch** runs when the popover opens and the last try started over five minutes ago or never in this app run; a failed try counts. State is keyed by the repository's common directory, so a worktree and its main folder share one fetch (`WorkbenchesViewModel+GitFetch.swift`). Another workbench on the same repository re-reads its branches only on its own refresh.

## Limits

- No pull, push, delete or rename from the switcher.
- An agent in the owner's own terminal app is not seen by the agent check.

## Tests

`internal/workbenchgit`, `internal/gitbin`, `cmd/workbench_git_test.go`, `WorkbenchesViewModelGitFetchTests`, and the `TestProj10_…` guards the inventory lists.
