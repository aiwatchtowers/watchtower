//go:build linux

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writeFakeProc lays out the procfs files readProcIdentity reads for one pid
// under a temp root.
func writeFakeProc(t *testing.T, pid, stat, procStat string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, pid), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sys", "kernel", "random"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sys", "kernel", "random", "boot_id"), []byte("boot-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, pid, "stat"), []byte(stat), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(procStat), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// A comm with spaces and parentheses must not shift the field count: the
// kernel writes comm verbatim inside "(...)", so only the LAST ')' ends it.
func TestProcIdentityLinux_ParsesStatWithHostileComm(t *testing.T) {
	// Fields after comm: state(3) ppid(4) … starttime is field 22.
	stat := "4242 (wat (a) b) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 12345 1000 10 18446744073709551615\n"
	procStat := "cpu  1 2 3 4\nbtime 1700000000\nprocesses 99\n"
	root := writeFakeProc(t, "4242", stat, procStat)

	got, err := readProcIdentity(root, 4242)
	if err != nil {
		t.Fatalf("readProcIdentity: %v", err)
	}
	want := time.Unix(1700000000, 0).Add(12345 * time.Second / linuxClockTicks)
	if !got.startTime.Equal(want) {
		t.Errorf("startTime = %v, want %v", got.startTime, want)
	}
	if got.comm != "wat (a) b" {
		t.Errorf("comm = %q, want %q", got.comm, "wat (a) b")
	}
	if got.bootKey != "boot-a:12345" {
		t.Errorf("bootKey = %q, want boot-a:12345", got.bootKey)
	}
}

// Three years of uptime at USER_HZ: ticks*time.Second would overflow int64.
func TestProcIdentityLinux_LongUptimeDoesNotOverflow(t *testing.T) {
	const ticks = 3 * 365 * 24 * 3600 * linuxClockTicks // ~9.5e9
	stat := "7 (watchtower) S 1 7 7 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " + strconv.Itoa(ticks) + " 0 0\n"
	root := writeFakeProc(t, "7", stat, "btime 1600000000\n")
	got, err := readProcIdentity(root, 7)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Unix(1600000000+ticks/linuxClockTicks, 0)
	if !got.startTime.Equal(want) {
		t.Errorf("startTime = %v, want %v", got.startTime, want)
	}
}

func TestProcIdentityLinux_MalformedInputsFail(t *testing.T) {
	good := "1 (x) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 500 0 0 0\n"
	cases := map[string]struct{ stat, procStat string }{
		"no closing paren":  {"1 (x S 1 1", "btime 1\n"},
		"short after comm":  {"1 (x) S 1 1 1", "btime 1\n"},
		"starttime not int": {"1 (x) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 zz 0\n", "btime 1\n"},
		"no btime line":     {good, "cpu 1 2\n"},
		"btime not integer": {good, "btime soon\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeFakeProc(t, "1", c.stat, c.procStat)
			if _, err := readProcIdentity(root, 1); err == nil {
				t.Fatal("want an error, got nil")
			}
		})
	}
}

// A pid with no /proc entry (the process is gone) is an error, which
// identifyProcess treats as "not our daemon".
func TestProcIdentityLinux_GoneProcessFails(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProcIdentity(root, 777); err == nil {
		t.Fatal("want an error for a pid with no procfs entry")
	}
}

// The real reader against a real child: the start time it reports lies
// within the window around exec.Start, and comm is the kernel's name.
func TestProcIdentityLinux_RealChild(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	before := time.Now()
	cmd := exec.Command(sleep, "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	got, err := readProcessIdentityOS(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("readProcessIdentityOS: %v", err)
	}
	// btime has one-second resolution and starttime one tick; allow two
	// seconds each side.
	if got.startTime.Before(before.Add(-2*time.Second)) || got.startTime.After(after.Add(2*time.Second)) {
		t.Errorf("startTime %v outside [%v, %v] ± 2s", got.startTime, before, after)
	}
	if !strings.Contains(got.bootKey, ":") {
		t.Errorf("bootKey = %q, want <boot_id>:<ticks>", got.bootKey)
	}
	if got.comm != "sleep" {
		t.Errorf("comm = %q, want sleep", got.comm)
	}

	// After the child is reaped its pid has no identity any more.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	if _, err := readProcessIdentityOS(cmd.Process.Pid); err == nil {
		t.Error("want an error for a reaped child's pid")
	}
}

// /proc/sys masked (a hardened container): the identity still reads, with no
// boot key, so identifyProcess falls back to the start time.
func TestProcIdentityLinux_NoBootIDKeepsIdentity(t *testing.T) {
	stat := "7 (watchtower) S 1 7 7 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 500 0 0\n"
	root := writeFakeProc(t, "7", stat, "btime 1700000000\n")
	if err := os.Remove(filepath.Join(root, "sys", "kernel", "random", "boot_id")); err != nil {
		t.Fatal(err)
	}
	got, err := readProcIdentity(root, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.bootKey != "" || got.comm != "watchtower" || !got.startTime.Equal(time.Unix(1700000005, 0)) {
		t.Errorf("got %+v, want comm watchtower, start 1700000005, no boot key", got)
	}
}
