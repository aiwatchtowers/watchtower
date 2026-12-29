package cmd

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// The host's held Return goes by the delivery check's own rules: an open tool
// call holds it, the exit's clear ends the calls opened before it, and a
// session that is gone takes none.
func TestToolGate_LooksAndEnds(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	path := dbPathOf(t, database)
	storeCodexState(t, database, pid, row, codexTUISession, agentStateWorking)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(now), row)
	require.NoError(t, err)
	started := now.Add(-time.Minute)
	hold, err := sessionToolGate{}.Open(path, row)
	require.NoError(t, err)
	t.Cleanup(hold.Close)
	look := func() (bool, bool) {
		t.Helper()
		can, open, err := hold.Look(context.Background(), started, now, false)
		require.NoError(t, err)
		return can, open
	}
	can, open := look()
	assert.True(t, can)
	assert.False(t, open)

	require.NoError(t, database.ApplyToolChange(row, db.ToolChange{Op: db.ToolOpen, Conversation: "a", Step: "1"}, now))
	can, open = look()
	assert.False(t, can)
	assert.True(t, open)

	require.NoError(t, sessionToolGate{}.Ended(path, row, now.Add(time.Second)))
	can, open = look()
	assert.True(t, can)
	assert.False(t, open)

	_, err = database.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, row)
	require.NoError(t, err)
	can, open = look()
	assert.False(t, can)
	assert.False(t, open)
}

// One handle serves the whole hold and Close gives it back. A call no hook
// could record holds the Return until the hold records it.
func TestToolGate_HoldRecordsKeptCallsAndCloses(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	path := dbPathOf(t, database)
	storeCodexState(t, database, pid, row, codexTUISession, agentStateWorking)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := database.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(now), row)
	require.NoError(t, err)
	hold, err := sessionToolGate{}.Open(path, row)
	require.NoError(t, err)
	require.NoError(t, db.KeepToolChange(path, row, "codex", db.ToolChange{Op: db.ToolOpen, Conversation: "a", Step: "1"}, now))
	look := func() (bool, bool, error) { return hold.Look(context.Background(), now.Add(-time.Minute), now, false) }
	can, open, err := look()
	require.NoError(t, err)
	assert.False(t, can)
	assert.True(t, open)

	require.NoError(t, hold.CatchUp())
	assert.Empty(t, db.ToolsUnrecorded(path, row))
	require.NoError(t, database.ApplyToolChange(row, db.ToolChange{Op: db.ToolClose, Conversation: "a", Step: "1"}, now))
	can, open, err = look()
	require.NoError(t, err)
	assert.True(t, can)
	assert.False(t, open)

	hold.Close()
	_, _, err = look()
	assert.Error(t, err, "the hold's handle is closed")
}

// The host logs the gate's error: it names no path (FILES-01).
func TestToolGate_ErrorCarriesNoPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	_, err := sessionToolGate{}.Open(path, 1)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "missing.db")
	err = sessionToolGate{}.Ended(path, 1, time.Now())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "missing.db")
}

// An interrupt sends no hook: the pull that ends the turn closes its own
// conversation's calls. A subagent's stay, as does a call opened after it.
func TestToolWindow_PulledInterruptClosesTheConversation(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	storeCodexState(t, database, pid, row, codexTUISession, agentStateWorking)
	at := time.Now().UTC().Truncate(time.Millisecond)
	open := func(conversation, step string, opened time.Time) {
		t.Helper()
		require.NoError(t, database.ApplyToolChange(row, db.ToolChange{Op: db.ToolOpen, Conversation: conversation, Step: step}, opened))
	}
	stored := func() (s string) {
		t.Helper()
		require.NoError(t, database.QueryRow(`SELECT COALESCE(agent_open_tools, '') FROM terminal_sessions WHERE id = ?`, row).Scan(&s))
		return s
	}
	pull := db.CodexWatchRow{ID: row, WorkbenchID: pid, Kind: "codex", SessionID: codexTUISession}
	open(codexTUISession, "1", at.Add(-time.Second))
	open("subagent", "2", at.Add(-time.Second))
	require.NoError(t, recordCodexPull(database, pull, sessionfeed.Turn{Aborted: true, At: at}))
	assert.NotContains(t, stored(), codexTUISession)
	assert.Contains(t, stored(), "subagent")

	open(codexTUISession, "3", at.Add(time.Second))
	require.NoError(t, recordCodexPull(database, pull, sessionfeed.Turn{Aborted: true, At: at}))
	assert.Contains(t, stored(), codexTUISession)
}

// A close that fails is tried again: the row keeps `working` until it goes,
// so the watch reads the same turn on its next tick.
func TestToolWindow_FailedCloseIsRetried(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	storeCodexState(t, database, pid, row, codexTUISession, agentStateWorking)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(time.Second)
	require.NoError(t, database.ApplyToolChange(row, db.ToolChange{Op: db.ToolOpen, Conversation: codexTUISession, Step: "1"}, at.Add(-time.Second)))
	read := func() (state, tools string) {
		t.Helper()
		require.NoError(t, database.QueryRow(`SELECT agent_state, COALESCE(agent_open_tools, '') FROM terminal_sessions WHERE id = ?`, row).Scan(&state, &tools))
		return state, tools
	}
	_, err := database.Exec(`CREATE TRIGGER test_no_close BEFORE UPDATE OF agent_open_tools ON terminal_sessions
		BEGIN SELECT RAISE(ABORT, 'test: refused'); END`)
	require.NoError(t, err)
	pull := db.CodexWatchRow{ID: row, WorkbenchID: pid, Kind: "codex", SessionID: codexTUISession}
	require.Error(t, recordCodexPull(database, pull, sessionfeed.Turn{Aborted: true, At: at}))
	state, _ := read()
	assert.Equal(t, agentStateWorking, state, "a `waiting` row is never read again")

	_, err = database.Exec(`DROP TRIGGER test_no_close`)
	require.NoError(t, err)
	require.NoError(t, recordCodexPull(database, pull, sessionfeed.Turn{Aborted: true, At: at}))
	state, tools := read()
	assert.Equal(t, agentStateWaiting, state)
	assert.NotContains(t, tools, codexTUISession)
}

// A file older than the column still ends an aborted turn.
func TestToolWindow_AbortOnAFileWithoutTheColumn(t *testing.T) {
	database, pid, row := codexRowFixture(t, codexTUISession)
	storeCodexState(t, database, pid, row, codexTUISession, agentStateWorking)
	_, err := database.Exec(`ALTER TABLE terminal_sessions DROP COLUMN agent_open_tools`)
	require.NoError(t, err)
	pull := db.CodexWatchRow{ID: row, WorkbenchID: pid, Kind: "codex", SessionID: codexTUISession}
	require.NoError(t, recordCodexPull(database, pull, sessionfeed.Turn{Aborted: true, At: time.Now().UTC().Add(time.Second)}))
	var state string
	require.NoError(t, database.QueryRow(`SELECT agent_state FROM terminal_sessions WHERE id = ?`, row).Scan(&state))
	assert.Equal(t, agentStateWaiting, state)
}
