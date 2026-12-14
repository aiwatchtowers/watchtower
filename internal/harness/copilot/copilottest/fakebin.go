// Package copilottest builds a fake `copilot` executable for the Copilot
// module's tests: a shell script that records its argv, prints a fixed
// stderr line and exits with a fixed code, or hangs with a child in its
// process group. It starts no process itself.
package copilottest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// Fake is how the fake binary behaves.
type Fake struct {
	// Exit is the exit code.
	Exit int
	// Stderr is printed to stderr before the exit.
	Stderr string
	// Hang keeps the fake running, with a child in its process group,
	// until its group is killed; Exit is then never reached.
	Hang bool
}

// Bin is a written fake.
type Bin struct {
	// Path is the executable, named copilot.
	Path string
	// ArgsFile holds the argv of the last run, one argument per line.
	ArgsFile string
	// PIDFile receives the process id (its process group id when it runs
	// as a group leader) at start; a named pipe when Write was given
	// ready (read it with Started).
	PIDFile string

	// seen is the last pid PID read, for the cleanup.
	seen atomic.Int64
}

// Write writes the fake into a new folder under t's temp dir. With ready,
// PIDFile is a named pipe: the fake blocks at start until the test opens
// it (Started), so a test acts on a running fake with no wall-clock wait.
// The fake's process group is killed in t.Cleanup, whatever the test did.
func Write(t testing.TB, f Fake, ready bool) *Bin {
	t.Helper()
	dir := t.TempDir()
	b := &Bin{
		Path:     filepath.Join(dir, "copilot"),
		ArgsFile: filepath.Join(dir, "args"),
		PIDFile:  filepath.Join(dir, "pid"),
	}
	if ready {
		if err := syscall.Mkfifo(b.PIDFile, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var s strings.Builder
	s.WriteString("#!/bin/sh\n")
	s.WriteString("printf '%s\\n' \"$@\" > " + quote(b.ArgsFile) + "\n")
	if ready {
		// fd 9 stays open in the fake and in its child: the pipe's reader
		// sees EOF only once every process of the fake has exited.
		s.WriteString("exec 9> " + quote(b.PIDFile) + "\n")
	}
	if f.Stderr != "" {
		s.WriteString("printf '%s\\n' " + quote(f.Stderr) + " >&2\n")
	}
	if f.Hang {
		// The child is forked before the pid is out, so a kill the test
		// triggers on the pid never races the fork.
		s.WriteString("/bin/sleep 3600 &\n")
	}
	if ready {
		s.WriteString("echo $$ >&9\n")
	} else {
		s.WriteString("echo $$ > " + quote(b.PIDFile) + "\n")
	}
	if f.Hang {
		s.WriteString("wait\n")
	}
	s.WriteString("exit " + strconv.Itoa(f.Exit) + "\n")
	if err := os.WriteFile(b.Path, []byte(s.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pid := int(b.seen.Load())
		if pid == 0 && !ready {
			pid, _ = b.filePID()
		}
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	return b
}

// filePID is the pid the fake wrote to its plain PIDFile; an error means
// the fake never got that far.
func (b *Bin) filePID() (int, error) {
	raw, err := os.ReadFile(b.PIDFile)
	if err != nil {
		return 0, err
	}
	return b.parsePID(raw)
}

// Started is for a fake written with ready: it opens the pipe (blocking
// until the fake starts), reads the fake's pid, and returns it with a
// function that blocks until every process of the fake has exited (the
// pipe's EOF, as the fake and its child hold its write end), so a test
// proves the group dead with no wall-clock wait. Safe off the test's
// goroutine; Write's cleanup kills the pid's group.
func (b *Bin) Started() (pid int, exited func() error, err error) {
	f, err := os.Open(b.PIDFile)
	if err != nil {
		return 0, nil, err
	}
	r := bufio.NewReader(f)
	line, err := r.ReadString('\n')
	if err != nil {
		f.Close()
		return 0, nil, err
	}
	if pid, err = b.parsePID([]byte(line)); err != nil {
		f.Close()
		return 0, nil, err
	}
	return pid, func() error {
		defer f.Close()
		_, err := io.Copy(io.Discard, r)
		return err
	}, nil
}

func (b *Bin) parsePID(raw []byte) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("copilottest: fake wrote pid %q", raw)
	}
	b.seen.Store(int64(pid))
	return pid, nil
}

// Args is the argv of the fake's last run.
func (b *Bin) Args(t testing.TB) []string {
	t.Helper()
	raw, err := os.ReadFile(b.ArgsFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// Release unblocks a Started still waiting for a fake that never started
// (killed before it opened the pipe): Started then returns an error. A
// no-op once Started has opened the pipe.
func (b *Bin) Release() {
	f, err := os.OpenFile(b.PIDFile, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		f.Close()
	}
}

// quote is s as one single-quoted shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
