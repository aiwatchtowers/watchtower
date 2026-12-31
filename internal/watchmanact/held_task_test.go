package watchmanact

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// holdTask stores the owner's step on task id, on a board where `blocked` is
// turned off: the task keeps its status (#1397).
func (e *twinEnv) holdTask(id int64) {
	e.t.Helper()
	at := time.Now()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return e.db.SetTargetBlockTx(tx, id, &db.TargetBlock{Who: "owner", Step: "Sign in to the test account", Why: "The page needs a login", At: &at})
	}))
}

func (e *twinEnv) hideBlocked() {
	e.t.Helper()
	def, err := e.db.GetBoardColumns(e.wb)
	e.must(err)
	def.Hidden = []string{"blocked"}
	_, err = e.db.ReplaceBoardColumns(e.wb, def)
	e.must(err)
}

// TestHeldTask_EveryReader is the readers that act on a task; the queries are
// in internal/db (same name). Every case has a neighbour in the same status
// without a step, which behaves as before.
func TestHeldTask_EveryReader(t *testing.T) {
	t.Run("the close after a merge", func(t *testing.T) {
		for _, status := range []string{"in_progress", "in_review"} {
			e := newMergeEnv(t)
			e.hideBlocked()
			_, mine, other := e.umbrellaSession()
			for _, id := range []int64{mine, other} {
				_, err := e.db.Exec(`UPDATE targets SET status = ?, branch = 'feature/x' WHERE id = ?`, status, id)
				e.must(err)
			}
			e.holdTask(mine)
			e.run()
			// A held task of the session is not one the merge closes, so it
			// also keeps the umbrella out of main.
			wantOutcome(t, e.item(e.itemID), OutcomeDeferredToEnd)
			e.wantNoMerge()
			assert.Equal(t, status, e.targetStatus(mine), "held")
			assert.Equal(t, "done", e.targetStatus(other), "the neighbour is closed")
		}
	})
	t.Run("an umbrella into main", func(t *testing.T) {
		e := newMergeEnv(t)
		e.hideBlocked()
		_, mine, other := e.umbrellaSession()
		_, err := e.db.Exec(`UPDATE targets SET status = 'in_progress', branch = 'feature/x' WHERE id = ?`, other)
		e.must(err)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeMerged)
		assert.Equal(t, "done", e.targetStatus(mine))
		assert.Equal(t, "done", e.targetStatus(other))
	})
	t.Run("the merge gate judges it like the others", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "the export was removed", Commits: []string{"abc1234"}}, nil)
		m.hideBlocked()
		_, err := m.db.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, m.target)
		m.must(err)
		m.holdTask(m.target)
		m.judged(t)
		wantOutcome(t, m.item(m.itemID), OutcomeParked)
		assert.Equal(t, 1, m.calls)
		assert.Equal(t, "in_progress", m.targetStatus(m.target))
	})
	t.Run("the start check", func(t *testing.T) {
		e := newRelEnv(t)
		e.hideBlocked()
		held, neighbour := e.startedLeaf("Add the login"), e.startedLeaf("Add the export")
		e.holdTask(held)
		e.pass()
		e.wantUntouched(held, "in_progress")
		assert.Equal(t, "done", e.status(neighbour))
		assert.Equal(t, 1, e.calls(), "the held one is not judged")
	})
	t.Run("a step stored between the check and the close", func(t *testing.T) {
		e := newRelEnv(t)
		e.hideBlocked()
		leaf := e.startedLeaf("Add the export")
		e.onRelevance = func(watchman.RelevanceInput) { e.holdTask(leaf) }
		e.pass()
		require.Equal(t, 1, e.calls())
		e.wantUntouched(leaf, "in_progress")
		assert.Empty(t, e.lineTexts(), "no line when nothing closed")
	})
	t.Run("the sweep", func(t *testing.T) {
		e := newRelEnv(t)
		e.hideBlocked()
		held, neighbour := e.leaf("Add the login", ""), e.leaf("Add the export", "")
		e.holdTask(held)
		e.sweep()
		e.wantUntouched(held, "todo")
		assert.Equal(t, "done", e.status(neighbour))
	})
	t.Run("the goal", func(t *testing.T) {
		e := newJudgeEnv(t)
		e.hideBlocked()
		task := e.task("in_review")
		e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
		e.gh.pr = openPR("h1")
		e.round("h1", "sent", "approved")
		e.holdTask(task)
		assert.False(t, e.reached(), "held when the plan is read")

		// Held while the judge works: the goal's own transaction sees it.
		e.exec(`UPDATE targets SET blocked_who = '', blocked_step = '' WHERE id = ?`, task)
		raw := e.allMet()
		e.reply = func(context.Context) (string, error) { e.holdTask(task); return raw, nil }
		assert.False(t, e.reached())

		e.reply = nil
		e.exec(`UPDATE targets SET blocked_who = '', blocked_step = '' WHERE id = ?`, task)
		assert.True(t, e.reached(), "the same task without a step")
	})
	t.Run("what to start next", func(t *testing.T) {
		e := newDriveEnv(t)
		e.hideBlocked()
		held := e.leaf("a", "todo")
		e.holdTask(held)
		e.drive()
		e.wantStarts()
		assert.Empty(t, e.finishedEntries(), "a held task keeps the target open")
		free := e.leaf("b", "todo")
		e.drive()
		e.wantLeafStarts(free)
	})
}
