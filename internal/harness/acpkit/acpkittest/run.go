// Package acpkittest is a scripted stand-in for an ACP agent: the test binary
// itself, started again. For tests only (TestACPKitTestStaysInTests).
//
// A package that uses it hands its TestMain over first:
//
//	func TestMain(m *testing.M) {
//		acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
//		os.Exit(m.Run())
//	}
//
// No fake outlives the test process. Each one, the grandchild too, waits for a
// file lock (life) that the test process holds. It gets the lock in t.Cleanup,
// or when the process dies, however that happens, and then kills the process
// group it leads. Whoever starts the fake makes that group (acpkit
// does) and kills it first in the normal case; a fake in somebody else's group
// ends only itself.
package acpkittest

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	// EnvScenario tells the test binary to be a fake, and which one.
	EnvScenario = "ACPKIT_FAKE_AGENT"
	// EnvReplay is the capture the scenario "replay" answers from.
	EnvReplay = "ACPKIT_TEST_REPLAY"
	// EnvSecret is a value some scenarios print where an agent must not.
	EnvSecret = "ACPKIT_TEST_TOKEN"

	envDir     = "ACPKIT_TEST_DIR" // of the two files
	reportFile = "report"          // a FIFO, fake to test, held open while a fake lives
	lifeFile   = "life"            // locked by the test. Not a FIFO: macOS does not wake each of several readers at its end
)

// Command is the command line of a fake agent that plays scenario (see Main).
// It can run any number of times, with any environment and more arguments. When
// the test ends, every process of it does too, and is waited for.
func Command(t *testing.T, scenario string) []string {
	t.Helper()
	f := newFake(t, true)
	go func() {
		for range f.Lines { //nolint:revive // nobody else reads the report
		}
	}()
	return f.Argv(scenario)
}

// Fake is a fake agent whose test reads what it reports.
type Fake struct {
	// Lines are "agent <pid>" and "grandchild <pid>" at the start of each, and
	// "got <line>" for all the agent reads. It is closed once the processes of
	// the first run are gone. A full channel holds the agent up.
	Lines <-chan string

	dir string
}

// New is a Fake for one run.
func New(t *testing.T) *Fake {
	t.Helper()
	return newFake(t, false)
}

func newFake(t *testing.T, again bool) *Fake {
	t.Helper()
	dir := t.TempDir()
	open := func(name string, flag int) *os.File {
		f, err := os.OpenFile(filepath.Join(dir, name), flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	life := open(lifeFile, os.O_RDWR|os.O_CREATE) // close-on-exec, as all of them
	if err := syscall.Flock(int(life.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, reportFile), 0o600); err != nil {
		t.Fatal(err)
	}
	// No EOF before a fake has the report open. O_RDWR does not wait for one.
	ours := open(reportFile, os.O_RDWR)
	report := open(reportFile, os.O_RDONLY)

	lines := make(chan string, 1024)
	go func() {
		defer close(lines)
		defer report.Close()
		r := bufio.NewReader(report)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if !again {
				_ = ours.Close()
			}
			lines <- strings.TrimSuffix(line, "\n")
		}
	}()
	t.Cleanup(func() {
		_ = life.Close()
		_ = ours.Close()
		for range lines { //nolint:revive // until every fake is gone
		}
	})
	return &Fake{Lines: lines, dir: dir}
}

// Argv is the command line of the fake. The scenario goes by env(1), which
// becomes the fake (same pid), so the environment stays the caller's.
func (f *Fake) Argv(scenario string) []string {
	return []string{"/usr/bin/env", EnvScenario + "=" + scenario, envDir + "=" + f.dir, self()}
}

func self() string {
	path, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return path
}
