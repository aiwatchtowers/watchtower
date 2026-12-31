package proctest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// failTB stands for a test that fails: it keeps the message and the cleanups,
// and its Fatalf ends the goroutine, as a real one does.
type failTB struct {
	testing.TB
	fatal    string
	cleanups []func()
}

func (f *failTB) Helper() {}

func (f *failTB) Cleanup(do func()) { f.cleanups = append(f.cleanups, do) }

func (f *failTB) Errorf(format string, args ...any) { f.TB.Logf(format, args...) }

func (f *failTB) Fatalf(format string, args ...any) {
	f.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// A call that ends while its stub runs ends the test there: its one result is
// taken, so a caller that went on would wait for it for ever. The stub's group
// is killed all the same.
func TestStubPIDs_EarlyResultIsFatal(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pipe.Close() })
	stub := exec.Command("/bin/cat")
	stub.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := stub.StdinPipe() // held open, so only a signal ends it
	if err != nil {
		t.Fatal(err)
	}
	if err := stub.Start(); err != nil {
		t.Fatal(err)
	}
	pid := stub.Process.Pid
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = stub.Wait()
		}
		_ = in.Close()
	})
	// With no newline the line is not there yet, so the result comes first.
	if _, err := fmt.Fprintf(pipe, "%d %d", pid, pid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	result <- errors.New("too early")

	fake := &failTB{TB: t}
	returned, done := false, make(chan struct{})
	go func() {
		defer close(done)
		StubPIDs(fake, fifo, result)
		returned = true
	}()
	<-done
	if returned || fake.fatal != "the call did not wait for the stub: too early" {
		t.Fatalf("returned %v, fatal %q", returned, fake.fatal)
	}
	for _, do := range fake.cleanups {
		do()
	}
	_ = stub.Wait()
	waited = true
	if status, ok := stub.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
		t.Errorf("the stub ended with %v, want a kill", stub.ProcessState)
	}
}
