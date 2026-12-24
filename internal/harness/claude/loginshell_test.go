package claude

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A login shell that hangs is killed after loginShellTimeout and reads as a
// failed lookup: FindBinary and RichPATH fall back, never wait for it.
func TestLoginShellLookups_HangingShellFallsBack(t *testing.T) {
	resetCache()
	t.Cleanup(resetCache)
	prev := loginShellTimeout
	loginShellTimeout = 200 * time.Millisecond
	t.Cleanup(func() { loginShellTimeout = prev })
	dir := t.TempDir()
	pids := filepath.Join(dir, "pids")
	shell := filepath.Join(dir, "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\necho $$ >> '"+pids+"'\nexec /bin/sleep 600\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, _ := os.ReadFile(pids)
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	t.Setenv("SHELL", shell)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)

	done := make(chan struct{})
	var which, path, bin, rich string
	go func() {
		defer close(done)
		which, path = loginShellWhich("claude"), loginShellPATH()
		bin, rich = FindBinary(""), RichPATH()
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a lookup still waits for the hung login shell")
	}
	if which != "" || path != "" {
		t.Errorf("the hung shell answered %q, %q", which, path)
	}
	if bin == "" || !strings.Contains(rich, dir) {
		t.Errorf("FindBinary = %q, RichPATH = %q; want their fallbacks", bin, rich)
	}
}
