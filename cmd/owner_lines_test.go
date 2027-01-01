package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/config"
)

// Both closes, close_session's and the twin's after a merge, save the owner's
// lines from the agent's own transcript.
func TestOrchestratorToolDeps_SaveLines(t *testing.T) {
	fx := newOrchestratorFx(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	id := newGoalSession(t, fx, fx.target)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
		time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), id)
	require.NoError(t, err)
	dir := filepath.Join(home, ".claude", "projects", agentfiles.Slug("/tmp/acme"))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "uuid.jsonl"), []byte(`{"type":"user","uuid":"u1","timestamp":"`+
		time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)+`","message":{"role":"user","content":"do not merge yet"}}`+"\n"), 0o600))

	deps := orchestratorToolDeps(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	require.NotNil(t, deps.SaveLines)
	require.NoError(t, deps.SaveLines(context.Background(), id, false))
	_, lines, err := fx.d.OwnerSessionSaved(id)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	assert.Equal(t, "do not merge yet", lines[0].Text)

	// Killed in a turn, its transcript gone: no session host runs, so no turn
	// does, and the loss holds no close.
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET agent_state = 'working', agent_state_at = ? WHERE id = ?`,
		time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05.000Z"), id)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "uuid.jsonl")))
	require.NoError(t, deps.SaveLines(context.Background(), id, false))
	s, _, err := fx.d.OwnerSessionSaved(id)
	require.NoError(t, err)
	assert.False(t, s.Conversations["uuid"].GoneAt.IsZero())
}
