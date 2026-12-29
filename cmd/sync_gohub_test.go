package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/hub/hostkind"
	"watchtower/internal/hub/state"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/watchmangoal"
)

// TestSyncDaemon_GoHubStartsOnlyInATestWorkspace: the daemon starts the Go
// hub only behind WATCHTOWER_HUB_DIR in a hubtest-* workspace, logs a
// refusal by its class and stops the hub when it stops.
func TestSyncDaemon_GoHubStartsOnlyInATestWorkspace(t *testing.T) {
	policytest.Set(t, nil)
	base, err := os.MkdirTemp("/tmp", "hubd") // a short path: the hub's unix socket lives there
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, "h")
	t.Setenv(hub.EnvHubDir, dir)
	t.Setenv(hub.EnvRelayOrigin, "http://127.0.0.1:1")

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	t.Setenv(hub.EnvTestWorkspace, "acme")
	startGoHub(context.Background(), &config.Config{ActiveWorkspace: "acme"}, nil, nil, notifyPhones{}, nil, nil, logger)()
	assert.Contains(t, buf.String(), "hub: off (not_test_workspace)")
	_, err = os.Stat(dir)
	assert.True(t, errors.Is(err, fs.ErrNotExist), "a refused hub creates nothing")

	// No hub dir: the live mode, off on a headless host until enabled.
	buf.Reset()
	t.Setenv(hub.EnvHubDir, "")
	t.Setenv("HOME", base)
	setGoHubProbe(t, hostkind.Probe{GOOS: "linux", Stat: os.Stat, ReadFile: os.ReadFile})
	startGoHub(context.Background(), &config.Config{ActiveWorkspace: "hubtest-a"}, nil, nil, notifyPhones{}, nil, nil, logger)()
	assert.Contains(t, buf.String(), "hub: off (disabled)")
	live, err := hub.DefaultDir()
	require.NoError(t, err)
	_, err = os.Stat(live)
	assert.True(t, errors.Is(err, fs.ErrNotExist), "an off live hub creates nothing")

	buf.Reset()
	t.Setenv(hub.EnvHubDir, dir)
	t.Setenv(hub.EnvTestWorkspace, "hubtest-a")
	stop := startGoHub(context.Background(), &config.Config{ActiveWorkspace: "hubtest-a"}, nil, nil, notifyPhones{}, nil, nil, logger)
	assert.Contains(t, buf.String(), "hub: started (test workspace)")
	waitFor(t, "the hub reports off/disabled", func() bool {
		s, err := hub.ReadStatus(dir)
		require.NoError(t, err)
		return s.State == hub.StateOff && s.Reason == hub.ReasonDisabled
	})
	stop()
	s, err := hub.ReadStatus(dir)
	require.NoError(t, err)
	assert.Equal(t, hub.StateOff, s.State)
	assert.Empty(t, s.Reason, "a stopped hub reads off with no reason")
}

func setGoHubProbe(t *testing.T, p hostkind.Probe) {
	t.Helper()
	orig := hostProbe
	hostProbe = func() hostkind.Probe { return p }
	t.Cleanup(func() { hostProbe = orig })
}

// TestSyncDaemon_GoHubLiveHeadlessAndDesktopWaitsForAdoption: with no hub
// dir the daemon starts the live hub on a headless host once it is enabled
// and has a relay origin; on a desktop host it says it waits for the
// adoption, and its Run holds the hub off beside the Swift hub's state —
// even over a Go sidecar with enabled = 1 written by hand — without the
// lock.
func TestSyncDaemon_GoHubLiveHeadlessAndDesktopWaitsForAdoption(t *testing.T) {
	policytest.Set(t, nil)
	base, err := os.MkdirTemp("/tmp", "hubd")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	t.Setenv("HOME", base)
	t.Setenv(hub.EnvHubDir, "")
	t.Setenv(hub.EnvRelayOrigin, "http://127.0.0.1:1")
	live, err := hub.DefaultDir()
	require.NoError(t, err)
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	st, err := state.Open(live)
	require.NoError(t, err)
	require.NoError(t, st.SetMeta(state.MetaEnabled, "1"))
	require.NoError(t, st.Close())
	support, err := config.AppSupportDir()
	require.NoError(t, err)
	mobile := filepath.Join(support, "MobileHub")
	require.NoError(t, os.MkdirAll(mobile, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(mobile, state.FileName), []byte("swift"), 0o600))
	setGoHubProbe(t, hostkind.Probe{GOOS: "darwin", Home: base, Stat: os.Stat, ReadFile: func(p string) ([]byte, error) {
		if p == "/Applications/Watchtower.app/Contents/Info.plist" {
			return []byte("<key>CFBundleIdentifier</key><string>" + hostkind.BundleID + "</string>"), nil
		}
		return nil, fs.ErrNotExist
	}})
	stopDesktop := startGoHub(context.Background(), &config.Config{}, nil, nil, notifyPhones{}, nil, nil, logger)
	assert.Contains(t, buf.String(), "hub: held off (live, desktop, swift_beside_go)")
	waitFor(t, "the desktop hub reports swift_beside_go", func() bool {
		s, err := hub.ReadStatus(live)
		require.NoError(t, err)
		return s.State == hub.StateOff && s.Reason == hub.ReasonSwiftBesideGo && s.Host == string(hostkind.Desktop)
	})
	lock, err := state.AcquireLock(live)
	require.NoError(t, err, "the hub lock must be free beside the Swift hub's state")
	require.NoError(t, lock.Release())
	stopDesktop()
	require.NoError(t, os.RemoveAll(mobile))
	buf.Reset()
	setGoHubProbe(t, hostkind.Probe{GOOS: "linux", Stat: os.Stat, ReadFile: os.ReadFile})
	stop := startGoHub(context.Background(), &config.Config{}, nil, nil, notifyPhones{}, nil, nil, logger)
	assert.Contains(t, buf.String(), "hub: started (live, headless)")
	waitFor(t, "the live hub reports starting", func() bool {
		s, err := hub.ReadStatus(live)
		require.NoError(t, err)
		return s.State == hub.StateStarting && s.Mode == string(hub.ModeLive) && s.Host == string(hostkind.Headless)
	})
	stop()
}

// The phone's hand-over works in the daemon's workspace, and a wake that
// finds no daemon is fine.
func TestPhoneWatchmanDeps(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme"}
	var buf bytes.Buffer
	d := phoneWatchmanDeps(cfg, nil, log.New(&buf, "", 0))
	assert.Equal(t, cfg.WorkspaceDir(), d.Workspace)
	d.Nudge()
	d.WakeLearner()
	assert.Empty(t, buf.String())

	// A pid file that cannot be read: logged, never a panic.
	require.NoError(t, os.MkdirAll(pidFilePath(cfg), 0o755))
	d.Nudge()
	d.WakeLearner()
	assert.Contains(t, buf.String(), "the arming change waits for the next cycle")
	assert.Contains(t, buf.String(), "learning waits for the next cycle")
}

// The phone's draft runs while background AI is paused: the owner asked for it.
func TestPhoneWatchmanDeps_DraftIsTheOwners(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := db.OpenTestDB(t)
	sid := phoneTitleSession(t, d, "claude", "auto")
	gen := &phoneTitleGen{reply: `{"goal":"Ship it","criteria":["Tests pass"]}`}
	stubDaemonTerminalTitleGenerator(t, gen)
	deps := phoneWatchmanDeps(&config.Config{ActiveWorkspace: "acme"}, d, log.New(io.Discard, "", 0))
	goal, criteria, err := deps.Draft(context.Background(), 0, sid)
	require.NoError(t, err)
	assert.Equal(t, "Ship it", goal)
	assert.Equal(t, []string{"Tests pass"}, criteria)
	assert.Equal(t, aiconsent.OriginOwner, gen.origin)
	assert.Equal(t, "watchman.draft", gen.source)
	_, _, err = deps.Draft(context.Background(), 0, 9999)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

// The phone's draft reads the session's transcript through the hooks the
// daemon sets.
func TestPhoneWatchmanDeps_DraftReadsTheTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := draftFeedHome(t)
	d := db.OpenTestDB(t)
	sid := phoneTitleSession(t, d, "claude", "auto")
	dir := filepath.Join(home, "projects", agentfiles.Slug("/tmp/acme"))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, terminalTestSessionUUID+".jsonl"),
		[]byte(claudeLine("fix the login")+claudeLine("and add a test")), 0o600))
	gen := &phoneTitleGen{reply: `{"goal":"Ship it","criteria":["Tests pass"]}`}
	stubDaemonTerminalTitleGenerator(t, gen)
	deps := phoneWatchmanDeps(&config.Config{ActiveWorkspace: "acme"}, d, log.New(io.Discard, "", 0))
	_, _, err := deps.Draft(context.Background(), 0, sid)
	require.NoError(t, err)
	require.Len(t, gen.calls, 1)
	assert.Contains(t, gen.calls[0], `"owner_prompts":"- fix the login\n- and add a test"`)
}

// So does the draft of a session not started yet, from the text it is given.
func TestPhoneWatchmanDeps_DraftFromIsTheOwners(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gen := &phoneTitleGen{reply: `{"goal":"Ship it","criteria":["Tests pass"]}`}
	stubDaemonTerminalTitleGenerator(t, gen)
	deps := phoneWatchmanDeps(&config.Config{ActiveWorkspace: "acme"}, db.OpenTestDB(t), log.New(io.Discard, "", 0))
	require.NotNil(t, deps.DraftFrom)
	goal, criteria, err := deps.DraftFrom(context.Background(), watchmangoal.DraftSource{Text: "Fix the login"})
	require.NoError(t, err)
	assert.Equal(t, "Ship it", goal)
	assert.Equal(t, []string{"Tests pass"}, criteria)
	assert.Equal(t, aiconsent.OriginOwner, gen.origin)
	assert.Equal(t, "watchman.draft", gen.source)
}
