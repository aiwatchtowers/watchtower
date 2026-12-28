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

// ownerFolder is the module's folder in the owner's home. guess is true when
// the module asked for the login shell's environment, which may move that
// folder, and the shell could not be read.
func ownerFolder(e Env, c harness.CoachFolders) (dir string, guess bool) {
	var login func() map[string]string
	if e.LoginEnv != nil {
		login = func() map[string]string {
			env := e.LoginEnv()
			guess = env == nil
			return env
		}
	}
	dir, _ = c.CoachFolders(e.Home, login)
	return dir, guess
}

// ownerFile is the name of the instruction file in that folder.
func ownerFile(c harness.CoachFolders) string {
	if f, ok := c.(harness.CoachUserFile); ok {
		return f.CoachUserFile()
	}
	return "AGENTS.md"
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
	dir, guess := ownerFolder(e, c)
	rel, create := ownerFile(c), !guess
	kind := instructionFileKind(rel)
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

// textOf is the destination whose text dest edits. A workbench has one
// AGENTS.md and one .agents/skills/<name>/SKILL.md, whatever agent an edit is
// for: a module destination whose file a built-in destination already is has
// that one's key and fingerprint.
func textOf(dest string) string {
	class, h, ok := moduleDestOf(dest)
	if !ok {
		return dest
	}
	const anySkill = "a" // the folder decides, not the name
	rel, ok := moduleRepoRelPath(class, h, anySkill)
	if !ok {
		return dest
	}
	for builtin := range repoDestinations {
		if r, _ := RepoRelPath(builtin, anySkill); r == rel {
			return builtin
		}
	}
	return dest
}

// SameText is the other destination names of the text dest edits (textOf),
// sorted, for the check that a text has one open proposal.
func SameText(dest string) []string {
	text := textOf(dest)
	names := []string{text}
	for name := range moduleDestinations() {
		if name != text && textOf(name) == text {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.DeleteFunc(names, func(name string) bool { return name == dest })
}

// HarnessFolder is one agent whose owner's files the coach finds through the
// CoachFolders facet, for the tuning session's lists.
type HarnessFolder struct {
	Agent string
	// User is the agent's config folder in the owner's home.
	User string
	// InstructionsUser is the destination of the owner's instruction file in
	// User, "" for none; InstructionsFile is that file's name.
	InstructionsUser string
	InstructionsFile string
	// Guess is errFolderUnknown when the login shell could not be read: a
	// file that User lacks may be in the owner's real folder. Else nil.
	Guess error
}

// HarnessFolders lists them in the registry's order.
func HarnessFolders(e Env) []HarnessFolder {
	var out []HarnessFolder
	for _, h := range harness.With[harness.CoachFolders]() {
		c, _ := harness.As[harness.CoachFolders](h)
		user, guess := ownerFolder(e, c)
		var unknown error
		if guess {
			unknown = errFolderUnknown
		}
		out = append(out, HarnessFolder{Agent: string(h.ID()), User: user, Guess: unknown,
			InstructionsUser: c.CoachDestinations()[moduleInstructionsUser], InstructionsFile: ownerFile(c)})
	}
	return out
}
