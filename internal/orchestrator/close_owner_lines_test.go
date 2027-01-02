package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchmanact"
)

const notSaved = "could not save what you wrote in this session"

// A failed read keeps the session, its agent still running; the next close,
// with a good read, goes through. The owner's close, a check-in's and the one
// after a merge alike.
func TestCloseSession_OwnerLinesNotSaved(t *testing.T) {
	fx := newGoalFx(t)
	fx.fake.saveLines = func(context.Context, int64) error { return errors.New("/tmp/acme: disk") }
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not stopped: %s", fx.in, notSaved))
	assert.NotContains(t, rc.Error, "/tmp/acme")
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)
	fx.fake.saveLines = nil
	rc = fx.closeOn(fx.in)
	assert.Equal(t, "applied", rc.Status, rc.Error)
}

func TestCloseUnattended_OwnerLinesNotSaved(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.saveLines = func(context.Context, int64) error { return errors.New("disk") }
	err := fx.unattended(&noted, handed)
	var refused *watchmanact.CloseRefusal
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, watchmanact.CloseRefusal{Why: notSaved}, *refused)
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)
	assert.Zero(t, noted)

	fx.fake.saveLines = nil
	require.NoError(t, fx.unattended(&noted, handed))
	assert.Equal(t, 1, noted)
}

// The save is told whether the agent may still be in a turn.
func TestCloseSession_OwnerLinesSaveKnowsTheStop(t *testing.T) {
	fx := newGoalFx(t)
	rc := fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, []bool{false, true}, fx.fake.savedStopped)

	fx = newGoalFx(t)
	delete(fx.fake.runs, fx.in)
	rc = fx.closeOn(fx.in)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, []bool{true}, fx.fake.savedStopped, "it was down already")
}

// What came while the agent was being stopped is saved too, or nothing is
// cleaned.
func TestCloseUnattended_OwnerLinesNotSavedAfterTheStop(t *testing.T) {
	fx := newGoalFx(t)
	noted := 0
	fx.fake.saveLines = func(context.Context, int64) error {
		if len(fx.fake.stops) > 0 {
			return errors.New("disk")
		}
		return nil
	}
	err := fx.unattended(&noted, handed)
	var refused *watchmanact.CloseRefusal
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, watchmanact.CloseRefusal{Why: notSaved, Stopped: true}, *refused)
	fx.untouched(fx.in)

	// The owner's own close says both.
	fx = newGoalFx(t)
	fx.fake.saveLines = func(context.Context, int64) error {
		if len(fx.fake.stops) > 0 {
			return errors.New("disk")
		}
		return nil
	}
	rc := fx.closeOn(fx.in)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was stopped but not cleaned up: %s", fx.in, notSaved))
	fx.untouched(fx.in)
}

// The save right before the stop may be the first to read a line: a check-in
// then leaves the session and its agent. The close after a merge asks for the
// coverage only, and the owner's own close asks nothing.
func TestCloseSession_ALineReadByTheSaveBeforeTheStop(t *testing.T) {
	fx := newCheckinFx(t)
	fx.fake.stopExits = true
	wrote := false
	fx.fake.saveLines = func(context.Context, int64) error { wrote = true; return nil }
	fx.owner.Wrote = func(context.Context, int64, time.Time) (bool, error) { return wrote, nil }
	rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not stopped: %s", fx.in, ownerWroteText))
	assert.Empty(t, fx.fake.stops)
	fx.untouched(fx.in)
	assert.Equal(t, "applied", fx.closeOn(fx.in).Status, "the owner's own close")

	goal := newGoalFx(t)
	still, back := takeable()
	goal.fake.saveLines = func(context.Context, int64) error { back(); return nil }
	noted := 0
	require.Error(t, goal.unattended(&noted, still))
	assert.Empty(t, goal.fake.stops, "taken back during the save")
	goal.untouched(goal.in)
}

// A close cut by the daemon's stop is not a refusal to tell the owner of.
func TestCloseUnattended_OwnerLinesSaveCut(t *testing.T) {
	fx := newGoalFx(t)
	ctx, cancel := context.WithCancel(context.Background())
	fx.fake.saveLines = func(ctx context.Context, _ int64) error { cancel(); return ctx.Err() }
	err := fx.unattendedIn(ctx, handed)
	require.ErrorIs(t, err, context.Canceled)
	var refused *watchmanact.CloseRefusal
	assert.NotErrorAs(t, err, &refused)
}

// lineSource is one conversation with one owner's line, or with its transcript
// gone.
type lineSource struct{ gone bool }

var lineAt = time.Date(2026, 12, 31, 9, 1, 0, 0, time.UTC)

func (s lineSource) Conversations(context.Context, int64) ([]sessionfeed.Conversation, error) {
	return []sessionfeed.Conversation{{AgentSessionID: "c1", Path: "/tmp/acme/c1.jsonl"}}, nil
}

func (s lineSource) Read(context.Context, sessionfeed.Conversation, *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	if s.gone {
		return nil, nil
	}
	return &sessionfeed.Result{Offset: 10, Entries: []sessionfeed.Entry{{ID: "u1", Kind: sessionfeed.KindOwner, At: lineAt, Text: "do not merge yet"}}}, nil
}

// Watchman closed a task's session after its merge: the owner's words in it
// are read past its row. A transcript that is gone already does not hold the
// close, and the loss is kept.
func TestCloseUnattended_OwnerLinesOutliveTheSession(t *testing.T) {
	for _, gone := range []bool{false, true} {
		fx := newGoalFx(t)
		exec(t, fx.d, `UPDATE terminal_sessions SET agent_session_id = 'c1', agent_state = 'waiting', agent_state_at = '2026-12-31T09:02:00.000Z' WHERE id = ?`, fx.in)
		require.NoError(t, fx.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: fx.in, ArmedAt: lineAt.Add(-time.Minute), ArmedBy: "desktop"}))
		r := ownerlines.New(fx.d, lineSource{gone}, nil, func() time.Time { return lineAt.Add(time.Hour) })
		fx.fake.saveLines = r.Save
		noted := 0
		require.NoError(t, fx.unattended(&noted, handed))
		_, closed := fx.mark(fx.in)
		require.True(t, closed)

		read, err := r.Session(context.Background(), fx.in)
		if gone {
			require.ErrorIs(t, err, ownerlines.ErrGone)
			assert.Empty(t, read.Lines)
			continue
		}
		require.NoError(t, err)
		require.Len(t, read.Lines, 1)
		assert.Equal(t, "do not merge yet", read.Lines[0].Text)
	}
}
