package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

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
	if folderFlagSet != "" && folderFlagUntrack {
		return usageError("--set and --untrack cannot be used together")
	}
	if folderFlagSet != "" && folderFlagSet != string(workbenchgit.AutomationsGit) && folderFlagSet != string(workbenchgit.AutomationsLocal) {
		return folderFailed(cmd, folderCodeBadArgs, fmt.Errorf("--set takes git or local, not %q", folderFlagSet))
	}
	ctx := cmdContext(cmd)
	fc, err := openFolderCmd(ctx, folderFlagSet != "" || folderFlagUntrack)
	if err != nil {
		return err
	}
	defer fc.done()
	f, err := workbenchfolders.Resolve(ctx, fc.database, fc.p.ID, folderFlagFolder)
	if err != nil {
		return folderRefused(cmd, fc.database, err)
	}
	if st, err := os.Stat(f.FolderPath); err != nil || !st.IsDir() {
		return folderRefused(cmd, fc.database, &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
			Detail: fmt.Sprintf("%s is not at %s any more. Locate it first.", f.Name, f.FolderPath)})
	}
	o := folderAutomationsOptions(f.FolderPath)
	fa, warning, err := readFolderAutomations(cmd, o)
	if err != nil {
		return err
	}
	if folderFlagSet != "" || folderFlagUntrack {
		if r := automationsRefusal(fa, f.Name); r != nil {
			return folderRefused(cmd, fc.database, r)
		}
		switch {
		case folderFlagUntrack:
			err = workbenchgit.UntrackAutomations(ctx, o)
		case folderFlagSet == string(workbenchgit.AutomationsLocal):
			_, err = devpack.EnsureGitExclude(ctx, f.FolderPath, []string{devpack.AutomationsExcludeLine})
		default:
			err = devpack.RemoveGitExclude(ctx, f.FolderPath, []string{devpack.AutomationsExcludeLine})
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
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
func automationsRefusal(fa workbenchgit.FolderAutomations, name string) *workbenchfolders.Refusal {
	switch {
	case fa.State == workbenchgit.AutomationsNotGit:
		return &workbenchfolders.Refusal{Code: folderCodeNotGit, Detail: name + " is not a git repository."}
	case folderFlagSet != "" && fa.State == workbenchgit.AutomationsIgnoredElsewhere:
		return &workbenchfolders.Refusal{Code: folderCodeIgnoredElsewhere,
			Detail: fmt.Sprintf("git already ignores %s's automations through %s. Change that rule instead.", name, fa.IgnoredBy)}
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
