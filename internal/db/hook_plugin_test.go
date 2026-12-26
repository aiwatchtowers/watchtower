package db

import (
	"context"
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
	t.Cleanup(agentkind.KeepView())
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

// hookPluginRow is a row of an agent whose hooks a plugin of ours runs,
// running conversation ses_1.
func hookPluginRow(t *testing.T) (db *DB, wb, id int64) {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(slices.Clone(prev), agentkind.Descriptor{Kind: "newagent", HookPlugin: true})
	})
	db = openTestDB(t)
	wb, err := db.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := db.Exec(`INSERT INTO terminal_sessions (project_id, title, folder_path, kind, agent_session_id)
		VALUES (?, 's', '/tmp/acme', 'newagent', 'ses_1')`, wb)
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	return db, wb, id
}

func pluginMark(t *testing.T, db *DB, id int64) string {
	t.Helper()
	var mark string
	require.NoError(t, db.QueryRow(`SELECT COALESCE(hook_plugin_at, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&mark))
	missing, err := db.HookPluginMarkMissing(id)
	require.NoError(t, err)
	_, silent, err := SilentHookPlugin(context.Background(), db, id)
	require.NoError(t, err)
	assert.Equal(t, mark == "", missing)
	assert.Equal(t, mark == "", silent)
	return mark
}

// Every writer of the working folder leaves the plugin's mark alone, set or
// not; the clear of a run without hooks takes it, also when it is all the row
// has.
func TestHookPluginMark_CwdIsNotAMark(t *testing.T) {
	db, wb, id := hookPluginRow(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	heard := func(at time.Time) {
		t.Helper()
		landed, err := db.MarkTerminalAgentRun(id, wb, "ses_1", at, "/tmp/acme/a")
		require.NoError(t, err)
		require.True(t, landed)
		landed, err = db.SetTerminalAgentCwd(id, wb, "ses_1", "/tmp/acme/b", at.Add(time.Second))
		require.NoError(t, err)
		require.True(t, landed)
		landed, err = db.SetTerminalAgentState(id, wb, "ses_1", "working", at.Add(2*time.Second), "", nil, true, AgentOrder{Cwd: "/tmp/acme/c"})
		require.NoError(t, err)
		require.True(t, landed)
		cwd, err := db.TerminalAgentCwd(id)
		require.NoError(t, err)
		require.Equal(t, "/tmp/acme/c", cwd.Path)
		require.True(t, cwd.At.Equal(at.Add(2*time.Second)))
	}
	heard(now)
	assert.Empty(t, pluginMark(t, db, id))

	at := now.Add(3 * time.Second)
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", at, ""))
	require.Equal(t, AgentStateStamp(at), pluginMark(t, db, id))
	heard(now.Add(10 * time.Second))
	assert.Equal(t, AgentStateStamp(at), pluginMark(t, db, id))

	cleared, err := db.ClearTerminalAgentState(id, wb, "ses_1")
	require.NoError(t, err)
	assert.True(t, cleared)
	assert.Empty(t, pluginMark(t, db, id))
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", at, ""))
	require.NotEmpty(t, pluginMark(t, db, id))
	cleared, err = db.ClearTerminalAgentState(id, wb, "ses_1")
	require.NoError(t, err)
	assert.True(t, cleared, "the mark alone is something to clear")
	assert.Empty(t, pluginMark(t, db, id))
}

// The mark is the run's own: a hook stamped before the run's start sets
// nothing, nor does another conversation's or workbench's; one stamped at or
// after it does, the first one wins, and the next run starts without it.
func TestHookPluginMark_LateHook(t *testing.T) {
	db, wb, id := hookPluginRow(t)
	start := time.Now().UTC().Truncate(time.Millisecond)
	record := func(workbench int64, session string, at time.Time, cwd string) string {
		t.Helper()
		require.NoError(t, db.RecordHookPluginHeartbeat(id, workbench, session, at, cwd))
		return pluginMark(t, db, id)
	}
	require.NotEmpty(t, record(wb, "ses_1", start.Add(-time.Minute), "/tmp/acme/old"))
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", start))
	assert.Empty(t, pluginMark(t, db, id), "a new run")

	assert.Empty(t, record(wb, "ses_1", start.Add(-time.Millisecond), "/tmp/acme/late"), "a hook of the run before")
	assert.Empty(t, record(wb, "ses_2", start.Add(time.Second), "/tmp/acme/late"), "another conversation")
	assert.Empty(t, record(wb+1, "ses_1", start.Add(time.Second), "/tmp/acme/late"), "another workbench")
	cwd, err := db.TerminalAgentCwd(id)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/acme/old", cwd.Path)

	first := AgentStateStamp(start)
	assert.Equal(t, first, record(wb, "ses_1", start, "/tmp/acme/new"))
	assert.Equal(t, first, record(wb, "ses_1", start.Add(time.Second), "/tmp/acme/second"), "the first hook wins")
	cwd, err = db.TerminalAgentCwd(id)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/acme/new", cwd.Path)
	assert.True(t, cwd.At.Equal(start))
}

// A folder heard later than the hook that sets the mark stays.
func TestHookPluginMarkKeepsTheNewerFolder(t *testing.T) {
	db, wb, id := hookPluginRow(t)
	start := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", start))
	_, err := db.SetTerminalAgentCwd(id, wb, "ses_1", "/tmp/acme/newer", start.Add(2*time.Second))
	require.NoError(t, err)
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", start.Add(time.Second), "/tmp/acme/older"))
	assert.Equal(t, AgentStateStamp(start.Add(time.Second)), pluginMark(t, db, id))
	cwd, err := db.TerminalAgentCwd(id)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/acme/newer", cwd.Path)
	assert.True(t, cwd.At.Equal(start.Add(2*time.Second)))
}

// A row being deleted gets no mark and no folder, and no hook is told to write
// one; nor for a row that is gone or already marked.
func TestHookPluginMarkSkipsARowBeingDeleted(t *testing.T) {
	db, wb, id := hookPluginRow(t)
	at := time.Now()
	missing := func(row int64) bool {
		t.Helper()
		m, err := db.HookPluginMarkMissing(row)
		require.NoError(t, err)
		return m
	}
	stored := func() (mark, cwd string) {
		t.Helper()
		require.NoError(t, db.QueryRow(`SELECT COALESCE(hook_plugin_at, ''), COALESCE(agent_cwd, '')
			FROM terminal_sessions WHERE id = ?`, id).Scan(&mark, &cwd))
		return mark, cwd
	}
	require.True(t, missing(id))
	assert.False(t, missing(id+1), "gone")
	require.NoError(t, db.RecordHookPluginHeartbeat(id+1, wb, "ses_1", at, "/tmp/acme"))

	_, err := db.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?`, id)
	require.NoError(t, err)
	assert.False(t, missing(id), "being deleted")
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", at, "/tmp/acme"))
	mark, cwd := stored()
	assert.Empty(t, mark+cwd)

	_, err = db.Exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?`, id)
	require.NoError(t, err)
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", at, "/tmp/acme"))
	mark, _ = stored()
	assert.Equal(t, AgentStateStamp(at), mark)
	assert.False(t, missing(id), "marked")
}
