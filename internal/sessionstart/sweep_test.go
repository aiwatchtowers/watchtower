package sessionstart

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
)

// A deleted session's folder goes at the daemon's next start, also one a
// launch left half-written; a live session's stays, and so does everything
// PrepareSession did not make and everything a link in the folder names.
func TestOpenCodeSessionConfigCleanup(t *testing.T) {
	w := newWorld(t)
	w.preparedDeps()
	owner := filepath.Join(os.Getenv("HOME"), ".config", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Join(owner, "skills"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(owner, "skills", "mine.md"), []byte("mine"), 0o600))
	ws := filepath.Dir(w.dbPath)
	live := w.existingSession(w.target("Live"))
	const gone, half, held = 9001, 9002, 9003
	for _, row := range []int64{live, gone, held} {
		_, err := PrepareSession(context.Background(), string(opencode.ID), harness.PrepareInput{
			Workspace: ws, Row: row, SessionID: harness.SessionIDFormatOf(opencode.ID).New(), HookBinary: "/opt/watchtower",
		}, w.wb)
		require.NoError(t, err)
	}
	require.FileExists(t, filepath.Join(w.sessionDir(gone), "skills", "mine.md"))
	sessions := filepath.Join(ws, "sessions")
	require.NoError(t, os.MkdirAll(filepath.Join(sessions, "9002", "opencode", "plugins"), 0o700))
	other := []string{"notes", "007", "-1"}
	for _, name := range other {
		require.NoError(t, os.Mkdir(filepath.Join(sessions, name), 0o700))
	}
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(sessions, "9004")))
	unlock, err := fsutil.LockFile(context.Background(), filepath.Join(sessions, "9003", "prepare.lock"))
	require.NoError(t, err)

	n, err := SweepSessionDirs(context.Background(), w.db, ws)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.NoDirExists(t, filepath.Join(sessions, "9001"))
	assert.NoDirExists(t, filepath.Join(sessions, "9002"))
	assert.FileExists(t, filepath.Join(w.sessionDir(live), "opencode.json"))
	assert.FileExists(t, filepath.Join(w.sessionDir(held), "opencode.json"), "a launch is writing it")
	for _, name := range append(other, "9004") {
		_, err := os.Lstat(filepath.Join(sessions, name))
		assert.NoError(t, err, name)
	}
	assert.DirExists(t, outside)
	assert.FileExists(t, filepath.Join(owner, "skills", "mine.md"))

	unlock()
	n, err = SweepSessionDirs(context.Background(), w.db, ws)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

// A database that cannot be read, a missing folder and a sessions entry that
// is a link remove nothing.
func TestSweepSessionDirs_RemovesNothingWhenUnsure(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	n, err := SweepSessionDirs(context.Background(), w.db, ws)
	require.NoError(t, err)
	assert.Zero(t, n)

	elsewhere := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(elsewhere, "9001"), 0o700))
	linked := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(linked, "sessions")))
	_, err = SweepSessionDirs(context.Background(), w.db, linked)
	require.Error(t, err)
	assert.DirExists(t, filepath.Join(elsewhere, "9001"))

	dir := filepath.Join(ws, "sessions", "9001")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = SweepSessionDirs(ctx, w.db, ws)
	require.Error(t, err)
	assert.DirExists(t, dir)
}
