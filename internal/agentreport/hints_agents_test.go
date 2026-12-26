package agentreport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
)

const claudeHintsGolden = "claude_hints.golden.json"

// claudeHints is every hint of a period with Claude Code sessions only, in
// both languages, as the report's JSON.
func claudeHints(t *testing.T, explicit bool) []byte {
	t.Helper()
	out := map[string][]Hint{}
	for name, l := range map[string]Lang{"en": English, "ru": Russian} {
		all, _ := allRulesInput()
		s := evset{}
		s.add("a", 0, call("", 0, 0, 0))
		spend := weekInput(7, map[string]*DaySpend{
			"a": {period: periodSpend{agent: agentlog.AgentClaude, bashRead: 20}}, "b": {period: periodSpend{bashRead: 3}}})
		for _, in := range []HintInput{all, contextRulesInput(), skillsRulesInput(UnusedMinSessions), troubleRulesInput(), spend} {
			in.Lang = l
			if explicit {
				in.Agents = allOf(in.Events, agentlog.AgentClaude)
			}
			out[name] = append(out[name], Hints(in)...)
		}
	}
	js, err := json.MarshalIndent(out, "", "  ")
	require.NoError(t, err)
	return append(js, '\n')
}

// A workbench with Claude Code sessions only reads exactly what it read
// before the hints knew the agents: the golden file was written by the code
// before them (#3605). UPDATE_CLAUDE_HINTS=1 rewrites it.
func TestHints_ClaudeOnlyUnchanged(t *testing.T) {
	path := filepath.Join("testdata", claudeHintsGolden)
	got := claudeHints(t, false)
	if os.Getenv("UPDATE_CLAUDE_HINTS") != "" {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
	assert.Equal(t, string(want), string(claudeHints(t, true)), "the same with every session's agent stored")
}

const (
	copilot  = "copilot"
	openCode = "opencode"
	unknown  = "someone-new" // no module registers it
)

// withAgents gives the input's sessions their agents, the trouble measured
// anew over them.
func withAgents(in HintInput, agents map[string]string) HintInput {
	in.Agents = agents
	sessions := factsOf(in.Events)
	for i := range sessions {
		sessions[i].Agent = agents[sessions[i].SessionUUID]
	}
	in.Trouble = Trouble(sessions, in.Events, nil, in.Now)
	return in
}

func allOf(s map[string][]agentlogdb.AgentReportEvent, agent string) map[string]string {
	out := map[string]string{}
	for sid := range s {
		out[sid] = agent
	}
	return out
}

// claudeOnly are the files, commands and tool arguments of Claude Code alone
// (not a model id or a failed tool's own name, which a finding quotes).
var claudeOnly = regexp.MustCompile(`Claude|CLAUDE|\.claude|/fewer-permission|/clear|model: |old_string|\bEdit\b[^,]|offset/limit|[Aa]uto mode|Grep`)

// Every hint that another agent's sessions can fire names nothing of Claude
// Code, in either language, and offers no lines for its settings.
func TestHints_OtherAgentsGetNoClaudeAdvice(t *testing.T) {
	for _, agent := range []string{agentlog.AgentCodex, openCode, copilot, unknown} {
		for _, l := range []Lang{English, Russian} {
			all, _ := allRulesInput()
			seen := map[string]bool{}
			spend := weekInput(7, map[string]*DaySpend{"a": {period: periodSpend{agent: agent, bashRead: 20}}})
			for _, in := range []HintInput{withAgents(all, allOf(all.Events, agent)), withAgents(troubleRulesInput(), allOf(troubleRulesInput().Events, agent)), spend} {
				in.Lang = l
				for _, h := range Hints(in) {
					seen[h.ID] = true
					assert.NotRegexp(t, claudeOnly, h.Finding, "%s %s", agent, h.ID)
					assert.NotRegexp(t, claudeOnly, h.Action, "%s %s", agent, h.ID)
					assert.Equal(t, []string{agent}, h.Agents, h.ID)
					if h.Fix != nil {
						assert.NotEqual(t, FixCopyAllowRules, h.Fix.Kind, "%s %s", agent, h.ID)
					}
				}
			}
			for _, id := range []string{"H1", "H2", "H3", "H4", "H5", "H6", "H7", "T1", "T2", "T3", "C4"} {
				assert.True(t, seen[id], "%s: %s fired", agent, id)
			}
		}
	}
}

// A text that names something of Claude Code has a neutral wording beside it,
// and no other wording names it. The exceptions are the hints only Claude Code's
// sessions can fire (C1-C3 and S1 read the context blocks, Caps.AnalyticsContext)
// and T2's "allow them", used for its settings alone.
func TestMessages_ClaudeOnlyWordingHasANeutralOne(t *testing.T) {
	variant := regexp.MustCompile(`\.(any|codex|opencode|copilot|mixed)$`)
	hint := regexp.MustCompile(`^(h[1-7]|c[45]|t[1-3])\.`)
	for key, m := range msgs {
		if !hint.MatchString(key) || key == "t2.action" || !claudeOnly.MatchString(m[English]+m[Russian]) {
			continue
		}
		if !assert.False(t, variant.MatchString(key), "%s names Claude Code: %s / %s", key, m[English], m[Russian]) {
			continue
		}
		assert.Contains(t, msgs, key+neutralVariant)
	}
}

// Each agent is told of the settings it really has; one with none known here
// gets the text that names no file.
func TestHintH2_EachAgentsSettings(t *testing.T) {
	s := evset{}
	s.add("s1", 0, tl("Bash", "git log", 9*sec, "ok"))
	for agent, want := range map[string]string{
		agentlog.AgentClaude: "h2.action", "": "h2.action", agentlog.AgentCodex: "h2.action.codex",
		openCode: "h2.action.opencode", copilot: "h2.action.any", unknown: "h2.action.any",
	} {
		hs := hintsOf(Hints(withAgents(eventsInput(s), map[string]string{"s1": agent})), "H2")
		require.Len(t, hs, 1, agent)
		assert.Equal(t, English.f(want), hs[0].Action, agent)
	}
	assert.Contains(t, English.f("h2.action.codex"), "rules/default.rules")
	assert.Contains(t, English.f("h2.action.opencode"), "opencode.json")
	assert.NotRegexp(t, `\.(json|rules|md|toml)`, English.f("h2.action.any"))
}

// In a period of several agents H2 is judged and advised per agent: the slow
// one is named, and Claude Code's quick calls neither hide nor share it.
func TestHintH2_MixedAgents(t *testing.T) {
	s := evset{}
	for i := range 5 {
		s.add("cl", time.Duration(i)*mn, tl("Read", "a.go", sec/10, "ok"))
	}
	s.add("cx", 0, tl("Bash", "git log", 9*sec, "ok"))
	agents := map[string]string{"cl": agentlog.AgentClaude, "cx": agentlog.AgentCodex}
	hs := hintsOf(Hints(withAgents(eventsInput(s), agents)), "H2")
	require.Len(t, hs, 1, "Claude Code's calls are quick")
	assert.Equal(t, []string{agentlog.AgentCodex}, hs[0].Agents)
	assert.Equal(t, "Codex: 1 call (read, search and git status/log/diff) took a median of 9.0s each, likely permission prompts; allow rules would help", hs[0].Finding)
	assert.Nil(t, hs[0].Fix)

	// Both slow: a hint each, Claude Code's as in a period of its own but named.
	alone := evset{}
	alone.add("cl", 0, tl("Bash", "git diff", 8*sec, "ok"))
	solo := hintsOf(Hints(withAgents(eventsInput(alone), agents)), "H2")
	require.Len(t, solo, 1)
	alone.add("cx", 0, tl("Bash", "git log", 9*sec, "ok"))
	hs = hintsOf(Hints(withAgents(eventsInput(alone), agents)), "H2")
	require.Len(t, hs, 2)
	assert.Equal(t, []string{agentlog.AgentCodex}, hs[0].Agents)
	assert.Equal(t, "Claude: "+solo[0].Finding, hs[1].Finding)
	assert.Equal(t, solo[0].Action, hs[1].Action)
	assert.Equal(t, &Fix{Kind: FixCopyAllowRules, Rules: []string{"Bash(git diff:*)"}}, hs[1].Fix, "its own command only")
}

// Copilot's log stores blocked calls, so T2 fires for it, with no Claude Code
// settings and no lines to copy into them.
func TestHintT2_Copilot(t *testing.T) {
	s := evset{}
	for i := range DenialMin {
		s.add("s1", time.Duration(i)*mn, denied("Bash", "go test", DenialRule, sec))
	}
	hs := hintsOf(Hints(withAgents(eventsInput(s), map[string]string{"s1": copilot})), "T2")
	require.Len(t, hs, 1)
	assert.Equal(t, "A permission rule blocked 3 calls of 1 command, 2m 1s in all: go test", hs[0].Finding)
	assert.Equal(t, English.f("t2.action.review.any"), hs[0].Action)
	assert.Nil(t, hs[0].Fix)
	assert.Equal(t, SignalDenied, hs[0].Signal)
	assert.InDelta(t, 3.0, hs[0].Value, 1e-9)
}

// Two agents blocked on one command are two hints, each over its own calls;
// the threshold is an agent's own.
func TestHintT2_MixedAgents(t *testing.T) {
	s := evset{}
	for i := range DenialMin {
		s.add("cl", time.Duration(i)*mn, denied("Bash", "go test", DenialRule, sec))
		s.add("co", time.Duration(i)*mn, denied("Bash", "go test", DenialRule, sec))
	}
	s.add("co", time.Hour, denied("Bash", "go vet", DenialRule, sec)) // one short of the line with cl's two
	s.add("cl", time.Hour, denied("Bash", "go vet", DenialRule, sec))
	s.add("cl", time.Hour+sec, denied("Bash", "go vet", DenialRule, sec))
	in := withAgents(eventsInput(s), map[string]string{"cl": agentlog.AgentClaude, "co": copilot})
	require.Equal(t, 6, in.Trouble.Denials[0].Count, "the report's row still counts both")
	hs := hintsOf(Hints(in), "T2")
	require.Len(t, hs, 2)
	byAgent := map[string]Hint{}
	for _, h := range hs {
		require.Len(t, h.Agents, 1)
		byAgent[h.Agents[0]] = h
	}
	cl, co := byAgent[agentlog.AgentClaude], byAgent[copilot]
	assert.True(t, strings.HasPrefix(cl.Finding, "Claude: Auto mode or a permission rule blocked 3 calls of 1 command"), cl.Finding)
	assert.Equal(t, &Fix{Kind: FixCopyAllowRules, Rules: []string{"Bash(go test:*)"}}, cl.Fix)
	assert.Equal(t, []string{"cl"}, evidence(cl, "session"))
	assert.True(t, strings.HasPrefix(co.Finding, "Copilot: A permission rule blocked 3 calls of 1 command"), co.Finding)
	assert.Nil(t, co.Fix)
	assert.Equal(t, []string{"co"}, evidence(co, "session"))
}

// One hint over sessions of several agents says only what is true for all.
func TestHints_MixedAgentsNeutralAction(t *testing.T) {
	mixed := map[string]string{"cl": agentlog.AgentClaude, "cx": agentlog.AgentCodex}
	in := HintInput{Agents: mixed, Sessions: map[string]SessionView{
		"cl": {UUID: "cl", CostUSD: 20, CacheReadShare: 0.1}, "cx": {UUID: "cx", CostUSD: 10, CacheReadShare: 0.1}}}
	hs := hintsOf(Hints(in), "H6")
	require.Len(t, hs, 1)
	assert.Equal(t, English.f("h6.action.any"), hs[0].Action)
	assert.Equal(t, []string{agentlog.AgentClaude, agentlog.AgentCodex}, hs[0].Agents)

	// Codex worked in the period, but only Claude Code's session is cited.
	in.Sessions["cx"] = SessionView{UUID: "cx", CostUSD: 1, CacheReadShare: 0.1}
	hs = hintsOf(Hints(in), "H6")
	require.Len(t, hs, 1)
	assert.Equal(t, English.f("h6.action"), hs[0].Action)
	assert.Equal(t, []string{agentlog.AgentClaude}, hs[0].Agents)

	// C4's action is the larger share's; an agent no module registers has none.
	spend := weekInput(7, map[string]*DaySpend{"x": {period: periodSpend{agent: unknown, bashRead: 10}}, "y": {period: periodSpend{bashRead: 3}}})
	hs = hintsOf(Hints(spend), "C4")
	require.Len(t, hs, 1)
	assert.Equal(t, English.f("c4.action.any"), hs[0].Action)
	assert.Contains(t, hs[0].Finding, unknown+" $5.00, Claude $1.50")
}
