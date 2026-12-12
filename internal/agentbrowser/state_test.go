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

// Stop's sweep runs while an export's reply has arrived but its file is
// not read yet: the sweep leaves that one file to the export, which reads
// and removes it. No plaintext file is left once both return.
func TestExportState_StopSweepSparesTheActiveExport(t *testing.T) {
	st := newStub(t, nil)
	replied, resume := make(chan struct{}), make(chan struct{})
	st.opts.exportReplied = func() {
		close(replied)
		<-resume
	}
	s := st.start(t)

	type result struct {
		state []byte
		err   error
	}
	done := make(chan result, 1)
	go func() {
		state, err := s.ExportState(testCtx(t))
		done <- result{state, err}
	}()
	<-replied
	s.Stop() // the child is gone and its leftovers swept
	close(resume)
	r := <-done
	require.NoError(t, r.err)
	require.JSONEq(t, exportedState, string(r.state))
	left, err := os.ReadDir(st.opts.OutputDir)
	require.NoError(t, err)
	require.Empty(t, left)
}

// The sweep lists OutputDir itself, so a dir name with glob
// metacharacters neither breaks it nor reaches a sibling.
func TestRemoveExportLeftovers_MetacharactersInDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "out[1]")
	sibling := filepath.Join(root, "out1")
	for _, d := range []string{dir, sibling} {
		require.NoError(t, os.MkdirAll(d, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(d, exportFilePrefix+"a.json"), []byte("{}"), 0o600))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, exportFilePrefix+"dir"), 0o700))
	keep := filepath.Join(dir, exportFilePrefix+"keep.json")
	require.NoError(t, os.WriteFile(keep, []byte("{}"), 0o600))

	require.NoError(t, removeExportLeftovers(dir, keep))
	require.NoFileExists(t, filepath.Join(dir, exportFilePrefix+"a.json"))
	require.FileExists(t, keep, "the active export is spared")
	require.DirExists(t, filepath.Join(dir, exportFilePrefix+"dir"), "regular files only")
	require.FileExists(t, filepath.Join(sibling, exportFilePrefix+"a.json"), "a sibling dir is not touched")

	require.NoError(t, removeExportLeftovers(filepath.Join(root, "missing"), ""))
}
