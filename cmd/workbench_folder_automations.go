package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/gitpush"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

// `workbench folder automations` (#2596): whether a bench folder's recipes
// (.watchtower/automations/) go to git or stay on this Mac, through
// Watchtower's line in the managed block of the repository's info/exclude.
// The Desktop's Agent Settings runs it; the read is open to anyone, the
// writes refuse an agent caller (checkFolderWriter).
var workbenchFolderAutomationsCmd = &cobra.Command{
	Use:   "automations",
	Short: "Show or choose whether a folder's automations go to git or stay on this Mac",
	Long: "Without --set or --untrack it prints the folder's state: git, local, overridden,\n" +
		"ignored_elsewhere or not_git. --set local adds Watchtower's exclude line for the\n" +
		"folder's .watchtower/automations/, --set git removes it. --untrack stages the removal\n" +
		"of the recipes git still tracks (git rm --cached; the files stay, nothing is committed).\n" +
		"push_candidates are the confirmed recipes git does not track; --set git queues the ones\n" +
		"named by --push for the default branch, and none without it. main_branch is that\n" +
		"branch's name as this Mac knows it, without asking the server.\n" +
		"The line applies to every checkout of the repository on this Mac.",
	Args: cobra.NoArgs,
	RunE: runWorkbenchFolderAutomations,
}

var (
	folderFlagSet     string
	folderFlagUntrack bool
	folderFlagPush    []string
)

// The verb's refusal codes beside workbenchfolders' not_found.
const (
	folderCodeNotGit           = "not_git"
	folderCodeIgnoredElsewhere = "ignored_elsewhere"
	folderCodeNotIgnored       = "not_ignored"
	folderCodeNotApplied       = "not_applied"
	folderCodeGitMissing       = "git_missing"
)

// folderAutomationsJSON is the verb's answer, read after any write; the
// lists are never null.
type folderAutomationsJSON struct {
	FolderID      int64    `json:"folder_id"`
	State         string   `json:"state"`
	IgnoredBy     string   `json:"ignored_by,omitempty"`
	Tracked       []string `json:"tracked"`
	StagedRemoval []string `json:"staged_removal"`
	Untracked     []string `json:"untracked"`
	// Warning is a git read that failed while the state is still known
	// (no git binary: the state is our line's alone).
	Warning string `json:"warning,omitempty"`
	// PushCandidates are the recipes that can be pushed to the default
	// branch; Queued are the paths this run queued (--push).
	PushCandidates []pushCandidateJSON `json:"push_candidates"`
	Queued         []string            `json:"queued"`
	// MainBranch is the default branch's name as this Mac knows it, "main"
	// when it does not; absent outside git.
	MainBranch string `json:"main_branch,omitempty"`
}

// pushCandidateJSON is a recipe the owner can name in --push.
type pushCandidateJSON struct {
	Path string `json:"path"` // absolute
	Name string `json:"name"`
}

// folderAutomationsOptions is the git setup of a read or an untrack; a seam
// for the test without a git binary.
var folderAutomationsOptions = func(folder string) workbenchgit.Options {
	return workbenchgit.Options{Folder: folder}
}

func runWorkbenchFolderAutomations(cmd *cobra.Command, _ []string) error {
	if strings.TrimSpace(folderFlagFolder) == "" {
		return usageError("--folder is required")
	}
	setGiven := cmd.Flags().Changed("set")
	if setGiven && folderFlagUntrack {
		return usageError("--set and --untrack cannot be used together")
	}
	if setGiven && folderFlagSet != string(workbenchgit.AutomationsGit) && folderFlagSet != string(workbenchgit.AutomationsLocal) {
		return folderFailed(cmd, folderCodeBadArgs, fmt.Errorf("--set takes git or local, not %q", folderFlagSet))
	}
	if len(folderFlagPush) > 0 && (!setGiven || folderFlagSet != string(workbenchgit.AutomationsGit)) {
		return folderFailed(cmd, folderCodeBadArgs, errors.New("--push goes only with --set git"))
	}
	write := setGiven || folderFlagUntrack
	ctx := cmdContext(cmd)
	fc, err := openFolderCmd(ctx, write)
	if err != nil {
		return err
	}
	defer fc.done()
	f, err := resolveAutomationsFolder(ctx, fc.database, fc.p.ID, folderFlagFolder, write)
	if err != nil {
		return folderRefused(cmd, fc.database, err)
	}
	if r, err := folderGone(f); r != nil || err != nil {
		if err != nil {
			return err
		}
		return folderRefused(cmd, fc.database, r)
	}
	o := folderAutomationsOptions(f.FolderPath)
	fa, warning, err := readFolderAutomations(cmd, o)
	if err != nil {
		return err
	}
	var push pushSelection
	var base db.PushBase
	queued := []string{}
	if write {
		// An untrack and a push need git: never judged from a state git did
		// not verify.
		if (folderFlagUntrack || len(folderFlagPush) > 0) && warning != "" {
			return folderRefused(cmd, fc.database, &workbenchfolders.Refusal{Code: folderCodeGitMissing, Detail: "git is not available on this Mac."})
		}
		if r := automationsRefusal(fa, f.Name, setGiven); r != nil {
			return folderRefused(cmd, fc.database, r)
		}
		// Every --push path is checked before the first write.
		if len(folderFlagPush) > 0 {
			base = automations.HeadPushBase(ctx, automations.ScopeWorkbench, filepath.Join(automations.WorkbenchDir(f.FolderPath), "any.md"))
			candidates, err := pushCandidates(fc.database, f, fa, warning)
			if err != nil {
				return err
			}
			if push, err = selectPushes(candidates, folderFlagPush, f.Name); err != nil {
				return folderRefused(cmd, fc.database, err)
			}
		}
		applied := true
		switch {
		case folderFlagUntrack:
			err = workbenchgit.UntrackAutomations(ctx, o)
		case folderFlagSet == string(workbenchgit.AutomationsLocal):
			applied, err = ensureAutomationsLine(ctx, f.FolderPath)
		default:
			err = devpack.RemoveGitExclude(ctx, f.FolderPath, []string{devpack.AutomationsExcludeLine})
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		if !applied {
			return folderRefused(cmd, fc.database, &workbenchfolders.Refusal{Code: folderCodeNotApplied,
				Detail: f.Name + "'s info/exclude already has the line outside Watchtower's block, so nothing was written. Remove that line, or keep it and leave the setting as it is."})
		}
		// The queue comes after the exclude line, so a run that dies between
		// the two is repeated with the same arguments. It is filled only when
		// git, read again, takes the recipes.
		fa, warning, err = readFolderAutomations(cmd, o)
		if len(push.ids) > 0 && (err != nil || warning != "") {
			if err == nil {
				err = errors.New(warning)
			}
			return fmt.Errorf("%s: the setting was changed, but nothing was queued, its state could not be verified (run the command again): %w", f.Name, err)
		}
		if err != nil {
			return err
		}
		if fa.State == workbenchgit.AutomationsGit {
			ids, err := fc.database.EnqueueAutomationPushes(push.ids, base, time.Now())
			if err != nil {
				return fmt.Errorf("%s: the setting was changed, but queueing the recipes failed (run the command again): %w", f.Name, err)
			}
			queued = push.pathsOf(ids)
		}
	}
	candidates, err := pushCandidates(fc.database, f, fa, warning)
	if err != nil {
		return err
	}
	out := folderAutomationsJSON{FolderID: f.ID, State: string(fa.State), IgnoredBy: fa.IgnoredBy,
		Tracked: fa.Tracked, StagedRemoval: fa.StagedRemoval, Untracked: fa.Untracked, Warning: warning,
		PushCandidates: []pushCandidateJSON{}, Queued: queued}
	if fa.State != workbenchgit.AutomationsNotGit {
		out.MainBranch = gitpush.MainName(ctx, fc.cfg.WorkspaceDir(), o)
	}
	for _, a := range candidates {
		out.PushCandidates = append(out.PushCandidates, pushCandidateJSON{Path: a.Path, Name: a.Name})
	}
	if folderFlagJSON {
		return writeJSON(cmd.OutOrStdout(), out)
	}
	printFolderAutomations(cmd.OutOrStdout(), f.Name, out)
	return nil
}

// pushCandidates are the recipes of folder f that the owner can name in
// --push: confirmed, their file still holding the indexed text, not tracked by
// git, and no queue row holding another text to write (then this one was not
// approved in the app). None outside git, or when git did not say what it tracks (warning).
func pushCandidates(database *db.DB, f db.WorkbenchFolder, fa workbenchgit.FolderAutomations, warning string) ([]db.Automation, error) {
	if warning != "" || fa.State == workbenchgit.AutomationsNotGit {
		return nil, nil
	}
	all, err := database.ListAutomations(db.AutomationFilter{Scope: string(automations.ScopeWorkbench), ProjectID: f.WorkbenchID})
	if err != nil {
		return nil, err //nolint:wrapcheck // names the listing
	}
	rows, err := database.ListAutomationPushes()
	if err != nil {
		return nil, err //nolint:wrapcheck // names the listing
	}
	approved := map[string]string{}
	for _, r := range rows {
		if r.Op == db.PushOpWrite {
			approved[r.Path] = r.RecipeText
		}
	}
	tracked := map[string]bool{}
	for _, p := range fa.Tracked {
		tracked[filepath.Join(f.FolderPath, filepath.FromSlash(p))] = true
	}
	var out []db.Automation
	for _, a := range all {
		if !a.Confirmed() || filepath.Dir(a.Path) != automations.WorkbenchDir(f.FolderPath) || tracked[a.Path] {
			continue
		}
		if text, ok := approved[a.Path]; ok && text != a.RecipeText {
			continue
		}
		st, err := os.Lstat(a.Path)
		if gonePath(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("looking at %s: %w", a.Path, err)
		}
		if !st.Mode().IsRegular() {
			continue
		}
		_, hash, err := automations.ReadRecipeFile(a.Path)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", a.Path, err)
		}
		if hash == a.ContentHash {
			out = append(out, a)
		}
	}
	return out, nil
}

// pushSelection are the candidates --push named, each once.
type pushSelection struct {
	ids   []int64
	paths map[int64]string
}

// pathsOf are the paths of ids, never nil.
func (s pushSelection) pathsOf(ids []int64) []string {
	out := []string{}
	for _, id := range ids {
		out = append(out, s.paths[id])
	}
	return out
}

// selectPushes picks the candidates at paths; a path that is not one of them
// refuses (bad_args) the whole selection.
func selectPushes(candidates []db.Automation, paths []string, folder string) (pushSelection, error) {
	byPath := map[string]int64{}
	for _, a := range candidates {
		byPath[a.Path] = a.ID
	}
	out := pushSelection{paths: map[int64]string{}}
	for _, p := range paths {
		id, ok := byPath[p]
		if !ok {
			return pushSelection{}, &workbenchfolders.Refusal{Code: folderCodeBadArgs,
				Detail: fmt.Sprintf("%s is not a recipe of %s that can be pushed: it has to be confirmed as it is now, present and not in git.", p, folder)}
		}
		if !slices.Contains(out.ids, id) {
			out.ids, out.paths[id] = append(out.ids, id), p
		}
	}
	return out, nil
}

// resolveAutomationsFolder is the bench folder --folder names
// (workbenchfolders.Resolve). A write goes on only when ref named that row
// itself: its id, its name, or a path to the same directory entry (sameEntry
// on the ref expanded as Resolve expands it). What is guaranteed: a ref whose
// last component is a link — a link at the folder's own path, a relative or
// `~/` alias, a link at another folder's old path — is refused, so a write
// never lands through a link the owner did not name as the folder. Links in
// parent directories pass (os.Lstat follows them), as does a case variant on
// a case-insensitive volume: both reach the very directory stored on the row.
func resolveAutomationsFolder(ctx context.Context, database *db.DB, benchID int64, ref string, write bool) (db.WorkbenchFolder, error) {
	f, err := workbenchfolders.Resolve(ctx, database, benchID, ref)
	if err != nil || !write {
		return f, err //nolint:wrapcheck // a Refusal reads "<code>: <sentence>"
	}
	ref = strings.TrimSpace(ref)
	if ref == strconv.FormatInt(f.ID, 10) || strings.EqualFold(ref, f.Name) ||
		sameEntry(workbenchfolders.ExpandedForm(ref), f.FolderPath) {
		return f, nil
	}
	return db.WorkbenchFolder{}, &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
		Detail: fmt.Sprintf("%s reaches this folder through a link; pass the folder's id or its path as stored (%s).", ref, f.FolderPath)}
}

// sameEntry: a and b are one string, or name one directory entry
// (os.Lstat + os.SameFile). The last component is never followed, so a link
// there is its own inode and never matches what it points at; links in the
// parent directories are followed.
func sameEntry(a, b string) bool {
	if a == b {
		return true
	}
	sa, err := os.Lstat(a)
	if err != nil {
		return false
	}
	sb, err := os.Lstat(b)
	return err == nil && os.SameFile(sa, sb)
}

// folderGone refuses (not_found) a folder no longer at its stored path:
// absent, not a directory, or a link there now (stored paths are resolved on
// add, so a link — at the path or above it — points somewhere else). The
// path itself is classified without following it, so a link loop or a link
// into an unreadable place is a refusal; any other failure to look is the
// command's error.
func folderGone(f db.WorkbenchFolder) (*workbenchfolders.Refusal, error) {
	missing := &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
		Detail: fmt.Sprintf("%s is not at %s any more (moved or deleted). Locate it first.", f.Name, f.FolderPath)}
	linked := &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
		Detail: fmt.Sprintf("A link now sits at %s, where %s was. Move the link out of the way; if the folder moved, Locate it after that.", f.FolderPath, f.Name)}
	st, err := os.Lstat(f.FolderPath)
	switch {
	case gonePath(err):
		return missing, nil
	case err != nil:
		return nil, fmt.Errorf("looking at %s: %w", f.FolderPath, err)
	case st.Mode()&fs.ModeSymlink != 0:
		return linked, nil
	case !st.IsDir():
		return missing, nil
	}
	resolved, err := filepath.EvalSymlinks(f.FolderPath)
	switch {
	case gonePath(err):
		return missing, nil
	case err != nil:
		return nil, fmt.Errorf("looking at %s: %w", f.FolderPath, err)
	case resolved != f.FolderPath:
		return &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
			Detail: fmt.Sprintf("%s now leads to %s through a link above it, not to %s. Move the link out of the way; if the folder moved, Locate it after that.", f.FolderPath, resolved, f.Name)}, nil
	}
	return nil, nil
}

func gonePath(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// ensureAutomationsLine writes the folder's line into Watchtower's block;
// false when nothing was written and the block still lacks it (the owner's
// own copy of the line outside the block made the write a no-op).
func ensureAutomationsLine(ctx context.Context, folder string) (bool, error) {
	lines := []string{devpack.AutomationsExcludeLine}
	added, err := devpack.EnsureGitExclude(ctx, folder, lines)
	if err != nil || len(added) > 0 {
		return err == nil, err
	}
	return devpack.HasOwnGitExclude(folder, devpack.AutomationsExcludeLine)
}

// readFolderAutomations reads o.Folder's state. A missing git is a warning,
// the state then being our line's alone; any other error is the command's.
func readFolderAutomations(cmd *cobra.Command, o workbenchgit.Options) (workbenchgit.FolderAutomations, string, error) {
	fa, err := workbenchgit.ReadFolderAutomations(cmdContext(cmd), o)
	if errors.Is(err, workbenchgit.ErrGitMissing) {
		return fa, err.Error(), nil
	}
	if err != nil {
		return fa, "", fmt.Errorf("reading %s's automations: %w", o.Folder, err)
	}
	return fa, "", nil
}

// automationsRefusal is the refusal of a write from state fa, or nil when
// it may run: never outside git; --set never while another rule decides;
// --untrack only while git ignores the recipes.
func automationsRefusal(fa workbenchgit.FolderAutomations, name string, set bool) *workbenchfolders.Refusal {
	switch {
	case fa.State == workbenchgit.AutomationsNotGit:
		return &workbenchfolders.Refusal{Code: folderCodeNotGit, Detail: name + " is not a git repository."}
	case set && fa.State == workbenchgit.AutomationsIgnoredElsewhere:
		return &workbenchfolders.Refusal{Code: folderCodeIgnoredElsewhere,
			Detail: fmt.Sprintf("git already ignores %s's automations through %s. Change that rule instead.", name, fa.IgnoredBy)}
	case folderFlagUntrack && fa.State == workbenchgit.AutomationsOverridden:
		rule := "another ignore rule"
		if fa.IgnoredBy != "" {
			rule = fa.IgnoredBy
		}
		return &workbenchfolders.Refusal{Code: folderCodeNotIgnored,
			Detail: fmt.Sprintf("git does not ignore %s's automations: %s un-ignores them, so untracked recipes would show up in git status. Change that rule first.", name, rule)}
	case folderFlagUntrack && fa.State != workbenchgit.AutomationsLocal && fa.State != workbenchgit.AutomationsIgnoredElsewhere:
		return &workbenchfolders.Refusal{Code: folderCodeNotIgnored,
			Detail: fmt.Sprintf("git does not ignore %s's automations, so untracked recipes would show up in git status. Choose Only on This Mac first.", name)}
	}
	return nil
}

func printFolderAutomations(w io.Writer, name string, a folderAutomationsJSON) {
	fmt.Fprintf(w, "%s: %s\n", name, a.State)
	if a.IgnoredBy != "" {
		fmt.Fprintf(w, "  decided by %s\n", a.IgnoredBy)
	}
	for _, l := range []struct {
		label string
		paths []string
	}{{"in git", a.Tracked}, {"removal staged", a.StagedRemoval}, {"untracked", a.Untracked}, {"queued for the default branch", a.Queued}} {
		for _, p := range l.paths {
			fmt.Fprintf(w, "  %s: %s\n", l.label, p)
		}
	}
	for _, c := range a.PushCandidates {
		fmt.Fprintf(w, "  can be pushed: %s (%s)\n", c.Path, c.Name)
	}
	if a.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", a.Warning)
	}
}
