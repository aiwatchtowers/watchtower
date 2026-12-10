package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func analyticsOn(t *testing.T, d *db.DB, wb int64) bool {
	t.Helper()
	on, err := d.WorkbenchAgentAnalytics(wb)
	require.NoError(t, err)
	return on
}

// The first hand-over of a workbench turns Watchman and Agent analytics on
// with it; the next one finds them on and says nothing.
func TestHandOver_FirstTurnsWatchmanOn(t *testing.T) {
	d, wb := board(t)
	deps, _ := fakeDeps(d)
	deps.Git = func(context.Context, string, ...string) ([]byte, error) { return []byte("7\n"), nil }
	res, err := HandOver(context.Background(), deps, request(newSession(t, d, wb, "claude", 0)))
	require.NoError(t, err)
	assert.Equal(t, TurnedOn{Watchman: true, Analytics: true}, res.TurnedOn)
	assert.True(t, analyticsOn(t, d, wb))
	state, err := d.WatchmanWorkbench(wb)
	require.NoError(t, err)
	require.NotNil(t, state)
	assert.GreaterOrEqual(t, state.EstimatedDecisions, 7, "the commits are in the estimate")

	res, err = HandOver(context.Background(), deps, request(newSession(t, d, wb, "claude", 0)))
	require.NoError(t, err)
	assert.Zero(t, res.TurnedOn)
}

// A learned workbench whose owner turned analytics off keeps it off.
func TestHandOver_LearnedKeepsAnalyticsOff(t *testing.T) {
	d, wb := board(t)
	require.NoError(t, d.EnableWatchmanWorkbench(wb, testNow, 1))
	require.NoError(t, d.MarkWatchmanLearned(wb, testNow))
	deps, _ := fakeDeps(d)
	res, err := HandOver(context.Background(), deps, request(newSession(t, d, wb, "claude", 0)))
	require.NoError(t, err)
	assert.Zero(t, res.TurnedOn)
	assert.False(t, analyticsOn(t, d, wb))
}

// A refused hand-over leaves Watchman and analytics off.
func TestHandOver_RefusedTurnsNothingOn(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*HandOverRequest)
		want   error
	}{
		"another target": {func(r *HandOverRequest) { r.TargetID++ }, ErrStale},
		"old revision":   {func(r *HandOverRequest) { r.Revision++ }, ErrStale},
		"no goal":        {func(r *HandOverRequest) { r.Goal = " " }, ErrEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			target := newTarget(t, d, wb, 0)
			r := request(newSession(t, d, wb, "claude", target))
			r.TargetID = target
			tc.change(&r)
			deps, syncs := fakeDeps(d)
			_, err := HandOver(context.Background(), deps, r)
			require.ErrorIs(t, err, tc.want)
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM watchman_workbenches`))
			assert.False(t, analyticsOn(t, d, wb))
			assert.Zero(t, *syncs)
		})
	}
}

// The session moved to another workbench while the estimate ran: nothing is
// turned on for either.
func TestHandOver_WorkbenchChangedIsStale(t *testing.T) {
	d, wb := board(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	session := newSession(t, d, wb, "claude", 0)
	deps, _ := fakeDeps(d)
	deps.Git = func(context.Context, string, ...string) ([]byte, error) {
		exec(t, d, `UPDATE terminal_sessions SET project_id = ?`, other)
		return nil, errors.New("no repository")
	}
	_, err = HandOver(context.Background(), deps, request(session))
	require.ErrorIs(t, err, ErrStale)
	assert.Zero(t, written(t, d))
}

// Two first hand-overs at once: the one whose write comes second turns
// nothing on and keeps the first estimate.
func TestTurnOn_SecondWriterKeepsTheFirst(t *testing.T) {
	d, wb := board(t)
	plan, err := PlanTurnOn(context.Background(), d, nil, []int64{wb})
	require.NoError(t, err)
	require.NoError(t, d.EnableWatchmanWorkbench(wb, testNow, 41))
	var on TurnedOn
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		on, err = plan.WriteTx(tx, time.Now())
		return err
	}))
	assert.Equal(t, TurnedOn{Analytics: true}, on)
	state, err := d.WatchmanWorkbench(wb)
	require.NoError(t, err)
	assert.Equal(t, 41, state.EstimatedDecisions)
}
