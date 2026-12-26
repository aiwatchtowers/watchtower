// Package codexrun starts Codex for a terminal session as two processes: an
// app-server and the normal Codex screen connected to it. The session host
// can then hand the session a line through the app-server's socket, whatever
// the owner has typed in the prompt.
package codexrun

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/term"
)

// SocketEnv tells the app-server's children (the hooks) its socket.
const SocketEnv = "WATCHTOWER_CODEX_SOCKET"

// GuardArg is the hidden mode of `workbench codex-run`: `workbench codex-run
// --codex-run-guard <server pid>`, with the read end of codex-run's pipe on
// fd 3 and "ready" on stdout once it watches.
const GuardArg = "--codex-run-guard"

// GuardOptions is what Guard takes besides the app-server and the pipe; the
// zero value is the real clock and kill(2).
type GuardOptions struct {
	// After is the clock, a seam for tests; nil is time.After.
	After func(time.Duration) <-chan time.Time
	// Signal sends sig to pid, a seam for tests; nil is syscall.Kill.
	Signal func(pid int, sig syscall.Signal) error
}

const (
	readyLimit = 10 * time.Second
	// guardLimit is how long its guard may take to say it watches.
	guardLimit = 5 * time.Second
	readyPoll  = 50 * time.Millisecond
	// stopGrace stays under the session host's own 3 s: the host kills the
	// group only while codex-run is alive.
	stopGrace = 2 * time.Second
	// secondTerm is the pause before the app-server's second SIGTERM: its
	// first one only drains the running turn.
	secondTerm = 200 * time.Millisecond
	// outputDelay is how long an ended app-server's output may stay open in
	// a process it started.
	outputDelay = 200 * time.Millisecond
	tailSize    = 4 << 10
	// relayGrace is how long a broken relay waits for the app-server's own
	// end, which then names the cause.
	relayGrace = 500 * time.Millisecond
)

// leaveScreen undoes the terminal modes of a Codex screen that a signal
// stopped: mouse and focus reports, bracketed paste, the keyboard protocol,
// the alternate screen, the hidden cursor.
const leaveScreen = "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1004l\x1b[?2004l\x1b[<u\x1b[?1049l\x1b[?25h"

// Options is what Run needs besides the launch line.
type Options struct {
	// SocketDir is the owner's private folder for the app-server's socket;
	// empty means there is none, so plain Codex runs.
	SocketDir string
	// After is the clock, a seam for tests; nil is time.After.
	After func(time.Duration) <-chan time.Time
	// GuardExe runs the guard; empty is this executable. A seam for tests.
	GuardExe string
	// Register gives the session host the thread the screen opened ("" while
	// it switches) at socket, for the run codex-run is; nil registers
	// nothing. The relay calls it on a goroutine of its own, newest value
	// only, with a revision that grows with each value, and sends a failed
	// one again unless it wraps ErrRefused; ctx ends when codex-run does. It
	// prints nothing: nothing may print under the screen.
	Register func(ctx context.Context, socket, thread string, revision uint64) error
	// Log takes the relay's lines about its gate (RelayOptions.Log); it
	// must not print under the screen. nil logs nothing.
	Log func(line string)
	// probed runs once the app-server's socket answered, before codex-run
	// looks for a stop, and gets codex-run's own stop channel, which nothing
	// else reads meanwhile; a seam for tests.
	probed func(stop chan<- os.Signal)
}

type runner struct {
	after func(time.Duration) <-chan time.Time
	sigs  chan os.Signal // SIGHUP and SIGTERM: stop
	ints  chan os.Signal // SIGINT, read only until a screen runs: it may be old later
	env   []string

	probed func(stop chan<- os.Signal)
}

// Run runs args (`<codex> [-c value]… [resume <id>] [-- <prompt>]`) on this
// process's terminal and returns the exit code of the Codex screen. Without
// an app-server it runs args as they are. It returns only after every
// process it started has ended: the session host stops killing the group
// once codex-run is gone.
func Run(ctx context.Context, args []string, o Options) (exitCode int) {
	r := &runner{after: o.After, sigs: make(chan os.Signal, 1), ints: make(chan os.Signal, 1), env: envWithoutSocket(os.Environ()), probed: o.probed}
	if r.after == nil {
		r.after = time.After
	}
	signal.Notify(r.sigs, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(r.sigs)
	// A Ctrl-C reaches the whole group: once a screen runs, it decides.
	signal.Notify(r.ints, syscall.SIGINT)
	defer signal.Stop(r.ints)
	defer context.AfterFunc(ctx, func() {
		select {
		case r.sigs <- syscall.SIGTERM:
		default: // already asked to stop
		}
	})()

	plan, ok := ParseArgs(args)
	if !ok {
		return r.plain(args, "unknown launch arguments")
	}
	if o.SocketDir == "" {
		return r.plain(args, "no private folder for its socket")
	}
	if !GuardSupported() {
		return r.plain(args, "nothing on this system would end it after a kill of codex-run")
	}
	sweep(o.SocketDir, time.Now())
	socket := filepath.Join(o.SocketDir, newSocketName())
	server, err := r.startServer(plan, socket)
	if err != nil {
		return r.plain(args, "it did not start")
	}
	// The guard watches from the start: a kill of codex-run while the
	// app-server opens its socket must end it too.
	g, sig, err := r.startGuard(server, o.GuardExe)
	if sig != nil {
		r.stopServer(server, g, socket, sig)
		return 128 + int(sig.(syscall.Signal))
	}
	if err != nil {
		g.kill() // first: its pipe must not end while the app-server lives
		r.stopServer(server, nil, socket, syscall.SIGTERM)
		if g.foundNoServer() {
			err = fmt.Errorf("it ended with %s", describe(server.cmd.ProcessState))
		}
		return r.plain(args, err.Error())
	}
	sig, err = r.waitReady(server, socket)
	// Before any stop: a kill of codex-run during it leaves the later
	// steps to the guard, which must know the app-server behind a launcher.
	r.nameNative(server, g)
	if sig != nil {
		r.stopServer(server, g, socket, sig)
		return 128 + int(sig.(syscall.Signal))
	}
	if err != nil {
		r.stopServer(server, g, socket, syscall.SIGTERM)
		return r.plain(args, err.Error())
	}

	relay, err := r.startRelay(server, socket, o.Register, o.Log)
	if err != nil {
		r.stopServer(server, g, socket, syscall.SIGTERM)
		return r.plain(args, err.Error())
	}
	restore := saveTerminal()
	screen, err := r.startScreen(plan.Codex, plan.screenArgs(socket+relaySuffix))
	if err != nil {
		relay.Close()
		r.stopServer(server, g, socket, syscall.SIGTERM)
		return r.plain(args, "its screen did not start")
	}
	return r.finish(server, g, screen, relay, socket, restore)
}

// startRelay opens the relay's socket beside the app-server's link and
// relays the screen that connects to it. With register, its registrations
// name the relay's own link (relayNative) to its gate (relayGate), the
// host's way to the app-server: the relay removes the link while the host
// may hold a thread the screen left, and the gate forwards a turn/start only
// for the thread the screen shows.
func (r *runner) startRelay(server *proc, socket string, register func(ctx context.Context, socket, thread string, revision uint64) error, log func(string)) (*Relay, error) {
	target := server.target
	if target == "" {
		target = socket
	}
	o := RelayOptions{After: r.after, Log: log}
	undo := func() {}
	if register != nil {
		gate, err := net.Listen("unix", socket+relayGate)
		if err != nil {
			return nil, errors.New("its relay socket did not open")
		}
		native := socket + relayNative
		if err := os.Symlink(socket+relayGate, native); err != nil {
			_ = gate.Close() // removes its socket
			return nil, errors.New("its relay socket did not open")
		}
		o.Native, o.Gate = native, gate
		o.Register = func(ctx context.Context, thread string, rev uint64) error { return register(ctx, native, thread, rev) }
		undo = func() {
			_ = os.Remove(native)
			_ = gate.Close()
		}
	}
	ln, err := net.Listen("unix", socket+relaySuffix)
	if err != nil {
		undo()
		return nil, errors.New("its relay socket did not open")
	}
	return NewRelay(ln, target, o), nil
}

// guard is the started guard and codex-run's end of its pipe: the guard
// ends the app-server once that end closes, so it stays open until the
// app-server is reaped. Without a guard (nil) there is nothing to end.
type guard struct {
	p *proc
	w *os.File
}

// kill ends a guard that must not act: SIGKILL, reap, then close the pipe.
func (g *guard) kill() {
	if g == nil {
		return
	}
	_ = g.p.cmd.Process.Kill() // an ended guard answers ErrProcessDone
	<-g.p.done
	_ = g.w.Close()
}

// foundNoServer tells a guard that ended without a word because the
// app-server was gone before it could watch it (Guard's 0).
func (g *guard) foundNoServer() bool {
	return g != nil && g.p.cmd.ProcessState.ExitCode() == 0
}

// nameNative keeps the app-server that answered on the socket when it is
// not the process codex-run started but its child: a launcher such as npm's
// shim on an old Node, which passes on only the first signal. The stop and
// the guard send it the later ones themselves.
func (r *runner) nameNative(server *proc, g *guard) {
	pid := server.cmd.Process.Pid
	if n := server.native; n == 0 || n == pid || !childOf(n, pid) {
		server.native = 0
		return
	}
	// The guard reads it before it acts; a guard that is gone changes nothing.
	_, _ = fmt.Fprintf(g.w, "native %d\n", server.native)
}

// startGuard starts the guard of server and waits until it watches. A
// signal that asks codex-run to stop meanwhile comes back as sig, with the
// guard. On an error the guard, if any, is returned for kill.
func (r *runner) startGuard(server *proc, exe string) (*guard, os.Signal, error) {
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil, nil, fmt.Errorf("its guard did not start: %w", err)
		}
	}
	// Both pipes are close-on-exec: only the guard gets the read end of the
	// one and the write end of the other.
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("its guard did not start: %w", err)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		_, _ = pr.Close(), pw.Close()
		return nil, nil, fmt.Errorf("its guard did not start: %w", err)
	}
	defer func() { _ = readyR.Close() }()
	cmd := exec.Command(exe, "workbench", "codex-run", GuardArg, strconv.Itoa(server.cmd.Process.Pid))
	cmd.Env = r.env
	cmd.ExtraFiles = []*os.File{pr}
	cmd.Stdout = readyW // stdin and stderr: the null device, never the terminal
	p, err := start(cmd, nil)
	_, _ = pr.Close(), readyW.Close()
	if err != nil {
		_ = pw.Close()
		return nil, nil, fmt.Errorf("its guard did not start: %w", err)
	}
	g := &guard{p: p, w: pw}
	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(readyR).ReadString('\n') // EOF once the guard ended
		ready <- line == "ready\n"
	}()
	select {
	case ok := <-ready:
		if !ok { // it ended, or said something else
			return g, nil, errors.New("its guard did not start")
		}
		return g, r.waiting(), nil
	case <-r.after(guardLimit):
		return g, nil, fmt.Errorf("its guard was not ready in %s", guardLimit)
	case sig := <-r.sigs:
		return g, sig, nil
	case sig := <-r.ints:
		return g, sig, nil
	}
}

// finish waits for the end of the session, ends what is left of it and
// returns codex-run's exit code. One cause can end several processes (a
// hang-up reaches the whole group), so a fixed order says why the session
// ends, not what was seen first: a stop signal, the screen's own end, and
// only then a lost app-server.
//
// A relay whose link broke (nil: none) stops the session like a lost
// app-server, even when the screen ended on that break; the app-server's own
// end, if it comes within relayGrace, is what the line names then. One whose
// screen left its side only waits for the screen's own end.
func (r *runner) finish(server *proc, g *guard, screen *proc, relay *Relay, socket string, restore func()) int {
	var sig os.Signal
	var broken <-chan struct{}
	if relay != nil {
		broken = relay.Broken()
		defer relay.Close()
	}
	select {
	case <-screen.done:
	case <-server.done:
	case sig = <-r.sigs:
	case <-broken:
	}
	if sig == nil {
		select {
		case sig = <-r.sigs:
		default:
		}
	}
	broke := false
	select {
	case <-broken: // recorded before the screen heard of it
		broke = true
	default:
	}
	if broke && sig == nil && !server.ended() {
		// The link breaks when the app-server dies: its exit code and
		// output say more than the link's end. A stop still wins (P31).
		sig = r.grace(server.done)
	}
	serverGone := server.ended()
	screenEnded := screen.ended()
	lost := sig == nil && (!screenEnded || broke)
	failed := sig == nil && server.ended() && serverFailed(server.cmd.ProcessState)

	send := sig
	if send == nil {
		send = syscall.SIGTERM
	}
	r.stopServer(server, g, socket, send, screen)
	if !screenEnded {
		restore()
	}
	if lost {
		if broke && !serverGone {
			reportRelay(relay.Err())
		} else {
			reportServer(server, ", so the session was stopped; resume it to go on")
		}
		return 1
	}
	if failed {
		reportServer(server, "")
	}
	return screen.exitCode()
}

// grace waits relayGrace for done, the app-server's end. A stop signal that
// comes meanwhile is returned, one queued as the wait ends too: select picks
// any ready case, so the stop is looked for once more.
func (r *runner) grace(done <-chan struct{}) os.Signal {
	select {
	case <-done:
	case sig := <-r.sigs:
		return sig
	case <-r.after(relayGrace):
	}
	select {
	case sig := <-r.sigs:
		return sig
	default:
		return nil
	}
}

// serverFailed tells an app-server that broke from one that ended well or by
// a signal that ends the whole session.
func serverFailed(s *os.ProcessState) bool {
	if ws, ok := s.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return !slices.Contains([]syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}, ws.Signal())
	}
	return s.ExitCode() > 0
}

// reportServer prints the app-server's end and the last of its output on the
// terminal, and nowhere else.
func reportServer(server *proc, then string) {
	fmt.Fprintf(os.Stderr, "[Watchtower] Codex's app-server ended (%s)%s. Its last output: %s\n",
		describe(server.cmd.ProcessState), then, server.output)
}

// reportRelay prints why the link between the screen and its app-server
// broke, on the terminal and nowhere else.
func reportRelay(err error) {
	t := &tail{}
	_, _ = t.Write([]byte(err.Error()))
	fmt.Fprintf(os.Stderr, "[Watchtower] The link between Codex's screen and its app-server broke (%s), so the session was stopped; resume it to go on.\n", t)
}

// plain runs args as they are, as before codex-run.
func (r *runner) plain(args []string, why string) int {
	if sig := r.waiting(); sig != nil {
		return 128 + int(sig.(syscall.Signal)) // it may be what ended the app-server
	}
	fmt.Fprintf(os.Stderr, "[Watchtower] Codex runs without its app-server (%s): messages reach this session through its prompt.\n", why)
	codex, err := r.startScreen(args[0], args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "[Watchtower] cannot start Codex: %v\n", err)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			return 127 // the shell's code, which a session start looks for
		}
		return 126
	}
	select {
	case <-codex.done:
	case sig := <-r.sigs:
		r.stop(sig, codex)
	}
	return codex.exitCode()
}

// waiting is a signal that came before any screen runs, nil without one.
func (r *runner) waiting() os.Signal {
	select {
	case sig := <-r.sigs:
		return sig
	case sig := <-r.ints:
		return sig
	default:
		return nil
	}
}

// waitReady waits until the app-server's socket accepts a connection. A
// signal that asks codex-run to stop meanwhile comes back as sig.
func (r *runner) waitReady(server *proc, socket string) (sig os.Signal, err error) {
	limit := r.after(readyLimit)
	for {
		if conn, err := net.Dial("unix", socket); err == nil {
			server.native = peerPid(conn) // Run tells whether it is behind a launcher
			_ = conn.Close()
			// Now, as codex may remove its link before the socket behind it.
			server.target, _ = os.Readlink(socket)
			if r.probed != nil {
				r.probed(r.sigs)
			}
			return r.waiting(), nil
		}
		select {
		case <-server.done:
			return nil, fmt.Errorf("it ended with %s", describe(server.cmd.ProcessState))
		case <-limit:
			return nil, fmt.Errorf("it opened no socket in %s", readyLimit)
		case sig := <-r.sigs:
			return sig, nil
		case sig := <-r.ints:
			return sig, nil
		case <-r.after(readyPoll):
		}
	}
}

// proc is one started child. It stays in codex-run's process group, so a
// hang-up of the terminal and the session host's kill reach it.
type proc struct {
	cmd    *exec.Cmd
	output *tail
	target string        // the socket behind an app-server's link, once known
	native int           // the app-server behind this launcher, 0 if none
	done   chan struct{} // closed once the child is reaped
}

func (p *proc) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func start(cmd *exec.Cmd, output *tail) (*proc, error) {
	if err := cmd.Start(); err != nil {
		return nil, err //nolint:wrapcheck // Run reports it
	}
	p := &proc{cmd: cmd, output: output, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // ProcessState has the result
		close(p.done)
	}()
	return p, nil
}

func (r *runner) startServer(plan Plan, socket string) (*proc, error) {
	output := &tail{}
	cmd := exec.Command(plan.Codex, plan.serverArgs(socket)...)
	cmd.Env = append(r.env[:len(r.env):len(r.env)], SocketEnv+"="+socket)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = outputDelay
	return start(cmd, output)
}

func (r *runner) startScreen(codex string, args []string) (*proc, error) {
	cmd := exec.Command(codex, args...)
	cmd.Env = r.env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return start(cmd, nil)
}

// exitCode is the ended child's code as a shell gives it.
func (p *proc) exitCode() int {
	if ws, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return p.cmd.ProcessState.ExitCode()
}

// stopServer ends the app-server, and with it others and its guard g, and
// removes its socket. others get sig; the app-server gets SIGTERM twice,
// secondTerm apart, as its first one only drains a running turn. The
// second and the SIGKILL also go to an app-server behind a launcher, which
// passes on only the first; after a hang-up of the whole group that pass
// is spent, so such an app-server gets one SIGTERM and a running turn ends
// by SIGKILL. What is left after stopGrace gets SIGKILL. The guard is never
// signalled before that: it ends by itself once the app-server has.
func (r *runner) stopServer(server *proc, g *guard, socket string, sig os.Signal, others ...*proc) {
	if server.target == "" { // it never answered, but may have a socket
		server.target, _ = os.Readlink(socket)
	}
	signalAll(sig, others)
	_ = server.cmd.Process.Signal(syscall.SIGTERM) // an ended child answers ErrProcessDone
	grace := r.after(stopGrace)
	select {
	case <-server.done:
	case <-r.after(secondTerm):
		server.signalNative(syscall.SIGTERM)
		_ = server.cmd.Process.Signal(syscall.SIGTERM)
	case <-grace:
		fired := make(chan time.Time)
		close(fired)
		grace = fired
	}
	ps := append(slices.Clip(others), server)
	if g != nil {
		ps = append(ps, g.p) // after the app-server: it is reaped first
	}
	reap(grace, ps...)
	if g != nil {
		_ = g.w.Close()
	}
	if server.target == "" { // or made one just now
		server.target, _ = os.Readlink(socket)
	}
	removeSocket(socket, server.target)
}

// stop sends sig to ps, SIGKILL to what is left after stopGrace, and returns
// once all are reaped.
func (r *runner) stop(sig os.Signal, ps ...*proc) {
	signalAll(sig, ps)
	reap(r.after(stopGrace), ps...)
}

// reap waits for ps in order and sends SIGKILL to all that are left once
// grace has passed.
func reap(grace <-chan time.Time, ps ...*proc) {
	for _, p := range ps {
		select {
		case <-p.done:
		case <-grace:
			signalAll(syscall.SIGKILL, ps)
			<-p.done
		}
	}
}

// signalAll sends sig to ps; a SIGKILL also reaches the app-server behind
// a launcher, first, so it is not left without one.
func signalAll(sig os.Signal, ps []*proc) {
	for _, p := range ps {
		if sig == syscall.SIGKILL {
			p.signalNative(syscall.SIGKILL)
		}
		_ = p.cmd.Process.Signal(sig) // an ended child answers ErrProcessDone
	}
}

// signalNative sends sig to the app-server behind launcher p while it is
// still p's child: p is not reaped, so its pid and its child's are not
// another process's, up to the moment between the check and the kill.
func (p *proc) signalNative(sig syscall.Signal) {
	if p.native > 0 && !p.ended() && childOf(p.native, p.cmd.Process.Pid) {
		_ = syscall.Kill(p.native, sig) // ESRCH: gone meanwhile, its launcher follows
	}
}

// saveTerminal remembers the terminal's state; the returned func puts it
// back after a screen that could not do so itself. No terminal: no-op.
func saveTerminal() func() {
	fd := int(os.Stdin.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return func() {}
	}
	return func() {
		_ = term.Restore(fd, state) // the report below is printed either way
		fmt.Fprint(os.Stderr, leaveScreen)
	}
}

// tail keeps the last tailSize bytes written to it, in memory only.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if extra := len(t.b) - tailSize; extra > 0 {
		t.b = append(t.b[:0], t.b[extra:]...)
	}
	return len(p), nil
}

// String is the output as one line without control characters.
func (t *tail) String() string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return ' '
		case unicode.IsControl(c):
			return -1
		}
		return c
	}, strings.ToValidUTF8(string(t.b), "")))
}

func describe(s *os.ProcessState) string {
	if code := s.ExitCode(); code >= 0 {
		return fmt.Sprintf("exit code %d", code)
	}
	return s.String() // "signal: killed"
}

func envWithoutSocket(env []string) []string {
	return slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, SocketEnv+"=") })
}
