package watchmanact

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// pass is the daemon's pass over the holds, as HoldPlanTasks runs it, with its
// error.
func (e *planEnv) pass() int {
	e.t.Helper()
	_, n, err := e.twin.holdPlanTasks(context.Background())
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
	line := fmt.Sprintf("the plan of #%d, #%d cannot be read", ids[0], ids[1])
	assert.Zero(t, e.pass())
	assert.Zero(t, e.pass())
	assert.Equal(t, 1, strings.Count(out.String(), line), out.String())
	assert.Equal(t, []planHold{notHeld, notHeld}, []planHold{e.hold(ids[0]), e.hold(ids[1])})

	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	assert.Equal(t, 1, e.pass())
	require.NoError(t, os.Remove(filepath.Join(e.benchFolder(), planRel)))
	assert.Zero(t, e.pass())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
	assert.Equal(t, 2, strings.Count(out.String(), line), out.String())
	assert.NotContains(t, out.String(), planRel, "FILES-01: ids only")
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

// TestHoldPlanTasks_AChangedIntentOfAHeldTaskAlone: no other task is free, so
// the held one is itself the reason to look.
func TestHoldPlanTasks_AChangedIntentOfAHeldTaskAlone(t *testing.T) {
	for name, intent := range map[string]string{
		"another plan task": planIntent(3),
		"no plan task":      "Write the notes",
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1", "none"))
			ids := e.tasks(2)
			require.Equal(t, 1, e.pass())
			e.setStatus(ids[0], "in_progress")
			e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, intent, ids[1])
			assert.Zero(t, e.pass())
			assert.Equal(t, notHeld, e.hold(ids[1]))
		})
	}
}

// TestHoldPlanTasks_AnArmedLeaf: the armed target is a task of the plan itself;
// it waits for its neighbours, which stay as they are (WATCHMAN-04).
func TestHoldPlanTasks_AnArmedLeaf(t *testing.T) {
	for name, set := range map[string]func(e *planEnv, leaf int64){
		"the pass": func(e *planEnv, _ int64) { e.pass() },
		"the arm": func(e *planEnv, leaf int64) {
			_, err := SetPlanHolds(context.Background(), e.db, leaf)
			e.must(err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 1"))
			e.disarmTarget()
			ids := e.tasks(3)
			e.armTarget(ids[1])
			set(e, ids[1])
			assert.Equal(t, []planHold{notHeld, heldOn(ids[0]), notHeld}, []planHold{e.hold(ids[0]), e.hold(ids[1]), e.hold(ids[2])})
			e.drive()
			assert.Empty(t, e.starts())
			e.setStatus(ids[0], "done")
			e.checkBlocks()
			e.drive()
			e.wantLeafStarts(ids[1])
		})
	}
}

// TestHoldPlanTasks_UnderAnArmedSession: the hand-over died after its commit,
// and no target is armed: the pass sets the holds, the drive starts nothing.
func TestHoldPlanTasks_UnderAnArmedSession(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	e.disarmTarget()
	e.goal(e.target)
	ids := e.tasks(2)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.newSession(e.target), ArmedAt: e.now(), ArmedBy: "cli"}))
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
	e.drive()
	assert.Empty(t, e.starts())
}

// TestHoldPlanTasks_ASessionOnTheGroup works every task of it, so none gets a
// new hold while it lives.
func TestHoldPlanTasks_ASessionOnTheGroup(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	group := e.leaf("Group", "todo")
	first, second := e.leafUnder(group, "Part 1", "todo"), e.leafUnder(group, "Part 2", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(1), first)
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(2), second)
	s := e.newSession(group)
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(second))
	e.finishSession(s)
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(first), e.hold(second))
}

// TestHoldPlanTasks_AFailedWriteStartsNoneOfThem: the holds cannot be stored;
// the drive passes the plan's tasks over and starts the one that names none.
func TestHoldPlanTasks_AFailedWriteStartsNoneOfThem(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("Task 2", "none"))
	ids := e.tasks(2)
	other := e.leaf("Not of the plan", "todo")
	e.exec(`CREATE TRIGGER no_holds BEFORE UPDATE OF blocked_by_plan ON targets WHEN NEW.blocked_by_plan = 1 BEGIN SELECT RAISE(ABORT, 'no holds'); END`)
	out := captureLog(t)
	e.drive()
	e.wantLeafStarts(other)
	assert.Contains(t, out.String(), "no holds")

	e.exec(`DROP TRIGGER no_holds`)
	e.finishSession(e.newestSession())
	e.setStatus(other, "done")
	e.drive()
	e.wantLeafStarts(other, ids[1])
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[0]))
}

// TestHoldPlanTasks_AnIntentChangedAfterThePass: the drive starts a task only
// by the intent the pass judged.
func TestHoldPlanTasks_AnIntentChangedAfterThePass(t *testing.T) {
	for name, before := range map[string]string{"another plan task": planIntent(2), "no plan task": "Write the notes"} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "none", "Task 1"))
			first := e.tasks(1)[0]
			e.setStatus(first, "in_progress")
			late := e.leaf("Late", "todo")
			e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, before, late)
			checked := e.twin.HoldPlanTasks(context.Background())
			e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), late)
			e.twin.Drive(context.Background(), checked)
			assert.Empty(t, e.starts())
			e.drive()
			assert.Empty(t, e.starts())
			assert.Equal(t, heldOn(first), e.hold(late))
		})
	}
}

// TestHoldPlanTasks_LinesThatNameNothingAreLogged: a task that starts early
// leaves a trace, once.
func TestHoldPlanTasks_LinesThatNameNothingAreLogged(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "the storage part"))
	ids := e.tasks(3)
	out := captureLog(t)
	assert.Zero(t, e.pass())
	assert.Zero(t, e.pass())
	assert.Equal(t, 1, strings.Count(out.String(), "is not understood"), out.String())
	assert.Equal(t, 1, strings.Count(out.String(), "has no Task 3"), out.String())
	assert.Contains(t, out.String(), fmt.Sprintf("what Task 2 (#%d)", ids[1]))
	assert.Contains(t, out.String(), fmt.Sprintf("the plan of #%d has no Task 3", ids[2]))
	assert.NotContains(t, out.String(), fmt.Sprintf("#%d", ids[0]))
	// FILES-01: neither the plan's text nor its path.
	assert.NotContains(t, out.String(), "the storage part")
	assert.NotContains(t, out.String(), planRel)
	assert.Equal(t, ids, e.eligible())
}

// drive is the daemon's step: the holds, then the drive on what they checked.
func (e *planEnv) drive() {
	ctx := context.Background()
	e.twin.Drive(ctx, e.twin.HoldPlanTasks(ctx))
}
