package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/watchmanact"
)

// TestCloseSession_AgainstFinishSessionIsNoOp: the session finished and its
// row went by another close between close_session's look and its write:
// nothing is removed twice, nobody hears of it twice.
func TestCloseSession_AgainstFinishSessionIsNoOp(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.finished(fx.in)
			exec(t, fx.d, `DELETE FROM terminal_sessions WHERE id = ?`, fx.in)
		}
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("#%d is already closed", fx.in), resultOf(t, rc).Line)
	assert.Empty(t, fx.fake.closes, "no cleanup of its own")
	assert.Empty(t, fx.fake.notified)
}

// TestCheckin_ClosesAFinishedSession: a session that finished before its
// merge landed is still closed by a check-in, by the twin's own rule; one
// whose leaf is open, or that is not handed over itself, is refused.
func TestCheckin_ClosesAFinishedSession(t *testing.T) {
	fx := newCheckinFx(t)
	fx.finished(fx.in)
	delete(fx.fake.runs, fx.in)
	args := func(id int64) map[string]any { return map[string]any{"session_id": id} }
	fx.refused(t, "close_session", args(fx.in), "may not be closed by Watchman now")
	leaf := newTarget(t, fx.d, fx.wb, "leaf", "done")
	exec(t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.goal, leaf)
	exec(t, fx.d, `UPDATE terminal_sessions SET target_id = ? WHERE id IN (?, ?)`, leaf, fx.in, fx.idle)
	fx.finished(fx.idle)
	fx.refused(t, "close_session", args(fx.idle), "may not be closed by Watchman now")
	fx.refused(t, "stop_session", args(fx.in), "not handed to Watchman")

	rc, err := fx.propose(context.Background(), "close_session", args(fx.in))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	_, gone := fx.mark(fx.in)
	assert.True(t, gone)
	assert.Empty(t, fx.fake.stops)
}

// unattended closes fx.in as the twin's pass does; noted counts the writes
// made with the delete.
func (fx *goalFx) unattended(noted *int, still func(context.Context) error) error {
	fx.t.Helper()
	fx.fake.stopExits = true
	return CloseUnattended(context.Background(), fx.d, fx.fake.deps(), watchmanact.CloseRequest{
		WorkbenchID: fx.wb, SessionID: fx.in, Still: still,
		With: func(*sql.Tx) error { *noted++; return nil },
	})
}

func handed(context.Context) error { return nil }

func TestCloseUnattended_StopsCleansAndNotesOnce(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	require.NoError(t, fx.unattended(&noted, handed))
	assert.Equal(t, 1, noted)
	assert.Len(t, fx.fake.stops, 1)
	assert.Len(t, fx.fake.closes, 1)
	_, gone := fx.mark(fx.in)
	assert.True(t, gone)
	require.NoError(t, fx.unattended(&noted, handed), "already closed is no failure")
	assert.Equal(t, 1, noted, "and is not said again")
	assert.Len(t, fx.fake.closes, 1, "nothing is removed twice")
}

// What the checks would lose refuses before the stop, in the check's words;
// a session taken back is left alone too, with nothing to say.
func TestCloseUnattended_RefusedBeforeTheStop(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.closeReadyErr = &watchmanact.CloseRefusal{Why: "worktree wt: uncommitted changes"}
	err := fx.unattended(&noted, handed)
	var refused *watchmanact.CloseRefusal
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "worktree wt: uncommitted changes", refused.Why)
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)

	fx.fake.closeReadyErr = nil
	back := errors.New("the owner took it back")
	err = fx.unattended(&noted, func(context.Context) error { return back })
	require.ErrorIs(t, err, back)
	assert.NotErrorAs(t, err, &refused)
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)
	assert.Zero(t, noted)
}

// The host closes after the stop: nothing is cleaned, and the next pass
// closes the stopped session.
func TestCloseUnattended_HostLostAfterTheStop(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.fake.runErr = errors.New("the host is closed")
		}
	}
	require.Error(t, fx.unattended(&noted, handed))
	fx.untouched(fx.in)
	fx.fake.runErr, fx.fake.probe = nil, nil
	require.NoError(t, fx.unattended(&noted, handed))
	assert.Len(t, fx.fake.stops, 1, "it was stopped already")
	assert.Equal(t, 1, noted)
}

// A cleanup that kept something keeps the row, visible, and says what.
func TestCloseUnattended_KeptItems(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
		return CloseOutcome{Kept: []string{"worktree wt: a program runs in it"}}, nil
	}
	err := fx.unattended(&noted, handed)
	var refused *watchmanact.CloseRefusal
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Why, "worktree wt: a program runs in it")
	mark, gone := fx.mark(fx.in)
	assert.False(t, gone)
	assert.Empty(t, mark)
	assert.Zero(t, noted)
}
