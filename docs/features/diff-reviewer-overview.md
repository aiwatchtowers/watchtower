# Diff reviewer: chapters and the AI overview

Branch review splits a round into chapters at once, without AI, and puts the dangerous ones first. The AI then describes each chapter and writes one summary. Part of [diff-reviewer.md](diff-reviewer.md).

- Specs: [business](../superpowers/specs/2026-11-07-big-branch-review-design.md), [technical](../superpowers/specs/2026-11-07-big-branch-review-technical.md).
- Code: `internal/reviewmap` (the map), `internal/reviewai` (the model runs), `cmd/workbench_review_map.go`, `cmd/workbench_review_overview.go`; in Swift `ReviewMapPresentation`, `ReviewChapterList`, `ReviewOverviewStream` and `ReviewChangesModel`.

## The map

`workbench review map --round R | --session S --json` writes nothing. The lane walk has 20 s (`reviewMapBudget`), the Desktop waits 60 s.

- Each file goes to the first step that takes it: the agent's chapters (`agent:<n>`), noise (`collapsed`, shown as **Can skip**), lanes (`lane:<lane>`), then directories (`dir:<dir>`). A lane over 400 changed lines splits into `lane:<lane>/<dir>`; a directory over 400 into `#N` parts.
- Reading order: level, then the agent's chapters, then changed lines, `collapsed` last.
- `collapsed` is never sent to a model. Keep the key: saved `review_checks` rows use it.
- Chapters come only from this map; the Desktop builds none. Without a map it shows files and diff without chapters, a banner with **Retry**, and starts no overview.

### Lanes

- A first-parent walk from the round's `head_sha` to its base finds lane merges by their subjects. A merge whose second parent is in the default branch is a base sync and is skipped.
- Direct commits go to their subject's tag: a Jira key, `#N`, a plan tag or a conventional scope.
- A file belongs to the lane with the most commits that touch it; the others are its `also`.
- A lane's title is the board target on that branch (`db.TargetsByBranches`), the Jira key in its name, its `#N` tag, or the branch name.
- The walk stops at 2,000 commits or 200 lanes. Past a limit, without a default branch, or on a round without `head_sha`, files fall back to directories and the map says `lanes_partial`.
- Squash-merged lanes are not found: only subjects are read.

### Danger and patterns

- Breaking: `migration_edited`, `api_removed`, `test_deleted`. Significant: `migration_added`, `dependency`, `ci`, `security_path`, `file_deleted`. Signals come from path, status and diff lines; `api_removed` is line-based. A chapter takes its highest file's level.
- Noise: lock and generated files, `testdata`, fixture, snapshot and golden folders, `.snap`, `.pbxproj`, `.xcodeproj`, binaries.
- A repository adds its own globs in `.watchtower/review-map.md` in the workbench folder, read under the lens file's rules (see [the agent's part](diff-reviewer-agent.md)). Headings are `## Breaking`, `## Significant`, `## Can skip`. `**` matches any depth; a glob without `/` matches a top-level file only. Anything else becomes a note in the map. This repository's own file is checked by `TestPatterns_ThisRepositorysFile`.

## The overview run

`workbench review overview --round R | --session S`. `--session` reads the session's place as it stands and opens no round; an empty diff answers ok without a model call.

- **Packing:** chapters go in reading order into batches of at most 2,500 shown lines (`MaxBatchLines`), at most 300 lines a file. A chapter over the limit gets its own batch, cut by file level, then path. A chapter with no line to show is described "not shown" without a call.
- **Calls:** one batch is one call (`review.overview`). More batches are one `review.chapters` call each, then one `review.summary` call over the intent, the map and the descriptions, never the diff. All are strong tier and tunable prompts.
- **Time** (`budget.go`): 4 calls at once; one call gets 90 s plus 60 s per started thousand lines; the summary 2 min; the run at most 45 min. Chapters not reached are `not_started`.
- **Intent:** the session's linked targets first, then one item per lane ticket with `source: lane`.
- **Validation:** the reply is never trusted. Bad JSON or an empty summary fails the call. Unknown chapter keys, paths, levels, statuses and item indexes are dropped one by one. Caps are in `limits.go`.
- A change of only Can-skip files is assembled without a call, with every intent item `not_found`.

### Cache

- `review_overview_parts`: one row per described chapter, keyed by its files and blobs, its line notes and the prompt version. Intent is not in the key. Rows are pruned after 30 days. A Refresh after one edit redoes one chapter.
- `review_overviews`: the assembled overview, keyed by project, tree, base and intent hash (the session's items and notes). A new note makes a new overview. It is stored whenever a summary exists, with the missing chapters in `incomplete`.
- Failures are never cached. A failed cache write goes to stderr and the overview is still answered.

### Lock

- Every form that calls the model holds `<workspace>/locks/review-overview-<project>-<hash of the folder>.lock`; the file names its holder: `desktop`, `agent` or `cli`.
- Only the streamed form waits, up to 50 min (`LockWaitCap`, above the longest run). It reads the parts again every 5 s, streams them as `cached`, then describes only what is left. Every other form answers `busy` at once.

### Stream and errors

- `--stream` prints `map`, `waiting`, `tick` (every 30 s), `chapter` and `summary` lines, then the envelope.
- `--continue`, `--chapter K`, `--summary` and `--cached-only` choose what to redo.
- Error classes: `timeout`, `provider`, `parse`, `cancelled`, `too_large`, `busy`. The provider's text goes to stderr and the envelope's `detail`, never to the log (FILES-01).
- SIGINT, SIGTERM or a cancelled parent cancels the model call, which kills its child.

## The Desktop's run (`ReviewChangesModel`)

- **Deep** starts the streamed run when the round opens and after a Refresh that changed the diff. **Quick** reads only the cache (`--cached-only`) and offers **Make overview**. An empty diff starts nothing.
- One process per session. A **Retry** pressed during a run is queued; one follow-up run takes every queued chapter and then the summary.
- A Refresh onto a new diff stops this session's run and starts it again; its finished chapters are cached. An Undo lets the run finish and follows it up when it lands. A run that only waits for the lock restarts after either.
- After an Undo the shown overview stays until the next Refresh.
- A run that ends on an older diff never replaces the current map. In Quick it shows as `outdated`, without risks, chapter texts or coverage.
- No complete line for 300 s (`streamSilenceLimit`) stops the run; a slow model call still ticks. There is no total time limit here.
- A killed or cut stream throws `ReviewStreamEnded`, which logs counts and times only.
- Closing the session or cancelling the reader ends the child's process group. It never signals another holder's process.
- A failed summary with every chapter described shows its own **Retry**. With a chapter missing, Go refuses `--summary` (`missing_parts`), so the chapters' Retry leads.

## Wrap-up

- `ReviewWrapUp.intentItems` gives one item per linked target, keyed `target:<id>` and worded by the target. The overview adds only its status, by item index. The model's words never reach the key, so a mark survives a new overview.
- **Partly** and **Not done** add a design comment under the `intent` lens; marking the item again replaces the earlier draft.

## The finish check

- `finish_session` reads this overview for the session's place (`internal/tools/workbench_finish_gate.go`, PROJ-14). It never runs the model.
- Only `source: session` items gate; each must be `done`. Lane items never gate, an `incomplete` overview counts, and a Can-skip-only change is refused until the owner agrees to the handover.
- When the diff takes more than one batch, the refusal tells the agent to run the command in the background.
- On a branch-tip place with uncommitted changes in the folder, the check and `overview --session` refuse, because the tip leaves those changes out. The map still shows the tip.

## Tests

`internal/reviewmap`, `internal/reviewai`, `cmd` (`-run WorkbenchReviewOverview`, `-run WorkbenchReviewMap`), `ReviewChangesModelTests`.
