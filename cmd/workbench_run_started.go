package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

var runStartedFlagRow int64

// workbenchRunStartedCmd marks the run it is called from, before the run's
// agent starts (db.StartHookPluginRun). The start command of a HookPlugin
// agent runs it (harness.LaunchExportsEnv), so it happens once per run the
// session host really started. It is fail-closed: on an error the start
// command stops, because the run's hooks would be read against the run
// before.
var workbenchRunStartedCmd = &cobra.Command{
	Use:    "run-started --row N",
	Short:  "Mark the start of a session's run (called by its start command)",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if runStartedFlagRow <= 0 {
			return usageError("--row N is required")
		}
		at := time.Now()
		if err := markRunStarted(runStartedFlagRow, at); err != nil {
			cmd.SilenceUsage = true
			return fmt.Errorf("the session did not start, because Watchtower could not record its launch; start it again: %w", err)
		}
		return nil
	},
}

func markRunStarted(row int64, at time.Time) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading the config: %w", err)
	}
	database, err := db.OpenExistingRW(cfg.DBPath(), launchArgsBusy)
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer database.Close()
	return database.StartHookPluginRun(row, at) //nolint:wrapcheck // says what failed
}

func init() {
	workbenchRunStartedCmd.Flags().Int64Var(&runStartedFlagRow, "row", 0, "terminal session row")
	workbenchCmd.AddCommand(workbenchRunStartedCmd)
}
