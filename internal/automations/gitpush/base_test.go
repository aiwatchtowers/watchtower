package gitpush

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// Three texts of one recipe whose changes merge without a conflict.
const (
	baseText  = "---\nname: Digest\n---\nfirst\n\n\n\nlast\n"
	mineText  = "---\nname: Digest\n---\nmine\n\n\n\nlast\n"
	theirText = "---\nname: Digest\n---\nfirst\n\n\n\ntheirs\n"
)

// pullMain merges origin's main into the folder's branch.
func (r *rig) pullMain(args ...string) {
	r.t.Helper()
	gitIn(r.t, r.work, "fetch", "-q", "origin")
	gitIn(r.t, r.work, append(append([]string{"merge", "-q", "--no-edit"}, args...), "origin/main")...)
}

// builtOnMain is a rig whose folder and main hold baseText as the recipe.
func builtOnMain(t *testing.T) *rig {
	t.Helper()
	return holdingBase(newRig(t))
}

func holdingBase(r *rig) *rig {
	r.t.Helper()
	r.commit("digest", baseText)
	gitIn(r.t, r.work, "push", "-q", "origin", "main")
	return r
}

func (r *rig) wantConflictOver(text string) {
	r.t.Helper()
	r.run(Request{})
	r.wantState("digest", db.PushConflict)
	assert.Equal(r.t, text, r.onMain("digest"), "nobody was shown this text")
}

// The save waits while the owner commits it on a branch and merges main,
// which got a colleague's change to the same recipe.
func TestPush_MainMergedAfterTheSaveIsConflict(t *testing.T) {
	t.Parallel()
	r := builtOnMain(t)
	gitIn(t, r.work, "switch", "-q", "-c", "feature")
	r.save("digest", mineText)
	r.commit("digest", mineText)
	r.colleague("digest", theirText)
	r.pullMain()
	r.wantConflictOver(theirText)
}

// The same with a deletion.
func TestPush_MainMergedAfterTheDeletionIsConflict(t *testing.T) {
	t.Parallel()
	r := builtOnMain(t)
	r.confirm("digest", baseText)
	r.queueDelete("digest", false)
	r.colleague("digest", theirText)
	gitIn(t, r.work, "checkout", "-q", "--", ".")
	r.pullMain("--ff-only")
	gitIn(t, r.work, "rm", "-q", "--", r.path("digest"))
	r.wantConflictOver(theirText)
}

// The save waits for the network; its file goes back to HEAD's text, and the
// push of another recipe brings the folder to main, a colleague's change
// included.
func TestPush_FolderFollowedAnotherPushAfterTheSaveIsConflict(t *testing.T) {
	t.Parallel()
	r := holdingBase(newStepRig(t, "main"))
	r.offline()
	r.save("digest", mineText)
	r.run(Request{})
	r.wantState("digest", db.PushWaitingNetwork)
	r.online()
	gitIn(t, r.work, "checkout", "-q", "--", r.path("digest"))
	r.colleague("digest", theirText)
	r.save("other", v1)
	r.run(Request{})
	r.wantState("other", db.PushPushed)
	assert.Equal(t, theirText, readText(t, r.path("digest")), "the folder follows main")
	r.clock.Advance(time.Hour)
	r.wantConflictOver(theirText)
}

// A rebase after the save rewrites the commit the save was made on.
func TestPush_RebasedAfterTheSaveIsConflict(t *testing.T) {
	t.Parallel()
	r := builtOnMain(t)
	gitIn(t, r.work, "switch", "-q", "-c", "feature")
	writeFile(t, filepath.Join(r.work, "notes.txt"), "acme\n", 0o644)
	gitIn(t, r.work, "add", "notes.txt")
	gitIn(t, r.work, "commit", "-q", "-m", "notes")
	r.save("digest", mineText)
	r.commit("digest", mineText)
	r.colleague("digest", theirText)
	gitIn(t, r.work, "fetch", "-q", "origin")
	gitIn(t, r.work, "rebase", "-q", "origin/main")
	r.wantConflictOver(theirText)
}

func readText(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(text)
}

// An approval whose base could not be read replaces nothing on main, and
// still adds a recipe main does not have.
func TestPush_UnknownBase(t *testing.T) {
	t.Parallel()
	for name, onMain := range map[string]string{"main has the file": baseText, "main has none": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if onMain != "" {
				r = holdingBase(r)
			}
			r.save("digest", mineText)
			r.setBase("digest", "")
			if onMain != "" {
				r.wantConflictOver(onMain)
				return
			}
			r.run(Request{})
			r.wantState("digest", db.PushPushed)
			assert.Equal(t, mineText, r.onMain("digest"))
		})
	}
}

// setBase makes commit the base of the row's approval.
func (r *rig) setBase(slug, commit string) {
	r.t.Helper()
	_, err := r.d.Exec(`UPDATE automation_pushes SET base_commit = ? WHERE path = ?`, commit, r.path(slug))
	require.NoError(r.t, err)
}

// git gc removed the commit the text was approved on.
func TestPush_BaseGoneAfterGCIsConflict(t *testing.T) {
	t.Parallel()
	r := builtOnMain(t)
	gitIn(t, r.work, "switch", "-q", "-c", "feature")
	gitIn(t, r.work, "commit", "-q", "--allow-empty", "-m", "work")
	r.save("digest", mineText)
	base := r.head()
	gitIn(t, r.work, "switch", "-q", "main")
	gitIn(t, r.work, "branch", "-q", "-D", "feature")
	gitIn(t, r.work, "reflog", "expire", "--expire=now", "--all")
	gitIn(t, r.work, "gc", "--quiet", "--prune=now")
	have, err := workbenchgit.IsAncestor(context.Background(), workbenchgit.Options{Folder: r.work}, base, base)
	require.NoError(t, err)
	require.False(t, have, "the commit is still there")
	r.wantConflictOver(baseText)
}

// Saves with nobody's change in between go out as before.
func TestPush_OrdinarySavesStillPush(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*rig){
		"on a feature branch": func(r *rig) {
			gitIn(r.t, r.work, "switch", "-q", "-c", "feature")
			r.commit("digest", v1)
		},
		"on a main that is behind": func(r *rig) { r.colleague("other", v1) },
		"after a pull of a colleague's change": func(r *rig) {
			r.colleague("digest", theirText)
			r.pullMain("--ff-only")
		},
		"over the app's own push": func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
			r.wantState("digest", db.PushPushed)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := builtOnMain(t)
			prepare(r)
			r.save("digest", mineText)
			r.run(Request{})
			r.wantState("digest", db.PushPushed)
			assert.Equal(t, mineText, r.onMain("digest"))
		})
	}
}
