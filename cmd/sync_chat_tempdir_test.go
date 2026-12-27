package cmd

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/policy/policytest"
)

// desktopTempDir is the Desktop's NSTemporaryDirectory() in a process without
// TMPDIR (the per-user folder), read through getconf, not the code under test.
func desktopTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only: the Desktop's temp folder")
	}
	out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

// longWorkspaceHome points HOME at a folder deep enough that the
// workspace's chat.sock does not fit sun_path, so it takes the temp fallback.
func longWorkspaceHome(t *testing.T) *config.Config {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "chl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home := filepath.Join(base, strings.Repeat("h", 80))
	require.NoError(t, os.MkdirAll(home, 0o700))
	t.Setenv("HOME", home)
	t.Setenv(hub.EnvHubDir, filepath.Join(base, "h"))
	t.Setenv(hub.EnvTestWorkspace, "acme")
	cfg := &config.Config{ActiveWorkspace: "acme"}
	require.Greater(t, len(filepath.Join(cfg.WorkspaceDir(), chatengine.SocketName)), 103, "the workspace must take the fallback")
	return cfg
}

// #3059: a daemon or CLI run inside a hosted agent session has no TMPDIR.
// The daemon then serves chat.sock's fallback where the Desktop computes it
// (NSTemporaryDirectory(): the per-user folder), never under /tmp.
func TestSyncDaemon_ChatSockFallbackWithoutTMPDIRIsTheDesktops(t *testing.T) {
	desktop := desktopTempDir(t)
	policytest.Set(t, nil)
	cfg := longWorkspaceHome(t)
	t.Setenv("TMPDIR", "")
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	want := chatengine.SocketPath(cfg.WorkspaceDir(), desktop)
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(want)) })

	var buf bytes.Buffer
	err = withChatAndHub(context.Background(), cfg, database, nil, notifyPhones{}, nil, nil, log.New(&buf, "", 0), func() error {
		conn, _, err := chatengine.Dial(context.Background(), want)
		if err != nil {
			return err
		}
		return conn.Close()
	})
	require.NoError(t, err, buf.String())
	assert.Contains(t, buf.String(), "chat: serving chat.sock")
	_, err = os.Stat(chatengine.SocketPath(cfg.WorkspaceDir(), "/tmp"))
	assert.True(t, errors.Is(err, fs.ErrNotExist), "a chat.sock under /tmp: %v", err)
}

// The CLI side of #3059: `chat shutdown` (and the owner's `sync stop`) run
// without TMPDIR ask chat.sock at the Desktop's path and reap the session
// sockets under the Desktop's folder; with TMPDIR set, under TMPDIR.
func TestShutdownChat_TempDirIsTheDesktops(t *testing.T) {
	for _, tc := range []struct {
		name, tmpdir string
		want         func(t *testing.T) string
	}{
		{"without TMPDIR", "", desktopTempDir},
		{"with TMPDIR", "/tmp/wt-3059-x", func(*testing.T) string { return "/tmp/wt-3059-x" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want(t)
			cfg := &config.Config{ActiveWorkspace: "acme"}
			t.Setenv("HOME", t.TempDir())
			t.Setenv("TMPDIR", tc.tmpdir)
			prevReq, prevReap := requestChatShutdown, shutdownChatSessions
			t.Cleanup(func() { requestChatShutdown, shutdownChatSessions = prevReq, prevReap })
			var asked, reapedIn string
			requestChatShutdown = func(_ context.Context, path string) error {
				asked = path
				return errors.New("no daemon")
			}
			shutdownChatSessions = func(_ context.Context, _, tmp string) error {
				reapedIn = tmp
				return nil
			}
			require.NoError(t, shutdownChat(cfg))
			assert.Equal(t, chatengine.SocketPath(cfg.WorkspaceDir(), want), asked)
			assert.Equal(t, want, reapedIn)
		})
	}
}
