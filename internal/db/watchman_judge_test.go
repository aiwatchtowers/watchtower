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
