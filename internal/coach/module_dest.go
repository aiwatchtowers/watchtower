package coach

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"watchtower/internal/harness"
)

// Module destinations: a harness module's coach destinations beyond the
// built-in names (the ones a module added after the legacy names, e.g.
// "skill_user:<id>"). Each is a neutral destination of one of four classes
// whose paths come from the module's Coach facet — SkillFolders for the
// skills, the first InstructionFiles entry for the instruction file, and
// CoachFolders for the owner's files of a module that has it (harnessfile.go)
// — and whose rules are those of the built-in of its class: the user skill (a
// global chat destination under the home, never created), the user instruction
// file (the same, created when absent; CoachFolders modules only), the
// workbench skill and the workbench instruction file (repository files, the
// latter created when absent in an existing folder). The weekly run never proposes
// to one from scratch: a tuning chat names it; the judge may file a weekly
// cut of an accepted user skill edit with a no_effect verdict (writeCut),
// and only the owner's Accept writes either (COACH-01).
const (
	moduleSkillUser        = "skill_user"
	moduleInstructionsUser = "instructions_user"
	moduleSkillRepo        = "skill_repo"
	moduleInstructionsRepo = "instructions_repo"
)

// errSkillInTwoFolders refuses a module user skill present in more than one
// of the module's home skill folders: the agent loads both, so neither copy
// is the one to edit (the rule ask #1202 set for Codex).
var errSkillInTwoFolders = errors.New(SkillInTwoFoldersLine)

// SkillInTwoFoldersLine is errSkillInTwoFolders' sentence, for a reader that
// lists such a skill without reading it (the tuning chat's list_skills).
const SkillInTwoFoldersLine = "the agent sees this skill in two folders — remove one copy first"

// builtinDestination is a destination name the coach's own tables hold.
func builtinDestination(name string) bool {
	return chatDestinations[name] || repoDestinations[name]
}

// moduleDestOf is name's class and harness when it is a module destination.
func moduleDestOf(name string) (class, harnessID string, ok bool) {
	if builtinDestination(name) {
		return "", "", false
	}
	dest, h, ok := LegacyDestination(name)
	if !ok || h == "" {
		return "", "", false
	}
	switch dest {
	case moduleSkillUser, moduleSkillRepo, moduleInstructionsRepo:
		return dest, h, true
	case moduleInstructionsUser:
		// Only the CoachFolders facet says where that file is.
		if _, ok := coachFoldersOf(h); ok {
			return dest, h, true
		}
	}
	return "", "", false
}

// isModuleDest is whether name is a module destination.
func isModuleDest(name string) bool {
	_, _, ok := moduleDestOf(name)
	return ok
}

// destClass is what the coach's switches dispatch on: a built-in name is
// itself, a module destination its class.
func destClass(name string) string {
	if class, _, ok := moduleDestOf(name); ok {
		return class
	}
	return name
}

func isChatDest(name string) bool {
	c := destClass(name)
	return chatDestinations[name] || c == moduleSkillUser || c == moduleInstructionsUser
}

func isGlobalDest(name string) bool {
	c := destClass(name)
	return globalDestinations[name] || c == moduleSkillUser || c == moduleInstructionsUser
}

func isRepoDest(name string) bool {
	c := destClass(name)
	return repoDestinations[name] || c == moduleSkillRepo || c == moduleInstructionsRepo
}

func isSkillDest(name string) bool {
	c := destClass(name)
	return skillDestinations[name] || c == moduleSkillUser || c == moduleSkillRepo
}

func isCreatableRepoDest(name string) bool {
	return creatableRepoDestinations[name] || destClass(name) == moduleInstructionsRepo
}

// moduleDestinations are every registered module destination, name to class.
func moduleDestinations() map[string]string {
	out := map[string]string{}
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		for _, name := range c.CoachDestinations() {
			if class, _, ok := moduleDestOf(name); ok {
				out[name] = class
			}
		}
	}
	return out
}

// coachOf is a registered module's Coach facet.
func coachOf(harnessID string) (harness.Coach, bool) {
	h, err := harness.Lookup(harness.ID(harnessID))
	if err != nil {
		return nil, false
	}
	return harness.As[harness.Coach](h)
}

// moduleRepoSkillDir is the module's workbench skill folder: the first
// relative SkillFolders entry ("" when it has none).
func moduleRepoSkillDir(harnessID string) string {
	c, ok := coachOf(harnessID)
	if !ok {
		return ""
	}
	for _, f := range c.SkillFolders(nil) { // the relative entries depend on no variable
		if !strings.HasPrefix(f, "~/") && !filepath.IsAbs(f) {
			return f
		}
	}
	return ""
}

// moduleInstructionFile is the module's workbench instruction file: its
// first InstructionFiles entry ("" when it has none).
func moduleInstructionFile(harnessID string) string {
	c, ok := coachOf(harnessID)
	if !ok || len(c.InstructionFiles()) == 0 {
		return ""
	}
	return c.InstructionFiles()[0]
}

// ModuleUserSkillDirs are a module's home skill folders: its "~/" entries
// below e.Home and its absolute ones, in the facet's order; the one in the
// owner's folder for a CoachFolders module with a user skill destination.
func ModuleUserSkillDirs(e Env, harnessID string) []string {
	if c, ok := coachFoldersOf(harnessID); ok && c.CoachDestinations()[moduleSkillUser] != "" {
		dir, _ := ownerFolder(e, c)
		return []string{filepath.Join(dir, "skills")}
	}
	c, ok := coachOf(harnessID)
	if !ok {
		return nil
	}
	var out []string
	for _, f := range c.SkillFolders(e.Getenv) {
		switch {
		case strings.HasPrefix(f, "~/"):
			if e.Home != "" {
				out = append(out, filepath.Join(e.Home, filepath.FromSlash(strings.TrimPrefix(f, "~/"))))
			}
		case filepath.IsAbs(f):
			out = append(out, f)
		}
	}
	return out
}

// errSkillFolderUnreadable refuses a module user skill when one of the
// module's home skill folders could not be looked in (no permission, an I/O
// error): a copy hidden there would make the edit land beside the one the
// agent loads, so the coach edits none until it sees every folder. Its text
// names no path (FILES-01: a refusal names the destination, never a path).
var errSkillFolderUnreadable = errors.New("a skills folder of the agent could not be read — the coach edits the skill once it can see every folder")

// moduleSkillCopies are the copies of a module user skill that exist (any
// kind of entry: the read refuses a symlink or special file). A folder that
// is missing (or not a folder) holds none; any other lookup failure is
// errSkillFolderUnreadable.
func moduleSkillCopies(e Env, harnessID, name string) ([]string, error) {
	var out []string
	for _, dir := range ModuleUserSkillDirs(e, harnessID) {
		p := filepath.Join(dir, name, "SKILL.md")
		_, err := os.Lstat(p)
		switch {
		case err == nil:
			out = append(out, p)
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		default:
			return nil, errSkillFolderUnreadable
		}
	}
	return out, nil
}

// ModuleSkillPath is the one copy of a module user skill; ok is false when
// it is in none of the module's home folders or in more than one, when the
// name is not a skill name, or when a folder could not be looked in.
func ModuleSkillPath(e Env, harnessID, name string) (string, bool) {
	if checkSkillName(name) != nil {
		return "", false
	}
	copies, err := moduleSkillCopies(e, harnessID, name)
	if err != nil || len(copies) != 1 {
		return "", false
	}
	return copies[0], true
}

// moduleUserSkillFile is where a module user skill lives: the skill's one
// copy (none → errSkillNotFound, two → errSkillInTwoFolders), with the home skill folder's parent (~/.<agent>, or the agent's own
// home) as the top that alone may be a symlink.
func moduleUserSkillFile(e Env, harnessID, skill string) (userFile, error) {
	dirs := ModuleUserSkillDirs(e, harnessID)
	if len(dirs) == 0 {
		return userFile{}, errNotSupported
	}
	if err := checkSkillName(skill); err != nil {
		return userFile{}, err
	}
	copies, err := moduleSkillCopies(e, harnessID, skill)
	switch {
	case err != nil:
		return userFile{}, err
	case len(copies) == 0:
		return userFile{}, errSkillNotFound
	case len(copies) > 1:
		return userFile{}, errSkillInTwoFolders
	}
	dir := filepath.Dir(filepath.Dir(copies[0]))
	return under(skillFileKind, filepath.Dir(dir), filepath.Join(filepath.Base(dir), skill, "SKILL.md"), false)
}

// moduleRepoRelPath is RepoRelPath of a module destination.
func moduleRepoRelPath(class, harnessID, skill string) (string, bool) {
	switch class {
	case moduleSkillRepo:
		dir := moduleRepoSkillDir(harnessID)
		if dir == "" || checkSkillName(skill) != nil {
			return "", false
		}
		return path.Join(dir, skill, "SKILL.md"), true
	case moduleInstructionsRepo:
		f := moduleInstructionFile(harnessID)
		return f, f != ""
	}
	return "", false
}

// errInstructionsFolderMissing is a module instruction file whose folder
// (e.g. .github) is not in the workbench folder: the coach creates the file,
// never the folder.
var errInstructionsFolderMissing = errors.New("its folder does not exist in the workbench folder")

// repoTextKind is the file kind of a module's workbench instruction file:
// created (0644) when absent, only in a folder that already exists
// (repoFileOf); in a missing folder it is missing.
func repoTextKind(rel string) textFile {
	base := path.Base(rel)
	kind := instructionFileKind(base)
	kind.missing = fmt.Errorf("%s not found: %w", rel, errInstructionsFolderMissing)
	kind.createMode, kind.folderMustExist = 0o644, true
	return kind
}

// ModuleSkills is one module's skill destinations for the tuning session's
// listing: its harness id, its user and workbench skill destination names
// ("" when it has none) and its workbench skill folder.
type ModuleSkills struct {
	Harness    string
	User, Repo string
	RepoDir    string
}

// ModuleSkillKinds are the registered modules with a module skill
// destination, in registry order.
func ModuleSkillKinds() []ModuleSkills {
	var out []ModuleSkills
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		m := ModuleSkills{Harness: string(h.ID()), RepoDir: moduleRepoSkillDir(string(h.ID()))}
		for _, name := range c.CoachDestinations() {
			switch class, _, _ := moduleDestOf(name); class {
			case moduleSkillUser:
				m.User = name
			case moduleSkillRepo:
				m.Repo = name
			}
		}
		if m.User != "" || m.Repo != "" {
			out = append(out, m)
		}
	}
	return out
}

// ModuleInstructionDests are the module workbench instruction-file
// destinations, sorted, without the ones whose file a built-in destination
// already is (textOf): the workbench's AGENTS.md is repo_agents_md's.
func ModuleInstructionDests() []string {
	var out []string
	for name, class := range moduleDestinations() {
		if class == moduleInstructionsRepo && textOf(name) == name {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ContextFile is a workbench instruction file that an agent reads and no
// destination edits.
type ContextFile struct {
	// Path is relative to the workbench folder.
	Path string
	Text string
	// Err is why the file was not read; it names no folder.
	Err error
}

// ContextFiles are folder's existing ContextFile files, sorted by path: every
// InstructionFiles entry of a module that no instruction destination edits.
func ContextFiles(folder string) []ContextFile {
	seen := map[string]bool{}
	for dest := range repoDestinations {
		if rel, ok := RepoRelPath(dest, ""); ok { // a skill needs a name
			seen[rel] = true
		}
	}
	for _, dest := range ModuleInstructionDests() {
		rel, _ := RepoRelPath(dest, "")
		seen[rel] = true
	}
	var out []ContextFile
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		for _, rel := range c.InstructionFiles() {
			if seen[rel] {
				continue
			}
			seen[rel] = true
			raw, _, exists, err := instructionFileKind(path.Base(rel)).read(folder, filepath.Join(folder, filepath.FromSlash(rel)))
			if exists || err != nil {
				out = append(out, ContextFile{Path: rel, Text: string(raw), Err: err})
			}
		}
	}
	slices.SortFunc(out, func(a, b ContextFile) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// ModuleDestinationAgent is the harness of a module destination ("" for
// any other name).
func ModuleDestinationAgent(name string) string {
	_, h, _ := moduleDestOf(name)
	return h
}
