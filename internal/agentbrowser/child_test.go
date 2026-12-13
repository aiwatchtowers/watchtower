package agentbrowser

import (
	"bufio"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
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
		"--caps", "storage",
		"--storage-state", "/tmp/wt-browser-state-1.json",
		"--config", "/tmp/wt-browser-config-1.json",
		"--allowed-origins", "https://example.com;https://app.example.com",
		"--output-dir", "/tmp/out",
		"--image-responses", "omit",
		"--snapshot-mode", "none",
	}, launchArgs(opts, "/tmp/wt-browser-state-1.json", "/tmp/wt-browser-config-1.json"))
	require.Equal(t, "@playwright/mcp@0.0.87", playwrightMCPPackage)

	noState := launchArgs(opts, "", "/tmp/wt-browser-config-1.json")
	require.NotContains(t, noState, "--storage-state", "no saved state: no flag")
	require.Contains(t, noState, "storage", "the storage tools load without a state too")
}

// BROWSER-02 / final review F3: the child resolves only the grant's
// domains. Chrome gets --host-resolver-rules and --no-proxy-server (the
// system proxy would resolve names itself) through the @playwright/mcp
// config, a 0600 temp file held while the child runs and removed on stop;
// with no domain nothing resolves.
func TestBROWSER02_ChildResolvesOnlyGrantedDomains(t *testing.T) {
	assert.Equal(t, "MAP * ~NOTFOUND, EXCLUDE example.com, EXCLUDE *.example.com, EXCLUDE example.org, EXCLUDE *.example.org",
		hostResolverRules([]string{"example.com", "example.org"}))
	assert.Equal(t, "MAP * ~NOTFOUND", hostResolverRules(nil), "no domain: nothing resolves")

	st := newStub(t, nil)
	st.opts.Domains = []string{"example.com"}
	s := st.start(t)
	path := configArg(t, st.starts(t)[0].Args)
	require.Equal(t, os.TempDir(), filepath.Dir(path))
	require.True(t, strings.HasPrefix(filepath.Base(path), fsutil.BrowserConfigTempPrefix), "temp file %q", path)
	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Zero(t, n, "the config file is held while the child runs")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg struct {
		Browser struct {
			LaunchOptions struct {
				Args []string `json:"args"`
			} `json:"launchOptions"`
		} `json:"browser"`
	}
	require.NoError(t, json.Unmarshal(raw, &cfg))
	assert.Equal(t, []string{"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE example.com, EXCLUDE *.example.com", "--no-proxy-server"},
		cfg.Browser.LaunchOptions.Args, "no proxy: a proxy resolves names itself, past the rules")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	s.Stop()
	assert.NoFileExists(t, path, "removed with the child")
}

// configArg is the --config path in a child's argv.
func configArg(t *testing.T, args []string) string {
	t.Helper()
	i := slices.Index(args, "--config")
	require.GreaterOrEqual(t, i, 0, "no --config in %q", args)
	require.Less(t, i+1, len(args))
	return args[i+1]
}

// The storage state goes over a 0600 temp file held from the sweep for
// the child's whole life (Playwright reads it lazily, and again when it
// relaunches Chrome), removed on Stop.
func TestStart_StateThroughHeldTempFile(t *testing.T) {
	st := newStub(t, nil)
	st.opts.StorageState = []byte(initialState)
	s := st.start(t)

	starts := st.starts(t)
	require.Len(t, starts, 1)
	path := starts[0].StatePath
	require.Equal(t, launchArgs(st.opts, path, configArg(t, starts[0].Args)), starts[0].Args)
	require.Equal(t, os.TempDir(), filepath.Dir(path))
	require.True(t, strings.HasPrefix(filepath.Base(path), fsutil.BrowserStateTempPrefix), "temp file %q", path)
	require.Equal(t, initialState, starts[0].State)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Zero(t, n, "a held file survives the sweep")
	require.FileExists(t, path, "still there for a lazy read")

	s.Stop()
	require.NoFileExists(t, path)
}

// The child sees none of the parent's PLAYWRIGHT_MCP_* settings: a stray
// CDP endpoint or config would point it at another browser.
func TestStart_StripsPlaywrightMCPEnv(t *testing.T) {
	st := newStub(t, nil)
	t.Setenv("PLAYWRIGHT_MCP_CDP_ENDPOINT", "ws://127.0.0.1:9/devtools")
	t.Setenv("PLAYWRIGHT_MCP_CONFIG", "/nonexistent/config.json")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", "/nonexistent/browsers")
	st.start(t)

	starts := st.starts(t)
	require.Len(t, starts, 1)
	require.Equal(t, []string{"PLAYWRIGHT_BROWSERS_PATH=/nonexistent/browsers"}, starts[0].Env,
		"only PLAYWRIGHT_MCP_* goes")
}

// A failed start carries the child's stderr size and fingerprint in its
// text, never the stderr itself (it may hold page text or cookies); the
// raw tail is behind StderrTail for the owner-facing path.
func TestStart_FailureKeepsStderrOutOfErrorText(t *testing.T) {
	st := newStub(t, map[string]string{stubModeEnv: "fail"})
	_, err := Start(testCtx(t), st.opts)
	require.Error(t, err)
	require.NotContains(t, err.Error(), stubSecret)
	require.NotContains(t, err.Error(), "refusing to start")
	require.Contains(t, err.Error(), "child stderr: ")
	require.Contains(t, err.Error(), " bytes, sha256:")

	var le *LaunchError
	require.True(t, errors.As(err, &le))
	require.Contains(t, le.StderrTail(), stubSecret)
	st.waitAllGone(t)
}

// The child dies mid-call: one restart with the last exported state, back
// to the last page, and the call says the page state is lost. The old
// state file goes, the new one is held.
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
	s.setLastURL(page) // what the tool layer does once the grant check passed
	state, err := s.ExportState(ctx)
	require.NoError(t, err)
	require.JSONEq(t, exportedState, string(state))

	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.ErrorContains(t, err, "browser restarted, page state lost")

	starts := st.starts(t)
	require.Len(t, starts, 2)
	require.JSONEq(t, exportedState, starts[1].State, "the restart carries the last export")
	require.NoFileExists(t, starts[0].StatePath, "the crashed child's file is released")
	require.NotEqual(t, starts[0].StatePath, starts[1].StatePath, "a fresh file per start")
	require.FileExists(t, starts[1].StatePath)
	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Zero(t, n, "the new file is held")
	calls := st.calls(t)
	last := calls[len(calls)-1]
	require.Equal(t, NavigateTool, last.Tool, "the restart goes back to the last page")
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

// The page to return to is the URL the tool layer last verified against
// the grant (setLastURL) — a click that landed somewhere else counts once
// the layer checked it, not only a navigate.
func TestCall_RestartReturnsToVerifiedURL(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	ctx := testCtx(t)

	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": "https://example.com/start"})
	require.NoError(t, err)
	const landed = "https://example.com/after-click"
	_, err = s.Call(ctx, "click", map[string]any{"lands": landed})
	require.NoError(t, err)
	s.setLastURL(landed)

	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	calls := st.calls(t)
	last := calls[len(calls)-1]
	require.Equal(t, NavigateTool, last.Tool)
	require.Equal(t, landed, last.Input["url"])
}

// BROWSER-02 / final review F9: nothing the child answers moves the page
// a recovery returns to — not a navigate's argument, not a result's Page
// URL, not page-controlled text after it. Only the tool layer's verified
// URL does, so a crash right after a call that left the grant (before the
// layer's check blanked the tab) never sends the fresh browser there.
func TestBROWSER02_RecoveryNeverReturnsToAnUncheckedPage(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	ctx := testCtx(t)

	const verified = "https://example.com/real"
	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": verified})
	require.NoError(t, err)
	s.setLastURL(verified)
	const off = "https://evil.example.net/landing"
	_, err = s.Call(ctx, NavigateTool, map[string]any{"url": off})
	require.NoError(t, err)
	_, err = s.Call(ctx, "click", map[string]any{"lands": off})
	require.NoError(t, err)
	_, err = s.Call(ctx, "evil_snapshot", nil)
	require.NoError(t, err)

	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	calls := st.calls(t)
	last := calls[len(calls)-1]
	require.Equal(t, NavigateTool, last.Tool)
	require.Equal(t, verified, last.Input["url"], "the recovery goes back to the verified page only")
}

// With no URL verified yet the recovery navigates nowhere.
func TestCall_RestartWithNoVerifiedURLStaysBlank(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	ctx := testCtx(t)

	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": "https://example.com/unchecked"})
	require.NoError(t, err)
	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	calls := st.calls(t)
	require.NotEqual(t, NavigateTool, calls[len(calls)-1].Tool)
}

// Chrome dying under a live @playwright/mcp shows up as a tool error, not
// a dead child: it takes the crash path too, and counts toward the budget.
func TestCall_BrowserClosedResultCountsAsCrash(t *testing.T) {
	st := newStub(t, nil)
	clock := &fakeClock{now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	st.opts.now = clock.Now
	s := st.start(t)
	ctx := testCtx(t)

	const page = "https://example.com/page"
	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": page})
	require.NoError(t, err)
	s.setLastURL(page)
	first := st.pids(t)

	_, err = s.Call(ctx, "chrome_closed", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.Len(t, st.starts(t), 2)
	st.waitGone(t, first[0])
	calls := st.calls(t)
	require.Equal(t, page, calls[len(calls)-1].Input["url"])

	clock.Advance(time.Second)
	_, err = s.Call(ctx, "chrome_closed", nil)
	require.ErrorIs(t, err, ErrClosed, "second in the window closes")
	st.waitAllGone(t)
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
	st.waitAllGone(t)
}

// A relaunch that fails closes the session, with the cause wrapped.
func TestCall_RelaunchFailureClosesWithCause(t *testing.T) {
	st := newStub(t, map[string]string{stubModeEnv: "fail", stubModeFromEnv: "2"})
	s := st.start(t)

	_, err := s.Call(testCtx(t), "crash", nil)
	require.ErrorIs(t, err, ErrClosed)
	var le *LaunchError
	require.True(t, errors.As(err, &le), "the relaunch's own error is wrapped: %v", err)
	_, err = s.Call(testCtx(t), "echo", nil)
	require.ErrorIs(t, err, ErrClosed)
	st.waitAllGone(t)
}

// The restarted child cannot open the last page: the call still says
// restarted, and the session serves.
func TestCall_NavigateBackFailureStillRestarts(t *testing.T) {
	st := newStub(t, map[string]string{stubModeEnv: "navfail", stubModeFromEnv: "2"})
	s := st.start(t)
	ctx := testCtx(t)

	_, err := s.Call(ctx, NavigateTool, map[string]any{"url": "https://example.com/a"})
	require.NoError(t, err)
	_, err = s.Call(ctx, "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	res, err := s.Call(ctx, "echo", nil)
	require.NoError(t, err)
	require.False(t, res.IsError)
}

// A client-side error (arguments that do not marshal) is not a crash: no
// restart, the error comes back as is.
func TestCall_ClientSideErrorIsNotACrash(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)

	_, err := s.Call(testCtx(t), "echo", map[string]any{"bad": math.Inf(1)})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRestarted)
	require.NotErrorIs(t, err, ErrClosed)
	require.Len(t, st.starts(t), 1, "no restart")
	_, err = s.Call(testCtx(t), "echo", nil)
	require.NoError(t, err)
}

// A replacement that never finishes its handshake does not hold Stop: Stop
// returns, the stuck call ends with ErrClosed, and the replacement goes.
func TestStop_CancelsStalledRecovery(t *testing.T) {
	st := newStub(t, map[string]string{stubModeEnv: "stall", stubModeFromEnv: "2"})
	events := st.notify(t)
	s := st.start(t)
	ctx := testCtx(t)

	errc := make(chan error, 1)
	go func() {
		_, err := s.Call(ctx, "crash", nil)
		errc <- err
	}()
	// The replacement logs its start before stalling: the call is now
	// inside the recovery's handshake.
	events.waitFor(t, "start", "")
	events.waitFor(t, "start", "")
	s.Stop()
	for _, pid := range st.pids(t) {
		require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "pid %d reaped before Stop returned", pid)
	}
	require.ErrorIs(t, <-errc, ErrClosed)
}

// Stop during a call: the call returns ErrClosed at once, not a restart,
// and Stop does not wait for the call's context. (The stub, busy in the
// call, ignores stdin EOF, so its end comes from the grace kill.)
func TestStop_DuringCallReturnsClosed(t *testing.T) {
	st := newStub(t, nil)
	timer := newFakeTimer()
	st.opts.after = timer.After
	events := st.notify(t)
	s := st.start(t)
	ctx := testCtx(t)

	errc := make(chan error, 1)
	go func() {
		_, err := s.Call(ctx, "hang", nil)
		errc <- err
	}()
	events.waitFor(t, "call", "hang")
	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	err := <-errc // before the grace ends
	require.ErrorIs(t, err, ErrClosed)
	require.NotErrorIs(t, err, ErrRestarted)
	<-timer.armed
	timer.Fire()
	<-stopped
	require.Len(t, st.starts(t), 1)
	st.waitAllGone(t)
}

// Stop closes the session first: @playwright/mcp closes its browser on
// stdin EOF, and Chrome is in its own process group (Playwright launches
// it detached), out of reach of a group kill. The graceful path reaps it
// with no timer firing.
func TestStop_GracefulCloseReapsOwnGroupGrandchild(t *testing.T) {
	st := newStub(t, map[string]string{stubGrandchildEnv: "own"})
	timer := newFakeTimer()
	st.opts.after = timer.After
	s := st.start(t)
	pids := st.pids(t)
	require.Len(t, pids, 2, "stub and its detached grandchild")

	s.Stop() // the fake timer never fires: only the graceful path can end
	s.Stop() // idempotent
	for _, pid := range pids {
		st.waitGone(t, pid)
	}
	_, err := s.Call(testCtx(t), "echo", nil)
	require.ErrorIs(t, err, ErrClosed)
}

// A child that ignores stdin EOF is killed with its group once the grace
// timer fires — and not before.
func TestStop_KillsGroupAfterGrace(t *testing.T) {
	st := newStub(t, map[string]string{stubGrandchildEnv: "group", stubIgnoreEOFEnv: "1"})
	timer := newFakeTimer()
	st.opts.after = timer.After
	s := st.start(t)
	pids := st.pids(t)
	require.Len(t, pids, 2, "stub and grandchild")

	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	<-timer.armed
	for _, pid := range pids {
		require.NoError(t, syscall.Kill(pid, 0), "pid %d alive before the grace ends", pid)
	}
	select {
	case <-stopped:
		t.Fatal("Stop returned before the grace timer fired")
	default:
	}
	timer.Fire()
	<-stopped
	for _, pid := range pids {
		st.waitGone(t, pid)
	}
}

// A second Stop while the first is still ending the child returns only
// once the child is gone too.
func TestStop_ConcurrentStopsBothWait(t *testing.T) {
	st := newStub(t, map[string]string{stubIgnoreEOFEnv: "1"})
	timer := newFakeTimer()
	st.opts.after = timer.After
	s := st.start(t)
	pid := st.pids(t)[0]

	parked := make(chan struct{}, 1)
	s.opts.closeWaiting = func() { parked <- struct{}{} }
	// The first closer is held right before it closes s.done: the second
	// must still be blocked then, whatever the scheduling.
	firstAtDone, releaseFirst := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	s.opts.closeDone = func() {
		close(firstAtDone)
		<-releaseFirst
	}

	first := make(chan error, 1)
	go func() {
		s.Stop()
		first <- syscall.Kill(pid, 0)
	}()
	<-timer.armed // the first Stop is in the grace wait
	second := make(chan error, 1)
	go func() {
		s.Stop()
		second <- syscall.Kill(pid, 0)
	}()
	select { // the second Stop either parks on the first or returns early
	case <-parked:
	case err := <-second:
		t.Fatalf("the second Stop returned while the child lived (kill: %v)", err)
	}
	// closeWaiting fires right before the second Stop's <-s.done, and the
	// first closer is held before close(s.done): with the wait in place,
	// second cannot deliver before firstAtDone, so this select cannot fail
	// spuriously. Without the wait, second is deliverable from parked on,
	// racing the whole grace kill and reap of the stub.
	timer.Fire()
	select {
	case <-firstAtDone: // the child is reaped; s.done not closed yet
	case err := <-second:
		t.Fatalf("the second Stop returned before the first finished (kill: %v)", err)
	case <-t.Context().Done():
		t.Fatal("test context ended before the first Stop finished")
	}
	select {
	case err := <-second:
		t.Fatalf("the second Stop returned before the first finished (kill: %v)", err)
	default:
	}
	release()
	require.ErrorIs(t, <-first, syscall.ESRCH)
	require.ErrorIs(t, <-second, syscall.ESRCH)
}

// A SIGKILLed browser server cannot stop its child: the child sees stdin
// EOF and exits, and the held temp file loses its lock, so the next sweep
// removes it.
func TestHostDeath_ChildExitsAndSweepRemovesTempFile(t *testing.T) {
	st := newStub(t, nil)

	helper := exec.Command(mustExecutable())
	helper.Env = append(os.Environ(), stubEnv+"=helper",
		stubLogEnv+"="+st.logPath, stubPidFileEnv+"="+st.pidPath)
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := helper.StdoutPipe()
	require.NoError(t, err)
	helper.Stderr = os.Stderr
	require.NoError(t, helper.Start())
	waited := false
	t.Cleanup(func() {
		if !waited { // never signal a reaped leader's group
			_ = syscall.Kill(-helper.Process.Pid, syscall.SIGKILL)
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
	st.waitGone(t, pids[0])

	config := configArg(t, starts[0].Args)
	require.FileExists(t, path, "a killed server cannot remove its file")
	require.FileExists(t, config)
	n, err := fsutil.SweepStaleTemp(10*time.Minute, time.Now().Add(11*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 2, n, "the storage state and the launch config")
	require.NoFileExists(t, path)
	require.NoFileExists(t, config)
}
