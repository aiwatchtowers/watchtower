package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeShell(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The command runs in a login shell and its stdout comes back.
func TestLoginShellOutput(t *testing.T) {
	shell := writeShell(t, `printf '%s|' "$@"`)
	got, err := LoginShellOutput(shell, "echo hi", time.Hour)
	if err != nil || got != "-l|-c|echo hi|" {
		t.Fatalf("output = %q, %v", got, err)
	}
	if got, err := LoginShellOutput(writeShell(t, "echo x; exit 3\n"), "echo hi", time.Hour); err == nil || got != "" {
		t.Fatalf("a failed shell answered %q, %v", got, err)
	}
}

// A profile that leaves a background process on the shell's stdout does not
// cost the answer: the shell itself exited well.
func TestLoginShellOutput_BackgroundChildKeepsTheAnswer(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	shell := writeShell(t, "/bin/sleep 600 &\necho $! > '"+pidFile+"'\necho /opt/example/bin\n")
	t.Cleanup(func() {
		if pid := readPID(pidFile); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	got, err := LoginShellOutput(shell, "echo $PATH", time.Hour)
	if err != nil || strings.TrimSpace(got) != "/opt/example/bin" {
		t.Fatalf("output = %q, %v; want the shell's answer", got, err)
	}
}

// A login shell that hangs, with a child holding its stdout, ends with ctx:
// no answer, and its whole process group is killed.
func TestLoginShellOutput_HangKillsTheGroup(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "ready")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	shell := writeShell(t, "/bin/sleep 600 &\necho $$ $! > '"+fifo+"'\nwait\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := loginShellOutput(ctx, shell, "echo $PATH"); done <- err }()
	b, err := os.ReadFile(fifo) // the shell is up once it wrote its pids
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(b))
	if len(pids) != 2 {
		t.Fatalf("pids %q", b)
	}
	pid, err := strconv.Atoi(pids[0])
	if err != nil || pid <= 0 {
		t.Fatalf("pid %q: %v", b, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a killed shell answered")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the shell (pid %d) is still running: %v", pid, err)
	}
}

func readPID(path string) int {
	b, _ := os.ReadFile(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}
