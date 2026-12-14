package codex

import (
	"testing"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// The Codex part's state and summary follow the Desktop's Codex rules.
func TestCodexStatusPart(t *testing.T) {
	no, yes := false, true
	cases := []struct {
		name    string
		s       CodexStatus
		state   string
		summary string
	}{
		{"absent", CodexStatus{}, harness.PartAbsent, "Codex: skill missing · hooks trust unknown"},
		{"not set up", CodexStatus{Found: true}, harness.PartNotSetUp, "Codex: not set up"},
		{"ready", CodexStatus{Found: true, Skill: true, HooksTrusted: &yes}, harness.PartReady, "Codex: skill on · hooks trusted"},
		{"untrusted", CodexStatus{Found: true, Skill: true, HooksTrusted: &no}, harness.PartBroken, "Codex: skill on · hooks not trusted"},
		{"outdated", CodexStatus{Found: true, Skill: true, SkillState: devpack.StateUpdated}, harness.PartBroken, "Codex: skill outdated · hooks trust unknown"},
		{"duplicates, trust error", CodexStatus{Found: true, Skill: true, ImportedDuplicates: true, TrustError: "boom"}, harness.PartBroken,
			"Codex: skill on · hooks trust unknown · imported duplicate hooks in .codex\nCodex trust check failed: boom"},
	}
	for _, c := range cases {
		p := c.s.Part()
		if p.ID != string(ID) || p.State != c.state || p.Summary != c.summary || p.MCP != nil {
			t.Errorf("%s: %+v", c.name, p)
		}
	}
}
