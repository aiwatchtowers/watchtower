package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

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
		"The line applies to every checkout of the repository on this Mac.",
	Args: cobra.NoArgs,
	RunE: runWorkbenchFolderAutomations,
}

var (
	folderFlagSet     string
	folderFlagUntrack bool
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
	if write {
		// An untrack needs git: never judged from a state git did not verify.
		if folderFlagUntrack && warning != "" {
			return folderRefused(cmd, fc.database, &workbenchfolders.Refusal{Code: folderCodeGitMissing, Detail: "git is not available on this Mac."})
		}
		if r := automationsRefusal(fa, f.Name, setGiven); r != nil {
			return folderRefused(cmd, fc.database, r)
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
		if fa, warning, err = readFolderAutomations(cmd, o); err != nil {
			return err
		}
	}
	out := folderAutomationsJSON{FolderID: f.ID, State: string(fa.State), IgnoredBy: fa.IgnoredBy,
		Tracked: fa.Tracked, StagedRemoval: fa.StagedRemoval, Untracked: fa.Untracked, Warning: warning}
	if folderFlagJSON {
		return writeJSON(cmd.OutOrStdout(), out)
	}
	printFolderAutomations(cmd.OutOrStdout(), f.Name, out)
	return nil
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
	}{{"in git", a.Tracked}, {"removal staged", a.StagedRemoval}, {"untracked", a.Untracked}} {
		for _, p := range l.paths {
			fmt.Fprintf(w, "  %s: %s\n", l.label, p)
		}
	}
	if a.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", a.Warning)
	}
}
