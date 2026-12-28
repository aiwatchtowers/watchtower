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
	// Skills are the names of the skills in .agents/skills that no agent but
	// the FolderInstallers' uses: they go with the last of them.
	Skills []string `json:"skills,omitempty"`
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

// Write stores r as the folder's record; an empty one removes the file, when
// it is a record of ours. A link to one stays, its target claiming nothing.
// Nothing is recorded over a link or a file that is no record of ours.
func (r FolderRecord) Write(folder string) error {
	path, err := ResolveSymlinkInside(folderRecordPath(folder), folder)
	if err != nil {
		return err
	}
	if len(r.Created) == 0 && len(r.Skills) == 0 {
		return clearFolderRecord(folder, path)
	}
	switch info, err := os.Lstat(folderRecordPath(folder)); {
	case os.IsNotExist(err):
	case err != nil:
		return fmt.Errorf("inspecting %s: %w", FolderRecordRel, err)
	case !info.Mode().IsRegular() || !isFolderRecord(path):
		return fmt.Errorf("%s is not a file Watchtower wrote, so it was left as it is and this setup was not recorded; "+
			"move it away and set up again", FolderRecordRel)
	}
	slices.Sort(r.Created)
	slices.Sort(r.Skills)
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

// clearFolderRecord removes the record, which a link may have led to path.
func clearFolderRecord(folder, path string) error {
	if !isFolderRecord(path) {
		return nil
	}
	info, err := os.Lstat(folderRecordPath(folder))
	if err != nil {
		return fmt.Errorf("inspecting %s: %w", FolderRecordRel, err)
	}
	if !info.Mode().IsRegular() {
		return AtomicWriteFile(path, []byte("{}\n"), FilePerm(path, 0o644))
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing %s: %w", FolderRecordRel, err)
	}
	return nil
}

// isFolderRecord reports whether path holds a record as Write makes one: no
// other key, and not empty.
func isFolderRecord(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var r FolderRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(&r) == nil && !dec.More() && len(r.Created)+len(r.Skills) > 0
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

// agentsSkills are the skills InstallAgentsSkills puts in .agents/skills.
func agentsSkills(o WorkbenchInstallOptions) []Skill {
	return []Skill{o.CoreSkill(), o.FlowSkill(), BrowserPackSkill()}
}

// AgentsSkillNames are their names.
var AgentsSkillNames = []string{WorkbenchSkillName, FlowSkillName, BrowserSkillName}

// AgentsSkillsThere are the names of those skills with a directory of theirs in
// the folder's .agents/skills.
func AgentsSkillsThere(o WorkbenchInstallOptions) []string {
	return slices.DeleteFunc(slices.Clone(AgentsSkillNames), func(name string) bool {
		return !Exists(filepath.Join(o.AgentsSkillsDir(), name))
	})
}

// ShareAgentsSkills records whether the folder's .agents/skills are the
// FolderInstallers' alone. An agent without files of its own there says it
// uses them with alone false, and with true as it leaves them to the rest.
// Without a FolderInstaller in the folder there is no record to change.
func ShareAgentsSkills(folder string, alone bool) error {
	r := ReadFolderRecord(folder)
	if !alone && len(r.Skills) == 0 {
		return nil
	}
	r.Skills = nil
	if alone {
		r.Skills = slices.Clone(AgentsSkillNames)
	}
	return r.Write(folder)
}

// RemoveAgentsSkills takes those of InstallAgentsSkills's skills out that
// names holds, an edited copy aside, and the folders this left empty. core is
// the workbench skill's state, zero when names leaves it out.
func RemoveAgentsSkills(o WorkbenchInstallOptions, names []string) (core SkillStatus, errs []error) {
	skills := agentsSkills(o)
	if err := SkillDirsInside(o.Folder, o.AgentsSkillsDir(), skills...); err != nil {
		return core, []error{err}
	}
	for _, s := range skills {
		if !slices.Contains(names, s.Name) {
			continue
		}
		st, err := RemoveSkill(o.AgentsSkillsDir(), s)
		if err != nil {
			errs = append(errs, err)
		}
		if s.Name == WorkbenchSkillName {
			core = st
		}
	}
	RemoveIfEmpty(o.AgentsSkillsDir())
	RemoveIfEmpty(filepath.Join(o.Folder, ".agents"))
	return core, errs
}
