package gitpush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/workbenchgit"
)

const (
	v1 = "---\nname: Digest\n---\nfirst\n"
	v2 = "---\nname: Digest\n---\nsecond\n"
	v3 = "---\nname: Digest\n---\nthird\n"
)

var rigNow = time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)

// rig is a workbench folder with an origin on disk, its queue and a runner.
type rig struct {
	t                  *testing.T
	root, origin, work string
	d                  *db.DB
	wb                 int64
	clock              *automationstest.FakeClock
	runner             *Runner
	stepper            func(context.Context, workbenchgit.Options, workbenchgit.RecipeStep) (bool, error) // every newRunner's Step
	git                func(folder string) workbenchgit.Options                                           // every newRunner's GitOptions
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("git is not available")
	}
	c := exec.Command(bin, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(text), mode))
}

func newRig(t *testing.T) *rig { return newRigOn(t, "main") }

// newRigOn is newRig with another name for the origin's default branch.
func newRigOn(t *testing.T, branch string) *rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	r := &rig{t: t, root: root, origin: filepath.Join(root, "origin.git"), d: db.OpenTestDB(t),
		clock: automationstest.NewFakeClock(rigNow)}
	gitIn(t, root, "init", "-q", "--bare", "-b", branch, "origin.git")
	r.work = r.folder("work", branch)
	writeFile(t, filepath.Join(r.work, "README"), "acme\n", 0o644)
	gitIn(t, r.work, "add", "README")
	gitIn(t, r.work, "commit", "-q", "-m", "init")
	gitIn(t, r.work, "push", "-q", "origin", branch)
	r.wb = r.bench("bench", r.work)
	r.runner = r.newRunner()
	return r
}

func (r *rig) folder(name, branch string) string {
	gitIn(r.t, r.root, "init", "-q", "-b", branch, name)
	dir := filepath.Join(r.root, name)
	gitIn(r.t, dir, "remote", "add", "origin", r.origin)
	return dir
}

func (r *rig) bench(name, folder string) int64 {
	id, err := r.d.CreateWorkbench(name, folder)
	require.NoError(r.t, err)
	return id
}

// newRunner is a runner of its own over the same workspace, as another
// process has.
func (r *rig) newRunner() *Runner {
	return &Runner{DB: r.d, WorkspaceDir: r.root, Clock: r.clock, Step: r.stepper, GitOptions: r.git}
}

func recipeIn(folder, slug string) string {
	return filepath.Join(automations.WorkbenchDir(folder), slug+".md")
}

func (r *rig) path(slug string) string { return recipeIn(r.work, slug) }

// approve writes the text into the folder and confirms it; saved says it was
// saved in the app.
func (r *rig) approve(slug, text string, saved bool) { r.approveIn(r.wb, r.work, slug, text, saved) }

func (r *rig) approveIn(wb int64, folder, slug, text string, saved bool) {
	r.t.Helper()
	path := recipeIn(folder, slug)
	writeFile(r.t, path, text, 0o644)
	sum := sha256.Sum256([]byte(text))
	hash := hex.EncodeToString(sum[:])
	id, err := r.d.UpsertAutomationIndex(db.Automation{Slug: slug, Scope: "workbench", ProjectID: wb, Path: path,
		Name: slug, TriggerKind: "manual", RecipeText: text, ContentHash: hash, ApprovalHash: hash})
	require.NoError(r.t, err)
	require.NoError(r.t, r.d.ConfirmAutomation(id, db.AutomationSeen{ApprovalHash: hash, ContentHash: hash, SavedHere: saved}, headBase(folder), r.clock.Now()))
}

// headBase is the base an approval made now has.
func headBase(folder string) db.PushBase {
	return automations.HeadPushBase(context.Background(), automations.ScopeWorkbench, recipeIn(folder, "digest"))
}

func (r *rig) save(slug, text string)    { r.t.Helper(); r.approve(slug, text, true) }
func (r *rig) confirm(slug, text string) { r.t.Helper(); r.approve(slug, text, false) }

// queueDelete deletes the automation; its file goes too unless keepFile.
func (r *rig) queueDelete(slug string, keepFile bool) {
	r.t.Helper()
	all, err := r.d.ListAutomations(db.AutomationFilter{Scope: "workbench"})
	require.NoError(r.t, err)
	for _, a := range all {
		if a.Path == r.path(slug) {
			require.NoError(r.t, r.d.DeleteIdleAutomation(a.ID, headBase(r.work), r.clock.Now()))
		}
	}
	if !keepFile {
		require.NoError(r.t, os.Remove(r.path(slug)))
	}
}

// commit commits text ("" = the removal) as the recipe on the folder's branch.
func (r *rig) commit(slug, text string) {
	r.t.Helper()
	commitRecipe(r.t, r.work, slug, text)
}

func commitRecipe(t *testing.T, folder, slug, text string) {
	t.Helper()
	path := recipeIn(folder, slug)
	if text == "" {
		require.NoError(t, os.RemoveAll(path))
	} else {
		writeFile(t, path, text, 0o644)
	}
	gitIn(t, folder, "add", "-A", "--", path)
	gitIn(t, folder, "commit", "-q", "-m", "recipe by hand")
}

// colleague changes the recipe on main ("" removes it) from another clone.
func (r *rig) colleague(slug, text string) {
	r.t.Helper()
	dir := r.colleagueClone()
	commitRecipe(r.t, dir, slug, text)
	gitIn(r.t, dir, "push", "-q", "origin", "HEAD")
}

func (r *rig) colleagueClone() string {
	dir, err := os.MkdirTemp(r.root, "colleague")
	require.NoError(r.t, err)
	gitIn(r.t, r.root, "clone", "-q", r.origin, dir)
	return dir
}

func (r *rig) run(req Request) Report {
	r.t.Helper()
	rep, err := r.runner.Run(context.Background(), req)
	require.NoError(r.t, err)
	require.False(r.t, rep.Busy)
	return rep
}

// crashAt ends the next run at point, as a killed process would.
func (r *rig) crashAt(point string) {
	r.t.Helper()
	crashed := r.newRunner()
	crashed.after = func(p string) error {
		if p == point {
			return assert.AnError
		}
		return nil
	}
	rep, err := crashed.Run(context.Background(), Request{})
	require.ErrorIs(r.t, err, assert.AnError, "the run did not reach %q: %+v", point, rep.Results)
}

// at runs do once, when the next run reaches point.
func (r *rig) at(point string, do func()) {
	done := false
	r.runner.after = func(p string) error {
		if p == point && !done {
			done = true
			do()
		}
		return nil
	}
}

func (r *rig) row(slug string) db.AutomationPush {
	r.t.Helper()
	p, err := r.d.GetAutomationPush(r.path(slug))
	require.NoError(r.t, err)
	return *p
}

func (r *rig) wantState(slug, state string) db.AutomationPush {
	r.t.Helper()
	p := r.row(slug)
	require.Equal(r.t, state, p.State, "detail: %s", p.Detail)
	return p
}

// onMain is the recipe's text on origin's main, "" when it has none.
func (r *rig) onMain(slug string) string {
	r.t.Helper()
	rel := ".watchtower/automations/" + slug + ".md"
	if gitIn(r.t, r.origin, "ls-tree", "main", "--", rel) == "" {
		return ""
	}
	return gitIn(r.t, r.origin, "show", "main:"+rel) + "\n"
}

// commits is the number of commits on origin's main.
func (r *rig) commits() string { return gitIn(r.t, r.origin, "rev-list", "--count", "main") }

func (r *rig) blob(text string) string {
	r.t.Helper()
	id, err := workbenchgit.RecipeBlobID(context.Background(), workbenchgit.Options{Folder: r.work}, []byte(text))
	require.NoError(r.t, err)
	return id
}

// Ways a push can fail, on a real repository.

func (r *rig) script(path, body string) { writeFile(r.t, path, "#!/bin/sh\n"+body+"\n", 0o755) }

func (r *rig) hookRefuses() {
	r.script(filepath.Join(r.work, ".git/hooks/pre-push"), "echo 'acme check failed' >&2\nexit 1")
}

func (r *rig) serverRefuses() {
	r.script(filepath.Join(r.origin, "hooks/pre-receive"), "echo 'main is protected' >&2\nexit 1")
}

func (r *rig) serverAccepts() {
	require.NoError(r.t, os.Remove(filepath.Join(r.origin, "hooks/pre-receive")))
}

// refLock is held by "somebody else" for as long as the file is there: the
// server answers "failed to update ref" to every push.
func (r *rig) refLock() string { return filepath.Join(r.origin, "refs/heads/main.lock") }

func (r *rig) setURL(url string) { gitIn(r.t, r.work, "remote", "set-url", "origin", url) }

// offline gives origin an address nothing listens at.
func (r *rig) offline() { r.setURL("http://127.0.0.1:1/acme/repo.git") }
func (r *rig) online()  { r.setURL(r.origin) }

// badAddress is a failure that waiting does not heal and no network word
// describes.
func (r *rig) badAddress() { r.setURL(filepath.Join(r.root, "nowhere.git")) }

// pushesTimeOut ends every push at once, as its 5-minute limit does.
func (r *rig) pushesTimeOut() {
	r.runner.GitOptions = func(folder string) workbenchgit.Options {
		return workbenchgit.Options{Folder: folder, PushContext: func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Unix(0, 0))
		}}
	}
}
