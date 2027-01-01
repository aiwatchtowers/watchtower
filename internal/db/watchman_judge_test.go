package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var judgeT0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func childTarget(t *testing.T, d *DB, wb, parent int64) int64 {
	t.Helper()
	return SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{Int64: parent, Valid: parent != 0}, "task")
}

// goalDue reports whether target's goal is due.
func goalDue(t *testing.T, d *DB, target int64) bool {
	t.Helper()
	return countRows(t, d, `SELECT COUNT(*) FROM watchman_goals WHERE target_id = ? AND judge_due_at IS NOT NULL`, target) == 1
}

// judgedGoal is a goal on target judged at judgeT0 and not due.
func judgedGoal(t *testing.T, d *DB, target int64) {
	t.Helper()
	plantGoal(t, d, target)
	_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL, judged_at = ? WHERE target_id = ?`, wmTime(judgeT0), target)
	require.NoError(t, err)
}

func TestWatchmanGoalsDueAtIdle_OverTheGoalsPlan(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := childTarget(t, d, wb, 0)
	leaf, sibling := childTarget(t, d, wb, root), childTarget(t, d, wb, root)
	plantGoal(t, d, root)
	_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL`)
	require.NoError(t, err)
	stop := func() {
		require.NoError(t, d.MarkWatchmanGoalsDueAtIdle(context.Background(), leaf, judgeT0, judgeT0))
	}
	setTargetStatusRaw(t, d, leaf, "done")
	setTargetStatusRaw(t, d, sibling, "in_progress")
	stop()
	assert.False(t, goalDue(t, d, root), "a sibling is open")
	setTargetStatusRaw(t, d, sibling, "done")
	setTargetStatusRaw(t, d, leaf, "in_progress")
	stop()
	assert.False(t, goalDue(t, d, root), "the session's own leaf is open")
	setTargetStatusRaw(t, d, leaf, "in_review")
	stop()
	assert.True(t, goalDue(t, d, root))

	// A goal on the leaf itself has no plan: the idle agent is the trigger.
	plantGoal(t, d, leaf)
	_, err = d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL`)
	require.NoError(t, err)
	setTargetStatusRaw(t, d, leaf, "in_progress")
	stop()
	assert.True(t, goalDue(t, d, leaf))
	assert.False(t, goalDue(t, d, root), "each goal is checked over its own plan")
}

func TestCatchUpWatchmanGoalsDue(t *testing.T) {
	const at = "2026-12-10T12:05:00Z"
	round := func(status, sentAt, branch, session string) string {
		return `INSERT INTO review_rounds (project_id, session_id, source, folder_root, base_sha, tree_sha, status, outcome, sent_at, branch)
			VALUES (:wb, ` + session + `, 'session', '/tmp/acme', 'b', 't', '` + status + `', 'approved', '` + sentAt + `', '` + branch + `')`
	}
	for name, c := range map[string]struct {
		write string
		want  bool
	}{
		"nothing moved": {`SELECT 1`, false},
		"a status written by the Desktop": {`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
			VALUES (:task, 'in_progress', 'done', '` + at + `', 'owner')`, true},
		"a dismissal": {`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
			VALUES (:task, 'todo', 'dismissed', '` + at + `', 'owner')`, true},
		"a start": {`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
			VALUES (:task, 'todo', 'in_progress', '` + at + `', 'owner')`, false},
		"the umbrella merged": {`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, target_id, created_at, decided_at)
			VALUES (:wb, 0, 'merge', 'target', 1, 'done', 'merged', :root, '` + at + `', '` + at + `')`, true},
		"a round of a task's session, the task still in review": {round("sent", at, "", ":session"), true},
		"a branch round of a task, its session gone":            {round("delivered", at, "task-branch", "NULL"), true},
		"a round of other work":                                 {round("sent", at, "elsewhere", "NULL"), false},
		"a round that ended before the last run":                {round("sent", "2026-12-10T11:59:00Z", "", ":session"), false},
		"a round still open":                                    {round("open", at, "", ":session"), false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			root := childTarget(t, d, wb, 0)
			task := childTarget(t, d, wb, root)
			setTargetStatusRaw(t, d, task, "in_review")
			_, err := d.Exec(`UPDATE targets SET branch = 'task-branch' WHERE id = ?`, task)
			require.NoError(t, err)
			_, err = d.Exec(`DELETE FROM target_status_history`)
			require.NoError(t, err)
			session := driveSession(t, d, wb, task)
			judgedGoal(t, d, root)
			_, err = d.Exec(c.write, sql.Named("wb", wb), sql.Named("root", root), sql.Named("task", task), sql.Named("session", session))
			require.NoError(t, err)

			now := judgeT0.Add(10 * time.Minute)
			require.NoError(t, d.CatchUpWatchmanGoalsDue(ctx, now))
			require.Equal(t, c.want, goalDue(t, d, root))
			if !c.want {
				return
			}
			assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM watchman_goals WHERE judge_due_at = ?`, wmTime(now.Add(WatchmanJudgeDelay))))
			// The run that follows settles it: the same event asks no more.
			_, err = d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL, judged_at = ?`, wmTime(now))
			require.NoError(t, err)
			require.NoError(t, d.CatchUpWatchmanGoalsDue(ctx, now.Add(time.Minute)))
			assert.False(t, goalDue(t, d, root), "no repeat after a run")
		})
	}
}

// Two branches on one head: the newer round holds it until it is approved.
func TestWatchmanReviewConverged_NewerRoundOfTheSameHead(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	task := childTarget(t, d, wb, 0)
	round := func(branch, status, outcome string) {
		_, err := d.Exec(`INSERT INTO review_rounds (project_id, session_id, source, folder_root, base_sha, tree_sha, status, outcome, branch, head_sha)
			VALUES (?, ?, ?, '/w', 'b', 't', ?, ?, ?, 'h1')`, wb, driveSession(t, d, wb, task), ReviewSourceBranch, status, outcome, branch)
		require.NoError(t, err)
	}
	converged := func() bool {
		ok, err := WatchmanReviewConverged(context.Background(), d, wb, "h1")
		require.NoError(t, err)
		return ok
	}
	round("a", "sent", "approved")
	assert.True(t, converged())
	round("b", "open", "")
	assert.False(t, converged())
	_, err := d.Exec(`UPDATE review_rounds SET status = 'sent', outcome = 'approved' WHERE branch = 'b'`)
	require.NoError(t, err)
	assert.True(t, converged())
}

func TestWatchmanReviewConverged_NewerRoundOfTheSameWork(t *testing.T) {
	type round struct {
		session, branch, root, status, outcome string
	}
	for name, c := range map[string]struct {
		first, newer round
		want         bool
	}{
		"another session, the same branch, open": {
			round{"a", "task", "/w/a", "sent", "approved"}, round{"b", "task", "/w/b", "open", ""}, false},
		"another session, the same branch, changes asked": {
			round{"a", "task", "/w/a", "sent", "approved"}, round{"b", "task", "/w/b", "sent", "changes"}, false},
		"the first session is gone, the same branch": {
			round{"", "task", "/w/a", "sent", "approved"}, round{"b", "task", "/w/a", "open", ""}, false},
		"another session, the same folder": {
			round{"a", "", "/w/a", "sent", "approved"}, round{"b", "", "/w/a", "open", ""}, false},
		"the same session, a folder round after a branch round": {
			round{"a", "task", "/w", "sent", "approved"}, round{"a", "", "/w/a", "open", ""}, false},
		"another branch in the same folder": {
			round{"a", "task", "/w", "sent", "approved"}, round{"b", "other", "/w", "open", ""}, true},
		"the same session went on to another branch": {
			round{"a", "task", "/w", "sent", "approved"}, round{"a", "other", "/w", "open", ""}, true},
		"the branch's namesake in another repository": {
			round{"a", "task", "/w", "sent", "approved"}, round{"other repo", "task", "/x", "open", ""}, true},
		"another folder": {
			round{"a", "", "/w/a", "sent", "approved"}, round{"b", "", "/w/b", "open", ""}, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			task := childTarget(t, d, wb, 0)
			wmFolder(t, d, 7, wb)
			ids := map[string]any{"": nil}
			for _, s := range []string{"a", "b", "other repo"} {
				ids[s] = driveSession(t, d, wb, task)
			}
			_, err := d.Exec(`UPDATE terminal_sessions SET workbench_folder_id = 7 WHERE id = ?`, ids["other repo"])
			require.NoError(t, err)
			for i, r := range []round{c.first, c.newer} {
				source := ReviewSourceFolder
				if r.branch != "" {
					source = ReviewSourceBranch
				}
				_, err := d.Exec(`INSERT INTO review_rounds (project_id, session_id, source, folder_root, base_sha, tree_sha, status, outcome, branch, head_sha)
					VALUES (?, ?, ?, ?, 'b', 't', ?, ?, ?, ?)`, wb, ids[r.session], source, r.root, r.status, r.outcome, r.branch, []string{"h1", "h2"}[i])
				require.NoError(t, err)
			}
			got, err := WatchmanReviewConverged(context.Background(), d, wb, "h1")
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

// Dismissing a goal's last open task can reach the goal, so the judge is
// due, as for a task done or a review ended; a start is not.
func TestWatchmanGoalsDueOnStatusChange(t *testing.T) {
	for _, c := range []struct {
		from, to string
		want     bool
	}{
		{"todo", "dismissed", true},
		{"in_progress", "done", true},
		{"in_review", "in_progress", true},
		{"todo", "in_progress", false},
	} {
		t.Run(c.from+"->"+c.to, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			root := childTarget(t, d, wb, 0)
			task := childTarget(t, d, wb, root)
			setTargetStatusRaw(t, d, task, c.from)
			judgedGoal(t, d, root)
			require.NoError(t, d.UpdateTargetStatus(int(task), c.to))
			assert.Equal(t, c.want, goalDue(t, d, root))
		})
	}
}

// clearDue puts every goal back to not due.
func clearDue(t *testing.T, d *DB) {
	t.Helper()
	_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL`)
	require.NoError(t, err)
}

func TestWatchmanGoalsDueOnNewTask(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := childTarget(t, d, wb, 0)
	mid := childTarget(t, d, wb, root)
	other := childTarget(t, d, wb, 0)
	judgedGoal(t, d, root)
	judgedGoal(t, d, other)

	before := time.Now()
	childTarget(t, d, wb, mid)
	require.True(t, goalDue(t, d, root), "a task created under the goal's subtree")
	assert.False(t, goalDue(t, d, other), "another goal")
	var due string
	require.NoError(t, d.QueryRow(`SELECT judge_due_at FROM watchman_goals WHERE target_id = ?`, root).Scan(&due))
	assert.GreaterOrEqual(t, due, wmTime(before.Add(WatchmanJudgeDelay)), "the burst of creates settles first")

	clearDue(t, d)
	childTarget(t, d, wb, 0)
	assert.False(t, goalDue(t, d, root), "a task with no parent")

	id, err := d.CreateTarget(Target{Text: "task", WorkbenchID: sql.NullInt64{Int64: wb, Valid: true},
		ParentID: sql.NullInt64{Int64: mid, Valid: true}, Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	require.NotZero(t, id)
	assert.True(t, goalDue(t, d, root), "CreateTarget")

	clearDue(t, d)
	_, err = d.Exec(`UPDATE targets SET sub_items = '[{"text":"step","done":false}]' WHERE id = ?`, mid)
	require.NoError(t, err)
	_, err = d.PromoteSubItemToChild(mid, 0, PromoteOverrides{})
	require.NoError(t, err)
	assert.True(t, goalDue(t, d, root), "a promoted sub-item")
}

func TestWatchmanGoalsDueOnReparent(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	from, to := childTarget(t, d, wb, 0), childTarget(t, d, wb, 0)
	task := childTarget(t, d, wb, from)
	judgedGoal(t, d, from)
	judgedGoal(t, d, to)
	move := func(parent int64) {
		t.Helper()
		clearDue(t, d)
		require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
			return d.MoveWorkbenchTargetTx(tx, wb, task, sql.NullInt64{Int64: parent, Valid: parent != 0})
		}))
	}

	move(to)
	assert.True(t, goalDue(t, d, from), "moved out")
	assert.True(t, goalDue(t, d, to), "moved in")
	move(to)
	assert.False(t, goalDue(t, d, from))
	assert.False(t, goalDue(t, d, to), "an unchanged parent")
	move(0)
	assert.False(t, goalDue(t, d, from))
	assert.True(t, goalDue(t, d, to), "moved to the top level")

	// The full-row update moves a task too.
	got, err := d.GetTargetByID(int(task))
	require.NoError(t, err)
	got.ParentID = sql.NullInt64{Int64: from, Valid: true}
	clearDue(t, d)
	require.NoError(t, d.UpdateTarget(*got))
	assert.True(t, goalDue(t, d, from))
	assert.False(t, goalDue(t, d, to))
	clearDue(t, d)
	got.ParentID = sql.NullInt64{Int64: to, Valid: true}
	require.NoError(t, d.UpdateTarget(*got))
	assert.True(t, goalDue(t, d, from))
	assert.True(t, goalDue(t, d, to))
	clearDue(t, d)
	require.NoError(t, d.UpdateTarget(*got))
	assert.False(t, goalDue(t, d, to), "the same row written again")
}

// A row deleted before a full-row update is written has not moved anywhere.
func TestWatchmanGoalsDueOnReparent_MissingRowQueuesNoRun(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	root := childTarget(t, d, wb, 0)
	task := childTarget(t, d, wb, 0)
	judgedGoal(t, d, root)
	got, err := d.GetTargetByID(int(task))
	require.NoError(t, err)
	require.NoError(t, d.DeleteTarget(int(task)))

	got.ParentID = sql.NullInt64{Int64: root, Valid: true}
	require.NoError(t, d.UpdateTarget(*got))
	assert.False(t, goalDue(t, d, root))
}

// A deleted task leaves the goals above it, and its sub-targets go to the top
// level with it.
func TestWatchmanGoalsDueOnDelete(t *testing.T) {
	for name, remove := range map[string]func(*DB, int64) error{
		"DeleteTargetChats": func(d *DB, id int64) error {
			_, err := d.DeleteTargetChats(int(id))
			return err
		},
		"DeleteTargetTx": func(d *DB, id int64) error {
			return d.WithTx(func(tx *sql.Tx) error {
				_, err := d.DeleteTargetTx(tx, id)
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			root, other := childTarget(t, d, wb, 0), childTarget(t, d, wb, 0)
			mid := childTarget(t, d, wb, root)
			task := childTarget(t, d, wb, mid)
			sub := childTarget(t, d, wb, task)
			judgedGoal(t, d, root)
			judgedGoal(t, d, other)
			failGoalUpdates(t, d)
			require.ErrorContains(t, remove(d, task), "simulated trigger failure")
			assert.Equal(t, mid, targetParent(t, d, task).Int64, "the delete rolled back")
			assert.Equal(t, task, targetParent(t, d, sub).Int64)
			_, err := d.Exec(`DROP TRIGGER fail_goal_due`)
			require.NoError(t, err)

			require.NoError(t, remove(d, task))
			assert.Zero(t, targetParent(t, d, sub).Int64, "the sub-target left the goal")
			assert.True(t, goalDue(t, d, root))
			assert.False(t, goalDue(t, d, other))
		})
	}
}

// failGoalUpdates aborts every write of an existing goal.
func failGoalUpdates(t *testing.T, d *DB) {
	t.Helper()
	_, err := d.Exec(`CREATE TRIGGER fail_goal_due BEFORE UPDATE ON watchman_goals
		BEGIN SELECT RAISE(ABORT, 'simulated trigger failure'); END`)
	require.NoError(t, err)
}

// Neither the task's write nor the judge's due time exists without the other
// (spec 5.5): a failed trigger undoes the create and the move.
func TestWatchmanGoalsDue_FailureUndoesTheTaskWrite(t *testing.T) {
	valid := func(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: true} }
	for name, write := range map[string]func(d *DB, wb, from, to, task int64) error{
		"CreateTarget": func(d *DB, wb, _, to, _ int64) error {
			_, err := d.CreateTarget(Target{Text: "new", WorkbenchID: valid(wb), ParentID: valid(to),
				Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
			return err
		},
		"CreateWorkbenchTargetsTx": func(d *DB, wb, _, to, _ int64) error {
			return d.WithTx(func(tx *sql.Tx) error {
				_, err := d.CreateWorkbenchTargetsTx(tx, wb, ActorOwner, []WorkbenchTargetInput{{Title: "new", ParentID: valid(to)}})
				return err
			})
		},
		"PromoteSubItemToChild": func(d *DB, _, from, _, _ int64) error {
			_, err := d.PromoteSubItemToChild(from, 0, PromoteOverrides{})
			return err
		},
		"MoveWorkbenchTargetTx": func(d *DB, wb, _, to, task int64) error {
			return d.WithTx(func(tx *sql.Tx) error { return d.MoveWorkbenchTargetTx(tx, wb, task, valid(to)) })
		},
		"UpdateTarget": func(d *DB, _, _, to, task int64) error {
			got, err := d.GetTargetByID(int(task))
			if err != nil {
				return err
			}
			got.ParentID = valid(to)
			return d.UpdateTarget(*got)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			from, to := childTarget(t, d, wb, 0), childTarget(t, d, wb, 0)
			task := childTarget(t, d, wb, from)
			_, err := d.Exec(`UPDATE targets SET sub_items = '[{"text":"step","done":false}]' WHERE id = ?`, from)
			require.NoError(t, err)
			judgedGoal(t, d, from)
			judgedGoal(t, d, to)
			failGoalUpdates(t, d)
			before := countRows(t, d, `SELECT COUNT(*) FROM targets`)

			require.ErrorContains(t, write(d, wb, from, to, task), "simulated trigger failure")
			assert.Equal(t, before, countRows(t, d, `SELECT COUNT(*) FROM targets`), "no new row")
			assert.Equal(t, from, targetParent(t, d, task).Int64, "the old parent")
		})
	}
}
