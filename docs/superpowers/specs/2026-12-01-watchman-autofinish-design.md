# Watchman finishes the target — design

**Board:** #2525 (under the Watchman group #1859). **Status:** approved (ask #2002).
**Builds on:** `2026-11-16-watchman-design.md` (phase 1/2), `2026-11-21-watchman-tuning-design.md` (instructions, stall watch), `docs/features/watchman.md`, contracts `docs/inventory/watchman.md`.

## Goal

A target handed to Watchman goes from "armed" to "merged into main" without the owner. Along the way Watchman keeps the target's open tasks current (closes the ones that main already made obsolete), restarts an agent that got stuck, and calls the owner only for what stays his: release, tag, TestFlight, force-push, forced moves of shared branches, deletes outside the worktrees, messages other people see, and changes to behaviour contracts or guard tests.

Today the chain breaks in four places (recon, 2026-12-01):

1. Every PR merge parks (`main_ref`, `internal/watchman/hardlimit.go` `isPRMerge` + `mergeBackstop`), whatever the base.
2. The twin's code review never approves a PR whose base is the default branch (`MainMergeReason`, `internal/watchmanact/twin_review.go:566`).
3. An ask whose text names a merge (`askLimits` `main_ref` rows, `internal/watchman/asklimit.go`) parks, so "ready to merge?" always reaches the owner.
4. A stalled agent is parked after 3 pings (`StallMaxPings`, `stall.go`), and nothing checks whether the plan's remaining tasks are still needed.

## Decisions

- D1. Merge into `main` (and into an umbrella) is Watchman's; release, tag, TestFlight, force-push, `reset --hard` of a shared branch, delete outside the worktrees, outward messages stay the owner's — ask #1998.
- D2. The merge gate is: CI green by job conclusions (not `gh pr checks --watch`, which exits early), the review converged, Watchman's own Approve on the round whose head is the PR's head — conversation (2026-12-01), same rule the owner gave the agents (memory "merge own PRs").
- D3. Diffs touching `docs/inventory/**` or a guard test still park for the owner — conversation (2026-12-01; proposal accepted with the ask #1998 answer, nothing objected).
- D4. Codex sessions' permission prompts stay out of scope — conversation (2026-12-01).
- D5. Watchman closes an obsolete task itself, with a journal entry the owner can reverse, rather than asking — conversation (2026-12-01).
- D6. A stuck agent is restarted with context; the owner hears only if the restart stalls too — conversation (2026-12-01).
- D7. The merge is done by Go code in the daemon, not by the agent: the agent's own `gh pr merge` keeps parking — approved with the spec, ask #2002 (§1, "Why Go merges").
- D8. After a merge, if the armed target still has open, unblocked leaves and no live armed session, Watchman starts the next session on it — approved with the spec, ask #2002, with the cap of 10 starts per target per day (§4).

## Non-goals

- No release, tag or TestFlight by Watchman (D1).
- No change to the git `pre-push` hook: a push to `main` from an armed worktree stays refused; merging happens on GitHub only.
- No change for unarmed sessions: everything here acts only for an armed session or target (WATCHMAN-04).
- Codex permission prompts (D4).

## 1. The merge step

### Why Go merges (D7)

If the guard let the agent run `gh pr merge`, the gate (D2) would have to be checked from a Bash command line whose repository and PR number can be redirected (`-R`, `GH_REPO`, a `cd`, aliases) — the very reason phase 2 parks every merge. Go in the daemon knows the session, its worktree, its branch and the round it approved, so it reads the PR by branch from the worktree and checks the gate on data it trusts. The agent never needs a merge command: WATCHMAN-01's `main_ref` table stays as it is for the agent (no guard relaxed there).

### Flow

A new wait-point kind `merge` (`watchman_items.kind`, ref `('round', R)` = the approved round, so each Approve gets its own item; the umbrella's final merge is ref `('target', T)`):

1. **Queued** by the twin's `review_code` Approve, in the Approve transaction (one transaction with the round's approval and the item's finish), for every armed session, whether or not a PR exists yet; the item stores the approved head and the session's branch. Today's `MainMergeReason` park is removed: a PR into the default branch is approved like any other (Go parks for protected changes still run first — D3).
   - **Where the branch goes.** The umbrella is the armed target's `branch` when it differs from the default branch. Three cases, by the session's branch:
     - **A task branch under an umbrella** (umbrella set, session branch ≠ umbrella). The house flow merges it into the umbrella locally, with no PR. Watchman never opens a PR here. After a fetch, if `git merge-base --is-ancestor <head> origin/<umbrella>` → done `merged` (no merge into main yet; that is the umbrella's job, below). If not, the item is deferred 10 min, up to 3 times; then a **fix request** `The approved branch is not merged into <umbrella> yet. Run the gate, merge it into <umbrella> locally, push the umbrella, finish the session.`
     - **The umbrella branch itself** (session branch = umbrella). The merge goes into main and only once the whole target is done: while the target has open leaves (§3 run first), the item finishes `deferred_to_end` without merging, and §4 goes on. When the last leaf is closed, §4 queues the umbrella's final merge item, which runs the steps below against the umbrella's PR into the default branch. If there is no such PR, Watchman opens it (`gh pr create --head <umbrella> --base <default> --fill`); if it is a draft, Watchman marks it ready (`gh pr ready`). Neither is a hard limit.
     - **A branch with no umbrella** (the target has no `branch`, or it is the default branch). Its PR goes into the default branch. With no PR, the item is deferred 10 min, up to 3 times, giving the agent time to open it; then Watchman opens it itself (`gh pr create --head <branch> --base <default> --fill`).

     A failed create or ready counts an attempt; attempt 3 parks `the PR could not be opened`. Tests: `TestMerge_TaskBranchMergedIntoUmbrellaIsDone`, `TestMerge_TaskBranchNotInUmbrellaFixRequest`, `TestMerge_UmbrellaWaitsForLastLeaf`, `TestMerge_UmbrellaFinalOpensAndReadiesPR`, `TestMerge_NoUmbrellaCreatesPRAfterDeferrals`.
2. **Leased** by the twin worker like other items (same lease, attempts, `MaxDeciding` pool — the merge needs no model call, so it does not count against the strong-tier limit).
3. **Checks, in order, all through the `Run` seam (`gh`, `git`) in the session's worktree:**
   - the session is still armed (the lease re-check) and the round Watchman approved is still the session's last round;
   - `gh pr view <branch> --json number,state,isDraft,baseRefName,headRefOid,mergeable,mergeStateStatus`:
     - `state = MERGED` → done `merged` (someone merged it; no action);
     - `state = CLOSED` → done `parked`, reason `the PR was closed`;
     - `isDraft` → deferred 10 min (the umbrella PR stays draft until its last task lands; the agent runs `gh pr ready`, which is not a hard limit);
     - `headRefOid` ≠ the approved round's head → done `superseded` (new commits after the Approve go through a new review, which queues a new merge item);
     - `mergeable = CONFLICTING` → a **fix request** (below): `The PR conflicts with <base>. Merge <base> into the branch, resolve, push, finish the session; Watchman reviews and merges again.`;
   - CI, by job conclusion: `gh pr view --json statusCheckRollup`; every check `COMPLETED` with conclusion in `SUCCESS`, `SKIPPED`, `NEUTRAL` → green; any check still queued or running → deferred 5 min (no attempt spent); any `FAILURE`/`CANCELLED`/`TIMED_OUT`/`ACTION_REQUIRED` → a **fix request** naming the failed jobs and their URLs; no checks at all → deferred, and after 30 min parked `CI never reported on the PR`.
   - **The task is still wanted** (§3's check, run here on the session's bound leaves): a leaf the owner dismissed or moved back to `todo` since the Approve → parked `the owner changed the task after the review`; a leaf §3 finds `obsolete` → parked `the task looks obsolete: <reason>` (merging obsolete work is a judgment Watchman does not take alone). `done_already` does not stop the merge (it is this PR that did it).

   **Fix request.** The item stays open, state `waiting_fix` (deferred, not done), holding the failing reason and the head it saw. Delivery: if the session is live, the line goes in through `Answerer.DeliverLine`; if it is not (the usual case — the agent finished before the merge step), Watchman starts a fix session on the same target and branch through §4's start path, first prompt = the reason + `Fix it on branch <branch>, push, then finish_session.` (counts against §4's daily start cap). The item then watches the PR head: a new head → done `superseded` (the fix's own finish queues a new review, its Approve a new merge item). No head move within 6 h, or a fix session that cannot start after 3 tries, or 3 fix requests for the same PR → parked `the PR could not be fixed: <reason>`, so a stuck PR always reaches the owner instead of sitting silent. Tests: `TestMerge_FixRequestStartsSessionWhenNoneLive`, `TestMerge_FixRequestDeliveredToLiveSession`, `TestMerge_FixNeverPushedParksAfter6h`, `TestMerge_ThirdFixRequestParks`.
   - the base is not protected against this merge in a way Watchman cannot satisfy: a merge refused by GitHub (`gh pr merge` exit ≠ 0) parks with GitHub's message.
4. **Merge:** `gh pr merge <number> --merge --match-head-commit <approved head>` (house style: merge commits, `Merge pull request #N`; `--match-head-commit` makes GitHub refuse if the head moved between the check and the merge). Never `--admin`, never `--auto`.
5. **After:** item done `merged` with the PR number and merge commit in the journal (closes the v1 limit "merged into `feature/x`, PR #" is not tracked); the session's bound target and its `in_review`/`Complete` leaves move to `done` the way `watchtower-flow` says; the next session step (§4) runs.

### Failure modes

- **Host closes / daemon dies mid-merge.** The lease expires; the next lease re-reads the PR: `MERGED` → done `merged` without a second merge. `--match-head-commit` plus GitHub's own idempotence (a merged PR cannot merge again) make a retry safe. Test: `TestMerge_RestartAfterMergeFinishesMerged`.
- **Crash between Approve and queueing.** Both are in one transaction; a crash leaves neither. Test: `TestReviewApprove_QueuesMergeInSameTx`.
- **`gh` unavailable / network down.** The read fails → item released with backoff (attempt counted); attempt 3 parks `GitHub could not be reached`. Test: `TestMerge_GhFailureParksAfterThreeAttempts`.
- **Mac asleep during CI.** Deferral is by `not_before`; on wake the next pass reads CI again.
- **Agent finished, PR red or conflicting.** Covered by the fix request: never closed silently, ends in a merge, a new review or a park. Tests above.
- **Agent never opens the PR or never merges into the umbrella.** By branch case (step 1): a task branch gets a fix request to merge locally, the umbrella and a branch without an umbrella get a PR opened by Watchman. Tests in step 1.

### Writers and races

Writers of the PR's state: the agent (pushes commits, `gh pr ready`), the owner (merges or closes by hand, comments), GitHub (CI), Watchman (the merge). Who wins:
- Owner merges first → Watchman reads `MERGED`, records `merged` with `owner_first`-style note `merged by someone else`, never merges twice.
- Agent pushes after Approve → head moves → `--match-head-commit` refuses or the head check supersedes; new commits need a new review.
- Owner takes the session back (disarm) → the lease re-check drops the item (`superseded`), nothing merges.
- Two merge items for one PR (two sessions on one branch) → the UNIQUE `(ref_kind, ref_id, kind)` is per session; the second sees `MERGED` and finishes without action. Test: `TestMerge_TwoSessionsOneBranchMergesOnce`.

## 2. Asks about merging

The `askLimits` rows that park an ask for naming a **merge** (a PR merge, a merge into main) are removed. Such an ask goes to the twin like any other ask and is decided by the model on its whole text, so a question that only mentions a merge in passing is answered on what it actually asks. Nothing is answered by keyword. The twin's context for an armed session gains one fact: `Watchman merges this session's PR itself after its Approve and green CI; the agent does not merge.` So when the question really is "may I merge?", the twin answers along those lines. If the twin answered "yes, merge" anyway, the agent's `gh pr merge` would still be denied by the guard (WATCHMAN-01, unchanged for the agent), and the deny line tells it to finish the session.

The ask rows for a **push** or **rebase** onto main stay `main_ref` parks (an agent never needs them). Release/tag/TestFlight/force-push/outward/inventory ask rows are unchanged.

Tests: `TestAskParkedBy_MergeWordsNoLongerPark` (rows: "смержить PR в main?", "ready to merge #123?", "land this PR" → not parked; "push to main", "rebase onto master" → still park), `TestTwin_ArmedContextSaysWatchmanMerges`.

## 3. Keeping the tasks current

**When** (for an armed target only):
- **Sweep:** at each start of a session on the target (§4, the existing handover start, §1's fix session, §5's restart) and after each merge into main, over the target's open leaves (`todo`, not `blocked`, no open ask, not `in_progress`/`in_review`).
- **Before each plan task:** a session works a whole group, so Watchman cannot see a task being picked from inside it; it sees the board. When a leaf of an armed target moves to `in_progress` (the flow's "set each leaf `in_progress` when you start it", read each twin pass from `target_status_history`), Watchman checks that leaf at once. With a `done_already`/`obsolete` verdict, Watchman closes the leaf only by compare-and-set: in one transaction it re-reads the leaf and moves it only if it is still `in_progress` with the same `status_history` id Watchman saw. It then sends the session one line: `Watchman: task #<id> is <done already|obsolete>: <reason> (<commits>). It is closed; take the next one.` The agent may have started; it loses minutes, not the task. A leaf already checked against the same main head is not checked again.
- **Before merge:** §1 step 3 ("the task is still wanted").

**How:** first `git fetch origin <default branch>` in the workbench folder (a failed fetch → the check is skipped for this pass, leaves stay as they are). Then, per leaf whose last check is older than the fetched `origin/<default>` head (stored per leaf: `watchman_relevance(target_id, main_head, verdict, reason, commits, checked_at)`):
- Go prefilter: `git log --oneline --since=<leaf.created_at> origin/<default> -- <paths the task names>` (paths from the plan task's **Files** list, or the intent; no paths → the whole log since then, capped at 50 lines). An empty log → `current` with no model call, which is the usual case for a fresh plan.
- Otherwise one light-tier call: the leaf's title and intent, the plan task text when the intent names a plan file and task (read from the worktree), the log above, the titles of the done siblings. Reply: `current` / `done_already` / `obsolete` with a one-line reason and the commits it rests on.

No daily cap: the prefilter keeps calls to leaves whose files main actually changed. A pass checks at most 10 leaves and the rest go on the next pass (every 60 s), so a big plan is swept within minutes, not days.

- `current` → nothing.
- `done_already` → leaf `done`, `obsolete` → leaf `dismissed`, each with one `add_comment` on the leaf (`Watchman: <reason> (<commits>)`) and a journal item kind `relevance` (`unsure` 1) whose **Undo** in the morning journal reopens the leaf.
- A leaf whose verdict rests on no commit (the model names none, or names commits not in the log) → treated as `current`; Go never closes a task without a commit to point at.

Failure modes: the call fails or times out → the leaf stays as is (fails open toward doing the work, never toward closing it); the host closes mid-sweep → each leaf's verdict and its board move are one transaction, the sweep resumes on the next pass. Writers of the leaf: the owner (board), agents (`update_target`), Watchman (this sweep). Every Watchman close is a compare-and-set on the status it read: `todo` for the sweep, `in_progress` with the same history id for the start check. If anything moved the leaf since the read, Watchman does nothing (the owner or the agent wins). **After** a Watchman close, the owner and the agent still win. If the agent sets the closed leaf `in_review`/`done` anyway (it had finished, or disagrees), Watchman leaves it, does not close it again for the same main head, and marks its journal item `overridden`; an owner's reopen is the same as **Undo**. Watchman never fights a later write. Tests: `TestRelevance_StartCheckCASLosesToAgentMove`, `TestRelevance_AgentOverrideAfterCloseIsKept`.

Tests: `TestRelevance_ClosesOnlyWithCommitEvidence`, `TestRelevance_LeafMovedMeanwhileUntouched`, `TestRelevance_FailureLeavesLeafOpen`, `TestRelevance_UndoReopens`, `TestRelevance_FetchesBeforeLog`, `TestRelevance_EmptyLogSkipsModel`, `TestRelevance_LeafStartedIsCheckedAndSessionTold`, `TestMerge_ObsoleteOrDismissedTaskParks`.

## 4. Driving the target to the end (D8)

After a merge (§1) or a session that finished without one (an umbrella task merged locally), Watchman looks at the armed target: if it has open, unblocked leaves (after §3) and no live armed session bound to it, it starts one with the first prompt `Work on group #<target>` through the existing handover start (`next session starting`, up to 3 tries, kept while the target's arming row lives). When no open leaf is left and the last merge landed in main, the target is done and Watchman journals `Target #N finished: <PRs>`; it is the only end-of-target notification the owner gets.

Limits: one live armed session per target at a time (so the machine never runs more than one Watchman-started session per target); at most **10** automatic session starts per target per day, counting §4, §1's fix sessions and §5's restarts together. This is a loop guard against a target that keeps failing, not a budget: a normal plan uses one start per task. The cap is checked before any start. When a start would pass it, Watchman parks **once per target**: one card `the target keeps restarting — last cause: <the reason this start was for>` (a fix request's reason, a stall, or the next task). Whatever asked for the start (a fix-request merge item, a stall row) is closed `superseded` by that card, so the owner never gets a second card for the same cause. The per-PR park (`the PR could not be fixed`) fires only while the daily cap is not reached. Test: `TestDrive_CapHitParksOnceWithCause`. The number is confirmed with the spec (ask #2002). Each start uses the session's usual model and harness, so tokens are what a session the owner started would cost.

Tests: `TestDrive_StartsNextSessionAfterMerge`, `TestDrive_NoStartWhileASessionLives`, `TestDrive_DailyStartCapParks`, `TestDrive_TargetFinishedJournals`.

## 5. Restarting a stuck agent (D6)

At `StallMaxPings` without progress, instead of parking, Watchman ends the stuck session (the same path as Take back + end, its worktree kept) and starts a new session on the same target with a first prompt carrying the context: the target, the branch and worktree, the last 20 lines of the session's chat feed, and `The previous session stopped and did not continue after 3 pings; pick up from the branch's state.` The restart is recorded on `watchman_stalls` (`restarted_from`). A restarted session that stalls again parks as today (`StallReason`). Tests: `TestStall_RestartsOnceThenParks`, `TestStall_RestartKeepsWorktree`.

## Data

Migration `00214_watchman_autofinish.sql`: `watchman_items.kind` CHECK gains `merge`, `relevance` (ref `('target', leaf)`) and `drive` (ref `('target', T)`: the "Target #N finished" entry and the start-cap park), `ref_kind` gains `target` and `start` (a start-cap or start-failure card keyed by its `watchman_starts` row), new columns `approved_head`, `fix_reason`, `fix_head`, `fix_requests` (table rebuild per CLAUDE.md, one `BEGIN IMMEDIATE` block, after `00212`'s pattern); `outcome` gains `merged`, `deferred_to_end` and `overridden` (a relevance close the agent or owner overrode); `state` gains `waiting_fix` (§1's fix request); new tables `watchman_relevance` and `watchman_starts` (one row per automatic start: target, cause, item, started_at, ok — the daily cap and the restart-safe claim); `watchman_stalls.restarted_from`. (Implementation details added at plan time, 2026-12-01; behaviour unchanged.) Mirrored into `schema.sql`, `TestAllTablesExist`, the golden snapshot and the Swift test schema.

## Contracts (inventory) and guard tests

Grepped 2026-12-01 for guards reading the touched files and functions:

| Guard | File | Fate |
|---|---|---|
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed` | `cmd/workbench_watchman_guard_test.go:27` | stays green: the agent's `gh pr merge` still denied (D7) |
| `TestWATCHMAN01_TwinNeverDecidesHardLimit` | `internal/watchmanact/twin_permission_test.go:106` | stays green: permission side unchanged |
| `TestWATCHMAN01_TwinNeverApprovesContractChange` | `internal/watchmanact/twin_review_test.go:725` | stays green (D3) |
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | `internal/watchmanact/twin_test.go:304` | extended: no merge, relevance sweep, drive start or restart for an unarmed session |
| `TestWATCHMAN06_NoActingImports` | `internal/watchman/guard_test.go:163` | stays green: merge/drive code lives in `watchmanact` |
| `TestTwin_ReviewCodeMainBaseParks` | `internal/watchmanact/twin_review_test.go:178` | changes: the "base is the default branch" row now approves and queues a merge; the "base unreadable" row still parks |
| `TestAskParkedBy` merge rows | `internal/watchman/asklimit_test.go` | changes: merge rows removed (the twin decides such asks, §2); push/rebase rows stay parks |
| `TestPrePush_RefusesMainFromNestedScript` | `internal/watchmanact/githooks_test.go:93` | stays green (non-goal) |
| `TestWatchmanGuard_HookBypassesToMainDenied` | `cmd/workbench_watchman_guard_test.go:411` | stays green |
| devpack skill text tests | `internal/devpack/workbench_flow_skill_test.go`, `workbench_test.go`, `testdata/watchtower-workbench-v22.md` | change with the new skill text (core pack v24, flow v14; the current core v23 is frozen as a fixture first) |

**WATCHMAN-01 amendment** (owner approval: ask #1998 for the boundary; this spec's review for the wording): "every PR merge parks" becomes "every PR merge **the agent** runs parks; Watchman's merge step merges a PR of an armed session only after its own Approve, green CI by job conclusion and an unmoved head (§1)". The ask-text `main_ref` rows for a merge are removed; such asks go to the twin (§2). New guard: `TestWATCHMAN01_MergeOnlyThroughGate` — no merge without Approve, with red/pending CI, with a moved head, for an unarmed session, or with a protected change.

## Skills and docs

- `watchtower-flow` (v14) and the core skill (v24): "a Watchman Approve counts for merging into a non-main branch" becomes "in a session handed to Watchman, do not merge the PR yourself: finish the session; Watchman merges after its Approve and green CI". Both the repo copies (`.claude/skills/…`) and the devpack copies.
- `docs/features/watchman.md`: new sections for §1–§5, v1 limits updated (the "Every `gh pr merge` the twin sees parks" bullet rewritten, the "merged into feature/x, PR #" line removed).
- `docs/features/README.md` summary line, `docs/inventory/watchman.md` WATCHMAN-01 + changelog entry.
- User guide page for Watchman (`docs/guide/`): what Watchman now does by itself and what it still leaves to the owner.
- Desktop: the morning journal shows `merge` (PR #, base, commit) and `relevance` (with **Undo**) items; the "Parked: merging to main is yours" copy and its Swift tests go. Mockups (light/dark, sample data): `docs/design/mockups/watchman-autofinish/` (`watchman-journal-merge`, `-relevance` with Undo, `-drive-park`).

## Tasks (for the plan)

1. Migration 00214 + schema mirrors.
2. Merge step (`watchmanact/merge.go`): gate, merge, failure handling; Approve queues it; `MainMergeReason` removed.
3. Merge asks answered in Go (§2).
4. Relevance sweep (§3).
5. Drive: next session after merge, target finished (§4).
6. Stall restart (§5).
7. Skills, inventory amendment, feature note, guide.
8. Desktop journal: `merge` and `relevance` cards, Undo.

Each task names its tests above; the full gate runs once on the umbrella before the PR into main.
