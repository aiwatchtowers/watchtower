package db

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
)

// A run marks only the row it was launched for. One that is gone, is being
// deleted, runs another conversation now or has no plugin of ours is an
// error, and the row keeps what it has.
func TestStartHookPluginRunMarksItsOwnRowOnly(t *testing.T) {
	prev := agentkind.Registry()
	t.Cleanup(func() { agentkind.SetView(func() []agentkind.Descriptor { return prev }) })
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(slices.Clone(prev), agentkind.Descriptor{Kind: "newagent", HookPlugin: true})
	})
	db := openTestDB(t)
	wb, err := db.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := db.Exec(`INSERT INTO terminal_sessions (project_id, title, folder_path, kind, agent_session_id, agent_state)
		VALUES (?, 's', '/tmp/acme', 'newagent', 'ses_1', 'working')`, wb)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	state := func() string {
		var s string
		require.NoError(t, db.QueryRow(`SELECT COALESCE(agent_state, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&s))
		return s
	}
	set := func(sql string) {
		_, err := db.Exec(`UPDATE terminal_sessions SET `+sql+` WHERE id = ?`, id)
		require.NoError(t, err)
	}
	now := time.Now()

	require.Error(t, db.StartHookPluginRun(id+1, "ses_1", now), "no such row")
	require.Error(t, db.StartHookPluginRun(id, "ses_2", now), "another conversation")
	set(`delete_requested_at = '2026-01-01T00:00:00Z'`)
	require.Error(t, db.StartHookPluginRun(id, "ses_1", now), "being deleted")
	set(`delete_requested_at = NULL, kind = 'claude'`)
	require.Error(t, db.StartHookPluginRun(id, "ses_1", now), "no plugin")
	set(`kind = 'newagent'`)
	assert.Equal(t, "working", state())

	require.NoError(t, db.StartHookPluginRun(id, "ses_1", now))
	assert.Empty(t, state())

	issue := func() string {
		var s string
		require.NoError(t, db.QueryRow(`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&s))
		return s
	}
	require.NoError(t, db.MarkHookPluginLost(id, wb, "ses_1", now.Add(-time.Second)))
	require.NoError(t, db.MarkHookPluginLost(id, wb, "ses_2", now.Add(time.Second)))
	set(`kind = 'claude'`)
	require.NoError(t, db.MarkHookPluginLost(id, wb, "ses_1", now.Add(time.Second)))
	set(`kind = 'newagent'`)
	assert.Empty(t, state()+issue(), "an earlier run, another conversation, no plugin: nothing is lost")
	require.NoError(t, db.MarkHookPluginLost(id, wb, "ses_1", now.Add(time.Second)))
	assert.Equal(t, "working unreadable", state()+" "+issue())
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", now.Add(2*time.Second)))
	assert.Empty(t, state()+issue(), "the next run is watched again")
}
