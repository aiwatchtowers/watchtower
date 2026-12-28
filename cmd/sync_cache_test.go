package cmd

import (
	"context"
	"io"
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/macload"
	"watchtower/internal/sqlcipher"
	"watchtower/internal/tower"
)

// fixedKeySource gives every directory one fixed test key (x'00…01', a test
// literal, never a real key).
type fixedKeySource struct{}

func (fixedKeySource) key() []byte { return append(make([]byte, sqlcipher.KeyLen-1), 0x01) }

func (s fixedKeySource) Existing(string) ([]byte, error) { return s.key(), nil }
func (s fixedKeySource) ForNew(string) ([]byte, error)   { return s.key(), nil }

// TestSyncDaemon_SetsDaemonCacheBudget: the daemon gives its encrypted
// watchtower.db handle the daemon cache budget (spec §5.5's daemon row),
// where Open left the one-off command budget.
func TestSyncDaemon_SetsDaemonCacheBudget(t *testing.T) {
	_, configPath := workspaceInitHome(t)
	_, err := initWorkspace(configPath, "", "default", false)
	require.NoError(t, err)
	cfg, err := config.Load(configPath)
	require.NoError(t, err)

	prev := db.SetKeySource(fixedKeySource{})
	t.Cleanup(func() { db.SetKeySource(prev) })
	path := cfg.DBPath()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		require.NoError(t, removeIfExists(p))
	}
	db.LeaveTestFileUnseeded(path)
	database, err := db.Open(path)
	require.NoError(t, err)
	defer database.Close()
	require.True(t, database.Keyed(), "the workspace database is encrypted")
	require.Equal(t, db.CacheCommand, database.CacheBudget(), "Open's budget")

	origChat, origHub := startChatEngineFn, startGoHubFn
	t.Cleanup(func() { startChatEngineFn, startGoHubFn = origChat, origHub })
	startChatEngineFn = func(context.Context, *config.Config, func() bool, *log.Logger) (*chatengine.Engine, func()) {
		return nil, func() {}
	}
	startGoHubFn = func(context.Context, *config.Config, *db.DB, *tower.Tower, notifyPhones, *macload.Service, *chatengine.Engine, *log.Logger) func() {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, runSyncDaemon(ctx, cfg, database, log.New(io.Discard, "", 0), nil))
	require.Equal(t, db.CacheDaemon, database.CacheBudget())
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
