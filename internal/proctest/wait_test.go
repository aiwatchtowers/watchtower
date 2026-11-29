package proctest

import (
	"os/exec"
	"testing"
)

// A child that exits on its own is seen gone; a pid already reaped returns
// at once.
func TestWaitProcessExit(t *testing.T) {
	cmd := exec.Command("/bin/cat") // ends when its stdin closes
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	waited := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	pid := cmd.Process.Pid
	_ = w.Close()
	WaitProcessExit(t, pid)
	<-waited
	if waitErr != nil {
		t.Fatalf("child: %v", waitErr)
	}
	WaitProcessExit(t, pid) // reaped: returns at once
}
