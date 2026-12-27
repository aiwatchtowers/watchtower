package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
)

var (
	userSetupAgent  string
	userSetupRemove bool
)

var integrateUserSetupCmd = &cobra.Command{
	Use:   "user-setup --agent <id> [--remove]",
	Short: "Write (or with --remove take out) an agent's user-level Watchtower hooks",
	Long: `Writes the hook file Watchtower keeps in the agent's own user folder, for an
agent whose hooks live there and not in the workbench folder or its launch
flags. Every session start writes it again, so this is needed only to repair
or check it by hand. A file of the same name Watchtower did not write is left
as it is and reported; no other file is touched.

An agent managed policy forbids is refused.

--remove takes Watchtower's file out, whatever the policy says. The next session start of that agent
writes it again. An agent with no such file is a no-op.`,
	// Opens no database.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.NoArgs,
	RunE:              runIntegrateUserSetup,
}

func init() {
	integrateUserSetupCmd.Flags().StringVar(&userSetupAgent, "agent", "", "agent id (required)")
	integrateUserSetupCmd.Flags().BoolVar(&userSetupRemove, "remove", false, "take Watchtower's file out instead")
	integrateCmd.AddCommand(integrateUserSetupCmd)
}

func runIntegrateUserSetup(cmd *cobra.Command, _ []string) error {
	h, err := harness.Lookup(harness.ID(userSetupAgent))
	if err != nil {
		return usageError("unknown --agent %q", userSetupAgent)
	}
	setup, ok := harness.As[harness.WorkbenchSetup](h)
	if !ok {
		return usageError("%s has no workbench setup", h.Info().DisplayName)
	}
	cfg, err := userSetupConfig()
	if err != nil {
		return err
	}
	if userSetupRemove {
		if err := setup.RemoveUser(launchEnv(cfg)); err != nil {
			return err //nolint:wrapcheck // the module names itself
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: user-level setup removed\n", h.Info().DisplayName)
		return nil
	}
	// The agent kind is its provider: managed policy forbids setting up a
	// forbidden one (#608); taking the file out always works.
	if err := providers.Allowed(string(h.ID())); err != nil {
		return err //nolint:wrapcheck // the policy's own sentence is the message
	}
	cli, err := stableCLIPath()
	if err != nil {
		return err
	}
	if err := setup.InstallUser(launchEnv(cfg), cli); err != nil {
		return err //nolint:wrapcheck // the module names itself
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s: user-level setup in place\n", h.Info().DisplayName)
	return nil
}

// userSetupConfig is the config with the workspace the command names: its
// launch files record the homes a removal visits.
func userSetupConfig() (*config.Config, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, err //nolint:wrapcheck // the config package names the file
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
		if err := cfg.ValidateWorkspace(); err != nil { // it becomes a path
			return nil, err //nolint:wrapcheck // names the workspace
		}
	}
	return cfg, nil
}

// removeUserSetups takes every module's user-level setup out (`integrate
// remove`). A failure (a file Watchtower did not write) is reported, not
// failed, as the MCP unregistration is. Without a config that loads only the
// home in use is cleaned.
func removeUserSetups(w io.Writer) {
	cfg, err := userSetupConfig()
	if err != nil {
		fmt.Fprintf(w, "user-level hooks are looked for in the agents' current folders only: %v\n", err)
	}
	for _, h := range harness.With[harness.WorkbenchSetup]() {
		setup, _ := harness.As[harness.WorkbenchSetup](h)
		if err := setup.RemoveUser(launchEnv(cfg)); err != nil {
			fmt.Fprintf(w, "%s: user-level hooks not removed: %v\n", h.Info().DisplayName, err)
		}
	}
}
