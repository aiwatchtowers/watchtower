// Package codexrun starts Codex for a terminal session as two processes: an
// app-server and the normal Codex screen connected to it. The session host
// can then hand the session a line through the app-server's socket, whatever
// the owner has typed in the prompt.
package codexrun

import (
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
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/term"
)

// SocketEnv tells the app-server's children (the hooks) its socket.
const SocketEnv = "WATCHTOWER_CODEX_SOCKET"

const (
	readyLimit = 10 * time.Second
	readyPoll  = 50 * time.Millisecond
	// stopGrace stays under the session host's own 3 s: the host kills the
	// group only while codex-run is alive.
	stopGrace = 2 * time.Second
	// outputDelay is how long an ended app-server's output may stay open in
	// a process it started.
	outputDelay = 200 * time.Millisecond
	tailSize    = 4 << 10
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
}

type runner struct {
	after func(time.Duration) <-chan time.Time
	sigs  chan os.Signal // SIGHUP and SIGTERM: stop
	ints  chan os.Signal // SIGINT, read only until a screen runs: it may be old later
	env   []string
}

// Run runs args (`<codex> [-c value]… [resume <id>] [-- <prompt>]`) on this
// process's terminal and returns the exit code of the Codex screen. Without
// an app-server it runs args as they are. It returns only after every
// process it started has ended: the session host stops killing the group
// once codex-run is gone.
func Run(ctx context.Context, args []string, o Options) (exitCode int) {
	r := &runner{after: o.After, sigs: make(chan os.Signal, 1), ints: make(chan os.Signal, 1), env: envWithoutSocket(os.Environ())}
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
	sweep(o.SocketDir, time.Now())
	socket := filepath.Join(o.SocketDir, newSocketName())
	server, err := r.startServer(plan, socket)
	if err != nil {
		return r.plain(args, "it did not start")
	}
	sig, err := r.waitReady(server, socket)
	if sig != nil {
		r.stopServer(server, socket, sig)
		return 128 + int(sig.(syscall.Signal))
	}
	if err != nil {
		r.stopServer(server, socket, syscall.SIGTERM)
		return r.plain(args, err.Error())
	}

	restore := saveTerminal()
	screen, err := r.startScreen(plan.Codex, plan.screenArgs(socket))
	if err != nil {
		r.stopServer(server, socket, syscall.SIGTERM)
		return r.plain(args, "its screen did not start")
	}
	return r.finish(server, screen, socket, restore)
}

// finish waits for the end of the session, ends what is left of it and
// returns codex-run's exit code. One cause can end several processes (a
// hang-up reaches the whole group), so a fixed order says why the session
// ends, not what was seen first: a stop signal, the screen's own end, and
// only then a lost app-server.
func (r *runner) finish(server, screen *proc, socket string, restore func()) int {
	var sig os.Signal
	select {
	case <-screen.done:
	case <-server.done:
	case sig = <-r.sigs:
	}
	if sig == nil {
		select {
		case sig = <-r.sigs:
		default:
		}
	}
	screenEnded := screen.ended()
	lost := sig == nil && !screenEnded
	failed := sig == nil && server.ended() && serverFailed(server.cmd.ProcessState)

	send := sig
	if send == nil {
		send = syscall.SIGTERM
	}
	r.stopServer(server, socket, send, screen)
	if !screenEnded {
		restore()
	}
	if lost {
		reportServer(server, ", so the session was stopped; resume it to go on")
		return 1
	}
	if failed {
		reportServer(server, "")
	}
	return screen.exitCode()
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
			_ = conn.Close()
			// Now, as codex may remove its link before the socket behind it.
			server.target, _ = os.Readlink(socket)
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

// stopServer ends the app-server, and with it others, and removes its
// socket.
func (r *runner) stopServer(server *proc, socket string, sig os.Signal, others ...*proc) {
	if server.target == "" { // it never answered, but may have a socket
		server.target, _ = os.Readlink(socket)
	}
	r.stop(sig, append(others, server)...)
	if server.target == "" { // or made one just now
		server.target, _ = os.Readlink(socket)
	}
	removeSocket(socket, server.target)
}

// stop sends sig to ps, SIGKILL to what is left after stopGrace, and returns
// once all are reaped.
func (r *runner) stop(sig os.Signal, ps ...*proc) {
	signalAll(sig, ps)
	grace := r.after(stopGrace)
	for _, p := range ps {
		select {
		case <-p.done:
		case <-grace:
			signalAll(syscall.SIGKILL, ps)
			<-p.done
		}
	}
}

func signalAll(sig os.Signal, ps []*proc) {
	for _, p := range ps {
		_ = p.cmd.Process.Signal(sig) // an ended child answers ErrProcessDone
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
