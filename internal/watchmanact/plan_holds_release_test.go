package watchmanact

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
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

// TestPlanHolds_TheOwnerBlocksItAgain and takes it out again: his last word is
// that the task is free, so the line he released it from stays without effect.
func TestPlanHolds_TheOwnerBlocksItAgain(t *testing.T) {
	e, _, second := heldPair(t, false)
	e.press(BlockUnblock, second)
	e.setStatus(second, "blocked")
	assert.Zero(t, e.pass())
	assert.Equal(t, planHold{Status: "blocked"}, e.hold(second), "his own block is his")
	e.setStatus(second, "todo")
	e.staysFreeUntilTheLineChanges(second)
}

// staysFreeUntilTheLineChanges: the plan of heldPair does not hold its second
// task; a new line of it does.
func (e *planEnv) staysFreeUntilTheLineChanges(second int64) {
	e.t.Helper()
	require.Equal(e.t, notHeld, e.hold(second))
	assert.Zero(e.t, e.pass())
	assert.Zero(e.t, e.holds(), "the arm's own call")
	e.restart()
	assert.Zero(e.t, e.pass())
	assert.Equal(e.t, notHeld, e.hold(second))
	writePlan(e.t, e.benchFolder(), planText("none", "Tasks 1 and 3"))
	assert.Equal(e.t, 1, e.pass(), "its dependencies changed")
	assert.True(e.t, e.hold(second).ByPlan)
}

// agentBlocks is update_target with a blocked step on another task.
func (e *planEnv) agentBlocks(id, on int64, step, why string) {
	e.t.Helper()
	send := map[string]any{"target_id": id, "reason": "r",
		"blocked": map[string]any{"who": "task", "target_id": on, "step": step, "why": why}}
	board, err := e.db.GetBoardColumns(e.wb)
	e.must(err)
	if !board.IsHidden("blocked") {
		send["status"] = "blocked"
	}
	args, err := json.Marshal(send)
	e.must(err)
	e.call(tools.WorkbenchDeps{}, tools.WorkbenchSurface, "update_target", string(args))
}

// TestPlanHolds_TheOwnersReleaseOfAnothersBlockStands: whoever wrote the block
// that the owner takes away, the plan does not put its own in that place.
func TestPlanHolds_TheOwnersReleaseOfAnothersBlockStands(t *testing.T) {
	for writer, block := range map[string]func(e *planEnv, first, second int64){
		"an agent, word for word the plan's": func(e *planEnv, first, second int64) {
			var step, why string
			e.must(e.db.QueryRow(`SELECT blocked_step, blocked_why FROM targets WHERE id = ?`, second).Scan(&step, &why))
			e.agentBlocks(second, first, step, why)
		},
		"an agent, another step":     func(e *planEnv, first, second int64) { e.agentBlocks(second, first, "Merge the parser", "It needs it") },
		"the owner's Keep waiting":   func(e *planEnv, _, second int64) { e.press(BlockKeep, second) },
		"an agent, before any holds": nil,
	} {
		for name, release := range ownersReleases {
			for _, hidden := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/hidden %v", writer, name, hidden), func(t *testing.T) {
					var e *planEnv
					var second int64
					if block != nil {
						var first int64
						e, first, second = heldPair(t, hidden)
						block(e, first, second)
					} else {
						e = newPlanEnv(t)
						if hidden {
							e.hideBlocked()
						}
						writePlan(t, e.benchFolder(), planText("none", "Task 1"))
						ids := e.tasks(2)
						second = ids[1]
						e.agentBlocks(second, ids[0], "Merge the parser", "It needs it")
					}
					require.Equal(t, "task", e.hold(second).Who)
					require.False(t, e.hold(second).ByPlan)
					release(e, second)
					e.staysFreeUntilTheLineChanges(second)
				})
			}
		}
	}
}

// TestPlanHolds_AReleaseWhileThePlanCannotBeRead is from the line that the plan
// has when it can be read again.
func TestPlanHolds_AReleaseWhileThePlanCannotBeRead(t *testing.T) {
	e, first, second := heldPair(t, false)
	e.agentBlocks(second, first, "Merge the parser", "It needs it")
	require.NoError(t, os.Remove(filepath.Join(e.benchFolder(), planRel)))
	e.setStatus(second, "todo")
	assert.Zero(t, e.pass())
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	e.staysFreeUntilTheLineChanges(second)
}

// TestPlanHolds_AReleaseBeforeAnyPlan: the task named no plan when the owner
// unblocked it, so the line it gets later is a new one.
func TestPlanHolds_AReleaseBeforeAnyPlan(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	first, late := e.tasks(1)[0], e.leaf("Late", "todo")
	e.setStatus(late, "blocked")
	e.setStatus(late, "todo")
	assert.Zero(t, e.pass())
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(2), late)
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(first), e.hold(late))
}

// TestPlanHolds_AReleaseIsOfThePlanTaskItHadThen: the intent changes before any
// pass looks at the release.
func TestPlanHolds_AReleaseIsOfThePlanTaskItHadThen(t *testing.T) {
	setIntent := func(e *planEnv, id int64, intent string) {
		e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, intent, id)
	}
	for _, hidden := range []bool{false, true} {
		for name, c := range map[string]struct {
			then, now string
			held      bool
		}{
			"no plan task, then one": {"", planIntent(2), true},
			"another plan task":      {planIntent(3), planIntent(2), true},
			"the same in new words":  {planIntent(2), planIntent(2) + ", the parser", false},
		} {
			t.Run(fmt.Sprintf("%s/hidden %v", name, hidden), func(t *testing.T) {
				e := newPlanEnv(t)
				if hidden {
					e.hideBlocked()
				}
				writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 1"))
				first, late := e.tasks(1)[0], e.leaf("Late", "todo")
				setIntent(e, late, c.then)
				e.agentBlocks(late, first, "Merge the parser", "It needs it")
				e.press(BlockUnblock, late)
				require.Equal(t, notHeld, e.hold(late))
				setIntent(e, late, c.now)
				if !c.held {
					assert.Zero(t, e.pass())
					assert.Equal(t, notHeld, e.hold(late))
					return
				}
				assert.Equal(t, 1, e.pass())
				assert.True(t, e.hold(late).ByPlan)
				assert.Equal(t, first, e.hold(late).On)
			})
		}
	}

	t.Run("the pass read the old intent", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 1"))
		first, late := e.tasks(1)[0], e.leaf("Late", "todo")
		setIntent(e, late, planIntent(2))
		e.setStatus(first, "in_progress")
		waits := e.readWaits()
		setIntent(e, late, planIntent(3))
		e.agentBlocks(late, first, "Merge the parser", "It needs it")
		e.press(BlockUnblock, late)
		assert.Zero(t, e.write(waits, late), "the release is not of the line it read")
		assert.Zero(t, e.pass())
		assert.Equal(t, notHeld, e.hold(late))
	})

	t.Run("it waits for nothing", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", "none"))
		late := e.leaf("Late", "todo")
		e.setStatus(late, "blocked")
		e.setStatus(late, "todo")
		setIntent(e, late, planIntent(2))
		assert.Zero(t, e.pass())
		var line string
		e.must(e.db.QueryRow(`SELECT blocked_plan_line FROM targets WHERE id = ?`, late).Scan(&line))
		assert.Empty(t, line, "the release is spent")
	})
}

// TestPlanHolds_AReleaseFromAll: the line names every task before, so another
// task among them is another line, as many as they are.
func TestPlanHolds_AReleaseFromAll(t *testing.T) {
	plan := func(numbers ...int) string {
		var b strings.Builder
		for _, n := range numbers {
			fmt.Fprintf(&b, "### Task %d: Part\n\nDepends on: %s\n\n", n, map[bool]string{true: "all", false: "none"}[n == 4])
		}
		return b.String()
	}
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), plan(1, 2, 4))
	ids := e.tasks(4)
	assert.Equal(t, 1, e.pass())
	e.setStatus(ids[3], "todo")
	assert.Zero(t, e.pass())
	require.Equal(t, notHeld, e.hold(ids[3]))
	writePlan(t, e.benchFolder(), plan(1, 3, 4))
	assert.Equal(t, 1, e.pass())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[3]))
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

// snoozeAndWake is the owner's snooze of a card and the daemon's end of it.
func (e *planEnv) snoozeAndWake(id int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		_, err := db.SnoozeTargetOwnerTx(tx, id, "2026-01-01")
		return err
	}))
	n, err := e.db.UnsnoozeExpiredTargets()
	e.must(err)
	require.Equal(e.t, 1, n)
}

// TestPlanHolds_ASnoozeIsNoRelease: the owner only put the task off, so the
// plan holds it again when it is back; what he released before stays released.
func TestPlanHolds_ASnoozeIsNoRelease(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden %v", hidden), func(t *testing.T) {
			e, first, second := heldPair(t, hidden)
			held := e.hold(second)
			e.snoozeAndWake(second)
			require.Equal(t, notHeld, e.hold(second))
			assert.Equal(t, 1, e.pass())
			assert.Equal(t, held, e.hold(second))

			e.agentBlocks(second, first, "Merge the parser", "It needs it")
			e.snoozeAndWake(second)
			assert.Equal(t, 1, e.pass(), "after an agent's block too")
			assert.Equal(t, held, e.hold(second))

			e.press(BlockUnblock, second)
			e.snoozeAndWake(second)
			e.staysFreeUntilTheLineChanges(second)
		})
	}
}

// TestPlanHolds_AReleaseOutlivesTheWork:what an agent does with the released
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
