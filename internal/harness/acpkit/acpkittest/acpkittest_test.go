package acpkittest

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	Main(os.Getenv(EnvScenario))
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
