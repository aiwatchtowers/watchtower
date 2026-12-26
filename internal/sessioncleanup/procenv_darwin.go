package sessioncleanup

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// ProcessEnvSession reads the session a process's environment names. A
// process that is gone, or another user's, is an error.
func ProcessEnvSession(pid int) (EnvSession, error) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return EnvSession{}, fmt.Errorf("reading the environment of pid %d: %w", pid, err)
	}
	s, err := parseProcArgs(buf)
	if err != nil {
		return EnvSession{}, fmt.Errorf("reading the environment of pid %d: %w", pid, err)
	}
	return s, nil
}
