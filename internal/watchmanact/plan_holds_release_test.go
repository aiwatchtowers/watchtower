package watchmanact

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmanblock"
)

// The owner's release of a task from its plan hold stands: no pass and no arm
// holds it again by the same line.

func (e *planEnv) hideBlocked() {
	e.t.Helper()
	def, err := e.db.GetBoardColumns(e.wb)
	e.must(err)
	def.Hidden = []string{"blocked"}
	_, err = e.db.ReplaceBoardColumns(e.wb, def)
	e.must(err)
}

func (e *planEnv) press(verb BlockVerb, id int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		_, err := pressTx(tx, e.db, verb, id, watchmanblock.Block{}, "", e.now())
		return err
	}))
}

// moveAs is a status written by actor through the shared writer.
func (e *planEnv) moveAs(actor string, id int64, status string) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.UpdateTargetStatusAsTx(tx, int(id), status, actor) }))
}

// restart is a daemon restart: the twin's memory is gone.
func (e *planEnv) restart() { e.twin = NewTwin(e.twin.d) }

// heldPair is two tasks, the second held on the first by the plan.
func heldPair(t *testing.T, hidden bool) (e *planEnv, first, second int64) {
	t.Helper()
	e = newPlanEnv(t)
	if hidden {
		e.hideBlocked()
	}
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	require.Equal(t, 1, e.pass())
	require.True(t, e.hold(ids[1]).ByPlan)
	return e, ids[0], ids[1]
}

var ownersReleases = map[string]func(e *planEnv, id int64){
	"a drag to To Do": func(e *planEnv, id int64) {
		if e.hold(id).Status == "todo" { // `blocked` is hidden: there and back
			e.setStatus(id, "in_progress")
		}
		e.setStatus(id, "todo")
	},
	"Unblock": func(e *planEnv, id int64) { e.press(BlockUnblock, id) },
	"go on":   func(e *planEnv, id int64) { e.press(BlockGoOn, id) },
}

func TestPlanHolds_TheOwnersReleaseStands(t *testing.T) {
	for name, release := range ownersReleases {
		for _, hidden := range []bool{false, true} {
			board := map[bool]string{false: "", true: ", blocked hidden"}[hidden]
			t.Run(name+board, func(t *testing.T) {
				e, first, second := heldPair(t, hidden)
				release(e, second)
				require.Equal(t, notHeld, e.hold(second))

				assert.Zero(t, e.pass())
				assert.Zero(t, e.holds(), "the arm's own call")
				e.checkBlocks()
				e.restart()
				assert.Zero(t, e.pass())
				assert.Equal(t, notHeld, e.hold(second))
				assert.Equal(t, []int64{first, second}, e.eligible())

				writePlan(t, e.benchFolder(), planText("none", "Tasks 1 and 3"))
				assert.Equal(t, 1, e.pass(), "its dependencies changed")
				assert.Equal(t, first, e.hold(second).On)
			})
		}
	}
}

func TestPlanHolds_TheOwnerBlocksItAgain(t *testing.T) {
	e, first, second := heldPair(t, false)
	e.press(BlockUnblock, second)
	e.setStatus(second, "blocked")
	assert.Zero(t, e.pass())
	assert.Equal(t, planHold{Status: "blocked"}, e.hold(second), "his own block is his")
	e.setStatus(second, "todo")
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(first), e.hold(second))
}

// TestPlanHolds_OnlyTheOwnersReleaseStands: an agent that moves the card, or a
// hold that ended by itself, is no word of the owner.
func TestPlanHolds_OnlyTheOwnersReleaseStands(t *testing.T) {
	e, first, second := heldPair(t, false)
	e.moveAs(db.ActorAgent, second, "todo")
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(first), e.hold(second))

	e.setStatus(first, "done")
	e.checkBlocks()
	require.Equal(t, notHeld, e.hold(second))
	e.setStatus(first, "todo") // reopened
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(first), e.hold(second))
}

// TestPlanHolds_AReleaseOutlivesTheWork: what an agent does with the released
// task afterwards does not bring the hold back.
func TestPlanHolds_AReleaseOutlivesTheWork(t *testing.T) {
	e, _, second := heldPair(t, false)
	e.setStatus(second, "todo")
	e.moveAs(db.ActorAgent, second, "blocked")
	e.moveAs(db.ActorAgent, second, "todo")
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(second))
}

// TestPlanHolds_AReleaseMeanwhileWins: the owner's release commits between the
// pass's read and its write.
func TestPlanHolds_AReleaseMeanwhileWins(t *testing.T) {
	e, first, second := heldPair(t, false)
	waits := e.readWaits()
	e.press(BlockUnblock, second)
	assert.Zero(t, e.write(waits, first, second))
	assert.Equal(t, notHeld, e.hold(second))
}

// TestPlanHolds_TheReleaseIsFromTheLineAsItIsNow: the line changed while it
// held the task on the same one; the release is from the new line.
func TestPlanHolds_TheReleaseIsFromTheLineAsItIsNow(t *testing.T) {
	e, first, second := heldPair(t, false)
	third := e.leaf("Part 3", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), third)
	writePlan(t, e.benchFolder(), planText("none", "Tasks 1 and 3", "none"))
	assert.Zero(t, e.pass(), "the same hold")
	require.Equal(t, heldOn(first), e.hold(second))
	e.setStatus(second, "todo")
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(second))
}
