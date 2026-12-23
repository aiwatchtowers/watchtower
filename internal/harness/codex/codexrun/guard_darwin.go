//go:build darwin

package codexrun

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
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
	// The pipe is used by its fd alone: kept alive to the end, or the
	// file's finalizer would close the fd at the next GC, and with it the
	// kqueue's watch on codex-run's end.
	defer runtime.KeepAlive(pipe)
	w, err := watch(serverPid, pipe)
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

// watcher is one kqueue on the app-server's exit and the pipe. One
// goroutine reads it, so a one-shot exit event has one reader, which
// records it before anyone asks again; Guard asks it for a fresh read
// right before a kill.
type watcher struct {
	kq             int
	pipe           *os.File // held: its finalizer would close the fd under the kqueue
	pipeFd, server int
	wakeR, wakeW   int           // close's pipe: ends the goroutine
	askR, askW     int           // settled's pipe: one more read of the kqueue
	changed        chan struct{} // a wakeup for Guard; it reads state
	answered       chan struct{} // the goroutine read the kqueue after an ask
	done           chan struct{} // closed when the goroutine returned

	mu   sync.Mutex
	seen watchState
	line []byte // codex-run's unfinished line
}

type watchState struct {
	exited, ended, failed bool
	native                int // the app-server behind a launcher, 0 if none
}

func watch(serverPid int, pipe *os.File) (*watcher, error) {
	w := &watcher{kq: -1, pipe: pipe, pipeFd: int(pipe.Fd()), server: serverPid,
		wakeR: -1, wakeW: -1, askR: -1, askW: -1,
		changed: make(chan struct{}, 1), answered: make(chan struct{}, 1), done: make(chan struct{})}
	// Read without blocking: an ended pipe and an empty one look alike to
	// the kqueue until EOF, and the goroutine must never sit in read(2).
	if err := unix.SetNonblock(w.pipeFd, true); err != nil {
		return nil, fmt.Errorf("pipe: %w", err)
	}
	var err error
	if w.kq, err = unix.Kqueue(); err != nil {
		return nil, fmt.Errorf("kqueue: %w", err)
	}
	unix.CloseOnExec(w.kq)
	// The exit first: an app-server that is gone fails it with ESRCH.
	if err := w.add(serverPid, unix.EVFILT_PROC, unix.NOTE_EXIT); err != nil {
		w.closeFiles()
		return nil, err
	}
	if err := w.add(w.pipeFd, unix.EVFILT_READ, 0); err != nil {
		w.closeFiles()
		return nil, err
	}
	for _, ends := range []*[2]*int{{&w.wakeR, &w.wakeW}, {&w.askR, &w.askW}} {
		if err := newPipe(ends[0], ends[1]); err != nil {
			w.closeFiles()
			return nil, err
		}
		if err := w.add(*ends[0], unix.EVFILT_READ, 0); err != nil {
			w.closeFiles()
			return nil, err
		}
	}
	go w.run()
	return w, nil
}

// newPipe is a close-on-exec pipe that never blocks either end.
func newPipe(r, w *int) error {
	var p [2]int
	if err := unix.Pipe(p[:]); err != nil {
		return fmt.Errorf("pipe: %w", err)
	}
	*r, *w = p[0], p[1]
	for _, fd := range p {
		unix.CloseOnExec(fd)
		if err := unix.SetNonblock(fd, true); err != nil {
			return fmt.Errorf("pipe: %w", err)
		}
	}
	return nil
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

// settled has the goroutine read the kqueue once more and tells whether
// the guard is over: the app-server has exited (0) or the kqueue failed
// (1). The goroutine answers from a read made after the ask, and every
// event queued before it comes in that read (the buffer holds one per
// filter), so an exit the kernel reported before the ask is recorded.
func (w *watcher) settled() (int, bool) {
	if err := writeByte(w.askW); err != nil && !errors.Is(err, unix.EAGAIN) {
		w.fail() // no fresh read: never signal on a stale one
	} else {
		select {
		case <-w.answered:
		case <-w.done: // it returned on the exit or a failure, both recorded
		}
	}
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

// run reads the kqueue until the app-server exits, the kqueue fails or
// close wakes it. It is the kqueue's only reader.
func (w *watcher) run() {
	defer close(w.done)
	events := make([]unix.Kevent_t, 8) // more than the filters: one read takes all
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			w.fail()
			return
		}
		stop, asked := w.handle(events[:n])
		if asked {
			select {
			case w.answered <- struct{}{}:
			default: // one is pending: Guard asks one at a time
			}
		}
		if stop || w.state().exited {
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
// goroutine to stop and whether settled asked for this read.
func (w *watcher) handle(events []unix.Kevent_t) (stop, asked bool) {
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
		case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == w.askR:
			var buf [16]byte
			for { // EAGAIN once drained
				if n, _ := unix.Read(w.askR, buf[:]); n <= 0 {
					break
				}
			}
			asked = true
		case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == w.wakeR:
			stop = true
		}
	}
	w.mu.Unlock()
	if changed {
		w.wake()
	}
	return stop, asked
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

// writeByte writes one byte to fd and retries an interrupted call: a signal
// must not read as a failed write.
func writeByte(fd int) error {
	for {
		_, err := unix.Write(fd, []byte{0})
		if !errors.Is(err, unix.EINTR) {
			return err //nolint:wrapcheck // the caller tells EAGAIN
		}
	}
}

// close ends the goroutine and then frees the kqueue, never under it. The
// wake is the end of the pipe: its read side then reports the end, and
// there is no write that could fail and leave the wait below for ever.
func (w *watcher) close() {
	_ = unix.Close(w.wakeW)
	w.wakeW = -1
	<-w.done
	w.closeFiles()
}

// closeFiles frees what watch opened; codex-run's pipe stays open until
// Guard returns.
func (w *watcher) closeFiles() {
	for _, fd := range []int{w.kq, w.wakeR, w.wakeW, w.askR, w.askW} {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}
}

// childOf tells whether pid is a live (or not yet reaped) child of parent.
func childOf(pid, parent int) bool {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && int(kp.Proc.P_pid) == pid && int(kp.Eproc.Ppid) == parent
}

// peerPid is the process at the other end of conn (the one that listens,
// or the one that connected), as the kernel recorded it; 0 when unknown.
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
