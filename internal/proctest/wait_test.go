package proctest

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A child of the test: the wait holds while it runs and returns once it
// exits.
func TestWaitProcessExit_Child(t *testing.T) {
	cmd := exec.Command("/bin/cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	assertWaitsForExit(t, cmd.Process.Pid, in, out)
}

// A grandchild, reparented to init once its shell exits: not the test's
// child, and still waited on.
func TestWaitProcessExit_NotOurChild(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inW.Close(); _ = outR.Close() })
	sh := exec.Command("/bin/sh", "-c", `cat <&3 >&4 2>/dev/null 3<&- 4>&- & echo $!`)
	sh.ExtraFiles = []*os.File{inR, outW} // fds 3 and 4
	b, err := sh.Output()                 // the shell is gone once this returns
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		WaitProcessExit(t, pid)
	})
	assertWaitsForExit(t, pid, inW, outR)
}

// A pid already exited and reaped returns at once.
func TestWaitProcessExit_AlreadyReaped(t *testing.T) {
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	WaitProcessExit(t, cmd.Process.Pid)
}

// assertWaitsForExit runs WaitProcessExit on pid, a cat reading in and
// writing out. A round trip through the cat proves it alive, and the wait
// must not have returned by then; closing in ends the cat, and the wait must
// return.
func assertWaitsForExit(t *testing.T, pid int, in io.WriteCloser, out io.Reader) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		WaitProcessExit(t, pid)
	}()
	if _, err := io.WriteString(in, "ping\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ping\n" {
		t.Fatalf("round trip = %q, %v", line, err)
	}
	select {
	case <-returned:
		t.Fatal("WaitProcessExit returned while the process runs")
	default:
	}
	_ = in.Close()
	<-returned
}
