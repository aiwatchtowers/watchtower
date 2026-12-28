package coach

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// The harness file destinations (harnessfile.go) through the module that has
// them. The rules they share with the static destinations are tested over
// both in userfile_test.go (fileDests) and repofile_test.go.
const (
	ocUser      = "instructions_user:opencode"
	ocRepo      = "instructions_repo:opencode"
	ocSkillUser = "skill_user:opencode"
	ocSkillRepo = "skill_repo:opencode"
)

func ocEdit(dest string) ChatEdit {
	return ChatEdit{Destination: dest, Kind: "add", Replace: "Run package tests only.", Title: "Test less",
		Why: "The owner asked for it twice.", Metric: "corrections", Signal: "none", Evidence: []string{"c7"}}
}

// fileChat validates e and stores it as an open chat proposal.
func fileChat(t *testing.T, d dbs, e ChatEdit, env Env) int64 {
	t.Helper()
	p, err := ValidateChatProposal(context.Background(), d.DB, e, env)
	require.NoError(t, err, e.Destination)
	conv := newConversation(t, d)
	p.ConversationID = &conv
	id, err := d.InsertChatCoachProposal(p, nil, t0)
	require.NoError(t, err)
	return id
}

// Chat → Accept → Rollback over the four destinations: the stored name comes
// back, the text lands in the file the agent reads, and Rollback restores it
// (a created repository AGENTS.md is deleted, the owner's is left empty).
func TestHarnessFile_ChatAcceptRollback(t *testing.T) {
	d := openDBs(t)
	folder := repoFolderWith(t, map[string]string{".opencode/skills/a/SKILL.md": "Read the plan.\n"})
	wb := repoWorkbench(t, d, folder)
	a, _ := repoApplier(t, d)
	user := filepath.Join(a.Home, ".config", "opencode")
	writeFile(t, filepath.Join(user, "skills", "a", "SKILL.md"), "Read the plan.\n")
	const added = "Run package tests only."
	for _, c := range []struct {
		dest, skill string
		wb          int64
		path        string
		before      string
		gone        bool // Rollback deletes the created file
	}{
		{ocUser, "", 0, filepath.Join(user, "AGENTS.md"), "", false},
		{ocSkillUser, "a", 0, filepath.Join(user, "skills", "a", "SKILL.md"), "Read the plan.\n", false},
		{ocRepo, "", wb, filepath.Join(folder, "AGENTS.md"), "", true},
		{ocSkillRepo, "a", wb, filepath.Join(folder, ".opencode", "skills", "a", "SKILL.md"), "Read the plan.\n", false},
	} {
		e := ocEdit(c.dest)
		e.Skill, e.WorkbenchID = c.skill, c.wb
		id := fileChat(t, d, e, a.env())
		p := proposal(t, d, id)
		assert.Equal(t, c.dest, p.Destination)
		assert.Equal(t, c.wb, p.WorkbenchID, c.dest)

		r, err := a.Accept(id, "")
		require.NoError(t, err, c.dest) // the agent has no analytics: no baseline, no error
		assert.Nil(t, proposal(t, d, id).Baseline, c.dest)
		if c.wb != 0 {
			rel, _ := RepoRelPath(c.dest, c.skill)
			assert.Equal(t, rel, r.WrittenPath)
			assert.Equal(t, "main", r.WrittenBranch)
		}
		text := readFile(t, c.path)
		assert.Contains(t, text, added, c.dest)
		assert.Contains(t, text, c.before, "the owner's text stays")

		_, err = a.Rollback(id, false)
		require.NoError(t, err, c.dest)
		if c.gone {
			assert.NoFileExists(t, c.path)
		} else {
			assert.Equal(t, c.before, readFile(t, c.path), c.dest)
		}
	}
}

// sharedAgentsMD is every order of two names of a workbench's AGENTS.md.
func sharedAgentsMD() [][2]string {
	var out [][2]string
	names := []string{DestRepoAgentsMD, ocRepo, agyRepo}
	for _, first := range names {
		for _, second := range names {
			if first != second {
				out = append(out, [2]string{first, second})
			}
		}
	}
	return out
}

// A workbench has one AGENTS.md: the edit proposed for one agent is not
// proposed, and not written, a second time for the other.
func TestCoachSharedInstructionsFileOnce(t *testing.T) {
	for _, order := range sharedAgentsMD() {
		d := openDBs(t)
		const owner = "Owner's rule.\n"
		folder := repoFolderWith(t, map[string]string{"AGENTS.md": owner})
		wb := repoWorkbench(t, d, folder)
		a, _ := repoApplier(t, d)
		first, second := ocEdit(order[0]), ocEdit(order[1])
		first.WorkbenchID, second.WorkbenchID = wb, wb

		id := fileChat(t, d, first, a.env())
		_, err := ValidateChatProposal(context.Background(), d.DB, second, a.env())
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "already proposed")
		other := second
		other.Replace = "Another rule."
		_, err = ValidateChatProposal(context.Background(), d.DB, other, a.env())
		require.ErrorIs(t, err, ErrRefused)
		assert.Contains(t, err.Error(), "already open for this text")

		require.NoError(t, a.acceptErr(id, ""))
		after := owner + "Run package tests only."
		assert.Equal(t, after, readFile(t, filepath.Join(folder, "AGENTS.md")))
		git(t, folder, "commit", "-q", "-am", "owner commits")
		// Accepted, the same line for the other agent is a second copy: its
		// text differs now, so the proposal that existed before is stale.
		stale := propose(t, d, repoProposal(order[1], wb, "", owner, after+"\nx"))
		require.ErrorIs(t, a.acceptErr(stale, ""), ErrStale)
		assert.Equal(t, after, readFile(t, filepath.Join(folder, "AGENTS.md")))
	}
}

// Two chats that both pass validation before either files: the insert itself
// refuses the second name of the workbench's AGENTS.md.
func TestCoachSharedInstructionsFile_InsertRace(t *testing.T) {
	assert.Equal(t, []string{agyRepo, ocRepo}, SameText(DestRepoAgentsMD))
	assert.Equal(t, []string{agyRepo, DestRepoAgentsMD}, SameText(ocRepo))
	assert.Equal(t, []string{ocRepo, DestRepoAgentsMD}, SameText(agyRepo))
	for _, dest := range []string{ocUser, agyUser, ocSkillRepo, ocSkillUser, DestRepoClaudeMD, DestSession} {
		assert.Empty(t, SameText(dest), dest)
	}
	for _, order := range sharedAgentsMD() {
		d := openDBs(t)
		wb := repoWorkbench(t, d, repoFolderWith(t, map[string]string{"AGENTS.md": "Owner's rule.\n"}))
		a, _ := repoApplier(t, d)
		var ps [2]db.CoachProposal
		for i, dest := range order {
			e := ocEdit(dest)
			e.WorkbenchID, e.Replace = wb, []string{"One rule.", "Another rule."}[i]
			var err error
			ps[i], err = ValidateChatProposal(context.Background(), d.DB, e, a.env())
			require.NoError(t, err)
		}
		_, err := d.InsertChatCoachProposal(ps[0], nil, t0, SameText(order[0])...)
		require.NoError(t, err)
		_, err = d.InsertChatCoachProposal(ps[1], nil, t0, SameText(order[1])...)
		require.ErrorIs(t, err, db.ErrCoachTextBusy)
	}
}

// When the login shell does not answer, the folder is a guess: Accept creates
// nothing there and the card stays open, for a new file and for an edit
// drafted from a file in the moved folder. The next Accept, with an answer,
// writes the right one. A file that is in the default folder is still edited.
func TestHarnessFile_UnknownFolderCreatesNothing(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	moved := t.TempDir()
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	def := filepath.Join(a.Home, ".config", "opencode", "AGENTS.md")
	for _, before := range []string{"", "Before."} {
		if before != "" {
			writeFile(t, filepath.Join(moved, "AGENTS.md"), before)
		}
		id := propose(t, d, db.CoachProposal{Fingerprint: "fp" + before, Destination: ocUser, BeforeText: before, AfterText: "After."})
		a.LoginEnv = func() map[string]string { return nil }
		err := a.acceptErr(id, "")
		require.ErrorIs(t, err, errFolderUnknown)
		assert.NotContains(t, err.Error(), a.Home)
		assert.Equal(t, "open", proposal(t, d, id).Status)
		assert.NoDirExists(t, filepath.Dir(def))

		a.LoginEnv = func() map[string]string { return map[string]string{"OPENCODE_CONFIG_DIR": moved} }
		require.NoError(t, a.acceptErr(id, ""))
		assert.Equal(t, "After.", readFile(t, filepath.Join(moved, "AGENTS.md")))
		assert.NoFileExists(t, def)
	}

	writeFile(t, def, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: ocUser, BeforeText: "Before.", AfterText: "After it."})
	a.LoginEnv = func() map[string]string { return nil }
	require.NoError(t, a.acceptErr(id, ""))
	assert.Equal(t, "After it.", readFile(t, def))
}

// A tuning session's read and proposal of a file the guessed folder lacks are
// refusals with the reason: never "absent", never a raw error.
func TestHarnessFile_UnknownFolderRefusesTheChat(t *testing.T) {
	d := openDBs(t)
	home := t.TempDir()
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	env := Env{Home: home, LoginEnv: func() map[string]string { return nil }}
	for _, tc := range []struct{ dest, skill string }{{ocUser, ""}, {ocSkillUser, "a"}} {
		_, err := ReadText(d.DB, env, tc.dest, 0, "", tc.skill)
		require.Error(t, err, tc.dest)
		assert.True(t, IsFolderUnknown(err), tc.dest)
		assert.False(t, IsMissing(err), tc.dest)

		e := chatEdit()
		e.Destination, e.Skill, e.Kind, e.Find, e.Replace = tc.dest, tc.skill, "add", "", "Run tests."
		_, err = ValidateChatProposal(t.Context(), d.DB, e, env)
		require.ErrorIs(t, err, ErrRefused, tc.dest)
		assert.Contains(t, err.Error(), errFolderUnknown.Error())
		assert.NotContains(t, err.Error(), home)
	}
}

// The guessed folder may hold a file, or a skill, that is not the proposal's:
// another text there supersedes nothing, passes for no finished Accept, and
// Rollback, forced too, does not write over it.
func TestHarnessFile_UnknownFolderWithAnotherFile(t *testing.T) {
	for _, tc := range []struct{ dest, skill, rel string }{
		{ocUser, "", "AGENTS.md"},
		{ocSkillUser, "a", filepath.Join("skills", "a", "SKILL.md")},
	} {
		t.Run(tc.dest, func(t *testing.T) {
			d := openDBs(t)
			a := newApplier(t, d)
			moved := t.TempDir()
			t.Setenv("OPENCODE_CONFIG_DIR", "")
			t.Setenv("XDG_CONFIG_HOME", "")
			def := filepath.Join(a.Home, ".config", "opencode", tc.rel)
			path := filepath.Join(moved, tc.rel)
			writeFile(t, path, "Before.")
			answers := func() map[string]string { return map[string]string{"OPENCODE_CONFIG_DIR": moved} }
			silent := func() map[string]string { return nil }
			id := propose(t, d, db.CoachProposal{Destination: tc.dest, Skill: tc.skill, BeforeText: "Before.", AfterText: "After."})

			a.LoginEnv = silent
			for _, other := range []string{"Another file.", "After."} {
				writeFile(t, def, other)
				err := a.acceptErr(id, "")
				require.ErrorIs(t, err, errFolderUnknown)
				assert.NotContains(t, err.Error(), a.Home)
				assert.Equal(t, "open", proposal(t, d, id).Status)
				assert.Equal(t, other, readFile(t, def))
			}

			a.LoginEnv = answers
			require.NoError(t, a.acceptErr(id, ""))
			assert.Equal(t, "After.", readFile(t, path))

			a.LoginEnv = silent
			writeFile(t, def, "Another file.")
			diff, err := a.Rollback(id, true)
			require.ErrorIs(t, err, errFolderUnknown)
			assert.Empty(t, diff)
			assert.Equal(t, "Another file.", readFile(t, def))
			assert.Equal(t, "accepted", proposal(t, d, id).Status)

			a.LoginEnv = answers
			_, err = a.Rollback(id, false)
			require.NoError(t, err)
			assert.Equal(t, "Before.", readFile(t, path))
		})
	}
}

// The owner's edit between the read and the write wins, and a status write
// that fails puts the text back only while the file is still Accept's.
func TestHarnessFile_OwnerEditWins(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".config", "opencode", "AGENTS.md")
	writeFile(t, path, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: ocUser, BeforeText: "Before.", AfterText: "After."})
	p := proposal(t, d, id)
	cur, err := a.readCurrent(p)
	require.NoError(t, err)
	writeFile(t, path, "The owner's edit.")
	_, err = a.writeDestination(p, cur, "After.", applyNow)
	require.ErrorIs(t, err, ErrStale)
	require.ErrorIs(t, a.acceptErr(id, ""), ErrStale)
	assert.Equal(t, "superseded", proposal(t, d, id).Status)
	assert.Equal(t, "The owner's edit.", readFile(t, path))

	writeFile(t, path, "Before.")
	w, err := a.writeDestination(p, cur, "After.", applyNow)
	require.NoError(t, err)
	require.NoError(t, w.undo())
	assert.Equal(t, "Before.", readFile(t, path))
	w, err = a.writeDestination(p, cur, "After.", applyNow)
	require.NoError(t, err)
	writeFile(t, path, "The owner's edit.")
	require.Error(t, w.undo())
	assert.Equal(t, "The owner's edit.", readFile(t, path))
}

// A process that died between the file and the status: the next Accept
// writes only the status.
func TestHarnessFile_KilledBeforeStatus_NextAccept(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".config", "opencode", "skills", "a", "SKILL.md")
	writeFile(t, path, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: ocSkillUser, Skill: "a", BeforeText: "Before.", AfterText: "After."})
	p := proposal(t, d, id)
	cur, err := a.readCurrent(p)
	require.NoError(t, err)
	_, err = a.writeDestination(p, cur, p.AfterText, applyNow)
	require.NoError(t, err)
	require.NoError(t, a.acceptErr(id, ""))
	assert.Equal(t, "accepted", proposal(t, d, id).Status)
	assert.Equal(t, "After.", readFile(t, path))
}

// A write that cannot finish leaves the old file whole, no temporary file and
// the proposal open.
func TestHarnessFile_FailedWriteKeepsTheFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	d := openDBs(t)
	a := newApplier(t, d)
	path := filepath.Join(a.Home, ".config", "opencode", "AGENTS.md")
	writeFile(t, path, "Before.")
	id := propose(t, d, db.CoachProposal{Destination: ocUser, BeforeText: "Before.", AfterText: "After."})
	dir := filepath.Dir(path)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	require.Error(t, a.acceptErr(id, ""))
	assert.Equal(t, "open", proposal(t, d, id).Status)
	assert.Equal(t, map[string]string{"AGENTS.md": "Before."}, folderFiles(t, dir))
}

// The login shell's variables move the folder as they do for a session; a
// session's own folder, inherited by a process started in it, never is one.
func TestHarnessFile_LoginEnvMovesTheFolder(t *testing.T) {
	home, moved := t.TempDir(), t.TempDir()
	user := func(login map[string]string) string {
		return harnessFolder(t, Env{Home: home, LoginEnv: func() map[string]string { return login }}, "opencode").User
	}
	def := filepath.Join(home, ".config", "opencode")
	assert.Equal(t, def, user(map[string]string{"HOME": "/elsewhere"}))
	assert.Equal(t, moved, user(map[string]string{"OPENCODE_CONFIG_DIR": moved}))
	assert.Equal(t, filepath.Join(moved, "opencode"), user(map[string]string{"XDG_CONFIG_HOME": moved}))
	assert.Equal(t, def, user(map[string]string{"OPENCODE_CONFIG_DIR": filepath.Join(moved, "sessions", "12", "opencode")}))

	t.Setenv("XDG_CONFIG_HOME", moved) // a nil map: this process's environment
	assert.Equal(t, filepath.Join(moved, "opencode"), user(nil))
	assert.Equal(t, def, harnessFolder(t, Env{Home: home}, "opencode").User, "no seam: no environment")
}

// harnessFolder is one agent's HarnessFolders entry.
func harnessFolder(t *testing.T, e Env, agent string) HarnessFolder {
	t.Helper()
	fs := HarnessFolders(e)
	i := slices.IndexFunc(fs, func(f HarnessFolder) bool { return f.Agent == agent })
	require.GreaterOrEqual(t, i, 0, agent)
	return fs[i]
}

// Only an agent whose folder the login shell may move is a guess when the
// shell does not answer; each names its own instruction file.
func TestHarnessFolders_GuessOnlyWhereTheShellDecides(t *testing.T) {
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	e := Env{Home: t.TempDir(), LoginEnv: func() map[string]string { return nil }}
	oc, agy := harnessFolder(t, e, "opencode"), harnessFolder(t, e, "agy")
	require.ErrorIs(t, oc.Guess, errFolderUnknown)
	assert.Equal(t, "AGENTS.md", oc.InstructionsFile)
	require.NoError(t, agy.Guess)
	assert.Equal(t, HarnessFolder{Agent: "agy", User: filepath.Join(e.Home, ".gemini"), InstructionsUser: agyUser,
		InstructionsFile: "GEMINI.md"}, agy)
}

// What Accept writes to the owner's folder is in the config folder of the
// next session, which replaces the owner's for the agent. A running session
// sees a change of a file it was linked to; a file or a skills folder that is
// new comes with its next start. Accept never writes the session's folder.
func TestHarnessFile_NextSessionSeesTheEdit(t *testing.T) {
	d := openDBs(t)
	a := newApplier(t, d)
	t.Setenv("HOME", a.Home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	h, err := harness.Lookup("opencode")
	require.NoError(t, err)
	agent, ok := harness.As[harness.SessionPreparer](h)
	require.True(t, ok)
	ws := t.TempDir()
	start := func(row int64) string {
		_, err := agent.PrepareSession(t.Context(), harness.PrepareInput{Workspace: ws, DBPath: filepath.Join(ws, "acme.db"),
			Row: row, SessionID: "ses_0123456789abcdefghijABCDEF", HookBinary: "/bin/watchtower", MCPArgs: []string{"mcp"}})
		require.NoError(t, err)
		return filepath.Join(ws, "sessions", map[int64]string{1: "1", 2: "2"}[row], "opencode")
	}
	user := filepath.Join(a.Home, ".config", "opencode")
	writeFile(t, filepath.Join(user, "skills", "a", "SKILL.md"), "Before.")
	running := start(1)

	accept := func(p db.CoachProposal) { require.NoError(t, a.acceptErr(propose(t, d, p), "")) }
	accept(db.CoachProposal{Destination: ocSkillUser, Skill: "a", BeforeText: "Before.", AfterText: "After."})
	accept(db.CoachProposal{Destination: ocUser, AfterText: "Run tests.\n"})
	assert.Equal(t, "After.", readFile(t, filepath.Join(running, "skills", "a", "SKILL.md")), "linked: seen at once")
	assert.NoFileExists(t, filepath.Join(running, "AGENTS.md"), "new: not in a running session")

	next := start(2)
	assert.Equal(t, "Run tests.\n", readFile(t, filepath.Join(next, "AGENTS.md")))
	assert.Equal(t, "After.", readFile(t, filepath.Join(next, "skills", "a", "SKILL.md")))
	accept(db.CoachProposal{Destination: ocUser, BeforeText: "Run tests.\n", AfterText: "Run lint.\n"})
	assert.Equal(t, "Run lint.\n", readFile(t, filepath.Join(next, "AGENTS.md")), "the link survives the atomic write")
	fi, err := os.Lstat(filepath.Join(user, "AGENTS.md"))
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular())
}

// In a GitHub folder the repository's two go out as a pull request; the
// working copy is not written, and a failed publish leaves the card open.
func TestHarnessFile_PullRequest(t *testing.T) {
	d := openDBs(t)
	a, f, folder, wb := prApplier(t, d)
	f.state = prMerged
	before := folderFiles(t, folder)
	for _, c := range []struct {
		dest, skill, before, rel string
		create                   bool
	}{
		{ocRepo, "", "", "AGENTS.md", true},
		{ocSkillRepo, "b", "Before.\n", ".opencode/skills/b/SKILL.md", false},
	} {
		id := propose(t, d, repoProposal(c.dest, wb, c.skill, c.before, "After.\n"))
		f.publishErr = ErrBaseDiffers
		require.ErrorIs(t, a.acceptErr(id, ""), ErrBaseDiffers)
		assert.Equal(t, "open", proposal(t, d, id).Status)
		f.publishErr = nil
		require.NoError(t, a.acceptErr(id, ""))
		req := f.published[len(f.published)-1]
		assert.Equal(t, c.rel, req.Rel)
		assert.Equal(t, c.create, req.MayCreate, c.dest)
		_, err := a.Rollback(id, false)
		require.NoError(t, err)
		assert.Equal(t, c.create, f.published[len(f.published)-1].Delete, c.dest)
	}
	assert.Equal(t, before, folderFiles(t, folder))
}
