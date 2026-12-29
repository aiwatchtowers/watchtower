package tuning

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/prompts"
	"watchtower/internal/tools"
)

// proposeFixture is the read fixture with propose_tuning_edit registered, a
// real tuning conversation and a few owner files: ~/.claude/CLAUDE.md, Claude
// skills "a" and "crlf", and an empty Codex rules file.
func proposeFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	for _, tl := range ProposalTools(f.deps) {
		require.NoError(t, f.reg.Register(tl))
	}
	env := coach.Env{Home: f.home}
	put(t, filepath.Join(f.home, ".claude", "CLAUDE.md"), "Alpha line.\n"+strings.Repeat("Beta.\n", 2))
	put(t, coach.ClaudeSkillPath(env, "a"), "Read the plan.\nRun tests.\n")
	put(t, coach.ClaudeSkillPath(env, "crlf"), "a\r\nb\r\n")
	put(t, filepath.Join(f.home, ".codex", "rules", "default.rules"), "")
	return f
}

// tuningBinding is a workbench session of the fixture's workbench, running in
// terminal session sessionID (0 = outside the Desktop).
func (f *fixture) tuningBinding(sessionID int64) tools.Binding {
	b := f.binding(fmt.Sprint(f.wb))
	b.TerminalSessionID = sessionID
	return b
}

func (f *fixture) propose(sessionID int64, args map[string]any) (tools.Receipt, error) {
	raw, _ := json.Marshal(args)
	return f.reg.Propose(context.Background(), proposeToolName, raw, f.tuningBinding(sessionID))
}

func (f *fixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// skillEdit appends a line to Claude skill "a".
func skillEdit(over map[string]any) map[string]any {
	a := map[string]any{"destination": coach.DestClaudeSkillUser, "skill": "a", "kind": "add",
		"replace": "Check the board.", "title": "Check the board first", "why": "The owner asked twice.",
		"metric": "corrections", "signal": "none"}
	for k, v := range over {
		if v == nil {
			delete(a, k)
			continue
		}
		a[k] = v
	}
	return a
}

func TestProposeTuningEdit_Shape(t *testing.T) {
	ts := ProposalTools(Deps{})
	require.Len(t, ts, 1)
	tl := ts[0]
	assert.Equal(t, proposeToolName, tl.Name)
	assert.Equal(t, tools.AccessWrite, tl.Access)
	assert.False(t, tl.External)
	assert.False(t, tl.AlwaysAsk)
	assert.False(t, tl.CompanyData)
	assert.Equal(t, []string{tools.WorkbenchSurface}, tl.Surfaces)
}

func TestProposeTuningEdit_FilesChatProposal(t *testing.T) {
	f := proposeFixture(t)
	before := f.tableCounts(t)
	rc, err := f.propose(42, skillEdit(map[string]any{"refs": []string{"s12", "nonsense"}}))
	require.NoError(t, err)
	want := before
	want["agent_actions"]++
	want["coach_proposals"]++
	assert.Equal(t, want, f.tableCounts(t), "only the action row and the proposal are written")
	require.Equal(t, "applied", rc.Status, rc.Message)

	ps, err := f.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	p := ps[0]
	assert.Equal(t, "chat", p.Origin)
	assert.Nil(t, p.ConversationID, "a workbench session has no conversation")
	assert.Equal(t, []db.CoachEvidence{{Kind: "session", Ref: "s42"}, {Kind: "session", Ref: "s12"}}, p.Evidence)
	assert.Equal(t, 2, p.Sources)
	assert.Equal(t, "a", p.Skill)
	assert.Equal(t, "Read the plan.\nRun tests.\nCheck the board.", p.AfterText)

	rows, err := f.d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, tools.WorkbenchSurface, rows[0].Surface)
	assert.Equal(t, "applied", rows[0].Status)
	var result map[string]any
	require.NoError(t, json.Unmarshal([]byte(rows[0].ResultJSON), &result))
	assert.Equal(t, map[string]any{"proposal_id": float64(p.ID), "status": "open"}, result)
}

func TestProposeTuningEdit_After(t *testing.T) {
	cases := []struct {
		name, find, after, want string
	}{
		{"after a line", "Read the plan.", "Check the board.", "Read the plan.\nCheck the board.\nRun tests.\n"},
		{"after a line with its newline", "Read the plan.\n", "Check the board.\n", "Read the plan.\nCheck the board.\nRun tests.\n"},
		{"append", "", "Check the board.", "Read the plan.\nRun tests.\nCheck the board."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := proposeFixture(t)
			args := skillEdit(map[string]any{"replace": nil, "after": tc.after})
			if tc.find != "" {
				args["find"] = tc.find
			}
			rc, err := f.propose(0, args)
			require.NoError(t, err)
			require.Equal(t, "applied", rc.Status, rc.Message)
			ps, err := f.d.ListCoachProposals("open")
			require.NoError(t, err)
			require.Len(t, ps, 1)
			assert.Equal(t, tc.want, ps[0].AfterText)
		})
	}
}

func TestProposeTuningEdit_Refusals(t *testing.T) {
	builtin := prompts.BriefingDaily
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"find matches nothing", map[string]any{"destination": coach.DestClaudeMDUser, "skill": nil,
			"find": "Gamma.", "kind": "replace"}, "find matches no text"},
		{"find matches twice", map[string]any{"destination": coach.DestClaudeMDUser, "skill": nil,
			"find": "Beta.", "kind": "replace"}, "find matches 2 times; it must match once"},
		{"find part of a line", map[string]any{"destination": coach.DestClaudeMDUser, "skill": nil,
			"find": "Alpha", "kind": "replace"}, "find must cover whole lines"},
		{"find across CRLF ends", map[string]any{"skill": "crlf", "find": "a\nb", "kind": "replace"},
			"find matches no text"},
		{"replace past the budget", map[string]any{"destination": coach.DestChat, "skill": nil,
			"replace": strings.Repeat("word ", 2000)}, "over its budget"},
		{"replace and after", map[string]any{"after": "More."}, "use replace or after, not both"},
		{"empty title", map[string]any{"title": " "}, "title and why are required"},
		{"empty why", map[string]any{"why": ""}, "title and why are required"},
		{"prompt addition without prompt", map[string]any{"destination": coach.DestPromptAdd, "skill": nil},
			"prompt_addition needs prompt_id"},
		{"built-in automation prompt", map[string]any{"destination": coach.DestPromptAdd, "skill": nil,
			"prompt_id": builtin}, builtin + " belongs to a built-in automation"},
		{"custom-track prompt", map[string]any{"destination": coach.DestPromptAdd, "skill": nil,
			"prompt_id": prompts.TrackRun}, prompts.TrackRun + " does not take additions"},
		{"skill missing", map[string]any{"skill": nil}, "claude_skill_user needs skill"},
		{"pack skill as a user skill", map[string]any{"skill": devpack.WorkbenchSkillName},
			devpack.WorkbenchSkillName + " is a Watchtower pack skill: propose a pack_overlay"},
		{"unsafe Codex allow line", map[string]any{"destination": coach.DestCodexRulesAllow, "skill": nil,
			"replace": `prefix_rule(pattern=["rm"], decision="allow")`}, "is not a safe read, search, build or test command"},
		{"repo file outside git", map[string]any{"destination": coach.DestRepoClaudeMD, "skill": nil},
			coach.RepoNotGitLine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := proposeFixture(t)
			_, err := f.propose(0, skillEdit(tc.args))
			var ve *tools.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Contains(t, err.Error(), tc.want)
			assert.Zero(t, f.count(t, "agent_actions"))
			assert.Zero(t, f.count(t, "coach_proposals"))
		})
	}
}

func TestProposeTuningEdit_RepoFileDefaultsToTheBoundWorkbench(t *testing.T) {
	f := proposeFixture(t)
	f.repoWorkbench(t, map[string]string{"CLAUDE.md": "Use make.\n"})

	rc, err := f.propose(0, skillEdit(map[string]any{"destination": coach.DestRepoClaudeMD, "skill": nil}))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Message)
	ps, err := f.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, f.wb, ps[0].WorkbenchID)
	assert.Equal(t, coach.DestRepoClaudeMD, ps[0].Destination)
}

// A concurrent call filed the same edit between validation and the insert:
// the fingerprint conflict is "already proposed as #N", never a success.
func TestProposeTuningEdit_FingerprintRaceIsAlreadyProposed(t *testing.T) {
	f := proposeFixture(t)
	p, err := validateProposal(context.Background(), f.d, f.deps, mustJSON(t, skillEdit(nil)), f.tuningBinding(0))
	require.NoError(t, err)
	first, err := fileProposal(f.d, p, testNow)
	require.NoError(t, err)

	_, err = fileProposal(f.d, p, testNow)
	require.EqualError(t, err, fmt.Sprintf("already proposed as #%d", first))
	assert.Equal(t, 1, f.count(t, "coach_proposals"))

	// Through the tool, the coach's own check answers first.
	_, err = f.propose(0, skillEdit(nil))
	assert.ErrorContains(t, err, fmt.Sprintf("already proposed as #%d (open)", first))
}

// Calls that all pass validation for the names of one file, the workbench's
// AGENTS.md or a skill in .agents/skills: the insert refuses all but the first.
func TestProposeTuningEdit_SharedInstructionsRaceIsBusy(t *testing.T) {
	for skill, names := range map[string][]string{
		"":       {coach.DestRepoAgentsMD, "instructions_repo:opencode", "instructions_repo:agy"},
		"deploy": {coach.DestRepoCodexSkill, "skill_repo:agy"},
	} {
		f := proposeFixture(t)
		f.repoWorkbench(t, map[string]string{"AGENTS.md": "Shared.\n", ".agents/skills/deploy/SKILL.md": "Deploy it.\n"})
		var ps []db.CoachProposal
		for i, dest := range names {
			args := skillEdit(map[string]any{"destination": dest, "skill": skill, "kind": "add", "find": "",
				"replace": fmt.Sprintf("Rule %d.", i)})
			p, err := validateProposal(context.Background(), f.d, f.deps, mustJSON(t, args), f.tuningBinding(0))
			require.NoError(t, err, dest)
			ps = append(ps, p)
		}
		for i, p := range ps {
			_, err := fileProposal(f.d, p, testNow)
			if i == 0 {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, db.ErrCoachTextBusy, names[i])
			}
		}
		assert.Equal(t, 1, f.count(t, "coach_proposals"))
	}
}

func TestProposeTuningEdit_NotFound(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"prompt", map[string]any{"destination": coach.DestPromptAdd, "skill": nil, "prompt_id": "nope"},
			"prompt nope not found"},
		{"skill", map[string]any{"skill": "nope"}, "skill nope not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := proposeFixture(t)
			_, err := f.propose(0, skillEdit(tc.args))
			var ve *tools.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Contains(t, err.Error(), tc.want)
			assert.Zero(t, f.count(t, "agent_actions"))
			assert.Zero(t, f.count(t, "coach_proposals"))
		})
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}

func TestProposeTuningEdit_EvidenceNamesTheSession(t *testing.T) {
	f := proposeFixture(t)
	_, err := f.propose(42, skillEdit(map[string]any{"refs": []string{"s7"}}))
	require.NoError(t, err)
	ps, err := f.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	require.NotEmpty(t, ps[0].Evidence)
	assert.Equal(t, "s42", ps[0].Evidence[0].Ref)
	for _, e := range ps[0].Evidence {
		assert.NotEqual(t, "c0", e.Ref)
	}
}

func TestProposeTuningEdit_NoSessionNoRef(t *testing.T) {
	f := proposeFixture(t)
	_, err := f.propose(0, skillEdit(map[string]any{"refs": []string{"s7"}}))
	require.NoError(t, err)
	ps, err := f.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, []db.CoachEvidence{{Kind: "session", Ref: "s7"}}, ps[0].Evidence)
}

// The server killed after the proposal committed: a retry is refused by the
// fingerprint, and no second card appears.
func TestProposeTuningEdit_WorkbenchServerKilledAfterCommit(t *testing.T) {
	f := proposeFixture(t)
	rc, err := f.propose(42, skillEdit(nil))
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE agent_actions SET status = 'executing' WHERE id = ?`, rc.ActionID)
	require.NoError(t, err)

	_, err = f.propose(42, skillEdit(nil))
	require.ErrorContains(t, err, "already proposed as #")
	assert.Equal(t, 1, f.count(t, "coach_proposals"))
}

func TestProposeTuningEdit_WorkbenchGone(t *testing.T) {
	f := proposeFixture(t)
	b := f.tuningBinding(42)
	require.NoError(t, f.d.DeleteWorkbench(f.wb))

	_, err := f.reg.Propose(context.Background(), proposeToolName, mustJSON(t, skillEdit(nil)), b)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("workbench %d no longer exists", f.wb))
	assert.Zero(t, f.count(t, "coach_proposals"))
	assert.Zero(t, f.count(t, "agent_actions"))
}

// writeTables are the tables propose_tuning_edit's Execute could touch.
var writeTables = []string{"coach_proposals", "agent_actions", "chat_conversations", "chat_messages",
	"targets", "prompt_additions", "skill_pack_overlays"}

func (f *fixture) tableCounts(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tbl := range writeTables {
		out[tbl] = f.count(t, tbl)
	}
	return out
}

func TestProposeTuningEdit_RefusesAnotherWorkbench(t *testing.T) {
	f := proposeFixture(t)
	other, err := f.d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	_, err = f.propose(42, skillEdit(map[string]any{"workbench_id": other}))
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "not this session's workbench")
	assert.Zero(t, f.count(t, "agent_actions"))
	assert.Zero(t, f.count(t, "coach_proposals"))
}

func TestProposeTuningEdit_RefusedOnMain(t *testing.T) {
	f := proposeFixture(t)
	b := tools.Binding{Surface: "main", ConversationID: 1, DirectApply: true}
	_, err := f.reg.Propose(context.Background(), proposeToolName, mustJSON(t, skillEdit(nil)), b)
	require.Error(t, err)
	assert.Zero(t, f.count(t, "agent_actions"))
	assert.Zero(t, f.count(t, "coach_proposals"))
}

func TestProposeTuningEdit_Signal(t *testing.T) {
	f := proposeFixture(t)
	_, err := f.propose(0, skillEdit(map[string]any{"signal": nil}))
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), `missing properties: ["signal"]`, "the schema requires it")
	_, err = f.propose(0, skillEdit(map[string]any{"signal": "speed"}))
	require.ErrorAs(t, err, &ve)
	assert.Zero(t, f.count(t, "coach_proposals"))

	rc, err := f.propose(0, skillEdit(map[string]any{"signal": "denied", "signal_arg": "git"}))
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Message)
	ps, err := f.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, "denied", ps[0].Signal)
	assert.Equal(t, "git", ps[0].SignalArg)
}

// The schema makes signal a required enum of the catalogue; signal_arg is
// optional.
func TestProposeTuningEdit_SignalSchema(t *testing.T) {
	raw, err := json.Marshal(ProposalTools(Deps{})[0].InputSchema)
	require.NoError(t, err)
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &s))
	assert.Contains(t, s.Required, "signal")
	assert.NotContains(t, s.Required, "signal_arg")
	assert.Equal(t, []string{"repeat_runs", "fail_streaks", "serial_subagents", "owner_wait", "compactions",
		"repeat_reads", "denied", "interrupts", "spec_findings", "none"}, s.Properties["signal"].Enum)
	assert.Contains(t, s.Properties, "signal_arg")
}
