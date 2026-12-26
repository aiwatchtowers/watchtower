package skills

import (
	"embed"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// A shipped skill is a flat shipped/<name>.md or, when a harness reads the
// same text from a folder (watchtower-browser: the workbench install copies
// it into .claude/skills/<name>/), shipped/<name>/SKILL.md; Deploy writes
// either one as <name>.md.
//
//go:embed shipped/*.md shipped/*/SKILL.md
var shippedFS embed.FS

// folderSkillFile is the file of a shipped skill that lives in its own folder.
const folderSkillFile = "SKILL.md"

// ShippedSkill is one skill embedded in the binary: its identity, its exact
// file bytes, and the digest Deploy compares against to tell "we changed it"
// from "the owner edited it".
type ShippedSkill struct {
	Name    string
	Content string
	SHA256  string
}

// Shipped returns the embedded pack, sorted by name. The result is stable
// across calls — Deploy's drift detection depends on it.
func Shipped() []ShippedSkill {
	entries, err := fs.ReadDir(shippedFS, "shipped")
	if err != nil {
		// An embed failure is a build-time defect, not a runtime condition.
		panic("skills: reading embedded pack: " + err.Error())
	}
	out := make([]ShippedSkill, 0, len(entries))
	for _, e := range entries {
		file, name := e.Name(), strings.TrimSuffix(e.Name(), fileExt)
		switch {
		case e.IsDir():
			file, name = path.Join(e.Name(), folderSkillFile), e.Name()
		case !strings.HasSuffix(file, fileExt):
			continue
		}
		b, err := shippedFS.ReadFile(path.Join("shipped", file))
		if err != nil {
			panic("skills: reading embedded " + file + ": " + err.Error())
		}
		out = append(out, ShippedSkill{
			Name:    name,
			Content: string(b),
			SHA256:  digestOf(string(b)),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
