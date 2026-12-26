package sessionstart

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/workbenchgit"
)

// spareWorld is a world whose starts record their git argv, the
// integration each worktree got (Integrate for a made one, InstallFiles for
// a claimed spare) and every PrepareSpare call with the number of runs the
// host listed at that moment.
type spareWorld struct {
	*world
	rec *recorder

	mu        sync.Mutex
	files     []string
	prepared  []int64
	listedAt  []int
	failMoves bool
}

func newSpareWorld(t *testing.T) *spareWorld {
	t.Helper()
	sw := &spareWorld{world: newWorld(t), rec: &recorder{}}
	return sw
}

func (sw *spareWorld) deps() Deps {
	d := sw.world.deps()
	d.gitRun = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		sw.mu.Lock()
		fail := sw.failMoves
		sw.mu.Unlock()
		if fail && len(args) > 1 && args[0] == "worktree" && args[1] == "move" {
			sw.rec.mu.Lock()
			sw.rec.calls = append(sw.rec.calls, append([]string(nil), args...))
			sw.rec.mu.Unlock()
			return []byte("fatal: the move failed\n"), 128, errors.New("exit status 128")
		}
		return sw.rec.run(ctx, dir, stdin, name, args...)
	}
	d.InstallFiles = func(_ context.Context, _ int64, folder string, _ agentkind.Kind) error {
		sw.mu.Lock()
		defer sw.mu.Unlock()
		sw.files = append(sw.files, folder)
		return nil
	}
	d.PrepareSpare = func(wb int64) {
		listed := 0
		for _, info := range sw.list() {
			if !info.Exited && info.Scope == sessionhost.Scope(sw.dbPath) {
				listed++
			}
		}
		sw.mu.Lock()
		defer sw.mu.Unlock()
		sw.prepared = append(sw.prepared, wb)
		sw.listedAt = append(sw.listedAt, listed)
	}
	return d
}

// markSpareReady marks the spare ready the way the prep does: the full-tree
// check, then the lock at that HEAD.
func markSpareReady(ctx context.Context, o workbenchgit.Options, workbenchID int64) error {
	head, err := workbenchgit.SpareCleanHead(ctx, o, workbenchID)
	if err != nil {
		return err
	}
	return workbenchgit.LockSpareAt(ctx, o, workbenchID, head)
}

// readySpare builds and marks the workbench's spare in its folder, as the
// prep command does.
func (sw *spareWorld) readySpare() string {
	sw.t.Helper()
	ctx := context.Background()
	o := workbenchgit.Options{Folder: sw.folder}
	res, err := workbenchgit.BuildSpare(ctx, o, sw.wb, nil)
	require.NoError(sw.t, err)
	require.NoError(sw.t, markSpareReady(ctx, o, sw.wb))
	_, state, err := workbenchgit.FindSpare(ctx, o, sw.wb)
	require.NoError(sw.t, err)
	require.Equal(sw.t, workbenchgit.SpareReady, state)
	return res.Path
}

// firstInFolder starts a session in the folder, so the next start needs a
// worktree, and forgets what it recorded.
func (sw *spareWorld) firstInFolder() int64 {
	sw.t.Helper()
	first, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "first"})
	require.NoError(sw.t, err)
	sw.launched(first.SessionID)
	sw.rec.mu.Lock()
	sw.rec.calls = nil
	sw.rec.mu.Unlock()
	sw.mu.Lock()
	sw.prepared, sw.listedAt, sw.files = nil, nil, nil
	sw.mu.Unlock()
	sw.world.mu.Lock()
	sw.integrated = nil
	sw.world.mu.Unlock()
	return first.SessionID
}

// count is how many recorded git calls start with sub.
func (r *recorder) count(sub ...string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if len(c) >= len(sub) && slices.Equal(c[:len(sub)], sub) {
			n++
		}
	}
	return n
}

func (sw *spareWorld) notice(id int64) string {
	sw.t.Helper()
	var n string
	require.NoError(sw.t, sw.db.QueryRow(`SELECT COALESCE(start_notice, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&n))
	return n
}

// SPARE01: a start that needs a worktree with a ready spare runs no
// checkout of the tree (`worktree add`), no claude and no codex before the
// agent's own launch: the spare is claimed, InstallFiles (files only) puts
// the integration in, Integrate (with its `claude mcp add`) is never called,
// and the next spare is asked for once the run is listed.
func TestSPARE01_StartWithReadySpareRunsNoCheckoutAndNoClaude(t *testing.T) {
	sw := newSpareWorld(t)
	sw.readySpare()
	sw.firstInFolder()

	res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "second"})
	require.NoError(t, err)
	sw.launched(res.SessionID)

	assert.Zero(t, sw.rec.count("worktree", "add"), "no checkout of the whole tree on the click path")
	assert.Equal(t, 1, sw.rec.count("worktree", "move"), "the spare is claimed")
	// Every process the placement runs is git through the recorder; a
	// claude or codex process could only come from Integrate (whose install
	// runs `claude mcp add` and codex's app-server), which a claim never
	// calls, or from the backstop's Reinstall, which this start never needs.

	r := sw.row(res.SessionID)
	assert.Equal(t, "wt/session-2", r.branch)
	want := filepath.Join(realPath(t, sw.folder), ".claude", "worktrees", "session-2")
	assert.Equal(t, want, realPath(t, r.folder))
	assert.Empty(t, sw.integrated, "Integrate (and its claude mcp add) is not called for a claimed spare")
	assert.Equal(t, []string{r.folder}, sw.files, "InstallFiles once, in the claimed worktree")
	assert.Equal(t, []int64{sw.wb}, sw.prepared, "the next spare is asked for once")
	assert.Equal(t, []int{2}, sw.listedAt, "after the run is listed")
	assert.Equal(t, want, sw.stubFile("cwd", res.SessionID), "the agent runs in the claimed worktree")

	_, state, err := workbenchgit.FindSpare(context.Background(), workbenchgit.Options{Folder: sw.folder}, sw.wb)
	require.NoError(t, err)
	assert.Equal(t, workbenchgit.SpareNone, state, "the spare was used up")
}

// SPARE03: without a ready spare a worktree start makes one as it always
// did, with Integrate, and asks for a spare after the launch.
func TestSPARE03_NoReadySpareCreatesAsToday(t *testing.T) {
	sw := newSpareWorld(t)
	sw.firstInFolder()

	res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "second"})
	require.NoError(t, err)
	sw.launched(res.SessionID)

	assert.Equal(t, 1, sw.rec.count("worktree", "add"))
	r := sw.row(res.SessionID)
	assert.Equal(t, "wt/session-2", r.branch)
	assert.Equal(t, []string{r.folder}, sw.integrated)
	assert.Empty(t, sw.files)
	assert.Equal(t, []int64{sw.wb}, sw.prepared)
}

// A start in the home folder of a git workbench asks for a spare too (the
// next start that needs a worktree then finds it); one in a folder outside
// git, or in another bench folder, does not.
func TestSpareAskedForAfterAFolderStartOfAGitWorkbenchOnly(t *testing.T) {
	sw := newSpareWorld(t)
	res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "first"})
	require.NoError(t, err)
	sw.launched(res.SessionID)
	assert.Equal(t, []int64{sw.wb}, sw.prepared)

	plain, err := sw.db.CreateWorkbench("plain", t.TempDir())
	require.NoError(t, err)
	res, err = Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: plain, Brief: "x"})
	require.NoError(t, err)
	sw.launched(res.SessionID)
	assert.Equal(t, []int64{sw.wb}, sw.prepared, "no spare for a folder outside git")

	// Another bench folder's start asks for nothing: the spare is the home
	// folder's.
	hub := sw.addFolder(true)
	res, err = Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, FolderID: hub.ID, Brief: "hub"})
	require.NoError(t, err)
	sw.launched(res.SessionID)
	assert.Equal(t, []int64{sw.wb}, sw.prepared, "no spare for a start in another bench folder")

	// A launch that fails asks for nothing.
	d := sw.deps()
	d.Shell = filepath.Join(sw.stub, "no-such-shell")
	_, err = Start(context.Background(), d, handlers.StartRequest{Workbench: sw.wb, Brief: "y", Place: "folder"})
	require.Error(t, err)
	assert.Equal(t, []int64{sw.wb}, sw.prepared)
}

// Round 4, item 9: a worktree start whose launch loses the row to another
// launcher (the host refuses it row_running) was placed all the same: it
// used the spare up, so it asks for the next one.
func TestAPlacedStartThatLosesTheRowAsksForASpare(t *testing.T) {
	sw := newSpareWorld(t)
	sw.readySpare()
	sw.firstInFolder()
	beforeLaunch = func(sid int64) {
		_, err := sw.client().Launch(context.Background(), sessionhost.LaunchReq{
			Row: sid, Run: "desktop-run", Executable: "/bin/sh", Args: []string{"-c", "exec cat"},
			Cwd: sw.folder, Cols: 80, Rows: 24, Scope: sessionhost.Scope(sw.dbPath),
		})
		assert.NoError(t, err)
	}
	t.Cleanup(func() { beforeLaunch = nil })

	_, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "second"})
	require.ErrorIs(t, err, ErrAlreadyLaunched)
	assert.Equal(t, 1, sw.rec.count("worktree", "move"), "the spare was claimed")
	sw.mu.Lock()
	defer sw.mu.Unlock()
	assert.Equal(t, []int64{sw.wb}, sw.prepared, "the next spare is asked for")
}

// SPARE13 (workbenchgit's, at the start): a claim whose move fails is reported as a failed create: the
// session starts in the folder with "Started in the folder: …", its row
// holds no wt/ branch, and the spare stays unlocked (broken) for the next
// prep's repair (ruling R5) — no worktree is made instead.
func TestSPARE13_ClaimErrorStartsInTheFolder(t *testing.T) {
	sw := newSpareWorld(t)
	sparePath := sw.readySpare()
	sw.firstInFolder()
	sw.mu.Lock()
	sw.failMoves = true
	sw.mu.Unlock()

	res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "second"})
	require.NoError(t, err)
	sw.launched(res.SessionID)

	r := sw.row(res.SessionID)
	assert.Equal(t, sw.folder, r.folder)
	assert.Empty(t, r.branch, "the row holds no wt/ branch")
	assert.True(t, strings.HasPrefix(sw.notice(res.SessionID), "Started in the folder: "), sw.notice(res.SessionID))
	assert.Zero(t, sw.rec.count("worktree", "add"), "a failed move is the start's failure, not a fallback create")
	assert.Empty(t, sw.files)
	assert.Empty(t, sw.integrated)

	path, state, err := workbenchgit.FindSpare(context.Background(), workbenchgit.Options{Folder: sw.folder}, sw.wb)
	require.NoError(t, err)
	assert.Equal(t, sparePath, path)
	assert.Equal(t, workbenchgit.SpareBroken, state, "left unlocked for the next prep's repair")
}

// SPARE10: two starts at once on one workbench with one ready spare: both
// wait on the placement lock file (held here, as another process's start
// would hold it) before either claims or makes anything; once it is free,
// exactly one claims the spare and the other makes its worktree as today.
func TestSPARE10_TwoStartsOneClaim(t *testing.T) {
	sw := newSpareWorld(t)
	sw.readySpare()
	sw.firstInFolder()

	lockPath := PlacementLockPath(sw.dbPath, sw.wb)
	other, err := fsutil.LockFile(context.Background(), lockPath)
	require.NoError(t, err)
	released := false
	release := func() {
		if !released {
			released = true
			other()
		}
	}
	t.Cleanup(release)
	waiting := make(chan string, 2)
	stubPlacementLock(t, func(ctx context.Context, path string) (func(), error) {
		waiting <- path
		return fsutil.LockFile(ctx, path)
	})

	var wg sync.WaitGroup
	ids := make([]int64, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "go"})
			ids[i], errs[i] = res.SessionID, err
		}()
	}
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	for range 2 { // both wait on the lock file — or a regression ends them without waiting
		select {
		case path := <-waiting:
			assert.Equal(t, lockPath, path)
		case <-finished:
			t.Fatal("the starts ended without waiting on the placement lock file")
		}
	}
	assert.Zero(t, sw.rec.count("worktree", "move"), "nothing is claimed while another holds the placement lock")
	assert.Zero(t, sw.rec.count("worktree", "add"))
	release()
	<-finished
	for i := range 2 {
		require.NoError(t, errs[i])
		sw.launched(ids[i])
	}
	assert.Len(t, sw.files, 1, "one start claimed the spare")
	assert.Len(t, sw.integrated, 1, "the other made its own worktree")
	assert.Equal(t, 1, sw.rec.count("worktree", "add"))
	assert.Equal(t, 1, sw.rec.count("worktree", "move"))
	a, b := sw.row(ids[0]), sw.row(ids[1])
	assert.NotEqual(t, a.branch, b.branch)
	assert.NotEqual(t, a.folder, b.folder)
	assert.Equal(t, []int64{sw.wb, sw.wb}, sw.prepared)
}

// Prepare claims only for a workbench id and the workbench folder itself:
// 0 (a start in another bench folder) makes a worktree even with a ready
// spare there.
func TestPrepareClaimsOnlyForTheWorkbenchFolder(t *testing.T) {
	dir := newRepo(t, true)
	ctx := context.Background()
	o := workbenchgit.Options{Folder: dir}
	_, err := workbenchgit.BuildSpare(ctx, o, 7, nil)
	require.NoError(t, err)
	require.NoError(t, markSpareReady(ctx, o, 7))

	rec := &recorder{}
	ro := workbenchgit.Options{Folder: dir, Run: rec.run}
	made := Prepare(ctx, ro, Placement{Worktree: true}, "a", "", noneHeld, 0)
	require.NotNil(t, made.Worktree, made.Notice)
	assert.False(t, made.Claimed)
	assert.Equal(t, 1, rec.count("worktree", "add"))

	claimed := Prepare(ctx, ro, Placement{Worktree: true}, "b", "", noneHeld, 7)
	require.NotNil(t, claimed.Worktree, claimed.Notice)
	assert.True(t, claimed.Claimed)
	assert.Equal(t, "wt/b", claimed.Worktree.Branch)
	assert.Equal(t, claimed.Worktree.Cwd, claimed.Dir)
	assert.FileExists(t, filepath.Join(claimed.Dir, ".env"), ".worktreeinclude paths are in the claimed worktree")
	assert.Equal(t, 1, rec.count("worktree", "add"), "the claim made no worktree")
}

// A start queued on the placement lock while a workbench delete holds it
// finds its row gone once it gets the lock: it makes no worktree and claims
// no spare (nothing would clean them up, PROJ-02) and ends as "deleted
// before it started".
func TestStartWhoseRowWentWhileItWaitedMakesNoWorktree(t *testing.T) {
	sw := newSpareWorld(t)
	sw.readySpare()
	sw.firstInFolder()

	lockPath := PlacementLockPath(sw.dbPath, sw.wb)
	deleting, err := fsutil.LockFile(context.Background(), lockPath)
	require.NoError(t, err)
	waiting := make(chan struct{}, 1)
	stubPlacementLock(t, func(ctx context.Context, path string) (func(), error) {
		waiting <- struct{}{}
		return fsutil.LockFile(ctx, path)
	})
	type result struct {
		res handlers.StartResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := Start(context.Background(), sw.deps(), handlers.StartRequest{Workbench: sw.wb, Brief: "late"})
		done <- result{res, err}
	}()
	select {
	case <-waiting:
	case r := <-done:
		deleting()
		t.Fatalf("the start ended without waiting on the placement lock: %+v", r)
	}
	_, err = sw.db.Exec(`DELETE FROM terminal_sessions WHERE id = (SELECT MAX(id) FROM terminal_sessions)`)
	require.NoError(t, err)
	deleting()
	r := <-done
	require.Error(t, r.err)
	assert.Contains(t, r.err.Error(), "was deleted before it started")
	assert.Zero(t, sw.rec.count("worktree", "add"), "no worktree made")
	assert.Zero(t, sw.rec.count("worktree", "move"), "no spare claimed")
	assert.Empty(t, sw.files)
	assert.Empty(t, sw.integrated)
	_, state, err := workbenchgit.FindSpare(context.Background(), workbenchgit.Options{Folder: sw.folder}, sw.wb)
	require.NoError(t, err)
	assert.Equal(t, workbenchgit.SpareReady, state, "the spare is still there for the next start")
}
