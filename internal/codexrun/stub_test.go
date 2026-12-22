package codexrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

// The test binary plays every process: codex-run itself (`run <args…>`), its
// guard (the guard's own arguments, with this package's Guard), its
// app-server (`app-server …`) and its screen or a plain Codex (any other
// arguments). Each one connects to the test's control socket, says who it is
// and then does only what the test tells it, so no test waits on a clock.
const (
	ctlEnv   = "CODEXRUN_TEST_CTL"
	dirEnv   = "CODEXRUN_TEST_SOCKET_DIR"
	guardEnv = "CODEXRUN_TEST_GUARD_EXE"  // codex-run's Options.GuardExe
	muteEnv  = "CODEXRUN_TEST_GUARD_MUTE" // a guard that never says ready
	shimEnv  = "CODEXRUN_TEST_SHIM"       // the app-server behind npm's old shim
	probeEnv = "CODEXRUN_TEST_PROBE"      // codex-run holds at its first answer from the socket
	dialEnv  = "CODEXRUN_TEST_DIAL"       // a process that dials this socket and holds it until stdin ends
)

func TestMain(m *testing.M) {
	ctl := os.Getenv(ctlEnv)
	switch {
	case os.Getenv(dialEnv) != "":
		os.Exit(dialHelper(os.Getenv(dialEnv)))
	case ctl == "":
		os.Exit(m.Run())
	case len(os.Args) > 1 && os.Args[1] == "run":
		os.Exit(runHelper(ctl, os.Args[2:]))
	case len(os.Args) == 5 && slices.Equal(os.Args[1:4], []string{"workbench", "codex-run", GuardArg}):
		os.Exit(guardHelper(ctl, os.Args[4]))
	case os.Getenv(shimEnv) != "" && len(os.Args) > 1 && os.Args[1] == "app-server":
		shimMain(ctl)
	default:
		stubMain(ctl)
	}
}

// dialHelper connects to the unix socket path and holds the connection
// until its stdin ends.
func dialHelper(path string) int {
	c, err := net.Dial("unix", path) //nolint:gosec // the test's own socket
	if err != nil {
		return 2
	}
	defer func() { _ = c.Close() }()
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

type hello struct {
	Role   string
	PID    int
	Args   []string
	Socket string
	HasEnv bool
}

type command struct {
	Do  string
	Arg []byte // bytes: JSON would repair a broken UTF-8 string
}

// ctlConn is a helper process's side of the control socket.
type ctlConn struct {
	mu sync.Mutex
	c  net.Conn
	in *bufio.Scanner
}

func dialCtl(ctl, role string) *ctlConn {
	c, err := net.Dial("unix", ctl) //nolint:gosec // the test's own socket
	if err != nil {
		os.Exit(98)
	}
	in := bufio.NewScanner(c)
	in.Buffer(nil, 1<<20)
	socket, has := os.LookupEnv(SocketEnv)
	b, _ := json.Marshal(hello{Role: role, PID: os.Getpid(), Args: os.Args[1:], Socket: socket, HasEnv: has})
	conn := &ctlConn{c: c, in: in}
	conn.event(string(b))
	return conn
}

func (c *ctlConn) event(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = fmt.Fprintln(c.c, s)
}

func (c *ctlConn) next() (command, bool) {
	if !c.in.Scan() {
		return command{}, false
	}
	var cmd command
	if json.Unmarshal(c.in.Bytes(), &cmd) != nil {
		os.Exit(97)
	}
	return cmd, true
}

// ctlClock is codex-run's clock: a duration passes when the test fires it,
// and stays passed.
type ctlClock struct {
	c     *ctlConn
	mu    sync.Mutex
	fired map[string]bool
	wait  map[string][]chan time.Time
}

func (k *ctlClock) After(d time.Duration) <-chan time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	ch := make(chan time.Time, 1)
	if k.fired[d.String()] {
		ch <- time.Time{}
		return ch
	}
	k.wait[d.String()] = append(k.wait[d.String()], ch)
	k.c.event("after " + d.String())
	return ch
}

func (k *ctlClock) fire(d string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fired[d] = true
	for _, ch := range k.wait[d] {
		ch <- time.Time{}
	}
	k.wait[d] = nil
}

// clock is the helper's ctlClock: every command it reads fires a duration,
// but "gc", which collects the garbage and says "did gc".
func (c *ctlConn) clock() *ctlClock {
	k := &ctlClock{c: c, fired: map[string]bool{}, wait: map[string][]chan time.Time{}}
	go func() {
		for {
			cmd, ok := c.next()
			if !ok {
				return
			}
			if cmd.Do == "gc" {
				collect()
				c.event("did gc")
				continue
			}
			k.fire(string(cmd.Arg))
		}
	}()
	return k
}

// collect runs the garbage collector and every finalizer it queued, as Go
// does by itself at least every 2 minutes. Finalizers of one batch run
// newest first, so a sentinel of a later GC may run before the older
// finalizers: each round therefore waits for its own sentinel and then
// yields once more, giving the finalizer goroutine the rest of the queue.
func collect() {
	for range 3 {
		ran := make(chan struct{})
		runtime.SetFinalizer(new([16]int64), func(*[16]int64) { close(ran) })
		runtime.GC()
		<-ran
		runtime.Gosched()
	}
}

func runHelper(ctl string, args []string) int {
	c := dialCtl(ctl, "run")
	k := c.clock()
	o := Options{SocketDir: os.Getenv(dirEnv), After: k.After, GuardExe: os.Getenv(guardEnv)}
	if os.Getenv(probeEnv) != "" {
		// A stop is in the runner's channel once this returns: the test
		// signals after "probed", this waits for its own copy of it and
		// puts it in the runner's channel. os/signal feeds each channel in
		// turn and never blocks, so that one may already hold its copy:
		// then it is full, as no one reads it while the runner waits here.
		got := make(chan os.Signal, 1)
		signal.Notify(got, syscall.SIGTERM)
		o.probed = func(stop chan<- os.Signal) {
			c.event("probed")
			sig := <-got
			select {
			case stop <- sig:
			default: // os/signal's copy is there
			}
		}
	}
	return Run(context.Background(), args, o)
}

// guardHelper is the guard with the ctl clock, reporting each kill: "kill
// <signal>" to the app-server it was given, "kill <signal> native" to the
// one codex-run named behind it.
func guardHelper(ctl, pid string) int {
	c := dialCtl(ctl, "guard")
	k := c.clock()
	n, err := strconv.Atoi(pid)
	if err != nil {
		return 91
	}
	if os.Getenv(muteEnv) != "" {
		for {
			if _, ok := c.next(); !ok {
				return 0
			}
		}
	}
	return Guard(n, os.NewFile(3, "pipe"), GuardOptions{After: k.After, Signal: func(pid int, sig syscall.Signal) error {
		if pid == n {
			c.event("kill " + sig.String())
		} else {
			c.event("kill " + sig.String() + " native")
		}
		return syscall.Kill(pid, sig)
	}})
}

// shimMain is npm's codex shim on a Node without execve: it starts the
// app-server as its child, in codex-run's process group as npm's does,
// passes on only the first signal and ends as the child did.
func shimMain(ctl string) {
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	c := dialCtl(ctl, "shim")
	child := exec.Command(os.Args[0], os.Args[1:]...)
	child.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, shimEnv+"=") })
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if child.Start() != nil {
		os.Exit(90)
	}
	done := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(done)
	}()
	forwarded := false
	for {
		select {
		case s := <-sigs:
			c.event("signal " + s.String())
			if !forwarded {
				forwarded = true
				_ = child.Process.Signal(s)
			}
		case <-done:
			if ws, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				os.Exit(128 + int(ws.Signal()))
			}
			os.Exit(child.ProcessState.ExitCode())
		}
	}
}

// stubListener keeps the stub's socket open: a collected one closes.
var stubListener net.Listener

// stubMain is one codex process. It never ends on SIGHUP, SIGTERM or SIGINT
// by itself: it reports the signal and the test decides.
func stubMain(ctl string) {
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	role := "screen"
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		role = "server"
	}
	c := dialCtl(ctl, role)
	go func() {
		for s := range sigs {
			c.event("signal " + s.String())
		}
	}()
	for {
		cmd, ok := c.next()
		if !ok {
			os.Exit(96) // the test is gone
		}
		switch cmd.Do {
		case "listen": // as codex: the path is a link into codex-daemon-<uid>
			link := strings.TrimPrefix(os.Args[3], "unix://")
			ln, err := net.Listen("unix", string(cmd.Arg))
			if err != nil {
				os.Exit(95)
			}
			stubListener = ln
			if os.Symlink(string(cmd.Arg), link) != nil {
				os.Exit(94)
			}
		case "unlink": // codex removes the link; its socket is still there
			if os.Remove(strings.TrimPrefix(os.Args[3], "unix://")) != nil {
				os.Exit(92)
			}
		case "serve-ws": // as the app-server: WebSocket on its socket
			go serveWS()
		case "drop": // the app-server ends its side of the screen's connection
			_ = (<-stubWS).CloseNow()
		case "connect": // as the screen: connect to --remote
			if connectWS(false) != nil {
				os.Exit(91)
			}
		case "connect-exit": // as "connect", and exit 0 once the link is closed
			if connectWS(true) != nil {
				os.Exit(91)
			}
		case "disconnect": // the screen leaves its side
			_ = stubScreenWS.CloseNow()
		case "say":
			_, _ = os.Stdout.Write(cmd.Arg)
		case "raw":
			if _, err := term.MakeRaw(0); err != nil {
				os.Exit(93)
			}
		case "exit":
			n, _ := strconv.Atoi(string(cmd.Arg))
			os.Exit(n)
		}
		c.event("did " + cmd.Do)
	}
}

// stubWS carries the app-server stub's WebSocket connections to "drop".
var stubWS = make(chan *websocket.Conn, 4)

// stubScreenWS is the screen stub's connection.
var stubScreenWS *websocket.Conn

func serveWS() {
	hs := &http.Server{ReadHeaderTimeout: readyLimit, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		stubWS <- c
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				return
			}
		}
	})}
	_ = hs.Serve(stubListener)
}

func connectWS(exitOnClose bool) error {
	i := slices.Index(os.Args, "--remote")
	if i < 0 || i+1 >= len(os.Args) {
		return errors.New("no --remote")
	}
	path := strings.TrimPrefix(os.Args[i+1], "unix://")
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
	c, _, err := websocket.Dial(context.Background(), "ws://localhost/", &websocket.DialOptions{HTTPClient: client, CompressionMode: websocket.CompressionDisabled}) //nolint:bodyclose // Dial closes it
	if err != nil {
		return err
	}
	stubScreenWS = c
	go func() {
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				if exitOnClose {
					os.Exit(0)
				}
				return
			}
		}
	}()
	return nil
}

// peer is the test's side of one helper process.
type peer struct {
	hello
	t      *testing.T
	r      *rig
	c      net.Conn
	events chan string
}

func (p *peer) send(do, arg string) {
	p.t.Helper()
	b, _ := json.Marshal(command{Do: do, Arg: []byte(arg)})
	if _, err := fmt.Fprintln(p.c, string(b)); err != nil {
		p.t.Fatalf("%s: send %s: %v", p.Role, do, err)
	}
}

// expect waits for one event and skips the others.
func (p *peer) expect(want string) {
	p.t.Helper()
	exited := p.r.exited
	for {
		select {
		case e, ok := <-p.events:
			if !ok {
				p.t.Fatalf("%s ended without %q", p.Role, want)
			}
			if e == want {
				return
			}
		case <-p.r.limit:
			p.t.Fatalf("%s: no %q before the test's deadline", p.Role, want)
		case <-exited:
			if syscall.Kill(p.PID, 0) == nil {
				p.t.Fatalf("the process under test ended (%v) and left its %s", p.r.cmd.ProcessState, p.Role)
			}
			exited = nil // p ended before it: read what p still said
		}
	}
}

// trySend is send to a peer that may have ended already.
func (p *peer) trySend(do, arg string) {
	b, _ := json.Marshal(command{Do: do, Arg: []byte(arg)})
	_, _ = fmt.Fprintln(p.c, string(b))
}

// await waits for want from p alone, whatever became of codex-run: it
// fails once p has ended without saying it.
func (p *peer) await(want string) {
	p.t.Helper()
	for {
		e, ok := p.next()
		if !ok {
			p.t.Fatalf("%s ended without %q", p.Role, want)
		}
		if e == want {
			return
		}
	}
}

// rest is everything p says until it ends.
func (p *peer) rest() []string {
	p.t.Helper()
	var said []string
	for {
		e, ok := p.next()
		if !ok {
			return said
		}
		said = append(said, e)
	}
}

// nextSignal is the next signal p got.
func (p *peer) nextSignal() string {
	p.t.Helper()
	for {
		e, ok := p.next()
		if !ok {
			p.t.Fatalf("%s ended without a signal", p.Role)
		}
		if s, ok := strings.CutPrefix(e, "signal "); ok {
			return s
		}
	}
}

// next is p's next event, false once p has ended. A wait that would run
// past the test's deadline fails the test instead, so the cleanup still
// reaps every process.
func (p *peer) next() (string, bool) {
	p.t.Helper()
	select {
	case e, ok := <-p.events:
		return e, ok
	case <-p.r.limit:
		p.t.Fatalf("%s: still waiting at the test's deadline", p.Role)
		return "", false
	}
}

func (p *peer) do(what, arg string) {
	p.t.Helper()
	p.send(what, arg)
	p.expect("did " + what)
}

// rig is one codex-run under test, a real process in its own group, or one
// guard (guard_test.go).
type rig struct {
	t      *testing.T
	cmd    *exec.Cmd
	run    *peer
	guard  *peer // once spawned saw it
	shim   *peer // the launcher in front of the app-server, if any
	peers  map[string]chan *peer
	ctl    string // the socket every helper dials
	exited chan struct{}
	limit  chan struct{} // closed shortly before the test binary's -timeout
	socks  string        // codex-run's socket folder
	daemon string        // the folder codex keeps its own sockets in
	errOut string        // its stderr, a file
	env    []string      // more environment for codex-run
}

// shortDir is a temp folder whose sockets fit sockaddr_un.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cxr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func newRig(t *testing.T) *rig {
	t.Helper()
	if !GuardSupported() {
		t.Skip("no guard on this system: codex-run runs plain Codex")
	}
	r := &rig{t: t, peers: map[string]chan *peer{}, exited: make(chan struct{}), limit: deadline(t), socks: shortDir(t)}
	r.daemon = filepath.Join(shortDir(t), "codex-daemon-"+strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(r.daemon, 0o700); err != nil {
		t.Fatal(err)
	}
	return r
}

// deadline closes a little before go test's -timeout, which would end the
// binary without any cleanup: a wait past it fails the test instead. It
// never closes without a -timeout.
func deadline(t *testing.T) chan struct{} {
	limit := make(chan struct{})
	if d, ok := t.Deadline(); ok {
		left := time.Until(d)
		stop := time.AfterFunc(left-min(left/10, 30*time.Second), func() { close(limit) })
		t.Cleanup(func() { stop.Stop() })
	}
	return limit
}

// listenCtl opens the control socket the helper processes dial.
func (r *rig) listenCtl() string {
	r.t.Helper()
	ctl := filepath.Join(shortDir(r.t), "ctl")
	ln, err := net.Listen("unix", ctl)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = ln.Close() })
	for _, role := range []string{"run", "guard", "shim", "server", "screen", "sentinel"} {
		r.peers[role] = make(chan *peer, 4)
	}
	r.ctl = ctl
	go r.accept(ln)
	return ctl
}

// start runs codex-run with args after the codex binary.
func (r *rig) start(stdin *os.File, args ...string) {
	r.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	ctl := r.listenCtl()

	errFile, err := os.CreateTemp(r.t.TempDir(), "stderr")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = errFile.Close() })
	r.errOut = errFile.Name()
	r.cmd = exec.Command(exe, append([]string{"run", exe}, args...)...)
	r.cmd.Env = append(os.Environ(), ctlEnv+"="+ctl, dirEnv+"="+r.socks,
		SocketEnv+"=/of/an/outer/session", "GORACE=atexit_sleep_ms=0")
	r.cmd.Env = append(r.cmd.Env, r.env...)
	if stdin != nil {
		r.cmd.Stdin = stdin
	}
	r.cmd.Stderr = errFile
	// Its own group, which its children stay in: the cleanup kills it whole.
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := r.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() {
		_ = r.cmd.Wait()
		close(r.exited)
	}()
	r.t.Cleanup(func() {
		_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
		<-r.exited
	})
	r.run = r.peer("run")
}

// accept takes the helpers in the order they dialled: each one's hello is
// read before the next connection (a helper writes it right after it
// dials), so a peer is known before any that dialled after it.
func (r *rig) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		in := bufio.NewScanner(c)
		p := &peer{t: r.t, r: r, c: c, events: make(chan string, 64)}
		if !in.Scan() || json.Unmarshal(in.Bytes(), &p.hello) != nil {
			_ = c.Close() // it ended before its hello
			continue
		}
		r.peers[p.Role] <- p
		go func() {
			defer func() { _ = c.Close() }()
			defer close(p.events)
			for in.Scan() {
				p.events <- in.Text()
			}
		}()
	}
}

// peer waits for role's hello. The process under test may end right after
// it started role; its hello is then already queued, ahead of one dialled
// now.
func (r *rig) peer(role string) *peer {
	r.t.Helper()
	select {
	case p := <-r.peers[role]:
		return p
	case <-r.limit:
		r.t.Fatalf("no %s at the test's deadline", role)
	case <-r.exited:
	}
	if p := r.queued(role); p != nil {
		return p
	}
	r.t.Fatalf("the process under test ended (%v) before its %s started: %s", r.cmd.ProcessState, role, r.stderr())
	return nil
}

// queued is role's hello if one came before now, nil if none did: a
// connection dialled now is accepted after every earlier one.
func (r *rig) queued(role string) *peer {
	r.t.Helper()
	c, err := net.Dial("unix", r.ctl)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := fmt.Fprintln(c, `{"Role":"sentinel"}`); err != nil {
		r.t.Fatal(err)
	}
	select {
	case <-r.peers["sentinel"]:
	case <-r.limit:
		r.t.Fatalf("no sentinel at the test's deadline: a helper stalls before its hello")
	}
	select {
	case p := <-r.peers[role]:
		return p
	default:
		return nil
	}
}

// up starts codex-run and its app-server, opens the app-server's socket and
// waits for the screen.
func (r *rig) up(stdin *os.File, args ...string) (server, screen *peer, target string) {
	r.t.Helper()
	r.start(stdin, args...)
	server = r.spawned()
	target = filepath.Join(r.daemon, "sock")
	server.do("listen", target)
	r.run.send("fire", readyPoll.String())
	return server, r.peer("screen"), target
}

// spawned waits for the app-server and its guard, which watches it from
// its start.
func (r *rig) spawned() (server *peer) {
	r.t.Helper()
	pid := 0
	if slices.Contains(r.env, shimEnv+"=1") {
		r.shim = r.peer("shim")
		pid = r.shim.PID
	}
	server = r.peer("server")
	if pid == 0 {
		pid = server.PID
	}
	r.guard = r.peer("guard")
	if want := []string{"workbench", "codex-run", GuardArg, strconv.Itoa(pid)}; !slices.Equal(r.guard.Args, want) {
		r.t.Errorf("guard args = %q, want %q", r.guard.Args, want)
	}
	return server
}

func (r *rig) wait() int {
	r.t.Helper()
	select {
	case <-r.exited:
	case <-r.limit:
		r.t.Fatalf("the process under test still runs at the test's deadline: %s", r.stderr())
	}
	return r.cmd.ProcessState.ExitCode()
}

func (r *rig) stderr() string {
	if r.errOut == "" {
		return "" // a guard under test: its stderr is the null device
	}
	b, err := os.ReadFile(r.errOut)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

// noTrace fails when a process of peers or the guard is alive or a socket is
// left.
func (r *rig) noTrace(peers ...*peer) {
	r.t.Helper()
	for _, p := range []*peer{r.guard, r.shim} {
		if p != nil {
			peers = append(peers, p)
		}
	}
	for _, p := range peers {
		if err := syscall.Kill(p.PID, 0); !errors.Is(err, syscall.ESRCH) {
			r.t.Errorf("the %s is still there after codex-run ended (%v)", p.Role, err)
		}
	}
	for _, dir := range []string{r.socks, r.daemon} {
		left, err := os.ReadDir(dir)
		if err != nil {
			r.t.Fatal(err)
		}
		if len(left) > 0 {
			r.t.Errorf("left in %s: %v", filepath.Base(dir), left)
		}
	}
}
