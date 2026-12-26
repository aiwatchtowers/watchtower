package agy

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// runGroup runs cmd, made by exec.CommandContext with ctx, in a neutral
// folder and its own process group, which is killed whole when ctx ends: no
// child of a hung CLI outlives it. A child left behind by a CLI that ended by
// itself is the caller's: exec.ErrWaitDelay is an exit 0 whose child still
// held the output, and killGroup ends that child.
func runGroup(ctx context.Context, cmd *exec.Cmd) error {
	// The CLI reads nothing from the caller's folder.
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		killGroup(cmd) // a child forked as the group was killed escapes that kill
	}
	return err
}

// killGroup kills what is left of the group of cmd, whose Run is over; a cmd
// that never started has none. Best effort: ESRCH (the group already gone) is
// the usual answer. While a child is in the group, its id still names it.
// Once the leader is reaped and no child is left in the group (one that holds
// the output can have moved to a group of its own, and then survives), the
// system may give the id to a new group, and the kill would hit that one. The
// moment is short and ids are not reused at once, so this is accepted.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
