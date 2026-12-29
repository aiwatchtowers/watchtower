package acpkit

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/logredact"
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

func TestToolServerArgs(t *testing.T) {
	more := []string{"--session", "7", "--config", "/o.yaml"}
	for name, tc := range map[string]struct {
		folder, db string
		want       []string
	}{
		"no folder, no database":  {"", "", nil},
		"the database":            {"", "/w/a.db", []string{"mcp", "--db-path", "/w/a.db", "--session", "7", "--config", "/o.yaml"}},
		"the folder alone":        {"/f", "", []string{"mcp", "--read-folder", "/f", "--folder-only"}},
		"the folder and database": {"/f", "/w/a.db", []string{"mcp", "--read-folder", "/f", "--db-path", "/w/a.db", "--config", "/o.yaml"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, ToolServerArgs(tc.folder, tc.db, more))
		})
	}
	assert.Equal(t, []string{"--session", "7", "--config", "/o.yaml"}, more, "the caller's flags stay as they were")
}

func TestToolsLost(t *testing.T) {
	require.NoError(t, ToolsLost(nil, "Acme"))

	err := ToolsLost(fmt.Errorf("at the end: %w", ErrToolsNotStarted), "Acme")
	require.ErrorIs(t, err, ErrToolsNotStarted)
	assert.EqualError(t, err, "Watchtower's tools did not start in Acme (tools_not_started). Try again")

	err = ToolsLost(ErrToolsStopped, "Acme")
	require.ErrorIs(t, err, ErrToolsStopped)
	assert.EqualError(t, err, "Watchtower's tools stopped during the answer (tools_stopped). Try again")

	// A check that could not be made: the owner reads why, without the path,
	// and a log has neither.
	err = ToolsLost(fmt.Errorf("checking: %w", &fs.PathError{Op: "open", Path: "/home/owner/ready", Err: fs.ErrPermission}), "Acme")
	require.NotErrorIs(t, err, ErrToolsNotStarted)
	require.NotErrorIs(t, err, ErrToolsStopped)
	const said = "Watchtower could not check that its tools were there to the end of the answer. Try again. The check said: "
	assert.Equal(t, said+"permission denied", logredact.Full(err))
	assert.Contains(t, err.Error(), said+"[")
	assert.NotContains(t, err.Error(), "permission denied")
}
