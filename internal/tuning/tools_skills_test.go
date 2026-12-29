package tuning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchgit"
)

// gitRepoState is the RepoState cmd wires (workbenchgit.PathStatus, `git
// status` only), for the tests' temporary repositories.
func gitRepoState(folder, rel string) (coach.RepoFileState, error) {
	st, err := workbenchgit.PathStatus(context.Background(), workbenchgit.Options{Folder: folder}, rel)
	return coach.RepoFileState{Git: st.Git, Dirty: st.Dirty}, err
}

// runGit runs git in dir for a test's own setup, with the owner's config
// kept out.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available")
	}
	c := exec.Command(bin, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	var stderr bytes.Buffer
	c.Stderr = &stderr
	require.NoError(t, c.Run(), "git %s: %s", strings.Join(args, " "), stderr.String())
}

func put(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
}

// rows calls a tool whose result is a JSON array and decodes it.
func (f *fixture) rows(t *testing.T, name, args string) []map[string]any {
	t.Helper()
	res, err := f.reg.CallRead(context.Background(), name, json.RawMessage(args), f.binding(fmt.Sprint(f.wb)))
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	var out []map[string]any
	require.NoError(t, json.Unmarshal(raw, &out), string(raw))
	return out
}

// find is the row of rows matching every key/value of want.
func find(rows []map[string]any, want map[string]any) map[string]any {
	for _, r := range rows {
		ok := true
		for k, v := range want {
			if r[k] != v {
				ok = false
				break
			}
		}
		if ok {
			return r
		}
	}
	return nil
}

// repoWorkbench makes the fixture's workbench folder a git repository whose
// one commit holds files.
func (f *fixture) repoWorkbench(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runGit(t, dir, "init", "-q", "-b", "main")
	files["README.md"] = "acme\n"
	for rel, text := range files {
		put(t, filepath.Join(dir, filepath.FromSlash(rel)), text)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
	f.wb, err = f.d.CreateWorkbench("repo", dir)
	require.NoError(t, err)
	return dir
}

func TestGetSkill_Refusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, skillDir string)
	}{
		{"symlinked SKILL.md", func(t *testing.T, skillDir string) {
			target := filepath.Join(t.TempDir(), "target.md")
			put(t, target, "Real.\n")
			require.NoError(t, os.MkdirAll(skillDir, 0o755))
			require.NoError(t, os.Symlink(target, filepath.Join(skillDir, "SKILL.md")))
		}},
		{"too large", func(t *testing.T, skillDir string) {
			put(t, filepath.Join(skillDir, "SKILL.md"), strings.Repeat("a", 300<<10))
		}},
		{"not UTF-8", func(t *testing.T, skillDir string) {
			put(t, filepath.Join(skillDir, "SKILL.md"), "ok \xff\xfe\n")
		}},
		{"missing", func(*testing.T, string) {}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			skillDir := filepath.Join(f.home, ".claude", "skills", "acme")
			c.setup(t, skillDir)
			before := snapshot(t, f.home)
			_, err := f.call(t, "get_skill", `{"agent":"claude","name":"acme"}`)
			require.Error(t, err)
			var ve *tools.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Contains(t, err.Error(), "acme")
			assert.Equal(t, before, snapshot(t, f.home), "nothing written")
		})
	}
}

// snapshot is every path under root with its size: a cheap "nothing written".
func snapshot(t *testing.T, root string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	require.NoError(t, filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		out[p] = fi.Size()
		return nil
	}))
	return out
}

func TestGetSkill_ClaudeHome(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".claude", "skills", "acme", "SKILL.md"), "Read the plan.\n")
	out, err := f.call(t, "get_skill", `{"agent":"claude","name":"acme"}`)
	require.NoError(t, err)
	assert.Equal(t, "Read the plan.\n", out["text"])
	assert.Equal(t, "~/.claude/skills/acme/SKILL.md", out["path"])
	assert.Equal(t, "home", out["scope"])
	assert.Equal(t, coach.DestClaudeSkillUser, out["destination"])
	assert.InDelta(t, coach.BudgetOf(coach.DestClaudeSkillUser, "Read the plan.\n"), out["budget_runes"], 0)
}

// D71: the home folder itself may be a symlink (a dotfiles setup).
func TestSkills_SymlinkedHomeFolder(t *testing.T) {
	f := newFixture(t)
	target := t.TempDir()
	put(t, filepath.Join(target, "skills", "acme", "SKILL.md"), "Linked.\n")
	require.NoError(t, os.Symlink(target, filepath.Join(f.home, ".claude")))
	out, err := f.call(t, "get_skill", `{"agent":"claude","name":"acme"}`)
	require.NoError(t, err)
	assert.Equal(t, "Linked.\n", out["text"])
	assert.NotNil(t, find(f.rows(t, "list_skills", `{}`), map[string]any{"agent": "claude", "scope": "home", "name": "acme"}))
}

func TestGetSkill_CodexOneFolder(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".codex", "skills", "acme", "SKILL.md"), "Codex home copy.\n")
	out, err := f.call(t, "get_skill", `{"agent":"codex","name":"acme"}`)
	require.NoError(t, err)
	assert.Equal(t, "Codex home copy.\n", out["text"])
	assert.Equal(t, "~/.codex/skills/acme/SKILL.md", out["path"])
	assert.Equal(t, coach.DestCodexSkillUser, out["destination"])
}

// Codex loads a skill from both folders; a name in both is shown twice with
// the two-folders note and is not proposable (owner, ask #1202).
func TestGetSkill_CodexBothFolders(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".agents", "skills", "acme", "SKILL.md"), "Agents copy.\n")
	put(t, filepath.Join(f.home, ".codex", "skills", "acme", "SKILL.md"), "Codex home copy.\n")
	const note = "Codex sees this skill in two folders (~/.agents/skills and ~/.codex/skills) — remove one copy first."

	_, err := f.call(t, "get_skill", `{"agent":"codex","name":"acme"}`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), note)

	rows := f.rows(t, "list_skills", `{}`)
	var copies []map[string]any
	for _, r := range rows {
		if r["agent"] == "codex" && r["name"] == "acme" {
			copies = append(copies, r)
		}
	}
	require.Len(t, copies, 2)
	assert.Equal(t, "~/.agents/skills/acme/SKILL.md", copies[0]["path"])
	assert.Equal(t, "~/.codex/skills/acme/SKILL.md", copies[1]["path"])
	for _, c := range copies {
		assert.Equal(t, note, c["note"])
		assert.Nil(t, c["destination"], "not proposable")
	}
}

func TestListSkills_HomeAndPack(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".claude", "skills", "acme", "SKILL.md"), "A.\n")
	put(t, filepath.Join(f.home, ".agents", "skills", "beta", "SKILL.md"), "B.\n")
	// A pack copy in the home folder is listed once, as the pack skill.
	pack, _ := devpack.WorkbenchSkill()
	put(t, filepath.Join(f.home, ".claude", "skills", pack, "SKILL.md"), "copy\n")
	// Not skills: a folder without SKILL.md, a dot folder, a plain file.
	require.NoError(t, os.MkdirAll(filepath.Join(f.home, ".claude", "skills", "empty"), 0o755))
	put(t, filepath.Join(f.home, ".codex", "skills", ".system", "x", "SKILL.md"), "S.\n")
	put(t, filepath.Join(f.home, ".claude", "skills", "notes.md"), "N.\n")
	_, err := f.d.EditSkillPackOverlays(pack, nil, []db.SkillPackOverlay{{Skill: pack, Text: "Ask before pushing."}}, testNow)
	require.NoError(t, err)

	rows := f.rows(t, "list_skills", `{}`)
	claude := find(rows, map[string]any{"agent": "claude", "name": "acme"})
	require.NotNil(t, claude)
	assert.Equal(t, coach.DestClaudeSkillUser, claude["destination"])
	codex := find(rows, map[string]any{"agent": "codex", "name": "beta"})
	require.NotNil(t, codex)
	assert.Equal(t, coach.DestCodexSkillUser, codex["destination"])
	assert.Nil(t, codex["note"])
	assert.Nil(t, find(rows, map[string]any{"agent": "claude", "name": pack}))
	assert.Nil(t, find(rows, map[string]any{"name": "empty"}))
	assert.Nil(t, find(rows, map[string]any{"name": ".system"}))
	assert.Nil(t, find(rows, map[string]any{"name": "notes.md"}))

	ws := find(rows, map[string]any{"agent": "watchtower", "name": pack})
	require.NotNil(t, ws)
	assert.Equal(t, "pack", ws["scope"])
	assert.Equal(t, coach.DestPackOverlay, ws["destination"])
	assert.Equal(t, []any{"Ask before pushing."}, ws["overlay_lines"])
	for _, name := range devpack.PackSkillNames() {
		assert.NotNil(t, find(rows, map[string]any{"agent": "watchtower", "name": name}), name)
	}
}

func TestGetSkill_PackWithOverlay(t *testing.T) {
	f := newFixture(t)
	name, body := devpack.FlowSkill()
	_, err := f.d.EditSkillPackOverlays(name, nil, []db.SkillPackOverlay{{Skill: name, Text: "Keep plans short."}}, testNow)
	require.NoError(t, err)
	out, err := f.call(t, "get_skill", fmt.Sprintf(`{"agent":"watchtower","name":%q}`, name))
	require.NoError(t, err)
	want := devpack.Render(devpack.Skill{Name: name, Content: string(body)}, []string{"Keep plans short."}).Content
	assert.Equal(t, want, out["text"])
	assert.Equal(t, []any{"Keep plans short."}, out["overlay_lines"])
	assert.InDelta(t, coach.BudgetOf(coach.DestPackOverlay, ""), out["budget_runes"], 0)

	_, err = f.call(t, "get_skill", `{"agent":"watchtower","name":"acme"}`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "acme is not a Watchtower pack skill")
	_, err = f.call(t, "get_skill", fmt.Sprintf(`{"agent":"claude","name":%q}`, name))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a Watchtower pack skill")
}

func TestGetSkill_BadArgs(t *testing.T) {
	f := newFixture(t)
	for args, want := range map[string]string{
		`{"agent":"gpt","name":"acme"}`:                         `invalid agent "gpt"`,
		`{"agent":"claude","name":"../x"}`:                      `"../x" is not a skill name`,
		`{"agent":"claude","name":"acme","scope":"global"}`:     `invalid scope "global"`,
		`{"agent":"watchtower","name":"x","scope":"workbench"}`: "pack skill has no workbench copy",
	} {
		_, err := f.call(t, "get_skill", args)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), want, args)
	}
}

func TestGetAgentInstructions_MissingCodexFiles(t *testing.T) {
	f := newFixture(t)
	rows := f.rows(t, "get_agent_instructions", `{}`)
	for _, dest := range []string{coach.DestCodexAgentsMDUser, coach.DestCodexRulesAllow} {
		r := find(rows, map[string]any{"destination": dest})
		require.NotNil(t, r, dest)
		assert.Equal(t, false, r["exists"], dest)
		assert.Equal(t, "", r["text"], dest)
		assert.InDelta(t, coach.BudgetOf(dest, ""), r["budget_runes"], 0, dest)
		assert.Nil(t, r["git"], dest)
		assert.Nil(t, r["error"], dest)
	}
}

func TestGetAgentInstructions_HomeFiles(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".claude", "CLAUDE.md"), "Run tests.\n")
	put(t, filepath.Join(f.home, ".claude", "settings.json"), `{"permissions":{"allow":["Bash(go test:*)"]}}`)
	put(t, filepath.Join(f.home, ".codex", "AGENTS.md"), "Be brief.\n")
	put(t, filepath.Join(f.home, ".codex", "rules", "default.rules"), `prefix_rule(pattern=["ls"], decision="allow")`+"\n")
	rows := f.rows(t, "get_agent_instructions", `{}`)
	for dest, want := range map[string]string{
		coach.DestClaudeMDUser:      "Run tests.\n",
		coach.DestSettingsAllow:     "Bash(go test:*)",
		coach.DestCodexAgentsMDUser: "Be brief.\n",
		coach.DestCodexRulesAllow:   `prefix_rule(pattern=["ls"], decision="allow")` + "\n",
	} {
		r := find(rows, map[string]any{"destination": dest})
		require.NotNil(t, r, dest)
		assert.Equal(t, true, r["exists"], dest)
		assert.Equal(t, want, r["text"], dest)
	}
	assert.Equal(t, "~/.claude/CLAUDE.md", find(rows, map[string]any{"destination": coach.DestClaudeMDUser})["path"])
}

func TestGetAgentInstructions_UnsafeFileIsARowError(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(t.TempDir(), "target.md")
	put(t, target, "Real.\n")
	require.NoError(t, os.MkdirAll(filepath.Join(f.home, ".claude"), 0o755))
	require.NoError(t, os.Symlink(target, filepath.Join(f.home, ".claude", "CLAUDE.md")))
	rows := f.rows(t, "get_agent_instructions", `{}`)
	r := find(rows, map[string]any{"destination": coach.DestClaudeMDUser})
	require.NotNil(t, r)
	assert.Equal(t, true, r["exists"])
	assert.Equal(t, "", r["text"])
	assert.NotEmpty(t, r["error"])
	assert.NotContains(t, r["error"], f.home, "no path in the error")
}

func TestListCoachProposals_IncludesDeclinedChat(t *testing.T) {
	f := newFixture(t)
	id, err := f.d.InsertCoachProposal(db.CoachProposal{
		Fingerprint: "fp-1", Kind: "add", Destination: coach.DestClaudeMDUser,
		Title: "Run tests first", Why: "asked in the chat", Metric: "corrections", AfterText: "Run tests first.\n", Origin: "chat",
	}, testNow)
	require.NoError(t, err)
	require.NoError(t, f.d.DecideCoachProposal(id, "open", "declined", testNow))

	rows := f.rows(t, "list_coach_proposals", `{}`)
	require.Len(t, rows, 1)
	r := rows[0]
	assert.InDelta(t, id, r["id"], 0)
	assert.Equal(t, "declined", r["status"])
	assert.Equal(t, "chat", r["origin"])
	assert.Equal(t, coach.DestClaudeMDUser, r["destination"])
	assert.Equal(t, "Run tests first", r["title"])
	assert.NotContains(t, r, "after_text", "a listing carries no texts")
	assert.Equal(t, "corrections", r["metric"])
	assert.Equal(t, "2026-11-10T12:00:00Z", r["decided_at"])
	assert.Equal(t, "", r["verdict"], "no verdict yet")
	assert.NotContains(t, r, "measure_from")

	rows = f.rows(t, "list_coach_proposals", fmt.Sprintf(`{"id":%d}`, id))
	require.Len(t, rows, 1)
	assert.Equal(t, "Run tests first.\n", rows[0]["after_text"])
}

// The chat sees the 14-day measure the Accepted edits dot is coloured by.
func TestListCoachProposals_CarriesTheVerdict(t *testing.T) {
	f := newFixture(t)
	id, err := f.d.InsertCoachProposal(db.CoachProposal{
		Fingerprint: "fp-1", Kind: "add", Destination: coach.DestClaudeMDUser,
		Title: "Run tests first", Why: "w", Metric: "corrections", AfterText: "Run tests first.\n", Origin: "chat",
	}, testNow)
	require.NoError(t, err)
	require.NoError(t, f.d.DecideCoachProposal(id, "open", "accepted", testNow))
	v := 0.25
	require.NoError(t, f.d.SetCoachVerdict(id, "works", &v, nil, testNow.Add(15*24*time.Hour)))

	rows := f.rows(t, "list_coach_proposals", `{}`)
	require.Len(t, rows, 1)
	assert.Equal(t, "works", rows[0]["verdict"])
	assert.InDelta(t, 0.25, rows[0]["verdict_value"], 1e-9)
	assert.Equal(t, "2026-11-25T12:00:00Z", rows[0]["verdict_at"])
}

// The listing names the signal, its label and the context, and the
// description knows not_measured.
func TestListCoachProposals_CarriesTheSignal(t *testing.T) {
	f := newFixture(t)
	id, err := f.d.InsertCoachProposal(db.CoachProposal{
		Fingerprint: "fp-sig", Kind: "add", Destination: coach.DestClaudeMDUser, Signal: "repeat_runs",
		Title: "Run tests once", Why: "w", Metric: "task_cost", AfterText: "Run tests once.\n", Origin: "chat",
	}, testNow)
	require.NoError(t, err)
	ctx := 2.5
	require.NoError(t, f.d.MarkCoachAccepted(id, "Run tests once.\n", "", "", db.CoachBaseline{N: 4, Context: &ctx}, testNow))
	require.NoError(t, f.d.SetCoachVerdict(id, "not_measured", nil, nil, testNow.Add(15*24*time.Hour)))
	oldID, err := f.d.InsertCoachProposal(db.CoachProposal{
		Fingerprint: "fp-old", Kind: "add", Destination: coach.DestClaudeMDUser,
		Title: "Be brief", Why: "w", Metric: "corrections", AfterText: "Be brief.\n", Origin: "chat",
	}, testNow)
	require.NoError(t, err)

	rows := f.rows(t, "list_coach_proposals", `{}`)
	require.Len(t, rows, 2)
	v2 := find(rows, map[string]any{"id": float64(id)})
	require.NotNil(t, v2)
	assert.Equal(t, "repeat_runs", v2["signal"])
	assert.Equal(t, "", v2["signal_arg"])
	assert.Equal(t, "repeat build/test runs per session", v2["signal_label"])
	assert.InDelta(t, 2.5, v2["context_baseline"], 1e-9)
	assert.Nil(t, v2["context_value"])
	assert.Equal(t, "not_measured", v2["verdict"])
	old := find(rows, map[string]any{"id": float64(oldID)})
	require.NotNil(t, old)
	for _, k := range []string{"signal", "signal_arg", "signal_label"} {
		v, ok := old[k]
		assert.True(t, ok, k)
		assert.Equal(t, "", v, k)
	}
	for _, k := range []string{"context_baseline", "context_value"} {
		v, ok := old[k]
		assert.True(t, ok, k)
		assert.Nil(t, v, k)
	}

	tl, ok := f.reg.Get("list_coach_proposals")
	require.True(t, ok)
	assert.Contains(t, tl.Description, "not_measured")
}

// A history of skill-sized proposals stays under the read cap: the listing
// carries no texts and one proposal's texts come by id (review F1).
func TestListCoachProposals_LargeHistoryStaysUnderReadCap(t *testing.T) {
	f := newFixture(t)
	big := strings.Repeat("Ж", 19000) + "\n"
	var last int64
	for i := range 120 {
		id, err := f.d.InsertCoachProposal(db.CoachProposal{
			Fingerprint: fmt.Sprintf("fp-%d", i), Kind: "replace", Destination: coach.DestClaudeSkillUser, Skill: fmt.Sprintf("s%d", i%3),
			Title: fmt.Sprintf("Edit %d", i), Why: strings.Repeat("w", 500), Metric: "corrections",
			BeforeText: big, AfterText: big + "More.\n", Origin: "chat",
		}, testNow)
		require.NoError(t, err)
		require.NoError(t, f.d.DecideCoachProposal(id, "open", "declined", testNow))
		last = id
	}
	rows := f.rows(t, "list_coach_proposals", `{}`)
	assert.Len(t, rows, 50, "default limit")
	assert.InDelta(t, last, rows[0]["id"], 0, "newest first")
	assert.Len(t, f.rows(t, "list_coach_proposals", `{"limit":500}`), 100, "limit is clamped")

	rows = f.rows(t, "list_coach_proposals", `{"destination":"claude_skill_user","skill":"s1","limit":100}`)
	assert.Len(t, rows, 40)
	for _, r := range rows {
		assert.Equal(t, "s1", r["skill"])
	}
	assert.Empty(t, f.rows(t, "list_coach_proposals", `{"destination":"claude_md_user"}`))

	rows = f.rows(t, "list_coach_proposals", fmt.Sprintf(`{"id":%d}`, last))
	require.Len(t, rows, 1)
	assert.Equal(t, big, rows[0]["before_text"])

	_, err := f.call(t, "list_coach_proposals", `{"id":999999}`)
	require.Error(t, err)
}

func TestListCoachProposals_Empty(t *testing.T) {
	f := newFixture(t)
	assert.Empty(t, f.rows(t, "list_coach_proposals", `{}`))
}

func TestWorkbenchFiles_Read(t *testing.T) {
	f := newFixture(t)
	dir := f.repoWorkbench(t, map[string]string{
		"CLAUDE.md":                 "Run tests.\n",
		".claude/skills/x/SKILL.md": "Workbench skill.\n",
		".agents/skills/y/SKILL.md": "Workbench codex skill.\n",
		".watchtower/workflow.md":   "# Workflow\n",
	})

	rows := f.rows(t, "list_skills", `{}`)
	x := find(rows, map[string]any{"agent": "claude", "scope": "workbench", "name": "x"})
	require.NotNil(t, x)
	assert.Equal(t, ".claude/skills/x/SKILL.md", x["path"])
	assert.Equal(t, coach.DestRepoClaudeSkill, x["destination"])
	y := find(rows, map[string]any{"agent": "codex", "scope": "workbench", "name": "y"})
	require.NotNil(t, y)
	assert.Equal(t, coach.DestRepoCodexSkill, y["destination"])

	out, err := f.call(t, "get_skill", `{"agent":"claude","name":"x","scope":"workbench"}`)
	require.NoError(t, err)
	assert.Equal(t, "Workbench skill.\n", out["text"])
	assert.Equal(t, ".claude/skills/x/SKILL.md", out["path"])

	inst := f.rows(t, "get_agent_instructions", `{}`)
	md := find(inst, map[string]any{"destination": coach.DestRepoClaudeMD})
	require.NotNil(t, md)
	assert.Equal(t, "CLAUDE.md", md["path"])
	assert.Equal(t, "Run tests.\n", md["text"])
	assert.Equal(t, "clean", md["git"])
	agents := find(inst, map[string]any{"destination": coach.DestRepoAgentsMD})
	require.NotNil(t, agents)
	assert.Equal(t, false, agents["exists"])
	assert.Equal(t, "clean", agents["git"])
	wf := find(inst, map[string]any{"destination": coach.DestRepoWorkflow})
	require.NotNil(t, wf)
	assert.Equal(t, ".watchtower/workflow.md", wf["path"])
	assert.Equal(t, "# Workflow\n", wf["text"])

	// An unstaged edit → changed; after a commit → clean again.
	put(t, filepath.Join(dir, "CLAUDE.md"), "Run tests twice.\n")
	md = find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": coach.DestRepoClaudeMD})
	assert.Equal(t, "changed", md["git"])
	runGit(t, dir, "commit", "-q", "-am", "edit")
	md = find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": coach.DestRepoClaudeMD})
	assert.Equal(t, "clean", md["git"])

	// A symlinked .agents folder: its skills are not listed and not read.
	other := t.TempDir()
	put(t, filepath.Join(other, "skills", "z", "SKILL.md"), "Linked.\n")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, ".agents")))
	require.NoError(t, os.Symlink(other, filepath.Join(dir, ".agents")))
	assert.Nil(t, find(f.rows(t, "list_skills", `{}`), map[string]any{"scope": "workbench", "name": "z"}))
	_, err = f.call(t, "get_skill", `{"agent":"codex","name":"z","scope":"workbench"}`)
	require.Error(t, err)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "z")
}

func TestWorkbenchFiles_NotGit(t *testing.T) {
	f := newFixture(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	put(t, filepath.Join(dir, "CLAUDE.md"), "Plain.\n")
	f.wb, err = f.d.CreateWorkbench("plain", dir)
	require.NoError(t, err)
	md := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": coach.DestRepoClaudeMD})
	require.NotNil(t, md)
	assert.Equal(t, "not_git", md["git"])
	assert.Equal(t, "Plain.\n", md["text"])
}

func TestWorkbenchFiles_FolderGone(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "gone")
	var err error
	f.wb, err = f.d.CreateWorkbench("gone", dir)
	require.NoError(t, err)
	rows := f.rows(t, "get_agent_instructions", `{}`)
	md := find(rows, map[string]any{"destination": coach.DestRepoClaudeMD})
	require.NotNil(t, md)
	assert.Equal(t, "workbench folder not found", md["error"])
	assert.Nil(t, md["git"])
	// The home rows are still read.
	assert.NotNil(t, find(rows, map[string]any{"destination": coach.DestClaudeMDUser}))
}

func TestSkillKinds_EveryAgent(t *testing.T) {
	for _, k := range agentkind.All() {
		_, ok := skillKinds()[k]
		assert.True(t, ok, "agent %s has no skill folders", k)
	}
}

func TestSkillTools_CoachEnvNotWired(t *testing.T) {
	f := newFixture(t)
	reg := tools.New(f.d)
	for _, tl := range ReadTools(Deps{}) {
		require.NoError(t, reg.Register(tl))
	}
	for _, name := range []string{"list_skills", "get_agent_instructions"} {
		_, err := reg.CallRead(context.Background(), name, json.RawMessage(`{}`), f.binding(fmt.Sprint(f.wb)))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "not wired", name)
	}
	_, err := reg.CallRead(context.Background(), "get_skill", json.RawMessage(`{"agent":"claude","name":"acme"}`), f.binding(fmt.Sprint(f.wb)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not wired")
}

// A harness agent's config folder that cannot be read is a row with an error
// that names no path; only a missing one means the agent is not in use.
func TestAgentInstructions_UnreadableHarnessFolderIsAnError(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, config string){
		"no access to its parent": func(t *testing.T, config string) {
			require.NoError(t, os.MkdirAll(config, 0o700))
			parent := filepath.Dir(config)
			require.NoError(t, os.Chmod(parent, 0))
			t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
		},
		"a file in its parent's place": func(t *testing.T, config string) { put(t, filepath.Dir(config), "x") },
		"a file in its place":          func(t *testing.T, config string) { put(t, config, "x") },
	} {
		t.Run(name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every folder")
			}
			f := newFixture(t)
			block(t, filepath.Join(f.home, ".config", "opencode"))
			row := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": "instructions_user:opencode"})
			require.NotNil(t, row)
			msg := fmt.Sprint(row["error"])
			assert.Contains(t, msg, "AGENTS.md")
			assert.NotContains(t, msg, f.home)
			assert.NotContains(t, msg, ".config")
			assert.Empty(t, row["text"])
		})
	}
}

// A skills folder that exists but cannot be listed is a note row, never an
// empty all-clear.
func TestListSkills_UnreadableFolderIsANote(t *testing.T) {
	f := newFixture(t)
	target := t.TempDir()
	put(t, filepath.Join(target, "acme", "SKILL.md"), "Linked.\n")
	require.NoError(t, os.MkdirAll(filepath.Join(f.home, ".claude"), 0o755))
	require.NoError(t, os.Symlink(target, filepath.Join(f.home, ".claude", "skills")))
	rows := f.rows(t, "list_skills", `{}`)
	assert.Nil(t, find(rows, map[string]any{"name": "acme"}))
	note := find(rows, map[string]any{"agent": "claude", "scope": "home", "path": "~/.claude/skills"})
	require.NotNil(t, note)
	assert.Equal(t, unreadableSkills, note["note"])
	assert.Nil(t, note["destination"])
}

func TestListSkills_WorkbenchFolderGone(t *testing.T) {
	f := newFixture(t)
	var err error
	f.wb, err = f.d.CreateWorkbench("gone", filepath.Join(t.TempDir(), "gone"))
	require.NoError(t, err)
	rows := f.rows(t, "list_skills", `{}`)
	for _, path := range []string{".claude/skills", ".agents/skills"} {
		r := find(rows, map[string]any{"scope": "workbench", "path": path})
		require.NotNil(t, r, path)
		assert.Equal(t, repoFolderGone, r["note"], path)
	}
}

// git's own error text may name folders: the row says which file, never why.
func TestGetAgentInstructions_GitErrorNamesNoFolder(t *testing.T) {
	f := newFixture(t)
	dir := f.repoWorkbench(t, map[string]string{"CLAUDE.md": "Run tests.\n"})
	reg := tools.New(f.d)
	deps := Deps{CoachEnv: func() coach.Env {
		return coach.Env{Home: f.home, RepoState: func(folder, _ string) (coach.RepoFileState, error) {
			return coach.RepoFileState{}, errors.New("git failed in " + folder)
		}}
	}}
	for _, tl := range ReadTools(deps) {
		require.NoError(t, reg.Register(tl))
	}
	res, err := reg.CallRead(context.Background(), "get_agent_instructions", json.RawMessage(`{}`), f.binding(fmt.Sprint(f.wb)))
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), dir)
	assert.Contains(t, string(raw), "the git state of CLAUDE.md could not be read")
}

// A symlinked folder above a missing file is a refusal, not "absent".
func TestGetAgentInstructions_SymlinkedFolderMissingFile(t *testing.T) {
	f := newFixture(t)
	dir := f.repoWorkbench(t, map[string]string{"CLAUDE.md": "Run tests.\n"})
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, ".watchtower")))
	wf := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": coach.DestRepoWorkflow})
	require.NotNil(t, wf)
	assert.NotEmpty(t, wf["error"])
	assert.Nil(t, wf["git"])
}

// The login shell did not answer, so OpenCode's folder is a guess: what it
// lacks is a row with the reason, not "absent" and not left out.
func TestTuningTools_OpenCodeFolderUnknown(t *testing.T) {
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	f := newFixture(t)
	deps := f.deps
	deps.CoachEnv = func() coach.Env {
		return coach.Env{Home: f.home, RepoState: gitRepoState, LoginEnv: func() map[string]string { return nil }}
	}
	f.reg = tools.New(f.d)
	for _, tl := range ReadTools(deps) {
		require.NoError(t, f.reg.Register(tl))
	}
	const reason = "your login shell"
	for _, made := range []bool{false, true} {
		if made { // the default folder is there, without the files
			require.NoError(t, os.MkdirAll(filepath.Join(f.home, ".config", "opencode"), 0o700))
		}
		row := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": "instructions_user:opencode"})
		require.NotNil(t, row)
		assert.NotContains(t, row, "exists")
		assert.Contains(t, row["error"], reason)

		note := find(f.rows(t, "list_skills", `{}`), map[string]any{"agent": "opencode", "scope": "home"})
		require.NotNil(t, note)
		assert.Contains(t, note["note"], reason)

		_, err := f.call(t, "get_skill", `{"agent":"opencode","name":"acme"}`)
		var refused *tools.ValidationError
		require.ErrorAs(t, err, &refused)
		assert.Contains(t, refused.Msg, reason)
		assert.NotContains(t, refused.Msg, f.home)
	}
	put(t, filepath.Join(f.home, ".config", "opencode", "AGENTS.md"), "Shared.\n")
	row := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": "instructions_user:opencode"})
	assert.Equal(t, true, row["exists"])
	assert.Equal(t, "Shared.\n", row["text"])
}

// OpenCode's skills and instructions through every tuning tool: the paths and
// destinations read, and a proposal with each destination written open with
// the text the file has. No file changes before Accept.
func TestTuningTools_OpenCode(t *testing.T) {
	f := proposeFixture(t)
	dir := f.repoWorkbench(t, map[string]string{
		".opencode/skills/deploy/SKILL.md": "Deploy it.\n",
		"AGENTS.md":                        "Shared.\n",
	})
	config := filepath.Join(f.home, ".config", "opencode")

	assert.Nil(t, find(f.rows(t, "get_agent_instructions", `{}`),
		map[string]any{"destination": "instructions_user:opencode"}), "no config folder: OpenCode is not in use")

	put(t, filepath.Join(config, "skills", "acme", "SKILL.md"), "Alpha.\n")
	rows := f.rows(t, "list_skills", `{}`)
	home := find(rows, map[string]any{"agent": "opencode", "scope": "home", "name": "acme"})
	require.NotNil(t, home)
	assert.Equal(t, "skill_user:opencode", home["destination"])
	assert.Equal(t, "~/.config/opencode/skills/acme/SKILL.md", home["path"])
	repo := find(rows, map[string]any{"agent": "opencode", "scope": "workbench", "name": "deploy"})
	require.NotNil(t, repo)
	assert.Equal(t, "skill_repo:opencode", repo["destination"])
	assert.Equal(t, ".opencode/skills/deploy/SKILL.md", repo["path"])

	for args, want := range map[string][3]string{
		`{"agent":"opencode","name":"acme"}`: {"Alpha.\n", "skill_user:opencode", "~/.config/opencode/skills/acme/SKILL.md"},
		`{"agent":"opencode","name":"deploy","scope":"workbench"}`: {"Deploy it.\n", "skill_repo:opencode",
			".opencode/skills/deploy/SKILL.md"},
	} {
		out, err := f.call(t, "get_skill", args)
		require.NoError(t, err, args)
		assert.Equal(t, want, [3]string{fmt.Sprint(out["text"]), fmt.Sprint(out["destination"]), fmt.Sprint(out["path"])})
		assert.InDelta(t, coach.BudgetOf(want[1], want[0]), out["budget_runes"], 0)
	}

	row := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": "instructions_user:opencode"})
	require.NotNil(t, row)
	assert.Equal(t, false, row["exists"])
	assert.Equal(t, "~/.config/opencode/AGENTS.md", row["path"])
	// AGENTS.md has one row; it also names the destination whose edits are
	// measured on OpenCode's sessions, or no session could learn of it.
	row = find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": coach.DestRepoAgentsMD})
	require.NotNil(t, row)
	assert.Equal(t, []any{"instructions_repo:agy", "instructions_repo:opencode"}, row["other_destinations"])
	assert.Equal(t, "opencode", coach.AgentFor("instructions_repo:opencode"))

	for _, c := range []struct{ dest, skill, after string }{
		{"instructions_user:opencode", "", "New rule."},
		{"skill_user:opencode", "acme", "Alpha.\nNew rule."},
		{"instructions_repo:opencode", "", "Shared.\nNew rule."},
		{"skill_repo:opencode", "deploy", "Deploy it.\nNew rule."},
	} {
		args := skillEdit(map[string]any{"destination": c.dest, "skill": c.skill, "kind": "add", "find": "", "replace": "New rule."})
		rc, err := f.propose(0, args)
		require.NoError(t, err, c.dest)
		require.Equal(t, "applied", rc.Status, rc.Message)
		ps, err := f.d.ListCoachProposals("open")
		require.NoError(t, err)
		i := slices.IndexFunc(ps, func(p db.CoachProposal) bool { return p.Destination == c.dest })
		require.GreaterOrEqual(t, i, 0, c.dest)
		assert.Equal(t, c.after, ps[i].AfterText)
		assert.Equal(t, coach.IsRepoDestination(c.dest), ps[i].WorkbenchID == f.wb, c.dest)
	}
	assert.NoFileExists(t, filepath.Join(config, "AGENTS.md"))
	raw, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	require.NoError(t, err)
	assert.Equal(t, "Shared.\n", string(raw))
}

// The Antigravity CLI through every tuning tool: the owner's GEMINI.md, the
// workbench's AGENTS.md and .agents/skills, which Codex reads too. It has no
// home skills to edit.
func TestTuningTools_Agy(t *testing.T) {
	f := proposeFixture(t)
	f.repoWorkbench(t, map[string]string{
		".agents/skills/deploy/SKILL.md": "Deploy it.\n",
		"AGENTS.md":                      "Shared.\n",
		"GEMINI.md":                      "The owner's.\n",
	})
	user := map[string]any{"destination": "instructions_user:agy"}
	assert.Nil(t, find(f.rows(t, "get_agent_instructions", `{}`), user), "no ~/.gemini: agy is not in use")

	put(t, filepath.Join(f.home, ".gemini", "GEMINI.md"), "Be brief.\n")
	put(t, filepath.Join(f.home, ".gemini", "config", "skills", "own", "SKILL.md"), "Own.\n")
	rows := f.rows(t, "get_agent_instructions", `{}`)
	row := find(rows, user)
	require.NotNil(t, row)
	assert.Equal(t, "~/.gemini/GEMINI.md", row["path"])
	assert.Equal(t, "Be brief.\n", row["text"])
	assert.Equal(t, map[string]any{"context_only": true, "path": "GEMINI.md", "exists": true, "text": "The owner's.\n",
		"budget_runes": float64(0)}, find(rows, map[string]any{"path": "GEMINI.md"}), "a repository's GEMINI.md is read, never edited")
	assert.Nil(t, find(rows, map[string]any{"destination": "instructions_repo:agy"}), "AGENTS.md has one row")

	rows = f.rows(t, "list_skills", `{}`)
	for agent, dest := range map[string]string{"codex": coach.DestRepoCodexSkill, "agy": "skill_repo:agy"} {
		row := find(rows, map[string]any{"agent": agent, "scope": "workbench", "name": "deploy"})
		require.NotNil(t, row, agent)
		assert.Equal(t, dest, row["destination"])
		assert.Equal(t, ".agents/skills/deploy/SKILL.md", row["path"])
	}
	assert.Nil(t, find(rows, map[string]any{"agent": "agy", "scope": "home"}))
	out, err := f.call(t, "get_skill", `{"agent":"agy","name":"deploy","scope":"workbench"}`)
	require.NoError(t, err)
	assert.Equal(t, "Deploy it.\n", out["text"])
	_, err = f.call(t, "get_skill", `{"agent":"agy","name":"own"}`)
	var refused *tools.ValidationError
	require.ErrorAs(t, err, &refused)

	for _, c := range []struct{ dest, skill, after string }{
		{"instructions_user:agy", "", "Be brief.\nNew rule."},
		{"instructions_repo:agy", "", "Shared.\nNew rule."},
		{"skill_repo:agy", "deploy", "Deploy it.\nNew rule."},
	} {
		rc, err := f.propose(0, skillEdit(map[string]any{"destination": c.dest, "skill": c.skill, "kind": "add", "find": "",
			"replace": "New rule."}))
		require.NoError(t, err, c.dest)
		require.Equal(t, "applied", rc.Status, rc.Message)
		ps, err := f.d.ListCoachProposals("open")
		require.NoError(t, err)
		i := slices.IndexFunc(ps, func(p db.CoachProposal) bool { return p.Destination == c.dest })
		require.GreaterOrEqual(t, i, 0, c.dest)
		assert.Equal(t, c.after, ps[i].AfterText)
	}
	raw, err := os.ReadFile(filepath.Join(f.home, ".gemini", "GEMINI.md"))
	require.NoError(t, err)
	assert.Equal(t, "Be brief.\n", string(raw), "only Accept writes")
}

// The workbench files an agent reads and no destination edits (agy's
// GEMINI.md) are context rows: only when they are there, never a second row of
// a file that has one, and no way to an edit.
func TestGetAgentInstructions_ContextFiles(t *testing.T) {
	contextRows := func(rows []map[string]any) []map[string]any {
		var out []map[string]any
		for _, r := range rows {
			if r["context_only"] == true {
				assert.NotContains(t, r, "destination")
				out = append(out, r)
			}
		}
		return out
	}
	f := proposeFixture(t)
	dir := f.repoWorkbench(t, map[string]string{"AGENTS.md": "Shared.\n", ".github/copilot-instructions.md": "Board.\n"})
	absent := f.rows(t, "get_agent_instructions", `{}`)
	assert.Empty(t, contextRows(absent))

	gemini := filepath.Join(dir, "GEMINI.md")
	put(t, gemini, "Use tabs.\n")
	rows := f.rows(t, "get_agent_instructions", `{}`)
	require.Len(t, contextRows(rows), 1)
	assert.Equal(t, "Use tabs.\n", contextRows(rows)[0]["text"])
	assert.Equal(t, absent, rows[:len(rows)-1], "the other rows do not change")
	paths := map[any]int{}
	for _, r := range rows {
		paths[r["path"]]++
	}
	assert.Equal(t, 1, paths["AGENTS.md"])
	assert.Equal(t, 1, paths[".github/copilot-instructions.md"])

	for _, dest := range []string{"", "GEMINI.md", "context_only", "instructions_context:agy"} {
		_, err := f.propose(0, skillEdit(map[string]any{"destination": dest, "skill": "", "kind": "add", "find": "", "replace": "New rule."}))
		require.Error(t, err, dest)
	}
	assert.Equal(t, 0, f.count(t, "coach_proposals"))

	target := filepath.Join(t.TempDir(), "target.md")
	put(t, target, "Real.\n")
	for name, breakIt := range map[string]func(){
		"symlink":  func() { require.NoError(t, os.Symlink(target, gemini)) },
		"dangling": func() { require.NoError(t, os.Symlink(target+".none", gemini)) },
		"too big":  func() { put(t, gemini, strings.Repeat("x", coach.ClaudeMDMaxBytes+1)) },
		"not text": func() { put(t, gemini, "\xff\xfe") },
	} {
		require.NoError(t, os.Remove(gemini))
		breakIt()
		got := contextRows(f.rows(t, "get_agent_instructions", `{}`))
		require.Len(t, got, 1, name)
		assert.Equal(t, "", got[0]["text"], name)
		assert.Contains(t, got[0]["error"], "GEMINI.md", name)
		assert.NotContains(t, got[0]["error"], filepath.Dir(dir), name)
	}

	require.NoError(t, os.RemoveAll(dir))
	assert.Empty(t, contextRows(f.rows(t, "get_agent_instructions", `{}`)), "the folder is gone")
}

// A context file near the read limit does not take the whole answer over
// READ-01's cap, whatever its text encodes to and however long the other rows
// are: the row has the text's start and says the whole size.
func TestGetAgentInstructions_LongContextFile(t *testing.T) {
	f := proposeFixture(t)
	dir := f.repoWorkbench(t, map[string]string{"AGENTS.md": "Shared.\n"})
	gemini := filepath.Join(dir, "GEMINI.md")
	last := func() (map[string]any, int) {
		rows := f.rows(t, "get_agent_instructions", `{}`)
		raw, err := json.Marshal(rows)
		require.NoError(t, err)
		return rows[len(rows)-1], len(raw)
	}
	for name, c := range map[string]struct{ text, claude string }{
		"plain":           {strings.Repeat("Use tabs. ", 25000), "Short.\n"},
		"wide":            {"a" + strings.Repeat("\u044f", 120000), "Short.\n"},
		"escaped":         {strings.Repeat("<", 200000), "Short.\n"},
		"others are long": {strings.Repeat("Use tabs. ", 25000), strings.Repeat("Say so. ", 31500)},
	} {
		put(t, gemini, c.text)
		put(t, filepath.Join(dir, "CLAUDE.md"), c.claude)
		row, size := last()
		text := row["text"].(string)
		assert.LessOrEqual(t, size, tools.MaxReadResultBytes, name)
		assert.Equal(t, true, row["context_only"], name)
		assert.True(t, strings.HasPrefix(c.text, text), name)
		assert.Less(t, len(text), len(c.text), name)
		assert.EqualValues(t, len(c.text), row["text_bytes"], name)
		assert.NotContains(t, row, "error", name)
	}
	put(t, filepath.Join(dir, "CLAUDE.md"), "Short.\n")
	put(t, gemini, strings.Repeat("x", 32<<10))
	row, _ := last()
	assert.Len(t, row["text"], 32<<10)
	assert.NotContains(t, row, "text_bytes", "a whole text says nothing of a size")
}

// A harness module's skills (copilot: ~/.copilot/skills and .github/skills)
// and its instruction file come from its Coach facet, and propose to the
// module's generic destinations.
func TestSkills_ModuleAgent(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".copilot", "skills", "acme", "SKILL.md"), "Copilot home copy.\n")
	dir := f.repoWorkbench(t, map[string]string{
		".github/skills/x/SKILL.md":       "Workbench copilot skill.\n",
		".github/copilot-instructions.md": "Use the board.\n",
	})
	userDest := harness.CoachDestinationName("skill_user", "copilot")
	repoDest := harness.CoachDestinationName("skill_repo", "copilot")
	instDest := harness.CoachDestinationName("instructions_repo", "copilot")

	rows := f.rows(t, "list_skills", `{}`)
	home := find(rows, map[string]any{"agent": "copilot", "scope": "home", "name": "acme"})
	require.NotNil(t, home)
	assert.Equal(t, "~/.copilot/skills/acme/SKILL.md", home["path"])
	assert.Equal(t, userDest, home["destination"])
	repo := find(rows, map[string]any{"agent": "copilot", "scope": "workbench", "name": "x"})
	require.NotNil(t, repo)
	assert.Equal(t, ".github/skills/x/SKILL.md", repo["path"])
	assert.Equal(t, repoDest, repo["destination"])

	out, err := f.call(t, "get_skill", `{"agent":"copilot","name":"acme"}`)
	require.NoError(t, err)
	assert.Equal(t, "Copilot home copy.\n", out["text"])
	assert.Equal(t, "~/.copilot/skills/acme/SKILL.md", out["path"])
	assert.Equal(t, userDest, out["destination"])
	out, err = f.call(t, "get_skill", `{"agent":"copilot","name":"x","scope":"workbench"}`)
	require.NoError(t, err)
	assert.Equal(t, "Workbench copilot skill.\n", out["text"])
	assert.Equal(t, ".github/skills/x/SKILL.md", out["path"])

	inst := find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": instDest})
	require.NotNil(t, inst)
	assert.Equal(t, ".github/copilot-instructions.md", inst["path"])
	assert.Equal(t, "Use the board.\n", inst["text"])
	assert.Equal(t, "clean", inst["git"])

	// No .github folder: the row says the file is missing, nothing is made.
	require.NoError(t, os.RemoveAll(filepath.Join(dir, ".github")))
	inst = find(f.rows(t, "get_agent_instructions", `{}`), map[string]any{"destination": instDest})
	require.NotNil(t, inst)
	assert.NotEqual(t, true, inst["exists"])
	assert.NoDirExists(t, filepath.Join(dir, ".github"))
}

// An absolute COPILOT_HOME (from Deps.CoachEnv, never the process's own)
// moves the home skills; a skill in no folder is a refusal naming it.
func TestSkills_ModuleAgentHomeEnv(t *testing.T) {
	alt := t.TempDir()
	t.Setenv("COPILOT_HOME", t.TempDir())
	f := newFixture(t)
	f.getenv = func(k string) string {
		if k == "COPILOT_HOME" {
			return alt
		}
		return ""
	}
	put(t, filepath.Join(alt, "skills", "acme", "SKILL.md"), "Alt home.\n")
	put(t, filepath.Join(f.home, ".copilot", "skills", "stale", "SKILL.md"), "Not read.\n")
	rows := f.rows(t, "list_skills", `{}`)
	assert.NotNil(t, find(rows, map[string]any{"agent": "copilot", "scope": "home", "name": "acme"}))
	assert.Nil(t, find(rows, map[string]any{"agent": "copilot", "name": "stale"}))
	out, err := f.call(t, "get_skill", `{"agent":"copilot","name":"acme"}`)
	require.NoError(t, err)
	assert.Equal(t, "Alt home.\n", out["text"])
	_, err = f.call(t, "get_skill", `{"agent":"copilot","name":"stale"}`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stale")
}
