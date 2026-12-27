package acpkit

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit/acpkittest"
)

// toolServer is a running stand-in for `watchtower mcp --ready-file`.
type toolServer struct {
	cmd   *exec.Cmd
	stdin io.Closer
}

// startToolServer returns once the server holds its lock on ready.
func startToolServer(t *testing.T, ready string) *toolServer {
	t.Helper()
	argv := append(acpkittest.Command(t, acpkittest.ToolServer), ready)
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	s := &toolServer{cmd: cmd, stdin: stdin}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			s.kill()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "up\n", line)
	return s
}

func (s *toolServer) kill() {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
}

// end is what the server does when its client leaves.
func (s *toolServer) end(t *testing.T) {
	t.Helper()
	require.NoError(t, s.stdin.Close())
	require.NoError(t, s.cmd.Wait())
}

func TestToolServerAlive(t *testing.T) {
	t.Run("never there", func(t *testing.T) {
		assert.ErrorIs(t, ToolServerAlive(filepath.Join(t.TempDir(), "ready")), ErrToolsNotStarted)
	})
	t.Run("ended in order", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		s := startToolServer(t, ready)
		require.NoError(t, ToolServerAlive(ready))
		require.NoError(t, ToolServerAlive(ready), "asking changes nothing")
		s.end(t)
		assert.ErrorIs(t, ToolServerAlive(ready), ErrToolsStopped)
	})
	t.Run("killed", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		s := startToolServer(t, ready)
		s.kill()
		assert.ErrorIs(t, ToolServerAlive(ready), ErrToolsStopped)
	})
	t.Run("two on one file", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		one, two := startToolServer(t, ready), startToolServer(t, ready)
		one.end(t)
		require.NoError(t, ToolServerAlive(ready), "one that lives is enough")
		two.kill()
		assert.ErrorIs(t, ToolServerAlive(ready), ErrToolsStopped)
	})
	// Not known is not alive, and neither of the two known ends.
	t.Run("cannot be known", func(t *testing.T) {
		paths := []string{"\x00"} // fails before the lock is asked
		if os.Geteuid() == 0 {
			t.Log("skipped: a file that cannot be opened, since root opens one of mode 000")
		} else {
			closed := filepath.Join(t.TempDir(), "ready")
			require.NoError(t, os.WriteFile(closed, nil, 0o000))
			paths = append(paths, closed)
		}
		for _, path := range paths {
			err := ToolServerAlive(path)
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrToolsNotStarted)
			assert.NotErrorIs(t, err, ErrToolsStopped)
		}
	})
}
