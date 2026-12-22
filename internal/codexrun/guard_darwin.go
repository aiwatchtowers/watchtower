//go:build darwin

package codexrun

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// GuardSupported tells whether this system has the guard: kqueue watches a
// process's exit and a pipe's end at once.
func GuardSupported() bool { return true }

// The guard's steps once codex-run's pipe has ended: the app-server's first
// SIGTERM only drains a running turn, the second ends it at once, and a
// server that ignores both gets SIGKILL.
var guardSteps = []struct {
	sig  syscall.Signal
	wait time.Duration
}{
	{syscall.SIGTERM, secondTerm},
	{syscall.SIGTERM, stopGrace},
	{syscall.SIGKILL, 0},
}

// Guard ends the app-server serverPid once codex-run is gone, even by
// SIGKILL: codex-run holds the only write end of pipe, so the pipe ends with
// it. It returns once the app-server has exited or has been sent SIGKILL,
// and never signals an app-server that has exited: the exit comes first on
// every wakeup, so a reused pid is never signalled. It ignores the signals
// that stop a session, as the app-server needs it most then; "ready" on
// stdout says it watches. The exit code is 0, or 1 when it cannot watch.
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

	select {
	case <-w.exited:
		return 0
	case <-w.failed:
		return 1 // never signal what is no longer watched
	case <-w.ended:
	}
	for _, step := range guardSteps {
		select {
		case <-w.exited:
			return 0
		default:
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
		select {
		case <-w.exited:
			return 0
		case <-w.failed:
			return 1
		case <-after(step.wait):
		}
	}
	return 0
}

// watcher is one kqueue on the app-server's exit and the pipe's end, read by
// one goroutine.
type watcher struct {
	kq             int
	wakeR, wakeW   *os.File      // ends the goroutine
	exited, ended  chan struct{} // closed once seen
	failed         chan struct{} // closed when kqueue fails
	done           chan struct{} // closed when the goroutine returned
	pipeFd, server int
}

func watch(serverPid, pipeFd int) (*watcher, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, fmt.Errorf("kqueue: %w", err)
	}
	unix.CloseOnExec(kq)
	w := &watcher{kq: kq, pipeFd: pipeFd, server: serverPid,
		exited: make(chan struct{}), ended: make(chan struct{}), failed: make(chan struct{}), done: make(chan struct{})}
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

// run reads the kqueue. Of one wakeup, the app-server's exit is passed on
// first and ends the watch; the pipe's end only once.
func (w *watcher) run() {
	defer close(w.done)
	events := make([]unix.Kevent_t, 4)
	ended := false
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			close(w.failed)
			return
		}
		eof, stop := false, false
		for _, ev := range events[:n] {
			switch {
			case ev.Filter == unix.EVFILT_PROC && int(ev.Ident) == w.server && ev.Fflags&unix.NOTE_EXIT != 0:
				close(w.exited)
				return
			case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == w.pipeFd:
				if ev.Flags&unix.EV_EOF != 0 {
					eof = true
				} else {
					w.drain(ev.Data) // codex-run writes nothing; never spin on it
				}
			case ev.Filter == unix.EVFILT_READ && int(ev.Ident) == int(w.wakeR.Fd()):
				stop = true
			}
		}
		if stop {
			return
		}
		if eof && !ended {
			ended = true
			// Level-triggered: an ended pipe would wake every call.
			var del unix.Kevent_t
			unix.SetKevent(&del, w.pipeFd, unix.EVFILT_READ, unix.EV_DELETE)
			_, _ = unix.Kevent(w.kq, []unix.Kevent_t{del}, nil, nil) // fails only if gone already
			close(w.ended)
		}
	}
}

func (w *watcher) drain(n int64) {
	buf := make([]byte, min(n, 4096))
	_, _ = unix.Read(w.pipeFd, buf) // readable: it does not block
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
