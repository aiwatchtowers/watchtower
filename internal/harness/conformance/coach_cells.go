package conformance

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/harness"
)

// coachDestinations are the neutral destinations a Coach facet may name
// (the coach_proposals destination CHECK, migration 00235).
var coachDestinations = []string{"instructions_user", "instructions_repo", "skill_user", "skill_repo",
	"settings_allow", "rules_allow"}

// coachCells check the Coach facet's tables: the coach writes to the paths
// they give, so a malformed entry would send an owner's Accept to the wrong
// file.
func coachCells(c harness.Coach) []cell {
	return []cell{
		{id: "coach/instruction-files", status: instructionFilesStatus(c.InstructionFiles())},
		{id: "coach/skill-folders", status: skillFoldersStatus(c.SkillFolders(nil))},
		{id: "coach/destinations", status: destinationsStatus(c)},
	}
}

// relInFolder is a path inside a folder: relative, forward slashes, clean,
// never above the folder.
func relInFolder(p string) bool {
	return p != "" && !filepath.IsAbs(p) && !strings.Contains(p, `\`) && path.Clean(p) == p &&
		p != "." && p != ".." && !strings.HasPrefix(p, "../") && !strings.HasPrefix(p, "~")
}

func instructionFilesStatus(files []string) string {
	for _, f := range files {
		if !relInFolder(f) {
			return fmt.Sprintf("instruction file %q is not a clean path inside the folder", f)
		}
	}
	return statusPass
}

func skillFoldersStatus(folders []string) string {
	for _, f := range folders {
		switch {
		case strings.HasPrefix(f, "~/"):
			if !relInFolder(strings.TrimPrefix(f, "~/")) {
				return fmt.Sprintf("skill folder %q is not a clean path under the home", f)
			}
		case filepath.IsAbs(f):
			if filepath.Clean(f) != f {
				return fmt.Sprintf("skill folder %q is not clean", f)
			}
		case !relInFolder(f):
			return fmt.Sprintf("skill folder %q is not a clean path inside the folder", f)
		}
	}
	return statusPass
}

// destinationsStatus: every destination is a neutral one with a distinct,
// non-empty name, and each file destination has the path it edits.
func destinationsStatus(c harness.Coach) string {
	seen := map[string]string{}
	for dest, name := range c.CoachDestinations() {
		if !slices.Contains(coachDestinations, dest) {
			return fmt.Sprintf("destination %q is not a coach destination", dest)
		}
		if name == "" || slices.Contains(coachDestinations, name) {
			return fmt.Sprintf("destination %q has the name %q", dest, name)
		}
		if other, ok := seen[name]; ok {
			return fmt.Sprintf("destinations %q and %q share the name %q", other, dest, name)
		}
		seen[name] = dest
	}
	var repo, home bool
	for _, f := range c.SkillFolders(nil) {
		if strings.HasPrefix(f, "~/") || filepath.IsAbs(f) {
			home = true
		} else {
			repo = true
		}
	}
	dests := c.CoachDestinations()
	switch {
	case dests["instructions_repo"] != "" && len(c.InstructionFiles()) == 0:
		return "instructions_repo without an instruction file"
	case dests["skill_repo"] != "" && !repo:
		return "skill_repo without a skill folder inside the folder"
	case dests["skill_user"] != "" && !home:
		return "skill_user without a skill folder under the home"
	}
	return statusPass
}
