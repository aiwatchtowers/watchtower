package cmd

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
)

// runStartedBusy is how long the mark waits for another process's lock: below
// the launch watch (sessionstart.DefaultLaunchWatch, finishLaunchWatch), which
// would else answer that the session runs. A var for tests.
var runStartedBusy = 1500 * time.Millisecond

var (
	runStartedFlagRow     int64
	runStartedFlagSession string
	runStartedFlagDB      string
)

// workbenchRunStartedCmd marks the run it is called from, before the run's
// agent starts (db.StartHookPluginRun). The start command of a HookPlugin
// agent runs it (harness.LaunchExportsEnv), so it happens once per run the
// session host really started. It is fail-closed: on an error the start
// command stops, because the run's hooks would be read against the run
// before. The launcher names the database: the run's own environment carries
// neither its --config nor its WATCHTOWER_CONFIG_PATH, so no config is read.
var workbenchRunStartedCmd = &cobra.Command{
	Use:    "run-started --row N --session ID --db PATH",
	Short:  "Mark the start of a session's run (called by its start command)",
	Hidden: true,
	// Not the root's schema check: it reads the config and may wait for that
	// database far longer than the launch is watched.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if runStartedFlagRow <= 0 {
			return usageError("--row N is required")
		}
		if runStartedFlagSession == "" {
			return usageError("--session ID is required")
		}
		if !filepath.IsAbs(runStartedFlagDB) {
			return usageError("--db with an absolute path is required")
		}
		at := time.Now()
		if err := markRunStarted(runStartedFlagDB, runStartedFlagRow, runStartedFlagSession, at); err != nil {
			cmd.SilenceUsage = true
			return fmt.Errorf("the session did not start, because Watchtower could not record its launch; start it again: %w", err)
		}
		return nil
	},
}

func markRunStarted(dbPath string, row int64, session string, at time.Time) error {
	database, err := db.OpenExistingRW(dbPath, runStartedBusy)
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer database.Close()
	return database.StartHookPluginRun(row, session, at) //nolint:wrapcheck // says what failed
}

func init() {
	workbenchRunStartedCmd.Flags().Int64Var(&runStartedFlagRow, "row", 0, "terminal session row")
	workbenchRunStartedCmd.Flags().StringVar(&runStartedFlagSession, "session", "", "the conversation the run was launched for")
	workbenchRunStartedCmd.Flags().StringVar(&runStartedFlagDB, "db", "", "the launcher's database")
	workbenchCmd.AddCommand(workbenchRunStartedCmd)
}
