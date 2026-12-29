package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// installJSON decodes `install-template --json`.
type installJSONOut struct {
	AutomationID int64  `json:"automation_id"`
	Path         string `json:"path"`
	Installed    []struct {
		AutomationID int64  `json:"automation_id"`
		Slug         string `json:"slug"`
		Path         string `json:"path"`
		ParseError   string `json:"parse_error"`
		ApprovalHash string `json:"approval_hash"`
	} `json:"installed"`
	Params map[string][]string `json:"params"`
}

func installTemplate(t *testing.T, args ...string) installJSONOut {
	t.Helper()
	out, err := runAutomations(t, append(append([]string{"install-template"}, args...), "--json")...)
	require.NoError(t, err, out)
	var got installJSONOut
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

// templateWorkbench binds a workbench to a temp folder (stored resolved).
func templateWorkbench(t *testing.T, c *autoCLI) (int64, string) {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	id, err := c.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	return id, folder
}

func TestInstallTemplate_PlaceholdersAndParams(t *testing.T) {
	// #582: without --param (the Desktop gallery) <PROJECT> is chosen from
	// the owner's data; with no active project the install is refused and
	// writes nothing.
	c := newAutoCLI(t)
	out, err := runAutomations(t, "install-template", "jira-state-report", "--json")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "assignee or reporter")
	assert.Contains(t, err.Error(), "Connect Jira, let it sync, and try again.", "#665: the gallery says what to do next")
	assert.NotContains(t, err.Error(), "--param", "the gallery (--json) gets the app's words only")
	out, err = runAutomations(t, "install-template", "jira-state-report")
	require.Error(t, err, out)
	assert.True(t, strings.HasSuffix(err.Error(), "try again. Or pass --param PROJECT=<KEY>."),
		"the CLI text output adds the flag hint as its own sentence: %s", err)
	assert.NoFileExists(t, filepath.Join(c.personal, "jira-state-report.md"))

	c2 := newAutoCLI(t)
	got := installTemplate(t, "jira-state-report", "--param", "PROJECT=PAY,OPS,PAY")
	require.Len(t, got.Installed, 1)
	assert.Empty(t, got.Installed[0].ParseError)
	assert.Equal(t, map[string][]string{"PROJECT": {"PAY", "OPS"}}, got.Params)
	a, err := c2.d.GetAutomation(got.AutomationID)
	require.NoError(t, err)
	assert.False(t, a.Runnable(), "installed unconfirmed")
	assert.Contains(t, a.PermissionsJSON, "jira:read@PAY")
	assert.Contains(t, a.PermissionsJSON, "jira:read@OPS")

	c3 := newAutoCLI(t)
	for _, param := range []string{"PROJECT=a b", "X=1", "PROJECT", "PROJECT=PAY:", `PROJECT=PAY\`, "PROJECT=PA*", "PROJECT=*",
		"PROJECT=PAY,"} {
		out, err := runAutomations(t, "install-template", "jira-state-report", "--param", param)
		require.Error(t, err, "--param %s: %s", param, out)
	}
	assert.NoFileExists(t, filepath.Join(c3.personal, "jira-state-report.md"))
	rows, err := c3.d.ListAutomations(db.AutomationFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// #582: the owner's active Jira projects become <PROJECT>: one grant and one
// script entry per project, reported in --json params.
func TestInstallTemplate_JiraProjectFromOwnerData(t *testing.T) {
	c := newAutoCLI(t)
	acct := db.SeedTestJiraAccount(t, c.d)
	_, err := c.d.Exec(`UPDATE jira_accounts SET owner_account_id = 'me' WHERE id = ?`, acct)
	require.NoError(t, err)
	for _, p := range []string{"PAY", "OPS"} {
		require.NoError(t, c.d.UpdateJiraSyncState(acct, p, "now", 1))
	}
	open := func(key, project string) {
		require.NoError(t, c.d.UpsertJiraIssue(db.JiraIssue{AccountID: acct, Key: key, ProjectKey: project, Summary: "S",
			Status: "Open", StatusCategory: "new", AssigneeAccountID: "me", CreatedAt: "now", UpdatedAt: "now", SyncedAt: "now"}))
	}
	open("PAY-1", "PAY")
	got := installTemplate(t, "jira-state-report")
	require.Empty(t, got.Installed[0].ParseError)
	assert.Equal(t, map[string][]string{"PROJECT": {"PAY"}}, got.Params)
	a, err := c.d.GetAutomation(got.AutomationID)
	require.NoError(t, err)
	assert.Contains(t, a.PermissionsJSON, "jira:read@PAY")
	assert.NotContains(t, a.PermissionsJSON, "OPS")

	require.NoError(t, os.Remove(got.Path))
	require.NoError(t, c.d.DeleteAutomation(got.AutomationID))
	open("OPS-1", "OPS")
	got = installTemplate(t, "jira-state-report")
	require.Empty(t, got.Installed[0].ParseError)
	assert.Equal(t, map[string][]string{"PROJECT": {"OPS", "PAY"}}, got.Params)
	text, err := os.ReadFile(got.Path)
	require.NoError(t, err)
	assert.Contains(t, string(text), "  - jira:read@OPS\n  - jira:read@PAY\n")
	assert.Contains(t, string(text), `const projects = ["OPS", "PAY"];`)
}

func TestInstallTemplate_FailedWriteRollsBack(t *testing.T) {
	c := newAutoCLI(t)
	wb, folder := templateWorkbench(t, c)
	calls := 0
	orig := writeTemplateFile
	writeTemplateFile = func(path string, data []byte, perm os.FileMode) error {
		calls++
		if calls == 2 {
			return os.ErrPermission
		}
		return orig(path, data, perm)
	}
	t.Cleanup(func() { writeTemplateFile = orig })

	_, err := runAutomations(t, "install-template", "release-buttons", "--workbench", idArg(wb))
	require.Error(t, err)
	dir := automations.WorkbenchDir(folder)
	for _, slug := range []string{"release", "deploy-test", "deploy-stage"} {
		assert.NoFileExists(t, filepath.Join(dir, slug+".md"))
	}

	writeTemplateFile = orig
	got := installTemplate(t, "release-buttons", "--workbench", idArg(wb))
	assert.Len(t, got.Installed, 3, "a retry is not refused")
}

func TestInstallTemplate_InstalledUnconfirmedAndDisabled(t *testing.T) {
	c := newAutoCLI(t)
	got := installTemplate(t, "team-week-summary")
	require.Len(t, got.Installed, 1)
	assert.Empty(t, got.Installed[0].ParseError)

	show := runAutomationsJSON(t, "show", idArg(got.AutomationID))
	assert.Equal(t, true, show["needs_confirmation"])
	assert.Equal(t, false, show["enabled"])
	assert.Equal(t, false, show["runnable"])

	_, err := runAutomations(t, "run", idArg(got.AutomationID))
	require.ErrorContains(t, err, "needs your confirmation")

	// A run queued anyway (a schedule tick, a stale button) is cancelled by
	// the executor as not runnable (AUTO-06).
	runID, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: got.AutomationID, Trigger: db.TriggerManual, Now: time.Now()})
	require.NoError(t, err)
	exec := automations.NewExecutor(c.d, automations.Backends{}, automations.ExecutorOptions{})
	started, err := exec.Step(context.Background())
	require.NoError(t, err)
	assert.Zero(t, started)
	run, err := c.d.GetAutomationRun(runID)
	require.NoError(t, err)
	assert.Equal(t, db.RunCancelled, run.Status)
	assert.Equal(t, db.ErrKindNotRunnable, run.ErrorKind)
}

func TestInstallTemplate_WorkbenchScopeRules(t *testing.T) {
	c := newAutoCLI(t)
	wb, folder := templateWorkbench(t, c)

	_, err := runAutomations(t, "install-template", "pr-review-rounds")
	require.ErrorContains(t, err, "--workbench")
	_, err = runAutomations(t, "install-template", "new-mail-summary", "--workbench", idArg(wb))
	require.ErrorContains(t, err, "personal")
	assert.NoDirExists(t, automations.WorkbenchDir(folder))
	assert.NoFileExists(t, filepath.Join(c.personal, "new-mail-summary.md"))

	got := installTemplate(t, "release-buttons", "--workbench", idArg(wb))
	require.Len(t, got.Installed, 3)
	dir := automations.WorkbenchDir(folder)
	for i, slug := range []string{"release", "deploy-test", "deploy-stage"} {
		e := got.Installed[i]
		assert.Equal(t, slug, e.Slug)
		assert.Equal(t, filepath.Join(dir, slug+".md"), e.Path)
		assert.FileExists(t, e.Path)
		assert.Empty(t, e.ParseError)
		a, err := c.d.GetAutomation(e.AutomationID)
		require.NoError(t, err)
		assert.Equal(t, string(automations.ScopeWorkbench), a.Scope)
		assert.Equal(t, wb, a.ProjectID)
		assert.False(t, a.Enabled)
		assert.NotEqual(t, a.ApprovalHash, a.ConfirmedHash)
	}
	assert.Equal(t, got.Installed[0].AutomationID, got.AutomationID)
	assert.Equal(t, got.Installed[0].Path, got.Path)
}

func TestInstallTemplate_RefusesExistingSlug(t *testing.T) {
	c := newAutoCLI(t)
	got := installTemplate(t, "new-mail-summary")
	before, err := os.ReadFile(got.Path)
	require.NoError(t, err)
	_, err = runAutomations(t, "install-template", "new-mail-summary")
	require.ErrorContains(t, err, "new-mail-summary")
	after, err := os.ReadFile(got.Path)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	// A slug held only by an index row (its file removed) is refused too,
	// and so is a template one of whose several slugs is taken.
	require.NoError(t, os.Remove(got.Path))
	_, err = runAutomations(t, "install-template", "new-mail-summary")
	require.ErrorContains(t, err, "new-mail-summary")
	assert.NoFileExists(t, got.Path)

	wb, folder := templateWorkbench(t, c)
	dir := automations.WorkbenchDir(folder)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	writeRecipe(t, dir, "deploy-test", "mine")
	_, err = runAutomations(t, "install-template", "release-buttons", "--workbench", idArg(wb))
	require.ErrorContains(t, err, "deploy-test")
	assert.NoFileExists(t, filepath.Join(dir, "release.md"), "nothing is written when one slug is taken")
	mine, err := os.ReadFile(filepath.Join(dir, "deploy-test.md"))
	require.NoError(t, err)
	assert.Equal(t, "mine", string(mine))
}

func TestTemplatesCLI_JSON(t *testing.T) {
	newAutoCLI(t)
	out, err := runAutomations(t, "templates", "--json")
	require.NoError(t, err, out)
	var entries []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &entries), out)
	require.Len(t, entries, 6) // on-reaction joined the five (C3)
	for _, e := range entries {
		for _, k := range []string{"name", "title", "description", "scope", "trigger_text", "permissions", "outputs", "files", "params", "notes"} {
			assert.Contains(t, e, k, "entry %v", e["name"])
		}
		assert.IsType(t, []any{}, e["permissions"])
		assert.IsType(t, []any{}, e["outputs"])
		assert.IsType(t, []any{}, e["params"])
	}
	release := entries[4]
	assert.Equal(t, "release-buttons", release["name"])
	assert.Equal(t, "workbench", release["scope"])
	assert.Equal(t, "Button: Release", release["trigger_text"])
	assert.Equal(t, []any{`shell:"make release"`, "session:start"}, release["permissions"])
	assert.Equal(t, []any{"release", "deploy-test", "deploy-stage"}, release["files"])
	jira := entries[2]
	assert.Equal(t, []any{map[string]any{"key": "PROJECT", "label": "Jira project key", "example": "PAY"}}, jira["params"])

	text, err := runAutomations(t, "templates")
	require.NoError(t, err)
	assert.Contains(t, text, "release-buttons")

	raw, err := runAutomations(t, "install-template", "new-mail-summary", "--json")
	require.NoError(t, err, raw)
	var top map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &top), raw)
	assert.Contains(t, top, "automation_id")
	assert.Contains(t, top, "path")
	assert.Contains(t, top, "installed")
	assert.Contains(t, top, "notes")
}

// A rescan that fails after it indexed the new files rolls the install back:
// the files and their index rows are gone, so a retry is not refused.
func TestInstallTemplate_FailedRescanRollsBack(t *testing.T) {
	c := newAutoCLI(t)
	wb, folder := templateWorkbench(t, c)
	orig := rescanTemplateFolder
	rescanTemplateFolder = func(ctx context.Context, ix *automations.Indexer, scope automations.Scope, dir string) (automations.RescanReport, error) {
		if _, err := ix.RescanFolder(ctx, scope, dir); err != nil {
			return automations.RescanReport{}, err
		}
		return automations.RescanReport{}, errors.New("the rescan broke")
	}
	t.Cleanup(func() { rescanTemplateFolder = orig })

	_, err := runAutomations(t, "install-template", "release-buttons", "--workbench", idArg(wb))
	require.ErrorContains(t, err, "the rescan broke")
	dir := automations.WorkbenchDir(folder)
	for _, slug := range []string{"release", "deploy-test", "deploy-stage"} {
		assert.NoFileExists(t, filepath.Join(dir, slug+".md"))
	}
	rows, err := c.d.ListAutomations(db.AutomationFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows, "the rows the rescan made are deleted")

	rescanTemplateFolder = orig
	got := installTemplate(t, "release-buttons", "--workbench", idArg(wb))
	assert.Len(t, got.Installed, 3, "a retry is not refused")
}

// A workbench recipe folder with a symlink in its path is refused by
// install-template --workbench and by save before anything is written.
func TestInstallTemplate_RefusesLinkedWorkbenchDir(t *testing.T) {
	c := newAutoCLI(t)
	wb, folder := templateWorkbench(t, c)
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(folder, ".watchtower")))

	_, err = runAutomations(t, "install-template", "release-buttons", "--workbench", idArg(wb))
	require.ErrorContains(t, err, "symlink")
	assert.NoDirExists(t, filepath.Join(elsewhere, "automations"), "nothing is written through the link")

	src := writeRecipe(t, t.TempDir(), "draft", autoCLIRecipeText(`return 1`))
	_, err = runAutomations(t, "save", "--file", src, "--path", filepath.Join(automations.WorkbenchDir(folder), "wb.md"))
	require.ErrorContains(t, err, "symlink")
	assert.NoDirExists(t, filepath.Join(elsewhere, "automations"))
	rows, err := c.d.ListAutomations(db.AutomationFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// new-mail-summary's note (a run without a sync event reads scheduledAccounts)
// is in the gallery and in install-template's text and JSON output.
func TestInstallTemplate_PrintsTemplateNotes(t *testing.T) {
	newAutoCLI(t)
	out, err := runAutomations(t, "templates", "--json")
	require.NoError(t, err, out)
	var entries []templateJSON
	require.NoError(t, json.Unmarshal([]byte(out), &entries), out)
	require.Equal(t, "new-mail-summary", entries[0].Name)
	require.Len(t, entries[0].Notes, 1)
	assert.Contains(t, entries[0].Notes[0], "scheduledAccounts")
	assert.NotContains(t, entries[0].Description, "P4")
	assert.NotNil(t, entries[1].Notes, "notes is [] when a template has none")

	raw, err := runAutomations(t, "install-template", "new-mail-summary", "--json")
	require.NoError(t, err, raw)
	var got installJSON
	require.NoError(t, json.Unmarshal([]byte(raw), &got), raw)
	require.Len(t, got.Notes, 1)
	assert.Contains(t, got.Notes[0], "scheduledAccounts")

	newAutoCLI(t)
	text, err := runAutomations(t, "install-template", "new-mail-summary")
	require.NoError(t, err, text)
	assert.Contains(t, text, "Note: A run by hand or on a schedule has no mail-sync event: list your mailboxes in scheduledAccounts in the script first.")
}

// renderOut decodes `install-template --render --json`.
type renderOut struct {
	Name   string              `json:"name"`
	Scope  string              `json:"scope"`
	Params map[string][]string `json:"params"`
	Files  []struct {
		Slug     string `json:"slug"`
		Text     string `json:"text"`
		Validate struct {
			OK           bool   `json:"ok"`
			Scope        string `json:"scope"`
			ApprovalHash string `json:"approval_hash"`
		} `json:"validate"`
	} `json:"files"`
}

func renderTemplate(t *testing.T, args ...string) renderOut {
	t.Helper()
	out, _, err := runAutomationsStreams(t, append(append([]string{"install-template"}, args...), "--render", "--json")...)
	require.NoError(t, err, out)
	var got renderOut
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

func TestInstallTemplate_RenderWritesNothing(t *testing.T) {
	c := newAutoCLI(t)
	got := renderTemplate(t, "team-week-summary")
	require.Len(t, got.Files, 1)
	assert.Equal(t, "team-week-summary", got.Files[0].Slug)
	assert.True(t, got.Files[0].Validate.OK)
	assert.NotEmpty(t, got.Files[0].Validate.ApprovalHash)
	assert.NotEmpty(t, got.Files[0].Text)
	assert.NoFileExists(t, filepath.Join(c.personal, "team-week-summary.md"))
	_, err := c.d.GetAutomationBySlug("personal", 0, "team-week-summary")
	assert.ErrorIs(t, err, db.ErrAutomationNotFound)
}

func TestInstallTemplate_RenderHashMatchesInstall(t *testing.T) {
	c := newAutoCLI(t)
	id, _ := templateWorkbench(t, c)
	for _, tc := range []struct {
		name  string
		args  []string
		slugs []string
		scope string
	}{
		{"team-week-summary", nil, []string{"team-week-summary"}, "personal"},
		{"release-buttons", []string{"--workbench", idArg(id)}, []string{"release", "deploy-test", "deploy-stage"}, "workbench"},
	} {
		args := append([]string{tc.name}, tc.args...)
		rendered := renderTemplate(t, args...)
		installed := installTemplate(t, args...)
		require.Len(t, rendered.Files, len(tc.slugs), tc.name)
		require.Len(t, installed.Installed, len(tc.slugs), tc.name)
		for i, slug := range tc.slugs {
			assert.Equal(t, slug, rendered.Files[i].Slug)
			assert.Equal(t, slug, installed.Installed[i].Slug)
			assert.Equal(t, tc.scope, rendered.Scope)
			assert.True(t, strings.HasPrefix(rendered.Files[i].Validate.Scope, tc.scope), "validate.scope %q (Scope.String: workbench:<id>)", rendered.Files[i].Validate.Scope)
			assert.NotEmpty(t, installed.Installed[i].ApprovalHash)
			assert.Equal(t, installed.Installed[i].ApprovalHash, rendered.Files[i].Validate.ApprovalHash, slug)
		}
	}
}

func TestInstallTemplate_RenderJSONKeys(t *testing.T) {
	newAutoCLI(t)
	m := runAutomationsJSON(t, "install-template", "team-week-summary", "--render", "--json")
	wantKeys(t, m, "name", "scope", "params", "files")
	files, _ := m["files"].([]any)
	require.Len(t, files, 1)
	wantKeys(t, files[0].(map[string]any), "slug", "text", "validate")

	newAutoCLI(t)
	p := runAutomationsJSON(t, "install-template", "team-week-summary", "--json")
	inst, _ := p["installed"].([]any)
	require.Len(t, inst, 1)
	wantKeys(t, inst[0].(map[string]any), "automation_id", "slug", "path", "parse_error", "approval_hash")
}

func TestInstallTemplate_RenderRefusesLikeInstall(t *testing.T) {
	c := newAutoCLI(t)
	out, err := runAutomations(t, "install-template", "jira-state-report", "--render", "--json")
	require.Error(t, err, out)
	assert.ErrorIs(t, err, automations.ErrNoActiveJiraProject)
	out, err = runAutomations(t, "install-template", "pr-review-rounds", "--render", "--json")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "is a workbench template")
	assert.NoFileExists(t, filepath.Join(c.personal, "jira-state-report.md"))
}

// The second bench folder's recipe is stored under a slug with the folder's
// name when the first one has a file of the same name.
func TestInstallTemplateRollBack_FindsTheRowByItsPath(t *testing.T) {
	d := db.OpenTestDB(t)
	bench, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	row := func(slug, path string) int64 {
		id, err := d.UpsertAutomationIndex(db.Automation{Slug: slug, Scope: "workbench", ProjectID: bench, Path: path,
			Name: "Digest", TriggerKind: "manual", ContentHash: "h", ApprovalHash: "h"})
		require.NoError(t, err)
		return id
	}
	first := row("digest", filepath.Join(t.TempDir(), "digest.md"))
	path := filepath.Join(t.TempDir(), "digest.md")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	second := row("other/digest", path)

	var warn strings.Builder
	rollBackTemplateInstall(d, automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: bench}, []string{path}, &warn)
	assert.Empty(t, warn.String())
	assert.NoFileExists(t, path)
	_, err = d.GetAutomation(second)
	require.ErrorIs(t, err, db.ErrAutomationNotFound)
	_, err = d.GetAutomation(first)
	require.NoError(t, err)
}
