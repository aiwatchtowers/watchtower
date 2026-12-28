package cmd

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
)

const choiceRecipe = ".watchtower/automations/digest.md"

func recipeSaying(what string) string {
	return "---\nname: Digest\ntrigger:\n  schedule: \"0 9 * * *\"\npermissions:\n  - llm:light\noutputs: [inbox]\n---\nSample\n\n```js\n" +
		"return '" + what + "'\n```\n"
}

// choiceFolder is an In Git folder with an origin and one confirmed recipe
// that was pushed.
type choiceFolder struct {
	*autoCLI
	dir, origin, path string
	bench             int64
}

func gitAt(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Acme",
		"-c", "user.email=acme@example.com"}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func newChoiceFolder(t *testing.T) *choiceFolder {
	t.Helper()
	c := newAutoCLI(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitAt(t, dir, "init", "-q", "-b", "main")
	gitAt(t, dir, "config", "user.name", "Acme")
	gitAt(t, dir, "config", "user.email", "acme@example.com")
	gitAt(t, dir, "commit", "-q", "--allow-empty", "-m", "one")
	gitAt(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	gitAt(t, dir, "remote", "add", "origin", origin)
	gitAt(t, dir, "push", "-q", "origin", "main")
	bench, err := c.d.CreateWorkbench("acme", dir)
	require.NoError(t, err)
	f := &choiceFolder{autoCLI: c, dir: dir, origin: origin, bench: bench, path: filepath.Join(dir, filepath.FromSlash(choiceRecipe))}
	require.NoError(t, os.MkdirAll(filepath.Dir(f.path), 0o755))
	require.NoError(t, os.WriteFile(f.path, []byte(recipeSaying("one")), 0o644))
	f.confirm(t)
	_, err = runAutomations(t, "push")
	require.NoError(t, err)
	row := pushRow(t, c.d, f.path)
	require.Equal(t, db.PushPushed, row.State, row.Detail)
	return f
}

// confirm scans the folder and confirms the recipe as it is on disk.
func (f *choiceFolder) confirm(t *testing.T) {
	t.Helper()
	_, err := runAutomations(t, "rescan", "--workbench", strconv.FormatInt(f.bench, 10))
	require.NoError(t, err)
	a := f.automation(t)
	require.NoError(t, f.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash,
		ContentHash: a.ContentHash, SavedHere: true}, db.NoPushBase, time.Now()))
}

func (f *choiceFolder) automation(t *testing.T) db.Automation {
	t.Helper()
	all, err := f.d.ListAutomations(db.AutomationFilter{Scope: "workbench"})
	require.NoError(t, err)
	require.Len(t, all, 1)
	return all[0]
}

func (f *choiceFolder) text(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.path)
	require.NoError(t, err)
	return string(data)
}

func (f *choiceFolder) onMain(t *testing.T) string {
	t.Helper()
	return gitAt(t, f.origin, "show", "main:"+choiceRecipe) + "\n"
}

// conflict leaves the recipe saying "mine" here and "theirs" on main.
func (f *choiceFolder) conflict(t *testing.T) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "colleague")
	gitAt(t, f.dir, "clone", "-q", f.origin, clone)
	require.NoError(t, os.WriteFile(filepath.Join(clone, filepath.FromSlash(choiceRecipe)), []byte(recipeSaying("theirs")), 0o644))
	gitAt(t, clone, "commit", "-q", "-am", "theirs")
	gitAt(t, clone, "push", "-q", "origin", "main")
	require.NoError(t, os.WriteFile(f.path, []byte(recipeSaying("mine")), 0o644))
	f.confirm(t)
	_, err := runAutomations(t, "push")
	require.NoError(t, err)
	row := pushRow(t, f.d, f.path)
	require.Equal(t, db.PushConflict, row.State, row.Detail)
}

// deletedLocally deletes the recipe while main keeps it.
func (f *choiceFolder) deletedLocally(t *testing.T) {
	t.Helper()
	require.NoError(t, os.Remove(f.path))
	require.NoError(t, f.d.DeleteIdleAutomation(f.automation(t).ID, db.NoPushBase, time.Now()))
	_, err := f.d.Exec(`UPDATE automation_pushes SET state = 'idle' WHERE path = ?`, f.path)
	require.NoError(t, err)
}

// wantNoCandidate: neither the queue nor choosing In Git again pushes the
// recipe, tracked by git or not.
func (f *choiceFolder) wantNoCandidate(t *testing.T) {
	t.Helper()
	before := gitAt(t, f.origin, "rev-parse", "main")
	gitAt(t, f.dir, "rm", "-q", "-f", "--cached", choiceRecipe)
	out, errOut, err := runFolder(t, "automations", "--workbench", strconv.FormatInt(f.bench, 10), "--folder", f.dir,
		"--json", "--set", "git")
	require.NoError(t, err, errOut)
	var res folderAutomationsJSON
	require.NoError(t, json.Unmarshal([]byte(out), &res), out)
	assert.Equal(t, "git", res.State)
	assert.Empty(t, res.Tracked)
	assert.Empty(t, res.PushCandidates)
	assert.Empty(t, res.Queued)
	_, err = runAutomations(t, "push", "--retry-now")
	require.NoError(t, err)
	assert.Equal(t, before, gitAt(t, f.origin, "rev-parse", "main"))
}

func (f *choiceFolder) compared(t *testing.T) map[string]any {
	t.Helper()
	return runAutomationsJSON(t, "git-status", "--compare", f.path)
}

// keep makes the choice about the versions c shows.
func (f *choiceFolder) keep(t *testing.T, which string, c map[string]any) error {
	t.Helper()
	_, err := runAutomations(t, "push-resolve", f.path, "--keep", which, "--main-blob", c["main_blob"].(string),
		"--generation", strconv.FormatFloat(c["generation"].(float64), 'f', 0, 64))
	return err
}

func (f *choiceFolder) wantOlderPanelRefused(t *testing.T, which string, c map[string]any) {
	t.Helper()
	before := pushRow(t, f.d, f.path)
	blob, generation := maps.Clone(c), maps.Clone(c)
	blob["main_blob"] = ""
	require.ErrorContains(t, f.keep(t, which, blob), "main changed again: compare once more")
	generation["generation"] = c["generation"].(float64) - 1
	require.ErrorContains(t, f.keep(t, which, generation), "compare once more")
	assert.Equal(t, before, pushRow(t, f.d, f.path))
	assert.Equal(t, recipeSaying("mine"), f.text(t))
}

func TestAgent07_PushResolveRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			c := newAutoCLI(t)
			path := queuedRecipe(t, c.d)
			asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
			before := pushRow(t, c.d, path)
			t.Setenv(marker, "1")
			for _, args := range [][]string{
				{"push-resolve", path, "--keep", "mine", "--main-blob", "", "--generation", "1"},
				{"push-resolve", path, "--keep", "main", "--main-blob", "", "--generation", "1"},
				{"push-resolve", path, "--restore"},
			} {
				_, err := runAutomations(t, args...)
				require.ErrorContains(t, err, marker, "%v", args)
			}
			assert.Empty(t, *asked)
			assert.Equal(t, before, pushRow(t, c.d, path))
		})
	}
}

func TestAutomationsPushResolve_NeedsTheOwner(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	before := pushRow(t, c.d, path)
	asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Denied}, nil)
	_, err := runAutomations(t, "push-resolve", path, "--restore")
	require.Error(t, err)
	assert.Len(t, *asked, 1)
	assert.Equal(t, before, pushRow(t, c.d, path))
}

func TestAutomationsPushResolve_Flags(t *testing.T) {
	c := newAutoCLI(t)
	path := queuedRecipe(t, c.d)
	asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "keep"},
		{[]string{"--keep", "both"}, "keep"},
		{[]string{"--keep", "mine"}, "--main-blob"},
		{[]string{"--keep", "mine", "--main-blob", "abc"}, "--generation"},
		{[]string{"--keep", "mine", "--generation", "1"}, "--main-blob"},
		{[]string{"--keep", "main"}, "--main-blob"},
		{[]string{"--keep", "main", "--main-blob", ""}, "--generation"},
		{[]string{"--keep", "main", "--generation", "1"}, "--main-blob"},
		{[]string{"--restore", "--main-blob", ""}, "--main-blob"},
		{[]string{"--restore", "--generation", "1"}, "--generation"},
		{[]string{"--keep", "main", "--restore"}, "restore"},
	} {
		_, err := runAutomations(t, append([]string{"push-resolve", path}, tc.args...)...)
		require.ErrorContains(t, err, tc.want, "%v", tc.args)
	}
	assert.Empty(t, *asked, "a wrong command asks the owner nothing")
	_, err := runAutomations(t, "push-resolve", path, "--keep", "main", "--main-blob", "", "--generation", "1")
	require.ErrorIs(t, err, db.ErrAutomationPushChanged, "nothing to choose for a row that is not a conflict")
}

func TestAutomationsPushResolve_KeepMine(t *testing.T) {
	f := newChoiceFolder(t)
	f.conflict(t)
	c := f.compared(t)
	assert.Equal(t, recipeSaying("theirs"), c["main_text"])
	assert.Equal(t, recipeSaying("mine"), c["mine_text"])
	f.wantOlderPanelRefused(t, "mine", c)
	require.NoError(t, f.keep(t, "mine", c))
	assert.Equal(t, recipeSaying("theirs"), f.onMain(t), "the choice only queues it")
	_, err := runAutomations(t, "push")
	require.NoError(t, err)
	assert.Equal(t, recipeSaying("mine"), f.onMain(t))
}

func TestAutomationsPushResolve_TakeMain(t *testing.T) {
	f := newChoiceFolder(t)
	f.conflict(t)
	c := f.compared(t)
	f.wantOlderPanelRefused(t, "main", c)
	require.NoError(t, f.keep(t, "main", c))
	assert.Equal(t, recipeSaying("theirs"), f.text(t))
	assert.False(t, f.automation(t).Confirmed())
	assert.True(t, pushRow(t, f.d, f.path).Synced)
	f.wantNoCandidate(t)
	assert.Equal(t, recipeSaying("theirs"), f.onMain(t))
}

func TestAutomationsPushResolve_Restore(t *testing.T) {
	f := newChoiceFolder(t)
	f.deletedLocally(t)
	_, err := runAutomations(t, "push-resolve", f.path, "--restore")
	require.NoError(t, err)
	assert.Equal(t, recipeSaying("one"), f.text(t))
	a := f.automation(t)
	assert.False(t, a.Enabled)
	assert.False(t, a.Confirmed())
	assert.True(t, pushRow(t, f.d, f.path).Synced)
	f.wantNoCandidate(t)
}
