// Package opencodetest is a scripted stand-in for the `opencode` binary, so
// no test of the OpenCode harness ever runs the owner's own CLI.
package opencodetest

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Script is what the fake answers, keyed by its whole argv joined with
// single spaces ("auth list --format json"). An argv the script does not
// name exits 64 with a line on stderr.
type Script map[string]Step

// Step is one answer: the text of both streams, then the exit code. Hang
// writes them and never exits; a child process of its own hangs with it
// (WaitHang, Hang.WaitGone). LeaveChild exits as scripted and leaves a child
// that holds both streams open (WaitChildGone). Exec becomes that command
// (same pid, with the streams and the environment of the call) in place of an
// exit: for a fake agent behind `opencode acp`, which the caller reaps.
type Step struct {
	Stdout, Stderr string
	Exit           int
	Hang           bool
	LeaveChild     bool
	Exec           []string
}

const (
	callsFile = "calls"
	envFile   = "env"
	aliveFile = "alive"
	pidFile   = "hang-pid"
)

// FakeBinary writes a fake `opencode` with script and returns its path. A
// call that is still alive when the test ends, or left a child, is killed
// with its whole process group and waited for.
func FakeBinary(t testing.TB, script Script) string {
	t.Helper()
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, aliveFile), 0o600); err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\ndir=" + quote(dir) + "\n" +
		`printf '%s\n' "$*" >> "$dir/` + callsFile + "\"\n/usr/bin/env > \"$dir/" + envFile + "\"\ncase \"$*\" in\n")
	n := 0
	for argv, step := range script {
		n++
		for stream, text := range map[string]string{"out": step.Stdout, "err": step.Stderr} {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.%s", n, stream)), []byte(text), 0o600); err != nil {
				t.Fatalf("fake opencode: %v", err)
			}
		}
		fmt.Fprintf(&b, "%s)\n/usr/bin/env > \"$dir/%s\"\n/bin/cat \"$dir/%d.out\"\n/bin/cat \"$dir/%d.err\" >&2\n",
			quote(argv), envFileOf(argv), n, n)
		if step.Hang || step.LeaveChild {
			// The fake and its child hold the FIFO open while they live, so
			// its end of file means both are gone.
			b.WriteString(`echo $$ > "$dir/` + pidFile + `"
exec 3<> "$dir/` + aliveFile + `"
/bin/sleep 100000 &
echo $$ >&3
`)
		}
		if step.Hang {
			b.WriteString("wait\n")
		}
		if len(step.Exec) > 0 {
			b.WriteString("exec")
			for _, arg := range step.Exec {
				b.WriteString(" " + quote(arg))
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "exit %d ;;\n", step.Exit)
	}
	b.WriteString("esac\necho \"fake opencode: unscripted argv: $*\" >&2\nexit 64\n")
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte(b.String()), 0o700); err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	t.Cleanup(func() { reap(t, dir) })
	return bin
}

// Calls is every argv the fake at bin was run with, oldest first, each
// joined with single spaces.
func Calls(t testing.TB, bin string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(bin), callsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Environ is the environment of the last call of the fake at bin.
func Environ(t testing.TB, bin string) []string {
	t.Helper()
	return readEnv(t, filepath.Join(filepath.Dir(bin), envFile))
}

// EnvironOf is the environment of the last call with argv, one of the
// script's; it fails when there was none.
func EnvironOf(t testing.TB, bin, argv string) []string {
	t.Helper()
	return readEnv(t, filepath.Join(filepath.Dir(bin), envFileOf(argv)))
}

func envFileOf(argv string) string { return envFile + "." + hex.EncodeToString([]byte(argv)) }

func readEnv(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Hang is a running call of a Hang step.
type Hang struct{ alive *os.File }

// WaitHang returns once a Hang step of the fake at bin runs with its child.
// It has no deadline: a step that never runs is go test -timeout's to
// report.
func WaitHang(t testing.TB, bin string) *Hang {
	t.Helper()
	f, err := os.Open(filepath.Join(filepath.Dir(bin), aliveFile))
	if err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	r := bufio.NewReader(f)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatalf("fake opencode: the hanging call ended before it was ready: %v", err)
	}
	return &Hang{alive: f}
}

// WaitGone returns once the hanging call and its child have both exited.
func (h *Hang) WaitGone() { _, _ = io.Copy(io.Discard, h.alive) }

// WaitChildGone returns once the child a finished LeaveChild call of the
// fake at bin left behind has exited; it fails when no such call ran.
func WaitChildGone(t testing.TB, bin string) {
	t.Helper()
	dir := filepath.Dir(bin)
	if _, err := os.Stat(filepath.Join(dir, pidFile)); err != nil {
		t.Fatalf("fake opencode: no call left a child: %v", err)
	}
	// Non-blocking, so the open itself does not wait for a writer.
	fd, err := syscall.Open(filepath.Join(dir, aliveFile), syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("fake opencode: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	drain(t, fd)
}

// drain reads fd, waiting, until no process holds its other end.
func drain(t testing.TB, fd int) {
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Errorf("fake opencode: %v", err)
		return
	}
	buf := make([]byte, 64)
	for {
		n, err := syscall.Read(fd, buf)
		if errors.Is(err, syscall.EINTR) || n > 0 {
			continue
		}
		return
	}
}

// reap kills the call of the fake in dir, when a process of it is still alive.
// The FIFO tells: while a process of the call holds it, the recorded pid is
// that call's and cannot have been reused.
func reap(t testing.TB, dir string) {
	b, err := os.ReadFile(filepath.Join(dir, pidFile))
	if err != nil {
		return // no Hang or LeaveChild step ran
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Errorf("fake opencode: hang pid: %v", err)
		return
	}
	fd, err := syscall.Open(filepath.Join(dir, aliveFile), syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Errorf("fake opencode: %v", err)
		return
	}
	defer func() { _ = syscall.Close(fd) }()
	buf := make([]byte, 64)
	for {
		n, err := syscall.Read(fd, buf)
		if errors.Is(err, syscall.EINTR) || n > 0 {
			continue
		}
		if n == 0 && err == nil {
			return // no process holds it: the call is gone
		}
		break // EAGAIN: alive
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		_ = syscall.Kill(pid, syscall.SIGKILL) // not a group of its own
	}
	drain(t, fd)
}

// quote single-quotes s for /bin/sh.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
