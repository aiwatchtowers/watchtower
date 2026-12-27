package acpkittest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/gittest"
)

func TestMain(m *testing.M) {
	Main(os.Getenv(EnvScenario))
	FolderServerMain()
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}

// everyone is an agent with a child in its group and one in a session of its
// own. After initialize none of them listens to stdin or to signals.
const everyone = "grandchild+escaped+deaf"

const (
	hello1  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"
	prompt2 = `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"hi"}]}}` + "\n"
)

// up starts argv and returns once it has answered initialize, which it does
// after its children are up. All of them hold stderr.
func up(t *testing.T, argv []string, stderr *os.File, ownGroup bool) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: ownGroup}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(in, hello1); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || !strings.Contains(line, "protocolVersion") {
		t.Fatalf("initialize = %q, %v", line, err)
	}
	return cmd
}

// The pipe that every process of the fake holds ends: none is left. One that is
// left hangs the test.
func TestACPKitTestCleanupLeavesNobody(t *testing.T) {
	for name, ownGroup := range map[string]bool{
		"in its own group": true,
		"in ours":          false, // and we live on
	} {
		t.Run(name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			var cmd *exec.Cmd
			t.Run("a test that forgets its agent", func(t *testing.T) {
				defer w.Close()
				cmd = up(t, Command(t, everyone), w, ownGroup)
			})
			if cmd == nil {
				return
			}
			_ = cmd.Wait()
			if rest, err := io.ReadAll(r); err != nil || len(rest) > 0 {
				t.Errorf("stderr = %q, %v", rest, err)
			}
		})
	}
}

const envHost = "ACPKIT_TEST_HOST"

// TestACPKitTestHost is the test process that the next test kills.
func TestACPKitTestHost(t *testing.T) {
	if os.Getenv(envHost) == "" {
		t.Skip("only as a child of TestACPKitTestSurvivesNoSIGKILL")
	}
	up(t, Command(t, everyone), os.Stderr, true)
	fmt.Println("ready")
	_, _ = io.Copy(io.Discard, os.Stdin) // ends with the outer test
}

// No t.Cleanup runs in a test process that is killed, that panics or that runs
// into -timeout. Its fakes end all the same, deaf as they are.
func TestACPKitTestSurvivesNoSIGKILL(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	host := exec.Command(self(), "-test.run=^TestACPKitTestHost$")
	host.Env = append(os.Environ(), envHost+"=1", "TMPDIR="+t.TempDir()) // nobody else removes its files
	host.Stderr = w                                                      // the fakes get this one
	if _, err := host.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := host.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	err = host.Start()
	_ = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	_ = host.Process.Kill()
	_ = host.Wait()
	rest, readErr := io.ReadAll(r) // until the last fake is gone
	if err != nil || line != "ready\n" || readErr != nil || len(rest) > 0 {
		t.Errorf("the host said %q, %v; stderr %q, %v", line, err, rest, readErr)
	}
}

// One Command serves every start of a host that replaces a crashed agent, with
// the arguments a harness adds, or none at all.
func TestACPKitTestCommandRunsAgain(t *testing.T) {
	argv := append(Command(t, "text"), "acp")
	for range 2 {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Stdin = strings.NewReader(hello1 + prompt2)
		out, err := cmd.Output()
		if err != nil || !strings.Contains(string(out), "Hello") || !strings.Contains(string(out), `"stopReason":"end_turn"`) {
			t.Errorf("run = %q, %v", out, err)
		}
	}
	Command(t, "text") // never run: the end of the test does not wait for it
	New(t)
}

// Nothing that ends up in a binary imports this package.
func TestACPKitTestStaysInTests(t *testing.T) {
	root := os.DirFS("../../../..")
	for _, dir := range []string{"cmd", "internal", "main.go"} {
		err := fs.WalkDir(root, dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := fs.ReadFile(root, path)
			if strings.Contains(string(src), `"watchtower/internal/harness/acpkit/acpkittest"`) {
				t.Errorf("%s imports acpkittest", path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The only process of a fake opens the report and dies before it writes a line:
// the test reads the end all the same, instead of waiting for the next one.
func TestACPKitTestReportEndsWithoutALine(t *testing.T) {
	f := New(t)
	w, err := os.OpenFile(filepath.Join(f.dir, reportFile), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	for line := range f.Lines {
		t.Errorf("line %q", line)
	}
}

// A nudge is a writer that comes and leaves: a reader that waits for one, as after
// an end that macOS lost, reads the end.
func TestACPKitTestNudgeFreesAReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), reportFile)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		r, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			read <- err
			return
		}
		defer r.Close()
		_, err = r.Read(make([]byte, 1))
		read <- err
	}()
	defer nudge(path)()
	select {
	case err := <-read:
		if !errors.Is(err, io.EOF) {
			t.Errorf("read = %v, want the end", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reader still waits")
	}
}

// The nudges that bring a lost end back do not end the report of a fake that is
// slow to write.
func TestACPKitTestReportOutlivesTheNudges(t *testing.T) {
	f := New(t)
	w, err := os.OpenFile(filepath.Join(f.dir, reportFile), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * nudgeEvery)
	if _, err := io.WriteString(w, "late\n"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	var got []string
	for line := range f.Lines {
		got = append(got, line)
	}
	if len(got) != 1 || got[0] != "late" {
		t.Errorf("lines = %q, want the late one", got)
	}
}

// The cleanup of a test returns once every process that holds the report is
// gone, not before. The one here is no process: it holds the report and ends
// when it gets the lock, and says so before it lets go. Whoever does not wait
// sees it too early, which is a race, so the check is as likely to catch that as
// the scheduler lets it.
func TestACPKitTestCleanupWaitsForTheFakes(t *testing.T) {
	var ended atomic.Bool
	t.Cleanup(func() { // after the one of the Fake
		if !ended.Load() {
			t.Error("the cleanup returned while a holder of the report was still there")
		}
	})
	f := New(t)
	life, err := os.Open(filepath.Join(f.dir, lifeFile))
	if err != nil {
		t.Fatal(err)
	}
	holding := make(chan struct{})
	go func() {
		defer life.Close()
		report, err := os.OpenFile(filepath.Join(f.dir, reportFile), os.O_WRONLY, 0)
		if err != nil {
			panic(err)
		}
		close(holding)
		_ = syscall.Flock(int(life.Fd()), syscall.LOCK_SH)
		for range 100000 {
			_ = syscall.Getppid() // some work, as a process has before it ends
		}
		ended.Store(true)
		_ = report.Close()
	}()
	<-holding
}

// A scenario with a word that no fake knows is not one that quietly does
// nothing: it panics and says which.
func TestACPKitTestUnknownScenarioWord(t *testing.T) {
	for scenario, word := range map[string]string{"permision": "permision", "grandchild+escapd": "escapd", "text+deaf": "text", "+deaf": ""} {
		cmd := exec.Command(self())
		cmd.Env = append(os.Environ(), EnvScenario+"="+scenario)
		out, err := cmd.CombinedOutput()
		if !errors.As(err, new(*exec.ExitError)) || !strings.Contains(string(out), `unknown word "`+word+`" in the scenario "`+scenario+`"`) {
			t.Errorf("%s: %v, %q", scenario, err, out)
		}
	}
}

// The words that the fake asks for are all known.
func TestACPKitTestOdditiesAreComplete(t *testing.T) {
	src, err := os.ReadFile("fakeagent.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`has\("(\w+)"\)`).FindAllStringSubmatch(string(src), -1) {
		if !slices.Contains(oddities, m[1]) {
			t.Errorf("has(%q) is no word of oddities", m[1])
		}
	}
}

// Only a test is left to see that an unknown file is no reason for a trace: its
// fake exits at once and says nothing.
func TestACPKitTestFakeOfAFinishedTestIsQuiet(t *testing.T) {
	cmd := exec.Command(self())
	cmd.Env = append(os.Environ(), EnvScenario+"=ok", envDir+"="+filepath.Join(t.TempDir(), "gone"))
	out, err := cmd.CombinedOutput()
	if !errors.As(err, new(*exec.ExitError)) || len(out) > 0 {
		t.Errorf("fake = %v, %q", err, out)
	}
}
