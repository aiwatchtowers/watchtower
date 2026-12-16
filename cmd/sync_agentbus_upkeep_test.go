package cmd

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

type upkeepWorld struct {
	d    *db.DB
	wb   int64
	now  time.Time
	runs map[int64]bool
	err  error
	logs []string
	// onRead, when set, runs inside the live read (a launch racing it).
	onRead func()
}

func newUpkeepWorld(t *testing.T) *upkeepWorld {
	t.Helper()
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return &upkeepWorld{d: d, wb: wb, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC), runs: map[int64]bool{}}
}

func (w *upkeepWorld) upkeep() func(context.Context, time.Time) {
	return agentBusUpkeep(w.d, func(context.Context) (map[int64]bool, error) {
		if w.onRead != nil {
			w.onRead()
		}
		return w.runs, w.err
	},
		func(f string, a ...any) { w.logs = append(w.logs, fmt.Sprintf(f, a...)) })
}

// quietHolder is a session last active two days ago holding claim key.
func (w *upkeepWorld) quietHolder(t *testing.T, key string) int64 {
	t.Helper()
	old := w.now.Add(-48 * time.Hour)
	res, err := w.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, agent_state_at, last_active_at)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?, ?)`, w.wb, db.AgentStateStamp(old), old.Format(time.RFC3339))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = w.d.Exec(`INSERT INTO session_claims (workbench_id, key, session_id) VALUES (?, ?, ?)`, w.wb, key, id)
	require.NoError(t, err)
	return id
}

func (w *upkeepWorld) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, w.d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// The minute step sweeps stale claims against the live runs (a live quiet
// holder keeps its claim); a live read that fails skips the sweep with one
// line and the next minute retries it.
func TestSyncAgentBusUpkeep_SweepsStaleClaimsEveryMinute(t *testing.T) {
	w := newUpkeepWorld(t)
	stale := w.quietHolder(t, "FILE:a.go")
	live := w.quietHolder(t, "FILE:b.go")
	w.runs[live] = true
	w.err = errors.New("host down")
	up := w.upkeep()

	up(t.Context(), w.now)
	assert.Equal(t, 2, w.count(t, "session_claims"), "an unknown live set releases nothing")
	require.Len(t, w.logs, 1)
	assert.Contains(t, w.logs[0], "host down")

	w.err = nil
	up(t.Context(), w.now.Add(30*time.Second))
	assert.Equal(t, 2, w.count(t, "session_claims"), "the sweep waits for its next minute")
	assert.Len(t, w.logs, 1, "nothing ran, nothing logged")

	up(t.Context(), w.now.Add(time.Minute))
	var holder int64
	require.NoError(t, w.d.QueryRow(`SELECT session_id FROM session_claims`).Scan(&holder))
	assert.Equal(t, live, holder, "the stale holder %d lost its claim, the live one kept it", stale)
	assert.Len(t, w.logs, 1)
}

// A quiet holder launched while the live set is read (its row touched by
// the launch, its run not yet in the host's answer) keeps its claim: the
// sweep's clock is the tick's, taken before the read.
func TestSyncAgentBusUpkeep_HolderLaunchedDuringTheLiveReadKeepsItsClaim(t *testing.T) {
	w := newUpkeepWorld(t)
	holder := w.quietHolder(t, "FILE:a.go")
	w.onRead = func() {
		_, err := w.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`,
			w.now.Add(time.Second).Format(time.RFC3339), holder)
		require.NoError(t, err)
	}
	w.upkeep()(t.Context(), w.now)
	assert.Equal(t, 1, w.count(t, "session_claims"))
	assert.Empty(t, w.logs)
}

// The hour step prunes channel posts past retention; a failure logs one
// line, never panics or stops the step from running again an hour later.
func TestSyncAgentBusUpkeep_PrunesChannelsEveryHour(t *testing.T) {
	w := newUpkeepWorld(t)
	_, err := w.d.Exec(`INSERT INTO channel_posts (workbench_id, channel, text, created_at) VALUES
		(?, 'bench', 'old', '2026-10-01T00:00:00Z'), (?, 'bench', 'new', '2026-12-13T11:00:00Z')`, w.wb, w.wb)
	require.NoError(t, err)
	up := w.upkeep()

	up(t.Context(), w.now)
	assert.Equal(t, 1, w.count(t, "channel_posts"), "the post past retention is gone")
	assert.Empty(t, w.logs)

	_, err = w.d.Exec(`DROP TABLE channel_posts`)
	require.NoError(t, err)
	up(t.Context(), w.now.Add(30*time.Minute))
	assert.Empty(t, w.logs, "the prune waits for its next hour")
	up(t.Context(), w.now.Add(time.Hour))
	require.Len(t, w.logs, 1)
	assert.Contains(t, w.logs[0], "channel retention")
}
