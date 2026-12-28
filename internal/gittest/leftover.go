package gittest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// LeavesOutputOpen writes a script that starts a process which keeps the
// script's stdout and stderr open, and then becomes bin with the script's
// arguments. So each command leaves its output open when it ends, as a parallel
// fork of a busy test process does for a moment. The test's cleanup ends the
// processes and waits for them. Not for a run that is cut off: killed before it
// has written the process's pid, the script leaves one the cleanup cannot end.
func LeavesOutputOpen(t testing.TB, bin string) (script string) {
	t.Helper()
	dir := t.TempDir()
	pids, alive := filepath.Join(dir, "pids"), filepath.Join(dir, "alive")
	if err := syscall.Mkfifo(alive, 0o600); err != nil {
		t.Fatal(err)
	}
	// Each process has alive open for writing, so it ends with the last of
	// them. Without O_NONBLOCK the open waits for a writer; the reads do block.
	fd, err := syscall.Open(alive, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err == nil {
		err = syscall.SetNonblock(fd, false)
	}
	if err != nil {
		t.Fatal(err)
	}
	gone := os.NewFile(uintptr(fd), alive)
	t.Cleanup(func() {
		started, err := os.ReadFile(pids)
		if err != nil {
			t.Errorf("no command left a process: %v", err)
		}
		for line := range strings.FieldsSeq(string(started)) {
			if pid, err := strconv.Atoi(line); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		if _, err := io.Copy(io.Discard, gone); err != nil {
			t.Errorf("waiting for the processes that held the output: %v", err)
		}
		_ = gone.Close()
	})
	script = filepath.Join(dir, "leaves-output-open")
	// The sleep ends by itself only if the test process is killed.
	body := fmt.Sprintf("#!/bin/sh\nexec 3>'%s'\nsleep 3600 &\necho $! >>'%s'\nexec '%s' \"$@\" 3>&-\n", alive, pids, bin)
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}
