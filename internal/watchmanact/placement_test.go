package watchmanact

import (
	"context"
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
		VALUES (?, ?, 1, 'owner', 'acme-api')`, e.wb, path)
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

// No checkout holds the branch (or the list cannot be read): the fix
// session gets a worktree of its own in the session's folder; the brief
// names the branch.
func TestMerge_FixSessionWithoutACheckoutStartsInTheFolder(t *testing.T) {
	e := newFixStartEnv(t)
	e.gh.worktrees = "worktree /tmp/acme\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n"
	e.run()
	require.Len(t, e.places, 1)
	p := e.places[0]
	assert.Empty(t, p.Dir)
	assert.Equal(t, "claude", p.Agent)
	assert.Zero(t, p.FolderID, "the session's NULL folder is the home folder")
	assert.Contains(t, p.Brief, fixSuffix("task/export"))
}

// With the fixed session's row gone, the fix is placed for the target's
// folder, of the default agent; an unknown agent kind is the default too.
func TestFixPlace_SessionGoneUsesTheTargetsFolder(t *testing.T) {
	e := newFixStartEnv(t)
	folder := e.addFolder("/tmp/acme-api")
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, folder, e.target)
	e.must(err)
	p := mergePlace{dir: "/tmp/acme", branch: "task/export"}
	var r StartReq
	require.NoError(t, e.twin.fixPlace(context.Background(), db.WatchmanItem{SessionID: 999999, TargetID: e.target}, p, &r))
	assert.Equal(t, StartReq{FolderID: folder}, r)

	_, err = e.db.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, e.session)
	e.must(err)
	r = StartReq{}
	require.NoError(t, e.twin.fixPlace(context.Background(), db.WatchmanItem{SessionID: e.session, TargetID: e.target}, p, &r))
	assert.Equal(t, StartReq{}, r, "the session's NULL folder, an agent kind no start runs")
}

// The drive's next session is started for the target's workbench folder.
func TestDrive_NextSessionStartsInTheTargetsFolder(t *testing.T) {
	e := newDriveEnv(t)
	folder := e.addFolder("/tmp/acme-api")
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, folder, e.target)
	e.must(err)
	e.leaf("first", "todo")
	e.drive()
	e.wantStarts(e.group())
	require.Len(t, e.places, 1)
	assert.Equal(t, StartPlace{WorkbenchID: e.wb, TargetID: e.target, Brief: e.group(), FolderID: folder}, e.places[0])
}

// The umbrella session starts in the umbrella's checkout, for the target's
// folder; with no checkout of the umbrella, in a worktree of that folder.
func TestDrive_UmbrellaSessionStartsOnTheUmbrella(t *testing.T) {
	for name, c := range map[string]struct{ worktrees, dir string }{
		"checkout holds the umbrella": {porcelain, "/tmp/acme-x"},
		"no checkout holds it":        {"", ""},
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
			e.wantStarts(umbrellaBrief(e.target, "main"))
			require.Len(t, e.places, 1)
			assert.Equal(t, StartPlace{WorkbenchID: e.wb, TargetID: e.target, Brief: umbrellaBrief(e.target, "main"),
				Dir: c.dir, FolderID: folder}, e.places[0])
		})
	}
}
