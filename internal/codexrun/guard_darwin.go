//go:build darwin

package codexrun

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// GuardSupported tells whether this system has the guard: kqueue watches a
// process's exit and a pipe's end at once.
func GuardSupported() bool { return true }

// The guard's steps once codex-run's pipe has ended: the app-server's first
// SIGTERM only drains a running turn, the second ends it at once, and a
// server that ignores both gets SIGKILL. The first goes to the started
// process only: a launcher in front of the app-server passes it on, and a
// second copy sent straight to the app-server would end the turn at once.
var guardSteps = []struct {
	sig    syscall.Signal
	wait   time.Duration
	native bool // also to the app-server behind a launcher
}{
	{syscall.SIGTERM, secondTerm, false},
	{syscall.SIGTERM, stopGrace, true},
	{syscall.SIGKILL, 0, true},
}

// Guard ends the app-server serverPid once codex-run is gone, even by
// SIGKILL: codex-run holds the only write end of pipe, so the pipe ends with
// it. codex-run may name on the pipe ("native <pid>") the app-server behind
// a launcher, as npm's shim on an old Node passes on only the first signal;
// the later steps reach it too while it is still the launcher's child.
//
// It returns once the app-server has exited or has been sent SIGKILL. The
// kqueue is read again right before every kill, so an app-server whose exit
// the kernel has reported is never signalled; what is left is the moment
// between that read and the kill. It ignores the signals that stop a
// session, as the app-server needs it most then; "ready" on stdout says it
// watches. The exit code is 0, or 1 when it cannot watch.
func Guard(serverPid int, pipe *os.File, o GuardOptions) int {
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGPIPE)
	after, kill := o.After, o.Signal
	if after == nil {
		after = time.After
	}
	if kill == nil {
		kill = syscall.Kill
	}
	w, err := watch(serverPid, int(pipe.Fd()))
	if errors.Is(err, unix.ESRCH) {
		return 0 // the app-server is gone already: nothing to end
	}
	if err != nil {
		return 1
	}
	defer w.close()
	// codex-run may be gone already: a broken stdout changes nothing.
	_, _ = fmt.Fprintln(os.Stdout, "ready")
	_ = os.Stdout.Close()

	for {
		s := w.state()
		if s.exited {
			return 0
		}
		if s.failed {
			return 1 // never signal what is no longer watched
		}
		if s.ended {
			break
		}
		<-w.changed
	}
	for _, step := range guardSteps {
		if code, over := w.settled(); over {
			return code
		}
		// The app-server's launcher has not exited, so its child is still
		// the app-server codex-run named. ESRCH: gone meanwhile, and the
		// launcher follows; any other error changes nothing.
		if n := w.state().native; step.native && n > 0 && childOf(n, serverPid) {
			_ = kill(n, step.sig)
			if code, over := w.settled(); over {
				return code
			}
		}
		// ESRCH: gone between the check and the kill. Any other error
		// (EPERM) changes nothing: the next step tries a stronger signal,
		// and there is no one to tell.
		if err := kill(serverPid, step.sig); errors.Is(err, syscall.ESRCH) {
			return 0
		}
		if step.wait == 0 {
			break
		}
		if code, over := w.await(after(step.wait)); over {
			return code
		}
	}
	return 0
}

// watcher is one kqueue on the app-server's exit and the pipe, read by one
// goroutine and, right before a kill, by Guard itself.
type watcher struct {
	kq             int
	wakeR, wakeW   *os.File      // ends the goroutine
	changed        chan struct{} // a wakeup for Guard; it reads state
	done           chan struct{} // closed when the goroutine returned
	pipeFd, server int

	mu   sync.Mutex
	seen watchState
	line []byte // codex-run's unfinished line
}

type watchState struct {
	exited, ended, failed bool
	native                int // the app-server behind a launcher, 0 if none
}

func watch(serverPid, pipeFd int) (*watcher, error) {
	// Two readers drain it: neither may block on bytes the other took.
	if err := unix.SetNonblock(pipeFd, true); err != nil {
		return nil, fmt.Errorf("pipe: %w", err)
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, fmt.Errorf("kqueue: %w", err)
	}
	unix.CloseOnExec(kq)
	w := &watcher{kq: kq, pipeFd: pipeFd, server: serverPid,
		changed: make(chan struct{}, 1), done: make(chan struct{})}
	// The exit first: an app-server that is gone fails it with ESRCH.
	if err := w.add(serverPid, unix.EVFILT_PROC, unix.NOTE_EXIT); err != nil {
		_ = unix.Close(kq)
		return nil, err
	}
	if err := w.add(pipeFd, unix.EVFILT_READ, 0); err != nil {
		_ = unix.Close(kq)
		return nil, err
	}
	if w.wakeR, w.wakeW, err = os.Pipe(); err != nil {
		_ = unix.Close(kq)
		return nil, fmt.Errorf("pipe: %w", err)
	}
	if err := w.add(int(w.wakeR.Fd()), unix.EVFILT_READ, 0); err != nil {
		w.closeFiles()
		return nil, err
	}
	go w.run()
	return w, nil
}

func (w *watcher) add(ident, filter int, fflags uint32) error {
	var ev unix.Kevent_t
	unix.SetKevent(&ev, ident, filter, unix.EV_ADD)
	ev.Fflags = fflags
	for {
		_, err := unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("kevent: %w", err)
		}
		return nil
	}
}

func (w *watcher) state() watchState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen
}

// settled reads the kqueue without waiting and tells whether the guard is
// over: the app-server has exited (0) or the kqueue failed (1).
func (w *watcher) settled() (int, bool) {
	w.poll()
	switch s := w.state(); {
	case s.exited:
		return 0, true
	case s.failed:
		return 1, true
	}
	return 0, false
}

// await waits for t, or for the end of the guard.
func (w *watcher) await(t <-chan time.Time) (int, bool) {
	for {
		select {
		case <-w.changed:
			if code, over := w.settled(); over {
				return code, true
			}
		case <-t:
			return 0, false
		}
	}
}

func (w *watcher) poll() {
	events := make([]unix.Kevent_t, 4)
	for {
		n, err := unix.Kevent(w.kq, nil, events, &unix.Timespec{})
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			w.fail()
			return
		}
		w.handle(events[:n])
		return
	}
}

// run reads the kqueue until the app-server exits, the kqueue fails or
// close wakes it.
func (w *watcher) run() {
	defer close(w.done)
	events := make([]unix.Kevent_t, 4)
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			w.fail()
			return
		}
		if stop := w.handle(events[:n]); stop {
			return
		}
		if w.state().exited {
			return
		}
	}
}

func (w *watcher) fail() {
	w.mu.Lock()
	w.seen.failed = true
	w.mu.Unlock()
	w.wake()
}

func (w *watcher) wake() {
	select {
	case w.changed <- struct{}{}:
	default: // one is pending: Guard reads the state anyway
	}
}

// handle records one batch of events and tells whether close asked the
// goroutine to stop.
func (w *watcher) handle(events []unix.Kevent_t) (stop bool) {
	w.mu.Lock()
	changed := false
	for _, ev := range events {
		switch {
		case ev.Filter == unix.EVFILT_PROC && int(ev.Ident) == w.server && ev.Fflags&unix.NOTE_EXIT != 0:
			w.seen.exited, changed = true, true
		case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == w.pipeFd:
			w.read()
			if ev.Flags&unix.EV_EOF != 0 && !w.seen.ended {
				w.read() // the last bytes before the end
				w.seen.ended, changed = true, true
				// Level-triggered: an ended pipe would wake every call.
				var del unix.Kevent_t
				unix.SetKevent(&del, w.pipeFd, unix.EVFILT_READ, unix.EV_DELETE)
				_, _ = unix.Kevent(w.kq, []unix.Kevent_t{del}, nil, nil) // fails only if gone already
			}
		case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == int(w.wakeR.Fd()):
			stop = true
		}
	}
	w.mu.Unlock()
	if changed {
		w.wake()
	}
	return stop
}

// read takes what codex-run wrote: one "native <pid>" line, kept as the
// app-server behind a launcher. Anything else is dropped, and a line
// longer than the buffer is too.
func (w *watcher) read() {
	var buf [256]byte
	for {
		n, err := unix.Read(w.pipeFd, buf[:])
		if n <= 0 || err != nil {
			return // EAGAIN: all read; 0: the end
		}
		w.line = append(w.line, buf[:n]...)
		for {
			i := bytes.IndexByte(w.line, '\n')
			if i < 0 {
				break
			}
			if rest, ok := bytes.CutPrefix(w.line[:i], []byte("native ")); ok {
				if pid, err := strconv.Atoi(string(rest)); err == nil && pid > 1 && pid != w.server {
					w.seen.native = pid
				}
			}
			w.line = w.line[i+1:]
		}
		if len(w.line) > len(buf) {
			w.line = w.line[:0]
		}
	}
}

// close ends the goroutine and then frees the kqueue, never under it.
func (w *watcher) close() {
	_, _ = w.wakeW.Write([]byte{0})
	<-w.done
	w.closeFiles()
}

func (w *watcher) closeFiles() {
	_ = unix.Close(w.kq)
	_, _ = w.wakeR.Close(), w.wakeW.Close()
}

// childOf tells whether pid is a live (or not yet reaped) child of parent.
func childOf(pid, parent int) bool {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && int(kp.Proc.P_pid) == pid && int(kp.Eproc.Ppid) == parent
}

// peerPid is the process that listens behind conn, 0 when unknown.
func peerPid(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	_ = raw.Control(func(fd uintptr) {
		if n, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID); err == nil {
			pid = n
		}
	})
	return pid
}
