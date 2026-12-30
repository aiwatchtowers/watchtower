package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startColumns(t *testing.T, d *DB, goal int64) (doneAt, tasks string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT start_done_at, start_tasks_state FROM watchman_goals WHERE target_id = ?`, goal).Scan(&doneAt, &tasks))
	return doneAt, tasks
}

func markStartDone(t *testing.T, d *DB, c WatchmanCheckinClaim, now time.Time) error {
	t.Helper()
	return d.WithTx(func(tx *sql.Tx) error { return MarkWatchmanStartDoneTx(tx, c, now) })
}

func startPending(t *testing.T, d *DB, goal int64) bool {
	t.Helper()
	pending, err := d.WatchmanStartPending(context.Background(), goal)
	require.NoError(t, err)
	return pending
}

func mayWriteGoal(t *testing.T, d *DB, goal int64) bool {
	t.Helper()
	may, err := WatchmanStartMayWriteGoal(context.Background(), d, goal)
	require.NoError(t, err)
	return may
}

// The start turn is ended by the run that holds the slot, once: a run whose
// lease another took over ends nothing, and a second mark keeps the time.
func TestWatchmanStartDone_OnlyUnderTheClaim(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	assert.False(t, startPending(t, d, goal+100), "a target with no goal")
	assert.True(t, startPending(t, d, goal))

	due := scheduled(t, d, goal)
	first := claimCheckins(t, d, due)
	require.Len(t, first, 1)
	second := claimCheckins(t, d, first[0].Lease.Add(time.Minute))
	require.Len(t, second, 1, "the lease ran out: another run took the slot")

	require.ErrorIs(t, markStartDone(t, d, first[0], due), ErrWatchmanCheckinLeaseLost)
	assert.True(t, startPending(t, d, goal), "the run that lost its slot ends nothing")

	require.NoError(t, markStartDone(t, d, second[0], due.Add(time.Hour)))
	require.NoError(t, markStartDone(t, d, second[0], due.Add(2*time.Hour)))
	doneAt, _ := startColumns(t, d, goal)
	assert.Equal(t, wmTime(due.Add(time.Hour)), doneAt)
	assert.False(t, startPending(t, d, goal))
}

func TestWatchmanStartMayWriteGoal_Once(t *testing.T) {
	d := openTestDB(t)
	_, goal := checkinGoal(t, d)
	assert.True(t, mayWriteGoal(t, d, goal))
	assert.False(t, mayWriteGoal(t, d, goal+100), "a target with no goal")

	_, err := d.Exec(`UPDATE watchman_goals SET start_wrote_at = '2026-12-14T09:06:00Z', updated_by = 'watchman_start' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	assert.False(t, mayWriteGoal(t, d, goal), "a start turn wrote it before its slot was given up")

	// The owner changed the goal after that write: the start turn still had its one.
	_, err = d.Exec(`UPDATE watchman_goals SET updated_by = 'owner_ui' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	assert.False(t, mayWriteGoal(t, d, goal))

	_, err = d.Exec(`UPDATE watchman_goals SET start_wrote_at = '', start_done_at = '2026-12-14T09:07:00Z' WHERE target_id = ?`, goal)
	require.NoError(t, err)
	assert.False(t, mayWriteGoal(t, d, goal), "the start turn is done")
}

// Who wins for checkin_due_at: the pull moves a due time that is still ahead,
// and nothing else.
func TestWatchmanStartPull_LeavesEveryOtherDueTime(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	task := childTarget(t, d, wb, goal)
	due := scheduled(t, d, goal)
	pull := func(target int64, now time.Time) {
		t.Helper()
		require.NoError(t, d.PullWatchmanFirstCheckin(context.Background(), target, now))
	}

	pull(task, due.Add(time.Minute))
	assert.Equal(t, nullTime(due), readCheckin(t, d, goal).Due, "one that is due already is not put off")

	early := checkinT0.Add(time.Minute)
	pull(task, early)
	assert.Equal(t, nullTime(early), readCheckin(t, d, goal).Due, "the session's target is a task under the goal")

	c := claimCheckins(t, d, early)
	require.Len(t, c, 1, "the claim pass reads the pulled time")
	claimed := readCheckin(t, d, goal)
	pull(goal, early)
	assert.Equal(t, claimed, readCheckin(t, d, goal), "a slot being run")

	require.NoError(t, d.SkipWatchmanCheckinQuiet(context.Background(), c[0], early))
	waits := readCheckin(t, d, goal)
	pull(goal, early.Add(time.Second))
	assert.Equal(t, waits, readCheckin(t, d, goal), "the next slot waits its interval")

	setCheckinDue(t, d, goal, early.Add(5*time.Minute))
	_, err := d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-10T09:00:00Z'`)
	require.NoError(t, err)
	pull(goal, early)
	assert.Equal(t, nullTime(early.Add(5*time.Minute)), readCheckin(t, d, goal).Due, "the start turn is done")
}

// handoverText stands for the hand-over line of goal (watchmangoal.HandoverMessage).
func handoverText(goal int64) string { return fmt.Sprintf("handed over with goal #%d", goal) }

// The window to answer a reminder opens when the reminder reached the session.
func TestWatchmanLineUnanswered(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	since := checkinT0
	before, after := wmTime(since.Add(-time.Minute)), wmTime(since.Add(time.Minute))
	for name, c := range map[string]struct {
		state, reason      string
		delivered, cleared any
		want               bool
	}{
		"queued long ago":         {state: "queued", want: true},
		"being typed":             {state: "delivering", want: true},
		"read just now":           {state: "delivered", delivered: after, want: true},
		"read long ago":           {state: "delivered", delivered: before},
		"unsent in the input":     {state: "delivered", reason: "typed_not_submitted", delivered: before, want: true},
		"left the input just now": {state: "delivered", reason: "typed_not_submitted", delivered: before, cleared: after, want: true},
		"left the input long ago": {state: "delivered", reason: "typed_not_submitted", delivered: before, cleared: before},
		"failed":                  {state: "failed", reason: "not_running"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := d.Exec(`DELETE FROM session_messages`)
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO session_messages (workbench_id, kind, text, state, reason, created_at, delivered_at, prompt_cleared_at, goal_target_id)
				VALUES (?, 'message', 'Watchman: name the tasks', ?, ?, '2026-12-01T00:00:00Z', ?, ?, ?)`, wb, c.state, c.reason, c.delivered, c.cleared, goal)
			require.NoError(t, err)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				got, err := WatchmanLineUnansweredTx(context.Background(), tx, goal, "name the tasks", since)
				assert.Equal(t, c.want, got)
				return err
			}))
		})
	}
}

// A session idle since before the hand-over answered nothing; one that read the
// hand-over and stopped after it did.
func TestWatchmanStopEndsInterview(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Search', '/tmp/acme', 'u', ?)`, wb, goal)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)
	ends := func(stoppedAt time.Time) bool {
		t.Helper()
		ok, err := d.WatchmanStopEndsInterview(context.Background(), session, goal, stoppedAt, handoverText)
		require.NoError(t, err)
		return ok
	}
	later := checkinT0.Add(time.Hour)
	assert.False(t, ends(later), "nothing was sent")

	line := func(state string, delivered any) {
		t.Helper()
		_, err := d.Exec(`INSERT INTO session_messages (workbench_id, to_session_id, kind, text, state, created_at, delivered_at, goal_target_id)
			VALUES (?, ?, 'message', ?, ?, ?, ?, ?)`, wb, session, handoverText(goal), state, wmTime(checkinT0), delivered, goal)
		require.NoError(t, err)
	}
	line("queued", nil)
	assert.False(t, ends(later), "it is still on its way")
	_, err = d.Exec(`UPDATE session_messages SET state = 'delivered', delivered_at = ?`, wmTime(checkinT0))
	require.NoError(t, err)
	assert.False(t, ends(checkinT0.Add(-time.Minute)), "stopped before it read the line")
	assert.True(t, ends(later))
	line("queued", nil)
	assert.False(t, ends(later), "a second line is on its way")
	_, err = d.Exec(`DELETE FROM session_messages WHERE state = 'queued'`)
	require.NoError(t, err)

	for name, change := range map[string]string{
		"typed, never sent":              `UPDATE session_messages SET reason = 'typed_not_submitted'`,
		"typed, then gone":               `UPDATE session_messages SET reason = 'typed_not_submitted', prompt_cleared_at = delivered_at`,
		"failed":                         `UPDATE session_messages SET state = 'failed', reason = 'delivery_unknown'`,
		"another line of the goal":       `UPDATE session_messages SET text = 'How is it going?'`,
		"the line of an older hand-over": `UPDATE session_messages SET created_at = '2026-12-01T00:00:00Z'`,
	} {
		_, err = d.Exec(change)
		require.NoError(t, err)
		assert.False(t, ends(later), name)
		_, err = d.Exec(`UPDATE session_messages SET state = 'delivered', reason = '', prompt_cleared_at = NULL, text = ?, created_at = ?`,
			handoverText(goal), wmTime(checkinT0))
		require.NoError(t, err)
	}
	assert.True(t, ends(later))

	_, err = d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-10T09:00:00Z'`)
	require.NoError(t, err)
	assert.False(t, ends(later), "the start turn is done")
}

func TestWatchmanStartTasks_CompareAndSet(t *testing.T) {
	d := openTestDB(t)
	wb, goal := checkinGoal(t, d)
	ctx := context.Background()
	move := func(from, to string) (moved bool) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			moved, err = MoveWatchmanStartTasksTx(ctx, tx, goal, from, to)
			return err
		}))
		return moved
	}
	state, err := d.WatchmanStartTasksState(ctx, goal)
	require.NoError(t, err)
	assert.Equal(t, WatchmanStartTasksClosed, state, "nothing to do before the start turn ended")
	assert.False(t, move("", "reminded"))

	_, err = d.Exec(`UPDATE watchman_goals SET start_done_at = '2026-12-10T09:00:00Z'`)
	require.NoError(t, err)
	assert.True(t, move("", "reminded"))
	assert.False(t, move("", "reminded"), "the second caller learns it lost")

	tasks := func() (s WatchmanStartTasks) {
		t.Helper()
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			s, err = WatchmanStartTasksTx(ctx, tx, goal)
			return err
		}))
		return s
	}
	assert.Equal(t, WatchmanStartTasks{State: "reminded"}, tasks())
	child := childTarget(t, d, wb, goal)
	assert.Equal(t, WatchmanStartTasks{State: "reminded", Open: true, HasTask: true}, tasks())
	_, err = d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, child)
	require.NoError(t, err)
	assert.Equal(t, WatchmanStartTasks{State: "reminded", HasTask: true}, tasks())
	_, err = d.Exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, child)
	require.NoError(t, err)
	assert.Equal(t, WatchmanStartTasks{State: "reminded"}, tasks())
}
