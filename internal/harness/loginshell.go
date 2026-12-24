package harness

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// LoginShellTimeout bounds one login shell a module's binary lookup runs; a
// slow or hung profile then reads as a failed lookup.
const LoginShellTimeout = 5 * time.Second

// LoginShellReap is how long a killed shell's output may stay open after it.
const LoginShellReap = time.Second

// LoginShellOutput is the stdout of `<shell> -l -c <command>`. The shell runs
// in its own process group, killed whole after timeout.
func LoginShellOutput(shell, command string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return loginShellOutput(ctx, shell, command)
}

func loginShellOutput(ctx context.Context, shell, command string) (string, error) {
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = LoginShellReap
	out, err := cmd.Output()
	// ErrWaitDelay: the shell exited well, but a process its profile left in
	// the background still holds stdout. The answer is complete.
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", err
	}
	return string(out), nil
}
