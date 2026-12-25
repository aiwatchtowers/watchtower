package copilot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	removed, err := Module{}.CleanupFiles(dir, liveIDs(sid))
	require.NoError(t, err)
	assert.Equal(t, []string{gone}, removed)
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
	removed, err := Module{}.CleanupFiles(dir, liveIDs())
	require.NoError(t, err)
	assert.Equal(t, []string{orphan}, removed)
	for _, n := range keep {
		assert.FileExists(t, filepath.Join(dir, n))
	}
	assert.DirExists(t, filepath.Join(dir, "copilot-mcp-"+sid+".json"))
	removed, err = Module{}.CleanupFiles(filepath.Join(dir, "missing"), liveIDs())
	require.NoError(t, err)
	assert.Nil(t, removed)
}

// A start that commits its row and writes its file while a cleanup runs
// keeps the file: the folder is listed before the live ids are read, so a
// listed file's row is in them.
func TestCopilotMCPConfigCleanupVersusStart(t *testing.T) {
	dir := t.TempDir()
	orphan, err := writeMCPConfig(dir, otherSID, []byte(`{}`))
	require.NoError(t, err)
	var started string
	removed, err := Module{}.CleanupFiles(dir, func() (map[string]bool, error) {
		// Read before the start committed: its id is not in the answer.
		started, err = writeMCPConfig(dir, sid, []byte(`{}`))
		return map[string]bool{}, err
	})
	require.NoError(t, err)
	assert.Equal(t, []string{orphan}, removed)
	assert.FileExists(t, started)
}

// Live ids that cannot be read remove nothing: an unread database is never
// "no session is live".
func TestCopilotMCPConfigCleanupUnreadLiveIDs(t *testing.T) {
	dir := t.TempDir()
	path, err := writeMCPConfig(dir, sid, []byte(`{}`))
	require.NoError(t, err)
	removed, err := Module{}.CleanupFiles(dir, func() (map[string]bool, error) { return nil, errors.New("database is locked") })
	require.ErrorContains(t, err, "database is locked")
	assert.Empty(t, removed)
	assert.FileExists(t, path)
}

// A launch killed part-way leaves a temp file: cleanup takes it once it is
// old, with no session file beside it too; a young one is a write in
// progress and stays, as does anything that is not such a temp file.
func TestCopilotMCPConfigCleanupStaleTemps(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * staleTempAge)
	add := func(name string, at time.Time) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, nil, 0o600))
		require.NoError(t, os.Chtimes(p, at, at))
		return p
	}
	stale := add(".copilot-mcp-"+sid+".json.123.tmp", old)
	keep := []string{
		add(".copilot-mcp-"+otherSID+".json.123.tmp", time.Now()),
		add(".copilot-mcp-notauuid.json.123.tmp", old),
		add(".other.json.123.tmp", old),
		add(".copilot-mcp-"+sid+".json.123.bak", old),
	}
	folder := filepath.Join(dir, ".copilot-mcp-"+sid+".json.456.tmp")
	require.NoError(t, os.Mkdir(folder, 0o700))
	require.NoError(t, os.Chtimes(folder, old, old))
	removed, err := Module{}.CleanupFiles(dir, liveIDs(sid))
	require.NoError(t, err)
	assert.Equal(t, []string{stale}, removed)
	assert.DirExists(t, folder)
	for _, p := range keep {
		assert.FileExists(t, p)
	}
}

// The name cleanup looks for is the one a write really uses.
func TestCopilotMCPConfigTempName(t *testing.T) {
	orig := renameFile
	t.Cleanup(func() { renameFile = orig })
	var tmp string
	renameFile = func(from, to string) error { tmp = filepath.Base(from); return orig(from, to) }
	_, err := writeMCPConfig(t.TempDir(), sid, []byte(`{}`))
	require.NoError(t, err)
	assert.True(t, tempSessionFile(tmp), tmp)
}

func liveIDs(ids ...string) func() (map[string]bool, error) {
	live := map[string]bool{}
	for _, id := range ids {
		live[id] = true
	}
	return func() (map[string]bool, error) { return live, nil }
}
