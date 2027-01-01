# Workbench: the board

The board is the tree of a workbench's targets, shared by the owner (the Desktop's **Board** tab, the phone) and the agents (the workbench MCP server, the CLI). This note covers statuses, columns, the archive, grouping and the Desktop view. How the owner uses it: [the guide](../guide/features/workbench/board-and-targets.md). Git checks of the board are in [workbench-drift.md](workbench-drift.md), the start of a session from a target in [workbench-session-report.md](workbench-session-report.md), the overview in [workbench.md](workbench.md).

Contracts: PROJ-05, PROJ-06, PROJ-09, PROJ-15 and PROJ-19 in [the inventory](../inventory/workbench.md).

## Who writes, and who wins

- **Status and column, by the owner:** the Desktop sends `targets.set_status` / `targets.set_column` to the tower; Go writes them as `owner`, with the parents' rollup in the same transaction. Without the daemon the move is refused and the board is read again. `WorkbenchBoardViewModel` remembers a queued move (`queuedPlacements`), so the next pick compares with it.
- **Status and column, by an agent:** `update_target` and `create_targets` (`internal/tools`), as `agent`.
- **New task, by the owner:** the board's New Task runs `watchtower workbench target add`, which writes through `db.CreateWorkbenchTargetsTx` as `owner`.
- **Work on It:** `targets.work_on` (`db.MarkInProgressOnWorkOnTx`). It reads the status again in its own transaction and moves only a `todo` task, never a group or a status somebody set meanwhile.
- **Parent, by the owner:** a dual path. The board writes it in Swift (`WorkbenchQueries.moveTarget`); `update_target` uses `db.MoveWorkbenchTargetTx`; the Targets tab uses the tower's `targets.move`. Change the rules in all of them.
- **Description, by the owner:** the write itself checks the text the editor opened with (`TargetQueries.updateIntent` with `ifUnchangedFrom`). If an agent changed it meanwhile, the save is refused with `TargetIntentConflictError` and the draft is kept. The Targets tab's editor has no such check.
- **Delete:** always `watchtower targets delete --json`; it also removes the image files.
- Every target the owner's write touched, the rolled-up parents included, goes to `onOwnerWrite`, so none of them raises a notice.
- An open board polls a fingerprint every 5 s; a write from the app reloads it at once (`boardReloads`).

## Status and its history

- **Parents follow children (PROJ-05).** SQL triggers (`targets_project_status_rollup_{ai,au,ad}`) set a parent again when a child is added, deleted, moved or changes its status. All closed and one done: `done`. All dismissed: `dismissed`. Every open child blocked: `blocked`. Any child `in_progress`, `in_review` or `done`: `in_progress`. Otherwise `todo`.
- The triggers walk up while a status changes and never change a dismissed ancestor. Each is one recursive CTE, so it needs no `recursive_triggers`. A status written on a parent directly stands only until a child changes; the skill tells agents never to write it, and the panel cannot.
- **`in_review`** is allowed only for workbench targets (a `CHECK`).
- **History (PROJ-06).** Only triggers write `target_status_history`, on each creation and status change of a workbench target. The actor comes from a per-write claim in `targets.status_actor`, which the trigger clears: `agent` (MCP tools), `owner` (the owner's writes and every write with no claim), `system` (the rollup, unsnooze, the Jira status sync).
- A target that joins a workbench later has no history until its next status change.
- `get_target` in a workbench session returns `status_history`; the brief, `workbench board` and `workbench_board` show the time in the current status; the panel has a **History** tab.

## A blocked task names its step

- An agent's move to `blocked`, by status or by a column of it, needs `blocked: {who, step, why}` in the same call (`internal/tools/workbench_blocked.go`). Without it the call is refused and the answer shows the shape.
- `who` is `owner`, `task` (with `target_id`: an open target of this workbench, not itself and not in a circle, the awaited target's open sub-targets included) or `outside` (optional `until`, RFC 3339, at most 7 days ahead). `step` has at most 120 characters, `why` 300. A target with live sub-targets cannot take it.
- On a board where `blocked` is hidden, the agent keeps the status the brief names and sends the field with it, then `blocked: null` when it goes on. `blocked: null` counts alone or beside `status` or `column`. Beside only other fields it changes nothing, and on a target that would stay `blocked` it is refused.
- A status change empties the step (trigger `targets_clear_block`, mirrored in `internal/db/target_blocks.go`; change both).
- An identical repeat keeps the block's times, and so does the same step with a new `why`. Two repeats start anew: a wait outside with no `until` after Watchman's question, and any step after the owner answered an ask on the target.
- Watchman never closes a held target (`db.TargetHeldSQL`). What the owner sees is in [watchman.md](watchman.md#what-holds-a-task-internalwatchmanblock).

## Columns (PROJ-19)

- The owner may name columns inside the fixed statuses: tables and fields `workbench_board_columns`, `targets.board_column_id`, `projects.board_hidden_statuses`. SQLite triggers keep a target's column in its own workbench and status, and a status change clears a column that no longer fits. A status cannot be hidden and have columns.
- Limits (`internal/db/board_columns.go`): 6 columns per status, 20 per workbench, 40 characters a title, 500 a description.
- A move between columns of one status writes only the column: no history row, progress kept (`SetTargetColumnTx`).
- **Definition:** the only writer is `watchtower workbench columns <id> --set -` (the whole definition on stdin). The Desktop applies one `BoardColumnsDraft` operation to the definition read just before and saves it whole (`WorkbenchBoardViewModel.editColumns`).
- **Agents:** `update_target` takes `column`. `columns` and `hidden_statuses` appear in `workbench_info`, and `column` in `workbench_board` and `get_target`, only when something is defined. Hidden `in_review` or `blocked` is refused on the MCP surface (`hiddenStatusRefusal`); every new agent-facing status writer must call it too.
- **Brief:** a Board columns section of at most 1000 characters, else one line that points to `workbench_info`, plus a "Turned off" line (`cmd/workbench_brief_columns.go`).
- **Desktop:** columns are edited in Project Setup → Board (**Columns…** above the board opens it). Layout is `BoardColumnLayout`. With nothing defined and nothing hidden, every agent text and the board are the same as without the feature.
- The phone shows the column title in place of the status label.
- Spec: `docs/superpowers/specs/2026-10-16-workbench-board-columns-design.md`.

## Archive (PROJ-15)

- **The rule is a view, and nothing is written per target.** `workbench_target_archive` decides on every read. A subtree is archived when all its targets on the board are `done` or `dismissed`, every close time parses, and either rule holds: the newest close is older than `projects.archive_after_days` (default 14, 0 = never), or it is not after `projects.archived_through`.
- Close time is the target's latest history row, else its `updated_at`. So a group leaves whole, after its last piece closed; reopening a target, adding or moving open work under it, or a changed setting brings it back at once.
- **Writers of the setting: only the Desktop** (`WorkbenchQueries.setArchiveAfterDays`, `archiveClosedTargetsNow`, `clearArchivedThrough`). The Go twins in `internal/db/workbenches.go` are for tests and tooling. There is no CLI or MCP writer on purpose: an agent must not be able to tidy the board away.
- **Archive Closed Targets Now** stores one moment per workbench, in SQL time with second precision. It works under **Never** too and asks no confirmation. **Undo Archive Now** forgets the moment, whatever number of clicks made it; what the age rule archives stays archived.
- **Go reads:** `db.GetWorkbenchBoard` returns the full forest and marks `BoardNode.Archived`; `db.WithoutArchived` prunes it; `db.IsWorkbenchTargetArchived` answers one id. Swift marks nodes from the same view and has no copy of the rule.
- **Readers of the full board on purpose:** the drift check, `workbench_info`'s `targets_by_status`, the session report, the briefing's workbench block and resync's empty-board test.
- **Agents see less by default.** `workbench_board` lists open work and the closed targets above it; other closed targets are counted in `closed` and `closed_children`, archived ones in `archived` and `archived_children`. `include_closed` adds closed targets in a short form, `include_archived` adds archived ones too. In a workbench session `list_targets` also hides archived targets unless `include_archived: true`; `get_target` finds any id and says `archived`.
- **CLI:** `workbench board` prints the pruned board with the counts; `--archived` prints all. `workbench show` prints both settings.
- **Limits:** a target that comes of age while the board is open leaves at the next reload. SQLite cannot push a workbench filter into the view, so every read computes the archive over all workbench targets in the database (`TestProj15_LargeBoardReadIsFast` guards the time). A closed target with no history comes back after a later edit until the age rule takes it.
- Specs: `docs/superpowers/specs/2026-10-04-workbench-board-archive-design.md`, `docs/superpowers/specs/2026-10-07-workbench-archive-now-design.md`.

## Grouping and search (PROJ-09)

- A target moves only inside its workbench and never under itself or its subtree. The check is in the write (`db.ErrParentCycle`), a walk up the ancestors that also ends on a row already in a cycle. `targets update --parent` checks before the write, outside a transaction, so there it is best effort.
- Both old and new parents get their progress again, and their status follows from the rollup.
- List drag and drop carries a prefixed `WorkbenchTargetDrag` payload, so text dropped from a terminal never moves a target.
- Search (`WorkbenchBoardSearch`): `#N` matches the id only, a bare number the id or the text, other text the title or intent. A match keeps its ancestors and subtree, and search ignores folding and always includes closed and archived targets.
- The skill tells agents to look for related targets before `create_targets` and to nest the new one under their group.

## The Desktop view

- **Lanes.** Kanban shows by default one lane per top-level group and **No group** last; **Lanes: None** gives flat columns. Inside a group the scope's own leaves come first under **Tasks**. A lane's Done is uncapped and folded ("N done — show"); in flat columns it is cut at 10 cards. A lane with nothing to show is left out unless its root is open and no search is on.
- **A card moves only inside its lane.** A drop into another lane is refused with a message, because the lane is the parent; **Move to…** changes it.
- **Group progress** (`WorkbenchGroupSummary`) is the same in the lane, the panel and the path bar: done leaves over the leaves that count, dismissed never, archived only with the Archive toggle.
- **Scope** (`WorkbenchBoardScope`) opens any group, for Kanban and List alike. An id that is gone or is now a leaf shows the whole board and is kept. An archived group opens only with Archive on or under a search.
- **Side panel** (`WorkbenchTargetPanel`) lies over the board without a scrim, 360–720 pt wide. Its shape, task or group, comes from the node and is never stored. `panelPath` is the navigation stack: a board click resets it, a parent link or a sub-task row pushes, and an id already on the path cuts it back. Esc closes the panel first, then leaves one scope level.
- **Drafts belong to their target.** Comment and description drafts live in the view model by target, so they are never posted to another one. Moving the panel away saves the open description editor; a failed save keeps the draft and names the target. A draft whose target left the board is dropped with one message.
- **New Task** (`WorkbenchNewTargetSheet`) writes a non-default column right after the creation, as a second write.
- **Work on It** sets the status only after the session's process is `.running`. A failed status write leaves the session running and shows the reason. Limit: a shell that exits a moment later (`claude` missing, a refused resume) still counts as running, so the target moves. A start from the phone does not set the status.
- **Remembered per workbench** in UserDefaults: `projects.boardMode.<id>`, `projects.boardKanbanFilter.<id>` (the scope), `projects.boardLanes.<id>`, `projects.boardFoldedLanes.<id>` (No group = 0; a Tasks lane shares its scope's id). `projects.boardPanelWidth` is one for all. Show done, Archive and unfolded Done lanes live only while the app runs.
- Spec: `docs/superpowers/specs/2026-10-06-workbench-board-hierarchy-design.md`.

## Images of a target

- `create_targets` items take `images`; `update_target` takes `add_images` and `remove_image_ids`, as absolute paths. `workbenchfiles.Check` reads each before any row is written: a regular file, no symlink, PNG, JPEG, GIF or WebP by content, at most 5 MB. A target has at most 20.
- Copies go to `<workspace>/project_files/<project_id>/<sha256>.<ext>`, outside the folder so that nothing gets committed, one copy per content per workbench. The rows (`project_target_images`) are written in the targets' transaction; a failed write removes only the copies it created (`Image.Created`).
- `workbench delete` removes the directory after the rows. `targets delete` and a detach remove copies nothing else names (`Store.Discard`, never outside the store). Both report `files_ok` and `files_error`, which the Desktop shows.
- `get_target` gives the stored path, which the agent can read. The Desktop only shows images: it cannot attach or detach. A pasted image with no file path cannot be attached; the skill asks the owner for a file.

## Language

The board is written in the language the owner uses with the agent, not in the repository's. The brief and `workbench_info` carry one line for it (`tools.BoardLanguageLine`), and the skill repeats it. It is advice: no write is refused for its language. The column `projects.board_language` exists but nothing reads it.

## Where the code is

- Go: `internal/db/workbench_board.go`, `internal/db/workbench_archive_reads.go`, `internal/db/board_columns.go`, `internal/db/target_owner_writes.go`, `internal/workbenchfiles`, `internal/tools` (`workbench_board.go`, `workbench_columns.go`, `workbench_blocked.go`), `cmd/workbench_columns.go`.
- Desktop: `WorkbenchBoardViewModel` and its extensions, `WatchtowerDesktop/Sources/Views/Workbench/`; the pure rules (`WorkbenchBoardOutline`, `WorkbenchBoardKanban`, `WorkbenchBoardScope`, `BoardColumnLayout`) are in `WatchtowerCore` with tests in `Tests/Core`.
- Guard tests are named `TestProj05_…`, `TestProj06_…`, `TestProj09_…`, `TestProj15_…`, `TestProj19_…` and their Swift twins; the inventory lists them.
