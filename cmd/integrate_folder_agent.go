package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// The agents set up by files of their own in the workbench folder
// (devpack.FolderInstaller), all through the module: `integrate <agent>`,
// resync, the worktree installs, the text status and the removal.

// folderAgentFound reports whether h's CLI is on this computer. A var for
// tests: none of them asks for this Mac's.
var folderAgentFound = func(h harness.Harness, cfg *config.Config) bool {
	bin, _ := h.Setup().Binary(launchEnv(cfg))
	return bin != ""
}

// addFolderAgentCommands adds `integrate <id>` for each such agent
// (integrateRepairArgv finds it by that name).
func addFolderAgentCommands() {
	for _, h := range harness.With[devpack.FolderInstaller]() {
		name, remove := h.Info().ProductName, false
		c := &cobra.Command{
			Use:   string(h.ID()) + " --workbench N [--remove]",
			Short: "Set up (or with --remove take out) the " + name + " part of a workbench folder",
			Long: `Merges Watchtower's hooks and MCP server into the files ` + name + ` reads in the
folder and installs the workbench skill into .agents/skills. Entries that are
not Watchtower's stay as they are, and a file that cannot be read is left alone.
New files are kept out of git; a file git tracks shows its change here.

--remove takes out only Watchtower's entries.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if integrateWorkbenchID <= 0 {
					return usageError("--workbench N is required: the %s part is installed into a workbench folder only", name)
				}
				return runIntegrateForWorkbench(cmd, folderAgentStep(h, remove))
			},
		}
		c.Flags().Int64Var(&integrateWorkbenchID, workbenchFlag, 0, "the Watchtower workbench whose folder to set up (required)")
		c.Flags().BoolVar(&remove, "remove", false, "take the part out of the folder instead")
		integrateCmd.AddCommand(c)
	}
}

// folderAgentStep is `integrate <agent> --workbench N [--remove]`.
func folderAgentStep(h harness.Harness, remove bool) workbenchIntegrateFunc {
	return func(ctx context.Context, w io.Writer, p *db.Workbench) error {
		setup, _ := harness.As[devpack.FolderInstaller](h)
		options, run, what := workbenchSetupOptions, setup.InstallFolder, h.Info().ProductName
		if remove {
			options, run, what = workbenchInstallOptions, setup.RemoveFolder, what+" removal"
		}
		o, err := options(p)
		if err != nil {
			return err
		}
		rep, err := run(ctx, o)
		fmt.Fprintf(w, "Workbench %d (%s), %s:\n", p.ID, p.FolderPath, what)
		for _, sk := range []devpack.SkillStatus{rep.Skill, rep.Flow} {
			if sk.State != "" {
				fmt.Fprintf(w, "  skill %s: %s%s\n", sk.Name, sk.State, skillStateNote(sk.State))
			}
		}
		for _, f := range rep.Files {
			fmt.Fprintf(w, "  %s: %s\n", f.Path, f.State)
			for line := range strings.Lines(f.Diff) {
				fmt.Fprint(w, "    "+line)
			}
		}
		if err != nil {
			fmt.Fprintf(w, "\nProblems:\n  %v\n", err)
			for _, hint := range devpack.OutsideFolderHints(err) {
				fmt.Fprintf(w, "  %s\n", hint)
			}
		}
		return err //nolint:wrapcheck // names the file
	}
}

// installFolderAgents sets up in a new worktree the agent it is for, or for
// no registered agent each one whose CLI is there. Another agent's worktree
// gets none of it.
func installFolderAgents(ctx context.Context, o devpack.WorkbenchInstallOptions, agent agentkind.Kind, cfg *config.Config) error {
	_, unknown := harness.Lookup(harness.ID(agent))
	var errs []error
	for _, h := range harness.With[devpack.FolderInstaller]() {
		if string(h.ID()) != string(agent) && (unknown == nil || !folderAgentFound(h, cfg)) {
			continue
		}
		setup, _ := harness.As[devpack.FolderInstaller](h)
		_, err := setup.InstallFolder(ctx, o)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// removeFolderAgents takes every such agent's part out of the folder.
func removeFolderAgents(ctx context.Context, o devpack.WorkbenchInstallOptions) error {
	var errs []error
	for _, h := range harness.With[devpack.FolderInstaller]() {
		setup, _ := harness.As[devpack.FolderInstaller](h)
		_, err := setup.RemoveFolder(ctx, o)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// folderAgentParts is the status row of every such agent.
func folderAgentParts(ctx context.Context, o devpack.WorkbenchInstallOptions, cfg *config.Config) ([]harness.WorkbenchPart, error) {
	var parts []harness.WorkbenchPart
	for _, h := range harness.With[devpack.FolderInstaller]() {
		setup, _ := harness.As[devpack.FolderInstaller](h)
		bin, _ := h.Setup().Binary(launchEnv(cfg))
		part, err := setup.FolderStatus(ctx, o, bin != "")
		if err != nil {
			return nil, err //nolint:wrapcheck // names the agent
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// resyncFolderAgentJSON is one such agent's refresh in the home folder.
type resyncFolderAgentJSON struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// resyncFolderAgents refreshes each such agent whose CLI is there or that the
// folder was set up for before.
func resyncFolderAgents(ctx context.Context, p *db.Workbench, res *workbenchResyncJSON) error {
	if !isExistingDir(p.FolderPath) {
		return nil // the Claude step already reported it
	}
	cfg, err := config.Load(flagConfig)
	if err != nil {
		cfg = nil // the CLI's own lookup; the codex step reports the config
	}
	var errs []error
	for _, h := range harness.With[devpack.FolderInstaller]() {
		setup, _ := harness.As[devpack.FolderInstaller](h)
		if !folderAgentFound(h, cfg) && !setup.FolderSetUp(p.FolderPath) {
			continue
		}
		out := resyncFolderAgentJSON{ID: string(h.ID()), OK: true}
		o, err := workbenchSetupOptions(p)
		if err == nil {
			_, err = setup.InstallFolder(ctx, o)
		}
		if err != nil {
			out.OK, out.Error = false, err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", h.Info().ProductName, err))
		}
		res.FolderAgents = append(res.FolderAgents, out)
	}
	return errors.Join(errs...)
}
