package coach

import (
	"path"
	"path/filepath"
	"slices"

	"watchtower/internal/harness"
)

// The destinations of a harness whose module has the CoachFolders facet: the
// coach has no constant and no rule of its own for them. The neutral
// destination says what the file is (its name, budget, whether Accept may
// create it), the facet says where; reading, writing and restoring it are the
// user files' (userfile.go) and the repository files' (repofile.go) rules.
// They are chat destinations only: the weekly pass never proposes one
// (textDestinations).

// The neutral destinations a CoachFolders module may have.
const (
	neutralInstructionsUser = "instructions_user"
	neutralInstructionsRepo = "instructions_repo"
	neutralSkillUser        = "skill_user"
	neutralSkillRepo        = "skill_repo"
)

// harnessFile is one such destination.
type harnessFile struct {
	folders harness.CoachFolders
	agent   string // the harness id
	neutral string // one of the four above
}

// harnessFileOf is the harness file a destination name is; false for every
// destination the coach has a constant for.
func harnessFileOf(name string) (harnessFile, bool) {
	neutral, id, ok := LegacyDestination(name)
	if !ok || id == "" {
		return harnessFile{}, false
	}
	switch neutral {
	case neutralInstructionsUser, neutralInstructionsRepo, neutralSkillUser, neutralSkillRepo:
	default:
		return harnessFile{}, false
	}
	h, err := harness.Lookup(harness.ID(id))
	if err != nil {
		return harnessFile{}, false
	}
	c, ok := harness.As[harness.CoachFolders](h)
	return harnessFile{folders: c, agent: id, neutral: neutral}, ok
}

func (f harnessFile) repo() bool {
	return f.neutral == neutralInstructionsRepo || f.neutral == neutralSkillRepo
}

func (f harnessFile) skill() bool {
	return f.neutral == neutralSkillUser || f.neutral == neutralSkillRepo
}

// readLogin reads the login shell's environment once: login answers with that
// read, and guess is true when the shell could not be read.
func readLogin(e Env) (login func() map[string]string, guess bool) {
	if e.LoginEnv == nil {
		return nil, false
	}
	env := e.LoginEnv()
	return func() map[string]string { return env }, env == nil
}

// userFile is where the owner's file is, like userFileOf (which has checked
// the home folder and the skill's name). When the login shell could not be
// read the folder is a guess: a file there that holds the expected text may be
// edited, a missing or a different one is errFolderUnknown.
func (f harnessFile) userFile(e Env, skill string) (userFile, error) {
	login, guess := readLogin(e)
	dir, _ := f.folders.CoachFolders(e.Home, login)
	kind, rel, create := agentsMDKind, "AGENTS.md", !guess
	if f.skill() {
		kind, rel, create = skillFileKind, filepath.Join("skills", skill, "SKILL.md"), false
	}
	if guess {
		kind.missing = errFolderUnknown
	}
	u, err := under(kind, dir, rel, create)
	u.guessed = guess
	return u, err
}

// repoRel is the repository file, like RepoRelPath.
func (f harnessFile) repoRel(skill string) (string, bool) {
	switch {
	case f.neutral == neutralInstructionsRepo:
		return "AGENTS.md", true
	case f.neutral == neutralSkillRepo && checkSkillName(skill) == nil:
		_, top := f.folders.CoachFolders("", nil)
		return path.Join(top, "skills", skill, "SKILL.md"), true
	}
	return "", false
}

// The sets of propose.go and repofile.go, with the harness files.

func isRepoFile(dest string) bool {
	f, ok := harnessFileOf(dest)
	return repoDestinations[dest] || ok && f.repo()
}

func isSkill(dest string) bool {
	f, ok := harnessFileOf(dest)
	return skillDestinations[dest] || ok && f.skill()
}

func isGlobal(dest string) bool {
	f, ok := harnessFileOf(dest)
	return globalDestinations[dest] || ok && !f.repo()
}

func isCreatableRepoFile(dest string) bool {
	f, ok := harnessFileOf(dest)
	return creatableRepoDestinations[dest] || ok && f.neutral == neutralInstructionsRepo
}

// isChatDestination: a tuning session may name dest.
func isChatDestination(dest string) bool {
	_, ok := harnessFileOf(dest)
	return ok || chatDestinations[dest] || repoDestinations[dest]
}

// textOf is the destination whose text dest edits: a workbench has one
// AGENTS.md, whatever agent an edit of it is for, so its key and its
// fingerprint are the ones of repo_agents_md.
func textOf(dest string) string {
	if f, ok := harnessFileOf(dest); ok && f.neutral == neutralInstructionsRepo {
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
	for _, h := range harness.With[harness.CoachFolders]() {
		c, _ := harness.As[harness.CoachFolders](h)
		if name := c.CoachDestinations()[neutralInstructionsRepo]; name != "" {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return name == dest })
}

// HarnessFolder is one agent whose files the coach writes through the
// CoachFolders facet, for the tuning session's lists.
type HarnessFolder struct {
	Agent string
	// User is the agent's config folder in the owner's home, Repo its folder
	// in a repository.
	User, Repo string
	// The names of its destinations; "" for one the agent has not.
	InstructionsUser, SkillUser, SkillRepo string
	// Guess is errFolderUnknown when the login shell could not be read: a
	// file that User lacks may be in the owner's real folder. Else nil.
	Guess error
}

// SkillPath is an owner's skill of the agent.
func (f HarnessFolder) SkillPath(name string) string {
	return filepath.Join(f.User, "skills", name, "SKILL.md")
}

// HarnessFolders lists them in the registry's order.
func HarnessFolders(e Env) []HarnessFolder {
	var out []HarnessFolder
	for _, h := range harness.With[harness.CoachFolders]() {
		c, _ := harness.As[harness.CoachFolders](h)
		login, guess := readLogin(e)
		user, repo := c.CoachFolders(e.Home, login)
		var unknown error
		if guess {
			unknown = errFolderUnknown
		}
		names := c.CoachDestinations()
		out = append(out, HarnessFolder{Agent: string(h.ID()), User: user, Repo: repo, Guess: unknown,
			InstructionsUser: names[neutralInstructionsUser], SkillUser: names[neutralSkillUser],
			SkillRepo: names[neutralSkillRepo]})
	}
	return out
}
