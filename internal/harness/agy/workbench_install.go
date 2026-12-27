package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/devpack"
	"watchtower/internal/gitbin"
	"watchtower/internal/gitdir"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// The files agy reads in a workbench folder. No lock covers them: the owner
// and agy may write them too, so an install merges into what is there and
// gives up when it keeps changing.
const (
	hooksRel = ".agents/hooks.json"
	mcpRel   = ".agents/mcp_config.json"
)

func hooksPath(folder string) string { return filepath.Join(folder, filepath.FromSlash(hooksRel)) }
func mcpPath(folder string) string   { return filepath.Join(folder, filepath.FromSlash(mcpRel)) }

// hookGroup is our group's name in hooks.json, mcpServers the key of
// mcp_config.json that holds the servers.
const (
	hookGroup  = devpack.WorkbenchMCPServerName
	mcpServers = "mcpServers"
)

// Every hook command is hookGate, the binary, hookInfix, the generic hook,
// hookTail: agy runs the file's hooks for every run in the folder, so one
// outside a Watchtower terminal does nothing, and one that fails (the binary
// gone) still exits 0 and never holds the turn.
const (
	hookGate  = `[ -z "$WATCHTOWER_TERMINAL_SESSION_ID" ] || `
	hookInfix = " workbench hook --agent " + string(ID) + " "
	hookTail  = " || true"
)

var (
	errFolderChanged = errors.New("folder changed while integrating")
	// beforeRename runs before each file's last look and rename. A test seam.
	beforeRename = func(string) error { return nil }
)

// malformedError is a file of the folder we refuse to edit; it is
// devpack.ErrMalformedSettings for errors.Is.
type malformedError struct {
	file   string
	reason error
}

func (e *malformedError) Error() string {
	return e.file + " needs repair, nothing was written: " + e.reason.Error()
}
func (e *malformedError) Unwrap() error { return devpack.ErrMalformedSettings }

// HookConfigPaths implements harness.WorkbenchSetup.
func (module) HookConfigPaths(folder string) []string {
	return []string{hooksPath(folder), mcpPath(folder)}
}

// InstallUser and RemoveUser implement harness.WorkbenchSetup: nothing of ours
// is outside the folder.
func (module) InstallUser(harness.Env, string) error { return nil }
func (module) RemoveUser(harness.Env) error          { return nil }

// CleanupFiles implements harness.WorkbenchSetup: a session leaves no file of
// its own yet.
func (module) CleanupFiles(string, func() (map[string]bool, error)) ([]string, error) {
	return nil, nil
}

// folderEdit is one file's edit: want is its new content from the present
// one, nil for no file.
type folderEdit struct {
	rel  string
	want func(raw []byte) ([]byte, error)
}

// installEdits, in the order they are written: with the hooks last, a folder
// has no hooks without the MCP server.
func installEdits(o devpack.WorkbenchInstallOptions) []folderEdit {
	return []folderEdit{
		{mcpRel, func(raw []byte) ([]byte, error) { return withMCP(raw, o) }},
		{hooksRel, func(raw []byte) ([]byte, error) { return withHooks(raw, o.Bin) }},
	}
}

var removeEdits = []folderEdit{{hooksRel, withoutHooks}, {mcpRel, withoutMCP}}

// InstallFolder implements devpack.FolderInstaller: our entries in the MCP
// and the hooks file, the skills in .agents/skills, and the exclude lines of
// what we made. Entries that are not ours stay byte for byte.
func (module) InstallFolder(ctx context.Context, o devpack.WorkbenchInstallOptions) (devpack.FolderReport, error) {
	var rep devpack.FolderReport
	if err := checkInstall(o); err != nil {
		return rep, err
	}
	edits := installEdits(o)
	for _, e := range edits { // all are readable before one is written
		if _, _, err := e.look(o.Folder); err != nil {
			return rep, err
		}
	}
	rec := devpack.ReadFolderRecord(o.Folder)
	hadSkills := devpack.Exists(filepath.Join(o.AgentsSkillsDir(), devpack.WorkbenchSkillName))
	var errs []error
	rep.Skill, rep.Flow, rep.SingleFileLayout, errs = devpack.InstallAgentsSkills(o)
	rec.Skills = rec.Skills || !hadSkills
	hide := append(slices.Clone(devpack.AgentsSkillExcludeLines), devpack.FolderRecordRel)
	var show []string
	for _, e := range edits {
		f, res, err := e.apply(ctx, o.Folder, slices.Contains(rec.Created, e.rel))
		if err != nil {
			errs = append(errs, err)
			break // no hooks without the MCP server
		}
		rep.Files = append(rep.Files, f)
		rec.Created = slices.DeleteFunc(rec.Created, func(r string) bool { return r == e.rel })
		if res.created {
			rec.Created = append(rec.Created, e.rel)
		}
		switch {
		case !res.onlyOurs:
			show = append(show, e.rel)
		case res.created && !res.tracked && !hiddenForOwner(ctx, o.Folder, e.rel):
			hide = append(hide, e.rel)
		}
	}
	if err := rec.Write(o.Folder); err != nil {
		errs = append(errs, err)
	}
	var err error
	if rep.Excluded, err = devpack.EnsureGitExclude(ctx, o.Folder, hide); err != nil {
		errs = append(errs, fmt.Errorf("couldn't hide the files from git: %w", err))
	}
	if err := devpack.RemoveGitExclude(ctx, o.Folder, show); err != nil {
		errs = append(errs, fmt.Errorf("couldn't show the files to git: %w", err))
	}
	return rep, errors.Join(errs...)
}

// RemoveFolder implements devpack.FolderInstaller. A folder whose MCP entry
// names another workbench is that one's now and stays as it is. A file is
// deleted only when the record says an install made it. The skills go with the
// last agent of the folder that uses them (devpack.FolderRecord).
func (module) RemoveFolder(ctx context.Context, o devpack.WorkbenchInstallOptions) (devpack.FolderReport, error) {
	var rep devpack.FolderReport
	if err := checkInstall(o); err != nil {
		return rep, err
	}
	if id, ok := installedWorkbench(o.Folder); ok && id != o.WorkbenchID {
		return rep, nil
	}
	rec := devpack.ReadFolderRecord(o.Folder)
	var errs []error
	for _, e := range removeEdits {
		f, _, err := e.apply(ctx, o.Folder, slices.Contains(rec.Created, e.rel))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rep.Files = append(rep.Files, f)
		rec.Created = slices.DeleteFunc(rec.Created, func(r string) bool { return r == e.rel })
	}
	ours := []string{hooksRel, mcpRel, devpack.FolderRecordRel}
	if len(errs) == 0 && rec.Skills && !devpack.FolderAgentSetUp(o.Folder, ID) {
		var skillErrs []error
		if rep.Skill, skillErrs = devpack.RemoveAgentsSkills(o); len(skillErrs) > 0 {
			errs = append(errs, skillErrs...)
		} else {
			rec.Skills = false
		}
		ours = append(ours, devpack.AgentsSkillExcludeLines...)
	}
	if err := rec.Write(o.Folder); err != nil {
		errs = append(errs, err)
	}
	devpack.RemoveIfEmpty(filepath.Join(o.Folder, ".agents"))
	gone := slices.DeleteFunc(devpack.GoneExcludeLines(o.Folder, ours), func(l string) bool {
		others, known := otherWorktrees(ctx, o.Folder)
		return !known || slices.ContainsFunc(others, func(dir string) bool {
			return devpack.Exists(filepath.Join(dir, filepath.FromSlash(l)))
		})
	})
	if err := devpack.RemoveGitExclude(ctx, o.Folder, gone); err != nil {
		errs = append(errs, err)
	}
	return rep, errors.Join(errs...)
}

// FolderSetUp implements devpack.FolderInstaller.
func (module) FolderSetUp(folder string) bool {
	hooks, _ := installedHooks(folder)
	_, mcp := installedWorkbench(folder)
	return len(hooks) > 0 || mcp
}

// FolderStatus implements devpack.FolderInstaller.
func (module) FolderStatus(_ context.Context, o devpack.WorkbenchInstallOptions, found bool) (harness.WorkbenchPart, error) {
	p := harness.WorkbenchPart{ID: string(ID), Found: found, State: harness.PartAbsent, RepairArgv: []string{}}
	if err := checkInstall(o); err != nil {
		return p, err
	}
	sk, err := devpack.StatusSkill(o.AgentsSkillsDir(), o.CoreSkill())
	if err != nil {
		return p, fmt.Errorf("agy: reading the skill copy: %w", err)
	}
	if o.OverlaysUnread {
		sk = devpack.KeptState(sk)
	}
	p.Skill, p.GroupPrompt = sk.State != devpack.StateMissing, devpack.SkillKnowsGroupPrompt(sk.Path)
	hooks, hooksErr := installedHooks(o.Folder)
	id, hasMCP := installedWorkbench(o.Folder)
	mcp := hasMCP && id == o.WorkbenchID
	p.MCP = &mcp
	var missing []string
	for _, h := range (adapter{}).HookSpecs() {
		if !slices.Contains(hooks, h.Event) {
			missing = append(missing, h.Event)
		}
	}
	var broken error
	for _, e := range installEdits(o) {
		if _, _, err := e.look(o.Folder); err != nil {
			broken = err
			break
		}
	}
	set := hasMCP || len(hooks) > 0 || broken != nil || hooksErr != nil
	switch {
	case !found:
	case !set:
		p.State = harness.PartNotSetUp
	case broken == nil && mcp && len(missing) == 0 && p.Skill && sk.State != devpack.StateUpdated:
		p.State = harness.PartReady
	default:
		p.State = harness.PartBroken
	}
	if !set {
		p.Summary = "Antigravity CLI: not set up"
		return p, nil
	}
	skill := map[bool]string{true: "on", false: "missing"}[p.Skill]
	if sk.State == devpack.StateUpdated {
		skill = "outdated"
	}
	hookText := "on"
	if len(missing) > 0 {
		hookText = "missing: " + strings.Join(missing, ", ")
	}
	p.Summary = "Antigravity CLI: skill " + skill + " · hooks " + hookText + " · MCP " + map[bool]string{true: "on", false: "missing"}[mcp]
	if broken != nil {
		p.Summary += "\n" + broken.Error()
	}
	return p, nil
}

func checkInstall(o devpack.WorkbenchInstallOptions) error {
	switch {
	case o.WorkbenchID <= 0:
		return fmt.Errorf("workbench id must be positive, got %d", o.WorkbenchID)
	case !filepath.IsAbs(o.Folder):
		return fmt.Errorf("workbench folder must be an absolute path, got %q", o.Folder)
	case o.Bin == "":
		return errors.New("the watchtower binary path is empty")
	case !devpack.IsDir(o.Folder):
		return fmt.Errorf("workbench folder %s no longer exists; if it comes back, run 'watchtower integrate %s --workbench %d --remove'",
			o.Folder, ID, o.WorkbenchID)
	}
	return nil
}

// folderFile is a file as it was read: data and info are nil when there is
// none.
type folderFile struct {
	folder string
	rel    string
	target string // past a symlink inside the folder
	data   []byte
	info   os.FileInfo
}

// readFolderFile reads the folder's file at rel. A link that leads out of the
// folder is refused, and so is anything but a regular file.
func readFolderFile(folder, rel string) (folderFile, error) {
	target, err := devpack.ResolveSymlinkInside(filepath.Join(folder, filepath.FromSlash(rel)), folder)
	if err != nil {
		return folderFile{}, err //nolint:wrapcheck // names the link and the fix
	}
	f := folderFile{folder: folder, rel: rel, target: target}
	info, err := os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("reading %s: %w", rel, err)
	}
	if !info.Mode().IsRegular() {
		return f, &malformedError{rel, errors.New("not a regular file")}
	}
	if f.data, err = os.ReadFile(target); err != nil {
		return f, fmt.Errorf("reading %s: %w", rel, err)
	}
	f.info = info
	return f, nil
}

// unchanged fails with errFolderChanged when the file is no longer the one
// that was read, by where its links lead, its size and modification time.
func (f folderFile) unchanged() error {
	if target, err := devpack.ResolveSymlinkInside(filepath.Join(f.folder, filepath.FromSlash(f.rel)), f.folder); err != nil || target != f.target {
		return errFolderChanged // read again, a link that is refused now says why
	}
	info, err := os.Stat(f.target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if f.info == nil {
			return nil
		}
	case err != nil:
		return fmt.Errorf("reading %s again: %w", f.target, err)
	case f.info != nil && info.Size() == f.info.Size() && info.ModTime().Equal(f.info.ModTime()):
		return nil
	}
	return errFolderChanged
}

// look is the file as it is and as the edit wants it, nil for no file. An
// empty file reads as an empty object, and stays empty with nothing to change.
func (e folderEdit) look(folder string) (folderFile, []byte, error) {
	f, err := readFolderFile(folder, e.rel)
	if err != nil {
		return f, nil, err
	}
	raw := f.data
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}\n")
	}
	want, err := e.want(raw)
	if err != nil {
		return f, nil, &malformedError{e.rel, err}
	}
	if bytes.Equal(want, raw) {
		want = f.data
	}
	return f, want, nil
}

// applied is what apply knows of the file after its edit.
type applied struct {
	// created: an install made the file, and it held our entries alone ever
	// since. tracked: git tracks it. onlyOurs: it has no entry but ours.
	created, tracked, onlyOurs bool
}

// apply writes the edit through a temp file and a rename. A file that changed
// since it was read is read and merged once more; changed again, it stays as
// the other writer left it. created is what the record says of the file; one
// left without an entry is deleted only then, else it holds an empty object.
func (e folderEdit) apply(ctx context.Context, folder string, created bool) (rep devpack.FolderFile, res applied, err error) {
	rep.Path = e.rel
	res.tracked = gitTracks(ctx, folder, e.rel)
	for range 2 {
		f, want, lookErr := e.look(folder)
		if lookErr != nil {
			return rep, res, lookErr
		}
		if want == nil && f.info != nil && (!created || res.tracked || !f.regular()) {
			want = []byte("{}\n")
		}
		if rep.State, err = e.write(f, want); errors.Is(err, errFolderChanged) {
			continue
		}
		if err != nil {
			return rep, res, err
		}
		if res.tracked && rep.State != devpack.StateUnchanged {
			rep.Diff = lineDiff(f.data, want)
		}
		res.onlyOurs = onlyOurs(e.rel, want)
		res.created = f.info == nil || created && onlyOurs(e.rel, f.data)
		return rep, res, nil
	}
	return rep, res, fmt.Errorf("%s: %w", e.rel, errFolderChanged)
}

// regular reports whether the file itself is at its path, not a link to it.
func (f folderFile) regular() bool {
	info, err := os.Lstat(filepath.Join(f.folder, filepath.FromSlash(f.rel)))
	return err == nil && info.Mode().IsRegular()
}

func (e folderEdit) write(f folderFile, want []byte) (devpack.State, error) {
	check := func() error {
		if err := beforeRename(f.target); err != nil {
			return err
		}
		return f.unchanged()
	}
	switch {
	case want == nil && f.info == nil, f.info != nil && bytes.Equal(want, f.data):
		return devpack.StateUnchanged, nil
	case want == nil:
		if err := check(); err != nil {
			return "", err
		}
		if err := os.Remove(f.target); err != nil {
			return "", fmt.Errorf("removing %s: %w", e.rel, err)
		}
		return devpack.StateRemoved, nil
	}
	if err := devpack.AtomicWriteFileIf(f.target, want, devpack.FilePerm(f.target, 0o644), check); err != nil {
		return "", err //nolint:wrapcheck // names the file
	}
	if f.info == nil {
		return devpack.StateInstalled, nil
	}
	return devpack.StateUpdated, nil
}

// onlyOurs reports whether content of the file rel has no entry but ours.
func onlyOurs(rel string, content []byte) bool {
	if content == nil {
		return false
	}
	without := withoutMCP
	if rel == hooksRel {
		without = withoutHooks
	}
	rest, err := without(content)
	return err == nil && rest == nil
}

// gitTracks reports whether the folder's repository tracks rel, or git cannot
// say: such a file is neither deleted nor hidden. False outside a repository.
func gitTracks(ctx context.Context, folder, rel string) bool {
	if !gitbin.InsideRepository(folder) {
		return false
	}
	out, ok := gitRead(ctx, folder, "ls-files", "-z", "--", rel)
	return !ok || len(out) > 0
}

// gitRead is the output of a git command that only reads; ok is false when
// git is not there or fails.
func gitRead(ctx context.Context, folder string, args ...string) (out []byte, ok bool) {
	bin, ok := gitbin.Locate()
	if !ok {
		return nil, false
	}
	args, err := gitbin.ReadArgsIn(ctx, bin, folder, args...)
	if err != nil {
		return nil, false
	}
	out, _, err = gitbin.Exec(ctx, folder, nil, bin, args...)
	return out, err == nil
}

// otherWorktrees is folder's place in every other worktree of its repository:
// they share one info/exclude. known is false when git cannot list them.
func otherWorktrees(ctx context.Context, folder string) (dirs []string, known bool) {
	if !gitbin.InsideRepository(folder) {
		return nil, true
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return nil, false
	}
	root, _, found, err := gitdir.FindWorkTree(resolved)
	if err != nil || !found {
		return nil, false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return nil, false
	}
	out, ok := gitRead(ctx, folder, "worktree", "list", "--porcelain", "-z")
	if !ok {
		return nil, false
	}
	for field := range strings.SplitSeq(string(out), "\x00") {
		dir, isTree := strings.CutPrefix(field, "worktree ")
		if target, err := filepath.EvalSymlinks(dir); err == nil {
			dir = target
		}
		if isTree && dir != root {
			dirs = append(dirs, filepath.Join(dir, rel))
		}
	}
	return dirs, true
}

// hiddenForOwner reports whether a line for rel would hide an untracked file
// with the owner's entries in another worktree.
func hiddenForOwner(ctx context.Context, folder, rel string) bool {
	others, _ := otherWorktrees(ctx, folder)
	return slices.ContainsFunc(others, func(dir string) bool {
		f, err := readFolderFile(dir, rel)
		return err == nil && f.info != nil && !onlyOurs(rel, f.data) && !gitTracks(ctx, dir, rel)
	})
}

// lineDiff is the changed lines from before to after: what stands between
// their common first and last lines.
func lineDiff(before, after []byte) string {
	a, b := splitLines(before), splitLines(after)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	var d strings.Builder
	for _, l := range a {
		d.WriteString("-" + l + "\n")
	}
	for _, l := range b {
		d.WriteString("+" + l + "\n")
	}
	return d.String()
}

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// --- mcp_config.json ---

func mcpEntry(o devpack.WorkbenchInstallOptions) (command string, args []any) {
	return o.Bin, []any{"mcp", "--workbench", strconv.FormatInt(o.WorkbenchID, 10)}
}

// withMCP is raw with our server in it. An entry of our name keeps what else
// the owner put there.
func withMCP(raw []byte, o devpack.WorkbenchInstallOptions) ([]byte, error) {
	servers, entry, err := mcpOf(raw)
	if err != nil {
		return nil, err
	}
	command, args := mcpEntry(o)
	if entry["command"] == command && reflect.DeepEqual(entry["args"], args) {
		return raw, nil
	}
	if entry == nil {
		entry = map[string]any{}
	}
	entry["command"], entry["args"] = command, args
	if servers == nil {
		return setMember(raw, mcpServers, map[string]any{devpack.WorkbenchMCPServerName: entry}, 0)
	}
	inner, err := setMember(servers, devpack.WorkbenchMCPServerName, entry, 1)
	if err != nil {
		return nil, err
	}
	return replaceMember(raw, mcpServers, inner)
}

// withoutMCP is raw without our server, nil when nothing else is left.
func withoutMCP(raw []byte) ([]byte, error) {
	servers, entry, err := mcpOf(raw)
	if err != nil || entry == nil {
		return raw, err
	}
	inner, err := dropMember(servers, devpack.WorkbenchMCPServerName)
	if err != nil {
		return nil, err
	}
	if ms, err := objectMembers(inner); err != nil || len(ms) > 0 {
		if err != nil {
			return nil, err
		}
		return replaceMember(raw, mcpServers, inner)
	}
	return dropLast(raw, mcpServers)
}

// mcpOf is the servers object of raw and our entry in it, nil for none.
func mcpOf(raw []byte) (servers []byte, entry map[string]any, err error) {
	ms, err := objectMembers(raw)
	if err != nil {
		return nil, nil, err
	}
	i := indexOf(ms, mcpServers)
	if i < 0 {
		return nil, nil, nil
	}
	servers = raw[ms[i].value:ms[i].end]
	inner, err := objectMembers(servers)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", mcpServers, err)
	}
	if i = indexOf(inner, devpack.WorkbenchMCPServerName); i < 0 {
		return servers, nil, nil
	}
	v, err := decodeJSON(servers[inner[i].value:inner[i].end])
	if err != nil {
		return nil, nil, err
	}
	entry, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%s: %w", devpack.WorkbenchMCPServerName, errNoObject)
	}
	return servers, entry, nil
}

// replaceMember is raw with key's value, already JSON, replaced as it is.
func replaceMember(raw []byte, key string, value []byte) ([]byte, error) {
	ms, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	m := ms[indexOf(ms, key)]
	return slices.Concat(raw[:m.value], value, raw[m.end:]), nil
}

// dropLast is dropMember that answers nil for an object left empty.
func dropLast(raw []byte, key string) ([]byte, error) {
	out, err := dropMember(raw, key)
	if err != nil {
		return nil, err
	}
	if ms, err := objectMembers(out); err != nil || len(ms) == 0 {
		return nil, err
	}
	return out, nil
}

// installedWorkbench is the workbench our MCP entry in the folder names.
func installedWorkbench(folder string) (int64, bool) {
	f, err := readFolderFile(folder, mcpRel)
	if err != nil || f.info == nil {
		return 0, false
	}
	_, entry, err := mcpOf(f.data)
	if err != nil {
		return 0, false
	}
	args, _ := entry["args"].([]any)
	if len(args) != 3 || args[1] != "--workbench" {
		return 0, false
	}
	s, _ := args[2].(string)
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil
}

// --- hooks.json ---

// hookLine is spec's command for the binary bin.
func hookLine(bin string, spec sessionagent.HookSpec) string {
	return hookGate + sessionagent.ShellQuote(bin) + " " + spec.Subcommand + hookTail
}

// ourHook reports whether handler h runs a workbench hook of this module and
// nothing else, with any binary, the gate and the tail there or not.
func ourHook(h any) bool {
	m, _ := h.(map[string]any)
	cmd, _ := m["command"].(string)
	cmd = strings.TrimSuffix(strings.TrimPrefix(cmd, hookGate), hookTail)
	i := strings.LastIndex(cmd, hookInfix)
	return i >= 0 && !strings.ContainsAny(cmd[i+len(hookInfix):], " \t\n;&|") && devpack.EndsInOurCommand(cmd, cmd[i:])
}

// hookEntry is spec's entry in its event's list: the handler, for a tool
// event in a group that matches every tool.
func hookEntry(bin string, spec sessionagent.HookSpec) any {
	handler := map[string]any{"type": "command", "command": hookLine(bin, spec), "timeout": json.Number(strconv.Itoa(spec.TimeoutSec))}
	if spec.Event == hookPreToolUse || spec.Event == hookPostToolUse {
		return map[string]any{"matcher": "*", "hooks": []any{handler}}
	}
	return handler
}

// stripHooks is an event's list without our handlers; had says there were
// some. A matcher group is dropped with its last handler.
func stripHooks(list []any) (kept []any, had bool) {
	for _, item := range list {
		if ourHook(item) {
			had = true
			continue
		}
		m, _ := item.(map[string]any)
		inner, ok := m["hooks"].([]any)
		if rest := slices.DeleteFunc(slices.Clone(inner), ourHook); ok && len(rest) < len(inner) {
			had = true
			if len(rest) == 0 {
				continue
			}
			m["hooks"] = rest
		}
		kept = append(kept, item)
	}
	return kept, had
}

// hookGroups decodes the groups of raw that can hold our handlers: ours by
// name and every one that names our command.
func hookGroups(raw []byte) (names []string, groups []map[string]any, err error) {
	ms, err := objectMembers(raw)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		value := raw[m.value:m.end]
		if m.key != hookGroup && !bytes.Contains(value, []byte(strings.TrimSpace(hookInfix))) {
			continue
		}
		v, err := decodeJSON(value)
		if err != nil {
			return nil, nil, err
		}
		g, ok := v.(map[string]any)
		if !ok {
			if m.key == hookGroup {
				return nil, nil, fmt.Errorf("%s: %w", hookGroup, errNoObject)
			}
			continue // nothing agy runs, nothing of ours
		}
		names, groups = append(names, m.key), append(groups, g)
	}
	return names, groups, nil
}

// withoutHooks is raw without our handlers, nil when nothing else is left.
func withoutHooks(raw []byte) ([]byte, error) {
	names, groups, err := hookGroups(raw)
	if err != nil {
		return nil, err
	}
	for i, g := range groups {
		if !stripGroup(g) {
			continue
		}
		if len(g) > 0 {
			raw, err = setMember(raw, names[i], g, 0)
		} else {
			raw, err = dropLast(raw, names[i])
		}
		if err != nil || raw == nil {
			return nil, err
		}
	}
	return raw, nil
}

// stripGroup takes our handlers out of g and says whether there were any.
func stripGroup(g map[string]any) (had bool) {
	for event, v := range g {
		list, _ := v.([]any)
		kept, ours := stripHooks(list)
		if !ours {
			continue
		}
		had = true
		if g[event] = kept; len(kept) == 0 {
			delete(g, event)
		}
	}
	return had
}

// withHooks is raw with each of our hooks once, in our group.
func withHooks(raw []byte, bin string) ([]byte, error) {
	names, groups, err := hookGroups(raw)
	if err != nil {
		return nil, err
	}
	own, found := map[string]any{}, false
	for i, g := range groups {
		if names[i] == hookGroup {
			own, found = g, true
			continue
		}
		if !stripGroup(g) {
			continue
		}
		if len(g) > 0 {
			raw, err = setMember(raw, names[i], g, 0)
		} else {
			raw, err = dropMember(raw, names[i])
		}
		if err != nil {
			return nil, err
		}
	}
	before, err := encodeJSON(own, "")
	if err != nil {
		return nil, err
	}
	stripGroup(own)
	for _, spec := range (adapter{}).HookSpecs() {
		list, ok := own[spec.Event].([]any)
		if own[spec.Event] != nil && !ok {
			return nil, fmt.Errorf("%s: %s is not a list", hookGroup, spec.Event)
		}
		own[spec.Event] = append(list, hookEntry(bin, spec))
	}
	after, err := encodeJSON(own, "")
	if err != nil || found && bytes.Equal(before, after) {
		return raw, err
	}
	return setMember(raw, hookGroup, own, 0)
}

// installedHooks are the events of the folder's hooks file that run a hook of
// ours.
func installedHooks(folder string) ([]string, error) {
	f, err := readFolderFile(folder, hooksRel)
	if err != nil || f.info == nil {
		return nil, err
	}
	_, groups, err := hookGroups(f.data)
	if err != nil {
		return nil, err
	}
	var events []string
	for _, g := range groups {
		for event, v := range g {
			list, _ := v.([]any)
			if _, ours := stripHooks(list); ours {
				events = append(events, event)
			}
		}
	}
	return events, nil
}
