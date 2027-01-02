# Diff reviewer (Branch review)

The owner reads what an agent session changed in its folder, comments on lines and sends the comments as one **round**; the agent reads them with `get_review`. The next round shows what changed since, carries the unresolved comments and keeps the Viewed mark of every file whose content did not change. In the app the pane is **Branch review**.

- Contracts: [docs/inventory/review.md](../inventory/review.md) (REVIEW-01..05), PROJ-04, PROJ-12 and PROJ-14 in [workbench.md](../inventory/workbench.md), DEV-06 in [dev-surface.md](../inventory/dev-surface.md).
- What the owner sees: [Branch review](../guide/features/workbench/diff-review.md), [Reviewing a big branch](../guide/features/workbench/big-branch-review.md).
- Specs: [the reviewer](../superpowers/specs/2026-10-16-workbench-diff-reviewer-design.md), [the pane](../superpowers/specs/2026-10-20-branch-review-design.md), [Approve, folding, navigation](../superpowers/specs/2026-10-24-branch-review-polish-design.md).

## Parts

| File | Covers |
| --- | --- |
| this note | snapshot, rounds, the reviewed place, comments, the pane |
| [diff-reviewer-overview.md](diff-reviewer-overview.md) | chapters, lanes, danger, the AI overview, its cache, lock and stream |
| [diff-reviewer-agent.md](diff-reviewer-agent.md) | Undo, the agent's tools, lenses, Find repeats, the Reviewer chat |

## Flow

1. **Review** on the session's strip or **Review Branch** in its row menu runs `review start`, which snapshots the place and opens the round.
2. The owner marks files Viewed and writes drafts; drafts stay in the round.
3. **Request changes** runs `review send`, **Approve** runs `review approve`. Only after Go stored the verdict does the Desktop type one line into the session, through PROJ-12's gates (REVIEW-04).
4. The agent calls `get_review N`; the round becomes `delivered`.
5. The next round carries every unresolved comment (REVIEW-03).

## Snapshot and diff (`internal/reviewdiff`)

- `Snapshot` writes the work tree (tracked and untracked, not ignored) as a tree object through a private temporary index. The seed is a copy of the owner's index with its mtime kept, so racy entries are re-hashed; `read-tree HEAD` when the index is split or the copy fails. Both seeds give the same tree. Only git objects are written (REVIEW-01).
- `Base` picks the comparison base: the merge-base with the default branch, and a label.
- A done context (the 30 s budget, a cancel) is an error in `Base`, `File`, `TreeExists` and the HEAD check, never "no commit", "not in the tree" or "pruned". `start` then answers an error and stores no round.
- `Diff(from, to)` parses `diff-tree -p` plus `diff-tree -z --raw`. An empty line inside a hunk is a blank context line (`diff.suppressBlankEmpty`). A type change (file to symlink and back) takes two patch sections. A scanner error fails the whole `Diff`; it never returns a part.
- Caps are in `limits.go`: 1 MiB a file, 5,000 changed lines a file, 50,000 lines in all. Generated and vendored files are collapsed by name pattern; the `linguist-generated` attribute is not read.
- `review file --old-path` reads a renamed file's old side at its old path.
- Git runs through `internal/gitbin` `ExecEnv` with the background-read hardening. Calls that read content blank the folder's `filter.*` drivers (REVIEW-05), so LFS files are snapshotted as raw bytes.
- The runner keeps git's exit code (`GitExitError`). Only exit 1 of `symbolic-ref --quiet`, `rev-parse --verify --quiet` and `merge-base` means detached, missing or no common base; any other exit fails the start, and the open round is not moved on a guess.

## Data and who writes it

| Table | Holds | Writer |
| --- | --- | --- |
| `review_rounds` | status `open`, `sent`, `delivered`; outcome; place; base, tree and head; mode, phase, chapter, active seconds | Go opens, moves, sends, approves and delivers; Swift writes mode, phase, `chapter_key` and `active_seconds`, only while the round is open |
| `review_comments` | status `draft`, `sent`, `carried`, `resolved`, `outdated`; path, side, lines, quote with prefix and suffix, lens, the agent's reply | Swift drafts, carries, resolves, reopens; Go sends and stores the agent's reply |
| `review_viewed` | `(round_id, path, content_sha)` | Swift |
| `review_checks` | `(round_id, chapter_key, lens, item_key)` and a state | Swift |

- A partial unique index allows one open round per session.
- A comment's place is re-found by its quote (`ReviewCommentAnchor`): moved, or lost and then `outdated`. A design comment has no file and never moves.
- `content_sha` is a hash of `new_mode`, a newline and `new_blob`, always from the **all changes** diff, so binary, too-large, truncated and mode-only changes move it too.
- Checks of a chapter that no longer exists stay in the table.
- A new round takes the mode of the previous sent round (Go, at create).
- Watchman also sends and approves rounds, under the same open-round guard (REVIEW-04).

## Commands (`cmd/workbench_review*.go`)

- `workbench review start|diff|file|send|approve|context|revert-hunk|overview|map|lessons`. Failures answer an envelope with `ok: false`.
- `start --refresh` snapshots the open round again. With no open round it answers "no open review round" and never creates one. A plain `start` creates a round when none is open, but carries no comments: only the Desktop's `open()` does that (REVIEW-03).
- `context` gives the linked targets, their plan task, the lenses and their notes. It checks that the session belongs to the workbench, resolves symlinks of plan reads, stays inside the folder and caps a read at 1 MB. A linked target that cannot be read fails the command; it is not skipped.
- `send`, `approve` and `revert-hunk` refuse under an agent marker and otherwise need the owner's Confirm (AGENT-07). The Desktop's own press is confirmed at once.
- `approve` stores what the approval covers: everything the owner wrote so far in the sessions of the branch. It can also queue a Watchman merge that waited for it (`db.ApproveReviewRoundOn`, [watchman-owner-lines.md](watchman-owner-lines.md)).
- `ApproveReviewRound` refuses while drafts or unresolved earlier comments are left; `--resolve-open` resolves the earlier ones in the same transaction.
- The typed lines come from `DeliveryLine` and `ApprovedLine` and their Swift twin `ReviewDeliveryLine`, pinned by `internal/reviewdiff/testdata/lines`.
- `workbench brief` adds a line for every sent, unread round of the session; it is never cut.

## The reviewed place (`tools.ResolveReviewSource`)

`review start` resolves the place on every call. The task branch is the first non-empty `branch` of the session's target and its ancestors (`db.TicketBranchChain`); the base branch is the next different one above it.

| The session's folder | The round reads |
| --- | --- |
| its target has no branch | the folder against the default branch |
| is on the task branch | the folder against the base branch (`HeadBase`) |
| is on the default branch or detached, and the task branch exists locally or on origin | the branch's tip |
| is on any other branch, or the task branch is found nowhere | the folder against the default branch |

- `HeadBranch` is read as the full `refs/heads/…`, so a tag of the same name cannot confuse it.
- **Branch tip:** `source` is `pr` (the constant `db.ReviewSourceBranch`; there is no GitHub PR source), `branch` is the reviewed branch and `tree_sha` the tip commit's tree. The local branch wins for the tip (the owner's work), origin's for the base (what the branch merges into). With no common history the base is the empty tree, labelled "no common base".
- A branch-tip round is read-only: Go refuses Undo right after the open check, and the Desktop refuses before the CLI.
- **The round follows the place.** When folder, source or branch differ from what the session resolves to now, `start` moves the open round in place (`db.RepointReviewRound`) and keeps its id, comments, Viewed marks and `prev_round_id`. Closing it would deliver it: there is no "superseded" status.
- A folder round whose base label changed (`folderBaseMoved`) moves its base and tree together. New commits on the base branch are not a move: a folder Refresh keeps its base, a branch-tip Refresh reads tip and base again.
- **Since round N** needs a previous round of the same place (`samePlace`) with its tree still in git. Otherwise the round answers `prev_tree_lost`, the pane opens on **All changes** with a banner, and comments still carry.
- **A removed worktree is not a move.** When the session's folder and the round's own `folder_root` are both gone, `start` answers the round unchanged with `place_missing: true`. When only the agent's last subfolder is gone, the round refreshes at its own `folder_root`.
- The agent's side reads the same place through `tools.SnapshotReviewSession`; see [the agent's part](diff-reviewer-agent.md).

## Carry-over and staleness (`ReviewChangesModel`)

- `open()` is the one path that creates a round and carries. Refresh on a sent round goes through it.
- Sent and carried comments go on as `carried` or `outdated`, outdated ones as outdated, resolved ones never. Deleting a carried comment resolves it, so a reopen does not carry it again.
- The overview and the comment places follow `ReviewRoundInfo.diffKey` (base and tree). A comment row records only its tree, so drafts and carried comments are placed again whenever the model has not seen the round on this base. If that fails, a banner says so and the rows stay as they were.
- Old-side comments are refused in the **Since** view.
- Adding or editing a comment on a sent round is refused. If Go answers that the round was already sent, nothing is typed.
- A write that hits `SQLITE_BUSY` is retried once after 300 ms. The state save on a pane change shows no error.
- Approve is off while there are drafts or the session is gone (`approvalBlocker`). A refused Approve reloads the round's real status. The approved banner does not come back after a relaunch.

## The pane (`Views/Workbench/Review/`)

- `WorkspacePane.changes(sessionID)`, one `ReviewChangesModel` per session.
- **Review button** (`showsReviewButton`): shown for an agent session with uncommitted edits, unpushed commits, a branch other than `main` or `master`, or a detached HEAD, and always while that session's pane is on screen.
- **Identity bar** (`ReviewIdentityPresentation`): branch and base, size, uncommitted count, place. With nothing committed past the base on the default branch it says that only uncommitted edits are reviewed; an unpushed `main` shows the normal line. A branch-tip round never shows the uncommitted count.
- **Diff page** (`diff.js`, Monaco): unchanged regions fold with 3 lines of context. Comments on folded lines are unfolded by moving the modified editor's cursor to the line, because Monaco then reveals it; the owner's selection is put back. **Full file** resets on every file change and is never stored. `make editor-bridge-check` covers the page.
- **File tree** (`ReviewFileTree`): unviewed and open-comment counts per folder; the collapsed set resets per round.
- **Navigation:** `ReviewPathMap` maps repository paths to the session folder. `showLocation` asks the key pane's `CodeLocationDestination` first, then Files. `codenav.js` is shared with the code viewer; the diff's old side has no go to definition. A file outside the diff opens in `ReviewCodePreview`, read-only.
- **Ask agent** (`ReviewAskQuote`): at most 40 lines, quoted into the session's shared Workchat draft; the old side is marked.
- **Chapter viewed** is ⌥⌘Return because ⌥⌘↓ is the next unviewed file.
- **Review time** (`ReviewPace`): counts only while the window is key and the owner acted within 120 s; one tick adds at most 15 s; saved about every 30 s. At 3,600 s the header shows a break hint. It counts input anywhere in the window; this is the owner's choice.

## Big branches

Chapters, lanes, danger levels and the chapter-by-chapter overview are in [diff-reviewer-overview.md](diff-reviewer-overview.md).

## Limits

- Intent items are the linked targets and the lanes' tickets; there is no free-form intent.
- A workbench bound to a subfolder of a repository snapshots only that subfolder's uncommitted changes.
- On a branch-tip round, Show in Finder, go to definition, usages and the preview read the session's folder, not the reviewed tip.
- A hunk that is not undone is kept; there is no explicit Keep mark.

## Tests

- Guards: `TestReview01_*` to `TestReview05_*` in Go, `testReview03_*` and `testReview04_*` in Swift; the inventory lists them.
- Packages: `internal/reviewdiff`, `internal/db` (`review_rounds_test.go`), `cmd` (`-run WorkbenchReview`).
- Desktop: `ReviewChangesModelTests`, `ReviewQueriesTests`, `ReviewCommentAnchorTests`, `ReviewDeliveryLineTests`, `ReviewPresentationTests`.
