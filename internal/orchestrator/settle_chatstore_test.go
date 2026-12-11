package orchestrator_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/orchestrator"
)

// TestOrchestratorSettle_ProbesChatstoreTurnLock: the sweep reads a turn as
// alive through the very lock file a composed turn holds
// (chatstore.TurnLockPathFor); the package keeps its own copy of the folder
// name because chatstore imports it.
func TestOrchestratorSettle_ProbesChatstoreTurnLock(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "w.db")
	d, err := db.Open(file)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('set_project_goal', '{}', 'asked', 'orchestrator', ?, ?, ?, 't1', 'executing')`,
		conv, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)

	lock, err := chatstore.TurnLockPathFor(file, conv)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o700))
	unlock, err := fsutil.LockFile(ctx, lock)
	require.NoError(t, err)
	dir, err := orchestrator.DatabaseDir(ctx, d)
	require.NoError(t, err)
	n, err := orchestrator.SettleInterrupted(ctx, d, dir)
	require.NoError(t, err)
	assert.Zero(t, n, "the turn holds chatstore's lock")
	unlock()
	n, err = orchestrator.SettleInterrupted(ctx, d, dir)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}
