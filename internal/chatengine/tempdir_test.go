package chatengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/platform"
)

// #3059: an engine with no TempDir takes the Desktop's temp folder
// (platform.SocketTempDir, also without TMPDIR), never os.TempDir()'s /tmp;
// with TMPDIR set, TMPDIR.
func TestEngineTempDirDefaultsToTheDesktops(t *testing.T) {
	t.Setenv("TMPDIR", "")
	assert.Equal(t, platform.SocketTempDir(), New(Config{}).tempDir())
	d := t.TempDir()
	t.Setenv("TMPDIR", d)
	assert.Equal(t, d, New(Config{}).tempDir())
	assert.Equal(t, "/x", New(Config{TempDir: "/x"}).tempDir(), "an explicit TempDir wins")
}

// After the upgrade a session an engine before #3059 started without TMPDIR
// still has its socket under /tmp's fallback: it is listed (reattached or
// reaped), and a conversation in both folders keeps both, current first.
func TestListSessionSocketsReadsTheLegacyTmpFallback(t *testing.T) {
	ws := "/Users/acme/wt-3059-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tmp := shortDir(t)
	legacy := filepath.Join(fallbackDir(ws, legacyTempDir), "sessions")
	current := filepath.Join(fallbackDir(ws, tmp), "sessions")
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(legacy)) })
	for _, dir := range []string{legacy, current} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	for _, f := range []string{filepath.Join(legacy, "7.sock"), filepath.Join(legacy, "8.sock"), filepath.Join(current, "8.sock")} {
		require.NoError(t, os.WriteFile(f, nil, 0o600))
	}
	assert.Equal(t, map[int64][]string{
		7: {filepath.Join(legacy, "7.sock")},
		8: {filepath.Join(current, "8.sock"), filepath.Join(legacy, "8.sock")},
	}, listSessionSockets(ws, tmp))
	assert.Len(t, sessionSocketDirs(ws, legacyTempDir), 2, "no second listing of /tmp when it is the fallback")

	e := New(Config{Workspace: ws, TempDir: tmp})
	assert.Equal(t, []string{e.sessionSocket(9), filepath.Join(legacy, "9.sock")}, e.boundSockets(9),
		"a still-starting session of an engine before #3059 is waited for under /tmp too")
}

// The legacy path joins the bind wait once its folder appears: a session
// makes that folder as it binds, so adoptWhenBound reads boundSockets on
// every poll.
func TestBoundSocketsFollowsTheLegacyFolderAppearing(t *testing.T) {
	ws := "/Users/acme/wt-3059-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	e := New(Config{Workspace: ws, TempDir: shortDir(t)})
	legacy := filepath.Join(fallbackDir(ws, legacyTempDir), "sessions")
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(legacy)) })
	assert.Equal(t, []string{e.sessionSocket(9)}, e.boundSockets(9), "no legacy folder yet")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	assert.Equal(t, []string{e.sessionSocket(9), filepath.Join(legacy, "9.sock")}, e.boundSockets(9))
}

// A stale socket left in one folder does not hide the live one in the
// next: dialFirst goes on, removing the stale file on a reattach; it says
// stale only when every path was, and a dial failure wins over stale.
func TestDialFirstGoesPastAStaleSocket(t *testing.T) {
	dir := t.TempDir()
	stale, live, broken := filepath.Join(dir, "stale.sock"), filepath.Join(dir, "live.sock"), filepath.Join(dir, "broken.sock")
	require.NoError(t, os.WriteFile(stale, nil, 0o600))
	proc := newReplayProc("", nil)
	e := New(Config{dialSession: func(_ context.Context, path string) (Process, error) {
		switch path {
		case live:
			return proc, nil
		case broken:
			return nil, errors.New("dial: permission denied")
		}
		return nil, fmt.Errorf("%w: refused", errStaleSocket)
	}})
	ctx := context.Background()

	p, err := e.dialFirst(ctx, []string{stale, live}, false)
	require.NoError(t, err)
	assert.Same(t, proc, p)
	assert.FileExists(t, stale, "the bind wait removes nothing")

	_, err = e.dialFirst(ctx, []string{stale, filepath.Join(dir, "gone.sock")}, true)
	require.ErrorIs(t, err, errStaleSocket)
	assert.NoFileExists(t, stale, "a reattach removes a stale socket")

	_, err = e.dialFirst(ctx, []string{broken, filepath.Join(dir, "gone.sock")}, false)
	require.Error(t, err)
	assert.NotErrorIs(t, err, errStaleSocket, "a session that may be live is not waited for as stale")
}

// /tmp is shared: a legacy fallback folder another user could enter, or a
// symlink in its place, is not listed, so it never decides which sockets
// the engine dials or removes.
func TestListSessionSocketsSkipsALegacyFolderThatIsNotPrivate(t *testing.T) {
	ws := "/Users/acme/wt-3059-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	tmp := shortDir(t)
	base := fallbackDir(ws, legacyTempDir)
	legacy := filepath.Join(base, "sessions")
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "7.sock"), nil, 0o600))
	require.Len(t, listSessionSockets(ws, tmp), 1, "a private legacy folder is listed")

	require.NoError(t, os.Chmod(base, 0o777))
	assert.Empty(t, listSessionSockets(ws, tmp), "a world-writable legacy folder")
	require.NoError(t, os.Chmod(base, 0o700))
	require.NoError(t, os.Chmod(legacy, 0o755))
	assert.Empty(t, listSessionSockets(ws, tmp), "a legacy sessions folder others may enter")

	require.NoError(t, os.RemoveAll(legacy))
	elsewhere := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "9.sock"), nil, 0o600))
	require.NoError(t, os.Symlink(elsewhere, legacy))
	assert.Empty(t, listSessionSockets(ws, tmp), "a symlinked legacy sessions folder")
}
