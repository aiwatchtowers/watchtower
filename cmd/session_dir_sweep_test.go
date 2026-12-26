package cmd

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionstart"
)

// The daemon removes a deleted session's folder at its start and then every
// period — a Desktop delete's folder goes within one — and stops at its
// stop; a folder whose launch still runs stays.
func TestSweepSessionDirs_EveryPeriod(t *testing.T) {
	ws := t.TempDir()
	database, err := db.Open(filepath.Join(ws, "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	folder := func(row string) string { return filepath.Join(ws, "sessions", row) }
	require.NoError(t, os.MkdirAll(folder("9001"), 0o700))
	require.NoError(t, os.MkdirAll(folder("9003"), 0o700))
	live := func(context.Context) (map[int64]time.Time, error) { return map[int64]time.Time{9003: {}}, nil }
	var logs bytes.Buffer
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			sweepSessionDirs(ctx, database, ws, sessionstart.LiveRows(live), log.New(&logs, "", 0), time.Minute)
		}()
		synctest.Wait()
		assert.NoDirExists(t, folder("9001"), "at the start")
		require.NoError(t, os.MkdirAll(folder("9002"), 0o700))
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.NoDirExists(t, folder("9002"), "one period later")
		assert.DirExists(t, folder("9003"), "its launch still runs")
		cancel()
		<-done
	})
	assert.Contains(t, logs.String(), "removed 1 folder(s)")
}
