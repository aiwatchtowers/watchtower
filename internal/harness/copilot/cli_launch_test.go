package copilot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// launchEnv is an Env whose lookup finds bin and whose Copilot home is a
// temporary folder.
func launchEnv(t *testing.T, bin string) harness.Env {
	t.Helper()
	home := t.TempDir()
	return harness.Env{Config: &config.Config{}, Overrides: map[harness.ID]harness.Override{ID: {
		Binary: func() (string, error) { return bin, nil },
		Home:   func() string { return home },
	}}}
}

func standInBinary(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "copilot")
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	return p
}

// A start's flags name the session's own MCP file, which mounts the
// workbench server as this session's: the row id and the rest of the launch
// environment are written into the entry.
func TestCopilotCLILaunchArgs(t *testing.T) {
	bin := standInBinary(t)
	dir := filepath.Join(t.TempDir(), "run")
	la, err := Module{}.CLILaunchArgs(launchEnv(t, bin), harness.SessionLaunch{
		CLI: "/opt/acme app/bin/watchtower", WorkbenchID: 7, SessionID: sid, RuntimeDir: dir,
		Env: []string{"WATCHTOWER_TERMINAL_SESSION_ID=42", "EXAMPLE=a=b"}})
	require.NoError(t, err)
	path := filepath.Join(dir, "copilot-mcp-"+sid+".json")
	assert.Equal(t, harness.LaunchArgs{Binary: bin, PathPrepend: filepath.Dir(bin),
		Args: []string{"--additional-mcp-config", "@" + path, "--allow-tool", "watchtower-workbench"}}, la)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"mcpServers":{"watchtower-workbench":{"type":"local","command":"/opt/acme app/bin/watchtower",
		"args":["mcp","--workbench","7","--agent","copilot"],"tools":["*"],
		"env":{"WATCHTOWER_TERMINAL_SESSION_ID":"42","EXAMPLE":"a=b"}}}}`, string(raw))

	// The next launch of the session replaces the file whole.
	_, err = Module{}.CLILaunchArgs(launchEnv(t, bin), harness.SessionLaunch{
		CLI: "/opt/acme/bin/watchtower", WorkbenchID: 7, SessionID: sid, RuntimeDir: dir})
	require.NoError(t, err)
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.NotContains(t, string(raw), "EXAMPLE")
}

// No binary (none found, a bare name, a path that is gone) is
// ErrBinaryNotFound, and no MCP file is left for a session that never runs.
func TestCopilotCLILaunchArgsNoBinary(t *testing.T) {
	for _, bin := range []string{"", "copilot", filepath.Join(t.TempDir(), "gone")} {
		dir := t.TempDir()
		_, err := Module{}.CLILaunchArgs(launchEnv(t, bin), harness.SessionLaunch{
			CLI: "/opt/acme/bin/watchtower", WorkbenchID: 7, SessionID: sid, RuntimeDir: dir})
		require.ErrorIs(t, err, harness.ErrBinaryNotFound, "%q", bin)
		entries, _ := os.ReadDir(dir)
		assert.Empty(t, entries)
	}
}

// A launch is refused, never run without its MCP server: a write that fails
// part-way, a start with no session id, no CLI or no folder.
func TestCopilotCLILaunchArgsRefusesWithoutMCP(t *testing.T) {
	bin := standInBinary(t)
	good := harness.SessionLaunch{CLI: "/opt/acme/bin/watchtower", WorkbenchID: 7, SessionID: sid, RuntimeDir: t.TempDir()}
	for name, spoil := range map[string]func(*harness.SessionLaunch){
		"no session":   func(s *harness.SessionLaunch) { s.SessionID = "" },
		"no cli":       func(s *harness.SessionLaunch) { s.CLI = "" },
		"no folder":    func(s *harness.SessionLaunch) { s.RuntimeDir = "" },
		"no workbench": func(s *harness.SessionLaunch) { s.WorkbenchID = 0 },
		"bad env":      func(s *harness.SessionLaunch) { s.Env = []string{"NOVALUE"} },
	} {
		s := good
		spoil(&s)
		la, err := Module{}.CLILaunchArgs(launchEnv(t, bin), s)
		require.Error(t, err, name)
		assert.Empty(t, la, name)
	}
	orig := renameFile
	renameFile = func(string, string) error { return errors.New("disk full") }
	t.Cleanup(func() { renameFile = orig })
	_, err := Module{}.CLILaunchArgs(launchEnv(t, bin), good)
	require.ErrorContains(t, err, "disk full")
	entries, _ := os.ReadDir(good.RuntimeDir)
	assert.Empty(t, entries, "the temp file is gone")
}
