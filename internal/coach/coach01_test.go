package coach

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/prompts"
)

// coach01State is every destination the coach can write, read back as the
// owner would see it: the three global texts, the spec reviewer's additions
// and the two files under the home folder.
func coach01State(t *testing.T, d dbs, home string) map[string]string {
	t.Helper()
	g, err := d.GetOwnerInstructions()
	require.NoError(t, err)
	adds, err := d.ListPromptAdditions(prompts.SpecReview)
	require.NoError(t, err)
	state := map[string]string{
		"session": g.Session, "procedure": g.Procedure, "chat": g.Chat,
		"additions": joinAdditions(adds),
	}
	for _, name := range []string{"settings.json", "CLAUDE.md"} {
		b, err := os.ReadFile(filepath.Join(home, ".claude", name))
		require.NoError(t, err)
		state[name] = string(b)
	}
	return state
}

// COACH-01: nothing the coach proposes changes the owner's setup until the
// owner's Accept, and no destination is a repository file.
func TestCOACH01_NothingAppliedWithoutAccept(t *testing.T) {
	d := openDBs(t)
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o700))
	settings := "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(ls:*)\"\n    ]\n  }\n}\n"
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settings), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("Be kind.\n"), 0o600))
	require.NoError(t, d.SetOwnerInstruction(db.InstructionSession, "Run tests. Run lint.\nKeep commits small."))
	_, err := d.AddPromptAddition(prompts.SpecReview, "Do not flag naming choices.", 0, t0)
	require.NoError(t, err)
	// A Copilot user skill with a chat proposal stored for it (C4): a module
	// destination is as inert as a built-in one until its own Accept.
	copilotSkill := filepath.Join(home, ".copilot", "skills", "a", "SKILL.md")
	writeFile(t, copilotSkill, "Read the plan.\n")
	edit := chatEdit()
	edit.Destination = "skill_user:copilot"
	cp, err := ValidateChatProposal(context.Background(), d.DB, edit, Env{Home: home})
	require.NoError(t, err)
	copilotID, err := d.InsertChatCoachProposal(cp, nil, t0)
	require.NoError(t, err)

	before := coach01State(t, d, home)

	// The weekly pass: the model proposes a session, a chat and a prompt edit.
	gen := &countingGen{out: fixture(t, "propose_slots.json")}
	p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }, Logger: log.New(&bytes.Buffer{}, "", 0)}
	n, _, err := p.Run(context.Background(), proposeInputs())
	require.NoError(t, err)
	require.Equal(t, 3, n, "the proposals are stored")
	open, err := d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, open, 4, "the three weekly ones and the Copilot chat proposal")

	assert.Equal(t, before, coach01State(t, d, home), "a stored proposal changes no destination")
	assert.Equal(t, "Read the plan.\n", readFile(t, copilotSkill), "a stored proposal changes no destination")

	// Only Accept writes, and only its own destination.
	var chat db.CoachProposal
	for _, pr := range open {
		if pr.Destination == DestChat {
			chat = pr
		}
	}
	require.NotZero(t, chat.ID)
	require.NoError(t, (&Applier{DB: d.DB, AgentLog: d.al, Home: home, Now: func() time.Time { return applyNow }}).acceptErr(chat.ID, ""))
	after := coach01State(t, d, home)
	assert.NotEqual(t, before["chat"], after["chat"], "Accept applies the edit")
	for _, k := range []string{"session", "procedure", "additions", "settings.json", "CLAUDE.md"} {
		assert.Equal(t, before[k], after[k], "accepting one proposal leaves %s alone", k)
	}
	assert.Equal(t, "Read the plan.\n", readFile(t, copilotSkill), "accepting one proposal leaves the Copilot skill alone")

	// The Copilot proposal's own Accept writes its skill, and only it.
	require.NoError(t, (&Applier{DB: d.DB, AgentLog: d.al, Home: home, Now: func() time.Time { return applyNow }}).acceptErr(copilotID, ""))
	assert.Equal(t, cp.AfterText, readFile(t, copilotSkill))
	assert.Equal(t, after, coach01State(t, d, home), "accepting the Copilot proposal leaves the rest alone")
}

// COACH-01: the destination set is the owner's own setup; a destination that
// names a repository file is not one, and the two files the coach writes live
// under the home folder's .claude directory.
func TestCOACH01_DestinationsAreNeverRepoFiles(t *testing.T) {
	want := []string{DestClaudeMDUser, DestChat, DestProcedure, DestPromptAdd, DestSession, DestSettingsAllow}
	var got []string
	for dest := range textDestinations {
		got = append(got, dest)
	}
	sort.Strings(got)
	sort.Strings(want)
	assert.Equal(t, want, got, "adding a destination is an owner decision: update COACH-01")

	home := filepath.FromSlash("/home/owner")
	for _, path := range []string{claudeSettingsPath(home), claudeMDPath(home)} {
		assert.True(t, strings.HasPrefix(path, filepath.Join(home, ".claude")+string(filepath.Separator)), path)
	}

	// A model that names a repository file as the destination is dropped.
	// Positive control: the same reply naming a weekly destination is kept,
	// so the drops below are the destination's.
	reply := func(dest string) string {
		return `{"proposals":[{"title":"t","why":"w","destination":"` + dest + `","workbench_id":0,"prompt_id":"",` +
			`"kind":"add","find":"","replace":"Keep it short.","metric":"corrections","signal":"none","evidence":["s1","s2","s3"]}]}`
	}
	kept, err := Validate(reply(DestSession), proposeInputs())
	require.NoError(t, err)
	require.Len(t, kept, 1, "the control reply is valid")
	for _, dest := range []string{"repo_claude_md", "CLAUDE.md", ".watchtower/workflow.md", ".claude/skills/x/SKILL.md"} {
		got, err := Validate(reply(dest), proposeInputs())
		require.NoError(t, err)
		assert.Empty(t, got, dest)
	}
}

// COACH-01: the destinations a tuning chat may name are the six weekly ones
// plus five in the owner's home folders (the Claude and Codex user skills, the
// Watchtower pack overlay, ~/.codex/AGENTS.md and the Codex rules). All five
// are global: none is a per-workbench or repository text. The paths they
// resolve to are pinned by the destination tasks.
func TestCOACH01_HomeDestinationsStayUnderHome(t *testing.T) {
	home := []string{DestClaudeSkillUser, DestCodexSkillUser, DestPackOverlay, DestCodexAgentsMDUser, DestCodexRulesAllow}
	want := append([]string{DestClaudeMDUser, DestChat, DestProcedure, DestPromptAdd, DestSession, DestSettingsAllow}, home...)
	var got []string
	for dest := range chatDestinations {
		got = append(got, dest)
	}
	sort.Strings(got)
	sort.Strings(want)
	assert.Equal(t, want, got, "adding a destination is an owner decision: update COACH-01")

	for _, dest := range home {
		assert.True(t, globalDestinations[dest], dest)
		assert.False(t, textDestinations[dest], "%s is not a weekly destination", dest)
		assert.False(t, strings.HasPrefix(dest, "repo_"), dest)
	}

	// The file destinations resolve under <Home>/.claude/, <Home>/.agents/ or
	// <CodexHome>/, with and without an own CODEX_HOME.
	hdir := t.TempDir()
	under := func(path string, roots ...string) bool {
		for _, r := range roots {
			if strings.HasPrefix(path, r+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	for _, e := range []Env{{Home: hdir}, {Home: hdir, CodexHome: t.TempDir()}} {
		roots := []string{filepath.Join(hdir, ".claude"), filepath.Join(hdir, ".agents"), e.codexHome()}
		assert.True(t, under(ClaudeSkillPath(e, "x"), filepath.Join(hdir, ".claude")))
		assert.True(t, under(codexAgentsMDPath(e), e.codexHome()))
		assert.True(t, under(codexRulesPath(e), e.codexHome()))
		_, ok := CodexSkillPath(e, "x")
		assert.False(t, ok)
		for _, p := range []string{filepath.Join(e.codexHome(), "skills", "x", "SKILL.md"),
			filepath.Join(hdir, ".agents", "skills", "x", "SKILL.md")} {
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
			require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
			got, ok := CodexSkillPath(e, "x")
			require.True(t, ok)
			assert.True(t, under(got, roots...), got)
			require.NoError(t, os.Remove(p))
		}
		require.NoError(t, os.RemoveAll(filepath.Join(hdir, ".agents")))
	}
	// With a symlinked ~/.claude (dotfiles) the written file is under the
	// folder it resolves to, never anywhere else.
	dot := t.TempDir()
	linked := t.TempDir()
	require.NoError(t, os.Symlink(dot, filepath.Join(linked, ".claude")))
	u, err := userFileOf(Env{Home: linked}, DestClaudeSkillUser, "x")
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(dot)
	require.NoError(t, err)
	assert.True(t, under(u.path, resolved), u.path)

	// A skill name never leaves its skills folder.
	for _, dest := range []string{DestClaudeSkillUser, DestCodexSkillUser} {
		_, err := userFileOf(Env{Home: hdir}, dest, "../../x")
		require.ErrorIs(t, err, errBadSkillName)
	}

	// A module's user skills (Copilot's, C4; OpenCode's folder is pinned in
	// TestCOACH01_HarnessDestinationsArePinned) are global chat destinations
	// too, never weekly or repository ones, resolving under the module's
	// home: ~/.copilot, or an absolute $COPILOT_HOME.
	var moduleHome []string
	for name, class := range moduleDestinations() {
		if class == moduleSkillUser {
			moduleHome = append(moduleHome, name)
		}
	}
	slices.Sort(moduleHome)
	assert.Equal(t, []string{"skill_user:copilot", "skill_user:opencode"}, moduleHome)
	for _, dest := range moduleHome {
		assert.True(t, isChatDest(dest), dest)
		assert.True(t, isGlobalDest(dest), dest)
		assert.False(t, isRepoDest(dest), dest)
		assert.False(t, textDestinations[dest], "%s is not a weekly destination", dest)
		_, err := userFileOf(Env{Home: hdir}, dest, "../../x")
		require.ErrorIs(t, err, errBadSkillName)
	}
	own := t.TempDir()
	for env, root := range map[string]string{"": filepath.Join(hdir, ".copilot"), own: own} {
		p := filepath.Join(root, "skills", "x", "SKILL.md")
		writeFile(t, p, "x")
		u, err := userFileOf(Env{Home: hdir, Getenv: envOf("COPILOT_HOME", env)}, "skill_user:copilot", "x")
		require.NoError(t, err)
		assert.True(t, under(u.path, root), u.path)
		require.NoError(t, os.Remove(p))
	}
}

// COACH-01 (amended, owner ask #1165): a repository file is a destination only
// as one of the five of spec §4.3a, only inside the workbench's own folder,
// never through a symlinked folder, and never from the weekly pass.
func TestCOACH01_RepoFilesOnlyInTheWorkbenchFolder(t *testing.T) {
	want := map[string]string{
		DestRepoClaudeMD:    "CLAUDE.md",
		DestRepoAgentsMD:    "AGENTS.md",
		DestRepoClaudeSkill: ".claude/skills/a/SKILL.md",
		DestRepoCodexSkill:  ".agents/skills/a/SKILL.md",
		DestRepoWorkflow:    ".watchtower/workflow.md",
		// A module's workbench files (Copilot's, C4), from its Coach facet.
		"skill_repo:copilot":        ".github/skills/a/SKILL.md",
		"instructions_repo:copilot": ".github/copilot-instructions.md",
		// OpenCode's: its instruction file is the workbench's AGENTS.md.
		"skill_repo:opencode":        ".opencode/skills/a/SKILL.md",
		"instructions_repo:opencode": "AGENTS.md",
		// Antigravity's: the files Codex reads.
		"skill_repo:agy":        ".agents/skills/a/SKILL.md",
		"instructions_repo:agy": "AGENTS.md",
	}
	got := map[string]bool{}
	for dest := range repoDestinations {
		got[dest] = true
		assert.False(t, textDestinations[dest], "%s is never a weekly destination", dest)
		assert.False(t, globalDestinations[dest], "%s is per workbench", dest)
		assert.False(t, chatDestinations[dest], "%s is not a home destination", dest)
	}
	for dest, class := range moduleDestinations() {
		if class == moduleSkillUser || class == moduleInstructionsUser {
			continue
		}
		got[dest] = true
		assert.True(t, isRepoDest(dest), dest)
		assert.False(t, textDestinations[dest], "%s is never a weekly destination", dest)
		assert.False(t, isGlobalDest(dest), "%s is per workbench", dest)
		assert.False(t, isChatDest(dest), "%s is not a home destination", dest)
	}
	require.Len(t, got, len(want), "adding a repository destination is an owner decision: update COACH-01")

	d := openDBs(t)
	a := newApplier(t, d)
	for dest, rel := range want {
		skill := ""
		if isSkillDest(dest) {
			skill = "a"
		}
		r, ok := RepoRelPath(dest, skill)
		require.True(t, ok, dest)
		require.Equal(t, rel, r, dest)

		folder, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		files := map[string]string{"README.md": "readme\n"}
		for _, other := range want {
			files[other] = "text of " + other + "\n"
		}
		for f, text := range files {
			writeFile(t, filepath.Join(folder, filepath.FromSlash(f)), text)
		}
		wb, err := d.CreateWorkbench("acme-"+dest, folder)
		require.NoError(t, err)

		u, err := repoFileOf(folder, dest, skill)
		require.NoError(t, err, dest)
		assert.Equal(t, filepath.Join(folder, filepath.FromSlash(rel)), u.path, dest)
		assert.Equal(t, folder, u.root, dest)

		// readCurrent and writeDestination touch exactly that file.
		p := db.CoachProposal{Destination: dest, WorkbenchID: wb, Skill: skill}
		cur, err := a.readCurrent(p)
		require.NoError(t, err, dest)
		assert.Equal(t, "text of "+rel+"\n", cur.Text, dest)
		_, err = a.writeDestination(p, cur, cur.Text+"Edited.\n", applyNow)
		require.NoError(t, err, dest)
		files[rel] += "Edited.\n"
		assert.Equal(t, files, folderFiles(t, folder), dest)

		// A symlink on the way or at the file is refused.
		if dir := filepath.Dir(filepath.FromSlash(rel)); dir != "." {
			top := filepath.Join(folder, strings.Split(dir, string(filepath.Separator))[0])
			moved := filepath.Join(t.TempDir(), "moved")
			require.NoError(t, os.Rename(top, moved))
			require.NoError(t, os.Symlink(moved, top))
		} else {
			moved := filepath.Join(t.TempDir(), "moved.md")
			require.NoError(t, os.Rename(u.path, moved))
			require.NoError(t, os.Symlink(moved, u.path))
		}
		_, err = a.readCurrent(p)
		require.ErrorIs(t, err, errUnsafeFile, dest)
		_, err = a.writeDestination(p, cur, cur.Text+"Edited.\n", applyNow)
		require.ErrorIs(t, err, errUnsafeFile, dest)
	}

	// A skill name never leaves its skills folder.
	for _, dest := range []string{DestRepoClaudeSkill, DestRepoCodexSkill} {
		for _, bad := range []string{"../x", "..", "a/b", "/x"} {
			_, err := repoFileOf(t.TempDir(), dest, bad)
			require.ErrorIs(t, err, errBadSkillName, bad)
		}
	}

	// The weekly pass drops a model reply naming any of the five, even with
	// the text in its inputs.
	in := proposeInputs()
	for dest := range want {
		in.Texts = append(in.Texts, CurrentText{Destination: dest, WorkbenchID: 1, Text: "Run tests.", Budget: 1000})
	}
	reply := func(dest string) string {
		return `{"proposals":[{"title":"t","why":"w","destination":"` + dest + `","workbench_id":1,"prompt_id":"",` +
			`"kind":"add","find":"","replace":"Keep it short.","metric":"corrections","signal":"none","evidence":["s1","s2","s3"]}]}`
	}
	// Positive control: the same reply naming the workbench's procedure is
	// kept, so the drops below are the destination's.
	kept, err := Validate(reply(DestProcedure), in)
	require.NoError(t, err)
	require.Len(t, kept, 1, "the control reply is valid")
	for dest := range want {
		got, err := Validate(reply(dest), in)
		require.NoError(t, err)
		assert.Empty(t, got, dest)
	}
}

// COACH-01: the destinations a harness module brings through CoachFolders are
// pinned here one by one, with the file each one is; the coach's own maps
// stay as the guards above pin them. A tuning session may name them, the
// weekly pass never does; the owner's two have no workbench text, the
// repository's two need a workbench.
func TestCOACH01_HarnessDestinationsArePinned(t *testing.T) {
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		for _, name := range c.CoachDestinations() {
			assert.True(t, isChatDest(name) || isRepoDest(name), name)
		}
	}
	var got []string
	for _, h := range harness.With[harness.CoachFolders]() {
		c, ok := harness.As[harness.Coach](h)
		require.True(t, ok, "%s has coach folders and no destinations", h.ID())
		got = slices.AppendSeq(got, maps.Values(c.CoachDestinations()))
	}
	want := []string{"instructions_user:opencode", "instructions_repo:opencode", "skill_user:opencode", "skill_repo:opencode",
		"instructions_user:agy", "instructions_repo:agy", "skill_repo:agy"}
	assert.ElementsMatch(t, want, got, "adding a destination is an owner decision: update COACH-01")

	home, folder := t.TempDir(), t.TempDir()
	config := filepath.Join(home, ".config", "opencode")
	for dest, path := range map[string]string{
		"instructions_user:opencode": filepath.Join(config, "AGENTS.md"),
		"skill_user:opencode":        filepath.Join(config, "skills", "a", "SKILL.md"),
		"instructions_user:agy":      filepath.Join(home, ".gemini", "GEMINI.md"),
	} {
		u, err := userFileOf(Env{Home: home}, dest, map[bool]string{true: "a"}[isSkillDest(dest)])
		require.NoError(t, err, dest)
		assert.Equal(t, path, u.path)
		assert.Equal(t, !isSkillDest(dest), u.create, "only an instruction file may be created")
		assert.True(t, isGlobalDest(dest), dest)
		assert.False(t, isRepoDest(dest), dest)
		_, err = repoFileOf(folder, dest, "a")
		require.ErrorIs(t, err, map[bool]error{true: errBadSkillName, false: errNotSupported}[isSkillDest(dest)], dest)
	}
	for dest, rel := range map[string]string{
		"instructions_repo:opencode": "AGENTS.md",
		"skill_repo:opencode":        ".opencode/skills/a/SKILL.md",
		"instructions_repo:agy":      "AGENTS.md",
		"skill_repo:agy":             ".agents/skills/a/SKILL.md",
	} {
		u, err := repoFileOf(folder, dest, map[bool]string{true: "a"}[isSkillDest(dest)])
		require.NoError(t, err, dest)
		assert.Equal(t, filepath.Join(folder, filepath.FromSlash(rel)), u.path)
		assert.Equal(t, folder, u.root)
		assert.Equal(t, !isSkillDest(dest), u.create, "only AGENTS.md may be created")
		assert.True(t, IsRepoDestination(dest), dest)
		assert.False(t, isGlobalDest(dest), dest)
		_, err = userFileOf(Env{Home: home}, dest, "a")
		require.ErrorIs(t, err, errNotSupported, dest)
	}

	for _, dest := range want {
		assert.False(t, textDestinations[dest], "%s is not a weekly destination", dest)
		out, err := Validate(`{"proposals":[{"title":"t","why":"w","kind":"add","destination":"`+dest+
			`","workbench_id":0,"prompt_id":"","find":"","replace":"x","metric":"corrections","signal":"none",`+
			`"evidence":["s1","s2","s3"]}]}`, proposeInputs())
		require.NoError(t, err)
		assert.Empty(t, out, dest)
	}
	// A skill name never leaves its skills folder.
	for _, bad := range []string{"../../x", "", "a/b", ".hidden"} {
		_, err := userFileOf(Env{Home: home}, "skill_user:opencode", bad)
		require.ErrorIs(t, err, errBadSkillName, bad)
		for _, dest := range []string{"skill_repo:opencode", "skill_repo:agy"} {
			_, err = repoFileOf(folder, dest, bad)
			require.ErrorIs(t, err, errBadSkillName, "%s %s", dest, bad)
		}
	}

	// Below its root no link is followed: neither the file nor a folder.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "skills", "a", "SKILL.md"), "X")
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, ".opencode")))
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, ".agents")))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".gemini"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(outside, "skills", "a", "SKILL.md"), filepath.Join(home, ".gemini", "GEMINI.md")))
	require.NoError(t, os.MkdirAll(config, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(outside, "skills"), filepath.Join(config, "skills")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "skills", "a", "SKILL.md"), filepath.Join(config, "AGENTS.md")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "skills", "a", "SKILL.md"), filepath.Join(folder, "AGENTS.md")))
	for _, dest := range want {
		skill := map[bool]string{true: "a"}[isSkillDest(dest)]
		u, err := userFileOf(Env{Home: home}, dest, skill)
		if isRepoDest(dest) {
			u, err = repoFileOf(folder, dest, skill)
		}
		require.NoError(t, err, dest)
		_, err = u.readText()
		require.ErrorIs(t, err, errUnsafeFile, dest)
		require.ErrorIs(t, u.replaceText("X", "Y"), errUnsafeFile, dest)
	}
	assert.Equal(t, "X", readFile(t, filepath.Join(outside, "skills", "a", "SKILL.md")))
}

// folderFiles is every regular file below folder (relative, slash-separated)
// with its text.
func folderFiles(t *testing.T, folder string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path) //nolint:gosec // a test's own temp folder
		out[filepath.ToSlash(rel)] = string(raw)
		return err
	}))
	return out
}

// COACH-01 (amended, owner asks #1165 and #1606): Watchtower never writes
// the owner's working copy or local refs through git, never pushes another
// branch and never merges. The one git write is the pull-request route: on
// the owner's Accept or Roll Back of a workbench repository file in a GitHub
// folder, workbenchgit.Publish commits that one file in a detached scratch
// worktree, pushes it to coach/proposal-<id> or coach/revert-<id> and opens
// or closes the pull request (pinned by workbenchgit's
// TestCOACH01_PublishTouchesOnlyItsBranch). (a) internal/coach imports no
// workbenchgit and starts no process: git and GitHub reach Accept, Rollback,
// SyncPRs and ValidateChatProposal only through the RepoState/RepoBranch and
// RepoRoute/RepoPublish/RepoPRState/RepoClosePR seams, which have no default
// there. (b) The tuning paths that fill them — the coach and tuning CLI code,
// which lives only in cmd/coach*.go and cmd/tuning*.go, the daemon's commit
// check (in internal/daemon/coach*.go) and every file of internal/tuning
// (matched by package folder, whatever the file name) — call no workbenchgit
// helper but PathStatus, ReadStatus and FileAtHead; the pull-request helpers
// (GitHubOrigin, PRRepository, GHReady, DefaultBase, Publish, PRState,
// ClosePR) are allowed only in cmd/coach*.go, the processes the owner starts
// — never in the daemon, cmd/tuning*.go or internal/tuning; and only those
// paths name the coach and tuning seams (tuningGitProblems). (c) The
// read-only helpers run git only with the read-only verbs status, rev-parse
// and show (pinned argv by argv in workbenchgit's recording-runner tests:
// TestPathStatus_RunsOnlyStatus, TestReadStatus_RunsOnlyReadVerbs,
// TestFileAtHead). Extend the lists with each new read-only helper or caller;
// never relax them.
func TestCOACH01_NoGitWrites(t *testing.T) {
	// (a)
	for _, f := range parseDir(t, ".") {
		for _, imp := range f.file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			assert.NotEqual(t, "watchtower/internal/workbenchgit", path, f.name)
			assert.NotEqual(t, "os/exec", path, f.name)
		}
		for sel := range selectors(f.file, importNames(f.file, map[string]string{"os": "os", "syscall": "syscall"})) {
			assert.NotContains(t, []string{"os.StartProcess", "syscall.Exec", "syscall.ForkExec", "syscall.StartProcess"},
				sel, f.name)
		}
	}

	// (b)
	tuningDir := filepath.Join("..", "tuning")
	files := parseDir(t, filepath.Join("..", "..", "cmd"))
	if _, err := os.Stat(tuningDir); err == nil {
		files = append(files, parseDir(t, tuningDir)...)
	}
	// The daemon's coach phase (the daily commit check); its other files are
	// not tuning paths.
	daemonGit := 0
	for _, f := range parseDir(t, filepath.Join("..", "daemon")) {
		if !tuningFileName(f.name) {
			continue
		}
		files = append(files, f)
		for sel := range selectors(f.file, importNames(f.file, tuningScanPkgs)) {
			if strings.HasPrefix(sel, "workbenchgit.") {
				daemonGit++
			}
		}
	}
	assert.Positive(t, daemonGit, "the scan finds the daemon's commit check (workbenchgit.FileAtHead)")
	problems, scanned := tuningGitProblems(files, tuningDir)
	assert.Empty(t, problems)
	assert.Positive(t, scanned, "the scan finds the coach's git reads (coachRepoState, coachRepoBranch)")
	// The pull-request helpers, over every package of the module.
	module := moduleFiles(t, filepath.Join("..", ".."))
	assert.NotEmpty(t, module, "the scan finds workbenchgit's callers")
	problems, _ = prHelperProblems(module)
	assert.Empty(t, problems)

	// (c)
	helpers := map[string]bool{"PathStatus": true, "ReadStatus": true, "readStatus": true, "FileAtHead": true,
		"probe": true, "open": true, "locatePaths": true}
	readVerbs := map[string]bool{"status": true, "rev-parse": true, "show": true}
	decls := map[string]*ast.FuncDecl{}
	for _, f := range parseDir(t, filepath.Join("..", "workbenchgit")) {
		for _, d := range f.file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				decls[fd.Name.Name] = fd
			}
		}
	}
	// runsGit is every function of the package that reaches a git call
	// (.git/.run), at any depth: a fixpoint over the call graph by name.
	callees := map[string][]string{}
	for name, fd := range decls {
		ast.Inspect(fd, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				switch fn := c.Fun.(type) {
				case *ast.Ident:
					callees[name] = append(callees[name], fn.Name)
				case *ast.SelectorExpr:
					callees[name] = append(callees[name], fn.Sel.Name)
				}
			}
			return true
		})
	}
	reaches := map[string]bool{"git": true, "run": true}
	for changed := true; changed; {
		changed = false
		for name, cs := range callees {
			for _, c := range cs {
				if reaches[c] && !reaches[name] {
					reaches[name], changed = true, true
				}
			}
		}
	}
	runsGit := func(name string) bool { return reaches[name] }
	verbs := 0
	for name := range helpers {
		fd, ok := decls[name]
		require.True(t, ok, "%s: the helper is gone; update the scan", name)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var callee string
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				callee = fn.Name
			case *ast.SelectorExpr:
				callee = fn.Sel.Name
			}
			if callee == "git" || callee == "run" {
				require.GreaterOrEqual(t, len(c.Args), 2, "%s: git call without a verb", name)
				lit, ok := c.Args[1].(*ast.BasicLit)
				require.True(t, ok && lit.Kind == token.STRING, "%s: the git verb must be a literal", name)
				verb := strings.Trim(lit.Value, `"`)
				assert.True(t, readVerbs[verb], "%s runs git %s", name, verb)
				verbs++
				return true
			}
			if _, ok := decls[callee]; ok && !helpers[callee] && runsGit(callee) {
				t.Errorf("%s calls %s, which runs git: add it to the scan only if it is read-only", name, callee)
			}
			return true
		})
	}
	assert.Positive(t, verbs, "the scan finds the helpers' git calls")
}

// tuningScanPkgs are the packages TestCOACH01_NoGitWrites (b) resolves
// selectors of.
var tuningScanPkgs = map[string]string{"watchtower/internal/workbenchgit": "workbenchgit",
	"watchtower/internal/coach": "coach", "watchtower/internal/tuning": "tuning"}

// tuningFileName is a coach*/tuning* file of cmd or the daemon.
func tuningFileName(name string) bool {
	base := filepath.Base(name)
	return strings.HasPrefix(base, "coach") || strings.HasPrefix(base, "tuning")
}

// prHelpers are workbenchgit's pull-request helpers and their types:
// allowed in cmd/coach*.go only (COACH-01 as amended for ask #1606).
var prHelpers = map[string]bool{
	"workbenchgit.GitHubOrigin": true, "workbenchgit.PRRepository": true, "workbenchgit.GitHubRepo": true,
	"workbenchgit.GHReady": true, "workbenchgit.DefaultBase": true, "workbenchgit.Publish": true,
	"workbenchgit.PRState": true, "workbenchgit.ClosePR": true,
	"workbenchgit.PublishRequest": true, "workbenchgit.PublishResult": true,
	"workbenchgit.ErrNoGH": true, "workbenchgit.ErrBaseDiffers": true, "workbenchgit.ErrPushFailed": true,
	"workbenchgit.ErrPRFailed": true, "workbenchgit.ErrTimeout": true, "workbenchgit.BaseDiffersError": true,
	"workbenchgit.ErrUnreachable": true, "workbenchgit.ErrParentMissing": true,
}

// prHelperProblems is COACH-01 (b)'s pull-request rule over files of any
// package: a pull-request helper named outside cmd/coach*.go. scanned
// counts the pull-request selectors seen.
func prHelperProblems(files []parsedFile) (problems []string, scanned int) {
	for _, f := range files {
		for sel := range selectors(f.file, importNames(f.file, tuningScanPkgs)) {
			if !prHelpers[sel] {
				continue
			}
			scanned++
			if !cmdCoachFile(f.name) {
				problems = append(problems, fmt.Sprintf("%s calls %s: the pull-request helpers belong in cmd/coach*.go only", f.name, sel))
			}
		}
	}
	slices.Sort(problems)
	return problems, scanned
}

// moduleFiles parses every non-test Go file below root's cmd and internal
// folders that imports workbenchgit, but workbenchgit's own.
func moduleFiles(t *testing.T, root string) []parsedFile {
	t.Helper()
	var out []parsedFile
	fset := token.NewFileSet()
	own := filepath.Join(root, "internal", "workbenchgit")
	for _, top := range []string{"cmd", "internal"} {
		require.NoError(t, filepath.WalkDir(filepath.Join(root, top), func(path string, e fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case e.IsDir() && path == own:
				return filepath.SkipDir
			case e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				if strings.Trim(imp.Path.Value, `"`) == "watchtower/internal/workbenchgit" {
					out = append(out, parsedFile{name: path, file: f})
					break
				}
			}
			return nil
		}))
	}
	return out
}

// cmdCoachFile is a coach* file of cmd: the only place the pull-request
// helpers may be called (COACH-01 as amended for ask #1606).
func cmdCoachFile(name string) bool {
	clean := filepath.Clean(name)
	return filepath.Base(filepath.Dir(clean)) == "cmd" && strings.HasPrefix(filepath.Base(clean), "coach")
}

// tuningGitProblems is COACH-01 (b) over files: a tuning path — a
// coach*/tuning* file, or any file of the package in tuningDir (compared by
// its cleaned folder) — calls no workbenchgit helper but the read-only ones,
// plus the pull-request helpers in a cmd/coach*.go file only; any other file
// names none of the coach and tuning seams. scanned counts the workbenchgit
// selectors seen in tuning paths.
func tuningGitProblems(files []parsedFile, tuningDir string) (problems []string, scanned int) {
	allowed := map[string]bool{
		"workbenchgit.PathStatus": true, "workbenchgit.ReadStatus": true, "workbenchgit.FileAtHead": true,
		// Types, not helpers: they run nothing.
		"workbenchgit.Options": true, "workbenchgit.Status": true, "workbenchgit.PathState": true,
		"workbenchgit.StatusFields": true,
	}
	seams := map[string]bool{"coach.Applier": true, "coach.Env": true, "coach.RepoFileState": true, "tuning.Deps": true,
		"coach.RepoRoute": true, "coach.RepoPublishReq": true}
	tuningDir = filepath.Clean(tuningDir)
	for _, f := range files {
		inTuning := tuningFileName(f.name) || filepath.Dir(filepath.Clean(f.name)) == tuningDir
		for sel := range selectors(f.file, importNames(f.file, tuningScanPkgs)) {
			switch {
			case !inTuning && seams[sel]:
				problems = append(problems, fmt.Sprintf("%s: names %s: coach and tuning wiring lives in cmd/coach*.go, cmd/tuning*.go or internal/tuning", f.name, sel))
			case inTuning && strings.HasPrefix(sel, "workbenchgit."):
				scanned++
				switch {
				case allowed[sel]:
				case prHelpers[sel] && cmdCoachFile(f.name):
				case prHelpers[sel]:
					problems = append(problems, fmt.Sprintf("%s calls %s: the pull-request helpers belong in cmd/coach*.go only", f.name, sel))
				default:
					problems = append(problems, fmt.Sprintf("%s calls %s: only the read-only helpers", f.name, sel))
				}
			}
		}
	}
	slices.Sort(problems)
	return problems, scanned
}

// The guard's (b) scan sees every file of internal/tuning, whatever its
// name: a planted workbenchgit write there is caught, and a seam named in a
// non-tuning file of cmd is caught too.
func TestCOACH01_NoGitWrites_ScansTheTuningPackage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "internal", "tuning")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tools_planted.go"), []byte(`package tuning

import (
	"context"

	"watchtower/internal/coach"
	"watchtower/internal/workbenchgit"
)

func planted(env coach.Env) {
	_ = env
	_ = workbenchgit.Switch(context.Background(), workbenchgit.Options{}, "main")
	_, _ = workbenchgit.PathStatus(context.Background(), workbenchgit.Options{}, "CLAUDE.md")
}
`), 0o644))
	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, "wiring.go"), []byte(`package cmd

import "watchtower/internal/coach"

var _ coach.Env
`), 0o644))
	files := append(parseDir(t, dir), parseDir(t, other)...)
	problems, scanned := tuningGitProblems(files, filepath.Join(dir, "..", "tuning"))
	assert.Equal(t, 3, scanned, "Switch, Options and PathStatus are scanned")
	require.Len(t, problems, 2)
	all := strings.Join(problems, "\n")
	assert.Contains(t, all, "tools_planted.go calls workbenchgit.Switch")
	assert.Contains(t, all, "wiring.go: names coach.Env")
	assert.NotContains(t, all, "tools_planted.go: names", "a seam is allowed anywhere in the tuning package")
}

// The pull-request helpers are allowed in cmd/coach*.go only: the same
// calls in cmd/tuning*.go, a daemon coach file or internal/tuning are caught.
func TestCOACH01_NoGitWrites_PRHelpersOnlyInCmdCoach(t *testing.T) {
	root := t.TempDir()
	src := func(pkg string) string {
		return `package ` + pkg + `

import (
	"context"

	"watchtower/internal/workbenchgit"
)

func planted() {
	_, _ = workbenchgit.Publish(context.Background(), workbenchgit.Options{}, workbenchgit.PublishRequest{})
	_ = workbenchgit.ClosePR(context.Background(), workbenchgit.Options{}, "u")
}
`
	}
	for _, rel := range []string{"cmd/coach_pr.go", "cmd/tuning_pr.go", "internal/daemon/coach_pr.go", "internal/tuning/tools_pr.go"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(src(filepath.Base(filepath.Dir(path)))), 0o644))
	}
	var files []parsedFile
	for _, dir := range []string{"cmd", "internal/daemon", "internal/tuning"} {
		files = append(files, parseDir(t, filepath.Join(root, filepath.FromSlash(dir)))...)
	}
	problems, scanned := tuningGitProblems(files, filepath.Join(root, "internal", "tuning"))
	assert.Equal(t, 16, scanned, "Publish, Options, PublishRequest and ClosePR in four files")
	all := strings.Join(problems, "\n")
	for _, rel := range []string{"cmd/tuning_pr.go", "internal/daemon/coach_pr.go", "internal/tuning/tools_pr.go"} {
		for _, sel := range []string{"Publish", "PublishRequest", "ClosePR"} {
			assert.Contains(t, all, filepath.Join(root, filepath.FromSlash(rel))+" calls workbenchgit."+sel+
				": the pull-request helpers belong in cmd/coach*.go only")
		}
	}
	assert.Len(t, problems, 9, "nothing in cmd/coach_pr.go")

	// Outside the tuning paths too: a non-coach cmd file, a daemon file and
	// any other package, found by the module walk.
	for _, rel := range []string{"cmd/workbench_x.go", "internal/daemon/anything.go", "internal/other/x.go"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(src(filepath.Base(filepath.Dir(path)))), 0o644))
	}
	problems, scanned = prHelperProblems(moduleFiles(t, root))
	assert.Equal(t, 21, scanned, "Publish, PublishRequest and ClosePR in seven files")
	all = strings.Join(problems, "\n")
	for _, rel := range []string{"cmd/workbench_x.go", "internal/daemon/anything.go", "internal/other/x.go",
		"cmd/tuning_pr.go", "internal/daemon/coach_pr.go", "internal/tuning/tools_pr.go"} {
		assert.Contains(t, all, filepath.Join(root, filepath.FromSlash(rel))+" calls workbenchgit.Publish:")
	}
	assert.Len(t, problems, 18, "nothing in cmd/coach_pr.go")
}

type parsedFile struct {
	name string
	file *ast.File
}

// parseDir parses the non-test Go files of dir.
func parseDir(t *testing.T, dir string) []parsedFile {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	var out []parsedFile
	fset := token.NewFileSet()
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		out = append(out, parsedFile{name: name, file: f})
	}
	require.NotEmpty(t, out, dir)
	return out
}

// importNames maps the local name of each import of f in pkgs (import path →
// canonical name) to that canonical name.
func importNames(f *ast.File, pkgs map[string]string) map[string]string {
	out := map[string]string{}
	for _, imp := range f.Imports {
		canonical, ok := pkgs[strings.Trim(imp.Path.Value, `"`)]
		if !ok {
			continue
		}
		local := canonical
		if imp.Name != nil {
			local = imp.Name.Name
		}
		out[local] = canonical
	}
	return out
}

// selectors is the set of "pkg.Name" selectors in f whose pkg is a local
// import name in names, spelled with its canonical name.
func selectors(f *ast.File, names map[string]string) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				if canonical, ok := names[id.Name]; ok {
					out[canonical+"."+s.Sel.Name] = true
				}
			}
		}
		return true
	})
	return out
}
