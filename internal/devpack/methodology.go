package devpack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// v8CoreSHA256 and v9CoreSHA256 are the digests of the single-file v8 and v9
// watchtower-workbench skills we shipped, v10CoreSHA256 … v32CoreSHA256 of
// the v10 … v32 cores (testdata/watchtower-workbench-v8.md … -v32.md, pinned by
// TestShippedCoreDigestsAreTheFixtures). A copy with these exact bytes and no
// sidecar (a crash between the write and the sidecar) is ours: spec
// 2026-10-15 §4.3 "the shipped bytes".
const (
	v8CoreSHA256  = "256a8b31f413d260716c305c677df2681da8a3d7778f3ba93aeb52bd051f9085"
	v9CoreSHA256  = "f9e35071f4298bb9ebeb19bc09c4aaba1e2a79877a919da537d84cc2d821254b"
	v10CoreSHA256 = "9c37beda27a06454cca13b588a5e6573e235ce7ea2e56fffcb183ff2ef33903e"
	v11CoreSHA256 = "4efb50d95ff2c5ce02b5ac25d661d558221f593efaf55d94ad98a9e007b8dc79"
	v12CoreSHA256 = "f37cab5712a2237264746d827631f2b1ae769c1038a93ac795feea2d7498b466"
	v13CoreSHA256 = "d5abd6e8d1fde32beabf86bebc48d585bf76b9feccc13c97d04fced3ed8ba03b"
	v14CoreSHA256 = "a79a24482b192f3b6982e9130577cda9e5c4869f6d72ad79f70e9f9d1cab7872"
	v15CoreSHA256 = "0ad4019e6ca09a50a934755f8252c96f428177c9f534d277aeec7e86b0fecd7f"
	v16CoreSHA256 = "02152a08d6ac50edaf4ad2136dff87ba8b1124066a155e83f020acbcadc90207"
	v17CoreSHA256 = "293456294800012c847659d03e317bc87bf7ec43b628fb1390f6ac21e62b2a3e"
	v18CoreSHA256 = "7eb919aeef7cc0792c9425c93db8ed7f1430772979ddccde85148c116505a3d3"
	v19CoreSHA256 = "054a2d327088514b442fcc996367b19c8a69b72a23bc616cdf253248f8af4a0c"
	v20CoreSHA256 = "a879b48a7fc0ed8465c7c9c8f8247aebe8a1b65f315f8e03bf5951433617ef75"
	v21CoreSHA256 = "dd1ab1fdc90baf3632f103338f4a73d7ecc90129e31e78516b572d3789da48d3"
	v22CoreSHA256 = "8f1ef5bd762ef13d6fc94c78ce1aa0d8e305b626c189c5413102d493de3e3aea"
	v23CoreSHA256 = "05a8ed5f5c2ff1932e06514b4ee996187c8040b50ea9ec807ff4f5379c8dc19e"
	v24CoreSHA256 = "307b106b4d0c2bdabec9f9297ed1142b30b050ad096d36f7c52bee653c3e3523"
	v25CoreSHA256 = "0f1ab682a7d263f95129d099e6f0590f22d0e92e5e8e4f9402d1841cbefdbd19"
	v26CoreSHA256 = "58852494833ae14b22bcc62d19df72e5cb84bad801224f0899c6fa89af92e306"
	v27CoreSHA256 = "dcaf4f7947a58fad5f1b06bba4a3bf821f42f8597c6fc8f6e54b358919a025c9"
	v28CoreSHA256 = "3d2298470bd8dd3f2c9140e3fed8ce6e94166d4d057b3ac0fe1817bd07c9fcad"
	v29CoreSHA256 = "e3d39e750ece508cc79ccdfc4df6e8e87281bbe5b46d3183a081442aa409fc83"
	v30CoreSHA256 = "06150181ce26f91e09b6b61f5656fb0c7b26a590dbb1113b636e0044e4a7f563"
	v31CoreSHA256 = "006affcc60bacf1943d6a868f46b67b18073688c91b5902c069d25790a82f637"
	v32CoreSHA256 = "dc3c095e4b82e144110a6d49991a8cbde38fdc6340cc863aa633c177d44d9914"
)

// The exclude lines of the preset in each agent's skills directory.
const (
	flowExcludeLine       = ".claude/skills/" + FlowSkillName + "/"
	AgentsFlowExcludeLine = ".agents/skills/" + FlowSkillName + "/"
)

// adoptShippedSingleFile records the digest beside a core skill in skillsDir
// that is byte-identical to a v8 … v26 we shipped but has no sidecar, so
// the upgrade takes it as ours.
func adoptShippedSingleFile(skillsDir string) error {
	dir := filepath.Join(skillsDir, WorkbenchSkillName)
	recorded, err := readShippedDigest(dir)
	if err != nil || recorded != "" {
		return err
	}
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", filepath.Join(dir, "SKILL.md"), err)
	}
	sum := sha256.Sum256(b)
	if digest := hex.EncodeToString(sum[:]); digest == v8CoreSHA256 || digest == v9CoreSHA256 ||
		digest == v10CoreSHA256 || digest == v11CoreSHA256 || digest == v12CoreSHA256 ||
		digest == v13CoreSHA256 || digest == v14CoreSHA256 || digest == v15CoreSHA256 ||
		digest == v16CoreSHA256 || digest == v17CoreSHA256 || digest == v18CoreSHA256 ||
		digest == v19CoreSHA256 || digest == v20CoreSHA256 || digest == v21CoreSHA256 ||
		digest == v22CoreSHA256 || digest == v23CoreSHA256 || digest == v24CoreSHA256 ||
		digest == v25CoreSHA256 || digest == v26CoreSHA256 || digest == v27CoreSHA256 ||
		digest == v28CoreSHA256 || digest == v29CoreSHA256 || digest == v30CoreSHA256 ||
		digest == v31CoreSHA256 || digest == v32CoreSHA256 {
		return writeShippedDigest(dir, digest)
	}
	return nil
}

// InstallSkillPair installs the core skill into skillsDir (adopting a
// sidecar-less shipped single file first), then syncs the preset beside it
// per o.PresetNone, both rendered with o.Overlays. A core that could not be
// installed leaves the preset alone; core is then zero. With
// o.OverlaysUnread an existing copy is not written (keepSkillPair), so it
// never loses the owner's lines over a database error.
func InstallSkillPair(skillsDir string, o WorkbenchInstallOptions) (core, flow SkillStatus, singleFile bool, errs []error) {
	if o.OverlaysUnread {
		return keepSkillPair(skillsDir, o)
	}
	if err := adoptShippedSingleFile(skillsDir); err != nil {
		errs = append(errs, err)
	}
	for _, base := range []Skill{workbenchSkill(), flowSkill()} {
		if err := adoptPlainCopy(skillsDir, base); err != nil {
			errs = append(errs, err)
		}
	}
	var err error
	if core, err = InstallSkill(skillsDir, o.CoreSkill()); err != nil {
		return SkillStatus{}, SkillStatus{}, false, append(errs, err)
	}
	if flow, singleFile, err = syncFlowSkill(skillsDir, core, o); err != nil {
		errs = append(errs, err)
	}
	return core, flow, singleFile, errs
}

// keepSkillPair is InstallSkillPair when the overlays could not be read: a
// copy that exists is only reported (StatusSkill), so it never loses the
// owner's lines; a missing one is installed plain — it has no lines to lose,
// and the next install with the overlays read renders them.
func keepSkillPair(skillsDir string, o WorkbenchInstallOptions) (core, flow SkillStatus, singleFile bool, errs []error) {
	var err error
	if core, err = StatusSkill(skillsDir, workbenchSkill()); err == nil && core.State == StateMissing {
		core, err = InstallSkill(skillsDir, workbenchSkill())
	}
	if err != nil {
		return SkillStatus{}, SkillStatus{}, false, []error{err}
	}
	// A kept copy (not written now) may still be a pre-v10 single file of
	// ours that carries the methodology: no preset goes beside it.
	if core.State != StateInstalled && core.State != StateForeign {
		if singleFile, err = carriesMethodology(core.Path); err != nil {
			errs = append(errs, err)
		}
	}
	if flow, err = StatusSkill(skillsDir, flowSkill()); err == nil && flow.State == StateMissing && !o.PresetNone && !singleFile {
		flow, err = InstallSkill(skillsDir, flowSkill())
	}
	if err != nil {
		errs = append(errs, err)
	}
	return KeptState(core), KeptState(flow), singleFile, errs
}

// syncFlowSkill applies spec §4.3 to the preset beside core: preset none
// removes it when it is ours (an edited or foreign copy is kept and
// reported); otherwise it is installed under the DEV-04 rules — unless core
// is an owner-edited single file from before v10 (singleFile), which carries
// its own methodology: then nothing is written and its status is reported.
func syncFlowSkill(skillsDir string, core SkillStatus, o WorkbenchInstallOptions) (flow SkillStatus, singleFile bool, err error) {
	if o.PresetNone {
		flow, err = RemoveSkill(skillsDir, o.FlowSkill())
		return flow, false, err
	}
	if core.State == StateDrifted {
		if singleFile, err = carriesMethodology(core.Path); err != nil {
			return SkillStatus{}, false, err
		}
		if singleFile {
			flow, err = StatusSkill(skillsDir, o.FlowSkill())
			return flow, true, err
		}
	}
	flow, err = InstallSkill(skillsDir, o.FlowSkill())
	return flow, false, err
}

// carriesMethodology reports whether the core skill file at path is a
// single-file skill from before the split: its marker names a pack version
// below v10.
func carriesMethodology(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", path, err)
	}
	v, ok := packVersion(string(b))
	return ok && v < 10, nil
}

// packVersion is N of the frontmatter's "x-watchtower-pack: vN".
func packVersion(content string) (int, bool) {
	if !HasMarker(content) {
		return 0, false
	}
	rest := strings.TrimPrefix(content, "---\n")
	frontmatter := rest[:strings.Index(rest, "\n---")]
	for line := range strings.SplitSeq(frontmatter, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), MarkerKey+": v"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return n, err == nil
		}
	}
	return 0, false
}

// MethodologyReport is what SyncMethodology did in each skills directory
// holding the core skill; a zero SkillStatus where there is none.
type MethodologyReport struct {
	Claude, Codex    SkillStatus
	SingleFileLayout bool
}

// SyncMethodology writes or removes the preset per o.PresetNone beside each
// core skill copy in the folder (.claude/skills, .agents/skills), touching
// neither the hooks nor the MCP registration: the install a preset change
// runs (spec §8). Each core copy goes through the install first, so a
// pre-v10 core of ours becomes the v10 split before the preset follows it (an
// owner-edited or foreign one is left as it is, DEV-04). A directory without
// the core skill is left alone.
func SyncMethodology(ctx context.Context, o WorkbenchInstallOptions) (MethodologyReport, error) {
	if err := o.validate(); err != nil {
		return MethodologyReport{}, err
	}
	if !IsDir(o.Folder) {
		return MethodologyReport{}, folderGone(o)
	}
	var rep MethodologyReport
	var errs []error
	for _, d := range []struct {
		dir, exclude string
		out          *SkillStatus
	}{
		{o.skillsDir(), flowExcludeLine, &rep.Claude},
		{o.AgentsSkillsDir(), AgentsFlowExcludeLine, &rep.Codex},
	} {
		if err := SkillDirsInside(o.Folder, d.dir, o.CoreSkill(), o.FlowSkill()); err != nil {
			errs = append(errs, err)
			continue
		}
		core, err := StatusSkill(d.dir, o.CoreSkill())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if core.State == StateMissing {
			continue
		}
		if !o.PresetNone {
			if _, err := EnsureGitExclude(ctx, o.Folder, []string{d.exclude}); err != nil {
				errs = append(errs, err)
			}
		}
		_, flow, single, pairErrs := InstallSkillPair(d.dir, o)
		errs = append(errs, pairErrs...)
		*d.out = flow
		rep.SingleFileLayout = rep.SingleFileLayout || single
	}
	return rep, errors.Join(errs...)
}

// MethodologyLayout is what a folder's skills directories hold, for the
// brief's preset check (spec §6). Core: a core skill copy of ours or an
// owner-edited one. Flow: our preset, current or a version behind (an edited
// one is the owner's). FlowPresent: any preset copy, an edited or foreign one
// included — resync keeps those, so the preset counts as installed.
// SingleFile: an owner-edited core from before v10.
type MethodologyLayout struct {
	Core, Flow, FlowPresent, SingleFile bool
}

// FolderSkillDirs are folder's skills directories the workbench install
// writes: Claude Code's .claude/skills and Codex's .agents/skills.
func FolderSkillDirs(folder string) []string {
	return []string{filepath.Join(folder, ".claude", "skills"), filepath.Join(folder, ".agents", "skills")}
}

// FolderMethodologyLayout reads both skills directories of folder, writing
// nothing; an unreadable copy counts as absent.
func FolderMethodologyLayout(folder string) MethodologyLayout {
	var l MethodologyLayout
	for _, dir := range FolderSkillDirs(folder) {
		core, err := StatusSkill(dir, workbenchSkill())
		if err != nil || core.State == StateMissing || core.State == StateForeign {
			continue
		}
		l.Core = true
		if core.State == StateDrifted {
			if single, err := carriesMethodology(core.Path); err == nil && single {
				l.SingleFile = true
			}
		}
		if flow, err := StatusSkill(dir, flowSkill()); err == nil && flow.State != StateMissing {
			l.FlowPresent = true
			l.Flow = l.Flow || flow.State == StateUnchanged || flow.State == StateUpdated
		}
	}
	return l
}
