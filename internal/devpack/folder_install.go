package devpack

import (
	"context"

	"watchtower/internal/harness"
)

// FolderInstaller is a session agent set up by files of its own in the
// workbench folder, beside the ones Claude Code and Codex have. `integrate
// <agent> --workbench N`, resync, the worktree installs, the status and the
// workbench's deletion reach every module that has it.
type FolderInstaller interface {
	// InstallFolder merges Watchtower's entries into the folder's files. A
	// file that cannot be read as the agent's format fails with
	// ErrMalformedSettings before anything is written.
	InstallFolder(ctx context.Context, o WorkbenchInstallOptions) (FolderReport, error)
	// RemoveFolder takes only those entries out.
	RemoveFolder(ctx context.Context, o WorkbenchInstallOptions) (FolderReport, error)
	// FolderSetUp reports whether the folder holds any of them.
	FolderSetUp(folder string) bool
	// FolderStatus writes nothing. found: the agent's binary is there.
	FolderStatus(ctx context.Context, o WorkbenchInstallOptions, found bool) (harness.WorkbenchPart, error)
}

// FolderReport is what a FolderInstaller did. Skill and Flow are zero when
// the skills were not reached; Excluded holds the exclude patterns added.
type FolderReport struct {
	Files            []FolderFile
	Skill, Flow      SkillStatus
	SingleFileLayout bool
	Excluded         []string
}

// FolderFile is one file of a FolderReport: Path is relative to the folder,
// Diff the changed lines of a file git tracks ("" for any other).
type FolderFile struct {
	Path  string
	State State
	Diff  string
}

// AgentsSkillExcludeLines are the folder-relative paths InstallAgentsSkills
// writes, for the exclude file.
var AgentsSkillExcludeLines = []string{".agents/skills/" + WorkbenchSkillName + "/", AgentsFlowExcludeLine, ".agents/skills/" + BrowserSkillName + "/"}

// InstallAgentsSkills installs the workbench, preset and browser skills into
// .agents/skills, the copy every agent that reads this folder shares (the
// same bytes as the Claude copy, I7).
func InstallAgentsSkills(o WorkbenchInstallOptions) (core, flow SkillStatus, singleFile bool, errs []error) {
	dir := o.AgentsSkillsDir()
	if err := SkillDirsInside(o.Folder, dir, o.CoreSkill(), o.FlowSkill(), BrowserPackSkill()); err != nil {
		return core, flow, false, []error{err}
	}
	core, flow, singleFile, errs = InstallSkillPair(dir, o)
	if _, err := InstallSkill(dir, BrowserPackSkill()); err != nil {
		errs = append(errs, err)
	}
	return core, flow, singleFile, errs
}
