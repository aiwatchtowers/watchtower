# Workbench: session report and starting from a target

What one agent session did: the target it works on, its tasks and pull requests, its open asks and its last word. This note covers the report, the `finish_session` gates, and how a session starts from a target. Contract PROJ-14 in [docs/inventory/workbench.md](../inventory/workbench.md) holds the exact rules for links, gates and the merged share; read it before you change them. Use: [guide](../guide/features/workbench/session-report.md). Specs: [report](../superpowers/specs/2026-10-03-workbench-session-report-design.md), [finish gates](../superpowers/specs/2026-10-24-finish-whole-ticket-design.md). Part of [workbench.md](workbench.md).

## Starting a session from a target

- **Work on It** starts an agent session with a first prompt: `Work on target #N using the watchtower-workbench skill.` A target with sub-targets gets `Work on group #N …` when the folder's installed skill knows that wording (`TerminalLaunch.workOnPrompt`, `skillKnowsGroups`); an old or edited skill gets the target wording. The skill's group section keys on this text, and `internal/instructions/suggest.go` and the hub's `workOnTargetPrompt` (`internal/hub/slices/sources/target.go`) repeat it: change all of them together.
- A target's session is found by an exact `target_id`, so a group never reuses the session of one of its sub-tasks (`latestTargetSession`, Swift `TerminalSessionPolicy.sessionForTarget`).
- `WorkbenchesViewModel.startForTarget` is the Swift launch path of a drift **Fix** and of a Watchman correction, with an own prompt, a placement and a worktree choice. A phone start does not use it: the hub starts that session in Go (`internal/hub/actions/handlers/session_start.go`). A launch that did not run throws, so the caller never reports a session that is not running. The prompt and "plan first" apply to a new session only: a reopened one resumes its conversation.
- The prompt goes to the agent in the `WATCHTOWER_FIRST_PROMPT` environment variable, and the launch line removes it again with `env -u`, so nothing in the prompt is parsed by a shell. A prompt that starts with `-` gets a leading space, so that it is never read as a flag. Go and Swift share the cases in `internal/sessionstart/testdata/launch_cases.json`.

## Data

- `terminal_sessions`: `target_id` and `target_bound_at` (the bound target), `finished_at`, `finish_summary` (stays after `finished_at` clears), `agent_failed_at`, `agent_error`.
- `terminal_session_targets`: the targets whose write tools this session called (`first_at`, `last_at`, and the status stamp). Only Go writes it, and only for the calling session.
- `workbench_pr_states`: a cache, per bench folder. Refs are `pr:<n>`, `branch:<name>` and `into:<base>:<branch>` (the merged share). Only the report's refresh writes it; the Desktop only reads.
- The report never writes a target, a status or a comment. The [drift check](workbench-drift.md) is the only place that flags "merged but still open".

## What the report counts

- **Lists** (On you, Now, Pull requests, Done) use the wide set: the session's own target subtree, the linked targets and the subtrees of linked parents.
- **Progress** counts the leaves under the bound target. With no bound target (or one that is archived or dismissed) it counts the wide set minus the leaves that another session owns (`internal/sessionreport/scope.go`, `newScope`).
- A leaf belongs to the session with the latest stamp: a status write on the leaf, or the time the session was bound to a target above it. On a tie the higher session id wins (`leafOwners`).
- Dismissed targets are in no count. A phase is the parent of in-scope leaves; a parent whose leaves are all still waiting and were never worked is not shown.
- In a bench with several folders, PRs, branches and merge verdicts are read only for targets of the session's own folder.

## Binding a session to a target

- The agent calls `set_session_target` (`internal/tools/workbench_session_target.go`; `0` clears it), the owner uses **Session Target** in the session's menu, which runs `workbench session-target`. Both go through the same check and write: an archived, dismissed or foreign target is refused.
- The binding changes the progress line at once, and `finish_session` then gates on the new subtree.

## The merged share

- A not-done leaf counts as merged when git finds its branch in its base: the branch of the nearest ancestor that has one, when it is a different branch. A plan task on its feature's branch is therefore never merged.
- A cached "merged" verdict survives branch cleanup and a failed read. An "open" one is fresh for 60 s, a merged or closed pull request for 10 min (`freshFor`, `settledFor` in `internal/sessionreport/refresh.go`).
- When a verdict could not be checked, the row carries `merged_stale` and reads "N merged (unchecked)" or "merged not checked". The failed verdict stays due, so the mark holds while the failure lasts. The phone uses the same words (`MergedShareText` in the Kit).

## Finishing

- `finish_session` (`internal/tools/workbench_finish.go`) takes a summary of at most 600 characters and 4 lines. It needs a Watchtower terminal session. Open asks are allowed. A repeat overwrites the summary.
- With the finish check on (see [methodology](workbench-methodology.md)) it is refused while the ticket has an open leaf, or while the session's changes have no complete AI overview for exactly that tree, base and intent. `handover_ask_id` passes both gates when the ask was filed by this session, is not withdrawn, is no folder suggestion, and names the ticket or a target under it. In a session handed to Watchman a review ask does not count either. A sub-session that inherited its target skips the leaves, not the overview. A session handed to Watchman has a third gate (see [watchman.md](watchman.md)).
- The gates never call a model. The agent makes the overview itself with `workbench review overview --session <id>`, under the same cache key as the owner's review round; a re-run redoes only the missing chapters. On a branch of several review batches the refusal tells the agent to run it in the background. See [diff-reviewer.md](diff-reviewer.md).
- **What the overview gate judges** (`ReviewSourceIn`, the same place as a review round): the session's folder, or the committed tip of the target's task branch when the folder stands on the default branch or is detached. So with a task branch on the target, going back to the default branch does not skip it. On a branch tip a folder with uncommitted changes is refused, because the reviewer would not read them.
- The overview gate is skipped with no git or outside a repository, with an empty diff, and for a folder place when the session left its own worktree for the workbench folder (`leftItsWorktree`). Any other git failure refuses.

## Refresh and failures

- CLI: `watchtower workbench session-report --workbench N (--session S | --summary) [--json] [--no-network]`. The exit code is non-zero only for an unknown workbench or session.
- `--session` refreshes for at most 10 s with git and, when allowed, `gh`; then it builds the report. What failed is in `pr_note`. Without `gh` only "merged or not" is known.
- `--summary` refreshes the merge verdicts for at most 3 s with git only. It never runs `gh`. Each cache write waits at most 250 ms for the write lock, and a verdict that was read but not saved still counts in that run's rows.
- `SessionReportCenter` (Desktop) runs the CLI: the rows every 15 s while the Workbench tab is on screen, the open report every 30 s and on each state change of its session. A view in a hidden or covered window runs nothing. Per kind and workbench there is at most one run plus one queued rerun.
- A failed run keeps the last good report and marks it stale. A failed first run shows "Could not load the report" with the error. `stop()` at quit ends the child process.

## Desktop

- The **Report** toggle on the session strip shows the report beside that session's own terminal or Workchat; it starts nothing. Every target id in it opens the Board with that card. A pull request number is a link only when `origin` is on github.com (`GitHubRemote`).
- A shell session has no report ("Pick a session"). Every agent kind has one.

## Limits

- No backfill: a session older than the link table shows only its bound target's subtree. A link write that failed is lost; the tool's result says so.
- A status the owner changes by hand is linked to no session.
- The remote is read once per workbench in an app run, so an `origin` added later needs an app restart.

## Code and tests

- Go: `internal/sessionreport`, `internal/tools/workbench_finish.go`, `internal/tools/workbench_finish_gate.go`, `cmd/workbench_session_report.go` (JSON goldens in `cmd/testdata`).
- Swift: `SessionReportCenter`, `SessionReportPresentation` (Core), `WorkbenchSessionReportView`.
- Guards: `TestProj14_*`; `TestWorkbenchSessionReport_SummaryNeverRunsGH`.
