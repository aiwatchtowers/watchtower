package cmd

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/ownerconfirm"
)

// queuedRecipe confirms a recipe in a folder that is not a git repository,
// so a push sets it aside. It returns the recipe's path.
func queuedRecipe(t *testing.T, d *db.DB) string {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	path := filepath.Join(folder, ".watchtower", "automations", "digest.md")
	id, err := d.UpsertAutomationIndex(db.Automation{Slug: "digest", Scope: "workbench", ProjectID: wb, Path: path,
		Name: "digest", TriggerKind: "manual", RecipeText: "text", ContentHash: "c", ApprovalHash: "h"})
	require.NoError(t, err)
	require.NoError(t, d.ConfirmAutomation(id, db.AutomationSeen{ApprovalHash: "h", ContentHash: "c", SavedHere: true}, db.NoPushBase, time.Now()))
	return path
}

func pushRow(t *testing.T, d *db.DB, path string) db.AutomationPush {
	t.Helper()
	p, err := d.GetAutomationPush(path)
	require.NoError(t, err)
	return *p
}

func TestAgent07_AutomationsPushRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			c := newAutoCLI(t)
			path := queuedRecipe(t, c.d)
			asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
			before := pushRow(t, c.d, path)
			t.Setenv(marker, "1")
			for _, args := range [][]string{
				{"push"}, {"push", "--retry-now", "--json"}, {"push", "--path", path},
				{"push", "--notified", path, "--generation", "1"},
			} {
				_, err := runAutomations(t, args...)
				require.ErrorContains(t, err, marker, "%v", args)
			}
			assert.Empty(t, *asked)
			assert.Equal(t, before, pushRow(t, c.d, path))
		})
	}
}

func TestAutomationsPush_NeedsTheOwner(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	before := pushRow(t, c.d, path)
	withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Denied}, nil)
	_, err := runAutomations(t, "push")
	require.Error(t, err)
	_, err = runAutomations(t, "push", "--notified", path, "--generation", "1")
	require.Error(t, err)
	assert.Equal(t, before, pushRow(t, c.d, path))
}

func TestAutomationsPush_ReportsEachRow(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	got := runAutomationsJSON(t, "push")
	assert.Equal(t, false, got["busy"])
	require.Len(t, got["results"], 1)
	row := got["results"].([]any)[0].(map[string]any)
	assert.Equal(t, path, row["path"])
	assert.Equal(t, "idle", row["state"])
	assert.Equal(t, db.PushIdle, pushRow(t, c.d, path).State)

	out, err := runAutomations(t, "push")
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing to push")
}

// The command also brings the folder into step with what it pushed.
func TestAutomationsPush_FolderFollows(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	folder := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	origin := filepath.Join(t.TempDir(), "origin.git")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", folder}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Acme")
	git("config", "user.email", "acme@example.com")
	git("commit", "-q", "--allow-empty", "-m", "one")
	git("init", "-q", "--bare", "-b", "main", origin)
	git("remote", "add", "origin", origin)
	git("push", "-q", "origin", "main")

	_, err := runAutomations(t, "push")
	require.NoError(t, err)
	row := pushRow(t, c.d, path)
	assert.Equal(t, db.PushPushed, row.State, row.Detail)
	assert.True(t, row.Synced)
	assert.Equal(t, row.PushedCommit, git("rev-parse", "HEAD"))
	assert.Equal(t, "text", git("show", "HEAD:.watchtower/automations/digest.md"))
}

func TestAutomationsPush_BusyJSON(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(cfg.WorkspaceDir(), "automation-push.lock"))
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()

	out, err := runAutomations(t, "push", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"busy":true,"results":[]}`, out)
	assert.True(t, json.Valid([]byte(out)))
	assert.Equal(t, db.PushPending, pushRow(t, c.d, path).State)
}

func TestAutomationsPush_NotifiedNeedsGeneration(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	_, err := runAutomations(t, "push", "--notified", path)
	require.ErrorContains(t, err, "generation")
	_, err = runAutomations(t, "push", "--generation", "1")
	require.ErrorContains(t, err, "notified")
	require.Nil(t, pushRow(t, c.d, path).NotifiedAt)

	_, err = runAutomations(t, "push", "--notified", path, "--generation", "7")
	require.NoError(t, err)
	assert.Nil(t, pushRow(t, c.d, path).NotifiedAt, "a notice about another save")
	_, err = runAutomations(t, "push", "--notified", path, "--generation", "1")
	require.NoError(t, err)
	p := pushRow(t, c.d, path)
	assert.NotNil(t, p.NotifiedAt)
	assert.Equal(t, db.PushPending, p.State, "it only marks")

	_, err = runAutomations(t, "push", "--notified", path+".gone", "--generation", "1")
	assert.NoError(t, err, "a row that is gone has nothing to mark")
}

func TestAutomationsPush_RetryNowAndPathExclude(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	_, err := runAutomations(t, "push", "--retry-now", "--path", path)
	require.ErrorContains(t, err, "retry-now")
	_, err = runAutomations(t, "push", "--path", path, "--notified", path, "--generation", "1")
	require.ErrorContains(t, err, "notified")
	assert.Equal(t, db.PushPending, pushRow(t, c.d, path).State)
}

// The daemon indexes and runs recipes; only the owner's app sends them
// (spec 2026-12-27 §3).
func TestDaemonNeverImportsGitpush(t *testing.T) {
	const gitpush = "watchtower/internal/automations/gitpush"
	imports := func(pkg string) bool {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		require.NoError(t, err)
		return slices.Contains(strings.Fields(string(out)), gitpush)
	}
	assert.True(t, imports("watchtower/cmd"), "the check sees the package where it is used")
	assert.False(t, imports("watchtower/internal/daemon"))
}
