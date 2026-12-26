package claude

import "watchtower/internal/harness"

// InstructionFiles is the instruction file Claude Code reads in a folder.
func (module) InstructionFiles() []string { return []string{"CLAUDE.md"} }

// SkillFolders are the folders Claude Code loads skills from: the folder's
// .claude/skills and the owner's ~/.claude/skills.
func (module) SkillFolders(func(string) string) []string {
	return []string{".claude/skills", "~/.claude/skills"}
}

// CoachDestinations are Claude Code's coach destinations under their legacy
// names (coach_proposals keeps the neutral destination plus the harness id).
func (module) CoachDestinations() map[string]string {
	return map[string]string{
		"instructions_user": "claude_md_user",
		"instructions_repo": "repo_claude_md",
		"skill_user":        "claude_skill_user",
		"skill_repo":        "repo_claude_skill",
		"settings_allow":    "claude_settings_allow",
	}
}

var _ harness.Coach = module{}
