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
// or when the process dies, however that happens, and then ends itself. Only
// itself: it never signals a group, so no process of anybody else can be hit.
// Whoever starts the fake kills its group first in the normal case (acpkit
// does).
package acpkittest

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
// It can run any number of times, with any environment and more arguments. The
// caller starts it and must Wait for it: when the test ends, every process of
// it ends too, and the cleanup waits until each that has opened its report is
// gone, but it cannot reap them. One that has not opened it yet ends quietly
// at its start, with no wait.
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
	// the first run are gone; also when the only one dies before it writes a
	// line. A full channel holds the agent up.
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
	// A run after a run must not end the report: ours is a writer until the
	// cleanup. Otherwise the reader waits for the first writer, and then for
	// the end of all of them.
	var ours *os.File
	if again {
		ours = open(reportFile, os.O_RDWR)
	}

	lines := make(chan string, 1024)
	opened := make(chan struct{})
	go func() {
		defer close(lines)
		report, err := os.OpenFile(filepath.Join(dir, reportFile), os.O_RDONLY, 0)
		close(opened)
		if err != nil {
			t.Error(err)
			return
		}
		defer report.Close()
		defer nudge(filepath.Join(dir, reportFile))()
		r := bufio.NewReader(report)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			lines <- strings.TrimSuffix(line, "\n")
		}
	}()
	t.Cleanup(func() {
		_ = life.Close()
		// A reader that waits for a writer gets one that leaves at once: no
		// fake is coming, or none that opens the report any more.
		if w, err := os.OpenFile(filepath.Join(dir, reportFile), os.O_RDWR, 0); err == nil {
			<-opened
			_ = w.Close()
		}
		if ours != nil {
			_ = ours.Close()
		}
		for range lines { //nolint:revive // until every fake is gone
		}
	})
	return &Fake{Lines: lines, dir: dir}
}

// nudgeEvery is how often nudge opens the report.
const nudgeEvery = 20 * time.Millisecond

// nudge brings back an end that the reader of the fifo at path has missed. macOS
// loses it now and then (about one run in 7 500) when the only writer opens the
// fifo and closes it at once, and the reader waits for good. Another writer that
// leaves brings the end back, and changes nothing while a fake holds the fifo.
// Call it with the fifo open for reading; the func it returns ends it. It does
// not help a reader that macOS leaves in open (one in some 500 000 under load):
// a nudge before a fake is there would end the report too early.
func nudge(path string) (stop func()) {
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(nudgeEvery)
		defer tick.Stop()
		for {
			select {
			case <-ended:
				return
			case <-tick.C:
				if w, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
					_ = w.Close()
				}
			}
		}
	}()
	return func() {
		close(ended)
		<-done
	}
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
