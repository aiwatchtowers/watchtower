package copilot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const otherSID = "00000000-0000-4000-8000-000000000032"

// A rename that fails part-way leaves the old file whole and no temp file
// behind; the next write succeeds.
func TestCopilotMCPConfigAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path, err := writeMCPConfig(dir, sid, []byte(`{"old":true}`))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "copilot-mcp-"+sid+".json"), path)

	orig := renameFile
	renameFile = func(string, string) error { return errors.New("disk full") }
	_, err = writeMCPConfig(dir, sid, []byte(`{"new":true}`))
	renameFile = orig
	require.Error(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"old":true}`, string(raw))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp file left")

	_, err = writeMCPConfig(dir, sid, []byte(`{"new":true}`))
	require.NoError(t, err)
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"new":true}`, string(raw))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestCopilotMCPConfigRefusesNonSessionID(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"", "../escape", "ABCDEF00-0000-4000-8000-000000000031"} {
		_, err := writeMCPConfig(dir, id, []byte(`{}`))
		assert.Error(t, err, id)
	}
	entries, _ := os.ReadDir(dir)
	assert.Empty(t, entries)
}

// A deleted session's file goes; a live one's stays.
func TestCopilotMCPConfigRemovedOnDelete(t *testing.T) {
	dir := t.TempDir()
	live, err := writeMCPConfig(dir, sid, []byte(`{}`))
	require.NoError(t, err)
	gone, err := writeMCPConfig(dir, otherSID, []byte(`{}`))
	require.NoError(t, err)
	assert.Equal(t, []string{gone}, Module{}.CleanupFiles(dir, map[string]bool{sid: true}))
	assert.FileExists(t, live)
	assert.NoFileExists(t, gone)
}

// Cleanup after a restart touches only copilot-mcp-<uuid>.json names; a
// folder that cannot be read removes nothing.
func TestCopilotMCPConfigOrphanCleanup(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"copilot-mcp-notauuid.json", "other.json", "copilot-mcp-" + sid + ".txt", "codex-mcp-" + otherSID + ".json"}
	for _, n := range keep {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), nil, 0o600))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "copilot-mcp-"+sid+".json"), 0o700))
	orphan, err := writeMCPConfig(dir, otherSID, []byte(`{}`))
	require.NoError(t, err)
	assert.Equal(t, []string{orphan}, Module{}.CleanupFiles(dir, nil))
	for _, n := range keep {
		assert.FileExists(t, filepath.Join(dir, n))
	}
	assert.DirExists(t, filepath.Join(dir, "copilot-mcp-"+sid+".json"))
	assert.Nil(t, Module{}.CleanupFiles(filepath.Join(dir, "missing"), nil))
}
