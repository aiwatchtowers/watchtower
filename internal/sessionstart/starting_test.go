package sessionstart

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
)

// #3471: a row Begin wrote is Starting… for every process until its finish
// ends (starting_at), not only in the finishing process's map.
func (w *world) starting(id int64, now time.Time) bool {
	w.t.Helper()
	ok, err := db.TerminalSessionStarting(context.Background(), w.db, id, now)
	require.NoError(w.t, err)
	return ok
}

// A row another process's start is still placing is never launched by a
// resume (the phone's open, `session resume`) or a wake: the start that
// placed it launches it, with its brief, in its own place. Before the fix a
// second launcher ran the agent with the same session id and no brief.
func TestStartingRowIsLaunchedOnlyByItsStart(t *testing.T) {
	w := newWorld(t)
	res, err := Begin(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "the brief of #3471"})
	require.NoError(t, err)
	id := res.SessionID
	require.True(t, w.starting(id, time.Now()), "Begin's row is Starting… across processes")

	beforeReopenLaunch = func(int64) { t.Fatal("a Starting… row was launched by a reopen") }
	t.Cleanup(func() { beforeReopenLaunch = nil })
	p := w.resumePort(time.Nanosecond)
	require.ErrorIs(t, p.Resume(context.Background(), id), ErrStillStarting)
	err = p.Wake(context.Background(), id, WakeGuard{
		Admit: func(context.Context, map[int64]bool) (bool, error) {
			t.Fatal("a Starting… row reached a wake's Admit")
			return false, nil
		},
	})
	require.ErrorIs(t, err, ErrWakeStarting, "the message waits for the start's run")
	beforeReopenLaunch = nil

	require.NoError(t, Finish(context.Background(), w.deps(), id, "auto", "the brief of #3471", false))
	w.launched(id)
	assert.False(t, w.starting(id, time.Now()), "the finish ended Starting…")
	assert.Contains(t, w.stubFile("argv", id), "the brief of #3471", "the start's own launch carries the brief")

	require.NoError(t, p.Resume(context.Background(), id), "a resume now answers the start's run")
	assert.Len(t, w.list(), 1, "one run, never two")
}

// A start that fails (here its launch is refused) ends Starting… too: the
// row opens again from anywhere (Start fresh, a resume) as a failed start.
func TestAFailedStartEndsStarting(t *testing.T) {
	w := newWorld(t)
	d := w.deps()
	d.Shell = filepath.Join(w.stub, "no-such-shell")
	res, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Brief: "go"})
	require.Error(t, err)
	assert.False(t, w.starting(res.SessionID, time.Now()))
}

// A detached finish that fails before any launch, with no failure recorded
// on the row (here its place is refused before anything is read), still ends
// Starting… through its own defer: the row is not held until the mark goes
// stale.
func TestAFinishFailingBeforeItsLaunchEndsStarting(t *testing.T) {
	w := newWorld(t)
	res, err := Begin(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "go"})
	require.NoError(t, err)
	require.True(t, w.starting(res.SessionID, time.Now()))

	require.Error(t, Finish(context.Background(), w.deps(), res.SessionID, "no-such-place", "go", false))

	var failedAt sql.NullString
	require.NoError(t, w.db.QueryRowContext(context.Background(),
		`SELECT agent_failed_at FROM terminal_sessions WHERE id = ?`, res.SessionID).Scan(&failedAt))
	require.False(t, failedAt.Valid, "no failure recorded: the defer, not the launch error, ends Starting…")
	assert.False(t, w.starting(res.SessionID, time.Now()), "the finish's defer ended Starting…")
}

// A finish that never ran or died part-way (the process killed, the Mac
// restarted) leaves starting_at behind: past TerminalSessionStartingStale it
// no longer holds the row, which resumes as any other.
func TestAStaleStartingMarkNoLongerHoldsTheRow(t *testing.T) {
	w := newWorld(t)
	res, err := Begin(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "go"})
	require.NoError(t, err)
	later := time.Now().Add(db.TerminalSessionStartingStale + time.Minute)
	require.False(t, w.starting(res.SessionID, later))

	d := w.deps()
	d.Clock = func() time.Time { return later }
	d.LaunchWatch = time.Nanosecond
	p := NewPort(d, nil)
	t.Cleanup(func() { _ = p.Close() })
	require.NoError(t, p.Resume(context.Background(), res.SessionID))
	w.launched(res.SessionID)
	assert.True(t, strings.HasPrefix(w.stubFile("argv", res.SessionID), "--resume\n"), "an ordinary resume")
}
