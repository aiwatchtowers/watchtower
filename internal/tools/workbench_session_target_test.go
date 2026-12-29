package tools

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func sessionTargetOf(t *testing.T, d *db.DB, sessionID int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ?`, sessionID).Scan(&v))
	return v
}

func setTargetArgs(id int64) string {
	return fmt.Sprintf(`{"target_id":%d,"reason":"r"}`, id)
}

// PROJ-14 (2026-10-31): a call from no session of this workbench is refused
// before anything, audit row included, is written.
func TestProj14_SetSessionTargetNeedsSession(t *testing.T) {
	fx := newWorkbenchFixture(t)
	theirs := seedTerminalSession(t, fx.d, fx.b)
	for _, env := range []string{"", "999999", "garbage", strconv.FormatInt(theirs, 10)} {
		reg := askRegistry(t, fx.d, env)
		_, err := proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
		assert.Equal(t, "set_session_target needs a Watchtower terminal session", refusal(t, err), "env %q", env)
	}
	assert.False(t, sessionTargetOf(t, fx.d, theirs).Valid)
	assert.Zero(t, countActions(t, fx.d))
	assert.Zero(t, countSessionLinks(t, fx.d))
}

func TestProj14_SetSessionTargetRefusesOtherWorkbench(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	_, err := proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.bTarget))
	require.ErrorIs(t, err, db.ErrNotInWorkbench)
	assert.False(t, sessionTargetOf(t, fx.d, s).Valid)
	assert.Zero(t, countActions(t, fx.d))
}

func TestProj14_SetSessionTargetRefusesDismissed(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, fx.aTarget)
	require.NoError(t, err)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	_, err = proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	assert.Contains(t, refusal(t, err), "dismissed")
	assert.False(t, sessionTargetOf(t, fx.d, s).Valid)
}

func TestProj14_SetSessionTargetRefusesArchived(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, fx.aTarget)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE projects SET archive_after_days = 1 WHERE id = ?`, fx.a)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE target_status_history SET changed_at = '2020-01-01T00:00:00Z' WHERE target_id = ?`, fx.aTarget)
	require.NoError(t, err)
	_, err = fx.d.Exec(`UPDATE targets SET updated_at = '2020-01-01T00:00:00Z' WHERE id = ?`, fx.aTarget)
	require.NoError(t, err)
	board, err := fx.d.GetWorkbenchBoard(fx.a)
	require.NoError(t, err)
	require.Len(t, board, 1)
	require.True(t, board[0].Archived, "precondition: the seeded target is archived")
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	_, err = proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	assert.Contains(t, refusal(t, err), "archived")
}

func TestProj14_SetSessionTargetAllowsDone(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, fx.aTarget)
	require.NoError(t, err)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	out := mustApply(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	assert.EqualValues(t, fx.aTarget, out["target_id"])
	assert.EqualValues(t, fx.aTarget, sessionTargetOf(t, fx.d, s).Int64)
}

func TestProj14_SetSessionTargetClearKeepsLinks(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	mustApply(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	_, err := fx.d.Exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, fx.aTarget)
	require.NoError(t, err)
	out := mustApply(t, reg, fx.a, "set_session_target", setTargetArgs(0))
	assert.EqualValues(t, 0, out["target_id"])
	assert.EqualValues(t, 0, out["stamped"])
	assert.False(t, sessionTargetOf(t, fx.d, s).Valid)
	assert.Equal(t, []int64{fx.aTarget}, linkedTargets(t, fx.d, s), "links stay")
}

func TestProj14_SetSessionTargetRefusesShellSession(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, s)
	require.NoError(t, err)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	_, err = proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	assert.Equal(t, fmt.Sprintf("session %d is not an agent session of this workbench", s), refusal(t, err))
	assert.False(t, sessionTargetOf(t, fx.d, s).Valid)
	assert.Zero(t, countActions(t, fx.d))
}

// PROJ-14 (final review): binding a group writes one link row (the group,
// status-stamped) and the session's binding stamp, never a row per leaf;
// stamped is the number of leaves under the bound target.
func TestProj14_SetSessionTargetStampsTheBinding(t *testing.T) {
	fx := newWorkbenchFixture(t)
	group := fx.aTarget
	g := sql.NullInt64{Int64: group, Valid: true}
	db.SeedTestWorkbenchTarget(t, fx.d, fx.a, g, "Leaf one")
	db.SeedTestWorkbenchTarget(t, fx.d, fx.a, g, "Leaf two")
	mine := seedTerminalSession(t, fx.d, fx.a)

	reg := askRegistry(t, fx.d, strconv.FormatInt(mine, 10))
	out := mustApply(t, reg, fx.a, "set_session_target", setTargetArgs(group))
	assert.EqualValues(t, 2, out["stamped"], "the group's two leaves")
	assert.Equal(t, []int64{group}, linkedTargets(t, fx.d, mine), "one link row: the bound group")
	var statusAt, boundAt sql.NullString
	require.NoError(t, fx.d.QueryRow(`SELECT l.status_at, s.target_bound_at FROM terminal_session_targets l
		JOIN terminal_sessions s ON s.id = l.session_id WHERE l.session_id = ?`, mine).Scan(&statusAt, &boundAt))
	assert.True(t, statusAt.Valid, "the group's link is status-stamped")
	assert.True(t, boundAt.Valid, "the session carries the binding stamp")
}

func TestProj14_SetSessionTargetAuditRow(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	mustApply(t, reg, fx.a, "set_session_target", `{"target_id":`+strconv.FormatInt(fx.aTarget, 10)+`,"reason":"moved on"}`)
	var tool, reason, status string
	require.NoError(t, fx.d.QueryRow(`SELECT tool, reason, status FROM agent_actions ORDER BY id DESC LIMIT 1`).
		Scan(&tool, &reason, &status))
	assert.Equal(t, []string{"set_session_target", "moved on", "applied"}, []string{tool, reason, status})
}

func TestProj14_SetSessionTargetFailedWriteAuditsFailed(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`CREATE TRIGGER block_bind BEFORE UPDATE OF target_id ON terminal_sessions
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
	require.NoError(t, err)
	reg := askRegistry(t, fx.d, strconv.FormatInt(s, 10))
	rc, _ := proposeIn(t, reg, fx.a, "set_session_target", setTargetArgs(fx.aTarget))
	assert.Equal(t, "failed", rc.Status)
	assert.False(t, sessionTargetOf(t, fx.d, s).Valid)
	assert.Zero(t, countSessionLinks(t, fx.d))
	var status string
	require.NoError(t, fx.d.QueryRow(`SELECT status FROM agent_actions ORDER BY id DESC LIMIT 1`).Scan(&status))
	assert.Equal(t, "failed", status)
}

func TestBindSessionTarget(t *testing.T) {
	fx := newWorkbenchFixture(t)
	s := seedTerminalSession(t, fx.d, fx.a)
	n, err := BindSessionTarget(fx.d, fx.a, s, fx.aTarget)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = BindSessionTarget(fx.d, fx.b, s, fx.bTarget)
	assert.Error(t, err, "another workbench's session")
	n, err = BindSessionTarget(fx.d, fx.a, s, 0)
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestBindSessionTarget_MissingSessionIsRefusedDBErrorIsNot(t *testing.T) {
	fx := newWorkbenchFixture(t)
	_, err := BindSessionTarget(fx.d, fx.a, 999999, fx.aTarget)
	var ve *ValidationError
	require.ErrorAs(t, err, &ve, "a missing session is a refusal")

	s := seedTerminalSession(t, fx.d, fx.a)
	require.NoError(t, fx.d.Close())
	_, err = BindSessionTarget(fx.d, fx.a, s, fx.aTarget)
	require.Error(t, err)
	assert.False(t, errors.As(err, &ve), "a database error is not a refusal: %v", err)
}

// Spec 2026-12-29-watchman-live-handover §1.3: a handed-over session that
// binds itself outside its goal is told, never refused.
func TestSetSessionTarget_WarnsOutsideTheGoal(t *testing.T) {
	type fixture struct {
		workbenchFixture
		session, under, outside int64
	}
	seed := func(t *testing.T) fixture {
		fx := fixture{workbenchFixture: newWorkbenchFixture(t)}
		plantWatchmanGoal(t, fx.d, fx.aTarget)
		fx.under = db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.aTarget, Valid: true}, "Task")
		fx.outside = db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Other work")
		fx.session = boundSession(t, fx.d, fx.a, fx.aTarget)
		armSession(t, fx.d, fx.session)
		return fx
	}
	rebind := func(t *testing.T, fx fixture, target int64) map[string]any {
		out := mustApply(t, askRegistry(t, fx.d, strconv.FormatInt(fx.session, 10)), fx.a, "set_session_target", setTargetArgs(target))
		assert.Equal(t, target, sessionTargetOf(t, fx.d, fx.session).Int64, "the binding is written")
		return out
	}
	warning := func(goal, target int64) string {
		return fmt.Sprintf("this session is handed to Watchman with goal #%[1]d; target #%[2]d is outside it, so Watchman's view "+
			"will not show this work — move #%[2]d under #%[1]d (update_target parent_id) if it belongs to the goal", goal, target)
	}

	t.Run("outside", func(t *testing.T) {
		fx := seed(t)
		assert.Equal(t, warning(fx.aTarget, fx.outside), rebind(t, fx, fx.outside)["warning"])
	})
	t.Run("cleared", func(t *testing.T) {
		fx := seed(t)
		assert.Equal(t, fmt.Sprintf("this session is handed to Watchman with goal #%[1]d; it now has no target, so Watchman's view "+
			"will not show this work — bind a target under #%[1]d (set_session_target) if the work belongs to the goal", fx.aTarget),
			rebind(t, fx, 0)["warning"])
	})
	t.Run("under another top-level goal", func(t *testing.T) {
		fx := seed(t)
		plantWatchmanGoal(t, fx.d, fx.outside)
		task := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.outside, Valid: true}, "Its task")
		assert.Equal(t, warning(fx.aTarget, task), rebind(t, fx, task)["warning"])
	})
	t.Run("under a nested goal below the goal", func(t *testing.T) {
		fx := seed(t)
		plantWatchmanGoal(t, fx.d, fx.under)
		task := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.under, Valid: true}, "Its task")
		assert.NotContains(t, rebind(t, fx, task), "warning")
	})
	t.Run("covered only through the armed target it leaves", func(t *testing.T) {
		fx := seed(t)
		_, err := fx.d.DeleteWatchmanArming("session", fx.session)
		require.NoError(t, err)
		require.NoError(t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: fx.aTarget, ArmedBy: "cli"}))
		assert.Equal(t, warning(fx.aTarget, fx.outside), rebind(t, fx, fx.outside)["warning"])
	})
	t.Run("under the goal", func(t *testing.T) {
		fx := seed(t)
		assert.NotContains(t, rebind(t, fx, fx.under), "warning")
	})
	for name, stmt := range map[string]string{
		"not armed":            `DELETE FROM watchman_arming`,
		"armed without a goal": `DELETE FROM watchman_goals`,
		"nearest goal reached": `UPDATE watchman_goals SET reached_at = '2026-12-11T09:00:00Z'`,
	} {
		t.Run(name, func(t *testing.T) {
			fx := seed(t)
			_, err := fx.d.Exec(stmt)
			require.NoError(t, err)
			assert.NotContains(t, rebind(t, fx, fx.outside), "warning")
		})
		t.Run(name+", cleared", func(t *testing.T) {
			fx := seed(t)
			_, err := fx.d.Exec(stmt)
			require.NoError(t, err)
			assert.NotContains(t, rebind(t, fx, 0), "warning")
		})
	}
}

// The warning is extra: when its read fails the binding stands, the result is
// the plain one and the failure is logged.
func TestSetSessionTarget_WarningReadFailureKeepsTheResult(t *testing.T) {
	fx := newWorkbenchFixture(t)
	logged := captureWatchmanLog(t)
	plantWatchmanGoal(t, fx.d, fx.aTarget)
	outside := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Other work")
	session := boundSession(t, fx.d, fx.a, fx.aTarget)
	armSession(t, fx.d, session)
	_, err := fx.d.Exec(`DROP TABLE watchman_arming`)
	require.NoError(t, err)

	out := mustApply(t, askRegistry(t, fx.d, strconv.FormatInt(session, 10)), fx.a, "set_session_target", setTargetArgs(outside))
	assert.EqualValues(t, outside, out["target_id"])
	assert.NotContains(t, out, "warning")
	assert.Equal(t, outside, sessionTargetOf(t, fx.d, session).Int64)
	assert.Contains(t, logged.String(), "watchman_arming")
}
