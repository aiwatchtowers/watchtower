# Workbench: several folders, sub-sessions and agent messages

A workbench holds one or more equal folders, each with its own git. A session runs in exactly one of them. Work in another folder goes to a sub-session there, and the sessions write to each other. Contracts in [docs/inventory/workbench.md](../inventory/workbench.md): PROJ-24 (a folder is on at most one workbench), PROJ-23 (agent messages), PROJ-25 (folder automations). Use: [guide](../guide/features/workbench/folders.md). Spec: [multi-folder workbench](../superpowers/specs/2026-11-18-multi-folder-workbench-design.md). Part of [workbench.md](workbench.md).

## Data and writers

- `workbench_folders`: the resolved path, the position, a name unique in the bench (the last path component, or `<parent>-<last>` when taken) and `removed_at`. Removal is soft, so targets and sessions can still say "folder removed". Only the Go CLI writes this table, each change in one transaction.
- `projects.folder_path` is the **home folder**. Removing the home folder moves it to the next one. `targets.workbench_folder_id` NULL means the home folder.
- `terminal_sessions.workbench_folder_id` and `parent_session_id`; `session_messages`; `session_outside_touches`; `workbench_folder_declines`. The PR cache and the reviewer threads are keyed by folder too.
- Every lookup from a path to a workbench goes through `internal/workbenchfolders`. Do not compare with `projects.folder_path`.

## Folder commands

- `workbench folder add|remove|locate|list`. `add` installs the skill, hooks and MCP server after its transaction; a failed install keeps the folder, and sessions there are refused `not_installed` until Retry. A folder inside or around another bench folder is `nested`; one of another bench is `other_bench`, and the Desktop then offers **Merge Benches…**.
- `workbench folder quiet` (Not Now) and `workbench folder decline` (Never for This Folder) store the owner's answer to a folder suggestion.
- `workbench merge --from B --into A` moves every table keyed by workbench in one `BEGIN IMMEDIATE`. It is refused `sessions_running` while a session of B is active. `TestMergeCoversEveryWorkbenchKeyedTable` fails on a new table that the merge does not handle.
- After the merge commits, the moved folders and worktrees are reinstalled with A's id and indexed again. A failure there does not undo the merge; the answer says which step failed.
- `workbench session ensure-install --session S` is the backstop: the Desktop runs it before an agent launch, and Go repairs a folder whose install names another workbench.
- `workbench git … --workbench-folder F` picks the repository; without it the `--folder` path's own folder is used, else the home folder.

## Sub-sessions

- MCP tools: `start_session`, `send_to_session`, `list_sessions`, `suggest_workbench_folder` (`internal/tools/workbench_sessions.go`). Errors to agents read `<code>: <sentence>`.
- Limits: three levels below the root (`MaxSubSessionDepth`) and six live sub-sessions under one root (`MaxLiveSubSessions`). The count is not serialised between MCP processes, so it is a soft limit.
- `finish_session` of a sub-session sends its summary to the parent. A repeated call sends another message. The start brief of a sub-session says so.
- A parent whose own turn rests while a child is live reads **Sub-sessions working** and posts no "stopped" notice. An open ask, an approval or a working turn of the parent wins over it. Dual path: Go `sessionstate.Resolve`, Swift `SessionAgentStatus.effective`.

## Messages between sessions

- The daemon delivers: `internal/sessionmsg/delivery` looks every 2 s and on a wake. With the daemon stopped the message is queued and the sender gets a `daemon_not_running` warning.
- A message is delivered at most once. A row that was in flight when the daemon died fails `unknown_after_restart` and is never sent again. A held message expires after 24 h (`HeldLifetime`).
- A line never goes into a permission dialog or over the owner's draft. To know that, the deliverer asks the session host for `PromptState` (at most 2 s; a timeout is "unknown", never "empty"). With an older host it waits for the next recorded prompt or the end of the run, and the pane offers a dismiss (`workbench message dismiss`).
- A line that was typed while its Return was held back is final (`typed_not_submitted` to the sender). See [native delivery](workbench-native-delivery.md) for the agents that take a message without typing.
- The header names the sending session and says it is another agent, not the owner. A forged header inside the text is quoted. A stopped session can be woken by a message: the rules are in [agent-bus.md](agent-bus.md).

## Work outside the bench

- `workbench outside-touch` is a separate `PostToolUse` hook. It counts tool paths by repository root, and on the third touch of one repository it prints one line that asks the agent to call `suggest_workbench_folder`. It always exits 0, walks up at most 64 levels and skips network mounts.
- Codex has no such hook; its skill text asks the agent to call the tool itself.

## Folder automations: in git or only on this Mac

- `workbench folder automations --workbench N --folder F [--set git|local] [--untrack] [--push <file>…] [--json]` (`cmd/workbench_folder_automations.go`). Without a flag it only reads. Writes are refused when an AI agent runs them, and they hold the folder lock.
- `--set local` writes `.watchtower/automations/` into Watchtower's own block of `info/exclude`, `--set git` removes it, `--untrack` stages `git rm --cached` and never commits. The line counts for every checkout of that repository on this Mac, and it stays when the folder leaves the bench.
- A write is refused `not_found` when the given path reaches the folder only through a link, so it never lands in a folder the owner did not name. Use the folder's id or its stored path.
- With `--json` refusals are JSON with exit 0: `folder_removed`, `not_git`, `ignored_elsewhere`, `not_ignored`, `git_missing`, `not_applied`, `bad_args`. A bad `--push` path refuses the whole selection before any write.
- Recipes, commits and pushes: [automations.md](automations.md).

## Desktop

- FILES shows one root per folder with its state ("Folder not found", "Git unavailable", "Not a repository", install missing). **Put on the Bench…**, **Remove from Bench…** and **Locate…** are in its menus. The sessions panel nests sub-sessions under the parent.
- The strings are in presentation models in `WatchtowerCore`: `WorkbenchFolderPresentation`, `FolderSuggestionPresentation`, `BenchMergePresentation`, `SessionNestingPresentation`, `PeerBubblePresentation`.

## Limits

- Watchman's guard allows edits only in the home folder, the session's own folder and its worktrees; a sibling folder is denied as `outside_folder`.
- A merge keeps one Watchman precedent per key, so pull requests with the same number from two repositories share it.
- The phone shows sub-sessions flat ("from #id") and its branch line follows the home folder.
- The memory of a just-submitted line is kept per process, so a phone line and an agent message sent right after each other do not hold each other.
- Review lessons are per bench, not per folder.

## Code and tests

- `internal/workbenchfolders`, `internal/sessionmsg`, `internal/sessionline`, `cmd/workbench_folder.go`, `cmd/workbench_merge.go`, `cmd/workbench_message.go`, `cmd/workbench_outside_touch.go`.
- Swift: `WatchtowerDesktop/Sources/Services/WorkbenchCLI+Folders.swift`, `WatchtowerDesktop/Sources/Services/WorkbenchCLI+Merge.swift`.
- Guards: `TestProj23_*`, `TestProj24_*`, `TestProj25_*`.
