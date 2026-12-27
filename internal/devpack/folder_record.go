package devpack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"watchtower/internal/harness"
)

// FolderRecordRel is what the FolderInstallers did to a workbench folder that
// its files do not say themselves: one file for all of them, gone with the
// last. A lost or unreadable one claims nothing, so a removal then keeps what
// it would have deleted.
const FolderRecordRel = ".agents/.watchtower-install.json"

// FolderRecord is that file's content.
type FolderRecord struct {
	// Created are the folder-relative files the installs made.
	Created []string `json:"created,omitempty"`
	// Skills: no agent but the FolderInstallers' uses .agents/skills, so the
	// skills go with the last of them.
	Skills bool `json:"skills,omitempty"`
}

// ReadFolderRecord is the folder's record; none and one that cannot be read
// are empty.
func ReadFolderRecord(folder string) FolderRecord {
	var r FolderRecord
	path, err := ResolveSymlinkInside(folderRecordPath(folder), folder)
	if err != nil {
		return r
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &r) != nil {
		return FolderRecord{}
	}
	return r
}

// Write stores r as the folder's record; an empty one removes the file.
func (r FolderRecord) Write(folder string) error {
	path, err := ResolveSymlinkInside(folderRecordPath(folder), folder)
	if err != nil {
		return err
	}
	if len(r.Created) == 0 && !r.Skills {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing %s: %w", FolderRecordRel, err)
		}
		return nil
	}
	slices.Sort(r.Created)
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", FolderRecordRel, err)
	}
	raw = append(raw, '\n')
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, raw) {
		return nil
	}
	return AtomicWriteFile(path, raw, 0o644)
}

func folderRecordPath(folder string) string {
	return filepath.Join(folder, filepath.FromSlash(FolderRecordRel))
}

// FolderAgentSetUp reports whether a FolderInstaller other than except has its
// part in the folder: it uses .agents/skills.
func FolderAgentSetUp(folder string, except harness.ID) bool {
	return slices.ContainsFunc(harness.With[FolderInstaller](), func(h harness.Harness) bool {
		setup, _ := harness.As[FolderInstaller](h)
		return h.ID() != except && setup.FolderSetUp(folder)
	})
}

// ShareAgentsSkills records whether the folder's .agents/skills are the
// FolderInstallers' alone. An agent without files of its own there says it
// uses them with alone false, and with true as it leaves them to the rest.
// Without a FolderInstaller in the folder there is no record to change.
func ShareAgentsSkills(folder string, alone bool) error {
	r := ReadFolderRecord(folder)
	if r.Skills == alone {
		return nil
	}
	r.Skills = alone
	return r.Write(folder)
}

// RemoveAgentsSkills takes InstallAgentsSkills's skills out, an edited copy
// aside, and the folders this left empty. core is the workbench skill's state.
func RemoveAgentsSkills(o WorkbenchInstallOptions) (core SkillStatus, errs []error) {
	if err := SkillDirsInside(o.Folder, o.AgentsSkillsDir(), o.CoreSkill(), o.FlowSkill(), BrowserPackSkill()); err != nil {
		return core, []error{err}
	}
	core, err := RemoveSkill(o.AgentsSkillsDir(), o.CoreSkill())
	if err != nil {
		errs = append(errs, err)
	}
	for _, s := range []Skill{o.FlowSkill(), BrowserPackSkill()} {
		if _, err := RemoveSkill(o.AgentsSkillsDir(), s); err != nil {
			errs = append(errs, err)
		}
	}
	RemoveIfEmpty(o.AgentsSkillsDir())
	RemoveIfEmpty(filepath.Join(o.Folder, ".agents"))
	return core, errs
}
