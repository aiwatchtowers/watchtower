package proctest

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// StubPIDs waits for a stub that writes "$$ $!" as one line to the named
// pipe fifo, and gives the two back: the stub, which leads its process group,
// and its child. The group is killed when the test ends. The test fails when
// the call under test sends its result first: a stub that never started
// writes nothing.
func StubPIDs(t testing.TB, fifo string, result <-chan error) (stub, child int) {
	t.Helper()
	t.Cleanup(func() {
		if stub > 0 {
			_ = syscall.Kill(-stub, syscall.SIGKILL)
		}
	})
	// Read and write: the open waits for nobody, and the test itself can end
	// the read below.
	pipe, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the pid pipe: %v", err)
	}
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(pipe).ReadString('\n')
		_ = pipe.Close()
		line <- text
	}()
	var (
		text  string
		ended bool
		early error
	)
	select {
	case text = <-line:
	case early = <-result:
		ended = true
		_, _ = pipe.WriteString("\n") // frees the reader
		if text = <-line; strings.TrimSpace(text) == "" {
			t.Fatalf("the call ended before the stub started: %v", early)
		}
	}
	pids := strings.Fields(text)
	if len(pids) != 2 {
		t.Fatalf("the stub wrote %q, want two pids", text)
	}
	if stub, err = strconv.Atoi(pids[0]); err != nil {
		t.Fatalf("the stub's pid: %v", err)
	}
	if child, err = strconv.Atoi(pids[1]); err != nil {
		t.Fatalf("the child's pid: %v", err)
	}
	if ended { // its one result is taken: a caller that went on would wait for it
		t.Fatalf("the call did not wait for the stub: %v", early)
	}
	return stub, child
}
