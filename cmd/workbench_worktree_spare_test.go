package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/fsutil"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

// runSpare runs `workbench worktree spare` in process (TestMain sets
// spareStartDelay to 0 and keeps the test process's priority).
func runSpare(t *testing.T, idArg string) string {
	t.Helper()
	_, stderr, err := runWorkbench(t, "worktree", "spare", "--workbench", idArg)
	resetSetFlags(workbenchWorktreeCmd.Commands()...)
	require.NoError(t, err, "the prep always exits 0")
	return stderr
}

func spareState(t *testing.T, folder string, id int64) (string, workbenchgit.SpareState) {
	t.Helper()
	path, state, err := workbenchgit.FindSpare(context.Background(), workbenchgit.Options{Folder: folder}, id)
	require.NoError(t, err)
	return path, state
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	bin, ok := gitbin.Locate()
	require.True(t, ok)
	c := exec.Command(bin, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func (f *worktreeFixture) dbPath(t *testing.T) string {
	t.Helper()
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	return cfg.DBPath()
}

// SPARE11: a workbench whose folder is outside git prepares nothing: exit
// 0, no line, no worktree.
func TestSPARE11_NonGitFolderPreparesNothing(t *testing.T) {
	database := writeActionsConfig(t)
	folder := t.TempDir()
	id, err := database.CreateWorkbench("plain", folder)
	require.NoError(t, err)
	stderr := runSpare(t, strconv.FormatInt(id, 10))
	assert.Empty(t, stderr)
	assert.NoDirExists(t, filepath.Join(folder, ".claude", "worktrees"))
}

// The prep builds the spare with the workbench install, which leaves
// `git status --porcelain` clean (its files are excluded), and marks it
// ready; a second prep finds it ready and builds nothing (no install runs).
func TestSpareCommandBuildsMarksAndIsIdempotent(t *testing.T) {
	f := newWorktreeFixture(t)
	assert.Empty(t, runSpare(t, f.idArg))
	path, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	assert.Equal(t, filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg), path)
	assert.FileExists(t, filepath.Join(path, ".claude", "settings.local.json"), "the install is in the spare")
	assert.DirExists(t, filepath.Join(path, ".claude", "skills", "watchtower-workbench"))
	assert.Empty(t, strings.TrimSpace(gitOut(t, path, "status", "--porcelain")), "the install leaves the spare clean")
	assert.Contains(t, f.joinedCalls(), f.folder+" :: claude mcp add", "the registration is the main checkout's, made by the prep")

	calls := f.joinedCalls()
	worktrees := gitOut(t, f.folder, "worktree", "list", "--porcelain")
	assert.Empty(t, runSpare(t, f.idArg))
	assert.Equal(t, calls, f.joinedCalls(), "a ready spare: no install, no claude")
	assert.Equal(t, worktrees, gitOut(t, f.folder, "worktree", "list", "--porcelain"), "no worktree added")
}

// A second builder finds the one-builder lock held and exits at once.
func TestSpareCommandSecondBuilderExits(t *testing.T) {
	f := newWorktreeFixture(t)
	unlock, ok, err := fsutil.TryLockFile(spareLockPath(f.dbPath(t), f.id))
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	assert.Empty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
}

// The workbench deleted while the prep built: its build is removed under
// the placement lock, never marked ready.
func TestSpareCommandDeletedWorkbenchRemovesItsBuild(t *testing.T) {
	f := newWorktreeFixture(t)
	spareBeforeMark = func() {
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`DELETE FROM projects WHERE id = ?`, f.id)
		require.NoError(t, err)
	}
	t.Cleanup(func() { spareBeforeMark = nil })
	stderr := runSpare(t, f.idArg)
	assert.Contains(t, stderr, "the workbench was deleted")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
	assert.NoDirExists(t, filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg))
	assert.Empty(t, strings.TrimSpace(gitOut(t, f.folder, "branch", "--list", "wt/spare-"+f.idArg)), "its branch is gone")
}

// A prep killed before its final lock (app quit, crash) leaves an unlocked
// spare; a claim that failed after its unlock leaves one too (ruling R5).
// The next prep repairs it and builds a ready one.
func TestSpareCommandRepairsAnInterruptedSpare(t *testing.T) {
	f := newWorktreeFixture(t)
	ctx := context.Background()
	o := workbenchgit.Options{Folder: f.folder}
	_, err := workbenchgit.BuildSpare(ctx, o, f.id, nil) // killed before MarkSpareReady
	require.NoError(t, err)
	_, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareBroken, state)
	assert.Empty(t, runSpare(t, f.idArg))
	path, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)

	gitOut(t, f.folder, "worktree", "unlock", path) // a claim stopped after its unlock
	_, state = spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareBroken, state)
	assert.Empty(t, runSpare(t, f.idArg))
	_, state = spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
}

// The claim's install puts the files in and runs no claude: the prep's
// registration of the main checkout (in Claude's config, as the real CLI
// writes it) serves the claimed worktree.
func TestInstallWorktreeFilesRunsNoClaudeInAClaimedSpare(t *testing.T) {
	f := newWorktreeFixture(t)
	require.Empty(t, runSpare(t, f.idArg))
	registered := map[string]any{"projects": map[string]any{f.folder: map[string]any{"mcpServers": map[string]any{
		"watchtower-workbench": map[string]any{"command": "/usr/local/bin/watchtower", "args": []string{"mcp", "--workbench", f.idArg}},
	}}}}
	b, err := json.Marshal(registered)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv("HOME"), ".claude.json"), b, 0o600))
	ctx := context.Background()
	res, claimed := workbenchgit.ClaimSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, "s1", nil)
	require.True(t, claimed)
	require.True(t, res.Created, "%+v", res)
	require.NoError(t, os.RemoveAll(filepath.Join(res.Cwd, ".claude", "skills")))
	before := f.joinedCalls()
	require.NoError(t, installWorktreeFiles(ctx, f.id, res.Cwd, ""))
	assert.Equal(t, before, f.joinedCalls(), "no claude process on the click path")
	assert.DirExists(t, filepath.Join(res.Cwd, ".claude", "skills", "watchtower-workbench"))
}

// With codex found, the prep also installs codex's skill and trusts its
// hooks (the app-server starts there, off the click path), and the spare
// still reads clean; the claim's install for a codex session starts no
// app-server.
func TestSpareWithCodexStaysCleanAndTheClaimStartsNoAppServer(t *testing.T) {
	f := newWorktreeFixture(t)
	codexFake := useFakeCmdCodex(t)
	assert.Empty(t, runSpare(t, f.idArg))
	path, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	assert.NotNil(t, codexFake.ctx, "the prep trusts codex's hooks")
	assert.DirExists(t, filepath.Join(path, ".agents", "skills", "watchtower-workbench"))
	assert.Empty(t, strings.TrimSpace(gitOut(t, path, "status", "--porcelain")))

	ctx := context.Background()
	res, claimed := workbenchgit.ClaimSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, "cx", nil)
	require.True(t, claimed)
	require.True(t, res.Created, "%+v", res)
	codexFake.ctx = nil
	_ = installWorktreeFiles(ctx, f.id, res.Cwd, agentkind.Codex)
	assert.Nil(t, codexFake.ctx, "no codex app-server on the click path")
	assert.DirExists(t, filepath.Join(res.Cwd, ".agents", "skills", "watchtower-workbench"))
}
