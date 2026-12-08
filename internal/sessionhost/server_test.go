package sessionhost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/proctest"
)

// socketPath returns a short socket path; t.TempDir paths can exceed the
// 104-byte unix socket limit.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

// startServer runs an in-process server and stops it in t.Cleanup.
func startServer(t *testing.T, opts Options) string {
	t.Helper()
	path, _ := startHost(t, opts)
	return path
}

// startHost is startServer that also returns the server, for tests that read
// a session's state.
func startHost(t *testing.T, opts Options) (string, *Server) {
	t.Helper()
	path := socketPath(t)
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	srv := NewServer(opts)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return path, srv
}

type client struct {
	t    *testing.T
	nc   net.Conn
	path string // the host's socket
}

func dialRaw(t *testing.T, path string) *client {
	t.Helper()
	nc, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nc.Close() })
	return &client{t: t, nc: nc, path: path}
}

// dial connects and completes Hello.
func dial(t *testing.T, path string) *client {
	t.Helper()
	c := dialRaw(t, path)
	c.send(Hello, HelloMsg{Version: ProtocolVersion})
	if ft, _ := c.read(); ft != HelloOK {
		t.Fatalf("hello reply = %#x, want HelloOK", ft)
	}
	return c
}

func (c *client) send(ft FrameType, v any) {
	c.t.Helper()
	var p []byte
	switch x := v.(type) {
	case nil:
	case []byte:
		p = x
	default:
		var err error
		if p, err = json.Marshal(v); err != nil {
			c.t.Fatal(err)
		}
	}
	if err := WriteFrame(c.nc, ft, p); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) readErr() (FrameType, []byte, error) {
	return ReadFrame(c.nc)
}

func (c *client) read() (FrameType, []byte) {
	c.t.Helper()
	ft, p, err := c.readErr()
	if err != nil {
		c.t.Fatalf("read frame: %v", err)
	}
	return ft, p
}

// expect skips Output frames until a frame of type want arrives.
func (c *client) expect(want FrameType) []byte {
	c.t.Helper()
	for {
		ft, p := c.read()
		if ft == want {
			return p
		}
		if ft != Output && ft != ReplayEnd {
			c.t.Fatalf("got frame %#x (%s), want %#x", ft, p, want)
		}
	}
}

// outputUntil reads Output frames until their concatenation satisfies ok.
func (c *client) outputUntil(ok func(string) bool) string {
	c.t.Helper()
	var sb strings.Builder
	for !ok(sb.String()) {
		ft, p := c.read()
		if ft == ReplayEnd {
			continue
		}
		if ft != Output {
			c.t.Fatalf("got frame %#x (%s) while waiting for output %q", ft, p, sb.String())
		}
		sb.Write(p)
	}
	return sb.String()
}

func (c *client) list() []SessionInfo {
	c.t.Helper()
	c.send(List, nil)
	var resp ListResp
	if err := json.Unmarshal(c.expect(Listed), &resp); err != nil {
		c.t.Fatal(err)
	}
	return resp.Sessions
}

// exitsRecorded is an Options.exitRecorded that hands each recorded exit to
// the returned channel — for a detached session's exit, which no client sees.
func exitsRecorded() (func(), <-chan struct{}) {
	ch := make(chan struct{}, 16)
	return func() { ch <- struct{}{} }, ch
}

// launch starts a /bin/sh -c script session; t.Cleanup kills its process
// group and waits until the host has reaped it.
func (c *client) launch(row int64, script string, env ...string) SessionInfo {
	c.t.Helper()
	return c.launchAgent(row, "", script, env...)
}

// launchAgent is launch with LaunchReq.Agent set.
func (c *client) launchAgent(row int64, agent, script string, env ...string) SessionInfo {
	c.t.Helper()
	c.send(Launch, LaunchReq{
		Row: row, Run: "r1", Executable: "/bin/sh", Args: []string{"-c", script},
		Env: env, Cwd: os.TempDir(), Cols: 80, Rows: 24, Agent: agent,
	})
	var info SessionInfo
	if err := json.Unmarshal(c.expect(Launched), &info); err != nil {
		c.t.Fatal(err)
	}
	if info.Pid > 0 {
		c.t.Cleanup(func() { reap(c.t, c.path, info) })
	} else {
		c.t.Fatalf("launched pid = %d", info.Pid)
	}
	return info
}

// reap kills info's process group and waits until the host on path reaped
// the child: the Exit an attach gets, which the host sends only after
// wait(2) returned. A host that never reaps hangs the run into go test
// -timeout. The attach takes the session over from a bound client.
func reap(t *testing.T, path string, info SessionInfo) {
	t.Helper()
	_ = syscall.Kill(-info.Pid, syscall.SIGKILL)
	cl, err := Dial(context.Background(), path)
	if err != nil {
		// The host stopped serving; its in-process watch still reaps the
		// child, but no frame reports it any more.
		proctest.WaitProcessExit(t, info.Pid)
		return
	}
	defer func() { _ = cl.Close() }()
	if err := WriteFrame(cl.nc, Attach, encode(AttachReq{Row: info.Row, Run: info.Run})); err != nil {
		t.Errorf("reap row %d: attach: %v", info.Row, err)
		return
	}
	// "no session": forgotten, which the host allows only once the exit
	// was recorded. Any other Error (TakenOver included) is a failure.
	var he *HostError
	if _, _, err := cl.readUntil(Exit); err != nil &&
		(!errors.As(err, &he) || !strings.HasPrefix(he.Message, "attach: no session ")) {
		t.Errorf("reap row %d: %v", info.Row, err)
	}
}

func errMsg(t *testing.T, p []byte) string {
	t.Helper()
	var m ErrorMsg
	if err := json.Unmarshal(p, &m); err != nil {
		t.Fatal(err)
	}
	return m.Message
}

func TestSessionHost20_SessionSurvivesClientDisconnect(t *testing.T) {
	closed := make(chan struct{}, 16)
	path := startServer(t, Options{connClosed: func() { closed <- struct{}{} }})
	c1 := dial(t, path)
	info := c1.launch(1, `while :; do echo tick; sleep 0.1; done`)
	_ = c1.nc.Close()
	<-closed // the host has handled the disconnect

	c2 := dial(t, path)
	got := c2.list()
	if len(got) != 1 || got[0].Exited || got[0].Pid != info.Pid {
		t.Fatalf("list = %+v, want one running session pid %d", got, info.Pid)
	}
	if err := syscall.Kill(info.Pid, 0); err != nil {
		t.Fatalf("child gone after disconnect: %v", err)
	}
	c3 := dial(t, path)
	c3.send(Attach, AttachReq{Row: 1, Run: "r1"})
	c3.expect(Attached)
	c3.outputUntil(func(s string) bool { return strings.Contains(s, "tick") })
}

func TestServer_ScopeRoundTrips(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.send(Launch, LaunchReq{
		Row: 1, Run: "r1", Executable: "/bin/sh", Args: []string{"-c", "sleep 30"},
		Cwd: os.TempDir(), Cols: 80, Rows: 24, Scope: "ws-a",
	})
	var launched SessionInfo
	if err := json.Unmarshal(c.expect(Launched), &launched); err != nil {
		t.Fatal(err)
	}
	if launched.Pid <= 0 {
		t.Fatalf("launched pid = %d", launched.Pid)
	}
	t.Cleanup(func() { reap(t, path, launched) })
	if launched.Scope != "ws-a" {
		t.Fatalf("launched scope = %q, want ws-a", launched.Scope)
	}
	got := dial(t, path).list()
	if len(got) != 1 || got[0].Scope != "ws-a" {
		t.Fatalf("list = %+v, want one session of scope ws-a", got)
	}
	a := dial(t, path)
	a.send(Attach, AttachReq{Row: 1, Run: "r1"})
	var attached SessionInfo
	if err := json.Unmarshal(a.expect(Attached), &attached); err != nil {
		t.Fatal(err)
	}
	if attached.Scope != "ws-a" {
		t.Fatalf("attached scope = %q, want ws-a", attached.Scope)
	}
}

func TestServer_LaunchUsesOnlyGivenEnv(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `echo "$FOO-$HOME-"`, "FOO=bar")
	c.outputUntil(func(s string) bool { return strings.Contains(s, "bar--") })
}

func TestServer_ExitWhileDetachedIsKeptUntilForget(t *testing.T) {
	onExit, exited := exitsRecorded()
	path := startServer(t, Options{exitRecorded: onExit})
	// The child exits only once the test creates the go file, after the
	// client went away — not after a sleep a loaded machine may outlast.
	goFile := filepath.Join(t.TempDir(), "go")
	c1 := dial(t, path)
	c1.launch(1, `while [ ! -e '`+goFile+`' ]; do /bin/sleep 0.01; done; exit 7`)
	_ = c1.nc.Close()
	if err := os.WriteFile(goFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	<-exited
	c2 := dial(t, path)
	got := c2.list()
	if len(got) != 1 || !got[0].Exited || got[0].Code == nil || *got[0].Code != 7 {
		t.Fatalf("list = %+v, want one exited session with code 7", got)
	}
	c2.send(Forget, AttachReq{Row: 1, Run: "r1"})
	c2.expect(Forgot)
	if got := c2.list(); len(got) != 0 {
		t.Fatalf("list after forget = %+v, want empty", got)
	}
}

// A delivered exit may still be lost on its way; the record stays until
// the client forgets it.
func TestServer_ExitWhileAttachedIsKeptUntilForget(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `sleep 0.1; exit 3`)
	var msg ExitMsg
	if err := json.Unmarshal(c.expect(Exit), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Code == nil || *msg.Code != 3 {
		t.Fatalf("exit code = %v, want 3", msg.Code)
	}
	ctl := dial(t, path)
	if got := ctl.list(); len(got) != 1 || !got[0].Exited || got[0].Code == nil || *got[0].Code != 3 {
		t.Fatalf("list = %+v, want the exited run with code 3", got)
	}
	ctl.send(Forget, AttachReq{Row: 1, Run: "r1"})
	ctl.expect(Forgot)
	if got := ctl.list(); len(got) != 0 {
		t.Fatalf("list after forget = %+v, want empty", got)
	}
}

func TestServer_ExitBySignalHasNullCode(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	info := c.launch(1, `echo up; sleep 5`)
	c.outputUntil(func(s string) bool { return strings.Contains(s, "up") })
	_ = syscall.Kill(-info.Pid, syscall.SIGKILL)
	p := c.expect(Exit)
	if string(p) != `{"code":null}` {
		t.Fatalf("exit payload = %s, want {\"code\":null}", p)
	}
}

func TestServer_ResizeSendsSigwinch(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `trap "echo W" WINCH; echo ready; while :; do sleep 0.05; done`)
	c.outputUntil(func(s string) bool { return strings.Contains(s, "ready") })
	// Same size both times; the second waits for the first trap because
	// pending signals coalesce.
	for range 2 {
		c.send(Resize, ResizeReq{Cols: 80, Rows: 24})
		c.outputUntil(func(s string) bool { return strings.Contains(s, "W") })
	}
}

// A resize that reaches a session after its exit closed the PTY is a no-op:
// no error frame, and the next request is answered normally.
func TestServer_ResizeAfterExitIsNoop(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `exit 0`)
	c.expect(Exit)
	c.send(Resize, ResizeReq{Cols: 100, Rows: 30})
	c.send(List, nil)
	c.expect(Listed)
}

func TestServer_AttachTakesOver(t *testing.T) {
	path := startServer(t, Options{})
	c1 := dial(t, path)
	c1.launch(1, `while :; do echo tick; sleep 0.1; done`)
	c2 := dial(t, path)
	c2.send(Attach, AttachReq{Row: 1, Run: "r1"})
	c2.expect(Attached)
	if msg := errMsg(t, c1.expect(Error)); msg != TakenOver {
		t.Fatalf("first connection error = %q, want %q", msg, TakenOver)
	}
	ft, p, err := c1.readErr()
	if err == nil {
		t.Fatalf("first connection got frame %#x (%s) after the takeover error, want EOF", ft, p)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("first connection still open after takeover")
	}
	c2.outputUntil(func(s string) bool { return strings.Contains(s, "tick") })
}

func TestServer_AttachReplaysModes(t *testing.T) {
	path := startServer(t, Options{})
	c1 := dial(t, path)
	c1.launch(1, `printf '\033[>5u\033[?2004h'; echo hi; sleep 5`)
	c1.outputUntil(func(s string) bool { return strings.Contains(s, "hi") })
	_ = c1.nc.Close()

	c2 := dial(t, path)
	c2.send(Attach, AttachReq{Row: 1, Run: "r1"})
	c2.expect(Attached)
	ft, p := c2.read()
	// The kitty keyboard flags come back once, after the tail, so Shift+Return
	// still arrives as itself and the agent's later pop clears them.
	got := string(p)
	if ft != Output || !strings.HasPrefix(got, "\x1b[?2004h") || !strings.Contains(got, "hi") ||
		strings.Count(got, "\x1b[>5u") != 1 || !strings.HasSuffix(got, "\x1b[>5u") {
		t.Fatalf("replay = %#x %q, want the mode prefix, the tail, then the keyboard state", ft, p)
	}
}

func TestServer_AttachExitedSession(t *testing.T) {
	onExit, exited := exitsRecorded()
	path := startServer(t, Options{exitRecorded: onExit})
	c1 := dial(t, path)
	c1.launch(1, `echo last words; exit 4`)
	_ = c1.nc.Close()
	<-exited
	c2 := dial(t, path)
	c2.send(Attach, AttachReq{Row: 1, Run: "r1"})
	var info SessionInfo
	if err := json.Unmarshal(c2.expect(Attached), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Exited || info.Code == nil || *info.Code != 4 {
		t.Fatalf("attached = %+v, want exited with code 4", info)
	}
	ft, p := c2.read()
	if ft != Output || !strings.Contains(string(p), "last words") {
		t.Fatalf("after Attached got %#x %q, want the replay", ft, p)
	}
	if p := c2.expect(Exit); string(p) != `{"code":4}` {
		t.Fatalf("exit payload = %s", p)
	}
}

func TestServer_Errors(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.send(Attach, AttachReq{Row: 9, Run: "nope"})
	if msg := errMsg(t, c.expect(Error)); !strings.Contains(msg, "no session") {
		t.Fatalf("attach unknown: %q", msg)
	}
	c.launch(1, `sleep 5`)
	c2 := dial(t, path)
	c2.send(Forget, AttachReq{Row: 1, Run: "r1"})
	if msg := errMsg(t, c2.expect(Error)); !strings.Contains(msg, "running") {
		t.Fatalf("forget running: %q", msg)
	}
}

func TestServer_UnknownFrameIsSkipped(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.send(FrameType(0x7E), []byte("from a newer app"))
	if got := c.list(); len(got) != 0 {
		t.Fatalf("list = %+v", got)
	}
}

func TestServer_HelloVersionMismatchCloses(t *testing.T) {
	path := startServer(t, Options{})
	c := dialRaw(t, path)
	c.send(Hello, HelloMsg{Version: ProtocolVersion + 1})
	if ft, _ := c.read(); ft != Error {
		t.Fatalf("reply = %#x, want Error", ft)
	}
	if _, _, err := c.readErr(); err == nil {
		t.Fatal("connection still open after a version mismatch")
	}
}

// serveIdle serves a fresh socket with an IdleExit no test waits out; a send
// on the returned kick is that time passing now (Options.idleElapsed).
func serveIdle(t *testing.T, ctx context.Context) (path string, kick chan<- struct{}, done <-chan error) {
	t.Helper()
	path = socketPath(t)
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := make(chan struct{})
	served := make(chan error, 1)
	go func() {
		served <- NewServer(Options{IdleExit: time.Hour, idleElapsed: elapsed}).Serve(ctx, l)
	}()
	return path, elapsed, served
}

// requireIdleExit passes the idle time until Serve returns: at most twice — a
// change still queued for the idle check restarts the wait once.
func requireIdleExit(t *testing.T, kick chan<- struct{}, done <-chan error) {
	t.Helper()
	for range 3 {
		select {
		case kick <- struct{}{}:
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve = %v", err)
			}
			return
		}
	}
	t.Fatal("Serve still running after the idle time passed with nothing to keep it")
}

func TestServer_IdleExit(t *testing.T) {
	_, kick, done := serveIdle(t, context.Background())
	requireIdleExit(t, kick, done)
}

// The idle timer itself ends Serve: an IdleExit of a nanosecond has passed
// as soon as it is armed, so nothing is waited out.
func TestServer_IdleExitOnItsTimer(t *testing.T) {
	l, err := Listen(socketPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := NewServer(Options{IdleExit: time.Nanosecond}).Serve(context.Background(), l); err != nil {
		t.Fatalf("Serve = %v", err)
	}
}

// The app's control connection is bound to no session: it does not keep an
// idle host alive, so a newer host binary can take over.
func TestServer_IdleExitIgnoresUnboundConnection(t *testing.T) {
	path, kick, done := serveIdle(t, context.Background())
	c := dial(t, path)
	if got := c.list(); len(got) != 0 {
		t.Fatalf("list = %+v", got)
	}
	requireIdleExit(t, kick, done)
}

// A connection attached to a session keeps the host up.
func TestServer_IdleExitWaitsForBoundConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	path, kick, served := serveIdle(t, ctx)
	done := make(chan error, 1)
	go func() { done <- <-served }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	c := dial(t, path)
	c.launch(1, `exit 0`)
	c.expect(Exit)
	ctl := dial(t, path)
	ctl.send(Forget, AttachReq{Row: 1, Run: "r1"})
	ctl.expect(Forgot)
	// Each accepted kick is a pass of Serve's loop that did not return after
	// the kick before it: the fourth checks the third.
	for range 4 {
		select {
		case err := <-done:
			done <- err // for the cleanup
			t.Fatalf("Serve returned (%v) while a connection is still bound", err)
		case kick <- struct{}{}:
		}
	}
	_ = c.nc.Close()
	// The host sees the close on the connection's own goroutine, at a moment
	// the test cannot observe: pass the idle time until Serve returns. A host
	// that never lets go hangs here until go test -timeout.
	for exited := false; !exited; {
		select {
		case kick <- struct{}{}:
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve = %v", err)
			}
			exited = true
		}
	}
	done <- nil // for the cleanup
}

func TestListen_StaleSocketIsReplaced(t *testing.T) {
	path := socketPath(t)
	old, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = old.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}
	l, err := Listen(path)
	if err != nil {
		t.Fatalf("Listen over a stale socket: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, want 0600", fi.Mode().Perm())
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("dial re-bound socket: %v", err)
	}
	_ = c.Close()
}

func TestListen_LiveHostReturnsErrHostRunning(t *testing.T) {
	path := socketPath(t)
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if _, err := Listen(path); !errors.Is(err, ErrHostRunning) {
		t.Fatalf("second Listen = %v, want ErrHostRunning", err)
	}
	// A live listener that holds no lock file is still detected by
	// dialing it.
	path2 := socketPath(t)
	raw, err := net.Listen("unix", path2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := Listen(path2); !errors.Is(err, ErrHostRunning) {
		t.Fatalf("Listen on a live socket = %v, want ErrHostRunning", err)
	}
}

func TestServer_HostedChildKeepsDefaultSighup(t *testing.T) {
	// The host process catches SIGHUP the way the CLI does; a hosted child
	// must still die of SIGHUP rather than inherit an ignored disposition.
	t.Cleanup(DiscardHangup())
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `kill -HUP $$; echo survived`)
	var out strings.Builder
	for {
		ft, p := c.read()
		if ft == Exit {
			if string(p) != `{"code":null}` {
				t.Fatalf("exit = %s, want killed by a signal", p)
			}
			break
		}
		if ft != Output {
			t.Fatalf("got frame %#x", ft)
		}
		out.Write(p)
	}
	if strings.Contains(out.String(), "survived") {
		t.Fatalf("child survived SIGHUP: %q", out.String())
	}
}

// headlessProbe asks what Claude Code asks at startup, then writes the first
// n bytes it reads back, made visible by cat -v, to out (stdout when empty).
func headlessProbe(n int, out string) string {
	redirect := ""
	if out != "" {
		redirect = " > '" + out + "'"
	}
	return `stty raw -echo; printf '\033[?u\033[c'; ` +
		`r=$(dd bs=1 count=` + strconv.Itoa(n) + ` 2>/dev/null | cat -v); printf 'GOT:%s:END\r\n' "$r"` + redirect + `; exec sleep 60`
}

func TestServer_DetachedSessionGetsTheTerminalQueryAnswers(t *testing.T) {
	path := startServer(t, Options{})
	// The probe reports through a FIFO: attaching a viewer to read its output
	// would bind one, and a bound viewer answers for itself.
	fifo := filepath.Join(t.TempDir(), "probe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	c := dial(t, path)
	want := "\x1b[?0u" + primaryDAReply
	c.send(Launch, LaunchReq{
		Row: 1, Run: "r1", Executable: "/bin/sh", Args: []string{"-c", headlessProbe(len(want), fifo)},
		Cwd: os.TempDir(), Cols: 80, Rows: 24, Detach: true,
	})
	var info SessionInfo
	if err := json.Unmarshal(c.expect(Launched), &info); err != nil {
		t.Fatal(err)
	}
	if info.Pid <= 0 {
		t.Fatalf("launched pid = %d", info.Pid)
	}
	t.Cleanup(func() { reap(t, path, info) })

	// Without the answers the probe waits in dd forever and never opens the
	// FIFO: fail before the package timeout so the cleanup reaps the probe.
	type result struct {
		b   []byte
		err error
	}
	read := make(chan result, 1)
	go func() {
		b, err := os.ReadFile(fifo)
		read <- result{b, err}
	}()
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Minute)
	}
	var got []byte
	select {
	case r := <-read:
		if r.err != nil {
			t.Fatal(r.err)
		}
		got = r.b
	case <-time.After(time.Until(deadline) / 2):
		_ = syscall.Kill(-info.Pid, syscall.SIGKILL)
		// A writer that opens and closes the FIFO ends the reader's
		// blocked open, so its goroutine does not outlive the test.
		if w, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("the probe never got its answers: the host did not answer the queries")
	}
	if !strings.Contains(string(got), "GOT:^[[?0u^[[?65;4;1;2;6;21;22;17;28c:END") {
		t.Fatalf("probe read %q, want the host's answers to the queries", got)
	}
}

func TestServer_BoundViewerAnswersItself(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, headlessProbe(1, ""))
	c.outputUntil(func(s string) bool { return strings.Contains(s, "\x1b[c") })
	c.send(Input, []byte("X"))
	got := c.outputUntil(func(s string) bool { return strings.Contains(s, ":END") })
	if !strings.Contains(got, "GOT:X:END") {
		t.Fatalf("output = %q, want the viewer's byte first: the host must not answer for a bound viewer", got)
	}
}

func TestServer_HelloOKListsReplayEnd(t *testing.T) {
	path := startServer(t, Options{})
	cl, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cl.Close() }()
	if !slices.Contains(cl.Features(), FeatureReplayEnd) {
		t.Fatalf("features = %v, want %q", cl.Features(), FeatureReplayEnd)
	}
}

func TestServer_AttachEndsTheReplayBeforeLiveOutput(t *testing.T) {
	path := startServer(t, Options{})
	c := dial(t, path)
	c.launch(1, `printf 'before\r\n'; read x; printf 'live:%s\r\n' "$x"; exec sleep 60`)
	c.outputUntil(func(s string) bool { return strings.Contains(s, "before") })

	v := dial(t, path)
	v.send(Attach, AttachReq{Row: 1, Run: "r1"})
	v.expect(Attached)
	// A host that never sends ReplayEnd fails the read here, not the package.
	if deadline, ok := t.Deadline(); ok {
		_ = v.nc.SetReadDeadline(time.Now().Add(time.Until(deadline) / 2))
	}
	var replay strings.Builder
	for {
		ft, p := v.read()
		if ft == ReplayEnd {
			break
		}
		if ft != Output {
			t.Fatalf("got frame %#x (%s) before ReplayEnd", ft, p)
		}
		replay.Write(p)
	}
	if !strings.Contains(replay.String(), "before") {
		t.Fatalf("replay = %q, want the earlier output", replay.String())
	}
	v.send(Input, []byte("go\r"))
	v.outputUntil(func(s string) bool { return strings.Contains(s, "live:go") })
}
