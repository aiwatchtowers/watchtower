package sessionagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProcInfo is the process table seam of an adapter's Probe (the Claude
// module's registry liveness check): SystemProcs in production, a fake in
// tests (callers outside this package included).
type ProcInfo interface {
	Exists(pid int) bool
	// Start is the process's start time as `ps -o lstart=` prints it in UTC.
	// An error means the table could not answer (a timeout, a failed fork,
	// a non-zero exit), never that the process is gone.
	Start(pid int) (string, error)
}

// psTimeout bounds one ps call.
const psTimeout = 2 * time.Second

// SystemProcs is the live process table: kill(pid, 0) and ps.
type SystemProcs struct{}

func (SystemProcs) Exists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Start runs ps. A pid that exited after Exists makes ps exit non-zero too:
// that is an error here, and the caller's next probe sees it gone.
func (SystemProcs) Start(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	// Claude Code writes procStart as ps prints it in UTC and the C locale
	// (checked against live entries on 2.1.295): the local zone would never
	// match on a machine outside UTC.
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ps -p %d: %w", pid, err)
	}
	return strings.TrimSpace(string(out)), nil
}
