package gitpush

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/workbenchgit"
)

var updateSample = flag.Bool("update", false, "rewrite testdata/git-status.json")

func (r *rig) statuses() []RecipeStatus {
	r.t.Helper()
	all, err := Status(context.Background(), r.runner)
	require.NoError(r.t, err)
	return all
}

// status is what the app shows for the recipe, nil for nothing.
func (r *rig) status(slug string) *RecipeStatus {
	r.t.Helper()
	var found *RecipeStatus
	for _, s := range r.statuses() {
		if s.Path == r.path(slug) {
			require.Nil(r.t, found, "listed twice")
			found = &s
		}
	}
	return found
}

func (r *rig) wantLine(slug, line string) RecipeStatus {
	r.t.Helper()
	s := r.status(slug)
	require.NotNil(r.t, s, "nothing is shown for %s", slug)
	require.Equal(r.t, line, s.Line)
	return *s
}

// setState puts the row where a push would have left it.
func (r *rig) setState(slug, state, detail string) {
	r.t.Helper()
	_, err := r.d.Exec(`UPDATE automation_pushes SET state = ?, detail = ?, notified_at = NULL WHERE path = ?`,
		state, detail, r.path(slug))
	require.NoError(r.t, err)
}

func (r *rig) dropRow(slug string) {
	r.t.Helper()
	_, err := r.d.Exec(`DELETE FROM automation_pushes WHERE path = ?`, r.path(slug))
	require.NoError(r.t, err)
}

func (r *rig) edit(slug, text string) { r.t.Helper(); writeFile(r.t, r.path(slug), text, 0o644) }

func (r *rig) fetch() { gitIn(r.t, r.work, "fetch", "-q", "origin") }

func (r *rig) inGitAgain() {
	r.t.Helper()
	require.NoError(r.t, devpack.RemoveGitExclude(context.Background(), r.work, []string{devpack.AutomationsExcludeLine}))
}

const findings = "checking\n.watchtower/automations/digest.md:3: email address\nsee the guide"

func notOnMainYet() *Banner {
	return &Banner{Title: "Not on main yet", Text: "This version is not on main. Confirm it to push it.", Buttons: []string{"review"}}
}

func TestGitStatus_Table(t *testing.T) {
	t.Parallel()
	queued := func(state, detail string) func(*rig) {
		return func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
			r.save("digest", v2) // main holds the text before: the state comes first
			r.setState("digest", state, detail)
		}
	}
	for _, tc := range []struct {
		name          string
		arrange       func(*rig)
		state         string
		line, rowLine string
		banner        *Banner
		confirmPushes bool
		notice        bool
	}{
		{name: "pending", arrange: queued(db.PushPending, ""), state: "pending", line: "In Git · pushing to main…"},
		{name: "waiting_network", arrange: queued(db.PushWaitingNetwork, "no route"), state: "waiting_network",
			line: "In Git · will be pushed when the network is back"},
		{name: "refused_hook", arrange: queued(db.PushRefusedHook, findings), state: "refused_hook", notice: true,
			line: "In Git · not on main", rowLine: "Not on main: the repository's check refused it",
			banner: &Banner{Title: "Not pushed to main", Tooltip: findings, Buttons: []string{"edit"},
				Text: "The repository's check said:\n.watchtower/automations/digest.md:3: email address"}},
		{name: "conflict", arrange: queued(db.PushConflict, ""), state: "conflict", notice: true,
			line: "In Git · differs from main", rowLine: "Also changed on main",
			banner: &Banner{Title: "Also changed on main", Text: "Your version runs on this Mac.", Buttons: []string{"compare"}}},
		{name: "refused_remote", arrange: queued(db.PushRefusedRemote, "main is protected"), state: "refused_remote", notice: true,
			line: "In Git · not on main", rowLine: "work does not accept pushes to main",
			banner: &Banner{Title: "work does not accept pushes to main", Text: "The recipe stays on this Mac.",
				Tooltip: "main is protected", Buttons: []string{"project_setup"}}},
		{name: "refused_setup", arrange: queued(db.PushRefusedSetup, "warning: slow\ngit: Permission denied (publickey).\n"),
			state: "refused_setup", notice: true,
			line: "In Git · not on main", rowLine: "Could not push to main",
			banner: &Banner{Title: "Could not push to main", Text: "git: Permission denied (publickey). The recipe stays on this Mac.",
				Tooltip: "warning: slow\ngit: Permission denied (publickey).", Buttons: []string{"try_again"}}},
		{name: "the file equals main's", state: "pushed", line: "In Git · on main", arrange: func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
		}},
		{name: "main has a newer one", state: "pushed", line: "In Git · main has a newer version", arrange: func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
			r.colleague("digest", v2)
			r.fetch()
		}},
		{name: "committed here", state: "idle", line: "In Git · committed here, not on main yet", arrange: func(r *rig) {
			r.commit("digest", v1)
			r.confirm("digest", v1)
			r.run(Request{})
		}},
		{name: "anything else", state: "pushed", line: "In Git · not on main", banner: notOnMainYet(), confirmPushes: true,
			arrange: func(r *rig) {
				r.save("digest", v1)
				r.run(Request{})
				r.edit("digest", v2)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			tc.arrange(r)
			got := r.wantLine("digest", tc.line)
			p := r.row("digest")
			all, err := r.d.ListAutomations(db.AutomationFilter{})
			require.NoError(t, err)
			folder, err := r.d.LiveFolderByPath(context.Background(), r.d, r.work)
			require.NoError(t, err)
			assert.Equal(t, RecipeStatus{
				Path: r.path("digest"), WorkbenchID: r.wb, FolderID: folder.ID, FolderName: "work",
				AutomationID: all[0].ID, Name: "digest", Op: "write", State: tc.state, Generation: p.Generation, Synced: p.Synced,
				MainBranch: "main", Line: tc.line, RowLine: tc.rowLine, Banner: tc.banner,
				ConfirmPushes: tc.confirmPushes, NeedsNotice: tc.notice,
			}, got)
			require.NoError(t, r.d.MarkAutomationPushNotified(p, rigNow))
			assert.False(t, r.wantLine("digest", tc.line).NeedsNotice, "told once")
		})
	}
}

func TestGitStatus_SaysWhetherTheFolderFollowed(t *testing.T) {
	t.Parallel()
	r := newStepRig(t, "work")
	r.save("digest", v1)
	r.crashAt("written")
	r.wantSynced(false)
	s := r.status("digest")
	require.NotNil(t, s)
	assert.Equal(t, db.PushPushed, s.State)
	assert.False(t, s.Synced, "pushed, its step still to come")

	r.run(Request{})
	r.wantSynced(true)
	s = r.status("digest")
	require.NotNil(t, s)
	assert.Equal(t, db.PushPushed, s.State)
	assert.True(t, s.Synced)
}

func TestMainName(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "trunk")
	name := func(folder string) string {
		return MainName(context.Background(), r.root, workbenchgit.Options{Folder: folder})
	}
	fresh := r.folder("fresh", "trunk")
	assert.Equal(t, "main", name(fresh), "never fetched")

	gitIn(t, r.root, "clone", "-q", r.origin, "clone")
	assert.Equal(t, "trunk", name(filepath.Join(r.root, "clone")), "what the clone says")

	r.save("digest", v1)
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Equal(t, "trunk", name(r.work), "what the server named last")
	gitIn(t, r.work, "update-ref", "-d", "refs/remotes/origin/trunk")
	assert.Equal(t, "trunk", name(r.work), "nothing to compare with, but the server named it")

	assert.Equal(t, "main", name(filepath.Join(r.root, "nowhere")), "a name that cannot be read")
}

func TestGitStatus_TextsNameTheRealBranch(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "trunk")
	r.save("digest", v1)
	r.run(Request{})
	assert.Equal(t, "trunk", r.wantLine("digest", "In Git · on trunk").MainBranch)
	r.setState("digest", db.PushRefusedRemote, "")
	s := r.wantLine("digest", "In Git · not on trunk")
	assert.Equal(t, "work does not accept pushes to trunk", s.Banner.Title)
	r.edit("digest", v2)
	r.dropRow("digest")
	assert.Equal(t, "This version is not on trunk. Confirm it to push it.", r.wantLine("digest", "In Git · not on trunk").Banner.Text)
}

func TestGitStatus_EditedOutsideAsksForConfirmation(t *testing.T) {
	t.Parallel()
	for state, arrange := range map[string]func(*rig){
		"": func(r *rig) {
			r.commit("other", v1) // an ordinary commit gives the folder a main to compare with
			r.confirm("digest", v1)
			r.dropRow("digest")
		},
		db.PushPushed: func(r *rig) {
			r.save("digest", v1)
			r.run(Request{})
		},
		db.PushIdle: func(r *rig) {
			r.commit("digest", v1)
			r.confirm("digest", v1)
			r.run(Request{})
		},
	} {
		t.Run("row "+state, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			arrange(r)
			r.edit("digest", v2)
			s := r.wantLine("digest", "In Git · not on main")
			assert.Equal(t, state, s.State)
			assert.Equal(t, notOnMainYet(), s.Banner)
			assert.True(t, s.ConfirmPushes)
			assert.Empty(t, s.RowLine, "the list row stays quiet")
			assert.False(t, s.NeedsNotice)
		})
	}
}

// stop leaves the automation waiting for the owner's confirmation, as an edit
// of what its approval covers does.
func (r *rig) stop(slug string) {
	r.t.Helper()
	_, err := r.d.Exec(`UPDATE automations SET approval_hash = 'edited' WHERE path = ?`, r.path(slug))
	require.NoError(r.t, err)
}

// The app adds "Then it goes to main." to "Needs your confirmation" where
// confirming pushes, and shows a queue's banner below it.
func TestGitStatus_StoppedAutomationKeepsItsBanner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.stop("digest")
	for _, state := range []string{db.PushPending, db.PushWaitingNetwork, db.PushRefusedHook, db.PushConflict, db.PushRefusedRemote, db.PushRefusedSetup} {
		r.setState("digest", state, "")
		s := r.status("digest")
		require.NotNil(t, s, state)
		assert.False(t, s.ConfirmPushes, state)
		assert.Equal(t, state != db.PushPending && state != db.PushWaitingNetwork, s.Banner != nil, state)
	}
	r.setState("digest", db.PushPending, "")
	r.run(Request{})
	assert.False(t, r.wantLine("digest", "In Git · on main").ConfirmPushes)
	r.edit("digest", v3)
	s := r.wantLine("digest", "In Git · not on main")
	assert.True(t, s.ConfirmPushes)
	assert.Equal(t, notOnMainYet(), s.Banner)
	r.commit("digest", v3)
	assert.False(t, r.wantLine("digest", "In Git · committed here, not on main yet").ConfirmPushes)
	r.edit("digest", v1)
	r.colleague("digest", v2)
	r.fetch()
	assert.False(t, r.wantLine("digest", "In Git · main has a newer version").ConfirmPushes)
}

// deletedWhileLocal deletes a pushed recipe in a folder that is Only on This
// Mac; the row is idle.
func (r *rig) deletedWhileLocal(slug, text string) {
	r.t.Helper()
	r.save(slug, text)
	r.run(Request{})
	r.onlyOnThisMac()
	r.queueDelete(slug, false)
	r.run(Request{})
	r.wantState(slug, db.PushIdle)
}

func TestGitStatus_IdleDeletionStaysInList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deletedWhileLocal("digest", v1)
	assert.Nil(t, r.status("digest"), "the folder is Only on This Mac")
	r.inGitAgain()
	s := r.wantLine("digest", "In Git · not on main")
	assert.Equal(t, &Banner{Title: "Deletion not pushed to main", Text: "This folder was Only on This Mac when you deleted it.",
		Buttons: []string{"restore", "try_again"}}, s.Banner)
	assert.Equal(t, "Deleted here, still on main", s.RowLine)
	assert.True(t, s.Deleted)
	assert.False(t, s.NeedsNotice)
	assert.Zero(t, s.AutomationID)
	assert.Equal(t, "digest", s.Name, "a text that does not parse is listed by its file")

	r.edit("digest", v2)
	assert.Nil(t, r.status("digest"), "the file is back: the next scan lists it")
	require.NoError(t, os.Remove(r.path("digest")))
	r.colleague("digest", "")
	r.fetch()
	assert.Nil(t, r.status("digest"), "main has no such recipe")
}

// The folder may have left the bench or moved when the deletion stopped.
func TestGitStatus_IdleDeletionOfAnotherReason(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deletedWhileLocal("digest", v1)
	r.inGitAgain()
	r.setState("digest", db.PushIdle, "The folder is no longer at its path.")
	assert.Equal(t, &Banner{Title: "Deletion not pushed to main", Text: "The deletion was not sent.",
		Buttons: []string{"restore", "try_again"}}, r.wantLine("digest", "In Git · not on main").Banner)
}

// Restore while git push sends the deletion, and the run dies before it can
// record that: the row is an idle write and main lost the recipe. A
// colleague's deletion of a pushed recipe looks the same but for the state.
func TestGitStatus_RestoredWhileTheDeletionWentOut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	r.colleague("digest", "")
	r.fetch()
	for state, line := range map[string]string{
		db.PushIdle:   "In Git · not on main",
		db.PushPushed: "In Git · main has a newer version",
	} {
		r.setState("digest", state, "")
		s := r.wantLine("digest", line)
		assert.Nil(t, s.Banner)
		assert.False(t, s.ConfirmPushes)
		assert.False(t, s.NeedsNotice)
		assert.Empty(t, s.RowLine)
	}
}

func TestGitStatus_DeletedRecipeStaysUntilSettled(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", realRecipe("Morning mail", "one"))
	r.run(Request{})
	r.queueDelete("digest", false)
	assert.Nil(t, r.status("digest"), "pending: simply gone")
	r.setState("digest", db.PushWaitingNetwork, "")
	assert.Nil(t, r.status("digest"))
	for _, tc := range []struct {
		state, detail, line string
		banner              Banner
	}{
		{db.PushRefusedHook, "", "In Git · not on main", Banner{Title: "Deletion not pushed to main",
			Text: "The repository's check refused it.", Buttons: []string{"restore", "try_again"}}},
		{db.PushRefusedHook, findings, "In Git · not on main", Banner{Title: "Deletion not pushed to main", Tooltip: findings,
			Text: "The repository's check said:\n.watchtower/automations/digest.md:3: email address", Buttons: []string{"restore", "try_again"}}},
		{db.PushConflict, "", "In Git · differs from main", Banner{Title: "Also changed on main",
			Text: "You deleted it here.", Buttons: []string{"compare"}}},
		{db.PushRefusedRemote, "", "In Git · not on main", Banner{Title: "work does not accept pushes to main",
			Text: "You deleted it here.", Buttons: []string{"project_setup"}}},
		{db.PushRefusedSetup, "no identity", "In Git · not on main", Banner{Title: "Could not push to main",
			Text: "no identity.", Tooltip: "no identity", Buttons: []string{"try_again"}}},
	} {
		r.setState("digest", tc.state, tc.detail)
		s := r.wantLine("digest", tc.line)
		assert.Equal(t, &tc.banner, s.Banner, tc.state)
		assert.Equal(t, "Deleted here, still on main", s.RowLine)
		assert.Equal(t, "Morning mail", s.Name)
		assert.Equal(t, db.PushOpDelete, s.Op)
		assert.True(t, s.Deleted)
		assert.True(t, s.NeedsNotice)
	}
	r.setState("digest", db.PushPending, "")
	r.run(Request{})
	r.wantState("digest", db.PushPushed)
	assert.Nil(t, r.status("digest"))
}

func TestGitStatus_MainMovedIsNotAnEdit(t *testing.T) {
	t.Parallel()
	const newer = "In Git · main has a newer version"
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	r.colleague("digest", v2)
	r.wantLine("digest", "In Git · on main") // as this Mac knows it
	r.fetch()
	s := r.wantLine("digest", newer)
	assert.Nil(t, s.Banner)
	assert.False(t, s.ConfirmPushes)

	// The same recipe as any clone has it, never pushed by the app.
	require.NoError(t, os.Remove(r.path("digest")))
	gitIn(t, r.work, "pull", "-q", "origin", "main")
	r.dropRow("digest")
	r.wantLine("digest", "In Git · on main")
	r.colleague("digest", v3)
	r.fetch()
	assert.Nil(t, r.wantLine("digest", newer).Banner)
	r.colleague("digest", "")
	r.fetch()
	r.wantLine("digest", newer)
}

func TestGitStatus_CommittedOnBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	gitIn(t, r.work, "switch", "-q", "-c", "work")
	r.commit("digest", v2)
	r.confirm("digest", v2)
	r.run(Request{})
	r.wantState("digest", db.PushIdle)
	s := r.wantLine("digest", "In Git · committed here, not on main yet")
	assert.Nil(t, s.Banner)
	assert.False(t, s.ConfirmPushes)
	assert.Equal(t, v1, r.onMain("digest"))
}

func TestGitStatus_HookFindingsNameTheFile(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	long := "digest.md:9: " + strings.Repeat("я", 300)
	for _, tc := range []struct {
		name, detail string
		lines        []string
	}{
		{"named, the first three", "start\ndigest.md:1: a\nadvice\n a/digest.md:2: b\n" + long + "\ndigest.md:4: d\nend",
			[]string{"digest.md:1: a", "a/digest.md:2: b", string([]rune(long)[:200])}},
		{"another recipe's name ends the same", "my-digest.md:1: a\nx\ndigest.md:2: b\ndigest.mdx: c\ny", []string{"digest.md:2: b"}},
		{"none, the last three", "one\ntwo\n\nmy-digest.md:3\nfour\n", []string{"two", "my-digest.md:3", "four"}},
	} {
		r.setState("digest", db.PushRefusedHook, tc.detail)
		b := r.wantLine("digest", "In Git · not on main").Banner
		assert.Equal(t, "The repository's check said:\n"+strings.Join(tc.lines, "\n"), b.Text, tc.name)
		assert.Equal(t, strings.TrimSpace(tc.detail), b.Tooltip, tc.name)
	}
	r.setState("digest", db.PushRefusedHook, " \n")
	b := r.wantLine("digest", "In Git · not on main").Banner
	assert.Equal(t, "The repository's check refused it.", b.Text)
	assert.Empty(t, b.Tooltip)
}

func TestGitStatus_NoLineOutsideInGit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	for _, a := range []db.Automation{
		{Slug: "mine", Scope: "personal", Path: filepath.Join(r.root, "automations", "mine.md")},
		{Slug: "inbox", Scope: "personal", Origin: db.OriginBuiltin, BuiltinID: "inbox", Path: "builtin/inbox.md"},
	} {
		a.Name, a.TriggerKind, a.RecipeText, a.ContentHash, a.ApprovalHash = a.Slug, "manual", v1, "c", "h"
		_, err := r.d.UpsertAutomationIndex(a)
		require.NoError(t, err)
	}
	only := r.statuses()
	require.Len(t, only, 1)
	assert.Equal(t, r.path("digest"), only[0].Path)

	r.setState("digest", db.PushRefusedHook, "")
	r.onlyOnThisMac()
	assert.Empty(t, r.statuses(), "only on this Mac")
	r.inGitAgain()
	require.Len(t, r.statuses(), 1)
	r.leaveBench()
	assert.Empty(t, r.statuses(), "off the bench")

	plain := filepath.Join(r.root, "plain")
	require.NoError(t, os.MkdirAll(plain, 0o755))
	r.approveIn(r.bench("plain", plain), plain, "digest", v1, true)
	assert.Empty(t, r.statuses(), "not a repository")

	r = newRig(t)
	gitIn(t, r.work, "remote", "remove", "origin")
	r.save("digest", v1)
	r.run(Request{})
	assert.Empty(t, r.statuses(), "no origin")
}

func TestGitStatus_OneBrokenFolderDoesNotHideTheOthers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	other := r.folder("other", "main")
	wb := r.bench("other", other)
	r.approveIn(wb, other, "refused", v1, true)
	r.approveIn(wb, other, "settled", v1, true)
	_, err := r.d.Exec(`UPDATE automation_pushes SET state = CASE path WHEN ? THEN 'refused_hook' ELSE 'pushed' END WHERE workbench_id = ?`,
		recipeIn(other, "refused"), wb)
	require.NoError(t, err)
	writeFile(t, filepath.Join(other, ".git/config"), "[broken", 0o644)

	all := r.statuses()
	require.Len(t, all, 2, "%+v", all)
	assert.Equal(t, recipeIn(other, "refused"), all[0].Path, "what its row says needs no git")
	assert.Equal(t, "In Git · not on main", all[0].Line)
	assert.Equal(t, "In Git · on main", all[1].Line)
}

// snapshot is every file below dir with its size and time.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	require.NoError(t, filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			fmt.Fprintln(&out, path, info.Size(), info.ModTime().UnixNano())
		}
		return err
	}))
	return out.String()
}

// git-status runs on every refresh of the list: it asks no server, writes
// nothing, and more recipes do not mean more git calls.
func TestGitStatus_NoNetworkCall(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	r.offline()
	var mu sync.Mutex
	var calls []string
	r.runner.GitOptions = func(string) workbenchgit.Options {
		return workbenchgit.Options{Run: func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
			mu.Lock()
			calls = append(calls, args[0])
			mu.Unlock()
			return workbenchgit.DefaultRunner()(ctx, dir, stdin, name, args...)
		}}
	}
	for path, text := range map[string]string{r.path("digest"): v1, filepath.Join(r.work, "README"): "acme\n"} {
		writeFile(t, path, text, 0o644) // a new time, which an index refresh would record
	}
	before, row := snapshot(t, r.work), r.row("digest")
	r.wantLine("digest", "In Git · on main")
	assert.Equal(t, before, snapshot(t, r.work))
	assert.Equal(t, row, r.row("digest"))
	for _, network := range []string{"fetch", "ls-remote", "push"} {
		assert.NotContains(t, calls, network)
	}
	one := len(calls)
	t.Logf("git calls of one folder: %d %v", one, calls)

	for i := range 5 {
		r.edit(fmt.Sprintf("more-%d", i), v2)
		r.confirm(fmt.Sprintf("more-%d", i), v2)
		r.dropRow(fmt.Sprintf("more-%d", i))
	}
	calls = nil
	assert.Len(t, r.statuses(), 6)
	assert.Len(t, calls, one)
}

// newPartial is newStepRig whose folder is a clone that leaves what filter
// names on origin; main got theirs since, the folder holds mine.
func newPartial(t *testing.T, filter string) *rig {
	t.Helper()
	r := newStepRig(t, "main")
	r.colleague("digest", mine)
	gitIn(t, r.origin, "config", "uploadpack.allowFilter", "true")
	gitIn(t, r.origin, "config", "uploadpack.allowAnySHA1InWant", "true")
	r.work = filepath.Join(r.root, "partial")
	gitIn(t, r.root, "clone", "-q", "--filter="+filter, "file://"+r.origin, r.work)
	r.wb = r.bench("partial", r.work)
	r.colleague("digest", theirs)
	return r
}

// A partial clone fetches what it lacks when a command asks for it: looking
// must not.
func TestGitStatus_PartialCloneFetchesNothing(t *testing.T) {
	t.Parallel()
	for filter, line := range map[string]string{"blob:none": "In Git · main has a newer version", "tree:0": ""} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			r := newPartial(t, filter)
			r.own(newest)
			r.fetch()
			r.setState("digest", db.PushConflict, "")
			objects := filepath.Join(r.work, ".git/objects")
			before, row := snapshot(t, objects), r.row("digest")

			r.wantLine("digest", "In Git · differs from main")
			_, err := Compare(context.Background(), r.runner, r.path("digest"))
			require.ErrorIs(t, err, workbenchgit.ErrNotOnThisMac)
			require.ErrorContains(t, err, "main's version of this recipe is not on this Mac")
			shown := Shown{MainBlob: r.blob(theirs), Generation: row.Generation}
			require.ErrorIs(t, r.runner.KeepMine(context.Background(), r.path("digest"), shown), workbenchgit.ErrNotOnThisMac)
			require.ErrorIs(t, r.runner.TakeMain(context.Background(), r.path("digest"), shown), workbenchgit.ErrNotOnThisMac)
			assert.Equal(t, newest, r.onDisk())
			assert.Equal(t, row, r.row("digest"))

			r.dropRow("digest")
			r.edit("digest", mine)
			if line == "" {
				assert.Nil(t, r.status("digest"), "main is not known here")
			} else {
				r.wantLine("digest", line)
			}
			assert.Equal(t, before, snapshot(t, objects))

			// The command the text names brings it.
			r.edit("digest", newest)
			r.save("digest", newest)
			r.setState("digest", db.PushConflict, "")
			command := err.Error()[strings.Index(err.Error(), "git -C "):]
			require.NoError(t, exec.Command("/bin/sh", "-c", command).Run(), command)
			c := r.compared()
			require.NotNil(t, c.MainText)
			assert.Equal(t, theirs, *c.MainText)
		})
	}
}

// A full clone that lost an object says why main is not known. Not parallel:
// it reads the process's log.
func TestGitStatus_DamagedCloneIsLogged(t *testing.T) {
	r := newRig(t)
	r.save("digest", v1)
	r.run(Request{})
	r.dropRow("digest")
	r.wantLine("digest", "In Git · on main")
	r.colleague("digest", v2)
	r.fetch()
	tree := gitIn(t, r.work, "rev-parse", "origin/main^{tree}")
	require.NoError(t, os.Remove(filepath.Join(r.work, ".git/objects", tree[:2], tree[2:])))

	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	assert.Nil(t, r.status("digest"))
	assert.Contains(t, logged.String(), workbenchgit.ErrNotOnThisMac.Error())
	assert.Contains(t, logged.String(), "ls-tree", "git's own words are kept")
}

// The caller may be an agent that must not get main's text, and it sees the
// log: no line of a comparison holds the command that prints that text. Not
// parallel: it reads the process's log.
func TestGitStatus_CompareLogsNoCommand(t *testing.T) {
	r := newPartial(t, "blob:none")
	r.own(newest)
	r.fetch()
	r.setState("digest", db.PushConflict, "")

	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	_, err := Compare(context.Background(), r.runner, r.path("digest"))
	require.ErrorIs(t, err, workbenchgit.ErrNotOnThisMac)
	assert.Contains(t, logged.String(), r.path("digest"))
	assert.NotContains(t, logged.String(), "cat-file")
	assert.NotContains(t, logged.String(), r.blob(theirs))
}

// The push that finds the conflict is on the network: it brings main's text
// for the comparison.
func TestPush_ConflictInAPartialCloneCanBeCompared(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"blob:none", "tree:0"} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			r := newPartial(t, filter)
			r.own(newest)
			r.run(Request{})
			r.wantState("digest", db.PushConflict)
			r.offline()
			c := r.compared()
			require.NotNil(t, c.MainText)
			assert.Equal(t, theirs, *c.MainText)
			require.NoError(t, r.takeMain())
			assert.Equal(t, theirs, r.onDisk())
		})
	}
}

// One recipe that cannot be read says nothing about the others.
func TestGitStatus_UnreadableRecipeHidesOnlyItself(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, slug := range []string{"digest", "locked", "mail"} {
		r.save(slug, v1)
	}
	r.run(Request{})
	require.NoError(t, os.Chmod(r.path("locked"), 0))
	r.wantLine("digest", "In Git · on main")
	r.wantLine("mail", "In Git · on main")
}

// Without main known here the queue still has something to say, by the usual
// name.
func TestGitStatus_MainIsNotKnownYet(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gitIn(t, r.work, "update-ref", "-d", "refs/remotes/origin/main")
	r.save("digest", v1)
	assert.Equal(t, "main", r.wantLine("digest", "In Git · pushing to main…").MainBranch)
	r.dropRow("digest")
	assert.Nil(t, r.status("digest"))
}

// The Desktop's tests decode these files: -update writes them.
func TestGitStatus_Sample(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, slug := range []string{"edited", "mail", "on-main", "refused", "removed", "conflict"} {
		r.save(slug, realRecipe(slug, "one"))
	}
	r.run(Request{})
	r.edit("edited", realRecipe("edited", "two"))
	r.dropRow("edited")
	r.queueDelete("removed", false)
	r.setState("removed", db.PushRefusedHook, "")
	r.setState("refused", db.PushRefusedHook, "refused.md:3: email address")
	r.setState("conflict", db.PushConflict, "")
	r.save("mail", realRecipe("mail", "two"))
	r.sample("git-status.json", map[string]any{"recipes": r.statuses()})

	r.save("conflict", realRecipe("conflict", "two"))
	r.setState("conflict", db.PushConflict, "")
	c, err := Compare(context.Background(), r.runner, r.path("conflict"))
	require.NoError(t, err)
	r.sample("compare.json", c)
}

func (r *rig) sample(name string, v any) {
	t := r.t
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	got := strings.ReplaceAll(string(data), r.work, "/work/acme-app") + "\n"
	got = strings.ReplaceAll(got, `"folder_name": "work"`, `"folder_name": "acme-app"`)
	file := filepath.Join("testdata", name)
	if *updateSample {
		writeFile(t, file, got, 0o644)
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

// realRecipe is one that runs; its approval covers the script, not the name.
func realRecipe(name, script string) string {
	return "---\nname: " + name + "\ntrigger:\n  schedule: \"0 9 * * *\"\npermissions:\n  - llm:light\noutputs: [inbox]\n---\nSample\n\n```js\n" +
		script + "\n```\n"
}
