package cmd

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// waitChildExit blocks until pid (a child of this process) has exited,
// without reaping it (waitid with WNOWAIT): the zombie keeps its pid, and so
// its group id, reserved until the caller reaps it. The same wait as
// internal/agentbrowser's waitExit.
func waitChildExit(pid int) error {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("waiting for pid %d: %w", pid, err)
		}
		return nil
	}
}
