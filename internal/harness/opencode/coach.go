package opencode

import (
	"os"
	"path/filepath"

	"watchtower/internal/harness"
)

// The agent coach (spec P11): the owner's instructions and skills are in
// OpenCode's global config folder, a workbench's in AGENTS.md (one file for
// every agent that reads it) and .opencode/skills. A session's own config
// folder links to the owner's entries (ownerconfig.go), so the coach writes
// the owner's folder and never a session's.

var _ harness.CoachFolders = module{}

func (module) InstructionFiles() []string { return []string{"AGENTS.md"} }

// SkillFolders are the folders the coach edits OpenCode's skills in: the
// folder's .opencode/skills and the owner's config folder's, which getenv's
// variables may move. The coach itself asks CoachFolders for the second one:
// only the login shell knows those variables.
func (module) SkillFolders(getenv func(string) string) []string {
	user := "~/.config/opencode/skills"
	if getenv != nil {
		if dir := movedConfigDir(getenv); dir != "" {
			user = filepath.Join(dir, "skills")
		}
	}
	return []string{".opencode/skills", user}
}

func (module) CoachDestinations() map[string]string {
	return map[string]string{
		"instructions_user": "instructions_user:opencode",
		"instructions_repo": "instructions_repo:opencode",
		"skill_user":        "skill_user:opencode",
		"skill_repo":        "skill_repo:opencode",
	}
}

// CoachFolders is the folder ownerConfigDir finds, with home for HOME: the
// one PrepareSession links a session to.
func (module) CoachFolders(home string, login func() map[string]string) (user, repo string) {
	user = defaultConfigDir(home)
	if login != nil {
		get := os.Getenv
		if m := login(); m != nil {
			get = func(name string) string { return m[name] }
		}
		if dir := movedConfigDir(get); dir != "" {
			user = dir
		}
	}
	return user, ".opencode"
}
