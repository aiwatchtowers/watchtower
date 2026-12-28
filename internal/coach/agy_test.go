package coach

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

// The destinations of the Antigravity CLI. Its AGENTS.md and its skills in a
// workbench are files other agents read too.
const (
	agyUser      = "instructions_user:agy"
	agyRepo      = "instructions_repo:agy"
	agySkillRepo = "skill_repo:agy"
)

// Chat → Accept → Rollback over the three destinations. A silent login shell
// changes nothing: agy's folder does not depend on it.
func TestAgyCoach_ChatAcceptRollback(t *testing.T) {
	d := openDBs(t)
	const skill, added = "Read the plan.\n", "Run package tests only."
	folder := repoFolderWith(t, map[string]string{".agents/skills/a/SKILL.md": skill})
	wb := repoWorkbench(t, d, folder)
	a, _ := repoApplier(t, d)
	a.LoginEnv = func() map[string]string { return nil }
	for _, c := range []struct {
		dest, skill string
		wb          int64
		path        string
		before      string
		gone        bool // Rollback deletes the created file
	}{
		{agyUser, "", 0, filepath.Join(a.Home, ".gemini", "GEMINI.md"), "", false},
		{agyRepo, "", wb, filepath.Join(folder, "AGENTS.md"), "", true},
		{agySkillRepo, "a", wb, filepath.Join(folder, ".agents", "skills", "a", "SKILL.md"), skill, false},
	} {
		e := ocEdit(c.dest)
		e.Skill, e.WorkbenchID = c.skill, c.wb
		id := fileChat(t, d, e, a.env())
		assert.Equal(t, c.dest, proposal(t, d, id).Destination)
		assert.Equal(t, "agy", AgentFor(c.dest), "measured on agy sessions")
		require.NoError(t, a.acceptErr(id, ""), c.dest)
		text := readFile(t, c.path)
		assert.Contains(t, text, added, c.dest)
		assert.Contains(t, text, c.before, "the owner's text stays")

		_, err := a.Rollback(id, false)
		require.NoError(t, err, c.dest)
		if c.gone {
			assert.NoFileExists(t, c.path)
		} else {
			assert.Equal(t, c.before, readFile(t, c.path), c.dest)
		}
	}
	assert.NoFileExists(t, filepath.Join(a.Home, ".gemini", "AGENTS.md"), "agy does not read it")
}

// A repository's GEMINI.md is the owner's: no destination is that file, and
// writing agy's repository texts leaves it as it was, there or not.
func TestAgyCoachNeverWritesRepoGeminiMD(t *testing.T) {
	const owner = "The owner's rule for Gemini.\n"
	for _, exists := range []bool{true, false} {
		d := openDBs(t)
		files := map[string]string{"AGENTS.md": "Shared.\n", ".agents/skills/a/SKILL.md": "Read the plan.\n"}
		if exists {
			files["GEMINI.md"] = owner
		}
		folder := repoFolderWith(t, files)
		wb := repoWorkbench(t, d, folder)
		a, _ := repoApplier(t, d)
		before := folderFiles(t, folder)
		for _, c := range []struct{ dest, skill string }{{agyRepo, ""}, {agySkillRepo, "a"}, {agyUser, ""}} {
			e := ocEdit(c.dest)
			e.Skill = c.skill
			if isRepoDest(c.dest) {
				e.WorkbenchID = wb
			}
			id := fileChat(t, d, e, a.env())
			require.NoError(t, a.acceptErr(id, ""), c.dest)
			if exists {
				assert.Equal(t, owner, readFile(t, filepath.Join(folder, "GEMINI.md")), c.dest)
			} else {
				assert.NoFileExists(t, filepath.Join(folder, "GEMINI.md"), c.dest)
			}
			_, err := a.Rollback(id, false)
			require.NoError(t, err, c.dest)
		}
		assert.Equal(t, before[".agents/skills/a/SKILL.md"], readFile(t, filepath.Join(folder, ".agents", "skills", "a", "SKILL.md")))
		assert.Equal(t, before["AGENTS.md"], readFile(t, filepath.Join(folder, "AGENTS.md")))
	}
	dests := []string{DestRepoClaudeMD, DestRepoAgentsMD, DestRepoWorkflow, DestRepoClaudeSkill, DestRepoCodexSkill}
	for dest := range moduleDestinations() {
		dests = append(dests, dest)
	}
	for _, dest := range dests {
		if !isRepoDest(dest) {
			continue
		}
		rel, ok := RepoRelPath(dest, map[bool]string{true: "a"}[isSkillDest(dest)])
		require.True(t, ok, dest)
		assert.NotEqual(t, "GEMINI.md", filepath.Base(rel), dest)
	}
}

// A write that stops part-way leaves the old file whole, no temporary file
// and the proposal open, whether it stops before the temporary file, or after
// it and before the rename. Accept again finishes it.
func TestAgyCoachWriteAtomic(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	for _, c := range []struct{ dest, skill string }{{agyUser, ""}, {agyRepo, ""}, {agySkillRepo, "a"}} {
		t.Run(c.dest, func(t *testing.T) {
			d := openDBs(t)
			folder := repoFolderWith(t, map[string]string{"AGENTS.md": "Before.", ".agents/skills/a/SKILL.md": "Before."})
			a, _ := repoApplier(t, d)
			writeFile(t, filepath.Join(a.Home, ".gemini", "GEMINI.md"), "Before.")
			p := db.CoachProposal{Destination: c.dest, Skill: c.skill, BeforeText: "Before.", AfterText: "After."}
			var u userFile
			var err error
			if isRepoDest(c.dest) {
				p.WorkbenchID = repoWorkbench(t, d, folder)
				u, err = repoFileOf(folder, c.dest, c.skill)
			} else {
				u, err = userFileOf(a.env(), c.dest, c.skill)
			}
			require.NoError(t, err)
			id := propose(t, d, p)
			dir, whole := filepath.Dir(u.path), map[string]string{filepath.Base(u.path): "Before."}
			files := func() map[string]string {
				got := map[string]string{}
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				for _, e := range entries {
					if e.Type().IsRegular() && e.Name() != "README.md" {
						got[e.Name()] = readFile(t, filepath.Join(dir, e.Name()))
					}
				}
				return got
			}

			fi, err := os.Stat(dir)
			require.NoError(t, err)
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, fi.Mode()) })
			require.Error(t, a.acceptErr(id, ""))
			assert.Equal(t, whole, files())
			assert.Equal(t, "open", proposal(t, d, id).Status)
			require.NoError(t, os.Chmod(dir, fi.Mode()))

			// The new text is in the temporary file; the last look at the old
			// one fails.
			kind, stopped := u.kind.atomic(u.root), errors.New("stopped")
			kind.read = func(string) ([]byte, fs.FileMode, bool, error) {
				assert.Len(t, files(), 2, "the temporary file is beside the old one")
				return nil, 0, false, stopped
			}
			require.ErrorIs(t, writeAtomic(kind, u.path, []byte("After."), 0o600, []byte("Before."), true), stopped)
			assert.Equal(t, whole, files())

			require.NoError(t, a.acceptErr(id, ""))
			assert.Equal(t, map[string]string{filepath.Base(u.path): "After."}, files())
		})
	}
}

// A process that died between the file and the status: the next Accept writes
// the status only, and one more Accept of the decided proposal nothing.
func TestAgyCoach_KilledBeforeStatus_NextAccept(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".gemini", "GEMINI.md")
	writeFile(t, path, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: agyUser, BeforeText: "Before.", AfterText: "Before.\nAfter."})
	p := proposal(t, d, id)
	cur, err := a.readCurrent(p)
	require.NoError(t, err)
	_, err = a.writeDestination(p, cur, p.AfterText, applyNow)
	require.NoError(t, err)

	require.NoError(t, a.acceptErr(id, ""))
	assert.Equal(t, "accepted", proposal(t, d, id).Status)
	assert.Equal(t, "Before.\nAfter.", readFile(t, path))
	require.Error(t, a.acceptErr(id, ""), "decided")
	assert.Equal(t, "Before.\nAfter.", readFile(t, path))
}

// The owner's edit of GEMINI.md between the draft and Accept wins.
func TestAgyCoach_OwnerEditWins(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".gemini", "GEMINI.md")
	id := propose(t, d, db.CoachProposal{Destination: agyUser, BeforeText: "Before.", AfterText: "After."})
	writeFile(t, path, "The owner's edit.")
	require.ErrorIs(t, a.acceptErr(id, ""), ErrStale)
	assert.Equal(t, "superseded", proposal(t, d, id).Status)
	assert.Equal(t, "The owner's edit.", readFile(t, path))
}

// The owner's edit of GEMINI.md after Accept stays: Rollback refuses, and only
// his explicit force puts the text from before the proposal back, his later
// edit lost.
func TestAgyCoach_RollbackRefusedAfterOwnerEdit(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".gemini", "GEMINI.md")
	writeFile(t, path, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: agyUser, BeforeText: "Before.", AfterText: "After."})
	require.NoError(t, a.acceptErr(id, ""))
	writeFile(t, path, "After.\nThe owner's line.")

	_, err := a.Rollback(id, false)
	require.ErrorIs(t, err, ErrChangedSince)
	assert.Equal(t, "accepted", proposal(t, d, id).Status)
	assert.Equal(t, "After.\nThe owner's line.", readFile(t, path))

	_, err = a.Rollback(id, true)
	require.NoError(t, err)
	assert.Equal(t, "rolled_back", proposal(t, d, id).Status)
	assert.Equal(t, "Before.", readFile(t, path))
}

// .agents/skills is one folder for every agent that reads it: a skill edit
// proposed for one agent is not proposed, and not written, again for the
// other. Two chats that both pass validation meet at the insert.
func TestCoachSharedSkillFileOnce(t *testing.T) {
	assert.Equal(t, []string{agySkillRepo}, SameText(DestRepoCodexSkill))
	assert.Equal(t, []string{DestRepoCodexSkill}, SameText(agySkillRepo))
	const owner = "Read the plan.\n"
	files := map[string]string{".agents/skills/a/SKILL.md": owner, ".agents/skills/b/SKILL.md": owner}
	for _, order := range [][2]string{{DestRepoCodexSkill, agySkillRepo}, {agySkillRepo, DestRepoCodexSkill}} {
		d := openDBs(t)
		folder := repoFolderWith(t, files)
		wb := repoWorkbench(t, d, folder)
		a, _ := repoApplier(t, d)
		edit := func(dest, skill, line string) ChatEdit {
			e := ocEdit(dest)
			e.WorkbenchID, e.Skill, e.Replace = wb, skill, line
			return e
		}
		const line = "Run package tests only."

		// Validated before the first one is stored.
		late, err := ValidateChatProposal(context.Background(), d.DB, edit(order[1], "a", "Another rule."), a.env())
		require.NoError(t, err)
		id := fileChat(t, d, edit(order[0], "a", line), a.env())
		_, err = d.InsertChatCoachProposal(late, nil, t0, SameText(order[1])...)
		require.ErrorIs(t, err, db.ErrCoachTextBusy)

		_, err = ValidateChatProposal(context.Background(), d.DB, edit(order[1], "a", line), a.env())
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "already proposed")
		_, err = ValidateChatProposal(context.Background(), d.DB, edit(order[1], "a", "Another rule."), a.env())
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "already open for this text")
		other, err := ValidateChatProposal(context.Background(), d.DB, edit(order[1], "b", line), a.env())
		require.NoError(t, err, "another skill is another text")
		_, err = d.InsertChatCoachProposal(other, nil, t0, SameText(order[1])...)
		require.NoError(t, err)

		require.NoError(t, a.acceptErr(id, ""))
		path := filepath.Join(folder, ".agents", "skills", "a", "SKILL.md")
		after := owner + line
		assert.Equal(t, after, readFile(t, path))
		git(t, folder, "commit", "-q", "-am", "owner commits")
		stale := propose(t, d, repoProposal(order[1], wb, "a", owner, after+"\nx"))
		require.ErrorIs(t, a.acceptErr(stale, ""), ErrStale)
		assert.Equal(t, after, readFile(t, path))
	}
}

// The copies of Watchtower's own skills that integrate installs in
// .agents/skills are no more agy's to edit than Codex's.
func TestAgyCoach_PackSkillRefused(t *testing.T) {
	d := openDBs(t)
	folder := repoFolderWith(t, map[string]string{
		".agents/skills/renamed/SKILL.md": "---\nname: renamed\n" + devpack.MarkerKey + ": 1\n---\nBody.\n"})
	installed := installPlain(t, filepath.Join(folder, ".agents", "skills"), devpack.WorkbenchSkillName)
	git(t, folder, "add", "-A")
	git(t, folder, "commit", "-q", "-m", "integrate")
	wb := repoWorkbench(t, d, folder)
	a, _ := repoApplier(t, d)
	before := readFile(t, installed)
	for _, dest := range []string{DestRepoCodexSkill, agySkillRepo} {
		for _, skill := range []string{devpack.WorkbenchSkillName, "renamed"} {
			e := ocEdit(dest)
			e.WorkbenchID, e.Skill = wb, skill
			_, err := ValidateChatProposal(context.Background(), d.DB, e, a.env())
			require.ErrorIs(t, err, ErrRefused, "%s %s", dest, skill)
			assert.Contains(t, err.Error(), "is a Watchtower pack skill", dest)
		}
		id := propose(t, d, repoProposal(dest, wb, devpack.WorkbenchSkillName, before, before+"x"))
		require.ErrorIs(t, a.acceptErr(id, ""), errPackSkill, dest)
	}
	assert.Equal(t, before, readFile(t, installed))
}

// In a GitHub folder agy's two repository texts go out as a pull request.
func TestAgyCoach_PullRequest(t *testing.T) {
	d := openDBs(t)
	a, f, folder, wb := prApplier(t, d)
	before := folderFiles(t, folder)
	for _, c := range []struct{ dest, skill, rel string }{
		{agyRepo, "", "AGENTS.md"},
		{agySkillRepo, "b", ".agents/skills/b/SKILL.md"},
	} {
		require.NoError(t, a.acceptErr(propose(t, d, repoProposal(c.dest, wb, c.skill, "Before.\n", "After.\n")), ""))
		assert.Equal(t, c.rel, f.published[len(f.published)-1].Rel)
	}
	assert.Equal(t, before, folderFiles(t, folder))
}
