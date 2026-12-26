// Package copilottest builds a fake `copilot` executable for the Copilot
// module's tests: a shell script that records its argv, prints a fixed
// stderr line and exits with a fixed code, or hangs with a child in its
// process group. It starts no process itself.
package copilottest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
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

	// keeper is the test's own read-write end of the ready pipe, open from
	// Write to the cleanup: the fake's open never blocks on it, the pipe
	// keeps what was written, and Release writes to it.
	keeper *os.File
	lines  *bufio.Reader
	// seen is the last pid read, for the cleanup.
	seen atomic.Int64
}

// exitedTimeout bounds Exited: a killed group is gone in milliseconds, so
// only a process left alive reaches it. Tests shorten it.
var exitedTimeout = 10 * time.Second

// released is the line Release writes; Started answers it with an error.
const released = "released"

// Write writes the fake into a new folder under t's temp dir. With ready,
// PIDFile is a named pipe that the test holds open: the fake writes its
// pid there at start (Started reads it), so a test acts on a running fake
// with no wall-clock wait. t.Cleanup kills the fake's process group and
// closes the pipe, whatever the test did.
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
		// Read-write: the open never waits for the other end.
		k, err := os.OpenFile(b.PIDFile, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		b.keeper, b.lines = k, bufio.NewReader(k)
	}
	var s strings.Builder
	s.WriteString("#!/bin/sh\n")
	s.WriteString("printf '%s\\n' \"$@\" > " + quote(b.ArgsFile) + "\n")
	if ready {
		// fd 9 stays open in the fake and in its child: once the test's
		// own end is closed (Exited), the pipe's reader sees EOF only
		// when every process of the fake has exited.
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
		if b.keeper != nil {
			_ = b.keeper.Close() // ends a Started still reading; a second close is harmless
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

// Started is for a fake written with ready: it blocks until the fake has
// written its pid, or Release was called, and returns that pid; an error
// when Release came first (the fake never started). Safe off the test's
// goroutine; Write's cleanup kills the pid's group.
func (b *Bin) Started() (int, error) {
	line, err := b.lines.ReadString('\n')
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(line) == released {
		return 0, errors.New("copilottest: released before the fake started")
	}
	return b.parsePID([]byte(line))
}

// Release unblocks Started, now or later: it answers an error unless the
// fake's pid was written first. A test calls it once the probe is back,
// so a fake killed before it started never leaves Started waiting.
func (b *Bin) Release() {
	_, _ = b.keeper.WriteString(released + "\n") // the pipe's buffer: never blocks for one line
}

// Exited blocks until every process of a ready fake has exited (the
// pipe's EOF once the test's end is closed, as the fake and its child
// hold its write end), so a test proves the group dead with no wall-clock
// wait on the passing path. Processes still alive after exitedTimeout are
// an error, so a broken kill fails the test and Write's cleanup still runs.
// Call it after Started; it closes the test's end of the pipe.
func (b *Bin) Exited() error {
	// Non-blocking open: a reader end needs no writer to open.
	r, err := os.OpenFile(b.PIDFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	if err := syscall.SetNonblock(int(r.Fd()), false); err != nil {
		_ = r.Close()
		return err
	}
	if err := b.keeper.Close(); err != nil {
		_ = r.Close()
		return err
	}
	// A blocking pipe takes no read deadline. A read still waiting past the
	// timeout ends when Write's cleanup kills the group.
	eof := make(chan error, 1)
	go func() {
		defer r.Close()
		_, err := io.Copy(io.Discard, r)
		eof <- err
	}()
	timer := time.NewTimer(exitedTimeout)
	defer timer.Stop()
	select {
	case err := <-eof:
		return err
	case <-timer.C:
		return fmt.Errorf("copilottest: a process of the fake is still running after %s", exitedTimeout)
	}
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

// quote is s as one single-quoted shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
