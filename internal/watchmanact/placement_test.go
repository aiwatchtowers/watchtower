package watchmanact

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// --- where Watchman's own starts are placed (spec 2026-12-01-watchman-autofinish §1, §4) ---

// porcelain is a `git worktree list --porcelain` of the acme repository:
// the main checkout on main, task/export's worktree, a prunable worktree
// left on feature/x and feature/x's live one.
const porcelain = `worktree /tmp/acme
HEAD 1111111111111111111111111111111111111111
branch refs/heads/main

worktree /tmp/acme-export
HEAD 2222222222222222222222222222222222222222
branch refs/heads/task/export

worktree /tmp/acme-gone
HEAD 3333333333333333333333333333333333333333
branch refs/heads/feature/x
prunable gitdir file points to non-existent location

worktree /tmp/acme-x
HEAD 3333333333333333333333333333333333333333
branch refs/heads/feature/x
`

func TestWorktreeOfBranch(t *testing.T) {
	for _, c := range []struct{ branch, want string }{
		{"main", "/tmp/acme"},
		{"task/export", "/tmp/acme-export"},
		{"feature/x", "/tmp/acme-x"}, // the prunable one is skipped
		{"task", ""},                 // a prefix is not the branch
		{"nowhere", ""},
	} {
		assert.Equal(t, c.want, worktreeOfBranch(porcelain, c.branch), c.branch)
	}
	assert.Empty(t, worktreeOfBranch("worktree /repo\nbare\n", "main"))
	assert.Empty(t, worktreeOfBranch("", "main"))
}

// addFolder adds a workbench folder and returns its id.
func (e *twinEnv) addFolder(path string) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', ?)`, e.wb, path, filepath.Base(path))
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// A fix session starts in the checkout that has the PR's branch checked
// out, for the fixed session's workbench folder and of its agent kind.
func TestMerge_FixSessionStartsInTheBranchCheckout(t *testing.T) {
	e := newFixStartEnv(t)
	folder := e.addFolder("/tmp/acme-api")
	_, err := e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ?, kind = 'codex' WHERE id = ?`, folder, e.session)
	e.must(err)
	e.gh.worktrees = porcelain
	e.run()
	require.Len(t, e.places, 1)
	assert.Equal(t, StartPlace{WorkbenchID: e.wb, TargetID: e.target, Brief: conflictLine("main") + " " + fixSuffix("task/export"),
		Dir: "/tmp/acme-export", Agent: "codex", FolderID: folder}, e.places[0])
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// No checkout holds the branch: the fix session starts on the branch itself,
// in a worktree made for it (never a fresh branch), for the session's folder.
func TestMerge_FixSessionWithoutACheckoutStartsOnTheBranch(t *testing.T) {
	e := newFixStartEnv(t)
	e.gh.worktrees = "worktree /tmp/acme\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n"
	e.run()
	require.Len(t, e.places, 1)
	p := e.places[0]
	assert.Equal(t, "/tmp/acme/.claude/worktrees/br-task-export", p.Dir)
	assert.Equal(t, []string{"task/export"}, e.gh.madeFor())
	assert.Equal(t, 1, e.gh.called("git fetch origin +refs/heads/task/export:refs/remotes/origin/task/export"))
	assert.Equal(t, "claude", p.Agent)
	assert.Zero(t, p.FolderID, "the session's NULL folder is the home folder")
	assert.Contains(t, p.Brief, fixSuffix("task/export"))
}

// The worktree list cannot be read, or the branch's worktree cannot be made:
// no session starts anywhere else; the fix start is deferred, no attempt
// spent, and tried again once StartRetryAfter passed.
func TestMerge_FixSessionPlaceFailureDefers(t *testing.T) {
	for name, fail := range map[string]func(e *fixStartEnv){
		"worktree list fails": func(e *fixStartEnv) { e.gh.worktreesErr = errors.New("not a git repository") },
		"worktree not made":   func(e *fixStartEnv) { e.gh.makeErr = errors.New("already checked out") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			fail(e)
			e.run()
			assert.Empty(t, e.places)
			assert.Empty(t, e.briefs)
			it := e.full(e.itemID)
			assert.Equal(t, "queued", it.State, "deferred, not failed: %+v", it)
			assert.Zero(t, it.Attempts)
			require.NotNil(t, it.NotBefore)
			assert.Equal(t, e.now().Add(StartRetryAfter), *it.NotBefore)
			e.gh.worktreesErr, e.gh.makeErr = nil, nil
			e.advance(StartRetryAfter)
			e.run()
			require.Len(t, e.places, 1, "asked again once the retry time passed")
		})
	}
}

// With the fixed session's row gone, the fix is placed for the target's
// folder, of the default agent; an unknown agent kind is the default too.
func TestFixPlace_SessionGoneUsesTheTargetsFolder(t *testing.T) {
	e := newFixStartEnv(t)
	folder := e.addFolder("/tmp/acme-api")
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, folder, e.target)
	e.must(err)
	var r StartReq
	require.NoError(t, e.twin.fixAgent(db.WatchmanItem{SessionID: 999999, TargetID: e.target}, &r))
	assert.Equal(t, StartReq{FolderID: folder}, r)

	_, err = e.db.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, e.session)
	e.must(err)
	r = StartReq{}
	require.NoError(t, e.twin.fixAgent(db.WatchmanItem{SessionID: e.session, TargetID: e.target}, &r))
	assert.Equal(t, StartReq{}, r, "the session's NULL folder, an agent kind no start runs")
}

// A final item (ref target, no session) is fixed for the folder it was
// queued for, the one its place (Dir) comes from, not the target's current
// folder (#2568): pinned home → 0, pinned folder → that folder.
func TestFixPlace_FinalItemUsesItsPinnedFolder(t *testing.T) {
	e := newFixStartEnv(t)
	moved := e.addFolder("/tmp/acme-api")
	pinned := e.addFolder("/tmp/acme-web")
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, moved, e.target)
	e.must(err)
	for _, tc := range []struct {
		name         string
		pinned, want int64
	}{{"pinned home", 0, 0}, {"pinned folder", pinned, pinned}} {
		var r StartReq
		it := db.WatchmanItem{RefKind: "target", RefID: e.target, TargetID: e.target, WorkbenchFolderID: tc.pinned}
		require.NoError(t, e.twin.fixAgent(it, &r), tc.name)
		assert.Equal(t, tc.want, r.FolderID, tc.name)
	}
}

// The drive's next session is started for its leaf's workbench folder, or for
// the armed target's when the leaf names none.
func TestDrive_NextSessionStartsInTheTargetsFolder(t *testing.T) {
	e := newDriveEnv(t)
	folder, own := e.addFolder("/tmp/acme-api"), e.addFolder("/tmp/acme-web")
	e.exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, folder, e.target)
	first, second := e.leaf("first", "todo"), e.leaf("second", "todo")
	e.exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, own, second)
	e.drive()
	e.drive()
	e.wantLeafStarts(first, second)
	assert.Equal(t, []StartPlace{
		{WorkbenchID: e.wb, TargetID: first, Brief: e.leafStart(first).brief, FolderID: folder},
		{WorkbenchID: e.wb, TargetID: second, Brief: e.leafStart(second).brief, FolderID: own},
	}, e.places)
}

// The umbrella session never starts in a checkout another session works in:
// it waits, with nothing claimed, and starts at a later look.
func TestDrive_UmbrellaSessionWaitsForItsCheckout(t *testing.T) {
	e := newDriveEnv(t)
	e.gh.worktrees = porcelain
	e.umbrella()
	e.leaf("only", "done")
	other := e.newSession(0)
	e.exec(`UPDATE terminal_sessions SET folder_path = '/tmp/acme-x' WHERE id = ?`, other)
	for range 2 {
		e.drive()
		e.advance(driveLookEvery)
	}
	e.wantStarts()
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-startWindow))
	e.must(err)
	assert.Zero(t, n, "nothing is claimed while it waits")
	e.finishSession(other)
	e.drive()
	e.wantStarts(umbrellaBrief(e.target, "feature/x", "main"))
}

// The umbrella session starts on the umbrella branch, for the target's
// folder: in the checkout that has it, else in a worktree made for it; the
// brief names the branch.
func TestDrive_UmbrellaSessionStartsOnTheUmbrella(t *testing.T) {
	for name, c := range map[string]struct {
		worktrees, dir string
		made           []string
	}{
		"checkout holds the umbrella": {porcelain, "/tmp/acme-x", nil},
		"no checkout holds it":        {"", "/tmp/acme-api/.claude/worktrees/br-feature-x", []string{"feature/x"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDriveEnv(t)
			folder := e.addFolder("/tmp/acme-api")
			_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, folder, e.target)
			e.must(err)
			e.gh.worktrees = c.worktrees
			e.umbrella()
			e.leaf("only", "done")
			e.drive()
			brief := umbrellaBrief(e.target, "feature/x", "main")
			assert.Contains(t, brief, "You are on its branch feature/x")
			e.wantStarts(brief)
			require.Len(t, e.places, 1)
			assert.Equal(t, StartPlace{WorkbenchID: e.wb, TargetID: e.target, Brief: brief, Dir: c.dir, FolderID: folder}, e.places[0])
			assert.Equal(t, c.made, e.gh.madeFor())
		})
	}
}

// With the worktree list unreadable (or the umbrella's worktree not made),
// the umbrella session is not started on a fresh branch: nothing starts and
// no start is claimed; the next look tries again.
func TestDrive_UmbrellaPlaceFailureDefersTheStart(t *testing.T) {
	e := newDriveEnv(t)
	e.gh.worktreesErr = errors.New("not a git repository")
	e.umbrella()
	e.leaf("only", "done")
	e.drive()
	e.wantStarts()
	n, err := e.db.CountWatchmanStarts(e.target, e.now().Add(-startWindow))
	e.must(err)
	assert.Zero(t, n, "no start claimed, so nothing counts against the cap")

	e.gh.worktreesErr = nil
	e.gh.makeErr = errors.New("already checked out")
	e.advance(driveLookEvery)
	e.drive()
	e.wantStarts()

	e.gh.makeErr = nil
	e.advance(driveLookEvery)
	e.drive()
	e.wantStarts(umbrellaBrief(e.target, "feature/x", "main"))
}
