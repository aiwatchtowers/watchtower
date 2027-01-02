# Watchman — one-time passes and the agent's own merge

A call the guard stopped can run once with a pass: Watchman's for a call he checked, the owner's for a call that is his. Under `auto_merge: all` Watchman also gives a pinned pass for the agent's own pull request merge. Overview: [watchman.md](watchman.md). What is stopped and why: [watchman-limits.md](watchman-limits.md). The contract is WATCHMAN-01 in [the inventory](../inventory/watchman.md). Spec: `docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md`.

## Data

`watchman_items` rows of kind `guard` carry the call and its pass: `guard_key`, `guard_text`, `guard_branch`, `guard_task`, `pass_until`, `pass_used_at`, `pass_by`, `merge_pr`, `push_refs`, `push_used_at`.

## A pass

- It is for one call, one session and one run, for 30 minutes (`GuardPassFor`).
- The call's key (`cmd/watchman_guard_key.go`) is the SHA-256 of the tool, the folder and what the call does: for Bash the command alone, so another description or timeout is the same call; for any other tool the whole input. An allowed merge has a key of its own, over the pinned command without the folder.
- The hook classifies first and looks for a pass second, so a pass of Watchman (`pass_by = 'watchman'`) never covers an owner's call or a rewrite. The one exception is the pinned merge below.
- The hook gives the database 500 ms. After that the sidecar decides, no pass is looked up and a review is refused with `Watchman cannot check this now…`.

## Watchman's check of a call (`twin_guard.go`)

- A check (class `review`) is a `guard` item. At most 5 are open and 30 new an hour per session; one is decided at a time beside the twin's other work; a refusal stands for 30 minutes.
- The answer is a line in the session: `Watchman: you may run this once within 30 minutes, exactly as before: …` or `Watchman: do not run this: …`. An answer that was not typed goes into the next stall ping, and a pass that ran out meanwhile is renewed once.
- Before the decision and after it the check reads what the owner wrote in the session. A failed read, or an owner who keeps writing, refuses the call for the moment ([watchman-owner-lines.md](watchman-owner-lines.md)).
- While the workbench learns, a check is refused without a model.
- After 5 failed checks in a row in a session the owner gets one parked item, `Watchman cannot check commands: <error>`. A guard item never parks after used-up attempts otherwise: it is refused with a line. It is left to the owner when a conversation of the session is gone (`LeaveGuardCheckTx`).
- Guard answers and permission prompts sent back are not decisions: no **OK** / **Correct…**, never a precedent (WATCHMAN-03), not counted. How the journal lists them: [watchman-journal.md](watchman-journal.md).

## The agent's own prompt

A call that a pass let run can still raise the agent's permission prompt. The same yes answers it: one prompt of the same call, within 2 minutes (`PromptPassFor`), while the session is handed over. The request is stored as allowed with `decided_by` `owner_pass` (the owner's pass; not learned from) or `watchman` (Watchman's pass, and only while the call still reads as `review`, or is the merge `auto_merge: all` leaves to him). When that cannot be read, the prompt goes the usual way.

## The owner's pass

Only the owner gives it, by a press in the app or a verb in a terminal (refused under an AI agent's markers, and confirmed by the running app). Allowing one stop settles the same stop of the session with it (same call, or same pull request), and ends Watchman's check and unused pass of the stopped call: a yes is for one run. It covers a call that is the owner's and a check that Watchman left to the owner, never a rewrite. **Don't allow** stands for the same call for 30 minutes and ends Watchman's own check and unused pass of it.

- **A plain call** runs once, exactly as it was.
- **A push** (`push_refs`): the pre-push hook asks `watchman guard push-check`, which matches worktree, remote, refs and commits. It looks at the yes, runs the repository's own hook, then uses the yes up; no answer in about 5 s is a no for this run.
- When the own hook or the check failed, the identical push may run again within the 30 minutes, if it stands alone in its command; a forced push or a deletion is asked about again. A check that failed says `Watchman: the owner's answer to this push could not be checked. It is not a no: run the same push once more.`
- Fewer refs are the same push. A plain yes never covers a forced push. A remote with several addresses gets each of them once, the others within 5 minutes of the first, and the question names their number.
- Everything else the hook refuses stays refused; its text names the plain form to run.
- **A merge** (`guard_merge.go`): the hook stores the repository and number the command named, without the network. The daemon reads state, title, head, base and allowed methods (again after 1, 5 and 15 minutes when GitHub fails); until then the stop offers only **Don't allow…**.
- **Allow** on a merge reads the pull request again: a new head or base allows nothing and asks again. The pass fits only `gh pr merge N -R owner/repo --<method> --match-head-commit <sha>` (`-R host/owner/repo` under `GH_HOST`).
- While that pass is unused the daemon reads the base about once a minute; a new base withdraws the pass, the question returns ("Pull request #48 goes into main now. Merge it as it is now?") and a handed session is told not to merge.
- The base is named when it is not the default branch, the repository when it is not the task's.

## The agent's own merge under `auto_merge: all` (`twin_guard_merge.go`)

With `all`, and no goal's merge rule that narrows it, the hook does not park a merge of a named pull request. It queues one check per pull request and session, and answers `Watchman is checking pull request #N and its CI …`. A command with no number still parks; a merge beside a push or another action of the owner's is sent back to be split. The daemon checks it without a model: the setting again, the repository against the workbench's folders, then state, CI and conflicts through `gh`.

| Pull request | Result |
|---|---|
| green, no conflicts | a pass for `gh pr merge N -R … --match-head-commit <sha>`, given to the agent as a line; the session's open stops of the same pull request are settled |
| CI runs, or not there yet | looks again every 5 minutes, up to a day (30 minutes for no CI) |
| merge state unknown, head or base moved between the two reads | looks again in a minute |
| the owner wrote in a session of the work since the last review, or such a session cannot be known | the owner's stop, also when the pass was given and not used yet: [watchman-owner-lines.md](watchman-owner-lines.md#the-agents-own-merge) |
| red, conflict, draft, merged or closed, a day without an end | the agent is told what to fix; the owner is not asked |
| no CI after 30 minutes, a fork, another repository or host, more checks than one read gives (100), the setting changed, the workbench still learning | the owner's stop, as before |
| GitHub cannot be read | tried again each minute, after three failures in a row the agent is told to try later |

- The check is a `watchman_items` row: a daemon that stops releases it, one that crashes loses the lease, and the next one goes on. Only the lease holder writes the answer.
- A lost line is typed again with the next stall ping; a pass that ran out by then is not given again, the agent is told to run the merge again. A newer check of the pull request replaces a lost answer.
- Such a check takes none of the session's 5 places for open checks (the 30 an hour count it), and keeps the session off the stall watch for its first hour only.
- The pass is not used once the setting is no longer `all`: the hook reads it at the run, and so does the agent's permission prompt.
- Writers of one merge: the owner's **Don't allow** closes Watchman's open check of the same pull request and ends his unused pass; a later check that is refused or parked ends the earlier pass too; the setting is read again in the transaction that gives the pass.
- An earlier **Don't allow** does not stop a merge the agent starts later under `all`. A base that changes within the 30 minutes does not withdraw Watchman's pass (it does the owner's).
- No review by Watchman is needed for it. The merged pull request counts as Watchman's own (WATCHMAN-03).

## Limits

- For a tool other than Bash the yes finds the agent's prompt only when both hooks get the same input, byte for byte.
- A script file is judged by its call, not by its content. A pass is for the call's text, so a file can change between the answer and the run. Pushes and tags still meet the `pre-push` hook.
- A merge's base that moves and is merged between two reads is not noticed. While GitHub cannot be read or the background service is off nobody reads the base, and the pass stands for its 30 minutes whatever it becomes.
- The hook sees only its own `GH_HOST`, not one the agent's shell profile sets, and the question does not name the host.
- After a failed push check "Parked for the owner: …" still stands above the line that says it is not a no; a missing CLI reads as a refusal.
- A push that went out past the hook (`--no-verify`) may be repeated with the same commits while its pass lasts.

## Tests

The guards of the passes are listed under WATCHMAN-01 in [the inventory](../inventory/watchman.md).
