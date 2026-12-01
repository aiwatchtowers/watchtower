# Watchman finishes the target — design

**Board:** #2525 (under the Watchman group #1859). **Status:** draft for the owner's review.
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
- D7. The merge is done by Go code in the daemon, not by the agent: the agent's own `gh pr merge` keeps parking — this spec's proposal, for the owner's review (§1, "Why Go merges").
- D8. After a merge, if the armed target still has open, unblocked leaves and no live armed session, Watchman starts the next session on it — this spec's proposal, for the owner's review (§4).

## Non-goals

- No release, tag or TestFlight by Watchman (D1).
- No change to the git `pre-push` hook: a push to `main` from an armed worktree stays refused; merging happens on GitHub only.
- No change for unarmed sessions: everything here acts only for an armed session or target (WATCHMAN-04).
- Codex permission prompts (D4).

## 1. The merge step

### Why Go merges (D7)

If the guard let the agent run `gh pr merge`, the gate (D2) would have to be checked from a Bash command line whose repository and PR number can be redirected (`-R`, `GH_REPO`, a `cd`, aliases) — the very reason phase 2 parks every merge. Go in the daemon knows the session, its worktree, its branch and the round it approved, so it reads the PR by branch from the worktree and checks the gate on data it trusts. The agent never needs a merge command: WATCHMAN-01's `main_ref` table stays as it is for the agent (no guard relaxed there).

### Flow

A new wait-point kind `merge` (`watchman_items.kind`, ref `('session', S)`):

1. **Queued** by the twin's `review_code` Approve, in the Approve transaction (one transaction with the round's approval and the item's finish), for an armed session whose branch has an open PR. Today's `MainMergeReason` park is removed: a PR into the default branch is approved like any other (Go parks for protected changes still run first — D3).
   - For an umbrella task merged locally (`git merge` into the umbrella + push, the house flow) nothing is queued: that path already works; the merge item is for a GitHub PR.
2. **Leased** by the twin worker like other items (same lease, attempts, `MaxDeciding` pool — the merge needs no model call, so it does not count against the strong-tier limit).
3. **Checks, in order, all through the `Run` seam (`gh`, `git`) in the session's worktree:**
   - the session is still armed (the lease re-check) and the round Watchman approved is still the session's last round;
   - `gh pr view <branch> --json number,state,isDraft,baseRefName,headRefOid,mergeable,mergeStateStatus`:
     - `state = MERGED` → done `merged` (someone merged it; no action);
     - `state = CLOSED` → done `parked`, reason `the PR was closed`;
     - `isDraft` → deferred 10 min (the umbrella PR stays draft until its last task lands; the agent runs `gh pr ready`, which is not a hard limit);
     - `headRefOid` ≠ the approved round's head → done `superseded` (new commits after the Approve go through a new review, which queues a new merge item);
     - `mergeable = CONFLICTING` → a line to the agent (`Answerer.DeliverLine`): `The PR conflicts with <base>. Merge <base> into the branch, resolve, push; Watchman reviews and merges again.`; item done `changes`;
   - CI, by job conclusion: `gh pr view --json statusCheckRollup`; every check `COMPLETED` with conclusion in `SUCCESS`, `SKIPPED`, `NEUTRAL` → green; any check still queued or running → deferred 5 min (no attempt spent); any `FAILURE`/`CANCELLED`/`TIMED_OUT`/`ACTION_REQUIRED` → a line to the agent naming the failed jobs and their URLs, item done `changes`; no checks at all → deferred, and after 30 min parked `CI never reported on the PR`.
   - the base is not protected against this merge in a way Watchman cannot satisfy: a merge refused by GitHub (`gh pr merge` exit ≠ 0) parks with GitHub's message.
4. **Merge:** `gh pr merge <number> --merge --match-head-commit <approved head>` (house style: merge commits, `Merge pull request #N`; `--match-head-commit` makes GitHub refuse if the head moved between the check and the merge). Never `--admin`, never `--auto`.
5. **After:** item done `merged` with the PR number and merge commit in the journal (closes the v1 limit "merged into `feature/x`, PR #" is not tracked); the session's bound target and its `in_review`/`Complete` leaves move to `done` the way `watchtower-flow` says; the next session step (§4) runs.

### Failure modes

- **Host closes / daemon dies mid-merge.** The lease expires; the next lease re-reads the PR: `MERGED` → done `merged` without a second merge. `--match-head-commit` plus GitHub's own idempotence (a merged PR cannot merge again) make a retry safe. Test: `TestMerge_RestartAfterMergeFinishesMerged`.
- **Crash between Approve and queueing.** Both are in one transaction; a crash leaves neither. Test: `TestReviewApprove_QueuesMergeInSameTx`.
- **`gh` unavailable / network down.** The read fails → item released with backoff (attempt counted); attempt 3 parks `GitHub could not be reached`. Test: `TestMerge_GhFailureParksAfterThreeAttempts`.
- **Mac asleep during CI.** Deferral is by `not_before`; on wake the next pass reads CI again.

### Writers and races

Writers of the PR's state: the agent (pushes commits, `gh pr ready`), the owner (merges or closes by hand, comments), GitHub (CI), Watchman (the merge). Who wins:
- Owner merges first → Watchman reads `MERGED`, records `merged` with `owner_first`-style note `merged by someone else`, never merges twice.
- Agent pushes after Approve → head moves → `--match-head-commit` refuses or the head check supersedes; new commits need a new review.
- Owner takes the session back (disarm) → the lease re-check drops the item (`superseded`), nothing merges.
- Two merge items for one PR (two sessions on one branch) → the UNIQUE `(ref_kind, ref_id, kind)` is per session; the second sees `MERGED` and finishes without action. Test: `TestMerge_TwoSessionsOneBranchMergesOnce`.

## 2. Asks about merging

An ask in an armed session whose text names a merge of a PR or a merge into main (today the `main_ref` ask rows) is no longer parked. It is answered in Go, without a model call, with:

> Watchman merges the PR itself once the review is approved and CI is green. Finish the session with `finish_session`; do not merge by hand.

outcome `answered`, journal reason `merge asks are answered by the merge step`. The ask rows for a **push** or **rebase** onto main stay `main_ref` parks (an agent never needs them). Release/tag/TestFlight/force-push/outward/inventory ask rows are unchanged.

Test: `TestAskParkedBy_MergeWordsAnsweredNotParked` (table rows: "смержить PR в main?", "ready to merge #123?", "land this PR" → canned answer; "push to main", "rebase onto master" → still park).

## 3. Keeping the tasks current

**When:** for an armed target, at each start of a session on it (§4 and the existing handover start), and after each merge into main, Watchman checks the target's open leaves (`todo`, not `blocked`, no open ask, not `in_progress`/`in_review`).

**How:** one light-tier call per leaf whose last check is older than main's HEAD (stored per leaf: `watchman_relevance(target_id, main_head, verdict, checked_at)`), inputs: the leaf's title and intent, the plan task text when the intent names a plan file and task (read from the worktree), `git log --oneline <leaf.created_at>..origin/main -- <paths the task names>` (capped at 50 lines), the titles of the done siblings. Reply: `current` / `done_already` / `obsolete` with a one-line reason and the commits it rests on.

- `current` → nothing.
- `done_already` → leaf `done`, `obsolete` → leaf `dismissed`, each with one `add_comment` on the leaf (`Watchman: <reason> (<commits>)`) and a journal item kind `relevance` (`unsure` 1) whose **Undo** in the morning journal reopens the leaf.
- A leaf whose verdict rests on no commit (the model names none, or names commits not in the log) → treated as `current`; Go never closes a task without a commit to point at.
- Cap: at most 20 calls per target per day; past it, the rest wait for the next day.

Failure modes: the call fails or times out → the leaf stays as is (fails open toward doing the work, never toward closing it); the host closes mid-sweep → each leaf's verdict and its board move are one transaction, the sweep resumes on the next pass. Writers of the leaf: the owner (board), agents (`update_target`), Watchman (this sweep). The sweep re-reads the leaf's status in its transaction and does nothing if it is no longer `todo` (an agent or the owner moved it — they win).

Tests: `TestRelevance_ClosesOnlyWithCommitEvidence`, `TestRelevance_LeafMovedMeanwhileUntouched`, `TestRelevance_FailureLeavesLeafOpen`, `TestRelevance_UndoReopens`.

## 4. Driving the target to the end (D8)

After a merge (§1) or a session that finished without one (an umbrella task merged locally), Watchman looks at the armed target: if it has open, unblocked leaves (after §3) and no live armed session bound to it, it starts one with the first prompt `Work on group #<target>` through the existing handover start (`next session starting`, up to 3 tries, kept while the target's arming row lives). When no open leaf is left and the last merge landed in main, the target is done and Watchman journals `Target #N finished: <PRs>`; it is the only end-of-target notification the owner gets.

Limits: one live armed session per target at a time; at most 10 automatic session starts per target per day (a loop guard — past it, parked `the target keeps restarting`).

Tests: `TestDrive_StartsNextSessionAfterMerge`, `TestDrive_NoStartWhileASessionLives`, `TestDrive_DailyStartCapParks`, `TestDrive_TargetFinishedJournals`.

## 5. Restarting a stuck agent (D6)

At `StallMaxPings` without progress, instead of parking, Watchman ends the stuck session (the same path as Take back + end, its worktree kept) and starts a new session on the same target with a first prompt carrying the context: the target, the branch and worktree, the last 20 lines of the session's chat feed, and `The previous session stopped and did not continue after 3 pings; pick up from the branch's state.` The restart is recorded on `watchman_stalls` (`restarted_from`). A restarted session that stalls again parks as today (`StallReason`). Tests: `TestStall_RestartsOnceThenParks`, `TestStall_RestartKeepsWorktree`.

## Data

Migration `00214_watchman_autofinish.sql`: `watchman_items.kind` CHECK gains `merge` and `relevance` (table rebuild per CLAUDE.md, one `BEGIN IMMEDIATE` block, after `00212`'s pattern); `outcome` gains `merged`; new table `watchman_relevance`; `watchman_stalls.restarted_from`. Mirrored into `schema.sql`, `TestAllTablesExist`, the golden snapshot and the Swift test schema.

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
| `TestAskParkedBy` merge rows | `internal/watchman/asklimit_test.go` | changes: merge rows move to "answered by the merge step"; push/rebase rows stay parks |
| `TestPrePush_RefusesMainFromNestedScript` | `internal/watchmanact/githooks_test.go:93` | stays green (non-goal) |
| `TestWatchmanGuard_HookBypassesToMainDenied` | `cmd/workbench_watchman_guard_test.go:411` | stays green |
| devpack skill text tests | `internal/devpack/workbench_flow_skill_test.go`, `workbench_test.go`, `testdata/watchtower-workbench-v22.md` | change with the new skill text (pack v23, flow v14) |

**WATCHMAN-01 amendment** (owner approval: ask #1998 for the boundary; this spec's review for the wording): "every PR merge parks" becomes "every PR merge **the agent** runs parks; Watchman's merge step merges a PR of an armed session only after its own Approve, green CI by job conclusion and an unmoved head (§1)". The ask-text `main_ref` rows for a merge are answered, not parked (§2). New guard: `TestWATCHMAN01_MergeOnlyThroughGate` — no merge without Approve, with red/pending CI, with a moved head, for an unarmed session, or with a protected change.

## Skills and docs

- `watchtower-flow` (v14) and the core skill (v23): "a Watchman Approve counts for merging into a non-main branch" becomes "in a session handed to Watchman, do not merge the PR yourself: finish the session; Watchman merges after its Approve and green CI". Both the repo copies (`.claude/skills/…`) and the devpack copies.
- `docs/features/watchman.md`: new sections for §1–§5, v1 limits updated (the "Every `gh pr merge` the twin sees parks" bullet rewritten, the "merged into feature/x, PR #" line removed).
- `docs/features/README.md` summary line, `docs/inventory/watchman.md` WATCHMAN-01 + changelog entry.
- User guide page for Watchman (`docs/guide/`): what Watchman now does by itself and what it still leaves to the owner.
- Desktop: the morning journal shows `merge` (PR #, base, commit) and `relevance` (with **Undo**) items; the "Parked: merging to main is yours" copy and its Swift tests go.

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
