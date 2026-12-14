package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/providers"
)

// codexFindBinary is the codex lookup the integrate, terminal and worktree
// paths share (their tests' seam); launch-args resolves through the module.
var codexFindBinary = func() (string, error) { return codex.FindBinary(""), nil }

// launchArgsOverrides is the tests' seam: a module's binary lookup in place
// of the real one (harness.Env.Overrides).
var launchArgsOverrides map[harness.ID]harness.Override

// agentNotFoundReason is the not-found answer of a module that names no
// reason of its own (the Kit accepts it next to the per-agent values).
const agentNotFoundReason = "agent_not_found"

var workbenchLaunchArgsCmd = &cobra.Command{
	Use:   "launch-args --agent <id> --workbench N --json",
	Short: "Print how to launch an agent in a workbench terminal (agents the Desktop asks the CLI for)",
	Long: "Prints one JSON object {\"binary\", \"path_prepend\", \"args\"} for an agent whose launch the\n" +
		"Desktop asks the CLI for (caps.launch_via_cli in `watchtower agents --json`): the agent's binary\n" +
		"(its configured path, else the lookup), its directory to put in front of PATH, and the launch\n" +
		"flags (the workbench MCP server, the workbench hooks). The caller appends the resume id and the\n" +
		"prompt as the agent's module documents. No binary: exit 3 and {\"error\":\"<reason>\"} (the\n" +
		"agent's not_found_reason, e.g. codex_not_found). A bad invocation (missing --json, no\n" +
		"--workbench, an unknown agent, or an agent whose argv the Desktop builds from its recipe)\n" +
		"exits 2 with a message on stderr.",
	// Opens no database: only config's codex_path is read.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := checkLaunchArgsFlags(); err != nil {
			return err
		}
		// The agent kind is its provider: a forbidden one is refused (#608).
		if err := providers.Allowed(launchArgsFlagAgent); err != nil {
			return err
		}
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		bin, err := workbenchExecutable()
		if err != nil {
			return fmt.Errorf("determining the watchtower binary path: %w", err)
		}
		h, _ := harness.Lookup(harness.ID(launchArgsFlagAgent)) // checkLaunchArgsFlags found it
		launcher, _ := harness.As[harness.CLILauncher](h)
		la, err := launcher.CLILaunchArgs(harness.Env{Config: cfg, Overrides: launchArgsOverrides}, bin, launchArgsFlagWorkbench)
		if errors.Is(err, harness.ErrBinaryNotFound) {
			if werr := writeJSON(cmd.OutOrStdout(), map[string]string{"error": notFoundReason(h)}); werr != nil {
				return werr
			}
			return &exitCodeError{code: 3, err: err}
		}
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), la)
	},
}

var (
	launchArgsFlagAgent     string
	launchArgsFlagWorkbench int64
	launchArgsFlagJSON      bool
)

func init() {
	c := workbenchLaunchArgsCmd
	c.Flags().StringVar(&launchArgsFlagAgent, "agent", "", "agent id (an agent with caps.launch_via_cli)")
	c.Flags().Int64Var(&launchArgsFlagWorkbench, "workbench", 0, "workbench id")
	c.Flags().BoolVar(&launchArgsFlagJSON, "json", false, "print JSON (the only output format)")
	workbenchCmd.AddCommand(c)
}

func checkLaunchArgsFlags() error {
	if !launchArgsFlagJSON {
		return usageError("launch-args prints JSON only: pass --json")
	}
	if launchArgsFlagWorkbench <= 0 {
		return usageError("--workbench N is required")
	}
	h, err := harness.Lookup(harness.ID(launchArgsFlagAgent))
	if err != nil {
		return usageError("unknown --agent %q", launchArgsFlagAgent)
	}
	if _, ok := harness.As[harness.CLILauncher](h); !ok || !h.Caps().LaunchViaCLI {
		return usageError("launch-args supports agents the Desktop asks the CLI for; it builds the %s argv itself", h.Info().DisplayName)
	}
	return nil
}

// notFoundReason is h's not-found answer: its module's reason, else the
// generic one.
func notFoundReason(h harness.Harness) string {
	if p, ok := harness.As[harness.Presenter](h); ok && p.Presentation().Copy.NotFoundReason != "" {
		return p.Presentation().Copy.NotFoundReason
	}
	return agentNotFoundReason
}
