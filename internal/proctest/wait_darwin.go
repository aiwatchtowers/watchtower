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
	kq, err := syscall.Kqueue()
	if err != nil {
		t.Fatalf("kqueue: %v", err)
	}
	defer func() { _ = syscall.Close(kq) }()
	ev := syscall.Kevent_t{Ident: uint64(pid), Filter: syscall.EVFILT_PROC,
		Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}
	_, err = syscall.Kevent(kq, []syscall.Kevent_t{ev}, nil, nil)
	if errors.Is(err, syscall.ESRCH) {
		return // already gone
	}
	if err != nil {
		t.Fatalf("watch pid %d: %v", pid, err)
	}
	out := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(kq, nil, out, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			t.Fatalf("wait for pid %d: %v", pid, err)
		}
		if n > 0 {
			return
		}
	}
}
