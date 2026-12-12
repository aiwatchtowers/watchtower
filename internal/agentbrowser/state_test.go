package agentbrowser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Export follows @playwright/mcp's contract: the tool writes the state to
// the file named in OutputDir and answers with a link to it. The layer
// reads the file, keeps the state in memory and removes the file at once.
func TestExportState_ReadsLinkedFileAndRemovesIt(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)

	state, err := s.ExportState(testCtx(t))
	require.NoError(t, err)
	require.JSONEq(t, exportedState, string(state))

	calls := st.calls(t)
	require.Equal(t, storageStateTool, calls[len(calls)-1].Tool)
	name, _ := calls[len(calls)-1].Input["filename"].(string)
	require.Equal(t, st.opts.OutputDir, filepath.Dir(name))
	require.True(t, strings.HasPrefix(filepath.Base(name), exportFilePrefix), "export file %q", name)
	left, err := os.ReadDir(st.opts.OutputDir)
	require.NoError(t, err)
	require.Empty(t, left, "the exported file is removed at once")

	// The restart starts from the export.
	_, err = s.Call(testCtx(t), "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.JSONEq(t, exportedState, st.starts(t)[1].State)
}

// A link that points outside OutputDir is refused, never read; the state
// stays what it was and the file the layer named is removed.
func TestExportState_RefusesLinkOutsideOutputDir(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{"cookies":[],"origins":[]}`), 0o600))
	st := newStub(t, map[string]string{stubExportLinkEnv: outside})
	st.opts.StorageState = []byte(initialState)
	s := st.start(t)

	_, err := s.ExportState(testCtx(t))
	require.ErrorContains(t, err, "outside the output dir")
	require.FileExists(t, outside, "not touched")
	left, err := os.ReadDir(st.opts.OutputDir)
	require.NoError(t, err)
	require.Empty(t, left)

	_, err = s.Call(testCtx(t), "crash", nil)
	require.ErrorIs(t, err, ErrRestarted)
	require.JSONEq(t, initialState, st.starts(t)[1].State, "the refused export changed nothing")
}

// A relative link resolves against OutputDir; one climbing out with ".."
// is refused.
func TestExportPath(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator), "out")
	p, err := exportPath(dir, "Saved storage state to [storage-state.json](state-1.json)")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "state-1.json"), p)

	_, err = exportPath(dir, "Saved to [x](../etc/state.json)")
	require.ErrorContains(t, err, "outside the output dir")
	_, err = exportPath(dir, "Saved to [x](/out-other/state.json)")
	require.ErrorContains(t, err, "outside the output dir")
	_, err = exportPath(dir, "no link here")
	require.ErrorContains(t, err, "no file link")
}
