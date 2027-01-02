# Watchman — merging finished work

After the twin's **Approve**, Watchman merges the work itself: a task into its umbrella branch, a pull request into its base. Who merges is the owner's choice per project and per goal; when it is his, the work waits on a card. All of it acts only for an armed session or target (WATCHMAN-04) and lives in `internal/watchmanact` (`merge.go`, `merge_owner.go`, `stillwanted.go`). Part of [watchman.md](watchman.md). The settings: [watchman-settings.md](watchman-settings.md). Starts, relevance and the end of a target: [watchman-finish.md](watchman-finish.md).

Specs: `docs/superpowers/specs/2026-12-01-watchman-autofinish-design.md`, `docs/superpowers/specs/2026-12-08-watchman-settings-design.md`, `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §5.8. Contracts WATCHMAN-01, 03, 04 in [docs/inventory/watchman.md](../inventory/watchman.md).

The agent does not merge: its own `gh pr merge` waits (WATCHMAN-01). Under `all`, a merge that qualifies can run on a one-time pass pinned to the checked head ([watchman-passes.md](watchman-passes.md)). An armed session's instructions end with one of two lines (`watchmanMerges`): Watchman merges this session's PR itself after its Approve and green CI, or the owner merges. `umbrella` gives Watchman's line only to a session on a task under an umbrella, judged by the branch a review would read now (`tools.ResolveReviewSource`). A failed read, or no local `origin/HEAD`, gives the owner's line.

## Who merges: one rule

`auto_merge` of the project (`off`, `umbrella`, `all`) and the goal's own cap (`watchman_goals.merge_cap`) together give the rule in force: the narrower wins.

- The cap: `''` follows the project, `umbrella` leaves merges into main to the owner, `off` leaves him every merge. Every goal at or above the target counts, and an empty cap never hides a stricter goal above. A tree deeper than 64 parents gives `off` (`internal/db/watchman_merge_cap.go`).
- **One reader**: `db.WatchmanMergeRuleOn` (`WatchmanMergeRuleFor` on its own snapshot) serves the gate, `NoteWatchmanMergeCall`, the check of the agent's own merge, the guard hook, the twin's line and the judge. `TestMergeMode_OneReader` keeps a second reader out.
- **A session** also counts the goals over its own target and over each session above it, up to the one it is covered through. So a sub-session never has a wider rule than its parent. An unreadable goal gives `off`.
- **Writers of the cap.** The owner: `SetWatchmanMergeCap`, anything the project allows, last write wins. Watchman: `NarrowWatchmanMergeCapTx` through `watchman_instruction_set`'s `merge_cap`, only narrower, in one conditional UPDATE, and only in the owner's turn; from a check-in it is a card.
- **A merge pass** is used in a transaction that reads the rule again (`TakeMergeGuardPass`, `AnswerPromptByWatchmansMergePass`). A rule narrowed before it leaves the pass unused; one narrowed after it is for the next merge.
- **The judge** asks per task: a converged review finishes a task only where the rule over that task is `off`. A changed cap makes the judge due, in the same transaction, for the goals at or above it and the open ones below.
- A project narrowed later applies at once and the stored cap stays. A deleted goal leaves the project's rule.
- **Whose rule a text names**: `WatchmanMergeRule.ByGoal` (a goal's cap sets the mode) and `Above` (the cap of another goal over the work does). The reached report, the owner's card and the twin's stop read them.
- The gate and the twin's line both start the walk at `workTarget`: the item's own target, else its session's.

**The Mac's menu** (the panel's Merging row, `WatchmanGoalMerge`, `WatchmanMergeRow`): the row shows the rule in force, the tick this goal's own cap, the entries Go's `Allowed`. A choice runs `goal merge-cap` and is never shown before the database holds it. `WatchmanCenter.savingMergeCaps` lets one write run per goal. A write not known to be saved shows "Couldn't save who merges.", unless a reread shows it was stored. `testRulesAreGos` ties the Swift values, ranks and the walk's limit to Go.

## The queue

- The Approve of a `review_code` round queues one `merge` item, only when the head's tree equals the reviewed tree. Uncommitted changes, or a final item without an approving round, queue nothing or park.
- The item's repository (`workbench_folder_id`) is read once, when it is queued: its session's folder, or a final item's target's. A deleted session so never moves its merges, fix budget or never-twice guard to the home folder.
- It is leased only while its session or target is armed in its own right. The arming is read again right before the merge.

## The gate for a pull request

The PR is read again on every pass.

- **Merged**: recorded, no second call. **Closed**: parked (`the PR was closed`), never reopened. An owner's park is never overridden.
- **A moved head** supersedes the item. **A conflict or red CI** sends one fix request. CI is judged by job conclusion.
- **Pending CI or a draft** waits and parks after 24 h. No CI reporting 30 min after the Approve parks.
- Then `gh pr merge --match-head-commit <approved head>`. The item's error carries `gh pr merge called #N at <time>` from that call on, so a restart settles by PR number and the call is never made twice. A merge GitHub queues waits at most 24 h, then parks.
- The rule is read when the merge is due and again in the UPDATE that marks the call (`NoteWatchmanMergeCall`), so a choice saved meanwhile still stops it (`MergeCallRefused` → the owner's card). Reviews, fix requests and the landing check run in every mode.

**What the owner wrote** is read before the merge call, before an agent is asked to merge and right before that line is typed. A line no approval has read makes the merge the owner's for that approval, whatever the rule says: "Before a merge" in [watchman-owner-lines.md](watchman-owner-lines.md).

**A retargeted PR** parks: `the PR targets <base>, not <default>`, or `the PR merged into <base>, not <default>`. A merge call settled on a close or an open retarget is released for that PR only: another PR of the branch may merge, but that one, reopened or pointed back, is never merged by Watchman again (`Watchman already called merge on this PR before it was retargeted; merge it by hand`).

**A deleted session**, or one being deleted, parks the item (`the task's session was deleted`) while the work is armed, before any PR is opened or fix asked for; taken back, it is superseded without a card. Only an item with a merge-call mark still owed goes on, so that merge is settled.

**A target moved to another workbench folder**

- Before any merge call the final item is superseded, and the drive queues it again for the new folder. The final merge is queued only if the target is still in the folder that the drive read and the approving round's merge item belongs to that same folder.
- After a call it parks `the target moved to another folder after the merge call`, also when its approving round went stale meanwhile and when the target moved while the merge was in flight.
- A PR found merged after such a move moves no leaf. The item parks when Watchman called the merge; else it is superseded, so an Approve in the new folder can queue it again.

**Is the task still wanted** (`stillwanted.go`): a task that looks obsolete ([watchman-finish.md](watchman-finish.md)) parks the merge (`the task looks obsolete: <reason>`), and so does a task the owner changed after the review.

## The gate for a task under an umbrella

Never a PR; the agent merges into the umbrella branch and Watchman checks it.

1. Fetch, then look for the landing: the approved head is an ancestor of the umbrella, or merging it would change nothing (`landedByContent`: `git merge-tree --write-tree` gives the umbrella's own tree, so a squash or rebase counts). Found: settled, and nobody is asked to merge.
2. A moved local head supersedes the item. A branch still there gets 30 min of grace.
3. The merge is the owner's: his card goes up, also when the local branch is gone.
4. Else a missing local branch fails the attempt, and the third parks the item. A branch that is there gets a fix request.

Two sessions must not merge into one branch at once, so the brief of a handed session under an umbrella says to claim `merge:<umbrella branch>` first (`briefMergeClaim`, [agent-bus.md](agent-bus.md)).

**The umbrella goes to main** only on a head the twin currently approves (its approving round is carried and checked again); otherwise an umbrella session is started to review it.

**The board**: a leaf moves to **Complete** when it lands in the umbrella and to **Done** when it lands in main. When the umbrella lands in main, the leaves shown in **Complete** move to **Done** (done leaves without a column too, when Complete is the done status's first column).

**A setting that cannot be read** is never permission: no merge call and no merge line. The item is held 10 min at a time with no attempt spent, its card and fix request kept, and the error is logged once per item until a read succeeds.

## Fix requests

A conflict, red CI or a branch not in its umbrella is a line typed into the session (`Answerer`, PROJ-12), which waits up to 6 h for the head to move.

- Every line Watchman types starts `Watchman: `. The session feed reads that prefix as a Watchtower line (`via: watchman`), so it never becomes an owner precedent or an owner line in a restart brief.
- At most 3 requests per branch since it last merged; the next parks (`the PR could not be fixed: …`).
- The request is noted (`fix_head`) before the line is typed, so a line goes at most once per head. A line lost after that (a crash, a host that failed after the paste, a refused Return) ends in the 6 h park.
- **Checked right before typing**, held lines included (`fixStillOurs`): any line is dropped after a Take back or when its request is not the current one. Only the line that asks to merge (`isMergeRequest`) is also dropped when the merge became the owner's or the setting cannot be read. The next pass then judges afresh. A session started to make the merge gets the same check before its start is claimed, a retry too (`mergeStillOurs`): a refusal starts nothing and counts no start.
- **With no live session**, or one that takes no typing, a **fix session** starts through the start path. A retry that starts one gives the wait a new 6 h from that start, with no fix request counted. A session-only arming, or a session that cannot type, parks at once.

**The place of a fix or umbrella session.** It starts on the branch itself, never on a fresh one, whose review would not be that branch's: in the checkout that has it (`git worktree list`), else in a worktree made after a fetch (`workbenchgit.BranchWorktree`, `.claude/worktrees/br-<branch>`).

- A session cleanup never removes that worktree. The automatic repository pass may, once it is idle for 72 h, clean, pushed and without a session.
- A list that cannot be read or a worktree that cannot be made defers the start with no attempt spent. A fix then parks after 6 h with `the PR could not be fixed: Watchman could not make a place for <branch>: <error>`; the drive parks after 3 such failures in a row.
- A checkout where another session still works also makes the start wait (`Waiting for session #N before a fix of <branch>`).

Background git reads run through `TwinDeps.ReadRun` (`GitRead`: no fsmonitor command, hook or signature program from the checkout's config). Fetches use `UnattendedFetch`.

## The owner's merge card

A merge that is the owner's stays one `queued` `merge` item marked by `owner_merge_since`. `owner_merge_card` is JSON: `pr` (0 = a task), `base`, `branch`, `title`, `has_ci`, `not_landed_at`, `settle_held`, and `reason` (`owner_wrote`) when a line of the owner stopped a merge the setting leaves to Watchman.

- A PR reaches the card when its CI is green, or when none reported in 30 min (`has_ci` false). A mergeability GitHub has not computed delays it up to 10 min.
- A merge held by a goal's cap goes the same way as one held by the project: the card here, or the guard's stop for the agent's own merge. Nothing is dropped.
- **Open PR** opens `pr_url`, which the gate stores from gh's answer (`db.OwnerMergeCard.PRURL`). The iPhone keeps only an http(s) address with a host (`WatchmanMergeCards`) and hides the button without one.
- For a task, the sessions working on it are told once that merging into the umbrella is the owner's, or not to merge because the owner wrote after the review.
- Each later pass (every 10 min) looks for the landing by itself, in `origin/<umbrella>` for a task, so an unpushed merge is not found.

Two gestures ask for more. Both only write `owner_merge_ask`; the leased merge pass is the only code that settles.

- **I merged it** (`check`): look now. Not found sets `not_landed_at` and the card stays.
- **Settle anyway** (`settle`): a task settles on the owner's word. Only for a task, never a PR, whose check already failed; dropped when the card's branch or base changed since. After a daemon restart the pass asks git again whether an umbrella target in another folder is the same repository. While that fails the word waits and the card says why (`settle_held`, words in `WatchmanHeldSettle`).

Both are refused when the item is not at the gate or its work was taken back. With the card up, a git or GitHub failure is held 10 min and spends no attempt; a failed look at whether an umbrella target's folder is the same repository, outside a waiting Settle anyway, spends attempts and parks after three. An umbrella branch gone from origin parks at once. If the owner later gives Watchman the merge, the next pass goes on.

## Precedents

A merge Watchman made carries the call mark and is never learned as the owner's (`TestWATCHMAN03_GitSourceSkipsWatchmanMerges`). One the owner made or settled stays his (`TestWATCHMAN03_OwnerMergeRationalesAreOwners`).

## Commands

- `watchtower watchman merged --item N [--anyway]`: the card's gestures. Tower command `watchman.merged {item, anyway}` → `{requested: true}`; `changed` when the merge does not wait for the owner, `not_permitted` for a caller that is not the signed Desktop or a phone with the Permissions grant. A repeat is safe. The phone sends it as `watchman_act`; a tap older than 10 minutes answers `expired` and writes nothing.
- `watchtower watchman goal merge-cap --target N [--mode project|umbrella|off] [--json]`: the goal's cap; without `--mode` it only reads. JSON: `ok`, `target_id`, `cap`, `project`, `mode` (in force), `allowed`, `error`. A mode wider than the project's is refused.

Both writes are owner verbs, refused under an AI agent's markers.

## Limits

- `Twin.fixDropped` (a fix line that was not typed) is in memory. After a daemon restart that request waits out its 6 h and parks.
- Three failed git or GitHub reads in a row before the owner's card is up park the item, with `off` too.
- The content check runs with lazy fetches off (`GIT_NO_LAZY_FETCH=1`), so in a partial clone a squash merge may read as not landed. **Settle anyway** closes the card; with Watchman merging, the agent is asked to merge.
- A worktree Watchman makes in a folder with its own credential helper passes the owner's global and system helpers as `-c credential.helper=…` arguments, so an inline helper's text is in the process list for the time of the checkout.
- A final item without a merge-call mark is superseded when its target moved folders, even when a sibling item of the branch already called merge on that PR; only the item that made the call parks.
- After a merge of two workbenches, same-numbered PRs of two repositories (`merge:pr:<n>`) keep one precedent. Merge items that named their home folder by NULL are pinned to it, so no false folder move is read.
