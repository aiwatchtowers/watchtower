package cmd

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/codex/codexrun"
)

// testCodexSocketDirEnv is codex-run's socket folder in a runCLIEnv
// subprocess, in place of this Mac's real one (TestMain).
const testCodexSocketDirEnv = "WATCHTOWER_TEST_CODEX_SOCKET_DIR"

// The command as the terminal starts it: every argument after the first --
// reaches codex byte for byte (a flag of cobra's and the second -- too), the
// socket goes to the private folder, and codex's exit code is the command's.
func TestCodexRunCommand(t *testing.T) {
	dir := t.TempDir()
	codex := filepath.Join(dir, "codex")
	stub := "#!/bin/sh\n" +
		`if [ "$1" = app-server ]; then printf %s "$3" >"$0.listen"; exit 1; fi` + "\n" +
		`printf '%s\n' "$@" >"$0.args"; exit 7` + "\n"
	require.NoError(t, os.WriteFile(codex, []byte(stub), 0o755))
	socks, err := os.MkdirTemp("/tmp", "cxr") // short: a socket path's limit
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socks) })
	t.Setenv(testCodexSocketDirEnv, socks)
	args := []string{"-c", "a=1", "resume", "id-1", "--", "--help me"}

	p := startCLI(t, append([]string{"workbench", "codex-run", "--", codex}, args...)...)
	var exit *exec.ExitError
	require.True(t, errors.As(p.wait(), &exit))
	assert.Equal(t, 7, exit.ExitCode())

	got, err := os.ReadFile(codex + ".args")
	require.NoError(t, err)
	assert.Equal(t, strings.Join(args, "\n")+"\n", string(got))
	if codexrun.GuardSupported() { // elsewhere codex-run starts no app-server
		listen, err := os.ReadFile(codex + ".listen")
		require.NoError(t, err)
		assert.Equal(t, socks, filepath.Dir(strings.TrimPrefix(string(listen), "unix://")))
	}
	assert.Equal(t, 1, strings.Count(p.stderr.String(), "\n"), "only the reason for plain Codex: %q", p.stderr.String())
}

func TestCodexRunCommandNeedsTheDashes(t *testing.T) {
	for _, args := range [][]string{{}, {"--"}, {"codex"}, {"codex", "--", "prompt"}} {
		p := startCLI(t, append([]string{"workbench", "codex-run"}, args...)...)
		var exit *exec.ExitError
		require.True(t, errors.As(p.wait(), &exit), "%q", args)
		assert.Equal(t, 2, exit.ExitCode(), "%q", args)
	}
}

// The hidden guard entry: codex-run starts the binary as
// `workbench codex-run --codex-run-guard <pid>` with its pipe on fd 3. The
// guard says ready, and once the pipe ends it stops the app-server (here a
// sleep, which the first SIGTERM ends) and exits 0.
func TestCodexRunGuardCommand(t *testing.T) {
	if !codexrun.GuardSupported() {
		t.Skip("no guard on this system")
	}
	server := exec.Command("/bin/sleep", "600")
	serverDone := startGroupOf(t, server)

	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
	readyR, readyW, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = readyR.Close() })
	g := exec.Command(os.Args[0], "workbench", "codex-run", codexrun.GuardArg, strconv.Itoa(server.Process.Pid))
	g.Env = append(os.Environ(), runCLIEnv+"=1", "GORACE=atexit_sleep_ms=0")
	g.ExtraFiles = []*os.File{pr}
	g.Stdout = readyW
	guardDone := startGroupOf(t, g)
	_, _ = pr.Close(), readyW.Close()
	// The read ends with the guard: it holds the only write end.
	line, _ := bufio.NewReader(readyR).ReadString('\n')
	require.Equal(t, "ready\n", line)

	_ = pw.Close() // codex-run is gone
	<-serverDone
	ws, ok := server.ProcessState.Sys().(syscall.WaitStatus)
	require.True(t, ok && ws.Signaled(), "app-server ended with %v", server.ProcessState)
	assert.Equal(t, syscall.SIGTERM, ws.Signal())
	<-guardDone
	assert.Equal(t, 0, g.ProcessState.ExitCode())
}

// startGroupOf starts cmd in its own process group and returns a channel
// closed once it is reaped; the cleanup kills the group and waits for it.
func startGroupOf(t *testing.T, cmd *exec.Cmd) <-chan struct{} {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH once it ended
		<-done
	})
	return done
}

// The child's fd 3 is /dev/null, set here: left free, the child's own
// first descriptor takes it, and when that is the runtime's kqueue (made at
// its first timer, which under load can come before anything else) fstat
// reports it as a FIFO on macOS, so the last case would pass the check.
func TestCodexRunGuardCommandNeedsAPidAndAPipe(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	require.NoError(t, err)
	t.Cleanup(func() { _ = devNull.Close() })
	for _, args := range [][]string{{"0"}, {"-1"}, {"1", "extra"}, {strconv.Itoa(os.Getpid())}} {
		p := startCLIFiles(t, []*os.File{devNull}, append([]string{"workbench", "codex-run", codexrun.GuardArg}, args...)...)
		var exit *exec.ExitError
		require.True(t, errors.As(p.wait(), &exit), "%q", args)
		assert.Equal(t, 2, exit.ExitCode(), "%q", args) // the last one: no pipe on fd 3
	}
}
