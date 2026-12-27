package copilot

import (
	"path/filepath"

	"watchtower/internal/harness"
)

// InstructionFiles are the instruction files Copilot CLI reads in a folder:
// .github/copilot-instructions.md (the one the coach edits) and AGENTS.md.
func (Module) InstructionFiles() []string {
	return []string{".github/copilot-instructions.md", "AGENTS.md"}
}

// SkillFolders are the folders Copilot CLI loads skills from: the folder's
// .github/skills and the owner's skills under the Copilot home (an absolute
// $COPILOT_HOME read through getenv, else ~/.copilot).
func (Module) SkillFolders(getenv func(string) string) []string {
	user := "~/.copilot/skills"
	if v := harness.AbsEnv(getenv, "COPILOT_HOME"); v != "" {
		user = filepath.Join(v, "skills")
	}
	return []string{".github/skills", user}
}

// CoachDestinations are Copilot's coach destinations: the user and
// workbench skills and the workbench's copilot-instructions.md. They have no
// legacy names, so each is the generic "<destination>:copilot".
func (Module) CoachDestinations() map[string]string {
	out := map[string]string{}
	for _, d := range []string{"skill_user", "skill_repo", "instructions_repo"} {
		out[d] = harness.CoachDestinationName(d, ID)
	}
	return out
}

var _ harness.Coach = Module{}
