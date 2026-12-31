package watchmanact

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lanes under one root work in checkouts of their own, each with its copy of
// the plan, and the copies differ.

// lane is a group with a session in a checkout whose plan has deps.
func (e *planEnv) lane(name string, deps ...string) (group, session int64) {
	e.t.Helper()
	group = e.leaf(name, "todo")
	return group, e.sessionWithPlan(group, deps...)
}

func (e *planEnv) sessionWithPlan(target int64, deps ...string) int64 {
	e.t.Helper()
	dir := e.t.TempDir()
	writePlan(e.t, dir, planText(deps...))
	id := e.newSession(target)
	e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, dir, id)
	return id
}

func (e *planEnv) taskUnder(group int64, n int) int64 {
	e.t.Helper()
	id := e.leafUnder(group, "Part", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(n), id)
	return id
}

// besideTheTasks binds the group's session to a neighbour of its tasks, so that
// the tasks are free and the session is still their lane's.
func (e *planEnv) besideTheTasks(group, session int64) {
	e.t.Helper()
	e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.leafUnder(group, "Notes", "in_progress"), session)
}

// TestPlanHolds_AnotherLanesCopySetsNoHold and undoes no release: it neither
// starts nor stops to count when that lane starts and finishes.
func TestPlanHolds_AnotherLanesCopySetsNoHold(t *testing.T) {
	e := newPlanEnv(t)
	x, xs := e.lane("Lane X", "none", "Task 1", "none")
	e.besideTheTasks(x, xs)
	first, second, third := e.taskUnder(x, 1), e.taskUnder(x, 2), e.taskUnder(x, 3)
	require.Equal(t, 1, e.pass())
	require.Equal(t, heldOn(first), e.hold(second))
	e.press(BlockUnblock, second)

	_, ys := e.lane("Lane Y", "none", "Tasks 1 and 3", "Task 1")
	assert.Zero(t, e.pass())
	assert.Equal(t, []planHold{notHeld, notHeld}, []planHold{e.hold(second), e.hold(third)})
	e.finishSession(ys)
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(second))
}

// TestPlanHolds_AnotherLanesOlderCopyFreesNothing: it lacks the line.
func TestPlanHolds_AnotherLanesOlderCopyFreesNothing(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "there before the hold", false: "come after it"}[before], func(t *testing.T) {
			e := newPlanEnv(t)
			x, xs := e.lane("Lane X", "none", "Task 1")
			e.besideTheTasks(x, xs)
			first, second := e.taskUnder(x, 1), e.taskUnder(x, 2)
			if !before {
				require.Equal(t, 1, e.pass())
			}
			e.lane("Lane Y", "none", "none")
			e.pass()
			assert.Equal(t, heldOn(first), e.hold(second))
			e.checkBlocks()
			assert.Equal(t, heldOn(first), e.hold(second))
		})
	}
}

// TestPlanHolds_AReleaseStandsWhileACopyHasItsLine: the lanes are equally near
// to the task, and the newest one's copy counts, except against the owner.
func TestPlanHolds_AReleaseStandsWhileACopyHasItsLine(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "none"))
	ids := e.tasks(3)
	require.Equal(t, 1, e.pass())
	e.press(BlockUnblock, ids[1])
	_, ys := e.lane("Lane Y", "none", "Tasks 1 and 3", "none")
	assert.Zero(t, e.pass(), "the workbench's own copy did not change")
	assert.Equal(t, notHeld, e.hold(ids[1]))
	e.finishSession(ys)
	assert.Zero(t, e.pass())

	writePlan(t, e.benchFolder(), planText("none", "Task 3", "none"))
	assert.Equal(t, 1, e.pass(), "no copy has the line any more")
	assert.Equal(t, heldOn(ids[2]), e.hold(ids[1]))
}

// TestPlanHolds_AReleaseStandsAgainstANearerCopy: the copy that has the released
// line is farther from the task than the one of a session that came later.
func TestPlanHolds_AReleaseStandsAgainstANearerCopy(t *testing.T) {
	const line, other = "Task 1", "Tasks 1 and 3"
	t.Run("the workbench's, then a neighbour's", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", line, "none"))
		x := e.leaf("Lane X", "todo")
		first, second, third := e.taskUnder(x, 1), e.taskUnder(x, 2), e.taskUnder(x, 3)
		require.Equal(t, 1, e.pass())
		require.Equal(t, heldOn(first), e.hold(second))
		e.press(BlockUnblock, second)

		e.sessionWithPlan(third, "none", other, "none")
		assert.Zero(t, e.pass())
		assert.Zero(t, e.holds(), "the arm's own call")
		assert.Equal(t, notHeld, e.hold(second))

		writePlan(t, e.benchFolder(), planText("none", "Task 3", "none"))
		assert.Equal(t, 1, e.pass(), "no copy has the line any more")
		assert.Equal(t, heldOn(first), e.hold(second), "by the nearest copy")
	})
	t.Run("a neighbour's, then the group's", func(t *testing.T) {
		e := newPlanEnv(t)
		x := e.leaf("Lane X", "todo")
		first, second, third := e.taskUnder(x, 1), e.taskUnder(x, 2), e.taskUnder(x, 3)
		e.disarmTarget()
		e.armTarget(x) // a session on the goal itself takes none of its tasks
		beside := e.sessionWithPlan(third, "none", line, "none")
		require.Equal(t, 1, e.pass())
		require.Equal(t, heldOn(first), e.hold(second))
		e.press(BlockUnblock, second)

		e.sessionWithPlan(x, "none", other, "none")
		assert.Zero(t, e.pass())
		assert.Equal(t, notHeld, e.hold(second))

		e.finishSession(beside)
		assert.Equal(t, 1, e.pass(), "no copy has the line any more")
		assert.Equal(t, heldOn(first), e.hold(second))
	})
}

// TestPlanHolds_ACircleIsOfTheCopiesThatCount: each task of a circle is read in
// the copy that counts for it, one that a session works on too.
func TestPlanHolds_ACircleIsOfTheCopiesThatCount(t *testing.T) {
	for name, c := range map[string]struct {
		x, y []string // the lanes' copies: Task 1 is in X, Task 2 in Y
		held bool     // Task 1 waits for Task 2
	}{
		"only in a copy that does not count": {[]string{"Task 2", "Task 1"}, []string{"Task 2", "none"}, true},
		"the same by all":                    {[]string{"Task 2", "all"}, []string{"Task 2", "none"}, true},
		"of two copies":                      {[]string{"Task 2", "none"}, []string{"none", "Task 1"}, false},
		"of two copies by all":               {[]string{"Task 2", "none"}, []string{"none", "all"}, false},
	} {
		for _, working := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/working %v", name, working), func(t *testing.T) {
				e := newPlanEnv(t)
				x, xs := e.lane("Lane X", c.x...)
				e.besideTheTasks(x, xs)
				y, ys := e.lane("Lane Y", c.y...)
				e.besideTheTasks(y, ys)
				first, second := e.taskUnder(x, 1), e.taskUnder(y, 2)
				if working {
					e.setStatus(second, "in_progress")
				}
				e.pass()
				want := notHeld
				if c.held {
					want = heldOn(second)
				}
				assert.Equal(t, want, e.hold(first))
				assert.False(t, e.hold(second).ByPlan)
				assert.Zero(t, e.pass(), "it stays so")
			})
		}
	}
}

// TestPlanHolds_AFinishedTaskClosesNoCircle: Task 1 waits for Task 3 and that
// for Task 2 in lane X's copy, Task 2 for Task 1 in lane Y's.
func TestPlanHolds_AFinishedTaskClosesNoCircle(t *testing.T) {
	for _, status := range []string{"done", "dismissed"} {
		t.Run(status, func(t *testing.T) {
			e := newPlanEnv(t)
			x, xs := e.lane("Lane X", "Task 3", "none", "Task 2")
			e.besideTheTasks(x, xs)
			y, ys := e.lane("Lane Y", "none", "Task 1", "none")
			e.besideTheTasks(y, ys)
			first, second, third := e.taskUnder(x, 1), e.taskUnder(y, 2), e.taskUnder(x, 3)
			e.pass()
			for _, id := range []int64{first, second, third} {
				require.Equal(t, notHeld, e.hold(id), "all three are open: a circle")
			}

			e.setStatus(second, status)
			e.pass()
			assert.Equal(t, heldOn(third), e.hold(first))
			assert.Equal(t, notHeld, e.hold(third), "what it waits for is finished")
			assert.Zero(t, e.pass(), "it stays so")

			e.setStatus(third, "done")
			e.pass()
			assert.Equal(t, notHeld, e.hold(first))
		})
	}
}

// TestHoldPlanTasks_ATaskNotUnderControlIsNotChecked: it got no hold only
// because it was not Watchman's; it is handed over before the drive looks.
func TestHoldPlanTasks_ATaskNotUnderControlIsNotChecked(t *testing.T) {
	t.Run("nothing to write", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", "Task 1"))
		e.disarmTarget()
		ids := e.tasks(2)
		e.armTarget(ids[0])
		checked := e.twin.HoldPlanTasks(context.Background())
		require.Equal(t, notHeld, e.hold(ids[1]))
		e.armTarget(ids[1])
		e.twin.Drive(context.Background(), checked)
		e.wantLeafStarts(ids[0])
	})
	t.Run("its hold ended", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", "none", "Tasks 1 and 2"))
		ids := e.tasks(3)
		require.Equal(t, 1, e.pass())
		e.disarmTarget()
		e.setStatus(ids[0], "done")
		e.armTarget(ids[1])
		checked := e.twin.HoldPlanTasks(context.Background())
		require.Equal(t, notHeld, e.hold(ids[2]))
		e.armTarget(ids[2])
		e.twin.Drive(context.Background(), checked)
		e.wantLeafStarts(ids[1])
	})
}

// TestHoldPlanTasks_ATakenTaskIsNotChecked:the pass set no hold because a
// session had the task; it ends before the drive looks.
func TestHoldPlanTasks_ATakenTaskIsNotChecked(t *testing.T) {
	for name, others := range map[string]int{"no other hold to write": 0, "another hold written": 1} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 1"))
			first := e.tasks(1)[0]
			e.setStatus(first, "in_progress")
			group := e.leaf("Group", "todo")
			second := e.taskUnder(group, 2)
			for range others {
				e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), e.leaf("Part 3", "todo"))
			}
			s := e.newSession(group)
			checked := e.twin.HoldPlanTasks(context.Background())
			require.Equal(t, notHeld, e.hold(second))
			e.finishSession(s)
			e.twin.Drive(context.Background(), checked)
			assert.Empty(t, e.starts())
			e.drive()
			assert.Empty(t, e.starts())
			assert.Equal(t, heldOn(first), e.hold(second))
		})
	}
}
