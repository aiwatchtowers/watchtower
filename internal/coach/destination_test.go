package coach_test

import (
	"testing"

	"watchtower/internal/coach"
)

// TestCoachDestinationLegacyValues: every destination name the coach used
// before migration 00258 maps to the pair the migration wrote for it, and
// the pair maps back to the same name (spec Database §5, plan Task 8).
func TestCoachDestinationLegacyValues(t *testing.T) {
	cases := []struct{ name, dest, harness string }{
		{coach.DestSession, "session", ""},
		{coach.DestProcedure, "procedure", ""},
		{coach.DestChat, "chat", ""},
		{coach.DestPromptAdd, "prompt_addition", ""},
		{coach.DestPackOverlay, "pack_overlay", ""},
		{coach.DestRepoWorkflow, "repo_workflow", ""},
		{coach.DestSettingsAllow, "settings_allow", "claude"},
		{coach.DestClaudeMDUser, "instructions_user", "claude"},
		{coach.DestClaudeSkillUser, "skill_user", "claude"},
		{coach.DestCodexSkillUser, "skill_user", "codex"},
		{coach.DestCodexAgentsMDUser, "instructions_user", "codex"},
		{coach.DestCodexRulesAllow, "rules_allow", "codex"},
		{coach.DestRepoClaudeMD, "instructions_repo", "claude"},
		{coach.DestRepoAgentsMD, "instructions_repo", "codex"},
		{coach.DestRepoClaudeSkill, "skill_repo", "claude"},
		{coach.DestRepoCodexSkill, "skill_repo", "codex"},
		{"instructions_user:opencode", "instructions_user", "opencode"},
		{"instructions_repo:opencode", "instructions_repo", "opencode"},
		{"skill_user:opencode", "skill_user", "opencode"},
		{"skill_repo:opencode", "skill_repo", "opencode"},
	}
	for _, c := range cases {
		dest, h, ok := coach.LegacyDestination(c.name)
		if !ok || dest != c.dest || h != c.harness {
			t.Errorf("LegacyDestination(%q) = %q, %q, %v; want %q, %q", c.name, dest, h, ok, c.dest, c.harness)
		}
		if got := coach.LegacyName(c.dest, c.harness); got != c.name {
			t.Errorf("LegacyName(%q, %q) = %q; want %q", c.dest, c.harness, got, c.name)
		}
	}
	if _, _, ok := coach.LegacyDestination("gemini_md_user"); ok {
		t.Error("an unknown name maps")
	}
	for _, p := range [][2]string{{"instructions_user", ""}, {"session", "claude"}, {"instructions_user", "gemini"}, {"rules_allow", "claude"}} {
		if got := coach.LegacyName(p[0], p[1]); got != "" {
			t.Errorf("LegacyName(%q, %q) = %q; want none", p[0], p[1], got)
		}
	}
}
