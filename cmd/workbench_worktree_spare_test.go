package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/gitbin"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionstart"
	"watchtower/internal/workbenchcheck"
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
	_, err := workbenchgit.BuildSpare(ctx, o, f.id, nil) // killed before the mark (SpareCleanHead + LockSpareAt)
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
	require.NoError(t, installWorktreeFiles(ctx, f.id, res.Cwd, agentkind.Codex))
	assert.Nil(t, codexFake.ctx, "no codex app-server on the click path")
	assert.DirExists(t, filepath.Join(res.Cwd, ".agents", "skills", "watchtower-workbench"))
}

// spareGitCalls records the prep's git argv, each with whether the prep held
// the placement lock when it ran.
type spareGitCalls struct {
	mu     sync.Mutex
	locked bool
	calls  []spareGitCall
}

type spareGitCall struct {
	args   []string
	locked bool
}

func recordSpareGit(t *testing.T) *spareGitCalls {
	t.Helper()
	r := &spareGitCalls{}
	prevRun, prevLocked := spareGitRun, spareLocked
	spareGitRun = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		r.mu.Lock()
		r.calls = append(r.calls, spareGitCall{args: append([]string(nil), args...), locked: r.locked})
		r.mu.Unlock()
		return workbenchcheck.ExecRunner(ctx, dir, stdin, name, args...)
	}
	spareLocked = func(held bool) {
		r.mu.Lock()
		r.locked = held
		r.mu.Unlock()
	}
	t.Cleanup(func() { spareGitRun, spareLocked = prevRun, prevLocked })
	return r
}

// lockedCalls is every git call made under the placement lock; heavy names
// those that read or write the work tree.
func (r *spareGitCalls) lockedCalls() (all, heavy [][]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if !c.locked {
			continue
		}
		all = append(all, c.args)
		sub := ""
		if len(c.args) > 1 {
			sub = c.args[1]
		}
		switch {
		case slices.Contains([]string{"status", "checkout", "ls-files", "diff", "clean"}, c.args[0]),
			slices.Contains(c.args, "read-tree"),
			c.args[0] == "worktree" && slices.Contains([]string{"add", "remove", "prune", "move"}, sub):
			heavy = append(heavy, c.args)
		}
	}
	return all, heavy
}

// The placement lock — which a click-path start waits on — is held only for
// a few small git calls: the build, the status reads, a repair's removal
// and the install all run outside it, in every path (fresh build, repair of
// a broken spare, a workbench deleted before the mark).
func TestSparePrepHoldsThePlacementLockOnlyForSmallGitCalls(t *testing.T) {
	f := newWorktreeFixture(t)
	rec := recordSpareGit(t)
	assert.Empty(t, runSpare(t, f.idArg))
	path, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	all, heavy := rec.lockedCalls()
	assert.NotEmpty(t, all, "the mark is under the placement lock")
	assert.LessOrEqual(t, len(all), 6, "%v", all)
	assert.Empty(t, heavy)

	gitOut(t, f.folder, "worktree", "unlock", path) // a claim stopped after its checkout: broken
	writeSpareMarker(t, path, strconv.FormatInt(f.id, 10)+" claim wt/stopped-claim")
	gitOut(t, path, "checkout", "-q", "-b", "wt/stopped-claim")
	rec.calls = nil
	assert.Empty(t, runSpare(t, f.idArg))
	_, state = spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	_, heavy = rec.lockedCalls()
	assert.Empty(t, heavy, "the repair runs outside the placement lock")

	path, _ = spareState(t, f.folder, f.id)
	gitOut(t, f.folder, "worktree", "unlock", path)
	rec.calls = nil
	spareBeforeMark = func() { deleteWorkbenchRow(t, f.id) }
	t.Cleanup(func() { spareBeforeMark = nil })
	assert.Contains(t, runSpare(t, f.idArg), "the workbench was deleted")
	_, state = spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
	_, heavy = rec.lockedCalls()
	assert.Empty(t, heavy, "the deleted workbench's build is removed outside the placement lock")
}

func deleteWorkbenchRow(t *testing.T, id int64) {
	t.Helper()
	_, database, err := openJiraCmdDB()
	require.NoError(t, err)
	defer database.Close()
	_, err = database.Exec(`DELETE FROM projects WHERE id = ?`, id)
	require.NoError(t, err)
}

// The prep's install (which registers the main checkout's MCP server) waits
// for the folder lock a workbench delete holds and reads the workbench
// again: a delete that ran first leaves no registration to a gone id, and
// the build is removed.
func TestSpareInstallWaitsForAWorkbenchDeleteUnderTheFolderLock(t *testing.T) {
	f := newWorktreeFixture(t)
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	deleting, err := lockFolders(context.Background(), cfg) // the delete holds it
	require.NoError(t, err)
	waiting := make(chan struct{})
	var once sync.Once
	prev := folderLockWait
	folderLockWait = func() { once.Do(func() { close(waiting) }) }
	t.Cleanup(func() { folderLockWait = prev })

	done := make(chan string, 1)
	go func() {
		_, stderr, _ := runWorkbench(t, "worktree", "spare", "--workbench", f.idArg)
		done <- stderr
	}()
	select { // built, now waiting to install — or a regression that never waits
	case <-waiting:
	case stderr := <-done:
		t.Fatalf("the prep ended without waiting for the folder lock: %s", stderr)
	}
	deleteWorkbenchRow(t, f.id)
	deleting()
	stderr := <-done
	resetSetFlags(workbenchWorktreeCmd.Commands()...)
	assert.Contains(t, stderr, "the workbench was deleted")
	assert.NotContains(t, f.joinedCalls(), "mcp add", "nothing is registered for a deleted workbench")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
}

// Codex's install failing (its hook trust: the claim skips it) leaves the
// spare unmarked; the next prep repairs it and marks a new one ready.
func TestSpareCodexTrustFailureLeavesItUnmarkedUntilTheNextPrep(t *testing.T) {
	f := newWorktreeFixture(t)
	useFakeCmdCodex(t)
	fakeStart := codexAppServerStart
	codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
		return nil, errors.New("app-server down")
	}
	stderr := runSpare(t, f.idArg)
	assert.Contains(t, stderr, "not marked ready")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareBroken, state)

	codexAppServerStart = fakeStart
	assert.Empty(t, runSpare(t, f.idArg))
	_, state = spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
}

// OpenCode's plugin runs its hooks: a new worktree for it needs nothing of
// Codex's, on either install path, though Codex is there.
func TestWorktreeForOpenCodeInstallsNothingOfCodex(t *testing.T) {
	opencodetest.KnownProvider(t)
	f := newWorktreeFixture(t)
	useFakeCmdCodex(t)
	started := 0
	codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
		started++
		return nil, errors.New("app-server down")
	}
	ctx := context.Background()
	codexSkills := filepath.Join(f.folder, ".agents")
	require.NoError(t, installIntegration(ctx, f.id, f.folder, "opencode", true))
	require.NoError(t, installWorktreeFiles(ctx, f.id, f.folder, "opencode"))
	assert.Zero(t, started)
	assert.NoDirExists(t, codexSkills)
	// The same folder for Codex.
	require.NoError(t, installWorktreeFiles(ctx, f.id, f.folder, agentkind.Codex))
	assert.DirExists(t, codexSkills)
	require.Error(t, installIntegration(ctx, f.id, f.folder, agentkind.Codex, true))
	assert.Positive(t, started)
}

// The claim's install runs claude only when the main checkout's
// registration cannot be confirmed as this install's (here: Claude's config
// is missing): one `claude mcp add`, in the main checkout.
func TestInstallWorktreeFilesAddsTheRegistrationWhenItCannotBeConfirmed(t *testing.T) {
	f := newWorktreeFixture(t)
	require.Empty(t, runSpare(t, f.idArg))
	require.NoFileExists(t, filepath.Join(os.Getenv("HOME"), ".claude.json"))
	ctx := context.Background()
	res, claimed := workbenchgit.ClaimSpare(ctx, workbenchgit.Options{Folder: f.folder}, f.id, "s1", nil)
	require.True(t, claimed)
	require.True(t, res.Created, "%+v", res)
	before := len(strings.Split(f.joinedCalls(), "\n"))
	require.NoError(t, installWorktreeFiles(ctx, f.id, res.Cwd, agentkind.Claude))
	added := strings.Split(f.joinedCalls(), "\n")[before:]
	assert.Equal(t, []string{f.folder + " :: claude mcp add --scope local watchtower-workbench -- /usr/local/bin/watchtower mcp --workbench " + f.idArg}, added)
}

// A prep that fails leaves one line in the workspace's watchtower.log (the
// daemon's log) with the workbench id and the failure's class: here a
// spare with the owner's changes, which no prep removes.
func TestSpareFailureIsLoggedForTheOwner(t *testing.T) {
	f := newWorktreeFixture(t)
	require.Empty(t, runSpare(t, f.idArg))
	path, _ := spareState(t, f.folder, f.id)
	gitOut(t, f.folder, "worktree", "unlock", path)
	require.NoError(t, os.WriteFile(filepath.Join(path, "notes.txt"), []byte("mine\n"), 0o600))
	assert.Contains(t, runSpare(t, f.idArg), "changes")
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "workbench "+f.idArg+": the spare worktree was not prepared (the spare has changes)")
	assert.Contains(t, string(b), "--workbench "+f.idArg+" --workspace test`", "the hint names the workspace")
	assert.NotContains(t, string(b), path, "no path in the log")
}

// The prep opens the database of the workspace the start ran in.
func TestSparePrepGetsTheStartsWorkspace(t *testing.T) {
	writeActionsConfig(t)
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	var got string
	prev := workbenchSpareSpawn
	workbenchSpareSpawn = func(_ int64, workspace string) error {
		got = workspace
		assert.FileExists(t, sparePendingPath(cfg.DBPath(), 3), "the request is recorded before the spawn")
		return nil
	}
	t.Cleanup(func() { workbenchSpareSpawn = prev })
	sessionStartDeps(cfg, database).PrepareSpare(3)
	require.NoError(t, database.Close())
	assert.Equal(t, "test", got)
	assert.Equal(t, []string{"workbench", "worktree", "spare", "--workbench", "3", "--config", flagConfig, "--workspace", "test"},
		spareSpawnArgs(3, "test"))
}

// spareGitCount is how many recorded calls start with sub.
func (r *spareGitCalls) count(sub ...string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if len(c.args) >= len(sub) && slices.Equal(c.args[:len(sub)], sub) {
			n++
		}
	}
	return n
}

// An install that keeps failing (codex's trust here) leaves the spare
// unmarked; the next prep installs again in place — no new checkout, no
// removal — and marks it once the install succeeds.
func TestSpareInstallFailureIsRetriedInPlace(t *testing.T) {
	f := newWorktreeFixture(t)
	useFakeCmdCodex(t)
	fakeStart := codexAppServerStart
	codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
		return nil, errors.New("app-server down")
	}
	rec := recordSpareGit(t)
	assert.Contains(t, runSpare(t, f.idArg), "not marked ready")
	assert.Equal(t, 1, rec.count("worktree", "add"))
	assert.Contains(t, runSpare(t, f.idArg), "not marked ready")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareBroken, state)
	assert.Equal(t, 1, rec.count("worktree", "add"), "the second prep built nothing")
	assert.Zero(t, rec.count("worktree", "remove"), "and removed nothing")

	codexAppServerStart = fakeStart
	assert.Empty(t, runSpare(t, f.idArg))
	_, state = spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
	assert.Equal(t, 1, rec.count("worktree", "add"))
	assert.Zero(t, rec.count("worktree", "remove"))
}

// The mark never waits for the repository's worktree lock while it holds
// the placement lock: busy, it lets the placement lock go, waits for the
// worktree lock, and tries again.
func TestSpareMarkLetsThePlacementLockGoWhileTheWorktreesAreBusy(t *testing.T) {
	f := newWorktreeFixture(t)
	rec := recordSpareGit(t)
	common := strings.TrimSpace(gitOut(t, f.folder, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	var busy func()
	spareBeforeMark = func() {
		var err error
		busy, err = workbenchgit.LockWorktrees(context.Background(), common) // another's `worktree add`
		require.NoError(t, err)
	}
	t.Cleanup(func() { spareBeforeMark = nil })
	sections := 0
	spareLocked = func(held bool) {
		rec.mu.Lock()
		rec.locked = held
		rec.mu.Unlock()
		if held {
			sections++
		} else if busy != nil {
			busy() // the other's add ends after the prep let the placement lock go
			busy = nil
		}
	}
	assert.Empty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
	assert.Equal(t, 2, sections, "the first try found the worktrees busy and let the placement lock go")
}

// A folder remove that made another folder home while the spare was built:
// the prep registers nothing for the old home and removes its build.
func TestSpareBuiltForAnOldHomeIsRemoved(t *testing.T) {
	f := newWorktreeFixture(t)
	other := t.TempDir()
	prev := folderLockWait
	folderLockWait = func() {
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, other, f.id)
		require.NoError(t, err)
	}
	t.Cleanup(func() { folderLockWait = prev })
	stderr := runSpare(t, f.idArg)
	assert.Contains(t, stderr, "home folder changed")
	assert.NotContains(t, f.joinedCalls(), "mcp add", "nothing is registered for a folder no longer home")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
}

// Only the Claude install failing: the spare is ready (the claim installs
// the files again), and the log line says so.
func TestSpareReadyWithAFailedInstallIsLoggedAsReady(t *testing.T) {
	f := newWorktreeFixture(t)
	prev := workbenchCommandRunner
	workbenchCommandRunner = func(_ context.Context, _, name string, _ ...string) ([]byte, error) {
		return []byte("boom"), fmt.Errorf("%s: %w", name, devpack.ErrCommandExit)
	}
	t.Cleanup(func() { workbenchCommandRunner = prev })
	assert.Contains(t, runSpare(t, f.idArg), "ready, but its install failed")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "workbench "+f.idArg+": the spare worktree is ready, but its install failed")
	assert.NotContains(t, string(b), "was not prepared")
}

// A claim working on the spare (unlocked, not yet moved) holds the
// placement lock; the prep reads whether the spare is one to install into
// again only under that lock, so it never adopts the claim's tree: it waits,
// then finds the spare gone and builds a new one.
func TestSparePrepNeverAdoptsASpareAClaimIsWorkingOn(t *testing.T) {
	f := newWorktreeFixture(t)
	require.Empty(t, runSpare(t, f.idArg))
	spare, _ := spareState(t, f.folder, f.id)
	claiming, err := fsutil.LockFile(context.Background(), sessionstart.PlacementLockPath(f.dbPath(t), f.id))
	require.NoError(t, err)
	gitOut(t, f.folder, "worktree", "unlock", spare) // the claim's first step
	waiting := make(chan struct{})
	var once sync.Once
	sparePlacementWaiting = func() { once.Do(func() { close(waiting) }) }
	t.Cleanup(func() { sparePlacementWaiting = nil })

	done := make(chan string, 1)
	go func() {
		_, stderr, _ := runWorkbench(t, "worktree", "spare", "--workbench", f.idArg)
		done <- stderr
	}()
	select {
	case <-waiting:
	case stderr := <-done:
		claiming()
		t.Fatalf("the prep ended without waiting for the placement lock: %s", stderr)
	}
	// The claim goes on: its checkout and move, then the session's own
	// files (here: none yet).
	claimed := filepath.Join(f.folder, ".claude", "worktrees", "s1")
	gitOut(t, spare, "checkout", "-q", "-b", "wt/s1")
	gitOut(t, f.folder, "worktree", "move", spare, claimed)
	require.NoError(t, os.RemoveAll(filepath.Join(claimed, ".claude", "skills")))
	claiming()
	stderr := <-done
	resetSetFlags(workbenchWorktreeCmd.Commands()...)
	assert.Empty(t, stderr)
	assert.NoDirExists(t, filepath.Join(claimed, ".claude", "skills"), "nothing installed into the claimed session's tree")
	assert.Contains(t, gitOut(t, f.folder, "worktree", "list", "--porcelain"), "worktree "+claimed+"\n")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state, "a new spare was built")
}

// A folder remove that makes another folder home right after the mark
// (it takes the folder lock, not the placement lock): the prep reads the
// home again under the folder lock and removes the spare it just marked.
func TestSpareMarkedForAnOldHomeIsRemovedAfterTheMark(t *testing.T) {
	f := newWorktreeFixture(t)
	other := t.TempDir()
	spareAfterMark = func() {
		_, state := spareState(t, f.folder, f.id)
		require.Equal(t, workbenchgit.SpareReady, state)
		_, database, err := openJiraCmdDB()
		require.NoError(t, err)
		defer database.Close()
		_, err = database.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, other, f.id)
		require.NoError(t, err)
	}
	t.Cleanup(func() { spareAfterMark = nil })
	assert.Contains(t, runSpare(t, f.idArg), "home folder changed")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state)
	assert.Empty(t, strings.TrimSpace(gitOut(t, f.folder, "branch", "--list", "wt/spare-"+f.idArg)))
}

// A start that claims the spare and asks for the next one while a prep
// holds the flock (its own prep exits on the flock): the holder sees the
// pending request once it lets the flock go and goes round again.
func TestSparePrepRunsAgainForAStartThatAskedWhileItBuilt(t *testing.T) {
	f := newWorktreeFixture(t)
	dbPath := f.dbPath(t)
	rec := recordSpareGit(t)
	rounds := 0
	spareRoundDone = func() {
		rounds++
		if rounds > 1 {
			return
		}
		res, ok := workbenchgit.ClaimSpare(context.Background(), workbenchgit.Options{Folder: f.folder}, f.id, "s1", nil)
		require.True(t, ok)
		require.True(t, res.Created, "%+v", res)
		spawned := false
		prev := workbenchSpareSpawn
		workbenchSpareSpawn = func(int64, string) error {
			spawned = true
			_, ok, err := fsutil.TryLockFile(spareLockPath(dbPath, f.id))
			require.NoError(t, err)
			assert.False(t, ok, "the start's own prep finds the flock held and exits")
			return nil
		}
		requestSpare(dbPath, f.id, "test")
		workbenchSpareSpawn = prev
		assert.True(t, spawned)
	}
	t.Cleanup(func() { spareRoundDone = nil })
	assert.Empty(t, runSpare(t, f.idArg))
	assert.Equal(t, 2, rounds)
	assert.Equal(t, 2, rec.count("worktree", "add"))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state, "a new spare for the next start")
	assert.NoFileExists(t, sparePendingPath(dbPath, f.id), "the request was taken")
}

// No start asking: one round. A spare the owner removes meanwhile is not
// rebuilt until a start asks (spec §8: the next start rebuilds it).
func TestSparePrepRunsOnceWithoutARequest(t *testing.T) {
	f := newWorktreeFixture(t)
	rounds := 0
	spareRoundDone = func() {
		rounds++
		path, state := spareState(t, f.folder, f.id)
		require.Equal(t, workbenchgit.SpareReady, state)
		gitOut(t, f.folder, "worktree", "unlock", path) // the owner's Clean Up
		gitOut(t, f.folder, "worktree", "remove", path)
	}
	t.Cleanup(func() { spareRoundDone = nil })
	assert.Empty(t, runSpare(t, f.idArg))
	assert.Equal(t, 1, rounds)
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state, "not rebuilt without a start asking")
}

// A round that fails still looks for a request: a start that asked during
// it gets another round, and the run reports that last round.
func TestSpareFailedRoundStillTakesAPendingRequest(t *testing.T) {
	f := newWorktreeFixture(t)
	dbPath := f.dbPath(t)
	useFakeCmdCodex(t)
	fakeStart := codexAppServerStart
	codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
		return nil, errors.New("app-server down")
	}
	rounds := 0
	spareRoundDone = func() {
		rounds++
		if rounds == 1 {
			codexAppServerStart = fakeStart // the next round's install succeeds
			requestSpare(dbPath, f.id, "test")
		}
	}
	t.Cleanup(func() { spareRoundDone = nil })
	assert.Empty(t, runSpare(t, f.idArg), "the last round succeeded")
	assert.Equal(t, 2, rounds)
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareReady, state)
}

// A request still pending at the round cap is handed to a fresh prep.
func TestSpareRequestPendingAtTheCapIsHandedOn(t *testing.T) {
	f := newWorktreeFixture(t)
	dbPath := f.dbPath(t)
	rounds := 0
	spareRoundDone = func() {
		rounds++
		touchPending(t, dbPath, f.id)
	}
	t.Cleanup(func() { spareRoundDone = nil })
	var handedOn []string
	prev := workbenchSpareSpawn
	workbenchSpareSpawn = func(id int64, workspace string) error {
		assert.Equal(t, f.id, id)
		assert.FileExists(t, sparePendingPath(dbPath, f.id), "the request is still there for it")
		unlock, ok, err := fsutil.TryLockFile(spareLockPath(dbPath, f.id))
		require.NoError(t, err)
		assert.True(t, ok, "the flock is free for it")
		if ok {
			unlock()
		}
		handedOn = append(handedOn, workspace)
		return errors.New("the hand-off did not start")
	}
	t.Cleanup(func() { workbenchSpareSpawn = prev })
	stderr := runSpare(t, f.idArg)
	assert.Equal(t, spareRounds, rounds)
	assert.Equal(t, []string{"test"}, handedOn)
	assert.Contains(t, stderr, "a request is still pending and the next prep could not be started: the hand-off did not start")
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "workbench "+f.idArg+": a spare worktree request is still pending and the next prep could not be started",
		"logged on its own line")
	assert.NotContains(t, string(b), "was not prepared", "the build itself succeeded: its outcome is kept")
}

// A run past its budget never takes a pending request: it hands it to a
// fresh prep, the request still there.
func TestSpareRunPastItsBudgetHandsTheRequestOn(t *testing.T) {
	f := newWorktreeFixture(t)
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	touchPending(t, cfg.DBPath(), f.id)
	handedOn := 0
	prev := workbenchSpareSpawn
	workbenchSpareSpawn = func(int64, string) error { handedOn++; return nil }
	t.Cleanup(func() { workbenchSpareSpawn = prev })
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the budget is spent
	outcome, handOff := prepareSpare(ctx, cfg, f.id)
	assert.ErrorIs(t, outcome, context.Canceled)
	assert.NoError(t, handOff)
	assert.Equal(t, 1, handedOn)
	assert.FileExists(t, sparePendingPath(cfg.DBPath(), f.id), "the request is still pending")
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareNone, state, "nothing was built")
}

// A round that finds the spare ready changes nothing: the run still reports
// the earlier round's "ready, but its install failed".
func TestSpareNoOpRoundKeepsTheEarlierOutcome(t *testing.T) {
	f := newWorktreeFixture(t)
	dbPath := f.dbPath(t)
	prevRunner := workbenchCommandRunner
	workbenchCommandRunner = func(_ context.Context, _, name string, _ ...string) ([]byte, error) {
		return []byte("boom"), fmt.Errorf("%s: %w", name, devpack.ErrCommandExit)
	}
	t.Cleanup(func() { workbenchCommandRunner = prevRunner })
	rounds := 0
	spareRoundDone = func() {
		rounds++
		if rounds == 1 {
			touchPending(t, dbPath, f.id) // a start asks; the spare is still ready
		}
	}
	t.Cleanup(func() { spareRoundDone = nil })
	stderr := runSpare(t, f.idArg)
	assert.Equal(t, 2, rounds)
	assert.Contains(t, stderr, "ready, but its install failed")
}

func touchPending(t *testing.T, dbPath string, id int64) {
	t.Helper()
	require.NoError(t, os.WriteFile(sparePendingPath(dbPath, id), nil, 0o600))
}

// The run logs its last round: a ready spare with a failed install in an
// earlier round is not what the log says when the last round failed.
func TestSpareLogReportsTheLastRound(t *testing.T) {
	f := newWorktreeFixture(t)
	dbPath := f.dbPath(t)
	prevRunner := workbenchCommandRunner
	workbenchCommandRunner = func(_ context.Context, _, name string, _ ...string) ([]byte, error) {
		return []byte("boom"), fmt.Errorf("%s: %w", name, devpack.ErrCommandExit)
	}
	t.Cleanup(func() { workbenchCommandRunner = prevRunner })
	useFakeCmdCodex(t)
	rounds := 0
	spareRoundDone = func() {
		rounds++
		if rounds > 1 {
			return
		}
		// Round 1: ready, its Claude install failed. A start claims it and
		// asks again; round 2's codex install fails.
		_, ok := workbenchgit.ClaimSpare(context.Background(), workbenchgit.Options{Folder: f.folder}, f.id, "s1", nil)
		require.True(t, ok)
		workbenchCommandRunner = prevRunner
		codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
			return nil, errors.New("app-server down")
		}
		touchPending(t, dbPath, f.id)
	}
	t.Cleanup(func() { spareRoundDone = nil })
	stderr := runSpare(t, f.idArg)
	assert.Equal(t, 2, rounds)
	assert.Contains(t, stderr, "not marked ready")
	assert.NotContains(t, stderr, "ready, but its install failed")
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "the spare worktree was not prepared")
	assert.NotContains(t, string(b), "is ready, but its install failed")
}

// A pending file that cannot be read is reported, not taken as "no
// request": a symlink loop at its path fails the stat with ELOOP, as root
// too.
func TestSpareUnreadableRequestIsReported(t *testing.T) {
	f := newWorktreeFixture(t)
	pending := sparePendingPath(f.dbPath(t), f.id)
	spareRoundDone = func() {
		require.NoError(t, os.Symlink(pending, pending))
	}
	t.Cleanup(func() {
		spareRoundDone = nil
		_ = os.Remove(pending)
	})
	stderr := runSpare(t, f.idArg)
	assert.Contains(t, stderr, "reading the spare request")
}

// A round that changed nothing but failed to read the request still
// reports that error (a no-op is never an error in a join).
func TestSpareNoOpRoundErrorIsReported(t *testing.T) {
	f := newWorktreeFixture(t)
	pending := sparePendingPath(f.dbPath(t), f.id)
	rounds := 0
	spareRoundDone = func() {
		rounds++
		if rounds == 1 {
			touchPending(t, f.dbPath(t), f.id) // round 2 finds the spare ready
			return
		}
		require.NoError(t, os.Symlink(pending, pending)) // and cannot read the request
	}
	t.Cleanup(func() {
		spareRoundDone = nil
		_ = os.Remove(pending)
	})
	stderr := runSpare(t, f.idArg)
	assert.Equal(t, 2, rounds)
	assert.Contains(t, stderr, "reading the spare request")
}

// killSparePopulate makes the prep's read-tree stop half-way, as a kill
// does: one tracked file written with its commit's bytes, git's index.lock
// left; extra runs in the spare before the kill.
func killSparePopulate(t *testing.T, f *worktreeFixture, extra func(spare string)) {
	t.Helper()
	spare := filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg)
	name := strings.SplitN(strings.TrimSpace(gitOut(t, f.folder, "ls-files")), "\n", 2)[0]
	content := gitOut(t, f.folder, "show", "HEAD:"+name)
	prev := spareGitRun
	t.Cleanup(func() { spareGitRun = prev })
	spareGitRun = func(ctx context.Context, dir string, stdin []byte, bin string, args ...string) ([]byte, int, error) {
		if slices.Contains(args, "read-tree") {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(spare, name)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(spare, name), []byte(content), 0o644))
			admin := strings.TrimSpace(gitOut(t, spare, "rev-parse", "--absolute-git-dir"))
			require.NoError(t, os.WriteFile(filepath.Join(admin, "index.lock"), nil, 0o600))
			if extra != nil {
				extra(spare)
			}
			return nil, -1, context.Canceled // killed
		}
		return workbenchcheck.ExecRunner(ctx, dir, stdin, bin, args...)
	}
	assert.NotEmpty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareBroken, state)
	spareGitRun = prev
}

// A prep killed half-way through writing the spare's files leaves a spare
// that reads as dirty; only the build wrote there, so the next prep removes
// it and builds a ready one.
func TestSparePopulateKilledHalfWayIsRemovedAndRebuilt(t *testing.T) {
	f := newWorktreeFixture(t)
	killSparePopulate(t, f, nil)
	assert.Empty(t, runSpare(t, f.idArg))
	path, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	assert.Empty(t, strings.TrimSpace(gitOut(t, path, "status", "--porcelain")))
}

// The same half-built spare holding a file the build did not write (the
// owner's, or an edit) is kept and reported, never force-removed.
func TestSparePopulateKilledWithTheOwnersFileIsKept(t *testing.T) {
	f := newWorktreeFixture(t)
	killSparePopulate(t, f, func(spare string) {
		require.NoError(t, os.WriteFile(filepath.Join(spare, "notes.txt"), []byte("mine\n"), 0o600))
	})
	assert.Contains(t, runSpare(t, f.idArg), "changes")
	path, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareBroken, state)
	assert.Equal(t, "mine\n", readFileString(t, filepath.Join(path, "notes.txt")))
}

// A tree at the spare's path that the prep did not make (no marker: here
// one made by hand on wt/spare-<id>, holding the owner's file) is never
// removed, rebuilt over or claimed: the prep reports it, in the log by class
// alone.
func TestSparePrepLeavesAForeignTreeAtTheSparePath(t *testing.T) {
	f := newWorktreeFixture(t)
	spare := filepath.Join(f.folder, ".claude", "worktrees", "spare-"+f.idArg)
	gitOut(t, f.folder, "worktree", "add", "-q", "-b", "wt/spare-"+f.idArg, spare)
	require.NoError(t, os.WriteFile(filepath.Join(spare, "notes.txt"), []byte("mine\n"), 0o600))
	assert.Contains(t, runSpare(t, f.idArg), "not Watchtower's spare")
	assert.Equal(t, "mine\n", readFileString(t, filepath.Join(spare, "notes.txt")))
	_, state := spareState(t, f.folder, f.id)
	assert.Equal(t, workbenchgit.SpareBroken, state)
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "(another worktree is at the spare's path)")
	assert.NotContains(t, string(b), spare, "no path in the log")
}

// The prep is in the background band only for work that holds no lock:
// never while it holds the placement lock, and never for a git call that
// takes the repository's worktree lock (the registration, a removal); the
// files are written there.
func TestSparePrepHoldsNoLockInTheBackgroundBand(t *testing.T) {
	f := newWorktreeFixture(t)
	rec := recordSpareGit(t)
	var mu sync.Mutex
	bg := false
	type call struct {
		args       []string
		bg, placed bool
	}
	var calls []call
	prevBG, prevRun := spareBackground, spareGitRun
	t.Cleanup(func() { spareBackground = prevBG })
	spareBackground = func(on bool) { mu.Lock(); bg = on; mu.Unlock() }
	spareGitRun = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		rec.mu.Lock()
		placed := rec.locked
		rec.mu.Unlock()
		mu.Lock()
		calls = append(calls, call{args: append([]string(nil), args...), bg: bg, placed: placed})
		mu.Unlock()
		return prevRun(ctx, dir, stdin, name, args...)
	}
	assert.Empty(t, runSpare(t, f.idArg))
	_, state := spareState(t, f.folder, f.id)
	require.Equal(t, workbenchgit.SpareReady, state)
	sawPopulate := false
	for _, c := range calls {
		sub := strings.Join(c.args[:min(2, len(c.args))], " ")
		if c.placed {
			assert.False(t, c.bg, "under the placement lock: %v", c.args)
		}
		switch {
		case sub == "worktree add" || sub == "worktree remove" || sub == "worktree lock":
			assert.False(t, c.bg, "under the worktree lock: %v", c.args)
		case slices.Contains(c.args, "read-tree"):
			sawPopulate = true
			assert.True(t, c.bg, "the files are written in the background band")
		}
	}
	assert.True(t, sawPopulate)
	mu.Lock()
	defer mu.Unlock()
	assert.False(t, bg, "back at its own priority at the end")
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// The start's request names the workbench and the failure's class, never a
// path (FILES-01): not the database's folder, not the binary's.
func TestSpareRequestLogsNoPath(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })
	prev := workbenchSpareSpawn
	t.Cleanup(func() { workbenchSpareSpawn = prev })
	workbenchSpareSpawn = func(int64, string) error {
		return fmt.Errorf("the spare worktree prep did not start: %w", &exec.Error{Name: "/opt/acme/bin/watchtower", Err: exec.ErrNotFound})
	}
	dir := filepath.Join(t.TempDir(), "missing")
	requestSpare(filepath.Join(dir, "watchtower.db"), 7, "")
	got := buf.String()
	assert.Contains(t, got, "workbench 7: the spare worktree request was not recorded (open: no such file or directory)")
	assert.Contains(t, got, "workbench 7: the spare worktree prep did not start (exec: executable file not found in $PATH)")
	assert.NotContains(t, got, dir)
	assert.NotContains(t, got, "/opt/acme")
}

// A home folder in a repository whose status git cannot read is reported
// and logged, not taken for a folder outside git.
func TestSpareStatusFailureIsLogged(t *testing.T) {
	f := newWorktreeFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.folder, ".git", "index"), []byte("not an index"), 0o600))
	assert.Contains(t, runSpare(t, f.idArg), "git status could not be read")
	cfg, database, err := openJiraCmdDB()
	require.NoError(t, err)
	require.NoError(t, database.Close())
	b, err := os.ReadFile(syncLogFilePath(cfg))
	require.NoError(t, err)
	assert.Contains(t, string(b), "was not prepared (the home folder's git status could not be read)")
	assert.NotContains(t, string(b), f.folder)
}
