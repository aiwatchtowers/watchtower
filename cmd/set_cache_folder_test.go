package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/tools"
)

// P13 (spec 2026-12-13-worktree-cleanup-settings §4.4): set_cache_folder,
// wired with the engine's rules as buildToolRegistry wires it, refuses with
// the very text the engine gives the CLI and the screen, and refuses the
// agent's removes with the engine's two texts.
func TestSetCacheFolder_RefusalTextMatchesTheCLI(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	repo, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	gitIn(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".derived/\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "src", "gen"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "src", "gen", "a.go"), []byte("package gen\n"), 0o600))
	gitIn(t, repo, "add", ".gitignore", "src/gen/a.go")
	wb, err := d.CreateWorkbench("acme", repo)
	require.NoError(t, err)

	reg := tools.New(d)
	require.NoError(t, reg.Register(tools.NewSetCacheFolder(cacheFolderRules(sessioncleanup.SystemGit{}))))
	call := func(wbID int64, action, path string) (tools.Receipt, error) {
		return reg.Propose(ctx, tools.SetCacheFolderTool,
			json.RawMessage(fmt.Sprintf(`{"action":%q,"path":%q,"reason":"r"}`, action, path)),
			tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: wbID, DirectApply: true})
	}
	refusal := func(t *testing.T, err error) string {
		t.Helper()
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr)
		return verr.Msg
	}

	for _, p := range []string{"src/gen", ".not-ignored", "node_modules", "/abs/.cache", ".claude/x", "a/../../b"} {
		engine := sessioncleanup.CheckCacheFolderAdd(ctx, sessioncleanup.SystemGit{}, []string{repo}, p)
		require.NotNil(t, engine, p)
		_, err := call(wb, "add", p)
		assert.Equal(t, engine.Message, refusal(t, err), p)
	}
	_, err = call(wb, "add", "src/gen")
	assert.Equal(t, "git tracks files in src/gen. Only folders git ignores can be caches.", refusal(t, err),
		"spec §8.1, placeholder without backticks")

	// A workbench with no git folder.
	plain, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	plainWB, err := d.CreateWorkbench("plain", plain)
	require.NoError(t, err)
	_, err = call(plainWB, "add", ".cache")
	assert.Equal(t, sessioncleanup.CheckCacheFolderAdd(ctx, sessioncleanup.SystemGit{}, []string{plain}, ".cache").Message,
		refusal(t, err))

	// The two remove refusals.
	_, err = call(wb, "remove", "node_modules")
	assert.Equal(t, sessioncleanup.DetectedRemoveRefusal, refusal(t, err))
	_, _, err = d.AddCacheFolder(ctx, wb, db.CacheFolderRow{Path: ".derived", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	_, err = call(wb, "remove", ".derived")
	assert.Equal(t, sessioncleanup.OwnerRowRemoveRefusal(".derived"), refusal(t, err))
	assert.Equal(t, ".derived was added by the owner; only the owner removes it, in Project setup", refusal(t, err))

	// Nothing above wrote a row but the owner's.
	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, db.CacheAddedByOwner, s.Rows[0].AddedBy)

	// And an ignored, untracked folder goes in as the agent's.
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".derived/\n.derived-mobile/\n"), 0o600))
	rc, err := call(wb, "add", ".derived-mobile")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	assert.Equal(t, "agent", out["added_by"])
	assert.Equal(t, false, out["existing"])
}

// setCacheFolderRig is a git workbench with set_cache_folder wired to the
// engine's rules as buildToolRegistry wires them.
func setCacheFolderRig(t *testing.T) (d *db.DB, wb int64, call func(action, path string) (tools.Receipt, error)) {
	t.Helper()
	d = db.OpenTestDB(t)
	repo, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	gitIn(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*cach*\nNode_Modules/\n"), 0o600))
	wb, err = d.CreateWorkbench("acme", repo)
	require.NoError(t, err)
	reg := tools.New(d)
	require.NoError(t, reg.Register(tools.NewSetCacheFolder(cacheFolderRules(sessioncleanup.SystemGit{}))))
	return d, wb, func(action, path string) (tools.Receipt, error) {
		return reg.Propose(context.Background(), tools.SetCacheFolderTool,
			json.RawMessage(fmt.Sprintf(`{"action":%q,"path":%q,"reason":"r"}`, action, path)),
			tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: wb, DirectApply: true})
	}
}

// Fix round 1, F1: a kind in another ASCII case is the kind. An agent's
// "Node_Modules" add while node_modules is on is refused and writes no row,
// so the owner's later switch-off is not shadowed by a NOCASE agent row.
func TestSetCacheFolder_KindInOtherCaseIsTheKind(t *testing.T) {
	ctx := context.Background()
	d, wb, call := setCacheFolderRig(t)
	for p, want := range map[string]string{
		"Node_Modules":    "Node_Modules is already a detected cache folder.",
		"./NODE_MODULES/": "NODE_MODULES is already a detected cache folder.",
	} {
		_, err := call("add", p)
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, p)
		assert.Equal(t, want, verr.Msg, p)
		_, err = call("remove", p)
		require.ErrorAs(t, err, &verr, p)
		assert.Equal(t, sessioncleanup.DetectedRemoveRefusal, verr.Msg, p)
	}
	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Empty(t, s.Rows)

	// The owner's switch-off then lands as an off row.
	require.NoError(t, d.SetCacheKindOff(ctx, wb, "node_modules", true))
	s, err = d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, db.CacheFolderOff, s.Rows[0].State)
}

// Fix round 1, F3: the owner-row check folds case as the delete's NOCASE
// column does, ASCII only. ".CACHÉ" is not the owner's ".caché", so the
// agent removes its own row and the owner's stays.
func TestSetCacheFolder_OwnerRowCheckFoldsASCIIOnly(t *testing.T) {
	ctx := context.Background()
	d, wb, call := setCacheFolderRig(t)
	_, _, err := d.AddCacheFolder(ctx, wb, db.CacheFolderRow{Path: ".caché", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	_, _, err = d.AddCacheFolder(ctx, wb, db.CacheFolderRow{Path: ".CACHÉ", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByAgent})
	require.NoError(t, err)

	rc, err := call("remove", ".CACHÉ")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	assert.Equal(t, map[string]any{"removed": true}, rc.Result)

	// An ASCII case variant of the owner's row is the owner's row.
	_, err = call("remove", ".CACHé")
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, sessioncleanup.OwnerRowRemoveRefusal(".caché"), verr.Msg)

	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, ".caché", s.Rows[0].Path)
	assert.Equal(t, db.CacheAddedByOwner, s.Rows[0].AddedBy)
}
