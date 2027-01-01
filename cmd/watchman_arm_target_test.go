package cmd

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/watchmangoal"
)

// pluginRow is a live OpenCode session on target whose plugin reported at at.
func pluginRow(t *testing.T, d *db.DB, wb int64, target any, at time.Time) int64 {
	t.Helper()
	row, _ := armSession(t, wb, string(opencode.ID), target, false)
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, openCodeSession, row)
	require.NoError(t, err)
	pluginReports(t, d, wb, row, at)
	require.False(t, silentPlugin(t, d, row))
	return row
}

func pluginReports(t *testing.T, d *db.DB, wb, row int64, at time.Time) {
	t.Helper()
	require.NoError(t, d.StartHookPluginRun(row, openCodeSession, at))
	require.NoError(t, d.RecordHookPluginHeartbeat(row, wb, openCodeSession, at.Add(time.Second), ""))
}

// subTarget is a child of parent on workbench wb.
func subTarget(t *testing.T, d *db.DB, wb, parent int64) int64 {
	t.Helper()
	id := plainTarget(t, wb)
	_, err := d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
	return id
}

// Handing a target over with a plain arm holds its tasks on their plan at once,
// as a hand-over card does (spec 2026-12-29-watchman-manager §4.4); a plan that
// cannot be read never fails the arm.
func TestWatchmanArmTarget_HoldsTasksOnTheirPlan(t *testing.T) {
	for _, readable := range []bool{true, false} {
		t.Run(fmt.Sprintf("readable %v", readable), func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			root := goalTarget(t, wb)
			var path string
			d := openAgentsTestMain(t, &path)
			folder := t.TempDir()
			_, err := d.Exec(`UPDATE workbench_folders SET folder_path = ? WHERE workbench_id = ?`, folder, wb)
			require.NoError(t, err)
			if readable {
				require.NoError(t, os.WriteFile(filepath.Join(folder, "plan.md"),
					[]byte("### Task 1: A\n\nDepends on: none\n\n### Task 2: B\n\nDepends on: Task 1\n"), 0o600))
			}
			first, second := subTarget(t, d, wb, root), subTarget(t, d, wb, root)
			for i, id := range []int64{first, second} {
				_, err := d.Exec(`UPDATE targets SET status = 'todo', intent = ? WHERE id = ?`, fmt.Sprintf("plan.md — Task %d", i+1), id)
				require.NoError(t, err)
			}

			_, out, err := armCLI(t, "arm", "--target", strconv.FormatInt(root, 10), "--json")
			require.NoError(t, err, out)

			var on int64
			require.NoError(t, d.QueryRow(`SELECT COALESCE(blocked_on, 0) FROM targets WHERE id = ? AND blocked_by_plan = ?`, second, readable).Scan(&on))
			var want int64
			if readable {
				want = first
			}
			assert.Equal(t, want, on)
		})
	}
}

// A task handed over alone, under a goal that is not, waits for the unfinished
// task beside it; one the owner released from that line stays free.
func TestWatchmanArmTarget_HoldsATaskArmedAlone(t *testing.T) {
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released %v", released), func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			root := goalTarget(t, wb)
			var path string
			d := openAgentsTestMain(t, &path)
			folder := t.TempDir()
			_, err := d.Exec(`UPDATE workbench_folders SET folder_path = ? WHERE workbench_id = ?`, folder, wb)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(folder, "plan.md"),
				[]byte("### Task 1: A\n\nDepends on: none\n\n### Task 2: B\n\nDepends on: Task 1\n"), 0o600))
			first, second := subTarget(t, d, wb, root), goalTarget(t, wb) // no target is handed over without a goal
			for i, id := range []int64{first, second} {
				_, err := d.Exec(`UPDATE targets SET parent_id = ?, status = 'todo', intent = ? WHERE id = ?`, root, fmt.Sprintf("plan.md — Task %d", i+1), id)
				require.NoError(t, err)
			}
			state := func() (status string, on int64) {
				require.NoError(t, d.QueryRow(`SELECT status, COALESCE(blocked_on, 0) FROM targets WHERE id = ?`, second).Scan(&status, &on))
				return status, on
			}
			arm := func() {
				_, out, err := armCLI(t, "arm", "--target", strconv.FormatInt(second, 10), "--json")
				require.NoError(t, err, out)
			}

			arm()
			status, on := state()
			assert.Equal(t, "blocked", status)
			assert.Equal(t, first, on)
			if !released {
				return
			}
			_, err = d.Exec(`UPDATE targets SET status = 'todo', status_actor = 'owner' WHERE id = ?`, second)
			require.NoError(t, err)
			arm()
			status, on = state()
			assert.Equal(t, "todo", status)
			assert.Zero(t, on)
		})
	}
}

// The target's sessions are checked again in the arm's write transaction.
// change commits after the arm's preparation passed and before that
// transaction begins, so it is always the first of the two.
func TestWatchmanArmTarget_SessionRestartedMeanwhile(t *testing.T) {
	base := time.Now().Add(-time.Minute)
	restart := func(t *testing.T, d *db.DB, row int64) {
		require.NoError(t, d.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
	}
	cases := []struct {
		name      string
		elsewhere bool // the session is on no target when the arm prepares
		change    func(t *testing.T, d *db.DB, wb, sub, row int64)
		refused   bool
	}{
		{"restarted", false, func(t *testing.T, d *db.DB, _, _, row int64) { restart(t, d, row) }, true},
		{"moved under the target", true, func(t *testing.T, d *db.DB, _, sub, row int64) {
			restart(t, d, row)
			require.NoError(t, d.SetSessionTarget(row, sql.NullInt64{Int64: sub, Valid: true}))
		}, true},
		{"restarted and reported", false, func(t *testing.T, d *db.DB, wb, _, row int64) {
			pluginReports(t, d, wb, row, base.Add(10*time.Second))
		}, false},
		{"restarted outside the target", true, func(t *testing.T, d *db.DB, _, _, row int64) { restart(t, d, row) }, false},
		{"restarted and finished", false, func(t *testing.T, d *db.DB, _, _, row int64) {
			restart(t, d, row)
			_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00.000Z' WHERE id = ?`, row)
			require.NoError(t, err)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			var path string
			d := openAgentsTestMain(t, &path)
			sub := subTarget(t, d, wb, target)
			_, _ = armSession(t, wb, "claude", target, false) // its neighbour is not armed alone
			var on any = sub
			if c.elsewhere {
				on = nil
			}
			row := pluginRow(t, d, wb, on, base)
			ran := false
			watchmanArmBeforeWrite = func() { ran = true; c.change(t, d, wb, sub, row) }
			t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })

			r, out, err := armCLI(t, "arm", "--target", strconv.FormatInt(target, 10), "--json")
			require.True(t, ran, "the preparation passed")
			enabled, _, analytics := watchmanState(t, wb)
			if !c.refused {
				require.NoError(t, err, out)
				assert.Len(t, armingRows(t), 1)
				return
			}
			require.ErrorIs(t, err, watchmangoal.ErrSilentAgent)
			assert.Contains(t, r.Error, fmt.Sprintf("session %d: OpenCode can't enforce Watchman's limits", row))
			assert.False(t, r.OK)
			assert.Empty(t, armingRows(t))
			assert.False(t, enabled, "Watchman stays off")
			assert.False(t, analytics)
		})
	}

	// A refused arm keeps the stored instruction too.
	t.Run("instructions", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		target := goalTarget(t, wb)
		var path string
		d := openAgentsTestMain(t, &path)
		row := pluginRow(t, d, wb, target, base)
		watchmanArmBeforeWrite = func() { restart(t, d, row) }
		t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
		file := instructionFile(t, "Ship it")
		_, _, err := armCLI(t, "arm", "--target", strconv.FormatInt(target, 10), "--instructions-file", file)
		require.ErrorIs(t, err, watchmangoal.ErrSilentAgent)
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_instructions`).Scan(&n))
		assert.Zero(t, n)
	})

	// --all-running writes session rows only: the silent one is left out.
	t.Run("every running one", func(t *testing.T) {
		wb, _ := watchmanFixture(t)
		target := goalTarget(t, wb)
		var path string
		d := openAgentsTestMain(t, &path)
		claude, _ := armSession(t, wb, "claude", target, false)
		row := pluginRow(t, d, wb, target, base)
		watchmanArmBeforeWrite = func() { restart(t, d, row) }
		t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
		r, out, err := armCLI(t, "arm", "--all-running", "--json")
		require.NoError(t, err, out)
		assert.Equal(t, []int64{claude}, r.Sessions)
		assert.Equal(t, []int64{row}, r.Dropped)
		rows := armingRows(t)
		require.Len(t, rows, 1)
		assert.Equal(t, claude, rows[0].RefID)
	})
}

// A target does not cover a session of a kind Watchman cannot take, so a
// silent one under it refuses nothing and is not handed over.
func TestWatchmanArmTarget_UnguardedKindRestartedMeanwhile(t *testing.T) {
	opencodetest.Unguarded(t)
	base := time.Now().Add(-time.Minute)
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	var path string
	d := openAgentsTestMain(t, &path)
	row := pluginRow(t, d, wb, target, base)
	watchmanArmBeforeWrite = func() {
		require.NoError(t, d.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second)))
	}
	t.Cleanup(func() { watchmanArmBeforeWrite = func() {} })
	_, out, err := armCLI(t, "arm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	assert.True(t, silentPlugin(t, d, row))
	armed, err := d.WatchmanSessionArmed(row)
	require.NoError(t, err)
	assert.False(t, armed)
}

// The arm is the first of the two: the other write cannot get between its
// check and its commit, and once it is through the session is covered with no
// mark, which is what the session host's watch stops.
func TestWatchmanArmTarget_ArmedFirst(t *testing.T) {
	base := time.Now().Add(-time.Minute)
	restart := func(d *db.DB, row int64) error {
		return d.StartHookPluginRun(row, openCodeSession, base.Add(10*time.Second))
	}
	for _, c := range []struct {
		name      string
		elsewhere bool
		second    func(d *db.DB, target, row int64) error
	}{
		{"a run marks itself", false, func(d *db.DB, _, row int64) error { return restart(d, row) }},
		{"the session is moved under the target", true, func(d *db.DB, target, row int64) error {
			return d.SetSessionTarget(row, sql.NullInt64{Int64: target, Valid: true})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wb, _ := watchmanFixture(t)
			target := goalTarget(t, wb)
			var path string
			d, other := openAgentsTestMain(t, &path), openAgentsTestMain(t, &path)
			var on any = target
			if c.elsewhere {
				on = nil
			}
			row := pluginRow(t, d, wb, on, base)
			if c.elsewhere {
				require.NoError(t, restart(d, row), "silent before the arm, and not under the target")
			}
			require.NoError(t, other.SetBusyTimeout(0))

			rows := []db.WatchmanArming{{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}}
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				if _, _, err := watchmanStillArmable(tx, rows, []int64{wb}); err != nil {
					return err
				}
				require.True(t, db.IsBusy(c.second(other, target, row)), "the arm holds the write lock from its check on")
				_, err := db.ArmWatchmanSetTx(tx, rows, nil)
				return err
			}))
			require.NoError(t, c.second(other, target, row))
			armed, err := d.WatchmanSessionArmed(row)
			require.NoError(t, err)
			assert.True(t, armed)
			assert.True(t, silentPlugin(t, d, row))
		})
	}
}
