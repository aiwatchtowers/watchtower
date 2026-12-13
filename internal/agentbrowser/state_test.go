package agentbrowser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	require.Empty(t, exportFiles(t, st.opts.OutputDir), "the late export is collected once the child is gone")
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
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	t.Cleanup(release) // a failed assertion never leaves the export parked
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
	select {
	case <-replied:
	case r := <-done:
		t.Fatalf("the export returned before its reply hook (err: %v)", r.err)
	case <-t.Context().Done():
		t.Fatal("test context ended before the reply")
	}
	s.Stop() // the child is gone and its leftovers swept
	release()
	var r result
	select {
	case r = <-done:
	case <-t.Context().Done():
		t.Fatal("test context ended before the export returned")
	}
	require.NoError(t, r.err)
	require.JSONEq(t, exportedState, string(r.state))
	left, err := os.ReadDir(st.opts.OutputDir)
	require.NoError(t, err)
	require.Empty(t, left)
}

// Stop during an export whose reply has not come, with the file already
// on disk: the export is not reading it, so Stop's sweep (after the child
// is reaped, when nothing can write it again) collects it. The export is
// held before its own remove until Stop returns, so only the sweep can
// have removed the file.
func TestExportState_StopBeforeReplyLeavesNoFile(t *testing.T) {
	st := newStub(t, map[string]string{stubExportLateEnv: "early"})
	timer := newFakeTimer()
	st.opts.after = timer.After
	held, resume := make(chan struct{}), make(chan struct{})
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	t.Cleanup(release)
	st.opts.exportEnding = func() {
		close(held)
		<-resume
	}
	events := st.notify(t)
	s := st.start(t)
	// After start, so it runs before the stub's cleanup stops the session:
	// a failure before the Fire below never leaves Stop on an unfired timer.
	var fireOnce sync.Once
	fire := func() { fireOnce.Do(timer.Fire) }
	t.Cleanup(fire)

	errc := make(chan error, 1)
	go func() {
		_, err := s.ExportState(testCtx(t))
		errc <- err
	}()
	events.waitForOr(t, "call", storageStateTool, errc, held)
	written := exportFiles(t, st.opts.OutputDir)
	require.Len(t, written, 1, "the stub wrote the export before the call event")

	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	<-timer.armed // the stub is busy in the handler and ignores EOF
	fire()
	<-held // the export's call failed; its own remove has not run
	<-stopped
	require.NoFileExists(t, written[0], "Stop's sweep removed the export")
	release()
	require.ErrorIs(t, <-errc, ErrClosed)
}

// Stop between the reply and the export marking its file: the export
// sees the session closed in the same critical section and returns
// ErrClosed, never a "missing file" read; nothing is left behind.
func TestExportState_StopBeforeMarkReturnsClosed(t *testing.T) {
	st := newStub(t, nil)
	replied, resume := make(chan struct{}), make(chan struct{})
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	t.Cleanup(release)
	st.opts.exportReplyIn = func() {
		close(replied)
		<-resume
	}
	s := st.start(t)

	errc := make(chan error, 1)
	go func() {
		_, err := s.ExportState(testCtx(t))
		errc <- err
	}()
	select {
	case <-replied:
	case err := <-errc:
		t.Fatalf("the export returned before its reply (err: %v)", err)
	case <-t.Context().Done():
		t.Fatal("test context ended before the reply")
	}
	s.Stop() // sweeps the unmarked file
	release()
	require.ErrorIs(t, <-errc, ErrClosed)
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

	require.NoError(t, removeLeftovers(dir, exportFilePrefix, keep))
	require.NoFileExists(t, filepath.Join(dir, exportFilePrefix+"a.json"))
	require.FileExists(t, keep, "the active export is spared")
	require.DirExists(t, filepath.Join(dir, exportFilePrefix+"dir"), "regular files only")
	require.FileExists(t, filepath.Join(sibling, exportFilePrefix+"a.json"), "a sibling dir is not touched")

	require.NoError(t, removeLeftovers(filepath.Join(root, "missing"), exportFilePrefix, ""))
}

// exportFiles lists the export files in dir (listed, not globbed, so the
// dir name may hold any character).
func exportFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), exportFilePrefix) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// A scratch file the child wrote late for a cancelled tool call is gone
// once Stop has reaped the child; kept outputs and other files stay.
func TestStop_SweepsScratchFiles(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	dir := st.opts.OutputDir
	late := filepath.Join(dir, scratchFilePrefix+"late.html")
	kept := filepath.Join(dir, outputFilePrefix+"kept.md")
	for _, p := range []string{late, kept} {
		require.NoError(t, os.WriteFile(p, []byte("<p>page</p>"), 0o600))
	}
	s.Stop()
	require.NoFileExists(t, late)
	require.FileExists(t, kept, "kept outputs are T4's to clear")
}

// A stop while the tool layer reads a scratch file spares that file.
func TestStop_SparesTheHeldScratchFile(t *testing.T) {
	st := newStub(t, nil)
	s := st.start(t)
	dir := st.opts.OutputDir
	held := filepath.Join(dir, scratchFilePrefix+"held.html")
	other := filepath.Join(dir, scratchFilePrefix+"other.html")
	for _, p := range []string{held, other} {
		require.NoError(t, os.WriteFile(p, []byte("<p>page</p>"), 0o600))
	}
	s.holdScratch(held)
	s.Stop()
	require.FileExists(t, held)
	require.NoFileExists(t, other)
}

// Each sweep takes only its own prefix: the layer's scratch sweep spares
// kept outputs and exports, the export sweep spares the layer's files.
func TestSweepsSpareEachOthersFiles(t *testing.T) {
	dir := t.TempDir()
	write := func() map[string]string {
		files := map[string]string{}
		for _, prefix := range []string{scratchFilePrefix, outputFilePrefix, exportFilePrefix} {
			p := filepath.Join(dir, prefix+"x.dat")
			require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
			files[prefix] = p
		}
		return files
	}
	files := write()
	require.NoError(t, removeLeftovers(dir, scratchFilePrefix, ""))
	require.NoFileExists(t, files[scratchFilePrefix])
	require.FileExists(t, files[outputFilePrefix])
	require.FileExists(t, files[exportFilePrefix])

	files = write()
	require.NoError(t, removeLeftovers(dir, exportFilePrefix, ""))
	require.NoFileExists(t, files[exportFilePrefix])
	require.FileExists(t, files[outputFilePrefix])
	require.FileExists(t, files[scratchFilePrefix])
}
