package coach

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// Copilot's destinations (register_test.go registers the module).
const (
	copilotSkillUser    = "skill_user:copilot"
	copilotSkillRepo    = "skill_repo:copilot"
	copilotInstructions = "instructions_repo:copilot"
)

func TestModuleDest_Classes(t *testing.T) {
	// Every name of the built-in tables is itself, never a module destination.
	for name := range chatDestinations {
		_, _, ok := moduleDestOf(name)
		assert.False(t, ok, name)
		assert.Equal(t, name, destClass(name))
	}
	for name := range repoDestinations {
		_, _, ok := moduleDestOf(name)
		assert.False(t, ok, name)
	}
	for name, want := range map[string]string{copilotSkillUser: moduleSkillUser, copilotSkillRepo: moduleSkillRepo,
		copilotInstructions: moduleInstructionsRepo} {
		class, h, ok := moduleDestOf(name)
		require.True(t, ok, name)
		assert.Equal(t, want, class, name)
		assert.Equal(t, "copilot", h, name)
		assert.Equal(t, "copilot", AgentFor(name), "measured on Copilot sessions")
		assert.False(t, textDestinations[name], "%s is never a weekly destination", name)
	}
	assert.True(t, isChatDest(copilotSkillUser))
	assert.True(t, isGlobalDest(copilotSkillUser))
	assert.False(t, isRepoDest(copilotSkillUser))
	for _, name := range []string{copilotSkillRepo, copilotInstructions} {
		assert.True(t, isRepoDest(name), name)
		assert.False(t, isGlobalDest(name), name)
		assert.False(t, isChatDest(name), name)
		assert.True(t, IsRepoDestination(name), name)
	}
	assert.True(t, isSkillDest(copilotSkillUser))
	assert.True(t, isSkillDest(copilotSkillRepo))
	assert.False(t, isSkillDest(copilotInstructions))
	assert.True(t, isCreatableRepoDest(copilotInstructions))
	assert.False(t, isCreatableRepoDest(copilotSkillRepo))
	for _, unknown := range []string{"skill_user:nobody", "skill_user", "instructions_repo:", "x:copilot"} {
		_, _, ok := moduleDestOf(unknown)
		assert.False(t, ok, unknown)
	}
	assert.Equal(t, []string{copilotInstructions}, ModuleInstructionDests())
	assert.Contains(t, ModuleSkillKinds(), ModuleSkills{Harness: "copilot", User: copilotSkillUser, Repo: copilotSkillRepo,
		RepoDir: ".github/skills"})
	for _, name := range []string{copilotSkillUser, copilotSkillRepo, copilotInstructions} {
		assert.Equal(t, BudgetOf(DestClaudeSkillUser, "abc"), BudgetOf(name, "abc"), name)
	}
}

// envOf is a Getenv holding one variable.
func envOf(name, value string) func(string) string {
	return func(k string) string {
		if k == name {
			return value
		}
		return ""
	}
}

func TestModuleDest_UserSkillPaths(t *testing.T) {
	home := t.TempDir()
	// The process's own variable never reaches a facet: only Env.Getenv does.
	t.Setenv("COPILOT_HOME", t.TempDir())
	e := Env{Home: home}
	assert.Equal(t, []string{filepath.Join(home, ".copilot", "skills")}, ModuleUserSkillDirs(e, "copilot"))
	_, err := userFileOf(e, copilotSkillUser, "a")
	require.ErrorIs(t, err, errSkillNotFound, "a missing skill is never created")
	_, ok := ModuleSkillPath(e, "copilot", "a")
	assert.False(t, ok)

	p := filepath.Join(home, ".copilot", "skills", "a", "SKILL.md")
	writeFile(t, p, "Body.\n")
	u, err := userFileOf(e, copilotSkillUser, "a")
	require.NoError(t, err)
	assert.Equal(t, p, u.path)
	got, ok := ModuleSkillPath(e, "copilot", "a")
	require.True(t, ok)
	assert.Equal(t, p, got)

	// A skill name never leaves its skills folder.
	for _, bad := range []string{"../../x", "..", "a/b"} {
		_, err := userFileOf(e, copilotSkillUser, bad)
		require.ErrorIs(t, err, errBadSkillName, bad)
	}

	// An absolute $COPILOT_HOME is the Copilot home; a relative one is not.
	own := t.TempDir()
	ownHome := Env{Home: home, Getenv: envOf("COPILOT_HOME", own)}
	assert.Equal(t, []string{filepath.Join(own, "skills")}, ModuleUserSkillDirs(ownHome, "copilot"))
	_, err = userFileOf(ownHome, copilotSkillUser, "a")
	require.ErrorIs(t, err, errSkillNotFound, "the ~/.copilot copy is not Copilot's under its own home")
	_, err = (&Applier{Home: home, Getenv: ownHome.Getenv}).readCurrent(db.CoachProposal{Destination: copilotSkillUser, Skill: "a"})
	require.ErrorIs(t, err, errSkillNotFound, "the Applier reads the same seam")
	rel := Env{Home: home, Getenv: envOf("COPILOT_HOME", "rel")}
	assert.Equal(t, []string{filepath.Join(home, ".copilot", "skills")}, ModuleUserSkillDirs(rel, "copilot"))

	// A symlinked ~/.copilot (dotfiles) is followed; a symlinked skills
	// folder below it is refused.
	dot := t.TempDir()
	linked := t.TempDir()
	require.NoError(t, os.Symlink(dot, filepath.Join(linked, ".copilot")))
	writeFile(t, filepath.Join(dot, "skills", "a", "SKILL.md"), "Body.\n")
	a := &Applier{Home: linked}
	cur, err := a.readCurrent(db.CoachProposal{Destination: copilotSkillUser, Skill: "a"})
	require.NoError(t, err)
	assert.Equal(t, "Body.\n", cur.Text)
	moved := filepath.Join(t.TempDir(), "skills")
	require.NoError(t, os.Rename(filepath.Join(dot, "skills"), moved))
	require.NoError(t, os.Symlink(moved, filepath.Join(dot, "skills")))
	_, err = a.readCurrent(db.CoachProposal{Destination: copilotSkillUser, Skill: "a"})
	require.ErrorIs(t, err, errUnsafeFile)

	// A user skill has no per-workbench text.
	_, err = (&Applier{Home: home}).readCurrent(db.CoachProposal{Destination: copilotSkillUser, Skill: "a", WorkbenchID: 3})
	require.Error(t, err)
}

// A Copilot user skill: proposed from the chat, written only by Accept, put
// back by Rollback; an edit by the owner in between makes either refuse.
func TestModuleDest_UserSkillAcceptRollback(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	p := filepath.Join(a.Home, ".copilot", "skills", "a", "SKILL.md")
	writeFile(t, p, "Read the plan.\n")
	edit := chatEdit()
	edit.Destination = copilotSkillUser

	prop, err := ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.NoError(t, err)
	assert.Equal(t, copilotSkillUser, prop.Destination, "the name round-trips through the store")
	id, err := d.InsertChatCoachProposal(prop, nil, applyNow)
	require.NoError(t, err)
	assert.Equal(t, copilotSkillUser, proposal(t, d, id).Destination)
	assert.Equal(t, "Read the plan.\n", readFile(t, p), "a stored proposal changes nothing")

	// The owner edits the skill before Accept: Accept writes nothing and the
	// proposal is superseded (it was made for another text).
	writeFile(t, p, "Read the plan.\nOwner's line.\n")
	require.Error(t, a.acceptErr(id, ""))
	assert.Equal(t, "superseded", proposal(t, d, id).Status)
	assert.Equal(t, "Read the plan.\nOwner's line.\n", readFile(t, p))

	writeFile(t, p, "Read the plan.\n")
	edit.Replace = "Check the board first."
	prop, err = ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.NoError(t, err)
	id, err = d.InsertChatCoachProposal(prop, nil, applyNow)
	require.NoError(t, err)
	require.NoError(t, a.acceptErr(id, ""))
	assert.Equal(t, "Read the plan.\nCheck the board first.", readFile(t, p))

	// An edit after Accept: Rollback refuses unless forced.
	writeFile(t, p, "Read the plan.\nCheck the board first.\nMore.\n")
	_, err = a.Rollback(id, false)
	require.Error(t, err)
	assert.Equal(t, "accepted", proposal(t, d, id).Status)
	writeFile(t, p, "Read the plan.\nCheck the board first.")
	_, err = a.Rollback(id, false)
	require.NoError(t, err)
	assert.Equal(t, "Read the plan.\n", readFile(t, p))

	// The skill gone since: the chat names it as missing.
	require.NoError(t, os.RemoveAll(filepath.Dir(p)))
	_, err = ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.ErrorIs(t, err, ErrRefused)
	assert.Equal(t, "skill a not found", err.Error())
}

// twoHomes is a fake module with two home skill folders.
type twoHomes struct{}

func (twoHomes) ID() harness.ID                            { return "twohomes" }
func (twoHomes) Info() harness.Info                        { return harness.Info{} }
func (twoHomes) Caps() harness.Caps                        { return harness.Caps{} }
func (twoHomes) Setup() harness.Setup                      { return nil }
func (twoHomes) InstructionFiles() []string                { return nil }
func (twoHomes) SkillFolders(func(string) string) []string { return []string{"~/.two/a", "~/.two/b"} }
func (twoHomes) CoachDestinations() map[string]string {
	return map[string]string{"skill_user": harness.CoachDestinationName("skill_user", "twohomes")}
}

// A skill in two of a module's home folders is refused, read and write
// alike: the agent loads both copies.
func TestModuleDest_SkillInTwoHomeFolders(t *testing.T) {
	t.Cleanup(harness.RegisterTemporary(twoHomes{}))
	d := openDBs(t)
	a := newApplier(t, d)
	dest := "skill_user:twohomes"
	one := filepath.Join(a.Home, ".two", "a", "s", "SKILL.md")
	writeFile(t, one, "Body.\n")
	cur, err := a.readCurrent(db.CoachProposal{Destination: dest, Skill: "s"})
	require.NoError(t, err)
	assert.Equal(t, "Body.\n", cur.Text)
	second := filepath.Join(a.Home, ".two", "b", "s", "SKILL.md")
	writeFile(t, second, "Body.\n")
	_, err = a.readCurrent(db.CoachProposal{Destination: dest, Skill: "s"})
	require.ErrorIs(t, err, errSkillInTwoFolders)
	edit := chatEdit()
	edit.Destination, edit.Skill = dest, "s"
	_, err = ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.ErrorIs(t, err, ErrRefused)
	assert.Equal(t, errSkillInTwoFolders.Error(), err.Error())
}

// Copilot's workbench files: .github/skills/<s>/SKILL.md (must exist) and
// .github/copilot-instructions.md (created only when .github exists).
func TestModuleDest_RepoFiles(t *testing.T) {
	d := openDBs(t)
	a, _ := repoApplier(t, d)
	folder := repoFolderWith(t, map[string]string{".github/skills/a/SKILL.md": "Read the plan.\n"})
	wb := repoWorkbench(t, d, folder)
	env := a.env()

	rel, ok := RepoRelPath(copilotSkillRepo, "a")
	require.True(t, ok)
	assert.Equal(t, ".github/skills/a/SKILL.md", rel)
	rel, ok = RepoRelPath(copilotInstructions, "")
	require.True(t, ok)
	assert.Equal(t, ".github/copilot-instructions.md", rel)
	for _, bad := range []string{"", "..", "a/b"} {
		_, ok := RepoRelPath(copilotSkillRepo, bad)
		assert.False(t, ok, bad)
		_, err := repoFileOf(folder, copilotSkillRepo, bad)
		require.ErrorIs(t, err, errBadSkillName, bad)
	}

	edit := func(dest, skill string) ChatEdit {
		e := chatEdit()
		e.Destination, e.Skill, e.WorkbenchID = dest, skill, wb
		return e
	}
	// A missing skill is refused; the instruction file is created in .github.
	_, err := ValidateChatProposal(context.Background(), d.DB, edit(copilotSkillRepo, "zzz"), env)
	require.ErrorIs(t, err, ErrRefused)
	assert.Equal(t, "skill zzz not found", err.Error())

	ins, err := ValidateChatProposal(context.Background(), d.DB, edit(copilotInstructions, ""), env)
	require.NoError(t, err)
	assert.Empty(t, ins.BeforeText)
	insID, err := d.InsertChatCoachProposal(ins, nil, applyNow)
	require.NoError(t, err)
	sk, err := ValidateChatProposal(context.Background(), d.DB, edit(copilotSkillRepo, "a"), env)
	require.NoError(t, err)
	skID, err := d.InsertChatCoachProposal(sk, nil, applyNow)
	require.NoError(t, err)
	_, err = os.Lstat(filepath.Join(folder, ".github", "copilot-instructions.md"))
	require.ErrorIs(t, err, os.ErrNotExist, "nothing written before Accept")

	require.NoError(t, a.acceptErr(skID, ""))
	assert.Equal(t, "Read the plan.\nCheck the board.", readFile(t, filepath.Join(folder, ".github", "skills", "a", "SKILL.md")))
	git(t, folder, "commit", "-qam", "skill")
	require.NoError(t, a.acceptErr(insID, ""))
	created := filepath.Join(folder, ".github", "copilot-instructions.md")
	assert.Equal(t, "Check the board.", readFile(t, created))
	fi, err := os.Stat(created)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), fi.Mode().Perm())
	// Rolled back, a created file is deleted again.
	_, err = a.Rollback(insID, false)
	require.NoError(t, err)
	_, err = os.Lstat(created)
	require.ErrorIs(t, err, os.ErrNotExist)

	// Without .github the instruction file is missing, never created with
	// its folder: the chat refuses, a reader shows it absent.
	bare := repoFolderWith(t, map[string]string{"AGENTS.md": "x\n"})
	wbBare := repoWorkbench(t, d, bare)
	e := edit(copilotInstructions, "")
	e.WorkbenchID = wbBare
	_, err = ValidateChatProposal(context.Background(), d.DB, e, env)
	require.ErrorIs(t, err, ErrRefused)
	assert.Equal(t, ".github/copilot-instructions.md not found: its folder does not exist in the workbench folder", err.Error())
	_, err = ReadText(d.DB, env, copilotInstructions, wbBare, "", "")
	assert.True(t, IsMissing(err))
	// A proposal stored while .github existed fails its Accept after the
	// folder is gone, and stays open.
	ghFolder := repoFolderWith(t, map[string]string{".github/x": "x\n"})
	wbGH := repoWorkbench(t, d, ghFolder)
	e.WorkbenchID = wbGH
	p, err := ValidateChatProposal(context.Background(), d.DB, e, env)
	require.NoError(t, err)
	id, err := d.InsertChatCoachProposal(p, nil, applyNow)
	require.NoError(t, err)
	git(t, ghFolder, "rm", "-rq", ".github")
	git(t, ghFolder, "commit", "-qm", "rm")
	err = a.acceptErr(id, "")
	require.ErrorIs(t, err, errInstructionsFolderMissing)
	assert.Equal(t, "open", proposal(t, d, id).Status)
	_, err = os.Lstat(filepath.Join(ghFolder, ".github"))
	require.True(t, errors.Is(err, os.ErrNotExist), "the coach made no folder")
}

// A module home skill folder that cannot be looked in (no permission) is a
// refusal, never "not found" and never a write beside a hidden copy.
func TestModuleDest_UnreadableSkillFolderRefuses(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 000 folder")
	}
	d := openDBs(t)
	a := newApplier(t, d)
	skills := filepath.Join(a.Home, ".copilot", "skills")
	writeFile(t, filepath.Join(skills, "a", "SKILL.md"), "Read the plan.\n")
	require.NoError(t, os.Chmod(skills, 0))
	t.Cleanup(func() { _ = os.Chmod(skills, 0o755) })

	_, err := userFileOf(a.env(), copilotSkillUser, "a")
	require.ErrorIs(t, err, errSkillFolderUnreadable)
	assert.NotErrorIs(t, err, errSkillNotFound)
	// FILES-01: a refusal names no path — neither the home nor the folder.
	noPath := func(msg string) {
		t.Helper()
		assert.NotContains(t, msg, a.Home, msg)
		assert.NotContains(t, msg, os.TempDir(), msg)
		assert.NotContains(t, msg, ".copilot", msg)
		assert.NotContains(t, msg, "/", msg)
	}
	noPath(err.Error())
	_, ok := ModuleSkillPath(a.env(), "copilot", "a")
	assert.False(t, ok)

	edit := chatEdit()
	edit.Destination = copilotSkillUser
	_, err = ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.ErrorIs(t, err, ErrRefused)
	assert.Contains(t, err.Error(), "could not be read")
	noPath(err.Error())

	// A proposal stored while the folder was readable: Accept writes nothing
	// and leaves it open.
	require.NoError(t, os.Chmod(skills, 0o755))
	prop, err := ValidateChatProposal(context.Background(), d.DB, edit, a.env())
	require.NoError(t, err)
	id, err := d.InsertChatCoachProposal(prop, nil, applyNow)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(skills, 0))
	err = a.acceptErr(id, "")
	require.ErrorIs(t, err, errSkillFolderUnreadable)
	noPath(err.Error())
	assert.Equal(t, "open", proposal(t, d, id).Status)
	require.NoError(t, os.Chmod(skills, 0o755))
	assert.Equal(t, "Read the plan.\n", readFile(t, filepath.Join(skills, "a", "SKILL.md")))
}
