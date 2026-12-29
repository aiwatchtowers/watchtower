package db

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
)

func fileToolDB(t *testing.T) (d *DB, path string, id int64) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d, path, toolRow(t, d)
}

func keepTool(t *testing.T, path string, id int64, op ToolOp, step string, at time.Time) {
	t.Helper()
	require.NoError(t, KeepToolChange(path, id, "codex", ToolChange{Op: op, Conversation: toolConvMain, Step: step}, at))
}

// unrecorded is what the readers of a codex row (toolRow) see of its folder.
func unrecorded(path string, id int64) string { return ToolsUnrecorded(path, id)["codex"] }

func keptNames(t *testing.T, path string, id int64) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(SessionDir(path, id), "tools-*", "*"))
	require.NoError(t, err)
	return names
}

// A change the database refused holds the Return by its file alone, until the
// next change of the row applies both in the order of their events.
func TestKeptToolChange_HoldsUntilTheNextWrite(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	assert.Empty(t, unrecorded(path, id))
	keepTool(t, path, id, ToolOpen, "3", run.Add(time.Second))
	assert.Equal(t, "2026-12-14T10:00:01.000Z", unrecorded(path, id))
	assert.True(t, toolsOpen(t, d, id, run))
	assert.False(t, toolsOpen(t, d, id, run.Add(time.Minute)), "a file from before the run")

	applyTool(t, d, id, ToolOpen, toolConvMain, "4", run.Add(2*time.Second))
	assert.Empty(t, keptNames(t, path, id))
	assert.True(t, toolsOpen(t, d, id, run))
	applyTool(t, d, id, ToolClose, toolConvMain, "4", run.Add(3*time.Second))
	assert.True(t, toolsOpen(t, d, id, run), "the kept call is still open: a parallel call's write does not lose it")

	// Its close is refused too: the call may be over, nobody knows.
	keepTool(t, path, id, ToolClose, "3", run.Add(4*time.Second))
	assert.True(t, toolsOpen(t, d, id, run))
	require.NoError(t, d.ApplyKeptToolChanges(id))
	assert.False(t, toolsOpen(t, d, id, run))
	assert.False(t, storedOpenTools(t, d, id).Valid)
	require.NoError(t, d.ApplyKeptToolChanges(id), "nothing kept")
}

// A close over a NULL column still takes the kept open before it.
func TestKeptToolChange_CloseAppliesTheKeptOpenFirst(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	keepTool(t, path, id, ToolOpen, "3", run.Add(time.Second))
	keepTool(t, path, id, ToolOpen, "4", run.Add(time.Second))
	applyTool(t, d, id, ToolClose, toolConvMain, "3", run.Add(2*time.Second))
	assert.JSONEq(t, `{"`+toolConvMain+`":{"4":"2026-12-14T10:00:01.000Z"}}`, storedOpenTools(t, d, id).String)
	applyTool(t, d, id, ToolCloseAll, "", "", run.Add(3*time.Second))
	assert.False(t, toolsOpen(t, d, id, run))
}

// The file of a hook that died while writing it, and one nobody can read:
// held until every call is closed.
func TestKeptToolChange_HalfWrittenHolds(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	keepTool(t, path, id, ToolOpen, "3", run.Add(time.Second))
	names := keptNames(t, path, id)
	require.Len(t, names, 1)
	for name, damage := range map[string]func() error{
		"half": func() error { return os.WriteFile(names[0], []byte(`{"Op":"op`), 0o600) },
		"null": func() error { return os.WriteFile(names[0], []byte(`null`), 0o600) },
	} {
		require.NoError(t, damage(), name)
		applyTool(t, d, id, ToolClose, toolConvMain, "3", run.Add(2*time.Second))
		assert.True(t, toolsOpen(t, d, id, run), name)
		applyTool(t, d, id, ToolCloseAll, "", "", run)
		assert.True(t, toolsOpen(t, d, id, run), "an older close of all")
		applyTool(t, d, id, ToolCloseAll, "", "", run.Add(3*time.Second))
		assert.False(t, toolsOpen(t, d, id, run), name)
		assert.Empty(t, keptNames(t, path, id))
	}
}

// A crash between the commit and the file's removal applies it again: at
// worst the call reads open once more, never closed.
func TestKeptToolChange_AppliedTwice(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	keepTool(t, path, id, ToolOpen, "3", run.Add(time.Second))
	names := keptNames(t, path, id)
	require.Len(t, names, 1)
	body, err := os.ReadFile(names[0])
	require.NoError(t, err)
	require.NoError(t, d.ApplyKeptToolChanges(id))
	require.NoError(t, os.WriteFile(names[0], body, 0o600))
	require.NoError(t, d.ApplyKeptToolChanges(id))
	assert.JSONEq(t, `{"`+toolConvMain+`":{"3":"2026-12-14T10:00:01.000Z"}}`, storedOpenTools(t, d, id).String)
}

func TestKeptToolChange_FilesAndErrors(t *testing.T) {
	_, path, id := fileToolDB(t)
	at := time.Now()
	keepTool(t, path, id, ToolOpen, "3", at)
	names := keptNames(t, path, id)
	require.Len(t, names, 1)
	info, err := os.Stat(names[0])
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Stat(filepath.Dir(names[0]))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	// A folder that is not one: nobody knows, and the error names no path.
	require.NoError(t, os.RemoveAll(filepath.Dir(names[0])))
	require.NoError(t, os.WriteFile(filepath.Dir(names[0]), nil, 0o600))
	assert.Equal(t, unknownSince, unrecorded(path, id))
	err = KeepToolChange(path, id, "codex", ToolChange{Op: ToolOpen, Conversation: "a", Step: "1"}, at)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), filepath.Dir(path))
	assert.Error(t, KeepToolChange("", id, "codex", ToolChange{Op: ToolOpen}, at))
	assert.Empty(t, unrecorded("", id))
}

// A database behind a symlink has one folder of kept changes, by whichever of
// its two paths it is reached.
func TestKeptToolChange_SymlinkedDatabase(t *testing.T) {
	_, file, id := fileToolDB(t)
	link := filepath.Join(t.TempDir(), "link.db")
	require.NoError(t, os.Symlink(file, link))
	d, err := Open(link)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for _, path := range []string{link, file} {
		keepTool(t, path, id, ToolOpen, "3", run.Add(time.Second))
		assert.Equal(t, "2026-12-14T10:00:01.000Z", unrecorded(link, id))
		assert.Equal(t, "2026-12-14T10:00:01.000Z", unrecorded(file, id))
		require.NoError(t, d.ApplyKeptToolChanges(id))
		assert.Empty(t, unrecorded(link, id))
		assert.Empty(t, unrecorded(file, id))
	}
}

// An unreadable file is retired by a close of all from after it, wherever
// that close was read from.
func TestKeptToolChange_HalfWrittenRetiredByAKeptCloseOfAll(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	half := func(at time.Time) {
		t.Helper()
		before := keptNames(t, path, id)
		keepTool(t, path, id, ToolOpen, "3", at)
		for _, name := range keptNames(t, path, id) {
			if !slices.Contains(before, name) {
				require.NoError(t, os.WriteFile(name, []byte(`{"Op":"op`), 0o600))
			}
		}
	}
	half(run.Add(time.Second))
	keepTool(t, path, id, ToolCloseAll, "", run.Add(2*time.Second))
	half(run.Add(3 * time.Second))
	require.NoError(t, d.ApplyKeptToolChanges(id))
	assert.Len(t, keptNames(t, path, id), 1, "the one from after the close stays")
	assert.Equal(t, "2026-12-14T10:00:03.000Z", unrecorded(path, id))

	keepTool(t, path, id, ToolCloseAll, "", run.Add(4*time.Second))
	applyTool(t, d, id, ToolClose, toolConvMain, "9", run.Add(5*time.Second))
	assert.Empty(t, keptNames(t, path, id), "another change's write applies the kept close")
}

// PROJ-12: a row reads and applies the changes of its own agent only. Another
// agent's, one that names none, and a folder of them nobody can read hold
// nothing there, however damaged, and stay out of the row for good.
func TestProj12_KeptToolChangeOfAnotherAgent(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	require.NoError(t, KeepToolChange(path, id, "agy", ToolChange{Op: ToolOpen, Conversation: "a", Step: "1"}, run.Add(time.Second)))
	require.NoError(t, KeepToolChange(path, id, "agy", ToolChange{Op: "?"}, run.Add(time.Second)))
	require.NoError(t, os.WriteFile(filepath.Join(SessionDir(path, id), "tools-other"), nil, 0o600))
	old := filepath.Join(SessionDir(path, id), "tools")
	require.NoError(t, os.Mkdir(old, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(old, "9790000005000-1.json"), []byte(`{"Op":"open","Conversation":"a","Step":"1"}`), 0o600))
	assert.False(t, toolsOpen(t, d, id, run))

	require.NoError(t, d.ApplyKeptToolChanges(id))
	applyTool(t, d, id, ToolClose, toolConvMain, "9", run.Add(2*time.Second))
	assert.False(t, storedOpenTools(t, d, id).Valid)
	applyTool(t, d, id, ToolOpen, toolConvMain, "3", run.Add(3*time.Second))
	assert.JSONEq(t, `{"`+toolConvMain+`":{"3":"2026-12-14T10:00:03.000Z"}}`, storedOpenTools(t, d, id).String)
	applyTool(t, d, id, ToolCloseAll, "", "", run.Add(4*time.Second))
	assert.False(t, toolsOpen(t, d, id, run))

	// The row's own agent's still holds beside them.
	keepTool(t, path, id, ToolOpen, "5", run.Add(5*time.Second))
	assert.True(t, toolsOpen(t, d, id, run))
	require.NoError(t, d.ApplyKeptToolChanges(id))
	assert.JSONEq(t, `{"`+toolConvMain+`":{"5":"2026-12-14T10:00:05.000Z"}}`, storedOpenTools(t, d, id).String)
}

// reportTools makes the kinds report their tool calls, as a harness module
// that implements harness.ToolCallReporter does.
func reportTools(t *testing.T, kinds ...agentkind.Kind) {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	agentkind.SetView(func() []agentkind.Descriptor {
		out := slices.Clone(prev)
		for i := range out {
			out[i].ReportsToolCalls = slices.Contains(kinds, out[i].Kind)
		}
		return out
	})
}

// PROJ-12: a session's folder that cannot be listed may hide a change of the
// row's own agent, so its calls are not known and its Return waits. An agent
// that reports no tool calls never keeps one: nothing holds there. A folder
// that is not there is empty.
func TestProj12_UnreadableSessionFolderHoldsItsOwnAgent(t *testing.T) {
	d, path, id := fileToolDB(t)
	run := time.Now()
	dir := SessionDir(path, id)
	readable := func() {
		t.Helper()
		_ = os.Chmod(filepath.Dir(dir), 0o700)
		_ = os.Chmod(dir, 0o700)
		require.NoError(t, os.RemoveAll(filepath.Dir(dir)))
	}
	t.Cleanup(readable)
	reportTools(t, agentkind.Codex)
	assert.False(t, toolsOpen(t, d, id, run), "no folder")
	for name, breaks := range map[string]func() error{
		"not a folder": func() error {
			return errors.Join(os.MkdirAll(filepath.Dir(dir), 0o700), os.WriteFile(dir, nil, 0o600))
		},
		"no permission": func() error { return errors.Join(os.MkdirAll(dir, 0o700), os.Chmod(dir, 0)) },
		"its parent":    func() error { return errors.Join(os.MkdirAll(dir, 0o700), os.Chmod(filepath.Dir(dir), 0)) },
	} {
		require.NoError(t, breaks(), name)
		assert.Equal(t, unknownSince, unrecorded(path, id), name)
		assert.True(t, toolsOpen(t, d, id, run), name)
		require.Error(t, d.ApplyKeptToolChanges(id), name)
		require.Error(t, d.ApplyToolChange(id, ToolChange{Op: ToolCloseAll}, run), "%s: a close it cannot order is no close", name)

		reportTools(t, agentkind.Claude)
		assert.False(t, toolsOpen(t, d, id, run), "%s: an agent that reports no calls", name)
		require.NoError(t, d.ApplyKeptToolChanges(id), name)
		require.NoError(t, d.ApplyToolChange(id, ToolChange{Op: ToolCloseAll}, run), name)
		reportTools(t, agentkind.Codex)

		readable()
		assert.False(t, toolsOpen(t, d, id, run), "%s: over once the folder is read again", name)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o700))
	require.NoError(t, os.WriteFile(dir, nil, 0o600))
	for _, kind := range []string{"", "../x"} {
		assert.Error(t, KeepToolChange(path, id, kind, ToolChange{Op: ToolOpen}, time.Now()), kind)
	}
}
