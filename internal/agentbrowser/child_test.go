package agentbrowser

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/proctest"
)

const initialState = `{"cookies":[{"name":"sid","value":"initial","domain":".example.com"}],"origins":[]}`

func TestLaunchArgs(t *testing.T) {
	opts := Options{
		AllowedOrigins: []string{"https://example.com", "https://app.example.com"},
		OutputDir:      "/tmp/out",
	}
	require.Equal(t, []string{
		"--yes", "@playwright/mcp@0.0.87",
		"--browser", "chrome", "--headless", "--isolated",
		"--storage-state", "/dev/fd/3",
		"--allowed-origins", "https://example.com;https://app.example.com",
		"--output-dir", "/tmp/out",
		"--image-responses", "omit",
	}, launchArgs(opts, "/dev/fd/3"))
	require.Equal(t, "@playwright/mcp@0.0.87", playwrightMCPPackage)

	noState := launchArgs(opts, "")
	require.NotContains(t, noState, "--storage-state", "no saved state: no flag")
}

// The child gets launchArgs as its argv, and the storage state over an
// inherited pipe: nothing touches disk.
func TestStart_StateThroughPipe(t *testing.T) {
	st := newStub(t, nil)
	st.opts.StorageState = []byte(initialState)
	st.start(t)

	starts := st.starts(t)
	require.Len(t, starts, 1)
	require.True(t, strings.HasPrefix(starts[0].StatePath, "/dev/fd/"), "state path %q", starts[0].StatePath)
	require.Equal(t, initialState, starts[0].State)
	require.Equal(t, launchArgs(st.opts, starts[0].StatePath), starts[0].Args)
	tmp, err := filepath.Glob(filepath.Join(os.TempDir(), fsutil.BrowserStateTempPrefix+"*"))
	require.NoError(t, err)
	require.Empty(t, tmp, "a pipe was accepted: no temp file")
}

// A child that refuses a pipe gets a 0600 temp file, held from the sweep
// while it runs and removed on Stop.
func TestStart_RefusedPipeFallsBackToHeldTempFile(t *testing.T) {
	st := newStub(t, map[string]string{stubRefuseFDEnv: "1"})
	st.opts.StorageState = []byte(initialState)
	s := st.start(t)

	starts := st.starts(t)
	require.Len(t, starts, 1, "the refused start exits before it logs")
	path := starts[0].StatePath
	require.Equal(t, os.TempDir(), filepath.Dir(path))
	require.True(t, strings.HasPrefix(filepath.Base(path), fsutil.BrowserStateTempPrefix), "temp file %q", path)
	require.Equal(t, initialState, starts[0].State)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Zero(t, n, "a held file survives the sweep")
	require.FileExists(t, path)

	s.Stop()
	require.NoFileExists(t, path)
}

// A start that fails without a pipe in play is an error with the child's
// stderr, not a retry.
func TestStart_FailureQuotesStderr(t *testing.T) {
	st := newStub(t, map[string]string{stubLogEnv: "/nonexistent-dir/stub.log"})
	_, err := Start(testCtx(t), st.opts)
	require.ErrorContains(t, err, "opening the log")
}

// The child dies mid-call: one restart with the last exported state, back
// to the last URL, and the call says the page state is lost.
func TestCall_CrashRestartsOnceWithLastState(t *testing.T) {
	st := newStub(t, nil)
	st.opts.StorageState = []byte(initialState)
	clock := &fakeClock{now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	st.opts.now = clock.Now
	s := st.start(t)
	ctx := testCtx(t)

	const page = "https://app.example.com/inbox?folder=1"
	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": page})
	require.NoError(t, err)
	state, err := s.ExportState(ctx)
	require.NoError(t, err)
	require.JSONEq(t, exportedState, string(state))

	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.ErrorContains(t, err, "browser restarted, page state lost")

	starts := st.starts(t)
	require.Len(t, starts, 2)
	require.JSONEq(t, exportedState, starts[1].State, "the restart carries the last export")
	events := st.events(t)
	last := events[len(events)-1]
	require.Equal(t, NavigateTool, last.Tool, "the restart goes back to the last URL")
	require.Equal(t, page, last.Input["url"])

	res, err := s.Call(ctx, "echo", nil)
	require.NoError(t, err, "the restarted child serves")
	require.False(t, res.IsError)

	// A crash a minute or more later restarts again.
	clock.Advance(crashWindow)
	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.Len(t, st.starts(t), 3)
}

// A second crash inside the window closes the session: no third start.
func TestCall_SecondCrashInWindowClosesSession(t *testing.T) {
	st := newStub(t, nil)
	clock := &fakeClock{now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	st.opts.now = clock.Now
	s := st.start(t)
	ctx := testCtx(t)

	_, err := s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	clock.Advance(crashWindow - time.Second)
	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrClosed)
	require.NotErrorIs(t, err, ErrRestarted)

	_, err = s.Call(ctx, "echo", nil)
	require.ErrorIs(t, err, ErrClosed)
	require.Len(t, st.starts(t), 2, "no third start")
	for _, pid := range st.pids(t) {
		proctest.WaitProcessExit(t, pid)
	}
}

// Stop kills the child's whole process group: a grandchild that would
// outlive a plain stdin close goes too.
func TestStop_KillsProcessGroup(t *testing.T) {
	st := newStub(t, map[string]string{stubGrandchildEnv: "1"})
	s := st.start(t)
	pids := st.pids(t)
	require.Len(t, pids, 2, "stub and grandchild")

	s.Stop()
	s.Stop() // idempotent
	for _, pid := range pids {
		proctest.WaitProcessExit(t, pid)
	}
	_, err := s.Call(testCtx(t), "echo", nil)
	require.ErrorIs(t, err, ErrClosed)
}

// A SIGKILLed browser server cannot stop its child: the child sees stdin
// EOF and exits, and the held temp file loses its lock, so the next sweep
// removes it.
func TestHostDeath_ChildExitsAndSweepRemovesTempFile(t *testing.T) {
	st := newStub(t, map[string]string{stubRefuseFDEnv: "1"})

	helper := exec.Command(mustExecutable())
	helper.Env = append(os.Environ(), stubEnv+"=helper",
		stubLogEnv+"="+st.logPath, stubPidFileEnv+"="+st.pidPath, stubRefuseFDEnv+"=1")
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := helper.StdoutPipe()
	require.NoError(t, err)
	helper.Stderr = os.Stderr
	require.NoError(t, helper.Start())
	waited := false
	t.Cleanup(func() {
		_ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL)
		if !waited {
			_ = helper.Wait()
		}
	})

	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, "the helper must report ready")
	require.Equal(t, "ready\n", line)

	starts := st.starts(t)
	require.Len(t, starts, 1)
	path := starts[0].StatePath
	require.True(t, strings.HasPrefix(filepath.Base(path), fsutil.BrowserStateTempPrefix), "temp file %q", path)
	require.FileExists(t, path)
	pids := st.pids(t)
	require.Len(t, pids, 1)

	require.NoError(t, helper.Process.Signal(syscall.SIGKILL)) // the helper only, not the child's group
	_ = helper.Wait()
	waited = true
	proctest.WaitProcessExit(t, pids[0])

	require.FileExists(t, path, "a killed server cannot remove its file")
	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.NoFileExists(t, path)
}
