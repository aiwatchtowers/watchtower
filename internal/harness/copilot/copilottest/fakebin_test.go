package copilottest

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A fake left running is an error once exitedTimeout is over, never a wait
// without end that would skip the cleanup that kills it.
func TestExitedReportsAFakeStillRunning(t *testing.T) {
	prev := exitedTimeout
	exitedTimeout = 50 * time.Millisecond
	t.Cleanup(func() { exitedTimeout = prev })

	var cmd *exec.Cmd
	t.Cleanup(func() { // after Write's cleanup, which kills the group
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Wait()
		}
	})
	b := Write(t, Fake{Hang: true}, true)
	cmd = exec.Command(b.Path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Started(); err != nil {
		t.Fatal(err)
	}
	if err := b.Exited(); err == nil {
		t.Fatal("Exited = nil with the fake still running")
	}
}
