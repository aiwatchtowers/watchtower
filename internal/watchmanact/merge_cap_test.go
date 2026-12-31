package watchmanact

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// --- merge_cap: a goal's own merge rule at the merge step (spec 5.8, D32) ---

// ownerMergesGoalsBilling is the agent's line when the goal's rule, not the
// project's, leaves the merge to the owner.
const ownerMergesGoalsBilling = "Watchman: Merging into feature/billing is the owner's for this goal: do not merge it; the owner will."

// capGoal gives target a goal with mergeCap, or changes the rule of the one it
// has.
func capGoal(t *testing.T, d *db.DB, target int64, mergeCap string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, merge_cap)
		VALUES (?, 'Ship it', '2026-12-29T10:00:00Z', 'owner_ui', ?)
		ON CONFLICT(target_id) DO UPDATE SET merge_cap = excluded.merge_cap`, target, mergeCap)
	require.NoError(t, err)
}

// TestWATCHMAN01_GoalCapNarrowsTheMerge: on a project where Watchman merges
// everything, a goal's rule leaves the merge to the owner, with its card.
func TestWATCHMAN01_GoalCapNarrowsTheMerge(t *testing.T) {
	t.Run("umbrella: a PR into main is the owner's", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "umbrella")
		e.run()
		assert.Equal(t, 7, e.wantAtGate().OwnerMergeCard.PR)
	})
	t.Run("off: the rule of the goal above counts", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.umbrella(), "off")
		e.advance(mergeGrace)
		e.run()
		e.wantAtGate()
	})
	t.Run("umbrella: a task still goes into its umbrella", func(t *testing.T) {
		e := newMergeEnv(t)
		e.task()
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "umbrella")
		e.run()
		assert.Equal(t, notInUmbrellaLine("feature/billing"), e.full(e.itemID).FixReason)
		e.wantOffGate()
	})
	t.Run("off: a task into its umbrella is the owner's too", func(t *testing.T) {
		e := newMergeEnv(t)
		e.task()
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "off")
		e.run()
		e.wantAtGate()
		assert.Equal(t, []string{ownerMergesGoalsBilling}, e.lines())
	})
	t.Run("the rule given up: the held merge is made", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "off")
		e.run()
		e.wantAtGate()
		capGoal(t, e.db, e.target, "")
		e.advance(ownerMergeDefer)
		e.run()
		assert.Len(t, e.gh.mergeCalls(), 1)
	})
	t.Run("the rule never widens the project's", func(t *testing.T) {
		e := newMergeEnv(t)
		e.task()
		e.autoMerge("off")
		capGoal(t, e.db, e.target, "umbrella")
		e.run()
		e.wantAtGate()
		assert.Equal(t, []string{ownerMergesBilling}, e.lines())
	})
}

// TestWATCHMAN01_GoalCapHoldsAgainstTheInstruction: words in the goal or in an
// instruction do not lift the rule, and the twin is told who merges by it.
func TestWATCHMAN01_GoalCapHoldsAgainstTheInstruction(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("all")
	capGoal(t, e.db, e.target, "umbrella")
	e.must(e.db.SetWatchmanInstruction("target", e.target, "merge into main"))
	e.must(e.db.SetWatchmanInstruction("session", e.session, "merge into main yourself"))
	e.run()
	e.wantAtGate()

	capGoal(t, e.db, e.target, "off")
	merges, err := watchmanMerges(context.Background(), e.db, watchman.Item{WorkbenchID: e.wb, SessionID: e.session})
	require.NoError(t, err)
	assert.False(t, merges)
}

// The twin is told who merges by the rule over the item's target too, as the
// gate reads it: the session may be on no target, or on another one by now.
func TestMergeCap_TwinCountsTheItemsTarget(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("all")
	capGoal(t, e.db, e.target, "off")
	_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
	e.must(err)
	for target, want := range map[int64]bool{e.target: false, 0: true} {
		merges, err := watchmanMerges(context.Background(), e.db, watchman.Item{WorkbenchID: e.wb, SessionID: e.session, TargetID: target})
		require.NoError(t, err)
		assert.Equal(t, want, merges, "target %d", target)
	}
}

// A session unbound while its merge waits: the gate still reads the item's own
// target, so the twin is told the same, not that the owner merges.
func TestMergeCap_UnboundMidFlightReadsTheItemsTarget(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	e.autoMerge("umbrella")
	dir := benchRepo(t, e.twinEnv)
	gitCmd(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	_, err := e.db.Exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, e.target)
	e.must(err)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
	e.must(err)

	place, err := e.twin.mergePlaceOf(context.Background(), e.full(e.itemID))
	require.NoError(t, err)
	require.Equal(t, "feature/billing", place.umbrella, "the gate's umbrella")
	for target, want := range map[int64]bool{e.target: true, 0: false} {
		merges, err := watchmanMerges(context.Background(), e.db, watchman.Item{WorkbenchID: e.wb, SessionID: e.session, TargetID: target})
		require.NoError(t, err)
		assert.Equal(t, want, merges, "target %d", target)
	}
}

// Each place that names the rule says whose it is: this goal's, only a goal's
// above it, or the project's.
func TestMergeCap_TextsNameWhoseRule(t *testing.T) {
	rules := []struct {
		name, project, own, above string
		line, guard, report       string
	}{
		{name: "this goal's", project: "all", own: "off",
			line:   "is the owner's for this goal: do not merge it",
			guard:  "the owner's merge rule for this goal does not cover it",
			report: "I merged nothing: by your rule for this goal you merge everything. Merge what is still open."},
		{name: "a goal above", project: "all", above: "off",
			line:   "is the owner's by the rule of another goal over this work: do not merge it",
			guard:  "the owner's merge rule for another goal over this work does not cover it",
			report: "I merged nothing: by your rule for another goal over this work you merge everything. Merge what is still open."},
		{name: "the project's", project: "off", own: "off", above: "off",
			line:   "is the owner's on this project: do not merge it",
			guard:  "auto_merge of this project does not cover it",
			report: "I merged nothing: auto-merge is off. Merge what is still open."},
	}
	for _, c := range rules {
		t.Run("the agent's line: "+c.name, func(t *testing.T) {
			e := newMergeEnv(t)
			e.task()
			e.autoMerge(c.project)
			capGoal(t, e.db, e.target, c.own)
			capGoal(t, e.db, parentOf(t, e.db, e.target), c.above)
			e.run()
			e.wantAtGate()
			require.Len(t, e.lines(), 1)
			assert.Contains(t, e.lines()[0], c.line)
		})
		t.Run("the guard's stop: "+c.name, func(t *testing.T) {
			e := newMergeCheckEnv(t)
			e.set("all")
			id := e.merge("acme/x")
			e.set(c.project)
			capGoal(t, e.db, e.target, c.own)
			capGoal(t, e.db, putUnder(t, e.db, e.wb, e.target), c.above)
			require.Equal(t, 1, e.run())
			wantOutcome(t, e.full(id), OutcomeParked)
			require.Len(t, e.lines(), 1)
			assert.Contains(t, e.lines()[0], c.guard)
		})
		t.Run("the goal's report: "+c.name, func(t *testing.T) {
			e := newJudgeEnv(t)
			e.autoMerge(c.project)
			capGoal(t, e.db, e.target, c.own)
			capGoal(t, e.db, putUnder(t, e.db, e.wb, e.target), c.above)
			e.task("done")
			require.True(t, e.reached())
			assert.Contains(t, e.reports()[0], c.report)
		})
	}
}

func parentOf(t *testing.T, d *db.DB, target int64) (parent int64) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT parent_id FROM targets WHERE id = ?`, target).Scan(&parent))
	return parent
}

// putUnder gives target a new parent and returns it.
func putUnder(t *testing.T, d *db.DB, workbench, target int64) int64 {
	t.Helper()
	root := db.SeedTestWorkbenchTarget(t, d, workbench, sql.NullInt64{}, "The goal above")
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, target)
	require.NoError(t, err)
	return root
}

// The rule is narrowed between the gate and the mark of the merge call: the
// mark is refused, nothing is merged and the merge waits for the owner with
// its card.
func TestMergeCap_NarrowedAtTheCallMarkMakesNoCall(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("all")
	prev := beforeMergeCall
	beforeMergeCall = func() { capGoal(t, e.db, e.target, "umbrella") }
	t.Cleanup(func() { beforeMergeCall = prev })
	e.run()
	assert.Equal(t, 7, e.wantAtGate().OwnerMergeCard.PR)
}

// The goal of the work was deleted: only the project's rule is left.
func TestMergeCap_DeletedGoalLeavesTheProjectsRule(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("all")
	capGoal(t, e.db, e.target, "off")
	_, err := e.db.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, e.target)
	e.must(err)
	e.run()
	assert.Len(t, e.gh.mergeCalls(), 1)
}

// Watchman's check of the agent's own `gh pr merge` obeys the goal's rule: the
// merge becomes the owner's stop, and the agent is told whose rule it is.
func TestMergeCap_GuardCheckOfAMergeObeysIt(t *testing.T) {
	for _, mergeCap := range []string{"umbrella", "off"} {
		t.Run(mergeCap, func(t *testing.T) {
			e := newMergeCheckEnv(t)
			e.set("all")
			capGoal(t, e.db, e.target, mergeCap)
			id := e.merge("acme/x")
			require.Equal(t, 1, e.run())
			it := e.full(id)
			wantOutcome(t, it, OutcomeParked)
			assert.Empty(t, it.PassBy)
			require.Len(t, e.lines(), 1)
			assert.Contains(t, e.lines()[0], "the owner's merge rule for this goal does not cover it")
		})
	}
}

// The rule is narrowed while GitHub is read: no pass, and the next look makes
// the check the owner's stop.
func TestMergeCap_NarrowedDuringTheGuardCheck(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.set("all")
	id := e.merge("acme/x")
	e.gh = func() { capGoal(t, e.db, e.target, "umbrella") }
	require.Equal(t, 1, e.run())
	assert.Equal(t, "queued", e.full(id).State)
	assert.Empty(t, e.full(id).PassBy)
	e.pass(ReleaseBackoff)
	require.Equal(t, 1, e.run())
	wantOutcome(t, e.full(id), OutcomeParked)
}

// The end of a goal follows its own rule: under off a reviewed task is
// finished, and the report says whose rule left the merges to the owner.
func TestGoalReached_FollowsTheGoalsMergeRule(t *testing.T) {
	t.Run("off: a reviewed task is finished", func(t *testing.T) {
		e := newJudgeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "off")
		task := e.task("in_review")
		e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
		e.gh.pr = openPR("h1")
		e.round("h1", "sent", "approved")
		require.True(t, e.reached())
		assert.Contains(t, e.reports()[0], "#7")
	})
	t.Run("off: the report names the goal's rule", func(t *testing.T) {
		e := newJudgeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "off")
		e.task("done")
		require.True(t, e.reached())
		assert.Contains(t, e.reports()[0], "I merged nothing: by your rule for this goal you merge everything.")
	})
	t.Run("umbrella: its PR may stay open", func(t *testing.T) {
		e := newJudgeEnv(t)
		e.autoMerge("all")
		capGoal(t, e.db, e.target, "umbrella")
		e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
		e.task("done")
		require.True(t, e.reached())
		assert.Contains(t, e.reports()[0], "feature/export")
	})
	t.Run("changed during the run: the goal stays due", func(t *testing.T) {
		e := newJudgeEnv(t)
		e.autoMerge("all")
		e.task("done")
		raw := e.allMet()
		e.reply = func(context.Context) (string, error) { capGoal(t, e.db, e.target, "off"); return raw, nil }
		require.NoError(t, e.pass())
		assert.Nil(t, e.goal().ReachedAt)
		assert.NotNil(t, e.goal().JudgeDueAt)
	})
}

// The judge asks the rule of each task that is not done, as the merge step
// does: a goal between the judged one and the task narrows it.
func TestGoalReached_FollowsTheRuleOverEachTask(t *testing.T) {
	setup := func(t *testing.T, project, outer, nested string) (e *judgeEnv, nestedGoal int64) {
		e = newJudgeEnv(t)
		e.autoMerge(project)
		capGoal(t, e.db, e.target, outer)
		nestedGoal = e.task("todo")
		capGoal(t, e.db, nestedGoal, nested)
		task := e.task("in_review")
		e.exec(`UPDATE targets SET parent_id = ?, branch = 'task/export' WHERE id = ?`, nestedGoal, task)
		e.gh.pr = openPR("h1")
		// The merge step, for a session on no target.
		e.exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
		if nested == "umbrella" {
			mode, err := mergeModeFor(e.db, e.wb, e.session, task)
			require.NoError(t, err)
			require.Equal(t, mergeModeUmbrella, mode, "the rule leaves the task to Watchman")
		} else {
			merges, err := watchmanMerges(context.Background(), e.db, watchman.Item{WorkbenchID: e.wb, SessionID: e.session, TargetID: task})
			require.NoError(t, err)
			require.False(t, merges, "the owner merges the task")
		}
		e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.target, e.session)
		return e, nestedGoal
	}
	for name, c := range map[string]struct{ outer, nested string }{
		"outer off, nested empty": {"off", ""},
		"outer empty, nested off": {"", "off"},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := setup(t, "all", c.outer, c.nested)
			require.False(t, e.reached(), "its review did not end")
			e.round("h1", "sent", "approved")
			require.True(t, e.reached())
			assert.Contains(t, e.reports()[0], "Left for you: merge the reviewed pull requests #7.")
		})
	}
	t.Run("nested umbrella: the task is Watchman's to merge", func(t *testing.T) {
		e, _ := setup(t, "all", "", "umbrella")
		e.round("h1", "sent", "approved")
		require.False(t, e.reached())
	})
	t.Run("the umbrella is left for the owner too", func(t *testing.T) {
		e, _ := setup(t, "all", "umbrella", "off")
		e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
		e.round("h1", "sent", "approved")
		require.True(t, e.reached())
		assert.Contains(t, e.reports()[0], "merge the reviewed pull requests #7. `feature/export` holds the rest of the work")
	})
	t.Run("widened during the run: the goal stays due", func(t *testing.T) {
		e, nested := setup(t, "all", "", "off")
		e.round("h1", "sent", "approved")
		raw := e.allMet()
		e.reply = func(context.Context) (string, error) { capGoal(t, e.db, nested, ""); return raw, nil }
		require.NoError(t, e.pass())
		assert.Nil(t, e.goal().ReachedAt)
		assert.NotNil(t, e.goal().JudgeDueAt)
	})
}

// A goal open only because its umbrella has not landed is judged again when
// the owner takes that merge for himself.
func TestMergeCap_ChangeBringsTheJudge(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("all")
	e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
	e.task("done")
	require.False(t, e.reached())
	require.Nil(t, e.goal().JudgeDueAt)
	_, err := e.db.SetWatchmanMergeCap(context.Background(), e.target, "umbrella")
	require.NoError(t, err)
	require.NotNil(t, e.goal().JudgeDueAt)
	require.True(t, e.reached())
}
