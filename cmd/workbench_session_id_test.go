package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness/opencode"
)

// A hook finds its row by the id format of the row's own agent, and nothing
// looser: a UUID never names an OpenCode row and an OpenCode id never names a
// Claude or Codex one, even when the column holds it. Text that is no id of
// any agent stays an error.
func TestHookSessionRow_IDFormatPerAgent(t *testing.T) {
	database, _, row, _ := preparedLaunchRow(t, string(opencode.ID))
	stored, err := database.GetTerminalSession(row)
	require.NoError(t, err)
	wb := stored.WorkbenchID.Int64
	set := func(kind, id string) {
		_, err := database.Exec(`UPDATE terminal_sessions SET kind = ?, agent_session_id = ? WHERE id = ?`, kind, id, row)
		require.NoError(t, err)
	}
	const uuid = "00000000-0000-4000-8000-0000000000e1"
	for _, tc := range []struct {
		kind, stored, sent string
		found, fails       bool
	}{
		{kind: "opencode", stored: openCodeSession, sent: openCodeSession, found: true},
		{kind: "opencode", stored: uuid, sent: uuid},
		{kind: "opencode", stored: openCodeSession, sent: strings.ToLower(openCodeSession)},
		{kind: "opencode", stored: openCodeSession, sent: openCodeSession + "/..", fails: true},
		{kind: "opencode", stored: "", sent: "", fails: true},
		{kind: "claude", stored: uuid, sent: uuid, found: true},
		{kind: "codex", stored: uuid, sent: uuid, found: true},
		{kind: "claude", stored: openCodeSession, sent: openCodeSession, fails: true},
		{kind: "codex", stored: openCodeSession, sent: openCodeSession, fails: true},
		{kind: "claude", stored: uuid, sent: strings.ToUpper(uuid), fails: true},
	} {
		set(tc.kind, tc.stored)
		got, err := hookSessionRow(database, row, wb, tc.sent)
		assert.Equal(t, tc.fails, err != nil, "%+v: %v", tc, err)
		assert.Equal(t, tc.found, got != nil, "%+v", tc)
	}

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	in := hookEvent{Event: "SubagentStart", SessionID: openCodeSession, AgentID: "a1"}
	set("opencode", openCodeSession)
	require.NoError(t, recordAgentTurn(database, row, wb, in, at, agentkind.Kind(opencode.ID), hookLockWait{}))
	for _, k := range []agentkind.Kind{agentkind.Claude, agentkind.Codex} {
		require.ErrorContains(t, recordAgentTurn(database, row, wb, in, at, k, hookLockWait{}), "no session id", k)
	}
}
