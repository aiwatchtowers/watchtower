package proctest

import (
	"errors"
	"syscall"
	"testing"
)

// WaitProcessExit blocks until pid has exited (kqueue NOTE_EXIT): a process
// event, never a poll, and no timeout — a process that never ends is go test
// -timeout's to report. Any visible pid works, not only a child of the test.
// It waits for the exit, not the reap: a zombie returns at once, as does a
// pid already gone.
func WaitProcessExit(t testing.TB, pid int) {
	t.Helper()
	w, err := watchExit(pid)
	if err != nil {
		t.Fatalf("watch pid %d: %v", pid, err)
	}
	if w == nil {
		return // already gone
	}
	defer w.close()
	if _, err := w.exited(true); err != nil {
		t.Fatalf("wait for pid %d: %v", pid, err)
	}
}

// exitWatch is a registered NOTE_EXIT on one pid.
type exitWatch struct{ kq int }

// watchExit registers for pid's exit; nil (no error) when pid is already
// gone or a zombie.
func watchExit(pid int) (*exitWatch, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the pid
	}
	ev := syscall.Kevent_t{Ident: uint64(pid), Filter: syscall.EVFILT_PROC,
		Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}
	_, err = syscall.Kevent(kq, []syscall.Kevent_t{ev}, nil, nil)
	if err != nil {
		_ = syscall.Close(kq)
		if errors.Is(err, syscall.ESRCH) {
			return nil, nil
		}
		return nil, err //nolint:wrapcheck // the caller names the pid
	}
	return &exitWatch{kq: kq}, nil
}

// exited reports whether the exit has arrived: block waits for it, else it
// only looks.
func (w *exitWatch) exited(block bool) (bool, error) {
	var timeout *syscall.Timespec
	if !block {
		timeout = &syscall.Timespec{}
	}
	out := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(w.kq, nil, out, timeout)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return false, err //nolint:wrapcheck // the caller names the pid
		}
		if n > 0 || !block {
			return n > 0, nil
		}
	}
}

func (w *exitWatch) close() { _ = syscall.Close(w.kq) }
