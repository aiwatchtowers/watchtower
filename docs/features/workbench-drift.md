# Workbench: board drift

The drift check compares board targets with git and GitHub and names those that disagree: work that is merged but still open, done but not merged, or has not moved for days. It is mechanical, with no LLM, and never changes the board by itself. Contract: PROJ-07 in [the inventory](../inventory/workbench.md). Owner's view: [the guide](../guide/features/workbench/board-and-targets.md#read-the-drift-line). Overview: [workbench.md](workbench.md).

## The check

- `watchtower workbench check --workbench N [--json] [--stale-days 3] [--no-network]`, in `internal/workbenchcheck`. It reads the full board, archived targets included.
- A target takes part with its optional `branch` (the plain local name) and `pr`, set by `create_targets` or `update_target`. Without them it can only be `stale`.
- It runs read-only git subcommands, never fetches, and starts no git outside a repository. Git is found by `internal/gitbin`, never through PATH or the `/usr/bin/git` shim; when none is found the report says `git:false` and no git or `gh` runs.
- A failed git call or a deadline never becomes a finding. The report is marked `incomplete`.

| Kind | Meaning | Blocks a stop |
|---|---|---|
| `merged_but_open` | the branch or PR is merged, the target is open | yes |
| `branch_missing` | git does not know the branch | yes |
| `pr_closed_unmerged` | the PR was closed without a merge | yes |
| `done_but_unmerged` | done in the last 14 days, not merged, and no open work carries the branch or PR | no |
| `stale` | an in-progress leaf with no movement for `--stale-days` | no |
| `folder_removed` | the target's folder is no longer in the workbench; no git verdict is made | no |

- **Merged** means any of: a merge commit, a fast-forward of a local branch whose reflog shows work, a rebase merge (`git cherry`), a squash merge (patch id), or a PR that `gh` calls merged. The fix for a parent points at its sub-targets.

## Who runs it

- **Stop hook** (`workbench check --workbench N --stop-hook`): offline, 8 s for git (opening the database is not cut by it), always exit 0, a panic is recovered. It returns the blocking kinds as `{"decision":"block"}` once per stop (`stop_hook_active` keeps it silent after that). A hook left by a deleted workbench is silent.
- **Brief:** the open targets' findings only (`OpenOnly`), offline, 4 s. Reading closed ones too would make a session start slow.
- **Desktop board:** every finding (`WorkbenchDriftBanner`, `WorkbenchesViewModel.refreshDrift`), offline, when the board appears, on Refresh, and at most every 30 s while it is open. A failed or partial check is shown as such.
- `integrate status --json` reports `stop_hook`; the Desktop offers Repair without it.

## Fix

**Fix** in the drift list starts an agent session whose first prompt is `TerminalLaunch.driftFixPrompt`: run the check again, then update the board for each finding (at most 20 are listed, the rest counted). While that session works the button reads **Fixing…** and opens it. The link between button and session (`driftFixSessions`, `WorkbenchesViewModel+DriftFix.swift`) is only in memory, so after an app restart **Fix** starts a new one.

## Verdict cache

- All three Go callers pass `Options.CacheDir` = `<workspace>/cache/drift`; an empty value, the package default, means no cache. One JSON file per folder, named by a hash of the git common directory and the resolved folder path.
- **The invariant:** every entry is a pure function of its key (ref, tip, cache version, base commit, reflog size and time), so a cached run reports exactly what a cold run reports. Change `cacheVersion` with the algorithm.
- Before a cached squash verdict is reused, the run probes the folder's filter guard once (`diff --quiet <base> <base>`). A refusal makes the answer unknown, as in a cold run. Each content read still lists the folder's filter config again: that is a security check, not an oversight.
- The branch read covers only the board's branches, with a full read as the fallback.
- When the folder cannot be resolved or the cache cannot be written, the run is uncached and the report notes `drift cache not saved: <reason>; every check runs in full`. The brief and the Stop hook do not print it.
- Entries idle for 30 days are removed at the next write.
