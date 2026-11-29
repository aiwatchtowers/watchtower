package proctest

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// WaitProcessExit blocks until pid has exited (a pidfd turns readable): a
// process event, never a poll, and no timeout — a process that never ends is
// go test -timeout's to report. Any visible pid works, not only a child of
// the test. It waits for the exit, not the reap: a zombie returns at once,
// as does a pid already gone.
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

// exitWatch is a pidfd on one pid.
type exitWatch struct{ fd int }

// watchExit opens a pidfd on pid; nil (no error) when pid is already gone.
// A zombie's pidfd is readable at once.
func watchExit(pid int) (*exitWatch, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the pid
	}
	return &exitWatch{fd: fd}, nil
}

// exited reports whether the exit has arrived: block waits for it, else it
// only looks.
func (w *exitWatch) exited(block bool) (bool, error) {
	timeout := 0
	if block {
		timeout = -1
	}
	for {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err //nolint:wrapcheck // the caller names the pid
		}
		return n > 0, nil
	}
}

func (w *exitWatch) close() { _ = unix.Close(w.fd) }
