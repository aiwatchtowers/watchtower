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
