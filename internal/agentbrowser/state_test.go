package agentbrowser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Export follows @playwright/mcp's contract: the tool writes the state to
// the absolute file named in OutputDir and answers with a link relative to
// its own cwd. The layer reads the file it named (never the link), keeps
// the state in memory and removes the file at once.
func TestExportState_ReadsLinkedFileAndRemovesIt(t *testing.T) {
	st := newStub(t, nil)
	// Deeper than the child's cwd (the temp dir), so the printed link is
	// "out/nested/…" relative to that cwd, not to OutputDir.
	st.opts.OutputDir = filepath.Join(st.opts.OutputDir, "nested")
	require.NoError(t, os.MkdirAll(st.opts.OutputDir, 0o700))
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

// A timed-out export can still land after the call gave up: the child
// writes the plaintext state later. Stop removes it once the child is gone.
func TestExportState_LateFileRemovedOnStop(t *testing.T) {
	st := newStub(t, map[string]string{stubExportLateEnv: "1"})
	events := st.notify(t)
	s := st.start(t)

	ctx, cancel := context.WithCancel(testCtx(t))
	errc := make(chan error, 1)
	go func() {
		_, err := s.ExportState(ctx)
		errc <- err
	}()
	events.waitFor(t, "call", storageStateTool)
	cancel()
	require.ErrorIs(t, <-errc, context.Canceled)

	s.Stop()
	left, err := filepath.Glob(filepath.Join(st.opts.OutputDir, exportFilePrefix+"*"))
	require.NoError(t, err)
	require.Empty(t, left, "the late export is collected once the child is gone")
}

// A leftover export from an earlier, abandoned call is removed before the
// next export.
func TestExportState_RemovesLeftoversFirst(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	stale := filepath.Join(st.opts.OutputDir, exportFilePrefix+"stale.json")
	require.NoError(t, os.WriteFile(stale, []byte(exportedState), 0o600))

	_, err := s.ExportState(testCtx(t))
	require.NoError(t, err)
	require.NoFileExists(t, stale)
}
