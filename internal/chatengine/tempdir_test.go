package chatengine

import (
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
// reaped), and a conversation in both folders keeps the current one.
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
	assert.Equal(t, map[int64]string{
		7: filepath.Join(legacy, "7.sock"),
		8: filepath.Join(current, "8.sock"),
	}, listSessionSockets(ws, tmp))
	assert.Len(t, sessionSocketDirs(ws, legacyTempDir), 2, "no second listing of /tmp when it is the fallback")
}
