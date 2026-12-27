package acpkittest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A tool server that holds its own stdin open outlives its agent; it is gone
// after the test. The process of another group in the file is left alone.
func TestReapToolServers(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pids")
	argv := Command(t, ToolServer)
	var server int
	var other *exec.Cmd
	t.Run("a test", func(t *testing.T) {
		ReapToolServers(t, file)
		if err := syscall.Mkfifo(filepath.Join(dir, "in"), 0o600); err != nil {
			t.Fatal(err)
		}
		agent := exec.Command("/bin/sh", "-c", `"$@" "$0/ready" 0<>"$0/in" >/dev/null 2>&1 & echo "$$ $!" > "$0/pids"`, dir)
		agent.Args = append(agent.Args, argv...)
		agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if out, err := agent.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Sscan(strings.Fields(string(raw))[1], &server); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(server, 0); err != nil {
			t.Fatalf("the server did not outlive its agent: %v", err)
		}

		other = exec.Command("/bin/sleep", "60")
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%d %d\n", agent.Process.Pid, other.Process.Pid)
		if err := os.WriteFile(file, append(raw, line...), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if other == nil {
		return
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	if err := syscall.Kill(server, 0); err == nil {
		t.Error("the tool server is still there")
	}
	if group, err := syscall.Getpgid(other.Process.Pid); err != nil || group != syscall.Getpgrp() {
		t.Errorf("another process was touched: %v", err)
	}
}
