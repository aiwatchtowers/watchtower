package agentbrowser

import (
	"errors"
	"fmt"
	"syscall"
)

// waitExit blocks until pid (a child of this process) has exited, without
// reaping it (kqueue NOTE_EXIT): the zombie keeps its pid, and so its
// process group id, reserved until the caller reaps it. A pid already a
// zombie returns at once.
func waitExit(pid int) error {
	kq, err := syscall.Kqueue()
	if err != nil {
		return fmt.Errorf("kqueue for pid %d: %w", pid, err)
	}
	defer func() { _ = syscall.Close(kq) }()
	ev := syscall.Kevent_t{Ident: uint64(pid), Filter: syscall.EVFILT_PROC,
		Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}
	if _, err := syscall.Kevent(kq, []syscall.Kevent_t{ev}, nil, nil); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil // already a zombie
		}
		return fmt.Errorf("watching pid %d: %w", pid, err)
	}
	out := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(kq, nil, out, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("waiting for pid %d: %w", pid, err)
		}
		if n > 0 {
			return nil
		}
	}
}
