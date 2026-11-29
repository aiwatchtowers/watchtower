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
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return // already gone
	}
	if err != nil {
		t.Fatalf("pidfd_open %d: %v", pid, err)
	}
	defer func() { _ = unix.Close(fd) }()
	for {
		_, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			t.Fatalf("wait for pid %d: %v", pid, err)
		}
		return
	}
}
