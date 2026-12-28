package agy

import (
	"path/filepath"

	"watchtower/internal/harness"
)

// The agent coach (spec P8). In a workbench folder agy reads AGENTS.md and
// GEMINI.md: the coach writes AGENTS.md, one file for every agent that reads
// it, and never the owner's GEMINI.md. The workbench's skills are in
// .agents/skills, which Codex reads too. The owner's file is GEMINI.md in
// ~/.gemini, the folder this CLI shares with Gemini CLI.

var (
	_ harness.CoachFolders  = module{}
	_ harness.CoachUserFile = module{}
)

func (module) InstructionFiles() []string { return []string{"AGENTS.md", "GEMINI.md"} }

// SkillFolders are the folders agy loads skills from. The coach edits the
// first one only: there is no skill_user destination.
func (module) SkillFolders(func(string) string) []string {
	return []string{".agents/skills", "~/.gemini/config/skills"}
}

func (module) CoachDestinations() map[string]string {
	out := map[string]string{}
	for _, dest := range []string{"instructions_user", "instructions_repo", "skill_repo"} {
		out[dest] = harness.CoachDestinationName(dest, ID)
	}
	return out
}

// CoachFolders never asks login: no variable is known to move ~/.gemini.
func (module) CoachFolders(home string, _ func() map[string]string) (user, repo string) {
	return filepath.Join(home, ".gemini"), ".agents"
}

// CoachUserFile implements harness.CoachUserFile.
func (module) CoachUserFile() string { return "GEMINI.md" }
