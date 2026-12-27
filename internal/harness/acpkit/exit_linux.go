package acpkit

import (
	"errors"

	"golang.org/x/sys/unix"
)

// waitExit blocks until the child pid has exited, without reaping it: the
// zombie keeps the pid, and so the process group id, from being reused.
func waitExit(pid int) error {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
