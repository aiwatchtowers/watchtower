package coach

import (
	"path/filepath"
	"slices"

	"watchtower/internal/harness"
)

// The owner's files of a harness whose module has the CoachFolders facet.
// Such a module's destinations are module destinations like any other
// (module_dest.go: the classes, the repository paths, the rules); the facet
// only says where the owner's folder is when the login shell may move it,
// which no variable of this process can tell. They are chat destinations
// only: the weekly pass never proposes one (textDestinations).

// readLogin reads the login shell's environment once: login answers with that
// read, and guess is true when the shell could not be read.
func readLogin(e Env) (login func() map[string]string, guess bool) {
	if e.LoginEnv == nil {
		return nil, false
	}
	env := e.LoginEnv()
	return func() map[string]string { return env }, env == nil
}

// coachFoldersOf is a registered module's CoachFolders facet.
func coachFoldersOf(harnessID string) (harness.CoachFolders, bool) {
	h, err := harness.Lookup(harness.ID(harnessID))
	if err != nil {
		return nil, false
	}
	return harness.As[harness.CoachFolders](h)
}

// folderUserFile is where the owner's file is, like userFileOf (which has
// checked the home folder and the skill's name). When the login shell could
// not be read the folder is a guess: a file there that holds the expected text
// may be edited, a missing or a different one is errFolderUnknown.
func folderUserFile(e Env, c harness.CoachFolders, class, skill string) (userFile, error) {
	login, guess := readLogin(e)
	dir, _ := c.CoachFolders(e.Home, login)
	kind, rel, create := agentsMDKind, "AGENTS.md", !guess
	if class == moduleSkillUser {
		kind, rel, create = skillFileKind, filepath.Join("skills", skill, "SKILL.md"), false
	}
	if guess {
		kind.missing = errFolderUnknown
	}
	u, err := under(kind, dir, rel, create)
	u.guessed = guess
	return u, err
}

// textOf is the destination whose text dest edits: a workbench has one
// AGENTS.md, whatever agent an edit of it is for, so its key and its
// fingerprint are the ones of repo_agents_md.
func textOf(dest string) string {
	if class, h, ok := moduleDestOf(dest); ok && class == moduleInstructionsRepo && moduleInstructionFile(h) == "AGENTS.md" {
		return DestRepoAgentsMD
	}
	return dest
}

// SameText is the other destination names of the text dest edits (textOf),
// for the check that a text has one open proposal.
func SameText(dest string) []string {
	if textOf(dest) != DestRepoAgentsMD {
		return nil
	}
	names := []string{DestRepoAgentsMD}
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		if name := c.CoachDestinations()[moduleInstructionsRepo]; name != DestRepoAgentsMD && textOf(name) == DestRepoAgentsMD {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return name == dest })
}

// HarnessFolder is one agent whose owner's files the coach finds through the
// CoachFolders facet, for the tuning session's lists.
type HarnessFolder struct {
	Agent string
	// User is the agent's config folder in the owner's home.
	User string
	// InstructionsUser is the destination of its AGENTS.md; "" for none.
	InstructionsUser string
	// Guess is errFolderUnknown when the login shell could not be read: a
	// file that User lacks may be in the owner's real folder. Else nil.
	Guess error
}

// HarnessFolders lists them in the registry's order.
func HarnessFolders(e Env) []HarnessFolder {
	var out []HarnessFolder
	for _, h := range harness.With[harness.CoachFolders]() {
		c, _ := harness.As[harness.CoachFolders](h)
		login, guess := readLogin(e)
		user, _ := c.CoachFolders(e.Home, login)
		var unknown error
		if guess {
			unknown = errFolderUnknown
		}
		out = append(out, HarnessFolder{Agent: string(h.ID()), User: user, Guess: unknown,
			InstructionsUser: c.CoachDestinations()[moduleInstructionsUser]})
	}
	return out
}
