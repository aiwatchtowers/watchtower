package watchmanact

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pass is the daemon's pass over the holds, as HoldPlanTasks runs it, with its
// error.
func (e *planEnv) pass() int {
	e.t.Helper()
	n, err := e.twin.holdPlanTasks(context.Background())
	e.must(err)
	return n
}

// TestHoldPlanTasks_BeforeTheDrive: the maker of the tasks died before it set
// the holds; the pass sets them, and the drive takes the free task alone.
func TestHoldPlanTasks_BeforeTheDrive(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("Task 2", "none"))
	ids := e.tasks(2)
	assert.Equal(t, ids, e.eligible())

	e.twin.HoldPlanTasks(context.Background())
	e.drive()
	e.drive()
	e.wantLeafStarts(ids[1])
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[0]))
}

// TestHoldPlanTasks_AgainChangesNothing: a pass cut anywhere is repeated by the
// next one; over the same work that writes nothing.
func TestHoldPlanTasks_AgainChangesNothing(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 2", "all"))
	ids := e.tasks(4)
	rows := func() (out []string) {
		for _, id := range ids {
			var row string
			e.must(e.db.QueryRow(`SELECT status || '|' || blocked_who || '|' || COALESCE(blocked_on, 0) || '|' || blocked_step || '|' || COALESCE(blocked_at, '') || '|' ||
				blocked_by_plan || '|' || updated_at FROM targets WHERE id = ?`, id).Scan(&row))
			out = append(out, row)
		}
		return out
	}
	assert.Equal(t, 3, e.pass())
	want := rows()
	e.advance(1)
	e.must(e.db.SetReadOnly()) // a write transaction is refused from here on
	assert.Zero(t, e.pass())
	assert.Zero(t, e.holds())
	assert.Equal(t, want, rows())
}

// TestHoldPlanTasks_ReadsNoPlanWithoutAFreeTask: a plan that cannot be read
// is logged when it is looked for, so no line means no look.
func TestHoldPlanTasks_ReadsNoPlanWithoutAFreeTask(t *testing.T) {
	for name, change := range map[string]func(e *planEnv, ids []int64){
		"taken and finished": func(e *planEnv, ids []int64) { e.setStatus(ids[0], "in_progress"); e.setStatus(ids[1], "done") },
		"no plan named":      func(e *planEnv, _ []int64) { e.exec(`UPDATE targets SET intent = ''`) },
		"not armed":          func(e *planEnv, _ []int64) { e.disarmTarget() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			change(e, e.tasks(2))
			out := captureLog(t)
			assert.Zero(t, e.pass())
			assert.Empty(t, out.String())
		})
	}
}

// TestHoldPlanTasks_UnreadablePlan: nothing changes, the line comes once, and
// again when the plan came back and went.
func TestHoldPlanTasks_UnreadablePlan(t *testing.T) {
	e := newPlanEnv(t)
	ids := e.tasks(2)
	out := captureLog(t)
	assert.Zero(t, e.pass())
	assert.Zero(t, e.pass())
	assert.Equal(t, 1, strings.Count(out.String(), planRel), out.String())
	assert.Equal(t, []planHold{notHeld, notHeld}, []planHold{e.hold(ids[0]), e.hold(ids[1])})

	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	assert.Equal(t, 1, e.pass())
	require.NoError(t, os.Remove(filepath.Join(e.benchFolder(), planRel)))
	assert.Zero(t, e.pass())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
	assert.Equal(t, 2, strings.Count(out.String(), planRel), out.String())
}

// TestHoldPlanTasks_AChangedIntent: update_target gave the task a plan task, or
// another one.
func TestHoldPlanTasks_AChangedIntent(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Task 1", "Task 2"))
	ids := e.tasks(2)
	late := e.leaf("Late", "todo")
	assert.Zero(t, e.pass())
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), late)
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(ids[0]), e.hold(late))
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(4), late)
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(ids[1]), e.hold(late))
}
