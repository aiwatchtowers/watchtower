package devpack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/sessionagent"
)

// The workbench skill is embedded apart from the generic pack: it only makes
// sense inside a folder bound to a Watchtower workbench, so the plain
// `integrate claude-code` (which installs Skills() into ~/.claude/skills)
// must never pick it up.
//
//go:embed workbenchskill/*/SKILL.md
var workbenchSkillFS embed.FS

const (
	// FlowSkillName is the methodology preset skill (spec 2026-10-15 §4.2):
	// its directory name beside the core skill and the frontmatter name it
	// carries. Installed unless the workbench's preset is none.
	FlowSkillName = "watchtower-flow"
	// WorkbenchSkillName is the skill's directory name inside the workbench
	// folder's .claude/skills and the frontmatter name it carries.
	WorkbenchSkillName = "watchtower-workbench"
	// BrowserSkillName is the agent browser's skill (agent browser §12): a
	// third skill beside the core and the preset, installed whatever the
	// preset is, with the allow line that lets the agent run its CLI.
	BrowserSkillName = "watchtower-browser"
	// WorkbenchMCPServerName is the name the workbench's MCP server is
	// registered under in Claude Code's local scope for the folder.
	WorkbenchMCPServerName = "watchtower-workbench"

	// LegacySkillName and LegacyMCPServerName are what an install from
	// before the Workbench rename (spec 2026-10-02 §5) put in the folder.
	// Nothing installs them any more: install, remove and status only
	// detect them, and install and remove take them out.
	LegacySkillName     = "watchtower-project"
	LegacyMCPServerName = "watchtower-project"
)

var (
	// ErrCommandExit is what a CommandRunner wraps a non-zero exit in, so a
	// "not registered" answer from `claude mcp get` is told apart from a
	// runner that could not start at all.
	ErrCommandExit = errors.New("command exited non-zero")
	// ErrClaudeNotFound means the claude CLI could not be run; the printable
	// command in the report is then the owner's way to finish by hand.
	ErrClaudeNotFound = errors.New("claude CLI not found")
)

// workbenchExcludeLines are the folder-relative paths the install makes
// git-invisible: everything it writes into the folder, nothing else.
var workbenchExcludeLines = []string{
	".claude/skills/" + WorkbenchSkillName + "/",
	flowExcludeLine,
	".claude/skills/" + BrowserSkillName + "/",
	".claude/settings.local.json",
}

// legacySkillExcludeLine is the exclude line a pre-rename install wrote for
// its skill. It is dropped from our block only once that directory is gone:
// an owner-edited legacy skill is kept, and stays git-invisible.
const legacySkillExcludeLine = ".claude/skills/" + LegacySkillName + "/"

// CommandRunner runs name with args in dir and returns its combined output.
// A non-zero exit must be reported wrapping ErrCommandExit; a missing binary
// wrapping exec.ErrNotFound.
type CommandRunner func(ctx context.Context, dir, name string, args ...string) ([]byte, error)

// WorkbenchInstallOptions names the workbench, its (symlink-resolved,
// absolute) folder, the watchtower binary the hook and MCP server run, and
// the runner for the claude CLI.
type WorkbenchInstallOptions struct {
	WorkbenchID int64
	Folder      string
	Bin         string
	Run         CommandRunner
	// PresetNone: the workbench's methodology preset is none (spec
	// 2026-10-15 §4.3), so the watchtower-flow preset is removed when ours
	// instead of installed. The zero value installs it.
	PresetNone bool
	// NewFolder: the folder was just made (a new session worktree), so no
	// registration is expected there. The registration tries `claude mcp
	// add` alone first and takes the full get/remove path only when that
	// fails (a leftover registration at a reused path): each claude run
	// costs about a second of the session start.
	NewFolder bool
	// Overlays: the owner's approved lines per pack skill, rendered into
	// the core and preset copies (spec 2026-11-03 §4.3); nil = none.
	// OverlaysUnread: the overlays could not be read, so an existing core
	// or preset copy is reported, not written — a copy never loses the
	// owner's lines over a database error (a missing one is installed
	// plain).
	Overlays       Overlays
	OverlaysUnread bool
}

// WorkbenchInstallReport is what InstallWorkbench did; Excluded holds the
// anchored exclude patterns it added. The Legacy* fields report the
// migration of a folder set up before the Workbench rename (spec 2026-10-02
// §5.4): LegacySkill is what became of the old skill (StateMissing when
// there was none, StateRemoved, StateDrifted/StateForeign when it was
// kept as the owner's — the files migrate even when the new registration
// did not go in, ask #312), LegacyMCPRemoved that the old registration was taken out,
// LegacyHooksReplaced that the old hook commands were replaced in place, and
// LegacyPermissionRules how many allow rules in the folder's
// settings.local.json still name the old server (reported, never changed).
type WorkbenchInstallReport struct {
	Skill SkillStatus
	// Flow is what became of the watchtower-flow preset (spec 2026-10-15
	// §4.3): installed/updated/unchanged, removed (preset none, ours),
	// drifted/foreign (kept), or missing (none there beside a single-file
	// core). SingleFileLayout: the core is an owner-edited copy from before
	// v10 that still carries the methodology, so no preset went beside it.
	Flow             SkillStatus
	SingleFileLayout bool

	// Browser is what became of the watchtower-browser skill: installed,
	// updated, unchanged, or drifted/foreign (the owner's, kept).
	// BrowserPermissionChanged: its allow line was added or repaired.
	Browser                  SkillStatus
	BrowserPermissionChanged bool

	HookChanged bool
	// CleanupPermissionChanged: the cleanup allow rule (PROJ-04, session
	// cleanup §10) was added or repaired; reported apart from the hooks.
	CleanupPermissionChanged bool
	MCPRegistered            bool
	MCPCommand               string
	Excluded                 []string

	LegacySkill           SkillStatus
	LegacyMCPRemoved      bool
	LegacyHooksReplaced   bool
	LegacyPermissionRules int
}

// WorkbenchStatus is what is installed in a workbench folder right now.
// Hook, StopHook and MCP count the pre-rename entries too (spec 2026-10-02
// §5.2), although they no longer run since the legacy aliases were removed
// (§10): Legacy tells such a folder apart. Legacy is set while anything a
// resync would migrate is still there: the old registration, an old hook
// command, or the old skill as we shipped it.
// LegacySkill is the old skill's state: StateMissing, StateUnchanged (ours,
// un-edited), StateDrifted (edited, kept by every resync — PROJ-04) or
// StateForeign. CurrentMCP and LegacyMCP say which registration MCP stands
// for, so a report can name each one that is there.
type WorkbenchStatus struct {
	Skill SkillStatus
	// Flow is the watchtower-flow preset's state ("missing" without one).
	Flow           SkillStatus
	Hook           bool // the SessionStart hook (the brief)
	StopHook       bool // the Stop hook (the board drift check, PROJ-07)
	StateHooks     bool // every session state hook (stateHookSpecs: the core four, SubagentStop/Start, PreToolUse, PostToolUseFailure)
	AskGuard       bool // the Stop command hook sending a plain-text request to ask_owner (PROJ-13); an old marker prompt alone is false
	PermissionWait bool // the PermissionRequest hook holding a dialog for the phone (#517)
	OutsideTouch   bool // the PostToolUse entry counting touches outside the bench (multi-folder §6.7)
	AskToolBlock   bool // the PreToolUse hook denying AskUserQuestion (PROJ-13)
	WatchmanGuard  bool // the PreToolUse hook denying hard-limit actions in a session handed to Watchman (WATCHMAN-05)
	// CleanupPermission: the permissions.allow rule letting the agent run
	// `watchtower workbench cleanup` (PROJ-04, session cleanup §10).
	CleanupPermission bool
	// Browser is the watchtower-browser skill's state; BrowserPermission
	// says its allow line is in settings.local.json.
	Browser           SkillStatus
	BrowserPermission bool
	MCP               bool // CurrentMCP || LegacyMCP
	CLIFound          bool

	Legacy      bool
	LegacySkill SkillStatus
	LegacyHooks bool
	CurrentMCP  bool // watchtower-workbench is registered
	LegacyMCP   bool // watchtower-project is registered

	// GroupPrompt: the skill a Claude Code session here reads — the
	// current one, else the old one in a legacy folder — knows the
	// group first prompt (SkillKnowsGroupPrompt).
	GroupPrompt bool
}

// WorkbenchSkill returns the embedded watchtower-workbench skill.
func WorkbenchSkill() (name string, body []byte) {
	b, err := workbenchSkillFS.ReadFile(path.Join("workbenchskill", WorkbenchSkillName, "SKILL.md"))
	if err != nil {
		// An embed failure is a build-time defect, not a runtime condition.
		panic("devpack: reading embedded workbench skill: " + err.Error())
	}
	return WorkbenchSkillName, b
}

//go:embed workbenchguide/watchtower-workbench.md
var workbenchGuide []byte

// WorkbenchGuide returns the sections of the watchtower-workbench skill that
// its body leaves out. They are never installed into a folder: the agent reads
// them on demand through load_skill's section, from the same binary that wrote
// the skill, so the two always match.
func WorkbenchGuide() []byte { return workbenchGuide }

// workbenchSkill wraps WorkbenchSkill in the pack's Skill shape, so the
// workbench install reuses the same DEV-04 decision (InstallSkill/planFor) as
// the pack.
func workbenchSkill() Skill {
	name, body := WorkbenchSkill()
	sum := sha256.Sum256(body)
	return Skill{Name: name, Content: string(body), SHA256: hex.EncodeToString(sum[:])}
}

// BrowserSkill returns the embedded watchtower-browser skill. The chat copy
// (internal/skills/shipped/watchtower-browser/SKILL.md) holds the same bytes.
func BrowserSkill() (name string, body []byte) {
	b, err := workbenchSkillFS.ReadFile(path.Join("workbenchskill", BrowserSkillName, "SKILL.md"))
	if err != nil {
		// An embed failure is a build-time defect, not a runtime condition.
		panic("devpack: reading embedded browser skill: " + err.Error())
	}
	return BrowserSkillName, b
}

// BrowserPackSkill wraps BrowserSkill in the pack's Skill shape: the same DEV-04
// decision and PROJ-04 ownership rules as the other two skills, no overlay.
func BrowserPackSkill() Skill {
	name, body := BrowserSkill()
	sum := sha256.Sum256(body)
	return Skill{Name: name, Content: string(body), SHA256: hex.EncodeToString(sum[:])}
}

// FlowSkill returns the embedded watchtower-flow preset skill.
func FlowSkill() (name string, body []byte) {
	b, err := workbenchSkillFS.ReadFile(path.Join("workbenchskill", FlowSkillName, "SKILL.md"))
	if err != nil {
		// An embed failure is a build-time defect, not a runtime condition.
		panic("devpack: reading embedded flow skill: " + err.Error())
	}
	return FlowSkillName, b
}

// flowSkill wraps FlowSkill in the pack's Skill shape, so the preset goes
// through the same DEV-04 decision (InstallSkill/planFor/RemoveSkill).
func flowSkill() Skill {
	name, body := FlowSkill()
	sum := sha256.Sum256(body)
	return Skill{Name: name, Content: string(body), SHA256: hex.EncodeToString(sum[:])}
}

// legacySkill is the pre-rename skill in the pack's Skill shape. It carries
// no content and no digest: we no longer ship it, so the DEV-04 decision
// (planFor) can only match a copy against the shipped-digest sidecar we
// wrote next to it — an un-edited copy is ours to remove, anything else
// (edited, no sidecar, no marker) is the owner's and stays (PROJ-04).
func legacySkill() Skill {
	return Skill{Name: LegacySkillName}
}

// WorkbenchHookCommand is the SessionStart hook's command line (the brief).
func WorkbenchHookCommand(bin string, workbenchID int64) string {
	return sessionStartSpec.command(bin, workbenchID)
}

// WorkbenchStopHookCommand is the Stop hook's command line (the board drift
// check, PROJ-07).
func WorkbenchStopHookCommand(bin string, workbenchID int64) string {
	return stopSpec.command(bin, workbenchID)
}

// WorkbenchSessionStateHookCommand is the session state hooks' command line,
// the same for every event it is installed under.
func WorkbenchSessionStateHookCommand(bin string, workbenchID int64) string {
	return stateHookSpecs[0].command(bin, workbenchID)
}

// WorkbenchAskGuardHookCommand is the PreToolUse hook's command line (the
// block of AskUserQuestion).
func WorkbenchAskGuardHookCommand(bin string, workbenchID int64) string {
	return askToolBlockSpec.command(bin, workbenchID)
}

// WorkbenchAskGuardStopHookCommand is the Stop ask guard's command line
// (PROJ-13).
func WorkbenchAskGuardStopHookCommand(bin string, workbenchID int64) string {
	return askGuardSpec.command(bin, workbenchID)
}

// WorkbenchMCPCommand is the registration the owner can run by hand when the
// claude CLI is unavailable to us.
func WorkbenchMCPCommand(o WorkbenchInstallOptions) string {
	args := o.mcpAddArgs()
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = ShellQuote(a)
	}
	return "cd " + ShellQuote(o.Folder) + " && claude " + strings.Join(quoted, " ")
}

// mcpRemoveCommand is the manual removal of the registration named server.
func mcpRemoveCommand(o WorkbenchInstallOptions, server string) string {
	return "cd " + ShellQuote(o.Folder) + " && claude mcp remove --scope local " + server
}

// InstallWorkbench makes the folder ready for Claude Code: exclude lines
// first (so nothing we write ever shows in git status), then the local MCP
// registration, the skill and the SessionStart, Stop, session state and ask guard hooks. Every step
// runs even when an earlier one failed; the failures come back joined.
//
// It is also the migration of a folder set up before the Workbench rename
// (spec 2026-10-02 §5.4), run only by an explicit install or resync: the old
// skill is removed when it is ours and un-edited, the old hook commands are
// replaced in place, the old registration is removed, and the old skill's
// exclude line goes once its directory is gone. Nothing the owner owns is
// touched (PROJ-04). The registration goes first, but a failed one (a failed
// `mcp add`, no claude CLI) stops nothing: the new skill, hooks and allow
// rule still go in and the old ones still go out — the old setup no longer
// runs since the legacy aliases were removed (spec §10), so there is nothing
// to keep — and the failure is reported on its own, as for any folder (ask
// #312). The old registration itself goes only once the new one is in
// (registerWorkbenchMCP).
func InstallWorkbench(ctx context.Context, o WorkbenchInstallOptions) (WorkbenchInstallReport, error) {
	if err := o.validate(); err != nil {
		return WorkbenchInstallReport{}, err
	}
	if !IsDir(o.Folder) {
		return WorkbenchInstallReport{}, folderGone(o)
	}
	rep := WorkbenchInstallReport{MCPCommand: WorkbenchMCPCommand(o)}
	// A malformed settings file is reported by the hook step; until then its
	// unreadable hooks may be legacy ones, so the claude-not-found hint
	// names the old registration too.
	hadLegacyHooks, hooksErr := HasLegacyHooks(o.Folder, o.WorkbenchID)
	legacySkillDir := filepath.Join(o.skillsDir(), LegacySkillName)
	legacyFolder := hadLegacyHooks || Exists(legacySkillDir)
	var errs []error
	var err error
	if rep.Excluded, err = EnsureGitExclude(ctx, o.Folder, workbenchExcludeLines); err != nil {
		errs = append(errs, err)
	}
	rep.MCPRegistered, rep.LegacyMCPRemoved, err = registerWorkbenchMCP(ctx, o, legacyFolder || hooksErr != nil)
	if err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, installWorkbenchFiles(ctx, o, &rep, hadLegacyHooks)...)
	return rep, errors.Join(errs...)
}

// installWorkbenchFiles is InstallWorkbench past the registration: the new
// skill in, the old one and its exclude line out, the hooks installed (the
// legacy ones replaced in place), and the allow rules naming the old server
// counted. Every step runs; the failures come back in order.
func installWorkbenchFiles(ctx context.Context, o WorkbenchInstallOptions, rep *WorkbenchInstallReport, hadLegacyHooks bool) []error {
	var errs []error
	var err error
	if err = SkillDirsInside(o.Folder, o.skillsDir(), o.CoreSkill(), o.FlowSkill(), BrowserPackSkill(), legacySkill()); err != nil {
		errs = append(errs, err)
	} else {
		var pairErrs []error
		rep.Skill, rep.Flow, rep.SingleFileLayout, pairErrs = InstallSkillPair(o.skillsDir(), o)
		errs = append(errs, pairErrs...)
		if rep.Browser, err = InstallSkill(o.skillsDir(), BrowserPackSkill()); err != nil {
			errs = append(errs, err)
		}
		if rep.LegacySkill, err = RemoveSkill(o.skillsDir(), legacySkill()); err != nil {
			errs = append(errs, err)
		}
	}
	if err := RemoveGitExclude(ctx, o.Folder, GoneExcludeLines(o.Folder, []string{legacySkillExcludeLine})); err != nil {
		errs = append(errs, err)
	}
	var hookErr error
	if rep.HookChanged, rep.CleanupPermissionChanged, hookErr = installWorkbenchHooks(o); hookErr != nil {
		errs = append(errs, hookErr)
	}
	// The allow line goes in whatever became of the skill; a malformed file
	// is already reported by the hook step.
	if rep.BrowserPermissionChanged, err = InstallBrowserPermission(o.Folder, o.Bin); err != nil && !bothMalformed(hookErr, err) {
		errs = append(errs, err)
	}
	if hadLegacyHooks {
		stillLegacy, err := HasLegacyHooks(o.Folder, o.WorkbenchID)
		rep.LegacyHooksReplaced = err == nil && !stillLegacy
	}
	// A malformed file is already reported by the hook step.
	if rep.LegacyPermissionRules, err = LegacyPermissionRules(o.Folder); err != nil && !bothMalformed(hookErr, err) {
		errs = append(errs, fmt.Errorf("counting the allow rules that name the old %s server: %w", LegacyMCPServerName, err))
	}
	return errs
}

// RemoveWorkbench undoes InstallWorkbench (PROJ-02): our hooks and cleanup
// allow rule, our un-edited skill, the MCP registration, and the exclude line of every path
// that is gone — in both vocabularies, so a folder set up before the
// Workbench rename and never resynced is cleaned up the same way. What the
// owner owns stays (PROJ-04): an edited skill, other settings — and the
// exclude line keeping a surviving file git-invisible.
func RemoveWorkbench(ctx context.Context, o WorkbenchInstallOptions) error {
	if err := o.validate(); err != nil {
		return err
	}
	if !IsDir(o.Folder) {
		return folderGone(o)
	}
	errs := removeWorkbenchSettings(o)
	skillsErr := removeWorkbenchSkills(o)
	if skillsErr != nil {
		errs = append(errs, skillsErr)
	}
	if err := unregisterWorkbenchMCP(ctx, o); err != nil {
		errs = append(errs, err)
	}
	if !errors.Is(skillsErr, ErrSymlinkOutsideFolder) {
		RemoveIfEmpty(o.skillsDir())
		RemoveIfEmpty(filepath.Join(o.Folder, ".claude"))
	}
	lines := append(append([]string{}, workbenchExcludeLines...), legacySkillExcludeLine)
	if err := RemoveGitExclude(ctx, o.Folder, GoneExcludeLines(o.Folder, lines)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// removeWorkbenchSettings takes out every hook of the workbench (the
// recognizer matches the pre-rename commands too) and the cleanup allow
// rule. A settings file that is malformed is reported once, by the
// SessionStart step, not again by every later step reading the same file.
func removeWorkbenchSettings(o WorkbenchInstallOptions) []error {
	var errs []error
	_, startErr := RemoveSessionStartHook(o.Folder, o.WorkbenchID)
	if startErr != nil {
		errs = append(errs, startErr)
	}
	for _, remove := range []func(string, int64) (bool, error){RemoveStopHook, RemoveStateHooks, RemoveAskGuardHooks} {
		if _, err := remove(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
			errs = append(errs, err)
		}
	}
	if _, err := RemoveCleanupPermission(o.Folder); err != nil && !bothMalformed(startErr, err) && !refusedFileReported(errs, err) {
		errs = append(errs, err)
	}
	if _, err := RemoveBrowserPermission(o.Folder); err != nil && !bothMalformed(startErr, err) && !refusedFileReported(errs, err) {
		errs = append(errs, err)
	}
	return errs
}

// refusedFileReported is true when err refuses a settings file outside the
// folder (OutsideFolderError) that an error in reported already refuses: the
// hooks step's hint tells the owner to clean that file by hand, so the
// cleanup-rule step adds no second line for it.
func refusedFileReported(reported []error, err error) bool {
	var oe *OutsideFolderError
	if !errors.As(err, &oe) {
		return false
	}
	return slices.ContainsFunc(reported, func(prev error) bool {
		var po *OutsideFolderError
		return errors.As(prev, &po) && po.Outside == oe.Outside
	})
}

// removeWorkbenchSkills removes our un-edited skills — the core, the preset
// and the pre-rename one —, unless the skills directory leads outside the
// folder: then nothing is removed and that refusal is returned (PROJ-04).
func removeWorkbenchSkills(o WorkbenchInstallOptions) error {
	if err := SkillDirsInside(o.Folder, o.skillsDir(), o.CoreSkill(), o.FlowSkill(), BrowserPackSkill(), legacySkill()); err != nil {
		return err
	}
	var errs []error
	for _, s := range []Skill{o.CoreSkill(), o.FlowSkill(), BrowserPackSkill(), legacySkill()} {
		if _, err := RemoveSkill(o.skillsDir(), s); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// StatusWorkbench reports skill, hook and MCP state, writing nothing. A
// missing claude CLI is reported through CLIFound, not as an error.
func StatusWorkbench(ctx context.Context, o WorkbenchInstallOptions) (WorkbenchStatus, error) {
	if err := o.validate(); err != nil {
		return WorkbenchStatus{}, err
	}
	if !IsDir(o.Folder) {
		return WorkbenchStatus{}, folderGone(o)
	}
	ps := WorkbenchStatus{CLIFound: true}
	var errs []error
	var err error
	if ps.Skill, err = StatusSkill(o.skillsDir(), o.CoreSkill()); err != nil {
		errs = append(errs, err)
	} else if o.OverlaysUnread {
		ps.Skill = KeptState(ps.Skill)
	}
	if ps.Flow, err = StatusSkill(o.skillsDir(), o.FlowSkill()); err != nil {
		errs = append(errs, err)
	} else if o.OverlaysUnread {
		ps.Flow = KeptState(ps.Flow)
	}
	if ps.Browser, err = StatusSkill(o.skillsDir(), BrowserPackSkill()); err != nil {
		errs = append(errs, err)
	}
	if ps.LegacySkill, err = statusLegacySkill(o.skillsDir()); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, statusHooks(o, &ps)...)
	ps.CurrentMCP, err = mcpRegistered(ctx, o, WorkbenchMCPServerName)
	if err == nil {
		ps.LegacyMCP, err = mcpRegistered(ctx, o, LegacyMCPServerName)
	}
	switch {
	case errors.Is(err, ErrClaudeNotFound):
		ps.CLIFound = false
	case err != nil:
		errs = append(errs, err)
	}
	ps.MCP = ps.CurrentMCP || ps.LegacyMCP
	ps.Legacy = ps.LegacyMCP || ps.LegacyHooks || ps.LegacySkill.State == StateUnchanged
	ps.GroupPrompt = SkillKnowsGroupPrompt(ps.Skill.Path)
	// The old skill is the one read only while the folder is legacy and has
	// nothing newer — the Swift twin is WorkbenchInstallStatus.vocabulary.
	if ps.Skill.State == StateMissing && ps.Legacy && ps.LegacySkill.State != StateMissing {
		ps.GroupPrompt = SkillKnowsGroupPrompt(ps.LegacySkill.Path)
	}
	return ps, errors.Join(errs...)
}

// groupPromptMarker is the wording the Desktop's group first prompt starts
// with — Swift twin `TerminalLaunch.workOnGroupPrompt`, both sides pinned by
// a test (TestSkillKnowsGroupPrompt_ReadsTheContent, TerminalLaunchTests
// testPromptsNameTheFoldersSkill): a skill that names it has rules for it.
const groupPromptMarker = "Work on group #"

// SkillKnowsGroupPrompt reports whether the skill file at path names the
// group first prompt, so the Desktop may send it (board #476). It checks the
// content, not the pack version: an owner-edited copy (PROJ-04) knows what it
// says, and the rules' heading moved to the methodology preset in v10 while
// the prompt stayed in the core skill. A missing file knows nothing (the
// Desktop then sends the target prompt); an unreadable one has already
// failed the status in StatusSkill, which reports it.
func SkillKnowsGroupPrompt(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && bytes.Contains(b, []byte(groupPromptMarker))
}

// statusHooks fills ps's hook fields; a malformed settings file is one
// error, not one per event.
func statusHooks(o WorkbenchInstallOptions, ps *WorkbenchStatus) []error {
	var errs []error
	var startErr, err error
	if ps.Hook, startErr = HasSessionStartHook(o.Folder, o.WorkbenchID); startErr != nil {
		errs = append(errs, startErr)
	}
	if ps.StopHook, err = HasStopHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.StateHooks, err = HasStateHooks(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.AskGuard, err = HasAskGuardHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.AskToolBlock, err = HasAskToolBlockHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.WatchmanGuard, err = HasWatchmanGuardHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.PermissionWait, err = HasPermissionWaitHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.OutsideTouch, err = HasOutsideTouchHook(o.Folder, o.WorkbenchID); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.CleanupPermission, err = HasCleanupPermission(o.Folder); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	if ps.BrowserPermission, err = HasBrowserPermission(o.Folder); err != nil && !bothMalformed(startErr, err) {
		errs = append(errs, err)
	}
	// Its only possible failure is the malformed file already reported above.
	ps.LegacyHooks, _ = HasLegacyHooks(o.Folder, o.WorkbenchID)
	return errs
}

// statusLegacySkill is the pre-rename skill's state: StateUnchanged for our
// un-edited copy (the one a resync removes), otherwise what StatusSkill says.
func statusLegacySkill(skillsDir string) (SkillStatus, error) {
	st, err := StatusSkill(skillsDir, legacySkill())
	if st.State == StateUpdated { // matches the sidecar we wrote: ours, as shipped
		st.State = StateUnchanged
	}
	return st, err
}

func (o WorkbenchInstallOptions) validate() error {
	switch {
	case o.WorkbenchID <= 0:
		return fmt.Errorf("workbench id must be positive, got %d", o.WorkbenchID)
	case !filepath.IsAbs(o.Folder):
		return fmt.Errorf("workbench folder must be an absolute path, got %q", o.Folder)
	case o.Bin == "":
		return errors.New("the watchtower binary path is empty")
	case o.Run == nil:
		return errors.New("no command runner")
	}
	return nil
}

func (o WorkbenchInstallOptions) skillsDir() string {
	return filepath.Join(o.Folder, ".claude", "skills")
}

// CodexSkillsDir is the folder's Codex skills directory, .agents/skills,
// where the Codex install keeps its copy of the workbench skills.
func (o WorkbenchInstallOptions) CodexSkillsDir() string {
	return filepath.Join(o.Folder, ".agents", "skills")
}

// bothMalformed: the second hook step hit the same malformed settings file
// the first one already reported (eventGroupsOf refuses the whole file for
// either event), so its error would only repeat it.
func bothMalformed(first, second error) bool {
	return errors.Is(first, ErrMalformedSettings) && errors.Is(second, ErrMalformedSettings)
}

// installWorkbenchHooks installs the SessionStart, Stop, session state and
// ask guard hooks and the cleanup allow rule (InstallCleanupPermission);
// hooks is true when any hook was added or repaired, allowed when the rule
// was. A malformed settings file is reported once, by the first install,
// and the others are not attempted.
func installWorkbenchHooks(o WorkbenchInstallOptions) (hooks, allowed bool, err error) {
	started, err := InstallSessionStartHook(o.Folder, WorkbenchHookCommand(o.Bin, o.WorkbenchID), o.WorkbenchID)
	if errors.Is(err, ErrMalformedSettings) {
		return false, false, err
	}
	stopped, stopErr := InstallStopHook(o.Folder, WorkbenchStopHookCommand(o.Bin, o.WorkbenchID), o.WorkbenchID)
	stated, stateErr := InstallStateHooks(o.Folder, o.Bin, o.WorkbenchID)
	guarded, guardErr := InstallAskGuardHooks(o.Folder, o.Bin, o.WorkbenchID)
	allowed, allowErr := InstallCleanupPermission(o.Folder, o.Bin)
	return started || stopped || stated || guarded, allowed, errors.Join(err, stopErr, stateErr, guardErr, allowErr)
}

func (o WorkbenchInstallOptions) mcpAddArgs() []string {
	return []string{"mcp", "add", "--scope", "local", WorkbenchMCPServerName, "--",
		o.Bin, "mcp", "--workbench", strconv.FormatInt(o.WorkbenchID, 10)}
}

// registerWorkbenchMCP (re)registers the server in the folder's local scope,
// then removes the pre-rename registration when there is one. An existing
// registration is replaced, so a moved binary is picked up on every install
// (the Desktop's Repair). The old registration goes only once the new one
// is in: after a failed add it is still there, so `integrate status` keeps
// reporting the folder as legacy and Repair stays offered. legacyFolder (old hooks or an old skill were
// found, or the hooks could not be read) adds the manual removal of the old registration to a
// claude-not-found error, since the claude CLI cannot be asked whether it is
// there.
func registerWorkbenchMCP(ctx context.Context, o WorkbenchInstallOptions, legacyFolder bool) (registered, legacyRemoved bool, err error) {
	// A folder in a linked worktree shares the main checkout's registration:
	// every claude call runs in the main checkout, and nothing runs at all
	// when it already holds exactly this install's entry.
	// A session worktree's path postdates the Workbench rename, so no
	// pre-rename registration can be there to remove: a new folder tries the
	// plain add first.
	tryAdd := o.NewFolder && !legacyFolder
	if main, linked := MainCheckout(o.Folder); linked && !relativeClaudeConfigDir() {
		st := o.mainRegistration(main)
		if st.exact {
			return true, false, nil
		}
		switch {
		case !st.readable: // unknown: today's rule
		case st.entry || st.legacy:
			// An entry there makes a plain add pointless (replace it
			// directly); a legacy server needs its cleanup.
			tryAdd = false
		default:
			tryAdd = true // the config confirms nothing is registered
		}
		o.Folder = main
	}
	if tryAdd {
		if _, addErr := o.Run(ctx, o.Folder, "claude", o.mcpAddArgs()...); addErr == nil {
			return true, false, nil
		}
	}
	registered, err = registerCurrentMCP(ctx, o)
	switch {
	case errors.Is(err, ErrClaudeNotFound):
		if legacyFolder {
			err = fmt.Errorf("%w — once %s is registered, also remove the old MCP server yourself with: %s",
				err, WorkbenchMCPServerName, mcpRemoveCommand(o, LegacyMCPServerName))
		}
		return false, false, err
	case err != nil:
		if kept, _ := mcpRegistered(ctx, o, LegacyMCPServerName); kept {
			err = fmt.Errorf("%w (the old %s registration was kept; it no longer runs with this Watchtower, so run the setup again once the registration can succeed)",
				err, LegacyMCPServerName)
		}
		return false, false, err
	}
	legacyRemoved, err = removeMCPRegistration(ctx, o, LegacyMCPServerName)
	return registered, legacyRemoved, err
}

func registerCurrentMCP(ctx context.Context, o WorkbenchInstallOptions) (bool, error) {
	if _, err := removeMCPRegistration(ctx, o, WorkbenchMCPServerName); err != nil {
		return false, err
	}
	if out, err := o.Run(ctx, o.Folder, "claude", o.mcpAddArgs()...); err != nil {
		return false, fmt.Errorf("claude mcp add: %w: %s", err, bytes.TrimSpace(out))
	}
	return true, nil
}

// UnregisterWorkbenchMCP removes the folder's local registration of the
// workbench MCP server. A removed session worktree uses it instead of
// RemoveWorkbench: the worktree's files went with the worktree, and
// RemoveWorkbench would also drop exclude lines that every worktree of the
// repository shares (info/exclude lives in the common git dir).
func UnregisterWorkbenchMCP(ctx context.Context, o WorkbenchInstallOptions) error {
	if err := o.validate(); err != nil {
		return err
	}
	return unregisterWorkbenchMCP(ctx, o)
}

// unregisterWorkbenchMCP removes both registrations, the current and the
// pre-rename one, whichever are there.
func unregisterWorkbenchMCP(ctx context.Context, o WorkbenchInstallOptions) error {
	_, err := removeMCPRegistration(ctx, o, WorkbenchMCPServerName)
	if errors.Is(err, ErrClaudeNotFound) {
		return fmt.Errorf("%w — unregister the MCP server yourself with: %s (and, for a folder set up before the Workbench rename: %s)",
			err, mcpRemoveCommand(o, WorkbenchMCPServerName), mcpRemoveCommand(o, LegacyMCPServerName))
	}
	_, legacyErr := removeMCPRegistration(ctx, o, LegacyMCPServerName)
	return errors.Join(err, legacyErr)
}

// removeMCPRegistration removes the local registration named server when
// `claude mcp get` finds it; removed reports that it did.
func removeMCPRegistration(ctx context.Context, o WorkbenchInstallOptions, server string) (bool, error) {
	registered, err := mcpRegistered(ctx, o, server)
	if err != nil || !registered {
		return false, err
	}
	if err := mcpRemove(ctx, o, server); err != nil {
		return false, err
	}
	return true, nil
}

// mcpRemove runs `claude mcp remove` for the local registration named
// server; a failure names the command to run by hand.
func mcpRemove(ctx context.Context, o WorkbenchInstallOptions, server string) error {
	if out, err := o.Run(ctx, o.Folder, "claude", "mcp", "remove", "--scope", "local", server); err != nil {
		return fmt.Errorf("claude mcp remove %s: %w: %s — run it yourself: %s",
			server, err, bytes.TrimSpace(out), mcpRemoveCommand(o, server))
	}
	return nil
}

// mcpRegistered asks `claude mcp get` in the folder: exit 0 means
// registered, a non-zero exit means not registered (the workbench server's
// paths; the old browser entry's is strict, mcpGet). `mcp get` health-checks
// the server, so it loads settings: --setting-sources project,local skips the
// user-level ones (the TCC isolation of every claude run of ours) and still
// sees the local-scope registration; "" would hide it.
func mcpRegistered(ctx context.Context, o WorkbenchInstallOptions, server string) (bool, error) {
	_, on, err := mcpGet(ctx, o, server, false)
	return on, err
}

// mcpGet is mcpRegistered with what the CLI printed for a server it has.
// strict counts a non-zero exit as "not registered" only when the output is
// the CLI's not-found line for server (mcpNotFound), and any other failure is
// an error, never "absent".
func mcpGet(ctx context.Context, o WorkbenchInstallOptions, server string, strict bool) ([]byte, bool, error) {
	out, err := o.Run(ctx, o.Folder, "claude", "--setting-sources", "project,local", "mcp", "get", server)
	switch {
	case err == nil:
		return out, true, nil
	case errors.Is(err, exec.ErrNotFound):
		return nil, false, ErrClaudeNotFound
	case errors.Is(err, ErrCommandExit) && (!strict || mcpNotFound(out, server)):
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("claude mcp get %s: %w: %s", server, err, bytes.TrimSpace(out))
	}
}

// mcpNotFound reports whether out is `claude mcp get`'s answer for a
// server it does not have, naming server itself: today's CLI (`No MCP
// server named "x"`) or the older wording (`No MCP server found with name:
// x`). Another server's name in the line is no match.
func mcpNotFound(out []byte, server string) bool {
	for _, lead := range []string{"No MCP server named ", "No MCP server found with name: ", "No MCP server found with name "} {
		if bytes.Contains(out, []byte(lead+`"`+server+`"`)) {
			return true
		}
		// Unquoted, the name must end there: "x-old" is another server.
		for rest := out; ; {
			i := bytes.Index(rest, []byte(lead+server))
			if i < 0 {
				break
			}
			rest = rest[i+len(lead)+len(server):]
			if len(rest) == 0 || !mcpNameByte(rest[0]) {
				return true
			}
		}
	}
	return false
}

// mcpNameByte is a byte a server name may continue with.
func mcpNameByte(b byte) bool {
	return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// GoneExcludeLines are those of lines whose path no longer exists. A
// surviving path (an edited skill, the owner's own settings) keeps its line.
func GoneExcludeLines(folder string, lines []string) []string {
	var gone []string
	for _, l := range lines {
		if !Exists(filepath.Join(folder, filepath.FromSlash(strings.TrimSuffix(l, "/")))) {
			gone = append(gone, l)
		}
	}
	return gone
}

// Exists reports whether p is there at all (a dangling symlink counts).
func Exists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, os.ErrNotExist)
}

// ErrCodexNotFound means no codex binary could be resolved: neither
// codex_path from config nor the binary lookup gave an absolute path to a
// file. `workbench launch-args` turns it into exit code 3 and
// {"error":"codex_not_found"}.
var ErrCodexNotFound = errors.New("codex binary not found")

// LaunchArgs is how the Desktop starts codex for a workbench terminal
// session (sessionagent.LaunchArgs, which the codex adapter's start command
// reads).
type LaunchArgs = sessionagent.LaunchArgs

func folderGone(o WorkbenchInstallOptions) error {
	return fmt.Errorf("workbench folder %s no longer exists; if it comes back, run 'watchtower integrate remove --workbench %d' (or, in that folder: claude mcp remove --scope local %s, and %s for a folder set up before the Workbench rename)",
		o.Folder, o.WorkbenchID, WorkbenchMCPServerName, LegacyMCPServerName)
}

// IsDir reports whether p is a directory (following a symlink).
func IsDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// SkillDirsInside refuses the skills directory of the folder when a
// .claude/.agents, skills or skill directory link leads outside it
// (ErrSymlinkOutsideFolder, PROJ-04): nothing is written or removed there.
func SkillDirsInside(folder, skillsDir string, skills ...Skill) error {
	for _, s := range skills {
		dir := filepath.Join(skillsDir, s.Name)
		if _, err := dirInside(dir, dir, folder, leftoverSkill); err != nil {
			return err
		}
	}
	return nil
}

// RemoveIfEmpty drops a directory only when nothing is left in it.
func RemoveIfEmpty(dir string) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
	}
}

// ShellQuote single-quotes s unless it is made only of characters no POSIX
// shell treats specially.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, unsafeShellRune) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func unsafeShellRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return false
	}
	return !strings.ContainsRune("/._-+:@%,=", r)
}
