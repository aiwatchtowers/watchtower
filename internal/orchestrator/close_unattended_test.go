package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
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
	fx.refused(t, "close_session", args(fx.in), "may not be closed by Watchman now")
	exec(t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, created_at)
		VALUES (?, ?, ?, 'merge', 'round', 1, 'done', 'merged', ?)`, fx.wb, fx.in, leaf, stamp(time.Now()))

	rc, err := fx.propose(context.Background(), "close_session", args(fx.in))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	_, gone := fx.mark(fx.in)
	assert.True(t, gone)
	assert.Empty(t, fx.fake.stops)
}

// unattended closes fx.in as the twin's pass does; noted counts the writes
// made with the delete.
func (fx *goalFx) unattended(noted *int, still func(context.Context, *sql.Tx) error) error {
	fx.t.Helper()
	fx.fake.stopExits = true
	return CloseUnattended(context.Background(), fx.d, fx.fake.deps(), watchmanact.CloseRequest{
		WorkbenchID: fx.wb, SessionID: fx.in, Still: still,
		With: func(*sql.Tx) error { *noted++; return nil },
	})
}

// unattendedIn is unattended under ctx, with nothing to note.
func (fx *goalFx) unattendedIn(ctx context.Context, still func(context.Context, *sql.Tx) error) error {
	fx.t.Helper()
	fx.fake.stopExits = true
	return CloseUnattended(ctx, fx.d, fx.fake.deps(), watchmanact.CloseRequest{
		WorkbenchID: fx.wb, SessionID: fx.in, Still: still})
}

func handed(context.Context, *sql.Tx) error { return nil }

// takeable is a coverage check whose answer turns to "taken back" once back is
// called.
func takeable() (still func(context.Context, *sql.Tx) error, back func()) {
	taken := false
	return func(context.Context, *sql.Tx) error {
		if taken {
			return watchmanact.ErrNotClosable
		}
		return nil
	}, func() { taken = true }
}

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
	err = fx.unattended(&noted, func(context.Context, *sql.Tx) error { return back })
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

// A commit the agent made while it was being stopped is found by the second
// look: nothing is cleaned, and the refusal says the agent is stopped.
func TestCloseUnattended_CommitDuringTheStop(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.probe = func(at string) {
		if at == "stop" {
			fx.fake.closeReadyErr = &watchmanact.CloseRefusal{Why: "branch task/a: its commits are not merged"}
		}
	}
	err := fx.unattended(&noted, handed)
	var refused *watchmanact.CloseRefusal
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, watchmanact.CloseRefusal{Why: "branch task/a: its commits are not merged", Stopped: true}, *refused)
	assert.Len(t, fx.fake.stops, 1)
	fx.untouched(fx.in)
	assert.Zero(t, noted)
}

// Take back wins at every point it can still win: the row stays and is not
// marked, and what the cleanup had removed before it is said.
func TestCloseUnattended_TakenBack(t *testing.T) {
	refusal := func(t *testing.T, fx *goalFx, err error, noted int) string {
		t.Helper()
		var refused *watchmanact.CloseRefusal
		require.ErrorAs(t, err, &refused)
		assert.True(t, refused.Stopped)
		mark, gone := fx.mark(fx.in)
		assert.False(t, gone, "the row stays")
		assert.Empty(t, mark, "and is shown")
		assert.Zero(t, noted)
		return refused.Why
	}
	t.Run("between the look and the mark", func(t *testing.T) {
		fx := newGoalFx(t)
		noted, asked := 0, 0
		// Asked before the stop, at the second look, and by the mark.
		err := fx.unattended(&noted, func(context.Context, *sql.Tx) error {
			if asked++; asked > 2 {
				return watchmanact.ErrNotClosable
			}
			return nil
		})
		assert.Contains(t, refusal(t, fx, err, noted), "it was taken back or is no longer to be closed")
		assert.Equal(t, 3, asked)
		fx.untouched(fx.in)
	})
	t.Run("before the cleanup removed anything", func(t *testing.T) {
		fx := newGoalFx(t)
		noted, removed := 0, false
		still, back := takeable()
		fx.fake.closeFn = func(ctx context.Context, _, _ int64) (CloseOutcome, error) {
			require.NoError(t, CloseGuard(ctx))
			back()
			out := CloseOutcome{Kept: []string{"worktree wt"}}
			if removed = CloseGuard(ctx) == nil; removed {
				out.Kept = nil
			}
			return out, nil
		}
		err := fx.unattended(&noted, still)
		assert.Contains(t, refusal(t, fx, err, noted), "it was taken back or is no longer to be closed")
		assert.False(t, removed)
	})
	t.Run("after the cleanup removed the worktree", func(t *testing.T) {
		fx := newGoalFx(t)
		noted := 0
		still, back := takeable()
		fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
			back()
			return CloseOutcome{Summary: "removed worktree wt"}, nil
		}
		why := refusal(t, fx, fx.unattended(&noted, still), noted)
		assert.Contains(t, why, "it was taken back or is no longer to be closed")
		assert.Contains(t, why, "the cleanup had already done: removed worktree wt")
	})
}

// A close the daemon's shutdown cut is no refusal, wherever past the stop the
// cut fell: the row is shown again and the next pass closes it.
func TestCloseUnattended_CutByTheShutdown(t *testing.T) {
	cleaned := CloseOutcome{Summary: "removed worktree wt"}
	for name, cut := range map[string]func(t *testing.T, fx *goalFx, stop func()){
		"at a removal's guard": func(t *testing.T, fx *goalFx, stop func()) {
			fx.fake.closeFn = func(ctx context.Context, _, _ int64) (CloseOutcome, error) {
				stop()
				require.Error(t, CloseGuard(ctx))
				return CloseOutcome{Kept: []string{"worktree wt"}}, nil
			}
		},
		"in the cleanup": func(_ *testing.T, fx *goalFx, stop func()) {
			fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				stop()
				return CloseOutcome{Kept: []string{"worktree wt: its state could not be checked"}}, nil
			}
		},
		"before the sub-sessions are read": func(_ *testing.T, fx *goalFx, stop func()) {
			fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				stop()
				return cleaned, nil
			}
		},
		"at the last read of the run": func(_ *testing.T, fx *goalFx, stop func()) {
			fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				fx.fake.probe = func(string) { stop(); fx.fake.runErr = context.Canceled }
				return cleaned, nil
			}
		},
		"before the delete": func(_ *testing.T, fx *goalFx, stop func()) {
			fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
				fx.fake.probe = func(string) { stop() }
				return cleaned, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFx(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cut(t, fx, stop)
			err := fx.unattendedIn(ctx, handed)
			var refused *watchmanact.CloseRefusal
			require.Error(t, err)
			require.NotErrorAs(t, err, &refused)
			mark, gone := fx.mark(fx.in)
			assert.False(t, gone)
			assert.Empty(t, mark, "the row is shown again")

			fx.fake.closeFn, fx.fake.probe, fx.fake.runErr = nil, nil, nil
			require.NoError(t, fx.unattendedIn(context.Background(), handed))
			_, gone = fx.mark(fx.in)
			assert.True(t, gone, "the next pass closes it")
		})
	}
	// What the close did learn while the daemon stops is still said: the next
	// process may never ask about a session taken back.
	t.Run("a real answer stays a refusal", func(t *testing.T) {
		fx := newGoalFx(t)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		still, back := takeable()
		fx.fake.closeFn = func(ctx context.Context, _, _ int64) (CloseOutcome, error) {
			back()
			require.Error(t, CloseGuard(ctx))
			stop()
			return CloseOutcome{Kept: []string{"worktree wt"}}, nil
		}
		var refused *watchmanact.CloseRefusal
		require.ErrorAs(t, fx.unattendedIn(ctx, still), &refused)
		assert.Contains(t, refused.Why, "it was taken back or is no longer to be closed")
	})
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

// A check-in's close records what it began with its mark, as the twin's does:
// the twin's settle leaves it alone while it runs, a Take back lifts the mark
// and the record, and the delete drops the record.
func TestCheckin_CloseRecordsItsIntent(t *testing.T) {
	ctx := context.Background()
	intents := func(fx *checkinFx) []db.WatchmanCloseIntent {
		list, err := fx.d.WatchmanCloseIntents(ctx)
		require.NoError(t, err)
		return list
	}
	t.Run("closed", func(t *testing.T) {
		fx := newCheckinFx(t)
		fx.fake.stopExits = true
		fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
			mark, _ := fx.mark(fx.in)
			assert.NotEmpty(t, mark)
			want := db.WatchmanCloseIntent{WorkbenchID: fx.wb, SessionID: fx.in, Stamp: mark, Stopped: true, Checkin: true}
			assert.Equal(t, []db.WatchmanCloseIntent{want}, intents(fx))
			lifted, err := fx.d.SettleWatchmanClose(ctx, want, func(*sql.Tx) error { return errors.New("not closed yet") })
			assert.NoError(t, err)
			assert.False(t, lifted, "a close under way")
			return CloseOutcome{}, nil
		}
		rc, err := fx.propose(ctx, "close_session", map[string]any{"session_id": fx.in})
		require.NoError(t, err)
		require.Equal(t, "applied", rc.Status, rc.Error)
		require.Len(t, fx.fake.closes, 1)
		_, gone := fx.mark(fx.in)
		assert.True(t, gone)
		assert.Empty(t, intents(fx))
	})
	t.Run("taken back meanwhile", func(t *testing.T) {
		fx := newCheckinFx(t)
		deps := watchmangoal.Deps{DB: fx.d,
			ArmedRoots: func(context.Context) (map[string]bool, error) { return nil, nil },
			Sync:       func(context.Context, map[string]bool) watchmangoal.SyncResult { return watchmangoal.SyncResult{} }}
		fx.fake.stopExits = true
		fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
			assert.Len(t, intents(fx), 1)
			_, err := watchmangoal.TakeBack(ctx, deps, fx.in, "owner_ui")
			assert.NoError(t, err)
			mark, _ := fx.mark(fx.in)
			assert.Empty(t, mark, "the Take back lifts the mark")
			assert.Empty(t, intents(fx))
			return CloseOutcome{}, nil
		}
		_, err := fx.propose(ctx, "close_session", map[string]any{"session_id": fx.in})
		require.NoError(t, err)
		require.Len(t, fx.fake.closes, 1)
		mark, gone := fx.mark(fx.in)
		assert.False(t, gone, "the row stays")
		assert.Empty(t, mark)
	})
	// The owner's own close from the chat records nothing: a Take back must
	// not undo it.
	t.Run("the owner's turn", func(t *testing.T) {
		fx := newGoalFx(t)
		fx.fake.closeFn = func(context.Context, int64, int64) (CloseOutcome, error) {
			list, err := fx.d.WatchmanCloseIntents(ctx)
			assert.NoError(t, err)
			assert.Empty(t, list)
			return CloseOutcome{}, nil
		}
		rc := fx.closeOn(fx.in)
		require.Equal(t, "applied", rc.Status, rc.Error)
	})
}
