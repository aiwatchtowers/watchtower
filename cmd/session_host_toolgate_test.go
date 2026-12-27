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
	look := func() (bool, bool) {
		t.Helper()
		can, open, err := sessionToolGate{}.Look(context.Background(), path, row, started, now, false)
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

// The host logs the gate's error: it names no path (FILES-01).
func TestToolGate_ErrorCarriesNoPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	_, _, err := sessionToolGate{}.Look(context.Background(), path, 1, time.Now(), time.Now(), false)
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
