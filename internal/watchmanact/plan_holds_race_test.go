package watchmanact

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func (e *planEnv) goal(target int64) {
	e.t.Helper()
	e.exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship it', ?, 'owner_ui')`, target, e.now().UTC().Format(time.RFC3339))
}

// readWaits is the first half of SetPlanHolds: what it read before its write.
func (e *planEnv) readWaits() planWaits {
	e.t.Helper()
	waits, err := readPlanWaits(context.Background(), e.db, e.target)
	e.must(err)
	return waits
}

func (e *planEnv) write(waits planWaits, ids ...int64) int {
	e.t.Helper()
	n, _, err := waits.write(e.db, e.now(), ids...)
	e.must(err)
	return n
}

// captureLog returns what the test logs from here on.
func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var out strings.Builder
	prev := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &out
}

// TestPlanHolds_DependsOnAll: "all tasks" is every task with a lower number.
func TestPlanHolds_DependsOnAll(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "all tasks", "Task 3"))
	ids := e.tasks(4)
	assert.Equal(t, 2, e.holds())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[2]))
	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[2]))
	e.setStatus(ids[1], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[2]))
	assert.Equal(t, heldOn(ids[2]), e.hold(ids[3]))
}

// TestPlanHolds_AnUnarmedOuterGoalStaysFree (WATCHMAN-04): the tasks of an
// armed goal inside an unarmed one may wait for the outer goal's tasks, but no
// hold is written on those.
func TestPlanHolds_AnUnarmedOuterGoalStaysFree(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "none", "Task 1"))
	e.disarmTarget()
	e.goal(e.target)
	inner := e.leaf("Inner goal", "todo")
	e.goal(inner)
	e.armTarget(inner)
	outer := e.tasks(2)
	third, fourth := e.leafUnder(inner, "Part 3", "todo"), e.leafUnder(inner, "Part 4", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), third)
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(4), fourth)

	e.must(SetPlanHoldsOver(context.Background(), e.db, []int64{third, fourth}))

	assert.Equal(t, []planHold{notHeld, notHeld}, []planHold{e.hold(outer[0]), e.hold(outer[1])})
	assert.Equal(t, []planHold{notHeld, heldOn(outer[0])}, []planHold{e.hold(third), e.hold(fourth)})
	e.setStatus(outer[0], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(fourth))
}

// TestPlanHolds_AnArmedSession: a session controls the task it is bound to, and
// with the goal every task under it; not a task beside its own.
func TestPlanHolds_AnArmedSession(t *testing.T) {
	arm := func(e *planEnv, target int64) {
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.newSession(target), ArmedAt: e.now(), ArmedBy: "cli"}))
	}
	for name, c := range map[string]struct {
		on   func(e *planEnv, ids []int64) int64
		want bool
	}{
		"on the goal":       {func(e *planEnv, _ []int64) int64 { return e.target }, true},
		"on another task":   {func(_ *planEnv, ids []int64) int64 { return ids[0] }, false},
		"above the goal":    {func(e *planEnv, _ []int64) int64 { return e.above() }, false},
		"no armed anywhere": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1"))
			e.disarmTarget()
			e.goal(e.target)
			ids := e.tasks(2)
			if c.on != nil {
				arm(e, c.on(e, ids))
			}
			e.holds()
			want := notHeld
			if c.want {
				want = heldOn(ids[0])
			}
			assert.Equal(t, want, e.hold(ids[1]))
		})
	}
}

// above puts a target over the armed one.
func (e *planEnv) above() int64 {
	e.t.Helper()
	id := e.leaf("Above", "todo")
	e.exec(`UPDATE targets SET parent_id = NULL WHERE id = ?`, id)
	e.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, id, e.target)
	return id
}

// TestPlanHolds_ATakenTaskGetsNoNewHold: a session has the task, or a start was
// claimed for it a moment ago.
func TestPlanHolds_ATakenTaskGetsNoNewHold(t *testing.T) {
	start := func(age time.Duration) func(e *planEnv, id int64) {
		return func(e *planEnv, id int64) {
			e.exec(`INSERT INTO watchman_starts (target_id, cause, started_at) VALUES (?, 'drive', ?)`, id, e.now().Add(-age).UTC().Format(time.RFC3339))
		}
	}
	for name, c := range map[string]struct {
		take func(e *planEnv, id int64)
		held bool
	}{
		"a live session":     {func(e *planEnv, id int64) { e.newSession(id) }, false},
		"a finished session": {func(e *planEnv, id int64) { e.finishSession(e.newSession(id)) }, true},
		"a start in flight":  {start(time.Minute), false},
		"an old start":       {start(db.WatchmanStartInFlight + time.Minute), true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1"))
			ids := e.tasks(2)
			waits := e.readWaits()
			c.take(e, ids[1]) // after the read, so the transaction has to see it
			e.write(waits, ids...)
			want := notHeld
			if c.held {
				want = heldOn(ids[0])
			}
			assert.Equal(t, want, e.hold(ids[1]))
		})
	}
}

// TestPlanHolds_AReversedDependency: the old hold lets go before the new one
// is judged, so the two never look like a circle.
func TestPlanHolds_AReversedDependency(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 2"))
	ids := e.tasks(3)
	assert.Equal(t, 2, e.holds())
	writePlan(t, e.benchFolder(), planText("Task 2", "Task 3", "none"))
	assert.Equal(t, 2, e.holds())
	assert.Equal(t, []planHold{heldOn(ids[1]), heldOn(ids[2]), notHeld}, []planHold{e.hold(ids[0]), e.hold(ids[1]), e.hold(ids[2])})
	assert.Equal(t, []int64{ids[2]}, e.eligible())
}

// TestPlanHolds_ADependencyReopenedMeanwhile: finished at the read, open again
// at the write.
func TestPlanHolds_ADependencyReopenedMeanwhile(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Tasks 1 and 2"))
	ids := e.tasks(3)
	e.holds()
	e.setStatus(ids[0], "done")
	e.setStatus(ids[1], "done")
	waits := e.readWaits()
	e.setStatus(ids[1], "in_progress")
	e.write(waits, ids[2])
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[2]))
}

// TestPlanHolds_ADependencyFinishedMeanwhile: open at the read, finished at the
// write.
func TestPlanHolds_ADependencyFinishedMeanwhile(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	waits := e.readWaits()
	e.setStatus(ids[0], "done")
	assert.Zero(t, e.write(waits, ids...))
	assert.Equal(t, notHeld, e.hold(ids[1]))
}

// TestPlanHolds_AfterATakeBackAHoldOnlyEnds: it does not move to the next task
// of the line, and no plan change moves it either.
func TestPlanHolds_AfterATakeBackAHoldOnlyEnds(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Tasks 1 and 2"))
	ids := e.tasks(3)
	e.holds()
	e.disarmTarget()
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 2"))
	assert.Zero(t, e.holds())
	assert.Equal(t, []planHold{notHeld, heldOn(ids[0])}, []planHold{e.hold(ids[1]), e.hold(ids[2])})
	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[2]))
}

// TestPlanHolds_AnUnreadablePlanIsLogged: the holds stay, and the line names
// the tasks, never the plan's path (FILES-01).
func TestPlanHolds_AnUnreadablePlanIsLogged(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	e.holds()
	require.NoError(t, os.Remove(filepath.Join(e.benchFolder(), planRel)))
	out := captureLog(t)
	assert.Zero(t, e.holds())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
	assert.Contains(t, out.String(), fmt.Sprintf("the plan of #%d, #%d cannot be read", ids[0], ids[1]))
	assert.NotContains(t, out.String(), planRel)
}

// TestPlanHolds_AReleaseMeanwhileWinsOverAnotherCopy (#4038): the owner's
// release commits between the pass's read and its write, and the pass read
// another copy of the plan than the one whose line he released the task from.
func TestPlanHolds_AReleaseMeanwhileWinsOverAnotherCopy(t *testing.T) {
	for name, release := range ownersReleases {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hidden %v", name, hidden), func(t *testing.T) {
				e, first, second := heldPair(t, hidden)
				third := e.leaf("Part 3", "todo")
				e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), third)
				e.sessionWithPlan(third, "none", "Task 3", "none") // nearer than the workbench's folder
				waits := e.readWaits()
				release(e, second)

				_, open, err := waits.write(e.db, e.now(), waits.order...)
				e.must(err)
				assert.Equal(t, notHeld, e.hold(second))
				assert.Contains(t, open, second, "nothing starts it on the word of that read")
				assert.Zero(t, e.pass())
				e.restart()
				assert.Zero(t, e.pass())
				assert.Equal(t, notHeld, e.hold(second))

				writePlan(t, e.benchFolder(), planText("none", "Tasks 1 and 3", "none"))
				assert.Equal(t, 1, e.pass(), "no copy has the released line any more")
				assert.Equal(t, heldOnAs(hidden, third), e.hold(second))
				assert.Equal(t, notHeld, e.hold(first))
			})
		}
	}
}

// heldOnAs is heldOn on a board whose `blocked` may be hidden.
func heldOnAs(hidden bool, id int64) planHold {
	h := heldOn(id)
	if hidden {
		h.Status = "todo"
	}
	return h
}

// TestPlanHolds_AReleaseOfAnothersBlockAfterTheRead (#4038) is from the line
// of the plan as it is after the release, not from the older one the pass read.
func TestPlanHolds_AReleaseOfAnothersBlockAfterTheRead(t *testing.T) {
	e, first, second := heldPair(t, false)
	waits := e.readWaits()
	writePlan(t, e.benchFolder(), planText("none", "Tasks 1 and 3"))
	e.agentBlocks(second, first, "Merge the parser", "It needs it")
	e.press(BlockUnblock, second)
	e.write(waits, waits.order...)
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(second))
}

// TestPlanHolds_AnOlderReadLeavesANewerHold (#4038): two processes hold the
// tasks, and the one that read the plan first writes last. Its line would be
// the one the owner releases, and the plan's own would hold the task again.
func TestPlanHolds_AnOlderReadLeavesANewerHold(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "none"))
	ids := e.tasks(3)
	older := e.readWaits()
	writePlan(t, e.benchFolder(), planText("none", "Task 3", "none"))
	require.Equal(t, 1, e.pass())
	assert.Zero(t, e.write(older, older.order...))
	assert.Equal(t, heldOn(ids[2]), e.hold(ids[1]))
	e.press(BlockUnblock, ids[1])
	assert.Zero(t, e.pass())
	assert.Equal(t, notHeld, e.hold(ids[1]))
}

// TestPlanHolds_AnIntentChangedAfterTheRead (#4038): the task names another
// plan task, or none, by the write, so the line that was read is not its own.
func TestPlanHolds_AnIntentChangedAfterTheRead(t *testing.T) {
	for name, c := range map[string]struct {
		intent string
		held   bool
	}{
		"another plan task":     {planIntent(3), false},
		"none":                  {"By hand", false},
		"the same in new words": {planIntent(2) + ", the parser", true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1", "none"))
			ids := e.tasks(2)
			waits := e.readWaits()
			e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, c.intent, ids[1])
			e.write(waits, waits.order...)
			want := notHeld
			if c.held {
				want = heldOn(ids[0])
			}
			assert.Equal(t, want, e.hold(ids[1]))
		})
	}
}

// TestPlanHolds_ATurnedRoundDependencyMeanwhile (#4038): an older read holds
// the first task on the second while the plan is turned round. That hold is
// not this look's to end, so the second one's wait looks like a circle: it is
// not judged, and nothing starts it before the first.
func TestPlanHolds_ATurnedRoundDependencyMeanwhile(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("Task 2", "none"))
	ids := e.tasks(2)
	older := e.readWaits()
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	newer := e.readWaits()
	require.Equal(t, 1, e.write(older, older.order...))
	require.Equal(t, heldOn(ids[1]), e.hold(ids[0]))

	_, open, err := newer.write(e.db, e.now(), newer.order...)
	e.must(err)
	assert.Contains(t, open, ids[1])

	assert.Equal(t, 1, e.pass(), "the next look turns it round")
	assert.Equal(t, []planHold{notHeld, heldOn(ids[0])}, []planHold{e.hold(ids[0]), e.hold(ids[1])})
}

// TestPlanHolds_AnOlderBatchLeavesANewerHold (#4038): the older read has a hold
// to write before it comes to the task that a newer one holds, so its write
// transaction opens.
func TestPlanHolds_AnOlderBatchLeavesANewerHold(t *testing.T) {
	stored := func(e *planEnv, id int64) (s string) {
		e.must(e.db.QueryRow(`SELECT COALESCE(blocked_on, 0) || '|' || blocked_by_plan || '|' || blocked_plan_line || '|' || blocked_step FROM targets WHERE id = ?`, id).Scan(&s))
		return s
	}
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("Task 3", "Task 3", "none", "none"))
	ids := e.tasks(4)
	older := e.readWaits()
	writePlan(t, e.benchFolder(), planText("Task 3", "Task 4", "none", "none"))
	require.Equal(t, 1, e.write(e.readWaits(), ids[1]))
	held := stored(e, ids[1])
	due, _, err := e.db.PlanHoldsDue(context.Background(), []db.PlanTask{older.by[ids[0]], older.by[ids[1]]}, e.now())
	e.must(err)
	require.True(t, due, "the transaction opens")

	n, open, err := older.write(e.db, e.now(), older.order...)
	e.must(err)
	assert.Equal(t, held, stored(e, ids[1]))
	assert.Zero(t, n, "the whole look is put off")
	assert.ElementsMatch(t, older.order, open)
	assert.Equal(t, notHeld, e.hold(ids[0]), "the older read writes no hold beside the newer one")

	e.pass()
	assert.Equal(t, held, stored(e, ids[1]))
	assert.Equal(t, heldOn(ids[2]), e.hold(ids[0]))
}
