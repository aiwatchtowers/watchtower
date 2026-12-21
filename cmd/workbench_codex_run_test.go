package cmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	listen, err := os.ReadFile(codex + ".listen")
	require.NoError(t, err)
	assert.Equal(t, socks, filepath.Dir(strings.TrimPrefix(string(listen), "unix://")))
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
