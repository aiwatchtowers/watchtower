package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanblock"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfiles"
)

const planRel = "docs/plan.md"

// planEnv is driveEnv (its target armed, no live session) whose leaves name
// tasks of a plan.
type planEnv struct {
	*driveEnv
}

func newPlanEnv(t *testing.T) *planEnv { return &planEnv{newDriveEnv(t)} }

func planIntent(n int) string { return fmt.Sprintf("Plan %s — Task %d", planRel, n) }

// planText is a plan whose task i+1 has the "Depends on:" text deps[i].
func planText(deps ...string) string {
	var b strings.Builder
	for i, d := range deps {
		fmt.Fprintf(&b, "### Task %d: Part %d\n\n**Depends on:** %s\n\nText.\n\n", i+1, i+1, d)
	}
	return b.String()
}

func writePlan(t *testing.T, folder, text string) {
	t.Helper()
	file := filepath.Join(folder, planRel)
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
}

// benchFolder is the workbench's home folder.
func (e *planEnv) benchFolder() string {
	e.t.Helper()
	folders, err := e.db.WorkbenchFolders(context.Background(), e.wb, false)
	e.must(err)
	require.NotEmpty(e.t, folders)
	return folders[0].FolderPath
}

// tasks makes the todo leaves of the plan's tasks 1..n; tasks()[i] is task i+1.
func (e *planEnv) tasks(n int) []int64 {
	var ids []int64
	for i := range n {
		id := e.leaf(fmt.Sprintf("Part %d", i+1), "todo")
		e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(i+1), id)
		ids = append(ids, id)
	}
	return ids
}

func (e *planEnv) exec(query string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(query, args...)
	e.must(err)
}

func (e *planEnv) setStatus(id int64, status string) {
	e.t.Helper()
	e.exec(`UPDATE targets SET status = ? WHERE id = ?`, status, id)
}

func (e *planEnv) holds() int {
	e.t.Helper()
	n, err := SetPlanHolds(context.Background(), e.db, e.target)
	e.must(err)
	return n
}

// planHold is what holds a target.
type planHold struct {
	Status, Who string
	On          int64
	ByPlan      bool
}

func readHold(t *testing.T, d *db.DB, id int64) (h planHold) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT status, blocked_who, COALESCE(blocked_on, 0), blocked_by_plan FROM targets WHERE id = ?`, id).
		Scan(&h.Status, &h.Who, &h.On, &h.ByPlan))
	return h
}

func (e *planEnv) hold(id int64) planHold { e.t.Helper(); return readHold(e.t, e.db, id) }

func heldOn(id int64) planHold { return planHold{Status: "blocked", Who: "task", On: id, ByPlan: true} }

var notHeld = planHold{Status: "todo"}

func (e *planEnv) checkBlocks() { e.twin.CheckBlocks(context.Background()) }

// eligible is what the drive may start, by the query it runs.
func (e *planEnv) eligible() []int64 {
	e.t.Helper()
	leaves, err := e.db.WatchmanEligibleLeaves(context.Background(), e.target, e.now())
	e.must(err)
	var ids []int64
	for _, l := range leaves {
		ids = append(ids, int64(l.ID))
	}
	return ids
}

func TestPlanHolds_ChainOfThree(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 2"))
	ids := e.tasks(3)

	assert.Equal(t, 2, e.holds())
	assert.Equal(t, []planHold{notHeld, heldOn(ids[0]), heldOn(ids[1])}, []planHold{e.hold(ids[0]), e.hold(ids[1]), e.hold(ids[2])})
	assert.Equal(t, ids[:1], e.eligible())
	assert.Zero(t, e.holds(), "a second call finds nothing to do")
	e.checkBlocks()
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]), "task 1 is not finished")

	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[1]))
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[2]))
	assert.Equal(t, []int64{ids[1]}, e.eligible())

	e.setStatus(ids[1], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[2]))
	assert.Equal(t, []int64{ids[2]}, e.eligible())
}

// TestPlanHolds_MovesToTheNextDependency: a hold that ends reads the line
// again, and no line about it is typed to a session.
func TestPlanHolds_MovesToTheNextDependency(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Tasks 1 and 2"))
	ids := e.tasks(3)
	assert.Equal(t, 1, e.holds())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[2]))

	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[2]))
	e.setStatus(ids[1], "dismissed")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[2]), "a dismissed task is waited for no more")
	var lines int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_lines`).Scan(&lines))
	assert.Zero(t, lines)
}

// TestPlanHolds_TheDriveStartsTheFreedLeaf runs the drive itself.
func TestPlanHolds_TheDriveStartsTheFreedLeaf(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	e.holds()
	e.drive()
	e.wantLeafStarts(ids[0])
	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, []int64{ids[1]}, e.eligible())
}

func TestPlanHolds_NeverOverwritesAnothersHold(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1", "Task 1", "Task 1", "Task 1"))
	ids := e.tasks(5)
	agents, owners, moved, working := ids[1], ids[2], ids[3], ids[4]
	at := e.now()
	e.setStatus(agents, "blocked")
	e.setStatus(owners, "blocked")
	e.setStatus(moved, "blocked") // the owner's own move names no step
	e.setStatus(working, "in_progress")
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		if err := e.db.SetTargetBlockTx(tx, agents, &db.TargetBlock{Who: "outside", Step: "Wait for the vendor", Why: "w", At: &at}); err != nil {
			return err
		}
		return e.db.SetTargetBlockTx(tx, owners, &db.TargetBlock{Who: "owner", Step: "Sign in", Why: "w", At: &at})
	}))

	assert.Zero(t, e.holds())
	assert.Equal(t, planHold{Status: "blocked", Who: "outside"}, e.hold(agents))
	assert.Equal(t, planHold{Status: "blocked", Who: "owner"}, e.hold(owners))
	assert.Equal(t, planHold{Status: "blocked"}, e.hold(moved))
	assert.Equal(t, planHold{Status: "in_progress"}, e.hold(working), "a task somebody works on is not taken from him")
}

// TestPlanHolds_AnotherHoldSetMeanwhileWins: the hold is read again inside the
// write transaction, on the state it sees.
func TestPlanHolds_AnotherHoldSetMeanwhileWins(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	waits, err := readPlanWaits(context.Background(), e.db, e.target)
	e.must(err)
	at := e.now()
	e.setStatus(ids[1], "blocked")
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return e.db.SetTargetBlockTx(tx, ids[1], &db.TargetBlock{Who: "owner", Step: "Sign in", Why: "w", At: &at})
	}))
	n, _, err := waits.write(e.db, at, ids...)
	e.must(err)
	assert.Zero(t, n)
	assert.Equal(t, planHold{Status: "blocked", Who: "owner"}, e.hold(ids[1]))
}

func TestPlanHolds_ClearedByAnotherWriterClearsTheFlag(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		write func(e *planEnv, id int64)
	}{
		{"the agent's own step", func(e *planEnv, id int64) {
			h := e.hold(id)
			var step, why string
			e.must(e.db.QueryRow(`SELECT blocked_step, blocked_why FROM targets WHERE id = ?`, id).Scan(&step, &why))
			args, err := json.Marshal(map[string]any{"target_id": id, "reason": "r",
				"blocked": map[string]any{"who": "task", "target_id": h.On, "step": step, "why": why}})
			e.must(err)
			e.call(tools.WorkbenchDeps{}, tools.WorkbenchSurface, "update_target", string(args)) // word for word the plan's
		}},
		{"a settled block", func(e *planEnv, id int64) {
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				_, err := e.db.SettleBlockTx(tx, id, db.ActorOwner, 0, "", e.now())
				return err
			}))
		}},
		{"the owner's Keep waiting", func(e *planEnv, id int64) {
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				_, err := pressTx(tx, e.db, BlockKeep, id, watchmanblock.Block{}, "", e.now())
				return err
			}))
		}},
		{"a status change", func(e *planEnv, id int64) { e.setStatus(id, "in_progress") }},
		{"a stop held again", func(e *planEnv, id int64) {
			// Only a flag left with no hold behind it can meet this writer: a
			// task that is held keeps its hold.
			e.setStatus(id, "in_progress")
			e.exec(`UPDATE targets SET blocked_by_plan = 1 WHERE id = ?`, id)
			e.must(e.db.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.newSession(id), TargetID: id,
				Question: "delete_outside — Bash: x", ParkReason: "delete_outside", GuardKey: "k", GuardText: "x", GuardBranch: "b"}, e.now()))
			var stop int64
			e.must(e.db.QueryRow(`SELECT MAX(id) FROM watchman_items`).Scan(&stop))
			_, err := allowStop(ctx, e.db, nil, stop, e.now())
			e.must(err)
			e.exec(`UPDATE watchman_items SET guard_task = ? WHERE id = ?`, id, stop)
			later := e.now().Add(24 * time.Hour)
			e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.ReturnGuardStopTx(tx, stop, "Allow it?", later) }))
			require.Equal(e.t, "owner", e.hold(id).Who)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1"))
			ids := e.tasks(2)
			e.holds()
			require.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
			c.write(e, ids[1])
			assert.False(t, e.hold(ids[1]).ByPlan)
		})
	}
}

func TestPlanHolds_MissingPlanSetsNothing(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, folder string){
		"no file": func(*testing.T, string) {},
		"a folder in its place": func(t *testing.T, folder string) {
			require.NoError(t, os.MkdirAll(filepath.Join(folder, planRel), 0o755))
		},
		"no tasks in it":  func(t *testing.T, folder string) { writePlan(t, folder, "\x00\xff ### Task: ?\nDepends on: Task 1\n") },
		"every task free": func(t *testing.T, folder string) { writePlan(t, folder, planText("none", "none")) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			make(t, e.benchFolder())
			ids := e.tasks(2)
			assert.Zero(t, e.holds())
			assert.Equal(t, []planHold{notHeld, notHeld}, []planHold{e.hold(ids[0]), e.hold(ids[1])})
			assert.Equal(t, ids, e.eligible())
		})
	}
}

// TestPlanHolds_PlanGoneLater: a hold already set waits for its task and ends
// with it, though the line cannot be read again.
func TestPlanHolds_PlanGoneLater(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Tasks 1 and 2"))
	ids := e.tasks(3)
	e.holds()
	require.NoError(t, os.Remove(filepath.Join(e.benchFolder(), planRel)))
	assert.Zero(t, e.holds())
	e.checkBlocks()
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[2]))
	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[2]))
}

// TestPlanHolds_DeletedDependency: the awaited target is gone.
func TestPlanHolds_DeletedDependency(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	e.holds()
	e.exec(`DELETE FROM targets WHERE id = ?`, ids[0])
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[1]))
}

// TestPlanHolds_HiddenBlocked: where the owner turned `blocked` off, the step
// alone holds the task.
func TestPlanHolds_HiddenBlocked(t *testing.T) {
	e := newPlanEnv(t)
	def, err := e.db.GetBoardColumns(e.wb)
	e.must(err)
	def.Hidden = []string{"blocked"}
	_, err = e.db.ReplaceBoardColumns(e.wb, def)
	e.must(err)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	assert.Equal(t, 1, e.holds())
	assert.Equal(t, planHold{Status: "todo", Who: "task", On: ids[0], ByPlan: true}, e.hold(ids[1]))
	assert.Equal(t, ids[:1], e.eligible())
	e.setStatus(ids[0], "done")
	e.checkBlocks()
	assert.Equal(t, notHeld, e.hold(ids[1]))
	assert.Equal(t, ids[1:], e.eligible())
}

func TestPlanHolds_PlanInTheWorkbenchFolder(t *testing.T) {
	e := newPlanEnv(t)
	second := t.TempDir()
	e.exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, 9, 'owner', 'second')`, e.wb, second)
	writePlan(t, second, planText("none", "Task 1"))
	ids := e.tasks(2)
	assert.Equal(t, 1, e.holds())
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
}

// TestPlanHolds_TheNewestSessionsPlanWins: a live session's folder comes
// before the workbench's, the newest session first, a finished one never.
func TestPlanHolds_TheNewestSessionsPlanWins(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "none"))
	ids := e.tasks(3)
	in := func(deps ...string) int64 {
		dir := t.TempDir()
		writePlan(t, dir, planText(deps...))
		id := e.newSession(e.target)
		e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, dir, id)
		return id
	}
	in("none", "none", "Task 1")
	in("none", "none", "Task 2")
	e.finishSession(in("none", "Task 1", "none"))
	assert.Equal(t, 1, e.holds())
	assert.Equal(t, heldOn(ids[1]), e.hold(ids[2]))
}

func TestPlanHolds_UnknownSelfAndCycle(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("Task 2", "Task 1", "Task 3", "Task 40", "Task 40, Task 3", "Tasks 1 and 3"))
	ids := e.tasks(6)
	assert.Equal(t, 2, e.holds())
	for _, i := range []int{0, 1, 2, 3} {
		assert.Equal(t, notHeld, e.hold(ids[i]), "task %d", i+1)
	}
	assert.Equal(t, heldOn(ids[2]), e.hold(ids[4]), "the task it can wait for holds")
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[5]), "waiting for a circle is no circle")
}

// TestPlanHolds_BoardCircle: the dependency already waits for the task by its
// agent's word.
func TestPlanHolds_BoardCircle(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "Task 1"))
	ids := e.tasks(2)
	at := e.now()
	e.setStatus(ids[0], "blocked")
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return e.db.SetTargetBlockTx(tx, ids[0], &db.TargetBlock{Who: "task", On: ids[1], Step: "s", Why: "w", At: &at})
	}))
	assert.Zero(t, e.holds())
	assert.Equal(t, notHeld, e.hold(ids[1]))
}

// call runs a workbench tool as surface's agent.
func (e *planEnv) call(deps tools.WorkbenchDeps, surface, name, args string) map[string]any {
	e.t.Helper()
	return callWorkbenchTool(e.t, e.db, deps, tools.Binding{Surface: surface, WorkbenchID: e.wb}, name, args)
}

func callWorkbenchTool(t *testing.T, d *db.DB, deps tools.WorkbenchDeps, b tools.Binding, name, args string) map[string]any {
	t.Helper()
	deps.Files = workbenchfiles.New(t.TempDir())
	for _, tool := range tools.WorkbenchTools(deps) {
		if tool.Name != name {
			continue
		}
		ctx, raw := context.Background(), json.RawMessage(args)
		require.NoError(t, tool.Validate(ctx, d, raw))
		require.NoError(t, tool.Scope(ctx, d, raw, b))
		out, err := tool.Execute(ctx, d, tools.Call{Args: raw, Binding: b})
		require.NoError(t, err)
		res, ok := out.(map[string]any)
		require.True(t, ok)
		return res
	}
	t.Fatalf("no tool %s", name)
	return nil
}

// createArgs is a create_targets call of the plan's tasks 1..n under parent.
func createArgs(t *testing.T, parent int64, n int) string {
	t.Helper()
	var items []map[string]any
	for i := range n {
		items = append(items, map[string]any{"text": fmt.Sprintf("Part %d", i+1), "intent": planIntent(i + 1), "parent_id": parent})
	}
	raw, err := json.Marshal(map[string]any{"items": items, "reason": "the plan"})
	require.NoError(t, err)
	return string(raw)
}

func lastTargets(t *testing.T, d *db.DB, n int) []int64 {
	t.Helper()
	ids := make([]int64, n)
	var last int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM targets`).Scan(&last))
	for i := range ids {
		ids[i] = last - int64(n-1-i)
	}
	return ids
}

var planHoldDeps = tools.WorkbenchDeps{PlanHolds: SetPlanHoldsOver}

func TestPlanHolds_FromTheWatchmanChat(t *testing.T) {
	e := newPlanEnv(t)
	worktree := t.TempDir()
	writePlan(t, worktree, planText("none", "Task 1"))
	s := e.newSession(e.target)
	e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, worktree, s)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: e.now(), ArmedBy: "cli"}))

	callWorkbenchTool(t, e.db, planHoldDeps, tools.Binding{Surface: tools.SurfaceWatchman, WorkbenchID: e.wb, GoalTargetID: e.target},
		"create_targets", createArgs(t, e.target, 2))
	ids := lastTargets(t, e.db, 2)
	assert.Equal(t, notHeld, e.hold(ids[0]))
	assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
}

func TestPlanHolds_RunsAtHandOverAndCreate(t *testing.T) {
	seed := func(t *testing.T, r *armingRig) (goal int64, ids []int64) {
		t.Helper()
		var wb int64
		require.NoError(t, r.d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, r.session).Scan(&wb))
		goal = db.SeedTestWorkbenchTarget(t, r.d, wb, sql.NullInt64{}, "The feature")
		for n := 1; n <= 2; n++ {
			id := db.SeedTestWorkbenchTarget(t, r.d, wb, sql.NullInt64{Int64: goal, Valid: true}, fmt.Sprintf("Part %d", n))
			_, err := r.d.Exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(n), id)
			require.NoError(t, err)
			ids = append(ids, id)
		}
		_, err := r.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, goal, r.session)
		require.NoError(t, err)
		return goal, ids
	}
	handOver := func(t *testing.T, r *armingRig, goal int64, revision int) {
		t.Helper()
		_, err := watchmangoal.HandOver(context.Background(), r.deps, watchmangoal.HandOverRequest{SessionID: r.session, TargetID: goal,
			Goal: "ship it", Criteria: []string{"tests pass"}, Origin: "owner_ui", Revision: revision, Reviews: ownerReviews, AutoMerge: &ownerMerge})
		require.NoError(t, err)
	}
	hooked := func(r *armingRig) {
		r.deps.PlanHolds = func(ctx context.Context, goal int64) (int, error) { return SetPlanHolds(ctx, r.d, goal) }
	}

	t.Run("hand-over, then a create of the session", func(t *testing.T) {
		r := newArmingRig(t)
		hooked(r)
		writePlan(t, r.work, planText("none", "Task 1", "none", "Task 2"))
		goal, ids := seed(t, r)
		handOver(t, r, goal, 0)
		assert.Equal(t, notHeld, readHold(t, r.d, ids[0]))
		assert.Equal(t, heldOn(ids[0]), readHold(t, r.d, ids[1]))

		var wb int64
		require.NoError(t, r.d.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, goal).Scan(&wb))
		args := fmt.Sprintf(`{"items":[{"text":"Part 4","intent":%q,"parent_id":%d}],"reason":"r"}`, planIntent(4), goal)
		callWorkbenchTool(t, r.d, planHoldDeps, tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: wb}, "create_targets", args)
		assert.Equal(t, heldOn(ids[1]), readHold(t, r.d, lastTargets(t, r.d, 1)[0]))
	})

	// The process died between the hand-over's commit and the holds.
	t.Run("the next hand-over sets what a crash lost", func(t *testing.T) {
		r := newArmingRig(t)
		writePlan(t, r.work, planText("none", "Task 1"))
		goal, ids := seed(t, r)
		handOver(t, r, goal, 0)
		require.Equal(t, notHeld, readHold(t, r.d, ids[1]))
		hooked(r)
		handOver(t, r, goal, 1)
		assert.Equal(t, heldOn(ids[0]), readHold(t, r.d, ids[1]))
	})

	t.Run("the next create sets what a crash lost", func(t *testing.T) {
		e := newPlanEnv(t)
		writePlan(t, e.benchFolder(), planText("none", "Task 1", "none"))
		ids := e.tasks(2)
		args := fmt.Sprintf(`{"items":[{"text":"Part 3","intent":%q,"parent_id":%d}],"reason":"r"}`, planIntent(3), e.target)
		e.call(planHoldDeps, tools.WorkbenchSurface, "create_targets", args)
		assert.Equal(t, heldOn(ids[0]), e.hold(ids[1]))
	})

	t.Run("a failure of the holds fails neither", func(t *testing.T) {
		r := newArmingRig(t)
		goal, ids := seed(t, r)
		r.deps.PlanHolds = func(context.Context, int64) (int, error) { return 0, assert.AnError }
		handOver(t, r, goal, 0)
		assert.Equal(t, notHeld, readHold(t, r.d, ids[1]))
		e := newPlanEnv(t)
		fails := tools.WorkbenchDeps{PlanHolds: func(context.Context, *db.DB, []int64) error { return assert.AnError }}
		out := e.call(fails, tools.WorkbenchSurface, "create_targets", createArgs(t, e.target, 1))
		assert.NotEmpty(t, out["created"])
	})

	t.Run("an unreadable plan fails neither", func(t *testing.T) {
		r := newArmingRig(t)
		hooked(r)
		goal, ids := seed(t, r)
		handOver(t, r, goal, 0)
		assert.Equal(t, notHeld, readHold(t, r.d, ids[1]))
		e := newPlanEnv(t)
		e.call(planHoldDeps, tools.WorkbenchSurface, "create_targets", createArgs(t, e.target, 2))
		assert.Equal(t, notHeld, e.hold(lastTargets(t, e.db, 1)[0]))
	})

	// WATCHMAN-04: Watchman moves no card of work that was not handed to him.
	t.Run("a create on a board not handed over holds nothing", func(t *testing.T) {
		e := newPlanEnv(t)
		e.disarmTarget()
		writePlan(t, e.benchFolder(), planText("none", "Task 1"))
		e.call(planHoldDeps, tools.WorkbenchSurface, "create_targets", createArgs(t, e.target, 2))
		assert.Equal(t, notHeld, e.hold(lastTargets(t, e.db, 1)[0]))
	})
}

// TestPlanHolds_LeavesAParentTheOwnerMoved: a hold whose status would roll up
// over a parent the owner moved last is the step alone. The drive starts the
// task no sooner, a later pass changes nothing, and the end of the hold leaves
// the parent too. A parent nobody moved follows its tasks as ever.
func TestPlanHolds_LeavesAParentTheOwnerMoved(t *testing.T) {
	for name, c := range map[string]struct {
		moves []string // the owner's, on the group
		group string   // its status under the hold
		held  string   // the task's
	}{
		"moved to todo":        {moves: []string{"in_progress", "todo"}, group: "todo", held: "todo"},
		"moved to in progress": {moves: []string{"in_progress"}, group: "in_progress", held: "todo"},
		"not moved":            {group: "blocked", held: "blocked"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			writePlan(t, e.benchFolder(), planText("none", "Task 1"))
			first := e.tasks(1)[0]
			group := e.leaf("Lane", "todo")
			task := e.leafUnder(group, "Part 2", "todo")
			e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(2), task)
			for _, s := range c.moves {
				e.setStatus(group, s)
			}
			require.Equal(t, 1, e.holds())
			e.holds()
			assert.Equal(t, c.group, e.hold(group).Status)
			assert.Equal(t, planHold{Status: c.held, Who: "task", On: first, ByPlan: true}, e.hold(task))
			assert.Equal(t, []int64{first}, e.eligible())

			e.setStatus(first, "done")
			e.checkBlocks()
			assert.Equal(t, notHeld, e.hold(task))
			if len(c.moves) > 0 {
				assert.Equal(t, c.group, e.hold(group).Status)
			}
			assert.Equal(t, []int64{task}, e.eligible())
		})
	}
}

// TestPlanHolds_LeavesAParentMovedUnderTheHold: the owner moves the parent of a
// held task back to todo; neither the next pass nor a hold that moves to
// another task of the plan rolls it back to blocked.
func TestPlanHolds_LeavesAParentMovedUnderTheHold(t *testing.T) {
	e := newPlanEnv(t)
	writePlan(t, e.benchFolder(), planText("none", "none", "Task 1"))
	ids := e.tasks(2)
	group := e.leaf("Lane", "todo")
	task := e.leafUnder(group, "Part 3", "todo")
	e.exec(`UPDATE targets SET intent = ? WHERE id = ?`, planIntent(3), task)
	require.Equal(t, 1, e.holds())
	require.Equal(t, "blocked", e.hold(group).Status)

	e.setStatus(group, "todo")
	e.holds()
	assert.Equal(t, "todo", e.hold(group).Status)
	writePlan(t, e.benchFolder(), planText("none", "none", "Task 2"))
	e.holds()
	assert.Equal(t, heldOn(ids[1]), e.hold(task))
	assert.Equal(t, "todo", e.hold(group).Status)
}
