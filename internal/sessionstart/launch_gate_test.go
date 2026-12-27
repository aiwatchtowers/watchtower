package sessionstart

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/workbenchfolders"
)

// notLaunchableKind is a registered session agent whose launch is not built
// yet (harness.LaunchPending): a fake each test registers.
const notLaunchableKind = harnesstest.LaunchPendingID

// TestStartRefusesANotLaunchableAgent: a start naming an agent whose launch
// is not built is refused as not available yet, writes no row and launches
// nothing.
func TestStartRefusesANotLaunchableAgent(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	require.Error(t, agentkind.Kind(notLaunchableKind).LaunchError(), "the fixture kind must be registered and pending")
	w := newWorld(t)
	_, err := Start(context.Background(), w.deps(), handlers.StartRequest{
		Workbench: w.wb, Target: ptr(w.target("Ship it")), Agent: notLaunchableKind, Place: "folder",
	})
	require.ErrorContains(t, err, "not available yet")
	assert.Zero(t, w.sessionCount())
}

// TestStartRefusesANotLaunchableDefault: a default agent no start can run
// (a hand-edited config) is refused as an unknown one is, never run as
// Claude Code (harness modules spec P1).
func TestStartRefusesANotLaunchableDefault(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	w := newWorld(t)
	d := w.deps()
	d.DefaultAgent = func() agentkind.Kind { return notLaunchableKind }
	_, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(w.target("Ship it"))})
	require.ErrorContains(t, err, "not available yet")
	assert.Zero(t, w.sessionCount())
}

// TestReopenRefusesANotLaunchableRow: open_existing on a target whose
// latest session is of a kind not launchable yet is refused; nothing runs
// and no row is added.
func TestReopenRefusesANotLaunchableRow(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	w := newWorld(t)
	tid := w.target("Ship it")
	res, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, target_id, kind, title, folder_path, last_active_at)
		VALUES (?, ?, ?, 'Pending', ?, '2999-01-01T00:00:00Z')`, w.wb, tid, notLaunchableKind, w.folder)
	require.NoError(t, err)
	row, _ := res.LastInsertId()

	_, err = Start(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.ErrorContains(t, err, "not available yet")
	assert.Equal(t, 1, w.sessionCount(), "no new row")
	_, live := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, live, "nothing launched")
}

// TestFinishRefusesANotLaunchableRow: Finish of a row of a kind not
// launchable yet launches nothing.
func TestFinishRefusesANotLaunchableRow(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	w := newWorld(t)
	res, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
		VALUES (?, ?, 'Pending', ?)`, w.wb, notLaunchableKind, w.folder)
	require.NoError(t, err)
	row, _ := res.LastInsertId()
	err = Finish(context.Background(), w.deps(), row, "auto", "", false)
	require.ErrorContains(t, err, "not available yet")
	_, live := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, live, "nothing launched")
}

// P9: a start Watchman makes of agy is refused by name; the owner's is not.
// The check itself, as agy has no launch yet and is refused before it.
func TestWatchmanStartsNoAgySession(t *testing.T) {
	var refusal *workbenchfolders.Refusal
	require.ErrorAs(t, checkGuarded(WithWatchmanStart(t.Context()), "agy"), &refusal)
	assert.Equal(t, CodeAgentUnguarded, refusal.Code)
	assert.Equal(t, "agy", refusal.Agent)
	require.NoError(t, checkGuarded(t.Context(), "agy"))
}
