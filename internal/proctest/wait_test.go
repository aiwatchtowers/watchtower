package proctest

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// A child of the test: the watch sees no exit while it runs and sees it once
// it ends; WaitProcessExit then returns.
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
	assertWatchesExit(t, cmd.Process.Pid, in, bufio.NewReader(out))
	WaitProcessExit(t, cmd.Process.Pid)
}

// A grandchild — its shell, our child, starts it in the background and waits
// for it — is not the test's child, and is still watched.
func TestWaitProcessExit_NotOurChild(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	sh := exec.Command("/bin/sh", "-c", `cat <&3 >&4 2>/dev/null 3<&- 4>&- & echo $!; exec 3<&- 4>&-; wait`)
	sh.ExtraFiles = []*os.File{inR, outW} // fds 3 and 4
	shOut, err := sh.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	err = sh.Start()
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	// Closing cat's input ends it; the shell then reaps it and exits.
	t.Cleanup(func() { _ = inW.Close(); _ = sh.Wait(); _ = outR.Close() })
	line, err := bufio.NewReader(shOut).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	assertWatchesExit(t, pid, inW, bufio.NewReader(outR))
	WaitProcessExit(t, pid)
}

// A pid already exited and reaped returns at once.
func TestWaitProcessExit_AlreadyReaped(t *testing.T) {
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	WaitProcessExit(t, cmd.Process.Pid)
}

// assertWatchesExit watches pid, a cat reading in and writing out. After a
// round trip proves the cat alive, the registered watch must show no exit;
// once in is closed, the blocking wait must return with the exit, and a new
// watch must find the pid gone or exited at once.
func assertWatchesExit(t *testing.T, pid int, in io.WriteCloser, out *bufio.Reader) {
	t.Helper()
	if _, err := io.WriteString(in, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := out.ReadString('\n'); err != nil || line != "ping\n" {
		t.Fatalf("round trip = %q, %v", line, err)
	}
	w, err := watchExit(pid)
	if err != nil || w == nil {
		t.Fatalf("watch a running pid = %v, %v", w, err)
	}
	defer w.close()
	if done, err := w.exited(false); err != nil || done {
		t.Fatalf("exit seen while the process runs: %v, %v", done, err)
	}
	_ = in.Close()
	if done, err := w.exited(true); err != nil || !done {
		t.Fatalf("blocking wait = %v, %v; want the exit", done, err)
	}
	again, err := watchExit(pid)
	if err != nil {
		t.Fatal(err)
	}
	if again != nil {
		defer again.close()
		if done, err := again.exited(false); err != nil || !done {
			t.Fatalf("a new watch after the exit = %v, %v; want the exit at once", done, err)
		}
	}
}
