package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/macload"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

func TestMacLoadSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	loads := 0
	var logs bytes.Buffer
	s := macLoadSwitch{path: path, now: time.Now, logf: log.New(&logs, "", 0).Printf, load: func(p string) (*config.Config, error) {
		loads++
		return config.Load(p)
	}}
	write := func(text string) {
		t.Helper()
		// A new file each time, as every writer of the config saves it.
		tmp := path + ".new"
		require.NoError(t, os.WriteFile(tmp, []byte(text), 0o600))
		require.NoError(t, os.Rename(tmp, path))
	}

	assert.False(t, s.enabled(), "no config file")

	write("mac_load:\n  enabled: true\n")
	assert.True(t, s.enabled())
	assert.True(t, s.enabled())
	assert.Equal(t, 1, loads, "read once for one change")

	write("mac_load: [not, a, switch\n")
	assert.True(t, s.enabled(), "an unreadable config keeps the last value")
	assert.True(t, s.enabled())
	assert.Equal(t, 2, loads, "and is not read again at once")
	assert.Equal(t, "mac load: the config did not load (error); the switch stays as it was\n", logs.String())
	require.NoError(t, os.Remove(path))
	assert.True(t, s.enabled(), "so does a missing one")

	write("mac_load:\n  enabled: false\n")
	assert.False(t, s.enabled())
}

// A failure outside the file (here too many open files) ends without a change
// of the file.
func TestMacLoadSwitch_AFailedLoadIsTriedAgainEachMinute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("mac_load:\n  enabled: true\n"), 0o600))
	now := time.Now()
	loads := 0
	var logs bytes.Buffer
	var fail error
	s := macLoadSwitch{path: path, now: func() time.Time { return now }, logf: log.New(&logs, "", 0).Printf,
		load: func(p string) (*config.Config, error) {
			loads++
			if fail != nil {
				return nil, fail
			}
			return config.Load(p)
		}}
	lines := func() int { return strings.Count(logs.String(), "\n") }

	fail = syscall.EMFILE
	for range 60 { // two minutes of a viewer's questions
		assert.False(t, s.enabled())
		now = now.Add(2 * time.Second)
	}
	assert.Equal(t, 2, loads)
	assert.Equal(t, 1, lines(), logs.String())

	fail = os.ErrPermission
	assert.False(t, s.enabled())
	assert.Equal(t, 2, lines(), "another class")
	fail = syscall.EMFILE
	now = now.Add(time.Minute)
	assert.False(t, s.enabled())
	assert.Equal(t, 2, lines(), "each class once: %s", logs.String())

	fail = nil
	now = now.Add(time.Minute)
	assert.True(t, s.enabled())
	now = now.Add(time.Hour)
	assert.True(t, s.enabled())
	assert.Equal(t, 5, loads, "loaded, so not again until the file changes")

	fail = syscall.EMFILE
	require.NoError(t, os.WriteFile(path, []byte("mac_load:\n  enabled: false\n"), 0o600))
	assert.True(t, s.enabled())
	assert.Equal(t, 3, lines(), "it worked in between, so this is news")
}

func TestStartMacLoad_StopWaitsForTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		stop := startMacLoad(context.Background(), macload.NewService(macload.Options{
			Reader:  macload.NewReader(),
			History: macload.OpenHistory(t.TempDir()),
			Enabled: func() bool { <-release; return false },
			Now:     time.Now,
			Logf:    t.Logf,
		}))
		var stopped atomic.Bool
		go func() {
			stop()
			stopped.Store(true)
		}()
		synctest.Wait()
		assert.False(t, stopped.Load(), "the loop is still at work")
		close(release)
		synctest.Wait()
		assert.True(t, stopped.Load())
	})
}

// runDaemonUpToTheHub runs the sync daemon of a new workspace, its config with
// extraConfig appended, on a cancelled context; onHub gets what the hub gets.
func runDaemonUpToTheHub(t *testing.T, extraConfig string, onHub func(*tower.Tower, *macload.Service)) {
	t.Helper()
	_, configPath := workspaceInitHome(t)
	_, err := initWorkspace(configPath, "", "default", false)
	require.NoError(t, err)
	written, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.NotContains(t, string(written), "mac_load")
	require.NoError(t, os.WriteFile(configPath, append(written, extraConfig...), 0o600))
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	origConfig, origChat, origHub := flagConfig, startChatEngineFn, startGoHubFn
	t.Cleanup(func() { flagConfig, startChatEngineFn, startGoHubFn = origConfig, origChat, origHub })
	flagConfig = configPath
	startChatEngineFn = func(context.Context, *config.Config, func() bool, *log.Logger) (*chatengine.Engine, func()) {
		return nil, func() {}
	}
	startGoHubFn = func(_ context.Context, _ *config.Config, _ *db.DB, tw *tower.Tower, _ notifyPhones, s *macload.Service, _ *chatengine.Engine, _ *log.Logger) func() {
		onHub(tw, s)
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, runSyncDaemon(ctx, cfg, database, quietTestLogger(), nil))
}

// The tower the daemon builds has the service: without one the command is
// refused. The switch is turned off, so nothing is measured here.
func TestSyncDaemon_TowerAnswersMacLoad(t *testing.T) {
	var resp api.Response
	var hubs *macload.Service
	runDaemonUpToTheHub(t, "\nmac_load:\n  enabled: false\n", func(tw *tower.Tower, s *macload.Service) {
		hubs = s
		resp = tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: "mac_load.get",
			Params: json.RawMessage(`{}`)}, tower.Origin{Transport: "socket"})
	})
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.JSONEq(t, `{"enabled": false}`, string(resp.Result))
	require.NotNil(t, hubs, "the hub gets the service too")
	assert.False(t, hubs.Enabled())
}

// No mac_load.get here: with the switch on it takes a real reading and waits.
func TestSyncDaemon_MacLoadIsOnWithoutTheKey(t *testing.T) {
	var hubs *macload.Service
	runDaemonUpToTheHub(t, "", func(_ *tower.Tower, s *macload.Service) { hubs = s })
	require.NotNil(t, hubs)
	assert.True(t, hubs.Enabled())
}
