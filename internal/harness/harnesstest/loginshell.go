package harnesstest

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SetLoginShell makes a script of body the test's login shell ($SHELL), with
// an otherwise empty folder as HOME and the whole PATH; it returns the folder.
func SetLoginShell(t *testing.T, body string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	shell := filepath.Join(dir, "login-shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HOME", "PATH"} {
		t.Setenv(k, dir)
	}
	t.Setenv("SHELL", shell)
	return dir
}

// HungShell is a login shell that never ends, nor does its child, which
// holds the shell's stdout. Each run and child holds a pipe open while alive.
type HungShell struct {
	Dir    string // HOME and PATH, as SetLoginShell's
	pids   string
	alive  *os.File
	keeper *os.File
}

// hungShellWait bounds each wait for a process of a HungShell.
const hungShellWait = 20 * time.Second

// SetHungLoginShell sets a HungShell as the test's login shell.
func SetHungLoginShell(t *testing.T) *HungShell {
	t.Helper()
	files := t.TempDir()
	s := &HungShell{pids: filepath.Join(files, "pids")}
	fifo := filepath.Join(files, "alive")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	open := func(mode int) *os.File {
		// Non-blocking only to open an end with no other one yet.
		fd, err := syscall.Open(fifo, mode|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.SetNonblock(fd, false); err != nil {
			t.Fatal(err)
		}
		return os.NewFile(uintptr(fd), fifo)
	}
	s.alive = open(syscall.O_RDONLY)
	s.keeper = open(syscall.O_WRONLY)
	t.Cleanup(func() {
		s.Kill()
		_ = s.keeper.Close()
	})
	s.Dir = SetLoginShell(t, "echo $$ >> '"+s.pids+"'\nexec 3> '"+fifo+"'\n/bin/sleep 600 &\necho up >&3\nwait\n")
	return s
}

// Kill kills every run of the shell with its group.
func (s *HungShell) Kill() {
	b, _ := os.ReadFile(s.pids)
	for f := range strings.FieldsSeq(string(b)) {
		if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL) // the group, when it leads one
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// Started waits until the shell and its child run.
func (s *HungShell) Started() error {
	return bounded("the login shell did not start", func() error {
		_, err := bufio.NewReaderSize(s.alive, 16).ReadString('\n')
		return err
	})
}

// Gone waits until no run and no child of one is left; call it once, last.
func (s *HungShell) Gone() error {
	if err := s.keeper.Close(); err != nil {
		return err
	}
	return bounded("a process of the login shell is still running", func() error {
		_, err := io.Copy(io.Discard, s.alive)
		return err
	})
}

// Join waits for a lookup that must end by itself. Past the deadline it
// kills the shells the lookup starts until it ends, and answers an error: the
// test's environment is never restored under a running lookup.
func (s *HungShell) Join(done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-time.After(hungShellWait):
	}
	for range 10 {
		s.Kill()
		select {
		case <-done:
			return errors.New("the lookup ended only once its hung login shell was killed")
		case <-time.After(time.Second):
		}
	}
	return errors.New("the lookup outlived its killed login shells")
}

// bounded runs a blocking read; a read past the wait ends with the cleanup.
func bounded(late string, read func() error) error {
	res := make(chan error, 1)
	go func() { res <- read() }()
	select {
	case err := <-res:
		return err
	case <-time.After(hungShellWait):
		return errors.New(late)
	}
}
