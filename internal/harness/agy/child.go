package agy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// runGroup runs cmd, made by exec.CommandContext with ctx, in a neutral
// folder and its own process group, which is killed whole when ctx ends: no
// child of a hung CLI outlives it.
func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	// The CLI reads nothing from the caller's folder.
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if cmd.Process != nil && (ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay)) {
		// Best effort: a child forked as the group was killed escapes that
		// kill, and one that holds the output open outlives its parent; the
		// group lives on while it does, so its id still names it. ESRCH (the
		// group already gone) is the usual answer.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err
}
